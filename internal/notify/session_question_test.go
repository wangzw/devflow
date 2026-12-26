package notify

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

const sessionQuestionTestLimit = 30 * time.Minute

var sessionQuestionTestNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

type sessionQuestionEnv struct {
	clk  *testclock.Clock
	db   *gorm.DB
	sess *fakeSession
	led  *fakeLedger
	peer *fakePeers
	mod  *module
}

func newSessionQuestionEnv(t *testing.T, withPeers bool) *sessionQuestionEnv {
	t.Helper()
	clk := testclock.New(sessionQuestionTestNow)
	assembly := openNotifyDB(t, Options{Clock: clk, Retention: time.Hour})
	env := &sessionQuestionEnv{
		clk:  clk,
		db:   assembly.DB,
		sess: &fakeSession{},
		led:  &fakeLedger{now: clk.Now},
	}
	if withPeers {
		env.peer = newFakePeers(clk)
		env.peer.forceRegistered(true)
	}
	env.restart()
	return env
}

func (e *sessionQuestionEnv) restart() {
	m := &module{
		clock:        e.clk,
		offlineAfter: sessionQuestionTestLimit,
		db:           e.db,
		session:      e.sess,
		ledger:       e.led,
		logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if e.peer != nil {
		m.peers = e.peer
	}
	e.mod = m
}

func (e *sessionQuestionEnv) round(t *testing.T) {
	t.Helper()
	if err := e.mod.runSessionQuestions(t.Context()); err != nil {
		t.Fatalf("runSessionQuestions: %v", err)
	}
}

func (e *sessionQuestionEnv) questionsAbout(id session.SessionID) []ledger.SessionQuestion {
	var out []ledger.SessionQuestion
	for _, q := range e.led.raisedQuestions() {
		if q.Session == id {
			out = append(out, q)
		}
	}
	return out
}

func (e *sessionQuestionEnv) onlyQuestionAbout(t *testing.T, id session.SessionID) ledger.SessionQuestion {
	t.Helper()
	got := e.questionsAbout(id)
	if len(got) != 1 {
		t.Fatalf("questions raised about session %d = %d, want 1: %+v", id, len(got), got)
	}
	return got[0]
}

func offlineSession(id session.SessionID, name string, project external.ProjectID) session.Session {
	return session.Session{
		ID:           id,
		Name:         name,
		Project:      project,
		RegisteredAt: sessionQuestionTestNow.AddDate(0, 0, -30),
		PeersAddress: name + "@host#b1",
		LastCallAt:   sessionQuestionTestNow.Add(-time.Hour),
		OfflineSince: sessionQuestionTestNow.Add(-time.Hour + sessionQuestionTestLimit),
	}
}

func onlineSession(id session.SessionID, name string, project external.ProjectID) session.Session {
	return session.Session{
		ID:           id,
		Name:         name,
		Project:      project,
		RegisteredAt: sessionQuestionTestNow.AddDate(0, 0, -30),
		PeersAddress: name + "@host#b1",
		LastCallAt:   sessionQuestionTestNow.Add(-time.Minute),
	}
}

func openUnit(id ledger.ItemID, issue int, title string, project external.ProjectID, owner, assignee session.SessionID) ledger.Item {
	return ledger.Item{
		ID: id, Project: project, Kind: ledger.KindUnit, Title: title, Issue: issue,
		Owner: owner, Assignee: assignee, Status: ledger.EventStarted, Dispatched: assignee != 0,
	}
}

func requireContains(t *testing.T, what, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%s does not contain %q:\n%s", what, want, text)
		}
	}
}

func requireOptions(t *testing.T, q ledger.SessionQuestion, want ...string) {
	t.Helper()
	if !slices.Equal(q.Options, want) {
		t.Errorf("options = %q, want %q", q.Options, want)
	}
}

// TestSessionQuestionAsksAboutOfflineSession checks an offline session with an
// in-progress unit is asked about in its default project, with the context and
// options the service generates, in a write transaction whose after-commit
// function runs once.
func TestSessionQuestionAsksAboutOfflineSession(t *testing.T) {
	env := newSessionQuestionEnv(t, true)
	engineer := offlineSession(2, "engineer-1", 1)
	env.sess.setSessions(
		onlineSession(1, "architect-a", 1),
		engineer,
		onlineSession(3, "engineer-2", 1),
	)
	env.peer.SetMembers(engineer.PeersAddress)
	env.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Session exit", Issue: 1039, Owner: 1})
	env.led.putItem(openUnit(12, 1043, "Mark offline sessions", 1, 1, 2))
	env.led.putItem(openUnit(13, 1042, "Retired records", 1, 1, 3))
	ended := openUnit(11, 1041, "Ended unit", 1, 2, 2)
	ended.Ended = true
	env.led.putItem(ended)
	env.led.putWait(ledger.Wait{ID: 1, Project: 1, Kind: ledger.WaitAnswer, StartedBy: 2, WaitedSession: 1})
	env.led.putWait(ledger.Wait{ID: 2, Project: 1, Kind: ledger.WaitLoad, StartedBy: 2, EndedAt: sessionQuestionTestNow.Add(-2 * time.Hour)})
	env.led.putWait(ledger.Wait{ID: 3, Project: 1, Kind: ledger.WaitAnswer, StartedBy: 1, WaitedSession: 2})
	env.led.putWait(ledger.Wait{ID: 4, Project: 1, Kind: ledger.WaitAnswer, StartedBy: 3, WaitedSession: 2})
	env.led.putWait(ledger.Wait{ID: 5, Project: 1, Kind: ledger.WaitAnswer, StartedBy: 3, WaitedSession: 2, EndedAt: sessionQuestionTestNow.Add(-2 * time.Hour)})
	seedWakeNotice(t, env.db, sessionQuestionTestNow.Add(-50*time.Minute), 2)
	seedWakeNotice(t, env.db, sessionQuestionTestNow.Add(-40*time.Minute), 2, 3)

	env.round(t)

	q := env.onlyQuestionAbout(t, 2)
	if q.Project != 1 {
		t.Errorf("project = %d, want the default project 1", q.Project)
	}
	requireContains(t, "question", q.Question, "engineer-1", "30 minutes", localTime(engineer.OfflineSince), "Will it come back?")
	requireContains(t, "context", q.Context,
		"Last successful call: "+localTime(engineer.LastCallAt),
		"Marked offline at: "+localTime(engineer.OfflineSince),
		"Open items it owns: 0",
		"Open units assigned to it: 1 (#1043 Mark offline sessions)",
		"Open waits it recorded: 1",
		"Open waits for its answer: 2",
		"Unread notifications: 2",
		"Peers address: reachable",
	)
	if strings.Contains(q.Context, engineer.PeersAddress) {
		t.Errorf("context contains the raw peers address:\n%s", q.Context)
	}
	requireOptions(t, q,
		"It will come back",
		"It will not come back; hand its work over to architect-a",
		"It will not come back; hand its work over to engineer-2",
		"It will not come back; retire it without a hand-over",
	)
	stored := env.led.sessionQuestions()
	if len(stored) != 1 || stored[0].Session != 2 || stored[0].Kind != ledger.PendingDecision || stored[0].Item != 0 {
		t.Errorf("stored questions = %+v, want one unattached decision about session 2", stored)
	}
	handle := env.led.lastQuestionHandle()
	if marker, ok := handle.Statement.ConnPool.(interface{ IsWriteTransaction() bool }); !ok || !marker.IsWriteTransaction() {
		t.Error("RaiseSessionQuestion did not run in a write transaction")
	}
	if got := env.led.afterCommitCount(); got != 1 {
		t.Errorf("after-commit calls = %d, want 1", got)
	}
}

// TestSessionQuestionPeersReachability checks the three peers states: the
// saved address in the topic, not in the topic or not saved, and unknown
// without peers, without registration or when listing fails.
func TestSessionQuestionPeersReachability(t *testing.T) {
	cases := []struct {
		name       string
		withPeers  bool
		setup      func(*sessionQuestionEnv, *session.Session)
		want       []string
		wantListed int
	}{
		{
			name:      "address in members",
			withPeers: true,
			setup: func(e *sessionQuestionEnv, s *session.Session) {
				e.peer.SetMembers("architect-a@host#b1", s.PeersAddress)
			},
			want:       []string{"Peers address: reachable", "the process may only be stuck and may not have exited"},
			wantListed: 1,
		},
		{
			name:      "address not in members",
			withPeers: true,
			setup: func(e *sessionQuestionEnv, _ *session.Session) {
				e.peer.SetMembers("architect-a@host#b1")
			},
			want:       []string{"Peers address: unreachable: its saved peers address is not in the dedicated topic"},
			wantListed: 1,
		},
		{
			name:      "no saved address",
			withPeers: true,
			setup: func(e *sessionQuestionEnv, s *session.Session) {
				s.PeersAddress = ""
				e.peer.SetMembers("architect-a@host#b1")
			},
			want:       []string{"Peers address: unreachable: it has no saved peers address"},
			wantListed: 1,
		},
		{
			name: "peers not assembled",
			want: []string{"Peers address: unknown: peers is not enabled for the service"},
		},
		{
			name:      "service not registered",
			withPeers: true,
			setup: func(e *sessionQuestionEnv, _ *session.Session) {
				e.peer.forceRegistered(false)
			},
			want: []string{"Peers address: unknown: the service is not registered with the peers Broker"},
		},
		{
			name:      "listing fails",
			withPeers: true,
			setup: func(e *sessionQuestionEnv, _ *session.Session) {
				e.peer.SetMembersErr(errors.New("broker went away"))
			},
			want:       []string{"Peers address: unknown: listing the dedicated peers topic failed"},
			wantListed: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newSessionQuestionEnv(t, tc.withPeers)
			engineer := offlineSession(2, "engineer-1", 1)
			if tc.setup != nil {
				tc.setup(env, &engineer)
			}
			env.sess.setSessions(engineer)
			env.led.putItem(openUnit(12, 1043, "Mark offline sessions", 1, 1, 2))

			env.round(t)

			q := env.onlyQuestionAbout(t, 2)
			requireContains(t, "context", q.Context, tc.want...)
			if env.peer != nil {
				if got := env.peer.MembersCalls(); got != tc.wantListed {
					t.Errorf("topic listings = %d, want %d", got, tc.wantListed)
				}
			}
		})
	}
}

// TestSessionQuestionCandidates checks only sessions with the same default
// project that are neither retired nor offline are offered, each with its
// counts of open owned items and assigned units, and the asked session is not.
func TestSessionQuestionCandidates(t *testing.T) {
	env := newSessionQuestionEnv(t, false)
	retired := onlineSession(6, "engineer-5", 1)
	retired.RetiredAt = sessionQuestionTestNow.Add(-time.Hour)
	retired.OfflineSince = sessionQuestionTestNow.Add(-2 * time.Hour)
	env.sess.setSessions(
		onlineSession(1, "architect-a", 1),
		offlineSession(2, "engineer-1", 1),
		onlineSession(3, "engineer-2", 1),
		onlineSession(4, "engineer-3", 2),
		offlineSession(5, "engineer-4", 1),
		retired,
	)
	env.led.putItem(openUnit(12, 1043, "Mark offline sessions", 1, 1, 2))
	env.led.putItem(openUnit(13, 1042, "Retired records", 1, 1, 3))
	ended := openUnit(14, 1041, "Ended unit", 1, 1, 3)
	ended.Ended = true
	env.led.putItem(ended)

	env.round(t)

	q := env.onlyQuestionAbout(t, 2)
	requireOptions(t, q,
		"It will come back",
		"It will not come back; hand its work over to architect-a",
		"It will not come back; hand its work over to engineer-2",
		"It will not come back; retire it without a hand-over",
	)
	requireContains(t, "context", q.Context,
		"- architect-a: owner of 2 open items, assignee of 0 open units",
		"- engineer-2: owner of 0 open items, assignee of 1 open unit",
	)
	for _, absent := range []string{"- engineer-1:", "engineer-3", "engineer-4", "engineer-5"} {
		if strings.Contains(q.Context, absent) {
			t.Errorf("context lists %q as a candidate:\n%s", absent, q.Context)
		}
	}
}

// TestSessionQuestionContextMarkdown checks the context is valid block
// Markdown that renders the eight facts and the candidates as two lists.
func TestSessionQuestionContextMarkdown(t *testing.T) {
	env := newSessionQuestionEnv(t, false)
	env.sess.setSessions(
		onlineSession(1, "architect-a", 1),
		offlineSession(2, "engineer-1", 1),
		onlineSession(3, "engineer-2", 1),
	)
	env.led.putItem(openUnit(12, 1043, "Mark offline sessions", 1, 1, 2))

	env.round(t)

	q := env.onlyQuestionAbout(t, 2)
	if err := mdtext.Context.CheckStructure("context", q.Context); err != nil {
		t.Errorf("context is not valid block Markdown: %v\n%s", err, q.Context)
	}
	html := mdtext.RenderBlock(q.Context)
	if got := strings.Count(html, "<ul>"); got != 2 {
		t.Fatalf("rendered context has %d lists, want 2:\n%s", got, html)
	}
	facts, candidates, _ := strings.Cut(html[strings.Index(html, "<ul>")+len("<ul>"):], "<ul>")
	if got := strings.Count(facts, "<li>"); got != 8 {
		t.Errorf("facts list has %d items, want 8:\n%s", got, html)
	}
	if got := strings.Count(candidates, "<li>"); got != 2 {
		t.Errorf("candidate list has %d items, want 2:\n%s", got, html)
	}
}

// TestSessionQuestionAsksOncePerOfflinePeriod checks later rounds and a
// restarted service raise no second question for the same offline period.
func TestSessionQuestionAsksOncePerOfflinePeriod(t *testing.T) {
	env := newSessionQuestionEnv(t, false)
	env.sess.setSessions(offlineSession(2, "engineer-1", 1))
	env.led.putItem(openUnit(12, 1043, "Mark offline sessions", 1, 1, 2))

	env.round(t)
	env.clk.Advance(time.Minute)
	env.round(t)
	env.restart()
	env.clk.Advance(time.Minute)
	env.round(t)

	if got := env.questionsAbout(2); len(got) != 1 {
		t.Errorf("raise calls = %d, want 1", len(got))
	}
	if got := env.led.sessionQuestions(); len(got) != 1 || !got[0].ResolvedAt.IsZero() {
		t.Errorf("stored questions = %+v, want one open question", got)
	}
	if got := env.led.resolvedQuestions(); len(got) != 0 {
		t.Errorf("resolve calls = %+v, want none", got)
	}
}

// TestSessionQuestionResolves checks an unanswered question is resolved by the
// service when its session calls again, when it calls again and goes offline
// once more, which also raises a question for the new offline period, and when
// it is retired with or without a hand-over.
func TestSessionQuestionResolves(t *testing.T) {
	cameBack := func(s session.Session, _ time.Time) string {
		return "engineer-1 called devflow again at " + localTime(s.LastCallAt) + "; no answer is needed."
	}
	cases := []struct {
		name    string
		change  func(s *session.Session, now time.Time)
		want    func(s session.Session, now time.Time) string
		reasked bool
	}{
		{
			name: "comes back",
			change: func(s *session.Session, now time.Time) {
				s.OfflineSince = time.Time{}
				s.LastCallAt = now
			},
			want: cameBack,
		},
		{
			name: "comes back and goes offline again",
			change: func(s *session.Session, _ time.Time) {
				s.LastCallAt = sessionQuestionTestNow.Add(time.Minute)
				s.OfflineSince = s.LastCallAt.Add(sessionQuestionTestLimit)
			},
			want:    cameBack,
			reasked: true,
		},
		{
			name: "retired with a hand-over",
			change: func(s *session.Session, now time.Time) {
				s.RetiredAt = now
				s.RetiredBy = 1
				s.HandedOverTo = 3
			},
			want: func(_ session.Session, now time.Time) string {
				return "engineer-1 was retired at " + localTime(now) +
					" by architect-a and its work was handed over to engineer-2; no answer is needed."
			},
		},
		{
			name: "retired without a hand-over",
			change: func(s *session.Session, now time.Time) {
				s.RetiredAt = now
				s.RetiredBy = 1
			},
			want: func(_ session.Session, now time.Time) string {
				return "engineer-1 was retired at " + localTime(now) + " by architect-a without a hand-over; no answer is needed."
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newSessionQuestionEnv(t, false)
			architect := onlineSession(1, "architect-a", 1)
			other := onlineSession(3, "engineer-2", 1)
			engineer := offlineSession(2, "engineer-1", 1)
			engineer.RegisteredAt = sessionQuestionTestNow.AddDate(0, 0, -1)
			env.sess.setSessions(architect, engineer, other)
			env.round(t)
			first := env.led.sessionQuestions()

			env.clk.Advance(sessionQuestionTestLimit + 2*time.Minute)
			tc.change(&engineer, env.clk.Now())
			env.sess.setSessions(architect, engineer, other)
			env.round(t)
			env.round(t)

			want := tc.want(engineer, env.clk.Now())
			resolved := env.led.resolvedQuestions()
			if len(first) != 1 || len(resolved) != 1 || resolved[0].id != first[0].ID || resolved[0].resolution != want {
				t.Fatalf("resolve calls = %+v for questions %+v, want one for the first question with %q", resolved, first, want)
			}
			stored := env.led.sessionQuestions()
			if stored[0].ResolvedAt.IsZero() || stored[0].ResolvedBy != 0 {
				t.Errorf("first question = %+v, want it resolved by the service", stored[0])
			}
			wantQuestions := 1
			if tc.reasked {
				wantQuestions = 2
			}
			if len(stored) != wantQuestions || len(env.led.raisedQuestions()) != wantQuestions {
				t.Fatalf("stored questions = %+v, want %d", stored, wantQuestions)
			}
			if tc.reasked && (!stored[1].ResolvedAt.IsZero() || stored[1].RaisedAt.Before(engineer.OfflineSince)) {
				t.Errorf("new question = %+v, want open and raised in the current offline period", stored[1])
			}
			if got := env.led.afterCommitCount(); got != wantQuestions+1 {
				t.Errorf("after-commit calls = %d, want %d", got, wantQuestions+1)
			}
		})
	}
}

// TestSessionQuestionNotAskedAgainAfterAnswer checks a question the user
// answered keeps the still offline session from being asked again, and the
// session is asked once more after it comes back and goes offline again.
func TestSessionQuestionNotAskedAgainAfterAnswer(t *testing.T) {
	env := newSessionQuestionEnv(t, false)
	engineer := offlineSession(2, "engineer-1", 1)
	env.sess.setSessions(onlineSession(1, "architect-a", 1), engineer)
	env.led.putItem(openUnit(12, 1043, "Mark offline sessions", 1, 1, 2))
	env.round(t)
	first := env.led.sessionQuestions()[0]
	env.led.resolveByUser(first.ID, 1, "It will come back")

	env.clk.Advance(5 * time.Minute)
	env.round(t)
	env.restart()
	env.round(t)
	if got := env.questionsAbout(2); len(got) != 1 {
		t.Fatalf("raise calls while still offline after the answer = %d, want 1", len(got))
	}

	engineer.OfflineSince = time.Time{}
	engineer.LastCallAt = env.clk.Now()
	env.sess.setSessions(onlineSession(1, "architect-a", 1), engineer)
	env.round(t)
	if got := env.led.resolvedQuestions(); len(got) != 0 {
		t.Errorf("resolve calls after coming back = %+v, want none for an answered question", got)
	}

	env.clk.Advance(sessionQuestionTestLimit + time.Minute)
	engineer.OfflineSince = engineer.LastCallAt.Add(sessionQuestionTestLimit)
	env.sess.setSessions(onlineSession(1, "architect-a", 1), engineer)
	env.round(t)

	stored := env.led.sessionQuestions()
	if len(stored) != 2 {
		t.Fatalf("stored questions = %+v, want a second question for the new offline period", stored)
	}
	if stored[1].RaisedAt.Before(engineer.OfflineSince) || !stored[1].ResolvedAt.IsZero() {
		t.Errorf("second question = %+v, want open and raised in the new offline period", stored[1])
	}
}

// TestSessionQuestionSkipsInactiveOfflineSession checks an offline session is
// asked only when it holds open items, open waits or unread notifications, is
// waited on for an answer, or registered or recorded in the last 7 days.
func TestSessionQuestionSkipsInactiveOfflineSession(t *testing.T) {
	env := newSessionQuestionEnv(t, false)
	old := sessionQuestionTestNow.AddDate(0, 0, -8)
	inactive := offlineSession(2, "engineer-1", 1)
	recentName := offlineSession(3, "engineer-2", 1)
	recentName.RegisteredAt = sessionQuestionTestNow.AddDate(0, 0, -6)
	recentLedger := offlineSession(4, "engineer-3", 1)
	waiting := offlineSession(5, "engineer-4", 1)
	unread := offlineSession(6, "engineer-5", 1)
	waitedOn := offlineSession(7, "engineer-6", 1)
	env.sess.setSessions(inactive, recentName, recentLedger, waiting, unread, waitedOn)
	env.led.putLastRecorded(2, old)
	env.led.putLastRecorded(4, sessionQuestionTestNow.AddDate(0, 0, -6))
	env.led.putWait(ledger.Wait{ID: 1, Project: 1, Kind: ledger.WaitLoad, StartedBy: 5})
	env.led.putWait(ledger.Wait{ID: 2, Project: 1, Kind: ledger.WaitAnswer, StartedBy: 1, WaitedSession: 7})
	seedWakeNotice(t, env.db, old, 6)

	env.round(t)

	asked := make(map[session.SessionID]bool)
	for _, q := range env.led.raisedQuestions() {
		asked[q.Session] = true
	}
	want := map[session.SessionID]bool{3: true, 4: true, 5: true, 6: true, 7: true}
	if len(asked) != len(want) {
		t.Errorf("asked sessions = %v, want %v", asked, want)
	}
	for id := range want {
		if !asked[id] {
			t.Errorf("session %d was not asked", id)
		}
	}
	if asked[2] {
		t.Error("inactive offline session was asked")
	}
}

// TestSessionQuestionSkipsRecordLookupAfterStaleCall checks the last recorded
// time is not read for an offline session whose last call is older than 7
// days, and still read for one with no last call. The fake reports a recent
// record for both, which the stale session could not have made.
func TestSessionQuestionSkipsRecordLookupAfterStaleCall(t *testing.T) {
	env := newSessionQuestionEnv(t, false)
	stale := offlineSession(2, "engineer-1", 1)
	stale.LastCallAt = sessionQuestionTestNow.AddDate(0, 0, -8)
	stale.OfflineSince = stale.LastCallAt.Add(sessionQuestionTestLimit)
	legacy := offlineSession(3, "engineer-2", 1)
	legacy.LastCallAt = time.Time{}
	env.sess.setSessions(stale, legacy)
	env.led.putLastRecorded(2, sessionQuestionTestNow.AddDate(0, 0, -6))
	env.led.putLastRecorded(3, sessionQuestionTestNow.AddDate(0, 0, -6))

	env.round(t)

	if got := env.questionsAbout(2); len(got) != 0 {
		t.Errorf("questions about the session whose last call is older than 7 days = %+v, want none", got)
	}
	env.onlyQuestionAbout(t, 3)
}

// TestSessionQuestionStaleCallStillAsksWhenHoldingWork checks an offline
// session whose last call is older than 7 days is still asked about when it
// owns an open item or is waited on for an answer.
func TestSessionQuestionStaleCallStillAsksWhenHoldingWork(t *testing.T) {
	env := newSessionQuestionEnv(t, false)
	holder := offlineSession(2, "engineer-1", 1)
	holder.LastCallAt = sessionQuestionTestNow.AddDate(0, 0, -8)
	holder.OfflineSince = holder.LastCallAt.Add(sessionQuestionTestLimit)
	waitedOn := offlineSession(3, "engineer-2", 1)
	waitedOn.LastCallAt = holder.LastCallAt
	waitedOn.OfflineSince = holder.OfflineSince
	env.sess.setSessions(onlineSession(1, "architect-a", 1), holder, waitedOn)
	env.led.putItem(openUnit(12, 1043, "Mark offline sessions", 1, 1, 2))
	env.led.putWait(ledger.Wait{ID: 1, Project: 1, Kind: ledger.WaitAnswer, StartedBy: 1, WaitedSession: 3})

	env.round(t)

	env.onlyQuestionAbout(t, 2)
	env.onlyQuestionAbout(t, 3)
}

// TestSessionQuestionSkipsSessionWithoutProject checks a session with no
// default project is asked in the project of its first open item, and not at
// all when it has no open item.
func TestSessionQuestionSkipsSessionWithoutProject(t *testing.T) {
	env := newSessionQuestionEnv(t, false)
	noItems := offlineSession(2, "engineer-1", 0)
	noItems.RegisteredAt = sessionQuestionTestNow.AddDate(0, 0, -1)
	withItem := offlineSession(3, "engineer-2", 0)
	env.sess.setSessions(noItems, withItem)
	env.led.putItem(openUnit(21, 7, "Later unit", 3, 0, 3))
	env.led.putItem(openUnit(20, 6, "First unit", 2, 0, 3))

	env.round(t)

	if got := env.questionsAbout(2); len(got) != 0 {
		t.Errorf("questions about the session without project or items = %+v, want none", got)
	}
	q := env.onlyQuestionAbout(t, 3)
	if q.Project != 2 {
		t.Errorf("project = %d, want 2 from the first open item", q.Project)
	}
}

// TestSessionQuestionListsTopicOutsideTransaction checks the dedicated topic is
// listed while no database transaction is open: with a single connection, a
// query from Members would block behind an open transaction.
func TestSessionQuestionListsTopicOutsideTransaction(t *testing.T) {
	env := newSessionQuestionEnv(t, true)
	engineer := offlineSession(2, "engineer-1", 1)
	env.sess.setSessions(engineer)
	env.led.putItem(openUnit(12, 1043, "Mark offline sessions", 1, 1, 2))
	env.peer.SetMembers(engineer.PeersAddress)
	sqlDB, err := env.db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	var queryErr error
	env.peer.setMembersHook(func() {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		var one int
		queryErr = env.db.WithContext(ctx).Raw("SELECT 1").Scan(&one).Error
	})

	env.round(t)

	if env.peer.MembersCalls() != 1 {
		t.Fatalf("Members calls = %d, want 1", env.peer.MembersCalls())
	}
	if queryErr != nil {
		t.Errorf("Members ran inside a database transaction: %v", queryErr)
	}
	env.onlyQuestionAbout(t, 2)
}

// TestSessionQuestionRechecksBeforeRaising checks a session that calls again
// while the dedicated topic is listed is not asked about.
func TestSessionQuestionRechecksBeforeRaising(t *testing.T) {
	env := newSessionQuestionEnv(t, true)
	engineer := offlineSession(2, "engineer-1", 1)
	env.sess.setSessions(engineer)
	env.led.putItem(openUnit(12, 1043, "Mark offline sessions", 1, 1, 2))
	env.peer.SetMembers(engineer.PeersAddress)
	env.peer.setMembersHook(func() {
		back := engineer
		back.OfflineSince = time.Time{}
		back.LastCallAt = env.clk.Now()
		env.sess.setSessions(back)
	})

	env.round(t)

	if got := env.peer.MembersCalls(); got != 1 {
		t.Fatalf("Members calls = %d, want 1 for the session planned to be asked", got)
	}
	if got := env.led.raisedQuestions(); len(got) != 0 {
		t.Errorf("raise calls = %+v, want none for a session that called again", got)
	}
	if got := env.led.afterCommitCount(); got != 0 {
		t.Errorf("after-commit calls = %d, want 0", got)
	}
}

// TestSessionQuestionWorkerAssembly checks the background work is assembled
// only when an offline limit is given.
func TestSessionQuestionWorkerAssembly(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit time.Duration
		want  bool
	}{
		{name: "zero limit", limit: 0, want: false},
		{name: "offline limit", limit: sessionQuestionTestLimit, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newSessionQuestionModule(t, tc.limit)
			assembled := m.sessionQuestions != nil && slices.ContainsFunc(m.background, func(b background) bool {
				return b == background(m.sessionQuestions)
			})
			if assembled != tc.want {
				t.Errorf("session question worker assembled = %v, want %v", assembled, tc.want)
			}
			if m.offlineAfter != tc.limit {
				t.Errorf("offline limit = %v, want %v", m.offlineAfter, tc.limit)
			}
		})
	}
}

func newSessionQuestionModule(t *testing.T, offlineAfter time.Duration) *module {
	t.Helper()
	clk := testclock.New(sessionQuestionTestNow)
	assembly := openNotifyDB(t, Options{Clock: clk, Retention: time.Hour})
	reg := core.New()
	database := &fakeDatabase{handle: assembly.DB}
	ext := &fakeExternal{}
	sess := &fakeSession{}
	led := &fakeLedger{}
	reg.Register(testProviderModule("test-db", (*speeddb.Database)(nil), database))
	reg.Register(testProviderModule("test-external", (*external.Service)(nil), ext))
	reg.Register(testProviderModule("test-session", (*session.Service)(nil), sess))
	reg.Register(testProviderModule("test-ledger", (*ledger.Service)(nil), led))
	registerChangelogProviders(reg, assembly)
	reg.Supply(database, "test-db")
	reg.Supply(ext, "test-external")
	reg.Supply(sess, "test-session")
	reg.Supply(led, "test-ledger")
	reg.Register(core.Module{
		Name:     "test-peers",
		Provides: []core.Provision{{Token: (*peers.Service)(nil)}},
	})
	reg.Supply(newFakePeers(clk), "test-peers")
	instance, err := Module(Options{Clock: clk, Retention: time.Hour, OfflineAfter: offlineAfter}).New(context.Background(), reg)
	if err != nil {
		t.Fatalf("Module.New: %v", err)
	}
	m, ok := instance.(*module)
	if !ok || m == nil {
		t.Fatalf("Module.New returned %T, want *module", instance)
	}
	return m
}
