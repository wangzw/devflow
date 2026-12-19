//go:build perf

package perf

import "testing"

func seedFullReplayStats(t *testing.T, book *Book) *replayStatsSeedResult {
	t.Helper()
	return seedReplayStats(t, book, fullReplayStatsSeedConfig)
}
