package train

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
)

func TestContextProblemCancelLogging(t *testing.T) {
	cases := []struct {
		name          string
		err           error
		wantLevel     slog.Level
		wantMsg       string
		wantLogDetail string
	}{
		{
			name:          "canceled",
			err:           context.Canceled,
			wantLevel:     slog.LevelInfo,
			wantMsg:       "train request canceled by caller",
			wantLogDetail: "context canceled",
		},
		{
			name:          "wrapped canceled",
			err:           fmt.Errorf("waiting for target: %w", context.Canceled),
			wantLevel:     slog.LevelInfo,
			wantMsg:       "train request canceled by caller",
			wantLogDetail: "waiting for target: context canceled",
		},
		{
			name:          "deadline exceeded",
			err:           context.DeadlineExceeded,
			wantLevel:     slog.LevelError,
			wantMsg:       "train request context ended",
			wantLogDetail: "context deadline exceeded",
		},
		{
			name:          "canceled and deadline exceeded",
			err:           errors.Join(context.Canceled, context.DeadlineExceeded),
			wantLevel:     slog.LevelError,
			wantMsg:       "train request context ended",
			wantLogDetail: "context canceled",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			capture := &runtimeErrorsTestHandler{}
			svc := &Service{logger: slog.New(capture)}
			got := contextProblem(svc, tc.err)
			wi1AssertAppError(t, sharedErrorFrom(got), apperr.Internal, http.StatusInternalServerError,
				http.StatusText(http.StatusInternalServerError), "internal server error")
			eventsTestRequireLog(t, capture, tc.wantLevel, tc.wantMsg, tc.wantLogDetail)
		})
	}
}

func TestGitHubContextProblemCancelLogging(t *testing.T) {
	cases := []struct {
		name              string
		err               error
		wantLevel         slog.Level
		wantMsg           string
		wantLogDetail     string
		wantProblemDetail string
	}{
		{
			name:              "canceled",
			err:               context.Canceled,
			wantLevel:         slog.LevelInfo,
			wantMsg:           "train request canceled by caller",
			wantLogDetail:     "context canceled",
			wantProblemDetail: "GitHub request was canceled",
		},
		{
			name:              "wrapped canceled",
			err:               fmt.Errorf("reading branch head: %w", context.Canceled),
			wantLevel:         slog.LevelInfo,
			wantMsg:           "train request canceled by caller",
			wantLogDetail:     "reading branch head: context canceled",
			wantProblemDetail: "GitHub request was canceled",
		},
		{
			name:              "deadline exceeded",
			err:               context.DeadlineExceeded,
			wantLevel:         slog.LevelError,
			wantMsg:           "train GitHub request failed",
			wantLogDetail:     "context deadline exceeded",
			wantProblemDetail: "GitHub request timed out",
		},
		{
			name:              "canceled and deadline exceeded",
			err:               errors.Join(context.Canceled, context.DeadlineExceeded),
			wantLevel:         slog.LevelError,
			wantMsg:           "train GitHub request failed",
			wantLogDetail:     "context deadline exceeded",
			wantProblemDetail: "GitHub request timed out",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			capture := &runtimeErrorsTestHandler{}
			svc := &Service{logger: slog.New(capture)}
			got := githubContextProblem(svc, tc.err)
			wi1AssertAppError(t, sharedErrorFrom(got), apperr.GitHubError, http.StatusBadGateway,
				"GitHub request failed", tc.wantProblemDetail)
			eventsTestRequireLog(t, capture, tc.wantLevel, tc.wantMsg, tc.wantLogDetail)
		})
	}
}
