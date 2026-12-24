package notify

import (
	"context"
	"strings"
	"testing"
	"time"

	mcpevents "github.com/vislake/speed/pkg/mcp/events"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func TestSubscriptionWrittenDeliveryOrder(t *testing.T) {
	t.Parallel()
	h := newSubscriptionHarness(t, nil)
	h.external.putProject(external.Project{ID: 42, Name: "acme/current"})
	base := h.clock.Now().UTC()
	created := base.Add(-2 * time.Minute)
	number := h.seedNotification(t, 42, created, 7)
	sub, tracked := h.open(t, 7, "key-7")
	defer sub.Close()
	if tracked.beforeWriteTx != nil {
		t.Fatal("tracked subscription beforeWriteTx = non-nil in production path")
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	tracked.beforeWriteTx = func() {
		close(entered)
		<-release
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sub.Written(t.Context(), []mcpevents.Event{subscriptionEvent(number, created)})
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("Written did not reach the beforeWriteTx seam")
	}

	union := h.mod.sessionWritten(7, base)
	entry, ok := union[number]
	if !ok {
		t.Fatalf("union before write transaction = %+v, want number %d recorded", union, number)
	}
	if !entry.WrittenAt.Equal(base) || !entry.CreatedAt.Equal(created.UTC()) {
		t.Errorf("written entry before write transaction = %+v, want WrittenAt %v CreatedAt %v",
			entry, base, created.UTC())
	}
	if got := recipientDeliveredAt(t, h.db, 7, number); got != nil {
		t.Errorf("delivered_at before write transaction = %v, want NULL", got)
	}
	if calls := h.recorder.snapshot(); len(calls) != 0 {
		t.Errorf("metric calls before write transaction = %d, want 0", len(calls))
	}

	close(release)
	released = true
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Written did not finish after releasing the seam")
	}

	if got := recipientDeliveredAt(t, h.db, 7, number); got == nil || !got.Equal(base) {
		t.Errorf("delivered_at after write transaction = %v, want %v", got, base)
	}
	calls := h.recorder.snapshot()
	if len(calls) != 1 {
		t.Fatalf("recorded metric calls = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.name != deliveryMetricName {
		t.Errorf("metric name = %q, want %q", call.name, deliveryMetricName)
	}
	if call.labels["project"] != "acme/current" {
		t.Errorf("project label = %q, want acme/current", call.labels["project"])
	}
	if call.labels["channel"] != deliveryChannelSubscription {
		t.Errorf("channel label = %q, want %q", call.labels["channel"], deliveryChannelSubscription)
	}
	if len(call.labels) != 2 {
		t.Errorf("labels = %v, want exactly project and channel", call.labels)
	}
	if want := base.Sub(created).Seconds(); call.seconds != want {
		t.Errorf("metric seconds = %v, want %v", call.seconds, want)
	}
}

func TestSubscriptionWrittenFailureKeepsRecord(t *testing.T) {
	t.Parallel()
	fault := dbtest.NewWriteFault()
	h := newSubscriptionHarness(t, fault)
	h.external.putProject(external.Project{ID: 42, Name: "acme/current"})
	base := h.clock.Now().UTC()
	created := base.Add(-time.Minute)
	number := h.seedNotification(t, 42, created, 7)
	sub, tracked := h.open(t, 7, "key-7")
	defer sub.Close()

	fault.Arm(1)
	sub.Written(t.Context(), []mcpevents.Event{subscriptionEvent(number, created)})
	if !fault.Fired() {
		t.Fatal("write fault did not fire")
	}

	records := h.mod.writtenRecords(h.state(t, 7), tracked)
	entry, ok := records[number]
	if !ok {
		t.Fatalf("written records after failed transaction = %+v, want number %d retained", records, number)
	}
	if !entry.WrittenAt.Equal(base) || !entry.CreatedAt.Equal(created.UTC()) {
		t.Errorf("retained written entry = %+v, want WrittenAt %v CreatedAt %v",
			entry, base, created.UTC())
	}
	if union := h.mod.sessionWritten(7, base); len(union) != 1 {
		t.Errorf("union after failed transaction = %+v, want retained number %d", union, number)
	}
	if got := recipientDeliveredAt(t, h.db, 7, number); got != nil {
		t.Errorf("delivered_at after failed transaction = %v, want NULL", got)
	}
	if calls := h.recorder.snapshot(); len(calls) != 0 {
		t.Errorf("recorded metric calls after failed transaction = %d, want 0", len(calls))
	}
	logs := h.logs.String()
	for _, want := range []string{
		"level=WARN",
		"write subscription delivery failed",
		"session_id=7",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs = %q, want %q", logs, want)
		}
	}
}

func TestSubscriptionWrittenLateAfterOpenContext(t *testing.T) {
	t.Parallel()
	h := newSubscriptionHarness(t, nil)
	h.external.putProject(external.Project{ID: 42, Name: "acme/current"})
	base := h.clock.Now().UTC()
	created := base.Add(-30 * time.Second)
	number := h.seedNotification(t, 42, created, 7)

	openCtx, cancelOpen := context.WithCancel(t.Context())
	sub, tracked := h.openOnContext(t, openCtx, 7, "key-7")
	defer sub.Close()
	cancelOpen()
	if openCtx.Err() == nil {
		t.Fatal("open context did not end after cancel")
	}
	st := h.state(t, 7)
	if got := subscriptionTableLen(h.mod, 7); got != 1 {
		t.Fatalf("table length after open context ended = %d, want 1", got)
	}
	if got := h.mod.countOpenSubscriptions(7); got != 1 {
		t.Fatalf("open count after open context ended = %d, want 1", got)
	}

	sub.Written(t.Context(), []mcpevents.Event{subscriptionEvent(number, created)})

	records := h.mod.writtenRecords(st, tracked)
	entry, ok := records[number]
	if !ok {
		t.Fatalf("written records after late Written = %+v, want number %d", records, number)
	}
	if !entry.WrittenAt.Equal(base) || !entry.CreatedAt.Equal(created.UTC()) {
		t.Errorf("late written entry = %+v, want WrittenAt %v CreatedAt %v",
			entry, base, created.UTC())
	}
	if union := h.mod.sessionWritten(7, base); len(union) != 1 {
		t.Errorf("union after late Written = %+v, want number %d", union, number)
	}
	if got := recipientDeliveredAt(t, h.db, 7, number); got == nil || !got.Equal(base) {
		t.Errorf("delivered_at after late Written = %v, want %v", got, base)
	}
	calls := h.recorder.snapshot()
	if len(calls) != 1 {
		t.Fatalf("recorded metric calls after late Written = %d, want 1", len(calls))
	}
	if calls[0].labels["project"] != "acme/current" || calls[0].labels["channel"] != deliveryChannelSubscription {
		t.Errorf("metric labels = %v, want project acme/current and channel subscription", calls[0].labels)
	}
	if want := base.Sub(created).Seconds(); calls[0].seconds != want {
		t.Errorf("metric seconds = %v, want %v", calls[0].seconds, want)
	}
}

func TestSubscriptionWrittenAfterCloseInvalid(t *testing.T) {
	t.Parallel()
	h := newSubscriptionHarness(t, nil)
	h.external.putProject(external.Project{ID: 42, Name: "acme/current"})
	base := h.clock.Now().UTC()
	created := base.Add(-30 * time.Second)
	number := h.seedNotification(t, 42, created, 7)
	sub, tracked := h.open(t, 7, "key-7")
	sub.Close()

	ev := subscriptionEvent(number, created)
	sub.Written(t.Context(), []mcpevents.Event{ev})

	st := h.state(t, 7)
	if records := h.mod.writtenRecords(st, tracked); len(records) != 0 {
		t.Errorf("written records after Close = %+v, want empty", records)
	}
	if union := h.mod.sessionWritten(7, base); len(union) != 0 {
		t.Errorf("union after Close = %+v, want empty", union)
	}
	if got := recipientDeliveredAt(t, h.db, 7, number); got != nil {
		t.Errorf("delivered_at after Written following Close = %v, want NULL", got)
	}
	if calls := h.recorder.snapshot(); len(calls) != 0 {
		t.Errorf("recorded metric calls after Written following Close = %d, want 0", len(calls))
	}
	logs := h.logs.String()
	for _, want := range []string{
		"level=WARN",
		"ignored after close",
		"event_id=" + ev.ID,
		"cursor=" + ev.Cursor,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs = %q, want %q", logs, want)
		}
	}
}

func TestSubscriptionWrittenNoDuplicateSample(t *testing.T) {
	t.Parallel()
	h := newSubscriptionHarness(t, nil)
	h.external.putProject(external.Project{ID: 42, Name: "acme/current"})
	base := h.clock.Now().UTC()
	created1 := base.Add(-30 * time.Second)
	created2 := base.Add(-10 * time.Second)
	created3 := base.Add(-20 * time.Second)
	created4 := base.Add(-5 * time.Second)
	number1 := h.seedNotification(t, 42, created1, 7)
	number2 := h.seedNotification(t, 42, created2, 7)
	number3 := h.seedNotification(t, 0, created3, 7)
	number4 := h.seedNotification(t, 42, created4, 8)
	previous := base.Add(-time.Hour)
	setRecipientDeliveredAt(t, h.db, 7, number2, previous)

	sub, tracked := h.open(t, 7, "key-7")
	defer sub.Close()
	st := h.state(t, 7)
	page := []mcpevents.Event{
		subscriptionEvent(number1, created1),
		subscriptionEvent(number1, created1),
		subscriptionEvent(number2, created2),
		subscriptionEvent(number3, created3),
		subscriptionEvent(number4, created4),
	}
	sub.Written(t.Context(), page)

	if got := recipientDeliveredAt(t, h.db, 7, number1); got == nil || !got.Equal(base) {
		t.Errorf("number 1 delivered_at = %v, want %v", got, base)
	}
	if got := recipientDeliveredAt(t, h.db, 7, number2); got == nil || !got.Equal(previous) {
		t.Errorf("already delivered number 2 delivered_at = %v, want unchanged %v", got, previous)
	}
	if got := recipientDeliveredAt(t, h.db, 7, number3); got == nil || !got.Equal(base) {
		t.Errorf("project 0 number 3 delivered_at = %v, want %v", got, base)
	}
	if got := recipientDeliveredAt(t, h.db, 8, number4); got != nil {
		t.Errorf("other session number 4 delivered_at = %v, want NULL", got)
	}

	calls := h.recorder.snapshot()
	if len(calls) != 1 {
		t.Fatalf("recorded metric calls = %d, want 1 for the single first-delivered project row", len(calls))
	}
	call := calls[0]
	if call.name != deliveryMetricName {
		t.Errorf("metric name = %q, want %q", call.name, deliveryMetricName)
	}
	if call.labels["project"] != "acme/current" || call.labels["channel"] != deliveryChannelSubscription || len(call.labels) != 2 {
		t.Errorf("metric labels = %v, want project acme/current and channel subscription only", call.labels)
	}
	if want := base.Sub(created1).Seconds(); call.seconds != want {
		t.Errorf("metric seconds = %v, want %v", call.seconds, want)
	}
	if got := h.external.getCount(); got != 1 {
		t.Errorf("external.Get calls = %d, want 1 for the deduplicated project", got)
	}

	records := h.mod.writtenRecords(st, tracked)
	if len(records) != 4 {
		t.Fatalf("written records = %+v, want all 4 unique numbers", records)
	}
	for number, createdAt := range map[int64]time.Time{
		number1: created1,
		number2: created2,
		number3: created3,
		number4: created4,
	} {
		entry, ok := records[number]
		if !ok {
			t.Errorf("written records missing number %d", number)
			continue
		}
		if !entry.WrittenAt.Equal(base) || !entry.CreatedAt.Equal(createdAt.UTC()) {
			t.Errorf("written entry for number %d = %+v, want WrittenAt %v CreatedAt %v",
				number, entry, base, createdAt.UTC())
		}
	}
	if union := h.mod.sessionWritten(7, base); len(union) != 4 {
		t.Errorf("union after first page = %+v, want 4 numbers", union)
	}

	h.clock.Advance(time.Minute)
	repeatedAt := h.clock.Now().UTC()
	sub.Written(t.Context(), []mcpevents.Event{
		subscriptionEvent(number1, created1),
		subscriptionEvent(number3, created3),
	})
	if got := recipientDeliveredAt(t, h.db, 7, number1); got == nil || !got.Equal(base) {
		t.Errorf("repeated number 1 delivered_at = %v, want unchanged %v", got, base)
	}
	if got := recipientDeliveredAt(t, h.db, 7, number3); got == nil || !got.Equal(base) {
		t.Errorf("repeated number 3 delivered_at = %v, want unchanged %v", got, base)
	}
	if got := h.recorder.snapshot(); len(got) != 1 {
		t.Errorf("recorded metric calls after repeated Written = %d, want still 1", len(got))
	}
	if union := h.mod.sessionWritten(7, repeatedAt); len(union) != 4 {
		t.Errorf("union after repeated Written = %+v, want 4 numbers", union)
	}

	created5 := repeatedAt.Add(-5 * time.Second)
	number5 := h.seedNotification(t, 42, created5, 7)
	h.takeover.closeChannel(t, 0)
	waitForDisplacedClosed(t, st, tracked)
	if got := h.mod.countOpenSubscriptions(7); got != 0 {
		t.Fatalf("open count after takeover = %d, want 0", got)
	}
	sub.Written(t.Context(), []mcpevents.Event{subscriptionEvent(number5, created5)})

	if got := recipientDeliveredAt(t, h.db, 7, number5); got == nil || !got.Equal(repeatedAt) {
		t.Errorf("displaced subscription number 5 delivered_at = %v, want %v", got, repeatedAt)
	}
	records = h.mod.writtenRecords(st, tracked)
	entry5, ok := records[number5]
	if !ok {
		t.Fatalf("displaced subscription written records = %+v, want number %d", records, number5)
	}
	if !entry5.WrittenAt.Equal(repeatedAt) || !entry5.CreatedAt.Equal(created5.UTC()) {
		t.Errorf("displaced written entry = %+v, want WrittenAt %v CreatedAt %v",
			entry5, repeatedAt, created5.UTC())
	}
	if union := h.mod.sessionWritten(7, repeatedAt); len(union) != 0 {
		t.Errorf("union with displaced subscription = %+v, want empty", union)
	}
	calls = h.recorder.snapshot()
	if len(calls) != 2 {
		t.Fatalf("recorded metric calls after displaced Written = %d, want 2", len(calls))
	}
	displacedCall := calls[1]
	if displacedCall.name != deliveryMetricName ||
		displacedCall.labels["project"] != "acme/current" ||
		displacedCall.labels["channel"] != deliveryChannelSubscription ||
		len(displacedCall.labels) != 2 {
		t.Errorf("displaced metric call = %+v, want subscription/acme/current", displacedCall)
	}
	if want := repeatedAt.Sub(created5).Seconds(); displacedCall.seconds != want {
		t.Errorf("displaced metric seconds = %v, want %v", displacedCall.seconds, want)
	}
}
