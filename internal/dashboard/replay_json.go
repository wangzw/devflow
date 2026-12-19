package dashboard

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

const replayJSONContentType = "application/json; charset=utf-8"

// writeReplayJSON writes a replay response in the same JSON encoding as
// json.Marshal without re-encoding each session already serialized while
// checking the page byte limit.
func writeReplayJSON(c *gin.Context, resp any) {
	var (
		buf []byte
		err error
	)
	switch v := resp.(type) {
	case replayResponse:
		buf, err = appendReplayResponse(make([]byte, 0, 4096), v)
	case replaySessionsPage:
		buf, err = appendReplaySessionsPage(make([]byte, 0, 4096), v)
	case replayEventsPage:
		buf, err = appendReplayEventsPage(make([]byte, 0, 4096), v)
	default:
		c.JSON(http.StatusOK, resp)
		return
	}
	if err != nil {
		c.JSON(http.StatusOK, resp)
		return
	}
	c.Data(http.StatusOK, replayJSONContentType, buf)
}

func appendReplayResponse(buf []byte, resp replayResponse) ([]byte, error) {
	first := true
	buf = append(buf, '{')
	var err error
	if buf, err = appendJSONField(buf, "now", resp.Now, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "from", resp.From, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "to", resp.To, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSliceField(buf, "projects", resp.Projects, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "bucket_seconds", resp.BucketSeconds, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "raw_since", resp.RawSince, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSliceField(buf, "items", resp.Items, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSliceField(buf, "initial", resp.Initial, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSliceField(buf, "events", resp.Events, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "next", resp.Next, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSliceField(buf, "waits", resp.Waits, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSliceField(buf, "pendings", resp.Pendings, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSliceField(buf, "decisions", resp.Decisions, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSliceField(buf, "anomalies", resp.Anomalies, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSliceField(buf, "gaps", resp.Gaps, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSessionsField(buf, "sessions", resp.Sessions, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "sessions_next", resp.SessionsNext, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSliceField(buf, "drops", resp.Drops, &first); err != nil {
		return nil, err
	}
	buf = append(buf, '}')
	return buf, nil
}

func appendReplaySessionsPage(buf []byte, resp replaySessionsPage) ([]byte, error) {
	first := true
	buf = append(buf, '{')
	var err error
	if buf, err = appendJSONField(buf, "now", resp.Now, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "from", resp.From, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "to", resp.To, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSessionsField(buf, "sessions", resp.Sessions, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "sessions_next", resp.SessionsNext, &first); err != nil {
		return nil, err
	}
	buf = append(buf, '}')
	return buf, nil
}

func appendReplayEventsPage(buf []byte, resp replayEventsPage) ([]byte, error) {
	first := true
	buf = append(buf, '{')
	var err error
	if buf, err = appendJSONField(buf, "now", resp.Now, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "from", resp.From, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "to", resp.To, &first); err != nil {
		return nil, err
	}
	if buf, err = appendSliceField(buf, "events", resp.Events, &first); err != nil {
		return nil, err
	}
	if buf, err = appendJSONField(buf, "next", resp.Next, &first); err != nil {
		return nil, err
	}
	buf = append(buf, '}')
	return buf, nil
}

func appendJSONKey(buf []byte, name string, first *bool) []byte {
	if !*first {
		buf = append(buf, ',')
	}
	*first = false
	buf = append(buf, '"')
	buf = append(buf, name...)
	buf = append(buf, '"', ':')
	return buf
}

func appendJSONField(buf []byte, name string, value any, first *bool) ([]byte, error) {
	buf = appendJSONKey(buf, name, first)
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return append(buf, raw...), nil
}

func appendSliceField[T any](buf []byte, name string, values wireSlice[T], first *bool) ([]byte, error) {
	buf = appendJSONKey(buf, name, first)
	if len(values) == 0 {
		return append(buf, '[', ']'), nil
	}
	raw, err := json.Marshal([]T(values))
	if err != nil {
		return nil, err
	}
	return append(buf, raw...), nil
}

func appendSessionsField(buf []byte, name string, values wireSlice[replaySession], first *bool) ([]byte, error) {
	buf = appendJSONKey(buf, name, first)
	buf = append(buf, '[')
	for i, view := range values {
		if i > 0 {
			buf = append(buf, ',')
		}
		if len(view.raw) != 0 {
			buf = append(buf, view.raw...)
			continue
		}
		raw, err := encodeReplaySession(view)
		if err != nil {
			return nil, err
		}
		buf = append(buf, raw...)
	}
	return append(buf, ']'), nil
}

// encodeReplaySession serializes a session in the same JSON shape as
// json.Marshal without reflection or the wireSlice Marshaler overhead.
func encodeReplaySession(view replaySession) ([]byte, error) {
	buf := make([]byte, 0, 256+len(view.Buckets)*200+len(view.Days)*140)
	buf = append(buf, `{"session":`...)
	name, err := json.Marshal(view.Session)
	if err != nil {
		return nil, err
	}
	buf = append(buf, name...)
	buf = append(buf, `,"buckets":[`...)
	for i, bucket := range view.Buckets {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf, err = appendReplayBucketJSON(buf, bucket)
		if err != nil {
			return nil, err
		}
	}
	buf = append(buf, `],"days":[`...)
	for i, day := range view.Days {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf, err = appendReplayDayJSON(buf, day)
		if err != nil {
			return nil, err
		}
	}
	return append(buf, ']', '}'), nil
}

func appendReplayBucketJSON(buf []byte, bucket replayBucket) ([]byte, error) {
	buf = append(buf, `{"start":`...)
	var err error
	if buf, err = appendJSONTime(buf, bucket.Start); err != nil {
		return nil, err
	}
	buf = append(buf, `,"active_seconds":`...)
	if buf, err = appendJSONFloat(buf, bucket.ActiveSeconds); err != nil {
		return nil, err
	}
	buf = append(buf, `,"requests":`...)
	buf = strconv.AppendInt(buf, int64(bucket.Requests), 10)
	buf = append(buf, `,"errors":`...)
	buf = strconv.AppendInt(buf, int64(bucket.Errors), 10)
	buf = append(buf, `,"tool_calls":`...)
	buf = strconv.AppendInt(buf, int64(bucket.ToolCalls), 10)
	buf = append(buf, `,"tool_failures":`...)
	buf = strconv.AppendInt(buf, int64(bucket.ToolFailures), 10)
	buf = append(buf, `,"compactions":`...)
	buf = strconv.AppendInt(buf, int64(bucket.Compactions), 10)
	buf = append(buf, `,"subagents":`...)
	buf = strconv.AppendInt(buf, int64(bucket.Subagents), 10)
	buf = append(buf, `,"tokens":`...)
	if buf, err = appendReplayTokensJSON(buf, bucket.Tokens); err != nil {
		return nil, err
	}
	return append(buf, '}'), nil
}

func appendReplayDayJSON(buf []byte, day replayDay) ([]byte, error) {
	buf = append(buf, `{"day":`...)
	raw, err := json.Marshal(day.Day)
	if err != nil {
		return nil, err
	}
	buf = append(buf, raw...)
	buf = append(buf, `,"active_seconds":`...)
	if buf, err = appendJSONFloat(buf, day.ActiveSeconds); err != nil {
		return nil, err
	}
	buf = append(buf, `,"requests":`...)
	buf = strconv.AppendInt(buf, int64(day.Requests), 10)
	buf = append(buf, `,"errors":`...)
	buf = strconv.AppendInt(buf, int64(day.Errors), 10)
	buf = append(buf, `,"tool_calls":`...)
	buf = strconv.AppendInt(buf, int64(day.ToolCalls), 10)
	buf = append(buf, `,"tool_failures":`...)
	buf = strconv.AppendInt(buf, int64(day.ToolFailures), 10)
	buf = append(buf, `,"compactions":`...)
	buf = strconv.AppendInt(buf, int64(day.Compactions), 10)
	buf = append(buf, `,"subagents":`...)
	buf = strconv.AppendInt(buf, int64(day.Subagents), 10)
	buf = append(buf, `,"tokens":`...)
	if buf, err = appendReplayTokensJSON(buf, day.Tokens); err != nil {
		return nil, err
	}
	return append(buf, '}'), nil
}

func appendReplayTokensJSON(buf []byte, tokens replayTokens) ([]byte, error) {
	buf = append(buf, `{"input":`...)
	buf = strconv.AppendInt(buf, tokens.Input, 10)
	buf = append(buf, `,"output":`...)
	buf = strconv.AppendInt(buf, tokens.Output, 10)
	buf = append(buf, `,"cache_read":`...)
	buf = strconv.AppendInt(buf, tokens.CacheRead, 10)
	buf = append(buf, `,"cache_creation":`...)
	buf = strconv.AppendInt(buf, tokens.CacheCreation, 10)
	buf = append(buf, `,"sum":`...)
	buf = strconv.AppendInt(buf, tokens.Sum, 10)
	return append(buf, '}'), nil
}

func appendJSONTime(buf []byte, t time.Time) ([]byte, error) {
	raw, err := t.MarshalJSON()
	if err != nil {
		return nil, err
	}
	return append(buf, raw...), nil
}

func appendJSONFloat(buf []byte, value float64) ([]byte, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		_, err := json.Marshal(value)
		return nil, err
	}
	abs := math.Abs(value)
	format := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	buf = strconv.AppendFloat(buf, value, format, -1, 64)
	if format == 'e' {
		n := len(buf)
		if n >= 4 && buf[n-4] == 'e' && buf[n-3] == '-' && buf[n-2] == '0' {
			buf[n-2] = buf[n-1]
			buf = buf[:n-1]
		}
	}
	return buf, nil
}
