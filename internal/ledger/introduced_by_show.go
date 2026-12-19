package ledger

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/session"
)

type ledgerIntroducedByHistory struct {
	Items   []ledgerItem `json:"items" description:"Units that introduced the defect, ordered by ID; empty array when unknown is written"`
	Unknown string       `json:"unknown" description:"Reason the unit that introduced the defect is unknown; empty string when items are written"`
	At      time.Time    `json:"at" description:"Time this introduced_by was recorded"`
	By      string       `json:"by" description:"Session name that recorded it"`
}

type ledgerIntroducedBy struct {
	Items        []ledgerItem                `json:"items" description:"Units that introduced the defect, ordered by ID; empty array when unknown is written"`
	Unknown      string                      `json:"unknown" description:"Reason the unit that introduced the defect is unknown; empty string when items are written"`
	At           time.Time                   `json:"at" description:"Time the latest introduced_by was recorded"`
	By           string                      `json:"by" description:"Session name that recorded the latest introduced_by"`
	History      []ledgerIntroducedByHistory `json:"history" description:"Earlier introduced_by values, ordered by the time they were changed; empty array when none"`
	unregistered bool
}

// MarshalJSON writes null for a unit that has no introduced_by recorded.
func (v ledgerIntroducedBy) MarshalJSON() ([]byte, error) {
	if v.unregistered {
		return []byte("null"), nil
	}
	type plain ledgerIntroducedBy
	return json.Marshal(plain(v))
}

func (s *service) showIntroducedBy(tx *gorm.DB, item ItemID) (*ledgerIntroducedBy, error) {
	origins, err := loadDefectOrigins(tx, []ItemID{item})
	if err != nil {
		return nil, err
	}
	current, ok := origins[item]
	if !ok {
		return &ledgerIntroducedBy{unregistered: true}, nil
	}
	rawHistory, err := introducedByHistory(tx, item)
	if err != nil {
		return nil, err
	}
	history := make([]DefectOriginSnapshot, 0, len(rawHistory))
	for i, raw := range rawHistory {
		var snapshot DefectOriginSnapshot
		if unmarshalErr := json.Unmarshal(raw, &snapshot); unmarshalErr != nil {
			return nil, fmt.Errorf("ledger: decoding introduced_by history %d: %w", i, unmarshalErr)
		}
		history = append(history, snapshot)
	}

	itemSet := make(map[ItemID]bool)
	for _, id := range current.Items {
		itemSet[id] = true
	}
	for _, snapshot := range history {
		for _, id := range snapshot.Items {
			itemSet[id] = true
		}
	}
	ids := make([]ItemID, 0, len(itemSet))
	for id := range itemSet {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	summaries := make(map[ItemID]ledgerItem, len(ids))
	if len(ids) > 0 {
		items, loadErr := s.loadItemsStatus(tx, ids)
		if loadErr != nil {
			return nil, loadErr
		}
		wired, wireErr := s.wireItems(tx, items)
		if wireErr != nil {
			return nil, wireErr
		}
		for _, summary := range wired {
			summaries[ItemID(summary.ID)] = summary
		}
	}

	sessionSet := make(map[session.SessionID]bool)
	if current.By != 0 {
		sessionSet[current.By] = true
	}
	for _, snapshot := range history {
		if snapshot.By != 0 {
			sessionSet[snapshot.By] = true
		}
	}
	names, err := s.showSessionNames(tx, sessionSet)
	if err != nil {
		return nil, err
	}

	resolveItems := func(originItems []ItemID) ([]ledgerItem, error) {
		ordered := append([]ItemID(nil), originItems...)
		sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
		out := make([]ledgerItem, 0, len(ordered))
		for _, id := range ordered {
			summary, ok := summaries[id]
			if !ok {
				return nil, fmt.Errorf("ledger: introduced_by item %d is missing", id)
			}
			out = append(out, summary)
		}
		return out, nil
	}

	currentItems, err := resolveItems(current.Items)
	if err != nil {
		return nil, err
	}
	currentBy, err := showRecorderName(names, current.By)
	if err != nil {
		return nil, err
	}
	shownHistory := make([]ledgerIntroducedByHistory, 0, len(history))
	for _, snapshot := range history {
		items, err := resolveItems(snapshot.Items)
		if err != nil {
			return nil, err
		}
		by, err := showRecorderName(names, snapshot.By)
		if err != nil {
			return nil, err
		}
		shownHistory = append(shownHistory, ledgerIntroducedByHistory{
			Items:   items,
			Unknown: snapshot.Unknown,
			At:      clock.Local(snapshot.At),
			By:      by,
		})
	}
	return &ledgerIntroducedBy{
		Items:   currentItems,
		Unknown: current.Unknown,
		At:      clock.Local(current.At),
		By:      currentBy,
		History: shownHistory,
	}, nil
}
