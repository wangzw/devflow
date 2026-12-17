package external

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
)

const commitQueryLimit = 30 * time.Second

// cloneSet classifies a project's clones by what git can still read from them.
type cloneSet struct {
	registeredPath    string            // registered clone recorded for the project; empty when another project took it.
	registered        string            // opened registered clone; empty when registeredPath is empty or cannot be opened.
	complete          []string          // other clones that open and have complete history.
	shallow           []string          // open shallow clones; the registered clone appears here too when shallow.
	unreadable        []string          // clones that cannot be opened.
	unreadableReasons map[string]string // git's reason for each unreadable clone.
}

func (s cloneSet) registeredShallow() bool {
	return s.registered != "" && slices.Contains(s.shallow, s.registered)
}

func (s *cloneSet) addUnreadable(path, reason string) {
	s.unreadable = append(s.unreadable, path)
	if s.unreadableReasons == nil {
		s.unreadableReasons = make(map[string]string)
	}
	s.unreadableReasons[path] = reason
}

func (s cloneSet) unreadablePath(path string) string {
	if reason := s.unreadableReasons[path]; reason != "" {
		return path + ": " + reason
	}
	return path
}

func (s cloneSet) unreadableDetails() string {
	parts := make([]string, len(s.unreadable))
	for i, path := range s.unreadable {
		parts[i] = s.unreadablePath(path)
	}
	return strings.Join(parts, ", ")
}

// OnTarget reports whether commit is the target branch's saved head or one of
// its ancestors, looking only in the registered clone. An error means the answer
// could not be computed.
func (m *module) OnTarget(ctx context.Context, id ProjectID, commit string) (bool, error) {
	if err := validateCommitID("commit", commit); err != nil {
		return false, err
	}
	limited, cancel := withLimit(ctx, m.clock, commitQueryLimit)
	defer cancel()

	var registeredPath, head string
	err := dbtx.Read(limited, m.db, func(tx *gorm.DB) error {
		clone, _, readErr := m.clonesOf(tx, id)
		if readErr != nil {
			return readErr
		}
		registeredPath = clone
		head, readErr = m.targetHead(tx, id)
		return readErr
	})
	if err != nil {
		return false, commitQueryError(ctx, limited, err, "read target branch tip")
	}
	set, err := m.registeredCloneSet(limited, registeredPath)
	if err != nil {
		return false, commitQueryError(ctx, limited, err, "verify clone")
	}
	if reqErr := requireRegisteredClone(set); reqErr != nil {
		return false, reqErr
	}
	on, err := m.onTargetAt(limited, set, head, commit)
	if err != nil {
		return false, commitQueryError(ctx, limited, err, "check whether commit is on target branch")
	}
	return on, nil
}

func (m *module) registeredCloneSet(ctx context.Context, path string) (cloneSet, error) {
	set := cloneSet{registeredPath: path}
	if path == "" {
		return set, nil
	}
	shallow, reason, err := m.classifyCloneRoot(ctx, path)
	if err != nil {
		return cloneSet{}, err
	}
	if reason != "" {
		set.addUnreadable(path, reason)
		return set, nil
	}
	set.registered = path
	if shallow {
		set.shallow = append(set.shallow, path)
	}
	return set, nil
}

// onTargetAt answers OnTarget against a fixed target head, using only the
// registered clone.
func (m *module) onTargetAt(ctx context.Context, set cloneSet, targetHead, commit string) (bool, error) {
	if err := requireRegisteredClone(set); err != nil {
		return false, err
	}
	if targetHead == "" {
		return false, apperr.New(apperr.ExternalUnavailable, "target branch has not been read yet")
	}
	found, err := m.git.Exists(ctx, set.registered, nil, []string{targetHead, commit})
	if err != nil {
		return false, err
	}
	headFull := found[targetHead]
	if headFull == "" {
		return false, apperr.New(apperr.ExternalUnavailable, "target branch tip %s is not in registered clone %s", targetHead, set.registered)
	}
	commitFull := found[commit]
	if commitFull == "" {
		return false, nil
	}
	if commitFull == headFull {
		return true, nil
	}
	return m.git.IsAncestor(ctx, set.registered, nil, commitFull, headFull)
}

// NotReachable returns the commits not reachable from from, keeping the caller's
// spelling, order and duplicates. An error means reachability could not be
// computed.
func (m *module) NotReachable(ctx context.Context, id ProjectID, from string, commits []string) ([]string, error) {
	if err := validateCommitID("from", from); err != nil {
		return nil, err
	}
	for i, commit := range commits {
		if err := validateCommitID(fmt.Sprintf("commits[%d]", i), commit); err != nil {
			return nil, err
		}
	}
	limited, cancel := withLimit(ctx, m.clock, commitQueryLimit)
	defer cancel()

	if len(commits) == 0 {
		var registered string
		if err := dbtx.Read(limited, m.db, func(tx *gorm.DB) error {
			var readErr error
			registered, _, readErr = m.clonesOf(tx, id)
			return readErr
		}); err != nil {
			return nil, commitQueryError(ctx, limited, err, "read project")
		}
		if registered == "" {
			return nil, apperr.New(apperr.ExternalUnavailable, "%s", emptyRegisteredCloneDetail)
		}
		return []string{}, nil
	}

	set, err := m.openClones(limited, id)
	if err != nil {
		return nil, commitQueryError(ctx, limited, err, "verify clone")
	}
	err = requireRegisteredClone(set)
	if err != nil {
		return nil, err
	}

	ids := make([]string, 1, len(commits)+1)
	ids[0] = from
	ids = append(ids, commits...)
	found, err := m.git.Exists(limited, set.registered, set.complete, ids)
	if err != nil {
		return nil, commitQueryError(ctx, limited, err, "look up commit")
	}
	fromFull := found[from]
	if fromFull == "" {
		return nil, missingCommitError("from", from, set)
	}

	existing := make(map[string]string, len(commits))
	unique := make([]string, 0, len(commits))
	seen := make(map[string]struct{}, len(commits))
	for _, commit := range commits {
		full, ok := found[commit]
		if !ok || full == "" {
			continue
		}
		existing[commit] = full
		if _, duplicate := seen[full]; duplicate {
			continue
		}
		seen[full] = struct{}{}
		unique = append(unique, full)
	}

	unreachable := make(map[string]struct{})
	if len(unique) > 0 {
		outside, err := m.git.RevList(limited, set.registered, set.complete, unique, []string{fromFull})
		if err != nil {
			return nil, commitQueryError(ctx, limited, err, "check whether commit is reachable")
		}
		for _, full := range outside {
			unreachable[full] = struct{}{}
		}
	}

	result := make([]string, 0)
	for _, commit := range commits {
		full, ok := existing[commit]
		if !ok {
			result = append(result, commit)
			continue
		}
		if _, notReachable := unreachable[full]; notReachable {
			result = append(result, commit)
		}
	}
	return result, nil
}

// SegmentCommits returns the commits reachable from tip but not from base,
// newest first, as full commit IDs. A base that is tip or is not an ancestor of
// tip is invalid-argument; other errors mean the result could not be computed.
func (m *module) SegmentCommits(ctx context.Context, id ProjectID, tip, base string) ([]string, error) {
	if err := validateCommitID("tip", tip); err != nil {
		return nil, err
	}
	if err := validateCommitID("base", base); err != nil {
		return nil, err
	}
	limited, cancel := withLimit(ctx, m.clock, commitQueryLimit)
	defer cancel()

	set, err := m.openClones(limited, id)
	if err != nil {
		return nil, commitQueryError(ctx, limited, err, "verify clone")
	}
	err = requireRegisteredClone(set)
	if err != nil {
		return nil, err
	}

	found, err := m.git.Exists(limited, set.registered, set.complete, []string{tip, base})
	if err != nil {
		return nil, commitQueryError(ctx, limited, err, "look up commit")
	}
	tipFull := found[tip]
	if tipFull == "" {
		return nil, missingCommitError("tip", tip, set)
	}
	baseFull := found[base]
	if baseFull == "" {
		return nil, missingCommitError("base", base, set)
	}
	if tipFull == baseFull {
		return nil, apperr.New(apperr.InvalidArgument, "segment base %s is already tip %s", base, tip)
	}
	ancestor, err := m.git.IsAncestor(limited, set.registered, set.complete, baseFull, tipFull)
	if err != nil {
		return nil, commitQueryError(ctx, limited, err, "check whether base is an ancestor of tip")
	}
	if !ancestor {
		return nil, apperr.New(apperr.InvalidArgument, "segment base %s is not an ancestor of tip %s", base, tip)
	}
	commits, err := m.git.RevList(limited, set.registered, set.complete, []string{tipFull}, []string{baseFull})
	if err != nil {
		return nil, commitQueryError(ctx, limited, err, "read segment commits")
	}
	return commits, nil
}

// openClones reads the project's clones in one read-only transaction and then
// checks each outside the transaction with git.
func (m *module) openClones(ctx context.Context, id ProjectID) (cloneSet, error) {
	var registeredPath string
	var rows []cloneRow
	if err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		var err error
		registeredPath, rows, err = m.clonesOf(tx, id)
		return err
	}); err != nil {
		return cloneSet{}, err
	}

	set := cloneSet{registeredPath: registeredPath}
	for _, row := range rows {
		shallow, reason, err := m.classifyCloneRoot(ctx, row.Path)
		if err != nil {
			return cloneSet{}, err
		}
		if reason != "" {
			set.addUnreadable(row.Path, reason)
			continue
		}
		if registeredPath != "" && row.Path == registeredPath {
			set.registered = row.Path
			if shallow {
				set.shallow = append(set.shallow, row.Path)
			}
			continue
		}
		if shallow {
			set.shallow = append(set.shallow, row.Path)
			continue
		}
		set.complete = append(set.complete, row.Path)
	}
	return set, nil
}

func (m *module) classifyCloneRoot(ctx context.Context, path string) (bool, string, error) {
	shallow, err := m.git.IsShallow(ctx, path)
	if err != nil {
		if ctx.Err() != nil {
			return false, "", err
		}
		return false, err.Error(), nil
	}
	return shallow, "", nil
}

func validateCommitID(param, value string) error {
	if len(value) < 7 || len(value) > 64 {
		return apperr.New(apperr.InvalidArgument, "parameter %s must be a 7 to 64 digit hexadecimal commit ID: %q", param, value)
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return apperr.New(apperr.InvalidArgument, "parameter %s is not a hexadecimal commit ID: %q", param, value)
	}
	return nil
}

func requireRegisteredClone(set cloneSet) error {
	if set.registeredPath == "" {
		return apperr.New(apperr.ExternalUnavailable, "%s", emptyRegisteredCloneDetail)
	}
	if set.registered == "" {
		return apperr.New(apperr.ExternalUnavailable, "cannot open registered clone: %s", set.unreadablePath(set.registeredPath))
	}
	if set.registeredShallow() {
		return apperr.New(apperr.ExternalUnavailable, "registered clone %s is a shallow clone with incomplete history", set.registered)
	}
	return nil
}

func missingCommitError(param, value string, set cloneSet) error {
	var b strings.Builder
	fmt.Fprintf(&b, "cannot find %s commit %s", param, value)
	if len(set.unreadable) > 0 {
		fmt.Fprintf(&b, "; unreadable clones: %s", set.unreadableDetails())
	}
	if len(set.shallow) > 0 {
		fmt.Fprintf(&b, "; shallow clones not used as alternate object stores: %s", strings.Join(set.shallow, ", "))
	}
	return apperr.New(apperr.ExternalUnavailable, "%s", b.String())
}

func commitQueryError(parent, limited context.Context, err error, action string) error {
	if err == nil {
		return nil
	}
	if parent.Err() == nil && limited != nil && limited.Err() != nil &&
		errors.Is(context.Cause(limited), context.DeadlineExceeded) {
		return apperr.Wrap(apperr.ExternalUnavailable, err, "%s timed out (%d seconds)", action, int(commitQueryLimit/time.Second))
	}
	if _, ok := apperr.CodeOf(err); ok {
		return err
	}
	if callerCanceled(parent, err) {
		return err
	}
	return apperr.Wrap(apperr.ExternalUnavailable, err, "%s failed: %v", action, err)
}
