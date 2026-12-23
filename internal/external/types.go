package external

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"
)

// ProjectID is a project's database identifier; zero means none.
type ProjectID int64

// Project is a registered repository.
type Project struct {
	ID           ProjectID // database identifier.
	Name         string    // owner/repo, with the case GitHub uses.
	Target       string    // target branch.
	Baseline     string    // tip of the target branch at registration, or a later tip after its history was rewritten.
	Clone        string    // registered main clone path; empty when none is registered or another project took it.
	RegisteredAt time.Time // time of first registration.
}

// Source identifies where outside state is read from.
type Source string

const (
	// SourceGitHub is state read from GitHub.
	SourceGitHub Source = "github"
	// SourceRemote is state read from the remote repository.
	SourceRemote Source = "remote"
	// SourceClone is state read from a local clone.
	SourceClone Source = "clone"
)

// Facts is a snapshot of a project's outside state.
type Facts struct {
	Issues         []Issue              // all issues in the repository, including closed ones, excluding pull requests.
	Branches       []Branch             // branches seen across remotes and clones, including the target branch.
	Worktrees      []Worktree           // worktrees other than the clones' main ones.
	PullRequests   []PullRequest        // open pull requests.
	TargetHead     string               // tip of the target branch in the snapshot; empty until read successfully.
	CI             *CIRound             // latest round; nil when none.
	CIFailure      *CIRound             // latest round that leaves the target branch failing; nil when not failing.
	CIFailingSince time.Time            // start of the current consecutive failure; zero when not failing.
	ReadAt         map[Source]time.Time // start of the latest successful read per source; zero means never read.
}

// Issue is an issue in the repository.
type Issue struct {
	Number      int       // issue number.
	Title       string    // issue title.
	Open        bool      // whether the issue is open.
	StateLabels []string  // all labels on the issue.
	Type        string    // issue type name, such as Bug; empty when the issue has no type.
	CreatedAt   time.Time // when the issue was created, in UTC; zero before backfill.
	ClosedAt    time.Time // zero while open.
	ReopenedAt  time.Time // most recent reopening; zero if never reopened.
}

// Branch is a branch as seen across remotes and local clones.
type Branch struct {
	Name       string    // branch name.
	Places     []Place   // places where the branch exists.
	AppearedAt time.Time // most recent time the branch went from absent everywhere to present; first observation counts.
}

// Place is one location where a branch exists.
type Place struct {
	Remote    bool      // whether this place is on a remote.
	Clone     string    // local clone path; empty for a remote.
	Commit    string    // commit at this place.
	ChangedAt time.Time // most recent time the tip at this place changed to Commit.
}

// Worktree is a worktree of a clone other than its main one.
type Worktree struct {
	Path       string    // worktree path.
	Clone      string    // clone containing the worktree.
	Branch     string    // checked-out branch, or the branch being rebased during a rebase; empty when none.
	Commit     string    // checked-out commit.
	AppearedAt time.Time // most recent time the worktree appeared; first observation counts.
}

// PullRequest is an open pull request.
type PullRequest struct {
	Number     int       // pull request number.
	Title      string    // pull request title.
	Branch     string    // head branch, or owner:branch for another repository.
	Commit     string    // head commit.
	OpenedAt   time.Time // when it was opened on GitHub.
	AppearedAt time.Time // most recent time it appeared; reopening after closing counts.
}

// CIRound is one attempt of the target branch's CI.
type CIRound struct {
	Commit     string    // commit the round ran for.
	Attempt    int       // run attempt number.
	StartedAt  time.Time // when the run started.
	FinishedAt time.Time // zero while unfinished.
	Failed     []string  // names of failed jobs.
	URL        string    // workflow run URL.
}

// TargetCommit is a commit seen entering the target branch's history and still on it.
type TargetCommit struct {
	Commit  string    // commit ID.
	Subject string    // subject line of the commit.
	Author  string    // author name.
	SeenAt  time.Time // when the commit was seen on the target branch.
}

// Outage is a period during which a source could not be read.
type Outage struct {
	Source Source    // source that could not be read.
	From   time.Time // when reads started failing.
	To     time.Time // when reads recovered; zero while the source has not recovered.
	Detail string    // reason the source could not be read.
}

// CommentCount is the number of processed issue comments and the latest
// comment creation time; Latest is zero when there are no comments.
type CommentCount struct {
	Count  int
	Latest time.Time
}

// IssueRef identifies an issue in a project.
type IssueRef struct {
	ProjectID ProjectID
	Issue     int
}

// Commit is a resolved commit's full ID and committer date.
type Commit struct {
	SHA string    // full commit ID.
	At  time.Time // committer date; zero when it could not be read.
}

// CommitState is the outcome of resolving a commit prefix.
type CommitState string

const (
	// CommitExists means the commit exists.
	CommitExists CommitState = "exists"
	// CommitMissing means the commit definitely does not exist.
	CommitMissing CommitState = "missing"
	// CommitUnknown means existence could not be determined.
	CommitUnknown CommitState = "unknown"
)

// LinearState is the result of validating a merge segment's history.
type LinearState string

const (
	// LinearOK means head is a linear descendant of base.
	LinearOK LinearState = "linear"
	// LinearNotDescendant means base is not an ancestor of head.
	LinearNotDescendant LinearState = "not-descendant"
	// LinearMergeCommit means base..head contains a merge commit.
	LinearMergeCommit LinearState = "merge-commit"
)

// CommitRelation describes where head sits relative to base.
type CommitRelation string

const (
	// CommitIdentical reports that base and head name the same commit.
	CommitIdentical CommitRelation = "identical"
	// CommitAhead reports that head contains base.
	CommitAhead CommitRelation = "ahead"
	// CommitBehind reports that base contains head.
	CommitBehind CommitRelation = "behind"
	// CommitDiverged reports that neither commit contains the other.
	CommitDiverged CommitRelation = "diverged"
)

// Lines counts files and changed lines in one category.
type Lines struct {
	Files   int // number of changed files in the category.
	Added   int // lines added in the category.
	Deleted int // lines deleted in the category.
}

// Size is the net change between base and tip, split by file category.
type Size struct {
	Base        string   // base commit used for the calculation.
	BaseDerived bool     // whether Base was derived from the target branch.
	Commits     []string // commits reachable from tip but not Base, newest first.
	Code        Lines    // source code files and their changed lines.
	Test        Lines    // test files and their changed lines.
	Docs        Lines    // documentation files and their changed lines.
	Generated   Lines    // generated files and their changed lines.
	Rules       int      // version of the built-in classification rules.
}

// Blamed is a commit that wrote lines a commit changed or deleted and how many.
type Blamed struct {
	Commit string // full lowercase commit ID of the writer.
	Lines  int    // number of lines attributed to Commit.
}

// ErrBlameTimeout marks a Blame call that exceeded its 30-second limit.
var ErrBlameTimeout = errors.New("timed out (30 seconds)")

// Change is an external change recorded for other modules.
type Change struct {
	Seq       int64           // ascending sequence number.
	ProjectID ProjectID       // project the change belongs to.
	Kind      string          // one of the Change* constants.
	At        time.Time       // when the change happened.
	Data      json.RawMessage // encoded data for the change kind.
}

const (
	// ChangeIssueComment reports a new comment on an issue.
	ChangeIssueComment = "issue-comment"
	// ChangeTargetMoved reports that the target branch moved.
	ChangeTargetMoved = "target-moved"
	// ChangeTargetCIFinished reports that a CI round for a target commit finished.
	ChangeTargetCIFinished = "target-ci-finished"
	// ChangeTargetCIFailed reports that a CI round failed the target branch.
	ChangeTargetCIFailed = "target-ci-failed"
	// ChangeTargetCIRecovered reports that the target branch CI recovered.
	ChangeTargetCIRecovered = "target-ci-recovered"
)

// IssueCommentData is the Data of an issue-comment change.
type IssueCommentData struct {
	Issue     int    `json:"issue"`      // issue number.
	CommentID int64  `json:"comment_id"` // comment ID.
	Author    string `json:"author"`     // author login.
	Body      string `json:"body"`       // comment body.
	URL       string `json:"url"`        // comment URL.
}

// TargetMovedData is the Data of a target-moved change.
type TargetMovedData struct {
	From   string `json:"from"`   // previous target tip.
	To     string `json:"to"`     // new target tip.
	Forced bool   `json:"forced"` // whether the target was force-updated.
}

// TargetCIFinishedData is the Data of a target-ci-finished change.
type TargetCIFinishedData struct {
	Commit     string    `json:"commit"`      // commit the run was for.
	Attempt    int       `json:"attempt"`     // run attempt number.
	StartedAt  time.Time `json:"started_at"`  // when the run started.
	FinishedAt time.Time `json:"finished_at"` // when the run finished.
}

// TargetCIFailedData is the Data of a target-ci-failed change.
type TargetCIFailedData struct {
	Commit string   `json:"commit"` // commit the run was for.
	Failed []string `json:"failed"` // names of failed jobs.
	URL    string   `json:"url"`    // workflow run URL.
}

// TargetCIRecoveredData is the Data of a target-ci-recovered change.
type TargetCIRecoveredData struct {
	Commit string `json:"commit"` // commit the CI recovered on.
}

// Service is the external module's interface to other modules.
type Service interface {
	// Register registers the project cloned at path and records path as its clone.
	// An already registered repository keeps its ID and updates its name; a non-empty target sets its target branch, while an empty target uses GitHub's default branch for a new project or keeps an existing project's target.
	// It returns invalid-argument for an unusable path, clone, origin, repository, branch or project name, external-unavailable when GitHub, git or the clone's remote cannot be read, and caller cancellation unchanged.
	Register(ctx context.Context, path, target string) (Project, error)
	// Locate returns the clone containing dir and the project full name in its origin, without network access or registration. For a submodule it returns the submodule's git directory and project. It returns invalid-argument for an unusable dir or origin, and external-unavailable when local git cannot read the clone.
	Locate(ctx context.Context, dir string) (clone, name string, err error)
	// AddClone records clone in the project and removes that path from any other project, clearing another project's registered clone when it was that path; it never turns a user-registered clone into a session clone, and repeated calls have the same result.
	// It returns unknown-project when id does not exist.
	AddClone(tx *gorm.DB, id ProjectID, clone string) error
	// Find finds a project by full name, case-insensitively.
	// It returns unknown-project with the registered projects listed when name is malformed or not registered.
	Find(tx *gorm.DB, name string) (Project, error)
	// Get returns the project with the given ID.
	// It returns unknown-project with the registered projects listed when id does not exist.
	Get(tx *gorm.DB, id ProjectID) (Project, error)
	// List returns all projects in name order.
	List(tx *gorm.DB) ([]Project, error)

	// Facts returns the project's current outside snapshot.
	Facts(tx *gorm.DB, id ProjectID) (Facts, error)
	// TargetCommits returns commits seen entering the target branch that are still on it.
	TargetCommits(tx *gorm.DB, id ProjectID) ([]TargetCommit, error)
	// Outages returns outages overlapping the period after since.
	Outages(tx *gorm.DB, id ProjectID, since time.Time) ([]Outage, error)
	// IssueComments counts comments on issue in project id with change sequence after after and through through, excluding sequences in except, and returns the latest comment creation time. It reads only external_issue_comments inside the caller's transaction and returns plain errors.
	IssueComments(tx *gorm.DB, id ProjectID, issue int, after, through int64, except []int64) (CommentCount, error)
	// CommentedIssues returns distinct issues having at least one comment with change sequence at most through, sorted by project ID then issue. It reads only external_issue_comments inside the caller's transaction and returns plain errors.
	CommentedIssues(tx *gorm.DB, through int64) ([]IssueRef, error)

	// ResolveCommit resolves sha to its full commit ID and committer date. It
	// returns invalid-argument when sha is not hexadecimal, shorter than 7
	// characters or longer than 64; this is a definite rejection, not a failure
	// to compute. Other errors mean the result could not be computed, not that
	// the commit is missing. Commit is zero for CommitMissing; CommitUnknown
	// keeps sha in SHA and leaves At zero; CommitExists has the full SHA, with
	// At zero if the committer date could not be read.
	ResolveCommit(ctx context.Context, id ProjectID, sha string) (Commit, CommitState, error)
	// OnTarget reports whether commit is TargetHead or one of its ancestors. An error means the answer could not be computed.
	OnTarget(ctx context.Context, id ProjectID, commit string) (bool, error)
	// NotReachable returns the commits in commits that are not reachable from from, in the given spelling. An error means reachability could not be computed.
	NotReachable(ctx context.Context, id ProjectID, from string, commits []string) ([]string, error)
	// SegmentCommits returns the commits of the merge segment ending at tip with base as its base. An invalid-argument error is a definite rejection (base is tip or not its ancestor); other errors mean the result could not be computed.
	SegmentCommits(ctx context.Context, id ProjectID, tip, base string) ([]string, error)
	// ChangeSize returns the net change between base and tip, deriving base from the target branch when base is empty. An invalid-argument error is a definite rejection: tip or base is malformed; tip or a non-empty base is missing from all clones, including shallow clones; base is tip or is not an ancestor of tip; or, when deriving base, tip has no common ancestor with the target branch tip or the common ancestor is tip. Other errors mean the result could not be computed.
	ChangeSize(ctx context.Context, id ProjectID, tip, base string) (Size, error)
	// Blame returns the commits that wrote the parent lines commit changed or deleted, summed per writer and ordered by line count descending, then commit ID ascending. A root commit returns an empty list; definite rejections return invalid-argument, and a shallow registered clone, a commit only in a shallow clone, unreadable clones or git failures return external-unavailable. Timeouts wrap ErrBlameTimeout and caller cancellation returns context.Cause(ctx) unchanged.
	Blame(ctx context.Context, id ProjectID, commit string) ([]Blamed, error)
	// Token returns the cached GitHub credential, obtaining it lazily when none is cached. Credential failures return an apperr auth-error with the redacted shared auth error as cause; caller cancellation returns the context cause unchanged. Safe for concurrent use.
	Token(ctx context.Context) (string, error)
	// ValidateSegmentLinear reports whether base..head is a linear history in the project's registered clone, fetching missing commits safely when necessary. It returns invalid-argument for a malformed base or head, unknown-project when id does not exist, and external-unavailable when the registered clone is missing, unreadable or shallow, the commits remain missing after fetching, or git fails. Caller cancellation returns context.Cause(ctx) unchanged.
	ValidateSegmentLinear(ctx context.Context, id ProjectID, base, head string) (LinearState, error)
	// SegmentDiffFiles returns the changed file paths between base and head in the project's registered clone without fetching. It returns invalid-argument for a malformed base or head, unknown-project when id does not exist, and external-unavailable for a missing, unreadable or shallow clone, missing commits, or git failures. Caller cancellation returns context.Cause(ctx) unchanged.
	SegmentDiffFiles(ctx context.Context, id ProjectID, base, head string) ([]string, error)
	// LocalCommitRelation reports where head sits relative to base using only commits already present in the project's registered clone, without fetching. It returns invalid-argument for a malformed base or head, unknown-project when id does not exist, and external-unavailable for a missing, unreadable or shallow clone, missing commits, or git failures. Caller cancellation returns context.Cause(ctx) unchanged.
	LocalCommitRelation(ctx context.Context, id ProjectID, base, head string) (CommitRelation, error)
	// Refresh performs an observation round now and returns after results are written. Any failed source returns an error while successful sources are written.
	Refresh(ctx context.Context, id ProjectID) error

	// Changes returns changes with Seq greater than after in ascending Seq order, up to limit.
	Changes(tx *gorm.DB, after int64, limit int) ([]Change, error)
	// Subscribe returns a new channel of capacity 1 on every call. Each commit of
	// changes wakes all subscribers; a subscriber that is not receiving does not
	// block the writer.
	Subscribe() <-chan struct{}
}
