package reconcile

import (
	"fmt"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

type judgeFixture struct {
	in        judgeInput
	nextItem  ledger.ItemID
	nextEvent ledger.EventID
}

func newJudgeFixture(now time.Time) *judgeFixture {
	return &judgeFixture{
		in: judgeInput{
			Now: now,
			Project: external.Project{
				ID:     1,
				Name:   "example/app",
				Target: "main",
			},
			Facts: external.Facts{
				ReadAt: map[external.Source]time.Time{
					external.SourceGitHub: now,
					external.SourceRemote: now,
					external.SourceClone:  now,
				},
			},
			Others:    map[ledger.ItemID]ledger.Item{},
			Names:     map[external.ProjectID]string{},
			Events:    map[ledger.ItemID][]ledger.EventRecord{},
			Deps:      map[ledger.ItemID][]ledger.Dependency{},
			Pendings:  map[ledger.ItemID][]ledger.Span{},
			Blocking:  map[ledger.ItemID]*ledger.Blocking{},
			Blocked:   map[ledger.ItemID]map[ledger.Step][]ledger.Span{},
			ItemWaits: map[ledger.ItemID][]ledger.Wait{},
			Usual:     map[usualKey]usual{},
			Changes:   map[ledger.EventID]ledger.Change{},
			Reach:     map[reachKey]bool{},
			Dismissed: map[candidateKey]time.Time{},
			Recheck:   map[ledger.ItemID]bool{},
			Origins:   map[ledger.ItemID]ledger.DefectOrigin{},
			Traces:    map[ledger.ItemID][]ledger.OriginTrace{},
		},
	}
}

func (f *judgeFixture) item(kind ledger.Kind, parent ledger.ItemID, issue int, title string) ledger.ItemID {
	f.nextItem++
	id := f.nextItem
	f.in.Items = append(f.in.Items, ledger.Item{
		ID:      id,
		Parent:  parent,
		Project: f.in.Project.ID,
		Kind:    kind,
		Issue:   issue,
		Title:   title,
	})
	f.record(id, ledger.EventRecord{Event: ledger.EventCreated})
	return id
}

func (f *judgeFixture) record(id ledger.ItemID, e ledger.EventRecord) ledger.EventID {
	if _, ok := f.itemByID(id); !ok {
		panic(fmt.Sprintf("judgeFixture.record: item %d not found", id))
	}
	e.Item = id
	if e.At.IsZero() {
		e.At = f.in.Now
	}
	if e.ID == 0 {
		f.nextEvent++
		e.ID = f.nextEvent
	} else if e.ID > f.nextEvent {
		f.nextEvent = e.ID
	}
	evs := f.in.Events[id]
	e.ChangesStatus = fixtureChangesStatus(evs, e)
	f.in.Events[id] = append(evs, e)
	switch e.Event {
	case ledger.EventStarted:
		if e.Branch != "" {
			f.in.Branches = append(f.in.Branches, ledger.RegisteredBranch{
				Item:   id,
				Event:  e.ID,
				Branch: e.Branch,
				Use:    ledger.UseWork,
			})
		}
	case ledger.EventBoarded:
		if e.Branch != "" {
			f.in.Branches = append(f.in.Branches, ledger.RegisteredBranch{
				Item:   id,
				Event:  e.ID,
				Branch: e.Branch,
				Use:    ledger.UseSegment,
			})
		}
	}
	it, _ := f.itemByID(id)
	f.refreshItem(id)
	if it.Kind == ledger.KindUnit {
		for i := range f.in.Items {
			if f.in.Items[i].Parent == id && f.in.Items[i].Kind == ledger.KindWorkItem {
				f.refreshItem(f.in.Items[i].ID)
			}
		}
	}
	return e.ID
}

func (f *judgeFixture) advance(d time.Duration) {
	f.in.Now = f.in.Now.Add(d)
	if f.in.Facts.ReadAt == nil {
		f.in.Facts.ReadAt = map[external.Source]time.Time{}
	}
	for _, s := range []external.Source{external.SourceGitHub, external.SourceRemote, external.SourceClone} {
		f.in.Facts.ReadAt[s] = f.in.Now
	}
}

func (f *judgeFixture) recompute() {
	for id, evs := range f.in.Events {
		for i := range evs {
			evs[i].ChangesStatus = fixtureChangesStatus(evs[:i], evs[i])
		}
		f.in.Events[id] = evs
	}
	for _, it := range f.in.Items {
		if it.Kind != ledger.KindWorkItem {
			f.refreshItem(it.ID)
		}
	}
	for _, it := range f.in.Items {
		if it.Kind == ledger.KindWorkItem {
			f.refreshItem(it.ID)
		}
	}
}

func (f *judgeFixture) itemByID(id ledger.ItemID) (ledger.Item, bool) {
	for _, it := range f.in.Items {
		if it.ID == id {
			return it, true
		}
	}
	return ledger.Item{}, false
}

func fixtureChangesStatus(prev []ledger.EventRecord, e ledger.EventRecord) bool {
	switch e.Event {
	case ledger.EventReplanned:
		return false
	case ledger.EventDispatched:
		for i := len(prev) - 1; i >= 0; i-- {
			switch prev[i].Event {
			case ledger.EventDispatched:
				return false
			case ledger.EventCreated, ledger.EventReopened:
				return true
			}
		}
		return true
	default:
		return true
	}
}

func (f *judgeFixture) refreshItem(id ledger.ItemID) {
	idx := -1
	for i := range f.in.Items {
		if f.in.Items[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	it := f.in.Items[idx]
	evs := f.in.Events[id]

	lastStatusIdx := -1
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].ChangesStatus {
			lastStatusIdx = i
			break
		}
	}
	if lastStatusIdx >= 0 {
		ev := evs[lastStatusIdx]
		it.Status = ev.Event
		it.StatusAt = ev.At
		switch ev.Event {
		case ledger.EventLanded, ledger.EventCompleted, ledger.EventWithdrawn:
			it.Ended = true
			it.EndedAt = ev.At
		default:
			it.Ended = false
			it.EndedAt = time.Time{}
		}
		step := ev.At
		if it.Kind == ledger.KindWorkItem {
			if unit, ok := f.itemByID(it.Parent); ok {
				for _, ue := range f.in.Events[unit.ID] {
					if ue.Event == ledger.EventDispatched && !ue.ChangesStatus && ue.At.After(step) {
						step = ue.At
					}
				}
			}
		} else {
			for _, e := range evs[lastStatusIdx+1:] {
				if e.Event == ledger.EventDispatched && e.At.After(step) {
					step = e.At
				}
			}
		}
		it.StepStartedAt = step
	} else {
		it.Status = ""
		it.StatusAt = time.Time{}
		it.StepStartedAt = time.Time{}
		it.Ended = false
		it.EndedAt = time.Time{}
	}

	switch it.Kind {
	case ledger.KindUnit:
		it.Dispatched = fixtureDispatched(evs)
		it.Assignee = 0
		for _, e := range evs {
			if e.Event == ledger.EventDispatched {
				it.Assignee = e.Assignee
			}
		}
	case ledger.KindWorkItem:
		if unit, ok := f.itemByID(it.Parent); ok {
			it.Dispatched = unit.Dispatched
			it.Assignee = unit.Assignee
		}
	}

	it.Branch = ""
	for _, e := range evs {
		if e.Event == ledger.EventStarted && e.Branch != "" {
			it.Branch = e.Branch
		}
	}
	f.in.Items[idx] = it
}

func fixtureDispatched(evs []ledger.EventRecord) bool {
	dispatched := false
	for _, e := range evs {
		switch e.Event {
		case ledger.EventCreated, ledger.EventReopened:
			dispatched = false
		case ledger.EventDispatched:
			dispatched = true
		}
	}
	return dispatched
}
