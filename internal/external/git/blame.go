package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Blamed is a commit that wrote changed or deleted parent lines and how many.
type Blamed struct {
	Commit string // full lowercase commit ID.
	Lines  int    // number of parent lines attributed to Commit.
}

// ErrMergeCommit reports a merge commit whose changed lines Blame will not attribute.
var ErrMergeCommit = errors.New("merge commit")

// ErrAmbiguousCommit reports an abbreviated commit ID that matches more than one commit.
var ErrAmbiguousCommit = errors.New("ambiguous commit")

// Parents returns the full lowercase commit IDs of commit's parents in order.
// It accepts abbreviated hexadecimal commit IDs and returns an empty slice for
// a root commit. Missing commits return ErrMissing and an unusable dir or
// alternate returns ErrNotRepo.
func (r *Runner) Parents(ctx context.Context, dir string, alternates []string, commit string) ([]string, error) {
	if err := validateCommitIDs([]string{commit}); err != nil {
		return nil, err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return nil, err
	}
	env, err := r.alternateEnv(ctx, alternates)
	if err != nil {
		return nil, err
	}
	env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	resolved, err := r.resolveCommits(ctx, dir, env, []string{commit})
	if err != nil {
		return nil, err
	}
	if err = missingCommitError([]string{commit}, resolved); err != nil {
		return nil, err
	}
	return r.parentsOf(ctx, dir, env, resolved[0])
}

func (r *Runner) parentsOf(ctx context.Context, dir string, env []string, full string) ([]string, error) {
	out, err := r.run(ctx, call{dir: dir, args: []string{"cat-file", "commit", full}, env: env})
	if err != nil {
		return nil, err
	}
	parents := make([]string, 0)
	remaining := out
	for len(remaining) > 0 {
		line := remaining
		if end := bytes.IndexByte(remaining, '\n'); end >= 0 {
			line, remaining = remaining[:end], remaining[end+1:]
		} else {
			remaining = nil
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(line) == 0 {
			break
		}
		if !bytes.HasPrefix(line, []byte("parent ")) {
			continue
		}
		parent := strings.ToLower(strings.TrimSpace(string(line[len("parent "):])))
		if !isHexID(parent) {
			return nil, fmt.Errorf("cannot parse git cat-file parent %q", parent)
		}
		parents = append(parents, parent)
	}
	return parents, nil
}

// Blame returns the writer commits of the parent lines commit changed or
// deleted, summed per writer and ordered by line count descending, then commit
// ID ascending. Root commits return an empty slice, merge commits
// ErrMergeCommit, missing commits ErrMissing, abbreviated IDs matching several
// commits ErrAmbiguousCommit and an unusable repository ErrNotRepo; binary and
// submodule changes are skipped.
func (r *Runner) Blame(ctx context.Context, dir string, alternates []string, commit string) ([]Blamed, error) {
	if err := validateCommitIDs([]string{commit}); err != nil {
		return nil, err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return nil, err
	}
	env, err := r.alternateEnv(ctx, alternates)
	if err != nil {
		return nil, err
	}
	env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	resolved, err := r.resolveCommits(ctx, dir, env, []string{commit})
	if err != nil {
		return nil, err
	}
	if resolved[0] == "" {
		var ambiguous bool
		ambiguous, err = r.ambiguousCommitPrefix(ctx, dir, env, commit)
		if err != nil {
			return nil, err
		}
		if ambiguous {
			return nil, ErrAmbiguousCommit
		}
		return nil, fmt.Errorf("%w: %s", ErrMissing, commit)
	}
	full := resolved[0]
	parents, err := r.parentsOf(ctx, dir, env, full)
	if err != nil {
		return nil, err
	}
	if len(parents) == 0 {
		return []Blamed{}, nil
	}
	if len(parents) > 1 {
		return nil, ErrMergeCommit
	}
	parent := parents[0]
	isolatedEnv, cleanup, err := r.isolatedGitEnv(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	env = append(env, "GIT_EXTERNAL_DIFF=", "GIT_DIFF_OPTS=")
	env = append(env, sizeAttrEnv(full)...)
	env = append(env, isolatedEnv...)

	diffArgs := []string{
		"-c", "color.ui=false",
		"-c", "diff.external=",
		"-c", "diff.renames=false",
		"-c", "diff.renameLimit=1000",
		"-c", "diff.noprefix=false",
		"-c", "diff.mnemonicPrefix=false",
		"-c", "diff.algorithm=myers",
		"-c", "diff.relative=false",
		"-c", "diff.ignoreSubmodules=none",
		"-c", "diff.submodule=short",
		"-c", "core.attributesFile=/dev/null",
		"diff", "-U0", "-w", "-M",
		"--no-ext-diff", "--no-textconv", "--no-color",
		"--diff-algorithm=myers",
		"--src-prefix=a/", "--dst-prefix=b/",
		parent + ".." + full,
		"--",
	}
	out, err := r.run(ctx, call{dir: dir, args: diffArgs, env: env})
	if err != nil {
		return nil, err
	}
	files, err := parseBlameDiff(out)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int)
	for _, file := range files {
		if file.oldPath == "" || len(file.ranges) == 0 {
			continue
		}
		blameArgs := make([]string, 0, 7+2*len(file.ranges))
		blameArgs = append(blameArgs, "blame", "-w", "--porcelain")
		for _, segment := range file.ranges {
			blameArgs = append(blameArgs, "-L", fmt.Sprintf("%d,%d", segment.start, segment.end))
		}
		blameArgs = append(blameArgs, parent, "--", file.oldPath)
		blamedOut, err := r.run(ctx, call{dir: dir, args: blameArgs, env: env})
		if err != nil {
			return nil, err
		}
		if err := addBlamedLines(blamedOut, file, counts); err != nil {
			return nil, err
		}
	}

	result := make([]Blamed, 0, len(counts))
	for writer, lines := range counts {
		if lines > 0 {
			result = append(result, Blamed{Commit: writer, Lines: lines})
		}
	}
	sortBlamed(result)
	return result, nil
}

func (r *Runner) ambiguousCommitPrefix(ctx context.Context, dir string, env []string, commit string) (bool, error) {
	if len(commit) < 4 {
		return false, nil
	}
	out, err := r.run(ctx, call{
		dir:  dir,
		args: []string{"rev-parse", "--disambiguate=" + strings.ToLower(commit)},
		env:  env,
	})
	if err != nil {
		return false, err
	}
	candidates := splitOutputLines(out)
	if len(candidates) < 2 {
		return false, nil
	}
	resolved, err := r.resolveCommits(ctx, dir, env, candidates)
	if err != nil {
		return false, err
	}
	commits := 0
	for _, full := range resolved {
		if full != "" {
			commits++
		}
	}
	return commits > 1, nil
}

func sortBlamed(result []Blamed) {
	sort.Slice(result, func(i, j int) bool {
		if result[i].Lines != result[j].Lines {
			return result[i].Lines > result[j].Lines
		}
		return result[i].Commit < result[j].Commit
	})
}

type blameLineRange struct {
	start int
	end   int
}

type blameFileDiff struct {
	oldPath string
	ranges  []blameLineRange
}

func parseBlameDiff(out []byte) ([]blameFileDiff, error) {
	files := make([]blameFileDiff, 0)
	lines := splitDiffLines(out)
	var current *blameFileDiff
	inHunk := false
	skip := false
	for _, line := range lines {
		if inHunk {
			switch {
			case strings.HasPrefix(line, "@@ "):
				inHunk = false
			case strings.HasPrefix(line, "diff --git "):
				inHunk = false
			default:
				continue
			}
		}
		switch {
		case strings.HasPrefix(line, "diff --git "):
			files = append(files, blameFileDiff{})
			current = &files[len(files)-1]
			skip = false
			continue
		case current == nil:
			continue
		case strings.HasPrefix(line, "@@ "):
			inHunk = true
			start, count, err := parseBlameHunk(line)
			if err != nil {
				return nil, err
			}
			if !skip && current.oldPath != "" && count > 0 {
				current.ranges = append(current.ranges, blameLineRange{start: start, end: start + count - 1})
			}
		case strings.HasPrefix(line, "--- "):
			path, ok, err := parseDiffHeaderPath(strings.TrimPrefix(line, "--- "), "a/")
			if err != nil {
				return nil, err
			}
			if ok {
				current.oldPath = path
			}
		case strings.HasPrefix(line, "index "):
			fields := strings.Fields(line)
			if len(fields) == 3 && fields[2] == "160000" {
				skip = true
			}
		case strings.HasPrefix(line, "new file mode "), strings.HasPrefix(line, "deleted file mode "), strings.HasPrefix(line, "old mode "), strings.HasPrefix(line, "new mode "):
			fields := strings.Fields(line)
			if len(fields) > 0 && fields[len(fields)-1] == "160000" {
				skip = true
			}
		case strings.HasPrefix(line, "Binary files "), line == "GIT binary patch":
			skip = true
		}
	}
	return files, nil
}

func splitDiffLines(out []byte) []string {
	if len(out) == 0 {
		return nil
	}
	text := strings.TrimSuffix(string(out), "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines
}

func parseDiffHeaderPath(text, prefix string) (string, bool, error) {
	text = strings.TrimSuffix(text, "\r")
	text = strings.TrimSuffix(text, "\t")
	if strings.HasPrefix(text, `"`) {
		unquoted, err := strconv.Unquote(text)
		if err != nil {
			return "", false, fmt.Errorf("cannot parse git diff path %q: %w", text, err)
		}
		text = unquoted
		if text == "/dev/null" {
			return "", false, nil
		}
		if !strings.HasPrefix(text, prefix) {
			return "", false, fmt.Errorf("cannot parse git diff path %q", text)
		}
		return strings.TrimPrefix(text, prefix), true, nil
	}
	if text == "/dev/null" {
		return "", false, nil
	}
	if !strings.HasPrefix(text, prefix) {
		return "", false, fmt.Errorf("cannot parse git diff path %q", text)
	}
	return strings.TrimPrefix(text, prefix), true, nil
}

func parseBlameHunk(line string) (int, int, error) {
	rest := strings.TrimPrefix(line, "@@ ")
	end := strings.Index(rest, " @@")
	if end < 0 {
		return 0, 0, fmt.Errorf("cannot parse git diff hunk %q: missing closing marker", line)
	}
	fields := strings.Fields(rest[:end])
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "-") {
		return 0, 0, fmt.Errorf("cannot parse git diff hunk %q", line)
	}
	startText, countText, hasCount := strings.Cut(strings.TrimPrefix(fields[0], "-"), ",")
	start, err := strconv.Atoi(startText)
	if err != nil {
		return 0, 0, fmt.Errorf("cannot parse git diff hunk %q: %w", line, err)
	}
	count := 1
	if hasCount {
		count, err = strconv.Atoi(countText)
		if err != nil {
			return 0, 0, fmt.Errorf("cannot parse git diff hunk %q: %w", line, err)
		}
	}
	if start < 0 || count < 0 || (count > 0 && start < 1) {
		return 0, 0, fmt.Errorf("cannot parse git diff hunk %q", line)
	}
	return start, count, nil
}

func addBlamedLines(out []byte, file blameFileDiff, counts map[string]int) error {
	expected := 0
	for _, segment := range file.ranges {
		expected += segment.end - segment.start + 1
	}
	seen := 0
	for _, raw := range bytes.Split(out, []byte{'\n'}) {
		if len(raw) == 0 || raw[0] == '\t' {
			continue
		}
		fields := strings.Fields(string(raw))
		if len(fields) < 3 {
			continue
		}
		candidate := fields[0]
		if len(candidate) != 40 && len(candidate) != 64 {
			continue
		}
		if !isHexID(candidate) {
			continue
		}
		counts[strings.ToLower(candidate)]++
		seen++
	}
	if seen != expected {
		return fmt.Errorf("git blame %s returned %d lines, want %d", file.oldPath, seen, expected)
	}
	return nil
}
