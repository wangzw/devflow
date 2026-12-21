package observe

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/train"
)

const reportSinceAllowed = "RFC3339 timestamp within the last 30 days and not in the future"

type reportService struct {
	train  trainReader
	logger *slog.Logger
	now    func() time.Time
	window time.Duration
}

func newReportService(train trainReader, logger *slog.Logger, now func() time.Time, window time.Duration) *reportService {
	if now == nil {
		now = time.Now
	}
	return &reportService{
		train:  train,
		logger: logger,
		now:    now,
		window: window,
	}
}

func (s *reportService) currentTime() time.Time {
	if s == nil {
		return time.Now().UTC()
	}
	return currentObserveTime(s.now)
}

func (s *reportService) handleReport(ctx context.Context, in ReportRequest, _ *speedhttp.Meta) (speedhttp.Reply, error) {
	if err := negotiateObserveAccept(in.Accept); err != nil {
		return nil, err
	}
	if err := validateObserveProject(in.Project); err != nil {
		return nil, err
	}
	if s == nil || s.train == nil {
		return nil, errInternal(errors.New("observe: train reader is unavailable"))
	}
	now := s.currentTime()
	since, sinceErr := s.resolveSince(in.Since, now)
	if sinceErr != nil {
		return nil, sinceErr
	}
	targets, targetErr := s.reportTargets(ctx, in.Project, in.Target)
	if targetErr != nil {
		return nil, targetErr
	}
	view := emptyReportView(since, now)
	if len(targets) == 0 {
		return speedhttp.JSONReply(http.StatusOK, view), nil
	}
	singleTarget := in.Target != ""
	haveBounds := false
	for _, target := range targets {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, mapReaderError(ctx, ctxErr, mapReadError)
		}
		report, err := s.train.Report(ctx, in.Project, train.ReportRequest{
			Target: target,
			Since:  since.Format(time.RFC3339Nano),
		})
		if err != nil {
			if singleTarget {
				s.logReadFailed("observe.report", in.Project, target, err)
				return nil, mapReaderError(ctx, err, mapReadError)
			}
			cause := causeText(err)
			s.warnTargetFailed(target, cause)
			view.Errors = append(view.Errors, ReportError{Target: target, Cause: cause})
			continue
		}
		if !haveBounds {
			view.From = report.From
			view.To = report.To
			haveBounds = true
		} else {
			if report.From.Before(view.From) {
				view.From = report.From
			}
			if report.To.After(view.To) {
				view.To = report.To
			}
		}
		view.Targets = append(view.Targets, projectTargetReport(target, report))
	}
	if len(view.Targets) == 0 {
		return nil, errExternalUnavailable("report failed for all targets")
	}
	view.Total = computeReportTotals(view.Targets)
	return speedhttp.JSONReply(http.StatusOK, view), nil
}

func (s *reportService) resolveSince(raw string, now time.Time) (time.Time, *apperr.Error) {
	if raw == "" {
		var window time.Duration
		if s != nil {
			window = s.window
		}
		return now.Add(-window), nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, errInvalidArgument("since must be a %s", reportSinceAllowed)
	}
	if parsed.Before(now.Add(-reportMaxSinceAge)) || parsed.After(now) {
		return time.Time{}, errInvalidArgument("since is outside the allowed window: since must be a %s", reportSinceAllowed)
	}
	return parsed, nil
}

func (s *reportService) reportTargets(ctx context.Context, project, target string) ([]string, *apperr.Error) {
	if s == nil || s.train == nil {
		return nil, errInternal(errors.New("observe: train reader is unavailable"))
	}
	cfg, err := s.train.Config(ctx, project)
	if err != nil {
		s.logReadFailed("observe.report", project, target, err)
		return nil, mapReaderError(ctx, err, mapResolveError)
	}
	if target != "" {
		if targetErr := validateReportTargetFormat(target); targetErr != nil {
			return nil, targetErr
		}
		if targetErr := validateReportTarget(cfg, target); targetErr != nil {
			return nil, targetErr
		}
		return []string{target}, nil
	}
	targets := make([]string, 0, len(cfg.Targets))
	for _, registered := range cfg.Targets {
		targets = append(targets, registered.Name)
	}
	slices.Sort(targets)
	return targets, nil
}

func validateReportTargetFormat(target string) *apperr.Error {
	if target == "" || strings.TrimSpace(target) != target || strings.ContainsAny(target, " \t\r\n") {
		return errInvalidArgument("target must be a non-empty branch name without whitespace")
	}
	return nil
}

func (s *reportService) logReadFailed(operation, project, target string, err error) {
	if s == nil {
		return
	}
	logObserveReadFailed(s.logger, operation, project, target, err)
}

func (s *reportService) warnTargetFailed(target, cause string) {
	if s == nil || s.logger == nil {
		return
	}
	s.logger.Warn("observe.report_target_failed",
		"target", causeText(errors.New(target)),
		"cause", causeText(errors.New(cause)),
	)
}

func emptyReportView(from, to time.Time) ReportView {
	return ReportView{
		Schema:  observeReportSchema,
		From:    from,
		To:      to,
		Targets: []TargetReport{},
		Total: ReportTotals{
			VoidedByReason: map[string]int{},
		},
		Errors: []ReportError{},
	}
}

func projectTargetReport(target string, report train.ReportResponse) TargetReport {
	landed := make([]reportLanded, 0, len(report.Landed))
	for _, item := range report.Landed {
		landed = append(landed, reportLanded{
			SegmentID:       item.SegmentID,
			Tag:             item.Tag,
			Base:            item.Base,
			Head:            item.Head,
			LandedAt:        item.LandedAt,
			DurationSeconds: item.DurationSeconds,
		})
	}
	voided := make([]reportVoided, 0, len(report.Voided))
	for _, item := range report.Voided {
		voided = append(voided, reportVoided{
			SegmentID:    item.SegmentID,
			Tag:          item.Tag,
			Reason:       item.Reason,
			ReasonDetail: item.ReasonDetail,
			VoidedAt:     item.VoidedAt,
		})
	}
	breakages := make([]reportBreakage, 0, len(report.Breakages))
	for _, item := range report.Breakages {
		breakage := reportBreakage{
			Since:   item.Since,
			Failing: reportRawJSON(item.Failing),
		}
		if item.ClosedAt != nil {
			closed := *item.ClosedAt
			breakage.ClosedAt = &closed
		}
		breakages = append(breakages, breakage)
	}
	var firstPass *float64
	if report.Rates.FirstPassDenominator > 0 {
		value := 0.0
		if report.Rates.FirstPass != nil {
			value = *report.Rates.FirstPass
		}
		firstPass = &value
	}
	return TargetReport{
		Target: target,
		Landed: landed,
		Voided: voided,
		Checks: reportChecks{
			Runs:             report.Checks.Runs,
			Passed:           report.Checks.Passed,
			Failed:           report.Checks.Failed,
			MedianRunSeconds: report.Checks.MedianRunSeconds,
		},
		Rates: reportRates{
			FirstPass:               firstPass,
			FirstPassNumerator:      int(report.Rates.FirstPassNumerator),
			FirstPassDenominator:    int(report.Rates.FirstPassDenominator),
			MedianTimeToLandSeconds: report.Rates.MedianTimeToLandSeconds,
		},
		Breakages:     breakages,
		Retries:       report.Retries,
		UrgentInserts: report.UrgentInserts,
		Performance:   reportRawJSON(report.Performance),
		HasMore:       reportRawJSON(report.HasMore),
	}
}

func reportRawJSON(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) == 0 {
		return nil
	}
	return cloneRaw(encoded)
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	cloned := make(json.RawMessage, len(raw))
	copy(cloned, raw)
	return cloned
}

func computeReportTotals(targets []TargetReport) ReportTotals {
	totals := ReportTotals{
		VoidedByReason: map[string]int{},
	}
	var durations []int64
	for _, target := range targets {
		totals.Landed += len(target.Landed)
		for _, landed := range target.Landed {
			durations = append(durations, landed.DurationSeconds)
		}
		for _, voided := range target.Voided {
			totals.VoidedByReason[voided.Reason]++
		}
		totals.CheckRuns += target.Checks.Runs
		totals.CheckPassed += target.Checks.Passed
		totals.CheckFailed += target.Checks.Failed
		totals.FirstPassNumerator += target.Rates.FirstPassNumerator
		totals.FirstPassDenominator += target.Rates.FirstPassDenominator
		for _, breakage := range target.Breakages {
			if breakage.ClosedAt == nil {
				totals.OpenBreakages++
				continue
			}
			if elapsed := breakage.ClosedAt.Sub(breakage.Since); elapsed > 0 {
				totals.BreakageSeconds += int64(elapsed / time.Second)
			}
		}
		totals.Retries += target.Retries
		totals.UrgentInserts += target.UrgentInserts
	}
	if totals.FirstPassDenominator > 0 {
		ratio := float64(totals.FirstPassNumerator) / float64(totals.FirstPassDenominator)
		totals.FirstPass = &ratio
	}
	totals.MedianTimeToLandSeconds = reportMedianSeconds(durations)
	return totals
}

func reportMedianSeconds(values []int64) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	sum := sorted[middle-1] + sorted[middle]
	if sum < 0 && sum%2 != 0 {
		return sum/2 - 1
	}
	return sum / 2
}
