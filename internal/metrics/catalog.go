// Package metrics provides the shared runtime metrics catalog and recording API.
package metrics

import (
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Labels is a true type alias for map[string]string.
type Labels = map[string]string

// MetricType is the Prometheus/OTel metric kind of a catalog definition.
type MetricType string

const (
	MetricTypeGauge     MetricType = "gauge"
	MetricTypeCounter   MetricType = "counter"
	MetricTypeHistogram MetricType = "histogram"
)

// LabelKind is the validation rule for one metric label.
type LabelKind string

const (
	LabelKindAny     LabelKind = "any"
	LabelKindEnum    LabelKind = "enum"
	LabelKindProject LabelKind = "project"
)

// LabelDefinition describes one label of a metric definition.
type LabelDefinition struct {
	Name   string
	Kind   LabelKind
	Values []string
}

// MetricDefinition describes one metric in the unified catalog.
type MetricDefinition struct {
	Name   string
	Type   MetricType
	Unit   string
	Help   string
	Labels []LabelDefinition
	Bounds []float64
}

func catalogEnumLabel(name string, values ...string) LabelDefinition {
	return LabelDefinition{Name: name, Kind: LabelKindEnum, Values: values}
}

func catalogAnyLabel(name string) LabelDefinition {
	return LabelDefinition{Name: name, Kind: LabelKindAny}
}

func catalogProjectLabel() LabelDefinition {
	return LabelDefinition{Name: "project", Kind: LabelKindProject}
}

func catalogWithProject(labels ...LabelDefinition) []LabelDefinition {
	out := make([]LabelDefinition, 0, len(labels)+1)
	out = append(out, labels...)
	out = append(out, catalogProjectLabel())
	return out
}

func catalogStatusValues() []string {
	out := make([]string, 0, 500)
	for code := 100; code <= 599; code++ {
		out = append(out, strconv.Itoa(code))
	}
	return out
}

func catalogOperationValues() []string {
	return []string{
		"train.status", "train.submit", "train.cancel", "train.retry", "train.accept",
		"train.segment", "train.report", "train.sync", "train.pause", "train.resume",
		"train.claim", "train.release", "train.config", "observe.trains", "observe.train", "observe.changes",
		"observe.report", "observe.metrics",
	}
}

func catalogObserveOperationValues() []string {
	return []string{
		"observe.trains", "observe.train", "observe.changes", "observe.report", "observe.metrics",
	}
}

func catalogEventsWaitOperationValues() []string {
	return []string{"observe.changes"}
}

func catalogGitHubMethodValues() []string {
	return []string{
		"BranchHead", "CheckRuns", "CommitStatuses", "WorkflowRuns", "WorkflowRun", "WorkflowRunAttempt",
		"RunJobs", "InProgressJobs", "JobLog", "RequiredChecks", "Runners",
		"CompareCommits", "FindCheckRequest", "EnsureCheckRequest", "CloseCheckRequest", "DeleteBranch", "UpdateRef",
		"RerunFailedJobs", "CancelRun",
	}
}

func catalogSegmentStateValues() []string {
	return []string{"accepted", "checking", "passed", "failed"}
}

func catalogBlockedReasonValues() []string {
	return []string{
		"failure_pending", "branch_protected", "breakage", "paused",
		"resources", "predecessor_not_landed", "waiting_for_check", "none",
	}
}

func catalogVoidedReasonValues() []string {
	return []string{
		"cancelled", "superseded", "timeout", "target_changed",
		"urgent_insert", "branch_changed", "target_missing",
	}
}

func catalogCheckResultValues() []string {
	return []string{"passed", "failed", "other"}
}

func catalogKindValues() []string {
	return []string{"segment", "urgent"}
}

func catalogOutcomeValues() []string {
	return []string{"landed", "voided"}
}

func catalogFailureActionValues() []string {
	return []string{
		"retry", "accept", "cancel", "timeout", "superseded", "urgent_insert",
		"target_changed", "branch_changed", "target_missing",
	}
}

func catalogEventTypeValues() []string {
	return []string{
		"segment_accepted", "segment_retry_requested", "run_started", "run_finished",
		"segment_failed", "segment_passed", "segment_voided", "segment_blocked",
		"segment_landed", "target_breakage_opened", "target_breakage_closed",
		"target_paused", "target_resumed", "target_changed_externally",
		"target_missing", "target_capacity_available",
		"submit_window_claimed", "submit_window_granted", "submit_window_ended",
	}
}

func catalogReportLongBounds() []float64 {
	return []float64{5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200}
}

func catalogReportShortBounds() []float64 {
	return []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800}
}

func catalogBreakageBounds() []float64 {
	return []float64{60, 300, 600, 1800, 3600, 14400, 86400}
}

func catalogOperationBounds() []float64 {
	return []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}
}

func catalogEventsWaitBounds() []float64 {
	return []float64{0.1, 0.5, 1, 2.5, 5, 10, 20, 30}
}

func catalogGitHubRequestBounds() []float64 {
	return []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20}
}

func catalogTickBounds() []float64 {
	return []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5}
}

func catalogNotificationDeliveryChannelValues() []string {
	return []string{"subscription", "poll_after_wake", "poll"}
}

func catalogNotificationDeliveryBounds() []float64 {
	return []float64{0.1, 0.5, 1, 5, 15, 30, 60, 120, 300, 600, 1800, 3600, 14400}
}

func buildCatalogDefinitions() []MetricDefinition {
	targetLabel := catalogAnyLabel("target")
	return []MetricDefinition{
		{
			Name:   "devflow_open_segments",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "Number of open merge segments by state.",
			Labels: catalogWithProject(targetLabel, catalogEnumLabel("state", catalogSegmentStateValues()...)),
		},
		{
			Name:   "devflow_queue_depth",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "Number of open merge segments queued for the target.",
			Labels: catalogWithProject(targetLabel),
		},
		{
			Name:   "devflow_blocked_segments",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "Number of open merge segments by blocking reason.",
			Labels: catalogWithProject(targetLabel, catalogEnumLabel("reason", catalogBlockedReasonValues()...)),
		},
		{
			Name:   "devflow_target_broken",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "Whether the target is broken (1) or not (0).",
			Labels: catalogWithProject(targetLabel),
		},
		{
			Name:   "devflow_target_paused",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "Whether the target is paused (1) or not (0).",
			Labels: catalogWithProject(targetLabel),
		},
		{
			Name:   "devflow_oldest_segment_age_seconds",
			Type:   MetricTypeGauge,
			Unit:   "s",
			Help:   "Age in seconds of the oldest open merge segment by state.",
			Labels: catalogWithProject(targetLabel, catalogEnumLabel("state", catalogSegmentStateValues()...)),
		},
		{
			Name:   "devflow_resources_available",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "Available resource slots by target and pool.",
			Labels: catalogWithProject(targetLabel, catalogAnyLabel("pool")),
		},
		{
			Name:   "devflow_first_pass_ratio",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "First-pass success ratio over the 30-day window.",
			Labels: catalogWithProject(targetLabel),
		},
		{
			Name:   "devflow_time_to_land_seconds",
			Type:   MetricTypeGauge,
			Unit:   "s",
			Help:   "Median time in seconds to land a segment over the 30-day window.",
			Labels: catalogWithProject(targetLabel),
		},
		{
			Name:   "devflow_last_observed_timestamp_seconds",
			Type:   MetricTypeGauge,
			Unit:   "s",
			Help:   "Unix timestamp in seconds of the last observed snapshot.",
			Labels: catalogWithProject(targetLabel),
		},
		{
			Name:   "devflow_landed_30d",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "Number of segments landed in the 30-day window.",
			Labels: catalogWithProject(targetLabel),
		},
		{
			Name:   "devflow_voided_30d",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "Number of segments voided in the 30-day window by reason.",
			Labels: catalogWithProject(targetLabel, catalogEnumLabel("reason", catalogVoidedReasonValues()...)),
		},
		{
			Name:   "devflow_check_runs_30d",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "Number of check runs in the 30-day window by result.",
			Labels: catalogWithProject(targetLabel, catalogEnumLabel("result", catalogCheckResultValues()...)),
		},
		{
			Name:   "devflow_retries_30d",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "Number of accepted retry operations in the 30-day window.",
			Labels: catalogWithProject(targetLabel),
		},
		{
			Name:   "devflow_urgent_inserts_30d",
			Type:   MetricTypeGauge,
			Unit:   "1",
			Help:   "Number of urgent segments accepted in the 30-day window.",
			Labels: catalogWithProject(targetLabel),
		},
		{
			Name:   "devflow_check_run_duration_seconds",
			Type:   MetricTypeHistogram,
			Unit:   "s",
			Help:   "Duration in seconds of check runs by result.",
			Labels: catalogWithProject(targetLabel, catalogEnumLabel("result", catalogCheckResultValues()...)),
			Bounds: catalogReportLongBounds(),
		},
		{
			Name:   "devflow_check_duration_seconds",
			Type:   MetricTypeHistogram,
			Unit:   "s",
			Help:   "Duration in seconds of required check runs by result.",
			Labels: catalogWithProject(targetLabel, catalogEnumLabel("result", catalogCheckResultValues()...)),
			Bounds: catalogReportLongBounds(),
		},
		{
			Name:   "devflow_check_wait_seconds",
			Type:   MetricTypeHistogram,
			Unit:   "s",
			Help:   "Wait in seconds from segment acceptance to the first check run by kind.",
			Labels: catalogWithProject(targetLabel, catalogEnumLabel("kind", catalogKindValues()...)),
			Bounds: catalogReportShortBounds(),
		},
		{
			Name:   "devflow_land_wait_seconds",
			Type:   MetricTypeHistogram,
			Unit:   "s",
			Help:   "Wait in seconds from checks passing to landing.",
			Labels: catalogWithProject(targetLabel),
			Bounds: catalogReportShortBounds(),
		},
		{
			Name:   "devflow_failure_wait_seconds",
			Type:   MetricTypeHistogram,
			Unit:   "s",
			Help:   "Wait in seconds of failed segments until resolution by action.",
			Labels: catalogWithProject(targetLabel, catalogEnumLabel("action", catalogFailureActionValues()...)),
			Bounds: catalogReportShortBounds(),
		},
		{
			Name: "devflow_segment_duration_seconds",
			Type: MetricTypeHistogram,
			Unit: "s",
			Help: "Total duration in seconds of segments by kind and outcome.",
			Labels: catalogWithProject(
				targetLabel,
				catalogEnumLabel("kind", catalogKindValues()...),
				catalogEnumLabel("outcome", catalogOutcomeValues()...),
			),
			Bounds: catalogReportLongBounds(),
		},
		{
			Name:   "devflow_breakage_duration_seconds",
			Type:   MetricTypeHistogram,
			Unit:   "s",
			Help:   "Duration in seconds of target breakages.",
			Labels: catalogWithProject(targetLabel),
			Bounds: catalogBreakageBounds(),
		},
		{
			Name: "devflow_operation_duration_seconds",
			Type: MetricTypeHistogram,
			Unit: "s",
			Help: "Duration in seconds of operation handling excluding long-poll waits.",
			Labels: catalogWithProject(
				catalogEnumLabel("operation", catalogOperationValues()...),
				catalogEnumLabel("status", catalogStatusValues()...),
			),
			Bounds: catalogOperationBounds(),
		},
		{
			Name: "devflow_events_wait_seconds",
			Type: MetricTypeHistogram,
			Unit: "s",
			Help: "Actual long-poll wait in seconds by operation.",
			Labels: catalogWithProject(
				catalogEnumLabel("operation", catalogEventsWaitOperationValues()...),
			),
			Bounds: catalogEventsWaitBounds(),
		},
		{
			Name: "devflow_github_request_duration_seconds",
			Type: MetricTypeHistogram,
			Unit: "s",
			Help: "Duration in seconds of GitHub REST requests by method and outcome.",
			Labels: catalogWithProject(
				catalogEnumLabel("method", catalogGitHubMethodValues()...),
				catalogEnumLabel("outcome", "ok", "error", "not_declared"),
			),
			Bounds: catalogGitHubRequestBounds(),
		},
		{
			Name:   "devflow_tick_duration_seconds",
			Type:   MetricTypeHistogram,
			Unit:   "s",
			Help:   "Duration in seconds of a target actor tick.",
			Labels: catalogWithProject(targetLabel),
			Bounds: catalogTickBounds(),
		},
		{
			Name: "devflow_notification_delivery_seconds",
			Type: MetricTypeHistogram,
			Unit: "s",
			Help: "Seconds from notification creation to first delivery to a recipient session by channel.",
			Labels: catalogWithProject(
				catalogEnumLabel("channel", catalogNotificationDeliveryChannelValues()...),
			),
			Bounds: catalogNotificationDeliveryBounds(),
		},
		{
			Name: "devflow_observe_requests_total",
			Type: MetricTypeCounter,
			Unit: "1",
			Help: "Total number of observe requests handled by this process.",
			Labels: catalogWithProject(
				catalogEnumLabel("operation", catalogObserveOperationValues()...),
				catalogEnumLabel("status", catalogStatusValues()...),
			),
		},
		{
			Name:   "devflow_observe_events_delivered_total",
			Type:   MetricTypeCounter,
			Unit:   "1",
			Help:   "Total number of events delivered in change pages by this process.",
			Labels: catalogWithProject(catalogEnumLabel("type", catalogEventTypeValues()...)),
		},
		{
			Name:   "devflow_observe_schema_incompatible_total",
			Type:   MetricTypeCounter,
			Unit:   "1",
			Help:   "Total number of events with an unsupported schema major version encountered by this process.",
			Labels: catalogWithProject(targetLabel, catalogAnyLabel("event_type")),
		},
	}
}

var catalogDefinitions = buildCatalogDefinitions()

func cloneMetricDefinition(def MetricDefinition) MetricDefinition {
	out := def
	if def.Labels != nil {
		out.Labels = make([]LabelDefinition, len(def.Labels))
		for i, label := range def.Labels {
			out.Labels[i] = label
			out.Labels[i].Values = slices.Clone(label.Values)
		}
	}
	out.Bounds = slices.Clone(def.Bounds)
	return out
}

// Catalog returns independent copies of all metric definitions sorted by name.
func Catalog() []MetricDefinition {
	out := make([]MetricDefinition, len(catalogDefinitions))
	for i, def := range catalogDefinitions {
		out[i] = cloneMetricDefinition(def)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

// LookupMetric returns an independent copy of the named metric definition.
func LookupMetric(name string) (MetricDefinition, bool) {
	for _, def := range catalogDefinitions {
		if def.Name == name {
			return cloneMetricDefinition(def), true
		}
	}
	return MetricDefinition{}, false
}

// ValidLabels reports whether labels exactly match def and satisfy every label constraint.
func ValidLabels(def MetricDefinition, labels Labels) bool {
	if len(labels) != len(def.Labels) {
		return false
	}
	for _, label := range def.Labels {
		value, ok := labels[label.Name]
		if !ok {
			return false
		}
		switch label.Kind {
		case LabelKindEnum:
			if !slices.Contains(label.Values, value) {
				return false
			}
		case LabelKindAny:
			if strings.TrimSpace(value) == "" {
				return false
			}
		case LabelKindProject:
			if !ValidProject(value) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// ValidProject reports whether name is a canonical owner/repo project name.
func ValidProject(name string) bool {
	owner, repo, ok := strings.Cut(name, "/")
	return ok && validProjectSegment(owner) && validProjectSegment(repo)
}

func validProjectSegment(segment string) bool {
	if segment == "" || segment == "." || segment == ".." {
		return false
	}
	for i := 0; i < len(segment); i++ {
		c := segment[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}
