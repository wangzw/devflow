package train

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit"
	trainapi "github.com/wangzw/devflow/internal/train"
)

func segmentQueryGet(t *testing.T, h *testkit.Harness, path string) (trainapi.SegmentResponse, map[string]any) {
	t.Helper()
	res := l2TrainDo(t, h, http.MethodGet, path, "")
	if res.status != http.StatusOK {
		t.Fatalf("GET %s status = %d, body=%s", path, res.status, res.body)
	}
	var response trainapi.SegmentResponse
	if err := json.Unmarshal(res.body, &response); err != nil {
		t.Fatalf("decoding GET %s response %s: %v", path, res.body, err)
	}
	return response, l2TrainDecodeMap(t, res.body)
}

func segmentQueryRequireAbsent(t *testing.T, document map[string]any, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, present := document[key]; present {
			t.Fatalf("response contains %q, want omitted: %#v", key, document)
		}
	}
}

func segmentQueryOldSchema(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("segment query: cannot locate test source")
	}
	path := filepath.Join(filepath.Dir(file), "..", "..", "..", "train", "migrations", "sqlite", "0001_train_schema.sql")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("segment query: reading old train schema %s: %v", path, err)
	}
	return string(data)
}

func segmentQuerySeedOldDatabase(t *testing.T, h *testkit.Harness) {
	t.Helper()
	path := filepath.Join(h.DataDir(), "state.db")
	db, err := gorm.Open(sqlite.Dialector(dbtx.DSN(path)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("segment query: opening old database: %v", err)
	}
	mustExec := func(statement string, args ...any) {
		t.Helper()
		if execErr := db.Exec(statement, args...).Error; execErr != nil {
			t.Fatalf("segment query: seeding %q: %v", statement, execErr)
		}
	}
	mustExec(segmentQueryOldSchema(t))
	mustExec(`CREATE TABLE db_migrations (
		module TEXT NOT NULL,
		file TEXT NOT NULL,
		applied_at TIMESTAMP NOT NULL,
		PRIMARY KEY (module, file)
	)`)
	mustExec(`INSERT INTO db_migrations (module, file, applied_at) VALUES (?, ?, ?)`,
		trainapi.ModuleName, "0001_train_schema.sql", "2026-01-01T00:00:00Z")
	mustExec(`INSERT INTO train_targets (repo, target, updated) VALUES (?, ?, ?)`,
		"project:1", "main", "2026-01-01T00:00:00Z")
	mustExec(`INSERT INTO train_segments
		(id, repo, target, branch, kind, base, head, tag, requested_by, state, accepted_at, ended)
		VALUES (?, ?, ?, ?, 'segment', ?, ?, ?, ?, 'voided', ?, ?)`,
		1, "project:1", "main", "train/main/old-retained", "old-base", "old-retained-head",
		"old-retained", "tester", "2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z")
	mustExec(`INSERT INTO train_segments
		(id, repo, target, branch, kind, base, head, tag, requested_by, state, accepted_at, ended)
		VALUES (?, ?, ?, ?, 'segment', ?, ?, ?, ?, 'voided', ?, ?)`,
		2, "project:1", "main", "train/main/old-cleaned", "old-base", "old-cleaned-head",
		"old-cleaned", "tester", "2026-01-01T00:00:00Z", "2026-01-01T02:00:00Z")
	mustExec(`INSERT INTO train_events (repo, target, at, type, payload) VALUES (?, ?, ?, ?, ?)`,
		"project:1", "main", "2026-01-01T00:15:00Z", "segment_voided",
		`{"schema_version":1,"segment_id":1,"branch":"train/main/old-retained","head":"old-retained-head","reason":"cancelled","reason_detail":"retained detail","by":"ops","next_base":"old-base"}`)
	raw, err := db.DB()
	if err != nil {
		t.Fatalf("segment query: old database handle: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("segment query: closing old database: %v", err)
	}
}

func segmentQueryAssertProblem(t *testing.T, res l2TrainHTTPResult, wantStatus int, wantCode apperr.Code) map[string]any {
	t.Helper()
	document := l2TrainAssertProblem(t, res, wantStatus, apperr.ProblemType(wantCode))
	if count := strings.Count(string(res.body), apperr.ProblemTypePrefix); count != 1 {
		t.Fatalf("segment query problem contains %d %q prefixes, want 1: %s", count, apperr.ProblemTypePrefix, res.body)
	}
	return document
}

func segmentQuerySubmit(t *testing.T, f *trainL2TwoProjectFixture, project, target, branch, head, base, tag string) int64 {
	t.Helper()
	response := f.Submit(project, map[string]any{
		"target":       target,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"tag":          tag,
		"requested_by": "segment-query-test",
	})
	response.RequireOK(t)
	submit := trainL2DecodeJSON[trainapi.SubmitResponse](t, response.Body, "train.submit")
	if submit.SegmentID <= 0 {
		t.Fatalf("segment query: submitted segment id = %d, want positive", submit.SegmentID)
	}
	return submit.SegmentID
}

// TestSegmentQueryL2 checks train.segment across all six states, conditional
// fields, voided persistence across event retention cleanup, upgrade backfill
// from retained events, project scoping, not-found and invalid-target reads.
func TestSegmentQueryL2(t *testing.T) {
	t.Run("states and conditional fields", func(t *testing.T) {
		one := 1
		h := l2TrainStart(t, func(env *l2TrainEnv) {
			env.train = func(c *trainapi.Config) { c.MaxConcurrentJobs = &one }
		})
		base := l2TrainPrepareTarget(t, h, "main")
		headA := l2TrainCreateBranch(t, h, "train/main/seg-state-a", base, map[string]string{"seg/state-a.txt": "a\n"})
		idA := l2TrainSubmitSegment(t, h, "main", "train/main/seg-state-a", headA, base, "state-a")
		headB := l2TrainCreateBranch(t, h, "train/main/seg-state-b", headA, map[string]string{"seg/state-b.txt": "b\n"})
		idB := l2TrainSubmitSegment(t, h, "main", "train/main/seg-state-b", headB, headA, "state-b")
		l2TrainSync(t, h, "main")
		l2TrainWaitCheckingWithPR(t, h, idA)

		status := l2TrainGetStatus(t, h, "main")
		if got := l2TrainFindSegment(t, status, idB); got.State != "accepted" {
			t.Fatalf("segment B state = %q, want accepted behind a resource-blocked predecessor", got.State)
		}
		accepted, acceptedJSON := segmentQueryGet(t, h, fmt.Sprintf("/api/v1/trains/segments/%d", idB))
		if accepted.SegmentID != idB || accepted.Target != "main" || accepted.Branch != "train/main/seg-state-b" ||
			accepted.Base != headA || accepted.Head != headB || accepted.Tag != "state-b" ||
			accepted.State != "accepted" || accepted.AcceptedFailure || accepted.Failed ||
			accepted.Voided != nil || accepted.LandedAt != nil || accepted.Failure != nil {
			t.Fatalf("accepted segment = %+v, want accepted segment %d with original fields and no conditional members", accepted, idB)
		}
		segmentQueryRequireAbsent(t, acceptedJSON, "voided", "landed_at", "failure")
		if tag, ok := acceptedJSON["tag"]; !ok || tag != "state-b" {
			t.Fatalf("accepted JSON tag = %#v (present %v), want state-b", tag, ok)
		}

		checking, checkingJSON := segmentQueryGet(t, h, fmt.Sprintf("/api/v1/trains/segments/%d", idA))
		if checking.SegmentID != idA || checking.Target != "main" || checking.Branch != "train/main/seg-state-a" ||
			checking.Base != base || checking.Head != headA || checking.Tag != "state-a" ||
			checking.State != "checking" || checking.AcceptedFailure || checking.Failed ||
			checking.Voided != nil || checking.LandedAt != nil || checking.Failure != nil {
			t.Fatalf("checking segment = %+v, want checking segment %d with original fields", checking, idA)
		}
		segmentQueryRequireAbsent(t, checkingJSON, "voided", "landed_at", "failure")

		status = l2TrainGetStatus(t, h, "main")
		segmentA := l2TrainFindSegment(t, status, idA)
		if segmentA.CheckPR == nil {
			t.Fatalf("segment A has no check PR: %+v", segmentA)
		}
		l2TrainFailSegment(t, h, "main", idA, headA, *segmentA.CheckPR, 5101, 5102, 5103, 5104,
			"=== RUN   TestSegmentQueryFailed\n--- FAIL: TestSegmentQueryFailed (0.01s)\n")
		failed, failedJSON := segmentQueryGet(t, h, fmt.Sprintf("/api/v1/trains/segments/%d", idA))
		if failed.State != "failed" || failed.SegmentID != idA || failed.Target != "main" ||
			!failed.Failed || failed.AcceptedFailure || failed.Voided != nil || failed.LandedAt != nil {
			t.Fatalf("failed segment = %+v, want failed segment without voided or landed_at", failed)
		}
		if failed.Failure == nil || len(failed.Failure.Checks) != 1 {
			t.Fatalf("failed segment evidence = %+v, want one failed check", failed.Failure)
		}
		check := failed.Failure.Checks[0]
		if check.Check != "unit" || check.Source != "check_run" || check.RunID == nil || *check.RunID != 5101 ||
			check.Job == nil || *check.Job != "unit" || check.Conclusion == nil || *check.Conclusion != "failure" ||
			len(check.Tests) != 1 || check.Tests[0] != "TestSegmentQueryFailed" {
			t.Fatalf("failed check = %+v, want unit check run 5101 with TestSegmentQueryFailed", check)
		}
		if !reflect.DeepEqual(failed.Failure.DiffFiles, []string{"seg/state-a.txt"}) ||
			failed.Failure.DiffFileCount != 1 || failed.Failure.Attempts != 1 {
			t.Fatalf("failed evidence diff/attempts = %+v, want seg/state-a.txt count 1 attempts 1", failed.Failure)
		}
		segmentQueryRequireAbsent(t, failedJSON, "voided", "landed_at")
		if failureJSON, ok := failedJSON["failure"].(map[string]any); !ok || len(failureJSON) == 0 {
			t.Fatalf("failed JSON failure = %#v, want failure evidence", failedJSON["failure"])
		}

		l2TrainPostOK(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/accept", idA), map[string]any{
			"reason": "known flaky", "requested_by": "ops",
		})
		passed, passedJSON := segmentQueryGet(t, h, fmt.Sprintf("/api/v1/trains/segments/%d", idA))
		if passed.State != "passed" || passed.SegmentID != idA || !passed.AcceptedFailure ||
			passed.Failed || passed.Failure != nil || passed.Voided != nil || passed.LandedAt != nil {
			t.Fatalf("passed segment = %+v, want passed with accepted_failure true and cleared failure", passed)
		}
		if passedJSON["accepted_failure"] != true || passedJSON["failed"] != false {
			t.Fatalf("passed JSON flags = accepted_failure:%v failed:%v, want true/false", passedJSON["accepted_failure"], passedJSON["failed"])
		}
		segmentQueryRequireAbsent(t, passedJSON, "voided", "landed_at", "failure")

		l2TrainSeedTargetSuccess(t, h, headA, 5105, 5106)
		l2TrainSync(t, h, "main")
		landed, landedJSON := segmentQueryGet(t, h, fmt.Sprintf("/api/v1/trains/segments/%d", idA))
		if landed.State != "landed" || landed.SegmentID != idA || !landed.AcceptedFailure || landed.Failed ||
			landed.Voided != nil || landed.Failure != nil || landed.LandedAt == nil {
			t.Fatalf("landed segment = %+v, want landed with landed_at and accepted_failure true", landed)
		}
		if landed.LandedAt.Location() != time.UTC {
			t.Fatalf("landed_at location = %v, want UTC", landed.LandedAt.Location())
		}
		segmentQueryRequireAbsent(t, landedJSON, "voided", "failure")
		if _, present := landedJSON["landed_at"]; !present {
			t.Fatalf("landed JSON lacks landed_at: %#v", landedJSON)
		}
	})

	t.Run("voided survives event retention cleanup", func(t *testing.T) {
		h := l2TrainStart(t, func(env *l2TrainEnv) {
			env.train = func(c *trainapi.Config) {
				c.FailureTimeout = 7200 * time.Hour
				c.HistoryRetention = 1440 * time.Hour
				c.EventRetention = 720 * time.Hour
				c.CleanupInterval = l2RetCleanupInterval
			}
		})
		base := l2TrainPrepareTarget(t, h, "main")
		id, head, pr := l2TrainCreateCheckingSegment(t, h, "main", "train/main/seg-voided-retention", base, "voided-retention", nil)
		l2TrainFailSegment(t, h, "main", id, head, pr, 5201, 5202, 5203, 5204,
			"=== RUN   TestSegmentQueryVoided\n--- FAIL: TestSegmentQueryVoided (0.01s)\n")
		cancelAt := h.Clock().Now().UTC()
		l2TrainPostOK(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/cancel", id), map[string]any{
			"reason": "stop for segment query", "requested_by": "ops",
		})
		h.WaitTrainIdle()

		before, beforeJSON := segmentQueryGet(t, h, fmt.Sprintf("/api/v1/trains/segments/%d", id))
		if before.State != "voided" || before.SegmentID != id || !before.Failed || before.Failure == nil ||
			before.AcceptedFailure || before.LandedAt != nil || before.Voided == nil {
			t.Fatalf("voided segment = %+v, want voided retaining failed state and evidence", before)
		}
		if before.Voided.Reason != "cancelled" || before.Voided.ReasonDetail != "stop for segment query" ||
			!before.Voided.At.Equal(cancelAt) || before.Voided.At.Location() != time.UTC {
			t.Fatalf("voided fields = %+v, want cancelled/stop for segment query at %v UTC", before.Voided, cancelAt)
		}
		voidedJSON, ok := beforeJSON["voided"].(map[string]any)
		if !ok || voidedJSON["reason"] != "cancelled" || voidedJSON["reason_detail"] != "stop for segment query" {
			t.Fatalf("voided JSON = %#v, want cancelled with reason detail", beforeJSON["voided"])
		}
		segmentQueryRequireAbsent(t, beforeJSON, "landed_at")

		status, events, problem := l2TrainGetEvents(t, h, "main", "0")
		if status != http.StatusOK {
			t.Fatalf("events before cleanup status = %d, problem=%v", status, problem)
		}
		sawVoided := false
		for _, event := range events.Events {
			if event.Type == "segment_voided" && event.SegmentID == id {
				sawVoided = true
				if event.Reason != "cancelled" || event.ReasonDetail != "stop for segment query" {
					t.Fatalf("segment_voided event = %+v, want cancelled with reason detail", event)
				}
			}
		}
		if !sawVoided {
			t.Fatalf("events before cleanup lack segment_voided for %d: %+v", id, events.Events)
		}

		l2RetAdvanceCleanup(t, h, 721*time.Hour)
		status, _, problem = l2TrainGetEvents(t, h, "main", "0")
		if status != http.StatusGone {
			t.Fatalf("events after retention cleanup status = %d, want 410; problem=%v", status, problem)
		}
		after, afterJSON := segmentQueryGet(t, h, fmt.Sprintf("/api/v1/trains/segments/%d", id))
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("segment changed after event cleanup:\nbefore=%+v\nafter=%+v", before, after)
		}
		if !reflect.DeepEqual(beforeJSON["voided"], afterJSON["voided"]) {
			t.Fatalf("voided JSON changed after event cleanup: before=%#v after=%#v", beforeJSON["voided"], afterJSON["voided"])
		}
	})

	t.Run("upgrade backfill uses retained event and at-only cleaned", func(t *testing.T) {
		h := l2TrainStart(t, func(env *l2TrainEnv) {
			env.beforeStart = func(h *testkit.Harness) {
				segmentQuerySeedOldDatabase(t, h)
			}
		})
		h.WaitTrainIdle()

		retained, retainedJSON := segmentQueryGet(t, h, "/api/v1/trains/segments/1")
		if retained.SegmentID != 1 || retained.Target != "main" || retained.Branch != "train/main/old-retained" ||
			retained.Base != "old-base" || retained.Head != "old-retained-head" || retained.Tag != "old-retained" ||
			retained.State != "voided" || retained.AcceptedFailure || retained.Failed || retained.Failure != nil || retained.LandedAt != nil {
			t.Fatalf("upgraded retained segment = %+v, want voided with original immutable fields", retained)
		}
		wantRetainedAt := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
		if retained.Voided == nil || retained.Voided.Reason != "cancelled" || retained.Voided.ReasonDetail != "retained detail" ||
			!retained.Voided.At.Equal(wantRetainedAt) || retained.Voided.At.Location() != time.UTC {
			t.Fatalf("upgraded retained voided = %+v, want event reason/detail and ended time %v UTC", retained.Voided, wantRetainedAt)
		}
		segmentQueryRequireAbsent(t, retainedJSON, "landed_at", "failure")

		cleaned, cleanedJSON := segmentQueryGet(t, h, "/api/v1/trains/segments/2")
		if cleaned.SegmentID != 2 || cleaned.Target != "main" || cleaned.Branch != "train/main/old-cleaned" ||
			cleaned.Base != "old-base" || cleaned.Head != "old-cleaned-head" || cleaned.Tag != "old-cleaned" ||
			cleaned.State != "voided" || cleaned.AcceptedFailure || cleaned.Failed || cleaned.Failure != nil || cleaned.LandedAt != nil {
			t.Fatalf("upgraded cleaned segment = %+v, want voided with original immutable fields", cleaned)
		}
		wantCleanedAt := time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC)
		if cleaned.Voided == nil || cleaned.Voided.Reason != "" || cleaned.Voided.ReasonDetail != "" ||
			!cleaned.Voided.At.Equal(wantCleanedAt) || cleaned.Voided.At.Location() != time.UTC {
			t.Fatalf("upgraded cleaned voided = %+v, want empty reason/detail and ended time %v UTC", cleaned.Voided, wantCleanedAt)
		}
		segmentQueryRequireAbsent(t, cleanedJSON, "landed_at", "failure")
	})

	t.Run("project scoping and errors", func(t *testing.T) {
		f := startTwoProjectFixture(t)
		aBase := f.PrepareTarget(f.A.Name, f.A.Target)
		bBase := f.PrepareTarget(f.B.Name, f.B.Target)
		aHead, gotABase := f.CreateSegmentBranch(f.A.Name, f.A.Target, "train/main/seg-scope-a", map[string]string{"scope/a.txt": "a\n"})
		if gotABase != aBase {
			t.Fatalf("project A base = %q, want %q", gotABase, aBase)
		}
		bHead, gotBBase := f.CreateSegmentBranch(f.B.Name, f.B.Target, "train/main/seg-scope-b", map[string]string{"scope/b.txt": "b\n"})
		if gotBBase != bBase {
			t.Fatalf("project B base = %q, want %q", gotBBase, bBase)
		}
		aID := segmentQuerySubmit(t, f, f.A.Name, f.A.Target, "train/main/seg-scope-a", aHead, aBase, "scope-a")
		bID := segmentQuerySubmit(t, f, f.B.Name, f.B.Target, "train/main/seg-scope-b", bHead, bBase, "scope-b")

		ownResp := f.HTTPFor(f.A.Name).Get(fmt.Sprintf("/api/v1/trains/segments/%d", aID))
		ownResp.RequireOK(t)
		ownA := trainL2DecodeJSON[trainapi.SegmentResponse](t, ownResp.Body, "project A train.segment")
		if ownA.SegmentID != aID || ownA.Tag != "scope-a" {
			t.Fatalf("project A own segment = %+v, want tag scope-a", ownA)
		}
		if ownAJSON := ownResp.JSON(t); ownAJSON["tag"] != "scope-a" {
			t.Fatalf("project A own JSON tag = %#v, want scope-a", ownAJSON["tag"])
		}
		ownBResp := f.HTTPFor(f.B.Name).Get(fmt.Sprintf("/api/v1/trains/segments/%d", bID))
		ownBResp.RequireOK(t)
		ownB := trainL2DecodeJSON[trainapi.SegmentResponse](t, ownBResp.Body, "project B train.segment")
		if ownB.SegmentID != bID || ownB.Tag != "scope-b" {
			t.Fatalf("project B own segment = %+v, want tag scope-b", ownB)
		}

		f.HTTPFor(f.A.Name).Get(fmt.Sprintf("/api/v1/trains/segments/%d", bID)).
			RequireAppError(t, http.StatusNotFound, apperr.NotFound)
		f.HTTPFor(f.B.Name).Get(fmt.Sprintf("/api/v1/trains/segments/%d", aID)).
			RequireAppError(t, http.StatusNotFound, apperr.NotFound)
		f.HTTPFor(f.A.Name).Get("/api/v1/trains/segments/999999").
			RequireAppError(t, http.StatusNotFound, apperr.NotFound)

		for _, path := range []string{"/api/v1/trains/segments/0", "/api/v1/trains/segments/-1", "/api/v1/trains/segments/abc"} {
			f.HTTPFor(f.A.Name).Get(path).RequireAppError(t, http.StatusBadRequest, apperr.InvalidArgument)
		}
	})

	t.Run("invalid target remains readable", func(t *testing.T) {
		h := l2TrainStart(t, nil)
		base := l2TrainPrepareTarget(t, h, "main")
		id, head, pr := l2TrainCreateCheckingSegment(t, h, "main", "train/main/seg-invalid-target", base, "invalid-target", nil)
		l2TrainFailSegment(t, h, "main", id, head, pr, 5301, 5302, 5303, 5304,
			"=== RUN   TestSegmentQueryInvalidTarget\n--- FAIL: TestSegmentQueryInvalidTarget (0.01s)\n")
		if err := h.Repo(l2TrainProject).DeleteRemoteRef("main"); err != nil {
			t.Fatalf("deleting target branch: %v", err)
		}
		res := l2TrainDo(t, h, http.MethodPost, l2TrainTargetPath("main", "/sync"), "")
		segmentQueryAssertProblem(t, res, http.StatusNotFound, apperr.NotFound)
		h.WaitTrainIdle()

		got, document := segmentQueryGet(t, h, fmt.Sprintf("/api/v1/trains/segments/%d", id))
		if got.SegmentID != id || got.Target != "main" || got.State != "voided" || got.Voided == nil {
			t.Fatalf("segment on invalid target = %+v, want readable voided segment", got)
		}
		if got.Voided.Reason != "target_missing" || got.Voided.ReasonDetail != "" {
			t.Fatalf("invalid target voided = %+v, want target_missing with empty detail", got.Voided)
		}
		if !got.Failed || got.Failure == nil {
			t.Fatalf("invalid target segment failed=%v failure=%+v, want retained own failure", got.Failed, got.Failure)
		}
		segmentQueryRequireAbsent(t, document, "landed_at")
	})
}
