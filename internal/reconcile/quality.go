package reconcile

import (
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

// ContentQuality returns the quality figures for events recorded at or after
// since and after the content baseline. It counts findings and does not return
// their text, so a finding that names a foreign item outside the candidate set
// still counts even when its description falls back to "unit <ID>".
func (s *service) ContentQuality(tx *gorm.DB, project external.ProjectID, since time.Time) (Quality, error) {
	corrected, err := s.ledger.Corrections(tx, project, since)
	if err != nil {
		return Quality{}, err
	}
	out := Quality{Corrected: corrected}
	r := s.activeRulesSnapshot()
	if r == nil || r.Content == nil {
		return out, nil
	}
	baseline, ok, err := readContentBaseline(tx)
	if err != nil {
		return Quality{}, err
	}
	if !ok {
		return out, nil
	}
	items, byItem, err := s.ledger.ContentSnapshot(tx, project, baseline)
	if err != nil {
		return Quality{}, err
	}
	if len(items) == 0 {
		return out, nil
	}
	var workItems map[ledger.ItemID]int
	if parents := contentWorkItemParents(items, byItem, baseline, since); len(parents) > 0 {
		workItems, err = s.ledger.WorkItemCounts(tx, parents)
		if err != nil {
			return Quality{}, err
		}
	}
	sizes, err := s.contentQualitySizes(tx, items, byItem, baseline, since)
	if err != nil {
		return Quality{}, err
	}
	findings := judgeContentFindings(contentCheckInput{
		Items:          items,
		Events:         byItem,
		Sizes:          sizes,
		Content:        r.Content,
		Baseline:       baseline,
		WorkItemCounts: workItems,
	})
	for _, f := range findings {
		if f.EventAt.Before(since) {
			continue
		}
		out.Required++
		switch f.Status {
		case contentMissing:
			out.Missing++
		case contentMismatched:
			out.Mismatched++
		}
	}
	return out, nil
}

// contentWorkItemParents returns the candidate units whose latest
// plan-declared-items report is in the quality window.
func contentWorkItemParents(items []ledger.Item, events map[ledger.ItemID][]ledger.EventRecord, baseline ledger.EventID, since time.Time) []ledger.ItemID {
	var out []ledger.ItemID
	for _, item := range items {
		if item.Kind != ledger.KindUnit || item.Ended {
			continue
		}
		evs := events[item.ID]
		idx := -1
		for i, event := range evs {
			if _, ok := event.Metrics["plan-declared-items"]; ok {
				idx = i
			}
		}
		if idx < 0 {
			continue
		}
		report := evs[idx]
		if report.ID <= baseline || report.At.Before(since) {
			continue
		}
		out = append(out, item.ID)
	}
	return out
}

func (s *service) contentQualitySizes(tx *gorm.DB, items []ledger.Item, events map[ledger.ItemID][]ledger.EventRecord, baseline ledger.EventID, since time.Time) (map[ledger.EventID]ledger.Size, error) {
	needed := make([]ledger.EventID, 0)
	seen := make(map[ledger.EventID]bool)
	add := func(event ledger.EventID) {
		if seen[event] {
			return
		}
		seen[event] = true
		needed = append(needed, event)
	}
	for _, item := range items {
		if item.Kind != ledger.KindUnit {
			continue
		}
		evs := events[item.ID]
		lastLand := -1
		if item.Status == ledger.EventLanded {
			for i := len(evs) - 1; i >= 0; i-- {
				if evs[i].Event == ledger.EventLanded {
					lastLand = i
					break
				}
			}
		}
		needLand := false
		if lastLand >= 0 {
			for i := lastLand - 1; i >= 0; i-- {
				if evs[i].Event != ledger.EventSubmitted {
					continue
				}
				needLand = evs[i].ID > baseline && !evs[i].At.Before(since)
				break
			}
		}
		for i, event := range evs {
			switch event.Event {
			case ledger.EventSubmitted:
				if event.ID > baseline && !event.At.Before(since) {
					add(event.ID)
				}
			case ledger.EventLanded:
				if needLand && i == lastLand {
					add(event.ID)
				}
			}
		}
	}
	if len(needed) == 0 {
		return map[ledger.EventID]ledger.Size{}, nil
	}
	return s.ledger.SizeOfMany(tx, needed)
}
