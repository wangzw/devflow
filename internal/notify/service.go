package notify

import (
	"context"
	"log/slog"
	"time"

	"github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/worker"
)

type background interface {
	worker.Idler
	Start(ctx context.Context)
	Stop()
}

type module struct {
	clock       clock.Clock
	retention   time.Duration
	db          *gorm.DB
	external    external.Service
	session     session.Service
	ledger      ledger.Service
	background  []background
	wakeWaiters func()
	logger      *slog.Logger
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

type storedData struct {
	Project   string      `json:"project,omitempty"`
	Item      *storedItem `json:"item,omitempty"`
	Anomalies []int64     `json:"anomalies,omitempty"`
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
}

func (m *module) Stop() {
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
	return true
}

func (m *module) Watching(session.SessionID) bool {
	return false
}

func (m *module) Publish(*gorm.DB, Notice) (int64, error) {
	return 0, apperr.New(apperr.Internal, "通知的保存还没有实现")
}
