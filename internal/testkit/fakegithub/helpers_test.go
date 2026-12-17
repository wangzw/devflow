package fakegithub

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testClock struct {
	mu sync.Mutex
	at time.Time
}

func newTestClock(at time.Time) *testClock {
	return &testClock{at: at}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *testClock) Set(at time.Time) {
	c.mu.Lock()
	c.at = at
	c.mu.Unlock()
}

func (c *testClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
	return c.at
}

type recordingTB struct {
	testing.TB
	mu       sync.Mutex
	messages []string
	failed   bool
	cleanups []func()
}

func newRecordingTB(t *testing.T) *recordingTB {
	return &recordingTB{TB: t}
}

func (r *recordingTB) Errorf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	r.mu.Lock()
	r.failed = true
	r.messages = append(r.messages, msg)
	r.mu.Unlock()
}

func (r *recordingTB) Fail() {
	r.mu.Lock()
	r.failed = true
	r.mu.Unlock()
}

func (r *recordingTB) FailNow() {
	r.Fail()
	runtime.Goexit()
}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	r.FailNow()
}

func (r *recordingTB) Cleanup(fn func()) {
	r.mu.Lock()
	r.cleanups = append(r.cleanups, fn)
	r.mu.Unlock()
}

func (r *recordingTB) runCleanups() {
	for {
		r.mu.Lock()
		if len(r.cleanups) == 0 {
			r.mu.Unlock()
			return
		}
		fn := r.cleanups[len(r.cleanups)-1]
		r.cleanups = r.cleanups[:len(r.cleanups)-1]
		r.mu.Unlock()
		fn()
	}
}

func (r *recordingTB) messagesCopy() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.messages...)
}

func (r *recordingTB) hasFailed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func callAndWait(fn func()) bool {
	normal := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
		normal = true
	}()
	<-done
	return normal
}

var testTransport = &http.Transport{}

var testClient = &http.Client{Transport: testTransport}

func request(t *testing.T, client *http.Client, method, rawURL string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if _, ok := headers["User-Agent"]; !ok {
		req.Header.Set("User-Agent", "fakegithub-test")
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	if client == nil {
		client = testClient
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp, body
}

func noRedirectClient() *http.Client {
	return &http.Client{
		Transport: testTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type countingTransport struct {
	base     http.RoundTripper
	requests atomic.Int64
}

func newCountingClient() (*http.Client, *countingTransport) {
	transport := &countingTransport{base: testTransport}
	return &http.Client{Transport: transport}, transport
}

func (c *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.requests.Add(1)
	return c.base.RoundTrip(req)
}

func parseLinks(t *testing.T, header string) map[string]*url.URL {
	t.Helper()
	links := map[string]*url.URL{}
	if strings.TrimSpace(header) == "" {
		return links
	}
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		halves := strings.SplitN(part, ";", 2)
		if len(halves) != 2 {
			t.Fatalf("malformed Link entry %q", part)
		}
		raw := strings.TrimSpace(halves[0])
		if !strings.HasPrefix(raw, "<") || !strings.HasSuffix(raw, ">") {
			t.Fatalf("malformed Link target %q", raw)
		}
		u, err := url.Parse(raw[1 : len(raw)-1])
		if err != nil {
			t.Fatalf("parse Link target %q: %v", raw, err)
		}
		relPart := strings.TrimSpace(halves[1])
		if !strings.HasPrefix(relPart, `rel="`) || !strings.HasSuffix(relPart, `"`) {
			t.Fatalf("malformed Link relation %q", relPart)
		}
		rel := relPart[len(`rel="`) : len(relPart)-1]
		if _, exists := links[rel]; exists {
			t.Fatalf("duplicate Link relation %q", rel)
		}
		links[rel] = u
	}
	return links
}

type stateSnapshot struct {
	ID            int64                  `json:"id"`
	Name          string                 `json:"name"`
	DefaultBranch string                 `json:"default_branch"`
	Private       bool                   `json:"private"`
	HeadsSet      bool                   `json:"heads_set"`
	Issues        map[string]Issue       `json:"issues"`
	Comments      map[string][]comment   `json:"comments"`
	Pulls         map[string]PullRequest `json:"pulls"`
	Runs          map[string]WorkflowRun `json:"runs"`
}

func registerInspect(s *Server) {
	s.route("/test/state", func(r *repository, req *http.Request) reply {
		return reply{Body: map[string]any{
			"id":             r.id,
			"name":           r.name,
			"default_branch": r.defaultBranch,
			"private":        r.private,
			"heads_set":      r.heads != nil,
			"issues":         r.issues,
			"comments":       r.comments,
			"pulls":          r.pulls,
			"runs":           r.runs,
		}}
	})
}

func getState(t *testing.T, s *Server, projectPath string) stateSnapshot {
	t.Helper()
	return decodeState(t, s.URL()+"/repos/"+projectPath+"/test/state")
}

func getStateByID(t *testing.T, s *Server, id int64) stateSnapshot {
	t.Helper()
	return decodeState(t, fmt.Sprintf("%s/repositories/%d/test/state", s.URL(), id))
}

func decodeState(t *testing.T, rawURL string) stateSnapshot {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, rawURL, map[string]string{
		"Authorization": "Bearer test",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET state %s: status %d body %s", rawURL, resp.StatusCode, body)
	}
	var snap stateSnapshot
	if err := json.Unmarshal(body, &snap); err != nil {
		t.Fatalf("decode state: %v (body %s)", err, body)
	}
	return snap
}
