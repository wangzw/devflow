package external

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type ciOldTargetCI struct {
	Commit    string
	Attempt   int
	Announced int
	Run       int64
	Started   time.Time
	Finished  time.Time
	Result    string
	Failed    string
	URL       string
	Created   time.Time
}

func insertCIOldTargetCI(t *testing.T, db *gorm.DB, id ProjectID, row ciOldTargetCI) {
	t.Helper()
	if row.Result == "" {
		row.Result = "none"
	}
	if row.Failed == "" {
		row.Failed = "[]"
	}
	err := db.Exec(
		`INSERT INTO external_target_ci
			(project_id, "commit", attempt, announced, "run", started_at, finished_at, result, failed, url, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, row.Commit, row.Attempt, row.Announced, row.Run,
		ciOldNullableTime(row.Started), ciOldNullableTime(row.Finished),
		row.Result, row.Failed, row.URL, ciOldNullableTime(row.Created),
	).Error
	if err != nil {
		t.Fatalf("insert old target CI %s: %v", row.Commit, err)
	}
}

func ciOldNullableTime(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return timeText(at)
}

type ciCarriedProxy struct {
	mu      sync.Mutex
	fail    func(*http.Request) bool
	reverse *httputil.ReverseProxy
}

func (p *ciCarriedProxy) shouldFail(r *http.Request) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fail != nil && p.fail(r)
}

func (p *ciCarriedProxy) setFail(fn func(*http.Request) bool) {
	p.mu.Lock()
	p.fail = fn
	p.mu.Unlock()
}

type ciCarriedHarness struct {
	*ciHarness
	proxy *ciCarriedProxy
}

func newCICarriedHarness(t *testing.T, setup func(t *testing.T, db *gorm.DB, id ProjectID), extra ...core.Module) *ciCarriedHarness {
	t.Helper()
	files := fstest.MapFS{}
	for _, name := range []string{
		"0001_projects.sql",
		"0002_observation.sql",
		"0003_issue_metadata.sql",
		"0004_external_issue_comments.sql",
	} {
		body, err := fs.ReadFile(migrationFiles, "migrations/sqlite/"+name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		files["sqlite/"+name] = &fstest.MapFile{Data: body}
	}
	oldModule := core.Module{
		Name:      ModuleName,
		Resources: []any{speeddb.Migrations{FS: files}},
	}
	dir := t.TempDir()
	first := &fixedTempDirTB{TB: t, dir: dir}
	t.Cleanup(first.runCleanups)
	firstDB := dbtest.Open(first, oldModule)
	if err := firstDB.Exec(
		`INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?)`,
		1, "example/app", "main", "base", "/clone", timeText(ciTestStart),
	).Error; err != nil {
		t.Fatalf("insert old project: %v", err)
	}
	var id ProjectID
	if err := firstDB.Raw(`SELECT id FROM projects WHERE repo_id = ?`, 1).Scan(&id).Error; err != nil {
		t.Fatalf("read old project id: %v", err)
	}
	if setup != nil {
		setup(t, firstDB, id)
	}
	first.runCleanups()

	clk := testclock.New(ciTestStart)
	gh := fakegithub.New(t, clk.Now)
	gh.SetRepo("example/app", fakegithub.Repo{ID: 1})
	ghPath, err := filepath.Abs(filepath.Join("testdata", "gh"))
	if err != nil {
		t.Fatalf("resolve testdata/gh: %v", err)
	}
	target, err := url.Parse(gh.URL())
	if err != nil {
		t.Fatalf("parse fake GitHub URL: %v", err)
	}
	proxy := &ciCarriedProxy{reverse: httputil.NewSingleHostReverseProxy(target)}
	ghBase := target.Scheme + "://" + target.Host
	var apiURL string
	proxy.reverse.ModifyResponse = func(resp *http.Response) error {
		if link := resp.Header.Get("Link"); link != "" {
			resp.Header.Set("Link", strings.ReplaceAll(link, ghBase, apiURL))
		}
		if location := resp.Header.Get("Location"); location != "" {
			resp.Header.Set("Location", strings.ReplaceAll(location, ghBase, apiURL))
		}
		return nil
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if proxy.shouldFail(r) {
			http.Error(w, "injected listing failure", http.StatusBadGateway)
			return
		}
		proxy.reverse.ServeHTTP(w, r)
	}))
	apiURL = api.URL
	t.Cleanup(api.Close)
	opts := Options{Clock: clk, PollInterval: time.Minute, GitHubAPI: api.URL, GH: ghPath}
	second := &fixedTempDirTB{TB: t, dir: dir}
	t.Cleanup(second.runCleanups)
	modules := append([]core.Module{Module(opts)}, extra...)
	db := dbtest.Open(second, modules...)
	m := newModule(opts, db)
	m.registerParts()
	if err := m.gh.Authenticate(t.Context()); err != nil {
		t.Fatalf("authenticate fake GitHub: %v", err)
	}
	return &ciCarriedHarness{
		ciHarness: &ciHarness{t: t, m: m, id: id, gh: gh, clock: clk, opts: opts, project: "example/app"},
		proxy:     proxy,
	}
}

func ciCarriedOldPositionKeys(extra map[string]string) map[string]string {
	baseline := ciAt(0)
	keys := map[string]string{
		ciBaselineKey: timeText(baseline),
		ciSinceKey:    timeText(baseline.Add(-ciBaselineSpan)),
		ciRecheckKey:  ciRecheckPending,
	}
	for key, value := range extra {
		keys[key] = value
	}
	return keys
}

func insertCIOldPosition(t *testing.T, db *gorm.DB, id ProjectID, keys map[string]string, failing, failingSince string) {
	t.Helper()
	encoded, err := encodePositions(keys)
	if err != nil {
		t.Fatalf("encode positions: %v", err)
	}
	if err := db.Exec(
		`INSERT INTO external_positions
			(project_id, source, read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since)
		 VALUES (?, ?, NULL, 0, NULL, ?, '', ?, ?)`,
		id, string(SourceGitHub), encoded,
		nullableText(failing), nullableText(failingSince),
	).Error; err != nil {
		t.Fatalf("insert old position: %v", err)
	}
}

func runCICarriedRound(t *testing.T, h *ciCarriedHarness) (ciHistoryRound, error) {
	return runCICarriedRoundContext(t, h, t.Context())
}

func runCICarriedRoundContext(t *testing.T, h *ciCarriedHarness, ctx context.Context) (ciHistoryRound, error) {
	t.Helper()
	in := ciHistoryRoundInput(t, h.m, h.id)
	in.startedAt = h.clock.Now().UTC().Round(0)
	round, err := h.m.fetchCIHistoryRound(ctx, in)
	if err != nil {
		return round, err
	}
	err = dbtx.Write(ctx, h.m.db, func(tx *gorm.DB) error {
		w := &snapshotWriter{tx: tx, project: h.id}
		if applyErr := round.apply(w); applyErr != nil {
			return applyErr
		}
		return w.readErr
	})
	return round, err
}

func mustRunCICarriedRound(t *testing.T, h *ciCarriedHarness) ciHistoryRound {
	t.Helper()
	round, err := runCICarriedRound(t, h)
	if err != nil {
		t.Fatalf("carried round: %v", err)
	}
	return round
}

func ciCarriedRows(t *testing.T, m *module, id ProjectID) map[string]ciCarriedRow {
	t.Helper()
	var out map[string]ciCarriedRow
	ciHistoryRead(t, m, func(tx *gorm.DB) error {
		loaded, err := loadCICarriedMap(tx, id)
		out = loaded
		return err
	})
	return out
}

func ciCarriedTracked(t *testing.T, m *module, id ProjectID) []ciTrackedRow {
	t.Helper()
	var rows []ciTrackedRow
	ciHistoryRead(t, m, func(tx *gorm.DB) error {
		loaded, err := loadCITracked(tx, id)
		rows = loaded
		return err
	})
	return rows
}

func ciCarriedJudged(t *testing.T, commit string, created time.Time, run int64) string {
	t.Helper()
	encoded, err := encodeCIJudged(ciRound{
		CIRound:   CIRound{Commit: commit},
		CreatedAt: created,
		Run:       run,
	})
	if err != nil {
		t.Fatalf("encode judged: %v", err)
	}
	return encoded
}

func ciCarriedWarnRecords(t *testing.T, logs string) []map[string]any {
	t.Helper()
	return ciHistoryWarnings(t, logs)
}

func ciCarriedLogContext() (context.Context, *bytes.Buffer) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return speedlog.WithLogger(context.Background(), logger), &buf
}

func TestCIHistoryCarriedC12(t *testing.T) {
	t.Parallel()

	baseline := ciAt(0)
	failing := &CIRound{
		Commit: "c12", Attempt: 1, StartedAt: ciAt(-100), FinishedAt: ciAt(-50),
		Failed: []string{"e2e"}, URL: ciRunURL("example/app", 120),
	}
	encodedFailing, err := encodeCIFailure(failing)
	if err != nil {
		t.Fatalf("encode failure: %v", err)
	}
	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "c12", Attempt: 1, Announced: 1, Run: 120,
			Started: ciAt(-100), Created: ciAt(-100), URL: ciRunURL("example/app", 120),
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: "-",
		}), encodedFailing, timeText(ciAt(-50)))
	})
	_ = baseline

	runURL := ciRunURL("example/app", 120)
	h.gh.SetRunAttempt("example/app", 120, 1, ciFakeRun(120, "e2e", "main", "c12", "completed", "failure", 1,
		ciAt(-100), ciAt(-100), ciAt(-50), runURL,
		ciFakeJob("e2e", "completed", "failure", ciAt(-50))))
	h.setRun(ciFakeRun(120, "e2e", "main", "c12", "completed", "success", 2,
		ciAt(-100), ciAt(1), ciAt(10), runURL,
		ciFakeJob("e2e", "completed", "success", ciAt(10))))

	round := mustRunCICarriedRound(t, h)
	if round.Carried.Selected == nil || round.Carried.Selected.Commit != "c12" {
		t.Fatalf("selected carried = %+v", round.Carried.Selected)
	}
	changes := h.changes()
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIRecovered, ciAt(10), TargetCIRecoveredData{Commit: "c12"}),
		ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
			Commit: "c12", Attempt: 2, StartedAt: ciAt(1), FinishedAt: ciAt(10),
		}),
	})
	_ = changes
	if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
		t.Errorf("carried rows = %+v, want deleted after finish", got)
	}
	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 1 || rounds[0].Commit != "c12" || rounds[0].Attempt != 2 ||
		rounds[0].Announced != 2 || rounds[0].Result != "passed" {
		t.Errorf("snapshot rounds = %+v, want c12 attempt 2 passed announced 2", rounds)
	}
	attempts := ciFoldStoredAttempts(t, h.m, h.id, "c12")
	if len(attempts) != 2 {
		t.Errorf("attempts = %+v, want two", attempts)
	}
}

func TestCIHistoryCarriedC20(t *testing.T) {
	t.Parallel()

	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "c20", Attempt: 1, Announced: 0, Run: 20,
			Started: ciAt(-100), Created: ciAt(-100), URL: ciRunURL("example/app", 20),
		})
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "c21", Attempt: 1, Announced: 1, Run: 21,
			Started: ciAt(-60), Finished: ciAt(-40), Result: "passed",
			Created: ciAt(-60), URL: ciRunURL("example/app", 21),
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: ciCarriedJudged(t, "c21", ciAt(-60), 21),
		}), "", "")
	})
	h.setRun(ciFakeRun(20, "CI", "main", "c20", "completed", "failure", 1,
		ciAt(-100), ciAt(-100), ciAt(-5), ciRunURL("example/app", 20),
		ciFakeJob("unit", "completed", "failure", ciAt(-5))))
	h.clock.Advance(10 * time.Second)

	round := mustRunCICarriedRound(t, h)
	if round.Carried.Selected == nil || round.Carried.Listing != ciCarriedListingDone {
		t.Fatalf("carried result = %+v", round.Carried)
	}
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(-5), TargetCIFinishedData{
			Commit: "c20", Attempt: 1, StartedAt: ciAt(-100), FinishedAt: ciAt(-5),
		}),
	})
	if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
		t.Errorf("carried rows = %+v, want c20 deleted", got)
	}
	if rows := ciCarriedTracked(t, h.m, h.id); len(rows) != 0 {
		t.Errorf("tracked rows = %+v, want none", rows)
	}
	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 2 {
		t.Fatalf("snapshot rounds = %+v, want c20 and c21", rounds)
	}
	if rounds[0].Commit != "c20" || rounds[0].Result != "failed" ||
		rounds[1].Commit != "c21" || rounds[1].Result != "passed" || rounds[1].Announced != 1 {
		t.Errorf("snapshot rounds = %+v", rounds)
	}
}

func TestCIHistoryCarriedC30(t *testing.T) {
	t.Parallel()

	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "c30", Attempt: 3, Announced: 2, Run: 30,
			Started: ciAt(-100), Created: ciAt(-100), URL: ciRunURL("example/app", 30),
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: ciCarriedJudged(t, "c30", ciAt(-100), 30),
		}), "", "")
	})
	runURL := ciRunURL("example/app", 30)
	h.gh.SetRunAttempt("example/app", 30, 1, ciFakeRun(30, "CI", "main", "c30", "completed", "failure", 1,
		ciAt(-100), ciAt(-100), ciAt(-90), runURL))
	h.gh.SetRunAttempt("example/app", 30, 2, ciFakeRun(30, "CI", "main", "c30", "completed", "success", 2,
		ciAt(-100), ciAt(-80), ciAt(-70), runURL))
	h.setRun(ciFakeRun(30, "CI", "main", "c30", "completed", "failure", 3,
		ciAt(-100), ciAt(5), ciAt(10), runURL,
		ciFakeJob("unit", "completed", "failure", ciAt(10))))
	h.clock.Advance(20 * time.Second)

	mustRunCICarriedRound(t, h)
	changes := h.changes()
	if len(changes) != 2 {
		t.Fatalf("changes = %v, want finished attempt 3 and failed", ciChangeKinds(changes))
	}
	var sawFinished, sawFailed bool
	for _, change := range changes {
		switch change.Kind {
		case ChangeTargetCIFinished:
			data, ok := ciDecodeChange(t, change).(TargetCIFinishedData)
			if !ok || data.Commit != "c30" || data.Attempt != 3 ||
				!change.At.Equal(ciAt(10)) {
				t.Errorf("finished change = %s %#v", change.Kind, ciDecodeChange(t, change))
			}
			sawFinished = true
		case ChangeTargetCIFailed:
			data, ok := ciDecodeChange(t, change).(TargetCIFailedData)
			if !ok || data.Commit != "c30" || !slices.Equal(data.Failed, []string{"unit"}) ||
				!change.At.Equal(ciAt(10)) {
				t.Errorf("failed change = %s %#v", change.Kind, ciDecodeChange(t, change))
			}
			sawFailed = true
		default:
			t.Errorf("unexpected change %s", change.Kind)
		}
	}
	if !sawFinished || !sawFailed {
		t.Errorf("changes = %v, want one finished attempt 3 and one failed", ciChangeKinds(changes))
	}
	attempts := ciFoldStoredAttempts(t, h.m, h.id, "c30")
	if len(attempts) != 3 {
		t.Fatalf("attempts = %+v, want three", attempts)
	}
	if attempts[0].Attempt != 1 || attempts[1].Attempt != 2 || attempts[2].Attempt != 3 ||
		attempts[2].Conclusion != "failure" || !slices.Equal(attempts[2].FailedJobs, []string{"unit"}) {
		t.Errorf("stored attempts = %+v", attempts)
	}
	if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
		t.Errorf("carried rows = %+v, want deleted", got)
	}
	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 1 || rounds[0].Attempt != 3 || rounds[0].Announced != 3 || rounds[0].Result != "failed" {
		t.Errorf("snapshot rounds = %+v", rounds)
	}
}

func TestCIHistoryCarriedC55(t *testing.T) {
	t.Parallel()

	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "c55", Attempt: 1, Announced: 0, Run: 55,
			Started: ciAt(-100), Created: ciAt(-100), URL: ciRunURL("example/app", 55),
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: "-",
		}), "", "")
	})
	h.setRun(ciFakeRun(56, "CI", "main", "c55", "completed", "failure", 1,
		ciAt(-90), ciAt(-90), ciAt(-5), ciRunURL("example/app", 56),
		ciFakeJob("unit", "completed", "failure", ciAt(-5))))
	h.clock.Advance(10 * time.Second)

	round := mustRunCICarriedRound(t, h)
	if len(round.Carried.TrackedDeletes) == 0 || !slices.Contains(round.Carried.TrackedDeletes, int64(55)) {
		t.Errorf("carried deletes = %v, want seed run 55 removed", round.Carried.TrackedDeletes)
	}
	changes := h.changes()
	if len(changes) != 2 {
		t.Fatalf("changes = %v, want failed and finished", ciChangeKinds(changes))
	}
	failed, ok := ciDecodeChange(t, changes[0]).(TargetCIFailedData)
	if !ok || changes[0].Kind != ChangeTargetCIFailed || failed.Commit != "c55" ||
		!slices.Equal(failed.Failed, []string{"unit"}) || failed.URL != ciRunURL("example/app", 56) {
		t.Errorf("failed change = %s %#v", changes[0].Kind, ciDecodeChange(t, changes[0]))
	}
	finished, ok := ciDecodeChange(t, changes[1]).(TargetCIFinishedData)
	if !ok || changes[1].Kind != ChangeTargetCIFinished || finished.Commit != "c55" ||
		finished.Attempt != 1 || !changes[1].At.Equal(ciAt(-5)) {
		t.Errorf("finished change = %s %#v", changes[1].Kind, ciDecodeChange(t, changes[1]))
	}
	if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
		t.Errorf("carried rows = %+v, want deleted", got)
	}
	if rows := ciCarriedTracked(t, h.m, h.id); len(rows) != 0 {
		t.Errorf("tracked rows = %+v, want none", rows)
	}
	if attempts := ciFoldStoredAttempts(t, h.m, h.id, "c55"); len(attempts) != 1 {
		t.Errorf("attempts = %+v, want R2 only", attempts)
	}
}

func TestCIHistoryCarriedC70BackfillAndRetention(t *testing.T) {
	t.Parallel()

	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "c70", Attempt: 1, Announced: 1, Run: 70,
			Started: ciAt(-100), Created: ciAt(-100), URL: ciRunURL("example/app", 70),
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: "-",
		}), "", "")
	})
	// The 100 newer runs fill the recent-100 snapshot page, so the full round
	// drops the old unfinished snapshot row instead of a manual DELETE.
	runURL := ciRunURL("example/app", 70)
	h.gh.SetRunAttempt("example/app", 70, 1, ciFakeRun(70, "CI", "main", "c70", "completed", "failure", 1,
		ciAt(-100), ciAt(-100), ciAt(-50), runURL))
	h.setRun(ciFakeRun(70, "CI", "main", "c70", "completed", "failure", 2,
		ciAt(-100), ciAt(1), ciAt(10), runURL,
		ciFakeJob("unit", "completed", "failure", ciAt(10))))
	h.setRun(ciFakeRun(71, "deploy", "main", "c70", "waiting", "", 1,
		ciAt(2), ciAt(2), ciAt(2), ciRunURL("example/app", 71),
		ciFakeJob("approve", "waiting", "", time.Time{})))
	var fillerAttempts []ciAttemptRow
	for i := 0; i < 100; i++ {
		id := int64(1000 + i)
		commit := fmt.Sprintf("filler-%03d", i)
		created := ciAt(3)
		h.setRun(ciFakeRun(id, "CI", "main", commit, "completed", "neutral", 1,
			created, created, created.Add(time.Second), ciRunURL("example/app", id)))
		fillerAttempts = append(fillerAttempts, ciAttemptRow{
			Run: id, Attempt: 1, Commit: commit, CreatedAt: created,
			StartedAt: created, FinishedAt: created.Add(time.Second),
			Conclusion: "neutral", URL: ciRunURL("example/app", id),
		})
	}
	seedCIAttempts(t, h.m, h.id, fillerAttempts...)
	h.clock.Advance(20 * time.Second)

	mustRunCICarriedRound(t, h)
	changes := h.changes()
	var finishedCount, failedCount int
	for _, change := range changes {
		switch change.Kind {
		case ChangeTargetCIFinished:
			finishedCount++
			data := ciDecodeChange(t, change).(TargetCIFinishedData)
			if data.Commit != "c70" || data.Attempt != 2 || !change.At.Equal(ciAt(10)) {
				t.Errorf("finished change = %#v", data)
			}
		case ChangeTargetCIFailed:
			failedCount++
			data := ciDecodeChange(t, change).(TargetCIFailedData)
			if data.Commit != "c70" {
				t.Errorf("failed change = %#v", data)
			}
		default:
			t.Errorf("unexpected change %s", change.Kind)
		}
	}
	if finishedCount != 1 {
		t.Errorf("finished changes = %d (%v), want 1", finishedCount, ciChangeKinds(changes))
	}
	if failedCount > 1 {
		t.Errorf("failed changes = %d, want at most 1", failedCount)
	}
	carried := ciCarriedRows(t, h.m, h.id)["c70"]
	if carried.Listing != ciCarriedListingDone || carried.Announced != 2 {
		t.Errorf("carried c70 = %+v, want done announced 2", carried)
	}
	rounds := ciStoredRounds(t, h.m, h.id)
	var c70Round *ciRound
	for i := range rounds {
		if rounds[i].Commit == "c70" {
			c70Round = &rounds[i]
		}
	}
	if c70Round == nil || c70Round.Announced != 2 || c70Round.Attempt != 2 || c70Round.Result != "failed" {
		t.Errorf("snapshot c70 = %+v, want attempt 2 failed announced 2", c70Round)
	}
	tracked := ciCarriedTracked(t, h.m, h.id)
	if len(tracked) != 1 || tracked[0].Run != 71 || tracked[0].LastReadAt.IsZero() {
		t.Errorf("tracked = %+v, want running run 71 with last_read_at", tracked)
	}
}

func TestCIHistoryCarriedC40FirstSnapshotJudgement(t *testing.T) {
	t.Parallel()

	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: "-",
		}), "", "")
	})
	run40URL := ciRunURL("example/app", 40)
	h.gh.SetRunAttempt("example/app", 40, 1, ciFakeRun(40, "CI", "main", "c40", "completed", "failure", 1,
		ciAt(-100), ciAt(-100), ciAt(-90), run40URL))
	h.setRun(ciFakeRun(40, "CI", "main", "c40", "completed", "success", 2,
		ciAt(-100), ciAt(-80), ciAt(-10), run40URL))
	run41URL := ciRunURL("example/app", 41)
	h.setRun(ciFakeRun(41, "CI", "main", "c41", "completed", "failure", 1,
		ciAt(-80), ciAt(-80), ciAt(-5), run41URL,
		ciFakeJob("unit", "completed", "failure", ciAt(-5))))
	h.clock.Advance(10 * time.Second)

	round := mustRunCICarriedRound(t, h)
	if round.Carried.Selected != nil {
		t.Errorf("selected carried = %+v, want none", round.Carried.Selected)
	}
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, ciAt(-5), TargetCIFailedData{
			Commit: "c41", Failed: []string{"CI"}, URL: run41URL,
		}),
	})
	// c40 started before the baseline, so its intermediate attempt 1 is not
	// read; only its current attempt 2 and c41 attempt 1 are recorded.
	if attempts := ciHistoryAttemptCount(t, h.m, h.id); attempts != 2 {
		t.Errorf("attempts = %d, want 2 (c40 current, c41 current)", attempts)
	}
	if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
		t.Errorf("carried rows = %+v, want none", got)
	}
	keys := ciFoldPositions(t, h.ciHarness)
	if _, ok := keys[ciRecheckKey]; ok {
		t.Errorf("ci.recheck was not removed: %v", keys)
	}
}

func TestCIHistoryCarriedC50(t *testing.T) {
	t.Parallel()

	day := 24 * time.Hour
	r1Created := ciAt(0).Add(-40 * day)
	r2Created := r1Created.Add(10 * time.Minute)
	r1End := ciAt(0).Add(-20 * day)
	r2End := ciAt(0).Add(-10 * day)

	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "c50", Attempt: 1, Announced: 0, Run: 50,
			Started: r1Created, Created: r1Created, URL: ciRunURL("example/app", 50),
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: "-",
		}), "", "")
	})
	var fillerAttempts []ciAttemptRow
	fillerRuns := make([]fakegithub.WorkflowRun, 0, 102)
	r1 := ciFakeRun(50, "CI", "main", "c50", "completed", "success", 1,
		r1Created, r1Created, r1End, ciRunURL("example/app", 50))
	r2 := ciFakeRun(52, "CI", "main", "c50", "completed", "failure", 1,
		r2Created, r2Created, r2End, ciRunURL("example/app", 52),
		ciFakeJob("unit", "completed", "failure", r2End))
	fillerRuns = append(fillerRuns, r1, r2)
	base := ciAt(0).Add(-39 * day)
	for i := 0; i < 100; i++ {
		id := int64(1000 + i)
		commit := fmt.Sprintf("filler-%03d", i)
		created := base.Add(time.Duration(i) * time.Minute)
		fillerRuns = append(fillerRuns, ciFakeRun(id, "CI", "main", commit, "completed", "neutral", 1,
			created, created, created.Add(2*time.Second), ciRunURL("example/app", id)))
		fillerAttempts = append(fillerAttempts, ciAttemptRow{
			Run: id, Attempt: 1, Commit: commit, CreatedAt: created,
			StartedAt: created, FinishedAt: created.Add(time.Second),
			Conclusion: "neutral", URL: ciRunURL("example/app", id),
		})
	}
	h.gh.SetWorkflowRuns("example/app", fillerRuns...)
	seedCIAttempts(t, h.m, h.id, fillerAttempts...)
	h.proxy.setFail(func(r *http.Request) bool {
		return r.URL.Query().Get("head_sha") == "c50"
	})
	h.clock.Advance(10 * time.Second)

	round, err := runCICarriedRound(t, h)
	if err != nil {
		t.Fatalf("round with listing failure returned error: %v", err)
	}
	if !round.Carried.Failed || round.Carried.ListFailedAt != ciAt(10) || round.Carried.ListFailures != 1 {
		t.Errorf("carried failure = %+v, want failed at 10 count 1", round.Carried)
	}
	carried := ciCarriedRows(t, h.m, h.id)["c50"]
	if carried.Listing != "" || carried.ListFailures != 1 || !carried.ListFailedAt.Equal(ciAt(10)) {
		t.Errorf("stored carried c50 = %+v, want open with one failure at 10", carried)
	}
	tracked := ciCarriedTracked(t, h.m, h.id)
	if len(tracked) != 1 || tracked[0].Run != 50 || !tracked[0].LastReadAt.IsZero() {
		t.Errorf("tracked after failure = %+v, want seed R1 untouched", tracked)
	}
	ciAssertChanges(t, h.m, nil)
	keys := ciFoldPositions(t, h.ciHarness)
	if keys[ciSinceKey] != timeText(ciAt(10).Add(-ciPositionOverlap)) {
		t.Errorf("ci.since after failure = %q, want %q", keys[ciSinceKey], timeText(ciAt(10).Add(-ciPositionOverlap)))
	}

	h.proxy.setFail(nil)
	h.clock.Advance(10 * time.Second)
	round, err = runCICarriedRound(t, h)
	if err != nil {
		t.Fatalf("second round: %v", err)
	}
	if round.Carried.Selected == nil || round.Carried.Listing != ciCarriedListingDone {
		t.Fatalf("second carried result = %+v", round.Carried)
	}
	if len(round.Carried.Runs) != 2 {
		t.Errorf("listed runs = %+v, want R1 and R2", round.Carried.Runs)
	}
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, r2End, TargetCIFinishedData{
			Commit: "c50", Attempt: 1, StartedAt: r1Created, FinishedAt: r2End,
		}),
		ciWant(ChangeTargetCIFailed, r2End, TargetCIFailedData{
			Commit: "c50", Failed: []string{"unit"}, URL: ciRunURL("example/app", 52),
		}),
	})
	if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
		t.Errorf("carried rows = %+v, want c50 deleted", got)
	}
	if rows := ciCarriedTracked(t, h.m, h.id); len(rows) != 0 {
		t.Errorf("tracked rows = %+v, want none", rows)
	}
	attempts := ciFoldStoredAttempts(t, h.m, h.id, "c50")
	if len(attempts) != 2 {
		t.Errorf("attempts for c50 = %+v, want two", attempts)
	}
}

func TestCIHistoryCarriedC60Truncated(t *testing.T) {
	t.Parallel()

	sinceBefore := ciAt(0).Add(-ciBaselineSpan)
	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "c60", Attempt: 1, Announced: 0, Run: 60,
			Started: sinceBefore.Add(-time.Hour), Created: sinceBefore.Add(-time.Hour),
			URL: ciRunURL("example/app", 60),
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: "-",
		}), "", "")
	})
	base := sinceBefore.Add(-2 * time.Hour)
	runs := make([]fakegithub.WorkflowRun, 0, 1200)
	for i := 0; i < 1200; i++ {
		id := int64(5000 + i)
		created := base.Add(time.Duration(i) * time.Second)
		runs = append(runs, ciFakeRun(id, "CI", "main", "c60", "completed", "success", 1,
			created, created, created.Add(time.Second), ciRunURL("example/app", id)))
	}
	// Keep the migration-seeded run first so it is present among the runs.
	runs[0].ID = 60
	h.gh.SetWorkflowRuns("example/app", runs...)
	h.clock.Advance(10 * time.Second)

	ctx, logs := ciCarriedLogContext()
	round, err := runCICarriedRoundContext(t, h, ctx)
	if err != nil {
		t.Fatalf("truncated round: %v", err)
	}
	if !round.Carried.Truncated || round.Carried.Listing != ciCarriedListingTruncated {
		t.Fatalf("carried result = %+v, want truncated", round.Carried)
	}
	var warns []map[string]any
	for _, rec := range ciCarriedWarnRecords(t, logs.String()) {
		if rec["commit"] == "c60" {
			warns = append(warns, rec)
		}
	}
	if len(warns) != 1 || !strings.Contains(fmt.Sprint(warns[0]["project"]), "example/app") {
		t.Errorf("truncated warnings = %+v, want one naming c60", ciCarriedWarnRecords(t, logs.String()))
	}
	carried := ciCarriedRows(t, h.m, h.id)["c60"]
	if carried.Listing != ciCarriedListingTruncated || carried.Announced != 0 {
		t.Errorf("carried c60 = %+v, want truncated retained", carried)
	}
	if rows := ciCarriedTracked(t, h.m, h.id); len(rows) != 0 {
		t.Errorf("tracked rows = %+v, want seed run removed", rows)
	}
	ciAssertChanges(t, h.m, nil)

	// Later attempts of a truncated commit are recorded as processed only.
	h.clock.Advance(10 * time.Second)
	h.setRun(ciFakeRun(6000, "CI", "main", "c60", "completed", "failure", 1,
		ciAt(15), ciAt(15), ciAt(16), ciRunURL("example/app", 6000),
		ciFakeJob("unit", "completed", "failure", ciAt(16))))
	round, err = runCICarriedRoundContext(t, h, ctx)
	if err != nil {
		t.Fatalf("post-truncated round: %v", err)
	}
	if round.Carried.Selected != nil {
		t.Errorf("truncated row selected = %+v", round.Carried.Selected)
	}
	ciAssertChanges(t, h.m, nil)
	attempts := ciFoldStoredAttempts(t, h.m, h.id, "c60")
	foundRun := false
	for _, attempt := range attempts {
		if attempt.Run == 6000 {
			foundRun = true
			if attempt.Conclusion != "failure" {
				t.Errorf("run 6000 attempt = %+v, want recorded failure", attempt)
			}
		}
	}
	if !foundRun {
		t.Errorf("post-truncated attempts do not include run 6000: %d rows", len(attempts))
	}
	if got := ciCarriedRows(t, h.m, h.id); len(got) != 1 || got["c60"].Listing != ciCarriedListingTruncated {
		t.Errorf("carried rows after post-truncated round = %+v, want retained truncated row", got)
	}
}

func TestCIHistoryCarriedC90C91SelectionAndFailureWarnings(t *testing.T) {
	t.Parallel()

	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "c90", Attempt: 1, Announced: 0, Run: 90,
			Started: ciAt(-150), Created: ciAt(-150), URL: ciRunURL("example/app", 90),
		})
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "c91", Attempt: 1, Announced: 0, Run: 91,
			Started: ciAt(-50), Created: ciAt(-50), URL: ciRunURL("example/app", 91),
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: "-",
		}), "", "")
	})
	h.setRun(ciFakeRun(90, "CI", "main", "c90", "completed", "failure", 1,
		ciAt(-150), ciAt(-150), ciAt(5), ciRunURL("example/app", 90),
		ciFakeJob("unit", "completed", "failure", ciAt(5))))
	h.setRun(ciFakeRun(91, "CI", "main", "c91", "completed", "success", 1,
		ciAt(-50), ciAt(-50), ciAt(5), ciRunURL("example/app", 91)))
	h.proxy.setFail(func(r *http.Request) bool {
		return r.URL.Query().Get("head_sha") == "c90"
	})
	ctx, logs := ciCarriedLogContext()

	h.clock.Advance(10 * time.Second)
	round, err := runCICarriedRoundContext(t, h, ctx)
	if err != nil {
		t.Fatalf("c90 first failure returned error: %v", err)
	}
	if round.Carried.Selected == nil || round.Carried.Selected.Commit != "c90" ||
		!round.Carried.Failed || round.Carried.ListFailures != 1 {
		t.Fatalf("first round carried = %+v", round.Carried)
	}
	if got := ciCarriedRows(t, h.m, h.id)["c90"]; got.Listing != "" || got.ListFailures != 1 ||
		!got.ListFailedAt.Equal(ciAt(10)) {
		t.Errorf("c90 after first failure = %+v", got)
	}
	if len(ciCarriedWarnRecords(t, logs.String())) != 0 {
		t.Errorf("unexpected warning after first failure: %s", logs.String())
	}
	ciAssertChanges(t, h.m, nil)

	h.clock.Advance(10 * time.Second)
	round, err = runCICarriedRoundContext(t, h, ctx)
	if err != nil {
		t.Fatalf("c91 round: %v", err)
	}
	if round.Carried.Selected == nil || round.Carried.Selected.Commit != "c91" ||
		round.Carried.Listing != ciCarriedListingDone {
		t.Fatalf("second round selected = %+v, want c91 done", round.Carried)
	}
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c91", Attempt: 1, StartedAt: ciAt(-50), FinishedAt: ciAt(5),
		}),
	})
	if _, ok := ciCarriedRows(t, h.m, h.id)["c91"]; ok {
		t.Error("c91 carried row was not deleted after finish")
	}
	if got := ciCarriedRows(t, h.m, h.id)["c90"]; got.Listing != "" || got.ListFailures != 1 {
		t.Errorf("c90 changed while c91 was processed: %+v", got)
	}

	for i, wantFailures := range []int{2, 3, 4} {
		h.clock.Advance(10 * time.Second)
		if _, err := runCICarriedRoundContext(t, h, ctx); err != nil {
			t.Fatalf("c90 failure round %d returned error: %v", i+2, err)
		}
		got := ciCarriedRows(t, h.m, h.id)["c90"]
		if got.Listing != "" || got.ListFailures != wantFailures || got.ListFailedAt.IsZero() {
			t.Errorf("c90 after failure %d = %+v", wantFailures, got)
		}
	}
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "c91", Attempt: 1, StartedAt: ciAt(-50), FinishedAt: ciAt(5),
		}),
	})
	warns := ciCarriedWarnRecords(t, logs.String())
	if len(warns) != 1 {
		t.Fatalf("warnings = %d (%s), want exactly one on the third failure", len(warns), logs.String())
	}
	if warns[0]["commit"] != "c90" || warns[0]["error"] == nil || warns[0]["error"] == "" {
		t.Errorf("warning = %+v, want commit c90 and error", warns[0])
	}
}

func TestCIHistoryCarriedSelectionOrder(t *testing.T) {
	t.Parallel()

	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		rows := []ciOldTargetCI{
			{Commit: "c-open-late", Attempt: 1, Run: 10, Created: ciAt(20)},
			{Commit: "c-open-tie-b", Attempt: 1, Run: 11, Created: ciAt(10)},
			{Commit: "c-open-tie-a", Attempt: 1, Run: 12, Created: ciAt(10)},
			{Commit: "c-open-early", Attempt: 1, Run: 13, Created: ciAt(10)},
			{Commit: "c-fail-late", Attempt: 1, Run: 14, Created: ciAt(1)},
			{Commit: "c-fail-tie-b", Attempt: 1, Run: 15, Created: ciAt(100)},
			{Commit: "c-fail-tie-a", Attempt: 1, Run: 16, Created: ciAt(100)},
			{Commit: "c-fail-early", Attempt: 1, Run: 17, Created: ciAt(2)},
		}
		for _, row := range rows {
			row.Started = row.Created
			row.URL = ciRunURL("example/app", row.Run)
			insertCIOldTargetCI(t, db, id, row)
		}
	})
	failedAt := map[string]time.Time{
		"c-fail-early": ciAt(25),
		"c-fail-tie-a": ciAt(25),
		"c-fail-tie-b": ciAt(25),
		"c-fail-late":  ciAt(30),
	}
	for commit, at := range failedAt {
		if err := h.m.db.Exec(
			`UPDATE external_ci_carried SET list_failed_at = ?, list_failures = 1
			 WHERE project_id = ? AND "commit" = ?`,
			timeText(at), h.id, commit,
		).Error; err != nil {
			t.Fatalf("mark %s failed: %v", commit, err)
		}
	}
	for _, commit := range []string{"c-done", "c-truncated"} {
		listing := ciCarriedListingDone
		if commit == "c-truncated" {
			listing = ciCarriedListingTruncated
		}
		if err := h.m.db.Exec(
			`INSERT INTO external_ci_carried (project_id, "commit", created_at, listing)
			 VALUES (?, ?, ?, ?)`,
			h.id, commit, timeText(ciAt(-1000)), listing,
		).Error; err != nil {
			t.Fatalf("insert %s carried row: %v", commit, err)
		}
	}
	want := []string{
		"c-open-early", "c-open-tie-a", "c-open-tie-b", "c-open-late",
		"c-fail-early", "c-fail-tie-a", "c-fail-tie-b", "c-fail-late",
	}
	var got []string
	for {
		var (
			selected ciCarriedRow
			found    bool
		)
		err := dbtx.Write(t.Context(), h.m.db, func(tx *gorm.DB) error {
			row, ok, loadErr := loadCICarriedOpenRow(tx, h.id)
			if loadErr != nil {
				return loadErr
			}
			selected, found = row, ok
			if !found {
				return nil
			}
			return tx.Exec(
				`UPDATE external_ci_carried SET listing = ? WHERE project_id = ? AND "commit" = ?`,
				ciCarriedListingDone, h.id, row.Commit,
			).Error
		})
		if err != nil {
			t.Fatalf("select next carried row: %v", err)
		}
		if !found {
			break
		}
		got = append(got, selected.Commit)
	}
	if !slices.Equal(got, want) {
		t.Errorf("selection order = %v, want %v", got, want)
	}
}

func TestCIHistoryCarriedRollback(t *testing.T) {
	t.Parallel()

	t.Run("round transaction rolls back all rows and positions", func(t *testing.T) {
		t.Parallel()

		fault := dbtest.NewWriteFault()
		h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
			insertCIOldTargetCI(t, db, id, ciOldTargetCI{
				Commit: "c1", Attempt: 1, Announced: 0, Run: 20,
				Started: ciAt(-100), Created: ciAt(-100), URL: ciRunURL("example/app", 20),
			})
			insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
				ciJudgedPositionKey: "-",
			}), "", "")
		}, snapshotFaultModule(fault))
		h.setRun(ciFakeRun(20, "CI", "main", "c1", "completed", "success", 1,
			ciAt(-100), ciAt(1), ciAt(10), ciRunURL("example/app", 20)))
		h.clock.Advance(20 * time.Second)

		dbtest.FailEachWrite(t, h.m.db, fault, func() error {
			_, err := runCICarriedRound(t, h)
			return err
		})

		ciAssertChanges(t, h.m, []ciWantChange{
			ciWant(ChangeTargetCIFinished, ciAt(10), TargetCIFinishedData{
				Commit: "c1", Attempt: 1, StartedAt: ciAt(1), FinishedAt: ciAt(10),
			}),
		})
		if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
			t.Errorf("carried rows = %+v, want deleted after retry", got)
		}
		if rows := ciCarriedTracked(t, h.m, h.id); len(rows) != 0 {
			t.Errorf("tracked rows = %+v, want none", rows)
		}
		if attempts := ciFoldStoredAttempts(t, h.m, h.id, "c1"); len(attempts) != 1 {
			t.Errorf("attempts = %+v, want one", attempts)
		}
		keys := ciFoldPositions(t, h.ciHarness)
		if _, ok := keys[ciRecheckKey]; ok {
			t.Errorf("recheck still set: %v", keys)
		}
		rounds := ciStoredRounds(t, h.m, h.id)
		if len(rounds) != 1 || rounds[0].Commit != "c1" || rounds[0].Announced != 1 {
			t.Errorf("snapshot rounds = %+v", rounds)
		}
	})

	t.Run("listing failure record rolls back with the round transaction", func(t *testing.T) {
		t.Parallel()

		fault := dbtest.NewWriteFault()
		h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
			insertCIOldTargetCI(t, db, id, ciOldTargetCI{
				Commit: "c50", Attempt: 1, Announced: 0, Run: 50,
				Started: ciAt(-100), Created: ciAt(-100), URL: ciRunURL("example/app", 50),
			})
			insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
				ciJudgedPositionKey: "-",
			}), "", "")
		}, snapshotFaultModule(fault))
		h.proxy.setFail(func(r *http.Request) bool {
			return r.URL.Query().Get("head_sha") == "c50"
		})
		h.clock.Advance(10 * time.Second)

		dbtest.FailEachWrite(t, h.m.db, fault, func() error {
			_, err := runCICarriedRound(t, h)
			return err
		})

		carried := ciCarriedRows(t, h.m, h.id)["c50"]
		if carried.Listing != "" || carried.ListFailures != 1 || !carried.ListFailedAt.Equal(ciAt(10)) {
			t.Errorf("carried c50 = %+v, want one recorded failure at 10", carried)
		}
		tracked := ciCarriedTracked(t, h.m, h.id)
		if len(tracked) != 1 || tracked[0].Run != 50 {
			t.Errorf("tracked = %+v, want seed run 50 retained", tracked)
		}
		ciAssertChanges(t, h.m, nil)
	})
}

func TestCIHistoryCarriedNoMarkerLifecycleStagesThenClassifiesOnce(t *testing.T) {
	t.Parallel()

	const runCount = 11
	old := ciAt(0).Add(-ciBaselineSpan - time.Hour)
	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "cLife", Attempt: 1, Announced: 1, Run: 200,
			Started: old, Created: old, URL: ciRunURL("example/app", 200),
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: "-",
		}), "", "")
	})
	runs := make([]fakegithub.WorkflowRun, 0, runCount)
	for i := 0; i < runCount; i++ {
		id := int64(200 + i)
		url := ciRunURL("example/app", id)
		h.gh.SetRunAttempt("example/app", id, 1, ciFakeRun(id, "CI", "main", "cLife", "completed", "success", 1,
			old, old, ciAt(-10), url))
		runs = append(runs, ciFakeRun(id, "CI", "main", "cLife", "completed", "success", 2,
			old, ciAt(1), ciAt(5), url))
	}
	h.gh.SetWorkflowRuns("example/app", runs...)

	h.clock.Advance(10 * time.Second)
	round := mustRunCICarriedRound(t, h)
	if round.Carried.Selected == nil || round.Carried.Listing != ciCarriedListingDone ||
		len(round.Carried.TrackedChanges) != runCount {
		t.Fatalf("listing round = %+v, want done with %d tracked rows", round.Carried, runCount)
	}
	if len(round.Step5.Consumed) != 10 || round.Step5.Requests != 20 {
		t.Errorf("first step 5 consumed %d requests %d, want 10 runs and 20 requests",
			len(round.Step5.Consumed), round.Step5.Requests)
	}
	ciAssertChanges(t, h.m, nil)
	carried := ciCarriedRows(t, h.m, h.id)["cLife"]
	if carried.Listing != ciCarriedListingDone || carried.Announced != 1 {
		t.Errorf("carried after staging = %+v, want done announced 1", carried)
	}
	tracked := ciCarriedTracked(t, h.m, h.id)
	if len(tracked) != 1 || tracked[0].Run != 210 || !tracked[0].LastReadAt.IsZero() {
		t.Errorf("tracked after staging = %+v, want one pending run", tracked)
	}
	if got := ciHistoryAttemptCount(t, h.m, h.id); got != 20 {
		t.Errorf("staged attempts = %d, want 20", got)
	}

	h.clock.Advance(10 * time.Second)
	round = mustRunCICarriedRound(t, h)
	if len(round.Step5.Consumed) != 1 || round.Step5.Requests != 2 {
		t.Errorf("second step 5 consumed %d requests %d, want final run and 2 requests",
			len(round.Step5.Consumed), round.Step5.Requests)
	}
	wantChange := []ciWantChange{
		ciWant(ChangeTargetCIFinished, ciAt(5), TargetCIFinishedData{
			Commit: "cLife", Attempt: 2, StartedAt: ciAt(1), FinishedAt: ciAt(5),
		}),
	}
	ciAssertChanges(t, h.m, wantChange)
	if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
		t.Errorf("carried rows after finish = %+v, want deleted", got)
	}
	if rows := ciCarriedTracked(t, h.m, h.id); len(rows) != 0 {
		t.Errorf("tracked rows after finish = %+v, want none", rows)
	}
	if got := ciHistoryAttemptCount(t, h.m, h.id); got != 22 {
		t.Errorf("attempts after finish = %d, want 22", got)
	}
	rounds := ciStoredRounds(t, h.m, h.id)
	if len(rounds) != 1 || rounds[0].Commit != "cLife" || rounds[0].Attempt != 2 ||
		rounds[0].Announced != 2 || rounds[0].Result != "passed" {
		t.Errorf("snapshot rounds = %+v", rounds)
	}

	// Another round does not classify the stored attempts again.
	h.clock.Advance(10 * time.Second)
	mustRunCICarriedRound(t, h)
	ciAssertChanges(t, h.m, wantChange)
	if got := ciHistoryAttemptCount(t, h.m, h.id); got != 22 {
		t.Errorf("attempts after extra round = %d, want 22", got)
	}
}

func ciC80Base() time.Time {
	return ciAt(0).Add(-40 * 24 * time.Hour)
}

func ciC80Runs() ([]fakegithub.WorkflowRun, []fakegithub.WorkflowRun) {
	base := ciC80Base()
	current := make([]fakegithub.WorkflowRun, 0, 401)
	attempt1s := make([]fakegithub.WorkflowRun, 0, 400)
	for i := 0; i < 400; i++ {
		id := int64(2000 + i)
		created := base.Add(time.Duration(i) * 2 * time.Second)
		url := ciRunURL("example/app", id)
		current = append(current, ciFakeRun(id, "CI", "main", "c80", "completed", "success", 2,
			created, created.Add(60*time.Second), created.Add(100*time.Second), url))
		attempt1s = append(attempt1s, ciFakeRun(id, "CI", "main", "c80", "completed", "success", 1,
			created, created, created.Add(50*time.Second), url))
	}
	windowCreated := ciAt(0).Add(-1200 * time.Second)
	current = append(current, ciFakeRun(9000, "CI", "main", "cWin", "completed", "success", 1,
		windowCreated, windowCreated, windowCreated.Add(50*time.Second), ciRunURL("example/app", 9000)))
	return current, attempt1s
}

func newCIC80Harness(t *testing.T) *ciCarriedHarness {
	t.Helper()
	created := ciC80Base()
	return newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "c80", Attempt: 1, Announced: 1, Run: 2000,
			Started: created, Created: created, URL: ciRunURL("example/app", 2000),
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: "-",
		}), "", "")
	})
}

func TestCIHistoryCarriedC80ListingBudgetExemption(t *testing.T) {
	t.Parallel()

	h := newCIC80Harness(t)
	current, _ := ciC80Runs()
	h.gh.SetWorkflowRuns("example/app", current...)

	in := ciHistoryRoundInput(t, h.m, h.id)
	budget := newCIFetchBudget(h.m)
	budget.startedAt = ciAt(0)
	budget.now = func() time.Time { return ciAt(0).Add(2 * ciReadBudgetWindow) }
	budget.list = ciWindowListMaxRequests

	result, err := h.m.fetchCIHistoryCarried(t.Context(), in, budget)
	if err != nil {
		t.Fatalf("fetch carried listing: %v", err)
	}
	if result.Listing != ciCarriedListingDone || result.Selected.Commit != "c80" {
		t.Fatalf("listing result = %+v, want done for c80", result)
	}
	if len(result.Runs) != 400 || len(result.TrackedChanges) != 400 {
		t.Errorf("listed runs = %d tracked changes = %d, want 400 each",
			len(result.Runs), len(result.TrackedChanges))
	}
	for _, change := range result.TrackedChanges {
		if !change.Row.LastReadAt.IsZero() {
			t.Errorf("tracked change = %+v, want pending row", change)
			break
		}
		if change.Existing && change.Row.Run != 2000 {
			t.Errorf("tracked change = %+v, want only seed run 2000 existing", change)
			break
		}
	}
	if budget.list != ciWindowListMaxRequests+4 {
		t.Errorf("budget list count = %d, want %d", budget.list, ciWindowListMaxRequests+4)
	}
	var listingQueries []url.Values
	for _, req := range h.gh.Requests() {
		if req.Path != "/repos/example/app/actions/runs" {
			continue
		}
		values, parseErr := url.ParseQuery(req.Query)
		if parseErr != nil {
			t.Fatalf("parse query %q: %v", req.Query, parseErr)
		}
		if values.Get("head_sha") == "c80" {
			listingQueries = append(listingQueries, values)
		}
	}
	if len(listingQueries) != 4 {
		t.Fatalf("listing queries = %d, want 4 pages", len(listingQueries))
	}
	for i, values := range listingQueries {
		if values.Get("page") != fmt.Sprint(i+1) || values.Get("per_page") != "100" ||
			values.Get("branch") != "main" || values.Get("event") != "push" {
			t.Errorf("listing query %d = %v", i+1, values)
		}
	}
}

func TestCIHistoryCarriedC80Rounds(t *testing.T) {
	t.Parallel()

	h := newCIC80Harness(t)
	current, attempt1s := ciC80Runs()
	h.gh.SetWorkflowRuns("example/app", current...)
	for _, run := range attempt1s {
		h.gh.SetRunAttempt("example/app", run.ID, 1, run)
	}

	requestsBefore := len(h.gh.Requests())
	round := mustRunCICarriedRound(t, h)
	if round.Carried.Selected == nil || round.Carried.Listing != ciCarriedListingDone ||
		len(round.Carried.Runs) != 400 || len(round.Carried.TrackedChanges) != 400 {
		t.Fatalf("first round listing = %+v, want done with 400 runs", round.Carried)
	}
	for _, change := range round.Carried.TrackedChanges {
		if !change.Row.LastReadAt.IsZero() {
			t.Errorf("listed run %d last_read_at = %v, want empty", change.Row.Run, change.Row.LastReadAt)
			break
		}
	}
	requests := h.gh.Requests()
	var listingPages []string
	for _, req := range requests[requestsBefore:] {
		if req.Path != "/repos/example/app/actions/runs" {
			continue
		}
		values, _ := url.ParseQuery(req.Query)
		if values.Get("head_sha") == "c80" {
			listingPages = append(listingPages, values.Get("page"))
		}
	}
	if !slices.Equal(listingPages, []string{"1", "2", "3", "4"}) {
		t.Errorf("c80 listing pages = %v, want 1..4", listingPages)
	}
	if round.Step5.Requests != 20 {
		t.Errorf("first round step 5 requests = %d, want 20", round.Step5.Requests)
	}
	ciAssertChanges(t, h.m, nil)
	if got := ciHistoryAttemptCount(t, h.m, h.id); got != 20 {
		t.Errorf("staged attempts after first round = %d, want 20", got)
	}
	tracked := ciCarriedTracked(t, h.m, h.id)
	if len(tracked) != 390 {
		t.Errorf("tracked after first round = %d, want 390", len(tracked))
	}
	for _, row := range tracked {
		if !row.LastReadAt.IsZero() {
			t.Errorf("tracked run %d last_read_at set while unfinished", row.Run)
			break
		}
	}

	rounds := 1
	for {
		if got := ciCarriedRows(t, h.m, h.id); len(got) == 0 {
			break
		}
		if rounds >= 45 {
			t.Fatalf("carried row not deleted after %d rounds", rounds)
		}
		before := len(h.gh.Requests())
		round = mustRunCICarriedRound(t, h)
		rounds++
		nonList := 0
		for _, req := range h.gh.Requests()[before:] {
			if strings.HasPrefix(req.Path, "/repos/example/app/actions/runs/") {
				nonList++
			}
		}
		if nonList > ciStep5RequestLimit {
			t.Errorf("round %d attempt requests = %d, want at most %d", rounds, nonList, ciStep5RequestLimit)
		}
		if round.Step5.Requests > ciStep5RequestLimit {
			t.Errorf("round %d step 5 requests = %d, want at most %d", rounds, round.Step5.Requests, ciStep5RequestLimit)
		}
	}
	if rounds != 40 {
		t.Errorf("rounds to finish c80 = %d, want 40", rounds)
	}
	if got := ciHistoryAttemptCount(t, h.m, h.id); got != 800 {
		t.Errorf("attempts after finish = %d, want 800", got)
	}
	if rows := ciCarriedTracked(t, h.m, h.id); len(rows) != 0 {
		t.Errorf("tracked rows after finish = %+v, want none", rows)
	}
	changes := h.changes()
	if len(changes) != 1 {
		t.Fatalf("changes = %v, want one finished attempt 2", ciChangeKinds(changes))
	}
	finished, ok := ciDecodeChange(t, changes[0]).(TargetCIFinishedData)
	if changes[0].Kind != ChangeTargetCIFinished || !ok || finished.Commit != "c80" ||
		finished.Attempt != 2 ||
		!finished.StartedAt.Equal(ciC80Base().Add(60*time.Second)) ||
		!finished.FinishedAt.Equal(ciC80Base().Add(898*time.Second)) {
		t.Errorf("finished change = %s %#v", changes[0].Kind, ciDecodeChange(t, changes[0]))
	}

	// The window run is consumed in the next round without changes.
	mustRunCICarriedRound(t, h)
	after := h.changes()
	if len(after) != len(changes) || !slices.Equal(ciChangeKinds(after), ciChangeKinds(changes)) {
		t.Errorf("changes after window round = %v, want %v", ciChangeKinds(after), ciChangeKinds(changes))
	}
	if rows := ciCarriedTracked(t, h.m, h.id); len(rows) != 0 {
		t.Errorf("tracked rows after window round = %+v, want none", rows)
	}
	if got := ciHistoryAttemptCount(t, h.m, h.id); got != 801 {
		t.Errorf("attempts after window round = %d, want 801", got)
	}
}

func TestCIHistoryCarriedListedRunsBlockEarlyConclusion(t *testing.T) {
	t.Parallel()

	day := 24 * time.Hour
	r1Created := ciAt(0).Add(-40 * day)
	r2Created := r1Created.Add(10 * time.Minute)
	r1End := ciAt(0).Add(-20 * day)
	r2End := ciAt(20)

	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "cCarried", Attempt: 1, Announced: 0, Run: 100,
			Started: r1Created, Created: r1Created, URL: ciRunURL("example/app", 100),
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(map[string]string{
			ciJudgedPositionKey: "-",
		}), "", "")
	})
	var fillerAttempts []ciAttemptRow
	r1 := ciFakeRun(100, "CI", "main", "cCarried", "completed", "success", 1,
		r1Created, r1Created, r1End, ciRunURL("example/app", 100))
	r2 := ciFakeRun(102, "CI", "main", "cCarried", "in_progress", "", 1,
		r2Created, r2Created, r2Created, ciRunURL("example/app", 102))
	h.setRun(r1)
	h.setRun(r2)
	base := ciAt(0).Add(-39 * day)
	for i := 0; i < 100; i++ {
		id := int64(1000 + i)
		created := base.Add(time.Duration(i) * time.Second)
		commit := fmt.Sprintf("filler-%03d", i)
		h.setRun(ciFakeRun(id, "CI", "main", commit, "completed", "neutral", 1,
			created, created, created.Add(time.Second), ciRunURL("example/app", id)))
		fillerAttempts = append(fillerAttempts, ciAttemptRow{
			Run: id, Attempt: 1, Commit: commit, CreatedAt: created,
			StartedAt: created, FinishedAt: created.Add(time.Second),
			Conclusion: "neutral", URL: ciRunURL("example/app", id),
		})
	}
	seedCIAttempts(t, h.m, h.id, fillerAttempts...)

	mustRunCICarriedRound(t, h)
	ciAssertChanges(t, h.m, nil)
	carried := ciCarriedRows(t, h.m, h.id)["cCarried"]
	if carried.Listing != ciCarriedListingDone {
		t.Errorf("carried row = %+v, want listing done", carried)
	}
	tracked := ciCarriedTracked(t, h.m, h.id)
	if len(tracked) != 1 || tracked[0].Run != 102 || tracked[0].LastReadAt.IsZero() {
		t.Errorf("tracked after first round = %+v, want R2 in progress", tracked)
	}

	h.advanceTo(ciAt(21))
	h.setRun(ciFakeRun(102, "CI", "main", "cCarried", "completed", "failure", 1,
		r2Created, r2Created, r2End, ciRunURL("example/app", 102),
		ciFakeJob("unit", "completed", "failure", r2End)))
	mustRunCICarriedRound(t, h)
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFinished, r2End, TargetCIFinishedData{
			Commit: "cCarried", Attempt: 1, StartedAt: r1Created, FinishedAt: r2End,
		}),
		ciWant(ChangeTargetCIFailed, r2End, TargetCIFailedData{
			Commit: "cCarried", Failed: []string{"unit"}, URL: ciRunURL("example/app", 102),
		}),
	})
	if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
		t.Errorf("carried rows = %+v, want cCarried deleted", got)
	}
	if rows := ciCarriedTracked(t, h.m, h.id); len(rows) != 0 {
		t.Errorf("tracked = %+v, want none", rows)
	}
	attempts := ciFoldStoredAttempts(t, h.m, h.id, "cCarried")
	if len(attempts) != 2 {
		t.Errorf("attempts for cCarried = %+v, want two", attempts)
	}
}

func TestCIHistoryCarriedUnfinishedRecheckWaitsForListing(t *testing.T) {
	t.Parallel()

	day := 24 * time.Hour
	r1Created := ciAt(0).Add(-40 * day)
	r2Created := r1Created.Add(10 * time.Minute)
	r1End := ciAt(5)
	r2End := ciAt(10)
	r1URL := ciRunURL("example/app", 100)
	r2URL := ciRunURL("example/app", 102)

	h := newCICarriedHarness(t, func(t *testing.T, db *gorm.DB, id ProjectID) {
		insertCIOldTargetCI(t, db, id, ciOldTargetCI{
			Commit: "cCarried", Attempt: 1, Announced: 0, Run: 100,
			Started: r1Created, Created: r1Created, URL: r1URL,
		})
		insertCIOldPosition(t, db, id, ciCarriedOldPositionKeys(nil), "", "")
	})
	seedCIAttempts(t, h.m, h.id, ciAttemptRow{
		Run: 100, Attempt: 1, Commit: "cCarried", CreatedAt: r1Created, StartedAt: r1Created,
		FinishedAt: r1End, Conclusion: "failure", FailedJobs: []string{"unit"}, URL: r1URL,
	})
	h.setRun(ciFakeRun(100, "CI", "main", "cCarried", "completed", "failure", 1,
		r1Created, r1Created, r1End, r1URL, ciFakeJob("unit", "completed", "failure", r1End)))
	h.setRun(ciFakeRun(102, "CI", "main", "cCarried", "completed", "failure", 1,
		r2Created, r2Created, r2End, r2URL, ciFakeJob("unit", "completed", "failure", r2End)))
	h.proxy.setFail(func(r *http.Request) bool {
		return r.URL.Query().Get("head_sha") == "cCarried"
	})

	mustRunCICarriedRound(t, h)
	ciAssertChanges(t, h.m, nil)
	carried := ciCarriedRows(t, h.m, h.id)["cCarried"]
	if carried.Listing != "" || carried.ListFailures != 1 {
		t.Errorf("carried after failed listing = %+v, want open with one failure", carried)
	}
	if facts := h.facts(); facts.CIFailure != nil {
		t.Errorf("failure after carried recheck = %+v, want none", facts.CIFailure)
	}

	h.proxy.setFail(nil)
	h.advanceTo(ciAt(20))
	mustRunCICarriedRound(t, h)
	ciAssertChanges(t, h.m, []ciWantChange{
		ciWant(ChangeTargetCIFailed, r1End, TargetCIFailedData{
			Commit: "cCarried", Failed: []string{"unit"}, URL: r1URL,
		}),
		ciWant(ChangeTargetCIFinished, r2End, TargetCIFinishedData{
			Commit: "cCarried", Attempt: 1, StartedAt: r1Created, FinishedAt: r2End,
		}),
	})
	if got := ciCarriedRows(t, h.m, h.id); len(got) != 0 {
		t.Errorf("carried rows = %+v, want cCarried deleted", got)
	}
	if rows := ciCarriedTracked(t, h.m, h.id); len(rows) != 0 {
		t.Errorf("tracked = %+v, want none", rows)
	}
}

func TestCIHistoryFoldCarriedUnfinishedRecheckDefersStagedAttempt(t *testing.T) {
	t.Parallel()

	baseline, since := ciHistoryBaselineTimes()
	h := newCIFoldHarness(t, map[string]string{
		ciBaselineKey: timeText(baseline),
		ciSinceKey:    timeText(since),
		ciRecheckKey:  ciRecheckPending,
	})
	seedCICarried(t, h.m, h.id, ciCarriedRow{
		Commit: "cCarried", CreatedAt: ciAt(0), Listing: ciCarriedListingOpen,
	})
	url := ciRunURL(h.project, 100)
	runFailed := ciFoldRun(100, "cCarried", "CI", 1, "completed", "failure", ciAt(0), ciAt(1), ciAt(5),
		ciFoldJob("unit", "completed", "failure", ciAt(5)))
	runFailed.URL = url
	runActive := ciFoldRun(102, "cCarried", "CI", 1, "in_progress", "", ciAt(2), ciAt(3), ciAt(4))
	seedCIAttempts(t, h.m, h.id, ciAttemptRow{
		Run: 100, Attempt: 1, Commit: "cCarried", CreatedAt: ciAt(0), StartedAt: ciAt(1),
		FinishedAt: ciAt(5), Conclusion: "failure", FailedJobs: []string{"unit"}, URL: url,
	})
	applyCIFoldPlan(t, h, ciFoldPlan{
		Target: "main", SnapshotRuns: []ciRun{runFailed, runActive}, SnapshotComplete: true,
		CurrentRuns: []ciRun{runFailed, runActive},
	})
	ciAssertChanges(t, h.m, nil)
}
