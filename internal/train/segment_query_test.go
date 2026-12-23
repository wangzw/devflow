package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

var segmentQueryBaseTime = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

type segmentQueryClock struct {
	now time.Time
}

func (c *segmentQueryClock) Now() time.Time {
	return c.now
}

func (*segmentQueryClock) After(time.Duration) <-chan time.Time {
	return nil
}

type segmentQueryEnv struct {
	t    *testing.T
	db   *gorm.DB
	svc  *Service
	ext  *engineTestExternal
	gh   *engineTestGitHub
	clk  *segmentQueryClock
	repo string
	seq  int
}

func newSegmentQueryEnv(t *testing.T) *segmentQueryEnv {
	t.Helper()
	return newSegmentQueryEnvOn(t, newStoreTestDB(t), external.Project{ID: 7, Name: "acme/app", Target: "main"})
}

func newSegmentQueryEnvOn(t *testing.T, db *gorm.DB, project external.Project) *segmentQueryEnv {
	t.Helper()
	runtimeTestUseSkeletonSeams(t)
	clk := &segmentQueryClock{now: segmentQueryBaseTime}
	gh := newEngineTestGitHub(map[string]string{"main": "head-main"})
	ext := &engineTestExternal{}
	cfg := DefaultConfig()
	cfg.DefaultTarget = "main"
	cfg.AllowedTargets = []string{"main", "integ/*"}
	svc, err := New(Options{
		Project:  project,
		Config:   cfg,
		DB:       db,
		External: ext,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Clock:    clk,
		GitHub:   gh,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.Stop(ctx)
		if svc.workCancel != nil {
			svc.workCancel()
		}
	})
	return &segmentQueryEnv{t: t, db: db, svc: svc, ext: ext, gh: gh, clk: clk, repo: svc.repoKey()}
}

func (e *segmentQueryEnv) createTarget(target string, mutate func(*targetRow)) targetRow {
	e.t.Helper()
	now := e.clk.now
	row := targetRow{
		Repo:           e.repo,
		Target:         target,
		TargetHead:     "head-" + target,
		NextBase:       "head-" + target,
		LastLandedHead: "head-" + target,
		ObservedAt:     &now,
		Updated:        now,
	}
	if mutate != nil {
		mutate(&row)
	}
	if err := e.svc.store.createTarget(e.db, row); err != nil {
		e.t.Fatalf("creating target %s: %v", target, err)
	}
	loaded, found, err := e.svc.store.targetByKey(e.db, e.repo, target)
	if err != nil {
		e.t.Fatalf("loading target %s: %v", target, err)
	}
	if !found {
		e.t.Fatalf("target %s not found after create", target)
	}
	return loaded
}

func (e *segmentQueryEnv) insertSegment(row segmentRow) segmentRow {
	e.t.Helper()
	e.seq++
	if row.Repo == "" {
		row.Repo = e.repo
	}
	if row.Target == "" {
		row.Target = "main"
	}
	if row.Kind == "" {
		row.Kind = "segment"
	}
	if row.Branch == "" {
		row.Branch = fmt.Sprintf("train/main/seg-%d", e.seq)
	}
	if row.Base == "" {
		row.Base = fmt.Sprintf("base-%d", e.seq)
	}
	if row.Head == "" {
		row.Head = fmt.Sprintf("head-%d", e.seq)
	}
	if row.RequestedBy == "" {
		row.RequestedBy = "tester"
	}
	if row.State == "" {
		row.State = "accepted"
	}
	if row.AcceptedAt.IsZero() {
		row.AcceptedAt = e.clk.now
	}
	if err := e.svc.store.insertSegment(e.db, &row); err != nil {
		e.t.Fatalf("inserting segment %s: %v", row.Branch, err)
	}
	return row
}

func (e *segmentQueryEnv) insertRun(segmentID, githubRunID int64, attempt int) runRow {
	e.t.Helper()
	row := runRow{
		Repo:        e.repo,
		SegmentID:   segmentID,
		GitHubRunID: githubRunID,
		RunAttempt:  attempt,
	}
	if err := e.svc.store.insertRun(e.db, &row); err != nil {
		e.t.Fatalf("inserting run %d: %v", githubRunID, err)
	}
	return row
}

func (e *segmentQueryEnv) insertFailure(segmentID int64, row failureRow, diffFilesJSON string, diffCount int) {
	e.t.Helper()
	if err := e.svc.store.insertFailure(e.db, e.repo, segmentID, row, diffFilesJSON, diffCount); err != nil {
		e.t.Fatalf("inserting failure for segment %d: %v", segmentID, err)
	}
}

func (e *segmentQueryEnv) segment(id int64) (SegmentResponse, error) {
	e.t.Helper()
	return e.svc.Segment(context.Background(), SegmentRequest{ID: id})
}

func segmentQueryTimePtr(t time.Time) *time.Time {
	u := t.UTC()
	return &u
}

func segmentQueryJSON(t *testing.T, value any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshalling response: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decoding response %s: %v", raw, err)
	}
	return decoded
}

func segmentQueryRequireProblem(t *testing.T, err error, code apperr.Code, status int, title, detail string) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s problem, got nil", code)
	}
	var aerr *apperr.Error
	if !errors.As(err, &aerr) || aerr == nil {
		t.Fatalf("error = %T %v, want *apperr.Error", err, err)
	}
	p := apperr.Problem(aerr)
	if aerr.Code != code || p.Type != apperr.ProblemType(code) || p.Status != status || p.Title != title || p.Detail != detail {
		t.Errorf("problem = code %q type %q status %d title %q detail %q, want %q/%q/%d/%q/%q",
			aerr.Code, p.Type, p.Status, p.Title, p.Detail,
			code, apperr.ProblemType(code), status, title, detail)
	}
	return aerr
}

// TestSegmentQueryStates checks each segment state returns the documented
// fields and omits conditional members unless their condition holds.
func TestSegmentQueryStates(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		seg := env.insertSegment(segmentRow{
			State: "accepted",
			Tag:   "issue-42",
			Base:  "base-original",
			Head:  "head-original",
		})
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if got.SegmentID != seg.ID || got.Target != "main" || got.Branch != seg.Branch ||
			got.Base != "base-original" || got.Head != "head-original" || got.Tag != "issue-42" ||
			got.State != "accepted" || got.AcceptedFailure || got.Failed {
			t.Errorf("response = %+v, want accepted segment with original base/head/tag", got)
		}
		if got.Voided != nil || got.LandedAt != nil || got.Failure != nil {
			t.Errorf("accepted response optional fields = %+v/%+v/%+v, want all nil", got.Voided, got.LandedAt, got.Failure)
		}
		doc := segmentQueryJSON(t, got)
		for _, key := range []string{"voided", "landed_at", "failure"} {
			if _, present := doc[key]; present {
				t.Errorf("accepted JSON contains %q: %#v", key, doc)
			}
		}
		if doc["tag"] != "issue-42" || doc["base"] != "base-original" || doc["head"] != "head-original" {
			t.Errorf("accepted JSON = %#v, want original tag/base/head", doc)
		}
	})

	t.Run("checking preserves empty tag", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		seg := env.insertSegment(segmentRow{State: "checking", Base: "base-checking", Head: "head-checking"})
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if got.Tag != "" || got.Base != "base-checking" || got.Head != "head-checking" ||
			got.State != "checking" || got.Failed || got.AcceptedFailure {
			t.Errorf("response = %+v, want checking with empty tag and original base/head", got)
		}
		if got.Voided != nil || got.LandedAt != nil || got.Failure != nil {
			t.Errorf("checking response optional fields = %+v/%+v/%+v, want all nil", got.Voided, got.LandedAt, got.Failure)
		}
		doc := segmentQueryJSON(t, got)
		tag, present := doc["tag"]
		if !present || tag != "" {
			t.Errorf("checking JSON tag = %#v present=%v, want empty string present", tag, present)
		}
		for _, key := range []string{"voided", "landed_at", "failure"} {
			if _, present := doc[key]; present {
				t.Errorf("checking JSON contains %q: %#v", key, doc)
			}
		}
	})

	t.Run("passed with accepted failure", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		seg := env.insertSegment(segmentRow{State: "passed", AcceptedFailure: true})
		env.insertFailure(seg.ID, failureRow{
			Source:     "check_run",
			CheckName:  "unit",
			Conclusion: "failure",
		}, `["old.go"]`, 1)
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if !got.AcceptedFailure || got.Failed || got.Failure != nil || got.Voided != nil || got.LandedAt != nil {
			t.Errorf("response = %+v, want accepted_failure true, failed false, no failure or conditional fields", got)
		}
		doc := segmentQueryJSON(t, got)
		if doc["accepted_failure"] != true || doc["failed"] != false {
			t.Errorf("JSON flags = accepted_failure:%v failed:%v, want true/false", doc["accepted_failure"], doc["failed"])
		}
		if _, present := doc["failure"]; present {
			t.Errorf("passed accepted failure JSON contains failure: %#v", doc)
		}
	})

	t.Run("failed with stored evidence", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		failedAt := env.clk.now.Add(-time.Minute)
		seg := env.insertSegment(segmentRow{
			State:    "failed",
			Tag:      "issue-66",
			FailedAt: &failedAt,
		})
		run := env.insertRun(seg.ID, 902, 2)
		for _, testName := range []string{"TestA", "TestB"} {
			env.insertFailure(seg.ID, failureRow{
				RunID:      &run.ID,
				Source:     "check_run",
				CheckName:  "unit",
				AppID:      15368,
				Test:       testName,
				Job:        "unit",
				Conclusion: "failure",
				LogURL:     "https://example.test/jobs/10",
			}, `["a.go","b.go"]`, 2)
		}
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if !got.Failed || got.Voided != nil || got.LandedAt != nil {
			t.Fatalf("response = %+v, want failed with no voided or landed_at", got)
		}
		if got.Failure == nil {
			t.Fatal("failure = nil, want stored evidence")
		}
		if len(got.Failure.Checks) != 1 {
			t.Fatalf("failure checks = %+v, want one grouped check", got.Failure.Checks)
		}
		check := got.Failure.Checks[0]
		if check.Check != "unit" || check.AppID != 15368 || check.RunID == nil || *check.RunID != 902 ||
			check.Job == nil || *check.Job != "unit" || check.Conclusion == nil || *check.Conclusion != "failure" ||
			check.LogURL == nil || *check.LogURL != "https://example.test/jobs/10" ||
			!reflect.DeepEqual(check.Tests, []string{"TestA", "TestB"}) {
			t.Errorf("failure check = %+v, want grouped unit check 902 with both tests", check)
		}
		if !reflect.DeepEqual(got.Failure.DiffFiles, []string{"a.go", "b.go"}) ||
			got.Failure.DiffFileCount != 2 || got.Failure.Attempts != 2 {
			t.Errorf("failure metadata = %+v, want diff files a.go b.go count 2 attempts 2", got.Failure)
		}
		doc := segmentQueryJSON(t, got)
		failureJSON, ok := doc["failure"].(map[string]any)
		if !ok || len(failureJSON["checks"].([]any)) != 1 {
			t.Errorf("failure JSON = %#v, want one check object", doc["failure"])
		}
	})

	t.Run("failed without stored evidence omits failure", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		failedAt := env.clk.now.Add(-time.Minute)
		seg := env.insertSegment(segmentRow{State: "failed", FailedAt: &failedAt})
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if !got.Failed {
			t.Error("failed = false, want true from failed_at")
		}
		if got.Failure != nil {
			t.Errorf("failure = %+v, want nil without stored evidence", got.Failure)
		}
		doc := segmentQueryJSON(t, got)
		if doc["failed"] != true {
			t.Errorf("JSON failed = %v, want true", doc["failed"])
		}
		if _, present := doc["failure"]; present {
			t.Errorf("JSON contains failure without stored evidence: %#v", doc)
		}
	})

	t.Run("cleared failure rows omit failure", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		failedAt := env.clk.now.Add(-time.Minute)
		seg := env.insertSegment(segmentRow{State: "failed", FailedAt: &failedAt})
		env.insertFailure(seg.ID, failureRow{Source: "check_run", CheckName: "unit", Conclusion: "failure"}, "", 0)
		if err := env.svc.store.deleteFailuresForSegment(env.db, env.repo, seg.ID); err != nil {
			t.Fatalf("deleting failure rows: %v", err)
		}
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if !got.Failed || got.Failure != nil {
			t.Errorf("response failed=%v failure=%+v, want failed true and nil failure after evidence cleanup", got.Failed, got.Failure)
		}
		doc := segmentQueryJSON(t, got)
		if _, present := doc["failure"]; present {
			t.Errorf("JSON contains failure after evidence cleanup: %#v", doc)
		}
	})

	t.Run("landed", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		ended := env.clk.now.Add(30 * time.Second)
		seg := env.insertSegment(segmentRow{State: "landed", Ended: &ended})
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if got.LandedAt == nil || !got.LandedAt.Equal(ended) || got.LandedAt.Location() != time.UTC {
			t.Fatalf("landed_at = %v, want %v UTC", got.LandedAt, ended)
		}
		if got.Voided != nil || got.Failure != nil || got.Failed {
			t.Errorf("landed response = %+v, want only landed_at conditional", got)
		}
		doc := segmentQueryJSON(t, got)
		if _, present := doc["landed_at"]; !present {
			t.Errorf("landed JSON missing landed_at: %#v", doc)
		}
		for _, key := range []string{"voided", "failure"} {
			if _, present := doc[key]; present {
				t.Errorf("landed JSON contains %q: %#v", key, doc)
			}
		}
	})

	t.Run("voided reads columns not events", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		voidedAt := env.clk.now.Add(-5 * time.Minute)
		ended := env.clk.now.Add(-time.Minute)
		seg := env.insertSegment(segmentRow{
			State:            "voided",
			Ended:            &ended,
			VoidReason:       "timeout",
			VoidReasonDetail: "check deadline",
			VoidedAt:         &voidedAt,
		})
		if _, _, err := env.svc.store.appendEvents(env.db, env.repo, "main", []EventDraft{{
			Type: "segment_voided",
			At:   env.clk.now.Add(-6 * time.Minute),
			Payload: SegmentVoidedPayload{
				Target:        "main",
				SchemaVersion: 1,
				SegmentID:     seg.ID,
				Branch:        seg.Branch,
				Head:          seg.Head,
				Reason:        "cancelled",
				ReasonDetail:  "event detail",
				By:            "tester",
				NextBase:      "base",
			},
		}}); err != nil {
			t.Fatalf("appending voided event: %v", err)
		}
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if got.Voided == nil {
			t.Fatal("voided = nil, want voided object")
		}
		if got.Voided.Reason != "timeout" || got.Voided.ReasonDetail != "check deadline" ||
			!got.Voided.At.Equal(voidedAt) || got.Voided.At.Location() != time.UTC {
			t.Errorf("voided = %+v, want reason/detail/at from segment columns at %v UTC", got.Voided, voidedAt)
		}
		if got.LandedAt != nil || got.Failure != nil || got.Failed {
			t.Errorf("voided response = %+v, want no landed_at, failure or failed", got)
		}
		doc := segmentQueryJSON(t, got)
		voidedJSON, ok := doc["voided"].(map[string]any)
		if !ok || voidedJSON["reason"] != "timeout" || voidedJSON["reason_detail"] != "check deadline" || voidedJSON["at"] != voidedAt.Format(time.RFC3339) {
			t.Errorf("voided JSON = %#v, want column values", doc["voided"])
		}
		if _, present := doc["landed_at"]; present {
			t.Errorf("voided JSON contains landed_at: %#v", doc)
		}
		if _, present := doc["failure"]; present {
			t.Errorf("voided JSON contains failure: %#v", doc)
		}
	})

	t.Run("voided without voided_at falls back to ended", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		ended := env.clk.now.Add(-2 * time.Minute)
		seg := env.insertSegment(segmentRow{State: "voided", Ended: &ended})
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if got.Voided == nil {
			t.Fatal("voided = nil, want voided object")
		}
		if got.Voided.Reason != "" || got.Voided.ReasonDetail != "" || !got.Voided.At.Equal(ended) {
			t.Errorf("voided = %+v, want empty reason/detail and at from ended %v", got.Voided, ended)
		}
		doc := segmentQueryJSON(t, got)
		voidedJSON, ok := doc["voided"].(map[string]any)
		if !ok {
			t.Fatalf("voided JSON = %#v", doc["voided"])
		}
		for _, key := range []string{"reason", "reason_detail", "at"} {
			if _, present := voidedJSON[key]; !present {
				t.Errorf("voided JSON missing %q: %#v", key, voidedJSON)
			}
		}
		if voidedJSON["reason"] != "" || voidedJSON["reason_detail"] != "" {
			t.Errorf("voided JSON reason/detail = %#v/%#v, want empty strings", voidedJSON["reason"], voidedJSON["reason_detail"])
		}
	})

	t.Run("voided timeout keeps own failure", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		failedAt := env.clk.now.Add(-3 * time.Minute)
		voidedAt := env.clk.now.Add(-time.Minute)
		seg := env.insertSegment(segmentRow{
			State:      "voided",
			FailedAt:   &failedAt,
			VoidedAt:   &voidedAt,
			VoidReason: "timeout",
		})
		env.insertFailure(seg.ID, failureRow{Source: "check_run", CheckName: "unit", Conclusion: "failure"}, `["a.go"]`, 1)
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if !got.Failed || got.Failure == nil || len(got.Failure.Checks) != 1 {
			t.Errorf("response failed=%v failure=%+v, want failed true with own failure evidence", got.Failed, got.Failure)
		}
	})

	t.Run("voided timeout collateral failure", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		voidedAt := env.clk.now.Add(-time.Minute)
		seg := env.insertSegment(segmentRow{
			State:            "voided",
			VoidedAt:         &voidedAt,
			VoidReason:       "timeout",
			VoidReasonDetail: "predecessor failed",
		})
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if got.Failed || got.Failure != nil {
			t.Errorf("response failed=%v failure=%+v, want failed false without failure", got.Failed, got.Failure)
		}
		doc := segmentQueryJSON(t, got)
		if _, present := doc["failure"]; present {
			t.Errorf("collateral void JSON contains failure: %#v", doc)
		}
	})

	t.Run("failed follows failed_at only", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		withoutFailedAt := env.insertSegment(segmentRow{State: "failed"})
		failedAt := env.clk.now.Add(-time.Minute)
		voidedAt := env.clk.now.Add(-time.Minute)
		withFailedAt := env.insertSegment(segmentRow{
			State:      "voided",
			FailedAt:   &failedAt,
			VoidedAt:   &voidedAt,
			VoidReason: "cancelled",
		})
		first, err := env.segment(withoutFailedAt.ID)
		if err != nil {
			t.Fatalf("Segment without failed_at: %v", err)
		}
		if first.Failed || first.Failure != nil {
			t.Errorf("state failed without failed_at = %+v, want failed false and no failure", first)
		}
		second, err := env.segment(withFailedAt.ID)
		if err != nil {
			t.Fatalf("Segment with failed_at: %v", err)
		}
		if !second.Failed {
			t.Errorf("voided segment with failed_at = %+v, want failed true", second)
		}
	})

	t.Run("retry after failure returns latest evidence only", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		failedAt := env.clk.now.Add(-time.Minute)
		seg := env.insertSegment(segmentRow{State: "failed", FailedAt: &failedAt})
		env.insertFailure(seg.ID, failureRow{Source: "check_run", CheckName: "old-check", Conclusion: "failure"}, `["old.go"]`, 1)
		if err := env.svc.store.deleteFailuresForSegment(env.db, env.repo, seg.ID); err != nil {
			t.Fatalf("deleting old failures: %v", err)
		}
		env.insertFailure(seg.ID, failureRow{Source: "check_run", CheckName: "new-check", Conclusion: "failure"}, `["new.go"]`, 1)
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if got.Failure == nil || len(got.Failure.Checks) != 1 || got.Failure.Checks[0].Check != "new-check" ||
			!reflect.DeepEqual(got.Failure.DiffFiles, []string{"new.go"}) {
			t.Errorf("failure = %+v, want only latest new-check evidence", got.Failure)
		}
	})

	t.Run("retry then void has no failure", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		voidedAt := env.clk.now.Add(-time.Minute)
		seg := env.insertSegment(segmentRow{
			State:      "voided",
			VoidedAt:   &voidedAt,
			VoidReason: "cancelled",
		})
		env.insertFailure(seg.ID, failureRow{Source: "check_run", CheckName: "old-check", Conclusion: "failure"}, `["old.go"]`, 1)
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if got.Failed || got.Failure != nil {
			t.Errorf("response failed=%v failure=%+v, want failed false and no failure after retry then void", got.Failed, got.Failure)
		}
		doc := segmentQueryJSON(t, got)
		if _, present := doc["failure"]; present {
			t.Errorf("retry then void JSON contains failure: %#v", doc)
		}
	})
}

// TestSegmentQueryErrorsAndScoping checks id validation, missing and foreign
// segments, history cleanup, invalid targets and the absence of actor or
// GitHub work.
func TestSegmentQueryErrorsAndScoping(t *testing.T) {
	t.Run("invalid id", func(t *testing.T) {
		svc := &Service{}
		for _, id := range []int64{0, -1, -42} {
			resp, err := svc.Segment(context.Background(), SegmentRequest{ID: id})
			segmentQueryRequireProblem(t, err, apperr.InvalidArgument, http.StatusBadRequest, "Bad Request", "segment id must be a positive integer")
			if !reflect.DeepEqual(resp, SegmentResponse{}) {
				t.Errorf("id %d response = %+v, want zero", id, resp)
			}
		}
	})

	t.Run("nil service and nil context", func(t *testing.T) {
		var nilService *Service
		_, err := nilService.Segment(context.Background(), SegmentRequest{ID: 1})
		segmentQueryRequireProblem(t, err, apperr.Internal, http.StatusInternalServerError, "Internal Server Error", "internal server error")
		_, err = nilService.Segment(nil, SegmentRequest{ID: 1})
		segmentQueryRequireProblem(t, err, apperr.Internal, http.StatusInternalServerError, "Internal Server Error", "internal server error")

		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		seg := env.insertSegment(segmentRow{State: "accepted"})
		got, err := env.svc.Segment(nil, SegmentRequest{ID: seg.ID})
		if err != nil {
			t.Fatalf("Segment with nil context: %v", err)
		}
		if got.SegmentID != seg.ID {
			t.Errorf("segment_id = %d, want %d", got.SegmentID, seg.ID)
		}
	})

	t.Run("not found", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		resp, err := env.segment(424242)
		segmentQueryRequireProblem(t, err, apperr.NotFound, http.StatusNotFound, "segment not found", "segment does not exist in this project or was cleaned up by history retention")
		if !reflect.DeepEqual(resp, SegmentResponse{}) {
			t.Errorf("response = %+v, want zero", resp)
		}
	})

	t.Run("project isolation", func(t *testing.T) {
		db := newStoreTestDB(t)
		envA := newSegmentQueryEnvOn(t, db, external.Project{ID: 7, Name: "acme/app", Target: "main"})
		envB := newSegmentQueryEnvOn(t, db, external.Project{ID: 8, Name: "acme/other", Target: "main"})
		envA.createTarget("main", nil)
		envB.createTarget("main", nil)
		segA := envA.insertSegment(segmentRow{State: "accepted", Tag: "a"})
		segB := envB.insertSegment(segmentRow{State: "accepted", Tag: "b"})

		_, err := envA.segment(segB.ID)
		segmentQueryRequireProblem(t, err, apperr.NotFound, http.StatusNotFound, "segment not found", "segment does not exist in this project or was cleaned up by history retention")
		_, err = envA.svc.Segment(context.Background(), SegmentRequest{ID: segB.ID, Project: "acme/other"})
		segmentQueryRequireProblem(t, err, apperr.NotFound, http.StatusNotFound, "segment not found", "segment does not exist in this project or was cleaned up by history retention")

		gotB, err := envB.segment(segB.ID)
		if err != nil {
			t.Fatalf("project B Segment: %v", err)
		}
		if gotB.Tag != "b" {
			t.Errorf("project B tag = %q, want b", gotB.Tag)
		}
		gotA, err := envA.segment(segA.ID)
		if err != nil {
			t.Fatalf("project A Segment: %v", err)
		}
		if gotA.Tag != "a" {
			t.Errorf("project A tag = %q, want a", gotA.Tag)
		}
	})

	t.Run("cleaned by history retention", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		ended := env.clk.now.Add(-48 * time.Hour)
		seg := env.insertSegment(segmentRow{State: "landed", Ended: &ended})
		loop := &cleanupLoop{
			db:               env.db,
			repo:             env.repo,
			clock:            env.clk,
			historyRetention: 24 * time.Hour,
			eventRetention:   time.Hour,
		}
		stats, err := loop.runRound(context.Background())
		if err != nil {
			t.Fatalf("cleanup round: %v", err)
		}
		if stats.segments != 1 {
			t.Fatalf("cleanup deleted %d segments, want 1", stats.segments)
		}
		_, err = env.segment(seg.ID)
		segmentQueryRequireProblem(t, err, apperr.NotFound, http.StatusNotFound, "segment not found", "segment does not exist in this project or was cleaned up by history retention")
	})

	t.Run("invalid target remains readable", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		invalidAt := env.clk.now.Add(-time.Hour)
		env.createTarget("main", func(row *targetRow) {
			row.InvalidAt = &invalidAt
		})
		seg := env.insertSegment(segmentRow{State: "checking", Tag: "still-readable"})
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment with invalid target: %v", err)
		}
		if got.Tag != "still-readable" || got.State != "checking" {
			t.Errorf("response = %+v, want checking with tag still-readable", got)
		}
	})

	t.Run("does not use actor or GitHub", func(t *testing.T) {
		env := newSegmentQueryEnv(t)
		env.createTarget("main", nil)
		seg := env.insertSegment(segmentRow{State: "accepted"})
		got, err := env.segment(seg.ID)
		if err != nil {
			t.Fatalf("Segment: %v", err)
		}
		if got.SegmentID != seg.ID {
			t.Errorf("segment_id = %d, want %d", got.SegmentID, seg.ID)
		}
		if calls := env.gh.totalCalls(); calls != 0 {
			t.Errorf("GitHub BranchHead calls = %d, want 0", calls)
		}
		if calls := env.ext.tokenCalls.Load(); calls != 0 {
			t.Errorf("external token calls = %d, want 0", calls)
		}
		env.svc.mu.Lock()
		actorCount := len(env.svc.actors)
		env.svc.mu.Unlock()
		if actorCount != 0 {
			t.Errorf("target actors created = %d, want 0", actorCount)
		}
	})
}

// TestSegmentQueryVoidedSurvivesEventCleanup checks voided fields stay as
// stored in the segment row after event retention deletes the events.
func TestSegmentQueryVoidedSurvivesEventCleanup(t *testing.T) {
	env := newSegmentQueryEnv(t)
	env.createTarget("main", nil)
	voidedAt := env.clk.now.Add(-2 * time.Hour)
	ended := env.clk.now.Add(-time.Hour)
	seg := env.insertSegment(segmentRow{
		State:            "voided",
		Ended:            &ended,
		VoidReason:       "superseded",
		VoidReasonDetail: "urgent insert",
		VoidedAt:         &voidedAt,
	})
	if _, _, err := env.svc.store.appendEvents(env.db, env.repo, "main", []EventDraft{{
		Type: "segment_voided",
		At:   env.clk.now.Add(-2 * time.Hour),
		Payload: SegmentVoidedPayload{
			Target:        "main",
			SchemaVersion: 1,
			SegmentID:     seg.ID,
			Branch:        seg.Branch,
			Head:          seg.Head,
			Reason:        "superseded",
			ReasonDetail:  "urgent insert",
			By:            "tester",
			NextBase:      "base",
		},
	}}); err != nil {
		t.Fatalf("appending voided event: %v", err)
	}
	before, err := env.segment(seg.ID)
	if err != nil {
		t.Fatalf("Segment before cleanup: %v", err)
	}
	loop := &cleanupLoop{
		db:               env.db,
		repo:             env.repo,
		clock:            env.clk,
		historyRetention: 24 * time.Hour,
		eventRetention:   time.Hour,
	}
	stats, err := loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("cleanup round: %v", err)
	}
	if stats.events == 0 || stats.segments != 0 {
		t.Fatalf("cleanup stats = %+v, want events deleted and segments kept", stats)
	}
	var eventCount int64
	if err := env.db.Table("train_events").Where("repo = ? AND target = ?", env.repo, "main").Count(&eventCount).Error; err != nil {
		t.Fatalf("counting events: %v", err)
	}
	if eventCount != 0 {
		t.Fatalf("remaining events = %d, want 0", eventCount)
	}
	after, err := env.segment(seg.ID)
	if err != nil {
		t.Fatalf("Segment after cleanup: %v", err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("segment changed after event cleanup:\nbefore=%+v\nafter=%+v", before, after)
	}
}

// TestSegmentQueryReadOnly checks segment queries leave every train table row
// unchanged, including failed evidence and events.
func TestSegmentQueryReadOnly(t *testing.T) {
	env := newSegmentQueryEnv(t)
	env.createTarget("main", nil)
	failedAt := env.clk.now.Add(-time.Minute)
	seg := env.insertSegment(segmentRow{State: "failed", FailedAt: &failedAt})
	run := env.insertRun(seg.ID, 902, 1)
	env.insertFailure(seg.ID, failureRow{
		RunID:      &run.ID,
		Source:     "check_run",
		CheckName:  "unit",
		Conclusion: "failure",
	}, `["a.go"]`, 1)
	if _, _, err := env.svc.store.appendEvents(env.db, env.repo, "main", []EventDraft{{
		Type: "segment_failed",
		At:   failedAt,
		Payload: map[string]any{
			"segment_id": seg.ID,
		},
	}}); err != nil {
		t.Fatalf("appending event: %v", err)
	}
	before := segmentQueryTableSnapshot(t, env.db)
	if _, err := env.segment(seg.ID); err != nil {
		t.Fatalf("Segment: %v", err)
	}
	after := segmentQueryTableSnapshot(t, env.db)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("segment query modified table rows:\nbefore=%v\nafter=%v", before, after)
	}
}

func segmentQueryTableSnapshot(t *testing.T, db *gorm.DB) map[string][]string {
	t.Helper()
	tables := []string{"train_targets", "train_segments", "train_runs", "train_check_runs", "train_failures", "train_actions", "train_events"}
	snapshot := make(map[string][]string, len(tables))
	for _, table := range tables {
		rows, err := db.Raw("SELECT * FROM " + table + " ORDER BY rowid").Rows()
		if err != nil {
			t.Fatalf("snapshotting %s: %v", table, err)
		}
		columns, err := rows.Columns()
		if err != nil {
			_ = rows.Close()
			t.Fatalf("reading %s columns: %v", table, err)
		}
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				_ = rows.Close()
				t.Fatalf("scanning %s: %v", table, err)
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
			_ = rows.Close()
			t.Fatalf("iterating %s: %v", table, err)
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("closing %s rows: %v", table, err)
		}
	}
	return snapshot
}

type segmentQueryResolver struct {
	calls []string
	fn    func(context.Context, string) (*Service, error)
}

func (r *segmentQueryResolver) Resolve(ctx context.Context, project string) (*Service, error) {
	r.calls = append(r.calls, project)
	if r.fn == nil {
		return nil, newNotFoundProblem("project not found", "no resolver function")
	}
	return r.fn(ctx, project)
}

// TestSegmentQueryHTTPProjectAndStopping checks the HTTP operation resolves
// the project through the resolver, maps project failures, and reports
// stopping as 503.
func TestSegmentQueryHTTPProjectAndStopping(t *testing.T) {
	db := newStoreTestDB(t)
	envA := newSegmentQueryEnvOn(t, db, external.Project{ID: 7, Name: "acme/app", Target: "main"})
	envB := newSegmentQueryEnvOn(t, db, external.Project{ID: 8, Name: "acme/other", Target: "main"})
	envA.createTarget("main", nil)
	envB.createTarget("main", nil)
	segA := envA.insertSegment(segmentRow{State: "accepted", Tag: "project-a"})
	segB := envB.insertSegment(segmentRow{State: "accepted", Tag: "project-b"})

	resolver := &segmentQueryResolver{fn: func(_ context.Context, project string) (*Service, error) {
		switch project {
		case "":
			return envA.svc, nil
		case "acme/other":
			return envB.svc, nil
		case "invalid":
			return nil, newInvalidRequestProblem("invalid project name", nil)
		case "acme/missing":
			return nil, newNotFoundProblem("project not found", "project is not registered")
		case "broken":
			return nil, errors.New("resolver failed")
		default:
			return nil, newNotFoundProblem("project not found", "unknown project")
		}
	}}
	ops := newHTTPOperations(resolver)

	explicit, err := ops.segment(context.Background(), SegmentRequest{ID: segB.ID, Project: "acme/other"})
	if err != nil {
		t.Fatalf("segment explicit project: %v", err)
	}
	if explicit.Tag != "project-b" {
		t.Errorf("explicit project tag = %q, want project-b", explicit.Tag)
	}
	fallback, err := ops.segment(context.Background(), SegmentRequest{ID: segA.ID})
	if err != nil {
		t.Fatalf("segment default project: %v", err)
	}
	if fallback.Tag != "project-a" {
		t.Errorf("default project tag = %q, want project-a", fallback.Tag)
	}
	if got, want := resolver.calls, []string{"acme/other", ""}; !reflect.DeepEqual(got, want) {
		t.Errorf("Resolve calls = %v, want %v", got, want)
	}

	cases := []struct {
		project string
		code    apperr.Code
		status  int
		title   string
		detail  string
	}{
		{"invalid", apperr.InvalidArgument, http.StatusBadRequest, "Bad Request", "invalid project name"},
		{"acme/missing", apperr.NotFound, http.StatusNotFound, "project not found", "project is not registered"},
		{"broken", apperr.Internal, http.StatusInternalServerError, "Internal Server Error", "internal server error"},
	}
	for _, tc := range cases {
		t.Run("project "+tc.project, func(t *testing.T) {
			resp, err := ops.segment(context.Background(), SegmentRequest{ID: segA.ID, Project: tc.project})
			segmentQueryRequireProblem(t, err, tc.code, tc.status, tc.title, tc.detail)
			if !reflect.DeepEqual(resp, SegmentResponse{}) {
				t.Errorf("response = %+v, want zero", resp)
			}
		})
	}

	t.Run("stopping returns 503", func(t *testing.T) {
		manager := &Manager{state: managerStateStopping}
		stoppingOps := newHTTPOperations(manager)
		resp, err := stoppingOps.segment(context.Background(), SegmentRequest{ID: segA.ID, Project: "acme/app"})
		segmentQueryRequireProblem(t, err, apperr.Stopping, http.StatusServiceUnavailable, "Service Unavailable", "train is stopping")
		if !reflect.DeepEqual(resp, SegmentResponse{}) {
			t.Errorf("response = %+v, want zero", resp)
		}
		handler := trainSegmentsOperation.Handle(stoppingOps.segment)
		recorder := serveTrainBinding(t, http.MethodGet, pathSegment, handler,
			httptest.NewRequest(http.MethodGet, "/trains/segments/5?project=acme%2Fapp", nil))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("stopping HTTP status = %d, want 503: %s", recorder.Code, recorder.Body.String())
		}
		var problem map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
			t.Fatalf("decoding stopping response: %v: %s", err, recorder.Body.String())
		}
		if problem["type"] != apperr.ProblemType(apperr.Stopping) || problem["status"] != float64(http.StatusServiceUnavailable) {
			t.Errorf("stopping problem = %#v, want stopping 503", problem)
		}
	})
}

// TestSegmentQueryOperationDescriptor checks the declared operation shape,
// tool hints, responses and description guarantees.
func TestSegmentQueryOperationDescriptor(t *testing.T) {
	var descriptorFound bool
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		if descriptor.ID != "train.segment" {
			continue
		}
		descriptorFound = true
		if descriptor.Method != http.MethodGet || descriptor.Path != "/trains/segments/:id" {
			t.Errorf("train.segment = %s %s, want GET /trains/segments/:id", descriptor.Method, descriptor.Path)
		}
		if descriptor.Summary == "" || descriptor.Description == "" {
			t.Error("train.segment summary or description is empty")
		}
		if descriptor.Request != nil {
			t.Errorf("train.segment request body = %+v, want none", descriptor.Request)
		}
		if descriptor.SuccessStatus != http.StatusOK || descriptor.SuccessBody != reflect.TypeOf(SegmentResponse{}) {
			t.Errorf("train.segment success = %d %v, want 200 SegmentResponse", descriptor.SuccessStatus, descriptor.SuccessBody)
		}
		if descriptor.Tool == nil {
			t.Fatal("train.segment exports no MCP tool")
		}
		extension := descriptor.Tool.Extension(descriptor.Method)
		if !extension.ReadOnly || extension.Destructive || !extension.Idempotent {
			t.Errorf("train.segment tool hints = readOnly:%v destructive:%v idempotent:%v, want true/false/true",
				extension.ReadOnly, extension.Destructive, extension.Idempotent)
		}
		statuses := make([]int, 0, len(descriptor.Responses))
		found400 := false
		for _, response := range descriptor.Responses {
			statuses = append(statuses, response.Status)
			if response.Status == http.StatusBadRequest {
				found400 = true
				if response.ProblemType != problemTypeInvalidArgument {
					t.Errorf("train.segment 400 problem type = %q, want %q", response.ProblemType, problemTypeInvalidArgument)
				}
				if response.Body == nil || response.Body.Structure == reflect.TypeOf(InvalidRequestErrorBody{}) {
					t.Errorf("train.segment 400 body = %+v, want base problem document without target extensions", response.Body)
				}
			}
		}
		wantStatuses := []int{http.StatusOK, http.StatusBadRequest, http.StatusNotFound, http.StatusInternalServerError, http.StatusServiceUnavailable}
		if !reflect.DeepEqual(statuses, wantStatuses) {
			t.Errorf("train.segment statuses = %v, want %v", statuses, wantStatuses)
		}
		if !found400 {
			t.Error("train.segment lacks 400 response")
		}
		for _, needle := range []string{"read-only", "target actor", "GitHub", "invalid", "not-found", "stopping"} {
			if !strings.Contains(descriptor.Description, needle) {
				t.Errorf("train.segment description lacks %q: %q", needle, descriptor.Description)
			}
		}
		if strings.Contains(descriptor.Description, "cursor") || strings.Contains(descriptor.Description, "train.events") || strings.Contains(descriptor.Description, "train.watch") {
			t.Errorf("train.segment description mentions removed event surface: %q", descriptor.Description)
		}
	}
	if !descriptorFound {
		t.Fatal("train.segment is missing from trainOperations")
	}
}

// TestSegmentQueryOpenAPISchema checks the generated segment schema keeps the
// base fields required and publishes conditional fields as optional.
func TestSegmentQueryOpenAPISchema(t *testing.T) {
	raw, err := generateOpenAPIDocument()
	if err != nil {
		t.Fatalf("generating OpenAPI document: %v", err)
	}
	var document struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Content map[string]struct {
					Schema struct {
						Ref string `json:"$ref"`
					} `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decoding OpenAPI document: %v", err)
	}
	get, ok := document.Paths["/trains/segments/{id}"]["get"]
	if !ok {
		t.Fatal("OpenAPI document lacks GET /trains/segments/{id}")
	}
	if ref := get.Responses["200"].Content["application/json"].Schema.Ref; ref != "#/components/schemas/SegmentResponse" {
		t.Errorf("200 schema ref = %q, want SegmentResponse", ref)
	}
	segmentSchema, ok := document.Components.Schemas["SegmentResponse"]
	if !ok {
		t.Fatal("OpenAPI document lacks SegmentResponse")
	}
	properties, ok := segmentSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("SegmentResponse properties = %#v", segmentSchema["properties"])
	}
	required := make(map[string]bool)
	if rawRequired, ok := segmentSchema["required"].([]any); ok {
		for _, item := range rawRequired {
			if name, ok := item.(string); ok {
				required[name] = true
			}
		}
	}
	for _, name := range []string{"segment_id", "target", "branch", "base", "head", "tag", "state", "accepted_failure", "failed"} {
		if _, present := properties[name]; !present {
			t.Errorf("SegmentResponse lacks property %q", name)
		}
		if !required[name] {
			t.Errorf("SegmentResponse property %q is not required", name)
		}
	}
	for _, name := range []string{"voided", "landed_at", "failure"} {
		if _, present := properties[name]; !present {
			t.Errorf("SegmentResponse lacks property %q", name)
		}
		if required[name] {
			t.Errorf("SegmentResponse conditional property %q is required", name)
		}
	}
	stateSchema, ok := properties["state"].(map[string]any)
	if !ok {
		t.Fatalf("SegmentResponse state schema = %#v", properties["state"])
	}
	wantEnum := []any{"accepted", "checking", "passed", "failed", "landed", "voided"}
	if !reflect.DeepEqual(stateSchema["enum"], wantEnum) {
		t.Errorf("SegmentResponse state enum = %#v, want %#v", stateSchema["enum"], wantEnum)
	}
	voidedSchema, ok := document.Components.Schemas["SegmentVoided"]
	if !ok {
		t.Fatal("OpenAPI document lacks SegmentVoided")
	}
	voidedRequired := make(map[string]bool)
	if rawRequired, ok := voidedSchema["required"].([]any); ok {
		for _, item := range rawRequired {
			if name, ok := item.(string); ok {
				voidedRequired[name] = true
			}
		}
	}
	for _, name := range []string{"reason", "reason_detail", "at"} {
		if !voidedRequired[name] {
			t.Errorf("SegmentVoided property %q is not required", name)
		}
	}
	voidedProperties, ok := voidedSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("SegmentVoided properties = %#v", voidedSchema["properties"])
	}
	reasonSchema, ok := voidedProperties["reason"].(map[string]any)
	if !ok {
		t.Fatalf("SegmentVoided.reason schema = %#v", voidedProperties["reason"])
	}
	wantReasons := make([]any, 0, len(contractFixtureSegmentVoidedReasons))
	for _, reason := range contractFixtureSegmentVoidedReasons {
		wantReasons = append(wantReasons, reason)
	}
	if !reflect.DeepEqual(reasonSchema["enum"], wantReasons) {
		t.Errorf("SegmentVoided.reason enum = %#v, want %#v", reasonSchema["enum"], wantReasons)
	}
}
