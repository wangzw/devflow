package evals

import (
	"bytes"
	"encoding/json"
	"slices"
	"time"
)

// Issue is an issue as recorded at the end of a run. Its fields match
// fakegithub.IssueDetail and are defined separately here so this package does
// not depend on that one.
type Issue struct {
	// Number is the issue number within its repository.
	Number int
	// Title is the issue title.
	Title string
	// State is "open" or "closed".
	State string
	// Labels are the names of labels attached to the issue.
	Labels []string
	// CreatedAt and UpdatedAt are when the issue was created and last changed.
	CreatedAt, UpdatedAt time.Time
	// ClosedAt is when the issue was closed; zero while open.
	ClosedAt time.Time
	// ReopenedAt holds the reopen times.
	ReopenedAt []time.Time
	// Deleted marks an issue absent from reads.
	Deleted bool
	// TransferredTo is the "owner/repo#number" it was transferred to, if any.
	TransferredTo string
	// ID is the GitHub issue id.
	ID int64
	// Body and Type are the issue body and type.
	Body, Type string
	// StateReason is completed, not_planned or duplicate; empty when none.
	StateReason string
	// Assignees are the login names assigned to the issue.
	Assignees []string
	// Parent is the parent issue number; zero for none.
	Parent int
	// Comments are the issue comments in creation order.
	Comments []IssueComment
}

// IssueComment is one comment on an Issue.
type IssueComment struct {
	// ID is the GitHub comment id.
	ID int64
	// Author and Body are the comment's author login and text.
	Author, Body string
	// CreatedAt is when the comment was created.
	CreatedAt time.Time
}

// Record is the complete state observed at the end of a scenario run.
type Record struct {
	// Actions are the actions from the session output stream and both doubles.
	Actions []Action
	// SessionDurationMS and SessionCostUSD are the duration and cost reported
	// by the session's latest result event.
	SessionDurationMS int64
	SessionCostUSD    float64
	// Ledger holds each project's ledger.show and reconcile.list as JSON.
	Ledger json.RawMessage
	// Issues holds each project's issues at the end of the run.
	Issues map[string][]Issue
	// Heads holds each project's remote branch heads.
	Heads map[string]map[string]string
	// Local holds each project's remaining branches and worktrees in the
	// session clone.
	Local map[string][]string
	// Files holds the files written under .workflow/ by the session, keyed
	// by path.
	Files map[string]string
}

// Clone returns a deep copy of r.
func (r Record) Clone() Record {
	out := r
	out.Actions = cloneActions(r.Actions)
	out.Ledger = cloneRaw(r.Ledger)
	out.Issues = cloneIssues(r.Issues)
	out.Heads = cloneHeads(r.Heads)
	out.Local = cloneStringSlices(r.Local)
	out.Files = cloneStringMap(r.Files)
	return out
}

// MergeActions returns a copy of actions ordered by Start and renumbered from
// zero in Seq. Actions with equal Start keep their input order.
func MergeActions(actions []Action) []Action {
	out := cloneActions(actions)
	slices.SortStableFunc(out, func(a, b Action) int {
		if a.Start.Before(b.Start) {
			return -1
		}
		if b.Start.Before(a.Start) {
			return 1
		}
		return 0
	})
	for i := range out {
		out[i].Seq = i
	}
	return out
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return nil
	}
	return bytes.Clone(raw)
}

func cloneAction(a Action) Action {
	a.Args = cloneRaw(a.Args)
	a.Result = cloneRaw(a.Result)
	return a
}

func cloneActions(in []Action) []Action {
	if in == nil {
		return nil
	}
	out := make([]Action, len(in))
	for i := range in {
		out[i] = cloneAction(in[i])
	}
	return out
}

func cloneIssue(i Issue) Issue {
	out := i
	out.Labels = slices.Clone(i.Labels)
	out.ReopenedAt = slices.Clone(i.ReopenedAt)
	out.Assignees = slices.Clone(i.Assignees)
	out.Comments = slices.Clone(i.Comments)
	return out
}

func cloneIssues(in map[string][]Issue) map[string][]Issue {
	if in == nil {
		return nil
	}
	out := make(map[string][]Issue, len(in))
	for project, issues := range in {
		if issues == nil {
			out[project] = nil
			continue
		}
		copied := make([]Issue, len(issues))
		for i := range issues {
			copied[i] = cloneIssue(issues[i])
		}
		out[project] = copied
	}
	return out
}

func cloneHeads(in map[string]map[string]string) map[string]map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]map[string]string, len(in))
	for project, heads := range in {
		if heads == nil {
			out[project] = nil
			continue
		}
		copied := make(map[string]string, len(heads))
		for branch, commit := range heads {
			copied[branch] = commit
		}
		out[project] = copied
	}
	return out
}

func cloneStringSlices(in map[string][]string) map[string][]string {
	if in == nil {
		return nil
	}
	out := make(map[string][]string, len(in))
	for key, values := range in {
		out[key] = slices.Clone(values)
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
