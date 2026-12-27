// Package stats computes period statistics and defect-origin reports from the
// ledger and renders them as tables and CSV.
package stats

import (
	"encoding/json"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
)

// Report is the statistics response for a project and date range.
type Report struct {
	// Project is the project's full name.
	Project string `json:"project"`
	// From is the first local date in YYYY-MM-DD.
	From string `json:"from"`
	// To is the last local date in YYYY-MM-DD.
	To string `json:"to"`
	// Units holds the ended units in range.
	Units []UnitRow `json:"units"`
	// Summary holds project-level counts, medians and totals.
	Summary Summary `json:"summary"`
	// Sessions holds the current owners and assignees of the ended units and the
	// project's sessions with usage in range.
	Sessions []SessionRow `json:"sessions"`
}

// MarshalJSON writes a null units or sessions list as an empty array.
func (r Report) MarshalJSON() ([]byte, error) {
	type plain Report
	p := plain(r)
	p.Units = listOrEmpty(p.Units)
	p.Sessions = listOrEmpty(p.Sessions)
	return json.Marshal(p)
}

// OriginsReport is the defect-origins response for a project and date range.
type OriginsReport struct {
	// Project is the project's full name.
	Project string `json:"project"`
	// From is the first local date in YYYY-MM-DD.
	From string `json:"from"`
	// To is the last local date in YYYY-MM-DD.
	To string `json:"to"`
	// Units holds the landed bug-fix units in range.
	Units []OriginRow `json:"units"`
}

// MarshalJSON writes a null units list as an empty array.
func (r OriginsReport) MarshalJSON() ([]byte, error) {
	type plain OriginsReport
	p := plain(r)
	p.Units = listOrEmpty(p.Units)
	return json.Marshal(p)
}

// ItemView is the display form of an item in reports.
type ItemView struct {
	// ID is the item ID.
	ID ledger.ItemID `json:"id"`
	// Kind is the item kind.
	Kind ledger.Kind `json:"kind"`
	// Title is the item title.
	Title string `json:"title"`
	// Issue is the project-qualified issue number, or null when none.
	Issue *string `json:"issue"`
	// Status is the display label of the item's status event.
	Status string `json:"status"`
}

// UnitRow holds the statistics of one ended unit.
type UnitRow struct {
	// Item is the unit.
	Item ItemView `json:"item"`
	// Ended is how the unit ended: landed, completed or withdrawn.
	Ended string `json:"ended"`
	// EndedAt is when the unit ended.
	EndedAt time.Time `json:"ended_at"`
	// Plan is the latest planned scope.
	Plan Plan `json:"plan"`
	// Submitted is the latest submitted change size, or null when none.
	Submitted *Size `json:"submitted"`
	// Landed is the latest landed change size, or null when none.
	Landed *Size `json:"landed"`
	// Review holds the review counts.
	Review Review `json:"review"`
	// Phases holds the transition durations and counts.
	Phases []Phase `json:"phases"`
	// Waits holds the waits on the unit and its work items.
	Waits Waits `json:"waits"`
	// Blocked holds the dependency and pending blocked durations.
	Blocked Blocked `json:"blocked"`
	// Tokens holds the tokens and active links of the unit and its work items.
	Tokens UnitTokens `json:"tokens"`
}

// MarshalJSON writes a null phases list as an empty array.
func (u UnitRow) MarshalJSON() ([]byte, error) {
	type plain UnitRow
	p := plain(u)
	p.Phases = listOrEmpty(p.Phases)
	return json.Marshal(p)
}

// Plan is the planned scope of a unit.
type Plan struct {
	// WorkItems is the number of work items in the plan.
	WorkItems *int `json:"work_items"`
	// LongestChain is the length of the longest start dependency chain.
	LongestChain *int `json:"longest_chain"`
	// FirstBatch is the number of work items that can start at once.
	FirstBatch *int `json:"first_batch"`
	// DeclaredItems is the number of work items declared by the session.
	DeclaredItems *int `json:"declared_items"`
	// CodeLines is the estimated number of changed code lines.
	CodeLines *int `json:"code_lines"`
	// Files is the estimated number of changed files.
	Files *int `json:"files"`
}

// Size is the recorded change size of a submitted or landed event.
type Size struct {
	// State is the size state.
	State ledger.SizeState `json:"state"`
	// Commits is the number of commits when State is ready.
	Commits *int `json:"commits"`
	// Base is the base commit when State is ready.
	Base *string `json:"base"`
	// BaseDerived reports whether Base was derived from the target branch.
	BaseDerived *bool `json:"base_derived"`
	// Code holds the code file changes.
	Code *SizeLines `json:"code"`
	// Test holds the test file changes.
	Test *SizeLines `json:"test"`
	// Docs holds the documentation file changes.
	Docs *SizeLines `json:"docs"`
	// Generated holds the generated file changes.
	Generated *SizeLines `json:"generated"`
}

// SizeLines holds the file and line counts of one file category.
type SizeLines struct {
	// Files is the number of changed files.
	Files int `json:"files"`
	// Added is the number of added lines.
	Added int `json:"added"`
	// Deleted is the number of deleted lines.
	Deleted int `json:"deleted"`
}

// Review holds the review counts of a unit.
type Review struct {
	// Rounds is the number of returns.
	Rounds int `json:"rounds"`
	// ReturnedItems is the sum of returned items over returns.
	ReturnedItems int `json:"returned_items"`
	// HandledItems is the sum of handled items over submissions.
	HandledItems int `json:"handled_items"`
}

// Phase is the total duration and count of one transition of a unit.
type Phase struct {
	// Name is the transition as <previous>..<next>.
	Name string `json:"name"`
	// Seconds is the total duration in seconds.
	Seconds float64 `json:"seconds"`
	// Count is the number of occurrences.
	Count int `json:"count"`
}

// Waits holds the wait duration and count of each kind on a unit and its work items.
type Waits struct {
	// Answer is waiting for another session's answer.
	Answer Wait `json:"answer"`
	// Load is waiting for host load.
	Load Wait `json:"load"`
	// Conflict is waiting for a conflicting item.
	Conflict Wait `json:"conflict"`
	// External is waiting for an external condition.
	External Wait `json:"external"`
}

// Wait is the total duration in seconds and count of one wait kind.
type Wait struct {
	// Seconds is the total duration in seconds.
	Seconds float64 `json:"seconds"`
	// Count is the number of ended waits.
	Count int `json:"count"`
}

// Blocked holds the seconds a unit was blocked by dependencies and pending items.
type Blocked struct {
	// Start is the seconds blocked at the start step.
	Start float64 `json:"start"`
	// Board is the seconds blocked at the board step.
	Board float64 `json:"board"`
	// Pending is the seconds with an unresolved pending item.
	Pending float64 `json:"pending"`
}

// UnitTokens holds the tokens attributed to a unit and its active agent links.
type UnitTokens struct {
	// Input is the input token count.
	Input int64 `json:"input"`
	// Output is the output token count.
	Output int64 `json:"output"`
	// CacheRead is the cache read token count.
	CacheRead int64 `json:"cache_read"`
	// CacheCreation is the cache creation token count.
	CacheCreation int64 `json:"cache_creation"`
	// Links is the number of links that have not been removed.
	Links int `json:"links"`
}

// Summary holds project-level counts, medians and totals.
type Summary struct {
	// Counts holds the ended unit counts.
	Counts SummaryCounts `json:"counts"`
	// Plan holds the planned scope statistics.
	Plan SummaryPlan `json:"plan"`
	// Submitted holds the submitted change size statistics.
	Submitted SizeSummary `json:"submitted"`
	// Landed holds the landed change size statistics.
	Landed SizeSummary `json:"landed"`
	// Review holds the review statistics.
	Review SummaryReview `json:"review"`
	// Phases holds the phase statistics by name.
	Phases map[string]PhaseSummary `json:"phases"`
	// Waits holds the wait statistics.
	Waits SummaryWaits `json:"waits"`
	// Blocked holds the blocked duration statistics.
	Blocked SummaryBlocked `json:"blocked"`
	// Tokens holds the token and link statistics.
	Tokens SummaryTokens `json:"tokens"`
}

// MarshalJSON writes a null phases map as an empty object.
func (s Summary) MarshalJSON() ([]byte, error) {
	type plain Summary
	p := plain(s)
	if p.Phases == nil {
		p.Phases = map[string]PhaseSummary{}
	}
	return json.Marshal(p)
}

// SummaryCounts holds the number of units ended in each way.
type SummaryCounts struct {
	// Landed is the number of landed units.
	Landed int `json:"landed"`
	// Completed is the number of completed units.
	Completed int `json:"completed"`
	// Withdrawn is the number of withdrawn units.
	Withdrawn int `json:"withdrawn"`
}

// SummaryPlan holds the median and total of each planned scope field.
type SummaryPlan struct {
	// WorkItems is the planned work item count.
	WorkItems Stat `json:"work_items"`
	// LongestChain is the longest start dependency chain.
	LongestChain Stat `json:"longest_chain"`
	// FirstBatch is the number of work items that can start at once.
	FirstBatch Stat `json:"first_batch"`
	// DeclaredItems is the declared work item count.
	DeclaredItems Stat `json:"declared_items"`
	// CodeLines is the estimated changed code lines.
	CodeLines Stat `json:"code_lines"`
	// Files is the estimated changed file count.
	Files Stat `json:"files"`
}

// SizeSummary holds the median and total of each change size field.
type SizeSummary struct {
	// Commits is the commit count.
	Commits Stat `json:"commits"`
	// Code holds the code file statistics.
	Code FileSummary `json:"code"`
	// Test holds the test file statistics.
	Test FileSummary `json:"test"`
	// Docs holds the documentation file statistics.
	Docs FileSummary `json:"docs"`
	// Generated holds the generated file statistics.
	Generated FileSummary `json:"generated"`
}

// FileSummary holds the median and total of one file category's counts.
type FileSummary struct {
	// Files is the changed file count.
	Files Stat `json:"files"`
	// Added is the added line count.
	Added Stat `json:"added"`
	// Deleted is the deleted line count.
	Deleted Stat `json:"deleted"`
}

// SummaryReview holds the median and total of each review count.
type SummaryReview struct {
	// Rounds is the number of returns.
	Rounds Stat `json:"rounds"`
	// ReturnedItems is the returned item count.
	ReturnedItems Stat `json:"returned_items"`
	// HandledItems is the handled item count.
	HandledItems Stat `json:"handled_items"`
}

// PhaseSummary holds the median and total of one phase's seconds and count.
type PhaseSummary struct {
	// Seconds is the phase duration.
	Seconds Stat `json:"seconds"`
	// Count is the number of occurrences.
	Count Stat `json:"count"`
}

// SummaryWaits holds the median and total of each wait kind.
type SummaryWaits struct {
	// Answer is waiting for another session's answer.
	Answer WaitSummary `json:"answer"`
	// Load is waiting for host load.
	Load WaitSummary `json:"load"`
	// Conflict is waiting for a conflicting item.
	Conflict WaitSummary `json:"conflict"`
	// External is waiting for an external condition.
	External WaitSummary `json:"external"`
}

// WaitSummary holds the median and total of one wait kind's seconds and count.
type WaitSummary struct {
	// Seconds is the wait duration.
	Seconds Stat `json:"seconds"`
	// Count is the number of ended waits.
	Count Stat `json:"count"`
}

// SummaryBlocked holds the median and total of each blocked duration.
type SummaryBlocked struct {
	// Start is the start-step blocked duration.
	Start Stat `json:"start"`
	// Board is the board-step blocked duration.
	Board Stat `json:"board"`
	// Pending is the unresolved pending duration.
	Pending Stat `json:"pending"`
}

// SummaryTokens holds the median and total of each token count and link count.
type SummaryTokens struct {
	// Input is the input token count.
	Input Stat `json:"input"`
	// Output is the output token count.
	Output Stat `json:"output"`
	// CacheRead is the cache read token count.
	CacheRead Stat `json:"cache_read"`
	// CacheCreation is the cache creation token count.
	CacheCreation Stat `json:"cache_creation"`
	// Links is the active link count.
	Links Stat `json:"links"`
}

// Stat is a nullable median and total.
type Stat struct {
	// Median is the median, or null when no value contributes.
	Median *float64 `json:"median"`
	// Total is the sum, or null when no value contributes.
	Total *float64 `json:"total"`
}

// SessionRow holds the usage of one session listed in a report.
type SessionRow struct {
	// Session is the session's current name.
	Session string `json:"session"`
	// Retired reports whether the session record has been retired.
	Retired bool `json:"retired"`
	// Tokens holds the session's token groups.
	Tokens SessionTokens `json:"tokens"`
	// Requests is the model request count.
	Requests int `json:"requests"`
	// Tools holds the tool call and failure counts by name.
	Tools []ToolUse `json:"tools"`
}

// MarshalJSON writes a null tools list as an empty array.
func (r SessionRow) MarshalJSON() ([]byte, error) {
	type plain SessionRow
	p := plain(r)
	p.Tools = listOrEmpty(p.Tools)
	return json.Marshal(p)
}

// SessionTokens holds the four token groups of a session.
type SessionTokens struct {
	// Total is the sum of the other three groups.
	Total TokenGroup `json:"total"`
	// Overhead is the tokens of the session's own requests.
	Overhead TokenGroup `json:"overhead"`
	// Attributed is the tokens attributed to agent links.
	Attributed TokenGroup `json:"attributed"`
	// Unattributed is the tokens with no attribution.
	Unattributed TokenGroup `json:"unattributed"`
}

// TokenGroup holds the four token classes and their sum.
type TokenGroup struct {
	// Input is the input token count.
	Input int64 `json:"input"`
	// Output is the output token count.
	Output int64 `json:"output"`
	// CacheRead is the cache read token count.
	CacheRead int64 `json:"cache_read"`
	// CacheCreation is the cache creation token count.
	CacheCreation int64 `json:"cache_creation"`
	// Total is the sum of the four token classes.
	Total int64 `json:"total"`
}

// ToolUse holds the call and failure counts of one tool.
type ToolUse struct {
	// Name is the tool name.
	Name string `json:"name"`
	// Calls is the number of calls.
	Calls int `json:"calls"`
	// Failures is the number of failed calls.
	Failures int `json:"failures"`
}

// OriginRow holds the origin information of one landed bug-fix unit.
type OriginRow struct {
	// Item is the unit.
	Item ItemView `json:"item"`
	// Issue holds the snapshot fields of the unit's issue.
	Issue IssueView `json:"issue"`
	// LandedAt is when the selected landing was recorded.
	LandedAt time.Time `json:"landed_at"`
	// IntroducedBy holds the recorded defect origin.
	IntroducedBy IntroducedBy `json:"introduced_by"`
	// Trace holds the code trace of the selected landing.
	Trace Trace `json:"trace"`
	// Status is agree, recorded-only, traced-only, conflict or none.
	Status string `json:"status"`
	// Common holds the units present on both sides.
	Common []ItemView `json:"common"`
	// Dismissal is present only for conflict.
	Dismissal *Dismissal `json:"dismissal,omitempty"`
}

// MarshalJSON writes a null common list as an empty array.
func (r OriginRow) MarshalJSON() ([]byte, error) {
	type plain OriginRow
	p := plain(r)
	p.Common = listOrEmpty(p.Common)
	return json.Marshal(p)
}

// IssueView holds the snapshot fields of an issue.
type IssueView struct {
	// Number is the issue number.
	Number int `json:"number"`
	// Title is the issue title.
	Title string `json:"title"`
	// CreatedAt is when the issue was created.
	CreatedAt time.Time `json:"created_at"`
}

// IntroducedBy holds the recorded defect origin of a unit.
type IntroducedBy struct {
	// State is units, unknown or unrecorded.
	State string `json:"state"`
	// Items holds the introducing units when State is units.
	Items []ItemView `json:"items"`
	// Unknown is the reason when State is unknown, otherwise null.
	Unknown *string `json:"unknown"`
}

// MarshalJSON writes a null items list as an empty array.
func (i IntroducedBy) MarshalJSON() ([]byte, error) {
	type plain IntroducedBy
	p := plain(i)
	p.Items = listOrEmpty(p.Items)
	return json.Marshal(p)
}

// Trace holds the recorded code trace of one landing.
type Trace struct {
	// State is ready, pending or unavailable.
	State string `json:"state"`
	// Detail explains a pending or unavailable state.
	Detail string `json:"detail"`
	// TracedAt is the result or latest attempt time, or null when untried.
	TracedAt *time.Time `json:"traced_at"`
	// Fixes holds the fix commits and their states.
	Fixes []TraceFix `json:"fixes"`
	// Units holds the traced lines grouped by unit when State is ready.
	Units []TraceUnit `json:"units"`
	// Unmatched holds the traced lines without a unit when State is ready.
	Unmatched []TraceLine `json:"unmatched"`
}

// MarshalJSON writes null fixes, units, or unmatched lists as empty arrays.
func (t Trace) MarshalJSON() ([]byte, error) {
	type plain Trace
	p := plain(t)
	p.Fixes = listOrEmpty(p.Fixes)
	p.Units = listOrEmpty(p.Units)
	p.Unmatched = listOrEmpty(p.Unmatched)
	return json.Marshal(p)
}

// TraceFix holds the trace state of one fix commit.
type TraceFix struct {
	// Commit is the fix commit.
	Commit string `json:"commit"`
	// State is untried, ready, pending or unavailable.
	State string `json:"state"`
	// Detail explains why the fix commit was not traced.
	Detail string `json:"detail"`
	// TracedAt is the latest attempt time, or null when untried.
	TracedAt *time.Time `json:"traced_at"`
}

// TraceUnit groups the traced lines written by one unit.
type TraceUnit struct {
	// Item is the unit that wrote the lines.
	Item ItemView `json:"item"`
	// Lines is the total line count across the unit's commits.
	Lines int `json:"lines"`
	// Commits holds the unit's write commits.
	Commits []TraceLine `json:"commits"`
}

// MarshalJSON writes a null commits list as an empty array.
func (u TraceUnit) MarshalJSON() ([]byte, error) {
	type plain TraceUnit
	p := plain(u)
	p.Commits = listOrEmpty(p.Commits)
	return json.Marshal(p)
}

// TraceLine holds the line count attributed to one fix and write commit pair.
type TraceLine struct {
	// Fix is the fix commit.
	Fix string `json:"fix"`
	// Commit is the commit that wrote the changed or deleted lines.
	Commit string `json:"commit"`
	// Lines is the number of lines.
	Lines int `json:"lines"`
}

// Dismissal holds whether an origin conflict was dismissed and why.
type Dismissal struct {
	// Dismissed reports whether the conflict was dismissed with a reason.
	Dismissed bool `json:"dismissed"`
	// Reason is the dismissal reason, or null when not dismissed.
	Reason *string `json:"reason"`
	// At is when the dismissal was recorded, or null when not dismissed.
	At *time.Time `json:"at"`
}

func listOrEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
