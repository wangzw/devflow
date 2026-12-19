package replayreads

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
)

func startLedgerHarness(t *testing.T) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t,
		testkit.UpTo(ledger.ModuleName),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 24 * time.Hour
			c.Reconcile.Interval = 24 * time.Hour
		}),
	)
	h.Start()
	return h
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "zero"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func advanceTo(t *testing.T, h *testkit.Harness, target time.Time) {
	t.Helper()
	now := h.Clock().Now()
	if target.Before(now) {
		t.Fatalf("target time %s is before current clock %s", formatTime(target), formatTime(now))
	}
	if target.After(now) {
		h.Elapse(target.Sub(now))
	}
	if got := h.Clock().Now(); !got.Equal(target) {
		t.Fatalf("clock after advancing = %s, want %s", formatTime(got), formatTime(target))
	}
}

func projectID(t *testing.T, h *testkit.Harness, project string) external.ProjectID {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	var found external.Project
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var findErr error
		found, findErr = ext.Find(tx, project)
		return findErr
	})
	if err != nil {
		t.Fatalf("finding project %q: %v", project, err)
	}
	return found.ID
}

type createOutput struct {
	Items []struct {
		ID int64 `json:"id"`
	} `json:"items"`
}

func createUnit(t *testing.T, s *testkit.FakeSession, project, title string) ledger.ItemID {
	t.Helper()
	var out createOutput
	s.Do(t, "ledger.create", map[string]any{
		"project": project,
		"reason":  "create " + title,
		"items":   []map[string]any{{"kind": "unit", "title": title}},
	}, &out)
	if len(out.Items) != 1 || out.Items[0].ID == 0 {
		t.Fatalf("ledger.create unit %q returned %+v, want one item", title, out)
	}
	return ledger.ItemID(out.Items[0].ID)
}

type recordOutput struct {
	Records []struct {
		EventID   int64 `json:"event_id"`
		Duplicate bool  `json:"duplicate"`
	} `json:"records"`
}

func recordEvent(t *testing.T, s *testkit.FakeSession, item ledger.ItemID, event ledger.Event, fields map[string]any) ledger.EventID {
	t.Helper()
	args := map[string]any{
		"items": []string{strconv.FormatInt(int64(item), 10)},
		"event": string(event),
	}
	for key, value := range fields {
		args[key] = value
	}
	var out recordOutput
	s.Do(t, "ledger.record", args, &out)
	if len(out.Records) != 1 || out.Records[0].EventID == 0 || out.Records[0].Duplicate {
		t.Fatalf("ledger.record %s on item %d returned %+v, want one new event", event, item, out)
	}
	return ledger.EventID(out.Records[0].EventID)
}

type waitWriteOutput struct {
	Wait struct {
		ID        int64      `json:"id"`
		StartedAt time.Time  `json:"started_at"`
		EndedAt   *time.Time `json:"ended_at"`
	} `json:"wait"`
	Duplicate bool `json:"duplicate"`
}

func startWait(t *testing.T, s *testkit.FakeSession, item ledger.ItemID, occurredAt *time.Time, reason string) ledger.WaitID {
	t.Helper()
	args := map[string]any{
		"item":   strconv.FormatInt(int64(item), 10),
		"kind":   ledger.WaitLoad,
		"reason": reason,
	}
	if occurredAt != nil {
		args["occurred_at"] = occurredAt.UTC().Format(time.RFC3339)
	}
	var out waitWriteOutput
	s.Do(t, "ledger.start_wait", args, &out)
	if out.Wait.ID == 0 || out.Duplicate {
		t.Fatalf("ledger.start_wait %v returned %+v, want a new wait", args, out)
	}
	return ledger.WaitID(out.Wait.ID)
}

func endWait(t *testing.T, s *testkit.FakeSession, wait ledger.WaitID, occurredAt *time.Time) {
	t.Helper()
	args := map[string]any{"wait": int64(wait)}
	if occurredAt != nil {
		args["occurred_at"] = occurredAt.UTC().Format(time.RFC3339)
	}
	var out waitWriteOutput
	s.Do(t, "ledger.end_wait", args, &out)
	if out.Wait.ID != int64(wait) || out.Duplicate || out.Wait.EndedAt == nil {
		t.Fatalf("ledger.end_wait %v returned %+v, want ended wait %d", args, out, wait)
	}
}

func raisePending(t *testing.T, s *testkit.FakeSession, project, question string) ledger.PendingID {
	t.Helper()
	var out struct {
		ID int64 `json:"id"`
	}
	s.Do(t, "ledger.raise", map[string]any{
		"project":  project,
		"kind":     ledger.PendingDecision,
		"question": question,
		"context":  "context for " + question,
	}, &out)
	if out.ID == 0 {
		t.Fatalf("ledger.raise %q returned zero ID", question)
	}
	return ledger.PendingID(out.ID)
}

func resolvePending(t *testing.T, s *testkit.FakeSession, pending ledger.PendingID, resolution string) {
	t.Helper()
	var out struct {
		ID         int64     `json:"id"`
		ResolvedAt time.Time `json:"resolved_at"`
	}
	s.Do(t, "ledger.resolve", map[string]any{
		"pending":    int64(pending),
		"resolution": resolution,
	}, &out)
	if out.ID != int64(pending) || out.ResolvedAt.IsZero() {
		t.Fatalf("ledger.resolve(%d) returned %+v, want resolved pending %d", pending, out, pending)
	}
}

func mustWaits(t *testing.T, h *testkit.Harness, f ledger.WaitFilter) []ledger.Wait {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var out []ledger.Wait
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var loadErr error
		out, loadErr = svc.Waits(tx, f)
		return loadErr
	})
	if err != nil {
		t.Fatalf("Waits(%+v): %v", f, err)
	}
	return out
}

func mustPendings(t *testing.T, h *testkit.Harness, f ledger.Filter) []ledger.Pending {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var out []ledger.Pending
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var loadErr error
		out, loadErr = svc.Pendings(tx, f)
		return loadErr
	})
	if err != nil {
		t.Fatalf("Pendings(%+v): %v", f, err)
	}
	return out
}

func mustEventsBetween(
	t *testing.T,
	h *testkit.Harness,
	project external.ProjectID,
	from, to time.Time,
	after *ledger.Cursor,
	limit int,
) ([]ledger.EventRecord, *ledger.Cursor) {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var records []ledger.EventRecord
	var next *ledger.Cursor
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var loadErr error
		records, next, loadErr = svc.EventsBetween(tx, project, from, to, after, limit)
		return loadErr
	})
	if err != nil {
		t.Fatalf("EventsBetween(%s, %s, after=%+v, limit=%d): %v", formatTime(from), formatTime(to), after, limit, err)
	}
	return records, next
}

func mustStatusAt(t *testing.T, h *testkit.Harness, project external.ProjectID, at time.Time) []ledger.ItemState {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var states []ledger.ItemState
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var loadErr error
		states, loadErr = svc.StatusAt(tx, project, at)
		return loadErr
	})
	if err != nil {
		t.Fatalf("StatusAt(%s): %v", formatTime(at), err)
	}
	return states
}

func mustItem(t *testing.T, h *testkit.Harness, id ledger.ItemID) ledger.Item {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var item ledger.Item
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var loadErr error
		item, loadErr = svc.Get(tx, id)
		return loadErr
	})
	if err != nil {
		t.Fatalf("Get(%d): %v", id, err)
	}
	return item
}

func mustItemEvents(t *testing.T, h *testkit.Harness, id ledger.ItemID) []ledger.EventRecord {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var events []ledger.EventRecord
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var loadErr error
		events, loadErr = svc.Events(tx, id)
		return loadErr
	})
	if err != nil {
		t.Fatalf("Events(%d): %v", id, err)
	}
	return events
}

func eventDisplayTime(record ledger.EventRecord) time.Time {
	if !record.OccurredAt.IsZero() {
		return record.OccurredAt.UTC()
	}
	return record.At.UTC()
}

func waitEndDisplay(w ledger.Wait) time.Time {
	if w.EndedAt.IsZero() {
		return time.Time{}
	}
	if !w.EndOccurredAt.IsZero() {
		return w.EndOccurredAt.UTC()
	}
	return w.EndedAt.UTC()
}

func waitStartDisplay(w ledger.Wait) time.Time {
	if !w.StartOccurredAt.IsZero() {
		return w.StartOccurredAt.UTC()
	}
	return w.StartedAt.UTC()
}

func formatEventRecords(records []ledger.EventRecord) string {
	parts := make([]string, 0, len(records))
	for _, rec := range records {
		parts = append(parts, fmt.Sprintf(
			"event %d (item %d, event %s, position %d, display %s)",
			rec.ID, rec.Item, rec.Event, rec.Position, formatTime(eventDisplayTime(rec)),
		))
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

func formatItemStates(states []ledger.ItemState) string {
	parts := make([]string, 0, len(states))
	for _, state := range states {
		parts = append(parts, fmt.Sprintf(
			"item %d (status %s, since %s, rework %t)",
			state.Item, state.Status, formatTime(state.Since), state.Rework,
		))
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

func formatItem(item ledger.Item) string {
	return fmt.Sprintf(
		"item %d (status %s / %s, status_at %s)",
		item.ID, item.Status, item.Status.Label(), formatTime(item.StatusAt),
	)
}

func formatWaits(waits []ledger.Wait) string {
	parts := make([]string, 0, len(waits))
	for _, w := range waits {
		endDisplay := "open"
		if !w.EndedAt.IsZero() {
			endDisplay = formatTime(waitEndDisplay(w))
		}
		parts = append(parts, fmt.Sprintf(
			"wait %d (kind %s, start display %s, end display %s, started_at %s, ended_at %s)",
			w.ID, w.Kind, formatTime(waitStartDisplay(w)), endDisplay,
			formatTime(w.StartedAt), formatTime(w.EndedAt),
		))
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

func formatPendings(pendings []ledger.Pending) string {
	parts := make([]string, 0, len(pendings))
	for _, p := range pendings {
		status := "open"
		if !p.ResolvedAt.IsZero() {
			status = "resolved_at " + formatTime(p.ResolvedAt)
		}
		parts = append(parts, fmt.Sprintf(
			"pending %d (status %s, raised_at %s)",
			p.ID, status, formatTime(p.RaisedAt),
		))
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

func waitIDs(waits []ledger.Wait) []ledger.WaitID {
	out := make([]ledger.WaitID, len(waits))
	for i, w := range waits {
		out[i] = w.ID
	}
	return out
}

func pendingIDs(pendings []ledger.Pending) []ledger.PendingID {
	out := make([]ledger.PendingID, len(pendings))
	for i, p := range pendings {
		out[i] = p.ID
	}
	return out
}

func eventIDs(records []ledger.EventRecord) []ledger.EventID {
	out := make([]ledger.EventID, len(records))
	for i, record := range records {
		out[i] = record.ID
	}
	return out
}

func findWait(waits []ledger.Wait, id ledger.WaitID) (ledger.Wait, bool) {
	for _, w := range waits {
		if w.ID == id {
			return w, true
		}
	}
	return ledger.Wait{}, false
}

func findPending(pendings []ledger.Pending, id ledger.PendingID) (ledger.Pending, bool) {
	for _, p := range pendings {
		if p.ID == id {
			return p, true
		}
	}
	return ledger.Pending{}, false
}

func requireSameWaitIDs(t *testing.T, waits []ledger.Wait, want []ledger.WaitID, context string) {
	t.Helper()
	if got := waitIDs(waits); !slices.Equal(got, want) {
		t.Fatalf("%s = %s; want wait IDs %v in that order", context, formatWaits(waits), want)
	}
}

func requireSamePendingIDs(t *testing.T, pendings []ledger.Pending, want []ledger.PendingID, context string) {
	t.Helper()
	if got := pendingIDs(pendings); !slices.Equal(got, want) {
		t.Fatalf("%s = %s; want pending IDs %v in that order", context, formatPendings(pendings), want)
	}
}
