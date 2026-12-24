package ledger

import (
	"encoding/json"
	"fmt"
	"math"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
)

const (
	causeKindEvent    = "event"
	causeKindDecision = "decision"
	causeKindPending  = "pending"
	causeKindWait     = "wait"
)

type ledgerCauseInput struct {
	Kind string `json:"kind" required:"true" description:"Cause kind: event, decision, pending or wait"`
	ID   int64  `json:"id" required:"true" description:"ID of the causing event, decision, pending item or wait"`
}

func (c *ledgerCauseInput) UnmarshalJSON(data []byte) error {
	if err := rejectUnknownJSONFields(data, "kind", "id"); err != nil {
		return err
	}
	type plain ledgerCauseInput
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*c = ledgerCauseInput(decoded)
	return nil
}

type causePlacement struct {
	item      ItemID
	event     EventID
	eventPos  int
	beforePos int
	eventAt   time.Time
}

func validateReportedCauses(tx *gorm.DB, raw []ledgerCauseInput, placement causePlacement) ([]Cause, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]Cause, 0, len(raw))
	seen := make(map[Cause]bool, len(raw))
	for i, input := range raw {
		switch input.Kind {
		case causeKindEvent, causeKindDecision, causeKindPending, causeKindWait:
		default:
			return nil, apperr.New(apperr.InvalidArgument,
				"cause %d: kind must be event, decision, pending or wait, got %q", i+1, input.Kind)
		}
		cause := Cause{Kind: input.Kind, ID: input.ID}
		if seen[cause] {
			continue
		}
		seen[cause] = true
		if err := checkReportedCause(tx, cause, i+1, placement); err != nil {
			return nil, err
		}
		out = append(out, cause)
	}
	return out, nil
}

func checkReportedCause(tx *gorm.DB, cause Cause, number int, placement causePlacement) error {
	switch cause.Kind {
	case causeKindEvent:
		var rows []eventRow
		err := tx.Select("id, item_id, position, deleted_at").
			Where("id = ?", cause.ID).Limit(1).Find(&rows).Error
		if err != nil {
			return fmt.Errorf("ledger: loading cause event %d: %w", cause.ID, err)
		}
		if len(rows) == 0 {
			return apperr.New(apperr.NotFound, "cause %d: event %d does not exist", number, cause.ID)
		}
		row := rows[0]
		if row.DeletedAt != nil {
			return apperr.New(apperr.NotFound, "cause %d: event %d is deleted", number, cause.ID)
		}
		if placement.event != 0 && row.ID == placement.event {
			return apperr.New(apperr.InvalidArgument, "cause %d: event %d is the event itself", number, cause.ID)
		}
		if row.ItemID == placement.item && row.ItemID != 0 {
			if placement.beforePos != 0 && row.Position >= placement.beforePos {
				return apperr.New(apperr.InvalidArgument,
					"cause %d: event %d happens after this event on item %d", number, cause.ID, placement.item)
			}
			if placement.event != 0 && row.Position > placement.eventPos {
				return apperr.New(apperr.InvalidArgument,
					"cause %d: event %d happens after this event on item %d", number, cause.ID, placement.item)
			}
		}
		return nil
	case causeKindDecision:
		var rows []decisionRow
		err := tx.Select("id").Where("id = ?", cause.ID).Limit(1).Find(&rows).Error
		if err != nil {
			return fmt.Errorf("ledger: loading cause decision %d: %w", cause.ID, err)
		}
		if len(rows) == 0 {
			return apperr.New(apperr.NotFound, "cause %d: decision %d does not exist", number, cause.ID)
		}
		return nil
	case causeKindPending:
		var rows []pendingRow
		err := tx.Select("id").Where("id = ?", cause.ID).Limit(1).Find(&rows).Error
		if err != nil {
			return fmt.Errorf("ledger: loading cause pending item %d: %w", cause.ID, err)
		}
		if len(rows) == 0 {
			return apperr.New(apperr.NotFound, "cause %d: pending item %d does not exist", number, cause.ID)
		}
		return nil
	case causeKindWait:
		var rows []waitRow
		err := tx.Select("id, started_at").Where("id = ?", cause.ID).Limit(1).Find(&rows).Error
		if err != nil {
			return fmt.Errorf("ledger: loading cause wait %d: %w", cause.ID, err)
		}
		if len(rows) == 0 {
			return apperr.New(apperr.NotFound, "cause %d: wait %d does not exist", number, cause.ID)
		}
		if !placement.eventAt.IsZero() && rows[0].StartedAt.UTC().After(placement.eventAt.UTC()) {
			return apperr.New(apperr.InvalidArgument,
				"cause %d: wait %d started at %s, later than the event recorded at %s",
				number, cause.ID,
				rows[0].StartedAt.UTC().Format(time.RFC3339),
				placement.eventAt.UTC().Format(time.RFC3339))
		}
		return nil
	default:
		return apperr.New(apperr.InvalidArgument,
			"cause %d: kind must be event, decision, pending or wait, got %q", number, cause.Kind)
	}
}

func parseReportedOccurredAt(raw string) (time.Time, error) {
	text := normalizedText(raw)
	if text == "" {
		return time.Time{}, nil
	}
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}, apperr.New(apperr.InvalidArgument,
			"occurred_at must be RFC 3339 with a time zone, got %q", raw)
	}
	return parsed.UTC(), nil
}

func validReportedMetricName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

type fixedMetricRule struct {
	allEvents bool
	events    []Event
	min       float64
}

var fixedMetricRules = map[string]fixedMetricRule{
	"tokens":              {allEvents: true, min: 0},
	"plan-declared-items": {events: []Event{EventDispatched, EventReplanned}, min: 1},
	"plan-code-lines":     {events: []Event{EventDispatched, EventReplanned}, min: 0},
	"plan-files":          {events: []Event{EventDispatched, EventReplanned}, min: 0},
	"plan-review-lines":   {events: []Event{EventDispatched, EventReplanned}, min: 0},
	"returned-items":      {events: []Event{EventReturned}, min: 1},
	"handled-items":       {events: []Event{EventSubmitted}, min: 0},
}

var serviceMetricNames = map[string]bool{
	targetCIMetricName:   true,
	"plan-work-items":    true,
	"plan-longest-chain": true,
	"plan-first-batch":   true,
}

func validateReportedMetric(name string, value float64, event Event) error {
	if serviceMetricNames[name] {
		return apperr.New(apperr.InvalidArgument,
			"metric %q is written by the service and cannot be reported by a session", name)
	}
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return apperr.New(apperr.InvalidArgument, "metric %q value cannot be negative", name)
	}
	rule, fixed := fixedMetricRules[name]
	if !fixed {
		return nil
	}
	if !rule.allEvents && !metricEventAllowed(rule.events, event) {
		return apperr.New(apperr.InvalidArgument, "metric %q cannot be recorded on %s", name, event)
	}
	if value != math.Trunc(value) {
		return apperr.New(apperr.InvalidArgument, "metric %q value must be an integer", name)
	}
	if value < rule.min {
		return apperr.New(apperr.InvalidArgument, "metric %q value must be at least %g", name, rule.min)
	}
	return nil
}

func metricEventAllowed(events []Event, event Event) bool {
	for _, candidate := range events {
		if candidate == event {
			return true
		}
	}
	return false
}
