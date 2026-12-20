package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type actionIntent struct {
	Kind            string `json:"-"`
	Target          string `json:"target,omitempty"`
	SegmentID       int64  `json:"segment_id,omitempty"`
	Branch          string `json:"branch,omitempty"`
	Base            string `json:"base,omitempty"`
	Head            string `json:"head,omitempty"`
	SHA             string `json:"sha,omitempty"`
	Title           string `json:"title,omitempty"`
	Body            string `json:"body,omitempty"`
	RunID           int64  `json:"run_id,omitempty"`
	Number          int    `json:"number,omitempty"`
	PreviousAttempt int    `json:"previous_attempt,omitempty"`
}

type actionResult struct {
	Number       int        `json:"number,omitempty"`
	URL          string     `json:"url,omitempty"`
	HeadSHA      string     `json:"head_sha,omitempty"`
	RunID        int64      `json:"run_id,omitempty"`
	Attempt      int        `json:"attempt,omitempty"`
	Error        string     `json:"error,omitempty"`
	ErrorKind    string     `json:"error_kind,omitempty"`
	ConflictHead string     `json:"conflict_head,omitempty"`
	UnknownAt    *time.Time `json:"unknown_at,omitempty"`
}

type actionHandler func(ctx context.Context, tx *gorm.DB, a actionRow) (actionResult, actionOutcome, error)

func actionTarget(row actionRow, intent actionIntent) string {
	if row.Target != "" {
		return row.Target
	}
	return intent.Target
}

func intentLandHead(intent actionIntent) string {
	if intent.SHA != "" {
		return intent.SHA
	}
	return intent.Head
}

func landIntentMatches(intent actionIntent, segmentID int64, head string) bool {
	if segmentID > 0 && intent.SegmentID == segmentID {
		return head == "" || intentLandHead(intent) == head
	}
	if intent.SegmentID == 0 && head != "" {
		return intentLandHead(intent) == head
	}
	return false
}

func workflowRunFinished(run github.WorkflowRun) bool {
	return strings.EqualFold(run.Status, "completed") || run.Conclusion != ""
}

func isGitHubKind(err error, want github.Kind) bool {
	kind, ok := github.KindOf(err)
	return ok && kind == want
}

func decodeActionResult(raw string) actionResult {
	var res actionResult
	if strings.TrimSpace(raw) == "" {
		return res
	}
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return actionResult{}
	}
	return res
}

func decodeActionIntent(row actionRow) (actionIntent, error) {
	var intent actionIntent
	if strings.TrimSpace(row.Intent) == "" {
		return actionIntent{}, errors.New("empty action intent")
	}
	if err := json.Unmarshal([]byte(row.Intent), &intent); err != nil {
		return actionIntent{}, fmt.Errorf("decode %s intent: %w", row.Kind, err)
	}
	intent.Kind = row.Kind
	if intent.Target == "" {
		intent.Target = row.Target
	}
	return intent, nil
}

func storedActionResult(raw string) actionResult {
	if raw == "" {
		return actionResult{}
	}
	var result actionResult
	_ = json.Unmarshal([]byte(raw), &result)
	return result
}
