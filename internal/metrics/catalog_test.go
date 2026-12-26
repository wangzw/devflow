package metrics_test

import (
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/metrics"
)

type expectedLabel struct {
	name   string
	kind   metrics.LabelKind
	values []string
}

type expectedMetric struct {
	name   string
	typ    metrics.MetricType
	unit   string
	help   string
	labels []expectedLabel
	bounds []float64
}

func anyLabel(name string) expectedLabel {
	return expectedLabel{name: name, kind: metrics.LabelKindAny}
}

func enumLabel(name string, values ...string) expectedLabel {
	return expectedLabel{name: name, kind: metrics.LabelKindEnum, values: values}
}

func projectLabel() expectedLabel {
	return expectedLabel{name: "project", kind: metrics.LabelKindProject}
}

func goldenStatusCodes() []string {
	out := make([]string, 0, 500)
	for code := 100; code <= 599; code++ {
		out = append(out, strconv.Itoa(code))
	}
	return out
}

func goldenOperationValues() []string {
	return []string{
		"train.status", "train.submit", "train.cancel", "train.retry", "train.accept",
		"train.segment", "train.report", "train.sync", "train.pause", "train.resume",
		"train.claim", "train.release", "train.config", "observe.trains", "observe.train", "observe.changes",
		"observe.report", "observe.metrics",
	}
}

func goldenObserveOperationValues() []string {
	return []string{
		"observe.trains", "observe.train", "observe.changes", "observe.report", "observe.metrics",
	}
}

func goldenEventsWaitOperationValues() []string {
	return []string{"observe.changes"}
}

func goldenGitHubMethodValues() []string {
	return []string{
		"BranchHead", "CheckRuns", "CommitStatuses", "WorkflowRuns", "WorkflowRun", "WorkflowRunAttempt",
		"RunJobs", "InProgressJobs", "JobLog", "RequiredChecks", "Runners",
		"CompareCommits", "FindCheckRequest", "EnsureCheckRequest", "CloseCheckRequest", "DeleteBranch", "UpdateRef",
		"RerunFailedJobs", "CancelRun",
	}
}

func goldenSegmentStateValues() []string {
	return []string{"accepted", "checking", "passed", "failed"}
}

func goldenBlockedReasonValues() []string {
	return []string{
		"failure_pending", "branch_protected", "breakage", "paused",
		"resources", "predecessor_not_landed", "waiting_for_check", "none",
	}
}

func goldenVoidedReasonValues() []string {
	return []string{
		"cancelled", "superseded", "timeout", "target_changed",
		"urgent_insert", "branch_changed", "target_missing",
	}
}

func goldenCheckResultValues() []string {
	return []string{"passed", "failed", "other"}
}

func goldenKindValues() []string {
	return []string{"segment", "urgent"}
}

func goldenOutcomeValues() []string {
	return []string{"landed", "voided"}
}

func goldenFailureActionValues() []string {
	return []string{
		"retry", "accept", "cancel", "timeout", "superseded", "urgent_insert",
		"target_changed", "branch_changed", "target_missing",
	}
}

func goldenEventTypeValues() []string {
	return []string{
		"segment_accepted", "segment_retry_requested", "run_started", "run_finished",
		"segment_failed", "segment_passed", "segment_voided", "segment_blocked",
		"segment_landed", "target_breakage_opened", "target_breakage_closed",
		"target_paused", "target_resumed", "target_changed_externally",
		"target_missing", "target_capacity_available",
		"submit_window_claimed", "submit_window_granted", "submit_window_ended",
	}
}

func goldenReportLongBounds() []float64 {
	return []float64{5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200}
}

func goldenReportShortBounds() []float64 {
	return []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800}
}

func goldenBreakageBounds() []float64 {
	return []float64{60, 300, 600, 1800, 3600, 14400, 86400}
}

func goldenOperationBounds() []float64 {
	return []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}
}

func goldenEventsWaitBounds() []float64 {
	return []float64{0.1, 0.5, 1, 2.5, 5, 10, 20, 30}
}

func goldenGitHubRequestBounds() []float64 {
	return []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20}
}

func goldenTickBounds() []float64 {
	return []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5}
}

func goldenNotificationDeliveryChannelValues() []string {
	return []string{"subscription", "poll_after_wake", "poll"}
}

func goldenNotificationDeliveryBounds() []float64 {
	return []float64{0.1, 0.5, 1, 5, 15, 30, 60, 120, 300, 600, 1800, 3600, 14400}
}

func goldenMetrics() []expectedMetric {
	target := anyLabel("target")
	return []expectedMetric{
		{
			name: "devflow_open_segments", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "Number of open merge segments by state.",
			labels: []expectedLabel{target, enumLabel("state", goldenSegmentStateValues()...), projectLabel()},
		},
		{
			name: "devflow_queue_depth", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "Number of open merge segments queued for the target.",
			labels: []expectedLabel{target, projectLabel()},
		},
		{
			name: "devflow_blocked_segments", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "Number of open merge segments by blocking reason.",
			labels: []expectedLabel{target, enumLabel("reason", goldenBlockedReasonValues()...), projectLabel()},
		},
		{
			name: "devflow_target_broken", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "Whether the target is broken (1) or not (0).",
			labels: []expectedLabel{target, projectLabel()},
		},
		{
			name: "devflow_target_paused", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "Whether the target is paused (1) or not (0).",
			labels: []expectedLabel{target, projectLabel()},
		},
		{
			name: "devflow_oldest_segment_age_seconds", typ: metrics.MetricTypeGauge, unit: "s",
			help:   "Age in seconds of the oldest open merge segment by state.",
			labels: []expectedLabel{target, enumLabel("state", goldenSegmentStateValues()...), projectLabel()},
		},
		{
			name: "devflow_resources_available", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "Available resource slots by target and pool.",
			labels: []expectedLabel{target, anyLabel("pool"), projectLabel()},
		},
		{
			name: "devflow_first_pass_ratio", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "First-pass success ratio over the 30-day window.",
			labels: []expectedLabel{target, projectLabel()},
		},
		{
			name: "devflow_time_to_land_seconds", typ: metrics.MetricTypeGauge, unit: "s",
			help:   "Median time in seconds to land a segment over the 30-day window.",
			labels: []expectedLabel{target, projectLabel()},
		},
		{
			name: "devflow_last_observed_timestamp_seconds", typ: metrics.MetricTypeGauge, unit: "s",
			help:   "Unix timestamp in seconds of the last observed snapshot.",
			labels: []expectedLabel{target, projectLabel()},
		},
		{
			name: "devflow_landed_30d", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "Number of segments landed in the 30-day window.",
			labels: []expectedLabel{target, projectLabel()},
		},
		{
			name: "devflow_voided_30d", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "Number of segments voided in the 30-day window by reason.",
			labels: []expectedLabel{target, enumLabel("reason", goldenVoidedReasonValues()...), projectLabel()},
		},
		{
			name: "devflow_check_runs_30d", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "Number of check runs in the 30-day window by result.",
			labels: []expectedLabel{target, enumLabel("result", goldenCheckResultValues()...), projectLabel()},
		},
		{
			name: "devflow_retries_30d", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "Number of accepted retry operations in the 30-day window.",
			labels: []expectedLabel{target, projectLabel()},
		},
		{
			name: "devflow_urgent_inserts_30d", typ: metrics.MetricTypeGauge, unit: "1",
			help:   "Number of urgent segments accepted in the 30-day window.",
			labels: []expectedLabel{target, projectLabel()},
		},
		{
			name: "devflow_check_run_duration_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help:   "Duration in seconds of check runs by result.",
			labels: []expectedLabel{target, enumLabel("result", goldenCheckResultValues()...), projectLabel()},
			bounds: goldenReportLongBounds(),
		},
		{
			name: "devflow_check_duration_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help:   "Duration in seconds of required check runs by result.",
			labels: []expectedLabel{target, enumLabel("result", goldenCheckResultValues()...), projectLabel()},
			bounds: goldenReportLongBounds(),
		},
		{
			name: "devflow_check_wait_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help:   "Wait in seconds from segment acceptance to the first check run by kind.",
			labels: []expectedLabel{target, enumLabel("kind", goldenKindValues()...), projectLabel()},
			bounds: goldenReportShortBounds(),
		},
		{
			name: "devflow_land_wait_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help:   "Wait in seconds from checks passing to landing.",
			labels: []expectedLabel{target, projectLabel()},
			bounds: goldenReportShortBounds(),
		},
		{
			name: "devflow_failure_wait_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help:   "Wait in seconds of failed segments until resolution by action.",
			labels: []expectedLabel{target, enumLabel("action", goldenFailureActionValues()...), projectLabel()},
			bounds: goldenReportShortBounds(),
		},
		{
			name: "devflow_segment_duration_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help: "Total duration in seconds of segments by kind and outcome.",
			labels: []expectedLabel{
				target,
				enumLabel("kind", goldenKindValues()...),
				enumLabel("outcome", goldenOutcomeValues()...),
				projectLabel(),
			},
			bounds: goldenReportLongBounds(),
		},
		{
			name: "devflow_breakage_duration_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help:   "Duration in seconds of target breakages.",
			labels: []expectedLabel{target, projectLabel()},
			bounds: goldenBreakageBounds(),
		},
		{
			name: "devflow_operation_duration_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help: "Duration in seconds of operation handling excluding long-poll waits.",
			labels: []expectedLabel{
				enumLabel("operation", goldenOperationValues()...),
				enumLabel("status", goldenStatusCodes()...),
				projectLabel(),
			},
			bounds: goldenOperationBounds(),
		},
		{
			name: "devflow_events_wait_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help: "Actual long-poll wait in seconds by operation.",
			labels: []expectedLabel{
				enumLabel("operation", goldenEventsWaitOperationValues()...),
				projectLabel(),
			},
			bounds: goldenEventsWaitBounds(),
		},
		{
			name: "devflow_github_request_duration_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help: "Duration in seconds of GitHub REST requests by method and outcome.",
			labels: []expectedLabel{
				enumLabel("method", goldenGitHubMethodValues()...),
				enumLabel("outcome", "ok", "error", "not_declared"),
				projectLabel(),
			},
			bounds: goldenGitHubRequestBounds(),
		},
		{
			name: "devflow_tick_duration_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help:   "Duration in seconds of a target actor tick.",
			labels: []expectedLabel{target, projectLabel()},
			bounds: goldenTickBounds(),
		},
		{
			name: "devflow_notification_delivery_seconds", typ: metrics.MetricTypeHistogram, unit: "s",
			help:   "Seconds from notification creation to first delivery to a recipient session by channel.",
			labels: []expectedLabel{enumLabel("channel", goldenNotificationDeliveryChannelValues()...), projectLabel()},
			bounds: goldenNotificationDeliveryBounds(),
		},
		{
			name: "devflow_observe_requests_total", typ: metrics.MetricTypeCounter, unit: "1",
			help: "Total number of observe requests handled by this process.",
			labels: []expectedLabel{
				enumLabel("operation", goldenObserveOperationValues()...),
				enumLabel("status", goldenStatusCodes()...),
				projectLabel(),
			},
		},
		{
			name: "devflow_observe_events_delivered_total", typ: metrics.MetricTypeCounter, unit: "1",
			help:   "Total number of events delivered in change pages by this process.",
			labels: []expectedLabel{enumLabel("type", goldenEventTypeValues()...), projectLabel()},
		},
		{
			name: "devflow_observe_schema_incompatible_total", typ: metrics.MetricTypeCounter, unit: "1",
			help:   "Total number of events with an unsupported schema major version encountered by this process.",
			labels: []expectedLabel{target, anyLabel("event_type"), projectLabel()},
		},
	}
}

func goldenByName(t *testing.T) map[string]expectedMetric {
	t.Helper()
	out := make(map[string]expectedMetric)
	for _, metric := range goldenMetrics() {
		if _, exists := out[metric.name]; exists {
			t.Fatalf("duplicate golden metric %q", metric.name)
		}
		out[metric.name] = metric
	}
	if len(out) != 30 {
		t.Fatalf("golden metric count = %d, want 30", len(out))
	}
	return out
}

func assertDevflowMetricName(t *testing.T, name string) {
	t.Helper()
	if !strings.HasPrefix(name, "devflow_") {
		t.Errorf("metric %q lacks devflow_ prefix", name)
	}
}

func TestCatalogHas29MetricsWithExactTypesUnitsAndMetadata(t *testing.T) {
	golden := goldenByName(t)
	got := metrics.Catalog()
	if len(got) != 30 {
		t.Fatalf("Catalog() returned %d metrics, want 30", len(got))
	}

	typeCounts := map[metrics.MetricType]int{}
	seen := make(map[string]bool, len(got))
	for i, def := range got {
		if i > 0 && got[i-1].Name >= def.Name {
			t.Fatalf("Catalog() not strictly sorted by name: %q followed by %q", got[i-1].Name, def.Name)
		}
		assertDevflowMetricName(t, def.Name)
		if seen[def.Name] {
			t.Fatalf("Catalog() contains duplicate metric %q", def.Name)
		}
		seen[def.Name] = true
		want, ok := golden[def.Name]
		if !ok {
			t.Fatalf("Catalog() contains unexpected metric %q", def.Name)
		}
		if def.Type != want.typ {
			t.Errorf("%s type = %q, want %q", def.Name, def.Type, want.typ)
		}
		if def.Unit != want.unit {
			t.Errorf("%s unit = %q, want %q", def.Name, def.Unit, want.unit)
		}
		if def.Help != want.help {
			t.Errorf("%s help = %q, want %q", def.Name, def.Help, want.help)
		}
		if def.Type == metrics.MetricTypeHistogram && len(def.Bounds) == 0 {
			t.Errorf("%s histogram has empty bounds", def.Name)
		}
		if def.Type != metrics.MetricTypeHistogram && len(def.Bounds) != 0 {
			t.Errorf("%s non-histogram has bounds %v", def.Name, def.Bounds)
		}
		if def.Type == metrics.MetricTypeHistogram && def.Bounds == nil {
			t.Errorf("%s histogram bounds are nil", def.Name)
		}
		typeCounts[def.Type]++
	}

	if len(seen) != len(golden) {
		t.Fatalf("Catalog() has %d unique metrics, want %d", len(seen), len(golden))
	}
	for name := range golden {
		if !seen[name] {
			t.Errorf("Catalog() missing metric %q", name)
		}
	}
	wantCounts := map[metrics.MetricType]int{
		metrics.MetricTypeGauge:     15,
		metrics.MetricTypeHistogram: 12,
		metrics.MetricTypeCounter:   3,
	}
	if !reflect.DeepEqual(typeCounts, wantCounts) {
		t.Fatalf("type counts = %v, want %v", typeCounts, wantCounts)
	}
}

func TestCatalogUsesDevflowMetricNamesOnly(t *testing.T) {
	defs := metrics.Catalog()
	if len(defs) != 30 {
		t.Fatalf("Catalog() returned %d metrics, want 30", len(defs))
	}
	plain := 0
	observe := 0
	for _, def := range defs {
		assertDevflowMetricName(t, def.Name)
		switch {
		case strings.HasPrefix(def.Name, "devflow_observe_"):
			observe++
		case strings.HasPrefix(def.Name, "devflow_"):
			plain++
		}
		if _, ok := metrics.LookupMetric(def.Name); !ok {
			t.Errorf("LookupMetric(%q) returned false", def.Name)
		}
	}
	if _, ok := metrics.LookupMetric("unknown_metric_xyz"); ok {
		t.Errorf("LookupMetric accepts unknown metric name %q", "unknown_metric_xyz")
	}
	if plain != 27 || observe != 3 {
		t.Fatalf("prefix counts = %d devflow_* and %d devflow_observe_*, want 27 and 3", plain, observe)
	}
}

func TestCatalogHistogramBucketsMatchReference(t *testing.T) {
	golden := goldenByName(t)
	matched := 0
	for _, def := range metrics.Catalog() {
		want := golden[def.Name]
		if def.Type != metrics.MetricTypeHistogram {
			if def.Bounds != nil {
				t.Errorf("%s non-histogram bounds = %v, want nil", def.Name, def.Bounds)
			}
			continue
		}
		matched++
		if !slices.Equal(def.Bounds, want.bounds) {
			t.Errorf("%s bounds = %v, want %v", def.Name, def.Bounds, want.bounds)
		}
		if len(def.Bounds) != len(want.bounds) {
			t.Errorf("%s bounds length = %d, want %d", def.Name, len(def.Bounds), len(want.bounds))
		}
	}
	if matched != 12 {
		t.Fatalf("checked %d histograms, want 12", matched)
	}
}

func TestCatalogLabelEnumsAndProjectConstraint(t *testing.T) {
	golden := goldenByName(t)
	type enumCardinality struct {
		metric string
		label  string
		count  int
	}
	wantCardinalities := []enumCardinality{
		{"devflow_open_segments", "state", 4},
		{"devflow_oldest_segment_age_seconds", "state", 4},
		{"devflow_blocked_segments", "reason", 8},
		{"devflow_voided_30d", "reason", 7},
		{"devflow_check_runs_30d", "result", 3},
		{"devflow_check_run_duration_seconds", "result", 3},
		{"devflow_check_duration_seconds", "result", 3},
		{"devflow_check_wait_seconds", "kind", 2},
		{"devflow_failure_wait_seconds", "action", 9},
		{"devflow_segment_duration_seconds", "kind", 2},
		{"devflow_segment_duration_seconds", "outcome", 2},
		{"devflow_operation_duration_seconds", "operation", 18},
		{"devflow_operation_duration_seconds", "status", 500},
		{"devflow_events_wait_seconds", "operation", 1},
		{"devflow_github_request_duration_seconds", "method", 19},
		{"devflow_github_request_duration_seconds", "outcome", 3},
		{"devflow_notification_delivery_seconds", "channel", 3},
		{"devflow_observe_requests_total", "operation", 5},
		{"devflow_observe_requests_total", "status", 500},
		{"devflow_observe_events_delivered_total", "type", 19},
	}
	cardinalities := make(map[string]map[string]int)
	for _, item := range wantCardinalities {
		if cardinalities[item.metric] == nil {
			cardinalities[item.metric] = make(map[string]int)
		}
		cardinalities[item.metric][item.label] = item.count
	}

	for _, def := range metrics.Catalog() {
		want := golden[def.Name]
		if len(def.Labels) != len(want.labels) {
			t.Errorf("%s label count = %d, want %d", def.Name, len(def.Labels), len(want.labels))
		}

		projectCount := 0
		for _, label := range def.Labels {
			if label.Name == "project" {
				projectCount++
				if label.Kind != metrics.LabelKindProject {
					t.Errorf("%s project label kind = %q, want %q", def.Name, label.Kind, metrics.LabelKindProject)
				}
				if label.Values != nil {
					t.Errorf("%s project label values = %v, want nil", def.Name, label.Values)
				}
				if slices.Contains(label.Values, "project") {
					t.Errorf("%s project label Values must not contain project", def.Name)
				}
			}
		}
		if projectCount != 1 {
			t.Errorf("%s has %d project labels, want exactly 1", def.Name, projectCount)
		}

		for i, label := range def.Labels {
			if i >= len(want.labels) {
				break
			}
			wantLabel := want.labels[i]
			if label.Name != wantLabel.name {
				t.Errorf("%s label[%d] name = %q, want %q", def.Name, i, label.Name, wantLabel.name)
			}
			if label.Kind != wantLabel.kind {
				t.Errorf("%s label %q kind = %q, want %q", def.Name, label.Name, label.Kind, wantLabel.kind)
			}
			if !slices.Equal(label.Values, wantLabel.values) {
				t.Errorf("%s label %q values = %v, want %v", def.Name, label.Name, label.Values, wantLabel.values)
			}
			switch label.Kind {
			case metrics.LabelKindEnum:
				if len(label.Values) == 0 || label.Values == nil {
					t.Errorf("%s enum label %q has no values", def.Name, label.Name)
				}
				seen := make(map[string]bool, len(label.Values))
				for _, value := range label.Values {
					if value == "" {
						t.Errorf("%s enum label %q contains empty value", def.Name, label.Name)
					}
					if value == "project" {
						t.Errorf("%s enum label %q contains project", def.Name, label.Name)
					}
					if seen[value] {
						t.Errorf("%s enum label %q duplicates value %q", def.Name, label.Name, value)
					}
					seen[value] = true
				}
				if wantCount, ok := cardinalities[def.Name][label.Name]; ok && len(label.Values) != wantCount {
					t.Errorf("%s enum label %q count = %d, want %d", def.Name, label.Name, len(label.Values), wantCount)
				}
			case metrics.LabelKindAny:
				if label.Values != nil {
					t.Errorf("%s any label %q values = %v, want nil", def.Name, label.Name, label.Values)
				}
			case metrics.LabelKindProject:
				if label.Name != "project" {
					t.Errorf("%s project kind label name = %q, want project", def.Name, label.Name)
				}
			default:
				t.Errorf("%s label %q has unknown kind %q", def.Name, label.Name, label.Kind)
			}
		}

		for labelName := range cardinalities[def.Name] {
			found := false
			for _, label := range def.Labels {
				if label.Name == labelName && label.Kind == metrics.LabelKindEnum {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("%s missing enum label %q", def.Name, labelName)
			}
		}
	}

	checkEnum := func(metricName, labelName string, want ...string) {
		t.Helper()
		def, ok := metrics.LookupMetric(metricName)
		if !ok {
			t.Fatalf("LookupMetric(%q) not found", metricName)
		}
		for _, label := range def.Labels {
			if label.Name != labelName {
				continue
			}
			if label.Kind != metrics.LabelKindEnum {
				t.Fatalf("%s label %q kind = %q, want enum", metricName, labelName, label.Kind)
			}
			if !slices.Equal(label.Values, want) {
				t.Fatalf("%s label %q values = %v, want %v", metricName, labelName, label.Values, want)
			}
			return
		}
		t.Fatalf("%s missing label %q", metricName, labelName)
	}
	checkEnum("devflow_operation_duration_seconds", "operation", goldenOperationValues()...)
	checkEnum("devflow_operation_duration_seconds", "status", goldenStatusCodes()...)
	checkEnum("devflow_observe_requests_total", "operation", goldenObserveOperationValues()...)
	checkEnum("devflow_observe_requests_total", "status", goldenStatusCodes()...)
	checkEnum("devflow_github_request_duration_seconds", "method", goldenGitHubMethodValues()...)
	checkEnum("devflow_github_request_duration_seconds", "outcome", "ok", "error", "not_declared")
	checkEnum("devflow_events_wait_seconds", "operation", goldenEventsWaitOperationValues()...)
	checkEnum("devflow_segment_duration_seconds", "kind", goldenKindValues()...)
	checkEnum("devflow_segment_duration_seconds", "outcome", goldenOutcomeValues()...)
	checkEnum("devflow_open_segments", "state", goldenSegmentStateValues()...)
	checkEnum("devflow_blocked_segments", "reason", goldenBlockedReasonValues()...)
	checkEnum("devflow_voided_30d", "reason", goldenVoidedReasonValues()...)
	checkEnum("devflow_check_runs_30d", "result", goldenCheckResultValues()...)
	checkEnum("devflow_check_wait_seconds", "kind", goldenKindValues()...)
	checkEnum("devflow_failure_wait_seconds", "action", goldenFailureActionValues()...)
	checkEnum("devflow_observe_events_delivered_total", "type", goldenEventTypeValues()...)
	checkEnum("devflow_notification_delivery_seconds", "channel", goldenNotificationDeliveryChannelValues()...)
}

func TestCatalogLookupAndCopies(t *testing.T) {
	// LookupMetric hits and misses.
	for _, def := range metrics.Catalog() {
		got, ok := metrics.LookupMetric(def.Name)
		if !ok {
			t.Fatalf("LookupMetric(%q) returned false", def.Name)
		}
		if !reflect.DeepEqual(got, def) {
			t.Errorf("LookupMetric(%q) = %#v, want %#v", def.Name, got, def)
		}
	}
	for _, name := range []string{"", "missing_metric", "devflow_open_segments_extra", "unknown_metric_xyz"} {
		got, ok := metrics.LookupMetric(name)
		if ok {
			t.Errorf("LookupMetric(%q) returned true, want false", name)
		}
		if !reflect.DeepEqual(got, metrics.MetricDefinition{}) {
			t.Errorf("LookupMetric(%q) = %#v, want zero value", name, got)
		}
	}

	// Mutating Catalog output must not affect later calls.
	baseline := metrics.Catalog()
	if !sort.SliceIsSorted(baseline, func(i, j int) bool { return baseline[i].Name < baseline[j].Name }) {
		t.Fatalf("Catalog() is not sorted by name")
	}
	mutated := metrics.Catalog()
	for i := range mutated {
		mutated[i].Name = "mutated"
		mutated[i].Help = "mutated"
		mutated[i].Type = metrics.MetricTypeCounter
		mutated[i].Labels = append(mutated[i].Labels, metrics.LabelDefinition{Name: "extra"})
		for j := range mutated[i].Labels {
			mutated[i].Labels[j].Name = "mutated"
			mutated[i].Labels[j].Kind = metrics.LabelKindAny
			if mutated[i].Labels[j].Values != nil {
				mutated[i].Labels[j].Values[0] = "mutated"
				mutated[i].Labels[j].Values = append(mutated[i].Labels[j].Values, "extra")
			}
		}
		if mutated[i].Bounds != nil {
			mutated[i].Bounds[0] = -1
			mutated[i].Bounds = append(mutated[i].Bounds, 99999)
		}
	}
	fresh := metrics.Catalog()
	if !reflect.DeepEqual(fresh, baseline) {
		t.Fatalf("Catalog() output mutation leaked into a later Catalog() call")
	}

	// Mutating LookupMetric output must not affect later calls.
	def, ok := metrics.LookupMetric("devflow_operation_duration_seconds")
	if !ok {
		t.Fatalf("LookupMetric(devflow_operation_duration_seconds) returned false")
	}
	before, _ := metrics.LookupMetric(def.Name)
	def.Name = "mutated"
	def.Bounds[0] = -1
	def.Bounds = append(def.Bounds, 1000)
	for i := range def.Labels {
		def.Labels[i].Name = "mutated"
		if def.Labels[i].Values != nil {
			def.Labels[i].Values[0] = "mutated"
			def.Labels[i].Values = append(def.Labels[i].Values, "extra")
		}
	}
	def.Labels = append(def.Labels, metrics.LabelDefinition{Name: "extra"})
	after, ok := metrics.LookupMetric(before.Name)
	if !ok {
		t.Fatalf("LookupMetric(%q) returned false after mutation", before.Name)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("LookupMetric output mutation leaked into a later LookupMetric call")
	}
	if !reflect.DeepEqual(metrics.Catalog(), baseline) {
		t.Fatalf("LookupMetric output mutation leaked into Catalog()")
	}
}

func TestValidProject(t *testing.T) {
	valid := []string{
		"alice/repo",
		"a/b",
		"owner/my-repo",
		"org.name/repo_name",
		"ACME/APP",
		"a.b-c_d/e.f-g_h",
	}
	for _, name := range valid {
		if !metrics.ValidProject(name) {
			t.Errorf("ValidProject(%q) = false, want true", name)
		}
	}

	invalid := []string{
		"",
		"   ",
		"repo",
		"owner",
		"/repo",
		"owner/",
		" /repo",
		"owner/ ",
		"  /  ",
		"/",
		"//",
		"a//b",
		"owner//repo",
		"owner/repo/extra",
		"owner/repo/sub/deep",
		"a/ /b",
		" / / ",
		" owner / repo ",
		"a/ b",
		" a/b",
		"owner /repo",
		"owner/ repo",
		"owner\t/repo",
		"owner/repo\n",
		"owner/re\x00po",
		"owner/repo\x7f",
		"./repo",
		"../repo",
		"owner/.",
		"owner/..",
		"owner@1/repo",
		"owner/repo@1",
	}
	for _, name := range invalid {
		if metrics.ValidProject(name) {
			t.Errorf("ValidProject(%q) = true, want false", name)
		}
	}
}

func TestValidLabelsRejectsMissingProjectAndWrongEnums(t *testing.T) {
	validLabelsFor := func(def metrics.MetricDefinition) metrics.Labels {
		labels := make(metrics.Labels, len(def.Labels))
		for _, label := range def.Labels {
			switch label.Kind {
			case metrics.LabelKindProject:
				labels[label.Name] = "acme/app"
			case metrics.LabelKindEnum:
				if len(label.Values) == 0 {
					t.Fatalf("%s enum label %q has no values", def.Name, label.Name)
				}
				labels[label.Name] = label.Values[0]
			case metrics.LabelKindAny:
				labels[label.Name] = "value"
			}
		}
		return labels
	}
	cloneLabels := func(labels metrics.Labels) metrics.Labels {
		out := make(metrics.Labels, len(labels))
		for k, v := range labels {
			out[k] = v
		}
		return out
	}

	for _, def := range metrics.Catalog() {
		labels := validLabelsFor(def)
		if !metrics.ValidLabels(def, labels) {
			t.Errorf("%s: generated valid labels rejected: %v", def.Name, labels)
		}

		// Missing project label is always rejected.
		missingProject := cloneLabels(labels)
		delete(missingProject, "project")
		if metrics.ValidLabels(def, missingProject) {
			t.Errorf("%s: labels without project accepted", def.Name)
		}

		// Extra or unknown labels are rejected.
		extra := cloneLabels(labels)
		extra["extra"] = "value"
		if metrics.ValidLabels(def, extra) {
			t.Errorf("%s: labels with extra label accepted", def.Name)
		}

		// Missing every required label is rejected.
		for _, label := range def.Labels {
			missing := cloneLabels(labels)
			delete(missing, label.Name)
			if metrics.ValidLabels(def, missing) {
				t.Errorf("%s: labels missing %q accepted", def.Name, label.Name)
			}
		}

		// Invalid project values are rejected.
		for _, badProject := range []string{
			"", "   ", "app", "/app", "owner/", "owner/repo/extra", "owner//repo",
			" owner/repo ", "owner/repo\n", "owner\t/repo", "./repo", "owner/..",
		} {
			bad := cloneLabels(labels)
			bad["project"] = badProject
			if metrics.ValidLabels(def, bad) {
				t.Errorf("%s: invalid project %q accepted", def.Name, badProject)
			}
		}

		for _, label := range def.Labels {
			switch label.Kind {
			case metrics.LabelKindEnum:
				for _, value := range label.Values {
					ok := cloneLabels(labels)
					ok[label.Name] = value
					if !metrics.ValidLabels(def, ok) {
						t.Errorf("%s: enum label %q value %q rejected", def.Name, label.Name, value)
					}
				}
				for _, badValue := range []string{"", " ", "invalid-enum", "project"} {
					bad := cloneLabels(labels)
					bad[label.Name] = badValue
					if slices.Contains(label.Values, badValue) {
						continue
					}
					if metrics.ValidLabels(def, bad) {
						t.Errorf("%s: enum label %q invalid value %q accepted", def.Name, label.Name, badValue)
					}
				}
			case metrics.LabelKindAny:
				for _, badValue := range []string{"", "   ", "\t\n"} {
					bad := cloneLabels(labels)
					bad[label.Name] = badValue
					if metrics.ValidLabels(def, bad) {
						t.Errorf("%s: any label %q empty value %q accepted", def.Name, label.Name, badValue)
					}
				}
				trimmed := cloneLabels(labels)
				trimmed[label.Name] = "  value  "
				if !metrics.ValidLabels(def, trimmed) {
					t.Errorf("%s: any label %q non-empty trimmed value rejected", def.Name, label.Name)
				}
			case metrics.LabelKindProject:
				for _, goodProject := range []string{"owner/repo", "owner/my-repo", "ACME/APP"} {
					ok := cloneLabels(labels)
					ok[label.Name] = goodProject
					if !metrics.ValidLabels(def, ok) {
						t.Errorf("%s: valid project %q rejected", def.Name, goodProject)
					}
				}
			}
		}

		// Nil and empty label maps are rejected.
		if metrics.ValidLabels(def, nil) {
			t.Errorf("%s: nil labels accepted", def.Name)
		}
		if metrics.ValidLabels(def, metrics.Labels{}) {
			t.Errorf("%s: empty labels accepted", def.Name)
		}
	}

	operationDef, ok := metrics.LookupMetric("devflow_operation_duration_seconds")
	if !ok {
		t.Fatalf("operation histogram not found")
	}
	operationCases := []struct {
		name string
		op   string
		st   string
		want bool
	}{
		{"first operation and status", "train.status", "100", true},
		{"last operation and status", "observe.metrics", "599", true},
		{"train config", "train.config", "200", true},
		{"train segment", "train.segment", "200", true},
		{"removed train events", "train.events", "200", false},
		{"removed train watch", "train.watch", "200", false},
		{"observe report", "observe.report", "404", true},
		{"unknown operation", "observe.invalid", "200", false},
		{"status too low", "train.status", "99", false},
		{"status too high", "train.status", "600", false},
		{"status non numeric", "train.status", "abc", false},
		{"status zero padded", "train.status", "099", false},
	}
	for _, tc := range operationCases {
		labels := metrics.Labels{"operation": tc.op, "status": tc.st, "project": "acme/app"}
		if got := metrics.ValidLabels(operationDef, labels); got != tc.want {
			t.Errorf("%s: ValidLabels(%v) = %v, want %v", tc.name, labels, got, tc.want)
		}
	}
	for _, labels := range []metrics.Labels{
		{"operation": "train.status", "status": "200"},
		{"operation": "train.status", "status": "200", "project": "acme/app", "extra": "x"},
		{"operation": "train.status", "project": "acme/app"},
		{"status": "200", "project": "acme/app"},
	} {
		if metrics.ValidLabels(operationDef, labels) {
			t.Errorf("operation histogram accepted incomplete/extra labels %v", labels)
		}
	}

	observeRequestsDef, ok := metrics.LookupMetric("devflow_observe_requests_total")
	if !ok {
		t.Fatalf("devflow_observe_requests_total not found")
	}
	for _, tc := range []struct {
		op   string
		want bool
	}{
		{"observe.trains", true},
		{"observe.train", true},
		{"observe.changes", true},
		{"observe.report", true},
		{"observe.metrics", true},
		{"train.status", false},
		{"train.segment", false},
		{"train.events", false},
	} {
		labels := metrics.Labels{"operation": tc.op, "status": "200", "project": "acme/app"}
		if got := metrics.ValidLabels(observeRequestsDef, labels); got != tc.want {
			t.Errorf("devflow_observe_requests_total operation %q: ValidLabels = %v, want %v", tc.op, got, tc.want)
		}
	}

	githubDef, ok := metrics.LookupMetric("devflow_github_request_duration_seconds")
	if !ok {
		t.Fatalf("github histogram not found")
	}
	githubMethods := goldenGitHubMethodValues()
	if len(githubMethods) != 19 {
		t.Fatalf("golden github method count = %d, want 19", len(githubMethods))
	}
	for _, method := range append(githubMethods, "UnknownMethod", "branchhead") {
		want := slices.Contains(githubMethods, method)
		for _, outcome := range []string{"ok", "error", "not_declared", "timeout"} {
			wantOutcome := outcome == "ok" || outcome == "error" || outcome == "not_declared"
			labels := metrics.Labels{"method": method, "outcome": outcome, "project": "acme/app"}
			if got := metrics.ValidLabels(githubDef, labels); got != (want && wantOutcome) {
				t.Errorf("github labels %v: ValidLabels = %v, want %v", labels, got, want && wantOutcome)
			}
		}
	}

	eventsWaitDef, ok := metrics.LookupMetric("devflow_events_wait_seconds")
	if !ok {
		t.Fatalf("events wait histogram not found")
	}
	for _, tc := range []struct {
		op   string
		want bool
	}{
		{"observe.changes", true},
		{"train.events", false},
		{"train.segment", false},
		{"train.watch", false},
		{"observe.metrics", false},
		{"train.status", false},
	} {
		labels := metrics.Labels{"operation": tc.op, "project": "acme/app"}
		if got := metrics.ValidLabels(eventsWaitDef, labels); got != tc.want {
			t.Errorf("events_wait operation %q: ValidLabels = %v, want %v", tc.op, got, tc.want)
		}
	}

	schemaDef, ok := metrics.LookupMetric("devflow_observe_schema_incompatible_total")
	if !ok {
		t.Fatalf("schema incompatible counter not found")
	}
	for _, labels := range []metrics.Labels{
		{"target": "main", "event_type": "custom_event", "project": "acme/app"},
		{"target": " main ", "event_type": "segment_landed", "project": "acme/app"},
	} {
		if !metrics.ValidLabels(schemaDef, labels) {
			t.Errorf("schema counter rejected valid labels %v", labels)
		}
	}
	for _, labels := range []metrics.Labels{
		{"target": "", "event_type": "custom_event", "project": "acme/app"},
		{"target": "main", "event_type": "   ", "project": "acme/app"},
		{"target": "main", "event_type": "custom_event"},
		{"target": "main", "event_type": "custom_event", "project": "acme/app", "extra": "x"},
	} {
		if metrics.ValidLabels(schemaDef, labels) {
			t.Errorf("schema counter accepted invalid labels %v", labels)
		}
	}

	// Multi-enum histogram validates each label independently.
	segmentDef, ok := metrics.LookupMetric("devflow_segment_duration_seconds")
	if !ok {
		t.Fatalf("segment duration histogram not found")
	}
	if !metrics.ValidLabels(segmentDef, metrics.Labels{"target": "main", "kind": "urgent", "outcome": "voided", "project": "acme/app"}) {
		t.Errorf("segment duration rejected valid labels")
	}
	for _, labels := range []metrics.Labels{
		{"target": "main", "kind": "landed", "outcome": "voided", "project": "acme/app"},
		{"target": "main", "kind": "urgent", "outcome": "urgent", "project": "acme/app"},
		{"target": "main", "kind": "", "outcome": "landed", "project": "acme/app"},
	} {
		if metrics.ValidLabels(segmentDef, labels) {
			t.Errorf("segment duration accepted invalid labels %v", labels)
		}
	}

	// Reason/result/action/state/kind/outcome/type enum families reject values from other families.
	enumChecks := []struct {
		metric string
		label  string
		valid  []string
		bad    []string
	}{
		{"devflow_open_segments", "state", goldenSegmentStateValues(), []string{"blocked", "landed", ""}},
		{"devflow_blocked_segments", "reason", goldenBlockedReasonValues(), []string{"unknown", "landed", ""}},
		{"devflow_voided_30d", "reason", goldenVoidedReasonValues(), []string{"landed", "retry", ""}},
		{"devflow_check_runs_30d", "result", goldenCheckResultValues(), []string{"skipped", "passed ", ""}},
		{"devflow_check_wait_seconds", "kind", goldenKindValues(), []string{"landed", "urgent "}},
		{"devflow_failure_wait_seconds", "action", goldenFailureActionValues(), []string{"landed", "unknown", ""}},
		{"devflow_observe_events_delivered_total", "type", goldenEventTypeValues(), []string{"unknown", "segment_queued", ""}},
	}
	for _, check := range enumChecks {
		def, found := metrics.LookupMetric(check.metric)
		if !found {
			t.Fatalf("metric %q not found", check.metric)
		}
		base := validLabelsFor(def)
		for _, value := range check.valid {
			labels := cloneLabels(base)
			labels[check.label] = value
			if !metrics.ValidLabels(def, labels) {
				t.Errorf("%s: valid %s %q rejected", check.metric, check.label, value)
			}
		}
		for _, value := range check.bad {
			labels := cloneLabels(base)
			labels[check.label] = value
			if metrics.ValidLabels(def, labels) {
				t.Errorf("%s: invalid %s %q accepted", check.metric, check.label, value)
			}
		}
	}

	// Any-label validation: empty/whitespace rejected, trimmed non-empty accepted.
	resourcesDef, ok := metrics.LookupMetric("devflow_resources_available")
	if !ok {
		t.Fatalf("resources gauge not found")
	}
	if !metrics.ValidLabels(resourcesDef, metrics.Labels{"target": "main", "pool": " self-hosted ", "project": "acme/app"}) {
		t.Errorf("resources gauge rejected valid labels")
	}
	for _, labels := range []metrics.Labels{
		{"target": "main", "pool": "", "project": "acme/app"},
		{"target": "main", "pool": "   ", "project": "acme/app"},
		{"target": "  ", "pool": "github", "project": "acme/app"},
		{"target": "main", "pool": "github", "project": "acme/app", "extra": "x"},
	} {
		if metrics.ValidLabels(resourcesDef, labels) {
			t.Errorf("resources gauge accepted invalid labels %v", labels)
		}
	}

	// Metrics with only target plus project reject missing or extra labels.
	queueDef, ok := metrics.LookupMetric("devflow_queue_depth")
	if !ok {
		t.Fatalf("queue depth gauge not found")
	}
	if !metrics.ValidLabels(queueDef, metrics.Labels{"target": "main", "project": "acme/app"}) {
		t.Errorf("queue depth rejected valid labels")
	}
	for _, labels := range []metrics.Labels{
		{"target": "main"},
		{"project": "acme/app"},
		{"target": "main", "project": "acme/app", "state": "passed"},
		{"target": "", "project": "acme/app"},
	} {
		if metrics.ValidLabels(queueDef, labels) {
			t.Errorf("queue depth accepted invalid labels %v", labels)
		}
	}
}
