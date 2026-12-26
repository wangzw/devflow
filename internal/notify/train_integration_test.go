package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
)

const (
	trainIntegrationHeadB = "b1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	trainIntegrationHeadC = "c1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	trainIntegrationHeadD = "d1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
)

type trainIntegrationEnv struct {
	t            *testing.T
	base         time.Time
	clock        *testclock.Clock
	db           *gorm.DB
	ext          *fakeExternal
	led          *fakeLedger
	sess         *fakeSession
	fm           *fakeTrainManager
	trainService train.ManagerService
	assembly     *notifyAssembly
}

func newTrainIntegrationEnv(t *testing.T) *trainIntegrationEnv {
	t.Helper()
	base := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	clock := testclock.New(base)
	assembly := openNotifyDB(t, Options{}, train.MigrationModule())
	env := &trainIntegrationEnv{
		t:        t,
		base:     base,
		clock:    clock,
		db:       assembly.DB,
		ext:      &fakeExternal{},
		led:      &fakeLedger{},
		sess:     &fakeSession{},
		fm:       &fakeTrainManager{},
		assembly: assembly,
	}
	env.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	env.led.putItem(trainHandleUnit(12, 41, "First unit", 30, 40))
	env.led.putItem(trainHandleUnit(13, 42, "Second unit", 31, 41))
	env.led.putSegmentUnits(2, trainHandleBranch, trainHandleHead, 12)
	env.led.putSegmentUnits(2, "feature/multi", trainIntegrationHeadB, 12, 13)
	env.led.putOwners(2, 30, 10, 30)
	env.led.putOpenAssignees(2, 20, 30)
	return env
}

func (e *trainIntegrationEnv) eventAt(id int64) time.Time {
	return e.base.Add(-time.Duration(100-id) * time.Minute)
}

func (e *trainIntegrationEnv) newModule(withTrain bool) *module {
	e.t.Helper()
	reg := core.New()
	database := &fakeDatabase{handle: e.db}
	register := func(name string, token any, instance any) {
		reg.Register(core.Module{
			Name:     name,
			Provides: []core.Provision{{Token: token}},
		})
		reg.Supply(instance, name)
	}
	register("test-db", (*speeddb.Database)(nil), database)
	register("test-external", (*external.Service)(nil), e.ext)
	register("test-session", (*session.Service)(nil), e.sess)
	register("test-ledger", (*ledger.Service)(nil), e.led)
	registerChangelogProviders(reg, e.assembly)
	if withTrain {
		var manager any = e.fm
		if e.trainService != nil {
			manager = e.trainService
		}
		register("test-train", (*train.ManagerService)(nil), manager)
	}
	instance, err := Module(Options{Clock: e.clock, Retention: time.Hour}).New(e.t.Context(), reg)
	if err != nil {
		e.t.Fatalf("notify module New (train %v): %v", withTrain, err)
	}
	m, ok := instance.(*module)
	if !ok || m == nil {
		e.t.Fatalf("notify module New instance = %T, want *module", instance)
	}
	return m
}

func (e *trainIntegrationEnv) migrate(m *module) {
	e.t.Helper()
	if err := Module(Options{Clock: e.clock, Retention: time.Hour}).Migrate(e.t.Context(), nil, m); err != nil {
		e.t.Fatalf("notify Migrate: %v", err)
	}
}

func (e *trainIntegrationEnv) start(m *module) {
	e.t.Helper()
	m.Start(e.t.Context())
	e.t.Cleanup(m.Stop)
}

func (e *trainIntegrationEnv) position(stream string) int64 {
	e.t.Helper()
	positions, err := readPositions(e.db)
	if err != nil {
		e.t.Fatalf("read positions: %v", err)
	}
	return positions[stream]
}

func (e *trainIntegrationEnv) inject(m *module, ev train.SourceEvent, wantPosition int64) {
	e.t.Helper()
	e.fm.putEvent(ev)
	e.fm.setBounds(1, ev.ID)
	e.fm.signal()
	waitProcessorFor(e.t, fmt.Sprintf("train event %d at position %d", ev.ID, wantPosition), func() bool {
		return e.position(streamTrain) == wantPosition && m.Idle()
	})
}

type trainIntegrationTrainManager struct {
	*train.Manager
	mu   sync.Mutex
	subs []chan struct{}
}

func (m *trainIntegrationTrainManager) Subscribe() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch := make(chan struct{}, 1)
	m.subs = append(m.subs, ch)
	return ch
}

func (m *trainIntegrationTrainManager) signal() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ch := range m.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

type trainIntegrationNotice struct {
	Number    int64     `gorm:"column:number"`
	ProjectID int64     `gorm:"column:project_id"`
	ItemID    int64     `gorm:"column:item_id"`
	Event     string    `gorm:"column:event"`
	Text      string    `gorm:"column:text"`
	Data      string    `gorm:"column:data"`
	At        time.Time `gorm:"column:at"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

func trainIntegrationNotices(t *testing.T, db *gorm.DB) []trainIntegrationNotice {
	t.Helper()
	var rows []trainIntegrationNotice
	if err := db.Raw(
		"SELECT number, project_id, item_id, event, text, data, at, created_at FROM notifications ORDER BY number",
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read notifications: %v", err)
	}
	return rows
}

type trainIntegrationWant struct {
	event      string
	itemID     int64
	text       string
	recipients []session.SessionID
	train      storedTrainMetadata
	delayed    bool
	at         time.Time
}

func requireTrainIntegrationNotices(t *testing.T, db *gorm.DB, wants []trainIntegrationWant) {
	t.Helper()
	rows := trainIntegrationNotices(t, db)
	if len(rows) != len(wants) {
		t.Fatalf("notification count = %d, want %d\nnotifications: %+v", len(rows), len(wants), rows)
	}
	for i, want := range wants {
		row := rows[i]
		if row.Number != int64(i+1) {
			t.Errorf("notification %d number = %d, want %d", i, row.Number, i+1)
		}
		if row.ProjectID != 2 || row.ItemID != want.itemID {
			t.Errorf("notification %d project/item = %d/%d, want 2/%d", row.Number, row.ProjectID, row.ItemID, want.itemID)
		}
		if row.Event != want.event {
			t.Errorf("notification %d event = %q, want %q", row.Number, row.Event, want.event)
		}
		if row.Text != want.text {
			t.Errorf("notification %d text = %q, want %q", row.Number, row.Text, want.text)
		}
		if !row.At.Equal(want.at.UTC()) {
			t.Errorf("notification %d at = %v, want %v", row.Number, row.At, want.at.UTC())
		}
		if got := processorRecipients(t, db, row.Number); !slices.Equal(got, want.recipients) {
			t.Errorf("notification %d recipients = %v, want %v", row.Number, got, want.recipients)
		}
		data := storedNotificationData(t, row.Data)
		if data.Project != "example/app" {
			t.Errorf("notification %d data project = %q, want example/app", row.Number, data.Project)
		}
		if data.Train == nil || *data.Train != want.train {
			t.Errorf("notification %d train metadata = %+v, want %+v", row.Number, data.Train, want.train)
		}
		if data.Delayed != want.delayed {
			t.Errorf("notification %d delayed = %v, want %v", row.Number, data.Delayed, want.delayed)
		}
		if want.train.SegmentID == 0 && strings.Contains(row.Data, "segment_id") {
			t.Errorf("notification %d data = %s, want no segment_id", row.Number, row.Data)
		}
	}
}

func trainIntegrationProcessEvent(id int64, at time.Time, eventType string) train.SourceEvent {
	return train.SourceEvent{
		ID:      id,
		Project: 2,
		Target:  "main",
		Type:    eventType,
		At:      at,
		Payload: json.RawMessage(`{}`),
	}
}

// TestTrainNotificationIntegration checks the full train source, module processor and retry flow over SQLite across events, restart and train disablement.
func TestTrainNotificationIntegration(t *testing.T) {
	e := newTrainIntegrationEnv(t)
	e.fm.putEvent(trainRetryTargetEvent(t, 10, "target_paused", e.eventAt(10), 0))
	e.fm.setBounds(1, 10)

	m := e.newModule(true)
	e.migrate(m)
	if seq, ok := readTrainPosition(t, e.db); !ok || seq != 10 {
		t.Fatalf("train position after Migrate = %d (present %v), want 10", seq, ok)
	}
	e.start(m)
	waitProcessorFor(t, "idle after initial train start", m.Idle)
	if got := e.position(streamTrain); got != 10 {
		t.Fatalf("train position after start = %d, want 10", got)
	}
	if got := e.fm.subscribeCount(); got != 1 {
		t.Fatalf("Subscribe calls after start = %d, want 1", got)
	}
	requireTrainIntegrationNotices(t, e.db, nil)

	var wants []trainIntegrationWant
	type step struct {
		ev   train.SourceEvent
		want *trainIntegrationWant
	}
	var steps []step

	segment := func(id int64, eventType string, segmentID int64) train.SourceEvent {
		return trainRetrySegmentEvent(t, id, eventType, segmentID, e.eventAt(id),
			trainHandleBranch, trainHandleHead, 50, 0)
	}
	target := func(id int64, eventType string, actor session.SessionID) train.SourceEvent {
		return trainRetryTargetEvent(t, id, eventType, e.eventAt(id), actor)
	}
	addSegment := func(ev train.SourceEvent, event, text string, itemID int64, segmentID int64, recips ...session.SessionID) {
		steps = append(steps, step{ev: ev, want: &trainIntegrationWant{
			event: event, itemID: itemID, text: text, recipients: recips,
			train: storedTrainMetadata{Target: "main", EventID: ev.ID, SegmentID: segmentID},
			at:    ev.At,
		}})
	}
	addTarget := func(ev train.SourceEvent, event, text string, recips ...session.SessionID) {
		steps = append(steps, step{ev: ev, want: &trainIntegrationWant{
			event: event, itemID: 0, text: text, recipients: recips,
			train: storedTrainMetadata{Target: "main", EventID: ev.ID},
			at:    ev.At,
		}})
	}

	addSegment(segment(11, "segment_failed", 31), recipients.EventSegmentFailed,
		"Segment 31 on main failed checks\n"+
			"Unit: Unit 12 (example/app#41 First unit)\n"+
			"Branch: feature/train\nHead a1b2c3d",
		12, 31, 30, 40, 50)
	addSegment(segment(12, "segment_voided", 31), recipients.EventSegmentVoided,
		"Segment 31 on main voided: timeout\nDetail: detail text\n"+
			"Unit: Unit 12 (example/app#41 First unit)\n"+
			"Branch: feature/train\nHead a1b2c3d",
		12, 31, 30, 40, 50)
	addSegment(segment(13, "segment_blocked", 31), recipients.EventSegmentBlocked,
		"Segment 31 on main blocked: branch_protected\nDetail: protected branch\n"+
			"Unit: Unit 12 (example/app#41 First unit)\n"+
			"Branch: feature/train\nHead a1b2c3d",
		12, 31, 30, 40, 50)
	addTarget(target(14, "target_breakage_opened", 0), recipients.EventTargetBreakageOpened,
		"Target main is broken\nFailing: build, lint\nLast passed a1b2c3d",
		10, 20, 30)
	addTarget(target(15, "target_breakage_closed", 0), recipients.EventTargetBreakageClosed,
		"Target main is no longer broken\nFixed by segment 35, head a1b2c3d",
		10, 20, 30)
	addTarget(target(16, "target_paused", 0), recipients.EventTargetPaused,
		"Target main paused\nReason: maintenance\nRequested by: user-a",
		10, 20, 30)
	addTarget(target(17, "target_resumed", 0), recipients.EventTargetResumed,
		"Target main resumed\nReason: done\nRequested by: user-a",
		10, 20, 30)
	addTarget(target(18, "target_changed_externally", 0), recipients.EventTargetChangedExternally,
		"Target main changed outside the merge train\nFrom 1111111 to a1b2c3d\nVoided segments: 31, 32",
		10, 20, 30)
	addTarget(target(19, "target_missing", 0), recipients.EventTargetMissing,
		"Target main no longer exists\nLast head 1111111\nVoided segments: 31",
		10, 20, 30)
	addTarget(target(20, "target_capacity_available", 0), recipients.EventTargetCapacityAvailable,
		"Target main has free capacity again\nOpen segments: 2 of 4",
		10, 20, 30)

	for i, eventType := range []string{
		"segment_accepted", "segment_retry_requested", "run_started",
		"run_finished", "segment_passed", "segment_landed",
	} {
		id := int64(21 + i)
		steps = append(steps, step{ev: trainIntegrationProcessEvent(id, e.eventAt(id), eventType)})
	}

	multi := trainRetrySegmentEvent(t, 27, "segment_failed", 32, e.eventAt(27),
		"feature/multi", trainIntegrationHeadB, 50, 60)
	addSegment(multi, recipients.EventSegmentFailed,
		"Segment 32 on main failed checks\n"+
			"Unit: Unit 12 (example/app#41 First unit)\n"+
			"Unit: Unit 13 (example/app#42 Second unit)\n"+
			"Branch: feature/multi\nHead b1b2c3d",
		0, 32, 30, 31, 40, 41, 50)
	zero := trainRetrySegmentEvent(t, 28, "segment_voided", 33, e.eventAt(28),
		"feature/none", trainIntegrationHeadC, 50, 0)
	addSegment(zero, recipients.EventSegmentVoided,
		"Segment 33 on main voided: timeout\nDetail: detail text\n"+
			"Branch: feature/none\nHead c1b2c3d",
		0, 33, 50)
	actorSegment := trainRetrySegmentEvent(t, 29, "segment_failed", 34, e.eventAt(29),
		trainHandleBranch, trainHandleHead, 50, 50)
	addSegment(actorSegment, recipients.EventSegmentFailed,
		"Segment 34 on main failed checks\n"+
			"Unit: Unit 12 (example/app#41 First unit)\n"+
			"Branch: feature/train\nHead a1b2c3d",
		12, 34, 30, 40)
	addTarget(target(30, "target_paused", 30), recipients.EventTargetPaused,
		"Target main paused\nReason: maintenance\nRequested by: user-a",
		10, 20)
	addTarget(target(31, "target_capacity_available", 30), recipients.EventTargetCapacityAvailable,
		"Target main has free capacity again\nOpen segments: 2 of 4",
		10, 20, 30)
	noRecipients := trainRetrySegmentEvent(t, 32, "segment_failed", 35, e.eventAt(32),
		"feature/orphan", trainIntegrationHeadD, 0, 0)
	steps = append(steps, step{ev: noRecipients})

	for _, st := range steps {
		e.inject(m, st.ev, st.ev.ID)
		if st.want != nil {
			wants = append(wants, *st.want)
		}
		if got := e.position(streamTrain); got != st.ev.ID {
			t.Fatalf("train position after event %d = %d", st.ev.ID, got)
		}
		requireTrainIntegrationNotices(t, e.db, wants)
	}
	if got := len(wants); got != 15 {
		t.Fatalf("expected notifications = %d, want 15", got)
	}
	if got := e.position(streamTrain); got != 32 {
		t.Fatalf("train position after injected events = %d, want 32", got)
	}

	m.Stop()
	m2 := e.newModule(true)
	e.start(m2)
	waitProcessorFor(t, "idle after restart", m2.Idle)
	requireTrainIntegrationNotices(t, e.db, wants)
	if got := e.position(streamTrain); got != 32 {
		t.Fatalf("train position after restart = %d, want 32", got)
	}
	resumeEv := target(33, "target_paused", 0)
	e.inject(m2, resumeEv, 33)
	wants = append(wants, trainIntegrationWant{
		event: recipients.EventTargetPaused, itemID: 0,
		text:       "Target main paused\nReason: maintenance\nRequested by: user-a",
		recipients: []session.SessionID{10, 20, 30},
		train:      storedTrainMetadata{Target: "main", EventID: 33},
		at:         resumeEv.At,
	})
	requireTrainIntegrationNotices(t, e.db, wants)
	m2.Stop()

	shelvedEv := target(34, "target_paused", 0)
	e.fm.putEvent(shelvedEv)
	e.fm.setBounds(1, 34)
	execSQL(t, e.db, `INSERT INTO notify_positions (stream, seq) VALUES (?, ?)
		ON CONFLICT(stream) DO UPDATE SET seq = excluded.seq`, streamTrain, 34)
	shelvedRow := ShelvedChange{
		Project:       2,
		Source:        streamTrain,
		Seq:           34,
		Attempts:      2,
		LastError:     "earlier failure",
		FirstFailedAt: e.clock.Now().Add(-2 * time.Hour),
		LastFailedAt:  e.clock.Now().Add(-time.Hour),
	}
	seedProcessorShelved(t, e.db, shelvedRow)
	eventsBefore := len(e.fm.eventsQueries())
	boundsBefore := len(e.fm.boundsSnapshot())
	subscribesBefore := e.fm.subscribeCount()

	disabled := e.newModule(false)
	if disabled.train != nil {
		t.Fatalf("disabled module train = %#v, want nil", disabled.train)
	}
	foundProcessor := false
	for _, bg := range disabled.background {
		p, ok := bg.(*processor)
		if !ok {
			continue
		}
		foundProcessor = true
		if _, ok := p.sources[streamTrain]; ok {
			t.Fatal("disabled module registered the train shelved source")
		}
	}
	if !foundProcessor {
		t.Fatal("disabled module has no processor background")
	}
	e.migrate(disabled)
	if got := e.position(streamTrain); got != 34 {
		t.Fatalf("train position after disabled Migrate = %d, want 34", got)
	}
	e.start(disabled)
	waitProcessorFor(t, "disabled idle", disabled.Idle)
	e.fm.signal()
	requireTrainIntegrationNotices(t, e.db, wants)
	if got := e.position(streamTrain); got != 34 {
		t.Fatalf("train position while disabled = %d, want 34", got)
	}
	if got := len(e.fm.eventsQueries()); got != eventsBefore {
		t.Fatalf("SourceEvents calls while disabled = %d, want unchanged %d", got, eventsBefore)
	}
	if got := len(e.fm.boundsSnapshot()); got != boundsBefore {
		t.Fatalf("SourceBounds calls while disabled = %d, want unchanged %d", got, boundsBefore)
	}
	if got := e.fm.subscribeCount(); got != subscribesBefore {
		t.Fatalf("Subscribe calls while disabled = %d, want unchanged %d", got, subscribesBefore)
	}
	rows := processorShelvedRows(t, e.db)
	if len(rows) != 1 || rows[0] != shelvedRow {
		t.Fatalf("shelved rows while disabled = %+v, want unchanged %+v", rows, shelvedRow)
	}
	disabled.Stop()

	enabled := e.newModule(true)
	e.migrate(enabled)
	if got := e.position(streamTrain); got != 34 {
		t.Fatalf("train position after re-enabled Migrate = %d, want 34", got)
	}
	if got := len(e.fm.boundsSnapshot()); got != boundsBefore {
		t.Fatalf("SourceBounds calls on re-enabled Migrate with existing position = %d, want %d", got, boundsBefore)
	}
	e.start(enabled)
	waitProcessorFor(t, "re-enabled retries shelved train event", func() bool {
		return len(processorShelvedRows(t, e.db)) == 0 && len(trainIntegrationNotices(t, e.db)) == len(wants)+1
	})
	waitProcessorFor(t, "re-enabled idle after retry", enabled.Idle)
	wants = append(wants, trainIntegrationWant{
		event: recipients.EventTargetPaused, itemID: 0,
		text:       "Target main paused\nReason: maintenance\nRequested by: user-a",
		recipients: []session.SessionID{10, 20, 30},
		train:      storedTrainMetadata{Target: "main", EventID: 34},
		delayed:    true,
		at:         shelvedEv.At,
	})
	requireTrainIntegrationNotices(t, e.db, wants)
	if got := e.position(streamTrain); got != 34 {
		t.Fatalf("train position after shelved retry = %d, want 34", got)
	}

	afterEv := target(35, "target_resumed", 0)
	e.inject(enabled, afterEv, 35)
	wants = append(wants, trainIntegrationWant{
		event: recipients.EventTargetResumed, itemID: 0,
		text:       "Target main resumed\nReason: done\nRequested by: user-a",
		recipients: []session.SessionID{10, 20, 30},
		train:      storedTrainMetadata{Target: "main", EventID: 35},
		at:         afterEv.At,
	})
	requireTrainIntegrationNotices(t, e.db, wants)
	if got := e.position(streamTrain); got != 35 {
		t.Fatalf("train position after resumed event = %d, want 35", got)
	}

	real := newTrainIntegrationEnv(t)
	cfg := train.DefaultConfig()
	cfg.DefaultTarget = "main"
	const (
		windowSessionA = session.SessionID(61)
		windowSessionB = session.SessionID(62)
	)
	execSQL(t, real.db, `INSERT INTO train_targets
		(repo, target, target_head, next_base, last_landed_head, updated)
		VALUES (?, ?, ?, ?, ?, ?)`,
		"project:2", "main", trainIntegrationHeadD, trainIntegrationHeadD, trainIntegrationHeadD, real.base)
	manager, err := train.NewManager(train.ManagerOptions{
		DB:       real.db,
		External: real.ext,
		Sessions: real.sess,
		Clock:    real.clock,
		ConfigFor: func(external.Project) (train.Config, error) {
			return cfg, nil
		},
	})
	if err != nil {
		t.Fatalf("train NewManager: %v", err)
	}
	realManager := &trainIntegrationTrainManager{Manager: manager}
	real.trainService = realManager
	realService, err := train.New(train.Options{
		Project:  external.Project{ID: 2, Name: "example/app", Target: "main"},
		Config:   cfg,
		DB:       real.db,
		External: real.ext,
		Sessions: real.sess,
		Clock:    real.clock,
	})
	if err != nil {
		t.Fatalf("train New: %v", err)
	}
	t.Cleanup(func() { _ = realService.Stop(context.Background()) })
	realModule := real.newModule(true)
	real.migrate(realModule)
	real.start(realModule)
	waitProcessorFor(t, "real train idle after start", realModule.Idle)
	if got := real.position(streamTrain); got != 0 {
		t.Fatalf("train position after real train start = %d, want 0", got)
	}
	requireTrainIntegrationNotices(t, real.db, nil)

	real.sess.setCaller(session.Caller{Session: session.Session{ID: windowSessionA, Name: "engineer-a"}})
	claimA, err := realService.Claim(t.Context(), train.ClaimRequest{
		Target: "main", Tag: "#41", RequestedBy: "engineer-a",
	})
	if err != nil {
		t.Fatalf("claim A: %v", err)
	}
	if claimA.State != "held" || claimA.NextBase == nil || *claimA.NextBase != trainIntegrationHeadD || claimA.ExpiresAt == nil {
		t.Fatalf("claim A = %+v, want held window at %s", claimA, trainIntegrationHeadD)
	}
	realManager.signal()
	waitProcessorFor(t, "real train event 1 processed", func() bool {
		return real.position(streamTrain) == 1 && realModule.Idle()
	})
	requireTrainIntegrationNotices(t, real.db, nil)

	real.sess.setCaller(session.Caller{Session: session.Session{ID: windowSessionB, Name: "engineer-b"}})
	claimB, err := realService.Claim(t.Context(), train.ClaimRequest{
		Target: "main", Tag: "#42", RequestedBy: "engineer-b",
	})
	if err != nil {
		t.Fatalf("claim B: %v", err)
	}
	if claimB.State != "waiting" || claimB.Position != 1 || claimB.Holder == nil || claimB.Holder.Tag != "#41" {
		t.Fatalf("claim B = %+v, want waiting behind #41", claimB)
	}
	realManager.signal()
	waitProcessorFor(t, "real train event 2 processed", func() bool {
		return real.position(streamTrain) == 2 && realModule.Idle()
	})
	requireTrainIntegrationNotices(t, real.db, nil)

	real.sess.setCaller(session.Caller{Session: session.Session{ID: windowSessionA, Name: "engineer-a"}})
	releaseA, err := realService.Release(t.Context(), train.ReleaseRequest{Target: "main"})
	if err != nil {
		t.Fatalf("release A: %v", err)
	}
	if releaseA.State != "ended" || releaseA.EndReason != "released" {
		t.Fatalf("release A = %+v, want ended/released", releaseA)
	}
	realManager.signal()
	waitProcessorFor(t, "real train events through 4 processed", func() bool {
		return real.position(streamTrain) == 4 && realModule.Idle()
	})
	expiresAt := real.base.Add(cfg.SubmitWindowTimeout)
	wantText := fmt.Sprintf("Submit window on main granted\n"+
		"Tag: #42\n"+
		"Next base %s\n"+
		"Expires at %s",
		trainIntegrationHeadD[:7], clock.Local(expiresAt).Format(time.RFC3339))
	requireTrainIntegrationNotices(t, real.db, []trainIntegrationWant{{
		event:      recipients.EventSubmitWindowGranted,
		itemID:     0,
		text:       wantText,
		recipients: []session.SessionID{windowSessionB},
		train:      storedTrainMetadata{Target: "main", EventID: 4},
		at:         real.base,
	}})
}
