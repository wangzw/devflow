package ledger

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/wangzw/devflow/internal/session"
)

// ItemSnapshot is the content of an item at one moment.
type ItemSnapshot struct {
	Kind         Kind                  `json:"kind"`          // item kind.
	Title        string                `json:"title"`         // item title.
	Parent       *ItemID               `json:"parent"`        // parent item ID; null when none.
	Issue        *int                  `json:"issue"`         // issue number; null when none.
	Owner        *session.SessionID    `json:"owner"`         // owner session ID; null when none.
	Dependencies []DependencySnapshot  `json:"dependencies"`  // dependencies ordered by on, until, blocks; empty array when none.
	IntroducedBy *DefectOriginSnapshot `json:"introduced_by"` // introduced by; null when not registered.
}

// DefectOriginSnapshot is an item's introduced_by content at one moment.
type DefectOriginSnapshot struct {
	Items   []ItemID          `json:"items"`   // units that introduced the defect, sorted by ID; empty array when Unknown is set.
	Unknown string            `json:"unknown"` // reason the origin is unknown; empty when Items is set.
	At      time.Time         `json:"at"`      // when the origin was registered.
	By      session.SessionID `json:"by"`      // session that registered it; zero means the service.
}

func defectOriginSnapshot(origin DefectOrigin) *DefectOriginSnapshot {
	items := make([]ItemID, len(origin.Items))
	copy(items, origin.Items)
	return &DefectOriginSnapshot{
		Items:   items,
		Unknown: origin.Unknown,
		At:      origin.At.UTC(),
		By:      origin.By,
	}
}

// DependencySnapshot is one dependency of an item.
type DependencySnapshot struct {
	On     ItemID `json:"on"`     // waited item ID.
	Until  Event  `json:"until"`  // event the item must reach.
	Blocks Step   `json:"blocks"` // step this dependency blocks.
	Reason string `json:"reason"` // reason for waiting.
}

func sortDependencySnapshots(deps []DependencySnapshot) {
	sort.Slice(deps, func(i, j int) bool {
		a, b := deps[i], deps[j]
		if a.On != b.On {
			return a.On < b.On
		}
		if a.Until != b.Until {
			return a.Until < b.Until
		}
		return a.Blocks < b.Blocks
	})
}

func encodeFieldValue(value any) (json.RawMessage, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("ledger: encoding field value: %w", err)
	}
	return json.RawMessage(data), nil
}

func encodeFieldValues(values map[string]any) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(values))
	for field, value := range values {
		raw, err := encodeFieldValue(value)
		if err != nil {
			return nil, fmt.Errorf("ledger: field %s: %w", field, err)
		}
		out[field] = raw
	}
	return out, nil
}
