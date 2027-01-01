package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	speedconfig "github.com/vislake/speed/pkg/config"
	jsonformat "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	speedhttp "github.com/vislake/speed/pkg/http"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var (
	replayTestNow = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	replayTestLoc = time.FixedZone("UTC+8", 8*60*60)
)

func replayOneProject() []external.Project {
	return []external.Project{{ID: 1, Name: "example/app"}}
}

type replayCall struct {
	method string
	tx     *gorm.DB
}

type replayLog struct {
	mu    sync.Mutex
	calls []replayCall
}

func (l *replayLog) add(method string, tx *gorm.DB) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, replayCall{method: method, tx: tx})
}

func (l *replayLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = nil
}

func (l *replayLog) snapshot() []replayCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]replayCall(nil), l.calls...)
}

func (l *replayLog) counts() map[string]int {
	out := make(map[string]int)
	for _, call := range l.snapshot() {
		out[call.method]++
	}
	return out
}

func (l *replayLog) count(method string) int {
	return l.counts()[method]
}

func (l *replayLog) order() []string {
	calls := l.snapshot()
	out := make([]string, len(calls))
	for i, call := range calls {
		out[i] = call.method
	}
	return out
}

type replayFakeExternal struct {
	external.Service
	log       *replayLog
	projects  []external.Project
	errList   error
	errFind   error
	findNames []string
}

func (f *replayFakeExternal) List(tx *gorm.DB) ([]external.Project, error) {
	f.log.add("external.List", tx)
	if f.errList != nil {
		return nil, f.errList
	}
	return append([]external.Project(nil), f.projects...), nil
}

func (f *replayFakeExternal) Find(tx *gorm.DB, name string) (external.Project, error) {
	f.log.add("external.Find", tx)
	f.findNames = append(f.findNames, name)
	if f.errFind != nil {
		return external.Project{}, f.errFind
	}
	for _, project := range f.projects {
		if strings.EqualFold(project.Name, name) {
			return project, nil
		}
	}
	return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
}

type replayFakeSession struct {
	session.Service
	log       *replayLog
	names     map[session.SessionID]string
	errNames  error
	nameCalls [][]session.SessionID
}

func (f *replayFakeSession) Names(tx *gorm.DB, ids []session.SessionID) (map[session.SessionID]string, error) {
	f.log.add("session.Names", tx)
	f.nameCalls = append(f.nameCalls, append([]session.SessionID(nil), ids...))
	if f.errNames != nil {
		return nil, f.errNames
	}
	out := make(map[session.SessionID]string, len(ids))
	for _, id := range ids {
		if name, ok := f.names[id]; ok {
			out[id] = name
		}
	}
	return out, nil
}

type replayFakeEvent struct {
	project external.ProjectID
	record  ledger.EventRecord
}

type replayEventsCall struct {
	project external.ProjectID
	from    time.Time
	to      time.Time
	after   *ledger.Cursor
	limit   int
}

type replayStatusCall struct {
	project external.ProjectID
	at      time.Time
}

type replayFakeCorrection struct {
	ID         int64
	Project    external.ProjectID
	DecisionID ledger.DecisionID
	At         time.Time
	By         session.SessionID
	Why        string
	Before     map[string]json.RawMessage
}

type replayDecisionCorrectionsCall struct {
	project external.ProjectID
	ids     []ledger.DecisionID
}

type replayFakeLedger struct {
	ledger.Service
	log                     *replayLog
	sessions                *replayFakeSession
	now                     time.Time
	items                   map[ledger.ItemID]ledger.Item
	events                  []replayFakeEvent
	states                  []ledger.ItemState
	waits                   []ledger.Wait
	pendings                []ledger.Pending
	decisions               []ledger.Decision
	corrections             []replayFakeCorrection
	errEvents               error
	errStatus               error
	errWaits                error
	errPendings             error
	errDecisions            error
	errCorrections          error
	errGetMany              error
	onStatusAt              func()
	eventsCalls             []replayEventsCall
	statusCalls             []replayStatusCall
	waitFilters             []ledger.WaitFilter
	pendingFilters          []ledger.Filter
	decisionFilters         []ledger.Filter
	decisionCorrectionCalls []replayDecisionCorrectionsCall
	getManyCalls            [][]ledger.ItemID
}

func replayEventDisplay(record ledger.EventRecord) time.Time {
	if !record.OccurredAt.IsZero() {
		return record.OccurredAt
	}
	return record.At
}

func (f *replayFakeLedger) EventsBetween(tx *gorm.DB, project external.ProjectID, from, to time.Time, after *ledger.Cursor, limit int) ([]ledger.EventRecord, *ledger.Cursor, error) {
	f.log.add("ledger.EventsBetween", tx)
	call := replayEventsCall{project: project, from: from, to: to, limit: limit}
	if after != nil {
		copyCursor := *after
		call.after = &copyCursor
	}
	f.eventsCalls = append(f.eventsCalls, call)
	if f.errEvents != nil {
		return nil, nil, f.errEvents
	}
	selected := make([]ledger.EventRecord, 0)
	for _, event := range f.events {
		if event.project != project {
			continue
		}
		display := replayEventDisplay(event.record)
		if display.Before(from) || !display.Before(to) {
			continue
		}
		if after != nil {
			if display.Before(after.At) || (display.Equal(after.At) && event.record.ID <= after.ID) {
				continue
			}
		}
		selected = append(selected, event.record)
	}
	sortLedgerEvents := func(records []ledger.EventRecord) {
		for i := 1; i < len(records); i++ {
			for j := i; j > 0; j-- {
				a, b := records[j-1], records[j]
				ad, bd := replayEventDisplay(a), replayEventDisplay(b)
				if ad.After(bd) || (ad.Equal(bd) && a.ID > b.ID) {
					records[j-1], records[j] = records[j], records[j-1]
				} else {
					break
				}
			}
		}
	}
	sortLedgerEvents(selected)
	if limit <= 0 {
		return nil, nil, apperr.New(apperr.InvalidArgument, "limit must be positive")
	}
	var next *ledger.Cursor
	if len(selected) > limit {
		selected = selected[:limit]
		last := selected[len(selected)-1]
		next = &ledger.Cursor{At: replayEventDisplay(last), ID: last.ID}
	}
	out := make([]ledger.EventRecord, len(selected))
	copy(out, selected)
	return out, next, nil
}

func (f *replayFakeLedger) StatusAt(tx *gorm.DB, project external.ProjectID, at time.Time) ([]ledger.ItemState, error) {
	f.log.add("ledger.StatusAt", tx)
	f.statusCalls = append(f.statusCalls, replayStatusCall{project: project, at: at})
	if f.onStatusAt != nil {
		f.onStatusAt()
	}
	if f.errStatus != nil {
		return nil, f.errStatus
	}
	return append([]ledger.ItemState(nil), f.states...), nil
}

func (f *replayFakeLedger) Waits(tx *gorm.DB, filter ledger.WaitFilter) ([]ledger.Wait, error) {
	f.log.add("ledger.Waits", tx)
	f.waitFilters = append(f.waitFilters, filter)
	if f.errWaits != nil {
		return nil, f.errWaits
	}
	out := make([]ledger.Wait, 0, len(f.waits))
	for _, wait := range f.waits {
		if filter.Project != 0 && wait.Project != filter.Project {
			continue
		}
		if !filter.From.IsZero() {
			start := wait.StartOccurredAt
			if start.IsZero() {
				start = wait.StartedAt
			}
			end := wait.EndOccurredAt
			if end.IsZero() {
				end = wait.EndedAt
			}
			if end.IsZero() {
				end = f.now
			}
			if start.Before(filter.To) && !end.Before(filter.From) {
				out = append(out, wait)
			}
			continue
		}
		out = append(out, wait)
	}
	return out, nil
}

func (f *replayFakeLedger) Pendings(tx *gorm.DB, filter ledger.Filter) ([]ledger.Pending, error) {
	f.log.add("ledger.Pendings", tx)
	f.pendingFilters = append(f.pendingFilters, filter)
	if f.errPendings != nil {
		return nil, f.errPendings
	}
	out := make([]ledger.Pending, 0, len(f.pendings))
	for _, pending := range f.pendings {
		if filter.Project != 0 && pending.Project != filter.Project {
			continue
		}
		if !filter.From.IsZero() {
			end := pending.ResolvedAt
			if end.IsZero() {
				end = f.now
			}
			if pending.RaisedAt.Before(filter.To) && !end.Before(filter.From) {
				out = append(out, pending)
			}
			continue
		}
		out = append(out, pending)
	}
	return out, nil
}

func (f *replayFakeLedger) Decisions(tx *gorm.DB, filter ledger.Filter) ([]ledger.Decision, error) {
	f.log.add("ledger.Decisions", tx)
	f.decisionFilters = append(f.decisionFilters, filter)
	if f.errDecisions != nil {
		return nil, f.errDecisions
	}
	out := make([]ledger.Decision, 0, len(f.decisions))
	for _, decision := range f.decisions {
		if filter.Project != 0 && decision.Project != filter.Project {
			continue
		}
		if !filter.From.IsZero() && (decision.At.Before(filter.From) || !decision.At.Before(filter.To)) {
			continue
		}
		out = append(out, decision)
	}
	return out, nil
}

func (f *replayFakeLedger) DecisionCorrections(tx *gorm.DB, project external.ProjectID, ids []ledger.DecisionID) (map[ledger.DecisionID][]ledger.DecisionCorrection, error) {
	f.log.add("ledger.DecisionCorrections", tx)
	f.decisionCorrectionCalls = append(f.decisionCorrectionCalls, replayDecisionCorrectionsCall{
		project: project,
		ids:     append([]ledger.DecisionID(nil), ids...),
	})
	if f.errCorrections != nil {
		return nil, f.errCorrections
	}
	requested := make(map[ledger.DecisionID]bool, len(ids))
	for _, id := range ids {
		requested[id] = true
	}
	out := make(map[ledger.DecisionID][]ledger.DecisionCorrection)
	for _, decision := range f.decisions {
		if !requested[decision.ID] || (project != 0 && decision.Project != project) {
			continue
		}
		out[decision.ID] = []ledger.DecisionCorrection{}
	}
	selected := make([]replayFakeCorrection, 0, len(f.corrections))
	for _, correction := range f.corrections {
		if !requested[correction.DecisionID] {
			continue
		}
		if project != 0 && correction.Project != 0 && correction.Project != project {
			continue
		}
		selected = append(selected, correction)
	}
	sort.SliceStable(selected, func(i, j int) bool {
		a, b := selected[i], selected[j]
		if a.DecisionID != b.DecisionID {
			return a.DecisionID < b.DecisionID
		}
		if !a.At.Equal(b.At) {
			return a.At.Before(b.At)
		}
		return a.ID < b.ID
	})
	bySet := make(map[session.SessionID]bool)
	for _, correction := range selected {
		if correction.By != 0 {
			bySet[correction.By] = true
		}
	}
	byIDs := make([]session.SessionID, 0, len(bySet))
	for id := range bySet {
		byIDs = append(byIDs, id)
	}
	sort.Slice(byIDs, func(i, j int) bool { return byIDs[i] < byIDs[j] })
	names := make(map[session.SessionID]string, len(byIDs))
	if len(byIDs) > 0 {
		if f.sessions == nil {
			return nil, fmt.Errorf("replay fake ledger has no session resolver")
		}
		var err error
		names, err = f.sessions.Names(tx, byIDs)
		if err != nil {
			return nil, err
		}
	}
	for _, correction := range selected {
		by := "service"
		if correction.By != 0 {
			name, ok := names[correction.By]
			if !ok {
				return nil, fmt.Errorf("ledger: session %d has no name", correction.By)
			}
			by = name
		}
		before := correction.Before
		if before == nil {
			before = map[string]json.RawMessage{}
		}
		out[correction.DecisionID] = append(out[correction.DecisionID], ledger.DecisionCorrection{
			At:     clock.Local(correction.At),
			By:     by,
			Why:    correction.Why,
			Before: before,
		})
	}
	return out, nil
}

func (f *replayFakeLedger) GetMany(tx *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID]ledger.Item, error) {
	f.log.add("ledger.GetMany", tx)
	f.getManyCalls = append(f.getManyCalls, append([]ledger.ItemID(nil), ids...))
	if f.errGetMany != nil {
		return nil, f.errGetMany
	}
	out := make(map[ledger.ItemID]ledger.Item, len(ids))
	for _, id := range ids {
		item, ok := f.items[id]
		if !ok {
			return nil, apperr.New(apperr.NotFound, "item %d does not exist", id)
		}
		out[id] = item
	}
	return out, nil
}

type replayHistoryCall struct {
	project external.ProjectID
	from    time.Time
	to      time.Time
}

type replayGapsCall struct {
	from time.Time
	to   time.Time
}

type replayFakeReconcile struct {
	reconcile.Service
	log          *replayLog
	anomalies    []reconcile.AnomalyRecord
	gaps         []ledger.Span
	errHistory   error
	errGaps      error
	historyCalls []replayHistoryCall
	gapCalls     []replayGapsCall
}

func (f *replayFakeReconcile) History(tx *gorm.DB, project external.ProjectID, from, to time.Time) ([]reconcile.AnomalyRecord, error) {
	f.log.add("reconcile.History", tx)
	f.historyCalls = append(f.historyCalls, replayHistoryCall{project: project, from: from, to: to})
	if f.errHistory != nil {
		return nil, f.errHistory
	}
	out := make([]reconcile.AnomalyRecord, 0, len(f.anomalies))
	for _, anomaly := range f.anomalies {
		if !anomaly.RaisedAt.Before(to) {
			continue
		}
		if !anomaly.ClearedAt.IsZero() && anomaly.ClearedAt.Before(from) {
			continue
		}
		out = append(out, anomaly)
	}
	return out, nil
}

func (f *replayFakeReconcile) Gaps(tx *gorm.DB, from, to time.Time) ([]ledger.Span, error) {
	f.log.add("reconcile.Gaps", tx)
	f.gapCalls = append(f.gapCalls, replayGapsCall{from: from, to: to})
	if f.errGaps != nil {
		return nil, f.errGaps
	}
	out := make([]ledger.Span, 0, len(f.gaps))
	for _, span := range f.gaps {
		if !span.From.Before(to) || !span.To.After(from) {
			continue
		}
		out = append(out, span)
	}
	return out, nil
}

type replayBucketsCall struct {
	sessions []session.SessionID
	from     time.Time
	to       time.Time
	width    time.Duration
	rawSince time.Time
}

type replayDailyCall struct {
	sessions []session.SessionID
	from     telemetry.Day
	to       telemetry.Day
}

type replayDropsCall struct {
	from telemetry.Day
	to   telemetry.Day
}

type replayFakeTelemetry struct {
	telemetry.Service
	log                  *replayLog
	rawSince             time.Time
	rawSinceAfterBuckets time.Time
	buckets              map[session.SessionID][]telemetry.Bucket
	bucketsFor           func(session.SessionID, time.Time) []telemetry.Bucket
	daily                map[session.SessionID][]telemetry.DaySummary
	drops                []telemetry.DayDrops
	errRawSince          error
	errBuckets           error
	errDaily             error
	errDrops             error
	rawSinceCalls        int
	bucketsCalls         []replayBucketsCall
	dailyCalls           []replayDailyCall
	dropsCalls           []replayDropsCall
}

func (f *replayFakeTelemetry) RawSince() time.Time {
	f.log.add("telemetry.RawSince", nil)
	f.rawSinceCalls++
	return f.rawSince
}

func (f *replayFakeTelemetry) RawSinceTx(tx *gorm.DB) (time.Time, error) {
	f.log.add("telemetry.RawSinceTx", tx)
	f.rawSinceCalls++
	if f.errRawSince != nil {
		return time.Time{}, f.errRawSince
	}
	return f.rawSince, nil
}

func (f *replayFakeTelemetry) Buckets(tx *gorm.DB, sessions []session.SessionID, from, to time.Time, width time.Duration) (map[session.SessionID][]telemetry.Bucket, error) {
	f.log.add("telemetry.Buckets", tx)
	cutoff := from
	if f.rawSince.After(cutoff) {
		cutoff = f.rawSince
	}
	out, err := f.serveBuckets(sessions, from, to, width, cutoff)
	f.advanceRawSince()
	return out, err
}

func (f *replayFakeTelemetry) BucketsWithRawSince(tx *gorm.DB, sessions []session.SessionID, from, to time.Time, width time.Duration, rawSince time.Time) (map[session.SessionID][]telemetry.Bucket, error) {
	f.log.add("telemetry.BucketsWithRawSince", tx)
	cutoff := from
	if rawSince.After(cutoff) {
		cutoff = rawSince
	}
	out, err := f.serveBuckets(sessions, from, to, width, cutoff)
	f.advanceRawSince()
	return out, err
}

func (f *replayFakeTelemetry) serveBuckets(sessions []session.SessionID, from, to time.Time, width time.Duration, cutoff time.Time) (map[session.SessionID][]telemetry.Bucket, error) {
	f.bucketsCalls = append(f.bucketsCalls, replayBucketsCall{
		sessions: append([]session.SessionID(nil), sessions...),
		from:     from,
		to:       to,
		width:    width,
		rawSince: cutoff,
	})
	if f.errBuckets != nil {
		return nil, f.errBuckets
	}
	out := make(map[session.SessionID][]telemetry.Bucket, len(sessions))
	for _, id := range sessions {
		if f.bucketsFor != nil {
			if list := f.bucketsFor(id, cutoff); list != nil {
				out[id] = append([]telemetry.Bucket(nil), list...)
			}
			continue
		}
		if list, ok := f.buckets[id]; ok {
			out[id] = append([]telemetry.Bucket(nil), list...)
		}
	}
	return out, nil
}

func (f *replayFakeTelemetry) advanceRawSince() {
	if !f.rawSinceAfterBuckets.IsZero() {
		f.rawSince = f.rawSinceAfterBuckets
	}
}

func (f *replayFakeTelemetry) Daily(tx *gorm.DB, sessions []session.SessionID, from, to telemetry.Day) (map[session.SessionID][]telemetry.DaySummary, error) {
	f.log.add("telemetry.Daily", tx)
	f.dailyCalls = append(f.dailyCalls, replayDailyCall{
		sessions: append([]session.SessionID(nil), sessions...),
		from:     from,
		to:       to,
	})
	if f.errDaily != nil {
		return nil, f.errDaily
	}
	out := make(map[session.SessionID][]telemetry.DaySummary, len(sessions))
	for _, id := range sessions {
		if list, ok := f.daily[id]; ok {
			out[id] = append([]telemetry.DaySummary(nil), list...)
		}
	}
	return out, nil
}

func (f *replayFakeTelemetry) Drops(tx *gorm.DB, from, to telemetry.Day) ([]telemetry.DayDrops, error) {
	f.log.add("telemetry.Drops", tx)
	f.dropsCalls = append(f.dropsCalls, replayDropsCall{from: from, to: to})
	if f.errDrops != nil {
		return nil, f.errDrops
	}
	return append([]telemetry.DayDrops(nil), f.drops...), nil
}

type replayFixture struct {
	db     *gorm.DB
	ext    *replayFakeExternal
	sess   *replayFakeSession
	led    *replayFakeLedger
	rec    *replayFakeReconcile
	tel    *replayFakeTelemetry
	log    *replayLog
	reader *reader
	now    time.Time
}

func newReplayFixture(t *testing.T, projects []external.Project) *replayFixture {
	t.Helper()
	db := dbtest.Open(t)
	log := &replayLog{}
	ext := &replayFakeExternal{log: log, projects: projects}
	sess := &replayFakeSession{log: log, names: make(map[session.SessionID]string)}
	led := &replayFakeLedger{log: log, sessions: sess, now: replayTestNow, items: make(map[ledger.ItemID]ledger.Item)}
	rec := &replayFakeReconcile{log: log}
	tel := &replayFakeTelemetry{log: log, rawSince: replayTestNow.Add(-10 * 24 * time.Hour)}
	r := &reader{external: ext, session: sess, ledger: led, reconcile: rec, telemetry: tel, loc: time.Local}
	return &replayFixture{
		db:     db,
		ext:    ext,
		sess:   sess,
		led:    led,
		rec:    rec,
		tel:    tel,
		log:    log,
		reader: r,
		now:    replayTestNow,
	}
}

func (f *replayFixture) addSession(id session.SessionID, name string) {
	f.sess.names[id] = name
}

func (f *replayFixture) addItem(item ledger.Item) {
	f.led.items[item.ID] = item
}

func (f *replayFixture) addEvent(project external.ProjectID, record ledger.EventRecord) {
	f.led.events = append(f.led.events, replayFakeEvent{project: project, record: record})
}

func (f *replayFixture) module() *module {
	return &module{db: f.db, reader: f.reader, clock: testclock.New(f.now)}
}

func (f *replayFixture) get(t *testing.T, query url.Values) *httptest.ResponseRecorder {
	t.Helper()
	target := replayPath
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	return replayGetWithHandler(t, target, f.module().handleReplay)
}

type replaySpeedConfigSource struct{ document []byte }

func (replaySpeedConfigSource) Scheme() string { return "replay" }

func (s replaySpeedConfigSource) Fetch(context.Context, *url.URL) ([]byte, string, error) {
	return bytes.Clone(s.document), "json", nil
}

type replayHandlerContextKey struct{}

var (
	replaySpeedOnce       sync.Once
	replaySpeedDispatcher speedhttp.Dispatcher
	replaySpeedCancel     context.CancelFunc
	replaySpeedResult     chan error
	replaySpeedStartErr   error
)

func replayHTTPDispatcher(t *testing.T) speedhttp.Dispatcher {
	t.Helper()
	replaySpeedOnce.Do(func() {
		replaySpeedDispatcher, replaySpeedCancel, replaySpeedResult, replaySpeedStartErr = startReplayHTTPDispatcher()
	})
	if replaySpeedStartErr != nil {
		t.Fatalf("starting replay HTTP assembly: %v", replaySpeedStartErr)
	}
	return replaySpeedDispatcher
}

func startReplayHTTPDispatcher() (speedhttp.Dispatcher, context.CancelFunc, chan error, error) {
	document, err := json.Marshal(map[string]any{
		"http": map[string]any{
			"listeners": map[string]any{
				"main": map[string]any{
					"address":       "127.0.0.1:0",
					"write-timeout": "0s",
					"drain-timeout": "5s",
				},
			},
			"endpoints": map[string]any{
				"api": map[string]any{
					"listener": "main",
					"prefixes": []string{"/api"},
				},
			},
		},
	})
	if err != nil {
		return nil, nil, nil, err
	}
	ready := make(chan struct{})
	reg := core.New()
	reg.Register(speedconfig.Module())
	reg.Register(jsonformat.Module())
	reg.Register(speedhttp.Module())
	reg.Register(apperr.Module())
	reg.Register(core.Module{
		Name:      "replay-test-config",
		Resources: []any{replaySpeedConfigSource{document: document}},
	})
	reg.Register(core.Module{
		Name:     "replay-test-route",
		Requires: []core.Requirement{{Token: (*speedhttp.Router)(nil)}},
		Init: func(_ context.Context, reg *core.Registry, _ any) error {
			router, resolveErr := core.Resolve[speedhttp.Router](reg)
			if resolveErr != nil {
				return resolveErr
			}
			endpoint, endpointErr := router.Endpoint("api")
			if endpointErr != nil {
				return endpointErr
			}
			endpoint.Route(http.MethodGet, replayPath, replayDispatchRoute)
			endpoint.Route(http.MethodGet, replayTelemetryPath, replayDispatchRoute)
			return nil
		},
		Serve: func(context.Context, *core.Registry, any) error {
			close(ready)
			return nil
		},
	})
	reader, err := speedconfig.Load(context.Background(), reg, []string{"--config", "replay:config"})
	if err != nil {
		return nil, nil, nil, err
	}
	reg.Supply(reader, speedconfig.ModuleName)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- reg.Run(ctx) }()
	select {
	case <-ready:
	case runErr := <-result:
		cancel()
		return nil, nil, nil, fmt.Errorf("assembly stopped before serving: %w", runErr)
	case <-time.After(5 * time.Second):
		cancel()
		return nil, nil, nil, errors.New("replay HTTP assembly did not reach Serve within 5s")
	}
	dispatcher, err := core.Resolve[speedhttp.Dispatcher](reg)
	if err != nil {
		cancel()
		return nil, nil, nil, err
	}
	return dispatcher, cancel, result, nil
}

func stopReplayHTTPDispatcher() error {
	if replaySpeedCancel == nil {
		return nil
	}
	cancel := replaySpeedCancel
	result := replaySpeedResult
	replaySpeedCancel = nil
	cancel()
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		return errors.New("replay HTTP assembly did not stop within 5s")
	}
}

func replayDispatchRoute(c *gin.Context) {
	handler, ok := c.Request.Context().Value(replayHandlerContextKey{}).(gin.HandlerFunc)
	if !ok || handler == nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	handler(c)
}

func replayGetWithHandler(t *testing.T, target string, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	dispatcher := replayHTTPDispatcher(t)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req = req.WithContext(context.WithValue(req.Context(), replayHandlerContextKey{}, handler))
	rec := httptest.NewRecorder()
	if err := dispatcher.Dispatch(t.Context(), "api", rec, req); err != nil {
		t.Fatalf("dispatch GET %s: %v", target, err)
	}
	return rec
}

func replayQuery(pairs ...string) url.Values {
	values := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		values.Set(pairs[i], pairs[i+1])
	}
	return values
}

func replayProjectQuery(project string, pairs ...string) url.Values {
	return replayQuery(append([]string{"project", project}, pairs...)...)
}

func replayDecodeRaw(t *testing.T, body []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var out map[string]any
	if err := decoder.Decode(&out); err != nil {
		t.Fatalf("decode response body %s: %v", body, err)
	}
	return out
}

func replayInt(t *testing.T, value any) int64 {
	t.Helper()
	number, ok := value.(json.Number)
	if !ok {
		t.Fatalf("value %T is not a JSON number", value)
	}
	out, err := strconv.ParseInt(number.String(), 10, 64)
	if err != nil {
		t.Fatalf("parse number %q: %v", number.String(), err)
	}
	return out
}

func replayObject(t *testing.T, value any) map[string]any {
	t.Helper()
	out, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("value %T is not a JSON object", value)
	}
	return out
}

func replayArray(t *testing.T, value any) []any {
	t.Helper()
	out, ok := value.([]any)
	if !ok {
		t.Fatalf("value %T is not a JSON array", value)
	}
	return out
}

func replayString(t *testing.T, value any) string {
	t.Helper()
	out, ok := value.(string)
	if !ok {
		t.Fatalf("value %T is not a JSON string", value)
	}
	return out
}

func replayAssertObjectKeys(t *testing.T, got map[string]any, want ...string) {
	t.Helper()
	wanted := make(map[string]bool, len(want))
	for _, key := range want {
		wanted[key] = true
		if _, ok := got[key]; !ok {
			t.Errorf("response missing key %q", key)
		}
	}
	for key := range got {
		if !wanted[key] {
			t.Errorf("response has unexpected key %q", key)
		}
	}
}

func replayAssertLocalTime(t *testing.T, label string, got, want time.Time) {
	t.Helper()
	if !got.Equal(want) {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
	if !got.IsZero() {
		_, wantOffset := want.In(time.Local).Zone()
		_, gotOffset := got.Zone()
		if gotOffset != wantOffset {
			t.Errorf("%s offset = %d, want local offset %d (%v)", label, gotOffset, wantOffset, want.In(time.Local))
		}
	}
}

func replayGetFirstPage(t *testing.T, f *replayFixture, query url.Values) (replayResponse, map[string]any, []byte) {
	t.Helper()
	f.log.reset()
	rec := f.get(t, query)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET replay status = %d, body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	raw := replayDecodeRaw(t, rec.Body.Bytes())
	var resp replayResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode replay response: %v", err)
	}
	return resp, raw, rec.Body.Bytes()
}

func replayAssertProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code, title string) map[string]any {
	t.Helper()
	if rec.Code != status {
		t.Errorf("status = %d, want %d; body %s", rec.Code, status, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Errorf("Content-Type = %q, want application/problem+json", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	body := replayDecodeRaw(t, rec.Body.Bytes())
	if got := replayString(t, body["type"]); got != code {
		t.Errorf("type = %q, want %q", got, code)
	}
	if got := replayString(t, body["title"]); got != title {
		t.Errorf("title = %q, want %q", got, title)
	}
	if got := replayInt(t, body["status"]); got != int64(status) {
		t.Errorf("status = %d, want %d", got, status)
	}
	if detail, ok := body["detail"].(string); !ok || detail == "" {
		t.Errorf("detail = %v, want non-empty string", body["detail"])
	}
	return body
}

// replayAssertProjectsOnly checks the 200 answer to a read without a project: only projects[].
func replayAssertProjectsOnly(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	body := replayDecodeRaw(t, rec.Body.Bytes())
	if len(body) != 1 {
		t.Errorf("body fields = %v, want only projects", body)
	}
	return body
}

func replayBodyProjects(t *testing.T, body map[string]any) []string {
	t.Helper()
	values, ok := body["projects"]
	if !ok {
		t.Fatal("response body has no projects field")
	}
	items := replayArray(t, values)
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = replayString(t, item)
	}
	return out
}

func replayAssertSingleTx(t *testing.T, f *replayFixture) {
	t.Helper()
	calls := f.log.snapshot()
	if len(calls) == 0 {
		t.Fatal("no lower calls")
	}
	var first *gorm.DB
	for _, call := range calls {
		if call.tx == nil {
			t.Errorf("%s used no transaction, want the request transaction", call.method)
			continue
		}
		if first == nil {
			first = call.tx
			continue
		}
		if call.tx != first {
			t.Errorf("%s used tx %p, want %p", call.method, call.tx, first)
		}
	}
	if first == nil {
		t.Fatal("no call used a transaction")
	}
	if _, ok := first.Statement.ConnPool.(gorm.TxCommitter); !ok {
		t.Errorf("tx pool = %T, want a transaction", first.Statement.ConnPool)
	}
	if writeTx, ok := first.Statement.ConnPool.(interface{ IsWriteTransaction() bool }); ok && writeTx.IsWriteTransaction() {
		t.Errorf("tx is a write transaction, want read-only")
	}
}

func replayValidFixture(t *testing.T) *replayFixture {
	t.Helper()
	f := newReplayFixture(t, replayOneProject())
	f.addSession(1, "alice")
	f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit one", Issue: 5, Status: ledger.EventStarted})
	f.addEvent(1, ledger.EventRecord{
		ID:    1,
		Item:  1,
		At:    replayTestNow.Add(-time.Hour),
		By:    1,
		Event: ledger.EventStarted,
	})
	f.addEvent(1, ledger.EventRecord{
		ID:    2,
		Item:  1,
		At:    replayTestNow.Add(-30 * time.Minute),
		By:    1,
		Event: ledger.EventSubmitted,
	})
	return f
}

// TestReplayBucketSecondsBoundaries checks the 24-hour, 5-day and 31-day time range boundaries and bucket widths.
func TestReplayBucketSecondsBoundaries(t *testing.T) {
	f := replayValidFixture(t)
	cases := []struct {
		name       string
		span       time.Duration
		wantBucket int
		wantError  bool
	}{
		{name: "under one day", span: 24*time.Hour - time.Second, wantBucket: 60},
		{name: "exactly one day", span: 24 * time.Hour, wantBucket: 60},
		{name: "one day and one second", span: 24*time.Hour + time.Second, wantBucket: 300},
		{name: "under five days", span: 5*24*time.Hour - time.Second, wantBucket: 300},
		{name: "exactly five days", span: 5 * 24 * time.Hour, wantBucket: 300},
		{name: "five days and one second", span: 5*24*time.Hour + time.Second, wantBucket: 3600},
		{name: "exactly thirty-one days", span: 31 * 24 * time.Hour, wantBucket: 3600},
		{name: "thirty-one days and one second", span: 31*24*time.Hour + time.Second, wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.ext.findNames = nil
			f.led.eventsCalls = nil
			to := replayTestNow
			from := to.Add(-tc.span)
			query := replayProjectQuery("example/app", "from", from.Format(time.RFC3339), "to", to.Format(time.RFC3339))
			rec := f.get(t, query)
			if tc.wantError {
				body := replayAssertProblem(t, rec, http.StatusBadRequest, "urn:devflow:invalid-argument", "Bad Request")
				if detail := replayString(t, body["detail"]); detail != "time range must not exceed 31 days" {
					t.Errorf("detail = %q, want %q", detail, "time range must not exceed 31 days")
				}
				if len(f.ext.findNames) != 0 {
					t.Errorf("external.Find called %d times for invalid range", len(f.ext.findNames))
				}
				return
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
			}
			var resp replayResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if resp.BucketSeconds != tc.wantBucket {
				t.Errorf("bucket_seconds = %d, want %d", resp.BucketSeconds, tc.wantBucket)
			}
		})
	}
}

// TestReplayTimeDefaultsAndFormatErrors checks default and single-sided time ranges and malformed or inverted times.
func TestReplayTimeDefaultsAndFormatErrors(t *testing.T) {
	f := replayValidFixture(t)
	fromInstant := replayTestNow.Add(-2 * time.Hour)
	fromZoned := fromInstant.In(time.FixedZone("UTC+2", 2*60*60))

	t.Run("no times", func(t *testing.T) {
		f.ext.findNames = nil
		f.led.eventsCalls = nil
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		replayAssertLocalTime(t, "now", resp.Now, replayTestNow)
		replayAssertLocalTime(t, "from", resp.From, replayTestNow.Add(-24*time.Hour))
		replayAssertLocalTime(t, "to", resp.To, replayTestNow)
		if resp.BucketSeconds != 60 {
			t.Errorf("bucket_seconds = %d, want 60", resp.BucketSeconds)
		}
		if len(f.led.eventsCalls) == 0 || !f.led.eventsCalls[0].from.Equal(replayTestNow.Add(-24*time.Hour)) {
			t.Errorf("EventsBetween from = %+v, want now-24h", f.led.eventsCalls)
		}
	})

	t.Run("only from", func(t *testing.T) {
		f.ext.findNames = nil
		f.led.eventsCalls = nil
		query := replayProjectQuery("example/app", "from", fromZoned.Format(time.RFC3339))
		resp, _, _ := replayGetFirstPage(t, f, query)
		replayAssertLocalTime(t, "from", resp.From, fromInstant)
		replayAssertLocalTime(t, "to", resp.To, replayTestNow)
		if resp.BucketSeconds != 60 {
			t.Errorf("bucket_seconds = %d, want 60", resp.BucketSeconds)
		}
	})

	t.Run("only to", func(t *testing.T) {
		f.ext.findNames = nil
		f.led.eventsCalls = nil
		toInstant := replayTestNow.Add(-1 * time.Hour)
		query := replayProjectQuery("example/app", "to", toInstant.Format(time.RFC3339))
		resp, _, _ := replayGetFirstPage(t, f, query)
		replayAssertLocalTime(t, "from", resp.From, replayTestNow.Add(-24*time.Hour))
		replayAssertLocalTime(t, "to", resp.To, toInstant)
	})

	t.Run("only to before default from", func(t *testing.T) {
		f.ext.findNames = nil
		f.led.eventsCalls = nil
		toInstant := replayTestNow.Add(-25 * time.Hour)
		query := replayProjectQuery("example/app", "to", toInstant.Format(time.RFC3339))
		rec := f.get(t, query)
		body := replayAssertProblem(t, rec, http.StatusBadRequest, "urn:devflow:invalid-argument", "Bad Request")
		if detail := replayString(t, body["detail"]); detail != "to must be after from" {
			t.Errorf("detail = %q, want %q", detail, "to must be after from")
		}
	})

	badCases := []struct {
		name       string
		query      url.Values
		wantDetail string
	}{
		{name: "bad from", query: replayProjectQuery("example/app", "from", "yesterday", "to", replayTestNow.Format(time.RFC3339)), wantDetail: "from must be an RFC 3339 time"},
		{name: "bad to", query: replayProjectQuery("example/app", "from", replayTestNow.Add(-time.Hour).Format(time.RFC3339), "to", "2026-12-17"), wantDetail: "to must be an RFC 3339 time"},
		{name: "inverted", query: replayProjectQuery("example/app", "from", replayTestNow.Format(time.RFC3339), "to", replayTestNow.Add(-time.Hour).Format(time.RFC3339)), wantDetail: "to must be after from"},
		{name: "equal", query: replayProjectQuery("example/app", "from", replayTestNow.Format(time.RFC3339), "to", replayTestNow.Format(time.RFC3339)), wantDetail: "to must be after from"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			f.ext.findNames = nil
			f.led.eventsCalls = nil
			rec := f.get(t, tc.query)
			body := replayAssertProblem(t, rec, http.StatusBadRequest, "urn:devflow:invalid-argument", "Bad Request")
			if detail := replayString(t, body["detail"]); detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", detail, tc.wantDetail)
			}
			projects := replayBodyProjects(t, body)
			if len(projects) != 1 || projects[0] != "example/app" {
				t.Errorf("projects = %v, want [example/app]", projects)
			}
			if len(f.ext.findNames) != 0 {
				t.Errorf("external.Find called for invalid time: %v", f.ext.findNames)
			}
		})
	}
}

// TestReplayValidationErrors checks the missing-project response (200 with only projects), unknown projects, cursor validation and their problem documents.
func TestReplayValidationErrors(t *testing.T) {
	t.Run("missing project lists sorted projects", func(t *testing.T) {
		projects := []external.Project{
			{ID: 3, Name: "zeta/repo"},
			{ID: 1, Name: "alpha/repo"},
			{ID: 2, Name: "alpha/repo"},
		}
		f := newReplayFixture(t, projects)
		rec := f.get(t, url.Values{})
		body := replayAssertProjectsOnly(t, rec)
		got := replayBodyProjects(t, body)
		want := []string{"alpha/repo", "alpha/repo", "zeta/repo"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("projects = %v, want %v", got, want)
		}
		if len(f.log.snapshot()) != 1 || f.log.snapshot()[0].method != "external.List" {
			t.Errorf("calls = %v, want only external.List", f.log.order())
		}
	})

	t.Run("missing project with no projects", func(t *testing.T) {
		f := newReplayFixture(t, []external.Project{})
		rec := f.get(t, url.Values{})
		body := replayAssertProjectsOnly(t, rec)
		if values := replayBodyProjects(t, body); len(values) != 0 {
			t.Errorf("projects = %v, want empty array", values)
		}
	})

	t.Run("missing project ignores invalid time and cursor", func(t *testing.T) {
		f := replayValidFixture(t)
		rec := f.get(t, replayQuery("from", "bad", "after", "bad"))
		body := replayAssertProjectsOnly(t, rec)
		if got := replayBodyProjects(t, body); len(got) != 1 || got[0] != "example/app" {
			t.Errorf("projects = %v", got)
		}
	})

	t.Run("unknown project", func(t *testing.T) {
		f := replayValidFixture(t)
		rec := f.get(t, replayProjectQuery("example/missing"))
		body := replayAssertProblem(t, rec, http.StatusNotFound, "urn:devflow:unknown-project", "Not Found")
		if detail := replayString(t, body["detail"]); detail != "project example/missing is not registered" {
			t.Errorf("detail = %q, want %q", detail, "project example/missing is not registered")
		}
		if got := replayBodyProjects(t, body); len(got) != 1 || got[0] != "example/app" {
			t.Errorf("projects = %v, want [example/app]", got)
		}
	})

	t.Run("both cursors", func(t *testing.T) {
		f := replayValidFixture(t)
		cursor := `{"display_at":"2026-12-17T09:00:00Z","id":1}`
		rec := f.get(t, replayProjectQuery("example/app", "after", cursor, "sessions_after", "alice"))
		body := replayAssertProblem(t, rec, http.StatusBadRequest, "urn:devflow:invalid-argument", "Bad Request")
		if detail := replayString(t, body["detail"]); detail != "after and sessions_after cannot be used together" {
			t.Errorf("detail = %q, want mutually exclusive cursors detail", detail)
		}
		if len(f.ext.findNames) != 0 {
			t.Errorf("external.Find called for mutually exclusive cursors")
		}
	})

	t.Run("bad cursors", func(t *testing.T) {
		for name, cursor := range map[string]string{
			"malformed":    "{",
			"no time":      `{"id":1}`,
			"bad time":     `{"display_at":"today","id":1}`,
			"zero time":    `{"display_at":"0001-01-01T00:00:00Z","id":1}`,
			"zero id":      `{"display_at":"2026-12-17T09:00:00Z","id":0}`,
			"negative id":  `{"display_at":"2026-12-17T09:00:00Z","id":-1}`,
			"array cursor": `["x"]`,
		} {
			t.Run(name, func(t *testing.T) {
				f := replayValidFixture(t)
				rec := f.get(t, replayProjectQuery("example/app", "after", cursor))
				body := replayAssertProblem(t, rec, http.StatusBadRequest, "urn:devflow:invalid-argument", "Bad Request")
				if detail := replayString(t, body["detail"]); detail != "invalid after cursor" {
					t.Errorf("detail = %q, want %q", detail, "invalid after cursor")
				}
				if got := replayBodyProjects(t, body); len(got) != 1 || got[0] != "example/app" {
					t.Errorf("projects = %v", got)
				}
				if len(f.ext.findNames) != 0 {
					t.Errorf("external.Find called for bad cursor")
				}
			})
		}
	})

	t.Run("time error before unknown project", func(t *testing.T) {
		f := replayValidFixture(t)
		rec := f.get(t, replayProjectQuery("example/missing", "from", "bad"))
		body := replayAssertProblem(t, rec, http.StatusBadRequest, "urn:devflow:invalid-argument", "Bad Request")
		if detail := replayString(t, body["detail"]); detail != "from must be an RFC 3339 time" {
			t.Errorf("detail = %q, want %q", detail, "from must be an RFC 3339 time")
		}
		if len(f.ext.findNames) != 0 {
			t.Errorf("external.Find called before time validation")
		}
	})

	t.Run("empty cursor values treated as absent", func(t *testing.T) {
		f := replayValidFixture(t)
		_, raw, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app", "after", "", "sessions_after", ""))
		if _, ok := raw["projects"]; !ok {
			t.Errorf("empty cursors should return first page")
		}
	})

	t.Run("registered responder extensions and no-store", func(t *testing.T) {
		f := replayValidFixture(t)
		handler := f.module().handleReplay

		success := replayGetWithHandler(t, replayPath+"?"+replayProjectQuery("example/app").Encode(), handler)
		if success.Code != http.StatusOK {
			t.Fatalf("success status = %d, body %s", success.Code, success.Body.String())
		}
		if got := success.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("success Cache-Control = %q, want no-store", got)
		}
		if got := success.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
			t.Errorf("success Content-Type = %q, want application/json; charset=utf-8", got)
		}

		clientRec := replayGetWithHandler(t, replayPath+"?"+replayProjectQuery("example/app", "from", "bad").Encode(), handler)
		clientBody := replayAssertProblem(t, clientRec, http.StatusBadRequest, "urn:devflow:invalid-argument", "Bad Request")
		if got := replayBodyProjects(t, clientBody); len(got) != 1 || got[0] != "example/app" {
			t.Errorf("client error projects = %v, want [example/app]", got)
		}

		f.ext.errFind = errors.New("lower read failed")
		internalRec := replayGetWithHandler(t, replayPath+"?"+replayProjectQuery("example/app").Encode(), handler)
		internalBody := replayAssertProblem(t, internalRec, http.StatusInternalServerError, "urn:devflow:internal", "Internal Server Error")
		if _, ok := internalBody["projects"]; ok {
			t.Errorf("internal error body has projects: %v", internalBody["projects"])
		}
		if detail := replayString(t, internalBody["detail"]); detail != "Internal service error; the ledger was not changed" {
			t.Errorf("internal detail = %q, want fixed internal detail", detail)
		}
	})
}

// TestReplayEventFields checks event display times, optional fields, causes, service recorder and item projection.
func TestReplayEventFields(t *testing.T) {
	f := newReplayFixture(t, replayOneProject())
	f.addSession(1, "engineer-1")
	f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit one", Issue: 5, Status: ledger.EventStarted})
	f.addItem(ledger.Item{ID: 2, Project: 1, Kind: ledger.KindUnit, Title: "Unit two", Issue: 0, Status: ledger.EventSubmitted})
	f.addItem(ledger.Item{ID: 3, Project: 1, Kind: ledger.KindUnit, Title: "Unit three", Issue: 7, Status: ledger.EventApproved})
	base := replayTestNow.Add(-3 * time.Hour)
	occurred := base.Add(-10 * time.Minute)
	corrected := base.Add(20 * time.Minute)
	registered := base.Add(5 * time.Minute)
	f.addEvent(1, ledger.EventRecord{
		ID:          10,
		Item:        1,
		At:          registered,
		OccurredAt:  occurred,
		By:          1,
		Event:       ledger.EventStarted,
		Commit:      "abc123",
		Note:        "note",
		Reason:      "because",
		Backfilled:  true,
		CorrectedAt: corrected,
		Causes: []ledger.Cause{
			{Kind: "event", ID: 3, Text: "event 3", Deleted: true, Item: 3, Event: ledger.EventReturned},
			{Kind: "decision", ID: 4, Text: "decision 4", Deleted: false, Question: "Which way?"},
		},
	})
	f.addEvent(1, ledger.EventRecord{
		ID:     11,
		Item:   2,
		At:     base.Add(10 * time.Minute),
		By:     0,
		Event:  ledger.EventLanded,
		Reason: "service recorded",
	})
	resp, raw, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
	if len(resp.Events) != 2 {
		t.Fatalf("events len = %d, want 2", len(resp.Events))
	}
	first := resp.Events[0]
	if first.ID != 10 || first.Event != ledger.EventStarted || first.Commit != "abc123" || first.Note != "note" || first.Reason != "because" {
		t.Errorf("first event = %+v", first)
	}
	replayAssertLocalTime(t, "at", first.At, registered)
	replayAssertLocalTime(t, "occurred_at", *first.OccurredAt, occurred)
	replayAssertLocalTime(t, "display_at", first.DisplayAt, occurred)
	replayAssertLocalTime(t, "corrected_at", *first.CorrectedAt, corrected)
	if !first.Backfilled {
		t.Error("backfilled = false, want true")
	}
	if first.By != "engineer-1" {
		t.Errorf("by = %q, want engineer-1", first.By)
	}
	if first.Item.ID != 1 || first.Item.Issue == nil || *first.Item.Issue != "example/app#5" || first.Item.Status != "In progress" {
		t.Errorf("item = %+v", first.Item)
	}
	if len(first.Causes) != 2 || !first.Causes[0].Deleted || first.Causes[0].Kind != "event" || first.Causes[0].ID != 3 || first.Causes[0].Text != "event 3" || first.Causes[1].Deleted {
		t.Errorf("causes = %+v", first.Causes)
	}
	eventCause, decisionCause := first.Causes[0], first.Causes[1]
	if eventCause.Item == nil || eventCause.Item.ID != 3 || eventCause.Item.Title != "Unit three" || eventCause.Item.Issue == nil || *eventCause.Item.Issue != "example/app#7" || eventCause.Item.Status != "Approved" {
		t.Errorf("event cause item = %+v, want the full item view of item 3", eventCause.Item)
	}
	if eventCause.Event == nil || *eventCause.Event != string(ledger.EventReturned) || eventCause.Question != nil || eventCause.WaitKind != nil || eventCause.Reason != nil {
		t.Errorf("event cause = %+v, want only item and event", eventCause)
	}
	if decisionCause.Question == nil || *decisionCause.Question != "Which way?" || decisionCause.Item != nil || decisionCause.Event != nil || decisionCause.WaitKind != nil || decisionCause.Reason != nil {
		t.Errorf("decision cause = %+v, want only question", decisionCause)
	}
	second := resp.Events[1]
	if second.ID != 11 || second.By != "service" {
		t.Errorf("second event = %+v, want by service", second)
	}
	if second.OccurredAt != nil || second.CorrectedAt != nil {
		t.Errorf("second occurred_at=%v corrected_at=%v, want nil", second.OccurredAt, second.CorrectedAt)
	}
	replayAssertLocalTime(t, "second display_at", second.DisplayAt, base.Add(10*time.Minute))
	if second.Item.Issue != nil {
		t.Errorf("second issue = %v, want nil", *second.Item.Issue)
	}
	if second.Causes == nil || len(second.Causes) != 0 {
		t.Errorf("second causes = %#v, want empty array", second.Causes)
	}
	secondRaw := replayObject(t, replayArray(t, raw["events"])[1])
	if secondRaw["occurred_at"] != nil || secondRaw["corrected_at"] != nil {
		t.Errorf("raw occurred_at=%v corrected_at=%v, want null", secondRaw["occurred_at"], secondRaw["corrected_at"])
	}
	if _, ok := secondRaw["causes"].([]any); !ok {
		t.Errorf("raw causes = %v, want array", secondRaw["causes"])
	}
}

// TestReplayItemsInitialAndParents checks the items union, parent objects, cross-project waited items and initial states.
func TestReplayItemsInitialAndParents(t *testing.T) {
	projects := []external.Project{
		{ID: 1, Name: "example/app"},
		{ID: 2, Name: "other/repo"},
	}
	f := newReplayFixture(t, projects)
	f.addSession(1, "alice")
	f.addSession(2, "bob")
	parent := ledger.Item{ID: 5, Project: 1, Kind: ledger.KindTask, Title: "Parent task", Issue: 9, Status: ledger.EventStarted}
	eventItem := ledger.Item{ID: 10, Project: 1, Parent: 5, Kind: ledger.KindUnit, Title: "Event unit", Issue: 6, Status: ledger.EventSubmitted}
	initialItem := ledger.Item{ID: 11, Project: 1, Kind: ledger.KindUnit, Title: "Initial unit", Issue: 0, Status: ledger.EventStarted}
	waitItem := ledger.Item{ID: 12, Project: 1, Kind: ledger.KindUnit, Title: "Wait unit", Status: ledger.EventStarted}
	waitedItem := ledger.Item{ID: 20, Project: 2, Kind: ledger.KindUnit, Title: "Other unit", Issue: 7, Status: ledger.EventApproved}
	pendingItem := ledger.Item{ID: 13, Project: 1, Kind: ledger.KindUnit, Title: "Pending unit", Status: ledger.EventStarted}
	decisionItem := ledger.Item{ID: 14, Project: 1, Kind: ledger.KindTask, Title: "Decision task", Status: ledger.EventStarted}
	anomalyItem := ledger.Item{ID: 15, Project: 1, Kind: ledger.KindUnit, Title: "Anomaly unit", Status: ledger.EventStarted}
	for _, item := range []ledger.Item{parent, eventItem, initialItem, waitItem, waitedItem, pendingItem, decisionItem, anomalyItem} {
		f.addItem(item)
	}
	f.addEvent(1, ledger.EventRecord{ID: 1, Item: 10, At: replayTestNow.Add(-2 * time.Hour), By: 1, Event: ledger.EventStarted})
	f.led.states = []ledger.ItemState{
		{Item: 11, Status: ledger.EventSubmitted, Since: replayTestNow.Add(-3 * time.Hour), Rework: true},
		{Item: 10, Status: ledger.EventDispatched, Since: replayTestNow.Add(-4 * time.Hour), Rework: false},
	}
	f.led.waits = []ledger.Wait{{
		ID: 1, Project: 1, Item: 12, Kind: ledger.WaitConflict, WaitedItem: 20,
		Reason: "conflict", StartedAt: replayTestNow.Add(-time.Hour), StartedBy: 1,
	}}
	f.led.pendings = []ledger.Pending{{ID: 1, Project: 1, Item: 13, Kind: ledger.PendingDecision, Question: "Q", RaisedBy: 1, RaisedAt: replayTestNow.Add(-time.Hour)}}
	f.led.decisions = []ledger.Decision{{ID: 1, Project: 1, Item: 14, Question: "D", Choice: "yes", By: 1, At: replayTestNow.Add(-time.Hour), Source: "session"}}
	f.rec.anomalies = []reconcile.AnomalyRecord{{ID: 1, Kind: reconcile.KindIssueUnrecorded, Item: &anomalyItem.ID, Text: "missing", Recipients: []session.SessionID{1}, RaisedAt: replayTestNow.Add(-time.Hour)}}
	resp, raw, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))

	wantIDs := []ledger.ItemID{10, 11, 12, 13, 14, 15, 20}
	if len(resp.Items) != len(wantIDs) {
		t.Fatalf("items len = %d, want %d: %+v", len(resp.Items), len(wantIDs), resp.Items)
	}
	for i, id := range wantIDs {
		if resp.Items[i].ID != id {
			t.Errorf("items[%d].ID = %d, want %d", i, resp.Items[i].ID, id)
		}
	}
	eventEntry := resp.Items[0]
	if eventEntry.Parent == nil || eventEntry.Parent.ID != 5 || eventEntry.Parent.Title != "Parent task" || eventEntry.Parent.Issue == nil || *eventEntry.Parent.Issue != "example/app#9" || eventEntry.Parent.Status != "In progress" {
		t.Errorf("event item parent = %+v", eventEntry.Parent)
	}
	if eventEntry.Status != "Submitted" || eventEntry.Issue == nil || *eventEntry.Issue != "example/app#6" || eventEntry.Kind != ledger.KindUnit {
		t.Errorf("event item = %+v", eventEntry)
	}
	for _, entry := range resp.Items {
		if entry.ID == 5 {
			t.Errorf("parent item 5 leaked into items[]")
		}
		if entry.ID != 10 && entry.Parent != nil {
			t.Errorf("item %d parent = %+v, want nil", entry.ID, entry.Parent)
		}
	}
	cross := resp.Items[6]
	if cross.ID != 20 || cross.Issue == nil || *cross.Issue != "other/repo#7" || cross.Status != "Approved" {
		t.Errorf("cross-project waited item = %+v", cross)
	}
	if len(resp.Initial) != 2 {
		t.Fatalf("initial len = %d, want 2", len(resp.Initial))
	}
	if resp.Initial[0].Item.ID != 11 || resp.Initial[1].Item.ID != 10 {
		t.Errorf("initial order = [%d,%d], want [11,10]", resp.Initial[0].Item.ID, resp.Initial[1].Item.ID)
	}
	if resp.Initial[0].Status != "submitted" || resp.Initial[0].Item.Status != "In progress" || !resp.Initial[0].Rework {
		t.Errorf("initial[0] = %+v, want from status submitted event name, current In progress, rework true", resp.Initial[0])
	}
	if resp.Initial[1].Status != "dispatched" || resp.Initial[1].Item.Status != "Submitted" || resp.Initial[1].Rework {
		t.Errorf("initial[1] = %+v, want from status dispatched event name", resp.Initial[1])
	}
	replayAssertLocalTime(t, "initial since", resp.Initial[0].Since, replayTestNow.Add(-3*time.Hour))
	if gotMany := f.led.getManyCalls; len(gotMany) < 2 {
		t.Errorf("GetMany calls = %v, want a second call for parent", gotMany)
	}
	calls := f.led.getManyCalls
	firstSet := make(map[ledger.ItemID]bool)
	for _, id := range calls[0] {
		firstSet[id] = true
	}
	for _, id := range wantIDs {
		if !firstSet[id] {
			t.Errorf("first GetMany missing item %d: %v", id, calls[0])
		}
	}
	if len(calls[len(calls)-1]) != 1 || calls[len(calls)-1][0] != 5 {
		t.Errorf("parent GetMany ids = %v, want [5]", calls[len(calls)-1])
	}
	rawItems := replayArray(t, raw["items"])
	if _, ok := replayObject(t, rawItems[0])["parent"]; !ok {
		t.Error("raw items[0] has no parent field")
	}
}

// TestReplayWaitsPendingsDecisionsAnomaliesGaps checks the wire shapes and empty-value rules of the non-event sections.
func TestReplayWaitsPendingsDecisionsAnomaliesGaps(t *testing.T) {
	f := replayValidFixture(t)
	f.addSession(2, "bob")
	f.addSession(3, "carol")
	f.addItem(ledger.Item{ID: 2, Project: 1, Kind: ledger.KindUnit, Title: "Unit two", Issue: 8, Status: ledger.EventStarted})
	f.addItem(ledger.Item{ID: 3, Project: 1, Kind: ledger.KindUnit, Title: "Unit three", Status: ledger.EventStarted})
	startOccurred := replayTestNow.Add(-2 * time.Hour)
	endOccurred := replayTestNow.Add(-90 * time.Minute)
	startedAt := replayTestNow.Add(-110 * time.Minute)
	endedAt := replayTestNow.Add(-80 * time.Minute)
	f.led.waits = []ledger.Wait{
		{
			ID: 1, Project: 1, Item: 2, Kind: ledger.WaitAnswer, WaitedSession: 2,
			Reason: "needs answer", StartedAt: startedAt, StartedBy: 1,
			StartOccurredAt: startOccurred, EndedAt: endedAt, EndedBy: 3, EndedHow: "other",
			EndOccurredAt: endOccurred,
		},
		{
			ID: 2, Project: 1, Kind: ledger.WaitLoad,
			Reason: "load", StartedAt: startedAt, StartedBy: 0,
		},
	}
	f.led.pendings = []ledger.Pending{
		{
			ID: 1, Project: 1, Item: 2, Kind: ledger.PendingDecision, Question: "Ship?",
			Context: "ctx", Options: []string{"yes", "no"}, Recommendation: "yes",
			RaisedBy: 1, RaisedAt: startedAt, Resolution: "yes", ResolvedBy: 3, ResolvedAt: endedAt,
		},
		{
			ID: 2, Project: 1, Kind: ledger.PendingBlocker, Question: "Blocked?",
			RaisedBy: 0, RaisedAt: startedAt,
		},
	}
	f.led.decisions = []ledger.Decision{
		{ID: 7, Project: 1, Item: 2, Source: "user", Question: "Why?", Options: []string{"a"}, Choice: "a", Reason: "reason", Undo: "undo", By: 2, At: startedAt},
		{ID: 8, Project: 1, Source: "session", Question: "Shared?", Options: nil, Choice: "b", Reason: "shared reason", By: 3, At: endedAt},
	}
	itemID := ledger.ItemID(3)
	f.rec.anomalies = []reconcile.AnomalyRecord{
		{
			ID: 1, Kind: reconcile.KindIssueLeftOpen, Item: &itemID, Text: "left open",
			Recipients: []session.SessionID{3, 2}, RaisedAt: startedAt,
			DismissedAt: endedAt, DismissReason: "shared reason", DismissDecision: 8, ClearedAt: endedAt.Add(time.Minute),
		},
		{
			ID: 2, Kind: reconcile.KindOverdue, Text: "overdue",
			Recipients: []session.SessionID{}, RaisedAt: startedAt,
		},
	}
	f.rec.gaps = []ledger.Span{{From: replayTestNow.Add(-3 * time.Hour), To: replayTestNow.Add(-2 * time.Hour)}}
	f.tel.drops = []telemetry.DayDrops{{Day: telemetry.Day(replayLocalDay(replayTestNow, f.reader.loc).Format("2006-01-02")), Reason: "invalid", Count: 4}}

	resp, raw, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))

	if len(resp.Waits) != 2 {
		t.Fatalf("waits len = %d, want 2", len(resp.Waits))
	}
	w := resp.Waits[0]
	if w.ID != 1 || w.Item == nil || w.Item.ID != 2 || w.WaitedSession == nil || *w.WaitedSession != "bob" || w.StartedBy != "alice" || w.EndedBy == nil || *w.EndedBy != "carol" || w.EndedHow == nil || *w.EndedHow != "other" {
		t.Errorf("wait[0] = %+v", w)
	}
	replayAssertLocalTime(t, "wait started_at", w.StartedAt, startedAt)
	replayAssertLocalTime(t, "wait start_occurred_at", *w.StartOccurredAt, startOccurred)
	replayAssertLocalTime(t, "wait ended_at", *w.EndedAt, endedAt)
	replayAssertLocalTime(t, "wait end_occurred_at", *w.EndOccurredAt, endOccurred)
	open := resp.Waits[1]
	if open.Item != nil || open.WaitedItem != nil || open.WaitedSession != nil || open.EndedAt != nil || open.EndedBy != nil || open.EndedHow != nil || open.StartOccurredAt != nil || open.EndOccurredAt != nil {
		t.Errorf("open wait = %+v, want nil optional fields", open)
	}
	if open.StartedBy != "service" {
		t.Errorf("open wait started_by = %q, want service", open.StartedBy)
	}
	waitsRaw := replayArray(t, raw["waits"])
	for _, key := range []string{"id", "item", "kind", "waited_session", "waited_item", "reason", "started_at", "started_by", "start_occurred_at", "ended_at", "ended_by", "ended_how", "end_occurred_at"} {
		if _, ok := replayObject(t, waitsRaw[0])[key]; !ok {
			t.Errorf("wait missing field %q", key)
		}
	}

	if len(resp.Pendings) != 2 {
		t.Fatalf("pendings len = %d, want 2", len(resp.Pendings))
	}
	p := resp.Pendings[0]
	if p.ID != 1 || p.Item == nil || p.Item.ID != 2 || p.By != "alice" || p.Resolution == nil || *p.Resolution != "yes" || p.ResolvedBy == nil || *p.ResolvedBy != "carol" || p.ResolvedAt == nil {
		t.Errorf("pending[0] = %+v", p)
	}
	replayAssertLocalTime(t, "pending resolved_at", *p.ResolvedAt, endedAt)
	if len(p.Options) != 2 || p.Options[0] != "yes" {
		t.Errorf("pending options = %v", p.Options)
	}
	unresolved := resp.Pendings[1]
	if unresolved.Item != nil || unresolved.By != "service" || unresolved.Resolution != nil || unresolved.ResolvedBy != nil || unresolved.ResolvedAt != nil {
		t.Errorf("unresolved pending = %+v", unresolved)
	}
	if unresolved.Options == nil || len(unresolved.Options) != 0 {
		t.Errorf("unresolved options = %#v, want empty array", unresolved.Options)
	}
	pendingsRaw := replayArray(t, raw["pendings"])
	for _, key := range []string{"id", "item", "kind", "question", "context", "options", "recommendation", "by", "at", "resolution", "resolved_by", "resolved_at"} {
		if _, ok := replayObject(t, pendingsRaw[0])[key]; !ok {
			t.Errorf("pending missing field %q", key)
		}
	}

	if len(resp.Decisions) != 2 {
		t.Fatalf("decisions len = %d, want 2", len(resp.Decisions))
	}
	shared := resp.Decisions[1]
	if shared.ID != 8 || shared.Question != "Shared?" || shared.Source != "session" || shared.Choice != "b" || shared.Reason != "shared reason" || shared.By != "carol" {
		t.Errorf("shared decision = %+v", shared)
	}
	if shared.Options == nil || len(shared.Options) != 0 {
		t.Errorf("shared options = %#v, want empty array", shared.Options)
	}
	replayAssertLocalTime(t, "shared decision at", shared.At, endedAt)
	decisionsRaw := replayArray(t, raw["decisions"])
	for _, key := range []string{"id", "source", "question", "options", "choice", "reason", "undo", "by", "at", "corrections"} {
		if _, ok := replayObject(t, decisionsRaw[0])[key]; !ok {
			t.Errorf("decision missing field %q", key)
		}
	}
	if _, ok := replayObject(t, decisionsRaw[0])["corrections"].([]any); !ok {
		t.Errorf("decision corrections = %v, want array", replayObject(t, decisionsRaw[0])["corrections"])
	}

	if len(resp.Anomalies) != 2 {
		t.Fatalf("anomalies len = %d, want 2", len(resp.Anomalies))
	}
	dismissed := resp.Anomalies[0]
	if dismissed.ID != 1 || dismissed.Kind != reconcile.KindIssueLeftOpen || dismissed.Item == nil || dismissed.Item.ID != 3 || dismissed.Text != "left open" {
		t.Errorf("anomaly[0] = %+v", dismissed)
	}
	if len(dismissed.Recipients) != 2 || dismissed.Recipients[0] != "carol" || dismissed.Recipients[1] != "bob" {
		t.Errorf("recipients = %v, want [carol bob]", dismissed.Recipients)
	}
	if dismissed.DismissedAt == nil || dismissed.DismissReason == nil || *dismissed.DismissReason != "shared reason" || dismissed.DismissDecision == nil || *dismissed.DismissDecision != 8 || dismissed.ClearedAt == nil {
		t.Errorf("dismissed anomaly = %+v", dismissed)
	}
	replayAssertLocalTime(t, "anomaly raised_at", dismissed.RaisedAt, startedAt)
	replayAssertLocalTime(t, "anomaly dismissed_at", *dismissed.DismissedAt, endedAt)
	replayAssertLocalTime(t, "anomaly cleared_at", *dismissed.ClearedAt, endedAt.Add(time.Minute))
	plain := resp.Anomalies[1]
	if plain.Item != nil || plain.DismissedAt != nil || plain.DismissReason != nil || plain.DismissDecision != nil || plain.ClearedAt != nil {
		t.Errorf("plain anomaly = %+v, want nil item and dismiss fields", plain)
	}
	if plain.Recipients == nil || len(plain.Recipients) != 0 {
		t.Errorf("plain recipients = %#v, want empty array", plain.Recipients)
	}
	if plain.DismissDecision != nil || plain.DismissDecision == dismissed.DismissDecision {
		t.Errorf("shared dismiss_decision mismatch: %v %v", plain.DismissDecision, dismissed.DismissDecision)
	}

	if len(resp.Gaps) != 1 {
		t.Fatalf("gaps len = %d, want 1", len(resp.Gaps))
	}
	replayAssertLocalTime(t, "gap from", resp.Gaps[0].From, replayTestNow.Add(-3*time.Hour))
	replayAssertLocalTime(t, "gap to", resp.Gaps[0].To, replayTestNow.Add(-2*time.Hour))

	if len(resp.Drops) != 1 || resp.Drops[0].Reason != "invalid" || resp.Drops[0].Count != 4 {
		t.Errorf("drops = %+v", resp.Drops)
	}
	if len(f.led.waitFilters) != 1 {
		t.Fatalf("wait filters = %v", f.led.waitFilters)
	}
	waitFilter := f.led.waitFilters[0]
	if waitFilter.Project != 1 || !waitFilter.From.Equal(replayTestNow.Add(-24*time.Hour)) || !waitFilter.To.Equal(replayTestNow) {
		t.Errorf("wait filter = %+v", waitFilter)
	}
	if len(f.led.pendingFilters) != 1 || f.led.pendingFilters[0].Project != 1 || !f.led.pendingFilters[0].From.Equal(replayTestNow.Add(-24*time.Hour)) || !f.led.pendingFilters[0].To.Equal(replayTestNow) {
		t.Errorf("pending filters = %+v", f.led.pendingFilters)
	}
	if len(f.led.decisionFilters) != 1 || f.led.decisionFilters[0].Project != 1 || !f.led.decisionFilters[0].From.Equal(replayTestNow.Add(-24*time.Hour)) || !f.led.decisionFilters[0].To.Equal(replayTestNow) {
		t.Errorf("decision filters = %+v", f.led.decisionFilters)
	}
	if len(f.rec.historyCalls) != 1 || f.rec.historyCalls[0].project != 1 || !f.rec.historyCalls[0].from.Equal(replayTestNow.Add(-24*time.Hour)) || !f.rec.historyCalls[0].to.Equal(replayTestNow) {
		t.Errorf("history calls = %+v", f.rec.historyCalls)
	}
	if len(f.rec.gapCalls) != 1 || !f.rec.gapCalls[0].from.Equal(replayTestNow.Add(-24*time.Hour)) || !f.rec.gapCalls[0].to.Equal(replayTestNow) {
		t.Errorf("gap calls = %+v", f.rec.gapCalls)
	}
}

// TestReplayDecisionCorrections checks corrected decisions expose their
// correction history, uncorrected decisions expose an empty array, correction
// recorder names resolve, and one batched read uses the request transaction.
func TestReplayDecisionCorrections(t *testing.T) {
	f := replayValidFixture(t)
	f.addSession(2, "bob")
	f.addSession(3, "carol")
	decisionAt := replayTestNow.Add(-time.Hour)
	firstAt := replayTestNow.Add(-50 * time.Minute)
	secondAt := replayTestNow.Add(-40 * time.Minute)
	f.led.decisions = []ledger.Decision{
		{ID: 21, Project: 1, Source: "user", Question: "Corrected?", Choice: "yes", By: 1, At: decisionAt},
		{ID: 22, Project: 1, Source: "session", Question: "Uncorrected?", Choice: "no", By: 2, At: decisionAt},
	}
	f.led.corrections = []replayFakeCorrection{
		{
			ID: 2, Project: 1, DecisionID: 21, At: secondAt, By: 3, Why: "clarified the choice",
			Before: map[string]json.RawMessage{"choice": json.RawMessage(`"yes"`)},
		},
		{
			ID: 1, Project: 1, DecisionID: 21, At: firstAt, By: 2, Why: "user worded it differently",
			Before: map[string]json.RawMessage{"question": json.RawMessage(`"Ship it?"`)},
		},
	}

	resp, raw, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
	if len(resp.Decisions) != 2 {
		t.Fatalf("decisions = %+v, want 2", resp.Decisions)
	}
	corrected := resp.Decisions[0]
	if corrected.ID != 21 || corrected.Corrections == nil || len(corrected.Corrections) != 2 {
		t.Fatalf("corrected decision = %+v, want two corrections", corrected)
	}
	first, second := corrected.Corrections[0], corrected.Corrections[1]
	if first.Why != "user worded it differently" || first.By != "bob" ||
		string(first.Before["question"]) != `"Ship it?"` || !first.At.Equal(firstAt) {
		t.Errorf("first correction = %+v, want reworded question by bob", first)
	}
	if second.Why != "clarified the choice" || second.By != "carol" ||
		string(second.Before["choice"]) != `"yes"` || !second.At.Equal(secondAt) {
		t.Errorf("second correction = %+v, want clarified choice by carol", second)
	}
	replayAssertLocalTime(t, "first correction at", first.At, firstAt)
	replayAssertLocalTime(t, "second correction at", second.At, secondAt)
	uncorrected := resp.Decisions[1]
	if uncorrected.ID != 22 || uncorrected.Corrections == nil || len(uncorrected.Corrections) != 0 {
		t.Errorf("uncorrected decision = %+v, want empty non-nil corrections", uncorrected)
	}

	decisionsRaw := replayArray(t, raw["decisions"])
	correctionsRaw := replayArray(t, replayObject(t, decisionsRaw[0])["corrections"])
	if len(correctionsRaw) != 2 {
		t.Fatalf("raw corrections = %v, want 2", correctionsRaw)
	}
	for i, value := range correctionsRaw {
		replayAssertObjectKeys(t, replayObject(t, value), "at", "by", "why", "why_html", "before")
		if i == 0 {
			before := replayObject(t, replayObject(t, value)["before"])
			if before["question"] != "Ship it?" {
				t.Errorf("raw before = %v, want original question", before)
			}
		}
	}
	if uncorrectedRaw := replayArray(t, replayObject(t, decisionsRaw[1])["corrections"]); len(uncorrectedRaw) != 0 {
		t.Errorf("raw uncorrected corrections = %v, want []", uncorrectedRaw)
	}

	if len(f.led.decisionCorrectionCalls) != 1 {
		t.Fatalf("DecisionCorrections calls = %+v, want exactly one", f.led.decisionCorrectionCalls)
	}
	call := f.led.decisionCorrectionCalls[0]
	if call.project != 1 || len(call.ids) != 2 || call.ids[0] != 21 || call.ids[1] != 22 {
		t.Errorf("DecisionCorrections call = %+v, want project 1 ids [21 22]", call)
	}
	foundCorrectionName := false
	for _, ids := range f.sess.nameCalls {
		for _, id := range ids {
			if id == 3 {
				foundCorrectionName = true
			}
		}
	}
	if !foundCorrectionName {
		t.Errorf("session Names calls = %v, want correction recorder session 3", f.sess.nameCalls)
	}
	if f.log.count("ledger.DecisionCorrections") != 1 {
		t.Errorf("DecisionCorrections log calls = %v, want one", f.log.order())
	}
	replayAssertSingleTx(t, f)
}

// TestReplayExplicitRangeArgumentsAndFiltering checks that an explicit from/to
// range reaches StatusAt and every range read, and that out-of-range records
// are excluded from the response.
func TestReplayExplicitRangeArgumentsAndFiltering(t *testing.T) {
	f := newReplayFixture(t, replayOneProject())
	f.addSession(1, "alice")
	f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
	from := replayTestNow.Add(-72 * time.Hour)
	to := replayTestNow.Add(-48 * time.Hour)
	f.led.states = []ledger.ItemState{{
		Item: 1, Status: ledger.EventStarted, Since: from.Add(-24 * time.Hour),
	}}
	insideAt := from.Add(time.Hour)
	f.addEvent(1, ledger.EventRecord{ID: 1, Item: 1, At: insideAt, By: 1, Event: ledger.EventStarted})
	f.addEvent(1, ledger.EventRecord{ID: 2, Item: 1, At: from.Add(-time.Hour), By: 1, Event: ledger.EventStarted})
	f.addEvent(1, ledger.EventRecord{ID: 3, Item: 1, At: to.Add(time.Hour), By: 1, Event: ledger.EventStarted})
	f.led.waits = []ledger.Wait{
		{ID: 11, Project: 1, Item: 1, Kind: ledger.WaitLoad, StartedAt: from.Add(time.Hour), EndedAt: from.Add(2 * time.Hour), StartedBy: 1},
		{ID: 12, Project: 1, Item: 1, Kind: ledger.WaitLoad, StartedAt: from.Add(-2 * time.Hour), EndedAt: from.Add(-time.Hour), StartedBy: 1},
		{ID: 13, Project: 1, Item: 1, Kind: ledger.WaitLoad, StartedAt: to.Add(time.Hour), EndedAt: to.Add(2 * time.Hour), StartedBy: 1},
	}
	f.led.pendings = []ledger.Pending{
		{ID: 21, Project: 1, Item: 1, Kind: ledger.PendingDecision, Question: "inside", RaisedBy: 1, RaisedAt: from.Add(time.Hour), ResolvedBy: 1, ResolvedAt: from.Add(2 * time.Hour)},
		{ID: 22, Project: 1, Item: 1, Kind: ledger.PendingDecision, Question: "before", RaisedBy: 1, RaisedAt: from.Add(-2 * time.Hour), ResolvedBy: 1, ResolvedAt: from.Add(-time.Hour)},
		{ID: 23, Project: 1, Item: 1, Kind: ledger.PendingDecision, Question: "after", RaisedBy: 1, RaisedAt: to.Add(time.Hour)},
	}
	f.led.decisions = []ledger.Decision{
		{ID: 31, Project: 1, Source: "session", Question: "inside", Choice: "a", By: 1, At: from.Add(time.Hour)},
		{ID: 32, Project: 1, Source: "session", Question: "before", Choice: "a", By: 1, At: from.Add(-time.Hour)},
		{ID: 33, Project: 1, Source: "session", Question: "after", Choice: "a", By: 1, At: to.Add(time.Hour)},
	}
	f.rec.anomalies = []reconcile.AnomalyRecord{
		{ID: 41, Kind: reconcile.KindOverdue, Text: "inside", Recipients: []session.SessionID{1}, RaisedAt: from.Add(time.Hour)},
		{ID: 42, Kind: reconcile.KindOverdue, Text: "before", Recipients: []session.SessionID{1}, RaisedAt: from.Add(-2 * time.Hour), ClearedAt: from.Add(-time.Hour)},
		{ID: 43, Kind: reconcile.KindOverdue, Text: "after", Recipients: []session.SessionID{1}, RaisedAt: to.Add(time.Hour)},
	}
	f.rec.gaps = []ledger.Span{
		{From: from.Add(time.Hour), To: from.Add(2 * time.Hour)},
		{From: from.Add(-2 * time.Hour), To: from.Add(-time.Hour)},
		{From: to.Add(time.Hour), To: to.Add(2 * time.Hour)},
	}
	query := replayProjectQuery("example/app", "from", from.Format(time.RFC3339), "to", to.Format(time.RFC3339))
	resp, _, _ := replayGetFirstPage(t, f, query)

	if len(f.led.statusCalls) != 1 || f.led.statusCalls[0].project != 1 || !f.led.statusCalls[0].at.Equal(from) {
		t.Errorf("StatusAt calls = %+v, want project 1 at from %v", f.led.statusCalls, from)
	}
	if len(f.led.eventsCalls) != 1 || !f.led.eventsCalls[0].from.Equal(from) || !f.led.eventsCalls[0].to.Equal(to) {
		t.Errorf("EventsBetween calls = %+v, want [%v, %v)", f.led.eventsCalls, from, to)
	}
	if len(f.led.waitFilters) != 1 || f.led.waitFilters[0].Project != 1 || !f.led.waitFilters[0].From.Equal(from) || !f.led.waitFilters[0].To.Equal(to) {
		t.Errorf("wait filters = %+v, want [from,to) %v..%v", f.led.waitFilters, from, to)
	}
	if len(f.led.pendingFilters) != 1 || f.led.pendingFilters[0].Project != 1 || !f.led.pendingFilters[0].From.Equal(from) || !f.led.pendingFilters[0].To.Equal(to) {
		t.Errorf("pending filters = %+v, want [from,to) %v..%v", f.led.pendingFilters, from, to)
	}
	if len(f.led.decisionFilters) != 1 || f.led.decisionFilters[0].Project != 1 || !f.led.decisionFilters[0].From.Equal(from) || !f.led.decisionFilters[0].To.Equal(to) {
		t.Errorf("decision filters = %+v, want [from,to) %v..%v", f.led.decisionFilters, from, to)
	}
	if len(f.rec.historyCalls) != 1 || f.rec.historyCalls[0].project != 1 || !f.rec.historyCalls[0].from.Equal(from) || !f.rec.historyCalls[0].to.Equal(to) {
		t.Errorf("history calls = %+v, want project 1 [from,to) %v..%v", f.rec.historyCalls, from, to)
	}
	if len(f.rec.gapCalls) != 1 || !f.rec.gapCalls[0].from.Equal(from) || !f.rec.gapCalls[0].to.Equal(to) {
		t.Errorf("gap calls = %+v, want [from,to) %v..%v", f.rec.gapCalls, from, to)
	}
	if len(resp.Events) != 1 || resp.Events[0].ID != 1 {
		t.Errorf("events = %+v, want only in-range event 1", resp.Events)
	}
	if len(resp.Waits) != 1 || resp.Waits[0].ID != 11 {
		t.Errorf("waits = %+v, want only in-range wait 11", resp.Waits)
	}
	if len(resp.Pendings) != 1 || resp.Pendings[0].ID != 21 {
		t.Errorf("pendings = %+v, want only in-range pending 21", resp.Pendings)
	}
	if len(resp.Decisions) != 1 || resp.Decisions[0].ID != 31 {
		t.Errorf("decisions = %+v, want only in-range decision 31", resp.Decisions)
	}
	if len(resp.Anomalies) != 1 || resp.Anomalies[0].ID != 41 {
		t.Errorf("anomalies = %+v, want only in-range anomaly 41", resp.Anomalies)
	}
	if len(resp.Gaps) != 1 || !resp.Gaps[0].From.Equal(from.Add(time.Hour)) || !resp.Gaps[0].To.Equal(from.Add(2*time.Hour)) {
		t.Errorf("gaps = %+v, want only in-range gap %v..%v", resp.Gaps, from.Add(time.Hour), from.Add(2*time.Hour))
	}
	if len(resp.Initial) != 1 || resp.Initial[0].Item.ID != 1 || resp.Initial[0].Status != string(ledger.EventStarted) {
		t.Errorf("initial = %+v, want item 1 at from with status %q", resp.Initial, ledger.EventStarted)
	}
}

// TestReplaySessionCandidates checks every session source, zero exclusion, service-ended waits and name order.
func TestReplaySessionCandidates(t *testing.T) {
	f := newReplayFixture(t, replayOneProject())
	names := map[session.SessionID]string{
		1:  "event-by",
		2:  "wait-starter",
		3:  "wait-ender",
		4:  "pending-raiser",
		5:  "pending-resolver",
		6:  "decision-by",
		7:  "anomaly-recipient",
		8:  "initial-owner",
		9:  "initial-assignee",
		10: "item-owner",
		11: "item-assignee",
		12: "waited-session-not-candidate",
	}
	for id, name := range names {
		f.addSession(id, name)
	}
	// Sort order differs from ID order so the assertion covers name sorting.
	f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Event unit", Status: ledger.EventStarted, Owner: 10, Assignee: 11})
	f.addItem(ledger.Item{ID: 2, Project: 1, Kind: ledger.KindUnit, Title: "Initial unit", Status: ledger.EventStarted, Owner: 8, Assignee: 9})
	f.addItem(ledger.Item{ID: 3, Project: 1, Kind: ledger.KindUnit, Title: "Wait item", Status: ledger.EventStarted})
	f.addItem(ledger.Item{ID: 4, Project: 1, Kind: ledger.KindUnit, Title: "Waited item", Status: ledger.EventStarted})
	f.addEvent(1, ledger.EventRecord{ID: 1, Item: 1, At: replayTestNow.Add(-2 * time.Hour), By: 1, Event: ledger.EventStarted})
	f.led.states = []ledger.ItemState{{Item: 2, Status: ledger.EventStarted, Since: replayTestNow.Add(-3 * time.Hour)}}
	f.led.waits = []ledger.Wait{
		{
			ID: 1, Project: 1, Item: 3, Kind: ledger.WaitAnswer, WaitedSession: 12,
			StartedAt: replayTestNow.Add(-time.Hour), StartedBy: 2, EndedAt: replayTestNow.Add(-30 * time.Minute), EndedBy: 3, EndedHow: "other",
		},
		{
			ID: 2, Project: 1, Kind: ledger.WaitLoad, Reason: "service ended",
			StartedAt: replayTestNow.Add(-50 * time.Minute), StartedBy: 13, EndedAt: replayTestNow.Add(-20 * time.Minute), EndedHow: "service",
		},
	}
	f.addSession(13, "service-wait-starter")
	f.led.pendings = []ledger.Pending{{ID: 1, Project: 1, Item: 3, Kind: ledger.PendingDecision, Question: "Q", RaisedBy: 4, RaisedAt: replayTestNow.Add(-time.Hour), ResolvedBy: 5, ResolvedAt: replayTestNow.Add(-30 * time.Minute), Resolution: "ok"}}
	f.led.decisions = []ledger.Decision{{ID: 1, Project: 1, Item: 4, Source: "user", Question: "D", Choice: "a", By: 6, At: replayTestNow.Add(-time.Hour)}}
	f.rec.anomalies = []reconcile.AnomalyRecord{{ID: 1, Kind: reconcile.KindOverdue, Text: "x", Recipients: []session.SessionID{7, 0}, RaisedAt: replayTestNow.Add(-time.Hour)}}

	resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
	if len(resp.Anomalies) != 1 || len(resp.Anomalies[0].Recipients) != 1 || resp.Anomalies[0].Recipients[0] != "anomaly-recipient" {
		t.Errorf("anomaly recipients = %+v, want only anomaly-recipient", resp.Anomalies)
	}
	gotNames := make([]string, len(resp.Sessions))
	for i, sessionView := range resp.Sessions {
		gotNames[i] = sessionView.Session
	}
	wantNames := []string{
		"anomaly-recipient",
		"decision-by",
		"event-by",
		"initial-assignee",
		"initial-owner",
		"item-assignee",
		"item-owner",
		"pending-raiser",
		"pending-resolver",
		"service-wait-starter",
		"wait-ender",
		"wait-starter",
	}
	if strings.Join(gotNames, ",") != strings.Join(wantNames, ",") {
		t.Errorf("sessions = %v, want %v", gotNames, wantNames)
	}
	for _, name := range gotNames {
		if name == "waited-session-not-candidate" {
			t.Errorf("waited_session should not be a session candidate")
		}
	}
	if len(f.sess.nameCalls) != 1 {
		t.Fatalf("Names calls = %d, want 1", len(f.sess.nameCalls))
	}
	requested := make(map[session.SessionID]bool)
	for _, id := range f.sess.nameCalls[0] {
		if id == 0 {
			t.Errorf("Names received zero session id")
		}
		requested[id] = true
	}
	for _, id := range []session.SessionID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13} {
		if !requested[id] {
			t.Errorf("Names missing referenced session %d: %v", id, f.sess.nameCalls[0])
		}
	}
}

// TestReplayTelemetrySplit checks raw_since bucketing, daily summaries, local date boundaries and drop ranges.
func TestReplayTelemetrySplit(t *testing.T) {
	f := replayValidFixture(t)
	f.addSession(2, "bob")
	f.addEvent(1, ledger.EventRecord{ID: 3, Item: 1, At: replayTestNow.Add(-time.Hour), By: 2, Event: ledger.EventStarted})

	loc := replayTestLoc
	f.reader.loc = loc
	rawSince := time.Date(2026, 9, 19, 15, 0, 0, 0, loc)
	from := time.Date(2026, 9, 18, 0, 0, 0, 0, loc)
	to := time.Date(2026, 9, 19, 18, 0, 0, 0, loc)
	day18 := telemetry.Day("2026-09-18")
	day19 := telemetry.Day("2026-09-19")

	f.tel.rawSince = rawSince
	f.tel.buckets = map[session.SessionID][]telemetry.Bucket{
		1: {{
			Start: rawSince, ActiveSeconds: 12.5, Requests: 2, Errors: 1, ToolCalls: 3, ToolFailures: 1,
			Compactions: 1, Subagents: 2, Tokens: telemetry.Tokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40},
		}},
	}
	f.tel.daily = map[session.SessionID][]telemetry.DaySummary{
		1: {
			{Day: day19, ActiveSeconds: 1, Requests: 99, Tokens: telemetry.Tokens{Input: 999}},
			{Day: day18, ActiveSeconds: 5, Requests: 4, Errors: 1, ToolCalls: 2, ToolFailures: 1, Compactions: 1, Subagents: 1, Tokens: telemetry.Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4}},
			{Day: "2026-09-17", ActiveSeconds: 8, Requests: 8},
		},
	}
	f.tel.drops = []telemetry.DayDrops{{Day: day18, Reason: "invalid", Count: 2}, {Day: day19, Reason: "too-large", Count: 1}}
	f.led.waits = nil
	f.led.pendings = nil
	f.led.decisions = nil
	f.rec.anomalies = nil
	f.addEvent(1, ledger.EventRecord{ID: 200, Item: 1, At: from.Add(time.Hour), By: 1, Event: ledger.EventStarted})

	query := replayProjectQuery("example/app", "from", from.Format(time.RFC3339), "to", to.Format(time.RFC3339))
	resp, _, _ := replayGetFirstPage(t, f, query)

	replayAssertLocalTime(t, "raw_since", resp.RawSince, rawSince)
	if len(f.tel.bucketsCalls) != 1 {
		t.Fatalf("Buckets calls = %d, want 1", len(f.tel.bucketsCalls))
	}
	bucketCall := f.tel.bucketsCalls[0]
	if !bucketCall.from.Equal(rawSince) || !bucketCall.to.Equal(to) || bucketCall.width != time.Duration(resp.BucketSeconds)*time.Second {
		t.Errorf("Buckets args = %+v, want from rawSince %v to %v width %v", bucketCall, rawSince, to, time.Duration(resp.BucketSeconds)*time.Second)
	}
	if len(f.tel.dailyCalls) != 1 {
		t.Fatalf("Daily calls = %d, want 1", len(f.tel.dailyCalls))
	}
	dailyCall := f.tel.dailyCalls[0]
	if dailyCall.from != day18 || dailyCall.to != day18 {
		t.Errorf("Daily range = %s..%s, want %s..%s", dailyCall.from, dailyCall.to, day18, day18)
	}
	sessionView := resp.Sessions[0]
	if len(sessionView.Buckets) != 1 {
		t.Fatalf("buckets = %+v, want 1", sessionView.Buckets)
	}
	bucket := sessionView.Buckets[0]
	if bucket.ActiveSeconds != 12.5 || bucket.Requests != 2 || bucket.Errors != 1 || bucket.ToolCalls != 3 || bucket.ToolFailures != 1 || bucket.Compactions != 1 || bucket.Subagents != 2 {
		t.Errorf("bucket = %+v", bucket)
	}
	if bucket.Tokens.Input != 10 || bucket.Tokens.Output != 20 || bucket.Tokens.CacheRead != 30 || bucket.Tokens.CacheCreation != 40 || bucket.Tokens.Sum != 100 {
		t.Errorf("bucket tokens = %+v, want sum 100", bucket.Tokens)
	}
	replayAssertLocalTime(t, "bucket start", bucket.Start, rawSince)
	if len(sessionView.Days) != 1 {
		t.Fatalf("days = %+v, want only 2026-09-18", sessionView.Days)
	}
	day := sessionView.Days[0]
	if day.Day != day18 || day.ActiveSeconds != 5 || day.Requests != 4 || day.Errors != 1 || day.ToolCalls != 2 || day.ToolFailures != 1 || day.Compactions != 1 || day.Subagents != 1 || day.Tokens.Sum != 10 {
		t.Errorf("day = %+v", day)
	}
	if len(f.tel.dropsCalls) != 1 || f.tel.dropsCalls[0].from != day18 || f.tel.dropsCalls[0].to != day19 {
		t.Errorf("Drops range = %+v, want %s..%s", f.tel.dropsCalls, day18, day19)
	}
	if len(resp.Drops) != 2 || resp.Drops[0].Day != day18 || resp.Drops[1].Day != day19 {
		t.Errorf("drops = %+v", resp.Drops)
	}
}

// TestReplayTelemetryDayBoundaries checks raw_since midnight, all-before and all-after periods and zero raw_since.
func TestReplayTelemetryDayBoundaries(t *testing.T) {
	loc := replayTestLoc
	day := func(y int, m time.Month, d, hour int) time.Time {
		return time.Date(y, m, d, hour, 0, 0, 0, loc)
	}

	newFixture := func(t *testing.T) *replayFixture {
		t.Helper()
		f := replayValidFixture(t)
		f.reader.loc = loc
		return f
	}

	t.Run("raw_since exactly midnight excludes its day from days", func(t *testing.T) {
		f := newFixture(t)
		f.tel.rawSince = day(2026, 9, 19, 0)
		from := day(2026, 9, 18, 0)
		to := day(2026, 9, 20, 0)
		f.tel.daily = map[session.SessionID][]telemetry.DaySummary{
			1: {
				{Day: "2026-09-18", Requests: 1},
				{Day: "2026-09-19", Requests: 2},
				{Day: "2026-09-20", Requests: 3},
			},
		}
		f.addEvent(1, ledger.EventRecord{ID: 100, Item: 1, At: from.Add(time.Hour), By: 1, Event: ledger.EventStarted})
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app", "from", from.Format(time.RFC3339), "to", to.Format(time.RFC3339)))
		if len(f.tel.dailyCalls) != 1 || f.tel.dailyCalls[0].from != "2026-09-18" || f.tel.dailyCalls[0].to != "2026-09-18" {
			t.Errorf("Daily calls = %+v, want only 2026-09-18", f.tel.dailyCalls)
		}
		if len(resp.Sessions[0].Days) != 1 || resp.Sessions[0].Days[0].Day != "2026-09-18" {
			t.Errorf("days = %+v, want only 2026-09-18", resp.Sessions[0].Days)
		}
		if len(f.tel.bucketsCalls) != 1 || !f.tel.bucketsCalls[0].from.Equal(day(2026, 9, 19, 0)) {
			t.Errorf("Buckets call = %+v, want from raw_since", f.tel.bucketsCalls)
		}
	})

	t.Run("all before raw_since has days only and no bucket call", func(t *testing.T) {
		f := newFixture(t)
		f.tel.rawSince = day(2026, 9, 19, 15)
		from := day(2026, 9, 10, 0)
		to := day(2026, 9, 12, 0)
		f.tel.daily = map[session.SessionID][]telemetry.DaySummary{
			1: {{Day: "2026-09-10", Requests: 1}, {Day: "2026-09-11", Requests: 2}, {Day: "2026-09-12", Requests: 3}},
		}
		f.addEvent(1, ledger.EventRecord{ID: 100, Item: 1, At: from.Add(time.Hour), By: 1, Event: ledger.EventStarted})
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app", "from", from.Format(time.RFC3339), "to", to.Format(time.RFC3339)))
		if len(f.tel.bucketsCalls) != 0 {
			t.Errorf("Buckets called %d times, want 0", len(f.tel.bucketsCalls))
		}
		if len(f.tel.dailyCalls) != 1 || f.tel.dailyCalls[0].from != "2026-09-10" || f.tel.dailyCalls[0].to != "2026-09-11" {
			t.Errorf("Daily range = %+v, want 2026-09-10..2026-09-11", f.tel.dailyCalls)
		}
		days := resp.Sessions[0].Days
		if len(days) != 2 || days[0].Day != "2026-09-10" || days[1].Day != "2026-09-11" {
			t.Errorf("days = %+v, want 10 and 11", days)
		}
		if len(resp.Sessions[0].Buckets) != 0 {
			t.Errorf("buckets = %+v, want empty", resp.Sessions[0].Buckets)
		}
	})

	t.Run("all after raw_since has buckets only", func(t *testing.T) {
		f := newFixture(t)
		f.tel.rawSince = day(2026, 9, 19, 15)
		from := day(2026, 9, 20, 0)
		to := day(2026, 9, 22, 0)
		f.tel.daily = map[session.SessionID][]telemetry.DaySummary{1: {{Day: "2026-09-20", Requests: 1}}}
		f.addEvent(1, ledger.EventRecord{ID: 100, Item: 1, At: from.Add(time.Hour), By: 1, Event: ledger.EventStarted})
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app", "from", from.Format(time.RFC3339), "to", to.Format(time.RFC3339)))
		if len(f.tel.dailyCalls) != 0 {
			t.Errorf("Daily called %d times, want 0", len(f.tel.dailyCalls))
		}
		if len(f.tel.bucketsCalls) != 1 || !f.tel.bucketsCalls[0].from.Equal(from) {
			t.Errorf("Buckets calls = %+v, want from from", f.tel.bucketsCalls)
		}
		if len(resp.Sessions[0].Days) != 0 {
			t.Errorf("days = %+v, want empty", resp.Sessions[0].Days)
		}
	})

	t.Run("zero raw_since keeps all days and no buckets", func(t *testing.T) {
		f := newFixture(t)
		f.tel.rawSince = time.Time{}
		from := day(2026, 9, 18, 12)
		to := day(2026, 9, 20, 0)
		f.tel.daily = map[session.SessionID][]telemetry.DaySummary{
			1: {{Day: "2026-09-18", Requests: 1}, {Day: "2026-09-19", Requests: 2}},
		}
		f.addEvent(1, ledger.EventRecord{ID: 100, Item: 1, At: from.Add(time.Hour), By: 1, Event: ledger.EventStarted})
		resp, raw, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app", "from", from.Format(time.RFC3339), "to", to.Format(time.RFC3339)))
		if len(f.tel.bucketsCalls) != 0 {
			t.Errorf("Buckets called %d times, want 0", len(f.tel.bucketsCalls))
		}
		if len(f.tel.dailyCalls) != 1 || f.tel.dailyCalls[0].from != "2026-09-18" || f.tel.dailyCalls[0].to != "2026-09-19" {
			t.Errorf("Daily range = %+v, want 18..19", f.tel.dailyCalls)
		}
		if len(resp.Sessions[0].Days) != 2 {
			t.Errorf("days = %+v, want 2 days", resp.Sessions[0].Days)
		}
		if got := replayString(t, raw["raw_since"]); got != (time.Time{}).Format(time.RFC3339) {
			t.Errorf("raw_since = %q, want zero time", got)
		}
	})

	t.Run("to at local midnight ends previous day", func(t *testing.T) {
		f := newFixture(t)
		f.tel.rawSince = day(2026, 9, 25, 0)
		from := day(2026, 9, 18, 0)
		to := day(2026, 9, 19, 0)
		f.tel.daily = map[session.SessionID][]telemetry.DaySummary{1: {{Day: "2026-09-18", Requests: 1}}}
		f.addEvent(1, ledger.EventRecord{ID: 100, Item: 1, At: from.Add(time.Hour), By: 1, Event: ledger.EventStarted})
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app", "from", from.Format(time.RFC3339), "to", to.Format(time.RFC3339)))
		if len(f.tel.dailyCalls) != 1 || f.tel.dailyCalls[0].to != "2026-09-18" {
			t.Errorf("Daily range = %+v, want through 2026-09-18", f.tel.dailyCalls)
		}
		if len(f.tel.dropsCalls) != 1 || f.tel.dropsCalls[0].from != "2026-09-18" || f.tel.dropsCalls[0].to != "2026-09-18" {
			t.Errorf("Drops range = %+v, want 18..18", f.tel.dropsCalls)
		}
		if len(resp.Sessions[0].Days) != 1 || resp.Sessions[0].Days[0].Day != "2026-09-18" {
			t.Errorf("days = %+v", resp.Sessions[0].Days)
		}
	})
}

// TestReplayEventPagination checks the 2000-event cap, the exact 1 MiB boundary, continuation and the single oversized event.
func TestReplayEventPagination(t *testing.T) {
	t.Run("two thousand events end the page without next", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addSession(1, "alice")
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		for i := 0; i < 2000; i++ {
			f.addEvent(1, ledger.EventRecord{
				ID: ledger.EventID(i + 1), Item: 1,
				At: replayTestNow.Add(-time.Duration(2000-i) * time.Second),
				By: 1, Event: ledger.EventStarted, Note: "n",
			})
		}
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Events) != 2000 {
			t.Errorf("events len = %d, want %d", len(resp.Events), 2000)
		}
		if resp.Next != nil {
			t.Errorf("next = %+v, want nil", resp.Next)
		}
		if len(f.led.eventsCalls) != 1 || f.led.eventsCalls[0].limit != 2000 {
			t.Errorf("EventsBetween calls = %+v, want limit %d", f.led.eventsCalls, 2000)
		}
	})

	t.Run("two thousand and one events continue without loss", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addSession(1, "alice")
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		base := replayTestNow.Add(-time.Duration(2000+1) * time.Second)
		for i := 0; i < 2000+1; i++ {
			f.addEvent(1, ledger.EventRecord{
				ID: ledger.EventID(i + 1), Item: 1,
				At: base.Add(time.Duration(i) * time.Second), By: 1, Event: ledger.EventStarted, Note: "n",
			})
		}
		resp, raw, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Events) != 2000 {
			t.Fatalf("first page events len = %d, want %d", len(resp.Events), 2000)
		}
		if resp.Next == nil {
			t.Fatal("first page next = nil, want cursor")
		}
		last := resp.Events[len(resp.Events)-1]
		replayAssertLocalTime(t, "next display_at", resp.Next.DisplayAt, last.DisplayAt)
		if resp.Next.ID != last.ID {
			t.Errorf("next.ID = %d, want %d", resp.Next.ID, last.ID)
		}
		rawNext := replayObject(t, raw["next"])
		if _, ok := rawNext["display_at"]; !ok {
			t.Errorf("next raw = %v, want display_at", rawNext)
		}
		if _, ok := rawNext["id"]; !ok {
			t.Errorf("next raw = %v, want id", rawNext)
		}
		cursorJSON, err := json.Marshal(resp.Next)
		if err != nil {
			t.Fatalf("marshal cursor: %v", err)
		}
		f.log.reset()
		f.led.eventsCalls = nil
		rec := f.get(t, replayProjectQuery("example/app", "after", string(cursorJSON)))
		if rec.Code != http.StatusOK {
			t.Fatalf("second page status = %d, body %s", rec.Code, rec.Body.String())
		}
		var second replayEventsPage
		if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
			t.Fatalf("decode second page: %v", err)
		}
		if len(second.Events) != 1 || second.Events[0].ID != 2000+1 || second.Next != nil {
			t.Errorf("second page = %+v", second)
		}
		if len(f.led.eventsCalls) != 1 || f.led.eventsCalls[0].after == nil || f.led.eventsCalls[0].after.ID != last.ID || !f.led.eventsCalls[0].after.At.Equal(last.DisplayAt) {
			t.Errorf("continuation EventsBetween call = %+v", f.led.eventsCalls)
		}
	})

	t.Run("occurred_at cursor uses display time across pages", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addSession(1, "alice")
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		base := replayTestNow.Add(-3 * time.Hour)
		for i := 0; i < 1999; i++ {
			at := base.Add(time.Duration(i) * time.Second)
			f.addEvent(1, ledger.EventRecord{
				ID: ledger.EventID(i + 1), Item: 1, At: at, By: 1, Event: ledger.EventStarted, Note: "n",
			})
		}
		lastAt := base.Add(2500 * time.Second)
		lastOccurred := base.Add(2000 * time.Second)
		nextAt := base.Add(100 * time.Second)
		nextOccurred := base.Add(2100 * time.Second)
		f.addEvent(1, ledger.EventRecord{
			ID: 2000, Item: 1, At: lastAt, OccurredAt: lastOccurred, By: 1, Event: ledger.EventStarted, Note: "last",
		})
		f.addEvent(1, ledger.EventRecord{
			ID: 2001, Item: 1, At: nextAt, OccurredAt: nextOccurred, By: 1, Event: ledger.EventStarted, Note: "next",
		})
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Events) != 2000 {
			t.Fatalf("first page events len = %d, want 2000", len(resp.Events))
		}
		last := resp.Events[len(resp.Events)-1]
		if last.ID != 2000 || last.OccurredAt == nil || !last.OccurredAt.Equal(lastOccurred) || !last.At.Equal(lastAt) {
			t.Fatalf("last event = %+v, want id 2000 at %v occurred %v", last, lastAt, lastOccurred)
		}
		if resp.Next == nil || resp.Next.ID != 2000 {
			t.Fatalf("next = %+v, want cursor after event 2000", resp.Next)
		}
		if !resp.Next.DisplayAt.Equal(lastOccurred) || resp.Next.DisplayAt.Equal(lastAt) {
			t.Errorf("next.display_at = %v, want occurred display time %v, not at %v", resp.Next.DisplayAt, lastOccurred, lastAt)
		}
		cursorJSON, err := json.Marshal(resp.Next)
		if err != nil {
			t.Fatalf("marshal cursor: %v", err)
		}
		f.log.reset()
		f.led.eventsCalls = nil
		rec := f.get(t, replayProjectQuery("example/app", "after", string(cursorJSON)))
		if rec.Code != http.StatusOK {
			t.Fatalf("second page status = %d, body %s", rec.Code, rec.Body.String())
		}
		var second replayEventsPage
		if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
			t.Fatalf("decode second page: %v", err)
		}
		if len(second.Events) != 1 || second.Events[0].ID != 2001 || second.Next != nil {
			t.Errorf("second page = %+v, want only event 2001 and no next", second)
		}
		if got := f.led.eventsCalls; len(got) != 1 || got[0].after == nil || got[0].after.ID != 2000 || !got[0].after.At.Equal(lastOccurred) {
			t.Errorf("continuation EventsBetween call = %+v, want after occurred display time %v id 2000", got, lastOccurred)
		}
	})

	t.Run("exact one MiB boundary includes the next event", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addSession(1, "alice")
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		base := replayTestNow.Add(-time.Hour)
		viewItem, err := (&replayReadState{projectNames: map[external.ProjectID]string{1: "example/app"}}).itemView(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		if err != nil {
			t.Fatal(err)
		}
		makeView := func(id ledger.EventID, at time.Time, note string) replayEvent {
			return replayEvent{
				ID: id, At: clock.Local(at), DisplayAt: clock.Local(at), By: "alice", Item: viewItem,
				Event: ledger.EventStarted, Note: note, NoteHTML: mdtext.RenderBlock(note), Causes: make(wireSlice[replayCause], 0),
			}
		}
		firstAt := base
		secondAt := base.Add(time.Second)
		// The note appears twice in the page (plain and rendered), so each note
		// byte costs two bytes; an emphasised first note shifts the size by an
		// odd amount so the remaining space can always be filled exactly.
		const probeLen = 100
		var firstNote string
		var firstRaw, secondProbeRaw []byte
		for _, candidate := range []string{"a", "*a*"} {
			firstNote = candidate
			var err error
			firstRaw, err = json.Marshal(makeView(1, firstAt, firstNote))
			if err != nil {
				t.Fatal(err)
			}
			secondProbeRaw, err = json.Marshal(makeView(2, secondAt, strings.Repeat("x", probeLen)))
			if err != nil {
				t.Fatal(err)
			}
			if (1<<20-(3+len(firstRaw)+len(secondProbeRaw)))%2 == 0 {
				break
			}
		}
		// Array bytes: '[' + first + ',' + second + ']' must equal exactly 1 MiB.
		noteLen := probeLen + (1<<20-(3+len(firstRaw)+len(secondProbeRaw)))/2
		if noteLen < 0 {
			t.Fatalf("note length %d is negative; first event too large %d", noteLen, len(firstRaw))
		}
		note := strings.Repeat("x", noteLen)
		f.addEvent(1, ledger.EventRecord{ID: 1, Item: 1, At: firstAt, By: 1, Event: ledger.EventStarted, Note: firstNote})
		f.addEvent(1, ledger.EventRecord{ID: 2, Item: 1, At: secondAt, By: 1, Event: ledger.EventStarted, Note: note})
		f.addEvent(1, ledger.EventRecord{
			ID: 3, Item: 999, At: secondAt.Add(time.Second), By: 99,
			Event: ledger.EventStarted, Note: "c",
		})
		resp, _, body := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Events) != 2 {
			t.Fatalf("events len = %d, want 2 (exact 1 MiB page)", len(resp.Events))
		}
		if resp.Next == nil || resp.Next.ID != 2 {
			t.Errorf("next = %+v, want cursor for event 2", resp.Next)
		}
		var rawPage struct {
			Events json.RawMessage `json:"events"`
		}
		if err := json.Unmarshal(body, &rawPage); err != nil {
			t.Fatalf("decode raw events array: %v", err)
		}
		if len(rawPage.Events) != 1<<20 {
			t.Errorf("events array size = %d, want %d", len(rawPage.Events), 1<<20)
		}
		for _, call := range f.led.getManyCalls {
			for _, id := range call {
				if id == 999 {
					t.Errorf("GetMany loaded item 999 of excluded event 3: %v", f.led.getManyCalls)
				}
			}
		}
		for _, call := range f.sess.nameCalls {
			for _, id := range call {
				if id == 99 {
					t.Errorf("Names resolved session 99 of excluded event 3: %v", f.sess.nameCalls)
				}
			}
		}
	})

	t.Run("single oversized event is the whole page", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addSession(1, "alice")
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		base := replayTestNow.Add(-time.Hour)
		huge := strings.Repeat("x", 1<<20+100)
		f.addEvent(1, ledger.EventRecord{ID: 1, Item: 1, At: base, By: 1, Event: ledger.EventStarted, Note: huge})
		f.addEvent(1, ledger.EventRecord{ID: 2, Item: 1, At: base.Add(time.Second), By: 1, Event: ledger.EventStarted, Note: "small"})
		resp, _, body := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Events) != 1 || resp.Events[0].ID != 1 {
			t.Fatalf("events = %+v, want only oversized event 1", resp.Events)
		}
		if resp.Next == nil || resp.Next.ID != 1 {
			t.Errorf("next = %+v, want cursor for event 1", resp.Next)
		}
		var rawPage struct {
			Events json.RawMessage `json:"events"`
		}
		if err := json.Unmarshal(body, &rawPage); err != nil {
			t.Fatalf("decode raw events: %v", err)
		}
		if len(rawPage.Events) <= 1<<20 {
			t.Errorf("oversized page array size = %d, want > %d", len(rawPage.Events), 1<<20)
		}
		f.led.eventsCalls = nil
		f.log.reset()
		rec := f.get(t, replayProjectQuery("example/app", "after", fmt.Sprintf(`{"display_at":%q,"id":1}`, resp.Next.DisplayAt.Format(time.RFC3339Nano))))
		if rec.Code != http.StatusOK {
			t.Fatalf("second page status = %d: %s", rec.Code, rec.Body.String())
		}
		var second replayEventsPage
		if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
			t.Fatalf("decode second page: %v", err)
		}
		if len(second.Events) != 1 || second.Events[0].ID != 2 || second.Next != nil {
			t.Errorf("second page = %+v", second)
		}
	})

	t.Run("oversized event alone ends pagination", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addSession(1, "alice")
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{ID: 1, Item: 1, At: replayTestNow.Add(-time.Hour), By: 1, Event: ledger.EventStarted, Note: strings.Repeat("x", 1<<20+10)})
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Events) != 1 || resp.Events[0].ID != 1 || resp.Next != nil {
			t.Errorf("events/next = %+v/%+v, want one event and nil next", resp.Events, resp.Next)
		}
	})
}

// TestReplaySessionPagination checks the 20-session cap, inclusive sessions_after, the 1 MiB cap and least one session.
func TestReplaySessionPagination(t *testing.T) {
	t.Run("twenty sessions and sessions_after continuation", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		for i := 1; i <= 25; i++ {
			f.addSession(session.SessionID(i), fmt.Sprintf("session-%02d", i))
		}
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		for i := 1; i <= 25; i++ {
			f.addEvent(1, ledger.EventRecord{
				ID: ledger.EventID(i), Item: 1, At: replayTestNow.Add(-time.Duration(100-i) * time.Second),
				By: session.SessionID(i), Event: ledger.EventStarted,
			})
		}
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Sessions) != 20 {
			t.Fatalf("first page sessions = %d, want %d", len(resp.Sessions), 20)
		}
		for i, view := range resp.Sessions {
			want := fmt.Sprintf("session-%02d", i+1)
			if view.Session != want {
				t.Errorf("sessions[%d] = %q, want %q", i, view.Session, want)
			}
		}
		if resp.SessionsNext == nil || *resp.SessionsNext != "session-21" {
			t.Fatalf("sessions_next = %v, want session-21", resp.SessionsNext)
		}
		f.log.reset()
		f.tel.dropsCalls = nil
		rec := f.get(t, replayProjectQuery("example/app", "sessions_after", *resp.SessionsNext))
		if rec.Code != http.StatusOK {
			t.Fatalf("second page status = %d: %s", rec.Code, rec.Body.String())
		}
		var second replaySessionsPage
		if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
			t.Fatalf("decode second page: %v", err)
		}
		if len(second.Sessions) != 5 || second.SessionsNext != nil {
			t.Fatalf("second page sessions = %d next = %v, want 5 and nil", len(second.Sessions), second.SessionsNext)
		}
		seen := make(map[string]bool)
		for _, view := range resp.Sessions {
			seen[view.Session] = true
		}
		for i, view := range second.Sessions {
			want := fmt.Sprintf("session-%02d", i+21)
			if view.Session != want {
				t.Errorf("second sessions[%d] = %q, want %q", i, view.Session, want)
			}
			if seen[view.Session] {
				t.Errorf("session %q duplicated across pages", view.Session)
			}
			seen[view.Session] = true
		}
		if len(seen) != 25 {
			t.Errorf("total sessions = %d, want 25", len(seen))
		}
		if len(f.tel.dropsCalls) != 0 {
			t.Errorf("session continuation called Drops: %v", f.tel.dropsCalls)
		}
	})

	t.Run("sessions_after includes an existing name", func(t *testing.T) {
		f := replayValidFixture(t)
		f.addSession(2, "bob")
		f.addSession(3, "carol")
		f.addEvent(1, ledger.EventRecord{ID: 10, Item: 1, At: replayTestNow.Add(-2 * time.Hour), By: 2, Event: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{ID: 11, Item: 1, At: replayTestNow.Add(-90 * time.Minute), By: 3, Event: ledger.EventStarted})
		f.log.reset()
		rec := f.get(t, replayProjectQuery("example/app", "sessions_after", "bob"))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
		var page replaySessionsPage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(page.Sessions) != 2 || page.Sessions[0].Session != "bob" || page.Sessions[1].Session != "carol" || page.SessionsNext != nil {
			t.Errorf("page = %+v, want bob and carol", page)
		}
	})

	t.Run("sessions_after lower bound between candidates", func(t *testing.T) {
		f := replayValidFixture(t)
		f.addSession(2, "bob")
		f.addSession(3, "carol")
		f.addEvent(1, ledger.EventRecord{ID: 10, Item: 1, At: replayTestNow.Add(-2 * time.Hour), By: 2, Event: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{ID: 11, Item: 1, At: replayTestNow.Add(-90 * time.Minute), By: 3, Event: ledger.EventStarted})
		rec := f.get(t, replayProjectQuery("example/app", "sessions_after", "bravo"))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
		var page replaySessionsPage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(page.Sessions) != 1 || page.Sessions[0].Session != "carol" || page.SessionsNext != nil {
			t.Errorf("page = %+v, want only carol for lower bound bravo", page)
		}
	})

	t.Run("sessions_after beyond all candidates is empty", func(t *testing.T) {
		f := replayValidFixture(t)
		f.addSession(2, "bob")
		f.addSession(3, "carol")
		f.addEvent(1, ledger.EventRecord{ID: 10, Item: 1, At: replayTestNow.Add(-2 * time.Hour), By: 2, Event: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{ID: 11, Item: 1, At: replayTestNow.Add(-90 * time.Minute), By: 3, Event: ledger.EventStarted})
		rec := f.get(t, replayProjectQuery("example/app", "sessions_after", "zoe"))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
		raw := replayDecodeRaw(t, rec.Body.Bytes())
		if sessions, ok := raw["sessions"].([]any); !ok || len(sessions) != 0 {
			t.Errorf("raw sessions = %v, want empty array", raw["sessions"])
		}
		if raw["sessions_next"] != nil {
			t.Errorf("sessions_next = %v, want null", raw["sessions_next"])
		}
		var page replaySessionsPage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(page.Sessions) != 0 || page.SessionsNext != nil {
			t.Errorf("page = %+v, want empty sessions and nil next", page)
		}
	})

	t.Run("exactly twenty sessions end the page without next", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		for i := 1; i <= 20; i++ {
			f.addSession(session.SessionID(i), fmt.Sprintf("session-%02d", i))
			f.addEvent(1, ledger.EventRecord{
				ID: ledger.EventID(i), Item: 1, At: replayTestNow.Add(-time.Duration(100-i) * time.Second),
				By: session.SessionID(i), Event: ledger.EventStarted,
			})
		}
		resp, raw, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Sessions) != 20 {
			t.Fatalf("sessions = %d, want 20", len(resp.Sessions))
		}
		if resp.SessionsNext != nil || raw["sessions_next"] != nil {
			t.Errorf("sessions_next = %v raw %v, want null", resp.SessionsNext, raw["sessions_next"])
		}
		for i, view := range resp.Sessions {
			if want := fmt.Sprintf("session-%02d", i+1); view.Session != want {
				t.Errorf("sessions[%d] = %q, want %q", i, view.Session, want)
			}
		}
	})

	t.Run("exact one MiB session page includes the boundary session", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{ID: 1, Item: 1, At: replayTestNow.Add(-3 * time.Hour), By: 1, Event: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{ID: 2, Item: 1, At: replayTestNow.Add(-2 * time.Hour), By: 2, Event: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{ID: 3, Item: 1, At: replayTestNow.Add(-time.Hour), By: 3, Event: ledger.EventStarted})
		f.tel.rawSince = replayTestNow.Add(-24 * time.Hour)
		base := replayTestNow.Add(-time.Hour)
		makeBucketViews := func(n int) wireSlice[replayBucket] {
			out := make(wireSlice[replayBucket], 0, n)
			for i := 0; i < n; i++ {
				out = append(out, replayBucket{
					Start:  clock.Local(base.Add(time.Duration(i) * time.Minute)),
					Tokens: replayTokensView(telemetry.Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4}),
				})
			}
			return out
		}
		makeBuckets := func(n int) []telemetry.Bucket {
			out := make([]telemetry.Bucket, n)
			for i := range out {
				out[i] = telemetry.Bucket{
					Start:  base.Add(time.Duration(i) * time.Minute),
					Tokens: telemetry.Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4},
				}
			}
			return out
		}
		const maxPageBytes = 1 << 20
		sessionSize := func(firstName string, n int) (int, error) {
			views := []replaySession{
				{Session: firstName, Buckets: makeBucketViews(n), Days: make(wireSlice[replayDay], 0)},
				{Session: "b", Buckets: makeBucketViews(n), Days: make(wireSlice[replayDay], 0)},
			}
			raw, err := json.Marshal(views)
			if err != nil {
				return 0, err
			}
			return len(raw), nil
		}
		low, high := 0, 1
		for {
			size, err := sessionSize("a", high)
			if err != nil {
				t.Fatalf("marshal session page: %v", err)
			}
			if size > maxPageBytes {
				break
			}
			low = high
			high *= 2
		}
		for low+1 < high {
			mid := (low + high) / 2
			size, err := sessionSize("a", mid)
			if err != nil {
				t.Fatalf("marshal session page: %v", err)
			}
			if size <= maxPageBytes {
				low = mid
			} else {
				high = mid
			}
		}
		size, err := sessionSize("a", low)
		if err != nil {
			t.Fatalf("marshal session page: %v", err)
		}
		firstName := "a" + strings.Repeat("a", maxPageBytes-size)
		f.addSession(1, firstName)
		f.addSession(2, "b")
		f.addSession(3, "carol")
		buckets := makeBuckets(low)
		f.tel.buckets = map[session.SessionID][]telemetry.Bucket{1: buckets, 2: buckets}
		resp, _, body := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Sessions) != 2 || resp.Sessions[0].Session != firstName || resp.Sessions[1].Session != "b" {
			t.Fatalf("sessions = %+v, want firstName and b at exact 1 MiB", resp.Sessions)
		}
		if resp.SessionsNext == nil || *resp.SessionsNext != "carol" {
			t.Errorf("sessions_next = %v, want carol", resp.SessionsNext)
		}
		var rawPage struct {
			Sessions json.RawMessage `json:"sessions"`
		}
		if err := json.Unmarshal(body, &rawPage); err != nil {
			t.Fatalf("decode raw sessions: %v", err)
		}
		if len(rawPage.Sessions) != maxPageBytes {
			t.Errorf("sessions array size = %d, want %d", len(rawPage.Sessions), maxPageBytes)
		}
	})

	t.Run("one MiB stops before the next session", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addSession(1, "alice")
		f.addSession(2, "bob")
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{ID: 1, Item: 1, At: replayTestNow.Add(-time.Hour), By: 1, Event: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{ID: 2, Item: 1, At: replayTestNow.Add(-time.Hour), By: 2, Event: ledger.EventStarted})
		f.tel.rawSince = replayTestNow.Add(-24 * time.Hour)
		makeBuckets := func(n int) []telemetry.Bucket {
			out := make([]telemetry.Bucket, n)
			for i := range out {
				out[i] = telemetry.Bucket{
					Start:         replayTestNow.Add(-time.Duration(n-i) * time.Minute),
					ActiveSeconds: 1.25, Requests: 1, Errors: 1, ToolCalls: 2, ToolFailures: 1,
					Compactions: 1, Subagents: 1,
					Tokens: telemetry.Tokens{Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4},
				}
			}
			return out
		}
		buckets := makeBuckets(4000)
		f.tel.buckets = map[session.SessionID][]telemetry.Bucket{1: buckets, 2: buckets}
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Sessions) != 1 || resp.Sessions[0].Session != "alice" {
			t.Fatalf("first page sessions = %+v, want only alice", resp.Sessions)
		}
		if resp.SessionsNext == nil || *resp.SessionsNext != "bob" {
			t.Fatalf("sessions_next = %v, want bob", resp.SessionsNext)
		}
		f.log.reset()
		rec := f.get(t, replayProjectQuery("example/app", "sessions_after", "bob"))
		if rec.Code != http.StatusOK {
			t.Fatalf("second page status = %d: %s", rec.Code, rec.Body.String())
		}
		var second replaySessionsPage
		if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(second.Sessions) != 1 || second.Sessions[0].Session != "bob" || second.SessionsNext != nil {
			t.Errorf("second page = %+v, want bob", second)
		}
	})

	t.Run("first session larger than one MiB is kept alone", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addSession(1, "alice")
		f.addSession(2, "bob")
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{ID: 1, Item: 1, At: replayTestNow.Add(-time.Hour), By: 1, Event: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{ID: 2, Item: 1, At: replayTestNow.Add(-time.Hour), By: 2, Event: ledger.EventStarted})
		f.tel.rawSince = replayTestNow.Add(-24 * time.Hour)
		huge := make([]telemetry.Bucket, 7000)
		for i := range huge {
			huge[i] = telemetry.Bucket{Start: replayTestNow.Add(-time.Duration(i) * time.Minute), ActiveSeconds: 1.5}
		}
		f.tel.buckets = map[session.SessionID][]telemetry.Bucket{1: huge, 2: {{Start: replayTestNow.Add(-time.Hour), Requests: 1}}}
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Sessions) != 1 || resp.Sessions[0].Session != "alice" {
			t.Fatalf("sessions = %d, want only oversized alice", len(resp.Sessions))
		}
		if resp.SessionsNext == nil || *resp.SessionsNext != "bob" {
			t.Errorf("sessions_next = %v, want bob", resp.SessionsNext)
		}
	})
}

// TestReplayContinuationFieldsAndCalls checks continuation response keys and which lower reads each request performs.
func TestReplayContinuationFieldsAndCalls(t *testing.T) {
	f := replayValidFixture(t)
	f.addSession(2, "bob")
	f.addEvent(1, ledger.EventRecord{ID: 3, Item: 1, At: replayTestNow.Add(-time.Hour), By: 2, Event: ledger.EventStarted})

	first, firstRaw, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
	replayAssertObjectKeys(t, firstRaw,
		"now", "from", "to", "projects", "bucket_seconds", "raw_since", "items", "initial",
		"events", "next", "waits", "pendings", "decisions", "anomalies", "gaps",
		"sessions", "sessions_next", "drops")
	if len(first.Events) != 3 {
		t.Fatalf("first events len = %d, want 3", len(first.Events))
	}
	firstCounts := f.log.counts()
	for _, method := range []string{"external.List", "external.Find", "ledger.EventsBetween", "ledger.StatusAt", "ledger.Waits", "ledger.Pendings", "ledger.Decisions", "ledger.DecisionCorrections", "reconcile.History", "reconcile.Gaps", "ledger.GetMany", "session.Names", "telemetry.RawSinceTx", "telemetry.BucketsWithRawSince", "telemetry.Drops"} {
		if firstCounts[method] == 0 {
			t.Errorf("first page did not call %s: %v", method, firstCounts)
		}
	}
	if firstCounts["telemetry.RawSince"] != 0 {
		t.Errorf("first page called telemetry.RawSince %d times, want RawSinceTx inside the request transaction", firstCounts["telemetry.RawSince"])
	}
	replayAssertSingleTx(t, f)

	order := f.log.order()
	listIndex := -1
	rawIndex := -1
	for i, method := range order {
		if method == "external.List" && listIndex == -1 {
			listIndex = i
		}
		if method == "telemetry.RawSinceTx" {
			rawIndex = i
		}
	}
	if listIndex == -1 || rawIndex == -1 || rawIndex <= listIndex {
		t.Errorf("call order = %v, want RawSinceTx inside the transaction read sequence after List", order)
	}

	lastEvent := first.Events[len(first.Events)-1]
	cursor := replayEventCursor{DisplayAt: lastEvent.DisplayAt, ID: lastEvent.ID}
	cursorJSON, err := json.Marshal(cursor)
	if err != nil {
		t.Fatalf("marshal cursor: %v", err)
	}
	f.log.reset()
	rec := f.get(t, replayProjectQuery("example/app", "after", string(cursorJSON)))
	if rec.Code != http.StatusOK {
		t.Fatalf("events continuation status = %d: %s", rec.Code, rec.Body.String())
	}
	var eventsPage replayEventsPage
	if err := json.Unmarshal(rec.Body.Bytes(), &eventsPage); err != nil {
		t.Fatalf("decode events page: %v", err)
	}
	replayAssertObjectKeys(t, replayDecodeRaw(t, rec.Body.Bytes()), "now", "from", "to", "events", "next")
	if len(eventsPage.Events) != 0 || eventsPage.Next != nil {
		t.Errorf("empty continuation events = %+v", eventsPage)
	}
	for _, method := range []string{"ledger.StatusAt", "ledger.Waits", "ledger.Pendings", "ledger.Decisions", "ledger.DecisionCorrections", "reconcile.History", "reconcile.Gaps", "telemetry.RawSince", "telemetry.RawSinceTx", "telemetry.Buckets", "telemetry.BucketsWithRawSince", "telemetry.Daily", "telemetry.Drops"} {
		if f.log.count(method) != 0 {
			t.Errorf("events continuation called %s: %v", method, f.log.order())
		}
	}
	eventsCounts := f.log.counts()
	if eventsCounts["ledger.EventsBetween"] != 1 || eventsCounts["external.List"] != 1 || eventsCounts["external.Find"] != 1 {
		t.Errorf("events continuation counts = %v", eventsCounts)
	}
	replayAssertSingleTx(t, f)

	f.log.reset()
	rec = f.get(t, replayProjectQuery("example/app", "sessions_after", "alice"))
	if rec.Code != http.StatusOK {
		t.Fatalf("sessions continuation status = %d: %s", rec.Code, rec.Body.String())
	}
	replayAssertObjectKeys(t, replayDecodeRaw(t, rec.Body.Bytes()), "now", "from", "to", "sessions", "sessions_next")
	sessionsCounts := f.log.counts()
	for _, method := range []string{"external.List", "external.Find", "ledger.EventsBetween", "ledger.StatusAt", "ledger.Waits", "ledger.Pendings", "ledger.Decisions", "reconcile.History", "ledger.GetMany", "session.Names", "telemetry.RawSinceTx", "telemetry.BucketsWithRawSince"} {
		if sessionsCounts[method] == 0 {
			t.Errorf("sessions continuation did not call %s: %v", method, sessionsCounts)
		}
	}
	for _, method := range []string{"reconcile.Gaps", "telemetry.Drops", "telemetry.RawSince"} {
		if sessionsCounts[method] != 0 {
			t.Errorf("sessions continuation called %s: %v", method, sessionsCounts)
		}
	}
	replayAssertSingleTx(t, f)
}

// TestReplayPaginationResolvesOnlyIncludedReferences checks that pagination
// resolves items and session names only for records that enter the response.
func TestReplayPaginationResolvesOnlyIncludedReferences(t *testing.T) {
	t.Run("excluded event item and session are not read", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addSession(1, "alice")
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{
			ID: 1, Item: 1, At: replayTestNow.Add(-2 * time.Hour), By: 1, Event: ledger.EventStarted,
			Note: strings.Repeat("x", (1<<20)+10),
		})
		f.addEvent(1, ledger.EventRecord{
			ID: 2, Item: 999, At: replayTestNow.Add(-time.Hour), By: 99, Event: ledger.EventStarted, Note: "small",
		})
		resp, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
		if len(resp.Events) != 1 || resp.Events[0].ID != 1 || resp.Next == nil || resp.Next.ID != 1 {
			t.Fatalf("events/next = %+v/%+v, want only event 1 and next 1", resp.Events, resp.Next)
		}
		for _, call := range f.led.getManyCalls {
			for _, id := range call {
				if id == 999 {
					t.Errorf("GetMany loaded missing item 999 of excluded event 2: %v", f.led.getManyCalls)
				}
			}
		}
		for _, call := range f.sess.nameCalls {
			for _, id := range call {
				if id == 99 {
					t.Errorf("Names resolved missing session 99 of excluded event 2: %v", f.sess.nameCalls)
				}
			}
		}
	})

	t.Run("event continuation skips excluded event references", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addSession(1, "alice")
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		f.addItem(ledger.Item{ID: 2, Project: 1, Kind: ledger.KindUnit, Title: "Other", Status: ledger.EventStarted})
		base := replayTestNow.Add(-3 * time.Hour)
		f.addEvent(1, ledger.EventRecord{ID: 1, Item: 1, At: base, By: 1, Event: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{
			ID: 2, Item: 1, At: base.Add(time.Hour), By: 1, Event: ledger.EventStarted,
			Note: strings.Repeat("x", (1<<20)+10),
		})
		f.addEvent(1, ledger.EventRecord{ID: 3, Item: 2, At: base.Add(2 * time.Hour), By: 99, Event: ledger.EventStarted, Note: "small"})
		cursor := replayEventCursor{DisplayAt: base, ID: 1}
		cursorJSON, err := json.Marshal(cursor)
		if err != nil {
			t.Fatalf("marshal cursor: %v", err)
		}
		rec := f.get(t, replayProjectQuery("example/app", "after", string(cursorJSON)))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
		var page replayEventsPage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(page.Events) != 1 || page.Events[0].ID != 2 || page.Next == nil || page.Next.ID != 2 {
			t.Fatalf("page = %+v, want only event 2 and next 2", page)
		}
		for _, call := range f.led.getManyCalls {
			for _, id := range call {
				if id == 2 {
					t.Errorf("GetMany loaded item 2 of excluded event 3: %v", f.led.getManyCalls)
				}
			}
		}
		for _, call := range f.sess.nameCalls {
			for _, id := range call {
				if id == 99 {
					t.Errorf("Names resolved session 99 of excluded event 3: %v", f.sess.nameCalls)
				}
			}
		}
	})

	t.Run("session continuation ignores excluded sources", func(t *testing.T) {
		f := newReplayFixture(t, replayOneProject())
		f.addSession(1, "alice")
		f.addSession(2, "bob")
		f.addItem(ledger.Item{ID: 1, Project: 1, Kind: ledger.KindUnit, Title: "Unit", Status: ledger.EventStarted})
		f.addItem(ledger.Item{ID: 2, Project: 1, Kind: ledger.KindUnit, Title: "Other", Status: ledger.EventStarted})
		f.addEvent(1, ledger.EventRecord{
			ID: 1, Item: 1, At: replayTestNow.Add(-2 * time.Hour), By: 1, Event: ledger.EventStarted,
			Note: strings.Repeat("x", (1<<20)+10),
		})
		f.addEvent(1, ledger.EventRecord{ID: 2, Item: 2, At: replayTestNow.Add(-time.Hour), By: 2, Event: ledger.EventStarted, Note: "small"})
		f.led.waits = []ledger.Wait{{
			ID: 1, Project: 1, Kind: ledger.WaitAnswer, WaitedSession: 98,
			StartedAt: replayTestNow.Add(-30 * time.Minute), StartedBy: 1,
			EndedAt: replayTestNow.Add(-20 * time.Minute), EndedHow: "other",
		}}
		rec := f.get(t, replayProjectQuery("example/app", "sessions_after", "alice"))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
		var page replaySessionsPage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(page.Sessions) != 1 || page.Sessions[0].Session != "alice" || page.SessionsNext != nil {
			t.Errorf("page = %+v, want only alice", page)
		}
		for _, call := range f.led.getManyCalls {
			for _, id := range call {
				if id == 2 {
					t.Errorf("session continuation loaded item 2 of excluded event 2: %v", f.led.getManyCalls)
				}
			}
		}
		for _, call := range f.sess.nameCalls {
			for _, id := range call {
				if id == 2 || id == 98 {
					t.Errorf("session continuation resolved excluded session %d: %v", id, f.sess.nameCalls)
				}
			}
		}
	})
}

// TestReplayReadOnlyTransactionDoesNotBlockWrites checks that the replay request
// runs in a read-only transaction and does not take the write lock.
func TestReplayReadOnlyTransactionDoesNotBlockWrites(t *testing.T) {
	f := replayValidFixture(t)
	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(4)
	if err := f.db.Exec("CREATE TABLE replay_readonly_probe (id INTEGER PRIMARY KEY, note TEXT NOT NULL)").Error; err != nil {
		t.Fatalf("create probe table: %v", err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	f.led.onStatusAt = func() {
		once.Do(func() { close(entered) })
		<-release
	}
	engine := gin.New()
	engine.GET("/api/v1/replay", f.module().handleReplay)
	target := "/api/v1/replay?" + replayProjectQuery("example/app").Encode()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		engine.ServeHTTP(rec, req)
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("replay request did not reach StatusAt")
	}
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- f.db.Exec("INSERT INTO replay_readonly_probe (id, note) VALUES (1, 'ok')").Error
	}()
	var writeErr error
	wrote := false
	select {
	case writeErr = <-writeDone:
		wrote = true
	case <-time.After(time.Second):
		t.Error("concurrent write was blocked by the replay transaction; want a read-only transaction that does not take the write lock")
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("replay request did not finish after releasing StatusAt")
	}
	if !wrote {
		select {
		case writeErr = <-writeDone:
		case <-time.After(6 * time.Second):
			t.Fatal("concurrent write did not finish after the replay transaction ended")
		}
	}
	if writeErr != nil {
		t.Errorf("concurrent write error = %v, want nil", writeErr)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("replay status = %d, body %s", rec.Code, rec.Body.String())
	}
	replayAssertSingleTx(t, f)
}

// TestReplayNoCacheAndSingleTransaction checks that each request re-reads within one transaction and changes are visible.
func TestReplayNoCacheAndSingleTransaction(t *testing.T) {
	f := replayValidFixture(t)
	first, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
	if len(first.Events) != 2 {
		t.Fatalf("first events len = %d, want 2", len(first.Events))
	}
	replayAssertSingleTx(t, f)
	firstEventsCalls := len(f.led.eventsCalls)
	firstGetManyCalls := len(f.led.getManyCalls)
	firstNamesCalls := len(f.sess.nameCalls)

	f.addEvent(1, ledger.EventRecord{
		ID: 9, Item: 1, At: replayTestNow.Add(-10 * time.Minute), By: 1, Event: ledger.EventReturned,
	})
	second, _, _ := replayGetFirstPage(t, f, replayProjectQuery("example/app"))
	if len(second.Events) != 3 || second.Events[2].ID != 9 {
		t.Errorf("second events = %+v, want new event 9 visible", second.Events)
	}
	if len(f.led.eventsCalls) != firstEventsCalls+1 || len(f.led.getManyCalls) != firstGetManyCalls+1 || len(f.sess.nameCalls) != firstNamesCalls+1 {
		t.Errorf("calls grew events %d->%d getMany %d->%d names %d->%d, want one more of each",
			firstEventsCalls, len(f.led.eventsCalls), firstGetManyCalls, len(f.led.getManyCalls), firstNamesCalls, len(f.sess.nameCalls))
	}
	replayAssertSingleTx(t, f)
}

// TestReplayLowerErrorsAndMissingNames checks that lower failures and unresolved session names become error responses.
func TestReplayLowerErrorsAndMissingNames(t *testing.T) {
	lowerError := errors.New("lower read failed")
	cases := []struct {
		name  string
		setup func(f *replayFixture)
	}{
		{name: "external list", setup: func(f *replayFixture) { f.ext.errList = lowerError }},
		{name: "external find", setup: func(f *replayFixture) { f.ext.errFind = lowerError }},
		{name: "events between", setup: func(f *replayFixture) { f.led.errEvents = lowerError }},
		{name: "status at", setup: func(f *replayFixture) { f.led.errStatus = lowerError }},
		{name: "waits", setup: func(f *replayFixture) { f.led.errWaits = lowerError }},
		{name: "pendings", setup: func(f *replayFixture) { f.led.errPendings = lowerError }},
		{name: "decisions", setup: func(f *replayFixture) { f.led.errDecisions = lowerError }},
		{name: "decision corrections", setup: func(f *replayFixture) { f.led.errCorrections = lowerError }},
		{name: "history", setup: func(f *replayFixture) { f.rec.errHistory = lowerError }},
		{name: "gaps", setup: func(f *replayFixture) { f.rec.errGaps = lowerError }},
		{name: "get many", setup: func(f *replayFixture) { f.led.errGetMany = lowerError }},
		{name: "session names error", setup: func(f *replayFixture) { f.sess.errNames = lowerError }},
		{name: "raw since", setup: func(f *replayFixture) { f.tel.errRawSince = lowerError }},
		{name: "buckets", setup: func(f *replayFixture) { f.tel.errBuckets = lowerError }},
		{name: "daily", setup: func(f *replayFixture) { f.tel.errDaily = lowerError }},
		{name: "drops", setup: func(f *replayFixture) { f.tel.errDrops = lowerError }},
		{
			name: "missing event recorder name",
			setup: func(f *replayFixture) {
				delete(f.sess.names, 1)
			},
		},
		{
			name: "missing item owner name",
			setup: func(f *replayFixture) {
				item := f.led.items[1]
				item.Owner = 99
				f.led.items[1] = item
			},
		},
		{
			name: "missing wait waited session name",
			setup: func(f *replayFixture) {
				f.led.waits = []ledger.Wait{{ID: 1, Project: 1, Kind: ledger.WaitAnswer, WaitedSession: 98, StartedAt: replayTestNow.Add(-time.Hour), StartedBy: 1}}
			},
		},
		{
			name: "missing decision correction recorder name",
			setup: func(f *replayFixture) {
				f.led.decisions = []ledger.Decision{{
					ID: 77, Project: 1, Source: "user", Question: "Corrected?", Choice: "yes",
					By: 1, At: replayTestNow.Add(-time.Hour),
				}}
				f.led.corrections = []replayFakeCorrection{{
					ID: 1, Project: 1, DecisionID: 77, At: replayTestNow.Add(-30 * time.Minute),
					By: 98, Why: "corrected", Before: map[string]json.RawMessage{"question": json.RawMessage(`"Old?"`)},
				}}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := replayValidFixture(t)
			f.tel.rawSince = replayTestNow.Add(-12 * time.Hour)
			tc.setup(f)
			query := replayProjectQuery("example/app",
				"from", replayTestNow.Add(-48*time.Hour).Format(time.RFC3339),
				"to", replayTestNow.Format(time.RFC3339))
			rec := f.get(t, query)
			body := replayAssertProblem(t, rec, http.StatusInternalServerError, "urn:devflow:internal", "Internal Server Error")
			if _, ok := body["projects"]; ok {
				t.Errorf("internal error body has projects: %v", body["projects"])
			}
			if detail := replayString(t, body["detail"]); detail != "Internal service error; the ledger was not changed" {
				t.Errorf("detail = %q, want fixed internal detail", detail)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}
