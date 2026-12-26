package host

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// TestDashboardStatsCIFromMergeTrain checks that the Stats CI duration of a
// project comes from the first check attempt of its merge segments.
func TestDashboardStatsCIFromMergeTrain(t *testing.T) {
	f := newObserveIntegrationFixture(t, observeIntegrationTrainReportTargets)
	f.start()
	f.registerProject(observeIntegrationAlpha)
	repo := observeIntegrationReportRepoKey(t, f.dataDir, observeIntegrationAlpha)
	observeIntegrationSeedReportTarget(t, f.dataDir, repo, "main")

	ended := startTestFixedTime.Add(-2 * time.Hour)
	segment := observeIntegrationInsertReportSegment(t, f.dataDir, observeIntegrationReportSegmentSeed{
		Repo: repo, Target: "main", Branch: "train/main/stats-ci", Kind: "segment",
		Base: "base-ci", Head: "head-ci", Tag: "ci-landed", RequestedBy: "tester",
		State: "landed", AcceptedAt: ended.Add(-6 * time.Minute), Ended: ended,
	})
	first := ended.Add(-300 * time.Second)
	observeIntegrationInsertReportRun(t, f.dataDir, repo, segment, 9001, "passed", first, ended.Add(-100*time.Second))
	observeIntegrationInsertReportRun(t, f.dataDir, repo, segment, 9002, "passed", first.Add(50*time.Second), ended)
	observeIntegrationExec(t, f.dataDir, `INSERT INTO train_runs
		(repo, segment_id, github_run_id, run_attempt, verdict, started, ended)
		VALUES (?, ?, ?, 2, ?, ?, ?)`,
		repo, segment, 9001, "passed", ended.Add(10*time.Minute).UTC(), ended.Add(20*time.Minute).UTC())

	res := f.request(http.MethodGet, "/api/v1/dashboard", nil, nil)
	if res.status != http.StatusOK {
		t.Fatalf("GET /api/v1/dashboard status = %d, body %s", res.status, res.body)
	}
	var view struct {
		Stats []struct {
			Project string `json:"project"`
			CI      struct {
				MedianSeconds *int64 `json:"median_seconds"`
				Count         int    `json:"count"`
				Trend         []struct {
					Date  string `json:"date"`
					Count int    `json:"count"`
				} `json:"trend"`
			} `json:"ci"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(res.body, &view); err != nil {
		t.Fatalf("decode dashboard %s: %v", res.body, err)
	}
	for _, s := range view.Stats {
		if s.Project != observeIntegrationAlpha {
			continue
		}
		ci := s.CI
		if ci.Count != 1 {
			t.Errorf("ci.count = %d, want 1", ci.Count)
		}
		if ci.MedianSeconds == nil || *ci.MedianSeconds != 300 {
			t.Errorf("ci.median_seconds = %v, want 300", ci.MedianSeconds)
		}
		wantDay := ended.In(time.Local).Format("2006-01-02")
		if len(ci.Trend) != 1 || ci.Trend[0].Date != wantDay || ci.Trend[0].Count != 1 {
			t.Errorf("ci.trend = %+v, want one point on %s", ci.Trend, wantDay)
		}
		return
	}
	t.Fatalf("no stats entry for %s in %s", observeIntegrationAlpha, res.body)
}
