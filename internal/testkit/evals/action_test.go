package evals

import (
	"testing"
	"time"
)

// TestJudgeBefore checks the ordering rule for overlapping, adjacent and
// simultaneously issued actions.
func TestJudgeBefore(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	t.Run("overlap", func(t *testing.T) {
		a := Action{Start: base, End: base.Add(5 * time.Second)}
		b := Action{Start: base.Add(2 * time.Second), End: base.Add(4 * time.Second)}
		if Before(a, b) {
			t.Error("overlapping actions reported ordered a before b")
		}
		if Before(b, a) {
			t.Error("overlapping actions reported ordered b before a")
		}
	})

	t.Run("adjacent", func(t *testing.T) {
		a := Action{Start: base, End: base.Add(3 * time.Second)}
		b := Action{Start: base.Add(3 * time.Second), End: base.Add(5 * time.Second)}
		if !Before(a, b) {
			t.Error("adjacent actions not reported a before b")
		}
		if Before(b, a) {
			t.Error("adjacent actions reported b before a")
		}
	})

	t.Run("simultaneous", func(t *testing.T) {
		a := Action{Start: base.Add(time.Second), End: base.Add(4 * time.Second)}
		b := Action{Start: base.Add(time.Second), End: base.Add(4 * time.Second)}
		if Before(a, b) || Before(b, a) {
			t.Error("simultaneously issued actions reported ordered")
		}
	})

	t.Run("without result", func(t *testing.T) {
		pending := Action{Start: base}
		later := Action{Start: base.Add(time.Second), End: base.Add(2 * time.Second)}
		if Before(pending, later) {
			t.Error("action without End reported before a later action")
		}
		if Before(pending, Action{Start: base.Add(-time.Second), End: base.Add(time.Second)}) {
			t.Error("action without End reported before an earlier action")
		}
	})
}
