package dashboard

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/telemetry"
)

const (
	replayTelemetryMaxSpan   = 24 * time.Hour
	replayTelemetryPageLimit = 500
)

type replayTelemetryResponse struct {
	Records wireSlice[replayTelemetryRecord] `json:"records"`
	Next    *replayTelemetryCursor           `json:"next"`
}

type replayTelemetryRecord struct {
	ID    int64          `json:"id"`
	Name  string         `json:"name"`
	At    time.Time      `json:"at"`
	Attrs map[string]any `json:"attrs"`
}

type replayTelemetryCursor struct {
	At time.Time `json:"at"`
	ID int64     `json:"id"`
}

type replayTelemetryCursorInput struct {
	At *string `json:"at"`
	ID *int64  `json:"id"`
}

type replayTelemetryParams struct {
	session string
	from    time.Time
	to      time.Time
	after   *telemetry.Cursor
}

func (m *module) handleReplayTelemetry(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	params, err := parseReplayTelemetryParams(c)
	if err != nil {
		apperr.Fail(c, err)
		return
	}
	var resp replayTelemetryResponse
	err = dbtx.Read(c.Request.Context(), m.db, func(tx *gorm.DB) error {
		sess, lookupErr := m.reader.session.ByName(tx, params.session)
		if lookupErr != nil {
			return lookupErr
		}
		rawSince, rawErr := m.reader.telemetry.RawSinceTx(tx)
		if rawErr != nil {
			return rawErr
		}
		effectiveFrom := params.from
		if rawSince.After(effectiveFrom) {
			effectiveFrom = rawSince
		}
		if !params.to.After(effectiveFrom) {
			return nil
		}
		records, next, readErr := m.reader.telemetry.Details(tx, sess.ID, effectiveFrom, params.to, params.after, replayTelemetryPageLimit)
		if readErr != nil {
			return readErr
		}
		resp = replayTelemetryResponseFrom(records, next)
		return nil
	})
	if err != nil {
		apperr.Fail(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

func parseReplayTelemetryParams(c *gin.Context) (replayTelemetryParams, error) {
	sessionName := c.Query("session")
	if sessionName == "" {
		return replayTelemetryParams{}, apperr.New(apperr.InvalidArgument, "session is required")
	}
	from, err := parseReplayTelemetryTime(c.Query("from"), "from")
	if err != nil {
		return replayTelemetryParams{}, err
	}
	to, err := parseReplayTelemetryTime(c.Query("to"), "to")
	if err != nil {
		return replayTelemetryParams{}, err
	}
	if !to.After(from) {
		return replayTelemetryParams{}, apperr.New(apperr.InvalidArgument, "to must be later than from")
	}
	if to.Sub(from) > replayTelemetryMaxSpan {
		return replayTelemetryParams{}, apperr.New(apperr.InvalidArgument, "from and to must be at most 24 hours apart")
	}
	after, err := parseReplayTelemetryAfter(c.Query("after"))
	if err != nil {
		return replayTelemetryParams{}, err
	}
	return replayTelemetryParams{session: sessionName, from: from, to: to, after: after}, nil
}

func parseReplayTelemetryTime(raw, name string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, apperr.New(apperr.InvalidArgument, "%s is required", name)
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, apperr.New(apperr.InvalidArgument, "%s must be an RFC 3339 time", name)
	}
	return parsed, nil
}

func parseReplayTelemetryAfter(raw string) (*telemetry.Cursor, error) {
	if raw == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var input replayTelemetryCursorInput
	if err := decoder.Decode(&input); err != nil {
		return nil, apperr.New(apperr.InvalidArgument, "after is not a valid cursor")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, apperr.New(apperr.InvalidArgument, "after is not a valid cursor")
	}
	if input.At == nil || input.ID == nil {
		return nil, apperr.New(apperr.InvalidArgument, "after cursor must contain at and id")
	}
	at, err := time.Parse(time.RFC3339Nano, *input.At)
	if err != nil {
		return nil, apperr.New(apperr.InvalidArgument, "after.at must be an RFC 3339 time")
	}
	return &telemetry.Cursor{At: at, ID: *input.ID}, nil
}

func replayTelemetryResponseFrom(records []telemetry.Record, next *telemetry.Cursor) replayTelemetryResponse {
	resp := replayTelemetryResponse{Records: make(wireSlice[replayTelemetryRecord], 0, len(records))}
	for _, record := range records {
		resp.Records = append(resp.Records, replayTelemetryRecord{
			ID:    record.ID,
			Name:  record.Name,
			At:    clock.Local(record.At),
			Attrs: record.Attrs,
		})
	}
	if next != nil {
		resp.Next = &replayTelemetryCursor{
			At: clock.Local(next.At),
			ID: next.ID,
		}
	}
	return resp
}
