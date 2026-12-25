package notify

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func trimTestNotification() notifyNotification {
	project := "project-a"
	issue := "42"
	return notifyNotification{
		Number: 7,
		At: time.Date(2026, 12, 24, 10, 0, 0, 123456789,
			time.FixedZone("CST", 8*60*60)),
		Project:         &project,
		Event:           "anomaly",
		Item:            &notifyItem{ID: 3, Kind: "issue", Title: "Fix it", Issue: &issue, Status: "open"},
		Text:            "hello",
		Recipients:      []string{"engineer-1", "engineer-2"},
		Anomalies:       []int64{1, 2},
		ClosedAnomalies: []int64{2},
		Train:           &notifyTrainMetadata{Target: "main", EventID: 9, SegmentID: 4},
		Delayed:         true,
		HandedOver:      &notifyHandedOver{From: "architect-a", Number: 5},
	}
}

func decodeJSONObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("decoding JSON %s: %v", raw, err)
	}
	return object
}

func TestTrimEventPayloadLimitAndText(t *testing.T) {
	t.Run("small payload stays unchanged", func(t *testing.T) {
		n := trimTestNotification()
		original := n

		result, err := trimEventPayload(n)
		if err != nil {
			t.Fatalf("trimEventPayload: %v", err)
		}
		payload, ok := result.(notifyEventPayload)
		if !ok {
			t.Fatalf("result = %T, want notifyEventPayload", result)
		}
		if payload.DetailsOmitted {
			t.Error("DetailsOmitted = true, want false")
		}

		payloadRaw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshaling payload: %v", err)
		}
		if len(payloadRaw) > eventPayloadLimit {
			t.Errorf("payload length = %d, want <= %d", len(payloadRaw), eventPayloadLimit)
		}
		if _, ok := decodeJSONObject(t, payloadRaw)["details_omitted"]; ok {
			t.Errorf("payload JSON includes details_omitted: %s", payloadRaw)
		}
		if _, ok := decodeJSONObject(t, payloadRaw)["handed_over"]; !ok {
			t.Errorf("payload JSON has no handed_over: %s", payloadRaw)
		}
		notificationRaw, err := json.Marshal(n)
		if err != nil {
			t.Fatalf("marshaling notification: %v", err)
		}
		if !reflect.DeepEqual(decodeJSONObject(t, payloadRaw), decodeJSONObject(t, notificationRaw)) {
			t.Errorf("payload JSON = %s, want notification JSON %s", payloadRaw, notificationRaw)
		}
		if !reflect.DeepEqual(n, original) {
			t.Error("trimEventPayload mutated the input notification")
		}
	})

	t.Run("exact limit", func(t *testing.T) {
		n := notifyNotification{
			Number:     11,
			At:         time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC),
			Event:      "notice",
			Recipients: []string{"engineer-1"},
		}
		base := notifyEventPayloadFromNotification(n)
		baseRaw, err := json.Marshal(base)
		if err != nil {
			t.Fatalf("marshaling base payload: %v", err)
		}
		textLen := eventPayloadLimit - len(baseRaw)
		if textLen <= 0 {
			t.Fatalf("base payload length %d leaves no room for text", len(baseRaw))
		}
		n.Text = strings.Repeat("a", textLen)
		fullRaw, err := json.Marshal(notifyEventPayloadFromNotification(n))
		if err != nil {
			t.Fatalf("marshaling full payload: %v", err)
		}
		if len(fullRaw) != eventPayloadLimit {
			t.Fatalf("full payload length = %d, want exactly %d", len(fullRaw), eventPayloadLimit)
		}
		result, err := trimEventPayload(n)
		if err != nil {
			t.Fatalf("trimEventPayload at exact limit: %v", err)
		}
		payload, ok := result.(notifyEventPayload)
		if !ok {
			t.Fatalf("result = %T, want notifyEventPayload", result)
		}
		if payload.DetailsOmitted {
			t.Error("DetailsOmitted = true at exact limit, want false")
		}
		if payload.Text != n.Text {
			t.Errorf("trimmed text length = %d, want full length %d", len(payload.Text), len(n.Text))
		}

		n.Text = strings.Repeat("a", textLen+1)
		original := n
		result, err = trimEventPayload(n)
		if err != nil {
			t.Fatalf("trimEventPayload just over limit: %v", err)
		}
		payload, ok = result.(notifyEventPayload)
		if !ok {
			t.Fatalf("result = %T, want notifyEventPayload", result)
		}
		if !payload.DetailsOmitted {
			t.Error("DetailsOmitted = false over the limit, want true")
		}
		trimmedBase := notifyEventPayloadFromNotification(n)
		trimmedBase.DetailsOmitted = true
		trimmedBase.Text = ""
		emptyRaw, err := json.Marshal(trimmedBase)
		if err != nil {
			t.Fatalf("marshaling trimmed base: %v", err)
		}
		wantLen := eventPayloadLimit - len(emptyRaw)
		if len(payload.Text) != wantLen {
			t.Errorf("trimmed text length = %d, want %d", len(payload.Text), wantLen)
		}
		if payload.Text != n.Text[:wantLen] {
			t.Error("trimmed text is not a prefix of the original text")
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshaling trimmed payload: %v", err)
		}
		if len(raw) != eventPayloadLimit {
			t.Errorf("trimmed payload length = %d, want %d", len(raw), eventPayloadLimit)
		}
		candidate := payload
		candidate.Text = n.Text[:wantLen+1]
		candidateRaw, err := json.Marshal(candidate)
		if err != nil {
			t.Fatalf("marshaling candidate: %v", err)
		}
		if len(candidateRaw) <= eventPayloadLimit {
			t.Errorf("candidate with one more rune length = %d, want > %d", len(candidateRaw), eventPayloadLimit)
		}
		if !reflect.DeepEqual(n, original) {
			t.Error("trimEventPayload mutated the input notification")
		}
	})

	t.Run("escaped text trims at rune boundary", func(t *testing.T) {
		n := trimTestNotification()
		n.Text = strings.Repeat("<", 2048) + strings.Repeat("\x01", 2048) +
			strings.Repeat("&", 2048) + strings.Repeat("é", 1024)
		if len(n.Text) != 8192 {
			t.Fatalf("test text length = %d, want 8192", len(n.Text))
		}
		originalText := n.Text
		original := n

		result, err := trimEventPayload(n)
		if err != nil {
			t.Fatalf("trimEventPayload: %v", err)
		}
		payload, ok := result.(notifyEventPayload)
		if !ok {
			t.Fatalf("result = %T, want notifyEventPayload", result)
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshaling trimmed payload: %v", err)
		}
		if len(raw) > eventPayloadLimit {
			t.Errorf("payload length = %d, want <= %d", len(raw), eventPayloadLimit)
		}
		if !payload.DetailsOmitted {
			t.Error("DetailsOmitted = false, want true")
		}
		if !utf8.ValidString(payload.Text) {
			t.Error("trimmed text is not valid UTF-8")
		}
		if !strings.HasPrefix(originalText, payload.Text) {
			t.Error("trimmed text is not a prefix of the original text")
		}
		if len(payload.Text) == 0 || len(payload.Text) >= len(originalText) {
			t.Fatalf("trimmed text length = %d, want between 0 and %d", len(payload.Text), len(originalText))
		}
		next, _ := utf8.DecodeRuneInString(originalText[len(payload.Text):])
		candidate := payload
		candidate.Text = payload.Text + string(next)
		candidateRaw, err := json.Marshal(candidate)
		if err != nil {
			t.Fatalf("marshaling candidate: %v", err)
		}
		if len(candidateRaw) <= eventPayloadLimit {
			t.Errorf("candidate with one more rune length = %d, want > %d", len(candidateRaw), eventPayloadLimit)
		}

		object := decodeJSONObject(t, raw)
		if object["details_omitted"] != true {
			t.Errorf("details_omitted = %v, want true", object["details_omitted"])
		}
		if len(payload.Recipients) != len(n.Recipients) ||
			!reflect.DeepEqual(payload.Anomalies, original.Anomalies) ||
			!reflect.DeepEqual(payload.ClosedAnomalies, original.ClosedAnomalies) ||
			payload.Number != original.Number ||
			!payload.At.Equal(original.At) ||
			payload.Event != original.Event ||
			!reflect.DeepEqual(payload.Project, original.Project) ||
			!reflect.DeepEqual(payload.Item, original.Item) ||
			!reflect.DeepEqual(payload.Train, original.Train) ||
			payload.Delayed != original.Delayed ||
			!reflect.DeepEqual(payload.HandedOver, original.HandedOver) {
			t.Error("trimmed payload changed fields other than text")
		}
		if !reflect.DeepEqual(n, original) || n.Text != originalText {
			t.Error("trimEventPayload mutated the input notification")
		}
	})
}

func TestTrimEventPayloadAnomaliesAndMinimal(t *testing.T) {
	t.Run("drops anomalies and keeps short text", func(t *testing.T) {
		n := trimTestNotification()
		n.Text = "short text"
		n.Anomalies = make([]int64, 0, 5000)
		for i := range 5000 {
			n.Anomalies = append(n.Anomalies, int64(100000+i))
		}
		n.ClosedAnomalies = []int64{1, 2, 3, 4, 5}
		original := n

		fullRaw, err := json.Marshal(notifyEventPayloadFromNotification(n))
		if err != nil {
			t.Fatalf("marshaling full payload: %v", err)
		}
		if len(fullRaw) <= eventPayloadLimit {
			t.Fatalf("full payload length = %d, want > %d", len(fullRaw), eventPayloadLimit)
		}

		result, err := trimEventPayload(n)
		if err != nil {
			t.Fatalf("trimEventPayload: %v", err)
		}
		payload, ok := result.(notifyEventPayload)
		if !ok {
			t.Fatalf("result = %T, want notifyEventPayload", result)
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshaling trimmed payload: %v", err)
		}
		if len(raw) > eventPayloadLimit {
			t.Errorf("trimmed payload length = %d, want <= %d", len(raw), eventPayloadLimit)
		}
		if !payload.DetailsOmitted {
			t.Error("DetailsOmitted = false, want true")
		}
		if payload.Text != "short text" {
			t.Errorf("Text = %q, want %q", payload.Text, "short text")
		}
		if payload.Anomalies != nil {
			t.Errorf("Anomalies = %v, want nil", payload.Anomalies)
		}
		if payload.ClosedAnomalies != nil {
			t.Errorf("ClosedAnomalies = %v, want nil", payload.ClosedAnomalies)
		}
		object := decodeJSONObject(t, raw)
		if object["details_omitted"] != true {
			t.Errorf("details_omitted = %v, want true", object["details_omitted"])
		}
		if _, ok := object["anomalies"]; ok {
			t.Errorf("payload JSON still has anomalies: %s", raw)
		}
		if _, ok := object["closed_anomalies"]; ok {
			t.Errorf("payload JSON still has closed_anomalies: %s", raw)
		}
		if !reflect.DeepEqual(payload.Recipients, n.Recipients) ||
			payload.Number != n.Number ||
			!payload.At.Equal(n.At) ||
			payload.Event != n.Event ||
			!reflect.DeepEqual(payload.Project, n.Project) ||
			!reflect.DeepEqual(payload.Item, n.Item) ||
			!reflect.DeepEqual(payload.Train, n.Train) ||
			payload.Delayed != n.Delayed ||
			!reflect.DeepEqual(payload.HandedOver, n.HandedOver) {
			t.Error("trimmed payload changed fields other than anomalies and closed_anomalies")
		}
		if _, ok := object["handed_over"]; !ok {
			t.Errorf("reduced payload JSON has no handed_over: %s", raw)
		}
		if !reflect.DeepEqual(n, original) {
			t.Error("trimEventPayload mutated the input notification")
		}
	})

	t.Run("empty text drops anomalies and fits", func(t *testing.T) {
		n := trimTestNotification()
		n.Text = ""
		n.Anomalies = make([]int64, 0, 5000)
		for i := range 5000 {
			n.Anomalies = append(n.Anomalies, int64(200000+i))
		}
		n.ClosedAnomalies = make([]int64, 0, 5000)
		for i := range 5000 {
			n.ClosedAnomalies = append(n.ClosedAnomalies, int64(300000+i))
		}

		result, err := trimEventPayload(n)
		if err != nil {
			t.Fatalf("trimEventPayload: %v", err)
		}
		payload, ok := result.(notifyEventPayload)
		if !ok {
			t.Fatalf("result = %T, want notifyEventPayload", result)
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshaling trimmed payload: %v", err)
		}
		if len(raw) > eventPayloadLimit {
			t.Errorf("trimmed payload length = %d, want <= %d", len(raw), eventPayloadLimit)
		}
		if !payload.DetailsOmitted || payload.Text != "" {
			t.Errorf("DetailsOmitted = %v, Text = %q, want true and empty", payload.DetailsOmitted, payload.Text)
		}
		if payload.Anomalies != nil || payload.ClosedAnomalies != nil {
			t.Errorf("anomalies = %v/%v, want nil", payload.Anomalies, payload.ClosedAnomalies)
		}
		object := decodeJSONObject(t, raw)
		if _, ok := object["anomalies"]; ok {
			t.Error("payload JSON still has anomalies")
		}
		if _, ok := object["closed_anomalies"]; ok {
			t.Error("payload JSON still has closed_anomalies")
		}
	})

	t.Run("after removing anomalies still exceeds returns minimal", func(t *testing.T) {
		n := trimTestNotification()
		n.Text = "short text"
		n.Anomalies = make([]int64, 0, 2000)
		for i := range 2000 {
			n.Anomalies = append(n.Anomalies, int64(400000+i))
		}
		n.ClosedAnomalies = make([]int64, 0, 2000)
		for i := range 2000 {
			n.ClosedAnomalies = append(n.ClosedAnomalies, int64(500000+i))
		}
		n.Recipients = make([]string, 0, 4000)
		for range 4000 {
			n.Recipients = append(n.Recipients, strings.Repeat("r", 20))
		}
		original := n

		result, err := trimEventPayload(n)
		if err != nil {
			t.Fatalf("trimEventPayload: %v", err)
		}
		minimal, ok := result.(notifyEventMinimalPayload)
		if !ok {
			t.Fatalf("result = %T, want notifyEventMinimalPayload", result)
		}
		if !minimal.DetailsOmitted {
			t.Error("DetailsOmitted = false, want true")
		}
		if minimal.Number != n.Number || !minimal.At.Equal(n.At) || minimal.Event != n.Event {
			t.Errorf("minimal payload = %+v, want Number %d, At %v, Event %q",
				minimal, n.Number, n.At, n.Event)
		}
		raw, err := json.Marshal(minimal)
		if err != nil {
			t.Fatalf("marshaling minimal payload: %v", err)
		}
		if len(raw) > eventPayloadLimit {
			t.Errorf("minimal payload length = %d, want <= %d", len(raw), eventPayloadLimit)
		}
		object := decodeJSONObject(t, raw)
		if len(object) != 4 {
			t.Errorf("minimal payload has %d keys, want 4: %s", len(object), raw)
		}
		keys := make([]string, 0, len(object))
		for key := range object {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, []string{"at", "details_omitted", "event", "number"}) {
			t.Errorf("minimal payload keys = %v, want [at details_omitted event number]", keys)
		}
		if object["details_omitted"] != true {
			t.Errorf("details_omitted = %v, want true", object["details_omitted"])
		}
		if !reflect.DeepEqual(n, original) {
			t.Error("trimEventPayload mutated the input notification")
		}
	})

	t.Run("minimal preserves at and event", func(t *testing.T) {
		at := time.Date(2025, 1, 2, 3, 4, 5, 678901234, time.FixedZone("UTC+9", 9*60*60))
		n := notifyNotification{
			Number: 99,
			At:     at,
			Event:  "train",
			Text:   "",
			Item: &notifyItem{
				ID:     1,
				Kind:   "issue",
				Title:  strings.Repeat("t", 20000),
				Status: "open",
			},
			Recipients: []string{"engineer-1"},
		}
		result, err := trimEventPayload(n)
		if err != nil {
			t.Fatalf("trimEventPayload: %v", err)
		}
		minimal, ok := result.(notifyEventMinimalPayload)
		if !ok {
			t.Fatalf("result = %T, want notifyEventMinimalPayload", result)
		}
		if minimal.Number != 99 || minimal.At != at || minimal.Event != "train" || !minimal.DetailsOmitted {
			t.Errorf("minimal payload = %+v, want number 99, at %v, event train, details_omitted true", minimal, at)
		}
	})
}
