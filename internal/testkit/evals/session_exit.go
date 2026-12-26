package evals

import (
	"context"
	"fmt"
	"strings"
	"time"

	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	offlineQuestionComeBack = "It will come back"
	offlineQuestionHandOver = "It will not come back; hand its work over to "
	offlineQuestionRetire   = "It will not come back; retire it without a hand-over"
)

// MarkSessionOffline marks the session record of the base name offline at the
// current time, never earlier than its saved last call. It fails the test when
// the record does not exist, is retired, or the name is kept online by
// KeepNameInUse.
func (w *World) MarkSessionOffline(name string) {
	w.t.Helper()
	if err := w.markSessionOffline(name); err != nil {
		w.t.Fatalf("evals: %v", err)
	}
}

func (w *World) markSessionOffline(name string) error {
	w.mu.Lock()
	kept := w.keepInUse[name]
	w.mu.Unlock()
	if kept {
		return fmt.Errorf("MarkSessionOffline(%q): the name is kept online by KeepNameInUse", name)
	}
	db := w.h.DB()
	record, err := testkit.Resolve[session.Service](w.h).ByName(db, w.Name(name))
	if err != nil {
		return fmt.Errorf("MarkSessionOffline(%q): %w", name, err)
	}
	if !record.RetiredAt.IsZero() {
		return fmt.Errorf("MarkSessionOffline(%q): session %q was retired at %s", name, record.Name, offlineQuestionTime(record.RetiredAt))
	}
	at := time.Now().UTC()
	if record.LastCallAt.After(at) {
		at = record.LastCallAt.UTC()
	}
	result := db.Exec(`UPDATE sessions SET offline_since = ? WHERE id = ? AND retired_at IS NULL`, at, int64(record.ID))
	if result.Error != nil {
		return fmt.Errorf("MarkSessionOffline(%q): %w", name, result.Error)
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("MarkSessionOffline(%q): %d rows updated, want 1", name, result.RowsAffected)
	}
	return nil
}

// AskAboutSession raises, as the service, the question about the offline
// session of the base name and returns the pending item's ID; when the
// session already has an unresolved question, it returns that one. The
// question belongs to the session's default project, offers a hand-over to
// each candidate base name under its full name, in argument order, and always
// offers retirement without a hand-over. Its peers line reads unreachable for
// a session without a saved peers address and unknown for one with an
// address. It fails the test when the session is not marked offline or is
// retired, or when a candidate has no session record, is retired, is marked
// offline or has another default project.
func (w *World) AskAboutSession(name string, candidates ...string) int64 {
	w.t.Helper()
	id, err := w.askAboutSession(name, candidates)
	if err != nil {
		w.t.Fatalf("evals: %v", err)
	}
	return id
}

func (w *World) askAboutSession(name string, candidates []string) (int64, error) {
	sessions := testkit.Resolve[session.Service](w.h)
	ledgers := testkit.Resolve[ledger.Service](w.h)
	notices := testkit.Resolve[notify.Service](w.h)
	db := testkit.Resolve[speeddb.Database](w.h).DB()
	var (
		id    ledger.PendingID
		after func()
	)
	err := dbtx.Write(context.Background(), db, func(tx *gorm.DB) error {
		asked, err := sessions.ByName(tx, w.Name(name))
		if err != nil {
			return err
		}
		if asked.OfflineSince.IsZero() {
			return fmt.Errorf("session %q is not marked offline", asked.Name)
		}
		if !asked.RetiredAt.IsZero() {
			return fmt.Errorf("session %q was retired at %s", asked.Name, offlineQuestionTime(asked.RetiredAt))
		}
		offered := make([]session.Session, len(candidates))
		for i, candidate := range candidates {
			if offered[i], err = offlineQuestionCandidate(tx, sessions, asked, w.Name(candidate)); err != nil {
				return err
			}
		}
		facts, err := loadOfflineQuestionFacts(tx, ledgers, notices)
		if err != nil {
			return err
		}
		id, after, err = ledgers.RaiseSessionQuestion(tx, facts.question(asked, offered))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("AskAboutSession(%q): %w", name, err)
	}
	after()
	return int64(id), nil
}

func offlineQuestionCandidate(tx *gorm.DB, sessions session.Service, asked session.Session, name string) (session.Session, error) {
	c, err := sessions.ByName(tx, name)
	switch {
	case err != nil:
		return c, fmt.Errorf("candidate %q: %w", name, err)
	case !c.RetiredAt.IsZero():
		return c, fmt.Errorf("candidate %q was retired at %s", name, offlineQuestionTime(c.RetiredAt))
	case !c.OfflineSince.IsZero():
		return c, fmt.Errorf("candidate %q is marked offline", name)
	case c.Project != asked.Project:
		return c, fmt.Errorf("candidate %q has default project %d, want %d as %q", name, c.Project, asked.Project, asked.Name)
	}
	return c, nil
}

type offlineQuestionFacts struct {
	owned    map[session.SessionID][]ledger.Item
	assigned map[session.SessionID][]ledger.Item
	waits    map[session.SessionID]int
	waitedOn map[session.SessionID]int
	unread   map[session.SessionID]int
}

func loadOfflineQuestionFacts(tx *gorm.DB, ledgers ledger.Service, notices notify.Service) (offlineQuestionFacts, error) {
	f := offlineQuestionFacts{
		owned:    map[session.SessionID][]ledger.Item{},
		assigned: map[session.SessionID][]ledger.Item{},
		waits:    map[session.SessionID]int{},
		waitedOn: map[session.SessionID]int{},
		unread:   map[session.SessionID]int{},
	}
	notEnded := false
	items, err := ledgers.List(tx, ledger.Filter{Kinds: []ledger.Kind{ledger.KindTask, ledger.KindUnit}, Ended: &notEnded})
	if err != nil {
		return f, err
	}
	for _, item := range items {
		if item.Owner != 0 {
			f.owned[item.Owner] = append(f.owned[item.Owner], item)
		}
		if item.Kind == ledger.KindUnit && item.Assignee != 0 {
			f.assigned[item.Assignee] = append(f.assigned[item.Assignee], item)
		}
	}
	open := true
	waits, err := ledgers.Waits(tx, ledger.WaitFilter{Open: &open})
	if err != nil {
		return f, err
	}
	for _, wait := range waits {
		f.waits[wait.StartedBy]++
		f.waitedOn[wait.WaitedSession]++
	}
	states, err := notices.ReadStates(tx)
	if err != nil {
		return f, err
	}
	for _, state := range states {
		f.unread[state.Session] = state.Unread
	}
	return f, nil
}

func (f offlineQuestionFacts) question(asked session.Session, candidates []session.Session) ledger.SessionQuestion {
	var b strings.Builder
	lastCall := "unknown"
	if !asked.LastCallAt.IsZero() {
		lastCall = offlineQuestionTime(asked.LastCallAt)
	}
	fmt.Fprintf(&b, "- Last successful call: %s\n", lastCall)
	fmt.Fprintf(&b, "- Marked offline at: %s\n", offlineQuestionTime(asked.OfflineSince))
	fmt.Fprintf(&b, "- Open items it owns: %s\n", offlineQuestionItems(f.owned[asked.ID]))
	fmt.Fprintf(&b, "- Open units assigned to it: %s\n", offlineQuestionItems(f.assigned[asked.ID]))
	fmt.Fprintf(&b, "- Open waits it recorded: %d\n", f.waits[asked.ID])
	fmt.Fprintf(&b, "- Open waits for its answer: %d\n", f.waitedOn[asked.ID])
	fmt.Fprintf(&b, "- Unread notifications: %d\n", f.unread[asked.ID])
	peers := "unreachable: it has no saved peers address"
	if asked.PeersAddress != "" {
		peers = "unknown: peers is not enabled for the service"
	}
	fmt.Fprintf(&b, "- Peers address: %s\n\n", peers)
	b.WriteString("Sessions that can take over its work (same default project, not retired, not offline):")
	if len(candidates) == 0 {
		b.WriteString(" none")
	} else {
		b.WriteString("\n")
	}
	options := []string{offlineQuestionComeBack}
	for _, c := range candidates {
		fmt.Fprintf(&b, "\n- %s: owner of %d open items, assignee of %d open units", c.Name, len(f.owned[c.ID]), len(f.assigned[c.ID]))
		options = append(options, offlineQuestionHandOver+c.Name)
	}
	return ledger.SessionQuestion{
		Session: asked.ID,
		Project: asked.Project,
		Question: fmt.Sprintf("Session %s made no call to devflow and was marked offline at %s. "+
			"Will it come back? If not, should its work be handed over to another session, and to which one?",
			asked.Name, offlineQuestionTime(asked.OfflineSince)),
		Context: b.String(),
		Options: append(options, offlineQuestionRetire),
	}
}

func offlineQuestionItems(items []ledger.Item) string {
	if len(items) == 0 {
		return "0"
	}
	listed := make([]string, len(items))
	for i, item := range items {
		listed[i] = item.Title
		if item.Issue != 0 {
			listed[i] = fmt.Sprintf("#%d %s", item.Issue, item.Title)
		}
	}
	return fmt.Sprintf("%d (%s)", len(items), strings.Join(listed, "; "))
}

func offlineQuestionTime(t time.Time) string {
	return clock.Local(t).Format(time.RFC3339)
}
