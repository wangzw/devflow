package observe

import (
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/wangzw/devflow/internal/metrics"
)

const (
	metricsNameObserveRequestsTotal           = "devflow_observe_requests_total"
	metricsNameObserveEventsDeliveredTotal    = "devflow_observe_events_delivered_total"
	metricsNameObserveSchemaIncompatibleTotal = "devflow_observe_schema_incompatible_total"
)

type counterRecorder interface {
	addRequest(project, operation string, status int)
	addDelivered(project, eventType string)
	addIncompatible(project, target, eventType string)
}

type observeRequestKey struct {
	project   string
	operation string
	status    int
}

type observeDeliveredKey struct {
	project   string
	eventType string
}

type observeIncompatibleKey struct {
	project   string
	target    string
	eventType string
}

type observeCounters struct {
	mu           sync.Mutex
	requests     map[observeRequestKey]*atomic.Uint64
	delivered    map[observeDeliveredKey]*atomic.Uint64
	incompatible map[observeIncompatibleKey]*atomic.Uint64
}

var _ counterRecorder = (*observeCounters)(nil)

func newObserveCounters() *observeCounters {
	return &observeCounters{
		requests:     make(map[observeRequestKey]*atomic.Uint64),
		delivered:    make(map[observeDeliveredKey]*atomic.Uint64),
		incompatible: make(map[observeIncompatibleKey]*atomic.Uint64),
	}
}

func observeCounterLabelsValid(name string, labels metrics.Labels) bool {
	def, ok := metrics.LookupMetric(name)
	return ok && metrics.ValidLabels(def, labels)
}

func (c *observeCounters) addRequest(project, operation string, status int) {
	if c == nil {
		return
	}
	labels := map[string]string{
		"project":   project,
		"operation": operation,
		"status":    strconv.Itoa(status),
	}
	if !observeCounterLabelsValid(metricsNameObserveRequestsTotal, labels) {
		return
	}
	key := observeRequestKey{project: project, operation: operation, status: status}
	c.mu.Lock()
	if c.requests == nil {
		c.requests = make(map[observeRequestKey]*atomic.Uint64)
	}
	counter := c.requests[key]
	if counter == nil {
		counter = &atomic.Uint64{}
		c.requests[key] = counter
	}
	c.mu.Unlock()
	counter.Add(1)
}

func (c *observeCounters) addDelivered(project, eventType string) {
	if c == nil {
		return
	}
	labels := map[string]string{
		"project": project,
		"type":    eventType,
	}
	if !observeCounterLabelsValid(metricsNameObserveEventsDeliveredTotal, labels) {
		return
	}
	key := observeDeliveredKey{project: project, eventType: eventType}
	c.mu.Lock()
	if c.delivered == nil {
		c.delivered = make(map[observeDeliveredKey]*atomic.Uint64)
	}
	counter := c.delivered[key]
	if counter == nil {
		counter = &atomic.Uint64{}
		c.delivered[key] = counter
	}
	c.mu.Unlock()
	counter.Add(1)
}

func (c *observeCounters) addIncompatible(project, target, eventType string) {
	if c == nil {
		return
	}
	labels := map[string]string{
		"project":    project,
		"target":     target,
		"event_type": eventType,
	}
	if !observeCounterLabelsValid(metricsNameObserveSchemaIncompatibleTotal, labels) {
		return
	}
	key := observeIncompatibleKey{project: project, target: target, eventType: eventType}
	c.mu.Lock()
	if c.incompatible == nil {
		c.incompatible = make(map[observeIncompatibleKey]*atomic.Uint64)
	}
	counter := c.incompatible[key]
	if counter == nil {
		counter = &atomic.Uint64{}
		c.incompatible[key] = counter
	}
	c.mu.Unlock()
	counter.Add(1)
}

func (c *observeCounters) samples() []MetricSample {
	if c == nil {
		return nil
	}
	type requestCount struct {
		key   observeRequestKey
		count uint64
	}
	type deliveredCount struct {
		key   observeDeliveredKey
		count uint64
	}
	type incompatibleCount struct {
		key   observeIncompatibleKey
		count uint64
	}

	c.mu.Lock()
	requests := make([]requestCount, 0, len(c.requests))
	for key, counter := range c.requests {
		requests = append(requests, requestCount{key: key, count: counter.Load()})
	}
	delivered := make([]deliveredCount, 0, len(c.delivered))
	for key, counter := range c.delivered {
		delivered = append(delivered, deliveredCount{key: key, count: counter.Load()})
	}
	incompatible := make([]incompatibleCount, 0, len(c.incompatible))
	for key, counter := range c.incompatible {
		incompatible = append(incompatible, incompatibleCount{key: key, count: counter.Load()})
	}
	c.mu.Unlock()

	samples := make([]MetricSample, 0, len(requests)+len(delivered)+len(incompatible))
	for _, entry := range requests {
		labels := map[string]string{
			"project":   entry.key.project,
			"operation": entry.key.operation,
			"status":    strconv.Itoa(entry.key.status),
		}
		if !observeCounterLabelsValid(metricsNameObserveRequestsTotal, labels) {
			continue
		}
		samples = append(samples, MetricSample{
			Name:   metricsNameObserveRequestsTotal,
			Type:   metrics.MetricTypeCounter,
			Labels: labels,
			Value:  float64(entry.count),
		})
	}
	for _, entry := range delivered {
		labels := map[string]string{
			"project": entry.key.project,
			"type":    entry.key.eventType,
		}
		if !observeCounterLabelsValid(metricsNameObserveEventsDeliveredTotal, labels) {
			continue
		}
		samples = append(samples, MetricSample{
			Name:   metricsNameObserveEventsDeliveredTotal,
			Type:   metrics.MetricTypeCounter,
			Labels: labels,
			Value:  float64(entry.count),
		})
	}
	for _, entry := range incompatible {
		labels := map[string]string{
			"project":    entry.key.project,
			"target":     entry.key.target,
			"event_type": entry.key.eventType,
		}
		if !observeCounterLabelsValid(metricsNameObserveSchemaIncompatibleTotal, labels) {
			continue
		}
		samples = append(samples, MetricSample{
			Name:   metricsNameObserveSchemaIncompatibleTotal,
			Type:   metrics.MetricTypeCounter,
			Labels: labels,
			Value:  float64(entry.count),
		})
	}
	if len(samples) == 0 {
		return nil
	}
	metricsSortSamples(samples)
	return samples
}
