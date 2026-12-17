package external

import (
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
)

// Refresh runs an observation round that starts reading after this call and
// returns once its results are written.
func (m *module) Refresh(ctx context.Context, id ProjectID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch m.currentSchedulerState() {
	case schedulerStarted:
		if m.schedulerContext().Err() != nil {
			return apperr.New(apperr.Stopping, "服务正在停止，不能立即观察")
		}
	case schedulerStopped:
		return apperr.New(apperr.Stopping, "服务正在停止，不能立即观察")
	default:
		return apperr.New(apperr.Internal, "观察调度还没有启动，不能立即观察")
	}
	if err := m.checkRefreshProject(ctx, id); err != nil {
		return err
	}
	wait := m.reserveRefresh(ctx, id)
	if wait == nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return apperr.New(apperr.Stopping, "服务正在停止，不能立即观察")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.schedulerContext().Done():
		if err := ctx.Err(); err != nil {
			return err
		}
		return apperr.New(apperr.Stopping, "服务正在停止，不能立即观察")
	case outcome := <-wait.outcome:
		return refreshOutcome(ctx, outcome)
	}
}

func (m *module) checkRefreshProject(ctx context.Context, id ProjectID) error {
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		_, getErr := m.Get(tx, id)
		return getErr
	})
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if code, ok := apperr.CodeOf(err); ok {
		switch code {
		case apperr.UnknownProject, apperr.Internal:
			return err
		}
	}
	return apperr.Wrap(apperr.Internal, err, "读取项目 %d 失败", id)
}

func refreshOutcome(ctx context.Context, outcome roundOutcome) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if outcome.Stopped {
		return apperr.New(apperr.Stopping, "服务正在停止，立即观察没有完成")
	}
	if outcome.Err != nil {
		if code, ok := apperr.CodeOf(outcome.Err); ok {
			switch code {
			case apperr.UnknownProject, apperr.Internal:
				return outcome.Err
			}
		}
		return apperr.Wrap(apperr.Internal, outcome.Err, "立即观察的结果写不进数据库：%v", outcome.Err)
	}
	if len(outcome.Failed) > 0 {
		return refreshSourceFailure(outcome.Failed)
	}
	return nil
}

func refreshSourceFailure(failed map[Source]string) error {
	parts := make([]string, 0, len(failed))
	for _, source := range roundSources {
		if detail, ok := failed[source]; ok {
			parts = append(parts, fmt.Sprintf("%s：%s", source, detail))
		}
	}
	return apperr.New(apperr.ExternalUnavailable, "立即观察失败：%s", strings.Join(parts, "；"))
}
