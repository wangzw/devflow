package notify

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
)

func publishWakeNotice(t *testing.T, m *module, db *gorm.DB, to ...session.SessionID) int64 {
	t.Helper()
	var number int64
	err := dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
		var publishErr error
		number, publishErr = m.Publish(tx, Notice{
			Event:      recipients.EventUnitLanded,
			Text:       "committed notification",
			Recipients: to,
		})
		return publishErr
	})
	if err != nil {
		t.Fatalf("publish notification: %v", err)
	}
	return number
}

// TestWakeExecutorChanged checks a committed publish wakes the executor within
// a poll interval, batched commits keep the largest recipient numbers, a
// standalone log entry reads without spinning and the loop stays responsive,
// and Stop cancels and joins the Changed watcher.
func TestWakeExecutorChanged(t *testing.T) {
	t.Run("committed publish wakes once", func(t *testing.T) {
		env := newWakeTestEnv(t)
		env.start(t)

		started := time.Now()
		number := publishWakeNotice(t, env.mod, env.db, 7)
		signals := nextWakeSignals(t, env.signals)
		elapsed := time.Since(started)
		if elapsed > time.Second {
			t.Fatalf("Changed wake took %v, want well below the minute self-read", elapsed)
		}
		requireWakeSignals(t, signals, map[session.SessionID]int64{7: number})
		waitWakeFor(t, "executor idle after Changed wake", env.mod.Idle)
		requireNoWakeSignals(t, env.signals)
		if got := env.scannedMax(); got != number {
			t.Fatalf("scanned max = %d, want %d", got, number)
		}
	})

	t.Run("batched commits merge without missing max", func(t *testing.T) {
		env := newWakeTestEnv(t)
		env.start(t)

		var first, second, third int64
		err := dbtx.Write(t.Context(), env.db, func(tx *gorm.DB) error {
			var err error
			first, err = env.mod.Publish(tx, Notice{
				Event:      recipients.EventUnitLanded,
				Text:       "first",
				Recipients: []session.SessionID{1, 2},
			})
			if err != nil {
				return err
			}
			second, err = env.mod.Publish(tx, Notice{
				Event:      recipients.EventUnitLanded,
				Text:       "second",
				Recipients: []session.SessionID{1},
			})
			if err != nil {
				return err
			}
			third, err = env.mod.Publish(tx, Notice{
				Event:      recipients.EventUnitLanded,
				Text:       "third",
				Recipients: []session.SessionID{2, 3},
			})
			return err
		})
		if err != nil {
			t.Fatalf("publish batch: %v", err)
		}
		if !(first < second && second < third) {
			t.Fatalf("batch numbers = %d, %d, %d, want increasing", first, second, third)
		}

		requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{
			1: second,
			2: third,
			3: third,
		})
		waitWakeFor(t, "executor idle after batched commits", env.mod.Idle)
		requireNoWakeSignals(t, env.signals)
		if got := env.scannedMax(); got != third {
			t.Fatalf("scanned max = %d, want %d", got, third)
		}
	})

	t.Run("standalone log close does not loop or stop watcher", func(t *testing.T) {
		env := newWakeTestEnv(t)
		env.start(t)

		appendWakeRecord(t, env.mod.changelogLog, env.db, changelog.Record{
			Kind: recipients.EventUnitLanded,
			Data: json.RawMessage(`{"recipients":[7]}`),
		})
		time.Sleep(4 * notifyTestPollInterval)
		waitWakeFor(t, "executor idle after standalone log entry", env.mod.Idle)
		for range 10 {
			if !env.mod.Idle() {
				t.Fatal("executor spun after a log entry with no notification row")
			}
			time.Sleep(notifyTestPollInterval / 2)
		}
		requireNoWakeSignals(t, env.signals)

		number := publishWakeNotice(t, env.mod, env.db, 7)
		requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{7: number})
		waitWakeFor(t, "executor idle after later publish", env.mod.Idle)
	})

	t.Run("stop cancels watcher", func(t *testing.T) {
		env := newWakeTestEnv(t)
		env.start(t)

		stopped := make(chan struct{})
		go func() {
			env.mod.Stop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(wakeWaitLimit):
			t.Fatal("Stop did not cancel and wait for the Changed watcher")
		}
		if !env.mod.Idle() {
			t.Fatal("module Idle is false after Stop")
		}
		appendWakeRecord(t, env.mod.changelogLog, env.db, changelog.Record{
			Kind: recipients.EventUnitLanded,
		})
		time.Sleep(4 * notifyTestPollInterval)
		requireNoWakeSignals(t, env.signals)
		if !env.mod.Idle() {
			t.Fatal("module Idle is false after a commit following Stop")
		}
	})
}

// TestWakeExecutorLogChanged checks Changed is only a hint: log payload and
// positions do not become signals or notification content, and the executor
// reports committed notification rows by their table numbers.
func TestWakeExecutorLogChanged(t *testing.T) {
	env := newWakeTestEnv(t)
	env.start(t)

	appendWakeRecord(t, env.mod.changelogLog, env.db, changelog.Record{
		Kind: recipients.EventUnitLanded,
		Data: json.RawMessage(`{"recipients":[42],"text":"from-log"}`),
	})
	time.Sleep(4 * notifyTestPollInterval)
	waitWakeFor(t, "executor idle after log-only record", env.mod.Idle)
	requireNoWakeSignals(t, env.signals)

	number := seedWakeNotice(t, env.db, env.clk.Now(), 42)
	appendWakeRecord(t, env.mod.changelogLog, env.db, changelog.Record{
		Kind: recipients.EventUnitLanded,
		Data: json.RawMessage(`{"recipients":[]}`),
	})
	requireWakeSignals(t, nextWakeSignals(t, env.signals), map[session.SessionID]int64{42: number})
	waitWakeFor(t, "executor idle after table scan", env.mod.Idle)
	requireNoWakeSignals(t, env.signals)
	if got := env.scannedMax(); got != number {
		t.Fatalf("scanned max = %d, want notification row number %d", got, number)
	}
}
