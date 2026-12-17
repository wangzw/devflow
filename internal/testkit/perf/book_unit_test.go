package perf

import (
	"encoding/json"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

func TestChunkByEncodedSizeItemLimit(t *testing.T) {
	items := make([]string, 513)
	for i := range items {
		items[i] = "x"
	}
	chunks, err := chunkByEncodedSize(items, 10, requestBodyLimit, maxBatchItems, func(v string) ([]byte, error) {
		return json.Marshal(v)
	})
	if err != nil {
		t.Fatalf("chunkByEncodedSize: %v", err)
	}
	if len(chunks) != 2 || len(chunks[0]) != 512 || len(chunks[1]) != 1 {
		t.Fatalf("chunk sizes = %v, want [512 1]", chunkLengths(chunks))
	}
	if flat := flattenChunks(chunks); !reflect.DeepEqual(flat, items) {
		t.Fatalf("chunked items changed order or content")
	}
}

func TestChunkByEncodedSizeByteBudget(t *testing.T) {
	const itemLen = 600 * 1024
	items := []string{strings.Repeat("x", itemLen), strings.Repeat("y", itemLen)}
	const base = 10
	chunks, err := chunkByEncodedSize(items, base, batchBodyLimit, maxBatchItems, func(v string) ([]byte, error) {
		return json.Marshal(v)
	})
	if err != nil {
		t.Fatalf("chunkByEncodedSize: %v", err)
	}
	if len(chunks) != 2 {
		t.Fatalf("chunk count = %d, want one item per chunk under the byte budget", len(chunks))
	}
	for i, chunk := range chunks {
		if len(chunk) != 1 {
			t.Fatalf("chunk %d has %d items, want 1", i, len(chunk))
		}
		size := base
		for j, item := range chunk {
			encoded, err := json.Marshal(item)
			if err != nil {
				t.Fatalf("encoding item: %v", err)
			}
			if j > 0 {
				size++
			}
			size += len(encoded)
		}
		if size > batchBodyLimit {
			t.Fatalf("chunk %d encodes to %d bytes, over the %d byte budget", i, size, batchBodyLimit)
		}
	}
	if flat := flattenChunks(chunks); !reflect.DeepEqual(flat, items) {
		t.Fatalf("chunked items changed order or content")
	}
}

func TestChunkByEncodedSizeRejectsOversizedItem(t *testing.T) {
	encode := func(v string) ([]byte, error) {
		return json.Marshal(v)
	}
	for _, tc := range []struct {
		name  string
		items []string
	}{
		{name: "single", items: []string{"abcdefghijklmnop"}},
		{name: "later", items: []string{"a", "abcdefghijklmnop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := chunkByEncodedSize(tc.items, 10, 20, 512, encode)
			if err == nil {
				t.Fatal("chunkByEncodedSize accepted an oversized item")
			}
			if !strings.Contains(err.Error(), "single item") || !strings.Contains(err.Error(), "budget") {
				t.Fatalf("error = %q, want a single item over the budget", err)
			}
		})
	}
}

func TestBuildSizeValidation(t *testing.T) {
	for _, tc := range []struct {
		name Size
		want []string
	}{
		{name: Size{Projects: 2, Items: 40, Events: 40}, want: []string{"Size.Events", "at least 100"}},
		{name: Size{Projects: 5, Items: 25, Events: 200}, want: []string{"project 1", "at least 7 items"}},
		{name: Size{Projects: 2, Items: 40, Events: 150}, want: []string{"Size.Events", "at least 200"}},
	} {
		err := validateBuildSize(tc.name)
		if err == nil {
			t.Fatalf("validateBuildSize(%+v) succeeded", tc.name)
		}
		for _, want := range tc.want {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("validateBuildSize(%+v) error = %q, want %q", tc.name, err, want)
			}
		}
	}
	for _, valid := range []Size{
		{Projects: 2, Items: 40, Events: 200},
		Full,
	} {
		if err := validateBuildSize(valid); err != nil {
			t.Fatalf("validateBuildSize(%+v) = %v, want valid", valid, err)
		}
	}
}

func TestPlanShape(t *testing.T) {
	plan, err := newBookPlan(Full, rand.New(rand.NewSource(buildSeed)))
	if err != nil {
		t.Fatalf("newBookPlan(Full): %v", err)
	}
	if len(plan.allTasks) != 401 || len(plan.allUnits) != 2400 || len(plan.allWork) != 7199 {
		t.Fatalf("Full plan items = task %d, unit %d, work-item %d; want 401, 2400, 7199",
			len(plan.allTasks), len(plan.allUnits), len(plan.allWork))
	}
	if len(plan.endedTasks) != 371 {
		t.Fatalf("Full plan ended tasks = %d, want 371", len(plan.endedTasks))
	}
	if plan.deleteCount != 950 {
		t.Fatalf("Full plan delete count = %d, want 950", plan.deleteCount)
	}
	if plan.sessionCount != 10 || plan.toggleCount != 18 {
		t.Fatalf("Full plan sessions = %d, toggles = %d; want 10, 18", plan.sessionCount, plan.toggleCount)
	}
	if len(plan.openUnits) != 180 {
		t.Fatalf("Full plan open units = %d, want 180", len(plan.openUnits))
	}
}

func chunkLengths[T any](chunks [][]T) []int {
	out := make([]int, len(chunks))
	for i, chunk := range chunks {
		out[i] = len(chunk)
	}
	return out
}

func flattenChunks[T any](chunks [][]T) []T {
	var out []T
	for _, chunk := range chunks {
		out = append(out, chunk...)
	}
	return out
}
