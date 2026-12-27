package scene

import (
	"fmt"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func (u *Unit) advance(event ledger.Event) error {
	if u == nil || u.h == nil {
		return fmt.Errorf("unit is not initialized")
	}
	from := u.state
	if err := checkTransition(from, u.ended, u.hasSegment(), event); err != nil {
		return err
	}

	switch event {
	case ledger.EventDispatched:
		if err := u.stepDispatched(from); err != nil {
			return err
		}
	case ledger.EventStarted:
		if err := u.stepStarted(); err != nil {
			return err
		}
	case ledger.EventSubmitted:
		if err := u.stepSubmitted(); err != nil {
			return err
		}
	case ledger.EventApproved:
		if err := u.stepApproved(); err != nil {
			return err
		}
	case ledger.EventReturned:
		if err := u.stepReturned(); err != nil {
			return err
		}
	case ledger.EventBoarded:
		if err := u.stepBoarded(); err != nil {
			return err
		}
	case ledger.EventUnboarded:
		if err := u.stepUnboarded(); err != nil {
			return err
		}
	case ledger.EventLanded:
		if err := u.stepLanded(); err != nil {
			return err
		}
	case ledger.EventCompleted:
		if err := u.stepCompleted(); err != nil {
			return err
		}
	case ledger.EventWithdrawn:
		if err := u.stepWithdrawn(); err != nil {
			return err
		}
	case ledger.EventReopened:
		if err := u.stepReopened(); err != nil {
			return err
		}
	case ledger.EventReplanned:
		if err := u.stepReplanned(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("event %q cannot be recorded on a unit", event)
	}
	u.h.Settle()
	return nil
}

func (u *Unit) hasSegment() bool {
	return u.Segment != ""
}

func checkTransition(from ledger.Event, ended, hasSegment bool, to ledger.Event) error {
	if ended {
		if to == ledger.EventReopened && (from == ledger.EventLanded || from == ledger.EventCompleted || from == ledger.EventWithdrawn) {
			return nil
		}
		if to == ledger.EventLanded && from == ledger.EventWithdrawn && hasSegment {
			return nil
		}
		return fmt.Errorf("unit is already ended at %s; cannot move to %s", from, to)
	}
	if to == ledger.EventReopened {
		return fmt.Errorf("unit is not ended at %s; cannot reopen", from)
	}
	switch to {
	case ledger.EventDispatched:
		if isOpenUnitState(from) {
			return nil
		}
	case ledger.EventReplanned:
		if isOpenUnitState(from) {
			return nil
		}
	case ledger.EventStarted:
		switch from {
		case ledger.EventDispatched, ledger.EventReturned, ledger.EventUnboarded, ledger.EventSubmitted, ledger.EventApproved:
			return nil
		}
	case ledger.EventSubmitted:
		if from == ledger.EventStarted {
			return nil
		}
	case ledger.EventApproved:
		if from == ledger.EventSubmitted {
			return nil
		}
	case ledger.EventReturned:
		switch from {
		case ledger.EventSubmitted, ledger.EventApproved, ledger.EventUnboarded, ledger.EventBoarded:
			return nil
		}
	case ledger.EventBoarded:
		if from == ledger.EventApproved || from == ledger.EventUnboarded {
			return nil
		}
	case ledger.EventUnboarded:
		if from == ledger.EventBoarded {
			return nil
		}
	case ledger.EventLanded:
		switch {
		case from == ledger.EventBoarded:
			return nil
		case (from == ledger.EventReturned || from == ledger.EventWithdrawn) && hasSegment:
			return nil
		}
	case ledger.EventCompleted:
		if from == ledger.EventApproved {
			return nil
		}
	case ledger.EventWithdrawn:
		if isOpenUnitState(from) {
			return nil
		}
	default:
		return fmt.Errorf("event %q cannot be recorded on a unit", to)
	}
	return fmt.Errorf("unit is at %s; cannot skip steps to %s", from, to)
}

func isOpenUnitState(event ledger.Event) bool {
	switch event {
	case ledger.EventCreated, ledger.EventDispatched, ledger.EventStarted, ledger.EventSubmitted,
		ledger.EventReturned, ledger.EventApproved, ledger.EventBoarded, ledger.EventUnboarded,
		ledger.EventReopened:
		return true
	}
	return false
}

func (u *Unit) record(s *testkit.FakeSession, args map[string]any) {
	args["items"] = []string{u.ID}
	for key, value := range u.reported {
		if _, exists := args[key]; !exists {
			args[key] = value
		}
	}
	s.Do(u.t, "ledger.record", args, nil)
}

// recordWithDefaults fills the self-reported content the shipped rules require
// while letting explicit step fields and ToWithReported override them.
func (u *Unit) recordWithDefaults(s *testkit.FakeSession, defaults, args map[string]any) {
	merged := make(map[string]any, len(defaults)+len(u.reported)+len(args))
	for key, value := range defaults {
		merged[key] = value
	}
	for key, value := range u.reported {
		merged[key] = value
	}
	for key, value := range args {
		merged[key] = value
	}
	u.record(s, merged)
}

// CompleteWorkItems records completed on every direct work item of the unit
// that is still open, as the unit's assignee when one is set and otherwise as
// its owner. Fixtures call it before a unit is submitted or ends so a healthy
// unit does not leave open work items behind.
func (u *Unit) CompleteWorkItems() {
	u.t.Helper()
	items := u.openWorkItems()
	if len(items) == 0 {
		return
	}
	s := u.assignee
	if s == nil {
		s = u.owner
	}
	for _, item := range items {
		id := strconv.FormatInt(int64(item.ID), 10)
		s.Do(u.t, "ledger.record", map[string]any{
			"items": []string{id},
			"event": string(ledger.EventCompleted),
		}, nil)
	}
	u.h.Settle()
}

func (u *Unit) openWorkItems() []ledger.Item {
	svc := testkit.Resolve[ledger.Service](u.h)
	var items []ledger.Item
	err := dbtx.Read(u.t.Context(), u.h.DB(), func(tx *gorm.DB) error {
		var listErr error
		items, listErr = svc.List(tx, ledger.Filter{
			Project: u.projectID,
			Parent:  u.itemID,
			Kinds:   []ledger.Kind{ledger.KindWorkItem},
		})
		return listErr
	})
	if err != nil {
		u.t.Fatalf("scene: listing work items of unit %s: %v", u.ID, err)
		return nil
	}
	open := make([]ledger.Item, 0, len(items))
	for _, item := range items {
		if item.Status == ledger.EventCompleted || item.Status == ledger.EventWithdrawn {
			continue
		}
		open = append(open, item)
	}
	return open
}

func (u *Unit) planMetrics() []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": u.planDeclaredItems},
		{"name": "plan-code-lines", "value": 0},
		{"name": "plan-files", "value": 0},
		{"name": "plan-review-lines", "value": 0},
	}
}

func (u *Unit) submissionBase() string {
	if u.Commit == "" {
		return ""
	}
	if out, err := u.repo().Git(u.dir, "rev-parse", u.Commit+"^"); err == nil {
		if base := strings.TrimSpace(out); base != "" {
			return base
		}
	}
	return u.Base
}

// ToWithReported advances the unit like To and merges reported self-reported
// content fields into the recorded event.
func (u *Unit) ToWithReported(event ledger.Event, reported map[string]any) {
	u.t.Helper()
	previous := u.reported
	u.reported = reported
	defer func() { u.reported = previous }()
	u.To(event)
}

func (u *Unit) requireAssignee() *testkit.FakeSession {
	if u.assignee == nil {
		u.t.Fatalf("scene: unit %s needs an assignee session for this step", u.ID)
		return u.owner
	}
	return u.assignee
}

func (u *Unit) assigneeName() string {
	return u.sessionName(u.requireAssignee())
}

func (u *Unit) stepDispatched(from ledger.Event) error {
	if u.assignee == nil {
		return fmt.Errorf("dispatching needs an assignee session")
	}
	name := u.assigneeName()
	parentIssue, changeParentIssue, err := u.taskDispatchIssue()
	if err != nil {
		return err
	}
	u.recordWithDefaults(u.owner, map[string]any{
		"metrics": u.planMetrics(),
	}, map[string]any{
		"event":    string(ledger.EventDispatched),
		"assignee": name,
	})
	if changeParentIssue {
		parentIssue.UpdatedAt = u.now()
		u.h.GitHub().SetIssue(u.project, *parentIssue)
	}
	if from == ledger.EventCreated || from == ledger.EventReopened {
		u.state = ledger.EventDispatched
	}
	return nil
}

// taskDispatchIssue returns the parent task's issue and whether dispatching
// this unit must change its status label. The issue is copied from FakeGitHub
// so only Labels and UpdatedAt change; title, body, other labels, state and
// comments stay as they are. An allowed status label already present is left
// untouched.
func (u *Unit) taskDispatchIssue() (*fakegithub.Issue, bool, error) {
	if u.parent == "" {
		return nil, false, nil
	}
	parentID, parseErr := strconv.ParseInt(u.parent, 10, 64)
	if parseErr != nil {
		return nil, false, fmt.Errorf("parent item ID %q is not numeric", u.parent)
	}
	svc := testkit.Resolve[ledger.Service](u.h)
	var issueNo int
	err := dbtx.Read(u.t.Context(), u.h.DB(), func(tx *gorm.DB) error {
		parent, getErr := svc.Get(tx, ledger.ItemID(parentID))
		if getErr != nil {
			return getErr
		}
		if parent.Kind != ledger.KindTask || parent.Ended || parent.Issue == 0 {
			return nil
		}
		issueNo = parent.Issue
		return nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("checking the parent task's issue state: %w", err)
	}
	if issueNo == 0 {
		return nil, false, nil
	}
	for _, existing := range u.h.GitHub().Issues(u.project) {
		if existing.Number != issueNo {
			continue
		}
		other := make([]string, 0, len(existing.Labels))
		statuses := make([]string, 0, 1)
		for _, label := range existing.Labels {
			if isStatusLabel(label) {
				statuses = append(statuses, label)
				continue
			}
			other = append(other, label)
		}
		if len(statuses) == 1 && (statuses[0] == "in-progress" || statuses[0] == "needs-acceptance") {
			return &existing, false, nil
		}
		existing.Labels = append(other, "in-progress")
		return &existing, true, nil
	}
	return nil, false, fmt.Errorf("parent task %s issue #%d is not in FakeGitHub", u.parent, issueNo)
}

func isStatusLabel(label string) bool {
	switch label {
	case "in-progress", "needs-info", "needs-acceptance":
		return true
	default:
		return false
	}
}

func (u *Unit) stepStarted() error {
	branch, commit, err := u.startWorkBranch()
	if err != nil {
		return err
	}
	u.requireAssignee()
	u.record(u.assignee, map[string]any{
		"event":  string(ledger.EventStarted),
		"branch": branch,
	})
	u.Branch = branch
	u.Commit = commit
	u.state = ledger.EventStarted
	u.setStatusLabel("in-progress")
	return nil
}

func (u *Unit) stepSubmitted() error {
	u.requireAssignee()
	head, err := u.branchHead()
	if err != nil {
		return err
	}
	if head != "" {
		u.Commit = head
	}
	if u.Commit == "" {
		return fmt.Errorf("submitting needs a commit on the work branch")
	}
	u.recordWithDefaults(u.assignee, map[string]any{
		"reason":  "submitted by scene",
		"base":    u.submissionBase(),
		"metrics": []map[string]any{{"name": "handled-items", "value": 1}},
	}, map[string]any{
		"event":  string(ledger.EventSubmitted),
		"commit": u.Commit,
	})
	u.state = ledger.EventSubmitted
	u.setStatusLabel("needs-acceptance")
	return nil
}

func (u *Unit) stepApproved() error {
	if u.Commit == "" {
		return fmt.Errorf("approving needs the submitted commit")
	}
	u.recordWithDefaults(u.owner, map[string]any{
		"reason": "approved by scene",
	}, map[string]any{
		"event":  string(ledger.EventApproved),
		"commit": u.Commit,
	})
	u.state = ledger.EventApproved
	u.setStatusLabel("")
	return nil
}

func (u *Unit) stepReturned() error {
	args := map[string]any{
		"event": string(ledger.EventReturned),
		"note":  "returned",
	}
	if u.Commit != "" {
		args["commit"] = u.Commit
	}
	u.recordWithDefaults(u.owner, map[string]any{
		"metrics": []map[string]any{{"name": "returned-items", "value": 1}},
	}, args)
	u.state = ledger.EventReturned
	u.setStatusLabel("in-progress")
	return nil
}

func (u *Unit) stepBoarded() error {
	if err := u.retireSegments(); err != nil {
		return err
	}
	segment, tip, base, err := u.buildSegment()
	if err != nil {
		return err
	}
	u.Segment, u.Tip, u.Base = segment, tip, base
	u.segments = append(u.segments, segment)
	u.usedSegments = append(u.usedSegments, segment)
	u.requireAssignee()
	u.record(u.assignee, map[string]any{
		"event":  string(ledger.EventBoarded),
		"branch": segment,
		"commit": tip,
		"base":   base,
	})
	u.state = ledger.EventBoarded
	return nil
}

func (u *Unit) stepUnboarded() error {
	s := u.assignee
	if s == nil {
		s = u.owner
	}
	u.record(s, map[string]any{
		"event": string(ledger.EventUnboarded),
		"note":  "unboarded",
	})
	if err := u.retireSegments(); err != nil {
		return err
	}
	u.state = ledger.EventUnboarded
	return nil
}

func (u *Unit) stepLanded() error {
	if err := u.landSegment(); err != nil {
		return err
	}
	if err := u.cleanupAfterEnd(); err != nil {
		return err
	}
	u.closeIssue()
	u.state = ledger.EventLanded
	u.ended = true
	return nil
}

func (u *Unit) stepCompleted() error {
	if err := u.cleanupAfterEnd(); err != nil {
		return err
	}
	u.closeIssue()
	s := u.assignee
	if s == nil {
		s = u.owner
	}
	u.record(s, map[string]any{
		"event": string(ledger.EventCompleted),
	})
	u.state = ledger.EventCompleted
	u.ended = true
	return nil
}

func (u *Unit) stepWithdrawn() error {
	u.record(u.owner, map[string]any{
		"event": string(ledger.EventWithdrawn),
		"note":  "withdrawn",
	})
	// A unit withdrawn without unboarding keeps its merge segment for a
	// subsequent manual Land; cleanup happens after landing as usual.
	if u.Segment == "" {
		if err := u.cleanupAfterEnd(); err != nil {
			return err
		}
	}
	u.closeIssue()
	u.state = ledger.EventWithdrawn
	u.ended = true
	return nil
}

func (u *Unit) stepReopened() error {
	u.record(u.owner, map[string]any{
		"event": string(ledger.EventReopened),
		"note":  "reopened",
	})
	u.reopenIssue()
	u.Branch, u.Commit = "", ""
	u.Segment, u.Tip, u.Base = "", "", ""
	u.started = false
	u.state = ledger.EventReopened
	u.ended = false
	return nil
}

func (u *Unit) stepReplanned() error {
	u.recordWithDefaults(u.owner, map[string]any{
		"reason":  "replanned by scene",
		"metrics": u.planMetrics(),
	}, map[string]any{
		"event": string(ledger.EventReplanned),
		"note":  "replanned",
	})
	return nil
}
