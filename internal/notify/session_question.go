package notify

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	sessionQuestionWorkerName   = "notify-session-question"
	sessionQuestionEvery        = time.Minute
	sessionQuestionRecentWindow = 7 * 24 * time.Hour
	sessionQuestionListedItems  = 5

	sessionQuestionComeBack = "It will come back"
	sessionQuestionHandOver = "It will not come back; hand its work over to "
	sessionQuestionRetire   = "It will not come back; retire it without a hand-over"
)

func newSessionQuestions(m *module) *worker.Loop {
	return worker.New(m.clock, worker.Options{
		Name:  sessionQuestionWorkerName,
		Every: sessionQuestionEvery,
	}, m.runSessionQuestions)
}

type sessionQuestionRound struct {
	asks     []sessionQuestionAsk
	resolves []sessionQuestionResolve
}

type sessionQuestionAsk struct {
	session    session.Session
	project    external.ProjectID
	owned      []ledger.Item
	assigned   []ledger.Item
	waits      int
	waitedOn   int
	unread     int
	candidates []sessionQuestionCandidate
}

type sessionQuestionCandidate struct {
	name     string
	owned    int
	assigned int
}

type sessionQuestionResolve struct {
	id         ledger.PendingID
	resolution string
}

type sessionQuestionFacts struct {
	owned    map[session.SessionID][]ledger.Item
	assigned map[session.SessionID][]ledger.Item
	waits    map[session.SessionID]int
	waitedOn map[session.SessionID]int
	unread   map[session.SessionID]int
}

type sessionQuestionPeers struct {
	listed  bool
	members map[string]bool
	reason  string
}

func (m *module) runSessionQuestions(ctx context.Context) error {
	var planned sessionQuestionRound
	if err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		var err error
		planned, err = m.planSessionQuestions(tx)
		return err
	}); err != nil {
		return err
	}
	if len(planned.asks) == 0 && len(planned.resolves) == 0 {
		return nil
	}
	asking := make(map[session.SessionID]bool, len(planned.asks))
	for _, ask := range planned.asks {
		asking[ask.session.ID] = true
	}
	var reach sessionQuestionPeers
	if len(planned.asks) > 0 {
		reach = m.listPeersForQuestions(ctx)
	}

	var afterCommit []func()
	if err := dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		afterCommit = afterCommit[:0]
		current, err := m.planSessionQuestions(tx)
		if err != nil {
			return err
		}
		for _, r := range current.resolves {
			after, err := m.ledger.ResolveSessionQuestion(tx, r.id, r.resolution)
			if err != nil {
				return err
			}
			afterCommit = append(afterCommit, after)
		}
		for _, ask := range current.asks {
			if !asking[ask.session.ID] {
				continue
			}
			_, after, err := m.ledger.RaiseSessionQuestion(tx, ask.question(m.offlineAfter, reach))
			if err != nil {
				return err
			}
			afterCommit = append(afterCommit, after)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, after := range afterCommit {
		after()
	}
	return nil
}

func (m *module) planSessionQuestions(tx *gorm.DB) (sessionQuestionRound, error) {
	var round sessionQuestionRound
	sessions, err := m.session.All(tx)
	if err != nil {
		return round, err
	}
	now := m.clock.Now()
	eligible, err := m.eligibleForQuestions(tx, sessions, now)
	if err != nil {
		return round, err
	}

	// The window ends now, so it holds every open question; it starts at the
	// earliest OfflineSince of the eligible sessions, so it also holds every
	// question raised in their current offline periods.
	from := now
	for _, ask := range eligible {
		if ask.session.OfflineSince.Before(from) {
			from = ask.session.OfflineSince
		}
	}
	pendings, err := m.ledger.Pendings(tx, ledger.Filter{From: from, To: now.Add(time.Nanosecond)})
	if err != nil {
		return round, err
	}
	open := make(map[session.SessionID]ledger.Pending)
	lastRaised := make(map[session.SessionID]time.Time)
	for _, p := range pendings {
		if p.Session == 0 {
			continue
		}
		if p.ResolvedAt.IsZero() {
			open[p.Session] = p
		}
		if p.RaisedAt.After(lastRaised[p.Session]) {
			lastRaised[p.Session] = p.RaisedAt
		}
	}

	names := make(map[session.SessionID]string, len(sessions))
	for _, s := range sessions {
		names[s.ID] = s.Name
	}
	for _, s := range sessions {
		question, ok := open[s.ID]
		if !ok {
			continue
		}
		var resolution string
		switch {
		case !s.RetiredAt.IsZero():
			resolution = retiredResolution(s, names)
		case s.OfflineSince.IsZero() || question.RaisedAt.Before(s.OfflineSince):
			resolution = cameBackResolution(s)
		default:
			continue
		}
		round.resolves = append(round.resolves, sessionQuestionResolve{id: question.ID, resolution: resolution})
	}
	for _, ask := range eligible {
		if lastRaised[ask.session.ID].Before(ask.session.OfflineSince) {
			round.asks = append(round.asks, ask)
		}
	}
	return round, nil
}

func (m *module) eligibleForQuestions(tx *gorm.DB, sessions []session.Session, now time.Time) ([]sessionQuestionAsk, error) {
	var offline []session.Session
	for _, s := range sessions {
		if s.RetiredAt.IsZero() && !s.OfflineSince.IsZero() {
			offline = append(offline, s)
		}
	}
	if len(offline) == 0 {
		return nil, nil
	}
	facts, err := m.loadSessionQuestionFacts(tx)
	if err != nil {
		return nil, err
	}
	recent := now.Add(-sessionQuestionRecentWindow)
	var out []sessionQuestionAsk
	for _, s := range offline {
		project := facts.projectOf(s)
		if project == 0 {
			continue
		}
		ok, err := m.sessionQuestionEligible(tx, facts, s, recent)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		out = append(out, sessionQuestionAsk{
			session:    s,
			project:    project,
			owned:      facts.owned[s.ID],
			assigned:   facts.assigned[s.ID],
			waits:      facts.waits[s.ID],
			waitedOn:   facts.waitedOn[s.ID],
			unread:     facts.unread[s.ID],
			candidates: facts.candidates(s, sessions),
		})
	}
	return out, nil
}

func (m *module) loadSessionQuestionFacts(tx *gorm.DB) (sessionQuestionFacts, error) {
	facts := sessionQuestionFacts{
		owned:    make(map[session.SessionID][]ledger.Item),
		assigned: make(map[session.SessionID][]ledger.Item),
		waits:    make(map[session.SessionID]int),
		waitedOn: make(map[session.SessionID]int),
		unread:   make(map[session.SessionID]int),
	}
	notEnded := false
	items, err := m.ledger.List(tx, ledger.Filter{
		Kinds: []ledger.Kind{ledger.KindTask, ledger.KindUnit},
		Ended: &notEnded,
	})
	if err != nil {
		return facts, err
	}
	for _, item := range items {
		if item.Owner != 0 {
			facts.owned[item.Owner] = append(facts.owned[item.Owner], item)
		}
		if item.Kind == ledger.KindUnit && item.Assignee != 0 {
			facts.assigned[item.Assignee] = append(facts.assigned[item.Assignee], item)
		}
	}
	isOpen := true
	waits, err := m.ledger.Waits(tx, ledger.WaitFilter{Open: &isOpen})
	if err != nil {
		return facts, err
	}
	for _, w := range waits {
		if w.StartedBy != 0 {
			facts.waits[w.StartedBy]++
		}
		if w.WaitedSession != 0 {
			facts.waitedOn[w.WaitedSession]++
		}
	}
	stats, err := readNotifyReadStats(tx)
	if err != nil {
		return facts, err
	}
	for id, stat := range stats {
		facts.unread[id] = stat.Unread
	}
	return facts, nil
}

func (m *module) sessionQuestionEligible(tx *gorm.DB, facts sessionQuestionFacts, s session.Session, recent time.Time) (bool, error) {
	if len(facts.owned[s.ID]) > 0 || len(facts.assigned[s.ID]) > 0 || facts.waits[s.ID] > 0 || facts.waitedOn[s.ID] > 0 || facts.unread[s.ID] > 0 {
		return true, nil
	}
	if !s.RegisteredAt.IsZero() && !s.RegisteredAt.Before(recent) {
		return true, nil
	}
	// Recording takes a call, so a last call before the window rules out a record in it.
	// LastCallAt is saved in batches, so this holds only to within the save interval.
	if !s.LastCallAt.IsZero() && s.LastCallAt.Before(recent) {
		return false, nil
	}
	last, err := m.ledger.LastRecorded(tx, s.ID)
	if err != nil {
		return false, err
	}
	return !last.IsZero() && !last.Before(recent), nil
}

func (f sessionQuestionFacts) projectOf(s session.Session) external.ProjectID {
	if s.Project != 0 {
		return s.Project
	}
	var first ledger.Item
	for _, items := range [][]ledger.Item{f.owned[s.ID], f.assigned[s.ID]} {
		for _, item := range items {
			if first.ID == 0 || item.ID < first.ID {
				first = item
			}
		}
	}
	return first.Project
}

func (f sessionQuestionFacts) candidates(asked session.Session, sessions []session.Session) []sessionQuestionCandidate {
	var out []sessionQuestionCandidate
	for _, s := range sessions {
		if s.ID == asked.ID || !s.RetiredAt.IsZero() || !s.OfflineSince.IsZero() || s.Project != asked.Project {
			continue
		}
		out = append(out, sessionQuestionCandidate{
			name:     s.Name,
			owned:    len(f.owned[s.ID]),
			assigned: len(f.assigned[s.ID]),
		})
	}
	return out
}

func (m *module) listPeersForQuestions(ctx context.Context) sessionQuestionPeers {
	if m.peers == nil {
		return sessionQuestionPeers{reason: "peers is not enabled for the service"}
	}
	if !m.peers.Registered() {
		return sessionQuestionPeers{reason: "the service is not registered with the peers Broker"}
	}
	members, err := m.peers.Members(ctx)
	if err != nil {
		logger := m.logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.Warn("listing the dedicated peers topic for session questions failed", "error", err)
		return sessionQuestionPeers{reason: "listing the dedicated peers topic failed"}
	}
	present := make(map[string]bool, len(members))
	for _, address := range members {
		if address != "" {
			present[address] = true
		}
	}
	return sessionQuestionPeers{listed: true, members: present}
}

func (p sessionQuestionPeers) describe(address string) string {
	switch {
	case address == "":
		return "unreachable: it has no saved peers address"
	case !p.listed:
		return "unknown: " + p.reason
	case p.members[address]:
		return "reachable: its saved peers address is in the dedicated topic, so its peers adapter is still connected; the process may only be stuck and may not have exited"
	default:
		return "unreachable: its saved peers address is not in the dedicated topic"
	}
}

func (a sessionQuestionAsk) question(offlineAfter time.Duration, reach sessionQuestionPeers) ledger.SessionQuestion {
	s := a.session
	question := fmt.Sprintf(
		"Session %s made no call to devflow for %s and was marked offline at %s. "+
			"Will it come back? If not, should its work be handed over to another session, and to which one?",
		s.Name, durationText(offlineAfter), localTime(s.OfflineSince))

	var b strings.Builder
	if s.LastCallAt.IsZero() {
		b.WriteString("Last successful call: unknown, made before the service was upgraded\n")
	} else {
		fmt.Fprintf(&b, "Last successful call: %s\n", localTime(s.LastCallAt))
	}
	fmt.Fprintf(&b, "Marked offline at: %s\n", localTime(s.OfflineSince))
	fmt.Fprintf(&b, "Open items it owns: %s\n", itemsText(a.owned))
	fmt.Fprintf(&b, "Open units assigned to it: %s\n", itemsText(a.assigned))
	fmt.Fprintf(&b, "Open waits it recorded: %d\n", a.waits)
	fmt.Fprintf(&b, "Open waits for its answer: %d\n", a.waitedOn)
	fmt.Fprintf(&b, "Unread notifications: %d\n", a.unread)
	fmt.Fprintf(&b, "Peers address: %s\n", reach.describe(s.PeersAddress))
	if len(a.candidates) == 0 {
		b.WriteString("Sessions that can take over its work (same default project, not retired, not offline): none")
	} else {
		b.WriteString("Sessions that can take over its work (same default project, not retired, not offline):")
		for _, c := range a.candidates {
			fmt.Fprintf(&b, "\n- %s: owner of %s, assignee of %s",
				c.name, countText(c.owned, "open item"), countText(c.assigned, "open unit"))
		}
	}

	options := make([]string, 0, len(a.candidates)+2)
	options = append(options, sessionQuestionComeBack)
	for _, c := range a.candidates {
		options = append(options, sessionQuestionHandOver+c.name)
	}
	options = append(options, sessionQuestionRetire)
	return ledger.SessionQuestion{
		Session:  s.ID,
		Project:  a.project,
		Question: question,
		Context:  b.String(),
		Options:  options,
	}
}

func cameBackResolution(s session.Session) string {
	return fmt.Sprintf("%s called devflow again at %s; no answer is needed.", s.Name, localTime(s.LastCallAt))
}

func retiredResolution(s session.Session, names map[session.SessionID]string) string {
	by := sessionNameOr(names, s.RetiredBy)
	if s.HandedOverTo == 0 {
		return fmt.Sprintf("%s was retired at %s by %s without a hand-over; no answer is needed.",
			s.Name, localTime(s.RetiredAt), by)
	}
	return fmt.Sprintf("%s was retired at %s by %s and its work was handed over to %s; no answer is needed.",
		s.Name, localTime(s.RetiredAt), by, sessionNameOr(names, s.HandedOverTo))
}

func sessionNameOr(names map[session.SessionID]string, id session.SessionID) string {
	if name, ok := names[id]; ok && name != "" {
		return name
	}
	return "an unknown session"
}

func itemsText(items []ledger.Item) string {
	if len(items) == 0 {
		return "0"
	}
	listed := make([]string, 0, sessionQuestionListedItems)
	for i, item := range items {
		if i == sessionQuestionListedItems {
			break
		}
		if item.Issue != 0 {
			listed = append(listed, fmt.Sprintf("#%d %s", item.Issue, item.Title))
		} else {
			listed = append(listed, item.Title)
		}
	}
	text := fmt.Sprintf("%d (%s", len(items), strings.Join(listed, "; "))
	if more := len(items) - len(listed); more > 0 {
		text += fmt.Sprintf("; and %d more", more)
	}
	return text + ")"
}

func countText(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func durationText(d time.Duration) string {
	if d > 0 && d%time.Minute == 0 {
		return countText(int(d/time.Minute), "minute")
	}
	return d.String()
}

func localTime(t time.Time) string {
	return clock.Local(t).Format(time.RFC3339)
}
