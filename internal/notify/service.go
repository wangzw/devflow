package notify

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/train"
	"github.com/wangzw/devflow/internal/worker"
)

type background interface {
	worker.Idler
	Start(ctx context.Context)
	Stop()
}

type module struct {
	clock            clock.Clock
	retention        time.Duration
	offlineAfter     time.Duration
	db               *gorm.DB
	external         external.Service
	session          session.Service
	ledger           ledger.Service
	changelogLog     changelog.Log
	changelogStarter changelog.Starter
	peers            peers.Service
	train            train.ManagerService
	wake             *wakeExecutor
	sessionQuestions *worker.Loop
	background       []background
	logger           *slog.Logger
	recorder         metrics.Recorder

	anomalyMu   sync.RWMutex
	anomalyImpl AnomalyStates

	sessionStatesMu sync.Mutex
	sessionStates   map[session.SessionID]*sessionSubscriptionState

	subscriptionWakeTimers           *subscriptionWakeTimers
	subscriptionWakeBackfill         func(session.SessionID)
	subscriptionWakeBackfillDeferred func(session.SessionID)

	wakeStateOnce sync.Once
	wakeStateVal  *wakeState
}

type storedNotice struct {
	Number    int64
	ProjectID external.ProjectID
	ItemID    ledger.ItemID
	Event     string
	At        time.Time
	Text      string
	Data      string
	CreatedAt time.Time
}

type storedMetadata struct {
	Train      *storedTrainMetadata `json:"train,omitempty"`
	Delayed    bool                 `json:"delayed,omitempty"`
	HandedOver *storedHandedOver    `json:"handed_over,omitempty"`
	// Snapshot, when set, is stored as the project name and item instead of
	// looking them up again.
	Snapshot *storedSnapshot `json:"-"`
}

type storedHandedOver struct {
	Session session.SessionID `json:"session"`
	Number  int64             `json:"number"`
}

type storedSnapshot struct {
	Project string
	Item    *storedItem
}

type storedTrainMetadata struct {
	Target    string `json:"target"`
	EventID   int64  `json:"event_id"`
	SegmentID int64  `json:"segment_id,omitempty"`
}

type storedData struct {
	Project    string               `json:"project,omitempty"`
	Item       *storedItem          `json:"item,omitempty"`
	Anomalies  []int64              `json:"anomalies,omitempty"`
	Train      *storedTrainMetadata `json:"train,omitempty"`
	Delayed    bool                 `json:"delayed,omitempty"`
	HandedOver *storedHandedOver    `json:"handed_over,omitempty"`
}

type storedItem struct {
	Kind   ledger.Kind `json:"kind"`
	Title  string      `json:"title"`
	Issue  string      `json:"issue,omitempty"`
	Status string      `json:"status"`
}

func (m *module) Start(ctx context.Context) {
	logger := m.logger
	if logger == nil {
		logger = slog.Default()
	}
	ctx = log.WithLogger(ctx, logger)
	for _, b := range m.background {
		b.Start(ctx)
	}
	if m.subscriptionWakeTimers != nil {
		m.subscriptionWakeTimers.Start(ctx)
	}
}

func (m *module) Stop() {
	if m.subscriptionWakeTimers != nil {
		m.subscriptionWakeTimers.Stop()
	}
	for i := len(m.background) - 1; i >= 0; i-- {
		m.background[i].Stop()
	}
}

func (m *module) Idle() bool {
	for _, b := range m.background {
		if !b.Idle() {
			return false
		}
	}
	if m.subscriptionWakeTimers != nil && !m.subscriptionWakeTimers.Idle() {
		return false
	}
	return true
}
