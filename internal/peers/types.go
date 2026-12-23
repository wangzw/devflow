package peers

import (
	"context"
	"errors"

	"github.com/wangzw/devflow/internal/clock"
)

// ModuleName is the name of the peers module in the speed registry.
const ModuleName = "peers"

// Service exposes the peers channel to other modules.
type Service interface {
	// Topic returns the dedicated topic name, or the empty string when the
	// topic file was unavailable at Start.
	Topic() string
	// Registered reports whether the service is registered and joined.
	Registered() bool
	// OnRegistered registers a callback invoked after every successful
	// registration.
	OnRegistered(f func())
	// Members lists unique addresses in the dedicated topic other than the
	// service itself.
	Members(ctx context.Context) ([]string, error)
	// Send delivers text once to address without retrying.
	Send(ctx context.Context, address, text string) error
}

var (
	// ErrNotRegistered means the service is not currently registered.
	ErrNotRegistered error = errors.New("peers: service is not currently registered")
	// ErrNotFound means no agent exists at the address.
	ErrNotFound error = errors.New("peers: no agent at this address")
	// ErrNotVisible means the agent shares no topic with the service.
	ErrNotVisible error = errors.New("peers: agent shares no topic with the service")
	// ErrInboxUnwritable means the message could not be written to the address.
	ErrInboxUnwritable error = errors.New("peers: message could not be written to this address")
)

// Options configures the peers module.
type Options struct {
	// DataDir is the data directory passed by host.
	DataDir string
	// Clock reads the current time; nil uses the real clock.
	Clock clock.Clock
}

// newRealClock returns the real clock used when Options.Clock is nil; tests
// replace it to observe the default.
var newRealClock = clock.Real

func (o Options) clockOrDefault() clock.Clock {
	if o.Clock != nil {
		return o.Clock
	}
	return newRealClock()
}
