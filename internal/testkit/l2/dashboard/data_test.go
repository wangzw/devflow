package dashboard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	dataApp = "example/app"
	dataWeb = "example/web"
)

type dataItemView struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type dataWaitingEntry struct {
	Project            string        `json:"project"`
	ID                 int64         `json:"id"`
	Kind               string        `json:"kind"`
	Question           string        `json:"question"`
	QuestionHTML       string        `json:"question_html"`
	Context            string        `json:"context"`
	ContextHTML        string        `json:"context_html"`
	Options            []string      `json:"options"`
	OptionsHTML        []string      `json:"options_html"`
	Recommendation     string        `json:"recommendation"`
	RecommendationHTML string        `json:"recommendation_html"`
	RaisedBy           string        `json:"raised_by"`
	RaisedAt           time.Time     `json:"raised_at"`
	Item               *dataItemView `json:"item"`
}

type dataBlockedEntry struct {
	Kind  string        `json:"kind"`
	Text  string        `json:"text"`
	Item  *dataItemView `json:"item"`
	Until *string       `json:"until"`
}

type dataWaitEntry struct {
	Project       string        `json:"project"`
	ID            int64         `json:"id"`
	Kind          string        `json:"kind"`
	WaitedSession *string       `json:"waited_session"`
	WaitedItem    *dataItemView `json:"waited_item"`
	Reason        string        `json:"reason"`
	ReasonHTML    string        `json:"reason_html"`
	StartedAt     time.Time     `json:"started_at"`
	WorkItem      *dataItemView `json:"work_item"`
	HostLoad1     *float64      `json:"host_load1"`
	HostCPUs      *int          `json:"host_cpus"`
	HostMemRatio  *float64      `json:"host_mem_available_ratio"`
}

type dataUnitEntry struct {
	Project      string             `json:"project"`
	Item         dataItemView       `json:"item"`
	Session      *string            `json:"session"`
	SessionRole  string             `json:"session_role"`
	StatusAt     time.Time          `json:"status_at"`
	UsualSeconds *int64             `json:"usual_seconds"`
	UsualCount   int                `json:"usual_count"`
	Blocked      []dataBlockedEntry `json:"blocked"`
	Waits        []dataWaitEntry    `json:"waits"`
}

type dataTaskEntry struct {
	Project     string          `json:"project"`
	Item        dataItemView    `json:"item"`
	Owner       *string         `json:"owner"`
	Summary     string          `json:"summary"`
	Waits       []dataWaitEntry `json:"waits"`
	Units       []dataUnitEntry `json:"units"`
	TotalUnits  int             `json:"total_units"`
	LandedUnits int             `json:"landed_units"`
	AllUnits    []dataUnitEntry `json:"all_units"`
}

type dataActiveView struct {
	Tasks []dataTaskEntry `json:"tasks"`
	Units []dataUnitEntry `json:"units"`
}

type dataAnomalyEntry struct {
	Project    string        `json:"project"`
	ID         int64         `json:"id"`
	Kind       string        `json:"kind"`
	Item       *dataItemView `json:"item"`
	Text       string        `json:"text"`
	Since      time.Time     `json:"since"`
	Recipients []string      `json:"recipients"`
}

type dataAnomalyKindSummary struct {
	Kind      string `json:"kind"`
	Raised    int    `json:"raised"`
	Cleared   int    `json:"cleared"`
	Dismissed int    `json:"dismissed"`
	Recurring int    `json:"recurring"`
}

type dataAnomalyReasonSummary struct {
	Reason     string   `json:"reason"`
	ReasonHTML string   `json:"reason_html"`
	Dismissed  int      `json:"dismissed"`
	Kinds      []string `json:"kinds"`
}

type dataAnomalyWindow struct {
	Raised            int                        `json:"raised"`
	Cleared           int                        `json:"cleared"`
	Dismissed         int                        `json:"dismissed"`
	Recurring         int                        `json:"recurring"`
	ByKind            []dataAnomalyKindSummary   `json:"by_kind"`
	TopDismissReasons []dataAnomalyReasonSummary `json:"top_dismiss_reasons"`
}

type dataAnomalyWindows struct {
	Days1  dataAnomalyWindow `json:"1d"`
	Days7  dataAnomalyWindow `json:"7d"`
	Days30 dataAnomalyWindow `json:"30d"`
}

type dataAnomalyImprovementSignal struct {
	Reason     string    `json:"reason"`
	ReasonHTML string    `json:"reason_html"`
	Dismissed  int       `json:"dismissed"`
	Kinds      []string  `json:"kinds"`
	LastAt     time.Time `json:"last_at"`
}

type dataAnomalyActiveDetail struct {
	ID                       int64  `json:"id"`
	Recurrence               int    `json:"recurrence"`
	RelatedDismissReason     string `json:"related_dismiss_reason"`
	RelatedDismissReasonHTML string `json:"related_dismiss_reason_html"`
	RelatedDismissCount      int    `json:"related_dismiss_count"`
	ImprovementReason        string `json:"improvement_reason"`
	ImprovementReasonHTML    string `json:"improvement_reason_html"`
	ImprovementDismissed     int    `json:"improvement_dismissed"`
}

type dataAnomalySummary struct {
	Active             int                            `json:"active"`
	Windows            dataAnomalyWindows             `json:"windows"`
	ImprovementSignals []dataAnomalyImprovementSignal `json:"improvement_signals"`
	ActiveDetails      []dataAnomalyActiveDetail      `json:"active_details"`
}

type dataPhaseTrendPoint struct {
	Date          string `json:"date"`
	MedianSeconds int64  `json:"median_seconds"`
	Count         int    `json:"count"`
}

type dataPhaseStats struct {
	Kind          string                `json:"kind"`
	Name          string                `json:"name"`
	From          string                `json:"from"`
	FromLabel     string                `json:"from_label"`
	To            string                `json:"to"`
	ToLabel       string                `json:"to_label"`
	MedianSeconds int64                 `json:"median_seconds"`
	Count         int                   `json:"count"`
	Trend         []dataPhaseTrendPoint `json:"trend"`
}

type dataReturnedTrendPoint struct {
	Date  string `json:"date"`
	Count int    `json:"count"`
}

type dataReturnedStats struct {
	Count int                      `json:"count"`
	Trend []dataReturnedTrendPoint `json:"trend"`
}

type dataCITrendPoint struct {
	Date          string `json:"date"`
	MedianSeconds int64  `json:"median_seconds"`
	Count         int    `json:"count"`
}

type dataCIStats struct {
	MedianSeconds *int64             `json:"median_seconds"`
	Count         int                `json:"count"`
	Trend         []dataCITrendPoint `json:"trend"`
}

type dataTokenTrendPoint struct {
	Date          string `json:"date"`
	Sum           int64  `json:"sum"`
	Input         int64  `json:"input"`
	Output        int64  `json:"output"`
	CacheRead     int64  `json:"cache_read"`
	CacheCreation int64  `json:"cache_creation"`
}

type dataTokenAttribution struct {
	Attributed        int64 `json:"attributed"`
	MainSessions      int64 `json:"main_sessions"`
	UnlinkedSubagents int64 `json:"unlinked_subagents"`
}

type dataTokenStats struct {
	Sum           int64                 `json:"sum"`
	Input         int64                 `json:"input"`
	Output        int64                 `json:"output"`
	CacheRead     int64                 `json:"cache_read"`
	CacheCreation int64                 `json:"cache_creation"`
	Attribution   dataTokenAttribution  `json:"attribution"`
	Trend         []dataTokenTrendPoint `json:"trend"`
}

type dataReportedContentStats struct {
	Required   int `json:"required"`
	Missing    int `json:"missing"`
	Mismatched int `json:"mismatched"`
	Corrected  int `json:"corrected"`
}

type dataOutcomeTrendPoint struct {
	Date               string `json:"date"`
	UnitsLanded        int    `json:"units_landed"`
	UnitsCompleted     int    `json:"units_completed"`
	WorkItemsCompleted int    `json:"work_items_completed"`
	TasksCompleted     int    `json:"tasks_completed"`
}

type dataOutcomeStats struct {
	UnitsLanded        int                     `json:"units_landed"`
	UnitsCompleted     int                     `json:"units_completed"`
	WorkItemsCompleted int                     `json:"work_items_completed"`
	TasksCompleted     int                     `json:"tasks_completed"`
	Trend              []dataOutcomeTrendPoint `json:"trend"`
}

type dataProjectStats struct {
	Project         string                   `json:"project"`
	Phases          []dataPhaseStats         `json:"phases"`
	Returned        dataReturnedStats        `json:"returned"`
	CI              dataCIStats              `json:"ci"`
	Tokens          dataTokenStats           `json:"tokens"`
	ReportedContent dataReportedContentStats `json:"reported_content"`
	Outcomes        dataOutcomeStats         `json:"outcomes"`
	Windows         dataStatsWindows         `json:"windows"`
}

type dataStatsWindows struct {
	Day  dataStatsWindow `json:"1d"`
	Week dataStatsWindow `json:"7d"`
}

type dataStatsWindow struct {
	Phases          []dataPhaseStats         `json:"phases"`
	Returned        dataReturnedStats        `json:"returned"`
	CI              dataCIStats              `json:"ci"`
	Tokens          dataTokenStats           `json:"tokens"`
	ReportedContent dataReportedContentStats `json:"reported_content"`
	Outcomes        dataOutcomeStats         `json:"outcomes"`
}

type dataFinishedEntry struct {
	Project string        `json:"project"`
	Item    dataItemView  `json:"item"`
	EndedAt time.Time     `json:"ended_at"`
	Task    *dataItemView `json:"task"`
}

type dataDecisionEntry struct {
	Project           string        `json:"project"`
	ID                int64         `json:"id"`
	Source            string        `json:"source"`
	Question          string        `json:"question"`
	QuestionHTML      string        `json:"question_html"`
	Options           []string      `json:"options"`
	OptionsHTML       []string      `json:"options_html"`
	Choice            string        `json:"choice"`
	ChoiceHTML        string        `json:"choice_html"`
	Reason            string        `json:"reason"`
	ReasonHTML        string        `json:"reason_html"`
	Undo              string        `json:"undo"`
	UndoHTML          string        `json:"undo_html"`
	By                string        `json:"by"`
	At                time.Time     `json:"at"`
	CorrectedAt       *time.Time    `json:"corrected_at"`
	Item              *dataItemView `json:"item"`
	Category          string        `json:"category"`
	DismissAnomalyIDs []int64       `json:"dismiss_anomaly_ids"`
}

type dataProjectItem struct {
	Project string       `json:"project"`
	Item    dataItemView `json:"item"`
}

type dataSessionEntry struct {
	Name                string            `json:"name"`
	OwnerUnits          []dataProjectItem `json:"owner_units"`
	AssigneeUnits       []dataProjectItem `json:"assignee_units"`
	Waits               []dataWaitEntry   `json:"waits"`
	LastRecorded        *time.Time        `json:"last_recorded"`
	RegisteredAt        time.Time         `json:"registered_at"`
	OfflineSince        *time.Time        `json:"offline_since"`
	LastCallAt          *time.Time        `json:"last_call_at"`
	LastReceived        *time.Time        `json:"last_received"`
	NoTelemetryReceived bool              `json:"no_telemetry_received"`
	LastQueriedAt       *time.Time        `json:"last_queried_at"`
	Wake                string            `json:"wake"`
	Unread              int               `json:"unread"`
	OldestUnreadAt      *time.Time        `json:"oldest_unread_at"`
	OldestUnofferedAt   *time.Time        `json:"oldest_unoffered_at"`
}

type dataShelvedChange struct {
	Source        string    `json:"source"`
	Sequence      int64     `json:"sequence"`
	Failures      int       `json:"failures"`
	LastError     string    `json:"last_error"`
	FirstFailedAt time.Time `json:"first_failed_at"`
	LastFailedAt  time.Time `json:"last_failed_at"`
}

type dataDashboard struct {
	Now            time.Time           `json:"now"`
	Projects       []string            `json:"projects"`
	Waiting        []dataWaitingEntry  `json:"waiting"`
	Active         dataActiveView      `json:"active"`
	Anomalies      []dataAnomalyEntry  `json:"anomalies"`
	AnomalySummary dataAnomalySummary  `json:"anomaly_summary"`
	Stats          []dataProjectStats  `json:"stats"`
	Finished       []dataFinishedEntry `json:"finished"`
	Decisions      []dataDecisionEntry `json:"decisions"`
	Sessions       []dataSessionEntry  `json:"sessions"`
	ShelvedChanges []dataShelvedChange `json:"shelved_changes"`
}

type dataShowEvent struct {
	ID    int64     `json:"id"`
	At    time.Time `json:"at"`
	Event string    `json:"event"`
}

type dataShowItemView struct {
	ID     int64  `json:"id"`
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type dataShowResult struct {
	Item   dataShowItemView `json:"item"`
	Events []dataShowEvent  `json:"events"`
}

func dataDecodeStrict(t *testing.T, raw []byte, out any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		t.Fatalf("decoding %s: %v", raw, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("decoding %s: unexpected trailing data (%v)", raw, err)
	}
}

func dataGetDashboard(t *testing.T, baseURL, project string) dataDashboard {
	t.Helper()
	target := baseURL + "/api/v1/dashboard"
	if project != "" {
		target += "?project=" + url.QueryEscape(project)
	}
	resp, err := http.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading %s: %v", target, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing %s: %v", target, closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d: %s", target, resp.StatusCode, raw)
	}
	var out dataDashboard
	dataDecodeStrict(t, raw, &out)
	return out
}

func dataCallOK(t *testing.T, s *testkit.FakeSession, tool string, args any) testkit.Result {
	t.Helper()
	r := s.Call(tool, args)
	if r.Err != nil {
		t.Fatalf("tool %s failed: %v", tool, r.Err)
	}
	if r.Status != http.StatusOK {
		t.Fatalf("tool %s answered status %d, code %q, body %s", tool, r.Status, r.Code, r.Body)
	}
	return r
}

func dataDoJSON(t *testing.T, s *testkit.FakeSession, tool string, args any, out any) {
	t.Helper()
	r := dataCallOK(t, s, tool, args)
	if out != nil {
		if err := json.Unmarshal(r.Body, out); err != nil {
			t.Fatalf("decoding %s response %s: %v", tool, r.Body, err)
		}
	}
}

type dataCreateOutput struct {
	Items []struct {
		ID int64 `json:"id"`
	} `json:"items"`
}

func dataCreateItems(t *testing.T, s *testkit.FakeSession, items []map[string]any) []int64 {
	t.Helper()
	var out dataCreateOutput
	dataDoJSON(t, s, "ledger.create", map[string]any{"items": items}, &out)
	if len(out.Items) != len(items) {
		t.Fatalf("ledger.create returned %d items, want %d", len(out.Items), len(items))
	}
	ids := make([]int64, len(items))
	for i, item := range out.Items {
		if item.ID == 0 {
			t.Fatalf("ledger.create item %d has zero ID", i)
		}
		ids[i] = item.ID
	}
	return ids
}

func dataCreateItem(t *testing.T, s *testkit.FakeSession, item map[string]any) int64 {
	t.Helper()
	return dataCreateItems(t, s, []map[string]any{item})[0]
}

func dataLinkAgent(t *testing.T, s *testkit.FakeSession, item int64, kind, ref string) int64 {
	t.Helper()
	var out struct {
		Link struct {
			ID int64 `json:"id"`
		} `json:"link"`
	}
	dataDoJSON(t, s, "ledger.link_agent", map[string]any{
		"item": strconv.FormatInt(item, 10), "kind": kind, "ref": ref,
	}, &out)
	if out.Link.ID == 0 {
		t.Fatalf("ledger.link_agent returned link %+v, want nonzero ID", out.Link)
	}
	return out.Link.ID
}

func dataSeedLinkTokens(t *testing.T, h *testkit.Harness, linkID int64, day string, tokens [4]int64) {
	t.Helper()
	for i, row := range []struct {
		kind     string
		count    int64
		requests int64
	}{
		{"input", tokens[0], 1},
		{"output", tokens[1], 0},
		{"cache_read", tokens[2], 0},
		{"cache_creation", tokens[3], 0},
	} {
		if err := h.DB().Exec(
			`INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
			linkID, i+1, day, row.kind, row.count, row.requests,
		).Error; err != nil {
			t.Fatalf("inserting telemetry_link_tokens %s: %v", row.kind, err)
		}
	}
}

func dataSeedSplitTokens(t *testing.T, h *testkit.Harness, sessionName, day, attributed string, tokens [4]int64) {
	t.Helper()
	var row struct {
		ID int64
	}
	if err := h.DB().Raw(`SELECT id FROM sessions WHERE name = ?`, sessionName).Scan(&row).Error; err != nil {
		t.Fatalf("querying session %q: %v", sessionName, err)
	}
	if row.ID == 0 {
		t.Fatalf("session %q not found", sessionName)
	}
	for i, r := range []struct {
		kind  string
		count int64
	}{
		{"input", tokens[0]},
		{"output", tokens[1]},
		{"cache_read", tokens[2]},
		{"cache_creation", tokens[3]},
	} {
		if err := h.DB().Exec(
			`INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
			row.ID, day, attributed, r.kind, r.count, i+1,
		).Error; err != nil {
			t.Fatalf("inserting telemetry_daily_split %s: %v", r.kind, err)
		}
	}
}

func dataRecord(t *testing.T, s *testkit.FakeSession, event string, ids []int64, extra map[string]any) {
	t.Helper()
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = strconv.FormatInt(id, 10)
	}
	args := map[string]any{"items": refs, "event": event}
	for key, value := range extra {
		args[key] = value
	}
	dataDoJSON(t, s, "ledger.record", args, nil)
}

func dataRaise(t *testing.T, s *testkit.FakeSession, args map[string]any) int64 {
	t.Helper()
	var out struct {
		ID int64 `json:"id"`
	}
	dataDoJSON(t, s, "ledger.raise", args, &out)
	if out.ID == 0 {
		t.Fatalf("ledger.raise returned zero ID")
	}
	return out.ID
}

func dataResolve(t *testing.T, s *testkit.FakeSession, pending int64, resolution string) time.Time {
	t.Helper()
	var out struct {
		ID         int64     `json:"id"`
		ResolvedAt time.Time `json:"resolved_at"`
	}
	dataDoJSON(t, s, "ledger.resolve", map[string]any{"pending": pending, "resolution": resolution}, &out)
	if out.ID != pending {
		t.Fatalf("ledger.resolve returned pending %d, want %d", out.ID, pending)
	}
	return out.ResolvedAt
}

func dataDecide(t *testing.T, s *testkit.FakeSession, args map[string]any) int64 {
	t.Helper()
	var out struct {
		ID int64 `json:"id"`
	}
	dataDoJSON(t, s, "ledger.decide", args, &out)
	if out.ID == 0 {
		t.Fatalf("ledger.decide returned zero ID")
	}
	return out.ID
}

func dataShowItem(t *testing.T, s *testkit.FakeSession, id int64) dataShowResult {
	t.Helper()
	var out dataShowResult
	dataDoJSON(t, s, "ledger.show", map[string]any{"item": strconv.FormatInt(id, 10)}, &out)
	return out
}

func dataAdvance(t *testing.T, h *testkit.Harness, d time.Duration) {
	t.Helper()
	h.Settle()
	h.Clock().Advance(d)
	h.Settle()
}

func dataLocalDay(at time.Time) string {
	return at.In(time.Local).Format("2006-01-02")
}

func dataWindowDates(now time.Time) []string {
	return dataWindowDatesOf(now, 30)
}

func dataWindowDatesOf(now time.Time, days int) []string {
	nowLocal := now.In(time.Local)
	last := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, time.UTC)
	day := last.AddDate(0, 0, 1-days)
	dates := make([]string, 0, days)
	for !day.After(last) {
		dates = append(dates, day.Format("2006-01-02"))
		day = day.AddDate(0, 0, 1)
	}
	return dates
}

func dataRequireTime(t *testing.T, what string, got, want time.Time) {
	t.Helper()
	if !got.Equal(want) {
		t.Fatalf("%s = %s, want %s", what, got, want)
	}
}

func dataRequireStringPtr(t *testing.T, what string, got *string, want string) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s = %v, want %q", what, got, want)
	}
}

func dataFindUnit(t *testing.T, active dataActiveView, id int64) dataUnitEntry {
	t.Helper()
	for _, task := range active.Tasks {
		for _, unit := range task.Units {
			if unit.Item.ID == id {
				return unit
			}
		}
	}
	for _, unit := range active.Units {
		if unit.Item.ID == id {
			return unit
		}
	}
	t.Fatalf("unit %d not found in active tasks or units", id)
	return dataUnitEntry{}
}

func dataFindTask(t *testing.T, active dataActiveView, id int64) dataTaskEntry {
	t.Helper()
	for _, task := range active.Tasks {
		if task.Item.ID == id {
			return task
		}
	}
	t.Fatalf("task %d not found in active tasks", id)
	return dataTaskEntry{}
}

func dataFindWaiting(t *testing.T, entries []dataWaitingEntry, id int64) dataWaitingEntry {
	t.Helper()
	for _, entry := range entries {
		if entry.ID == id {
			return entry
		}
	}
	t.Fatalf("waiting entry %d not found", id)
	return dataWaitingEntry{}
}

func dataFindSession(t *testing.T, entries []dataSessionEntry, name string) dataSessionEntry {
	t.Helper()
	for _, entry := range entries {
		if entry.Name == name {
			return entry
		}
	}
	t.Fatalf("session %q not found in %+v", name, entries)
	return dataSessionEntry{}
}

func dataSessionNames(entries []dataSessionEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name)
	}
	return names
}

type dataListedAnomaly struct {
	ID         int64         `json:"id"`
	Kind       string        `json:"kind"`
	Item       *dataItemView `json:"item"`
	Text       string        `json:"text"`
	Recipients []string      `json:"recipients"`
}

type dataReconcileList struct {
	Anomalies []dataListedAnomaly `json:"anomalies"`
}

func dataListAnomalies(t *testing.T, s *testkit.FakeSession) []dataListedAnomaly {
	t.Helper()
	var out dataReconcileList
	dataDoJSON(t, s, "reconcile.list", nil, &out)
	return out.Anomalies
}

func dataFindDecision(t *testing.T, entries []dataDecisionEntry, id int64) dataDecisionEntry {
	t.Helper()
	for _, entry := range entries {
		if entry.ID == id {
			return entry
		}
	}
	t.Fatalf("decision %d not found in %+v", id, entries)
	return dataDecisionEntry{}
}

func dataFindFinished(t *testing.T, entries []dataFinishedEntry, id int64) (dataFinishedEntry, bool) {
	t.Helper()
	for _, entry := range entries {
		if entry.Item.ID == id {
			return entry, true
		}
	}
	return dataFinishedEntry{}, false
}

func dataAssertOnlyProject(t *testing.T, resp dataDashboard, project string) {
	t.Helper()
	for _, entry := range resp.Waiting {
		if entry.Project != project {
			t.Fatalf("waiting entry %d project = %q, want %q", entry.ID, entry.Project, project)
		}
	}
	for _, task := range resp.Active.Tasks {
		if task.Project != project {
			t.Fatalf("active task %d project = %q, want %q", task.Item.ID, task.Project, project)
		}
		for _, unit := range task.Units {
			if unit.Project != project {
				t.Fatalf("active task unit %d project = %q, want %q", unit.Item.ID, unit.Project, project)
			}
		}
	}
	for _, unit := range resp.Active.Units {
		if unit.Project != project {
			t.Fatalf("active unit %d project = %q, want %q", unit.Item.ID, unit.Project, project)
		}
	}
	for _, anomaly := range resp.Anomalies {
		if anomaly.Project != project {
			t.Fatalf("anomaly %d project = %q, want %q", anomaly.ID, anomaly.Project, project)
		}
	}
	if len(resp.Stats) != 1 || resp.Stats[0].Project != project {
		t.Fatalf("stats projects = %+v, want only %q", resp.Stats, project)
	}
	for _, entry := range resp.Finished {
		if entry.Project != project {
			t.Fatalf("finished item %d project = %q, want %q", entry.Item.ID, entry.Project, project)
		}
	}
	for _, entry := range resp.Decisions {
		if entry.Project != project {
			t.Fatalf("decision %d project = %q, want %q", entry.ID, entry.Project, project)
		}
	}
	for _, session := range resp.Sessions {
		for _, item := range session.OwnerUnits {
			if item.Project != project {
				t.Fatalf("session %q owner unit %d project = %q, want %q", session.Name, item.Item.ID, item.Project, project)
			}
		}
		for _, item := range session.AssigneeUnits {
			if item.Project != project {
				t.Fatalf("session %q assignee unit %d project = %q, want %q", session.Name, item.Item.ID, item.Project, project)
			}
		}
	}
}

func dataStartLanding(t *testing.T, h *testkit.Harness, project string, unitID int64, branch, file string, actor *testkit.FakeSession) string {
	t.Helper()
	h.Settle()
	repo := h.Repo(project)
	heads := repo.RemoteHeads()
	base := heads["main"]
	if base == "" {
		t.Fatalf("project %q has no main branch: %+v", project, heads)
	}
	wt := repo.Worktree(repo.Path(), branch)
	commit := repo.Commit(wt, map[string]string{file: branch + "\n"})
	dataRecord(t, actor, "dispatched", []int64{unitID}, map[string]any{"assignee": "engineer-1"})
	dataRecord(t, actor, "started", []int64{unitID}, nil)
	dataRecord(t, actor, "submitted", []int64{unitID}, map[string]any{"commit": commit})
	dataRecord(t, actor, "approved", []int64{unitID}, map[string]any{"commit": commit})
	dataRecord(t, actor, "boarded", []int64{unitID}, map[string]any{"branch": branch, "commit": commit, "base": base})
	repo.Land(branch)
	return wt
}

func dataCleanupLanding(t *testing.T, h *testkit.Harness, project, wt, branch string) {
	t.Helper()
	repo := h.Repo(project)
	h.Settle()
	if _, err := repo.Git(repo.Path(), "worktree", "remove", "--force", wt); err != nil {
		t.Fatalf("removing worktree %s: %v", wt, err)
	}
	if _, err := repo.Git(repo.Path(), "branch", "-D", branch); err != nil {
		t.Fatalf("deleting branch %s: %v", branch, err)
	}
}

func dataLandUnit(t *testing.T, h *testkit.Harness, project string, unitID int64, branch, file string, actor *testkit.FakeSession) time.Time {
	t.Helper()
	wt := dataStartLanding(t, h, project, unitID, branch, file, actor)
	landedAt, ok := dataWaitForLanded(t, h, actor, unitID)
	if !ok {
		t.Fatalf("unit %d did not become Landed after SandboxRepo.Land(%q)", unitID, branch)
	}
	dataCleanupLanding(t, h, project, wt, branch)
	return landedAt
}

func dataLandPair(t *testing.T, h *testkit.Harness, actor *testkit.FakeSession, unitA, unitB int64, branchA, branchB string) {
	t.Helper()
	h.Settle()
	repo := h.Repo(dataApp)
	heads := repo.RemoteHeads()
	base := heads["main"]
	if base == "" {
		t.Fatalf("project %q has no main branch: %+v", dataApp, heads)
	}
	wtA := repo.Worktree(repo.Path(), branchA)
	commitA := repo.Commit(wtA, map[string]string{branchA + ".txt": branchA + "\n"})
	if _, err := repo.Git(repo.Path(), "branch", branchB, commitA); err != nil {
		t.Fatalf("creating branch %s at %s: %v", branchB, commitA, err)
	}
	wtB := repo.Worktree(repo.Path(), branchB)
	commitB := repo.Commit(wtB, map[string]string{branchB + ".txt": branchB + "\n"})

	type landing struct {
		unit   int64
		branch string
		commit string
		base   string
	}
	for _, item := range []landing{
		{unitA, branchA, commitA, base},
		{unitB, branchB, commitB, commitA},
	} {
		dataRecord(t, actor, "dispatched", []int64{item.unit}, map[string]any{"assignee": "engineer-1"})
		dataRecord(t, actor, "started", []int64{item.unit}, nil)
		dataRecord(t, actor, "submitted", []int64{item.unit}, map[string]any{"commit": item.commit})
		dataRecord(t, actor, "approved", []int64{item.unit}, map[string]any{"commit": item.commit})
		dataRecord(t, actor, "boarded", []int64{item.unit}, map[string]any{
			"branch": item.branch, "commit": item.commit, "base": item.base,
		})
	}
	repo.Land(branchA)
	repo.Land(branchB)

	landed := false
	for attempt := 0; attempt < 3 && !landed; attempt++ {
		dataAdvance(t, h, 21*time.Minute)
		showA := dataShowItem(t, actor, unitA)
		showB := dataShowItem(t, actor, unitB)
		landed = showA.Item.Status == "Landed" && showB.Item.Status == "Landed"
	}
	if !landed {
		t.Fatalf("units %d and %d did not both become Landed after landing %s and %s", unitA, unitB, branchA, branchB)
	}
	h.Settle()
	for _, wt := range []string{wtA, wtB} {
		if _, err := repo.Git(repo.Path(), "worktree", "remove", "--force", wt); err != nil {
			t.Fatalf("removing worktree %s: %v", wt, err)
		}
	}
	if _, err := repo.Git(repo.Path(), "branch", "-D", branchA, branchB); err != nil {
		t.Fatalf("deleting branches %s and %s: %v", branchA, branchB, err)
	}
}

func dataWaitForLanded(t *testing.T, h *testkit.Harness, actor *testkit.FakeSession, unitID int64) (time.Time, bool) {
	t.Helper()
	for attempt := 0; attempt < 3; attempt++ {
		dataAdvance(t, h, 21*time.Minute)
		show := dataShowItem(t, actor, unitID)
		if show.Item.Status != "Landed" {
			continue
		}
		for _, event := range show.Events {
			if event.Event == "landed" {
				return event.At, true
			}
		}
		return time.Time{}, false
	}
	return time.Time{}, false
}

// TestDataOverview checks the dashboard data requirements that share one ledger
// and one manually advanced clock.
func TestDataOverview(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = time.Minute
		c.Reconcile.Interval = 20 * time.Minute
	}))
	h.Start()
	h.Register(dataApp)
	h.Register(dataWeb)
	h.Settle()

	start := h.Clock().Now()
	architect := h.Session(dataApp, "architect-a")
	engineer1 := h.Session(dataApp, "engineer-1")
	engineer2 := h.Session(dataApp, "engineer-2")
	webArchitect := h.Session(dataWeb, "architect-web")
	webEngineer := h.Session(dataWeb, "engineer-web")
	_ = h.Session("", "name-only")
	if !h.Clock().Now().Equal(start) {
		t.Fatalf("manual clock moved during session registration to %s, want %s", h.Clock().Now(), start)
	}
	h.GitHub().SetIssue(dataApp, fakegithub.Issue{
		Number: 901,
		Title:  "Unrecorded issue for 015",
		State:  "open",
	})

	var (
		appRootID       int64
		webRootID       int64
		appRootPending  int64
		webRootPending  int64
		appUnitTwoID    int64
		dependTargetID  int64
		dependWaitingID int64
		decisionBlockID int64
		pendingUnitID   int64
		pendingID       int64
		targetUnitID    int64
		targetStartedAt time.Time
		taskID          int64
		taskUnitIDs     []int64
		oldFinishedID   int64
		oldFinishedAt   time.Time
		recentID        int64
		recentEndedAt   time.Time
		sessionDecID    int64
		sessionDecAt    time.Time
		dismissAnomaly  int64
		dismissText     string
		dismissDecAt    time.Time
		webFinishedID   int64
		webDecisionID   int64
		webAnomalyUnit  int64
		webAnomalyID    int64
	)

	t.Run("REQ-dashboard-002", func(t *testing.T) {
		appRootID = dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "app root unit 002"})
		dataRecord(t, architect, "dispatched", []int64{appRootID}, map[string]any{"assignee": "engineer-1"})
		dataRecord(t, engineer1, "started", []int64{appRootID}, nil)
		appRootPending = dataRaise(t, architect, map[string]any{
			"item":           strconv.FormatInt(appRootID, 10),
			"kind":           "decision",
			"question":       "App deploy decision?",
			"context":        "App deploy context",
			"options":        []string{"Deploy", "Hold"},
			"recommendation": "Deploy",
		})

		webRootID = dataCreateItem(t, webArchitect, map[string]any{"kind": "unit", "title": "web root unit 002"})
		dataRecord(t, webArchitect, "dispatched", []int64{webRootID}, map[string]any{"assignee": "engineer-web"})
		dataRecord(t, webEngineer, "started", []int64{webRootID}, nil)
		webRootPending = dataRaise(t, webArchitect, map[string]any{
			"item":           strconv.FormatInt(webRootID, 10),
			"kind":           "decision",
			"question":       "Web deploy decision?",
			"context":        "Web deploy context",
			"options":        []string{"Publish", "Wait"},
			"recommendation": "Publish",
		})

		resp := dataGetDashboard(t, h.URL(), "")
		dataRequireTime(t, "now", resp.Now, start)
		if !reflect.DeepEqual(resp.Projects, []string{dataApp, dataWeb}) {
			t.Fatalf("projects = %v, want [%s %s]", resp.Projects, dataApp, dataWeb)
		}
		if len(resp.Waiting) != 2 || len(resp.Active.Tasks) != 0 || len(resp.Active.Units) != 2 {
			t.Fatalf("waiting=%+v active=%+v, want two waiting entries and two active units", resp.Waiting, resp.Active)
		}
		appWait := dataFindWaiting(t, resp.Waiting, appRootPending)
		webWait := dataFindWaiting(t, resp.Waiting, webRootPending)
		if appWait.Project != dataApp || webWait.Project != dataWeb ||
			appWait.Question != "App deploy decision?" || webWait.Question != "Web deploy decision?" {
			t.Fatalf("waiting entries = %+v, want app and web pending entries", resp.Waiting)
		}
		appUnit := dataFindUnit(t, resp.Active, appRootID)
		webUnit := dataFindUnit(t, resp.Active, webRootID)
		if appUnit.Project != dataApp || webUnit.Project != dataWeb {
			t.Fatalf("active units = %+v, want project names", resp.Active.Units)
		}
		if appUnit.Item.Status != "In progress" || webUnit.Item.Status != "In progress" ||
			appUnit.Item.Kind != "unit" || webUnit.Item.Kind != "unit" {
			t.Fatalf("active units = %+v, want in-progress units", resp.Active.Units)
		}
	})

	t.Run("REQ-dashboard-003", func(t *testing.T) {
		webFinishedID = dataCreateItem(t, webArchitect, map[string]any{"kind": "unit", "title": "web finished unit 003"})
		dataRecord(t, webArchitect, "withdrawn", []int64{webFinishedID}, map[string]any{"note": "withdraw web unit for filter coverage"})
		webDecisionID = dataDecide(t, webArchitect, map[string]any{
			"item":     strconv.FormatInt(webRootID, 10),
			"question": "Web filter decision 003?",
			"options":  []string{"Keep", "Drop"},
			"choice":   "Keep",
			"reason":   "Reason for web filter",
			"undo":     "Undo web filter",
		})
		webAnomalyUnit = dataCreateItem(t, webArchitect, map[string]any{"kind": "unit", "title": "web anomalous unit 003"})
		dataRecord(t, webArchitect, "returned", []int64{webAnomalyUnit}, map[string]any{"note": "return without submission for filter coverage"})
		dataAdvance(t, h, 20*time.Minute)

		all := dataGetDashboard(t, h.URL(), "")
		if all.ShelvedChanges == nil || len(all.ShelvedChanges) != 0 {
			t.Fatalf("unfiltered shelved_changes = %#v, want empty non-nil array", all.ShelvedChanges)
		}
		for _, session := range all.Sessions {
			if session.LastQueriedAt != nil || session.Wake != "none" {
				t.Fatalf("unfiltered session %q read state = %v/%q, want nil/none", session.Name, session.LastQueriedAt, session.Wake)
			}
		}
		if _, ok := dataFindFinished(t, all.Finished, webFinishedID); !ok {
			t.Fatalf("unfiltered finished = %+v, want web unit %d", all.Finished, webFinishedID)
		}
		webDecision := dataFindDecision(t, all.Decisions, webDecisionID)
		if webDecision.Project != dataWeb {
			t.Fatalf("unfiltered web decision = %+v, want project %q", webDecision, dataWeb)
		}
		for _, anomaly := range all.Anomalies {
			if anomaly.Project == dataWeb && anomaly.Kind == "previous-mismatch" &&
				anomaly.Item != nil && anomaly.Item.ID == webAnomalyUnit {
				webAnomalyID = anomaly.ID
			}
		}
		if webAnomalyID == 0 {
			t.Fatalf("unfiltered anomalies = %+v, want web previous-mismatch for unit %d", all.Anomalies, webAnomalyUnit)
		}

		resp := dataGetDashboard(t, h.URL(), dataApp)
		if !reflect.DeepEqual(resp.Projects, []string{dataApp, dataWeb}) {
			t.Fatalf("filtered projects = %v, want both projects for switching", resp.Projects)
		}
		if len(resp.Waiting) != 1 || resp.Waiting[0].Project != dataApp || resp.Waiting[0].ID != appRootPending {
			t.Fatalf("filtered waiting = %+v, want only app pending %d", resp.Waiting, appRootPending)
		}
		if len(resp.Active.Units) != 1 || resp.Active.Units[0].Item.ID != appRootID {
			t.Fatalf("filtered active units = %+v, want only app unit %d", resp.Active.Units, appRootID)
		}
		dataAssertOnlyProject(t, resp, dataApp)
		if resp.ShelvedChanges == nil || len(resp.ShelvedChanges) != 0 {
			t.Fatalf("filtered shelved_changes = %#v, want empty non-nil array", resp.ShelvedChanges)
		}
		if !reflect.DeepEqual(resp.ShelvedChanges, all.ShelvedChanges) {
			t.Fatalf("filtered shelved_changes = %#v, want same as all projects %#v", resp.ShelvedChanges, all.ShelvedChanges)
		}
		for _, session := range resp.Sessions {
			if session.LastQueriedAt != nil || session.Wake != "none" {
				t.Fatalf("filtered session %q read state = %v/%q, want nil/none", session.Name, session.LastQueriedAt, session.Wake)
			}
		}
		if _, found := dataFindFinished(t, resp.Finished, webFinishedID); found {
			t.Fatalf("filtered finished includes web unit %d: %+v", webFinishedID, resp.Finished)
		}
		for _, decision := range resp.Decisions {
			if decision.ID == webDecisionID {
				t.Fatalf("filtered decisions include web decision %d: %+v", webDecisionID, resp.Decisions)
			}
		}
		for _, anomaly := range resp.Anomalies {
			if anomaly.ID == webAnomalyID {
				t.Fatalf("filtered anomalies include web anomaly %d: %+v", webAnomalyID, resp.Anomalies)
			}
		}
		if names := dataSessionNames(resp.Sessions); !reflect.DeepEqual(names, []string{"architect-a", "engineer-1", "engineer-2"}) {
			t.Fatalf("filtered session names = %v, want sessions registered in %s, including engineer-2 which has no units or waits yet and excluding the session registered without a project", names, dataApp)
		}
		eng2 := dataFindSession(t, resp.Sessions, "engineer-2")
		if len(eng2.OwnerUnits) != 0 || len(eng2.AssigneeUnits) != 0 || len(eng2.Waits) != 0 || eng2.LastRecorded != nil {
			t.Fatalf("engineer-2 before any ledger events = %+v, want a registered name only", eng2)
		}
	})

	t.Run("REQ-dashboard-016", func(t *testing.T) {
		h.Elapse(time.Minute)
		laterAt := h.Clock().Now()
		appUnitTwoID = dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "engineer one second unit 016"})
		dataRecord(t, architect, "dispatched", []int64{appUnitTwoID}, map[string]any{"assignee": "engineer-1"})
		dataRecord(t, engineer1, "started", []int64{appUnitTwoID}, nil)

		resp := dataGetDashboard(t, h.URL(), "")
		eng := dataFindSession(t, resp.Sessions, "engineer-1")
		if len(eng.OwnerUnits) != 0 {
			t.Fatalf("engineer-1 owner_units = %+v, want none", eng.OwnerUnits)
		}
		if len(eng.AssigneeUnits) != 2 ||
			eng.AssigneeUnits[0].Item.ID != appRootID ||
			eng.AssigneeUnits[1].Item.ID != appUnitTwoID ||
			eng.AssigneeUnits[0].Project != dataApp ||
			eng.AssigneeUnits[1].Project != dataApp {
			t.Fatalf("engineer-1 assignee_units = %+v, want units %d and %d", eng.AssigneeUnits, appRootID, appUnitTwoID)
		}
		if eng.LastRecorded == nil {
			t.Fatalf("engineer-1 last_recorded = nil, want %s", laterAt)
		}
		dataRequireTime(t, "engineer-1 last_recorded", *eng.LastRecorded, laterAt)
		dataRequireTime(t, "engineer-1 registered_at", eng.RegisteredAt, start)
		if eng.RegisteredAt.Equal(*eng.LastRecorded) || !eng.RegisteredAt.Before(*eng.LastRecorded) {
			t.Fatalf("engineer-1 registered_at %s is not before last_recorded %s", eng.RegisteredAt, *eng.LastRecorded)
		}

		only := dataFindSession(t, resp.Sessions, "name-only")
		if len(only.OwnerUnits) != 0 || len(only.AssigneeUnits) != 0 {
			t.Fatalf("name-only units = %+v / %+v, want none", only.OwnerUnits, only.AssigneeUnits)
		}
		if only.LastRecorded != nil {
			t.Fatalf("name-only last_recorded = %s, want null", *only.LastRecorded)
		}
		dataRequireTime(t, "name-only registered_at", only.RegisteredAt, start)
	})

	t.Run("REQ-dashboard-011", func(t *testing.T) {
		dependTargetID = dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "target unit 011"})
		dependWaitingID = dataCreateItem(t, architect, map[string]any{
			"kind":  "unit",
			"title": "unit waiting for target 011",
			"depends_on": []map[string]any{{
				"on":     strconv.FormatInt(dependTargetID, 10),
				"until":  "landed",
				"blocks": "start",
				"reason": "must wait for target landing",
			}},
		})
		dataRecord(t, architect, "dispatched", []int64{dependWaitingID}, map[string]any{"assignee": "engineer-1"})

		decisionBlockID = dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "unit waiting for decision 011"})
		dataRecord(t, architect, "dispatched", []int64{decisionBlockID}, map[string]any{"assignee": "engineer-2"})
		dataRaise(t, architect, map[string]any{
			"item":           strconv.FormatInt(decisionBlockID, 10),
			"kind":           "decision",
			"question":       "Choose deployment target 011?",
			"context":        "Need user choice for 011",
			"options":        []string{"Staging", "Production"},
			"recommendation": "Staging",
		})

		resp := dataGetDashboard(t, h.URL(), dataApp)
		depUnit := dataFindUnit(t, resp.Active, dependWaitingID)
		if depUnit.Item.Status != "Dispatched" {
			t.Fatalf("dependency blocked unit status = %q, want Dispatched", depUnit.Item.Status)
		}
		dependencyText := fmt.Sprintf("waiting for Unit %d to land", dependTargetID)
		if len(depUnit.Blocked) != 1 ||
			depUnit.Blocked[0].Kind != "dependency" ||
			depUnit.Blocked[0].Text != dependencyText {
			t.Fatalf("dependency blocked = %+v, want [%s: %q]", depUnit.Blocked, "dependency", dependencyText)
		}
		if until := depUnit.Blocked[0].Until; until == nil || *until != "landed" {
			t.Errorf("dependency blocked until = %v, want landed", until)
		}
		decisionUnit := dataFindUnit(t, resp.Active, decisionBlockID)
		decisionText := "Waiting for a decision: Choose deployment target 011?"
		if len(decisionUnit.Blocked) != 1 ||
			decisionUnit.Blocked[0].Kind != "pending" ||
			decisionUnit.Blocked[0].Text != decisionText {
			t.Fatalf("pending blocked = %+v, want [%s: %q]", decisionUnit.Blocked, "pending", decisionText)
		}
		if until := decisionUnit.Blocked[0].Until; until != nil {
			t.Errorf("pending blocked until = %q, want null", *until)
		}
	})

	t.Run("REQ-dashboard-006", func(t *testing.T) {
		dataAdvance(t, h, 5*time.Second)
		raisedAt := h.Clock().Now()
		pendingUnitID = dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "pending lifecycle unit 006"})
		pendingID = dataRaise(t, architect, map[string]any{
			"item":           strconv.FormatInt(pendingUnitID, 10),
			"kind":           "decision",
			"question":       "Ship feature 006?",
			"context":        "Feature 006 context",
			"options":        []string{"Ship", "Wait"},
			"recommendation": "Ship",
		})

		resp := dataGetDashboard(t, h.URL(), dataApp)
		entry := dataFindWaiting(t, resp.Waiting, pendingID)
		if entry.Project != dataApp || entry.Kind != "decision" ||
			entry.Question != "Ship feature 006?" ||
			entry.Context != "Feature 006 context" ||
			!reflect.DeepEqual(entry.Options, []string{"Ship", "Wait"}) ||
			entry.Recommendation != "Ship" || entry.RaisedBy != "architect-a" {
			t.Fatalf("waiting entry = %+v, want full pending content", entry)
		}
		dataRequireTime(t, "waiting raised_at", entry.RaisedAt, raisedAt)
		if entry.Item == nil || entry.Item.ID != pendingUnitID || entry.Item.Kind != "unit" ||
			entry.Item.Title != "pending lifecycle unit 006" || entry.Item.Status != "Created" || entry.Item.Issue != nil {
			t.Fatalf("waiting item = %+v, want unit %d", entry.Item, pendingUnitID)
		}
		for i := 1; i < len(resp.Waiting); i++ {
			prev := resp.Waiting[i-1]
			cur := resp.Waiting[i]
			if cur.RaisedAt.Before(prev.RaisedAt) {
				t.Fatalf("waiting order at %d is not oldest first: %+v", i, resp.Waiting)
			}
			if cur.RaisedAt.Equal(prev.RaisedAt) && (cur.Project < prev.Project || (cur.Project == prev.Project && cur.ID < prev.ID)) {
				t.Fatalf("waiting tie order at %d = %+v", i, resp.Waiting)
			}
		}

		resolvedAt := dataResolve(t, engineer1, pendingID, "Ship it 006")
		if !resolvedAt.Equal(raisedAt) {
			t.Fatalf("resolve happened at %s, want %s", resolvedAt, raisedAt)
		}
		after := dataGetDashboard(t, h.URL(), dataApp)
		for _, found := range after.Waiting {
			if found.ID == pendingID {
				t.Fatalf("resolved pending %d still in waiting: %+v", pendingID, found)
			}
		}
	})

	t.Run("REQ-dashboard-010", func(t *testing.T) {
		var items []map[string]any
		for i := 1; i <= 5; i++ {
			items = append(items, map[string]any{"kind": "unit", "title": fmt.Sprintf("history unit 010-%d", i)})
		}
		items = append(items, map[string]any{"kind": "unit", "title": "usual target unit 010"})
		ids := dataCreateItems(t, architect, items)
		historyIDs := ids[:5]
		targetUnitID = ids[5]
		dataRecord(t, architect, "dispatched", ids, map[string]any{"assignee": "engineer-1"})
		dataRecord(t, engineer1, "started", ids, nil)
		targetStartedAt = h.Clock().Now()

		for i, wait := range []time.Duration{10 * time.Second, 20 * time.Second, 30 * time.Second, 40 * time.Second} {
			dataAdvance(t, h, wait)
			dataRecord(t, architect, "submitted", []int64{historyIDs[i]}, map[string]any{"note": "history work"})
		}

		resp := dataGetDashboard(t, h.URL(), dataApp)
		unit := dataFindUnit(t, resp.Active, targetUnitID)
		if unit.Item.Status != "In progress" || unit.SessionRole != "assignee" ||
			unit.UsualCount != 4 || unit.UsualSeconds != nil {
			t.Fatalf("unit with 4 records = %+v, want In progress, count 4 and no usual duration", unit)
		}
		dataRequireStringPtr(t, "target session", unit.Session, "engineer-1")
		dataRequireTime(t, "target status_at", unit.StatusAt, targetStartedAt)

		dataAdvance(t, h, 50*time.Second)
		dataRecord(t, architect, "submitted", []int64{historyIDs[4]}, map[string]any{"note": "history work"})
		dataRecord(t, architect, "withdrawn", historyIDs, map[string]any{"note": "history units done"})
		resp = dataGetDashboard(t, h.URL(), dataApp)
		unit = dataFindUnit(t, resp.Active, targetUnitID)
		if unit.UsualCount != 5 || unit.UsualSeconds == nil || *unit.UsualSeconds != 60 {
			t.Fatalf("unit with 5 records = %+v, want count 5 and usual_seconds 60", unit)
		}
		dataRequireTime(t, "target status_at after fifth record", unit.StatusAt, targetStartedAt)
	})

	t.Run("REQ-dashboard-008", func(t *testing.T) {
		taskID = dataCreateItem(t, architect, map[string]any{"kind": "task", "title": "deliver dashboard task 008"})
		var items []map[string]any
		for i := 1; i <= 5; i++ {
			items = append(items, map[string]any{
				"kind":   "unit",
				"title":  fmt.Sprintf("task 008 unit %d", i),
				"parent": strconv.FormatInt(taskID, 10),
			})
		}
		taskUnitIDs = dataCreateItems(t, architect, items)
		sixth := dataCreateItem(t, engineer2, map[string]any{
			"kind":   "unit",
			"title":  "task 008 unit 6",
			"parent": strconv.FormatInt(taskID, 10),
		})
		taskUnitIDs = append(taskUnitIDs, sixth)

		dataLandPair(t, h, architect, taskUnitIDs[0], taskUnitIDs[1], "data-008-segment-1", "data-008-segment-2")

		dataRecord(t, architect, "dispatched", []int64{taskUnitIDs[2]}, map[string]any{"assignee": "engineer-1"})
		dataRecord(t, engineer1, "started", []int64{taskUnitIDs[2]}, nil)
		unit3StatusAt := h.Clock().Now()
		dataRecord(t, architect, "dispatched", []int64{taskUnitIDs[3]}, map[string]any{"assignee": "engineer-2"})

		resp := dataGetDashboard(t, h.URL(), dataApp)
		task := dataFindTask(t, resp.Active, taskID)
		if task.Project != dataApp || task.Item.Kind != "task" || task.Item.Title != "deliver dashboard task 008" {
			t.Fatalf("task entry = %+v, want app task 008", task)
		}
		dataRequireStringPtr(t, "task owner", task.Owner, "architect-a")
		if task.Summary != "6 units, 2 landed" {
			t.Fatalf("task summary = %q, want %q", task.Summary, "6 units, 2 landed")
		}
		wantIDs := []int64{taskUnitIDs[2], taskUnitIDs[3], taskUnitIDs[4], taskUnitIDs[5]}
		if len(task.Units) != len(wantIDs) {
			t.Fatalf("task units = %+v, want %d remaining units", task.Units, len(wantIDs))
		}
		for i, wantID := range wantIDs {
			if task.Units[i].Item.ID != wantID {
				t.Fatalf("task units[%d] = %d, want %d (%+v)", i, task.Units[i].Item.ID, wantID, task.Units)
			}
		}

		type unitWant struct {
			status string
			sess   string
			role   string
		}
		wants := map[int64]unitWant{
			taskUnitIDs[2]: {status: "In progress", sess: "engineer-1", role: "assignee"},
			taskUnitIDs[3]: {status: "Dispatched", sess: "engineer-2", role: "assignee"},
			taskUnitIDs[4]: {status: "Created", sess: "architect-a", role: "owner"},
			taskUnitIDs[5]: {status: "Created", sess: "engineer-2", role: "owner"},
		}
		for _, unit := range task.Units {
			want := wants[unit.Item.ID]
			if unit.Project != dataApp || unit.Item.Kind != "unit" || unit.Item.Issue != nil ||
				unit.Item.Status != want.status || unit.SessionRole != want.role || len(unit.Blocked) != 0 {
				t.Fatalf("task unit %d = %+v, want status %q role %q and no blocked entries", unit.Item.ID, unit, want.status, want.role)
			}
			dataRequireStringPtr(t, fmt.Sprintf("unit %d session", unit.Item.ID), unit.Session, want.sess)
			if unit.StatusAt.IsZero() {
				t.Fatalf("task unit %d status_at is zero", unit.Item.ID)
			}
			if unit.UsualCount < 5 && unit.UsualSeconds != nil {
				t.Fatalf("task unit %d usual_seconds = %d with count %d, want null below 5 records", unit.Item.ID, *unit.UsualSeconds, unit.UsualCount)
			}
			if unit.UsualCount >= 5 && unit.UsualSeconds == nil {
				t.Fatalf("task unit %d usual_seconds = null with count %d, want a value", unit.Item.ID, unit.UsualCount)
			}
		}
		unit3 := dataFindUnit(t, resp.Active, taskUnitIDs[2])
		if unit3.UsualCount < 5 || unit3.UsualSeconds == nil {
			t.Fatalf("in-progress task unit usual = %d/%v, want a duration with at least 5 records", unit3.UsualCount, unit3.UsualSeconds)
		}
		dataRequireTime(t, "unit3 status_at", unit3.StatusAt, unit3StatusAt)
	})

	t.Run("REQ-dashboard-009", func(t *testing.T) {
		resp := dataGetDashboard(t, h.URL(), dataApp)
		task := dataFindTask(t, resp.Active, taskID)
		if len(resp.Active.Tasks) == 0 || len(resp.Active.Units) == 0 {
			t.Fatalf("active tasks/units = %+v / %+v, want a task and a root unit", resp.Active.Tasks, resp.Active.Units)
		}
		foundRoot := false
		for _, unit := range resp.Active.Units {
			if unit.Item.ID == appRootID {
				foundRoot = true
			}
			if unit.Item.ID == taskID {
				t.Fatalf("root unit list contains task %d", taskID)
			}
		}
		if !foundRoot {
			t.Fatalf("root unit %d not in active.units: %+v", appRootID, resp.Active.Units)
		}
		for _, unit := range task.Units {
			if unit.Item.ID == appRootID {
				t.Fatalf("root unit %d unexpectedly nested under task %d", appRootID, taskID)
			}
		}
	})

	t.Run("REQ-dashboard-014-015", func(t *testing.T) {
		oldFinishedID = dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "old finished unit 014"})
		oldFinishedAt = dataLandUnit(t, h, dataApp, oldFinishedID, "data-014-old", "old-014.txt", architect)

		recentID = dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "yesterday finished unit 014"})
		wtRecent := dataStartLanding(t, h, dataApp, recentID, "data-014-recent", "recent-014.txt", architect)
		dataCleanupLanding(t, h, dataApp, wtRecent, "data-014-recent")

		sevenDays := oldFinishedAt.Add(7 * 24 * time.Hour)
		if delta := sevenDays.Sub(h.Clock().Now()); delta > 0 {
			dataAdvance(t, h, delta)
		}
		for attempt := 0; attempt < 3 && recentEndedAt.IsZero(); attempt++ {
			if attempt > 0 {
				dataAdvance(t, h, 21*time.Minute)
			}
			show := dataShowItem(t, architect, recentID)
			if show.Item.Status != "Landed" {
				continue
			}
			for _, event := range show.Events {
				if event.Event == "landed" {
					recentEndedAt = event.At
					break
				}
			}
		}
		if recentEndedAt.IsZero() {
			t.Fatalf("recent unit %d did not become Landed", recentID)
		}

		sessionDecAt = h.Clock().Now()
		sessionDecID = dataDecide(t, architect, map[string]any{
			"item":     strconv.FormatInt(appRootID, 10),
			"question": "Which dashboard decision option 015?",
			"options":  []string{"Option A", "Option B"},
			"choice":   "Option A",
			"reason":   "Reason for 015",
			"undo":     "Undo 015",
		})
		dataAdvance(t, h, time.Second)

		var anomalyList struct {
			Anomalies []struct {
				ID   int64  `json:"id"`
				Kind string `json:"kind"`
				Text string `json:"text"`
			} `json:"anomalies"`
		}
		dataDoJSON(t, architect, "reconcile.list", nil, &anomalyList)
		foundAnomaly := false
		for _, anomaly := range anomalyList.Anomalies {
			if anomaly.Kind == "issue-unrecorded" && strings.Contains(anomaly.Text, "#901") {
				dismissAnomaly = anomaly.ID
				dismissText = anomaly.Text
				foundAnomaly = true
				break
			}
		}
		if !foundAnomaly {
			t.Fatalf("reconcile.list = %+v, want issue-unrecorded for #901", anomalyList.Anomalies)
		}
		dismissDecAt = h.Clock().Now()
		var dismissed struct {
			Dismissed []int64 `json:"dismissed"`
			Gone      []int64 `json:"gone"`
		}
		dataDoJSON(t, architect, "reconcile.dismiss", map[string]any{
			"ids":    []int64{dismissAnomaly},
			"reason": "Known issue for 015",
		}, &dismissed)
		if !reflect.DeepEqual(dismissed.Dismissed, []int64{dismissAnomaly}) {
			t.Fatalf("reconcile.dismiss dismissed = %v, want [%d]", dismissed.Dismissed, dismissAnomaly)
		}

		now := recentEndedAt.Add(24 * time.Hour)
		delta := now.Sub(h.Clock().Now())
		if delta <= 0 {
			t.Fatalf("clock %s is not before target %s", h.Clock().Now(), now)
		}
		dataAdvance(t, h, delta)

		resp := dataGetDashboard(t, h.URL(), dataApp)
		dataRequireTime(t, "final now", resp.Now, now)
		if now.Sub(oldFinishedAt) < 8*24*time.Hour {
			t.Fatalf("old unit ended at %s, only %s before %s; want at least 8 days", oldFinishedAt, now.Sub(oldFinishedAt), now)
		}
		if now.Sub(recentEndedAt) != 24*time.Hour {
			t.Fatalf("recent unit ended at %s, %s before %s; want 24h", recentEndedAt, now.Sub(recentEndedAt), now)
		}
		if _, found := dataFindFinished(t, resp.Finished, oldFinishedID); found {
			t.Fatalf("finished includes 8-day-old unit %d: %+v", oldFinishedID, resp.Finished)
		}
		recent, found := dataFindFinished(t, resp.Finished, recentID)
		if !found {
			t.Fatalf("finished = %+v, want yesterday unit %d", resp.Finished, recentID)
		}
		if recent.Project != dataApp || recent.Item.Kind != "unit" ||
			recent.Item.Title != "yesterday finished unit 014" || recent.Item.Status != "Landed" {
			t.Fatalf("finished recent = %+v, want landed unit %d", recent, recentID)
		}
		dataRequireTime(t, "recent ended_at", recent.EndedAt, recentEndedAt)
		if len(resp.Finished) != 1 {
			t.Fatalf("finished = %+v, want only yesterday unit", resp.Finished)
		}

		if len(resp.Decisions) != 2 {
			t.Fatalf("decisions = %+v, want session decision and dismiss decision", resp.Decisions)
		}
		dismissDecID := resp.Decisions[0].ID
		if dismissDecID == sessionDecID {
			t.Fatalf("decision order = %+v, want dismiss decision before session decision", resp.Decisions)
		}
		dismissDec := resp.Decisions[0]
		wantQuestion := fmt.Sprintf("anomaly %d: %s", dismissAnomaly, dismissText)
		if dismissDec.Project != dataApp || dismissDec.Source != "session" ||
			dismissDec.Question != wantQuestion ||
			!reflect.DeepEqual(dismissDec.Options, []string{"Handle", "Do not handle"}) ||
			dismissDec.Choice != "Do not handle" ||
			dismissDec.Reason != "Known issue for 015" ||
			dismissDec.Undo != "No undo is needed after correcting it" ||
			dismissDec.By != "architect-a" || dismissDec.CorrectedAt != nil || dismissDec.Item != nil ||
			dismissDec.Category != "anomaly_dismissal" ||
			!reflect.DeepEqual(dismissDec.DismissAnomalyIDs, []int64{dismissAnomaly}) {
			t.Fatalf("dismiss decision = %+v, want question %q, category anomaly_dismissal, anomalies [%d] and service known fields",
				dismissDec, wantQuestion, dismissAnomaly)
		}
		dataRequireTime(t, "dismiss decision at", dismissDec.At, dismissDecAt)
		for _, window := range []struct {
			name string
			data dataAnomalyWindow
		}{
			{"7d", resp.AnomalySummary.Windows.Days7},
			{"30d", resp.AnomalySummary.Windows.Days30},
		} {
			if len(window.data.TopDismissReasons) != 1 {
				t.Fatalf("%s top dismiss reasons = %+v, want one Known issue reason", window.name, window.data.TopDismissReasons)
			}
			reason := window.data.TopDismissReasons[0]
			if reason.Reason != "Known issue for 015" || reason.Dismissed != 1 ||
				!reflect.DeepEqual(reason.Kinds, []string{"issue-unrecorded"}) {
				t.Fatalf("%s top dismiss reason = %+v, want Known issue for 015 with one issue-unrecorded dismissal", window.name, reason)
			}
			if len(window.data.ByKind) == 0 {
				t.Fatalf("%s by kind = %+v, want dismissed issue-unrecorded", window.name, window.data.ByKind)
			}
		}
		if len(resp.AnomalySummary.ImprovementSignals) != 0 {
			t.Fatalf("improvement signals = %+v, want none for one dismissal", resp.AnomalySummary.ImprovementSignals)
		}

		dec := dataFindDecision(t, resp.Decisions, sessionDecID)
		if dec.Project != dataApp || dec.Source != "session" ||
			dec.Question != "Which dashboard decision option 015?" ||
			!reflect.DeepEqual(dec.Options, []string{"Option A", "Option B"}) ||
			dec.Choice != "Option A" || dec.Reason != "Reason for 015" ||
			dec.Undo != "Undo 015" || dec.By != "architect-a" || dec.CorrectedAt != nil ||
			dec.Category != "agent" || dec.DismissAnomalyIDs == nil || len(dec.DismissAnomalyIDs) != 0 {
			t.Fatalf("session decision = %+v, want recorded fields, category agent and empty dismiss_anomaly_ids", dec)
		}
		dataRequireTime(t, "session decision at", dec.At, sessionDecAt)
		if dec.Item == nil || dec.Item.ID != appRootID || dec.Item.Kind != "unit" ||
			dec.Item.Title != "app root unit 002" || dec.Item.Status != "In progress" {
			t.Fatalf("session decision item = %+v, want unit %d", dec.Item, appRootID)
		}

		userDecAt := h.Clock().Now()
		userDecID := dataDecide(t, architect, map[string]any{
			"item":     strconv.FormatInt(appRootID, 10),
			"source":   "user",
			"question": "Which dashboard decision option 019?",
			"choice":   "Option A",
		})
		resp = dataGetDashboard(t, h.URL(), dataApp)
		userDec := dataFindDecision(t, resp.Decisions, userDecID)
		if userDec.Project != dataApp || userDec.Source != "user" ||
			userDec.Question != "Which dashboard decision option 019?" ||
			userDec.Options == nil || len(userDec.Options) != 0 ||
			userDec.Choice != "Option A" || userDec.Reason != "" ||
			userDec.Undo != "" || userDec.By != "architect-a" || userDec.CorrectedAt != nil ||
			userDec.Category != "user" || userDec.DismissAnomalyIDs == nil || len(userDec.DismissAnomalyIDs) != 0 {
			t.Fatalf("user decision = %+v, want source user, category user and empty options, reason, undo and dismiss_anomaly_ids", userDec)
		}
		dataRequireTime(t, "user decision at", userDec.At, userDecAt)
		if userDec.Item == nil || userDec.Item.ID != appRootID || userDec.Item.Kind != "unit" {
			t.Fatalf("user decision item = %+v, want unit %d", userDec.Item, appRootID)
		}

		dataAdvance(t, h, 2*time.Minute)
		correctedAt := h.Clock().Now()
		dataDoJSON(t, architect, "ledger.correct", map[string]any{
			"decision": userDecID,
			"why":      "The recorded choice was wrong",
			"choice":   "Option B",
		}, nil)
		resp = dataGetDashboard(t, h.URL(), dataApp)
		correctedDec := dataFindDecision(t, resp.Decisions, userDecID)
		if correctedDec.Project != dataApp || correctedDec.Source != "user" ||
			correctedDec.Choice != "Option B" || correctedDec.By != "architect-a" ||
			correctedDec.Options == nil || len(correctedDec.Options) != 0 ||
			correctedDec.Reason != "" || correctedDec.Undo != "" ||
			correctedDec.Category != "user" || correctedDec.DismissAnomalyIDs == nil || len(correctedDec.DismissAnomalyIDs) != 0 {
			t.Fatalf("corrected user decision = %+v, want source user, category user and corrected choice", correctedDec)
		}
		if correctedDec.CorrectedAt == nil {
			t.Fatalf("corrected user decision = %+v, want corrected_at set", correctedDec)
		}
		dataRequireTime(t, "user decision corrected_at", *correctedDec.CorrectedAt, correctedAt)
	})
}

// TestDataNoProjects checks that a fresh service without projects returns
// empty sections and a zero anomaly summary with empty arrays.
func TestDataNoProjects(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = time.Hour
		c.Reconcile.Interval = time.Hour
	}))
	h.Start()
	h.Settle()

	resp := dataGetDashboard(t, h.URL(), "")
	if len(resp.Projects) != 0 || len(resp.Waiting) != 0 || len(resp.Active.Tasks) != 0 ||
		len(resp.Active.Units) != 0 || len(resp.Anomalies) != 0 || len(resp.Stats) != 0 ||
		len(resp.Finished) != 0 || len(resp.Decisions) != 0 || len(resp.Sessions) != 0 ||
		len(resp.ShelvedChanges) != 0 {
		t.Fatalf("no-project dashboard = %+v, want every section empty", resp)
	}
	if resp.Projects == nil || resp.Waiting == nil || resp.Anomalies == nil ||
		resp.Stats == nil || resp.Finished == nil || resp.Decisions == nil || resp.Sessions == nil ||
		resp.ShelvedChanges == nil {
		t.Fatalf("no-project dashboard has null lists: %+v", resp)
	}
	emptyWindow := dataAnomalyWindow{
		ByKind:            []dataAnomalyKindSummary{},
		TopDismissReasons: []dataAnomalyReasonSummary{},
	}
	wantSummary := dataAnomalySummary{
		Windows:            dataAnomalyWindows{Days1: emptyWindow, Days7: emptyWindow, Days30: emptyWindow},
		ImprovementSignals: []dataAnomalyImprovementSignal{},
		ActiveDetails:      []dataAnomalyActiveDetail{},
	}
	if !reflect.DeepEqual(resp.AnomalySummary, wantSummary) {
		t.Fatalf("no-project anomaly summary = %+v, want %+v", resp.AnomalySummary, wantSummary)
	}
}

// TestDataStats checks REQ-dashboard-013 with thirty-day values, trends, and cutoff.
func TestDataStats(t *testing.T) {
	h := testkit.NewHarness(t)
	h.Start()
	h.Register(dataApp)
	h.Settle()

	architect := h.Session(dataApp, "architect-stats")
	engineer := h.Session(dataApp, "engineer-stats")
	_ = h.Session("", "no-project-stats")
	start := h.Clock().Now()

	oldUnit := dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "old stats unit"})
	dataRecord(t, architect, "dispatched", []int64{oldUnit}, map[string]any{"assignee": "engineer-stats"})
	dataRecord(t, engineer, "started", []int64{oldUnit}, nil)

	h.GitHub().SetRun(dataApp, fakegithub.WorkflowRun{
		ID:         101,
		Name:       "CI",
		Branch:     "main",
		HeadSHA:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Event:      "push",
		Status:     "completed",
		Conclusion: "success",
		Attempt:    1,
		CreatedAt:  start,
		StartedAt:  start,
		UpdatedAt:  start.Add(time.Hour),
		URL:        "https://github.com/example/app/actions/runs/101",
		Jobs: []fakegithub.Job{{
			Name:        "test",
			Status:      "completed",
			Conclusion:  "success",
			StartedAt:   start,
			CompletedAt: start.Add(time.Hour),
		}},
	})

	oldMetricAt := start.Add(time.Hour)
	dataAdvance(t, h, time.Hour)
	dataRecord(t, architect, "submitted", []int64{oldUnit}, map[string]any{
		"note":    "old submission",
		"metrics": []map[string]any{{"name": "tokens", "value": 500}},
	})
	dataRecord(t, architect, "returned", []int64{oldUnit}, map[string]any{"note": "old return"})
	dataRecord(t, architect, "completed", []int64{oldUnit}, map[string]any{"note": "old completion"})

	recentDayA := oldMetricAt.Add(29 * 24 * time.Hour)
	dataAdvance(t, h, recentDayA.Sub(h.Clock().Now()))

	h.GitHub().SetRun(dataApp, fakegithub.WorkflowRun{
		ID:         102,
		Name:       "CI",
		Branch:     "main",
		HeadSHA:    "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Event:      "push",
		Status:     "completed",
		Conclusion: "success",
		Attempt:    1,
		CreatedAt:  recentDayA.Add(-20 * time.Minute),
		StartedAt:  recentDayA.Add(-20 * time.Minute),
		UpdatedAt:  recentDayA,
		URL:        "https://github.com/example/app/actions/runs/102",
		Jobs: []fakegithub.Job{{
			Name:        "test",
			Status:      "completed",
			Conclusion:  "success",
			StartedAt:   recentDayA.Add(-20 * time.Minute),
			CompletedAt: recentDayA,
		}},
	})
	unitA := dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "recent stats unit A"})
	dataRecord(t, architect, "dispatched", []int64{unitA}, map[string]any{"assignee": "engineer-stats"})
	dataRecord(t, engineer, "started", []int64{unitA}, nil)
	metricAtA := recentDayA.Add(time.Minute)
	dataAdvance(t, h, time.Minute)
	dataRecord(t, architect, "submitted", []int64{unitA}, map[string]any{
		"note":    "recent A",
		"metrics": []map[string]any{{"name": "tokens", "value": 800000}},
	})
	dataRecord(t, architect, "returned", []int64{unitA}, map[string]any{"note": "returned A"})
	dataRecord(t, architect, "completed", []int64{unitA}, map[string]any{"note": "completed A"})

	recentDayB := recentDayA.Add(24 * time.Hour)
	dataAdvance(t, h, recentDayB.Sub(h.Clock().Now()))

	h.GitHub().SetRun(dataApp, fakegithub.WorkflowRun{
		ID:         103,
		Name:       "CI",
		Branch:     "main",
		HeadSHA:    "cccccccccccccccccccccccccccccccccccccccc",
		Event:      "push",
		Status:     "completed",
		Conclusion: "success",
		Attempt:    1,
		CreatedAt:  recentDayB.Add(-30 * time.Minute),
		StartedAt:  recentDayB.Add(-30 * time.Minute),
		UpdatedAt:  recentDayB,
		URL:        "https://github.com/example/app/actions/runs/103",
		Jobs: []fakegithub.Job{{
			Name:        "test",
			Status:      "completed",
			Conclusion:  "success",
			StartedAt:   recentDayB.Add(-30 * time.Minute),
			CompletedAt: recentDayB,
		}},
	})
	unitB := dataCreateItem(t, architect, map[string]any{"kind": "unit", "title": "recent stats unit B"})
	dataRecord(t, architect, "dispatched", []int64{unitB}, map[string]any{"assignee": "engineer-stats"})
	dataRecord(t, engineer, "started", []int64{unitB}, nil)
	metricAtB := recentDayB.Add(time.Minute)
	dataAdvance(t, h, time.Minute)
	dataRecord(t, architect, "submitted", []int64{unitB}, map[string]any{
		"note":    "recent B",
		"metrics": []map[string]any{{"name": "tokens", "value": 3000}},
	})
	dataRecord(t, architect, "returned", []int64{unitB}, map[string]any{"note": "returned B"})
	dataRecord(t, architect, "completed", []int64{unitB}, map[string]any{"note": "completed B"})

	finalNow := oldMetricAt.Add(31 * 24 * time.Hour)
	dataAdvance(t, h, finalNow.Sub(h.Clock().Now()))
	if !h.Clock().Now().Equal(finalNow) {
		t.Fatalf("clock = %s, want %s", h.Clock().Now(), finalNow)
	}

	oldLink := dataLinkAgent(t, architect, oldUnit, "workflow", "wf_stats_old")
	linkA := dataLinkAgent(t, architect, unitA, "workflow", "wf_stats_a")
	linkB := dataLinkAgent(t, architect, unitB, "workflow", "wf_stats_b")
	revoked := dataLinkAgent(t, architect, unitB, "agent", "a_stats_revoked")
	dataDoJSON(t, architect, "ledger.unlink_agent", map[string]any{
		"link": revoked, "reason": "revoked stats attribution",
	}, nil)
	dataSeedLinkTokens(t, h, oldLink, dataLocalDay(oldMetricAt), [4]int64{900, 0, 0, 0})
	dataSeedLinkTokens(t, h, linkA, dataLocalDay(metricAtA), [4]int64{400000, 200000, 250000, 150000})
	dataSeedLinkTokens(t, h, linkB, dataLocalDay(metricAtB), [4]int64{200000, 100000, 80000, 20000})
	dataSeedLinkTokens(t, h, revoked, dataLocalDay(metricAtB), [4]int64{50000, 0, 0, 0})
	dataSeedSplitTokens(t, h, "architect-stats", dataLocalDay(metricAtA), "overhead", [4]int64{100000, 50000, 30000, 20000})
	dataSeedSplitTokens(t, h, "architect-stats", dataLocalDay(metricAtA), "link", [4]int64{400000, 200000, 250000, 150000})
	dataSeedSplitTokens(t, h, "engineer-stats", dataLocalDay(metricAtA), "unattributed", [4]int64{40000, 10000, 5000, 5000})
	dataSeedSplitTokens(t, h, "engineer-stats", dataLocalDay(metricAtB), "overhead", [4]int64{20000, 30000, 0, 10000})
	dataSeedSplitTokens(t, h, "architect-stats", dataLocalDay(oldMetricAt), "overhead", [4]int64{900000, 0, 0, 0})
	dataSeedSplitTokens(t, h, "no-project-stats", dataLocalDay(metricAtA), "overhead", [4]int64{777777, 0, 0, 0})

	resp := dataGetDashboard(t, h.URL(), dataApp)
	dataRequireTime(t, "stats now", resp.Now, finalNow)
	if len(resp.Stats) != 1 || resp.Stats[0].Project != dataApp {
		t.Fatalf("stats = %+v, want one entry for %s", resp.Stats, dataApp)
	}
	stats := resp.Stats[0]
	if len(stats.Phases) == 0 {
		t.Fatal("stats phases = empty, want phase durations")
	}
	var startedPhase *dataPhaseStats
	for i := range stats.Phases {
		if stats.Phases[i].Kind == "unit" && stats.Phases[i].From == "started" {
			startedPhase = &stats.Phases[i]
			break
		}
	}
	if startedPhase == nil {
		t.Fatalf("stats phases = %+v, want unit started phase", stats.Phases)
	}
	if startedPhase.Name != "started..submitted" || startedPhase.To != "submitted" ||
		startedPhase.MedianSeconds != 60 || startedPhase.Count != 2 ||
		startedPhase.FromLabel != "In progress" {
		t.Fatalf("started phase = %+v, want started..submitted median 60, count 2 excluding 31-day-old record", *startedPhase)
	}
	phaseTrend := map[string]dataPhaseTrendPoint{}
	for _, point := range startedPhase.Trend {
		phaseTrend[point.Date] = point
	}
	for _, at := range []time.Time{metricAtA, metricAtB} {
		point, ok := phaseTrend[dataLocalDay(at)]
		if !ok || point.MedianSeconds != 60 || point.Count != 1 {
			t.Fatalf("started phase trend for %s = %+v (present %v), want median 60 count 1", dataLocalDay(at), point, ok)
		}
	}
	if len(startedPhase.Trend) != 2 {
		t.Fatalf("started phase trend = %+v, want two dated points", startedPhase.Trend)
	}

	if stats.Returned.Count != 2 {
		t.Fatalf("returned count = %d, want 2 excluding 31-day-old return", stats.Returned.Count)
	}
	windowDates := dataWindowDates(finalNow)
	if len(windowDates) != 30 {
		t.Fatalf("window dates = %v, want 30 local calendar days", windowDates)
	}
	if len(stats.Returned.Trend) != len(windowDates) {
		t.Fatalf("returned trend has %d dates, want %d", len(stats.Returned.Trend), len(windowDates))
	}
	returnedByDate := map[string]int{}
	for i, point := range stats.Returned.Trend {
		if point.Date != windowDates[i] {
			t.Fatalf("returned trend[%d] date = %q, want %q", i, point.Date, windowDates[i])
		}
		returnedByDate[point.Date] = point.Count
	}
	for _, at := range []time.Time{metricAtA, metricAtB} {
		if got := returnedByDate[dataLocalDay(at)]; got != 1 {
			t.Fatalf("returned trend for %s = %d, want 1", dataLocalDay(at), got)
		}
	}
	if returnedByDate[dataLocalDay(oldMetricAt)] != 0 {
		t.Fatalf("returned trend for 31-day-old date %s = %d, want 0", dataLocalDay(oldMetricAt), returnedByDate[dataLocalDay(oldMetricAt)])
	}

	if stats.CI.Count != 0 || stats.CI.MedianSeconds != nil || len(stats.CI.Trend) != 0 {
		t.Fatalf("ci stats = %+v, want no records: target branch CI is not counted and train is disabled", stats.CI)
	}

	if stats.Tokens.Sum != 1770000 || stats.Tokens.Input != 810000 || stats.Tokens.Output != 390000 ||
		stats.Tokens.CacheRead != 365000 || stats.Tokens.CacheCreation != 205000 {
		t.Fatalf("token stats = %+v, want whole sum 1770000 with categories 810000/390000/365000/205000 ignoring ledger tokens and link split rows",
			stats.Tokens)
	}
	wantAttribution := dataTokenAttribution{Attributed: 1450000, MainSessions: 260000, UnlinkedSubagents: 60000}
	if stats.Tokens.Attribution != wantAttribution {
		t.Fatalf("token attribution = %+v, want %+v", stats.Tokens.Attribution, wantAttribution)
	}
	if stats.Tokens.Attribution.Attributed+stats.Tokens.Attribution.MainSessions+stats.Tokens.Attribution.UnlinkedSubagents != stats.Tokens.Sum {
		t.Fatalf("token attribution sum does not equal token sum %d: %+v", stats.Tokens.Sum, stats.Tokens.Attribution)
	}
	if len(stats.Tokens.Trend) != len(windowDates) {
		t.Fatalf("token trend has %d dates, want %d", len(stats.Tokens.Trend), len(windowDates))
	}
	tokensByDate := map[string]dataTokenTrendPoint{}
	for i, point := range stats.Tokens.Trend {
		if point.Date != windowDates[i] {
			t.Fatalf("token trend[%d] date = %q, want %q", i, point.Date, windowDates[i])
		}
		if point.Sum != point.Input+point.Output+point.CacheRead+point.CacheCreation {
			t.Fatalf("token trend point %s = %+v, sum does not equal categories", point.Date, point)
		}
		tokensByDate[point.Date] = point
	}
	pointA := tokensByDate[dataLocalDay(metricAtA)]
	if pointA.Sum != 1260000 || pointA.Input != 540000 || pointA.Output != 260000 ||
		pointA.CacheRead != 285000 || pointA.CacheCreation != 175000 {
		t.Fatalf("token trend on %s = %+v, want 1260000 with overhead and unlinked tokens and categories 540000/260000/285000/175000",
			dataLocalDay(metricAtA), pointA)
	}
	pointB := tokensByDate[dataLocalDay(metricAtB)]
	if pointB.Sum != 510000 || pointB.Input != 270000 || pointB.Output != 130000 ||
		pointB.CacheRead != 80000 || pointB.CacheCreation != 30000 {
		t.Fatalf("token trend on %s = %+v, want 510000 including revoked link and overhead with categories 270000/130000/80000/30000",
			dataLocalDay(metricAtB), pointB)
	}
	if tokensByDate[dataLocalDay(oldMetricAt)].Sum != 0 {
		t.Fatalf("token trend for 31-day-old date %s = %+v, want 0",
			dataLocalDay(oldMetricAt), tokensByDate[dataLocalDay(oldMetricAt)])
	}

	if stats.Outcomes.UnitsLanded != 0 || stats.Outcomes.UnitsCompleted != 2 ||
		stats.Outcomes.WorkItemsCompleted != 0 || stats.Outcomes.TasksCompleted != 0 {
		t.Fatalf("outcomes = %+v, want 2 completed units excluding 31-day-old item", stats.Outcomes)
	}
	if len(stats.Outcomes.Trend) != len(windowDates) {
		t.Fatalf("outcome trend has %d dates, want %d", len(stats.Outcomes.Trend), len(windowDates))
	}
	outcomesByDate := map[string]dataOutcomeTrendPoint{}
	var outcomeSums dataOutcomeStats
	for i, point := range stats.Outcomes.Trend {
		if point.Date != windowDates[i] {
			t.Fatalf("outcome trend[%d] date = %q, want %q", i, point.Date, windowDates[i])
		}
		outcomesByDate[point.Date] = point
		outcomeSums.UnitsLanded += point.UnitsLanded
		outcomeSums.UnitsCompleted += point.UnitsCompleted
		outcomeSums.WorkItemsCompleted += point.WorkItemsCompleted
		outcomeSums.TasksCompleted += point.TasksCompleted
	}
	for _, at := range []time.Time{metricAtA, metricAtB} {
		point, ok := outcomesByDate[dataLocalDay(at)]
		if !ok || point.UnitsLanded != 0 || point.UnitsCompleted != 1 ||
			point.WorkItemsCompleted != 0 || point.TasksCompleted != 0 {
			t.Fatalf("outcome trend for %s = %+v (present %v), want one completed unit", dataLocalDay(at), point, ok)
		}
	}
	if outcomesByDate[dataLocalDay(oldMetricAt)].UnitsCompleted != 0 {
		t.Fatalf("outcome trend for 31-day-old date %s = %+v, want zero",
			dataLocalDay(oldMetricAt), outcomesByDate[dataLocalDay(oldMetricAt)])
	}
	if outcomeSums.UnitsLanded != stats.Outcomes.UnitsLanded ||
		outcomeSums.UnitsCompleted != stats.Outcomes.UnitsCompleted ||
		outcomeSums.WorkItemsCompleted != stats.Outcomes.WorkItemsCompleted ||
		outcomeSums.TasksCompleted != stats.Outcomes.TasksCompleted {
		t.Fatalf("outcome trend sums = %+v, want totals %+v", outcomeSums, stats.Outcomes)
	}

	day, week := stats.Windows.Day, stats.Windows.Week
	if dates := dataWindowDatesOf(finalNow, 1); len(day.Returned.Trend) != 1 || day.Returned.Trend[0].Date != dates[0] ||
		len(day.Tokens.Trend) != 1 || len(day.Outcomes.Trend) != 1 {
		t.Fatalf("1d windows trends = %d/%d/%d points, want one date %v",
			len(day.Returned.Trend), len(day.Tokens.Trend), len(day.Outcomes.Trend), dates)
	}
	if day.Returned.Count != 0 || day.Tokens.Sum != 0 || day.Tokens.Attribution != (dataTokenAttribution{}) ||
		day.Outcomes.UnitsCompleted != 0 || len(day.Phases) != 0 {
		t.Fatalf("1d window = %+v, want nothing: the recent records are one and two days old", day)
	}
	weekDates := dataWindowDatesOf(finalNow, 7)
	if len(week.Returned.Trend) != 7 || len(week.Tokens.Trend) != 7 || len(week.Outcomes.Trend) != 7 {
		t.Fatalf("7d window trends = %d/%d/%d points, want 7 each",
			len(week.Returned.Trend), len(week.Tokens.Trend), len(week.Outcomes.Trend))
	}
	for i, point := range week.Returned.Trend {
		if point.Date != weekDates[i] {
			t.Fatalf("7d returned trend[%d] date = %q, want %q", i, point.Date, weekDates[i])
		}
	}
	if week.Returned.Count != 2 || week.Tokens.Sum != 1770000 || week.Tokens.Attribution != wantAttribution ||
		week.Outcomes.UnitsCompleted != 2 || len(week.Phases) == 0 || week.Phases[0].Count != 2 {
		t.Fatalf("7d window = %+v, want the same two recent units, 1770000 tokens and attribution %+v as the 30 day window",
			week, wantAttribution)
	}
}

// TestDataAnomalies checks REQ-dashboard-012 anomaly order with text and age and
// REQ-operations-019 outage visibility while no session runs without disturbing
// other sections.
func TestDataAnomalies(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 5 * time.Minute
		c.Reconcile.Interval = 10 * time.Minute
	}))
	h.Start()
	h.Register(dataApp)
	h.Settle()

	start := h.Clock().Now()
	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")

	var created dataCreateOutput
	dataDoJSON(t, architect, "ledger.create", map[string]any{
		"reason": "track the active outage unit",
		"items":  []map[string]any{{"kind": "unit", "title": "active outage unit"}},
	}, &created)
	activeUnit := created.Items[0].ID
	dataCreateItem(t, architect, map[string]any{
		"kind":   "work-item",
		"title":  "active outage work item",
		"parent": strconv.FormatInt(activeUnit, 10),
	})
	dataRecord(t, architect, "dispatched", []int64{activeUnit}, map[string]any{
		"assignee": "engineer-1",
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 0},
			{"name": "plan-review-lines", "value": 0},
			{"name": "plan-files", "value": 0},
		},
	})
	dataRecord(t, engineer, "started", []int64{activeUnit}, nil)
	dataRaise(t, architect, map[string]any{
		"item":           strconv.FormatInt(activeUnit, 10),
		"kind":           "decision",
		"question":       "Outage pending question?",
		"context":        "Outage pending context",
		"options":        []string{"Yes", "No"},
		"recommendation": "Yes",
	})
	dataDecide(t, architect, map[string]any{
		"item":     strconv.FormatInt(activeUnit, 10),
		"question": "Outage dashboard decision?",
		"options":  []string{"A", "B"},
		"choice":   "A",
		"reason":   "Because A",
		"undo":     "Undo A",
	})
	h.Settle()

	firstIssue := fakegithub.Issue{Number: 101, Title: "First unrecorded issue", State: "open"}
	secondIssue := fakegithub.Issue{Number: 102, Title: "Second unrecorded issue", State: "open"}
	h.GitHub().SetIssue(dataApp, firstIssue)
	h.Elapse(10 * time.Minute)
	h.Elapse(30 * time.Minute)

	firstWatchAt := start.Add(10 * time.Minute)
	firstRaisedAt := start.Add(40 * time.Minute)
	resp := dataGetDashboard(t, h.URL(), "")
	dataRequireTime(t, "now after first anomaly", resp.Now, firstRaisedAt)
	if len(resp.Anomalies) != 1 {
		t.Fatalf("anomalies = %+v, want only first issue anomaly", resp.Anomalies)
	}
	first := resp.Anomalies[0]
	if first.Project != dataApp || first.Kind != "issue-unrecorded" || first.Item != nil ||
		!strings.Contains(first.Text, "example/app#101") || !strings.Contains(first.Text, firstIssue.Title) {
		t.Fatalf("first anomaly = %+v, want issue-unrecorded for #101", first)
	}
	dataRequireTime(t, "first anomaly since", first.Since, firstWatchAt)
	if got := resp.Now.Sub(first.Since); got != 30*time.Minute {
		t.Fatalf("first anomaly age = %s, want 30m", got)
	}

	h.GitHub().SetIssue(dataApp, secondIssue)
	h.Elapse(5 * time.Minute)
	h.Elapse(5 * time.Minute)
	h.Elapse(30 * time.Minute)
	secondRaisedAt := start.Add(80 * time.Minute)
	secondWatchAt := start.Add(50 * time.Minute)

	resp = dataGetDashboard(t, h.URL(), "")
	dataRequireTime(t, "now after second anomaly", resp.Now, secondRaisedAt)
	if len(resp.Anomalies) != 2 {
		t.Fatalf("anomalies = %+v, want two issue anomalies", resp.Anomalies)
	}
	if resp.Anomalies[0].ID != first.ID {
		t.Fatalf("anomaly order = %+v, want first anomaly %d first", resp.Anomalies, first.ID)
	}
	second := resp.Anomalies[1]
	if second.Project != dataApp || second.Kind != "issue-unrecorded" || second.Item != nil ||
		!strings.Contains(second.Text, "example/app#102") || !strings.Contains(second.Text, secondIssue.Title) {
		t.Fatalf("second anomaly = %+v, want issue-unrecorded for #102", second)
	}
	dataRequireTime(t, "second anomaly since", second.Since, secondWatchAt)
	if got := resp.Now.Sub(first.Since); got != 70*time.Minute {
		t.Fatalf("first anomaly age at second check = %s, want 70m", got)
	}
	if got := resp.Now.Sub(second.Since); got != 30*time.Minute {
		t.Fatalf("second anomaly age = %s, want 30m", got)
	}
	if !first.Since.Before(second.Since) {
		t.Fatalf("anomaly since order = %s and %s, want first earlier", first.Since, second.Since)
	}

	architect.Exit()
	engineer.Exit()
	beforeOutage := dataGetDashboard(t, h.URL(), "")

	h.GitHub().Fail(fakegithub.Fault{Kind: "auth"})
	h.Elapse(25 * time.Minute)

	afterOutage := dataGetDashboard(t, h.URL(), "")
	if len(afterOutage.Anomalies) != 3 {
		t.Fatalf("anomalies during outage = %+v, want two issue anomalies and external-unreadable", afterOutage.Anomalies)
	}
	var outage *dataAnomalyEntry
	for i := range afterOutage.Anomalies {
		if afterOutage.Anomalies[i].Kind == "external-unreadable" {
			outage = &afterOutage.Anomalies[i]
		}
	}
	if outage == nil {
		t.Fatalf("anomalies during outage = %+v, want external-unreadable entry", afterOutage.Anomalies)
	}
	if outage.Project != dataApp || outage.Item != nil || !strings.Contains(outage.Text, "cannot read GitHub") {
		t.Fatalf("outage anomaly = %+v, want GitHub unreadable text", *outage)
	}
	if !outage.Since.After(secondRaisedAt) || outage.Since.After(afterOutage.Now) {
		t.Fatalf("outage since = %s, want after %s and not after %s", outage.Since, secondRaisedAt, afterOutage.Now)
	}
	if afterOutage.Anomalies[2].Kind != "external-unreadable" {
		t.Fatalf("anomalies during outage = %+v, want external-unreadable last", afterOutage.Anomalies)
	}

	if !reflect.DeepEqual(afterOutage.Projects, beforeOutage.Projects) {
		t.Fatalf("projects during outage = %v, want %v", afterOutage.Projects, beforeOutage.Projects)
	}
	if !reflect.DeepEqual(afterOutage.Waiting, beforeOutage.Waiting) {
		t.Fatalf("waiting during outage = %+v, want unchanged %+v", afterOutage.Waiting, beforeOutage.Waiting)
	}
	if !reflect.DeepEqual(afterOutage.Active, beforeOutage.Active) {
		t.Fatalf("active during outage = %+v, want unchanged %+v", afterOutage.Active, beforeOutage.Active)
	}
	if !reflect.DeepEqual(afterOutage.Finished, beforeOutage.Finished) {
		t.Fatalf("finished during outage = %+v, want unchanged %+v", afterOutage.Finished, beforeOutage.Finished)
	}
	if !reflect.DeepEqual(afterOutage.Decisions, beforeOutage.Decisions) {
		t.Fatalf("decisions during outage = %+v, want unchanged %+v", afterOutage.Decisions, beforeOutage.Decisions)
	}
	withoutUnread := func(entries []dataSessionEntry) []dataSessionEntry {
		out := make([]dataSessionEntry, len(entries))
		for i, entry := range entries {
			entry.Unread = 0
			entry.OldestUnreadAt = nil
			entry.OldestUnofferedAt = nil
			out[i] = entry
		}
		return out
	}
	if !reflect.DeepEqual(withoutUnread(afterOutage.Sessions), withoutUnread(beforeOutage.Sessions)) {
		t.Fatalf("sessions during outage = %+v, want unchanged non-notification session data from %+v",
			afterOutage.Sessions, beforeOutage.Sessions)
	}
	beforeArchitect := dataFindSession(t, beforeOutage.Sessions, "architect-a")
	afterArchitect := dataFindSession(t, afterOutage.Sessions, "architect-a")
	if beforeArchitect.Unread != 2 || afterArchitect.Unread != 3 {
		t.Fatalf("architect-a unread during outage = %d (before %d), want 3 (before 2)",
			afterArchitect.Unread, beforeArchitect.Unread)
	}
	unreadRequireTime(t, "architect-a oldest_unread_at during outage", afterArchitect.OldestUnreadAt, beforeArchitect.OldestUnreadAt)
	unreadRequireTime(t, "architect-a oldest_unoffered_at during outage", afterArchitect.OldestUnofferedAt, beforeArchitect.OldestUnofferedAt)
	beforeEngineer := dataFindSession(t, beforeOutage.Sessions, "engineer-1")
	afterEngineer := dataFindSession(t, afterOutage.Sessions, "engineer-1")
	if beforeEngineer.Unread != 0 || afterEngineer.Unread != 0 {
		t.Fatalf("engineer-1 unread during outage = %d (before %d), want 0 (before 0)",
			afterEngineer.Unread, beforeEngineer.Unread)
	}
	unreadRequireTime(t, "engineer-1 oldest_unread_at during outage", afterEngineer.OldestUnreadAt, beforeEngineer.OldestUnreadAt)
	unreadRequireTime(t, "engineer-1 oldest_unoffered_at during outage", afterEngineer.OldestUnofferedAt, beforeEngineer.OldestUnofferedAt)
	if len(afterOutage.Stats) != 1 || len(beforeOutage.Stats) != 1 ||
		afterOutage.Stats[0].Project != beforeOutage.Stats[0].Project ||
		afterOutage.Stats[0].Returned.Count != beforeOutage.Stats[0].Returned.Count ||
		afterOutage.Stats[0].Tokens.Sum != beforeOutage.Stats[0].Tokens.Sum ||
		!reflect.DeepEqual(afterOutage.Stats[0].Phases, beforeOutage.Stats[0].Phases) ||
		afterOutage.Stats[0].CI.Count != beforeOutage.Stats[0].CI.Count ||
		!reflect.DeepEqual(afterOutage.Stats[0].CI.MedianSeconds, beforeOutage.Stats[0].CI.MedianSeconds) ||
		!reflect.DeepEqual(afterOutage.Stats[0].CI.Trend, beforeOutage.Stats[0].CI.Trend) ||
		len(afterOutage.Stats[0].Returned.Trend) != len(beforeOutage.Stats[0].Returned.Trend) ||
		len(afterOutage.Stats[0].Tokens.Trend) != len(beforeOutage.Stats[0].Tokens.Trend) {
		t.Fatalf("stats during outage = %+v, want unchanged values from %+v", afterOutage.Stats, beforeOutage.Stats)
	}
	for _, point := range afterOutage.Stats[0].Returned.Trend {
		if point.Count != 0 {
			t.Fatalf("returned trend during outage = %+v, want zeros", afterOutage.Stats[0].Returned.Trend)
		}
	}
	for _, point := range afterOutage.Stats[0].Tokens.Trend {
		if point.Sum != 0 {
			t.Fatalf("token trend during outage = %+v, want zeros", afterOutage.Stats[0].Tokens.Trend)
		}
	}
}

// TestDataReconcileAnomalyLifetime checks REQ-reconcile-040 (an anomaly whose
// recipient exited stays after a day in the list and Dashboard) and
// REQ-operations-021 (the outage anomaly and cleared anomalies leave Dashboard
// after recovery while a missed issue is raised).
func TestDataReconcileAnomalyLifetime(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.Reconcile.Grace = 0
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Repo(dataApp)
	h.GitHub().SetIssue(dataApp, fakegithub.Issue{Number: 101, Title: "Unhandled issue 040", State: "open"})
	h.GitHub().SetIssue(dataApp, fakegithub.Issue{Number: 102, Title: "Resolved issue 021", State: "open"})
	h.Start()
	h.Register(dataApp)
	h.Settle()

	engineer := h.Session(dataApp, "engineer-1")
	architect := h.Session(dataApp, "architect-a")
	dataCreateItem(t, architect, map[string]any{"kind": "task", "title": "anomaly recipient anchor"})

	findListedIssue := func(entries []dataListedAnomaly, number string) (dataListedAnomaly, bool) {
		for _, anomaly := range entries {
			if anomaly.Kind == "issue-unrecorded" && strings.Contains(anomaly.Text, "#"+number) {
				return anomaly, true
			}
		}
		return dataListedAnomaly{}, false
	}
	findDashIssue := func(entries []dataAnomalyEntry, number string) (dataAnomalyEntry, bool) {
		for _, anomaly := range entries {
			if anomaly.Kind == "issue-unrecorded" && strings.Contains(anomaly.Text, "#"+number) {
				return anomaly, true
			}
		}
		return dataAnomalyEntry{}, false
	}
	containsString := func(values []string, want string) bool {
		for _, value := range values {
			if value == want {
				return true
			}
		}
		return false
	}
	hasDashOutage := func(entries []dataAnomalyEntry) bool {
		for _, anomaly := range entries {
			if anomaly.Kind == "external-unreadable" {
				return true
			}
		}
		return false
	}
	waitDash := func(desc string, ok func(dataDashboard) bool) dataDashboard {
		t.Helper()
		var dash dataDashboard
		for attempt := 0; attempt < 7; attempt++ {
			dash = dataGetDashboard(t, h.URL(), "")
			if ok(dash) {
				return dash
			}
			h.Elapse(24 * time.Hour)
		}
		t.Fatalf("%s did not happen: dashboard anomalies = %+v", desc, dash.Anomalies)
		return dash
	}

	firstDash := waitDash("both issue anomalies raised", func(dash dataDashboard) bool {
		_, ok101 := findDashIssue(dash.Anomalies, "101")
		_, ok102 := findDashIssue(dash.Anomalies, "102")
		return ok101 && ok102
	})
	issue101, _ := findDashIssue(firstDash.Anomalies, "101")
	issue102, _ := findDashIssue(firstDash.Anomalies, "102")
	if issue101.ID == 0 || issue102.ID == 0 || issue101.Project != dataApp || issue102.Project != dataApp {
		t.Fatalf("initial dashboard anomalies = %+v, want app issues #101 and #102", firstDash.Anomalies)
	}
	if !containsString(issue101.Recipients, "architect-a") {
		t.Fatalf("initial issue #101 recipients = %v, want architect-a", issue101.Recipients)
	}

	dataCreateItem(t, engineer, map[string]any{"kind": "task", "title": "recorded issue 102", "issue": 102})
	architect.Exit()
	dayStart := h.Clock().Now()
	h.Elapse(24 * time.Hour)
	if got := h.Clock().Now(); !got.Equal(dayStart.Add(24 * time.Hour)) {
		t.Fatalf("clock after day = %s, want %s", got, dayStart.Add(24*time.Hour))
	}
	dashDay := dataGetDashboard(t, h.URL(), "")
	listedDay := dataListAnomalies(t, engineer)
	keptDash, ok := findDashIssue(dashDay.Anomalies, "101")
	if !ok || keptDash.ID != issue101.ID {
		t.Fatalf("dashboard after a day = %+v, want issue #101 anomaly %d", dashDay.Anomalies, issue101.ID)
	}
	if !containsString(keptDash.Recipients, "architect-a") {
		t.Fatalf("issue #101 recipients after recipient exit = %v, want architect-a", keptDash.Recipients)
	}
	keptList, ok := findListedIssue(listedDay, "101")
	if !ok || keptList.ID != issue101.ID {
		t.Fatalf("reconcile.list after a day = %+v, want issue #101 anomaly %d", listedDay, issue101.ID)
	}
	if _, found := findDashIssue(dashDay.Anomalies, "102"); found {
		t.Fatalf("dashboard after a day has cleared issue #102: %+v", dashDay.Anomalies)
	}
	for _, anomaly := range dashDay.Anomalies {
		if anomaly.ID == issue102.ID {
			t.Fatalf("dashboard after a day has cleared anomaly %d: %+v", issue102.ID, dashDay.Anomalies)
		}
	}
	for _, anomaly := range listedDay {
		if anomaly.ID == issue102.ID {
			t.Fatalf("reconcile.list after a day has cleared anomaly %d: %+v", issue102.ID, listedDay)
		}
	}

	h.GitHub().Fail(fakegithub.Fault{Kind: "auth"})
	h.GitHub().SetIssue(dataApp, fakegithub.Issue{Number: 103, Title: "Missed during outage 021", State: "open"})
	dashOutage := waitDash("external-unreadable raised", func(dash dataDashboard) bool {
		_, has103 := findDashIssue(dash.Anomalies, "103")
		return hasDashOutage(dash.Anomalies) && !has103
	})
	listedOutage := dataListAnomalies(t, engineer)
	var outageID int64
	dashOutageID := int64(0)
	for _, anomaly := range dashOutage.Anomalies {
		if anomaly.Kind == "external-unreadable" {
			dashOutageID = anomaly.ID
		}
	}
	for _, anomaly := range listedOutage {
		if anomaly.Kind == "external-unreadable" {
			outageID = anomaly.ID
		}
	}
	if dashOutageID == 0 || dashOutageID != outageID {
		t.Fatalf("outage anomalies: dashboard=%+v reconcile.list=%+v, want matching external-unreadable", dashOutage.Anomalies, listedOutage)
	}
	if _, found := findListedIssue(listedOutage, "103"); found {
		t.Fatalf("reconcile.list during outage includes unreadable issue #103: %+v", listedOutage)
	}

	h.GitHub().Fail(fakegithub.Fault{})
	recoveredDash := waitDash("outage cleared and missed issue raised", func(dash dataDashboard) bool {
		if hasDashOutage(dash.Anomalies) {
			return false
		}
		for _, anomaly := range dash.Anomalies {
			if anomaly.ID == outageID || anomaly.ID == issue102.ID {
				return false
			}
		}
		_, ok101 := findDashIssue(dash.Anomalies, "101")
		_, ok103 := findDashIssue(dash.Anomalies, "103")
		return ok101 && ok103
	})
	recoveredList := dataListAnomalies(t, engineer)
	for _, anomaly := range recoveredDash.Anomalies {
		if anomaly.Kind == "external-unreadable" || anomaly.ID == outageID {
			t.Fatalf("dashboard after recovery still has outage anomaly %d: %+v", outageID, recoveredDash.Anomalies)
		}
		if anomaly.ID == issue102.ID {
			t.Fatalf("dashboard after recovery still has cleared anomaly %d: %+v", issue102.ID, recoveredDash.Anomalies)
		}
	}
	for _, anomaly := range recoveredList {
		if anomaly.Kind == "external-unreadable" || anomaly.ID == outageID {
			t.Fatalf("reconcile.list after recovery still has outage anomaly %d: %+v", outageID, recoveredList)
		}
		if anomaly.ID == issue102.ID {
			t.Fatalf("reconcile.list after recovery still has cleared anomaly %d: %+v", issue102.ID, recoveredList)
		}
	}
	recovered101, ok := findListedIssue(recoveredList, "101")
	if !ok || recovered101.ID != issue101.ID {
		t.Fatalf("reconcile.list after recovery = %+v, want issue #101 anomaly %d", recoveredList, issue101.ID)
	}
	raised103, ok := findListedIssue(recoveredList, "103")
	if !ok || raised103.ID == 0 {
		t.Fatalf("reconcile.list after recovery = %+v, want issue #103 anomaly", recoveredList)
	}
	dash103, ok := findDashIssue(recoveredDash.Anomalies, "103")
	if !ok || dash103.ID != raised103.ID {
		t.Fatalf("dashboard after recovery = %+v, want issue #103 anomaly %d", recoveredDash.Anomalies, raised103.ID)
	}
}
