package notify

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/vislake/speed/pkg/changelog/eventsource"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/mcp/events"
)

const (
	eventArgumentsSchema = `{"type":"object","properties":{},"additionalProperties":false}`
	eventDescription     = "Notifications sent to the subscribed session. The payload is the same notification object as notify.events. " +
		"A pushed event is not confirmed by the subscription: confirmation happens only through notify.events and its after parameter after the notification is handled. " +
		"A payload over 16 KiB is trimmed and marked details_omitted."
)

// notifyEventType declares notify.event for the speed MCP event source.
func notifyEventType() events.Type {
	return events.Type{
		Name:        eventTypeName,
		Description: eventDescription,
		Servers:     []string{eventServerName},
		Arguments:   json.RawMessage(eventArgumentsSchema),
		Payload:     json.RawMessage(eventPayloadSchema),
		Guard:       eventGuardOperation,
	}
}

// eventSource builds the event source over the notification change-log stream.
func (m *module) eventSource() (events.Source, error) {
	if m == nil {
		return nil, errors.New("notify: event source module is nil")
	}
	source, err := eventsource.New(eventsource.Options{
		Log:      m.changelogLog,
		DB:       m.db,
		Stream:   streamNotifications,
		Open:     m.openEventSubscription,
		PageSize: eventPageSize,
	})
	if err != nil {
		return nil, fmt.Errorf("notify: event source: %w", err)
	}
	return source, nil
}

// registerEventSource registers notify.event's source when an events.Registry
// is provided and skips registration when none is.
func (m *module) registerEventSource(reg *core.Registry) error {
	registry, err := core.Resolve[events.Registry](reg)
	if err != nil {
		if errors.Is(err, core.ErrMissingProvider) {
			return nil
		}
		return err
	}
	source, err := m.eventSource()
	if err != nil {
		return err
	}
	if err = registry.Register(eventTypeName, source); err != nil {
		return fmt.Errorf("notify: register event source: %w", err)
	}
	return nil
}
