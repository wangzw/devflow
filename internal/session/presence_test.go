package session

import (
	"context"
	"fmt"
	nethttp "net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/config"
	yamlformat "github.com/vislake/speed/pkg/config/format/yaml"
	filesource "github.com/vislake/speed/pkg/config/source/file"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/mcp"
	"github.com/vislake/speed/pkg/mcp/eventsclient"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type presenceRun struct {
	t       *testing.T
	cfgPath string
	clock   *testclock.Clock
	ext     *fakeExternal
	opts    Options
}

type presenceEnv struct {
	*assemblyEnv
	writes *atomic.Int64
}

func newPresenceRun(t *testing.T, opts Options) *presenceRun {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	body := fmt.Sprintf(testConfig, strconv.Quote(dbtx.DSN(filepath.Join(dir, "state.db"))))
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	opts.Clock = clk
	return &presenceRun{t: t, cfgPath: cfgPath, clock: clk, ext: newFakeExternal(), opts: opts}
}

// serve runs one lifetime of the service on the run's database: it starts the
// modules, waits for the first presence round, calls fn and stops the modules.
func (r *presenceRun) serve(fn func(env *presenceEnv)) {
	t := r.t
	t.Helper()
	logs := newCaptureLogger()
	tools := newTestToolModule(t, make(chan struct{}, 1), r.clock)
	writes := new(atomic.Int64)
	reg := core.New()
	for _, m := range []core.Module{
		config.Module(),
		yamlformat.Module(),
		filesource.Module(),
		sqlite.Module(),
		speedhttp.Module(),
		mcp.Module(),
		captureLogModule(logs),
		testExternalModule(r.ext),
		lastCallWritesModule(writes),
		Module(r.opts),
		tools.module(),
	} {
		reg.Register(m)
	}
	reg.Supply(loadConfigLoggingDiagnostics(t, reg, []string{"--config", "file://" + r.cfgPath}), config.ModuleName)

	aborted := false
	err := reg.Drive(t.Context(), core.Drive{
		Depth:        core.StageServe,
		Participants: []string{"test-log", "test-external", lastCallWritesModuleName, sqlite.ModuleName, speedhttp.ModuleName, mcp.ModuleName, ModuleName, "testtool"},
		Action: func(_ context.Context, reg *core.Registry) (retErr error) {
			defer func() {
				if rec := recover(); rec != nil {
					if _, ok := rec.(abortAction); ok {
						aborted = true
						retErr = nil
						return
					}
					panic(rec)
				}
			}()
			disp, err := core.Resolve[speedhttp.Dispatcher](reg)
			if err != nil {
				return err
			}
			database, err := core.Resolve[db.Database](reg)
			if err != nil {
				return err
			}
			instance, err := core.Resolve[Service](reg)
			if err != nil {
				return err
			}
			svc, ok := instance.(*service)
			if !ok {
				return fmt.Errorf("session service has type %T, want *service", instance)
			}
			env := &presenceEnv{
				assemblyEnv: &assemblyEnv{
					t:        t,
					logs:     logs,
					disp:     disp,
					ext:      r.ext,
					clock:    r.clock,
					svc:      svc,
					db:       database.DB(),
					projects: make(map[string]external.Project),
				},
				writes: writes,
			}
			env.waitIdle()
			fn(env)
			return nil
		},
	})
	if aborted || t.Failed() {
		return
	}
	if err != nil {
		t.Fatalf("drive assembly: %v", err)
	}
}

const lastCallWritesModuleName = "test-last-call-writes"

// lastCallWritesModule counts the statements that save last call times into n. It registers
// its counter when the modules are constructed, before the session module starts its work.
func lastCallWritesModule(n *atomic.Int64) core.Module {
	return core.Module{
		Name:     lastCallWritesModuleName,
		Requires: []core.Requirement{{Token: (*db.Database)(nil)}},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			database, err := core.Resolve[db.Database](reg)
			if err != nil {
				return nil, err
			}
			return n, database.DB().Callback().Raw().After("gorm:raw").Register("test:count-last-call-writes", func(tx *gorm.DB) {
				if strings.HasPrefix(tx.Statement.SQL.String(), "UPDATE sessions SET last_call_at") {
					n.Add(1)
				}
			})
		},
	}
}

func (e *presenceEnv) waitIdle() {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !e.svc.Idle() {
		e.check(time.Now().Before(deadline), "presence work did not become idle")
		time.Sleep(2 * time.Millisecond)
	}
}

// round runs one presence round at the current clock time.
func (e *presenceEnv) round() {
	e.t.Helper()
	e.svc.presence.Wake()
	e.waitIdle()
}

// at advances the clock by d and runs a presence round at the new time.
func (e *presenceEnv) at(d time.Duration) {
	e.t.Helper()
	e.clock.Advance(d)
	e.round()
}

func (e *presenceEnv) call(key string) time.Time {
	e.t.Helper()
	text, isError := e.callTool("testtool.require", bodyArgs(nil), key)
	e.check(!isError, "call with %q failed: %s", key, text)
	return e.clock.Now()
}

func (e *presenceEnv) presence(id SessionID) (lastCall, offlineSince time.Time) {
	e.t.Helper()
	rows := make([]sessionRow, 0, 1)
	e.noErr(e.db.Table("sessions").Select("id, last_call_at, offline_since").Where("id = ?", int64(id)).Find(&rows).Error, "read presence")
	e.check(len(rows) == 1, "session %d not found", id)
	return utcOrZero(rows[0].LastCallAt), utcOrZero(rows[0].OfflineSince)
}

func (e *presenceEnv) checkPresence(id SessionID, wantLastCall, wantOfflineSince time.Time) {
	e.t.Helper()
	lastCall, offlineSince := e.presence(id)
	e.check(lastCall.Equal(wantLastCall) && offlineSince.Equal(wantOfflineSince),
		"session %d presence = (last call %v, offline since %v), want (%v, %v)", id, lastCall, offlineSince, wantLastCall, wantOfflineSince)
}

// TestPresenceSavesLastCall checks that a round saves the last successful call, moves it
// forward on a later call and writes nothing when no later call happened.
func TestPresenceSavesLastCall(t *testing.T) {
	t.Parallel()
	newPresenceRun(t, Options{OfflineAfter: 30 * time.Minute}).serve(func(env *presenceEnv) {
		id := env.seedSession("alpha", "key-alpha", "acme/app")
		first := env.call("key-alpha")
		env.checkPresence(id, time.Time{}, time.Time{})
		env.round()
		env.checkPresence(id, first, time.Time{})
		env.check(env.writes.Load() == 1, "writes after first round = %d, want 1", env.writes.Load())

		env.clock.Advance(10 * time.Second)
		second := env.call("key-alpha")
		env.round()
		env.checkPresence(id, second, time.Time{})
		env.check(env.writes.Load() == 2, "writes after second round = %d, want 2", env.writes.Load())

		env.call("key-alpha")
		env.round()
		env.at(time.Minute)
		env.checkPresence(id, second, time.Time{})
		env.check(env.writes.Load() == 2, "writes without a later call = %d, want 2", env.writes.Load())
	})
}

// TestPresenceMarksOffline checks that a session is marked offline once the period
// Options.OfflineAfter gives has passed since its last call, at the last call plus that
// period, and not a second earlier, and that its name counts as in use for that period.
func TestPresenceMarksOffline(t *testing.T) {
	t.Parallel()
	for _, period := range []time.Duration{30 * time.Minute, 45 * time.Minute} {
		t.Run(period.String(), func(t *testing.T) {
			t.Parallel()
			newPresenceRun(t, Options{OfflineAfter: period}).serve(func(env *presenceEnv) {
				id := env.seedSession("alpha", "key-alpha", "acme/app")
				env.clock.Advance(time.Minute)
				last := env.call("key-alpha")
				env.at(period - time.Second)
				env.checkPresence(id, last, time.Time{})
				_, online := env.svc.lastCall("key-alpha")
				env.check(online, "name counts as in use %s after the call = false, want true", period-time.Second)
				env.at(time.Second)
				env.checkPresence(id, last, last.Add(period))
				_, online = env.svc.lastCall("key-alpha")
				env.check(!online, "name counts as in use %s after the call = true, want false", period)
				got, err := env.svc.ByName(env.db, "alpha")
				env.noErr(err, "ByName")
				env.check(got.OfflineSince.Equal(last.Add(period)) && got.LastCallAt.Equal(last),
					"ByName presence = (%v, %v), want (%v, %v)", got.LastCallAt, got.OfflineSince, last, last.Add(period))
			})
		})
	}
}

// TestPresenceZeroOfflineAfterDisablesMarking checks that zero Options.OfflineAfter starts no
// presence work and marks nothing offline however long a session is silent, while the window
// in which a name counts as in use stays 30 minutes.
func TestPresenceZeroOfflineAfterDisablesMarking(t *testing.T) {
	t.Parallel()
	newPresenceRun(t, Options{}).serve(func(env *presenceEnv) {
		id := env.seedSession("alpha", "key-alpha", "acme/app")
		env.call("key-alpha")
		env.clock.Advance(29 * time.Minute)
		_, online := env.svc.lastCall("key-alpha")
		env.check(online, "name counts as in use 29 minutes after the call = false, want true")
		env.at(2 * time.Minute)
		_, online = env.svc.lastCall("key-alpha")
		env.check(!online, "name counts as in use 31 minutes after the call = true, want false")
		env.at(3 * time.Hour)
		_, offlineSince := env.presence(id)
		env.check(offlineSince.IsZero(), "offline since = %v, want none", offlineSince)
		env.check(env.writes.Load() == 0, "last call writes = %d, want 0", env.writes.Load())
	})
}

// TestPresenceIgnoresDowntime checks that the time the service was stopped does not count
// toward the offline period.
func TestPresenceIgnoresDowntime(t *testing.T) {
	t.Parallel()
	run := newPresenceRun(t, Options{OfflineAfter: 30 * time.Minute})
	var id SessionID
	var last time.Time
	run.serve(func(env *presenceEnv) {
		id = env.seedSession("alpha", "key-alpha", "acme/app")
		last = env.call("key-alpha")
		env.at(25 * time.Minute)
		env.checkPresence(id, last, time.Time{})
	})
	if t.Failed() {
		return
	}
	run.clock.Advance(3 * time.Hour)
	run.serve(func(env *presenceEnv) {
		started := env.clock.Now()
		env.at(29 * time.Minute)
		env.checkPresence(id, last, time.Time{})
		env.at(time.Minute)
		env.checkPresence(id, last, started.Add(30*time.Minute))
	})
}

// TestPresenceMarkSurvivesRestart checks that an offline mark stays after a restart and is
// cleared by the first successful call after it.
func TestPresenceMarkSurvivesRestart(t *testing.T) {
	t.Parallel()
	run := newPresenceRun(t, Options{OfflineAfter: 30 * time.Minute})
	var id SessionID
	var last time.Time
	run.serve(func(env *presenceEnv) {
		id = env.seedSession("alpha", "key-alpha", "acme/app")
		last = env.call("key-alpha")
		env.at(30 * time.Minute)
		env.checkPresence(id, last, last.Add(30*time.Minute))
	})
	if t.Failed() {
		return
	}
	run.clock.Advance(time.Hour)
	run.serve(func(env *presenceEnv) {
		env.checkPresence(id, last, last.Add(30*time.Minute))
		env.at(5 * time.Minute)
		got, err := env.svc.ByName(env.db, "alpha")
		env.noErr(err, "ByName")
		env.check(got.OfflineSince.Equal(last.Add(30*time.Minute)), "OfflineSince after restart = %v, want %v", got.OfflineSince, last.Add(30*time.Minute))
		back := env.call("key-alpha")
		env.checkPresence(id, back, time.Time{})
	})
}

// TestPresenceCallClearsMark checks that a successful call from an offline session clears
// the mark and saves the call time before the next round is due.
func TestPresenceCallClearsMark(t *testing.T) {
	t.Parallel()
	newPresenceRun(t, Options{OfflineAfter: 30 * time.Minute}).serve(func(env *presenceEnv) {
		id := env.seedSession("alpha", "key-alpha", "acme/app")
		last := env.call("key-alpha")
		env.at(31 * time.Minute)
		env.checkPresence(id, last, last.Add(30*time.Minute))
		env.clock.Advance(presenceEvery / 2)
		back := env.call("key-alpha")
		env.checkPresence(id, back, time.Time{})
		env.at(time.Minute)
		env.checkPresence(id, back, time.Time{})
	})
}

// TestPresenceReconnectClearsMark checks that registering the name of an offline session, or
// renaming it with from, from a new process clears the mark and saves the call time within
// the call itself; the presence work is stopped first so that no round can do it.
func TestPresenceReconnectClearsMark(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{name: "register", tool: "session.register", args: map[string]any{"name": "alpha"}, want: "alpha"},
		{name: "rename with from", tool: "session.rename", args: map[string]any{"to": "beta", "from": "alpha", "takeover": true}, want: "beta"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			newPresenceRun(t, Options{OfflineAfter: 30 * time.Minute}).serve(func(env *presenceEnv) {
				id := env.seedSession("alpha", "key-alpha", "")
				last := env.call("key-alpha")
				env.at(30 * time.Minute)
				env.checkPresence(id, last, last.Add(30*time.Minute))
				env.clock.Advance(presenceEvery / 2)
				env.svc.presence.Stop()
				text, isError := env.callTool(tc.tool, bodyArgs(tc.args), "key-alpha-2")
				env.check(!isError, "%s from a new process failed: %s", tc.tool, text)
				env.checkPresence(id, env.clock.Now(), time.Time{})
				got, err := env.svc.ByName(env.db, tc.want)
				env.noErr(err, "ByName")
				env.check(got.ID == id, "%s resolves to session %d, want %d", tc.want, got.ID, id)
			})
		})
	}
}

// TestPresenceReconnectWithoutPresenceWork checks that with zero Options.OfflineAfter a
// registration that takes a record over from a new process clears its saved offline mark
// and leaves its last call time as it was.
func TestPresenceReconnectWithoutPresenceWork(t *testing.T) {
	t.Parallel()
	newPresenceRun(t, Options{}).serve(func(env *presenceEnv) {
		old := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
		id := env.seedSession("alpha", "key-alpha", "")
		env.noErr(env.db.Exec(`UPDATE sessions SET last_call_at = ?, offline_since = ? WHERE id = ?`, old, old.Add(30*time.Minute), int64(id)).Error, "mark alpha offline")
		text, isError := env.callTool("session.register", bodyArgs(map[string]any{"name": "alpha"}), "key-alpha-2")
		env.check(!isError, "register alpha from a new process failed: %s", text)
		env.checkPresence(id, old, time.Time{})
	})
}

// TestPresenceSkipsRetired checks that a retired record is not marked offline, and that a
// call which succeeded just before its offline record was retired neither clears the mark
// nor saves its time, in the middleware or in a round.
func TestPresenceSkipsRetired(t *testing.T) {
	t.Parallel()
	newPresenceRun(t, Options{OfflineAfter: 30 * time.Minute}).serve(func(env *presenceEnv) {
		old := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
		alpha := env.seedSession("alpha", "key-alpha", "acme/app")
		env.noErr(env.db.Exec(`UPDATE sessions SET last_call_at = ?, offline_since = ? WHERE id = ?`, old, nil, int64(alpha)).Error, "set alpha presence")
		retireSessionRow(t, env.db, retireSeed{id: alpha, at: old.Add(time.Hour), placeholder: "retired-alpha"})

		beta := env.seedSession("beta", "key-beta", "acme/app")
		last := env.call("key-beta")
		env.at(30 * time.Minute)
		env.checkPresence(beta, last, last.Add(30*time.Minute))
		retireSessionRow(t, env.db, retireSeed{id: beta, at: env.clock.Now(), placeholder: "retired-beta"})
		env.clock.Advance(time.Second)
		env.noErr(env.svc.noteSuccess(t.Context(), "key-beta"), "note the call made before beta was retired")
		env.checkPresence(beta, last, last.Add(30*time.Minute))

		env.at(time.Minute)
		env.checkPresence(alpha, old, time.Time{})
		env.checkPresence(beta, last, last.Add(30*time.Minute))
	})
}

// TestPresenceCountsOnlySuccessfulCalls checks that failed calls and telemetry lookups by
// key do not count as calls.
func TestPresenceCountsOnlySuccessfulCalls(t *testing.T) {
	t.Parallel()
	newPresenceRun(t, Options{OfflineAfter: 30 * time.Minute}).serve(func(env *presenceEnv) {
		id := env.seedSession("alpha", "key-alpha", "acme/app")
		text, isError := env.callTool("testtool.fail", bodyArgs(nil), "key-alpha")
		env.requireProblem(text, isError, "urn:devflow:unknown-project", 404)
		if _, _, err := env.svc.ByKey(env.db, "key-alpha"); err != nil {
			env.check(false, "ByKey: %v", err)
		}
		env.round()
		env.checkPresence(id, time.Time{}, time.Time{})
		env.check(env.writes.Load() == 0, "writes after failed calls = %d, want 0", env.writes.Load())
	})
}

// TestPresenceGuardReplayNotCounted checks that the guard replays of an event
// subscription do not count as calls.
func TestPresenceGuardReplayNotCounted(t *testing.T) {
	runGuardReplayAssembly(t, func(env *guardReplayEnv) {
		p := &presenceEnv{assemblyEnv: env.assemblyEnv}
		p.waitIdle()
		id := env.seedSession("alpha", "key-alpha", "acme/app")
		client := &eventsclient.Client{
			URL:    "http://" + env.address + "/mcp",
			Header: nethttp.Header{sessionHeader: {"key-alpha"}},
		}
		sub, err := client.Stream(t.Context(), eventsclient.StreamRequest{Name: guardReplayEventName})
		env.noErr(err, "open guard subscription")
		defer func() { _ = sub.Close() }()
		env.probe.wait(t, 1)
		p.round()
		p.checkPresence(id, time.Time{}, time.Time{})

		last := p.call("key-alpha")
		p.round()
		p.checkPresence(id, last, time.Time{})
	})
}

// TestPresenceSavesOnStop checks that stopping the module saves the call times no round
// has saved yet.
func TestPresenceSavesOnStop(t *testing.T) {
	t.Parallel()
	run := newPresenceRun(t, Options{OfflineAfter: 30 * time.Minute})
	var id SessionID
	var last time.Time
	run.serve(func(env *presenceEnv) {
		id = env.seedSession("alpha", "key-alpha", "acme/app")
		last = env.call("key-alpha")
		env.checkPresence(id, time.Time{}, time.Time{})
	})
	if t.Failed() {
		return
	}
	run.serve(func(env *presenceEnv) {
		env.checkPresence(id, last, time.Time{})
	})
}

// TestPresenceRoundWithoutWritesTakesNoWriteLock checks that a round with nothing to save or
// mark finishes while another connection holds the write lock.
func TestPresenceRoundWithoutWritesTakesNoWriteLock(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	f.svc.offlineAfter = 30 * time.Minute
	f.svc.presenceOn = true
	f.svc.startedAt = f.clock.Now()
	insertSession(t, f.db, sessionSeed{name: "alpha", key: "key-alpha"})
	pool, err := f.db.DB()
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	conn, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatalf("connection: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("take the write lock: %v", err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") }()
	if err := f.svc.presenceRound(t.Context()); err != nil {
		t.Fatalf("round while another connection holds the write lock: %v", err)
	}
}

// TestPresenceStartLoadsOfflineMarks checks that Start reads the offline marks before the
// first round, so a session that calls before that round has its mark cleared at once.
func TestPresenceStartLoadsOfflineMarks(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	f.svc.offlineAfter = 30 * time.Minute
	f.svc.presenceOn = true
	id := insertSession(t, f.db, sessionSeed{name: "alpha", key: "key-alpha"})
	since := f.clock.Now().Add(-time.Hour)
	if err := f.db.Exec(`UPDATE sessions SET last_call_at = ?, offline_since = ? WHERE id = ?`, since.Add(-30*time.Minute), since, int64(id)).Error; err != nil {
		t.Fatalf("mark alpha offline: %v", err)
	}
	f.svc.presence.Stop()
	f.svc.startPresence(t.Context())
	f.clock.Advance(time.Second)
	if err := f.svc.noteSuccess(t.Context(), "key-alpha"); err != nil {
		t.Fatalf("noteSuccess: %v", err)
	}
	got, err := f.svc.ByName(f.db, "alpha")
	if err != nil {
		t.Fatalf("ByName: %v", err)
	}
	if !got.LastCallAt.Equal(f.clock.Now()) || !got.OfflineSince.IsZero() {
		t.Fatalf("alpha presence = (last call %v, offline since %v), want (%v, none)", got.LastCallAt, got.OfflineSince, f.clock.Now())
	}
}

// TestPresenceStartsFromStartForOldRecords checks that a record without a saved call is
// marked offline only after the offline period has passed since the service started.
func TestPresenceStartsFromStartForOldRecords(t *testing.T) {
	t.Parallel()
	newPresenceRun(t, Options{OfflineAfter: 30 * time.Minute}).serve(func(env *presenceEnv) {
		started := env.clock.Now()
		id := env.seedSession("alpha", "key-alpha", "acme/app")
		env.at(29 * time.Minute)
		env.checkPresence(id, time.Time{}, time.Time{})
		env.at(time.Minute)
		env.checkPresence(id, time.Time{}, started.Add(30*time.Minute))
	})
}
