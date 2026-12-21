package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/mcp/events"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

func TestTrainEventSourcePayloadTrimming(t *testing.T) {
	payloadSchema := resolveTrainEventSchema(t, trainEventType.Payload)
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	largeTag := strings.Repeat("t", 20000)
	seeded := trainEventTestSeed(t, env, svc, "main", EventDraft{
		Type: "segment_accepted",
		At:   storeTestBaseTime,
		Payload: map[string]any{
			"target": "main", "schema_version": 1, "segment_id": 7, "kind": "urgent",
			"branch": "train/main/test", "base": "base", "head": "head", "tag": largeTag,
			"requested_by": "requested-drop", "reason": "kept-reason",
		},
	})
	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
	page, err := stream.Read(context.Background(), "0", time.Time{})
	if err != nil || len(page.Events) != 1 {
		t.Fatalf("Read = (%+v, %v), want one event", page, err)
	}
	raw := page.Events[0].Payload.(json.RawMessage)
	if len(raw) >= eventPayloadMaxBytes {
		t.Errorf("source payload length = %d, want under %d", len(raw), eventPayloadMaxBytes)
	}
	var object map[string]any
	if decodeErr := json.Unmarshal(raw, &object); decodeErr != nil {
		t.Fatalf("decoding source payload: %v", decodeErr)
	}
	if object["details_omitted"] != true {
		t.Errorf("source payload details_omitted = %v, want true", object["details_omitted"])
	}
	assertTrainEventTrimmedKeySet(t, seeded[0], raw)
	for _, dropped := range []string{"tag", "base", "requested_by"} {
		if _, ok := object[dropped]; ok {
			t.Errorf("source trimmed payload kept %q", dropped)
		}
	}
	if schemaErr := validateTrainEventJSON(t, payloadSchema, raw); schemaErr != nil {
		t.Errorf("Payload schema rejected source trimmed payload: %v", schemaErr)
	}
	resp, err := svc.Events(context.Background(), EventsRequest{Target: "main", Since: "0"})
	if err != nil || len(resp.Events) != 1 {
		t.Fatalf("Events = (%+v, %v), want one event", resp, err)
	}
	if resp.Events[0].Tag != largeTag {
		t.Errorf("train.events tag length = %d, want the full %d-byte tag", len(resp.Events[0].Tag), len(largeTag))
	}
}

type trainEventTestEnv struct {
	manager  *Manager
	db       *gorm.DB
	clk      *managerTestClock
	sess     *managerResolveSessions
	projects map[string]external.Project
}

func trainEventTestProject(id external.ProjectID, name string) external.Project {
	return external.Project{ID: id, Name: name, Target: "main", Clone: "/tmp/" + name}
}

func trainEventTestConfig(project external.Project) Config {
	cfg := DefaultConfig()
	cfg.DefaultTarget = project.Target
	if cfg.DefaultTarget == "" {
		cfg.DefaultTarget = "main"
	}
	cfg.AllowedTargets = []string{"main", "integ/*"}
	return cfg
}

func newTrainEventTestEnv(t *testing.T, projects ...external.Project) *trainEventTestEnv {
	t.Helper()
	return newTrainEventTestEnvWithConfig(t, func(project external.Project) (Config, error) {
		return trainEventTestConfig(project), nil
	}, projects...)
}

func newTrainEventTestEnvWithConfig(t *testing.T, configFor func(external.Project) (Config, error), projects ...external.Project) *trainEventTestEnv {
	t.Helper()
	managerTestUseBaselineSeams(t)
	if len(projects) == 0 {
		projects = []external.Project{trainEventTestProject(701, "acme/app")}
	}
	byName := make(map[string]external.Project, len(projects))
	for _, project := range projects {
		byName[project.Name] = project
	}
	sess := &managerResolveSessions{}
	sess.fn = func(_ context.Context, _ *gorm.DB, explicit string) (external.Project, error) {
		if project, ok := byName[explicit]; ok {
			return project, nil
		}
		if !strings.Contains(explicit, "/") {
			return external.Project{}, apperr.New(apperr.InvalidArgument, "invalid project %q", explicit)
		}
		if explicit == "acme/invalid" {
			return external.Project{}, apperr.New(apperr.InvalidArgument, "project is invalid")
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "registered projects: acme/app")
	}
	ext := &managerTestExternal{}
	clk := newManagerTestClock()
	opts := managerTestOptions(t, ext, clk)
	opts.Sessions = sess
	opts.ConfigFor = configFor
	hook := &managerTestFactoryHook{factory: &managerTestFactory{}}
	hook.install(t)
	m, err := NewManager(opts)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	managerTestStart(t, m, nil)
	return &trainEventTestEnv{manager: m, db: opts.DB, clk: clk, sess: sess, projects: byName}
}

func (e *trainEventTestEnv) resolve(t *testing.T, project string) *Service {
	t.Helper()
	svc, err := e.manager.Resolve(context.Background(), project)
	if err != nil {
		t.Fatalf("Resolve(%q) error = %v", project, err)
	}
	done := engineTestStartupDone(svc)
	if done == nil {
		t.Fatal("service startupDone = nil after Resolve")
	}
	select {
	case <-done:
	case <-time.After(managerTestHang):
		t.Fatalf("Resolve(%q) startup did not complete", project)
	}
	return svc
}

func trainEventTestSeedTarget(t *testing.T, env *trainEventTestEnv, svc *Service, target string) {
	t.Helper()
	repo := svc.repoKey()
	if _, found, err := svc.store.targetByKey(env.db, repo, target); err != nil {
		t.Fatalf("loading target %s/%s: %v", repo, target, err)
	} else if found {
		return
	}
	if err := svc.store.createTarget(env.db, storeTestTargetRow(repo, target)); err != nil {
		t.Fatalf("creating target %s/%s: %v", repo, target, err)
	}
}

func trainEventTestSeed(t *testing.T, env *trainEventTestEnv, svc *Service, target string, drafts ...EventDraft) []Event {
	t.Helper()
	seeded, _ := storeTestAppend(t, env.db, svc.store, svc.repoKey(), target, drafts...)
	return seeded
}

func trainEventTestSizedDraft(t *testing.T, id int64, at time.Time, target string, payloadSize int) EventDraft {
	t.Helper()
	makeEvent := func(reason string) Event {
		return Event{
			ID: id, Type: "segment_voided", At: at.UTC(), Target: target, SchemaVersion: 1,
			SegmentID: 2, Branch: "train/main/test", Head: "head", Reason: reason, NextBase: "base",
		}
	}
	var probeBytes int
	var probeReason string
	if payloadSize <= eventPayloadMaxBytes {
		probe, err := json.Marshal(makeEvent(""))
		if err != nil {
			t.Fatalf("encoding sizing probe: %v", err)
		}
		probeBytes = len(probe)
	} else {
		probeReason = strings.Repeat("r", eventPayloadMaxBytes+256)
		probe, err := trainEventPayload(makeEvent(probeReason))
		if err != nil {
			t.Fatalf("encoding trim sizing probe: %v", err)
		}
		probeBytes = len(probe)
	}
	pad := payloadSize - probeBytes
	if pad < 0 {
		t.Fatalf("requested payload size %d is below minimum %d", payloadSize, probeBytes)
	}
	reason := probeReason + strings.Repeat("r", pad)
	expected, err := trainEventPayload(makeEvent(reason))
	if err != nil {
		t.Fatalf("encoding sized event: %v", err)
	}
	if len(expected) != payloadSize {
		t.Fatalf("sized event payload length = %d, want %d", len(expected), payloadSize)
	}
	return EventDraft{
		Type: "segment_voided",
		At:   at,
		Payload: map[string]any{
			"segment_id": 2,
			"branch":     "train/main/test",
			"head":       "head",
			"reason":     reason,
			"next_base":  "base",
		},
	}
}

func trainEventTestSeedSized(t *testing.T, env *trainEventTestEnv, svc *Service, target string, at time.Time, payloadSize int) Event {
	t.Helper()
	existing, err := svc.store.eventsAfter(env.db, svc.repoKey(), target, 0, 0, 0)
	if err != nil {
		t.Fatalf("listing events before sizing: %v", err)
	}
	nextID := int64(1)
	if len(existing) > 0 {
		nextID = existing[len(existing)-1].ID + 1
	}
	draft := trainEventTestSizedDraft(t, nextID, at, target, payloadSize)
	seeded := trainEventTestSeed(t, env, svc, target, draft)
	if len(seeded) != 1 {
		t.Fatalf("seeded %d events, want 1", len(seeded))
	}
	raw, err := trainEventPayload(seeded[0])
	if err != nil {
		t.Fatalf("encoding seeded event %d: %v", seeded[0].ID, err)
	}
	if len(raw) != payloadSize {
		t.Fatalf("seeded event %d payload length = %d, want %d", seeded[0].ID, len(raw), payloadSize)
	}
	return seeded[0]
}

func trainEventTestPayloadLen(t *testing.T, event Event) int {
	t.Helper()
	raw, err := trainEventPayload(event)
	if err != nil {
		t.Fatalf("encoding event %d: %v", event.ID, err)
	}
	return len(raw)
}

func trainEventTestPaused(at time.Time, reason string) EventDraft {
	return EventDraft{
		Type: "target_paused",
		At:   at,
		Payload: TargetPausedPayload{
			Target:        "main",
			SchemaVersion: 1,
			Since:         at,
			Reason:        reason,
			RequestedBy:   "tester",
		},
	}
}

func trainEventTestDraftForType(eventType string, at time.Time, segmentID int64) EventDraft {
	payload := map[string]any{}
	if segmentID > 0 {
		payload["segment_id"] = segmentID
	}
	switch eventType {
	case "segment_accepted":
		payload["kind"] = "segment"
		payload["branch"] = "train/main/test"
		payload["base"] = "base"
		payload["head"] = "head"
		payload["tag"] = "tag"
		payload["requested_by"] = "tester"
	case "segment_retry_requested":
		payload["requested_by"] = "tester"
		payload["run_ids"] = []int64{10}
	case "run_started":
		payload["run_id"] = 10
		payload["run_url"] = "https://example.test/runs/10"
		payload["trigger"] = "initial"
		payload["started_at"] = at
	case "run_finished":
		payload["run_id"] = 10
		payload["run_url"] = "https://example.test/runs/10"
		payload["verdict"] = "passed"
		payload["conclusion"] = "success"
		payload["started_at"] = at
		payload["ended_at"] = at
		payload["failed_jobs"] = []string{}
		payload["failed_tests"] = []string{}
	case "segment_failed":
		payload["run_ids"] = []int64{10}
		payload["failure"] = FailureEvidence{
			Checks: []FailureCheck{{
				Check:  "check",
				AppID:  1,
				Source: "check_run",
				Tests:  []string{"TestExample"},
			}},
			DiffFiles:     []string{"internal/train/example.go"},
			DiffFileCount: 1,
			Attempts:      1,
		}
	case "segment_passed":
		payload["run_ids"] = []int64{10}
		payload["accepted_failure"] = false
		payload["reason"] = ""
	case "segment_voided":
		payload["branch"] = "train/main/test"
		payload["head"] = "head"
		payload["reason"] = "cancelled"
		payload["reason_detail"] = "detail"
		payload["by"] = "tester"
		payload["next_base"] = "base"
	case "segment_landed":
		payload["base"] = "base"
		payload["head"] = "head"
		payload["landed_at"] = at
		payload["duration_seconds"] = 1
	case "target_breakage_opened":
		payload["since"] = at
		payload["failing"] = []FailureCheck{}
		payload["last_passed"] = "head"
	case "target_breakage_closed":
		payload["since"] = at
		payload["closed_at"] = at
		payload["fixed_by"] = FixedBy{SegmentID: 1, Head: "head"}
	case "target_paused":
		payload["since"] = at
		payload["reason"] = "paused"
		payload["requested_by"] = "tester"
	case "target_resumed":
		payload["since"] = at
		payload["reason"] = "resumed"
		payload["requested_by"] = "tester"
	case "target_changed_externally":
		payload["previous_head"] = "old"
		payload["new_head"] = "new"
		payload["voided_segments"] = []int64{}
	case "target_missing":
		payload["last_head"] = "head"
		payload["voided_segments"] = []int64{}
	}
	return EventDraft{Type: eventType, At: at, Payload: payload}
}

func trainEventTestSource(env *trainEventTestEnv) events.Source {
	return newTrainEventSource(env.manager)
}

func openTrainEventStream(t *testing.T, env *trainEventTestEnv, arguments string) *trainEventStream {
	t.Helper()
	source := trainEventTestSource(env)
	stream, err := source.Open(context.Background(), events.Caller{}, json.RawMessage(arguments))
	if err != nil {
		t.Fatalf("Open(%s): %v", arguments, err)
	}
	ts, ok := stream.(*trainEventStream)
	if !ok {
		stream.Close()
		t.Fatalf("Open returned %T, want *trainEventStream", stream)
	}
	t.Cleanup(ts.Close)
	return ts
}

func trainEventTestArgs(project, target string) string {
	raw, err := json.Marshal(map[string]string{"project": project, "target": target})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func trainEventTestPageIDs(t *testing.T, page events.Page) []int64 {
	t.Helper()
	ids := make([]int64, 0, len(page.Events))
	for _, event := range page.Events {
		id, err := strconv.ParseInt(event.ID, 10, 64)
		if err != nil {
			t.Fatalf("event ID %q: %v", event.ID, err)
		}
		ids = append(ids, id)
	}
	return ids
}

func trainEventTestCommit(t *testing.T, actor *targetActor, drafts ...EventDraft) []Event {
	t.Helper()
	result, err := actor.commit(context.Background(), func(_ *gorm.DB, batch *eventBatch) error {
		for _, draft := range drafts {
			batch.Add(draft)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("committing events: %v", err)
	}
	return result.Events
}

func trainEventTestMarkInvalid(t *testing.T, env *trainEventTestEnv, svc *Service, target string, invalid bool) {
	t.Helper()
	var value any
	if invalid {
		value = storeTestBaseTime
	}
	if err := env.db.Table("train_targets").
		Where("repo = ? AND target = ?", svc.repoKey(), target).
		Update("invalid_at", value).Error; err != nil {
		t.Fatalf("updating invalid_at for %s: %v", target, err)
	}
}

// TestTrainEventOpenArgumentValidation checks that Open enforces the explicit
// project argument, strict field set, target, segment and type filters without
// contacting GitHub or requiring a session caller.
func TestTrainEventOpenArgumentValidation(t *testing.T) {
	env := newTrainEventTestEnv(t)
	source := trainEventTestSource(env)
	invalid := []string{
		`null`, `[]`, `{`, `{}`,
		`{"project":"acme/app"}`,
		`{"target":"main"}`,
		`{"project":null,"target":"main"}`,
		`{"project":123,"target":"main"}`,
		`{"project":"","target":"main"}`,
		`{"project":"acme","target":"main"}`,
		`{"project":"acme/app/extra","target":"main"}`,
		`{"project":"/app","target":"main"}`,
		`{"project":"acme/","target":"main"}`,
		`{"project":"./app","target":"main"}`,
		`{"project":"../app","target":"main"}`,
		`{"project":"acme/.","target":"main"}`,
		`{"project":"acme/..","target":"main"}`,
		`{"project":"acme//app","target":"main"}`,
		`{"project":"acme/app@41","target":"main"}`,
		`{"project":"acme/a b","target":"main"}`,
		`{"project":"acme/unknown","target":"main"}`,
		`{"project":"acme/invalid","target":"main"}`,
		`{"project":"acme/app","target":null}`,
		`{"project":"acme/app","target":123}`,
		`{"project":"acme/app","target":""}`,
		`{"project":"acme/app","target":"."}`,
		`{"project":"acme/app","target":".."}`,
		`{"project":"acme/app","target":"main/x"}`,
		`{"project":"acme/app","target":"main","extra":true}`,
		`{"project":"acme/app","target":"main","segment_id":0}`,
		`{"project":"acme/app","target":"main","segment_id":-1}`,
		`{"project":"acme/app","target":"main","segment_id":1.5}`,
		`{"project":"acme/app","target":"main","segment_id":null}`,
		`{"project":"acme/app","target":"main","segment_id":"1"}`,
		`{"project":"acme/app","target":"main","types":[]}`,
		`{"project":"acme/app","target":"main","types":null}`,
		`{"project":"acme/app","target":"main","types":["segment_landed","segment_landed"]}`,
		`{"project":"acme/app","target":"main","types":["bogus"]}`,
		`{"project":"acme/app","target":"main","types":[1]}`,
		`{"project":"acme/app","target":"main","types":"segment_landed"}`,
	}
	for _, arguments := range invalid {
		stream, err := source.Open(context.Background(), events.Caller{}, json.RawMessage(arguments))
		if err == nil || !errors.Is(err, events.ErrInvalidArguments) {
			if stream != nil {
				stream.Close()
			}
			t.Errorf("Open(%s) = (%v, %v), want ErrInvalidArguments", arguments, stream, err)
		}
	}
	for _, valid := range []string{
		`{"project":"acme/app","target":"main"}`,
		`{"project":"acme/app","target":"main","segment_id":1,"types":["segment_landed"]}`,
		`{"project":"acme/app","target":"main","types":["segment_accepted","segment_failed","segment_landed","segment_voided"]}`,
	} {
		stream, err := source.Open(context.Background(), events.Caller{}, json.RawMessage(valid))
		if err != nil {
			t.Errorf("Open(%s): %v", valid, err)
			continue
		}
		stream.Close()
	}
	sessionCalls, explicit, nilTx, writeTx := env.sess.snapshot()
	if sessionCalls != 5 {
		t.Errorf("ProjectOf calls = %d (%v), want 5 resolved project lookups", sessionCalls, explicit)
	}
	if nilTx || writeTx {
		t.Errorf("ProjectOf transaction = nil:%v write:%v, want one real read-only transaction", nilTx, writeTx)
	}
	for _, project := range explicit {
		if project == "" {
			t.Errorf("ProjectOf received empty explicit project: %v", explicit)
		}
	}
}

// TestTrainEventOpenTargetDecodingAndEnded checks target path decoding,
// allowed-target checks, ended mapping and project runtime error mapping.
func TestTrainEventOpenTargetDecodingAndEnded(t *testing.T) {
	ctx := context.Background()
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	trainEventTestSeedTarget(t, env, svc, "integ/release-1")
	seeded := trainEventTestSeed(t, env, svc, "integ/release-1",
		trainEventTestPaused(storeTestBaseTime, "paused"))[0]
	source := trainEventTestSource(env)

	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"integ~release-1"}`)
	if stream.target != "integ/release-1" {
		t.Errorf("decoded target = %q, want integ/release-1", stream.target)
	}
	latest, err := stream.Latest(ctx)
	if err != nil || latest != strconv.FormatInt(seeded.ID, 10) {
		t.Errorf("Latest = (%q, %v), want %d", latest, err, seeded.ID)
	}
	page, err := stream.Read(ctx, "0", time.Time{})
	if err != nil || len(page.Events) != 1 {
		t.Fatalf("Read = (%+v, %v), want one event", page, err)
	}
	payload, ok := page.Events[0].Payload.(json.RawMessage)
	if !ok || !strings.Contains(string(payload), `"target":"integ/release-1"`) {
		t.Errorf("event payload = %s, want target integ/release-1", payload)
	}

	if _, openErr := source.Open(ctx, events.Caller{}, json.RawMessage(`{"project":"acme/app","target":"integ/release-1"}`)); !errors.Is(openErr, events.ErrInvalidArguments) {
		t.Errorf("raw slash target error = %v, want ErrInvalidArguments", openErr)
	}
	if _, openErr := source.Open(ctx, events.Caller{}, json.RawMessage(`{"project":"acme/app","target":"other"}`)); !errors.Is(openErr, events.ErrInvalidArguments) {
		t.Errorf("disallowed target error = %v, want ErrInvalidArguments", openErr)
	}
	if _, openErr := source.Open(ctx, events.Caller{}, json.RawMessage(`{"project":"acme/app","target":"integ~missing"}`)); !errors.Is(openErr, events.ErrEnded) {
		t.Errorf("unregistered target error = %v, want ErrEnded", openErr)
	}
	trainEventTestMarkInvalid(t, env, svc, "main", true)
	if _, openErr := source.Open(ctx, events.Caller{}, json.RawMessage(`{"project":"acme/app","target":"main"}`)); !errors.Is(openErr, events.ErrEnded) {
		t.Errorf("invalid target error = %v, want ErrEnded", openErr)
	}

	badCfgEnv := newTrainEventTestEnvWithConfig(t, func(project external.Project) (Config, error) {
		cfg := trainEventTestConfig(project)
		cfg.PollInterval = 0
		return cfg, nil
	}, trainEventTestProject(702, "acme/badcfg"))
	badCfgSource := trainEventTestSource(badCfgEnv)
	_, err = badCfgSource.Open(ctx, events.Caller{}, json.RawMessage(`{"project":"acme/badcfg","target":"main"}`))
	if err == nil || errors.Is(err, events.ErrInvalidArguments) || errors.Is(err, events.ErrEnded) {
		t.Errorf("bad config Open error = %v, want wrapped temporary error", err)
	} else if !strings.Contains(err.Error(), "config-error") {
		t.Errorf("bad config Open error = %q, want config-error detail", err)
	}
}

// TestTrainEventFilters checks type, segment and combined filters advance the
// cursor past filtered events and match train.events payloads.
func TestTrainEventFilters(t *testing.T) {
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	drafts := make([]EventDraft, 0, len(allTrainEventTypes))
	segmentTypes := map[string]int64{
		"segment_accepted": 1, "segment_retry_requested": 1, "run_started": 1, "run_finished": 1,
		"segment_failed": 2, "segment_passed": 2, "segment_voided": 2, "segment_landed": 2,
	}
	for i, eventType := range allTrainEventTypes {
		drafts = append(drafts, trainEventTestDraftForType(eventType, storeTestBaseTime.Add(time.Duration(i)*time.Minute), segmentTypes[eventType]))
	}
	seeded := trainEventTestSeed(t, env, svc, "main", drafts...)
	if len(seeded) != 14 {
		t.Fatalf("seeded %d events, want 14", len(seeded))
	}
	lastID := strconv.FormatInt(seeded[len(seeded)-1].ID, 10)
	ctx := context.Background()

	all := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
	page, err := all.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("Read all: %v", err)
	}
	if len(page.Events) != 14 || page.More || page.Truncated || page.Cursor != lastID {
		t.Fatalf("Read all = %d events cursor=%q more=%v truncated=%v, want 14 cursor %s", len(page.Events), page.Cursor, page.More, page.Truncated, lastID)
	}
	gotTypes := map[string]bool{}
	for _, event := range page.Events {
		var obj map[string]any
		raw, ok := event.Payload.(json.RawMessage)
		if !ok {
			t.Fatalf("payload type = %T", event.Payload)
		}
		if decodeErr := json.Unmarshal(raw, &obj); decodeErr != nil {
			t.Fatalf("decoding event payload: %v", decodeErr)
		}
		gotTypes[obj["type"].(string)] = true
		if event.ID != event.Cursor {
			t.Errorf("event ID %q != cursor %q", event.ID, event.Cursor)
		}
	}
	for _, eventType := range allTrainEventTypes {
		if !gotTypes[eventType] {
			t.Errorf("unfiltered subscription did not deliver %q", eventType)
		}
	}

	byType := openTrainEventStream(t, env, `{"project":"acme/app","target":"main","types":["segment_landed"]}`)
	page, err = byType.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("Read by type: %v", err)
	}
	if len(page.Events) != 1 || page.Cursor != lastID || page.More {
		t.Fatalf("Read by type = %d events cursor=%q more=%v, want 1 cursor %s", len(page.Events), page.Cursor, page.More, lastID)
	}
	if page.Events[0].ID != strconv.FormatInt(seeded[7].ID, 10) {
		t.Errorf("segment_landed event ID = %s, want %d", page.Events[0].ID, seeded[7].ID)
	}

	bySegment := openTrainEventStream(t, env, `{"project":"acme/app","target":"main","segment_id":1}`)
	page, err = bySegment.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("Read by segment: %v", err)
	}
	segmentOne := map[string]bool{}
	for _, event := range page.Events {
		raw := event.Payload.(json.RawMessage)
		var obj map[string]any
		_ = json.Unmarshal(raw, &obj)
		segmentOne[obj["type"].(string)] = true
	}
	for _, want := range []string{"segment_accepted", "segment_retry_requested", "run_started", "run_finished"} {
		if !segmentOne[want] {
			t.Errorf("segment_id=1 subscription missing %q", want)
		}
	}
	if len(segmentOne) != 4 {
		t.Errorf("segment_id=1 delivered %v, want four segment events", segmentOne)
	}
	if page.Cursor != lastID {
		t.Errorf("segment_id=1 cursor = %q, want last raw id %s", page.Cursor, lastID)
	}

	combined := openTrainEventStream(t, env, `{"project":"acme/app","target":"main","segment_id":2,"types":["segment_landed"]}`)
	page, err = combined.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("Read combined filter: %v", err)
	}
	if len(page.Events) != 1 || page.Events[0].ID != strconv.FormatInt(seeded[7].ID, 10) {
		t.Errorf("combined filter events = %+v, want landed event %d", page.Events, seeded[7].ID)
	}

	filteredOut := openTrainEventStream(t, env, `{"project":"acme/app","target":"main","segment_id":99,"types":["segment_landed"]}`)
	page, err = filteredOut.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("Read filtered out: %v", err)
	}
	if len(page.Events) != 0 || page.Cursor != lastID || page.More || page.Truncated {
		t.Errorf("filtered out page = %+v, want empty cursor %s no more", page, lastID)
	}

	resp, err := svc.Events(ctx, EventsRequest{Target: "main", Since: "0", Limit: "1000"})
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(resp.Events) != 14 {
		t.Fatalf("Events returned %d events, want 14", len(resp.Events))
	}
	allPage, err := all.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("re-reading all: %v", err)
	}
	for i, event := range resp.Events {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("marshaling events[%d]: %v", i, err)
		}
		got := allPage.Events[i].Payload.(json.RawMessage)
		var wantObj, gotObj map[string]any
		if err := json.Unmarshal(raw, &wantObj); err != nil {
			t.Fatalf("decoding events[%d]: %v", i, err)
		}
		if err := json.Unmarshal(got, &gotObj); err != nil {
			t.Fatalf("decoding subscription payload[%d]: %v", i, err)
		}
		if !reflect.DeepEqual(gotObj, wantObj) {
			t.Errorf("event %d subscription payload = %v, want train.events payload %v", i+1, gotObj, wantObj)
		}
	}
}

// TestTrainEventCursorsAndTruncation checks canonical cursor parsing, known
// ranges and truncation cursor selection.
func TestTrainEventCursorsAndTruncation(t *testing.T) {
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	drafts := make([]EventDraft, 5)
	for i := range drafts {
		drafts[i] = trainEventTestPaused(storeTestBaseTime.Add(time.Duration(i)*time.Minute), fmt.Sprintf("paused-%d", i))
	}
	seeded := trainEventTestSeed(t, env, svc, "main", drafts...)
	ids := make([]int64, len(seeded))
	for i, event := range seeded {
		ids[i] = event.ID
	}
	ctx := context.Background()

	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
	page, err := stream.Read(ctx, "0", time.Time{})
	if err != nil || len(page.Events) != 5 || page.Cursor != strconv.FormatInt(ids[4], 10) || page.Truncated || page.More {
		t.Fatalf("Read(0) = %+v, %v; want 5 events cursor %d", page, err, ids[4])
	}
	for _, after := range []string{"01", "abc", "+1", "00", " 1"} {
		page, err = stream.Read(ctx, after, time.Time{})
		if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != "0" {
			t.Errorf("Read(%q) with C=0 = %+v, %v; want truncated cursor 0", after, page, err)
		}
	}
	mid := strconv.FormatInt(ids[1], 10)
	page, err = stream.Read(ctx, mid, time.Time{})
	if err != nil || len(page.Events) != 3 || page.Cursor != strconv.FormatInt(ids[4], 10) || page.Truncated {
		t.Fatalf("Read(mid) = %+v, %v; want 3 events cursor %d", page, err, ids[4])
	}
	if page.Events[0].ID != strconv.FormatInt(ids[2], 10) {
		t.Errorf("Read(mid) first event = %s, want %d", page.Events[0].ID, ids[2])
	}

	if deleteErr := svc.store.deleteEventsThrough(env.db, svc.repoKey(), "main", ids[1]); deleteErr != nil {
		t.Fatalf("deleting events through %d: %v", ids[1], deleteErr)
	}
	oldest := strconv.FormatInt(ids[1], 10)
	for _, after := range []string{"0" + oldest, "000" + oldest} {
		page, err = stream.Read(ctx, after, time.Time{})
		if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != oldest {
			t.Errorf("Read(noncanonical value equal to C %q) = %+v, %v; want truncated cursor %s", after, page, err, oldest)
		}
	}
	page, err = stream.Read(ctx, oldest, time.Time{})
	if err != nil || len(page.Events) != 3 || page.Cursor != strconv.FormatInt(ids[4], 10) || page.Truncated {
		t.Fatalf("Read(oldest cursor) = %+v, %v; want events after oldest", page, err)
	}
	for _, after := range []string{"0", strconv.FormatInt(ids[0], 10)} {
		page, err = stream.Read(ctx, after, time.Time{})
		if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != oldest {
			t.Errorf("Read(%q) after cleanup = %+v, %v; want truncated cursor %s", after, page, err, oldest)
		}
	}
	page, err = stream.Read(ctx, strconv.FormatInt(ids[4]+1, 10), time.Time{})
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != oldest {
		t.Errorf("Read(ahead) = %+v, %v; want truncated cursor %s", page, err, oldest)
	}
	for _, after := range []string{"", "01", "00", "+1", "-1", " 1", "1.0", "abc", "99999999999999999999999999"} {
		page, err = stream.Read(ctx, after, time.Time{})
		if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != oldest || page.Cursor == after {
			t.Errorf("Read(invalid cursor %q) = %+v, %v; want truncated cursor %s", after, page, err, oldest)
		}
	}
}

// TestTrainEventNotBefore checks the notBefore floor and truncation cursor
// across zero, middle and late times.
func TestTrainEventNotBefore(t *testing.T) {
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	base := storeTestBaseTime
	drafts := []EventDraft{
		trainEventTestPaused(base, "e1"),
		trainEventTestPaused(base.Add(time.Minute), "e2"),
		trainEventTestPaused(base.Add(2*time.Minute), "e3"),
		trainEventTestPaused(base.Add(3*time.Minute), "e4"),
	}
	seeded := trainEventTestSeed(t, env, svc, "main", drafts...)
	ids := make([]int64, len(seeded))
	for i, event := range seeded {
		ids[i] = event.ID
	}
	ctx := context.Background()
	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)

	all, err := stream.Read(ctx, "0", time.Time{})
	if err != nil || len(all.Events) != 4 || all.Truncated {
		t.Fatalf("Read zero notBefore = %+v, %v", all, err)
	}
	beforeFirst, err := stream.Read(ctx, "0", base.Add(-time.Minute))
	if err != nil || len(beforeFirst.Events) != 4 || beforeFirst.Truncated {
		t.Fatalf("Read before first event = %+v, %v", beforeFirst, err)
	}

	middle := base.Add(2 * time.Minute)
	secondID := strconv.FormatInt(ids[1], 10)
	page, err := stream.Read(ctx, "0", middle)
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != secondID {
		t.Fatalf("Read(0, middle) = %+v, %v; want truncated cursor %s", page, err, secondID)
	}
	page, err = stream.Read(ctx, secondID, middle)
	if err != nil || page.Truncated || len(page.Events) != 2 {
		t.Fatalf("Read(floor, middle) = %+v, %v; want e3 and e4", page, err)
	}
	if page.Events[0].ID != strconv.FormatInt(ids[2], 10) || page.Events[1].ID != strconv.FormatInt(ids[3], 10) {
		t.Errorf("Read(floor, middle) events = %v, want %d and %d", page.Events, ids[2], ids[3])
	}
	page, err = stream.Read(ctx, strconv.FormatInt(ids[3], 10), middle)
	if err != nil || page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(ids[3], 10) {
		t.Errorf("Read(after floor, middle) = %+v, %v; want empty", page, err)
	}
	page, err = stream.Read(ctx, secondID, base.Add(10*time.Minute))
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(ids[3], 10) {
		t.Errorf("Read(floor, after all) = %+v, %v; want truncated cursor %d", page, err, ids[3])
	}
	page, err = stream.Read(ctx, strconv.FormatInt(ids[3], 10), base.Add(10*time.Minute))
	if err != nil || page.Truncated || len(page.Events) != 0 {
		t.Errorf("Read(last, after all) = %+v, %v; want empty not truncated", page, err)
	}
	for _, after := range []string{"bogus", strconv.FormatInt(ids[3]+1, 10)} {
		page, err = stream.Read(ctx, after, middle)
		if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != secondID {
			t.Errorf("Read(%q, middle) = %+v, %v; want truncated cursor %s", after, page, err, secondID)
		}
	}
}

// TestTrainEventPageBudget checks the exact 512 KiB page boundary and complete
// reassembly from continuation cursors.
func TestTrainEventPageBudget(t *testing.T) {
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	base := storeTestBaseTime
	drafts := make([]EventDraft, 40)
	for i := range drafts {
		drafts[i] = trainEventTestPaused(base.Add(time.Duration(i)*time.Second), strings.Repeat("x", 14000))
	}
	seeded := trainEventTestSeed(t, env, svc, "main", drafts...)
	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
	ctx := context.Background()

	const wantBudget = 512 * 1024
	expectedUsed := 0
	expectedCount := 0
	for _, event := range seeded {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("marshaling seeded event %d: %v", event.ID, err)
		}
		if len(raw) > eventPayloadMaxBytes {
			t.Fatalf("fixture event %d marshaled to %d bytes, above trim limit", event.ID, len(raw))
		}
		cost := len(raw)
		if expectedCount > 0 {
			cost++
		}
		if expectedCount > 0 && expectedUsed+cost > wantBudget {
			break
		}
		expectedUsed += cost
		expectedCount++
	}
	if expectedCount == 0 || expectedCount >= len(seeded) || expectedCount >= trainEventPageScanLimit {
		t.Fatalf("fixture expected first page count = %d of %d, want budget-bound below scan limit", expectedCount, len(seeded))
	}
	expectedCursor := strconv.FormatInt(seeded[expectedCount-1].ID, 10)
	first, err := stream.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("first Read: %v", err)
	}
	if len(first.Events) != expectedCount || !first.More || first.Cursor != expectedCursor {
		t.Fatalf("first page = %d events cursor=%q more=%v, want %d events cursor %q more=true",
			len(first.Events), first.Cursor, first.More, expectedCount, expectedCursor)
	}
	firstUsed := 0
	for i, event := range first.Events {
		raw, ok := event.Payload.(json.RawMessage)
		if !ok {
			t.Fatalf("payload type = %T", event.Payload)
		}
		if i > 0 {
			firstUsed++
		}
		firstUsed += len(raw)
	}
	if firstUsed != expectedUsed || firstUsed > wantBudget {
		t.Errorf("first page payload bytes = %d, want %d at most %d", firstUsed, expectedUsed, wantBudget)
	}
	nextRaw, _ := json.Marshal(seeded[expectedCount])
	if firstUsed+1+len(nextRaw) <= wantBudget {
		t.Errorf("adding next event (%d bytes) would keep the page within %d bytes; budget boundary not reached",
			len(nextRaw), wantBudget)
	}

	var collected []string
	after := "0"
	pages := 0
	for {
		page, err := stream.Read(ctx, after, time.Time{})
		if err != nil {
			t.Fatalf("Read after %s: %v", after, err)
		}
		if page.Truncated {
			t.Fatalf("unexpected truncation at %s", after)
		}
		used := 0
		for i, event := range page.Events {
			raw, ok := event.Payload.(json.RawMessage)
			if !ok {
				t.Fatalf("payload type = %T", event.Payload)
			}
			if i > 0 {
				used++
			}
			used += len(raw)
			collected = append(collected, event.ID)
		}
		if used > wantBudget {
			t.Errorf("page %d payloads used %d bytes, want at most %d", pages, used, wantBudget)
		}
		pages++
		if page.Cursor == after {
			t.Fatalf("page %d cursor did not advance past %s", pages, after)
		}
		after = page.Cursor
		if !page.More {
			break
		}
		if pages > len(seeded) {
			t.Fatal("pagination did not terminate")
		}
	}
	if pages < 2 {
		t.Fatalf("pages = %d, want at least 2", pages)
	}
	if len(collected) != len(seeded) {
		t.Fatalf("collected %d events, want %d", len(collected), len(seeded))
	}
	want := make([]string, len(seeded))
	sort.Strings(collected)
	for i, event := range seeded {
		want[i] = strconv.FormatInt(event.ID, 10)
	}
	sort.Strings(want)
	if !reflect.DeepEqual(collected, want) {
		t.Errorf("collected ids = %v, want %v", collected, want)
	}
}

// TestTrainEventPageBudgetBoundaries checks exact, one-over and separator
// budget boundaries plus filters interleaved with budget truncation.
func TestTrainEventPageBudgetBoundaries(t *testing.T) {
	base := storeTestBaseTime

	t.Run("exact budget admits last fitting event", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		first := trainEventTestSeedSized(t, env, svc, "main", base, 200000)
		second := trainEventTestSeedSized(t, env, svc, "main", base.Add(time.Second), 200000)
		used := trainEventTestPayloadLen(t, first) + 1 + trainEventTestPayloadLen(t, second)
		thirdSize := eventsPageBudget - used - 1
		third := trainEventTestSeedSized(t, env, svc, "main", base.Add(2*time.Second), thirdSize)
		if total := used + 1 + thirdSize; total != eventsPageBudget {
			t.Fatalf("fixture total = %d, want exact budget %d", total, eventsPageBudget)
		}
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
		page, err := stream.Read(context.Background(), "0", time.Time{})
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if got, want := trainEventTestPageIDs(t, page), []int64{first.ID, second.ID, third.ID}; !slices.Equal(got, want) {
			t.Fatalf("page ids = %v, want %v", got, want)
		}
		if page.More || page.Truncated {
			t.Errorf("page more=%v truncated=%v, want false", page.More, page.Truncated)
		}
		if page.Cursor != strconv.FormatInt(third.ID, 10) {
			t.Errorf("page cursor = %q, want %d", page.Cursor, third.ID)
		}
	})

	t.Run("one byte over budget truncates before event", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		first := trainEventTestSeedSized(t, env, svc, "main", base, 200000)
		second := trainEventTestSeedSized(t, env, svc, "main", base.Add(time.Second), 200000)
		used := trainEventTestPayloadLen(t, first) + 1 + trainEventTestPayloadLen(t, second)
		thirdSize := eventsPageBudget - used - 1 + 1
		third := trainEventTestSeedSized(t, env, svc, "main", base.Add(2*time.Second), thirdSize)
		if total := used + 1 + thirdSize; total != eventsPageBudget+1 {
			t.Fatalf("fixture total = %d, want budget+1 %d", total, eventsPageBudget+1)
		}
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
		page, err := stream.Read(context.Background(), "0", time.Time{})
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if got, want := trainEventTestPageIDs(t, page), []int64{first.ID, second.ID}; !slices.Equal(got, want) {
			t.Fatalf("page ids = %v, want %v", got, want)
		}
		if !page.More || page.Truncated || page.Cursor != strconv.FormatInt(second.ID, 10) {
			t.Errorf("page cursor=%q more=%v truncated=%v, want %d true false", page.Cursor, page.More, page.Truncated, second.ID)
		}
		next, err := stream.Read(context.Background(), page.Cursor, time.Time{})
		if err != nil {
			t.Fatalf("continuation Read: %v", err)
		}
		if got, want := trainEventTestPageIDs(t, next), []int64{third.ID}; !slices.Equal(got, want) {
			t.Errorf("continuation ids = %v, want %v", got, want)
		}
		if next.More || next.Truncated || next.Cursor != strconv.FormatInt(third.ID, 10) {
			t.Errorf("continuation cursor=%q more=%v truncated=%v, want %d false false", next.Cursor, next.More, next.Truncated, third.ID)
		}
	})

	t.Run("separator byte tips page over budget", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		first := trainEventTestSeedSized(t, env, svc, "main", base, 200000)
		second := trainEventTestSeedSized(t, env, svc, "main", base.Add(time.Second), 200000)
		payloadSum := trainEventTestPayloadLen(t, first) + trainEventTestPayloadLen(t, second)
		thirdSize := eventsPageBudget - payloadSum
		third := trainEventTestSeedSized(t, env, svc, "main", base.Add(2*time.Second), thirdSize)
		if payloadSum+thirdSize != eventsPageBudget {
			t.Fatalf("payload sum = %d, want budget %d without separators", payloadSum+thirdSize, eventsPageBudget)
		}
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
		page, err := stream.Read(context.Background(), "0", time.Time{})
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if got, want := trainEventTestPageIDs(t, page), []int64{first.ID, second.ID}; !slices.Equal(got, want) {
			t.Fatalf("page ids = %v, want %v with third %d rejected by separators", got, want, third.ID)
		}
		if !page.More || page.Truncated || page.Cursor != strconv.FormatInt(second.ID, 10) {
			t.Errorf("page cursor=%q more=%v truncated=%v, want %d true false", page.Cursor, page.More, page.Truncated, second.ID)
		}
	})

	t.Run("first oversized event allowed by page budget", func(t *testing.T) {
		budget := pageBudget{limit: eventsPageBudget}
		if !budget.tryAppend(eventsPageBudget + 1) {
			t.Fatal("first oversized event was rejected")
		}
		if budget.used != eventsPageBudget+1 || budget.count != 1 {
			t.Errorf("budget used=%d count=%d, want %d 1", budget.used, budget.count, eventsPageBudget+1)
		}
		if budget.tryAppend(0) {
			t.Error("event after oversized first event was admitted")
		}
	})

	t.Run("filters interleaved with budget truncation", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		matchedFirst := trainEventTestSeedSized(t, env, svc, "main", base, 200000)
		filteredFirst := trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(base.Add(time.Second), "skip-1"))[0]
		matchedSecond := trainEventTestSeedSized(t, env, svc, "main", base.Add(2*time.Second), 200000)
		filteredSecond := trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(base.Add(3*time.Second), "skip-2"))[0]
		matchedThird := trainEventTestSeedSized(t, env, svc, "main", base.Add(4*time.Second), 130000)
		matchedFourth := trainEventTestSeedSized(t, env, svc, "main", base.Add(5*time.Second), 1000)

		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main","types":["segment_voided"]}`)
		page, err := stream.Read(context.Background(), "0", time.Time{})
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if got, want := trainEventTestPageIDs(t, page), []int64{matchedFirst.ID, matchedSecond.ID}; !slices.Equal(got, want) {
			t.Fatalf("page ids = %v, want matching ids %v", got, want)
		}
		if !page.More || page.Truncated || page.Cursor != strconv.FormatInt(filteredSecond.ID, 10) {
			t.Errorf("page cursor=%q more=%v truncated=%v, want cursor at last scanned filtered event %d",
				page.Cursor, page.More, page.Truncated, filteredSecond.ID)
		}
		next, err := stream.Read(context.Background(), page.Cursor, time.Time{})
		if err != nil {
			t.Fatalf("continuation Read: %v", err)
		}
		if got, want := trainEventTestPageIDs(t, next), []int64{matchedThird.ID, matchedFourth.ID}; !slices.Equal(got, want) {
			t.Fatalf("continuation ids = %v, want %v", got, want)
		}
		if next.More || next.Truncated || next.Cursor != strconv.FormatInt(matchedFourth.ID, 10) {
			t.Errorf("continuation cursor=%q more=%v truncated=%v, want %d false false",
				next.Cursor, next.More, next.Truncated, matchedFourth.ID)
		}
		if filteredFirst.ID == 0 || filteredSecond.ID == 0 {
			t.Fatalf("filtered fixture ids = %d, %d", filteredFirst.ID, filteredSecond.ID)
		}
	})
}

// TestTrainEventTruncationWithCleanupAndNotBefore checks truncated cursors use
// max(C, F) without loops for cleanup and notBefore combinations.
func TestTrainEventTruncationWithCleanupAndNotBefore(t *testing.T) {
	ctx := context.Background()
	base := storeTestBaseTime
	makeStream := func(t *testing.T, env *trainEventTestEnv) (*trainEventStream, *Service, []Event) {
		t.Helper()
		svc := env.resolve(t, "acme/app")
		drafts := make([]EventDraft, 5)
		for i := range drafts {
			drafts[i] = trainEventTestPaused(base.Add(time.Duration(i)*time.Minute), fmt.Sprintf("paused-%d", i))
		}
		seeded := trainEventTestSeed(t, env, svc, "main", drafts...)
		return openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`), svc, seeded
	}

	env := newTrainEventTestEnv(t)
	stream, svc, seeded := makeStream(t, env)
	if deleteErr := svc.store.deleteEventsThrough(env.db, svc.repoKey(), "main", seeded[1].ID); deleteErr != nil {
		t.Fatalf("deleting events through %d: %v", seeded[1].ID, deleteErr)
	}

	early := base.Add(-time.Minute)
	page, err := stream.Read(ctx, "0", early)
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(seeded[1].ID, 10) {
		t.Fatalf("Read with C>0, F=0 = %+v, %v; want truncated cursor %d", page, err, seeded[1].ID)
	}
	page, err = stream.Read(ctx, page.Cursor, early)
	if err != nil || page.Truncated || len(page.Events) != 3 {
		t.Fatalf("Read after max(C,0) = %+v, %v; want three retained events without looping", page, err)
	}

	late := base.Add(10 * time.Minute)
	page, err = stream.Read(ctx, "0", late)
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(seeded[4].ID, 10) {
		t.Fatalf("Read with F>C = %+v, %v; want truncated cursor %d", page, err, seeded[4].ID)
	}
	page, err = stream.Read(ctx, page.Cursor, late)
	if err != nil || page.Truncated || len(page.Events) != 0 {
		t.Fatalf("Read after max(C,F) = %+v, %v; want empty not truncated", page, err)
	}

	envInconsistent := newTrainEventTestEnv(t)
	inconsistentStream, svcInconsistent, inconsistent := makeStream(t, envInconsistent)
	if updateErr := envInconsistent.db.Table("train_targets").
		Where("repo = ? AND target = ?", svcInconsistent.repoKey(), "main").
		Update("cleaned_event_id", inconsistent[3].ID).Error; updateErr != nil {
		t.Fatalf("setting cleaned_event_id above floor: %v", updateErr)
	}
	mid := base.Add(time.Minute + 30*time.Second)
	page, err = inconsistentStream.Read(ctx, "0", mid)
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(inconsistent[3].ID, 10) {
		t.Fatalf("Read with C>F>0 = %+v, %v; want truncated cursor C %d", page, err, inconsistent[3].ID)
	}
	page, err = inconsistentStream.Read(ctx, page.Cursor, mid)
	if err != nil || page.Truncated || len(page.Events) != 1 || page.Events[0].ID != strconv.FormatInt(inconsistent[4].ID, 10) {
		t.Fatalf("Read from max(C,F)=C = %+v, %v; want event %d without looping", page, err, inconsistent[4].ID)
	}
	page, err = inconsistentStream.Read(ctx, "bogus", mid)
	if err != nil || !page.Truncated || len(page.Events) != 0 || page.Cursor != strconv.FormatInt(inconsistent[3].ID, 10) {
		t.Fatalf("Read invalid cursor with C>F>0 = %+v, %v; want truncated cursor C %d", page, err, inconsistent[3].ID)
	}
}

// TestTrainEventReadsAreReadOnly checks Latest and Read use read-only
// transactions without writes, honor caller cancellation and surface temporary
// storage failures.
func TestTrainEventReadsAreReadOnly(t *testing.T) {
	t.Run("queries run in read-only transactions without writes", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		seeded := trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(storeTestBaseTime, "paused"))
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
		ctx := context.Background()

		var (
			mu                          sync.Mutex
			insideTarget, insideEvent   int
			outsideTarget, outsideEvent int
			writes                      []string
			removeOnce                  sync.Once
		)
		recordQuery := func(queryDB *gorm.DB) {
			statement := queryDB.Statement.SQL.String()
			table := queryDB.Statement.Table
			isTarget := strings.Contains(table, "train_targets") || strings.Contains(statement, "train_targets")
			isEvent := strings.Contains(table, "train_events") || strings.Contains(statement, "train_events")
			if !isTarget && !isEvent {
				return
			}
			_, inTx := queryDB.Statement.ConnPool.(gorm.TxCommitter)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case isEvent && inTx:
				insideEvent++
			case isEvent && !inTx:
				outsideEvent++
			case isTarget && inTx:
				insideTarget++
			case isTarget && !inTx:
				outsideTarget++
			}
		}
		recordWrite := func(queryDB *gorm.DB) {
			mu.Lock()
			writes = append(writes, queryDB.Statement.Table)
			mu.Unlock()
		}
		const (
			queryCallback  = "test:train-event-readonly-query"
			createCallback = "test:train-event-readonly-create"
			updateCallback = "test:train-event-readonly-update"
			deleteCallback = "test:train-event-readonly-delete"
		)
		env.db.Callback().Query().After("gorm:query").Register(queryCallback, recordQuery)
		env.db.Callback().Row().After("gorm:row").Register(queryCallback, recordQuery)
		env.db.Callback().Create().Before("gorm:create").Register(createCallback, recordWrite)
		env.db.Callback().Update().Before("gorm:update").Register(updateCallback, recordWrite)
		env.db.Callback().Delete().Before("gorm:delete").Register(deleteCallback, recordWrite)
		remove := func() {
			removeOnce.Do(func() {
				env.db.Callback().Query().Remove(queryCallback)
				env.db.Callback().Row().Remove(queryCallback)
				env.db.Callback().Create().Remove(createCallback)
				env.db.Callback().Update().Remove(updateCallback)
				env.db.Callback().Delete().Remove(deleteCallback)
			})
		}
		t.Cleanup(remove)

		if _, err := stream.Latest(ctx); err != nil {
			t.Fatalf("Latest: %v", err)
		}
		page, err := stream.Read(ctx, "0", storeTestBaseTime)
		if err != nil || len(page.Events) != 1 {
			t.Fatalf("Read = (%+v, %v), want one event", page, err)
		}
		remove()

		mu.Lock()
		gotInsideTarget, gotInsideEvent := insideTarget, insideEvent
		gotOutsideTarget, gotOutsideEvent := outsideTarget, outsideEvent
		gotWrites := append([]string(nil), writes...)
		mu.Unlock()
		if gotInsideTarget < 2 {
			t.Errorf("target queries inside transaction = %d, want at least 2", gotInsideTarget)
		}
		if gotInsideEvent < 2 {
			t.Errorf("event queries inside transaction = %d, want at least 2", gotInsideEvent)
		}
		if gotOutsideTarget != 0 || gotOutsideEvent != 0 {
			t.Errorf("queries outside transaction = target:%d event:%d, want 0", gotOutsideTarget, gotOutsideEvent)
		}
		if len(gotWrites) != 0 {
			t.Errorf("write callbacks = %v, want none", gotWrites)
		}
		row, found, err := svc.store.targetByKey(env.db, svc.repoKey(), "main")
		if err != nil || !found {
			t.Fatalf("loading target after reads: found=%v err=%v", found, err)
		}
		if row.LastCursor != seeded[0].ID {
			t.Errorf("persisted last_cursor = %d, want %d", row.LastCursor, seeded[0].ID)
		}
	})

	t.Run("pre-canceled context skips database", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(storeTestBaseTime, "paused"))
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)

		var mu sync.Mutex
		queries := 0
		const callbackName = "test:train-event-pre-canceled-queries"
		env.db.Callback().Query().Before("gorm:query").Register(callbackName, func(*gorm.DB) {
			mu.Lock()
			queries++
			mu.Unlock()
		})
		t.Cleanup(func() { env.db.Callback().Query().Remove(callbackName) })

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if page, err := stream.Read(ctx, "0", time.Time{}); !errors.Is(err, context.Canceled) || len(page.Events) != 0 {
			t.Fatalf("pre-canceled Read = (%+v, %v), want context.Canceled without events", page, err)
		}
		if latest, err := stream.Latest(ctx); !errors.Is(err, context.Canceled) || latest != "" {
			t.Fatalf("pre-canceled Latest = (%q, %v), want context.Canceled with empty cursor", latest, err)
		}
		mu.Lock()
		gotQueries := queries
		mu.Unlock()
		if gotQueries != 0 {
			t.Errorf("pre-canceled Read and Latest ran %d queries, want none", gotQueries)
		}
	})

	t.Run("caller cancellation mid-read returns context error", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(storeTestBaseTime, "paused"))
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		entered := make(chan struct{})
		var once sync.Once
		const callbackName = "test:train-event-cancel-mid-read"
		env.db.Callback().Query().After("gorm:query").Register(callbackName, func(queryDB *gorm.DB) {
			if queryDB.Statement.Table != "train_targets" {
				return
			}
			once.Do(func() {
				cancel()
				close(entered)
			})
		})
		t.Cleanup(func() { env.db.Callback().Query().Remove(callbackName) })

		page, err := stream.Read(ctx, "0", time.Time{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Read with caller cancel = (%+v, %v), want context.Canceled", page, err)
		}
		if len(page.Events) != 0 {
			t.Errorf("Read returned %d events after caller cancel, want no page", len(page.Events))
		}
		select {
		case <-entered:
		default:
			t.Fatal("Read returned before the target query ran")
		}
	})

	t.Run("temporary storage failure is wrapped", func(t *testing.T) {
		env := newTrainEventTestEnv(t)
		svc := env.resolve(t, "acme/app")
		trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(storeTestBaseTime, "paused"))
		stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)

		injected := errors.New("injected sqlite failure")
		const callbackName = "test:train-event-injected-failure"
		env.db.Callback().Query().Before("gorm:query").Register(callbackName, func(queryDB *gorm.DB) {
			queryDB.AddError(injected)
		})
		t.Cleanup(func() { env.db.Callback().Query().Remove(callbackName) })
		if _, err := stream.Latest(context.Background()); !errors.Is(err, injected) || errors.Is(err, events.ErrEnded) || errors.Is(err, events.ErrInvalidArguments) {
			t.Errorf("Latest with injected failure error = %v, want wrapping %v as temporary", err, injected)
		}
		if _, err := stream.Read(context.Background(), "0", time.Time{}); !errors.Is(err, injected) || errors.Is(err, events.ErrEnded) || errors.Is(err, events.ErrInvalidArguments) {
			t.Errorf("Read with injected failure error = %v, want wrapping %v as temporary", err, injected)
		}
	})
}

// TestTrainEventLatest checks Latest reads last_cursor for present, invalid and
// missing target rows.
func TestTrainEventLatest(t *testing.T) {
	ctx := context.Background()
	env := newTrainEventTestEnv(t)
	svc := env.resolve(t, "acme/app")
	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
	latest, err := stream.Latest(ctx)
	if err != nil || latest != "0" {
		t.Fatalf("Latest with no events = (%q, %v), want 0", latest, err)
	}
	seeded := trainEventTestSeed(t, env, svc, "main", trainEventTestPaused(storeTestBaseTime, "paused"))
	latest, err = stream.Latest(ctx)
	if err != nil || latest != strconv.FormatInt(seeded[0].ID, 10) {
		t.Fatalf("Latest with events = (%q, %v), want %d", latest, err, seeded[0].ID)
	}
	trainEventTestMarkInvalid(t, env, svc, "main", true)
	latest, err = stream.Latest(ctx)
	if err != nil || latest != strconv.FormatInt(seeded[0].ID, 10) {
		t.Fatalf("Latest with invalid target = (%q, %v), want %d", latest, err, seeded[0].ID)
	}
	if deleteErr := env.db.Exec("DELETE FROM train_events WHERE repo = ? AND target = ?", svc.repoKey(), "main").Error; deleteErr != nil {
		t.Fatalf("deleting events: %v", deleteErr)
	}
	if deleteErr := env.db.Exec("DELETE FROM train_targets WHERE repo = ? AND target = ?", svc.repoKey(), "main").Error; deleteErr != nil {
		t.Fatalf("deleting target row: %v", deleteErr)
	}
	latest, err = stream.Latest(ctx)
	if err != nil || latest != "0" {
		t.Fatalf("Latest without target row = (%q, %v), want 0", latest, err)
	}
}

// TestTrainEventWakeAndClose checks commits wake Changed, Read sees the event,
// target ending closes Changed and Close is idempotent.
func TestTrainEventWakeAndClose(t *testing.T) {
	ctx := context.Background()
	env := newTrainEventTestEnv(t)
	stream := openTrainEventStream(t, env, `{"project":"acme/app","target":"main"}`)
	signal := stream.Changed()
	committedAt := storeTestBaseTime.Add(time.Minute)
	committed := trainEventTestCommit(t, stream.actor, trainEventTestPaused(committedAt, "committed"))
	if len(committed) != 1 {
		t.Fatalf("committed %d events, want 1", len(committed))
	}
	select {
	case <-signal:
	case <-time.After(2 * time.Second):
		t.Fatal("Changed channel was not closed after commit")
	}
	page, err := stream.Read(ctx, "0", time.Time{})
	if err != nil || len(page.Events) != 1 {
		t.Fatalf("Read after commit = (%+v, %v), want one event", page, err)
	}
	raw := page.Events[0].Payload.(json.RawMessage)
	if !strings.Contains(string(raw), `"reason":"committed"`) {
		t.Errorf("committed event payload = %s", raw)
	}
	stream.Close()
	stream.Close()

	endingEnv := newTrainEventTestEnv(t)
	endingSvc := endingEnv.resolve(t, "acme/app")
	missing := trainEventTestSeed(t, endingEnv, endingSvc, "main",
		trainEventTestDraftForType("target_missing", storeTestBaseTime, 0))[0]
	endingStream := openTrainEventStream(t, endingEnv, `{"project":"acme/app","target":"main"}`)
	endingChanged := endingStream.Changed()
	trainEventTestMarkInvalid(t, endingEnv, endingSvc, "main", true)
	page, err = endingStream.Read(ctx, "0", time.Time{})
	if err != nil || len(page.Events) != 1 || page.Events[0].ID != strconv.FormatInt(missing.ID, 10) || page.More {
		t.Fatalf("Read triggering ending = (%+v, %v), want one target_missing event", page, err)
	}
	select {
	case <-endingChanged:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Changed channel did not close within 200ms after ending was observed")
	}
	select {
	case <-endingStream.Changed():
	default:
		t.Fatal("Changed after ending observation is not already closed")
	}
	if _, err := endingStream.Read(ctx, page.Cursor, time.Time{}); !errors.Is(err, events.ErrEnded) {
		t.Fatalf("Read after Changed closed = %v, want ErrEnded", err)
	}
}

// TestTrainEventProjectIsolation checks two projects with the same target names
// never read or wake each other's events.
func TestTrainEventProjectIsolation(t *testing.T) {
	first := trainEventTestProject(801, "acme/first")
	second := trainEventTestProject(802, "acme/second")
	env := newTrainEventTestEnv(t, first, second)
	svcFirst := env.resolve(t, first.Name)
	svcSecond := env.resolve(t, second.Name)
	if svcFirst.repoKey() != "project:801" || svcSecond.repoKey() != "project:802" {
		t.Fatalf("repo keys = %q/%q, want project:801/project:802", svcFirst.repoKey(), svcSecond.repoKey())
	}
	base := storeTestBaseTime
	firstA := trainEventTestSeed(t, env, svcFirst, "main", trainEventTestPaused(base, "a1"))[0]
	secondB := trainEventTestSeed(t, env, svcSecond, "main", trainEventTestPaused(base.Add(time.Minute), "b1"))[0]
	firstC := trainEventTestSeed(t, env, svcFirst, "main", trainEventTestPaused(base.Add(2*time.Minute), "a2"))[0]
	secondD := trainEventTestSeed(t, env, svcSecond, "main", trainEventTestPaused(base.Add(3*time.Minute), "b2"))[0]

	streamFirst := openTrainEventStream(t, env, trainEventTestArgs(first.Name, "main"))
	streamSecond := openTrainEventStream(t, env, trainEventTestArgs(second.Name, "main"))
	ctx := context.Background()

	pageFirst, err := streamFirst.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("first Read: %v", err)
	}
	if got, want := trainEventTestPageIDs(t, pageFirst), []int64{firstA.ID, firstC.ID}; !slices.Equal(got, want) {
		t.Errorf("first project event ids = %v, want %v", got, want)
	}
	if pageFirst.Cursor != strconv.FormatInt(firstC.ID, 10) || pageFirst.More || pageFirst.Truncated {
		t.Errorf("first project page = cursor %q more=%v truncated=%v", pageFirst.Cursor, pageFirst.More, pageFirst.Truncated)
	}
	pageSecond, err := streamSecond.Read(ctx, "0", time.Time{})
	if err != nil {
		t.Fatalf("second Read: %v", err)
	}
	if got, want := trainEventTestPageIDs(t, pageSecond), []int64{secondB.ID, secondD.ID}; !slices.Equal(got, want) {
		t.Errorf("second project event ids = %v, want %v", got, want)
	}

	latestFirst, err := streamFirst.Latest(ctx)
	if err != nil || latestFirst != strconv.FormatInt(firstC.ID, 10) {
		t.Errorf("first Latest = (%q, %v), want %d", latestFirst, err, firstC.ID)
	}
	latestSecond, err := streamSecond.Latest(ctx)
	if err != nil || latestSecond != strconv.FormatInt(secondD.ID, 10) {
		t.Errorf("second Latest = (%q, %v), want %d", latestSecond, err, secondD.ID)
	}

	// The notBefore floor must only count this project's events.
	late := base.Add(time.Hour)
	floorFirst, err := streamFirst.Read(ctx, "0", late)
	if err != nil || !floorFirst.Truncated || len(floorFirst.Events) != 0 || floorFirst.Cursor != strconv.FormatInt(firstC.ID, 10) {
		t.Errorf("first notBefore floor = %+v, %v; want truncated cursor %d without second project id %d",
			floorFirst, err, firstC.ID, secondD.ID)
	}
	floorSecond, err := streamSecond.Read(ctx, "0", late)
	if err != nil || !floorSecond.Truncated || len(floorSecond.Events) != 0 || floorSecond.Cursor != strconv.FormatInt(secondD.ID, 10) {
		t.Errorf("second notBefore floor = %+v, %v; want truncated cursor %d", floorSecond, err, secondD.ID)
	}

	// A target registered in one project is not visible in the other.
	trainEventTestSeedTarget(t, env, svcFirst, "integ/only-first")
	onlyFirstStream := openTrainEventStream(t, env, trainEventTestArgs(first.Name, "integ~only-first"))
	if onlyFirstStream.target != "integ/only-first" {
		t.Errorf("first project decoded target = %q", onlyFirstStream.target)
	}
	if _, openErr := trainEventTestSource(env).Open(ctx, events.Caller{},
		json.RawMessage(trainEventTestArgs(second.Name, "integ~only-first"))); !errors.Is(openErr, events.ErrEnded) {
		t.Errorf("second project open of first-only target error = %v, want ErrEnded", openErr)
	}

	// Commits wake only their own project's subscriptions.
	signalFirst := streamFirst.Changed()
	signalSecond := streamSecond.Changed()
	secondNew := trainEventTestCommit(t, streamSecond.actor, trainEventTestPaused(base.Add(4*time.Minute), "b3"))
	select {
	case <-signalSecond:
	case <-time.After(2 * time.Second):
		t.Fatal("second project Changed did not close after its commit")
	}
	select {
	case <-signalFirst:
		t.Fatal("first project Changed woke for a second-project commit")
	case <-time.After(150 * time.Millisecond):
	}
	firstNew := trainEventTestCommit(t, streamFirst.actor, trainEventTestPaused(base.Add(5*time.Minute), "a3"))
	select {
	case <-signalFirst:
	case <-time.After(2 * time.Second):
		t.Fatal("first project Changed did not close after its commit")
	}
	afterFirst, err := streamFirst.Read(ctx, strconv.FormatInt(firstC.ID, 10), time.Time{})
	if err != nil {
		t.Fatalf("first Read after commits: %v", err)
	}
	if got, want := trainEventTestPageIDs(t, afterFirst), []int64{firstNew[0].ID}; !slices.Equal(got, want) {
		t.Errorf("first project new event ids = %v, want %v", got, want)
	}
	afterSecond, err := streamSecond.Read(ctx, strconv.FormatInt(secondD.ID, 10), time.Time{})
	if err != nil {
		t.Fatalf("second Read after commits: %v", err)
	}
	if got, want := trainEventTestPageIDs(t, afterSecond), []int64{secondNew[0].ID}; !slices.Equal(got, want) {
		t.Errorf("second project new event ids = %v, want %v", got, want)
	}

	// Cleanup in one project does not remove the other project's events.
	if deleteErr := svcFirst.store.deleteEventsThrough(env.db, svcFirst.repoKey(), "main", firstNew[0].ID); deleteErr != nil {
		t.Fatalf("cleanup first project events: %v", deleteErr)
	}
	secondRetained, err := svcSecond.store.eventsAfter(env.db, svcSecond.repoKey(), "main", 0, 0, 0)
	if err != nil {
		t.Fatalf("reading second project events after first cleanup: %v", err)
	}
	if len(secondRetained) != 3 || secondRetained[2].ID != secondNew[0].ID {
		t.Errorf("second project retained events = %+v, want all three", secondRetained)
	}
}
