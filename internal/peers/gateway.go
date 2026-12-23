package peers

import "context"

// gatewayCallbacks carries registration lifecycle events from a gateway.
// Each callback may be nil.
type gatewayCallbacks struct {
	// Registered runs after every successful Broker registration. ctx ends
	// when that registration ends.
	Registered func(ctx context.Context)
	// Disconnected runs when an established registration is lost.
	Disconnected func()
	// VersionMismatch runs when the Broker speaks an incompatible local
	// interface version.
	VersionMismatch func()
}

// gatewayTopicListing is the result of listing the agents in one topic.
type gatewayTopicListing struct {
	// SelfUniqueAddress is the service's own unique address.
	SelfUniqueAddress string
	// UniqueAddresses are the listed agents' unique addresses, unfiltered.
	UniqueAddresses []string
}

// gateway isolates the peers SDK behind package-internal types.
type gateway interface {
	// Register starts maintaining a registration with the Broker without
	// waiting for registration to complete.
	Register(callbacks gatewayCallbacks) error
	// Join makes the registered agent join topic.
	Join(ctx context.Context, topic string) error
	// ListTopic lists the agents visible in topic.
	ListTopic(ctx context.Context, topic string) (gatewayTopicListing, error)
	// Send sends text once to address.
	Send(ctx context.Context, address, text string) error
	// Close stops the registration and releases the gateway.
	Close() error
}
