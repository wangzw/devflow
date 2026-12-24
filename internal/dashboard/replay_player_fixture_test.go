package dashboard

import (
	"fmt"
	"math"
	"sort"
	"time"
)

const (
	replaySampleProject = "example/app"
	replayStressProject = "stress/monorepo"
	replayISOLayout     = "2006-01-02T15:04:05.000Z"
)

// replaySampleDay is local midnight of the sample day in the browser's
// default time zone (UTC) of the page tests.
var replaySampleDay = time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)

// replaySampleMs returns the instant hh:mm:ss of the sample day in
// milliseconds.
func replaySampleMs(hours, minutes, seconds int) int64 {
	return replaySampleDay.Add(time.Duration((hours*60+minutes)*60+seconds) * time.Second).UnixMilli()
}

func replayISO(ms float64) string {
	return time.UnixMilli(int64(math.Trunc(ms))).UTC().Format(replayISOLayout)
}

func replayRound(value float64) float64 {
	return math.Floor(value + 0.5)
}

// replaySampleDoc returns the demo's sample day as a GET /api/v1/replay
// response: 2026-12-17 10:00 to 18:00 UTC with a return and rework, rework
// without a return, a long wait for review, a service outage, waits, a
// question to the user, backfilled events and anomalies raised in one batch.
func replaySampleDoc() map[string]any {
	at := func(hours, minutes, seconds int) string {
		return replayISO(float64(replaySampleMs(hours, minutes, seconds)))
	}
	task := map[string]any{"id": 9, "kind": "task", "title": "Ship the statistics page", "issue": replaySampleProject + "#9", "status": "Created"}
	titles := map[int]string{
		12: "Embed web files", 13: "Add phase duration medians", 14: "Statistics empty states", 15: "Token usage by class",
		16: "Legacy chart cleanup", 17: "Statistics trend chart", 18: "Chart data table", 19: "Deploy to the test environment",
	}
	statuses := map[int]string{12: "Landed", 13: "In progress", 14: "Landed", 15: "Approved", 16: "Withdrawn", 17: "Landed", 18: "In progress", 19: "In progress"}
	unit := func(id int) map[string]any {
		return map[string]any{"id": id, "kind": "unit", "title": titles[id], "issue": fmt.Sprintf("%s#%d", replaySampleProject, id), "status": statuses[id]}
	}
	work := func(id int, title string, parent int) map[string]any {
		return map[string]any{"id": id, "kind": "work-item", "title": title, "issue": nil, "status": "Completed", "parent": unit(parent)}
	}
	workItems := []map[string]any{work(41, "Rank the four token classes", 15), work(42, "Draw the daily line", 17), work(43, "Add favicon to the embedded files", 12)}

	nextID := 100
	events := []any{}
	add := func(when, by string, item map[string]any, name, reason string, extra map[string]any) map[string]any {
		nextID++
		event := map[string]any{
			"id": nextID, "at": when, "occurred_at": nil, "display_at": when, "by": by, "item": item, "event": name,
			"commit": "", "note": "", "reason": reason, "causes": []any{}, "corrected_at": nil, "backfilled": false,
		}
		for key, value := range extra {
			event[key] = value
		}
		events = append(events, event)
		return event
	}
	cause := func(source map[string]any, label string) map[string]any {
		return map[string]any{"causes": []any{map[string]any{"kind": "event", "id": source["id"], "text": label, "deleted": false}}}
	}
	add(at(10, 5, 0), "engineer-2", unit(17), "started", "Plan read; starting with the SVG scale helpers.", nil)
	add(at(10, 10, 0), "engineer-1", unit(14), "started", "Empty states first, then the loading state.", nil)
	add(at(10, 30, 0), "architect-a", unit(15), "dispatched", "Unit 12 is close to review, so engineer-1 can take the next unit.", nil)
	add(at(10, 50, 0), "engineer-1", unit(12), "submitted", "Three work items done, targeted tests pass.", nil)
	returned := add(at(11, 20, 0), "architect-a", unit(12), "returned", "The embedded file list misses favicon.ico; add it and a test.", nil)
	add(at(11, 25, 0), "engineer-1", unit(12), "started", "Rework after the return.", cause(returned, "Unit 12 Returned"))
	add(at(11, 26, 0), "engineer-1", unit(15), "started", "Machine load is back to normal.", nil)
	add(at(11, 30, 0), "engineer-1", unit(14), "submitted", "Empty and loading states done.", nil)
	add(at(11, 45, 0), "engineer-1", unit(14), "started", "Found a missing empty state while testing; fixing it before the review starts.", nil)
	add(at(12, 5, 0), "engineer-1", workItems[2], "completed", "favicon.ico embedded and covered by a test.", nil)
	add(at(12, 20, 0), "engineer-1", unit(14), "submitted", "Missing empty state added.", nil)
	add(at(12, 35, 0), "architect-a", unit(14), "approved", "Matches the plan.", nil)
	boarded14 := add(at(12, 40, 0), "engineer-1", unit(14), "boarded", "Rebased onto the next base.", nil)
	add(at(12, 40, 30), "engineer-1", unit(12), "submitted", "favicon.ico added with a test.", nil)
	unboarded := cause(boarded14, "Unit 14 Boarded")
	unboarded["note"] = "Required check e2e failed on the merge segment."
	add(at(13, 0, 0), "service", unit(14), "unboarded", "", unboarded)
	add(at(13, 10, 0), "architect-a", unit(12), "approved", "The return is addressed.", nil)
	boarded12 := add(at(13, 15, 0), "engineer-1", unit(12), "boarded", "Rebased onto the next base.", nil)
	reboarded14 := add(at(13, 20, 0), "engineer-1", unit(14), "boarded", "Flaky e2e scenario fixed on the segment.", nil)
	add(at(13, 32, 0), "service", unit(12), "landed", "", cause(boarded12, "Unit 12 Boarded"))
	add(at(13, 40, 0), "service", unit(14), "landed", "", cause(reboarded14, "Unit 14 Boarded"))
	add(at(13, 41, 0), "engineer-1", workItems[0], "completed", "Ranked bars in place.", nil)
	add(at(13, 50, 0), "engineer-2", unit(17), "submitted", "Chart, table and keyboard reading done.", nil)
	add(at(13, 55, 0), "engineer-2", workItems[1], "completed", "Daily line drawn.", nil)
	add(at(14, 5, 0), "architect-a", unit(17), "approved", "Matches the plan.", nil)
	boarded17 := add(at(14, 10, 0), "engineer-2", unit(17), "boarded", "Rebased onto the next base.", nil)
	add(at(14, 28, 0), "service", unit(17), "landed", "", cause(boarded17, "Unit 17 Boarded"))
	add(at(14, 30, 0), "engineer-2", unit(18), "started", "Unit 17 landed.", nil)
	add(at(15, 0, 0), "engineer-1", unit(15), "submitted", "All four classes ranked; data table added.", map[string]any{"occurred_at": at(14, 40, 0), "display_at": at(14, 40, 0)})
	add(at(16, 55, 0), "architect-a", unit(16), "withdrawn", "", map[string]any{"note": "Superseded by unit 18."})
	add(at(17, 40, 0), "architect-a", unit(15), "approved", "Matches the plan.", nil)
	add(at(18, 20, 0), "engineer-2", unit(19), "started", "Deploy script prepared.", map[string]any{"occurred_at": at(17, 30, 0), "display_at": at(17, 30, 0), "backfilled": true})

	buckets := func(spans [][3]float64) []any {
		out := []any{}
		for _, span := range spans {
			weight := span[2]
			for minute := int(span[0]); minute < int(span[1]); minute++ {
				requests := math.Max(1, replayRound(weight*(4+3*math.Sin(float64(minute)/3))))
				failures := 0
				if minute == 14*60+10 {
					failures = 3
				}
				out = append(out, map[string]any{
					"start": at(0, minute, 0), "active_seconds": math.Min(60, 20+weight*10), "requests": requests, "errors": 0,
					"tool_calls": replayRound(requests * 0.8), "tool_failures": failures, "compactions": 0, "subagents": 0,
					"tokens": map[string]any{"input": requests * 4200, "output": requests * 600, "cache_read": requests * 61000, "cache_creation": 0, "sum": requests * 65800},
				})
			}
		}
		return out
	}
	m := func(hours, minutes int) float64 { return float64(hours*60 + minutes) }
	now := replaySampleDay.Add(33 * time.Hour)

	items := []any{task}
	for id := 12; id <= 19; id++ {
		entry := unit(id)
		entry["parent"] = task
		items = append(items, entry)
	}
	for _, entry := range workItems {
		items = append(items, entry)
	}
	return map[string]any{
		"now":            now.Format(replayISOLayout),
		"from":           at(10, 0, 0),
		"to":             at(18, 0, 0),
		"projects":       []any{replaySampleProject, "example/web"},
		"bucket_seconds": 60,
		"raw_since":      now.Add(-90 * 24 * time.Hour).Format(replayISOLayout),
		"items":          items,
		"initial": []any{
			map[string]any{"item": unit(12), "status": "started", "since": at(9, 40, 0), "rework": false},
			map[string]any{"item": unit(13), "status": "started", "since": at(9, 10, 0), "rework": false},
			map[string]any{"item": unit(16), "status": "dispatched", "since": at(9, 30, 0), "rework": false},
			map[string]any{"item": unit(18), "status": "dispatched", "since": at(9, 50, 0), "rework": false},
		},
		"events": events,
		"next":   nil,
		"waits": []any{
			map[string]any{"id": 1, "item": unit(16), "kind": "conflict", "waited_session": nil, "waited_item": unit(12), "reason": "Both units change webfs.go.", "started_at": at(10, 40, 0), "started_by": "engineer-2", "start_occurred_at": nil, "ended_at": at(11, 0, 0), "ended_by": "engineer-2", "ended_how": "other", "end_occurred_at": nil},
			map[string]any{"id": 2, "item": unit(15), "kind": "load", "waited_session": nil, "waited_item": nil, "reason": "Two end-to-end test runs use all cores.", "started_at": at(11, 0, 0), "started_by": "engineer-1", "start_occurred_at": nil, "ended_at": at(11, 26, 0), "ended_by": "service", "ended_how": "started", "end_occurred_at": nil},
			map[string]any{"id": 3, "item": workItems[0], "kind": "answer", "waited_session": "architect-a", "waited_item": nil, "reason": "Which percentile should the phase chart show?", "started_at": at(13, 0, 0), "started_by": "engineer-1", "start_occurred_at": nil, "ended_at": at(13, 12, 0), "ended_by": "architect-a", "ended_how": "other", "end_occurred_at": nil},
		},
		"pendings": []any{
			map[string]any{"id": 1, "item": unit(19), "kind": "decision", "question": "Deploy to the test environment?", "context": "The web team uses the same environment this afternoon.", "options": []any{"Deploy now", "Deploy after 18:00"}, "recommendation": "Deploy after 18:00.", "by": "architect-a", "at": at(12, 0, 0), "resolution": "The user chose to deploy after 18:00.", "resolved_by": "architect-a", "resolved_at": at(12, 10, 0)},
		},
		"decisions": []any{
			map[string]any{"id": 1, "source": "session", "question": "What should the trend chart be drawn with?", "options": []any{"Inline SVG", "Canvas"}, "choice": "Inline SVG", "reason": "The page may not load external resources, and SVG stays readable by assistive technology.", "undo": "Replace trend.js.", "by": "architect-a", "at": at(10, 20, 0), "item": unit(17), "corrections": []any{}},
			map[string]any{"id": 2, "source": "user", "question": "Should withdrawn units count as finished?", "options": []any{}, "choice": "No", "reason": "", "undo": "", "by": "architect-a", "at": at(12, 30, 0), "item": nil, "corrections": []any{}},
			map[string]any{"id": 3, "source": "session", "question": "Dismiss anomaly 1?", "options": []any{}, "choice": "Dismiss", "reason": "Issue #41 stays open until the follow-up unit lands.", "undo": "", "by": "engineer-1", "at": at(13, 50, 0), "item": nil, "corrections": []any{}},
		},
		"anomalies": []any{
			map[string]any{"id": 1, "kind": "issue-left-open", "item": unit(14), "text": "Issue example/app#41 is still open after Unit 14 landed.", "recipients": []any{"engineer-1"}, "raised_at": at(13, 45, 0), "dismissed_at": at(13, 50, 0), "dismiss_reason": "Issue #41 stays open until the follow-up unit lands.", "dismiss_decision": 3, "cleared_at": at(14, 5, 0)},
			map[string]any{"id": 2, "kind": "wait-overdue", "item": unit(15), "text": "Unit 15 has waited for review longer than the time limit.", "recipients": []any{"architect-a"}, "raised_at": at(16, 55, 0), "dismissed_at": nil, "dismiss_reason": "", "dismiss_decision": nil, "cleared_at": at(17, 40, 0)},
			map[string]any{"id": 3, "kind": "overdue", "item": unit(13), "text": "Unit 13 has been in progress longer than the time limit.", "recipients": []any{"architect-a"}, "raised_at": at(16, 55, 0), "dismissed_at": nil, "dismiss_reason": "", "dismiss_decision": nil, "cleared_at": nil},
			map[string]any{"id": 4, "kind": "overdue", "item": unit(18), "text": "Unit 18 has been in progress longer than the time limit.", "recipients": []any{"architect-a"}, "raised_at": at(16, 55, 0), "dismissed_at": nil, "dismiss_reason": "", "dismiss_decision": nil, "cleared_at": nil},
		},
		"gaps": []any{map[string]any{"from": at(15, 49, 0), "to": at(16, 52, 0)}},
		"sessions": []any{
			map[string]any{"session": "architect-a", "buckets": buckets([][3]float64{{m(10, 15), m(10, 35), 1}, {m(11, 5), m(11, 22), 2}, {m(12, 25), m(12, 40), 1}, {m(13, 0), m(13, 15), 1}, {m(13, 50), m(14, 8), 2}, {m(17, 30), m(17, 45), 2}}), "days": []any{}},
			map[string]any{"session": "engineer-1", "buckets": buckets([][3]float64{{m(10, 0), m(10, 20), 2}, {m(10, 20), m(10, 30), 6}, {m(10, 30), m(10, 58), 2}, {m(11, 26), m(12, 0), 3}, {m(12, 20), m(13, 0), 3}, {m(13, 0), m(13, 12), 1}, {m(13, 12), m(15, 49), 4}, {m(16, 52), m(18, 0), 1}}), "days": []any{}},
			map[string]any{"session": "engineer-2", "buckets": buckets([][3]float64{{m(10, 0), m(10, 40), 3}, {m(11, 0), m(13, 50), 4}, {m(13, 50), m(15, 49), 2}, {m(16, 52), m(17, 40), 2}}), "days": []any{}},
		},
		"sessions_next": nil,
		"drops":         []any{map[string]any{"day": "2026-12-17", "reason": "not-kept", "count": 1240}},
	}
}

// replayRand is the demo's mulberry32 generator, so the stress data is the
// demo's for the same now.
type replayRand struct{ a uint32 }

func (r *replayRand) float() float64 {
	r.a += 0x6d2b79f5
	t := r.a
	t = (t ^ (t >> 15)) * (t | 1)
	t ^= t + (t^(t>>7))*(t|61)
	return float64(t^(t>>14)) / 4294967296
}

// replayStressNow is the read time of the stress data; its range is the 31
// days before it.
var replayStressNow = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// replayStressDoc returns the demo's stress data as one GET /api/v1/replay
// response: 31 days of one busy project, 30 sessions, 600 units worked on and
// 240 only created or dispatched, about 14,000 events, 4,450 anomalies raised
// in batches and four service outages.
func replayStressDoc() map[string]any {
	random := &replayRand{a: 20261223}
	rnd := random.float
	pick := func(values []string) string { return values[int(math.Floor(rnd()*float64(len(values))))] }
	between := func(low, high float64) float64 { return low + rnd()*(high-low) }
	to := float64(replayStressNow.UnixMilli())
	from := to - 31*86400000
	span := to - from
	const bucketSeconds = 3600.0
	const minute = 60000.0
	const long = "Migrate the notification delivery pipeline to the unified event contract, including retries, shelving, wake confirmation and every legacy call site that still reads the old list endpoint"
	const cjk = "统一通知事件契约并迁移全部旧调用点，覆盖重试、搁置与唤醒确认"

	architects := []string{"architect-a", "architect-b", "architect-c", "architect-d"}
	engineers := make([]string, 26)
	for i := range engineers {
		engineers[i] = fmt.Sprintf("engineer-%02d", i+1)
	}
	tasks := make([]map[string]any, 30)
	for i := range tasks {
		verb := pick([]string{"Unify", "Rework", "Harden", "Split", "Document"})
		module := pick([]string{"notification", "ledger", "train", "telemetry", "dashboard"})
		tasks[i] = map[string]any{"id": 1000 + i, "kind": "task", "title": fmt.Sprintf("Task %d: %s the %s module", i+1, verb, module), "issue": fmt.Sprintf("%s#%d", replayStressProject, 1000+i), "status": "Created"}
	}
	items := []any{}
	for _, task := range tasks {
		items = append(items, task)
	}
	initial := []any{}
	events := []map[string]any{}
	waits := []any{}
	eventID := 0
	itemID := 5000
	push := func(at float64, by string, item map[string]any, name, reason string, extra map[string]any) map[string]any {
		if at < from || at >= to {
			return nil
		}
		eventID++
		event := map[string]any{
			"id": eventID, "at": replayISO(at), "occurred_at": nil, "display_at": replayISO(at), "by": by, "item": item, "event": name,
			"commit": "", "note": "", "reason": reason, "causes": []any{}, "corrected_at": nil, "backfilled": false,
		}
		for key, value := range extra {
			event[key] = value
		}
		events = append(events, event)
		return event
	}
	causeOf := func(source map[string]any, label string) map[string]any {
		if source == nil {
			return nil
		}
		return map[string]any{"causes": []any{map[string]any{"kind": "event", "id": source["id"], "text": label, "deleted": false}}}
	}

	for n := 0; n < 600; n++ {
		itemID++
		id := itemID
		var title string
		switch {
		case n%37 == 0:
			title = long
		case n%41 == 0:
			title = cjk
		default:
			verb := pick([]string{"Add", "Fix", "Refactor", "Remove", "Test", "Expose"})
			noun := pick([]string{"peers wake", "segment recipients", "CI history", "issue comments", "shelved changes", "train events", "session addresses", "golden records"})
			part := pick([]string{"storage", "queries", "handlers", "schema", "integration", "metrics"})
			title = fmt.Sprintf("%s %s %s (%d)", verb, noun, part, n+1)
		}
		unit := map[string]any{"id": id, "kind": "unit", "title": title, "issue": fmt.Sprintf("%s#%d", replayStressProject, id), "status": "Landed", "parent": tasks[n%len(tasks)]}
		items = append(items, unit)
		architect := architects[n%len(architects)]
		engineer := engineers[n%len(engineers)]
		var at float64
		if n%10 == 0 {
			at = from - between(1, 6)*3600000
		} else {
			at = from + rnd()*span*0.97
		}
		if at < from {
			initial = append(initial, map[string]any{"item": unit, "status": "started", "since": replayISO(at), "rework": false})
		} else {
			push(at, architect, unit, "created", "Split out of the task plan.", nil)
			at += between(1, 30) * minute
			push(at, architect, unit, "dispatched", "Assigned to "+engineer+".", nil)
			at += between(1, 20) * minute
			push(at, engineer, unit, "started", "Plan read.", nil)
		}
		workCount := 2 + int(math.Floor(rnd()*4))
		implementation := between(20, 360) * minute
		for w := 0; w < workCount; w++ {
			itemID++
			work := map[string]any{"id": itemID, "kind": "work-item", "title": fmt.Sprintf("Work item %d of unit %d", w+1, n+1), "issue": nil, "status": "Completed", "parent": unit}
			items = append(items, work)
			begin := at + implementation*float64(w)/float64(workCount)
			push(begin, engineer, work, "created", "From the unit plan.", nil)
			push(begin+minute, engineer, work, "started", "Next in the plan.", nil)
			push(begin+implementation/float64(workCount)-minute, engineer, work, "completed", "Done; targeted tests pass.", nil)
		}
		if n%9 == 0 {
			start := at + implementation*0.4
			end := start + between(5, 90)*minute
			if start >= from && start < to {
				kind := pick([]string{"answer", "load", "conflict", "external"})
				var endedAt, endedBy any
				if end < to {
					endedAt, endedBy = replayISO(end), architect
				}
				waits = append(waits, map[string]any{
					"id": len(waits) + 1, "item": unit, "kind": kind, "waited_session": architect, "waited_item": unit,
					"reason": "Blocked until the owner answers the open question about the contract.", "started_at": replayISO(start),
					"started_by": engineer, "start_occurred_at": nil, "ended_at": endedAt, "ended_by": endedBy, "ended_how": "other", "end_occurred_at": nil,
				})
			}
		}
		at += implementation
		submitted := push(at, engineer, unit, "submitted", "All work items done.", nil)
		rounds := 0
		if rnd() < 0.35 {
			rounds = 1 + int(math.Floor(rnd()*3))
		}
		for r := 0; r < rounds && at < to; r++ {
			at += between(3, 240) * minute
			returned := push(at, architect, unit, "returned", "", map[string]any{"note": "Two findings: a missing error path and an untested branch."})
			at += between(1, 15) * minute
			push(at, engineer, unit, "started", "Rework after the return.", causeOf(returned, fmt.Sprintf("Unit %d Returned", id)))
			at += between(15, 180) * minute
			submitted = push(at, engineer, unit, "submitted", "Findings addressed.", nil)
		}
		at += between(2, 300) * minute
		push(at, architect, unit, "approved", "Matches the plan.", nil)
		at += between(1, 10) * minute
		boarded := push(at, engineer, unit, "boarded", "Rebased onto the next base.", nil)
		if rnd() < 0.2 {
			at += between(5, 20) * minute
			push(at, "service", unit, "unboarded", "", map[string]any{"note": "A required check failed on the merge segment."})
			at += between(5, 40) * minute
			boarded = push(at, engineer, unit, "boarded", "Check fixed on the segment.", nil)
		}
		at += between(8, 25) * minute
		push(at, "service", unit, "landed", "", causeOf(boarded, fmt.Sprintf("Unit %d Boarded", id)))
		if at >= to {
			if submitted != nil {
				unit["status"] = "Submitted"
			} else {
				unit["status"] = "In progress"
			}
		}
	}

	for n := 0; n < 240; n++ {
		itemID++
		kind := pick([]string{"schema", "handlers", "tests", "docs"})
		unit := map[string]any{"id": itemID, "kind": "unit", "title": fmt.Sprintf("Queued unit %d: %s follow-up", n+1, kind), "issue": fmt.Sprintf("%s#%d", replayStressProject, itemID), "status": "Dispatched", "parent": tasks[n%len(tasks)]}
		items = append(items, unit)
		at := from + rnd()*span
		push(at, pick(architects), unit, "created", "Backlog item registered.", nil)
		if n%2 == 0 {
			later := at + between(1, 60)*minute
			push(later, pick(architects), unit, "dispatched", "Dispatched ahead of its dependencies.", nil)
		}
	}

	decisions := []any{}
	for n := 0; n < 900; n++ {
		source := "session"
		if n%9 == 0 {
			source = "user"
		}
		question := pick([]string{"which contract version applies", "whether the shelved change is retried", "how the wake state is exposed", "who owns the follow-up"})
		choice := pick([]string{"Option A", "Option B"})
		by := pick(architects)
		at := from + rnd()*span
		decisions = append(decisions, map[string]any{
			"id": n + 1, "source": source, "question": fmt.Sprintf("Decision %d: %s?", n+1, question), "options": []any{"Option A", "Option B"}, "choice": choice,
			"reason": "It keeps the existing call sites working while the new contract lands.", "undo": "Revert the unit.", "by": by, "at": replayISO(at), "item": nil, "corrections": []any{},
		})
	}

	pendings := []any{}
	for n := 0; n < 60; n++ {
		at := from + rnd()*span
		resolved := at + between(5, 600)*minute
		subject := pick([]string{"container service", "merge train", "skill"})
		by := pick(architects)
		resolution := ""
		var resolvedBy, resolvedAt any
		if resolved < to {
			resolution = "The user agreed."
			resolvedBy = pick(architects)
			resolvedAt = replayISO(resolved)
		}
		pendings = append(pendings, map[string]any{
			"id": n + 1, "item": nil, "kind": "decision", "question": fmt.Sprintf("Question %d for the user: may the %s be redeployed now?", n+1, subject),
			"context": "", "options": []any{}, "recommendation": "", "by": by, "at": replayISO(at), "resolution": resolution, "resolved_by": resolvedBy, "resolved_at": resolvedAt,
		})
	}

	anomalies := []any{}
	kinds := []string{"overdue", "shared-idle-prerequisite", "target-commit-unrecorded", "ref-unrecorded", "over-limit", "content-incorrect", "wait-overdue", "issue-state-mismatch"}
	decisionID := len(decisions)
	for round := 0; round < 420; round++ {
		at := from + rnd()*span
		first := rnd()
		size := 1 + int(math.Floor(first*rnd()*40))
		recipient := pick(architects)
		dismissAt := at + between(1, 90)*minute
		dismissed := rnd() < 0.8 && dismissAt < to
		var decision map[string]any
		if dismissed {
			decisionID++
			decision = map[string]any{
				"id": decisionID, "source": "session", "question": fmt.Sprintf("Dismiss %d anomalies from one round?", size), "options": []any{}, "choice": "Dismiss",
				"reason": "These units stay deferred behind the current batch by the user's priority decision; the owner dispatches them when their dependencies allow.",
				"undo":   "", "by": recipient, "at": replayISO(dismissAt), "item": nil, "corrections": []any{},
			}
			decisions = append(decisions, decision)
		}
		for n := 0; n < size; n++ {
			kind := pick(kinds)
			text := fmt.Sprintf("Unit %d matches %s: the expected event was not recorded within the time limit set by the project rules.", 5000+int(math.Floor(rnd()*2000)), kind)
			anomaly := map[string]any{
				"id": len(anomalies) + 1, "kind": kind, "item": nil, "text": text, "recipients": []any{recipient}, "raised_at": replayISO(at),
				"dismissed_at": nil, "dismiss_reason": "", "dismiss_decision": nil, "cleared_at": nil,
			}
			if dismissed {
				anomaly["dismissed_at"] = replayISO(dismissAt)
				anomaly["dismiss_reason"] = decision["reason"]
				anomaly["dismiss_decision"] = decision["id"]
			} else if rnd() < 0.7 && at+30*minute < to {
				anomaly["cleared_at"] = replayISO(at + between(10, 200)*minute)
			}
			anomalies = append(anomalies, anomaly)
		}
	}

	gaps := []any{}
	for i := 0; i < 4; i++ {
		start := from + rnd()*span*0.95
		gaps = append(gaps, map[string]any{"from": replayISO(start), "to": replayISO(math.Min(to, start+between(20, 240)*minute))})
	}

	bucketMs := bucketSeconds * 1000
	sessions := []any{}
	for index, name := range append(append([]string{}, architects...), engineers...) {
		buckets := []any{}
		for start := from; start < to; start += bucketMs {
			hour := time.UnixMilli(int64(start)).UTC().Hour()
			threshold := 0.15
			if hour >= 8 && hour < 23 {
				threshold = 0.72
			}
			if rnd() > threshold-float64(index)*0.008 {
				continue
			}
			burst := 1.0
			if rnd() < 0.04 {
				burst = between(8, 30)
			}
			requests := replayRound(between(1, 12) * burst * math.Sqrt(bucketSeconds/60))
			active := math.Min(bucketSeconds*2, between(2, 40)*burst)
			errors := 0
			if rnd() < 0.02 {
				errors = 1
			}
			tools := replayRound(requests * between(0.5, 1.1))
			failures := 0
			if rnd() < 0.05 {
				failures = 1
			}
			subagents := 0.0
			if burst > 1 {
				subagents = replayRound(burst / 4)
			}
			buckets = append(buckets, map[string]any{
				"start": replayISO(start), "active_seconds": active, "requests": requests, "errors": errors, "tool_calls": tools, "tool_failures": failures,
				"compactions": 0, "subagents": subagents,
				"tokens": map[string]any{"input": requests * 5000, "output": requests * 700, "cache_read": requests * 64000, "cache_creation": 0, "sum": requests * 69700},
			})
		}
		sessions = append(sessions, map[string]any{"session": name, "buckets": buckets, "days": []any{}})
	}

	sort.SliceStable(events, func(i, j int) bool {
		a, b := events[i]["display_at"].(string), events[j]["display_at"].(string)
		if a != b {
			return a < b
		}
		return events[i]["id"].(int) < events[j]["id"].(int)
	})
	eventList := make([]any, len(events))
	for i, event := range events {
		eventList[i] = event
	}
	drops := []any{}
	for i := 0; i < 31; i++ {
		drops = append(drops, map[string]any{"day": replayISO(to - float64(i)*86400000)[:10], "reason": "not-kept", "count": 4000 + i*130})
	}
	return map[string]any{
		"now":            replayISO(to),
		"from":           replayISO(from),
		"to":             replayISO(to),
		"projects":       []any{replayStressProject, "stress/web-console", "stress/mobile", "stress/data-pipeline-with-a-very-long-repository-name", "stress/docs", "stress/infra", "stress/sdk", "stress/tools"},
		"bucket_seconds": bucketSeconds,
		"raw_since":      replayISO(to - 90*86400000),
		"items":          items,
		"initial":        initial,
		"events":         eventList,
		"next":           nil,
		"waits":          waits,
		"pendings":       pendings,
		"decisions":      decisions,
		"anomalies":      anomalies,
		"gaps":           gaps,
		"sessions":       sessions,
		"sessions_next":  nil,
		"drops":          drops,
	}
}
