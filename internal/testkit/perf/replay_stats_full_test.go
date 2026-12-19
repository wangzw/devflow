//go:build perf

package perf

import (
	"testing"
	"time"
)

func seedFullReplayStats(t *testing.T, book *Book) *replayStatsSeedResult {
	t.Helper()
	res := seedReplayStats(t, book, fullReplayStatsSeedConfig)
	assertReplayStatsSessionsVisible(t, book, res, res.WindowStart, res.WindowEnd, "seed window")
	assertReplayStatsSessionsVisible(t, book, res, res.Now.Add(-30*24*time.Hour), res.Now, "30d")
	assertReplayStatsSessionsVisible(t, book, res, res.Now.Add(-replayStatsReplayWindow), res.Now, "31d")
	return res
}
