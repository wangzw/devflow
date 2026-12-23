package external

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

// TestCIRoundForCommit checks how workflow runs of one commit combine into a CI round.
func TestCIRoundForCommit(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(minute int) time.Time {
		return base.Add(time.Duration(minute) * time.Minute)
	}
	urlOf := func(id int64) string {
		return fmt.Sprintf("https://example.test/runs/%d", id)
	}
	runOf := func(id int64, status, conclusion string, created, started, updated time.Time, jobs ...ciJob) ciRun {
		return ciRun{
			ID:         id,
			Name:       fmt.Sprintf("wf-%d", id),
			Commit:     "commit-a",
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
	roundOf := func(run int64, attempt int, created, started, finished time.Time, result string, failed []string, url string) ciRound {
		return ciRound{
			CIRound: CIRound{
				Commit:     "commit-a",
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

	rerunInProgress := runOf(2, "in_progress", "", at(0), at(5), at(6))
	rerunInProgress.Attempt = 2
	rerunFailed := runOf(2, "completed", "failure", at(0), at(5), at(8),
		ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(8)})
	rerunFailed.Attempt = 2

	fallbackWorkflow := runOf(1, "completed", "failure", at(0), at(0), at(3),
		ciJob{Name: "docs", Status: "completed", Conclusion: "success", CompletedAt: at(2)})
	fallbackWorkflow.Name = "build"
	startupFailure := runOf(2, "completed", "startup_failure", at(0), at(1), at(4))
	namedByPath := runOf(3, "completed", "startup_failure", at(0), at(1), at(4))
	namedByPath.Name = ""
	namedByPath.Path = ".github/workflows/deploy.yml"
	namedByRun := runOf(4, "completed", "startup_failure", at(0), at(1), at(4))
	namedByRun.Name = ""
	namedByRun.Path = ""
	timedOutRun := runOf(5, "completed", "timed_out", at(0), at(1), at(6),
		ciJob{Name: "acceptance", Status: "completed", Conclusion: "timed_out", CompletedAt: at(6)})
	lowerIDFailsLater := runOf(1, "completed", "failure", at(0), at(0), at(10),
		ciJob{Name: "build", Status: "completed", Conclusion: "failure", CompletedAt: at(10)})
	higherIDFailsEarlier := runOf(2, "completed", "failure", at(0), at(0), at(5),
		ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(5)})
	rerunOnlyWaiting := runOf(10, "waiting", "", at(0), at(1), at(2),
		ciJob{Name: "approve", Status: "waiting"})
	rerunOnlyWaiting.Attempt = 2

	cases := []struct {
		name string
		runs []ciRun
		want []ciRound
		ok   bool
	}{
		{
			name: "no runs",
		},
		{
			name: "all ended passed",
			runs: []ciRun{
				runOf(1, "completed", "success", at(0), at(1), at(5)),
				runOf(2, "completed", "skipped", at(0), at(2), at(6)),
				runOf(3, "completed", "neutral", at(0), at(3), at(4)),
			},
			want: []ciRound{
				roundOf(1, 1, at(0), at(1), at(6), "passed", nil, urlOf(1)),
			},
			ok: true,
		},
		{
			name: "all ended failed",
			runs: []ciRun{
				runOf(1, "completed", "failure", at(0), at(1), at(5),
					ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(5)},
					ciJob{Name: "lint", Status: "completed", Conclusion: "timed_out", CompletedAt: at(4)},
					ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(5)},
					ciJob{Name: "docs", Status: "completed", Conclusion: "cancelled", CompletedAt: at(2)},
				),
				runOf(2, "completed", "success", at(0), at(2), at(7)),
			},
			want: []ciRound{
				roundOf(1, 1, at(0), at(1), at(7), "failed", []string{"lint", "test"}, urlOf(1)),
			},
			ok: true,
		},
		{
			name: "all ended none when cancelled",
			runs: []ciRun{
				runOf(1, "completed", "cancelled", at(0), at(1), at(5)),
			},
			want: []ciRound{
				roundOf(1, 1, at(0), at(1), at(5), "none", nil, urlOf(1)),
			},
			ok: true,
		},
		{
			name: "all ended none when cancelled alongside success",
			runs: []ciRun{
				runOf(1, "completed", "cancelled", at(0), at(1), at(5)),
				runOf(2, "completed", "success", at(0), at(2), at(6)),
			},
			want: []ciRound{
				roundOf(1, 1, at(0), at(1), at(6), "none", nil, urlOf(1)),
			},
			ok: true,
		},
		{
			name: "only skipped is none",
			runs: []ciRun{
				runOf(1, "completed", "skipped", at(0), at(1), at(5)),
			},
			want: []ciRound{
				roundOf(1, 1, at(0), at(1), at(5), "none", nil, urlOf(1)),
			},
			ok: true,
		},
		{
			name: "one failure while others in progress",
			runs: []ciRun{
				runOf(1, "completed", "failure", at(0), at(1), at(3),
					ciJob{Name: "unit", Status: "completed", Conclusion: "failure", CompletedAt: at(3)},
				),
				runOf(2, "in_progress", "", at(0), at(2), at(4)),
			},
			want: []ciRound{
				roundOf(1, 1, at(0), at(1), time.Time{}, "failed", []string{"unit"}, urlOf(1)),
			},
			ok: true,
		},
		{
			name: "failed check with another workflow waiting for deployment approval",
			runs: []ciRun{
				runOf(1, "completed", "failure", at(0), at(1), at(5),
					ciJob{Name: "unit", Status: "completed", Conclusion: "failure", CompletedAt: at(5)},
				),
				runOf(2, "waiting", "", at(0), at(2), at(6),
					ciJob{Name: "approve", Status: "waiting"},
				),
			},
			want: []ciRound{
				roundOf(1, 1, at(0), at(1), at(5), "failed", []string{"unit"}, urlOf(1)),
			},
			ok: true,
		},
		{
			name: "waiting run remaining jobs all succeed",
			runs: []ciRun{
				runOf(10, "waiting", "", at(0), at(1), at(2),
					ciJob{Name: "build", Status: "completed", Conclusion: "success", CompletedAt: at(4)},
					ciJob{Name: "test", Status: "completed", Conclusion: "skipped", CompletedAt: at(3)},
					ciJob{Name: "approve", Status: "waiting"},
				),
			},
			want: []ciRound{
				roundOf(10, 1, at(0), at(1), at(4), "passed", nil, urlOf(10)),
			},
			ok: true,
		},
		{
			name: "waiting run remaining jobs have failure",
			runs: []ciRun{
				runOf(10, "waiting", "", at(0), at(1), at(2),
					ciJob{Name: "build", Status: "completed", Conclusion: "success", CompletedAt: at(4)},
					ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(3)},
					ciJob{Name: "approve", Status: "waiting"},
				),
			},
			want: []ciRound{
				roundOf(10, 1, at(0), at(1), at(4), "failed", []string{"test"}, urlOf(10)),
			},
			ok: true,
		},
		{
			name: "waiting run remaining jobs in progress",
			runs: []ciRun{
				runOf(10, "waiting", "", at(0), at(1), at(2),
					ciJob{Name: "build", Status: "completed", Conclusion: "success", CompletedAt: at(3)},
					ciJob{Name: "test", Status: "in_progress"},
					ciJob{Name: "approve", Status: "waiting"},
				),
			},
			want: []ciRound{
				roundOf(10, 1, at(0), at(1), time.Time{}, "", nil, urlOf(10)),
			},
			ok: true,
		},
		{
			name: "waiting run without remaining jobs on attempt one is omitted",
			runs: []ciRun{
				runOf(1, "waiting", "", at(0), at(1), at(2),
					ciJob{Name: "approve", Status: "waiting"},
				),
			},
		},
		{
			name: "rerun in progress resets round",
			runs: []ciRun{
				runOf(1, "completed", "success", at(0), at(1), at(2)),
				rerunInProgress,
			},
			want: []ciRound{
				roundOf(1, 2, at(0), at(5), time.Time{}, "", nil, urlOf(1)),
			},
			ok: true,
		},
		{
			name: "rerun failed uses highest attempt start",
			runs: []ciRun{
				runOf(1, "completed", "success", at(0), at(1), at(2)),
				rerunFailed,
			},
			want: []ciRound{
				roundOf(1, 2, at(0), at(5), at(8), "failed", []string{"test"}, urlOf(2)),
			},
			ok: true,
		},
		{
			name: "failed round uses earliest failed run URL",
			runs: []ciRun{
				runOf(1, "completed", "success", at(0), at(0), at(1)),
				runOf(2, "completed", "failure", at(5), at(5), at(6),
					ciJob{Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: at(6)},
				),
			},
			want: []ciRound{
				roundOf(1, 1, at(0), at(0), at(6), "failed", []string{"test"}, urlOf(2)),
			},
			ok: true,
		},
		{
			name: "failed runs without failed jobs use workflow names",
			runs: []ciRun{
				fallbackWorkflow,
				startupFailure,
			},
			want: []ciRound{
				roundOf(1, 1, at(0), at(0), at(4), "failed", []string{"build", "wf-2"}, urlOf(1)),
			},
			ok: true,
		},
		{
			name: "timed out run fails and names timed out job",
			runs: []ciRun{timedOutRun},
			want: []ciRound{
				roundOf(5, 1, at(0), at(1), at(6), "failed", []string{"acceptance"}, urlOf(5)),
			},
			ok: true,
		},
		{
			name: "failed run without name uses workflow path or run id",
			runs: []ciRun{namedByPath, namedByRun},
			want: []ciRound{
				roundOf(3, 1, at(0), at(1), at(4), "failed", []string{"deploy.yml", "run 4"}, urlOf(3)),
			},
			ok: true,
		},
		{
			name: "failed run chosen by earliest end not run id",
			runs: []ciRun{lowerIDFailsLater, higherIDFailsEarlier},
			want: []ciRound{
				roundOf(1, 1, at(0), at(0), at(10), "failed", []string{"build", "test"}, urlOf(2)),
			},
			ok: true,
		},
		{
			name: "rerun waiting only has no conclusion",
			runs: []ciRun{rerunOnlyWaiting},
			want: []ciRound{
				roundOf(10, 2, at(0), at(1), at(2), "none", nil, urlOf(10)),
			},
			ok: true,
		},
		{
			name: "unknown status is in progress",
			runs: []ciRun{
				runOf(1, "mystery", "failure", at(0), at(1), at(2)),
			},
			want: []ciRound{
				roundOf(1, 1, at(0), at(1), time.Time{}, "", nil, urlOf(1)),
			},
			ok: true,
		},
		{
			name: "unknown conclusion is none",
			runs: []ciRun{
				runOf(2, "completed", "mystery", at(0), at(1), at(2)),
			},
			want: []ciRound{
				roundOf(2, 1, at(0), at(1), at(2), "none", nil, urlOf(2)),
			},
			ok: true,
		},
		{
			name: "round uses earliest run ID and start time",
			runs: []ciRun{
				runOf(300, "in_progress", "", at(0), at(3), at(4)),
				runOf(200, "in_progress", "", at(0), at(2), at(4)),
			},
			want: []ciRound{
				roundOf(200, 1, at(0), at(2), time.Time{}, "", nil, urlOf(200)),
			},
			ok: true,
		},
		{
			name: "waiting run with no remaining jobs is excluded from run ordering",
			runs: []ciRun{
				runOf(10, "waiting", "", at(0), at(0), at(1),
					ciJob{Name: "approve", Status: "waiting"},
				),
				runOf(50, "in_progress", "", at(0), at(5), at(6)),
			},
			want: []ciRound{
				roundOf(50, 1, at(0), at(5), time.Time{}, "", nil, urlOf(50)),
			},
			ok: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := ciRoundForCommit("commit-a", tc.runs)
			if ok != tc.ok {
				t.Fatalf("ciRoundForCommit ok = %v, want %v", ok, tc.ok)
			}
			if !ok {
				return
			}
			if len(tc.want) != 1 {
				t.Fatalf("want = %+v, want exactly one round", tc.want)
			}
			if !reflect.DeepEqual(got, tc.want[0]) {
				t.Errorf("ciRoundForCommit =\n%+v\nwant\n%+v", got, tc.want[0])
			}
		})
	}
}
