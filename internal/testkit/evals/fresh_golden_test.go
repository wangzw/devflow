package evals

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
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
