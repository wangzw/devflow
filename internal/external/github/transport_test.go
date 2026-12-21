package github

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTransportTestClient(t *testing.T, baseURL string, transport *http.Transport, timeout time.Duration, clock *pipeTestClock, after *pipeTestAfter) Client {
	t.Helper()
	cfg := Config{
		Owner:          "owner",
		Repo:           "repo",
		BaseURL:        baseURL,
		Token:          "test-token",
		HTTPClient:     &http.Client{Transport: transport},
		RequestTimeout: timeout,
	}
	if clock != nil {
		cfg.Now = clock.Now
	}
	if after != nil {
		cfg.After = after.After
	}
	f, err := New(cfg)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	return f.View("main")
}

type transportTestForwardPair struct {
	client net.Conn
	server net.Conn
	frozen atomic.Bool
}

type transportTestForwarder struct {
	listener   net.Listener
	target     string
	mu         sync.Mutex
	pairs      []*transportTestForwardPair
	frozenRead chan struct{}
	frozenOnce sync.Once
	closed     chan struct{}
	closedOnce sync.Once
}

func newTransportTestForwarder(t *testing.T, target string) *transportTestForwarder {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("forwarder listen: %v", err)
	}
	f := &transportTestForwarder{
		listener:   ln,
		target:     target,
		frozenRead: make(chan struct{}),
		closed:     make(chan struct{}),
	}
	t.Cleanup(f.close)
	go f.acceptLoop()
	return f
}

func (f *transportTestForwarder) Addr() string {
	return f.listener.Addr().String()
}

func (f *transportTestForwarder) acceptLoop() {
	for {
		client, err := f.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", f.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		pair := &transportTestForwardPair{client: client, server: server}
		f.mu.Lock()
		f.pairs = append(f.pairs, pair)
		f.mu.Unlock()
		go f.copyPair(pair, client, server, true)
		go f.copyPair(pair, server, client, false)
	}
}

func (f *transportTestForwarder) copyPair(pair *transportTestForwardPair, src, dst net.Conn, fromClient bool) {
	defer src.Close()
	defer dst.Close()
	defer f.closedOnce.Do(func() { close(f.closed) })
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if pair.frozen.Load() {
				if fromClient {
					f.frozenOnce.Do(func() { close(f.frozenRead) })
				}
			} else if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (f *transportTestForwarder) freezeExisting() {
	f.mu.Lock()
	for _, pair := range f.pairs {
		pair.frozen.Store(true)
	}
	f.mu.Unlock()
}

func (f *transportTestForwarder) connectionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.pairs)
}

func (f *transportTestForwarder) close() {
	_ = f.listener.Close()
	f.mu.Lock()
	pairs := append([]*transportTestForwardPair(nil), f.pairs...)
	f.mu.Unlock()
	for _, pair := range pairs {
		_ = pair.client.Close()
		_ = pair.server.Close()
	}
}

// TestHTTP2RecoversFromSilentConnectionLoss checks that after a request times
// out on a blackholed HTTP/2 connection, the next request succeeds on a new
// connection.
func TestHTTP2RecoversFromSilentConnectionLoss(t *testing.T) {
	t.Parallel()

	var (
		sawHTTP2      atomic.Bool
		requestCount  atomic.Int32
		http2Requests atomic.Int32
	)
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		if r.ProtoMajor == 2 {
			sawHTTP2.Store(true)
			http2Requests.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
			return
		}
		_, _ = io.WriteString(w, `{"object":{"sha":"abc123"}}`)
	}))
	backend.EnableHTTP2 = true
	backend.StartTLS()
	t.Cleanup(backend.Close)

	fwd := newTransportTestForwarder(t, backend.Listener.Addr().String())
	closeGate := make(chan struct{})
	var closeGateOnce sync.Once
	releaseCloseGate := func() { closeGateOnce.Do(func() { close(closeGate) }) }
	defer releaseCloseGate()
	base := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: 2 * time.Second,
			PingTimeout:     time.Second,
			// Block error-triggered closes until the manual timeout is observed.
			CountError: func(string) {
				<-closeGate
			},
		},
	}
	t.Cleanup(base.CloseIdleConnections)

	clk := newPipeTestClock()
	after := newPipeTestAfter(clk)
	client := newTransportTestClient(t, "https://"+fwd.Addr(), base, 500*time.Millisecond, clk, after)
	ctx := context.Background()

	sha, err := client.BranchHead(ctx, "main")
	if err != nil {
		t.Fatalf("first BranchHead: %v", err)
	}
	if sha != "abc123" {
		t.Fatalf("first BranchHead = %q, want abc123", sha)
	}
	if !sawHTTP2.Load() {
		t.Fatal("backend did not see an HTTP/2 request")
	}
	if got := fwd.connectionCount(); got != 1 {
		t.Fatalf("connections after first request = %d, want 1", got)
	}

	fwd.freezeExisting()
	secondWritten := make(chan error, 1)
	var secondWrittenOnce sync.Once
	secondCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			secondWrittenOnce.Do(func() { secondWritten <- info.Err })
		},
	})
	result := make(chan error, 1)
	go func() {
		_, err := client.RerunFailedJobs(secondCtx, 1)
		result <- err
	}()
	assertOpen := func(phase string) {
		t.Helper()
		select {
		case <-fwd.closed:
			t.Fatalf("connection closed before %s", phase)
		default:
		}
	}
	select {
	case err := <-secondWritten:
		if err != nil {
			t.Fatalf("second request write: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second request was not written on the existing connection")
	}
	select {
	case <-fwd.frozenRead:
	case <-time.After(5 * time.Second):
		t.Fatal("second request was not sent on the existing connection")
	}
	if got := fwd.connectionCount(); got != 1 {
		t.Fatalf("connections before timeout = %d, want 1", got)
	}
	assertOpen("request timeout")
	var secondErr error
	select {
	case secondErr = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("second request did not time out")
	}
	if secondErr == nil {
		t.Fatal("second request error = nil, want timeout")
	}
	if kind, ok := KindOf(secondErr); !ok || kind != GitHub {
		t.Fatalf("second request error = %v, want github-error", secondErr)
	}
	if !strings.Contains(secondErr.Error(), "timed out") {
		t.Fatalf("second request error = %v, want timeout message", secondErr)
	}
	assertOpen("health check closure")
	releaseCloseGate()
	select {
	case <-fwd.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("health check did not close the dead connection")
	}

	third := make(chan struct {
		sha string
		err error
	}, 1)
	go func() {
		sha, err := client.BranchHead(ctx, "main")
		third <- struct {
			sha string
			err error
		}{sha: sha, err: err}
	}()
	select {
	case got := <-third:
		if got.err != nil {
			t.Fatalf("BranchHead after timeout: %v", got.err)
		}
		if got.sha != "abc123" {
			t.Errorf("BranchHead after timeout = %q, want abc123", got.sha)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("BranchHead after timeout did not succeed on a new connection")
	}
	if got := fwd.connectionCount(); got != 2 {
		t.Errorf("connections after recovery = %d, want 2", got)
	}
	if got := requestCount.Load(); got != 2 {
		t.Errorf("backend requests = %d, want 2", got)
	}
	if got := http2Requests.Load(); got != 2 {
		t.Errorf("HTTP/2 backend requests = %d, want 2", got)
	}
}

// TestHTTP2TimeoutKeepsOtherRequest checks that one request timing out does
// not break another in-flight request sharing its HTTP/2 connection.
func TestHTTP2TimeoutKeepsOtherRequest(t *testing.T) {
	t.Parallel()

	slowStarted := make(chan struct{})
	otherStarted := make(chan struct{})
	releaseOther := make(chan struct{})
	var slowOnce, otherOnce, releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(releaseOther) })
	}
	defer release()

	var sawHTTP2 atomic.Bool
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 2 {
			sawHTTP2.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			slowOnce.Do(func() { close(slowStarted) })
			<-r.Context().Done()
			return
		}
		if strings.HasSuffix(r.URL.Path, "/heads/other") {
			otherOnce.Do(func() { close(otherStarted) })
			<-releaseOther
		}
		_, _ = io.WriteString(w, `{"object":{"sha":"abc123"}}`)
	}))
	backend.EnableHTTP2 = true
	backend.StartTLS()
	t.Cleanup(backend.Close)

	base := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
	}
	t.Cleanup(base.CloseIdleConnections)
	client := newTransportTestClient(t, backend.URL, base, time.Second, nil, nil)
	ctx := context.Background()

	if sha, err := client.BranchHead(ctx, "main"); err != nil {
		t.Fatalf("warm BranchHead: %v", err)
	} else if sha != "abc123" {
		t.Fatalf("warm BranchHead = %q, want abc123", sha)
	}
	if !sawHTTP2.Load() {
		t.Fatal("backend did not see an HTTP/2 request")
	}

	slowResult := make(chan error, 1)
	go func() {
		_, err := client.RerunFailedJobs(ctx, 1)
		slowResult <- err
	}()
	select {
	case <-slowStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("slow request did not reach the server")
	}

	otherResult := make(chan struct {
		sha string
		err error
	}, 1)
	go func() {
		sha, err := client.BranchHead(ctx, "other")
		otherResult <- struct {
			sha string
			err error
		}{sha: sha, err: err}
	}()
	select {
	case <-otherStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("other request did not reach the server")
	}

	select {
	case err := <-slowResult:
		if err == nil {
			t.Fatal("slow request error = nil, want timeout")
		}
		if kind, ok := KindOf(err); !ok || kind != GitHub {
			t.Fatalf("slow request error = %v, want github-error", err)
		}
		if !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("slow request error = %v, want timeout message", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slow request did not time out")
	}

	release()
	select {
	case got := <-otherResult:
		if got.err != nil {
			t.Fatalf("other BranchHead error = %v, want success", got.err)
		}
		if got.sha != "abc123" {
			t.Errorf("other BranchHead = %q, want abc123", got.sha)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("other BranchHead did not return")
	}
}
