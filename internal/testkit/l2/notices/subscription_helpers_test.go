package notices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/mcp/eventsclient"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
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
