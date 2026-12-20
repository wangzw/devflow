package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

const (
	defaultLandingPushTimeout     = 30 * time.Second
	defaultLandingJudgmentTimeout = 15 * time.Second
	defaultLandingUnknownWait     = 45 * time.Second
	defaultSubmitTimeout          = 60 * time.Second
)

var errSyncDeadline = errors.New("train: sync deadline has passed")

type syncDeadlineKey struct{}

func withSyncDeadline(ctx context.Context, deadline time.Time) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, syncDeadlineKey{}, deadline)
}

func tickDeadlineFromContext(ctx context.Context) (time.Time, bool) {
	if ctx == nil {
		return time.Time{}, false
	}
	deadline, ok := ctx.Value(syncDeadlineKey{}).(time.Time)
	if !ok || deadline.IsZero() {
		return time.Time{}, false
	}
	return deadline, true
}

func cancelPreviousOpenHead(target targetRow, open []segmentRow, id int64) (string, bool) {
	var previous segmentRow
	hasPrevious := false
	found := false
	for _, segment := range open {
		if segment.ID == id {
			found = true
			continue
		}
		if segment.ID < id && (!hasPrevious || segment.ID > previous.ID) {
			previous = segment
			hasPrevious = true
		}
	}
	if !found {
		return "", false
	}
	if hasPrevious {
		return previous.Head, true
	}
	if target.LastLandedHead != "" {
		return target.LastLandedHead, true
	}
	if target.TargetHead != "" {
		return target.TargetHead, true
	}
	return "", true
}

func floorReportDurationSeconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return int64(d / time.Second)
}

func uniqueNonEmptyStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func (s *Service) runVoidHooks(ctx context.Context, target string, outcome voidOutcome) error {
	if s == nil {
		return nil
	}
	var errs []error
	record := func(hook, label string, err error) {
		if err == nil {
			return
		}
		wrapped := fmt.Errorf("train: %s hook: %w", label, err)
		errs = append(errs, wrapped)
		if s.logger != nil {
			s.logger.Error("train post-commit hook failed", "hook", hook, "target", target, "error", wrapped)
		}
	}
	if s.voidSegmentHook != nil && len(outcome.VoidedSegments) > 0 {
		record("segments_voided", "segments voided", s.voidSegmentHook.SegmentsVoided(ctx, target, append([]int64(nil), outcome.VoidedSegments...)))
	}
	if s.pendingActionHook != nil && len(outcome.ActionIDs) > 0 {
		record("pending_actions", "pending actions", s.pendingActionHook.PendingActions(ctx, target, append([]int64(nil), outcome.ActionIDs...)))
	}
	return errors.Join(errs...)
}

func enqueueActionIntent(ctx context.Context, s *Service, act actionRuntime, tx *gorm.DB, repo string, intent actionIntent, created time.Time) (int64, error) {
	if act != nil {
		return act.enqueueAction(ctx, tx, repo, intent, created)
	}
	if s == nil || s.store == nil {
		return 0, errors.New("train: store is not configured")
	}
	raw, err := json.Marshal(intent)
	if err != nil {
		return 0, fmt.Errorf("encode %s intent: %w", intent.Kind, err)
	}
	return s.store.insertAction(tx, actionRow{
		Repo:    repo,
		Target:  intent.Target,
		Kind:    intent.Kind,
		Intent:  string(raw),
		Status:  string(actionPending),
		Created: utcTime(created),
	})
}
