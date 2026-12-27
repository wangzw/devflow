package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

const (
	redesignAuditNow       = "2026-12-20T12:00:00Z"
	redesignAuditAbs1130   = "2026-12-20 11:30:00 UTC+00:00"
	redesignAuditAbs1140   = "2026-12-20 11:40:00 UTC+00:00"
	redesignAuditAbs1145   = "2026-12-20 11:45:00 UTC+00:00"
	redesignAuditAbs1150   = "2026-12-20 11:50:00 UTC+00:00"
	redesignAuditAbs1155   = "2026-12-20 11:55:00 UTC+00:00"
	redesignAuditAbs1120   = "2026-12-20 11:20:00 UTC+00:00"
	redesignAuditLongIssue = "example/very-long-repository-name#9"
)

func redesignAuditDecisionEntry(
	id int,
	project, category, source, question string,
	options []any,
	choice, reason, undo, by, at string,
	correctedAt any,
	item any,
) map[string]any {
	if options == nil {
		options = []any{}
	}
	return map[string]any{
		"project":             project,
		"id":                  id,
		"category":            category,
		"source":              source,
		"question":            question,
		"options":             options,
		"choice":              choice,
		"reason":              reason,
		"undo":                undo,
		"by":                  by,
		"at":                  at,
		"corrected_at":        correctedAt,
		"item":                item,
		"dismiss_anomaly_ids": []any{},
	}
}

func redesignAuditAnomalyEntry(
	id int,
	project, kind, text, since string,
	recipients []any,
	item any,
) map[string]any {
	if recipients == nil {
		recipients = []any{}
	}
	return map[string]any{
		"id":         id,
		"project":    project,
		"kind":       kind,
		"text":       text,
		"since":      since,
		"recipients": recipients,
		"item":       item,
	}
}

func redesignAuditRaw(decisions, anomalies []any) map[string]any {
	return map[string]any{
		"now":       redesignAuditNow,
		"projects":  []any{"example/app", "example/web"},
		"waiting":   []any{},
		"anomalies": anomalies,
		"stats":     []any{},
		"finished":  []any{},
		"decisions": decisions,
		"sessions":  []any{},
		"active": map[string]any{
			"tasks": []any{},
			"units": []any{},
		},
	}
}

func redesignAuditMainFixture() map[string]any {
	longChoice := strings.Repeat("abcdefghij", 25)
	decisions := []any{
		redesignAuditDecisionEntry(
			2, "example/app", "user", "user",
			"Which chart library should we use?",
			[]any{"Inline SVG", "Canvas"},
			"Inline SVG", "No new dependency", "Revert the chart commit",
			"architect-a", "2026-12-20T11:40:00Z", nil,
			map[string]any{"issue": "example/app#57", "title": "Add CSV export"},
		),
		redesignAuditDecisionEntry(
			1, "example/app", "user", "user",
			"Should we ship the audit view?",
			[]any{}, "", "", "",
			"architect-a", "2026-12-20T11:50:00Z", "2026-12-20T11:55:00Z", nil,
		),
		redesignAuditDecisionEntry(
			3, "example/web", "agent", "session",
			"Use a single ledger transaction?",
			[]any{}, "Yes", "", "",
			"engineer-1", "2026-12-20T11:30:00Z", nil,
			map[string]any{"issue": redesignAuditLongIssue, "title": "Long issue title"},
		),
		redesignAuditDecisionEntry(
			4, "example/app", "agent", "agent",
			"", []any{"A"}, longChoice, "because", "undo it",
			"", "2026-12-20T11:20:00Z", nil, nil,
		),
		redesignAuditDecisionEntry(
			5, "example/app", "anomaly_dismissal", "session",
			"Dismiss outlier commits",
			[]any{}, "Dismiss", "known upstream", "",
			"architect-a", "2026-12-20T11:45:00Z", nil, nil,
		),
	}
	anomalies := []any{
		redesignAuditAnomalyEntry(
			901, "example/app", "issue-unrecorded",
			"Issue #57 is not recorded", "2026-12-20T11:00:00Z",
			[]any{"architect-a"},
			map[string]any{"issue": "example/app#57", "title": "Add CSV export"},
		),
		redesignAuditAnomalyEntry(
			902, "example/web", "external-unreadable",
			"External system unreadable", "2026-12-20T10:00:00Z",
			[]any{}, nil,
		),
	}
	return redesignAuditRaw(decisions, anomalies)
}

func redesignAuditLongChoiceExpected() string {
	return strings.Repeat("abcdefghij", 25)
}

func redesignAuditDismissalEntry(id int, at, reason string, anomalyIDs []any, correctedAt any) map[string]any {
	if anomalyIDs == nil {
		anomalyIDs = []any{}
	}
	entry := redesignAuditDecisionEntry(
		id, "example/app", "anomaly_dismissal", "session",
		fmt.Sprintf("Dismiss anomaly %d", id),
		[]any{}, "Dismiss", reason, "", "architect-a", at, correctedAt, nil,
	)
	entry["dismiss_anomaly_ids"] = anomalyIDs
	return entry
}

func redesignAuditDismissalFixture() map[string]any {
	decisions := []any{
		redesignAuditDismissalEntry(12, "2026-12-20T11:55:00Z", "", []any{}, nil),
		redesignAuditDismissalEntry(11, "2026-12-20T11:55:00Z", "", []any{}, nil),
		redesignAuditDismissalEntry(10, "2026-12-20T11:50:00Z", "known upstream", []any{41, 42}, "2026-12-20T11:55:00Z"),
		redesignAuditDismissalEntry(30, "2026-12-20T11:50:00Z", "known upstream", []any{42, 43}, nil),
		redesignAuditDismissalEntry(15, "2026-12-20T11:50:00Z", "rule mismatch", []any{50}, nil),
		redesignAuditDismissalEntry(5, "2026-12-20T11:50:00Z", "rule mismatch", []any{50, 51}, nil),
		redesignAuditDismissalEntry(7, "2026-12-20T11:50:00Z", "single at same time", []any{70}, nil),
		redesignAuditDismissalEntry(40, "2026-12-20T11:45:00Z", "single reason", []any{60}, nil),
		redesignAuditDismissalEntry(18, "2026-12-20T11:40:00Z", "known upstream", []any{80}, nil),
		redesignAuditDismissalEntry(19, "2026-12-20T11:40:00Z", "known upstream", []any{80}, nil),
	}
	for i := 0; i < 20; i++ {
		decisions = append(decisions, redesignAuditDismissalEntry(
			100+i, "2026-12-20T11:30:00Z", "bulk dismiss", []any{1000 + i}, nil,
		))
	}
	return redesignAuditRaw(decisions, []any{})
}

func redesignAuditDismissalPaginationFixture() (map[string]any, []string) {
	base := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	decisions := []any{}
	keys := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		at := base.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)
		if i%2 == 0 {
			reason := fmt.Sprintf("batch reason %02d", i)
			decisions = append(decisions,
				redesignAuditDismissalEntry(1000+i*2+1, at, reason, []any{}, nil),
				redesignAuditDismissalEntry(1000+i*2+2, at, reason, []any{}, nil),
			)
			keys = append(keys, fmt.Sprintf("dismissal:%s|%s", at, reason))
		} else {
			reason := fmt.Sprintf("single reason %02d", i)
			id := 500 + i
			decisions = append(decisions, redesignAuditDismissalEntry(id, at, reason, []any{}, nil))
			keys = append(keys, fmt.Sprintf("dismissal:%s|%s", at, reason))
		}
	}
	return redesignAuditRaw(decisions, []any{}), keys
}

func redesignAuditDismissalBoundaryFixture() map[string]any {
	nullIDs := redesignAuditDismissalEntry(60, "2026-12-20T11:51:00Z", "same reason", nil, nil)
	nullIDs["dismiss_anomaly_ids"] = nil
	decisions := []any{
		redesignAuditDismissalEntry(50, "2026-12-20T11:51:00Z", "same reason", []any{300, 301}, nil),
		nullIDs,
		redesignAuditDismissalEntry(40, "2026-12-20T11:50:00Z", "Same reason", []any{400}, nil),
		redesignAuditDismissalEntry(10, "2026-12-20T03:50:00-08:00", "same reason", []any{100, nil, ""}, nil),
		redesignAuditDismissalEntry(11, "2026-12-20T03:50:00-08:00", "same reason", []any{101, 100}, nil),
		redesignAuditDismissalEntry(20, "2026-12-20T11:50:00Z", "same reason", []any{200}, nil),
		redesignAuditDismissalEntry(21, "2026-12-20T11:50:00Z", "same reason", []any{201}, nil),
		redesignAuditDismissalEntry(30, "2026-12-20T11:50:00Z", "same reason ", []any{300}, nil),
	}
	return redesignAuditRaw(decisions, []any{})
}

func redesignAuditLargeBatchReason() string {
	return strings.Repeat("x", 250)
}

func redesignAuditDismissalLargeBatchFixture() map[string]any {
	decisions := make([]any, 0, 50)
	reason := redesignAuditLargeBatchReason()
	for i := 0; i < 50; i++ {
		decisions = append(decisions, redesignAuditDismissalEntry(
			700+i, "2026-12-20T11:30:00Z", reason, []any{5000 + i}, nil,
		))
	}
	return redesignAuditRaw(decisions, []any{})
}

func redesignAuditAnomalyDetail(id, recurrence int, relatedReason string, relatedCount int, improvementReason string, improvementCount int) map[string]any {
	return map[string]any{
		"id":                     id,
		"recurrence":             recurrence,
		"related_dismiss_reason": relatedReason,
		"related_dismiss_count":  relatedCount,
		"improvement_reason":     improvementReason,
		"improvement_dismissed":  improvementCount,
	}
}

func redesignAuditAnomalySummary(details []any) map[string]any {
	if details == nil {
		details = []any{}
	}
	window := func() map[string]any {
		return map[string]any{
			"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0,
			"by_kind": []any{}, "top_dismiss_reasons": []any{},
		}
	}
	return map[string]any{
		"active":              0,
		"windows":             map[string]any{"7d": window(), "30d": window()},
		"improvement_signals": []any{},
		"active_details":      details,
	}
}

func redesignAuditAnomalyRaw(anomalies, details, sessions []any) map[string]any {
	raw := redesignAuditRaw([]any{}, anomalies)
	raw["anomaly_summary"] = redesignAuditAnomalySummary(details)
	raw["sessions"] = sessions
	return raw
}

func redesignAuditAnomalyMainFixture() map[string]any {
	unitItem := map[string]any{
		"id": 17, "kind": "unit", "title": "Example unit",
		"issue": "example/app#17", "status": "In progress",
	}
	anomalies := []any{
		redesignAuditAnomalyEntry(7, "example/app", "overdue", "same duplicate", "2026-12-18T09:00:00Z", []any{"engineer-1", "architect"}, unitItem),
		redesignAuditAnomalyEntry(10, "example/app", "overdue", "same duplicate", "2026-12-18T10:00:00Z", []any{"architect", "engineer-1"}, unitItem),
		redesignAuditAnomalyEntry(11, "example/app", "overdue", "different text", "2026-12-18T09:45:00Z", []any{"architect", "engineer-1"}, unitItem),
		redesignAuditAnomalyEntry(13, "example/app", "overdue", "same duplicate", "2026-12-18T09:50:00Z", []any{"engineer-1", "architect"}, nil),
		redesignAuditAnomalyEntry(30, "example/app", "issue-unrecorded", "fresh issue", "2026-12-20T11:50:00Z", []any{"architect"}, nil),
		redesignAuditAnomalyEntry(31, "example/app", "issue-unrecorded", "aging issue", "2026-12-20T10:30:00Z", []any{"architect"}, nil),
		redesignAuditAnomalyEntry(41, "example/app", "issue-unrecorded", "tie duplicate", "2026-12-20T09:00:00Z", []any{"architect"}, nil),
		redesignAuditAnomalyEntry(42, "example/app", "issue-unrecorded", "tie duplicate", "2026-12-20T09:30:00Z", []any{"architect"}, nil),
		redesignAuditAnomalyEntry(23, "example/app", "mystery-kind", "Mystery", "2026-12-20T08:00:00Z", []any{"architect"}, nil),
		redesignAuditAnomalyEntry(24, "example/app", "mystery-kind", "Mystery other", "2026-12-20T08:15:00Z", []any{"architect"}, nil),
		redesignAuditAnomalyEntry(35, "example/web", "external-unreadable", "Cannot read 1", "2026-12-20T08:30:00Z", []any{"ghost"}, nil),
		redesignAuditAnomalyEntry(36, "example/web", "external-unreadable", "Cannot read 2", "2026-12-20T08:40:00Z", []any{"ghost"}, nil),
		redesignAuditAnomalyEntry(20, "example/app", "rules-invalid", "Rules are invalid", "2026-12-18T10:00:00Z", []any{}, nil),
		redesignAuditAnomalyEntry(21, "example/app", "content-incorrect", `<img src=x onerror="alert(1)"> Bad content`, "", []any{}, nil),
	}
	details := []any{
		redesignAuditAnomalyDetail(7, 1, "top reason", 3, "candidate low", 1),
		redesignAuditAnomalyDetail(10, 2, "lower reason", 2, "candidate high", 2),
		redesignAuditAnomalyDetail(11, 1, "transient", 1, "noise", 1),
		redesignAuditAnomalyDetail(41, 1, "tie A", 1, "cand A", 1),
		redesignAuditAnomalyDetail(42, 2, "tie B", 1, "cand B", 1),
	}
	sessions := []any{
		map[string]any{"name": "architect", "last_recorded": "2026-12-20T11:30:00Z"},
		map[string]any{"name": "engineer-1", "last_recorded": nil},
	}
	return redesignAuditAnomalyRaw(anomalies, details, sessions)
}

func redesignAuditAnomalyPaginationFixture() map[string]any {
	anomalies := make([]any, 0, 90)
	since := "2026-12-20T11:00:00Z"
	for i := 0; i < 45; i++ {
		anomalies = append(anomalies, redesignAuditAnomalyEntry(
			500+i, "example/app", "overdue", fmt.Sprintf("bulk card %02d", i),
			since, []any{"architect"}, nil,
		))
	}
	for i := 0; i < 45; i++ {
		anomalies = append(anomalies, redesignAuditAnomalyEntry(
			600+i, "example/app", "overdue", fmt.Sprintf("single %02d", i),
			since, []any{fmt.Sprintf("user-%02d", i)}, nil,
		))
	}
	return redesignAuditAnomalyRaw(anomalies, nil, []any{})
}

func redesignAuditAnomalyShelvedFixture() map[string]any {
	anomalies := []any{
		redesignAuditAnomalyEntry(1, "example/app", "rules-invalid", "Rules are invalid", "2026-12-20T11:00:00Z", []any{"architect"}, nil),
		redesignAuditAnomalyEntry(2, "example/web", "external-unreadable", "Cannot read", "2026-12-20T11:10:00Z", []any{"architect"}, nil),
	}
	raw := redesignAuditAnomalyRaw(anomalies, nil, []any{
		map[string]any{"name": "architect", "last_recorded": "2026-12-20T11:20:00Z"},
	})
	raw["shelved_changes"] = []any{
		map[string]any{
			"source": "ledger", "sequence": 2, "failures": 3,
			"last_error":      `<img src=x onerror=alert(1)> & bad`,
			"first_failed_at": "2026-12-20T10:00:00Z", "last_failed_at": "2026-12-20T11:00:00Z",
		},
		map[string]any{
			"source": "train", "sequence": 1, "failures": 1, "last_error": nil,
			"first_failed_at": "bad", "last_failed_at": nil,
		},
		map[string]any{
			"source": "<b>notify</b>", "sequence": 4, "failures": 0,
			"last_error":      "<script>alert(1)</script>",
			"first_failed_at": "2026-12-20T09:00:00Z", "last_failed_at": "2026-12-20T11:30:00Z",
		},
	}
	return raw
}

func redesignAuditConvergenceReasonEntries(count int, prefix, longReason string, firstKinds []any) []any {
	entries := make([]any, 0, count)
	for i := 0; i < count; i++ {
		reason := fmt.Sprintf("%s %02d", prefix, i)
		kinds := []any{"overdue"}
		if i == 0 {
			reason = longReason
			kinds = firstKinds
		}
		entries = append(entries, map[string]any{
			"reason": reason, "dismissed": count - i, "kinds": kinds,
		})
	}
	return entries
}

func redesignAuditAnomalyConvergenceFixture() map[string]any {
	anomalies := []any{
		redesignAuditAnomalyEntry(
			1, "example/app", "overdue", "Active convergence anomaly",
			"2026-12-20T11:00:00Z", []any{"architect"}, nil,
		),
	}
	raw := redesignAuditAnomalyRaw(anomalies, nil, []any{
		map[string]any{"name": "architect", "last_recorded": "2026-12-20T11:20:00Z"},
	})
	raw["anomaly_summary"] = map[string]any{
		"active": 1,
		"windows": map[string]any{
			"1d": map[string]any{
				"raised": 3, "cleared": 1, "dismissed": 1, "recurring": 0,
				"by_kind": []any{
					map[string]any{"kind": "overdue", "raised": 3, "cleared": 1, "dismissed": 1, "recurring": 0},
				},
				"top_dismiss_reasons": []any{
					map[string]any{"reason": "one day reason", "dismissed": 1, "kinds": []any{"overdue"}},
				},
			},
			"7d": map[string]any{
				"raised": 11, "cleared": 6, "dismissed": 5, "recurring": 4,
				"by_kind": []any{
					map[string]any{"kind": "overdue", "raised": 5, "cleared": 4, "dismissed": 3, "recurring": 2},
					map[string]any{"kind": "rules-invalid", "raised": 2, "cleared": 1, "dismissed": 0, "recurring": 1},
					map[string]any{"kind": "content-incorrect", "raised": 2, "cleared": 0, "dismissed": 2, "recurring": 0},
					map[string]any{"kind": "issue-unrecorded", "raised": 1, "cleared": 0, "dismissed": 0, "recurring": 1},
					map[string]any{"kind": "mystery-kind", "raised": 1, "cleared": 1, "dismissed": 0, "recurring": 0},
				},
				"top_dismiss_reasons": redesignAuditConvergenceReasonEntries(
					25, "dismiss reason", strings.Repeat("long reason ", 16)+"tail",
					[]any{"issue-unrecorded", "mystery-kind"},
				),
			},
			"30d": map[string]any{
				"raised": 20, "cleared": 12, "dismissed": 9, "recurring": 7,
				"by_kind": []any{
					map[string]any{"kind": "overdue", "raised": 10, "cleared": 5, "dismissed": 4, "recurring": 3},
					map[string]any{"kind": "external-unreadable", "raised": 4, "cleared": 2, "dismissed": 1, "recurring": 1},
				},
				"top_dismiss_reasons": []any{
					map[string]any{
						"reason": "thirty day reason", "dismissed": 9,
						"kinds": []any{"overdue", "external-unreadable"},
					},
					map[string]any{"reason": "thirty day second", "dismissed": 2, "kinds": []any{"overdue"}},
				},
			},
		},
		"improvement_signals": redesignAuditConvergenceReasonEntries(
			25, "signal reason", strings.Repeat("long signal ", 16)+"tail",
			[]any{"rules-invalid", "mystery-kind"},
		),
		"active_details": []any{},
	}
	return raw
}

func redesignAuditConvergenceCaseFixture(active bool, summary any) map[string]any {
	anomalies := []any{}
	if active {
		anomalies = append(anomalies, redesignAuditAnomalyEntry(
			1, "example/app", "overdue", "Active anomaly",
			"2026-12-20T11:00:00Z", []any{"architect"}, nil,
		))
	}
	raw := redesignAuditRaw([]any{}, anomalies)
	if summary != nil {
		raw["anomaly_summary"] = summary
	}
	return raw
}

func redesignAuditStateReasonEntries(prefix, firstReason string, firstKinds []any) []any {
	entries := make([]any, 0, 25)
	for i := 0; i < 25; i++ {
		reason := fmt.Sprintf("%s %02d", prefix, i)
		kinds := []any{"overdue"}
		if i == 0 {
			reason = firstReason
			kinds = firstKinds
		}
		entries = append(entries, map[string]any{
			"reason": reason, "dismissed": 25 - i, "kinds": kinds,
		})
	}
	return entries
}

func redesignAuditStateSummary(reasons, signals []any) map[string]any {
	short := map[string]any{
		"raised": 14, "cleared": 6, "dismissed": 5, "recurring": 3,
		"by_kind": []any{
			map[string]any{"kind": "overdue", "raised": 8, "cleared": 4, "dismissed": 3, "recurring": 2},
			map[string]any{"kind": "external-unreadable", "raised": 4, "cleared": 2, "dismissed": 2, "recurring": 1},
			map[string]any{"kind": "mystery-kind", "raised": 2, "cleared": 0, "dismissed": 0, "recurring": 0},
		},
		"top_dismiss_reasons": reasons,
	}
	return map[string]any{
		"active": 54,
		"windows": map[string]any{
			"1d": short,
			"7d": short,
			"30d": map[string]any{
				"raised": 20, "cleared": 10, "dismissed": 9, "recurring": 5,
				"by_kind": []any{
					map[string]any{"kind": "overdue", "raised": 11, "cleared": 5, "dismissed": 4, "recurring": 3},
					map[string]any{"kind": "external-unreadable", "raised": 6, "cleared": 3, "dismissed": 3, "recurring": 1},
					map[string]any{"kind": "mystery-kind", "raised": 3, "cleared": 2, "dismissed": 2, "recurring": 1},
				},
				"top_dismiss_reasons": reasons,
			},
		},
		"improvement_signals": signals,
		"active_details":      []any{},
	}
}

func redesignAuditStateFixture() map[string]any {
	decisions := make([]any, 0, 40)
	decisions = append(decisions, redesignAuditDecisionEntry(
		1, "example/app", "user", "Source",
		"Decisions", []any{"No active anomalies.", "Choice 1"},
		"No active anomalies.", "No repeated dismissal signal.", "None",
		"Source", "2026-12-20T11:40:00Z", "2026-12-20T11:45:00Z",
		map[string]any{"issue": "example/app#57", "title": "State item"},
	))
	for i := 2; i <= 20; i++ {
		decisions = append(decisions, redesignAuditDecisionEntry(
			i, "example/app", "user", "user",
			fmt.Sprintf("State decision %02d?", i), []any{"Option A", "Option B"},
			fmt.Sprintf("Choice %02d", i), fmt.Sprintf("Reason %02d", i),
			fmt.Sprintf("Undo %02d", i), "architect-a", "2026-12-20T11:30:00Z",
			nil, nil,
		))
	}
	for i := 0; i < 20; i++ {
		decisions = append(decisions, redesignAuditDismissalEntry(
			100+i, "2026-12-20T11:30:00Z", "state batch",
			[]any{1000 + i}, nil,
		))
	}
	anomalies := make([]any, 0, 54)
	for i := 1; i <= 25; i++ {
		text := fmt.Sprintf("bulk anomaly %02d", i)
		if i == 1 {
			text = "No active anomalies."
		}
		anomalies = append(anomalies, redesignAuditAnomalyEntry(
			i, "example/app", "overdue", text,
			"2026-12-20T11:00:00Z", []any{"architect"}, nil,
		))
	}
	for i := 0; i < 29; i++ {
		anomalies = append(anomalies, redesignAuditAnomalyEntry(
			200+i, "example/app", "overdue", fmt.Sprintf("single anomaly %02d", i),
			"2026-12-20T11:00:00Z", []any{fmt.Sprintf("user-%02d", i)}, nil,
		))
	}
	sessions := []any{map[string]any{"name": "architect", "last_recorded": nil}}
	raw := redesignAuditAnomalyRaw(anomalies, nil, sessions)
	raw["decisions"] = decisions
	reasons := redesignAuditStateReasonEntries(
		"state reason", "Top dismiss reasons", []any{"issue-unrecorded", "mystery-kind"},
	)
	signals := redesignAuditStateReasonEntries(
		"state signal", "Rule improvement signals", []any{"rules-invalid", "mystery-kind"},
	)
	raw["anomaly_summary"] = redesignAuditStateSummary(reasons, signals)
	return raw
}

func redesignAuditStateLayoutFixture() map[string]any {
	longProject := "acme/very-long-project-name-that-should-be-truncated"
	longSession := strings.Repeat("session-", 12) + "name"
	longQuestion := strings.Repeat("Very long decision question text ", 8) + "ending?"
	longChoice := strings.Repeat("Very long decision choice text ", 8) + "ending?"
	longTitle := strings.Repeat("Very long item title ", 8) + "ending"
	longRepoIssue := "example/very-long-repository-name#9"
	decisions := []any{
		redesignAuditDecisionEntry(
			1, longProject, "user", "user", longQuestion,
			[]any{"Option A", "Option B"}, longChoice,
			strings.Repeat("Long reason text ", 12)+"ending",
			strings.Repeat("Long undo text ", 12)+"ending",
			longSession, "2026-12-20T11:40:00Z", nil,
			map[string]any{"issue": longRepoIssue, "title": longTitle},
		),
	}
	anomalies := []any{
		redesignAuditAnomalyEntry(
			1, longProject, "overdue",
			strings.Repeat("Long anomaly explanation text ", 10)+"ending",
			"2026-12-20T11:00:00Z", []any{longSession},
			map[string]any{"issue": longRepoIssue, "title": longTitle},
		),
	}
	raw := redesignAuditAnomalyRaw(anomalies, nil, []any{
		map[string]any{"name": longSession, "last_recorded": "2026-12-20T11:30:00Z"},
	})
	raw["projects"] = []any{longProject, "example/app"}
	raw["decisions"] = decisions
	raw["anomaly_summary"] = map[string]any{
		"active": 1,
		"windows": map[string]any{
			"1d": map[string]any{
				"raised": 1, "cleared": 0, "dismissed": 1, "recurring": 0,
				"by_kind": []any{
					map[string]any{"kind": "overdue", "raised": 1, "cleared": 0, "dismissed": 1, "recurring": 0},
				},
				"top_dismiss_reasons": []any{
					map[string]any{
						"reason":    strings.Repeat("Long dismiss reason text ", 12) + "ending",
						"dismissed": 1, "kinds": []any{"mystery-kind", "overdue"},
					},
				},
			},
			"30d": map[string]any{
				"raised": 1, "cleared": 0, "dismissed": 1, "recurring": 0,
				"by_kind": []any{
					map[string]any{"kind": "overdue", "raised": 1, "cleared": 0, "dismissed": 1, "recurring": 0},
				},
				"top_dismiss_reasons": []any{
					map[string]any{
						"reason":    strings.Repeat("Long dismiss reason text ", 12) + "ending",
						"dismissed": 1, "kinds": []any{"mystery-kind", "overdue"},
					},
				},
			},
		},
		"improvement_signals": []any{
			map[string]any{
				"reason":    strings.Repeat("Long signal reason text ", 12) + "ending",
				"dismissed": 2, "kinds": []any{"mystery-kind", "overdue"},
			},
		},
		"active_details": []any{},
	}
	return raw
}

func redesignAuditClock(t *testing.T) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, redesignAuditNow)
	if err != nil {
		t.Fatalf("invalid audit fixture time: %v", err)
	}
	return parsed
}

func serveRedesignAuditFixture(t *testing.T, raw map[string]any) (string, *atomic.Int32) {
	t.Helper()
	payload, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal audit fixture: %v", err)
	}
	var dashboardRequests atomic.Int32
	base := serveRedesignTestPage(t, func(r *http.Request, w http.ResponseWriter) bool {
		if r.URL.Path == "/api/v1/dashboard" {
			dashboardRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(payload)
			return true
		}
		if strings.HasPrefix(r.URL.Path, observePathPrefix) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"type":"urn:devflow:not-found"}`))
			return true
		}
		return false
	})
	return base, &dashboardRequests
}

func redesignAuditPageActions(now time.Time, language string) []chromedp.Action[chromedp.Void] {
	locale := "en"
	if strings.HasPrefix(strings.ToLower(language), "zh") {
		locale = "zh"
	}
	initScript := fmt.Sprintf(`(() => {
  Object.defineProperty(navigator, "language", { configurable: true, get: () => %s });
  try { window.localStorage.setItem("devflow.dashboard.locale", %s); } catch (_) {}
})();`, jsLiteral(language), jsLiteral(locale))
	return []chromedp.Action[chromedp.Void]{
		installAppClock(now),
		installFetchCounter(),
		installPersistentConsoleErrorCapture(),
		homepageTimezoneAction("UTC"),
		redesignAddInitScript(redesignCSPCaptureSource),
		redesignAddInitScript(initScript),
	}
}

func openRedesignAuditPage(t *testing.T, raw map[string]any, location string) (context.Context, *atomic.Int32) {
	t.Helper()
	base, dashboardRequests := serveRedesignAuditFixture(t, raw)
	now := redesignAuditClock(t)
	ctx := openRedesignTestPage(t, base, location, redesignAuditPageActions(now, "en-US")...)
	waitAppCondition(t, ctx, `(() => {
		if (document.readyState !== "complete") return false;
		const status = document.getElementById("status");
		if (!status || status.dataset.state !== "ok") return false;
		return Boolean(document.getElementById("decisions") && document.getElementById("anomalies"));
	})()`)
	settleAppFrames(t, ctx)
	return ctx, dashboardRequests
}

func redesignAuditPayloadBytes(t *testing.T, raw map[string]any) []byte {
	t.Helper()
	payload, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal audit fixture: %v", err)
	}
	return payload
}

func serveRedesignAuditBytes(t *testing.T, current func() []byte) (string, *atomic.Int32) {
	t.Helper()
	var dashboardRequests atomic.Int32
	base := serveRedesignTestPage(t, func(r *http.Request, w http.ResponseWriter) bool {
		if r.URL.Path == "/api/v1/dashboard" {
			dashboardRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(current())
			return true
		}
		if strings.HasPrefix(r.URL.Path, observePathPrefix) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"type":"urn:devflow:not-found"}`))
			return true
		}
		return false
	})
	return base, &dashboardRequests
}

func openRedesignAuditBytesPage(t *testing.T, current func() []byte, location string) (context.Context, *atomic.Int32) {
	t.Helper()
	base, dashboardRequests := serveRedesignAuditBytes(t, current)
	now := redesignAuditClock(t)
	ctx := openRedesignTestPage(t, base, location, redesignAuditPageActions(now, "en-US")...)
	waitAppCondition(t, ctx, `(() => {
		if (document.readyState !== "complete") return false;
		const status = document.getElementById("status");
		if (!status || status.dataset.state !== "ok") return false;
		return Boolean(document.getElementById("decisions") && document.getElementById("anomalies"));
	})()`)
	settleAppFrames(t, ctx)
	return ctx, dashboardRequests
}

type redesignAuditFilterButton struct {
	Key      string `json:"key"`
	FocusKey string `json:"focusKey"`
	Pressed  string `json:"pressed"`
	Label    string `json:"label"`
	Count    string `json:"count"`
}

type redesignAuditControlsView struct {
	Order     []string                    `json:"order"`
	Corrected string                      `json:"corrected"`
	DaysLabel string                      `json:"daysLabel"`
	Days      []redesignAuditFilterButton `json:"days"`
	Label     string                      `json:"label"`
	Role      string                      `json:"role"`
	Buttons   []redesignAuditFilterButton `json:"buttons"`
}

func redesignAuditReadControls(t *testing.T, ctx context.Context) redesignAuditControlsView {
	t.Helper()
	return homepageEval[redesignAuditControlsView](t, ctx, `(() => {
		const section = document.getElementById('decisions');
		const aside = section ? section.querySelector(':scope > header.panel-head > .panel-aside') : null;
		const isDays = (node) => Boolean(node.querySelector('[data-key^="decision-days:"]'));
		const order = aside ? Array.from(aside.children).map((node) =>
			node.classList.contains('tag') ? 'corrected'
				: node.classList.contains('segmented') ? (isDays(node) ? 'days' : 'filters')
				: node.tagName.toLowerCase()) : [];
		const segments = aside ? Array.from(aside.querySelectorAll('.segmented[role="group"]')) : [];
		const days = segments.find(isDays) || null;
		const group = segments.find((node) => !isDays(node)) || null;
		const read = (box) => box ? Array.from(box.querySelectorAll('button')).map((button) => ({
			key: button.dataset.key || '',
			focusKey: button.dataset.focusKey || '',
			pressed: button.getAttribute('aria-pressed') || '',
			label: button.firstChild && button.firstChild.nodeType === 3 ? button.firstChild.textContent.trim() : '',
			count: button.querySelector('.count') ? button.querySelector('.count').textContent : '',
		})) : [];
		const corrected = aside ? aside.querySelector('.tag') : null;
		return {
			order,
			corrected: corrected ? corrected.textContent.trim() : '',
			daysLabel: days ? (days.getAttribute('aria-label') || '') : '',
			days: read(days),
			label: group ? (group.getAttribute('aria-label') || '') : '',
			role: group ? (group.getAttribute('role') || '') : '',
			buttons: read(group),
		};
	})()`)
}

type redesignAuditGroupView struct {
	Key      string   `json:"key"`
	Title    string   `json:"title"`
	Count    string   `json:"count"`
	Note     string   `json:"note"`
	Rows     []string `json:"rows"`
	Empty    string   `json:"empty"`
	HasPager bool     `json:"hasPager"`
}

func redesignAuditReadGroups(t *testing.T, ctx context.Context) []redesignAuditGroupView {
	t.Helper()
	result := homepageEval[struct {
		Groups []redesignAuditGroupView `json:"groups"`
	}](t, ctx, `(() => {
		const groups = Array.from(document.querySelectorAll('#decisions [data-decision-group]')).map((group) => {
			const title = group.querySelector('.group-title');
			const first = title && title.firstChild && title.firstChild.nodeType === 3 ? title.firstChild.textContent.trim() : '';
			const empty = group.querySelector('.empty');
			return {
				key: group.dataset.decisionGroup || '',
				title: first,
				count: title && title.querySelector('.count') ? title.querySelector('.count').textContent : '',
				note: title && title.querySelector('.muted') ? title.querySelector('.muted').textContent : '',
				rows: Array.from(group.querySelectorAll('details.disclosure')).map((details) => details.dataset.stateKey || ''),
				empty: empty ? empty.textContent : '',
				hasPager: Boolean(group.querySelector('.pager-more')),
			};
		});
		return { groups };
	})()`)
	return result.Groups
}

type redesignAuditRefView struct {
	Text  string `json:"text"`
	Title string `json:"title"`
	Aria  string `json:"aria"`
	Href  string `json:"href"`
	Repo  string `json:"repo"`
}

type redesignAuditItemTextView struct {
	Text  string `json:"text"`
	Title string `json:"title"`
}

type redesignAuditRowView struct {
	Found                 bool                        `json:"found"`
	Open                  bool                        `json:"open"`
	StateKey              string                      `json:"stateKey"`
	RenderKey             string                      `json:"renderKey"`
	SummaryFocusKey       string                      `json:"summaryFocusKey"`
	Question              string                      `json:"question"`
	Choice                string                      `json:"choice"`
	ChoiceLabel           string                      `json:"choiceLabel"`
	Items                 []redesignAuditItemTextView `json:"items"`
	CategoryText          string                      `json:"categoryText"`
	CategoryKey           string                      `json:"categoryKey"`
	CategoryTone          string                      `json:"categoryTone"`
	ProjectText           string                      `json:"projectText"`
	ProjectTitle          string                      `json:"projectTitle"`
	TimeText              string                      `json:"timeText"`
	TimeTitle             string                      `json:"timeTitle"`
	TimeDatetime          string                      `json:"timeDatetime"`
	SummaryText           string                      `json:"summaryText"`
	Refs                  []redesignAuditRefView      `json:"refs"`
	CorrectedText         string                      `json:"correctedText"`
	CorrectedTitle        string                      `json:"correctedTitle"`
	CorrectedTimeText     string                      `json:"correctedTimeText"`
	CorrectedTimeTitle    string                      `json:"correctedTimeTitle"`
	CorrectedTimeDatetime string                      `json:"correctedTimeDatetime"`
}

func redesignAuditReadRow(t *testing.T, ctx context.Context, key string) redesignAuditRowView {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.dataset.stateKey === %s);
		if (!details) return { found: false, refs: [] };
		const summary = details.querySelector(':scope > summary');
		const category = summary ? summary.querySelector('.decision-category') : null;
		const project = summary ? summary.querySelector('.project') : null;
		const times = summary ? Array.from(summary.querySelectorAll('time')) : [];
		const refs = summary ? Array.from(summary.querySelectorAll('a.ref')).map((link) => {
			const repo = link.querySelector('.ref-repo');
			return {
				text: link.textContent || '',
				title: link.getAttribute('title') || '',
				aria: link.getAttribute('aria-label') || '',
				href: link.getAttribute('href') || '',
				repo: repo ? repo.textContent : '',
			};
		}) : [];
		const corrected = summary ? summary.querySelector('.decision-corrected') : null;
		const correctedTime = corrected ? corrected.querySelector('time') : null;
		const choiceNode = summary ? summary.querySelector('.decision-choice') : null;
		const choiceLabel = choiceNode ? choiceNode.querySelector(':scope > .muted') : null;
		const items = summary ? Array.from(summary.querySelectorAll('.decision-item')).map((node) => ({
			text: node.textContent || '',
			title: node.getAttribute('title') || '',
		})) : [];
		return {
			found: true,
			open: Boolean(details.open),
			stateKey: details.getAttribute('data-state-key') || '',
			renderKey: details.getAttribute('data-render-key') || '',
			summaryFocusKey: summary ? (summary.getAttribute('data-focus-key') || '') : '',
			question: summary && summary.querySelector('.decision-question') ? summary.querySelector('.decision-question').textContent : '',
			choice: choiceNode ? choiceNode.textContent : '',
			choiceLabel: choiceLabel ? choiceLabel.textContent : '',
			items,
			categoryText: category ? category.textContent : '',
			categoryKey: category ? (category.getAttribute('data-category') || '') : '',
			categoryTone: category ? (category.getAttribute('data-tone') || '') : '',
			projectText: project ? project.textContent : '',
			projectTitle: project ? (project.getAttribute('title') || '') : '',
			timeText: times.length ? times[0].textContent : '',
			timeTitle: times.length ? (times[0].getAttribute('title') || '') : '',
			timeDatetime: times.length ? (times[0].getAttribute('datetime') || '') : '',
			summaryText: summary ? summary.textContent : '',
			refs,
			correctedText: corrected ? corrected.textContent : '',
			correctedTitle: corrected ? (corrected.getAttribute('title') || '') : '',
			correctedTimeText: correctedTime ? correctedTime.textContent : '',
			correctedTimeTitle: correctedTime ? (correctedTime.getAttribute('title') || '') : '',
			correctedTimeDatetime: correctedTime ? (correctedTime.getAttribute('datetime') || '') : '',
		};
	})()`, jsLiteral(key))
	view := homepageEval[redesignAuditRowView](t, ctx, expr)
	if !view.Found {
		t.Fatalf("decision row %s not found", key)
	}
	return view
}

type redesignAuditDetailRowView struct {
	Label string                 `json:"label"`
	Value string                 `json:"value"`
	Links []redesignAuditRefView `json:"links"`
	List  []string               `json:"list"`
}

type redesignAuditDetailsView struct {
	Found bool                         `json:"found"`
	Open  bool                         `json:"open"`
	Rows  []redesignAuditDetailRowView `json:"rows"`
}

func redesignAuditReadDetails(t *testing.T, ctx context.Context, key string) redesignAuditDetailsView {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.dataset.stateKey === %s);
		if (!details) return { found: false, open: false, rows: [] };
		const rows = Array.from(details.querySelectorAll('.disclosure-body dl.details .detail-row')).map((row) => ({
			label: row.querySelector('dt') ? row.querySelector('dt').textContent : '',
			value: row.querySelector('dd') ? row.querySelector('dd').textContent : '',
			links: Array.from(row.querySelectorAll('a.ref')).map((link) => ({
				text: link.textContent || '',
				title: link.getAttribute('title') || '',
				aria: link.getAttribute('aria-label') || '',
				href: link.getAttribute('href') || '',
				repo: link.querySelector('.ref-repo') ? link.querySelector('.ref-repo').textContent : '',
			})),
			list: Array.from(row.querySelectorAll('.detail-list li')).map((item) => item.textContent || ''),
		}));
		return { found: true, open: Boolean(details.open), rows };
	})()`, jsLiteral(key))
	view := homepageEval[redesignAuditDetailsView](t, ctx, expr)
	if !view.Found {
		t.Fatalf("decision details %s not found", key)
	}
	return view
}

func redesignAuditDetailMap(t *testing.T, view redesignAuditDetailsView) ([]string, map[string]redesignAuditDetailRowView) {
	t.Helper()
	labels := make([]string, 0, len(view.Rows))
	byLabel := make(map[string]redesignAuditDetailRowView, len(view.Rows))
	for _, row := range view.Rows {
		labels = append(labels, row.Label)
		byLabel[row.Label] = row
	}
	return labels, byLabel
}

func redesignAuditClickFocusKey(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const node = document.querySelector('[data-focus-key=%s]');
		if (!node) return false;
		node.click();
		return true;
	})()`, jsLiteral(key))
	if !homepageEval[bool](t, ctx, expr) {
		t.Fatalf("cannot click focus key %s", key)
	}
}

func redesignAuditClickFilter(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	redesignAuditClickFocusKey(t, ctx, "decision-filter:"+key)
	waitAppCondition(t, ctx, fmt.Sprintf(`document.querySelector('[data-focus-key=%s]')?.getAttribute('aria-pressed') === 'true'`, jsLiteral("decision-filter:"+key)))
}

func redesignAuditClickSummary(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.dataset.stateKey === %s);
		if (!details) return false;
		const summary = details.querySelector(':scope > summary');
		if (!summary) return false;
		summary.click();
		return true;
	})()`, jsLiteral(key))
	if !homepageEval[bool](t, ctx, expr) {
		t.Fatalf("cannot click decision summary %s", key)
	}
	waitAppCondition(t, ctx, fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('details[data-state-key]'))
			.find((node) => node.dataset.stateKey === %s);
		return Boolean(details && details.open);
	})()`, jsLiteral(key)))
}

func redesignAuditDuplicates(t *testing.T, ctx context.Context) []string {
	t.Helper()
	return homepageEval[[]string](t, ctx, `(() => {
		const seen = new Set();
		const duplicates = new Set();
		for (const node of document.querySelectorAll('#content [data-focus-key]')) {
			const key = node.getAttribute('data-focus-key') || '';
			if (key === '') { duplicates.add('<empty>'); continue; }
			if (seen.has(key)) duplicates.add(key);
			seen.add(key);
		}
		return Array.from(duplicates).sort();
	})()`)
}

func redesignAuditMissingKeys(t *testing.T, ctx context.Context) []string {
	t.Helper()
	return homepageEval[[]string](t, ctx, `(async () => {
		const mod = await import('/shared/i18n.js');
		return Array.from(mod.missingKeys()).sort();
	})()`)
}

type redesignAuditDismissalsFoldView struct {
	Found     bool   `json:"found"`
	Open      bool   `json:"open"`
	StateKey  string `json:"stateKey"`
	RenderKey string `json:"renderKey"`
	FocusKey  string `json:"focusKey"`
	Title     string `json:"title"`
	Count     string `json:"count"`
	Note      string `json:"note"`
}

func redesignAuditReadDismissalsFold(t *testing.T, ctx context.Context) redesignAuditDismissalsFoldView {
	t.Helper()
	return homepageEval[redesignAuditDismissalsFoldView](t, ctx, `(() => {
		const details = document.getElementById('decisions')
			? document.querySelector('#decisions details[data-state-key="decisions:dismissals"]')
			: null;
		if (!details) return { found: false };
		const summary = details.querySelector(':scope > summary');
		const box = summary ? summary.querySelector('.group-summary') : null;
		return {
			found: true,
			open: Boolean(details.open),
			stateKey: details.getAttribute('data-state-key') || '',
			renderKey: details.getAttribute('data-render-key') || '',
			focusKey: summary ? (summary.getAttribute('data-focus-key') || '') : '',
			title: box && box.querySelector('strong') ? box.querySelector('strong').textContent : '',
			count: box && box.querySelector('.count') ? box.querySelector('.count').textContent : '',
			note: box && box.querySelector('.muted') ? box.querySelector('.muted').textContent : '',
		};
	})()`)
}

type redesignAuditDismissalEntryView struct {
	Key           string `json:"key"`
	RenderKey     string `json:"renderKey"`
	FocusKey      string `json:"focusKey"`
	Open          bool   `json:"open"`
	Batch         bool   `json:"batch"`
	Question      string `json:"question"`
	Choice        string `json:"choice"`
	ChoiceTitle   string `json:"choiceTitle"`
	TimeText      string `json:"timeText"`
	TimeTitle     string `json:"timeTitle"`
	TimeDatetime  string `json:"timeDatetime"`
	Project       string `json:"project"`
	CorrectedText string `json:"correctedText"`
}

func redesignAuditReadDismissalList(t *testing.T, ctx context.Context, mode string) []redesignAuditDismissalEntryView {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const mode = %s;
		let pager = null;
		if (mode === 'fold') {
			const fold = document.querySelector('#decisions details[data-state-key="decisions:dismissals"]');
			pager = fold ? fold.querySelector(':scope > .disclosure-body > .pager') : null;
		} else {
			const group = document.querySelector('#decisions [data-decision-group="anomaly_dismissal"]');
			pager = group ? group.querySelector(':scope > .pager') : null;
		}
		if (!pager) return [];
		return Array.from(pager.children)
			.filter((child) => child.tagName === 'DETAILS' && child.classList.contains('disclosure'))
			.map((details) => {
				const summary = details.querySelector(':scope > summary');
				const choice = summary ? summary.querySelector('.decision-choice') : null;
				const corrected = summary ? summary.querySelector('.decision-corrected') : null;
				const times = summary ? Array.from(summary.querySelectorAll('time')) : [];
				const project = summary ? summary.querySelector('.project') : null;
				return {
					key: details.getAttribute('data-state-key') || '',
					renderKey: details.getAttribute('data-render-key') || '',
					focusKey: summary ? (summary.getAttribute('data-focus-key') || '') : '',
					open: Boolean(details.open),
					batch: Boolean(summary && summary.querySelector('.batch-summary')),
					question: summary && summary.querySelector('.decision-question') ? summary.querySelector('.decision-question').textContent : '',
					choice: choice ? choice.textContent : '',
					choiceTitle: choice ? (choice.getAttribute('title') || '') : '',
					timeText: times.length ? times[0].textContent : '',
					timeTitle: times.length ? (times[0].getAttribute('title') || '') : '',
					timeDatetime: times.length ? (times[0].getAttribute('datetime') || '') : '',
					project: project ? project.textContent : '',
					correctedText: corrected ? corrected.textContent : '',
				};
			});
	})()`, jsLiteral(mode))
	return homepageEval[[]redesignAuditDismissalEntryView](t, ctx, expr)
}

func redesignAuditDismissalKeys(entries []redesignAuditDismissalEntryView) []string {
	keys := make([]string, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, entry.Key)
	}
	return keys
}

func redesignAuditWaitDismissalEntries(t *testing.T, ctx context.Context, mode string, count int) {
	t.Helper()
	waitAppCondition(t, ctx, fmt.Sprintf(`(() => {
		const mode = %s;
		let pager = null;
		if (mode === 'fold') {
			const fold = document.querySelector('#decisions details[data-state-key="decisions:dismissals"]');
			pager = fold && fold.open ? fold.querySelector(':scope > .disclosure-body > .pager') : null;
		} else {
			const group = document.querySelector('#decisions [data-decision-group="anomaly_dismissal"]');
			pager = group ? group.querySelector(':scope > .pager') : null;
		}
		if (!pager) return false;
		const rows = Array.from(pager.children)
			.filter((child) => child.tagName === 'DETAILS' && child.classList.contains('disclosure'));
		return rows.length === %d;
	})()`, jsLiteral(mode), count))
}

type redesignAuditBatchMembersView struct {
	Found      bool     `json:"found"`
	Open       bool     `json:"open"`
	RenderKey  string   `json:"renderKey"`
	FocusKey   string   `json:"focusKey"`
	Keys       []string `json:"keys"`
	HasPager   bool     `json:"hasPager"`
	PagerKey   string   `json:"pagerKey"`
	PagerSpans []string `json:"pagerSpans"`
}

func redesignAuditReadBatchMembers(t *testing.T, ctx context.Context, key string) redesignAuditBatchMembersView {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const key = %s;
		const details = Array.from(document.querySelectorAll('#decisions details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === key);
		if (!details) return { found: false, open: false, keys: [], hasPager: false };
		const summary = details.querySelector(':scope > summary');
		const pager = details.querySelector(':scope > .disclosure-body > .pager');
		const keys = pager
			? Array.from(pager.children)
				.filter((child) => child.tagName === 'DETAILS' && child.classList.contains('disclosure'))
				.map((child) => child.getAttribute('data-state-key') || '')
			: [];
		const more = pager ? pager.querySelector(':scope > .pager-more') : null;
		return {
			found: true,
			open: Boolean(details.open),
			renderKey: details.getAttribute('data-render-key') || '',
			focusKey: summary ? (summary.getAttribute('data-focus-key') || '') : '',
			keys,
			hasPager: Boolean(more),
			pagerKey: more ? (more.getAttribute('data-focus-key') || '') : '',
			pagerSpans: more ? Array.from(more.querySelectorAll('span')).map((span) => span.textContent || '') : [],
		};
	})()`, jsLiteral(key))
	return homepageEval[redesignAuditBatchMembersView](t, ctx, expr)
}

func redesignAuditWaitBatchMembers(t *testing.T, ctx context.Context, key string, count int) {
	t.Helper()
	waitAppCondition(t, ctx, fmt.Sprintf(`(() => {
		const key = %s;
		const details = Array.from(document.querySelectorAll('#decisions details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === key);
		if (!details || !details.open) return false;
		const pager = details.querySelector(':scope > .disclosure-body > .pager');
		if (!pager) return false;
		const rows = Array.from(pager.children)
			.filter((child) => child.tagName === 'DETAILS' && child.classList.contains('disclosure'));
		return rows.length === %d;
	})()`, jsLiteral(key), count))
}

type redesignAuditPagerView struct {
	Found bool     `json:"found"`
	Key   string   `json:"key"`
	Spans []string `json:"spans"`
}

func redesignAuditReadDismissalsPager(t *testing.T, ctx context.Context, mode string) redesignAuditPagerView {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const mode = %s;
		let pager = null;
		if (mode === 'fold') {
			const fold = document.querySelector('#decisions details[data-state-key="decisions:dismissals"]');
			pager = fold ? fold.querySelector(':scope > .disclosure-body > .pager') : null;
		} else {
			const group = document.querySelector('#decisions [data-decision-group="anomaly_dismissal"]');
			pager = group ? group.querySelector(':scope > .pager') : null;
		}
		const more = pager ? pager.querySelector(':scope > .pager-more') : null;
		if (!more) return { found: false, key: '', spans: [] };
		return {
			found: true,
			key: more.getAttribute('data-focus-key') || '',
			spans: Array.from(more.querySelectorAll('span')).map((span) => span.textContent || ''),
		};
	})()`, jsLiteral(mode))
	return homepageEval[redesignAuditPagerView](t, ctx, expr)
}

func redesignAuditWaitSummaryOpen(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	waitAppCondition(t, ctx, fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('#decisions details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		return Boolean(details && details.open);
	})()`, jsLiteral(key)))
}

func redesignAuditFocus(t *testing.T, ctx context.Context, focusKey string) {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const node = document.querySelector('[data-focus-key=%s]');
		if (!node) return false;
		node.focus();
		return document.activeElement === node;
	})()`, jsLiteral(focusKey))
	if !homepageEval[bool](t, ctx, expr) {
		t.Fatalf("cannot focus %s", focusKey)
	}
}

func redesignAuditPressKey(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	if _, err := chromedp.Run(ctx, chromedp.KeyEvent(key)); err != nil {
		t.Fatalf("press key %q: %v", key, err)
	}
}

type redesignAuditAnomalyPanelView struct {
	Count        string   `json:"count"`
	Aside        string   `json:"aside"`
	Note         string   `json:"note"`
	ActiveTitle  string   `json:"activeTitle"`
	Empty        string   `json:"empty"`
	NoticeFound  bool     `json:"noticeFound"`
	NoticeTitle  string   `json:"noticeTitle"`
	NoticeTone   string   `json:"noticeTone"`
	ChildOrder   []string `json:"childOrder"`
	PanelRender  string   `json:"panelRender"`
	ActiveRender string   `json:"activeRender"`
}

func redesignAuditReadAnomalyPanel(t *testing.T, ctx context.Context) redesignAuditAnomalyPanelView {
	t.Helper()
	return homepageEval[redesignAuditAnomalyPanelView](t, ctx, `(() => {
		const panel = document.getElementById('anomalies');
		if (!panel) return { childOrder: [] };
		const notice = panel.querySelector(':scope > .notice');
		const active = panel.querySelector(':scope > .anomaly-section[data-section="active"]');
		const title = notice ? notice.querySelector(':scope > strong') : null;
		const empty = active
			? active.querySelector('.empty')
			: panel.querySelector(':scope > .empty');
		const activeTitle = active ? active.querySelector('.section-title') : null;
		return {
			count: panel.querySelector(':scope > header.panel-head .count')
				? panel.querySelector(':scope > header.panel-head .count').textContent : '',
			aside: panel.querySelector(':scope > header.panel-head .panel-aside')
				? panel.querySelector(':scope > header.panel-head .panel-aside').textContent : '',
			note: panel.querySelector(':scope > .panel-note')
				? panel.querySelector(':scope > .panel-note').textContent : '',
			activeTitle: activeTitle ? activeTitle.textContent : '',
			empty: empty ? empty.textContent : '',
			noticeFound: Boolean(notice),
			noticeTitle: title ? title.textContent : '',
			noticeTone: notice ? (notice.getAttribute('data-tone') || '') : '',
			childOrder: Array.from(panel.children).map((child) => {
				if (child.tagName === 'HEADER') return 'header';
				if (child.classList.contains('panel-note')) return 'note';
				if (child.classList.contains('notice')) return 'notice';
				if (child.classList.contains('anomaly-section')) {
					return child.getAttribute('data-section') || 'active';
				}
				if (child.classList.contains('empty')) return 'empty';
				return child.tagName.toLowerCase();
			}),
			panelRender: panel.getAttribute('data-render-key') || '',
			activeRender: active ? (active.getAttribute('data-render-key') || '') : '',
		};
	})()`)
}

type redesignAuditAnomalyGroupView struct {
	Found          bool   `json:"found"`
	StateKey       string `json:"stateKey"`
	RenderKey      string `json:"renderKey"`
	FocusKey       string `json:"focusKey"`
	Open           bool   `json:"open"`
	Project        string `json:"project"`
	Kind           string `json:"kind"`
	Recipients     string `json:"recipients"`
	ProjectBadge   string `json:"projectBadge"`
	ProjectTitle   string `json:"projectTitle"`
	KindText       string `json:"kindText"`
	CountText      string `json:"countText"`
	RecipientsText string `json:"recipientsText"`
	RecipientsTone string `json:"recipientsTone"`
	Unassigned     bool   `json:"unassigned"`
	UnassignedIcon bool   `json:"unassignedIcon"`
	AgeText        string `json:"ageText"`
	AgeTone        string `json:"ageTone"`
	SummaryText    string `json:"summaryText"`
}

func redesignAuditReadAnomalyGroups(t *testing.T, ctx context.Context) []redesignAuditAnomalyGroupView {
	t.Helper()
	return homepageEval[[]redesignAuditAnomalyGroupView](t, ctx, `(() => {
		return Array.from(document.querySelectorAll('#anomalies details.anomaly-group')).map((group) => {
			const summary = group.querySelector(':scope > summary');
			const project = group.querySelector(':scope > summary .project');
			const kind = group.querySelector(':scope > summary .anomaly-kind');
			const count = group.querySelector(':scope > summary .anomaly-group-summary > .count');
			const recipients = group.querySelector(':scope > summary .anomaly-group-recipients');
			const unassigned = group.querySelector(':scope > summary .unassigned-marker');
			const age = group.querySelector(':scope > summary .anomaly-group-age');
			return {
				found: true,
				stateKey: group.getAttribute('data-state-key') || '',
				renderKey: group.getAttribute('data-render-key') || '',
				focusKey: summary ? (summary.getAttribute('data-focus-key') || '') : '',
				open: Boolean(group.open),
				project: group.getAttribute('data-project') || '',
				kind: group.getAttribute('data-kind') || '',
				recipients: group.getAttribute('data-recipients') || '',
				projectBadge: project ? project.textContent : '',
				projectTitle: project ? (project.getAttribute('title') || '') : '',
				kindText: kind ? kind.textContent : '',
				countText: count ? count.textContent : '',
				recipientsText: recipients ? recipients.textContent : '',
				recipientsTone: recipients ? (recipients.getAttribute('data-tone') || '') : '',
				unassigned: Boolean(unassigned),
				unassignedIcon: Boolean(unassigned && unassigned.querySelector('svg.icon-alert')),
				ageText: age ? age.textContent : '',
				ageTone: age ? (age.getAttribute('data-tone') || '') : '',
				summaryText: summary ? summary.textContent : '',
			};
		});
	})()`)
}

func redesignAuditReadAnomalyGroup(t *testing.T, ctx context.Context, key string) redesignAuditAnomalyGroupView {
	t.Helper()
	groups := redesignAuditReadAnomalyGroups(t, ctx)
	for _, group := range groups {
		if group.StateKey == key {
			return group
		}
	}
	return redesignAuditAnomalyGroupView{}
}

func redesignAuditWaitAnomalyGroups(t *testing.T, ctx context.Context, count int) {
	t.Helper()
	waitAppCondition(t, ctx, fmt.Sprintf(
		`document.querySelectorAll('#anomalies details.anomaly-group').length === %d`, count))
}

type redesignAuditAnomalyCardView struct {
	Found              bool   `json:"found"`
	ID                 string `json:"id"`
	Project            string `json:"project"`
	AnomalyIds         string `json:"anomalyIds"`
	ArticleRenderKey   string `json:"articleRenderKey"`
	StateKey           string `json:"stateKey"`
	DetailsRenderKey   string `json:"detailsRenderKey"`
	FocusKey           string `json:"focusKey"`
	Open               bool   `json:"open"`
	Description        string `json:"description"`
	Item               string `json:"item"`
	ItemRefText        string `json:"itemRefText"`
	ItemRefHref        string `json:"itemRefHref"`
	ItemRefTitle       string `json:"itemRefTitle"`
	Discovered         string `json:"discovered"`
	DiscoveredText     string `json:"discoveredText"`
	DiscoveredTitle    string `json:"discoveredTitle"`
	DiscoveredDatetime string `json:"discoveredDatetime"`
	Recurrence         string `json:"recurrence"`
	Related            string `json:"related"`
	Merged             string `json:"merged"`
	Meta               string `json:"meta"`
	UnassignedNote     string `json:"unassignedNote"`
	UnassignedNoteTone string `json:"unassignedNoteTone"`
	SummaryText        string `json:"summaryText"`
}

func redesignAuditReadAnomalyCards(t *testing.T, ctx context.Context, groupKey string) []redesignAuditAnomalyCardView {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const group = Array.from(document.querySelectorAll('#anomalies details.anomaly-group'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		if (!group) return [];
		const pager = group.querySelector(':scope > .disclosure-body > .pager');
		if (!pager) return [];
		return Array.from(pager.children)
			.filter((child) => child.tagName === 'ARTICLE' && child.classList.contains('anomaly'))
			.map((article) => {
				const details = article.querySelector('details.disclosure');
				const summary = details ? details.querySelector(':scope > summary') : null;
				const discovered = summary ? summary.querySelector('.anomaly-discovered') : null;
				const time = discovered ? discovered.querySelector('time') : null;
				const item = summary ? summary.querySelector('.anomaly-item') : null;
				const itemRef = item ? item.querySelector('.ref') : null;
				const note = summary ? summary.querySelector('.anomaly-unassigned-note') : null;
				const meta = summary ? summary.querySelector('.anomaly-meta') : null;
				const text = (selector) => summary && summary.querySelector(selector) ? summary.querySelector(selector).textContent : '';
				return {
					found: Boolean(details),
					id: article.getAttribute('data-id') || '',
					project: article.getAttribute('data-project') || '',
					anomalyIds: article.getAttribute('data-anomaly-ids') || '',
					articleRenderKey: article.getAttribute('data-render-key') || '',
					stateKey: details ? (details.getAttribute('data-state-key') || '') : '',
					detailsRenderKey: details ? (details.getAttribute('data-render-key') || '') : '',
					focusKey: summary ? (summary.getAttribute('data-focus-key') || '') : '',
					open: Boolean(details && details.open),
					description: text('.anomaly-text'),
					item: item ? item.textContent : '',
					itemRefText: itemRef ? itemRef.textContent : '',
					itemRefHref: itemRef ? (itemRef.getAttribute('href') || '') : '',
					itemRefTitle: itemRef ? (itemRef.getAttribute('title') || '') : '',
					discovered: discovered ? discovered.textContent : '',
					discoveredText: time ? time.textContent : '',
					discoveredTitle: time ? (time.getAttribute('title') || '') : '',
					discoveredDatetime: time ? (time.getAttribute('datetime') || '') : '',
					recurrence: text('.anomaly-recurrence'),
					related: text('.anomaly-related'),
					merged: text('.anomaly-merged'),
					meta: meta ? meta.textContent : '',
					unassignedNote: note ? note.textContent : '',
					unassignedNoteTone: note ? (note.getAttribute('data-tone') || '') : '',
					summaryText: summary ? summary.textContent : '',
				};
			});
	})()`, jsLiteral(groupKey))
	return homepageEval[[]redesignAuditAnomalyCardView](t, ctx, expr)
}

func redesignAuditWaitAnomalyCards(t *testing.T, ctx context.Context, groupKey string, count int) {
	t.Helper()
	waitAppCondition(t, ctx, fmt.Sprintf(`(() => {
		const group = Array.from(document.querySelectorAll('#anomalies details.anomaly-group'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		if (!group || !group.open) return false;
		const pager = group.querySelector(':scope > .disclosure-body > .pager');
		if (!pager) return false;
		const cards = Array.from(pager.children)
			.filter((child) => child.tagName === 'ARTICLE' && child.classList.contains('anomaly'));
		return cards.length === %d;
	})()`, jsLiteral(groupKey), count))
}

type redesignAuditAnomalyDetailRowView struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Class string `json:"class"`
	Age   string `json:"age"`
}

type redesignAuditAnomalyCardDetailsView struct {
	Found bool                                `json:"found"`
	Open  bool                                `json:"open"`
	Rows  []redesignAuditAnomalyDetailRowView `json:"rows"`
}

func redesignAuditReadAnomalyCardDetails(t *testing.T, ctx context.Context, cardKey string) redesignAuditAnomalyCardDetailsView {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('#anomalies details.disclosure'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		if (!details) return { found: false, open: false, rows: [] };
		const rows = Array.from(details.querySelectorAll('.disclosure-body dl.details .detail-row')).map((row) => {
			const dd = row.querySelector('dd');
			return {
				label: row.querySelector('dt') ? row.querySelector('dt').textContent : '',
				value: dd ? dd.textContent : '',
				class: dd ? (dd.getAttribute('class') || '') : '',
				age: dd ? (dd.getAttribute('data-age') || '') : '',
			};
		});
		return { found: true, open: Boolean(details.open), rows };
	})()`, jsLiteral(cardKey))
	return homepageEval[redesignAuditAnomalyCardDetailsView](t, ctx, expr)
}

func redesignAuditAnomalyDetailMap(view redesignAuditAnomalyCardDetailsView) ([]string, map[string]redesignAuditAnomalyDetailRowView) {
	labels := make([]string, 0, len(view.Rows))
	byLabel := make(map[string]redesignAuditAnomalyDetailRowView, len(view.Rows))
	for _, row := range view.Rows {
		labels = append(labels, row.Label)
		byLabel[row.Label] = row
	}
	return labels, byLabel
}

type redesignAuditPagerInfo struct {
	Found bool     `json:"found"`
	Key   string   `json:"key"`
	Spans []string `json:"spans"`
}

func redesignAuditReadPagerByFocus(t *testing.T, ctx context.Context, focusKey string) redesignAuditPagerInfo {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const more = document.querySelector('[data-focus-key=%s]');
		if (!more) return { found: false, key: '', spans: [] };
		return {
			found: true,
			key: more.getAttribute('data-focus-key') || '',
			spans: Array.from(more.querySelectorAll('span')).map((span) => span.textContent || ''),
		};
	})()`, jsLiteral(focusKey))
	return homepageEval[redesignAuditPagerInfo](t, ctx, expr)
}

type redesignAuditShelvedChangeView struct {
	DataKey   string `json:"dataKey"`
	RenderKey string `json:"renderKey"`
	Text      string `json:"text"`
}

type redesignAuditShelvedRowView struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Title string `json:"title"`
}

type redesignAuditShelvedToggleView struct {
	Disclosures int                           `json:"disclosures"`
	StateKey    string                        `json:"stateKey"`
	FocusKey    string                        `json:"focusKey"`
	Expanded    string                        `json:"expanded"`
	Open        bool                          `json:"open"`
	Rows        []redesignAuditShelvedRowView `json:"rows"`
}

type redesignAuditShelvedNoticeView struct {
	Found            bool                             `json:"found"`
	Tone             string                           `json:"tone"`
	Title            string                           `json:"title"`
	Items            []redesignAuditShelvedChangeView `json:"items"`
	More             string                           `json:"more"`
	InjectedElements int                              `json:"injectedElements"`
}

func redesignAuditReadShelvedNotice(t *testing.T, ctx context.Context) redesignAuditShelvedNoticeView {
	t.Helper()
	return homepageEval[redesignAuditShelvedNoticeView](t, ctx, `(() => {
		const notice = document.querySelector('#anomalies > .notice');
		if (!notice) return { found: false, items: [] };
		const rows = Array.from(notice.querySelectorAll(':scope > ul > li.shelved-change'));
		const more = notice.querySelector(':scope > .shelved-more');
		return {
			found: true,
			tone: notice.getAttribute('data-tone') || '',
			title: notice.querySelector(':scope > strong') ? notice.querySelector(':scope > strong').textContent : '',
			items: rows.map((item) => {
				const line = item.querySelector(':scope > details > summary .shelved-line');
				return {
					dataKey: item.getAttribute('data-key') || '',
					renderKey: item.getAttribute('data-render-key') || '',
					text: (line || item).textContent || '',
				};
			}),
			more: more ? more.textContent : '',
			injectedElements: notice.querySelectorAll('script, img, b, em, strong:not(:scope > strong)').length,
		};
	})()`)
}

func redesignAuditReadShelvedToggle(t *testing.T, ctx context.Context, key string) redesignAuditShelvedToggleView {
	t.Helper()
	return homepageEval[redesignAuditShelvedToggleView](t, ctx, fmt.Sprintf(`(() => {
		const item = Array.from(document.querySelectorAll('#anomalies > .notice li.shelved-change'))
			.find((node) => node.getAttribute('data-key') === %s);
		if (!item) return { disclosures: -1, rows: [] };
		const details = item.querySelector(':scope > details.disclosure');
		const summary = details ? details.querySelector(':scope > summary') : null;
		const rows = details
			? Array.from(details.querySelectorAll(':scope > .disclosure-body dl.details .detail-row')).map((row) => {
				const dd = row.querySelector('dd');
				const time = dd ? dd.querySelector('time') : null;
				return {
					label: row.querySelector('dt') ? row.querySelector('dt').textContent : '',
					value: dd ? dd.textContent : '',
					title: time ? (time.getAttribute('title') || '') : '',
				};
			})
			: [];
		return {
			disclosures: item.querySelectorAll('details').length,
			stateKey: details ? (details.getAttribute('data-state-key') || '') : '',
			focusKey: summary ? (summary.getAttribute('data-focus-key') || '') : '',
			expanded: summary ? (summary.getAttribute('aria-expanded') || '') : '',
			open: Boolean(details && details.open),
			rows,
		};
	})()`, jsLiteral(key)))
}

// TestRedesignAuditDecisions checks the Decisions panel: filters, groups, batches, rows, details and paging, and the single-project and empty states of both panels.
func TestRedesignAuditDecisions(t *testing.T) {
	t.Parallel()
	t.Run("layout, decisions and filters", func(t *testing.T) {
		ctx, dashboardRequests := openRedesignAuditPage(t, redesignAuditMainFixture(), "/?view=audit")

		badge := homepageEval[struct {
			Text  string `json:"text"`
			Label string `json:"label"`
		}](t, ctx, `(() => {
			const badge = document.querySelector('#views [data-focus-key="nav:audit"] .badge');
			return {
				text: badge ? (badge.textContent || '') : '',
				label: badge ? (badge.getAttribute('aria-label') || '') : '',
			};
		})()`)
		if badge.Text != "2" || badge.Label != "2 anomalies" {
			t.Errorf("Audit tab badge = %+v, want 2 / 2 anomalies", badge)
		}

		layout := homepageEval[struct {
			Root                 bool   `json:"root"`
			BlockKey             string `json:"blockKey"`
			MainHasDecisions     bool   `json:"mainHasDecisions"`
			SideHasAnomalies     bool   `json:"sideHasAnomalies"`
			DecisionsRenderKey   string `json:"decisionsRenderKey"`
			AnomaliesRenderKey   string `json:"anomaliesRenderKey"`
			DecisionsTitle       string `json:"decisionsTitle"`
			AnomaliesTitle       string `json:"anomaliesTitle"`
			AnomaliesCount       string `json:"anomaliesCount"`
			AnomaliesAside       string `json:"anomaliesAside"`
			AnomaliesNote        string `json:"anomaliesNote"`
			AnomaliesActiveTitle string `json:"anomaliesActiveTitle"`
		}](t, ctx, `(() => {
			const root = document.querySelector('#content > .columns.columns-even');
			const decisions = document.getElementById('decisions');
			const anomalies = document.getElementById('anomalies');
			const dHead = decisions ? decisions.querySelector(':scope > header.panel-head > h2') : null;
			const aHead = anomalies ? anomalies.querySelector(':scope > header.panel-head > h2') : null;
			return {
				root: Boolean(root && root.classList.contains('columns') && root.classList.contains('columns-even')),
				blockKey: root ? (root.getAttribute('data-block-key') || '') : '',
				mainHasDecisions: Boolean(decisions && decisions.parentElement && decisions.parentElement.classList.contains('column-main')),
				sideHasAnomalies: Boolean(anomalies && anomalies.parentElement && anomalies.parentElement.classList.contains('column-side')),
				decisionsRenderKey: decisions ? (decisions.getAttribute('data-render-key') || '') : '',
				anomaliesRenderKey: anomalies ? (anomalies.getAttribute('data-render-key') || '') : '',
				decisionsTitle: dHead ? (dHead.textContent || '').trim() : '',
				anomaliesTitle: aHead && aHead.firstChild ? String(aHead.firstChild.textContent || '').trim() : '',
				anomaliesCount: anomalies && anomalies.querySelector('.panel-head .count') ? anomalies.querySelector('.panel-head .count').textContent : '',
				anomaliesAside: anomalies && anomalies.querySelector('.panel-aside') ? anomalies.querySelector('.panel-aside').textContent : '',
				anomaliesNote: anomalies && anomalies.querySelector(':scope > .panel-note') ? anomalies.querySelector(':scope > .panel-note').textContent : '',
				anomaliesActiveTitle: anomalies && anomalies.querySelector('.anomaly-section .section-title') ? anomalies.querySelector('.anomaly-section .section-title').textContent : '',
			};
		})()`)
		if !layout.Root || layout.BlockKey != "audit" || !layout.MainHasDecisions || !layout.SideHasAnomalies {
			t.Errorf("audit layout = %+v, want columns-even block with decisions in main and anomalies in side", layout)
		}
		if layout.DecisionsRenderKey != "panel:decisions" || layout.AnomaliesRenderKey != "panel:anomalies" {
			t.Errorf("panel render keys = %q / %q", layout.DecisionsRenderKey, layout.AnomaliesRenderKey)
		}
		if layout.DecisionsTitle != "Decisions" || layout.AnomaliesTitle != "Agent anomalies" ||
			layout.AnomaliesCount != "2" || layout.AnomaliesAside != "handled by agent sessions, not by you" ||
			layout.AnomaliesNote != "" || layout.AnomaliesActiveTitle != "Active now" {
			t.Errorf("panel headings = %+v", layout)
		}

		controls := redesignAuditReadControls(t, ctx)
		if !slices.Equal(controls.Order, []string{"corrected", "days", "filters"}) {
			t.Errorf("decisions aside order = %v, want corrected, days, filters", controls.Order)
		}
		if controls.Corrected != "1 corrected" || controls.DaysLabel != "Days of decisions shown" ||
			controls.Label != "Decision category" || controls.Role != "group" {
			t.Errorf("decisions aside = %+v", controls)
		}
		wantDays := []redesignAuditFilterButton{
			{"decision-days:1", "decision-days:1", "true", "1 day", ""},
			{"decision-days:3", "decision-days:3", "false", "3 days", ""},
			{"decision-days:7", "decision-days:7", "false", "7 days", ""},
		}
		if !slices.Equal(controls.Days, wantDays) {
			t.Errorf("decision days = %+v, want %+v", controls.Days, wantDays)
		}
		wantButtons := []redesignAuditFilterButton{
			{"decision-filter:all", "decision-filter:all", "true", "All", "5"},
			{"decision-filter:user", "decision-filter:user", "false", "User", "2"},
			{"decision-filter:agent", "decision-filter:agent", "false", "Agent", "2"},
			{"decision-filter:anomaly_dismissal", "decision-filter:anomaly_dismissal", "false", "Dismissals", "1"},
		}
		if !slices.Equal(controls.Buttons, wantButtons) {
			t.Errorf("decision filters = %+v, want %+v", controls.Buttons, wantButtons)
		}

		groups := redesignAuditReadGroups(t, ctx)
		if len(groups) != 2 {
			t.Fatalf("decision groups = %+v, want user and agent", groups)
		}
		if groups[0].Key != "user" || groups[0].Title != "Your decisions" || groups[0].Count != "2" ||
			groups[0].Note != "recorded by a session on your behalf; check that they match what you said" ||
			!slices.Equal(groups[0].Rows, []string{"decision:example/app:2", "decision:example/app:1"}) {
			t.Errorf("user group = %+v", groups[0])
		}
		if groups[1].Key != "agent" || groups[1].Title != "Agent decisions" || groups[1].Count != "2" ||
			groups[1].Note != "made by sessions on their own, with the reason and how to undo" ||
			!slices.Equal(groups[1].Rows, []string{"decision:example/web:3", "decision:example/app:4"}) {
			t.Errorf("agent group = %+v", groups[1])
		}

		user2 := redesignAuditReadRow(t, ctx, "decision:example/app:2")
		if user2.Open || user2.RenderKey != "disclosure:decision:example/app:2" ||
			user2.SummaryFocusKey != "disclosure:decision:example/app:2" {
			t.Errorf("user2 disclosure attributes = %+v, want collapsed with stable keys", user2)
		}
		if user2.Question != "Which chart library should we use?" || user2.Choice != "Chose Inline SVG" ||
			user2.ChoiceLabel != "Chose" {
			t.Errorf("user2 summary text = question %q choice %q label %q", user2.Question, user2.Choice, user2.ChoiceLabel)
		}
		if user2.CategoryText != "User decision" || user2.CategoryKey != "user" || user2.CategoryTone != "user" {
			t.Errorf("user2 category tag = %+v", user2)
		}
		if user2.ProjectText != "example/app" || user2.ProjectTitle != "example/app" {
			t.Errorf("user2 project badge = %q/%q", user2.ProjectText, user2.ProjectTitle)
		}
		if user2.TimeText != "20m ago" || user2.TimeTitle != redesignAuditAbs1140 ||
			user2.TimeDatetime != "2026-12-20T11:40:00.000Z" {
			t.Errorf("user2 time = %q/%q/%q", user2.TimeText, user2.TimeTitle, user2.TimeDatetime)
		}
		if !strings.Contains(user2.SummaryText, "recorded by architect-a") {
			t.Errorf("user2 summary missing recorded by: %q", user2.SummaryText)
		}
		if len(user2.Refs) != 0 {
			t.Errorf("user2 summary links = %+v, want the issue as plain text", user2.Refs)
		}
		if !slices.Equal(user2.Items, []redesignAuditItemTextView{{"app#57", "example/app#57 Add CSV export"}}) {
			t.Errorf("user2 summary item = %+v, want plain repo#57 with full tooltip", user2.Items)
		}

		user1 := redesignAuditReadRow(t, ctx, "decision:example/app:1")
		if user1.Question != "Should we ship the audit view?" || user1.Choice != "Chose —" || len(user1.Refs) != 0 {
			t.Errorf("user1 summary = %+v", user1)
		}
		if user1.TimeText != "10m ago" || user1.TimeTitle != redesignAuditAbs1150 {
			t.Errorf("user1 time = %q/%q", user1.TimeText, user1.TimeTitle)
		}
		if !strings.Contains(user1.CorrectedText, "Corrected") || !strings.Contains(user1.CorrectedText, "5m ago") ||
			user1.CorrectedTitle != "Corrected "+redesignAuditAbs1155 ||
			user1.CorrectedTimeText != "5m ago" || user1.CorrectedTimeTitle != redesignAuditAbs1155 ||
			user1.CorrectedTimeDatetime != "2026-12-20T11:55:00.000Z" {
			t.Errorf("user1 corrected = %+v", user1)
		}

		agent1 := redesignAuditReadRow(t, ctx, "decision:example/web:3")
		if agent1.Question != "Use a single ledger transaction?" || agent1.Choice != "Chose Yes" ||
			agent1.CategoryText != "Agent decision" || agent1.CategoryKey != "agent" ||
			agent1.CategoryTone != "info" || agent1.ProjectText != "example/web" {
			t.Errorf("agent1 summary = %+v", agent1)
		}
		if agent1.TimeText != "30m ago" || agent1.TimeTitle != redesignAuditAbs1130 ||
			!strings.Contains(agent1.SummaryText, "recorded by engineer-1") {
			t.Errorf("agent1 time/by = %+v", agent1)
		}
		if len(agent1.Refs) != 0 || !slices.Equal(agent1.Items, []redesignAuditItemTextView{
			{"very-long-repository-name#9", redesignAuditLongIssue + " Long issue title"},
		}) {
			t.Errorf("agent1 summary item = links %+v items %+v, want plain repo#9 with full tooltip", agent1.Refs, agent1.Items)
		}

		agent2 := redesignAuditReadRow(t, ctx, "decision:example/app:4")
		if agent2.Question != "Untitled decision" ||
			agent2.Choice != "Chose "+redesignAuditLongChoiceExpected() ||
			agent2.ProjectText != "example/app" || len(agent2.Refs) != 0 {
			t.Errorf("agent2 summary = %+v", agent2)
		}
		if strings.Contains(agent2.SummaryText, "recorded by") {
			t.Errorf("agent2 summary has recorded by without a name: %q", agent2.SummaryText)
		}
		if agent2.TimeText != "40m ago" || agent2.TimeTitle != redesignAuditAbs1120 {
			t.Errorf("agent2 time = %q/%q", agent2.TimeText, agent2.TimeTitle)
		}

		redesignAuditClickSummary(t, ctx, "decision:example/app:1")
		user1Details := redesignAuditReadDetails(t, ctx, "decision:example/app:1")
		labels, rows := redesignAuditDetailMap(t, user1Details)
		if !slices.Equal(labels, []string{"Choice", "Source", "Decided by", "Recorded"}) {
			t.Errorf("user1 detail labels = %v, want empty options, reason, undo and item hidden as in the demo", labels)
		}
		if rows["Choice"].Value != "—" ||
			rows["Source"].Value != "user" || rows["Decided by"].Value != "User" ||
			rows["Recorded"].Value != redesignAuditAbs1150+" by architect-a" {
			t.Errorf("user1 details = %+v", rows)
		}
		if redesignAuditReadRow(t, ctx, "decision:example/app:2").Open ||
			redesignAuditReadRow(t, ctx, "decision:example/web:3").Open ||
			redesignAuditReadRow(t, ctx, "decision:example/app:4").Open {
			t.Error("expanding user1 opened other decision rows")
		}

		redesignAuditClickSummary(t, ctx, "decision:example/web:3")
		agent1Details := redesignAuditReadDetails(t, ctx, "decision:example/web:3")
		labels, rows = redesignAuditDetailMap(t, agent1Details)
		if !slices.Equal(labels, []string{"Choice", "Item", "Source", "Decided by", "Recorded"}) {
			t.Errorf("agent1 detail labels = %v, want empty options, reason and undo hidden as in the demo", labels)
		}
		if rows["Choice"].Value != "Yes" ||
			rows["Source"].Value != "session" || rows["Decided by"].Value != "Agent" ||
			rows["Recorded"].Value != redesignAuditAbs1130+" by engineer-1" {
			t.Errorf("agent1 details = %+v", rows)
		}
		if !strings.Contains(rows["Item"].Value, "very-long-repository-name#9 Long issue title") ||
			len(rows["Item"].Links) != 1 || rows["Item"].Links[0].Title != redesignAuditLongIssue+" Long issue title" {
			t.Errorf("agent1 item detail = %+v", rows["Item"])
		}

		redesignAuditClickSummary(t, ctx, "decision:example/app:4")
		agent2Details := redesignAuditReadDetails(t, ctx, "decision:example/app:4")
		labels, rows = redesignAuditDetailMap(t, agent2Details)
		if !slices.Equal(labels, []string{
			"Choice", "Options", "Reason", "How to undo", "Source", "Decided by", "Recorded",
		}) {
			t.Errorf("agent2 detail labels = %v, want the empty item hidden as in the demo", labels)
		}
		if rows["Choice"].Value != strings.Repeat("abcdefghij", 25) ||
			rows["Options"].Value != "A" || !slices.Equal(rows["Options"].List, []string{"A"}) ||
			rows["Reason"].Value != "because" || rows["How to undo"].Value != "undo it" ||
			rows["Source"].Value != "agent" ||
			rows["Decided by"].Value != "Agent" ||
			rows["Recorded"].Value != redesignAuditAbs1120 {
			t.Errorf("agent2 details = %+v", rows)
		}

		beforeFetch := appFetch(t, ctx).Count
		beforeURL := homepageEval[string](t, ctx, `window.location.href`)
		beforeRequests := dashboardRequests.Load()

		redesignAuditClickFilter(t, ctx, "user")
		filtered := redesignAuditReadControls(t, ctx)
		if filtered.Buttons[1].Pressed != "true" || filtered.Buttons[0].Pressed != "false" {
			t.Errorf("user filter pressed = %+v", filtered.Buttons)
		}
		if groups = redesignAuditReadGroups(t, ctx); len(groups) != 1 ||
			groups[0].Key != "user" ||
			!slices.Equal(groups[0].Rows, []string{"decision:example/app:2", "decision:example/app:1"}) {
			t.Errorf("user filter groups = %+v", groups)
		}

		redesignAuditClickFilter(t, ctx, "agent")
		filtered = redesignAuditReadControls(t, ctx)
		if filtered.Buttons[2].Pressed != "true" || filtered.Buttons[1].Pressed != "false" {
			t.Errorf("agent filter pressed = %+v", filtered.Buttons)
		}
		if groups = redesignAuditReadGroups(t, ctx); len(groups) != 1 ||
			groups[0].Key != "agent" ||
			!slices.Equal(groups[0].Rows, []string{"decision:example/web:3", "decision:example/app:4"}) {
			t.Errorf("agent filter groups = %+v", groups)
		}

		redesignAuditClickFilter(t, ctx, "anomaly_dismissal")
		filtered = redesignAuditReadControls(t, ctx)
		if filtered.Buttons[3].Pressed != "true" || filtered.Buttons[2].Pressed != "false" {
			t.Errorf("dismissals filter pressed = %+v", filtered.Buttons)
		}
		const singleBatch = "dismissal:2026-12-20T11:45:00Z|known upstream"
		if groups = redesignAuditReadGroups(t, ctx); len(groups) != 1 ||
			groups[0].Key != "anomaly_dismissal" || groups[0].Title != "Anomaly dismissals" ||
			groups[0].Count != "1" || groups[0].Note != "in 1 batch by time and reason" ||
			!slices.Equal(groups[0].Rows, []string{singleBatch}) {
			t.Errorf("dismissals filter groups = %+v, want the single dismissal as a batch", groups)
		}
		redesignAuditClickSummary(t, ctx, singleBatch)
		redesignAuditWaitBatchMembers(t, ctx, singleBatch, 1)
		redesignAuditClickSummary(t, ctx, "decision:example/app:5")
		dismissalDetails := redesignAuditReadDetails(t, ctx, "decision:example/app:5")
		labels, rows = redesignAuditDetailMap(t, dismissalDetails)
		if !slices.Equal(labels, []string{"Choice", "Reason", "Source", "Decided by", "Recorded"}) {
			t.Errorf("dismissal detail labels = %v, want empty options, undo and item hidden as in the demo", labels)
		}
		if rows["Choice"].Value != "Dismiss" ||
			rows["Reason"].Value != "known upstream" || rows["Source"].Value != "session" ||
			rows["Decided by"].Value != "Agent" ||
			rows["Recorded"].Value != redesignAuditAbs1145+" by architect-a" {
			t.Errorf("dismissal details = %+v", rows)
		}
		dismissalRow := redesignAuditReadRow(t, ctx, "decision:example/app:5")
		if dismissalRow.CategoryText != "Anomaly dismissal" || dismissalRow.CategoryKey != "anomaly_dismissal" ||
			dismissalRow.Choice != "Chose Dismiss" || dismissalRow.TimeText != "15m ago" {
			t.Errorf("dismissal summary = %+v", dismissalRow)
		}

		redesignAuditClickFilter(t, ctx, "all")
		filtered = redesignAuditReadControls(t, ctx)
		if filtered.Buttons[0].Pressed != "true" || filtered.Buttons[3].Pressed != "false" {
			t.Errorf("all filter pressed = %+v", filtered.Buttons)
		}
		if groups = redesignAuditReadGroups(t, ctx); len(groups) != 2 ||
			groups[0].Key != "user" || groups[1].Key != "agent" {
			t.Errorf("all filter groups = %+v", groups)
		}
		if !redesignAuditReadRow(t, ctx, "decision:example/app:1").Open ||
			!redesignAuditReadRow(t, ctx, "decision:example/web:3").Open ||
			!redesignAuditReadRow(t, ctx, "decision:example/app:4").Open {
			t.Error("expanded decision rows did not survive filter switches")
		}
		if after := appFetch(t, ctx).Count; after != beforeFetch {
			t.Errorf("filter clicks fetched %d times, want 0", after-beforeFetch)
		}
		if after := dashboardRequests.Load(); after != beforeRequests {
			t.Errorf("filter clicks hit dashboard %d times, want 0", after-beforeRequests)
		}
		if after := homepageEval[string](t, ctx, `window.location.href`); after != beforeURL {
			t.Errorf("filter clicks changed URL from %q to %q", beforeURL, after)
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("rendered Markdown fields", func(t *testing.T) {
		longChoice := strings.Repeat("abcdefghij", 25)
		entry := redesignAuditDecisionEntry(
			7, "example/app", "agent", "agent",
			"Pick a plan", []any{"A"}, longChoice, "", "", "engineer-1",
			"2026-12-20T11:10:00Z", nil, nil,
		)
		entry["choice_html"] = "<ul><li>first</li><li>second</li></ul>"
		ctx, _ := openRedesignAuditPage(t, redesignAuditRaw([]any{entry}, []any{}), "/?view=audit")
		redesignAuditClickSummary(t, ctx, "decision:example/app:7")
		got := homepageEval[struct {
			Items   []string `json:"items"`
			Summary string   `json:"summary"`
		}](t, ctx, `(() => {
			const row = Array.from(document.querySelectorAll('details[data-state-key]'))
				.find((node) => node.dataset.stateKey === "decision:example/app:7");
			const dd = Array.from(row.querySelectorAll('.detail-row')).find((r) => r.querySelector('dt').textContent === 'Choice').querySelector('dd');
			const summary = row.querySelector('.decision-choice');
			return {
				items: Array.from(dd.querySelectorAll('ul li')).map((li) => li.textContent),
				summary: summary.textContent,
			};
		})()`)
		if !slices.Equal(got.Items, []string{"first", "second"}) {
			t.Errorf("Choice list items = %v, want first and second inside a ul", got.Items)
		}
		if !strings.Contains(got.Summary, "first") || strings.Contains(got.Summary, "abcdefghij") {
			t.Errorf("summary choice = %q, want the rendered choice and not the source text", got.Summary)
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("decision days window", func(t *testing.T) {
		raw := redesignAuditRaw([]any{
			redesignAuditDecisionEntry(
				1, "example/app", "user", "user", "Decided 23 hours ago?", nil,
				"Yes", "", "", "architect-a", "2026-12-19T13:00:00Z", nil, nil,
			),
			redesignAuditDecisionEntry(
				2, "example/app", "user", "user", "Decided 2 days ago?", nil,
				"Yes", "", "", "architect-a", "2026-12-18T12:00:00Z", nil, nil,
			),
		}, []any{})
		ctx, _ := openRedesignAuditPage(t, raw, "/?view=audit")
		beforeFetch := appFetch(t, ctx).Count
		beforeURL := homepageEval[string](t, ctx, `window.location.href`)
		read := func() (string, string, string, []string) {
			controls := redesignAuditReadControls(t, ctx)
			pressed := ""
			for _, button := range controls.Days {
				if button.Pressed == "true" {
					pressed += button.Key
				}
			}
			all := ""
			if len(controls.Buttons) > 0 {
				all = controls.Buttons[0].Count
			}
			groups := redesignAuditReadGroups(t, ctx)
			if len(groups) == 0 {
				return pressed, all, "", nil
			}
			return pressed, all, groups[0].Count, groups[0].Rows
		}

		if pressed, all, count, rows := read(); pressed != "decision-days:1" || all != "1" || count != "1" ||
			!slices.Equal(rows, []string{"decision:example/app:1"}) {
			t.Errorf("default day window = pressed %q, All %q, user %q %v; want 1 day with the decision of 23 hours ago",
				pressed, all, count, rows)
		}
		redesignAuditClickFocusKey(t, ctx, "decision-days:7")
		waitAppCondition(t, ctx, `document.querySelector('[data-focus-key="decision-days:7"]')?.getAttribute('aria-pressed') === 'true'`)
		settleAppFrames(t, ctx)
		if pressed, all, count, rows := read(); pressed != "decision-days:7" || all != "2" || count != "2" ||
			!slices.Equal(rows, []string{"decision:example/app:1", "decision:example/app:2"}) {
			t.Errorf("7-day window = pressed %q, All %q, user %q %v; want both decisions", pressed, all, count, rows)
		}
		if after := appFetch(t, ctx).Count; after != beforeFetch {
			t.Errorf("day switch fetched %d times, want 0", after-beforeFetch)
		}
		if after := homepageEval[string](t, ctx, `window.location.href`); after != beforeURL {
			t.Errorf("day switch changed URL from %q to %q", beforeURL, after)
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("decision paging, refresh and paginated row updates", func(t *testing.T) {
		decisions := make([]any, 0, 75)
		for i := 1; i <= 75; i++ {
			decisions = append(decisions, redesignAuditDecisionEntry(
				i, "example/app", "user", "user",
				fmt.Sprintf("Decision %02d?", i),
				[]any{}, fmt.Sprintf("Choice %d", i), fmt.Sprintf("Reason %d", i), "",
				"architect-a", "2026-12-20T11:00:00Z", nil, nil,
			))
		}
		raw := redesignAuditRaw(decisions, []any{})
		var current atomic.Value
		current.Store(redesignAuditPayloadBytes(t, raw))
		ctx, _ := openRedesignAuditBytesPage(t, func() []byte {
			return current.Load().([]byte)
		}, "/?view=audit")
		readPager := func() redesignAuditPagerInfo {
			return redesignAuditReadPagerByFocus(t, ctx, "pager:decisions:user")
		}

		groups := redesignAuditReadGroups(t, ctx)
		if len(groups) != 2 || groups[0].Key != "user" || groups[0].Count != "75" || len(groups[0].Rows) != 15 ||
			groups[0].Rows[0] != "decision:example/app:1" || groups[0].Rows[14] != "decision:example/app:15" ||
			!groups[0].HasPager {
			t.Fatalf("user group initial page = %+v, want 15 of 75 rows from 1 to 15 with a pager", groups)
		}
		if pager := readPager(); !pager.Found || !slices.Equal(pager.Spans, []string{"Show 30 more", "60 not shown"}) {
			t.Errorf("initial pager = %+v", pager)
		}

		redesignAuditClickFocusKey(t, ctx, "pager:decisions:user")
		waitAppCondition(t, ctx, `document.querySelectorAll('#decisions [data-decision-group="user"] details.disclosure').length === 45`)
		if pager := readPager(); !pager.Found || !slices.Equal(pager.Spans, []string{"Show 30 more", "30 not shown"}) {
			t.Errorf("pager after first step = %+v", pager)
		}
		redesignAuditRefreshNow(t, ctx)
		if groups = redesignAuditReadGroups(t, ctx); len(groups[0].Rows) != 45 || !groups[0].HasPager {
			t.Errorf("after refresh user group rows = %d pager %t, want 45 rows kept", len(groups[0].Rows), groups[0].HasPager)
		}
		if pager := readPager(); !pager.Found || !slices.Equal(pager.Spans, []string{"Show 30 more", "30 not shown"}) {
			t.Errorf("pager after refresh = %+v, want shown count kept", pager)
		}

		redesignAuditClickFocusKey(t, ctx, "disclosure:decision:example/app:30")
		redesignAuditWaitDetails(t, ctx, "decision:example/app:30", true)
		row30 := decisions[29].(map[string]any)
		row30["question"] = "Updated question 30?"
		row30["choice"] = "Updated choice 30"
		row30["reason"] = "Updated reason 30"
		current.Store(redesignAuditPayloadBytes(t, raw))
		redesignAuditRefreshNow(t, ctx)
		waitAppCondition(t, ctx, `(() => {
			const row = Array.from(document.querySelectorAll('#content details[data-state-key]'))
				.find((node) => node.getAttribute('data-state-key') === 'decision:example/app:30');
			const question = row ? row.querySelector(':scope > summary .decision-question') : null;
			return Boolean(question && question.textContent === 'Updated question 30?');
		})()`)
		row := redesignAuditReadRow(t, ctx, "decision:example/app:30")
		if row.Question != "Updated question 30?" || row.Choice != "Chose Updated choice 30" {
			t.Errorf("paginated row 30 summary after refresh = %q / %q", row.Question, row.Choice)
		}
		_, rows := redesignAuditDetailMap(t, redesignAuditReadDetails(t, ctx, "decision:example/app:30"))
		if rows["Reason"].Value != "Updated reason 30" {
			t.Errorf("paginated row 30 reason after refresh = %q", rows["Reason"].Value)
		}

		redesignAuditClickFocusKey(t, ctx, "pager:decisions:user")
		waitAppCondition(t, ctx, `document.querySelectorAll('#decisions [data-decision-group="user"] details.disclosure').length === 75`)
		if pager := readPager(); pager.Found {
			t.Errorf("pager remains after all 75 rows are shown: %+v", pager)
		}
		row70 := decisions[69].(map[string]any)
		row70["question"] = "Updated question 70?"
		row70["choice"] = "Updated choice 70"
		current.Store(redesignAuditPayloadBytes(t, raw))
		redesignAuditRefreshNow(t, ctx)
		waitAppCondition(t, ctx, `(() => {
			const row = Array.from(document.querySelectorAll('#content details[data-state-key]'))
				.find((node) => node.getAttribute('data-state-key') === 'decision:example/app:70');
			const question = row ? row.querySelector(':scope > summary .decision-question') : null;
			return Boolean(question && question.textContent === 'Updated question 70?');
		})()`)
		row = redesignAuditReadRow(t, ctx, "decision:example/app:70")
		if row.Question != "Updated question 70?" || row.Choice != "Chose Updated choice 70" {
			t.Errorf("paginated row 70 summary after refresh = %q / %q", row.Question, row.Choice)
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("single project and empty states of both panels", func(t *testing.T) {
		raw := redesignAuditAnomalyMainFixture()
		raw["decisions"] = redesignAuditMainFixture()["decisions"]
		raw["shelved_changes"] = redesignAuditAnomalyShelvedFixture()["shelved_changes"]
		ctx, _ := openRedesignAuditPage(t, raw, "/?view=audit&project=example/app")
		controls := redesignAuditReadControls(t, ctx)
		if controls.Buttons[0].Count != "4" || controls.Buttons[1].Count != "2" ||
			controls.Buttons[2].Count != "1" || controls.Buttons[3].Count != "1" {
			t.Errorf("single-project filter counts = %+v", controls.Buttons)
		}
		user2 := redesignAuditReadRow(t, ctx, "decision:example/app:2")
		if user2.ProjectText != "" || len(user2.Refs) != 0 ||
			!slices.Equal(user2.Items, []redesignAuditItemTextView{{"#57", "example/app#57 Add CSV export"}}) {
			t.Errorf("single-project user2 project/item = %+v, want plain #57 with full tooltip", user2)
		}
		redesignAuditClickSummary(t, ctx, "decision:example/app:2")
		_, rows := redesignAuditDetailMap(t, redesignAuditReadDetails(t, ctx, "decision:example/app:2"))
		if len(rows["Item"].Links) != 1 || rows["Item"].Links[0].Text != "#57" ||
			rows["Item"].Links[0].Title != "example/app#57 Add CSV export" ||
			rows["Item"].Links[0].Aria != "example/app#57 Add CSV export" ||
			rows["Item"].Links[0].Href != "https://github.com/example/app/issues/57" {
			t.Errorf("single-project item detail = %+v, want the #57 link with full tooltip", rows["Item"])
		}

		panel := redesignAuditReadAnomalyPanel(t, ctx)
		notice := redesignAuditReadShelvedNotice(t, ctx)
		if panel.Count != "12" || !panel.NoticeFound || len(notice.Items) != 3 {
			t.Errorf("single-project anomaly panel = %+v notice %+v, want 12 active and all 3 shelved items", panel, notice)
		}
		groups := redesignAuditReadAnomalyGroups(t, ctx)
		wantKeys := []string{
			"anomaly-group:example/app:rules-invalid:unassigned",
			"anomaly-group:example/app:content-incorrect:unassigned",
			"anomaly-group:example/app:overdue:architect,engineer-1",
			"anomaly-group:example/app:issue-unrecorded:architect",
			"anomaly-group:example/app:mystery-kind:architect",
		}
		if len(groups) != len(wantKeys) {
			t.Fatalf("single-project groups = %+v, want %d", groups, len(wantKeys))
		}
		for i, want := range wantKeys {
			if groups[i].StateKey != want || groups[i].ProjectBadge != "" || groups[i].ProjectTitle != "" ||
				groups[i].Project != "example/app" {
				t.Errorf("single-project group %d = %+v, want %q without project badge", i, groups[i], want)
			}
		}
		overdueKey := wantKeys[2]
		redesignAuditClickSummary(t, ctx, overdueKey)
		redesignAuditWaitAnomalyCards(t, ctx, overdueKey, 3)
		cards := redesignAuditReadAnomalyCards(t, ctx, overdueKey)
		if len(cards) != 3 || cards[0].ID != "7" ||
			cards[0].ItemRefText != "#17" || cards[0].ItemRefTitle != "example/app#17 Example unit" ||
			cards[0].ItemRefHref != "https://github.com/example/app/issues/17" {
			t.Errorf("single-project card ref = %+v", cards)
		}
		assertRedesignClean(t, ctx)

		emptyCtx, _ := openRedesignAuditPage(t, redesignAuditAnomalyRaw([]any{}, nil, []any{}), "/?view=audit")
		if homepageEval[bool](t, emptyCtx, `Boolean(document.querySelector('#views [data-focus-key="nav:audit"] .badge'))`) {
			t.Error("empty Audit should not show a tab badge")
		}
		redesignAuditAssertQuietPanel(t, emptyCtx, "no active anomalies with zero windows", true)
		if groups := redesignAuditReadAnomalyGroups(t, emptyCtx); len(groups) != 0 {
			t.Errorf("empty active groups = %+v", groups)
		}
		if pager := redesignAuditReadPagerByFocus(t, emptyCtx, "pager:anomaly-groups"); pager.Found {
			t.Errorf("empty active pager = %+v", pager)
		}
		emptyControls := redesignAuditReadControls(t, emptyCtx)
		for _, button := range emptyControls.Buttons {
			if button.Count != "0" {
				t.Errorf("empty filter %s count = %q, want 0", button.Key, button.Count)
			}
		}
		emptyGroups := redesignAuditReadGroups(t, emptyCtx)
		if len(emptyGroups) != 2 || emptyGroups[0].Key != "user" || emptyGroups[0].Empty != "None" ||
			len(emptyGroups[0].Rows) != 0 || emptyGroups[1].Key != "agent" || emptyGroups[1].Empty != "None" ||
			len(emptyGroups[1].Rows) != 0 {
			t.Errorf("empty groups = %+v, want user and agent None", emptyGroups)
		}
		redesignAuditClickFilter(t, emptyCtx, "anomaly_dismissal")
		if groups := redesignAuditReadGroups(t, emptyCtx); len(groups) != 1 ||
			groups[0].Key != "anomaly_dismissal" || groups[0].Title != "Anomaly dismissals" ||
			groups[0].Empty != "None" || len(groups[0].Rows) != 0 {
			t.Errorf("empty dismissals group = %+v", groups)
		}
		assertRedesignClean(t, emptyCtx)
	})

	t.Run("dismissal batches, filter round trip and refresh", func(t *testing.T) {
		ctx, dashboardRequests := openRedesignAuditPage(t, redesignAuditDismissalFixture(), "/?view=audit")

		controls := redesignAuditReadControls(t, ctx)
		if controls.Corrected != "1 corrected" {
			t.Errorf("dismissal controls aside = %+v", controls)
		}
		wantButtons := []redesignAuditFilterButton{
			{"decision-filter:all", "decision-filter:all", "true", "All", "30"},
			{"decision-filter:user", "decision-filter:user", "false", "User", "0"},
			{"decision-filter:agent", "decision-filter:agent", "false", "Agent", "0"},
			{"decision-filter:anomaly_dismissal", "decision-filter:anomaly_dismissal", "false", "Dismissals", "30"},
		}
		if !slices.Equal(controls.Buttons, wantButtons) {
			t.Errorf("dismissal filters = %+v, want %+v", controls.Buttons, wantButtons)
		}
		groups := redesignAuditReadGroups(t, ctx)
		if len(groups) != 2 || groups[0].Key != "user" || groups[0].Empty != "None" ||
			groups[1].Key != "agent" || groups[1].Empty != "None" {
			t.Errorf("all groups with dismissals folded = %+v, want empty user and agent only", groups)
		}
		fold := redesignAuditReadDismissalsFold(t, ctx)
		if !fold.Found || fold.Open || fold.StateKey != "decisions:dismissals" ||
			fold.RenderKey != "disclosure:decisions:dismissals" ||
			fold.FocusKey != "disclosure:decisions:dismissals" ||
			fold.Title != "Anomaly dismissals" || fold.Count != "30" ||
			fold.Note != "in 7 batches by time and reason" {
			t.Errorf("dismissals fold = %+v", fold)
		}
		if pager := redesignAuditReadDismissalsPager(t, ctx, "fold"); pager.Found {
			t.Errorf("fold pager before opening = %+v, want none", pager)
		}
		if rows := redesignAuditReadDismissalList(t, ctx, "fold"); len(rows) != 0 {
			t.Errorf("fold entries before opening = %+v, want lazy empty", rows)
		}

		const (
			b3Key = "dismissal:2026-12-20T11:55:00Z|"
			b1Key = "dismissal:2026-12-20T11:50:00Z|known upstream"
			b2Key = "dismissal:2026-12-20T11:50:00Z|rule mismatch"
			eKey  = "dismissal:2026-12-20T11:50:00Z|single at same time"
			cKey  = "dismissal:2026-12-20T11:45:00Z|single reason"
			b4Key = "dismissal:2026-12-20T11:40:00Z|known upstream"
			b5Key = "dismissal:2026-12-20T11:30:00Z|bulk dismiss"
		)
		wantEntries := []struct {
			key          string
			question     string
			choice       string
			choiceTitle  string
			timeText     string
			timeTitle    string
			timeDatetime string
			project      string
			batch        bool
		}{
			{b3Key, "2 dismissals · 0 anomalies", "No reason", "No reason", "5m ago", redesignAuditAbs1155, "2026-12-20T11:55:00.000Z", "", true},
			{b1Key, "2 dismissals · 3 anomalies", "known upstream", "known upstream", "10m ago", redesignAuditAbs1150, "2026-12-20T11:50:00.000Z", "", true},
			{b2Key, "2 dismissals · 2 anomalies", "rule mismatch", "rule mismatch", "10m ago", redesignAuditAbs1150, "2026-12-20T11:50:00.000Z", "", true},
			{eKey, "1 dismissal · 1 anomaly", "single at same time", "single at same time", "10m ago", redesignAuditAbs1150, "2026-12-20T11:50:00.000Z", "", true},
			{cKey, "1 dismissal · 1 anomaly", "single reason", "single reason", "15m ago", redesignAuditAbs1145, "2026-12-20T11:45:00.000Z", "", true},
			{b4Key, "2 dismissals · 1 anomaly", "known upstream", "known upstream", "20m ago", redesignAuditAbs1140, "2026-12-20T11:40:00.000Z", "", true},
			{b5Key, "20 dismissals · 20 anomalies", "bulk dismiss", "bulk dismiss", "30m ago", redesignAuditAbs1130, "2026-12-20T11:30:00.000Z", "", true},
		}
		checkEntries := func(label string, entries []redesignAuditDismissalEntryView, wantOpen map[string]bool) {
			t.Helper()
			if len(entries) != len(wantEntries) {
				t.Fatalf("%s entries = %d, want %d: %+v", label, len(entries), len(wantEntries), entries)
			}
			for i, want := range wantEntries {
				got := entries[i]
				if got.Key != want.key || got.Batch != want.batch || got.Question != want.question ||
					got.Choice != want.choice || got.ChoiceTitle != want.choiceTitle ||
					got.TimeText != want.timeText || got.TimeTitle != want.timeTitle ||
					got.TimeDatetime != want.timeDatetime || got.Project != want.project ||
					got.RenderKey != "disclosure:"+want.key || got.FocusKey != "disclosure:"+want.key ||
					got.CorrectedText != "" {
					t.Errorf("%s entry %d = %+v, want %+v", label, i, got, want)
				}
				wantOpenState, ok := wantOpen[want.key]
				if !ok {
					wantOpenState = false
				}
				if got.Open != wantOpenState {
					t.Errorf("%s entry %s open = %t, want %t", label, want.key, got.Open, wantOpenState)
				}
			}
		}

		redesignAuditClickSummary(t, ctx, "decisions:dismissals")
		redesignAuditWaitDismissalEntries(t, ctx, "fold", 7)
		fold = redesignAuditReadDismissalsFold(t, ctx)
		if !fold.Found || !fold.Open {
			t.Errorf("dismissals fold after opening = %+v, want open", fold)
		}
		entries := redesignAuditReadDismissalList(t, ctx, "fold")
		checkEntries("fold", entries, nil)
		if pager := redesignAuditReadDismissalsPager(t, ctx, "fold"); pager.Found {
			t.Errorf("fold pager with 7 entries = %+v, want none", pager)
		}

		redesignAuditClickSummary(t, ctx, b1Key)
		redesignAuditWaitBatchMembers(t, ctx, b1Key, 2)
		members := redesignAuditReadBatchMembers(t, ctx, b1Key)
		if !members.Found || !members.Open || members.RenderKey != "disclosure:"+b1Key ||
			members.FocusKey != "disclosure:"+b1Key ||
			!slices.Equal(members.Keys, []string{"decision:example/app:10", "decision:example/app:30"}) ||
			members.HasPager {
			t.Errorf("known upstream batch members = %+v", members)
		}
		row10 := redesignAuditReadRow(t, ctx, "decision:example/app:10")
		if row10.Open || row10.Question != "Dismiss anomaly 10" || row10.Choice != "Chose Dismiss" ||
			row10.CategoryText != "Anomaly dismissal" || row10.CategoryKey != "anomaly_dismissal" ||
			row10.ProjectText != "example/app" ||
			row10.TimeText != "10m ago" || row10.TimeTitle != redesignAuditAbs1150 ||
			!strings.Contains(row10.CorrectedText, "Corrected") ||
			!strings.Contains(row10.CorrectedText, "5m ago") ||
			row10.CorrectedTitle != "Corrected "+redesignAuditAbs1155 ||
			row10.CorrectedTimeText != "5m ago" ||
			row10.CorrectedTimeTitle != redesignAuditAbs1155 ||
			row10.CorrectedTimeDatetime != "2026-12-20T11:55:00.000Z" {
			t.Errorf("corrected batch member 10 = %+v", row10)
		}
		row30 := redesignAuditReadRow(t, ctx, "decision:example/app:30")
		if row30.Open || row30.Question != "Dismiss anomaly 30" || row30.Choice != "Chose Dismiss" ||
			row30.CorrectedText != "" || row30.TimeText != "10m ago" {
			t.Errorf("uncorrected batch member 30 = %+v", row30)
		}
		if entries = redesignAuditReadDismissalList(t, ctx, "fold"); !entries[1].Open ||
			entries[2].Open || entries[3].Open || entries[4].Open || entries[5].Open || entries[6].Open {
			t.Errorf("opening known upstream batch changed other entries: %+v", entries)
		}

		redesignAuditClickSummary(t, ctx, "decision:example/app:10")
		redesignAuditWaitSummaryOpen(t, ctx, "decision:example/app:10")
		if redesignAuditReadRow(t, ctx, "decision:example/app:30").Open {
			t.Error("opening member 10 opened member 30")
		}
		details10 := redesignAuditReadDetails(t, ctx, "decision:example/app:10")
		labels10, rows10 := redesignAuditDetailMap(t, details10)
		if !slices.Equal(labels10, []string{
			"Choice", "Reason", "Source", "Decided by", "Recorded",
		}) || rows10["Reason"].Value != "known upstream" || rows10["Recorded"].Value != redesignAuditAbs1150+" by architect-a" {
			t.Errorf("batch member 10 details = labels %v rows %+v", labels10, rows10)
		}

		redesignAuditClickSummary(t, ctx, b5Key)
		redesignAuditWaitBatchMembers(t, ctx, b5Key, 15)
		members = redesignAuditReadBatchMembers(t, ctx, b5Key)
		bulkFirst := make([]string, 15)
		for i := range bulkFirst {
			bulkFirst[i] = fmt.Sprintf("decision:example/app:%d", 100+i)
		}
		if !slices.Equal(members.Keys, bulkFirst) || !members.HasPager ||
			members.PagerKey != "pager:"+b5Key ||
			!slices.Equal(members.PagerSpans, []string{"Show 5 more", "5 not shown"}) {
			t.Errorf("bulk batch first page = %+v, want first 15 members with pager", members)
		}
		redesignAuditClickFocusKey(t, ctx, "pager:"+b5Key)
		redesignAuditWaitBatchMembers(t, ctx, b5Key, 20)
		members = redesignAuditReadBatchMembers(t, ctx, b5Key)
		bulkAll := make([]string, 20)
		for i := range bulkAll {
			bulkAll[i] = fmt.Sprintf("decision:example/app:%d", 100+i)
		}
		if !slices.Equal(members.Keys, bulkAll) || members.HasPager {
			t.Errorf("bulk batch after paging = %+v, want all 20 members with no pager", members)
		}

		wantOpen := map[string]bool{
			b1Key: true,
			b2Key: false,
			b3Key: false,
			eKey:  false,
			cKey:  false,
			b4Key: false,
			b5Key: true,
		}
		redesignAuditClickFilter(t, ctx, "anomaly_dismissal")
		redesignAuditWaitDismissalEntries(t, ctx, "direct", 7)
		if directFold := redesignAuditReadDismissalsFold(t, ctx); directFold.Found {
			t.Errorf("direct dismissals filter rendered fold = %+v, want none", directFold)
		}
		groups = redesignAuditReadGroups(t, ctx)
		if len(groups) != 1 || groups[0].Key != "anomaly_dismissal" ||
			groups[0].Title != "Anomaly dismissals" || groups[0].Count != "30" ||
			groups[0].Note != "in 7 batches by time and reason" || groups[0].Empty != "" {
			t.Errorf("direct dismissals group = %+v", groups)
		}
		directEntries := redesignAuditReadDismissalList(t, ctx, "direct")
		checkEntries("direct", directEntries, wantOpen)
		if !redesignAuditReadRow(t, ctx, "decision:example/app:10").Open ||
			redesignAuditReadRow(t, ctx, "decision:example/app:30").Open {
			t.Error("direct dismissals filter lost member 10 open state or opened member 30")
		}
		if members = redesignAuditReadBatchMembers(t, ctx, b5Key); len(members.Keys) != 20 || members.HasPager {
			t.Errorf("direct dismissals filter lost bulk batch paging state: %+v", members)
		}
		if pager := redesignAuditReadDismissalsPager(t, ctx, "direct"); pager.Found {
			t.Errorf("direct dismissals pager with 7 entries = %+v, want none", pager)
		}

		redesignAuditClickFilter(t, ctx, "all")
		redesignAuditWaitDismissalEntries(t, ctx, "fold", 7)
		fold = redesignAuditReadDismissalsFold(t, ctx)
		if !fold.Found || !fold.Open || fold.Title != "Anomaly dismissals" ||
			fold.Count != "30" || fold.Note != "in 7 batches by time and reason" {
			t.Errorf("fold after returning to All = %+v, want open and preserved", fold)
		}
		foldCount := homepageEval[int](t, ctx, `document.querySelectorAll('#decisions details[data-state-key="decisions:dismissals"]').length`)
		if foldCount != 1 {
			t.Errorf("fold count in All = %d, want 1", foldCount)
		}
		entries = redesignAuditReadDismissalList(t, ctx, "fold")
		checkEntries("fold after filter round trip", entries, wantOpen)
		if !redesignAuditReadRow(t, ctx, "decision:example/app:10").Open ||
			redesignAuditReadRow(t, ctx, "decision:example/app:30").Open {
			t.Error("returning to All lost member 10 open state or opened member 30")
		}
		if members = redesignAuditReadBatchMembers(t, ctx, b5Key); len(members.Keys) != 20 || members.HasPager {
			t.Errorf("returning to All lost bulk batch paging state: %+v", members)
		}

		redesignAuditClickSummary(t, ctx, b2Key)
		redesignAuditWaitBatchMembers(t, ctx, b2Key, 2)
		members = redesignAuditReadBatchMembers(t, ctx, b2Key)
		if !slices.Equal(members.Keys, []string{"decision:example/app:15", "decision:example/app:5"}) {
			t.Errorf("rule mismatch batch members = %+v", members)
		}
		redesignAuditClickSummary(t, ctx, cKey)
		redesignAuditWaitBatchMembers(t, ctx, cKey, 1)
		if members = redesignAuditReadBatchMembers(t, ctx, cKey); !members.Open ||
			!slices.Equal(members.Keys, []string{"decision:example/app:40"}) || members.HasPager {
			t.Errorf("the one-dismissal batch = %+v, want it open with its decision", members)
		}
		if !slices.Equal(redesignAuditDismissalKeys(redesignAuditReadDismissalList(t, ctx, "fold")), []string{
			b3Key, b1Key, b2Key, eKey, cKey, b4Key, b5Key,
		}) {
			t.Error("opening batches changed dismissal entry order")
		}

		redesignAuditClickFilter(t, ctx, "anomaly_dismissal")
		redesignAuditWaitDismissalEntries(t, ctx, "direct", 7)
		beforeRefreshRequests := dashboardRequests.Load()
		redesignAuditRefreshNow(t, ctx)
		redesignAuditWaitDismissalEntries(t, ctx, "direct", 7)
		if dashboardRequests.Load() <= beforeRefreshRequests {
			t.Error("refresh did not hit the dashboard endpoint")
		}
		if controls = redesignAuditReadControls(t, ctx); controls.Buttons[0].Pressed != "false" ||
			controls.Buttons[3].Pressed != "true" {
			t.Errorf("refresh changed filter selection = %+v", controls.Buttons)
		}
		if fold = redesignAuditReadDismissalsFold(t, ctx); fold.Found {
			t.Errorf("refresh on Dismissals filter rendered fold = %+v", fold)
		}
		afterRefreshOpen := map[string]bool{
			b1Key: true, b2Key: true, b3Key: false, eKey: false, cKey: true, b4Key: false, b5Key: true,
		}
		checkEntries("direct after refresh", redesignAuditReadDismissalList(t, ctx, "direct"), afterRefreshOpen)
		if !redesignAuditReadRow(t, ctx, "decision:example/app:10").Open ||
			redesignAuditReadRow(t, ctx, "decision:example/app:30").Open {
			t.Error("refresh lost member 10 open state or opened member 30")
		}
		if members = redesignAuditReadBatchMembers(t, ctx, b5Key); len(members.Keys) != 20 || members.HasPager {
			t.Errorf("refresh lost bulk batch paging state: %+v", members)
		}
		if members = redesignAuditReadBatchMembers(t, ctx, b2Key); !slices.Equal(members.Keys,
			[]string{"decision:example/app:15", "decision:example/app:5"}) {
			t.Errorf("refresh lost B2 open members: %+v", members)
		}
		redesignAuditClickFilter(t, ctx, "all")
		redesignAuditWaitDismissalEntries(t, ctx, "fold", 7)
		if fold = redesignAuditReadDismissalsFold(t, ctx); !fold.Found || !fold.Open {
			t.Errorf("fold after refresh and returning to All = %+v, want open preserved", fold)
		}
		checkEntries("fold after refresh", redesignAuditReadDismissalList(t, ctx, "fold"), afterRefreshOpen)
		assertRedesignClean(t, ctx)
	})

	t.Run("dismissal merge boundaries and id ordering", func(t *testing.T) {
		ctx, _ := openRedesignAuditPage(t, redesignAuditDismissalBoundaryFixture(), "/?view=audit")
		fold := redesignAuditReadDismissalsFold(t, ctx)
		if !fold.Found || fold.Count != "8" || fold.Note != "in 5 batches by time and reason" {
			t.Errorf("boundary fold = %+v", fold)
		}
		redesignAuditClickSummary(t, ctx, "decisions:dismissals")
		redesignAuditWaitDismissalEntries(t, ctx, "fold", 5)
		entries := redesignAuditReadDismissalList(t, ctx, "fold")
		const (
			at1151Key = "dismissal:2026-12-20T11:51:00Z|same reason"
			single40  = "dismissal:2026-12-20T11:50:00Z|Same reason"
			atOffset  = "dismissal:2026-12-20T03:50:00-08:00|same reason"
			at1150Key = "dismissal:2026-12-20T11:50:00Z|same reason"
			single30  = "dismissal:2026-12-20T11:50:00Z|same reason "
		)
		if got := redesignAuditDismissalKeys(entries); !slices.Equal(got, []string{
			at1151Key, single40, atOffset, at1150Key, single30,
		}) {
			t.Fatalf("boundary entry order = %v", got)
		}
		wantBoundary := []struct {
			question  string
			choice    string
			timeText  string
			timeTitle string
			timeDate  string
			batch     bool
		}{
			{"2 dismissals · 2 anomalies", "same reason", "9m ago", "2026-12-20 11:51:00 UTC+00:00", "2026-12-20T11:51:00.000Z", true},
			{"1 dismissal · 1 anomaly", "Same reason", "10m ago", redesignAuditAbs1150, "2026-12-20T11:50:00.000Z", true},
			{"2 dismissals · 2 anomalies", "same reason", "10m ago", redesignAuditAbs1150, "2026-12-20T11:50:00.000Z", true},
			{"2 dismissals · 2 anomalies", "same reason", "10m ago", redesignAuditAbs1150, "2026-12-20T11:50:00.000Z", true},
			{"1 dismissal · 1 anomaly", "same reason ", "10m ago", redesignAuditAbs1150, "2026-12-20T11:50:00.000Z", true},
		}
		for i, want := range wantBoundary {
			got := entries[i]
			if got.Batch != want.batch || got.Question != want.question || got.Choice != want.choice ||
				got.TimeText != want.timeText || got.TimeTitle != want.timeTitle ||
				got.TimeDatetime != want.timeDate || got.Open {
				t.Errorf("boundary entry %d = %+v, want %+v", i, got, want)
			}
		}

		redesignAuditClickSummary(t, ctx, atOffset)
		redesignAuditWaitBatchMembers(t, ctx, atOffset, 2)
		if members := redesignAuditReadBatchMembers(t, ctx, atOffset); !slices.Equal(members.Keys,
			[]string{"decision:example/app:10", "decision:example/app:11"}) ||
			members.RenderKey != "disclosure:"+atOffset {
			t.Errorf("offset batch members = %+v, want raw at boundary kept separate", members)
		}
		redesignAuditClickSummary(t, ctx, at1150Key)
		redesignAuditWaitBatchMembers(t, ctx, at1150Key, 2)
		if members := redesignAuditReadBatchMembers(t, ctx, at1150Key); !slices.Equal(members.Keys,
			[]string{"decision:example/app:20", "decision:example/app:21"}) {
			t.Errorf("utc batch members = %+v, want no merge across raw at strings", members)
		}
		if members := redesignAuditReadBatchMembers(t, ctx, at1151Key); len(members.Keys) != 0 {
			t.Errorf("11:51 batch unexpectedly built = %+v", members)
		}

		redesignAuditClickSummary(t, ctx, single40)
		redesignAuditWaitBatchMembers(t, ctx, single40, 1)
		redesignAuditClickSummary(t, ctx, "decision:example/app:40")
		_, rows40 := redesignAuditDetailMap(t, redesignAuditReadDetails(t, ctx, "decision:example/app:40"))
		if rows40["Reason"].Value != "Same reason" {
			t.Errorf("single 40 reason = %q, want raw case preserved", rows40["Reason"].Value)
		}
		redesignAuditClickSummary(t, ctx, single30)
		redesignAuditWaitBatchMembers(t, ctx, single30, 1)
		redesignAuditClickSummary(t, ctx, "decision:example/app:30")
		_, rows30 := redesignAuditDetailMap(t, redesignAuditReadDetails(t, ctx, "decision:example/app:30"))
		if rows30["Reason"].Value != "same reason " {
			t.Errorf("single 30 reason = %q, want raw trailing space preserved", rows30["Reason"].Value)
		}
		if dup := redesignAuditDuplicates(t, ctx); len(dup) != 0 {
			t.Errorf("boundary duplicate focus keys = %v", dup)
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("dismissal batch list and batch member pagination", func(t *testing.T) {
		raw, pagedKeys := redesignAuditDismissalPaginationFixture()
		longReason := redesignAuditLargeBatchReason()
		largeKey := "dismissal:2026-12-20T11:30:00Z|" + longReason
		raw["decisions"] = append(raw["decisions"].([]any), redesignAuditDismissalLargeBatchFixture()["decisions"].([]any)...)
		wantKeys := append([]string{largeKey}, pagedKeys...)
		ctx, _ := openRedesignAuditPage(t, raw, "/?view=audit")
		fold := redesignAuditReadDismissalsFold(t, ctx)
		if !fold.Found || fold.Count != "80" || fold.Note != "in 21 batches by time and reason" {
			t.Errorf("pagination fold = %+v", fold)
		}
		redesignAuditClickSummary(t, ctx, "decisions:dismissals")
		redesignAuditWaitDismissalEntries(t, ctx, "fold", 15)
		entries := redesignAuditReadDismissalList(t, ctx, "fold")
		if got := redesignAuditDismissalKeys(entries); !slices.Equal(got, wantKeys[:15]) {
			t.Errorf("pagination first page = %v, want %v", got, wantKeys[:15])
		}
		for i, entry := range entries {
			if !entry.Batch {
				t.Errorf("pagination entry %d = %+v, want every time and reason group as a batch", i, entry)
			}
		}
		if entries[0].Question != "50 dismissals · 50 anomalies" ||
			entries[0].Choice != longReason || entries[0].ChoiceTitle != longReason {
			t.Errorf("large batch entry = %+v", entries[0])
		}
		pager := redesignAuditReadDismissalsPager(t, ctx, "fold")
		if !pager.Found || pager.Key != "pager:decisions:batches" ||
			!slices.Equal(pager.Spans, []string{"Show 6 more", "6 not shown"}) {
			t.Errorf("pagination pager = %+v", pager)
		}
		redesignAuditClickFocusKey(t, ctx, "pager:decisions:batches")
		redesignAuditWaitDismissalEntries(t, ctx, "fold", 21)
		if got := redesignAuditDismissalKeys(redesignAuditReadDismissalList(t, ctx, "fold")); !slices.Equal(got, wantKeys) {
			t.Errorf("pagination after click = %v, want %v", got, wantKeys)
		}
		if pager = redesignAuditReadDismissalsPager(t, ctx, "fold"); pager.Found {
			t.Errorf("pagination pager after all shown = %+v, want none", pager)
		}

		keysFor := func(start, end int) []string {
			keys := make([]string, 0, end-start)
			for i := start; i < end; i++ {
				keys = append(keys, fmt.Sprintf("decision:example/app:%d", i))
			}
			return keys
		}
		redesignAuditClickSummary(t, ctx, largeKey)
		redesignAuditWaitBatchMembers(t, ctx, largeKey, 15)
		members := redesignAuditReadBatchMembers(t, ctx, largeKey)
		if !slices.Equal(members.Keys, keysFor(700, 715)) || !members.HasPager ||
			members.PagerKey != "pager:"+largeKey ||
			!slices.Equal(members.PagerSpans, []string{"Show 30 more", "35 not shown"}) {
			t.Errorf("large batch first page = %+v", members)
		}
		redesignAuditClickFocusKey(t, ctx, "pager:"+largeKey)
		redesignAuditWaitBatchMembers(t, ctx, largeKey, 45)
		members = redesignAuditReadBatchMembers(t, ctx, largeKey)
		if !slices.Equal(members.Keys, keysFor(700, 745)) || !members.HasPager ||
			!slices.Equal(members.PagerSpans, []string{"Show 5 more", "5 not shown"}) {
			t.Errorf("large batch second page = %+v", members)
		}
		redesignAuditClickFocusKey(t, ctx, "pager:"+largeKey)
		redesignAuditWaitBatchMembers(t, ctx, largeKey, 50)
		members = redesignAuditReadBatchMembers(t, ctx, largeKey)
		if !slices.Equal(members.Keys, keysFor(700, 750)) || members.HasPager {
			t.Errorf("large batch after all shown = %+v", members)
		}
		assertRedesignClean(t, ctx)
	})
}

type redesignAuditConvergenceButtonView struct {
	Key      string `json:"key"`
	FocusKey string `json:"focusKey"`
	Label    string `json:"label"`
	Pressed  string `json:"pressed"`
}

type redesignAuditConvergenceKPIView struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type redesignAuditConvergenceRowView struct {
	RenderKey string `json:"renderKey"`
	KindText  string `json:"kindText"`
	Raised    string `json:"raised"`
	Fill      string `json:"fill"`
	Cleared   string `json:"cleared"`
	Dismissed string `json:"dismissed"`
	Recurring string `json:"recurring"`
}

type redesignAuditConvergenceView struct {
	Found       bool                                 `json:"found"`
	Title       string                               `json:"title"`
	Toolbar     bool                                 `json:"toolbar"`
	WindowLabel string                               `json:"windowLabel"`
	Buttons     []redesignAuditConvergenceButtonView `json:"buttons"`
	KPIs        []redesignAuditConvergenceKPIView    `json:"kpis"`
	Table       bool                                 `json:"table"`
	ScrollKey   string                               `json:"scrollKey"`
	ScrollAttr  string                               `json:"scrollAttr"`
	Headers     []string                             `json:"headers"`
	Rows        []redesignAuditConvergenceRowView    `json:"rows"`
	Empty       string                               `json:"empty"`
}

func redesignAuditReadConvergence(t *testing.T, ctx context.Context) redesignAuditConvergenceView {
	t.Helper()
	return homepageEval[redesignAuditConvergenceView](t, ctx, `(() => {
		const section = document.querySelector('#anomalies .anomaly-section[data-section="convergence"]');
		if (!section) return { found: false, buttons: [], kpis: [], headers: [], rows: [] };
		const toolbar = section.querySelector('.toolbar');
		const segmented = toolbar ? toolbar.querySelector('.segmented') : null;
		const tableScroll = section.querySelector('.table-scroll');
		const table = section.querySelector('table.grid-table');
		const rows = table
			? Array.from(table.querySelectorAll('tbody tr')).map((row) => {
				const cells = Array.from(row.querySelectorAll('td:not(.bar-cell)'));
				const barCell = row.querySelector('td.bar-cell');
				const bar = barCell ? barCell.querySelector('.bar') : null;
				return {
					renderKey: row.getAttribute('data-render-key') || '',
					kindText: row.querySelector('th') ? row.querySelector('th').textContent : '',
					raised: cells[0] ? cells[0].textContent : '',
					fill: bar ? bar.style.getPropertyValue('--fill') : '',
					cleared: cells[1] ? cells[1].textContent : '',
					dismissed: cells[2] ? cells[2].textContent : '',
					recurring: cells[3] ? cells[3].textContent : '',
				};
			})
			: [];
		return {
			found: true,
			title: section.querySelector('.section-title') ? section.querySelector('.section-title').textContent : '',
			toolbar: Boolean(toolbar),
			windowLabel: segmented ? (segmented.getAttribute('aria-label') || '') : '',
			buttons: segmented
				? Array.from(segmented.querySelectorAll('button')).map((button) => ({
					key: button.getAttribute('data-key') || '',
					focusKey: button.getAttribute('data-focus-key') || '',
					label: button.textContent || '',
					pressed: button.getAttribute('aria-pressed') || '',
				}))
				: [],
			kpis: Array.from(section.querySelectorAll('.kpis.kpis-compact .kpi')).map((kpi) => ({
				label: kpi.querySelector('.kpi-label') ? kpi.querySelector('.kpi-label').textContent : '',
				value: kpi.querySelector('.kpi-value') ? kpi.querySelector('.kpi-value').textContent : '',
			})),
			table: Boolean(table),
			scrollKey: tableScroll ? (tableScroll.getAttribute('data-scroll-key') || '') : '',
			scrollAttr: tableScroll ? (tableScroll.getAttribute('data-scroll') || '') : '',
			headers: table
				? Array.from(table.querySelectorAll('thead th')).map((cell) => cell.textContent)
				: [],
			rows,
			empty: section.querySelector('.empty') ? section.querySelector('.empty').textContent : '',
		};
	})()`)
}

type redesignAuditReasonRowView struct {
	RenderKey string `json:"renderKey"`
	Count     string `json:"count"`
	Text      string `json:"text"`
	Title     string `json:"title"`
	Kinds     string `json:"kinds"`
}

type redesignAuditReasonListView struct {
	Found     bool                         `json:"found"`
	Title     string                       `json:"title"`
	Count     string                       `json:"count"`
	Note      string                       `json:"note"`
	Empty     string                       `json:"empty"`
	ListFound bool                         `json:"listFound"`
	Rows      []redesignAuditReasonRowView `json:"rows"`
}

func redesignAuditReadReasonList(t *testing.T, ctx context.Context, key string) redesignAuditReasonListView {
	t.Helper()
	expr := fmt.Sprintf(`(() => {
		const section = document.querySelector('#anomalies .anomaly-section[data-section=%s]');
		if (!section) return { found: false, rows: [] };
		const heading = section.querySelector('.section-title');
		let title = '';
		if (heading) {
			for (const node of heading.childNodes) {
				if (node.nodeType === 3) title += node.textContent || '';
			}
			title = title.trim();
		}
		return {
			found: true,
			title,
			count: heading && heading.querySelector('.count') ? heading.querySelector('.count').textContent : '',
			note: heading && heading.querySelector('.muted') ? heading.querySelector('.muted').textContent : '',
			empty: section.querySelector('.empty') ? section.querySelector('.empty').textContent : '',
			listFound: Boolean(section.querySelector('ul.reasons')),
			rows: Array.from(section.querySelectorAll('ul.reasons li')).map((item) => {
				const reason = item.querySelector('.reason-text');
				return {
					renderKey: item.getAttribute('data-render-key') || '',
					count: item.querySelector('.count') ? item.querySelector('.count').textContent : '',
					text: reason ? reason.textContent : '',
					title: reason ? (reason.getAttribute('title') || '') : '',
					kinds: item.querySelector('.reason-kinds') ? item.querySelector('.reason-kinds').textContent : '',
				};
			}),
		};
	})()`, jsLiteral(key))
	return homepageEval[redesignAuditReasonListView](t, ctx, expr)
}

func redesignAuditWaitReasonRows(t *testing.T, ctx context.Context, key string, count int) {
	t.Helper()
	waitAppCondition(t, ctx, fmt.Sprintf(`document.querySelectorAll(
		'#anomalies .anomaly-section[data-section=%s] ul.reasons li').length === %d`,
		jsLiteral(key), count))
}

func redesignAuditSwitchChinese(t *testing.T, ctx context.Context) {
	t.Helper()
	redesignAuditClickFocusKey(t, ctx, "language:zh")
	waitAppCondition(t, ctx, `(() => {
		if ((document.documentElement.lang || '') !== 'zh-CN') return false;
		const title = document.querySelector('#anomalies h2');
		return Boolean(title && (title.textContent || '').trim().startsWith('Agent 异常'));
	})()`)
	settleAppFrames(t, ctx)
}

// TestRedesignAuditAnomalies checks the active anomaly groups, merged cards, retained fields and shelved changes.
func TestRedesignAuditAnomalies(t *testing.T) {
	t.Parallel()
	t.Run("panel, groups, merges and retained fields", func(t *testing.T) {
		ctx, _ := openRedesignAuditPage(t, redesignAuditAnomalyMainFixture(), "/?view=audit")

		view := redesignAuditReadAnomalyPanel(t, ctx)
		if view.Count != "14" || view.Aside != "handled by agent sessions, not by you" || view.Note != "" ||
			view.ActiveTitle != "Active now" || view.Empty != "" || view.NoticeFound {
			t.Errorf("anomaly panel = %+v, want the aside as the only explanation", view)
		}
		if view.PanelRender != "panel:anomalies" || view.ActiveRender != "anomaly:active" ||
			!slices.Equal(view.ChildOrder, []string{
				"header", "active", "convergence", "reasons", "signals",
			}) {
			t.Errorf("anomaly panel structure = %+v", view)
		}

		groups := redesignAuditReadAnomalyGroups(t, ctx)
		wantKeys := []string{
			"anomaly-group:example/app:rules-invalid:unassigned",
			"anomaly-group:example/app:content-incorrect:unassigned",
			"anomaly-group:example/app:overdue:architect,engineer-1",
			"anomaly-group:example/app:issue-unrecorded:architect",
			"anomaly-group:example/app:mystery-kind:architect",
			"anomaly-group:example/web:external-unreadable:ghost",
		}
		if len(groups) != len(wantKeys) {
			t.Fatalf("anomaly groups = %d, want %d: %+v", len(groups), len(wantKeys), groups)
		}
		for i, want := range wantKeys {
			if groups[i].StateKey != want {
				t.Errorf("anomaly group %d key = %q, want %q", i, groups[i].StateKey, want)
			}
		}
		wantGroups := []struct {
			project, kind, recipients, kindText, count, recipientsText, recipientsTone, ageText, ageTone string
			unassigned                                                                                   bool
		}{
			{"example/app", "rules-invalid", "unassigned", "invalid rules file", "1", "unassigned", "warn", "oldest stalled", "warn", true},
			{"example/app", "content-incorrect", "unassigned", "reported content incorrect", "1", "unassigned", "warn", "oldest unknown", "info", true},
			{"example/app", "overdue", "architect,engineer-1", "overdue", "4", "handled by architect, engineer-1", "", "oldest stalled", "warn", false},
			{"example/app", "issue-unrecorded", "architect", "issue not recorded", "4", "handled by architect", "", "oldest aging", "info", false},
			{"example/app", "mystery-kind", "architect", "mystery-kind", "2", "handled by architect", "", "oldest aging", "info", false},
			{"example/web", "external-unreadable", "ghost", "cannot read external system", "2", "handled by ghost", "", "oldest aging", "info", false},
		}
		for i, group := range groups {
			want := wantGroups[i]
			if group.Open || group.RenderKey != wantKeys[i] || group.FocusKey != "disclosure:"+wantKeys[i] ||
				group.Project != want.project || group.Kind != want.kind || group.Recipients != want.recipients ||
				group.ProjectBadge != want.project || group.ProjectTitle != want.project ||
				group.KindText != want.kindText || group.CountText != want.count ||
				group.RecipientsText != want.recipientsText || group.RecipientsTone != want.recipientsTone ||
				group.Unassigned != want.unassigned || group.UnassignedIcon != want.unassigned ||
				group.AgeText != want.ageText || group.AgeTone != want.ageTone {
				t.Errorf("anomaly group %d = %+v, want %+v", i, group, want)
			}
		}

		overdueKey := wantKeys[2]
		redesignAuditFocus(t, ctx, "disclosure:"+overdueKey)
		redesignAuditPressKey(t, ctx, " ")
		waitAppCondition(t, ctx, fmt.Sprintf(`(() => {
			const group = Array.from(document.querySelectorAll('#anomalies details.anomaly-group'))
				.find((node) => node.getAttribute('data-state-key') === %s);
			return Boolean(group && group.open);
		})()`, jsLiteral(overdueKey)))
		redesignAuditWaitAnomalyCards(t, ctx, overdueKey, 3)
		if group := redesignAuditReadAnomalyGroup(t, ctx, overdueKey); !group.Open {
			t.Errorf("keyboard opened overdue group = %+v", group)
		}

		cards := redesignAuditReadAnomalyCards(t, ctx, overdueKey)
		if len(cards) != 3 {
			t.Fatalf("overdue cards = %+v, want 3", cards)
		}
		if cards[0].ID != "7" || cards[1].ID != "11" || cards[2].ID != "13" ||
			cards[0].AnomalyIds != "7,10" || cards[1].AnomalyIds != "11" || cards[2].AnomalyIds != "13" {
			t.Errorf("overdue merge boundaries = ids %q/%q/%q anomaly-ids %q/%q/%q",
				cards[0].ID, cards[1].ID, cards[2].ID,
				cards[0].AnomalyIds, cards[1].AnomalyIds, cards[2].AnomalyIds)
		}
		firstCard := cards[0]
		if firstCard.Project != "example/app" || firstCard.ArticleRenderKey != "anomaly:example/app:7" ||
			firstCard.StateKey != "anomaly:example/app:7" || firstCard.DetailsRenderKey != "anomaly:example/app:7" ||
			firstCard.FocusKey != "disclosure:anomaly:example/app:7" || firstCard.Open {
			t.Errorf("merged card attributes = %+v", firstCard)
		}
		if firstCard.Description != "same duplicate" ||
			firstCard.ItemRefText != "app#17" || firstCard.ItemRefTitle != "example/app#17 Example unit" ||
			firstCard.ItemRefHref != "https://github.com/example/app/issues/17" {
			t.Errorf("merged card summary = %+v", firstCard)
		}
		if firstCard.Discovered != "discovered 2d 3h ago" || firstCard.DiscoveredText != "2d 3h ago" ||
			firstCard.DiscoveredTitle != "2026-12-18 09:00:00 UTC+00:00" ||
			firstCard.DiscoveredDatetime != "2026-12-18T09:00:00.000Z" {
			t.Errorf("merged card discovered = %+v", firstCard)
		}
		if firstCard.Recurrence != "recurred 2 times" || firstCard.Related != "3 related dismissals" ||
			firstCard.Merged != "2 identical anomalies" || firstCard.UnassignedNote != "" ||
			firstCard.Meta != "app#17 · discovered 2d 3h ago · recurred 2 times · 3 related dismissals · 2 identical anomalies" {
			t.Errorf("merged card meta line = %+v", firstCard)
		}
		if strings.Contains(firstCard.SummaryText, "handled by") || strings.Contains(firstCard.SummaryText, "Active") {
			t.Errorf("card summary repeats the group fields: %q", firstCard.SummaryText)
		}
		if cards[2].Item != "" || cards[2].Description != "same duplicate" ||
			cards[2].Merged != "" || cards[2].Related != "" ||
			cards[2].Meta != "discovered 2d 2h ago · first occurrence" {
			t.Errorf("no-item card merged across item boundary: %+v", cards[2])
		}
		if cards[1].Recurrence != "recurred 1 time" || cards[1].Related != "1 related dismissal" || cards[1].Merged != "" {
			t.Errorf("singleton card meta = %+v", cards[1])
		}

		redesignAuditClickSummary(t, ctx, firstCard.StateKey)
		firstDetails := redesignAuditReadAnomalyCardDetails(t, ctx, firstCard.StateKey)
		if !firstDetails.Found || !firstDetails.Open {
			t.Fatalf("merged card details not open: %+v", firstDetails)
		}
		firstLabels, firstRows := redesignAuditAnomalyDetailMap(firstDetails)
		wantLabels := []string{
			"Handled by", "Last recorded", "Age grade", "Next step",
			"Close when", "Related dismiss reason", "Improvement tracker",
		}
		if !slices.Equal(firstLabels, wantLabels) {
			t.Errorf("card detail labels = %v, want %v", firstLabels, wantLabels)
		}
		if firstRows["Handled by"].Value != "architect, engineer-1" ||
			firstRows["Handled by"].Class != "handled-by" {
			t.Errorf("Handled by row = %+v", firstRows["Handled by"])
		}
		if firstRows["Last recorded"].Value != "architect: 2026-12-20 11:30:00 UTC+00:00; engineer-1: Never" ||
			firstRows["Last recorded"].Class != "last-recorded" {
			t.Errorf("Last recorded row = %+v", firstRows["Last recorded"])
		}
		if firstRows["Age grade"].Value != "stalled" || firstRows["Age grade"].Age != "stalled" ||
			firstRows["Age grade"].Class != "age-grade" {
			t.Errorf("Age grade row = %+v", firstRows["Age grade"])
		}
		if firstRows["Next step"].Value != "Complete the expected event or report the blocker." ||
			firstRows["Close when"].Value != "The expected event is recorded or the item ends." {
			t.Errorf("overdue actions = %+v / %+v", firstRows["Next step"], firstRows["Close when"])
		}
		if firstRows["Related dismiss reason"].Value != "top reason" ||
			firstRows["Improvement tracker"].Value != `Rule improvement candidate: reason "candidate high" dismissed 2 times` {
			t.Errorf("merged card retained fields = %+v", firstRows)
		}

		redesignAuditClickSummary(t, ctx, cards[1].StateKey)
		card11Details := redesignAuditReadAnomalyCardDetails(t, ctx, cards[1].StateKey)
		_, card11Rows := redesignAuditAnomalyDetailMap(card11Details)
		if card11Rows["Related dismiss reason"].Value != "transient" ||
			card11Rows["Improvement tracker"].Value != `Rule improvement candidate: reason "noise" dismissed 1 time` {
			t.Errorf("singleton retained fields = %+v", card11Rows)
		}
		redesignAuditClickSummary(t, ctx, cards[2].StateKey)
		card13Details := redesignAuditReadAnomalyCardDetails(t, ctx, cards[2].StateKey)
		_, card13Rows := redesignAuditAnomalyDetailMap(card13Details)
		if card13Rows["Related dismiss reason"].Value != "None" ||
			card13Rows["Improvement tracker"].Value != "No repeated dismissal signal." {
			t.Errorf("no-item card fallbacks = %+v", card13Rows)
		}

		issueKey := wantKeys[3]
		redesignAuditClickSummary(t, ctx, issueKey)
		redesignAuditWaitAnomalyCards(t, ctx, issueKey, 3)
		issueCards := redesignAuditReadAnomalyCards(t, ctx, issueKey)
		if len(issueCards) != 3 || issueCards[0].ID != "30" || issueCards[1].ID != "31" ||
			issueCards[2].ID != "41" || issueCards[0].UnassignedNote != "" {
			t.Fatalf("issue cards order = %+v, want the response order 30, 31, 41 as in the demo, not oldest first", issueCards)
		}
		if issueCards[2].AnomalyIds != "41,42" ||
			issueCards[2].DiscoveredDatetime != "2026-12-20T09:00:00.000Z" ||
			issueCards[2].Recurrence != "recurred 2 times" ||
			issueCards[2].Related != "1 related dismissal" || issueCards[2].Merged != "2 identical anomalies" {
			t.Errorf("tie merge card = %+v", issueCards)
		}
		redesignAuditClickSummary(t, ctx, issueCards[2].StateKey)
		issueTieDetails := redesignAuditReadAnomalyCardDetails(t, ctx, issueCards[2].StateKey)
		_, issueTieRows := redesignAuditAnomalyDetailMap(issueTieDetails)
		if issueTieRows["Age grade"].Value != "aging" || issueTieRows["Age grade"].Age != "aging" ||
			issueTieRows["Related dismiss reason"].Value != "tie A" ||
			issueTieRows["Improvement tracker"].Value != `Rule improvement candidate: reason "cand A" dismissed 1 time` {
			t.Errorf("tie selection rows = %+v", issueTieRows)
		}
		redesignAuditClickSummary(t, ctx, issueCards[0].StateKey)
		freshDetails := redesignAuditReadAnomalyCardDetails(t, ctx, issueCards[0].StateKey)
		_, freshRows := redesignAuditAnomalyDetailMap(freshDetails)
		if freshRows["Age grade"].Value != "fresh" || freshRows["Age grade"].Age != "fresh" {
			t.Errorf("fresh card age = %+v", freshRows["Age grade"])
		}

		unassignedKey := wantKeys[1]
		redesignAuditClickSummary(t, ctx, unassignedKey)
		redesignAuditWaitAnomalyCards(t, ctx, unassignedKey, 1)
		unassignedCards := redesignAuditReadAnomalyCards(t, ctx, unassignedKey)
		if len(unassignedCards) != 1 {
			t.Fatalf("unassigned cards = %+v", unassignedCards)
		}
		unassignedCard := unassignedCards[0]
		if unassignedCard.ID != "21" ||
			unassignedCard.Description != `<img src=x onerror="alert(1)"> Bad content` ||
			unassignedCard.UnassignedNote != "Assign an owner or assignee session to handle it." ||
			unassignedCard.UnassignedNoteTone != "warn" {
			t.Errorf("unassigned HTML card summary = %+v", unassignedCard)
		}
		if strings.Count(unassignedCard.SummaryText, "nassigned") != 0 {
			t.Errorf("unassigned card summary repeats the group's unassigned label: %q", unassignedCard.SummaryText)
		}
		if unassignedCard.Discovered != "Discovery time unknown" ||
			unassignedCard.DiscoveredText != "" || unassignedCard.DiscoveredTitle != "" ||
			unassignedCard.DiscoveredDatetime != "" || unassignedCard.Related != "" ||
			unassignedCard.Meta != "Discovery time unknown · first occurrence" {
			t.Errorf("invalid time card summary = %+v", unassignedCard)
		}
		injectedAnomalyElements := homepageEval[int](t, ctx, `document.querySelectorAll('#anomalies img, #anomalies script').length`)
		if injectedAnomalyElements != 0 {
			t.Errorf("anomaly HTML text created %d DOM elements, want 0", injectedAnomalyElements)
		}
		redesignAuditClickSummary(t, ctx, unassignedCard.StateKey)
		unassignedDetails := redesignAuditReadAnomalyCardDetails(t, ctx, unassignedCard.StateKey)
		_, unassignedRows := redesignAuditAnomalyDetailMap(unassignedDetails)
		if unassignedRows["Handled by"].Value != "None" ||
			unassignedRows["Last recorded"].Value != "None" ||
			unassignedRows["Age grade"].Value != "unknown" ||
			unassignedRows["Age grade"].Age != "unknown" ||
			unassignedRows["Next step"].Value != "Assign an owner or assignee session to handle it." ||
			unassignedRows["Close when"].Value != "The reported content matches the ledger." ||
			unassignedRows["Related dismiss reason"].Value != "None" ||
			unassignedRows["Improvement tracker"].Value != "No repeated dismissal signal." {
			t.Errorf("unassigned card details = %+v", unassignedRows)
		}

		rulesKey := wantKeys[0]
		redesignAuditClickSummary(t, ctx, rulesKey)
		redesignAuditWaitAnomalyCards(t, ctx, rulesKey, 1)
		rulesCards := redesignAuditReadAnomalyCards(t, ctx, rulesKey)
		if len(rulesCards) != 1 || rulesCards[0].ID != "20" || rulesCards[0].Description != "Rules are invalid" ||
			rulesCards[0].UnassignedNote != "Assign an owner or assignee session to handle it." {
			t.Errorf("rules-invalid card = %+v", rulesCards)
		}
		redesignAuditClickSummary(t, ctx, rulesCards[0].StateKey)
		rulesDetails := redesignAuditReadAnomalyCardDetails(t, ctx, rulesCards[0].StateKey)
		_, rulesRows := redesignAuditAnomalyDetailMap(rulesDetails)
		if rulesRows["Next step"].Value != "Assign an owner or assignee session to handle it." ||
			rulesRows["Close when"].Value != "The rules file parses and validates." {
			t.Errorf("rules-invalid actions = %+v", rulesRows)
		}

		unknownKey := wantKeys[4]
		redesignAuditClickSummary(t, ctx, unknownKey)
		redesignAuditWaitAnomalyCards(t, ctx, unknownKey, 2)
		unknownCards := redesignAuditReadAnomalyCards(t, ctx, unknownKey)
		if len(unknownCards) != 2 || unknownCards[0].ID != "23" || unknownCards[0].Description != "Mystery" {
			t.Errorf("unknown kind cards = %+v", unknownCards)
		}
		redesignAuditClickSummary(t, ctx, unknownCards[0].StateKey)
		unknownDetails := redesignAuditReadAnomalyCardDetails(t, ctx, unknownCards[0].StateKey)
		_, unknownRows := redesignAuditAnomalyDetailMap(unknownDetails)
		if unknownRows["Next step"].Value != "Have the responsible session inspect the anomaly." ||
			unknownRows["Close when"].Value != "The anomaly clears or is dismissed with a reason." {
			t.Errorf("unknown kind actions = %+v", unknownRows)
		}

		externalKey := wantKeys[5]
		redesignAuditClickSummary(t, ctx, externalKey)
		redesignAuditWaitAnomalyCards(t, ctx, externalKey, 2)
		externalCards := redesignAuditReadAnomalyCards(t, ctx, externalKey)
		if len(externalCards) != 2 || externalCards[0].ID != "35" || externalCards[0].Description != "Cannot read 1" {
			t.Errorf("external-unreadable cards = %+v", externalCards)
		}
		redesignAuditClickSummary(t, ctx, externalCards[0].StateKey)
		externalDetails := redesignAuditReadAnomalyCardDetails(t, ctx, externalCards[0].StateKey)
		_, externalRows := redesignAuditAnomalyDetailMap(externalDetails)
		if externalRows["Last recorded"].Value != "ghost: Activity unknown" ||
			externalRows["Next step"].Value != "Restore external access or check credentials." ||
			externalRows["Close when"].Value != "The external source becomes readable." {
			t.Errorf("external-unreadable details = %+v", externalRows)
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("group and card paging and refresh", func(t *testing.T) {
		ctx, _ := openRedesignAuditPage(t, redesignAuditAnomalyPaginationFixture(), "/?view=audit")
		groups := redesignAuditReadAnomalyGroups(t, ctx)
		if len(groups) != 12 {
			t.Fatalf("initial groups = %d, want 12", len(groups))
		}
		bulkKey := "anomaly-group:example/app:overdue:architect"
		if groups[0].StateKey != bulkKey || groups[0].CountText != "45" {
			t.Errorf("first group = %+v, want 45-active bulk group", groups[0])
		}
		outerPager := redesignAuditReadPagerByFocus(t, ctx, "pager:anomaly-groups")
		if !outerPager.Found || !slices.Equal(outerPager.Spans, []string{"Show 24 more", "34 not shown"}) {
			t.Errorf("initial outer pager = %+v", outerPager)
		}

		redesignAuditClickFocusKey(t, ctx, "pager:anomaly-groups")
		redesignAuditWaitAnomalyGroups(t, ctx, 36)
		outerPager = redesignAuditReadPagerByFocus(t, ctx, "pager:anomaly-groups")
		if !outerPager.Found || !slices.Equal(outerPager.Spans, []string{"Show 10 more", "10 not shown"}) {
			t.Errorf("outer pager after 24 more = %+v", outerPager)
		}
		redesignAuditClickFocusKey(t, ctx, "pager:anomaly-groups")
		redesignAuditWaitAnomalyGroups(t, ctx, 46)
		if outerPager = redesignAuditReadPagerByFocus(t, ctx, "pager:anomaly-groups"); outerPager.Found {
			t.Errorf("outer pager remains after 46 groups: %+v", outerPager)
		}

		redesignAuditClickSummary(t, ctx, bulkKey)
		redesignAuditWaitAnomalyCards(t, ctx, bulkKey, 10)
		innerPagerKey := "pager:" + bulkKey
		innerPager := redesignAuditReadPagerByFocus(t, ctx, innerPagerKey)
		if !innerPager.Found || !slices.Equal(innerPager.Spans, []string{"Show 20 more", "35 not shown"}) {
			t.Errorf("initial inner pager = %+v", innerPager)
		}
		redesignAuditClickFocusKey(t, ctx, innerPagerKey)
		redesignAuditWaitAnomalyCards(t, ctx, bulkKey, 30)
		innerPager = redesignAuditReadPagerByFocus(t, ctx, innerPagerKey)
		if !innerPager.Found || !slices.Equal(innerPager.Spans, []string{"Show 15 more", "15 not shown"}) {
			t.Errorf("inner pager after 20 more = %+v", innerPager)
		}
		redesignAuditClickFocusKey(t, ctx, innerPagerKey)
		redesignAuditWaitAnomalyCards(t, ctx, bulkKey, 45)
		if innerPager = redesignAuditReadPagerByFocus(t, ctx, innerPagerKey); innerPager.Found {
			t.Errorf("inner pager remains after 45 cards: %+v", innerPager)
		}
		cards := redesignAuditReadAnomalyCards(t, ctx, bulkKey)
		if len(cards) != 45 || cards[0].ID != "500" || cards[44].ID != "544" {
			t.Errorf("bulk cards after full paging = %d first %q last %q",
				len(cards), cards[0].ID, cards[44].ID)
		}
		cardKey := "anomaly:example/app:500"
		redesignAuditClickSummary(t, ctx, cardKey)

		redesignAuditRefreshNow(t, ctx)
		redesignAuditWaitAnomalyGroups(t, ctx, 46)
		redesignAuditWaitAnomalyCards(t, ctx, bulkKey, 45)
		if group := redesignAuditReadAnomalyGroup(t, ctx, bulkKey); !group.Open {
			t.Errorf("bulk group closed after refresh: %+v", group)
		}
		afterCards := redesignAuditReadAnomalyCards(t, ctx, bulkKey)
		if len(afterCards) != 45 || !afterCards[0].Open {
			t.Errorf("after refresh cards = %d first open %t", len(afterCards), afterCards[0].Open)
		}
		if outerPager = redesignAuditReadPagerByFocus(t, ctx, "pager:anomaly-groups"); outerPager.Found {
			t.Errorf("outer pager returned after refresh: %+v", outerPager)
		}
		if innerPager = redesignAuditReadPagerByFocus(t, ctx, innerPagerKey); innerPager.Found {
			t.Errorf("inner pager returned after refresh: %+v", innerPager)
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("shelved notification changes", func(t *testing.T) {
		raw := redesignAuditAnomalyShelvedFixture()
		var current atomic.Value
		current.Store(redesignAuditPayloadBytes(t, raw))
		ctx, _ := openRedesignAuditBytesPage(t, func() []byte {
			return current.Load().([]byte)
		}, "/?view=audit")
		panel := redesignAuditReadAnomalyPanel(t, ctx)
		if panel.Count != "2" || !panel.NoticeFound || panel.NoticeTone != "warn" ||
			panel.NoticeTitle != "Shelved notification changes without a project (3)" ||
			!slices.Equal(panel.ChildOrder, []string{
				"header", "notice", "active", "convergence", "reasons", "signals",
			}) {
			t.Errorf("shelved panel = %+v", panel)
		}
		badge := homepageEval[struct {
			Text  string `json:"text"`
			Label string `json:"label"`
		}](t, ctx, `(() => {
			const badge = document.querySelector('#views [data-focus-key="nav:audit"] .badge');
			return {
				text: badge ? badge.textContent : '',
				label: badge ? (badge.getAttribute('aria-label') || '') : '',
			};
		})()`)
		if badge.Text != "2" || badge.Label != "2 anomalies" {
			t.Errorf("shelved tab badge = %+v, want active anomalies only", badge)
		}
		notice := redesignAuditReadShelvedNotice(t, ctx)
		if !notice.Found || notice.Tone != "warn" ||
			notice.Title != "Shelved notification changes without a project (3)" ||
			notice.InjectedElements != 0 || len(notice.Items) != 3 || notice.More != "" {
			t.Fatalf("shelved notice = %+v", notice)
		}
		notifyLine := "<b>notify</b> · sequence 4 · 0 failures · <script>alert(1)</script> · last failed 2026-12-20 11:30:00 UTC+00:00"
		ledgerLine := "ledger · sequence 2 · 3 failures · <img src=x onerror=alert(1)> & bad · last failed 2026-12-20 11:00:00 UTC+00:00"
		wantShelved := []redesignAuditShelvedChangeView{
			{"shelved:<b>notify</b>:4", "shelved:<b>notify</b>:4", notifyLine},
			{"shelved:ledger:2", "shelved:ledger:2", ledgerLine},
			{"shelved:train:1", "shelved:train:1", "train · sequence 1 · 1 failure · — · last failed —"},
		}
		if !slices.Equal(notice.Items, wantShelved) {
			t.Errorf("shelved lines = %+v, want %+v", notice.Items, wantShelved)
		}
		const ledgerKey = "shelved:ledger:2"
		ledgerToggle := redesignAuditReadShelvedToggle(t, ctx, ledgerKey)
		if ledgerToggle.Disclosures != 1 || ledgerToggle.StateKey != ledgerKey ||
			ledgerToggle.FocusKey != "disclosure:"+ledgerKey || ledgerToggle.Open ||
			ledgerToggle.Expanded != "false" || len(ledgerToggle.Rows) != 0 {
			t.Fatalf("closed shelved line = %+v, want one collapsed disclosure per change", ledgerToggle)
		}
		redesignAuditClickSummary(t, ctx, ledgerKey)
		ledgerToggle = redesignAuditReadShelvedToggle(t, ctx, ledgerKey)
		wantLedgerRows := []redesignAuditShelvedRowView{
			{"Source", "ledger", ""},
			{"Sequence", "2", ""},
			{"Failures", "3", ""},
			{"Last error", "<img src=x onerror=alert(1)> & bad", ""},
			{"First failed", "2h ago", "2026-12-20 10:00:00 UTC+00:00"},
			{"Last failed", "1h ago", "2026-12-20 11:00:00 UTC+00:00"},
		}
		if !ledgerToggle.Open || ledgerToggle.Expanded != "true" || !slices.Equal(ledgerToggle.Rows, wantLedgerRows) {
			t.Errorf("clicked shelved line = %+v, want rows %+v", ledgerToggle, wantLedgerRows)
		}
		const trainKey = "shelved:train:1"
		redesignAuditClickSummary(t, ctx, trainKey)
		trainToggle := redesignAuditReadShelvedToggle(t, ctx, trainKey)
		wantTrainRows := []redesignAuditShelvedRowView{
			{"Source", "train", ""},
			{"Sequence", "1", ""},
			{"Failures", "1", ""},
			{"Last error", "None", ""},
			{"First failed", "—", ""},
			{"Last failed", "—", ""},
		}
		if !trainToggle.Open || !slices.Equal(trainToggle.Rows, wantTrainRows) {
			t.Errorf("opened shelved line without times = %+v, want rows %+v", trainToggle, wantTrainRows)
		}
		if opened := redesignAuditReadShelvedNotice(t, ctx); opened.InjectedElements != 0 || len(opened.Items) != 3 ||
			!slices.Equal(opened.Items, wantShelved) {
			t.Errorf("opened shelved notice = %+v, want the same lines and no injected elements", opened)
		}
		if groups := redesignAuditReadAnomalyGroups(t, ctx); len(groups) != 2 {
			t.Errorf("shelved fixture active groups = %+v, want 2", groups)
		}

		many := make([]any, 0, 12)
		for i := 0; i < 12; i++ {
			many = append(many, map[string]any{
				"source": "github", "sequence": 88100 + i, "failures": 3,
				"last_error": "project not found", "first_failed_at": "2026-12-20T10:00:00Z",
				"last_failed_at": "2026-12-20T11:00:00Z",
			})
		}
		raw["shelved_changes"] = many
		current.Store(redesignAuditPayloadBytes(t, raw))
		redesignAuditRefreshNow(t, ctx)
		waitAppCondition(t, ctx, `document.querySelectorAll('#anomalies > .notice li.shelved-change').length === 10`)
		manyNotice := redesignAuditReadShelvedNotice(t, ctx)
		if !manyNotice.Found || len(manyNotice.Items) != 10 || manyNotice.More != "and 2 more" ||
			manyNotice.Title != "Shelved notification changes without a project (12)" ||
			manyNotice.Items[0].Text != "github · sequence 88100 · 3 failures · project not found · last failed 2026-12-20 11:00:00 UTC+00:00" ||
			manyNotice.Items[9].DataKey != "shelved:github:88109" {
			t.Errorf("twelve shelved changes = %+v, want the first 10 and \"and 2 more\"", manyNotice)
		}

		for _, step := range []struct {
			name    string
			shelved any
			present bool
		}{
			{"empty shelved_changes", []any{}, true},
			{"missing shelved_changes", nil, false},
		} {
			if step.present {
				raw["shelved_changes"] = step.shelved
			} else {
				delete(raw, "shelved_changes")
			}
			current.Store(redesignAuditPayloadBytes(t, raw))
			redesignAuditRefreshNow(t, ctx)
			waitAppCondition(t, ctx, `document.querySelector('#anomalies > .notice') === null`)
			if notice := redesignAuditReadShelvedNotice(t, ctx); notice.Found {
				t.Errorf("%s rendered notice: %+v", step.name, notice)
			}
			if panel := redesignAuditReadAnomalyPanel(t, ctx); panel.Count != "2" || panel.NoticeFound ||
				!slices.Equal(panel.ChildOrder, []string{"header", "active", "convergence", "reasons", "signals"}) {
				t.Errorf("%s panel = %+v", step.name, panel)
			}
			if groups := redesignAuditReadAnomalyGroups(t, ctx); len(groups) != 2 {
				t.Errorf("%s groups = %+v, want active groups retained", step.name, groups)
			}
		}
		assertRedesignClean(t, ctx)
	})
}

// redesignAuditAssertQuietPanel checks the panel without active anomalies: like
// the demo it keeps Active now, Convergence, Top dismiss reasons and Rule
// improvement signals, each with its own empty text. zeroWindows selects the
// summary with zeroed windows (window switch, four zero KPIs and an empty
// window) instead of a missing or malformed summary (no anomaly history).
func redesignAuditAssertQuietPanel(t *testing.T, ctx context.Context, name string, zeroWindows bool) {
	t.Helper()
	panel := redesignAuditReadAnomalyPanel(t, ctx)
	if panel.Count != "0" || panel.ActiveTitle != "Active now" || panel.Empty != "No active anomalies." ||
		!slices.Equal(panel.ChildOrder, []string{"header", "active", "convergence", "reasons", "signals"}) {
		t.Errorf("%s panel = %+v, want the four sections of the demo", name, panel)
	}
	convergence := redesignAuditReadConvergence(t, ctx)
	if zeroWindows {
		if !convergence.Found || convergence.Title != "Convergence" || !convergence.Toolbar || convergence.Table ||
			convergence.Empty != "No anomalies in this window." ||
			!slices.Equal(convergence.KPIs, []redesignAuditConvergenceKPIView{
				{"Raised", "0"}, {"Cleared", "0"}, {"Dismissed", "0"}, {"Recurring", "0"},
			}) {
			t.Errorf("%s convergence = %+v, want the window switch, four zeros and the empty window", name, convergence)
		}
	} else if !convergence.Found || convergence.Title != "Convergence" || convergence.Toolbar ||
		convergence.Table || len(convergence.KPIs) != 0 || convergence.Empty != "No anomaly history." {
		t.Errorf("%s convergence = %+v, want No anomaly history.", name, convergence)
	}
	reasons := redesignAuditReadReasonList(t, ctx, "reasons")
	if !reasons.Found || reasons.Title != "Top dismiss reasons" || reasons.Empty != "None" ||
		reasons.ListFound || len(reasons.Rows) != 0 {
		t.Errorf("%s reasons = %+v", name, reasons)
	}
	signals := redesignAuditReadReasonList(t, ctx, "signals")
	if !signals.Found || signals.Title != "Rule improvement signals" || signals.Count != "0" ||
		signals.Empty != "No repeated dismissal signal." || signals.ListFound || len(signals.Rows) != 0 {
		t.Errorf("%s signals = %+v", name, signals)
	}
}

// TestRedesignAuditConvergence checks the convergence windows, dismiss reasons, improvement signals and empty states.
func TestRedesignAuditConvergence(t *testing.T) {
	t.Parallel()
	t.Run("windows, KPIs, table, reasons and signals state", func(t *testing.T) {
		ctx, _ := openRedesignAuditPage(t, redesignAuditAnomalyConvergenceFixture(), "/?view=audit")
		beforeFetch := appFetch(t, ctx).Count
		beforeURL := homepageEval[string](t, ctx, `window.location.href`)

		panel := redesignAuditReadAnomalyPanel(t, ctx)
		if panel.Count != "1" || panel.Empty != "" ||
			!slices.Equal(panel.ChildOrder, []string{
				"header", "active", "convergence", "reasons", "signals",
			}) {
			t.Errorf("convergence panel = %+v", panel)
		}

		convergence := redesignAuditReadConvergence(t, ctx)
		if !convergence.Found || convergence.Title != "Convergence" ||
			!convergence.Toolbar || convergence.WindowLabel != "Window" ||
			!convergence.Table || convergence.ScrollKey != "convergence" ||
			convergence.ScrollAttr != "convergence" || convergence.Empty != "" {
			t.Fatalf("initial convergence = %+v", convergence)
		}
		wantButtons := []redesignAuditConvergenceButtonView{
			{"anomaly-window:1", "anomaly-window:1", "1 day", "true"},
			{"anomaly-window:7", "anomaly-window:7", "7 days", "false"},
			{"anomaly-window:30", "anomaly-window:30", "30 days", "false"},
		}
		if !slices.Equal(convergence.Buttons, wantButtons) {
			t.Errorf("window buttons = %+v, want %+v", convergence.Buttons, wantButtons)
		}
		wantKPIs := []redesignAuditConvergenceKPIView{
			{"Raised", "3"}, {"Cleared", "1"}, {"Dismissed", "1"}, {"Recurring", "0"},
		}
		if !slices.Equal(convergence.KPIs, wantKPIs) {
			t.Errorf("1d KPIs = %+v, want %+v", convergence.KPIs, wantKPIs)
		}
		if oneDay := redesignAuditReadReasonList(t, ctx, "reasons"); len(oneDay.Rows) != 1 || oneDay.Rows[0].Title != "one day reason" {
			t.Errorf("1d dismiss reasons = %+v, want the one day reason only", oneDay.Rows)
		}

		redesignAuditClickFocusKey(t, ctx, "anomaly-window:7")
		waitAppCondition(t, ctx, `(() => {
			const button = document.querySelector('#anomalies [data-focus-key="anomaly-window:7"]');
			const kpi = document.querySelector('#anomalies .anomaly-section[data-section="convergence"] .kpi-value');
			return Boolean(button && button.getAttribute('aria-pressed') === 'true' && kpi && kpi.textContent === '11');
		})()`)
		settleAppFrames(t, ctx)
		convergence = redesignAuditReadConvergence(t, ctx)
		wantKPIs = []redesignAuditConvergenceKPIView{
			{"Raised", "11"}, {"Cleared", "6"}, {"Dismissed", "5"}, {"Recurring", "4"},
		}
		if !slices.Equal(convergence.KPIs, wantKPIs) {
			t.Errorf("7d KPIs = %+v, want %+v", convergence.KPIs, wantKPIs)
		}
		if !slices.Equal(convergence.Headers, []string{"Kind", "Raised", "", "Cleared", "Dismissed", "Recurring"}) {
			t.Errorf("table headers = %v", convergence.Headers)
		}
		wantRows := []redesignAuditConvergenceRowView{
			{"convergence:overdue", "overdue", "5", "100.0%", "4", "3", "2"},
			{"convergence:rules-invalid", "invalid rules file", "2", "40.0%", "1", "0", "1"},
			{"convergence:content-incorrect", "reported content incorrect", "2", "40.0%", "0", "2", "0"},
			{"convergence:issue-unrecorded", "issue not recorded", "1", "20.0%", "0", "0", "1"},
			{"convergence:mystery-kind", "mystery-kind", "1", "20.0%", "1", "0", "0"},
		}
		if !slices.Equal(convergence.Rows, wantRows) {
			t.Errorf("7d table rows = %+v, want %+v", convergence.Rows, wantRows)
		}

		longReason := strings.Repeat("long reason ", 16) + "tail"
		reasons := redesignAuditReadReasonList(t, ctx, "reasons")
		if !reasons.Found || reasons.Title != "Top dismiss reasons" || reasons.Count != "" ||
			reasons.Note != "" || reasons.Empty != "" || !reasons.ListFound || len(reasons.Rows) != 3 {
			t.Fatalf("initial reasons = %+v", reasons)
		}
		if reasons.Rows[0].RenderKey != "reason:reasons:0" || reasons.Rows[0].Count != "25×" ||
			reasons.Rows[0].Title != longReason || reasons.Rows[0].Text != longReason ||
			reasons.Rows[0].Kinds != "issue not recorded, mystery-kind" {
			t.Errorf("first reason row = %+v", reasons.Rows[0])
		}
		if reasons.Rows[1].Count != "24×" || reasons.Rows[1].Title != "dismiss reason 01" ||
			reasons.Rows[1].Text != "dismiss reason 01" || reasons.Rows[1].Kinds != "overdue" ||
			reasons.Rows[2].Count != "23×" || reasons.Rows[2].Title != "dismiss reason 02" {
			t.Errorf("initial reason rows = %+v", reasons.Rows)
		}
		reasonsPager := redesignAuditReadPagerByFocus(t, ctx, "pager:reasons")
		if !reasonsPager.Found || !slices.Equal(reasonsPager.Spans, []string{"Show 20 more", "22 not shown"}) {
			t.Errorf("initial reasons pager = %+v", reasonsPager)
		}

		longSignal := strings.Repeat("long signal ", 16) + "tail"
		signals := redesignAuditReadReasonList(t, ctx, "signals")
		if !signals.Found || signals.Title != "Rule improvement signals" ||
			signals.Count != "25" ||
			signals.Note != "the same reason dismissed twice or more in 30 days" ||
			signals.Empty != "" || !signals.ListFound || len(signals.Rows) != 4 {
			t.Fatalf("initial signals = %+v", signals)
		}
		if signals.Rows[0].RenderKey != "reason:signals:0" || signals.Rows[0].Count != "25×" ||
			signals.Rows[0].Title != longSignal || signals.Rows[0].Text != longSignal ||
			signals.Rows[0].Kinds != "invalid rules file, mystery-kind" ||
			signals.Rows[1].Count != "24×" || signals.Rows[1].Title != "signal reason 01" ||
			signals.Rows[3].Count != "22×" || signals.Rows[3].Title != "signal reason 03" {
			t.Errorf("initial signal rows = %+v", signals.Rows)
		}
		signalsPager := redesignAuditReadPagerByFocus(t, ctx, "pager:signals")
		if !signalsPager.Found || !slices.Equal(signalsPager.Spans, []string{"Show 20 more", "21 not shown"}) {
			t.Errorf("initial signals pager = %+v", signalsPager)
		}
		signalsBeforeWindow := append([]redesignAuditReasonRowView{}, signals.Rows...)

		redesignAuditClickFocusKey(t, ctx, "anomaly-window:30")
		waitAppCondition(t, ctx, `(() => {
			const button = document.querySelector('#anomalies [data-focus-key="anomaly-window:30"]');
			const kpi = document.querySelector('#anomalies .anomaly-section[data-section="convergence"] .kpi-value');
			return Boolean(button && button.getAttribute('aria-pressed') === 'true' && kpi && kpi.textContent === '20');
		})()`)
		settleAppFrames(t, ctx)
		convergence = redesignAuditReadConvergence(t, ctx)
		wantButtons = []redesignAuditConvergenceButtonView{
			{"anomaly-window:1", "anomaly-window:1", "1 day", "false"},
			{"anomaly-window:7", "anomaly-window:7", "7 days", "false"},
			{"anomaly-window:30", "anomaly-window:30", "30 days", "true"},
		}
		wantKPIs = []redesignAuditConvergenceKPIView{
			{"Raised", "20"}, {"Cleared", "12"}, {"Dismissed", "9"}, {"Recurring", "7"},
		}
		wantRows = []redesignAuditConvergenceRowView{
			{"convergence:overdue", "overdue", "10", "100.0%", "5", "4", "3"},
			{"convergence:external-unreadable", "cannot read external system", "4", "40.0%", "2", "1", "1"},
		}
		if !slices.Equal(convergence.Buttons, wantButtons) || !slices.Equal(convergence.KPIs, wantKPIs) ||
			!slices.Equal(convergence.Rows, wantRows) {
			t.Errorf("30d convergence = %+v", convergence)
		}
		reasons = redesignAuditReadReasonList(t, ctx, "reasons")
		if len(reasons.Rows) != 2 || reasons.Rows[0].Count != "9×" ||
			reasons.Rows[0].Title != "thirty day reason" ||
			reasons.Rows[0].Kinds != "overdue, cannot read external system" ||
			reasons.Rows[1].Count != "2×" || reasons.Rows[1].Title != "thirty day second" {
			t.Errorf("30d reasons = %+v", reasons)
		}
		if pager := redesignAuditReadPagerByFocus(t, ctx, "pager:reasons"); pager.Found {
			t.Errorf("30d reasons pager = %+v, want no pager", pager)
		}
		signals = redesignAuditReadReasonList(t, ctx, "signals")
		if !slices.Equal(signals.Rows, signalsBeforeWindow) {
			t.Errorf("signals changed with window: before %+v after %+v", signalsBeforeWindow, signals.Rows)
		}
		if after := appFetch(t, ctx).Count; after != beforeFetch {
			t.Errorf("window switch fetched %d times, want 0", after-beforeFetch)
		}
		if after := homepageEval[string](t, ctx, `window.location.href`); after != beforeURL {
			t.Errorf("window switch changed URL from %q to %q", beforeURL, after)
		}

		beforeCount := appFetch(t, ctx).Count
		redesignAuditRefreshNow(t, ctx)
		waitAppCondition(t, ctx, `document.querySelector('#anomalies [data-focus-key="anomaly-window:30"]')?.getAttribute('aria-pressed') === 'true'`)
		convergence = redesignAuditReadConvergence(t, ctx)
		if !slices.Equal(convergence.KPIs, wantKPIs) || len(convergence.Rows) != 2 {
			t.Errorf("refresh lost 30d state: %+v", convergence)
		}
		if reasons = redesignAuditReadReasonList(t, ctx, "reasons"); len(reasons.Rows) != 2 {
			t.Errorf("refresh changed 30d reasons: %+v", reasons)
		}
		if signals = redesignAuditReadReasonList(t, ctx, "signals"); !slices.Equal(signals.Rows, signalsBeforeWindow) {
			t.Errorf("refresh changed signals: %+v", signals.Rows)
		}

		redesignAuditClickFocusKey(t, ctx, "anomaly-window:7")
		waitAppCondition(t, ctx, `document.querySelector('#anomalies [data-focus-key="anomaly-window:7"]')?.getAttribute('aria-pressed') === 'true'`)
		settleAppFrames(t, ctx)
		if convergence = redesignAuditReadConvergence(t, ctx); len(convergence.Rows) != 5 {
			t.Errorf("switching back to 7d rows = %+v", convergence.Rows)
		}
		if after := appFetch(t, ctx).Count; after != beforeCount+1 {
			t.Errorf("7d switch fetched unexpectedly: got %d want %d", after, beforeCount+1)
		}

		redesignAuditClickFocusKey(t, ctx, "pager:reasons")
		redesignAuditWaitReasonRows(t, ctx, "reasons", 23)
		reasonsPager = redesignAuditReadPagerByFocus(t, ctx, "pager:reasons")
		if !reasonsPager.Found || !slices.Equal(reasonsPager.Spans, []string{"Show 2 more", "2 not shown"}) {
			t.Errorf("reasons pager after 20 more = %+v", reasonsPager)
		}
		if reasons = redesignAuditReadReasonList(t, ctx, "reasons"); len(reasons.Rows) != 23 ||
			reasons.Rows[22].Title != "dismiss reason 22" {
			t.Errorf("reasons after paging = %+v", reasons.Rows)
		}
		redesignAuditRefreshNow(t, ctx)
		redesignAuditWaitReasonRows(t, ctx, "reasons", 23)
		reasonsPager = redesignAuditReadPagerByFocus(t, ctx, "pager:reasons")
		if !reasonsPager.Found || !slices.Equal(reasonsPager.Spans, []string{"Show 2 more", "2 not shown"}) {
			t.Errorf("refresh lost reasons paging = %+v", reasonsPager)
		}

		redesignAuditClickFocusKey(t, ctx, "pager:signals")
		redesignAuditWaitReasonRows(t, ctx, "signals", 24)
		signalsPager = redesignAuditReadPagerByFocus(t, ctx, "pager:signals")
		if !signalsPager.Found || !slices.Equal(signalsPager.Spans, []string{"Show 1 more", "1 not shown"}) {
			t.Errorf("signals pager after 20 more = %+v", signalsPager)
		}
		if signals = redesignAuditReadReasonList(t, ctx, "signals"); len(signals.Rows) != 24 ||
			signals.Rows[23].Title != "signal reason 23" {
			t.Errorf("signals after paging = %+v", signals.Rows)
		}
		redesignAuditRefreshNow(t, ctx)
		redesignAuditWaitReasonRows(t, ctx, "signals", 24)
		redesignAuditWaitReasonRows(t, ctx, "reasons", 23)
		if pager := redesignAuditReadPagerByFocus(t, ctx, "pager:signals"); !pager.Found ||
			!slices.Equal(pager.Spans, []string{"Show 1 more", "1 not shown"}) {
			t.Errorf("refresh lost signals paging = %+v", pager)
		}

		redesignAuditClickFocusKey(t, ctx, "pager:reasons")
		redesignAuditWaitReasonRows(t, ctx, "reasons", 25)
		if pager := redesignAuditReadPagerByFocus(t, ctx, "pager:reasons"); pager.Found {
			t.Errorf("reasons pager remains after 25 rows: %+v", pager)
		}
		if reasons = redesignAuditReadReasonList(t, ctx, "reasons"); reasons.Rows[24].Title != "dismiss reason 24" {
			t.Errorf("last reason row = %+v", reasons.Rows[24])
		}
		redesignAuditClickFocusKey(t, ctx, "pager:signals")
		redesignAuditWaitReasonRows(t, ctx, "signals", 25)
		if pager := redesignAuditReadPagerByFocus(t, ctx, "pager:signals"); pager.Found {
			t.Errorf("signals pager remains after 25 rows: %+v", pager)
		}
		if signals = redesignAuditReadReasonList(t, ctx, "signals"); signals.Rows[24].Title != "signal reason 24" {
			t.Errorf("last signal row = %+v", signals.Rows[24])
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("empty states and malformed summary fallbacks", func(t *testing.T) {
		var current atomic.Value
		current.Store(redesignAuditPayloadBytes(t, redesignAuditConvergenceCaseFixture(true, nil)))
		ctx, _ := openRedesignAuditBytesPage(t, func() []byte {
			return current.Load().([]byte)
		}, "/?view=audit")
		convergenceRendered := func(condition string) string {
			return fmt.Sprintf(`(() => {
				const section = document.querySelector('#anomalies .anomaly-section[data-section="convergence"]');
				if (!section) return false;
				const toolbar = Boolean(section.querySelector('.toolbar'));
				const table = Boolean(section.querySelector('table.grid-table'));
				const empty = section.querySelector('.empty');
				const emptyText = empty ? empty.textContent : '';
				const values = Array.from(section.querySelectorAll('.kpis.kpis-compact .kpi-value')).map((node) => node.textContent);
				return %s;
			})()`, condition)
		}
		signalRowRendered := `(() => {
			const rows = document.querySelectorAll('#anomalies .anomaly-section[data-section="signals"] ul.reasons li');
			return rows.length === 1 && rows[0].querySelector('.reason-text')?.title === 'still visible' &&
				rows[0].querySelector('.count')?.textContent === '2×';
		})()`
		malformedByKindRendered := convergenceRendered(`toolbar && !table && emptyText === 'No anomalies in this window.' && values.join(',') === '2,1,0,0'`)
		zeroWindowRendered := convergenceRendered(`toolbar && !table && emptyText === 'No anomalies in this window.' && values.join(',') === '0,0,0,0'`)
		topReasonsRendered := convergenceRendered(`table && values.join(',') === '2,0,0,0' && (() => {
			const rows = section.querySelectorAll('table.grid-table tbody tr');
			const bar = rows[0] ? rows[0].querySelector('td.bar-cell .bar') : null;
			return rows.length === 1 && rows[0].getAttribute('data-render-key') === 'convergence:overdue' &&
				Boolean(bar) && bar.style.getPropertyValue('--fill') === '100.0%';
		})()`)
		noHistoryRendered := convergenceRendered(`!toolbar && !table && emptyText === 'No anomaly history.'`)
		show := func(active bool, summary any, rendered string) {
			t.Helper()
			current.Store(redesignAuditPayloadBytes(t, redesignAuditConvergenceCaseFixture(active, summary)))
			redesignAuditRefreshNow(t, ctx)
			waitAppCondition(t, ctx, rendered)
		}
		selectWindow := func(key string) {
			t.Helper()
			redesignAuditClickFocusKey(t, ctx, "anomaly-window:"+key)
			waitAppCondition(t, ctx, fmt.Sprintf(
				`document.querySelector('#anomalies [data-focus-key="anomaly-window:%s"]')?.getAttribute('aria-pressed') === 'true'`, key))
			settleAppFrames(t, ctx)
		}
		zeroKPIs := []redesignAuditConvergenceKPIView{{"Raised", "0"}, {"Cleared", "0"}, {"Dismissed", "0"}, {"Recurring", "0"}}

		onlyActivePanel := redesignAuditReadAnomalyPanel(t, ctx)
		if onlyActivePanel.Count != "1" || onlyActivePanel.ActiveTitle != "Active now" ||
			!slices.Equal(onlyActivePanel.ChildOrder, []string{
				"header", "active", "convergence", "reasons", "signals",
			}) {
			t.Errorf("missing summary with active panel = %+v", onlyActivePanel)
		}
		convergence := redesignAuditReadConvergence(t, ctx)
		if !convergence.Found || convergence.Title != "Convergence" || convergence.Toolbar ||
			convergence.Table || len(convergence.KPIs) != 0 || convergence.Empty != "No anomaly history." {
			t.Errorf("missing summary convergence = %+v", convergence)
		}
		reasons := redesignAuditReadReasonList(t, ctx, "reasons")
		if !reasons.Found || reasons.Title != "Top dismiss reasons" || reasons.Empty != "None" ||
			reasons.ListFound || len(reasons.Rows) != 0 {
			t.Errorf("missing summary reasons = %+v", reasons)
		}
		signals := redesignAuditReadReasonList(t, ctx, "signals")
		if !signals.Found || signals.Title != "Rule improvement signals" || signals.Count != "0" ||
			signals.Empty != "No repeated dismissal signal." || signals.ListFound || len(signals.Rows) != 0 {
			t.Errorf("missing summary signals = %+v", signals)
		}

		show(true, map[string]any{
			"active": 1,
			"improvement_signals": []any{
				map[string]any{"reason": "still visible", "dismissed": 2, "kinds": []any{"overdue"}},
			},
			"active_details": []any{},
		}, signalRowRendered)
		if convergence = redesignAuditReadConvergence(t, ctx); !convergence.Found ||
			convergence.Toolbar || convergence.Table || convergence.Empty != "No anomaly history." {
			t.Errorf("missing windows convergence = %+v", convergence)
		}
		if reasons = redesignAuditReadReasonList(t, ctx, "reasons"); reasons.Empty != "None" {
			t.Errorf("missing windows reasons = %+v", reasons)
		}
		if signals = redesignAuditReadReasonList(t, ctx, "signals"); len(signals.Rows) != 1 ||
			signals.Rows[0].Count != "2×" || signals.Rows[0].Title != "still visible" ||
			signals.Rows[0].Kinds != "overdue" {
			t.Errorf("missing windows signals = %+v", signals)
		}

		show(false, map[string]any{
			"active": 0,
			"windows": map[string]any{
				"1d": map[string]any{
					"raised": 2, "cleared": 1, "dismissed": 0, "recurring": 0,
					"by_kind": "broken", "top_dismiss_reasons": []any{},
				},
				"30d": map[string]any{
					"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0,
					"by_kind": []any{}, "top_dismiss_reasons": []any{},
				},
			},
			"improvement_signals": []any{},
			"active_details":      []any{},
		}, malformedByKindRendered)
		malformedPanel := redesignAuditReadAnomalyPanel(t, ctx)
		if malformedPanel.Empty != "No active anomalies." ||
			!slices.Equal(malformedPanel.ChildOrder, []string{
				"header", "active", "convergence", "reasons", "signals",
			}) {
			t.Errorf("malformed by_kind panel = %+v", malformedPanel)
		}
		convergence = redesignAuditReadConvergence(t, ctx)
		if !convergence.Toolbar || convergence.Table || convergence.Empty != "No anomalies in this window." {
			t.Errorf("malformed by_kind convergence = %+v", convergence)
		}
		if want := []redesignAuditConvergenceKPIView{{"Raised", "2"}, {"Cleared", "1"}, {"Dismissed", "0"}, {"Recurring", "0"}}; !slices.Equal(convergence.KPIs, want) {
			t.Errorf("malformed by_kind KPIs = %+v", convergence.KPIs)
		}
		if reasons = redesignAuditReadReasonList(t, ctx, "reasons"); reasons.Empty != "None" {
			t.Errorf("malformed by_kind reasons = %+v", reasons)
		}

		show(true, map[string]any{
			"active": 1,
			"windows": map[string]any{
				"1d":  map[string]any{},
				"30d": map[string]any{},
			},
			"improvement_signals": []any{},
			"active_details":      []any{},
		}, zeroWindowRendered)
		convergence = redesignAuditReadConvergence(t, ctx)
		if !convergence.Toolbar || convergence.Table || convergence.Empty != "No anomalies in this window." {
			t.Errorf("only active empty window convergence = %+v", convergence)
		}
		if !slices.Equal(convergence.KPIs, zeroKPIs) {
			t.Errorf("missing window fields KPIs = %+v, want four zeros", convergence.KPIs)
		}
		if reasons = redesignAuditReadReasonList(t, ctx, "reasons"); reasons.Empty != "None" {
			t.Errorf("only active empty window reasons = %+v", reasons)
		}
		if signals = redesignAuditReadReasonList(t, ctx, "signals"); signals.Empty != "No repeated dismissal signal." {
			t.Errorf("only active empty window signals = %+v", signals)
		}

		show(false, map[string]any{
			"active": 0,
			"windows": map[string]any{
				"1d": map[string]any{
					"raised": 2, "cleared": 0, "dismissed": 0, "recurring": 0,
					"by_kind": []any{
						map[string]any{"kind": "overdue", "raised": 2, "cleared": 0, "dismissed": 0, "recurring": 0},
					},
				},
				"30d": map[string]any{},
			},
			"improvement_signals": []any{},
			"active_details":      []any{},
		}, topReasonsRendered)
		if convergence = redesignAuditReadConvergence(t, ctx); !convergence.Table ||
			len(convergence.Rows) != 1 || convergence.Rows[0].Raised != "2" ||
			convergence.Rows[0].Fill != "100.0%" {
			t.Errorf("missing top reasons convergence = %+v", convergence)
		}
		if reasons = redesignAuditReadReasonList(t, ctx, "reasons"); reasons.Empty != "None" {
			t.Errorf("missing top_dismiss_reasons list = %+v", reasons)
		}

		show(false, map[string]any{
			"active": 0,
			"windows": map[string]any{
				"1d": map[string]any{
					"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0,
					"by_kind": []any{}, "top_dismiss_reasons": []any{},
				},
				"30d": map[string]any{
					"raised": 3, "cleared": 1, "dismissed": 0, "recurring": 0,
					"by_kind": []any{
						map[string]any{"kind": "external-unreadable", "raised": 3, "cleared": 1, "dismissed": 0, "recurring": 0},
					},
					"top_dismiss_reasons": []any{
						map[string]any{"reason": "window reason", "dismissed": 1, "kinds": []any{"external-unreadable"}},
					},
				},
			},
			"improvement_signals": []any{},
			"active_details":      []any{},
		}, zeroWindowRendered)
		if panel := redesignAuditReadAnomalyPanel(t, ctx); panel.Empty != "No active anomalies." {
			t.Errorf("history-only active empty = %+v", panel)
		}
		convergence = redesignAuditReadConvergence(t, ctx)
		if !convergence.Toolbar || convergence.Table || convergence.Empty != "No anomalies in this window." ||
			!slices.Equal(convergence.KPIs, zeroKPIs) {
			t.Errorf("empty default window = %+v", convergence)
		}
		selectWindow("30")
		convergence = redesignAuditReadConvergence(t, ctx)
		if !convergence.Table || len(convergence.Rows) != 1 ||
			convergence.Rows[0].KindText != "cannot read external system" ||
			convergence.Rows[0].Raised != "3" || convergence.Rows[0].Fill != "100.0%" {
			t.Errorf("history-only 30d = %+v", convergence)
		}
		if reasons = redesignAuditReadReasonList(t, ctx, "reasons"); len(reasons.Rows) != 1 ||
			reasons.Rows[0].Count != "1×" || reasons.Rows[0].Title != "window reason" ||
			reasons.Rows[0].Kinds != "cannot read external system" {
			t.Errorf("history-only 30d reasons = %+v", reasons)
		}
		if signals = redesignAuditReadReasonList(t, ctx, "signals"); signals.Empty != "No repeated dismissal signal." {
			t.Errorf("history-only signals = %+v", signals)
		}
		selectWindow("1")

		show(false, nil, noHistoryRendered)
		redesignAuditAssertQuietPanel(t, ctx, "no anomalies and no summary", false)

		zeroWindow := func() map[string]any {
			return map[string]any{
				"raised": 0, "cleared": 0, "dismissed": 0, "recurring": 0,
				"by_kind": []any{}, "top_dismiss_reasons": []any{},
			}
		}
		show(false, map[string]any{
			"active": 0,
			"windows": map[string]any{
				"1d": zeroWindow(), "30d": zeroWindow(),
			},
			"improvement_signals": []any{},
			"active_details":      []any{},
		}, zeroWindowRendered)
		redesignAuditAssertQuietPanel(t, ctx, "no anomalies and zero windows", true)
		selectWindow("30")
		redesignAuditAssertQuietPanel(t, ctx, "no anomalies and zero windows, 30 days", true)
		selectWindow("1")

		show(false, map[string]any{
			"active": 0, "windows": "broken", "improvement_signals": []any{}, "active_details": []any{},
		}, noHistoryRendered)
		redesignAuditAssertQuietPanel(t, ctx, "no anomalies and malformed windows", false)

		show(false, map[string]any{
			"active":              0,
			"windows":             map[string]any{"30d": zeroWindow()},
			"improvement_signals": []any{},
			"active_details":      []any{},
		}, zeroWindowRendered)
		redesignAuditAssertQuietPanel(t, ctx, "no anomalies and a missing 1-day window", true)
		assertRedesignClean(t, ctx)
	})
}

// redesignAuditRenderProbeJS wraps the Audit view's badge and blocks to count,
// since the last reset, the signature passes, the block builds and the toggle
// events that reach the document, and to tell whether every pass got the model
// the kernel held at the reset. The kernel draws the tab badges from its
// current model, so badge sees a model an observe answer rebuilds without
// rendering the view.
const redesignAuditRenderProbeJS = `(async () => {
	const mod = await import('/redesign/views.js');
	const view = mod.VIEWS.find((entry) => entry.key === 'audit');
	const blocks = view.blocks;
	const badge = view.badge;
	const probe = {
		calls: 0, builds: 0, toggles: 0, models: [], current: null, marked: null,
		reset() {
			this.calls = 0;
			this.builds = 0;
			this.toggles = 0;
			this.models = [];
			this.marked = this.current;
			return this.marked !== null;
		},
		read() {
			const marked = this.marked;
			return {
				calls: this.calls, builds: this.builds, toggles: this.toggles,
				sameModel: marked !== null && this.models.every((model) => model === marked),
			};
		},
	};
	view.badge = (model) => {
		probe.current = model;
		return badge(model);
	};
	view.blocks = (model, ctx) => {
		probe.calls += 1;
		probe.current = model;
		probe.models.push(model);
		return blocks(model, ctx).map((block) => ({
			...block,
			build: () => {
				probe.builds += 1;
				return block.build();
			},
		}));
	};
	document.addEventListener('toggle', () => { probe.toggles += 1; }, true);
	window.__auditRenderProbe = probe;
	return true;
})()`

func installRedesignAuditRenderProbe(t *testing.T, ctx context.Context) {
	t.Helper()
	if !homepageEval[bool](t, ctx, redesignAuditRenderProbeJS) {
		t.Fatal("failed to install the Audit render probe")
	}
	// Selecting the tab already shown draws the header and the view from the
	// kernel's current model without changing it, which gives the probe its
	// first model.
	redesignAuditClickFocusKey(t, ctx, "nav:audit")
	settleAppFrames(t, ctx)
	if !homepageEval[bool](t, ctx, `window.__auditRenderProbe.reset()`) {
		t.Fatal("the Audit render probe saw no model after the tab was selected")
	}
}

func redesignAuditRefreshNow(t *testing.T, ctx context.Context) {
	t.Helper()
	before := appFetch(t, ctx)
	redesignAuditClickFocusKey(t, ctx, "refresh-now")
	waitAppCondition(t, ctx, fmt.Sprintf(`(() => {
		const state = globalThis.__devflowFetchCounter;
		return Boolean(state && state.count > %d && state.settled > %d);
	})()`, before.Count, before.Settled))
	settleAppFrames(t, ctx)
}

func redesignAuditActiveFocusKey(t *testing.T, ctx context.Context) string {
	t.Helper()
	return homepageEval[string](t, ctx, `document.activeElement && document.activeElement.getAttribute
		? (document.activeElement.getAttribute('data-focus-key') || '') : ''`)
}

func redesignAuditWaitActiveFocus(t *testing.T, ctx context.Context, key string) {
	t.Helper()
	waitAppCondition(t, ctx, fmt.Sprintf(
		`document.activeElement && document.activeElement.getAttribute('data-focus-key') === %s`,
		jsLiteral(key)))
}

func redesignAuditWaitDetails(t *testing.T, ctx context.Context, key string, open bool) {
	t.Helper()
	waitAppCondition(t, ctx, fmt.Sprintf(`(() => {
		const details = Array.from(document.querySelectorAll('#content details[data-state-key]'))
			.find((node) => node.getAttribute('data-state-key') === %s);
		if (!details) return false;
		const summary = details.querySelector(':scope > summary');
		const expanded = summary ? summary.getAttribute('aria-expanded') : '';
		return details.open === %t && expanded === %s;
	})()`, jsLiteral(key), open, jsLiteral(fmt.Sprintf("%t", open))))
}

type redesignAuditAriaView struct {
	Total            int      `json:"total"`
	WithControls     int      `json:"withControls"`
	DuplicateIDs     []string `json:"duplicateIds"`
	DuplicateControl []string `json:"duplicateControls"`
	MissingID        []string `json:"missingId"`
	MissingControl   []string `json:"missingControl"`
	ExpandedBad      []string `json:"expandedBad"`
}

func redesignAuditReadAria(t *testing.T, ctx context.Context) redesignAuditAriaView {
	t.Helper()
	return homepageEval[redesignAuditAriaView](t, ctx, `(() => {
		const details = Array.from(document.querySelectorAll('#content details.disclosure'));
		const ids = new Map();
		const controls = new Map();
		const result = {
			total: details.length,
			withControls: 0,
			duplicateIds: [],
			duplicateControls: [],
			missingId: [],
			missingControl: [],
			expandedBad: [],
		};
		for (const node of details) {
			const key = node.getAttribute('data-state-key') || node.getAttribute('data-render-key') || '';
			const summary = node.querySelector(':scope > summary');
			const body = node.querySelector(':scope > .disclosure-body');
			if (!summary) {
				result.missingId.push(key);
				continue;
			}
			const id = summary.getAttribute('aria-controls') || '';
			const expanded = summary.getAttribute('aria-expanded');
			if (id === '') {
				result.missingId.push(key);
			} else {
				result.withControls += 1;
				ids.set(id, (ids.get(id) || 0) + 1);
				controls.set(id, (controls.get(id) || 0) + 1);
				const target = document.getElementById(id);
				if (!target || !body || target !== body) {
					result.missingControl.push(key);
				}
			}
			if (expanded !== (node.open ? 'true' : 'false')) {
				result.expandedBad.push(key);
			}
		}
		for (const [id, count] of ids) {
			if (count > 1) result.duplicateIds.push(id);
		}
		for (const [id, count] of controls) {
			if (count > 1) result.duplicateControls.push(id);
		}
		return result;
	})()`)
}

type redesignAuditWidthView struct {
	InnerWidth        int  `json:"innerWidth"`
	DocOverflow       int  `json:"docOverflow"`
	BodyOverflow      int  `json:"bodyOverflow"`
	ContentOverflow   int  `json:"contentOverflow"`
	DecisionsOverflow int  `json:"decisionsOverflow"`
	AnomaliesOverflow int  `json:"anomaliesOverflow"`
	Columns           int  `json:"columns"`
	SideBySide        bool `json:"sideBySide"`
	Stacked           bool `json:"stacked"`
}

func redesignAuditReadWidth(t *testing.T, ctx context.Context) redesignAuditWidthView {
	t.Helper()
	return homepageEval[redesignAuditWidthView](t, ctx, `(() => {
		const root = document.documentElement;
		const content = document.getElementById('content');
		const decisions = document.getElementById('decisions');
		const anomalies = document.getElementById('anomalies');
		const columns = document.querySelector('#content .columns');
		const grid = columns ? getComputedStyle(columns).gridTemplateColumns.trim() : '';
		const count = grid ? grid.split(/\s+/).filter(Boolean).length : 0;
		const d = decisions.getBoundingClientRect();
		const a = anomalies.getBoundingClientRect();
		return {
			innerWidth: window.innerWidth,
			docOverflow: root.scrollWidth - window.innerWidth,
			bodyOverflow: document.body.scrollWidth - window.innerWidth,
			contentOverflow: content.scrollWidth - content.clientWidth,
			decisionsOverflow: decisions.scrollWidth - decisions.clientWidth,
			anomaliesOverflow: anomalies.scrollWidth - anomalies.clientWidth,
			columns: count,
			sideBySide: a.left >= d.right - 2,
			stacked: a.top >= d.bottom - 2,
		};
	})()`)
}

type redesignAuditSelectionView struct {
	Found   bool    `json:"found"`
	Text    string  `json:"text"`
	Start   int     `json:"start"`
	Node    string  `json:"node"`
	ScrollY float64 `json:"scrollY"`
}

// TestRedesignAuditState checks that Audit keeps its state across refreshes, language and view switches, and that it does not overflow horizontally at three widths.
func TestRedesignAuditState(t *testing.T) {
	t.Parallel()
	t.Run("paging, keyboard, state, language and view roundtrip", func(t *testing.T) {
		payload := redesignAuditPayloadBytes(t, redesignAuditStateFixture())
		var current atomic.Value
		current.Store(payload)
		ctx, dashboardRequests := openRedesignAuditBytesPage(t, func() []byte {
			return current.Load().([]byte)
		}, "/?view=audit")
		const (
			mainGroup = "anomaly-group:example/app:overdue:architect"
			batchKey  = "dismissal:2026-12-20T11:30:00Z|state batch"
		)
		daysChosen := func() string {
			return homepageEval[string](t, ctx, `['decision-days:3', 'anomaly-window:30'].map((key) =>
				document.querySelector('[data-focus-key="' + key + '"]')?.getAttribute('aria-pressed') || '').join(' ')`)
		}

		controls := redesignAuditReadControls(t, ctx)
		if controls.Label != "Decision category" || controls.Role != "group" ||
			controls.Corrected != "1 corrected" ||
			!slices.Equal(controls.Order, []string{"corrected", "days", "filters"}) {
			t.Errorf("initial decision controls = %+v", controls)
		}
		wantFilters := []redesignAuditFilterButton{
			{"decision-filter:all", "decision-filter:all", "true", "All", "40"},
			{"decision-filter:user", "decision-filter:user", "false", "User", "20"},
			{"decision-filter:agent", "decision-filter:agent", "false", "Agent", "0"},
			{"decision-filter:anomaly_dismissal", "decision-filter:anomaly_dismissal", "false", "Dismissals", "20"},
		}
		if !slices.Equal(controls.Buttons, wantFilters) {
			t.Errorf("initial filter buttons = %+v, want %+v", controls.Buttons, wantFilters)
		}
		groups := redesignAuditReadGroups(t, ctx)
		if len(groups) != 2 || groups[0].Key != "user" || groups[0].Count != "20" ||
			len(groups[0].Rows) != 15 || !groups[0].HasPager ||
			groups[1].Key != "agent" || groups[1].Count != "0" ||
			groups[1].Empty != "None" || groups[1].HasPager {
			t.Errorf("initial decision groups = %+v", groups)
		}
		fold := redesignAuditReadDismissalsFold(t, ctx)
		if !fold.Found || fold.Open || fold.Title != "Anomaly dismissals" ||
			fold.Count != "20" || fold.Note != "in 1 batch by time and reason" {
			t.Errorf("initial dismissals fold = %+v", fold)
		}
		userPager := redesignAuditReadPagerByFocus(t, ctx, "pager:decisions:user")
		if !userPager.Found || !slices.Equal(userPager.Spans, []string{"Show 5 more", "5 not shown"}) {
			t.Errorf("initial user pager = %+v", userPager)
		}
		row1 := redesignAuditReadRow(t, ctx, "decision:example/app:1")
		if row1.Question != "Decisions" || !strings.Contains(row1.Choice, "No active anomalies.") || row1.Open {
			t.Errorf("initial collision row = %+v", row1)
		}

		panel := redesignAuditReadAnomalyPanel(t, ctx)
		if panel.Count != "54" || panel.ActiveTitle != "Active now" || panel.Empty != "" || panel.NoticeFound {
			t.Errorf("initial anomaly panel = %+v", panel)
		}
		anomalyGroups := redesignAuditReadAnomalyGroups(t, ctx)
		if len(anomalyGroups) != 12 || anomalyGroups[0].StateKey != mainGroup ||
			anomalyGroups[0].CountText != "25" || anomalyGroups[0].Open ||
			anomalyGroups[11].StateKey != "anomaly-group:example/app:overdue:user-10" {
			t.Errorf("initial anomaly groups = %d %+v", len(anomalyGroups), anomalyGroups)
		}
		groupPager := redesignAuditReadPagerByFocus(t, ctx, "pager:anomaly-groups")
		if !groupPager.Found || !slices.Equal(groupPager.Spans, []string{"Show 18 more", "18 not shown"}) {
			t.Errorf("initial anomaly group pager = %+v", groupPager)
		}
		convergence := redesignAuditReadConvergence(t, ctx)
		if !convergence.Found || !slices.Equal(convergence.KPIs, []redesignAuditConvergenceKPIView{
			{"Raised", "14"}, {"Cleared", "6"}, {"Dismissed", "5"}, {"Recurring", "3"},
		}) {
			t.Errorf("initial 1d convergence = %+v", convergence)
		}
		reasons := redesignAuditReadReasonList(t, ctx, "reasons")
		if len(reasons.Rows) != 3 || reasons.Rows[0].Text != "Top dismiss reasons" ||
			reasons.Rows[0].Kinds != "issue not recorded, mystery-kind" {
			t.Errorf("initial reasons = %+v", reasons)
		}
		reasonsPager := redesignAuditReadPagerByFocus(t, ctx, "pager:reasons")
		if !reasonsPager.Found || !slices.Equal(reasonsPager.Spans, []string{"Show 20 more", "22 not shown"}) {
			t.Errorf("initial reasons pager = %+v", reasonsPager)
		}
		signals := redesignAuditReadReasonList(t, ctx, "signals")
		if len(signals.Rows) != 4 || signals.Rows[0].Text != "Rule improvement signals" ||
			signals.Rows[0].Kinds != "invalid rules file, mystery-kind" {
			t.Errorf("initial signals = %+v", signals)
		}
		signalsPager := redesignAuditReadPagerByFocus(t, ctx, "pager:signals")
		if !signalsPager.Found || !slices.Equal(signalsPager.Spans, []string{"Show 20 more", "21 not shown"}) {
			t.Errorf("initial signals pager = %+v", signalsPager)
		}

		// Keyboard Tab/Enter/Space on filters.
		redesignAuditFocus(t, ctx, "decision-filter:all")
		redesignAuditPressKey(t, ctx, "\t")
		redesignAuditWaitActiveFocus(t, ctx, "decision-filter:user")
		redesignAuditPressKey(t, ctx, "\r")
		waitAppCondition(t, ctx, `document.querySelector('[data-focus-key="decision-filter:user"]')?.getAttribute('aria-pressed') === 'true'`)
		redesignAuditFocus(t, ctx, "decision-filter:agent")
		redesignAuditPressKey(t, ctx, " ")
		waitAppCondition(t, ctx, `document.querySelector('[data-focus-key="decision-filter:agent"]')?.getAttribute('aria-pressed') === 'true'`)
		if filterGroups := redesignAuditReadGroups(t, ctx); len(filterGroups) != 1 ||
			filterGroups[0].Key != "agent" || filterGroups[0].Empty != "None" {
			t.Errorf("agent filter groups = %+v", filterGroups)
		}
		redesignAuditFocus(t, ctx, "decision-filter:all")
		redesignAuditPressKey(t, ctx, "\r")
		waitAppCondition(t, ctx, `document.querySelector('[data-focus-key="decision-filter:all"]')?.getAttribute('aria-pressed') === 'true'`)
		settleAppFrames(t, ctx)

		// Keyboard Tab/Enter/Space on the convergence window.
		redesignAuditFocus(t, ctx, "anomaly-window:7")
		redesignAuditPressKey(t, ctx, "\t")
		redesignAuditWaitActiveFocus(t, ctx, "anomaly-window:30")
		redesignAuditPressKey(t, ctx, " ")
		waitAppCondition(t, ctx, `(() => {
			const button = document.querySelector('[data-focus-key="anomaly-window:30"]');
			const kpi = document.querySelector('#anomalies .anomaly-section[data-section="convergence"] .kpi-value');
			return button?.getAttribute('aria-pressed') === 'true' && kpi?.textContent === '20';
		})()`)
		redesignAuditFocus(t, ctx, "anomaly-window:1")
		redesignAuditPressKey(t, ctx, "\r")
		waitAppCondition(t, ctx, `(() => {
			const button = document.querySelector('[data-focus-key="anomaly-window:1"]');
			const kpi = document.querySelector('#anomalies .anomaly-section[data-section="convergence"] .kpi-value');
			return button?.getAttribute('aria-pressed') === 'true' && kpi?.textContent === '14';
		})()`)
		redesignAuditFocus(t, ctx, "anomaly-window:30")
		redesignAuditPressKey(t, ctx, " ")
		waitAppCondition(t, ctx, `document.querySelector('[data-focus-key="anomaly-window:30"]')?.getAttribute('aria-pressed') === 'true'`)
		settleAppFrames(t, ctx)

		// Keyboard open rows, dismissals fold, batch and batch member.
		redesignAuditFocus(t, ctx, "disclosure:decision:example/app:1")
		redesignAuditPressKey(t, ctx, " ")
		redesignAuditWaitDetails(t, ctx, "decision:example/app:1", true)
		redesignAuditFocus(t, ctx, "disclosure:decision:example/app:2")
		redesignAuditPressKey(t, ctx, "\r")
		redesignAuditWaitDetails(t, ctx, "decision:example/app:2", true)
		settleAppFrames(t, ctx)
		rowLabels, rowRows := redesignAuditDetailMap(t, redesignAuditReadDetails(t, ctx, "decision:example/app:1"))
		wantLabels := []string{"Choice", "Options", "Reason", "How to undo", "Item", "Source", "Decided by", "Recorded"}
		if !slices.Equal(rowLabels, wantLabels) ||
			rowRows["Choice"].Value != "No active anomalies." ||
			rowRows["Reason"].Value != "No repeated dismissal signal." ||
			rowRows["How to undo"].Value != "None" ||
			rowRows["Source"].Value != "Source" ||
			rowRows["Decided by"].Value != "User" ||
			!strings.Contains(rowRows["Recorded"].Value, "by Source") ||
			!slices.Equal(rowRows["Options"].List, []string{"No active anomalies.", "Choice 1"}) {
			t.Errorf("collision row details labels=%v rows=%+v", rowLabels, rowRows)
		}

		// Tab from row 15 reaches the user pager, Space shows the remaining five.
		redesignAuditFocus(t, ctx, "disclosure:decision:example/app:15")
		redesignAuditPressKey(t, ctx, "\t")
		redesignAuditWaitActiveFocus(t, ctx, "pager:decisions:user")
		redesignAuditPressKey(t, ctx, " ")
		waitAppCondition(t, ctx, `document.querySelectorAll('#decisions [data-decision-group="user"] details[data-state-key]').length === 20`)
		settleAppFrames(t, ctx)
		if pager := redesignAuditReadPagerByFocus(t, ctx, "pager:decisions:user"); pager.Found {
			t.Errorf("user pager remained after showing all rows: %+v", pager)
		}

		redesignAuditFocus(t, ctx, "disclosure:decisions:dismissals")
		redesignAuditPressKey(t, ctx, "\r")
		redesignAuditWaitDetails(t, ctx, "decisions:dismissals", true)
		redesignAuditWaitDismissalEntries(t, ctx, "fold", 1)
		fold = redesignAuditReadDismissalsFold(t, ctx)
		if !fold.Open || fold.Count != "20" {
			t.Errorf("opened dismissals fold = %+v", fold)
		}
		redesignAuditFocus(t, ctx, "disclosure:"+batchKey)
		redesignAuditPressKey(t, ctx, " ")
		redesignAuditWaitDetails(t, ctx, batchKey, true)
		redesignAuditWaitBatchMembers(t, ctx, batchKey, 15)
		batch := redesignAuditReadBatchMembers(t, ctx, batchKey)
		if !batch.Open || len(batch.Keys) != 15 || !batch.HasPager || batch.PagerKey != "pager:"+batchKey ||
			!slices.Equal(batch.PagerSpans, []string{"Show 5 more", "5 not shown"}) {
			t.Errorf("opened batch = %+v", batch)
		}
		batchEntries := redesignAuditReadDismissalList(t, ctx, "fold")
		if len(batchEntries) != 1 || batchEntries[0].Question != "20 dismissals · 20 anomalies" ||
			batchEntries[0].Choice != "state batch" || !batchEntries[0].Open {
			t.Errorf("batch summary = %+v", batchEntries)
		}
		redesignAuditFocus(t, ctx, "pager:"+batchKey)
		redesignAuditPressKey(t, ctx, "\r")
		waitAppCondition(t, ctx, fmt.Sprintf(`(() => {
			const details = Array.from(document.querySelectorAll('#decisions details[data-state-key]'))
				.find((node) => node.getAttribute('data-state-key') === %s);
			if (!details || !details.open) return false;
			const pager = details.querySelector(':scope > .disclosure-body > .pager');
			const rows = pager ? Array.from(pager.children).filter((node) => node.tagName === 'DETAILS') : [];
			return rows.length === 20 && !pager.querySelector('.pager-more');
		})()`, jsLiteral(batchKey)))
		settleAppFrames(t, ctx)
		redesignAuditFocus(t, ctx, "disclosure:decision:example/app:100")
		redesignAuditPressKey(t, ctx, " ")
		redesignAuditWaitDetails(t, ctx, "decision:example/app:100", true)
		member := redesignAuditReadRow(t, ctx, "decision:example/app:100")
		if !member.Open || member.Question != "Dismiss anomaly 100" || !strings.Contains(member.Choice, "Dismiss") {
			t.Errorf("batch member row = %+v", member)
		}

		// Keyboard open/close/open group, cards, and card pager.
		redesignAuditFocus(t, ctx, "disclosure:"+mainGroup)
		redesignAuditPressKey(t, ctx, "\r")
		redesignAuditWaitDetails(t, ctx, mainGroup, true)
		redesignAuditWaitAnomalyCards(t, ctx, mainGroup, 10)
		group := redesignAuditReadAnomalyGroup(t, ctx, mainGroup)
		if !group.Open || !strings.Contains(group.SummaryText, "example/app") ||
			group.CountText != "25" || !strings.Contains(group.SummaryText, "architect") {
			t.Errorf("opened anomaly group = %+v", group)
		}
		redesignAuditPressKey(t, ctx, " ")
		redesignAuditWaitDetails(t, ctx, mainGroup, false)
		redesignAuditPressKey(t, ctx, " ")
		redesignAuditWaitDetails(t, ctx, mainGroup, true)
		redesignAuditWaitAnomalyCards(t, ctx, mainGroup, 10)
		redesignAuditFocus(t, ctx, "disclosure:anomaly:example/app:1")
		redesignAuditPressKey(t, ctx, " ")
		redesignAuditWaitDetails(t, ctx, "anomaly:example/app:1", true)
		redesignAuditFocus(t, ctx, "disclosure:anomaly:example/app:2")
		redesignAuditPressKey(t, ctx, "\r")
		redesignAuditWaitDetails(t, ctx, "anomaly:example/app:2", true)
		settleAppFrames(t, ctx)
		cardLabels, cardRows := redesignAuditAnomalyDetailMap(redesignAuditReadAnomalyCardDetails(t, ctx, "anomaly:example/app:1"))
		if !slices.Contains(cardLabels, "Handled by") || !slices.Contains(cardLabels, "Last recorded") ||
			cardRows["Handled by"].Value != "architect" ||
			cardRows["Last recorded"].Value != "architect: Never" {
			t.Errorf("card details labels=%v rows=%+v", cardLabels, cardRows)
		}
		mainPager := redesignAuditReadPagerByFocus(t, ctx, "pager:"+mainGroup)
		if !mainPager.Found || !slices.Equal(mainPager.Spans, []string{"Show 15 more", "15 not shown"}) {
			t.Errorf("initial card pager = %+v", mainPager)
		}
		redesignAuditFocus(t, ctx, "pager:"+mainGroup)
		redesignAuditPressKey(t, ctx, " ")
		redesignAuditWaitAnomalyCards(t, ctx, mainGroup, 25)
		settleAppFrames(t, ctx)
		if pager := redesignAuditReadPagerByFocus(t, ctx, "pager:"+mainGroup); pager.Found {
			t.Errorf("card pager remained after showing all cards: %+v", pager)
		}
		cards := redesignAuditReadAnomalyCards(t, ctx, mainGroup)
		if len(cards) != 25 || cards[0].Description != "No active anomalies." ||
			cards[0].ID != "1" || cards[1].Description != "bulk anomaly 02" ||
			!cards[0].Open || !cards[1].Open {
			t.Errorf("card summary/raw/open after paging = first %+v second %+v", cards[0], cards[1])
		}

		// Group pager shows all 30 groups and disappears.
		redesignAuditFocus(t, ctx, "pager:anomaly-groups")
		redesignAuditPressKey(t, ctx, "\r")
		redesignAuditWaitAnomalyGroups(t, ctx, 30)
		settleAppFrames(t, ctx)
		if pager := redesignAuditReadPagerByFocus(t, ctx, "pager:anomaly-groups"); pager.Found {
			t.Errorf("group pager remained after showing all groups: %+v", pager)
		}
		if group := redesignAuditReadAnomalyGroup(t, ctx, mainGroup); !group.Open {
			t.Errorf("main group closed after paging groups: %+v", group)
		}
		if cards := redesignAuditReadAnomalyCards(t, ctx, mainGroup); len(cards) != 25 || !cards[0].Open || !cards[1].Open {
			t.Errorf("cards after paging groups = %d first %+v", len(cards), cards)
		}

		// Reasons and signals page 3/20 and 4/20 with remaining counts, then disappear.
		redesignAuditFocus(t, ctx, "pager:reasons")
		redesignAuditPressKey(t, ctx, " ")
		redesignAuditWaitReasonRows(t, ctx, "reasons", 23)
		settleAppFrames(t, ctx)
		reasonsPager = redesignAuditReadPagerByFocus(t, ctx, "pager:reasons")
		if !reasonsPager.Found || !slices.Equal(reasonsPager.Spans, []string{"Show 2 more", "2 not shown"}) {
			t.Errorf("reasons pager after first page = %+v", reasonsPager)
		}
		redesignAuditFocus(t, ctx, "pager:reasons")
		redesignAuditPressKey(t, ctx, " ")
		redesignAuditWaitReasonRows(t, ctx, "reasons", 25)
		settleAppFrames(t, ctx)
		if pager := redesignAuditReadPagerByFocus(t, ctx, "pager:reasons"); pager.Found {
			t.Errorf("reasons pager remained after all rows: %+v", pager)
		}
		redesignAuditFocus(t, ctx, "pager:signals")
		redesignAuditPressKey(t, ctx, "\r")
		redesignAuditWaitReasonRows(t, ctx, "signals", 24)
		settleAppFrames(t, ctx)
		signalsPager = redesignAuditReadPagerByFocus(t, ctx, "pager:signals")
		if !signalsPager.Found || !slices.Equal(signalsPager.Spans, []string{"Show 1 more", "1 not shown"}) {
			t.Errorf("signals pager after first page = %+v", signalsPager)
		}
		redesignAuditFocus(t, ctx, "pager:signals")
		redesignAuditPressKey(t, ctx, "\r")
		redesignAuditWaitReasonRows(t, ctx, "signals", 25)
		settleAppFrames(t, ctx)
		if pager := redesignAuditReadPagerByFocus(t, ctx, "pager:signals"); pager.Found {
			t.Errorf("signals pager remained after all rows: %+v", pager)
		}
		if rows := redesignAuditReadReasonList(t, ctx, "signals").Rows; len(rows) != 25 || rows[24].RenderKey != "reason:signals:24" {
			t.Errorf("signals final rows = %d last=%v", len(rows), rows)
		}

		// ARIA controls/id semantics and unique focus keys.
		aria := redesignAuditReadAria(t, ctx)
		if aria.Total == 0 || aria.WithControls != aria.Total || len(aria.DuplicateIDs) != 0 ||
			len(aria.DuplicateControl) != 0 || len(aria.MissingID) != 0 ||
			len(aria.MissingControl) != 0 || len(aria.ExpandedBad) != 0 {
			t.Errorf("Audit aria semantics = %+v", aria)
		}
		if duplicate := redesignAuditDuplicates(t, ctx); len(duplicate) != 0 {
			t.Errorf("Audit duplicate focus keys after interactions = %v", duplicate)
		}

		// Non-default filter, days, expanded batch, window, pager and focus state survive refresh.
		redesignAuditFocus(t, ctx, "decision-filter:anomaly_dismissal")
		redesignAuditPressKey(t, ctx, " ")
		waitAppCondition(t, ctx, `document.querySelector('[data-focus-key="decision-filter:anomaly_dismissal"]')?.getAttribute('aria-pressed') === 'true'`)
		redesignAuditClickFocusKey(t, ctx, "decision-days:3")
		waitAppCondition(t, ctx, `document.querySelector('[data-focus-key="decision-days:3"]')?.getAttribute('aria-pressed') === 'true'`)
		settleAppFrames(t, ctx)
		if fold := redesignAuditReadDismissalsFold(t, ctx); fold.Found {
			t.Errorf("direct dismissals filter rendered fold: %+v", fold)
		}
		directGroups := redesignAuditReadGroups(t, ctx)
		if len(directGroups) != 1 || directGroups[0].Key != "anomaly_dismissal" ||
			directGroups[0].Title != "Anomaly dismissals" || directGroups[0].Count != "20" ||
			directGroups[0].Note != "in 1 batch by time and reason" {
			t.Errorf("direct dismissals group = %+v", directGroups)
		}
		redesignAuditFocus(t, ctx, "disclosure:"+batchKey)
		redesignAuditFocus(t, ctx, "disclosure:"+batchKey)
		selectionSetup := homepageEval[redesignAuditSelectionView](t, ctx, fmt.Sprintf(`(() => {
			window.scrollTo(0, 240);
			const details = Array.from(document.querySelectorAll('#decisions details[data-state-key]'))
				.find((node) => node.getAttribute('data-state-key') === %s);
			const choice = details ? details.querySelector(':scope > summary .decision-choice') : null;
			const walker = choice ? document.createTreeWalker(choice, NodeFilter.SHOW_TEXT) : null;
			let text = null;
			while (walker && walker.nextNode()) {
				if ((walker.currentNode.textContent || '').includes('state')) {
					text = walker.currentNode;
					break;
				}
			}
			if (!text) return { found: false };
			const range = document.createRange();
			const start = (text.textContent || '').indexOf('state');
			range.setStart(text, start);
			range.setEnd(text, start + 5);
			const selection = window.getSelection();
			selection.removeAllRanges();
			selection.addRange(range);
			return {
				found: true,
				text: selection.toString(),
				start: start,
				node: text.nodeValue || '',
				scrollY: window.scrollY,
			};
		})()`, jsLiteral(batchKey)))
		if !selectionSetup.Found || selectionSetup.Text != "state" || selectionSetup.ScrollY <= 0 {
			t.Fatalf("cannot set selection/scroll: %+v", selectionSetup)
		}
		redesignAuditFocus(t, ctx, "disclosure:"+batchKey)

		beforeFetch := appFetch(t, ctx).Count
		beforeRequests := dashboardRequests.Load()
		beforeURL := homepageEval[string](t, ctx, `window.location.href`)
		redesignAuditRefreshNow(t, ctx)
		if active := redesignAuditActiveFocusKey(t, ctx); active != "disclosure:"+batchKey {
			t.Errorf("refresh lost focus: active %q", active)
		}
		readSelection := func(label string) redesignAuditSelectionView {
			return homepageEval[redesignAuditSelectionView](t, ctx, fmt.Sprintf(`(() => {
				const selection = window.getSelection();
				const choice = document.querySelector('#decisions details[data-state-key="' + %s + '"] > summary .decision-choice');
				return {
					found: true,
					text: selection ? selection.toString() : '',
					start: 0,
					node: choice ? (choice.textContent || '') : '',
					scrollY: window.scrollY,
				};
			})()`, jsLiteral(batchKey)))
		}
		afterRefreshSelection := readSelection("refresh")
		if afterRefreshSelection.Text != "state" || afterRefreshSelection.ScrollY != selectionSetup.ScrollY {
			t.Errorf("refresh state selection/scroll = %+v, want %q and %.1f", afterRefreshSelection, "state", selectionSetup.ScrollY)
		}
		controls = redesignAuditReadControls(t, ctx)
		if controls.Buttons[3].Pressed != "true" {
			t.Errorf("refresh lost filter: %+v", controls.Buttons)
		}
		batch = redesignAuditReadBatchMembers(t, ctx, batchKey)
		if !batch.Open || len(batch.Keys) != 20 || batch.HasPager {
			t.Errorf("refresh lost batch state: %+v", batch)
		}
		if member := redesignAuditReadRow(t, ctx, "decision:example/app:100"); !member.Open {
			t.Errorf("refresh lost member open state: %+v", member)
		}
		if chosen := daysChosen(); chosen != "true true" {
			t.Errorf("refresh lost 3 days and window 30 days: %q", chosen)
		}
		if group := redesignAuditReadAnomalyGroup(t, ctx, mainGroup); !group.Open {
			t.Errorf("refresh lost main group open: %+v", group)
		}
		if cards := redesignAuditReadAnomalyCards(t, ctx, mainGroup); len(cards) != 25 || !cards[0].Open || !cards[1].Open {
			t.Errorf("refresh lost cards/open: %d %+v", len(cards), cards)
		}
		if len(redesignAuditReadAnomalyGroups(t, ctx)) != 30 {
			t.Errorf("refresh lost group pager count")
		}
		if got := len(redesignAuditReadReasonList(t, ctx, "reasons").Rows); got != 25 {
			t.Errorf("refresh reasons rows = %d, want 25", got)
		}
		if got := len(redesignAuditReadReasonList(t, ctx, "signals").Rows); got != 25 {
			t.Errorf("refresh signals rows = %d, want 25", got)
		}
		if after := appFetch(t, ctx).Count; after != beforeFetch+1 {
			t.Errorf("refresh fetched %d times, want 1", after-beforeFetch)
		}
		if after := dashboardRequests.Load(); after != beforeRequests+1 {
			t.Errorf("refresh hit dashboard %d times, want 1", after-beforeRequests)
		}
		if after := homepageEval[string](t, ctx, `window.location.href`); after != beforeURL {
			t.Errorf("refresh changed URL from %q to %q", beforeURL, after)
		}

		current.Store([]byte("{"))
		redesignAuditRefreshNow(t, ctx)
		waitAppCondition(t, ctx, `document.getElementById('status')?.dataset.state === 'stale'`)
		if chosen := daysChosen(); chosen != "true true" {
			t.Errorf("failed read lost 3 days and window 30 days: %q", chosen)
		}
		current.Store(payload)
		redesignAuditRefreshNow(t, ctx)
		waitAppCondition(t, ctx, `document.getElementById('status')?.dataset.state === 'ok'`)

		// Chinese switch preserves state, selection, scroll, focus and makes no requests.
		beforeFetch = appFetch(t, ctx).Count
		beforeRequests = dashboardRequests.Load()
		redesignAuditSwitchChinese(t, ctx)
		if active := redesignAuditActiveFocusKey(t, ctx); active != "disclosure:"+batchKey {
			t.Errorf("Chinese switch lost focus: active %q", active)
		}
		afterChineseSelection := readSelection("chinese")
		if afterChineseSelection.Text != "state" || afterChineseSelection.ScrollY != selectionSetup.ScrollY {
			t.Errorf("Chinese switch selection/scroll = %+v, want %q and %.1f", afterChineseSelection, "state", selectionSetup.ScrollY)
		}
		if after := appFetch(t, ctx).Count; after != beforeFetch {
			t.Errorf("Chinese switch fetched %d times, want 0", after-beforeFetch)
		}
		if after := dashboardRequests.Load(); after != beforeRequests {
			t.Errorf("Chinese switch hit dashboard %d times, want 0", after-beforeRequests)
		}
		if after := homepageEval[string](t, ctx, `window.location.href`); after != beforeURL {
			t.Errorf("Chinese switch changed URL from %q to %q", beforeURL, after)
		}
		if missing := redesignAuditMissingKeys(t, ctx); len(missing) != 0 {
			t.Errorf("Chinese missing keys = %v", missing)
		}
		controls = redesignAuditReadControls(t, ctx)
		if controls.Buttons[3].Pressed != "true" {
			t.Errorf("Chinese switch lost filter: %+v", controls.Buttons)
		}
		batch = redesignAuditReadBatchMembers(t, ctx, batchKey)
		if !batch.Open || len(batch.Keys) != 20 {
			t.Errorf("Chinese switch lost batch state: %+v", batch)
		}
		if member := redesignAuditReadRow(t, ctx, "decision:example/app:100"); !member.Open ||
			member.Question != "Dismiss anomaly 100" {
			t.Errorf("Chinese switch lost member: %+v", member)
		}
		if chosen := daysChosen(); chosen != "true true" {
			t.Errorf("Chinese switch lost 3 days and window 30 days: %q", chosen)
		}
		if cards := redesignAuditReadAnomalyCards(t, ctx, mainGroup); len(cards) != 25 ||
			!cards[0].Open || !cards[1].Open || cards[0].Description != "No active anomalies." {
			t.Errorf("Chinese switch lost cards/raw text: %d first=%+v", len(cards), cards)
		}
		if reasons := redesignAuditReadReasonList(t, ctx, "reasons"); len(reasons.Rows) != 25 ||
			reasons.Rows[0].Text != "Top dismiss reasons" {
			t.Errorf("Chinese switch reasons raw/text = %d first=%+v", len(reasons.Rows), reasons.Rows)
		}
		if signals := redesignAuditReadReasonList(t, ctx, "signals"); len(signals.Rows) != 25 ||
			signals.Rows[0].Text != "Rule improvement signals" {
			t.Errorf("Chinese switch signals raw/text = %d first=%+v", len(signals.Rows), signals.Rows)
		}

		// Switch back to all in Chinese and verify user rows and raw account text.
		redesignAuditFocus(t, ctx, "decision-filter:all")
		redesignAuditPressKey(t, ctx, "\r")
		waitAppCondition(t, ctx, `document.querySelector('[data-focus-key="decision-filter:all"]')?.getAttribute('aria-pressed') === 'true'`)
		settleAppFrames(t, ctx)
		if groups := redesignAuditReadGroups(t, ctx); len(groups) != 2 ||
			groups[0].Key != "user" || len(groups[0].Rows) != 20 || groups[0].HasPager {
			t.Errorf("Chinese all filter groups = %+v", groups)
		}
		if fold := redesignAuditReadDismissalsFold(t, ctx); !fold.Found || !fold.Open {
			t.Errorf("Chinese all filter fold = %+v", fold)
		}
		batch = redesignAuditReadBatchMembers(t, ctx, batchKey)
		if !batch.Open || len(batch.Keys) != 20 || batch.HasPager {
			t.Errorf("Chinese all filter batch = %+v", batch)
		}
		row1 = redesignAuditReadRow(t, ctx, "decision:example/app:1")
		if !row1.Open || row1.Question != "Decisions" || !strings.Contains(row1.Choice, "No active anomalies.") {
			t.Errorf("Chinese collision row = %+v", row1)
		}
		chineseLabels, chineseRows := redesignAuditDetailMap(t, redesignAuditReadDetails(t, ctx, "decision:example/app:1"))
		if len(chineseLabels) != 8 || chineseRows[chineseLabels[0]].Value != "No active anomalies." ||
			chineseRows[chineseLabels[2]].Value != "No repeated dismissal signal." ||
			chineseRows[chineseLabels[3]].Value != "None" ||
			chineseRows[chineseLabels[5]].Value != "Source" {
			t.Errorf("Chinese collision details labels=%v rows=%+v", chineseLabels, chineseRows)
		}
		if !redesignAuditReadRow(t, ctx, "decision:example/app:2").Open {
			t.Error("Chinese all filter lost row 2 open state")
		}
		_, userRows := redesignAuditDetailMap(t, redesignAuditReadDetails(t, ctx, "decision:example/app:2"))
		_, memberRows := redesignAuditDetailMap(t, redesignAuditReadDetails(t, ctx, "decision:example/app:100"))
		if userRows["来源"].Value != "用户" || memberRows["来源"].Value != "会话" {
			t.Errorf("Chinese Source of user and session decisions = %q / %q, want 用户 / 会话",
				userRows["来源"].Value, memberRows["来源"].Value)
		}

		// View switch roundtrip restores filter, window, paging and disclosures.
		beforeFetch = appFetch(t, ctx).Count
		beforeRequests = dashboardRequests.Load()
		redesignAuditClickFocusKey(t, ctx, "nav:work")
		waitAppCondition(t, ctx, `document.querySelector('#views [data-focus-key="nav:work"]')?.getAttribute('aria-current') === 'page'`)
		settleAppFrames(t, ctx)
		redesignAuditClickFocusKey(t, ctx, "nav:audit")
		waitAppCondition(t, ctx, `document.querySelector('#views [data-focus-key="nav:audit"]')?.getAttribute('aria-current') === 'page' && Boolean(document.getElementById('decisions') && document.getElementById('anomalies'))`)
		settleAppFrames(t, ctx)
		controls = redesignAuditReadControls(t, ctx)
		if controls.Buttons[0].Pressed != "true" {
			t.Errorf("view roundtrip lost filter: %+v", controls.Buttons)
		}
		if groups := redesignAuditReadGroups(t, ctx); len(groups) != 2 || len(groups[0].Rows) != 20 || groups[0].HasPager {
			t.Errorf("view roundtrip lost user rows/pager: %+v", groups)
		}
		if !redesignAuditReadRow(t, ctx, "decision:example/app:1").Open ||
			!redesignAuditReadRow(t, ctx, "decision:example/app:2").Open {
			t.Error("view roundtrip lost expanded user rows")
		}
		if fold := redesignAuditReadDismissalsFold(t, ctx); !fold.Open {
			t.Errorf("view roundtrip lost dismissals fold: %+v", fold)
		}
		batch = redesignAuditReadBatchMembers(t, ctx, batchKey)
		if !batch.Open || len(batch.Keys) != 20 || batch.HasPager ||
			!redesignAuditReadRow(t, ctx, "decision:example/app:100").Open {
			t.Errorf("view roundtrip lost batch state: %+v", batch)
		}
		if chosen := daysChosen(); chosen != "true true" {
			t.Errorf("view roundtrip lost 3 days and window 30 days: %q", chosen)
		}
		if len(redesignAuditReadAnomalyGroups(t, ctx)) != 30 {
			t.Errorf("view roundtrip lost groups count")
		}
		if group := redesignAuditReadAnomalyGroup(t, ctx, mainGroup); !group.Open {
			t.Errorf("view roundtrip lost main group: %+v", group)
		}
		if cards := redesignAuditReadAnomalyCards(t, ctx, mainGroup); len(cards) != 25 || !cards[0].Open || !cards[1].Open {
			t.Errorf("view roundtrip lost cards: %d", len(cards))
		}
		if got := len(redesignAuditReadReasonList(t, ctx, "reasons").Rows); got != 25 {
			t.Errorf("view roundtrip reasons rows = %d", got)
		}
		if got := len(redesignAuditReadReasonList(t, ctx, "signals").Rows); got != 25 {
			t.Errorf("view roundtrip signals rows = %d", got)
		}
		if after := appFetch(t, ctx).Count; after != beforeFetch {
			t.Errorf("view roundtrip fetched %d times, want 0", after-beforeFetch)
		}
		if after := dashboardRequests.Load(); after != beforeRequests {
			t.Errorf("view roundtrip hit dashboard %d times, want 0", after-beforeRequests)
		}
		assertRedesignClean(t, ctx)
	})

	t.Run("no horizontal overflow at three widths", func(t *testing.T) {
		ctx, _ := openRedesignAuditPage(t, redesignAuditStateLayoutFixture(), "/?view=audit")
		const longProject = "acme/very-long-project-name-that-should-be-truncated"
		groupKey := "anomaly-group:" + longProject + ":overdue:" + strings.Repeat("session-", 12) + "name"
		cardKey := "anomaly:" + longProject + ":1"
		redesignAuditClickSummary(t, ctx, "decision:"+longProject+":1")
		redesignAuditWaitDetails(t, ctx, "decision:"+longProject+":1", true)
		redesignAuditClickSummary(t, ctx, groupKey)
		redesignAuditWaitAnomalyCards(t, ctx, groupKey, 1)
		redesignAuditClickSummary(t, ctx, cardKey)
		redesignAuditWaitDetails(t, ctx, cardKey, true)
		for _, width := range []int{1200, 900, 360} {
			if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), 900)); err != nil {
				t.Fatalf("setting %dpx viewport: %v", width, err)
			}
			settleAppFrames(t, ctx)
			view := redesignAuditReadWidth(t, ctx)
			if view.InnerWidth != width {
				t.Errorf("width %d viewport innerWidth = %d", width, view.InnerWidth)
			}
			if view.DocOverflow > 1 || view.BodyOverflow > 1 || view.ContentOverflow > 1 ||
				view.DecisionsOverflow > 1 || view.AnomaliesOverflow > 1 {
				t.Errorf("width %d horizontal overflow = %+v", width, view)
			}
			if width == 1200 {
				if view.Columns != 2 || !view.SideBySide || view.Stacked {
					t.Errorf("1200px layout = %+v, want two side-by-side columns", view)
				}
			} else if view.Columns != 1 || !view.Stacked || view.SideBySide {
				t.Errorf("%dpx layout = %+v, want natural single column", width, view)
			}
		}
		assertRedesignClean(t, ctx)
	})
}
