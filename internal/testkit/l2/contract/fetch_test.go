package contract

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	fetchProject     = "example/app"
	fetchArchitect   = "architect-fetch"
	fetchEngineer    = "engineer-fetch"
	fetchDrainLimit  = 20 * time.Second
	fetchCancelLimit = time.Second
)

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// installGitFetchShim puts a git wrapper first in PATH that holds fetch while the stop marker exists, writes the arrived marker, and then runs the real git.
func installGitFetchShim(t *testing.T) (stopPath, arrivedPath string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("locating git: %v", err)
	}
	absGit, err := filepath.Abs(realGit)
	if err != nil {
		t.Fatalf("resolving git path %s: %v", realGit, err)
	}
	dir := t.TempDir()
	stopPath = filepath.Join(dir, "hold")
	arrivedPath = filepath.Join(dir, "arrived")
	script := `#!/bin/sh
for arg in "$@"; do
  case "$arg" in
    fetch)
      if [ -e ` + shellQuote(stopPath) + ` ]; then
        : > ` + shellQuote(arrivedPath) + `
        i=0
        while [ -e ` + shellQuote(stopPath) + ` ] && [ "$i" -lt 12000 ]; do
          sleep 0.02
          i=$((i + 1))
        done
      fi
      break
      ;;
  esac
done
exec ` + shellQuote(absGit) + ` "$@"
`
	shim := filepath.Join(dir, "git")
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatalf("writing git shim: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return stopPath, arrivedPath
}

type fetchCase struct {
	h           *testkit.Harness
	stopPath    string
	arrivedPath string
	architect   *testkit.FakeSession
	engineer    *testkit.FakeSession
	itemID      int64
	commit      string
	recordArgs  map[string]any
	beforeItem  showResponse
}

func newFetchCase(t *testing.T) *fetchCase {
	t.Helper()
	stopPath, arrivedPath := installGitFetchShim(t)
	h := testkit.NewHarness(t,
		testkit.WithRules(writeEmptyRules(t)),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = time.Hour
			c.Reconcile.Interval = time.Hour
			c.Drain = fetchDrainLimit
		}),
	)
	h.Start()
	h.Register(fetchProject)
	h.Settle()

	architect := h.Session(fetchProject, fetchArchitect)
	engineer := h.Session(fetchProject, fetchEngineer)
	created := createItems(t, architect, []map[string]any{
		{"kind": "unit", "title": "unit waiting for fetch"},
	})
	itemID := created.Items[0].ID
	h.Settle()

	repo := h.Repo(fetchProject)
	other := repo.Clone("remote-only-clone")
	commit := repo.Commit(other, map[string]string{"remote-only.txt": "remote only\n"})
	repo.Push(other, "main")
	if heads := repo.RemoteHeads(); heads["main"] != commit {
		t.Fatalf("remote main = %q, want %q", heads["main"], commit)
	}
	if _, err := repo.Git(repo.Path(), "cat-file", "-e", commit); err == nil {
		t.Fatalf("registered clone already contains remote commit %s", commit)
	}
	beforeItem := showItem(t, architect, itemID)
	h.Settle()

	if err := os.WriteFile(stopPath, []byte("hold"), 0o600); err != nil {
		t.Fatalf("writing stop marker: %v", err)
	}
	recordArgs := map[string]any{
		"items":  []string{strconv.FormatInt(itemID, 10)},
		"event":  "landed",
		"commit": commit,
	}
	return &fetchCase{
		h:           h,
		stopPath:    stopPath,
		arrivedPath: arrivedPath,
		architect:   architect,
		engineer:    engineer,
		itemID:      itemID,
		commit:      commit,
		recordArgs:  recordArgs,
		beforeItem:  beforeItem,
	}
}

func waitFetchArrived(t *testing.T, c *fetchCase) {
	t.Helper()
	c.h.WaitFor("ledger.record target fetch to reach the hold shim", func() bool {
		_, err := os.Stat(c.arrivedPath)
		return err == nil
	})
}

func waitCallResult(t *testing.T, h *testkit.Harness, results <-chan testkit.Result) testkit.Result {
	t.Helper()
	var result testkit.Result
	got := false
	h.WaitFor("the blocked ledger.record call to return", func() bool {
		if got {
			return true
		}
		select {
		case result = <-results:
			got = true
			return true
		default:
			return false
		}
	})
	return result
}

func newToolCallLines(t *testing.T, h *testkit.Harness, before int) []toolCallRecord {
	t.Helper()
	all := toolCalls(t, h)
	if len(all) < before {
		t.Fatalf("tool call log lines shrank from %d to %d", before, len(all))
	}
	return all[before:]
}

// releaseFetch removes the stop marker so held and later fetches run the real
// git again.
func releaseFetch(t *testing.T, c *fetchCase) {
	t.Helper()
	if err := os.Remove(c.stopPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("releasing stop marker: %v", err)
	}
}

func requireRecordedLanded(t *testing.T, s *testkit.FakeSession, c *fetchCase) {
	t.Helper()
	r := callOK(t, s, "ledger.record", c.recordArgs)
	var out recordResponse
	decodeStrict(t, r.Body, &out)
	if len(out.Records) != 1 {
		t.Fatalf("ledger.record returned %d records, want 1", len(out.Records))
	}
	record := out.Records[0]
	if record.Event != "landed" || record.Item.ID != c.itemID || record.Duplicate || record.EventID == 0 {
		t.Fatalf("ledger.record result = %+v, want new landed event for item %d", record, c.itemID)
	}
	after := showItem(t, s, c.itemID)
	if len(after.Events) != len(c.beforeItem.Events)+1 {
		t.Fatalf("item %d has %d events after recording, want %d", c.itemID, len(after.Events), len(c.beforeItem.Events)+1)
	}
	var landed *eventWire
	for i := range after.Events {
		event := &after.Events[i]
		if event.Event == "landed" && event.Commit == c.commit {
			landed = event
			break
		}
	}
	if landed == nil {
		t.Fatalf("item %d events after recording = %+v, want landed with commit %s", c.itemID, after.Events, c.commit)
	}
}

// TestRecordWaitingForFetch checks that a session exit or service stop during a
// held target fetch cancels the call without changing the ledger and allows recording after recovery.
func TestRecordWaitingForFetch(t *testing.T) {
	t.Run("session-exit", func(t *testing.T) {
		c := newFetchCase(t)
		beforeLog := len(toolCalls(t, c.h))
		results := make(chan testkit.Result, 1)
		go func() {
			results <- c.engineer.Call("ledger.record", c.recordArgs)
		}()
		waitFetchArrived(t, c)

		cancelStart := time.Now()
		c.engineer.Exit()
		c.h.WaitFor("tool call log line with canceled for the exited session", func() bool {
			lines := newToolCallLines(t, c.h, beforeLog)
			return len(lines) > 0 && lines[0].Canceled != nil && *lines[0].Canceled
		})
		logElapsed := time.Since(cancelStart)
		if logElapsed >= fetchCancelLimit {
			t.Fatalf("session exit canceled log line took %s after Exit, want less than %s", logElapsed, fetchCancelLimit)
		}
		lines := newToolCallLines(t, c.h, beforeLog)
		if len(lines) != 1 {
			t.Fatalf("session exit wrote %d tool call log lines, want 1: %+v", len(lines), lines)
		}
		canceled := true
		requireToolLog(t, lines[0], toolCallRecord{
			Session: fetchEngineer, Project: fetchProject, Tool: "ledger.record",
			Status: 500, Code: "internal", Canceled: &canceled,
		})

		callResult := waitCallResult(t, c.h, results)
		callElapsed := time.Since(cancelStart)
		if callElapsed >= fetchCancelLimit {
			t.Fatalf("session exit call result took %s after Exit, want less than %s", callElapsed, fetchCancelLimit)
		}
		if callResult.Err == nil {
			t.Fatalf("exited ledger.record returned success/status %d, want a canceled call error", callResult.Status)
		}

		if afterItem := showItem(t, c.architect, c.itemID); !showEquals(c.beforeItem, afterItem) {
			t.Fatalf("ledger item before and after session exit differ:\nbefore=%+v\nafter=%+v", c.beforeItem, afterItem)
		}

		releaseFetch(t, c)
		c.h.Settle()
		recovered := c.h.Session(fetchProject, fetchEngineer)
		requireRecordedLanded(t, recovered, c)
		c.h.Settle()
	})

	t.Run("service-stop", func(t *testing.T) {
		c := newFetchCase(t)
		beforeLog := len(toolCalls(t, c.h))
		results := make(chan testkit.Result, 1)
		go func() {
			results <- c.engineer.Call("ledger.record", c.recordArgs)
		}()
		waitFetchArrived(t, c)

		start := time.Now()
		c.h.Stop()
		elapsed := time.Since(start)
		if elapsed >= fetchDrainLimit/4 {
			t.Fatalf("stopping the service took %s, want far less than the %s drain limit", elapsed, fetchDrainLimit)
		}

		callResult := waitCallResult(t, c.h, results)
		problem := requireProblem(t, "ledger.record", callResult, 503, "stopping")
		requireDetailContains(t, problem, "stopping")

		lines := newToolCallLines(t, c.h, beforeLog)
		if len(lines) != 1 {
			t.Fatalf("service stop wrote %d tool call log lines, want 1: %+v", len(lines), lines)
		}
		requireToolLog(t, lines[0], toolCallRecord{
			Session: fetchEngineer, Project: fetchProject, Tool: "ledger.record",
			Status: 503, Code: "stopping",
		})

		releaseFetch(t, c)
		c.h.Restart()
		c.h.Settle()
		if afterItem := showItem(t, c.architect, c.itemID); !showEquals(c.beforeItem, afterItem) {
			t.Fatalf("ledger item before recording and after restart differ:\nbefore=%+v\nafter=%+v", c.beforeItem, afterItem)
		}

		requireRecordedLanded(t, c.engineer, c)
		c.h.Settle()
	})
}
