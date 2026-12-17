package sandbox

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	snapshotKeyRef       = "ref"
	snapshotKeyHead      = "head"
	snapshotKeyWorktree  = "worktree"
	snapshotKeyIndex     = "index"
	snapshotKeyFile      = "file"
	snapshotKeyGitFile   = "git_file"
	snapshotKeyFetchHead = "fetch_head"
	snapshotKeyObject    = "object"
	snapshotKeyObjFile   = "obj_file"
	snapshotKeyMeta      = "meta"
	snapshotKeySep       = "\x00"
)

func snapshotDefaultGitPath() string {
	path, err := exec.LookPath("git")
	if err != nil {
		return "git"
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// Snapshot maps a label for each part of a clone to its recorded state.
type Snapshot map[string]string

// Take returns a snapshot of the clone containing dir and all its worktrees.
// It reads the index without refreshing it or taking a lock, and fails t when
// git fails. It must not run while a fetch is in progress in the same clone.
func Take(t testing.TB, dir string) Snapshot {
	t.Helper()
	return takeSnapshotWithGit(t, dir, snapshotDefaultGitPath())
}

func takeSnapshotWithGit(t testing.TB, dir, gitPath string) Snapshot {
	t.Helper()
	worktrees := snapshotWorktrees(t, gitPath, dir)
	commonDir := snapshotCommonDir(t, gitPath, dir, worktrees)
	snap := make(Snapshot)
	snap[snapshotKeyID(snapshotKeyMeta, "common_dir")] = commonDir

	for i := range worktrees {
		wt := &worktrees[i]
		if !wt.bare && filepath.Clean(wt.path) == commonDir {
			realPath := snapshotResolveRealWorktree(t, gitPath, dir, commonDir)
			if realPath == "" {
				t.Fatalf("snapshot: unsupported repository layout: worktree path %s is the git dir", wt.path)
			}
			wt.path = realPath
		}
	}
	adminDirs := snapshotAdminDirs(t, commonDir)
	seenGitDir := make(map[string]bool)
	var gitDirs []string
	indexPaths := make(map[string]bool)
	fetchHeadPaths := make(map[string]bool)
	type snapshotTask func(testing.TB, Snapshot)
	var tasks []snapshotTask
	for _, wt := range worktrees {
		wtPath := filepath.Clean(wt.path)
		gitDir := snapshotWorktreeGitDir(wtPath, commonDir, wt.bare, adminDirs)
		if gitDir == "" {
			t.Fatalf("snapshot: cannot locate git dir for worktree %s", wtPath)
		}
		if !seenGitDir[gitDir] {
			seenGitDir[gitDir] = true
			gitDirs = append(gitDirs, gitDir)
		}
		fetchHeadPaths[filepath.Join(gitDir, "FETCH_HEAD")] = true
		if !wt.bare {
			indexPaths[filepath.Join(gitDir, "index")] = true
		}

		present := true
		info, err := os.Stat(wtPath)
		switch {
		case err == nil:
			if !info.IsDir() {
				t.Fatalf("snapshot: worktree path %s is not a directory", wtPath)
			}
		case errors.Is(err, os.ErrNotExist):
			present = false
		default:
			t.Fatalf("snapshot: inspect worktree %s: %v", wtPath, err)
		}
		state := "present"
		if !present {
			state = "missing"
		}
		snap[snapshotKeyID(snapshotKeyWorktree, wtPath)] = state

		head, err := os.ReadFile(filepath.Join(gitDir, "HEAD")) //nolint:gosec // Reads git metadata from a test repository.
		if err != nil {
			t.Fatalf("snapshot: read HEAD in %s: %v", wtPath, err)
		}
		snap[snapshotKeyID(snapshotKeyHead, wtPath)] = strings.TrimSpace(string(head))
		if wt.bare {
			continue
		}
		tasks = append(tasks, func(taskTB testing.TB, out Snapshot) {
			if present {
				snapshotAddWorktreeFiles(taskTB, out, wtPath)
			}
			snapshotAddIndex(taskTB, out, wtPath, func(args ...string) string {
				return snapshotRunGitGitDir(taskTB, gitPath, gitDir, args...)
			})
		})
	}
	if !seenGitDir[commonDir] {
		seenGitDir[commonDir] = true
		gitDirs = append(gitDirs, commonDir)
	}
	tasks = append(tasks,
		func(taskTB testing.TB, out Snapshot) {
			snapshotAddGitFiles(taskTB, out, commonDir, gitDirs, indexPaths, fetchHeadPaths)
		},
		func(taskTB testing.TB, out Snapshot) {
			snapshotAddObjects(taskTB, out, gitPath, dir, commonDir)
		},
		func(taskTB testing.TB, out Snapshot) {
			snapshotAddRefs(taskTB, out, gitPath, dir)
		},
	)
	taskSnaps := make([]Snapshot, len(tasks))
	taskErrs := make([]string, len(tasks))
	var wg sync.WaitGroup
	for i, task := range tasks {
		i, task := i, task
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := &snapshotTaskTB{TB: t}
			out := make(Snapshot)
			defer func() {
				if recovered := recover(); recovered != nil && rec.msg == "" {
					rec.msg = fmt.Sprintf("snapshot: panic: %v", recovered)
				}
				taskSnaps[i] = out
				taskErrs[i] = rec.msg
			}()
			task(rec, out)
		}()
	}
	for _, gitDir := range gitDirs {
		snapshotAddFetchHead(t, snap, gitDir)
	}
	wg.Wait()
	for _, out := range taskSnaps {
		for key, value := range out {
			snap[key] = value
		}
	}
	for _, errText := range taskErrs {
		if errText != "" {
			t.Fatalf("%s", errText)
		}
	}
	return snap
}

type snapshotTaskTB struct {
	testing.TB
	msg string
}

func (t *snapshotTaskTB) Helper() {}

func (t *snapshotTaskTB) Errorf(format string, args ...any) {
	if t.msg == "" {
		t.msg = fmt.Sprintf(format, args...)
	}
}

func (t *snapshotTaskTB) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	runtime.Goexit()
}

// AssertReadOnly fails t for every difference from before to after other than a
// newly created or changed refs/remotes/origin/<target> and its reflog. It
// reports FETCH_HEAD changes and extra commits separately, and deleting the
// target ref also fails. A clone without a reflog for the target branch (a bare
// clone, or one with core.logAllRefUpdates disabled) can accept only one fetch
// of that branch between two snapshots; after several fetches take a new
// snapshot after each one.
func AssertReadOnly(t testing.TB, before, after Snapshot, target string) {
	t.Helper()
	allowedRefName := "refs/remotes/origin/" + target
	allowedRef := snapshotKeyID(snapshotKeyRef, allowedRefName)
	commonDir := after[snapshotKeyID(snapshotKeyMeta, "common_dir")]
	if commonDir == "" {
		commonDir = before[snapshotKeyID(snapshotKeyMeta, "common_dir")]
	}
	var targetRefPath, targetReflogPath string
	if commonDir != "" {
		targetRefPath = filepath.Clean(filepath.Join(commonDir, "refs", "remotes", "origin", filepath.FromSlash(target)))
		targetReflogPath = filepath.Clean(filepath.Join(commonDir, "logs", "refs", "remotes", "origin", filepath.FromSlash(target)))
	}

	keys := snapshotUnionKeys(before, after)
	var fetchKeys, objectKeys, objFileKeys []string
	for _, key := range keys {
		kind := snapshotKeyKind(key)
		switch kind {
		case snapshotKeyMeta:
			continue
		case snapshotKeyFetchHead:
			fetchKeys = append(fetchKeys, key)
			continue
		case snapshotKeyObject:
			objectKeys = append(objectKeys, key)
			continue
		case snapshotKeyObjFile:
			objFileKeys = append(objFileKeys, key)
			continue
		}
		bv, bok := before[key]
		av, aok := after[key]
		if bok == aok && bv == av {
			continue
		}
		if key == allowedRef && aok {
			continue
		}
		if kind == snapshotKeyGitFile && len(snapshotKeyParts(key)) == 2 {
			path := filepath.Clean(snapshotKeyParts(key)[1])
			if path == targetReflogPath {
				continue
			}
			if path == targetRefPath && aok {
				continue
			}
		}
		t.Errorf("read-only check: %s: before %s, after %s",
			snapshotLabel(key, commonDir), snapshotFormatValue(bv, bok), snapshotFormatValue(av, aok))
	}

	for _, key := range fetchKeys {
		bv, bok := before[key]
		av, aok := after[key]
		if bok == aok && bv == av {
			continue
		}
		dir := strings.TrimPrefix(key, snapshotKeyFetchHead+snapshotKeySep)
		switch {
		case !bok:
			t.Errorf("read-only check: new FETCH_HEAD at %s: before %s, after %s",
				dir, snapshotFormatValue(bv, bok), snapshotFormatValue(av, aok))
		case !aok:
			t.Errorf("read-only check: removed FETCH_HEAD at %s: before %s, after %s",
				dir, snapshotFormatValue(bv, bok), snapshotFormatValue(av, aok))
		default:
			t.Errorf("read-only check: rewritten FETCH_HEAD at %s: before %s, after %s",
				dir, snapshotFormatValue(bv, bok), snapshotFormatValue(av, aok))
		}
	}

	oldObjects := make(map[string]string)
	newObjects := make(map[string]string)
	for _, key := range objectKeys {
		parts := snapshotKeyParts(key)
		if len(parts) != 2 {
			continue
		}
		if val, ok := before[key]; ok {
			oldObjects[parts[1]] = val
		}
		if val, ok := after[key]; ok {
			newObjects[parts[1]] = val
		}
	}
	reachable := snapshotReachableObjects(after, allowedRef, targetReflogPath)
	oldObjectIDs := sortedMapKeys(oldObjects)
	for _, sha := range oldObjectIDs {
		typ := oldObjects[sha]
		if newTyp, ok := newObjects[sha]; !ok {
			t.Errorf("read-only check: object %s (%s): before present, after <absent>", sha, typ)
		} else if newTyp != typ {
			t.Errorf("read-only check: object %s: before %s, after %s", sha, strconv.Quote(typ), strconv.Quote(newTyp))
		}
	}
	newObjectIDs := sortedMapKeys(newObjects)
	for _, sha := range newObjectIDs {
		if _, existed := oldObjects[sha]; existed {
			continue
		}
		if reachable[sha] {
			continue
		}
		typ := newObjects[sha]
		if typ == "commit" {
			t.Errorf("read-only check: extra commit %s: not reachable from refs/remotes/origin/%s or its reflog", sha, target)
			continue
		}
		t.Errorf("read-only check: unexpected new object %s (%s): not reachable from refs/remotes/origin/%s or its reflog", sha, typ, target)
	}

	oldObjFiles := make(map[string]string)
	newObjFiles := make(map[string]string)
	for _, key := range objFileKeys {
		parts := snapshotKeyParts(key)
		if len(parts) != 2 {
			continue
		}
		if val, ok := before[key]; ok {
			oldObjFiles[parts[1]] = val
		}
		if val, ok := after[key]; ok {
			newObjFiles[parts[1]] = val
		}
	}
	packBases := make(map[string]bool)
	for path := range oldObjFiles {
		if base, _, ok := snapshotPackFileInfo(path); ok {
			packBases[base] = true
		}
	}
	objFilePaths := make(map[string]bool)
	for path := range oldObjFiles {
		objFilePaths[path] = true
	}
	for path := range newObjFiles {
		objFilePaths[path] = true
	}
	objFilePathsList := sortedMapKeys(objFilePaths)
	for _, path := range objFilePathsList {
		bv, bok := oldObjFiles[path]
		av, aok := newObjFiles[path]
		if bok && aok && bv == av {
			continue
		}
		if bok {
			t.Errorf("read-only check: object file %s: before %s, after %s",
				path, snapshotFormatValue(bv, bok), snapshotFormatValue(av, aok))
			continue
		}
		if base, suffix, ok := snapshotPackFileInfo(path); ok && !packBases[base] {
			if suffix != ".promisor" {
				continue
			}
			if _, hasNewPack := newObjFiles[base+".pack"]; hasNewPack {
				continue
			}
		}
		if objectID, ok := snapshotLooseObjectIDFromPath(path, commonDir); ok {
			if _, exists := newObjects[objectID]; exists {
				continue
			}
			t.Errorf("read-only check: unexpected new object file %s: object %s is absent from the object database", path, objectID)
			continue
		}
		t.Errorf("read-only check: object file %s: before %s, after %s",
			path, snapshotFormatValue(bv, bok), snapshotFormatValue(av, aok))
	}
}

func snapshotUnionKeys(before, after Snapshot) []string {
	keys := make([]string, 0, len(before)+len(after))
	seen := make(map[string]bool, len(before)+len(after))
	for key := range before {
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	for key := range after {
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func snapshotReachableObjects(after Snapshot, allowedRef, targetReflogPath string) map[string]bool {
	seen := make(map[string]bool)
	var queue []string
	add := func(sha string) {
		if !snapshotIsHexSHA(sha) || strings.Trim(sha, "0") == "" || seen[sha] {
			return
		}
		seen[sha] = true
		queue = append(queue, sha)
	}
	if val, ok := after[allowedRef]; ok && !strings.HasPrefix(val, "symref:") {
		add(val)
	}
	if targetReflogPath != "" {
		if state, ok := after[snapshotKeyID(snapshotKeyGitFile, targetReflogPath)]; ok {
			if content, ok := snapshotRegularContent(state); ok {
				for _, line := range strings.Split(content, "\n") {
					if line == "" {
						continue
					}
					beforeTab, _, _ := strings.Cut(line, "\t")
					fields := strings.Fields(beforeTab)
					if len(fields) >= 2 {
						add(fields[0])
						add(fields[1])
					}
				}
			}
		}
	}
	for i := 0; i < len(queue); i++ {
		sha := queue[i]
		links := after[snapshotKeyID(snapshotKeyMeta, "link", sha)]
		for _, link := range strings.Fields(links) {
			add(link)
		}
	}
	return seen
}

func snapshotIsHexSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}

func snapshotRegularContent(state string) (string, bool) {
	rest, ok := strings.CutPrefix(state, "file:")
	if !ok {
		return "", false
	}
	_, content, ok := strings.Cut(rest, ":")
	if !ok {
		return "", false
	}
	return content, true
}

type snapshotWorktree struct {
	path string
	bare bool
}

func snapshotWorktrees(t testing.TB, gitPath, dir string) []snapshotWorktree {
	t.Helper()
	out := snapshotRunGit(t, gitPath, dir, "worktree", "list", "--porcelain", "-z")
	list := snapshotParseWorktrees(out)
	if len(list) == 0 {
		t.Fatalf("snapshot: no worktrees listed for %s", dir)
	}
	return list
}

func snapshotParseWorktrees(out string) []snapshotWorktree {
	var list []snapshotWorktree
	var cur snapshotWorktree
	started := false
	flush := func() {
		if started {
			list = append(list, cur)
			cur = snapshotWorktree{}
			started = false
		}
	}
	for _, line := range strings.Split(out, "\x00") {
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur = snapshotWorktree{path: strings.TrimPrefix(line, "worktree ")}
			started = true
		case line == "bare" && started:
			cur.bare = true
		}
	}
	flush()
	return list
}

// snapshotCommonDir derives the common git directory from the first worktree
// entry without a rev-parse process, falling back to rev-parse for layouts the
// worktree path cannot describe. For a bare repository cloned to proj/.git,
// worktree list reports proj.
func snapshotCommonDir(t testing.TB, gitPath, dir string, worktrees []snapshotWorktree) string {
	t.Helper()
	if len(worktrees) > 0 {
		first := worktrees[0]
		path := filepath.Clean(first.path)
		if first.bare {
			if snapshotLooksLikeGitDir(path) {
				return path
			}
			dotGit := filepath.Join(path, ".git")
			if snapshotLooksLikeGitDir(dotGit) {
				return filepath.Clean(dotGit)
			}
		} else {
			dotGit := filepath.Join(path, ".git")
			info, err := os.Stat(dotGit)
			switch {
			case err == nil && info.IsDir():
				return filepath.Clean(dotGit)
			case err == nil && info.Mode().IsRegular():
				if common, ok := snapshotGitDirFileCommon(dotGit); ok {
					return common
				}
			case errors.Is(err, os.ErrNotExist):
				if snapshotLooksLikeGitDir(path) {
					return path
				}
			}
		}
	}
	out := strings.TrimSpace(snapshotRunGit(t, gitPath, dir, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	if out == "" {
		t.Fatalf("snapshot: empty common dir for %s", dir)
	}
	return filepath.Clean(out)
}

func snapshotGitDirFileCommon(dotGit string) (string, bool) {
	data, err := os.ReadFile(dotGit) //nolint:gosec // Reads git metadata from a test repository.
	if err != nil {
		return "", false
	}
	line := snapshotTrimNewline(string(data))
	rest, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return "", false
	}
	target := strings.TrimPrefix(rest, " ")
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(dotGit), target)
	}
	target = filepath.Clean(target)
	if data, err := os.ReadFile(filepath.Join(target, "commondir")); err == nil { //nolint:gosec // Reads git metadata from a test repository.
		common := snapshotTrimNewline(string(data))
		if common != "" {
			if !filepath.IsAbs(common) {
				common = filepath.Join(target, common)
			}
			return filepath.Clean(common), true
		}
	}
	return target, true
}

func snapshotLooksLikeGitDir(path string) bool {
	info, err := os.Stat(filepath.Join(path, "HEAD"))
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	info, err = os.Stat(filepath.Join(path, "objects"))
	return err == nil && info.IsDir()
}

func snapshotResolveRealWorktree(t testing.TB, gitPath, dir, commonDir string) string {
	t.Helper()
	if out, _, err := snapshotExecGit(gitPath, "", "", "--git-dir="+commonDir, "config", "--path", "--get", "core.worktree"); err == nil {
		target := strings.TrimSuffix(out, "\n")
		if target != "" {
			if !filepath.IsAbs(target) {
				target = filepath.Join(commonDir, target)
			}
			return filepath.Clean(target)
		}
	}
	out, _, err := snapshotExecGit(gitPath, dir, "", "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil || filepath.Clean(strings.TrimSuffix(out, "\n")) != commonDir {
		return ""
	}
	out, _, err = snapshotExecGit(gitPath, dir, "", "rev-parse", "--path-format=absolute", "--show-toplevel")
	if err != nil {
		return ""
	}
	path := strings.TrimSuffix(out, "\n")
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

func snapshotTrimNewline(s string) string {
	return strings.TrimSuffix(s, "\n")
}

func snapshotAdminDirs(t testing.TB, commonDir string) map[string]string {
	t.Helper()
	adminDirs := make(map[string]string)
	base := filepath.Join(commonDir, "worktrees")
	entries, err := os.ReadDir(base)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return adminDirs
		}
		t.Fatalf("snapshot: read %s: %v", base, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		adminDir := filepath.Join(base, entry.Name())
		data, err := os.ReadFile(filepath.Join(adminDir, "gitdir")) //nolint:gosec // Reads git metadata from a test repository.
		if err != nil {
			continue
		}
		target := snapshotTrimNewline(string(data))
		if !filepath.IsAbs(target) {
			target = filepath.Join(adminDir, target)
		}
		wtPath := filepath.Clean(filepath.Dir(target))
		adminDirs[wtPath] = adminDir
	}
	return adminDirs
}

func snapshotWorktreeGitDir(wtPath, commonDir string, bare bool, adminDirs map[string]string) string {
	if bare || wtPath == commonDir {
		return commonDir
	}
	if adminDir, ok := adminDirs[wtPath]; ok {
		return adminDir
	}
	dotGit := filepath.Join(wtPath, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return ""
	}
	if info.IsDir() {
		return filepath.Clean(dotGit)
	}
	if info.Mode().IsRegular() {
		data, err := os.ReadFile(dotGit) //nolint:gosec // Reads git metadata from a test repository.
		if err != nil {
			return ""
		}
		line := snapshotTrimNewline(string(data))
		if rest, ok := strings.CutPrefix(line, "gitdir:"); ok {
			target := strings.TrimPrefix(rest, " ")
			if !filepath.IsAbs(target) {
				target = filepath.Join(wtPath, target)
			}
			return filepath.Clean(target)
		}
	}
	return ""
}

func snapshotAddFetchHead(t testing.TB, snap Snapshot, gitDir string) {
	t.Helper()
	path := filepath.Join(gitDir, "FETCH_HEAD")
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		state := snapshotPathState(t, path, info)
		if info.Mode().IsRegular() {
			state = fmt.Sprintf("mtime=%d;%s", info.ModTime().UnixNano(), state)
		}
		snap[snapshotKeyID(snapshotKeyFetchHead, gitDir)] = state
	case errors.Is(err, os.ErrNotExist):
	default:
		t.Fatalf("snapshot: inspect FETCH_HEAD in %s: %v", gitDir, err)
	}
}

// snapshotAddIndex parses ls-files --stage --debug -z, where each path is
// followed by a NUL and the entry's metadata, which ends with its flags line.
func snapshotAddIndex(t testing.TB, snap Snapshot, wtPath string, run func(...string) string) {
	t.Helper()
	out := run("ls-files", "--stage", "--debug", "-z")
	parts := strings.Split(out, snapshotKeySep)
	if len(parts) < 2 {
		if out != "" {
			t.Fatalf("snapshot: malformed ls-files --stage --debug output in %s", wtPath)
		}
		return
	}
	header := parts[0]
	for i := 1; i < len(parts); i++ {
		part := parts[i]
		const flagsPrefix = "flags: "
		idx := strings.Index(part, flagsPrefix)
		if idx < 0 {
			t.Fatalf("snapshot: no index flags for %q in %s", header, wtPath)
		}
		lineStart := idx + len(flagsPrefix)
		lineEnd := strings.IndexByte(part[lineStart:], '\n')
		if lineEnd < 0 {
			t.Fatalf("snapshot: malformed index flags for %q in %s", header, wtPath)
		}
		flag := strings.TrimSpace(part[lineStart : lineStart+lineEnd])
		meta, path, ok := strings.Cut(header, "\t")
		if !ok {
			t.Fatalf("snapshot: malformed index entry %q in %s", header, wtPath)
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			t.Fatalf("snapshot: malformed index metadata %q in %s", meta, wtPath)
		}
		mode, object, stage := fields[0], fields[1], fields[2]
		snap[snapshotKeyID(snapshotKeyIndex, wtPath, stage, path)] = mode + " " + object + " flags=" + flag
		rest := part[lineStart+lineEnd+1:]
		if i < len(parts)-1 {
			if rest == "" {
				t.Fatalf("snapshot: missing index entry after flags in %s", wtPath)
			}
			header = rest
		} else if rest != "" {
			t.Fatalf("snapshot: trailing index metadata in %s", wtPath)
		}
	}
}

func snapshotAddWorktreeFiles(t testing.TB, snap Snapshot, wtPath string) {
	t.Helper()
	snapshotAddFiles(t, snap, wtPath, true)
}

func snapshotAddDirectoryFiles(t testing.TB, snap Snapshot, root string) {
	t.Helper()
	snapshotAddFiles(t, snap, root, false)
}

func snapshotAddFiles(t testing.TB, snap Snapshot, wtPath string, skipDotGit bool) {
	t.Helper()
	err := filepath.WalkDir(wtPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			t.Fatalf("snapshot: walk %s: %v", path, err)
		}
		if path == wtPath {
			info, statErr := os.Lstat(wtPath)
			if statErr != nil {
				t.Fatalf("snapshot: inspect %s: %v", wtPath, statErr)
			}
			snap[snapshotKeyID(snapshotKeyFile, wtPath, ".")] = snapshotPathState(t, wtPath, info)
			return nil
		}
		rel, err := filepath.Rel(wtPath, path)
		if err != nil {
			t.Fatalf("snapshot: relative path for %s: %v", path, err)
		}
		if skipDotGit && rel == ".git" && d.IsDir() {
			return filepath.SkipDir
		}
		info, statErr := os.Lstat(path)
		if statErr != nil {
			t.Fatalf("snapshot: inspect %s: %v", path, statErr)
		}
		snap[snapshotKeyID(snapshotKeyFile, wtPath, filepath.ToSlash(rel))] = snapshotPathState(t, path, info)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot: walk worktree %s: %v", wtPath, err)
	}
}

func snapshotPathState(t testing.TB, path string, info fs.FileInfo) string {
	t.Helper()
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			t.Fatalf("snapshot: read symlink %s: %v", path, err)
		}
		return "symlink:" + target
	case info.Mode().IsRegular():
		data, err := os.ReadFile(path) //nolint:gosec // Reads a file inside a test repository.
		if err != nil {
			t.Fatalf("snapshot: read %s: %v", path, err)
		}
		return fmt.Sprintf("file:%04o:%s", info.Mode().Perm(), data)
	case info.IsDir():
		return fmt.Sprintf("dir:%04o", info.Mode().Perm())
	default:
		return "mode:" + info.Mode().String()
	}
}

func snapshotAddGitFiles(t testing.TB, snap Snapshot, commonDir string, gitDirs []string, indexPaths, fetchHeadPaths map[string]bool) {
	t.Helper()
	objectsRoot := filepath.Join(commonDir, "objects")
	seen := make(map[string]bool)
	for _, root := range gitDirs {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				t.Fatalf("snapshot: walk %s: %v", path, err)
			}
			if d.IsDir() {
				if filepath.Clean(path) == filepath.Clean(objectsRoot) {
					return filepath.SkipDir
				}
				return nil
			}
			abs, err := filepath.Abs(path)
			if err != nil {
				t.Fatalf("snapshot: absolute path for %s: %v", path, err)
			}
			abs = filepath.Clean(abs)
			if seen[abs] {
				return nil
			}
			seen[abs] = true
			if indexPaths[abs] || fetchHeadPaths[abs] {
				return nil
			}
			info, err := os.Lstat(abs)
			if err != nil {
				t.Fatalf("snapshot: inspect %s: %v", abs, err)
			}
			snap[snapshotKeyID(snapshotKeyGitFile, abs)] = snapshotPathState(t, abs, info)
			return nil
		})
		if err != nil {
			t.Fatalf("snapshot: walk git dir %s: %v", root, err)
		}
	}
}

func snapshotAddObjects(t testing.TB, snap Snapshot, gitPath, dir, commonDir string) {
	t.Helper()
	objectsRoot := filepath.Join(commonDir, "objects")
	statInfo, statErr := os.Stat(objectsRoot)
	switch {
	case statErr == nil:
		if !statInfo.IsDir() {
			t.Fatalf("snapshot: objects path %s is not a directory", objectsRoot)
		}
		walkErr := filepath.WalkDir(objectsRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				t.Fatalf("snapshot: walk %s: %v", path, err)
			}
			if d.IsDir() {
				return nil
			}
			rel, relErr := filepath.Rel(objectsRoot, path)
			if relErr != nil {
				t.Fatalf("snapshot: relative path for %s: %v", path, relErr)
			}
			rel = filepath.ToSlash(rel)
			fileInfo, infoErr := os.Lstat(path)
			if infoErr != nil {
				t.Fatalf("snapshot: inspect %s: %v", path, infoErr)
			}
			abs, absErr := filepath.Abs(path)
			if absErr != nil {
				t.Fatalf("snapshot: absolute path for %s: %v", path, absErr)
			}
			if snapshotIsObjectStorageFile(rel) {
				data, readErr := os.ReadFile(path) //nolint:gosec // Reads an object file in a test repository.
				if readErr != nil {
					t.Fatalf("snapshot: read %s: %v", path, readErr)
				}
				sum := sha256.Sum256(data)
				snap[snapshotKeyID(snapshotKeyObjFile, filepath.Clean(abs))] = fmt.Sprintf("file:%04o:%x", fileInfo.Mode().Perm(), sum)
				return nil
			}
			snap[snapshotKeyID(snapshotKeyGitFile, filepath.Clean(abs))] = snapshotPathState(t, path, fileInfo)
			return nil
		})
		if walkErr != nil {
			t.Fatalf("snapshot: walk objects %s: %v", objectsRoot, walkErr)
		}
	case errors.Is(statErr, os.ErrNotExist):
	default:
		t.Fatalf("snapshot: inspect objects %s: %v", objectsRoot, statErr)
	}

	batch := snapshotRunGit(t, gitPath, dir, "cat-file", "--batch-all-objects", "--batch")
	snapshotAddObjectsFromBatch(t, snap, batch)
}

func snapshotAddObjectsFromBatch(t testing.TB, snap Snapshot, batch string) {
	t.Helper()
	data := []byte(batch)
	pos := 0
	for pos < len(data) {
		nl := bytes.IndexByte(data[pos:], '\n')
		if nl < 0 {
			t.Fatalf("snapshot: malformed cat-file batch output")
		}
		header := string(data[pos : pos+nl])
		pos += nl + 1
		fields := strings.Fields(header)
		if len(fields) != 3 {
			t.Fatalf("snapshot: malformed cat-file header %q", header)
		}
		sha, typ := fields[0], fields[1]
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 {
			t.Fatalf("snapshot: malformed cat-file size %q", header)
		}
		if pos+size > len(data) {
			t.Fatalf("snapshot: truncated cat-file content for %s", sha)
		}
		content := data[pos : pos+size]
		pos += size
		if pos < len(data) && data[pos] == '\n' {
			pos++
		}
		snap[snapshotKeyID(snapshotKeyObject, sha)] = typ
		if typ == "blob" {
			continue
		}
		links := snapshotObjectLinks(t, typ, content, len(sha)/2)
		if len(links) > 0 {
			snap[snapshotKeyID(snapshotKeyMeta, "link", sha)] = strings.Join(links, " ")
		}
	}
}

func snapshotObjectLinks(t testing.TB, typ string, content []byte, hashBytes int) []string {
	t.Helper()
	var links []string
	switch typ {
	case "commit":
		for _, line := range strings.Split(string(content), "\n") {
			if line == "" {
				break
			}
			if rest, ok := strings.CutPrefix(line, "tree "); ok {
				links = append(links, rest)
			} else if rest, ok := strings.CutPrefix(line, "parent "); ok {
				links = append(links, rest)
			}
		}
	case "tree":
		links = snapshotTreeLinks(t, content, hashBytes)
	case "tag":
		for _, line := range strings.Split(string(content), "\n") {
			if line == "" {
				break
			}
			if rest, ok := strings.CutPrefix(line, "object "); ok {
				links = append(links, rest)
				break
			}
		}
	}
	return links
}

func snapshotTreeLinks(t testing.TB, content []byte, hashBytes int) []string {
	t.Helper()
	var links []string
	pos := 0
	for pos < len(content) {
		space := bytes.IndexByte(content[pos:], ' ')
		if space < 0 {
			t.Fatalf("snapshot: malformed tree object")
		}
		rest := pos + space + 1
		nul := bytes.IndexByte(content[rest:], 0)
		if nul < 0 {
			t.Fatalf("snapshot: malformed tree entry")
		}
		hashStart := rest + nul + 1
		if hashStart+hashBytes > len(content) {
			t.Fatalf("snapshot: truncated tree entry")
		}
		links = append(links, fmt.Sprintf("%x", content[hashStart:hashStart+hashBytes]))
		pos = hashStart + hashBytes
	}
	return links
}

func snapshotIsObjectStorageFile(rel string) bool {
	if _, ok := snapshotLooseObjectID(rel); ok {
		return true
	}
	if _, _, ok := snapshotPackFileInfo(rel); ok {
		return true
	}
	return false
}

func snapshotLooseObjectID(rel string) (string, bool) {
	rel = filepath.ToSlash(rel)
	dir, name, ok := strings.Cut(rel, "/")
	if !ok || len(dir) != 2 || (len(name) != 38 && len(name) != 62) {
		return "", false
	}
	if !snapshotAllHex(dir) || !snapshotAllHex(name) {
		return "", false
	}
	return dir + name, true
}

func snapshotAllHex(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}

func snapshotPackFileInfo(path string) (base, suffix string, ok bool) {
	clean := filepath.ToSlash(filepath.Clean(path))
	slash := strings.LastIndex(clean, "/")
	if slash < 0 {
		return "", "", false
	}
	dirPart := clean[:slash]
	name := clean[slash+1:]
	if filepath.Base(dirPart) != "pack" || !strings.HasPrefix(name, "pack-") {
		return "", "", false
	}
	rest := strings.TrimPrefix(name, "pack-")
	dot := strings.LastIndex(rest, ".")
	if dot < 0 {
		return "", "", false
	}
	hash := rest[:dot]
	suffix = rest[dot:]
	if (len(hash) != 40 && len(hash) != 64) || !snapshotAllHex(hash) {
		return "", "", false
	}
	switch suffix {
	case ".pack", ".idx", ".rev", ".promisor":
	default:
		return "", "", false
	}
	return clean[:slash+1] + "pack-" + hash, suffix, true
}

func snapshotLooseObjectIDFromPath(path, commonDir string) (string, bool) {
	if commonDir == "" {
		return "", false
	}
	rel, err := filepath.Rel(filepath.Join(commonDir, "objects"), path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return snapshotLooseObjectID(rel)
}

func snapshotAddRefs(t testing.TB, snap Snapshot, gitPath, dir string) {
	t.Helper()
	out := snapshotRunGit(t, gitPath, dir, "for-each-ref", "--format=%(refname)%09%(objectname)%09%(symref)")
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 {
			t.Fatalf("snapshot: malformed for-each-ref line %q", line)
		}
		name, object, symref := fields[0], fields[1], fields[2]
		value := object
		if symref != "" {
			value = "symref:" + symref
		}
		snap[snapshotKeyID(snapshotKeyRef, name)] = value
	}
}

func snapshotKeyKind(key string) string {
	kind, _, _ := strings.Cut(key, snapshotKeySep)
	return kind
}

func snapshotKeyParts(key string) []string {
	return strings.Split(key, snapshotKeySep)
}

func snapshotKeyID(parts ...string) string {
	return strings.Join(parts, snapshotKeySep)
}

func snapshotLabel(key, commonDir string) string {
	parts := snapshotKeyParts(key)
	switch parts[0] {
	case snapshotKeyRef:
		if len(parts) == 2 {
			return "ref " + parts[1]
		}
	case snapshotKeyHead:
		if len(parts) == 2 {
			return "HEAD " + parts[1]
		}
	case snapshotKeyWorktree:
		if len(parts) == 2 {
			return "worktree " + parts[1]
		}
	case snapshotKeyIndex:
		if len(parts) == 4 {
			return fmt.Sprintf("index %s stage %s %s", parts[1], parts[2], parts[3])
		}
	case snapshotKeyFile:
		if len(parts) == 3 {
			return "file " + filepath.Join(parts[1], filepath.FromSlash(parts[2]))
		}
	case snapshotKeyGitFile:
		if len(parts) == 2 {
			if commonDir != "" && filepath.Clean(parts[1]) == filepath.Clean(filepath.Join(commonDir, "config")) {
				return "config " + parts[1]
			}
			return "git file " + parts[1]
		}
	case snapshotKeyFetchHead:
		if len(parts) == 2 {
			return "FETCH_HEAD " + parts[1]
		}
	case snapshotKeyObject:
		if len(parts) == 2 {
			return "object " + parts[1]
		}
	case snapshotKeyObjFile:
		if len(parts) == 2 {
			return "object file " + parts[1]
		}
	}
	return key
}

func snapshotFormatValue(value string, present bool) string {
	if !present {
		return "<absent>"
	}
	return strconv.Quote(value)
}

func snapshotRunGit(t testing.TB, gitPath, dir string, args ...string) string {
	t.Helper()
	return snapshotRunGitInput(t, gitPath, dir, "", args...)
}

func snapshotRunGitGitDir(t testing.TB, gitPath, gitDir string, args ...string) string {
	t.Helper()
	all := append([]string{"--git-dir=" + gitDir}, args...)
	return snapshotRunGitInput(t, gitPath, "", "", all...)
}

func snapshotRunGitInput(t testing.TB, gitPath, dir, input string, args ...string) string {
	t.Helper()
	stdout, stderr, err := snapshotExecGit(gitPath, dir, input, args...)
	if err != nil {
		t.Fatalf("snapshot: git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr))
	}
	return stdout
}

func snapshotExecGit(gitPath, dir, input string, args ...string) (string, string, error) {
	cmdArgs := args
	if dir != "" {
		cmdArgs = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command(gitPath, cmdArgs...) //nolint:gosec // Runs git on a test repository.
	cmd.Env = snapshotGitEnv()
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func snapshotGitEnv() []string {
	env := make([]string, 0, len(os.Environ())+4)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "GIT_CEILING_DIRECTORIES" {
			env = append(env, entry)
			continue
		}
		if strings.HasPrefix(name, "GIT_") {
			continue
		}
		env = append(env, entry)
	}
	return append(env,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_TERMINAL_PROMPT=0",
	)
}
