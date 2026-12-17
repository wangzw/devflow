package l3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

const (
	startupScheduledRoundLog  = "reconcile: scheduled round finished"
	startupFixedTZ            = "Asia/Shanghai"
	startupFixedOffsetSeconds = 8 * 60 * 60
	startupStartTimeTolerance = 3 * time.Second
)

type startupLockFile struct {
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
	Address   string    `json:"address"`
}

func startupFixedEnv() []string {
	return []string{"TZ=" + startupFixedTZ}
}

func startupAssertLockStartTime(t *testing.T, stderr string, startBefore, startAfter time.Time) {
	t.Helper()
	const marker = "started at "
	at := strings.Index(stderr, marker)
	if at < 0 {
		t.Fatalf("stderr %q does not name the lock holder start time", stderr)
	}
	rest := stderr[at+len(marker):]
	end := strings.IndexAny(rest, ",\r\n")
	if end < 0 {
		end = len(rest)
	}
	raw := rest[:end]
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		t.Fatalf("lock holder start time %q in stderr %q is not RFC3339: %v", raw, stderr, err)
	}
	if _, offset := parsed.Zone(); offset != startupFixedOffsetSeconds {
		t.Errorf("lock holder start time %q has UTC offset %d, want %d for TZ=%s", raw, offset, startupFixedOffsetSeconds, startupFixedTZ)
	}
	if parsed.Before(startBefore.Add(-startupStartTimeTolerance)) || parsed.After(startAfter.Add(startupStartTimeTolerance)) {
		t.Errorf("lock holder start time %q is outside the real start window %s to %s",
			raw, startBefore.Format(time.RFC3339Nano), startAfter.Format(time.RFC3339Nano))
	}
}

func startupWait(t *testing.T, timeout time.Duration, what string, check func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for {
		ok, detail := check()
		if ok {
			return
		}
		last = detail
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out after %s waiting for %s (last: %s)", timeout, what, last)
		}
		timer := time.NewTimer(processPollInterval)
		<-timer.C
	}
}

func (f *processFixture) replaceStartupConfig(t *testing.T, old, replacement string) {
	t.Helper()
	data, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("reading config %s: %v", f.configPath, err)
	}
	text := string(data)
	if count := strings.Count(text, old); count != 1 {
		t.Fatalf("config %s contains %q %d times, want once", f.configPath, old, count)
	}
	updated := strings.Replace(text, old, replacement, 1)
	if err := os.WriteFile(f.configPath, []byte(updated), 0o600); err != nil {
		t.Fatalf("writing config %s: %v", f.configPath, err)
	}
}

func (f *processFixture) appendStartupConfig(t *testing.T, extra string) {
	t.Helper()
	data, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("reading config %s: %v", f.configPath, err)
	}
	if err := os.WriteFile(f.configPath, append(data, []byte(extra)...), 0o600); err != nil {
		t.Fatalf("writing config %s: %v", f.configPath, err)
	}
}

func (f *processFixture) startServeReadyWithEnv(t *testing.T, extraEnv []string) *testProcess {
	t.Helper()
	p := f.startWithEnv(t, extraEnv, "serve", "--config", f.configPath)
	res := p.waitReady(t, f.readyURL())
	if !res.Ready {
		t.Fatalf("devflow serve did not become ready: %s\nstderr:\n%s",
			exitDescription(res.ExitCode, res.ExitSignal), strings.TrimRight(res.Stderr, "\n"))
	}
	return p
}

func (f *processFixture) waitStartupLock(t *testing.T, pid int) startupLockFile {
	t.Helper()
	lockPath := filepath.Join(f.dataDir, "devflow.lock")
	var found startupLockFile
	startupWait(t, processReadyTimeout, fmt.Sprintf("lock file %s with pid %d and address %s", lockPath, pid, f.address), func() (bool, string) {
		data, err := os.ReadFile(lockPath)
		if err != nil {
			return false, err.Error()
		}
		var info startupLockFile
		if err := json.Unmarshal(data, &info); err != nil {
			return false, err.Error()
		}
		if info.PID != pid {
			return false, fmt.Sprintf("pid %d, want %d", info.PID, pid)
		}
		if info.Address != f.address {
			return false, fmt.Sprintf("address %q, want %q", info.Address, f.address)
		}
		if info.StartedAt.IsZero() {
			return false, "started_at is zero"
		}
		found = info
		return true, ""
	})
	return found
}

func startupHTTPGet(t *testing.T, rawURL, host string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("building GET %s: %v", rawURL, err)
	}
	if host != "" {
		req.Host = host
	}
	client := &http.Client{
		Timeout:   processProbeTimeout,
		Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
	}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s with Host %q: %v", rawURL, host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading response from %s with Host %q: %v", rawURL, host, err)
	}
	return resp.StatusCode, resp.Header, string(body)
}

func startupLogOccurrences(path, needle string) (int, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strings.Count(string(data), needle), nil
}

func (f *processFixture) startupLogCount(t *testing.T, needle string) int {
	t.Helper()
	count, err := startupLogOccurrences(f.logPath, needle)
	if err != nil {
		t.Fatalf("reading log %s: %v", f.logPath, err)
	}
	return count
}

func (f *processFixture) waitStartupLogCount(t *testing.T, needle string, want int) {
	t.Helper()
	startupWait(t, processReadyTimeout, fmt.Sprintf("at least %d occurrences of %q in %s", want, needle, f.logPath), func() (bool, string) {
		count, err := startupLogOccurrences(f.logPath, needle)
		if err != nil {
			return false, err.Error()
		}
		if count < want {
			return false, fmt.Sprintf("%d occurrences", count)
		}
		return true, ""
	})
}

func startupRulesWithLimit(limit string) string {
	return fmt.Sprintf(`status-labels: [in-progress]
within:
  - {after: created, kind: unit, expect: [dispatched], limit: %s, tell: [owner]}
previous: []
issue-state: []
`, limit)
}

func writeStartupRules(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing rules file %s: %v", path, err)
	}
}

func replaceStartupRulesAtomically(t *testing.T, path, content string) {
	t.Helper()
	dir := filepath.Dir(path)
	replacement, err := os.CreateTemp(dir, "rules-replacement-*.yaml")
	if err != nil {
		t.Fatalf("creating replacement rules file in %s: %v", dir, err)
	}
	replacementPath := replacement.Name()
	if _, err := replacement.WriteString(content); err != nil {
		_ = replacement.Close()
		t.Fatalf("writing replacement rules file %s: %v", replacementPath, err)
	}
	if err := replacement.Close(); err != nil {
		t.Fatalf("closing replacement rules file %s: %v", replacementPath, err)
	}
	if err := os.Rename(replacementPath, path); err != nil {
		t.Fatalf("replacing rules file %s: %v", path, err)
	}
}

type startupAnomalyList struct {
	Anomalies []struct {
		ID         int64    `json:"id"`
		Kind       string   `json:"kind"`
		Text       string   `json:"text"`
		Recipients []string `json:"recipients"`
		Item       *struct {
			ID int64 `json:"id"`
		} `json:"item"`
	} `json:"anomalies"`
}

func startupListAnomalies(sess *testkit.FakeSession, project string) (startupAnomalyList, error) {
	var out startupAnomalyList
	res := sess.Call("reconcile.list", map[string]any{"project": project})
	if res.Err != nil {
		return out, res.Err
	}
	if res.Status != http.StatusOK {
		return out, fmt.Errorf("reconcile.list returned HTTP %d: %s", res.Status, res.Body)
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		return out, fmt.Errorf("decoding reconcile.list response %s: %w", res.Body, err)
	}
	return out, nil
}

func startupFindOverdue(list startupAnomalyList, itemID int64) (bool, []string) {
	for _, anomaly := range list.Anomalies {
		if anomaly.Kind != "overdue" {
			continue
		}
		if itemID != 0 && (anomaly.Item == nil || anomaly.Item.ID != itemID) {
			continue
		}
		return true, anomaly.Recipients
	}
	return false, nil
}

func startupRegisterProject(t *testing.T, f *processFixture, repoPath string) {
	t.Helper()
	res := f.run(t, "project", "add", repoPath, "--config", f.configPath)
	if res.Code != 0 || res.Signal != 0 {
		t.Fatalf("devflow project add exited %s, want 0; stdout %q; stderr:\n%s",
			exitDescription(res.Code, res.Signal), res.Stdout, strings.TrimRight(res.Stderr, "\n"))
	}
}

// TestStartupSingleton checks that a second service on the same data
// directory exits 1 naming the first process and its start time while the
// first keeps answering.
func TestStartupSingleton(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	startBefore := time.Now()
	first := f.startServeReadyWithEnv(t, startupFixedEnv())
	firstPID := first.cmd.Process.Pid
	f.waitStartupLock(t, firstPID)
	startAfter := time.Now()

	second := f.startWithEnv(t, startupFixedEnv(), "serve", "--config", f.configPath)
	secondResult := second.waitExit(t, processExitTimeout)
	if secondResult.Code != 1 || secondResult.Signal != 0 {
		t.Fatalf("second devflow serve exited %s, want exit code 1; stderr:\n%s",
			exitDescription(secondResult.Code, secondResult.Signal), strings.TrimRight(secondResult.Stderr, "\n"))
	}
	if secondResult.Stdout != "" {
		t.Errorf("second devflow serve stdout = %q, want empty", secondResult.Stdout)
	}
	for _, want := range []string{
		"data directory is in use by another service",
		fmt.Sprintf("process %d", firstPID),
		filepath.Join(f.dataDir, "devflow.lock"),
	} {
		if !strings.Contains(secondResult.Stderr, want) {
			t.Errorf("second devflow serve stderr %q does not contain %q", secondResult.Stderr, want)
		}
	}
	startupAssertLockStartTime(t, secondResult.Stderr, startBefore, startAfter)

	if first.isDone() {
		t.Fatal("first devflow serve exited after the second was refused")
	}
	status, _, body := startupHTTPGet(t, f.readyURL(), "")
	if status != http.StatusOK {
		t.Errorf("first devflow serve /ready = HTTP %d, want 200; body %s", status, body)
	}

	stopResult := first.stop(t, syscall.SIGTERM)
	if stopResult.Code != 0 || stopResult.Signal != 0 {
		t.Fatalf("first devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
			exitDescription(stopResult.Code, stopResult.Signal), strings.TrimRight(stopResult.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopResult)
}

// TestStartupStaleLockAfterSIGKILL checks that a lock file left by a killed
// process does not block the next startup.
func TestStartupStaleLockAfterSIGKILL(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	first := f.startServeReady(t)
	killResult := first.stop(t, syscall.SIGKILL)
	if killResult.Signal != syscall.SIGKILL {
		t.Fatalf("first devflow serve ended with signal %s, want %s",
			killResult.Signal, syscall.SIGKILL)
	}
	lockPath := filepath.Join(f.dataDir, "devflow.lock")
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("lock file %s missing after SIGKILL: %v", lockPath, err)
	}

	second := f.startServeReady(t)
	f.waitStartupLock(t, second.cmd.Process.Pid)
	stopResult := second.stop(t, syscall.SIGTERM)
	if stopResult.Code != 0 || stopResult.Signal != 0 {
		t.Fatalf("restarted devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
			exitDescription(stopResult.Code, stopResult.Signal), strings.TrimRight(stopResult.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopResult)
}

// TestStartupLockBeforeConfig checks that an occupied lock reports a lock
// error with exit code 1 even when the configuration is invalid, and that the
// same configuration exits 2 once the lock is free.
func TestStartupLockBeforeConfig(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	startBefore := time.Now()
	first := f.startServeReadyWithEnv(t, startupFixedEnv())
	firstPID := first.cmd.Process.Pid
	f.waitStartupLock(t, firstPID)
	startAfter := time.Now()

	const badAddress = "not-this-host.invalid:40700"
	oldAddress := "address: " + strconv.Quote(f.config.Address)
	newAddress := "address: " + strconv.Quote(badAddress)
	f.replaceStartupConfig(t, oldAddress, newAddress)

	blocked := f.startWithEnv(t, startupFixedEnv(), "serve", "--config", f.configPath)
	blockedResult := blocked.waitExit(t, processExitTimeout)
	if blockedResult.Code != 1 || blockedResult.Signal != 0 {
		t.Fatalf("locked devflow serve with invalid config exited %s, want exit code 1; stderr:\n%s",
			exitDescription(blockedResult.Code, blockedResult.Signal), strings.TrimRight(blockedResult.Stderr, "\n"))
	}
	for _, want := range []string{
		"data directory is in use by another service",
		fmt.Sprintf("process %d", firstPID),
	} {
		if !strings.Contains(blockedResult.Stderr, want) {
			t.Errorf("locked devflow serve stderr %q does not contain %q", blockedResult.Stderr, want)
		}
	}
	startupAssertLockStartTime(t, blockedResult.Stderr, startBefore, startAfter)
	for _, unwanted := range []string{"http.listeners.main.address", badAddress} {
		if strings.Contains(blockedResult.Stderr, unwanted) {
			t.Errorf("locked devflow serve reported configuration problem %q while the lock was held: %s", unwanted, blockedResult.Stderr)
		}
	}

	stopResult := first.stop(t, syscall.SIGTERM)
	if stopResult.Code != 0 || stopResult.Signal != 0 {
		t.Fatalf("first devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
			exitDescription(stopResult.Code, stopResult.Signal), strings.TrimRight(stopResult.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopResult)

	unlocked := f.startWithEnv(t, startupFixedEnv(), "serve", "--config", f.configPath)
	unlockedResult := unlocked.waitExit(t, processExitTimeout)
	if unlockedResult.Code != 2 || unlockedResult.Signal != 0 {
		t.Fatalf("unlocked devflow serve with invalid config exited %s, want exit code 2; stderr:\n%s",
			exitDescription(unlockedResult.Code, unlockedResult.Signal), strings.TrimRight(unlockedResult.Stderr, "\n"))
	}
	for _, want := range []string{
		"http.listeners.main.address",
		badAddress,
		"the host must be an IP address, localhost, or the local hostname",
	} {
		if !strings.Contains(unlockedResult.Stderr, want) {
			t.Errorf("unlocked devflow serve stderr %q does not contain %q", unlockedResult.Stderr, want)
		}
	}
}

// TestStartupConfigErrors checks that invalid configuration exits 2 and names
// each offending key with its value and requirement.
func TestStartupConfigErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, f *processFixture)
		want   []string
	}{
		{
			name: "invalid listen address",
			mutate: func(t *testing.T, f *processFixture) {
				t.Helper()
				oldAddress := "address: " + strconv.Quote(f.config.Address)
				newAddress := "address: " + strconv.Quote("not-this-host.invalid:40700")
				f.replaceStartupConfig(t, oldAddress, newAddress)
			},
			want: []string{
				"http.listeners.main.address",
				"not-this-host.invalid:40700",
				"the host must be an IP address, localhost, or the local hostname",
			},
		},
		{
			name: "missing rules file",
			mutate: func(t *testing.T, f *processFixture) {
				t.Helper()
				missing := filepath.Join(f.dir, "missing-rules.yaml")
				oldRules := "rules: " + strconv.Quote(f.config.Rules)
				newRules := "rules: " + strconv.Quote(missing)
				f.replaceStartupConfig(t, oldRules, newRules)
			},
			want: []string{"reconcile.rules", "missing-rules.yaml", "file does not exist"},
		},
		{
			name: "unknown key",
			mutate: func(t *testing.T, f *processFixture) {
				t.Helper()
				f.appendStartupConfig(t, "unknown-key: sentinel-937\n")
			},
			want: []string{"unknown-key", "sentinel-937", "unknown key"},
		},
		{
			name: "zero write timeout",
			mutate: func(t *testing.T, f *processFixture) {
				t.Helper()
				oldTimeout := "write-timeout: " + f.config.WriteTimeout.String()
				f.replaceStartupConfig(t, oldTimeout, "write-timeout: 0s")
			},
			want: []string{"http.listeners.main.write-timeout", "0s", "must be greater than zero"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newProcessFixture(t)
			tc.mutate(t, f)
			p := f.startServe(t)
			res := p.waitReady(t, f.readyURL())
			if !res.Exited {
				t.Fatalf("devflow serve did not exit for invalid config: %+v", res)
			}
			if res.ExitCode != 2 || res.ExitSignal != 0 {
				t.Fatalf("devflow serve exited %s, want exit code 2; stderr:\n%s",
					exitDescription(res.ExitCode, res.ExitSignal), strings.TrimRight(res.Stderr, "\n"))
			}
			if stdout := p.exitResult().Stdout; stdout != "" {
				t.Errorf("devflow serve stdout = %q, want empty", stdout)
			}
			for _, want := range tc.want {
				if !strings.Contains(res.Stderr, want) {
					t.Errorf("stderr %q does not contain %q", res.Stderr, want)
				}
			}
		})
	}
}

// TestStartupRulesFile checks that the service checks against the configured
// rules file and picks up another rules file both in place and through the
// configuration after a restart.
func TestStartupRulesFile(t *testing.T) {
	env := sandbox.Setup(t)
	rulesDir := t.TempDir()
	longRulesPath := filepath.Join(rulesDir, "long-rules.yaml")
	writeStartupRules(t, longRulesPath, startupRulesWithLimit("1h"))

	f := newProcessFixture(t,
		withFakeGitHub(),
		withRulesFile(longRulesPath),
		withProcessConfig(func(c *processConfig) {
			c.ReconcileInterval = 200 * time.Millisecond
		}),
	)
	repo := env.Repo("example/app")
	f.github.SetRepo("example/app", fakegithub.Repo{Heads: repo.RemoteHeads})

	first := f.startServeReady(t)
	startupRegisterProject(t, f, repo.Path())

	sess := testkit.Connect(t, "http://"+f.address, "startup-rules-session")
	t.Cleanup(sess.Exit)
	sess.Do(t, "session.register", map[string]any{"name": "engineer-1"}, nil)

	var created struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	sess.Do(t, "ledger.create", map[string]any{
		"project": "example/app",
		"items":   []map[string]any{{"kind": "unit", "title": "rules startup unit"}},
	}, &created)
	if len(created.Items) != 1 || created.Items[0].ID == 0 {
		t.Fatalf("ledger.create returned %+v, want one unit with an id", created.Items)
	}
	unitID := created.Items[0].ID

	baselineRounds := f.startupLogCount(t, startupScheduledRoundLog)
	f.waitStartupLogCount(t, startupScheduledRoundLog, baselineRounds+3)
	list, err := startupListAnomalies(sess, "example/app")
	if err != nil {
		t.Fatalf("reconcile.list with the long rules file: %v", err)
	}
	if overdue, _ := startupFindOverdue(list, unitID); overdue {
		t.Fatalf("overdue anomaly appeared while the configured rules file allowed 1h: %+v", list.Anomalies)
	}

	replaceStartupRulesAtomically(t, longRulesPath, startupRulesWithLimit("200ms"))
	var overdueRecipients []string
	startupWait(t, processReadyTimeout, "overdue anomaly after replacing the rules file", func() (bool, string) {
		current, listErr := startupListAnomalies(sess, "example/app")
		if listErr != nil {
			return false, listErr.Error()
		}
		overdue, recipients := startupFindOverdue(current, unitID)
		if !overdue {
			return false, fmt.Sprintf("%d anomalies, none overdue for item %d", len(current.Anomalies), unitID)
		}
		overdueRecipients = recipients
		return true, ""
	})
	if len(overdueRecipients) != 1 || overdueRecipients[0] != "engineer-1" {
		t.Errorf("overdue anomaly recipients = %v, want [engineer-1]", overdueRecipients)
	}

	stopResult := first.stop(t, syscall.SIGTERM)
	if stopResult.Code != 0 || stopResult.Signal != 0 {
		t.Fatalf("devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
			exitDescription(stopResult.Code, stopResult.Signal), strings.TrimRight(stopResult.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopResult)

	otherRulesPath := filepath.Join(rulesDir, "other-rules.yaml")
	writeStartupRules(t, otherRulesPath, startupRulesWithLimit("1h"))
	oldRules := "rules: " + strconv.Quote(longRulesPath)
	newRules := "rules: " + strconv.Quote(otherRulesPath)
	f.replaceStartupConfig(t, oldRules, newRules)

	beforeRestartRounds := f.startupLogCount(t, startupScheduledRoundLog)
	second := f.startServeReady(t)
	f.waitStartupLogCount(t, startupScheduledRoundLog, beforeRestartRounds+2)
	list, err = startupListAnomalies(sess, "example/app")
	if err != nil {
		t.Fatalf("reconcile.list after pointing the configuration at another rules file: %v", err)
	}
	if overdue, _ := startupFindOverdue(list, unitID); overdue {
		t.Fatalf("overdue anomaly remained after switching to another rules file with a 1h limit: %+v", list.Anomalies)
	}

	stopResult = second.stop(t, syscall.SIGTERM)
	if stopResult.Code != 0 || stopResult.Signal != 0 {
		t.Fatalf("restarted devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
			exitDescription(stopResult.Code, stopResult.Signal), strings.TrimRight(stopResult.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopResult)
}

// TestStartupPortInUse checks that a port already in use makes serve exit 1.
func TestStartupPortInUse(t *testing.T) {
	t.Parallel()

	holder, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupying an ephemeral port: %v", err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	address := holder.Addr().String()

	f := newProcessFixture(t, withProcessAddress(address))
	p := f.startServe(t)
	res := p.waitExit(t, processExitTimeout)
	if res.Code != 1 || res.Signal != 0 {
		t.Fatalf("devflow serve with an occupied port exited %s, want exit code 1; stderr:\n%s",
			exitDescription(res.Code, res.Signal), strings.TrimRight(res.Stderr, "\n"))
	}
	for _, want := range []string{address, "already in use"} {
		if !strings.Contains(res.Stderr, want) {
			t.Errorf("stderr %q does not contain %q", res.Stderr, want)
		}
	}
}

// TestStartupServeOccupiedPortWithCompetingListener checks that
// TestStartupPortInUse holds the port it configures before serve starts, so a
// competing listener cannot take it between fixture setup and serve startup.
func TestStartupServeOccupiedPortWithCompetingListener(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartupPortInUse$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), competingFixturePortEnv+"=1", reuseTestBinaryEnv+"="+testDevflowBinary)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("competing-listener probe timed out after %s:\n%s", time.Minute, out)
	}
	if err != nil {
		t.Fatalf("TestStartupPortInUse failed with a competing listener for the fixture port: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: TestStartupPortInUse") {
		t.Fatalf("child test process did not pass TestStartupPortInUse:\n%s", out)
	}
	if !strings.Contains(string(out), "competing fixture listener found") {
		t.Fatalf("competing fixture listener did not run against a held port:\n%s", out)
	}
}

// TestStartupEnvironmentIgnored checks that environment variables resembling
// configuration keys and DEVFLOW_SESSION do not change startup or the data
// directory.
func TestStartupEnvironmentIgnored(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	envDataDir := filepath.Join(t.TempDir(), "env-data")
	envDerivedDir := filepath.Join(t.TempDir(), "env-derived-data")
	envDBPath := filepath.Join(t.TempDir(), "env-state.db")
	otherPort := testkit.Port(t)
	extraEnv := []string{
		"DEVFLOW_SESSION=session-from-env",
		"HOST_DATA_DIR=" + envDataDir,
		"DEVFLOW_HOST__DATA_DIR=" + envDerivedDir,
		"RECONCILE_INTERVAL=not-a-duration",
		"DEVFLOW_RECONCILE__INTERVAL=not-a-duration",
		"HTTP_LISTENERS=" + fmt.Sprintf(`{"main":{"address":"127.0.0.1:%d","write-timeout":"5m","drain-timeout":"10s"}}`, otherPort),
		"DEVFLOW_HTTP__LISTENERS=" + fmt.Sprintf(`{"main":{"address":"127.0.0.1:%d","write-timeout":"5m","drain-timeout":"10s"}}`, otherPort),
		"LOG_LEVEL=bogus",
		"DB_SQLITE_DSN=" + envDBPath,
	}

	p := f.startServeReadyWithEnv(t, extraEnv)
	f.waitStartupLock(t, p.cmd.Process.Pid)
	for _, path := range []string{envDataDir, envDerivedDir, envDBPath} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("environment-derived path %s exists (stat error %v), want absent", path, err)
		}
	}
	for _, path := range []string{filepath.Join(f.dataDir, "devflow.lock"), filepath.Join(f.dataDir, "state.db")} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("configured data directory is missing %s: %v", path, err)
		}
	}

	stopResult := p.stop(t, syscall.SIGTERM)
	if stopResult.Code != 0 || stopResult.Signal != 0 {
		t.Fatalf("devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
			exitDescription(stopResult.Code, stopResult.Signal), strings.TrimRight(stopResult.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopResult)
}

// TestStartupProjectAddSuccess checks that devflow project add registers a
// project through a running service and prints its name and target branch.
func TestStartupProjectAddSuccess(t *testing.T) {
	env := sandbox.Setup(t)
	f := newProcessFixture(t, withFakeGitHub())
	repo := env.Repo("example/app")
	f.github.SetRepo("example/app", fakegithub.Repo{Heads: repo.RemoteHeads})

	p := f.startServeReady(t)
	res := f.run(t, "project", "add", repo.Path(), "--config", f.configPath)
	if res.Code != 0 || res.Signal != 0 {
		t.Fatalf("devflow project add exited %s, want exit code 0; stdout %q; stderr:\n%s",
			exitDescription(res.Code, res.Signal), res.Stdout, strings.TrimRight(res.Stderr, "\n"))
	}
	if res.Stderr != "" {
		t.Errorf("devflow project add stderr = %q, want empty", res.Stderr)
	}
	const wantOutput = "Registered project example/app with target branch main\n"
	if res.Stdout != wantOutput {
		t.Errorf("devflow project add stdout = %q, want %q", res.Stdout, wantOutput)
	}

	stopResult := p.stop(t, syscall.SIGTERM)
	if stopResult.Code != 0 || stopResult.Signal != 0 {
		t.Fatalf("devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
			exitDescription(stopResult.Code, stopResult.Signal), strings.TrimRight(stopResult.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopResult)
}

// TestStartupProjectAddServiceNotRunning checks that project add exits 1 and
// creates no data directory when no service is running.
func TestStartupProjectAddServiceNotRunning(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	projectPath := t.TempDir()
	res := f.run(t, "project", "add", projectPath, "--config", f.configPath)
	if res.Code != 1 || res.Signal != 0 {
		t.Fatalf("devflow project add without a service exited %s, want exit code 1; stdout %q; stderr:\n%s",
			exitDescription(res.Code, res.Signal), res.Stdout, strings.TrimRight(res.Stderr, "\n"))
	}
	if res.Stdout != "" {
		t.Errorf("devflow project add stdout = %q, want empty", res.Stdout)
	}
	for _, want := range []string{f.address, "the devflow service is not running"} {
		if !strings.Contains(res.Stderr, want) {
			t.Errorf("stderr %q does not contain %q", res.Stderr, want)
		}
	}
	if _, err := os.Stat(f.dataDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("data directory %s exists after failed project add (stat error %v), want absent", f.dataDir, err)
	}
}

// TestStartupHostGuard checks that requests with a foreign Host domain are
// refused with 403 on each endpoint while a local Host is accepted.
func TestStartupHostGuard(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	p := f.startServeReady(t)

	for _, path := range []string{"/ready", "/api/v1/reconcile/list", "/"} {
		status, header, body := startupHTTPGet(t, "http://"+f.address+path, "evil.example")
		if status != http.StatusForbidden {
			t.Errorf("GET %s with Host evil.example = HTTP %d, want 403; body %s", path, status, body)
		}
		if contentType := header.Get("Content-Type"); !strings.Contains(contentType, "application/problem+json") {
			t.Errorf("GET %s with Host evil.example Content-Type = %q, want application/problem+json", path, contentType)
		}
		if !strings.Contains(body, "evil.example") {
			t.Errorf("GET %s with Host evil.example body %q does not mention the Host", path, body)
		}
	}

	status, _, body := startupHTTPGet(t, f.readyURL(), "localhost:"+strconv.Itoa(f.port))
	if status != http.StatusOK {
		t.Errorf("GET /ready with Host localhost:%d = HTTP %d, want 200; body %s", f.port, status, body)
	}

	stopResult := p.stop(t, syscall.SIGTERM)
	if stopResult.Code != 0 || stopResult.Signal != 0 {
		t.Fatalf("devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
			exitDescription(stopResult.Code, stopResult.Signal), strings.TrimRight(stopResult.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopResult)
}
