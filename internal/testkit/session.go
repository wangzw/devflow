package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/vislake/speed/pkg/core/coretest"

	"github.com/wangzw/devflow/internal/apperr"
)

const (
	sessionHeader   = "Devflow-Session"
	mcpEndpointPath = "/mcp"
	// defaultCallTimeout is scaled by coretest.Scale at session creation; an
	// explicit callTimeout assignment is used as-is.
	defaultCallTimeout = 10 * time.Second
)

var errSessionExited = errors.New("testkit: FakeSession exited")

type callDeadlineKey struct{}

func withCallDeadline(ctx context.Context, timeout time.Duration) (context.Context, time.Time) {
	deadline := time.Now().Add(timeout)
	return context.WithValue(ctx, callDeadlineKey{}, deadline), deadline
}

func callDeadline(ctx context.Context) (time.Time, bool) {
	deadline, ok := ctx.Value(callDeadlineKey{}).(time.Time)
	return deadline, ok
}

// Result is the outcome of one tool call.
type Result struct {
	// Status is the HTTP status of a successful result or a problem document,
	// and zero when Err is set.
	Status int
	// Code is the devflow error code from a problem document and is empty on success.
	Code string
	// Body is the raw JSON response body, or the raw problem document on error.
	Body json.RawMessage
	// Err reports a connection failure, a broken connection, a timeout, a
	// refusal before forwarding, such as an argument the tool does not declare,
	// or use after Exit.
	Err error
}

// Decode decodes Body into v and fails t when the body is not valid JSON for v.
func (r Result) Decode(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("testkit: decoding result body %s: %v", r.Body, err)
	}
}

// NotificationList is the response of notify.events.
type NotificationList struct {
	// Notifications are the new notifications in ascending order.
	Notifications []Notification `json:"notifications"`
	// Last is the highest notification number in this response, or zero when empty.
	Last int64 `json:"last"`
	// More reports whether more notifications remain after Last.
	More bool `json:"more"`
	// Reset reports whether after was not adopted and reading started after
	// the acknowledged position.
	Reset bool `json:"reset,omitempty"`
	// Wake reports whether the session can be woken.
	Wake bool `json:"wake"`
	// ReportPeersAddress reports whether the session should report its peers address again.
	ReportPeersAddress bool `json:"report_peers_address,omitempty"`
}

// Notification is one notification sent to a session.
type Notification struct {
	// Number is the notification's identifier.
	Number int64 `json:"number"`
	// At is when the event happened.
	At time.Time `json:"at"`
	// Project is the project the notification belongs to, or empty when none.
	Project string `json:"project"`
	// Event is the event kind.
	Event string `json:"event"`
	// Item is the item the notification refers to, or nil when none.
	Item *Item `json:"item"`
	// Text is the message written for a session.
	Text string `json:"text"`
	// Recipients are the session names the notification was sent to.
	Recipients []string `json:"recipients"`
	// Anomalies are the anomaly numbers an anomaly notification describes.
	Anomalies []int64 `json:"anomalies,omitempty"`
	// ClosedAnomalies are the anomaly numbers among Anomalies that are closed.
	ClosedAnomalies []int64 `json:"closed_anomalies,omitempty"`
	// Train is the train metadata of a train notification, or nil when none.
	Train *NotificationTrain `json:"train,omitempty"`
	// Delayed reports whether delivery of the notification was delayed.
	Delayed bool `json:"delayed,omitempty"`
}

// NotificationTrain is the train metadata of a train notification.
type NotificationTrain struct {
	// Target is the target branch the train event refers to.
	Target string `json:"target"`
	// EventID is the train event identifier.
	EventID int64 `json:"event_id"`
	// SegmentID is the train segment identifier, or nil when none.
	SegmentID *int64 `json:"segment_id,omitempty"`
}

// Item is an entry returned by a tool.
type Item struct {
	// ID is the item's identifier.
	ID int64 `json:"id"`
	// Kind is the item kind.
	Kind string `json:"kind"`
	// Title is the item title.
	Title string `json:"title"`
	// Issue is the project-qualified issue reference, or empty when none.
	Issue string `json:"issue"`
	// Status is the item's status label.
	Status string `json:"status"`
}

// Tool is one MCP tool declared by tools/list.
type Tool struct {
	// Name is the tool's MCP name, such as "train.status".
	Name string
	// Title is the human-readable title, or empty when the server declares none.
	Title string
	// Description is the tool's description, or empty when the server declares none.
	Description string
	// InputSchema is the tool's input JSON Schema as returned by tools/list.
	InputSchema json.RawMessage
	// OutputSchema is the tool's output JSON Schema as returned by tools/list,
	// or nil when the tool declares none.
	OutputSchema json.RawMessage
}

// FakeSession is an MCP client that calls devflow tools as one session.
//
// Call and CallRaw are safe for concurrent use and may be called from other
// goroutines; they do not fail the test, returning connection failures and use
// after Exit in Result.Err. They return within a fixed timeout when the service
// does not answer and reconnect after the service restarts on the same
// address; Call reloads the tool schemas on every call. ListTools, Tools, Tool,
// ListEvents and Subscribe are also safe for concurrent use and return
// failures as errors. Do, Notifications and Woken report failures through the
// test, including use after Exit.
type FakeSession struct {
	t           testing.TB
	key         string
	endpoint    string
	baseURL     string
	client      *http.Client
	callTimeout time.Duration

	exited atomic.Bool

	connectMu sync.Mutex
	mu        sync.Mutex
	session   *mcp.ClientSession

	subscriptions subscriptionTracker

	connsMu sync.Mutex
	conns   map[net.Conn]struct{}

	beforeRequest func()
	afterRequest  func()
}

// Connect returns a FakeSession for the devflow service at url without
// registering a name. The MCP endpoint is /mcp unless url already has a path.
// When key is empty, requests carry no Devflow-Session header. No connection is
// opened until a tool is called.
func Connect(t testing.TB, url, key string) *FakeSession {
	t.Helper()
	return newFakeSession(t, url, key)
}

func newFakeSession(t testing.TB, rawURL, key string) *FakeSession {
	t.Helper()
	endpoint, err := mcpEndpoint(rawURL)
	if err != nil {
		t.Fatalf("testkit: invalid service URL %q: %v", rawURL, err)
		return nil
	}
	baseURL, err := serviceBaseURL(rawURL)
	if err != nil {
		t.Fatalf("testkit: invalid service URL %q: %v", rawURL, err)
		return nil
	}
	s := &FakeSession{
		t:           t,
		key:         key,
		endpoint:    endpoint,
		baseURL:     baseURL,
		callTimeout: coretest.Scale(defaultCallTimeout),
		conns:       map[net.Conn]struct{}{},
	}
	transport := &http.Transport{
		DialContext: s.dialContext,
		// Call cannot retry once a request is written, so reusing a keep-alive
		// connection closed by a service restart would fail the call with EOF.
		DisableKeepAlives: true,
	}
	s.client = &http.Client{Transport: &sessionHeaderTransport{base: transport, key: key}}
	return s
}

func mcpEndpoint(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	if u.Scheme == "" || u.Host == "" {
		return "", errors.New("URL must include a scheme and host")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = mcpEndpointPath
	}
	return u.String(), nil
}

func serviceBaseURL(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	if u.Scheme == "" || u.Host == "" {
		return "", errors.New("URL must include a scheme and host")
	}
	return u.Scheme + "://" + u.Host, nil
}

// Key returns the session key sent in the Devflow-Session header.
func (s *FakeSession) Key() string {
	return s.key
}

// Call invokes tool with args. args holds the tool's own fields; for a tool
// whose input schema declares a body property, Call wraps args in body. Call
// returns rather than failing the test, and may be called from other goroutines.
func (s *FakeSession) Call(tool string, args any) Result {
	return s.call(tool, args, false)
}

// CallRaw invokes tool with arguments sent unchanged as the tool's MCP
// arguments, without wrapping them in body.
func (s *FakeSession) CallRaw(tool string, arguments map[string]any) Result {
	return s.call(tool, arguments, true)
}

func (s *FakeSession) call(tool string, args any, raw bool) Result {
	return s.callWithTimeout(tool, args, raw, s.callTimeout)
}

func (s *FakeSession) callWithTimeout(tool string, args any, raw bool, timeout time.Duration) Result {
	if s.exited.Load() {
		return Result{Err: errSessionExited}
	}
	done := s.startRequest()
	defer done()

	ctx, deadline := withCallDeadline(context.Background(), timeout)

	for attempt := range 2 {
		if s.exited.Load() {
			return Result{Err: errSessionExited}
		}
		cs, err := s.connection(ctx)
		if err != nil {
			return Result{Err: err}
		}
		var arguments any
		if raw {
			arguments = args
		} else {
			postTools, tableErr := s.toolTable(ctx, cs)
			if tableErr != nil {
				s.dropSession(cs)
				if s.exited.Load() {
					return Result{Err: tableErr}
				}
				if errors.Is(tableErr, mcp.ErrSessionMissing) && attempt == 0 && time.Now().Before(deadline) {
					continue
				}
				return Result{Err: tableErr}
			}
			arguments, err = toolArguments(postTools[tool], args)
			if err != nil {
				return Result{Err: err}
			}
		}

		var wrote atomic.Bool
		callCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				if info.Err == nil {
					wrote.Store(true)
				}
			},
		})
		res, err := cs.CallTool(callCtx, &mcp.CallToolParams{
			Name:      tool,
			Arguments: arguments,
		})
		if err == nil {
			return convertResult(tool, res)
		}
		if s.exited.Load() {
			return Result{Err: err}
		}
		s.dropSession(cs)
		retryable := !wrote.Load() || errors.Is(err, mcp.ErrSessionMissing)
		if !retryable || !time.Now().Before(deadline) || attempt == 1 {
			return Result{Err: err}
		}
	}
	return Result{Err: fmt.Errorf("testkit: tool %s failed", tool)}
}

// ListTools returns every tool declared by the server's MCP tools/list across
// pages, with each tool's input and output JSON Schema kept as raw JSON. It
// does not fail the test, returns errSessionExited after Exit, and reconnects
// once when the server no longer knows the MCP session.
func (s *FakeSession) ListTools(ctx context.Context) ([]Tool, error) {
	if s.exited.Load() {
		return nil, errSessionExited
	}
	done := s.startRequest()
	defer done()

	for attempt := range 2 {
		if s.exited.Load() {
			return nil, errSessionExited
		}
		cs, err := s.connection(ctx)
		if err != nil {
			return nil, err
		}
		sdkTools, listErr := listToolPages(ctx, cs)
		if listErr == nil {
			tools, convertErr := convertTools(sdkTools)
			if convertErr != nil {
				return nil, convertErr
			}
			return tools, nil
		}
		s.dropSession(cs)
		if s.exited.Load() {
			return nil, listErr
		}
		listErr = fmt.Errorf("testkit: listing tools at %s: %w", s.endpoint, listErr)
		if errors.Is(listErr, mcp.ErrSessionMissing) && attempt == 0 &&
			ctx.Err() == nil && beforeCallDeadline(ctx) {
			continue
		}
		return nil, listErr
	}
	return nil, fmt.Errorf("testkit: listing tools at %s failed", s.endpoint)
}

// Tools calls ListTools with the session's call timeout and returns every
// tool. It does not fail the test; failures are returned as errors.
func (s *FakeSession) Tools() ([]Tool, error) {
	timeout := s.callTimeout
	if timeout <= 0 {
		timeout = coretest.Scale(defaultCallTimeout)
	}
	ctx, _ := withCallDeadline(context.Background(), timeout)
	return s.ListTools(ctx)
}

// Tool returns the tool with the given MCP name and whether tools/list
// declared it. A missing tool returns false with no error. It does not fail
// the test; failures are returned as errors.
func (s *FakeSession) Tool(ctx context.Context, name string) (Tool, bool, error) {
	tools, err := s.ListTools(ctx)
	if err != nil {
		return Tool{}, false, err
	}
	for _, tool := range tools {
		if tool.Name == name {
			return tool, true, nil
		}
	}
	return Tool{}, false, nil
}

func beforeCallDeadline(ctx context.Context) bool {
	deadline, ok := callDeadline(ctx)
	return !ok || time.Now().Before(deadline)
}

// Do calls tool and fails t unless the call succeeds with status 200, then
// decodes the body into out unless out is nil.
func (s *FakeSession) Do(t testing.TB, tool string, args, out any) {
	t.Helper()
	s.requireUsable(t)
	r := s.call(tool, args, false)
	if r.Err != nil {
		t.Fatalf("testkit: tool %s failed: %v", tool, r.Err)
		return
	}
	if r.Status != http.StatusOK {
		t.Fatalf("testkit: tool %s failed with status %d and code %q; body %s", tool, r.Status, r.Code, r.Body)
		return
	}
	if out != nil {
		r.Decode(t, out)
	}
}

// Notifications calls notify.events once and returns its response without
// waiting. after is omitted when zero. Any failed call or malformed response
// fails the session's test.
func (s *FakeSession) Notifications(after int64) NotificationList {
	var args any
	if after != 0 {
		args = map[string]any{"after": after}
	}
	return s.callNotifications(args)
}

// Woken calls notify.events once with after and woken=n, passing both
// arguments even when zero, and returns its response without waiting. Any
// failed call or malformed response fails the session's test.
func (s *FakeSession) Woken(after, n int64) NotificationList {
	return s.callNotifications(map[string]any{"after": after, "woken": n})
}

// Pushed calls notify.events once with after and pushed=n, passing both
// arguments even when zero, and returns its response without waiting. Any
// failed call or malformed response fails the session's test.
func (s *FakeSession) Pushed(after, n int64) NotificationList {
	return s.callNotifications(map[string]any{"after": after, "pushed": n})
}

func (s *FakeSession) callNotifications(args any) NotificationList {
	s.requireUsable(s.t)
	r := s.call("notify.events", args, false)
	if r.Err != nil {
		s.t.Fatalf("testkit: notify.events failed: %v", r.Err)
		return NotificationList{}
	}
	if r.Status != http.StatusOK {
		s.t.Fatalf("testkit: notify.events failed with status %d and code %q; body %s", r.Status, r.Code, r.Body)
		return NotificationList{}
	}
	list, err := decodeNotificationList(r.Body)
	if err != nil {
		s.t.Fatalf("testkit: %v", err)
		return NotificationList{}
	}
	return list
}

func (s *FakeSession) notificationsWithTimeout(after int64, timeout time.Duration) (NotificationList, error) {
	s.requireUsable(s.t)
	var args any
	if after != 0 {
		args = map[string]any{"after": after}
	}
	r := s.callWithTimeout("notify.events", args, false, timeout)
	if r.Err != nil {
		return NotificationList{}, fmt.Errorf("notify.events: %w", r.Err)
	}
	if r.Status != http.StatusOK {
		return NotificationList{}, fmt.Errorf("notify.events failed with status %d and code %q; body %s", r.Status, r.Code, r.Body)
	}
	return decodeNotificationList(r.Body)
}

func decodeNotificationList(body json.RawMessage) (NotificationList, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return NotificationList{}, fmt.Errorf("decoding notify.events response %s: %w", body, err)
	}
	for _, key := range []string{"notifications", "wake"} {
		if _, ok := envelope[key]; !ok {
			return NotificationList{}, fmt.Errorf("notify.events response %s is missing the %s field", body, key)
		}
	}
	for key := range envelope {
		switch key {
		case "notifications", "wake", "last", "more", "reset", "report_peers_address":
		default:
			return NotificationList{}, fmt.Errorf("notify.events response %s has unexpected field %q", body, key)
		}
	}
	rawNotifications := envelope["notifications"]
	if trimmed := bytes.TrimSpace(rawNotifications); len(trimmed) == 0 || trimmed[0] != '[' {
		return NotificationList{}, fmt.Errorf("notify.events response %s has a non-array notifications field", body)
	}
	var rawItems []json.RawMessage
	if err := json.Unmarshal(rawNotifications, &rawItems); err != nil {
		return NotificationList{}, fmt.Errorf("notify.events response %s has an invalid notifications array: %w", body, err)
	}
	for i, raw := range rawItems {
		if trimmed := bytes.TrimSpace(raw); bytes.Equal(trimmed, []byte("null")) {
			return NotificationList{}, fmt.Errorf("notify.events response %s has a null notification at index %d", body, i)
		}
	}
	var wake *bool
	if err := json.Unmarshal(envelope["wake"], &wake); err != nil || wake == nil {
		return NotificationList{}, fmt.Errorf("notify.events response %s has a non-boolean wake field", body)
	}
	var list NotificationList
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&list); err != nil {
		return NotificationList{}, fmt.Errorf("decoding notify.events response %s: %w", body, err)
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return NotificationList{}, fmt.Errorf("decoding notify.events response %s: %w", body, err)
	}
	rawLast, hasLast := envelope["last"]
	if hasLast != (len(list.Notifications) > 0) {
		return NotificationList{}, fmt.Errorf("notify.events response %s has %d notifications and last present=%v", body, len(list.Notifications), hasLast)
	}
	if hasLast {
		var last *int64
		if err := json.Unmarshal(rawLast, &last); err != nil || last == nil {
			return NotificationList{}, fmt.Errorf("notify.events response %s has a non-integer last field", body)
		}
	}
	if rawMore, ok := envelope["more"]; ok {
		var more bool
		if err := json.Unmarshal(rawMore, &more); err != nil || !more {
			return NotificationList{}, fmt.Errorf("notify.events response %s has more=%s, want only true when present", body, rawMore)
		}
		if len(list.Notifications) == 0 {
			return NotificationList{}, fmt.Errorf("notify.events response %s has more=true without notifications", body)
		}
	}
	if rawReset, ok := envelope["reset"]; ok {
		var reset bool
		if err := json.Unmarshal(rawReset, &reset); err != nil || !reset {
			return NotificationList{}, fmt.Errorf("notify.events response %s has reset=%s, want only true when present", body, rawReset)
		}
	}
	if rawReport, ok := envelope["report_peers_address"]; ok {
		var report bool
		if err := json.Unmarshal(rawReport, &report); err != nil || !report {
			return NotificationList{}, fmt.Errorf("notify.events response %s has report_peers_address=%s, want only true when present", body, rawReport)
		}
	}
	return list, nil
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing JSON value")
		}
		return err
	}
	return nil
}

// Exit closes every event subscription and TCP connection opened by the
// session and stops its MCP client. Further Call and events calls return an
// error, while Do, Notifications and Woken fail the test. It does not send an
// MCP cancellation or session termination message. Exit is idempotent.
func (s *FakeSession) Exit() {
	if !s.exited.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	cs := s.session
	s.session = nil
	s.mu.Unlock()

	s.subscriptions.closeAll()
	s.closeConns()
	if transport := s.transport(); transport != nil {
		transport.CloseIdleConnections()
	}
	if cs != nil {
		_ = cs.Close()
	}
}

func (s *FakeSession) closeConns() {
	s.connsMu.Lock()
	conns := make([]net.Conn, 0, len(s.conns))
	for conn := range s.conns {
		conns = append(conns, conn)
	}
	s.conns = map[net.Conn]struct{}{}
	s.connsMu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

func (s *FakeSession) requireUsable(t testing.TB) {
	if s.exited.Load() {
		t.Helper()
		t.Fatalf("testkit: FakeSession used after Exit")
	}
}

func (s *FakeSession) startRequest() func() {
	if s.beforeRequest != nil {
		s.beforeRequest()
	}
	return func() {
		if s.afterRequest != nil {
			s.afterRequest()
		}
	}
}

type trackedConn struct {
	net.Conn
	once   sync.Once
	remove func()
}

func (c *trackedConn) Close() error {
	var err error
	c.once.Do(func() {
		err = c.Conn.Close()
		c.remove()
	})
	return err
}

func (s *FakeSession) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if s.exited.Load() {
		return nil, errSessionExited
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := dialer.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	tracked := &trackedConn{Conn: conn}
	tracked.remove = func() {
		s.connsMu.Lock()
		delete(s.conns, tracked)
		s.connsMu.Unlock()
	}
	s.connsMu.Lock()
	if s.exited.Load() {
		s.connsMu.Unlock()
		_ = conn.Close()
		return nil, errSessionExited
	}
	s.conns[tracked] = struct{}{}
	s.connsMu.Unlock()
	return tracked, nil
}

func (s *FakeSession) currentSession() *mcp.ClientSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.session
}

func (s *FakeSession) connection(ctx context.Context) (*mcp.ClientSession, error) {
	if cs := s.currentSession(); cs != nil {
		return cs, nil
	}
	s.connectMu.Lock()
	defer s.connectMu.Unlock()
	if cs := s.currentSession(); cs != nil {
		return cs, nil
	}
	if s.exited.Load() {
		return nil, errSessionExited
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "devflow-testkit", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             s.endpoint,
		HTTPClient:           s.client,
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("testkit: connecting to %s: %w", s.endpoint, err)
	}
	s.mu.Lock()
	if s.exited.Load() {
		s.mu.Unlock()
		_ = cs.Close()
		return nil, errSessionExited
	}
	s.session = cs
	s.mu.Unlock()
	return cs, nil
}

func (s *FakeSession) toolTable(ctx context.Context, cs *mcp.ClientSession) (map[string]bool, error) {
	postTools, err := listPostTools(ctx, cs)
	if err != nil {
		return nil, fmt.Errorf("testkit: listing tools at %s: %w", s.endpoint, err)
	}
	return postTools, nil
}

func (s *FakeSession) dropSession(cs *mcp.ClientSession) {
	s.mu.Lock()
	if s.session == cs {
		s.session = nil
	}
	s.mu.Unlock()
	if cs != nil {
		_ = cs.Close()
	}
}

func listPostTools(ctx context.Context, cs *mcp.ClientSession) (map[string]bool, error) {
	tools, err := listToolPages(ctx, cs)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, tool := range tools {
		if schemaDeclaresBody(tool.InputSchema) {
			out[tool.Name] = true
		}
	}
	return out, nil
}

func listToolPages(ctx context.Context, cs *mcp.ClientSession) ([]*mcp.Tool, error) {
	var out []*mcp.Tool
	params := &mcp.ListToolsParams{}
	for {
		res, err := cs.ListTools(ctx, params)
		if err != nil {
			return nil, err
		}
		out = append(out, res.Tools...)
		if res.NextCursor == "" {
			return out, nil
		}
		params = &mcp.ListToolsParams{Cursor: res.NextCursor}
	}
}

func convertTools(sdkTools []*mcp.Tool) ([]Tool, error) {
	out := make([]Tool, 0, len(sdkTools))
	for _, sdkTool := range sdkTools {
		tool, err := convertTool(sdkTool)
		if err != nil {
			return nil, err
		}
		out = append(out, tool)
	}
	return out, nil
}

func convertTool(sdkTool *mcp.Tool) (Tool, error) {
	if sdkTool == nil {
		return Tool{}, errors.New("testkit: tools/list returned a null tool")
	}
	inputSchema, err := toolSchemaJSON(sdkTool.InputSchema)
	if err != nil {
		return Tool{}, fmt.Errorf("testkit: encoding input schema of tool %s: %w", sdkTool.Name, err)
	}
	outputSchema, err := toolSchemaJSON(sdkTool.OutputSchema)
	if err != nil {
		return Tool{}, fmt.Errorf("testkit: encoding output schema of tool %s: %w", sdkTool.Name, err)
	}
	return Tool{
		Name:         sdkTool.Name,
		Title:        sdkTool.Title,
		Description:  sdkTool.Description,
		InputSchema:  inputSchema,
		OutputSchema: outputSchema,
	}, nil
}

func toolSchemaJSON(schema any) (json.RawMessage, error) {
	if schema == nil {
		return nil, nil
	}
	if raw, ok := schema.(json.RawMessage); ok {
		if len(raw) == 0 {
			return nil, nil
		}
		return append(json.RawMessage(nil), raw...), nil
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func schemaDeclaresBody(schema any) bool {
	raw, err := json.Marshal(schema)
	if err != nil {
		return false
	}
	var parsed struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false
	}
	_, ok := parsed.Properties["body"]
	return ok
}

func toolArguments(wrapBody bool, args any) (any, error) {
	if args == nil {
		if wrapBody {
			return struct {
				Body json.RawMessage `json:"body"`
			}{Body: json.RawMessage("{}")}, nil
		}
		return nil, nil
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("testkit: encoding tool arguments: %w", err)
	}
	if string(raw) == "null" {
		raw = []byte("{}")
	}
	if wrapBody {
		return struct {
			Body json.RawMessage `json:"body"`
		}{Body: raw}, nil
	}
	return json.RawMessage(raw), nil
}

func convertResult(tool string, res *mcp.CallToolResult) Result {
	if res == nil {
		return Result{Err: fmt.Errorf("testkit: tool %s returned no result", tool)}
	}
	text := toolResultText(res)
	if !res.IsError {
		if text == "" {
			return Result{Status: http.StatusOK}
		}
		return Result{Status: http.StatusOK, Body: json.RawMessage(text)}
	}
	if doc, ok := apperr.DecodeDocument([]byte(text)); ok && doc.Type != "" && doc.Status != 0 {
		code := ""
		if c, known := apperr.FromType(doc.Type); known {
			code = string(c)
		}
		return Result{Status: doc.Status, Code: code, Body: json.RawMessage(text)}
	}
	if text == "" {
		return Result{Err: fmt.Errorf("testkit: tool %s returned an error without text", tool)}
	}
	return Result{Err: fmt.Errorf("testkit: tool %s: %s", tool, text)}
}

func toolResultText(res *mcp.CallToolResult) string {
	for _, content := range res.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			return text.Text
		}
	}
	if res.StructuredContent != nil {
		if raw, err := json.Marshal(res.StructuredContent); err == nil {
			return string(raw)
		}
	}
	return ""
}

type sessionHeaderTransport struct {
	base http.RoundTripper
	key  string
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func (t *sessionHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	var cancel context.CancelFunc
	if deadline, ok := callDeadline(ctx); ok {
		ctx, cancel = context.WithDeadline(ctx, deadline)
	}
	clone := req.Clone(ctx)
	clone.Header = req.Header.Clone()
	if clone.Header == nil {
		clone.Header = make(http.Header)
	}
	if t.key != "" {
		clone.Header.Set(sessionHeader, t.key)
	}
	resp, err := t.base.RoundTrip(clone)
	if cancel != nil {
		if err != nil {
			cancel()
			return nil, err
		}
		resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}
	}
	return resp, err
}

func (s *FakeSession) transport() *http.Transport {
	if header, ok := s.client.Transport.(*sessionHeaderTransport); ok {
		if base, ok := header.base.(*http.Transport); ok {
			return base
		}
	}
	return nil
}
