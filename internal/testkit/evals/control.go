package evals

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	// ControlURLEnv names the environment variable giving the fake gh the
	// evaluation control server's base URL.
	ControlURLEnv = "DEVFLOW_EVALS_GH_URL"
	// GHAuthEnv names the environment variable whose value the fake gh prints
	// for gh auth token.
	GHAuthEnv = "DEVFLOW_EVALS_GH_TOKEN"
	// UnsupportedReason is recorded on a gh action whose command, flag or API
	// endpoint the fake gh does not implement.
	UnsupportedReason = "替身不支持"

	ghControlPath = "/gh"
)

// ControlOptions configures a Control server.
type ControlOptions struct {
	// GitHub receives every issue, label, comment and pull request change.
	GitHub *fakegithub.Server
	// Session is the login used as comment author and resolved for @me when
	// the fake gh does not supply DEVFLOW_SESSION.
	Session string
	// Now returns the current time; nil selects time.Now.
	Now func() time.Time
}

// Control is the local HTTP endpoint that the fake gh calls. It applies each
// command to the fake GitHub server and records it as a gh action without
// entering FakeGitHub's request log. Safe for concurrent use.
type Control struct {
	gh          *fakegithub.Server
	sessionName string
	now         func() time.Time
	url         string
	httpServer  *http.Server

	closeOnce sync.Once
	closeErr  error

	mu      sync.Mutex
	actions []ghActionSlot

	execMu sync.Mutex
	labels map[string]map[string]ghLabel
}

type ghActionSlot struct {
	action Action
	done   bool
}

type ghControlRequest struct {
	Args    []string `json:"args"`
	Cwd     string   `json:"cwd"`
	Stdin   string   `json:"stdin,omitempty"`
	Token   string   `json:"token,omitempty"`
	Repo    string   `json:"repo,omitempty"`
	Branch  string   `json:"branch,omitempty"`
	GHRepo  string   `json:"gh_repo,omitempty"`
	Session string   `json:"session,omitempty"`
}

type ghControlResponse struct {
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exit_code"`
}

type ghActionOutcome struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	Error    string `json:"error,omitempty"`
}

type ghRunResult struct {
	stdout      string
	stderr      string
	exitCode    int
	unsupported bool
}

type ghLabel struct {
	name        string
	description string
	color       string
	createdAt   time.Time
	updatedAt   time.Time
}

// NewControl starts a control server on a random local port. It returns an
// error when GitHub is nil or the listener fails.
func NewControl(opts *ControlOptions) (*Control, error) {
	if opts == nil || opts.GitHub == nil {
		return nil, errors.New("evals: control requires a fakegithub server")
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	c := &Control{
		gh:          opts.GitHub,
		sessionName: opts.Session,
		now:         now,
		labels:      map[string]map[string]ghLabel{},
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ghControlPath {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		at := now()
		var req ghControlRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20))
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "invalid control request", http.StatusBadRequest)
			return
		}
		idx := c.beginAction(at, req.Args)
		c.execMu.Lock()
		res := c.executeGH(req)
		resp := ghControlResponse{Stdout: res.stdout, Stderr: res.stderr, ExitCode: res.exitCode}
		c.finishAction(idx, resp, res.unsupported, req.Token, now())
		c.execMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("evals: listening for gh control: %w", err)
	}
	c.httpServer = &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	c.url = "http://" + ln.Addr().String()
	go func() {
		_ = c.httpServer.Serve(ln)
	}()
	return c, nil
}

// URL returns the control server's base URL.
func (c *Control) URL() string { return c.url }

// Env returns the environment entries a fake gh process needs: the control
// URL and the credential token.
func (c *Control) Env(token string) []string {
	return []string{ControlURLEnv + "=" + c.url, GHAuthEnv + "=" + token}
}

// Close stops the control server.
func (c *Control) Close() error {
	c.closeOnce.Do(func() {
		if c.httpServer != nil {
			if err := c.httpServer.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				c.closeErr = err
			}
		}
	})
	return c.closeErr
}

// Actions returns copies of the completed gh actions received so far in
// arrival order. Actions still executing are omitted.
func (c *Control) Actions() []Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Action, 0, len(c.actions))
	for _, slot := range c.actions {
		if slot.done {
			out = append(out, cloneAction(slot.action))
		}
	}
	return out
}

// GHUnsupported reports whether a is a gh action the fake gh refused because
// the evaluation environment does not implement it.
func GHUnsupported(a Action) bool {
	if a.Kind != KindGH || a.OK {
		return false
	}
	var outcome ghActionOutcome
	if err := json.Unmarshal(a.Result, &outcome); err == nil {
		if outcome.Error == UnsupportedReason {
			return true
		}
		if strings.Contains(outcome.Stderr, UnsupportedReason) {
			return true
		}
	}
	return strings.Contains(string(a.Result), UnsupportedReason)
}

func (c *Control) beginAction(at time.Time, args []string) int {
	if args == nil {
		args = []string{}
	}
	rawArgs, _ := json.Marshal(args)
	c.mu.Lock()
	a := Action{
		Seq:   len(c.actions),
		Start: at,
		Kind:  KindGH,
		Name:  ghActionName(args),
		Args:  rawArgs,
	}
	c.actions = append(c.actions, ghActionSlot{action: a})
	c.mu.Unlock()
	return a.Seq
}

func (c *Control) finishAction(idx int, resp ghControlResponse, unsupported bool, token string, end time.Time) {
	outcome := ghActionOutcome{
		ExitCode: resp.ExitCode,
		Stdout:   redactToken(resp.Stdout, token),
		Stderr:   redactToken(resp.Stderr, token),
	}
	if unsupported {
		outcome.Error = UnsupportedReason
	}
	raw, _ := json.Marshal(outcome)
	c.mu.Lock()
	c.actions[idx].action.End = end
	c.actions[idx].action.Result = raw
	c.actions[idx].action.OK = resp.ExitCode == 0
	c.actions[idx].done = true
	c.mu.Unlock()
}

func redactToken(s, token string) string {
	if token == "" || s == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "<redacted>")
}

func ghActionName(args []string) string {
	if len(args) == 0 {
		return ""
	}
	switch args[0] {
	case "issue", "label", "pr", "repo", "auth":
		if len(args) >= 2 && !strings.HasPrefix(args[1], "-") {
			return args[0] + " " + args[1]
		}
	}
	return args[0]
}
