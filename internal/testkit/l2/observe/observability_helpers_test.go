package observe

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

const (
	observabilityRequestsBy  = "observe-l2"
	observabilityInitialTime = "@initial"
)

type observabilityIDs struct {
	nextCheck int64
	nextRun   int64
	nextJob   int64
	nextSuite int64
}

func newObservabilityIDs() *observabilityIDs {
	return &observabilityIDs{
		nextCheck: 510000,
		nextRun:   520000,
		nextJob:   530000,
		nextSuite: 540000,
	}
}

func (ids *observabilityIDs) alloc() (checkID, runID, jobID, suiteID int64) {
	ids.nextCheck++
	ids.nextRun++
	ids.nextJob++
	ids.nextSuite++
	return ids.nextCheck, ids.nextRun, ids.nextJob, ids.nextSuite
}

func observabilityIntPtr(value int) *int {
	return &value
}

func observabilityTrainConfig(update func(*trainsvc.Config)) testkit.Option {
	return testkit.WithTrainConfig(func(c *trainsvc.Config) {
		c.PollInterval = observeL2PollInterval
		c.CleanupInterval = observeL2PollInterval
		c.AllowedTargets = []string{
			observeL2TargetMain,
			observeL2TargetRelease,
			observeL2AllowedPatterns,
		}
		if update != nil {
			update(c)
		}
	})
}

// observabilityStartFixtureWithSetup prepares fake GitHub state for each
// project before the fixture's first train sync, while still using the shared
// 3.5 project fixture for repositories, registration and initial syncs.
func observabilityStartFixtureWithSetup(
	t *testing.T,
	projects []string,
	configure func(*host.Config),
	setup func(*testkit.Harness, string),
	opts ...testkit.Option,
) *observeL2Fixture {
	t.Helper()
	h := startObserveL2Harness(t, func(c *host.Config) {
		observeL2EnableConfig(c)
		if configure != nil {
			configure(c)
		}
	}, opts...)
	for _, name := range projects {
		h.Repo(name)
		if setup != nil {
			setup(h, name)
		}
	}
	f := &observeL2Fixture{
		t:        t,
		H:        h,
		HTTP:     newObserveL2HTTP(t, h),
		projects: make(map[string]*observeL2Project, len(projects)),
	}
	for _, name := range projects {
		p := f.addProject(name)
		f.order = append(f.order, p)
		switch name {
		case observeL2ProjectA:
			f.A = p
		case observeL2ProjectB:
			f.B = p
		}
	}
	return f
}

func observabilityMakeRepoPrivate(t testing.TB, h *testkit.Harness, project string) {
	t.Helper()
	repo := h.Repo(project)
	details, ok := h.GitHub().RepoDetails(project)
	if !ok {
		t.Fatalf("observe l2: RepoDetails(%q) is missing", project)
	}
	h.GitHub().SetRepo(project, fakegithub.Repo{
		ID:            details.ID,
		DefaultBranch: details.DefaultBranch,
		Private:       true,
		Heads:         repo.RemoteHeads,
		WriteEnabled:  details.WriteEnabled,
		Remote:        details.Remote,
	})
}

func observabilityCreateBranchAt(
	t *testing.T,
	f *observeL2Fixture,
	project, branch, base string,
	files map[string]string,
) string {
	t.Helper()
	f.H.WaitTrainIdle()
	repo := f.Project(project).Repo
	clone := repo.Path()
	if _, err := repo.Git(clone, "checkout", "-q", "-B", branch, base); err != nil {
		t.Fatalf("observe l2: creating branch %q at %s in project %q: %v", branch, base, project, err)
		return ""
	}
	head := repo.Commit(clone, files)
	repo.Push(clone, branch)
	if got, ok := repo.RemoteHead(branch); !ok || got != head {
		t.Fatalf("observe l2: project %q remote branch %q = %q, %v; want pushed head %q",
			project, branch, got, ok, head)
	}
	return head
}

func observabilitySubmit(
	t *testing.T,
	f *observeL2Fixture,
	project, target, branch, head, base, tag string,
) int64 {
	t.Helper()
	resp := f.Post(project, "/api/v1/trains/submit", map[string]any{
		"target":       target,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"tag":          tag,
		"requested_by": observabilityRequestsBy,
	}, observeL2WithContentType("application/json"))
	resp.RequireOK(t)
	document := resp.JSON(t)
	id := observeViewsInt(t, document, "segment_id")
	if id <= 0 {
		t.Fatalf("observe l2: submitted segment id = %d, want positive; body %s",
			id, strings.TrimSpace(resp.Text()))
	}
	return id
}

func observabilityPostSync(t *testing.T, f *observeL2Fixture, project, target string) *observeL2Response {
	t.Helper()
	return f.Post(project, "/api/v1/trains/"+target+"/sync", nil)
}

func observabilitySync(t *testing.T, f *observeL2Fixture, project, target string) (int64, time.Time) {
	t.Helper()
	resp := observabilityPostSync(t, f, project, target)
	resp.RequireOK(t)
	document := resp.JSON(t)
	cursor := observeViewsInt(t, document, "cursor")
	observed := observeViewsTime(t, document, "observed_at")
	if cursor < 0 {
		t.Fatalf("observe l2: sync cursor = %d, want non-negative", cursor)
	}
	f.H.WaitTrainIdle()
	return cursor, observed
}

func observabilityTrainView(
	t *testing.T,
	f *observeL2Fixture,
	project, target string,
) (map[string]any, *observeL2Response) {
	t.Helper()
	resp := f.Get(project, observeL2TrainTargetPath(target))
	document := requireObserveSuccessHeaders(t, resp, observeL2TrainSchema)
	requireObserveKeysForTrainView(t, document)
	return document, resp
}

func observabilityFleetView(
	t *testing.T,
	f *observeL2Fixture,
	project string,
) (map[string]any, *observeL2Response) {
	t.Helper()
	resp := f.Get(project, observeL2TrainsPath)
	document := requireObserveSuccessHeaders(t, resp, observeL2FleetSchema)
	requireObserveViewsKeys(t, document, "FleetView", "schema", "targets")
	return document, resp
}

func observabilityFleetEntry(t testing.TB, fleet map[string]any, target string) map[string]any {
	t.Helper()
	entries := observeViewsArray(t, fleet, "targets")
	for index := range entries {
		entry := observeViewsArrayObject(t, entries, index, "fleet")
		if observeViewsString(t, entry, "target") == target {
			requireObserveViewsKeys(t, entry, "fleet entry "+target, observeViewsFleetEntryKeys...)
			return entry
		}
	}
	t.Fatalf("observe l2: fleet has no target %q: %#v", target, entries)
	return nil
}

func observabilitySegment(t testing.TB, train map[string]any, id int64) map[string]any {
	t.Helper()
	segments := observeViewsArray(t, train, "segments")
	for index := range segments {
		segment := observeViewsArrayObject(t, segments, index, "segments")
		if observeViewsInt(t, segment, "id") == id {
			requireObserveViewsKeys(t, segment, "segment", observeViewsSegmentKeys...)
			return segment
		}
	}
	t.Fatalf("observe l2: segment %d not found in train view %#v", id, segments)
	return nil
}

func observabilityBlocker(t testing.TB, segment map[string]any) (string, *string) {
	t.Helper()
	blocker := observeViewsObject(t, segment["blocker"], "segment blocker")
	requireObserveViewsKeys(t, blocker, "segment blocker", observeViewsBlockerKeys...)
	reason := observeViewsString(t, blocker, "reason")
	if blocker["detail"] == nil {
		return reason, nil
	}
	detail, ok := blocker["detail"].(string)
	if !ok {
		t.Fatalf("observe l2: segment blocker detail = %#v, want string or null", blocker["detail"])
	}
	return reason, &detail
}

func observabilityRequireBlocker(
	t testing.TB,
	segment map[string]any,
	label, wantReason, wantDetailContains string,
) {
	t.Helper()
	reason, detail := observabilityBlocker(t, segment)
	if reason != wantReason {
		t.Errorf("observe l2: %s blocker reason = %q, want %q", label, reason, wantReason)
	}
	if wantDetailContains == "" {
		if detail != nil {
			t.Errorf("observe l2: %s blocker detail = %q, want null", label, *detail)
		}
		return
	}
	if detail == nil {
		t.Errorf("observe l2: %s blocker detail = null, want containing %q", label, wantDetailContains)
		return
	}
	if !strings.Contains(*detail, wantDetailContains) {
		t.Errorf("observe l2: %s blocker detail = %q, want containing %q", label, *detail, wantDetailContains)
	}
}

func observabilityResources(t testing.TB, train map[string]any) map[string]map[string]any {
	t.Helper()
	resources := observeViewsArray(t, train, "resources")
	byPool := make(map[string]map[string]any, len(resources))
	for index := range resources {
		resource := observeViewsArrayObject(t, resources, index, "resources")
		requireObserveViewsKeys(t, resource, "resource", observeViewsResourceKeys...)
		pool := observeViewsString(t, resource, "pool")
		if _, duplicate := byPool[pool]; duplicate {
			t.Fatalf("observe l2: duplicate resource pool %q", pool)
		}
		byPool[pool] = resource
	}
	return byPool
}

func observabilityReadSegmentState(h *testkit.Harness, id int64) (string, sql.NullInt64, error) {
	var state string
	var pr sql.NullInt64
	err := h.DB().Raw("SELECT state, check_pr FROM train_segments WHERE id = ?", id).Row().Scan(&state, &pr)
	return state, pr, err
}

func observabilityWaitCheckingWithPR(t *testing.T, f *observeL2Fixture, id int64) int {
	t.Helper()
	f.H.WaitFor(fmt.Sprintf("segment %d checking with check_pr", id), func() bool {
		state, pr, err := observabilityReadSegmentState(f.H, id)
		return err == nil && state == "checking" && pr.Valid && pr.Int64 > 0
	})
	state, pr, err := observabilityReadSegmentState(f.H, id)
	if err != nil {
		t.Fatalf("observe l2: reading segment %d state: %v", id, err)
	}
	if state != "checking" || !pr.Valid || pr.Int64 <= 0 {
		t.Fatalf("observe l2: segment %d state=%q check_pr=%v, want checking with a pull request", id, state, pr)
	}
	return int(pr.Int64)
}

func observabilityWaitState(t *testing.T, f *observeL2Fixture, id int64, want string) {
	t.Helper()
	f.H.WaitFor(fmt.Sprintf("segment %d state %s", id, want), func() bool {
		state, _, err := observabilityReadSegmentState(f.H, id)
		return err == nil && state == want
	})
	if state, _, err := observabilityReadSegmentState(f.H, id); err != nil || state != want {
		t.Fatalf("observe l2: segment %d state = %q (err %v), want %q", id, state, err, want)
	}
}

func observabilityPrepareTarget(t *testing.T, f *observeL2Fixture, project, target string) string {
	t.Helper()
	view, _ := observabilityTrainView(t, f, project, target)
	base := observeViewsString(t, view, "head")
	f.H.GitHub().SetProtection(project, target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.H.GitHub().SetChecks(project, base, fakegithub.CheckRun{
		ID:           900001,
		Name:         "unit",
		AppID:        1,
		Status:       "completed",
		Conclusion:   "success",
		CheckSuiteID: 900002,
		HeadSHA:      base,
	})
	observabilitySync(t, f, project, target)
	return base
}

func observabilityDefaultSegmentFiles(branch, tag string) map[string]string {
	name := strings.NewReplacer("/", "-", " ", "-").Replace(strings.TrimSpace(tag))
	if name == "" {
		name = "segment"
	}
	return map[string]string{"obs/" + name + ".txt": branch + "\n"}
}

func observabilityStartChecking(
	t *testing.T,
	f *observeL2Fixture,
	project, target, branch, tag string,
	files map[string]string,
) (id int64, head, base string, pr int) {
	t.Helper()
	if files == nil {
		files = observabilityDefaultSegmentFiles(branch, tag)
	}
	head, base = f.CreateSegmentBranch(project, target, branch, files)
	id = observabilitySubmit(t, f, project, target, branch, head, base, tag)
	observabilitySync(t, f, project, target)
	pr = observabilityWaitCheckingWithPR(t, f, id)
	return id, head, base, pr
}

func observabilityScriptOutcome(
	t *testing.T,
	f *observeL2Fixture,
	project, head string,
	pr int,
	conclusion string,
	started, ended time.Time,
	logText string,
	ids *observabilityIDs,
) (runID int64) {
	t.Helper()
	checkID, runID, jobID, suiteID := ids.alloc()
	f.H.GitHub().SetChecks(project, head, fakegithub.CheckRun{
		ID:           checkID,
		Name:         "unit",
		AppID:        1,
		Status:       "completed",
		Conclusion:   conclusion,
		CheckSuiteID: suiteID,
		HeadSHA:      head,
		StartedAt:    started,
		CompletedAt:  ended,
		DetailsURL:   fmt.Sprintf("https://example.test/checks/%d", checkID),
	})
	f.H.GitHub().SetWorkflowRuns(project, fakegithub.WorkflowRun{
		ID:           runID,
		Name:         "ci",
		Event:        "pull_request",
		Status:       "completed",
		Conclusion:   conclusion,
		HeadSHA:      head,
		CheckSuiteID: suiteID,
		RunAttempt:   1,
		StartedAt:    started,
		UpdatedAt:    ended,
		URL:          fmt.Sprintf("https://example.test/runs/%d", runID),
		PullRequests: []int{pr},
	})
	if logText != "" {
		f.H.GitHub().SetJobs(project, runID, fakegithub.Job{
			ID:         jobID,
			RunID:      runID,
			Name:       "unit",
			Status:     "completed",
			Conclusion: conclusion,
			URL:        fmt.Sprintf("https://example.test/jobs/%d", jobID),
		})
		f.H.GitHub().SetJobLog(project, jobID, logText)
	}
	return runID
}

func observabilityPassSegment(
	t *testing.T,
	f *observeL2Fixture,
	project, target string,
	id int64,
	head string,
	pr int,
	started, ended time.Time,
	ids *observabilityIDs,
) {
	t.Helper()
	observabilityScriptOutcome(t, f, project, head, pr, "success", started, ended, "", ids)
	observabilitySync(t, f, project, target)
	observabilityWaitState(t, f, id, "landed")
}

func observabilityFailSegment(
	t *testing.T,
	f *observeL2Fixture,
	project, target string,
	id int64,
	head string,
	pr int,
	started, ended time.Time,
	logText string,
	ids *observabilityIDs,
) {
	t.Helper()
	if logText == "" {
		logText = "--- FAIL: TestObserveFailure (0.01s)\n"
	}
	observabilityScriptOutcome(t, f, project, head, pr, "failure", started, ended, logText, ids)
	observabilitySync(t, f, project, target)
	observabilityWaitState(t, f, id, "failed")
}

func observabilityPause(t *testing.T, f *observeL2Fixture, project, target, reason string) {
	t.Helper()
	resp := f.Post(project, "/api/v1/trains/"+target+"/pause", map[string]any{
		"reason":       reason,
		"requested_by": observabilityRequestsBy,
	}, observeL2WithContentType("application/json"))
	resp.RequireOK(t)
	f.H.WaitTrainIdle()
}

func observabilityResume(t *testing.T, f *observeL2Fixture, project, target, reason string) {
	t.Helper()
	body := map[string]any{"requested_by": observabilityRequestsBy}
	if reason != "" {
		body["reason"] = reason
	}
	resp := f.Post(project, "/api/v1/trains/"+target+"/resume", body,
		observeL2WithContentType("application/json"))
	resp.RequireOK(t)
	f.H.WaitTrainIdle()
}

func observabilityCancelSegment(
	t *testing.T,
	f *observeL2Fixture,
	project string,
	id int64,
	reason, requestedBy string,
) map[string]any {
	t.Helper()
	resp := f.Post(project, fmt.Sprintf("/api/v1/trains/segments/%d/cancel", id), map[string]any{
		"reason":       reason,
		"requested_by": requestedBy,
	}, observeL2WithContentType("application/json"))
	resp.RequireOK(t)
	f.H.WaitTrainIdle()
	return resp.JSON(t)
}

func observabilityAcceptSegment(
	t *testing.T,
	f *observeL2Fixture,
	project string,
	id int64,
	reason, requestedBy string,
) map[string]any {
	t.Helper()
	resp := f.Post(project, fmt.Sprintf("/api/v1/trains/segments/%d/accept", id), map[string]any{
		"reason":       reason,
		"requested_by": requestedBy,
	}, observeL2WithContentType("application/json"))
	resp.RequireOK(t)
	f.H.WaitTrainIdle()
	return resp.JSON(t)
}

func observabilityChangesGet(
	t *testing.T,
	f *observeL2Fixture,
	project, target string,
	opts ...observeL2RequestOption,
) (observeL2ChangePage, *observeL2Response) {
	t.Helper()
	resp := f.Get(project, observeL2ChangesTargetPath(target), opts...)
	requireObserveSuccessHeaders(t, resp, observeL2ChangesSchema)
	requireObserveNoProjectField(t, resp)
	page := observeL2DecodeChangePage(t, resp)
	observeL2RequireChangeCursorHeader(t, resp, page)
	return page, resp
}

func observabilityChangesQuery(cursor int64, wait string) []observeL2RequestOption {
	opts := []observeL2RequestOption{
		observeL2WithQuery("cursor", int64Text(cursor)),
	}
	if wait != "" {
		opts = append(opts, observeL2WithQuery("wait", wait))
	}
	return opts
}

func int64Text(value int64) string {
	return fmt.Sprintf("%d", value)
}

func observabilityRawPageEvents(t testing.TB, resp *observeL2Response) []json.RawMessage {
	t.Helper()
	var envelope struct {
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(resp.Body, &envelope); err != nil {
		t.Fatalf("observe l2: decoding raw change events %s: %v", resp.Text(), err)
	}
	return envelope.Events
}

func observabilityCompactLen(t testing.TB, raw []byte) int {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatalf("observe l2: compacting raw JSON: %v", err)
	}
	return compact.Len()
}

type observabilityDBEvent struct {
	ID   int64
	Type string
}

func observabilityDBEvents(t *testing.T, f *observeL2Fixture, project, target string) []observabilityDBEvent {
	t.Helper()
	rows, err := f.H.DB().Raw(
		`SELECT id, type FROM train_events WHERE repo = ? AND target = ? ORDER BY id ASC`,
		observeL2RepoKey(t, f.H, project), target,
	).Rows()
	if err != nil {
		t.Fatalf("observe l2: querying stored events: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var events []observabilityDBEvent
	for rows.Next() {
		var event observabilityDBEvent
		if err := rows.Scan(&event.ID, &event.Type); err != nil {
			t.Fatalf("observe l2: scanning stored event: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("observe l2: iterating stored events: %v", err)
	}
	return events
}

func observabilityReportGet(
	t *testing.T,
	f *observeL2Fixture,
	project string,
	opts ...observeL2RequestOption,
) (observeL2ReportResponse, *observeL2Response) {
	t.Helper()
	resp := f.Get(project, observeL2ReportPath, opts...)
	requireObserveSuccessHeaders(t, resp, observeL2ReportSchema)
	requireObserveNoProjectField(t, resp)
	report := observeL2DecodeReport(t, resp)
	return report, resp
}

type observabilityTrainConfigTarget struct {
	Name   string `json:"name"`
	Source string `json:"source"`
}

type observabilityTrainConfigDoc struct {
	DefaultTarget     string                           `json:"default_target"`
	AllowedTargets    []string                         `json:"allowed_targets"`
	MaxTargets        int                              `json:"max_targets"`
	Targets           []observabilityTrainConfigTarget `json:"targets"`
	TrainCapacity     int                              `json:"train_capacity"`
	PollInterval      string                           `json:"poll_interval"`
	FailureTimeout    string                           `json:"failure_timeout"`
	MaxConcurrentJobs *int                             `json:"max_concurrent_jobs"`
	SelfHostedLabels  []string                         `json:"self_hosted_labels"`
	HistoryRetention  string                           `json:"history_retention"`
	EventRetention    string                           `json:"event_retention"`
	CleanupInterval   string                           `json:"cleanup_interval"`
}

func observabilityTrainConfigGet(
	t *testing.T,
	f *observeL2Fixture,
	project string,
) (observabilityTrainConfigDoc, *observeL2Response) {
	t.Helper()
	resp := f.Get(project, "/api/v1/trains/config")
	resp.RequireOK(t)
	var document observabilityTrainConfigDoc
	resp.DecodeStrict(t, &document)
	return document, resp
}

func observabilityReportQuery(target string, since *time.Time) []observeL2RequestOption {
	var opts []observeL2RequestOption
	if target != "" {
		opts = append(opts, observeL2WithQuery("target", target))
	}
	if since != nil {
		opts = append(opts, observeL2WithQuery("since", since.UTC().Format(time.RFC3339Nano)))
	}
	return opts
}

func observabilityRequireNoTokenBytes(t testing.TB, label string, data []byte) {
	t.Helper()
	if bytes.Contains(data, []byte(sandbox.Token)) {
		t.Errorf("observe l2: %s contains the sandbox credential", label)
	}
}

func observabilityRequireNoTokenResponse(t testing.TB, label string, resp *observeL2Response) {
	t.Helper()
	observabilityRequireNoTokenBytes(t, label+" URL", []byte(resp.URL))
	for name, values := range resp.Header {
		observabilityRequireNoTokenBytes(t, label+" header name "+name, []byte(name))
		for _, value := range values {
			observabilityRequireNoTokenBytes(t, label+" header "+name, []byte(value))
		}
	}
	observabilityRequireNoTokenBytes(t, label+" body", resp.Body)
}

func observabilityRequireRequestsNoToken(t testing.TB, h *testkit.Harness) {
	t.Helper()
	for index, request := range h.GitHub().Requests() {
		label := fmt.Sprintf("recorded GitHub request %d", index)
		observabilityRequireNoTokenBytes(t, label+" method/path/query/route",
			[]byte(strings.Join([]string{request.Method, request.Path, request.Query, request.Route}, "\n")))
		observabilityRequireNoTokenBytes(t, label+" body", request.Body)
		for name, values := range request.Header {
			observabilityRequireNoTokenBytes(t, label+" header name "+name, []byte(name))
			for _, value := range values {
				observabilityRequireNoTokenBytes(t, label+" header "+name, []byte(value))
			}
		}
	}
}

func observabilityRequireEventsNoToken(t testing.TB, h *testkit.Harness) {
	t.Helper()
	var payloads []string
	if err := h.DB().Table("train_events").Pluck("payload", &payloads).Error; err != nil {
		t.Fatalf("observe l2: reading stored event payloads: %v", err)
	}
	if len(payloads) == 0 {
		t.Fatal("observe l2: token scan found no stored event payloads")
	}
	for index, payload := range payloads {
		observabilityRequireNoTokenBytes(t, fmt.Sprintf("stored event payload %d", index), []byte(payload))
	}
}

func observabilityRequireDataDirNoToken(t testing.TB, h *testkit.Harness) {
	t.Helper()
	root := h.DataDir()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		relative, relErr := filepath.Rel(root, path)
		if relErr != nil {
			relative = filepath.Base(path)
		}
		observabilityRequireNoTokenBytes(t, "data file "+relative, data)
		return nil
	})
	if err != nil {
		t.Fatalf("observe l2: scanning data directory %s: %v", root, err)
	}
}

func observabilityRequireEmptyArray(t testing.TB, value any, label string) {
	t.Helper()
	items, ok := value.([]any)
	if !ok || len(items) != 0 {
		t.Errorf("observe l2: %s = %#v, want empty array", label, value)
	}
}

func observabilityRequireReportHasMoreFalse(t testing.TB, raw json.RawMessage, label string) {
	t.Helper()
	var hasMore map[string]any
	if err := json.Unmarshal(raw, &hasMore); err != nil {
		t.Fatalf("observe l2: decoding %s JSON %s: %v", label, raw, err)
	}
	for _, key := range []string{"landed", "voided", "breakages"} {
		if value, present := hasMore[key]; !present || value != false {
			t.Errorf("observe l2: %s[%q] = %v, want false", label, key, value)
		}
	}
}

func observabilityRequireStatus(t testing.TB, resp *observeL2Response, want int) {
	t.Helper()
	if resp.Status != want {
		t.Fatalf("observe l2: %s %s status = %d, want %d; body %s",
			resp.Method, resp.URL, resp.Status, want, strings.TrimSpace(resp.Text()))
	}
}

func observabilityHTTPStatus(resp *observeL2Response) int {
	if resp == nil {
		return http.StatusInternalServerError
	}
	return resp.Status
}
