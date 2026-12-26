package reconcile

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/train"
	"github.com/wangzw/devflow/internal/worker"
)

var (
	_ Service      = (*service)(nil)
	_ worker.Idler = (*service)(nil)
)

type service struct {
	db                *gorm.DB
	clock             clock.Clock
	rules             string
	rulesFile         *rulesFile
	interval          time.Duration
	grace             time.Duration
	hostLoad          hostload.Sampler
	external          external.Service
	ledger            ledger.Service
	notifier          notify.Service
	sessions          session.Service
	targetUnavailable train.TargetUnavailableReader

	checkMu sync.Mutex

	rulesMu     sync.RWMutex
	activeRules *rules.Rules

	mu            sync.Mutex
	startCalled   bool
	started       bool
	stopped       bool
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	logger        *slog.Logger
	beatLoop      *worker.Loop
	scheduledLoop *worker.Loop

	contentWindowMu sync.Mutex
	contentWindow   contentWindowEntry

	immMu             sync.Mutex
	immSeq            int64
	immReadFailed     bool
	immFailedSeq      int64
	immFailedSeqKnown bool
	immNextReadAt     time.Time
	immTasks          map[ledger.ItemID]*immediateTask
}

func newService(db *gorm.DB, ext external.Service, led ledger.Service, sessions session.Service, o Options) *service {
	s := &service{
		db:       db,
		clock:    o.Clock,
		rules:    o.Rules,
		interval: o.Interval,
		grace:    o.Grace,
		hostLoad: o.HostLoad,
		external: ext,
		ledger:   led,
		sessions: sessions,
		logger:   slog.Default().With("module", ModuleName),
		immTasks: make(map[ledger.ItemID]*immediateTask),
	}
	s.rulesFile = newRulesFile(o.Rules)
	s.rulesFile.onValid = s.setActiveRules
	return s
}

func (s *service) setActiveRules(r *rules.Rules) {
	s.rulesMu.Lock()
	s.activeRules = r
	s.rulesMu.Unlock()
}

func (s *service) activeRulesSnapshot() *rules.Rules {
	s.rulesMu.RLock()
	defer s.rulesMu.RUnlock()
	return s.activeRules
}

func (s *service) recipients(tx *gorm.DB, project external.ProjectID, item ledger.ItemID, tell []rules.Role) ([]session.SessionID, error) {
	seen := make(map[session.SessionID]struct{})
	add := func(id session.SessionID) {
		if id != 0 {
			seen[id] = struct{}{}
		}
	}

	if item != 0 {
		it, err := s.ledger.Get(tx, item)
		if err != nil {
			return nil, err
		}
		for _, role := range tell {
			switch role {
			case rules.RoleOwner:
				add(it.Owner)
			case rules.RoleAssignee:
				if it.Assignee != 0 {
					add(it.Assignee)
				} else {
					// Item-scoped only: an item without an assignee is handled by its owner.
					add(it.Owner)
				}
			}
		}
	} else {
		for _, role := range tell {
			if role != rules.RoleOwner {
				continue
			}
			owners, err := s.ledger.Owners(tx, project)
			if err != nil {
				return nil, err
			}
			for _, id := range owners {
				add(id)
			}
			break
		}
	}

	out := make([]session.SessionID, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	slices.Sort(out)
	return out, nil
}

func (s *service) recipientsForRow(tx *gorm.DB, row anomalyRow, tell []rules.Role, events map[ledger.ItemID][]ledger.EventRecord, waits map[external.ProjectID][]ledger.Wait) ([]session.SessionID, error) {
	recips, err := s.rowRecipients(tx, row, tell, events, waits)
	if err != nil {
		return nil, err
	}
	return s.currentRecipients(tx, recips)
}

func (s *service) currentRecipients(tx *gorm.DB, ids []session.SessionID) ([]session.SessionID, error) {
	if len(ids) == 0 {
		return ids, nil
	}
	current, err := s.sessions.CurrentOf(tx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]session.SessionID, 0, len(ids))
	for _, id := range ids {
		if to, ok := current[id]; ok {
			id = to
		}
		if id != 0 && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (s *service) rowRecipients(tx *gorm.DB, row anomalyRow, tell []rules.Role, events map[ledger.ItemID][]ledger.EventRecord, waits map[external.ProjectID][]ledger.Wait) ([]session.SessionID, error) {
	if row.Kind == KindLongDependencyChain {
		return s.dependencyChainRecipients(tx, row)
	}
	recips, err := s.recipients(tx, row.ProjectID, row.itemID(), tell)
	if err != nil {
		return nil, err
	}
	switch {
	case row.Kind == KindContentIncorrect:
		author, err := s.contentEventAuthor(tx, row.itemID(), row.Key, events)
		if err != nil {
			return nil, err
		}
		return mergeRecipients(recips, author), nil
	case isWaitKind(row.Kind):
		extras, err := s.waitRowRecipients(tx, row, waits)
		if err != nil {
			return nil, err
		}
		return mergeRecipients(recips, extras...), nil
	default:
		return recips, nil
	}
}

func (s *service) dependencyChainRecipients(tx *gorm.DB, row anomalyRow) ([]session.SessionID, error) {
	if row.Basis == "" {
		return []session.SessionID{}, nil
	}
	stored, err := decodeBasis(row.Basis)
	if err != nil {
		return nil, err
	}
	ids := dependencyChainUnitIDs(stored.Basis)
	seen := make(map[session.SessionID]struct{}, len(ids))
	for _, id := range ids {
		it, err := s.ledger.Get(tx, id)
		if err != nil {
			if code, ok := apperr.CodeOf(err); ok && code == apperr.NotFound {
				continue
			}
			return nil, err
		}
		if it.Project != 0 && it.Project != row.ProjectID {
			continue
		}
		if it.Owner != 0 {
			seen[it.Owner] = struct{}{}
		}
	}
	out := make([]session.SessionID, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	slices.Sort(out)
	return out, nil
}

func dependencyChainUnitIDs(basis string) []ledger.ItemID {
	seen := make(map[ledger.ItemID]bool)
	var ids []ledger.ItemID
	for _, entry := range strings.Split(basis, ";") {
		parts := strings.Split(entry, ":")
		if len(parts) < 2 || parts[0] != "unit" {
			continue
		}
		value, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || value <= 0 {
			continue
		}
		id := ledger.ItemID(value)
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (s *service) waitRowRecipients(tx *gorm.DB, row anomalyRow, waits map[external.ProjectID][]ledger.Wait) ([]session.SessionID, error) {
	id, ok := waitIDFromKey(row.Key)
	if !ok {
		return nil, nil
	}
	wait, found, err := s.waitByID(tx, row.ProjectID, id, waits)
	if err != nil || !found {
		return nil, err
	}
	out := []session.SessionID{wait.StartedBy}
	if row.Kind == KindWaitOverdue && wait.Kind == ledger.WaitAnswer {
		out = append(out, wait.WaitedSession)
	}
	return out, nil
}

func (s *service) waitByID(tx *gorm.DB, project external.ProjectID, id ledger.WaitID, waits map[external.ProjectID][]ledger.Wait) (ledger.Wait, bool, error) {
	list, cached := waits[project]
	if !cached {
		var err error
		list, err = s.ledger.Waits(tx, ledger.WaitFilter{Project: project})
		if err != nil {
			return ledger.Wait{}, false, err
		}
		if waits != nil {
			waits[project] = list
		}
	}
	for _, wait := range list {
		if wait.ID == id {
			return wait, true, nil
		}
	}
	return ledger.Wait{}, false, nil
}

func mergeRecipients(recips []session.SessionID, extra ...session.SessionID) []session.SessionID {
	out := make([]session.SessionID, 0, len(recips)+len(extra))
	out = append(out, recips...)
	for _, id := range extra {
		if id == 0 || slices.Contains(out, id) {
			continue
		}
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func (s *service) contentEventAuthor(tx *gorm.DB, item ledger.ItemID, key string, events map[ledger.ItemID][]ledger.EventRecord) (session.SessionID, error) {
	if item == 0 {
		return 0, nil
	}
	eventID, ok := contentEventID(key)
	if !ok {
		return 0, nil
	}
	list, cached := events[item]
	if !cached {
		var err error
		list, err = s.ledger.Events(tx, item)
		if err != nil {
			return 0, err
		}
		if events != nil {
			events[item] = list
		}
	}
	for _, event := range list {
		if event.ID == eventID {
			return event.By, nil
		}
	}
	return 0, nil
}

func contentEventID(key string) (ledger.EventID, bool) {
	raw, ok := strings.CutPrefix(key, "event/")
	if !ok || raw == "" {
		return 0, false
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return 0, false
	}
	return ledger.EventID(value), true
}
