package session

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	sessionpkg "github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	project = "example/app"
	other   = "example/web"
)

// TestSessionContract checks the session requirements that share the
// registered projects; each subtest uses its own names, keys, titles and
// branches and does not depend on order.
func TestSessionContract(t *testing.T) {
	h := startSessionHarness(t, project, other)
	appDir := repoDir(h, project)
	webDir := repoDir(h, other)

	t.Run("REQ-session-014", func(t *testing.T) {
		app := h.Connect("app-key-014")
		registerGood(t, app, "engineer-app-014", project, appDir, false)
		web := h.Connect("web-key-014")
		registerGood(t, web, "engineer-web-014", other, webDir, false)
		appUnit := createUnit(t, app, "app unit 014")
		webUnit := createUnit(t, web, "web unit 014")

		show := showProject(t, app)
		if show.Project != project {
			t.Fatalf("ledger.show project = %q, want %q", show.Project, project)
		}
		if !hasItem(show.Items, appUnit) || hasItem(show.Items, webUnit) {
			t.Fatalf("ledger.show items = %+v, want item %d and not %d", show.Items, appUnit, webUnit)
		}
	})

	t.Run("REQ-session-001", func(t *testing.T) {
		architect := h.Connect("arch-key-001")
		registerGood(t, architect, "architect-001", project, appDir, false)
		engineer1 := h.Connect("engineer-1-key-001")
		registerGood(t, engineer1, "engineer-1-001", project, appDir, false)
		engineer2 := h.Connect("engineer-2-key-001")
		registerGood(t, engineer2, "engineer-2-001", project, appDir, false)

		created := createItems(t, architect, []map[string]any{
			{"kind": "unit", "title": "unit for engineer-1-001"},
			{"kind": "unit", "title": "unit for engineer-2-001"},
		})
		unit1, unit2 := created.Items[0].ID, created.Items[1].ID
		recordEvents(t, engineer1, "started", []int64{unit1}, nil)
		recordEvents(t, engineer2, "started", []int64{unit2}, nil)

		started1 := eventsBy(showItem(t, engineer1, unit1).Events, "started")
		if len(started1) != 1 || started1[0].By != "engineer-1-001" {
			t.Fatalf("unit %d started events = %+v, want one by engineer-1-001", unit1, started1)
		}
		started2 := eventsBy(showItem(t, engineer2, unit2).Events, "started")
		if len(started2) != 1 || started2[0].By != "engineer-2-001" {
			t.Fatalf("unit %d started events = %+v, want one by engineer-2-001", unit2, started2)
		}
	})

	t.Run("REQ-session-004", func(t *testing.T) {
		fresh := h.Connect("fresh-key-004")
		problem := callProblem(t, fresh, "ledger.show", nil, 401, "not-registered")
		requireDetailContains(t, problem, "register first")

		registerGood(t, fresh, "engineer-1-004", project, appDir, false)
		show := showProject(t, fresh)
		if show.Project != project {
			t.Fatalf("ledger.show project = %q, want %q", show.Project, project)
		}
	})

	t.Run("REQ-session-005", func(t *testing.T) {
		architect := h.Connect("arch-key-005")
		registerGood(t, architect, "architect-005", project, appDir, false)
		engineer1 := h.Connect("engineer-1-key-005")
		registerGood(t, engineer1, "engineer-1-005", project, appDir, false)

		trigger := createItems(t, architect, []map[string]any{
			{"kind": "unit", "title": "trigger 005", "issue": 500},
		}).Items[0].ID
		waiting := createItems(t, engineer1, []map[string]any{
			{
				"kind":  "unit",
				"title": "waiting unit 005",
				"depends_on": []map[string]any{{
					"on": "#500", "until": "approved", "blocks": "start", "reason": "need approval",
				}},
			},
		}).Items[0].ID
		dispatchUnits(t, architect, []int64{waiting}, "engineer-1-005")

		engineer1.Exit()
		recordEvents(t, architect, "approved", []int64{trigger}, nil)
		h.Settle()

		recovered := h.Connect("engineer-1-new-key-005")
		registerGood(t, recovered, "engineer-1-005", project, appDir, true)

		show := showItem(t, recovered, waiting)
		if show.Item.Title != "waiting unit 005" {
			t.Fatalf("recovered item title = %q, want waiting unit 005", show.Item.Title)
		}
		requireOwnerAssignee(t, show.Item, "engineer-1-005", "engineer-1-005")

		page := listNotices(t, recovered, nil)
		if len(page.Notifications) != 1 {
			t.Fatalf("recovered session got %d notifications, want 1", len(page.Notifications))
		}
		notice := page.Notifications[0]
		if notice.Event != "dependency-met" || notice.Item == nil || notice.Item.ID != waiting {
			t.Fatalf("recovered notification = %+v, want dependency-met for item %d", notice, waiting)
		}
		if len(notice.Recipients) != 1 || notice.Recipients[0] != "engineer-1-005" {
			t.Fatalf("recovered notification recipients = %v, want [engineer-1-005]", notice.Recipients)
		}
	})

	t.Run("REQ-session-006-007", func(t *testing.T) {
		first := h.Connect("old-key-006")
		registerGood(t, first, "engineer-1-006", project, appDir, false)

		t0 := h.Clock().Now()
		_ = listNotices(t, first, nil)
		h.Settle()
		h.Clock().Advance(10 * time.Minute)

		second := h.Connect("new-key-006")
		problem := callProblem(t, second, "session.register",
			registerArgs("engineer-1-006", project, appDir, false), 409, "name-in-use")
		requireDetailContains(t, problem, "engineer-1-006", localRFC3339(t0), "takeover")
		row := requireSession(t, h, "engineer-1-006", 0)

		_ = listNotices(t, first, nil)
		h.Settle()
		h.Clock().Advance(31 * time.Minute)

		registerGood(t, second, "engineer-1-006", project, appDir, false)
		requireSession(t, h, "engineer-1-006", row.ID)

		problem = callProblem(t, first, "notify.events", nil, 410, "taken-over")
		requireDetailContains(t, problem, "engineer-1-006", "registered by another session")
	})

	t.Run("REQ-session-008", func(t *testing.T) {
		engineer1 := h.Connect("engineer-1-key-008")
		registerGood(t, engineer1, "engineer-1-008", project, appDir, false)
		unit := createUnit(t, engineer1, "unit one 008")
		row := requireSession(t, h, "engineer-1-008", 0)

		problem := callProblem(t, engineer1, "session.register",
			registerArgs("engineer-3-008", project, appDir, false), 409, "already-registered")
		requireDetailContains(t, problem, "engineer-1-008", "session.rename")
		requireSession(t, h, "engineer-1-008", row.ID)
		requireNoSession(t, h, "engineer-3-008")

		show := showItem(t, engineer1, unit)
		requireOwnerAssignee(t, show.Item, "engineer-1-008", "")
	})

	t.Run("REQ-session-009", func(t *testing.T) {
		engineer1 := h.Connect("engineer-1-key-009")
		registerGood(t, engineer1, "engineer-1-009", project, appDir, false)
		unit := createUnit(t, engineer1, "unit one 009")
		recordEvents(t, engineer1, "started", []int64{unit}, nil)

		renameGood(t, engineer1, map[string]any{"to": "engineer-9-009"}, "engineer-9-009", project, appDir)

		show := showItem(t, engineer1, unit)
		requireOwnerAssignee(t, show.Item, "engineer-9-009", "")
		if len(show.Events) < 2 {
			t.Fatalf("item %d has %d events, want created and started", unit, len(show.Events))
		}
		for _, event := range show.Events {
			if event.By != "engineer-9-009" {
				t.Fatalf("event %d by = %q, want engineer-9-009", event.ID, event.By)
			}
		}
	})

	t.Run("REQ-session-010", func(t *testing.T) {
		engineer1 := h.Connect("engineer-1-key-010")
		registerGood(t, engineer1, "engineer-1-010", project, appDir, false)
		row1 := requireSession(t, h, "engineer-1-010", 0)
		engineer2 := h.Connect("engineer-2-key-010")
		registerGood(t, engineer2, "engineer-2-010", project, appDir, false)
		row2 := requireSession(t, h, "engineer-2-010", 0)

		problem := callProblem(t, engineer1, "session.rename",
			map[string]any{"to": "engineer-2-010"}, 409, "name-in-use")
		requireDetailContains(t, problem, "engineer-2-010", "already has a record")
		requireSession(t, h, "engineer-1-010", row1.ID)
		requireSession(t, h, "engineer-2-010", row2.ID)
	})

	t.Run("REQ-session-011", func(t *testing.T) {
		engineer1 := h.Connect("engineer-1-key-011")
		registerGood(t, engineer1, "engineer-1-011", project, appDir, false)
		unit := createUnit(t, engineer1, "recover me 011")
		dispatchUnits(t, engineer1, []int64{unit}, "engineer-1-011")
		original := requireSession(t, h, "engineer-1-011", 0)

		engineer1.Exit()
		recovered := h.Connect("engineer-9-key-011")
		renameGood(t, recovered, map[string]any{
			"to":        "engineer-9-011",
			"from":      "engineer-1-011",
			"takeover":  true,
			"directory": appDir,
			"project":   project,
		}, "engineer-9-011", project, appDir)

		requireSession(t, h, "engineer-9-011", original.ID)
		requireNoSession(t, h, "engineer-1-011")
		show := showItem(t, recovered, unit)
		requireOwnerAssignee(t, show.Item, "engineer-9-011", "engineer-9-011")
		requireItemAssigneeID(t, h, unit, original.ID)

		old := h.Connect("engineer-1-key-011")
		problem := callProblem(t, old, "ledger.show", nil, 410, "taken-over")
		requireDetailContains(t, problem, "engineer-9-011", "registered by another session")
	})

	t.Run("REQ-session-019", func(t *testing.T) {
		session := h.Connect("mismatch-key-019")
		problem := callProblem(t, session, "session.register",
			registerArgs("engineer-1-019", other, appDir, false), 409, "project-mismatch")
		requireDetailContains(t, problem, project)
		requireNoSession(t, h, "engineer-1-019")

		registerGood(t, session, "engineer-1-019", project, appDir, false)
	})

	t.Run("REQ-session-020", func(t *testing.T) {
		first := h.Connect("app-key-020")
		registerGood(t, first, "engineer-1-020", project, appDir, false)
		original := requireSession(t, h, "engineer-1-020", 0)
		unit := createUnit(t, first, "kept unit 020")
		first.Exit()

		web := h.Connect("web-key-020")
		problem := callProblem(t, web, "session.register",
			registerArgs("engineer-1-020", other, webDir, false), 409, "project-mismatch")
		requireDetailContains(t, problem, project)
		requireSession(t, h, "engineer-1-020", original.ID)
		requireSessionProject(t, h, "engineer-1-020", project)

		back := h.Connect("app-key-2-020")
		registerGood(t, back, "engineer-1-020", project, appDir, true)
		requireSession(t, h, "engineer-1-020", original.ID)
		requireSessionProject(t, h, "engineer-1-020", project)
		show := showItem(t, back, unit)
		if show.Item.Title != "kept unit 020" {
			t.Fatalf("restored item title = %q, want kept unit 020", show.Item.Title)
		}
		requireOwnerAssignee(t, show.Item, "engineer-1-020", "")
	})

	t.Run("REQ-session-021", func(t *testing.T) {
		old := h.Connect("old-key-021")
		registerGood(t, old, "engineer-1-021", project, appDir, false)
		unit := createUnit(t, old, "kept unit 021")
		row := requireSession(t, h, "engineer-1-021", 0)
		old.Exit()

		noTakeover := h.Connect("no-takeover-key-021")
		problem := callProblem(t, noTakeover, "session.register",
			registerArgs("engineer-1-021", project, appDir, false), 409, "name-in-use")
		requireDetailContains(t, problem, "engineer-1-021", "takeover")
		requireSession(t, h, "engineer-1-021", row.ID)

		takeover := h.Connect("takeover-key-021")
		registerGood(t, takeover, "engineer-1-021", project, appDir, true)
		show := showItem(t, takeover, unit)
		if show.Item.Title != "kept unit 021" {
			t.Fatalf("taken-over item title = %q, want kept unit 021", show.Item.Title)
		}
		requireOwnerAssignee(t, show.Item, "engineer-1-021", "")

		displaced := h.Connect("old-key-021")
		problem = callProblem(t, displaced, "ledger.show", nil, 410, "taken-over")
		requireDetailContains(t, problem, "engineer-1-021", "registered by another session")
	})

	t.Run("REQ-operations-012", func(t *testing.T) {
		repo := h.Repo(project)
		second := repo.Clone("second-clone-012")
		const branch = "clone-012-branch"
		if _, err := repo.Git(second, "checkout", "-q", "-b", branch); err != nil {
			t.Fatalf("creating branch %q in second clone: %v", branch, err)
		}
		commit := repo.Commit(second, map[string]string{"clone-012.txt": "from second clone\n"})

		session := h.Connect("second-clone-key-012")
		registerGood(t, session, "engineer-clone-012", project, second, false)
		show := showProject(t, session)
		if show.Project != project {
			t.Fatalf("ledger.show project = %q, want %q", show.Project, project)
		}

		requireCloneBranch(t, h, project, branch, second, commit)
	})

	t.Run("restart-without-online", func(t *testing.T) {
		old := h.Connect("old-key-restart")
		registerGood(t, old, "engineer-1-restart", project, appDir, false)
		row := requireSession(t, h, "engineer-1-restart", 0)

		h.Settle()
		h.Restart()
		h.Settle()

		replacement := h.Connect("new-key-restart")
		registerGood(t, replacement, "engineer-1-restart", project, appDir, false)
		requireSession(t, h, "engineer-1-restart", row.ID)

		problem := callProblem(t, old, "ledger.show", nil, 410, "taken-over")
		requireDetailContains(t, problem, "engineer-1-restart", "registered by another session")
	})
}

// TestSessionPeersContract checks the peers address write rules and the
// optional peers_topic response through MCP.
func TestSessionPeersContract(t *testing.T) {
	h := startSessionHarness(t, project, other)
	appDir := repoDir(h, project)

	t.Run("report-and-read", func(t *testing.T) {
		s := h.Connect("peers-report-key")
		registerPeersGood(t, s, "engineer-peers-report", project, appDir, false, "opaque address 1")
		requirePeersAddress(t, h, "engineer-peers-report", "opaque address 1")
	})

	t.Run("same-identity-reregister", func(t *testing.T) {
		s := h.Connect("peers-reregister-key")
		registerPeersGood(t, s, "engineer-peers-reregister", project, appDir, false, "opaque-address-keep")
		registerPeersGood(t, s, "engineer-peers-reregister", project, appDir, false, "")
		requirePeersAddress(t, h, "engineer-peers-reregister", "opaque-address-keep")

		registerPeersGood(t, s, "engineer-peers-reregister", project, appDir, false, "opaque-address-overwrite")
		requirePeersAddress(t, h, "engineer-peers-reregister", "opaque-address-overwrite")
	})

	t.Run("fresh-identity-recovery-and-takeover", func(t *testing.T) {
		old := h.Connect("peers-recovery-clear-old")
		registerPeersGood(t, old, "engineer-peers-recovery-clear", project, appDir, false, "old-recovery-clear")
		old.Exit()
		h.Clock().Advance(31 * time.Minute)
		recovered := h.Connect("peers-recovery-clear-new")
		registerPeersGood(t, recovered, "engineer-peers-recovery-clear", project, appDir, false, "")
		requirePeersAddress(t, h, "engineer-peers-recovery-clear", "")

		old = h.Connect("peers-recovery-overwrite-old")
		registerPeersGood(t, old, "engineer-peers-recovery-overwrite", project, appDir, false, "old-recovery-overwrite")
		old.Exit()
		h.Clock().Advance(31 * time.Minute)
		recovered = h.Connect("peers-recovery-overwrite-new")
		registerPeersGood(t, recovered, "engineer-peers-recovery-overwrite", project, appDir, false, "new-recovery-overwrite")
		requirePeersAddress(t, h, "engineer-peers-recovery-overwrite", "new-recovery-overwrite")

		old = h.Connect("peers-takeover-clear-old")
		registerPeersGood(t, old, "engineer-peers-takeover-clear", project, appDir, false, "old-takeover-clear")
		takeover := h.Connect("peers-takeover-clear-new")
		registerPeersGood(t, takeover, "engineer-peers-takeover-clear", project, appDir, true, "")
		requirePeersAddress(t, h, "engineer-peers-takeover-clear", "")

		old = h.Connect("peers-takeover-overwrite-old")
		registerPeersGood(t, old, "engineer-peers-takeover-overwrite", project, appDir, false, "old-takeover-overwrite")
		takeover = h.Connect("peers-takeover-overwrite-new")
		registerPeersGood(t, takeover, "engineer-peers-takeover-overwrite", project, appDir, true, "new-takeover-overwrite")
		requirePeersAddress(t, h, "engineer-peers-takeover-overwrite", "new-takeover-overwrite")
	})

	t.Run("rename", func(t *testing.T) {
		s := h.Connect("peers-rename-key")
		registerPeersGood(t, s, "engineer-peers-rename", project, appDir, false, "rename-address-a")
		renamePeersGood(t, s, map[string]any{"to": "engineer-peers-rename-2"}, "engineer-peers-rename-2", project, appDir)
		requirePeersAddress(t, h, "engineer-peers-rename-2", "rename-address-a")

		renamePeersGood(t, s, map[string]any{"to": "engineer-peers-rename-2"}, "engineer-peers-rename-2", project, appDir)
		requirePeersAddress(t, h, "engineer-peers-rename-2", "rename-address-a")

		renamePeersGood(t, s, map[string]any{
			"to": "engineer-peers-rename-2", "peers_address": "rename-address-b",
		}, "engineer-peers-rename-2", project, appDir)
		requirePeersAddress(t, h, "engineer-peers-rename-2", "rename-address-b")

		renamePeersGood(t, s, map[string]any{
			"to": "engineer-peers-rename-3", "peers_address": "rename-address-c",
		}, "engineer-peers-rename-3", project, appDir)
		requirePeersAddress(t, h, "engineer-peers-rename-3", "rename-address-c")

		renamePeersGood(t, s, map[string]any{"to": "engineer-peers-rename-4"}, "engineer-peers-rename-4", project, appDir)
		requirePeersAddress(t, h, "engineer-peers-rename-4", "rename-address-c")

		old := h.Connect("peers-rename-from-clear-old")
		registerPeersGood(t, old, "engineer-peers-rename-from-clear", project, appDir, false, "from-old-clear")
		old.Exit()
		recovered := h.Connect("peers-rename-from-clear-new")
		renamePeersGood(t, recovered, map[string]any{
			"to":        "engineer-peers-rename-from-clear-2",
			"from":      "engineer-peers-rename-from-clear",
			"takeover":  true,
			"directory": appDir,
			"project":   project,
		}, "engineer-peers-rename-from-clear-2", project, appDir)
		requirePeersAddress(t, h, "engineer-peers-rename-from-clear-2", "")

		old = h.Connect("peers-rename-from-overwrite-old")
		registerPeersGood(t, old, "engineer-peers-rename-from-overwrite", project, appDir, false, "from-old-overwrite")
		old.Exit()
		recovered = h.Connect("peers-rename-from-overwrite-new")
		renamePeersGood(t, recovered, map[string]any{
			"to":            "engineer-peers-rename-from-overwrite-2",
			"from":          "engineer-peers-rename-from-overwrite",
			"takeover":      true,
			"directory":     appDir,
			"project":       project,
			"peers_address": "from-new-overwrite",
		}, "engineer-peers-rename-from-overwrite-2", project, appDir)
		requirePeersAddress(t, h, "engineer-peers-rename-from-overwrite-2", "from-new-overwrite")
	})

	t.Run("invalid-peers-address", func(t *testing.T) {
		s := h.Connect("peers-invalid-key")
		controlValue := "SECRET-PEERS-CONTROL\nVALUE"
		problem := callProblem(t, s, "session.register", map[string]any{
			"name":          "engineer-peers-invalid",
			"project":       project,
			"directory":     appDir,
			"peers_address": controlValue,
		}, 400, "invalid-argument")
		if strings.Contains(problem.Detail, "SECRET-PEERS-CONTROL") {
			t.Fatalf("problem detail %q echoed the invalid peers_address", problem.Detail)
		}
		requireNoSession(t, h, "engineer-peers-invalid")

		longValue := "SECRET-PEERS-LONG-" + strings.Repeat("x", 1024)
		problem = callProblem(t, s, "session.register", map[string]any{
			"name":          "engineer-peers-invalid-long",
			"project":       project,
			"directory":     appDir,
			"peers_address": longValue,
		}, 400, "invalid-argument")
		if strings.Contains(problem.Detail, "SECRET-PEERS-LONG") {
			t.Fatalf("problem detail %q echoed the long invalid peers_address", problem.Detail)
		}
		requireNoSession(t, h, "engineer-peers-invalid-long")

		registerPeersGood(t, s, "engineer-peers-invalid-existing", project, appDir, false, "kept-address")
		problem = callProblem(t, s, "session.rename", map[string]any{
			"to":            "engineer-peers-invalid-existing-2",
			"peers_address": controlValue,
		}, 400, "invalid-argument")
		if strings.Contains(problem.Detail, "SECRET-PEERS-CONTROL") {
			t.Fatalf("problem detail %q echoed the invalid peers_address on rename", problem.Detail)
		}
		requirePeersAddress(t, h, "engineer-peers-invalid-existing", "kept-address")
		requireNoSession(t, h, "engineer-peers-invalid-existing-2")
	})

	t.Run("peers-not-assembled", func(t *testing.T) {
		s := h.Connect("peers-absent-key")
		out, r := callSessionOK(t, s, "session.register", map[string]any{
			"name":          "engineer-peers-absent",
			"project":       project,
			"directory":     appDir,
			"peers_address": "absent-address",
		})
		requireNoPeersTopic(t, r, out)
		if out.Name != "engineer-peers-absent" {
			t.Fatalf("session.register name = %q, want engineer-peers-absent", out.Name)
		}

		out, r = callSessionOK(t, s, "session.rename", map[string]any{
			"to":            "engineer-peers-absent-2",
			"peers_address": "absent-address-2",
		})
		requireNoPeersTopic(t, r, out)
		if out.Name != "engineer-peers-absent-2" {
			t.Fatalf("session.rename name = %q, want engineer-peers-absent-2", out.Name)
		}
		requirePeersAddress(t, h, "engineer-peers-absent-2", "absent-address-2")
	})
}

func TestNoticeListWireResetDecoding(t *testing.T) {
	var out noticeListWire
	decodeStrict(t, []byte(`{"notifications":[],"reset":true,"wake":false}`), &out)
	if out.Reset == nil || !*out.Reset {
		t.Fatalf("decoded reset = %v, want true", out.Reset)
	}
	if len(out.Notifications) != 0 || out.Wake {
		t.Fatalf("decoded response = %+v, want an empty non-waking list", out)
	}
}

// TestSessionShowPendingItems checks strict ledger.show decoding of pending items with and without an owning item.
func TestSessionShowPendingItems(t *testing.T) {
	h := startSessionHarness(t, project)
	architect := h.Connect("pending-key")
	registerGood(t, architect, "architect-pending", project, repoDir(h, project), false)
	itemID := createUnit(t, architect, "unit with pending")

	r := callOK(t, architect, "ledger.raise", map[string]any{
		"item":           strconv.FormatInt(itemID, 10),
		"kind":           "decision",
		"question":       "Which path for the pending unit?",
		"context":        "Two options",
		"options":        []string{"one", "two"},
		"recommendation": "one",
	})
	var attached struct {
		ID int64 `json:"id"`
	}
	decodeStrict(t, r.Body, &attached)
	if attached.ID == 0 {
		t.Fatal("ledger.raise for item returned zero ID")
	}

	r = callOK(t, architect, "ledger.raise", map[string]any{
		"kind":     "blocker",
		"question": "Which key should the project use?",
		"context":  "Pending belongs to the project only",
	})
	var projectOnly struct {
		ID int64 `json:"id"`
	}
	decodeStrict(t, r.Body, &projectOnly)
	if projectOnly.ID == 0 {
		t.Fatal("ledger.raise for project returned zero ID")
	}

	show := showProject(t, architect)
	if len(show.Pendings) != 2 {
		t.Fatalf("ledger.show pendings = %+v, want 2", show.Pendings)
	}
	byID := map[int64]pendingWire{}
	for _, pending := range show.Pendings {
		byID[pending.ID] = pending
	}
	pending, ok := byID[attached.ID]
	if !ok {
		t.Fatalf("ledger.show pendings = %+v, want pending %d", show.Pendings, attached.ID)
	}
	if pending.Item == nil || pending.Item.ID != itemID ||
		pending.Item.Kind != "unit" || pending.Item.Title != "unit with pending" ||
		pending.Item.Status != "Created" || pending.Item.Issue != nil {
		t.Fatalf("ledger.show pending item = %+v, want item %d", pending.Item, itemID)
	}
	if pending.Kind != "decision" || pending.Question != "Which path for the pending unit?" ||
		pending.Context != "Two options" || len(pending.Options) != 2 ||
		pending.Options[0] != "one" || pending.Options[1] != "two" ||
		pending.Recommendation != "one" || pending.By != "architect-pending" ||
		pending.Resolution != nil || pending.ResolvedBy != nil || pending.ResolvedAt != nil {
		t.Fatalf("ledger.show pending = %+v, want decision raised by architect-pending", pending)
	}
	projectPending, ok := byID[projectOnly.ID]
	if !ok {
		t.Fatalf("ledger.show pendings = %+v, want pending %d", show.Pendings, projectOnly.ID)
	}
	if projectPending.Item != nil || projectPending.Kind != "blocker" {
		t.Fatalf("ledger.show project pending = %+v, want blocker without item", projectPending)
	}

	itemShow := showItem(t, architect, itemID)
	if len(itemShow.Pendings) != 1 || itemShow.Pendings[0].ID != attached.ID ||
		itemShow.Pendings[0].Item == nil || itemShow.Pendings[0].Item.ID != itemID {
		t.Fatalf("ledger.show item pendings = %+v, want pending %d attached to item %d", itemShow.Pendings, attached.ID, itemID)
	}
}

func hasItem(items []listItemWire, id int64) bool {
	for _, item := range items {
		if item.ID == id {
			return true
		}
	}
	return false
}

func callSessionOK(t *testing.T, s *testkit.FakeSession, tool string, args any) (sessionResponse, testkit.Result) {
	t.Helper()
	r := callOK(t, s, tool, args)
	var out sessionResponse
	decodeStrict(t, r.Body, &out)
	return out, r
}

func requireNoPeersTopic(t *testing.T, r testkit.Result, out sessionResponse) {
	t.Helper()
	if out.PeersTopic != nil {
		t.Fatalf("response %s has peers_topic %q, want omitted", r.Body, *out.PeersTopic)
	}
	if strings.Contains(string(r.Body), "peers_topic") {
		t.Fatalf("response %s contains peers_topic, want omitted", r.Body)
	}
}

func registerPeersGood(t *testing.T, s *testkit.FakeSession, name, project, directory string, takeover bool, peersAddress string) sessionResponse {
	t.Helper()
	args := registerArgs(name, project, directory, takeover)
	if peersAddress != "" {
		args["peers_address"] = peersAddress
	}
	out, r := callSessionOK(t, s, "session.register", args)
	requireNoPeersTopic(t, r, out)
	if out.Name != name {
		t.Fatalf("session.register name = %q, want %q", out.Name, name)
	}
	if out.Project == nil || *out.Project != project {
		t.Fatalf("session.register project = %v, want %q", out.Project, project)
	}
	if out.Directory == nil || *out.Directory != directory {
		t.Fatalf("session.register directory = %v, want %q", out.Directory, directory)
	}
	return out
}

func renamePeersGood(t *testing.T, s *testkit.FakeSession, args map[string]any, wantName, wantProject, wantDirectory string) sessionResponse {
	t.Helper()
	out, r := callSessionOK(t, s, "session.rename", args)
	requireNoPeersTopic(t, r, out)
	if out.Name != wantName {
		t.Fatalf("session.rename name = %q, want %q", out.Name, wantName)
	}
	if out.Project == nil || *out.Project != wantProject {
		t.Fatalf("session.rename project = %v, want %q", out.Project, wantProject)
	}
	if out.Directory == nil || *out.Directory != wantDirectory {
		t.Fatalf("session.rename directory = %v, want %q", out.Directory, wantDirectory)
	}
	return out
}

func requirePeersAddress(t *testing.T, h *testkit.Harness, name, want string) sessionpkg.Session {
	t.Helper()
	row := requireSession(t, h, name, 0)
	if row.PeersAddress != want {
		t.Fatalf("session %q peers address = %q, want %q", name, row.PeersAddress, want)
	}
	service := testkit.Resolve[sessionpkg.Service](h)
	db := testkit.Resolve[speeddb.Database](h).DB()
	var (
		got string
		all map[sessionpkg.SessionID]string
	)
	err := dbtx.Read(context.Background(), db, func(tx *gorm.DB) error {
		var getErr error
		got, getErr = service.PeersAddress(tx, row.ID)
		if getErr != nil {
			return getErr
		}
		all, getErr = service.PeersAddresses(tx)
		return getErr
	})
	if err != nil {
		t.Fatalf("reading peers address of session %q: %v", name, err)
	}
	if got != want {
		t.Fatalf("service.PeersAddress(%q) = %q, want %q", name, got, want)
	}
	if want == "" {
		if stored, ok := all[row.ID]; ok {
			t.Fatalf("service.PeersAddresses() has %q = %q, want absent", name, stored)
		}
	} else if stored := all[row.ID]; stored != want {
		t.Fatalf("service.PeersAddresses()[%q] = %q, want %q", name, stored, want)
	}
	return row
}
