package external_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
)

// TestChangeDataJSON checks that each change data struct serializes to the keys listed for its change kind and round-trips unchanged.
func TestChangeDataJSON(t *testing.T) {
	startedAt := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	finishedAt := time.Date(2026, 12, 17, 10, 5, 30, 0, time.UTC)

	tests := []struct {
		name     string
		data     any
		wantKeys []string
		decode   func() any
	}{
		{
			name: "issue-comment",
			data: &external.IssueCommentData{
				Issue:     42,
				CommentID: 9001,
				Author:    "engineer-1",
				Body:      "looks good",
				URL:       "https://github.com/owner/repo/issues/42#issuecomment-9001",
			},
			wantKeys: []string{"issue", "comment_id", "author", "body", "url"},
			decode:   func() any { return &external.IssueCommentData{} },
		},
		{
			name: "target-moved",
			data: &external.TargetMovedData{
				From:   "0123456789abcdef0123456789abcdef01234567",
				To:     "89abcdef0123456789abcdef0123456789abcdef",
				Forced: true,
			},
			wantKeys: []string{"from", "to", "forced"},
			decode:   func() any { return &external.TargetMovedData{} },
		},
		{
			name: "target-ci-finished",
			data: &external.TargetCIFinishedData{
				Commit:     "0123456789abcdef0123456789abcdef01234567",
				Attempt:    2,
				StartedAt:  startedAt,
				FinishedAt: finishedAt,
			},
			wantKeys: []string{"commit", "attempt", "started_at", "finished_at"},
			decode:   func() any { return &external.TargetCIFinishedData{} },
		},
		{
			name: "target-ci-failed",
			data: &external.TargetCIFailedData{
				Commit: "0123456789abcdef0123456789abcdef01234567",
				Failed: []string{"test", "lint"},
				URL:    "https://github.com/owner/repo/actions/runs/12345",
			},
			wantKeys: []string{"commit", "failed", "url"},
			decode:   func() any { return &external.TargetCIFailedData{} },
		},
		{
			name: "target-ci-recovered",
			data: &external.TargetCIRecoveredData{
				Commit: "0123456789abcdef0123456789abcdef01234567",
			},
			wantKeys: []string{"commit"},
			decode:   func() any { return &external.TargetCIRecoveredData{} },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(tc.data)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}

			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatalf("unmarshal into map: %v", err)
			}
			gotKeys := make([]string, 0, len(fields))
			for key := range fields {
				gotKeys = append(gotKeys, key)
			}
			slices.Sort(gotKeys)
			wantKeys := slices.Clone(tc.wantKeys)
			slices.Sort(wantKeys)
			if !reflect.DeepEqual(gotKeys, wantKeys) {
				t.Fatalf("keys = %v, want %v", gotKeys, wantKeys)
			}

			decoded := tc.decode()
			if err := json.Unmarshal(encoded, decoded); err != nil {
				t.Fatalf("unmarshal into struct: %v", err)
			}
			if !reflect.DeepEqual(decoded, tc.data) {
				t.Fatalf("round trip = %#v, want %#v", decoded, tc.data)
			}
		})
	}
}

// TestChangeDataZeroJSON checks that the zero value of each change data struct
// contains every JSON key, so adding omitempty to a field fails.
func TestChangeDataZeroJSON(t *testing.T) {
	tests := []struct {
		name     string
		value    any
		wantKeys []string
	}{
		{
			name:     "issue-comment",
			value:    external.IssueCommentData{},
			wantKeys: []string{"author", "body", "comment_id", "issue", "url"},
		},
		{
			name:     "target-moved",
			value:    external.TargetMovedData{},
			wantKeys: []string{"forced", "from", "to"},
		},
		{
			name:     "target-ci-finished",
			value:    external.TargetCIFinishedData{},
			wantKeys: []string{"attempt", "commit", "finished_at", "started_at"},
		},
		{
			name:     "target-ci-failed",
			value:    external.TargetCIFailedData{},
			wantKeys: []string{"commit", "failed", "url"},
		},
		{
			name:     "target-ci-recovered",
			value:    external.TargetCIRecoveredData{},
			wantKeys: []string{"commit"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatalf("unmarshal into map: %v", err)
			}
			gotKeys := make([]string, 0, len(fields))
			for key := range fields {
				gotKeys = append(gotKeys, key)
			}
			slices.Sort(gotKeys)
			wantKeys := slices.Clone(tc.wantKeys)
			slices.Sort(wantKeys)
			if !slices.Equal(gotKeys, wantKeys) {
				t.Fatalf("keys = %v, want %v", gotKeys, wantKeys)
			}
		})
	}
}
