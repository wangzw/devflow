package peers

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func TestSendUnregisteredAndUnavailableTopic(t *testing.T) {
	t.Run("not started", func(t *testing.T) {
		dir := t.TempDir()
		writeTestTopic(t, dir, deterministicTopic)
		clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		gw := newScriptedGateway()
		svc := testService(t, dir, clk, gw, nil, nil)

		if err := svc.Send(context.Background(), "member@broker#1", "hello"); !errors.Is(err, ErrNotRegistered) {
			t.Fatalf("Send() error = %v, want ErrNotRegistered", err)
		}
		if lists, sends := gw.callCounts(); lists != 0 || sends != 0 {
			t.Fatalf("gateway calls = (lists=%d, sends=%d), want none", lists, sends)
		}
	})

	t.Run("unavailable topic", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "missing")
		clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		gw := newScriptedGateway()
		svc := testService(t, dir, clk, gw, nil, nil)
		svc.Start()

		if err := svc.Send(context.Background(), "member@broker#1", "hello"); !errors.Is(err, ErrNotRegistered) {
			t.Fatalf("Send() error = %v, want ErrNotRegistered", err)
		}
		if lists, sends := gw.callCounts(); lists != 0 || sends != 0 {
			t.Fatalf("gateway calls = (lists=%d, sends=%d), want none", lists, sends)
		}
		svc.Stop()
	})
}

func TestSendErrorMappingAndSingleAttempt(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	clk := testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	gw := newScriptedGateway()
	logger, handler := newCaptureLogger()
	svc := testService(t, dir, clk, gw, logger, nil)
	startAndRegister(t, svc, gw.fakeGateway)
	defer svc.Stop()

	const (
		address = "secret-member@broker#1"
		body    = "secret message body"
	)

	sentinelCases := []struct {
		name string
		err  error
		want error
	}{
		{"not found", ErrNotFound, ErrNotFound},
		{"not visible", ErrNotVisible, ErrNotVisible},
		{"inbox unwritable", ErrInboxUnwritable, ErrInboxUnwritable},
		{"not registered", ErrNotRegistered, ErrNotRegistered},
		{"wrapped not found", fmt.Errorf("sdk: %w", ErrNotFound), ErrNotFound},
	}
	for _, tc := range sentinelCases {
		t.Run(tc.name, func(t *testing.T) {
			listsBefore, sendsBefore := gw.callCounts()
			gw.setSendFn(func(context.Context, string, string) error {
				return tc.err
			})
			err := svc.Send(context.Background(), address, body)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Send() error = %v, want errors.Is %v", err, tc.want)
			}
			listsAfter, sendsAfter := gw.callCounts()
			if sendsAfter-sendsBefore != 1 {
				t.Fatalf("gateway Send calls delta = %d, want 1", sendsAfter-sendsBefore)
			}
			if listsAfter != listsBefore {
				t.Fatalf("gateway ListTopic calls delta = %d, want 0", listsAfter-listsBefore)
			}
		})
	}

	t.Run("ordinary error wrapped and preserved", func(t *testing.T) {
		boom := errors.New("transport failed")
		gw.setSendFn(func(context.Context, string, string) error {
			return boom
		})
		listsBefore, sendsBefore := gw.callCounts()
		err := svc.Send(context.Background(), address, body)
		if !errors.Is(err, boom) {
			t.Fatalf("Send() error = %v, want errors.Is boom", err)
		}
		if errors.Unwrap(err) == nil {
			t.Fatalf("Send() error = %v, want wrapped error", err)
		}
		if errors.Is(err, ErrNotRegistered) {
			t.Fatalf("Send() error = %v, want ordinary error", err)
		}
		listsAfter, sendsAfter := gw.callCounts()
		if sendsAfter-sendsBefore != 1 || listsAfter != listsBefore {
			t.Fatalf("gateway calls delta = (lists=%d, sends=%d), want (0, 1)", listsAfter-listsBefore, sendsAfter-sendsBefore)
		}
	})

	t.Run("context canceled preserved", func(t *testing.T) {
		gw.setSendFn(func(ctx context.Context, _, _ string) error {
			return ctx.Err()
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := svc.Send(ctx, address, body)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Send() error = %v, want context.Canceled", err)
		}
	})

	t.Run("context deadline preserved", func(t *testing.T) {
		gw.setSendFn(func(ctx context.Context, _, _ string) error {
			return ctx.Err()
		})
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		err := svc.Send(ctx, address, body)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Send() error = %v, want context.DeadlineExceeded", err)
		}
	})

	t.Run("success sends once", func(t *testing.T) {
		gw.setSendFn(nil)
		listsBefore, sendsBefore := gw.callCounts()
		if err := svc.Send(context.Background(), address, body); err != nil {
			t.Fatalf("Send() error = %v", err)
		}
		listsAfter, sendsAfter := gw.callCounts()
		if sendsAfter-sendsBefore != 1 {
			t.Fatalf("gateway Send calls delta = %d, want 1", sendsAfter-sendsBefore)
		}
		if listsAfter != listsBefore {
			t.Fatalf("gateway ListTopic calls delta = %d, want 0", listsAfter-listsBefore)
		}
		sent := gw.sentMessages()
		last := sent[len(sent)-1]
		if last.address != address || last.text != body {
			t.Fatalf("last sent = %+v, want address %q and text %q", last, address, body)
		}
	})

	for _, rec := range handler.snapshot() {
		if strings.Contains(rec.msg, address) || strings.Contains(rec.msg, body) {
			t.Errorf("log message contains address or body: %q", rec.msg)
		}
		for key, value := range rec.attrs {
			if strings.Contains(value, address) || strings.Contains(value, body) {
				t.Errorf("log attr %s=%q contains address or body", key, value)
			}
		}
	}
}
