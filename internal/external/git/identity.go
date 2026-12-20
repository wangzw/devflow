package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
)

var (
	// ErrSameCommit reports a tree-delta request whose base and tip resolve to
	// the same commit.
	ErrSameCommit = errors.New("base and tip are the same commit")
	// ErrNotAncestor reports a tree-delta request whose base is not an ancestor
	// of tip.
	ErrNotAncestor = errors.New("base is not an ancestor of tip")
)

// TreeDelta is the complete raw tree delta between two commits in one clone.
// Records are in the order git emitted them; callers normalize their order.
type TreeDelta struct {
	ObjectFormat string            // "sha1" or "sha256"
	Base         string            // resolved full lowercase base commit ID
	Tip          string            // resolved full lowercase tip commit ID
	Records      []TreeDeltaRecord // raw tree delta records, excluding base/tip
}

// TreeDeltaRecord is one raw entry of a strict tree delta. Path holds the
// original path bytes without escaping or Unicode normalization.
type TreeDeltaRecord struct {
	Status  byte   // 'A', 'D', 'M', or 'T'
	OldMode string // six octal digits
	NewMode string // six octal digits
	OldOID  string // full lowercase object ID; all zeros when old side is absent
	NewOID  string // full lowercase object ID; all zeros when new side is absent
	Path    []byte // raw path bytes without the trailing NUL
}

// ObjectFormat returns the object format of the repository or worktree root at
// dir, ignoring user and system git configuration. Only "sha1" and "sha256" are
// supported. It returns ErrNotRepo when dir is not a repository root.
func (r *Runner) ObjectFormat(ctx context.Context, dir string) (string, error) {
	if err := r.requireRoot(ctx, dir); err != nil {
		return "", err
	}
	out, err := r.run(ctx, call{
		dir:  dir,
		args: []string{"rev-parse", "--show-object-format"},
		env: []string{
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_ATTR_NOSYSTEM=1",
		},
	})
	if err != nil {
		return "", err
	}
	return parseObjectFormat(out)
}

func parseObjectFormat(out []byte) (string, error) {
	format := trimTrailingNewline(string(out))
	switch format {
	case "sha1", "sha256":
		return format, nil
	default:
		return "", fmt.Errorf("unsupported git object format %q", format)
	}
}

func oidLength(format string) (int, error) {
	switch format {
	case "sha1":
		return 40, nil
	case "sha256":
		return 64, nil
	default:
		return 0, fmt.Errorf("unsupported git object format %q", format)
	}
}

// ReadTreeDelta reads the complete raw tree delta from base to tip in the
// repository or worktree root at dir, searching alternates for objects. Base
// and tip may be abbreviated hexadecimal commit IDs and are resolved to full
// lowercase hashes. Missing commits return ErrMissing, a base equal to tip
// ErrSameCommit, and a base that is not an ancestor of tip ErrNotAncestor.
// Rename, copy, textconv, external diff and submodule-ignore behavior is fixed
// off; user and system configuration, attributes and worktree contents do not
// affect the result. The call only reads object data: it does not fetch, write
// references, create FETCH_HEAD, or modify the index or worktree. Callers must
// ensure dir and alternates are not shallow clones.
func (r *Runner) ReadTreeDelta(ctx context.Context, dir string, alternates []string, base, tip string) (TreeDelta, error) {
	ids := []string{base, tip}
	if err := validateCommitIDs(ids); err != nil {
		return TreeDelta{}, err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return TreeDelta{}, err
	}
	env, err := r.alternateEnv(ctx, alternates)
	if err != nil {
		return TreeDelta{}, err
	}
	resolved, err := r.resolveCommits(ctx, dir, env, ids)
	if err != nil {
		return TreeDelta{}, err
	}
	if err = missingCommitError(ids, resolved); err != nil {
		return TreeDelta{}, err
	}
	if resolved[0] == resolved[1] {
		return TreeDelta{}, ErrSameCommit
	}
	ancestor, err := r.IsAncestor(ctx, dir, alternates, resolved[0], resolved[1])
	if err != nil {
		return TreeDelta{}, err
	}
	if !ancestor {
		return TreeDelta{}, ErrNotAncestor
	}
	format, err := r.ObjectFormat(ctx, dir)
	if err != nil {
		return TreeDelta{}, err
	}
	oidLen, err := oidLength(format)
	if err != nil {
		return TreeDelta{}, err
	}
	isolatedEnv, cleanup, err := r.isolatedGitEnv(ctx, dir)
	if err != nil {
		return TreeDelta{}, err
	}
	defer cleanup()
	env = append(env, "GIT_EXTERNAL_DIFF=", "GIT_DIFF_OPTS=")
	env = append(env, sizeAttrEnv(resolved[1])...)
	env = append(env, isolatedEnv...)
	args := []string{
		"-c", "core.attributesFile=/dev/null",
		"-c", "diff.external=",
		"-c", "diff.renames=false",
		"-c", "diff.noprefix=false",
		"-c", "diff.relative=false",
		"-c", "diff.ignoreSubmodules=none",
		"-c", "color.ui=false",
		"diff-tree", "-r", "--raw", "-z", "--no-renames", "--no-abbrev",
		"--no-commit-id", "--no-textconv", "--no-ext-diff",
		resolved[0], resolved[1],
	}
	out, err := r.run(ctx, call{dir: dir, args: args, env: env})
	if err != nil {
		return TreeDelta{}, err
	}
	records, err := parseTreeDelta(out, oidLen)
	if err != nil {
		return TreeDelta{}, err
	}
	return TreeDelta{
		ObjectFormat: format,
		Base:         resolved[0],
		Tip:          resolved[1],
		Records:      records,
	}, nil
}

func parseTreeDelta(out []byte, oidLen int) ([]TreeDeltaRecord, error) {
	records := make([]TreeDeltaRecord, 0)
	seen := make(map[string]struct{})
	remaining := out
	for len(remaining) > 0 {
		header, rest, ok := bytes.Cut(remaining, []byte{0})
		if !ok {
			return nil, fmt.Errorf("cannot parse git diff-tree output: missing NUL after header")
		}
		path, rest, ok := bytes.Cut(rest, []byte{0})
		if !ok {
			return nil, fmt.Errorf("cannot parse git diff-tree output: missing NUL after path")
		}
		remaining = rest
		record, err := parseTreeDeltaHeader(header, oidLen)
		if err != nil {
			return nil, err
		}
		if len(path) == 0 {
			return nil, fmt.Errorf("cannot parse git diff-tree output: empty path")
		}
		key := string(path)
		if _, duplicate := seen[key]; duplicate {
			return nil, fmt.Errorf("cannot parse git diff-tree output: duplicate path %q", key)
		}
		seen[key] = struct{}{}
		record.Path = append([]byte(nil), path...)
		records = append(records, record)
	}
	return records, nil
}

func parseTreeDeltaHeader(header []byte, oidLen int) (TreeDeltaRecord, error) {
	if len(header) == 0 || header[0] != ':' {
		return TreeDeltaRecord{}, fmt.Errorf("cannot parse git diff-tree header: %q", header)
	}
	fields := bytes.Split(header[1:], []byte{' '})
	if len(fields) != 5 {
		return TreeDeltaRecord{}, fmt.Errorf("cannot parse git diff-tree header: %q", header)
	}
	oldMode := string(fields[0])
	newMode := string(fields[1])
	oldOID := string(fields[2])
	newOID := string(fields[3])
	statusField := fields[4]
	if len(statusField) != 1 {
		return TreeDeltaRecord{}, fmt.Errorf("cannot parse git diff-tree status: %q", string(statusField))
	}
	status := statusField[0]
	switch status {
	case 'A', 'D', 'M', 'T':
	default:
		return TreeDeltaRecord{}, fmt.Errorf("cannot parse git diff-tree status: %q", string(statusField))
	}
	if !validMode(oldMode) {
		return TreeDeltaRecord{}, fmt.Errorf("cannot parse git diff-tree old mode: %q", oldMode)
	}
	if !validMode(newMode) {
		return TreeDeltaRecord{}, fmt.Errorf("cannot parse git diff-tree new mode: %q", newMode)
	}
	if !validOID(oldOID, oidLen) {
		return TreeDeltaRecord{}, fmt.Errorf("cannot parse git diff-tree old object ID: %q", oldOID)
	}
	if !validOID(newOID, oidLen) {
		return TreeDeltaRecord{}, fmt.Errorf("cannot parse git diff-tree new object ID: %q", newOID)
	}
	return TreeDeltaRecord{
		Status:  status,
		OldMode: oldMode,
		NewMode: newMode,
		OldOID:  oldOID,
		NewOID:  newOID,
	}, nil
}

func validMode(mode string) bool {
	if len(mode) != 6 {
		return false
	}
	for i := 0; i < len(mode); i++ {
		if mode[i] < '0' || mode[i] > '7' {
			return false
		}
	}
	return true
}

func validOID(oid string, length int) bool {
	if length <= 0 || len(oid) != length {
		return false
	}
	for i := 0; i < len(oid); i++ {
		c := oid[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') {
			continue
		}
		return false
	}
	return true
}
