package faults

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestReadOnlyUnitLifecycle covers REQ-operations-005: while a unit goes from
// creation through landing and cleanup, the service only sends GET requests to
// GitHub, leaves the user's clone unchanged (checked by the sandbox including
// uncommitted files, staged content and another worktree), and never writes
// sandbox.Token into logs, the database or recorded requests.
func TestReadOnlyUnitLifecycle(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
		c.Reconcile.Grace = time.Hour
	}))
	h.Start()
	repo := h.Repo(projectName)
	h.Register(projectName)
	h.Settle()
	owner := fastSession(t, h, projectName, ownerA)
	assignee := fastSession(t, h, projectName, engineer)
	taskID := createItemREST(t, h, owner, projectName, map[string]any{"kind": "task", "title": "Read-only task"})
	unit := scene.NewUnit(t, h, projectName, owner, assignee, scene.Options{
		Title:  "Read-only unit",
		Parent: taskID,
		Until:  ledger.EventApproved,
	})
	h.Settle()

	otherWorktree := repo.Worktree(repo.Path(), "feature/other-worktree")
	otherHead, err := repo.Git(otherWorktree, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("reading the other worktree head: %v", err)
	}
	dirtyPath := filepath.Join(repo.Path(), "uncommitted.txt")
	stagedPath := filepath.Join(repo.Path(), "staged.txt")
	repo.Edit(repo.Path(), func() {
		if writeErr := os.WriteFile(dirtyPath, []byte("keep dirty\n"), 0o600); writeErr != nil {
			t.Fatalf("writing uncommitted file: %v", writeErr)
		}
		if writeErr := os.WriteFile(stagedPath, []byte("keep staged\n"), 0o600); writeErr != nil {
			t.Fatalf("writing staged file: %v", writeErr)
		}
	})
	if _, addErr := repo.Git(repo.Path(), "add", "staged.txt"); addErr != nil {
		t.Fatalf("staging file: %v", addErr)
	}

	unit.To(ledger.EventBoarded)
	unit.To(ledger.EventLanded)
	h.Settle()

	if data, readErr := os.ReadFile(dirtyPath); readErr != nil || string(data) != "keep dirty\n" {
		t.Fatalf("uncommitted file after lifecycle = %q, err=%v", data, readErr)
	}
	if data, readErr := os.ReadFile(stagedPath); readErr != nil || string(data) != "keep staged\n" {
		t.Fatalf("staged file after lifecycle = %q, err=%v", data, readErr)
	}
	if got, headErr := repo.Git(otherWorktree, "rev-parse", "HEAD"); headErr != nil || got != otherHead {
		t.Fatalf("other worktree head = %q, err=%v, want %s", got, headErr, otherHead)
	}
	if status, statusErr := repo.Git(repo.Path(), "status", "--porcelain"); statusErr != nil {
		t.Fatalf("reading clone status: %v", statusErr)
	} else if !bytes.Contains([]byte(status), []byte("A  staged.txt")) {
		t.Fatalf("staged content missing from clone status: %q", status)
	}

	requests := h.GitHub().Requests()
	if len(requests) == 0 {
		t.Fatalf("FakeGitHub recorded no service requests")
	}
	for i, req := range requests {
		if req.Method != "GET" {
			t.Fatalf("request %d method = %q, want GET: %+v", i, req.Method, req)
		}
		raw, marshalErr := json.Marshal(req)
		if marshalErr != nil {
			t.Fatalf("encoding request %d: %v", i, marshalErr)
		}
		if bytes.Contains(raw, []byte(sandbox.Token)) {
			t.Fatalf("request %d contains sandbox.Token: %s", i, raw)
		}
	}

	dbDump := dbtest.Dump(t, h.DB())
	if bytes.Contains([]byte(dbDump), []byte(sandbox.Token)) {
		t.Fatalf("database dump contains sandbox.Token")
	}

	h.Stop()
	logPath := filepath.Join(h.DataDir(), "logs", "devflow.log")
	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("reading service log %s: %v", logPath, err)
	}
	if len(bytes.TrimSpace(logData)) == 0 {
		t.Fatalf("service log %s is empty", logPath)
	}
	if bytes.Contains(logData, []byte(sandbox.Token)) {
		t.Fatalf("service log contains sandbox.Token")
	}
	for _, name := range []string{"state.db", "state.db-wal", "state.db-shm"} {
		data, readErr := os.ReadFile(filepath.Join(h.DataDir(), name))
		if readErr != nil {
			if os.IsNotExist(readErr) {
				continue
			}
			t.Fatalf("reading %s: %v", name, readErr)
		}
		if bytes.Contains(data, []byte(sandbox.Token)) {
			t.Fatalf("%s contains sandbox.Token", name)
		}
	}
}
