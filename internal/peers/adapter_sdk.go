package peers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	peersdk "github.com/wangzw/peers/pkg/peers"
)

const (
	agentName     = "devflow-service"
	agentStableID = "devflow-service"
)

// sdkGateway implements gateway with the peers SDK.
type sdkGateway struct {
	logger *slog.Logger

	mu     sync.Mutex
	client *peersdk.Client
	agent  *peersdk.Agent
}

var _ gateway = (*sdkGateway)(nil)

func newSDKGateway(logger *slog.Logger) gateway {
	return &sdkGateway{logger: logger}
}

func sdkClientOptions(logger *slog.Logger) peersdk.ClientOptions {
	return peersdk.ClientOptions{
		Program: "devflow",
		Logger:  logger,
	}
}

func sdkAgentOptions(callbacks gatewayCallbacks) peersdk.AgentOptions {
	var lastPhaseMu sync.Mutex
	lastPhase := peersdk.Phase(0)
	onState := func(state peersdk.State) {
		if state.Err != nil && errors.Is(state.Err, peersdk.ErrVersionMismatch) {
			if callbacks.VersionMismatch != nil {
				callbacks.VersionMismatch()
			}
		}
		lastPhaseMu.Lock()
		wasRegistered := lastPhase == peersdk.Registered
		lastPhase = state.Phase
		lastPhaseMu.Unlock()
		if wasRegistered && state.Phase != peersdk.Registered {
			if callbacks.Disconnected != nil {
				callbacks.Disconnected()
			}
		}
	}
	return peersdk.AgentOptions{
		Name:     agentName,
		StableID: agentStableID,
		OnState:  onState,
		OnRegistered: func(ctx context.Context, _ *peersdk.Agent, _, _ bool) {
			if callbacks.Registered != nil {
				callbacks.Registered(ctx)
			}
		},
	}
}

func sdkHandler() peersdk.Handler {
	return peersdk.HandlerFunc(func(context.Context, peersdk.Message) peersdk.Outcome {
		return peersdk.Accepted
	})
}

func (g *sdkGateway) Register(callbacks gatewayCallbacks) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.client != nil || g.agent != nil {
		return errors.New("peers: gateway is already registered")
	}
	client := peersdk.NewClient(sdkClientOptions(g.logger))
	agent, err := client.Register(sdkAgentOptions(callbacks), sdkHandler())
	if err != nil {
		_ = client.Close()
		return fmt.Errorf("peers: register agent: %w", err)
	}
	g.client = client
	g.agent = agent
	return nil
}

func (g *sdkGateway) Join(ctx context.Context, topic string) error {
	agent, err := g.registeredAgent()
	if err != nil {
		return err
	}
	if _, err := agent.Join(ctx, peersdk.Topic{Name: topic}); err != nil {
		return fmt.Errorf("peers: join topic: %w", err)
	}
	return nil
}

func (g *sdkGateway) ListTopic(ctx context.Context, topic string) (gatewayTopicListing, error) {
	agent, err := g.registeredAgent()
	if err != nil {
		return gatewayTopicListing{}, err
	}
	list, err := agent.ListAgents(ctx, peersdk.AgentFilter{Topic: topic})
	if err != nil {
		return gatewayTopicListing{}, mapListError(err)
	}
	addresses := make([]string, 0, len(list.Agents))
	for _, listed := range list.Agents {
		addresses = append(addresses, listed.UniqueAddress)
	}
	return gatewayTopicListing{
		SelfUniqueAddress: list.SelfUnique,
		UniqueAddresses:   addresses,
	}, nil
}

func (g *sdkGateway) Send(ctx context.Context, address, text string) error {
	agent, err := g.registeredAgent()
	if err != nil {
		return err
	}
	return mapSendError(agent.Send(ctx, address, text))
}

func (g *sdkGateway) Close() error {
	g.mu.Lock()
	client := g.client
	g.client = nil
	g.agent = nil
	g.mu.Unlock()
	if client == nil {
		return nil
	}
	if err := client.Close(); err != nil {
		return fmt.Errorf("peers: close gateway: %w", err)
	}
	return nil
}

func (g *sdkGateway) registeredAgent() (*peersdk.Agent, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.agent == nil {
		return nil, ErrNotRegistered
	}
	return g.agent, nil
}

func mapSendError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, peersdk.ErrNotFound):
		return ErrNotFound
	case errors.Is(err, peersdk.ErrNotVisible):
		return ErrNotVisible
	case errors.Is(err, peersdk.ErrInboxUnwritable):
		return ErrInboxUnwritable
	case errors.Is(err, peersdk.ErrNotRegistered):
		return ErrNotRegistered
	default:
		return fmt.Errorf("peers: send: %w", err)
	}
}

func mapListError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, peersdk.ErrNotRegistered) {
		return ErrNotRegistered
	}
	return fmt.Errorf("peers: list topic: %w", err)
}
