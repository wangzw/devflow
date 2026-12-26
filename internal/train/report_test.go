package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

var (
	reportTestNow          = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	reportTestCounter      atomic.Uint64
	reportTestRunCounter   atomic.Int64
	reportTestCheckCounter atomic.Int64
)

func reportTestClock() *eventsTestClock {
	return &eventsTestClock{now: reportTestNow, afterCh: make(chan time.Duration, 16)}
}

func newReportTestService(t *testing.T) (*Service, *gorm.DB, *eventsTestClock) {
	t.Helper()
	db := newStoreTestDB(t)
	return reportTestServiceOnDB(t, db, 7, "acme/app")
}

func reportTestServiceOnDB(t *testing.T, db *gorm.DB, id external.ProjectID, name string) (*Service, *gorm.DB, *eventsTestClock) {
	t.Helper()
	cfg, gh := eventsTestParts(nil)
	clk := reportTestClock()
	svc := eventsTestNewService(t, db, actorTestProject(id, name), cfg, gh, clk)
	return svc, db, clk
}

func reportTestNext() uint64 {
	return reportTestCounter.Add(1)
}

func reportTestTimePtr(t time.Time) *time.Time {
	u := t.UTC()
	return &u
}

func reportTestInt64Ptr(v int64) *int64 {
	return &v
}

func reportTestCreateTarget(t *testing.T, svc *Service, db *gorm.DB, target string, brokenAt *time.Time, brokenDetail string) {
	t.Helper()
	now := reportTestNow
	row := targetRow{
		Repo:           svc.repoKey(),
		Target:         target,
		TargetHead:     "target-head",
		NextBase:       "target-head",
		LastLandedHead: "target-head",
		BrokenAt:       brokenAt,
		BrokenDetail:   brokenDetail,
		ObservedAt:     &now,
		Updated:        now,
	}
	if err := svc.store.createTarget(db, row); err != nil {
		t.Fatalf("creating target %s: %v", target, err)
	}
}

func reportTestInsertSegment(t *testing.T, svc *Service, db *gorm.DB, seg segmentRow) segmentRow {
	t.Helper()
	if seg.Repo == "" {
		seg.Repo = svc.repoKey()
	}
	if seg.Target == "" {
		seg.Target = "main"
	}
	if seg.Kind == "" {
		seg.Kind = "segment"
	}
	if seg.Branch == "" {
		seg.Branch = fmt.Sprintf("train/%s/seg-%d", seg.Target, reportTestNext())
	}
	if seg.Base == "" {
		seg.Base = fmt.Sprintf("base-%d", reportTestNext())
	}
	if seg.Head == "" {
		seg.Head = fmt.Sprintf("head-%d", reportTestNext())
	}
	if seg.RequestedBy == "" {
		seg.RequestedBy = "tester"
	}
	if err := svc.store.insertSegment(db, &seg); err != nil {
		t.Fatalf("inserting segment: %v", err)
	}
	return seg
}

func reportTestInsertRun(t *testing.T, svc *Service, db *gorm.DB, run runRow) runRow {
	t.Helper()
	if run.Repo == "" {
		run.Repo = svc.repoKey()
	}
	if run.GitHubRunID == 0 {
		run.GitHubRunID = 5000 + reportTestRunCounter.Add(1)
	}
	if run.RunAttempt == 0 {
		run.RunAttempt = 1
	}
	if err := svc.store.insertRun(db, &run); err != nil {
		t.Fatalf("inserting run %d: %v", run.GitHubRunID, err)
	}
	return run
}

func reportTestCreateRun(t *testing.T, svc *Service, db *gorm.DB, segID int64, run runRow) runRow {
	t.Helper()
	run.SegmentID = segID
	return reportTestInsertRun(t, svc, db, run)
}

func reportTestInsertCheckRun(t *testing.T, svc *Service, db *gorm.DB, row checkRunRow) checkRunRow {
	t.Helper()
	if row.Repo == "" {
		row.Repo = svc.repoKey()
	}
	if row.CheckRunID == 0 {
		row.CheckRunID = 9000 + reportTestCheckCounter.Add(1)
	}
	if err := svc.store.insertCheckRun(db, &row); err != nil {
		t.Fatalf("inserting check run %d: %v", row.CheckRunID, err)
	}
	return row
}

func reportTestAppendEvents(t *testing.T, svc *Service, db *gorm.DB, target string, drafts ...EventDraft) []Event {
	t.Helper()
	events, _, err := svc.store.appendEvents(db, svc.repoKey(), target, drafts)
	if err != nil {
		t.Fatalf("appending events: %v", err)
	}
	return events
}

func reportRequireProblem(t *testing.T, err error, wantStatus int, wantCode string) *apperr.Error {
	t.Helper()
	var pe *apperr.Error
	if !errors.As(err, &pe) || pe == nil {
		t.Fatalf("error = %v, want *apperr.Error", err)
	}
	wire := apperr.Problem(pe)
	if wire.Status != wantStatus {
		t.Fatalf("problem status = %d, want %d (detail %q)", wire.Status, wantStatus, wire.Detail)
	}
	if wantType := apperr.ProblemType(apperr.Code(wantCode)); wire.Type != wantType {
		t.Fatalf("problem type = %q, want %q", wire.Type, wantType)
	}
	return pe
}

func reportFindHistogram(t *testing.T, histograms []ReportHistogram, name string, labels map[string]string) ReportHistogram {
	t.Helper()
	for _, histogram := range histograms {
		if histogram.Name == name && reflect.DeepEqual(histogram.Labels, labels) {
			return histogram
		}
	}
	t.Fatalf("histogram %q %v not found", name, labels)
	return ReportHistogram{}
}

func reportAssertHistogram(t *testing.T, histogram ReportHistogram, wantCounts []uint64, wantSum, wantP50, wantP90, wantP99 float64) {
	t.Helper()
	if !slices.Equal(histogram.Counts, wantCounts) {
		t.Fatalf("%s %v counts = %v, want %v", histogram.Name, histogram.Labels, histogram.Counts, wantCounts)
	}
	if histogram.Count != int64(wantCounts[len(wantCounts)-1]) {
		t.Fatalf("%s %v count = %d, want %d", histogram.Name, histogram.Labels, histogram.Count, wantCounts[len(wantCounts)-1])
	}
	reportAssertClose(t, histogram.Name+" sum_seconds", histogram.SumSeconds, wantSum)
	reportAssertClose(t, histogram.Name+" p50_seconds", histogram.P50Seconds, wantP50)
	reportAssertClose(t, histogram.Name+" p90_seconds", histogram.P90Seconds, wantP90)
	reportAssertClose(t, histogram.Name+" p99_seconds", histogram.P99Seconds, wantP99)
}

func reportAssertClose(t *testing.T, label string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func reportTestTableSnapshot(t *testing.T, db *gorm.DB) map[string][]string {
	t.Helper()
	tables := []string{"train_targets", "train_segments", "train_runs", "train_check_runs", "train_failures", "train_actions", "train_events"}
	snapshot := make(map[string][]string, len(tables))
	for _, table := range tables {
		if err := func() error {
			rows, err := db.Raw("SELECT * FROM " + table + " ORDER BY rowid").Rows()
			if err != nil {
				return fmt.Errorf("snapshotting %s: %w", table, err)
			}
			defer rows.Close()
			columns, err := rows.Columns()
			if err != nil {
				return fmt.Errorf("reading %s columns: %w", table, err)
			}
			for rows.Next() {
				values := make([]any, len(columns))
				pointers := make([]any, len(columns))
				for i := range values {
					pointers[i] = &values[i]
				}
				if err := rows.Scan(pointers...); err != nil {
					return fmt.Errorf("scanning %s: %w", table, err)
				}
				parts := make([]string, len(columns))
				for i, value := range values {
					switch typed := value.(type) {
					case nil:
						parts[i] = "NULL"
					case []byte:
						parts[i] = string(typed)
					default:
						parts[i] = fmt.Sprint(typed)
					}
				}
				snapshot[table] = append(snapshot[table], strings.Join(parts, "|"))
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterating %s: %w", table, err)
			}
			return nil
		}(); err != nil {
			t.Fatalf("%v", err)
		}
	}
	return snapshot
}

// TestReportValidationAndDefaultWindow checks report request validation, default window boundaries, and empty response shapes.
func TestReportValidationAndDefaultWindow(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	ctx := context.Background()

	response, err := svc.Report(ctx, ReportRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Report default: %v", err)
	}
	if response.Target != "main" {
		t.Fatalf("target = %q, want main", response.Target)
	}
	wantFrom := reportTestNow.Add(-reportWindow)
	if !response.From.Equal(wantFrom) || response.From.Location() != time.UTC {
		t.Fatalf("from = %v (%v), want %v UTC", response.From, response.From.Location(), wantFrom)
	}
	if !response.To.Equal(reportTestNow) || response.To.Location() != time.UTC {
		t.Fatalf("to = %v (%v), want %v UTC", response.To, response.To.Location(), reportTestNow)
	}
	if response.Landed == nil || len(response.Landed) != 0 {
		t.Fatalf("landed = %#v, want empty non-nil slice", response.Landed)
	}
	if response.Voided == nil || len(response.Voided) != 0 {
		t.Fatalf("voided = %#v, want empty non-nil slice", response.Voided)
	}
	if response.Breakages == nil || len(response.Breakages) != 0 {
		t.Fatalf("breakages = %#v, want empty non-nil slice", response.Breakages)
	}
	if response.Checks != (ReportChecks{}) {
		t.Fatalf("checks = %+v, want zero", response.Checks)
	}
	if response.Rates.FirstPass != nil || response.Rates.FirstPassNumerator != 0 || response.Rates.FirstPassDenominator != 0 || response.Rates.MedianTimeToLandSeconds != 0 {
		t.Fatalf("rates = %+v, want zero without first_pass", response.Rates)
	}
	if response.Retries != 0 || response.UrgentInserts != 0 {
		t.Fatalf("counters = %d/%d, want 0/0", response.Retries, response.UrgentInserts)
	}
	if response.HasMore != (ReportHasMore{}) {
		t.Fatalf("has_more = %+v, want zero", response.HasMore)
	}
	if len(response.Performance.Histograms) != 23 {
		t.Fatalf("histograms = %d, want 23", len(response.Performance.Histograms))
	}
	if response.Performance.Jobs == nil || len(response.Performance.Jobs) != 0 {
		t.Fatalf("jobs = %#v, want empty non-nil slice", response.Performance.Jobs)
	}

	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	var document map[string]any
	if err = json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	for _, key := range []string{"landed", "voided", "breakages"} {
		array, ok := document[key].([]any)
		if !ok || len(array) != 0 {
			t.Fatalf("%s JSON = %#v, want empty array", key, document[key])
		}
	}
	ratesDoc, ok := document["rates"].(map[string]any)
	if !ok {
		t.Fatalf("rates JSON = %#v", document["rates"])
	}
	if _, present := ratesDoc["first_pass"]; present {
		t.Fatalf("rates.first_pass should be omitted, got %#v", ratesDoc["first_pass"])
	}
	performanceDoc, ok := document["performance"].(map[string]any)
	if !ok {
		t.Fatalf("performance JSON = %#v", document["performance"])
	}
	if histograms, histogramsOK := performanceDoc["histograms"].([]any); !histogramsOK || len(histograms) != 23 {
		t.Fatalf("performance.histograms JSON = %#v", performanceDoc["histograms"])
	}
	if jobs, jobsOK := performanceDoc["jobs"].([]any); !jobsOK || len(jobs) != 0 {
		t.Fatalf("performance.jobs JSON = %#v", performanceDoc["jobs"])
	}

	earliest := reportTestNow.Add(-reportWindow)
	response, err = svc.Report(ctx, ReportRequest{Target: "main", Since: earliest.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("Report since earliest: %v", err)
	}
	if !response.From.Equal(earliest) {
		t.Fatalf("from at earliest = %v, want %v", response.From, earliest)
	}
	response, err = svc.Report(ctx, ReportRequest{Target: "main", Since: reportTestNow.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("Report since now: %v", err)
	}
	if !response.From.Equal(reportTestNow) {
		t.Fatalf("from at now = %v, want %v", response.From, reportTestNow)
	}
	offsetZone := time.FixedZone("CST", 8*3600)
	offset := reportTestNow.Add(-2 * time.Hour).In(offsetZone)
	response, err = svc.Report(ctx, ReportRequest{Target: "main", Since: offset.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("Report since offset: %v", err)
	}
	if !response.From.Equal(reportTestNow.Add(-2*time.Hour)) || response.From.Location() != time.UTC {
		t.Fatalf("from offset = %v (%v), want %v UTC", response.From, response.From.Location(), reportTestNow.Add(-2*time.Hour))
	}

	for _, tc := range []struct {
		name  string
		since string
	}{
		{name: "malformed", since: "2026-12-15"},
		{name: "too old", since: earliest.Add(-time.Second).Format(time.RFC3339)},
		{name: "future", since: reportTestNow.Add(time.Second).Format(time.RFC3339)},
	} {
		t.Run("invalid since "+tc.name, func(t *testing.T) {
			_, reportErr := svc.Report(ctx, ReportRequest{Target: "main", Since: tc.since})
			reportRequireProblem(t, reportErr, 400, "invalid-argument")
		})
	}

	for _, limit := range []string{"0", "1001", "-1", "abc", "1.5"} {
		t.Run("invalid limit "+limit, func(t *testing.T) {
			_, reportErr := svc.Report(ctx, ReportRequest{Target: "main", Limit: limit})
			reportRequireProblem(t, reportErr, 400, "invalid-argument")
		})
	}
	for _, limit := range []string{"1", "200", "1000"} {
		t.Run("valid limit "+limit, func(t *testing.T) {
			if _, reportErr := svc.Report(ctx, ReportRequest{Target: "main", Limit: limit}); reportErr != nil {
				t.Fatalf("Report limit %s: %v", limit, reportErr)
			}
		})
	}

	_, err = svc.Report(ctx, ReportRequest{Target: "feature/x"})
	pe := reportRequireProblem(t, err, 400, "invalid-argument")
	if pe.Extensions["target"] != "feature/x" {
		t.Fatalf("disallowed target extension = %#v", pe.Extensions)
	}
	allowed, ok := pe.Extensions["allowed_targets"].([]string)
	if !ok || !slices.Equal(allowed, []string{"main", "integ/*"}) {
		t.Fatalf("allowed_targets extension = %#v", pe.Extensions["allowed_targets"])
	}

	_, err = svc.Report(ctx, ReportRequest{Target: ""})
	reportRequireProblem(t, err, 400, "invalid-argument")

	_, err = svc.Report(ctx, ReportRequest{Target: "integ/missing"})
	reportRequireProblem(t, err, 404, "not-found")
	var count int64
	if countErr := db.Table("train_targets").Where("repo = ? AND target = ?", svc.repoKey(), "integ/missing").Count(&count).Error; countErr != nil {
		t.Fatalf("counting missing target: %v", countErr)
	}
	if count != 0 {
		t.Fatalf("report auto-registered missing target: count=%d", count)
	}

	reportTestCreateTarget(t, svc, db, "integ/invalid", nil, "")
	if updateErr := db.Table("train_targets").Where("repo = ? AND target = ?", svc.repoKey(), "integ/invalid").Update("invalid_at", reportTestNow).Error; updateErr != nil {
		t.Fatalf("marking invalid target: %v", updateErr)
	}
	_, err = svc.Report(ctx, ReportRequest{Target: "integ/invalid"})
	reportRequireProblem(t, err, 404, "not-found")
}

// TestReportDurationSecondsAndMedianRounding checks landing duration truncation and even median rounding.
func TestReportDurationSecondsAndMedianRounding(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)
	base := reportTestNow.Add(-50 * time.Minute)
	seg1 := reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "landed",
		Base:       "base-1",
		Head:       "head-1",
		AcceptedAt: base.Add(900 * time.Millisecond),
		Ended:      reportTestTimePtr(base.Add(6 * time.Second)),
	})
	seg2 := reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "landed",
		Base:       "base-2",
		Head:       "head-2",
		AcceptedAt: base.Add(10 * time.Second),
		Ended:      reportTestTimePtr(base.Add(20 * time.Second)),
	})

	response, err := svc.Report(context.Background(), ReportRequest{Target: "main", Since: from.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if len(response.Landed) != 2 {
		t.Fatalf("landed = %+v, want 2 entries", response.Landed)
	}
	if response.Landed[0].SegmentID != seg2.ID || response.Landed[0].DurationSeconds != 10 {
		t.Fatalf("landed[0] = %+v, want segment %d duration 10", response.Landed[0], seg2.ID)
	}
	if response.Landed[1].SegmentID != seg1.ID || response.Landed[1].DurationSeconds != 5 {
		t.Fatalf("landed[1] = %+v, want segment %d duration 5", response.Landed[1], seg1.ID)
	}
	if response.Landed[1].Base != "base-1" || response.Landed[1].Head != "head-1" {
		t.Fatalf("landed[1] range = %s..%s, want base-1..head-1", response.Landed[1].Base, response.Landed[1].Head)
	}
	if !response.Landed[1].LandedAt.Equal(base.Add(6 * time.Second)) {
		t.Fatalf("landed[1].landed_at = %v", response.Landed[1].LandedAt)
	}
	if response.Rates.MedianTimeToLandSeconds != 7 {
		t.Fatalf("median_time_to_land_seconds = %d, want 7", response.Rates.MedianTimeToLandSeconds)
	}
	if response.Rates.FirstPassDenominator != 2 || response.Rates.FirstPassNumerator != 0 {
		t.Fatalf("first_pass numerator/denominator = %d/%d, want 0/2", response.Rates.FirstPassNumerator, response.Rates.FirstPassDenominator)
	}
	if response.Rates.FirstPass == nil || *response.Rates.FirstPass != 0 {
		t.Fatalf("first_pass = %v, want 0", response.Rates.FirstPass)
	}
}

// TestReportSegmentTags checks landed and voided entries carry the submitted tag, using empty strings when absent or missing.
func TestReportSegmentTags(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)

	const landedCheckPR = 101
	checkPR := landedCheckPR
	landedTagged := reportTestInsertSegment(t, svc, db, segmentRow{
		Tag:        "issue-41",
		State:      "landed",
		CheckPR:    &checkPR,
		AcceptedAt: from.Add(time.Minute),
		Ended:      reportTestTimePtr(from.Add(10 * time.Minute)),
	})
	landedUntagged := reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "landed",
		AcceptedAt: from.Add(2 * time.Minute),
		Ended:      reportTestTimePtr(from.Add(20 * time.Minute)),
	})
	voidedTagged := reportTestInsertSegment(t, svc, db, segmentRow{
		Tag:        "issue-42",
		State:      "voided",
		AcceptedAt: from.Add(3 * time.Minute),
		Ended:      reportTestTimePtr(from.Add(30 * time.Minute)),
	})
	voidedUntagged := reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "voided",
		AcceptedAt: from.Add(4 * time.Minute),
		Ended:      reportTestTimePtr(from.Add(35 * time.Minute)),
	})

	const missingSegmentID int64 = 999999
	reportTestAppendEvents(t, svc, db, "main",
		EventDraft{
			Type: "segment_voided",
			At:   from.Add(40 * time.Minute),
			Payload: map[string]any{
				"segment_id":    voidedTagged.ID,
				"reason":        "cancelled",
				"reason_detail": "tagged",
				"by":            "tester",
				"next_base":     "base",
			},
		},
		EventDraft{
			Type: "segment_voided",
			At:   from.Add(45 * time.Minute),
			Payload: map[string]any{
				"segment_id":    voidedUntagged.ID,
				"reason":        "cancelled",
				"reason_detail": "untagged",
				"by":            "tester",
				"next_base":     "base",
			},
		},
		EventDraft{
			Type: "segment_voided",
			At:   from.Add(50 * time.Minute),
			Payload: map[string]any{
				"segment_id":    missingSegmentID,
				"reason":        "cancelled",
				"reason_detail": "missing segment record",
				"by":            "tester",
				"next_base":     "base",
			},
		},
	)

	response, err := svc.Report(context.Background(), ReportRequest{Target: "main", Since: from.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if len(response.Landed) != 2 {
		t.Fatalf("landed = %+v, want 2 entries", response.Landed)
	}
	wantLanded := []struct {
		id      int64
		tag     string
		checkPR *int
	}{
		{landedUntagged.ID, "", nil},
		{landedTagged.ID, "issue-41", landedTagged.CheckPR},
	}
	for i, want := range wantLanded {
		if response.Landed[i].SegmentID != want.id {
			t.Fatalf("landed[%d] segment_id = %d, want %d", i, response.Landed[i].SegmentID, want.id)
		}
		got := response.Landed[i].CheckPR
		if (got == nil) != (want.checkPR == nil) || (got != nil && *got != *want.checkPR) {
			t.Fatalf("landed[%d] check_pr = %v, want %v", i, got, want.checkPR)
		}
	}

	direct, _ := buildReportResponse("main", targetRow{}, from, reportTestNow, reportDefaultLimit, reportData{segments: []segmentRow{landedTagged}})
	if len(direct.Landed) != 1 || direct.Landed[0].CheckPR == nil || *direct.Landed[0].CheckPR != landedCheckPR {
		t.Fatalf("direct landed = %+v, want check_pr %d", direct.Landed, landedCheckPR)
	}
	if direct.Landed[0].CheckPR == landedTagged.CheckPR {
		t.Fatalf("landed check_pr shares the segment row pointer %p", landedTagged.CheckPR)
	}
	if len(response.Voided) != 3 {
		t.Fatalf("voided = %+v, want 3 entries", response.Voided)
	}
	wantVoided := []struct {
		id           int64
		tag          string
		reasonDetail string
	}{
		{missingSegmentID, "", "missing segment record"},
		{voidedUntagged.ID, "", "untagged"},
		{voidedTagged.ID, "issue-42", "tagged"},
	}
	for i, want := range wantVoided {
		if response.Voided[i].SegmentID != want.id || response.Voided[i].ReasonDetail != want.reasonDetail {
			t.Fatalf("voided[%d] = %+v, want segment %d detail %q", i, response.Voided[i], want.id, want.reasonDetail)
		}
	}

	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshaling report: %v", err)
	}
	var document struct {
		Landed []map[string]json.RawMessage `json:"landed"`
		Voided []map[string]json.RawMessage `json:"voided"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("unmarshaling report: %v", err)
	}
	rawTag := func(item map[string]json.RawMessage, label string) string {
		t.Helper()
		value, ok := item["tag"]
		if !ok {
			t.Fatalf("%s is missing tag: %v", label, item)
		}
		var tag *string
		if err := json.Unmarshal(value, &tag); err != nil {
			t.Fatalf("%s tag = %s: %v", label, value, err)
		}
		if tag == nil {
			t.Fatalf("%s tag = null, want a string", label)
		}
		return *tag
	}
	if len(document.Landed) != len(wantLanded) || len(document.Voided) != len(wantVoided) {
		t.Fatalf("JSON lists = %d landed / %d voided, want %d/%d", len(document.Landed), len(document.Voided), len(wantLanded), len(wantVoided))
	}
	for i, want := range wantLanded {
		if got := rawTag(document.Landed[i], fmt.Sprintf("landed[%d]", i)); got != want.tag {
			t.Fatalf("landed[%d] tag = %q, want %q", i, got, want.tag)
		}
	}
	for i, want := range wantVoided {
		if got := rawTag(document.Voided[i], fmt.Sprintf("voided[%d]", i)); got != want.tag {
			t.Fatalf("voided[%d] tag = %q, want %q", i, got, want.tag)
		}
	}
}

// TestReportFirstPassRates checks first_pass counts across retries, accepts, attempts, truncation, and window boundaries.
func TestReportFirstPassRates(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)
	accepted := reportTestNow.Add(-55 * time.Minute)

	createLanded := func(ended time.Time, acceptedFailure bool, acceptReason string) segmentRow {
		return reportTestInsertSegment(t, svc, db, segmentRow{
			State:           "landed",
			AcceptedAt:      accepted,
			Ended:           reportTestTimePtr(ended),
			AcceptedFailure: acceptedFailure,
			AcceptReason:    acceptReason,
		})
	}
	seg1 := createLanded(reportTestNow.Add(-40*time.Minute), false, "")
	seg2 := createLanded(reportTestNow.Add(-38*time.Minute), false, "")
	seg3 := createLanded(reportTestNow.Add(-36*time.Minute), false, "")
	seg4 := createLanded(reportTestNow.Add(-34*time.Minute), true, "known flaky")
	seg5 := createLanded(reportTestNow.Add(-32*time.Minute), false, "")
	segOutside := createLanded(from.Add(-time.Second), false, "")

	runStart := accepted.Add(time.Minute)
	runPassed := func(segID int64) {
		started := runStart
		ended := runStart.Add(time.Minute)
		reportTestCreateRun(t, svc, db, segID, runRow{
			Verdict: "passed",
			Started: &started,
			Ended:   &ended,
		})
	}
	runPassed(seg1.ID)
	runPassed(seg2.ID)
	runPassed(seg3.ID)
	runPassedOutside := reportTestTimePtr(runStart.Add(time.Minute))
	reportTestCreateRun(t, svc, db, segOutside.ID, runRow{
		Verdict: "passed",
		Started: &runStart,
		Ended:   runPassedOutside,
	})

	started := runStart
	ended := runStart.Add(time.Minute)
	reportTestCreateRun(t, svc, db, seg3.ID, runRow{
		GitHubRunID: 7103,
		RunAttempt:  1,
		Verdict:     "failed",
		Started:     &started,
		Ended:       &ended,
	})
	reportTestCreateRun(t, svc, db, seg3.ID, runRow{
		GitHubRunID: 7103,
		RunAttempt:  2,
		Verdict:     "passed",
		Started:     &started,
		Ended:       &ended,
	})
	reportTestCreateRun(t, svc, db, seg4.ID, runRow{
		Verdict: "failed",
		Started: &started,
		Ended:   &ended,
	})
	reportTestCreateRun(t, svc, db, seg5.ID, runRow{
		GitHubRunID: 7105,
		RunAttempt:  1,
		Verdict:     "failed",
		Started:     &started,
		Ended:       &ended,
	})
	reportTestCreateRun(t, svc, db, seg5.ID, runRow{
		GitHubRunID: 7105,
		RunAttempt:  2,
		Verdict:     "passed",
		Started:     &started,
		Ended:       &ended,
	})

	retryAt := reportTestNow.Add(-50 * time.Minute)
	acceptAt := reportTestNow.Add(-44 * time.Minute)
	reportTestAppendEvents(t, svc, db, "main",
		EventDraft{Type: "segment_retry_requested", At: retryAt, Payload: map[string]any{
			"segment_id":   seg3.ID,
			"requested_by": "tester",
			"run_ids":      []int64{7103},
		}},
		EventDraft{Type: "segment_passed", At: acceptAt, Payload: map[string]any{
			"segment_id":       seg4.ID,
			"accepted_failure": true,
			"reason":           "known flaky",
		}},
	)

	response, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
		Limit:  "2",
	})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if len(response.Landed) != 2 || !response.HasMore.Landed {
		t.Fatalf("landed len=%d has_more=%v, want 2 and true", len(response.Landed), response.HasMore.Landed)
	}
	if response.Rates.FirstPassDenominator != 5 || response.Rates.FirstPassNumerator != 2 {
		t.Fatalf("first_pass numerator/denominator = %d/%d, want 2/5", response.Rates.FirstPassNumerator, response.Rates.FirstPassDenominator)
	}
	if response.Rates.FirstPass == nil || math.Abs(*response.Rates.FirstPass-0.4) > 1e-9 {
		t.Fatalf("first_pass = %v, want 0.4", response.Rates.FirstPass)
	}
}

// TestReportChecksExcludesTargetHeadAndMedian checks check run statistics exclude target head and other targets, count boundaries, and compute medians.
func TestReportChecksExcludesTargetHeadAndMedian(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	reportTestCreateTarget(t, svc, db, "integ/other", nil, "")
	from := reportTestNow.Add(-time.Hour)
	to := reportTestNow

	segMain := reportTestInsertSegment(t, svc, db, segmentRow{
		Target:     "main",
		State:      "checking",
		AcceptedAt: reportTestNow.Add(-3 * time.Hour),
	})
	segOther := reportTestInsertSegment(t, svc, db, segmentRow{
		Target:     "integ/other",
		State:      "checking",
		AcceptedAt: reportTestNow.Add(-3 * time.Hour),
	})

	reportTestCreateRun(t, svc, db, segMain.ID, runRow{
		Verdict: "passed",
		Started: reportTestTimePtr(from.Add(-10 * time.Second)),
		Ended:   reportTestTimePtr(from),
	})
	reportTestCreateRun(t, svc, db, segMain.ID, runRow{
		Verdict:    "",
		Conclusion: "failure",
		Started:    reportTestTimePtr(to.Add(-20 * time.Second)),
		Ended:      reportTestTimePtr(to),
	})
	mid := reportTestNow.Add(-25 * time.Minute)
	reportTestCreateRun(t, svc, db, segMain.ID, runRow{
		Verdict: "other",
		Started: reportTestTimePtr(mid),
		Ended:   reportTestTimePtr(mid.Add(30 * time.Second)),
	})
	reportTestCreateRun(t, svc, db, segMain.ID, runRow{
		Verdict: "passed",
		Started: reportTestTimePtr(from.Add(-20 * time.Second)),
		Ended:   reportTestTimePtr(from.Add(-time.Nanosecond)),
	})
	reportTestCreateRun(t, svc, db, segMain.ID, runRow{
		Verdict: "passed",
		Started: reportTestTimePtr(to.Add(-10 * time.Second)),
		Ended:   reportTestTimePtr(to.Add(time.Nanosecond)),
	})
	reportTestCreateRun(t, svc, db, segOther.ID, runRow{
		Verdict: "failed",
		Started: reportTestTimePtr(mid),
		Ended:   reportTestTimePtr(mid.Add(100 * time.Second)),
	})
	reportTestAppendEvents(t, svc, db, "main", EventDraft{
		Type: "target_breakage_opened",
		At:   reportTestNow.Add(-10 * time.Minute),
		Payload: TargetBreakageOpenedPayload{
			Target: "main",
			Since:  reportTestNow.Add(-10 * time.Minute),
			Failing: []FailureCheck{{
				Check: "target-head-check",
				Tests: []string{},
			}},
			LastPassed: "previous-head",
		},
	})

	response, err := svc.Report(context.Background(), ReportRequest{Target: "main", Since: from.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("Report main: %v", err)
	}
	wantChecks := ReportChecks{Runs: 3, Passed: 1, Failed: 1, MedianRunSeconds: 20}
	if response.Checks != wantChecks {
		t.Fatalf("checks = %+v, want %+v", response.Checks, wantChecks)
	}
	other, err := svc.Report(context.Background(), ReportRequest{Target: "integ/other", Since: from.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("Report other: %v", err)
	}
	if other.Checks.Runs != 1 || other.Checks.Failed != 1 || other.Checks.Passed != 0 {
		t.Fatalf("other checks = %+v, want 1 run and 1 failed", other.Checks)
	}
}

// TestReportRetriesUrgentByEvents checks retry and urgent insert counts come only from in-window events.
func TestReportRetriesUrgentByEvents(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)
	reportTestInsertSegment(t, svc, db, segmentRow{
		Kind:       "urgent",
		State:      "accepted",
		AcceptedAt: reportTestNow.Add(-10 * time.Minute),
	})

	drafts := []EventDraft{
		{Type: "segment_retry_requested", At: from.Add(10 * time.Minute), Payload: map[string]any{
			"segment_id": 1, "requested_by": "tester", "run_ids": []int64{101, 102},
		}},
		{Type: "segment_retry_requested", At: from.Add(20 * time.Minute), Payload: map[string]any{
			"segment_id": 2, "requested_by": "tester", "run_ids": []int64{103},
		}},
		{Type: "segment_retry_requested", At: from.Add(-time.Second), Payload: map[string]any{
			"segment_id": 3, "requested_by": "tester", "run_ids": []int64{104},
		}},
		{Type: "segment_retry_requested", At: reportTestNow.Add(time.Second), Payload: map[string]any{
			"segment_id": 4, "requested_by": "tester", "run_ids": []int64{105},
		}},
		{Type: "segment_accepted", At: from.Add(15 * time.Minute), Payload: map[string]any{
			"segment_id": 2, "kind": "urgent", "branch": "b2",
		}},
		{Type: "segment_accepted", At: from.Add(25 * time.Minute), Payload: map[string]any{
			"segment_id": 3, "kind": "urgent", "branch": "b3",
		}},
		{Type: "segment_accepted", At: from.Add(30 * time.Minute), Payload: map[string]any{
			"segment_id": 4, "kind": "segment", "branch": "b4",
		}},
		{Type: "segment_accepted", At: from.Add(-time.Minute), Payload: map[string]any{
			"segment_id": 5, "kind": "urgent", "branch": "b5",
		}},
		{Type: "segment_accepted", At: reportTestNow.Add(time.Minute), Payload: map[string]any{
			"segment_id": 6, "kind": "urgent", "branch": "b6",
		}},
	}
	reportTestAppendEvents(t, svc, db, "main", drafts...)

	response, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if response.Retries != 2 {
		t.Fatalf("retries = %d, want 2", response.Retries)
	}
	if response.UrgentInserts != 2 {
		t.Fatalf("urgent_inserts = %d, want 2", response.UrgentInserts)
	}
}

// TestReportBreakagesOpenClosedAndWindow checks breakage history overlap, open state detail, ordering, truncation, and duration histogram.
func TestReportBreakagesOpenClosedAndWindow(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	from := reportTestNow.Add(-time.Hour)
	to := reportTestNow
	openA := from.Add(-90 * time.Minute)
	closeA := from.Add(-30 * time.Minute)
	openB := from.Add(-20 * time.Minute)
	closeB := from.Add(10 * time.Minute)
	openC := from.Add(20 * time.Minute)
	closeC := from.Add(30 * time.Minute)
	openD := from.Add(40 * time.Minute)
	openE := to.Add(30 * time.Minute)
	openF := from.Add(-10 * time.Minute)

	detailChecks := []FailureCheck{{
		Check:  "unit2",
		AppID:  7,
		Source: "check_run",
		Tests:  []string{"TestCurrent"},
	}}
	detailJSON, err := json.Marshal(detailChecks)
	if err != nil {
		t.Fatalf("marshal breakage detail: %v", err)
	}
	reportTestCreateTarget(t, svc, db, "main", reportTestTimePtr(openD), string(detailJSON))

	opened := func(at time.Time, since time.Time, check string) EventDraft {
		return EventDraft{
			Type: "target_breakage_opened",
			At:   at,
			Payload: TargetBreakageOpenedPayload{
				Target: "main",
				Since:  since,
				Failing: []FailureCheck{{
					Check:  check,
					Source: "check_run",
					Tests:  []string{},
				}},
				LastPassed: "last",
			},
		}
	}
	closed := func(at time.Time, since, closedAt time.Time) EventDraft {
		return EventDraft{
			Type: "target_breakage_closed",
			At:   at,
			Payload: TargetBreakageClosedPayload{
				Target:   "main",
				Since:    since,
				ClosedAt: closedAt,
				FixedBy:  FixedBy{SegmentID: 1, Head: "fix-head"},
			},
		}
	}
	reportTestAppendEvents(t, svc, db, "main",
		opened(openA, openA, "old"),
		closed(closeA, openA, closeA),
		opened(openB, openB, "build"),
		closed(closeB, openB, closeB),
		opened(openC, openC, "docs"),
		closed(closeC, openC, closeC),
		opened(openF, openF, "fmt"),
		opened(openD, openD, "unit"),
		opened(openE, openE, "later"),
	)

	response, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
		Limit:  "10",
	})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if len(response.Breakages) != 4 {
		t.Fatalf("breakages = %+v, want 4", response.Breakages)
	}
	if response.HasMore.Breakages {
		t.Fatalf("has_more.breakages = true, want false")
	}
	wantSince := []time.Time{openD, openC, openF, openB}
	wantClosed := []*time.Time{nil, reportTestTimePtr(closeC), nil, reportTestTimePtr(closeB)}
	wantChecks := []string{"unit2", "docs", "fmt", "build"}
	for i := range wantSince {
		item := response.Breakages[i]
		if !item.Since.Equal(wantSince[i]) {
			t.Fatalf("breakages[%d].since = %v, want %v", i, item.Since, wantSince[i])
		}
		if len(item.Failing) != 1 || item.Failing[0].Check != wantChecks[i] {
			t.Fatalf("breakages[%d].failing = %+v, want check %s", i, item.Failing, wantChecks[i])
		}
		if item.Failing[0].Tests == nil {
			t.Fatalf("breakages[%d].failing[0].tests is nil, want empty array", i)
		}
		switch {
		case wantClosed[i] == nil && item.ClosedAt != nil:
			t.Fatalf("breakages[%d].closed_at = %v, want nil", i, *item.ClosedAt)
		case wantClosed[i] != nil && (item.ClosedAt == nil || !item.ClosedAt.Equal(*wantClosed[i])):
			t.Fatalf("breakages[%d].closed_at = %v, want %v", i, item.ClosedAt, *wantClosed[i])
		}
	}
	raw, err := json.Marshal(response.Breakages)
	if err != nil {
		t.Fatalf("marshal breakages: %v", err)
	}
	var breakageDocs []map[string]any
	if err = json.Unmarshal(raw, &breakageDocs); err != nil {
		t.Fatalf("unmarshal breakages: %v", err)
	}
	if _, present := breakageDocs[0]["closed_at"]; present {
		t.Fatalf("open breakage JSON includes closed_at: %#v", breakageDocs[0])
	}
	if _, present := breakageDocs[1]["closed_at"]; !present {
		t.Fatalf("closed breakage JSON omits closed_at: %#v", breakageDocs[1])
	}

	limited, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
		Limit:  "3",
	})
	if err != nil {
		t.Fatalf("Report limited: %v", err)
	}
	if len(limited.Breakages) != 3 || !limited.HasMore.Breakages {
		t.Fatalf("limited breakages len=%d has_more=%v, want 3 and true", len(limited.Breakages), limited.HasMore.Breakages)
	}

	durationHistogram := reportFindHistogram(t, response.Performance.Histograms, "devflow_breakage_duration_seconds", map[string]string{})
	reportAssertHistogram(t, durationHistogram,
		[]uint64{0, 0, 1, 2, 2, 2, 2, 2},
		2400, 600, 1560, 1776,
	)
}

// TestReportHistogramsFixedSeries checks all seven fixed report histograms, their label combinations, bounds, and zero samples.
func TestReportHistogramsFixedSeries(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	response, err := svc.Report(context.Background(), ReportRequest{Target: "main"})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}

	type expectedSeries struct {
		name   string
		labels map[string]string
	}
	expected := make([]expectedSeries, 0, 23)
	for _, result := range []string{"passed", "failed", "other"} {
		expected = append(expected, expectedSeries{"devflow_check_run_duration_seconds", map[string]string{"result": result}})
	}
	for _, result := range []string{"passed", "failed", "other"} {
		expected = append(expected, expectedSeries{"devflow_check_duration_seconds", map[string]string{"result": result}})
	}
	for _, kind := range []string{"segment", "urgent"} {
		expected = append(expected, expectedSeries{"devflow_check_wait_seconds", map[string]string{"kind": kind}})
	}
	expected = append(expected, expectedSeries{"devflow_land_wait_seconds", map[string]string{}})
	for _, action := range []string{"retry", "accept", "cancel", "timeout", "superseded", "urgent_insert", "target_changed", "branch_changed", "target_missing"} {
		expected = append(expected, expectedSeries{"devflow_failure_wait_seconds", map[string]string{"action": action}})
	}
	for _, kind := range []string{"segment", "urgent"} {
		for _, outcome := range []string{"landed", "voided"} {
			expected = append(expected, expectedSeries{"devflow_segment_duration_seconds", map[string]string{"kind": kind, "outcome": outcome}})
		}
	}
	expected = append(expected, expectedSeries{"devflow_breakage_duration_seconds", map[string]string{}})

	if len(response.Performance.Histograms) != len(expected) {
		t.Fatalf("histograms = %d, want %d", len(response.Performance.Histograms), len(expected))
	}
	longBounds := []float64{5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200}
	shortBounds := []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800}
	breakageBounds := []float64{60, 300, 600, 1800, 3600, 14400, 86400}
	boundsFor := func(name string) []float64 {
		switch name {
		case "devflow_check_run_duration_seconds", "devflow_check_duration_seconds", "devflow_segment_duration_seconds":
			return longBounds
		case "devflow_check_wait_seconds", "devflow_land_wait_seconds", "devflow_failure_wait_seconds":
			return shortBounds
		default:
			return breakageBounds
		}
	}
	for i, want := range expected {
		got := response.Performance.Histograms[i]
		if got.Name != want.name {
			t.Fatalf("histograms[%d].name = %q, want %q", i, got.Name, want.name)
		}
		if !reflect.DeepEqual(got.Labels, want.labels) {
			t.Fatalf("histograms[%d] (%s) labels = %v, want %v", i, got.Name, got.Labels, want.labels)
		}
		if _, banned := got.Labels["target"]; banned {
			t.Fatalf("histograms[%d] labels include target", i)
		}
		if got.Labels == nil {
			t.Fatalf("histograms[%d] labels is nil, want object", i)
		}
		wantBounds := boundsFor(got.Name)
		if !slices.Equal(got.Bounds, wantBounds) {
			t.Fatalf("histograms[%d] (%s) bounds = %v, want %v", i, got.Name, got.Bounds, wantBounds)
		}
		if len(got.Counts) != len(wantBounds)+1 {
			t.Fatalf("histograms[%d] (%s) counts length = %d, want %d", i, got.Name, len(got.Counts), len(wantBounds)+1)
		}
		for _, count := range got.Counts {
			if count != 0 {
				t.Fatalf("histograms[%d] (%s) counts = %v, want zeros", i, got.Name, got.Counts)
			}
		}
		if got.Count != 0 || got.SumSeconds != 0 || got.P50Seconds != 0 || got.P90Seconds != 0 || got.P99Seconds != 0 {
			t.Fatalf("histograms[%d] (%s) non-zero summary: %+v", i, got.Name, got)
		}
	}
}

// TestReportLimitTruncationAndFullAggregates checks list truncation, has_more, ordering, and full-window aggregates.
func TestReportLimitTruncationAndFullAggregates(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	to := reportTestNow
	from := to.Add(-time.Hour)
	segments := make([]segmentRow, 0, 4)
	for i := 1; i <= 4; i++ {
		ended := from.Add(time.Duration(i) * 10 * time.Minute)
		duration := time.Duration(i) * 10 * time.Second
		seg := reportTestInsertSegment(t, svc, db, segmentRow{
			State:      "landed",
			AcceptedAt: ended.Add(-duration),
			Ended:      reportTestTimePtr(ended),
		})
		segments = append(segments, seg)
		reportTestCreateRun(t, svc, db, seg.ID, runRow{
			Verdict: "passed",
			Started: reportTestTimePtr(ended.Add(-5 * time.Second)),
			Ended:   reportTestTimePtr(ended),
		})
	}

	drafts := make([]EventDraft, 0, 16)
	for i := 1; i <= 4; i++ {
		voidedAt := from.Add(time.Duration(i*10-5) * time.Minute)
		drafts = append(drafts, EventDraft{
			Type: "segment_voided",
			At:   voidedAt,
			Payload: map[string]any{
				"segment_id":    200 + i,
				"reason":        "cancelled",
				"reason_detail": fmt.Sprintf("detail-%d", i),
				"by":            "tester",
				"next_base":     "base",
			},
		})
		closedAt := from.Add(time.Duration(15+5*i) * time.Minute)
		since := closedAt.Add(-time.Duration(i) * 100 * time.Second)
		drafts = append(drafts,
			EventDraft{
				Type: "target_breakage_opened",
				At:   since,
				Payload: TargetBreakageOpenedPayload{
					Target:     "main",
					Since:      since,
					Failing:    []FailureCheck{{Check: fmt.Sprintf("unit-%d", i), Tests: []string{}}},
					LastPassed: "last",
				},
			},
			EventDraft{
				Type: "target_breakage_closed",
				At:   closedAt,
				Payload: TargetBreakageClosedPayload{
					Target:   "main",
					Since:    since,
					ClosedAt: closedAt,
					FixedBy:  FixedBy{SegmentID: int64(i), Head: fmt.Sprintf("fix-%d", i)},
				},
			},
		)
	}
	reportTestAppendEvents(t, svc, db, "main", drafts...)

	limited, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
		Limit:  "2",
	})
	if err != nil {
		t.Fatalf("Report limited: %v", err)
	}
	if len(limited.Landed) != 2 || !limited.HasMore.Landed {
		t.Fatalf("landed len=%d has_more=%v, want 2 and true", len(limited.Landed), limited.HasMore.Landed)
	}
	if limited.Landed[0].SegmentID != segments[3].ID || limited.Landed[1].SegmentID != segments[2].ID {
		t.Fatalf("landed order = %d,%d, want %d,%d", limited.Landed[0].SegmentID, limited.Landed[1].SegmentID, segments[3].ID, segments[2].ID)
	}
	if len(limited.Voided) != 2 || !limited.HasMore.Voided {
		t.Fatalf("voided len=%d has_more=%v, want 2 and true", len(limited.Voided), limited.HasMore.Voided)
	}
	if limited.Voided[0].SegmentID != 204 || limited.Voided[1].SegmentID != 203 {
		t.Fatalf("voided order = %d,%d, want 204,203", limited.Voided[0].SegmentID, limited.Voided[1].SegmentID)
	}
	if limited.Voided[0].ReasonDetail != "detail-4" {
		t.Fatalf("voided[0].reason_detail = %q", limited.Voided[0].ReasonDetail)
	}
	if len(limited.Breakages) != 2 || !limited.HasMore.Breakages {
		t.Fatalf("breakages len=%d has_more=%v, want 2 and true", len(limited.Breakages), limited.HasMore.Breakages)
	}
	if limited.Breakages[0].Failing[0].Check != "unit-4" || limited.Breakages[1].Failing[0].Check != "unit-3" {
		t.Fatalf("breakage order = %q,%q, want unit-4,unit-3", limited.Breakages[0].Failing[0].Check, limited.Breakages[1].Failing[0].Check)
	}
	if limited.Checks != (ReportChecks{Runs: 4, Passed: 4, Failed: 0, MedianRunSeconds: 5}) {
		t.Fatalf("full checks = %+v", limited.Checks)
	}
	if limited.Rates.FirstPassDenominator != 4 || limited.Rates.FirstPassNumerator != 4 || limited.Rates.FirstPass == nil || *limited.Rates.FirstPass != 1 {
		t.Fatalf("full first_pass = %+v", limited.Rates)
	}
	if limited.Rates.MedianTimeToLandSeconds != 25 {
		t.Fatalf("full median_time_to_land_seconds = %d, want 25", limited.Rates.MedianTimeToLandSeconds)
	}
	landedDurations := reportFindHistogram(t, limited.Performance.Histograms, "devflow_segment_duration_seconds", map[string]string{"kind": "segment", "outcome": "landed"})
	if landedDurations.Count != 4 {
		t.Fatalf("segment duration histogram count = %d, want 4", landedDurations.Count)
	}
	breakageDurations := reportFindHistogram(t, limited.Performance.Histograms, "devflow_breakage_duration_seconds", map[string]string{})
	reportAssertHistogram(t, breakageDurations, []uint64{0, 3, 4, 4, 4, 4, 4, 4}, 1000, 220, 480, 588)

	full, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
		Limit:  "10",
	})
	if err != nil {
		t.Fatalf("Report full: %v", err)
	}
	if len(full.Landed) != 4 || len(full.Voided) != 4 || len(full.Breakages) != 4 {
		t.Fatalf("full lists = %d/%d/%d, want 4/4/4", len(full.Landed), len(full.Voided), len(full.Breakages))
	}
	if full.HasMore != (ReportHasMore{}) {
		t.Fatalf("full has_more = %+v, want false", full.HasMore)
	}
}

// TestReportAggregateCoversFullWindowBeyondLimit checks full-window aggregates stay complete while report lists remain limited.
func TestReportAggregateCoversFullWindowBeyondLimit(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	reportTestCreateTarget(t, svc, db, "release", nil, "")
	reportTestCreateTarget(t, svc, db, "integ/next", nil, "")
	to := reportTestNow
	from := to.Add(-2 * time.Hour)
	const count = 210

	for i := 1; i <= count; i++ {
		ended := from.Add(time.Duration(i) * time.Second)
		duration := time.Duration(i) * time.Second
		reportTestInsertSegment(t, svc, db, segmentRow{
			Target:     "main",
			State:      "landed",
			AcceptedAt: ended.Add(-duration),
			Ended:      reportTestTimePtr(ended),
		})
	}
	outOfWindowEnded := from.Add(-time.Minute)
	reportTestInsertSegment(t, svc, db, segmentRow{
		Target:     "main",
		State:      "landed",
		AcceptedAt: outOfWindowEnded.Add(-999 * time.Second),
		Ended:      reportTestTimePtr(outOfWindowEnded),
	})
	reportTestInsertSegment(t, svc, db, segmentRow{
		Target:     "release",
		State:      "landed",
		AcceptedAt: from.Add(5*time.Second - 5000*time.Second),
		Ended:      reportTestTimePtr(from.Add(5 * time.Second)),
	})

	drafts := make([]EventDraft, 0, count*3+4)
	for i := 1; i <= count; i++ {
		at := from.Add(time.Duration(i) * time.Second)
		reason := "cancelled"
		if i <= 10 {
			reason = "tail_only"
		}
		drafts = append(drafts, EventDraft{Type: "segment_voided", At: at, Payload: map[string]any{
			"segment_id":    10000 + i,
			"reason":        reason,
			"reason_detail": fmt.Sprintf("void-%d", i),
			"by":            "tester",
			"next_base":     "base",
		}})
		since := from.Add(time.Duration(i) * time.Second)
		drafts = append(drafts, EventDraft{Type: "target_breakage_opened", At: since, Payload: TargetBreakageOpenedPayload{
			Target:     "main",
			Since:      since,
			Failing:    []FailureCheck{{Check: fmt.Sprintf("check-%d", i), Tests: []string{}}},
			LastPassed: "last",
		}})
		if i%10 != 0 {
			closedAt := since.Add(time.Duration(i) * time.Second)
			drafts = append(drafts, EventDraft{Type: "target_breakage_closed", At: closedAt, Payload: TargetBreakageClosedPayload{
				Target:   "main",
				Since:    since,
				ClosedAt: closedAt,
				FixedBy:  FixedBy{SegmentID: int64(i), Head: fmt.Sprintf("fix-%d", i)},
			}})
		}
	}
	drafts = append(drafts, EventDraft{Type: "segment_voided", At: from.Add(-time.Second), Payload: map[string]any{
		"segment_id":    20001,
		"reason":        "out_of_window",
		"reason_detail": "outside",
		"by":            "tester",
		"next_base":     "base",
	}})
	outSince := from.Add(-100 * time.Second)
	outClosed := from.Add(-10 * time.Second)
	drafts = append(drafts,
		EventDraft{Type: "target_breakage_opened", At: outSince, Payload: TargetBreakageOpenedPayload{
			Target: "main", Since: outSince, Failing: []FailureCheck{{Check: "old", Tests: []string{}}}, LastPassed: "last",
		}},
		EventDraft{Type: "target_breakage_closed", At: outClosed, Payload: TargetBreakageClosedPayload{
			Target: "main", Since: outSince, ClosedAt: outClosed, FixedBy: FixedBy{SegmentID: 1, Head: "old-fix"},
		}},
	)
	reportTestAppendEvents(t, svc, db, "main", drafts...)

	otherSince := from.Add(30 * time.Second)
	reportTestAppendEvents(t, svc, db, "release",
		EventDraft{Type: "segment_voided", At: otherSince, Payload: map[string]any{
			"segment_id": 30001, "reason": "other_target", "reason_detail": "other", "by": "tester", "next_base": "base",
		}},
		EventDraft{Type: "target_breakage_opened", At: otherSince, Payload: TargetBreakageOpenedPayload{
			Target: "release", Since: otherSince, Failing: []FailureCheck{{Check: "other", Tests: []string{}}}, LastPassed: "last",
		}},
	)

	req := ReportRequest{Target: "main", Since: from.Format(time.RFC3339Nano)}
	response, aggregate, err := svc.ReportWithAggregate(context.Background(), req)
	if err != nil {
		t.Fatalf("ReportWithAggregate: %v", err)
	}
	if len(response.Landed) != 200 || len(response.Voided) != 200 || len(response.Breakages) != 200 {
		t.Fatalf("limited list lengths = %d/%d/%d, want 200/200/200", len(response.Landed), len(response.Voided), len(response.Breakages))
	}
	if !response.HasMore.Landed || !response.HasMore.Voided || !response.HasMore.Breakages {
		t.Fatalf("has_more = %+v, want all true", response.HasMore)
	}
	if len(aggregate.LandedDurations) != count {
		t.Fatalf("len(aggregate.LandedDurations) = %d, want %d", len(aggregate.LandedDurations), count)
	}
	durations := slices.Clone(aggregate.LandedDurations)
	slices.Sort(durations)
	for i, duration := range durations {
		if duration != int64(i+1) {
			t.Fatalf("aggregate.LandedDurations[%d] = %d, want %d", i, duration, i+1)
		}
	}
	if response.Rates.MedianTimeToLandSeconds != 105 {
		t.Errorf("rates.median_time_to_land_seconds = %d, want 105", response.Rates.MedianTimeToLandSeconds)
	}
	if response.Rates.FirstPassDenominator != count {
		t.Errorf("rates.first_pass_denominator = %d, want %d", response.Rates.FirstPassDenominator, count)
	}
	if len(aggregate.LandedDurations) != int(response.Rates.FirstPassDenominator) {
		t.Errorf("len(LandedDurations) = %d, want first_pass_denominator %d", len(aggregate.LandedDurations), response.Rates.FirstPassDenominator)
	}
	wantVoided := map[string]int{"cancelled": 200, "tail_only": 10}
	if !reflect.DeepEqual(aggregate.VoidedByReason, wantVoided) {
		t.Errorf("VoidedByReason = %v, want %v", aggregate.VoidedByReason, wantVoided)
	}
	if aggregate.OpenBreakages != 21 {
		t.Errorf("OpenBreakages = %d, want 21", aggregate.OpenBreakages)
	}
	if aggregate.BreakageSeconds != 19845 {
		t.Errorf("BreakageSeconds = %d, want 19845", aggregate.BreakageSeconds)
	}

	truncatedDurations := make([]int64, 0, len(response.Landed))
	for _, item := range response.Landed {
		truncatedDurations = append(truncatedDurations, item.DurationSeconds)
	}
	if oldMedian := reportMedianIntSeconds(truncatedDurations); oldMedian == response.Rates.MedianTimeToLandSeconds {
		t.Errorf("truncated list median = %d, want different from full median %d", oldMedian, response.Rates.MedianTimeToLandSeconds)
	}
	truncatedVoided := make(map[string]int)
	for _, item := range response.Voided {
		truncatedVoided[item.Reason]++
	}
	if reflect.DeepEqual(truncatedVoided, aggregate.VoidedByReason) {
		t.Errorf("truncated voided reasons = %v, want different from full aggregate", truncatedVoided)
	}
	if truncatedVoided["tail_only"] != 0 {
		t.Errorf("truncated voided reasons = %v, want no tail_only", truncatedVoided)
	}
	truncatedOpen := 0
	var truncatedBreakageSeconds int64
	for _, item := range response.Breakages {
		if item.ClosedAt == nil {
			truncatedOpen++
			continue
		}
		if elapsed := item.ClosedAt.Sub(item.Since); elapsed > 0 {
			truncatedBreakageSeconds += int64(elapsed / time.Second)
		}
	}
	if truncatedOpen == aggregate.OpenBreakages || truncatedBreakageSeconds == aggregate.BreakageSeconds {
		t.Errorf("truncated breakages open/seconds = %d/%d, want different from full %d/%d",
			truncatedOpen, truncatedBreakageSeconds, aggregate.OpenBreakages, aggregate.BreakageSeconds)
	}

	reportOnly, err := svc.Report(context.Background(), req)
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if !reflect.DeepEqual(reportOnly, response) {
		t.Errorf("Report response differs from ReportWithAggregate response")
	}
	raw, err := json.Marshal(reportOnly)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	var decoded map[string]any
	if unmarshalErr := json.Unmarshal(raw, &decoded); unmarshalErr != nil {
		t.Fatalf("unmarshal report: %v", unmarshalErr)
	}
	for _, key := range []string{"aggregate", "landed_durations", "voided_by_reason", "open_breakages", "breakage_seconds"} {
		if _, ok := decoded[key]; ok {
			t.Errorf("report JSON contains aggregate key %q", key)
		}
	}

	idleResponse, idleAggregate, err := svc.ReportWithAggregate(context.Background(), ReportRequest{
		Target: "integ/next",
		Since:  from.Format(time.RFC3339Nano),
	})
	if err != nil {
		t.Fatalf("ReportWithAggregate idle: %v", err)
	}
	if len(idleResponse.Landed) != 0 || len(idleResponse.Voided) != 0 || len(idleResponse.Breakages) != 0 {
		t.Errorf("idle lists = %d/%d/%d, want empty", len(idleResponse.Landed), len(idleResponse.Voided), len(idleResponse.Breakages))
	}
	if len(idleAggregate.LandedDurations) != 0 || len(idleAggregate.VoidedByReason) != 0 ||
		idleAggregate.VoidedByReason == nil || idleAggregate.OpenBreakages != 0 || idleAggregate.BreakageSeconds != 0 {
		t.Errorf("idle aggregate = %+v, want zero with empty map", idleAggregate)
	}
}

// TestReportProjectIsolation checks two projects with the same target name and
// overlapping external identifiers never include each other's data in reports.
func TestReportProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	svcA, _, _ := reportTestServiceOnDB(t, db, 7, "acme/one")
	svcB, _, _ := reportTestServiceOnDB(t, db, 8, "acme/two")
	if svcA.repoKey() == svcB.repoKey() {
		t.Fatalf("project keys = %q and %q, want distinct", svcA.repoKey(), svcB.repoKey())
	}
	reportTestCreateTarget(t, svcA, db, "main", nil, "")
	reportTestCreateTarget(t, svcB, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)

	segA := reportTestInsertSegment(t, svcA, db, segmentRow{
		Target:     "main",
		State:      "landed",
		AcceptedAt: from.Add(10 * time.Minute),
		Ended:      reportTestTimePtr(from.Add(15 * time.Minute)),
	})
	runAStart := from.Add(11 * time.Minute)
	runAEnd := from.Add(12 * time.Minute)
	runA := reportTestCreateRun(t, svcA, db, segA.ID, runRow{
		GitHubRunID: 5001,
		RunAttempt:  1,
		Verdict:     "passed",
		Started:     &runAStart,
		Ended:       &runAEnd,
	})
	reportTestInsertCheckRun(t, svcA, db, checkRunRow{
		RunID:      reportTestInt64Ptr(runA.ID),
		SegmentID:  segA.ID,
		CheckRunID: 9001,
		Name:       "unit",
		Conclusion: "success",
		Started:    reportTestTimePtr(from.Add(11*time.Minute + 30*time.Second)),
		Completed:  reportTestTimePtr(from.Add(13*time.Minute + 10*time.Second)),
	})
	reportTestAppendEvents(t, svcA, db, "main",
		EventDraft{Type: "segment_accepted", At: from.Add(5 * time.Minute), Payload: map[string]any{
			"segment_id": segA.ID, "kind": "urgent",
		}},
		EventDraft{Type: "segment_retry_requested", At: from.Add(6 * time.Minute), Payload: map[string]any{
			"segment_id": 9999, "requested_by": "tester", "run_ids": []int64{1},
		}},
	)

	segB := reportTestInsertSegment(t, svcB, db, segmentRow{
		Target:     "main",
		State:      "landed",
		AcceptedAt: from.Add(20 * time.Minute),
		Ended:      reportTestTimePtr(from.Add(30 * time.Minute)),
	})
	runBStart := from.Add(21 * time.Minute)
	runBEnd := from.Add(25 * time.Minute)
	runB := reportTestCreateRun(t, svcB, db, segB.ID, runRow{
		GitHubRunID: 5001,
		RunAttempt:  1,
		Verdict:     "failed",
		Started:     &runBStart,
		Ended:       &runBEnd,
	})
	reportTestInsertCheckRun(t, svcB, db, checkRunRow{
		RunID:      reportTestInt64Ptr(runB.ID),
		SegmentID:  segB.ID,
		CheckRunID: 9001,
		Name:       "unit",
		Conclusion: "failure",
		Started:    reportTestTimePtr(from.Add(21 * time.Minute)),
		Completed:  reportTestTimePtr(from.Add(24*time.Minute + 20*time.Second)),
	})
	reportTestAppendEvents(t, svcB, db, "main",
		EventDraft{Type: "segment_accepted", At: from.Add(7 * time.Minute), Payload: map[string]any{
			"segment_id": segB.ID, "kind": "segment",
		}},
		EventDraft{Type: "segment_voided", At: from.Add(35 * time.Minute), Payload: map[string]any{
			"segment_id": segB.ID, "reason": "cancelled", "reason_detail": "only-b",
		}},
	)

	respA, err := svcA.Report(context.Background(), ReportRequest{Target: "main", Since: from.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("Report A: %v", err)
	}
	if len(respA.Landed) != 1 || respA.Landed[0].SegmentID != segA.ID || respA.Landed[0].DurationSeconds != 300 {
		t.Fatalf("project A landed = %+v, want segment %d duration 300", respA.Landed, segA.ID)
	}
	if len(respA.Voided) != 0 {
		t.Fatalf("project A voided = %+v, want none", respA.Voided)
	}
	if respA.Checks != (ReportChecks{Runs: 1, Passed: 1, Failed: 0, MedianRunSeconds: 60}) {
		t.Fatalf("project A checks = %+v, want 1 passed run median 60", respA.Checks)
	}
	if respA.Rates.FirstPassNumerator != 1 || respA.Rates.FirstPassDenominator != 1 || respA.Rates.FirstPass == nil || *respA.Rates.FirstPass != 1 {
		t.Fatalf("project A rates = %+v, want first pass 1/1", respA.Rates)
	}
	if respA.Retries != 1 || respA.UrgentInserts != 1 {
		t.Fatalf("project A counters = %d/%d, want 1/1", respA.Retries, respA.UrgentInserts)
	}
	if want := []ReportJob{{Name: "unit", Runs: 1, Passed: 1, Failed: 0, MedianSeconds: 100, P90Seconds: 100}}; !reflect.DeepEqual(respA.Performance.Jobs, want) {
		t.Fatalf("project A jobs = %+v, want %+v", respA.Performance.Jobs, want)
	}

	respB, err := svcB.Report(context.Background(), ReportRequest{Target: "main", Since: from.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("Report B: %v", err)
	}
	if len(respB.Landed) != 1 || respB.Landed[0].SegmentID != segB.ID || respB.Landed[0].DurationSeconds != 600 {
		t.Fatalf("project B landed = %+v, want segment %d duration 600", respB.Landed, segB.ID)
	}
	if len(respB.Voided) != 1 || respB.Voided[0].SegmentID != segB.ID || respB.Voided[0].ReasonDetail != "only-b" {
		t.Fatalf("project B voided = %+v, want only-b", respB.Voided)
	}
	if respB.Checks != (ReportChecks{Runs: 1, Passed: 0, Failed: 1, MedianRunSeconds: 240}) {
		t.Fatalf("project B checks = %+v, want 1 failed run median 240", respB.Checks)
	}
	if respB.Rates.FirstPassNumerator != 0 || respB.Rates.FirstPassDenominator != 1 || respB.Rates.FirstPass == nil || *respB.Rates.FirstPass != 0 {
		t.Fatalf("project B rates = %+v, want first pass 0/1", respB.Rates)
	}
	if respB.Retries != 0 || respB.UrgentInserts != 0 {
		t.Fatalf("project B counters = %d/%d, want 0/0", respB.Retries, respB.UrgentInserts)
	}
	if want := []ReportJob{{Name: "unit", Runs: 1, Passed: 0, Failed: 1, MedianSeconds: 200, P90Seconds: 200}}; !reflect.DeepEqual(respB.Performance.Jobs, want) {
		t.Fatalf("project B jobs = %+v, want %+v", respB.Performance.Jobs, want)
	}
}

// TestReportHistogramCheckRunDurations checks check run histograms, result labels, cumulative buckets, +Inf, sums, and quantiles.
func TestReportHistogramCheckRunDurations(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)
	seg := reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "checking",
		AcceptedAt: from.Add(time.Minute),
	})
	ended := from.Add(10 * time.Minute)
	addRun := func(duration time.Duration, verdict, conclusion string, runEnd time.Time) {
		reportTestCreateRun(t, svc, db, seg.ID, runRow{
			Verdict:    verdict,
			Conclusion: conclusion,
			Started:    reportTestTimePtr(runEnd.Add(-duration)),
			Ended:      reportTestTimePtr(runEnd),
		})
	}
	for _, seconds := range []int{1, 2, 3, 4, 5} {
		addRun(time.Duration(seconds)*time.Second, "passed", "success", ended)
	}
	addRun(10*time.Second, "failed", "timed_out", ended)
	addRun(8000*time.Second, "", "failure", ended)
	addRun(20*time.Second, "other", "neutral", ended)
	addRun(999*time.Second, "passed", "success", from.Add(-time.Second))

	response, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	passed := reportFindHistogram(t, response.Performance.Histograms, "devflow_check_run_duration_seconds", map[string]string{"result": "passed"})
	reportAssertHistogram(t, passed, []uint64{5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5}, 15, 2.5, 4.5, 4.95)
	failed := reportFindHistogram(t, response.Performance.Histograms, "devflow_check_run_duration_seconds", map[string]string{"result": "failed"})
	reportAssertHistogram(t, failed, []uint64{0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2}, 8010, 15, 7200, 7200)
	other := reportFindHistogram(t, response.Performance.Histograms, "devflow_check_run_duration_seconds", map[string]string{"result": "other"})
	reportAssertHistogram(t, other, []uint64{0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 20, 22.5, 28.5, 29.85)
	wantChecks := ReportChecks{Runs: 8, Passed: 5, Failed: 2, MedianRunSeconds: 4}
	if response.Checks != wantChecks {
		t.Fatalf("checks = %+v, want %+v", response.Checks, wantChecks)
	}
}

// TestReportJobsGroupingAndSorting checks job grouping, non-Actions classification, ordering, timings, and check duration histograms.
func TestReportJobsGroupingAndSorting(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	to := reportTestNow
	from := to.Add(-time.Hour)
	seg := reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "checking",
		AcceptedAt: to.Add(-3 * time.Hour),
	})
	run := reportTestCreateRun(t, svc, db, seg.ID, runRow{
		Verdict: "passed",
		Started: reportTestTimePtr(to.Add(-90 * time.Minute)),
		Ended:   reportTestTimePtr(to.Add(-80 * time.Minute)),
	})

	addCheck := func(name, conclusion, state string, duration time.Duration, completed time.Time) {
		reportTestInsertCheckRun(t, svc, db, checkRunRow{
			RunID:      reportTestInt64Ptr(run.ID),
			SegmentID:  seg.ID,
			Name:       name,
			Conclusion: conclusion,
			State:      state,
			Started:    reportTestTimePtr(completed.Add(-duration)),
			Completed:  reportTestTimePtr(completed),
		})
	}
	addCheck("unit", "success", "", 100*time.Second, from.Add(10*time.Minute))
	addCheck("unit", "failure", "", 200*time.Second, from.Add(12*time.Minute))
	addCheck("unit", "neutral", "", 300*time.Second, from.Add(14*time.Minute))
	addCheck("unit", "success", "", 500*time.Second, from.Add(-time.Nanosecond))
	addCheck("unit", "success", "", 600*time.Second, to.Add(time.Nanosecond))
	addCheck("lint", "success", "", 50*time.Second, from.Add(20*time.Minute))
	addCheck("lint", "success", "", 60*time.Second, from.Add(22*time.Minute))
	addCheck("docs", "", "success", 30*time.Second, from)
	addCheck("docs", "", "failure", 45*time.Second, to)
	addCheck("alpha", "success", "", 55*time.Second, from.Add(25*time.Minute))

	response, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	wantJobs := []ReportJob{
		{Name: "unit", Runs: 3, Passed: 1, Failed: 1, MedianSeconds: 200, P90Seconds: 280},
		{Name: "alpha", Runs: 1, Passed: 1, Failed: 0, MedianSeconds: 55, P90Seconds: 55},
		{Name: "lint", Runs: 2, Passed: 2, Failed: 0, MedianSeconds: 55, P90Seconds: 59},
		{Name: "docs", Runs: 2, Passed: 1, Failed: 1, MedianSeconds: 37, P90Seconds: 43},
	}
	if !reflect.DeepEqual(response.Performance.Jobs, wantJobs) {
		t.Fatalf("jobs = %+v, want %+v", response.Performance.Jobs, wantJobs)
	}

	passed := reportFindHistogram(t, response.Performance.Histograms, "devflow_check_duration_seconds", map[string]string{"result": "passed"})
	reportAssertHistogram(t, passed, []uint64{0, 0, 1, 4, 5, 5, 5, 5, 5, 5, 5, 5}, 295, 45, 90, 117)
	failed := reportFindHistogram(t, response.Performance.Histograms, "devflow_check_duration_seconds", map[string]string{"result": "failed"})
	reportAssertHistogram(t, failed, []uint64{0, 0, 0, 1, 1, 2, 2, 2, 2, 2, 2, 2}, 245, 60, 264, 296.4)
	other := reportFindHistogram(t, response.Performance.Histograms, "devflow_check_duration_seconds", map[string]string{"result": "other"})
	reportAssertHistogram(t, other, []uint64{0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1}, 300, 210, 282, 298.2)
}

// TestReportHistogramWaitAndSegmentDurations checks check wait, land wait, and segment duration histograms across kinds and outcomes.
func TestReportHistogramWaitAndSegmentDurations(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	to := reportTestNow
	from := to.Add(-time.Hour)
	at := func(offset time.Duration) time.Time { return from.Add(offset) }

	seg1 := reportTestInsertSegment(t, svc, db, segmentRow{
		Kind:       "segment",
		State:      "landed",
		AcceptedAt: at(0),
		Ended:      reportTestTimePtr(at(50 * time.Second)),
	})
	seg2 := reportTestInsertSegment(t, svc, db, segmentRow{
		Kind:       "urgent",
		State:      "landed",
		AcceptedAt: at(5 * time.Minute),
		Ended:      reportTestTimePtr(at(6*time.Minute + 25*time.Second)),
	})
	reportTestInsertSegment(t, svc, db, segmentRow{
		Kind:       "segment",
		State:      "voided",
		AcceptedAt: at(10 * time.Minute),
		Ended:      reportTestTimePtr(at(10*time.Minute + 40*time.Second)),
	})
	reportTestInsertSegment(t, svc, db, segmentRow{
		Kind:       "urgent",
		State:      "voided",
		AcceptedAt: at(15 * time.Minute),
		Ended:      reportTestTimePtr(at(15*time.Minute + 45*time.Second)),
	})
	seg5 := reportTestInsertSegment(t, svc, db, segmentRow{
		Kind:       "segment",
		State:      "landed",
		AcceptedAt: at(-90 * time.Minute),
		Ended:      reportTestTimePtr(at(-60 * time.Minute)),
	})
	seg6 := reportTestInsertSegment(t, svc, db, segmentRow{
		Kind:       "segment",
		State:      "checking",
		AcceptedAt: at(20 * time.Minute),
	})

	reportTestCreateRun(t, svc, db, seg1.ID, runRow{
		Verdict: "passed",
		Started: reportTestTimePtr(at(2 * time.Second)),
		Ended:   reportTestTimePtr(at(12 * time.Second)),
	})
	reportTestCreateRun(t, svc, db, seg2.ID, runRow{
		Verdict: "passed",
		Started: reportTestTimePtr(at(5*time.Minute + 10*time.Second)),
		Ended:   reportTestTimePtr(at(5*time.Minute + 20*time.Second)),
	})
	reportTestCreateRun(t, svc, db, seg6.ID, runRow{
		Verdict: "passed",
		Started: reportTestTimePtr(to.Add(5 * time.Minute)),
		Ended:   reportTestTimePtr(to.Add(6 * time.Minute)),
	})
	reportTestAppendEvents(t, svc, db, "main",
		EventDraft{Type: "segment_passed", At: at(20 * time.Second), Payload: map[string]any{"segment_id": seg1.ID}},
		EventDraft{Type: "segment_passed", At: at(5*time.Minute + 25*time.Second), Payload: map[string]any{"segment_id": seg2.ID}},
		EventDraft{Type: "segment_passed", At: at(-65 * time.Minute), Payload: map[string]any{"segment_id": seg5.ID}},
	)

	response, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	shortCounts2 := []uint64{0, 1, 1, 1, 1, 1, 1, 1, 1, 1}
	shortCounts10 := []uint64{0, 0, 1, 1, 1, 1, 1, 1, 1, 1}
	waitSegment := reportFindHistogram(t, response.Performance.Histograms, "devflow_check_wait_seconds", map[string]string{"kind": "segment"})
	reportAssertHistogram(t, waitSegment, shortCounts2, 2, 3, 4.6, 4.96)
	waitUrgent := reportFindHistogram(t, response.Performance.Histograms, "devflow_check_wait_seconds", map[string]string{"kind": "urgent"})
	reportAssertHistogram(t, waitUrgent, shortCounts10, 10, 10, 14, 14.9)

	landWait := reportFindHistogram(t, response.Performance.Histograms, "devflow_land_wait_seconds", map[string]string{})
	reportAssertHistogram(t, landWait, []uint64{0, 0, 0, 1, 2, 2, 2, 2, 2, 2}, 90, 30, 54, 59.4)

	segmentLanded := reportFindHistogram(t, response.Performance.Histograms, "devflow_segment_duration_seconds", map[string]string{"kind": "segment", "outcome": "landed"})
	reportAssertHistogram(t, segmentLanded, []uint64{0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 50, 45, 57, 59.7)
	urgentLanded := reportFindHistogram(t, response.Performance.Histograms, "devflow_segment_duration_seconds", map[string]string{"kind": "urgent", "outcome": "landed"})
	reportAssertHistogram(t, urgentLanded, []uint64{0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1}, 85, 90, 114, 119.4)
	segmentVoided := reportFindHistogram(t, response.Performance.Histograms, "devflow_segment_duration_seconds", map[string]string{"kind": "segment", "outcome": "voided"})
	reportAssertHistogram(t, segmentVoided, []uint64{0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 40, 45, 57, 59.7)
	urgentVoided := reportFindHistogram(t, response.Performance.Histograms, "devflow_segment_duration_seconds", map[string]string{"kind": "urgent", "outcome": "voided"})
	reportAssertHistogram(t, urgentVoided, []uint64{0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 45, 45, 57, 59.7)
}

// TestReportHistogramFailureWaitActions checks failure wait samples for every action label and window completion boundaries.
func TestReportHistogramFailureWaitActions(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	to := reportTestNow
	from := to.Add(-time.Hour)
	base := from.Add(5 * time.Minute)

	type actionCase struct {
		segmentID int64
		action    string
		reason    string
		wait      time.Duration
	}
	cases := []actionCase{
		{101, "retry", "", 10 * time.Second},
		{102, "accept", "", 20 * time.Second},
		{103, "cancel", "cancelled", 30 * time.Second},
		{104, "timeout", "timeout", 40 * time.Second},
		{105, "superseded", "superseded", 50 * time.Second},
		{106, "urgent_insert", "urgent_insert", 60 * time.Second},
		{107, "target_changed", "target_changed", 70 * time.Second},
		{108, "branch_changed", "branch_changed", 80 * time.Second},
		{109, "target_missing", "target_missing", 90 * time.Second},
	}
	drafts := make([]EventDraft, 0, len(cases)*2+5)
	for _, tc := range cases {
		failedAt := base
		closedAt := base.Add(tc.wait)
		drafts = append(drafts, EventDraft{Type: "segment_failed", At: failedAt, Payload: map[string]any{"segment_id": tc.segmentID}})
		switch tc.action {
		case "retry":
			drafts = append(drafts, EventDraft{Type: "segment_retry_requested", At: closedAt, Payload: map[string]any{
				"segment_id": tc.segmentID, "requested_by": "tester", "run_ids": []int64{1, 2},
			}})
		case "accept":
			drafts = append(drafts, EventDraft{Type: "segment_passed", At: closedAt, Payload: map[string]any{
				"segment_id": tc.segmentID, "accepted_failure": true, "reason": "known",
			}})
		default:
			drafts = append(drafts, EventDraft{Type: "segment_voided", At: closedAt, Payload: map[string]any{
				"segment_id": tc.segmentID, "reason": tc.reason, "reason_detail": "detail", "by": "system",
			}})
		}
	}
	drafts = append(drafts,
		EventDraft{Type: "segment_failed", At: base, Payload: map[string]any{"segment_id": 110}},
		EventDraft{Type: "segment_failed", At: from.Add(-10 * time.Second), Payload: map[string]any{"segment_id": 111}},
		EventDraft{Type: "segment_voided", At: from.Add(5 * time.Second), Payload: map[string]any{
			"segment_id": 111, "reason": "cancelled", "reason_detail": "cancel", "by": "tester",
		}},
		EventDraft{Type: "segment_failed", At: to.Add(-5 * time.Second), Payload: map[string]any{"segment_id": 112}},
		EventDraft{Type: "segment_retry_requested", At: to.Add(time.Second), Payload: map[string]any{
			"segment_id": 112, "requested_by": "tester", "run_ids": []int64{3},
		}},
	)
	reportTestAppendEvents(t, svc, db, "main", drafts...)

	response, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	for _, tc := range cases {
		histogram := reportFindHistogram(t, response.Performance.Histograms, "devflow_failure_wait_seconds", map[string]string{"action": tc.action})
		wantCount := uint64(1)
		wantSum := tc.wait.Seconds()
		if tc.action == "cancel" {
			wantCount = 2
			wantSum = 45
		}
		if uint64(histogram.Count) != wantCount {
			t.Fatalf("action %s count = %d, want %d", tc.action, histogram.Count, wantCount)
		}
		reportAssertClose(t, "action "+tc.action+" sum", histogram.SumSeconds, wantSum)
	}
	retry := reportFindHistogram(t, response.Performance.Histograms, "devflow_failure_wait_seconds", map[string]string{"action": "retry"})
	reportAssertHistogram(t, retry, []uint64{0, 0, 1, 1, 1, 1, 1, 1, 1, 1}, 10, 10, 14, 14.9)
	cancel := reportFindHistogram(t, response.Performance.Histograms, "devflow_failure_wait_seconds", map[string]string{"action": "cancel"})
	reportAssertHistogram(t, cancel, []uint64{0, 0, 1, 2, 2, 2, 2, 2, 2, 2}, 45, 15, 27, 29.7)
}

// TestReportDefaultLimit checks the default limit caps a list at 200 entries while aggregates remain complete.
func TestReportDefaultLimit(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	to := reportTestNow
	from := to.Add(-time.Hour)
	start := from.Add(10 * time.Minute)
	rows := make([]segmentRow, 0, 201)
	for i := 0; i < 201; i++ {
		ended := start.Add(time.Duration(i) * time.Second)
		rows = append(rows, segmentRow{
			Repo:        svc.repoKey(),
			Target:      "main",
			Branch:      fmt.Sprintf("train/main/default-%d", i),
			Kind:        "segment",
			Base:        fmt.Sprintf("base-%d", i),
			Head:        fmt.Sprintf("head-%d", i),
			RequestedBy: "tester",
			State:       "landed",
			AcceptedAt:  ended.Add(-10 * time.Second),
			Ended:       reportTestTimePtr(ended),
		})
	}
	if err := db.Table("train_segments").Create(&rows).Error; err != nil {
		t.Fatalf("batch inserting segments: %v", err)
	}
	response, err := svc.Report(context.Background(), ReportRequest{
		Target: "main",
		Since:  from.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	if len(response.Landed) != 200 || !response.HasMore.Landed {
		t.Fatalf("landed len=%d has_more=%v, want 200 and true", len(response.Landed), response.HasMore.Landed)
	}
	if response.Rates.FirstPassDenominator != 201 || response.Rates.MedianTimeToLandSeconds != 10 {
		t.Fatalf("full aggregates = %+v, want denominator 201 and median 10", response.Rates)
	}
}

// TestReportReadOnly checks reporting leaves every table row unchanged.
func TestReportReadOnly(t *testing.T) {
	svc, db, _ := newReportTestService(t)
	reportTestCreateTarget(t, svc, db, "main", nil, "")
	from := reportTestNow.Add(-time.Hour)
	seg := reportTestInsertSegment(t, svc, db, segmentRow{
		State:      "landed",
		AcceptedAt: from,
		Ended:      reportTestTimePtr(from.Add(30 * time.Second)),
	})
	run := reportTestCreateRun(t, svc, db, seg.ID, runRow{
		Verdict: "passed",
		Started: reportTestTimePtr(from.Add(time.Second)),
		Ended:   reportTestTimePtr(from.Add(10 * time.Second)),
	})
	reportTestInsertCheckRun(t, svc, db, checkRunRow{
		RunID:      reportTestInt64Ptr(run.ID),
		SegmentID:  seg.ID,
		Name:       "unit",
		Conclusion: "success",
		Started:    reportTestTimePtr(from.Add(time.Second)),
		Completed:  reportTestTimePtr(from.Add(10 * time.Second)),
	})
	reportTestAppendEvents(t, svc, db, "main",
		EventDraft{Type: "segment_accepted", At: from, Payload: map[string]any{"segment_id": seg.ID, "kind": "segment"}},
		EventDraft{Type: "segment_passed", At: from.Add(11 * time.Second), Payload: map[string]any{"segment_id": seg.ID}},
	)
	now := reportTestNow
	if _, err := svc.store.insertAction(db, actionRow{
		Repo:     svc.repoKey(),
		Target:   "main",
		Kind:     "land",
		Intent:   "{}",
		Status:   "done",
		Created:  now,
		Finished: &now,
	}); err != nil {
		t.Fatalf("inserting action: %v", err)
	}
	if err := db.Exec(`INSERT INTO train_failures (repo, segment_id, run_id, source, check_name, app_id, context, test, job, conclusion, state, log_url, target_url, evidence, diff_files_json, diff_file_count) VALUES (?, ?, ?, 'check_run', 'unit', 1, '', 'TestX', 'unit', 'failure', '', '', '', '', '', 0)`, svc.repoKey(), seg.ID, run.ID).Error; err != nil {
		t.Fatalf("inserting failure: %v", err)
	}
	before := reportTestTableSnapshot(t, db)
	ctx := context.Background()
	if _, err := svc.Report(ctx, ReportRequest{Target: "main", Since: from.Format(time.RFC3339), Limit: "10"}); err != nil {
		t.Fatalf("Report: %v", err)
	}
	if _, err := svc.Report(ctx, ReportRequest{Target: "main", Since: "bad"}); err == nil {
		t.Fatal("Report with invalid since succeeded")
	}
	after := reportTestTableSnapshot(t, db)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("report modified table rows:\nbefore=%v\nafter=%v", before, after)
	}
}

func reportTestInsertCancelAction(t *testing.T, svc *Service, db *gorm.DB, target string, runID, segmentID int64, status string, fullIntent bool) {
	t.Helper()
	now := reportTestNow
	intent := fmt.Sprintf(`{"run_id":%d,"segment_id":%d}`, runID, segmentID)
	if fullIntent {
		intent = fmt.Sprintf(`{"target":%q,"segment_id":%d,"run_id":%d}`, target, segmentID, runID)
	}
	if _, err := svc.store.insertAction(db, actionRow{
		Repo:     svc.repoKey(),
		Target:   target,
		Kind:     actionKindCancelRun,
		Intent:   intent,
		Status:   status,
		Created:  now.Add(-10 * time.Minute),
		Finished: reportTestTimePtr(now.Add(-9 * time.Minute)),
	}); err != nil {
		t.Fatalf("inserting cancel_run action: %v", err)
	}
}

func reportTestCheckRunDuration(r *ReportResponse) float64 {
	var seconds float64
	for _, histogram := range r.Performance.Histograms {
		if histogram.Name == "devflow_check_run_duration_seconds" {
			seconds += histogram.SumSeconds
		}
	}
	return seconds
}

// TestReportChecksExcludeServiceCancelledRuns checks runs the service cancelled are left out of check counts and durations while other cancelled, successful and post-decision runs remain counted.
func TestReportChecksExcludeServiceCancelledRuns(t *testing.T) {
	t.Run("voided segment with cancel_run action and cancelled run is excluded", func(t *testing.T) {
		svc, db, _ := newReportTestService(t)
		reportTestCreateTarget(t, svc, db, "main", nil, "")
		from := reportTestNow.Add(-time.Hour)
		seg := reportTestInsertSegment(t, svc, db, segmentRow{
			State:      "voided",
			AcceptedAt: from,
			Ended:      reportTestTimePtr(reportTestNow.Add(-10 * time.Minute)),
		})
		run := reportTestCreateRun(t, svc, db, seg.ID, runRow{
			Verdict:    "failed",
			Conclusion: "cancelled",
			Started:    reportTestTimePtr(from.Add(time.Minute)),
			Ended:      reportTestTimePtr(reportTestNow.Add(-9 * time.Minute)),
		})
		reportTestInsertCancelAction(t, svc, db, "main", run.GitHubRunID, seg.ID, "pending", false)
		response, err := svc.Report(context.Background(), ReportRequest{Target: "main", Since: from.Format(time.RFC3339)})
		if err != nil {
			t.Fatalf("Report: %v", err)
		}
		if response.Checks != (ReportChecks{}) {
			t.Fatalf("checks = %+v, want zero", response.Checks)
		}
		for _, result := range []string{"passed", "failed", "other"} {
			histogram := reportFindHistogram(t, response.Performance.Histograms, "devflow_check_run_duration_seconds", map[string]string{"result": result})
			if histogram.Count != 0 || histogram.SumSeconds != 0 {
				t.Fatalf("duration histogram %s = count %d sum %v, want zero", result, histogram.Count, histogram.SumSeconds)
			}
		}
	})

	t.Run("run ending before void timestamp still excluded", func(t *testing.T) {
		svc, db, clk := newReportTestService(t)
		clk.Advance(time.Second)
		reportNow := reportTestNow.Add(time.Second)
		reportTestCreateTarget(t, svc, db, "main", nil, "")
		from := reportNow.Add(-time.Hour)
		segEnd := time.Date(2026, 12, 15, 12, 0, 0, 400_000_000, time.UTC)
		runEnd := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
		seg := reportTestInsertSegment(t, svc, db, segmentRow{
			State:      "voided",
			AcceptedAt: from,
			Ended:      &segEnd,
		})
		run := reportTestCreateRun(t, svc, db, seg.ID, runRow{
			Verdict:    "failed",
			Conclusion: "cancelled",
			Started:    reportTestTimePtr(from.Add(time.Minute)),
			Ended:      &runEnd,
		})
		reportTestInsertCancelAction(t, svc, db, "main", run.GitHubRunID, seg.ID, "done", true)
		response, err := svc.Report(context.Background(), ReportRequest{Target: "main", Since: from.Format(time.RFC3339)})
		if err != nil {
			t.Fatalf("Report: %v", err)
		}
		if response.Checks != (ReportChecks{}) || reportTestCheckRunDuration(&response) != 0 {
			t.Fatalf("checks=%+v duration sum=%v, want zero", response.Checks, reportTestCheckRunDuration(&response))
		}
	})

	t.Run("cancelled run without action is counted failed", func(t *testing.T) {
		svc, db, _ := newReportTestService(t)
		reportTestCreateTarget(t, svc, db, "main", nil, "")
		from := reportTestNow.Add(-time.Hour)
		seg := reportTestInsertSegment(t, svc, db, segmentRow{
			State:      "voided",
			AcceptedAt: from.Add(5 * time.Minute),
			Ended:      reportTestTimePtr(from.Add(10 * time.Minute)),
		})
		reportTestCreateRun(t, svc, db, seg.ID, runRow{
			Verdict:    "failed",
			Conclusion: "cancelled",
			Started:    reportTestTimePtr(from.Add(6 * time.Minute)),
			Ended:      reportTestTimePtr(from.Add(8 * time.Minute)),
		})
		response, err := svc.Report(context.Background(), ReportRequest{Target: "main", Since: from.Format(time.RFC3339)})
		if err != nil {
			t.Fatalf("Report: %v", err)
		}
		if response.Checks.Runs != 1 || response.Checks.Failed != 1 || response.Checks.Passed != 0 {
			t.Fatalf("checks = %+v, want 1 run and 1 failed", response.Checks)
		}
	})

	t.Run("successful run with cancel_run action is counted passed", func(t *testing.T) {
		svc, db, _ := newReportTestService(t)
		reportTestCreateTarget(t, svc, db, "main", nil, "")
		from := reportTestNow.Add(-time.Hour)
		seg := reportTestInsertSegment(t, svc, db, segmentRow{
			State:      "voided",
			AcceptedAt: from.Add(5 * time.Minute),
			Ended:      reportTestTimePtr(from.Add(10 * time.Minute)),
		})
		run := reportTestCreateRun(t, svc, db, seg.ID, runRow{
			Verdict:    "passed",
			Conclusion: "success",
			Started:    reportTestTimePtr(from.Add(6 * time.Minute)),
			Ended:      reportTestTimePtr(from.Add(8 * time.Minute)),
		})
		reportTestInsertCancelAction(t, svc, db, "main", run.GitHubRunID, seg.ID, "done", false)
		response, err := svc.Report(context.Background(), ReportRequest{Target: "main", Since: from.Format(time.RFC3339)})
		if err != nil {
			t.Fatalf("Report: %v", err)
		}
		if response.Checks.Runs != 1 || response.Checks.Passed != 1 || response.Checks.Failed != 0 {
			t.Fatalf("checks = %+v, want 1 run and 1 passed", response.Checks)
		}
	})

	t.Run("landed segment counts run ending after decision as first pass", func(t *testing.T) {
		svc, db, _ := newReportTestService(t)
		reportTestCreateTarget(t, svc, db, "main", nil, "")
		from := reportTestNow.Add(-time.Hour)
		seg := reportTestInsertSegment(t, svc, db, segmentRow{
			State:      "landed",
			AcceptedAt: from.Add(time.Minute),
			Ended:      reportTestTimePtr(from.Add(5 * time.Minute)),
		})
		reportTestCreateRun(t, svc, db, seg.ID, runRow{
			Verdict:    "passed",
			Conclusion: "success",
			Started:    reportTestTimePtr(from.Add(2 * time.Minute)),
			Ended:      reportTestTimePtr(from.Add(8 * time.Minute)),
		})
		response, err := svc.Report(context.Background(), ReportRequest{Target: "main", Since: from.Format(time.RFC3339)})
		if err != nil {
			t.Fatalf("Report: %v", err)
		}
		if response.Checks.Runs != 1 || response.Checks.Passed != 1 {
			t.Fatalf("checks = %+v, want 1 run and 1 passed", response.Checks)
		}
		if response.Rates.FirstPassNumerator != 1 || response.Rates.FirstPassDenominator != 1 || response.Rates.FirstPass == nil {
			t.Fatalf("rates = %+v, want first pass 1/1", response.Rates)
		}
	})
}

// TestReportCheckWaitSkipsRunStartedAfterVoid checks check wait samples are skipped only when both the void and first run_started exist and run_started follows the void by event id.
func TestReportCheckWaitSkipsRunStartedAfterVoid(t *testing.T) {
	cases := []struct {
		name       string
		runStarted bool
		voided     bool
		runAfter   bool
		wantCount  int64
	}{
		{name: "run started after segment voided", runStarted: true, voided: true, runAfter: true, wantCount: 0},
		{name: "run started before segment voided", runStarted: true, voided: true, runAfter: false, wantCount: 1},
		{name: "run_started event missing", runStarted: false, voided: true, runAfter: true, wantCount: 1},
		{name: "segment_voided event missing", runStarted: true, voided: false, runAfter: true, wantCount: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, db, _ := newReportTestService(t)
			reportTestCreateTarget(t, svc, db, "main", nil, "")
			from := reportTestNow.Add(-time.Hour)
			started := from.Add(3 * time.Minute)
			voidedAt := from.Add(5 * time.Minute)
			seg := reportTestInsertSegment(t, svc, db, segmentRow{
				State:      "voided",
				AcceptedAt: from.Add(time.Minute),
				Ended:      reportTestTimePtr(voidedAt),
			})
			reportTestCreateRun(t, svc, db, seg.ID, runRow{
				Verdict: "other",
				Started: reportTestTimePtr(started),
			})
			runStartedDraft := EventDraft{Type: "run_started", At: started, Payload: map[string]any{"segment_id": seg.ID}}
			voidedDraft := EventDraft{Type: "segment_voided", At: voidedAt, Payload: map[string]any{"segment_id": seg.ID, "reason": "cancelled"}}
			var drafts []EventDraft
			switch {
			case tc.runStarted && tc.voided && tc.runAfter:
				drafts = []EventDraft{voidedDraft, runStartedDraft}
			case tc.runStarted && tc.voided:
				drafts = []EventDraft{runStartedDraft, voidedDraft}
			case tc.voided:
				drafts = []EventDraft{voidedDraft}
			case tc.runStarted:
				drafts = []EventDraft{runStartedDraft}
			}
			if len(drafts) > 0 {
				reportTestAppendEvents(t, svc, db, "main", drafts...)
			}
			response, err := svc.Report(context.Background(), ReportRequest{Target: "main", Since: from.Format(time.RFC3339)})
			if err != nil {
				t.Fatalf("Report: %v", err)
			}
			histogram := reportFindHistogram(t, response.Performance.Histograms, "devflow_check_wait_seconds", map[string]string{"kind": "segment"})
			if histogram.Count != tc.wantCount {
				t.Fatalf("check wait count = %d, want %d", histogram.Count, tc.wantCount)
			}
		})
	}
}
