package notices

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/mcp/eventsclient"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	subscriptionReadTimeout    = 10 * time.Second
	subscriptionCollectTimeout = subscriptionReadTimeout + 5*time.Second
	subscriptionContextTimeout = subscriptionCollectTimeout + subscriptionReadTimeout
	subscriptionNoEventWait    = 400 * time.Millisecond
	subscriptionShortWait      = 250 * time.Millisecond
	subscriptionStreamName     = "notify.notifications"
	subscriptionEventName      = "notify.event"
	subscriptionDetailsOmit    = "details_omitted"
	subscriptionPayloadLimit   = 16384
	subscriptionRecordTimeout  = 5 * time.Second
)

type directNotice struct {
	Project    string
	Item       ledger.ItemID
	Event      string
	Text       string
	Recipients []string
	Anomalies  []int64
	At         time.Time
}

// publishDirect saves a notification through notify.Service.Publish in its own
// write transaction. Recipients are session names resolved with session.ByName.
func publishDirect(t *testing.T, h *testkit.Harness, in directNotice) int64 {
	t.Helper()
	svc := testkit.Resolve[notify.Service](h)
	sessions := testkit.Resolve[session.Service](h)
	ext := testkit.Resolve[external.Service](h)
	db := l2StreamServiceDB(t, h)

	var (
		projectID external.ProjectID
		ids       = make([]session.SessionID, 0, len(in.Recipients))
	)
	err := dbtx.Read(context.Background(), db, func(tx *gorm.DB) error {
		if in.Project != "" {
			project, findErr := ext.Find(tx, in.Project)
			if findErr != nil {
				return findErr
			}
			projectID = project.ID
		}
		for _, name := range in.Recipients {
			s, byNameErr := sessions.ByName(tx, name)
			if byNameErr != nil {
				return byNameErr
			}
			ids = append(ids, s.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("resolve direct notice recipients/project: %v", err)
	}

	var data json.RawMessage
	if in.Event == notify.EventAnomaly {
		if len(in.Anomalies) == 0 {
			t.Fatal("publishDirect anomaly notice requires at least one anomaly id")
		}
		encoded, marshalErr := json.Marshal(struct {
			Anomalies []int64 `json:"anomalies"`
		}{Anomalies: in.Anomalies})
		if marshalErr != nil {
			t.Fatalf("encode anomaly notice data: %v", marshalErr)
		}
		data = encoded
	}

	var number int64
	err = dbtx.Write(context.Background(), db, func(tx *gorm.DB) error {
		var publishErr error
		number, publishErr = svc.Publish(tx, notify.Notice{
			Project:    projectID,
			Item:       in.Item,
			Event:      in.Event,
			Text:       in.Text,
			Data:       data,
			Recipients: ids,
			At:         in.At,
		})
		return publishErr
	})
	if err != nil {
		t.Fatalf("publishDirect Publish: %v", err)
	}
	if number <= 0 {
		t.Fatalf("publishDirect Publish returned number %d, want positive", number)
	}
	return number
}

type testAnomalyStates struct {
	mu     sync.Mutex
	closed []int64
	err    error
}

func (f *testAnomalyStates) Closed(_ *gorm.DB, ids []int64) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := make([]int64, 0)
	for _, id := range ids {
		if slices.Contains(f.closed, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (f *testAnomalyStates) setError(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func setAnomalyStates(h *testkit.Harness, states notify.AnomalyStates) {
	testkit.Resolve[notify.Service](h).SetAnomalyStates(states)
}

// subscribe opens one notify.event subscription with a bounded context and
// closes it at test cleanup. The returned cancel closes the subscription and
// ends its context.
func subscribe(t *testing.T, s *testkit.FakeSession, req eventsclient.StreamRequest) (*eventsclient.Subscription, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), subscriptionContextTimeout)
	sub, err := s.Subscribe(ctx, req)
	if err != nil {
		cancel()
		t.Fatalf("Subscribe(%+v): %v", req, err)
	}
	var once sync.Once
	stop := context.CancelFunc(func() {
		once.Do(func() {
			_ = sub.Close()
			cancel()
		})
	})
	t.Cleanup(func() { stop() })
	return sub, stop
}

type subscriptionFrameResult struct {
	frame eventsclient.Frame
	err   error
}

// subscriptionReader reads frames from one subscription in its own goroutine so
// tests can wait with bounded timeouts.
type subscriptionReader struct {
	t      *testing.T
	frames chan subscriptionFrameResult
	done   chan struct{}
	stop   func()
}

func newSubscriptionReader(t *testing.T, sub *eventsclient.Subscription) *subscriptionReader {
	t.Helper()
	r := &subscriptionReader{
		t:      t,
		frames: make(chan subscriptionFrameResult, 64),
		done:   make(chan struct{}),
	}
	var stopOnce sync.Once
	r.stop = func() { stopOnce.Do(func() { close(r.done) }) }
	t.Cleanup(r.stop)
	go func() {
		defer close(r.frames)
		push := func(res subscriptionFrameResult) bool {
			select {
			case r.frames <- res:
				return true
			case <-r.done:
				return false
			}
		}
		for {
			frame, err := sub.Next()
			if err != nil {
				_ = push(subscriptionFrameResult{err: err})
				return
			}
			if !push(subscriptionFrameResult{frame: frame}) {
				return
			}
		}
	}()
	return r
}

func (r *subscriptionReader) nextWithin(timeout time.Duration) (eventsclient.Frame, bool, error) {
	if timeout < 0 {
		timeout = 0
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res, ok := <-r.frames:
		if !ok {
			return nil, false, io.EOF
		}
		if res.err != nil {
			return nil, false, res.err
		}
		return res.frame, true, nil
	case <-timer.C:
		return nil, false, nil
	}
}

func (r *subscriptionReader) requireActive(t *testing.T, timeout time.Duration) eventsclient.Active {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		frame, arrived, err := r.nextWithin(time.Until(deadline))
		if err != nil {
			t.Fatalf("reading frames while waiting for Active: %v", err)
		}
		if !arrived {
			t.Fatalf("timed out after %s waiting for Active", timeout)
		}
		switch f := frame.(type) {
		case eventsclient.Active:
			return f
		case eventsclient.Heartbeat:
			continue
		case eventsclient.Event:
			t.Fatalf("received Event %q before Active", f.ID)
		case eventsclient.StreamError:
			t.Fatalf("received StreamError %+v before Active", f)
		case eventsclient.Terminated:
			t.Fatalf("subscription terminated %+v before Active", f)
		case eventsclient.Final:
			t.Fatalf("subscription ended %+v before Active", f)
		default:
			t.Fatalf("unexpected frame %T before Active", frame)
		}
	}
}

func (r *subscriptionReader) awaitEvent(t *testing.T, timeout time.Duration) eventsclient.Event {
	t.Helper()
	return r.awaitEventBefore(t, time.Now().Add(timeout))
}

func (r *subscriptionReader) awaitEventBefore(t *testing.T, deadline time.Time) eventsclient.Event {
	t.Helper()
	for {
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out at %s waiting for Event", deadline.Format(time.RFC3339Nano))
		}
		frame, arrived, err := r.nextWithin(time.Until(deadline))
		if err != nil {
			t.Fatalf("reading frames while waiting for Event: %v", err)
		}
		if !arrived {
			t.Fatalf("timed out at %s waiting for Event", deadline.Format(time.RFC3339Nano))
		}
		switch f := frame.(type) {
		case eventsclient.Event:
			return f
		case eventsclient.Heartbeat:
			continue
		case eventsclient.Active:
			continue
		case eventsclient.StreamError:
			t.Fatalf("received StreamError while waiting for Event: %+v", f)
		case eventsclient.Terminated:
			t.Fatalf("subscription terminated while waiting for Event: %+v", f)
		case eventsclient.Final:
			t.Fatalf("subscription ended %+v while waiting for Event", f)
		default:
			t.Fatalf("unexpected frame %T while waiting for Event", frame)
		}
	}
}

func (r *subscriptionReader) collectEvents(t *testing.T, count int, timeout time.Duration) []eventsclient.Event {
	t.Helper()
	deadline := time.Now().Add(timeout)
	out := make([]eventsclient.Event, 0, count)
	for len(out) < count {
		out = append(out, r.awaitEventBefore(t, deadline))
	}
	return out
}

func (r *subscriptionReader) awaitStreamError(t *testing.T, timeout time.Duration) eventsclient.StreamError {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out after %s waiting for StreamError", timeout)
		}
		frame, arrived, err := r.nextWithin(time.Until(deadline))
		if err != nil {
			t.Fatalf("reading frames while waiting for StreamError: %v", err)
		}
		if !arrived {
			t.Fatalf("timed out after %s waiting for StreamError", timeout)
		}
		switch f := frame.(type) {
		case eventsclient.StreamError:
			return f
		case eventsclient.Heartbeat:
			continue
		case eventsclient.Active:
			continue
		case eventsclient.Event:
			t.Fatalf("received Event %q while waiting for StreamError", f.ID)
		case eventsclient.Terminated:
			t.Fatalf("subscription terminated while waiting for StreamError: %+v", f)
		case eventsclient.Final:
			t.Fatalf("subscription ended while waiting for StreamError: %+v", f)
		default:
			t.Fatalf("unexpected frame %T while waiting for StreamError", frame)
		}
	}
}

type subscriptionObservation struct {
	events       []eventsclient.Event
	active       []eventsclient.Active
	heartbeats   int
	streamErrors []eventsclient.StreamError
	terminated   *eventsclient.Terminated
	final        *eventsclient.Final
	ended        error
}

// observe collects every non-heartbeat frame arriving within timeout and
// returns what arrived when the timeout expires or the stream ends.
func (r *subscriptionReader) observe(t *testing.T, timeout time.Duration) subscriptionObservation {
	t.Helper()
	var obs subscriptionObservation
	deadline := time.Now().Add(timeout)
	for {
		if !time.Now().Before(deadline) {
			return obs
		}
		frame, arrived, err := r.nextWithin(time.Until(deadline))
		if err != nil {
			obs.ended = err
			return obs
		}
		if !arrived {
			return obs
		}
		switch f := frame.(type) {
		case eventsclient.Event:
			obs.events = append(obs.events, f)
		case eventsclient.Active:
			obs.active = append(obs.active, f)
		case eventsclient.Heartbeat:
			obs.heartbeats++
		case eventsclient.StreamError:
			obs.streamErrors = append(obs.streamErrors, f)
		case eventsclient.Terminated:
			terminated := f
			obs.terminated = &terminated
			return obs
		case eventsclient.Final:
			final := f
			obs.final = &final
			return obs
		default:
			t.Fatalf("unexpected frame %T", frame)
		}
	}
}

func requireNoEvents(t *testing.T, what string, obs subscriptionObservation) {
	t.Helper()
	if len(obs.events) != 0 {
		ids := make([]string, 0, len(obs.events))
		for _, event := range obs.events {
			ids = append(ids, event.ID)
		}
		t.Fatalf("%s: received unexpected events %v", what, ids)
	}
}

type eventNoticeWire struct {
	noticeWire
	DetailsOmitted bool `json:"details_omitted"`
}

func eventFields(t *testing.T, event eventsclient.Event) map[string]json.RawMessage {
	t.Helper()
	if event.Name != subscriptionEventName {
		t.Fatalf("event name = %q, want %q", event.Name, subscriptionEventName)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(event.Data, &fields); err != nil {
		t.Fatalf("decoding event data %s: %v", event.Data, err)
	}
	return fields
}

func decodeEventNotice(t *testing.T, event eventsclient.Event) eventNoticeWire {
	t.Helper()
	if event.Name != subscriptionEventName {
		t.Fatalf("event name = %q, want %q", event.Name, subscriptionEventName)
	}
	var out eventNoticeWire
	decodeStrict(t, event.Data, &out)
	return out
}

func decodeEventNumber(t *testing.T, event eventsclient.Event) int64 {
	t.Helper()
	out := decodeEventNotice(t, event)
	if out.Number <= 0 {
		t.Fatalf("event %q payload number = %d, want positive; data %s", event.ID, out.Number, event.Data)
	}
	return out.Number
}

func requireNoDetailsOmitted(t *testing.T, fields map[string]json.RawMessage) {
	t.Helper()
	if raw, ok := fields[subscriptionDetailsOmit]; ok {
		t.Fatalf("payload unexpectedly carries %s: %s", subscriptionDetailsOmit, raw)
	}
}

func requireDetailsOmitted(t *testing.T, fields map[string]json.RawMessage) {
	t.Helper()
	raw, ok := fields[subscriptionDetailsOmit]
	if !ok {
		t.Fatalf("payload lacks %s", subscriptionDetailsOmit)
	}
	var omitted bool
	if err := json.Unmarshal(raw, &omitted); err != nil || !omitted {
		t.Fatalf("payload %s = %s, want true", subscriptionDetailsOmit, raw)
	}
}

func decodeJSONValue(t *testing.T, raw []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decoding JSON %s: %v", raw, err)
	}
	return value
}

// requireEventMatchesNotification checks that event.Data and the raw
// notify.events notification object carry exactly the same fields and values.
func requireEventMatchesNotification(t *testing.T, event eventsclient.Event, notification map[string]json.RawMessage) {
	t.Helper()
	fields := eventFields(t, event)
	requireNoDetailsOmitted(t, fields)
	if _, ok := notification[subscriptionDetailsOmit]; ok {
		t.Fatalf("notify.events object unexpectedly carries %s", subscriptionDetailsOmit)
	}
	if len(fields) != len(notification) {
		t.Fatalf("event payload has %d fields %v, notify.events object has %d fields %v",
			len(fields), rawKeys(fields), len(notification), rawKeys(notification))
	}
	for key, gotRaw := range fields {
		wantRaw, ok := notification[key]
		if !ok {
			t.Fatalf("event payload field %q is absent from notify.events object keys %v", key, rawKeys(notification))
		}
		got := decodeJSONValue(t, gotRaw)
		want := decodeJSONValue(t, wantRaw)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("event payload field %q = %s, notify.events field = %s", key, gotRaw, wantRaw)
		}
	}
}

func notifyStreamRequest(cursor *string) eventsclient.StreamRequest {
	return eventsclient.StreamRequest{Name: subscriptionEventName, Cursor: cursor}
}

func cursorString(cursor string) *string {
	return &cursor
}

func requireEventCursor(t *testing.T, event eventsclient.Event, wantCursor string) {
	t.Helper()
	if event.Cursor != wantCursor {
		t.Fatalf("event cursor = %q, want %q; event %+v", event.Cursor, wantCursor, event)
	}
}

func requireEventNumberSequence(t *testing.T, events []eventsclient.Event, first int64) []int64 {
	t.Helper()
	numbers := make([]int64, 0, len(events))
	for i, event := range events {
		number := decodeEventNumber(t, event)
		want := first + int64(i)
		if number != want {
			t.Fatalf("event %d payload number = %d, want %d; event %+v", i, number, want, event)
		}
		requireEventCursor(t, event, fmt.Sprintf("%d", want))
		numbers = append(numbers, number)
	}
	return numbers
}

var errTestAnomalyStates = errors.New("test anomaly states closed failure")

func requireNoDBConditionErrors(t *testing.T, obs subscriptionObservation) {
	t.Helper()
	if len(obs.streamErrors) != 0 {
		t.Fatalf("unexpected StreamError frames: %+v", obs.streamErrors)
	}
	if obs.terminated != nil {
		t.Fatalf("unexpected Terminated frame: %+v", *obs.terminated)
	}
	if obs.final != nil {
		t.Fatalf("unexpected Final frame: %+v", *obs.final)
	}
	if obs.ended != nil {
		t.Fatalf("subscription ended unexpectedly: %v", obs.ended)
	}
}

func (r *subscriptionReader) awaitTerminated(t *testing.T, timeout time.Duration) eventsclient.Terminated {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out at %s waiting for Terminated", deadline.Format(time.RFC3339Nano))
		}
		frame, arrived, err := r.nextWithin(time.Until(deadline))
		if err != nil {
			t.Fatalf("reading frames while waiting for Terminated: %v", err)
		}
		if !arrived {
			t.Fatalf("timed out at %s waiting for Terminated", deadline.Format(time.RFC3339Nano))
		}
		switch f := frame.(type) {
		case eventsclient.Terminated:
			return f
		case eventsclient.Heartbeat:
			continue
		case eventsclient.Active:
			continue
		case eventsclient.Event:
			t.Fatalf("received Event %q while waiting for Terminated", f.ID)
		case eventsclient.StreamError:
			t.Fatalf("received StreamError while waiting for Terminated: %+v", f)
		case eventsclient.Final:
			t.Fatalf("subscription ended %+v while waiting for Terminated", f)
		default:
			t.Fatalf("unexpected frame %T while waiting for Terminated", frame)
		}
	}
}

func requireTakenOverTerminated(t *testing.T, terminated eventsclient.Terminated) {
	t.Helper()
	if terminated.Code != eventsclient.CodeForbidden {
		t.Fatalf("Terminated code = %d, want %d (-32024); message %q data %s",
			terminated.Code, eventsclient.CodeForbidden, terminated.Message, terminated.Data)
	}
	if len(terminated.Data) == 0 {
		t.Fatal("Terminated has no data")
	}
	var data struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(terminated.Data, &data); err != nil {
		t.Fatalf("decoding Terminated data %s: %v", terminated.Data, err)
	}
	if data.Reason != "urn:devflow:taken-over" {
		t.Fatalf("Terminated data reason = %q, want urn:devflow:taken-over; data %s", data.Reason, terminated.Data)
	}
}

func requireTakenOverSubscriptionOpen(t *testing.T, s *testkit.FakeSession) *eventsclient.RPCError {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), subscriptionReadTimeout)
	defer cancel()
	sub, err := s.Subscribe(ctx, notifyStreamRequest(cursorString("0")))
	if sub != nil {
		_ = sub.Close()
		t.Fatalf("Subscribe on taken-over key returned non-nil subscription with error %v", err)
	}
	var rpcErr *eventsclient.RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("Subscribe on taken-over key error = %T %v, want *eventsclient.RPCError", err, err)
	}
	var httpErr *eventsclient.HTTPError
	if errors.As(err, &httpErr) {
		t.Fatalf("Subscribe on taken-over key error = %T, want only *eventsclient.RPCError", err)
	}
	if rpcErr.Code != eventsclient.CodeForbidden {
		t.Fatalf("Subscribe on taken-over key code = %d, want %d (-32024); error %v",
			rpcErr.Code, eventsclient.CodeForbidden, rpcErr)
	}
	if len(rpcErr.Data) == 0 {
		t.Fatal("Subscribe on taken-over key error has no data")
	}
	var data struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(rpcErr.Data, &data); err != nil {
		t.Fatalf("decoding taken-over RPCError data %s: %v", rpcErr.Data, err)
	}
	if data.Reason != "urn:devflow:taken-over" {
		t.Fatalf("Subscribe on taken-over key reason = %q, want urn:devflow:taken-over; data %s",
			data.Reason, rpcErr.Data)
	}
	return rpcErr
}

func latestNotificationNumber(t *testing.T, h *testkit.Harness) int64 {
	t.Helper()
	var rows []struct {
		Number int64 `gorm:"column:number"`
	}
	if err := h.DB().Raw(`SELECT number FROM notifications ORDER BY number DESC LIMIT 1`).Scan(&rows).Error; err != nil {
		t.Fatalf("reading latest notification number: %v", err)
	}
	if len(rows) != 1 || rows[0].Number <= 0 {
		t.Fatalf("latest notification rows = %+v, want one positive number", rows)
	}
	return rows[0].Number
}

func waitNotificationDeliveredAt(t *testing.T, h *testkit.Harness, recipient string, number int64) *time.Time {
	t.Helper()
	h.WaitFor(fmt.Sprintf("delivered_at for notification %d", number), func() bool {
		return notificationDeliveredAt(t, h, recipient, number) != nil
	})
	delivered := notificationDeliveredAt(t, h, recipient, number)
	if delivered == nil {
		t.Fatalf("delivered_at for notification %d = NULL, want a time", number)
	}
	return delivered
}

type recordedMetricCall struct {
	name    string
	labels  metrics.Labels
	seconds float64
}

type subscriptionMetricRecorder struct {
	mu      sync.Mutex
	samples []recordedMetricCall
}

func (r *subscriptionMetricRecorder) RecordHistogram(name string, labels metrics.Labels, seconds float64) {
	cloned := make(metrics.Labels, len(labels))
	for key, value := range labels {
		cloned[key] = value
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.samples = append(r.samples, recordedMetricCall{name: name, labels: cloned, seconds: seconds})
}

func (r *subscriptionMetricRecorder) snapshot() []recordedMetricCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.samples)
}

func (r *subscriptionMetricRecorder) deliverySamples() []recordedMetricCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]recordedMetricCall, 0)
	for _, sample := range r.samples {
		if sample.name == deliveryMetricsName {
			out = append(out, sample)
		}
	}
	return out
}

func deliverySamplesByChannel(samples []recordedMetricCall, channel string) []recordedMetricCall {
	out := make([]recordedMetricCall, 0)
	for _, sample := range samples {
		if sample.name == deliveryMetricsName && sample.labels["channel"] == channel {
			out = append(out, sample)
		}
	}
	return out
}

func waitDeliverySampleCount(t *testing.T, h *testkit.Harness, recorder *subscriptionMetricRecorder,
	channel string, want int,
) []recordedMetricCall {
	t.Helper()
	h.WaitFor(fmt.Sprintf("%d delivery samples on channel %q", want, channel), func() bool {
		return len(deliverySamplesByChannel(recorder.snapshot(), channel)) == want
	})
	got := deliverySamplesByChannel(recorder.snapshot(), channel)
	if len(got) != want {
		t.Fatalf("delivery samples on channel %q = %d, want %d: %+v", channel, len(got), want, got)
	}
	return got
}

func requireDeliveryMetricLabels(t *testing.T, call recordedMetricCall, project, channel string) {
	t.Helper()
	if call.name != deliveryMetricsName {
		t.Fatalf("metric name = %q, want %q", call.name, deliveryMetricsName)
	}
	want := map[string]string{"project": project, "channel": channel}
	if !reflect.DeepEqual(call.labels, want) {
		t.Fatalf("metric labels = %v, want %v", call.labels, want)
	}
}

func waitForServiceLog(t *testing.T, h *testkit.Harness, what string, match func(level, msg string) bool) {
	t.Helper()
	deadline := time.Now().Add(subscriptionCollectTimeout)
	for {
		if serviceLogMatches(t, h, match) {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out after %s waiting for service log %s", subscriptionCollectTimeout, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func serviceLogMatches(t *testing.T, h *testkit.Harness, match func(level, msg string) bool) bool {
	t.Helper()
	for _, record := range readCompleteServiceLogRecords(t, h) {
		var level, msg string
		if raw, ok := record["level"]; ok {
			_ = json.Unmarshal(raw, &level)
		}
		if raw, ok := record["msg"]; ok {
			_ = json.Unmarshal(raw, &msg)
		}
		if match(level, msg) {
			return true
		}
	}
	return false
}

func serviceLogCount(t *testing.T, h *testkit.Harness, msgWant string) int {
	t.Helper()
	return serviceLogMatchCount(t, h, func(_, msg string) bool { return msg == msgWant })
}

func serviceLogMatchCount(t *testing.T, h *testkit.Harness, match func(level, msg string) bool) int {
	t.Helper()
	count := 0
	for _, record := range readCompleteServiceLogRecords(t, h) {
		var level, msg string
		if raw, ok := record["level"]; ok {
			_ = json.Unmarshal(raw, &level)
		}
		if raw, ok := record["msg"]; ok {
			_ = json.Unmarshal(raw, &msg)
		}
		if match(level, msg) {
			count++
		}
	}
	return count
}

func readCompleteServiceLogRecords(t *testing.T, h *testkit.Harness) []map[string]json.RawMessage {
	t.Helper()
	path := filepath.Join(h.DataDir(), "logs", "devflow.log")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("reading service log %s: %v", path, err)
	}
	text := string(data)
	lastNewline := strings.LastIndexByte(text, '\n')
	if lastNewline < 0 {
		return nil
	}
	text = text[:lastNewline]
	var records []map[string]json.RawMessage
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			continue
		}
		records = append(records, record)
	}
	return records
}

func waitForServiceLogCount(t *testing.T, h *testkit.Harness, what, msg string, want int) {
	t.Helper()
	deadline := time.Now().Add(subscriptionCollectTimeout)
	for {
		if serviceLogCount(t, h, msg) >= want {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out after %s waiting for %d service log %s", subscriptionCollectTimeout, want, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func stopSubscriptionAndWait(t *testing.T, h *testkit.Harness, stop context.CancelFunc) {
	t.Helper()
	const endedMessage = "mcp: an event subscription has ended"
	before := serviceLogCount(t, h, endedMessage)
	stop()
	waitForServiceLogCount(t, h, "ended subscriptions", endedMessage, before+1)
}

var errSubscriptionRecipientUpdateInjected = errors.New("testkit: injected notification_recipients update failure")

type noticesCallbackProcessor interface {
	Get(string) func(*gorm.DB)
	Replace(string, func(*gorm.DB)) error
}

// notificationRecipientFault fails UPDATE statements against
// notification_recipients while active, leaving all other statements alone.
type notificationRecipientFault struct {
	active atomic.Bool
	failed atomic.Int64
}

func (f *notificationRecipientFault) Plugin() speeddb.Plugin { return speeddb.Plugin{Plugin: f} }

func (f *notificationRecipientFault) Name() string {
	return "testkit:notification-recipient-update-fault"
}

func (f *notificationRecipientFault) SetActive(active bool) { f.active.Store(active) }

func (f *notificationRecipientFault) Failed() int64 { return f.failed.Load() }

func (f *notificationRecipientFault) Initialize(g *gorm.DB) error {
	registrations := []struct {
		name string
		proc noticesCallbackProcessor
	}{
		{"gorm:create", g.Callback().Create()},
		{"gorm:update", g.Callback().Update()},
		{"gorm:delete", g.Callback().Delete()},
		{"gorm:raw", g.Callback().Raw()},
		{"gorm:query", g.Callback().Query()},
		{"gorm:row", g.Callback().Row()},
	}
	for _, registration := range registrations {
		original := registration.proc.Get(registration.name)
		if original == nil {
			return fmt.Errorf("testkit: GORM callback %q not found", registration.name)
		}
		if err := registration.proc.Replace(registration.name, f.wrap(original)); err != nil {
			return err
		}
	}
	return nil
}

func (f *notificationRecipientFault) wrap(original func(*gorm.DB)) func(*gorm.DB) {
	return func(tx *gorm.DB) {
		if !f.active.Load() || tx.Error != nil || tx.DryRun || tx.Statement == nil || tx.Statement.ConnPool == nil {
			original(tx)
			return
		}
		inner := tx.Statement.ConnPool
		tx.Statement.ConnPool = &notificationRecipientFaultPool{inner: inner, fault: f}
		defer func() { tx.Statement.ConnPool = inner }()
		original(tx)
	}
}

func isNotificationRecipientUpdate(query string) bool {
	trimmed := strings.TrimSpace(query)
	upper := strings.ToUpper(trimmed)
	if !strings.HasPrefix(upper, "UPDATE") {
		return false
	}
	return strings.Contains(strings.ToLower(trimmed), "notification_recipients")
}

type notificationRecipientFaultPool struct {
	inner gorm.ConnPool
	fault *notificationRecipientFault
}

func (p *notificationRecipientFaultPool) check(query string) error {
	if p.fault.active.Load() && isNotificationRecipientUpdate(query) {
		p.fault.failed.Add(1)
		return errSubscriptionRecipientUpdateInjected
	}
	return nil
}

func (p *notificationRecipientFaultPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	if err := p.check(query); err != nil {
		return nil, err
	}
	return p.inner.PrepareContext(ctx, query)
}

func (p *notificationRecipientFaultPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := p.check(query); err != nil {
		return nil, err
	}
	return p.inner.ExecContext(ctx, query, args...)
}

func (p *notificationRecipientFaultPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := p.check(query); err != nil {
		return nil, err
	}
	return p.inner.QueryContext(ctx, query, args...)
}

func (p *notificationRecipientFaultPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if err := p.check(query); err != nil {
		return notificationRecipientFailingRow(err)
	}
	return p.inner.QueryRowContext(ctx, query, args...)
}

type notificationRecipientFailingConnector struct{ err error }

func (c notificationRecipientFailingConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, c.err
}

func (c notificationRecipientFailingConnector) Driver() driver.Driver {
	return notificationRecipientFailingDriver(c)
}

type notificationRecipientFailingDriver struct{ err error }

func (d notificationRecipientFailingDriver) Open(string) (driver.Conn, error) {
	return nil, d.err
}

var notificationRecipientFailingRows sync.Map

func notificationRecipientFailingRow(err error) *sql.Row {
	var db *sql.DB
	if cached, ok := notificationRecipientFailingRows.Load(err); ok {
		db = cached.(*sql.DB)
	} else {
		db = sql.OpenDB(notificationRecipientFailingConnector{err: err})
		notificationRecipientFailingRows.Store(err, db)
	}
	return db.QueryRowContext(context.Background(), "")
}
