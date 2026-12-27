package dashboard

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
)

func wirePtr[T any](v T) *T { return &v }

func wireDecodeJSON(t *testing.T, data []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	return v
}

func wireAssertJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	gotValue := wireDecodeJSON(t, got)
	wantValue := wireDecodeJSON(t, []byte(want))
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Errorf("JSON mismatch\n got: %s\nwant: %s", got, want)
	}
}

func wireDecodeResponse(t *testing.T, data []byte) response {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r response
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return r
}

// TestWireFilledResponse checks that a fully populated response encodes the
// keys, nesting, and values of the data interface example.
func TestWireFilledResponse(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, loc)
	raisedAt := time.Date(2026, 12, 17, 7, 0, 0, 0, loc)
	statusAt := time.Date(2026, 12, 17, 9, 20, 0, 0, loc)
	unitStatusAt := time.Date(2026, 12, 17, 8, 0, 0, 0, loc)
	since := time.Date(2026, 12, 17, 9, 0, 0, 0, loc)
	endedAt := time.Date(2026, 12, 16, 15, 45, 0, 0, loc)
	decidedAt := time.Date(2026, 12, 17, 8, 0, 0, 0, loc)
	correctedAt := clock.Local(time.Date(2026, 12, 17, 2, 30, 0, 0, time.UTC))
	lastRecorded := time.Date(2026, 12, 17, 9, 55, 0, 0, loc)
	registeredAt := time.Date(2026, 12, 16, 9, 0, 0, 0, loc)
	lastReceived := time.Date(2026, 12, 17, 9, 56, 0, 0, loc)
	lastQueriedAt := time.Date(2026, 12, 17, 9, 57, 0, 0, loc)
	offlineSince := time.Date(2026, 12, 17, 9, 30, 0, 0, loc)
	lastCallAt := time.Date(2026, 12, 17, 9, 0, 0, 0, loc)
	oldestUnreadAt := time.Date(2026, 12, 17, 9, 50, 0, 0, loc)
	firstFailedAt := time.Date(2026, 12, 17, 8, 0, 0, 0, loc)
	lastFailedAt := time.Date(2026, 12, 17, 9, 0, 0, 0, loc)
	waitTaskAt := time.Date(2026, 12, 17, 9, 30, 0, 0, loc)
	waitLoadAt := time.Date(2026, 12, 17, 9, 35, 0, 0, loc)
	waitWorkAt := time.Date(2026, 12, 17, 9, 40, 0, 0, loc)
	waitSessionAt := time.Date(2026, 12, 17, 9, 45, 0, 0, loc)
	signalAt := time.Date(2026, 12, 17, 9, 0, 0, 0, loc)
	workItemView := itemView{
		ID:    ledger.ItemID(15),
		Kind:  ledger.KindWorkItem,
		Title: "Export CSV",
		Issue: nil,
	}
	finishedTask := itemView{
		ID:     ledger.ItemID(9),
		Kind:   ledger.KindTask,
		Title:  "Deliver the Dashboard web page",
		Issue:  wirePtr("example/app#9"),
		Status: ledger.EventCreated.Label(),
	}
	blockedTarget := itemView{
		ID:     ledger.ItemID(17),
		Kind:   ledger.KindUnit,
		Title:  "Statistics trend chart",
		Issue:  wirePtr("example/app#17"),
		Status: ledger.EventStarted.Label(),
	}
	conflictItem := itemView{
		ID:     ledger.ItemID(12),
		Kind:   ledger.KindUnit,
		Title:  "Embed web files",
		Issue:  wirePtr("example/app#12"),
		Status: ledger.EventApproved.Label(),
	}

	filled := response{
		Now:      now,
		Projects: wireSlice[string]{"example/app"},
		Waiting: wireSlice[waitingEntry]{{
			Project:            "example/app",
			ID:                 ledger.PendingID(1),
			Kind:               ledger.PendingDecision,
			Question:           "Deploy <base> to the test environment?",
			QuestionHTML:       "Deploy &lt;base&gt; to the test environment?",
			Context:            "- build passes\n- tests pass",
			ContextHTML:        "<ul>\n<li>build passes</li>\n<li>tests pass</li>\n</ul>",
			Options:            wireSlice[string]{"Deploy to the test environment", "Check **locally** only"},
			OptionsHTML:        wireSlice[string]{"Deploy to the test environment", "Check <strong>locally</strong> only"},
			Recommendation:     "Deploy to the test environment",
			RecommendationHTML: "<p>Deploy to the test environment</p>",
			RaisedBy:           "architect",
			RaisedAt:           raisedAt,
			Item: &itemView{
				ID:     ledger.ItemID(19),
				Kind:   ledger.KindUnit,
				Title:  "Verify deployment in the test environment",
				Issue:  wirePtr("example/app#19"),
				Status: ledger.EventDispatched.Label(),
			},
		}},
		Active: activeView{
			Tasks: wireSlice[taskEntry]{{
				Project: "example/app",
				Item: itemView{
					ID:     ledger.ItemID(9),
					Kind:   ledger.KindTask,
					Title:  "Deliver the Dashboard web page",
					Issue:  wirePtr("example/app#9"),
					Status: ledger.EventCreated.Label(),
				},
				Owner:       wirePtr("architect"),
				Summary:     "6 units, 2 landed",
				TotalUnits:  6,
				LandedUnits: 2,
				AllUnits:    wireSlice[unitEntry]{},
				Waits: wireSlice[waitEntry]{{
					Project:       "example/app",
					ID:            ledger.WaitID(1),
					Kind:          ledger.WaitAnswer,
					WaitedSession: wirePtr("architect"),
					Reason:        "Which page layout?",
					ReasonHTML:    "Which page layout?",
					StartedAt:     waitTaskAt,
				}},
				Units: wireSlice[unitEntry]{{
					Project: "example/app",
					Item: itemView{
						ID:     ledger.ItemID(12),
						Kind:   ledger.KindUnit,
						Title:  "Embed web files",
						Issue:  wirePtr("example/app#12"),
						Status: ledger.EventApproved.Label(),
					},
					Session:      wirePtr("engineer-1"),
					SessionRole:  sessionRoleAssignee,
					StatusAt:     statusAt,
					UsualSeconds: wirePtr(int64(2700)),
					UsualCount:   7,
					Blocked: wireSlice[blockedEntry]{
						{Kind: blockedKindDependency, Text: "waiting for Unit 17 to land", Item: &blockedTarget, Until: wirePtr(ledger.EventLanded)},
						{Kind: blockedKindPending, Text: "Waiting for a decision: Deploy to the test environment?"},
					},
					Waits: wireSlice[waitEntry]{
						{
							Project:      "example/app",
							ID:           ledger.WaitID(2),
							Kind:         ledger.WaitLoad,
							Reason:       "two end-to-end test runs use all cores",
							ReasonHTML:   "two end-to-end test runs use all cores",
							StartedAt:    waitLoadAt,
							HostLoad1:    wirePtr(13.2),
							HostCPUs:     wirePtr(128),
							HostMemRatio: wirePtr(0.92),
						},
						{
							Project:       "example/app",
							ID:            ledger.WaitID(3),
							Kind:          ledger.WaitAnswer,
							WaitedSession: wirePtr("architect"),
							Reason:        "Which columns?",
							ReasonHTML:    "Which columns?",
							StartedAt:     waitWorkAt,
							WorkItem:      &workItemView,
						},
					},
				}},
			}},
			Units: wireSlice[unitEntry]{{
				Project: "example/app",
				Item: itemView{
					ID:     ledger.ItemID(21),
					Kind:   ledger.KindUnit,
					Title:  "Complete end-to-end tests",
					Issue:  wirePtr("example/app#21"),
					Status: ledger.EventStarted.Label(),
				},
				Session:      wirePtr("engineer-2"),
				SessionRole:  sessionRoleOwner,
				StatusAt:     unitStatusAt,
				UsualSeconds: wirePtr(int64(3600)),
				UsualCount:   8,
				Blocked:      wireSlice[blockedEntry]{},
			}},
		},
		Anomalies: wireSlice[anomalyEntry]{{
			Project: "example/app",
			ID:      reconcile.AnomalyID(3),
			Kind:    reconcile.KindOverdue,
			Item: &itemView{
				ID:     ledger.ItemID(17),
				Kind:   ledger.KindUnit,
				Title:  "Statistics trend chart",
				Issue:  wirePtr("example/app#17"),
				Status: ledger.EventStarted.Label(),
			},
			Text:       "Description text",
			Since:      since,
			Recipients: wireSlice[string]{"engineer-1"},
		}},
		AnomalySummary: anomalySummary{
			Active: 1,
			Windows: anomalyWindows{
				Days1: anomalyWindow{
					Raised:            1,
					Cleared:           0,
					Dismissed:         1,
					Recurring:         1,
					ByKind:            wireSlice[anomalyKindSummary]{{Kind: reconcile.KindOverdue, Raised: 1, Dismissed: 1, Recurring: 1}},
					TopDismissReasons: wireSlice[anomalyReasonSummary]{{Reason: "known upstream", ReasonHTML: "known upstream", Dismissed: 1, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOverdue}}},
				},
				Days7: anomalyWindow{
					Raised:            2,
					Cleared:           1,
					Dismissed:         2,
					Recurring:         1,
					ByKind:            wireSlice[anomalyKindSummary]{{Kind: reconcile.KindOverdue, Raised: 2, Cleared: 1, Dismissed: 2, Recurring: 1}},
					TopDismissReasons: wireSlice[anomalyReasonSummary]{{Reason: "known upstream", ReasonHTML: "known upstream", Dismissed: 2, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOverdue}}},
				},
				Days30: anomalyWindow{
					Raised:            5,
					Cleared:           2,
					Dismissed:         3,
					Recurring:         1,
					ByKind:            wireSlice[anomalyKindSummary]{{Kind: reconcile.KindOverdue, Raised: 5, Cleared: 2, Dismissed: 3, Recurring: 1}},
					TopDismissReasons: wireSlice[anomalyReasonSummary]{{Reason: "known upstream", ReasonHTML: "known upstream", Dismissed: 3, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOverdue}}},
				},
			},
			ImprovementSignals: wireSlice[anomalyImprovementSignal]{{Reason: "known upstream", ReasonHTML: "known upstream", Dismissed: 2, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOverdue}, LastAt: signalAt}},
			ActiveDetails:      wireSlice[anomalyActiveDetail]{{ID: reconcile.AnomalyID(3), Recurrence: 1, RelatedDismissReason: "known upstream", RelatedDismissReasonHTML: "known upstream", RelatedDismissCount: 2, ImprovementReason: "known upstream", ImprovementReasonHTML: "known upstream", ImprovementDismissed: 2}},
		},
		Stats: wireSlice[projectStats]{{
			Project: "example/app",
			Phases: wireSlice[phaseStats]{{
				Kind:          ledger.KindUnit,
				Name:          "started..submitted",
				From:          ledger.EventStarted,
				FromLabel:     ledger.EventStarted.Label(),
				To:            ledger.EventSubmitted,
				ToLabel:       ledger.EventSubmitted.Label(),
				MedianSeconds: 3600,
				Count:         12,
				Trend: wireSlice[phaseTrendPoint]{
					{Date: "2026-12-16", MedianSeconds: 3300, Count: 2},
				},
			}},
			Returned: returnedStats{
				Count: 3,
				Trend: wireSlice[returnedTrendPoint]{
					{Date: "2026-12-16", Count: 1},
				},
			},
			CI: ciStats{
				MedianSeconds: wirePtr(int64(600)),
				Count:         20,
				Trend: wireSlice[ciTrendPoint]{
					{Date: "2026-12-15", MedianSeconds: 600, Count: 3},
				},
			},
			Tokens: tokenStats{
				Sum:           120000,
				Input:         60000,
				Output:        20000,
				CacheRead:     30000,
				CacheCreation: 10000,
				Attribution: tokenAttributionStats{
					Attributed:        60000,
					MainSessions:      40000,
					UnlinkedSubagents: 20000,
				},
				Trend: wireSlice[tokenTrendPoint]{
					{Date: "2026-12-16", Sum: 5000, Input: 2500, Output: 800, CacheRead: 1200, CacheCreation: 500},
				},
			},
			ReportedContent: reportedContentStats{
				Required:   40,
				Missing:    3,
				Mismatched: 1,
				Corrected:  5,
			},
			Outcomes: outcomeStats{
				UnitsLanded:        3,
				UnitsCompleted:     1,
				WorkItemsCompleted: 6,
				TasksCompleted:     2,
				Trend: wireSlice[outcomeTrendPoint]{
					{Date: "2026-12-16", UnitsLanded: 1, UnitsCompleted: 0, WorkItemsCompleted: 2, TasksCompleted: 1},
				},
			},
			Windows: statsWindows{
				Day: statsWindow{
					Returned: returnedStats{Count: 1, Trend: wireSlice[returnedTrendPoint]{{Date: "2026-12-17", Count: 1}}},
					CI:       ciStats{MedianSeconds: wirePtr(int64(90)), Count: 1, Trend: wireSlice[ciTrendPoint]{{Date: "2026-12-17", MedianSeconds: 90, Count: 1}}},
					Tokens: tokenStats{
						Sum: 70, Input: 40, Output: 30,
						Attribution: tokenAttributionStats{
							Attributed:        40,
							MainSessions:      20,
							UnlinkedSubagents: 10,
						},
						Trend: wireSlice[tokenTrendPoint]{{Date: "2026-12-17", Sum: 70, Input: 40, Output: 30}},
					},
					ReportedContent: reportedContentStats{Required: 2, Corrected: 1},
					Outcomes: outcomeStats{
						UnitsLanded: 1,
						Trend:       wireSlice[outcomeTrendPoint]{{Date: "2026-12-17", UnitsLanded: 1}},
					},
				},
				Week: statsWindow{
					Returned: returnedStats{Count: 2, Trend: wireSlice[returnedTrendPoint]{{Date: "2026-12-16", Count: 2}}},
				},
			},
		}},
		Finished: wireSlice[finishedEntry]{{
			Project: "example/app",
			Item: itemView{
				ID:     ledger.ItemID(13),
				Kind:   ledger.KindUnit,
				Title:  "Browser test harness",
				Issue:  wirePtr("example/app#13"),
				Status: ledger.EventLanded.Label(),
			},
			EndedAt: endedAt,
			Task:    &finishedTask,
		}},
		Decisions: wireSlice[decisionEntry]{{
			Project:      "example/app",
			ID:           ledger.DecisionID(9),
			Source:       "session",
			Question:     "What should the statistics trend chart be drawn with?",
			QuestionHTML: "What should the statistics trend chart be drawn with?",
			Options:      wireSlice[string]{"Inline SVG", "Canvas"},
			OptionsHTML:  wireSlice[string]{"Inline SVG", "Canvas"},
			Choice:       "Inline SVG",
			ChoiceHTML:   "<p>Inline SVG</p>",
			Reason:       "Reason",
			ReasonHTML:   "<p>Reason</p>",
			Undo:         "How to undo",
			UndoHTML:     "How to undo",
			By:           "architect",
			At:           decidedAt,
			CorrectedAt:  &correctedAt,
			Item: &itemView{
				ID:     ledger.ItemID(17),
				Kind:   ledger.KindUnit,
				Title:  "Statistics trend chart",
				Issue:  wirePtr("example/app#17"),
				Status: ledger.EventStarted.Label(),
			},
			Category:          "anomaly_dismissal",
			DismissAnomalyIDs: wireSlice[reconcile.AnomalyID]{41, 42},
		}},
		Sessions: wireSlice[sessionEntry]{{
			Name: "engineer-1",
			OwnerUnits: wireSlice[projectItemView]{{
				Project: "example/app",
				Item: itemView{
					ID:     ledger.ItemID(21),
					Kind:   ledger.KindUnit,
					Title:  "Complete end-to-end tests",
					Issue:  wirePtr("example/app#21"),
					Status: ledger.EventStarted.Label(),
				},
			}},
			AssigneeUnits: wireSlice[projectItemView]{{
				Project: "example/app",
				Item: itemView{
					ID:     ledger.ItemID(12),
					Kind:   ledger.KindUnit,
					Title:  "Embed web files",
					Issue:  wirePtr("example/app#12"),
					Status: ledger.EventApproved.Label(),
				},
			}},
			Waits: wireSlice[waitEntry]{{
				Project:    "example/app",
				ID:         ledger.WaitID(4),
				Kind:       ledger.WaitConflict,
				WaitedItem: &conflictItem,
				Reason:     "Conflicting deployment",
				ReasonHTML: "Conflicting deployment",
				StartedAt:  waitSessionAt,
			}},
			LastRecorded:        wirePtr(lastRecorded),
			RegisteredAt:        registeredAt,
			OfflineSince:        wirePtr(offlineSince),
			LastCallAt:          wirePtr(lastCallAt),
			LastReceived:        wirePtr(lastReceived),
			NoTelemetryReceived: false,
			LastQueriedAt:       wirePtr(lastQueriedAt),
			Wake:                "peers",
			Unread:              2,
			OldestUnreadAt:      wirePtr(oldestUnreadAt),
		}},
		ShelvedChanges: wireSlice[shelvedChange]{{
			Source:        "ledger",
			Sequence:      42,
			Failures:      3,
			LastError:     "could not read ledger",
			FirstFailedAt: firstFailedAt,
			LastFailedAt:  lastFailedAt,
		}},
	}

	want := `{
  "now": "2026-12-17T10:00:00+08:00",
  "projects": ["example/app"],
  "waiting": [{
    "project": "example/app", "id": 1, "kind": "decision", "question": "Deploy <base> to the test environment?", "question_html": "Deploy &lt;base&gt; to the test environment?",
    "context": "- build passes\n- tests pass", "context_html": "<ul>\n<li>build passes</li>\n<li>tests pass</li>\n</ul>",
    "options": ["Deploy to the test environment", "Check **locally** only"], "options_html": ["Deploy to the test environment", "Check <strong>locally</strong> only"],
    "recommendation": "Deploy to the test environment", "recommendation_html": "<p>Deploy to the test environment</p>", "raised_by": "architect",
    "raised_at": "2026-12-17T07:00:00+08:00",
    "item": {"id": 19, "kind": "unit", "title": "Verify deployment in the test environment", "issue": "example/app#19", "status": "Dispatched"}
  }],
  "active": {
    "tasks": [{
      "project": "example/app",
      "item": {"id": 9, "kind": "task", "title": "Deliver the Dashboard web page", "issue": "example/app#9", "status": "Created"},
      "owner": "architect", "summary": "6 units, 2 landed",
      "total_units": 6, "landed_units": 2, "all_units": [],
      "waits": [{
        "project": "example/app", "id": 1, "kind": "answer", "waited_session": "architect", "waited_item": null,
        "reason": "Which page layout?", "reason_html": "Which page layout?", "started_at": "2026-12-17T09:30:00+08:00", "work_item": null,
        "host_load1": null, "host_cpus": null, "host_mem_available_ratio": null
      }],
      "units": [{
        "project": "example/app",
        "item": {"id": 12, "kind": "unit", "title": "Embed web files", "issue": "example/app#12", "status": "Approved"},
        "session": "engineer-1", "session_role": "assignee",
        "status_at": "2026-12-17T09:20:00+08:00", "usual_seconds": 2700, "usual_count": 7,
        "blocked": [{"kind": "dependency", "text": "waiting for Unit 17 to land", "item": {"id": 17, "kind": "unit", "title": "Statistics trend chart", "issue": "example/app#17", "status": "In progress"}, "until": "landed"}, {"kind": "pending", "text": "Waiting for a decision: Deploy to the test environment?", "item": null, "until": null}],
        "waits": [
          {"project": "example/app", "id": 2, "kind": "load", "waited_session": null, "waited_item": null,
           "reason": "two end-to-end test runs use all cores", "reason_html": "two end-to-end test runs use all cores", "started_at": "2026-12-17T09:35:00+08:00", "work_item": null,
           "host_load1": 13.2, "host_cpus": 128, "host_mem_available_ratio": 0.92},
          {"project": "example/app", "id": 3, "kind": "answer", "waited_session": "architect", "waited_item": null,
           "reason": "Which columns?", "reason_html": "Which columns?", "started_at": "2026-12-17T09:40:00+08:00",
           "work_item": {"id": 15, "kind": "work-item", "title": "Export CSV", "issue": null, "status": ""},
           "host_load1": null, "host_cpus": null, "host_mem_available_ratio": null}
        ]
      }]
    }],
    "units": [{
      "project": "example/app",
      "item": {"id": 21, "kind": "unit", "title": "Complete end-to-end tests", "issue": "example/app#21", "status": "In progress"},
      "session": "engineer-2", "session_role": "owner",
      "status_at": "2026-12-17T08:00:00+08:00", "usual_seconds": 3600, "usual_count": 8,
      "blocked": [], "waits": []
    }]
  },
  "anomalies": [{
    "project": "example/app", "id": 3, "kind": "overdue",
    "item": {"id": 17, "kind": "unit", "title": "Statistics trend chart", "issue": "example/app#17", "status": "In progress"},
    "text": "Description text", "since": "2026-12-17T09:00:00+08:00", "recipients": ["engineer-1"]
  }],
  "anomaly_summary": {
    "active": 1,
    "windows": {
      "1d": {"raised": 1, "cleared": 0, "dismissed": 1, "recurring": 1,
             "by_kind": [{"kind": "overdue", "raised": 1, "cleared": 0, "dismissed": 1, "recurring": 1}],
             "top_dismiss_reasons": [{"reason": "known upstream", "reason_html": "known upstream", "dismissed": 1, "kinds": ["overdue"]}]},
      "7d": {"raised": 2, "cleared": 1, "dismissed": 2, "recurring": 1,
             "by_kind": [{"kind": "overdue", "raised": 2, "cleared": 1, "dismissed": 2, "recurring": 1}],
             "top_dismiss_reasons": [{"reason": "known upstream", "reason_html": "known upstream", "dismissed": 2, "kinds": ["overdue"]}]},
      "30d": {"raised": 5, "cleared": 2, "dismissed": 3, "recurring": 1,
              "by_kind": [{"kind": "overdue", "raised": 5, "cleared": 2, "dismissed": 3, "recurring": 1}],
              "top_dismiss_reasons": [{"reason": "known upstream", "reason_html": "known upstream", "dismissed": 3, "kinds": ["overdue"]}]}
    },
    "improvement_signals": [{"reason": "known upstream", "reason_html": "known upstream", "dismissed": 2, "kinds": ["overdue"], "last_at": "2026-12-17T09:00:00+08:00"}],
    "active_details": [{"id": 3, "recurrence": 1, "related_dismiss_reason": "known upstream", "related_dismiss_reason_html": "known upstream", "related_dismiss_count": 2, "improvement_reason": "known upstream", "improvement_reason_html": "known upstream", "improvement_dismissed": 2}]
  },
  "stats": [{
    "project": "example/app",
    "phases": [{"kind": "unit", "name": "started..submitted", "from": "started", "from_label": "In progress",
                "to": "submitted", "to_label": "Submitted", "median_seconds": 3600, "count": 12,
                "trend": [{"date": "2026-12-16", "median_seconds": 3300, "count": 2}]}],
    "returned": {"count": 3, "trend": [{"date": "2026-12-16", "count": 1}]},
    "ci": {"median_seconds": 600, "count": 20, "trend": [{"date": "2026-12-15", "median_seconds": 600, "count": 3}]},
    "tokens": {"sum": 120000, "input": 60000, "output": 20000, "cache_read": 30000, "cache_creation": 10000,
               "attribution": {"attributed": 60000, "main_sessions": 40000, "unlinked_subagents": 20000},
               "trend": [{"date": "2026-12-16", "sum": 5000, "input": 2500, "output": 800, "cache_read": 1200, "cache_creation": 500}]},
    "reported_content": {"required": 40, "missing": 3, "mismatched": 1, "corrected": 5},
    "outcomes": {"units_landed": 3, "units_completed": 1, "work_items_completed": 6, "tasks_completed": 2,
                 "trend": [{"date": "2026-12-16", "units_landed": 1, "units_completed": 0, "work_items_completed": 2, "tasks_completed": 1}]},
    "windows": {
      "1d": {
        "phases": [],
        "returned": {"count": 1, "trend": [{"date": "2026-12-17", "count": 1}]},
        "ci": {"median_seconds": 90, "count": 1, "trend": [{"date": "2026-12-17", "median_seconds": 90, "count": 1}]},
        "tokens": {"sum": 70, "input": 40, "output": 30, "cache_read": 0, "cache_creation": 0,
                   "attribution": {"attributed": 40, "main_sessions": 20, "unlinked_subagents": 10},
                   "trend": [{"date": "2026-12-17", "sum": 70, "input": 40, "output": 30, "cache_read": 0, "cache_creation": 0}]},
        "reported_content": {"required": 2, "missing": 0, "mismatched": 0, "corrected": 1},
        "outcomes": {"units_landed": 1, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0,
                     "trend": [{"date": "2026-12-17", "units_landed": 1, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0}]}
      },
      "7d": {
        "phases": [],
        "returned": {"count": 2, "trend": [{"date": "2026-12-16", "count": 2}]},
        "ci": {"median_seconds": null, "count": 0, "trend": []},
        "tokens": {"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0,
                   "attribution": {"attributed": 0, "main_sessions": 0, "unlinked_subagents": 0}, "trend": []},
        "reported_content": {"required": 0, "missing": 0, "mismatched": 0, "corrected": 0},
        "outcomes": {"units_landed": 0, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0, "trend": []}
      }
    }
  }],
  "finished": [{
    "project": "example/app",
    "item": {"id": 13, "kind": "unit", "title": "Browser test harness", "issue": "example/app#13", "status": "Landed"},
    "task": {"id": 9, "kind": "task", "title": "Deliver the Dashboard web page", "issue": "example/app#9", "status": "Created"},
    "ended_at": "2026-12-16T15:45:00+08:00"
  }],
  "decisions": [{
    "project": "example/app", "id": 9, "source": "session", "question": "What should the statistics trend chart be drawn with?",
    "question_html": "What should the statistics trend chart be drawn with?",
    "options": ["Inline SVG", "Canvas"], "options_html": ["Inline SVG", "Canvas"], "choice": "Inline SVG", "choice_html": "<p>Inline SVG</p>",
    "reason": "Reason", "reason_html": "<p>Reason</p>", "undo": "How to undo", "undo_html": "How to undo", "by": "architect", "at": "2026-12-17T08:00:00+08:00",
    "corrected_at": "` + correctedAt.Format(time.RFC3339) + `",
    "item": {"id": 17, "kind": "unit", "title": "Statistics trend chart", "issue": "example/app#17", "status": "In progress"},
    "category": "anomaly_dismissal", "dismiss_anomaly_ids": [41, 42]
  }],
  "sessions": [{
    "name": "engineer-1",
    "owner_units": [{"project": "example/app", "item": {"id": 21, "kind": "unit", "title": "Complete end-to-end tests", "issue": "example/app#21", "status": "In progress"}}],
    "assignee_units": [{"project": "example/app", "item": {"id": 12, "kind": "unit", "title": "Embed web files", "issue": "example/app#12", "status": "Approved"}}],
    "waits": [{
      "project": "example/app", "id": 4, "kind": "conflict", "waited_session": null,
      "waited_item": {"id": 12, "kind": "unit", "title": "Embed web files", "issue": "example/app#12", "status": "Approved"},
      "reason": "Conflicting deployment", "reason_html": "Conflicting deployment", "started_at": "2026-12-17T09:45:00+08:00", "work_item": null,
      "host_load1": null, "host_cpus": null, "host_mem_available_ratio": null
    }],
    "last_recorded": "2026-12-17T09:55:00+08:00", "registered_at": "2026-12-16T09:00:00+08:00",
    "offline_since": "2026-12-17T09:30:00+08:00", "last_call_at": "2026-12-17T09:00:00+08:00",
    "last_received": "2026-12-17T09:56:00+08:00", "no_telemetry_received": false,
    "last_queried_at": "2026-12-17T09:57:00+08:00", "wake": "peers",
    "unread": 2, "oldest_unread_at": "2026-12-17T09:50:00+08:00", "oldest_unoffered_at": null
  }],
  "shelved_changes": [{
    "source": "ledger", "sequence": 42, "failures": 3, "last_error": "could not read ledger",
    "first_failed_at": "2026-12-17T08:00:00+08:00", "last_failed_at": "2026-12-17T09:00:00+08:00"
  }]
}`

	got, err := json.Marshal(filled)
	if err != nil {
		t.Fatalf("marshal filled response: %v", err)
	}
	wireAssertJSON(t, got, want)

	roundTrip, err := json.Marshal(wireDecodeResponse(t, []byte(want)))
	if err != nil {
		t.Fatalf("marshal decoded response: %v", err)
	}
	wireAssertJSON(t, roundTrip, want)
}

// TestWireHTMLFieldsRendered checks that the data interface fills each *_html
// sibling from the recorded text with the block or inline renderer.
func TestWireHTMLFieldsRendered(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.sess.sessions = []session.Session{{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-2 * time.Hour)}}
	f.led.items = []ledger.Item{
		{
			ID: 10, Project: app.ID, Kind: ledger.KindTask, Title: "task", Issue: 10,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-4 * time.Hour),
		},
	}
	f.led.pendings = []ledger.Pending{{
		ID: 1, Project: app.ID, Kind: ledger.PendingDecision,
		Question: "Allow <base> tags?", Context: "- one\n- two",
		Options: []string{"Use `a`", "Use **b**"}, Recommendation: "Use `a`\nbecause it is simple",
		RaisedBy: 1, RaisedAt: dataNow.Add(-time.Hour),
	}}
	f.led.decisions = []ledger.Decision{{
		ID: 1, Project: app.ID, Question: "Which <base>?", Options: []string{"A `x`"},
		Choice: "- first\n- second", Reason: "1. a\n2. b", Undo: "revert `x`", By: 1, At: dataNow.Add(-time.Hour),
	}}
	f.led.waits = []ledger.Wait{{
		ID: 1, Project: app.ID, Item: 10, Kind: ledger.WaitLoad,
		Reason: "waits for `make`", StartedAt: dataNow.Add(-time.Hour), StartedBy: 1,
	}}
	f.rec.history = map[external.ProjectID][]reconcile.AnomalyRecord{app.ID: {
		{ID: 1, Kind: reconcile.KindOverdue, RaisedAt: dataNow.Add(-3 * time.Hour), DismissedAt: dataNow.Add(-2 * time.Hour), DismissReason: "known `upstream`"},
		{ID: 2, Kind: reconcile.KindOverdue, RaisedAt: dataNow.Add(-2 * time.Hour), DismissedAt: dataNow.Add(-time.Hour), DismissReason: "known `upstream`"},
		{ID: 3, Kind: reconcile.KindOverdue, RaisedAt: dataNow.Add(-30 * time.Minute)},
	}}
	f.rec.anomalies = []reconcile.Anomaly{{ID: 3, Project: app.ID, Kind: reconcile.KindOverdue, Text: "overdue", Since: dataNow.Add(-30 * time.Minute)}}

	resp := f.readOK(t, app.Name)

	if len(resp.Waiting) != 1 {
		t.Fatalf("waiting = %+v, want one", resp.Waiting)
	}
	waiting := resp.Waiting[0]
	for name, pair := range map[string][2]string{
		"question":       {waiting.QuestionHTML, "Allow &lt;base&gt; tags?"},
		"context":        {waiting.ContextHTML, "<ul>\n<li>one</li>\n<li>two</li>\n</ul>"},
		"recommendation": {waiting.RecommendationHTML, "<p>Use <code>a</code><br>\nbecause it is simple</p>"},
	} {
		if pair[0] != pair[1] {
			t.Errorf("waiting %s_html = %q, want %q", name, pair[0], pair[1])
		}
	}
	dataAssertStrings(t, "waiting options_html", waiting.OptionsHTML, []string{"Use <code>a</code>", "Use <strong>b</strong>"})

	if len(resp.Decisions) != 1 {
		t.Fatalf("decisions = %+v, want one", resp.Decisions)
	}
	decision := resp.Decisions[0]
	for name, pair := range map[string][2]string{
		"question": {decision.QuestionHTML, "Which &lt;base&gt;?"},
		"choice":   {decision.ChoiceHTML, "<ul>\n<li>first</li>\n<li>second</li>\n</ul>"},
		"reason":   {decision.ReasonHTML, "<ol>\n<li>a</li>\n<li>b</li>\n</ol>"},
		"undo":     {decision.UndoHTML, "revert <code>x</code>"},
	} {
		if pair[0] != pair[1] {
			t.Errorf("decision %s_html = %q, want %q", name, pair[0], pair[1])
		}
	}
	dataAssertStrings(t, "decision options_html", decision.OptionsHTML, []string{"A <code>x</code>"})

	var waits []waitEntry
	for _, task := range resp.Active.Tasks {
		waits = append(waits, task.Waits...)
	}
	if len(waits) != 1 || waits[0].ReasonHTML != "waits for <code>make</code>" {
		t.Errorf("task waits = %+v, want one with reason_html rendered", waits)
	}

	summary := resp.AnomalySummary
	if got := summary.Windows.Days7.TopDismissReasons; len(got) != 1 || got[0].ReasonHTML != "known <code>upstream</code>" {
		t.Errorf("top dismiss reasons = %+v, want reason_html rendered", got)
	}
	if got := summary.ImprovementSignals; len(got) != 1 || got[0].ReasonHTML != "known <code>upstream</code>" {
		t.Errorf("improvement signals = %+v, want reason_html rendered", got)
	}
	if got := summary.ActiveDetails; len(got) != 1 ||
		got[0].RelatedDismissReasonHTML != "known <code>upstream</code>" ||
		got[0].ImprovementReasonHTML != "known <code>upstream</code>" {
		t.Errorf("active details = %+v, want *_html rendered", got)
	}
}

// TestWireZeroValues checks that zero values encode lists as empty arrays and
// nullable fields as null.
func TestWireZeroValues(t *testing.T) {
	t.Parallel()

	zeroTime := "0001-01-01T00:00:00Z"
	zeroItem := `{"id": 0, "kind": "", "title": "", "issue": null, "status": ""}`
	cases := []struct {
		name  string
		value any
		want  string
	}{
		{
			name:  "response",
			value: response{},
			want: `{
  "now": "` + zeroTime + `",
  "projects": [],
  "waiting": [],
  "active": {"tasks": [], "units": []},
  "anomalies": [],
  "anomaly_summary": {
    "active": 0,
    "windows": {
      "1d": {"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0, "by_kind": [], "top_dismiss_reasons": []},
      "7d": {"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0, "by_kind": [], "top_dismiss_reasons": []},
      "30d": {"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0, "by_kind": [], "top_dismiss_reasons": []}
    },
    "improvement_signals": [],
    "active_details": []
  },
  "stats": [],
  "finished": [],
  "decisions": [],
  "sessions": [],
  "shelved_changes": []
}`,
		},
		{
			name:  "waitingEntry",
			value: waitingEntry{},
			want: `{
  "project": "", "id": 0, "kind": "", "question": "", "question_html": "", "context": "", "context_html": "",
  "options": [], "options_html": [], "recommendation": "", "recommendation_html": "", "raised_by": "", "raised_at": "` + zeroTime + `", "item": null
}`,
		},
		{
			name:  "itemView",
			value: itemView{},
			want:  zeroItem,
		},
		{
			name:  "activeView",
			value: activeView{},
			want:  `{"tasks": [], "units": []}`,
		},
		{
			name:  "taskEntry",
			value: taskEntry{},
			want:  `{"project": "", "item": ` + zeroItem + `, "owner": null, "summary": "", "waits": [], "units": [], "total_units": 0, "landed_units": 0, "all_units": []}`,
		},
		{
			name:  "unitEntry",
			value: unitEntry{},
			want: `{
  "project": "", "item": ` + zeroItem + `,
  "session": null, "session_role": "", "status_at": "` + zeroTime + `",
  "usual_seconds": null, "usual_count": 0, "blocked": [], "waits": []
}`,
		},
		{
			name:  "blockedEntry",
			value: blockedEntry{},
			want:  `{"kind": "", "text": "", "item": null, "until": null}`,
		},
		{
			name:  "waitEntry",
			value: waitEntry{},
			want: `{
  "project": "", "id": 0, "kind": "", "waited_session": null, "waited_item": null,
  "reason": "", "reason_html": "", "started_at": "` + zeroTime + `", "work_item": null,
  "host_load1": null, "host_cpus": null, "host_mem_available_ratio": null
}`,
		},
		{
			name:  "anomalyEntry",
			value: anomalyEntry{},
			want: `{
  "project": "", "id": 0, "kind": "", "item": null, "text": "",
  "since": "` + zeroTime + `", "recipients": []
}`,
		},
		{
			name:  "anomalySummary",
			value: anomalySummary{},
			want: `{
  "active": 0,
  "windows": {
    "1d": {"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0, "by_kind": [], "top_dismiss_reasons": []},
    "7d": {"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0, "by_kind": [], "top_dismiss_reasons": []},
    "30d": {"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0, "by_kind": [], "top_dismiss_reasons": []}
  },
  "improvement_signals": [],
  "active_details": []
}`,
		},
		{
			name:  "anomalyWindows",
			value: anomalyWindows{},
			want: `{
  "1d": {"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0, "by_kind": [], "top_dismiss_reasons": []},
  "7d": {"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0, "by_kind": [], "top_dismiss_reasons": []},
  "30d": {"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0, "by_kind": [], "top_dismiss_reasons": []}
}`,
		},
		{
			name:  "anomalyWindow",
			value: anomalyWindow{},
			want:  `{"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0, "by_kind": [], "top_dismiss_reasons": []}`,
		},
		{
			name:  "anomalyKindSummary",
			value: anomalyKindSummary{},
			want:  `{"kind": "", "raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0}`,
		},
		{
			name:  "anomalyReasonSummary",
			value: anomalyReasonSummary{},
			want:  `{"reason": "", "reason_html": "", "dismissed": 0, "kinds": []}`,
		},
		{
			name:  "anomalyImprovementSignal",
			value: anomalyImprovementSignal{},
			want:  `{"reason": "", "reason_html": "", "dismissed": 0, "kinds": [], "last_at": "` + zeroTime + `"}`,
		},
		{
			name:  "anomalyActiveDetail",
			value: anomalyActiveDetail{},
			want:  `{"id": 0, "recurrence": 0, "related_dismiss_reason": "", "related_dismiss_reason_html": "", "related_dismiss_count": 0, "improvement_reason": "", "improvement_reason_html": "", "improvement_dismissed": 0}`,
		},
		{
			name:  "projectStats",
			value: projectStats{},
			want: `{
  "project": "", "phases": [],
  "returned": {"count": 0, "trend": []},
  "ci": {"median_seconds": null, "count": 0, "trend": []},
  "tokens": {"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0,
             "attribution": {"attributed": 0, "main_sessions": 0, "unlinked_subagents": 0}, "trend": []},
  "reported_content": {"required": 0, "missing": 0, "mismatched": 0, "corrected": 0},
  "outcomes": {"units_landed": 0, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0, "trend": []},
  "windows": {"1d": {
    "phases": [], "returned": {"count": 0, "trend": []},
    "ci": {"median_seconds": null, "count": 0, "trend": []},
    "tokens": {"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0,
               "attribution": {"attributed": 0, "main_sessions": 0, "unlinked_subagents": 0}, "trend": []},
    "reported_content": {"required": 0, "missing": 0, "mismatched": 0, "corrected": 0},
    "outcomes": {"units_landed": 0, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0, "trend": []}
  }, "7d": {
    "phases": [], "returned": {"count": 0, "trend": []},
    "ci": {"median_seconds": null, "count": 0, "trend": []},
    "tokens": {"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0,
               "attribution": {"attributed": 0, "main_sessions": 0, "unlinked_subagents": 0}, "trend": []},
    "reported_content": {"required": 0, "missing": 0, "mismatched": 0, "corrected": 0},
    "outcomes": {"units_landed": 0, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0, "trend": []}
  }}
}`,
		},
		{
			name:  "reportedContentStats",
			value: reportedContentStats{},
			want:  `{"required": 0, "missing": 0, "mismatched": 0, "corrected": 0}`,
		},
		{
			name:  "phaseStats",
			value: phaseStats{},
			want: `{
  "kind": "", "name": "", "from": "", "from_label": "", "to": "", "to_label": "",
  "median_seconds": 0, "count": 0, "trend": []
}`,
		},
		{
			name:  "phaseTrendPoint",
			value: phaseTrendPoint{},
			want:  `{"date": "", "median_seconds": 0, "count": 0}`,
		},
		{
			name:  "returnedStats",
			value: returnedStats{},
			want:  `{"count": 0, "trend": []}`,
		},
		{
			name:  "returnedTrendPoint",
			value: returnedTrendPoint{},
			want:  `{"date": "", "count": 0}`,
		},
		{
			name:  "ciStats",
			value: ciStats{},
			want:  `{"median_seconds": null, "count": 0, "trend": []}`,
		},
		{
			name:  "ciTrendPoint",
			value: ciTrendPoint{},
			want:  `{"date": "", "median_seconds": 0, "count": 0}`,
		},
		{
			name:  "tokenStats",
			value: tokenStats{},
			want:  `{"sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0, "attribution": {"attributed": 0, "main_sessions": 0, "unlinked_subagents": 0}, "trend": []}`,
		},
		{
			name:  "tokenTrendPoint",
			value: tokenTrendPoint{},
			want:  `{"date": "", "sum": 0, "input": 0, "output": 0, "cache_read": 0, "cache_creation": 0}`,
		},
		{
			name:  "outcomeStats",
			value: outcomeStats{},
			want:  `{"units_landed": 0, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0, "trend": []}`,
		},
		{
			name:  "outcomeTrendPoint",
			value: outcomeTrendPoint{},
			want:  `{"date": "", "units_landed": 0, "units_completed": 0, "work_items_completed": 0, "tasks_completed": 0}`,
		},
		{
			name:  "finishedEntry",
			value: finishedEntry{},
			want:  `{"project": "", "item": ` + zeroItem + `, "ended_at": "` + zeroTime + `", "task": null}`,
		},
		{
			name:  "decisionEntry",
			value: decisionEntry{},
			want: `{
  "project": "", "id": 0, "source": "", "question": "", "question_html": "", "options": [], "options_html": [],
  "choice": "", "choice_html": "", "reason": "", "reason_html": "", "undo": "", "undo_html": "", "by": "", "at": "` + zeroTime + `", "corrected_at": null, "item": null,
  "category": "", "dismiss_anomaly_ids": []
}`,
		},
		{
			name:  "sessionEntry",
			value: sessionEntry{},
			want: `{
  "name": "", "owner_units": [], "assignee_units": [], "waits": [],
  "last_recorded": null, "registered_at": "` + zeroTime + `",
  "offline_since": null, "last_call_at": null,
  "last_received": null, "no_telemetry_received": false,
  "last_queried_at": null, "wake": "",
  "unread": 0, "oldest_unread_at": null, "oldest_unoffered_at": null
}`,
		},
		{
			name:  "shelvedChange",
			value: shelvedChange{},
			want: `{
  "source": "", "sequence": 0, "failures": 0, "last_error": "",
  "first_failed_at": "` + zeroTime + `", "last_failed_at": "` + zeroTime + `"
}`,
		},
		{
			name:  "projectItemView",
			value: projectItemView{},
			want:  `{"project": "", "item": ` + zeroItem + `}`,
		},
		{
			name:  "nilSlice",
			value: wireSlice[string](nil),
			want:  `[]`,
		},
		{
			name:  "emptySlice",
			value: wireSlice[string]{},
			want:  `[]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatalf("marshal %s: %v", tc.name, err)
			}
			wireAssertJSON(t, got, tc.want)
		})
	}
}

func TestWireDistinctPhaseTransitions(t *testing.T) {
	t.Parallel()

	filled := projectStats{
		Project: "example/app",
		Phases: wireSlice[phaseStats]{
			{
				Kind: ledger.KindUnit, Name: "started..submitted",
				From: ledger.EventStarted, FromLabel: ledger.EventStarted.Label(),
				To: ledger.EventSubmitted, ToLabel: ledger.EventSubmitted.Label(),
				MedianSeconds: 600, Count: 2,
			},
			{
				Kind: ledger.KindUnit, Name: "started..returned",
				From: ledger.EventStarted, FromLabel: ledger.EventStarted.Label(),
				To: ledger.EventReturned, ToLabel: ledger.EventReturned.Label(),
				MedianSeconds: 300, Count: 1,
			},
		},
	}
	encoded, err := json.Marshal(filled)
	if err != nil {
		t.Fatalf("marshal project stats: %v", err)
	}
	var raw struct {
		Phases []map[string]any `json:"phases"`
	}
	if err := json.Unmarshal(encoded, &raw); err != nil {
		t.Fatalf("decode project stats: %v", err)
	}
	if len(raw.Phases) != 2 {
		t.Fatalf("phases = %v, want 2", raw.Phases)
	}
	want := []map[string]any{
		{"name": "started..submitted", "from": "started", "from_label": "In progress", "to": "submitted", "to_label": "Submitted"},
		{"name": "started..returned", "from": "started", "from_label": "In progress", "to": "returned", "to_label": "Returned"},
	}
	for i, expected := range want {
		phase := raw.Phases[i]
		for key, value := range expected {
			if phase[key] != value {
				t.Errorf("phase %d %s = %v, want %v", i, key, phase[key], value)
			}
		}
	}
}

// TestWireOutcomeFieldOrder checks the outcomes object and trend point field
// order and that windows follows outcomes as the last project statistics field.
func TestWireOutcomeFieldOrder(t *testing.T) {
	t.Parallel()

	encoded, err := json.Marshal(projectStats{
		Outcomes: outcomeStats{
			UnitsLanded:        3,
			UnitsCompleted:     1,
			WorkItemsCompleted: 6,
			TasksCompleted:     2,
			Trend: wireSlice[outcomeTrendPoint]{
				{Date: "2026-12-16", UnitsLanded: 1, UnitsCompleted: 2, WorkItemsCompleted: 3, TasksCompleted: 4},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal project stats: %v", err)
	}
	wantTail := `"reported_content":{"required":0,"missing":0,"mismatched":0,"corrected":0},` +
		`"outcomes":{"units_landed":3,"units_completed":1,"work_items_completed":6,"tasks_completed":2,` +
		`"trend":[{"date":"2026-12-16","units_landed":1,"units_completed":2,"work_items_completed":3,"tasks_completed":4}]},` +
		`"windows":{"1d":`
	if got := string(encoded); !strings.Contains(got, wantTail) {
		t.Errorf("project stats JSON = %s, want it to contain %s", got, wantTail)
	}
	if got := string(encoded); !strings.Contains(got,
		`"cache_creation":0,"attribution":{"attributed":0,"main_sessions":0,"unlinked_subagents":0},"trend":[]`) {
		t.Errorf("project stats JSON = %s, want attribution between cache_creation and trend", got)
	}
	if got := string(encoded); strings.Index(got, `"windows"`) < strings.Index(got, `"outcomes"`) ||
		!strings.HasSuffix(got, `"trend":[]}}}}`) {
		t.Errorf("project stats JSON = %s, want windows last with 1d before 7d", got)
	}
}

// TestWireWakeSubscription checks that a session wake subscription value
// round-trips through the JSON wire response and strict decode.
func TestWireWakeSubscription(t *testing.T) {
	t.Parallel()

	filled := response{
		Sessions: wireSlice[sessionEntry]{{
			Name: "engineer-1",
			Wake: "subscription",
		}},
	}
	got, err := json.Marshal(filled)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	if !bytes.Contains(got, []byte(`"wake":"subscription"`)) {
		t.Fatalf("response JSON = %s, want wake subscription", got)
	}
	decoded := wireDecodeResponse(t, got)
	if len(decoded.Sessions) != 1 || decoded.Sessions[0].Wake != "subscription" {
		t.Fatalf("decoded sessions = %+v, want one with wake subscription", decoded.Sessions)
	}
	roundTrip, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("marshal decoded response: %v", err)
	}
	wireAssertJSON(t, roundTrip, string(got))
}

// TestWireLocalTimes checks that time.Time fields encode as RFC 3339 strings
// with the local offset and preserve the instant.
func TestWireLocalTimes(t *testing.T) {
	t.Parallel()

	instant := time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC)
	local := clock.Local(instant)
	filled := response{
		Now: local,
		Waiting: wireSlice[waitingEntry]{{
			RaisedAt: local,
		}},
		Active: activeView{
			Tasks: wireSlice[taskEntry]{{
				Waits: wireSlice[waitEntry]{{StartedAt: local}},
				Units: wireSlice[unitEntry]{{StatusAt: local}},
			}},
			Units: wireSlice[unitEntry]{{StatusAt: local}},
		},
		Anomalies: wireSlice[anomalyEntry]{{Since: local}},
		AnomalySummary: anomalySummary{
			ImprovementSignals: wireSlice[anomalyImprovementSignal]{{LastAt: local}},
		},
		Finished:       wireSlice[finishedEntry]{{EndedAt: local}},
		Decisions:      wireSlice[decisionEntry]{{At: local, CorrectedAt: &local}},
		Sessions:       wireSlice[sessionEntry]{{LastRecorded: &local, RegisteredAt: local, LastReceived: &local, LastQueriedAt: &local, OldestUnreadAt: &local, OldestUnofferedAt: &local}},
		ShelvedChanges: wireSlice[shelvedChange]{{FirstFailedAt: local, LastFailedAt: local}},
	}

	got, err := json.Marshal(filled)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	want := local.Format(time.RFC3339)
	var times []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		case string:
			if _, err := time.Parse(time.RFC3339, x); err == nil {
				times = append(times, x)
			}
		}
	}
	walk(wireDecodeJSON(t, got))

	const wantCount = 18
	if len(times) != wantCount {
		t.Fatalf("found %d RFC 3339 strings, want %d: %v", len(times), wantCount, times)
	}
	for _, s := range times {
		if s != want {
			t.Errorf("time = %q, want %q", s, want)
		}
		parsed, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatalf("parse %q: %v", s, err)
		}
		if !parsed.Equal(instant) {
			t.Errorf("parsed time = %v, want instant %v", parsed, instant)
		}
	}
}
