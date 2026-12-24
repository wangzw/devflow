package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/config"
	cfgjson "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/mcp"
	"github.com/vislake/speed/pkg/mcp/events"
	"github.com/vislake/speed/pkg/mcp/eventsclient"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const (
	stateGuardEventsModuleName = "test-state-guard-events"
	stateGuardEventName        = "test.state.guard"
)

type stateGuardTestSource struct {
	opened chan *stateGuardTestStream
}

func newStateGuardTestSource() *stateGuardTestSource {
	return &stateGuardTestSource{opened: make(chan *stateGuardTestStream, 4)}
}

func (s *stateGuardTestSource) Open(context.Context, events.Caller, json.RawMessage) (events.Stream, error) {
	stream := newStateGuardTestStream()
	s.opened <- stream
	return stream, nil
}

func (s *stateGuardTestSource) waitOpened(t *testing.T) *stateGuardTestStream {
	t.Helper()
	select {
	case stream := <-s.opened:
		return stream
	case <-time.After(5 * time.Second):
		t.Fatal("test event source did not open a stream")
		return nil
	}
}

type stateGuardTestStream struct {
	changed   chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
}

func newStateGuardTestStream() *stateGuardTestStream {
	return &stateGuardTestStream{
		changed: make(chan struct{}),
		closed:  make(chan struct{}),
	}
}

func (s *stateGuardTestStream) Latest(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "0", nil
}

func (s *stateGuardTestStream) Read(ctx context.Context, _ string, _ time.Time) (events.Page, error) {
	if err := ctx.Err(); err != nil {
		return events.Page{}, err
	}
	return events.Page{Cursor: "0"}, nil
}

func (s *stateGuardTestStream) Changed() <-chan struct{} {
	return s.changed
}

func (s *stateGuardTestStream) Close() {
	s.closeOnce.Do(func() {
		close(s.closed)
	})
}

func stateGuardEventsModule(source events.Source) core.Module {
	typ := events.Type{
		Name:        stateGuardEventName,
		Title:       "Test state guard notice",
		Description: "Test-only event type guarded by the notify.state operation.",
		Servers:     []string{"devflow"},
		Arguments:   json.RawMessage(`{"type":"object"}`),
		Payload:     json.RawMessage(`{"type":"object"}`),
		Guard:       stateOperationID,
	}
	return core.Module{
		Name: stateGuardEventsModuleName,
		Requires: []core.Requirement{
			{Token: (*events.Registry)(nil)},
		},
		Resources: []any{typ},
		New: func(context.Context, *core.Registry) (any, error) {
			return struct{}{}, nil
		},
		Init: func(_ context.Context, reg *core.Registry, instance any) error {
			if _, ok := instance.(struct{}); !ok {
				return nil
			}
			registry, err := core.Resolve[events.Registry](reg)
			if err != nil {
				return err
			}
			return registry.Register(stateGuardEventName, source)
		},
	}
}

func withStateGuardHTTPAssembly(
	t *testing.T,
	clk *testclock.Clock,
	assembly *notifyAssembly,
	sess *fakeSession,
	peer *fakePeers,
	source *stateGuardTestSource,
	action func(address string, dispatcher speedhttp.Dispatcher),
) {
	t.Helper()
	handle := assembly.DB
	reg := core.New()
	reg.Register(config.Module())
	reg.Register(cfgjson.Module())
	reg.Register(speedhttp.Module())
	reg.Register(mcp.Module())
	reg.Register(testProviderModule("test-db", (*db.Database)(nil), &fakeDatabase{handle: handle}))
	reg.Register(testProviderModule("test-external", (*external.Service)(nil), &fakeExternal{}))
	reg.Register(testProviderModule("test-session", (*session.Service)(nil), sess))
	reg.Register(testProviderModule("test-ledger", (*ledger.Service)(nil), &fakeLedger{}))
	registerChangelogProviders(reg, assembly)
	participants := []string{
		ModuleName, speedhttp.ModuleName, mcp.ModuleName,
		"test-db", "test-external", "test-session", "test-ledger",
		"test-changelog",
		"events-tool-config", stateGuardEventsModuleName,
	}
	if peer != nil {
		reg.Register(testProviderModule("test-peers", (*peers.Service)(nil), peer))
		participants = append(participants, "test-peers")
	}
	reg.Register(eventsToolConfigModule(t))
	reg.Register(stateGuardEventsModule(source))
	reg.Register(Module(Options{Clock: clk, Retention: time.Hour}))

	reader, err := config.Load(t.Context(), reg, nil)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	reg.Supply(reader, config.ModuleName)

	err = reg.Drive(t.Context(), core.Drive{
		Depth:        core.StageServe,
		Participants: participants,
		Action: func(ctx context.Context, reg *core.Registry) error {
			router, resolveErr := core.Resolve[speedhttp.Router](reg)
			if resolveErr != nil {
				return resolveErr
			}
			addresses, ok := router.(speedhttp.ListenerAddresses)
			if !ok {
				return fmt.Errorf("http router %T does not report listener addresses", router)
			}
			address, resolveErr := addresses.ListenAddr("main")
			if resolveErr != nil {
				return resolveErr
			}
			dispatcher, resolveErr := core.Resolve[speedhttp.Dispatcher](reg)
			if resolveErr != nil {
				return resolveErr
			}
			action(address, dispatcher)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Drive: %v", err)
	}
}

// TestNotifyStateGuardFoundByMCPInit checks that mcp Init finds the notify.state
// guard through the notify module's own OpenAPI spec: a test-only event type
// guarded by notify.state assembles without ErrInvalidEventType, and
// tools/list neither lists notify.state nor drops notify.events.
func TestNotifyStateGuardFoundByMCPInit(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(7, "engineer-1")
	source := newStateGuardTestSource()

	withStateGuardHTTPAssembly(t, f.clock, f.assembly, f.session, nil, source, func(_ string, dispatcher speedhttp.Dispatcher) {
		listResponse := eventsToolMCPRPC(t, dispatcher, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/list",
			"params":  map[string]any{},
		})
		var listed struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(listResponse.Result, &listed); err != nil {
			t.Fatalf("decode tools/list: %v; result %s", err, listResponse.Result)
		}
		var sawEvents, sawState bool
		for _, tool := range listed.Tools {
			switch tool.Name {
			case "notify.events":
				sawEvents = true
			case "notify.state":
				sawState = true
			}
		}
		if sawState {
			t.Errorf("tools/list lists notify.state: %+v", listed.Tools)
		}
		if !sawEvents {
			t.Errorf("tools/list lacks notify.events: %+v", listed.Tools)
		}
	})
}

// TestNotifyStateGuardReplayResponses checks the guard replay path requested
// by a test event subscription: an identified session opens, refused
// identifiers return -32024 with the problem type as data.reason (including
// taken-over without becoming an internal error), notify_reads and
// notification_recipients keep their exact rows, and no wake is sent.
func TestNotifyStateGuardReplayResponses(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(7, "engineer-1")
	peer := newFakePeers(f.clock)
	peer.SetRegistered(true)
	now := f.clock.Now()
	seedWakeNotice(t, f.db, now.Add(-time.Minute), 7)
	if err := f.db.Exec(
		`INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)`,
		int64(7), now,
	).Error; err != nil {
		t.Fatalf("seed notify_reads: %v", err)
	}
	source := newStateGuardTestSource()

	withStateGuardHTTPAssembly(t, f.clock, f.assembly, f.session, peer, source, func(address string, _ speedhttp.Dispatcher) {
		endpoint := "http://" + address + "/mcp"
		currentClient := &eventsclient.Client{
			URL:    endpoint,
			Header: http.Header{"Devflow-Session": {"session-key-current"}},
		}

		beforeReads := stateTableRows(t, f.db, "notify_reads", "session_id")
		beforeRecipients := stateTableRows(t, f.db, "notification_recipients", "session_id, number")

		sub, err := currentClient.Stream(t.Context(), eventsclient.StreamRequest{Name: stateGuardEventName})
		if err != nil {
			t.Fatalf("open subscription for current session: %v", err)
		}
		if sub == nil {
			t.Fatal("open subscription for current session returned nil subscription")
		}
		defer func() { _ = sub.Close() }()
		stream := source.waitOpened(t)
		if err := sub.Close(); err != nil {
			t.Fatalf("close subscription: %v", err)
		}
		select {
		case <-stream.closed:
		case <-time.After(5 * time.Second):
			t.Fatal("test event source stream was not closed after the subscription closed")
		}

		if got := stateTableRows(t, f.db, "notify_reads", "session_id"); !reflect.DeepEqual(got, beforeReads) {
			t.Errorf("notify_reads changed after guard replay:\nbefore %+v\nafter  %+v", beforeReads, got)
		}
		if got := stateTableRows(t, f.db, "notification_recipients", "session_id, number"); !reflect.DeepEqual(got, beforeRecipients) {
			t.Errorf("notification_recipients changed after guard replay:\nbefore %+v\nafter  %+v", beforeRecipients, got)
		}
		if peer.SendCalls() != 0 {
			t.Errorf("wake sends after guard replay = %d, want 0", peer.SendCalls())
		}

		refused := func(name string, client *eventsclient.Client, wantReason string) {
			t.Helper()
			readsBefore := stateTableRows(t, f.db, "notify_reads", "session_id")
			recipientsBefore := stateTableRows(t, f.db, "notification_recipients", "session_id, number")
			sub, err := client.Stream(t.Context(), eventsclient.StreamRequest{Name: stateGuardEventName})
			if err == nil {
				if sub != nil {
					_ = sub.Close()
				}
				t.Fatalf("%s: subscription opened, want refusal", name)
			}
			requireStateGuardRefusal(t, name, err, wantReason)
			select {
			case <-source.opened:
				t.Errorf("%s: test event source opened on a refused subscription", name)
			default:
			}
			if got := stateTableRows(t, f.db, "notify_reads", "session_id"); !reflect.DeepEqual(got, readsBefore) {
				t.Errorf("%s: notify_reads changed:\nbefore %+v\nafter  %+v", name, readsBefore, got)
			}
			if got := stateTableRows(t, f.db, "notification_recipients", "session_id, number"); !reflect.DeepEqual(got, recipientsBefore) {
				t.Errorf("%s: notification_recipients changed:\nbefore %+v\nafter  %+v", name, recipientsBefore, got)
			}
		}

		f.session.setRequireErr(apperr.New(apperr.NoSessionKey, "missing session key"))
		refused("missing identifier", &eventsclient.Client{URL: endpoint}, "urn:devflow:no-session-key")

		f.session.setRequireErr(apperr.New(apperr.NotRegistered, "session is not registered"))
		refused("unknown identifier", &eventsclient.Client{
			URL:    endpoint,
			Header: http.Header{"Devflow-Session": {"session-key-unregistered"}},
		}, "urn:devflow:not-registered")

		f.session.setRequireErr(apperr.New(apperr.TakenOver, "session key was taken over"))
		refused("taken-over identifier", &eventsclient.Client{
			URL:    endpoint,
			Header: http.Header{"Devflow-Session": {"session-key-taken-over"}},
		}, "urn:devflow:taken-over")
		f.session.setRequireErr(nil)

		if got := f.session.requireCallCount(); got != 4 {
			t.Errorf("Require calls = %d, want 4", got)
		}
		if peer.SendCalls() != 0 {
			t.Errorf("wake sends after refused guard replays = %d, want 0", peer.SendCalls())
		}
	})
}

func requireStateGuardRefusal(t *testing.T, name string, err error, wantReason string) {
	t.Helper()
	var rpcErr *eventsclient.RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("%s: Stream error = %v (%T), want *eventsclient.RPCError", name, err, err)
	}
	if rpcErr.Code != eventsclient.CodeForbidden {
		t.Fatalf("%s: refusal code = %d, want %d (-32024); message %q", name, rpcErr.Code, eventsclient.CodeForbidden, rpcErr.Message)
	}
	if rpcErr.Status != http.StatusOK {
		t.Errorf("%s: refusal HTTP status = %d, want 200", name, rpcErr.Status)
	}
	if wantReason == "" {
		return
	}
	var data struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(rpcErr.Data, &data); err != nil {
		t.Fatalf("%s: decode refusal data %s: %v", name, rpcErr.Data, err)
	}
	if data.Reason != wantReason {
		t.Errorf("%s: refusal reason = %q, want %q", name, data.Reason, wantReason)
	}
}
