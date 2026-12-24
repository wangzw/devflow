//go:build perf

package dashboard

import (
	"context"
	"testing"

	"github.com/chromedp/chromedp"
)

func startRedesignAuditLongTasks(t *testing.T, ctx context.Context) {
	t.Helper()
	if !homepageEval[bool](t, ctx, `(() => {
		if (!globalThis.PerformanceObserver || !PerformanceObserver.supportedEntryTypes ||
			!PerformanceObserver.supportedEntryTypes.includes('longtask')) return false;
		window.__auditLongTasks = [];
		window.__auditLongTaskObserver = new PerformanceObserver((list) => {
			for (const entry of list.getEntries()) window.__auditLongTasks.push(entry.duration);
		});
		window.__auditLongTaskObserver.observe({ entryTypes: ['longtask'] });
		return true;
	})()`) {
		t.Fatal("longtask PerformanceObserver is unavailable")
	}
}

// takeRedesignAuditLongTasks returns the durations of the long tasks since the
// last call and starts a new collection.
func takeRedesignAuditLongTasks(t *testing.T, ctx context.Context) []float64 {
	t.Helper()
	settleAppFrames(t, ctx)
	return homepageEval[[]float64](t, ctx, `(() => {
		for (const entry of window.__auditLongTaskObserver.takeRecords()) window.__auditLongTasks.push(entry.duration);
		const tasks = window.__auditLongTasks.slice();
		window.__auditLongTasks = [];
		return tasks;
	})()`)
}

// assertRedesignAuditLongTasks checks the long tasks against the longest
// allowed task and, when total is positive, the allowed sum.
func assertRedesignAuditLongTasks(t *testing.T, label string, tasks []float64, total, longest float64) {
	t.Helper()
	sum, top := 0.0, 0.0
	for _, task := range tasks {
		sum += task
		top = max(top, task)
	}
	t.Logf("%s: %d long tasks, total %.1fms, longest %.1fms", label, len(tasks), sum, top)
	if total > 0 && sum > total {
		t.Errorf("%s: long tasks total %.1fms, want at most %.0fms (%v)", label, sum, total, tasks)
	}
	if top > longest {
		t.Errorf("%s: longest task %.1fms, want at most %.0fms (%v)", label, top, longest, tasks)
	}
}

// TestRedesignAuditStressPerf checks the Audit view's long-task budget on
// stress data: 16 seconds of refresh rounds at most 1000ms in total and no
// task over 200ms, and no task over 200ms for one expand or one page, before
// and after 12 anomaly groups are open; make perf runs it.
func TestRedesignAuditStressPerf(t *testing.T) {
	raw := redesignAuditStressFixture(t)
	ctx, requests := openRedesignAuditStressPage(t, raw, "/redesign/?view=audit", "en-US")
	if _, err := chromedp.Run(ctx, chromedp.EmulateViewport(1440, 900)); err != nil {
		t.Fatalf("setting 1440px viewport: %v", err)
	}
	settleAppFrames(t, ctx)
	startRedesignAuditLongTasks(t, ctx)

	if refresh := advanceRedesignAuditStress(t, ctx, requests); refresh.Dashboard != 3 {
		t.Fatalf("stress dashboard refresh cycles = %d, want exactly 3", refresh.Dashboard)
	}
	assertRedesignAuditLongTasks(t, "16s of refresh rounds", takeRedesignAuditLongTasks(t, ctx), 1000, 200)

	const firstGroup = `#anomalies details.anomaly-group`
	if click := clickRedesignAuditStress(t, ctx, firstGroup+` > summary`); !click.Found || !click.Hit {
		t.Fatalf("stress anomaly group not clickable: %+v", click)
	}
	waitAppCondition(t, ctx, `Boolean(document.querySelector(`+jsLiteral(firstGroup)+`)?.open)`)
	assertRedesignAuditLongTasks(t, "expanding an anomaly group", takeRedesignAuditLongTasks(t, ctx), 0, 200)

	if click := clickRedesignAuditStress(t, ctx, `#anomalies [data-focus-key="pager:anomaly-groups"]`); !click.Found || !click.Hit {
		t.Fatalf("stress anomaly group pager not clickable: %+v", click)
	}
	waitAppCondition(t, ctx, `document.querySelectorAll('#anomalies details.anomaly-group').length === 36`)
	assertRedesignAuditLongTasks(t, "paging anomaly groups", takeRedesignAuditLongTasks(t, ctx), 0, 200)

	homepageEval[bool](t, ctx, `(() => {
		const closed = Array.from(document.querySelectorAll('#anomalies details.anomaly-group:not([open]) > summary'));
		for (const summary of closed.slice(-11)) summary.click();
		return true;
	})()`)
	waitAppCondition(t, ctx, `document.querySelectorAll('#anomalies details.anomaly-group[open]').length === 12`)
	takeRedesignAuditLongTasks(t, ctx)

	const firstDecision = `#decisions [data-decision-group="user"] .pager > details`
	if click := clickRedesignAuditStress(t, ctx, firstDecision+` > summary`); !click.Found || !click.Hit {
		t.Fatalf("stress decision disclosure not clickable: %+v", click)
	}
	waitAppCondition(t, ctx, `Boolean(document.querySelector(`+jsLiteral(firstDecision)+`)?.open)`)
	assertRedesignAuditLongTasks(t, "expanding a decision with 12 open groups", takeRedesignAuditLongTasks(t, ctx), 0, 200)

	if click := clickRedesignAuditStress(t, ctx, `#decisions [data-focus-key="pager:decisions:user"]`); !click.Found || !click.Hit {
		t.Fatalf("stress decisions pager not clickable: %+v", click)
	}
	waitAppCondition(t, ctx, `document.querySelectorAll(`+jsLiteral(firstDecision)+`).length === 45`)
	assertRedesignAuditLongTasks(t, "paging user decisions with 12 open groups", takeRedesignAuditLongTasks(t, ctx), 0, 200)

	if refresh := advanceRedesignAuditStress(t, ctx, requests); refresh.Dashboard != 3 {
		t.Fatalf("stress dashboard refresh cycles with 12 open groups = %d, want exactly 3", refresh.Dashboard)
	}
	assertRedesignAuditLongTasks(t, "16s of refresh rounds with 12 open groups", takeRedesignAuditLongTasks(t, ctx), 1000, 200)
}
