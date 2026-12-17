package dashboard

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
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
	lastRecorded := time.Date(2026, 12, 17, 9, 55, 0, 0, loc)
	registeredAt := time.Date(2026, 12, 16, 9, 0, 0, 0, loc)

	filled := response{
		Now:      now,
		Projects: wireSlice[string]{"example/app"},
		Waiting: wireSlice[waitingEntry]{{
			Project:        "example/app",
			ID:             ledger.PendingID(1),
			Kind:           ledger.PendingDecision,
			Question:       "是否部署到测试环境",
			Context:        "上下文",
			Options:        wireSlice[string]{"部署到测试环境", "只在本地核对"},
			Recommendation: "部署到测试环境",
			RaisedBy:       "architect",
			RaisedAt:       raisedAt,
			Item: &itemView{
				ID:     ledger.ItemID(19),
				Kind:   ledger.KindUnit,
				Title:  "部署测试环境核对",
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
					Title:  "交付 Dashboard 网页",
					Issue:  wirePtr("example/app#9"),
					Status: ledger.EventCreated.Label(),
				},
				Owner:   wirePtr("architect"),
				Summary: "6 个单元，2 个已落地",
				Units: wireSlice[unitEntry]{{
					Project: "example/app",
					Item: itemView{
						ID:     ledger.ItemID(12),
						Kind:   ledger.KindUnit,
						Title:  "实现网页文件嵌入",
						Issue:  wirePtr("example/app#12"),
						Status: ledger.EventApproved.Label(),
					},
					Session:      wirePtr("engineer-1"),
					SessionRole:  sessionRoleAssignee,
					StatusAt:     statusAt,
					UsualSeconds: wirePtr(int64(2700)),
					UsualCount:   7,
					Blocked: wireSlice[blockedEntry]{
						{Kind: blockedKindDependency, Text: "等单元 17 落地"},
						{Kind: blockedKindPending, Text: "等人决定：是否部署到测试环境"},
					},
				}},
			}},
			Units: wireSlice[unitEntry]{{
				Project: "example/app",
				Item: itemView{
					ID:     ledger.ItemID(21),
					Kind:   ledger.KindUnit,
					Title:  "补齐端到端测试",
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
				Title:  "统计的走势图",
				Issue:  wirePtr("example/app#17"),
				Status: ledger.EventStarted.Label(),
			},
			Text:       "说明文字",
			Since:      since,
			Recipients: wireSlice[string]{"engineer-1"},
		}},
		Stats: wireSlice[projectStats]{{
			Project: "example/app",
			Phases: wireSlice[phaseStats]{{
				Kind:          ledger.KindUnit,
				From:          ledger.EventStarted,
				FromLabel:     ledger.EventStarted.Label(),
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
				Sum: 120000,
				Trend: wireSlice[tokenTrendPoint]{
					{Date: "2026-12-16", Sum: 5000},
				},
			},
		}},
		Finished: wireSlice[finishedEntry]{{
			Project: "example/app",
			Item: itemView{
				ID:     ledger.ItemID(13),
				Kind:   ledger.KindUnit,
				Title:  "浏览器测试装置",
				Issue:  wirePtr("example/app#13"),
				Status: ledger.EventLanded.Label(),
			},
			EndedAt: endedAt,
		}},
		Decisions: wireSlice[decisionEntry]{{
			Project:  "example/app",
			ID:       ledger.DecisionID(9),
			Question: "统计的走势图用什么画？",
			Options:  wireSlice[string]{"用 SVG 内联生成", "用 Canvas 绘制"},
			Choice:   "用 SVG 内联生成",
			Reason:   "理由",
			Undo:     "撤销办法",
			By:       "architect",
			At:       decidedAt,
			Item: &itemView{
				ID:     ledger.ItemID(17),
				Kind:   ledger.KindUnit,
				Title:  "统计的走势图",
				Issue:  wirePtr("example/app#17"),
				Status: ledger.EventStarted.Label(),
			},
		}},
		Sessions: wireSlice[sessionEntry]{{
			Name: "engineer-1",
			OwnerUnits: wireSlice[projectItemView]{{
				Project: "example/app",
				Item: itemView{
					ID:     ledger.ItemID(21),
					Kind:   ledger.KindUnit,
					Title:  "补齐端到端测试",
					Issue:  wirePtr("example/app#21"),
					Status: ledger.EventStarted.Label(),
				},
			}},
			AssigneeUnits: wireSlice[projectItemView]{{
				Project: "example/app",
				Item: itemView{
					ID:     ledger.ItemID(12),
					Kind:   ledger.KindUnit,
					Title:  "实现网页文件嵌入",
					Issue:  wirePtr("example/app#12"),
					Status: ledger.EventApproved.Label(),
				},
			}},
			LastRecorded: wirePtr(lastRecorded),
			RegisteredAt: registeredAt,
		}},
	}

	want := `{
  "now": "2026-12-17T10:00:00+08:00",
  "projects": ["example/app"],
  "waiting": [{
    "project": "example/app", "id": 1, "kind": "decision", "question": "是否部署到测试环境", "context": "上下文",
    "options": ["部署到测试环境", "只在本地核对"], "recommendation": "部署到测试环境", "raised_by": "architect",
    "raised_at": "2026-12-17T07:00:00+08:00",
    "item": {"id": 19, "kind": "unit", "title": "部署测试环境核对", "issue": "example/app#19", "status": "已派发"}
  }],
  "active": {
    "tasks": [{
      "project": "example/app",
      "item": {"id": 9, "kind": "task", "title": "交付 Dashboard 网页", "issue": "example/app#9", "status": "已建立"},
      "owner": "architect", "summary": "6 个单元，2 个已落地",
      "units": [{
        "project": "example/app",
        "item": {"id": 12, "kind": "unit", "title": "实现网页文件嵌入", "issue": "example/app#12", "status": "已批准"},
        "session": "engineer-1", "session_role": "assignee",
        "status_at": "2026-12-17T09:20:00+08:00", "usual_seconds": 2700, "usual_count": 7,
        "blocked": [{"kind": "dependency", "text": "等单元 17 落地"}, {"kind": "pending", "text": "等人决定：是否部署到测试环境"}]
      }]
    }],
    "units": [{
      "project": "example/app",
      "item": {"id": 21, "kind": "unit", "title": "补齐端到端测试", "issue": "example/app#21", "status": "进行中"},
      "session": "engineer-2", "session_role": "owner",
      "status_at": "2026-12-17T08:00:00+08:00", "usual_seconds": 3600, "usual_count": 8,
      "blocked": []
    }]
  },
  "anomalies": [{
    "project": "example/app", "id": 3, "kind": "overdue",
    "item": {"id": 17, "kind": "unit", "title": "统计的走势图", "issue": "example/app#17", "status": "进行中"},
    "text": "说明文字", "since": "2026-12-17T09:00:00+08:00", "recipients": ["engineer-1"]
  }],
  "stats": [{
    "project": "example/app",
    "phases": [{"kind": "unit", "from": "started", "from_label": "进行中", "median_seconds": 3600, "count": 12,
                "trend": [{"date": "2026-12-16", "median_seconds": 3300, "count": 2}]}],
    "returned": {"count": 3, "trend": [{"date": "2026-12-16", "count": 1}]},
    "ci": {"median_seconds": 600, "count": 20, "trend": [{"date": "2026-12-15", "median_seconds": 600, "count": 3}]},
    "tokens": {"sum": 120000, "trend": [{"date": "2026-12-16", "sum": 5000}]}
  }],
  "finished": [{
    "project": "example/app",
    "item": {"id": 13, "kind": "unit", "title": "浏览器测试装置", "issue": "example/app#13", "status": "已落地"},
    "ended_at": "2026-12-16T15:45:00+08:00"
  }],
  "decisions": [{
    "project": "example/app", "id": 9, "question": "统计的走势图用什么画？",
    "options": ["用 SVG 内联生成", "用 Canvas 绘制"], "choice": "用 SVG 内联生成",
    "reason": "理由", "undo": "撤销办法", "by": "architect", "at": "2026-12-17T08:00:00+08:00",
    "item": {"id": 17, "kind": "unit", "title": "统计的走势图", "issue": "example/app#17", "status": "进行中"}
  }],
  "sessions": [{
    "name": "engineer-1",
    "owner_units": [{"project": "example/app", "item": {"id": 21, "kind": "unit", "title": "补齐端到端测试", "issue": "example/app#21", "status": "进行中"}}],
    "assignee_units": [{"project": "example/app", "item": {"id": 12, "kind": "unit", "title": "实现网页文件嵌入", "issue": "example/app#12", "status": "已批准"}}],
    "last_recorded": "2026-12-17T09:55:00+08:00", "registered_at": "2026-12-16T09:00:00+08:00"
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
  "stats": [],
  "finished": [],
  "decisions": [],
  "sessions": []
}`,
		},
		{
			name:  "waitingEntry",
			value: waitingEntry{},
			want: `{
  "project": "", "id": 0, "kind": "", "question": "", "context": "",
  "options": [], "recommendation": "", "raised_by": "", "raised_at": "` + zeroTime + `", "item": null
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
			want:  `{"project": "", "item": ` + zeroItem + `, "owner": null, "summary": "", "units": []}`,
		},
		{
			name:  "unitEntry",
			value: unitEntry{},
			want: `{
  "project": "", "item": ` + zeroItem + `,
  "session": null, "session_role": "", "status_at": "` + zeroTime + `",
  "usual_seconds": null, "usual_count": 0, "blocked": []
}`,
		},
		{
			name:  "blockedEntry",
			value: blockedEntry{},
			want:  `{"kind": "", "text": ""}`,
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
			name:  "projectStats",
			value: projectStats{},
			want: `{
  "project": "", "phases": [],
  "returned": {"count": 0, "trend": []},
  "ci": {"median_seconds": null, "count": 0, "trend": []},
  "tokens": {"sum": 0, "trend": []}
}`,
		},
		{
			name:  "phaseStats",
			value: phaseStats{},
			want: `{
  "kind": "", "from": "", "from_label": "", "median_seconds": 0, "count": 0, "trend": []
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
			want:  `{"sum": 0, "trend": []}`,
		},
		{
			name:  "tokenTrendPoint",
			value: tokenTrendPoint{},
			want:  `{"date": "", "sum": 0}`,
		},
		{
			name:  "finishedEntry",
			value: finishedEntry{},
			want:  `{"project": "", "item": ` + zeroItem + `, "ended_at": "` + zeroTime + `"}`,
		},
		{
			name:  "decisionEntry",
			value: decisionEntry{},
			want: `{
  "project": "", "id": 0, "question": "", "options": [], "choice": "",
  "reason": "", "undo": "", "by": "", "at": "` + zeroTime + `", "item": null
}`,
		},
		{
			name:  "sessionEntry",
			value: sessionEntry{},
			want: `{
  "name": "", "owner_units": [], "assignee_units": [],
  "last_recorded": null, "registered_at": "` + zeroTime + `"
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
				Units: wireSlice[unitEntry]{{StatusAt: local}},
			}},
			Units: wireSlice[unitEntry]{{StatusAt: local}},
		},
		Anomalies: wireSlice[anomalyEntry]{{Since: local}},
		Finished:  wireSlice[finishedEntry]{{EndedAt: local}},
		Decisions: wireSlice[decisionEntry]{{At: local}},
		Sessions:  wireSlice[sessionEntry]{{LastRecorded: &local, RegisteredAt: local}},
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

	const wantCount = 9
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
