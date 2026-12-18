package reconcile

import (
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

// ContentQuality returns the quality figures for events recorded at or after
// since and after the content baseline.
func (s *service) ContentQuality(tx *gorm.DB, project external.ProjectID, since time.Time) (Quality, error) {
	out := Quality{Corrected: s.ledger.Corrections(tx, project, since)}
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
	items, err := s.ledger.List(tx, ledger.Filter{Project: project})
	if err != nil {
		return Quality{}, err
	}
	events, err := s.ledger.EventsSince(tx, project, nil, time.Time{})
	if err != nil {
		return Quality{}, err
	}
	byItem := make(map[ledger.ItemID][]ledger.EventRecord, len(items))
	for _, event := range events {
		byItem[event.Item] = append(byItem[event.Item], event)
	}
	findings := judgeContentFindings(contentCheckInput{
		Items:    items,
		Events:   byItem,
		Sizes:    s.contentQualitySizes(tx, items, byItem, baseline, since),
		Content:  r.Content,
		Baseline: baseline,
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

func (s *service) contentQualitySizes(tx *gorm.DB, items []ledger.Item, events map[ledger.ItemID][]ledger.EventRecord, baseline ledger.EventID, since time.Time) map[ledger.EventID]ledger.Size {
	sizes := make(map[ledger.EventID]ledger.Size)
	load := func(event ledger.EventID) {
		size := s.ledger.SizeOf(tx, event)
		if size.State != "" {
			sizes[event] = size
		}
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
					load(event.ID)
				}
			case ledger.EventLanded:
				if needLand && i == lastLand {
					load(event.ID)
				}
			}
		}
	}
	return sizes
}
