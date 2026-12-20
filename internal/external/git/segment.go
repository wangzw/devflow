package git

import (
	"context"
	"strings"
)

// DiffNames returns the non-empty changed file paths between base and head as
// git diff --name-only reports them. Spaces in paths are preserved and only a
// trailing carriage return is removed. The result is never nil; an empty diff
// returns an empty slice. IDs may be abbreviated hexadecimal; missing IDs
// return ErrMissing naming the ID. dir must be the root of a repository or
// worktree. External diff programs, textconv and color output are disabled.
func (r *Runner) DiffNames(ctx context.Context, dir, base, head string) ([]string, error) {
	ids := []string{base, head}
	if err := validateCommitIDs(ids); err != nil {
		return []string{}, err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return []string{}, err
	}
	resolved, err := r.resolveCommits(ctx, dir, nil, ids)
	if err != nil {
		return []string{}, err
	}
	if err = missingCommitError(ids, resolved); err != nil {
		return []string{}, err
	}
	out, err := r.run(ctx, call{
		dir: dir,
		args: []string{
			"-c", "color.ui=false",
			"diff", "--name-only", "--no-ext-diff", "--no-textconv", "--no-color",
			resolved[0] + ".." + resolved[1],
		},
	})
	if err != nil {
		return []string{}, err
	}
	return parseDiffNames(out), nil
}

func parseDiffNames(out []byte) []string {
	files := make([]string, 0)
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		files = append(files, line)
	}
	return files
}
