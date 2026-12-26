package ledger

import (
	"log/slog"
	"sync"
	"time"

	"gorm.io/gorm"

	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/worker"
)

type service struct {
	db                  *gorm.DB
	clock               clock.Clock
	external            external.Service
	sessions            session.Service
	hostLoad            hostload.Sampler
	landing             *landing
	traces              *traceWorker
	changes             *changeWorker
	logger              *slog.Logger
	sizeCalculator      sizeCalculator
	changeCalculator    changeCalculator
	changeNotifications changeIdentifiedNotifier

	subscribeMu    sync.Mutex
	subscribers    map[int]chan struct{}
	nextSubscriber int
}

var (
	_ Service      = (*service)(nil)
	_ worker.Idler = (*service)(nil)
)

func newService(db *gorm.DB, ext external.Service, sessions session.Service, c clock.Clock) *service {
	if c == nil {
		c = clock.Real()
	}
	s := &service{
		db:          db,
		clock:       c,
		external:    ext,
		sessions:    sessions,
		logger:      speedlog.Default(),
		subscribers: make(map[int]chan struct{}),
	}
	if ext != nil {
		s.sizeCalculator = ext.ChangeSize
		if calc, ok := ext.(external.ChangeIdentityService); ok {
			s.changeCalculator = calc
		}
	}
	s.changeNotifications = ledgerChangeIdentifiedNotifier{}
	s.landing = newLanding(s)
	s.traces = newTraceWorker(s)
	s.changes = newChangeWorker(s)
	return s
}

func (s *service) Idle() bool {
	return s.landing.idle() && s.traces.idle() && s.changes.idle()
}

type newEvent struct {
	Item                       ItemID
	Event                      Event
	Commit, Base, Branch, Note string
	CommitAt                   time.Time
	Reason                     string
	OccurredAt                 time.Time
	Assignee                   session.SessionID
	Before                     EventID
	Commits                    []string
	Causes                     []Cause
}

type writer struct {
	s     *service
	tx    *gorm.DB
	at    time.Time
	by    session.SessionID
	state any
}
