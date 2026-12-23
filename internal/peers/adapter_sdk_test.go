package peers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"

	peersdk "github.com/wangzw/peers/pkg/peers"
)

func TestSDKAdapterConfigDefaults(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	clientOpts := sdkClientOptions(logger)
	if clientOpts.Dial != nil {
		t.Error("client options set Dial; want the SDK default Broker selection")
	}
	if clientOpts.Connector != nil {
		t.Error("client options set Connector; want the SDK default Broker selection")
	}
	if clientOpts.Logger != logger {
		t.Error("client options did not keep the provided logger")
	}

	agentOpts := sdkAgentOptions(gatewayCallbacks{})
	if agentOpts.Name != "devflow-service" {
		t.Errorf("agent name = %q, want %q", agentOpts.Name, "devflow-service")
	}
	if agentOpts.StableID != "devflow-service" {
		t.Errorf("agent stable ID = %q, want %q", agentOpts.StableID, "devflow-service")
	}
	if agentOpts.Store != nil {
		t.Error("agent options set Store; want nil")
	}
	if len(agentOpts.Topics) != 0 {
		t.Errorf("agent options preset topics %v; want none", agentOpts.Topics)
	}
	if agentOpts.InboxSocketPath != "" {
		t.Errorf("agent options set inbox socket path %q", agentOpts.InboxSocketPath)
	}
	if agentOpts.Session != nil {
		t.Error("agent options set Session; want a plain agent")
	}
	if agentOpts.SessionMemory != nil {
		t.Error("agent options set SessionMemory; want none")
	}
	if agentOpts.OnMembership != nil {
		t.Error("agent options set OnMembership; peers must not rely on it")
	}
	if agentOpts.OnRegistered == nil {
		t.Error("agent options did not wire OnRegistered")
	}
	if agentOpts.OnState == nil {
		t.Error("agent options did not wire OnState")
	}
}

func TestSDKAdapterCallbacks(t *testing.T) {
	t.Run("registered passes the completion context", func(t *testing.T) {
		type key struct{}
		var got context.Context
		opts := sdkAgentOptions(gatewayCallbacks{
			Registered: func(ctx context.Context) {
				got = ctx
			},
		})
		ctx := context.WithValue(context.Background(), key{}, "registration")
		opts.OnRegistered(ctx, nil, true, false)
		if got == nil || got.Value(key{}) != "registration" {
			t.Fatalf("OnRegistered callback got context %v, want the completion context", got)
		}
	})

	t.Run("disconnected runs when leaving registered", func(t *testing.T) {
		var disconnects int
		opts := sdkAgentOptions(gatewayCallbacks{
			Disconnected: func() { disconnects++ },
		})
		opts.OnState(peersdk.State{Phase: peersdk.Connecting})
		if disconnects != 0 {
			t.Fatalf("disconnects before registration = %d, want 0", disconnects)
		}
		opts.OnState(peersdk.State{Phase: peersdk.Registered})
		if disconnects != 0 {
			t.Fatalf("disconnects on registration = %d, want 0", disconnects)
		}
		opts.OnState(peersdk.State{Phase: peersdk.Connecting})
		if disconnects != 1 {
			t.Fatalf("disconnects after leaving registered = %d, want 1", disconnects)
		}
		opts.OnState(peersdk.State{Phase: peersdk.Refused})
		if disconnects != 1 {
			t.Fatalf("disconnects on refused while connecting = %d, want 1", disconnects)
		}
	})

	for _, tc := range []struct {
		name string
		err  error
	}{
		{
			name: "wrapped sentinel",
			err:  fmt.Errorf("hello: %w", peersdk.ErrVersionMismatch),
		},
		{
			name: "error code",
			err:  &peersdk.Error{Code: peersdk.CodeVersionMismatch, Message: "mismatch"},
		},
	} {
		t.Run("version mismatch from "+tc.name, func(t *testing.T) {
			var mismatches int
			opts := sdkAgentOptions(gatewayCallbacks{
				VersionMismatch: func() { mismatches++ },
			})
			opts.OnState(peersdk.State{Phase: peersdk.Connecting, Err: tc.err})
			if mismatches != 1 {
				t.Fatalf("version mismatch callbacks = %d, want 1", mismatches)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		state peersdk.State
	}{
		{name: "ordinary error", state: peersdk.State{Phase: peersdk.Connecting, Err: errors.New("connection refused")}},
		{name: "other SDK error", state: peersdk.State{Phase: peersdk.Connecting, Err: &peersdk.Error{Code: peersdk.CodeBusy, Message: "busy"}}},
		{name: "registered without error", state: peersdk.State{Phase: peersdk.Registered}},
	} {
		t.Run("non-mismatch state does not call VersionMismatch/"+tc.name, func(t *testing.T) {
			var mismatches int
			opts := sdkAgentOptions(gatewayCallbacks{
				VersionMismatch: func() { mismatches++ },
			})
			opts.OnState(tc.state)
			if mismatches != 0 {
				t.Fatalf("version mismatch callbacks = %d, want 0", mismatches)
			}
		})
	}

	t.Run("nil callbacks are safe", func(t *testing.T) {
		opts := sdkAgentOptions(gatewayCallbacks{})
		opts.OnRegistered(context.Background(), nil, true, false)
		opts.OnState(peersdk.State{Phase: peersdk.Connecting, Err: peersdk.ErrVersionMismatch})
	})
}

func TestSDKAdapterDiscardsMessages(t *testing.T) {
	handler := sdkHandler()
	messages := []peersdk.Message{
		{ID: "m1", From: "agent@broker#abc", Text: "sensitive body"},
		{ID: "m2", From: "other@broker#def", Text: "second body"},
	}
	for _, message := range messages {
		if got := handler.Deliver(context.Background(), message); got != peersdk.Accepted {
			t.Errorf("Deliver(%q) = %v, want Accepted", message.ID, got)
		}
	}
}

func TestSDKAdapterBeforeRegisterAndClose(t *testing.T) {
	gateway := newSDKGateway(nil)
	if err := gateway.Join(context.Background(), "devflow-0123456789abcdef"); !errors.Is(err, ErrNotRegistered) {
		t.Errorf("Join before Register = %v, want ErrNotRegistered", err)
	}
	if _, err := gateway.ListTopic(context.Background(), "devflow-0123456789abcdef"); !errors.Is(err, ErrNotRegistered) {
		t.Errorf("ListTopic before Register = %v, want ErrNotRegistered", err)
	}
	if err := gateway.Send(context.Background(), "agent@broker#abc", "text"); !errors.Is(err, ErrNotRegistered) {
		t.Errorf("Send before Register = %v, want ErrNotRegistered", err)
	}
	if err := gateway.Close(); err != nil {
		t.Errorf("Close before Register = %v, want nil", err)
	}
	if err := gateway.Close(); err != nil {
		t.Errorf("second Close = %v, want nil", err)
	}
}

func TestSDKErrorMapping(t *testing.T) {
	sentinels := []struct {
		name string
		sdk  error
		want error
	}{
		{name: "not_found", sdk: &peersdk.Error{Code: peersdk.CodeNotFound, Message: "no agent"}, want: ErrNotFound},
		{name: "not_visible", sdk: &peersdk.Error{Code: peersdk.CodeNotVisible, Message: "not visible"}, want: ErrNotVisible},
		{name: "inbox_unwritable", sdk: &peersdk.Error{Code: peersdk.CodeInboxUnwritable, Message: "unwritable"}, want: ErrInboxUnwritable},
		{name: "not_registered", sdk: &peersdk.Error{Code: peersdk.CodeNotRegistered, Message: "not registered"}, want: ErrNotRegistered},
	}
	all := []error{ErrNotRegistered, ErrNotFound, ErrNotVisible, ErrInboxUnwritable}
	for _, tc := range sentinels {
		t.Run(tc.name, func(t *testing.T) {
			for _, err := range []error{tc.sdk, fmt.Errorf("send failed: %w", tc.sdk)} {
				got := mapSendError(err)
				if !errors.Is(got, tc.want) {
					t.Errorf("mapSendError(%v) = %v, want errors.Is %v", err, got, tc.want)
				}
				for _, other := range all {
					if other != tc.want && errors.Is(got, other) {
						t.Errorf("mapSendError(%v) also matches %v", err, other)
					}
				}
			}
		})
	}

	t.Run("nil", func(t *testing.T) {
		if got := mapSendError(nil); got != nil {
			t.Errorf("mapSendError(nil) = %v, want nil", got)
		}
	})

	t.Run("other SDK error preserves errors.Is", func(t *testing.T) {
		orig := &peersdk.Error{Code: peersdk.CodeBusy, Message: "busy"}
		got := mapSendError(orig)
		if !errors.Is(got, orig) {
			t.Error("wrapped error does not match the original SDK error")
		}
		if !errors.Is(got, peersdk.ErrBusy) {
			t.Error("wrapped error does not match the SDK sentinel for its code")
		}
		for _, sentinel := range all {
			if errors.Is(got, sentinel) {
				t.Errorf("other SDK error mapped to %v", sentinel)
			}
		}
	})

	t.Run("ordinary error preserves errors.Is", func(t *testing.T) {
		orig := errors.New("network down")
		got := mapSendError(orig)
		if !errors.Is(got, orig) {
			t.Error("wrapped error does not match the original error")
		}
		if got == orig {
			t.Error("ordinary error was not wrapped")
		}
	})

	t.Run("context cancellation preserved", func(t *testing.T) {
		for _, orig := range []error{
			fmt.Errorf("the send was not made: %w", context.Canceled),
			context.DeadlineExceeded,
		} {
			got := mapSendError(orig)
			if !errors.Is(got, orig) {
				t.Errorf("mapped error does not preserve %v", orig)
			}
			for _, sentinel := range all {
				if errors.Is(got, sentinel) {
					t.Errorf("context error mapped to %v", sentinel)
				}
			}
		}
	})
}

func TestSDKErrorListMapping(t *testing.T) {
	if got := mapListError(nil); got != nil {
		t.Errorf("mapListError(nil) = %v, want nil", got)
	}
	if got := mapListError(&peersdk.Error{Code: peersdk.CodeNotRegistered}); !errors.Is(got, ErrNotRegistered) {
		t.Errorf("mapListError(not_registered) = %v, want ErrNotRegistered", got)
	}
	orig := &peersdk.Error{Code: peersdk.CodeBusy, Message: "busy"}
	got := mapListError(orig)
	if !errors.Is(got, orig) || !errors.Is(got, peersdk.ErrBusy) {
		t.Errorf("mapListError(%v) = %v, want the original error preserved", orig, got)
	}
	if errors.Is(got, ErrNotFound) {
		t.Error("non-registration list error mapped to a send sentinel")
	}
	if got := mapListError(context.Canceled); !errors.Is(got, context.Canceled) {
		t.Errorf("mapListError(context.Canceled) = %v, want context.Canceled preserved", got)
	}
}
