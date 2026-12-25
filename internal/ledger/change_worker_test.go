package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

const (
	cwBase1   = "1111111111111111111111111111111111111111"
	cwTip1    = "2222222222222222222222222222222222222222"
	cwBase2   = "3333333333333333333333333333333333333333"
	cwTip2    = "4444444444444444444444444444444444444444"
	cwBase3   = "5555555555555555555555555555555555555555"
	cwTip3    = "6666666666666666666666666666666666666666"
	cwBase4   = "7777777777777777777777777777777777777777"
	cwTip4    = "8888888888888888888888888888888888888888"
	cwDigest1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	cwDigest2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	cwDigest3 = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

type changeCalcCall struct {
	project   external.ProjectID
	base, tip string
}

type fakeChangeCalculator struct {
	mu    sync.Mutex
	fn    func(context.Context, external.ProjectID, string, string) (external.ChangeIdentity, error)
	calls []changeCalcCall
}

func (c *fakeChangeCalculator) ChangeIdentity(ctx context.Context, id external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
	c.mu.Lock()
	c.calls = append(c.calls, changeCalcCall{project: id, base: base, tip: tip})
	fn := c.fn
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, base, tip)
	}
	return external.ChangeIdentity{
		Base: base, Tip: tip,
		Version:      external.ChangeIdentityVersion,
		Rules:        external.ChangeIdentityRules,
		ObjectFormat: "sha1",
		Digest:       cwDigest1,
		Files:        1,
	}, nil
}

func (c *fakeChangeCalculator) set(fn func(context.Context, external.ProjectID, string, string) (external.ChangeIdentity, error)) {
	c.mu.Lock()
	c.fn = fn
	c.mu.Unlock()
}

func (c *fakeChangeCalculator) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

type fakeChangeNotifier struct {
	mu      sync.Mutex
	changes []Change
}

func (n *fakeChangeNotifier) NotifyEventIdentified(_ *gorm.DB, change Change, _ time.Time) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.changes = append(n.changes, change)
	return nil
}

func (n *fakeChangeNotifier) snapshot() []Change {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]Change(nil), n.changes...)
}

type changeWorkerEnv struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
	calc    *fakeChangeCalculator
}

func newChangeWorkerEnv(t *testing.T) *changeWorkerEnv {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	calc := &fakeChangeCalculator{}
	f.svc.changeCalculator = calc
	return &changeWorkerEnv{t: t, f: f, project: project, calc: calc}
}

func (e *changeWorkerEnv) item(title string) ItemID {
	e.t.Helper()
	return e.itemIn(e.project, title)
}

func (e *changeWorkerEnv) itemIn(project external.ProjectID, title string) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: project, Kind: KindUnit, Title: title}
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("creating item: %v", err)
	}
	return row.ID
}

// event inserts an event directly so worker tests control event_changes rows
// explicitly instead of using the event lifecycle write path.
func (e *changeWorkerEnv) event(item ItemID, event Event, commit, base string) EventID {
	e.t.Helper()
	var id EventID
	err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var positions []struct {
			Position int `gorm:"column:position"`
		}
		if err := tx.Raw(`SELECT COALESCE(MAX(position), 0) AS position FROM events WHERE item_id = ?`, item).
			Scan(&positions).Error; err != nil {
			return err
		}
		row := eventRow{
			ItemID:   item,
			Position: positions[0].Position + 1,
			At:       e.f.clock.Now(),
			Event:    event,
			Commit:   commit,
			Base:     base,
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		id = row.ID
		return nil
	})
	if err != nil {
		e.t.Fatalf("creating test event: %v", err)
	}
	return id
}

func (e *changeWorkerEnv) seedRow(event EventID, row eventChangeRow) {
	e.t.Helper()
	row.EventID = event
	if row.UpdatedAt == "" {
		row.UpdatedAt = formatChangeUpdatedAt(e.f.clock.Now())
	}
	if err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		if err := tx.Where("event_id = ?", event).Delete(&eventChangeRow{}).Error; err != nil {
			return err
		}
		return tx.Create(&row).Error
	}); err != nil {
		e.t.Fatalf("seeding event_changes row for event %d: %v", event, err)
	}
}

func (e *changeWorkerEnv) pendingRow(event EventID) {
	e.t.Helper()
	e.seedRow(event, eventChangeRow{State: ChangePending})
}

func (e *changeWorkerEnv) row(event EventID) eventChangeRow {
	e.t.Helper()
	var rows []eventChangeRow
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ?", event).Limit(1).Find(&rows).Error
	})
	if err != nil {
		e.t.Fatalf("reading event_changes row for event %d: %v", event, err)
	}
	if len(rows) != 1 {
		e.t.Fatalf("event_changes rows for event %d = %d, want 1", event, len(rows))
	}
	return rows[0]
}

func (e *changeWorkerEnv) rowCount(event EventID) int {
	e.t.Helper()
	var count int64
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Model(&eventChangeRow{}).Where("event_id = ?", event).Count(&count).Error
	})
	if err != nil {
		e.t.Fatalf("counting event_changes rows for event %d: %v", event, err)
	}
	return int(count)
}

func (e *changeWorkerEnv) run() {
	e.t.Helper()
	if err := e.f.svc.changes.run(e.t.Context()); err != nil {
		e.t.Fatalf("change worker run: %v", err)
	}
}

func (e *changeWorkerEnv) changesOfKind(kind string) []Change {
	e.t.Helper()
	var all []Change
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		all, err = e.f.svc.Changes(tx, 0, 0)
		return err
	})
	if err != nil {
		e.t.Fatalf("loading ledger changes: %v", err)
	}
	out := make([]Change, 0, len(all))
	for _, c := range all {
		if c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}

func changeWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func changeWaitSignal(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", what)
	}
}

func changeExpectReady(t *testing.T, row eventChangeRow, identity external.ChangeIdentity) {
	t.Helper()
	if row.State != ChangeReady {
		t.Errorf("row state = %q, want ready", row.State)
	}
	if row.Base != identity.Base || row.Tip != identity.Tip ||
		row.Version != identity.Version || row.Rules != identity.Rules ||
		row.ObjectFormat != identity.ObjectFormat || row.Digest != identity.Digest ||
		row.Files != identity.Files {
		t.Errorf("ready row = %+v, want identity %+v", row, identity)
	}
}

func changeExpectEventIdentified(t *testing.T, change Change, project external.ProjectID, item ItemID, event EventID) {
	t.Helper()
	if change.Project != project || change.Item != item || change.Kind != ChangeEventIdentified || change.Ref != int64(event) {
		t.Errorf("event-identified change = %+v, want project %d item %d ref %d", change, project, item, event)
	}
	var data struct {
		EventID EventID `json:"event_id"`
	}
	if err := json.Unmarshal(change.Data, &data); err != nil {
		t.Fatalf("decoding event-identified data %q: %v", change.Data, err)
	}
	if data.EventID != event {
		t.Errorf("event-identified data event = %d, want %d", data.EventID, event)
	}
}

// TestChangeWorkerReadyIdentity checks submitted, boarded and approved events
// write ready identities with derived inputs and emit event-identified.
func TestChangeWorkerReadyIdentity(t *testing.T) {
	t.Parallel()

	t.Run("submitted", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(event)
		want := external.ChangeIdentity{
			Base: cwBase1, Tip: cwTip1,
			Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
			ObjectFormat: "sha1", Digest: cwDigest1, Files: 3,
		}
		e.calc.set(func(_ context.Context, id external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			if id != e.project || base != cwBase1 || tip != cwTip1 {
				t.Errorf("ChangeIdentity args = (%d, %q, %q), want (%d, %q, %q)",
					id, base, tip, e.project, cwBase1, cwTip1)
			}
			return want, nil
		})
		sub := e.f.svc.Subscribe()
		at := e.f.clock.Now()
		e.run()
		row := e.row(event)
		changeExpectReady(t, row, want)
		if row.UpdatedAt != formatChangeUpdatedAt(at) {
			t.Errorf("updated_at = %q, want %q", row.UpdatedAt, formatChangeUpdatedAt(at))
		}
		got := e.f.svc.ChangeOf(e.f.db, event)
		if got.State != ChangeReady || got.Base != want.Base || got.Tip != want.Tip ||
			got.Version != want.Version || got.Rules != want.Rules ||
			got.ObjectFormat != want.ObjectFormat || got.Digest != want.Digest || got.Files != want.Files {
			t.Errorf("ChangeOf = %+v, want ready identity %+v", got, want)
		}
		changes := e.changesOfKind(ChangeEventIdentified)
		if len(changes) != 1 {
			t.Fatalf("event-identified changes = %d, want 1", len(changes))
		}
		changeExpectEventIdentified(t, changes[0], e.project, item, event)
		wtSignal(t, sub)
	})

	t.Run("boarded", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		event := e.event(item, EventBoarded, cwTip2, cwBase2)
		e.pendingRow(event)
		want := external.ChangeIdentity{
			Base: cwBase2, Tip: cwTip2,
			Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
			ObjectFormat: "sha1", Digest: cwDigest2, Files: 0,
		}
		e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			if base != cwBase2 || tip != cwTip2 {
				t.Errorf("ChangeIdentity args = (%q, %q), want (%q, %q)", base, tip, cwBase2, cwTip2)
			}
			return want, nil
		})
		e.run()
		changeExpectReady(t, e.row(event), want)
	})

	t.Run("approved uses anchor", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		e.event(item, EventCreated, "", "")
		e.event(item, EventSubmitted, cwTip1, cwBase1)
		approved := e.event(item, EventApproved, "", "")
		e.pendingRow(approved)
		want := external.ChangeIdentity{
			Base: cwBase1, Tip: cwTip1,
			Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
			ObjectFormat: "sha1", Digest: cwDigest1, Files: 2,
		}
		e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			if base != cwBase1 || tip != cwTip1 {
				t.Errorf("approved ChangeIdentity args = (%q, %q), want (%q, %q)", base, tip, cwBase1, cwTip1)
			}
			return want, nil
		})
		e.run()
		changeExpectReady(t, e.row(approved), want)
	})

	t.Run("approved overrides anchor fields", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		e.event(item, EventCreated, "", "")
		e.event(item, EventSubmitted, cwTip1, cwBase1)
		approved := e.event(item, EventApproved, cwTip2, cwBase2)
		e.pendingRow(approved)
		e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			if base != cwBase2 || tip != cwTip2 {
				t.Errorf("approved ChangeIdentity args = (%q, %q), want (%q, %q)", base, tip, cwBase2, cwTip2)
			}
			return external.ChangeIdentity{
				Base: base, Tip: tip,
				Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
				ObjectFormat: "sha1", Digest: cwDigest2, Files: 1,
			}, nil
		})
		e.run()
		if row := e.row(approved); row.State != ChangeReady || row.Base != cwBase2 || row.Tip != cwTip2 {
			t.Errorf("approved ready row = %+v, want base %q tip %q", row, cwBase2, cwTip2)
		}
	})

	t.Run("approved uses latest submitted after lifecycle start", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		e.event(item, EventCreated, "", "")
		e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.event(item, EventReopened, "", "")
		e.event(item, EventSubmitted, cwTip2, cwBase2)
		approved := e.event(item, EventApproved, "", "")
		e.pendingRow(approved)
		e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			if base != cwBase2 || tip != cwTip2 {
				t.Errorf("approved ChangeIdentity args = (%q, %q), want (%q, %q)", base, tip, cwBase2, cwTip2)
			}
			return external.ChangeIdentity{
				Base: base, Tip: tip,
				Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
				ObjectFormat: "sha1", Digest: cwDigest2, Files: 1,
			}, nil
		})
		e.run()
		if row := e.row(approved); row.State != ChangeReady || row.Base != cwBase2 || row.Tip != cwTip2 {
			t.Errorf("approved ready row = %+v, want base %q tip %q", row, cwBase2, cwTip2)
		}
	})
}

// TestChangeWorkerNoCommits checks empty inputs and missing anchors record
// no-commits without calling the calculator and notify once.
func TestChangeWorkerNoCommits(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		events func(e *changeWorkerEnv, item ItemID) EventID
	}{
		{
			name: "submitted without commit",
			events: func(e *changeWorkerEnv, item ItemID) EventID {
				return e.event(item, EventSubmitted, "", cwBase1)
			},
		},
		{
			name: "submitted without base",
			events: func(e *changeWorkerEnv, item ItemID) EventID {
				return e.event(item, EventSubmitted, cwTip1, "")
			},
		},
		{
			name: "boarded without fields",
			events: func(e *changeWorkerEnv, item ItemID) EventID {
				return e.event(item, EventBoarded, "", "")
			},
		},
		{
			name: "approved without anchor",
			events: func(e *changeWorkerEnv, item ItemID) EventID {
				e.event(item, EventCreated, "", "")
				return e.event(item, EventApproved, "", "")
			},
		},
		{
			name: "approved has no anchor after reopened",
			events: func(e *changeWorkerEnv, item ItemID) EventID {
				e.event(item, EventCreated, "", "")
				e.event(item, EventSubmitted, cwTip1, cwBase1)
				e.event(item, EventReopened, "", "")
				return e.event(item, EventApproved, "", "")
			},
		},
		{
			name: "approved anchor has empty fields",
			events: func(e *changeWorkerEnv, item ItemID) EventID {
				e.event(item, EventCreated, "", "")
				e.event(item, EventSubmitted, "", "")
				return e.event(item, EventApproved, "", "")
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newChangeWorkerEnv(t)
			item := e.item("unit")
			event := tc.events(e, item)
			e.pendingRow(event)
			e.calc.set(func(context.Context, external.ProjectID, string, string) (external.ChangeIdentity, error) {
				t.Error("ChangeIdentity was called for a missing-commit event")
				return external.ChangeIdentity{}, nil
			})
			sub := e.f.svc.Subscribe()
			at := e.f.clock.Now()
			e.run()
			row := e.row(event)
			if row.State != ChangeNoCommits {
				t.Fatalf("row state = %q, want no-commits", row.State)
			}
			if row.Base != "" || row.Tip != "" || row.Version != 0 || row.Rules != "" ||
				row.ObjectFormat != "" || row.Digest != "" || row.Files != 0 {
				t.Errorf("no-commits row = %+v, want cleared ready fields", row)
			}
			if row.UpdatedAt != formatChangeUpdatedAt(at) {
				t.Errorf("updated_at = %q, want %q", row.UpdatedAt, formatChangeUpdatedAt(at))
			}
			if got := e.f.svc.ChangeOf(e.f.db, event); !reflect.DeepEqual(got, Change{State: ChangeNoCommits}) {
				t.Errorf("ChangeOf = %+v, want no-commits only", got)
			}
			changes := e.changesOfKind(ChangeEventIdentified)
			if len(changes) != 1 {
				t.Fatalf("event-identified changes = %d, want 1", len(changes))
			}
			changeExpectEventIdentified(t, changes[0], e.project, item, event)
			wtSignal(t, sub)
			e.run()
			if got := len(e.changesOfKind(ChangeEventIdentified)); got != 1 {
				t.Errorf("event-identified changes after second run = %d, want 1", got)
			}
			wtNoSignal(t, sub)
		})
	}

	t.Run("non-pending row is unchanged", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		event := e.event(item, EventSubmitted, "", cwBase1)
		oldAt := e.f.clock.Now().Add(-time.Hour).UTC()
		e.seedRow(event, eventChangeRow{State: ChangeUnavailable, UpdatedAt: formatChangeUpdatedAt(oldAt)})
		e.run()
		row := e.row(event)
		if row.State != ChangeUnavailable || row.UpdatedAt != formatChangeUpdatedAt(oldAt) {
			t.Errorf("row after no-commits attempt = %+v, want unavailable unchanged", row)
		}
		if changes := e.changesOfKind(ChangeEventIdentified); len(changes) != 0 {
			t.Errorf("event-identified changes = %d, want 0", len(changes))
		}
	})
}

// TestChangeWorkerRetryableFailures checks retryable calculation failures
// write unavailable, retry only after 30 seconds, and then record ready.
func TestChangeWorkerRetryableFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
	}{
		{"external unavailable", apperr.New(apperr.ExternalUnavailable, "clone unavailable")},
		{"timeout", apperr.New(apperr.ExternalUnavailable, "timed out (30 seconds)")},
		{"unknown project", apperr.New(apperr.UnknownProject, "project not registered")},
		{"generic failure", errors.New("git command failed")},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newChangeWorkerEnv(t)
			item := e.item("unit")
			event := e.event(item, EventSubmitted, cwTip1, cwBase1)
			e.pendingRow(event)
			var calls atomic.Int32
			e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
				if calls.Add(1) == 1 {
					return external.ChangeIdentity{}, tc.err
				}
				return external.ChangeIdentity{
					Base: base, Tip: tip,
					Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
					ObjectFormat: "sha1", Digest: cwDigest1, Files: 2,
				}, nil
			})
			at := e.f.clock.Now()
			e.run()
			row := e.row(event)
			if row.State != ChangeUnavailable {
				t.Fatalf("row state after failure = %q, want unavailable", row.State)
			}
			if row.Base != "" || row.Tip != "" || row.Version != 0 || row.Rules != "" ||
				row.ObjectFormat != "" || row.Digest != "" || row.Files != 0 {
				t.Errorf("unavailable row = %+v, want cleared fields", row)
			}
			if row.UpdatedAt != formatChangeUpdatedAt(at) {
				t.Errorf("updated_at = %q, want %q", row.UpdatedAt, formatChangeUpdatedAt(at))
			}
			if got := e.f.svc.ChangeOf(e.f.db, event); !reflect.DeepEqual(got, Change{State: ChangeUnavailable}) {
				t.Errorf("ChangeOf = %+v, want unavailable only", got)
			}
			if got := len(e.changesOfKind(ChangeEventIdentified)); got != 0 {
				t.Errorf("event-identified changes after retryable failure = %d, want 0", got)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("calculator calls after first failure = %d, want 1", got)
			}

			e.run()
			if got := calls.Load(); got != 1 {
				t.Errorf("calculator calls before backoff = %d, want 1", got)
			}
			e.f.clock.Advance(29 * time.Second)
			e.run()
			if got := calls.Load(); got != 1 {
				t.Errorf("calculator calls after 29 seconds = %d, want 1", got)
			}
			e.f.clock.Advance(time.Second)
			e.run()
			if got := calls.Load(); got != 2 {
				t.Errorf("calculator calls after 30 seconds = %d, want 2", got)
			}
			changeExpectReady(t, e.row(event), external.ChangeIdentity{
				Base: cwBase1, Tip: cwTip1,
				Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
				ObjectFormat: "sha1", Digest: cwDigest1, Files: 2,
			})
			if got := len(e.changesOfKind(ChangeEventIdentified)); got != 1 {
				t.Errorf("event-identified changes after success = %d, want 1", got)
			}
		})
	}
}

// TestChangeWorkerInvalidArgumentNoAutoRetry checks invalid-argument records a
// terminal unavailable identity, stays private, and retries after input changes.
func TestChangeWorkerInvalidArgumentNoAutoRetry(t *testing.T) {
	t.Parallel()
	e := newChangeWorkerEnv(t)
	item := e.item("unit")
	event := e.event(item, EventSubmitted, cwTip1, cwBase1)
	e.pendingRow(event)
	var calls atomic.Int32
	e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
		calls.Add(1)
		if tip == cwTip1 {
			return external.ChangeIdentity{}, apperr.New(apperr.InvalidArgument, "secret detail /private/path")
		}
		return external.ChangeIdentity{
			Base: base, Tip: tip,
			Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
			ObjectFormat: "sha1", Digest: cwDigest2, Files: 4,
		}, nil
	})

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx := speedlog.WithLogger(t.Context(), logger)
	at := e.f.clock.Now()
	if err := e.f.svc.changes.run(ctx); err != nil {
		t.Fatalf("change worker run: %v", err)
	}
	row := e.row(event)
	if row.State != ChangeUnavailable || !isInvalidArgumentDigest(row.Digest) {
		t.Fatalf("row after invalid-argument = %+v, want unavailable marker", row)
	}
	if row.Base != "" || row.Tip != "" || row.Version != 0 || row.Rules != "" ||
		row.ObjectFormat != "" || row.Files != 0 || row.UpdatedAt != formatChangeUpdatedAt(at) {
		t.Errorf("invalid-argument row = %+v, want cleared fields and updated_at", row)
	}
	if got := e.f.svc.ChangeOf(e.f.db, event); !reflect.DeepEqual(got, Change{State: ChangeUnavailable}) {
		t.Errorf("ChangeOf = %+v, want unavailable only", got)
	}
	if changes := e.changesOfKind(ChangeEventIdentified); len(changes) != 1 {
		t.Errorf("event-identified changes = %d, want 1", len(changes))
	}
	if strings.Contains(logBuf.String(), "secret detail") || strings.Contains(logBuf.String(), "/private/path") {
		t.Errorf("invalid-argument log leaked detail: %s", logBuf.String())
	}

	e.run()
	if got := calls.Load(); got != 1 {
		t.Errorf("calculator calls after repeated run = %d, want 1", got)
	}
	e.f.clock.Advance(time.Minute)
	e.run()
	if got := calls.Load(); got != 1 {
		t.Errorf("calculator calls after 60 seconds = %d, want 1", got)
	}
	if changes := e.changesOfKind(ChangeEventIdentified); len(changes) != 1 {
		t.Errorf("event-identified changes after waiting = %d, want 1", len(changes))
	}

	if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Model(&eventRow{}).Where("id = ?", event).Update("commit", cwTip2).Error
	}); err != nil {
		t.Fatalf("changing event commit: %v", err)
	}
	e.run()
	if got := calls.Load(); got != 2 {
		t.Errorf("calculator calls after input change = %d, want 2", got)
	}
	changeExpectReady(t, e.row(event), external.ChangeIdentity{
		Base: cwBase1, Tip: cwTip2,
		Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
		ObjectFormat: "sha1", Digest: cwDigest2, Files: 4,
	})
	if changes := e.changesOfKind(ChangeEventIdentified); len(changes) != 2 {
		t.Errorf("event-identified changes after input change = %d, want 2", len(changes))
	}
}

// TestChangeWorkerRecomputesOnVersionOrRulesChange checks ready rows whose
// version or rules differ are reset to pending before recomputation.
func TestChangeWorkerRecomputesOnVersionOrRulesChange(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		version int
		rules   string
	}{
		{"version", external.ChangeIdentityVersion - 1, external.ChangeIdentityRules},
		{"rules", external.ChangeIdentityVersion, "old-rules"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newChangeWorkerEnv(t)
			item := e.item("unit")
			event := e.event(item, EventSubmitted, cwTip1, cwBase1)
			e.seedRow(event, eventChangeRow{
				State: ChangeReady, Base: cwBase3, Tip: cwTip3,
				Version: tc.version, Rules: tc.rules, ObjectFormat: "sha1",
				Digest: cwDigest3, Files: 9,
			})
			entered := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			want := external.ChangeIdentity{
				Base: cwBase1, Tip: cwTip1,
				Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
				ObjectFormat: "sha1", Digest: cwDigest1, Files: 1,
			}
			e.calc.set(func(context.Context, external.ProjectID, string, string) (external.ChangeIdentity, error) {
				once.Do(func() { close(entered) })
				<-release
				return want, nil
			})
			done := make(chan error, 1)
			go func() {
				done <- e.f.svc.changes.run(t.Context())
			}()
			changeWaitSignal(t, "recompute calculator call", entered)
			row := e.row(event)
			if row.State != ChangePending || row.Base != "" || row.Tip != "" ||
				row.Version != 0 || row.Rules != "" || row.ObjectFormat != "" ||
				row.Digest != "" || row.Files != 0 {
				t.Errorf("row during recompute = %+v, want pending with cleared fields", row)
			}
			if got := e.f.svc.ChangeOf(e.f.db, event); !reflect.DeepEqual(got, Change{State: ChangePending}) {
				t.Errorf("ChangeOf during recompute = %+v, want pending only", got)
			}
			close(release)
			if err := <-done; err != nil {
				t.Fatalf("change worker run: %v", err)
			}
			changeExpectReady(t, e.row(event), want)
		})
	}

	t.Run("current version stays ready", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		row := eventChangeRow{
			State: ChangeReady, Base: cwBase1, Tip: cwTip1,
			Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
			ObjectFormat: "sha1", Digest: cwDigest1, Files: 1,
		}
		e.seedRow(event, row)
		e.run()
		if got := e.calc.callCount(); got != 0 {
			t.Errorf("calculator calls = %d, want 0", got)
		}
		if got := e.row(event); got.State != ChangeReady || got.Digest != cwDigest1 {
			t.Errorf("ready row changed: %+v", got)
		}
	})
}

// TestChangeWorkerDiscardsStaleResult checks a result calculated while the
// event is corrected, deleted or its row is removed is discarded.
func TestChangeWorkerDiscardsStaleResult(t *testing.T) {
	t.Parallel()

	t.Run("event corrected", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(event)
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			once.Do(func() { close(entered) })
			<-release
			return external.ChangeIdentity{
				Base: base, Tip: tip,
				Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
				ObjectFormat: "sha1", Digest: cwDigest1, Files: 1,
			}, nil
		})
		done := make(chan error, 1)
		go func() { done <- e.f.svc.changes.run(t.Context()) }()
		changeWaitSignal(t, "calculator call", entered)
		if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
			return tx.Model(&eventRow{}).Where("id = ?", event).Update("commit", cwTip2).Error
		}); err != nil {
			t.Fatalf("correcting event: %v", err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("change worker run: %v", err)
		}
		row := e.row(event)
		if row.State != ChangePending || row.Base != "" || row.Tip != "" || row.Digest != "" {
			t.Errorf("row after stale correction = %+v, want pending with cleared fields", row)
		}
		if changes := e.changesOfKind(ChangeEventIdentified); len(changes) != 0 {
			t.Errorf("event-identified changes = %d, want 0", len(changes))
		}
		e.run()
		row = e.row(event)
		if row.State != ChangeReady || row.Tip != cwTip2 {
			t.Errorf("row after recompute = %+v, want ready with tip %q", row, cwTip2)
		}
		if changes := e.changesOfKind(ChangeEventIdentified); len(changes) != 1 {
			t.Errorf("event-identified changes after recompute = %d, want 1", len(changes))
		}
	})

	t.Run("event deleted", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(event)
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		e.calc.set(func(context.Context, external.ProjectID, string, string) (external.ChangeIdentity, error) {
			once.Do(func() { close(entered) })
			<-release
			return external.ChangeIdentity{Base: cwBase1, Tip: cwTip1, Version: 1, Rules: external.ChangeIdentityRules, Digest: cwDigest1, Files: 1}, nil
		})
		done := make(chan error, 1)
		go func() { done <- e.f.svc.changes.run(t.Context()) }()
		changeWaitSignal(t, "calculator call", entered)
		if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
			now := e.f.clock.Now()
			return tx.Model(&eventRow{}).Where("id = ?", event).Update("deleted_at", now).Error
		}); err != nil {
			t.Fatalf("deleting event: %v", err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("change worker run: %v", err)
		}
		row := e.row(event)
		if row.State != ChangePending || row.Base != "" || row.Tip != "" || row.Digest != "" {
			t.Errorf("row after deleted event = %+v, want pending unchanged", row)
		}
		if changes := e.changesOfKind(ChangeEventIdentified); len(changes) != 0 {
			t.Errorf("event-identified changes = %d, want 0", len(changes))
		}
	})

	t.Run("row removed", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(event)
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		e.calc.set(func(context.Context, external.ProjectID, string, string) (external.ChangeIdentity, error) {
			once.Do(func() { close(entered) })
			<-release
			return external.ChangeIdentity{Base: cwBase1, Tip: cwTip1, Version: 1, Rules: external.ChangeIdentityRules, Digest: cwDigest1, Files: 1}, nil
		})
		done := make(chan error, 1)
		go func() { done <- e.f.svc.changes.run(t.Context()) }()
		changeWaitSignal(t, "calculator call", entered)
		if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
			return tx.Where("event_id = ?", event).Delete(&eventChangeRow{}).Error
		}); err != nil {
			t.Fatalf("removing change row: %v", err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("change worker run: %v", err)
		}
		if got := e.rowCount(event); got != 0 {
			t.Errorf("event_changes rows = %d, want 0", got)
		}
		if changes := e.changesOfKind(ChangeEventIdentified); len(changes) != 0 {
			t.Errorf("event-identified changes = %d, want 0", len(changes))
		}
	})
}

// TestChangeWorkerCancellationWritesNoTerminalState checks caller cancellation
// leaves the row pending and emits nothing.
func TestChangeWorkerCancellationWritesNoTerminalState(t *testing.T) {
	t.Parallel()

	t.Run("context canceled during call", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(event)
		entered := make(chan struct{})
		e.calc.set(func(ctx context.Context, _ external.ProjectID, _, _ string) (external.ChangeIdentity, error) {
			close(entered)
			<-ctx.Done()
			return external.ChangeIdentity{}, ctx.Err()
		})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- e.f.svc.changes.run(ctx) }()
		changeWaitSignal(t, "calculator call", entered)
		sub := e.f.svc.Subscribe()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("run error = %v, want context canceled", err)
		}
		row := e.row(event)
		if row.State != ChangePending || row.Base != "" || row.Tip != "" ||
			row.Version != 0 || row.Rules != "" || row.ObjectFormat != "" ||
			row.Digest != "" || row.Files != 0 {
			t.Errorf("row after cancellation = %+v, want pending unchanged", row)
		}
		if changes := e.changesOfKind(ChangeEventIdentified); len(changes) != 0 {
			t.Errorf("event-identified changes = %d, want 0", len(changes))
		}
		wtNoSignal(t, sub)
	})

	t.Run("calculator returns context canceled", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(event)
		e.calc.set(func(context.Context, external.ProjectID, string, string) (external.ChangeIdentity, error) {
			return external.ChangeIdentity{}, context.Canceled
		})
		if err := e.f.svc.changes.run(t.Context()); !errors.Is(err, context.Canceled) {
			t.Fatalf("run error = %v, want context canceled", err)
		}
		if row := e.row(event); row.State != ChangePending || row.Digest != "" {
			t.Errorf("row after cancellation = %+v, want pending unchanged", row)
		}
	})
}

// TestChangeWorkerRestartRecovery checks a restarted worker resumes pending
// rows, retries due unavailable rows and leaves future backoff rows waiting.
func TestChangeWorkerRestartRecovery(t *testing.T) {
	t.Parallel()
	e := newChangeWorkerEnv(t)
	pendingItem := e.item("pending")
	pendingEvent := e.event(pendingItem, EventSubmitted, cwTip1, cwBase1)
	e.pendingRow(pendingEvent)

	dueItem := e.item("due")
	dueEvent := e.event(dueItem, EventSubmitted, cwTip2, cwBase2)
	now := e.f.clock.Now().UTC()
	e.seedRow(dueEvent, eventChangeRow{
		State: ChangeUnavailable, UpdatedAt: formatChangeUpdatedAt(now.Add(-changeRetryBackoff)),
	})

	futureItem := e.item("future")
	futureEvent := e.event(futureItem, EventSubmitted, cwTip3, cwBase3)
	e.seedRow(futureEvent, eventChangeRow{
		State: ChangeUnavailable, UpdatedAt: formatChangeUpdatedAt(now.Add(-10 * time.Second)),
	})

	restarted := newService(e.f.db, e.f.external, e.f.sessions, e.f.clock)
	calc := &fakeChangeCalculator{}
	calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
		return external.ChangeIdentity{
			Base: base, Tip: tip,
			Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
			ObjectFormat: "sha1", Digest: cwDigest1, Files: 1,
		}, nil
	})
	restarted.changeCalculator = calc
	if err := restarted.changes.start(t.Context()); err != nil {
		t.Fatalf("starting restarted change worker: %v", err)
	}
	t.Cleanup(restarted.changes.stop)
	changeWaitFor(t, "restarted pending and due rows ready", func() bool {
		return e.row(pendingEvent).State == ChangeReady && e.row(dueEvent).State == ChangeReady
	})
	changeWaitFor(t, "restarted service idle with future backoff", restarted.Idle)
	if row := e.row(futureEvent); row.State != ChangeUnavailable || row.Digest != "" {
		t.Errorf("future row = %+v, want unavailable unchanged", row)
	}
	if got := calc.callCount(); got != 2 {
		t.Errorf("calculator calls after restart = %d, want 2", got)
	}
	e.f.clock.Advance(30 * time.Second)
	changeWaitFor(t, "future row ready after backoff", func() bool {
		return e.row(futureEvent).State == ChangeReady
	})
	changeWaitFor(t, "restarted service idle after retry", restarted.Idle)
	if got := calc.callCount(); got != 3 {
		t.Errorf("calculator calls after backoff = %d, want 3", got)
	}
}

// TestChangeWorkerNoDuplicateTerminalNotification checks identical repeated
// terminal results emit event-identified only once.
func TestChangeWorkerNoDuplicateTerminalNotification(t *testing.T) {
	t.Parallel()

	t.Run("ready", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		notifier := &fakeChangeNotifier{}
		e.f.svc.changeNotifications = notifier
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(event)
		e.run()
		e.run()
		changes := notifier.snapshot()
		if len(changes) != 1 {
			t.Fatalf("notifications = %d, want 1", len(changes))
		}
		changeExpectEventIdentified(t, changes[0], e.project, item, event)
	})

	t.Run("no commits", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		notifier := &fakeChangeNotifier{}
		e.f.svc.changeNotifications = notifier
		item := e.item("unit")
		event := e.event(item, EventSubmitted, "", cwBase1)
		e.pendingRow(event)
		e.run()
		e.run()
		if got := len(notifier.snapshot()); got != 1 {
			t.Errorf("notifications = %d, want 1", got)
		}
	})

	t.Run("invalid argument", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		notifier := &fakeChangeNotifier{}
		e.f.svc.changeNotifications = notifier
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(event)
		e.calc.set(func(context.Context, external.ProjectID, string, string) (external.ChangeIdentity, error) {
			return external.ChangeIdentity{}, apperr.New(apperr.InvalidArgument, "invalid")
		})
		e.run()
		e.run()
		e.f.clock.Advance(time.Minute)
		e.run()
		if got := len(notifier.snapshot()); got != 1 {
			t.Errorf("notifications = %d, want 1", got)
		}
	})
}

// TestChangeWorkerIdleAndStop checks Idle tracks pending work and backoff
// waits, and Stop cancels an in-flight calculation without leaking its run.
func TestChangeWorkerIdleAndStop(t *testing.T) {
	t.Parallel()

	t.Run("idle waits for pending task and wakes", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		if err := e.f.svc.changes.start(t.Context()); err != nil {
			t.Fatalf("starting change worker: %v", err)
		}
		t.Cleanup(e.f.svc.changes.stop)
		changeWaitFor(t, "worker idle with no tasks", e.f.svc.Idle)
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(event)
		if e.f.svc.Idle() {
			t.Error("Idle = true with a pending change identity task")
		}
		e.f.svc.wakeChanges()
		changeWaitFor(t, "woken worker to finish pending task", func() bool {
			return e.row(event).State == ChangeReady
		})
		changeWaitFor(t, "worker idle after task", e.f.svc.Idle)
	})

	t.Run("backoff wait is idle and retries when due", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(event)
		var calls atomic.Int32
		e.calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			if calls.Add(1) == 1 {
				return external.ChangeIdentity{}, apperr.New(apperr.ExternalUnavailable, "unavailable")
			}
			return external.ChangeIdentity{
				Base: base, Tip: tip,
				Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
				ObjectFormat: "sha1", Digest: cwDigest1, Files: 1,
			}, nil
		})
		if err := e.f.svc.changes.start(t.Context()); err != nil {
			t.Fatalf("starting change worker: %v", err)
		}
		t.Cleanup(e.f.svc.changes.stop)
		changeWaitFor(t, "first failure to record unavailable", func() bool {
			return e.row(event).State == ChangeUnavailable
		})
		changeWaitFor(t, "worker idle during backoff", e.f.svc.Idle)
		if got := calls.Load(); got != 1 {
			t.Fatalf("calculator calls before backoff = %d, want 1", got)
		}
		e.f.clock.Advance(29 * time.Second)
		if !e.f.svc.Idle() {
			t.Error("Idle = false during 30 second backoff wait")
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("calculator calls at 29 seconds = %d, want 1", got)
		}
		e.f.clock.Advance(time.Second)
		changeWaitFor(t, "retry to record ready", func() bool {
			return e.row(event).State == ChangeReady
		})
		changeWaitFor(t, "worker idle after retry", e.f.svc.Idle)
		if got := calls.Load(); got != 2 {
			t.Errorf("calculator calls after backoff = %d, want 2", got)
		}
	})

	t.Run("stop cancels in-flight call", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		item := e.item("unit")
		event := e.event(item, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(event)
		entered := make(chan struct{})
		exited := make(chan struct{})
		var calls atomic.Int32
		e.calc.set(func(ctx context.Context, _ external.ProjectID, _, _ string) (external.ChangeIdentity, error) {
			calls.Add(1)
			close(entered)
			<-ctx.Done()
			close(exited)
			return external.ChangeIdentity{}, ctx.Err()
		})
		if err := e.f.svc.changes.start(t.Context()); err != nil {
			t.Fatalf("starting change worker: %v", err)
		}
		changeWaitSignal(t, "calculator call", entered)
		if e.f.svc.Idle() {
			t.Error("Idle = true while change calculator is active")
		}
		stopped := make(chan struct{})
		go func() {
			e.f.svc.changes.stop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(20 * time.Second):
			t.Fatal("Stop did not wait for the in-flight calculation to exit")
		}
		<-exited
		if !e.f.svc.Idle() {
			t.Error("Idle = false after Stop")
		}
		if row := e.row(event); row.State != ChangePending || row.Digest != "" || row.UpdatedAt != formatChangeUpdatedAt(e.f.clock.Now()) {
			t.Errorf("row after stop = %+v, want pending unchanged", row)
		}
		if changes := e.changesOfKind(ChangeEventIdentified); len(changes) != 0 {
			t.Errorf("event-identified changes after stop = %d, want 0", len(changes))
		}
		e.f.svc.changes.stop()
		e.f.clock.Advance(time.Minute)
		e.f.svc.wakeChanges()
		if got := calls.Load(); got != 1 {
			t.Errorf("calculator calls after Stop = %d, want 1", got)
		}
		if !e.f.svc.changes.idle() {
			t.Error("change worker reported busy after Stop")
		}
	})
}

// TestChangeWorkerStopWaitsForRetryScheduler checks that Stop waits for the
// retry scheduler's database query to finish.
func TestChangeWorkerStopWaitsForRetryScheduler(t *testing.T) {
	t.Parallel()

	e := newChangeWorkerEnv(t)
	var matched atomic.Int32
	queryBlocked := make(chan struct{})
	releaseQuery := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseQuery) }) }
	const callbackName = "ledger-test:retry-scheduler-query"
	if err := e.f.db.Callback().Row().After("gorm:row").Register(callbackName, func(tx *gorm.DB) {
		if !strings.Contains(tx.Statement.SQL.String(), "FROM event_changes AS ec") {
			return
		}
		if matched.Add(1) != 2 {
			return
		}
		close(queryBlocked)
		<-releaseQuery
	}); err != nil {
		t.Fatalf("register retry scheduler query callback: %v", err)
	}
	t.Cleanup(func() { _ = e.f.db.Callback().Row().Remove(callbackName) })

	if err := e.f.svc.changes.start(t.Context()); err != nil {
		t.Fatalf("starting change worker: %v", err)
	}
	t.Cleanup(e.f.svc.changes.stop)
	t.Cleanup(release)

	changeWaitSignal(t, "retry scheduler query", queryBlocked)
	stopReturned := make(chan struct{})
	go func() {
		e.f.svc.changes.stop()
		close(stopReturned)
	}()
	select {
	case <-stopReturned:
		t.Fatal("Stop returned while the retry scheduler still queried the database")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	changeWaitSignal(t, "Stop to return after the retry scheduler query", stopReturned)
}

// TestChangeWorkerProjectIsolation checks rows for different projects derive
// identities with each event's own project and do not block one another.
func TestChangeWorkerProjectIsolation(t *testing.T) {
	t.Parallel()

	t.Run("identities stay with their project", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		projectB := e.f.external.addProject("example/other")
		itemA := e.item("unit A")
		itemB := e.itemIn(projectB, "unit B")
		eventA := e.event(itemA, EventSubmitted, cwTip1, cwBase1)
		eventB := e.event(itemB, EventSubmitted, cwTip1, cwBase1)
		e.pendingRow(eventA)
		e.pendingRow(eventB)
		e.calc.set(func(_ context.Context, id external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			if base != cwBase1 || tip != cwTip1 {
				t.Errorf("ChangeIdentity args = (%q, %q), want (%q, %q)", base, tip, cwBase1, cwTip1)
			}
			digest := cwDigest1
			if id == projectB {
				digest = cwDigest2
			} else if id != e.project {
				t.Errorf("ChangeIdentity project = %d, want %d or %d", id, e.project, projectB)
			}
			return external.ChangeIdentity{
				Base: base, Tip: tip,
				Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
				ObjectFormat: "sha1", Digest: digest, Files: 1,
			}, nil
		})
		e.run()
		changeExpectReady(t, e.row(eventA), external.ChangeIdentity{
			Base: cwBase1, Tip: cwTip1,
			Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
			ObjectFormat: "sha1", Digest: cwDigest1, Files: 1,
		})
		changeExpectReady(t, e.row(eventB), external.ChangeIdentity{
			Base: cwBase1, Tip: cwTip1,
			Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
			ObjectFormat: "sha1", Digest: cwDigest2, Files: 1,
		})
		changes := e.changesOfKind(ChangeEventIdentified)
		if len(changes) != 2 {
			t.Fatalf("event-identified changes = %d, want 2", len(changes))
		}
		seen := make(map[external.ProjectID]EventID, len(changes))
		for _, change := range changes {
			seen[change.Project] = EventID(change.Ref)
		}
		if seen[e.project] != eventA || seen[projectB] != eventB {
			t.Errorf("event-identified projects = %v, want %d -> %d and %d -> %d",
				seen, e.project, eventA, projectB, eventB)
		}
	})

	t.Run("failure in one project does not block another", func(t *testing.T) {
		t.Parallel()
		e := newChangeWorkerEnv(t)
		projectB := e.f.external.addProject("example/other")
		failingItem := e.item("failing unit")
		readyItem := e.itemIn(projectB, "ready unit")
		failingEvent := e.event(failingItem, EventSubmitted, cwTip1, cwBase1)
		readyEvent := e.event(readyItem, EventSubmitted, cwTip2, cwBase2)
		e.pendingRow(failingEvent)
		e.pendingRow(readyEvent)
		var failCalls atomic.Int32
		e.calc.set(func(_ context.Context, id external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
			if id == e.project {
				if failCalls.Add(1) == 1 {
					return external.ChangeIdentity{}, apperr.New(apperr.ExternalUnavailable, "unavailable")
				}
				return external.ChangeIdentity{
					Base: base, Tip: tip,
					Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
					ObjectFormat: "sha1", Digest: cwDigest1, Files: 1,
				}, nil
			}
			return external.ChangeIdentity{
				Base: base, Tip: tip,
				Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
				ObjectFormat: "sha1", Digest: cwDigest2, Files: 2,
			}, nil
		})
		e.run()
		if row := e.row(failingEvent); row.State != ChangeUnavailable {
			t.Errorf("failing project row = %+v, want unavailable", row)
		}
		changeExpectReady(t, e.row(readyEvent), external.ChangeIdentity{
			Base: cwBase2, Tip: cwTip2,
			Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
			ObjectFormat: "sha1", Digest: cwDigest2, Files: 2,
		})
		changes := e.changesOfKind(ChangeEventIdentified)
		if len(changes) != 1 || changes[0].Project != projectB || changes[0].Ref != int64(readyEvent) {
			t.Errorf("event-identified changes = %+v, want only project %d event %d", changes, projectB, readyEvent)
		}
		e.f.clock.Advance(changeRetryBackoff)
		e.run()
		changeExpectReady(t, e.row(failingEvent), external.ChangeIdentity{
			Base: cwBase1, Tip: cwTip1,
			Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
			ObjectFormat: "sha1", Digest: cwDigest1, Files: 1,
		})
		if got := failCalls.Load(); got != 2 {
			t.Errorf("failing project calculator calls = %d, want 2", got)
		}
	})
}

// TestChangeWorkerRetryTiming checks with a test clock that a retryable failure
// does not retry before the backoff expires and retries at the deadline
// instead of slipping to the next interval tick.
func TestChangeWorkerRetryTiming(t *testing.T) {
	t.Parallel()
	const (
		retryDelay = 500 * time.Millisecond
		calcDelay  = 20 * time.Millisecond
	)
	e := newChangeWorkerEnv(t)
	item := e.item("unit")
	event := e.event(item, EventSubmitted, cwTip1, cwBase1)
	e.pendingRow(event)

	svc := newService(e.f.db, e.f.external, e.f.sessions, e.f.clock)
	var calls atomic.Int32
	calc := &fakeChangeCalculator{}
	calc.set(func(_ context.Context, _ external.ProjectID, base, tip string) (external.ChangeIdentity, error) {
		if calls.Add(1) == 1 {
			e.f.clock.Advance(calcDelay)
			return external.ChangeIdentity{}, apperr.New(apperr.ExternalUnavailable, "unavailable")
		}
		return external.ChangeIdentity{
			Base: base, Tip: tip,
			Version: external.ChangeIdentityVersion, Rules: external.ChangeIdentityRules,
			ObjectFormat: "sha1", Digest: cwDigest1, Files: 1,
		}, nil
	})
	svc.changeCalculator = calc
	svc.changes = newChangeWorkerWithBackoff(svc, retryDelay)
	if err := svc.changes.start(t.Context()); err != nil {
		t.Fatalf("starting change worker: %v", err)
	}
	t.Cleanup(svc.changes.stop)

	changeWaitFor(t, "first failure to record unavailable", func() bool {
		return e.row(event).State == ChangeUnavailable
	})
	failedAt := e.f.clock.Now()
	changeWaitFor(t, "worker idle with backoff timers armed", func() bool {
		return svc.Idle() && e.f.clock.Waiters() >= 2
	})
	row := e.row(event)
	if row.State != ChangeUnavailable || row.UpdatedAt != formatChangeUpdatedAt(failedAt) {
		t.Fatalf("row during backoff = %+v, want unavailable updated at %s", row, formatChangeUpdatedAt(failedAt))
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calculator calls after first failure = %d, want 1", got)
	}

	e.f.clock.Advance(retryDelay - time.Millisecond)
	changeWaitFor(t, "worker idle after interval tick before retry", svc.Idle)
	if got := calls.Load(); got != 1 {
		t.Errorf("calculator calls before retry expiry = %d, want 1", got)
	}
	if got := e.row(event); got.State != ChangeUnavailable {
		t.Errorf("row before retry expiry = %+v, want unavailable", got)
	}

	e.f.clock.Advance(time.Millisecond)
	changeWaitFor(t, "retry to record ready", func() bool {
		return e.row(event).State == ChangeReady
	})
	row = e.row(event)
	if want := formatChangeUpdatedAt(failedAt.Add(retryDelay)); row.UpdatedAt != want {
		t.Errorf("ready updated_at = %q, want retry deadline %q", row.UpdatedAt, want)
	}
	changeWaitFor(t, "worker idle after retry", svc.Idle)
	if got := calls.Load(); got != 2 {
		t.Errorf("calculator calls after retry = %d, want 2", got)
	}
}

type serviceOnlyExternal struct {
	external.Service
}

// TestChangeWorkerModuleCapability checks module assembly rejects an external
// service without change identity capability and accepts one that provides it.
func TestChangeWorkerModuleCapability(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := Module(Options{Clock: f.clock})

	newWith := func(ext external.Service) (*service, error) {
		reg := core.New()
		supply(t, reg, "test-db", (*speeddb.Database)(nil), testDatabase{handle: f.db})
		supply(t, reg, "test-external", (*external.Service)(nil), ext)
		supply(t, reg, "test-session", (*session.Service)(nil), f.sessions)
		instance, err := m.New(t.Context(), reg)
		if err != nil {
			return nil, err
		}
		svc, ok := instance.(*service)
		if !ok || svc == nil {
			t.Fatalf("module New returned %T, want *service", instance)
		}
		return svc, nil
	}

	missing := &serviceOnlyExternal{Service: f.external}
	if svc, err := newWith(missing); err == nil {
		t.Errorf("module New accepted an external service without ChangeIdentityService (service %v)", svc)
	} else if !strings.Contains(err.Error(), "change identity") {
		t.Errorf("module New error = %q, want clear change identity capability error", err)
	}

	svc, err := newWith(f.external)
	if err != nil {
		t.Fatalf("module New with ChangeIdentityService: %v", err)
	}
	if svc.changeCalculator == nil {
		t.Error("module service has no change calculator")
	}
	if svc.changes == nil {
		t.Error("module service has no change worker")
	}
}

// TestChangeWorkerIntegrationWithExternal checks the worker call chain and
// error mapping against the real external module.
func TestChangeWorkerIntegrationWithExternal(t *testing.T) {
	const projectName = "example/identity-integration"
	env := sandbox.Setup(t)
	f := newFixture(t)
	clk := f.clock
	server := fakegithub.New(t, clk.Now)
	repo := env.Repo(projectName)
	server.SetRepo(projectName, fakegithub.Repo{Heads: repo.RemoteHeads})

	db := dbtest.Open(t,
		Module(Options{Clock: clk}),
		external.Module(external.Options{
			Clock:        clk,
			PollInterval: time.Minute,
			GitHubAPI:    server.URL(),
			GH:           env.GH(),
		}),
	)
	extModule := external.Module(external.Options{
		Clock:        clk,
		PollInterval: time.Minute,
		GitHubAPI:    server.URL(),
		GH:           env.GH(),
	})
	reg := core.New()
	supply(t, reg, "test-db", (*speeddb.Database)(nil), testDatabase{handle: db})
	rawExt, err := extModule.New(t.Context(), reg)
	if err != nil {
		t.Fatalf("external module New: %v", err)
	}
	ext, ok := rawExt.(external.Service)
	if !ok || ext == nil {
		t.Fatalf("external module New returned %T, want external.Service", rawExt)
	}
	project, err := ext.Register(t.Context(), repo.Path(), "")
	if err != nil {
		t.Fatalf("registering integration project: %v", err)
	}
	clone := repo.Path()
	base := repo.Commit(clone, map[string]string{"base.txt": "base\n"})
	tip := repo.Commit(clone, map[string]string{"tip.txt": "tip\n", "base.txt": "changed\n"})

	svc := newService(db, ext, newFakeSessions(nil), clk)
	calc, ok := ext.(external.ChangeIdentityService)
	if !ok {
		t.Fatal("real external module does not implement ChangeIdentityService")
	}
	want, err := calc.ChangeIdentity(t.Context(), project.ID, base, tip)
	if err != nil {
		t.Fatalf("direct ChangeIdentity: %v", err)
	}
	mustInsertItemEventRow := func(projectID external.ProjectID, title, commit, base string) EventID {
		t.Helper()
		item := itemRow{ProjectID: projectID, Kind: KindUnit, Title: title}
		if err := db.Create(&item).Error; err != nil {
			t.Fatalf("creating item %s: %v", title, err)
		}
		event := eventRow{ItemID: item.ID, Position: 1, At: clk.Now(), Event: EventSubmitted, Commit: commit, Base: base}
		if err := db.Create(&event).Error; err != nil {
			t.Fatalf("creating event %s: %v", title, err)
		}
		row := eventChangeRow{EventID: event.ID, State: ChangePending, UpdatedAt: formatChangeUpdatedAt(clk.Now())}
		if err := db.Create(&row).Error; err != nil {
			t.Fatalf("creating change row %s: %v", title, err)
		}
		return event.ID
	}
	readyEvent := mustInsertItemEventRow(project.ID, "ready", tip, base)
	invalidEvent := mustInsertItemEventRow(project.ID, "invalid", base, base)
	unknownEvent := mustInsertItemEventRow(999999, "unknown", tip, base)

	if err := svc.changes.run(t.Context()); err != nil {
		t.Fatalf("change worker run: %v", err)
	}
	var readyRow eventChangeRow
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		return tx.Where("event_id = ?", readyEvent).Limit(1).Find(&readyRow).Error
	}); err != nil {
		t.Fatalf("reading ready row: %v", err)
	}
	changeExpectReady(t, readyRow, want)
	if got := svc.ChangeOf(db, readyEvent); got.State != ChangeReady || got.Digest != want.Digest ||
		got.Files != want.Files || got.Base != want.Base || got.Tip != want.Tip {
		t.Errorf("ChangeOf ready event = %+v, want identity %+v", got, want)
	}

	readRow := func(event EventID) eventChangeRow {
		t.Helper()
		var rows []eventChangeRow
		if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			return tx.Where("event_id = ?", event).Limit(1).Find(&rows).Error
		}); err != nil {
			t.Fatalf("reading row for event %d: %v", event, err)
		}
		if len(rows) != 1 {
			t.Fatalf("rows for event %d = %d, want 1", event, len(rows))
		}
		return rows[0]
	}
	invalidRow := readRow(invalidEvent)
	if invalidRow.State != ChangeUnavailable || !isInvalidArgumentDigest(invalidRow.Digest) {
		t.Errorf("invalid-argument row = %+v, want terminal unavailable marker", invalidRow)
	}
	unknownRow := readRow(unknownEvent)
	if unknownRow.State != ChangeUnavailable || isInvalidArgumentDigest(unknownRow.Digest) || unknownRow.Digest != "" {
		t.Errorf("unknown-project row = %+v, want retryable unavailable", unknownRow)
	}
	if got := svc.ChangeOf(db, invalidEvent); !reflect.DeepEqual(got, Change{State: ChangeUnavailable}) {
		t.Errorf("ChangeOf invalid event = %+v, want unavailable only", got)
	}
}
