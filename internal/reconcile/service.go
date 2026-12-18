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

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/worker"
)

var (
	_ Service      = (*service)(nil)
	_ worker.Idler = (*service)(nil)
)

type service struct {
	db        *gorm.DB
	clock     clock.Clock
	rules     string
	rulesFile *rulesFile
	interval  time.Duration
	grace     time.Duration
	external  external.Service
	ledger    ledger.Service
	notifier  notify.Service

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

	immMu             sync.Mutex
	immSeq            int64
	immReadFailed     bool
	immFailedSeq      int64
	immFailedSeqKnown bool
	immNextReadAt     time.Time
	immTasks          map[ledger.ItemID]*immediateTask
}

func newService(db *gorm.DB, ext external.Service, led ledger.Service, o Options) *service {
	s := &service{
		db:       db,
		clock:    o.Clock,
		rules:    o.Rules,
		interval: o.Interval,
		grace:    o.Grace,
		external: ext,
		ledger:   led,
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
				add(it.Assignee)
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

func (s *service) recipientsForRow(tx *gorm.DB, row anomalyRow, tell []rules.Role, events map[ledger.ItemID][]ledger.EventRecord) ([]session.SessionID, error) {
	recips, err := s.recipients(tx, row.ProjectID, row.itemID(), tell)
	if err != nil {
		return nil, err
	}
	if row.Kind != KindContentIncorrect {
		return recips, nil
	}
	author, err := s.contentEventAuthor(tx, row.itemID(), row.Key, events)
	if err != nil {
		return nil, err
	}
	if author == 0 {
		return recips, nil
	}
	if !slices.Contains(recips, author) {
		recips = append(recips, author)
		slices.Sort(recips)
	}
	return recips, nil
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
