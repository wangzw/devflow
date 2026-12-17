package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// FileStat is one file changed between two trees.
type FileStat struct {
	Path    string // new path of the file.
	OldPath string // old path for a rename or copy; empty otherwise.
	Added   int    // lines added; zero for binary files.
	Deleted int    // lines deleted; zero for binary files.
	Binary  bool   // whether git treats the file as binary.
}

var sizeAttrNames = []string{"linguist-generated", "linguist-documentation", "devflow-test"}

// Version runs "git version" and returns the version string without the
// "git version " prefix, such as "2.43.0".
func (r *Runner) Version(ctx context.Context) (string, error) {
	out, err := r.run(ctx, call{args: []string{"version"}})
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(string(out))
	version = strings.TrimPrefix(version, "git version ")
	if version == "" {
		return "", fmt.Errorf("git version returned no version")
	}
	return version, nil
}

// MergeBase returns the nearest common ancestor of a and b, or an empty string
// without error when they have no common ancestor. It accepts abbreviated
// hexadecimal commit IDs and returns the full lowercase hash; missing commits
// return ErrMissing. Callers must ensure dir and alternates are not shallow
// clones.
func (r *Runner) MergeBase(ctx context.Context, dir string, alternates []string, a, b string) (string, error) {
	ids := []string{a, b}
	if err := validateCommitIDs(ids); err != nil {
		return "", err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return "", err
	}
	env, err := r.alternateEnv(ctx, alternates)
	if err != nil {
		return "", err
	}
	resolved, err := r.resolveCommits(ctx, dir, env, ids)
	if err != nil {
		return "", err
	}
	if err = missingCommitError(ids, resolved); err != nil {
		return "", err
	}
	out, err := r.run(ctx, call{
		dir:  dir,
		args: []string{"merge-base", resolved[0], resolved[1]},
		env:  env,
	})
	if err != nil {
		var exitErr *ExitError
		if errors.As(err, &exitErr) && exitErr.Code == 1 &&
			!strings.Contains(exitErr.Stderr, "error:") && !strings.Contains(exitErr.Stderr, "fatal:") {
			return "", nil
		}
		return "", err
	}
	base := strings.TrimSpace(string(out))
	if base == "" {
		return "", nil
	}
	if !isHexID(base) {
		return "", fmt.Errorf("cannot parse git merge-base output: %q", base)
	}
	return strings.ToLower(base), nil
}

// Numstat returns the changed files and line counts between base and tip,
// including renames as one entry with the new path in Path and the old path in
// OldPath. Renames are always detected, textconv and external diff programs are
// disabled, and the diff algorithm and attributes source are fixed to tip's
// tree so user configuration and worktree changes do not affect the result.
// Callers must ensure dir and alternates are not shallow clones.
func (r *Runner) Numstat(ctx context.Context, dir string, alternates []string, base, tip string) ([]FileStat, error) {
	ids := []string{base, tip}
	if err := validateCommitIDs(ids); err != nil {
		return nil, err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return nil, err
	}
	env, err := r.alternateEnv(ctx, alternates)
	if err != nil {
		return nil, err
	}
	resolved, err := r.resolveCommits(ctx, dir, env, ids)
	if err != nil {
		return nil, err
	}
	if err = missingCommitError(ids, resolved); err != nil {
		return nil, err
	}
	env = append(env, sizeAttrEnv(resolved[1])...)
	env = append(env, "GIT_EXTERNAL_DIFF=")
	isolatedEnv, cleanup, err := r.isolatedGitEnv(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	env = append(env, isolatedEnv...)
	args := []string{
		"-c", "color.ui=false",
		"-c", "diff.external=",
		"-c", "diff.renames=true",
		"-c", "diff.renameLimit=1000",
		"-c", "diff.noprefix=false",
		"-c", "diff.algorithm=myers",
		"-c", "diff.relative=false",
		"-c", "diff.ignoreSubmodules=none",
		"-c", "diff.submodule=short",
		"-c", "core.attributesFile=/dev/null",
		"diff", "--numstat", "-z", "-M",
		"--no-ext-diff", "--no-textconv", "--no-color",
		"--diff-algorithm=myers",
		resolved[0] + ".." + resolved[1],
		"--",
	}
	out, err := r.run(ctx, call{dir: dir, args: args, env: env})
	if err != nil {
		return nil, err
	}
	return parseNumstat(out)
}

// CheckAttrs returns the git attribute values of linguist-generated,
// linguist-documentation and devflow-test for each path in tip's tree. The
// result maps path to attribute name to git's value ("set", "unset",
// "unspecified", or the configured value). No git command runs when paths is
// empty. Worktree attributes, system and global attribute files, and user
// configuration are ignored. Callers must ensure dir and alternates are not
// shallow clones.
func (r *Runner) CheckAttrs(ctx context.Context, dir string, alternates []string, tip string, paths []string) (map[string]map[string]string, error) {
	if len(paths) == 0 {
		return map[string]map[string]string{}, nil
	}
	if err := validateCommitIDs([]string{tip}); err != nil {
		return nil, err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return nil, err
	}
	env, err := r.alternateEnv(ctx, alternates)
	if err != nil {
		return nil, err
	}
	resolved, err := r.resolveCommits(ctx, dir, env, []string{tip})
	if err != nil {
		return nil, err
	}
	if err = missingCommitError([]string{tip}, resolved); err != nil {
		return nil, err
	}
	source := resolved[0]
	env = append(env, sizeAttrEnv(source)...)
	// check-attr --source still reads $GIT_DIR/info/attributes. A temporary git
	// directory sharing the object store keeps only the tree's attributes.
	isolatedEnv, cleanup, err := r.isolatedGitEnv(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	env = append(env, isolatedEnv...)
	args := make([]string, 0, 11+len(sizeAttrNames)+len(paths))
	args = append(args,
		"-c", "core.attributesFile=/dev/null",
		"-c", "color.ui=false",
		"check-attr",
		"--source="+source,
		"-z",
	)
	args = append(args, sizeAttrNames...)
	args = append(args, "--")
	args = append(args, paths...)
	out, err := r.run(ctx, call{dir: dir, args: args, env: env})
	if err != nil {
		return nil, err
	}
	return parseCheckAttrs(out)
}

func sizeAttrEnv(source string) []string {
	return []string{
		"GIT_ATTR_SOURCE=" + source,
		"GIT_ATTR_NOSYSTEM=1",
	}
}

// isolatedGitEnv returns environment entries that make git use a temporary
// bare directory sharing dir's object store. The temporary directory matches
// dir's object format and isolates repository config, info/attributes, system
// and global config, and worktree files.
func (r *Runner) isolatedGitEnv(ctx context.Context, dir string) ([]string, func(), error) {
	objects, err := r.objectDir(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	format, err := r.objectFormat(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	isolated, err := makeIsolatedGitDir(format)
	if err != nil {
		return nil, nil, err
	}
	env := []string{
		"GIT_DIR=" + isolated,
		"GIT_OBJECT_DIRECTORY=" + objects,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
	}
	return env, func() { _ = os.RemoveAll(isolated) }, nil
}

func (r *Runner) objectFormat(ctx context.Context, dir string) (string, error) {
	out, err := r.run(ctx, call{dir: dir, args: []string{"rev-parse", "--show-object-format"}})
	if err != nil {
		return "", err
	}
	format := trimTrailingNewline(string(out))
	switch format {
	case "sha1", "sha256":
		return format, nil
	default:
		return "", fmt.Errorf("unsupported git object format %q", format)
	}
}

func makeIsolatedGitDir(objectFormat string) (string, error) {
	dir, err := os.MkdirTemp("", "devflow-attrs-")
	if err != nil {
		return "", fmt.Errorf("cannot create temporary git directory: %w", err)
	}
	fail := func(err error) (string, error) {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("cannot create temporary git directory: %w", err)
	}
	for _, name := range []string{"objects", "refs"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			return fail(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/devflow\n"), 0o600); err != nil {
		return fail(err)
	}
	config := "[core]\n\tbare = true\n"
	if objectFormat == "sha256" {
		config = "[core]\n\tbare = true\n\trepositoryformatversion = 1\n[extensions]\n\tobjectFormat = sha256\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte(config), 0o600); err != nil {
		return fail(err)
	}
	return dir, nil
}

func parseNumstat(out []byte) ([]FileStat, error) {
	stats := make([]FileStat, 0)
	remaining := out
	for len(remaining) > 0 {
		record, rest, ok := bytes.Cut(remaining, []byte{0})
		if !ok {
			return nil, fmt.Errorf("cannot parse git diff --numstat output: missing NUL terminator")
		}
		remaining = rest
		firstTab := bytes.IndexByte(record, '\t')
		if firstTab < 0 {
			return nil, fmt.Errorf("cannot parse git diff --numstat output: missing tab")
		}
		secondRel := bytes.IndexByte(record[firstTab+1:], '\t')
		if secondRel < 0 {
			return nil, fmt.Errorf("cannot parse git diff --numstat output: missing second tab")
		}
		secondTab := firstTab + 1 + secondRel
		added := string(record[:firstTab])
		deleted := string(record[firstTab+1 : secondTab])
		path := string(record[secondTab+1:])
		stat := FileStat{}
		if path == "" {
			oldPath, rest, ok := bytes.Cut(remaining, []byte{0})
			if !ok {
				return nil, fmt.Errorf("cannot parse git diff --numstat output: missing old path")
			}
			newPath, rest, ok := bytes.Cut(rest, []byte{0})
			if !ok {
				return nil, fmt.Errorf("cannot parse git diff --numstat output: missing new path")
			}
			remaining = rest
			stat.OldPath = string(oldPath)
			path = string(newPath)
		}
		if path == "" {
			return nil, fmt.Errorf("cannot parse git diff --numstat output: empty path")
		}
		stat.Path = path
		if added == "-" && deleted == "-" {
			stat.Binary = true
		} else {
			addedLines, err := strconv.Atoi(added)
			if err != nil || addedLines < 0 {
				return nil, fmt.Errorf("cannot parse git diff --numstat added lines %q for %q", added, path)
			}
			deletedLines, err := strconv.Atoi(deleted)
			if err != nil || deletedLines < 0 {
				return nil, fmt.Errorf("cannot parse git diff --numstat deleted lines %q for %q", deleted, path)
			}
			stat.Added = addedLines
			stat.Deleted = deletedLines
		}
		stats = append(stats, stat)
	}
	return stats, nil
}

func parseCheckAttrs(out []byte) (map[string]map[string]string, error) {
	result := make(map[string]map[string]string)
	if len(out) == 0 {
		return result, nil
	}
	fields := bytes.Split(out, []byte{0})
	if len(fields) > 0 && len(fields[len(fields)-1]) == 0 {
		fields = fields[:len(fields)-1]
	}
	if len(fields)%3 != 0 {
		return nil, fmt.Errorf("cannot parse git check-attr output: got %d fields", len(fields))
	}
	for i := 0; i < len(fields); i += 3 {
		path := string(fields[i])
		attr := string(fields[i+1])
		value := string(fields[i+2])
		attrs := result[path]
		if attrs == nil {
			attrs = make(map[string]string, len(sizeAttrNames))
			result[path] = attrs
		}
		attrs[attr] = value
	}
	return result, nil
}
