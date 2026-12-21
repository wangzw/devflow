package evals

import (
	"bytes"
	"encoding/json"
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
