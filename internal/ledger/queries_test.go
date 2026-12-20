package ledger

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

func queryItemIDPtr(v ItemID) *ItemID { return &v }

func querySessionIDPtr(v session.SessionID) *session.SessionID { return &v }

func queryBoolPtr(v bool) *bool { return &v }

func queryAddItem(t testing.TB, f *fixture, row itemRow) ItemID {
	t.Helper()
	if err := f.db.Create(&row).Error; err != nil {
		t.Fatalf("creating item: %v", err)
	}
	return row.ID
}

func queryAdvance(f *fixture, d time.Duration) time.Time {
	f.clock.Advance(d)
	return f.clock.Now()
}

func queryWriteEvent(t *testing.T, f *fixture, as string, e newEvent) EventID {
	t.Helper()
	ctx := t.Context()
	if as != "" {
		ctx = withSession(ctx, as)
	}
	var id EventID
	err := f.svc.write(ctx, f.clock.Now(), func(w *writer) error {
		if as != "" {
			if err := w.require(ctx); err != nil {
				return err
			}
		}
		var err error
		id, err = w.addEvent(e)
		return err
	})
	if err != nil {
		t.Fatalf("recording event through write: %v", err)
	}
	return id
}

func queryUpdateOK(t *testing.T, f *fixture, as string, args any) {
	t.Helper()
	res := f.call(t, as, "update", args)
	if res.Status != 200 {
		t.Fatalf("update status = %d, body = %s", res.Status, res.Body)
	}
}

func queryAllItemIDs(t testing.TB, f *fixture) []ItemID {
	t.Helper()
	var rows []itemRow
	if err := f.db.Select("id").Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("loading item IDs: %v", err)
	}
	out := make([]ItemID, len(rows))
	for i, row := range rows {
		out[i] = row.ID
	}
	return out
}

func queryItemIDs(items []Item) []ItemID {
	out := make([]ItemID, len(items))
	for i, item := range items {
		out[i] = item.ID
	}
	return out
}

func queryFilterMatches(item Item, f Filter) bool {
	if f.Project != 0 && item.Project != f.Project {
		return false
	}
	if len(f.Kinds) > 0 && !slices.Contains(f.Kinds, item.Kind) {
		return false
	}
	if f.Parent != 0 && item.Parent != f.Parent {
		return false
	}
	if f.Item != 0 && item.ID != f.Item {
		return false
	}
	if f.Ended != nil && item.Ended != *f.Ended {
		return false
	}
	if !f.EndedSince.IsZero() && (!item.Ended || item.EndedAt.Before(f.EndedSince)) {
		return false
	}
	if f.Owner != 0 && item.Owner != f.Owner {
		return false
	}
	if f.Assignee != 0 && item.Assignee != f.Assignee {
		return false
	}
	return true
}

func queryReferenceItems(t testing.TB, f *fixture, filter Filter) []Item {
	t.Helper()
	out := make([]Item, 0)
	for _, id := range queryAllItemIDs(t, f) {
		item, err := f.svc.Get(f.db, id)
		if err != nil {
			t.Fatalf("Get(%d): %v", id, err)
		}
		if queryFilterMatches(item, filter) {
			out = append(out, item)
		}
	}
	return out
}

// TestQueryListFilters checks List filters by each field alone and in
// combination, and returns an empty non-nil slice when nothing matches.
func TestQueryListFilters(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p1 := f.external.addProject("one/app")
	p2 := f.external.addProject("two/app")
	o1 := f.sessions.add("owner-one", p1)
	o2 := f.sessions.add("owner-two", p1)
	a1 := f.sessions.add("assignee-one", p1)
	a2 := f.sessions.add("assignee-two", p1)

	t1 := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindTask, Title: "t1", Owner: querySessionIDPtr(o1)})
	t2 := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindTask, Title: "t2", Owner: querySessionIDPtr(o2)})
	u1 := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Parent: queryItemIDPtr(t1), Title: "u1", Owner: querySessionIDPtr(o1)})
	w1 := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindWorkItem, Parent: queryItemIDPtr(u1), Title: "w1"})
	u2 := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Parent: queryItemIDPtr(t2), Title: "u2", Owner: querySessionIDPtr(o2)})
	w2 := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindWorkItem, Parent: queryItemIDPtr(u2), Title: "w2"})
	u3 := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Parent: queryItemIDPtr(t1), Title: "u3", Owner: querySessionIDPtr(o1)})
	u4 := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Parent: queryItemIDPtr(t1), Title: "u4", Owner: querySessionIDPtr(o1)})
	tB := queryAddItem(t, f, itemRow{ProjectID: p2, Kind: KindTask, Title: "tB", Owner: querySessionIDPtr(o1)})
	uB := queryAddItem(t, f, itemRow{ProjectID: p2, Kind: KindUnit, Parent: queryItemIDPtr(tB), Title: "uB", Owner: querySessionIDPtr(o2)})

	for _, id := range []ItemID{t1, t2, u1, u3, u4, u2, tB, uB} {
		f.event(t, "", newEvent{Item: id, Event: EventCreated})
	}
	f.event(t, "", newEvent{Item: w1, Event: EventCreated})
	f.event(t, "", newEvent{Item: w2, Event: EventCreated})

	f.clock.Advance(time.Minute)
	f.event(t, "", newEvent{Item: u1, Event: EventDispatched, Assignee: a1})
	f.event(t, "", newEvent{Item: u2, Event: EventDispatched, Assignee: a2})
	f.event(t, "", newEvent{Item: u3, Event: EventDispatched, Assignee: a2})
	f.event(t, "", newEvent{Item: u4, Event: EventDispatched, Assignee: a1})

	f.clock.Advance(time.Minute)
	endedT2 := f.clock.Now()
	f.event(t, "", newEvent{Item: t2, Event: EventWithdrawn})
	f.event(t, "", newEvent{Item: u4, Event: EventStarted})

	f.clock.Advance(time.Minute)
	endedT3 := f.clock.Now()
	f.event(t, "", newEvent{Item: u3, Event: EventCompleted})

	f.clock.Advance(time.Minute)
	endedT4 := f.clock.Now()
	f.event(t, "", newEvent{Item: u2, Event: EventWithdrawn})
	f.event(t, "", newEvent{Item: u4, Event: EventLanded})
	if !endedT2.Before(endedT3) || !endedT3.Before(endedT4) {
		t.Fatalf("end times are not ordered: %v, %v, %v", endedT2, endedT3, endedT4)
	}
	threshold := endedT2.Add(30 * time.Second)

	cases := []struct {
		name   string
		filter Filter
		want   []ItemID
	}{
		{"project one", Filter{Project: p1}, []ItemID{t1, t2, u1, w1, u2, w2, u3, u4}},
		{"project two", Filter{Project: p2}, []ItemID{tB, uB}},
		{"kind work item", Filter{Project: p1, Kinds: []Kind{KindWorkItem}}, []ItemID{w1, w2}},
		{"kinds task and unit", Filter{Project: p1, Kinds: []Kind{KindTask, KindUnit}}, []ItemID{t1, t2, u1, u2, u3, u4}},
		{"kind across projects", Filter{Kinds: []Kind{KindTask}}, []ItemID{t1, t2, tB}},
		{"parent task", Filter{Parent: t1}, []ItemID{u1, u3, u4}},
		{"parent unit", Filter{Parent: u1}, []ItemID{w1}},
		{"item", Filter{Item: w2}, []ItemID{w2}},
		{"ended true", Filter{Project: p1, Ended: queryBoolPtr(true)}, []ItemID{t2, u2, u3, u4}},
		{"ended false", Filter{Project: p1, Ended: queryBoolPtr(false)}, []ItemID{t1, u1, w1, w2}},
		{"ended since", Filter{Project: p1, EndedSince: threshold}, []ItemID{u2, u3, u4}},
		{"ended since boundary", Filter{Project: p1, EndedSince: endedT3}, []ItemID{u2, u3, u4}},
		{"ended since and ended true", Filter{Project: p1, Ended: queryBoolPtr(true), EndedSince: threshold}, []ItemID{u2, u3, u4}},
		{"ended since and ended false", Filter{Project: p1, Ended: queryBoolPtr(false), EndedSince: threshold}, []ItemID{}},
		{"owner", Filter{Project: p1, Owner: o1}, []ItemID{t1, u1, w1, u3, u4}},
		{"assignee", Filter{Project: p1, Assignee: a1}, []ItemID{u1, w1, u4}},
		{"owner and assignee", Filter{Project: p1, Owner: o1, Assignee: a1}, []ItemID{u1, w1, u4}},
		{"owner and assignee differing", Filter{Project: p1, Owner: o1, Assignee: a2}, []ItemID{u3}},
		{"owner and assignee other pair", Filter{Project: p1, Owner: o2, Assignee: a2}, []ItemID{u2, w2}},
		{"combined unit", Filter{Project: p1, Kinds: []Kind{KindUnit}, Parent: t1, Ended: queryBoolPtr(false), Owner: o1, Assignee: a1}, []ItemID{u1}},
		{"combined work item", Filter{Project: p1, Kinds: []Kind{KindWorkItem}, Parent: u1, Ended: queryBoolPtr(false), Owner: o1, Assignee: a1}, []ItemID{w1}},
		{"item with owner", Filter{Item: u2, Owner: o2, Assignee: a2}, []ItemID{u2}},
		{"no project match", Filter{Project: 99999}, []ItemID{}},
		{"no owner match", Filter{Project: p1, Owner: 99999}, []ItemID{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := f.svc.List(f.db, tc.filter)
			if err != nil {
				t.Fatalf("List(%+v): %v", tc.filter, err)
			}
			if got == nil {
				t.Fatalf("List(%+v) returned nil slice", tc.filter)
			}
			if ids := queryItemIDs(got); !slices.Equal(ids, tc.want) {
				t.Fatalf("List(%+v) IDs = %v, want %v", tc.filter, ids, tc.want)
			}
			want := queryReferenceItems(t, f, tc.filter)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("List(%+v) = %+v, want Get-filtered %+v", tc.filter, got, want)
			}
		})
	}
}

// TestQueryListOpenNotByLastEvent checks that List decides ended from derived
// status when the last event is not the ending event or revives the item.
func TestQueryListOpenNotByLastEvent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")

	open := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "open"})
	trailingReplanned := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "trailing replanned"})
	trailingRepeatedDispatch := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "trailing repeated dispatch"})
	trailingFirstDispatch := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "trailing first dispatch"})
	obviousEnded := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "obvious ended"})

	for _, id := range []ItemID{open, trailingReplanned, trailingRepeatedDispatch, trailingFirstDispatch, obviousEnded} {
		f.event(t, "", newEvent{Item: id, Event: EventCreated})
	}
	f.event(t, "", newEvent{Item: trailingReplanned, Event: EventStarted})
	f.event(t, "", newEvent{Item: trailingReplanned, Event: EventCompleted})
	f.event(t, "", newEvent{Item: trailingReplanned, Event: EventReplanned})

	f.event(t, "", newEvent{Item: trailingRepeatedDispatch, Event: EventDispatched})
	f.event(t, "", newEvent{Item: trailingRepeatedDispatch, Event: EventStarted})
	f.event(t, "", newEvent{Item: trailingRepeatedDispatch, Event: EventLanded})
	f.event(t, "", newEvent{Item: trailingRepeatedDispatch, Event: EventDispatched})

	f.event(t, "", newEvent{Item: trailingFirstDispatch, Event: EventStarted})
	f.event(t, "", newEvent{Item: trailingFirstDispatch, Event: EventCompleted})
	f.event(t, "", newEvent{Item: trailingFirstDispatch, Event: EventDispatched})

	f.event(t, "", newEvent{Item: obviousEnded, Event: EventCompleted})

	openList, err := f.svc.List(f.db, Filter{Project: project, Ended: queryBoolPtr(false)})
	if err != nil {
		t.Fatalf("List open: %v", err)
	}
	wantOpen := []ItemID{open, trailingFirstDispatch}
	if ids := queryItemIDs(openList); !slices.Equal(ids, wantOpen) {
		t.Fatalf("List open IDs = %v, want %v", ids, wantOpen)
	}

	endedList, err := f.svc.List(f.db, Filter{Project: project, Ended: queryBoolPtr(true)})
	if err != nil {
		t.Fatalf("List ended: %v", err)
	}
	wantEnded := []ItemID{trailingReplanned, trailingRepeatedDispatch, obviousEnded}
	if ids := queryItemIDs(endedList); !slices.Equal(ids, wantEnded) {
		t.Fatalf("List ended IDs = %v, want %v", ids, wantEnded)
	}

	for _, filter := range []Filter{
		{Project: project, Ended: queryBoolPtr(false)},
		{Project: project, Ended: queryBoolPtr(true)},
	} {
		got, listErr := f.svc.List(f.db, filter)
		if listErr != nil {
			t.Fatalf("List(%+v): %v", filter, listErr)
		}
		want := queryReferenceItems(t, f, filter)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("List(%+v) = %v, want Get-filtered %v", filter, queryItemIDs(got), queryItemIDs(want))
		}
	}
}

// TestQueryListEndedSincePrefilterReadsOnlyMatches checks EndedSince filters ended items in SQL and reads no event rows when no item ended in the window.
func TestQueryListEndedSincePrefilterReadsOnlyMatches(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	for i := 0; i < 3; i++ {
		item := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: fmt.Sprintf("old-%d", i)})
		f.event(t, "", newEvent{Item: item, Event: EventCreated})
		f.event(t, "", newEvent{Item: item, Event: EventWithdrawn})
	}
	f.clock.Advance(time.Hour)
	since := f.clock.Now()
	f.clock.Advance(time.Hour)
	recent := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "recent"})
	f.event(t, "", newEvent{Item: recent, Event: EventCreated})
	f.event(t, "", newEvent{Item: recent, Event: EventWithdrawn})
	open := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "open"})
	f.event(t, "", newEvent{Item: open, Event: EventCreated})
	f.clock.Advance(time.Hour)
	afterRecent := f.clock.Now()

	var got []Item
	rows := countEventRowsRead(t, f.db, func() {
		var err error
		got, err = f.svc.List(f.db, Filter{Project: project, Ended: queryBoolPtr(true), EndedSince: since})
		if err != nil {
			t.Fatalf("List with EndedSince: %v", err)
		}
	})
	if ids := queryItemIDs(got); !slices.Equal(ids, []ItemID{recent}) {
		t.Fatalf("List EndedSince result = %v, want [%d]", ids, recent)
	}
	if rows != 2 {
		t.Errorf("event rows read = %d, want 2", rows)
	}

	var empty []Item
	rows = countEventRowsRead(t, f.db, func() {
		var err error
		empty, err = f.svc.List(f.db, Filter{Project: project, Ended: queryBoolPtr(true), EndedSince: afterRecent})
		if err != nil {
			t.Fatalf("List with EndedSince after all items: %v", err)
		}
	})
	if len(empty) != 0 {
		t.Fatalf("List after all ended = %v, want empty", queryItemIDs(empty))
	}
	if rows != 0 {
		t.Errorf("event rows read for empty window = %d, want 0", rows)
	}
}

// TestQueryListMatchesGetOnRandomBook checks that List's SQL prefilter does not
// exclude any item that filtering Get results by the same filter would return.
// It does not check filter semantics because queryFilterMatches mirrors
// listMatches, so the handwritten TestQueryListFilters cases cover each field.
func TestQueryListMatchesGetOnRandomBook(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	rng := rand.New(rand.NewSource(20261217))
	p1 := f.external.addProject("random/one")
	p2 := f.external.addProject("random/two")
	s1 := f.sessions.add("random-one", p1)
	s2 := f.sessions.add("random-two", p1)
	s3 := f.sessions.add("random-three", p1)
	sessionChoices := []session.SessionID{0, s1, s2, s3}
	projects := []external.ProjectID{p1, p2}
	kinds := []Kind{KindTask, KindUnit, KindWorkItem}

	type projectItems struct {
		tasks, units, works []ItemID
	}
	byProject := make(map[external.ProjectID]projectItems)
	itemKinds := make(map[ItemID]Kind)
	var allItems []ItemID
	for _, project := range projects {
		var pi projectItems
		for i := 0; i < 2; i++ {
			row := itemRow{ProjectID: project, Kind: KindTask, Title: fmt.Sprintf("task-%d-%d", project, i)}
			if owner := sessionChoices[rng.Intn(len(sessionChoices))]; owner != 0 {
				row.Owner = querySessionIDPtr(owner)
			}
			id := queryAddItem(t, f, row)
			pi.tasks = append(pi.tasks, id)
			itemKinds[id] = KindTask
		}
		for i := 0; i < 3; i++ {
			row := itemRow{ProjectID: project, Kind: KindUnit, Title: fmt.Sprintf("unit-%d-%d", project, i)}
			if owner := sessionChoices[rng.Intn(len(sessionChoices))]; owner != 0 {
				row.Owner = querySessionIDPtr(owner)
			}
			if rng.Intn(2) == 0 && len(pi.tasks) > 0 {
				row.Parent = queryItemIDPtr(pi.tasks[rng.Intn(len(pi.tasks))])
			}
			id := queryAddItem(t, f, row)
			pi.units = append(pi.units, id)
			itemKinds[id] = KindUnit
		}
		for i := 0; i < 2; i++ {
			row := itemRow{ProjectID: project, Kind: KindWorkItem, Title: fmt.Sprintf("work-%d-%d", project, i)}
			if rng.Intn(2) == 0 {
				if owner := sessionChoices[rng.Intn(len(sessionChoices))]; owner != 0 {
					row.Owner = querySessionIDPtr(owner)
				}
			}
			row.Parent = queryItemIDPtr(pi.units[rng.Intn(len(pi.units))])
			id := queryAddItem(t, f, row)
			pi.works = append(pi.works, id)
			itemKinds[id] = KindWorkItem
		}
		byProject[project] = pi
		for _, list := range [][]ItemID{pi.tasks, pi.units, pi.works} {
			allItems = append(allItems, list...)
		}
	}

	var eventTimes []time.Time
	recordEvent := func(id ItemID, event Event, assignee session.SessionID) {
		f.clock.Advance(time.Second)
		e := newEvent{Item: id, Event: event, Assignee: assignee}
		if event == EventStarted && rng.Intn(2) == 0 {
			e.Branch = fmt.Sprintf("branch/%d", id)
		}
		if event == EventSubmitted || event == EventApproved || event == EventLanded {
			e.Commit = fmt.Sprintf("commit-%d", rng.Intn(4))
		}
		f.event(t, "", e)
		eventTimes = append(eventTimes, f.clock.Now())
	}
	eventChoices := func(kind Kind) []Event {
		switch kind {
		case KindTask:
			return []Event{EventCompleted, EventWithdrawn, EventReopened}
		case KindUnit:
			return []Event{
				EventDispatched, EventReplanned, EventStarted, EventSubmitted,
				EventReturned, EventApproved, EventBoarded, EventUnboarded,
				EventLanded, EventCompleted, EventWithdrawn, EventReopened,
			}
		default:
			return []Event{EventStarted, EventCompleted, EventWithdrawn, EventReopened}
		}
	}
	for _, id := range allItems {
		recordEvent(id, EventCreated, 0)
		choices := eventChoices(itemKinds[id])
		for i := 0; i < rng.Intn(5); i++ {
			event := choices[rng.Intn(len(choices))]
			var assignee session.SessionID
			if event == EventDispatched && rng.Intn(4) != 0 {
				assignee = sessionChoices[1+rng.Intn(len(sessionChoices)-1)]
			}
			recordEvent(id, event, assignee)
		}
	}
	for _, project := range projects {
		pi := byProject[project]
		recordEvent(pi.units[0], EventLanded, 0)
		recordEvent(pi.units[0], EventReplanned, 0)
		recordEvent(pi.units[1], EventLanded, 0)
		recordEvent(pi.units[1], EventDispatched, 0)
	}

	var eventRows []eventRow
	if err := f.db.Where("event <> ?", EventCreated).Order("id ASC").Find(&eventRows).Error; err != nil {
		t.Fatalf("loading random events: %v", err)
	}
	for _, row := range eventRows {
		if rng.Intn(5) != 0 {
			continue
		}
		if err := f.db.Model(&eventRow{}).Where("id = ?", row.ID).Updates(map[string]any{
			"deleted_at":    eventTimes[len(eventTimes)-1],
			"delete_reason": "random deletion",
		}).Error; err != nil {
			t.Fatalf("deleting event %d: %v", row.ID, err)
		}
	}

	type depKey struct {
		waiter, on ItemID
		until      Event
		blocks     Step
	}
	seenDeps := make(map[depKey]bool)
	for i := 0; i < 8; i++ {
		project := projects[rng.Intn(len(projects))]
		pi := byProject[project]
		waiters := append(append([]ItemID(nil), pi.units...), pi.works...)
		waiter := waiters[rng.Intn(len(waiters))]
		pool := append(append(append([]ItemID(nil), pi.tasks...), pi.units...), pi.works...)
		on := pool[rng.Intn(len(pool))]
		until := EventStarted
		if rng.Intn(2) == 0 {
			until = EventApproved
		}
		blocks := StepStart
		if rng.Intn(2) == 0 {
			blocks = StepBoard
		}
		key := depKey{waiter: waiter, on: on, until: until, blocks: blocks}
		if seenDeps[key] {
			continue
		}
		seenDeps[key] = true
		if err := f.db.Create(&dependencyRow{
			ItemID: waiter, DependsOn: on, Until: until, Blocks: blocks, Reason: "random dependency",
		}).Error; err != nil {
			t.Fatalf("adding random dependency: %v", err)
		}
	}

	var ownerChoices, assigneeChoices []session.SessionID
	var endedTimes []time.Time
	seenOwner := make(map[session.SessionID]bool)
	seenAssignee := make(map[session.SessionID]bool)
	seenEnded := make(map[time.Time]bool)
	for _, id := range allItems {
		item, err := f.svc.Get(f.db, id)
		if err != nil {
			t.Fatalf("Get(%d) for random filters: %v", id, err)
		}
		if item.Owner != 0 && !seenOwner[item.Owner] {
			seenOwner[item.Owner] = true
			ownerChoices = append(ownerChoices, item.Owner)
		}
		if item.Assignee != 0 && !seenAssignee[item.Assignee] {
			seenAssignee[item.Assignee] = true
			assigneeChoices = append(assigneeChoices, item.Assignee)
		}
		if item.Ended && !item.EndedAt.IsZero() && !seenEnded[item.EndedAt] {
			seenEnded[item.EndedAt] = true
			endedTimes = append(endedTimes, item.EndedAt)
		}
	}
	sort.Slice(ownerChoices, func(i, j int) bool { return ownerChoices[i] < ownerChoices[j] })
	sort.Slice(assigneeChoices, func(i, j int) bool { return assigneeChoices[i] < assigneeChoices[j] })
	sort.Slice(endedTimes, func(i, j int) bool { return endedTimes[i].Before(endedTimes[j]) })
	randomOwner := func() session.SessionID {
		if len(ownerChoices) == 0 {
			return 0
		}
		return ownerChoices[rng.Intn(len(ownerChoices))]
	}
	randomAssignee := func() session.SessionID {
		if len(assigneeChoices) == 0 {
			return 0
		}
		return assigneeChoices[rng.Intn(len(assigneeChoices))]
	}
	randomEndedTime := func() time.Time {
		if len(endedTimes) == 0 || rng.Intn(4) == 0 {
			return time.Time{}
		}
		at := endedTimes[rng.Intn(len(endedTimes))]
		switch rng.Intn(3) {
		case 0:
			return at
		case 1:
			return at.Add(-time.Second)
		default:
			return at.Add(time.Second)
		}
	}
	filters := make([]Filter, 0, 40)
	for i := 0; i < 30; i++ {
		var filter Filter
		switch rng.Intn(4) {
		case 0:
			filter.Project = p1
		case 1:
			filter.Project = p2
		}
		if rng.Intn(2) == 0 {
			n := 1 + rng.Intn(len(kinds))
			perm := rng.Perm(len(kinds))
			for j := 0; j < n; j++ {
				filter.Kinds = append(filter.Kinds, kinds[perm[j]])
			}
		}
		if rng.Intn(3) == 0 {
			filter.Parent = allItems[rng.Intn(len(allItems))]
		}
		if rng.Intn(8) == 0 {
			filter.Item = allItems[rng.Intn(len(allItems))]
		}
		switch rng.Intn(3) {
		case 0:
			filter.Ended = queryBoolPtr(true)
		case 1:
			filter.Ended = queryBoolPtr(false)
		}
		if rng.Intn(4) == 0 {
			filter.EndedSince = randomEndedTime()
		}
		if rng.Intn(3) == 0 {
			filter.Owner = randomOwner()
		}
		if rng.Intn(3) == 0 {
			filter.Assignee = randomAssignee()
		}
		filters = append(filters, filter)
	}
	count := len(endedTimes)
	if count > 3 {
		count = 3
	}
	for _, at := range endedTimes[:count] {
		filters = append(filters, Filter{EndedSince: at})
	}
	count = len(ownerChoices)
	if count > 3 {
		count = 3
	}
	for _, owner := range ownerChoices[:count] {
		filters = append(filters, Filter{Owner: owner})
	}
	count = len(assigneeChoices)
	if count > 3 {
		count = 3
	}
	for _, assignee := range assigneeChoices[:count] {
		filters = append(filters, Filter{Assignee: assignee})
	}

	ownerNonEmpty, assigneeNonEmpty, endedSinceNonEmpty := 0, 0, 0
	for i, filter := range filters {
		got, err := f.svc.List(f.db, filter)
		if err != nil {
			t.Fatalf("List filter %d %+v: %v", i, filter, err)
		}
		if got == nil {
			t.Fatalf("List filter %d returned nil slice", i)
		}
		want := queryReferenceItems(t, f, filter)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("List filter %d = %v, want %v for filter %+v",
				i, queryItemIDs(got), queryItemIDs(want), filter)
		}
		if len(want) > 0 {
			if filter.Owner != 0 {
				ownerNonEmpty++
			}
			if filter.Assignee != 0 {
				assigneeNonEmpty++
			}
			if !filter.EndedSince.IsZero() {
				endedSinceNonEmpty++
			}
		}
	}
	if ownerNonEmpty < 3 || assigneeNonEmpty < 3 || endedSinceNonEmpty < 3 {
		t.Fatalf("non-empty expectations: owner=%d assignee=%d ended-since=%d, want at least 3 each",
			ownerNonEmpty, assigneeNonEmpty, endedSinceNonEmpty)
	}
}

// TestQueryEventsOrderFlagsAndDeleted checks Events order, status flags,
// recorded conditions, deletion filtering, empty slices, and not-found errors.
func TestQueryEventsOrderFlagsAndDeleted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	arch := f.sessions.add("architect", project)
	eng := f.sessions.add("engineer", project)
	t0 := f.clock.Now()

	unit := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "unit", Owner: querySessionIDPtr(arch)})
	created := f.event(t, "architect", newEvent{Item: unit, Event: EventCreated})
	f.clock.Advance(time.Minute)
	dispatched1 := f.event(t, "architect", newEvent{Item: unit, Event: EventDispatched, Assignee: eng})
	f.clock.Advance(time.Minute)
	dispatched2 := f.event(t, "architect", newEvent{Item: unit, Event: EventDispatched, Assignee: eng})
	f.clock.Advance(time.Minute)
	replanned := f.event(t, "engineer", newEvent{Item: unit, Event: EventReplanned, Note: "plan"})
	f.clock.Advance(time.Minute)
	submitted1 := f.event(t, "engineer", newEvent{Item: unit, Event: EventSubmitted, Commit: "c0"})
	f.clock.Advance(time.Minute)
	deleted := f.event(t, "engineer", newEvent{Item: unit, Event: EventReturned, Note: "wrong"})
	f.clock.Advance(time.Minute)
	started := f.event(t, "engineer", newEvent{Item: unit, Event: EventStarted, Branch: "feature/x"})
	f.clock.Advance(time.Minute)
	submitted2 := f.event(t, "engineer", newEvent{Item: unit, Event: EventSubmitted, Commit: "deadbee", Base: "base123", Note: "done"})
	f.clock.Advance(time.Minute)
	boarded := f.event(t, "engineer", newEvent{Item: unit, Event: EventBoarded, Branch: "segment-1"})
	if err := f.db.Model(&eventRow{}).Where("id = ?", deleted).Updates(map[string]any{
		"deleted_at": f.clock.Now(), "deleted_by": eng, "delete_reason": "entered by mistake",
	}).Error; err != nil {
		t.Fatalf("deleting event: %v", err)
	}

	records, err := f.svc.Events(f.db, unit)
	if err != nil {
		t.Fatalf("Events(unit): %v", err)
	}
	if records == nil {
		t.Fatal("Events(unit) returned nil slice")
	}
	wantIDs := []EventID{created, dispatched1, dispatched2, replanned, submitted1, started, submitted2, boarded}
	wantFlags := []bool{true, true, false, false, true, true, true, true}
	if len(records) != len(wantIDs) {
		t.Fatalf("Events(unit) returned %d records, want %d: %+v", len(records), len(wantIDs), records)
	}
	for i, record := range records {
		if record.ID != wantIDs[i] {
			t.Errorf("record[%d].ID = %d, want %d", i, record.ID, wantIDs[i])
		}
		if record.Item != unit {
			t.Errorf("record[%d].Item = %d, want %d", i, record.Item, unit)
		}
		if record.ChangesStatus != wantFlags[i] {
			t.Errorf("record[%d] (%s) ChangesStatus = %v, want %v", i, record.Event, record.ChangesStatus, wantFlags[i])
		}
		if record.Backfilled {
			t.Errorf("record[%d] unexpectedly backfilled", i)
		}
		if record.ID == deleted {
			t.Errorf("deleted event %d was returned", deleted)
		}
	}
	if !records[0].At.Equal(t0) || records[0].By != arch {
		t.Errorf("created event = %+v, want at %v by %d", records[0], t0, arch)
	}
	if records[1].Assignee != eng || records[1].By != arch {
		t.Errorf("first dispatched event = %+v", records[1])
	}
	if records[3].By != eng || records[3].Note != "plan" {
		t.Errorf("replanned event = %+v", records[3])
	}
	if records[5].Branch != "feature/x" || records[5].StartMet == nil || !*records[5].StartMet ||
		records[5].BoardMet != nil || records[5].ChildrenEnded != nil {
		t.Errorf("started event conditions = %+v", records[5])
	}
	if records[6].Commit != "deadbee" || records[6].Base != "base123" || records[6].Note != "done" {
		t.Errorf("second submitted event = %+v", records[6])
	}
	if records[7].BoardMet == nil || !*records[7].BoardMet || records[7].StartMet != nil || records[7].ChildrenEnded != nil {
		t.Errorf("boarded event conditions = %+v", records[7])
	}

	task := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindTask, Title: "task"})
	child := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: queryItemIDPtr(task), Title: "child"})
	f.event(t, "", newEvent{Item: task, Event: EventCreated})
	f.event(t, "", newEvent{Item: child, Event: EventCreated})
	f.clock.Advance(time.Minute)
	f.event(t, "", newEvent{Item: task, Event: EventCompleted})
	taskRecords, err := f.svc.Events(f.db, task)
	if err != nil {
		t.Fatalf("Events(task): %v", err)
	}
	if len(taskRecords) != 2 || taskRecords[1].ChildrenEnded == nil || *taskRecords[1].ChildrenEnded {
		t.Fatalf("task completed event = %+v, want ChildrenEnded false", taskRecords)
	}

	empty := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "empty"})
	emptyRecords, err := f.svc.Events(f.db, empty)
	if err != nil {
		t.Fatalf("Events(empty): %v", err)
	}
	if emptyRecords == nil || len(emptyRecords) != 0 {
		t.Fatalf("Events(empty) = %#v, want empty non-nil slice", emptyRecords)
	}
	_, err = f.svc.Events(f.db, 999999)
	loadTestCheckCode(t, err, apperr.NotFound)
}

// TestQueryEventsManyMatchesEvents checks EventsMany ordering, duplicate IDs,
// empty items and lists, deletion filtering, and not-found errors.
func TestQueryEventsManyMatchesEvents(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.sessions.add("architect", project)
	eng := f.sessions.add("engineer", project)

	itemA := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "A"})
	itemB := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "B"})
	empty := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "empty"})
	f.event(t, "architect", newEvent{Item: itemA, Event: EventCreated})
	f.clock.Advance(time.Minute)
	f.event(t, "architect", newEvent{Item: itemA, Event: EventDispatched, Assignee: eng})
	f.clock.Advance(time.Minute)
	deleted := f.event(t, "engineer", newEvent{Item: itemA, Event: EventReplanned, Note: "mistake"})
	if err := f.db.Model(&eventRow{}).Where("id = ?", deleted).Updates(map[string]any{
		"deleted_at": f.clock.Now(), "deleted_by": eng, "delete_reason": "mistake",
	}).Error; err != nil {
		t.Fatalf("deleting event: %v", err)
	}
	f.clock.Advance(time.Minute)
	submittedA := f.event(t, "engineer", newEvent{Item: itemA, Event: EventSubmitted, Commit: "deadbee"})
	unitID := itemA
	if err := f.db.Create(&metricRow{
		ProjectID: project, ItemID: &unitID, EventID: &submittedA,
		Name: "reported", Value: 3, At: f.clock.Now(),
	}).Error; err != nil {
		t.Fatalf("creating event metric: %v", err)
	}
	f.event(t, "architect", newEvent{Item: itemB, Event: EventCreated})
	f.clock.Advance(time.Minute)
	f.event(t, "architect", newEvent{Item: itemB, Event: EventCompleted})

	got, err := f.svc.EventsMany(f.db, []ItemID{itemB, itemA, itemB, empty})
	if err != nil {
		t.Fatalf("EventsMany: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("EventsMany entries = %d, want 3", len(got))
	}
	for _, id := range []ItemID{itemA, itemB, empty} {
		want, wantErr := f.svc.Events(f.db, id)
		if wantErr != nil {
			t.Fatalf("Events(%d): %v", id, wantErr)
		}
		if !reflect.DeepEqual(got[id], want) {
			t.Errorf("EventsMany[%d] = %+v, want Events %+v", id, got[id], want)
		}
	}
	if got[empty] == nil || len(got[empty]) != 0 {
		t.Errorf("EventsMany[%d] = %#v, want non-nil empty slice", empty, got[empty])
	}
	eventMetric := got[itemA][2].Metrics["reported"]
	if eventMetric != 3 {
		t.Errorf("EventsMany event metric = %v, want 3", eventMetric)
	}

	none, err := f.svc.EventsMany(f.db, nil)
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("EventsMany(nil) = %#v, %v; want empty non-nil map", none, err)
	}
	_, err = f.svc.EventsMany(f.db, []ItemID{itemA, 999999})
	loadTestCheckCode(t, err, apperr.NotFound)
}

// TestQueryEventsManyQueryCountIndependentOfItemCount checks EventsMany issues
// the same number of queries for a small and a larger item set.
func TestQueryEventsManyQueryCountIndependentOfItemCount(t *testing.T) {
	t.Parallel()
	build := func(start, count int) ([]ItemID, int) {
		f := newFixture(t)
		project := f.external.addProject("example/app")
		ids := make([]ItemID, 0, count)
		for i := 0; i < count; i++ {
			id := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "unit"})
			f.event(t, "", newEvent{Item: id, Event: EventCreated})
			f.clock.Advance(time.Minute)
			f.event(t, "", newEvent{Item: id, Event: EventStarted})
			f.clock.Advance(time.Minute)
			f.event(t, "", newEvent{Item: id, Event: EventSubmitted, Commit: "deadbee"})
			ids = append(ids, id)
		}
		var got map[ItemID][]EventRecord
		queries := loadTestCountQueries(t, f.db, func() {
			var queryErr error
			got, queryErr = f.svc.EventsMany(f.db, ids)
			if queryErr != nil {
				t.Fatalf("EventsMany: %v", queryErr)
			}
		})
		if len(got) != count {
			t.Fatalf("EventsMany keys = %d, want %d", len(got), count)
		}
		for _, id := range ids {
			if len(got[id]) != 3 {
				t.Fatalf("EventsMany[%d] = %d events, want 3", id, len(got[id]))
			}
		}
		return ids, queries
	}
	_, small := build(0, 5)
	_, large := build(5, 50)
	if small == 0 || small != large {
		t.Errorf("EventsMany queries for 5 items = %d, for 50 items = %d; want equal and positive", small, large)
	}
}

// TestQueryEventsSinceOrderAndKinds checks EventsSince ordering across
// backfills, per-item Events concatenation, kind filters, the since boundary,
// project isolation, and status flags computed from full item histories.
func TestQueryEventsSinceOrderAndKinds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p1 := f.external.addProject("one/app")
	p2 := f.external.addProject("two/app")
	arch := f.sessions.add("arch", p1)
	eng := f.sessions.add("eng", p1)

	itemA := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Title: "A"})
	itemB := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Title: "B", Owner: querySessionIDPtr(arch)})
	itemC := queryAddItem(t, f, itemRow{ProjectID: p2, Kind: KindUnit, Title: "C"})
	t0 := f.clock.Now()
	createdA := f.event(t, "", newEvent{Item: itemA, Event: EventCreated})
	createdB := f.event(t, "", newEvent{Item: itemB, Event: EventCreated})
	createdC := f.event(t, "", newEvent{Item: itemC, Event: EventCreated})

	t1 := queryAdvance(f, 10*time.Minute)
	submittedA := f.event(t, "eng", newEvent{Item: itemA, Event: EventSubmitted, Commit: "a1"})
	dispatched1B := f.event(t, "arch", newEvent{Item: itemB, Event: EventDispatched, Assignee: eng})
	f.event(t, "", newEvent{Item: itemC, Event: EventDispatched})

	t2 := queryAdvance(f, 10*time.Minute)
	dispatched2B := f.event(t, "arch", newEvent{Item: itemB, Event: EventDispatched, Assignee: eng})

	t3 := queryAdvance(f, 10*time.Minute)
	backfilledA := f.event(t, "eng", newEvent{Item: itemA, Event: EventDispatched, Assignee: eng, Before: submittedA})

	t4 := queryAdvance(f, 10*time.Minute)
	deletedB := f.event(t, "eng", newEvent{Item: itemB, Event: EventReplanned})
	if err := f.db.Model(&eventRow{}).Where("id = ?", deletedB).Updates(map[string]any{
		"deleted_at": t4, "deleted_by": eng, "delete_reason": "mistake",
	}).Error; err != nil {
		t.Fatalf("deleting event: %v", err)
	}

	t5 := queryAdvance(f, 10*time.Minute)
	startedB := f.event(t, "eng", newEvent{Item: itemB, Event: EventStarted, Branch: "feature/b"})

	projectItems := func(project external.ProjectID) []ItemID {
		var rows []itemRow
		if err := f.db.Select("id").Where("project_id = ?", project).Order("id ASC").Find(&rows).Error; err != nil {
			t.Fatalf("loading project items: %v", err)
		}
		out := make([]ItemID, len(rows))
		for i, row := range rows {
			out[i] = row.ID
		}
		return out
	}
	reference := func(project external.ProjectID, kinds []Event, since time.Time) []EventRecord {
		want := make([]EventRecord, 0)
		for _, id := range projectItems(project) {
			records, err := f.svc.Events(f.db, id)
			if err != nil {
				t.Fatalf("Events(%d): %v", id, err)
			}
			for _, record := range records {
				if record.At.Before(since) {
					continue
				}
				if len(kinds) > 0 && !slices.Contains(kinds, record.Event) {
					continue
				}
				want = append(want, record)
			}
		}
		return want
	}
	check := func(name string, project external.ProjectID, kinds []Event, since time.Time) []EventRecord {
		t.Helper()
		got, err := f.svc.EventsSince(f.db, project, kinds, since)
		if err != nil {
			t.Fatalf("%s: EventsSince: %v", name, err)
		}
		if got == nil {
			t.Fatalf("%s: EventsSince returned nil slice", name)
		}
		want := reference(project, kinds, since)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: EventsSince = %+v, want per-item Events concatenation %+v", name, got, want)
		}
		return got
	}

	all := check("from start", p1, nil, t0)
	wantAllIDs := []EventID{createdA, backfilledA, submittedA, createdB, dispatched1B, dispatched2B, startedB}
	gotAllIDs := make([]EventID, len(all))
	for i, record := range all {
		gotAllIDs[i] = record.ID
		if record.Item == itemC {
			t.Errorf("project two event %d leaked into project one", record.ID)
		}
	}
	if !slices.Equal(gotAllIDs, wantAllIDs) {
		t.Fatalf("from start IDs = %v, want %v", gotAllIDs, wantAllIDs)
	}
	if !all[1].Backfilled || all[1].StartMet != nil || all[1].BoardMet != nil || all[1].ChildrenEnded != nil {
		t.Errorf("backfilled event = %+v, want Backfilled true and nil conditions", all[1])
	}
	if all[5].ChangesStatus {
		t.Errorf("repeated dispatched event %d ChangesStatus = true, want false", all[5].ID)
	}

	fromT1 := check("from T1 inclusive", p1, nil, t1)
	wantT1IDs := []EventID{backfilledA, submittedA, dispatched1B, dispatched2B, startedB}
	gotT1IDs := make([]EventID, len(fromT1))
	for i, record := range fromT1 {
		gotT1IDs[i] = record.ID
	}
	if !slices.Equal(gotT1IDs, wantT1IDs) {
		t.Fatalf("from T1 IDs = %v, want %v", gotT1IDs, wantT1IDs)
	}
	if !fromT1[2].At.Equal(t1) {
		t.Errorf("event at T1 has At = %v, want %v", fromT1[2].At, t1)
	}

	fromT2 := check("from T2 inclusive", p1, nil, t2)
	wantT2IDs := []EventID{backfilledA, dispatched2B, startedB}
	gotT2IDs := make([]EventID, len(fromT2))
	for i, record := range fromT2 {
		gotT2IDs[i] = record.ID
	}
	if !slices.Equal(gotT2IDs, wantT2IDs) {
		t.Fatalf("from T2 IDs = %v, want %v", gotT2IDs, wantT2IDs)
	}

	mid := check("midway between T1 and T2", p1, nil, t1.Add(5*time.Minute))
	wantMidIDs := []EventID{backfilledA, dispatched2B, startedB}
	gotMidIDs := make([]EventID, len(mid))
	for i, record := range mid {
		gotMidIDs[i] = record.ID
	}
	if !slices.Equal(gotMidIDs, wantMidIDs) {
		t.Fatalf("midway IDs = %v, want %v", gotMidIDs, wantMidIDs)
	}
	if mid[1].ChangesStatus {
		t.Errorf("second dispatched event ChangesStatus = true, want false from full history")
	}

	for _, tc := range []struct {
		name  string
		kinds []Event
	}{
		{"empty kinds", []Event{}},
		{"dispatched only", []Event{EventDispatched}},
		{"submitted only", []Event{EventSubmitted}},
		{"submitted and started", []Event{EventSubmitted, EventStarted}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := check(tc.name, p1, tc.kinds, t0)
			for _, record := range got {
				if len(tc.kinds) > 0 && !slices.Contains(tc.kinds, record.Event) {
					t.Errorf("%s returned kind %q", tc.name, record.Event)
				}
			}
		})
	}

	check("project two", p2, nil, t0)
	_, err := f.svc.EventsSince(f.db, p2, nil, t0)
	if err != nil {
		t.Fatalf("EventsSince project two: %v", err)
	}
	projectTwo, err := f.svc.EventsSince(f.db, p2, nil, t0)
	if err != nil {
		t.Fatalf("EventsSince project two: %v", err)
	}
	if len(projectTwo) != 2 || projectTwo[0].ID != createdC || projectTwo[1].Event != EventDispatched {
		t.Fatalf("project two events = %+v, want created and dispatched", projectTwo)
	}
	afterAll := check("after all", p1, nil, t5.Add(time.Minute))
	if len(afterAll) != 0 {
		t.Fatalf("after all returned %d events, want none", len(afterAll))
	}
	_ = t3
}

// TestQueryEventsSinceReadsEventsOnce checks all-kinds EventsSince reads the project's event rows once and filters since in memory.
func TestQueryEventsSinceReadsEventsOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p1 := f.external.addProject("one/app")
	p2 := f.external.addProject("two/app")
	itemA := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Title: "A"})
	itemB := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Title: "B"})
	itemC := queryAddItem(t, f, itemRow{ProjectID: p2, Kind: KindUnit, Title: "C"})
	f.event(t, "", newEvent{Item: itemA, Event: EventCreated})
	queryAdvance(f, time.Minute)
	mid := f.clock.Now()
	f.event(t, "", newEvent{Item: itemA, Event: EventStarted, Branch: "feat/a"})
	f.event(t, "", newEvent{Item: itemB, Event: EventCreated})
	deleted := f.event(t, "", newEvent{Item: itemB, Event: EventReplanned})
	f.event(t, "", newEvent{Item: itemC, Event: EventCreated})
	if err := f.db.Model(&eventRow{}).Where("id = ?", deleted).Update("deleted_at", mid).Error; err != nil {
		t.Fatalf("deleting event: %v", err)
	}

	var all []EventRecord
	rows := countEventRowsRead(t, f.db, func() {
		var err error
		all, err = f.svc.EventsSince(f.db, p1, nil, time.Time{})
		if err != nil {
			t.Fatalf("EventsSince all: %v", err)
		}
	})
	if len(all) != 3 || rows != 3 {
		t.Fatalf("EventsSince all returned %d records and read %d rows, want 3 and 3", len(all), rows)
	}
	var recent []EventRecord
	rows = countEventRowsRead(t, f.db, func() {
		var err error
		recent, err = f.svc.EventsSince(f.db, p1, nil, mid)
		if err != nil {
			t.Fatalf("EventsSince since: %v", err)
		}
	})
	if len(recent) != 2 || rows != 3 {
		t.Fatalf("EventsSince since returned %d records and read %d rows, want 2 and 3", len(recent), rows)
	}
}

// TestQueryDependenciesStepMetAndChildren checks Dependencies order and
// met/never-met flags, StepMet, and ChildrenEnded.
func TestQueryDependenciesStepMetAndChildren(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")

	task := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindTask, Title: "task"})
	waiter := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: queryItemIDPtr(task), Title: "waiter"})
	empty := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: queryItemIDPtr(task), Title: "empty"})
	targetStarted := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "started"})
	targetEnded := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "ended"})
	targetOpen := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "open"})
	targetOpen2 := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "open two"})
	waiter2 := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "waiter two"})

	for _, id := range []ItemID{task, waiter, empty, targetStarted, targetEnded, targetOpen, targetOpen2, waiter2} {
		f.event(t, "", newEvent{Item: id, Event: EventCreated})
	}
	f.event(t, "", newEvent{Item: targetStarted, Event: EventStarted})
	f.event(t, "", newEvent{Item: targetEnded, Event: EventWithdrawn})

	depsToAdd := []dependencyRow{
		{ItemID: waiter, DependsOn: targetStarted, Until: EventStarted, Blocks: StepStart, Reason: "started"},
		{ItemID: waiter, DependsOn: targetEnded, Until: EventStarted, Blocks: StepStart, Reason: "never"},
		{ItemID: waiter, DependsOn: targetOpen, Until: EventStarted, Blocks: StepStart, Reason: "open"},
		{ItemID: waiter, DependsOn: targetOpen, Until: EventApproved, Blocks: StepBoard, Reason: "board"},
		{ItemID: waiter2, DependsOn: targetOpen2, Until: EventStarted, Blocks: StepStart, Reason: "later"},
	}
	for _, row := range depsToAdd {
		if err := f.db.Create(&row).Error; err != nil {
			t.Fatalf("adding dependency: %v", err)
		}
	}

	deps, err := f.svc.Dependencies(f.db, waiter)
	if err != nil {
		t.Fatalf("Dependencies(waiter): %v", err)
	}
	if len(deps) != 4 {
		t.Fatalf("Dependencies(waiter) = %+v, want 4", deps)
	}
	wantDeps := []Dependency{
		{On: targetStarted, Until: EventStarted, Blocks: StepStart, Reason: "started", Met: true, NeverMet: false},
		{On: targetEnded, Until: EventStarted, Blocks: StepStart, Reason: "never", Met: false, NeverMet: true},
		{On: targetOpen, Until: EventStarted, Blocks: StepStart, Reason: "open", Met: false, NeverMet: false},
		{On: targetOpen, Until: EventApproved, Blocks: StepBoard, Reason: "board", Met: false, NeverMet: false},
	}
	if !reflect.DeepEqual(deps, wantDeps) {
		t.Fatalf("Dependencies(waiter) = %+v, want %+v", deps, wantDeps)
	}

	emptyDeps, err := f.svc.Dependencies(f.db, empty)
	if err != nil {
		t.Fatalf("Dependencies(empty): %v", err)
	}
	if emptyDeps == nil || len(emptyDeps) != 0 {
		t.Fatalf("Dependencies(empty) = %#v, want empty non-nil slice", emptyDeps)
	}
	_, err = f.svc.Dependencies(f.db, 999999)
	loadTestCheckCode(t, err, apperr.NotFound)

	for _, tc := range []struct {
		name string
		id   ItemID
		step Step
		want bool
	}{
		{"waiter start blocked", waiter, StepStart, false},
		{"waiter board blocked", waiter, StepBoard, false},
		{"empty start met", empty, StepStart, true},
		{"empty board met", empty, StepBoard, true},
		{"waiter two start unmet", waiter2, StepStart, false},
	} {
		got, stepErr := f.svc.StepMet(f.db, tc.id, tc.step)
		if stepErr != nil {
			t.Fatalf("%s: StepMet: %v", tc.name, stepErr)
		}
		if got != tc.want {
			t.Errorf("%s: StepMet = %v, want %v", tc.name, got, tc.want)
		}
	}
	_, err = f.svc.StepMet(f.db, 999999, StepStart)
	loadTestCheckCode(t, err, apperr.NotFound)

	f.event(t, "", newEvent{Item: targetOpen2, Event: EventStarted})
	met, err := f.svc.StepMet(f.db, waiter2, StepStart)
	if err != nil {
		t.Fatalf("StepMet(waiter2) after target started: %v", err)
	}
	if !met {
		t.Error("StepMet(waiter2) = false, want true after target started")
	}
	waiter2Deps, err := f.svc.Dependencies(f.db, waiter2)
	if err != nil {
		t.Fatalf("Dependencies(waiter2): %v", err)
	}
	if len(waiter2Deps) != 1 || !waiter2Deps[0].Met {
		t.Fatalf("Dependencies(waiter2) = %+v, want met", waiter2Deps)
	}

	childTask := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindTask, Title: "child task"})
	child := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Parent: queryItemIDPtr(childTask), Title: "child"})
	noUnitTask := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindTask, Title: "no units"})
	for _, id := range []ItemID{childTask, child, noUnitTask} {
		f.event(t, "", newEvent{Item: id, Event: EventCreated})
	}
	ended, err := f.svc.ChildrenEnded(f.db, childTask)
	if err != nil {
		t.Fatalf("ChildrenEnded(open): %v", err)
	}
	if ended {
		t.Error("ChildrenEnded(open) = true, want false")
	}
	f.event(t, "", newEvent{Item: child, Event: EventCompleted})
	ended, err = f.svc.ChildrenEnded(f.db, childTask)
	if err != nil {
		t.Fatalf("ChildrenEnded(ended): %v", err)
	}
	if !ended {
		t.Error("ChildrenEnded(ended) = false, want true")
	}
	noUnits, err := f.svc.ChildrenEnded(f.db, noUnitTask)
	if err != nil {
		t.Fatalf("ChildrenEnded(no units): %v", err)
	}
	if !noUnits {
		t.Error("ChildrenEnded(no units) = false, want true")
	}
	_, err = f.svc.ChildrenEnded(f.db, 999999)
	loadTestCheckCode(t, err, apperr.NotFound)
}

// TestQueryBlockedStates checks Blocked for every status of a unit, for work
// items, and for tasks, including dependencies that gate the matching step.
func TestQueryBlockedStates(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")

	cases := []struct {
		name       string
		events     []Event
		blocks     Step
		wantBlock  bool
		wantStep   Step
		sinceEvent Event
	}{
		{"created", nil, StepStart, true, StepStart, EventCreated},
		{"dispatched", []Event{EventDispatched}, StepStart, true, StepStart, EventCreated},
		{"started", []Event{EventDispatched, EventStarted}, StepStart, false, "", ""},
		{"submitted", []Event{EventDispatched, EventStarted, EventSubmitted}, StepStart, false, "", ""},
		{"returned", []Event{EventDispatched, EventStarted, EventSubmitted, EventReturned}, StepStart, true, StepStart, EventReturned},
		{"approved", []Event{EventDispatched, EventStarted, EventSubmitted, EventApproved}, StepBoard, true, StepBoard, EventApproved},
		{"boarded", []Event{EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded}, StepBoard, false, "", ""},
		{"unboarded", []Event{EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded, EventUnboarded}, StepBoard, true, StepBoard, EventUnboarded},
		{"landed", []Event{EventDispatched, EventStarted, EventSubmitted, EventApproved, EventBoarded, EventLanded}, StepBoard, false, "", ""},
		{"completed", []Event{EventCompleted}, StepStart, false, "", ""},
		{"withdrawn", []Event{EventWithdrawn}, StepStart, false, "", ""},
		{"reopened", []Event{EventCompleted, EventReopened}, StepStart, true, StepStart, EventReopened},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: tc.name + " target"})
			waiter := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: tc.name + " waiter"})
			f.event(t, "", newEvent{Item: target, Event: EventCreated})
			createdAt := f.clock.Now()
			f.event(t, "", newEvent{Item: waiter, Event: EventCreated})
			var since time.Time
			if tc.sinceEvent == EventCreated {
				since = createdAt
			}
			for _, event := range tc.events {
				f.clock.Advance(time.Second)
				f.event(t, "", newEvent{Item: waiter, Event: event})
				if event == tc.sinceEvent {
					since = f.clock.Now()
				}
			}
			until := EventStarted
			if tc.blocks == StepBoard {
				until = EventApproved
			}
			if err := f.db.Create(&dependencyRow{
				ItemID: waiter, DependsOn: target, Until: until, Blocks: tc.blocks, Reason: "wait",
			}).Error; err != nil {
				t.Fatalf("adding dependency: %v", err)
			}
			blocked, err := f.svc.Blocked(f.db, waiter)
			if err != nil {
				t.Fatalf("Blocked: %v", err)
			}
			if !tc.wantBlock {
				if blocked != nil {
					t.Fatalf("Blocked = %+v, want nil", blocked)
				}
				return
			}
			if blocked == nil {
				t.Fatal("Blocked = nil, want non-nil")
			}
			if blocked.Step != tc.wantStep {
				t.Errorf("Blocked.Step = %q, want %q", blocked.Step, tc.wantStep)
			}
			if len(blocked.Dependencies) != 1 {
				t.Fatalf("Blocked.Dependencies = %+v, want one", blocked.Dependencies)
			}
			dep := blocked.Dependencies[0]
			if dep.On != target || dep.Blocks != tc.wantStep || dep.Met || dep.NeverMet || dep.Reason != "wait" {
				t.Errorf("Blocked.Dependencies[0] = %+v", dep)
			}
			if !blocked.Since.Equal(since) {
				t.Errorf("Blocked.Since = %v, want %v", blocked.Since, since)
			}
		})
	}

	t.Run("approved with only start dependency is not blocked", func(t *testing.T) {
		target := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "start target"})
		waiter := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "start waiter"})
		f.event(t, "", newEvent{Item: target, Event: EventCreated})
		f.event(t, "", newEvent{Item: waiter, Event: EventCreated})
		for _, event := range []Event{EventDispatched, EventStarted, EventSubmitted, EventApproved} {
			f.event(t, "", newEvent{Item: waiter, Event: event})
		}
		if err := f.db.Create(&dependencyRow{
			ItemID: waiter, DependsOn: target, Until: EventStarted, Blocks: StepStart, Reason: "start",
		}).Error; err != nil {
			t.Fatalf("adding dependency: %v", err)
		}
		blocked, err := f.svc.Blocked(f.db, waiter)
		if err != nil {
			t.Fatalf("Blocked: %v", err)
		}
		if blocked != nil {
			t.Fatalf("Blocked = %+v, want nil", blocked)
		}
	})

	t.Run("work item blocked at start", func(t *testing.T) {
		target := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "work target"})
		unit := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "work unit"})
		work := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindWorkItem, Parent: queryItemIDPtr(unit), Title: "work"})
		f.event(t, "", newEvent{Item: target, Event: EventCreated})
		f.event(t, "", newEvent{Item: unit, Event: EventCreated})
		workCreated := f.clock.Now()
		f.event(t, "", newEvent{Item: work, Event: EventCreated})
		if err := f.db.Create(&dependencyRow{
			ItemID: work, DependsOn: target, Until: EventStarted, Blocks: StepStart, Reason: "work wait",
		}).Error; err != nil {
			t.Fatalf("adding dependency: %v", err)
		}
		blocked, err := f.svc.Blocked(f.db, work)
		if err != nil {
			t.Fatalf("Blocked(work): %v", err)
		}
		if blocked == nil || blocked.Step != StepStart || !blocked.Since.Equal(workCreated) {
			t.Fatalf("Blocked(work) = %+v, want start since %v", blocked, workCreated)
		}
		f.clock.Advance(time.Second)
		f.event(t, "", newEvent{Item: work, Event: EventStarted})
		blocked, err = f.svc.Blocked(f.db, work)
		if err != nil {
			t.Fatalf("Blocked(work started): %v", err)
		}
		if blocked != nil {
			t.Fatalf("Blocked(work started) = %+v, want nil", blocked)
		}
	})

	t.Run("task is not blocked", func(t *testing.T) {
		target := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "task target"})
		task := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindTask, Title: "task"})
		f.event(t, "", newEvent{Item: target, Event: EventCreated})
		f.event(t, "", newEvent{Item: task, Event: EventCreated})
		if err := f.db.Create(&dependencyRow{
			ItemID: task, DependsOn: target, Until: EventStarted, Blocks: StepStart, Reason: "ignored",
		}).Error; err != nil {
			t.Fatalf("adding dependency: %v", err)
		}
		blocked, err := f.svc.Blocked(f.db, task)
		if err != nil {
			t.Fatalf("Blocked(task): %v", err)
		}
		if blocked != nil {
			t.Fatalf("Blocked(task) = %+v, want nil", blocked)
		}
	})

	_, err := f.svc.Blocked(f.db, 999999)
	loadTestCheckCode(t, err, apperr.NotFound)
}

// TestQueryBlockedMany checks BlockedMany for empty, duplicate, blocked and
// unblocked IDs, missing IDs, and agreement with Blocked.
func TestQueryBlockedMany(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")

	target := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "unmet target"})
	waiter := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "blocked waiter"})
	metTarget := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "met target"})
	freeWaiter := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "unblocked waiter"})
	task := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindTask, Title: "task"})
	f.event(t, "", newEvent{Item: target, Event: EventCreated})
	f.event(t, "", newEvent{Item: waiter, Event: EventCreated})
	f.event(t, "", newEvent{Item: metTarget, Event: EventCreated})
	f.event(t, "", newEvent{Item: metTarget, Event: EventStarted})
	f.event(t, "", newEvent{Item: freeWaiter, Event: EventCreated})
	f.event(t, "", newEvent{Item: task, Event: EventCreated})
	for _, dep := range []dependencyRow{
		{ItemID: waiter, DependsOn: target, Until: EventStarted, Blocks: StepStart, Reason: "unmet"},
		{ItemID: freeWaiter, DependsOn: metTarget, Until: EventStarted, Blocks: StepStart, Reason: "met"},
		{ItemID: task, DependsOn: target, Until: EventStarted, Blocks: StepStart, Reason: "task"},
	} {
		if err := f.db.Create(&dep).Error; err != nil {
			t.Fatalf("adding dependency: %v", err)
		}
	}

	for name, ids := range map[string][]ItemID{"nil": nil, "empty": {}} {
		got, err := f.svc.BlockedMany(f.db, ids)
		if err != nil {
			t.Fatalf("BlockedMany(%s): %v", name, err)
		}
		if got == nil || len(got) != 0 {
			t.Errorf("BlockedMany(%s) = %#v, want non-nil empty map", name, got)
		}
	}

	ids := []ItemID{waiter, freeWaiter, task, waiter}
	many, err := f.svc.BlockedMany(f.db, ids)
	if err != nil {
		t.Fatalf("BlockedMany: %v", err)
	}
	if len(many) != 3 {
		t.Fatalf("BlockedMany returned %d entries, want 3 unique items", len(many))
	}
	if many[waiter] == nil {
		t.Error("BlockedMany[waiter] = nil, want blocking")
	}
	if got, ok := many[freeWaiter]; !ok || got != nil {
		t.Errorf("BlockedMany[freeWaiter] = %+v, present=%v; want present nil", got, ok)
	}
	if got, ok := many[task]; !ok || got != nil {
		t.Errorf("BlockedMany[task] = %+v, present=%v; want present nil", got, ok)
	}
	for _, id := range []ItemID{waiter, freeWaiter, task} {
		one, blockedErr := f.svc.Blocked(f.db, id)
		if blockedErr != nil {
			t.Fatalf("Blocked(%d): %v", id, blockedErr)
		}
		if !reflect.DeepEqual(many[id], one) {
			t.Errorf("BlockedMany[%d] = %+v, Blocked = %+v", id, many[id], one)
		}
	}

	missing, err := f.svc.BlockedMany(f.db, []ItemID{waiter, 999999, freeWaiter})
	loadTestCheckCode(t, err, apperr.NotFound)
	if len(missing) != 0 {
		t.Errorf("BlockedMany with missing ID returned partial results: %#v", missing)
	}
}

// TestQueryBlockedSpansFlow checks BlockedSpans through adding, removing,
// re-adding, and satisfying a dependency, with starts inside and at boundaries
// of the requested interval.
func TestQueryBlockedSpansFlow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.sessions.add("architect", project)
	f.sessions.add("engineer", project)
	t0 := f.clock.Now()

	waiter := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "waiter"})
	target := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "target"})
	f.event(t, "", newEvent{Item: waiter, Event: EventCreated})
	f.event(t, "", newEvent{Item: target, Event: EventCreated})

	checkSpans := func(name string, id ItemID, step Step, since time.Time, want []Span) {
		t.Helper()
		got, err := f.svc.BlockedSpans(f.db, id, step, since)
		if err != nil {
			t.Fatalf("%s: BlockedSpans: %v", name, err)
		}
		if got == nil {
			t.Fatalf("%s: BlockedSpans returned nil slice", name)
		}
		if len(got) != len(want) {
			t.Fatalf("%s: BlockedSpans = %+v, want %+v", name, got, want)
		}
		for i := range want {
			if !got[i].From.Equal(want[i].From) || !got[i].To.Equal(want[i].To) {
				t.Fatalf("%s: span %d = %+v, want %+v", name, i, got[i], want[i])
			}
		}
	}

	noDeps, err := f.svc.BlockedSpans(f.db, waiter, StepStart, t0)
	if err != nil {
		t.Fatalf("BlockedSpans without dependencies: %v", err)
	}
	if noDeps == nil || len(noDeps) != 0 {
		t.Fatalf("BlockedSpans without dependencies = %#v, want empty non-nil", noDeps)
	}

	t1 := queryAdvance(f, 10*time.Minute)
	queryUpdateOK(t, f, "architect", map[string]any{
		"item": strconv.FormatInt(int64(waiter), 10),
		"add_dependencies": []map[string]any{{
			"on": strconv.FormatInt(int64(target), 10), "until": "started", "blocks": "start", "reason": "wait",
		}},
	})
	checkSpans("after add", waiter, StepStart, t0, []Span{{From: t1}})
	checkSpans("after add from middle", waiter, StepStart, t1.Add(5*time.Minute), []Span{{From: t1.Add(5 * time.Minute)}})
	blocked, err := f.svc.Blocked(f.db, waiter)
	if err != nil {
		t.Fatalf("Blocked after add: %v", err)
	}
	if blocked == nil || blocked.Step != StepStart || !blocked.Since.Equal(t1) {
		t.Fatalf("Blocked after add = %+v, want start since %v", blocked, t1)
	}

	t2 := queryAdvance(f, 10*time.Minute)
	queryUpdateOK(t, f, "architect", map[string]any{
		"item": strconv.FormatInt(int64(waiter), 10),
		"remove_dependencies": []map[string]any{{
			"on": strconv.FormatInt(int64(target), 10),
		}},
	})
	checkSpans("after remove", waiter, StepStart, t0, []Span{{From: t1, To: t2}})
	blocked, err = f.svc.Blocked(f.db, waiter)
	if err != nil {
		t.Fatalf("Blocked after remove: %v", err)
	}
	if blocked != nil {
		t.Fatalf("Blocked after remove = %+v, want nil", blocked)
	}

	t3 := queryAdvance(f, 10*time.Minute)
	queryUpdateOK(t, f, "architect", map[string]any{
		"item": strconv.FormatInt(int64(waiter), 10),
		"add_dependencies": []map[string]any{{
			"on": strconv.FormatInt(int64(target), 10), "until": "started", "blocks": "start", "reason": "wait again",
		}},
	})
	checkSpans("after re-add", waiter, StepStart, t0, []Span{{From: t1, To: t2}, {From: t3}})

	t4 := queryAdvance(f, 10*time.Minute)
	queryWriteEvent(t, f, "engineer", newEvent{Item: target, Event: EventStarted})
	checkSpans("after satisfy", waiter, StepStart, t0, []Span{{From: t1, To: t2}, {From: t3, To: t4}})
	checkSpans("satisfied from inside first span", waiter, StepStart, t1.Add(5*time.Minute),
		[]Span{{From: t1.Add(5 * time.Minute), To: t2}, {From: t3, To: t4}})
	checkSpans("satisfied from after first span", waiter, StepStart, t2.Add(5*time.Minute),
		[]Span{{From: t3, To: t4}})
	checkSpans("satisfied from inside second span", waiter, StepStart, t3.Add(5*time.Minute),
		[]Span{{From: t3.Add(5 * time.Minute), To: t4}})
	checkSpans("satisfied at end", waiter, StepStart, t4, nil)

	met, err := f.svc.StepMet(f.db, waiter, StepStart)
	if err != nil {
		t.Fatalf("StepMet after satisfy: %v", err)
	}
	if !met {
		t.Error("StepMet after satisfy = false, want true")
	}

	t.Run("step filter", func(t *testing.T) {
		otherWaiter := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "board waiter"})
		otherTarget := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "board target"})
		f.event(t, "", newEvent{Item: otherWaiter, Event: EventCreated})
		f.event(t, "", newEvent{Item: otherTarget, Event: EventCreated})
		before := f.clock.Now()
		f.clock.Advance(10 * time.Minute)
		addAt := f.clock.Now()
		queryUpdateOK(t, f, "architect", map[string]any{
			"item": strconv.FormatInt(int64(otherWaiter), 10),
			"add_dependencies": []map[string]any{{
				"on": strconv.FormatInt(int64(otherTarget), 10), "until": "approved", "blocks": "board", "reason": "board wait",
			}},
		})
		checkSpans("other step is empty", otherWaiter, StepStart, before, nil)
		checkSpans("matching step", otherWaiter, StepBoard, before, []Span{{From: addAt}})
	})

	_, err = f.svc.BlockedSpans(f.db, 999999, StepStart, t0)
	loadTestCheckCode(t, err, apperr.NotFound)
}

// TestQueryReadsJoinCallerTransaction checks every read method returns rows written in the caller's uncommitted transaction.
func TestQueryReadsJoinCallerTransaction(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	arch := f.sessions.add("architect", project)
	eng := f.sessions.add("engineer", project)
	tx := f.db.Begin()
	if tx.Error != nil {
		t.Fatalf("beginning transaction: %v", tx.Error)
	}
	defer func() { _ = tx.Rollback().Error }()
	now := f.clock.Now()
	changeAt := now.Add(time.Minute)
	decisionAt := now.Add(6 * time.Minute)

	task := itemRow{ProjectID: project, Kind: KindTask, Title: "task", Owner: &arch}
	if err := tx.Create(&task).Error; err != nil {
		t.Fatalf("creating task: %v", err)
	}
	unit := itemRow{ProjectID: project, Kind: KindUnit, Parent: &task.ID, Title: "unit", Owner: &arch}
	if err := tx.Create(&unit).Error; err != nil {
		t.Fatalf("creating unit: %v", err)
	}
	work := itemRow{ProjectID: project, Kind: KindWorkItem, Parent: &unit.ID, Title: "work"}
	if err := tx.Create(&work).Error; err != nil {
		t.Fatalf("creating work item: %v", err)
	}
	target := itemRow{ProjectID: project, Kind: KindUnit, Title: "target", Owner: &arch}
	if err := tx.Create(&target).Error; err != nil {
		t.Fatalf("creating target: %v", err)
	}
	events := []eventRow{
		{ItemID: task.ID, Position: 1, At: now, By: &arch, Event: EventCreated},
		{ItemID: unit.ID, Position: 1, At: now, By: &arch, Event: EventCreated},
		{ItemID: unit.ID, Position: 2, At: now.Add(time.Minute), By: &arch, Event: EventDispatched, Assignee: &eng},
		{ItemID: unit.ID, Position: 3, At: now.Add(2 * time.Minute), By: &eng, Event: EventStarted, Branch: "feat/tx"},
		{ItemID: unit.ID, Position: 4, At: now.Add(3 * time.Minute), By: &eng, Event: EventSubmitted, Commit: "c1"},
		{ItemID: work.ID, Position: 1, At: now, By: &arch, Event: EventCreated},
		{ItemID: target.ID, Position: 1, At: now, By: &arch, Event: EventCreated},
	}
	for i := range events {
		if err := tx.Create(&events[i]).Error; err != nil {
			t.Fatalf("creating event %d: %v", i, err)
		}
	}
	dep := dependencyRow{ItemID: work.ID, DependsOn: target.ID, Until: EventStarted, Blocks: StepStart, Reason: "tx"}
	if err := tx.Create(&dep).Error; err != nil {
		t.Fatalf("creating dependency: %v", err)
	}
	data, marshalErr := json.Marshal(DependencyData{Step: StepStart, CausedByItem: target.ID, CausedByEvent: EventCreated})
	if marshalErr != nil {
		t.Fatalf("encoding dependency change: %v", marshalErr)
	}
	if err := tx.Create(&changeRow{
		ProjectID: project, ItemID: &work.ID, Kind: ChangeDependencyUnmet, At: changeAt, By: &arch, Data: string(data),
	}).Error; err != nil {
		t.Fatalf("creating dependency change: %v", err)
	}
	unitID := unit.ID
	submitted := events[4].ID
	if err := tx.Create(&metricRow{
		ProjectID: project, ItemID: &unitID, EventID: &submitted,
		Name: "started..submitted", Value: 120, At: now.Add(3 * time.Minute),
	}).Error; err != nil {
		t.Fatalf("creating duration metric: %v", err)
	}
	if err := tx.Create(&metricRow{ProjectID: project, Name: "target-ci", Value: 60, At: now}).Error; err != nil {
		t.Fatalf("creating CI metric: %v", err)
	}
	if err := tx.Create(&decisionRow{
		ProjectID: project, ItemID: &unitID, At: decisionAt, By: &eng, Question: "tx decision",
	}).Error; err != nil {
		t.Fatalf("creating decision: %v", err)
	}
	lastChangeAt := now.Add(5 * time.Minute)
	if err := tx.Create(&changeRow{
		ProjectID: project, ItemID: &unitID, Kind: ChangeEvent, At: lastChangeAt, By: &eng,
		Data: `{"event":"submitted","backfilled":false}`,
	}).Error; err != nil {
		t.Fatalf("creating change: %v", err)
	}

	items, err := f.svc.List(tx, Filter{Project: project})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if ids := queryItemIDs(items); !slices.Equal(ids, []ItemID{task.ID, unit.ID, work.ID, target.ID}) {
		t.Errorf("List = %v, want task, unit, work, target", ids)
	}
	summary, err := f.svc.Summary(tx, task.ID)
	if err != nil || summary != "1 unit" {
		t.Errorf("Summary(task) = %q, %v, want 1 unit", summary, err)
	}
	records, err := f.svc.Events(tx, unit.ID)
	if err != nil || len(records) != 4 {
		t.Fatalf("Events(unit) = %d records, %v; want 4", len(records), err)
	}
	sinceRecords, err := f.svc.EventsSince(tx, project, nil, time.Time{})
	if err != nil || len(sinceRecords) != len(events) {
		t.Fatalf("EventsSince = %d records, %v; want %d", len(sinceRecords), err, len(events))
	}
	startedRecords, err := f.svc.EventsSince(tx, project, []Event{EventStarted}, time.Time{})
	if err != nil || len(startedRecords) != 1 || startedRecords[0].Item != unit.ID ||
		startedRecords[0].Event != EventStarted || !startedRecords[0].ChangesStatus ||
		!startedRecords[0].At.Equal(now.Add(2*time.Minute)) {
		t.Errorf("EventsSince(started) = %+v, %v; want unit's started event with changes status", startedRecords, err)
	}
	deps, err := f.svc.Dependencies(tx, work.ID)
	if err != nil || len(deps) != 1 || deps[0].On != target.ID || deps[0].Met {
		t.Errorf("Dependencies(work) = %+v, %v; want unmet target dependency", deps, err)
	}
	met, err := f.svc.StepMet(tx, work.ID, StepStart)
	if err != nil || met {
		t.Errorf("StepMet(work, start) = %v, %v; want false", met, err)
	}
	ended, err := f.svc.ChildrenEnded(tx, task.ID)
	if err != nil || ended {
		t.Errorf("ChildrenEnded(task) = %v, %v; want false", ended, err)
	}
	blocked, err := f.svc.Blocked(tx, work.ID)
	if err != nil || blocked == nil || blocked.Step != StepStart || !blocked.Since.Equal(changeAt) {
		t.Errorf("Blocked(work) = %+v, %v; want start since %v", blocked, err, changeAt)
	}
	spans, err := f.svc.BlockedSpans(tx, work.ID, StepStart, now.Add(-time.Minute))
	if err != nil || len(spans) != 1 || !spans[0].From.Equal(changeAt) || !spans[0].To.IsZero() {
		t.Errorf("BlockedSpans(work) = %+v, %v; want one open span from %v", spans, err, changeAt)
	}
	metrics, err := f.svc.Metrics(tx, Filter{Project: project})
	if err != nil || len(metrics) != 2 {
		t.Errorf("Metrics = %+v, %v; want 2", metrics, err)
	}
	owners, err := f.svc.Owners(tx, project)
	if err != nil || !slices.Equal(owners, []session.SessionID{arch}) {
		t.Errorf("Owners = %v, %v; want [%d]", owners, err, arch)
	}
	median, count, err := f.svc.Usual(tx, project, KindUnit, EventStarted, []Event{EventSubmitted})
	if err != nil || median != 120*time.Second || count != 1 {
		t.Errorf("Usual = %v, %d, %v; want 120s, 1", median, count, err)
	}
	ciMedian, ciCount, err := f.svc.UsualCI(tx, project)
	if err != nil || ciMedian != 60*time.Second || ciCount != 1 {
		t.Errorf("UsualCI = %v, %d, %v; want 60s, 1", ciMedian, ciCount, err)
	}
	branches, err := f.svc.RegisteredBranches(tx, project)
	if err != nil || len(branches) != 1 || branches[0].Item != unit.ID ||
		branches[0].Event != events[3].ID || branches[0].Branch != "feat/tx" || branches[0].Use != UseWork {
		t.Errorf("RegisteredBranches = %+v, %v; want unit started branch", branches, err)
	}
	last, err := f.svc.LastRecorded(tx, eng)
	if err != nil || !last.Equal(decisionAt) {
		t.Errorf("LastRecorded(eng) = %v, %v; want %v", last, err, decisionAt)
	}
	lastArch, err := f.svc.LastRecorded(tx, arch)
	if err != nil || !lastArch.Equal(changeAt) {
		t.Errorf("LastRecorded(arch) = %v, %v; want %v", lastArch, err, changeAt)
	}
}

// TestQueryBlockedSpansAcrossEndedPeriod checks BlockedSpans and Blocked ignore dependency changes made while the waiter was ended.
func TestQueryBlockedSpansAcrossEndedPeriod(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.sessions.add("architect", project)
	f.sessions.add("engineer", project)

	setup := func() (ItemID, ItemID) {
		t.Helper()
		waiter := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "waiter"})
		target := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "target"})
		f.event(t, "", newEvent{Item: waiter, Event: EventCreated})
		f.event(t, "", newEvent{Item: target, Event: EventCreated})
		queryUpdateOK(t, f, "architect", map[string]any{
			"item": strconv.FormatInt(int64(waiter), 10),
			"add_dependencies": []map[string]any{{
				"on": strconv.FormatInt(int64(target), 10), "until": "started", "blocks": "start", "reason": "wait",
			}},
		})
		return waiter, target
	}

	t.Run("unmet during ended period", func(t *testing.T) {
		waiter, target := setup()
		queryAdvance(f, 10*time.Minute)
		f.event(t, "engineer", newEvent{Item: target, Event: EventStarted})
		queryAdvance(f, 10*time.Minute)
		f.event(t, "engineer", newEvent{Item: waiter, Event: EventCompleted})
		queryAdvance(f, 10*time.Minute)
		f.event(t, "engineer", newEvent{Item: target, Event: EventWithdrawn})
		queryAdvance(f, 10*time.Minute)
		reopenedAt := f.clock.Now()
		f.event(t, "engineer", newEvent{Item: waiter, Event: EventReopened})

		spans, err := f.svc.BlockedSpans(f.db, waiter, StepStart, reopenedAt)
		if err != nil {
			t.Fatalf("BlockedSpans: %v", err)
		}
		if len(spans) != 1 || !spans[0].From.Equal(reopenedAt) || !spans[0].To.IsZero() {
			t.Fatalf("BlockedSpans = %+v, want one open span from %v", spans, reopenedAt)
		}
		blocked, err := f.svc.Blocked(f.db, waiter)
		if err != nil {
			t.Fatalf("Blocked: %v", err)
		}
		if blocked == nil || blocked.Step != StepStart || !blocked.Since.Equal(reopenedAt) {
			t.Fatalf("Blocked = %+v, want start since %v", blocked, reopenedAt)
		}
	})

	t.Run("met during ended period", func(t *testing.T) {
		waiter, target := setup()
		queryAdvance(f, 10*time.Minute)
		f.event(t, "engineer", newEvent{Item: waiter, Event: EventCompleted})
		queryAdvance(f, 10*time.Minute)
		f.event(t, "engineer", newEvent{Item: target, Event: EventStarted})
		queryAdvance(f, 10*time.Minute)
		reopenedAt := f.clock.Now()
		f.event(t, "engineer", newEvent{Item: waiter, Event: EventReopened})

		spans, err := f.svc.BlockedSpans(f.db, waiter, StepStart, reopenedAt)
		if err != nil {
			t.Fatalf("BlockedSpans: %v", err)
		}
		if len(spans) != 0 {
			t.Fatalf("BlockedSpans = %+v, want none", spans)
		}
		blocked, err := f.svc.Blocked(f.db, waiter)
		if err != nil {
			t.Fatalf("Blocked: %v", err)
		}
		if blocked != nil {
			t.Fatalf("Blocked = %+v, want nil", blocked)
		}
	})
}

// TestQueryOwners checks Owners returns distinct owners sorted by ID,
// including ended items, without a zero entry and per project.
func TestQueryOwners(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p1 := f.external.addProject("one/app")
	p2 := f.external.addProject("two/app")
	emptyProject := f.external.addProject("empty/app")
	z := f.sessions.add("z", p1)
	a := f.sessions.add("a", p1)
	m := f.sessions.add("m", p1)
	if z >= a || a >= m {
		t.Fatalf("session IDs are not ascending: %d, %d, %d", z, a, m)
	}

	queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindTask, Title: "task", Owner: querySessionIDPtr(m)})
	queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Title: "unit", Owner: querySessionIDPtr(z)})
	ended := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Title: "ended", Owner: querySessionIDPtr(a)})
	f.event(t, "", newEvent{Item: ended, Event: EventCreated})
	f.event(t, "", newEvent{Item: ended, Event: EventWithdrawn})
	zEnded := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Title: "ended z", Owner: querySessionIDPtr(z)})
	f.event(t, "", newEvent{Item: zEnded, Event: EventCreated})
	f.event(t, "", newEvent{Item: zEnded, Event: EventWithdrawn})
	noOwner := queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Title: "no owner"})
	queryAddItem(t, f, itemRow{ProjectID: p1, Kind: KindUnit, Title: "zero owner", Owner: querySessionIDPtr(0)})
	queryAddItem(t, f, itemRow{ProjectID: p2, Kind: KindTask, Title: "other", Owner: querySessionIDPtr(a)})
	_ = noOwner

	got, err := f.svc.Owners(f.db, p1)
	if err != nil {
		t.Fatalf("Owners(one): %v", err)
	}
	want := []session.SessionID{z, a, m}
	if !slices.Equal(got, want) {
		t.Fatalf("Owners(one) = %v, want %v", got, want)
	}
	other, err := f.svc.Owners(f.db, p2)
	if err != nil {
		t.Fatalf("Owners(two): %v", err)
	}
	if !slices.Equal(other, []session.SessionID{a}) {
		t.Fatalf("Owners(two) = %v, want [%d]", other, a)
	}
	empty, err := f.svc.Owners(f.db, emptyProject)
	if err != nil {
		t.Fatalf("Owners(empty): %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("Owners(empty) = %#v, want empty non-nil slice", empty)
	}
}
