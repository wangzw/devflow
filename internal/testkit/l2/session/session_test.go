package session

import (
	"strconv"
	"testing"
	"time"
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

		problem = callProblem(t, first, "notify.list", nil, 409, "taken-over")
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
		problem := callProblem(t, old, "ledger.show", nil, 409, "taken-over")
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
		problem = callProblem(t, displaced, "ledger.show", nil, 409, "taken-over")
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

		problem := callProblem(t, old, "ledger.show", nil, 409, "taken-over")
		requireDetailContains(t, problem, "engineer-1-restart", "registered by another session")
	})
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
