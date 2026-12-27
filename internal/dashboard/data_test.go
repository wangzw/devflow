package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
)

var dataNow = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

type dataCall struct {
	method string
	tx     *gorm.DB
}

type dataCallLog struct {
	mu    sync.Mutex
	calls []dataCall
}

func (l *dataCallLog) add(method string, tx *gorm.DB) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, dataCall{method: method, tx: tx})
}

func (l *dataCallLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = nil
}

func (l *dataCallLog) snapshot() []dataCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]dataCall(nil), l.calls...)
}

func (l *dataCallLog) counts() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]int)
	for _, c := range l.calls {
		out[c.method]++
	}
	return out
}

func (l *dataCallLog) count(method string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, c := range l.calls {
		if c.method == method {
			n++
		}
	}
	return n
}

type dataFakeExternal struct {
	external.Service
	log       *dataCallLog
	projects  []external.Project
	errList   error
	errFind   error
	findNames []string
}

func (f *dataFakeExternal) List(tx *gorm.DB) ([]external.Project, error) {
	f.log.add("external.List", tx)
	if f.errList != nil {
		return nil, f.errList
	}
	return append([]external.Project(nil), f.projects...), nil
}

func (f *dataFakeExternal) Find(tx *gorm.DB, name string) (external.Project, error) {
	f.log.add("external.Find", tx)
	f.findNames = append(f.findNames, name)
	if f.errFind != nil {
		return external.Project{}, f.errFind
	}
	for _, p := range f.projects {
		if strings.EqualFold(p.Name, name) {
			return p, nil
		}
	}
	return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
}

type dataFakeSession struct {
	session.Service
	log      *dataCallLog
	sessions []session.Session
	errAll   error
}

func (f *dataFakeSession) All(tx *gorm.DB) ([]session.Session, error) {
	f.log.add("session.All", tx)
	if f.errAll != nil {
		return nil, f.errAll
	}
	return append([]session.Session(nil), f.sessions...), nil
}

type dataFakeNotify struct {
	notify.Service
	log           *dataCallLog
	readStates    []notify.ReadState
	shelved       []notify.ShelvedChange
	errReadStates error
	errShelved    error
}

func (f *dataFakeNotify) ReadStates(tx *gorm.DB) ([]notify.ReadState, error) {
	f.log.add("notify.ReadStates", tx)
	if f.errReadStates != nil {
		return nil, f.errReadStates
	}
	return append([]notify.ReadState(nil), f.readStates...), nil
}

func (f *dataFakeNotify) Shelved(tx *gorm.DB) ([]notify.ShelvedChange, error) {
	f.log.add("notify.Shelved", tx)
	if f.errShelved != nil {
		return nil, f.errShelved
	}
	return append([]notify.ShelvedChange(nil), f.shelved...), nil
}

type dataFakeReconcile struct {
	reconcile.Service
	log              *dataCallLog
	anomalies        []reconcile.Anomaly
	errCurrent       error
	currentProjects  [][]external.ProjectID
	currentItems     []*ledger.ItemID
	history          map[external.ProjectID][]reconcile.AnomalyRecord
	errHistory       error
	historyCalls     []dataHistoryCall
	qualities        map[external.ProjectID]reconcile.Quality
	qualityFn        func(external.ProjectID, time.Time) reconcile.Quality
	errQuality       error
	qualityCalls     []dataQualityCall
	fingerprints     map[external.ProjectID]string
	fingerprintFn    func([]external.ProjectID, time.Time) string
	errFingerprint   error
	fingerprintCalls []dataFingerprintCall
}

type dataHistoryCall struct {
	project external.ProjectID
	from    time.Time
	to      time.Time
}

func (f *dataFakeReconcile) History(tx *gorm.DB, project external.ProjectID, from, to time.Time) ([]reconcile.AnomalyRecord, error) {
	f.log.add("reconcile.History", tx)
	f.historyCalls = append(f.historyCalls, dataHistoryCall{project: project, from: from, to: to})
	if f.errHistory != nil {
		return nil, f.errHistory
	}
	return append([]reconcile.AnomalyRecord(nil), f.history[project]...), nil
}

const dataQualityCallsPerProject = 3

// dataAssertQualityCalls checks that every project got one ContentQuality call
// per window, from the thirty day start to the seven and one day starts.
func dataAssertQualityCalls(t *testing.T, calls []dataQualityCall, projects []external.ProjectID, now time.Time, loc *time.Location) {
	t.Helper()
	if len(calls) != len(projects)*dataQualityCallsPerProject {
		t.Fatalf("ContentQuality calls = %+v, want %d per project for %v", calls, dataQualityCallsPerProject, projects)
	}
	for i, project := range projects {
		for j, days := range []int{statsFullDays, statsWeekDays, statsDayDays} {
			call := calls[i*dataQualityCallsPerProject+j]
			since, _ := statsPeriod(now, loc, days)
			if call.project != project || !call.since.Equal(since) {
				t.Errorf("ContentQuality call %d = %+v, want project %d since %v", i*dataQualityCallsPerProject+j, call, project, since)
			}
		}
	}
}

type dataQualityCall struct {
	project external.ProjectID
	since   time.Time
}

type dataFingerprintCall struct {
	projects []external.ProjectID
	since    time.Time
}

func (f *dataFakeReconcile) Current(tx *gorm.DB, projects []external.ProjectID, item *ledger.ItemID) ([]reconcile.Anomaly, error) {
	f.log.add("reconcile.Current", tx)
	f.currentProjects = append(f.currentProjects, append([]external.ProjectID(nil), projects...))
	f.currentItems = append(f.currentItems, item)
	if f.errCurrent != nil {
		return nil, f.errCurrent
	}
	allowed := make(map[external.ProjectID]bool, len(projects))
	for _, id := range projects {
		allowed[id] = true
	}
	var out []reconcile.Anomaly
	for _, anomaly := range f.anomalies {
		if !allowed[anomaly.Project] {
			continue
		}
		if item != nil && (anomaly.Item == nil || *anomaly.Item != *item) {
			continue
		}
		out = append(out, anomaly)
	}
	return out, nil
}

func (f *dataFakeReconcile) ContentQuality(tx *gorm.DB, project external.ProjectID, since time.Time) (reconcile.Quality, error) {
	f.log.add("reconcile.ContentQuality", tx)
	f.qualityCalls = append(f.qualityCalls, dataQualityCall{project: project, since: since})
	if f.errQuality != nil {
		return reconcile.Quality{}, f.errQuality
	}
	if f.qualityFn != nil {
		return f.qualityFn(project, since), nil
	}
	return f.qualities[project], nil
}

func (f *dataFakeReconcile) ContentQualityFingerprint(tx *gorm.DB, projects []external.ProjectID, since time.Time) (string, error) {
	f.log.add("reconcile.ContentQualityFingerprint", tx)
	f.fingerprintCalls = append(f.fingerprintCalls, dataFingerprintCall{
		projects: append([]external.ProjectID(nil), projects...),
		since:    since,
	})
	if f.errFingerprint != nil {
		return "", f.errFingerprint
	}
	if f.fingerprintFn != nil {
		return f.fingerprintFn(projects, since), nil
	}
	var b strings.Builder
	for _, project := range projects {
		if version, ok := f.fingerprints[project]; ok {
			fmt.Fprintf(&b, "%d:%s;", project, version)
			continue
		}
		var quality reconcile.Quality
		if f.qualityFn != nil {
			quality = f.qualityFn(project, since)
		} else {
			quality = f.qualities[project]
		}
		fmt.Fprintf(&b, "%d:%d:%d:%d:%d;", project, quality.Required, quality.Missing, quality.Mismatched, quality.Corrected)
	}
	return b.String(), nil
}

type dataLinkTokenRow struct {
	link   ledger.LinkID
	day    telemetry.Day
	tokens telemetry.Tokens
}

type dataLinkTokensCall struct {
	links []ledger.LinkID
	from  telemetry.Day
	to    telemetry.Day
}

type dataSplitTokenRow struct {
	session    session.SessionID
	day        telemetry.Day
	attributed string
	tokens     telemetry.Tokens
}

type dataSplitTokensCall struct {
	sessions []session.SessionID
	from     telemetry.Day
	to       telemetry.Day
}

type dataFakeTelemetry struct {
	telemetry.Service
	log               *dataCallLog
	lastReceived      map[session.SessionID]time.Time
	errLastReceived   error
	lastReceivedCalls [][]session.SessionID
	linkTokens        []dataLinkTokenRow
	errLinkTokens     error
	linkTokensCalls   []dataLinkTokensCall
	splitTokens       []dataSplitTokenRow
	errSessionTokens  error
	splitTokensCalls  []dataSplitTokensCall
}

func (f *dataFakeTelemetry) LastReceived(tx *gorm.DB, sessions []session.SessionID) (map[session.SessionID]time.Time, error) {
	f.log.add("telemetry.LastReceived", tx)
	f.lastReceivedCalls = append(f.lastReceivedCalls, append([]session.SessionID(nil), sessions...))
	if f.errLastReceived != nil {
		return nil, f.errLastReceived
	}
	out := make(map[session.SessionID]time.Time, len(sessions))
	for _, id := range sessions {
		if at, ok := f.lastReceived[id]; ok {
			out[id] = at
		}
	}
	return out, nil
}

func dataAddTokens(a, b telemetry.Tokens) telemetry.Tokens {
	return telemetry.Tokens{
		Input:         a.Input + b.Input,
		Output:        a.Output + b.Output,
		CacheRead:     a.CacheRead + b.CacheRead,
		CacheCreation: a.CacheCreation + b.CacheCreation,
	}
}

func (f *dataFakeTelemetry) LinkTokensByDay(tx *gorm.DB, links []ledger.LinkID, from, to telemetry.Day) (map[telemetry.Day]telemetry.Tokens, error) {
	f.log.add("telemetry.LinkTokensByDay", tx)
	f.linkTokensCalls = append(f.linkTokensCalls, dataLinkTokensCall{
		links: append([]ledger.LinkID(nil), links...),
		from:  from,
		to:    to,
	})
	if f.errLinkTokens != nil {
		return nil, f.errLinkTokens
	}
	out := make(map[telemetry.Day]telemetry.Tokens)
	if from != "" && to != "" && from > to {
		return out, nil
	}
	wanted := make(map[ledger.LinkID]bool, len(links))
	for _, id := range links {
		wanted[id] = true
	}
	for _, row := range f.linkTokens {
		if !wanted[row.link] {
			continue
		}
		if from != "" && row.day < from {
			continue
		}
		if to != "" && row.day > to {
			continue
		}
		out[row.day] = dataAddTokens(out[row.day], row.tokens)
	}
	return out, nil
}

func (f *dataFakeTelemetry) SessionTokensByDay(tx *gorm.DB, sessions []session.SessionID, from, to telemetry.Day) (map[telemetry.Day]telemetry.AttributionTokens, error) {
	f.log.add("telemetry.SessionTokensByDay", tx)
	f.splitTokensCalls = append(f.splitTokensCalls, dataSplitTokensCall{
		sessions: append([]session.SessionID(nil), sessions...),
		from:     from,
		to:       to,
	})
	if f.errSessionTokens != nil {
		return nil, f.errSessionTokens
	}
	out := make(map[telemetry.Day]telemetry.AttributionTokens)
	if len(sessions) == 0 || (from != "" && to != "" && from > to) {
		return out, nil
	}
	wanted := make(map[session.SessionID]bool, len(sessions))
	for _, id := range sessions {
		wanted[id] = true
	}
	for _, row := range f.splitTokens {
		if !wanted[row.session] {
			continue
		}
		if from != "" && row.day < from {
			continue
		}
		if to != "" && row.day > to {
			continue
		}
		entry := out[row.day]
		switch row.attributed {
		case "overhead":
			entry.Overhead = dataAddTokens(entry.Overhead, row.tokens)
		case "link":
			entry.Attributed = dataAddTokens(entry.Attributed, row.tokens)
		case "unattributed":
			entry.Unattributed = dataAddTokens(entry.Unattributed, row.tokens)
		default:
			continue
		}
		out[row.day] = entry
	}
	return out, nil
}

type dataFakeEvent struct {
	project external.ProjectID
	record  ledger.EventRecord
}

type dataFakeMetric struct {
	project external.ProjectID
	metric  ledger.Metric
}

type dataEventsSinceCall struct {
	project external.ProjectID
	events  []ledger.Event
	since   time.Time
}

type dataUsualCall struct {
	project external.ProjectID
	kind    ledger.Kind
	from    ledger.Event
	to      []ledger.Event
}

type dataFakeLedger struct {
	ledger.Service
	log            *dataCallLog
	items          []ledger.Item
	summaries      map[ledger.ItemID]string
	events         []dataFakeEvent
	blocked        map[ledger.ItemID]*ledger.Blocking
	pendings       []ledger.Pending
	decisions      []ledger.Decision
	waits          []ledger.Wait
	metrics        []dataFakeMetric
	agentLinks     []ledger.AgentLink
	usual          map[dataUsualKey]dataUsualResult
	lastRecorded   map[session.SessionID]time.Time
	lastSeq        int64
	errList        error
	errGetMany     error
	errSummary     error
	errEvents      error
	errEventsMany  error
	errEventsFrom  error
	errBlockedMany error
	errPendings    error
	errDecisions   error
	errWaits       error
	errMetrics     error
	errAgentLinks  error
	errUsual       error
	errLastRecord  error
	errLastSeq     error

	listFilters       []ledger.Filter
	pendingFilters    []ledger.Filter
	decisionFilters   []ledger.Filter
	waitFilters       []ledger.WaitFilter
	metricFilters     []ledger.Filter
	agentLinkFilters  []ledger.LinkFilter
	eventCalls        []ledger.ItemID
	eventsManyCalls   [][]ledger.ItemID
	eventsSinceCalls  []dataEventsSinceCall
	usualCalls        []dataUsualCall
	summaryCalls      []ledger.ItemID
	blockedCalls      []ledger.ItemID
	blockedManyCalls  [][]ledger.ItemID
	getCalls          []ledger.ItemID
	getManyCalls      [][]ledger.ItemID
	lastRecordedCalls []session.SessionID
	lastSeqCalls      int
}

func (f *dataFakeLedger) List(tx *gorm.DB, filter ledger.Filter) ([]ledger.Item, error) {
	f.log.add("ledger.List", tx)
	f.listFilters = append(f.listFilters, filter)
	if f.errList != nil {
		return nil, f.errList
	}
	var out []ledger.Item
	for _, item := range f.items {
		if filter.Project != 0 && item.Project != filter.Project {
			continue
		}
		if len(filter.Kinds) > 0 && !dataHasKind(filter.Kinds, item.Kind) {
			continue
		}
		if filter.Parent != 0 && item.Parent != filter.Parent {
			continue
		}
		if filter.Ended != nil && item.Ended != *filter.Ended {
			continue
		}
		if !filter.EndedSince.IsZero() && (!item.Ended || item.EndedAt.Before(filter.EndedSince)) {
			continue
		}
		if !filter.EndedUntil.IsZero() && (!item.Ended || !item.EndedAt.Before(filter.EndedUntil)) {
			continue
		}
		if filter.Owner != 0 && item.Owner != filter.Owner {
			continue
		}
		if filter.Assignee != 0 && item.Assignee != filter.Assignee {
			continue
		}
		out = append(out, item)
	}
	return out, nil
}

func (f *dataFakeLedger) Get(tx *gorm.DB, id ledger.ItemID) (ledger.Item, error) {
	f.log.add("ledger.Get", tx)
	f.getCalls = append(f.getCalls, id)
	for _, item := range f.items {
		if item.ID == id {
			return item, nil
		}
	}
	return ledger.Item{}, apperr.New(apperr.NotFound, "item %d does not exist", id)
}

func (f *dataFakeLedger) GetMany(tx *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID]ledger.Item, error) {
	f.log.add("ledger.GetMany", tx)
	f.getManyCalls = append(f.getManyCalls, append([]ledger.ItemID(nil), ids...))
	if f.errGetMany != nil {
		return nil, f.errGetMany
	}
	out := make(map[ledger.ItemID]ledger.Item, len(ids))
	for _, id := range ids {
		if _, ok := out[id]; ok {
			continue
		}
		found := false
		for _, item := range f.items {
			if item.ID == id {
				out[id] = item
				found = true
				break
			}
		}
		if !found {
			return nil, apperr.New(apperr.NotFound, "item %d does not exist", id)
		}
	}
	return out, nil
}

func (f *dataFakeLedger) Summary(tx *gorm.DB, id ledger.ItemID) (string, error) {
	f.log.add("ledger.Summary", tx)
	f.summaryCalls = append(f.summaryCalls, id)
	if f.errSummary != nil {
		return "", f.errSummary
	}
	return f.summaries[id], nil
}

func (f *dataFakeLedger) Events(tx *gorm.DB, id ledger.ItemID) ([]ledger.EventRecord, error) {
	f.log.add("ledger.Events", tx)
	f.eventCalls = append(f.eventCalls, id)
	if f.errEvents != nil {
		return nil, f.errEvents
	}
	var out []ledger.EventRecord
	for _, event := range f.events {
		if event.record.Item == id {
			out = append(out, event.record)
		}
	}
	return out, nil
}

func (f *dataFakeLedger) EventsMany(tx *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID][]ledger.EventRecord, error) {
	f.log.add("ledger.EventsMany", tx)
	f.eventsManyCalls = append(f.eventsManyCalls, append([]ledger.ItemID(nil), ids...))
	if f.errEventsMany != nil {
		return nil, f.errEventsMany
	}
	out := make(map[ledger.ItemID][]ledger.EventRecord, len(ids))
	for _, id := range ids {
		if _, ok := out[id]; ok {
			continue
		}
		found := false
		for _, item := range f.items {
			if item.ID == id {
				found = true
				break
			}
		}
		if !found {
			return nil, apperr.New(apperr.NotFound, "item %d does not exist", id)
		}
		out[id] = []ledger.EventRecord{}
	}
	for _, event := range f.events {
		if _, ok := out[event.record.Item]; !ok {
			continue
		}
		out[event.record.Item] = append(out[event.record.Item], event.record)
	}
	return out, nil
}

func (f *dataFakeLedger) EventsSince(tx *gorm.DB, project external.ProjectID, events []ledger.Event, since time.Time) ([]ledger.EventRecord, error) {
	f.log.add("ledger.EventsSince", tx)
	f.eventsSinceCalls = append(f.eventsSinceCalls, dataEventsSinceCall{
		project: project,
		events:  append([]ledger.Event(nil), events...),
		since:   since,
	})
	if f.errEventsFrom != nil {
		return nil, f.errEventsFrom
	}
	var out []ledger.EventRecord
	for _, event := range f.events {
		if event.project != project {
			continue
		}
		matched := len(events) == 0
		for _, want := range events {
			if event.record.Event == want {
				matched = true
				break
			}
		}
		if !matched || event.record.At.Before(since) {
			continue
		}
		out = append(out, event.record)
	}
	return out, nil
}

func (f *dataFakeLedger) Blocked(tx *gorm.DB, id ledger.ItemID) (*ledger.Blocking, error) {
	f.log.add("ledger.Blocked", tx)
	f.blockedCalls = append(f.blockedCalls, id)
	return f.blocked[id], nil
}

func (f *dataFakeLedger) BlockedMany(tx *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID]*ledger.Blocking, error) {
	f.log.add("ledger.BlockedMany", tx)
	f.blockedManyCalls = append(f.blockedManyCalls, append([]ledger.ItemID(nil), ids...))
	if f.errBlockedMany != nil {
		return nil, f.errBlockedMany
	}
	out := make(map[ledger.ItemID]*ledger.Blocking, len(ids))
	for _, id := range ids {
		if _, ok := out[id]; ok {
			continue
		}
		found := false
		for _, item := range f.items {
			if item.ID == id {
				found = true
				break
			}
		}
		if !found {
			return nil, apperr.New(apperr.NotFound, "item %d does not exist", id)
		}
		out[id] = f.blocked[id]
	}
	return out, nil
}

func (f *dataFakeLedger) Pendings(tx *gorm.DB, filter ledger.Filter) ([]ledger.Pending, error) {
	f.log.add("ledger.Pendings", tx)
	f.pendingFilters = append(f.pendingFilters, filter)
	if f.errPendings != nil {
		return nil, f.errPendings
	}
	var out []ledger.Pending
	for _, pending := range f.pendings {
		if filter.Project != 0 && pending.Project != filter.Project {
			continue
		}
		if filter.Item != 0 && pending.Item != filter.Item {
			continue
		}
		if filter.Pending != 0 && pending.ID != filter.Pending {
			continue
		}
		if filter.Unresolved && (pending.Resolution != "" || !pending.ResolvedAt.IsZero()) {
			continue
		}
		if !filter.Since.IsZero() && pending.RaisedAt.Before(filter.Since) {
			continue
		}
		out = append(out, pending)
	}
	return out, nil
}

func (f *dataFakeLedger) Decisions(tx *gorm.DB, filter ledger.Filter) ([]ledger.Decision, error) {
	f.log.add("ledger.Decisions", tx)
	f.decisionFilters = append(f.decisionFilters, filter)
	if f.errDecisions != nil {
		return nil, f.errDecisions
	}
	var out []ledger.Decision
	for _, decision := range f.decisions {
		if filter.Project != 0 && decision.Project != filter.Project {
			continue
		}
		if filter.Item != 0 && decision.Item != filter.Item {
			continue
		}
		if !filter.Since.IsZero() && decision.At.Before(filter.Since) {
			continue
		}
		out = append(out, decision)
	}
	return out, nil
}

func (f *dataFakeLedger) Waits(tx *gorm.DB, filter ledger.WaitFilter) ([]ledger.Wait, error) {
	f.log.add("ledger.Waits", tx)
	f.waitFilters = append(f.waitFilters, filter)
	if f.errWaits != nil {
		return nil, f.errWaits
	}
	var out []ledger.Wait
	for _, wait := range f.waits {
		if filter.Project != 0 && wait.Project != filter.Project {
			continue
		}
		if filter.Item != 0 && wait.Item != filter.Item {
			continue
		}
		if filter.Kind != "" && wait.Kind != filter.Kind {
			continue
		}
		if filter.StartedBy != 0 && wait.StartedBy != filter.StartedBy {
			continue
		}
		if filter.Open != nil && wait.EndedAt.IsZero() != *filter.Open {
			continue
		}
		out = append(out, wait)
	}
	return out, nil
}

func (f *dataFakeLedger) Metrics(tx *gorm.DB, filter ledger.Filter) ([]ledger.Metric, error) {
	f.log.add("ledger.Metrics", tx)
	f.metricFilters = append(f.metricFilters, filter)
	if f.errMetrics != nil {
		return nil, f.errMetrics
	}
	var out []ledger.Metric
	for _, entry := range f.metrics {
		metric := entry.metric
		if filter.Project != 0 && entry.project != filter.Project {
			continue
		}
		if len(filter.Kinds) > 0 && !dataHasKind(filter.Kinds, metric.Kind) {
			continue
		}
		if filter.Item != 0 && metric.Item != filter.Item {
			continue
		}
		if len(filter.Items) > 0 && !dataHasItem(filter.Items, metric.Item) {
			continue
		}
		if !filter.Since.IsZero() && metric.At.Before(filter.Since) {
			continue
		}
		if filter.MetricName != "" {
			if strings.HasSuffix(filter.MetricName, "..") {
				if !strings.HasPrefix(metric.Name, filter.MetricName) {
					continue
				}
			} else if metric.Name != filter.MetricName {
				continue
			}
		}
		out = append(out, metric)
	}
	return out, nil
}

func (f *dataFakeLedger) AgentLinks(tx *gorm.DB, filter ledger.LinkFilter) ([]ledger.AgentLink, error) {
	f.log.add("ledger.AgentLinks", tx)
	f.agentLinkFilters = append(f.agentLinkFilters, filter)
	if f.errAgentLinks != nil {
		return nil, f.errAgentLinks
	}
	var out []ledger.AgentLink
	for _, link := range f.agentLinks {
		if filter.Project != 0 && link.Project != filter.Project {
			continue
		}
		if len(filter.Items) > 0 && !dataHasItem(filter.Items, link.Item) {
			continue
		}
		if filter.Kind != "" && link.Kind != filter.Kind {
			continue
		}
		if filter.Ref != "" && link.Ref != filter.Ref {
			continue
		}
		if filter.ID != 0 && link.ID != filter.ID {
			continue
		}
		if filter.Active && !link.RemovedAt.IsZero() {
			continue
		}
		out = append(out, link)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func dataHasItem(items []ledger.ItemID, id ledger.ItemID) bool {
	for _, item := range items {
		if item == id {
			return true
		}
	}
	return false
}

func (f *dataFakeLedger) Usual(tx *gorm.DB, project external.ProjectID, kind ledger.Kind, from ledger.Event, to []ledger.Event) (time.Duration, int, error) {
	f.log.add("ledger.Usual", tx)
	f.usualCalls = append(f.usualCalls, dataUsualCall{
		project: project,
		kind:    kind,
		from:    from,
		to:      append([]ledger.Event(nil), to...),
	})
	if f.errUsual != nil {
		return 0, 0, f.errUsual
	}
	result := f.usual[dataUsualKey{project: project, kind: kind, from: from}]
	return result.median, result.count, nil
}

func (f *dataFakeLedger) UsualCI(tx *gorm.DB, project external.ProjectID) (time.Duration, int, error) {
	f.log.add("ledger.UsualCI", tx)
	var values []float64
	for _, entry := range f.metrics {
		if entry.project == project && entry.metric.Name == "target-ci" {
			values = append(values, entry.metric.Value)
		}
	}
	if len(values) == 0 {
		return 0, 0, nil
	}
	sort.Float64s(values)
	mid := len(values) / 2
	median := values[mid]
	if len(values)%2 == 0 {
		median = (values[mid-1] + values[mid]) / 2
	}
	return time.Duration(math.Round(median * float64(time.Second))), len(values), nil
}

func (f *dataFakeLedger) LastRecorded(tx *gorm.DB, id session.SessionID) (time.Time, error) {
	f.log.add("ledger.LastRecorded", tx)
	f.lastRecordedCalls = append(f.lastRecordedCalls, id)
	if f.errLastRecord != nil {
		return time.Time{}, f.errLastRecord
	}
	return f.lastRecorded[id], nil
}

func (f *dataFakeLedger) LastSeq(tx *gorm.DB) (int64, error) {
	f.log.add("ledger.LastSeq", tx)
	f.lastSeqCalls++
	if f.errLastSeq != nil {
		return 0, f.errLastSeq
	}
	return f.lastSeq, nil
}

func dataHasKind(kinds []ledger.Kind, kind ledger.Kind) bool {
	for _, k := range kinds {
		if k == kind {
			return true
		}
	}
	return false
}

type dataCheckEntry struct {
	project external.ProjectID
	check   train.CheckDuration
}

type dataCheckCall struct {
	project external.ProjectID
	since   time.Time
}

// dataFakeChecks stands in for train.CheckDurationReader.
type dataFakeChecks struct {
	log     *dataCallLog
	entries []dataCheckEntry
	err     error
	calls   []dataCheckCall
}

func (f *dataFakeChecks) CheckDurations(tx *gorm.DB, project external.ProjectID, since time.Time) ([]train.CheckDuration, error) {
	f.log.add("train.CheckDurations", tx)
	f.calls = append(f.calls, dataCheckCall{project: project, since: since})
	if f.err != nil {
		return nil, f.err
	}
	var out []train.CheckDuration
	for _, entry := range f.entries {
		if entry.project == project && !entry.check.Ended.Before(since) {
			out = append(out, entry.check)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Ended.Equal(out[j].Ended) {
			return out[i].Ended.Before(out[j].Ended)
		}
		return out[i].Segment < out[j].Segment
	})
	return out, nil
}

func (f *dataFakeChecks) add(project external.ProjectID, seconds int, ended time.Time) {
	f.entries = append(f.entries, dataCheckEntry{project: project, check: statsCheck(seconds, ended)})
}

// useChecks installs a fake merge segment check duration reader.
func (f *dataFixture) useChecks() *dataFakeChecks {
	checks := &dataFakeChecks{log: f.log}
	f.reader.checks = checks
	return checks
}

type dataFixture struct {
	db     *gorm.DB
	ext    *dataFakeExternal
	sess   *dataFakeSession
	led    *dataFakeLedger
	rec    *dataFakeReconcile
	tel    *dataFakeTelemetry
	notif  *dataFakeNotify
	log    *dataCallLog
	reader *reader
	now    time.Time
	lastTx *gorm.DB
}

func dataNewFixture(t *testing.T, projects []external.Project) *dataFixture {
	t.Helper()
	db := dbtest.Open(t)
	log := &dataCallLog{}
	ext := &dataFakeExternal{log: log, projects: projects}
	sess := &dataFakeSession{log: log}
	led := &dataFakeLedger{log: log}
	rec := &dataFakeReconcile{log: log}
	tel := &dataFakeTelemetry{log: log}
	notif := &dataFakeNotify{log: log}
	r := &reader{
		external:  ext,
		session:   sess,
		ledger:    led,
		reconcile: rec,
		telemetry: tel,
		notify:    notif,
		loc:       time.Local,
	}
	return &dataFixture{
		db:     db,
		ext:    ext,
		sess:   sess,
		led:    led,
		rec:    rec,
		tel:    tel,
		notif:  notif,
		log:    log,
		reader: r,
		now:    dataNow,
	}
}

func (f *dataFixture) tryRead(t *testing.T, project string) (response, error) {
	t.Helper()
	now := testclock.New(f.now).Now()
	var resp response
	var readErr error
	var txUsed *gorm.DB
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		txUsed = tx
		resp, readErr = f.reader.read(tx, project, now)
		return readErr
	})
	f.lastTx = txUsed
	if err != nil {
		return response{}, err
	}
	return resp, nil
}

func (f *dataFixture) readOK(t *testing.T, project string) response {
	t.Helper()
	f.log.reset()
	resp, err := f.tryRead(t, project)
	if err != nil {
		t.Fatalf("read(%q): %v", project, err)
	}
	dataAssertCallsUseTx(t, f)
	return resp
}

func dataAssertCallsUseTx(t *testing.T, f *dataFixture) {
	t.Helper()
	calls := f.log.snapshot()
	if len(calls) == 0 {
		t.Fatal("no fake calls recorded")
	}
	if f.lastTx == nil {
		t.Fatal("read did not run inside a transaction")
	}
	for _, call := range calls {
		if call.tx != f.lastTx {
			t.Errorf("%s used tx %p, want %p", call.method, call.tx, f.lastTx)
		}
	}
}

func dataFindTask(t *testing.T, view activeView, id ledger.ItemID) taskEntry {
	t.Helper()
	for _, task := range view.Tasks {
		if task.Item.ID == id {
			return task
		}
	}
	t.Fatalf("task %d not in active.tasks", id)
	return taskEntry{}
}

func dataFindUnit(t *testing.T, view activeView, id ledger.ItemID) unitEntry {
	t.Helper()
	for _, unit := range view.Units {
		if unit.Item.ID == id {
			return unit
		}
	}
	for _, task := range view.Tasks {
		for _, unit := range task.Units {
			if unit.Item.ID == id {
				return unit
			}
		}
	}
	t.Fatalf("unit %d not in active", id)
	return unitEntry{}
}

func dataSortedIDs(ids []ledger.ItemID) []ledger.ItemID {
	out := append([]ledger.ItemID(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func dataRequestedIDs(calls [][]ledger.ItemID) []ledger.ItemID {
	var out []ledger.ItemID
	for _, call := range calls {
		out = append(out, call...)
	}
	return out
}

func dataUnitIDs(entries wireSlice[unitEntry]) []ledger.ItemID {
	out := make([]ledger.ItemID, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Item.ID)
	}
	return out
}

func dataTaskIDs(entries wireSlice[taskEntry]) []ledger.ItemID {
	out := make([]ledger.ItemID, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Item.ID)
	}
	return out
}

func dataFindTaskUnit(t *testing.T, task taskEntry, id ledger.ItemID) unitEntry {
	t.Helper()
	for _, unit := range task.AllUnits {
		if unit.Item.ID == id {
			return unit
		}
	}
	t.Fatalf("unit %d not in task %d all_units", id, task.Item.ID)
	return unitEntry{}
}

func dataProjectItemIDs(entries wireSlice[projectItemView]) []ledger.ItemID {
	out := make([]ledger.ItemID, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Item.ID)
	}
	return out
}

func dataFindSession(t *testing.T, entries wireSlice[sessionEntry], name string) sessionEntry {
	t.Helper()
	for _, entry := range entries {
		if entry.Name == name {
			return entry
		}
	}
	t.Fatalf("session %q not listed", name)
	return sessionEntry{}
}

func dataAssertTime(t *testing.T, name string, got, want time.Time) {
	t.Helper()
	local := clock.Local(want)
	if !got.Equal(local) {
		t.Errorf("%s = %v, want %v", name, got, local)
	}
	if got.Location() != time.Local {
		t.Errorf("%s location = %v, want time.Local (%v)", name, got.Location(), time.Local)
	}
}

func dataAssertPtrTime(t *testing.T, name string, got *time.Time, want time.Time) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, want %v", name, clock.Local(want))
		return
	}
	dataAssertTime(t, name, *got, want)
}

func dataAssertPtrString(t *testing.T, name string, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, want %q", name, want)
		return
	}
	if *got != want {
		t.Errorf("%s = %q, want %q", name, *got, want)
	}
}

func dataAssertPtrInt64(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, want %d", name, want)
		return
	}
	if *got != want {
		t.Errorf("%s = %d, want %d", name, *got, want)
	}
}

func dataAssertBlocked(t *testing.T, name string, got wireSlice[blockedEntry], want []blockedEntry) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if len(got) != len(want) {
		t.Errorf("%s = %#v, want %#v", name, []blockedEntry(got), want)
		return
	}
	for i := range want {
		if got[i].Kind != want[i].Kind || got[i].Text != want[i].Text {
			t.Errorf("%s[%d] = %#v, want kind=%q text=%q", name, i, got[i], want[i].Kind, want[i].Text)
			continue
		}
		if !reflect.DeepEqual(got[i].Until, want[i].Until) {
			t.Errorf("%s[%d].Until = %v, want %v", name, i, dataEventString(got[i].Until), dataEventString(want[i].Until))
		}
		if want[i].Item != nil {
			if got[i].Item == nil {
				t.Errorf("%s[%d].Item = nil, want %+v", name, i, *want[i].Item)
				continue
			}
			dataAssertItem(t, name+" item", *got[i].Item, *want[i].Item)
		} else if want[i].Kind == blockedKindPending && got[i].Item != nil {
			t.Errorf("%s[%d].Item = %+v, want nil for pending", name, i, got[i].Item)
		}
	}
}

func dataEventPtr(event ledger.Event) *ledger.Event {
	return &event
}

func dataEventString(event *ledger.Event) string {
	if event == nil {
		return "null"
	}
	return string(*event)
}

func dataAssertStrings(t *testing.T, name string, got wireSlice[string], want []string) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual([]string(got), want) {
		t.Errorf("%s = %#v, want %#v", name, []string(got), want)
	}
}

func dataAssertItem(t *testing.T, name string, got itemView, want itemView) {
	t.Helper()
	if got.ID != want.ID || got.Kind != want.Kind || got.Title != want.Title || got.Status != want.Status {
		t.Errorf("%s = %+v, want %+v", name, got, want)
	}
	switch {
	case want.Issue == nil && got.Issue != nil:
		t.Errorf("%s.Issue = %q, want nil", name, *got.Issue)
	case want.Issue != nil && got.Issue == nil:
		t.Errorf("%s.Issue = nil, want %q", name, *want.Issue)
	case want.Issue != nil && *got.Issue != *want.Issue:
		t.Errorf("%s.Issue = %q, want %q", name, *got.Issue, *want.Issue)
	}
}

func dataAssertFilterProjects(t *testing.T, name string, projects []external.ProjectID) {
	t.Helper()
	for i, id := range projects {
		if id == 0 {
			t.Errorf("%s[%d] has zero project", name, i)
		}
	}
}

// TestDataWalkthrough checks the walkthrough scenario across the waiting,
// active, and anomaly sections.
func TestDataWalkthrough(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-2 * time.Hour)},
		{ID: 2, Name: "engineer-1", RegisteredAt: dataNow.Add(-2 * time.Hour)},
		{ID: 3, Name: "engineer-2", RegisteredAt: dataNow.Add(-2 * time.Hour)},
	}
	f.tel.lastReceived = map[session.SessionID]time.Time{
		1: dataNow.Add(-time.Hour),
		2: dataNow.Add(-time.Hour),
		3: dataNow.Add(-time.Hour),
	}
	f.led.items = []ledger.Item{
		{
			ID: 9, Project: app.ID, Kind: ledger.KindTask, Title: "Deliver the Dashboard web page", Issue: 9,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-4 * time.Hour),
		},
		{
			ID: 11, Parent: 9, Project: app.ID, Kind: ledger.KindUnit, Title: "Completed unit", Issue: 11,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-24 * time.Hour), Ended: true, EndedAt: dataNow.Add(-24 * time.Hour),
		},
		{
			ID: 13, Parent: 9, Project: app.ID, Kind: ledger.KindUnit, Title: "Completed unit two", Issue: 13,
			Owner: 1, Assignee: 3, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-20 * time.Hour), Ended: true, EndedAt: dataNow.Add(-20 * time.Hour),
		},
		{
			ID: 12, Parent: 9, Project: app.ID, Kind: ledger.KindUnit, Title: "Embed web files", Issue: 12,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventBoarded,
			StatusAt: dataNow.Add(-40 * time.Minute),
		},
		{
			ID: 17, Parent: 9, Project: app.ID, Kind: ledger.KindUnit, Title: "Statistics trend chart", Issue: 17,
			Owner: 1, Assignee: 3, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-80 * time.Minute),
		},
		{
			ID: 18, Parent: 9, Project: app.ID, Kind: ledger.KindUnit, Title: "Web end-to-end tests", Issue: 18,
			Owner: 1, Assignee: 3, Dispatched: true, Status: ledger.EventDispatched,
			StatusAt: dataNow.Add(-30 * time.Minute),
		},
		{
			ID: 19, Parent: 9, Project: app.ID, Kind: ledger.KindUnit, Title: "Verify deployment in the test environment", Issue: 19,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventDispatched,
			StatusAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 21, Project: app.ID, Kind: ledger.KindUnit, Title: "Complete end-to-end tests", Issue: 21,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-2 * time.Hour),
		},
	}
	f.led.summaries = map[ledger.ItemID]string{9: "6 units, 2 landed"}
	f.led.blocked = map[ledger.ItemID]*ledger.Blocking{
		18: {
			Step: ledger.StepStart,
			Dependencies: []ledger.Dependency{{
				On: 17, Until: ledger.EventLanded, Blocks: ledger.StepStart,
			}},
		},
	}
	f.led.pendings = []ledger.Pending{{
		ID: 1, Project: app.ID, Item: 19, Kind: ledger.PendingDecision,
		Question: "Deploy to the test environment?", Context: "Checks before deployment",
		Options: []string{"Deploy to the test environment", "Check locally only"}, Recommendation: "Deploy to the test environment",
		RaisedBy: 1, RaisedAt: dataNow.Add(-3 * time.Hour),
	}}
	f.led.usual = map[dataUsualKey]dataUsualResult{
		{project: app.ID, kind: ledger.KindUnit, from: ledger.EventBoarded}: {median: 45 * time.Minute, count: 7},
		{project: app.ID, kind: ledger.KindUnit, from: ledger.EventStarted}: {median: time.Hour, count: 3},
	}
	f.rec.anomalies = []reconcile.Anomaly{{
		ID: 1, Project: app.ID, Kind: reconcile.KindIssueUnrecorded,
		Text: "issue example/app#57 (Add CSV export) is open and has no recorded item", Since: dataNow.Add(-time.Hour),
		Recipients: []session.SessionID{1},
	}}

	resp := f.readOK(t, "example/app")
	dataAssertTime(t, "now", resp.Now, dataNow)
	dataAssertStrings(t, "projects", resp.Projects, []string{"example/app"})
	if len(resp.Waiting) != 1 {
		t.Fatalf("waiting len = %d, want 1", len(resp.Waiting))
	}
	waiting := resp.Waiting[0]
	if waiting.Project != "example/app" || waiting.ID != 1 || waiting.Kind != ledger.PendingDecision {
		t.Errorf("waiting = %+v", waiting)
	}
	if waiting.Question != "Deploy to the test environment?" || waiting.Context != "Checks before deployment" ||
		waiting.Recommendation != "Deploy to the test environment" || waiting.RaisedBy != "architect" {
		t.Errorf("waiting fields = %+v", waiting)
	}
	dataAssertStrings(t, "waiting options", waiting.Options, []string{"Deploy to the test environment", "Check locally only"})
	dataAssertTime(t, "waiting raised_at", waiting.RaisedAt, dataNow.Add(-3*time.Hour))
	if waiting.Item == nil {
		t.Fatal("waiting item = nil")
	}
	dataAssertItem(t, "waiting item", *waiting.Item, itemView{
		ID: 19, Kind: ledger.KindUnit, Title: "Verify deployment in the test environment", Issue: dataStrPtr("example/app#19"), Status: "Dispatched",
	})

	if len(resp.Active.Tasks) != 1 {
		t.Fatalf("active.tasks len = %d, want 1", len(resp.Active.Tasks))
	}
	task := resp.Active.Tasks[0]
	if task.Project != "example/app" || task.Summary != "6 units, 2 landed" {
		t.Errorf("task = %+v", task)
	}
	dataAssertPtrString(t, "task owner", task.Owner, "architect")
	dataAssertItem(t, "task item", task.Item, itemView{
		ID: 9, Kind: ledger.KindTask, Title: "Deliver the Dashboard web page", Issue: dataStrPtr("example/app#9"), Status: "Created",
	})
	if got := dataUnitIDs(task.Units); !reflect.DeepEqual(got, []ledger.ItemID{12, 17, 18, 19}) {
		t.Errorf("task units = %v, want [12 17 18 19]", got)
	}
	if task.TotalUnits != 6 || task.LandedUnits != 2 {
		t.Errorf("task totals = %d/%d, want 2 landed of 6", task.LandedUnits, task.TotalUnits)
	}
	if got := dataUnitIDs(task.AllUnits); !reflect.DeepEqual(got, []ledger.ItemID{11, 12, 13, 17, 18, 19}) {
		t.Errorf("task all_units = %v, want [11 12 13 17 18 19]", got)
	}
	allUnit11 := dataFindTaskUnit(t, task, 11)
	if allUnit11.Item.Status != "Landed" || allUnit11.Project != "example/app" {
		t.Errorf("all unit 11 = %+v", allUnit11)
	}
	dataAssertPtrString(t, "all unit 11 session", allUnit11.Session, "engineer-1")
	if allUnit11.SessionRole != sessionRoleAssignee || allUnit11.UsualCount != 0 || allUnit11.UsualSeconds != nil {
		t.Errorf("all unit 11 fields = %+v", allUnit11)
	}
	dataAssertTime(t, "all unit 11 status_at", allUnit11.StatusAt, dataNow.Add(-24*time.Hour))
	dataAssertBlocked(t, "all unit 11 blocked", allUnit11.Blocked, nil)
	if len(allUnit11.Waits) != 0 {
		t.Errorf("all unit 11 waits = %+v, want empty", allUnit11.Waits)
	}
	allUnit13 := dataFindTaskUnit(t, task, 13)
	dataAssertPtrString(t, "all unit 13 session", allUnit13.Session, "engineer-2")
	dataAssertTime(t, "all unit 13 status_at", allUnit13.StatusAt, dataNow.Add(-20*time.Hour))
	if len(allUnit13.Blocked) != 0 || len(allUnit13.Waits) != 0 {
		t.Errorf("all unit 13 blocked/waits = %+v / %+v, want empty", allUnit13.Blocked, allUnit13.Waits)
	}

	unit12 := dataFindUnit(t, resp.Active, 12)
	if unit12.Project != "example/app" || unit12.SessionRole != sessionRoleAssignee {
		t.Errorf("unit12 = %+v", unit12)
	}
	dataAssertItem(t, "unit12 item", unit12.Item, itemView{
		ID: 12, Kind: ledger.KindUnit, Title: "Embed web files", Issue: dataStrPtr("example/app#12"), Status: "Boarded",
	})
	dataAssertPtrString(t, "unit12 session", unit12.Session, "engineer-1")
	dataAssertTime(t, "unit12 status_at", unit12.StatusAt, dataNow.Add(-40*time.Minute))
	dataAssertPtrInt64(t, "unit12 usual_seconds", unit12.UsualSeconds, 2700)
	if unit12.UsualCount != 7 {
		t.Errorf("unit12 usual_count = %d, want 7", unit12.UsualCount)
	}
	dataAssertBlocked(t, "unit12 blocked", unit12.Blocked, nil)

	unit17 := dataFindUnit(t, resp.Active, 17)
	dataAssertItem(t, "unit17 item", unit17.Item, itemView{
		ID: 17, Kind: ledger.KindUnit, Title: "Statistics trend chart", Issue: dataStrPtr("example/app#17"), Status: "In progress",
	})
	dataAssertPtrString(t, "unit17 session", unit17.Session, "engineer-2")
	dataAssertTime(t, "unit17 status_at", unit17.StatusAt, dataNow.Add(-80*time.Minute))
	if unit17.UsualSeconds != nil || unit17.UsualCount != 3 {
		t.Errorf("unit17 usual = %v/%d, want nil/3", unit17.UsualSeconds, unit17.UsualCount)
	}

	unit18 := dataFindUnit(t, resp.Active, 18)
	dataAssertItem(t, "unit18 item", unit18.Item, itemView{
		ID: 18, Kind: ledger.KindUnit, Title: "Web end-to-end tests", Issue: dataStrPtr("example/app#18"), Status: "Dispatched",
	})
	dataAssertPtrString(t, "unit18 session", unit18.Session, "engineer-2")
	dataAssertBlocked(t, "unit18 blocked", unit18.Blocked, []blockedEntry{
		{Kind: blockedKindDependency, Text: "waiting for Unit 17 to land", Until: dataEventPtr(ledger.EventLanded), Item: &itemView{
			ID: 17, Kind: ledger.KindUnit, Title: "Statistics trend chart", Issue: dataStrPtr("example/app#17"), Status: "In progress",
		}},
	})

	unit19 := dataFindUnit(t, resp.Active, 19)
	dataAssertItem(t, "unit19 item", unit19.Item, itemView{
		ID: 19, Kind: ledger.KindUnit, Title: "Verify deployment in the test environment", Issue: dataStrPtr("example/app#19"), Status: "Dispatched",
	})
	dataAssertPtrString(t, "unit19 session", unit19.Session, "engineer-1")
	dataAssertBlocked(t, "unit19 blocked", unit19.Blocked, []blockedEntry{
		{Kind: blockedKindPending, Text: "Waiting for a decision: Deploy to the test environment?"},
	})

	if len(resp.Active.Units) != 1 || resp.Active.Units[0].Item.ID != 21 {
		t.Fatalf("active.units = %+v, want unit 21", resp.Active.Units)
	}
	unit21 := resp.Active.Units[0]
	if unit21.Project != "example/app" || unit21.SessionRole != sessionRoleAssignee || unit21.UsualSeconds != nil || unit21.UsualCount != 3 {
		t.Errorf("unit21 = %+v", unit21)
	}
	dataAssertItem(t, "unit21 item", unit21.Item, itemView{
		ID: 21, Kind: ledger.KindUnit, Title: "Complete end-to-end tests", Issue: dataStrPtr("example/app#21"), Status: "In progress",
	})
	dataAssertPtrString(t, "unit21 session", unit21.Session, "engineer-1")
	dataAssertTime(t, "unit21 status_at", unit21.StatusAt, dataNow.Add(-2*time.Hour))
	dataAssertBlocked(t, "unit21 blocked", unit21.Blocked, nil)

	if len(resp.Anomalies) != 1 {
		t.Fatalf("anomalies len = %d, want 1", len(resp.Anomalies))
	}
	anomaly := resp.Anomalies[0]
	if anomaly.Project != "example/app" || anomaly.ID != 1 || anomaly.Kind != reconcile.KindIssueUnrecorded ||
		anomaly.Item != nil || anomaly.Text != "issue example/app#57 (Add CSV export) is open and has no recorded item" {
		t.Errorf("anomaly = %+v", anomaly)
	}
	dataAssertTime(t, "anomaly since", anomaly.Since, dataNow.Add(-time.Hour))
	dataAssertStrings(t, "anomaly recipients", anomaly.Recipients, []string{"architect"})

	if got := dataUnitIDs(resp.Active.Units); !reflect.DeepEqual(got, []ledger.ItemID{21}) {
		t.Errorf("active.units IDs = %v, want [21]", got)
	}
	if len(resp.Finished) != 2 || resp.Finished[0].Item.ID != 13 || resp.Finished[1].Item.ID != 11 {
		t.Errorf("finished = %+v, want [13 11]", resp.Finished)
	}
	if len(resp.Stats) != 1 || resp.Stats[0].Project != "example/app" {
		t.Errorf("stats = %+v", resp.Stats)
	}
	if got := dataSessionNames(resp.Sessions); !reflect.DeepEqual(got, []string{"architect", "engineer-1", "engineer-2"}) {
		t.Errorf("session names = %v", got)
	}
}

func dataStrPtr(v string) *string { return &v }

func dataSessionNames(entries wireSlice[sessionEntry]) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Name)
	}
	return out
}

func newScopeFixture(t *testing.T) *dataFixture {
	t.Helper()
	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{other, app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer-a", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 3, Name: "engineer-b", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	f.led.items = []ledger.Item{
		{
			ID: 101, Project: app.ID, Kind: ledger.KindUnit, Title: "app unit", Issue: 101,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventReturned,
			StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 201, Project: other.ID, Kind: ledger.KindUnit, Title: "other unit", Issue: 201,
			Owner: 1, Assignee: 3, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 102, Project: app.ID, Kind: ledger.KindUnit, Title: "app landed", Issue: 102,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-24 * time.Hour), Ended: true, EndedAt: dataNow.Add(-24 * time.Hour),
		},
		{
			ID: 202, Project: other.ID, Kind: ledger.KindUnit, Title: "other landed", Issue: 202,
			Owner: 1, Assignee: 3, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-48 * time.Hour), Ended: true, EndedAt: dataNow.Add(-48 * time.Hour),
		},
	}
	f.led.items = append(f.led.items,
		ledger.Item{
			ID: 100, Project: app.ID, Kind: ledger.KindTask, Title: "app task", Issue: 100,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-2 * time.Hour),
		},
		ledger.Item{
			ID: 200, Project: other.ID, Kind: ledger.KindTask, Title: "other task", Issue: 200,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-2 * time.Hour),
		},
	)
	f.led.pendings = []ledger.Pending{
		{
			ID: 1, Project: app.ID, Item: 101, Kind: ledger.PendingDecision,
			Question: "app question", RaisedBy: 1, RaisedAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 2, Project: other.ID, Item: 201, Kind: ledger.PendingBlocker,
			Question: "other blocker", RaisedBy: 1, RaisedAt: dataNow.Add(-time.Hour),
		},
	}
	item101 := ledger.ItemID(101)
	f.rec.anomalies = []reconcile.Anomaly{
		{
			ID: 10, Project: app.ID, Kind: reconcile.KindOverdue, Item: &item101,
			Text: "app anomaly", Since: dataNow.Add(-3 * time.Hour),
			Recipients: []session.SessionID{2},
		},
		{
			ID: 11, Project: other.ID, Kind: reconcile.KindExternalUnreadable,
			Text: "other anomaly", Since: dataNow.Add(-2 * time.Hour),
			Recipients: []session.SessionID{3},
		},
	}
	f.led.decisions = []ledger.Decision{
		{
			ID: 1, Project: app.ID, Item: 101, Question: "app decision",
			Options: []string{"A", "B"}, Choice: "A", Reason: "R", Undo: "U",
			By: 1, At: dataNow.Add(-time.Hour),
		},
		{
			ID: 2, Project: other.ID, Question: "other decision",
			By: 3, At: dataNow.Add(-30 * time.Minute),
		},
	}
	f.led.metrics = []dataFakeMetric{
		{
			project: app.ID,
			metric:  ledger.Metric{Name: "tokens", Value: 100, At: dataNow.Add(-time.Hour)},
		},
		{
			project: other.ID,
			metric:  ledger.Metric{Name: "tokens", Value: 200, At: dataNow.Add(-time.Hour)},
		},
	}
	f.led.agentLinks = []ledger.AgentLink{
		{ID: 1, Project: app.ID, Item: 101, Kind: ledger.LinkWorkflow, Ref: "wf_app", At: dataNow.Add(-2 * time.Hour)},
		{ID: 2, Project: other.ID, Item: 201, Kind: ledger.LinkWorkflow, Ref: "wf_other", At: dataNow.Add(-2 * time.Hour)},
	}
	day := telemetry.Day(dataNow.In(time.Local).Format("2006-01-02"))
	f.tel.linkTokens = []dataLinkTokenRow{
		{link: 1, day: day, tokens: telemetry.Tokens{Input: 60, Output: 40}},
		{link: 2, day: day, tokens: telemetry.Tokens{CacheRead: 120, CacheCreation: 80}},
	}
	return f
}

// TestDataProjectScope checks that two projects are separated, that the
// project parameter narrows every section while projects keeps all names, and
// that an unknown project returns external.Find's error.
func TestDataProjectScope(t *testing.T) {
	t.Parallel()

	t.Run("all projects", func(t *testing.T) {
		t.Parallel()
		f := newScopeFixture(t)
		checks := f.useChecks()
		resp := f.readOK(t, "")

		dataAssertStrings(t, "projects", resp.Projects, []string{"example/app", "owner/other"})
		if len(resp.Waiting) != 2 || resp.Waiting[0].Project != "example/app" || resp.Waiting[0].ID != 1 ||
			resp.Waiting[1].Project != "owner/other" || resp.Waiting[1].ID != 2 {
			t.Errorf("waiting = %+v", resp.Waiting)
		}
		if len(resp.Active.Tasks) != 2 || resp.Active.Tasks[0].Project != "example/app" || resp.Active.Tasks[0].Item.ID != 100 ||
			resp.Active.Tasks[1].Project != "owner/other" || resp.Active.Tasks[1].Item.ID != 200 {
			t.Errorf("active.tasks = %+v", resp.Active.Tasks)
		}
		if len(resp.Active.Units) != 2 {
			t.Fatalf("active.units = %+v", resp.Active.Units)
		}
		if resp.Active.Units[0].Project != "example/app" || resp.Active.Units[0].Item.ID != 101 ||
			resp.Active.Units[1].Project != "owner/other" || resp.Active.Units[1].Item.ID != 201 {
			t.Errorf("active.units = %+v", resp.Active.Units)
		}
		if len(resp.Anomalies) != 2 || resp.Anomalies[0].Project != "example/app" ||
			resp.Anomalies[1].Project != "owner/other" || resp.Anomalies[1].Kind != reconcile.KindExternalUnreadable {
			t.Errorf("anomalies = %+v", resp.Anomalies)
		}
		if len(resp.Stats) != 2 || resp.Stats[0].Project != "example/app" || resp.Stats[0].Tokens.Sum != 100 ||
			resp.Stats[1].Project != "owner/other" || resp.Stats[1].Tokens.Sum != 200 {
			t.Errorf("stats = %+v", resp.Stats)
		}
		if len(resp.Finished) != 2 || resp.Finished[0].Project != "example/app" || resp.Finished[0].Item.ID != 102 ||
			resp.Finished[1].Project != "owner/other" || resp.Finished[1].Item.ID != 202 {
			t.Errorf("finished = %+v", resp.Finished)
		}
		if len(resp.Decisions) != 2 || resp.Decisions[0].Project != "owner/other" || resp.Decisions[0].ID != 2 ||
			resp.Decisions[1].Project != "example/app" || resp.Decisions[1].ID != 1 {
			t.Errorf("decisions = %+v", resp.Decisions)
		}
		if got := dataSessionNames(resp.Sessions); !reflect.DeepEqual(got, []string{"architect", "engineer-a", "engineer-b"}) {
			t.Errorf("sessions = %v", got)
		}
		architect := dataFindSession(t, resp.Sessions, "architect")
		if got := dataProjectItemIDs(architect.OwnerUnits); !reflect.DeepEqual(got, []ledger.ItemID{101, 201}) {
			t.Errorf("architect owner_units = %v", got)
		}
		if architect.OwnerUnits[0].Project != "example/app" || architect.OwnerUnits[1].Project != "owner/other" {
			t.Errorf("architect owner unit projects = %+v", architect.OwnerUnits)
		}
		engineerA := dataFindSession(t, resp.Sessions, "engineer-a")
		if got := dataProjectItemIDs(engineerA.AssigneeUnits); !reflect.DeepEqual(got, []ledger.ItemID{101}) {
			t.Errorf("engineer-a assignee_units = %v", got)
		}
		engineerB := dataFindSession(t, resp.Sessions, "engineer-b")
		if got := dataProjectItemIDs(engineerB.AssigneeUnits); !reflect.DeepEqual(got, []ledger.ItemID{201}) {
			t.Errorf("engineer-b assignee_units = %v", got)
		}

		dataAssertFilterProjects(t, "listFilters", dataFilterProjects(f.led.listFilters))
		dataAssertFilterProjects(t, "pendingFilters", dataFilterProjects(f.led.pendingFilters))
		dataAssertFilterProjects(t, "decisionFilters", dataFilterProjects(f.led.decisionFilters))
		dataAssertFilterProjects(t, "metricFilters", dataFilterProjects(f.led.metricFilters))
		for _, filter := range f.led.pendingFilters {
			if !filter.Unresolved {
				t.Errorf("pending filter = %+v, want Unresolved", filter)
			}
		}
		for _, filter := range f.led.decisionFilters {
			if !filter.Since.Equal(dataNow.Add(-7 * 24 * time.Hour)) {
				t.Errorf("decision Since = %v, want %v", filter.Since, dataNow.Add(-7*24*time.Hour))
			}
		}
		statsSince, _ := statsPeriod(dataNow, time.Local, statsFullDays)
		for _, filter := range f.led.metricFilters {
			if len(filter.Items) == 0 || filter.Item != 0 || !filter.Since.IsZero() || filter.MetricName != "" {
				t.Errorf("metric filter = %+v, want only item filters with project and Items", filter)
			}
		}
		if len(checks.calls) != 2 {
			t.Fatalf("CheckDurations calls = %+v, want one per project", checks.calls)
		}
		for _, call := range checks.calls {
			if !call.since.Equal(statsSince) {
				t.Errorf("CheckDurations call = %+v, want since %v", call, statsSince)
			}
		}
		if first, second := checks.calls[0].project, checks.calls[1].project; first == second {
			t.Errorf("CheckDurations projects = %d and %d, want both projects", first, second)
		}
		if len(f.led.eventsSinceCalls) != 0 {
			t.Errorf("EventsSince calls = %d, want none", len(f.led.eventsSinceCalls))
		}
		if len(f.led.eventsManyCalls) != 2 {
			t.Errorf("EventsMany calls = %+v, want one per project", f.led.eventsManyCalls)
		}
		if got, want := dataSortedIDs(dataRequestedIDs(f.led.eventsManyCalls)), []ledger.ItemID{102, 202}; !reflect.DeepEqual(got, want) {
			t.Errorf("EventsMany ids = %v, want %v", got, want)
		}
		if len(f.led.eventCalls) != 0 {
			t.Errorf("Events calls = %v, want none", f.led.eventCalls)
		}
		if len(f.rec.currentProjects) != 1 {
			t.Fatalf("Current calls = %d, want 1", len(f.rec.currentProjects))
		}
		if !reflect.DeepEqual(f.rec.currentProjects[0], []external.ProjectID{appID(1), appID(2)}) {
			t.Errorf("Current projects = %v", f.rec.currentProjects[0])
		}
	})

	t.Run("one project", func(t *testing.T) {
		t.Parallel()
		f := newScopeFixture(t)
		resp := f.readOK(t, "example/app")

		dataAssertStrings(t, "projects", resp.Projects, []string{"example/app", "owner/other"})
		if len(resp.Waiting) != 1 || resp.Waiting[0].Project != "example/app" || resp.Waiting[0].ID != 1 {
			t.Errorf("waiting = %+v", resp.Waiting)
		}
		if len(resp.Active.Tasks) != 1 || resp.Active.Tasks[0].Project != "example/app" || resp.Active.Tasks[0].Item.ID != 100 {
			t.Errorf("active.tasks = %+v", resp.Active.Tasks)
		}
		if len(resp.Active.Units) != 1 ||
			resp.Active.Units[0].Project != "example/app" || resp.Active.Units[0].Item.ID != 101 {
			t.Errorf("active.units = %+v", resp.Active.Units)
		}
		if len(resp.Anomalies) != 1 || resp.Anomalies[0].Project != "example/app" || resp.Anomalies[0].ID != 10 {
			t.Errorf("anomalies = %+v", resp.Anomalies)
		}
		if len(resp.Stats) != 1 || resp.Stats[0].Project != "example/app" || resp.Stats[0].Tokens.Sum != 100 {
			t.Errorf("stats = %+v", resp.Stats)
		}
		if len(resp.Finished) != 1 || resp.Finished[0].Project != "example/app" || resp.Finished[0].Item.ID != 102 {
			t.Errorf("finished = %+v", resp.Finished)
		}
		if len(resp.Decisions) != 1 || resp.Decisions[0].Project != "example/app" || resp.Decisions[0].ID != 1 {
			t.Errorf("decisions = %+v", resp.Decisions)
		}
		if got := dataSessionNames(resp.Sessions); !reflect.DeepEqual(got, []string{"architect", "engineer-a"}) {
			t.Errorf("sessions = %v", got)
		}
		architect := dataFindSession(t, resp.Sessions, "architect")
		if got := dataProjectItemIDs(architect.OwnerUnits); !reflect.DeepEqual(got, []ledger.ItemID{101}) {
			t.Errorf("architect owner_units = %v", got)
		}
		engineerA := dataFindSession(t, resp.Sessions, "engineer-a")
		if got := dataProjectItemIDs(engineerA.AssigneeUnits); !reflect.DeepEqual(got, []ledger.ItemID{101}) {
			t.Errorf("engineer-a assignee_units = %v", got)
		}
		if len(f.ext.findNames) != 1 || f.ext.findNames[0] != "example/app" {
			t.Errorf("Find names = %v", f.ext.findNames)
		}
		for _, filter := range append(append(append([]ledger.Filter{}, f.led.listFilters...), f.led.pendingFilters...),
			append(append([]ledger.Filter{}, f.led.decisionFilters...), f.led.metricFilters...)...) {
			if filter.Project != 1 {
				t.Errorf("filter project = %d, want 1 (%+v)", filter.Project, filter)
			}
		}
		for _, call := range f.led.eventsSinceCalls {
			if call.project != 1 {
				t.Errorf("EventsSince project = %d, want 1", call.project)
			}
		}
		if len(f.led.eventsManyCalls) != 1 || !reflect.DeepEqual(f.led.eventsManyCalls[0], []ledger.ItemID{102}) {
			t.Errorf("EventsMany calls = %v, want [[102]]", f.led.eventsManyCalls)
		}
		if len(f.rec.currentProjects) != 1 || !reflect.DeepEqual(f.rec.currentProjects[0], []external.ProjectID{1}) {
			t.Errorf("Current projects = %v", f.rec.currentProjects)
		}
	})

	t.Run("unknown project", func(t *testing.T) {
		t.Parallel()
		f := newScopeFixture(t)
		_, err := f.tryRead(t, "missing/repo")
		if err == nil {
			t.Fatal("read succeeded, want unknown-project error")
		}
		if code, ok := apperr.CodeOf(err); !ok || code != apperr.UnknownProject {
			t.Errorf("error = %v, want code %s", err, apperr.UnknownProject)
		}
		dataAssertCallsUseTx(t, f)
		calls := f.log.snapshot()
		if len(calls) != 2 || calls[0].method != "external.List" || calls[1].method != "external.Find" {
			t.Errorf("calls = %+v, want external.List then external.Find", calls)
		}
	})
}

func appID(v int64) external.ProjectID { return external.ProjectID(v) }

func dataFilterProjects(filters []ledger.Filter) []external.ProjectID {
	out := make([]external.ProjectID, 0, len(filters))
	for _, filter := range filters {
		out = append(out, filter.Project)
	}
	return out
}

// TestDataActiveStructure checks that an ended task with an active unit lists
// both, and that units without a parent go to active.units.
func TestDataActiveStructure(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	f.led.items = []ledger.Item{
		{
			ID: 10, Project: app.ID, Kind: ledger.KindTask, Title: "Finished task", Issue: 10,
			Owner: 1, Status: ledger.EventCompleted, StatusAt: dataNow.Add(-time.Hour),
			Ended: true, EndedAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 11, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "Unit under finished task", Issue: 11,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 20, Project: app.ID, Kind: ledger.KindTask, Title: "In-progress task", Issue: 20,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 21, Parent: 20, Project: app.ID, Kind: ledger.KindUnit, Title: "Unit under task", Issue: 21,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventDispatched,
			StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 40, Project: app.ID, Kind: ledger.KindTask, Title: "Finished task with no units", Issue: 40,
			Owner: 1, Status: ledger.EventCompleted, StatusAt: dataNow.Add(-2 * time.Hour),
			Ended: true, EndedAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 30, Project: app.ID, Kind: ledger.KindUnit, Title: "Unit with no task", Issue: 30,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-time.Hour),
		},
	}
	f.led.summaries = map[ledger.ItemID]string{
		10: "1 unit, 0 landed",
		20: "1 unit, 0 landed",
		40: "0 units",
	}

	resp := f.readOK(t, "example/app")
	if got := dataTaskIDs(resp.Active.Tasks); !reflect.DeepEqual(got, []ledger.ItemID{10, 20}) {
		t.Fatalf("active tasks = %v, want [10 20]", got)
	}
	endedTask := dataFindTask(t, resp.Active, 10)
	if endedTask.Item.Status != "Completed" || len(endedTask.Units) != 1 || endedTask.Units[0].Item.ID != 11 {
		t.Errorf("ended task = %+v", endedTask)
	}
	activeTask := dataFindTask(t, resp.Active, 20)
	if activeTask.Item.Status != "Created" || len(activeTask.Units) != 1 || activeTask.Units[0].Item.ID != 21 {
		t.Errorf("active task = %+v", activeTask)
	}
	if got := dataUnitIDs(resp.Active.Units); !reflect.DeepEqual(got, []ledger.ItemID{30}) {
		t.Errorf("active.units = %v, want [30]", got)
	}
	if len(resp.Finished) != 2 || resp.Finished[0].Item.ID != 10 || resp.Finished[1].Item.ID != 40 {
		t.Errorf("finished = %+v, want tasks 10 and 40", resp.Finished)
	}
	if len(f.led.getCalls) != 0 {
		t.Errorf("Get calls = %v, want none", f.led.getCalls)
	}
	if len(f.led.getManyCalls) != 0 {
		t.Errorf("GetMany calls = %v, want task 10 reused from the finished block", f.led.getManyCalls)
	}
}

// TestDataTaskUnitTotals checks full child unit rosters, landed counts, ended
// units loaded outside the finished window, sorting, and ended unit fields.
func TestDataTaskUnitTotals(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{other, app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	oldEnded := dataNow.Add(-30 * 24 * time.Hour)
	f.led.items = []ledger.Item{
		{
			ID: 10, Project: app.ID, Kind: ledger.KindTask, Title: "task with units", Issue: 10,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 20, Project: app.ID, Kind: ledger.KindTask, Title: "task with one unit", Issue: 20,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 30, Project: app.ID, Kind: ledger.KindTask, Title: "empty task", Issue: 30,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 14, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "withdrawn", Issue: 14,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventWithdrawn,
			StatusAt: dataNow.Add(-3 * time.Hour), Ended: true, EndedAt: dataNow.Add(-3 * time.Hour),
		},
		{
			ID: 11, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "open unit", Issue: 11,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 13, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "completed", Issue: 13,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventCompleted,
			StatusAt: dataNow.Add(-2 * time.Hour), Ended: true, EndedAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 12, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "old landed", Issue: 12,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: oldEnded, Ended: true, EndedAt: oldEnded,
		},
		{
			ID: 15, Parent: 10, Project: app.ID, Kind: ledger.KindWorkItem, Title: "ignored work item",
			Owner: 1, Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 21, Parent: 20, Project: app.ID, Kind: ledger.KindUnit, Title: "other task unit", Issue: 21,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-time.Hour),
		},
	}
	f.led.summaries = map[ledger.ItemID]string{
		10: "4 units, 1 landed, 1 completed, 1 withdrawn",
		20: "1 unit",
		30: "0 units",
	}
	f.led.usual = map[dataUsualKey]dataUsualResult{
		{project: app.ID, kind: ledger.KindUnit, from: ledger.EventStarted}: {median: 45 * time.Minute, count: 5},
		{project: app.ID, kind: ledger.KindUnit, from: ledger.EventLanded}:  {median: 5 * time.Minute, count: 6},
	}
	f.led.pendings = []ledger.Pending{{
		ID: 1, Project: app.ID, Item: 12, Kind: ledger.PendingDecision,
		Question: "ended pending", RaisedBy: 1, RaisedAt: dataNow.Add(-time.Hour),
	}}
	f.led.waits = []ledger.Wait{{
		ID: 1, Project: app.ID, Item: 12, Kind: ledger.WaitLoad,
		Reason: "ended wait", StartedAt: dataNow.Add(-time.Hour), StartedBy: 2,
	}}

	resp := f.readOK(t, "")
	if got := dataTaskIDs(resp.Active.Tasks); !reflect.DeepEqual(got, []ledger.ItemID{10, 20, 30}) {
		t.Fatalf("active tasks = %v, want [10 20 30]", got)
	}
	task10 := dataFindTask(t, resp.Active, 10)
	if task10.Summary != "4 units, 1 landed, 1 completed, 1 withdrawn" {
		t.Errorf("task10 summary = %q, want unchanged summary", task10.Summary)
	}
	if task10.TotalUnits != 4 || task10.LandedUnits != 1 {
		t.Errorf("task10 totals = %d/%d, want 1 landed of 4", task10.LandedUnits, task10.TotalUnits)
	}
	if got := dataUnitIDs(task10.Units); !reflect.DeepEqual(got, []ledger.ItemID{11}) {
		t.Errorf("task10 open units = %v, want [11]", got)
	}
	if got := dataUnitIDs(task10.AllUnits); !reflect.DeepEqual(got, []ledger.ItemID{11, 12, 13, 14}) {
		t.Errorf("task10 all_units = %v, want [11 12 13 14]", got)
	}
	unit12 := dataFindTaskUnit(t, task10, 12)
	if unit12.Project != "example/app" || unit12.Item.Status != "Landed" || unit12.SessionRole != sessionRoleAssignee {
		t.Errorf("all unit 12 = %+v", unit12)
	}
	dataAssertPtrString(t, "all unit 12 session", unit12.Session, "engineer")
	dataAssertTime(t, "all unit 12 status_at", unit12.StatusAt, oldEnded)
	dataAssertPtrInt64(t, "all unit 12 usual_seconds", unit12.UsualSeconds, 300)
	if unit12.UsualCount != 6 {
		t.Errorf("all unit 12 usual_count = %d, want 6", unit12.UsualCount)
	}
	if len(unit12.Blocked) != 0 || len(unit12.Waits) != 0 {
		t.Errorf("ended unit 12 blocked/waits = %+v / %+v, want empty", unit12.Blocked, unit12.Waits)
	}
	unit13 := dataFindTaskUnit(t, task10, 13)
	if unit13.Item.Status != "Completed" || unit13.SessionRole != sessionRoleAssignee || len(unit13.Blocked) != 0 || len(unit13.Waits) != 0 {
		t.Errorf("all unit 13 = %+v", unit13)
	}
	unit14 := dataFindTaskUnit(t, task10, 14)
	if unit14.Item.Status != "Withdrawn" || len(unit14.Blocked) != 0 || len(unit14.Waits) != 0 {
		t.Errorf("all unit 14 = %+v", unit14)
	}

	task20 := dataFindTask(t, resp.Active, 20)
	if task20.TotalUnits != 1 || task20.LandedUnits != 0 ||
		!reflect.DeepEqual(dataUnitIDs(task20.Units), []ledger.ItemID{21}) ||
		!reflect.DeepEqual(dataUnitIDs(task20.AllUnits), []ledger.ItemID{21}) {
		t.Errorf("task20 = %+v", task20)
	}
	task30 := dataFindTask(t, resp.Active, 30)
	if task30.TotalUnits != 0 || task30.LandedUnits != 0 || task30.AllUnits == nil || len(task30.AllUnits) != 0 {
		t.Errorf("task30 totals = %d/%d all_units=%#v, want 0/0 non-nil empty",
			task30.LandedUnits, task30.TotalUnits, task30.AllUnits)
	}
	if len(f.led.getCalls) != 0 {
		t.Errorf("Get calls = %v, want none", f.led.getCalls)
	}
}

// TestDataUnitSessionAndUsual checks owner versus assignee session selection,
// the five-record usual threshold, and that each project-status usual is
// queried once.
func TestDataUnitSessionAndUsual(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{other, app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "owner-session", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "assignee-session", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	f.led.items = []ledger.Item{
		{
			ID: 1, Project: app.ID, Kind: ledger.KindUnit, Title: "owner unit", Issue: 1,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 2, Project: app.ID, Kind: ledger.KindUnit, Title: "assignee unit", Issue: 2,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 3, Project: app.ID, Kind: ledger.KindUnit, Title: "assignee unit two", Issue: 3,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-3 * time.Hour),
		},
		{
			ID: 5, Project: other.ID, Kind: ledger.KindUnit, Title: "other unit", Issue: 5,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 10, Project: app.ID, Kind: ledger.KindTask, Title: "ownerless task", Issue: 10,
			Status: ledger.EventCreated, StatusAt: dataNow.Add(-time.Hour),
		},
	}
	f.led.usual = map[dataUsualKey]dataUsualResult{
		{project: app.ID, kind: ledger.KindUnit, from: ledger.EventCreated}:   {median: 100 * time.Second, count: 4},
		{project: app.ID, kind: ledger.KindUnit, from: ledger.EventStarted}:   {median: 45 * time.Minute, count: 5},
		{project: other.ID, kind: ledger.KindUnit, from: ledger.EventStarted}: {median: 10 * time.Minute, count: 5},
	}

	resp := f.readOK(t, "")
	if len(resp.Active.Tasks) != 1 {
		t.Fatalf("tasks = %+v", resp.Active.Tasks)
	}
	task := resp.Active.Tasks[0]
	if task.Owner != nil || task.Item.ID != 10 || len(task.Units) != 0 {
		t.Errorf("task = %+v", task)
	}
	if task.TotalUnits != 0 || task.LandedUnits != 0 || task.AllUnits == nil || len(task.AllUnits) != 0 {
		t.Errorf("empty task totals = %d/%d all_units=%#v, want 0/0 non-nil empty",
			task.LandedUnits, task.TotalUnits, task.AllUnits)
	}
	if got := dataUnitIDs(resp.Active.Units); !reflect.DeepEqual(got, []ledger.ItemID{1, 2, 3, 5}) {
		t.Fatalf("active units = %v, want [1 2 3 5]", got)
	}

	unit1 := dataFindUnit(t, resp.Active, 1)
	if unit1.SessionRole != sessionRoleOwner {
		t.Errorf("unit1 role = %q, want owner", unit1.SessionRole)
	}
	dataAssertPtrString(t, "unit1 session", unit1.Session, "owner-session")
	if unit1.UsualSeconds != nil || unit1.UsualCount != 4 {
		t.Errorf("unit1 usual = %v/%d, want nil/4", unit1.UsualSeconds, unit1.UsualCount)
	}

	unit2 := dataFindUnit(t, resp.Active, 2)
	if unit2.SessionRole != sessionRoleAssignee {
		t.Errorf("unit2 role = %q, want assignee", unit2.SessionRole)
	}
	dataAssertPtrString(t, "unit2 session", unit2.Session, "assignee-session")
	dataAssertPtrInt64(t, "unit2 usual_seconds", unit2.UsualSeconds, 2700)
	if unit2.UsualCount != 5 {
		t.Errorf("unit2 usual_count = %d, want 5", unit2.UsualCount)
	}

	unit3 := dataFindUnit(t, resp.Active, 3)
	dataAssertPtrString(t, "unit3 session", unit3.Session, "assignee-session")
	dataAssertPtrInt64(t, "unit3 usual_seconds", unit3.UsualSeconds, 2700)
	if unit3.UsualCount != 5 {
		t.Errorf("unit3 usual_count = %d, want 5", unit3.UsualCount)
	}

	unit5 := dataFindUnit(t, resp.Active, 5)
	if unit5.Project != "owner/other" || unit5.SessionRole != sessionRoleAssignee {
		t.Errorf("unit5 = %+v", unit5)
	}
	dataAssertPtrInt64(t, "unit5 usual_seconds", unit5.UsualSeconds, 600)
	if unit5.UsualCount != 5 {
		t.Errorf("unit5 usual_count = %d, want 5", unit5.UsualCount)
	}

	if len(f.led.usualCalls) != 3 {
		t.Fatalf("Usual calls = %+v, want 3", f.led.usualCalls)
	}
	counts := make(map[dataUsualKey]int)
	for _, call := range f.led.usualCalls {
		if len(call.to) != 0 {
			t.Errorf("Usual to = %v, want empty", call.to)
		}
		counts[dataUsualKey{project: call.project, kind: call.kind, from: call.from}]++
	}
	wantCounts := map[dataUsualKey]int{
		{project: app.ID, kind: ledger.KindUnit, from: ledger.EventCreated}:   1,
		{project: app.ID, kind: ledger.KindUnit, from: ledger.EventStarted}:   1,
		{project: other.ID, kind: ledger.KindUnit, from: ledger.EventStarted}: 1,
	}
	if !reflect.DeepEqual(counts, wantCounts) {
		t.Errorf("Usual keys = %v, want %v", counts, wantCounts)
	}
}

// TestDataUsualCacheBySequence checks unchanged ledger sequences reuse usual
// durations and a new sequence recomputes them.
func TestDataUsualCacheBySequence(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.sess.sessions = []session.Session{{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)}}
	f.led.lastSeq = 7
	f.led.items = []ledger.Item{{
		ID: 1, Project: app.ID, Kind: ledger.KindUnit, Title: "usual unit", Issue: 1,
		Owner: 1, Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour),
	}}
	key := dataUsualKey{project: app.ID, kind: ledger.KindUnit, from: ledger.EventStarted}
	f.led.usual = map[dataUsualKey]dataUsualResult{
		key: {median: 90 * time.Second, count: 5},
	}

	first := f.readOK(t, "")
	unit := dataFindUnit(t, first.Active, 1)
	dataAssertPtrInt64(t, "first usual_seconds", unit.UsualSeconds, 90)
	if unit.UsualCount != 5 || len(f.led.usualCalls) != 1 {
		t.Fatalf("first usual_count = %d calls = %+v, want 5 and one call", unit.UsualCount, f.led.usualCalls)
	}

	second := f.readOK(t, "")
	if !reflect.DeepEqual(first.Active, second.Active) {
		t.Errorf("cached active view = %+v, want %+v", second.Active, first.Active)
	}
	if len(f.led.usualCalls) != 1 {
		t.Errorf("cached read made %d Usual calls, want 1", len(f.led.usualCalls))
	}

	f.led.usual[key] = dataUsualResult{median: 120 * time.Second, count: 6}
	f.led.lastSeq++
	third := f.readOK(t, "")
	unit = dataFindUnit(t, third.Active, 1)
	dataAssertPtrInt64(t, "third usual_seconds", unit.UsualSeconds, 120)
	if unit.UsualCount != 6 || len(f.led.usualCalls) != 2 {
		t.Errorf("after sequence change usual_count = %d calls = %d, want 6 and 2", unit.UsualCount, len(f.led.usualCalls))
	}
}

// TestDataUsualCacheConcurrent checks concurrent usual cache reads and writes
// stay race-free.
func TestDataUsualCacheConcurrent(t *testing.T) {
	t.Parallel()

	cache := &dataUsualCache{}
	key := dataUsualKey{project: 1, kind: ledger.KindUnit, from: ledger.EventStarted}
	cache.put(key, 5, dataUsualResult{median: time.Minute, count: 2})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				if i == 0 {
					cache.put(key, 5, dataUsualResult{median: time.Minute, count: 2})
					continue
				}
				if got, ok := cache.get(key, 5); !ok || got.median != time.Minute || got.count != 2 {
					t.Errorf("cached usual = (%+v, %v), want (1m, 2)", got, ok)
					return
				}
				if _, ok := cache.get(key, 6); ok {
					t.Error("usual cache matched a different ledger sequence")
					return
				}
			}
		}(i)
	}
	wg.Wait()
}

// TestDataCachePutKeepsNewerSequence checks an older sequence arriving late
// does not overwrite a newer cached entry, while equal or newer sequences do.
func TestDataCachePutKeepsNewerSequence(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	day := "2026-12-17"
	scope := "1:example/app\x00"

	t.Run("reader cache", func(t *testing.T) {
		t.Parallel()
		cache := &readerCache[string]{}
		cache.put("all", 7, day, scope, "", "", "", now, now.Add(time.Hour), "seven")
		cache.put("all", 6, day, scope, "", "", "", now, now.Add(time.Hour), "six")
		if got, ok := cache.get("all", 7, day, scope, "", "", "", now); !ok || got != "seven" {
			t.Fatalf("after stale put get = (%q, %v), want (seven, true)", got, ok)
		}
		cache.put("all", 7, day, scope, "", "", "", now, now.Add(time.Hour), "seven-updated")
		if got, ok := cache.get("all", 7, day, scope, "", "", "", now); !ok || got != "seven-updated" {
			t.Fatalf("equal-sequence put get = (%q, %v), want (seven-updated, true)", got, ok)
		}
		cache.put("all", 8, day, scope, "", "", "", now, now.Add(time.Hour), "eight")
		if got, ok := cache.get("all", 8, day, scope, "", "", "", now); !ok || got != "eight" {
			t.Fatalf("newer put get = (%q, %v), want (eight, true)", got, ok)
		}
	})

	t.Run("usual cache", func(t *testing.T) {
		t.Parallel()
		cache := &dataUsualCache{}
		key := dataUsualKey{project: 1, kind: ledger.KindUnit, from: ledger.EventStarted}
		cache.put(key, 7, dataUsualResult{median: 7 * time.Minute, count: 7})
		cache.put(key, 6, dataUsualResult{median: 6 * time.Minute, count: 6})
		if got, ok := cache.get(key, 7); !ok || got.count != 7 || got.median != 7*time.Minute {
			t.Fatalf("after stale put get = (%+v, %v), want (7m, 7)", got, ok)
		}
		cache.put(key, 7, dataUsualResult{median: 8 * time.Minute, count: 8})
		if got, ok := cache.get(key, 7); !ok || got.count != 8 {
			t.Fatalf("equal-sequence put get = (%+v, %v), want count 8", got, ok)
		}
		cache.put(key, 9, dataUsualResult{median: 9 * time.Minute, count: 9})
		if got, ok := cache.get(key, 9); !ok || got.count != 9 {
			t.Fatalf("newer put get = (%+v, %v), want count 9", got, ok)
		}
	})

	t.Run("concurrent stale puts", func(t *testing.T) {
		t.Parallel()
		cache := &readerCache[string]{}
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				for j := 0; j < 500; j++ {
					if i%2 == 0 {
						cache.put("all", 10, day, scope, "", "", "", now, now.Add(time.Hour), "new")
					} else {
						cache.put("all", 9, day, scope, "", "", "", now, now.Add(time.Hour), "old")
					}
				}
			}(i)
		}
		wg.Wait()
		if got, ok := cache.get("all", 10, day, scope, "", "", "", now); !ok || got != "new" {
			t.Errorf("after concurrent stale puts get = (%q, %v), want (new, true)", got, ok)
		}
	})

	t.Run("concurrent usual stale puts", func(t *testing.T) {
		t.Parallel()
		cache := &dataUsualCache{}
		key := dataUsualKey{project: 1, kind: ledger.KindUnit, from: ledger.EventStarted}
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				for j := 0; j < 500; j++ {
					if i%2 == 0 {
						cache.put(key, 10, dataUsualResult{median: 10 * time.Minute, count: 10})
					} else {
						cache.put(key, 9, dataUsualResult{median: 9 * time.Minute, count: 9})
					}
				}
			}(i)
		}
		wg.Wait()
		if got, ok := cache.get(key, 10); !ok || got.count != 10 || got.median != 10*time.Minute {
			t.Errorf("after concurrent usual stale puts get = (%+v, %v), want (10m, 10)", got, ok)
		}
		if _, ok := cache.get(key, 9); ok {
			t.Error("usual cache matched a stale sequence after concurrent puts")
		}
	})
}

// TestDataActiveCacheBySequence checks open items and blocking queries are
// reused for an unchanged ledger sequence and recomputed after a sequence
// change.
func TestDataActiveCacheBySequence(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	f.led.lastSeq = 3
	f.led.items = []ledger.Item{
		{ID: 10, Project: app.ID, Kind: ledger.KindTask, Title: "task", Issue: 10, Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-2 * time.Hour)},
		{ID: 11, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "unit", Issue: 11, Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour)},
		{ID: 40, Parent: 11, Project: app.ID, Kind: ledger.KindWorkItem, Title: "work", Issue: 40, Owner: 1, Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour)},
	}
	f.led.summaries = map[ledger.ItemID]string{10: "1 unit"}
	f.led.blocked = map[ledger.ItemID]*ledger.Blocking{
		11: {
			Step:         ledger.StepStart,
			Dependencies: []ledger.Dependency{{On: 40, Until: ledger.EventLanded, Blocks: ledger.StepStart}},
		},
	}

	first := f.readOK(t, "")
	dataAssertBlocked(t, "first blocked", dataFindUnit(t, first.Active, 11).Blocked, []blockedEntry{
		{Kind: blockedKindDependency, Text: "waiting for Work item 40 to land", Until: dataEventPtr(ledger.EventLanded)},
	})
	if got := f.log.count("ledger.List"); got != 4 {
		t.Errorf("first read List calls = %d, want 4 (open, finished, stats and task children)", got)
	}
	if got := f.log.count("ledger.BlockedMany"); got != 1 {
		t.Errorf("first read BlockedMany calls = %d, want 1", got)
	}

	second := f.readOK(t, "")
	if !reflect.DeepEqual(first.Active, second.Active) {
		t.Errorf("cached active view = %+v, want %+v", second.Active, first.Active)
	}
	if got := f.log.count("ledger.List"); got != 0 {
		t.Errorf("cached read List calls = %d, want 0", got)
	}
	if got := f.log.count("ledger.BlockedMany"); got != 0 {
		t.Errorf("cached read BlockedMany calls = %d, want 0", got)
	}

	f.led.blocked = map[ledger.ItemID]*ledger.Blocking{}
	f.led.lastSeq++
	third := f.readOK(t, "")
	dataAssertBlocked(t, "unblocked after sequence change", dataFindUnit(t, third.Active, 11).Blocked, nil)
	if got := f.log.count("ledger.List"); got != 4 {
		t.Errorf("after sequence change List calls = %d, want 4", got)
	}
	if got := f.log.count("ledger.BlockedMany"); got != 1 {
		t.Errorf("after sequence change BlockedMany calls = %d, want 1", got)
	}
}

// TestDataBlocked checks dependency and pending blocked entries, their order
// and text, cross-project dependencies, and that a unit ignores its parent
// task's pendings.
func TestDataBlocked(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{app, other})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	f.led.items = []ledger.Item{
		{
			ID: 10, Parent: 22, Project: app.ID, Kind: ledger.KindUnit, Title: "blocked unit", Issue: 10,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventDispatched,
			StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 22, Project: app.ID, Kind: ledger.KindTask, Title: "parent task", Issue: 22,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 23, Project: app.ID, Kind: ledger.KindWorkItem, Title: "work item 23",
			Owner: 1, Status: ledger.EventStarted, StatusAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 24, Project: other.ID, Kind: ledger.KindUnit, Title: "other unit", Issue: 24,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-time.Hour),
		},
	}
	for _, id := range []int64{17, 18, 19, 20, 21, 26} {
		f.led.items = append(f.led.items, ledger.Item{
			ID: ledger.ItemID(id), Project: app.ID, Kind: ledger.KindUnit,
			Title: "target unit", Issue: int(id), Owner: 1, Assignee: 2,
			Dispatched: true, Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour),
		})
	}
	f.led.blocked = map[ledger.ItemID]*ledger.Blocking{
		10: {
			Step: ledger.StepStart,
			Dependencies: []ledger.Dependency{
				{On: 24, Until: ledger.EventLanded, Blocks: ledger.StepStart},
				{On: 22, Until: ledger.EventCompleted, Blocks: ledger.StepStart},
				{On: 17, Until: ledger.EventStarted, Blocks: ledger.StepStart},
				{On: 19, Until: ledger.EventApproved, Blocks: ledger.StepStart},
				{On: 26, Until: ledger.EventLanded, Blocks: ledger.StepStart},
				{On: 18, Until: ledger.EventSubmitted, Blocks: ledger.StepStart},
				{On: 21, Until: ledger.EventLanded, Blocks: ledger.StepStart},
				{On: 20, Until: ledger.EventBoarded, Blocks: ledger.StepStart},
				{On: 23, Until: ledger.EventCompleted, Blocks: ledger.StepStart},
				{On: 25, Until: ledger.EventLanded, Blocks: ledger.StepStart, Met: true},
			},
		},
	}
	f.led.pendings = []ledger.Pending{
		{
			ID: 7, Project: app.ID, Kind: ledger.PendingBlocker,
			Question: "No item", RaisedAt: dataNow.Add(-5 * time.Hour),
		},
		{
			ID: 6, Project: app.ID, Item: 10, Kind: ledger.PendingDecision,
			Question: "Resolved", RaisedBy: 1, RaisedAt: dataNow.Add(-30 * time.Minute),
			Resolution: "done", ResolvedAt: dataNow.Add(-10 * time.Minute),
		},
		{
			ID: 5, Project: app.ID, Item: 10, Kind: ledger.PendingDecision,
			Question: "Which option to choose", Options: []string{"A", "B"}, RaisedBy: 1,
			RaisedAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 3, Project: app.ID, Item: 22, Kind: ledger.PendingBlocker,
			Question: "Task question", RaisedBy: 1, RaisedAt: dataNow.Add(-3 * time.Hour),
		},
		{
			ID: 2, Project: app.ID, Item: 10, Kind: ledger.PendingBlocker,
			Question: "Waiting for permission", RaisedBy: 1, RaisedAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 4, Project: app.ID, Item: 17, Kind: ledger.PendingDecision,
			Question: "Someone else's", RaisedBy: 1, RaisedAt: dataNow.Add(-4 * time.Hour),
		},
	}

	resp := f.readOK(t, "example/app")
	unit10 := dataFindUnit(t, resp.Active, 10)
	wantBlocked := []blockedEntry{
		{Kind: blockedKindDependency, Text: "waiting for Unit 17 to start", Until: dataEventPtr(ledger.EventStarted)},
		{Kind: blockedKindDependency, Text: "waiting for Unit 18 to be submitted", Until: dataEventPtr(ledger.EventSubmitted)},
		{Kind: blockedKindDependency, Text: "waiting for Unit 19 to be approved", Until: dataEventPtr(ledger.EventApproved)},
		{Kind: blockedKindDependency, Text: "waiting for Unit 20 to board", Until: dataEventPtr(ledger.EventBoarded)},
		{Kind: blockedKindDependency, Text: "waiting for Unit 21 to land", Until: dataEventPtr(ledger.EventLanded)},
		{Kind: blockedKindDependency, Text: "waiting for Task 22 to complete", Until: dataEventPtr(ledger.EventCompleted)},
		{Kind: blockedKindDependency, Text: "waiting for Work item 23 to complete", Until: dataEventPtr(ledger.EventCompleted)},
		{Kind: blockedKindDependency, Text: "waiting for Unit 24 in owner/other to land", Until: dataEventPtr(ledger.EventLanded)},
		{Kind: blockedKindDependency, Text: "waiting for Unit 26 to land", Until: dataEventPtr(ledger.EventLanded)},
		{Kind: blockedKindPending, Text: "Waiting for someone to resolve: Waiting for permission"},
		{Kind: blockedKindPending, Text: "Waiting for a decision: Which option to choose"},
	}
	dataAssertBlocked(t, "unit10 blocked", unit10.Blocked, wantBlocked)

	gotPending := make([]ledger.PendingID, 0, len(resp.Waiting))
	for _, entry := range resp.Waiting {
		gotPending = append(gotPending, entry.ID)
	}
	if !reflect.DeepEqual(gotPending, []ledger.PendingID{7, 4, 3, 5, 2}) {
		t.Errorf("waiting IDs = %v, want [7 4 3 5 2]", gotPending)
	}
	noItem := resp.Waiting[0]
	if noItem.Item != nil || noItem.RaisedBy != "service" || noItem.Project != "example/app" {
		t.Errorf("waiting without item = %+v", noItem)
	}
	if got := f.log.count("ledger.Pendings"); got != 1 {
		t.Errorf("Pendings calls = %d, want 1", got)
	}

	if len(f.led.getCalls) != 0 {
		t.Errorf("Get calls = %v, want none", f.led.getCalls)
	}
	if got := f.log.count("ledger.BlockedMany"); got != 1 {
		t.Errorf("BlockedMany calls = %d, want 1", got)
	}
	if len(f.led.blockedManyCalls) != 1 {
		t.Fatalf("BlockedMany call records = %d, want 1", len(f.led.blockedManyCalls))
	}
	if got, want := dataSortedIDs(f.led.blockedManyCalls[0]), []ledger.ItemID{10, 17, 18, 19, 20, 21, 26}; !reflect.DeepEqual(got, want) {
		t.Errorf("BlockedMany ids = %v, want active units %v", got, want)
	}
	if len(f.led.getManyCalls) != 1 {
		t.Errorf("GetMany calls = %d, want 1", len(f.led.getManyCalls))
	}
	if got, want := dataSortedIDs(dataRequestedIDs(f.led.getManyCalls)), []ledger.ItemID{23, 24}; !reflect.DeepEqual(got, want) {
		t.Errorf("GetMany ids = %v, want [23 24]", got)
	}
}

// TestDataBlockedItems checks structured dependency target views on active
// root and task units, targets not otherwise open, and nil items for pending.
func TestDataBlockedItems(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	oldEnded := dataNow.Add(-30 * 24 * time.Hour)
	f.led.items = []ledger.Item{
		{
			ID: 10, Project: app.ID, Kind: ledger.KindTask, Title: "task", Issue: 10,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 11, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "task unit", Issue: 11,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventDispatched,
			StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 21, Project: app.ID, Kind: ledger.KindUnit, Title: "root unit", Issue: 21,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventDispatched,
			StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 30, Project: app.ID, Kind: ledger.KindUnit, Title: "old target unit", Issue: 30,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventCompleted,
			StatusAt: oldEnded, Ended: true, EndedAt: oldEnded,
		},
		{
			ID: 40, Parent: 11, Project: app.ID, Kind: ledger.KindWorkItem, Title: "work item 40",
			Owner: 1, Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour),
		},
	}
	f.led.summaries = map[ledger.ItemID]string{10: "1 unit"}
	f.led.blocked = map[ledger.ItemID]*ledger.Blocking{
		11: {
			Step:         ledger.StepStart,
			Dependencies: []ledger.Dependency{{On: 40, Until: ledger.EventCompleted, Blocks: ledger.StepStart}},
		},
		21: {
			Step:         ledger.StepStart,
			Dependencies: []ledger.Dependency{{On: 30, Until: ledger.EventLanded, Blocks: ledger.StepStart}},
		},
	}
	f.led.pendings = []ledger.Pending{
		{
			ID: 1, Project: app.ID, Item: 11, Kind: ledger.PendingDecision,
			Question: "Task question", RaisedBy: 1, RaisedAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 2, Project: app.ID, Item: 21, Kind: ledger.PendingBlocker,
			Question: "Root question", RaisedBy: 1, RaisedAt: dataNow.Add(-time.Hour),
		},
	}

	resp := f.readOK(t, "example/app")
	taskUnit := dataFindUnit(t, resp.Active, 11)
	dataAssertBlocked(t, "task unit blocked", taskUnit.Blocked, []blockedEntry{
		{
			Kind: blockedKindDependency, Text: "waiting for Work item 40 to complete", Until: dataEventPtr(ledger.EventCompleted),
			Item: &itemView{
				ID: 40, Kind: ledger.KindWorkItem, Title: "work item 40", Issue: nil, Status: "In progress",
			},
		},
		{
			Kind: blockedKindPending, Text: "Waiting for a decision: Task question",
			Item: nil,
		},
	})
	rootUnit := dataFindUnit(t, resp.Active, 21)
	dataAssertBlocked(t, "root unit blocked", rootUnit.Blocked, []blockedEntry{
		{
			Kind: blockedKindDependency, Text: "waiting for Unit 30 to land", Until: dataEventPtr(ledger.EventLanded),
			Item: &itemView{
				ID: 30, Kind: ledger.KindUnit, Title: "old target unit", Issue: dataStrPtr("example/app#30"), Status: "Completed",
			},
		},
		{
			Kind: blockedKindPending, Text: "Waiting for someone to resolve: Root question",
			Item: nil,
		},
	})
	if len(f.led.getCalls) != 0 {
		t.Errorf("Get calls = %v, want none", f.led.getCalls)
	}
	if len(f.led.getManyCalls) != 1 {
		t.Fatalf("GetMany calls = %+v, want one", f.led.getManyCalls)
	}
	if got, want := dataSortedIDs(dataRequestedIDs(f.led.getManyCalls)), []ledger.ItemID{30, 40}; !reflect.DeepEqual(got, want) {
		t.Errorf("GetMany ids = %v, want %v", got, want)
	}
}

// TestDataAnomalies checks anomaly ordering, external-unreadable entries, and
// item and recipient rendering.
func TestDataAnomalies(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{app, other})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer-1", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 3, Name: "engineer-2", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	f.led.items = []ledger.Item{{
		ID: 50, Project: app.ID, Kind: ledger.KindUnit, Title: "Matching unit", Issue: 50,
		Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventCompleted,
		StatusAt: dataNow.Add(-30 * 24 * time.Hour), Ended: true, EndedAt: dataNow.Add(-30 * 24 * time.Hour),
	}}
	item50 := ledger.ItemID(50)
	f.rec.anomalies = []reconcile.Anomaly{
		{
			ID: 5, Project: other.ID, Kind: reconcile.KindExternalUnreadable,
			Text: "Cannot read GitHub", Since: dataNow.Add(-time.Hour),
			Recipients: []session.SessionID{3},
		},
		{
			ID: 4, Project: other.ID, Kind: reconcile.KindOverdue,
			Text: "Other project anomaly", Since: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 3, Project: app.ID, Kind: reconcile.KindOverdue, Item: &item50,
			Text: "Description text", Since: dataNow.Add(-2 * time.Hour),
			Recipients: []session.SessionID{1, 2},
		},
		{
			ID: 2, Project: app.ID, Kind: reconcile.KindIssueUnrecorded,
			Text: "issue is not recorded", Since: dataNow.Add(-2 * time.Hour),
			Recipients: []session.SessionID{2},
		},
		{
			ID: 1, Project: other.ID, Kind: reconcile.KindRefUnrecorded,
			Text: "branch is not recorded", Since: dataNow.Add(-3 * time.Hour),
			Recipients: []session.SessionID{1},
		},
	}

	resp := f.readOK(t, "")
	wantIDs := []reconcile.AnomalyID{1, 2, 3, 4, 5}
	if len(resp.Anomalies) != len(wantIDs) {
		t.Fatalf("anomalies = %+v", resp.Anomalies)
	}
	for i, id := range wantIDs {
		if resp.Anomalies[i].ID != id {
			t.Errorf("anomalies[%d].ID = %d, want %d (order %+v)", i, resp.Anomalies[i].ID, id, resp.Anomalies)
		}
	}
	wantProjects := []string{"owner/other", "example/app", "example/app", "owner/other", "owner/other"}
	for i, want := range wantProjects {
		if resp.Anomalies[i].Project != want {
			t.Errorf("anomalies[%d].Project = %q, want %q", i, resp.Anomalies[i].Project, want)
		}
	}
	byID := make(map[reconcile.AnomalyID]anomalyEntry, len(resp.Anomalies))
	for _, entry := range resp.Anomalies {
		byID[entry.ID] = entry
	}
	if byID[5].Kind != reconcile.KindExternalUnreadable || byID[5].Item != nil {
		t.Errorf("anomaly 5 = %+v", byID[5])
	}
	dataAssertStrings(t, "anomaly 5 recipients", byID[5].Recipients, []string{"engineer-2"})
	if byID[4].Item != nil || len(byID[4].Recipients) != 0 {
		t.Errorf("anomaly 4 = %+v", byID[4])
	}
	if byID[3].Item == nil {
		t.Fatal("anomaly 3 item = nil")
	}
	dataAssertItem(t, "anomaly 3 item", *byID[3].Item, itemView{
		ID: 50, Kind: ledger.KindUnit, Title: "Matching unit", Issue: dataStrPtr("example/app#50"), Status: "Completed",
	})
	dataAssertStrings(t, "anomaly 3 recipients", byID[3].Recipients, []string{"architect", "engineer-1"})
	dataAssertTime(t, "anomaly 1 since", byID[1].Since, dataNow.Add(-3*time.Hour))

	if len(f.rec.currentProjects) != 1 || len(f.rec.currentItems) != 1 || f.rec.currentItems[0] != nil {
		t.Errorf("Current calls = %v / %v", f.rec.currentProjects, f.rec.currentItems)
	}
}

// TestDataAnomalySummary checks anomaly history windows, recurrence, dismissal
// reasons, improvement signals, and active anomaly details.
func TestDataAnomalySummary(t *testing.T) {
	t.Parallel()

	t.Run("windows kinds reasons and details", func(t *testing.T) {
		t.Parallel()

		now := dataNow
		app := external.Project{ID: 1, Name: "example/app"}
		other := external.Project{ID: 2, Name: "owner/other"}
		f := dataNewFixture(t, []external.Project{app, other})
		item50 := ledger.ItemID(50)
		f.led.items = []ledger.Item{{
			ID: 50, Project: app.ID, Kind: ledger.KindUnit, Title: "unit 50", Issue: 50,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: now.Add(-time.Hour),
		}}
		shortStart := now.Add(-7 * 24 * time.Hour)
		longStart := now.Add(-30 * 24 * time.Hour)
		oldRaised := now.Add(-40 * 24 * time.Hour)
		makeRecord := func(id reconcile.AnomalyID, kind reconcile.Kind, item *ledger.ItemID, raised, dismissed, cleared time.Time, reason string) reconcile.AnomalyRecord {
			return reconcile.AnomalyRecord{
				ID: id, Kind: kind, Item: item, Text: "text",
				RaisedAt: raised, DismissedAt: dismissed, ClearedAt: cleared, DismissReason: reason,
			}
		}
		f.rec.history = map[external.ProjectID][]reconcile.AnomalyRecord{
			app.ID: {
				makeRecord(1, reconcile.KindOverdue, nil, shortStart, time.Time{}, time.Time{}, ""),
				makeRecord(2, reconcile.KindOverdue, nil, now.Add(-36*time.Hour), time.Time{}, time.Time{}, ""),
				makeRecord(3, reconcile.KindOverdue, nil, shortStart.Add(-time.Nanosecond), time.Time{}, time.Time{}, ""),
				makeRecord(4, reconcile.KindRefLeftBehind, nil, longStart, time.Time{}, time.Time{}, ""),
				makeRecord(5, reconcile.KindRefLeftBehind, nil, longStart.Add(-time.Nanosecond), time.Time{}, time.Time{}, ""),
				makeRecord(6, reconcile.KindIssueUnrecorded, nil, now, time.Time{}, time.Time{}, ""),
				makeRecord(7, reconcile.KindOverdue, &item50, now.Add(-3*time.Hour), now.Add(-time.Hour), time.Time{}, "known upstream"),
				makeRecord(8, reconcile.KindOverdue, &item50, now.Add(-30*time.Minute), now.Add(-10*time.Minute), time.Time{}, "known upstream"),
				makeRecord(9, reconcile.KindIssueUnrecorded, &item50, now.Add(-20*time.Minute), time.Time{}, time.Time{}, ""),
				makeRecord(10, reconcile.KindRefUnrecorded, nil, oldRaised, time.Time{}, now.Add(-2*time.Hour), ""),
				makeRecord(11, reconcile.KindCommitMismatch, nil, oldRaised, now.Add(-10*24*time.Hour), now.Add(-2*time.Hour), "old dismissed"),
				makeRecord(12, reconcile.KindPreviousMismatch, nil, now.Add(-2*time.Hour), now.Add(-time.Hour), now.Add(-30*time.Minute), "known upstream"),
				makeRecord(13, reconcile.KindRulesInvalid, nil, now.Add(-3*time.Hour), now.Add(-2*time.Hour), time.Time{}, "alpha reason"),
				makeRecord(14, reconcile.KindOriginConflict, nil, now.Add(-3*time.Hour), now.Add(-2*time.Hour), time.Time{}, "beta reason"),
				makeRecord(15, reconcile.KindOriginUnrecorded, nil, oldRaised, now.Add(-10*24*time.Hour), time.Time{}, "old repeated"),
				makeRecord(16, reconcile.KindOriginUnrecorded, nil, oldRaised, now.Add(-9*24*time.Hour), time.Time{}, "old repeated"),
				makeRecord(18, reconcile.KindOverdue, &item50, now.Add(-time.Hour), time.Time{}, time.Time{}, ""),
			},
			other.ID: {
				makeRecord(30, reconcile.KindOverdue, nil, now.Add(-2*time.Hour), now.Add(-time.Hour), time.Time{}, "other reason"),
			},
		}
		f.rec.anomalies = []reconcile.Anomaly{
			{ID: 18, Project: app.ID, Kind: reconcile.KindOverdue, Item: &item50, Text: "overdue", Since: now.Add(-time.Hour)},
			{ID: 6, Project: app.ID, Kind: reconcile.KindIssueUnrecorded, Text: "issue", Since: now},
			{ID: 30, Project: other.ID, Kind: reconcile.KindOverdue, Text: "other", Since: now.Add(-2 * time.Hour)},
		}

		resp := f.readOK(t, app.Name)
		if len(f.rec.historyCalls) != 1 {
			t.Fatalf("History calls = %+v, want one", f.rec.historyCalls)
		}
		call := f.rec.historyCalls[0]
		if call.project != app.ID || !call.from.Equal(longStart) || !call.to.Equal(now.Add(time.Nanosecond)) {
			t.Errorf("History call = %+v, want project %d from %v to %v", call, app.ID, longStart, now.Add(time.Nanosecond))
		}

		want := anomalySummary{
			Active: 2,
			Windows: anomalyWindows{
				Days1: anomalyWindow{
					Raised: 8, Cleared: 2, Dismissed: 5, Recurring: 2,
					ByKind: wireSlice[anomalyKindSummary]{
						{Kind: reconcile.KindCommitMismatch, Cleared: 1},
						{Kind: reconcile.KindIssueUnrecorded, Raised: 2},
						{Kind: reconcile.KindOriginConflict, Raised: 1, Dismissed: 1},
						{Kind: reconcile.KindOverdue, Raised: 3, Dismissed: 2, Recurring: 2},
						{Kind: reconcile.KindPreviousMismatch, Raised: 1, Dismissed: 1},
						{Kind: reconcile.KindRefUnrecorded, Cleared: 1},
						{Kind: reconcile.KindRulesInvalid, Raised: 1, Dismissed: 1},
					},
					TopDismissReasons: wireSlice[anomalyReasonSummary]{
						{Reason: "known upstream", ReasonHTML: "known upstream", Dismissed: 3, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOverdue, reconcile.KindPreviousMismatch}},
						{Reason: "alpha reason", ReasonHTML: "alpha reason", Dismissed: 1, Kinds: wireSlice[reconcile.Kind]{reconcile.KindRulesInvalid}},
						{Reason: "beta reason", ReasonHTML: "beta reason", Dismissed: 1, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOriginConflict}},
					},
				},
				Days7: anomalyWindow{
					Raised: 10, Cleared: 2, Dismissed: 5, Recurring: 4,
					ByKind: wireSlice[anomalyKindSummary]{
						{Kind: reconcile.KindCommitMismatch, Cleared: 1},
						{Kind: reconcile.KindIssueUnrecorded, Raised: 2},
						{Kind: reconcile.KindOriginConflict, Raised: 1, Dismissed: 1},
						{Kind: reconcile.KindOverdue, Raised: 5, Dismissed: 2, Recurring: 4},
						{Kind: reconcile.KindPreviousMismatch, Raised: 1, Dismissed: 1},
						{Kind: reconcile.KindRefUnrecorded, Cleared: 1},
						{Kind: reconcile.KindRulesInvalid, Raised: 1, Dismissed: 1},
					},
					TopDismissReasons: wireSlice[anomalyReasonSummary]{
						{Reason: "known upstream", ReasonHTML: "known upstream", Dismissed: 3, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOverdue, reconcile.KindPreviousMismatch}},
						{Reason: "alpha reason", ReasonHTML: "alpha reason", Dismissed: 1, Kinds: wireSlice[reconcile.Kind]{reconcile.KindRulesInvalid}},
						{Reason: "beta reason", ReasonHTML: "beta reason", Dismissed: 1, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOriginConflict}},
					},
				},
				Days30: anomalyWindow{
					Raised: 12, Cleared: 1, Dismissed: 8, Recurring: 5,
					ByKind: wireSlice[anomalyKindSummary]{
						{Kind: reconcile.KindCommitMismatch, Dismissed: 1},
						{Kind: reconcile.KindIssueUnrecorded, Raised: 2},
						{Kind: reconcile.KindOriginConflict, Raised: 1, Dismissed: 1},
						{Kind: reconcile.KindOriginUnrecorded, Dismissed: 2},
						{Kind: reconcile.KindOverdue, Raised: 6, Dismissed: 2, Recurring: 4},
						{Kind: reconcile.KindPreviousMismatch, Raised: 1, Dismissed: 1},
						{Kind: reconcile.KindRefLeftBehind, Raised: 1, Recurring: 1},
						{Kind: reconcile.KindRefUnrecorded, Cleared: 1},
						{Kind: reconcile.KindRulesInvalid, Raised: 1, Dismissed: 1},
					},
					TopDismissReasons: wireSlice[anomalyReasonSummary]{
						{Reason: "known upstream", ReasonHTML: "known upstream", Dismissed: 3, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOverdue, reconcile.KindPreviousMismatch}},
						{Reason: "old repeated", ReasonHTML: "old repeated", Dismissed: 2, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOriginUnrecorded}},
						{Reason: "alpha reason", ReasonHTML: "alpha reason", Dismissed: 1, Kinds: wireSlice[reconcile.Kind]{reconcile.KindRulesInvalid}},
						{Reason: "beta reason", ReasonHTML: "beta reason", Dismissed: 1, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOriginConflict}},
						{Reason: "old dismissed", ReasonHTML: "old dismissed", Dismissed: 1, Kinds: wireSlice[reconcile.Kind]{reconcile.KindCommitMismatch}},
					},
				},
			},
			ImprovementSignals: wireSlice[anomalyImprovementSignal]{
				{
					Reason: "known upstream", ReasonHTML: "known upstream", Dismissed: 3,
					Kinds:  wireSlice[reconcile.Kind]{reconcile.KindOverdue, reconcile.KindPreviousMismatch},
					LastAt: clock.Local(now.Add(-10 * time.Minute)),
				},
				{
					Reason: "old repeated", ReasonHTML: "old repeated", Dismissed: 2,
					Kinds:  wireSlice[reconcile.Kind]{reconcile.KindOriginUnrecorded},
					LastAt: clock.Local(now.Add(-9 * 24 * time.Hour)),
				},
			},
			ActiveDetails: wireSlice[anomalyActiveDetail]{
				{ID: 6},
				{ID: 18, Recurrence: 1, RelatedDismissReason: "known upstream", RelatedDismissReasonHTML: "known upstream", RelatedDismissCount: 2, ImprovementReason: "known upstream", ImprovementReasonHTML: "known upstream", ImprovementDismissed: 3},
			},
		}
		if !reflect.DeepEqual(resp.AnomalySummary, want) {
			t.Errorf("anomaly summary mismatch\n got: %#v\nwant: %#v", resp.AnomalySummary, want)
		}

		all := f.readOK(t, "")
		if len(f.rec.historyCalls) != 3 {
			t.Fatalf("History calls after all-project read = %+v, want project plus two more", f.rec.historyCalls)
		}
		if all.AnomalySummary.Active != 3 {
			t.Errorf("all active = %d, want 3", all.AnomalySummary.Active)
		}
		if got := all.AnomalySummary.Windows.Days7; got.Raised != 11 || got.Cleared != 2 || got.Dismissed != 6 || got.Recurring != 4 {
			t.Errorf("all 7d summary = %+v, want raised 11 cleared 2 dismissed 6 recurring 4", got)
		}
		if got := all.AnomalySummary.Windows.Days30; got.Raised != 13 || got.Cleared != 1 || got.Dismissed != 9 || got.Recurring != 5 {
			t.Errorf("all 30d summary = %+v, want raised 13 cleared 1 dismissed 9 recurring 5", got)
		}
		wantAllDetails := wireSlice[anomalyActiveDetail]{
			{ID: 6},
			{ID: 18, Recurrence: 1, RelatedDismissReason: "known upstream", RelatedDismissReasonHTML: "known upstream", RelatedDismissCount: 2, ImprovementReason: "known upstream", ImprovementReasonHTML: "known upstream", ImprovementDismissed: 3},
			{ID: 30, RelatedDismissReason: "other reason", RelatedDismissReasonHTML: "other reason", RelatedDismissCount: 1, ImprovementReason: "known upstream", ImprovementReasonHTML: "known upstream", ImprovementDismissed: 3},
		}
		if !reflect.DeepEqual(all.AnomalySummary.ActiveDetails, wantAllDetails) {
			t.Errorf("all active details = %#v, want %#v", all.AnomalySummary.ActiveDetails, wantAllDetails)
		}
	})

	t.Run("top dismiss reasons limit", func(t *testing.T) {
		t.Parallel()

		now := dataNow
		app := external.Project{ID: 1, Name: "example/app"}
		f := dataNewFixture(t, []external.Project{app})
		raised := now.Add(-2 * time.Hour)
		dismissed := now.Add(-time.Hour)
		records := []reconcile.AnomalyRecord{
			{ID: 1, Kind: reconcile.KindOverdue, RaisedAt: raised, DismissedAt: dismissed, DismissReason: "a"},
			{ID: 2, Kind: reconcile.KindRulesInvalid, RaisedAt: raised, DismissedAt: dismissed, DismissReason: "a"},
			{ID: 3, Kind: reconcile.KindPreviousMismatch, RaisedAt: raised, DismissedAt: dismissed, DismissReason: "b"},
			{ID: 4, Kind: reconcile.KindCommitMismatch, RaisedAt: raised, DismissedAt: dismissed, DismissReason: "b"},
			{ID: 5, Kind: reconcile.KindOverdue, RaisedAt: raised, DismissedAt: dismissed, DismissReason: "c"},
			{ID: 6, Kind: reconcile.KindOverdue, RaisedAt: raised, DismissedAt: dismissed, DismissReason: "d"},
			{ID: 7, Kind: reconcile.KindOverdue, RaisedAt: raised, DismissedAt: dismissed, DismissReason: "e"},
			{ID: 8, Kind: reconcile.KindOverdue, RaisedAt: raised, DismissedAt: dismissed, DismissReason: "f"},
		}
		f.rec.history = map[external.ProjectID][]reconcile.AnomalyRecord{app.ID: records}

		resp := f.readOK(t, app.Name)
		wantReasons := wireSlice[anomalyReasonSummary]{
			{Reason: "a", ReasonHTML: "a", Dismissed: 2, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOverdue, reconcile.KindRulesInvalid}},
			{Reason: "b", ReasonHTML: "b", Dismissed: 2, Kinds: wireSlice[reconcile.Kind]{reconcile.KindCommitMismatch, reconcile.KindPreviousMismatch}},
			{Reason: "c", ReasonHTML: "c", Dismissed: 1, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOverdue}},
			{Reason: "d", ReasonHTML: "d", Dismissed: 1, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOverdue}},
			{Reason: "e", ReasonHTML: "e", Dismissed: 1, Kinds: wireSlice[reconcile.Kind]{reconcile.KindOverdue}},
		}
		if !reflect.DeepEqual(resp.AnomalySummary.Windows.Days7.TopDismissReasons, wantReasons) {
			t.Errorf("top reasons = %#v, want %#v", resp.AnomalySummary.Windows.Days7.TopDismissReasons, wantReasons)
		}
		wantSignals := wireSlice[anomalyImprovementSignal]{
			{
				Reason: "a", ReasonHTML: "a", Dismissed: 2,
				Kinds:  wireSlice[reconcile.Kind]{reconcile.KindOverdue, reconcile.KindRulesInvalid},
				LastAt: clock.Local(dismissed),
			},
			{
				Reason: "b", ReasonHTML: "b", Dismissed: 2,
				Kinds:  wireSlice[reconcile.Kind]{reconcile.KindCommitMismatch, reconcile.KindPreviousMismatch},
				LastAt: clock.Local(dismissed),
			},
		}
		if !reflect.DeepEqual(resp.AnomalySummary.ImprovementSignals, wantSignals) {
			t.Errorf("improvement signals = %#v, want %#v", resp.AnomalySummary.ImprovementSignals, wantSignals)
		}
	})

	t.Run("one day window bounds", func(t *testing.T) {
		t.Parallel()

		app := external.Project{ID: 1, Name: "example/app"}
		f := dataNewFixture(t, []external.Project{app})
		dayStart := dataNow.Add(-24 * time.Hour)
		f.rec.history = map[external.ProjectID][]reconcile.AnomalyRecord{
			app.ID: {
				{ID: 1, Kind: reconcile.KindOverdue, RaisedAt: dayStart},
				{ID: 2, Kind: reconcile.KindOverdue, RaisedAt: dayStart.Add(-time.Nanosecond)},
				{ID: 3, Kind: reconcile.KindOverdue, RaisedAt: dataNow},
			},
		}

		resp := f.readOK(t, app.Name)
		raw, err := json.Marshal(resp.AnomalySummary.Windows)
		if err != nil {
			t.Fatalf("marshal windows: %v", err)
		}
		var windows map[string]anomalyWindow
		if err := json.Unmarshal(raw, &windows); err != nil {
			t.Fatalf("unmarshal windows %s: %v", raw, err)
		}
		keys := make([]string, 0, len(windows))
		for key := range windows {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if want := []string{"1d", "30d", "7d"}; !reflect.DeepEqual(keys, want) {
			t.Fatalf("window keys = %v, want %v", keys, want)
		}
		wantDay := anomalyWindow{
			Raised: 2, Recurring: 2,
			ByKind:            wireSlice[anomalyKindSummary]{{Kind: reconcile.KindOverdue, Raised: 2, Recurring: 2}},
			TopDismissReasons: wireSlice[anomalyReasonSummary]{},
		}
		if !reflect.DeepEqual(windows["1d"], wantDay) {
			t.Errorf("1d window = %#v, want %#v", windows["1d"], wantDay)
		}
		wantLonger := anomalyWindow{
			Raised: 3, Recurring: 2,
			ByKind:            wireSlice[anomalyKindSummary]{{Kind: reconcile.KindOverdue, Raised: 3, Recurring: 2}},
			TopDismissReasons: wireSlice[anomalyReasonSummary]{},
		}
		for _, key := range []string{"7d", "30d"} {
			if !reflect.DeepEqual(windows[key], wantLonger) {
				t.Errorf("%s window = %#v, want %#v", key, windows[key], wantLonger)
			}
		}
	})

	t.Run("recurrence ordering", func(t *testing.T) {
		t.Parallel()

		app := external.Project{ID: 1, Name: "example/app"}
		other := external.Project{ID: 2, Name: "owner/other"}
		f := dataNewFixture(t, []external.Project{app, other})
		item50 := ledger.ItemID(50)
		at := dataNow.Add(-time.Hour)
		f.rec.history = map[external.ProjectID][]reconcile.AnomalyRecord{
			app.ID: {
				{ID: 10, Kind: reconcile.KindOverdue, RaisedAt: at},
				{ID: 11, Kind: reconcile.KindOverdue, RaisedAt: at},
				{ID: 12, Kind: reconcile.KindOverdue, Item: &item50, RaisedAt: at},
				{ID: 13, Kind: reconcile.KindRulesInvalid, RaisedAt: at},
			},
			other.ID: {
				{ID: 14, Kind: reconcile.KindOverdue, RaisedAt: at},
			},
		}

		resp := f.readOK(t, "")
		if resp.AnomalySummary.Active != 0 {
			t.Errorf("active = %d, want 0", resp.AnomalySummary.Active)
		}
		for name, window := range map[string]anomalyWindow{
			"1d":  resp.AnomalySummary.Windows.Days1,
			"7d":  resp.AnomalySummary.Windows.Days7,
			"30d": resp.AnomalySummary.Windows.Days30,
		} {
			if window.Raised != 5 || window.Recurring != 1 {
				t.Errorf("%s raised/recurring = %d/%d, want 5/1", name, window.Raised, window.Recurring)
			}
			wantKinds := wireSlice[anomalyKindSummary]{
				{Kind: reconcile.KindOverdue, Raised: 4, Recurring: 1},
				{Kind: reconcile.KindRulesInvalid, Raised: 1},
			}
			if !reflect.DeepEqual(window.ByKind, wantKinds) {
				t.Errorf("%s by kind = %#v, want %#v", name, window.ByKind, wantKinds)
			}
		}
	})

	t.Run("history error", func(t *testing.T) {
		t.Parallel()

		f := dataNewFixture(t, []external.Project{{ID: 1, Name: "example/app"}})
		sentinel := errors.New("fake failure: reconcile.History")
		f.rec.errHistory = sentinel
		_, err := f.tryRead(t, "example/app")
		if err == nil || !errors.Is(err, sentinel) || err.Error() != sentinel.Error() {
			t.Errorf("error = %v, want sentinel unchanged", err)
		}
	})
}

// TestDataFinishedAndDecisions checks the seven-day boundaries, withdrawn and
// reopened finished items, decision ordering, and the service decision author.
func TestDataFinishedAndDecisions(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{app, other})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	sevenDaysAgo := dataNow.Add(-7 * 24 * time.Hour)
	f.led.items = []ledger.Item{
		{
			ID: 101, Project: app.ID, Kind: ledger.KindUnit, Title: "Exactly seven days", Issue: 101,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: sevenDaysAgo, Ended: true, EndedAt: sevenDaysAgo,
		},
		{
			ID: 102, Project: app.ID, Kind: ledger.KindUnit, Title: "One second earlier", Issue: 102,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: sevenDaysAgo.Add(-time.Second), Ended: true, EndedAt: sevenDaysAgo.Add(-time.Second),
		},
		{
			ID: 103, Project: app.ID, Kind: ledger.KindUnit, Title: "Withdrawn", Issue: 103,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventWithdrawn,
			StatusAt: dataNow.Add(-2 * time.Hour), Ended: true, EndedAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 104, Project: other.ID, Kind: ledger.KindUnit, Title: "Other withdrawal", Issue: 104,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventWithdrawn,
			StatusAt: dataNow.Add(-3 * time.Hour), Ended: true, EndedAt: dataNow.Add(-3 * time.Hour),
		},
		{
			ID: 105, Project: other.ID, Kind: ledger.KindTask, Title: "Other task", Issue: 105,
			Owner: 1, Status: ledger.EventCompleted, StatusAt: dataNow.Add(-4 * time.Hour),
			Ended: true, EndedAt: dataNow.Add(-4 * time.Hour),
		},
		{
			ID: 106, Project: app.ID, Kind: ledger.KindUnit, Title: "Reopened", Issue: 106,
			Owner: 1, Assignee: 2, Dispatched: false, Status: ledger.EventReopened,
			StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 107, Project: app.ID, Kind: ledger.KindUnit, Title: "No issue", Issue: 0,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-5 * time.Hour), Ended: true, EndedAt: dataNow.Add(-5 * time.Hour),
		},
		{
			ID: 109, Project: app.ID, Kind: ledger.KindUnit, Title: "Same time one", Issue: 109,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-24 * time.Hour), Ended: true, EndedAt: dataNow.Add(-24 * time.Hour),
		},
		{
			ID: 108, Project: other.ID, Kind: ledger.KindUnit, Title: "Same time two", Issue: 108,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-24 * time.Hour), Ended: true, EndedAt: dataNow.Add(-24 * time.Hour),
		},
		{
			ID: 110, Project: app.ID, Kind: ledger.KindWorkItem, Title: "Finished work item", Issue: 110,
			Owner: 1, Status: ledger.EventCompleted, StatusAt: dataNow.Add(-90 * time.Minute),
			Ended: true, EndedAt: dataNow.Add(-90 * time.Minute),
		},
	}
	f.led.decisions = []ledger.Decision{
		{
			ID: 1, Project: app.ID, Item: 109, Question: "Seven-day boundary",
			Options: []string{"Yes", "No"}, Choice: "Yes", Reason: "Reason", Undo: "How to undo",
			By: 1, At: sevenDaysAgo,
		},
		{ID: 2, Project: app.ID, Question: "Too early", By: 1, At: sevenDaysAgo.Add(-time.Second)},
		{ID: 3, Project: other.ID, Question: "Other project", At: dataNow.Add(-time.Hour)},
		{
			ID: 4, Project: app.ID, Question: "Most recent", Options: []string{"A", "B"},
			Choice: "B", Reason: "R", Undo: "U", By: 2, At: dataNow.Add(-30 * time.Minute),
		},
		{ID: 6, Project: other.ID, Question: "Same time other", By: 1, At: dataNow.Add(-2 * time.Hour)},
		{ID: 7, Project: app.ID, Question: "Same time project", By: 1, At: dataNow.Add(-2 * time.Hour)},
	}

	resp := f.readOK(t, "")
	wantFinished := []struct {
		id      ledger.ItemID
		project string
		status  string
		ended   time.Time
	}{
		{103, "example/app", "Withdrawn", dataNow.Add(-2 * time.Hour)},
		{104, "owner/other", "Withdrawn", dataNow.Add(-3 * time.Hour)},
		{105, "owner/other", "Completed", dataNow.Add(-4 * time.Hour)},
		{107, "example/app", "Landed", dataNow.Add(-5 * time.Hour)},
		{109, "example/app", "Landed", dataNow.Add(-24 * time.Hour)},
		{108, "owner/other", "Landed", dataNow.Add(-24 * time.Hour)},
		{101, "example/app", "Landed", sevenDaysAgo},
	}
	if len(resp.Finished) != len(wantFinished) {
		t.Fatalf("finished = %+v", resp.Finished)
	}
	for i, want := range wantFinished {
		got := resp.Finished[i]
		if got.Item.ID != want.id || got.Project != want.project || got.Item.Status != want.status {
			t.Errorf("finished[%d] = %+v, want id=%d project=%s status=%s", i, got, want.id, want.project, want.status)
		}
		dataAssertTime(t, "finished ended_at", got.EndedAt, want.ended)
	}
	for _, entry := range resp.Finished {
		if entry.Item.ID == 102 || entry.Item.ID == 106 || entry.Item.ID == 110 {
			t.Errorf("finished contains excluded item %d", entry.Item.ID)
		}
	}
	var finished107 finishedEntry
	found107 := false
	for _, entry := range resp.Finished {
		if entry.Item.ID == 107 {
			finished107 = entry
			found107 = true
		}
	}
	if !found107 {
		t.Fatal("finished item 107 not listed")
	}
	dataAssertItem(t, "finished 107 item", finished107.Item, itemView{
		ID: 107, Kind: ledger.KindUnit, Title: "No issue", Issue: nil, Status: "Landed",
	})

	unit106 := dataFindUnit(t, resp.Active, 106)
	if unit106.SessionRole != sessionRoleOwner {
		t.Errorf("unit106 role = %q, want owner", unit106.SessionRole)
	}
	dataAssertPtrString(t, "unit106 session", unit106.Session, "architect")
	dataAssertItem(t, "unit106 item", unit106.Item, itemView{
		ID: 106, Kind: ledger.KindUnit, Title: "Reopened", Issue: dataStrPtr("example/app#106"), Status: "Reopened",
	})

	wantDecisions := []ledger.DecisionID{4, 3, 7, 6, 1}
	if len(resp.Decisions) != len(wantDecisions) {
		t.Fatalf("decisions = %+v", resp.Decisions)
	}
	for i, id := range wantDecisions {
		if resp.Decisions[i].ID != id {
			t.Errorf("decisions[%d].ID = %d, want %d", i, resp.Decisions[i].ID, id)
		}
	}
	byID := make(map[ledger.DecisionID]decisionEntry, len(resp.Decisions))
	for _, entry := range resp.Decisions {
		byID[entry.ID] = entry
	}
	if byID[1].Item == nil {
		t.Fatal("decision 1 item = nil")
	}
	dataAssertItem(t, "decision 1 item", *byID[1].Item, itemView{
		ID: 109, Kind: ledger.KindUnit, Title: "Same time one", Issue: dataStrPtr("example/app#109"), Status: "Landed",
	})
	dataAssertStrings(t, "decision 1 options", byID[1].Options, []string{"Yes", "No"})
	dataAssertTime(t, "decision 1 at", byID[1].At, sevenDaysAgo)
	if byID[1].Choice != "Yes" || byID[1].Reason != "Reason" || byID[1].Undo != "How to undo" || byID[1].By != "architect" {
		t.Errorf("decision 1 = %+v", byID[1])
	}
	if byID[3].By != "service" || byID[3].Item != nil || len(byID[3].Options) != 0 {
		t.Errorf("decision 3 = %+v", byID[3])
	}
	if byID[4].By != "engineer" || byID[4].Choice != "B" || byID[4].Reason != "R" || byID[4].Undo != "U" {
		t.Errorf("decision 4 = %+v", byID[4])
	}
	for _, entry := range resp.Decisions {
		if entry.Category != "agent" {
			t.Errorf("decision %d category = %q, want agent", entry.ID, entry.Category)
		}
		if entry.DismissAnomalyIDs == nil || len(entry.DismissAnomalyIDs) != 0 {
			t.Errorf("decision %d dismiss_anomaly_ids = %#v, want empty non-nil", entry.ID, entry.DismissAnomalyIDs)
		}
	}

	for _, filter := range f.led.listFilters {
		if filter.Ended != nil && *filter.Ended && filter.EndedUntil.IsZero() {
			if !filter.EndedSince.Equal(sevenDaysAgo) {
				t.Errorf("finished filter EndedSince = %v, want %v", filter.EndedSince, sevenDaysAgo)
			}
			if !reflect.DeepEqual(filter.Kinds, []ledger.Kind{ledger.KindTask, ledger.KindUnit}) {
				t.Errorf("finished filter Kinds = %v, want tasks and units", filter.Kinds)
			}
		}
	}
	for _, filter := range f.led.decisionFilters {
		if !filter.Since.Equal(sevenDaysAgo) {
			t.Errorf("decision filter Since = %v, want %v", filter.Since, sevenDaysAgo)
		}
	}
}

// TestDataFinishedTask checks that finished units carry their owning task even
// when the task ended outside the finished window, and finished tasks and
// parentless units have no task.
func TestDataFinishedTask(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	oldEnded := dataNow.Add(-30 * 24 * time.Hour)
	f.led.items = []ledger.Item{
		{
			ID: 10, Project: app.ID, Kind: ledger.KindTask, Title: "open parent", Issue: 10,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 20, Project: app.ID, Kind: ledger.KindTask, Title: "old ended parent", Issue: 20,
			Owner: 1, Status: ledger.EventCompleted, StatusAt: oldEnded,
			Ended: true, EndedAt: oldEnded,
		},
		{
			ID: 30, Project: app.ID, Kind: ledger.KindTask, Title: "recent ended task", Issue: 30,
			Owner: 1, Status: ledger.EventCompleted, StatusAt: dataNow.Add(-90 * time.Minute),
			Ended: true, EndedAt: dataNow.Add(-90 * time.Minute),
		},
		{
			ID: 11, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "unit under open task", Issue: 11,
			Owner: 1, Assignee: 1, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-time.Hour), Ended: true, EndedAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 12, Parent: 20, Project: app.ID, Kind: ledger.KindUnit, Title: "unit under old ended task", Issue: 12,
			Owner: 1, Assignee: 1, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-2 * time.Hour), Ended: true, EndedAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 13, Parent: 30, Project: app.ID, Kind: ledger.KindUnit, Title: "unit under recent ended task", Issue: 13,
			Owner: 1, Assignee: 1, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-3 * time.Hour), Ended: true, EndedAt: dataNow.Add(-3 * time.Hour),
		},
		{
			ID: 14, Project: app.ID, Kind: ledger.KindUnit, Title: "unit without task", Issue: 14,
			Owner: 1, Assignee: 1, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-4 * time.Hour), Ended: true, EndedAt: dataNow.Add(-4 * time.Hour),
		},
	}
	f.led.summaries = map[ledger.ItemID]string{10: "1 unit"}

	resp := f.readOK(t, "")
	wantIDs := []ledger.ItemID{11, 30, 12, 13, 14}
	if len(resp.Finished) != len(wantIDs) {
		t.Fatalf("finished = %+v, want ids %v", resp.Finished, wantIDs)
	}
	byID := make(map[ledger.ItemID]finishedEntry, len(resp.Finished))
	for i, id := range wantIDs {
		if resp.Finished[i].Item.ID != id {
			t.Errorf("finished[%d].Item.ID = %d, want %d", i, resp.Finished[i].Item.ID, id)
		}
		byID[resp.Finished[i].Item.ID] = resp.Finished[i]
	}

	wantTasks := map[ledger.ItemID]*itemView{
		11: {ID: 10, Kind: ledger.KindTask, Title: "open parent", Issue: dataStrPtr("example/app#10"), Status: "Created"},
		12: {ID: 20, Kind: ledger.KindTask, Title: "old ended parent", Issue: dataStrPtr("example/app#20"), Status: "Completed"},
		13: {ID: 30, Kind: ledger.KindTask, Title: "recent ended task", Issue: dataStrPtr("example/app#30"), Status: "Completed"},
	}
	for id, want := range wantTasks {
		entry := byID[id]
		if entry.Task == nil {
			t.Fatalf("finished unit %d task = nil, want %+v", id, want)
		}
		dataAssertItem(t, "finished task", *entry.Task, *want)
	}
	if byID[30].Task != nil || byID[14].Task != nil {
		t.Errorf("finished task/unit task = %+v / %+v, want nil", byID[30].Task, byID[14].Task)
	}
	if len(f.led.getCalls) != 0 {
		t.Errorf("Get calls = %v, want none", f.led.getCalls)
	}
	if len(f.led.getManyCalls) != 1 {
		t.Fatalf("GetMany calls = %+v, want one", f.led.getManyCalls)
	}
	if got, want := dataSortedIDs(dataRequestedIDs(f.led.getManyCalls)), []ledger.ItemID{20}; !reflect.DeepEqual(got, want) {
		t.Errorf("GetMany ids = %v, want %v", got, want)
	}

	warm := f.readOK(t, "")
	if !reflect.DeepEqual(warm.Finished, resp.Finished) {
		t.Errorf("cached finished = %+v, want %+v", warm.Finished, resp.Finished)
	}
}

// TestDataDecisionSourceAndCorrection checks that decisions carry their source
// and correction time, with uncorrected decisions left null and corrected ones
// converted to local time.
func TestDataDecisionSourceAndCorrection(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{app, other})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	f.led.items = []ledger.Item{{
		ID: 109, Project: app.ID, Kind: ledger.KindUnit, Title: "Same time one", Issue: 109,
		Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
		StatusAt: dataNow.Add(-24 * time.Hour), Ended: true, EndedAt: dataNow.Add(-24 * time.Hour),
	}}
	correctedAt := time.Date(2026, 12, 17, 8, 45, 0, 0, time.UTC)
	f.led.decisions = []ledger.Decision{
		{
			ID: 10, Project: app.ID, Item: 109, Question: "Session decision",
			Options: []string{"A", "B"}, Choice: "A", Reason: "R", Undo: "U",
			By: 1, At: dataNow.Add(-2 * time.Hour), Source: "session",
		},
		{
			ID: 11, Project: app.ID, Question: "User decision",
			Choice: "B", By: 2, At: dataNow.Add(-time.Hour),
			Source: "user", CorrectedAt: correctedAt,
		},
		{
			ID: 12, Project: other.ID, Question: "Other decision",
			By: 0, At: dataNow.Add(-90 * time.Minute), Source: "session",
		},
	}

	resp := f.readOK(t, "")
	if len(resp.Decisions) != 3 {
		t.Fatalf("decisions = %+v", resp.Decisions)
	}
	wantOrder := []ledger.DecisionID{11, 12, 10}
	for i, id := range wantOrder {
		if resp.Decisions[i].ID != id {
			t.Errorf("decisions[%d].ID = %d, want %d", i, resp.Decisions[i].ID, id)
		}
	}
	byID := make(map[ledger.DecisionID]decisionEntry, len(resp.Decisions))
	for _, entry := range resp.Decisions {
		byID[entry.ID] = entry
	}

	sessionDecision := byID[10]
	if sessionDecision.Source != "session" || sessionDecision.CorrectedAt != nil {
		t.Errorf("decision 10 source/correction = %q/%v, want session/nil", sessionDecision.Source, sessionDecision.CorrectedAt)
	}
	if sessionDecision.Category != "agent" {
		t.Errorf("decision 10 category = %q, want agent", sessionDecision.Category)
	}
	if sessionDecision.DismissAnomalyIDs == nil || len(sessionDecision.DismissAnomalyIDs) != 0 {
		t.Errorf("decision 10 dismiss_anomaly_ids = %#v, want empty non-nil", sessionDecision.DismissAnomalyIDs)
	}
	if sessionDecision.Choice != "A" || sessionDecision.Reason != "R" || sessionDecision.Undo != "U" || sessionDecision.By != "architect" {
		t.Errorf("decision 10 = %+v", sessionDecision)
	}
	dataAssertStrings(t, "decision 10 options", sessionDecision.Options, []string{"A", "B"})
	dataAssertTime(t, "decision 10 at", sessionDecision.At, dataNow.Add(-2*time.Hour))
	if sessionDecision.Item == nil {
		t.Fatal("decision 10 item = nil")
	}
	dataAssertItem(t, "decision 10 item", *sessionDecision.Item, itemView{
		ID: 109, Kind: ledger.KindUnit, Title: "Same time one", Issue: dataStrPtr("example/app#109"), Status: "Landed",
	})

	userDecision := byID[11]
	if userDecision.Source != "user" || userDecision.Choice != "B" || userDecision.By != "engineer" {
		t.Errorf("decision 11 = %+v", userDecision)
	}
	if userDecision.Category != "user" {
		t.Errorf("decision 11 category = %q, want user", userDecision.Category)
	}
	if userDecision.DismissAnomalyIDs == nil || len(userDecision.DismissAnomalyIDs) != 0 {
		t.Errorf("decision 11 dismiss_anomaly_ids = %#v, want empty non-nil", userDecision.DismissAnomalyIDs)
	}
	if userDecision.Options == nil || len(userDecision.Options) != 0 {
		t.Errorf("decision 11 options = %#v, want empty non-nil", userDecision.Options)
	}
	if userDecision.Reason != "" || userDecision.Undo != "" || userDecision.Item != nil {
		t.Errorf("decision 11 = %+v, want empty reason and undo and nil item", userDecision)
	}
	dataAssertPtrTime(t, "decision 11 corrected_at", userDecision.CorrectedAt, correctedAt)
	dataAssertTime(t, "decision 11 at", userDecision.At, dataNow.Add(-time.Hour))

	otherDecision := byID[12]
	if otherDecision.Source != "session" || otherDecision.By != "service" || otherDecision.CorrectedAt != nil {
		t.Errorf("decision 12 = %+v", otherDecision)
	}
	if otherDecision.Category != "agent" {
		t.Errorf("decision 12 category = %q, want agent", otherDecision.Category)
	}
	if otherDecision.DismissAnomalyIDs == nil || len(otherDecision.DismissAnomalyIDs) != 0 {
		t.Errorf("decision 12 dismiss_anomaly_ids = %#v, want empty non-nil", otherDecision.DismissAnomalyIDs)
	}
	dataAssertTime(t, "decision 12 at", otherDecision.At, dataNow.Add(-90*time.Minute))

	one := f.readOK(t, "example/app")
	if len(one.Decisions) != 2 || one.Decisions[0].ID != 11 || one.Decisions[1].ID != 10 {
		t.Fatalf("example/app decisions = %+v, want [11 10]", one.Decisions)
	}

	encoded, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	var raw struct {
		Decisions []struct {
			ID                ledger.DecisionID `json:"id"`
			Source            string            `json:"source"`
			Options           json.RawMessage   `json:"options"`
			Reason            string            `json:"reason"`
			Undo              string            `json:"undo"`
			By                string            `json:"by"`
			CorrectedAt       json.RawMessage   `json:"corrected_at"`
			Category          string            `json:"category"`
			DismissAnomalyIDs json.RawMessage   `json:"dismiss_anomaly_ids"`
		} `json:"decisions"`
	}
	if err := json.Unmarshal(encoded, &raw); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(raw.Decisions) != 3 {
		t.Fatalf("raw decisions = %d, want 3", len(raw.Decisions))
	}
	rawByID := make(map[ledger.DecisionID]int, len(raw.Decisions))
	for i, entry := range raw.Decisions {
		rawByID[entry.ID] = i
	}
	rawSession := raw.Decisions[rawByID[10]]
	if string(rawSession.CorrectedAt) != "null" {
		t.Errorf("decision 10 corrected_at JSON = %s, want null", rawSession.CorrectedAt)
	}
	if rawSession.Source != "session" || rawSession.By != "architect" ||
		rawSession.Reason != "R" || rawSession.Undo != "U" {
		t.Errorf("decision 10 raw = %+v", rawSession)
	}
	if string(rawSession.Options) != `["A","B"]` {
		t.Errorf("decision 10 options JSON = %s, want [\"A\",\"B\"]", rawSession.Options)
	}
	if rawSession.Category != "agent" || string(rawSession.DismissAnomalyIDs) != "[]" {
		t.Errorf("decision 10 category/ids JSON = %q/%s, want agent/[]", rawSession.Category, rawSession.DismissAnomalyIDs)
	}
	rawUser := raw.Decisions[rawByID[11]]
	var correctedText string
	if err := json.Unmarshal(rawUser.CorrectedAt, &correctedText); err != nil {
		t.Fatalf("unmarshal corrected_at: %v", err)
	}
	wantCorrected := clock.Local(correctedAt).Format(time.RFC3339)
	if correctedText != wantCorrected {
		t.Errorf("decision 11 corrected_at JSON = %q, want %q", correctedText, wantCorrected)
	}
	if rawUser.Source != "user" || rawUser.By != "engineer" || rawUser.Reason != "" || rawUser.Undo != "" {
		t.Errorf("decision 11 raw = %+v", rawUser)
	}
	if string(rawUser.Options) != "[]" {
		t.Errorf("decision 11 options JSON = %s, want []", rawUser.Options)
	}
	if rawUser.Category != "user" || string(rawUser.DismissAnomalyIDs) != "[]" {
		t.Errorf("decision 11 category/ids JSON = %q/%s, want user/[]", rawUser.Category, rawUser.DismissAnomalyIDs)
	}
	rawOther := raw.Decisions[rawByID[12]]
	if string(rawOther.CorrectedAt) != "null" {
		t.Errorf("decision 12 corrected_at JSON = %s, want null", rawOther.CorrectedAt)
	}
	if rawOther.Category != "agent" || string(rawOther.DismissAnomalyIDs) != "[]" {
		t.Errorf("decision 12 category/ids JSON = %q/%s, want agent/[]", rawOther.Category, rawOther.DismissAnomalyIDs)
	}
}

// TestDataDecisionClassification checks decision categories and dismissed
// anomaly IDs derived from the reconcile history records.
func TestDataDecisionClassification(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{app, other})
	f.led.decisions = []ledger.Decision{
		{ID: 10, Project: app.ID, Question: "User choice", Source: "user", At: dataNow.Add(-time.Hour)},
		{ID: 20, Project: app.ID, Question: "Dismisses anomalies", Source: "session", At: dataNow.Add(-2 * time.Hour)},
		{ID: 30, Project: app.ID, Question: "Mentions decision 20 and anomaly 41", Source: "session", At: dataNow.Add(-3 * time.Hour)},
		{ID: 40, Project: other.ID, Question: "Other dismiss", Source: "session", At: dataNow.Add(-4 * time.Hour)},
	}
	at := dataNow.Add(-time.Hour)
	f.rec.history = map[external.ProjectID][]reconcile.AnomalyRecord{
		app.ID: {
			{ID: 42, Kind: reconcile.KindOverdue, RaisedAt: at, DismissedAt: at, DismissReason: "known", DismissDecision: 20},
			{ID: 41, Kind: reconcile.KindOverdue, RaisedAt: at, DismissedAt: at, DismissReason: "known", DismissDecision: 20},
			{ID: 42, Kind: reconcile.KindOverdue, RaisedAt: at, DismissedAt: at, DismissReason: "known", DismissDecision: 20},
			{ID: 50, Kind: reconcile.KindOverdue, RaisedAt: at},
			{ID: 70, Kind: reconcile.KindOverdue, RaisedAt: at, DismissDecision: 10},
		},
		other.ID: {
			{ID: 61, Kind: reconcile.KindOverdue, RaisedAt: at, DismissedAt: at, DismissReason: "other", DismissDecision: 40},
		},
	}

	resp := f.readOK(t, "")
	want := []struct {
		id       ledger.DecisionID
		source   string
		category string
		ids      []reconcile.AnomalyID
	}{
		{10, "user", "user", []reconcile.AnomalyID{70}},
		{20, "session", "anomaly_dismissal", []reconcile.AnomalyID{41, 42}},
		{30, "session", "agent", []reconcile.AnomalyID{}},
		{40, "session", "anomaly_dismissal", []reconcile.AnomalyID{61}},
	}
	if len(resp.Decisions) != len(want) {
		t.Fatalf("decisions = %+v, want %d entries", resp.Decisions, len(want))
	}
	for i, expected := range want {
		got := resp.Decisions[i]
		if got.ID != expected.id || got.Source != expected.source || got.Category != expected.category {
			t.Errorf("decisions[%d] = id %d source %q category %q, want %d %q %q",
				i, got.ID, got.Source, got.Category, expected.id, expected.source, expected.category)
		}
		if got.DismissAnomalyIDs == nil || !reflect.DeepEqual([]reconcile.AnomalyID(got.DismissAnomalyIDs), expected.ids) {
			t.Errorf("decision %d dismiss_anomaly_ids = %#v, want %#v", got.ID, got.DismissAnomalyIDs, expected.ids)
		}
	}

	one := f.readOK(t, other.Name)
	if len(one.Decisions) != 1 {
		t.Fatalf("owner/other decisions = %+v, want one entry", one.Decisions)
	}
	if got := one.Decisions[0]; got.ID != 40 || got.Category != "anomaly_dismissal" ||
		!reflect.DeepEqual([]reconcile.AnomalyID(got.DismissAnomalyIDs), []reconcile.AnomalyID{61}) {
		t.Errorf("owner/other decision = %+v, want id 40 anomaly_dismissal ids [61]", got)
	}

	empty := dataNewFixture(t, []external.Project{app})
	emptyResp := empty.readOK(t, "")
	if emptyResp.Decisions == nil || len(emptyResp.Decisions) != 0 {
		t.Errorf("decisions without rows = %#v, want empty non-nil", emptyResp.Decisions)
	}
}

// TestDataSessions checks session inclusion for all projects and one project,
// name-only and ledger-only sessions, the seven-day boundary, and unit lists.
func TestDataSessions(t *testing.T) {
	t.Parallel()

	newSessionFixture := func(t *testing.T) *dataFixture {
		t.Helper()
		app := external.Project{ID: 1, Name: "example/app"}
		other := external.Project{ID: 2, Name: "owner/other"}
		f := dataNewFixture(t, []external.Project{app, other})
		f.sess.sessions = []session.Session{
			{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
			{ID: 2, Name: "engineer-a", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
			{ID: 3, Name: "engineer-b", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
			{ID: 4, Name: "newbie", RegisteredAt: dataNow.Add(-time.Hour)},
			{ID: 5, Name: "old-name", RegisteredAt: dataNow.Add(-7*24*time.Hour - time.Second)},
			{ID: 6, Name: "boundary-name", RegisteredAt: dataNow.Add(-7 * 24 * time.Hour)},
			{ID: 7, Name: "recent-ledger", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
			{ID: 8, Name: "old-ledger", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
			{ID: 9, Name: "boundary-ledger", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
			{ID: 10, Name: "owner-only", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
			{ID: 11, Name: "done-only", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		}
		f.led.lastRecorded = map[session.SessionID]time.Time{
			1: dataNow.Add(-20 * 24 * time.Hour),
			2: dataNow.Add(-24 * time.Hour),
			3: dataNow.Add(-20 * 24 * time.Hour),
			7: dataNow.Add(-2 * time.Hour),
			8: dataNow.Add(-7*24*time.Hour - time.Second),
			9: dataNow.Add(-7 * 24 * time.Hour),
		}
		f.led.items = []ledger.Item{
			{
				ID: 10, Project: app.ID, Kind: ledger.KindTask, Title: "arch task", Issue: 10,
				Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-2 * time.Hour),
			},
			{
				ID: 20, Project: app.ID, Kind: ledger.KindUnit, Title: "app u20", Issue: 20,
				Owner: 10, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
				StatusAt: dataNow.Add(-time.Hour),
			},
			{
				ID: 30, Project: other.ID, Kind: ledger.KindUnit, Title: "other u30", Issue: 30,
				Owner: 10, Assignee: 3, Dispatched: true, Status: ledger.EventStarted,
				StatusAt: dataNow.Add(-time.Hour),
			},
			{
				ID: 21, Project: app.ID, Kind: ledger.KindUnit, Title: "Ended assignment", Issue: 21,
				Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
				StatusAt: dataNow.Add(-time.Hour), Ended: true, EndedAt: dataNow.Add(-time.Hour),
			},
			{
				ID: 31, Project: other.ID, Kind: ledger.KindUnit, Title: "Ended assignment two", Issue: 31,
				Owner: 1, Assignee: 11, Dispatched: true, Status: ledger.EventLanded,
				StatusAt: dataNow.Add(-time.Hour), Ended: true, EndedAt: dataNow.Add(-time.Hour),
			},
		}
		return f
	}

	t.Run("all projects", func(t *testing.T) {
		t.Parallel()
		f := newSessionFixture(t)
		resp := f.readOK(t, "")
		wantNames := []string{
			"architect", "boundary-ledger", "boundary-name", "engineer-a",
			"engineer-b", "newbie", "owner-only", "recent-ledger",
		}
		if got := dataSessionNames(resp.Sessions); !reflect.DeepEqual(got, wantNames) {
			t.Fatalf("sessions = %v, want %v", got, wantNames)
		}
		for _, name := range []string{"old-name", "old-ledger", "done-only"} {
			for _, entry := range resp.Sessions {
				if entry.Name == name {
					t.Errorf("session %q should not be listed", name)
				}
			}
		}

		architect := dataFindSession(t, resp.Sessions, "architect")
		if len(architect.OwnerUnits) != 0 || len(architect.AssigneeUnits) != 0 {
			t.Errorf("architect units = %+v", architect)
		}
		dataAssertPtrTime(t, "architect last_recorded", architect.LastRecorded, dataNow.Add(-20*24*time.Hour))
		if architect.Unread != 0 || architect.OldestUnreadAt != nil || architect.OldestUnofferedAt != nil {
			t.Errorf("architect unread fields = %d/%v/%v, want 0/nil/nil",
				architect.Unread, architect.OldestUnreadAt, architect.OldestUnofferedAt)
		}

		engineerA := dataFindSession(t, resp.Sessions, "engineer-a")
		if got := dataProjectItemIDs(engineerA.AssigneeUnits); !reflect.DeepEqual(got, []ledger.ItemID{20}) {
			t.Errorf("engineer-a assignee_units = %v", got)
		}
		if len(engineerA.OwnerUnits) != 0 {
			t.Errorf("engineer-a owner_units = %+v", engineerA.OwnerUnits)
		}
		if engineerA.Unread != 0 || engineerA.OldestUnreadAt != nil || engineerA.OldestUnofferedAt != nil {
			t.Errorf("engineer-a unread fields = %d/%v/%v, want 0/nil/nil",
				engineerA.Unread, engineerA.OldestUnreadAt, engineerA.OldestUnofferedAt)
		}

		engineerB := dataFindSession(t, resp.Sessions, "engineer-b")
		if got := dataProjectItemIDs(engineerB.AssigneeUnits); !reflect.DeepEqual(got, []ledger.ItemID{30}) {
			t.Errorf("engineer-b assignee_units = %v", got)
		}

		ownerOnly := dataFindSession(t, resp.Sessions, "owner-only")
		if got := dataProjectItemIDs(ownerOnly.OwnerUnits); !reflect.DeepEqual(got, []ledger.ItemID{20, 30}) {
			t.Errorf("owner-only owner_units = %v", got)
		}
		if ownerOnly.OwnerUnits[0].Project != "example/app" || ownerOnly.OwnerUnits[1].Project != "owner/other" {
			t.Errorf("owner-only unit projects = %+v", ownerOnly.OwnerUnits)
		}
		if len(ownerOnly.AssigneeUnits) != 0 {
			t.Errorf("owner-only assignee_units = %+v", ownerOnly.AssigneeUnits)
		}

		newbie := dataFindSession(t, resp.Sessions, "newbie")
		if newbie.LastRecorded != nil {
			t.Errorf("newbie last_recorded = %v, want nil", newbie.LastRecorded)
		}
		dataAssertTime(t, "newbie registered_at", newbie.RegisteredAt, dataNow.Add(-time.Hour))
		boundaryName := dataFindSession(t, resp.Sessions, "boundary-name")
		if boundaryName.LastRecorded != nil {
			t.Errorf("boundary-name last_recorded = %v, want nil", boundaryName.LastRecorded)
		}
		recentLedger := dataFindSession(t, resp.Sessions, "recent-ledger")
		dataAssertPtrTime(t, "recent-ledger last_recorded", recentLedger.LastRecorded, dataNow.Add(-2*time.Hour))
		boundaryLedger := dataFindSession(t, resp.Sessions, "boundary-ledger")
		dataAssertPtrTime(t, "boundary-ledger last_recorded", boundaryLedger.LastRecorded, dataNow.Add(-7*24*time.Hour))
		if len(f.led.lastRecordedCalls) != len(f.sess.sessions) {
			t.Errorf("LastRecorded calls = %d, want %d", len(f.led.lastRecordedCalls), len(f.sess.sessions))
		}
	})

	t.Run("one project", func(t *testing.T) {
		t.Parallel()
		f := newSessionFixture(t)
		resp := f.readOK(t, "example/app")
		wantNames := []string{"architect", "engineer-a", "owner-only"}
		if got := dataSessionNames(resp.Sessions); !reflect.DeepEqual(got, wantNames) {
			t.Fatalf("sessions = %v, want %v", got, wantNames)
		}
		architect := dataFindSession(t, resp.Sessions, "architect")
		if len(architect.OwnerUnits) != 0 || len(architect.AssigneeUnits) != 0 {
			t.Errorf("architect = %+v", architect)
		}
		if architect.Unread != 0 || architect.OldestUnreadAt != nil || architect.OldestUnofferedAt != nil {
			t.Errorf("architect unread fields = %d/%v/%v, want 0/nil/nil",
				architect.Unread, architect.OldestUnreadAt, architect.OldestUnofferedAt)
		}
		engineerA := dataFindSession(t, resp.Sessions, "engineer-a")
		if got := dataProjectItemIDs(engineerA.AssigneeUnits); !reflect.DeepEqual(got, []ledger.ItemID{20}) {
			t.Errorf("engineer-a assignee_units = %v", got)
		}
		ownerOnly := dataFindSession(t, resp.Sessions, "owner-only")
		if got := dataProjectItemIDs(ownerOnly.OwnerUnits); !reflect.DeepEqual(got, []ledger.ItemID{20}) {
			t.Errorf("owner-only owner_units = %v, want [20]", got)
		}
		if len(ownerOnly.OwnerUnits) == 1 && ownerOnly.OwnerUnits[0].Project != "example/app" {
			t.Errorf("owner-only unit project = %q", ownerOnly.OwnerUnits[0].Project)
		}
		if len(f.led.lastRecordedCalls) != len(wantNames) {
			t.Errorf("LastRecorded calls = %v, want %d", f.led.lastRecordedCalls, len(wantNames))
		}
	})

	t.Run("sessions after now", func(t *testing.T) {
		t.Parallel()
		app := external.Project{ID: 1, Name: "example/app"}
		f := dataNewFixture(t, []external.Project{app})
		f.sess.sessions = []session.Session{
			{ID: 1, Name: "late-name", RegisteredAt: dataNow.Add(time.Second)},
			{ID: 2, Name: "late-ledger", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		}
		f.led.lastRecorded = map[session.SessionID]time.Time{
			2: dataNow.Add(time.Second),
		}
		resp := f.readOK(t, "")
		wantNames := []string{"late-ledger", "late-name"}
		if got := dataSessionNames(resp.Sessions); !reflect.DeepEqual(got, wantNames) {
			t.Fatalf("sessions = %v, want %v", got, wantNames)
		}
		lateName := dataFindSession(t, resp.Sessions, "late-name")
		if lateName.LastRecorded != nil {
			t.Errorf("late-name last_recorded = %v, want nil", lateName.LastRecorded)
		}
		dataAssertTime(t, "late-name registered_at", lateName.RegisteredAt, dataNow.Add(time.Second))
		lateLedger := dataFindSession(t, resp.Sessions, "late-ledger")
		dataAssertPtrTime(t, "late-ledger last_recorded", lateLedger.LastRecorded, dataNow.Add(time.Second))
	})
}

// TestDataRetiredSessionNotListed checks that a retired session record is
// left out of the session list even when it registered recently, recorded
// events and holds an old unoffered notification, while its successor stays
// listed and history still shows its name.
func TestDataRetiredSessionNotListed(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "successor", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour)},
		{
			ID: 2, Name: "gone", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour),
			RetiredAt: dataNow.Add(-30 * time.Minute), RetiredBy: 1, HandedOverTo: 1,
		},
	}
	f.led.lastRecorded = map[session.SessionID]time.Time{2: dataNow.Add(-2 * time.Hour)}
	unoffered := dataNow.Add(-45 * time.Minute)
	f.notif.readStates = []notify.ReadState{{
		Session: 2, Unread: 1, OldestUnreadAt: &unoffered, OldestUnofferedAt: &unoffered,
	}}
	f.led.pendings = []ledger.Pending{{
		ID: 1, Project: app.ID, Kind: ledger.PendingDecision, Question: "Ship it?",
		RaisedBy: 2, RaisedAt: dataNow.Add(-3 * time.Hour),
	}}

	for _, scope := range []string{"", "example/app"} {
		resp := f.readOK(t, scope)
		if got, want := dataSessionNames(resp.Sessions), []string{"successor"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("scope %q sessions = %v, want %v", scope, got, want)
		}
		for _, entry := range resp.Sessions {
			if entry.OldestUnofferedAt != nil {
				t.Errorf("scope %q: %s oldest_unoffered_at = %v, want nil", scope, entry.Name, entry.OldestUnofferedAt)
			}
		}
		if len(resp.Waiting) != 1 || resp.Waiting[0].RaisedBy != "gone" {
			t.Errorf("scope %q waiting = %+v, want one raised by gone", scope, resp.Waiting)
		}
	}
}

// TestDataSessionOffline checks that every listed session carries
// offline_since and last_call_at, null for a running session without a saved
// call and the local time of the stored value otherwise.
func TestDataSessionOffline(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	lastCall := dataNow.Add(-2 * time.Hour)
	offlineSince := dataNow.Add(-90 * time.Minute)
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "running", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour), LastCallAt: dataNow.Add(-time.Minute)},
		{ID: 2, Name: "away", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour), LastCallAt: lastCall, OfflineSince: offlineSince},
		{ID: 3, Name: "fresh", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour)},
	}

	resp := f.readOK(t, "")
	data, err := json.Marshal(resp.Sessions)
	if err != nil {
		t.Fatalf("marshal sessions: %v", err)
	}
	var got []map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	byName := make(map[string]map[string]any, len(got))
	for _, entry := range got {
		byName[entry["name"].(string)] = entry
	}
	format := func(at time.Time) any { return clock.Local(at).Format(time.RFC3339Nano) }
	want := map[string][2]any{
		"running": {nil, format(dataNow.Add(-time.Minute))},
		"away":    {format(offlineSince), format(lastCall)},
		"fresh":   {nil, nil},
	}
	for name, pair := range want {
		entry, ok := byName[name]
		if !ok {
			t.Fatalf("session %q missing from %v", name, dataSessionNames(resp.Sessions))
		}
		for i, key := range []string{"offline_since", "last_call_at"} {
			value, present := entry[key]
			if !present {
				t.Errorf("session %q has no %s key", name, key)
				continue
			}
			if value != pair[i] {
				t.Errorf("session %q %s = %v, want %v", name, key, value, pair[i])
			}
		}
	}
}

// TestDataSessionTelemetry checks project-scoped session inclusion by recent
// name, the ten-minute no-telemetry rule, boundary times, LastReceived output,
// and that markers leave other session fields unchanged.
func TestDataSessionTelemetry(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{app, other})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "alpha-on", Project: app.ID, RegisteredAt: dataNow.Add(-10 * time.Minute)},
		{ID: 2, Name: "beta-off", Project: app.ID, RegisteredAt: dataNow.Add(-10 * time.Minute)},
		{ID: 3, Name: "gamma-early", Project: app.ID, RegisteredAt: dataNow.Add(-10*time.Minute + time.Second)},
		{ID: 4, Name: "delta-before", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour)},
		{ID: 5, Name: "epsilon-equal", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour)},
		{ID: 6, Name: "zeta-boundary", Project: app.ID, RegisteredAt: dataNow.Add(-7 * 24 * time.Hour)},
		{ID: 7, Name: "eta-other", Project: other.ID, RegisteredAt: dataNow.Add(-10 * time.Minute)},
		{ID: 8, Name: "theta-stale", Project: app.ID, RegisteredAt: dataNow.Add(-7*24*time.Hour - time.Second)},
	}
	f.tel.lastReceived = map[session.SessionID]time.Time{
		1: dataNow.Add(-9 * time.Minute),
		4: dataNow.Add(-2 * time.Hour),
		5: dataNow.Add(-time.Hour),
	}

	resp := f.readOK(t, "example/app")
	wantNames := []string{"alpha-on", "beta-off", "delta-before", "epsilon-equal", "gamma-early", "zeta-boundary"}
	if got := dataSessionNames(resp.Sessions); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("sessions = %v, want %v", got, wantNames)
	}
	if len(f.tel.lastReceivedCalls) != 1 {
		t.Fatalf("LastReceived calls = %d, want 1", len(f.tel.lastReceivedCalls))
	}
	wantIDs := []session.SessionID{1, 2, 4, 5, 3, 6}
	if got := f.tel.lastReceivedCalls[0]; !reflect.DeepEqual(got, wantIDs) {
		t.Errorf("LastReceived ids = %v, want %v", got, wantIDs)
	}

	on := dataFindSession(t, resp.Sessions, "alpha-on")
	dataAssertPtrTime(t, "alpha-on last_received", on.LastReceived, dataNow.Add(-9*time.Minute))
	if on.NoTelemetryReceived {
		t.Error("alpha-on is marked without telemetry despite last_received after registration")
	}
	before := dataFindSession(t, resp.Sessions, "delta-before")
	dataAssertPtrTime(t, "delta-before last_received", before.LastReceived, dataNow.Add(-2*time.Hour))
	for _, name := range []string{"beta-off", "delta-before", "epsilon-equal", "gamma-early", "zeta-boundary"} {
		entry := dataFindSession(t, resp.Sessions, name)
		wantMissing := name != "gamma-early"
		if entry.NoTelemetryReceived != wantMissing {
			t.Errorf("%s no_telemetry_received = %v, want %v", name, entry.NoTelemetryReceived, wantMissing)
		}
		if len(entry.OwnerUnits) != 0 || len(entry.AssigneeUnits) != 0 || len(entry.Waits) != 0 || entry.LastRecorded != nil {
			t.Errorf("%s fields = %+v, want no units, waits or recorded events", name, entry)
		}
	}
	dataAssertTime(t, "beta-off registered_at", dataFindSession(t, resp.Sessions, "beta-off").RegisteredAt, dataNow.Add(-10*time.Minute))
	early := dataFindSession(t, resp.Sessions, "gamma-early")
	if early.LastReceived != nil {
		t.Errorf("gamma-early last_received = %v, want nil", early.LastReceived)
	}
	if len(resp.Anomalies) != 0 {
		t.Errorf("anomalies = %+v, want none for missing telemetry", resp.Anomalies)
	}

	all := f.readOK(t, "")
	wantAll := []string{
		"alpha-on", "beta-off", "delta-before", "epsilon-equal", "eta-other", "gamma-early", "zeta-boundary",
	}
	if got := dataSessionNames(all.Sessions); !reflect.DeepEqual(got, wantAll) {
		t.Fatalf("all-project sessions = %v, want %v", got, wantAll)
	}
	if !dataFindSession(t, all.Sessions, "eta-other").NoTelemetryReceived {
		t.Error("eta-other is not marked without telemetry in the all-project view")
	}
	if len(f.tel.lastReceivedCalls) != 2 {
		t.Fatalf("LastReceived calls after all-project read = %d, want 2", len(f.tel.lastReceivedCalls))
	}
	wantAllIDs := []session.SessionID{1, 2, 4, 5, 7, 3, 6}
	if got := f.tel.lastReceivedCalls[1]; !reflect.DeepEqual(got, wantAllIDs) {
		t.Errorf("all-project LastReceived ids = %v, want %v", got, wantAllIDs)
	}
}

// TestDataReadStatesAndShelved checks session read states from notify in the
// same read transaction, with out-of-order states, absent states, wake value
// normalization, timezone conversion, project scoping and no caching.
func TestDataReadStatesAndShelved(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	newFixture := func(t *testing.T) *dataFixture {
		t.Helper()
		f := dataNewFixture(t, []external.Project{app, other})
		f.sess.sessions = []session.Session{
			{ID: 1, Name: "architect", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour)},
			{ID: 2, Name: "engineer-a", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour)},
			{ID: 3, Name: "engineer-b", Project: other.ID, RegisteredAt: dataNow.Add(-time.Hour)},
			{ID: 4, Name: "engineer-c", Project: other.ID, RegisteredAt: dataNow.Add(-time.Hour)},
		}
		queriedAt := dataNow.Add(-30 * time.Minute)
		oldestUnreadAt := dataNow.Add(-50 * time.Minute)
		oldestUnofferedAt := dataNow.Add(-45 * time.Minute)
		f.notif.readStates = []notify.ReadState{
			{Session: 3, LastQueriedAt: nil, Wake: notify.WakeIneffective},
			{
				Session: 2, Acked: 3, Offered: 2, Unread: 2,
				OldestUnreadAt: &oldestUnreadAt, OldestUnofferedAt: &oldestUnofferedAt,
				LastQueriedAt: &queriedAt, Wake: notify.WakePeers,
			},
			{
				Session: 4, LastQueriedAt: nil, Wake: notify.Wake("unknown"),
				Unread: 1, OldestUnreadAt: &oldestUnreadAt,
			},
		}
		return f
	}

	t.Run("all projects", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		queriedAt := dataNow.Add(-30 * time.Minute)
		oldestUnreadAt := dataNow.Add(-50 * time.Minute)
		oldestUnofferedAt := dataNow.Add(-45 * time.Minute)
		resp := f.readOK(t, "")

		if got := f.log.count("notify.ReadStates"); got != 1 {
			t.Errorf("notify.ReadStates calls = %d, want 1", got)
		}
		if got := f.log.count("notify.Shelved"); got != 1 {
			t.Errorf("notify.Shelved calls = %d, want 1", got)
		}
		for _, name := range []string{"architect", "engineer-a", "engineer-b", "engineer-c"} {
			dataFindSession(t, resp.Sessions, name)
		}
		architect := dataFindSession(t, resp.Sessions, "architect")
		if architect.LastQueriedAt != nil {
			t.Errorf("architect last_queried_at = %v, want nil", architect.LastQueriedAt)
		}
		if architect.Wake != "none" {
			t.Errorf("architect wake = %q, want none", architect.Wake)
		}
		if architect.Unread != 0 || architect.OldestUnreadAt != nil || architect.OldestUnofferedAt != nil {
			t.Errorf("architect unread fields = %d/%v/%v, want 0/nil/nil without read state",
				architect.Unread, architect.OldestUnreadAt, architect.OldestUnofferedAt)
		}
		engineerA := dataFindSession(t, resp.Sessions, "engineer-a")
		dataAssertPtrTime(t, "engineer-a last_queried_at", engineerA.LastQueriedAt, queriedAt)
		if engineerA.Wake != "peers" {
			t.Errorf("engineer-a wake = %q, want peers", engineerA.Wake)
		}
		if engineerA.Unread != 2 {
			t.Errorf("engineer-a unread = %d, want 2", engineerA.Unread)
		}
		dataAssertPtrTime(t, "engineer-a oldest_unread_at", engineerA.OldestUnreadAt, oldestUnreadAt)
		dataAssertPtrTime(t, "engineer-a oldest_unoffered_at", engineerA.OldestUnofferedAt, oldestUnofferedAt)
		encoded, err := json.Marshal(engineerA)
		if err != nil {
			t.Fatalf("marshal engineer-a: %v", err)
		}
		var raw map[string]any
		if err := json.Unmarshal(encoded, &raw); err != nil {
			t.Fatalf("unmarshal engineer-a: %v", err)
		}
		for _, key := range []string{"unread", "oldest_unread_at", "oldest_unoffered_at"} {
			if _, ok := raw[key]; !ok {
				t.Errorf("engineer-a JSON missing %q: %s", key, encoded)
			}
		}
		for _, key := range []string{"acked", "offered"} {
			if _, ok := raw[key]; ok {
				t.Errorf("engineer-a JSON unexpectedly includes %q: %s", key, encoded)
			}
		}
		engineerB := dataFindSession(t, resp.Sessions, "engineer-b")
		if engineerB.LastQueriedAt != nil {
			t.Errorf("engineer-b last_queried_at = %v, want nil", engineerB.LastQueriedAt)
		}
		if engineerB.Wake != "ineffective" {
			t.Errorf("engineer-b wake = %q, want ineffective", engineerB.Wake)
		}
		if engineerB.Unread != 0 || engineerB.OldestUnreadAt != nil || engineerB.OldestUnofferedAt != nil {
			t.Errorf("engineer-b unread fields = %d/%v/%v, want 0/nil/nil",
				engineerB.Unread, engineerB.OldestUnreadAt, engineerB.OldestUnofferedAt)
		}
		engineerC := dataFindSession(t, resp.Sessions, "engineer-c")
		if engineerC.LastQueriedAt != nil {
			t.Errorf("engineer-c last_queried_at = %v, want nil", engineerC.LastQueriedAt)
		}
		if engineerC.Wake != "none" {
			t.Errorf("engineer-c wake = %q, want none for unknown value", engineerC.Wake)
		}
		if engineerC.Unread != 1 {
			t.Errorf("engineer-c unread = %d, want 1", engineerC.Unread)
		}
		dataAssertPtrTime(t, "engineer-c oldest_unread_at", engineerC.OldestUnreadAt, oldestUnreadAt)
		if engineerC.OldestUnofferedAt != nil {
			t.Errorf("engineer-c oldest_unoffered_at = %v, want nil", engineerC.OldestUnofferedAt)
		}
		if resp.ShelvedChanges == nil || len(resp.ShelvedChanges) != 0 {
			t.Errorf("shelved_changes = %#v, want empty non-nil", resp.ShelvedChanges)
		}
	})

	t.Run("one project keeps read states", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		queriedAt := dataNow.Add(-30 * time.Minute)
		oldestUnreadAt := dataNow.Add(-50 * time.Minute)
		oldestUnofferedAt := dataNow.Add(-45 * time.Minute)
		resp := f.readOK(t, "example/app")
		if got := f.log.count("notify.ReadStates"); got != 1 {
			t.Errorf("notify.ReadStates calls = %d, want 1", got)
		}
		if got := dataSessionNames(resp.Sessions); !reflect.DeepEqual(got, []string{"architect", "engineer-a"}) {
			t.Fatalf("sessions = %v, want scoped names", got)
		}
		architect := dataFindSession(t, resp.Sessions, "architect")
		if architect.LastQueriedAt != nil || architect.Wake != "none" {
			t.Errorf("architect state = %v/%q, want nil/none", architect.LastQueriedAt, architect.Wake)
		}
		if architect.Unread != 0 || architect.OldestUnreadAt != nil || architect.OldestUnofferedAt != nil {
			t.Errorf("architect unread fields = %d/%v/%v, want 0/nil/nil",
				architect.Unread, architect.OldestUnreadAt, architect.OldestUnofferedAt)
		}
		engineerA := dataFindSession(t, resp.Sessions, "engineer-a")
		dataAssertPtrTime(t, "engineer-a last_queried_at", engineerA.LastQueriedAt, queriedAt)
		if engineerA.Wake != "peers" {
			t.Errorf("engineer-a wake = %q, want peers", engineerA.Wake)
		}
		if engineerA.Unread != 2 {
			t.Errorf("engineer-a unread = %d, want 2", engineerA.Unread)
		}
		dataAssertPtrTime(t, "engineer-a oldest_unread_at", engineerA.OldestUnreadAt, oldestUnreadAt)
		dataAssertPtrTime(t, "engineer-a oldest_unoffered_at", engineerA.OldestUnofferedAt, oldestUnofferedAt)
	})

	t.Run("no cache between reads", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.notif.shelved = []notify.ShelvedChange{{
			Project: 0, Source: "ledger", Seq: 4, Attempts: 2, LastError: "first shelved",
			FirstFailedAt: dataNow.Add(-2 * time.Hour), LastFailedAt: dataNow.Add(-time.Hour),
		}}
		first := f.readOK(t, "")
		firstA := dataFindSession(t, first.Sessions, "engineer-a")
		if firstA.LastQueriedAt == nil || firstA.Wake != "peers" {
			t.Fatalf("first engineer-a state = %v/%q", firstA.LastQueriedAt, firstA.Wake)
		}
		if firstA.Unread != 2 || firstA.OldestUnreadAt == nil || firstA.OldestUnofferedAt == nil {
			t.Fatalf("first engineer-a unread fields = %d/%v/%v, want 2 and both times",
				firstA.Unread, firstA.OldestUnreadAt, firstA.OldestUnofferedAt)
		}
		if len(first.ShelvedChanges) != 1 || first.ShelvedChanges[0].Source != "ledger" ||
			first.ShelvedChanges[0].Sequence != 4 || first.ShelvedChanges[0].Failures != 2 ||
			first.ShelvedChanges[0].LastError != "first shelved" {
			t.Fatalf("first shelved_changes = %+v, want ledger/4/2/first shelved", first.ShelvedChanges)
		}
		newAt := dataNow.Add(-time.Minute)
		newOldest := dataNow.Add(-10 * time.Minute)
		f.notif.readStates = []notify.ReadState{
			{
				Session: 2, Unread: 1, OldestUnreadAt: &newOldest,
				LastQueriedAt: &newAt, Wake: notify.WakeNone,
			},
		}
		f.notif.shelved = []notify.ShelvedChange{{
			Project: 0, Source: "ledger", Seq: 4, Attempts: 5, LastError: "second shelved",
			FirstFailedAt: dataNow.Add(-3 * time.Hour), LastFailedAt: dataNow.Add(-30 * time.Minute),
		}}
		second := f.readOK(t, "")
		secondA := dataFindSession(t, second.Sessions, "engineer-a")
		if secondA.LastQueriedAt == nil || !secondA.LastQueriedAt.Equal(newAt) {
			t.Errorf("second engineer-a last_queried_at = %v, want %v", secondA.LastQueriedAt, newAt)
		}
		if secondA.Wake != "none" {
			t.Errorf("second engineer-a wake = %q, want none", secondA.Wake)
		}
		if secondA.Unread != 1 {
			t.Errorf("second engineer-a unread = %d, want 1", secondA.Unread)
		}
		dataAssertPtrTime(t, "second engineer-a oldest_unread_at", secondA.OldestUnreadAt, newOldest)
		if secondA.OldestUnofferedAt != nil {
			t.Errorf("second engineer-a oldest_unoffered_at = %v, want nil", secondA.OldestUnofferedAt)
		}
		secondB := dataFindSession(t, second.Sessions, "engineer-b")
		if secondB.Unread != 0 || secondB.OldestUnreadAt != nil || secondB.OldestUnofferedAt != nil {
			t.Errorf("second engineer-b unread fields = %d/%v/%v, want 0/nil/nil",
				secondB.Unread, secondB.OldestUnreadAt, secondB.OldestUnofferedAt)
		}
		if len(second.ShelvedChanges) != 1 || second.ShelvedChanges[0].Source != "ledger" ||
			second.ShelvedChanges[0].Sequence != 4 || second.ShelvedChanges[0].Failures != 5 ||
			second.ShelvedChanges[0].LastError != "second shelved" {
			t.Errorf("second shelved_changes = %+v, want ledger/4/5/second shelved", second.ShelvedChanges)
		}
		if got := f.log.count("notify.ReadStates"); got != 1 {
			t.Errorf("second read notify.ReadStates calls = %d, want 1", got)
		}
		if got := f.log.count("notify.Shelved"); got != 1 {
			t.Errorf("second read notify.Shelved calls = %d, want 1", got)
		}
	})
}

// TestDataWakeSubscription checks that dataWake accepts subscription, that
// the Dashboard projects notify.WakeSubscription for a session with an
// effective subscription, and that the response passes the strict contract
// decode.
func TestDataWakeSubscription(t *testing.T) {
	t.Parallel()

	if got := dataWake(notify.WakeSubscription); got != "subscription" {
		t.Fatalf("dataWake(subscription) = %q, want subscription", got)
	}
	if got := dataWake(notify.Wake("unknown")); got != "none" {
		t.Fatalf("dataWake(unknown) = %q, want none", got)
	}

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "engineer-sub", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour)},
		{ID: 2, Name: "engineer-plain", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour)},
	}
	queriedAt := dataNow.Add(-10 * time.Minute)
	f.notif.readStates = []notify.ReadState{
		{Session: 1, LastQueriedAt: &queriedAt, Wake: notify.WakeSubscription},
		{Session: 2, LastQueriedAt: nil, Wake: notify.WakeNone},
	}

	resp := f.readOK(t, "")
	sub := dataFindSession(t, resp.Sessions, "engineer-sub")
	if sub.Wake != "subscription" {
		t.Errorf("engineer-sub wake = %q, want subscription", sub.Wake)
	}
	dataAssertPtrTime(t, "engineer-sub last_queried_at", sub.LastQueriedAt, queriedAt)
	plain := dataFindSession(t, resp.Sessions, "engineer-plain")
	if plain.Wake != "none" {
		t.Errorf("engineer-plain wake = %q, want none", plain.Wake)
	}

	encoded, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	var decoded response
	if err := contractDecodeStrict(encoded, &decoded); err != nil {
		t.Fatalf("contract decode with subscription wake: %v", err)
	}
}

// TestDataShelvedChanges checks that only projectless shelved changes are
// projected, ordered by source and sequence, mapped with local times, and
// unaffected by the project parameter.
func TestDataShelvedChanges(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	newFixture := func(t *testing.T) *dataFixture {
		t.Helper()
		f := dataNewFixture(t, []external.Project{app, other})
		f.sess.sessions = []session.Session{
			{ID: 1, Name: "architect", Project: app.ID, RegisteredAt: dataNow.Add(-time.Hour)},
			{ID: 2, Name: "engineer", Project: other.ID, RegisteredAt: dataNow.Add(-time.Hour)},
		}
		f.notif.shelved = []notify.ShelvedChange{
			{
				Project: 0, Source: "train", Seq: 2, Attempts: 4, LastError: "train failed",
				FirstFailedAt: dataNow.Add(-4 * time.Hour), LastFailedAt: dataNow.Add(-3 * time.Hour),
			},
			{
				Project: 2, Source: "external", Seq: 1, Attempts: 9, LastError: "project bound",
				FirstFailedAt: dataNow.Add(-5 * time.Hour), LastFailedAt: dataNow.Add(-4 * time.Hour),
			},
			{
				Project: 0, Source: "ledger", Seq: 5, Attempts: 2, LastError: "ledger failed",
				FirstFailedAt: dataNow.Add(-2 * time.Hour), LastFailedAt: dataNow.Add(-time.Hour),
			},
			{
				Project: 0, Source: "ledger", Seq: 2, Attempts: 1, LastError: "ledger early",
				FirstFailedAt: dataNow.Add(-6 * time.Hour), LastFailedAt: dataNow.Add(-5 * time.Hour),
			},
		}
		return f
	}
	want := []shelvedChange{
		{
			Source: "ledger", Sequence: 2, Failures: 1, LastError: "ledger early",
			FirstFailedAt: clock.Local(dataNow.Add(-6 * time.Hour)),
			LastFailedAt:  clock.Local(dataNow.Add(-5 * time.Hour)),
		},
		{
			Source: "ledger", Sequence: 5, Failures: 2, LastError: "ledger failed",
			FirstFailedAt: clock.Local(dataNow.Add(-2 * time.Hour)),
			LastFailedAt:  clock.Local(dataNow.Add(-time.Hour)),
		},
		{
			Source: "train", Sequence: 2, Failures: 4, LastError: "train failed",
			FirstFailedAt: clock.Local(dataNow.Add(-4 * time.Hour)),
			LastFailedAt:  clock.Local(dataNow.Add(-3 * time.Hour)),
		},
	}

	for _, project := range []string{"", "example/app", "owner/other"} {
		f := newFixture(t)
		resp := f.readOK(t, project)
		if !reflect.DeepEqual(resp.ShelvedChanges, wireSlice[shelvedChange](want)) {
			t.Errorf("project %q shelved_changes = %+v, want %+v", project, resp.ShelvedChanges, want)
		}
		if got := f.log.count("notify.Shelved"); got != 1 {
			t.Errorf("project %q notify.Shelved calls = %d, want 1", project, got)
		}
	}

	f := dataNewFixture(t, []external.Project{app})
	resp := f.readOK(t, "")
	if resp.ShelvedChanges == nil || len(resp.ShelvedChanges) != 0 {
		t.Errorf("empty shelved_changes = %#v, want empty non-nil", resp.ShelvedChanges)
	}
	if jsonText, err := resp.ShelvedChanges.MarshalJSON(); err != nil || string(jsonText) != "[]" {
		t.Errorf("empty shelved_changes JSON = %q, %v, want []", jsonText, err)
	}
}

func dataFindWait(t *testing.T, entries wireSlice[waitEntry], id ledger.WaitID) waitEntry {
	t.Helper()
	for _, entry := range entries {
		if entry.ID == id {
			return entry
		}
	}
	t.Fatalf("wait %d not found in %+v", id, entries)
	return waitEntry{}
}

func dataWaitIDs(entries wireSlice[waitEntry]) []ledger.WaitID {
	out := make([]ledger.WaitID, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.ID)
	}
	return out
}

// TestDataWaits checks open waits on tasks, units and work items, cross-project
// waited items, filter usage, and that itemless waits list their session.
func TestDataWaits(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{other, app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 3, Name: "itemless-holder", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	f.led.lastRecorded = map[session.SessionID]time.Time{
		3: dataNow.Add(-2 * time.Hour),
	}
	f.led.items = []ledger.Item{
		{
			ID: 10, Project: app.ID, Kind: ledger.KindTask, Title: "app task", Issue: 10,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-4 * time.Hour),
		},
		{
			ID: 11, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "app unit", Issue: 11,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-3 * time.Hour),
		},
		{
			ID: 40, Parent: 11, Project: app.ID, Kind: ledger.KindWorkItem, Title: "work item 40",
			Owner: 1, Status: ledger.EventStarted, StatusAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 200, Project: other.ID, Kind: ledger.KindUnit, Title: "other target", Issue: 200,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-3 * time.Hour),
		},
	}
	f.led.pendings = []ledger.Pending{{
		ID: 5, Project: app.ID, Item: 11, Kind: ledger.PendingDecision,
		Question: "Blocked question", RaisedBy: 1, RaisedAt: dataNow.Add(-time.Hour),
	}}
	f.led.waits = []ledger.Wait{
		{
			ID: 5, Project: app.ID, Item: 10, Kind: ledger.WaitAnswer,
			WaitedSession: 1, Reason: "task reason", StartedAt: dataNow.Add(-time.Hour), StartedBy: 2,
		},
		{
			ID: 10, Project: app.ID, Item: 11, Kind: ledger.WaitLoad,
			Reason: "two end-to-end test runs use all cores", StartedAt: dataNow.Add(-40 * time.Minute), StartedBy: 2,
		},
		{
			ID: 11, Project: app.ID, Item: 11, Kind: ledger.WaitConflict,
			WaitedItem: 200, Reason: "conflict reason", StartedAt: dataNow.Add(-35 * time.Minute), StartedBy: 2,
		},
		{
			ID: 12, Project: app.ID, Item: 11, Kind: ledger.WaitAnswer,
			WaitedSession: 1, Reason: "unit answer", StartedAt: dataNow.Add(-30 * time.Minute), StartedBy: 2,
		},
		{
			ID: 13, Project: app.ID, Item: 11, Kind: ledger.WaitExternal,
			Reason: "external reason", StartedAt: dataNow.Add(-25 * time.Minute), StartedBy: 2,
		},
		{
			ID: 20, Project: app.ID, Item: 40, Kind: ledger.WaitAnswer,
			WaitedSession: 1, Reason: "work item answer", StartedAt: dataNow.Add(-20 * time.Minute), StartedBy: 2,
		},
		{
			ID: 30, Project: app.ID, Kind: ledger.WaitAnswer,
			WaitedSession: 1, Reason: "itemless reason", StartedAt: dataNow.Add(-50 * time.Minute), StartedBy: 3,
		},
		{
			ID: 40, Project: app.ID, Item: 11, Kind: ledger.WaitLoad,
			Reason: "ended wait", StartedAt: dataNow.Add(-time.Hour), StartedBy: 2,
			EndedAt: dataNow.Add(-10 * time.Minute), EndedBy: 2, EndedHow: "self",
		},
		{
			ID: 50, Project: other.ID, Item: 200, Kind: ledger.WaitLoad,
			Reason: "other load", StartedAt: dataNow.Add(-30 * time.Minute), StartedBy: 2,
		},
	}

	resp := f.readOK(t, "example/app")
	if len(f.led.waitFilters) != 1 {
		t.Fatalf("Waits calls = %+v, want one project call", f.led.waitFilters)
	}
	filter := f.led.waitFilters[0]
	if filter.Project != app.ID || filter.Item != 0 || filter.Kind != "" || filter.StartedBy != 0 ||
		filter.Open == nil || !*filter.Open {
		t.Errorf("Waits filter = %+v, want open app waits", filter)
	}
	if got := f.log.count("ledger.Get"); got != 0 {
		t.Errorf("Get calls = %d, want 0", got)
	}
	if len(f.led.getManyCalls) != 1 {
		t.Fatalf("GetMany calls = %+v, want one", f.led.getManyCalls)
	}
	if got, want := dataSortedIDs(dataRequestedIDs(f.led.getManyCalls)), []ledger.ItemID{40, 200}; !reflect.DeepEqual(got, want) {
		t.Errorf("GetMany ids = %v, want work item and cross-project waited item %v", got, want)
	}

	task := dataFindTask(t, resp.Active, 10)
	if got := dataWaitIDs(task.Waits); !reflect.DeepEqual(got, []ledger.WaitID{5}) {
		t.Fatalf("task waits = %v, want [5]", got)
	}
	taskWait := dataFindWait(t, task.Waits, 5)
	if taskWait.Project != "example/app" || taskWait.Kind != ledger.WaitAnswer || taskWait.Reason != "task reason" ||
		taskWait.WaitedItem != nil || taskWait.WorkItem != nil {
		t.Errorf("task wait = %+v", taskWait)
	}
	dataAssertPtrString(t, "task wait waited_session", taskWait.WaitedSession, "architect")
	dataAssertTime(t, "task wait started_at", taskWait.StartedAt, dataNow.Add(-time.Hour))

	unit := dataFindUnit(t, resp.Active, 11)
	if got := dataWaitIDs(unit.Waits); !reflect.DeepEqual(got, []ledger.WaitID{10, 11, 12, 13, 20}) {
		t.Fatalf("unit waits = %v, want [10 11 12 13 20]", got)
	}
	loadWait := dataFindWait(t, unit.Waits, 10)
	if loadWait.Kind != ledger.WaitLoad || loadWait.Reason != "two end-to-end test runs use all cores" ||
		loadWait.WaitedSession != nil || loadWait.WaitedItem != nil || loadWait.WorkItem != nil {
		t.Errorf("load wait = %+v", loadWait)
	}
	dataAssertTime(t, "load wait started_at", loadWait.StartedAt, dataNow.Add(-40*time.Minute))

	conflictWait := dataFindWait(t, unit.Waits, 11)
	if conflictWait.Kind != ledger.WaitConflict || conflictWait.Project != "example/app" ||
		conflictWait.WaitedSession != nil || conflictWait.WaitedItem == nil || conflictWait.WorkItem != nil {
		t.Errorf("conflict wait = %+v", conflictWait)
	}
	dataAssertItem(t, "conflict waited item", *conflictWait.WaitedItem, itemView{
		ID: 200, Kind: ledger.KindUnit, Title: "other target", Issue: dataStrPtr("owner/other#200"), Status: "In progress",
	})

	answerWait := dataFindWait(t, unit.Waits, 12)
	if answerWait.Kind != ledger.WaitAnswer || answerWait.WaitedItem != nil || answerWait.WorkItem != nil {
		t.Errorf("answer wait = %+v", answerWait)
	}
	dataAssertPtrString(t, "answer wait waited_session", answerWait.WaitedSession, "architect")

	externalWait := dataFindWait(t, unit.Waits, 13)
	if externalWait.Kind != ledger.WaitExternal || externalWait.WaitedSession != nil ||
		externalWait.WaitedItem != nil || externalWait.WorkItem != nil {
		t.Errorf("external wait = %+v", externalWait)
	}

	workWait := dataFindWait(t, unit.Waits, 20)
	if workWait.Kind != ledger.WaitAnswer || workWait.WorkItem == nil || workWait.Reason != "work item answer" {
		t.Errorf("work item wait = %+v", workWait)
	}
	dataAssertPtrString(t, "work item wait waited_session", workWait.WaitedSession, "architect")
	dataAssertItem(t, "work item wait work_item", *workWait.WorkItem, itemView{
		ID: 40, Kind: ledger.KindWorkItem, Title: "work item 40", Issue: nil, Status: "In progress",
	})
	dataAssertTime(t, "work item wait started_at", workWait.StartedAt, dataNow.Add(-20*time.Minute))

	itemlessSession := dataFindSession(t, resp.Sessions, "itemless-holder")
	if len(itemlessSession.OwnerUnits) != 0 || len(itemlessSession.AssigneeUnits) != 0 {
		t.Errorf("itemless session units = %+v / %+v, want none", itemlessSession.OwnerUnits, itemlessSession.AssigneeUnits)
	}
	dataAssertPtrTime(t, "itemless session last_recorded", itemlessSession.LastRecorded, dataNow.Add(-2*time.Hour))
	if got := dataWaitIDs(itemlessSession.Waits); !reflect.DeepEqual(got, []ledger.WaitID{30}) {
		t.Fatalf("itemless session waits = %v, want [30]", got)
	}
	itemlessWait := dataFindWait(t, itemlessSession.Waits, 30)
	if itemlessWait.Project != "example/app" || itemlessWait.Kind != ledger.WaitAnswer ||
		itemlessWait.Reason != "itemless reason" || itemlessWait.WaitedItem != nil || itemlessWait.WorkItem != nil {
		t.Errorf("itemless wait = %+v", itemlessWait)
	}
	dataAssertPtrString(t, "itemless wait waited_session", itemlessWait.WaitedSession, "architect")
	dataAssertTime(t, "itemless wait started_at", itemlessWait.StartedAt, dataNow.Add(-50*time.Minute))

	for _, entry := range resp.Sessions {
		if entry.Name == "engineer" {
			if got := dataWaitIDs(entry.Waits); len(got) != 0 {
				t.Errorf("engineer session waits = %v, want none", got)
			}
		}
	}

	f.led.waitFilters = nil
	all := f.readOK(t, "")
	if len(f.led.waitFilters) != 2 {
		t.Fatalf("all-project Waits calls = %+v, want one per project", f.led.waitFilters)
	}
	for _, filter := range f.led.waitFilters {
		if filter.Project == 0 || filter.Open == nil || !*filter.Open {
			t.Errorf("all-project Waits filter = %+v, want open filtered by project", filter)
		}
	}
	otherUnit := dataFindUnit(t, all.Active, 200)
	if got := dataWaitIDs(otherUnit.Waits); !reflect.DeepEqual(got, []ledger.WaitID{50}) {
		t.Fatalf("other unit waits = %v, want [50]", got)
	}
	if got := dataFindWait(t, otherUnit.Waits, 50); got.Project != "owner/other" || got.Kind != ledger.WaitLoad {
		t.Errorf("other wait = %+v", got)
	}
}

// TestDataEndedItemlessWaitDropsSession checks that an ended itemless wait does
// not keep a session in a project-filtered Sessions block.
func TestDataEndedItemlessWaitDropsSession(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "wait-holder", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	f.led.lastRecorded = map[session.SessionID]time.Time{
		2: dataNow.Add(-10 * time.Minute),
	}
	f.led.waits = []ledger.Wait{{
		ID: 1, Project: app.ID, Kind: ledger.WaitAnswer, WaitedSession: 1,
		Reason: "finished wait", StartedAt: dataNow.Add(-time.Hour), StartedBy: 2,
		EndedAt: dataNow.Add(-10 * time.Minute), EndedBy: 2, EndedHow: "self",
	}}

	resp := f.readOK(t, "example/app")
	if len(resp.Sessions) != 0 {
		t.Errorf("sessions = %+v, want none without open itemless wait", resp.Sessions)
	}
}

// TestDataStatsWithoutCheckReader checks that CI has no records when merge train
// is not wired, whatever target-ci metrics the ledger holds.
func TestDataStatsWithoutCheckReader(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.led.metrics = []dataFakeMetric{{
		project: app.ID,
		metric:  ledger.Metric{Name: "target-ci", Value: 600, At: dataNow.Add(-time.Hour)},
	}}

	resp := f.readOK(t, "example/app")
	if len(resp.Stats) != 1 {
		t.Fatalf("stats = %+v, want one project", resp.Stats)
	}
	if ci := resp.Stats[0].CI; ci.MedianSeconds != nil || ci.Count != 0 || len(ci.Trend) != 0 {
		t.Errorf("ci = %+v, want no records without a check reader", ci)
	}
}

// TestDataStats checks that stats select ended units in the aligned local
// period, load full per-unit history and item metrics, and keep CI, token and
// reported-content behavior.
func TestDataStats(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.rec.qualities = map[external.ProjectID]reconcile.Quality{
		app.ID: {Required: 40, Missing: 3, Mismatched: 1, Corrected: 5},
	}
	checks := f.useChecks()
	checks.add(app.ID, 600, dataNow.Add(-time.Hour))
	endedAt := dataNow.Add(-2 * time.Hour)
	f.led.items = []ledger.Item{
		{
			ID: 1, Project: app.ID, Kind: ledger.KindUnit, Title: "landed unit",
			Status: ledger.EventLanded, Ended: true, EndedAt: endedAt,
		},
		{
			ID: 2, Project: app.ID, Kind: ledger.KindUnit, Title: "open unit",
			Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 3, Project: app.ID, Kind: ledger.KindUnit, Title: "withdrawn unit",
			Status: ledger.EventWithdrawn, Ended: true, EndedAt: dataNow.Add(-time.Hour),
		},
	}
	f.led.metrics = []dataFakeMetric{
		{
			project: app.ID,
			metric: ledger.Metric{
				Item: 1, Kind: ledger.KindUnit, Name: "started..submitted",
				Value: 3600, At: dataNow.Add(-2 * time.Hour),
			},
		},
		{
			project: app.ID,
			metric: ledger.Metric{
				Item: 2, Kind: ledger.KindUnit, Name: "started..submitted",
				Value: 5000, At: dataNow.Add(-time.Hour),
			},
		},
		{
			project: app.ID,
			metric: ledger.Metric{
				Item: 3, Kind: ledger.KindUnit, Name: "started..submitted",
				Value: 7000, At: dataNow.Add(-time.Hour),
			},
		},
		{
			project: app.ID,
			metric:  ledger.Metric{Name: "tokens", Value: 1000, At: dataNow.Add(-30 * 24 * time.Hour)},
		},
		{
			project: app.ID,
			metric:  ledger.Metric{Name: "tokens", Value: 999, At: dataNow.Add(-30*24*time.Hour - time.Second)},
		},
		{
			project: app.ID,
			metric:  ledger.Metric{Name: "tokens", Value: 5000, At: dataNow.Add(-time.Hour)},
		},
	}
	day := telemetry.Day(dataNow.In(time.Local).Format("2006-01-02"))
	oldDay := telemetry.Day(dataNow.Add(-31 * 24 * time.Hour).In(time.Local).Format("2006-01-02"))
	f.led.agentLinks = []ledger.AgentLink{
		{ID: 10, Project: app.ID, Item: 1, Kind: ledger.LinkWorkflow, Ref: "wf_15", At: dataNow.Add(-2 * time.Hour)},
		{ID: 11, Project: app.ID, Item: 2, Kind: ledger.LinkAgent, Ref: "sub_15", At: dataNow.Add(-2 * time.Hour), RemovedAt: dataNow.Add(-time.Hour)},
	}
	f.tel.linkTokens = []dataLinkTokenRow{
		{link: 10, day: day, tokens: telemetry.Tokens{Input: 400000, Output: 200000, CacheRead: 250000, CacheCreation: 150000}},
		{link: 11, day: oldDay, tokens: telemetry.Tokens{Input: 1000}},
	}
	f.led.events = []dataFakeEvent{
		{
			project: app.ID,
			record: ledger.EventRecord{
				Item: 1, Event: ledger.EventReturned, At: dataNow.Add(-40 * 24 * time.Hour), Backfilled: true,
			},
		},
		{
			project: app.ID,
			record:  ledger.EventRecord{Item: 2, Event: ledger.EventReturned, At: dataNow.Add(-time.Hour)},
		},
		{
			project: app.ID,
			record:  ledger.EventRecord{Item: 3, Event: ledger.EventReturned, At: dataNow.Add(-time.Hour)},
		},
	}

	resp := f.readOK(t, "example/app")
	if len(resp.Stats) != 1 {
		t.Fatalf("stats = %+v", resp.Stats)
	}
	stats := resp.Stats[0]
	if stats.Project != "example/app" || stats.Returned.Count != 1 || stats.Tokens.Sum != 1000000 ||
		stats.Tokens.Input != 400000 || stats.Tokens.Output != 200000 ||
		stats.Tokens.CacheRead != 250000 || stats.Tokens.CacheCreation != 150000 {
		t.Errorf("stats = %+v, want returned 1 and attributed token total 1000000 ignoring ledger tokens", stats)
	}
	if len(f.led.agentLinkFilters) != 1 || f.led.agentLinkFilters[0].Project != app.ID ||
		f.led.agentLinkFilters[0].Active {
		t.Errorf("AgentLinks filters = %+v, want project %d including removed links", f.led.agentLinkFilters, app.ID)
	}
	if len(f.tel.linkTokensCalls) != 1 ||
		!reflect.DeepEqual(f.tel.linkTokensCalls[0].links, []ledger.LinkID{10, 11}) {
		t.Errorf("LinkTokensByDay calls = %+v, want links [10 11]", f.tel.linkTokensCalls)
	}
	if len(f.tel.splitTokensCalls) != 1 || len(f.tel.splitTokensCalls[0].sessions) != 0 {
		t.Errorf("SessionTokensByDay calls = %+v, want one call with no sessions", f.tel.splitTokensCalls)
	}
	if stats.CI.MedianSeconds == nil || *stats.CI.MedianSeconds != 600 || stats.CI.Count != 1 {
		t.Errorf("stats ci = %+v", stats.CI)
	}
	if len(stats.Phases) != 1 || stats.Phases[0].Kind != ledger.KindUnit ||
		stats.Phases[0].From != ledger.EventStarted || stats.Phases[0].MedianSeconds != 3600 ||
		stats.Phases[0].Count != 1 {
		t.Errorf("stats phases = %+v", stats.Phases)
	}
	wantDay := endedAt.In(time.Local).Format("2006-01-02")
	if counts := statsReturnedCounts(stats.Returned.Trend); !reflect.DeepEqual(counts, map[string]int{wantDay: 1}) {
		t.Errorf("returned trend counts = %v, want {%s: 1}", counts, wantDay)
	}
	if want := (reportedContentStats{Required: 40, Missing: 3, Mismatched: 1, Corrected: 5}); stats.ReportedContent != want {
		t.Errorf("stats reported_content = %+v, want %+v", stats.ReportedContent, want)
	}
	if stats.Outcomes.UnitsLanded != 1 || stats.Outcomes.UnitsCompleted != 0 ||
		stats.Outcomes.WorkItemsCompleted != 0 || stats.Outcomes.TasksCompleted != 0 {
		t.Errorf("stats outcomes = %+v, want one landed unit excluding withdrawn and open units", stats.Outcomes)
	}
	statsAssertDailyDates(t, statsDatesOf(stats.Outcomes.Trend, func(p outcomeTrendPoint) string { return p.Date }),
		"2026-11-18", "2026-12-17", 30)
	if gotTrend := statsOutcomeTrend(stats.Outcomes.Trend); !reflect.DeepEqual(gotTrend, map[string]outcomeTrendPoint{
		wantDay: {Date: wantDay, UnitsLanded: 1},
	}) {
		t.Errorf("stats outcome trend = %+v, want one landed unit on %s", gotTrend, wantDay)
	}

	for _, window := range []struct {
		name  string
		got   statsWindow
		dates int
	}{
		{"1d", stats.Windows.Day, 1},
		{"7d", stats.Windows.Week, 7},
	} {
		got := window.got
		if got.Tokens.Sum != 1000000 || len(got.Tokens.Trend) != window.dates ||
			len(got.Returned.Trend) != window.dates || len(got.Outcomes.Trend) != window.dates {
			t.Errorf("windows[%s] tokens sum %d, trends %d/%d/%d, want 1000000 and %d dates each", window.name,
				got.Tokens.Sum, len(got.Tokens.Trend), len(got.Returned.Trend), len(got.Outcomes.Trend), window.dates)
		}
		if got.Returned.Count != 1 || got.Outcomes.UnitsLanded != 1 || got.CI.Count != 1 ||
			len(got.Phases) != 1 || got.ReportedContent != stats.ReportedContent {
			t.Errorf("windows[%s] = %+v, want the same single landed unit, check and quality as the thirty day window", window.name, got)
		}
	}
	periodStart, periodEnd := statsPeriod(dataNow, f.reader.loc, statsFullDays)
	dataAssertQualityCalls(t, f.rec.qualityCalls, []external.ProjectID{app.ID}, dataNow, f.reader.loc)
	foundStatsList := false
	for _, filter := range f.led.listFilters {
		if filter.EndedUntil.IsZero() {
			continue
		}
		foundStatsList = true
		if filter.Project != app.ID || filter.Ended == nil || !*filter.Ended ||
			!filter.EndedSince.Equal(periodStart) || !filter.EndedUntil.Equal(periodEnd) ||
			!reflect.DeepEqual(filter.Kinds, []ledger.Kind{ledger.KindTask, ledger.KindUnit, ledger.KindWorkItem}) {
			t.Errorf("stats List filter = %+v, want app ended items in %v..%v", filter, periodStart, periodEnd)
		}
	}
	if !foundStatsList {
		t.Errorf("List filters = %+v, want an ended-period stats filter", f.led.listFilters)
	}
	var itemMetricFilters [][]ledger.ItemID
	for _, filter := range f.led.metricFilters {
		if len(filter.Items) == 0 || filter.Item != 0 || filter.Project != app.ID || !filter.Since.IsZero() {
			t.Errorf("metric filter = %+v, want only item filters of project %d with no time bound", filter, app.ID)
			continue
		}
		itemMetricFilters = append(itemMetricFilters, filter.Items)
	}
	if want := []dataCheckCall{{project: app.ID, since: periodStart}}; !reflect.DeepEqual(checks.calls, want) {
		t.Errorf("CheckDurations calls = %+v, want %+v", checks.calls, want)
	}
	if got := f.log.counts()["ledger.UsualCI"]; got != 0 {
		t.Errorf("UsualCI calls = %d, want 0", got)
	}
	if len(itemMetricFilters) != 1 || !reflect.DeepEqual(itemMetricFilters[0], []ledger.ItemID{1}) {
		t.Errorf("item metric filters = %v, want only selected ended unit 1", itemMetricFilters)
	}
	if len(f.led.eventsManyCalls) != 1 || !reflect.DeepEqual(f.led.eventsManyCalls[0], []ledger.ItemID{1}) {
		t.Errorf("EventsMany calls = %v, want only selected ended unit 1", f.led.eventsManyCalls)
	}
	if len(f.led.eventCalls) != 0 {
		t.Errorf("Events calls = %v, want none", f.led.eventCalls)
	}
	if len(f.led.eventsSinceCalls) != 0 {
		t.Errorf("EventsSince calls = %d, want none", len(f.led.eventsSinceCalls))
	}
}

// TestDataReportedContent checks reported-content figures per project, project
// filtering, the thirty-day cutoff, and cache invalidation when quality changes
// without a ledger change.
func TestDataReportedContent(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}

	t.Run("all projects", func(t *testing.T) {
		t.Parallel()
		f := dataNewFixture(t, []external.Project{other, app})
		f.rec.qualities = map[external.ProjectID]reconcile.Quality{
			app.ID:   {Required: 40, Missing: 3, Mismatched: 1, Corrected: 5},
			other.ID: {Required: 7, Missing: 2, Mismatched: 0, Corrected: 1},
		}

		resp := f.readOK(t, "")
		if len(resp.Stats) != 2 {
			t.Fatalf("stats = %+v, want two projects", resp.Stats)
		}
		if resp.Stats[0].Project != app.Name || resp.Stats[1].Project != other.Name {
			t.Errorf("stats projects = %q, %q, want %q, %q",
				resp.Stats[0].Project, resp.Stats[1].Project, app.Name, other.Name)
		}
		wantApp := reportedContentStats{Required: 40, Missing: 3, Mismatched: 1, Corrected: 5}
		wantOther := reportedContentStats{Required: 7, Missing: 2, Mismatched: 0, Corrected: 1}
		if resp.Stats[0].ReportedContent != wantApp || resp.Stats[1].ReportedContent != wantOther {
			t.Errorf("reported_content = %+v, %+v, want %+v, %+v",
				resp.Stats[0].ReportedContent, resp.Stats[1].ReportedContent, wantApp, wantOther)
		}
		dataAssertQualityCalls(t, f.rec.qualityCalls, []external.ProjectID{app.ID, other.ID}, dataNow, f.reader.loc)
	})

	t.Run("selected project", func(t *testing.T) {
		t.Parallel()
		f := dataNewFixture(t, []external.Project{other, app})
		f.rec.qualities = map[external.ProjectID]reconcile.Quality{
			app.ID:   {Required: 40, Missing: 3, Mismatched: 1, Corrected: 5},
			other.ID: {Required: 7, Missing: 2, Mismatched: 0, Corrected: 1},
		}

		resp := f.readOK(t, app.Name)
		if !reflect.DeepEqual([]string(resp.Projects), []string{app.Name, other.Name}) {
			t.Errorf("projects = %v, want both registered projects", resp.Projects)
		}
		if len(resp.Stats) != 1 || resp.Stats[0].Project != app.Name {
			t.Fatalf("stats = %+v, want only %q", resp.Stats, app.Name)
		}
		want := reportedContentStats{Required: 40, Missing: 3, Mismatched: 1, Corrected: 5}
		if resp.Stats[0].ReportedContent != want {
			t.Errorf("reported_content = %+v, want %+v", resp.Stats[0].ReportedContent, want)
		}
		dataAssertQualityCalls(t, f.rec.qualityCalls, []external.ProjectID{app.ID}, dataNow, f.reader.loc)
	})

	t.Run("thirty-day cutoff", func(t *testing.T) {
		t.Parallel()
		f := dataNewFixture(t, []external.Project{app})
		f.now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
		f.led.lastSeq = 21
		periodStart, _ := statsPeriod(f.now, time.Local, statsFullDays)
		atBoundary := periodStart
		tooOld := atBoundary.Add(-time.Second)
		f.rec.qualityFn = func(_ external.ProjectID, since time.Time) reconcile.Quality {
			var quality reconcile.Quality
			if !atBoundary.Before(since) {
				quality.Required++
			}
			if !tooOld.Before(since) {
				quality.Required++
			}
			quality.Corrected = quality.Required
			return quality
		}

		first := f.readOK(t, "")
		if len(first.Stats) != 1 {
			t.Fatalf("stats = %+v", first.Stats)
		}
		if want := (reportedContentStats{Required: 1, Corrected: 1}); first.Stats[0].ReportedContent != want {
			t.Errorf("boundary reported_content = %+v, want %+v", first.Stats[0].ReportedContent, want)
		}
		if got := f.rec.qualityCalls[0].since; !got.Equal(periodStart) {
			t.Errorf("ContentQuality since = %v, want %v", got, periodStart)
		}

		f.now = f.now.Add(12 * time.Hour)
		qualitiesBefore := len(f.rec.qualityCalls)
		second := f.readOK(t, "")
		if len(second.Stats) != 1 {
			t.Fatalf("stats after cutoff = %+v", second.Stats)
		}
		if second.Stats[0].ReportedContent != (reportedContentStats{}) {
			t.Errorf("reported_content past cutoff = %+v, want zeros", second.Stats[0].ReportedContent)
		}
		if len(f.rec.qualityCalls) != qualitiesBefore+dataQualityCallsPerProject {
			t.Errorf("cutoff change did not invalidate stats cache: ContentQuality calls %d->%d",
				qualitiesBefore, len(f.rec.qualityCalls))
		}
	})

	t.Run("quality change invalidates cache", func(t *testing.T) {
		t.Parallel()
		f := dataNewFixture(t, []external.Project{app})
		f.now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
		f.led.lastSeq = 33
		f.led.metrics = []dataFakeMetric{{
			project: app.ID,
			metric:  ledger.Metric{Name: "tokens", Value: 100, At: f.now.Add(-time.Hour)},
		}}
		f.rec.qualities = map[external.ProjectID]reconcile.Quality{
			app.ID: {Required: 40, Missing: 3, Mismatched: 1, Corrected: 5},
		}

		first := f.readOK(t, "")
		if len(first.Stats) != 1 || first.Stats[0].ReportedContent.Required != 40 {
			t.Fatalf("initial stats = %+v", first.Stats)
		}
		seqBefore := f.led.lastSeq
		eventCallsBefore := len(f.led.eventsManyCalls)
		qualitiesBefore := len(f.rec.qualityCalls)
		second := f.readOK(t, "")
		if len(f.led.eventsManyCalls) != eventCallsBefore {
			t.Errorf("unchanged quality did not reuse stats cache: Events %d->%d",
				eventCallsBefore, len(f.led.eventsManyCalls))
		}
		if len(f.rec.qualityCalls) != qualitiesBefore {
			t.Errorf("cached read ContentQuality calls = %d, want %d", len(f.rec.qualityCalls), qualitiesBefore)
		}
		if !reflect.DeepEqual(first.Stats, second.Stats) {
			t.Errorf("cached stats = %+v, want %+v", second.Stats, first.Stats)
		}

		f.rec.qualities[app.ID] = reconcile.Quality{Required: 41, Missing: 2, Mismatched: 1, Corrected: 6}
		third := f.readOK(t, "")
		if f.led.lastSeq != seqBefore {
			t.Fatalf("lastSeq changed from %d to %d, want unchanged", seqBefore, f.led.lastSeq)
		}
		if len(f.led.eventsManyCalls) != eventCallsBefore {
			t.Errorf("quality change fetched events: Events %d->%d", eventCallsBefore, len(f.led.eventsManyCalls))
		}
		if len(f.rec.qualityCalls) != qualitiesBefore+dataQualityCallsPerProject {
			t.Errorf("quality change did not invalidate stats cache: ContentQuality calls %d->%d",
				qualitiesBefore, len(f.rec.qualityCalls))
		}
		want := reportedContentStats{Required: 41, Missing: 2, Mismatched: 1, Corrected: 6}
		if len(third.Stats) != 1 || third.Stats[0].ReportedContent != want || third.Stats[0].Tokens.Sum != 0 {
			t.Errorf("stats after quality change = %+v, want reported_content %+v and no metrics tokens", third.Stats, want)
		}
	})

	t.Run("fingerprint change invalidates cache per project", func(t *testing.T) {
		t.Parallel()
		f := dataNewFixture(t, []external.Project{other, app})
		f.now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
		f.led.lastSeq = 35
		f.rec.qualities = map[external.ProjectID]reconcile.Quality{
			app.ID:   {Required: 3, Corrected: 1},
			other.ID: {Required: 2},
		}
		f.rec.fingerprints = map[external.ProjectID]string{app.ID: "a1", other.ID: "b1"}
		f.led.metrics = []dataFakeMetric{
			{project: app.ID, metric: ledger.Metric{Item: 1, Kind: ledger.KindUnit, Name: "tokens", Value: 100, At: f.now.Add(-time.Hour)}},
			{project: other.ID, metric: ledger.Metric{Item: 2, Kind: ledger.KindUnit, Name: "tokens", Value: 200, At: f.now.Add(-time.Hour)}},
		}

		first := f.readOK(t, "")
		if len(first.Stats) != 2 {
			t.Fatalf("initial stats = %+v, want 2 projects", first.Stats)
		}
		if appOnly := f.readOK(t, app.Name); len(appOnly.Stats) != 1 {
			t.Fatalf("initial app stats = %+v, want 1 project", appOnly.Stats)
		}
		qualityBefore := len(f.rec.qualityCalls)
		second := f.readOK(t, "")
		if len(f.rec.qualityCalls) != qualityBefore {
			t.Errorf("cached all read called ContentQuality %d times, want %d", len(f.rec.qualityCalls), qualityBefore)
		}
		if len(second.Stats) != 2 || second.Stats[0].ReportedContent.Required != 3 {
			t.Errorf("cached stats = %+v, want app required 3 first", second.Stats)
		}
		f.readOK(t, app.Name)
		if len(f.rec.qualityCalls) != qualityBefore {
			t.Errorf("cached app read did not reuse stats: quality %d->%d",
				qualityBefore, len(f.rec.qualityCalls))
		}

		f.rec.fingerprints[other.ID] = "b2"
		qualityBefore = len(f.rec.qualityCalls)
		eventCallsBefore := len(f.led.eventsManyCalls)
		appResp := f.readOK(t, app.Name)
		if len(appResp.Stats) != 1 || appResp.Stats[0].Project != app.Name ||
			len(f.rec.qualityCalls) != qualityBefore || len(f.led.eventsManyCalls) != eventCallsBefore {
			t.Errorf("app-only read after other project fingerprint change recomputed: stats=%+v ContentQuality %d->%d Events %d->%d",
				appResp.Stats, qualityBefore, len(f.rec.qualityCalls), eventCallsBefore, len(f.led.eventsManyCalls))
		}
		allResp := f.readOK(t, "")
		if len(allResp.Stats) != 2 || len(f.rec.qualityCalls) != qualityBefore+2*dataQualityCallsPerProject ||
			len(f.led.eventsManyCalls) != eventCallsBefore {
			t.Errorf("all-projects read after fingerprint change did not recompute both: stats=%+v ContentQuality %d->%d Events %d->%d",
				allResp.Stats, qualityBefore, len(f.rec.qualityCalls), eventCallsBefore, len(f.led.eventsManyCalls))
		}
	})

	t.Run("fingerprint change without quality map change", func(t *testing.T) {
		t.Parallel()
		f := dataNewFixture(t, []external.Project{app})
		f.now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
		f.led.lastSeq = 36
		f.rec.qualities = map[external.ProjectID]reconcile.Quality{app.ID: {Required: 1}}
		f.rec.fingerprints = map[external.ProjectID]string{app.ID: "v1"}
		f.led.metrics = []dataFakeMetric{{
			project: app.ID,
			metric:  ledger.Metric{Item: 1, Kind: ledger.KindUnit, Name: "tokens", Value: 100, At: f.now.Add(-time.Hour)},
		}}
		f.readOK(t, "")
		qualityBefore := len(f.rec.qualityCalls)
		f.readOK(t, "")
		if len(f.rec.qualityCalls) != qualityBefore {
			t.Fatalf("cached read did not reuse stats: quality %d->%d",
				qualityBefore, len(f.rec.qualityCalls))
		}
		f.rec.fingerprints[app.ID] = "v2"
		next := f.readOK(t, "")
		if len(f.rec.qualityCalls) != qualityBefore+dataQualityCallsPerProject {
			t.Errorf("fingerprint change did not recompute: quality %d->%d",
				qualityBefore, len(f.rec.qualityCalls))
		}
		if len(next.Stats) != 1 || next.Stats[0].ReportedContent.Required != 1 {
			t.Errorf("stats after fingerprint change = %+v, want required 1", next.Stats)
		}
	})
}

// TestDataStatsCacheFailureDoesNotStore checks a failed stats read stores no
// cache entry and the next successful read computes and caches corrected stats.
func TestDataStatsCacheFailureDoesNotStore(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	f, app, _ := dataCacheFixture(t, now)
	f.rec.qualities = map[external.ProjectID]reconcile.Quality{
		app.ID: {Required: 4, Missing: 1, Corrected: 2},
	}
	sentinel := errors.New("quality failed")
	f.rec.errQuality = sentinel
	if _, err := f.tryRead(t, ""); !errors.Is(err, sentinel) {
		t.Fatalf("read error = %v, want %v", err, sentinel)
	}
	f.reader.statsCache.mu.Lock()
	entries := len(f.reader.statsCache.entries)
	f.reader.statsCache.mu.Unlock()
	if entries != 0 {
		t.Fatalf("stats cache entries after failure = %d, want 0", entries)
	}

	f.rec.errQuality = nil
	want := reportedContentStats{Required: 4, Missing: 1, Corrected: 2}
	resp := f.readOK(t, "")
	found := false
	for _, stat := range resp.Stats {
		if stat.Project == app.Name {
			found = true
			if stat.ReportedContent != want {
				t.Fatalf("stats after recovery = %+v, want reported_content %+v", stat.ReportedContent, want)
			}
		}
	}
	if !found {
		t.Fatalf("stats after recovery = %+v, want project %s", resp.Stats, app.Name)
	}
	qualityCalls := len(f.rec.qualityCalls)
	metricFilters := len(f.led.metricFilters)
	cached := f.readOK(t, "")
	if len(f.rec.qualityCalls) != qualityCalls || len(f.led.metricFilters) != metricFilters {
		t.Errorf("recovered read did not cache stats: ContentQuality %d->%d Metrics %d->%d",
			qualityCalls, len(f.rec.qualityCalls), metricFilters, len(f.led.metricFilters))
	}
	for _, stat := range cached.Stats {
		if stat.Project == app.Name && stat.ReportedContent != want {
			t.Errorf("cached stats = %+v, want reported_content %+v", stat.ReportedContent, want)
		}
	}
}

// TestDataStatsCacheHitRefreshesWindowTokens checks that a cached statistics
// read recomputes the token usage of the thirty, seven and one day windows from
// the current per-day tokens without calling ContentQuality again.
func TestDataStatsCacheHitRefreshesWindowTokens(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.reader.loc = time.UTC
	f.now = dataNow
	f.led.agentLinks = []ledger.AgentLink{{
		ID: 10, Project: app.ID, Item: 1, Kind: ledger.LinkWorkflow, Ref: "wf_15", At: dataNow.Add(-time.Hour),
	}}
	f.sess.sessions = []session.Session{{
		ID: 1, Name: "architect", Project: app.ID, RegisteredAt: dataNow.Add(-30 * 24 * time.Hour),
	}}
	f.tel.linkTokens = []dataLinkTokenRow{{link: 10, day: "2026-12-17", tokens: telemetry.Tokens{Input: 500}}}
	f.tel.splitTokens = []dataSplitTokenRow{{session: 1, day: "2026-12-17", attributed: "overhead", tokens: telemetry.Tokens{Input: 100}}}

	first := f.readOK(t, "")
	if len(first.Stats) != 1 || first.Stats[0].Tokens.Sum != 600 ||
		first.Stats[0].Windows.Day.Tokens.Sum != 600 || first.Stats[0].Windows.Week.Tokens.Sum != 600 {
		t.Fatalf("first stats = %+v, want 600 tokens in every window", first.Stats)
	}
	if want := (tokenAttributionStats{Attributed: 500, MainSessions: 100}); first.Stats[0].Tokens.Attribution != want ||
		first.Stats[0].Windows.Day.Tokens.Attribution != want || first.Stats[0].Windows.Week.Tokens.Attribution != want {
		t.Errorf("first attribution = %+v/%+v/%+v, want %+v in every window",
			first.Stats[0].Tokens.Attribution, first.Stats[0].Windows.Day.Tokens.Attribution,
			first.Stats[0].Windows.Week.Tokens.Attribution, want)
	}
	qualityCalls := len(f.rec.qualityCalls)

	f.tel.linkTokens = []dataLinkTokenRow{{link: 10, day: "2026-12-17", tokens: telemetry.Tokens{Input: 900}}}
	f.tel.splitTokens = []dataSplitTokenRow{{session: 1, day: "2026-12-17", attributed: "overhead", tokens: telemetry.Tokens{Input: 400}}}
	second := f.readOK(t, "")
	if len(f.rec.qualityCalls) != qualityCalls {
		t.Fatalf("cached read called ContentQuality %d->%d times", qualityCalls, len(f.rec.qualityCalls))
	}
	stats := second.Stats[0]
	if stats.Tokens.Sum != 1300 || stats.Windows.Day.Tokens.Sum != 1300 || stats.Windows.Week.Tokens.Sum != 1300 {
		t.Errorf("cached stats tokens = %d, %d, %d, want 1300 in every window",
			stats.Tokens.Sum, stats.Windows.Day.Tokens.Sum, stats.Windows.Week.Tokens.Sum)
	}
	if want := (tokenAttributionStats{Attributed: 900, MainSessions: 400}); stats.Tokens.Attribution != want ||
		stats.Windows.Day.Tokens.Attribution != want || stats.Windows.Week.Tokens.Attribution != want {
		t.Errorf("cached attribution = %+v/%+v/%+v, want %+v in every window",
			stats.Tokens.Attribution, stats.Windows.Day.Tokens.Attribution, stats.Windows.Week.Tokens.Attribution, want)
	}
	if len(stats.Tokens.Trend) != 30 || len(stats.Windows.Day.Tokens.Trend) != 1 || len(stats.Windows.Week.Tokens.Trend) != 7 {
		t.Errorf("cached token trends = %d, %d, %d points, want 30, 1, 7",
			len(stats.Tokens.Trend), len(stats.Windows.Day.Tokens.Trend), len(stats.Windows.Week.Tokens.Trend))
	}
}

// TestStatsWholeTokenUsage checks that Token usage sums linked attribution,
// main-session overhead and unlinked subagent tokens of the project's sessions,
// including ended sessions, while sessions without a default project are
// excluded and link split rows are not counted twice.
func TestStatsWholeTokenUsage(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{other, app})
	f.reader.loc = time.UTC
	f.now = dataNow
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect-app", Project: app.ID, RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer-app", Project: app.ID, RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 3, Name: "ended-app", Project: app.ID, RegisteredAt: dataNow.Add(-30 * 24 * time.Hour), RetiredAt: dataNow.Add(-5 * 24 * time.Hour)},
		{ID: 4, Name: "architect-other", Project: other.ID, RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 5, Name: "no-project", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	f.led.agentLinks = []ledger.AgentLink{
		{ID: 20, Project: app.ID, Item: 1, Kind: ledger.LinkWorkflow, Ref: "wf_app", At: dataNow.Add(-2 * time.Hour)},
		{ID: 30, Project: other.ID, Item: 2, Kind: ledger.LinkWorkflow, Ref: "wf_other", At: dataNow.Add(-2 * time.Hour)},
	}
	f.tel.linkTokens = []dataLinkTokenRow{
		{link: 20, day: "2026-12-17", tokens: telemetry.Tokens{Input: 1000}},
		{link: 30, day: "2026-12-17", tokens: telemetry.Tokens{Input: 5000}},
	}
	f.tel.splitTokens = []dataSplitTokenRow{
		{session: 1, day: "2026-12-17", attributed: "overhead", tokens: telemetry.Tokens{Input: 300, Output: 100}},
		{session: 2, day: "2026-12-17", attributed: "overhead", tokens: telemetry.Tokens{CacheRead: 200}},
		{session: 2, day: "2026-12-17", attributed: "unattributed", tokens: telemetry.Tokens{Output: 50}},
		{session: 1, day: "2026-12-17", attributed: "link", tokens: telemetry.Tokens{Input: 7777}},
		{session: 3, day: "2026-12-14", attributed: "overhead", tokens: telemetry.Tokens{Input: 400}},
		{session: 1, day: "2026-12-14", attributed: "unattributed", tokens: telemetry.Tokens{CacheCreation: 80}},
		{session: 2, day: "2026-12-08", attributed: "overhead", tokens: telemetry.Tokens{Input: 40}},
		{session: 1, day: "2026-11-17", attributed: "overhead", tokens: telemetry.Tokens{Input: 9999}},
		{session: 4, day: "2026-12-17", attributed: "overhead", tokens: telemetry.Tokens{Output: 400}},
		{session: 4, day: "2026-12-17", attributed: "unattributed", tokens: telemetry.Tokens{Input: 100}},
		{session: 5, day: "2026-12-17", attributed: "overhead", tokens: telemetry.Tokens{Input: 12345}},
		{session: 5, day: "2026-12-17", attributed: "unattributed", tokens: telemetry.Tokens{Output: 54321}},
	}

	checkTrend := func(t *testing.T, label string, tokens tokenStats, want map[string]tokenTrendPoint) {
		t.Helper()
		if len(tokens.Trend) != 30 {
			t.Fatalf("%s token trend points = %d, want 30", label, len(tokens.Trend))
		}
		var total int64
		for _, point := range tokens.Trend {
			total += point.Sum
			if point.Date == "2026-11-17" {
				t.Errorf("%s token trend includes date before local window: %+v", label, point)
			}
			if wantPoint, ok := want[point.Date]; ok {
				if point != wantPoint {
					t.Errorf("%s token trend point %s = %+v, want %+v", label, point.Date, point, wantPoint)
				}
			} else if point.Sum != 0 || point.Input != 0 || point.Output != 0 ||
				point.CacheRead != 0 || point.CacheCreation != 0 {
				t.Errorf("%s token trend point %s = %+v, want zeros", label, point.Date, point)
			}
			if point.Sum != point.Input+point.Output+point.CacheRead+point.CacheCreation {
				t.Errorf("%s token trend point %s sum %d != categories", label, point.Date, point.Sum)
			}
		}
		if total != tokens.Sum {
			t.Errorf("%s token trend total = %d, want %d", label, total, tokens.Sum)
		}
	}
	wantAppTrend := map[string]tokenTrendPoint{
		"2026-12-17": {Date: "2026-12-17", Sum: 1650, Input: 1300, Output: 150, CacheRead: 200},
		"2026-12-14": {Date: "2026-12-14", Sum: 480, Input: 400, CacheCreation: 80},
		"2026-12-08": {Date: "2026-12-08", Sum: 40, Input: 40},
	}
	checkApp := func(t *testing.T, label string, stats projectStats) {
		t.Helper()
		if stats.Tokens.Sum != 2170 || stats.Tokens.Input != 1740 || stats.Tokens.Output != 150 ||
			stats.Tokens.CacheRead != 200 || stats.Tokens.CacheCreation != 80 {
			t.Errorf("%s tokens = %+v, want sum 2170 with categories 1740/150/200/80", label, stats.Tokens)
		}
		wantAttribution := tokenAttributionStats{Attributed: 1000, MainSessions: 1040, UnlinkedSubagents: 130}
		if stats.Tokens.Attribution != wantAttribution {
			t.Errorf("%s attribution = %+v, want %+v", label, stats.Tokens.Attribution, wantAttribution)
		}
		if got := stats.Tokens.Attribution.Attributed + stats.Tokens.Attribution.MainSessions +
			stats.Tokens.Attribution.UnlinkedSubagents; got != stats.Tokens.Sum {
			t.Errorf("%s attribution sum = %d, want token sum %d", label, got, stats.Tokens.Sum)
		}
		checkTrend(t, label, stats.Tokens, wantAppTrend)

		windowCases := []struct {
			name            string
			tokens          tokenStats
			wantSum         int64
			wantAttribution tokenAttributionStats
			wantDates       int
		}{
			{"1d", stats.Windows.Day.Tokens, 1650, tokenAttributionStats{Attributed: 1000, MainSessions: 600, UnlinkedSubagents: 50}, 1},
			{"7d", stats.Windows.Week.Tokens, 2130, tokenAttributionStats{Attributed: 1000, MainSessions: 1000, UnlinkedSubagents: 130}, 7},
		}
		for _, tc := range windowCases {
			if tc.tokens.Sum != tc.wantSum || tc.tokens.Attribution != tc.wantAttribution {
				t.Errorf("%s %s tokens = %+v, want sum %d attribution %+v", label, tc.name, tc.tokens, tc.wantSum, tc.wantAttribution)
			}
			if len(tc.tokens.Trend) != tc.wantDates {
				t.Errorf("%s %s token trend points = %d, want %d", label, tc.name, len(tc.tokens.Trend), tc.wantDates)
			}
			var trendSum int64
			for _, point := range tc.tokens.Trend {
				trendSum += point.Sum
			}
			if trendSum != tc.wantSum {
				t.Errorf("%s %s token trend total = %d, want %d", label, tc.name, trendSum, tc.wantSum)
			}
		}
	}
	checkOther := func(t *testing.T, stats projectStats) {
		t.Helper()
		if stats.Tokens.Sum != 5500 || stats.Tokens.Input != 5100 || stats.Tokens.Output != 400 ||
			stats.Tokens.CacheRead != 0 || stats.Tokens.CacheCreation != 0 {
			t.Errorf("other tokens = %+v, want sum 5500 with categories 5100/400/0/0", stats.Tokens)
		}
		wantAttribution := tokenAttributionStats{Attributed: 5000, MainSessions: 400, UnlinkedSubagents: 100}
		if stats.Tokens.Attribution != wantAttribution {
			t.Errorf("other attribution = %+v, want %+v", stats.Tokens.Attribution, wantAttribution)
		}
		checkTrend(t, "other", stats.Tokens, map[string]tokenTrendPoint{
			"2026-12-17": {Date: "2026-12-17", Sum: 5500, Input: 5100, Output: 400},
		})
		for _, window := range []struct {
			name   string
			tokens tokenStats
			dates  int
		}{
			{"1d", stats.Windows.Day.Tokens, 1},
			{"7d", stats.Windows.Week.Tokens, 7},
		} {
			if window.tokens.Sum != 5500 || window.tokens.Attribution != wantAttribution || len(window.tokens.Trend) != window.dates {
				t.Errorf("other %s tokens = %+v, want sum 5500 attribution %+v with %d dates",
					window.name, window.tokens, wantAttribution, window.dates)
			}
		}
	}

	single := f.readOK(t, app.Name)
	if len(single.Stats) != 1 || single.Stats[0].Project != app.Name {
		t.Fatalf("single-project stats = %+v, want only %s", single.Stats, app.Name)
	}
	checkApp(t, "single", single.Stats[0])
	if len(f.tel.splitTokensCalls) != 1 ||
		!reflect.DeepEqual(f.tel.splitTokensCalls[0].sessions, []session.SessionID{1, 2, 3}) ||
		f.tel.splitTokensCalls[0].from != "2026-11-18" || f.tel.splitTokensCalls[0].to != "2026-12-17" {
		t.Errorf("SessionTokensByDay calls after single read = %+v, want sessions [1 2 3] from 2026-11-18 to 2026-12-17",
			f.tel.splitTokensCalls)
	}

	all := f.readOK(t, "")
	if len(all.Stats) != 2 || all.Stats[0].Project != app.Name || all.Stats[1].Project != other.Name {
		t.Fatalf("all-project stats = %+v, want %s then %s", all.Stats, app.Name, other.Name)
	}
	checkApp(t, "all", all.Stats[0])
	checkOther(t, all.Stats[1])
	if len(f.tel.splitTokensCalls) != 3 {
		t.Fatalf("SessionTokensByDay calls = %+v, want one more call per project", f.tel.splitTokensCalls)
	}
	allCalls := f.tel.splitTokensCalls[1:]
	if !reflect.DeepEqual(allCalls[0].sessions, []session.SessionID{1, 2, 3}) ||
		allCalls[0].from != "2026-11-18" || allCalls[0].to != "2026-12-17" {
		t.Errorf("all-project app SessionTokensByDay call = %+v, want sessions [1 2 3] from 2026-11-18 to 2026-12-17", allCalls[0])
	}
	if !reflect.DeepEqual(allCalls[1].sessions, []session.SessionID{4}) ||
		allCalls[1].from != "2026-11-18" || allCalls[1].to != "2026-12-17" {
		t.Errorf("all-project other SessionTokensByDay call = %+v, want sessions [4] from 2026-11-18 to 2026-12-17", allCalls[1])
	}
}

// TestDataStatsReaderLocation checks that readStats passes the reader's time
// zone to buildStats so records near midnight land on the local date.
func TestDataStatsReaderLocation(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.reader.loc = time.FixedZone("UTC+8", 8*60*60)
	f.now = dataNow
	at := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	f.led.items = []ledger.Item{{
		ID: 1, Project: app.ID, Kind: ledger.KindUnit, Title: "landed unit",
		Status: ledger.EventLanded, Ended: true, EndedAt: at,
	}}
	f.led.agentLinks = []ledger.AgentLink{{
		ID: 10, Project: app.ID, Item: 1, Kind: ledger.LinkWorkflow, Ref: "wf_15", At: at,
	}}
	f.tel.linkTokens = []dataLinkTokenRow{{
		link: 10, day: "2026-12-17", tokens: telemetry.Tokens{Input: 500},
	}}
	f.led.events = []dataFakeEvent{{
		project: app.ID,
		record:  ledger.EventRecord{Item: 1, Event: ledger.EventReturned, At: at},
	}}

	resp := f.readOK(t, "")
	if len(resp.Stats) != 1 {
		t.Fatalf("stats = %+v", resp.Stats)
	}
	stats := resp.Stats[0]
	if sums := statsTokenSums(stats.Tokens.Trend); !reflect.DeepEqual(sums, map[string]int64{"2026-12-17": 500}) {
		t.Errorf("token trend sums = %v, want {2026-12-17: 500}", sums)
	}
	if counts := statsReturnedCounts(stats.Returned.Trend); !reflect.DeepEqual(counts, map[string]int{"2026-12-17": 1}) {
		t.Errorf("returned trend counts = %v, want {2026-12-17: 1}", counts)
	}
	tokenDay := false
	for _, point := range stats.Tokens.Trend {
		if point.Date == "2026-12-16" {
			tokenDay = true
			if point.Sum != 0 {
				t.Errorf("token trend on 2026-12-16 = %d, want 0", point.Sum)
			}
		}
	}
	if !tokenDay {
		t.Errorf("token trend has no point for 2026-12-16")
	}
	returnedDay := false
	for _, point := range stats.Returned.Trend {
		if point.Date == "2026-12-16" {
			returnedDay = true
			if point.Count != 0 {
				t.Errorf("returned trend on 2026-12-16 = %d, want 0", point.Count)
			}
		}
	}
	if !returnedDay {
		t.Errorf("returned trend has no point for 2026-12-16")
	}
}

func dataErrorFixture(t *testing.T) *dataFixture {
	t.Helper()
	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.useChecks()
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	f.led.items = []ledger.Item{
		{
			ID: 10, Project: app.ID, Kind: ledger.KindTask, Title: "task", Issue: 10,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 11, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "unit", Issue: 11,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 90, Project: app.ID, Kind: ledger.KindUnit, Title: "old item", Issue: 90,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-30 * 24 * time.Hour), Ended: true, EndedAt: dataNow.Add(-30 * 24 * time.Hour),
		},
		{
			ID: 91, Project: app.ID, Kind: ledger.KindUnit, Title: "formed item", Issue: 91,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-2 * time.Hour), Ended: true, EndedAt: dataNow.Add(-2 * time.Hour),
		},
	}
	f.led.summaries = map[ledger.ItemID]string{10: "0"}
	f.led.pendings = []ledger.Pending{{
		ID: 1, Project: app.ID, Item: 11, Kind: ledger.PendingDecision,
		Question: "Q", RaisedBy: 1, RaisedAt: dataNow.Add(-time.Hour),
	}}
	f.led.decisions = []ledger.Decision{{
		ID: 1, Project: app.ID, Item: 90, Question: "D",
		Options: []string{"x"}, By: 1, At: dataNow.Add(-time.Hour),
	}}
	f.led.waits = []ledger.Wait{{
		ID: 1, Project: app.ID, Item: 11, Kind: ledger.WaitLoad,
		Reason: "load", StartedAt: dataNow.Add(-time.Hour), StartedBy: 2,
	}}
	f.rec.anomalies = []reconcile.Anomaly{{
		ID: 1, Project: app.ID, Kind: reconcile.KindOverdue,
		Text: "A", Since: dataNow.Add(-time.Hour),
		Recipients: []session.SessionID{1},
	}}
	return f
}

// TestDataBatchReads checks one request issues one BlockedMany for active units
// and one GetMany for referenced items without per-item Get or Blocked calls.
func TestDataBatchReads(t *testing.T) {
	t.Parallel()

	app := external.Project{ID: 1, Name: "example/app"}
	f := dataNewFixture(t, []external.Project{app})
	f.useChecks()
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer", RegisteredAt: dataNow.Add(-30 * 24 * time.Hour)},
	}
	oldEnded := dataNow.Add(-30 * 24 * time.Hour)
	f.led.items = []ledger.Item{
		{
			ID: 10, Project: app.ID, Kind: ledger.KindTask, Title: "task", Issue: 10,
			Owner: 1, Status: ledger.EventCreated, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 11, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "active unit", Issue: 11,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 12, Parent: 10, Project: app.ID, Kind: ledger.KindUnit, Title: "blocked unit", Issue: 12,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventDispatched, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 14, Parent: 70, Project: app.ID, Kind: ledger.KindUnit, Title: "unit under old task", Issue: 14,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 70, Project: app.ID, Kind: ledger.KindTask, Title: "old task", Issue: 70,
			Owner: 1, Status: ledger.EventCompleted, StatusAt: oldEnded, Ended: true, EndedAt: oldEnded,
		},
		{
			ID: 51, Project: app.ID, Kind: ledger.KindUnit, Title: "recent finished", Issue: 51,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-time.Hour), Ended: true, EndedAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 40, Parent: 11, Project: app.ID, Kind: ledger.KindWorkItem, Title: "work 40",
			Owner: 1, Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour),
		},
		{
			ID: 60, Parent: 11, Project: app.ID, Kind: ledger.KindWorkItem, Title: "work 60",
			Owner: 1, Status: ledger.EventStarted, StatusAt: dataNow.Add(-time.Hour),
		},
	}
	f.led.summaries = map[ledger.ItemID]string{10: "2 units", 70: "1 unit"}
	f.led.blocked = map[ledger.ItemID]*ledger.Blocking{
		12: {
			Step:         ledger.StepStart,
			Dependencies: []ledger.Dependency{{On: 40, Until: ledger.EventLanded, Blocks: ledger.StepStart}},
		},
	}
	f.led.pendings = []ledger.Pending{
		{
			ID: 1, Project: app.ID, Item: 11, Kind: ledger.PendingDecision,
			Question: "active pending", RaisedBy: 1, RaisedAt: dataNow.Add(-2 * time.Hour),
		},
		{
			ID: 2, Project: app.ID, Item: 40, Kind: ledger.PendingBlocker,
			Question: "work pending", RaisedBy: 1, RaisedAt: dataNow.Add(-time.Hour),
		},
	}
	f.led.decisions = []ledger.Decision{
		{ID: 1, Project: app.ID, Item: 51, Question: "finished decision", By: 1, At: dataNow.Add(-time.Hour)},
		{ID: 2, Project: app.ID, Item: 40, Question: "work decision", By: 1, At: dataNow.Add(-2 * time.Hour)},
		{ID: 3, Project: app.ID, Question: "no item", By: 1, At: dataNow.Add(-3 * time.Hour)},
	}
	item40 := ledger.ItemID(40)
	item60 := ledger.ItemID(60)
	f.rec.anomalies = []reconcile.Anomaly{
		{
			ID: 1, Project: app.ID, Kind: reconcile.KindOverdue, Item: &item60,
			Text: "anomaly 60", Since: dataNow.Add(-time.Hour), Recipients: []session.SessionID{1},
		},
		{
			ID: 2, Project: app.ID, Kind: reconcile.KindOverdue, Item: &item40,
			Text: "anomaly 40", Since: dataNow.Add(-2 * time.Hour), Recipients: []session.SessionID{2},
		},
	}

	resp := f.readOK(t, "example/app")
	if got := f.log.count("ledger.Get"); got != 0 {
		t.Errorf("Get calls = %d, want 0", got)
	}
	if got := f.log.count("ledger.Blocked"); got != 0 {
		t.Errorf("Blocked calls = %d, want 0", got)
	}
	if got := f.log.count("ledger.BlockedMany"); got != 1 {
		t.Errorf("BlockedMany calls = %d, want 1", got)
	}
	if len(f.led.blockedManyCalls) != 1 {
		t.Fatalf("BlockedMany call records = %d, want 1", len(f.led.blockedManyCalls))
	}
	if got, want := dataSortedIDs(f.led.blockedManyCalls[0]), []ledger.ItemID{11, 12, 14}; !reflect.DeepEqual(got, want) {
		t.Errorf("BlockedMany ids = %v, want %v", got, want)
	}
	if got := f.log.count("ledger.GetMany"); got != 1 {
		t.Errorf("GetMany calls = %d, want 1", got)
	}
	if len(f.led.getManyCalls) != 1 {
		t.Fatalf("GetMany call records = %d, want 1", len(f.led.getManyCalls))
	}
	requested := f.led.getManyCalls[0]
	if got, want := dataSortedIDs(requested), []ledger.ItemID{40, 60, 70}; !reflect.DeepEqual(got, want) {
		t.Errorf("GetMany ids = %v, want %v", got, want)
	}
	unique := make(map[ledger.ItemID]bool, len(requested))
	for _, id := range requested {
		if unique[id] {
			t.Errorf("GetMany requested duplicate id %d: %v", id, requested)
		}
		unique[id] = true
	}

	if got, want := dataTaskIDs(resp.Active.Tasks), []ledger.ItemID{10, 70}; !reflect.DeepEqual(got, want) {
		t.Errorf("active task ids = %v, want %v", got, want)
	}
	oldTask := dataFindTask(t, resp.Active, 70)
	if len(oldTask.Units) != 1 || oldTask.Units[0].Item.ID != 14 {
		t.Errorf("old task units = %+v, want unit 14", oldTask.Units)
	}
	dataAssertBlocked(t, "unit12 blocked", dataFindUnit(t, resp.Active, 12).Blocked, []blockedEntry{
		{Kind: blockedKindDependency, Text: "waiting for Work item 40 to land", Until: dataEventPtr(ledger.EventLanded)},
	})
	waitingItems := make(map[ledger.PendingID]*itemView)
	for _, entry := range resp.Waiting {
		waitingItems[entry.ID] = entry.Item
	}
	if item := waitingItems[1]; item == nil || item.ID != 11 {
		t.Errorf("waiting[1].item = %+v, want item 11", item)
	}
	if item := waitingItems[2]; item == nil || item.ID != 40 {
		t.Errorf("waiting[2].item = %+v, want item 40", item)
	}
	decisionItems := make(map[ledger.DecisionID]*itemView)
	for _, entry := range resp.Decisions {
		decisionItems[entry.ID] = entry.Item
		if entry.Category != "agent" {
			t.Errorf("decision[%d].category = %q, want agent", entry.ID, entry.Category)
		}
		if entry.DismissAnomalyIDs == nil || len(entry.DismissAnomalyIDs) != 0 {
			t.Errorf("decision[%d].dismiss_anomaly_ids = %#v, want empty non-nil", entry.ID, entry.DismissAnomalyIDs)
		}
	}
	if item := decisionItems[1]; item == nil || item.ID != 51 {
		t.Errorf("decision[1].item = %+v, want item 51", item)
	}
	if item := decisionItems[2]; item == nil || item.ID != 40 {
		t.Errorf("decision[2].item = %+v, want item 40", item)
	}
	if item := decisionItems[3]; item != nil {
		t.Errorf("decision[3].item = %+v, want nil", item)
	}
	anomalyItems := make(map[reconcile.AnomalyID]*itemView)
	for _, entry := range resp.Anomalies {
		anomalyItems[entry.ID] = entry.Item
	}
	if item := anomalyItems[1]; item == nil || item.ID != 60 {
		t.Errorf("anomaly[1].item = %+v, want item 60", item)
	}
	if item := anomalyItems[2]; item == nil || item.ID != 40 {
		t.Errorf("anomaly[2].item = %+v, want item 40", item)
	}

	warm := f.readOK(t, "example/app")
	if !reflect.DeepEqual(warm, resp) {
		t.Errorf("warm read = %+v, want same content as first read %+v", warm, resp)
	}
	wantCounts := map[string]int{
		"ledger.GetMany":                      1,
		"ledger.BlockedMany":                  0,
		"ledger.Get":                          0,
		"ledger.Blocked":                      0,
		"ledger.List":                         0,
		"ledger.Summary":                      2,
		"ledger.Pendings":                     1,
		"ledger.Decisions":                    1,
		"ledger.Waits":                        1,
		"ledger.Metrics":                      0,
		"train.CheckDurations":                1,
		"ledger.EventsSince":                  0,
		"reconcile.ContentQuality":            0,
		"reconcile.ContentQualityFingerprint": 1,
		"reconcile.History":                   1,
	}
	counts := f.log.counts()
	for method, want := range wantCounts {
		if got := counts[method]; got != want {
			t.Errorf("warm read %s calls = %d, want %d", method, got, want)
		}
	}
}

// TestDataErrorPropagation checks that an error from any lower service method
// fails the whole read and is returned unchanged.
func TestDataErrorPropagation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		method string
		set    func(f *dataFixture, err error)
	}{
		{"external.List", func(f *dataFixture, err error) { f.ext.errList = err }},
		{"external.Find", func(f *dataFixture, err error) { f.ext.errFind = err }},
		{"session.All", func(f *dataFixture, err error) { f.sess.errAll = err }},
		{"ledger.List", func(f *dataFixture, err error) { f.led.errList = err }},
		{"ledger.GetMany", func(f *dataFixture, err error) { f.led.errGetMany = err }},
		{"ledger.Summary", func(f *dataFixture, err error) { f.led.errSummary = err }},
		{"ledger.EventsMany", func(f *dataFixture, err error) { f.led.errEventsMany = err }},
		{"ledger.BlockedMany", func(f *dataFixture, err error) { f.led.errBlockedMany = err }},
		{"ledger.Pendings", func(f *dataFixture, err error) { f.led.errPendings = err }},
		{"ledger.Decisions", func(f *dataFixture, err error) { f.led.errDecisions = err }},
		{"ledger.Waits", func(f *dataFixture, err error) { f.led.errWaits = err }},
		{"ledger.Metrics", func(f *dataFixture, err error) { f.led.errMetrics = err }},
		{"train.CheckDurations", func(f *dataFixture, err error) { f.reader.checks.(*dataFakeChecks).err = err }},
		{"ledger.AgentLinks", func(f *dataFixture, err error) { f.led.errAgentLinks = err }},
		{"ledger.Usual", func(f *dataFixture, err error) { f.led.errUsual = err }},
		{"ledger.LastRecorded", func(f *dataFixture, err error) { f.led.errLastRecord = err }},
		{"ledger.LastSeq", func(f *dataFixture, err error) { f.led.errLastSeq = err }},
		{"reconcile.Current", func(f *dataFixture, err error) { f.rec.errCurrent = err }},
		{"reconcile.History", func(f *dataFixture, err error) { f.rec.errHistory = err }},
		{"reconcile.ContentQuality", func(f *dataFixture, err error) { f.rec.errQuality = err }},
		{"reconcile.ContentQualityFingerprint", func(f *dataFixture, err error) { f.rec.errFingerprint = err }},
		{"telemetry.LastReceived", func(f *dataFixture, err error) { f.tel.errLastReceived = err }},
		{"telemetry.LinkTokensByDay", func(f *dataFixture, err error) { f.tel.errLinkTokens = err }},
		{"telemetry.SessionTokensByDay", func(f *dataFixture, err error) { f.tel.errSessionTokens = err }},
		{"notify.ReadStates", func(f *dataFixture, err error) { f.notif.errReadStates = err }},
		{"notify.Shelved", func(f *dataFixture, err error) { f.notif.errShelved = err }},
	}

	base := dataErrorFixture(t)
	base.readOK(t, "example/app")
	for _, tc := range cases {
		if base.log.count(tc.method) == 0 {
			t.Errorf("baseline read did not call %s", tc.method)
		}
	}

	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			t.Parallel()
			f := dataErrorFixture(t)
			sentinel := errors.New("fake failure: " + tc.method)
			tc.set(f, sentinel)
			_, err := f.tryRead(t, "example/app")
			if err == nil {
				t.Fatal("read succeeded, want error")
			}
			if !errors.Is(err, sentinel) || err.Error() != sentinel.Error() {
				t.Errorf("error = %v, want sentinel returned unchanged", err)
			}
			dataAssertCallsUseTx(t, f)
			if f.log.count(tc.method) == 0 {
				t.Errorf("fake method %s was not called", tc.method)
			}
		})
	}
}

// TestDataQueryCountUnaffectedByEndedItems checks that adding many ended items
// keeps the same batched EventsMany and Metrics calls used by statistics.
func TestDataQueryCountUnaffectedByEndedItems(t *testing.T) {
	t.Parallel()

	f := newScopeFixture(t)
	first := f.readOK(t, "")
	before := f.log.counts()
	if len(first.Finished) != 2 {
		t.Fatalf("baseline finished len = %d, want 2", len(first.Finished))
	}

	for i := 0; i < 1000; i++ {
		id := ledger.ItemID(10000 + i)
		project := external.ProjectID(1 + i%2)
		f.led.items = append(f.led.items, ledger.Item{
			ID: id, Project: project, Kind: ledger.KindUnit, Title: "ended item", Issue: int(id),
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: dataNow.Add(-time.Hour), Ended: true, EndedAt: dataNow.Add(-time.Hour),
		})
	}
	f.led.lastSeq++

	second := f.readOK(t, "")
	after := f.log.counts()
	for method, want := range before {
		if after[method] != want {
			t.Errorf("%s calls changed from %d to %d after adding ended items", method, want, after[method])
		}
	}
	if after["ledger.Events"] != 0 {
		t.Errorf("ledger.Events calls = %d, want 0 with batched reads", after["ledger.Events"])
	}
	if after["ledger.Metrics"] != before["ledger.Metrics"] {
		t.Errorf("ledger.Metrics calls = %d, want %d with batched item metrics",
			after["ledger.Metrics"], before["ledger.Metrics"])
	}
	if got := len(dataRequestedIDs(f.led.eventsManyCalls[len(f.led.eventsManyCalls)-2:])); got < 1002 {
		t.Errorf("batched EventsMany requested %d ids, want at least 1002", got)
	}
	if len(second.Finished) != len(first.Finished)+1000 {
		t.Errorf("finished len = %d, want %d", len(second.Finished), len(first.Finished)+1000)
	}
}

// TestDataNoProjects checks that a registry with no projects returns empty
// lists in every section.
func TestDataNoProjects(t *testing.T) {
	t.Parallel()

	f := dataNewFixture(t, nil)
	resp := f.readOK(t, "")
	if len(resp.Projects) != 0 || len(resp.Waiting) != 0 || len(resp.Active.Tasks) != 0 ||
		len(resp.Active.Units) != 0 || len(resp.Anomalies) != 0 || len(resp.Stats) != 0 ||
		len(resp.Finished) != 0 || len(resp.Decisions) != 0 || len(resp.Sessions) != 0 {
		t.Errorf("response = %+v, want every section empty", resp)
	}
	if resp.Projects == nil || resp.Waiting == nil || resp.Active.Tasks == nil || resp.Active.Units == nil ||
		resp.Anomalies == nil || resp.Stats == nil || resp.Finished == nil || resp.Decisions == nil || resp.Sessions == nil {
		t.Errorf("response has nil lists: %+v", resp)
	}
	if len(f.rec.currentProjects) != 1 || len(f.rec.currentProjects[0]) != 0 {
		t.Errorf("Current projects = %v, want one empty call", f.rec.currentProjects)
	}
	if len(f.rec.historyCalls) != 0 {
		t.Errorf("History calls = %+v, want none without projects", f.rec.historyCalls)
	}
	emptyWindow := anomalyWindow{
		ByKind:            wireSlice[anomalyKindSummary]{},
		TopDismissReasons: wireSlice[anomalyReasonSummary]{},
	}
	wantSummary := anomalySummary{
		Windows:            anomalyWindows{Days1: emptyWindow, Days7: emptyWindow, Days30: emptyWindow},
		ImprovementSignals: wireSlice[anomalyImprovementSignal]{},
		ActiveDetails:      wireSlice[anomalyActiveDetail]{},
	}
	if !reflect.DeepEqual(resp.AnomalySummary, wantSummary) {
		t.Errorf("anomaly summary = %+v, want %+v", resp.AnomalySummary, wantSummary)
	}
}

func dataCacheFixture(t *testing.T, now time.Time) (*dataFixture, external.Project, external.Project) {
	t.Helper()
	app := external.Project{ID: 1, Name: "example/app"}
	other := external.Project{ID: 2, Name: "owner/other"}
	f := dataNewFixture(t, []external.Project{app, other})
	f.now = now
	f.sess.sessions = []session.Session{
		{ID: 1, Name: "architect", RegisteredAt: now.Add(-30 * 24 * time.Hour)},
		{ID: 2, Name: "engineer", RegisteredAt: now.Add(-30 * 24 * time.Hour)},
	}
	f.led.lastSeq = 41
	f.led.items = []ledger.Item{
		{
			ID: 101, Project: app.ID, Kind: ledger.KindUnit, Title: "recent app unit", Issue: 101,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: now.Add(-time.Hour), Ended: true, EndedAt: now.Add(-time.Hour),
		},
		{
			ID: 102, Project: app.ID, Kind: ledger.KindUnit, Title: "active app unit", Issue: 102,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: now.Add(-30 * time.Minute),
		},
		{
			ID: 201, Project: other.ID, Kind: ledger.KindUnit, Title: "recent other unit", Issue: 201,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventLanded,
			StatusAt: now.Add(-2 * time.Hour), Ended: true, EndedAt: now.Add(-2 * time.Hour),
		},
		{
			ID: 202, Project: other.ID, Kind: ledger.KindUnit, Title: "active other unit", Issue: 202,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: now.Add(-90 * time.Minute),
		},
	}
	f.led.metrics = []dataFakeMetric{
		{project: app.ID, metric: ledger.Metric{Item: 101, Kind: ledger.KindUnit, Name: "tokens", Value: 100, At: now.Add(-time.Hour)}},
		{project: other.ID, metric: ledger.Metric{Item: 201, Kind: ledger.KindUnit, Name: "tokens", Value: 200, At: now.Add(-2 * time.Hour)}},
	}
	f.led.agentLinks = []ledger.AgentLink{
		{ID: 1, Project: app.ID, Item: 101, Kind: ledger.LinkWorkflow, Ref: "wf_app", At: now.Add(-2 * time.Hour)},
		{ID: 2, Project: other.ID, Item: 201, Kind: ledger.LinkWorkflow, Ref: "wf_other", At: now.Add(-2 * time.Hour)},
	}
	day := telemetry.Day(now.In(time.Local).Format("2006-01-02"))
	f.tel.linkTokens = []dataLinkTokenRow{
		{link: 1, day: day, tokens: telemetry.Tokens{Input: 60, Output: 40}},
		{link: 2, day: day, tokens: telemetry.Tokens{CacheRead: 120, CacheCreation: 80}},
	}
	f.led.events = []dataFakeEvent{
		{project: app.ID, record: ledger.EventRecord{Item: 101, Event: ledger.EventReturned, At: now.Add(-time.Hour)}},
		{project: other.ID, record: ledger.EventRecord{Item: 201, Event: ledger.EventReturned, At: now.Add(-2 * time.Hour)}},
	}
	return f, app, other
}

func dataStatsCacheEntry(t *testing.T, f *dataFixture) dataCacheEntry[wireSlice[projectStats]] {
	t.Helper()
	f.reader.statsCache.mu.Lock()
	defer f.reader.statsCache.mu.Unlock()
	entry, ok := f.reader.statsCache.entries[""]
	if !ok {
		t.Fatal("stats cache has no entry for all projects")
	}
	return entry
}

// TestDataStatsHorizon checks when a CI record leaves the local calendar
// statistics window and how future records expire the cache.
func TestDataStatsHorizon(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, loc)
	start, _ := statsPeriod(now, loc, statsFullDays)
	cases := []struct {
		name    string
		at      time.Time
		want    time.Time
		wantHit bool
	}{
		{
			name:    "record inside window leaves after thirty local days",
			at:      time.Date(2026, 12, 1, 23, 30, 0, 0, loc),
			want:    time.Date(2026, 12, 31, 0, 0, 0, 0, loc),
			wantHit: true,
		},
		{
			name:    "period start record leaves at period end",
			at:      start,
			want:    time.Date(2026, 12, 18, 0, 0, 0, 0, loc),
			wantHit: true,
		},
		{
			name: "record before window start has no horizon",
			at:   start.Add(-time.Second),
		},
		{
			name:    "future record expires at its write time",
			at:      now.Add(30 * time.Second),
			want:    now.Add(30 * time.Second),
			wantHit: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := dataStatsHorizon(tc.at, start, now, loc)
			if ok != tc.wantHit {
				t.Fatalf("dataStatsHorizon(%v) ok = %v, want %v", tc.at, ok, tc.wantHit)
			}
			if ok && !got.Equal(tc.want) {
				t.Errorf("dataStatsHorizon(%v) = %v, want %v", tc.at, got, tc.want)
			}
		})
	}
}

func dataListCalls(filters []ledger.Filter) int {
	return len(filters)
}

func dataOpenListCalls(filters []ledger.Filter) int {
	count := 0
	for _, filter := range filters {
		if filter.Ended != nil && !*filter.Ended {
			count++
		}
	}
	return count
}

func dataEndedListCalls(filters []ledger.Filter) int {
	count := 0
	for _, filter := range filters {
		if filter.Ended != nil && *filter.Ended {
			count++
		}
	}
	return count
}

func dataBlockedManyCalls(calls [][]ledger.ItemID) int {
	return len(calls)
}

// TestDataCacheReuse checks unchanged ledgers reuse cached finished and
// thirty-day statistics separated by queried project, and scope changes
// recompute them.
func TestDataCacheReuse(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	t.Run("unchanged ledger skips block queries", func(t *testing.T) {
		t.Parallel()
		f, _, _ := dataCacheFixture(t, now)
		first := f.readOK(t, "")
		if got := dataUnitIDs(first.Active.Units); !reflect.DeepEqual(got, []ledger.ItemID{102, 202}) {
			t.Fatalf("active units = %v, want [102 202]", got)
		}
		eventsBefore := len(f.led.eventsSinceCalls)
		metricsBefore := len(f.led.metricFilters)
		listsBefore := len(f.led.listFilters)
		blockedBefore := len(f.led.blockedManyCalls)

		second := f.readOK(t, "")
		if !reflect.DeepEqual(first.Finished, second.Finished) ||
			!reflect.DeepEqual(first.Stats, second.Stats) ||
			!reflect.DeepEqual(first.Active, second.Active) {
			t.Fatalf("second response changed:\nfinished %+v -> %+v\nstats %+v -> %+v\nactive %+v -> %+v",
				first.Finished, second.Finished, first.Stats, second.Stats, first.Active, second.Active)
		}
		if len(f.led.eventsSinceCalls) != eventsBefore {
			t.Errorf("EventsSince calls after cached read = %d, want %d", len(f.led.eventsSinceCalls), eventsBefore)
		}
		if len(f.led.metricFilters) != metricsBefore {
			t.Errorf("Metrics calls after cached read = %d, want %d", len(f.led.metricFilters), metricsBefore)
		}
		if got := dataListCalls(f.led.listFilters[listsBefore:]); got != 0 {
			t.Errorf("cached read made %d List calls, want 0", got)
		}
		if got := dataOpenListCalls(f.led.listFilters[listsBefore:]); got != 0 {
			t.Errorf("cached read made %d open List calls, want 0", got)
		}
		if got := dataEndedListCalls(f.led.listFilters[listsBefore:]); got != 0 {
			t.Errorf("cached read made %d finished List calls, want 0", got)
		}
		if got := dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]); got != 0 {
			t.Errorf("cached read made %d BlockedMany calls, want 0", got)
		}
		if f.led.lastSeqCalls != 2 {
			t.Errorf("LastSeq calls = %d, want 2", f.led.lastSeqCalls)
		}
	})

	t.Run("project queries use separate entries", func(t *testing.T) {
		t.Parallel()
		f, app, _ := dataCacheFixture(t, now)
		all := f.readOK(t, "")
		if got := dataUnitIDs(all.Active.Units); !reflect.DeepEqual(got, []ledger.ItemID{102, 202}) {
			t.Fatalf("all active units = %v, want [102 202]", got)
		}
		eventsBefore := len(f.led.eventsManyCalls)
		metricsBefore := len(f.led.metricFilters)
		listsBefore := len(f.led.listFilters)
		blockedBefore := len(f.led.blockedManyCalls)

		appResp := f.readOK(t, app.Name)
		if len(appResp.Stats) != 1 || appResp.Stats[0].Project != app.Name || appResp.Stats[0].Tokens.Sum != 100 {
			t.Fatalf("app stats = %+v, want only app tokens 100", appResp.Stats)
		}
		if len(appResp.Finished) != 1 || appResp.Finished[0].Project != app.Name || appResp.Finished[0].Item.ID != 101 {
			t.Fatalf("app finished = %+v, want only app unit 101", appResp.Finished)
		}
		if got := dataUnitIDs(appResp.Active.Units); !reflect.DeepEqual(got, []ledger.ItemID{102}) {
			t.Fatalf("app active units = %v, want [102]", got)
		}
		if len(f.led.eventsManyCalls) != eventsBefore+1 || len(f.led.metricFilters) != metricsBefore+1 ||
			dataEndedListCalls(f.led.listFilters[listsBefore:]) != 2 ||
			dataOpenListCalls(f.led.listFilters[listsBefore:]) != 1 ||
			dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]) != 1 {
			t.Errorf("app query did not compute its own stats, finished and active blocks: Events %d->%d Metrics %d->%d ended Lists %d open Lists %d BlockedMany %d",
				eventsBefore, len(f.led.eventsManyCalls), metricsBefore, len(f.led.metricFilters),
				dataEndedListCalls(f.led.listFilters[listsBefore:]), dataOpenListCalls(f.led.listFilters[listsBefore:]),
				dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]))
		}
		if got, want := dataSortedIDs(f.led.blockedManyCalls[len(f.led.blockedManyCalls)-1]), []ledger.ItemID{102}; !reflect.DeepEqual(got, want) {
			t.Errorf("app BlockedMany ids = %v, want %v", got, want)
		}

		eventsBefore = len(f.led.eventsManyCalls)
		metricsBefore = len(f.led.metricFilters)
		listsBefore = len(f.led.listFilters)
		blockedBefore = len(f.led.blockedManyCalls)
		allAgain := f.readOK(t, "")
		appAgain := f.readOK(t, app.Name)
		if !reflect.DeepEqual(all.Finished, allAgain.Finished) || !reflect.DeepEqual(all.Stats, allAgain.Stats) ||
			!reflect.DeepEqual(all.Active, allAgain.Active) ||
			!reflect.DeepEqual(appResp.Finished, appAgain.Finished) || !reflect.DeepEqual(appResp.Stats, appAgain.Stats) ||
			!reflect.DeepEqual(appResp.Active, appAgain.Active) {
			t.Errorf("repeated responses differ for all or app project")
		}
		if len(f.led.eventsManyCalls) != eventsBefore || len(f.led.metricFilters) != metricsBefore ||
			dataListCalls(f.led.listFilters[listsBefore:]) != 0 ||
			dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]) != 0 {
			t.Errorf("cached all and app reads queried blocks: Events %d->%d Metrics %d->%d Lists %d BlockedMany %d",
				eventsBefore, len(f.led.eventsManyCalls), metricsBefore, len(f.led.metricFilters),
				dataListCalls(f.led.listFilters[listsBefore:]),
				dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]))
		}
	})

	t.Run("registered project recomputes all scope", func(t *testing.T) {
		t.Parallel()
		f, app, _ := dataCacheFixture(t, now)
		firstAll := f.readOK(t, "")
		firstApp := f.readOK(t, app.Name)
		if len(firstAll.Stats) != 2 || len(firstApp.Stats) != 1 {
			t.Fatalf("baseline stats all=%d app=%d, want 2 and 1", len(firstAll.Stats), len(firstApp.Stats))
		}

		web := external.Project{ID: 3, Name: "example/web"}
		f.ext.projects = append(f.ext.projects, web)
		eventsBefore := len(f.led.eventsManyCalls)
		metricsBefore := len(f.led.metricFilters)
		listsBefore := len(f.led.listFilters)
		blockedBefore := len(f.led.blockedManyCalls)

		all := f.readOK(t, "")
		if len(all.Stats) != 3 {
			t.Fatalf("stats after registering project = %+v, want 3 projects", all.Stats)
		}
		if all.Stats[1].Project != web.Name {
			t.Errorf("second stats project = %q, want %q", all.Stats[1].Project, web.Name)
		}
		if len(f.led.eventsManyCalls) != eventsBefore+2 || len(f.led.metricFilters) != metricsBefore+2 ||
			dataEndedListCalls(f.led.listFilters[listsBefore:]) != 6 ||
			dataOpenListCalls(f.led.listFilters[listsBefore:]) != 3 ||
			dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]) != 1 {
			t.Errorf("scope change did not recompute all projects: Events %d->%d Metrics %d->%d ended Lists %d open Lists %d BlockedMany %d",
				eventsBefore, len(f.led.eventsManyCalls), metricsBefore, len(f.led.metricFilters),
				dataEndedListCalls(f.led.listFilters[listsBefore:]), dataOpenListCalls(f.led.listFilters[listsBefore:]),
				dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]))
		}

		eventsBefore = len(f.led.eventsManyCalls)
		metricsBefore = len(f.led.metricFilters)
		listsBefore = len(f.led.listFilters)
		blockedBefore = len(f.led.blockedManyCalls)
		appAgain := f.readOK(t, app.Name)
		if len(appAgain.Stats) != 1 || appAgain.Stats[0].Project != app.Name {
			t.Errorf("app stats after registering another project = %+v, want app only", appAgain.Stats)
		}
		if len(f.led.eventsManyCalls) != eventsBefore || len(f.led.metricFilters) != metricsBefore ||
			dataListCalls(f.led.listFilters[listsBefore:]) != 0 ||
			dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]) != 0 {
			t.Errorf("unchanged app scope missed its cache: Events %d->%d Metrics %d->%d Lists %d BlockedMany %d",
				eventsBefore, len(f.led.eventsManyCalls), metricsBefore, len(f.led.metricFilters),
				dataListCalls(f.led.listFilters[listsBefore:]), dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]))
		}
	})

	t.Run("renamed project recomputes all scope", func(t *testing.T) {
		t.Parallel()
		f, _, _ := dataCacheFixture(t, now)
		if first := f.readOK(t, ""); len(first.Stats) != 2 || len(first.Finished) != 2 {
			t.Fatalf("baseline stats=%d finished=%d, want 2 each", len(first.Stats), len(first.Finished))
		}

		renamed := "example/renamed"
		f.ext.projects[0].Name = renamed
		eventsBefore := len(f.led.eventsManyCalls)
		metricsBefore := len(f.led.metricFilters)
		listsBefore := len(f.led.listFilters)
		blockedBefore := len(f.led.blockedManyCalls)

		second := f.readOK(t, "")
		if len(second.Stats) != 2 || second.Stats[0].Project != renamed {
			t.Errorf("stats after rename = %+v, want first project %q", second.Stats, renamed)
		}
		found := false
		for _, entry := range second.Finished {
			if entry.Item.ID == 101 {
				found = true
				if entry.Project != renamed {
					t.Errorf("finished project for item 101 = %q, want %q", entry.Project, renamed)
				}
			}
			if entry.Project == "example/app" {
				t.Errorf("finished after rename still has old project name: %+v", entry)
			}
		}
		if !found {
			t.Errorf("finished after rename is missing item 101: %+v", second.Finished)
		}
		for _, entry := range second.Active.Units {
			if entry.Project == "example/app" {
				t.Errorf("active unit after rename still has old project name: %+v", entry)
			}
		}
		if len(f.led.eventsManyCalls) != eventsBefore+2 || len(f.led.metricFilters) != metricsBefore+2 ||
			dataEndedListCalls(f.led.listFilters[listsBefore:]) != 4 ||
			dataOpenListCalls(f.led.listFilters[listsBefore:]) != 2 ||
			dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]) != 1 {
			t.Errorf("rename did not recompute all projects: Events %d->%d Metrics %d->%d ended Lists %d open Lists %d BlockedMany %d",
				eventsBefore, len(f.led.eventsManyCalls), metricsBefore, len(f.led.metricFilters),
				dataEndedListCalls(f.led.listFilters[listsBefore:]), dataOpenListCalls(f.led.listFilters[listsBefore:]),
				dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]))
		}
	})
}

// TestDataActiveBlockingCacheScopeAndDay checks active and blocking cache keys
// across projects, scopes, local days and ledger sequences.
func TestDataActiveBlockingCacheScopeAndDay(t *testing.T) {
	t.Parallel()

	t.Run("multi project isolation and request scope", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
		f, app, other := dataCacheFixture(t, now)

		first := f.readOK(t, "")
		if got := dataUnitIDs(first.Active.Units); !reflect.DeepEqual(got, []ledger.ItemID{102, 202}) {
			t.Fatalf("all active units = %v, want [102 202]", got)
		}
		if got := dataOpenListCalls(f.led.listFilters); got != 2 {
			t.Errorf("first all open List calls = %d, want 2", got)
		}
		if got := dataEndedListCalls(f.led.listFilters); got != 4 {
			t.Errorf("first all ended List calls = %d, want 4", got)
		}
		if got := dataBlockedManyCalls(f.led.blockedManyCalls); got != 1 {
			t.Fatalf("first all BlockedMany calls = %d, want 1", got)
		}
		if got := dataSortedIDs(f.led.blockedManyCalls[0]); !reflect.DeepEqual(got, []ledger.ItemID{102, 202}) {
			t.Errorf("first all BlockedMany ids = %v, want [102 202]", got)
		}

		listsBefore := len(f.led.listFilters)
		blockedBefore := len(f.led.blockedManyCalls)
		second := f.readOK(t, "")
		if !reflect.DeepEqual(first.Active, second.Active) {
			t.Errorf("cached active view = %+v, want %+v", second.Active, first.Active)
		}
		if dataListCalls(f.led.listFilters[listsBefore:]) != 0 ||
			dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]) != 0 {
			t.Errorf("cached all read queried Lists %d BlockedMany %d, want 0 and 0",
				dataListCalls(f.led.listFilters[listsBefore:]),
				dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]))
		}

		for _, tc := range []struct {
			name    string
			project string
			unitIDs []ledger.ItemID
		}{
			{"app", app.Name, []ledger.ItemID{102}},
			{"other", other.Name, []ledger.ItemID{202}},
		} {
			listsBefore = len(f.led.listFilters)
			blockedBefore = len(f.led.blockedManyCalls)
			resp := f.readOK(t, tc.project)
			if got := dataUnitIDs(resp.Active.Units); !reflect.DeepEqual(got, tc.unitIDs) {
				t.Errorf("%s active units = %v, want %v", tc.name, got, tc.unitIDs)
			}
			if got := dataOpenListCalls(f.led.listFilters[listsBefore:]); got != 1 {
				t.Errorf("%s open List calls = %d, want 1", tc.name, got)
			}
			if got := dataEndedListCalls(f.led.listFilters[listsBefore:]); got != 2 {
				t.Errorf("%s ended List calls = %d, want 2", tc.name, got)
			}
			if got := dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]); got != 1 {
				t.Fatalf("%s BlockedMany calls = %d, want 1", tc.name, got)
			}
			if got := dataSortedIDs(f.led.blockedManyCalls[len(f.led.blockedManyCalls)-1]); !reflect.DeepEqual(got, tc.unitIDs) {
				t.Errorf("%s BlockedMany ids = %v, want %v", tc.name, got, tc.unitIDs)
			}

			listsBefore = len(f.led.listFilters)
			blockedBefore = len(f.led.blockedManyCalls)
			repeat := f.readOK(t, tc.project)
			if !reflect.DeepEqual(resp.Active, repeat.Active) {
				t.Errorf("%s repeated active view = %+v, want %+v", tc.name, repeat.Active, resp.Active)
			}
			if dataListCalls(f.led.listFilters[listsBefore:]) != 0 ||
				dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]) != 0 {
				t.Errorf("%s cached read queried Lists %d BlockedMany %d, want 0 and 0", tc.name,
					dataListCalls(f.led.listFilters[listsBefore:]),
					dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]))
			}
		}
	})

	t.Run("sequence blocking data and scope changes", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
		f, app, _ := dataCacheFixture(t, now)
		f.readOK(t, "")

		f.led.blocked = map[ledger.ItemID]*ledger.Blocking{
			102: {
				Step: ledger.StepStart,
				Dependencies: []ledger.Dependency{{
					On: 101, Until: ledger.EventLanded, Blocks: ledger.StepStart,
				}},
			},
		}
		f.led.lastSeq++
		listsBefore := len(f.led.listFilters)
		blockedBefore := len(f.led.blockedManyCalls)
		blocked := f.readOK(t, "")
		if got := dataOpenListCalls(f.led.listFilters[listsBefore:]); got != 2 {
			t.Errorf("open List calls after sequence change = %d, want 2", got)
		}
		if got := dataEndedListCalls(f.led.listFilters[listsBefore:]); got != 4 {
			t.Errorf("ended List calls after sequence change = %d, want 4", got)
		}
		if got := dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]); got != 1 {
			t.Fatalf("BlockedMany calls after sequence change = %d, want 1", got)
		}
		dataAssertBlocked(t, "unit 102 blocked", dataFindUnit(t, blocked.Active, 102).Blocked, []blockedEntry{
			{Kind: blockedKindDependency, Text: "waiting for Unit 101 to land", Until: dataEventPtr(ledger.EventLanded)},
		})

		listsBefore = len(f.led.listFilters)
		blockedBefore = len(f.led.blockedManyCalls)
		appResp := f.readOK(t, app.Name)
		if got := dataOpenListCalls(f.led.listFilters[listsBefore:]); got != 1 {
			t.Errorf("app open List calls = %d, want 1", got)
		}
		if got := dataEndedListCalls(f.led.listFilters[listsBefore:]); got != 2 {
			t.Errorf("app ended List calls = %d, want 2", got)
		}
		if got := dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]); got != 1 {
			t.Fatalf("app BlockedMany calls = %d, want 1", got)
		}
		dataAssertBlocked(t, "app unit 102 blocked", dataFindUnit(t, appResp.Active, 102).Blocked, []blockedEntry{
			{Kind: blockedKindDependency, Text: "waiting for Unit 101 to land", Until: dataEventPtr(ledger.EventLanded)},
		})

		web := external.Project{ID: 3, Name: "example/web"}
		f.ext.projects = append(f.ext.projects, web)
		f.led.items = append(f.led.items, ledger.Item{
			ID: 302, Project: web.ID, Kind: ledger.KindUnit, Title: "active web unit", Issue: 302,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventStarted,
			StatusAt: now.Add(-20 * time.Minute),
		})
		listsBefore = len(f.led.listFilters)
		blockedBefore = len(f.led.blockedManyCalls)
		withWeb := f.readOK(t, "")
		if got := dataUnitIDs(withWeb.Active.Units); !reflect.DeepEqual(got, []ledger.ItemID{102, 302, 202}) {
			t.Errorf("active units after registering web = %v, want [102 302 202]", got)
		}
		if got := dataOpenListCalls(f.led.listFilters[listsBefore:]); got != 3 {
			t.Errorf("scope change open List calls = %d, want 3", got)
		}
		if got := dataEndedListCalls(f.led.listFilters[listsBefore:]); got != 6 {
			t.Errorf("scope change ended List calls = %d, want 6", got)
		}
		if got := dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]); got != 1 {
			t.Fatalf("scope change BlockedMany calls = %d, want 1", got)
		}
		if got := dataSortedIDs(f.led.blockedManyCalls[len(f.led.blockedManyCalls)-1]); !reflect.DeepEqual(got, []ledger.ItemID{102, 202, 302}) {
			t.Errorf("scope change BlockedMany ids = %v, want [102 202 302]", got)
		}

		listsBefore = len(f.led.listFilters)
		blockedBefore = len(f.led.blockedManyCalls)
		appAgain := f.readOK(t, app.Name)
		if got := dataUnitIDs(appAgain.Active.Units); !reflect.DeepEqual(got, []ledger.ItemID{102}) {
			t.Errorf("app active units after scope change = %v, want [102]", got)
		}
		if dataListCalls(f.led.listFilters[listsBefore:]) != 0 ||
			dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]) != 0 {
			t.Errorf("app cache disturbed by other project scope change: Lists %d BlockedMany %d",
				dataListCalls(f.led.listFilters[listsBefore:]),
				dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]))
		}

		f.ext.projects[0].Name = "example/renamed"
		listsBefore = len(f.led.listFilters)
		blockedBefore = len(f.led.blockedManyCalls)
		renamed := f.readOK(t, "")
		if got := dataOpenListCalls(f.led.listFilters[listsBefore:]); got != 3 {
			t.Errorf("rename open List calls = %d, want 3", got)
		}
		if got := dataEndedListCalls(f.led.listFilters[listsBefore:]); got != 6 {
			t.Errorf("rename ended List calls = %d, want 6", got)
		}
		if got := dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]); got != 1 {
			t.Fatalf("rename BlockedMany calls = %d, want 1", got)
		}
		if unit := dataFindUnit(t, renamed.Active, 102); unit.Project != "example/renamed" {
			t.Errorf("renamed active unit project = %q, want example/renamed", unit.Project)
		}

		listsBefore = len(f.led.listFilters)
		blockedBefore = len(f.led.blockedManyCalls)
		renamedApp := f.readOK(t, "example/renamed")
		if got := dataOpenListCalls(f.led.listFilters[listsBefore:]); got != 1 {
			t.Errorf("renamed app open List calls = %d, want 1", got)
		}
		if got := dataEndedListCalls(f.led.listFilters[listsBefore:]); got != 2 {
			t.Errorf("renamed app ended List calls = %d, want 2", got)
		}
		if got := dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]); got != 1 {
			t.Errorf("renamed app BlockedMany calls = %d, want 1", got)
		}
		if got := dataUnitIDs(renamedApp.Active.Units); !reflect.DeepEqual(got, []ledger.ItemID{102}) {
			t.Errorf("renamed app active units = %v, want [102]", got)
		}
	})

	t.Run("cross-day invalidation keeps usual cache", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 17, 23, 59, 30, 0, time.Local)
		f, app, other := dataCacheFixture(t, now)
		keyApp := dataUsualKey{project: app.ID, kind: ledger.KindUnit, from: ledger.EventStarted}
		keyOther := dataUsualKey{project: other.ID, kind: ledger.KindUnit, from: ledger.EventStarted}
		f.led.usual = map[dataUsualKey]dataUsualResult{
			keyApp:   {median: 90 * time.Second, count: 5},
			keyOther: {median: 120 * time.Second, count: 6},
		}

		first := f.readOK(t, "")
		if len(f.led.usualCalls) != 2 {
			t.Fatalf("first usual calls = %+v, want two project calls", f.led.usualCalls)
		}
		dataAssertPtrInt64(t, "unit 102 usual_seconds", dataFindUnit(t, first.Active, 102).UsualSeconds, 90)
		dataAssertPtrInt64(t, "unit 202 usual_seconds", dataFindUnit(t, first.Active, 202).UsualSeconds, 120)

		f.now = now.Add(30 * time.Second)
		listsBefore := len(f.led.listFilters)
		blockedBefore := len(f.led.blockedManyCalls)
		usualBefore := len(f.led.usualCalls)
		nextDay := f.readOK(t, "")
		if got := dataOpenListCalls(f.led.listFilters[listsBefore:]); got != 2 {
			t.Errorf("cross-day open List calls = %d, want 2", got)
		}
		if got := dataEndedListCalls(f.led.listFilters[listsBefore:]); got != 4 {
			t.Errorf("cross-day ended List calls = %d, want 4", got)
		}
		if got := dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]); got != 1 {
			t.Fatalf("cross-day BlockedMany calls = %d, want 1", got)
		}
		if got := len(f.led.usualCalls); got != usualBefore {
			t.Errorf("cross-day usual calls = %d, want cached %d", got, usualBefore)
		}
		dataAssertPtrInt64(t, "cross-day unit 102 usual_seconds", dataFindUnit(t, nextDay.Active, 102).UsualSeconds, 90)

		f.led.lastSeq++
		f.led.usual[keyApp] = dataUsualResult{median: 150 * time.Second, count: 7}
		f.led.usual[keyOther] = dataUsualResult{median: 180 * time.Second, count: 8}
		third := f.readOK(t, "")
		if got := len(f.led.usualCalls); got != usualBefore+2 {
			t.Errorf("usual calls after sequence change = %d, want %d", got, usualBefore+2)
		}
		dataAssertPtrInt64(t, "updated unit 102 usual_seconds", dataFindUnit(t, third.Active, 102).UsualSeconds, 150)
		dataAssertPtrInt64(t, "updated unit 202 usual_seconds", dataFindUnit(t, third.Active, 202).UsualSeconds, 180)
	})

	t.Run("usual cache keys project and source status", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
		app := external.Project{ID: 1, Name: "example/app"}
		other := external.Project{ID: 2, Name: "owner/other"}
		f := dataNewFixture(t, []external.Project{app, other})
		f.now = now
		f.led.lastSeq = 8
		f.led.items = []ledger.Item{
			{ID: 1, Project: app.ID, Kind: ledger.KindUnit, Title: "app created", Owner: 1, Status: ledger.EventCreated, StatusAt: now.Add(-time.Hour)},
			{ID: 2, Project: app.ID, Kind: ledger.KindUnit, Title: "app started", Owner: 1, Status: ledger.EventStarted, StatusAt: now.Add(-time.Hour)},
			{ID: 3, Project: other.ID, Kind: ledger.KindUnit, Title: "other started", Owner: 2, Status: ledger.EventStarted, StatusAt: now.Add(-time.Hour)},
		}
		createdKey := dataUsualKey{project: app.ID, kind: ledger.KindUnit, from: ledger.EventCreated}
		startedAppKey := dataUsualKey{project: app.ID, kind: ledger.KindUnit, from: ledger.EventStarted}
		startedOtherKey := dataUsualKey{project: other.ID, kind: ledger.KindUnit, from: ledger.EventStarted}
		dispatchedKey := dataUsualKey{project: app.ID, kind: ledger.KindUnit, from: ledger.EventDispatched}
		f.led.usual = map[dataUsualKey]dataUsualResult{
			createdKey:      {median: 30 * time.Second, count: 5},
			startedAppKey:   {median: 60 * time.Second, count: 6},
			startedOtherKey: {median: 90 * time.Second, count: 7},
		}

		first := f.readOK(t, "")
		counts := make(map[dataUsualKey]int)
		for _, call := range f.led.usualCalls {
			counts[dataUsualKey{project: call.project, kind: call.kind, from: call.from}]++
		}
		wantCounts := map[dataUsualKey]int{createdKey: 1, startedAppKey: 1, startedOtherKey: 1}
		if !reflect.DeepEqual(counts, wantCounts) {
			t.Fatalf("usual keys = %v, want %v", counts, wantCounts)
		}
		dataAssertPtrInt64(t, "app created usual_seconds", dataFindUnit(t, first.Active, 1).UsualSeconds, 30)
		dataAssertPtrInt64(t, "app started usual_seconds", dataFindUnit(t, first.Active, 2).UsualSeconds, 60)
		dataAssertPtrInt64(t, "other started usual_seconds", dataFindUnit(t, first.Active, 3).UsualSeconds, 90)

		f.readOK(t, "")
		if len(f.led.usualCalls) != 3 {
			t.Errorf("cached all read usual calls = %d, want 3", len(f.led.usualCalls))
		}
		appResp := f.readOK(t, app.Name)
		if got := dataUnitIDs(appResp.Active.Units); !reflect.DeepEqual(got, []ledger.ItemID{1, 2}) {
			t.Errorf("app active units = %v, want [1 2]", got)
		}
		if len(f.led.usualCalls) != 3 {
			t.Errorf("project-scoped read recomputed usual calls = %d, want 3", len(f.led.usualCalls))
		}

		f.led.items[0].Status = ledger.EventDispatched
		f.led.lastSeq++
		f.led.usual[dispatchedKey] = dataUsualResult{median: 45 * time.Second, count: 8}
		third := f.readOK(t, "")
		if len(f.led.usualCalls) != 6 {
			t.Fatalf("usual calls after status change = %d, want 6: %+v", len(f.led.usualCalls), f.led.usualCalls)
		}
		recomputed := make(map[dataUsualKey]int)
		for _, call := range f.led.usualCalls[3:] {
			recomputed[dataUsualKey{project: call.project, kind: call.kind, from: call.from}]++
		}
		wantRecomputed := map[dataUsualKey]int{dispatchedKey: 1, startedAppKey: 1, startedOtherKey: 1}
		if !reflect.DeepEqual(recomputed, wantRecomputed) {
			t.Errorf("usual keys recomputed after status change = %v, want %v", recomputed, wantRecomputed)
		}
		dataAssertPtrInt64(t, "dispatched usual_seconds", dataFindUnit(t, third.Active, 1).UsualSeconds, 45)
		dataAssertPtrInt64(t, "cached app started usual_seconds", dataFindUnit(t, third.Active, 2).UsualSeconds, 60)
		dataAssertPtrInt64(t, "cached other started usual_seconds", dataFindUnit(t, third.Active, 3).UsualSeconds, 90)
	})
}

// TestDataCacheInvalidation checks new ledger changes, target CI metrics,
// local dates, window starts, record windows and future records invalidate as needed.
func TestDataCacheInvalidation(t *testing.T) {
	t.Parallel()

	t.Run("merge segment check update appears without sequence change", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
		app := external.Project{ID: 1, Name: "example/app"}
		f := dataNewFixture(t, []external.Project{app})
		f.now = now
		f.led.lastSeq = 13
		checks := f.useChecks()
		checks.add(app.ID, 100, now.Add(-2*time.Hour))

		first := f.readOK(t, "")
		if len(first.Stats) != 1 || first.Stats[0].CI.Count != 1 ||
			first.Stats[0].CI.MedianSeconds == nil || *first.Stats[0].CI.MedianSeconds != 100 {
			t.Fatalf("initial stats = %+v, want one CI sample of 100s", first.Stats)
		}
		if len(first.Stats[0].CI.Trend) != 1 || first.Stats[0].CI.Trend[0].Count != 1 ||
			first.Stats[0].CI.Trend[0].MedianSeconds != 100 {
			t.Fatalf("initial CI trend = %+v, want one point with count 1 and median 100", first.Stats[0].CI.Trend)
		}
		seqBefore := f.led.lastSeq
		checks.add(app.ID, 300, now.Add(-time.Minute))
		eventsBefore := len(f.led.eventsManyCalls)
		qualityBefore := len(f.rec.qualityCalls)

		second := f.readOK(t, "")
		if f.led.lastSeq != seqBefore {
			t.Fatalf("lastSeq changed from %d to %d, want unchanged", seqBefore, f.led.lastSeq)
		}
		if len(second.Stats) != 1 || second.Stats[0].CI.Count != 2 ||
			second.Stats[0].CI.MedianSeconds == nil || *second.Stats[0].CI.MedianSeconds != 200 {
			t.Fatalf("stats after new merge segment check = %+v, want two CI samples with median 200s", second.Stats)
		}
		if len(second.Stats[0].CI.Trend) != 1 || second.Stats[0].CI.Trend[0].Count != 2 ||
			second.Stats[0].CI.Trend[0].MedianSeconds != 200 {
			t.Errorf("CI trend after new merge segment check = %+v, want one point with count 2 and median 200",
				second.Stats[0].CI.Trend)
		}
		if len(f.led.eventsSinceCalls) != eventsBefore || len(f.rec.qualityCalls) != qualityBefore+dataQualityCallsPerProject {
			t.Errorf("new merge segment check did not recompute: EventsSince %d->%d ContentQuality %d->%d",
				eventsBefore, len(f.led.eventsSinceCalls), qualityBefore, len(f.rec.qualityCalls))
		}
	})

	t.Run("recorded change appears immediately", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
		f, app, _ := dataCacheFixture(t, now)
		first := f.readOK(t, "")
		if len(first.Finished) != 2 || len(first.Stats) != 2 {
			t.Fatalf("baseline finished=%d stats=%d, want 2 each", len(first.Finished), len(first.Stats))
		}

		f.led.items = append(f.led.items, ledger.Item{
			ID: 103, Project: app.ID, Kind: ledger.KindUnit, Title: "newly finished", Issue: 103,
			Owner: 1, Assignee: 2, Dispatched: true, Status: ledger.EventCompleted,
			StatusAt: now.Add(-time.Minute), Ended: true, EndedAt: now.Add(-time.Minute),
		})
		f.led.metrics = append(f.led.metrics, dataFakeMetric{
			project: app.ID,
			metric:  ledger.Metric{Item: 103, Kind: ledger.KindUnit, Name: "tokens", Value: 500, At: now.Add(-time.Minute)},
		})
		f.led.agentLinks = append(f.led.agentLinks, ledger.AgentLink{
			ID: 3, Project: app.ID, Item: 103, Kind: ledger.LinkWorkflow, Ref: "wf_new", At: now.Add(-time.Minute),
		})
		f.tel.linkTokens = append(f.tel.linkTokens, dataLinkTokenRow{
			link: 3, day: telemetry.Day(now.In(time.Local).Format("2006-01-02")),
			tokens: telemetry.Tokens{Input: 300, Output: 200},
		})
		f.led.events = append(f.led.events, dataFakeEvent{
			project: app.ID,
			record:  ledger.EventRecord{Item: 103, Event: ledger.EventReturned, At: now.Add(-time.Minute)},
		})
		f.led.lastSeq++
		eventsBefore := len(f.led.eventsManyCalls)
		metricsBefore := len(f.led.metricFilters)
		listsBefore := len(f.led.listFilters)
		blockedBefore := len(f.led.blockedManyCalls)

		second := f.readOK(t, "")
		found := false
		for _, entry := range second.Finished {
			if entry.Item.ID == 103 {
				found = true
			}
		}
		if !found {
			t.Fatalf("finished = %+v, want new item 103", second.Finished)
		}
		var appStats *projectStats
		for i := range second.Stats {
			if second.Stats[i].Project == app.Name {
				appStats = &second.Stats[i]
			}
		}
		if appStats == nil || appStats.Tokens.Sum != 600 || appStats.Returned.Count != 2 {
			t.Fatalf("app stats = %+v, want tokens 600 and returned 2", second.Stats)
		}
		if len(f.led.eventsManyCalls) != eventsBefore+2 || len(f.led.metricFilters) != metricsBefore+2 ||
			dataEndedListCalls(f.led.listFilters[listsBefore:]) != 4 ||
			dataOpenListCalls(f.led.listFilters[listsBefore:]) != 2 ||
			dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]) != 1 {
			t.Errorf("new sequence did not recompute both projects: Events %d->%d Metrics %d->%d ended Lists %d open Lists %d BlockedMany %d",
				eventsBefore, len(f.led.eventsManyCalls), metricsBefore, len(f.led.metricFilters),
				dataEndedListCalls(f.led.listFilters[listsBefore:]), dataOpenListCalls(f.led.listFilters[listsBefore:]),
				dataBlockedManyCalls(f.led.blockedManyCalls[blockedBefore:]))
		}
	})

	t.Run("CI window follows local calendar days", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
		app := external.Project{ID: 1, Name: "example/app"}
		f := dataNewFixture(t, []external.Project{app})
		f.now = now
		f.led.lastSeq = 9
		periodStart, periodEnd := statsPeriod(now, time.Local, statsFullDays)
		checks := f.useChecks()
		checks.add(app.ID, 100, periodStart)
		checks.add(app.ID, 999, periodStart.Add(-time.Second))
		checks.add(app.ID, 888, periodEnd)
		checks.add(app.ID, 300, now)

		got := f.readOK(t, "")
		if len(got.Stats) != 1 || got.Stats[0].CI.Count != 2 ||
			got.Stats[0].CI.MedianSeconds == nil || *got.Stats[0].CI.MedianSeconds != 200 {
			t.Fatalf("stats = %+v, want CI count 2 with median 200 at period start and now", got.Stats)
		}
		wantTrend := wireSlice[ciTrendPoint]{
			{Date: periodStart.Format("2006-01-02"), MedianSeconds: 100, Count: 1},
			{Date: now.Format("2006-01-02"), MedianSeconds: 300, Count: 1},
		}
		if !reflect.DeepEqual(got.Stats[0].CI.Trend, wantTrend) {
			t.Errorf("ci trend = %#v, want %#v", got.Stats[0].CI.Trend, wantTrend)
		}
		if entry := dataStatsCacheEntry(t, f); !entry.validUntil.Equal(periodEnd) {
			t.Errorf("stats cache validUntil = %v, want %v", entry.validUntil, periodEnd)
		}
	})

	t.Run("ended period expiry alone recomputes", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 17, 23, 59, 30, 0, time.Local)
		app := external.Project{ID: 1, Name: "example/app"}
		f := dataNewFixture(t, []external.Project{app})
		f.now = now
		f.led.lastSeq = 10
		periodStart, _ := statsPeriod(now, time.Local, statsFullDays)
		f.led.items = []ledger.Item{{
			ID: 301, Project: app.ID, Kind: ledger.KindUnit, Title: "landed unit",
			Status: ledger.EventLanded, Ended: true, EndedAt: periodStart,
		}}
		f.led.metrics = []dataFakeMetric{{
			project: app.ID,
			metric:  ledger.Metric{Item: 301, Kind: ledger.KindUnit, Name: "started..submitted", Value: 30, At: periodStart},
		}}
		f.led.events = []dataFakeEvent{{
			project: app.ID,
			record:  ledger.EventRecord{Item: 301, Event: ledger.EventReturned, At: now.Add(-40 * 24 * time.Hour), Backfilled: true},
		}}

		first := f.readOK(t, "")
		if len(first.Stats) != 1 || first.Stats[0].Returned.Count != 1 || len(first.Stats[0].Phases) != 1 {
			t.Fatalf("initial stats=%+v, want returned 1 and one phase", first.Stats)
		}

		f.now = now.Add(31 * time.Second)
		qualityBefore := len(f.rec.qualityCalls)
		second := f.readOK(t, "")
		if len(second.Stats) != 1 || second.Stats[0].Returned.Count != 0 || len(second.Stats[0].Phases) != 0 {
			t.Fatalf("after period rollover stats=%+v, want unit excluded", second.Stats)
		}
		if len(f.rec.qualityCalls) != qualityBefore+dataQualityCallsPerProject {
			t.Errorf("period rollover did not recompute: ContentQuality %d->%d",
				qualityBefore, len(f.rec.qualityCalls))
		}
	})

	t.Run("future check enters window", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
		app := external.Project{ID: 1, Name: "example/app"}
		f := dataNewFixture(t, []external.Project{app})
		f.now = now
		f.led.lastSeq = 11
		futureAt := now.Add(30 * time.Second)
		f.useChecks().add(app.ID, 100, futureAt)

		first := f.readOK(t, "")
		if len(first.Stats) != 1 || first.Stats[0].CI.Count != 0 {
			t.Fatalf("initial stats=%+v, want future check excluded", first.Stats)
		}
		if entry := dataStatsCacheEntry(t, f); !entry.validUntil.Equal(futureAt) {
			t.Errorf("stats cache validUntil = %v, want future check time %v", entry.validUntil, futureAt)
		}

		f.now = now.Add(31 * time.Second)
		qualityBefore := len(f.rec.qualityCalls)
		second := f.readOK(t, "")
		if len(second.Stats) != 1 || second.Stats[0].CI.Count != 1 {
			t.Fatalf("after future check time stats=%+v, want CI count 1", second.Stats)
		}
		if len(f.rec.qualityCalls) != qualityBefore+dataQualityCallsPerProject {
			t.Errorf("future check did not recompute: ContentQuality %d->%d",
				qualityBefore, len(f.rec.qualityCalls))
		}
	})

	t.Run("future ended unit enters on local day boundary", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 17, 23, 59, 30, 0, time.Local)
		app := external.Project{ID: 1, Name: "example/app"}
		f := dataNewFixture(t, []external.Project{app})
		f.now = now
		f.led.lastSeq = 12
		_, periodEnd := statsPeriod(now, time.Local, statsFullDays)
		f.led.items = []ledger.Item{{
			ID: 301, Project: app.ID, Kind: ledger.KindUnit, Title: "next day unit",
			Status: ledger.EventLanded, Ended: true, EndedAt: periodEnd,
		}}
		f.led.metrics = []dataFakeMetric{{
			project: app.ID,
			metric:  ledger.Metric{Item: 301, Kind: ledger.KindUnit, Name: "started..submitted", Value: 40, At: periodEnd},
		}}
		f.led.events = []dataFakeEvent{{
			project: app.ID,
			record:  ledger.EventRecord{Item: 301, Event: ledger.EventReturned, At: periodEnd},
		}}

		first := f.readOK(t, "")
		if len(first.Stats) != 1 || first.Stats[0].Returned.Count != 0 || len(first.Stats[0].Phases) != 0 {
			t.Fatalf("initial stats=%+v, want next-day unit excluded", first.Stats)
		}

		f.now = now.Add(31 * time.Second)
		eventsBefore := len(f.led.eventsManyCalls)
		metricsBefore := len(f.led.metricFilters)
		second := f.readOK(t, "")
		if len(second.Stats) != 1 || second.Stats[0].Returned.Count != 1 || len(second.Stats[0].Phases) != 1 {
			t.Fatalf("after local midnight stats=%+v, want next-day unit included", second.Stats)
		}
		if len(f.led.eventsManyCalls) != eventsBefore+1 || len(f.led.metricFilters) != metricsBefore+1 {
			t.Errorf("local day boundary did not recompute: Events %d->%d Metrics %d->%d",
				eventsBefore, len(f.led.eventsManyCalls), metricsBefore, len(f.led.metricFilters))
		}
	})

	t.Run("DST local day keeps unified thirty-day window", func(t *testing.T) {
		t.Parallel()
		loc, err := time.LoadLocation("America/New_York")
		if err != nil {
			t.Fatalf("loading America/New_York: %v", err)
		}
		firstNow := time.Date(2026, 4, 7, 0, 30, 0, 0, loc)
		secondNow := time.Date(2026, 4, 7, 1, 30, 0, 0, loc)
		app := external.Project{ID: 1, Name: "example/app"}
		f := dataNewFixture(t, []external.Project{app})
		f.reader.loc = loc
		f.now = firstNow
		f.led.lastSeq = 23
		at := time.Date(2026, 4, 1, 12, 0, 0, 0, loc)
		f.useChecks().add(app.ID, 50, at)
		record := ledger.EventRecord{Item: 1, Event: ledger.EventReturned, At: at}
		unit := ledger.Item{
			ID: 1, Project: app.ID, Kind: ledger.KindUnit, Title: "landed unit",
			Status: ledger.EventLanded, Ended: true, EndedAt: at,
		}
		f.led.items = []ledger.Item{unit}
		f.led.events = []dataFakeEvent{{project: app.ID, record: record}}
		f.led.agentLinks = []ledger.AgentLink{{
			ID: 1, Project: app.ID, Item: 1, Kind: ledger.LinkWorkflow, Ref: "wf_15", At: at,
		}}
		tokenDays := map[telemetry.Day]telemetry.Tokens{"2026-04-01": {Input: 50}}
		f.tel.linkTokens = []dataLinkTokenRow{{link: 1, day: "2026-04-01", tokens: tokenDays["2026-04-01"]}}

		first := f.readOK(t, "")
		if len(first.Stats) != 1 || len(first.Stats[0].Tokens.Trend) != 30 {
			t.Fatalf("initial stats=%+v, want 30 token trend dates", first.Stats)
		}
		if got := first.Stats[0].Tokens.Trend[0].Date; got != "2026-03-09" {
			t.Fatalf("initial first trend date = %q, want 2026-03-09", got)
		}
		if got := first.Stats[0].Tokens.Trend[29].Date; got != "2026-04-07" {
			t.Fatalf("initial last trend date = %q, want 2026-04-07", got)
		}

		f.now = secondNow
		eventsBefore := len(f.led.eventsManyCalls)
		metricsBefore := len(f.led.metricFilters)
		second := f.readOK(t, "")
		if len(second.Stats) != 1 || len(second.Stats[0].Tokens.Trend) != 30 {
			t.Fatalf("second stats=%+v, want 30 token trend dates", second.Stats)
		}
		if got := second.Stats[0].Tokens.Trend[0].Date; got != "2026-03-09" {
			t.Fatalf("second first trend date = %q, want 2026-03-09", got)
		}
		if !reflect.DeepEqual(second.Stats, first.Stats) {
			t.Errorf("same-day stats = %+v, want cached %+v", second.Stats, first.Stats)
		}
		if len(f.led.eventsManyCalls) != eventsBefore || len(f.led.metricFilters) != metricsBefore {
			t.Errorf("same local day recomputed stats: Events %d->%d Metrics %d->%d",
				eventsBefore, len(f.led.eventsManyCalls), metricsBefore, len(f.led.metricFilters))
		}
	})

	t.Run("local midnight recomputes trends", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 17, 23, 59, 30, 0, time.Local)
		app := external.Project{ID: 1, Name: "example/app"}
		f := dataNewFixture(t, []external.Project{app})
		f.now = now
		f.led.lastSeq = 7
		first := f.readOK(t, "")
		if len(first.Stats) != 1 {
			t.Fatalf("stats = %+v, want one project", first.Stats)
		}
		if len(first.Stats[0].Tokens.Trend) != 30 {
			t.Fatalf("token trend points = %d, want 30", len(first.Stats[0].Tokens.Trend))
		}
		oldLast := first.Stats[0].Tokens.Trend[len(first.Stats[0].Tokens.Trend)-1].Date
		if oldLast != "2026-12-17" {
			t.Fatalf("initial last trend date = %q, want 2026-12-17", oldLast)
		}

		f.now = now.Add(30 * time.Second)
		qualityBefore := len(f.rec.qualityCalls)
		second := f.readOK(t, "")
		if len(second.Stats) != 1 || len(second.Stats[0].Tokens.Trend) != 30 {
			t.Fatalf("stats after midnight = %+v, want 30 token trend points", second.Stats)
		}
		newLast := second.Stats[0].Tokens.Trend[len(second.Stats[0].Tokens.Trend)-1].Date
		if newLast != "2026-12-18" {
			t.Fatalf("trend last date after midnight = %q, want 2026-12-18", newLast)
		}
		if len(f.rec.qualityCalls) != qualityBefore+dataQualityCallsPerProject {
			t.Errorf("midnight did not recompute stats: ContentQuality %d->%d", qualityBefore, len(f.rec.qualityCalls))
		}
	})
}

// TestDataCacheConcurrentReads checks concurrent cache hits, misses and writes
// stay race-free.
func TestDataCacheConcurrentReads(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	day := "2026-12-17"
	scope := "1:example/app\x00"
	cache := &readerCache[string]{}
	cache.put("all", 7, day, scope, "", "", "", now, now.Add(time.Hour), "cached")

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				if i%2 == 0 {
					got, ok := cache.get("all", 7, day, scope, "", "", "", now)
					if !ok || got != "cached" {
						t.Errorf("cached get = (%q, %v), want (cached, true)", got, ok)
						return
					}
				} else if _, ok := cache.get("all", 7, day, "other", "", "", "", now); ok {
					t.Error("scope-mismatched get hit the cache")
					return
				}
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 500; j++ {
			cache.put("all", 7, day, scope, "", "", "", now, now.Add(time.Hour), "cached")
		}
	}()
	wg.Wait()
}

// TestDataEventsSinceEmptyKinds checks the fake ledger treats an empty event
// list as every kind, matching ledger.Service.
func TestDataEventsSinceEmptyKinds(t *testing.T) {
	t.Parallel()

	f := dataNewFixture(t, []external.Project{{ID: 1, Name: "example/app"}})
	f.led.events = []dataFakeEvent{
		{project: 1, record: ledger.EventRecord{Item: 1, Event: ledger.EventReturned, At: dataNow}},
		{project: 1, record: ledger.EventRecord{Item: 2, Event: ledger.EventSubmitted, At: dataNow}},
		{project: 2, record: ledger.EventRecord{Item: 3, Event: ledger.EventReturned, At: dataNow}},
	}
	records, err := f.led.EventsSince(nil, 1, nil, time.Time{})
	if err != nil {
		t.Fatalf("EventsSince(nil kinds): %v", err)
	}
	if len(records) != 2 || records[0].Item != 1 || records[1].Item != 2 {
		t.Fatalf("EventsSince(nil kinds) = %+v, want both events of project 1", records)
	}
}
