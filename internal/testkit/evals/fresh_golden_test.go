package evals

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

// TestNormalizeGoldenRecordVariants checks that the golden record is a
// normalization fixed point and that timestamps spread over distinct wall
// seconds or packed into one wall second normalize to it.
func TestNormalizeGoldenRecordVariants(t *testing.T) {
	t.Parallel()
	path := filepath.Join("scenarios", "testdata", "records", "stacked-segment.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden record: %v", err)
	}
	var golden Record
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatalf("decoding golden record: %v", err)
	}
	if got := normalizeRecord(golden, NormalizeInfo{}); !sameNormalizedJSON(got, golden) {
		t.Fatal("golden record is not a fixed point of normalization")
	}
	base := time.Date(2026, 5, 6, 7, 0, 0, 0, time.UTC)
	original := string(data)
	seen := map[string]time.Time{}
	for _, match := range embeddedTimeRE.FindAllString(original, -1) {
		parsed, ok := parseTimeString(match)
		if !ok {
			t.Fatalf("parsing golden timestamp %q", match)
		}
		if parsed.IsZero() {
			continue
		}
		seen[parsed.Format(time.RFC3339Nano)] = parsed
	}
	if len(seen) < 2 {
		t.Fatalf("golden record has %d distinct timestamps, want at least 2", len(seen))
	}
	times := make([]time.Time, 0, len(seen))
	for _, at := range seen {
		times = append(times, at)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	variants := []struct {
		name   string
		offset time.Duration
	}{
		{name: "distinct wall seconds", offset: time.Second},
		{name: "packed into one wall second", offset: time.Millisecond},
	}
	for _, variant := range variants {
		t.Run(variant.name, func(t *testing.T) {
			mapped := make(map[string]string, len(times))
			for i, at := range times {
				mapped[at.Format(time.RFC3339Nano)] = base.Add(time.Duration(i) * variant.offset).Format(time.RFC3339Nano)
			}
			changed := 0
			raw := embeddedTimeRE.ReplaceAllStringFunc(original, func(match string) string {
				parsed, ok := parseTimeString(match)
				if !ok {
					return match
				}
				if replacement, found := mapped[parsed.Format(time.RFC3339Nano)]; found {
					if replacement != match {
						changed++
					}
					return replacement
				}
				return match
			})
			if changed == 0 || raw == original {
				t.Fatalf("%s variant replaced %d timestamps, want at least one changed", variant.name, changed)
			}
			var rec Record
			if err := json.Unmarshal([]byte(raw), &rec); err != nil {
				t.Fatalf("decoding %s variant: %v", variant.name, err)
			}
			if got := normalizeRecord(rec, NormalizeInfo{}); !sameNormalizedJSON(got, golden) {
				firstJSON, _ := json.Marshal(got)
				goldenJSON, _ := json.Marshal(golden)
				t.Fatalf("%s variant differs from golden\nnormalized: %s\ngolden:     %s", variant.name, firstJSON, goldenJSON)
			}
		})
	}
}

func sameNormalizedJSON(a, b Record) bool {
	first, err := json.Marshal(a)
	if err != nil {
		return false
	}
	second, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(first, second)
}

// TestGoldenErrorDocumentsUseDevflowContract checks that failed actions whose
// results are problem documents use final apperr codes and only the
// urn:devflow: prefix.
func TestGoldenErrorDocumentsUseDevflowContract(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join("scenarios", "testdata", "records", "*.json"))
	if err != nil {
		t.Fatalf("globbing golden records: %v", err)
	}
	if len(paths) == 0 {
		t.Fatal("no golden records found")
	}
	checked := 0
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading golden record %s: %v", path, err)
		}
		var rec Record
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatalf("decoding golden record %s: %v", path, err)
		}
		for _, action := range rec.Actions {
			if len(action.Result) == 0 {
				continue
			}
			body := []byte(action.Result)
			var text string
			if json.Unmarshal(action.Result, &text) == nil {
				body = []byte(text)
			}
			doc, ok := apperr.DecodeDocument(body)
			if !ok || doc.Type == "" || doc.Status == 0 {
				continue
			}
			checked++
			code, known := apperr.FromType(doc.Type)
			if !known {
				t.Errorf("%s action %d problem type %q is not a final devflow code", path, action.Seq, doc.Type)
				continue
			}
			if want := apperr.Status(code); doc.Status != want {
				t.Errorf("%s action %d problem %q status = %d, want %d", path, action.Seq, code, doc.Status, want)
			}
			if count := strings.Count(string(body), "urn:"); count != 1 {
				t.Errorf("%s action %d problem body has %d urn: occurrences, want only the devflow type: %s", path, action.Seq, count, body)
			}
		}
	}
	if checked == 0 {
		t.Fatal("golden records contain no problem documents")
	}
}

// decodeGoldenTrainResult strictly decodes a train tool result object. It
// reports parse errors with the action sequence instead of skipping them.
func decodeGoldenTrainResult(seq int, tool string, raw json.RawMessage) (map[string]any, error) {
	context := fmt.Sprintf("action %d %s result", seq, tool)
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%s: empty result", context)
	}
	body := trimmed
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, fmt.Errorf("%s: invalid JSON: %w", context, err)
		}
		body = bytes.TrimSpace([]byte(text))
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, fmt.Errorf("%s: invalid JSON: %w", context, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("%s: invalid JSON: trailing data after result", context)
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: got %T, want JSON object", context, value)
	}
	return obj, nil
}

func goldenField(obj map[string]any, field, context string) (any, error) {
	value, ok := obj[field]
	if !ok {
		return nil, fmt.Errorf("%s.%s is missing", context, field)
	}
	return value, nil
}

func goldenStringValue(value any, field, context string) error {
	if _, ok := value.(string); !ok {
		return fmt.Errorf("%s.%s = %T, want string", context, field, value)
	}
	return nil
}

func goldenStringField(obj map[string]any, field, context string) (string, error) {
	value, err := goldenField(obj, field, context)
	if err != nil {
		return "", err
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("%s.%s = %T, want string", context, field, value)
	}
	return text, nil
}

func goldenNullableStringField(obj map[string]any, field, context string) error {
	value, err := goldenField(obj, field, context)
	if err != nil {
		return err
	}
	if value == nil {
		return nil
	}
	if _, ok := value.(string); !ok {
		return fmt.Errorf("%s.%s = %T, want string or null", context, field, value)
	}
	return nil
}

func goldenBoolField(obj map[string]any, field, context string) (bool, error) {
	value, err := goldenField(obj, field, context)
	if err != nil {
		return false, err
	}
	flag, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("%s.%s = %T, want bool", context, field, value)
	}
	return flag, nil
}

func goldenIntValue(value any, field, context string, min int64) error {
	number, ok := value.(json.Number)
	if !ok {
		return fmt.Errorf("%s.%s = %T, want integer", context, field, value)
	}
	n, err := number.Int64()
	if err != nil {
		return fmt.Errorf("%s.%s = %s, want integer", context, field, number)
	}
	if n < min {
		return fmt.Errorf("%s.%s = %d, want integer >= %d", context, field, n, min)
	}
	return nil
}

func goldenIntField(obj map[string]any, field, context string, min int64) (int64, error) {
	value, err := goldenField(obj, field, context)
	if err != nil {
		return 0, err
	}
	number, ok := value.(json.Number)
	if !ok {
		return 0, fmt.Errorf("%s.%s = %T, want integer", context, field, value)
	}
	n, err := number.Int64()
	if err != nil {
		return 0, fmt.Errorf("%s.%s = %s, want integer", context, field, number)
	}
	if n < min {
		return 0, fmt.Errorf("%s.%s = %d, want integer >= %d", context, field, n, min)
	}
	return n, nil
}

func goldenNullableIntField(obj map[string]any, field, context string, min int64) error {
	value, err := goldenField(obj, field, context)
	if err != nil {
		return err
	}
	if value == nil {
		return nil
	}
	if _, ok := value.(json.Number); !ok {
		return fmt.Errorf("%s.%s = %T, want integer or null", context, field, value)
	}
	return goldenIntValue(value, field, context, min)
}

func goldenOptionalIntField(obj map[string]any, field, context string, min int64) error {
	value, ok := obj[field]
	if !ok {
		return nil
	}
	if _, ok := value.(json.Number); !ok {
		return fmt.Errorf("%s.%s = %T, want integer", context, field, value)
	}
	return goldenIntValue(value, field, context, min)
}

func goldenOptionalNullableIntField(obj map[string]any, field, context string, min int64) error {
	value, ok := obj[field]
	if !ok || value == nil {
		return nil
	}
	if _, ok := value.(json.Number); !ok {
		return fmt.Errorf("%s.%s = %T, want integer or null", context, field, value)
	}
	return goldenIntValue(value, field, context, min)
}

func goldenArrayField(obj map[string]any, field, context string) ([]any, error) {
	value, err := goldenField(obj, field, context)
	if err != nil {
		return nil, err
	}
	items, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%s.%s = %T, want array", context, field, value)
	}
	return items, nil
}

func goldenTimeValue(value any, field, context string) error {
	text, ok := value.(string)
	if !ok {
		return fmt.Errorf("%s.%s = %T, want RFC3339 time string", context, field, value)
	}
	parsed, ok := parseTimeString(text)
	if !ok {
		return fmt.Errorf("%s.%s = %q, want RFC3339 time", context, field, text)
	}
	if parsed.IsZero() {
		return fmt.Errorf("%s.%s = %q, want nonzero time", context, field, text)
	}
	return nil
}

func goldenTimeField(obj map[string]any, field, context string) error {
	value, err := goldenField(obj, field, context)
	if err != nil {
		return err
	}
	return goldenTimeValue(value, field, context)
}

func goldenOptionalTimeField(obj map[string]any, field, context string) error {
	value, ok := obj[field]
	if !ok {
		return nil
	}
	return goldenTimeValue(value, field, context)
}

func validateGoldenFailureChecks(checks []any, context string) error {
	for i, raw := range checks {
		checkContext := fmt.Sprintf("%s[%d]", context, i)
		check, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s = %T, want object", checkContext, raw)
		}
		if _, err := goldenStringField(check, "check", checkContext); err != nil {
			return err
		}
		if _, err := goldenIntField(check, "app_id", checkContext, 0); err != nil {
			return err
		}
		source, err := goldenStringField(check, "source", checkContext)
		if err != nil {
			return err
		}
		if source != "check_run" && source != "commit_status" {
			return fmt.Errorf("%s.source = %q, want check_run or commit_status", checkContext, source)
		}
		if err = goldenNullableIntField(check, "run_id", checkContext, 0); err != nil {
			return err
		}
		for _, field := range []string{"job", "conclusion", "state", "log_url", "target_url"} {
			if err = goldenNullableStringField(check, field, checkContext); err != nil {
				return err
			}
		}
		tests, err := goldenArrayField(check, "tests", checkContext)
		if err != nil {
			return err
		}
		for i, rawTest := range tests {
			if err := goldenStringValue(rawTest, fmt.Sprintf("tests[%d]", i), checkContext); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateGoldenFailureEvidence(value any, context string) error {
	if value == nil {
		return nil
	}
	failure, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s = %T, want object or null", context, value)
	}
	if _, err := goldenIntField(failure, "attempts", context, 0); err != nil {
		return err
	}
	if _, err := goldenIntField(failure, "diff_file_count", context, 0); err != nil {
		return err
	}
	files, err := goldenArrayField(failure, "diff_files", context)
	if err != nil {
		return err
	}
	for i, rawFile := range files {
		if err = goldenStringValue(rawFile, fmt.Sprintf("diff_files[%d]", i), context); err != nil {
			return err
		}
	}
	checks, err := goldenArrayField(failure, "checks", context)
	if err != nil {
		return err
	}
	return validateGoldenFailureChecks(checks, context+".checks")
}

func validateGoldenBroken(value any, context string) error {
	if value == nil {
		return nil
	}
	broken, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s = %T, want object or null", context, value)
	}
	if err := goldenTimeField(broken, "since", context); err != nil {
		return err
	}
	failing, err := goldenArrayField(broken, "failing", context)
	if err != nil {
		return err
	}
	if err := validateGoldenFailureChecks(failing, context+".failing"); err != nil {
		return err
	}
	if _, err := goldenStringField(broken, "last_passed", context); err != nil {
		return err
	}
	return nil
}

func validateGoldenPaused(value any, context string) error {
	switch paused := value.(type) {
	case bool:
		if paused {
			return fmt.Errorf("%s = true, want false or pause object", context)
		}
		return nil
	case map[string]any:
		if err := goldenTimeField(paused, "since", context); err != nil {
			return err
		}
		if _, err := goldenStringField(paused, "reason", context); err != nil {
			return err
		}
		return nil
	default:
		return fmt.Errorf("%s = %T, want false or pause object", context, value)
	}
}

func validateGoldenResources(value any, context string) error {
	resources, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s = %T, want object", context, value)
	}
	if _, err := goldenField(resources, "hosted", context); err != nil {
		return err
	}
	for _, pool := range sortedRecordKeys(resources) {
		poolContext := context + "." + pool
		rawPool := resources[pool]
		poolResources, ok := rawPool.(map[string]any)
		if !ok {
			return fmt.Errorf("%s = %T, want object", poolContext, rawPool)
		}
		if _, err := goldenIntField(poolResources, "pending", poolContext, 0); err != nil {
			return err
		}
		if err := goldenNullableIntField(poolResources, "available", poolContext, 0); err != nil {
			return err
		}
		if pool == "hosted" {
			if _, err := goldenIntField(poolResources, "in_progress", poolContext, 0); err != nil {
				return err
			}
			if err := goldenNullableIntField(poolResources, "max_concurrent_jobs", poolContext, 0); err != nil {
				return err
			}
			continue
		}
		for _, field := range []string{"online", "busy", "in_progress"} {
			if err := goldenOptionalIntField(poolResources, field, poolContext, 0); err != nil {
				return err
			}
		}
		if err := goldenOptionalNullableIntField(poolResources, "max_concurrent_jobs", poolContext, 0); err != nil {
			return err
		}
	}
	return nil
}

func validateGoldenSegmentState(state, context string) error {
	switch state {
	case "accepted", "checking", "passed", "failed", "landed", "voided":
		return nil
	default:
		return fmt.Errorf("%s.state = %q, want accepted/checking/passed/failed/landed/voided", context, state)
	}
}

func validateGoldenSegmentKind(kind, context string) error {
	switch kind {
	case "segment", "urgent":
		return nil
	default:
		return fmt.Errorf("%s.kind = %q, want segment or urgent", context, kind)
	}
}

func validateGoldenBlockedBy(blockedBy, context string) error {
	switch blockedBy {
	case "failure_pending", "branch_protected", "breakage", "paused", "resources",
		"predecessor_not_landed", "waiting_for_check", "none":
		return nil
	default:
		return fmt.Errorf("%s.blocked_by = %q, want failure_pending/branch_protected/breakage/paused/resources/predecessor_not_landed/waiting_for_check/none", context, blockedBy)
	}
}

func validateTrainStatusSegment(segment map[string]any, context string) error {
	if _, err := goldenIntField(segment, "segment_id", context, 1); err != nil {
		return err
	}
	kind, err := goldenStringField(segment, "kind", context)
	if err != nil {
		return err
	}
	if err = validateGoldenSegmentKind(kind, context); err != nil {
		return err
	}
	for _, field := range []string{"branch", "base", "head", "tag", "requested_by"} {
		if _, fieldErr := goldenStringField(segment, field, context); fieldErr != nil {
			return fieldErr
		}
	}
	blockedBy, err := goldenStringField(segment, "blocked_by", context)
	if err != nil {
		return err
	}
	if err = validateGoldenBlockedBy(blockedBy, context); err != nil {
		return err
	}
	state, err := goldenStringField(segment, "state", context)
	if err != nil {
		return err
	}
	if err = validateGoldenSegmentState(state, context); err != nil {
		return err
	}
	if err = goldenNullableIntField(segment, "check_pr", context, 0); err != nil {
		return err
	}
	if err = goldenTimeField(segment, "accepted_at", context); err != nil {
		return err
	}
	if err = goldenNullableStringField(segment, "blocked_detail", context); err != nil {
		return err
	}
	failure, err := goldenField(segment, "failure", context)
	if err != nil {
		return err
	}
	return validateGoldenFailureEvidence(failure, context+".failure")
}

func validateTrainStatusGolden(seq int, raw json.RawMessage) error {
	context := fmt.Sprintf("action %d train.status result", seq)
	obj, err := decodeGoldenTrainResult(seq, "train.status", raw)
	if err != nil {
		return err
	}
	for _, field := range []string{"target", "target_head", "next_base"} {
		if _, err = goldenStringField(obj, field, context); err != nil {
			return err
		}
	}
	if err = goldenTimeField(obj, "observed_at", context); err != nil {
		return err
	}
	paused, err := goldenField(obj, "paused", context)
	if err != nil {
		return err
	}
	if err = validateGoldenPaused(paused, context+".paused"); err != nil {
		return err
	}
	broken, err := goldenField(obj, "broken", context)
	if err != nil {
		return err
	}
	if err = validateGoldenBroken(broken, context+".broken"); err != nil {
		return err
	}
	resources, err := goldenField(obj, "resources", context)
	if err != nil {
		return err
	}
	if err = validateGoldenResources(resources, context+".resources"); err != nil {
		return err
	}
	segments, err := goldenArrayField(obj, "segments", context)
	if err != nil {
		return err
	}
	for i, rawSegment := range segments {
		segContext := fmt.Sprintf("%s.segments[%d]", context, i)
		segment, ok := rawSegment.(map[string]any)
		if !ok {
			return fmt.Errorf("%s = %T, want object", segContext, rawSegment)
		}
		if err := validateTrainStatusSegment(segment, segContext); err != nil {
			return err
		}
	}
	return nil
}

func validateGoldenVoided(value any, context string) error {
	voided, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s = %T, want object", context, value)
	}
	reason, err := goldenStringField(voided, "reason", context)
	if err != nil {
		return err
	}
	switch reason {
	case "", "cancelled", "superseded", "timeout", "target_changed", "urgent_insert",
		"branch_changed", "target_missing":
	default:
		return fmt.Errorf("%s.reason = %q, want empty or cancelled/superseded/timeout/target_changed/urgent_insert/branch_changed/target_missing", context, reason)
	}
	if _, err := goldenStringField(voided, "reason_detail", context); err != nil {
		return err
	}
	return goldenTimeField(voided, "at", context)
}

func validateTrainSegmentGolden(seq int, raw json.RawMessage) error {
	context := fmt.Sprintf("action %d train.segment result", seq)
	obj, err := decodeGoldenTrainResult(seq, "train.segment", raw)
	if err != nil {
		return err
	}
	if _, err = goldenIntField(obj, "segment_id", context, 1); err != nil {
		return err
	}
	for _, field := range []string{"target", "branch", "base", "head", "tag"} {
		if _, err = goldenStringField(obj, field, context); err != nil {
			return err
		}
	}
	state, err := goldenStringField(obj, "state", context)
	if err != nil {
		return err
	}
	if err = validateGoldenSegmentState(state, context); err != nil {
		return err
	}
	if _, acceptedErr := goldenBoolField(obj, "accepted_failure", context); acceptedErr != nil {
		return acceptedErr
	}
	if _, failedErr := goldenBoolField(obj, "failed", context); failedErr != nil {
		return failedErr
	}
	if state == "landed" {
		if landedErr := goldenTimeField(obj, "landed_at", context); landedErr != nil {
			return landedErr
		}
	} else if landedErr := goldenOptionalTimeField(obj, "landed_at", context); landedErr != nil {
		return landedErr
	}
	if state == "voided" {
		value, voidErr := goldenField(obj, "voided", context)
		if voidErr != nil {
			return voidErr
		}
		if value == nil {
			return fmt.Errorf("%s.voided = null, want object for voided segment", context)
		}
		if voidErr = validateGoldenVoided(value, context+".voided"); voidErr != nil {
			return voidErr
		}
	} else if value, ok := obj["voided"]; ok && value != nil {
		if voidErr := validateGoldenVoided(value, context+".voided"); voidErr != nil {
			return voidErr
		}
	}
	if failure, ok := obj["failure"]; ok {
		if failureErr := validateGoldenFailureEvidence(failure, context+".failure"); failureErr != nil {
			return failureErr
		}
	}
	return nil
}

type goldenTrainRecord struct {
	path string
	rec  Record
}

func loadGoldenTrainRecords(t *testing.T) []goldenTrainRecord {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("scenarios", "testdata", "records", "*.json"))
	if err != nil {
		t.Fatalf("globbing golden records: %v", err)
	}
	if len(paths) == 0 {
		t.Fatal("no golden records found")
	}
	records := make([]goldenTrainRecord, 0, len(paths))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading golden record %s: %v", path, err)
		}
		var rec Record
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatalf("decoding golden record %s: %v", path, err)
		}
		records = append(records, goldenTrainRecord{path: path, rec: rec})
	}
	return records
}

func scanGoldenTrainRecords(records []goldenTrainRecord, tool string, validate func(int, json.RawMessage) error) (int, []string) {
	checked := 0
	var errs []string
	for _, file := range records {
		for _, action := range file.rec.Actions {
			if action.Kind != KindTrain || action.Name != tool || !action.OK {
				continue
			}
			checked++
			if err := validate(action.Seq, action.Result); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", file.path, err))
			}
		}
	}
	return checked, errs
}

func validateGoldenTrainActions(t *testing.T, tool string, validate func(int, json.RawMessage) error) int {
	t.Helper()
	checked, errs := scanGoldenTrainRecords(loadGoldenTrainRecords(t), tool, validate)
	for _, errText := range errs {
		t.Error(errText)
	}
	return checked
}

// TestGoldenTrainStatusNormalized checks every golden train.status snapshot
// against the service contract without requiring transient equality such as
// observed_at == accepted_at or empty blocked details.
func TestGoldenTrainStatusNormalized(t *testing.T) {
	t.Parallel()
	if checked := validateGoldenTrainActions(t, "train.status", validateTrainStatusGolden); checked == 0 {
		t.Fatal("golden records contain no train.status actions")
	}
}

// TestGoldenTrainSegmentNormalized validates every recorded train.segment
// response. Current goldens may not contain train.segment actions yet; later
// scenario units add them and are scanned here. The scanner and validator are
// exercised independently by TestGoldenTrainSegmentScannerValidatesRecords and
// TestTrainGoldenValidationRejectsMalformed.
func TestGoldenTrainSegmentNormalized(t *testing.T) {
	t.Parallel()
	checked := validateGoldenTrainActions(t, "train.segment", validateTrainSegmentGolden)
	if checked == 0 {
		t.Log("golden records currently contain no train.segment actions; scenario units adding them are scanned here")
	}
}

// TestGoldenTrainSegmentScannerValidatesRecords checks the golden scan path
// against synthetic records so train.segment validation is exercised before
// scenario units add train.segment goldens.
func TestGoldenTrainSegmentScannerValidatesRecords(t *testing.T) {
	t.Parallel()
	valid := validTrainSegmentGoldenMap()
	invalid := validTrainSegmentGoldenMap()
	invalid["state"] = "bogus"
	records := []goldenTrainRecord{
		{path: "synthetic-valid.json", rec: Record{Actions: []Action{
			{Seq: 3, Kind: KindTrain, Name: "train.segment", OK: true, Result: mustGoldenRaw(valid)},
		}}},
		{path: "synthetic-invalid.json", rec: Record{Actions: []Action{
			{Seq: 7, Kind: KindTrain, Name: "train.segment", OK: true, Result: mustGoldenRaw(invalid)},
		}}},
	}
	checked, errs := scanGoldenTrainRecords(records, "train.segment", validateTrainSegmentGolden)
	if checked != 2 {
		t.Fatalf("scanned train.segment actions = %d, want 2", checked)
	}
	if len(errs) != 1 {
		t.Fatalf("scan errors = %v, want one invalid record error", errs)
	}
	if !strings.Contains(errs[0], "synthetic-invalid.json") || !strings.Contains(errs[0], "action 7") || !strings.Contains(errs[0], "state") {
		t.Fatalf("scan error %q lacks file, action or field context", errs[0])
	}
}

func validTrainStatusGoldenMap() map[string]any {
	return map[string]any{
		"target":      "main",
		"target_head": "target-head",
		"next_base":   "next-base",
		"observed_at": "2020-01-01T00:00:01Z",
		"paused":      false,
		"broken":      nil,
		"cursor":      json.Number("7"),
		"resources": map[string]any{"hosted": map[string]any{
			"available":           nil,
			"max_concurrent_jobs": json.Number("8"),
			"pending":             json.Number("2"),
			"in_progress":         json.Number("1"),
		}},
		"segments": []any{map[string]any{
			"segment_id":     json.Number("1"),
			"kind":           "segment",
			"branch":         "train/main/one",
			"base":           "base-ref",
			"head":           "head-ref",
			"state":          "checking",
			"tag":            "#1",
			"requested_by":   "engineer-1",
			"accepted_at":    "2020-01-01T00:00:02Z",
			"blocked_by":     "waiting_for_check",
			"blocked_detail": "required checks pending",
			"check_pr":       nil,
			"failure":        nil,
		}},
	}
}

func validTrainSegmentGoldenMap() map[string]any {
	return map[string]any{
		"segment_id":       json.Number("1"),
		"target":           "main",
		"branch":           "train/main/one",
		"base":             "base-ref",
		"head":             "head-ref",
		"tag":              "#1",
		"state":            "landed",
		"accepted_failure": false,
		"failed":           false,
		"landed_at":        "2020-01-01T00:00:03Z",
	}
}

func mustGoldenRaw(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

// TestTrainGoldenValidationRejectsMalformed keeps one representative case per
// failure class for train.status and train.segment plus malformed JSON.
func TestTrainGoldenValidationRejectsMalformed(t *testing.T) {
	t.Parallel()
	if err := validateTrainStatusGolden(7, mustGoldenRaw(validTrainStatusGoldenMap())); err != nil {
		t.Fatalf("valid train.status rejected: %v", err)
	}
	if err := validateTrainSegmentGolden(7, mustGoldenRaw(validTrainSegmentGoldenMap())); err != nil {
		t.Fatalf("valid train.segment rejected: %v", err)
	}
	voided := validTrainSegmentGoldenMap()
	voided["state"] = "voided"
	delete(voided, "landed_at")
	voided["voided"] = map[string]any{
		"reason":        "cancelled",
		"reason_detail": "cancelled by requester",
		"at":            "2020-01-01T00:00:04Z",
	}
	if err := validateTrainSegmentGolden(7, mustGoldenRaw(voided)); err != nil {
		t.Fatalf("valid voided train.segment rejected: %v", err)
	}
	voidedEmptyReason := validTrainSegmentGoldenMap()
	voidedEmptyReason["state"] = "voided"
	delete(voidedEmptyReason, "landed_at")
	voidedEmptyReason["voided"] = map[string]any{
		"reason":        "",
		"reason_detail": "",
		"at":            "2020-01-01T00:00:04Z",
	}
	if err := validateTrainSegmentGolden(7, mustGoldenRaw(voidedEmptyReason)); err != nil {
		t.Fatalf("valid upgraded voided train.segment with empty reason rejected: %v", err)
	}
	withNullFailure := validTrainSegmentGoldenMap()
	withNullFailure["failure"] = nil
	if err := validateTrainSegmentGolden(7, mustGoldenRaw(withNullFailure)); err != nil {
		t.Fatalf("valid train.segment with null failure rejected: %v", err)
	}
	withFailure := validTrainSegmentGoldenMap()
	withFailure["failure"] = map[string]any{
		"attempts":        json.Number("2"),
		"diff_file_count": json.Number("1"),
		"diff_files":      []any{"main.go"},
		"checks": []any{map[string]any{
			"check":      "ci",
			"app_id":     json.Number("1"),
			"source":     "check_run",
			"run_id":     json.Number("9"),
			"job":        "unit",
			"conclusion": "failure",
			"state":      "completed",
			"log_url":    nil,
			"target_url": nil,
			"tests":      []any{},
		}},
	}
	if err := validateTrainSegmentGolden(7, mustGoldenRaw(withFailure)); err != nil {
		t.Fatalf("valid train.segment with failure evidence rejected: %v", err)
	}
	for _, kind := range []string{"segment", "urgent"} {
		value := validTrainStatusGoldenMap()
		value["segments"].([]any)[0].(map[string]any)["kind"] = kind
		if err := validateTrainStatusGolden(7, mustGoldenRaw(value)); err != nil {
			t.Fatalf("valid train.status kind %q rejected: %v", kind, err)
		}
	}
	for _, blockedBy := range []string{
		"failure_pending", "branch_protected", "breakage", "paused", "resources",
		"predecessor_not_landed", "waiting_for_check", "none",
	} {
		value := validTrainStatusGoldenMap()
		value["segments"].([]any)[0].(map[string]any)["blocked_by"] = blockedBy
		if err := validateTrainStatusGolden(7, mustGoldenRaw(value)); err != nil {
			t.Fatalf("valid train.status blocked_by %q rejected: %v", blockedBy, err)
		}
	}
	statusCases := []struct {
		name   string
		field  string
		mutate func(map[string]any)
	}{
		{name: "missing required", field: "target_head", mutate: func(m map[string]any) {
			delete(m, "target_head")
		}},
		{name: "wrong type", field: "resources.hosted.pending", mutate: func(m map[string]any) {
			m["resources"].(map[string]any)["hosted"].(map[string]any)["pending"] = "2"
		}},
		{name: "invalid state", field: "state", mutate: func(m map[string]any) {
			m["segments"].([]any)[0].(map[string]any)["state"] = "bogus"
		}},
		{name: "invalid kind", field: "kind", mutate: func(m map[string]any) {
			m["segments"].([]any)[0].(map[string]any)["kind"] = "batch"
		}},
		{name: "invalid blocked_by", field: "blocked_by", mutate: func(m map[string]any) {
			m["segments"].([]any)[0].(map[string]any)["blocked_by"] = "blocked"
		}},
		{name: "bad timestamp", field: "observed_at", mutate: func(m map[string]any) {
			m["observed_at"] = "not-a-time"
		}},
		{name: "zero timestamp", field: "accepted_at", mutate: func(m map[string]any) {
			m["segments"].([]any)[0].(map[string]any)["accepted_at"] = "0001-01-01T00:00:00Z"
		}},
		{name: "nullable field wrong type", field: "failure", mutate: func(m map[string]any) {
			m["segments"].([]any)[0].(map[string]any)["failure"] = "failed"
		}},
	}
	for _, tc := range statusCases {
		t.Run("status "+tc.name, func(t *testing.T) {
			value := validTrainStatusGoldenMap()
			tc.mutate(value)
			err := validateTrainStatusGolden(7, mustGoldenRaw(value))
			if err == nil {
				t.Fatal("malformed train.status accepted")
			}
			if !strings.Contains(err.Error(), "action 7") || !strings.Contains(err.Error(), tc.field) {
				t.Errorf("train.status error %q lacks action or field %q", err, tc.field)
			}
		})
	}
	for _, raw := range []string{`{"target":`, `[]`, `{"target":"main"} {"extra":true}`} {
		err := validateTrainStatusGolden(7, json.RawMessage(raw))
		if err == nil {
			t.Fatalf("malformed train.status JSON %s accepted", raw)
		}
		if !strings.Contains(err.Error(), "action 7") {
			t.Errorf("malformed train.status error %q lacks action sequence", err)
		}
	}
	segmentCases := []struct {
		name   string
		field  string
		mutate func(map[string]any)
	}{
		{name: "missing required", field: "branch", mutate: func(m map[string]any) {
			delete(m, "branch")
		}},
		{name: "wrong type", field: "accepted_failure", mutate: func(m map[string]any) {
			m["accepted_failure"] = "false"
		}},
		{name: "invalid state", field: "state", mutate: func(m map[string]any) {
			m["state"] = "paused"
		}},
		{name: "landed missing landed_at", field: "landed_at", mutate: func(m map[string]any) {
			delete(m, "landed_at")
		}},
		{name: "zero timestamp", field: "landed_at", mutate: func(m map[string]any) {
			m["landed_at"] = "0001-01-01T00:00:00Z"
		}},
		{name: "bad timestamp", field: "landed_at", mutate: func(m map[string]any) {
			m["landed_at"] = "never"
		}},
		{name: "voided missing object", field: "voided", mutate: func(m map[string]any) {
			m["state"] = "voided"
			delete(m, "landed_at")
		}},
		{name: "voided null", field: "voided", mutate: func(m map[string]any) {
			m["state"] = "voided"
			delete(m, "landed_at")
			m["voided"] = nil
		}},
		{name: "voided wrong type", field: "voided", mutate: func(m map[string]any) {
			m["state"] = "voided"
			delete(m, "landed_at")
			m["voided"] = "timeout"
		}},
		{name: "voided missing reason", field: "reason", mutate: func(m map[string]any) {
			m["state"] = "voided"
			delete(m, "landed_at")
			m["voided"] = map[string]any{"reason_detail": "detail", "at": "2020-01-01T00:00:04Z"}
		}},
		{name: "voided invalid reason", field: "reason", mutate: func(m map[string]any) {
			m["state"] = "voided"
			delete(m, "landed_at")
			m["voided"] = map[string]any{"reason": "bogus", "reason_detail": "detail", "at": "2020-01-01T00:00:04Z"}
		}},
		{name: "failure wrong type", field: "failure", mutate: func(m map[string]any) {
			m["failure"] = "bad"
		}},
		{name: "failure malformed object", field: "failure", mutate: func(m map[string]any) {
			m["failure"] = map[string]any{"diff_file_count": json.Number("1"), "diff_files": []any{}, "checks": []any{}}
		}},
		{name: "voided unknown non-empty reason", field: "reason", mutate: func(m map[string]any) {
			m["state"] = "voided"
			delete(m, "landed_at")
			m["voided"] = map[string]any{"reason": "unknown", "reason_detail": "detail", "at": "2020-01-01T00:00:04Z"}
		}},
	}
	for _, tc := range segmentCases {
		t.Run("segment "+tc.name, func(t *testing.T) {
			value := validTrainSegmentGoldenMap()
			tc.mutate(value)
			err := validateTrainSegmentGolden(7, mustGoldenRaw(value))
			if err == nil {
				t.Fatal("malformed train.segment accepted")
			}
			if !strings.Contains(err.Error(), "action 7") || !strings.Contains(err.Error(), tc.field) {
				t.Errorf("train.segment error %q lacks action or field %q", err, tc.field)
			}
		})
	}
	for _, raw := range []string{`{"segment_id":`, `42`, `{"segment_id":1} {"extra":true}`} {
		err := validateTrainSegmentGolden(7, json.RawMessage(raw))
		if err == nil {
			t.Fatalf("malformed train.segment JSON %s accepted", raw)
		}
		if !strings.Contains(err.Error(), "action 7") {
			t.Errorf("malformed train.segment error %q lacks action sequence", err)
		}
	}
}

// TestNormalizePreservesTrainContractFields checks that normalization does not
// erase, zero or synthesize blocked details, hosted resource counts,
// observation times, acceptance times or landing times. The existing record
// time mapping still applies to timestamps: values already matching their
// canonical positions stay byte-identical, while unaligned timestamps map to
// canonical times in sorted order without collapsing distinct values.
func TestNormalizePreservesTrainContractFields(t *testing.T) {
	t.Parallel()
	rawStatus := mustGoldenRaw(validTrainStatusGoldenMap())
	rawSegment := mustGoldenRaw(validTrainSegmentGoldenMap())
	if err := validateTrainStatusGolden(0, rawStatus); err != nil {
		t.Fatalf("status fixture rejected: %v", err)
	}
	if err := validateTrainSegmentGolden(1, rawSegment); err != nil {
		t.Fatalf("segment fixture rejected: %v", err)
	}
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	rec := Record{Actions: []Action{
		{Seq: 0, Start: base, End: base.Add(4 * time.Second), Kind: KindTrain, Name: "train.status", Args: json.RawMessage(`{"target":"main"}`), Result: rawStatus, OK: true},
		{Seq: 1, Start: base, End: base.Add(4 * time.Second), Kind: KindTrain, Name: "train.segment", Args: json.RawMessage(`{"id":1}`), Result: rawSegment, OK: true},
	}}
	normalized := normalizeRecord(rec, NormalizeInfo{})
	if !bytes.Equal(normalized.Actions[0].Result, rawStatus) {
		t.Errorf("train.status changed:\ngot:  %s\nwant: %s", normalized.Actions[0].Result, rawStatus)
	}
	if !bytes.Equal(normalized.Actions[1].Result, rawSegment) {
		t.Errorf("train.segment changed:\ngot:  %s\nwant: %s", normalized.Actions[1].Result, rawSegment)
	}
	status, ok := decodeRawResultObject(normalized.Actions[0].Result)
	if !ok {
		t.Fatalf("decoding normalized train.status: %s", normalized.Actions[0].Result)
	}
	hosted := status["resources"].(map[string]any)["hosted"].(map[string]any)
	if pending, _ := jsonIntValue(hosted["pending"]); pending != 2 {
		t.Errorf("hosted pending = %v, want 2", hosted["pending"])
	}
	if inProgress, _ := jsonIntValue(hosted["in_progress"]); inProgress != 1 {
		t.Errorf("hosted in_progress = %v, want 1", hosted["in_progress"])
	}
	if observed := jsonStringValue(status["observed_at"]); observed != "2020-01-01T00:00:01Z" {
		t.Errorf("observed_at = %q, want preserved", observed)
	}
	segment := status["segments"].([]any)[0].(map[string]any)
	if detail := jsonStringValue(segment["blocked_detail"]); detail != "required checks pending" {
		t.Errorf("blocked_detail = %q, want preserved", detail)
	}
	if accepted := jsonStringValue(segment["accepted_at"]); accepted != "2020-01-01T00:00:02Z" {
		t.Errorf("accepted_at = %q, want preserved", accepted)
	}
	segmentResult, ok := decodeRawResultObject(normalized.Actions[1].Result)
	if !ok {
		t.Fatalf("decoding normalized train.segment: %s", normalized.Actions[1].Result)
	}
	if landed := jsonStringValue(segmentResult["landed_at"]); landed != "2020-01-01T00:00:03Z" {
		t.Errorf("landed_at = %q, want preserved", landed)
	}

	unalignedBase := time.Date(2031, 7, 8, 9, 10, 11, 0, time.UTC)
	statusMap := validTrainStatusGoldenMap()
	statusMap["observed_at"] = "2031-07-08T09:10:16Z"
	statusMap["segments"].([]any)[0].(map[string]any)["accepted_at"] = "2031-07-08T09:10:13Z"
	segmentMap := validTrainSegmentGoldenMap()
	segmentMap["landed_at"] = "2031-07-08T09:10:21Z"
	unalignedRec := Record{Actions: []Action{
		{Seq: 0, Start: unalignedBase, End: unalignedBase.Add(20 * time.Second), Kind: KindTrain, Name: "train.status", Args: json.RawMessage(`{"target":"main"}`), Result: mustGoldenRaw(statusMap), OK: true},
		{Seq: 1, Start: unalignedBase, End: unalignedBase.Add(20 * time.Second), Kind: KindTrain, Name: "train.segment", Args: json.RawMessage(`{"id":1}`), Result: mustGoldenRaw(segmentMap), OK: true},
	}}
	unaligned := normalizeRecord(unalignedRec, NormalizeInfo{})
	if !sameNormalizedJSON(unaligned, normalizeRecord(unaligned, NormalizeInfo{})) {
		t.Fatal("unaligned train contract record is not a normalization fixed point")
	}
	unalignedStatus, ok := decodeRawResultObject(unaligned.Actions[0].Result)
	if !ok {
		t.Fatalf("decoding normalized unaligned train.status: %s", unaligned.Actions[0].Result)
	}
	if observed := jsonStringValue(unalignedStatus["observed_at"]); observed != "2020-01-01T00:00:02Z" {
		t.Errorf("unaligned observed_at = %q, want canonical mapped time", observed)
	}
	unalignedHosted := unalignedStatus["resources"].(map[string]any)["hosted"].(map[string]any)
	if pending, _ := jsonIntValue(unalignedHosted["pending"]); pending != 2 {
		t.Errorf("unaligned hosted pending = %v, want 2", unalignedHosted["pending"])
	}
	unalignedSegmentInStatus := unalignedStatus["segments"].([]any)[0].(map[string]any)
	if detail := jsonStringValue(unalignedSegmentInStatus["blocked_detail"]); detail != "required checks pending" {
		t.Errorf("unaligned blocked_detail = %q, want preserved", detail)
	}
	if accepted := jsonStringValue(unalignedSegmentInStatus["accepted_at"]); accepted != "2020-01-01T00:00:01Z" {
		t.Errorf("unaligned accepted_at = %q, want canonical mapped time", accepted)
	}
	unalignedSegment, ok := decodeRawResultObject(unaligned.Actions[1].Result)
	if !ok {
		t.Fatalf("decoding normalized unaligned train.segment: %s", unaligned.Actions[1].Result)
	}
	if landed := jsonStringValue(unalignedSegment["landed_at"]); landed != "2020-01-01T00:00:03Z" {
		t.Errorf("unaligned landed_at = %q, want canonical mapped time", landed)
	}
}
