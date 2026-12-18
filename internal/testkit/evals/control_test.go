package evals

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

// TestControlServerProtocol checks the control endpoint's local address,
// environment entries, error statuses and action copy semantics.
func TestControlServerProtocol(t *testing.T) {
	requireJQ(t)
	clk := newEvalTestClock(time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC))
	srv := fakegithub.New(t, clk.Now)
	srv.SetRepo(testGHProject, fakegithub.Repo{ID: 3})
	ctrl, err := NewControl(&ControlOptions{GitHub: srv, Session: testGHSession, Now: clk.Now})
	if err != nil {
		t.Fatalf("NewControl: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	parsed, err := url.Parse(ctrl.URL())
	if err != nil {
		t.Fatalf("parse control URL: %v", err)
	}
	if parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "" {
		t.Errorf("control URL = %q, want http://127.0.0.1:<port>", ctrl.URL())
	}
	env := ctrl.Env("literal-token")
	wantEnv := map[string]string{
		ControlURLEnv: ctrl.URL(),
		GHAuthEnv:     "literal-token",
	}
	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			t.Errorf("env entry %q has no =", entry)
			continue
		}
		if want, exists := wantEnv[name]; exists {
			if value != want {
				t.Errorf("env %s = %q, want %q", name, value, want)
			}
			delete(wantEnv, name)
		}
	}
	if len(wantEnv) != 0 {
		t.Errorf("Env missing entries: %v", wantEnv)
	}

	resp, err := http.Get(ctrl.URL() + ghControlPath)
	if err != nil {
		t.Fatalf("GET control: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodPost {
		t.Errorf("GET /gh status = %d Allow=%q, want 405 POST", resp.StatusCode, resp.Header.Get("Allow"))
	}
	resp, err = http.Get(ctrl.URL() + "/other")
	if err != nil {
		t.Fatalf("GET other: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /other status = %d, want 404", resp.StatusCode)
	}
	resp, err = http.Post(ctrl.URL()+ghControlPath, "application/json", strings.NewReader("{"))
	if err != nil {
		t.Fatalf("POST malformed: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("malformed request status = %d, want 400", resp.StatusCode)
	}
	if actions := ctrl.Actions(); len(actions) != 0 {
		t.Errorf("malformed control request recorded actions: %+v", actions)
	}

	payload := `{"args":["issue","list"],"gh_repo":"acme/demo"}`
	resp, err = http.Post(ctrl.URL()+ghControlPath, "application/json", bytes.NewReader([]byte(payload)))
	if err != nil {
		t.Fatalf("POST issue list: %v", err)
	}
	var controlResp ghControlResponse
	if err := json.NewDecoder(resp.Body).Decode(&controlResp); err != nil {
		t.Fatalf("decode control response: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || controlResp.ExitCode != 0 {
		t.Errorf("issue list control response = %d/%+v", resp.StatusCode, controlResp)
	}

	actions := ctrl.Actions()
	if len(actions) != 1 {
		t.Fatalf("actions = %d, want 1", len(actions))
	}
	action := actions[0]
	if action.Kind != KindGH || action.Name != "issue list" || !action.OK || !action.Start.Equal(clk.Now()) || !action.End.Equal(clk.Now()) {
		t.Errorf("action = %+v", action)
	}
	actions[0].Args = json.RawMessage(`["mutated"]`)
	actions[0].Result = json.RawMessage(`{"mutated":true}`)
	again := ctrl.Actions()
	if string(again[0].Args) != `["issue","list"]` || strings.Contains(string(again[0].Result), "mutated") {
		t.Errorf("Actions returned aliased data: %+v", again[0])
	}

	if err := ctrl.Close(); err != nil {
		t.Errorf("first Close: %v", err)
	}
	if err := ctrl.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

// TestControlHidesPendingActions checks that an action is not visible in
// Actions until its command finishes and the completion is recorded.
func TestControlHidesPendingActions(t *testing.T) {
	requireJQ(t)
	clk := newEvalTestClock(time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC))
	srv := fakegithub.New(t, clk.Now)
	srv.SetRepo(testGHProject, fakegithub.Repo{ID: 3})
	ctrl, err := NewControl(&ControlOptions{GitHub: srv, Session: testGHSession, Now: clk.Now})
	if err != nil {
		t.Fatalf("NewControl: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	ctrl.execMu.Lock()
	unlocked := false
	unlock := func() {
		if !unlocked {
			unlocked = true
			ctrl.execMu.Unlock()
		}
	}
	defer unlock()

	type result struct {
		status int
		resp   ghControlResponse
		err    error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := http.Post(ctrl.URL()+ghControlPath, "application/json", strings.NewReader(`{"args":["issue","list"],"gh_repo":"acme/demo"}`))
		if err != nil {
			done <- result{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		var decoded ghControlResponse
		if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
			done <- result{status: resp.StatusCode, err: err}
			return
		}
		done <- result{status: resp.StatusCode, resp: decoded}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		ctrl.mu.Lock()
		pending := len(ctrl.actions) > 0 && !ctrl.actions[len(ctrl.actions)-1].done
		ctrl.mu.Unlock()
		if pending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("control request did not register a pending action")
		}
		time.Sleep(time.Millisecond)
	}
	if actions := ctrl.Actions(); len(actions) != 0 {
		t.Fatalf("Actions returned incomplete action: %+v", actions)
	}
	unlock()

	select {
	case res := <-done:
		if res.err != nil || res.status != http.StatusOK || res.resp.ExitCode != 0 {
			t.Fatalf("control response = %d %+v err %v", res.status, res.resp, res.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("control request did not finish after releasing execMu")
	}
	actions := ctrl.Actions()
	if len(actions) != 1 || actions[0].Kind != KindGH || actions[0].Name != "issue list" || !actions[0].OK || len(actions[0].Result) == 0 || actions[0].Start.IsZero() || actions[0].End.IsZero() {
		t.Fatalf("completed actions = %+v", actions)
	}
}

// TestControlActionNames checks how gh arguments map to recorded action
// names.
func TestControlActionNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args []string
		want string
	}{
		{nil, ""},
		{[]string{"issue", "list", "--json", "number"}, "issue list"},
		{[]string{"label", "create", "bug"}, "label create"},
		{[]string{"pr", "view"}, "pr view"},
		{[]string{"repo", "view"}, "repo view"},
		{[]string{"auth", "token"}, "auth token"},
		{[]string{"api", "repos/acme/demo/issues"}, "api"},
		{[]string{"project", "list"}, "project"},
		{[]string{"issue", "--help"}, "issue"},
	}
	for _, tc := range cases {
		if got := ghActionName(tc.args); got != tc.want {
			t.Errorf("ghActionName(%v) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

// TestControlUnsupportedHelper checks the unsupported marker helper on gh
// action results.
func TestControlUnsupportedHelper(t *testing.T) {
	requireJQ(t)
	cases := []struct {
		name string
		act  Action
		want bool
	}{
		{
			name: "unsupported",
			act:  Action{Kind: KindGH, OK: false, Result: json.RawMessage(`{"exit_code":1,"error":"替身不支持"}`)},
			want: true,
		},
		{
			name: "success",
			act:  Action{Kind: KindGH, OK: true, Result: json.RawMessage(`{"exit_code":0}`)},
			want: false,
		},
		{
			name: "other failure",
			act:  Action{Kind: KindGH, OK: false, Result: json.RawMessage(`{"exit_code":1,"stderr":"gh: not found"}`)},
			want: false,
		},
		{
			name: "other kind",
			act:  Action{Kind: KindTool, OK: false, Result: json.RawMessage(`{"error":"替身不支持"}`)},
			want: false,
		},
	}
	for _, tc := range cases {
		if got := GHUnsupported(tc.act); got != tc.want {
			t.Errorf("%s: GHUnsupported = %v, want %v", tc.name, got, tc.want)
		}
	}
}
