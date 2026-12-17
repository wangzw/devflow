package ledger

import (
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/worker"
)

type service struct {
	db       *gorm.DB
	clock    clock.Clock
	external external.Service
	sessions session.Service
	landing  *landing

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
		subscribers: make(map[int]chan struct{}),
	}
	s.landing = newLanding(s)
	return s
}

func (s *service) Idle() bool {
	return s.landing.idle()
}

func notImplemented(method string) error {
	return apperr.New(apperr.Internal, "%s 还没有实现", method)
}

type newEvent struct {
	Item                       ItemID
	Event                      Event
	Commit, Base, Branch, Note string
	Assignee                   session.SessionID
	Before                     EventID
	Commits                    []string
}

type writer struct {
	s     *service
	tx    *gorm.DB
	at    time.Time
	by    session.SessionID
	state any
}
