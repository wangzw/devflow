package train

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	github "github.com/wangzw/devflow/internal/external/github"
)

type breakageExternalTestService struct {
	external.Service
}

func (*breakageExternalTestService) ValidateSegmentLinear(context.Context, external.ProjectID, string, string) (external.LinearState, error) {
	return external.LinearOK, nil
}

// TestBreakageExternalTickClosureAndSubmit walks the full target tick pipeline:
// breakage opens, the target advances externally, the new head's required
// checks complete and pass, and the breakage closes without any merge segment
// landing. It then checks the ordered event payload, cleared breakage fields
// and that normal submissions are accepted again.
func TestBreakageExternalTickClosureAndSubmit(t *testing.T) {
	env := newBreakageTestEnv(t)
	env.svc.external = &breakageExternalTestService{}
	env.svc.tickExtension = newPipelineDeps(env.svc, nil, nil)
	ctx := context.Background()
	base := submitTestSHA('1')
	segHead := submitTestSHA('2')
	fixHead := submitTestSHA('3')
	env.gh.setBranch("main", base)
	env.gh.setBranch("train/main/1", segHead)
	env.seedBaselineTarget("main", base, tickTestBase.Add(-time.Hour))
	env.seedPushFailure(base, "TestTarget", 940, 94)
	actor := env.ensureActor("main")

	if err := actor.runActorTick(ctx); err != nil {
		t.Fatalf("tick opening breakage: %v", err)
	}
	opened := env.loadTarget("main")
	if opened.BrokenAt == nil || !opened.BrokenAt.Equal(tickTestBase) || opened.BrokenHead != base || opened.FixSegmentID != nil {
		t.Fatalf("target after opening tick = %+v, want breakage at %s", opened, base)
	}
	events := env.events("main")
	if len(events) != 1 || events[0].Type != "target_breakage_opened" {
		t.Fatalf("events after opening tick = %+v, want one target_breakage_opened", events)
	}
	if _, err := env.svc.Submit(ctx, SubmitRequest{
		Target: "main", Branch: "train/main/1", Head: segHead, Base: base, RequestedBy: "tester",
	}); err == nil {
		t.Fatal("normal submit accepted while target was broken")
	} else {
		submitCheckProblem(t, err, http.StatusConflict, apperr.InvalidState)
	}

	env.clk.Advance(time.Minute)
	env.gh.setBranch("main", fixHead)
	env.bgh.setRequired(github.RequiredChecks{Checks: []github.RequiredCheck{{Context: "ci"}}})
	env.bgh.setCheckRuns(fixHead, github.CheckRun{
		ID:           42,
		Name:         "ci",
		Status:       "in_progress",
		CheckSuiteID: 77,
		HeadSHA:      fixHead,
		StartedAt:    tickTestBase.Add(-time.Minute),
	})
	if err := actor.runActorTick(ctx); err != nil {
		t.Fatalf("tick advancing target with pending checks: %v", err)
	}
	advanced := env.loadTarget("main")
	if advanced.TargetHead != fixHead || advanced.NextBase != fixHead || advanced.LastLandedHead != fixHead {
		t.Fatalf("target after external advance = %+v, want head %s", advanced, fixHead)
	}
	if advanced.BrokenAt == nil || !advanced.BrokenAt.Equal(tickTestBase) || advanced.BrokenHead != base || advanced.FixSegmentID != nil {
		t.Errorf("breakage before checks completed = %+v, want preserved at %s", advanced, base)
	}
	events = env.events("main")
	if len(events) != 2 || events[0].Type != "target_breakage_opened" || events[1].Type != "target_changed_externally" {
		t.Fatalf("events after external advance = %+v, want opened then target_changed_externally", events)
	}

	env.clk.Advance(time.Minute)
	env.seedHealthyChecks(fixHead)
	if err := actor.runActorTick(ctx); err != nil {
		t.Fatalf("tick closing breakage: %v", err)
	}
	closedAt := tickTestBase.Add(2 * time.Minute)
	closedTarget := env.loadTarget("main")
	if closedTarget.BrokenAt != nil || closedTarget.BrokenHead != "" || closedTarget.BrokenDetail != "" || closedTarget.FixSegmentID != nil {
		t.Errorf("target after closing tick = %+v, want breakage cleared", closedTarget)
	}
	if closedTarget.TargetHead != fixHead || closedTarget.NextBase != fixHead || closedTarget.LastLandedHead != fixHead {
		t.Errorf("target heads after close = %+v, want %s", closedTarget, fixHead)
	}
	if closedTarget.BrokenLastPassed != fixHead || !closedTarget.Updated.Equal(closedAt) {
		t.Errorf("target after close = last_passed %q updated %v, want %s at %v", closedTarget.BrokenLastPassed, closedTarget.Updated, fixHead, closedAt)
	}
	if open := env.openSegmentIDs("main"); len(open) != 0 {
		t.Errorf("open segments = %v, want none without any merge segment landing", open)
	}
	events = env.events("main")
	if len(events) != 3 || events[0].Type != "target_breakage_opened" || events[1].Type != "target_changed_externally" || events[2].Type != "target_breakage_closed" {
		t.Fatalf("events after close = %+v, want opened, target_changed_externally then target_breakage_closed", events)
	}
	closedEvents := 0
	for _, event := range events {
		switch event.Type {
		case "target_breakage_closed":
			closedEvents++
		case "segment_landed", "segment_accepted":
			t.Errorf("unexpected segment event without landing: %+v", event)
		}
	}
	if closedEvents != 1 {
		t.Errorf("target_breakage_closed events = %d, want 1", closedEvents)
	}
	closed := events[2]
	if !closed.At.Equal(closedAt) || !closed.Since.Equal(tickTestBase) || !closed.ClosedAt.Equal(closedAt) {
		t.Errorf("closed event times = at %v since %v closed %v", closed.At, closed.Since, closed.ClosedAt)
	}
	if closed.FixedBy == nil || closed.FixedBy.SegmentID != 0 || closed.FixedBy.Head != fixHead {
		t.Errorf("fixed_by = %+v, want 0/%s", closed.FixedBy, fixHead)
	}
	stored := submitStoredEvents(t, env.db, env.repo, "main")
	var closedRow eventRow
	for _, row := range stored {
		if row.Type != "target_breakage_closed" {
			continue
		}
		if closedRow.ID != 0 {
			t.Fatalf("duplicate stored target_breakage_closed rows %d and %d", closedRow.ID, row.ID)
		}
		closedRow = row
	}
	if closedRow.ID == 0 {
		t.Fatal("stored target_breakage_closed row not found")
	}
	if !strings.Contains(closedRow.Payload, `"fixed_by":{"segment_id":0,"head":"`+fixHead+`"}`) {
		t.Errorf("stored closed payload = %s, want fixed_by segment_id 0 head %s", closedRow.Payload, fixHead)
	}
	payload := submitStoredPayload(t, closedRow)
	fixed, ok := payload["fixed_by"].(map[string]any)
	if !ok || len(fixed) != 2 || fixed["segment_id"] != float64(0) || fixed["head"] != fixHead {
		t.Errorf("stored closed fixed_by = %#v, want segment_id 0 and head %s", payload["fixed_by"], fixHead)
	}
	if payload["target"] != "main" || payload["schema_version"] != float64(1) {
		t.Errorf("stored closed payload identity = %v, want main schema_version 1", payload)
	}

	env.clk.Advance(time.Minute)
	if err := actor.runActorTick(ctx); err != nil {
		t.Fatalf("repeated tick after close: %v", err)
	}
	if got := env.events("main"); len(got) != len(events) {
		t.Errorf("events after repeated tick = %+v, want unchanged %d events", got, len(events))
	}

	resp, err := env.svc.Submit(ctx, SubmitRequest{
		Target: "main", Branch: "train/main/1", Head: segHead, Base: fixHead, RequestedBy: "tester",
	})
	if err != nil {
		t.Fatalf("normal submit after closure: %v", err)
	}
	if resp.State != "accepted" || resp.SegmentID == 0 || resp.Position != 1 {
		t.Errorf("submit response = %+v, want accepted segment at position 1", resp)
	}
	afterSubmit := env.events("main")
	if len(afterSubmit) != len(events)+1 || afterSubmit[len(afterSubmit)-1].Type != "segment_accepted" || afterSubmit[len(afterSubmit)-1].SegmentID != resp.SegmentID {
		t.Errorf("events after submit = %+v, want one trailing segment_accepted for %d", afterSubmit, resp.SegmentID)
	}
}

// TestBreakageReadEventsForwardsExternalFixedBy checks a target_breakage_closed
// payload with segment_id 0 is stored and forwarded through the in-process
// event read path with the external fixed_by intact.
func TestBreakageReadEventsForwardsExternalFixedBy(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	at := env.now
	seeded, _ := storeTestAppend(t, env.db, env.svc.store, env.repo, "main", EventDraft{
		Type: "target_breakage_closed",
		At:   at,
		Payload: TargetBreakageClosedPayload{
			Target:        "main",
			SchemaVersion: 1,
			Since:         at.Add(-time.Minute),
			ClosedAt:      at,
			FixedBy:       FixedBy{SegmentID: 0, Head: "external-head"},
		},
	})
	if len(seeded) != 1 || seeded[0].FixedBy == nil || seeded[0].FixedBy.SegmentID != 0 || seeded[0].FixedBy.Head != "external-head" {
		t.Fatalf("seeded events = %+v, want fixed_by 0/external-head", seeded)
	}
	page, err := env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(0),
		Limit:  10,
	})
	if err != nil || len(page.Events) != 1 {
		t.Fatalf("ReadEvents = (%+v, %v), want one event", page, err)
	}
	event := page.Events[0]
	if event.Type != "target_breakage_closed" || event.Target != "main" || event.FixedBy == nil ||
		event.FixedBy.SegmentID != 0 || event.FixedBy.Head != "external-head" {
		t.Fatalf("event = %+v, want target_breakage_closed on main with fixed_by 0/external-head", event)
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshalling event: %v", err)
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("decoding event: %v", err)
	}
	fixed, ok := object["fixed_by"].(map[string]any)
	if !ok || len(fixed) != 2 || fixed["segment_id"] != float64(0) || fixed["head"] != "external-head" {
		t.Errorf("event fixed_by = %#v, want segment_id 0 and head external-head: %s", object["fixed_by"], raw)
	}
}
