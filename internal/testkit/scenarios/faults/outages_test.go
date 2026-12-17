package faults

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

type githubOutageFixture struct {
	h          *testkit.Harness
	owner1     *testkit.FakeSession
	owner2     *testkit.FakeSession
	taskID     string
	taskIssue  int
	existingID int64
	missed     int
}

func setupGithubOutageFixture(t *testing.T, h *testkit.Harness) *githubOutageFixture {
	t.Helper()
	repo := h.Repo(projectName)
	targetHead := repo.RemoteHeads()["main"]
	if targetHead == "" {
		t.Fatalf("sandbox target branch has no head")
	}
	now := h.Clock().Now().UTC()
	f := &githubOutageFixture{h: h, missed: 3}

	h.GitHub().SetRun(projectName, fakegithub.WorkflowRun{
		ID:        1,
		Name:      "CI",
		Branch:    "main",
		HeadSHA:   targetHead,
		Event:     "push",
		Status:    "in_progress",
		CreatedAt: now,
		StartedAt: now.Add(-25 * time.Minute),
		UpdatedAt: now,
		URL:       "https://github.com/acme/widget/actions/runs/1",
	})

	h.Register(projectName)
	h.Settle()
	f.owner1 = h.Session(projectName, ownerA)
	f.owner2 = h.Session(projectName, ownerB)
	f.taskID, f.taskIssue = scene.Task(t, h, projectName, f.owner1, "Task A")
	if _, issueB := scene.Task(t, h, projectName, f.owner2, "Task B"); issueB == 0 {
		t.Fatalf("second task has no issue")
	}
	f.owner1.Do(t, "ledger.record", map[string]any{
		"items": []string{f.taskID},
		"event": "completed",
	}, nil)
	h.Settle()
	h.Clock().Advance(5 * time.Second)
	h.Settle()
	anomalies := scene.Anomalies(t, f.owner1, projectName)
	if len(anomalies) != 1 || anomalies[0].Kind != "issue-left-open" {
		t.Fatalf("immediate check anomalies = %+v, want one issue-left-open", anomalies)
	}
	f.existingID = anomalies[0].ID
	return f
}

func (f *githubOutageFixture) startOutage(t *testing.T, setup func()) {
	t.Helper()
	now := f.h.Clock().Now().UTC()
	closed := issue(t, f.h, projectName, f.taskIssue)
	closed.State = "closed"
	closed.ClosedAt = now
	closed.UpdatedAt = now
	f.h.GitHub().SetIssue(projectName, closed)
	f.h.GitHub().SetIssue(projectName, fakegithub.Issue{
		Number:    f.missed,
		Title:     "Missed during outage",
		State:     "open",
		CreatedAt: now,
		UpdatedAt: now,
	})
	setup()
}

func advanceAndSettle(t *testing.T, h *testkit.Harness, d time.Duration) {
	t.Helper()
	h.Clock().Advance(d)
	h.Settle()
}

// TestGithubOutages covers REQ-operations-018, REQ-operations-020 and
// REQ-operations-021 for login failure, both rate-limit replies, a 5xx reply
// and a mid-pagination failure: an outage opens only after three failed
// rounds, names what could not be read and every item owner, freezes issue
// checks and timers, and clears on recovery while missed inconsistencies are
// raised after their grace period.
func TestGithubOutages(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, h *testkit.Harness)
	}{
		{
			name: "auth",
			setup: func(t *testing.T, h *testkit.Harness) {
				h.GitHub().Fail(fakegithub.Fault{Kind: "auth"})
			},
		},
		{
			name: "rate-limit-retry-after",
			setup: func(t *testing.T, h *testkit.Harness) {
				h.GitHub().Fail(fakegithub.Fault{Kind: "rate-limit", RetryAfter: 2 * time.Minute})
			},
		},
		{
			name: "rate-limit-no-hint",
			setup: func(t *testing.T, h *testkit.Harness) {
				h.GitHub().Fail(fakegithub.Fault{Kind: "rate-limit", NoHint: true})
			},
		},
		{
			name: "server-error",
			setup: func(t *testing.T, h *testkit.Harness) {
				h.GitHub().Fail(fakegithub.Fault{Kind: "server-error"})
			},
		},
		{
			name: "page-failure",
			setup: func(t *testing.T, h *testkit.Harness) {
				now := h.Clock().Now().UTC()
				for n := 5; n <= 104; n++ {
					h.GitHub().SetIssue(projectName, fakegithub.Issue{
						Number:    n,
						Title:     fmt.Sprintf("Closed filler %d", n),
						State:     "closed",
						CreatedAt: now,
						UpdatedAt: now,
						ClosedAt:  now,
					})
				}
				h.GitHub().Fail(fakegithub.Fault{Kind: "page-failure"})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := startHarness(t, fullConfig(time.Minute, 15*time.Minute, 5*time.Minute))
			f := setupGithubOutageFixture(t, h)
			list := func() []scene.Anomaly { return scene.Anomalies(t, f.owner1, projectName) }

			f.startOutage(t, func() { tc.setup(t, h) })
			advanceAndSettle(t, h, time.Minute)
			firstFailure := h.Clock().Now().UTC()
			if _, open := openOutage(outages(t, h, projectName), "github"); open {
				t.Fatalf("github outage opened after one failed round")
			}
			advanceAndSettle(t, h, time.Minute)
			if _, open := openOutage(outages(t, h, projectName), "github"); open {
				t.Fatalf("github outage opened after two failed rounds")
			}
			current := list()
			if got := anomaliesOfKind(current, "external-unreadable"); len(got) != 0 {
				t.Fatalf("external-unreadable present after two failed rounds: %+v", got)
			}
			if got := anomaliesOfKind(current, "issue-left-open"); len(got) != 1 || got[0].ID != f.existingID {
				t.Fatalf("existing issue anomaly before threshold = %+v, want %d", got, f.existingID)
			}
			advanceAndSettle(t, h, time.Minute)
			open, ok := openOutage(outages(t, h, projectName), "github")
			if !ok {
				t.Fatalf("github outage is not open after three failed rounds: %+v", outages(t, h, projectName))
			}
			if open.Detail == "" {
				t.Fatalf("open github outage has empty detail")
			}
			if !open.From.Equal(firstFailure) {
				t.Errorf("outage starts at %v, want first failed round %v", open.From, firstFailure)
			}

			advanceAndSettle(t, h, 12*time.Minute)
			current = list()
			unreadable := anomaliesOfKind(current, "external-unreadable")
			if len(unreadable) != 1 {
				t.Fatalf("external-unreadable = %+v, want one; anomalies %+v", unreadable, current)
			}
			if !strings.Contains(unreadable[0].Text, "GitHub") {
				t.Errorf("external-unreadable text = %q, want it to name GitHub", unreadable[0].Text)
			}
			if got := sortedNames(unreadable[0].Recipients); len(got) != 2 || got[0] != ownerA || got[1] != ownerB {
				t.Errorf("external-unreadable recipients = %v, want all item owners [%s %s]", got, ownerA, ownerB)
			}
			if got := anomaliesOfKind(current, "issue-left-open"); len(got) != 1 || got[0].ID != f.existingID {
				t.Fatalf("existing issue anomaly during outage = %+v, want %d kept", got, f.existingID)
			}
			if got := anomaliesOfKind(current, "issue-unrecorded"); len(got) != 0 {
				t.Fatalf("missed issue raised during outage: %+v", got)
			}
			if got := anomaliesOfKind(current, "overdue"); len(got) != 0 {
				t.Fatalf("overdue during outage = %+v, want none", got)
			}

			h.GitHub().Fail(fakegithub.Fault{})
			advanceAndSettle(t, h, 12*time.Minute)
			if _, open := openOutage(outages(t, h, projectName), "github"); open {
				t.Fatalf("github outage did not close after clearing the fault: %+v", outages(t, h, projectName))
			}
			advanceAndSettle(t, h, 3*time.Minute)
			current = list()
			for _, a := range current {
				if a.Kind == "external-unreadable" || a.Kind == "issue-left-open" {
					t.Fatalf("stale anomaly after recovery: %+v", a)
				}
			}
			if got := anomaliesOfKind(current, "overdue"); len(got) != 0 {
				t.Fatalf("overdue immediately after recovery = %+v, want none because the outage time is excluded", got)
			}
			if got := anomaliesOfKind(current, "issue-unrecorded"); len(got) != 0 {
				t.Fatalf("missed issue raised before grace: %+v", got)
			}

			advanceAndSettle(t, h, 30*time.Minute)
			current = list()
			missedList := anomaliesOfKind(current, "issue-unrecorded")
			if len(missedList) != 1 {
				t.Fatalf("missed issue anomalies = %+v, want one", missedList)
			}
			if !strings.Contains(missedList[0].Text, "Missed during outage") {
				t.Fatalf("raised issue anomaly = %+v, want the missed issue", missedList[0])
			}
			if got := sortedNames(missedList[0].Recipients); len(got) != 2 || got[0] != ownerA || got[1] != ownerB {
				t.Errorf("missed issue anomaly recipients = %v, want all item owners", got)
			}
			overdueList := anomaliesOfKind(current, "overdue")
			if len(overdueList) != 1 {
				t.Fatalf("overdue anomalies = %+v, want one", overdueList)
			}
			if overdueList[0].Item != "" || overdueList[0].Since.IsZero() {
				t.Fatalf("project overdue anomaly = %+v, want a non-zero since with no item", overdueList[0])
			}
			if got := sortedNames(overdueList[0].Recipients); len(got) != 2 || got[0] != ownerA || got[1] != ownerB {
				t.Errorf("overdue anomaly recipients = %v, want all item owners", got)
			}
			if !strings.Contains(overdueList[0].Text, "30 minutes") {
				t.Errorf("overdue anomaly text = %q, want the 30 minute limit", overdueList[0].Text)
			}
			h.Stop()
		})
	}
}

// TestRateLimitRequestIntervals covers the rate-limit interval rules in
// design-external.md and design-testing.md: a retry-after reply holds all
// requests until that time, a reply without a hint doubles the wait from one
// minute, and a success restores the original interval. Request times come
// from Requests().At.
func TestRateLimitRequestIntervals(t *testing.T) {
	h := startHarness(t, fullConfig(time.Minute, 24*time.Hour, time.Hour))
	h.Repo(projectName)
	h.Register(projectName)
	h.Settle()
	base := len(h.GitHub().Requests())
	var ats []time.Time
	record := func() []time.Time {
		ats = nil
		for _, r := range h.GitHub().Requests()[base:] {
			if len(ats) == 0 || !r.At.Equal(ats[len(ats)-1]) {
				ats = append(ats, r.At)
			}
		}
		return ats
	}
	assertTimes := func(want int) {
		t.Helper()
		if got := record(); len(got) != want {
			t.Fatalf("request moments = %v, want %d", got, want)
		}
	}

	h.GitHub().Fail(fakegithub.Fault{Kind: "rate-limit", RetryAfter: 90 * time.Second})
	advanceAndSettle(t, h, time.Minute)
	assertTimes(1)
	advanceAndSettle(t, h, time.Minute)
	assertTimes(1) // paused until retry-after expires
	advanceAndSettle(t, h, time.Minute)
	assertTimes(2)
	advanceAndSettle(t, h, time.Minute)
	assertTimes(2)
	advanceAndSettle(t, h, time.Minute)
	assertTimes(3)
	h.GitHub().Fail(fakegithub.Fault{})
	advanceAndSettle(t, h, time.Minute)
	assertTimes(3) // still inside the last retry-after pause
	advanceAndSettle(t, h, time.Minute)
	assertTimes(4) // first successful round
	advanceAndSettle(t, h, time.Minute)
	assertTimes(5) // normal interval restored
	if len(ats) != 5 {
		t.Fatalf("retry-after request times = %v, want 5", ats)
	}
	wantRetryGaps := []time.Duration{2 * time.Minute, 2 * time.Minute, 2 * time.Minute, time.Minute}
	for i, want := range wantRetryGaps {
		if got := ats[i+1].Sub(ats[i]); got != want {
			t.Errorf("retry-after gap %d = %v, want %v", i, got, want)
		}
	}

	// No hint: waits double from one minute up to the one-hour cap, and a
	// success restores the normal interval.
	h.GitHub().Fail(fakegithub.Fault{Kind: "rate-limit", NoHint: true})
	base = len(h.GitHub().Requests())
	ats = nil
	waitForNext := func(prev int, gap time.Duration) {
		t.Helper()
		if lead := gap - time.Minute; lead > 0 {
			advanceAndSettle(t, h, lead)
			assertTimes(prev)
			advanceAndSettle(t, h, time.Minute)
		} else {
			advanceAndSettle(t, h, gap)
		}
		assertTimes(prev + 1)
	}
	advanceAndSettle(t, h, time.Minute)
	assertTimes(1)
	waitForNext(1, time.Minute)
	waitForNext(2, 2*time.Minute)
	waitForNext(3, 4*time.Minute)
	waitForNext(4, 8*time.Minute)
	waitForNext(5, 16*time.Minute)
	waitForNext(6, 32*time.Minute)
	waitForNext(7, 60*time.Minute)
	h.GitHub().Fail(fakegithub.Fault{})
	waitForNext(8, 60*time.Minute)
	waitForNext(9, time.Minute)
	if len(ats) != 10 {
		t.Fatalf("no-hint request times = %v, want 10", ats)
	}
	wantNoHint := []time.Duration{
		time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
		16 * time.Minute, 32 * time.Minute, 60 * time.Minute, 60 * time.Minute, time.Minute,
	}
	for i, want := range wantNoHint {
		if got := ats[i+1].Sub(ats[i]); got != want {
			t.Errorf("no-hint gap %d = %v, want %v", i, got, want)
		}
	}
	h.Stop()
}
