package train

import (
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func modelColumns(row any) []string {
	typ := reflect.TypeOf(row)
	columns := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		tag := field.Tag.Get("gorm")
		for _, part := range strings.Split(tag, ";") {
			if strings.HasPrefix(part, "column:") {
				columns = append(columns, strings.TrimPrefix(part, "column:"))
				break
			}
		}
	}
	sort.Strings(columns)
	return columns
}

func modelRepoTag(t *testing.T, row any) string {
	t.Helper()
	typ := reflect.TypeOf(row)
	field, ok := typ.FieldByName("Repo")
	if !ok {
		t.Fatalf("%T has no Repo field", row)
	}
	if field.Type != reflect.TypeOf("") {
		t.Fatalf("%T.Repo type = %v, want string", row, field.Type)
	}
	for _, part := range strings.Split(field.Tag.Get("gorm"), ";") {
		if strings.HasPrefix(part, "column:") {
			return strings.TrimPrefix(part, "column:")
		}
	}
	t.Fatalf("%T.Repo has no gorm column tag", row)
	return ""
}

// TestModelsTableNamesRepoAndColumns checks every row struct's table name, repo field and column tags.
func TestModelsTableNamesRepoAndColumns(t *testing.T) {
	cases := []struct {
		row     any
		table   string
		columns []string
	}{
		{
			row:   targetRow{},
			table: "train_targets",
			columns: []string{
				"repo", "target", "target_head", "next_base", "last_landed_head", "last_cursor",
				"cleaned_event_id", "observed_at", "invalid_at", "broken_at", "broken_head", "broken_detail",
				"broken_last_passed", "fix_segment_id", "paused", "paused_since", "paused_reason", "updated",
				"at_capacity",
			},
		},
		{
			row:   segmentRow{},
			table: "train_segments",
			columns: []string{
				"id", "repo", "target", "branch", "kind", "base", "head", "tag", "requested_by",
				"state", "check_pr", "accepted_at", "ended", "why", "accepted_failure",
				"accept_reason", "failed_at", "diff_files", "check_wait_count", "check_wait_names",
				"session_id", "void_reason", "void_reason_detail", "voided_at",
			},
		},
		{
			row:   runRow{},
			table: "train_runs",
			columns: []string{
				"id", "repo", "segment_id", "github_run_id", "run_attempt", "url", "started", "ended",
				"verdict", "demand_json", "conclusion", "failed_jobs", "failed_tests",
			},
		},
		{
			row:   actionRow{},
			table: "train_actions",
			columns: []string{
				"id", "repo", "target", "kind", "intent", "result", "status", "created", "finished",
			},
		},
		{
			row:   eventRow{},
			table: "train_events",
			columns: []string{
				"id", "repo", "target", "at", "type", "payload",
				"segment_branch", "segment_head", "segment_session_id", "actor_session_id",
				"window_session_id",
			},
		},
		{
			row:   submitWindowRow{},
			table: "train_submit_windows",
			columns: []string{
				"id", "repo", "target", "session_id", "tag", "requested_by", "segments",
				"submitted", "state", "end_reason", "claimed_at", "granted_at", "expires_at",
				"ended_at", "segment_id",
			},
		},
		{
			row:   checkRunRow{},
			table: "train_check_runs",
			columns: []string{
				"id", "repo", "run_id", "segment_id", "check_run_id", "name", "app_id", "conclusion", "state",
				"started", "completed",
			},
		},
		{
			row:   failureRecord{},
			table: "train_failures",
			columns: []string{
				"id", "repo", "segment_id", "run_id", "source", "check_name", "app_id", "context",
				"test", "job", "conclusion", "state", "log_url", "target_url", "evidence",
				"diff_files_json", "diff_file_count",
			},
		},
	}
	for _, tc := range cases {
		tabler, ok := tc.row.(interface{ TableName() string })
		if !ok {
			t.Errorf("%T has no TableName method", tc.row)
			continue
		}
		if got := tabler.TableName(); got != tc.table {
			t.Errorf("%T.TableName() = %q, want %q", tc.row, got, tc.table)
		}
		if got := modelRepoTag(t, tc.row); got != "repo" {
			t.Errorf("%T.Repo gorm column = %q, want repo", tc.row, got)
		}
		sort.Strings(tc.columns)
		if got := modelColumns(tc.row); !reflect.DeepEqual(got, tc.columns) {
			t.Errorf("%T columns = %v, want %v", tc.row, got, tc.columns)
		}
	}
}

// TestModelsPersistWithGorm checks that gorm inserts and reads every row struct using its train table and column tags.
func TestModelsPersistWithGorm(t *testing.T) {
	db := newStoreTestDB(t)
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	ended := at.Add(time.Hour)
	segment := segmentRow{
		Repo:        "project:1",
		Target:      "main",
		Branch:      "train/main/model",
		Kind:        "segment",
		Base:        "base",
		Head:        "head",
		RequestedBy: "tester",
		State:       "queued",
		AcceptedAt:  at,
	}
	if err := db.Create(&segment).Error; err != nil {
		t.Fatalf("creating segment row: %v", err)
	}
	if segment.ID == 0 {
		t.Fatal("creating segment row did not populate ID")
	}
	target := targetRow{Repo: "project:1", Target: "main", Updated: at}
	if err := db.Create(&target).Error; err != nil {
		t.Fatalf("creating target row: %v", err)
	}
	run := runRow{Repo: "project:1", SegmentID: segment.ID, GitHubRunID: 9001, RunAttempt: 1, Started: &at, Ended: &ended}
	if err := db.Create(&run).Error; err != nil {
		t.Fatalf("creating run row: %v", err)
	}
	check := checkRunRow{Repo: "project:1", RunID: &run.ID, SegmentID: segment.ID, CheckRunID: 7001, Name: "ci"}
	if err := db.Create(&check).Error; err != nil {
		t.Fatalf("creating check run row: %v", err)
	}
	failure := failureRecord{Repo: "project:1", SegmentID: segment.ID, RunID: &run.ID, Source: "check", CheckName: "ci"}
	if err := db.Create(&failure).Error; err != nil {
		t.Fatalf("creating failure row: %v", err)
	}
	action := actionRow{Repo: "project:1", Target: "main", Kind: actionKindLand, Intent: "{}", Status: string(actionPending), Created: at}
	if err := db.Create(&action).Error; err != nil {
		t.Fatalf("creating action row: %v", err)
	}
	windowSessionID := int64(42)
	expiresAt := at.Add(5 * time.Minute)
	window := submitWindowRow{
		Repo:        "project:1",
		Target:      "main",
		SessionID:   windowSessionID,
		Tag:         "tag-1",
		RequestedBy: "tester",
		Segments:    2,
		State:       string(submitWindowHeld),
		ClaimedAt:   at,
		GrantedAt:   &at,
		ExpiresAt:   &expiresAt,
	}
	if err := db.Create(&window).Error; err != nil {
		t.Fatalf("creating submit window row: %v", err)
	}
	if window.ID == 0 {
		t.Fatal("creating submit window row did not populate ID")
	}
	event := eventRow{Repo: "project:1", Target: "main", At: at, Type: "target_paused", Payload: "{}", WindowSessionID: &windowSessionID}
	if err := db.Create(&event).Error; err != nil {
		t.Fatalf("creating event row: %v", err)
	}

	var gotTarget targetRow
	if err := db.Where("repo = ? AND target = ?", "project:1", "main").Take(&gotTarget).Error; err != nil {
		t.Fatalf("loading target row: %v", err)
	}
	if gotTarget.Repo != "project:1" || !gotTarget.Updated.Equal(at) {
		t.Errorf("loaded target = %+v", gotTarget)
	}
	var gotSegment segmentRow
	if err := db.Where("id = ?", segment.ID).Take(&gotSegment).Error; err != nil {
		t.Fatalf("loading segment row: %v", err)
	}
	if gotSegment.Repo != "project:1" || gotSegment.CheckWaitCount != 0 {
		t.Errorf("loaded segment = %+v", gotSegment)
	}
	var gotRun runRow
	if err := db.Where("id = ?", run.ID).Take(&gotRun).Error; err != nil {
		t.Fatalf("loading run row: %v", err)
	}
	if gotRun.Repo != "project:1" || gotRun.GitHubRunID != 9001 {
		t.Errorf("loaded run = %+v", gotRun)
	}
	var gotCheck checkRunRow
	if err := db.Where("id = ?", check.ID).Take(&gotCheck).Error; err != nil {
		t.Fatalf("loading check run row: %v", err)
	}
	if gotCheck.Repo != "project:1" || gotCheck.CheckRunID != 7001 {
		t.Errorf("loaded check run = %+v", gotCheck)
	}
	var gotFailure failureRecord
	if err := db.Where("id = ?", failure.ID).Take(&gotFailure).Error; err != nil {
		t.Fatalf("loading failure row: %v", err)
	}
	if gotFailure.Repo != "project:1" || gotFailure.Source != "check" {
		t.Errorf("loaded failure = %+v", gotFailure)
	}
	var gotAction actionRow
	if err := db.Where("id = ?", action.ID).Take(&gotAction).Error; err != nil {
		t.Fatalf("loading action row: %v", err)
	}
	if gotAction.Repo != "project:1" || gotAction.Status != "pending" {
		t.Errorf("loaded action = %+v", gotAction)
	}
	var gotEvent eventRow
	if err := db.Where("id = ?", event.ID).Take(&gotEvent).Error; err != nil {
		t.Fatalf("loading event row: %v", err)
	}
	if gotEvent.Repo != "project:1" || gotEvent.Type != "target_paused" ||
		gotEvent.WindowSessionID == nil || *gotEvent.WindowSessionID != windowSessionID {
		t.Errorf("loaded event = %+v", gotEvent)
	}
	var gotWindow submitWindowRow
	if err := db.Where("id = ?", window.ID).Take(&gotWindow).Error; err != nil {
		t.Fatalf("loading submit window row: %v", err)
	}
	if gotWindow.Repo != "project:1" || gotWindow.Target != "main" || gotWindow.SessionID != windowSessionID ||
		gotWindow.Tag != "tag-1" || gotWindow.RequestedBy != "tester" || gotWindow.Segments != 2 ||
		gotWindow.Submitted != 0 || gotWindow.State != string(submitWindowHeld) ||
		gotWindow.GrantedAt == nil || !gotWindow.GrantedAt.Equal(at) ||
		gotWindow.ExpiresAt == nil || !gotWindow.ExpiresAt.Equal(expiresAt) {
		t.Errorf("loaded submit window = %+v", gotWindow)
	}
}

// TestActionConstantValues checks the shared action kinds and outcomes.
func TestActionConstantValues(t *testing.T) {
	kinds := map[string]string{
		"actionKindCreateCheckRequest": actionKindCreateCheckRequest,
		"actionKindCloseCheckRequest":  actionKindCloseCheckRequest,
		"actionKindDeleteBranch":       actionKindDeleteBranch,
		"actionKindLand":               actionKindLand,
		"actionKindCancelRun":          actionKindCancelRun,
		"actionKindRerunFailedJobs":    actionKindRerunFailedJobs,
	}
	wantKinds := map[string]string{
		"actionKindCreateCheckRequest": "create_check_request",
		"actionKindCloseCheckRequest":  "close_check_request",
		"actionKindDeleteBranch":       "delete_branch",
		"actionKindLand":               "land",
		"actionKindCancelRun":          "cancel_run",
		"actionKindRerunFailedJobs":    "rerun_failed_jobs",
	}
	if !reflect.DeepEqual(kinds, wantKinds) {
		t.Errorf("action kinds = %v, want %v", kinds, wantKinds)
	}
	outcomes := map[string]actionOutcome{
		"actionPending": actionPending,
		"actionDone":    actionDone,
		"actionFailed":  actionFailed,
	}
	wantOutcomes := map[string]actionOutcome{
		"actionPending": "pending",
		"actionDone":    "done",
		"actionFailed":  "failed",
	}
	if !reflect.DeepEqual(outcomes, wantOutcomes) {
		t.Errorf("action outcomes = %v, want %v", outcomes, wantOutcomes)
	}
}
