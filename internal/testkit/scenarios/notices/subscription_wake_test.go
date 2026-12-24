package notices

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/mcp/eventsclient"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	swEventName        = "notify.event"
	swWakeCoalesce     = 15 * time.Second
	swWrittenRetention = 5 * time.Minute
	swReadTimeout      = 10 * time.Second
	swMetricName       = "devflow_notification_delivery_seconds"
)

// swStart starts the real modules through notify with the test project
// registered. It keeps peers, train and observe baseline-off unless a caller
// passes options.
func swStart(t *testing.T, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	all := make([]testkit.Option, 0, len(opts)+1)
	all = append(all, testkit.UpTo(notify.ModuleName))
	all = append(all, opts...)
	return startHarness(t, all...)
}

// swConnectPeer connects a session with key and registers name with optional
// peers address. Address may be empty to register a session without a peers
// address.
func swConnectPeer(t *testing.T, h *testkit.Harness, key, name, peersAddress string) *testkit.FakeSession {
	t.Helper()
	s := h.Connect(key)
	args := map[string]any{
		"name":      name,
		"takeover":  true,
		"project":   project,
		"directory": h.Repo(project).Path(),
	}
	if peersAddress != "" {
		args["peers_address"] = peersAddress
	}
	s.Do(t, "session.register", args, nil)
	return s
}

func swSessionID(t *testing.T, h *testkit.Harness, name string) session.SessionID {
	t.Helper()
	var id int64
	if err := streamServiceDB(t, h).Raw(`SELECT id FROM sessions WHERE name = ?`, name).Scan(&id).Error; err != nil || id == 0 {
		t.Fatalf("reading session ID for %q = %d, err %v", name, id, err)
	}
	return session.SessionID(id)
}

type swNoticeSpec struct {
	Project    string
	Text       string
	Recipients []string
}

// swPublish saves one dependency-met notification through notify.Service in its
// own write transaction. Project may be empty to create a notification without
// a project.
func swPublish(t *testing.T, h *testkit.Harness, in swNoticeSpec) int64 {
	t.Helper()
	svc := testkit.Resolve[notify.Service](h)
	sessions := testkit.Resolve[session.Service](h)
	ext := testkit.Resolve[external.Service](h)
	db := streamServiceDB(t, h)
	var projectID external.ProjectID
	ids := make([]session.SessionID, 0, len(in.Recipients))
	err := dbtx.Read(context.Background(), db, func(tx *gorm.DB) error {
		if in.Project != "" {
			p, findErr := ext.Find(tx, in.Project)
			if findErr != nil {
				return findErr
			}
			projectID = p.ID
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
		t.Fatalf("swPublish resolve project/recipients: %v", err)
	}
	var number int64
	err = dbtx.Write(context.Background(), db, func(tx *gorm.DB) error {
		var publishErr error
		number, publishErr = svc.Publish(tx, notify.Notice{
			Project:    projectID,
			Event:      "dependency-met",
			Text:       in.Text,
			Recipients: ids,
		})
		return publishErr
	})
	if err != nil {
		t.Fatalf("swPublish Publish: %v", err)
	}
	if number <= 0 {
		t.Fatalf("swPublish returned number %d, want positive", number)
	}
	return number
}

func swNotificationCreatedAt(t *testing.T, h *testkit.Harness, number int64) time.Time {
	t.Helper()
	var rows []struct {
		CreatedAt time.Time `gorm:"column:created_at"`
	}
	if err := streamServiceDB(t, h).Raw(
		`SELECT created_at FROM notifications WHERE number = ?`, number,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("reading created_at for notification %d: %v", number, err)
	}
	if len(rows) != 1 {
		t.Fatalf("notification rows for %d = %d, want 1", number, len(rows))
	}
	return rows[0].CreatedAt.UTC()
}

func swDeliveredAt(t *testing.T, h *testkit.Harness, recipient string, number int64) *time.Time {
	t.Helper()
	var rows []struct {
		DeliveredAt *time.Time `gorm:"column:delivered_at"`
	}
	if err := streamServiceDB(t, h).Raw(
		`SELECT r.delivered_at
		FROM notification_recipients r
		JOIN sessions s ON s.id = r.session_id
		WHERE s.name = ? AND r.number = ?`,
		recipient, number,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("reading delivered_at for %q notification %d: %v", recipient, number, err)
	}
	if len(rows) != 1 {
		t.Fatalf("recipient rows for %q notification %d = %d, want 1", recipient, number, len(rows))
	}
	return rows[0].DeliveredAt
}

func swWaitDeliveredAt(t *testing.T, h *testkit.Harness, recipient string, number int64) time.Time {
	t.Helper()
	var got *time.Time
	h.WaitFor(fmt.Sprintf("delivered_at for %q notification %d", recipient, number), func() bool {
		got = swDeliveredAt(t, h, recipient, number)
		return got != nil
	})
	if got == nil {
		t.Fatalf("delivered_at for %q notification %d = NULL, want a time", recipient, number)
	}
	return got.UTC()
}

func swReadState(t *testing.T, h *testkit.Harness, name string) notify.ReadState {
	t.Helper()
	id := swSessionID(t, h, name)
	for _, state := range h.ReadStates() {
		if state.Session == id {
			return state
		}
	}
	t.Fatalf("ReadStates has no entry for session %q (%d)", name, id)
	return notify.ReadState{}
}

func swWaitWake(t *testing.T, h *testkit.Harness, what, name string, want notify.Wake) {
	t.Helper()
	h.WaitFor(what, func() bool { return swReadState(t, h, name).Wake == want })
}

func swSettleAdvance(t *testing.T, h *testkit.Harness, d time.Duration) {
	t.Helper()
	h.Settle()
	h.Clock().Advance(d)
	h.Settle()
}

func swWaitPeersMessages(t *testing.T, h *testkit.Harness, peers *testkit.FakePeers, want int) []testkit.PeersMessage {
	t.Helper()
	h.WaitFor(fmt.Sprintf("peers sent count >= %d", want), func() bool {
		return len(peers.Sent()) >= want
	})
	return peers.Sent()
}

func swWaitWakeMessage(t *testing.T, h *testkit.Harness, peers *testkit.FakePeers, address string, number int64) testkit.PeersMessage {
	t.Helper()
	want := streamWakeMessage(number)
	return h.WaitPeersMessage(fmt.Sprintf("peers wake %q to %s", want, address), peers, func(m testkit.PeersMessage) bool {
		return m.Address == address && m.Text == want
	})
}

func swWaitCoalescingWaiter(t *testing.T, h *testkit.Harness, baseline int) {
	t.Helper()
	h.WaitFor("15-second coalescing timer", func() bool {
		return h.Clock().WaitersFor(swWakeCoalesce) > baseline
	})
}

func swWaitExpiryWaiter(t *testing.T, h *testkit.Harness, deadline time.Time) {
	t.Helper()
	h.WaitFor("5-minute expiry timer at "+deadline.Format(time.RFC3339Nano), func() bool {
		return h.Clock().WaitersAt(deadline) > 0
	})
}

func swPeersCount(peers *testkit.FakePeers) int {
	return len(peers.Sent())
}

func swWakeMessages(peers *testkit.FakePeers) []testkit.PeersMessage {
	var out []testkit.PeersMessage
	for _, message := range peers.Sent() {
		if strings.HasPrefix(message.Text, "New notifications up to ") {
			out = append(out, message)
		}
	}
	return out
}

func swStartPeers(t *testing.T, opts ...testkit.Option) (*testkit.Harness, *testkit.FakePeers) {
	t.Helper()
	fake := &testkit.FakePeers{}
	all := make([]testkit.Option, 0, len(opts)+1)
	all = append(all, testkit.WithPeers(fake))
	all = append(all, opts...)
	h := swStart(t, all...)
	return h, fake
}

func swRegisterPeers(t *testing.T, h *testkit.Harness, fake *testkit.FakePeers, addresses ...string) {
	t.Helper()
	fake.SetMembers(addresses...)
	before := len(fake.Listed())
	fake.SetRegistered(true)
	h.WaitFor("peers registration listing", func() bool {
		return len(fake.Listed()) > before
	})
	h.Settle()
}

func swPeerWakeNumber(t *testing.T, message testkit.PeersMessage) int64 {
	t.Helper()
	var number int64
	if _, err := fmt.Sscanf(message.Text, "New notifications up to %d. Call notify.events with woken=%d.", &number, &number); err != nil {
		t.Fatalf("parsing peers wake text %q: %v", message.Text, err)
	}
	return number
}

func swWaitPeersCount(t *testing.T, h *testkit.Harness, peers *testkit.FakePeers, want int) []testkit.PeersMessage {
	t.Helper()
	h.WaitFor(fmt.Sprintf("peers sent count == %d", want), func() bool {
		return swPeersCount(peers) == want
	})
	return peers.Sent()
}

type swSubscription struct {
	sub       *eventsclient.Subscription
	cancel    context.CancelFunc
	frames    chan swFrame
	done      chan struct{}
	exited    chan struct{}
	closeOnce sync.Once
	t         *testing.T
}

type swFrame struct {
	frame eventsclient.Frame
	err   error
}

func swCursor(v string) *string { return &v }

func swOpenSubscription(t *testing.T, s *testkit.FakeSession, cursor *string) *swSubscription {
	t.Helper()
	return swOpenSubscriptionRequest(t, s, eventsclient.StreamRequest{Name: swEventName, Cursor: cursor})
}

func swOpenSubscriptionRequest(t *testing.T, s *testkit.FakeSession, req eventsclient.StreamRequest) *swSubscription {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	sub, err := s.Subscribe(ctx, req)
	if err != nil {
		cancel()
		t.Fatalf("Subscribe(%+v): %v", req, err)
	}
	w := &swSubscription{
		sub:    sub,
		cancel: cancel,
		frames: make(chan swFrame, 128),
		done:   make(chan struct{}),
		exited: make(chan struct{}),
		t:      t,
	}
	go func() {
		defer close(w.exited)
		for {
			frame, nextErr := sub.Next()
			select {
			case w.frames <- swFrame{frame: frame, err: nextErr}:
			case <-w.done:
				return
			}
			if nextErr != nil {
				return
			}
		}
	}()
	t.Cleanup(w.close)
	return w
}

func (w *swSubscription) nextWithin(timeout time.Duration) (swFrame, bool) {
	if timeout < 0 {
		timeout = 0
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case f := <-w.frames:
		return f, true
	case <-timer.C:
		return swFrame{}, false
	}
}

func (w *swSubscription) awaitActive(timeout time.Duration) eventsclient.Active {
	w.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		f, ok := w.nextWithin(time.Until(deadline))
		if !ok {
			w.t.Fatalf("timed out after %s waiting for Active", timeout)
		}
		if f.err != nil {
			w.t.Fatalf("reading subscription while waiting for Active: %v", f.err)
		}
		switch frame := f.frame.(type) {
		case eventsclient.Active:
			return frame
		case eventsclient.Heartbeat:
			continue
		default:
			w.t.Fatalf("received %T before Active", f.frame)
		}
	}
}

func (w *swSubscription) nextEvent(timeout time.Duration) eventsclient.Event {
	w.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		f, ok := w.nextWithin(time.Until(deadline))
		if !ok {
			w.t.Fatalf("timed out after %s waiting for Event", timeout)
		}
		if f.err != nil {
			w.t.Fatalf("reading subscription while waiting for Event: %v", f.err)
		}
		switch frame := f.frame.(type) {
		case eventsclient.Event:
			return frame
		case eventsclient.Active, eventsclient.Heartbeat:
			continue
		default:
			w.t.Fatalf("received %T while waiting for Event", f.frame)
		}
	}
}

func (w *swSubscription) close() {
	w.closeOnce.Do(func() {
		_ = w.sub.Close()
		w.cancel()
		close(w.done)
		<-w.exited
	})
}

func swDecodeEventNumber(t *testing.T, event eventsclient.Event) int64 {
	t.Helper()
	var payload struct {
		Number int64 `json:"number"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		t.Fatalf("decoding event payload %s: %v", event.Data, err)
	}
	if payload.Number <= 0 {
		t.Fatalf("event payload number = %d, want positive; data %s", payload.Number, event.Data)
	}
	return payload.Number
}

func swNotifyCall(t *testing.T, s *testkit.FakeSession, args map[string]any) (testkit.Result, testkit.NotificationList) {
	t.Helper()
	var r testkit.Result
	if args == nil {
		r = s.Call("notify.events", nil)
	} else {
		r = s.Call("notify.events", args)
	}
	var list testkit.NotificationList
	if r.Err == nil && r.Status == http.StatusOK {
		if err := json.Unmarshal(r.Body, &list); err != nil {
			t.Fatalf("decoding notify.events response %s: %v", r.Body, err)
		}
	}
	return r, list
}

func swRequireNotifyOK(t *testing.T, r testkit.Result) testkit.NotificationList {
	t.Helper()
	if r.Err != nil {
		t.Fatalf("notify.events error: %v", r.Err)
	}
	if r.Status != http.StatusOK {
		t.Fatalf("notify.events status %d code %q body %s", r.Status, r.Code, r.Body)
	}
	var list testkit.NotificationList
	if err := json.Unmarshal(r.Body, &list); err != nil {
		t.Fatalf("decoding notify.events response %s: %v", r.Body, err)
	}
	return list
}

func swNotifyHTTP(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, query string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, h.URL()+"/api/v1/notify/events"+query, nil)
	if err != nil {
		t.Fatalf("building notify.events HTTP request: %v", err)
	}
	req.Header.Set("Devflow-Session", s.Key())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("notify.events HTTP request: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading notify.events HTTP response: %v", readErr)
	}
	if closeErr != nil {
		t.Errorf("closing notify.events HTTP response: %v", closeErr)
	}
	return resp.StatusCode, body
}

func swNotifyRows(t *testing.T, h *testkit.Harness, name string) (acked, offered int64, queriedAt *time.Time) {
	t.Helper()
	exists, acked, offered, queriedAt := swNotifyReadRow(t, h, name)
	if !exists {
		t.Fatalf("notify_reads has no row for %q", name)
	}
	return acked, offered, queriedAt
}

func swNotifyReadRow(t *testing.T, h *testkit.Harness, name string) (exists bool, acked, offered int64, queriedAt *time.Time) {
	t.Helper()
	id := swSessionID(t, h, name)
	var rows []struct {
		Acked     int64      `gorm:"column:acked"`
		Offered   int64      `gorm:"column:offered"`
		QueriedAt *time.Time `gorm:"column:queried_at"`
	}
	if err := streamServiceDB(t, h).Raw(
		`SELECT acked, offered, queried_at FROM notify_reads WHERE session_id = ?`, int64(id),
	).Scan(&rows).Error; err != nil {
		t.Fatalf("reading notify_reads for %q: %v", name, err)
	}
	if len(rows) == 0 {
		return false, 0, 0, nil
	}
	if len(rows) > 1 {
		t.Fatalf("notify_reads rows for %q = %d, want at most 1", name, len(rows))
	}
	return true, rows[0].Acked, rows[0].Offered, rows[0].QueriedAt
}

func swNotifyHTTPPath(t *testing.T, h *testkit.Harness, s *testkit.FakeSession, path, query string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, h.URL()+path+query, nil)
	if err != nil {
		t.Fatalf("building %s HTTP request: %v", path, err)
	}
	req.Header.Set("Devflow-Session", s.Key())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s HTTP request: %v", path, err)
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading %s HTTP response: %v", path, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing %s HTTP response: %v", path, closeErr)
	}
	return resp.StatusCode, body
}

func swLogRecords(t *testing.T, h *testkit.Harness) []map[string]json.RawMessage {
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
	if idx := strings.LastIndexByte(text, '\n'); idx >= 0 {
		text = text[:idx]
	} else {
		return nil
	}
	var out []map[string]json.RawMessage
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			continue
		}
		out = append(out, record)
	}
	return out
}

func swWaitLogMessage(t *testing.T, h *testkit.Harness, what, msg string) {
	t.Helper()
	h.WaitFor(what, func() bool {
		for _, record := range swLogRecords(t, h) {
			var got string
			if raw, ok := record["msg"]; ok {
				if err := json.Unmarshal(raw, &got); err == nil && got == msg {
					return true
				}
			}
		}
		return false
	})
}

func swServedLogCount(t *testing.T, h *testkit.Harness) int {
	t.Helper()
	count := 0
	for _, record := range swLogRecords(t, h) {
		var msg string
		if raw, ok := record["msg"]; ok {
			if err := json.Unmarshal(raw, &msg); err == nil && msg == "an HTTP request was served" {
				count++
			}
		}
	}
	return count
}

func swWaitStreamClosed(t *testing.T, h *testkit.Harness, before int) {
	t.Helper()
	h.WaitFor("closed event stream HTTP handler completion", func() bool {
		return swServedLogCount(t, h) > before
	})
}

type swMetricPoint struct {
	Project string
	Channel string
	Count   uint64
	Sum     float64
}

func swDeliveryMetricPoints(t *testing.T, h *testkit.Harness) []swMetricPoint {
	t.Helper()
	byName := h.CollectMetrics()
	item, ok := byName[swMetricName]
	if !ok {
		t.Fatalf("CollectMetrics lacks %s; metrics = %v", swMetricName, metricNames(byName))
	}
	hist, ok := item.Data.(metricdata.Histogram[float64])
	if !ok {
		t.Fatalf("%s data type = %T, want float64 histogram", swMetricName, item.Data)
	}
	out := make([]swMetricPoint, 0, len(hist.DataPoints))
	for _, dp := range hist.DataPoints {
		var point swMetricPoint
		for _, kv := range dp.Attributes.ToSlice() {
			switch string(kv.Key) {
			case "project":
				point.Project = kv.Value.AsString()
			case "channel":
				point.Channel = kv.Value.AsString()
			}
		}
		point.Count = dp.Count
		point.Sum = dp.Sum
		out = append(out, point)
	}
	slices.SortFunc(out, func(a, b swMetricPoint) int {
		if a.Project != b.Project {
			if a.Project < b.Project {
				return -1
			}
			return 1
		}
		if a.Channel < b.Channel {
			return -1
		}
		if a.Channel > b.Channel {
			return 1
		}
		return 0
	})
	return out
}

func metricNames(byName map[string]metricdata.Metrics) []string {
	out := make([]string, 0, len(byName))
	for name := range byName {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

type swRecorder struct {
	mu      sync.Mutex
	samples []swRecordedSample
}

type swRecordedSample struct {
	Name   string
	Labels metrics.Labels
	Value  float64
}

func (r *swRecorder) RecordHistogram(name string, labels metrics.Labels, seconds float64) {
	cloned := make(metrics.Labels, len(labels))
	for key, value := range labels {
		cloned[key] = value
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.samples = append(r.samples, swRecordedSample{Name: name, Labels: cloned, Value: seconds})
}

func (r *swRecorder) snapshot() []swRecordedSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.samples)
}

func swDeliverySamples(r *swRecorder, channel string) []swRecordedSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []swRecordedSample
	for _, sample := range r.samples {
		if sample.Name == swMetricName && sample.Labels["channel"] == channel {
			out = append(out, sample)
		}
	}
	return out
}

func swWaitDeliverySamples(t *testing.T, h *testkit.Harness, rec *swRecorder, channel string, want int) []swRecordedSample {
	t.Helper()
	var got []swRecordedSample
	h.WaitFor(fmt.Sprintf("%s delivery samples >= %d", channel, want), func() bool {
		got = swDeliverySamples(rec, channel)
		return len(got) >= want
	})
	return got
}

// swWriteBlockPlugin blocks the first matching database operation until
// released, then lets it proceed. It is used to pause Written before its
// delivery write transaction commits.
type swHoldBlocker struct {
	mu      sync.Mutex
	armed   bool
	match   func(query string, args []any) bool
	hit     chan struct{}
	release chan struct{}
}

func newSwHoldBlocker(match func(query string, args []any) bool) *swHoldBlocker {
	return &swHoldBlocker{
		match:   match,
		hit:     make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (b *swHoldBlocker) Plugin() speeddb.Plugin {
	return speeddb.Plugin{Plugin: swHoldBlockerPlugin{blocker: b}}
}

func (b *swHoldBlocker) Arm() {
	b.mu.Lock()
	b.armed = true
	b.mu.Unlock()
}

func (b *swHoldBlocker) Disarm() {
	b.mu.Lock()
	b.armed = false
	b.mu.Unlock()
}

func (b *swHoldBlocker) Hit() <-chan struct{} { return b.hit }

func (b *swHoldBlocker) Release() {
	select {
	case <-b.release:
	default:
		close(b.release)
	}
}

func (b *swHoldBlocker) before(query string, args []any) {
	b.mu.Lock()
	if !b.armed || !b.match(query, args) {
		b.mu.Unlock()
		return
	}
	b.armed = false
	close(b.hit)
	b.mu.Unlock()
	<-b.release
}

type swHoldBlockerPlugin struct{ blocker *swHoldBlocker }

func (p swHoldBlockerPlugin) Name() string {
	return fmt.Sprintf("notices:sw-hold-blocker:%p", p.blocker)
}

func (p swHoldBlockerPlugin) Initialize(g *gorm.DB) error {
	registrations := []struct {
		name      string
		processor notificationCallbackProcessor
	}{
		{"gorm:create", g.Callback().Create()},
		{"gorm:update", g.Callback().Update()},
		{"gorm:delete", g.Callback().Delete()},
		{"gorm:raw", g.Callback().Raw()},
		{"gorm:query", g.Callback().Query()},
		{"gorm:row", g.Callback().Row()},
	}
	for _, registration := range registrations {
		original := registration.processor.Get(registration.name)
		if original == nil {
			return fmt.Errorf("notices: GORM callback %q not found", registration.name)
		}
		if err := registration.processor.Replace(registration.name, p.wrapExecution(original)); err != nil {
			return err
		}
	}
	return nil
}

func (p swHoldBlockerPlugin) wrapExecution(original func(*gorm.DB)) func(*gorm.DB) {
	return func(tx *gorm.DB) {
		if tx.Error != nil || tx.DryRun || tx.Statement == nil || tx.Statement.ConnPool == nil {
			original(tx)
			return
		}
		inner := tx.Statement.ConnPool
		tx.Statement.ConnPool = &swHoldConnPool{inner: inner, blocker: p.blocker}
		defer func() {
			tx.Statement.ConnPool = inner
		}()
		original(tx)
	}
}

type swHoldConnPool struct {
	inner   gorm.ConnPool
	blocker *swHoldBlocker
}

func (p *swHoldConnPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return p.inner.PrepareContext(ctx, query)
}

func (p *swHoldConnPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	p.blocker.before(query, args)
	return p.inner.ExecContext(ctx, query, args...)
}

func (p *swHoldConnPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	p.blocker.before(query, args)
	return p.inner.QueryContext(ctx, query, args...)
}

func (p *swHoldConnPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	p.blocker.before(query, args)
	return p.inner.QueryRowContext(ctx, query, args...)
}

// swBeginBlocker pauses write transactions whose begin matches shouldBlock
// before BEGIN acquires the SQLite write lock. The test can then run queries
// against the database while the matching code path is suspended.
type swBeginBlocker struct {
	mu      sync.Mutex
	armed   bool
	should  func() bool
	hit     chan struct{}
	release chan struct{}
}

func newSwBeginBlocker(should func() bool) *swBeginBlocker {
	return &swBeginBlocker{
		should:  should,
		hit:     make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (b *swBeginBlocker) Plugin() speeddb.Plugin {
	return speeddb.Plugin{Plugin: swBeginBlockerPlugin{blocker: b}}
}

func (b *swBeginBlocker) Arm() {
	b.mu.Lock()
	b.armed = true
	b.mu.Unlock()
}

func (b *swBeginBlocker) Disarm() {
	b.mu.Lock()
	b.armed = false
	b.mu.Unlock()
}

func (b *swBeginBlocker) Hit() <-chan struct{} { return b.hit }

func (b *swBeginBlocker) Release() {
	select {
	case <-b.release:
	default:
		close(b.release)
	}
}

func (b *swBeginBlocker) beforeWriteBegin() {
	b.mu.Lock()
	if !b.armed || (b.should != nil && !b.should()) {
		b.mu.Unlock()
		return
	}
	b.armed = false
	close(b.hit)
	b.mu.Unlock()
	<-b.release
}

type swBeginBlockerPlugin struct{ blocker *swBeginBlocker }

func (p swBeginBlockerPlugin) Name() string {
	return fmt.Sprintf("notices:sw-begin-blocker:%p", p.blocker)
}

func (p swBeginBlockerPlugin) Initialize(g *gorm.DB) error {
	inner := g.ConnPool
	if g.Statement != nil && g.Statement.ConnPool != nil {
		inner = g.Statement.ConnPool
	}
	wrapped := &swBeginBlockingPool{ConnPool: inner, blocker: p.blocker}
	g.ConnPool = wrapped
	if g.Statement != nil {
		g.Statement.ConnPool = wrapped
	}
	return nil
}

type swBeginBlockingPool struct {
	gorm.ConnPool
	blocker *swBeginBlocker
}

func (p *swBeginBlockingPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	if opts == nil || !opts.ReadOnly {
		p.blocker.beforeWriteBegin()
	}
	switch beginner := p.ConnPool.(type) {
	case gorm.ConnPoolBeginner:
		return beginner.BeginTx(ctx, opts)
	case gorm.TxBeginner:
		tx, err := beginner.BeginTx(ctx, opts)
		if err != nil {
			return nil, err
		}
		return tx, nil
	default:
		return nil, gorm.ErrInvalidTransaction
	}
}

func (p *swBeginBlockingPool) GetDBConn() (*sql.DB, error) {
	if connector, ok := p.ConnPool.(gorm.GetDBConnector); ok {
		return connector.GetDBConn()
	}
	if db, ok := p.ConnPool.(*sql.DB); ok {
		return db, nil
	}
	return nil, gorm.ErrInvalidDB
}

func swCallStackContains(name string) bool {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.Function, name) {
			return true
		}
		if !more {
			return false
		}
	}
}

func swWrittenDeliveryBegin() bool {
	return swCallStackContains("handleSubscriptionWritten")
}

func swNormalizeSQL(query string) string {
	return strings.Join(strings.Fields(strings.ToLower(query)), " ")
}

func swDeliveryWriteMatch(query string, _ []any) bool {
	norm := swNormalizeSQL(query)
	return strings.HasPrefix(norm, "update notification_recipients") && strings.Contains(norm, "set delivered_at")
}

func swProjectRecipientsQueryMatch(query string, _ []any) bool {
	norm := swNormalizeSQL(query)
	return strings.Contains(norm, "select number, session_id from notification_recipients")
}

func swSessionKeyQueryMatch(key string) func(string, []any) bool {
	return func(query string, args []any) bool {
		norm := swNormalizeSQL(query)
		if !strings.Contains(norm, "from ") || !strings.Contains(norm, "sessions") {
			return false
		}
		if !strings.Contains(norm, "where ") || !strings.Contains(norm, "key") {
			return false
		}
		for _, arg := range args {
			if value, ok := arg.(string); ok && value == key {
				return true
			}
		}
		return false
	}
}

// TestNotifySubscriptionWakePeersSuppression covers 写出了的通知不经 peers
// 唤醒, 订阅没有写出的通知经 peers 唤醒, and 重启之后写出过的通知.
func TestNotifySubscriptionWakePeersSuppression(t *testing.T) {
	t.Run("written notification is suppressed", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-suppress@local#sw"
		engineer := swConnectPeer(t, h, "sw-suppress-key", "engineer-sw-suppress", address)
		swRegisterPeers(t, h, peers, address)
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "written is suppressed", Recipients: []string{"engineer-sw-suppress"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-suppress", n)
		swWaitCoalescingWaiter(t, h, baseline)
		swSettleAdvance(t, h, swWakeCoalesce)
		if got := swPeersCount(peers); got != 0 {
			t.Fatalf("peers sent count = %d after written coalescing expiry, want 0: %+v", got, peers.Sent())
		}
		if state := swReadState(t, h, "engineer-sw-suppress").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state = %q, want subscription", state)
		}
		sub.close()
	})

	t.Run("delivery write failure is still suppressed", func(t *testing.T) {
		blocker := &writeBlocker{match: swDeliveryWriteMatch}
		h, peers := swStartPeers(t, testkit.WithPlugins(blocker.Plugin()))
		const address = "engineer-sw-failed-suppress@local#sw"
		engineer := swConnectPeer(t, h, "sw-failed-suppress-key", "engineer-sw-failed-suppress", address)
		swRegisterPeers(t, h, peers, address)
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		blocker.Arm()
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "failed delivery is suppressed", Recipients: []string{"engineer-sw-failed-suppress"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event number = %d, want %d", got, n)
		}
		swWaitLogMessage(t, h, "write subscription delivery failed", "notify: write subscription delivery failed")
		if delivered := swDeliveredAt(t, h, "engineer-sw-failed-suppress", n); delivered != nil {
			t.Fatalf("delivered_at after failed write = %v, want NULL", *delivered)
		}
		blocker.Disarm()
		swWaitCoalescingWaiter(t, h, baseline)
		swSettleAdvance(t, h, swWakeCoalesce)
		if got := swPeersCount(peers); got != 0 {
			t.Fatalf("peers sent count = %d after failed delivery write, want 0: %+v", got, peers.Sent())
		}
		if state := swReadState(t, h, "engineer-sw-failed-suppress").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state = %q, want subscription", state)
		}
		sub.close()
	})

	t.Run("unwritten notification wakes peers at coalescing boundary", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-unwritten@local#sw"
		engineer := swConnectPeer(t, h, "sw-unwritten-key", "engineer-sw-unwritten", address)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "unwritten wakes peers", Recipients: []string{"engineer-sw-unwritten"}})
		h.Settle()
		if got := swPeersCount(peers); got != 0 {
			t.Fatalf("peers sent count while unregistered = %d, want 0", got)
		}
		sub := swOpenSubscription(t, engineer, nil)
		active := sub.awaitActive(swReadTimeout)
		if active.Cursor != strconv.FormatInt(n, 10) || active.Truncated {
			t.Fatalf("Active = %+v, want cursor %d not truncated", active, n)
		}
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		swRegisterPeers(t, h, peers, address)
		swWaitCoalescingWaiter(t, h, baseline)
		swSettleAdvance(t, h, swWakeCoalesce-time.Millisecond)
		if got := swPeersCount(peers); got != 0 {
			t.Fatalf("peers sent count before 15s = %d, want 0", got)
		}
		swSettleAdvance(t, h, time.Millisecond)
		message := swWaitWakeMessage(t, h, peers, address, n)
		if message.Address != address {
			t.Fatalf("wake address = %q, want %q", message.Address, address)
		}
		if state := swReadState(t, h, "engineer-sw-unwritten").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state = %q, want subscription", state)
		}
		sub.close()
	})

	t.Run("query during coalescing prevents wake", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-query-merge@local#sw"
		engineer := swConnectPeer(t, h, "sw-query-merge-key", "engineer-sw-query-merge", address)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "query drains coalescing", Recipients: []string{"engineer-sw-query-merge"}})
		h.Settle()
		sub := swOpenSubscription(t, engineer, nil)
		sub.awaitActive(swReadTimeout)
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		swRegisterPeers(t, h, peers, address)
		swWaitCoalescingWaiter(t, h, baseline)
		swSettleAdvance(t, h, time.Second)
		list := engineer.Notifications(0)
		if len(list.Notifications) != 1 || list.Notifications[0].Number != n {
			t.Fatalf("query notifications = %s, want [%d]", describeNotifications(list.Notifications), n)
		}
		swSettleAdvance(t, h, swWakeCoalesce-time.Second)
		if got := swPeersCount(peers); got != 0 {
			t.Fatalf("peers sent count after query drained coalescing = %d, want 0: %+v", got, peers.Sent())
		}
		sub.close()
	})

	t.Run("old cursor resubscription does not suppress unwritten", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-old-cursor@local#sw"
		engineer := swConnectPeer(t, h, "sw-old-cursor-key", "engineer-sw-old-cursor", address)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "old cursor unwritten", Recipients: []string{"engineer-sw-old-cursor"}})
		h.Settle()
		sub := swOpenSubscription(t, engineer, swCursor(strconv.FormatInt(n, 10)))
		active := sub.awaitActive(swReadTimeout)
		if active.Cursor != strconv.FormatInt(n, 10) || active.Truncated {
			t.Fatalf("Active = %+v, want cursor %d not truncated", active, n)
		}
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		swRegisterPeers(t, h, peers, address)
		swWaitCoalescingWaiter(t, h, baseline)
		swSettleAdvance(t, h, swWakeCoalesce)
		message := swWaitWakeMessage(t, h, peers, address, n)
		if message.Address != address {
			t.Fatalf("wake address = %q, want %q", message.Address, address)
		}
		sub.close()
	})

	t.Run("maxAge truncated page wakes skipped notification", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-maxage@local#sw"
		engineer := swConnectPeer(t, h, "sw-maxage-key", "engineer-sw-maxage", address)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "maxAge skipped", Recipients: []string{"engineer-sw-maxage"}})
		h.Settle()
		sub := swOpenSubscriptionRequest(t, engineer, eventsclient.StreamRequest{
			Name:   swEventName,
			Cursor: swCursor("0"),
			MaxAge: time.Nanosecond,
		})
		active := sub.awaitActive(swReadTimeout)
		if !active.Truncated || active.Cursor != strconv.FormatInt(n, 10) {
			t.Fatalf("Active = %+v, want truncated at skipped cursor %d", active, n)
		}
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		swRegisterPeers(t, h, peers, address)
		swWaitCoalescingWaiter(t, h, baseline)
		swSettleAdvance(t, h, swWakeCoalesce)
		message := swWaitWakeMessage(t, h, peers, address, n)
		if message.Address != address {
			t.Fatalf("wake address = %q, want %q", message.Address, address)
		}
		if state := swReadState(t, h, "engineer-sw-maxage").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state = %q, want subscription", state)
		}
		sub.close()
	})

	t.Run("restart clears written records", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const key = "sw-restart-key"
		const address = "engineer-sw-restart@local#sw"
		engineer := swConnectPeer(t, h, key, "engineer-sw-restart", address)
		swRegisterPeers(t, h, peers, address)
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "restart clears written", Recipients: []string{"engineer-sw-restart"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-restart", n)

		h.Restart()
		beforeRestartWakes := swPeersCount(peers)
		reconnected := h.Connect(key)
		afterRestart := swOpenSubscription(t, reconnected, swCursor(strconv.FormatInt(n, 10)))
		active := afterRestart.awaitActive(swReadTimeout)
		if active.Cursor != strconv.FormatInt(n, 10) || active.Truncated {
			t.Fatalf("Active after restart = %+v, want cursor %d not truncated", active, n)
		}
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		swRegisterPeers(t, h, peers, address)
		swWaitCoalescingWaiter(t, h, baseline)
		swSettleAdvance(t, h, swWakeCoalesce)
		sent := swWaitPeersMessages(t, h, peers, beforeRestartWakes+1)
		last := sent[len(sent)-1]
		if last.Address != address || last.Text != streamWakeMessage(n) {
			t.Fatalf("new wake after restart = %+v, want address %q text %q", last, address, streamWakeMessage(n))
		}
		if state := swReadState(t, h, "engineer-sw-restart").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after restart = %q, want subscription", state)
		}
		afterRestart.close()
	})
}

// TestNotifySubscriptionWakeSubscriptionOnly covers 只有订阅的会话.
func TestNotifySubscriptionWakeSubscriptionOnly(t *testing.T) {
	assertQueryWake := func(t *testing.T, h *testkit.Harness, engineer *testkit.FakeSession, want bool) {
		t.Helper()
		r, list := swNotifyCall(t, engineer, nil)
		if r.Err != nil || r.Status != http.StatusOK {
			t.Fatalf("notify.events: err=%v status=%d code=%q body=%s", r.Err, r.Status, r.Code, r.Body)
		}
		if list.Wake != want {
			t.Fatalf("notify.events wake = %v, want %v; body %s", list.Wake, want, r.Body)
		}
	}

	t.Run("no peers address", func(t *testing.T) {
		h := swStart(t)
		engineer := h.Session(project, "engineer-sw-only")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		assertQueryWake(t, h, engineer, true)
		if state := swReadState(t, h, "engineer-sw-only").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after open = %q, want subscription", state)
		}

		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "subscription only", Recipients: []string{"engineer-sw-only"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-only", n)
		swSettleAdvance(t, h, swWrittenRetention)
		if state := swReadState(t, h, "engineer-sw-only").Wake; state != notify.WakeNone {
			t.Fatalf("wake state after expiry without peers = %q, want none", state)
		}
		assertQueryWake(t, h, engineer, false)
		sub.close()
	})

	t.Run("peers disabled with saved address", func(t *testing.T) {
		h := swStart(t)
		engineer := swConnectPeer(t, h, "sw-only-address-key", "engineer-sw-only-address", "engineer-sw-only-address@local#sw")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		assertQueryWake(t, h, engineer, true)
		if state := swReadState(t, h, "engineer-sw-only-address").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after open with peers disabled = %q, want subscription", state)
		}

		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "subscription only saved address", Recipients: []string{"engineer-sw-only-address"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-only-address", n)
		swSettleAdvance(t, h, swWrittenRetention)
		if state := swReadState(t, h, "engineer-sw-only-address").Wake; state != notify.WakeNone {
			t.Fatalf("wake state after expiry with peers disabled = %q, want none", state)
		}
		assertQueryWake(t, h, engineer, false)
		sub.close()
	})

	t.Run("close makes wake none", func(t *testing.T) {
		h := swStart(t)
		engineer := h.Session(project, "engineer-sw-only-close")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		if state := swReadState(t, h, "engineer-sw-only-close").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after open = %q, want subscription", state)
		}
		servedBefore := swServedLogCount(t, h)
		sub.close()
		swWaitStreamClosed(t, h, servedBefore)
		if state := swReadState(t, h, "engineer-sw-only-close").Wake; state != notify.WakeNone {
			t.Fatalf("wake state after close = %q, want none", state)
		}
		assertQueryWake(t, h, engineer, false)
	})
}

// TestNotifySubscriptionWakeTakeoverDelayedClose covers 接替与旧订阅的
// Close 错开.
func TestNotifySubscriptionWakeTakeoverDelayedClose(t *testing.T) {
	t.Run("old record leaves union and delayed close does not alter B", func(t *testing.T) {
		const (
			name    = "engineer-sw-takeover"
			oldKey  = "sw-takeover-old-key"
			newKey  = "sw-takeover-new-key"
			oldAddr = "engineer-sw-takeover-old@local#sw"
			newAddr = "engineer-sw-takeover-new@local#sw"
		)
		hold := newSwHoldBlocker(swSessionKeyQueryMatch(oldKey))
		h, peers := swStartPeers(t, testkit.WithPlugins(hold.Plugin()))
		defer hold.Release()
		swRegisterPeers(t, h, peers, oldAddr)
		oldSession := swConnectPeer(t, h, oldKey, name, oldAddr)
		subA := swOpenSubscription(t, oldSession, swCursor("0"))
		subA.awaitActive(swReadTimeout)
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "takeover delayed close", Recipients: []string{name}})
		if got := swDecodeEventNumber(t, subA.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("A event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, name, n)
		swWaitCoalescingWaiter(t, h, baseline)

		hold.Arm()
		newSession := swConnectPeer(t, h, newKey, name, newAddr)
		select {
		case <-hold.Hit():
		case <-time.After(swReadTimeout):
			t.Fatal("old subscription guard query did not block")
		}
		subB := swOpenSubscription(t, newSession, swCursor(strconv.FormatInt(n, 10)))
		active := subB.awaitActive(swReadTimeout)
		if active.Cursor != strconv.FormatInt(n, 10) || active.Truncated {
			t.Fatalf("B Active = %+v, want cursor %d not truncated", active, n)
		}
		if state := swReadState(t, h, name).Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state with B open and A close delayed = %q, want subscription", state)
		}

		swSettleAdvance(t, h, swWakeCoalesce)
		swWaitWakeMessage(t, h, peers, newAddr, n)
		sent := swWakeMessages(peers)
		if len(sent) != 1 || sent[0].Address != newAddr || sent[0].Text != streamWakeMessage(n) {
			t.Fatalf("takeover backfill wake = %+v, want one to %q with %q", sent, newAddr, streamWakeMessage(n))
		}
		if state := swReadState(t, h, name).Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after takeover coalescing expiry = %q, want subscription", state)
		}

		swSettleAdvance(t, h, swWrittenRetention+time.Second-swWakeCoalesce)
		if state := swReadState(t, h, name).Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state at 5m with A close still delayed = %q, want subscription", state)
		}
		if got := len(swWakeMessages(peers)); got != 1 {
			t.Fatalf("wake messages at 5m with A close delayed = %d, want 1: %+v", got, swWakeMessages(peers))
		}

		servedBefore := swServedLogCount(t, h)
		waitersBefore := h.Clock().WaitersFor(swWakeCoalesce)
		hold.Release()
		swWaitStreamClosed(t, h, servedBefore)
		h.Settle()
		if state := swReadState(t, h, name).Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after delayed A close = %q, want subscription", state)
		}
		if got := len(swWakeMessages(peers)); got != 1 {
			t.Fatalf("wake messages after delayed A close = %d, want still 1: %+v", got, swWakeMessages(peers))
		}
		if got := h.Clock().WaitersFor(swWakeCoalesce); got != waitersBefore {
			t.Fatalf("coalescing waiters after delayed A close = %d, want %d (no new backfill merge)", got, waitersBefore)
		}
		subB.close()
	})

	t.Run("invalid state not inherited after takeover", func(t *testing.T) {
		const (
			name    = "engineer-sw-takeover-invalid"
			oldKey  = "sw-takeover-invalid-old-key"
			newKey  = "sw-takeover-invalid-new-key"
			oldAddr = "engineer-sw-takeover-invalid-old@local#sw"
			newAddr = "engineer-sw-takeover-invalid-new@local#sw"
		)
		hold := newSwHoldBlocker(swSessionKeyQueryMatch(oldKey))
		h, peers := swStartPeers(t, testkit.WithPlugins(hold.Plugin()))
		defer hold.Release()
		swRegisterPeers(t, h, peers, oldAddr)
		oldSession := swConnectPeer(t, h, oldKey, name, oldAddr)
		subA := swOpenSubscription(t, oldSession, swCursor("0"))
		subA.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "takeover invalid", Recipients: []string{name}})
		if got := swDecodeEventNumber(t, subA.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("A event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, name, n)

		swSettleAdvance(t, h, swWrittenRetention)
		message := swWaitWakeMessage(t, h, peers, oldAddr, n)
		if message.Address != oldAddr {
			t.Fatalf("invalidation wake address = %q, want %q", message.Address, oldAddr)
		}
		if state := swReadState(t, h, name).Wake; state != notify.WakePeers {
			t.Fatalf("wake state after invalidation = %q, want peers", state)
		}

		hold.Arm()
		newSession := swConnectPeer(t, h, newKey, name, newAddr)
		select {
		case <-hold.Hit():
		case <-time.After(swReadTimeout):
			t.Fatal("old subscription guard query did not block")
		}
		subB := swOpenSubscription(t, newSession, swCursor(strconv.FormatInt(n, 10)))
		active := subB.awaitActive(swReadTimeout)
		if active.Cursor != strconv.FormatInt(n, 10) || active.Truncated {
			t.Fatalf("B Active = %+v, want cursor %d not truncated", active, n)
		}
		if state := swReadState(t, h, name).Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state with B open after takeover = %q, want subscription", state)
		}

		swSettleAdvance(t, h, swWrittenRetention+time.Second)
		if state := swReadState(t, h, name).Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state at later time after takeover = %q, want subscription", state)
		}
		if got := len(swWakeMessages(peers)); got != 1 {
			t.Fatalf("wake messages after takeover before old close = %d, want 1: %+v", got, swWakeMessages(peers))
		}

		servedBefore := swServedLogCount(t, h)
		waitersBefore := h.Clock().WaitersFor(swWakeCoalesce)
		hold.Release()
		swWaitStreamClosed(t, h, servedBefore)
		h.Settle()
		if state := swReadState(t, h, name).Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after delayed old close = %q, want subscription", state)
		}
		if got := len(swWakeMessages(peers)); got != 1 {
			t.Fatalf("wake messages after delayed old close = %d, want still 1: %+v", got, swWakeMessages(peers))
		}
		if got := h.Clock().WaitersFor(swWakeCoalesce); got != waitersBefore {
			t.Fatalf("coalescing waiters after delayed old close = %d, want %d", got, waitersBefore)
		}
		subB.close()
	})
}

// TestNotifySubscriptionWakeCoalescingReconnect covers the three
// 合并期间订阅断开重连 orders.
func TestNotifySubscriptionWakeCoalescingReconnect(t *testing.T) {
	t.Run("open B before close A during coalescing sends on expiry", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-reconnect-ab@local#sw"
		engineer := swConnectPeer(t, h, "sw-reconnect-ab-key", "engineer-sw-reconnect-ab", address)
		swRegisterPeers(t, h, peers, address)
		subA := swOpenSubscription(t, engineer, swCursor("0"))
		subA.awaitActive(swReadTimeout)
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "reconnect order AB", Recipients: []string{"engineer-sw-reconnect-ab"}})
		if got := swDecodeEventNumber(t, subA.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("A event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-reconnect-ab", n)
		swWaitCoalescingWaiter(t, h, baseline)

		subB := swOpenSubscription(t, engineer, swCursor(strconv.FormatInt(n, 10)))
		active := subB.awaitActive(swReadTimeout)
		if active.Cursor != strconv.FormatInt(n, 10) || active.Truncated {
			t.Fatalf("B Active = %+v, want cursor %d not truncated", active, n)
		}
		servedBefore := swServedLogCount(t, h)
		subA.close()
		swWaitStreamClosed(t, h, servedBefore)
		swSettleAdvance(t, h, swWakeCoalesce)
		message := swWaitWakeMessage(t, h, peers, address, n)
		if message.Address != address {
			t.Fatalf("wake address = %q, want %q", message.Address, address)
		}
		if state := swReadState(t, h, "engineer-sw-reconnect-ab").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state = %q, want subscription", state)
		}
		subB.close()
	})

	t.Run("invalid A then open B before close A keeps invalid until pushed", func(t *testing.T) {
		rec := &swRecorder{}
		blocker := &writeBlocker{match: swDeliveryWriteMatch}
		h, peers := swStartPeers(t, testkit.WithRecorder(rec), testkit.WithPlugins(blocker.Plugin()))
		const address = "engineer-sw-reconnect-invalid@local#sw"
		engineer := swConnectPeer(t, h, "sw-reconnect-invalid-key", "engineer-sw-reconnect-invalid", address)
		swRegisterPeers(t, h, peers, address)
		subA := swOpenSubscription(t, engineer, swCursor("0"))
		subA.awaitActive(swReadTimeout)
		blocker.Arm()
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "invalid reconnect order", Recipients: []string{"engineer-sw-reconnect-invalid"}})
		if got := swDecodeEventNumber(t, subA.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("A event number = %d, want %d", got, n)
		}
		swWaitLogMessage(t, h, "A delivery failure", "notify: write subscription delivery failed")
		blocker.Disarm()
		if delivered := swDeliveredAt(t, h, "engineer-sw-reconnect-invalid", n); delivered != nil {
			t.Fatalf("delivered_at after A failed write = %v, want NULL", *delivered)
		}

		swSettleAdvance(t, h, swWrittenRetention)
		message := swWaitWakeMessage(t, h, peers, address, n)
		if message.Address != address {
			t.Fatalf("invalidation wake address = %q, want %q", message.Address, address)
		}
		if state := swReadState(t, h, "engineer-sw-reconnect-invalid").Wake; state != notify.WakePeers {
			t.Fatalf("wake state after invalidation = %q, want peers", state)
		}

		subB := swOpenSubscription(t, engineer, swCursor(strconv.FormatInt(n-1, 10)))
		subB.awaitActive(swReadTimeout)
		if got := swDecodeEventNumber(t, subB.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("B event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-reconnect-invalid", n)
		samples := swWaitDeliverySamples(t, h, rec, "subscription", 1)
		if samples[0].Labels["project"] != project {
			t.Fatalf("B subscription sample labels = %v, want project %q", samples[0].Labels, project)
		}
		if state := swReadState(t, h, "engineer-sw-reconnect-invalid").Wake; state == notify.WakeSubscription {
			t.Fatalf("wake state after B opened while A invalid = %q, want not subscription", state)
		}

		servedBefore := swServedLogCount(t, h)
		subA.close()
		swWaitStreamClosed(t, h, servedBefore)
		if state := swReadState(t, h, "engineer-sw-reconnect-invalid").Wake; state == notify.WakeSubscription {
			t.Fatalf("wake state after A closed while invalid = %q, want not subscription", state)
		}
		if got := swPeersCount(peers); got != 1 {
			t.Fatalf("peers sent count before pushed = %d, want 1: %+v", got, peers.Sent())
		}

		page := engineer.Pushed(0, n)
		if len(page.Notifications) != 1 || page.Notifications[0].Number != n {
			t.Fatalf("Pushed notifications = %s, want [%d]", describeNotifications(page.Notifications), n)
		}
		if state := swReadState(t, h, "engineer-sw-reconnect-invalid").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after pushed = %q, want subscription", state)
		}
		subB.close()
	})

	t.Run("B without writes makes pushed mismatch and no invalidation", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-reconnect-mismatch@local#sw"
		engineer := swConnectPeer(t, h, "sw-reconnect-mismatch-key", "engineer-sw-reconnect-mismatch", address)
		swRegisterPeers(t, h, peers, address)
		subA := swOpenSubscription(t, engineer, swCursor("0"))
		subA.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "reconnect mismatch", Recipients: []string{"engineer-sw-reconnect-mismatch"}})
		if got := swDecodeEventNumber(t, subA.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("A event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-reconnect-mismatch", n)

		subB := swOpenSubscription(t, engineer, nil)
		active := subB.awaitActive(swReadTimeout)
		if active.Cursor != strconv.FormatInt(n, 10) || active.Truncated {
			t.Fatalf("B Active = %+v, want cursor %d not truncated", active, n)
		}
		servedBefore := swServedLogCount(t, h)
		subA.close()
		swWaitStreamClosed(t, h, servedBefore)

		swSettleAdvance(t, h, swWrittenRetention)
		r, list := swNotifyCall(t, engineer, map[string]any{"pushed": n})
		if r.Err != nil || r.Status != http.StatusOK {
			t.Fatalf("mismatched pushed query: err=%v status=%d code=%q body=%s", r.Err, r.Status, r.Code, r.Body)
		}
		if !slices.Equal(notificationNumbers(list.Notifications), []int64{n}) {
			t.Fatalf("mismatched pushed notifications = %s, want [%d]", describeNotifications(list.Notifications), n)
		}
		if state := swReadState(t, h, "engineer-sw-reconnect-mismatch").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state at 5m after A close = %q, want subscription", state)
		}
		subB.close()
	})
}

// TestNotifySubscriptionWakeWrittenDelivery covers the 写出回报 and
// 写出记录先于 delivered_at fixed rows: subscription written records,
// delivered_at, delivery samples, Pushed query behavior, and write failure.
func TestNotifySubscriptionWakeWrittenDelivery(t *testing.T) {
	t.Run("written report and pushed query", func(t *testing.T) {
		rec := &swRecorder{}
		h := swStart(t, testkit.WithRecorder(rec))
		engineer := h.Session(project, "engineer-sw-written")
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "subscription written report", Recipients: []string{"engineer-sw-written"}})
		createdAt := swNotificationCreatedAt(t, h, n)
		h.Settle()
		h.Clock().Advance(2 * time.Second)
		writtenAt := h.Clock().Now().UTC()

		sub := swOpenSubscription(t, engineer, swCursor("0"))
		active := sub.awaitActive(swReadTimeout)
		if active.Cursor != "0" || active.Truncated {
			t.Fatalf("Active = %+v, want cursor 0 not truncated", active)
		}
		event := sub.nextEvent(swReadTimeout)
		if got := swDecodeEventNumber(t, event); got != n {
			t.Fatalf("event number = %d, want %d", got, n)
		}
		delivered := swWaitDeliveredAt(t, h, "engineer-sw-written", n)
		if !delivered.Equal(writtenAt) {
			t.Fatalf("delivered_at = %v, want written time %v", delivered, writtenAt)
		}
		samples := swWaitDeliverySamples(t, h, rec, "subscription", 1)
		if got := samples[0].Labels["project"]; got != project {
			t.Fatalf("subscription sample project = %q, want %q", got, project)
		}
		if want := delivered.Sub(createdAt).Seconds(); !almostEqual(samples[0].Value, want) || !almostEqual(samples[0].Value, 2) {
			t.Fatalf("subscription sample seconds = %v, want %v (2s)", samples[0].Value, want)
		}

		// The session's Pushed query returns the notification and does not
		// write a second delivery sample because delivered_at is already set.
		page := engineer.Pushed(0, n)
		if len(page.Notifications) != 1 || page.Notifications[0].Number != n {
			t.Fatalf("Pushed notifications = %s, want one notification %d", describeNotifications(page.Notifications), n)
		}
		if state := swReadState(t, h, "engineer-sw-written").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state = %q, want subscription", state)
		}
		if got := len(swDeliverySamples(rec, "subscription")); got != 1 {
			t.Fatalf("subscription samples after Pushed = %d, want 1", got)
		}
		if got := len(swDeliverySamples(rec, "poll_after_wake")); got != 0 {
			t.Fatalf("poll_after_wake samples after already-delivered push = %d, want 0", got)
		}
		sub.close()

		// Replaying from an earlier cursor writes the event again but does not
		// add another delivery sample because delivered_at is already set.
		replay := swOpenSubscription(t, engineer, swCursor("0"))
		replay.awaitActive(swReadTimeout)
		if got := swDecodeEventNumber(t, replay.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("replay event number = %d, want %d", got, n)
		}
		if got := swDeliveredAt(t, h, "engineer-sw-written", n); got == nil || !got.Equal(delivered) {
			t.Fatalf("delivered_at after replay = %v, want unchanged %v", got, delivered)
		}
		if got := len(swDeliverySamples(rec, "subscription")); got != 1 {
			t.Fatalf("subscription samples after replay = %d, want 1", got)
		}
		replay.close()
	})

	t.Run("delivery write failure keeps written record", func(t *testing.T) {
		rec := &swRecorder{}
		blocker := &writeBlocker{match: swDeliveryWriteMatch}
		h := swStart(t, testkit.WithRecorder(rec), testkit.WithPlugins(blocker.Plugin()))
		engineer := h.Session(project, "engineer-sw-delivery-failure")
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "subscription delivery failure", Recipients: []string{"engineer-sw-delivery-failure"}})
		h.Settle()
		h.Clock().Advance(2 * time.Second)
		writtenAt := h.Clock().Now().UTC()

		blocker.Arm()
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event number = %d, want %d", got, n)
		}
		swWaitLogMessage(t, h, "write subscription delivery failed", "notify: write subscription delivery failed")
		if delivered := swDeliveredAt(t, h, "engineer-sw-delivery-failure", n); delivered != nil {
			t.Fatalf("delivered_at after failed write = %v, want NULL", *delivered)
		}
		if got := len(swDeliverySamples(rec, "subscription")); got != 0 {
			t.Fatalf("subscription samples after failed write = %d, want 0", got)
		}
		blocker.Disarm()

		// The written record remains in memory, so Pushed matches and confirms
		// the subscription; the query writes delivered_at and records
		// poll_after_wake.
		page := engineer.Pushed(0, n)
		if len(page.Notifications) != 1 || page.Notifications[0].Number != n {
			t.Fatalf("Pushed notifications = %s, want [%d]", describeNotifications(page.Notifications), n)
		}
		got := swDeliveredAt(t, h, "engineer-sw-delivery-failure", n)
		if got == nil {
			t.Fatal("delivered_at after Pushed = NULL, want a time")
		}
		queryAt := h.Clock().Now().UTC()
		if !got.Equal(queryAt) {
			t.Fatalf("delivered_at after Pushed = %v, want query time %v (written time was %v)", *got, queryAt, writtenAt)
		}
		samples := swWaitDeliverySamples(t, h, rec, "poll_after_wake", 1)
		if samples[0].Labels["project"] != project {
			t.Fatalf("poll_after_wake sample labels = %v, want project %q", samples[0].Labels, project)
		}
		if got := len(swDeliverySamples(rec, "subscription")); got != 0 {
			t.Fatalf("subscription samples after Pushed = %d, want still 0", got)
		}
		if state := swReadState(t, h, "engineer-sw-delivery-failure").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after failed write + Pushed = %q, want subscription", state)
		}
		sub.close()
	})
}

// TestNotifySubscriptionWakeWrittenBeforeDelivery covers 写出记录先于
// delivered_at: Written records the number before its delivery transaction
// starts, so a pushed query while the transaction is paused confirms the
// subscription and the release later writes delivered_at and the sample.
func TestNotifySubscriptionWakeWrittenBeforeDelivery(t *testing.T) {
	rec := &swRecorder{}
	beginBlocker := newSwBeginBlocker(swWrittenDeliveryBegin)
	t.Cleanup(beginBlocker.Release)
	h := swStart(t,
		testkit.WithRecorder(rec),
		testkit.WithPlugins(beginBlocker.Plugin()),
	)
	engineer := h.Session(project, "engineer-sw-written-before")
	earlier := swPublish(t, h, swNoticeSpec{Project: project, Text: "earlier written", Recipients: []string{"engineer-sw-written-before"}})
	n := swPublish(t, h, swNoticeSpec{Project: project, Text: "written before delivered", Recipients: []string{"engineer-sw-written-before"}})
	createdAt := swNotificationCreatedAt(t, h, n)
	h.Settle()
	h.Clock().Advance(2 * time.Second)
	writtenAt := h.Clock().Now().UTC()

	beginBlocker.Arm()
	sub := swOpenSubscription(t, engineer, swCursor("0"))
	sub.awaitActive(swReadTimeout)
	if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != earlier {
		t.Fatalf("first event number = %d, want %d", got, earlier)
	}
	if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
		t.Fatalf("second event number = %d, want %d", got, n)
	}
	select {
	case <-beginBlocker.Hit():
	case <-time.After(swReadTimeout):
		t.Fatal("Written did not reach the delivery transaction begin")
	}
	if delivered := swDeliveredAt(t, h, "engineer-sw-written-before", n); delivered != nil {
		t.Fatalf("delivered_at before delivery tx = %v, want NULL", *delivered)
	}
	if got := len(swDeliverySamples(rec, "subscription")); got != 0 {
		t.Fatalf("subscription samples before delivery tx = %d, want 0", got)
	}

	// after=n is not adopted because offered stayed 0; notification earlier is
	// between acked and after, so this returns only earlier and confirms n
	// without writing n's delivered_at.
	r, list := swNotifyCall(t, engineer, map[string]any{"after": n, "pushed": n})
	if r.Err != nil || r.Status != http.StatusOK {
		t.Fatalf("Pushed while delivery paused: err=%v status=%d code=%q body=%s", r.Err, r.Status, r.Code, r.Body)
	}
	if !slices.Equal(notificationNumbers(list.Notifications), []int64{earlier}) {
		t.Fatalf("Pushed after=%d returned %s, want only #%d", n, describeNotifications(list.Notifications), earlier)
	}
	if state := swReadState(t, h, "engineer-sw-written-before").Wake; state != notify.WakeSubscription {
		t.Fatalf("wake state while delivery paused = %q, want subscription", state)
	}
	if delivered := swDeliveredAt(t, h, "engineer-sw-written-before", n); delivered != nil {
		t.Fatalf("delivered_at after pushed query = %v, want NULL before release", *delivered)
	}
	if got := len(swDeliverySamples(rec, "subscription")); got != 0 {
		t.Fatalf("subscription samples after paused pushed query = %d, want 0", got)
	}

	beginBlocker.Release()
	delivered := swWaitDeliveredAt(t, h, "engineer-sw-written-before", n)
	if !delivered.Equal(writtenAt) {
		t.Fatalf("delivered_at after release = %v, want written time %v", delivered, writtenAt)
	}
	samples := swWaitDeliverySamples(t, h, rec, "subscription", 1)
	if got := samples[0].Labels["project"]; got != project {
		t.Fatalf("subscription sample project = %q, want %q", got, project)
	}
	if want := writtenAt.Sub(createdAt).Seconds(); !almostEqual(samples[0].Value, want) || !almostEqual(samples[0].Value, 2) {
		t.Fatalf("subscription sample seconds = %v, want %v (2s)", samples[0].Value, want)
	}
	sub.close()
}

// TestNotifySubscriptionWakePushedQuery covers pushed confirmation persisting
// after a query transaction failure, notify_reads unchanged by push and guard,
// and pushed returning the same response as a query without pushed.
func TestNotifySubscriptionWakePushedQuery(t *testing.T) {
	t.Run("confirmation survives query transaction failure", func(t *testing.T) {
		blocker := &writeBlocker{match: swProjectRecipientsQueryMatch}
		h := swStart(t, testkit.WithPlugins(blocker.Plugin()))
		engineer := h.Session(project, "engineer-sw-query-failure")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "confirmation transaction failure", Recipients: []string{"engineer-sw-query-failure"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-query-failure", n)

		blocker.Arm()
		r, _ := swNotifyCall(t, engineer, map[string]any{"pushed": n})
		if r.Err != nil {
			t.Fatalf("Pushed query error = %v, want an HTTP problem result", r.Err)
		}
		if r.Status == http.StatusOK {
			t.Fatalf("Pushed query status = 200 body %s, want transaction failure", r.Body)
		}
		if r.Code == "" {
			t.Fatalf("Pushed query failure code is empty; body %s", r.Body)
		}
		if !blocker.Fired() {
			t.Fatal("query failure blocker did not fire")
		}
		blocker.Disarm()

		// The confirmation happened at step 8 before the failed page query and
		// must not roll back, so the subscription is still effective past the
		// written record's five-minute window.
		swSettleAdvance(t, h, swWrittenRetention+time.Second)
		if state := swReadState(t, h, "engineer-sw-query-failure").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after failed query transaction and expiry = %q, want subscription", state)
		}
		sub.close()
	})

	t.Run("guard and subscription write leave notify_reads unchanged", func(t *testing.T) {
		h := swStart(t)
		engineer := h.Session(project, "engineer-sw-guard-reads")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "guard leaves reads", Recipients: []string{"engineer-sw-guard-reads"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-guard-reads", n)
		h.Settle()
		if exists, _, _, _ := swNotifyReadRow(t, h, "engineer-sw-guard-reads"); exists {
			t.Fatal("notify_reads has a row after subscription write, want no row")
		}

		status, body := swNotifyHTTPPath(t, h, engineer, "/api/v1/notify/state", "")
		if status != http.StatusOK {
			t.Fatalf("notify.state status = %d body %s, want 200", status, body)
		}
		if exists, _, _, _ := swNotifyReadRow(t, h, "engineer-sw-guard-reads"); exists {
			t.Fatal("notify_reads has a row after guard, want no row")
		}

		// Taking the pushed number as after without any query sees offered=0,
		// so the larger after is not adopted, acked stays 0 and reset is true.
		r, list := swNotifyCall(t, engineer, map[string]any{"after": n})
		if r.Err != nil || r.Status != http.StatusOK {
			t.Fatalf("after=%d query: err=%v status=%d code=%q body=%s", n, r.Err, r.Status, r.Code, r.Body)
		}
		if !list.Reset {
			t.Fatalf("after=%d reset = false, want reset true because offered stayed 0; body %s", n, r.Body)
		}
		exists, acked, _, _ := swNotifyReadRow(t, h, "engineer-sw-guard-reads")
		if !exists || acked != 0 {
			t.Fatalf("notify_reads after reset query exists=%v acked=%d, want row with acked 0", exists, acked)
		}
		sub.close()
	})

	t.Run("pushed query matches query without pushed", func(t *testing.T) {
		h := swStart(t)
		plain := h.Session(project, "engineer-sw-query-plain")
		pushed := h.Session(project, "engineer-sw-query-pushed")
		sub := swOpenSubscription(t, pushed, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{
			Project:    project,
			Text:       "pushed equals plain",
			Recipients: []string{"engineer-sw-query-plain", "engineer-sw-query-pushed"},
		})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-query-pushed", n)
		h.Settle()
		h.Clock().Advance(time.Second)
		queryAt := h.Clock().Now().UTC()

		plainList := plain.Notifications(0)
		pushedList := pushed.Pushed(0, n)
		if !slices.Equal(notificationNumbers(plainList.Notifications), notificationNumbers(pushedList.Notifications)) {
			t.Fatalf("plain notifications = %s, pushed notifications = %s, want same",
				describeNotifications(plainList.Notifications), describeNotifications(pushedList.Notifications))
		}
		if plainList.Last != pushedList.Last || plainList.More != pushedList.More || plainList.Reset != pushedList.Reset {
			t.Fatalf("plain last/more/reset = %d/%v/%v, pushed = %d/%v/%v, want same",
				plainList.Last, plainList.More, plainList.Reset, pushedList.Last, pushedList.More, pushedList.Reset)
		}
		_, plainAcked, plainOffered, plainQueried := swNotifyReadRow(t, h, "engineer-sw-query-plain")
		_, pushedAcked, pushedOffered, pushedQueried := swNotifyReadRow(t, h, "engineer-sw-query-pushed")
		if plainOffered != n || pushedAcked != plainAcked || pushedOffered != plainOffered {
			t.Fatalf("reads plain acked/offered=%d/%d pushed=%d/%d, want equal with offered %d",
				plainAcked, plainOffered, pushedAcked, pushedOffered, n)
		}
		if plainQueried == nil || pushedQueried == nil || !plainQueried.Equal(queryAt) || !pushedQueried.Equal(queryAt) {
			t.Fatalf("queried_at plain=%v pushed=%v, want both %v", plainQueried, pushedQueried, queryAt)
		}
		if state := swReadState(t, h, "engineer-sw-query-pushed").Wake; state != notify.WakeSubscription {
			t.Fatalf("pushed session wake state = %q, want subscription", state)
		}
		if state := swReadState(t, h, "engineer-sw-query-plain").Wake; state == notify.WakeSubscription {
			t.Fatalf("plain session wake state = %q, want not subscription", state)
		}
		sub.close()
	})
}

func notificationNumbers(list []testkit.Notification) []int64 {
	out := make([]int64, 0, len(list))
	for _, n := range list {
		out = append(out, n.Number)
	}
	return out
}

// TestNotifySubscriptionWakePushedConfirmation covers 订阅由 pushed 确认.
func TestNotifySubscriptionWakePushedConfirmation(t *testing.T) {
	t.Run("pushed within five minutes keeps subscription", func(t *testing.T) {
		h := swStart(t)
		engineer := h.Session(project, "engineer-sw-confirm-within")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "confirm within five", Recipients: []string{"engineer-sw-confirm-within"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event number = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-confirm-within", n)
		swSettleAdvance(t, h, swWrittenRetention-time.Second)
		page := engineer.Pushed(0, n)
		if len(page.Notifications) != 1 || page.Notifications[0].Number != n {
			t.Fatalf("Pushed notifications = %s, want [%d]", describeNotifications(page.Notifications), n)
		}
		swSettleAdvance(t, h, 2*time.Second)
		if state := swReadState(t, h, "engineer-sw-confirm-within").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after confirm past five minutes = %q, want subscription", state)
		}
		sub.close()
	})

	t.Run("pushed second confirms earlier write", func(t *testing.T) {
		h := swStart(t)
		engineer := h.Session(project, "engineer-sw-confirm-second")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		first := swPublish(t, h, swNoticeSpec{Project: project, Text: "confirm first", Recipients: []string{"engineer-sw-confirm-second"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != first {
			t.Fatalf("first event = %d, want %d", got, first)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-confirm-second", first)
		swSettleAdvance(t, h, time.Minute)
		second := swPublish(t, h, swNoticeSpec{Project: project, Text: "confirm second", Recipients: []string{"engineer-sw-confirm-second"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != second {
			t.Fatalf("second event = %d, want %d", got, second)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-confirm-second", second)
		swSettleAdvance(t, h, time.Minute)
		engineer.Pushed(0, second)
		swSettleAdvance(t, h, 3*time.Minute+time.Second)
		if state := swReadState(t, h, "engineer-sw-confirm-second").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after confirming second = %q, want subscription", state)
		}
		sub.close()
	})

	t.Run("zero three four six minute sequence", func(t *testing.T) {
		h := swStart(t)
		engineer := h.Session(project, "engineer-sw-confirm-sequence")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		first := swPublish(t, h, swNoticeSpec{Project: project, Text: "sequence first", Recipients: []string{"engineer-sw-confirm-sequence"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != first {
			t.Fatalf("first event = %d, want %d", got, first)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-confirm-sequence", first)
		swSettleAdvance(t, h, 3*time.Minute)
		second := swPublish(t, h, swNoticeSpec{Project: project, Text: "sequence second", Recipients: []string{"engineer-sw-confirm-sequence"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != second {
			t.Fatalf("second event = %d, want %d", got, second)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-confirm-sequence", second)
		swSettleAdvance(t, h, time.Minute)
		engineer.Pushed(0, first)
		swSettleAdvance(t, h, 2*time.Minute)
		third := swPublish(t, h, swNoticeSpec{Project: project, Text: "sequence third", Recipients: []string{"engineer-sw-confirm-sequence"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != third {
			t.Fatalf("third event = %d, want %d", got, third)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-confirm-sequence", third)
		swSettleAdvance(t, h, 2*time.Minute)
		if state := swReadState(t, h, "engineer-sw-confirm-sequence").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state at 8m = %q, want subscription", state)
		}
		swSettleAdvance(t, h, 3*time.Minute)
		if state := swReadState(t, h, "engineer-sw-confirm-sequence").Wake; state != notify.WakeNone {
			t.Fatalf("wake state at 11m = %q, want none", state)
		}
		sub.close()
	})

	t.Run("reopen B with old cursor after confirm keeps subscription", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			order string
		}{
			{name: "open B then close A", order: "open-first"},
			{name: "close A then open B", order: "close-first"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				beginBlocker := newSwBeginBlocker(swWrittenDeliveryBegin)
				h := swStart(t, testkit.WithPlugins(beginBlocker.Plugin()))
				defer beginBlocker.Release()
				engineer := h.Session(project, "engineer-sw-confirm-reopen")
				subA := swOpenSubscription(t, engineer, swCursor("0"))
				subA.awaitActive(swReadTimeout)
				n := swPublish(t, h, swNoticeSpec{Project: project, Text: "confirm reopen", Recipients: []string{"engineer-sw-confirm-reopen"}})
				if got := swDecodeEventNumber(t, subA.nextEvent(swReadTimeout)); got != n {
					t.Fatalf("A event = %d, want %d", got, n)
				}
				swWaitDeliveredAt(t, h, "engineer-sw-confirm-reopen", n)
				swSettleAdvance(t, h, time.Minute)
				engineer.Pushed(0, n)
				swSettleAdvance(t, h, time.Minute)

				cursor := swCursor(strconv.FormatInt(n-1, 10))
				var subB *swSubscription
				if tc.order == "open-first" {
					beginBlocker.Arm()
					subB = swOpenSubscription(t, engineer, cursor)
					subB.awaitActive(swReadTimeout)
					if got := swDecodeEventNumber(t, subB.nextEvent(swReadTimeout)); got != n {
						t.Fatalf("B event = %d, want %d", got, n)
					}
					select {
					case <-beginBlocker.Hit():
					case <-time.After(swReadTimeout):
						t.Fatal("B Written did not reach delivery transaction")
					}
					beginBlocker.Release()
					servedBefore := swServedLogCount(t, h)
					subA.close()
					swWaitStreamClosed(t, h, servedBefore)
				} else {
					servedBefore := swServedLogCount(t, h)
					subA.close()
					swWaitStreamClosed(t, h, servedBefore)
					beginBlocker.Arm()
					subB = swOpenSubscription(t, engineer, cursor)
					subB.awaitActive(swReadTimeout)
					if got := swDecodeEventNumber(t, subB.nextEvent(swReadTimeout)); got != n {
						t.Fatalf("B event = %d, want %d", got, n)
					}
					select {
					case <-beginBlocker.Hit():
					case <-time.After(swReadTimeout):
						t.Fatal("B Written did not reach delivery transaction")
					}
					beginBlocker.Release()
				}
				swSettleAdvance(t, h, 5*time.Minute)
				if state := swReadState(t, h, "engineer-sw-confirm-reopen").Wake; state != notify.WakeSubscription {
					t.Fatalf("wake state at 7m = %q, want subscription", state)
				}
				subB.close()
			})
		}
	})

	t.Run("mismatched pushed is ignored without error", func(t *testing.T) {
		h := swStart(t)
		engineer := h.Session(project, "engineer-sw-confirm-mismatch")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "confirm mismatch", Recipients: []string{"engineer-sw-confirm-mismatch"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-confirm-mismatch", n)
		swSettleAdvance(t, h, 2*time.Minute)
		page := engineer.Pushed(0, n+100)
		if len(page.Notifications) != 1 || page.Notifications[0].Number != n {
			t.Fatalf("mismatched Pushed notifications = %s, want [%d]", describeNotifications(page.Notifications), n)
		}
		if state := swReadState(t, h, "engineer-sw-confirm-mismatch").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after mismatch at 2m = %q, want subscription", state)
		}
		swSettleAdvance(t, h, 3*time.Minute+time.Second)
		if state := swReadState(t, h, "engineer-sw-confirm-mismatch").Wake; state != notify.WakeNone {
			t.Fatalf("wake state after mismatch at 5m = %q, want none", state)
		}
		sub.close()
	})

	t.Run("invalid pushed arguments", func(t *testing.T) {
		h := swStart(t)
		engineer := h.Session(project, "engineer-sw-confirm-invalid")
		swPublish(t, h, swNoticeSpec{Project: project, Text: "invalid pushed args", Recipients: []string{"engineer-sw-confirm-invalid"}})
		h.Settle()
		for _, query := range []string{"?pushed=0", "?pushed=-1", "?pushed=abc", "?pushed=1.5"} {
			status, body := swNotifyHTTP(t, h, engineer, query)
			if status != http.StatusBadRequest {
				t.Fatalf("HTTP %s status = %d body %s, want 400", query, status, body)
			}
			if !strings.Contains(string(body), "invalid-argument") {
				t.Fatalf("HTTP %s body = %s, want invalid-argument", query, body)
			}
		}
		for _, value := range []any{int64(0), int64(-1), "abc"} {
			r, _ := swNotifyCall(t, engineer, map[string]any{"pushed": value})
			if r.Status != http.StatusBadRequest || r.Code != "invalid-argument" {
				t.Fatalf("MCP pushed=%v: err=%v status=%d code=%q body=%s, want 400 invalid-argument",
					value, r.Err, r.Status, r.Code, r.Body)
			}
		}
		if exists, _, _, _ := swNotifyReadRow(t, h, "engineer-sw-confirm-invalid"); exists {
			t.Fatal("notify_reads has a row after invalid pushed arguments, want no row")
		}
	})
}

// TestNotifySubscriptionWakeBoundary covers the manual-clock 5-minute
// boundaries for an unconfirmed subscription write.
func TestNotifySubscriptionWakeBoundary(t *testing.T) {
	for _, tc := range []struct {
		name   string
		elapse time.Duration
		want   notify.Wake
	}{
		{name: "4m59s still subscription", elapse: swWrittenRetention - time.Second, want: notify.WakeSubscription},
		{name: "5m invalid", elapse: swWrittenRetention, want: notify.WakeNone},
		{name: "5m1s invalid", elapse: swWrittenRetention + time.Second, want: notify.WakeNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := swStart(t)
			engineer := h.Session(project, "engineer-sw-boundary")
			sub := swOpenSubscription(t, engineer, swCursor("0"))
			sub.awaitActive(swReadTimeout)
			n := swPublish(t, h, swNoticeSpec{Project: project, Text: "boundary", Recipients: []string{"engineer-sw-boundary"}})
			if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
				t.Fatalf("event = %d, want %d", got, n)
			}
			swWaitDeliveredAt(t, h, "engineer-sw-boundary", n)
			swWaitExpiryWaiter(t, h, h.Clock().Now().UTC().Add(swWrittenRetention))
			swSettleAdvance(t, h, tc.elapse)
			if state := swReadState(t, h, "engineer-sw-boundary").Wake; state != tc.want {
				t.Fatalf("wake state after %s = %q, want %q", tc.elapse, state, tc.want)
			}
			sub.close()
		})
	}
}

// TestNotifySubscriptionWakeInvalidation covers 订阅判为失效.
func TestNotifySubscriptionWakeInvalidation(t *testing.T) {
	t.Run("invalid subscription still writes and restores on pushed", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-invalid@local#sw"
		engineer := swConnectPeer(t, h, "sw-invalid-key", "engineer-sw-invalid", address)
		swRegisterPeers(t, h, peers, address)
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		first := swPublish(t, h, swNoticeSpec{Project: project, Text: "invalid first", Recipients: []string{"engineer-sw-invalid"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != first {
			t.Fatalf("first event = %d, want %d", got, first)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-invalid", first)
		swWaitExpiryWaiter(t, h, h.Clock().Now().UTC().Add(swWrittenRetention))
		swSettleAdvance(t, h, swWrittenRetention)
		swWaitWake(t, h, "invalidation wake state", "engineer-sw-invalid", notify.WakePeers)
		swWaitWakeMessage(t, h, peers, address, first)
		swSettleAdvance(t, h, swWakeCoalesce+time.Second)

		second := swPublish(t, h, swNoticeSpec{Project: project, Text: "invalid second", Recipients: []string{"engineer-sw-invalid"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != second {
			t.Fatalf("second event = %d, want %d", got, second)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-invalid", second)
		swWaitWakeMessage(t, h, peers, address, second)
		if state := swReadState(t, h, "engineer-sw-invalid").Wake; state != notify.WakePeers {
			t.Fatalf("wake state while invalid = %q, want peers", state)
		}

		page := engineer.Pushed(0, second)
		if len(page.Notifications) < 1 {
			t.Fatalf("Pushed notifications = %s, want notifications", describeNotifications(page.Notifications))
		}
		if state := swReadState(t, h, "engineer-sw-invalid").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after pushed within five minutes = %q, want subscription", state)
		}
		sub.close()
	})

	t.Run("pushed after five minutes does not restore", func(t *testing.T) {
		h := swStart(t)
		engineer := h.Session(project, "engineer-sw-invalid-late")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "late pushed", Recipients: []string{"engineer-sw-invalid-late"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-invalid-late", n)
		swSettleAdvance(t, h, swWrittenRetention)
		if state := swReadState(t, h, "engineer-sw-invalid-late").Wake; state != notify.WakeNone {
			t.Fatalf("wake state at 5m = %q, want none", state)
		}
		swSettleAdvance(t, h, time.Minute)
		engineer.Pushed(0, n)
		if state := swReadState(t, h, "engineer-sw-invalid-late").Wake; state != notify.WakeNone {
			t.Fatalf("wake state after late pushed = %q, want none", state)
		}
		sub.close()
	})

	t.Run("restart starts without invalidation", func(t *testing.T) {
		h := swStart(t)
		const key = "sw-invalid-restart-key"
		engineer := swConnectPeer(t, h, key, "engineer-sw-invalid-restart", "")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "restart invalid", Recipients: []string{"engineer-sw-invalid-restart"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-invalid-restart", n)
		swSettleAdvance(t, h, swWrittenRetention)
		if state := swReadState(t, h, "engineer-sw-invalid-restart").Wake; state != notify.WakeNone {
			t.Fatalf("wake state before restart = %q, want none", state)
		}

		h.Restart()
		reconnected := h.Connect(key)
		afterRestart := swOpenSubscription(t, reconnected, nil)
		afterRestart.awaitActive(swReadTimeout)
		if state := swReadState(t, h, "engineer-sw-invalid-restart").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after restart and new subscription = %q, want subscription", state)
		}
		afterRestart.close()
	})

	t.Run("close all and reopen clears invalid and suppresses written wake", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-reopen@local#sw"
		engineer := swConnectPeer(t, h, "sw-reopen-key", "engineer-sw-reopen", address)
		swRegisterPeers(t, h, peers, address)
		subA := swOpenSubscription(t, engineer, swCursor("0"))
		subA.awaitActive(swReadTimeout)
		first := swPublish(t, h, swNoticeSpec{Project: project, Text: "reopen first", Recipients: []string{"engineer-sw-reopen"}})
		if got := swDecodeEventNumber(t, subA.nextEvent(swReadTimeout)); got != first {
			t.Fatalf("A event = %d, want %d", got, first)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-reopen", first)
		swSettleAdvance(t, h, swWrittenRetention)
		swWaitWake(t, h, "wake state after invalid", "engineer-sw-reopen", notify.WakePeers)
		swWaitWakeMessage(t, h, peers, address, first)

		servedBefore := swServedLogCount(t, h)
		subA.close()
		swWaitStreamClosed(t, h, servedBefore)
		if got := len(swWakeMessages(peers)); got != 1 {
			t.Fatalf("wake messages after close invalid subscription = %d, want 1: %+v", got, swWakeMessages(peers))
		}
		swSettleAdvance(t, h, swWakeCoalesce)
		if got := len(swWakeMessages(peers)); got != 1 {
			t.Fatalf("wake messages after close backfill window = %d, want 1: %+v", got, swWakeMessages(peers))
		}

		subB := swOpenSubscription(t, engineer, swCursor(strconv.FormatInt(first, 10)))
		subB.awaitActive(swReadTimeout)
		if state := swReadState(t, h, "engineer-sw-reopen").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after reopening without pushed = %q, want subscription", state)
		}
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		second := swPublish(t, h, swNoticeSpec{Project: project, Text: "reopen second", Recipients: []string{"engineer-sw-reopen"}})
		if got := swDecodeEventNumber(t, subB.nextEvent(swReadTimeout)); got != second {
			t.Fatalf("B event = %d, want %d", got, second)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-reopen", second)
		swWaitCoalescingWaiter(t, h, baseline)
		swSettleAdvance(t, h, swWakeCoalesce)
		if got := len(swWakeMessages(peers)); got != 1 {
			t.Fatalf("wake messages after new subscription wrote = %d, want still 1: %+v", got, swWakeMessages(peers))
		}
		subB.close()
	})
}

// TestNotifySubscriptionWakePeerIndependence covers 唤醒失效 rows: woken does
// not restore an invalid subscription and pushed does not confirm peers wakes.
func TestNotifySubscriptionWakePeerIndependence(t *testing.T) {
	t.Run("woken does not restore invalid subscription", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-woken@local#sw"
		engineer := swConnectPeer(t, h, "sw-woken-key", "engineer-sw-woken", address)
		swRegisterPeers(t, h, peers, address)
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		first := swPublish(t, h, swNoticeSpec{Project: project, Text: "woken first", Recipients: []string{"engineer-sw-woken"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != first {
			t.Fatalf("first event = %d, want %d", got, first)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-woken", first)
		swSettleAdvance(t, h, swWrittenRetention)
		swWaitWake(t, h, "wake state after invalid", "engineer-sw-woken", notify.WakePeers)
		swWaitWakeMessage(t, h, peers, address, first)
		swSettleAdvance(t, h, swWakeCoalesce+time.Second)

		second := swPublish(t, h, swNoticeSpec{Project: project, Text: "woken second", Recipients: []string{"engineer-sw-woken"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != second {
			t.Fatalf("second event = %d, want %d", got, second)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-woken", second)
		swWaitWakeMessage(t, h, peers, address, second)

		// woken matches first (sent within five minutes) and confirms peers,
		// but pushed=first no longer matches the written record, so the
		// subscription stays invalid.
		r, _ := swNotifyCall(t, engineer, map[string]any{"woken": first, "pushed": first})
		if r.Err != nil || r.Status != http.StatusOK {
			t.Fatalf("woken+pushed query: err=%v status=%d code=%q body=%s", r.Err, r.Status, r.Code, r.Body)
		}
		if state := swReadState(t, h, "engineer-sw-woken").Wake; state != notify.WakePeers {
			t.Fatalf("wake state after woken matched and pushed mismatched = %q, want peers", state)
		}
		swSettleAdvance(t, h, swWakeCoalesce+time.Second)

		third := swPublish(t, h, swNoticeSpec{Project: project, Text: "woken third", Recipients: []string{"engineer-sw-woken"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != third {
			t.Fatalf("third event = %d, want %d", got, third)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-woken", third)
		swWaitWakeMessage(t, h, peers, address, third)
		if state := swReadState(t, h, "engineer-sw-woken").Wake; state != notify.WakePeers {
			t.Fatalf("wake state with invalid subscription writing again = %q, want peers", state)
		}

		engineer.Pushed(0, second)
		if state := swReadState(t, h, "engineer-sw-woken").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after pushed matched second = %q, want subscription", state)
		}
		sub.close()
	})

	t.Run("pushed does not confirm peers wake", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-pushed-peers@local#sw"
		engineer := swConnectPeer(t, h, "sw-pushed-peers-key", "engineer-sw-pushed-peers", address)
		swRegisterPeers(t, h, peers, address)
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		first := swPublish(t, h, swNoticeSpec{Project: project, Text: "peers first", Recipients: []string{"engineer-sw-pushed-peers"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != first {
			t.Fatalf("first event = %d, want %d", got, first)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-pushed-peers", first)
		swSettleAdvance(t, h, swWrittenRetention)
		swWaitWakeMessage(t, h, peers, address, first)
		swSettleAdvance(t, h, swWakeCoalesce+time.Second)

		second := swPublish(t, h, swNoticeSpec{Project: project, Text: "peers second", Recipients: []string{"engineer-sw-pushed-peers"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != second {
			t.Fatalf("second event = %d, want %d", got, second)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-pushed-peers", second)
		swWaitWakeMessage(t, h, peers, address, second)
		swSettleAdvance(t, h, time.Second)

		// pushed restores the subscription; peers wake second stays
		// unconfirmed and expires five minutes after send.
		engineer.Pushed(0, second)
		if state := swReadState(t, h, "engineer-sw-pushed-peers").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after pushed = %q, want subscription", state)
		}
		swSettleAdvance(t, h, swWrittenRetention)
		if state := swReadState(t, h, "engineer-sw-pushed-peers").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state with subscription priority after peers expiry = %q, want subscription", state)
		}
		servedBefore := swServedLogCount(t, h)
		sub.close()
		swWaitStreamClosed(t, h, servedBefore)
		if state := swReadState(t, h, "engineer-sw-pushed-peers").Wake; state != notify.WakeIneffective {
			t.Fatalf("wake state after closing subscription and unconfirmed peers wake = %q, want ineffective", state)
		}
	})
}

// TestNotifySubscriptionWakePerWriteTimers covers 每一次未确认的写出各自计时.
func TestNotifySubscriptionWakePerWriteTimers(t *testing.T) {
	h, peers := swStartPeers(t)
	const address = "engineer-sw-per-write@local#sw"
	engineer := swConnectPeer(t, h, "sw-per-write-key", "engineer-sw-per-write", address)
	swRegisterPeers(t, h, peers, address)
	sub := swOpenSubscription(t, engineer, swCursor("0"))
	sub.awaitActive(swReadTimeout)

	first := swPublish(t, h, swNoticeSpec{Project: project, Text: "per-write first at 0m", Recipients: []string{"engineer-sw-per-write"}})
	if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != first {
		t.Fatalf("first event = %d, want %d", got, first)
	}
	swWaitDeliveredAt(t, h, "engineer-sw-per-write", first)
	swSettleAdvance(t, h, 4*time.Minute)
	if got := len(swWakeMessages(peers)); got != 0 {
		t.Fatalf("wake messages at 4m = %d, want 0: %+v", got, swWakeMessages(peers))
	}

	second := swPublish(t, h, swNoticeSpec{Project: project, Text: "per-write second at 4m", Recipients: []string{"engineer-sw-per-write"}})
	if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != second {
		t.Fatalf("second event = %d, want %d", got, second)
	}
	swWaitDeliveredAt(t, h, "engineer-sw-per-write", second)
	swSettleAdvance(t, h, time.Minute)
	message := swWaitWakeMessage(t, h, peers, address, second)
	if message.Address != address || message.SentAt != h.Clock().Now().UTC() {
		t.Fatalf("5m invalidation wake = %+v, want at %v to %q", message, h.Clock().Now().UTC(), address)
	}
	if state := swReadState(t, h, "engineer-sw-per-write").Wake; state != notify.WakePeers {
		t.Fatalf("wake state at 5m = %q, want peers", state)
	}
	if got := len(swWakeMessages(peers)); got != 1 {
		t.Fatalf("wake messages after invalidation = %d, want 1: %+v", got, swWakeMessages(peers))
	}

	swSettleAdvance(t, h, 4*time.Minute)
	if state := swReadState(t, h, "engineer-sw-per-write").Wake; state != notify.WakePeers {
		t.Fatalf("wake state at 9m = %q, want peers", state)
	}
	if got := len(swWakeMessages(peers)); got != 1 {
		t.Fatalf("wake messages at 9m = %d, want still 1: %+v", got, swWakeMessages(peers))
	}
	sub.close()
}

// TestNotifySubscriptionWakeBackfill covers 订阅结束、接替和失效时补发 and
// 两个订阅先后结束不重复唤醒.
func TestNotifySubscriptionWakeBackfill(t *testing.T) {
	t.Run("unique close backfills immediately", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-backfill-close@local#sw"
		engineer := swConnectPeer(t, h, "sw-backfill-close-key", "engineer-sw-backfill-close", address)
		swRegisterPeers(t, h, peers, address)
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "backfill close", Recipients: []string{"engineer-sw-backfill-close"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-backfill-close", n)
		swWaitCoalescingWaiter(t, h, baseline)
		swSettleAdvance(t, h, swWakeCoalesce)
		if got := len(swWakeMessages(peers)); got != 0 {
			t.Fatalf("wake messages before close = %d, want 0: %+v", got, swWakeMessages(peers))
		}
		servedBefore := swServedLogCount(t, h)
		closeTime := h.Clock().Now().UTC()
		sub.close()
		swWaitStreamClosed(t, h, servedBefore)
		sent := swWaitPeersMessages(t, h, peers, 1)
		if len(sent) != 1 || sent[0].Address != address || sent[0].Text != streamWakeMessage(n) || !sent[0].SentAt.Equal(closeTime) {
			t.Fatalf("close backfill = %+v, want one at %v to %q with %q", sent, closeTime, address, streamWakeMessage(n))
		}
		if state := swReadState(t, h, "engineer-sw-backfill-close").Wake; state != notify.WakePeers {
			t.Fatalf("wake state after close = %q, want peers", state)
		}
	})

	t.Run("takeover backfills to new address", func(t *testing.T) {
		const (
			name    = "engineer-sw-backfill-takeover"
			oldKey  = "sw-backfill-takeover-old"
			newKey  = "sw-backfill-takeover-new"
			oldAddr = "engineer-sw-backfill-old@local#sw"
			newAddr = "engineer-sw-backfill-new@local#sw"
		)
		h, peers := swStartPeers(t)
		swRegisterPeers(t, h, peers, oldAddr)
		oldSession := swConnectPeer(t, h, oldKey, name, oldAddr)
		subA := swOpenSubscription(t, oldSession, swCursor("0"))
		subA.awaitActive(swReadTimeout)
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "backfill takeover", Recipients: []string{name}})
		if got := swDecodeEventNumber(t, subA.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("A event = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, name, n)
		swWaitCoalescingWaiter(t, h, baseline)
		swSettleAdvance(t, h, swWakeCoalesce)
		if got := len(swWakeMessages(peers)); got != 0 {
			t.Fatalf("wake messages before takeover = %d, want 0: %+v", got, swWakeMessages(peers))
		}
		servedBefore := swServedLogCount(t, h)
		swConnectPeer(t, h, newKey, name, newAddr)
		message := swWaitWakeMessage(t, h, peers, newAddr, n)
		if message.Address != newAddr {
			t.Fatalf("takeover backfill address = %q, want %q", message.Address, newAddr)
		}
		swWaitStreamClosed(t, h, servedBefore)
		h.Settle()
		for _, sent := range swWakeMessages(peers) {
			if sent.Address == oldAddr {
				t.Fatalf("old address received a wake after takeover: %+v", sent)
			}
		}
		if got := len(swWakeMessages(peers)); got != 1 {
			t.Fatalf("wake messages after takeover = %d, want one: %+v", got, swWakeMessages(peers))
		}
	})

	t.Run("A writes open B without cursor close A wakes at expiry", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-backfill-b-nil@local#sw"
		engineer := swConnectPeer(t, h, "sw-backfill-b-nil-key", "engineer-sw-backfill-b-nil", address)
		swRegisterPeers(t, h, peers, address)
		subA := swOpenSubscription(t, engineer, swCursor("0"))
		subA.awaitActive(swReadTimeout)
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "backfill B no cursor", Recipients: []string{"engineer-sw-backfill-b-nil"}})
		if got := swDecodeEventNumber(t, subA.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("A event = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-backfill-b-nil", n)
		swWaitCoalescingWaiter(t, h, baseline)
		subB := swOpenSubscription(t, engineer, nil)
		active := subB.awaitActive(swReadTimeout)
		if active.Cursor != strconv.FormatInt(n, 10) || active.Truncated {
			t.Fatalf("B Active = %+v, want cursor %d not truncated", active, n)
		}
		servedBefore := swServedLogCount(t, h)
		subA.close()
		swWaitStreamClosed(t, h, servedBefore)
		swSettleAdvance(t, h, swWakeCoalesce)
		swWaitWakeMessage(t, h, peers, address, n)
		if got := len(swWakeMessages(peers)); got != 1 {
			t.Fatalf("wake messages after B no cursor close = %d, want 1: %+v", got, swWakeMessages(peers))
		}
		subB.close()
	})

	t.Run("B written keeps A close suppressed", func(t *testing.T) {
		beginBlocker := newSwBeginBlocker(swWrittenDeliveryBegin)
		h, peers := swStartPeers(t, testkit.WithPlugins(beginBlocker.Plugin()))
		defer beginBlocker.Release()
		const address = "engineer-sw-backfill-both@local#sw"
		engineer := swConnectPeer(t, h, "sw-backfill-both-key", "engineer-sw-backfill-both", address)
		swRegisterPeers(t, h, peers, address)
		subA := swOpenSubscription(t, engineer, swCursor("0"))
		subA.awaitActive(swReadTimeout)
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "backfill both wrote", Recipients: []string{"engineer-sw-backfill-both"}})
		if got := swDecodeEventNumber(t, subA.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("A event = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-backfill-both", n)
		swWaitCoalescingWaiter(t, h, baseline)

		beginBlocker.Arm()
		subB := swOpenSubscription(t, engineer, swCursor(strconv.FormatInt(n-1, 10)))
		subB.awaitActive(swReadTimeout)
		if got := swDecodeEventNumber(t, subB.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("B event = %d, want %d", got, n)
		}
		select {
		case <-beginBlocker.Hit():
		case <-time.After(swReadTimeout):
			t.Fatal("B Written did not reach delivery transaction")
		}
		beginBlocker.Release()

		servedBefore := swServedLogCount(t, h)
		subA.close()
		swWaitStreamClosed(t, h, servedBefore)
		swSettleAdvance(t, h, swWakeCoalesce)
		if got := len(swWakeMessages(peers)); got != 0 {
			t.Fatalf("wake messages with B written record = %d, want 0: %+v", got, swWakeMessages(peers))
		}
		if state := swReadState(t, h, "engineer-sw-backfill-both").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state = %q, want subscription", state)
		}
		subB.close()
	})

	t.Run("query after save prevents backfill", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-backfill-queried@local#sw"
		engineer := swConnectPeer(t, h, "sw-backfill-queried-key", "engineer-sw-backfill-queried", address)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "queried before backfill", Recipients: []string{"engineer-sw-backfill-queried"}})
		swSettleAdvance(t, h, time.Second)
		list := engineer.Notifications(0)
		if len(list.Notifications) != 1 || list.Notifications[0].Number != n {
			t.Fatalf("query notifications = %s, want [%d]", describeNotifications(list.Notifications), n)
		}
		swRegisterPeers(t, h, peers, address)
		if got := len(swWakeMessages(peers)); got != 0 {
			t.Fatalf("registration backfill woke queried session %d times, want 0", got)
		}
		sub := swOpenSubscription(t, engineer, swCursor(strconv.FormatInt(n, 10)))
		sub.awaitActive(swReadTimeout)
		servedBefore := swServedLogCount(t, h)
		sub.close()
		swWaitStreamClosed(t, h, servedBefore)
		h.Settle()
		if got := len(swWakeMessages(peers)); got != 0 {
			t.Fatalf("close backfill woke queried session %d times, want 0", got)
		}
	})

	t.Run("two subscriptions close sequentially yield one wake", func(t *testing.T) {
		beginBlocker := newSwBeginBlocker(swWrittenDeliveryBegin)
		h, peers := swStartPeers(t, testkit.WithPlugins(beginBlocker.Plugin()))
		defer beginBlocker.Release()
		const address = "engineer-sw-two-subs@local#sw"
		engineer := swConnectPeer(t, h, "sw-two-subs-key", "engineer-sw-two-subs", address)
		swRegisterPeers(t, h, peers, address)
		subA := swOpenSubscription(t, engineer, swCursor("0"))
		subA.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "two subs sequential close", Recipients: []string{"engineer-sw-two-subs"}})
		if got := swDecodeEventNumber(t, subA.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("A event = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-two-subs", n)

		beginBlocker.Arm()
		subB := swOpenSubscription(t, engineer, swCursor(strconv.FormatInt(n-1, 10)))
		subB.awaitActive(swReadTimeout)
		if got := swDecodeEventNumber(t, subB.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("B event = %d, want %d", got, n)
		}
		select {
		case <-beginBlocker.Hit():
		case <-time.After(swReadTimeout):
			t.Fatal("B Written did not reach delivery transaction")
		}
		beginBlocker.Release()

		servedBefore := swServedLogCount(t, h)
		subA.close()
		swWaitStreamClosed(t, h, servedBefore)
		swSettleAdvance(t, h, swWakeCoalesce)
		if got := len(swWakeMessages(peers)); got != 0 {
			t.Fatalf("wake messages after first close = %d, want 0: %+v", got, swWakeMessages(peers))
		}
		swSettleAdvance(t, h, 20*time.Second)
		servedBefore = swServedLogCount(t, h)
		subB.close()
		swWaitStreamClosed(t, h, servedBefore)
		swWaitWakeMessage(t, h, peers, address, n)
		if got := len(swWakeMessages(peers)); got != 1 {
			t.Fatalf("wake messages after both subscriptions closed = %d, want 1: %+v", got, swWakeMessages(peers))
		}
	})
}

// TestNotifySubscriptionWakeContextEndAndClose covers 上下文结束与 Close
// 之间的写出回报.
func TestNotifySubscriptionWakeContextEndAndClose(t *testing.T) {
	t.Run("Written after context end before Close", func(t *testing.T) {
		rec := &swRecorder{}
		beginBlocker := newSwBeginBlocker(swWrittenDeliveryBegin)
		h, peers := swStartPeers(t, testkit.WithRecorder(rec), testkit.WithPlugins(beginBlocker.Plugin()))
		defer beginBlocker.Release()
		const address = "engineer-sw-context-end@local#sw"
		engineer := swConnectPeer(t, h, "sw-context-end-key", "engineer-sw-context-end", address)
		swRegisterPeers(t, h, peers, address)
		beginBlocker.Arm()
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		baseline := h.Clock().WaitersFor(swWakeCoalesce)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "context end before close", Recipients: []string{"engineer-sw-context-end"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event = %d, want %d", got, n)
		}
		writtenAt := h.Clock().Now().UTC()
		servedBefore := swServedLogCount(t, h)
		sub.cancel()
		select {
		case <-beginBlocker.Hit():
		case <-time.After(swReadTimeout):
			t.Fatal("Written did not reach delivery transaction")
		}
		beginBlocker.Release()
		delivered := swWaitDeliveredAt(t, h, "engineer-sw-context-end", n)
		if !delivered.Equal(writtenAt) {
			t.Fatalf("delivered_at after context end Written = %v, want %v", delivered, writtenAt)
		}
		samples := swWaitDeliverySamples(t, h, rec, "subscription", 1)
		if samples[0].Labels["project"] != project {
			t.Fatalf("subscription sample labels = %v, want project %q", samples[0].Labels, project)
		}
		swWaitCoalescingWaiter(t, h, baseline)
		swWaitStreamClosed(t, h, servedBefore)
		if got := len(swWakeMessages(peers)); got != 0 {
			t.Fatalf("wake messages before coalescing expiry = %d, want 0: %+v", got, swWakeMessages(peers))
		}
		swSettleAdvance(t, h, swWakeCoalesce)
		swWaitWakeMessage(t, h, peers, address, n)
		if state := swReadState(t, h, "engineer-sw-context-end").Wake; state != notify.WakePeers {
			t.Fatalf("wake state after close backfill = %q, want peers", state)
		}
	})

	t.Run("no reconnect then new subscription after five minutes", func(t *testing.T) {
		h := swStart(t)
		engineer := h.Session(project, "engineer-sw-context-reopen")
		sub := swOpenSubscription(t, engineer, swCursor("0"))
		sub.awaitActive(swReadTimeout)
		n := swPublish(t, h, swNoticeSpec{Project: project, Text: "context no reconnect", Recipients: []string{"engineer-sw-context-reopen"}})
		if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != n {
			t.Fatalf("event = %d, want %d", got, n)
		}
		swWaitDeliveredAt(t, h, "engineer-sw-context-reopen", n)
		servedBefore := swServedLogCount(t, h)
		sub.close()
		swWaitStreamClosed(t, h, servedBefore)
		swSettleAdvance(t, h, swWrittenRetention)
		if state := swReadState(t, h, "engineer-sw-context-reopen").Wake; state != notify.WakeNone {
			t.Fatalf("wake state after five minutes without reconnect = %q, want none", state)
		}
		next := swOpenSubscription(t, engineer, nil)
		next.awaitActive(swReadTimeout)
		if state := swReadState(t, h, "engineer-sw-context-reopen").Wake; state != notify.WakeSubscription {
			t.Fatalf("wake state after new subscription without pushed = %q, want subscription", state)
		}
		next.close()
	})
}

// TestNotifySubscriptionWakeConcurrent interleaves subscriptions, queries,
// writes, expiry, and sends under the race detector.
func TestNotifySubscriptionWakeConcurrent(t *testing.T) {
	t.Run("open close confirm expiry and sends interleaved", func(t *testing.T) {
		h, peers := swStartPeers(t)
		const address = "engineer-sw-concurrent@local#sw"
		engineer := swConnectPeer(t, h, "sw-concurrent-key", "engineer-sw-concurrent", address)
		swRegisterPeers(t, h, peers, address)

		longCtx, longCancel := context.WithCancel(context.Background())
		longSub, err := engineer.Subscribe(longCtx, eventsclient.StreamRequest{Name: swEventName, Cursor: swCursor("0")})
		if err != nil {
			t.Fatalf("long Subscribe: %v", err)
		}
		longDone := make(chan struct{})
		go func() {
			defer close(longDone)
			for {
				if _, nextErr := longSub.Next(); nextErr != nil {
					return
				}
			}
		}()

		errCh := make(chan error, 64)
		var queryWG sync.WaitGroup
		var queryStop atomic.Bool
		for worker := 0; worker < 2; worker++ {
			queryWG.Add(1)
			go func(id int) {
				defer queryWG.Done()
				for !queryStop.Load() {
					r := engineer.Call("notify.events", map[string]any{"pushed": int64(999999)})
					if r.Err != nil {
						errCh <- fmt.Errorf("query worker %d: %w", id, r.Err)
						return
					}
					if r.Status != http.StatusOK {
						errCh <- fmt.Errorf("query worker %d: status %d code %q", id, r.Status, r.Code)
						return
					}
					runtime.Gosched()
				}
			}(worker)
		}

		var openerWG sync.WaitGroup
		var openerStop atomic.Bool
		for worker := 0; worker < 2; worker++ {
			openerWG.Add(1)
			go func(id int) {
				defer openerWG.Done()
				for !openerStop.Load() {
					ctx, cancel := context.WithCancel(context.Background())
					sub, subErr := engineer.Subscribe(ctx, eventsclient.StreamRequest{Name: swEventName, Cursor: swCursor("0")})
					if subErr != nil {
						cancel()
						errCh <- fmt.Errorf("opener %d: %w", id, subErr)
						return
					}
					if _, nextErr := sub.Next(); nextErr != nil && ctx.Err() == nil && !strings.Contains(nextErr.Error(), "closed") {
						errCh <- fmt.Errorf("opener %d read: %w", id, nextErr)
					}
					_ = sub.Close()
					cancel()
					runtime.Gosched()
				}
			}(worker)
		}

		for i := 0; i < 8; i++ {
			swPublish(t, h, swNoticeSpec{Project: project, Text: fmt.Sprintf("concurrent notice %d", i), Recipients: []string{"engineer-sw-concurrent"}})
			h.Clock().Advance(2 * time.Second)
		}
		queryStop.Store(true)
		queryWG.Wait()
		finalNumber := swPublish(t, h, swNoticeSpec{Project: project, Text: "concurrent final", Recipients: []string{"engineer-sw-concurrent"}})
		h.Clock().Advance(swWrittenRetention + time.Second)
		openerStop.Store(true)
		openerWG.Wait()
		longCancel()
		_ = longSub.Close()
		<-longDone
		h.Settle()

		close(errCh)
		for err := range errCh {
			t.Fatalf("concurrent operation failed: %v", err)
		}
		wakes := swWakeMessages(peers)
		if len(wakes) == 0 {
			t.Fatalf("no peers wake after concurrent expiry; final notification %d", finalNumber)
		}
		var previous int64
		for _, message := range wakes {
			if message.Address != address {
				t.Fatalf("wake address = %q, want %q", message.Address, address)
			}
			number := swPeerWakeNumber(t, message)
			if number <= previous {
				t.Fatalf("wake numbers not strictly increasing: %+v", wakes)
			}
			previous = number
		}
		if previous < finalNumber {
			t.Fatalf("highest wake number = %d, want at least final notification %d", previous, finalNumber)
		}
	})

	t.Run("takeover open close expiry and send interleaved", func(t *testing.T) {
		const (
			name    = "engineer-sw-concurrent-takeover"
			oldKey  = "sw-concurrent-takeover-old"
			newKey  = "sw-concurrent-takeover-new"
			oldAddr = "engineer-sw-concurrent-takeover-old@local#sw"
			newAddr = "engineer-sw-concurrent-takeover-new@local#sw"
		)
		h, peers := swStartPeers(t)
		swRegisterPeers(t, h, peers, oldAddr)
		oldSession := swConnectPeer(t, h, oldKey, name, oldAddr)
		subLong := swOpenSubscription(t, oldSession, swCursor("0"))
		subLong.awaitActive(swReadTimeout)
		subShort := swOpenSubscription(t, oldSession, swCursor("0"))
		subShort.awaitActive(swReadTimeout)
		first := swPublish(t, h, swNoticeSpec{Project: project, Text: "concurrent takeover first", Recipients: []string{name}})
		if got := swDecodeEventNumber(t, subLong.nextEvent(swReadTimeout)); got != first {
			t.Fatalf("long event = %d, want %d", got, first)
		}
		if got := swDecodeEventNumber(t, subShort.nextEvent(swReadTimeout)); got != first {
			t.Fatalf("short event = %d, want %d", got, first)
		}
		swWaitDeliveredAt(t, h, name, first)

		newSession := h.Connect(newKey)
		shortClosed := make(chan struct{})
		go func() {
			defer close(shortClosed)
			subShort.close()
		}()
		// Takeover commits while the old short subscription Close runs.
		swConnectPeer(t, h, newKey, name, newAddr)
		<-shortClosed

		newCtx, newCancel := context.WithCancel(context.Background())
		newReady := make(chan error, 1)
		var newWG sync.WaitGroup
		newWG.Add(1)
		go func() {
			defer newWG.Done()
			sub, subErr := newSession.Subscribe(newCtx, eventsclient.StreamRequest{Name: swEventName, Cursor: swCursor("0")})
			if subErr != nil {
				newReady <- subErr
				return
			}
			newReady <- nil
			for {
				if _, nextErr := sub.Next(); nextErr != nil {
					return
				}
			}
		}()
		if subErr := <-newReady; subErr != nil {
			t.Fatalf("new subscription failed: %v", subErr)
		}
		second := swPublish(t, h, swNoticeSpec{Project: project, Text: "concurrent takeover second", Recipients: []string{name}})
		swWaitDeliveredAt(t, h, name, second)
		h.Clock().Advance(swWakeCoalesce + time.Second)
		h.Clock().Advance(swWrittenRetention + time.Second)
		subLong.close()
		newCancel()
		newWG.Wait()
		h.Settle()
		wakes := swWakeMessages(peers)
		var previous int64
		for _, message := range wakes {
			number := swPeerWakeNumber(t, message)
			if number <= previous {
				t.Fatalf("takeover wake numbers not strictly increasing: %+v", wakes)
			}
			previous = number
		}
		if len(wakes) == 0 {
			t.Fatal("no peers wake after concurrent takeover and expiry")
		}
	})
}

// TestNotifySubscriptionWakeMetrics covers the three delivery channels through
// CollectMetrics: subscription, poll and poll_after_wake, with the project
// label and no sample for a notification without a project.
func TestNotifySubscriptionWakeMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	h := swStart(t,
		testkit.WithManualReader(reader),
		testkit.WithConfig(func(c *host.Config) {
			c.Observe.Enabled = true
			c.Observe.Metrics = true
		}),
	)
	subSession := h.Session(project, "engineer-sw-metric-sub")
	pollSession := h.Session(project, "engineer-sw-metric-poll")
	wokenSession := h.Session(project, "engineer-sw-metric-woken")
	noProjectSession := h.Session(project, "engineer-sw-metric-noproject")

	sub := swOpenSubscription(t, subSession, swCursor("0"))
	sub.awaitActive(swReadTimeout)

	subNumber := swPublish(t, h, swNoticeSpec{Project: project, Text: "metric subscription", Recipients: []string{"engineer-sw-metric-sub"}})
	pollNumber := swPublish(t, h, swNoticeSpec{Project: project, Text: "metric poll", Recipients: []string{"engineer-sw-metric-poll"}})
	wokenNumber := swPublish(t, h, swNoticeSpec{Project: project, Text: "metric poll after wake", Recipients: []string{"engineer-sw-metric-woken"}})
	noProjectNumber := swPublish(t, h, swNoticeSpec{Text: "metric no project", Recipients: []string{"engineer-sw-metric-noproject"}})

	if got := swDecodeEventNumber(t, sub.nextEvent(swReadTimeout)); got != subNumber {
		t.Fatalf("subscription event = %d, want %d", got, subNumber)
	}
	swWaitDeliveredAt(t, h, "engineer-sw-metric-sub", subNumber)

	if got := pollSession.Notifications(0); len(got.Notifications) != 1 || got.Notifications[0].Number != pollNumber {
		t.Fatalf("poll notifications = %s, want [%d]", describeNotifications(got.Notifications), pollNumber)
	}
	if got := wokenSession.Woken(0, wokenNumber); len(got.Notifications) != 1 || got.Notifications[0].Number != wokenNumber {
		t.Fatalf("woken notifications = %s, want [%d]", describeNotifications(got.Notifications), wokenNumber)
	}
	if got := noProjectSession.Notifications(0); len(got.Notifications) != 1 || got.Notifications[0].Number != noProjectNumber {
		t.Fatalf("no-project notifications = %s, want [%d]", describeNotifications(got.Notifications), noProjectNumber)
	}
	if got := swDeliveredAt(t, h, "engineer-sw-metric-sub", subNumber); got == nil {
		t.Fatal("subscription delivered_at = NULL, want a time")
	}
	if got := swDeliveredAt(t, h, "engineer-sw-metric-poll", pollNumber); got == nil {
		t.Fatal("poll delivered_at = NULL, want a time")
	}
	if got := swDeliveredAt(t, h, "engineer-sw-metric-woken", wokenNumber); got == nil {
		t.Fatal("woken delivered_at = NULL, want a time")
	}
	if got := swDeliveredAt(t, h, "engineer-sw-metric-noproject", noProjectNumber); got == nil {
		t.Fatal("no-project delivered_at = NULL, want a time")
	}

	// Replaying the event and pushing the same notification must not add a
	// second subscription sample.
	sub.close()
	replay := swOpenSubscription(t, subSession, swCursor("0"))
	replay.awaitActive(swReadTimeout)
	if got := swDecodeEventNumber(t, replay.nextEvent(swReadTimeout)); got != subNumber {
		t.Fatalf("replay event = %d, want %d", got, subNumber)
	}
	replay.close()
	if got := subSession.Pushed(0, subNumber); len(got.Notifications) != 1 || got.Notifications[0].Number != subNumber {
		t.Fatalf("pushed notifications = %s, want [%d]", describeNotifications(got.Notifications), subNumber)
	}

	points := swDeliveryMetricPoints(t, h)
	want := []swMetricPoint{
		{Project: project, Channel: "poll", Count: 1},
		{Project: project, Channel: "poll_after_wake", Count: 1},
		{Project: project, Channel: "subscription", Count: 1},
	}
	if len(points) != len(want) {
		t.Fatalf("delivery metric points = %+v, want %+v", points, want)
	}
	for i, point := range points {
		if point.Project != want[i].Project || point.Channel != want[i].Channel || point.Count != want[i].Count {
			t.Fatalf("delivery metric point %d = %+v, want project %q channel %q count %d",
				i, point, want[i].Project, want[i].Channel, want[i].Count)
		}
		if point.Sum < 0 {
			t.Fatalf("delivery metric point %d sum = %v, want non-negative", i, point.Sum)
		}
	}
	for _, point := range points {
		if point.Project == "" {
			t.Fatalf("delivery metric has sample without project: %+v", point)
		}
	}
}

func almostEqual(got, want float64) bool {
	diff := got - want
	if diff < 0 {
		diff = -diff
	}
	return diff <= 1e-9
}
