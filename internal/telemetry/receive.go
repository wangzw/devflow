package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	collectorlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
)

const (
	otelEndpointName = apperr.OTLPEndpointName

	maxRequestBodyBytes    = 4 << 20
	maxDecompressedBytes   = 16 << 20
	statusInternalError    = http.StatusInternalServerError
	statusStopping         = http.StatusServiceUnavailable
	statusUnsupportedMedia = http.StatusUnsupportedMediaType

	messageInternalError        = "internal service error"
	messageInvalidRequest       = "invalid request payload"
	messageRequestTooLarge      = "request body too large"
	messageStopping             = "the service is stopping"
	messageUnsupportedMediaType = "unsupported Content-Type"
)

type signalKind uint8

const (
	signalMetrics signalKind = iota + 1
	signalLogs
)

type sessionLookup interface {
	ByKey(tx *gorm.DB, key string) (session.SessionID, bool, error)
}

type receiver struct {
	db       *gorm.DB
	sessions sessionLookup
	clk      clock.Clock
	logger   *slog.Logger

	mu       sync.Mutex
	state    *memoryState
	stopping atomic.Bool
	writer   *writer
}

func newReceiver(db *gorm.DB, sessions sessionLookup, clk clock.Clock, logger *slog.Logger) *receiver {
	if clk == nil {
		clk = clock.Real()
	}
	if logger == nil {
		logger = slog.Default().With("module", ModuleName)
	}
	return &receiver{
		db:       db,
		sessions: sessions,
		clk:      clk,
		logger:   logger,
		state:    newMemoryState(),
	}
}

func (r *receiver) attachWriter(w *writer) {
	r.writer = w
}

func (r *receiver) markStopping() {
	r.stopping.Store(true)
}

func (r *receiver) isStopping(ctx context.Context) bool {
	if r.stopping.Load() {
		return true
	}
	if draining := speedhttp.Draining(ctx); draining != nil {
		select {
		case <-draining:
			return true
		default:
		}
	}
	return false
}

func (r *receiver) registerRoutes(router speedhttp.Router) error {
	endpoint, err := router.Endpoint(otelEndpointName)
	if err != nil {
		return err
	}
	endpoint.Route(http.MethodPost, otelMetricsPath, func(c *gin.Context) {
		r.serve(c, signalMetrics)
	})
	endpoint.Route(http.MethodPost, otelLogsPath, func(c *gin.Context) {
		r.serve(c, signalLogs)
	})
	return nil
}

func (r *receiver) serve(c *gin.Context, signal signalKind) {
	req := c.Request
	w := c.Writer
	if r.isStopping(req.Context()) {
		failRequest(c, statusStopping, messageStopping)
		return
	}
	receivedAt := r.clk.Now()
	mediaType, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, otelContentType) {
		failRequest(c, statusUnsupportedMedia, messageUnsupportedMediaType)
		return
	}
	payload, status := readRequestPayload(req)
	if status != 0 {
		failRequest(c, status, payloadStatusMessage(status))
		return
	}

	var (
		records []rawRecord
		tooMany int
	)
	switch signal {
	case signalMetrics:
		records, tooMany, err = parseMetricsRequest(payload)
	case signalLogs:
		records, tooMany, err = parseLogsRequest(payload)
	}
	if err != nil {
		failRequest(c, http.StatusBadRequest, messageInvalidRequest)
		return
	}

	drops := make(map[string]int)
	if tooMany > 0 {
		drops[dropTooMany] = tooMany
	}
	kept := make([]keptRecord, 0, len(records))
	for _, raw := range records {
		if !raw.hasKey {
			drops[dropNoSessionKey]++
			continue
		}
		if !raw.supported {
			drops[dropNotKept]++
			continue
		}
		switch raw.kind {
		case recordEvent:
			event, ok := WhitelistEvent(raw.event)
			if !ok {
				drops[dropNotKept]++
				continue
			}
			if !raw.sequenceValid {
				drops[dropInvalidSequence]++
				continue
			}
			kept = append(kept, keptRecord{key: raw.key, kind: recordEvent, event: event})
		case recordPoint:
			point, ok := WhitelistPoint(raw.point)
			if !ok {
				drops[dropNotKept]++
				continue
			}
			kept = append(kept, keptRecord{key: raw.key, kind: recordPoint, point: point})
		}
	}

	if acceptErr := r.accept(req.Context(), kept, receivedAt, drops); acceptErr != nil {
		r.logger.Error("telemetry session lookup failed", "error", redactSessionKeys(acceptErr.Error(), keptRecordKeys(kept)))
		failRequest(c, statusInternalError, messageInternalError)
		return
	}

	partial := make(map[string]int)
	rejected := 0
	for _, reason := range requestDropReasons {
		if count := drops[reason]; count > 0 {
			partial[reason] = count
			rejected += count
		}
	}
	message := ""
	if rejected > 0 {
		message = dropMessage(partial, rejected)
	}
	encoded, err := encodeResponse(signal, int64(rejected), message)
	if err != nil {
		failRequest(c, statusInternalError, messageInternalError)
		return
	}
	w.Header().Set("Content-Type", otelContentType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encoded)
}

func failRequest(c *gin.Context, status int, message string) {
	speedhttp.Fail(c, speedhttp.Problem{Status: status, Detail: message})
}

func payloadStatusMessage(status int) string {
	if status == http.StatusRequestEntityTooLarge {
		return messageRequestTooLarge
	}
	return messageInvalidRequest
}

type keptRecord struct {
	key   string
	kind  recordKind
	event Event
	point Point
}

// accept resolves sessions and places records in the queue or staging. On a
// lookup error it records the request-time drops already determined and returns
// the error.
func (r *receiver) accept(ctx context.Context, kept []keptRecord, receivedAt time.Time, drops map[string]int) error {
	keys := make([]string, 0)
	seen := make(map[string]struct{}, len(kept))
	for _, record := range kept {
		if _, ok := seen[record.key]; ok {
			continue
		}
		seen[record.key] = struct{}{}
		keys = append(keys, record.key)
	}

	resolved := make(map[string]session.SessionID, len(keys))
	misses := make([]string, 0)
	r.mu.Lock()
	for _, key := range keys {
		if id, ok := r.state.sessions.get(key); ok {
			resolved[key] = id
			continue
		}
		misses = append(misses, key)
	}
	r.mu.Unlock()

	if len(misses) > 0 {
		found := make(map[string]session.SessionID, len(misses))
		err := dbtx.Read(ctx, r.db, func(tx *gorm.DB) error {
			for _, key := range misses {
				id, ok, err := r.sessions.ByKey(tx, key)
				if err != nil {
					return err
				}
				if ok && id != 0 {
					found[key] = id
				}
			}
			return nil
		})
		if err != nil {
			r.recordPendingDrops(receivedAt, drops)
			return err
		}
		for key, id := range found {
			resolved[key] = id
		}
		r.mu.Lock()
		for key, id := range found {
			r.state.sessions.put(key, id)
		}
		r.mu.Unlock()
	}

	wake := false
	r.mu.Lock()
	r.state.pruneStagingLocked(receivedAt)
	for _, record := range kept {
		var queued queuedRecord
		switch record.kind {
		case recordEvent:
			queued = eventQueuedRecord(record.key, 0, receivedAt, record.event)
		case recordPoint:
			queued = pointQueuedRecord(record.key, 0, receivedAt, record.point)
		}
		id := resolved[record.key]
		if id != 0 {
			if !r.state.queueWouldFitLocked(queued) {
				drops[dropQueueFull]++
				continue
			}
			if !r.state.limiter.allow(record.key, receivedAt) {
				drops[dropRateLimited]++
				continue
			}
			queued.sessionID = id
			if !r.state.enqueueLocked(queued) {
				drops[dropQueueFull]++
				continue
			}
			if r.state.queueThresholdReachedLocked() {
				wake = true
			}
			continue
		}
		if !r.state.stageWouldFitLocked(queued) {
			drops[dropBufferFull]++
			continue
		}
		if !r.state.limiter.allow(record.key, receivedAt) {
			drops[dropRateLimited]++
			continue
		}
		if !r.state.stageLocked(queued) {
			drops[dropBufferFull]++
		}
	}
	for reason, count := range drops {
		r.state.drops.add(receivedAt, reason, count)
	}
	if wake && r.writer != nil {
		r.writer.wake()
	}
	r.mu.Unlock()
	return nil
}

func readRequestPayload(req *http.Request) ([]byte, int) {
	if req.ContentLength > maxRequestBodyBytes {
		return nil, http.StatusRequestEntityTooLarge
	}
	var raw []byte
	if req.Body != nil {
		body, err := io.ReadAll(io.LimitReader(req.Body, maxRequestBodyBytes+1))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return nil, http.StatusRequestEntityTooLarge
			}
			return nil, http.StatusBadRequest
		}
		if len(body) > maxRequestBodyBytes {
			return nil, http.StatusRequestEntityTooLarge
		}
		raw = body
	}
	encoding := strings.TrimSpace(req.Header.Get("Content-Encoding"))
	switch {
	case encoding == "" || strings.EqualFold(encoding, "identity"):
		return raw, 0
	case strings.EqualFold(encoding, "gzip"):
		reader, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, http.StatusBadRequest
		}
		defer func() { _ = reader.Close() }()
		decompressed, err := io.ReadAll(io.LimitReader(reader, maxDecompressedBytes+1))
		if err != nil {
			return nil, http.StatusBadRequest
		}
		if len(decompressed) > maxDecompressedBytes {
			return nil, http.StatusRequestEntityTooLarge
		}
		return decompressed, 0
	default:
		return nil, http.StatusBadRequest
	}
}

func (r *receiver) recordPendingDrops(at time.Time, drops map[string]int) {
	if len(drops) == 0 {
		return
	}
	r.mu.Lock()
	for reason, count := range drops {
		r.state.drops.add(at, reason, count)
	}
	r.mu.Unlock()
}

func keptRecordKeys(records []keptRecord) []string {
	keys := make([]string, 0, len(records))
	seen := make(map[string]struct{}, len(records))
	for _, record := range records {
		if record.key == "" {
			continue
		}
		if _, ok := seen[record.key]; ok {
			continue
		}
		seen[record.key] = struct{}{}
		keys = append(keys, record.key)
	}
	return keys
}

func redactSessionKeys(text string, keys []string) string {
	ordered := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		ordered = append(ordered, key)
	}
	slices.SortFunc(ordered, func(a, b string) int {
		if len(a) > len(b) {
			return -1
		}
		if len(a) < len(b) {
			return 1
		}
		return 0
	})
	for _, key := range ordered {
		text = strings.ReplaceAll(text, key, "[session]")
	}
	return text
}

func dropMessage(partial map[string]int, total int) string {
	parts := make([]string, 0, len(partial))
	for _, reason := range requestDropReasons {
		if count := partial[reason]; count > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", reason, count))
		}
	}
	return fmt.Sprintf("dropped %d records: %s", total, strings.Join(parts, ", "))
}

func encodeResponse(signal signalKind, rejected int64, message string) ([]byte, error) {
	switch signal {
	case signalMetrics:
		response := &collectormetrics.ExportMetricsServiceResponse{}
		if rejected > 0 {
			response.PartialSuccess = &collectormetrics.ExportMetricsPartialSuccess{
				RejectedDataPoints: rejected,
				ErrorMessage:       message,
			}
		}
		return proto.Marshal(response)
	case signalLogs:
		response := &collectorlogs.ExportLogsServiceResponse{}
		if rejected > 0 {
			response.PartialSuccess = &collectorlogs.ExportLogsPartialSuccess{
				RejectedLogRecords: rejected,
				ErrorMessage:       message,
			}
		}
		return proto.Marshal(response)
	default:
		return nil, fmt.Errorf("telemetry: unknown signal %d", signal)
	}
}
