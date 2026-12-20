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
	"time"
)

// Commit is a commit's full lowercase hash, the first line of its message,
// and its author name.
type Commit struct {
	Commit, Subject, Author string
}

// ResolvedCommit is a commit's full lowercase hash and committer date.
type ResolvedCommit struct {
	Commit string    // resolved full lowercase commit hash.
	At     time.Time // committer date; zero when unreadable.
}

// ResolveCommit resolves sha, which may be abbreviated hex, to its full
// lowercase hash and committer date, searching dir and the object stores of
// alternates without user git configuration. Missing, ambiguous, non-commit
// and branch-resolved IDs report found=false without error. A commit whose
// committer date cannot be read is returned with a zero At. It returns
// ErrNotRepo for an alternate that cannot be opened.
func (r *Runner) ResolveCommit(ctx context.Context, dir string, alternates []string, sha string) (ResolvedCommit, bool, error) {
	if err := validateCommitIDs([]string{sha}); err != nil {
		return ResolvedCommit{}, false, err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return ResolvedCommit{}, false, err
	}
	env, err := r.alternateEnv(ctx, alternates)
	if err != nil {
		return ResolvedCommit{}, false, err
	}
	env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := r.run(ctx, call{
		dir:   dir,
		args:  []string{"cat-file", "--batch"},
		stdin: []byte(sha + "^{commit}\n"),
		env:   env,
	})
	if err != nil {
		return ResolvedCommit{}, false, err
	}
	return parseResolvedCommit(out, sha)
}

func parseResolvedCommit(out []byte, sha string) (ResolvedCommit, bool, error) {
	headerEnd := bytes.IndexByte(out, '\n')
	if headerEnd < 0 {
		return ResolvedCommit{}, false, fmt.Errorf("cannot parse git cat-file output: missing header")
	}
	fields := strings.Split(string(out[:headerEnd]), " ")
	rest := out[headerEnd+1:]
	if len(fields) != 3 || fields[1] != "commit" {
		return ResolvedCommit{}, false, nil
	}
	full := strings.ToLower(fields[0])
	if !isHexID(full) || !strings.HasPrefix(full, strings.ToLower(sha)) {
		return ResolvedCommit{}, false, nil
	}
	size, err := strconv.Atoi(fields[2])
	if err != nil || size < 0 || len(rest) != size+1 || rest[size] != '\n' {
		return ResolvedCommit{}, false, fmt.Errorf("cannot parse git cat-file output: invalid commit size %q", fields[2])
	}
	return ResolvedCommit{Commit: full, At: parseCommitterDate(rest[:size])}, true, nil
}

func parseCommitterDate(content []byte) time.Time {
	for len(content) > 0 {
		line := content
		if end := bytes.IndexByte(content, '\n'); end >= 0 {
			line, content = content[:end], content[end+1:]
		} else {
			content = nil
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(line) == 0 {
			break
		}
		if !bytes.HasPrefix(line, []byte("committer ")) {
			continue
		}
		fields := strings.Fields(string(line[len("committer "):]))
		if len(fields) < 2 {
			return time.Time{}
		}
		seconds, err := strconv.ParseInt(fields[len(fields)-2], 10, 64)
		if err != nil || !validCommitterZone(fields[len(fields)-1]) {
			return time.Time{}
		}
		return time.Unix(seconds, 0).UTC()
	}
	return time.Time{}
}

func validCommitterZone(zone string) bool {
	if len(zone) != 5 || (zone[0] != '+' && zone[0] != '-') {
		return false
	}
	for i := 1; i < len(zone); i++ {
		if zone[i] < '0' || zone[i] > '9' {
			return false
		}
	}
	return true
}

// Exists maps each hexadecimal commit ID in shas that names exactly one commit
// to its full lowercase hash. It searches dir and the object stores of
// alternates; missing, ambiguous, non-commit and branch-resolved IDs are
// omitted. It returns ErrNotRepo for an alternate that cannot be opened.
func (r *Runner) Exists(ctx context.Context, dir string, alternates, shas []string) (map[string]string, error) {
	if err := validateCommitIDs(shas); err != nil {
		return nil, err
	}
	found := make(map[string]string)
	if len(shas) == 0 {
		return found, nil
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return nil, err
	}
	env, err := r.alternateEnv(ctx, alternates)
	if err != nil {
		return nil, err
	}
	resolved, err := r.resolveCommits(ctx, dir, env, shas)
	if err != nil {
		return nil, err
	}
	for i, sha := range shas {
		if resolved[i] != "" {
			found[sha] = resolved[i]
		}
	}
	return found, nil
}

// RevList returns the commits reachable from include but not from exclude in
// git's default order, newest first. dir must be the root of a repository or
// worktree. It returns an empty slice without running git when include is
// empty. Missing IDs return ErrMissing naming the ID. The result does not
// depend on commit timestamps. Callers must ensure dir and alternates are not
// shallow clones: git does not report missing history on the exclude side.
func (r *Runner) RevList(ctx context.Context, dir string, alternates, include, exclude []string) ([]string, error) {
	if err := validateCommitIDs(include); err != nil {
		return nil, err
	}
	if err := validateCommitIDs(exclude); err != nil {
		return nil, err
	}
	if len(include) == 0 {
		return []string{}, nil
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return nil, err
	}
	env, err := r.alternateEnv(ctx, alternates)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(include)+len(exclude))
	ids = append(ids, include...)
	ids = append(ids, exclude...)
	resolved, err := r.resolveCommits(ctx, dir, env, ids)
	if err != nil {
		return nil, err
	}
	if err = missingCommitError(ids, resolved); err != nil {
		return nil, err
	}
	includeCommits := resolved[:len(include)]
	excludeCommits := resolved[len(include):]
	if len(exclude) == 0 {
		return r.revListReachable(ctx, dir, env, includeCommits, nil)
	}
	// Git's default revision walk can report extra commits when commit dates
	// are skewed, but it never omits one, so an empty result here proves the
	// difference is empty without collecting the full history twice.
	peek, err := r.revListReachable(ctx, dir, env, includeCommits, excludeCommits)
	if err != nil {
		return nil, err
	}
	if len(peek) == 0 {
		return []string{}, nil
	}
	included, err := r.revListReachable(ctx, dir, env, includeCommits, nil)
	if err != nil {
		return nil, err
	}
	excluded, err := r.revListReachable(ctx, dir, env, excludeCommits, nil)
	if err != nil {
		return nil, err
	}
	skip := make(map[string]struct{}, len(excluded))
	for _, commit := range excluded {
		skip[commit] = struct{}{}
	}
	result := make([]string, 0, len(included))
	for _, commit := range included {
		if _, ok := skip[commit]; !ok {
			result = append(result, commit)
		}
	}
	return result, nil
}

func (r *Runner) revListReachable(ctx context.Context, dir string, env, include, exclude []string) ([]string, error) {
	var stdin bytes.Buffer
	for _, full := range include {
		stdin.WriteString(full)
		stdin.WriteByte('\n')
	}
	for _, full := range exclude {
		stdin.WriteByte('^')
		stdin.WriteString(full)
		stdin.WriteByte('\n')
	}
	out, err := r.run(ctx, call{
		dir:   dir,
		args:  []string{"rev-list", "--stdin"},
		stdin: stdin.Bytes(),
		env:   env,
	})
	if err != nil {
		return nil, err
	}
	return parseRevList(out)
}

// IsAncestor reports whether ancestor is an ancestor of descendant, including
// when they are the same commit. dir must be the root of a repository or
// worktree. Missing IDs return ErrMissing naming the ID. A git exit that
// reports incomplete history is returned as *ExitError rather than false.
// Callers must ensure dir and alternates are not shallow clones: at a shallow
// boundary git treats the boundary as a root and IsAncestor can return a false
// answer without an error.
func (r *Runner) IsAncestor(ctx context.Context, dir string, alternates []string, ancestor, descendant string) (bool, error) {
	ids := []string{ancestor, descendant}
	if err := validateCommitIDs(ids); err != nil {
		return false, err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return false, err
	}
	env, err := r.alternateEnv(ctx, alternates)
	if err != nil {
		return false, err
	}
	resolved, err := r.resolveCommits(ctx, dir, env, ids)
	if err != nil {
		return false, err
	}
	if err = missingCommitError(ids, resolved); err != nil {
		return false, err
	}
	_, err = r.run(ctx, call{
		dir:  dir,
		args: []string{"merge-base", "--is-ancestor", resolved[0], resolved[1]},
		env:  env,
	})
	if err == nil {
		return true, nil
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) && exitErr.Code == 1 {
		if strings.Contains(exitErr.Stderr, "error:") {
			return false, err
		}
		return false, nil
	}
	return false, err
}

// CommitExists reports whether sha names a single commit in dir. sha must be
// hexadecimal and dir must be the root of a repository or worktree. Missing,
// ambiguous and non-commit objects report false without error; other git
// failures return an error. It never contacts a remote.
func (r *Runner) CommitExists(ctx context.Context, dir, sha string) (bool, error) {
	if err := validateCommitIDs([]string{sha}); err != nil {
		return false, err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return false, err
	}
	return r.commitExists(ctx, dir, sha)
}

func (r *Runner) commitExists(ctx context.Context, dir, sha string) (bool, error) {
	_, err := r.run(ctx, call{dir: dir, args: []string{"cat-file", "-e", sha + "^{commit}"}})
	if err == nil {
		return true, nil
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) && exitErr.Code == 128 &&
		strings.Contains(exitErr.Stderr, "Not a valid object name") {
		return false, nil
	}
	return false, err
}

// MergeCommits returns the full lowercase commit IDs of merge commits in
// base..head in git rev-list order. It returns an empty slice without error
// when the range contains no merge commit or when base equals head. IDs may be
// abbreviated hexadecimal; missing IDs return ErrMissing naming the ID. dir
// must be the root of a repository or worktree. Callers must check ancestry
// separately.
func (r *Runner) MergeCommits(ctx context.Context, dir, base, head string) ([]string, error) {
	ids := []string{base, head}
	if err := validateCommitIDs(ids); err != nil {
		return nil, err
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return nil, err
	}
	resolved, err := r.resolveCommits(ctx, dir, nil, ids)
	if err != nil {
		return nil, err
	}
	if err = missingCommitError(ids, resolved); err != nil {
		return nil, err
	}
	out, err := r.run(ctx, call{
		dir:  dir,
		args: []string{"rev-list", "--merges", resolved[0] + ".." + resolved[1]},
	})
	if err != nil {
		return nil, err
	}
	return parseRevList(out)
}

// Describe returns the first line of each commit's message and its author name
// in the order of shas, preserving duplicates. Shas may be abbreviated hex;
// missing IDs return ErrMissing naming the ID. Output is fixed to UTF-8 with
// invalid bytes replaced and is unaffected by user log encoding, signature and
// color settings.
func (r *Runner) Describe(ctx context.Context, dir string, shas []string) ([]Commit, error) {
	if err := validateCommitIDs(shas); err != nil {
		return nil, err
	}
	if len(shas) == 0 {
		return []Commit{}, nil
	}
	if err := r.requireRoot(ctx, dir); err != nil {
		return nil, err
	}
	resolved, err := r.resolveCommits(ctx, dir, nil, shas)
	if err != nil {
		return nil, err
	}
	if err = missingCommitError(shas, resolved); err != nil {
		return nil, err
	}
	unique := make([]string, 0, len(resolved))
	seen := make(map[string]struct{}, len(resolved))
	for _, full := range resolved {
		if _, ok := seen[full]; ok {
			continue
		}
		seen[full] = struct{}{}
		unique = append(unique, full)
	}
	var stdin bytes.Buffer
	for _, full := range unique {
		stdin.WriteString(full)
		stdin.WriteByte('\n')
	}
	args := []string{
		"-c", "log.showSignature=false",
		"-c", "color.ui=false",
		"-c", "i18n.logOutputEncoding=UTF-8",
		"log", "--stdin", "--no-walk=unsorted",
		"--encoding=UTF-8", "--no-show-signature", "--no-color", "--no-use-mailmap",
		"--format=%H%x00%an%x00%B", "-z",
	}
	out, err := r.run(ctx, call{dir: dir, args: args, stdin: stdin.Bytes()})
	if err != nil {
		return nil, err
	}
	byCommit, err := parseDescribe(out)
	if err != nil {
		return nil, err
	}
	result := make([]Commit, len(shas))
	for i, full := range resolved {
		c, ok := byCommit[full]
		if !ok {
			return nil, fmt.Errorf("git log did not return commit %s", full)
		}
		result[i] = c
	}
	return result, nil
}

func validateCommitIDs(ids []string) error {
	for _, id := range ids {
		if !isHexID(id) {
			return fmt.Errorf("commit ID is not hexadecimal: %q", id)
		}
	}
	return nil
}

func isHexID(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return false
	}
	return true
}

func (r *Runner) alternateEnv(ctx context.Context, alternates []string) ([]string, error) {
	if len(alternates) == 0 {
		return nil, nil
	}
	quoted := make([]string, 0, len(alternates))
	for _, alternate := range alternates {
		objects, err := r.objectDir(ctx, alternate)
		if err != nil {
			return nil, err
		}
		quoted = append(quoted, quoteAlternate(objects))
	}
	// Git splits the list at colons unless each entry is C-quoted.
	return []string{"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + strings.Join(quoted, ":")}, nil
}

func (r *Runner) objectDir(ctx context.Context, alternate string) (string, error) {
	if err := r.requireRoot(ctx, alternate); err != nil {
		return "", err
	}
	out, err := r.run(ctx, call{
		dir:  alternate,
		args: []string{"rev-parse", "--path-format=absolute", "--git-path", "objects"},
	})
	if err != nil {
		var exitErr *ExitError
		if errors.As(err, &exitErr) {
			if _, ok := notRepoExit(err); ok {
				return "", fmt.Errorf("%w: %s: %s", ErrNotRepo, alternate, strings.TrimSpace(exitErr.Stderr))
			}
		}
		return "", err
	}
	objects := trimTrailingNewline(string(out))
	if objects == "" || !filepath.IsAbs(objects) {
		return "", fmt.Errorf("%w: %s: cannot get object directory %q", ErrNotRepo, alternate, objects)
	}
	if err = checkContext(ctx); err != nil {
		return "", err
	}
	objInfo, err := os.Stat(objects)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrNotRepo, alternate, err)
	}
	if !objInfo.IsDir() {
		return "", fmt.Errorf("%w: %s: object directory is not a directory", ErrNotRepo, alternate)
	}
	f, err := os.Open(objects) //nolint:gosec // Opens the object directory reported by git for a validated alternate clone.
	if err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrNotRepo, alternate, err)
	}
	if closeErr := f.Close(); closeErr != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrNotRepo, alternate, closeErr)
	}
	return objects, nil
}

func quoteAlternate(path string) string {
	var b strings.Builder
	b.Grow(len(path) + 2)
	b.WriteByte('"')
	for i := 0; i < len(path); i++ {
		c := path[i]
		switch c {
		case '\\', '"':
			b.WriteByte('\\')
			b.WriteByte(c)
		case '\a':
			b.WriteString(`\a`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\v':
			b.WriteString(`\v`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if c < 0x20 || c == 0x7f {
				fmt.Fprintf(&b, `\%03o`, c)
				continue
			}
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func (r *Runner) resolveCommits(ctx context.Context, dir string, env []string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var stdin bytes.Buffer
	for _, id := range ids {
		stdin.WriteString(id)
		stdin.WriteString("^{commit}\n")
	}
	out, err := r.run(ctx, call{
		dir:   dir,
		args:  []string{"cat-file", "--batch-check"},
		stdin: stdin.Bytes(),
		env:   env,
	})
	if err != nil {
		return nil, err
	}
	return parseBatchCheck(out, ids)
}

func parseBatchCheck(out []byte, ids []string) ([]string, error) {
	lines := splitOutputLines(out)
	if len(lines) != len(ids) {
		return nil, fmt.Errorf("git cat-file returned %d lines, want %d", len(lines), len(ids))
	}
	resolved := make([]string, len(ids))
	for i, line := range lines {
		fields := strings.SplitN(line, " ", 3)
		if len(fields) != 3 || fields[1] != "commit" {
			continue
		}
		full := strings.ToLower(fields[0])
		if isHexID(full) && strings.HasPrefix(full, strings.ToLower(ids[i])) {
			resolved[i] = full
		}
	}
	return resolved, nil
}

func missingCommitError(ids, resolved []string) error {
	for i := range ids {
		if resolved[i] == "" {
			return fmt.Errorf("%w: %s", ErrMissing, ids[i])
		}
	}
	return nil
}

func parseRevList(out []byte) ([]string, error) {
	result := make([]string, 0)
	text := strings.TrimSuffix(string(out), "\n")
	if text == "" {
		return result, nil
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if !isHexID(line) {
			return nil, fmt.Errorf("cannot parse git rev-list output: %q", line)
		}
		result = append(result, strings.ToLower(line))
	}
	return result, nil
}

func parseDescribe(out []byte) (map[string]Commit, error) {
	result := make(map[string]Commit)
	if len(out) == 0 {
		return result, nil
	}
	parts := bytes.Split(out, []byte{0})
	if len(parts) > 0 && len(parts[len(parts)-1]) == 0 {
		parts = parts[:len(parts)-1]
	}
	if len(parts)%3 != 0 {
		return nil, fmt.Errorf("cannot parse git log output: got %d fields", len(parts))
	}
	for i := 0; i < len(parts); i += 3 {
		full := strings.ToLower(string(parts[i]))
		if !isHexID(full) {
			return nil, fmt.Errorf("cannot parse git log commit ID: %q", string(parts[i]))
		}
		author := strings.ToValidUTF8(string(parts[i+1]), "�")
		subject := firstLine(string(parts[i+2]))
		result[full] = Commit{Commit: full, Subject: subject, Author: author}
	}
	return result, nil
}

func firstLine(body string) string {
	if i := strings.IndexByte(body, '\n'); i >= 0 {
		body = body[:i]
	}
	body = strings.TrimSuffix(body, "\r")
	return strings.ToValidUTF8(body, "�")
}

func splitOutputLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	text := strings.TrimSuffix(string(b), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}
