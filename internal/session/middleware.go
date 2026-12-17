package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	nethttp "net/http"
	"strings"

	"github.com/gin-gonic/gin"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
)

const sessionHeader = "Devflow-Session"

const unregisteredSessionName = "not registered"

func sessionKeyFromHeader(raw string) string {
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "${") && strings.HasSuffix(raw, "}") {
		return ""
	}
	return raw
}

func toolFromRoute(route string) string {
	rest, ok := strings.CutPrefix(route, "/api/v1/")
	if !ok {
		return route
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return route
	}
	return parts[0] + "." + parts[1]
}

type problemCapture struct {
	gin.ResponseWriter
	problem bytes.Buffer
}

func (w *problemCapture) Write(p []byte) (int, error) {
	if isProblemContentType(w.Header().Get("Content-Type")) {
		_, _ = w.problem.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func (w *problemCapture) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func isProblemContentType(contentType string) bool {
	mediaType, _, _ := strings.Cut(contentType, ";")
	return strings.EqualFold(strings.TrimSpace(mediaType), "application/problem+json")
}

func errorCodeFromProblem(contentType string, body []byte, status int) string {
	if isProblemContentType(contentType) && len(body) > 0 {
		var doc struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(body, &doc) == nil {
			if code, ok := apperr.FromType(doc.Type); ok {
				return string(code)
			}
		}
	}
	if status == nethttp.StatusInternalServerError {
		return string(apperr.Internal)
	}
	return ""
}

func (s *service) middleware(logger *slog.Logger) speedhttp.Middleware {
	if logger == nil {
		logger = speedlog.Default()
	}
	return speedhttp.Middleware{
		Name:  "session",
		Stage: speedhttp.StageObserve,
		Handler: func(c *gin.Context) {
			key := sessionKeyFromHeader(c.GetHeader(sessionHeader))
			ctx, call := withCall(c.Request.Context(), key)
			c.Request = c.Request.WithContext(ctx)
			entry, _ := speedhttp.EntryOf(ctx)
			if !entry.Derived {
				c.Next()
				return
			}

			capture := &problemCapture{ResponseWriter: c.Writer}
			c.Writer = capture
			c.Next()
			s.logToolCall(logger, c, call, capture, key)
		},
	}
}

func (s *service) logToolCall(logger *slog.Logger, c *gin.Context, call *call, capture *problemCapture, key string) {
	status := c.Writer.Status()
	code := errorCodeFromProblem(c.Writer.Header().Get("Content-Type"), capture.problem.Bytes(), status)
	notedName, project := call.noted()
	sessionName := notedName
	if sessionName == "" {
		sessionName = unregisteredSessionName
	}

	attrs := []any{
		"session", sessionName,
		"project", project,
		"tool", toolFromRoute(c.FullPath()),
		"status", status,
		"code", code,
	}
	if errors.Is(c.Request.Context().Err(), context.Canceled) {
		attrs = append(attrs, "canceled", true)
	}
	logger.Info("tool call", attrs...)

	if key != "" && notedName != "" && status >= 200 && status < 300 {
		s.noteCall(key)
	}
}
