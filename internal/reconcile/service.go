package reconcile

import (
	"context"
	"log/slog"
	"slices"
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
	return &service{
		db:        db,
		clock:     o.Clock,
		rules:     o.Rules,
		rulesFile: newRulesFile(o.Rules),
		interval:  o.Interval,
		grace:     o.Grace,
		external:  ext,
		ledger:    led,
		logger:    slog.Default().With("module", ModuleName),
		immTasks:  make(map[ledger.ItemID]*immediateTask),
	}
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
