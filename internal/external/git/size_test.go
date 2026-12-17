package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

func sizeStatMap(t *testing.T, stats []FileStat) map[string]FileStat {
	t.Helper()
	result := make(map[string]FileStat, len(stats))
	for _, stat := range stats {
		if _, duplicate := result[stat.Path]; duplicate {
			t.Fatalf("duplicate numstat entry for %q", stat.Path)
		}
		result[stat.Path] = stat
	}
	return result
}

func sizeCompareStats(t *testing.T, label string, got []FileStat, want map[string]FileStat) {
	t.Helper()
	gotMap := sizeStatMap(t, got)
	if !reflect.DeepEqual(gotMap, want) {
		t.Errorf("%s = %#v, want %#v", label, gotMap, want)
	}
}

func sizeAttrValues(generated, documentation, test string) map[string]string {
	return map[string]string{
		"linguist-generated":     generated,
		"linguist-documentation": documentation,
		"devflow-test":           test,
	}
}

// TestSizeVersion checks git version output parsing, fixed environment and failures.
func TestSizeVersion(t *testing.T) {
	ctx := context.Background()
	argsLog := filepath.Join(t.TempDir(), "args.log")
	envLog := filepath.Join(t.TempDir(), "env.log")
	script := writeFakeGit(t, "#!/bin/sh\n"+
		"printf 'BEGIN\\000' >> "+shellQuote(argsLog)+"\n"+
		"for arg in \"$@\"; do printf '%s\\000' \"$arg\" >> "+shellQuote(argsLog)+"; done\n"+
		"printf 'BEGIN\\000' >> "+shellQuote(envLog)+"\n"+
		"env | while IFS= read -r entry; do printf '%s\\000' \"$entry\" >> "+shellQuote(envLog)+"; done\n"+
		"printf 'git version 2.39.5\\n'\n")
	runner := New(Options{Git: script})
	got, err := runner.Version(ctx)
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if got != "2.39.5" {
		t.Errorf("Version = %q, want %q", got, "2.39.5")
	}
	argBlocks := readLogBlocks(t, argsLog)
	if len(argBlocks) != 1 {
		t.Fatalf("Version ran %d commands, want 1", len(argBlocks))
	}
	if !hasArg(argBlocks[0], "version") {
		t.Errorf("Version args = %q, want version", argBlocks[0])
	}
	envBlocks := readLogBlocks(t, envLog)
	if len(envBlocks) != 1 {
		t.Fatalf("Version recorded %d environments, want 1", len(envBlocks))
	}
	for _, want := range []string{"LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "GIT_OPTIONAL_LOCKS=0"} {
		if !hasArg(envBlocks[0], want) {
			t.Errorf("Version environment missing %q", want)
		}
	}

	plainScript := writeFakeGit(t, "#!/bin/sh\nprintf '2.40.1\\n'\n")
	if got, plainErr := New(Options{Git: plainScript}).Version(ctx); plainErr != nil || got != "2.40.1" {
		t.Errorf("Version without prefix = %q, %v; want 2.40.1, nil", got, plainErr)
	}

	failScript := writeFakeGit(t, "#!/bin/sh\nprintf 'fatal: version failed\\n' >&2\nexit 3\n")
	_, err = New(Options{Git: failScript}).Version(ctx)
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Version error = %v, want *ExitError", err)
	}
	if exitErr.Code != 3 || !strings.Contains(exitErr.Stderr, "version failed") {
		t.Errorf("Version ExitError = %+v, want exit code 3 with stderr", exitErr)
	}

	emptyScript := writeFakeGit(t, "#!/bin/sh\nexit 0\n")
	if _, err := New(Options{Git: emptyScript}).Version(ctx); err == nil || !startsInEnglish(err.Error()) {
		t.Errorf("Version empty output error = %v, want English error", err)
	}
}

// TestSizeCheckAttrsEmptyPaths checks CheckAttrs skips git when no paths are given.
func TestSizeCheckAttrsEmptyPaths(t *testing.T) {
	argsLog := filepath.Join(t.TempDir(), "args.log")
	runner := New(Options{Git: writeArgLogWrapper(t, argsLog)})
	for _, paths := range [][]string{nil, {}} {
		got, err := runner.CheckAttrs(context.Background(), filepath.Join(t.TempDir(), "missing"), nil, "not-hex", paths)
		if err != nil {
			t.Fatalf("CheckAttrs(empty paths) error = %v", err)
		}
		if len(got) != 0 {
			t.Errorf("CheckAttrs(empty paths) = %v, want empty", got)
		}
	}
	if blocks := readArgLog(t, argsLog); len(blocks) != 0 {
		t.Errorf("CheckAttrs(empty paths) ran git %d times: %q", len(blocks), blocks)
	}
}

// TestSizeMergeBase checks MergeBase for diverged, merged, unrelated and missing commits.
func TestSizeMergeBase(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/mergebase")
	clone := repo.Path()
	ctx := context.Background()
	runner := New(Options{})

	base := commitsRepo(t, repo, clone, "rev-parse", "HEAD")
	featureDir := repo.Worktree(clone, "feature")
	feature := repo.Commit(featureDir, map[string]string{"feature.txt": "feature\n"})
	mainCommit := repo.Commit(clone, map[string]string{"main.txt": "main\n"})

	if got, err := runner.MergeBase(ctx, clone, nil, mainCommit, feature); err != nil || got != base {
		t.Errorf("MergeBase(diverged) = %q, %v; want %q, nil", got, err, base)
	}
	if got, err := runner.MergeBase(ctx, clone, nil, mainCommit[:10], feature[:12]); err != nil || got != base {
		t.Errorf("MergeBase(short) = %q, %v; want %q, nil", got, err, base)
	}
	if got, err := runner.MergeBase(ctx, clone, nil, mainCommit, mainCommit); err != nil || got != mainCommit {
		t.Errorf("MergeBase(same) = %q, %v; want %q, nil", got, err, mainCommit)
	}

	mergeOut, err := repo.Git(clone, "merge", "--no-ff", "-q", "-m", "merge feature", feature)
	if err != nil {
		t.Fatalf("merge feature: %v: %s", err, mergeOut)
	}
	mergeTip := commitsRepo(t, repo, clone, "rev-parse", "HEAD")
	if mergeTip == mainCommit || mergeTip == feature {
		t.Fatalf("merge commit %s is not distinct", mergeTip)
	}
	if got, err := runner.MergeBase(ctx, clone, nil, mergeTip, feature); err != nil || got != feature {
		t.Errorf("MergeBase(merge, feature) = %q, %v; want %q, nil", got, err, feature)
	}
	if got, err := runner.MergeBase(ctx, clone, nil, mergeTip, mainCommit); err != nil || got != mainCommit {
		t.Errorf("MergeBase(merge, main) = %q, %v; want %q, nil", got, err, mainCommit)
	}

	orphan := commitsRawCommit(t, repo, clone, "", "Orphan Author <orphan@example.com>", "", []byte("orphan\n"))
	if got, err := runner.MergeBase(ctx, clone, nil, mainCommit, orphan); err != nil || got != "" {
		t.Errorf("MergeBase(no common ancestor) = %q, %v; want empty, nil", got, err)
	}

	missing := strings.Repeat("1", 40)
	if _, err := runner.MergeBase(ctx, clone, nil, mainCommit, missing); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), missing) {
		t.Errorf("MergeBase(missing tip) error = %v, want ErrMissing naming %s", err, missing)
	}
	if _, err := runner.MergeBase(ctx, clone, nil, missing, mainCommit); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), missing) {
		t.Errorf("MergeBase(missing base) error = %v, want ErrMissing naming %s", err, missing)
	}
	if _, err := runner.MergeBase(ctx, clone, nil, "not-hex", mainCommit); err == nil {
		t.Errorf("MergeBase(non-hex) error = nil, want error")
	}
	if _, err := runner.MergeBase(ctx, t.TempDir(), nil, mainCommit, feature); !errors.Is(err, ErrNotRepo) {
		t.Errorf("MergeBase(non-repo) error = %v, want ErrNotRepo", err)
	}
	if _, err := runner.MergeBase(ctx, clone, []string{t.TempDir()}, mainCommit, feature); !errors.Is(err, ErrNotRepo) {
		t.Errorf("MergeBase(bad alternate) error = %v, want ErrNotRepo", err)
	}
}

// TestSizeNumstatRealGit checks Numstat against real git for renames, binaries, empty files and unusual paths.
func TestSizeNumstatRealGit(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/numstat")
	clone := repo.Path()
	ctx := context.Background()
	runner := New(Options{})

	base := repo.Commit(clone, map[string]string{
		"modify.txt":             "one\ntwo\n",
		"delete.txt":             "bye\n",
		"rename-pure-source.txt": "pure-a\npure-b\npure-c\npure-d\npure-e\n",
		"rename-edit-source.txt": "edit-a\nedit-b\nedit-c\nedit-d\nedit-e\nedit-f\nedit-g\nedit-h\nedit-i\nedit-j\n",
		"binary.dat":             string([]byte{0x00, 0x01, 0x02, 0x03}),
		"space name.txt":         "space\n",
		"café.txt":               "accents\n",
		"line\nbreak.txt":        "newline\n",
	})
	commitsRepo(t, repo, clone, "rm", "-q", "--", "delete.txt")
	commitsRepo(t, repo, clone, "mv", "rename-pure-source.txt", "renamed-pure.txt")
	commitsRepo(t, repo, clone, "mv", "rename-edit-source.txt", "renamed-edit.txt")
	tip := repo.Commit(clone, map[string]string{
		"modify.txt":       "one\nTWO\nthree\n",
		"renamed-edit.txt": "edit-a\nEDIT-B\nedit-c\nEDIT-D\nedit-e\nedit-f\nedit-g\nedit-h\nedit-i\nedit-j\n",
		"binary.dat":       string([]byte{0x00, 0x09, 0x08}),
		"space name.txt":   "space changed\n",
		"café.txt":         "accents changed\n",
		"line\nbreak.txt":  "newline changed\n",
		"added.txt":        "added-1\nadded-2\n",
		"empty-added.txt":  "",
	})

	stats, err := runner.Numstat(ctx, clone, nil, base, tip)
	if err != nil {
		t.Fatalf("Numstat: %v", err)
	}
	want := map[string]FileStat{
		"added.txt":        {Path: "added.txt", Added: 2},
		"binary.dat":       {Path: "binary.dat", Binary: true},
		"café.txt":         {Path: "café.txt", Added: 1, Deleted: 1},
		"delete.txt":       {Path: "delete.txt", Deleted: 1},
		"empty-added.txt":  {Path: "empty-added.txt"},
		"line\nbreak.txt":  {Path: "line\nbreak.txt", Added: 1, Deleted: 1},
		"modify.txt":       {Path: "modify.txt", Added: 2, Deleted: 1},
		"renamed-edit.txt": {Path: "renamed-edit.txt", OldPath: "rename-edit-source.txt", Added: 2, Deleted: 2},
		"renamed-pure.txt": {Path: "renamed-pure.txt", OldPath: "rename-pure-source.txt"},
		"space name.txt":   {Path: "space name.txt", Added: 1, Deleted: 1},
	}
	sizeCompareStats(t, "Numstat", stats, want)
	for _, old := range []string{"rename-pure-source.txt", "rename-edit-source.txt"} {
		if _, ok := sizeStatMap(t, stats)[old]; ok {
			t.Errorf("Numstat split rename into separate entry for old path %q", old)
		}
	}

	empty, err := runner.Numstat(ctx, clone, nil, base, base)
	if err != nil {
		t.Fatalf("Numstat(base, base): %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("Numstat(base, base) = %v, want empty", empty)
	}

	if _, err := runner.Numstat(ctx, t.TempDir(), nil, base, tip); !errors.Is(err, ErrNotRepo) {
		t.Errorf("Numstat(non-repo) error = %v, want ErrNotRepo", err)
	}
	if _, err := runner.Numstat(ctx, clone, nil, "not-hex", tip); err == nil {
		t.Errorf("Numstat(non-hex base) error = nil, want error")
	}
	missing := strings.Repeat("2", 40)
	if _, err := runner.Numstat(ctx, clone, nil, base, missing); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), missing) {
		t.Errorf("Numstat(missing tip) error = %v, want ErrMissing naming %s", err, missing)
	}
	if _, err := runner.Numstat(ctx, clone, nil, missing, tip); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), missing) {
		t.Errorf("Numstat(missing base) error = %v, want ErrMissing naming %s", err, missing)
	}
	if _, err := runner.Numstat(ctx, clone, []string{t.TempDir()}, base, tip); !errors.Is(err, ErrNotRepo) {
		t.Errorf("Numstat(bad alternate) error = %v, want ErrNotRepo", err)
	}
}

// TestSizeFixedConfig checks Numstat and CheckAttrs ignore hostile user config, attributes and environment.
func TestSizeFixedConfig(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/fixed")
	clone := repo.Path()
	ctx := context.Background()
	runner := New(Options{})

	base := repo.Commit(clone, map[string]string{
		".gitattributes": "*.txt diff=evil\n",
		"code.txt":       "a\nb\nc\n",
		"gone.txt":       "x\n",
		"renamed.txt":    "rename-1\nrename-2\nrename-3\nrename-4\n",
		"binary.bin":     string([]byte{0x00, 0x01, 0x02, 0x03}),
	})
	commitsRepo(t, repo, clone, "rm", "-q", "--", "gone.txt")
	commitsRepo(t, repo, clone, "mv", "renamed.txt", "moved.txt")
	tip := repo.Commit(clone, map[string]string{
		"code.txt":   "a\nB\nc\nd\n",
		"binary.bin": string([]byte{0x00, 0x01, 0x02, 0x03, 0x04}),
		"added.txt":  "new\n",
	})
	wantStats := map[string]FileStat{
		"added.txt":  {Path: "added.txt", Added: 1},
		"binary.bin": {Path: "binary.bin", Binary: true},
		"code.txt":   {Path: "code.txt", Added: 2, Deleted: 1},
		"gone.txt":   {Path: "gone.txt", Deleted: 1},
		"moved.txt":  {Path: "moved.txt", OldPath: "renamed.txt"},
	}
	cleanStats, err := runner.Numstat(ctx, clone, nil, base, tip)
	if err != nil {
		t.Fatalf("clean Numstat: %v", err)
	}
	sizeCompareStats(t, "clean Numstat", cleanStats, wantStats)
	attrPaths := []string{"code.txt", "added.txt", "moved.txt"}
	cleanAttrs, err := runner.CheckAttrs(ctx, clone, nil, tip, attrPaths)
	if err != nil {
		t.Fatalf("clean CheckAttrs: %v", err)
	}

	hostileDir := t.TempDir()
	marker := filepath.Join(hostileDir, "ran")
	script := "#!/bin/sh\nprintf ran >> " + shellQuote(marker) + "\nexit 0\n"
	extScript := writeScript(t, hostileDir, "ext.sh", script)
	textconvScript := writeScript(t, hostileDir, "textconv.sh", script)
	hostileAttrText := "* binary\n* linguist-generated\n* linguist-documentation\n* devflow-test\n"
	hostileAttrs := filepath.Join(hostileDir, "attributes")
	if writeErr := os.WriteFile(hostileAttrs, []byte(hostileAttrText), 0o600); writeErr != nil {
		t.Fatalf("write hostile attributes: %v", writeErr)
	}
	missingOrder := filepath.Join(hostileDir, "missing-order-file")
	for _, config := range [][2]string{
		{"core.attributesFile", hostileAttrs},
		{"core.bigFileThreshold", "1"},
		{"diff.external", extScript},
		{"diff.evil.command", extScript},
		{"diff.evil.textconv", textconvScript},
		{"diff.evil.binary", "true"},
		{"diff.renames", "false"},
		{"diff.noprefix", "true"},
		{"diff.algorithm", "patience"},
		{"diff.renameLimit", "1"},
		{"diff.orderFile", missingOrder},
	} {
		commitsRepo(t, repo, clone, "config", config[0], config[1])
	}

	globalPath := os.Getenv("GIT_CONFIG_GLOBAL")
	globalData, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatalf("read global git config: %v", err)
	}
	hostileGlobal := filepath.Join(hostileDir, "gitconfig")
	var globalConfig strings.Builder
	globalConfig.Write(globalData)
	fmt.Fprintf(&globalConfig, "[core]\n\tattributesFile = %s\n\tbigFileThreshold = 1\n", strconv.Quote(hostileAttrs))
	fmt.Fprintf(&globalConfig, "[diff]\n\texternal = %s\n\trenames = false\n\tnoprefix = true\n\talgorithm = histogram\n\trenameLimit = 1\n\torderFile = %s\n", strconv.Quote(extScript), strconv.Quote(missingOrder))
	fmt.Fprintf(&globalConfig, "[diff \"evil\"]\n\tcommand = %s\n\ttextconv = %s\n\tbinary = true\n", strconv.Quote(extScript), strconv.Quote(textconvScript))
	if writeErr := os.WriteFile(hostileGlobal, []byte(globalConfig.String()), 0o600); writeErr != nil {
		t.Fatalf("write hostile global git config: %v", writeErr)
	}
	hostileSystem := filepath.Join(hostileDir, "system-config")
	if writeErr := os.WriteFile(hostileSystem, []byte(fmt.Sprintf("[core]\n\tattributesFile = %s\n\tbigFileThreshold = 1\n", strconv.Quote(hostileAttrs))), 0o600); writeErr != nil {
		t.Fatalf("write hostile system git config: %v", writeErr)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", hostileGlobal)
	t.Setenv("GIT_CONFIG_SYSTEM", hostileSystem)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	t.Setenv("GIT_EXTERNAL_DIFF", extScript)
	t.Setenv("GIT_ATTR_NOSYSTEM", "0")

	xdgAttrs := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "git", "attributes")
	originalXDG, err := os.ReadFile(xdgAttrs)
	if err != nil {
		t.Fatalf("read global attributes: %v", err)
	}
	t.Cleanup(func() {
		if restoreErr := os.WriteFile(xdgAttrs, originalXDG, 0o600); restoreErr != nil {
			t.Errorf("restore global attributes: %v", restoreErr)
		}
	})
	if writeErr := os.WriteFile(xdgAttrs, []byte(hostileAttrText), 0o600); writeErr != nil {
		t.Fatalf("write hostile global attributes: %v", writeErr)
	}

	repo.Edit(clone, func() {
		if editErr := os.WriteFile(filepath.Join(clone, ".gitattributes"), []byte("* binary\n"), 0o600); editErr != nil {
			t.Fatalf("modify worktree .gitattributes: %v", editErr)
		}
		infoDir := filepath.Join(clone, ".git", "info")
		if editErr := os.MkdirAll(infoDir, 0o700); editErr != nil {
			t.Fatalf("create info dir: %v", editErr)
		}
		if editErr := os.WriteFile(filepath.Join(infoDir, "attributes"), []byte("*.txt binary\n"), 0o600); editErr != nil {
			t.Fatalf("write info attributes: %v", editErr)
		}
	})
	rawOut, err := exec.Command("git", "-C", clone, "check-attr", "--source="+tip, "linguist-generated", "--", "code.txt").CombinedOutput()
	if err != nil || !strings.Contains(string(rawOut), "set") {
		t.Fatalf("hostile attribute fixture was not active in git: %v, %q", err, rawOut)
	}

	hostileStats, err := runner.Numstat(ctx, clone, nil, base, tip)
	if err != nil {
		t.Fatalf("hostile Numstat: %v", err)
	}
	sizeCompareStats(t, "hostile Numstat", hostileStats, wantStats)
	hostileAttrResult, err := runner.CheckAttrs(ctx, clone, nil, tip, attrPaths)
	if err != nil {
		t.Fatalf("hostile CheckAttrs: %v", err)
	}
	if !reflect.DeepEqual(hostileAttrResult, cleanAttrs) {
		t.Errorf("hostile CheckAttrs = %#v, want %#v", hostileAttrResult, cleanAttrs)
	}
	if pathExists(marker) {
		t.Errorf("external diff or textconv program ran; marker %s exists", marker)
	}
}

// TestSizeCheckAttrs checks CheckAttrs reads attributes from the tip tree and ignores worktree, info and user files.
func TestSizeCheckAttrs(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/attrs")
	clone := repo.Path()
	ctx := context.Background()

	base := repo.Commit(clone, map[string]string{
		".gitattributes":     "*.gen linguist-documentation\n*.txt linguist-generated\n",
		"sub/.gitattributes": "*.md linguist-documentation\n",
		"top.gen":            "top\n",
		"note.txt":           "note\n",
		"sub/readme.md":      "readme\n",
	})
	tip := repo.Commit(clone, map[string]string{
		".gitattributes":     "*.gen linguist-generated\n*.txt linguist-documentation\noverride.gen -linguist-generated\nflag.txt linguist-generated=true\noff.txt linguist-generated=false\n",
		"sub/.gitattributes": "*.md devflow-test\nsub.txt devflow-test\n",
		"sub/readme.md":      "readme\n",
		"sub/sub.txt":        "sub\n",
		"sub/deep/note.md":   "deep\n",
		"override.gen":       "override\n",
		"flag.txt":           "flag\n",
		"off.txt":            "off\n",
		"unmarked.go":        "package unmarked\n",
		"line\nbreak.txt":    "line\n",
	})
	paths := []string{
		"top.gen", "note.txt", "override.gen", "flag.txt", "off.txt",
		"sub/readme.md", "sub/sub.txt", "sub/deep/note.md", "unmarked.go", "line\nbreak.txt",
	}
	want := map[string]map[string]string{
		"top.gen":          sizeAttrValues("set", "unspecified", "unspecified"),
		"note.txt":         sizeAttrValues("unspecified", "set", "unspecified"),
		"override.gen":     sizeAttrValues("unset", "unspecified", "unspecified"),
		"flag.txt":         sizeAttrValues("true", "set", "unspecified"),
		"off.txt":          sizeAttrValues("false", "set", "unspecified"),
		"sub/readme.md":    sizeAttrValues("unspecified", "unspecified", "set"),
		"sub/sub.txt":      sizeAttrValues("unspecified", "set", "set"),
		"sub/deep/note.md": sizeAttrValues("unspecified", "unspecified", "set"),
		"unmarked.go":      sizeAttrValues("unspecified", "unspecified", "unspecified"),
		"line\nbreak.txt":  sizeAttrValues("unspecified", "set", "unspecified"),
	}

	argsLog := filepath.Join(t.TempDir(), "args.log")
	runner := New(Options{Git: writeArgLogWrapper(t, argsLog)})
	got, err := runner.CheckAttrs(ctx, clone, nil, tip, paths)
	if err != nil {
		t.Fatalf("CheckAttrs(tip): %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CheckAttrs(tip) = %#v, want %#v", got, want)
	}
	checkAttrsCalls := 0
	for _, args := range readArgLog(t, argsLog) {
		if !hasArg(args, "check-attr") {
			continue
		}
		checkAttrsCalls++
		if !hasArg(args, "--source="+tip) {
			t.Errorf("check-attr args missing --source=%s: %q", tip, args)
		}
		for _, attr := range []string{"linguist-generated", "linguist-documentation", "devflow-test"} {
			if !hasArg(args, attr) {
				t.Errorf("check-attr args missing attribute %q: %q", attr, args)
			}
		}
		for _, path := range paths {
			if !hasArg(args, path) {
				t.Errorf("check-attr args missing path %q: %q", path, args)
			}
		}
	}
	if checkAttrsCalls != 1 {
		t.Errorf("CheckAttrs ran %d check-attr commands, want 1", checkAttrsCalls)
	}

	baseGot, err := runner.CheckAttrs(ctx, clone, nil, base, []string{"top.gen", "note.txt", "sub/readme.md"})
	if err != nil {
		t.Fatalf("CheckAttrs(base): %v", err)
	}
	wantBase := map[string]map[string]string{
		"top.gen":       sizeAttrValues("unspecified", "set", "unspecified"),
		"note.txt":      sizeAttrValues("set", "unspecified", "unspecified"),
		"sub/readme.md": sizeAttrValues("unspecified", "set", "unspecified"),
	}
	if !reflect.DeepEqual(baseGot, wantBase) {
		t.Errorf("CheckAttrs(base) = %#v, want %#v", baseGot, wantBase)
	}

	commitsRepo(t, repo, clone, "checkout", "-q", base)
	afterCheckout, err := runner.CheckAttrs(ctx, clone, nil, tip, paths)
	if err != nil {
		t.Fatalf("CheckAttrs(after checkout): %v", err)
	}
	if !reflect.DeepEqual(afterCheckout, want) {
		t.Errorf("CheckAttrs(after checkout) = %#v, want %#v", afterCheckout, want)
	}

	repo.Edit(clone, func() {
		if editErr := os.WriteFile(filepath.Join(clone, ".gitattributes"), []byte("* linguist-generated\n"), 0o600); editErr != nil {
			t.Fatalf("modify worktree .gitattributes: %v", editErr)
		}
		if editErr := os.WriteFile(filepath.Join(clone, "sub", ".gitattributes"), []byte("* devflow-test\n"), 0o600); editErr != nil {
			t.Fatalf("modify nested worktree .gitattributes: %v", editErr)
		}
		infoDir := filepath.Join(clone, ".git", "info")
		if editErr := os.MkdirAll(infoDir, 0o700); editErr != nil {
			t.Fatalf("create info dir: %v", editErr)
		}
		if editErr := os.WriteFile(filepath.Join(infoDir, "attributes"), []byte("* linguist-generated\n* devflow-test\n"), 0o600); editErr != nil {
			t.Fatalf("write info attributes: %v", editErr)
		}
	})
	afterWorktree, err := runner.CheckAttrs(ctx, clone, nil, tip, paths)
	if err != nil {
		t.Fatalf("CheckAttrs(after worktree change): %v", err)
	}
	if !reflect.DeepEqual(afterWorktree, want) {
		t.Errorf("CheckAttrs(after worktree change) = %#v, want %#v", afterWorktree, want)
	}

	hostileDir := t.TempDir()
	hostileAttrs := filepath.Join(hostileDir, "attributes")
	if writeErr := os.WriteFile(hostileAttrs, []byte("* linguist-generated\n* linguist-documentation\n* devflow-test\n"), 0o600); writeErr != nil {
		t.Fatalf("write hostile attributes: %v", writeErr)
	}
	commitsRepo(t, repo, clone, "config", "core.attributesFile", hostileAttrs)
	globalPath := os.Getenv("GIT_CONFIG_GLOBAL")
	globalData, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatalf("read global git config: %v", err)
	}
	hostileGlobal := filepath.Join(hostileDir, "gitconfig")
	hostileConfig := string(globalData) + fmt.Sprintf("[core]\n\tattributesFile = %s\n", strconv.Quote(hostileAttrs))
	if writeErr := os.WriteFile(hostileGlobal, []byte(hostileConfig), 0o600); writeErr != nil {
		t.Fatalf("write hostile global git config: %v", writeErr)
	}
	hostileSystem := filepath.Join(hostileDir, "system-config")
	if writeErr := os.WriteFile(hostileSystem, []byte(fmt.Sprintf("[core]\n\tattributesFile = %s\n", strconv.Quote(hostileAttrs))), 0o600); writeErr != nil {
		t.Fatalf("write hostile system git config: %v", writeErr)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", hostileGlobal)
	t.Setenv("GIT_CONFIG_SYSTEM", hostileSystem)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	t.Setenv("GIT_ATTR_NOSYSTEM", "0")
	xdgAttrs := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "git", "attributes")
	originalXDG, err := os.ReadFile(xdgAttrs)
	if err != nil {
		t.Fatalf("read global attributes: %v", err)
	}
	t.Cleanup(func() {
		if restoreErr := os.WriteFile(xdgAttrs, originalXDG, 0o600); restoreErr != nil {
			t.Errorf("restore global attributes: %v", restoreErr)
		}
	})
	if writeErr := os.WriteFile(xdgAttrs, []byte("* linguist-generated\n* linguist-documentation\n* devflow-test\n"), 0o600); writeErr != nil {
		t.Fatalf("write hostile global attributes: %v", writeErr)
	}
	clearRunner := New(Options{})
	afterHostile, err := clearRunner.CheckAttrs(ctx, clone, nil, tip, paths)
	if err != nil {
		t.Fatalf("CheckAttrs(hostile config): %v", err)
	}
	if !reflect.DeepEqual(afterHostile, want) {
		t.Errorf("CheckAttrs(hostile config) = %#v, want %#v", afterHostile, want)
	}

	if _, checkErr := clearRunner.CheckAttrs(ctx, t.TempDir(), nil, tip, []string{"top.gen"}); !errors.Is(checkErr, ErrNotRepo) {
		t.Errorf("CheckAttrs(non-repo) error = %v, want ErrNotRepo", checkErr)
	}
	missing := strings.Repeat("3", 40)
	if _, checkErr := clearRunner.CheckAttrs(ctx, clone, nil, missing, []string{"top.gen"}); !errors.Is(checkErr, ErrMissing) || !strings.Contains(checkErr.Error(), missing) {
		t.Errorf("CheckAttrs(missing tip) error = %v, want ErrMissing naming %s", checkErr, missing)
	}
	if _, checkErr := clearRunner.CheckAttrs(ctx, clone, nil, "not-hex", []string{"top.gen"}); checkErr == nil {
		t.Errorf("CheckAttrs(non-hex tip) error = nil, want error")
	}
}

// TestSizeAlternates checks the alternate object stores make commits visible without writing to either clone.
func TestSizeAlternates(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/alternates")
	cloneA := repo.Path()
	ctx := context.Background()
	runner := New(Options{})

	base := repo.Commit(cloneA, map[string]string{
		".gitattributes": "alt.txt devflow-test\n",
		"keep.txt":       "keep\n",
	})
	repo.Push(cloneA, "main")
	cloneB := repo.Clone("second")
	tip := repo.Commit(cloneB, map[string]string{"alt.txt": "one\ntwo\nthree\n"})

	found, err := runner.Exists(ctx, cloneA, nil, []string{tip})
	if err != nil {
		t.Fatalf("Exists without alternates: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("Exists without alternates found %v; tip should exist only in second clone", found)
	}
	if _, numstatErr := runner.Numstat(ctx, cloneA, nil, base, tip); !errors.Is(numstatErr, ErrMissing) {
		t.Errorf("Numstat without alternates error = %v, want ErrMissing", numstatErr)
	}

	beforeA := sandbox.Take(t, cloneA)
	beforeB := sandbox.Take(t, cloneB)

	found, err = runner.Exists(ctx, cloneA, []string{cloneB}, []string{tip})
	if err != nil {
		t.Fatalf("Exists with alternates: %v", err)
	}
	if found[tip] != tip {
		t.Errorf("Exists with alternates = %v, want %s", found, tip)
	}
	stats, err := runner.Numstat(ctx, cloneA, []string{cloneB}, base, tip)
	if err != nil {
		t.Fatalf("Numstat with alternates: %v", err)
	}
	sizeCompareStats(t, "Numstat with alternates", stats, map[string]FileStat{
		"alt.txt": {Path: "alt.txt", Added: 3},
	})
	attrs, err := runner.CheckAttrs(ctx, cloneA, []string{cloneB}, tip, []string{"alt.txt"})
	if err != nil {
		t.Fatalf("CheckAttrs with alternates: %v", err)
	}
	wantAttrs := map[string]map[string]string{
		"alt.txt": sizeAttrValues("unspecified", "unspecified", "set"),
	}
	if !reflect.DeepEqual(attrs, wantAttrs) {
		t.Errorf("CheckAttrs with alternates = %#v, want %#v", attrs, wantAttrs)
	}
	mergeBase, err := runner.MergeBase(ctx, cloneA, []string{cloneB}, base, tip)
	if err != nil {
		t.Fatalf("MergeBase with alternates: %v", err)
	}
	if mergeBase != base {
		t.Errorf("MergeBase with alternates = %q, want %q", mergeBase, base)
	}

	afterA := sandbox.Take(t, cloneA)
	afterB := sandbox.Take(t, cloneB)
	sandbox.AssertReadOnly(t, beforeA, afterA, "main")
	sandbox.AssertReadOnly(t, beforeB, afterB, "main")
}

// TestSizeParseNumstat checks parsing of numstat records and malformed output.
func TestSizeParseNumstat(t *testing.T) {
	out := []byte("1\t2\tplain file.txt\x00-\t-\tbin.dat\x00" +
		"3\t4\t\x00source path\x00target\tpath\ncafé.txt\x00" +
		"0\t0\tempty file.txt\x00")
	got, err := parseNumstat(out)
	if err != nil {
		t.Fatalf("parseNumstat: %v", err)
	}
	want := []FileStat{
		{Path: "plain file.txt", Added: 1, Deleted: 2},
		{Path: "bin.dat", Binary: true},
		{Path: "target\tpath\ncafé.txt", OldPath: "source path", Added: 3, Deleted: 4},
		{Path: "empty file.txt"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseNumstat = %#v, want %#v", got, want)
	}

	malformed := map[string]string{
		"missing terminator": "1\t2\tpath",
		"missing tabs":       "1\tpath\x00",
		"bad number":         "x\t2\tpath\x00",
		"bad deleted":        "1\ty\tpath\x00",
		"missing old path":   "1\t2\t\x00only-old\x00",
		"empty path":         "1\t2\t\x00\x00\x00",
	}
	for label, input := range malformed {
		if _, err := parseNumstat([]byte(input)); err == nil || !startsInEnglish(err.Error()) {
			t.Errorf("parseNumstat(%s) error = %v, want English error", label, err)
		}
	}
}

// TestSizeParseCheckAttrs checks parsing of check-attr records and malformed output.
func TestSizeParseCheckAttrs(t *testing.T) {
	got, err := parseCheckAttrs([]byte("a b.txt\x00linguist-generated\x00set\x00a b.txt\x00devflow-test\x00unspecified\x00\npath\x00linguist-documentation\x00true\x00"))
	if err != nil {
		t.Fatalf("parseCheckAttrs: %v", err)
	}
	want := map[string]map[string]string{
		"a b.txt": {"linguist-generated": "set", "devflow-test": "unspecified"},
		"\npath":  {"linguist-documentation": "true"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseCheckAttrs = %#v, want %#v", got, want)
	}
	if _, err := parseCheckAttrs([]byte("path\x00attr\x00")); err == nil || !startsInEnglish(err.Error()) {
		t.Errorf("parseCheckAttrs(short) error = %v, want English error", err)
	}
}

// TestSizeFixedConfigInvocation checks the arguments and isolated environment passed to git by Numstat and CheckAttrs.
func TestSizeFixedConfigInvocation(t *testing.T) {
	env := sandbox.Setup(t)
	repo := env.Repo("owner/invocation")
	clone := repo.Path()
	ctx := context.Background()
	base := repo.Commit(clone, map[string]string{"a.txt": "a\nb\n"})
	tip := repo.Commit(clone, map[string]string{"a.txt": "a\nB\nc\n"})

	hostileDir := t.TempDir()
	hostileGlobal := filepath.Join(hostileDir, "gitconfig")
	if err := os.WriteFile(hostileGlobal, []byte("[core]\n\tbigFileThreshold = 1\n"), 0o600); err != nil {
		t.Fatalf("write hostile global config: %v", err)
	}
	hostileSystem := filepath.Join(hostileDir, "systemconfig")
	if err := os.WriteFile(hostileSystem, []byte("[core]\n\tbigFileThreshold = 1\n"), 0o600); err != nil {
		t.Fatalf("write hostile system config: %v", err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", hostileGlobal)
	t.Setenv("GIT_CONFIG_SYSTEM", hostileSystem)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	t.Setenv("GIT_ATTR_NOSYSTEM", "0")
	t.Setenv("GIT_EXTERNAL_DIFF", filepath.Join(hostileDir, "external-diff"))

	argsLog := filepath.Join(t.TempDir(), "args.log")
	envLog := filepath.Join(t.TempDir(), "env.log")
	runner := New(Options{Git: writeArgEnvLogWrapper(t, argsLog, envLog)})
	stats, err := runner.Numstat(ctx, clone, nil, base, tip)
	if err != nil {
		t.Fatalf("Numstat: %v", err)
	}
	sizeCompareStats(t, "Numstat", stats, map[string]FileStat{
		"a.txt": {Path: "a.txt", Added: 2, Deleted: 1},
	})
	attrs, err := runner.CheckAttrs(ctx, clone, nil, tip, []string{"a.txt"})
	if err != nil {
		t.Fatalf("CheckAttrs: %v", err)
	}
	wantAttrs := map[string]map[string]string{
		"a.txt": sizeAttrValues("unspecified", "unspecified", "unspecified"),
	}
	if !reflect.DeepEqual(attrs, wantAttrs) {
		t.Errorf("CheckAttrs = %#v, want %#v", attrs, wantAttrs)
	}

	argBlocks := readLogBlocks(t, argsLog)
	envBlocks := readLogBlocks(t, envLog)
	if len(argBlocks) == 0 || len(argBlocks) != len(envBlocks) {
		t.Fatalf("recorded %d git argument blocks and %d environment blocks", len(argBlocks), len(envBlocks))
	}
	objectsDir := commitsRepo(t, repo, clone, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	realGitDir := filepath.Join(clone, ".git")

	checkIsolation := func(label string, envBlock []string) {
		t.Helper()
		values := sizeEnvMap(envBlock)
		want := map[string]string{
			"GIT_OBJECT_DIRECTORY": objectsDir,
			"GIT_CONFIG_GLOBAL":    os.DevNull,
			"GIT_CONFIG_SYSTEM":    os.DevNull,
			"GIT_CONFIG_NOSYSTEM":  "1",
			"GIT_ATTR_SOURCE":      tip,
			"GIT_ATTR_NOSYSTEM":    "1",
		}
		for name, expected := range want {
			got := values[name]
			if len(got) != 1 || got[0] != expected {
				t.Errorf("%s env %s = %q, want [%q]", label, name, got, expected)
			}
		}
		gitDir := values["GIT_DIR"]
		if len(gitDir) != 1 || gitDir[0] == "" || filepath.Clean(gitDir[0]) == realGitDir || filepath.Clean(gitDir[0]) == clone {
			t.Errorf("%s env GIT_DIR = %q, want an isolated directory other than %s", label, gitDir, realGitDir)
		}
		for _, absent := range []string{"GIT_ATTR_GLOBAL", "GIT_ATTR_SYSTEM"} {
			if got, ok := values[absent]; ok {
				t.Errorf("%s env must not set %s, got %q", label, absent, got)
			}
		}
	}

	diffIndex := -1
	for i, args := range argBlocks {
		if hasArg(args, "diff") && hasArg(args, "--numstat") {
			diffIndex = i
			break
		}
	}
	if diffIndex < 0 {
		t.Fatalf("no diff --numstat call recorded in %d calls", len(argBlocks))
	}
	diffArgs := argBlocks[diffIndex]
	for _, want := range []string{"--numstat", "-z", "-M", "--no-ext-diff", "--no-textconv", "--no-color", "--diff-algorithm=myers"} {
		if !hasArg(diffArgs, want) {
			t.Errorf("diff args %q missing %q", diffArgs, want)
		}
	}
	for _, pair := range [][2]string{
		{"-c", "diff.external="},
		{"-c", "diff.renameLimit=1000"},
		{"-c", "diff.algorithm=myers"},
		{"-c", "core.attributesFile=/dev/null"},
	} {
		if !hasArgPair(diffArgs, pair[0], pair[1]) {
			t.Errorf("diff args %q missing %q %q", diffArgs, pair[0], pair[1])
		}
	}
	diffEnv := sizeEnvMap(envBlocks[diffIndex])
	if got := diffEnv["GIT_EXTERNAL_DIFF"]; len(got) != 1 || got[0] != "" {
		t.Errorf("diff env GIT_EXTERNAL_DIFF = %q, want empty", got)
	}
	checkIsolation("diff --numstat", envBlocks[diffIndex])

	attrIndex := -1
	for i, args := range argBlocks {
		if hasArg(args, "check-attr") {
			attrIndex = i
			break
		}
	}
	if attrIndex < 0 {
		t.Fatalf("no check-attr call recorded in %d calls", len(argBlocks))
	}
	attrArgs := argBlocks[attrIndex]
	if !hasArg(attrArgs, "--source="+tip) || !hasArg(attrArgs, "-z") {
		t.Errorf("check-attr args %q missing source or -z", attrArgs)
	}
	for _, attr := range sizeAttrNames {
		if !hasArg(attrArgs, attr) {
			t.Errorf("check-attr args %q missing %q", attrArgs, attr)
		}
	}
	if !hasArgPair(attrArgs, "-c", "core.attributesFile=/dev/null") {
		t.Errorf("check-attr args %q missing core.attributesFile override", attrArgs)
	}
	checkIsolation("check-attr", envBlocks[attrIndex])
}

func sizeEnvMap(block []string) map[string][]string {
	values := make(map[string][]string)
	for _, entry := range block {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		values[name] = append(values[name], value)
	}
	return values
}

// TestSizeSHA256 checks Numstat and CheckAttrs produce the same results for SHA-256 and SHA-1 repositories.
func TestSizeSHA256(t *testing.T) {
	sandbox.Setup(t)
	ctx := context.Background()
	runner := New(Options{})
	attrPaths := []string{"code.go", "notes.txt", "gen.gen", "gone.go", "new.go"}
	wantStats := map[string]FileStat{
		"code.go":   {Path: "code.go", Added: 2, Deleted: 1},
		"new.go":    {Path: "new.go", Added: 1},
		"notes.txt": {Path: "notes.txt", Added: 2, Deleted: 1},
		"gen.gen":   {Path: "gen.gen", Added: 1},
		"gone.go":   {Path: "gone.go", Deleted: 2},
	}
	wantAttrs := map[string]map[string]string{
		"code.go":   sizeAttrValues("unspecified", "unspecified", "unspecified"),
		"notes.txt": sizeAttrValues("unspecified", "set", "unspecified"),
		"gen.gen":   sizeAttrValues("set", "unspecified", "unspecified"),
		"gone.go":   sizeAttrValues("unspecified", "unspecified", "unspecified"),
		"new.go":    sizeAttrValues("unspecified", "unspecified", "unspecified"),
	}
	results := make(map[string]map[string]FileStat)
	attrResults := make(map[string]map[string]map[string]string)
	for _, format := range []string{"sha1", "sha256"} {
		dir, base, tip := sizeMakeRepo(t, format)
		wantHashLen := 40
		if format == "sha256" {
			wantHashLen = 64
		}
		if len(base) != wantHashLen || len(tip) != wantHashLen {
			t.Fatalf("%s commit ID lengths = %d, %d; want %d", format, len(base), len(tip), wantHashLen)
		}
		stats, err := runner.Numstat(ctx, dir, nil, base, tip)
		if err != nil {
			t.Fatalf("Numstat(%s): %v", format, err)
		}
		sizeCompareStats(t, format+" Numstat", stats, wantStats)
		shortStats, err := runner.Numstat(ctx, dir, nil, base[:7], tip[:7])
		if err != nil {
			t.Fatalf("Numstat(%s abbreviated): %v", format, err)
		}
		sizeCompareStats(t, format+" abbreviated Numstat", shortStats, wantStats)
		attrs, err := runner.CheckAttrs(ctx, dir, nil, tip, attrPaths)
		if err != nil {
			t.Fatalf("CheckAttrs(%s): %v", format, err)
		}
		if !reflect.DeepEqual(attrs, wantAttrs) {
			t.Errorf("CheckAttrs(%s) = %#v, want %#v", format, attrs, wantAttrs)
		}
		shortAttrs, err := runner.CheckAttrs(ctx, dir, nil, tip[:7], attrPaths)
		if err != nil {
			t.Fatalf("CheckAttrs(%s abbreviated): %v", format, err)
		}
		if !reflect.DeepEqual(shortAttrs, wantAttrs) {
			t.Errorf("CheckAttrs(%s abbreviated) = %#v, want %#v", format, shortAttrs, wantAttrs)
		}
		results[format] = sizeStatMap(t, stats)
		attrResults[format] = attrs
	}
	if !reflect.DeepEqual(results["sha256"], results["sha1"]) {
		t.Errorf("SHA-256 Numstat = %#v, want SHA-1 %#v", results["sha256"], results["sha1"])
	}
	if !reflect.DeepEqual(attrResults["sha256"], attrResults["sha1"]) {
		t.Errorf("SHA-256 CheckAttrs = %#v, want SHA-1 %#v", attrResults["sha256"], attrResults["sha1"])
	}
}

func sizeMakeRepo(t *testing.T, objectFormat string) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	commitsGitEdge(t, dir, nil, "init", "-q", "--object-format="+objectFormat)
	sizeWriteFiles(t, dir, map[string]string{
		".gitattributes": "*.gen linguist-generated\n*.txt linguist-documentation\n",
		"code.go":        "a\nb\nc\n",
		"notes.txt":      "n1\nn2\n",
		"gen.gen":        "g1\n",
		"gone.go":        "x\ny\n",
	})
	commitsGitEdge(t, dir, nil, "add", "-A")
	commitsGitEdge(t, dir, nil, "-c", "user.name=Devflow Test", "-c", "user.email=test@devflow.invalid", "commit", "-q", "-m", "base")
	base := strings.TrimSpace(commitsGitEdge(t, dir, nil, "rev-parse", "HEAD"))
	if err := os.Remove(filepath.Join(dir, "gone.go")); err != nil {
		t.Fatalf("remove gone.go: %v", err)
	}
	sizeWriteFiles(t, dir, map[string]string{
		"code.go":   "a\nB\nc\nd\n",
		"notes.txt": "n1\nN2\nn3\n",
		"gen.gen":   "g1\ng2\n",
		"new.go":    "n\n",
	})
	commitsGitEdge(t, dir, nil, "add", "-A")
	commitsGitEdge(t, dir, nil, "-c", "user.name=Devflow Test", "-c", "user.email=test@devflow.invalid", "commit", "-q", "-m", "tip")
	tip := strings.TrimSpace(commitsGitEdge(t, dir, nil, "rev-parse", "HEAD"))
	return dir, base, tip
}

func sizeWriteFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("create directory for %s: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}
