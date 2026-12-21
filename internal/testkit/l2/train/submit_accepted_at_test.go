package train

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
)

func submitAcceptedAtResponseRaw(t *testing.T, raw []byte, label string) (string, json.RawMessage) {
	t.Helper()
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decoding %s %s: %v", label, raw, err)
	}
	value, ok := document["accepted_at"]
	if !ok {
		t.Fatalf("%s %s lacks accepted_at", label, raw)
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		t.Fatalf("decoding %s accepted_at %s: %v", label, value, err)
	}
	return text, value
}

func submitAcceptedAtStatusRaw(t *testing.T, raw []byte, segmentID int64) (string, json.RawMessage) {
	t.Helper()
	var document struct {
		Segments []struct {
			SegmentID  int64           `json:"segment_id"`
			AcceptedAt json.RawMessage `json:"accepted_at"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decoding train.status %s: %v", raw, err)
	}
	for _, segment := range document.Segments {
		if segment.SegmentID != segmentID {
			continue
		}
		if len(segment.AcceptedAt) == 0 {
			t.Fatalf("train.status segment %d lacks accepted_at: %s", segmentID, raw)
		}
		var text string
		if err := json.Unmarshal(segment.AcceptedAt, &text); err != nil {
			t.Fatalf("decoding train.status segment %d accepted_at %s: %v", segmentID, segment.AcceptedAt, err)
		}
		return text, segment.AcceptedAt
	}
	t.Fatalf("train.status %s lacks segment %d", raw, segmentID)
	return "", nil
}

func submitAcceptedAtAssertUTC(t *testing.T, label, acceptedAt string, want time.Time) {
	t.Helper()
	if !strings.HasSuffix(acceptedAt, "Z") {
		t.Errorf("%s accepted_at = %q, want UTC RFC3339Nano ending in Z", label, acceptedAt)
	}
	parsed, err := time.Parse(time.RFC3339Nano, acceptedAt)
	if err != nil {
		t.Fatalf("%s accepted_at = %q: %v", label, acceptedAt, err)
	}
	if parsed.Location() != time.UTC {
		t.Errorf("%s accepted_at = %q, parsed location = %v, want UTC", label, acceptedAt, parsed.Location())
	}
	if !parsed.Equal(want) {
		t.Errorf("%s accepted_at = %q, want UTC instant %s", label, acceptedAt, want.UTC().Format(time.RFC3339Nano))
	}
	if wantUTC := want.UTC().Format(time.RFC3339Nano); acceptedAt != wantUTC {
		t.Errorf("%s accepted_at = %q, want %q", label, acceptedAt, wantUTC)
	}
}

func submitAcceptedAtFetchStatus(t *testing.T, h *testkit.Harness) []byte {
	t.Helper()
	res := l2TrainDo(t, h, http.MethodGet, l2TrainTargetPath("main", "/status"), "")
	if res.status != http.StatusOK {
		t.Fatalf("GET train.status status = %d, body=%s", res.status, res.body)
	}
	return res.body
}

func submitAcceptedAtNonUTCHarness(t *testing.T) (*testkit.Harness, time.Time) {
	t.Helper()
	zone := time.FixedZone("CST", 8*60*60)
	start := time.Date(2026, 12, 14, 17, 30, 0, 123456789, zone)
	h := l2TrainStart(t, func(env *l2TrainEnv) {
		env.clockStart = start
	})
	got := h.Clock().Now()
	if got.Location() != zone {
		t.Fatalf("harness clock location = %v, want %v", got.Location(), zone)
	}
	if want := "2026-12-14T17:30:00.123456789+08:00"; got.Format(time.RFC3339Nano) != want {
		t.Fatalf("harness clock start = %q, want %q", got.Format(time.RFC3339Nano), want)
	}
	return h, start
}

// TestSubmitAcceptedAtNonUTCClock checks submit responses started from a
// +08:00 manual clock serialize accepted_at in UTC RFC3339Nano and keep it
// byte-for-byte equal across train.submit, train.status and idempotent replay.
func TestSubmitAcceptedAtNonUTCClock(t *testing.T) {
	t.Run("normal submit", func(t *testing.T) {
		h, want := submitAcceptedAtNonUTCHarness(t)
		base := l2TrainPrepareTarget(t, h, "main")
		head := l2TrainCreateBranch(t, h, "train/main/tz-normal", base, map[string]string{"tz-normal.txt": "normal\n"})
		payload := map[string]any{
			"target": "main", "branch": "train/main/tz-normal", "head": head, "base": base,
			"tag": "utc-normal", "requested_by": "dev",
		}
		status, document, body := l2TrainDoJSON(t, h, http.MethodPost, "/api/v1/trains/submit", payload)
		if status != http.StatusOK {
			t.Fatalf("POST train.submit status = %d, body=%s", status, body)
		}
		acceptedText, acceptedRaw := submitAcceptedAtResponseRaw(t, body, "normal submit response")
		submitAcceptedAtAssertUTC(t, "normal submit", acceptedText, want)

		segmentID := l2TrainRequireIntField(t, document, "segment_id")
		statusText, statusRaw := submitAcceptedAtStatusRaw(t, submitAcceptedAtFetchStatus(t, h), segmentID)
		if statusText != acceptedText || !bytes.Equal(statusRaw, acceptedRaw) {
			t.Errorf("normal submit accepted_at = %s (%q), train.status accepted_at = %s (%q), want byte-for-byte equal",
				acceptedRaw, acceptedText, statusRaw, statusText)
		}

		h.Clock().Advance(5 * time.Minute)
		replayStatus, _, replayBody := l2TrainDoJSON(t, h, http.MethodPost, "/api/v1/trains/submit", payload)
		if replayStatus != http.StatusOK {
			t.Fatalf("idempotent POST train.submit status = %d, body=%s", replayStatus, replayBody)
		}
		replayText, replayRaw := submitAcceptedAtResponseRaw(t, replayBody, "normal submit replay response")
		if replayText != acceptedText || !bytes.Equal(replayRaw, acceptedRaw) {
			t.Errorf("idempotent normal submit accepted_at = %s (%q), want original %s (%q)",
				replayRaw, replayText, acceptedRaw, acceptedText)
		}
	})

	t.Run("urgent submit", func(t *testing.T) {
		h, want := submitAcceptedAtNonUTCHarness(t)
		base := l2TrainPrepareTarget(t, h, "main")
		head := l2TrainCreateBranch(t, h, "train/main/tz-urgent", base, map[string]string{"tz-urgent.txt": "urgent\n"})
		payload := map[string]any{
			"target": "main", "branch": "train/main/tz-urgent", "head": head, "base": base,
			"tag": "utc-urgent", "requested_by": "dev", "mode": "urgent", "reason": "non-UTC clock check",
		}
		status, document, body := l2TrainDoJSON(t, h, http.MethodPost, "/api/v1/trains/submit", payload)
		if status != http.StatusOK {
			t.Fatalf("POST urgent train.submit status = %d, body=%s", status, body)
		}
		acceptedText, acceptedRaw := submitAcceptedAtResponseRaw(t, body, "urgent submit response")
		submitAcceptedAtAssertUTC(t, "urgent submit", acceptedText, want)

		segmentID := l2TrainRequireIntField(t, document, "segment_id")
		statusText, statusRaw := submitAcceptedAtStatusRaw(t, submitAcceptedAtFetchStatus(t, h), segmentID)
		if statusText != acceptedText || !bytes.Equal(statusRaw, acceptedRaw) {
			t.Errorf("urgent submit accepted_at = %s (%q), train.status accepted_at = %s (%q), want byte-for-byte equal",
				acceptedRaw, acceptedText, statusRaw, statusText)
		}

		h.Clock().Advance(5 * time.Minute)
		replayStatus, _, replayBody := l2TrainDoJSON(t, h, http.MethodPost, "/api/v1/trains/submit", payload)
		if replayStatus != http.StatusOK {
			t.Fatalf("idempotent urgent POST train.submit status = %d, body=%s", replayStatus, replayBody)
		}
		replayText, replayRaw := submitAcceptedAtResponseRaw(t, replayBody, "urgent submit replay response")
		if replayText != acceptedText || !bytes.Equal(replayRaw, acceptedRaw) {
			t.Errorf("idempotent urgent submit accepted_at = %s (%q), want original %s (%q)",
				replayRaw, replayText, acceptedRaw, acceptedText)
		}
	})
}
