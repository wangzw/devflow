//go:build perf

package perf

import (
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	telemetryPerfProject        = "example/perf"
	telemetryPerfSession        = "engineer-perf"
	telemetryPerfRegistrations  = 200
	telemetryPerfPace           = 50 * time.Millisecond
	telemetryPerfNormalPerDay   = 30_000
	telemetryPerfLoadPerDay     = 10 * telemetryPerfNormalPerDay
	telemetryPerfRecordInterval = 24 * time.Hour / time.Duration(telemetryPerfLoadPerDay)
	telemetryPerfP99Limit       = 100 * time.Millisecond
	telemetryPerfSingleLimit    = 250 * time.Millisecond
	overheadRounds              = 5
)

// TestTelemetryRegistrationLatency compares ledger.record latency without
// telemetry traffic and while telemetry is sent at ten times the normal daily
// rate, checking the design's P99 increase and single-registration limits.
func TestTelemetryRegistrationLatency(t *testing.T) {
	t.Logf("perf: machine: %d CPUs, %s/%s", runtime.NumCPU(), runtime.GOOS, runtime.GOARCH)
	h := testkit.NewHarness(t,
		testkit.WithRealClock(),
		testkit.UpTo(telemetry.ModuleName),
		testkit.WithTimeout(60*time.Second),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 24 * time.Hour
			c.Reconcile.Interval = 24 * time.Hour
		}),
	)
	h.Start()
	h.Settle()
	defer h.Stop()
	h.Register(telemetryPerfProject)
	member := h.Session(telemetryPerfProject, telemetryPerfSession)
	h.Settle()

	unitIDs := createPerfUnits(t, member, telemetryPerfRegistrations*2)
	baselineIDs := unitIDs[:telemetryPerfRegistrations]
	loadIDs := unitIDs[telemetryPerfRegistrations:]

	baseline := measureRecordingLatency(t, member, baselineIDs, telemetryPerfPace)
	baselineSorted := sortedDurations(baseline)
	baselineP99 := percentile(baselineSorted, 0.99)

	stopSender := make(chan struct{})
	senderReady := make(chan struct{})
	senderDone := make(chan struct{})
	senderErr := make(chan error, 1)
	var sent atomic.Int64
	go sendTelemetryAtRate(member, stopSender, senderReady, senderDone, senderErr, &sent)
	<-senderReady
	loadStart := time.Now()
	load := measureRecordingLatency(t, member, loadIDs, telemetryPerfPace)
	loadElapsed := time.Since(loadStart)
	close(stopSender)
	<-senderDone
	sentCount := sent.Load()
	minimumSent := int64(float64(telemetryPerfLoadPerDay) * loadElapsed.Seconds() / (24 * 60 * 60))
	if minimumSent > 1 {
		minimumSent--
	}
	if minimumSent < 1 {
		minimumSent = 1
	}
	select {
	case err := <-senderErr:
		t.Fatalf("perf: telemetry sender failed: %v", err)
	default:
	}

	loadSorted := sortedDurations(load)
	loadP99 := percentile(loadSorted, 0.99)
	loadMax := loadSorted[len(loadSorted)-1]
	deltaP99 := loadP99 - baselineP99

	t.Logf("perf: telemetry load: rate=10x %d records/day interval=%s sent=%d minimum=%d during %s",
		telemetryPerfNormalPerDay, telemetryPerfRecordInterval, sentCount, minimumSent, loadElapsed)
	t.Logf("perf: ledger.record baseline: P50=%s P95=%s P99=%s max=%s",
		percentile(baselineSorted, 0.50), percentile(baselineSorted, 0.95), baselineP99, baselineSorted[len(baselineSorted)-1])
	t.Logf("perf: ledger.record with telemetry: P50=%s P95=%s P99=%s max=%s",
		percentile(loadSorted, 0.50), percentile(loadSorted, 0.95), loadP99, loadMax)
	t.Logf("perf: ledger.record P99 increase=%s limit=%s; single registration limit=%s",
		deltaP99, telemetryPerfP99Limit, telemetryPerfSingleLimit)

	if sentCount < minimumSent {
		t.Errorf("perf: telemetry sender sent %d records during %s, want at least %d for ten times the normal daily rate (%d/day)",
			sentCount, loadElapsed, minimumSent, telemetryPerfLoadPerDay)
	}
	if deltaP99 > telemetryPerfP99Limit {
		t.Errorf("perf: registration P99 increased by %s, over limit %s", deltaP99, telemetryPerfP99Limit)
	}
	if loadMax > telemetryPerfSingleLimit {
		t.Errorf("perf: slowest registration took %s, over limit %s", loadMax, telemetryPerfSingleLimit)
	}

	restartWaitFor(t, 10*time.Second, "telemetry records written", func() bool {
		var count int64
		if err := h.DB().Table("telemetry_events").Count(&count).Error; err != nil {
			return false
		}
		return count >= sentCount
	})
	var stored int64
	if err := h.DB().Table("telemetry_events").Count(&stored).Error; err != nil {
		t.Fatalf("perf: count telemetry events: %v", err)
	}
	if stored != sentCount {
		t.Errorf("perf: telemetry events written = %d, want %d sent", stored, sentCount)
	}
	t.Logf("perf: telemetry events written=%d from sent=%d", stored, sentCount)
}

// TestTelemetryModuleStartStop compares service startup and stop times with and
// without the telemetry module in the assembled module list.
func TestTelemetryModuleStartStop(t *testing.T) {
	var baselineStart, baselineStop, withStart, withStop time.Duration
	t.Run("without telemetry", func(t *testing.T) {
		baselineStart, baselineStop = measureStartStop(t, reconcile.ModuleName)
	})
	t.Run("with telemetry", func(t *testing.T) {
		withStart, withStop = measureStartStop(t, telemetry.ModuleName)
	})
	t.Logf("perf: startup without telemetry P50=%s, with telemetry P50=%s, delta=%s",
		baselineStart, withStart, withStart-baselineStart)
	t.Logf("perf: stop without telemetry P50=%s, with telemetry P50=%s, delta=%s",
		baselineStop, withStop, withStop-baselineStop)
}

func createPerfUnits(t *testing.T, member *testkit.FakeSession, count int) []int64 {
	t.Helper()
	ids := make([]int64, 0, count)
	for start := 0; start < count; start += 100 {
		end := start + 100
		if end > count {
			end = count
		}
		items := make([]map[string]any, end-start)
		for i := range items {
			items[i] = map[string]any{
				"kind":  "unit",
				"title": fmt.Sprintf("perf unit %d", start+i),
			}
		}
		result := member.Call("ledger.create", map[string]any{"items": items})
		if result.Err != nil || result.Status != 200 {
			t.Fatalf("perf: ledger.create returned (%d, %q, %s)", result.Status, result.Code, result.Body)
		}
		var response struct {
			Items []struct {
				ID int64 `json:"id"`
			} `json:"items"`
		}
		result.Decode(t, &response)
		if len(response.Items) != len(items) {
			t.Fatalf("perf: ledger.create returned %d items, want %d", len(response.Items), len(items))
		}
		for _, item := range response.Items {
			ids = append(ids, item.ID)
		}
	}
	return ids
}

func measureRecordingLatency(t *testing.T, member *testkit.FakeSession, unitIDs []int64, pace time.Duration) []time.Duration {
	t.Helper()
	durations := make([]time.Duration, len(unitIDs))
	for i, id := range unitIDs {
		if pace > 0 {
			time.Sleep(pace)
		}
		args := map[string]any{
			"items": []string{strconv.FormatInt(id, 10)},
			"event": "started",
		}
		start := time.Now()
		result := member.Call("ledger.record", args)
		durations[i] = time.Since(start)
		if result.Err != nil || result.Status != 200 {
			t.Fatalf("perf: ledger.record returned err=%v status=%d code=%q body=%s", result.Err, result.Status, result.Code, result.Body)
		}
	}
	return durations
}

func sortedDurations(input []time.Duration) []time.Duration {
	out := append([]time.Duration(nil), input...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func sendTelemetryAtRate(member *testkit.FakeSession, stop <-chan struct{}, ready chan<- struct{}, done chan<- struct{}, errCh chan<- error, sent *atomic.Int64) {
	defer close(done)
	ticker := time.NewTicker(telemetryPerfRecordInterval)
	defer ticker.Stop()
	close(ready)
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			sequence := sent.Add(1)
			body, err := telemetryPromptBody(sequence, time.Now().UTC())
			if err != nil {
				select {
				case errCh <- err:
				default:
				}
				return
			}
			result := member.Export("logs", body, false)
			if result.Err != nil {
				select {
				case errCh <- fmt.Errorf("export sent %d: %w", sequence, result.Err):
				default:
				}
				return
			}
			if result.Status != 200 {
				select {
				case errCh <- fmt.Errorf("export sent %d: status=%d partial=%+v", sequence, result.Status, result.PartialSuccess):
				default:
				}
				return
			}
		}
	}
}

func telemetryPromptBody(sequence int64, at time.Time) ([]byte, error) {
	attrs := []*commonv1.KeyValue{
		{Key: "event.name", Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: "user_prompt"}}},
		{Key: "event.sequence", Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_IntValue{IntValue: sequence}}},
		{Key: "event.timestamp", Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: at.Format(time.RFC3339Nano)}}},
		{Key: "prompt_length", Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_IntValue{IntValue: int64(100 + sequence%1000)}}},
	}
	record := &logsv1.LogRecord{
		EventName:    "user_prompt",
		TimeUnixNano: uint64(at.UnixNano()),
		Attributes:   attrs,
	}
	data, err := proto.Marshal(&collectorlogs.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{{
			ScopeLogs: []*logsv1.ScopeLogs{{LogRecords: []*logsv1.LogRecord{record}}},
		}},
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}

func measureStartStop(t *testing.T, upTo string) (startP50, stopP50 time.Duration) {
	t.Helper()
	h := testkit.NewHarness(t,
		testkit.WithRealClock(),
		testkit.UpTo(upTo),
		testkit.WithTimeout(60*time.Second),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 24 * time.Hour
			c.Reconcile.Interval = 24 * time.Hour
		}),
	)
	h.Start()
	h.Settle()
	starts := make([]time.Duration, 0, overheadRounds)
	stops := make([]time.Duration, 0, overheadRounds)
	for i := 0; i < overheadRounds; i++ {
		begin := time.Now()
		h.Stop()
		stops = append(stops, time.Since(begin))
		begin = time.Now()
		h.Start()
		starts = append(starts, time.Since(begin))
		h.Settle()
	}
	h.Stop()
	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })
	sort.Slice(stops, func(i, j int) bool { return stops[i] < stops[j] })
	return percentile(starts, 0.50), percentile(stops, 0.50)
}

func restartWaitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("perf: timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
