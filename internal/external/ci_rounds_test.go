package external

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

// TestCIRoundsOf checks how workflow runs combine into CI rounds and how rounds are ordered.
func TestCIRoundsOf(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(minute int) time.Time {
		return base.Add(time.Duration(minute) * time.Minute)
	}
	urlOf := func(id int64) string {
		return fmt.Sprintf("https://example.test/runs/%d", id)
	}
	runOf := func(id int64, commit, status, conclusion string, created, started, updated time.Time, jobs ...ciJob) ciRun {
		return ciRun{
			ID:         id,
			Name:       fmt.Sprintf("wf-%d", id),
			Commit:     commit,
			URL:        urlOf(id),
			Status:     status,
			Conclusion: conclusion,
			Attempt:    1,
			CreatedAt:  created,
			StartedAt:  started,
			UpdatedAt:  updated,
			Jobs:       jobs,
		}
	}
	roundOf := func(commit string, run int64, attempt int, created, started, finished time.Time, result string, failed []string, url string) ciRound {
		return ciRound{
			CIRound: CIRound{
				Commit:     commit,
				Attempt:    attempt,
				StartedAt:  started,
				FinishedAt: finished,
				Failed:     failed,
				URL:        url,
			},
			CreatedAt: created,
			Run:       run,
			Result:    result,
		}
	}

	oldRun := runOf(1, "commit-old", "completed", "success", at(0), at(0), at(1))
	newRuns := make([]ciRun, 0, 99)
	for id := int64(2); id <= 100; id++ {
		newRuns = append(newRuns, runOf(id, "commit-new", "completed", "success", at(1), at(1), at(2)))
	}
	runs100 := append([]ciRun{oldRun}, newRuns...)
	oldRound := roundOf("commit-old", 1, 1, at(0), at(0), at(1), "passed", nil, urlOf(1))
	newRound := roundOf("commit-new", 2, 1, at(1), at(1), at(2), "passed", nil, urlOf(2))

	rerunInProgress := runOf(2, "commit-a", "in_progress", "", at(0), at(5), at(6))
	rerunInProgress.Attempt = 2
	rerunFailed := runOf(2, "commit-a", "completed", "failure", at(0), at(5), at(8),
		ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(8)})
	rerunFailed.Attempt = 2

	fallbackWorkflow := runOf(1, "commit-a", "completed", "failure", at(0), at(0), at(3),
		ciJob{Name: "docs", Status: "completed", Conclusion: "success", CompletedAt: at(2)})
	fallbackWorkflow.Name = "build"
	startupFailure := runOf(2, "commit-a", "completed", "startup_failure", at(0), at(1), at(4))
	namedByPath := runOf(3, "commit-a", "completed", "startup_failure", at(0), at(1), at(4))
	namedByPath.Name = ""
	namedByPath.Path = ".github/workflows/deploy.yml"
	namedByRun := runOf(4, "commit-a", "completed", "startup_failure", at(0), at(1), at(4))
	namedByRun.Name = ""
	namedByRun.Path = ""
	timedOutRun := runOf(5, "commit-a", "completed", "timed_out", at(0), at(1), at(6),
		ciJob{Name: "acceptance", Status: "completed", Conclusion: "timed_out", CompletedAt: at(6)})
	lowerIDFailsLater := runOf(1, "commit-a", "completed", "failure", at(0), at(0), at(10),
		ciJob{Name: "build", Status: "completed", Conclusion: "failure", CompletedAt: at(10)})
	higherIDFailsEarlier := runOf(2, "commit-a", "completed", "failure", at(0), at(0), at(5),
		ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(5)})
	rerunOnlyWaiting := runOf(10, "commit-a", "waiting", "", at(0), at(1), at(2),
		ciJob{Name: "approve", Status: "waiting"})
	rerunOnlyWaiting.Attempt = 2

	cases := []struct {
		name      string
		runs      []ciRun
		truncated bool
		want      []ciRound
	}{
		{
			name: "no runs",
			want: []ciRound{},
		},
		{
			name: "all ended passed",
			runs: []ciRun{
				runOf(1, "commit-a", "completed", "success", at(0), at(1), at(5)),
				runOf(2, "commit-a", "completed", "skipped", at(0), at(2), at(6)),
				runOf(3, "commit-a", "completed", "neutral", at(0), at(3), at(4)),
			},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(1), at(6), "passed", nil, urlOf(1)),
			},
		},
		{
			name: "all ended failed",
			runs: []ciRun{
				runOf(1, "commit-a", "completed", "failure", at(0), at(1), at(5),
					ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(5)},
					ciJob{Name: "lint", Status: "completed", Conclusion: "timed_out", CompletedAt: at(4)},
					ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(5)},
					ciJob{Name: "docs", Status: "completed", Conclusion: "cancelled", CompletedAt: at(2)},
				),
				runOf(2, "commit-a", "completed", "success", at(0), at(2), at(7)),
			},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(1), at(7), "failed", []string{"lint", "test"}, urlOf(1)),
			},
		},
		{
			name: "all ended none when cancelled",
			runs: []ciRun{
				runOf(1, "commit-a", "completed", "cancelled", at(0), at(1), at(5)),
			},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(1), at(5), "none", nil, urlOf(1)),
			},
		},
		{
			name: "all ended none when cancelled alongside success",
			runs: []ciRun{
				runOf(1, "commit-a", "completed", "cancelled", at(0), at(1), at(5)),
				runOf(2, "commit-a", "completed", "success", at(0), at(2), at(6)),
			},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(1), at(6), "none", nil, urlOf(1)),
			},
		},
		{
			name: "only skipped is none",
			runs: []ciRun{
				runOf(1, "commit-a", "completed", "skipped", at(0), at(1), at(5)),
			},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(1), at(5), "none", nil, urlOf(1)),
			},
		},
		{
			name: "one failure while others in progress",
			runs: []ciRun{
				runOf(1, "commit-a", "completed", "failure", at(0), at(1), at(3),
					ciJob{Name: "unit", Status: "completed", Conclusion: "failure", CompletedAt: at(3)},
				),
				runOf(2, "commit-a", "in_progress", "", at(0), at(2), at(4)),
			},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(1), time.Time{}, "failed", []string{"unit"}, urlOf(1)),
			},
		},
		{
			name: "failed check with another workflow waiting for deployment approval",
			runs: []ciRun{
				runOf(1, "commit-a", "completed", "failure", at(0), at(1), at(5),
					ciJob{Name: "unit", Status: "completed", Conclusion: "failure", CompletedAt: at(5)},
				),
				runOf(2, "commit-a", "waiting", "", at(0), at(2), at(6),
					ciJob{Name: "approve", Status: "waiting"},
				),
			},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(1), at(5), "failed", []string{"unit"}, urlOf(1)),
			},
		},
		{
			name: "waiting run remaining jobs all succeed",
			runs: []ciRun{
				runOf(10, "commit-a", "waiting", "", at(0), at(1), at(2),
					ciJob{Name: "build", Status: "completed", Conclusion: "success", CompletedAt: at(4)},
					ciJob{Name: "test", Status: "completed", Conclusion: "skipped", CompletedAt: at(3)},
					ciJob{Name: "approve", Status: "waiting"},
				),
			},
			want: []ciRound{
				roundOf("commit-a", 10, 1, at(0), at(1), at(4), "passed", nil, urlOf(10)),
			},
		},
		{
			name: "waiting run remaining jobs have failure",
			runs: []ciRun{
				runOf(10, "commit-a", "waiting", "", at(0), at(1), at(2),
					ciJob{Name: "build", Status: "completed", Conclusion: "success", CompletedAt: at(4)},
					ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(3)},
					ciJob{Name: "approve", Status: "waiting"},
				),
			},
			want: []ciRound{
				roundOf("commit-a", 10, 1, at(0), at(1), at(4), "failed", []string{"test"}, urlOf(10)),
			},
		},
		{
			name: "waiting run remaining jobs in progress",
			runs: []ciRun{
				runOf(10, "commit-a", "waiting", "", at(0), at(1), at(2),
					ciJob{Name: "build", Status: "completed", Conclusion: "success", CompletedAt: at(3)},
					ciJob{Name: "test", Status: "in_progress"},
					ciJob{Name: "approve", Status: "waiting"},
				),
			},
			want: []ciRound{
				roundOf("commit-a", 10, 1, at(0), at(1), time.Time{}, "", nil, urlOf(10)),
			},
		},
		{
			name: "all runs only waiting produce no round",
			runs: []ciRun{
				runOf(1, "commit-a", "waiting", "", at(0), at(1), at(2),
					ciJob{Name: "approve", Status: "waiting"},
				),
				runOf(2, "commit-b", "waiting", "", at(0), at(1), at(2)),
			},
			want: []ciRound{},
		},
		{
			name: "rerun in progress resets round",
			runs: []ciRun{
				runOf(1, "commit-a", "completed", "success", at(0), at(1), at(2)),
				rerunInProgress,
			},
			want: []ciRound{
				roundOf("commit-a", 1, 2, at(0), at(5), time.Time{}, "", nil, urlOf(1)),
			},
		},
		{
			name: "rerun failed uses highest attempt start",
			runs: []ciRun{
				runOf(1, "commit-a", "completed", "success", at(0), at(1), at(2)),
				rerunFailed,
			},
			want: []ciRound{
				roundOf("commit-a", 1, 2, at(0), at(5), at(8), "failed", []string{"test"}, urlOf(2)),
			},
		},
		{
			name: "failed round uses earliest failed run URL",
			runs: []ciRun{
				runOf(1, "commit-a", "completed", "success", at(0), at(0), at(1)),
				runOf(2, "commit-a", "completed", "failure", at(5), at(5), at(6),
					ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(6)},
				),
			},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(0), at(6), "failed", []string{"test"}, urlOf(2)),
			},
		},
		{
			name: "failed runs without failed jobs use workflow names",
			runs: []ciRun{
				fallbackWorkflow,
				startupFailure,
			},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(0), at(4), "failed", []string{"build", "wf-2"}, urlOf(1)),
			},
		},
		{
			name: "timed out run fails and names timed out job",
			runs: []ciRun{timedOutRun},
			want: []ciRound{
				roundOf("commit-a", 5, 1, at(0), at(1), at(6), "failed", []string{"acceptance"}, urlOf(5)),
			},
		},
		{
			name: "failed run without name uses workflow path or run id",
			runs: []ciRun{namedByPath, namedByRun},
			want: []ciRound{
				roundOf("commit-a", 3, 1, at(0), at(1), at(4), "failed", []string{"deploy.yml", "run 4"}, urlOf(3)),
			},
		},
		{
			name: "failed run chosen by earliest end not run id",
			runs: []ciRun{lowerIDFailsLater, higherIDFailsEarlier},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(0), at(10), "failed", []string{"build", "test"}, urlOf(2)),
			},
		},
		{
			name: "rerun waiting only has no conclusion",
			runs: []ciRun{rerunOnlyWaiting},
			want: []ciRound{
				roundOf("commit-a", 10, 2, at(0), at(1), at(2), "none", nil, urlOf(10)),
			},
		},
		{
			name: "unknown status is in progress and unknown conclusion is none",
			runs: []ciRun{
				runOf(1, "commit-a", "mystery", "failure", at(0), at(1), at(2)),
				runOf(2, "commit-b", "completed", "mystery", at(0), at(1), at(2)),
			},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(1), time.Time{}, "", nil, urlOf(1)),
				roundOf("commit-b", 2, 1, at(0), at(1), at(2), "none", nil, urlOf(2)),
			},
		},
		{
			name: "orders rounds by creation time regardless of input order",
			runs: []ciRun{
				runOf(2, "commit-b", "in_progress", "", at(10), at(10), at(11)),
				runOf(1, "commit-a", "in_progress", "", at(0), at(0), at(1)),
			},
			want: []ciRound{
				roundOf("commit-a", 1, 1, at(0), at(0), time.Time{}, "", nil, urlOf(1)),
				roundOf("commit-b", 2, 1, at(10), at(10), time.Time{}, "", nil, urlOf(2)),
			},
		},
		{
			name: "ties creation time by smallest run ID",
			runs: []ciRun{
				runOf(300, "commit-b", "in_progress", "", at(0), at(3), at(4)),
				runOf(100, "commit-a", "in_progress", "", at(0), at(0), at(1)),
				runOf(200, "commit-b", "in_progress", "", at(0), at(2), at(4)),
			},
			want: []ciRound{
				roundOf("commit-a", 100, 1, at(0), at(0), time.Time{}, "", nil, urlOf(100)),
				roundOf("commit-b", 200, 1, at(0), at(2), time.Time{}, "", nil, urlOf(200)),
			},
		},
		{
			name: "ties creation time order by run not commit ID",
			runs: []ciRun{
				runOf(300, "commit-a", "in_progress", "", at(0), at(3), at(4)),
				runOf(100, "commit-z", "in_progress", "", at(0), at(0), at(1)),
				runOf(200, "commit-a", "in_progress", "", at(0), at(2), at(4)),
			},
			want: []ciRound{
				roundOf("commit-z", 100, 1, at(0), at(0), time.Time{}, "", nil, urlOf(100)),
				roundOf("commit-a", 200, 1, at(0), at(2), time.Time{}, "", nil, urlOf(200)),
			},
		},
		{
			name: "ties creation time smallest run ID excludes waiting run with no remaining jobs",
			runs: []ciRun{
				runOf(10, "commit-a", "waiting", "", at(0), at(0), at(1),
					ciJob{Name: "approve", Status: "waiting"},
				),
				runOf(50, "commit-a", "in_progress", "", at(0), at(5), at(6)),
				runOf(30, "commit-b", "in_progress", "", at(0), at(2), at(3)),
			},
			want: []ciRound{
				roundOf("commit-b", 30, 1, at(0), at(2), time.Time{}, "", nil, urlOf(30)),
				roundOf("commit-a", 50, 1, at(0), at(5), time.Time{}, "", nil, urlOf(50)),
			},
		},
		{
			name:      "100 runs complete true keeps earliest commit",
			runs:      runs100,
			truncated: false,
			want:      []ciRound{oldRound, newRound},
		},
		{
			name:      "100 runs complete false drops earliest commit",
			runs:      runs100,
			truncated: true,
			want:      []ciRound{newRound},
		},
		{
			name:      "fewer than 100 runs complete true keeps earliest commit",
			runs:      []ciRun{oldRun, newRuns[0]},
			truncated: false,
			want:      []ciRound{oldRound, newRound},
		},
		{
			name:      "fewer than 100 runs complete false drops earliest commit",
			runs:      []ciRun{oldRun, newRuns[0]},
			truncated: true,
			want:      []ciRound{newRound},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ciRoundsOf(tc.runs, !tc.truncated)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ciRoundsOf(complete=%v) =\n%+v\nwant\n%+v", !tc.truncated, got, tc.want)
			}
		})
	}
}
