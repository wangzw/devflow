// Host isolation coverage for the merged devflow service: default data
// directories and relocation, loopback-only listening, runtime files and
// GitHub credential handling.

package l3

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

func trainHostWaitLock(t *testing.T, lockPath string, pid int, address string) startupLockFile {
	t.Helper()
	var found startupLockFile
	startupWait(t, processReadyTimeout, fmt.Sprintf("lock file %s with pid %d and address %s", lockPath, pid, address), func() (bool, string) {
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
		if info.Address != address {
			return false, fmt.Sprintf("address %q, want %q", info.Address, address)
		}
		if info.StartedAt.IsZero() {
			return false, "started_at is zero"
		}
		found = info
		return true, ""
	})
	return found
}

func trainHostWaitNonEmptyFile(t *testing.T, path string) {
	t.Helper()
	startupWait(t, processReadyTimeout, fmt.Sprintf("non-empty file %s", path), func() (bool, string) {
		data, err := os.ReadFile(path)
		if err != nil {
			return false, err.Error()
		}
		if len(data) == 0 {
			return false, "empty"
		}
		return true, ""
	})
}

func trainHostCopyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if mkdirErr := os.MkdirAll(target, info.Mode().Perm()); mkdirErr != nil {
				return mkdirErr
			}
			return os.Chmod(target, info.Mode().Perm())
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			link, linkErr := os.Readlink(path)
			if linkErr != nil {
				return linkErr
			}
			return os.Symlink(link, target)
		}
		source, openErr := os.Open(path)
		if openErr != nil {
			return openErr
		}
		defer func() { _ = source.Close() }()
		destination, createErr := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if createErr != nil {
			return createErr
		}
		if _, copyErr := io.Copy(destination, source); copyErr != nil {
			_ = destination.Close()
			return copyErr
		}
		return destination.Close()
	})
	if err != nil {
		t.Fatalf("copying tree %s to %s: %v", src, dst, err)
	}
}

func trainHostAssertTreeNoString(t *testing.T, root, needle string, skip func(rel string) bool) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if skip != nil && skip(rel) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(needle)) {
			t.Errorf("file %s contains forbidden value %q", path, needle)
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("walk %s for %q: %v", root, needle, err)
	}
}

func trainHostNonLoopbackDialTargets(t *testing.T, port string) []string {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatalf("enumerating local interfaces: %v", err)
	}
	var targets []string
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			var ip net.IP
			switch value := address.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
				continue
			}
			host := ip.String()
			if ip.To16() != nil && ip.To4() == nil && ip.IsLinkLocalUnicast() && iface.Name != "" {
				host += "%" + iface.Name
			}
			targets = append(targets, net.JoinHostPort(host, port))
		}
	}
	sort.Strings(targets)
	unique := make([]string, 0, len(targets))
	for _, target := range targets {
		if len(unique) > 0 && unique[len(unique)-1] == target {
			continue
		}
		unique = append(unique, target)
	}
	return unique
}

func trainHostShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func trainHostInstallGHProbe(t *testing.T) string {
	t.Helper()
	realGH, err := exec.LookPath("gh")
	if err != nil {
		t.Fatalf("locating sandbox fake gh: %v", err)
	}
	marker := filepath.Join(t.TempDir(), "gh-probe.log")
	binDir := t.TempDir()
	script := "#!/bin/sh\n" +
		"printf 'invoked\\n' >> " + trainHostShellQuote(marker) + "\n" +
		"exec " + trainHostShellQuote(realGH) + " \"$@\"\n"
	ghPath := filepath.Join(binDir, "gh")
	if err := os.WriteFile(ghPath, []byte(script), 0o755); err != nil {
		t.Fatalf("writing gh probe wrapper %s: %v", ghPath, err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return marker
}

func trainHostGHProbeCount(t *testing.T, marker string) int {
	t.Helper()
	data, err := os.ReadFile(marker)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatalf("reading gh probe marker %s: %v", marker, err)
	}
	return strings.Count(string(data), "invoked\n")
}

// TestIsolationGlobalDirectoriesAndRelocation checks that the default data
// directory stays under HOME without touching XDG directories, and that moving
// an existing devflow data directory preserves state without changing the old
// directory.
func TestIsolationGlobalDirectoriesAndRelocation(t *testing.T) {
	t.Run("default data dir stays under home and leaves xdg untouched", func(t *testing.T) {
		xdgConfig := t.TempDir()
		xdgData := t.TempDir()
		xdgState := t.TempDir()
		xdgCache := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", xdgConfig)
		t.Setenv("XDG_DATA_HOME", xdgData)
		t.Setenv("XDG_STATE_HOME", xdgState)
		t.Setenv("XDG_CACHE_HOME", xdgCache)
		xdgBefore := map[string]map[string]wi445TreeValue{
			"config": wi445TreeSnapshot(t, xdgConfig),
			"data":   wi445TreeSnapshot(t, xdgData),
			"state":  wi445TreeSnapshot(t, xdgState),
			"cache":  wi445TreeSnapshot(t, xdgCache),
		}

		f := newProcessFixture(t)
		data, err := os.ReadFile(f.configPath)
		if err != nil {
			t.Fatalf("read config %s: %v", f.configPath, err)
		}
		hostBlock := "host:\n  data-dir: " + strconv.Quote(f.dataDir) + "\n"
		updated := wi445ReplaceOnce(t, string(data), hostBlock, "")
		updated += "\n" + wi445ValidTrainConfig
		wi445WriteFile(t, f.configPath, updated)

		defaultDir := filepath.Join(f.dir, ".local", "share", "devflow")
		res := f.run(t, "migrate", "--config", f.configPath)
		wi445AssertMigrateSuccess(t, res, "migrate with default data dir")
		if _, err := os.Stat(filepath.Join(defaultDir, "state.db")); err != nil {
			t.Fatalf("default state database missing: %v", err)
		}
		if _, err := os.Stat(filepath.Join(defaultDir, "schema.fingerprint")); err != nil {
			t.Fatalf("default schema fingerprint missing: %v", err)
		}
		if _, err := os.Stat(f.dataDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("explicit data dir %s exists after default-dir migrate: %v", f.dataDir, err)
		}
		wi445AssertMode(t, defaultDir, 0o700)
		wi445AssertMode(t, filepath.Join(defaultDir, "schema.fingerprint"), 0o600)

		p := f.startServeReady(t)
		trainHostWaitLock(t, filepath.Join(defaultDir, "devflow.lock"), p.cmd.Process.Pid, f.address)
		status, _, body := startupHTTPGet(t, f.readyURL(), "")
		if status != http.StatusOK {
			t.Fatalf("GET /ready answered %d, want 200; body %s", status, body)
		}
		trainHostWaitNonEmptyFile(t, filepath.Join(defaultDir, "logs", "devflow.log"))
		wi445AssertMode(t, filepath.Join(defaultDir, "logs"), 0o700)
		for _, name := range []string{"devflow.lock", "logs/devflow.log", "state.db"} {
			wi445AssertMode(t, filepath.Join(defaultDir, name), 0o600)
		}
		if _, err := os.Stat(f.dataDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("explicit data dir %s exists while service runs with default data dir: %v", f.dataDir, err)
		}

		stopRes := p.stop(t, syscall.SIGTERM)
		if stopRes.Code != 0 || stopRes.Signal != 0 {
			t.Fatalf("devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
				exitDescription(stopRes.Code, stopRes.Signal), strings.TrimRight(stopRes.Stderr, "\n"))
		}
		assertServeOutputClean(t, stopRes)
		if _, err := os.Stat(filepath.Join(defaultDir, "state.db")); err != nil {
			t.Errorf("default state database missing after stop: %v", err)
		}
		if _, err := os.Stat(f.dataDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("explicit data dir %s exists after stop with default data dir: %v", f.dataDir, err)
		}
		for name, before := range xdgBefore {
			dir := map[string]string{
				"config": xdgConfig,
				"data":   xdgData,
				"state":  xdgState,
				"cache":  xdgCache,
			}[name]
			if after := wi445TreeSnapshot(t, dir); !wi445SnapshotsEqual(before, after) {
				t.Errorf("XDG %s directory changed: before=%v after=%v", name, before, after)
			}
		}
	})

	t.Run("relocated data dir preserves state and leaves old tree unchanged", func(t *testing.T) {
		f := newTrainFixture(t, withTrainWritable(wi445Alpha), withTrainFixtureTimeout(20*time.Second))
		f.Start()
		f.Register(wi445Alpha, wi445Target)
		watcher := f.NotifySession(wi445Alpha)
		var notifyAfter int64
		pauseRes := f.Request(http.MethodPost, trainFixtureProjectPath("/api/v1/trains/targets/main/pause", wi445Alpha), nil, map[string]any{
			"reason":       "relocation hold",
			"requested_by": "operator-460",
		})
		if pauseRes.Status != http.StatusOK {
			t.Fatalf("pause answered %d: %s", pauseRes.Status, pauseRes.Body)
		}
		pauseNotif := f.WaitNotification(watcher, &notifyAfter, "target paused relocation hold", func(n testkit.Notification) bool {
			return trainNotificationForTarget(n, wi445Alpha, wi445Target, "target-paused")
		})
		pauseEvent := f.EventForNotification(wi445Alpha, pauseNotif)
		if pauseEvent.Type != "target_paused" || pauseEvent.Reason != "relocation hold" {
			t.Fatalf("relocation paused event = %+v, want reason relocation hold", pauseEvent)
		}
		f.Stop()

		newDir := filepath.Join(t.TempDir(), "relocated-data")
		trainHostCopyTree(t, f.dataDir, newDir)
		oldBefore := wi445TreeSnapshot(t, f.dataDir)

		configData, err := os.ReadFile(f.configPath)
		if err != nil {
			t.Fatalf("read config %s: %v", f.configPath, err)
		}
		oldLine := "  data-dir: " + strconv.Quote(f.dataDir)
		newLine := "  data-dir: " + strconv.Quote(newDir)
		updated := wi445ReplaceOnce(t, string(configData), oldLine, newLine)
		wi445WriteFile(t, f.configPath, updated)

		migrateRes := f.run(t, "migrate", "--config", f.configPath)
		wi445AssertMigrateSuccess(t, migrateRes, "migrate after relocating data dir")
		if _, err := os.Stat(filepath.Join(newDir, "state.db")); err != nil {
			t.Fatalf("relocated state database missing: %v", err)
		}
		if after := wi445TreeSnapshot(t, f.dataDir); !wi445SnapshotsEqual(oldBefore, after) {
			t.Errorf("old data dir changed during relocation migrate: before=%v after=%v", oldBefore, after)
		}

		p := f.startReadyProcess(f.t, nil, f.initialStartRetryMode(), "devflow serve did not become ready after relocating data dir")
		trainHostWaitLock(t, filepath.Join(newDir, "devflow.lock"), p.cmd.Process.Pid, f.address)
		trainHostWaitNonEmptyFile(t, filepath.Join(newDir, "logs", "devflow.log"))
		status := f.Status(wi445Alpha, wi445Target)
		if !status.Paused.Paused || status.Paused.Reason != "relocation hold" {
			t.Errorf("relocated status paused = %+v, want paused with relocation hold", status.Paused)
		}
		if events := f.Events(wi445Alpha, wi445Target, 0, 1000); !trainHostEventsContain(events.Events, "target_paused", "relocation hold") {
			t.Errorf("relocated events = %+v, want target_paused with relocation hold", events.Events)
		}
		if after := wi445TreeSnapshot(t, f.dataDir); !wi445SnapshotsEqual(oldBefore, after) {
			t.Errorf("old data dir changed while service ran on relocated dir: before=%v after=%v", oldBefore, after)
		}

		stopRes := p.stop(f.t, syscall.SIGTERM)
		if stopRes.Code != 0 || stopRes.Signal != 0 {
			t.Fatalf("relocated devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
				exitDescription(stopRes.Code, stopRes.Signal), strings.TrimRight(stopRes.Stderr, "\n"))
		}
		assertServeOutputClean(t, stopRes)
		if after := wi445TreeSnapshot(t, f.dataDir); !wi445SnapshotsEqual(oldBefore, after) {
			t.Errorf("old data dir changed after relocated service stop: before=%v after=%v", oldBefore, after)
		}
		f.AssertCloneClean(wi445Alpha)
	})
}

func trainHostEventsContain(events []testkit.Event, eventType, reason string) bool {
	for _, event := range events {
		if event.Type == eventType && event.Reason == reason {
			return true
		}
	}
	return false
}

// TestIsolationLoopbackOnlyListening checks that the fixture listener is on a
// loopback address, accepts loopback connections and refuses every local
// non-loopback address on the same port.
func TestIsolationLoopbackOnlyListening(t *testing.T) {
	f := newProcessFixture(t)
	host, port, err := net.SplitHostPort(f.address)
	if err != nil {
		t.Fatalf("split listen address %q: %v", f.address, err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		t.Fatalf("listen host %q is not a loopback IP", host)
	}
	p := f.startServeReady(t)
	trainHostWaitLock(t, filepath.Join(f.dataDir, "devflow.lock"), p.cmd.Process.Pid, f.address)
	trainHostWaitNonEmptyFile(t, filepath.Join(f.dataDir, "logs", "devflow.log"))
	wi445AssertMode(t, f.dataDir, 0o700)
	wi445AssertMode(t, filepath.Join(f.dataDir, "logs"), 0o700)
	for _, name := range []string{"devflow.lock", "state.db", "schema.fingerprint", "logs/devflow.log"} {
		wi445AssertMode(t, filepath.Join(f.dataDir, name), 0o600)
	}

	conn, err := net.DialTimeout("tcp", f.address, time.Second)
	if err != nil {
		t.Fatalf("loopback dial %s: %v", f.address, err)
	}
	_ = conn.Close()
	status, _, body := startupHTTPGet(t, f.readyURL(), "")
	if status != http.StatusOK {
		t.Fatalf("GET /ready answered %d, want 200; body %s", status, body)
	}
	targets := trainHostNonLoopbackDialTargets(t, port)
	if len(targets) == 0 {
		t.Log("environment has no non-loopback local address; skipped non-loopback dial checks")
	}
	for _, target := range targets {
		conn, err := net.DialTimeout("tcp", target, 500*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			t.Errorf("connected to non-loopback address %s; service must listen on loopback only", target)
		}
	}

	stopRes := p.stop(t, syscall.SIGTERM)
	if stopRes.Code != 0 || stopRes.Signal != 0 {
		t.Fatalf("devflow serve exited %s on SIGTERM, want exit code 0; stderr:\n%s",
			exitDescription(stopRes.Code, stopRes.Signal), strings.TrimRight(stopRes.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopRes)
}

// TestIsolationNoGitHubCredentials drives successful GitHub-backed train
// operations and checks that the sandbox fake gh credential never reaches API
// responses, headers, configuration, logs, process output or persisted state.
func TestIsolationNoGitHubCredentials(t *testing.T) {
	f := newTrainFixture(t, withTrainWritable(wi445Alpha), withTrainFixtureTimeout(30*time.Second))
	ghProbe := trainHostInstallGHProbe(t)
	f.Start()
	f.Register(wi445Alpha, wi445Target)
	watcher := f.NotifySession(wi445Alpha)
	var notifyAfter int64
	if calls := trainHostGHProbeCount(t, ghProbe); calls == 0 {
		t.Fatal("service did not invoke the sandbox fake gh for GitHub authentication")
	}

	var responses []trainFixtureResponse
	collect := func(res trainFixtureResponse, wantStatus int, what string) trainFixtureResponse {
		t.Helper()
		if res.Status != wantStatus {
			t.Fatalf("%s answered %d, want %d; body=%s", what, res.Status, wantStatus, res.Body)
		}
		responses = append(responses, res)
		return res
	}

	statusPath := trainFixtureProjectPath("/api/v1/trains/targets/main/status", wi445Alpha)
	configPath := trainFixtureProjectPath("/api/v1/trains/config", wi445Alpha)
	eventsPath := trainFixtureProjectPath("/api/v1/observe/trains/main/changes?cursor=0", wi445Alpha)
	reportPath := trainFixtureProjectPath("/api/v1/trains/targets/main/report", wi445Alpha)
	syncPath := trainFixtureProjectPath("/api/v1/trains/targets/main/sync", wi445Alpha)
	pausePath := trainFixtureProjectPath("/api/v1/trains/targets/main/pause", wi445Alpha)
	resumePath := trainFixtureProjectPath("/api/v1/trains/targets/main/resume", wi445Alpha)

	collect(f.Request(http.MethodPost, syncPath, nil, nil), http.StatusOK, "train.sync")
	f.WaitTrainIdle()
	collect(f.Request(http.MethodPost, pausePath, nil, map[string]any{
		"reason":       "credential scan hold",
		"requested_by": "operator-460",
	}), http.StatusOK, "train.pause")
	pauseNotif := f.WaitNotification(watcher, &notifyAfter, "target paused credential scan hold", func(n testkit.Notification) bool {
		return trainNotificationForTarget(n, wi445Alpha, wi445Target, "target-paused")
	})
	pauseEvent := f.EventForNotification(wi445Alpha, pauseNotif)
	if pauseEvent.Type != "target_paused" || pauseEvent.Reason != "credential scan hold" {
		t.Fatalf("credential scan paused event = %+v, want reason credential scan hold", pauseEvent)
	}
	collect(f.Request(http.MethodPost, resumePath, nil, map[string]any{
		"reason":       "credential scan done",
		"requested_by": "operator-460",
	}), http.StatusOK, "train.resume")
	resumeNotif := f.WaitNotification(watcher, &notifyAfter, "target resumed credential scan done", func(n testkit.Notification) bool {
		return trainNotificationForTarget(n, wi445Alpha, wi445Target, "target-resumed")
	})
	resumeEvent := f.EventForNotification(wi445Alpha, resumeNotif)
	if resumeEvent.Type != "target_resumed" || resumeEvent.Reason != "credential scan done" {
		t.Fatalf("credential scan resumed event = %+v, want reason credential scan done", resumeEvent)
	}
	collect(f.Request(http.MethodGet, statusPath, nil, nil), http.StatusOK, "train.status")
	collect(f.Request(http.MethodGet, configPath, nil, nil), http.StatusOK, "train.config")
	collect(f.Request(http.MethodGet, eventsPath, nil, nil), http.StatusOK, "observe.changes")
	collect(f.Request(http.MethodGet, reportPath, nil, nil), http.StatusOK, "train.report")
	missingCaller := f.Request(http.MethodPost, pausePath, nil, map[string]any{
		"reason": "missing caller",
	})
	collect(missingCaller, http.StatusBadRequest, "train.pause without requested_by")
	wi436RequireProblemDocument(t, missingCaller, apperr.InvalidArgument)

	if requests := f.GitHub().Requests(); len(requests) == 0 {
		t.Fatal("service sent no requests to FakeGitHub during credential scan")
	}

	var bodies [][]byte
	for index, response := range responses {
		bodies = append(bodies, response.Body)
		if bytes.Contains(response.Body, []byte(sandbox.Token)) {
			t.Errorf("response[%d] (status %d) body contains sandbox token: %s", index, response.Status, response.Body)
		}
		for name, values := range response.Header {
			if strings.Contains(name, sandbox.Token) {
				t.Errorf("response[%d] header name contains sandbox token", index)
			}
			for _, value := range values {
				if strings.Contains(value, sandbox.Token) {
					t.Errorf("response[%d] header %s contains sandbox token", index, name)
				}
			}
		}
	}
	f.Stop()
	f.AssertNoCredentialLeak(bodies...)

	configData, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatalf("read config %s: %v", f.configPath, err)
	}
	if bytes.Contains(configData, []byte(sandbox.Token)) {
		t.Errorf("config %s contains sandbox token", f.configPath)
	}
	trainHostAssertTreeNoString(t, f.dir, sandbox.Token, nil)
	trainHostAssertTreeNoString(t, f.Repo(wi445Alpha).Path(), sandbox.Token, nil)
}
