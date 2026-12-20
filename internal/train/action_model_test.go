package train

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	github "github.com/wangzw/devflow/internal/external/github/rest"
)

// TestActionModelIntentDecode checks action intent decoding, row fallbacks and error cases.
func TestActionModelIntentDecode(t *testing.T) {
	row := actionRow{
		Kind:   actionKindLand,
		Target: "main",
		Intent: `{"target":"integ","segment_id":7,"branch":"train/main/7","base":"base","head":"head","sha":"sha","title":"title","body":"body","run_id":9,"number":10,"previous_attempt":2}`,
	}
	intent, err := decodeActionIntent(row)
	if err != nil {
		t.Fatalf("decodeActionIntent: %v", err)
	}
	want := actionIntent{
		Kind:            actionKindLand,
		Target:          "integ",
		SegmentID:       7,
		Branch:          "train/main/7",
		Base:            "base",
		Head:            "head",
		SHA:             "sha",
		Title:           "title",
		Body:            "body",
		RunID:           9,
		Number:          10,
		PreviousAttempt: 2,
	}
	if intent != want {
		t.Errorf("decodeActionIntent = %+v, want %+v", intent, want)
	}

	fallback := actionRow{
		Kind:   actionKindLand,
		Target: "main",
		Intent: `{"segment_id":7,"head":"head"}`,
	}
	intent, err = decodeActionIntent(fallback)
	if err != nil {
		t.Fatalf("decodeActionIntent fallback: %v", err)
	}
	if intent.Kind != actionKindLand || intent.Target != "main" || intent.SegmentID != 7 || intent.Head != "head" {
		t.Errorf("decodeActionIntent fallback = %+v, want kind land, target main, segment 7, head head", intent)
	}

	for _, empty := range []string{"", "   \n\t"} {
		_, decodeErr := decodeActionIntent(actionRow{Kind: actionKindLand, Intent: empty})
		if decodeErr == nil {
			t.Errorf("decodeActionIntent(%q) succeeded, want an error", empty)
		}
	}
	if _, decodeErr := decodeActionIntent(actionRow{Kind: actionKindLand, Intent: `{"segment_id":}`}); decodeErr == nil {
		t.Error("decodeActionIntent malformed JSON succeeded, want an error")
	} else if !strings.Contains(decodeErr.Error(), "decode land intent") {
		t.Errorf("malformed intent error = %q, want it to name kind land", decodeErr)
	}

	raw, err := json.Marshal(actionIntent{Kind: actionKindLand, Target: "main", SegmentID: 3, Head: "head"})
	if err != nil {
		t.Fatalf("encoding actionIntent: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decoding encoded intent: %v", err)
	}
	if _, ok := fields["kind"]; ok {
		t.Errorf("encoded intent includes kind: %s", raw)
	}
	if _, ok := fields["segment_id"]; !ok {
		t.Errorf("encoded intent omits segment_id: %s", raw)
	}
	if _, ok := fields["branch"]; ok {
		t.Errorf("encoded intent includes empty branch: %s", raw)
	}
}

// TestActionModelTargetAndLandHead checks target selection, land head selection and intent matching.
func TestActionModelTargetAndLandHead(t *testing.T) {
	if got := actionTarget(actionRow{Target: "main"}, actionIntent{Target: "integ"}); got != "main" {
		t.Errorf("actionTarget row override = %q, want main", got)
	}
	if got := actionTarget(actionRow{}, actionIntent{Target: "integ"}); got != "integ" {
		t.Errorf("actionTarget intent fallback = %q, want integ", got)
	}
	if got := actionTarget(actionRow{}, actionIntent{}); got != "" {
		t.Errorf("actionTarget empty = %q, want empty", got)
	}

	if got := intentLandHead(actionIntent{SHA: "sha", Head: "head"}); got != "sha" {
		t.Errorf("intentLandHead with SHA = %q, want sha", got)
	}
	if got := intentLandHead(actionIntent{Head: "head"}); got != "head" {
		t.Errorf("intentLandHead with head = %q, want head", got)
	}
	if got := intentLandHead(actionIntent{}); got != "" {
		t.Errorf("intentLandHead empty = %q, want empty", got)
	}

	cases := []struct {
		name      string
		intent    actionIntent
		segmentID int64
		head      string
		want      bool
	}{
		{"segment head match", actionIntent{SegmentID: 5, Head: "h"}, 5, "h", true},
		{"segment empty head matches", actionIntent{SegmentID: 5, Head: "h"}, 5, "", true},
		{"segment head mismatch", actionIntent{SegmentID: 5, Head: "h"}, 5, "other", false},
		{"segment sha match", actionIntent{SegmentID: 5, Head: "h", SHA: "s"}, 5, "s", true},
		{"segment sha mismatch", actionIntent{SegmentID: 5, Head: "h", SHA: "s"}, 5, "h", false},
		{"segment id mismatch", actionIntent{SegmentID: 5, Head: "h"}, 6, "h", false},
		{"legacy head match", actionIntent{Head: "h"}, 5, "h", true},
		{"legacy sha match", actionIntent{SHA: "s"}, 5, "s", true},
		{"legacy empty head", actionIntent{Head: "h"}, 5, "", false},
		{"legacy mismatch", actionIntent{Head: "h"}, 5, "other", false},
		{"zero segment and zero head", actionIntent{}, 0, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := landIntentMatches(tc.intent, tc.segmentID, tc.head); got != tc.want {
				t.Errorf("landIntentMatches(%+v, %d, %q) = %v, want %v", tc.intent, tc.segmentID, tc.head, got, tc.want)
			}
		})
	}
}

// TestActionModelResultDecoders checks both stored and tolerant result decoding behaviors.
func TestActionModelResultDecoders(t *testing.T) {
	unknownAt := time.Date(2026, 12, 14, 10, 30, 0, 0, time.UTC)
	full := actionResult{
		Number:       12,
		URL:          "https://example.test/pulls/12",
		HeadSHA:      "head12",
		RunID:        34,
		Attempt:      2,
		Error:        "boom",
		ErrorKind:    "conflict",
		ConflictHead: "other",
		UnknownAt:    &unknownAt,
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("encoding actionResult: %v", err)
	}
	if got := decodeActionResult(string(raw)); !reflect.DeepEqual(got, full) {
		t.Errorf("decodeActionResult round trip = %+v, want %+v", got, full)
	}
	if got := storedActionResult(string(raw)); !reflect.DeepEqual(got, full) {
		t.Errorf("storedActionResult round trip = %+v, want %+v", got, full)
	}

	for name, input := range map[string]string{
		"empty":      "",
		"whitespace": "   \n\t",
		"malformed":  "{not-json",
	} {
		t.Run(name, func(t *testing.T) {
			if got := decodeActionResult(input); got != (actionResult{}) {
				t.Errorf("decodeActionResult(%q) = %+v, want zero", input, got)
			}
			if got := storedActionResult(input); got != (actionResult{}) {
				t.Errorf("storedActionResult(%q) = %+v, want zero", input, got)
			}
		})
	}

	mixed := `{"number":"bad","url":"https://example.test/pr/7","head_sha":"abc"}`
	stored := storedActionResult(mixed)
	if stored.Number != 0 || stored.URL != "https://example.test/pr/7" || stored.HeadSHA != "abc" {
		t.Errorf("storedActionResult(%q) = %+v, want tolerant partial decode with URL and HeadSHA", mixed, stored)
	}
	if decoded := decodeActionResult(mixed); decoded != (actionResult{}) {
		t.Errorf("decodeActionResult(%q) = %+v, want zero on decode error", mixed, decoded)
	}
	if got := decodeActionResult(`{"number":3,"url":"u","unknown_field":true}`); got.Number != 3 || got.URL != "u" {
		t.Errorf("decodeActionResult with unknown field = %+v, want number 3 and url u", got)
	}
}

// TestActionModelHandlerSignature checks the shared action handler type accepts a decoder-friendly handler.
func TestActionModelHandlerSignature(t *testing.T) {
	var handler actionHandler = func(ctx context.Context, tx *gorm.DB, row actionRow) (actionResult, actionOutcome, error) {
		if ctx == nil {
			return actionResult{}, actionFailed, errors.New("missing context")
		}
		if tx != nil || row.Kind != actionKindLand {
			return actionResult{}, actionFailed, errors.New("unexpected handler arguments")
		}
		return actionResult{Number: 1}, actionDone, nil
	}
	res, out, err := handler(context.Background(), nil, actionRow{Kind: actionKindLand})
	if err != nil || out != actionDone || res.Number != 1 {
		t.Errorf("handler = %+v/%q/%v, want number 1 done nil", res, out, err)
	}
}

// TestActionModelWorkflowRunAndGitHubKind checks workflow run completion and GitHub error classification.
func TestActionModelWorkflowRunAndGitHubKind(t *testing.T) {
	cases := []struct {
		name string
		run  github.WorkflowRun
		want bool
	}{
		{"completed", github.WorkflowRun{Status: "completed"}, true},
		{"completed case insensitive", github.WorkflowRun{Status: "COMPLETED"}, true},
		{"conclusion set", github.WorkflowRun{Status: "in_progress", Conclusion: "failure"}, true},
		{"in progress", github.WorkflowRun{Status: "in_progress"}, false},
		{"queued", github.WorkflowRun{Status: "queued", Conclusion: ""}, false},
		{"zero", github.WorkflowRun{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := workflowRunFinished(tc.run); got != tc.want {
				t.Errorf("workflowRunFinished(%+v) = %v, want %v", tc.run, got, tc.want)
			}
		})
	}

	notFound := &github.Error{Kind: github.NotFound, Status: 404, Message: "missing"}
	if !isGitHubKind(notFound, github.NotFound) {
		t.Error("isGitHubKind(notFound, NotFound) = false, want true")
	}
	if isGitHubKind(notFound, github.Conflict) {
		t.Error("isGitHubKind(notFound, Conflict) = true, want false")
	}
	wrapped := fmt.Errorf("rejected: %w", notFound)
	if !isGitHubKind(wrapped, github.NotFound) {
		t.Error("isGitHubKind(wrapped notFound, NotFound) = false, want true")
	}
	if isGitHubKind(errors.New("plain"), github.NotFound) {
		t.Error("isGitHubKind(plain error, NotFound) = true, want false")
	}
	if isGitHubKind(nil, github.NotFound) {
		t.Error("isGitHubKind(nil, NotFound) = true, want false")
	}
}
