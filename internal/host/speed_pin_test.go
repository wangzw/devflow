package host

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/vislake/speed/pkg/changelog"
	"github.com/vislake/speed/pkg/changelog/eventsource"
	"github.com/vislake/speed/pkg/mcp/events"
	"github.com/vislake/speed/pkg/mcp/eventsgen"
	"gorm.io/gorm"
)

var (
	_ func(changelog.Starter, *gorm.DB, string, int64) error = changelog.Starter.StartAfter
	_ func(changelog.Log, *gorm.DB, string) (int64, error)   = changelog.Log.Latest
	_ changelog.Stream                                       = changelog.Stream{Name: "notify.notifications", Retention: 0}

	_ func(context.Context, events.Caller, json.RawMessage) (eventsource.Subscription, error) = (eventsource.Options{}).Open
	_ eventsource.Match                                                                       = speedPinMatch
	_ eventsource.Subscription                                                                = eventsource.Subscription{
		Match:   speedPinMatch,
		Recheck: speedPinRecheck,
		Written: speedPinWritten,
		Close:   func() {},
	}
	_ func() <-chan struct{}                = (eventsource.Subscription{}).Recheck
	_ func(context.Context, []events.Event) = (eventsource.Subscription{}).Written
	_ func()                                = (eventsource.Subscription{}).Close

	_ func(events.Rechecker) <-chan struct{}                      = events.Rechecker.Recheck
	_ func(events.WriteReporter, context.Context, []events.Event) = events.WriteReporter.Written

	_ func(any) (json.RawMessage, error) = eventsgen.Schema
)

func speedPinMatch(context.Context, changelog.Entry) (eventsource.Item, bool, error) {
	return eventsource.Item{}, false, nil
}

func speedPinRecheck() <-chan struct{} {
	return nil
}

func speedPinWritten(context.Context, []events.Event) {}

func TestSpeedPinProvidesChangelogAndSubscriptionAPIs(t *testing.T) {
	t.Parallel()

	schema, err := eventsgen.Schema(struct {
		Message string `json:"message"`
	}{})
	if err != nil {
		t.Fatalf("eventsgen.Schema: %v", err)
	}
	if len(schema) == 0 {
		t.Fatal("eventsgen.Schema returned an empty schema")
	}
	if !json.Valid(schema) {
		t.Fatalf("eventsgen.Schema returned invalid JSON: %s", schema)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(schema, &doc); err != nil {
		t.Fatalf("eventsgen.Schema returned a non-object schema: %v", err)
	}
	if _, ok := doc["properties"]; !ok {
		t.Fatalf("eventsgen.Schema returned no properties: %s", schema)
	}
}
