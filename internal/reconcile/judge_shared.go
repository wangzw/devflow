package reconcile

import (
	"fmt"
	"sort"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

type judgeIndex struct {
	in              judgeInput
	items           map[ledger.ItemID]ledger.Item
	others          map[ledger.ItemID]ledger.Item
	kids            map[ledger.ItemID][]ledger.Item
	lastEvents      map[ledger.ItemID]ledger.EventID
	statusEventID   map[ledger.ItemID]ledger.EventID
	restartBoundary map[ledger.ItemID]ledger.EventID
	activeOutage    map[external.Source]bool
	latestGapEnd    time.Time
}

func newJudgeIndex(in judgeInput) *judgeIndex {
	x := &judgeIndex{
		in:              in,
		items:           make(map[ledger.ItemID]ledger.Item, len(in.Items)),
		others:          make(map[ledger.ItemID]ledger.Item, len(in.Others)),
		kids:            make(map[ledger.ItemID][]ledger.Item),
		lastEvents:      make(map[ledger.ItemID]ledger.EventID, len(in.Events)),
		statusEventID:   make(map[ledger.ItemID]ledger.EventID, len(in.Events)),
		restartBoundary: make(map[ledger.ItemID]ledger.EventID, len(in.Events)),
		activeOutage:    make(map[external.Source]bool),
	}
	for _, it := range in.Items {
		x.items[it.ID] = it
	}
	for id, it := range in.Others {
		x.others[id] = it
	}
	for _, it := range x.items {
		x.kids[it.Parent] = append(x.kids[it.Parent], it)
	}
	for id, it := range x.others {
		if _, ok := x.items[id]; ok {
			continue
		}
		x.kids[it.Parent] = append(x.kids[it.Parent], it)
	}
	for _, cs := range x.kids {
		sort.Slice(cs, func(i, j int) bool { return cs[i].ID < cs[j].ID })
	}
	for id, evs := range in.Events {
		if len(evs) == 0 {
			continue
		}
		x.lastEvents[id] = evs[len(evs)-1].ID
		var lastStatus ledger.EventID
		lastReopened := -1
		for i, e := range evs {
			if e.ChangesStatus {
				lastStatus = e.ID
			}
			if e.Event == ledger.EventReopened {
				lastReopened = i
			}
		}
		x.statusEventID[id] = lastStatus
		if lastReopened >= 0 {
			boundary := evs[lastReopened].ID
			for _, e := range evs[lastReopened+1:] {
				if e.ID < boundary {
					boundary = e.ID
				}
			}
			x.restartBoundary[id] = boundary
		}
	}
	for _, o := range in.Outages {
		if !o.From.Before(in.Now) {
			continue
		}
		if o.To.IsZero() || o.To.After(in.Now) {
			x.activeOutage[o.Source] = true
		}
	}
	for _, g := range in.Gaps {
		if !g.From.Before(in.Now) {
			continue
		}
		end := g.To
		if end.IsZero() || end.After(in.Now) {
			end = in.Now
		}
		if end.After(x.latestGapEnd) {
			x.latestGapEnd = end
		}
	}
	return x
}

func (x *judgeIndex) item(id ledger.ItemID) (ledger.Item, bool) {
	if it, ok := x.items[id]; ok {
		return it, true
	}
	it, ok := x.others[id]
	return it, ok
}

func (x *judgeIndex) children(id ledger.ItemID) []ledger.Item {
	return x.kids[id]
}

func (x *judgeIndex) ended(id ledger.ItemID) bool {
	it, ok := x.item(id)
	if !ok {
		return false
	}
	if it.Ended {
		return true
	}
	if it.Kind != ledger.KindWorkItem || it.Parent == 0 {
		return false
	}
	unit, ok := x.item(it.Parent)
	if !ok {
		return false
	}
	if unit.Ended {
		return true
	}
	boundary := x.restartBoundary[it.Parent]
	if boundary == 0 {
		return false
	}
	return x.statusEventID[it.ID] < boundary
}

func (x *judgeIndex) lastEvent(id ledger.ItemID) ledger.EventID {
	return x.lastEvents[id]
}

func (x *judgeIndex) unitsEndedAt(task ledger.ItemID) (time.Time, bool) {
	children := x.children(task)
	if len(children) == 0 {
		return time.Time{}, false
	}
	var lastEnd time.Time
	for _, c := range children {
		if !x.ended(c.ID) {
			return time.Time{}, false
		}
		if c.EndedAt.After(lastEnd) {
			lastEnd = c.EndedAt
		}
	}
	var reopenedAt time.Time
	for _, e := range x.in.Events[task] {
		if e.Event == ledger.EventReopened {
			reopenedAt = e.At
		}
	}
	if reopenedAt.After(lastEnd) {
		return reopenedAt, true
	}
	return lastEnd, true
}

func (x *judgeIndex) readable(s external.Source) bool {
	readAt, ok := x.in.Facts.ReadAt[s]
	if !ok || readAt.IsZero() {
		return false
	}
	if x.activeOutage[s] {
		return false
	}
	if readAt.Before(x.latestGapEnd) {
		return false
	}
	return true
}

func (x *judgeIndex) describe(id ledger.ItemID) string {
	it, ok := x.item(id)
	if !ok {
		return ""
	}
	name := x.in.Project.Name
	own := it.Project == x.in.Project.ID
	if !own {
		name = x.in.Names[it.Project]
	}
	label := it.Kind.Label()
	if it.Issue == 0 {
		if !own && name != "" {
			return fmt.Sprintf("%s %d (%s %s)", label, it.ID, name, it.Title)
		}
		return fmt.Sprintf("%s %d (%s)", label, it.ID, it.Title)
	}
	return itemIssueDescription(label, fmt.Sprintf("%s#%d", name, it.Issue), it.Title)
}

func itemIssueDescription(label, ref, title string) string {
	if title == "" {
		return fmt.Sprintf("%s %s", label, ref)
	}
	return fmt.Sprintf("%s %s (%s)", label, ref, title)
}
