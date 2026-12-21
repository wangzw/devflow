package l1train

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

func checksStartFixture(t *testing.T, opts ...FixtureOption) *Fixture {
	t.Helper()
	f := NewFixture(t, opts...).Start()
	f.MustSync()
	return f
}

func checksStartChecking(t *testing.T, f *Fixture, name string) Segment {
	t.Helper()
	branch := "train/" + f.Target + "/" + name
	file := strings.ReplaceAll(name, "/", "-")
	return f.StartChecking(branch, map[string]string{"checks/" + file + ".txt": name + "\n"})
}

func checksTick(t *testing.T, f *Fixture) {
	t.Helper()
	f.MustTick()
}

func checksRequireChecking(t *testing.T, f *Fixture, id int64) {
	t.Helper()
	f.RequireState(id, "checking")
	status := f.MustStatus()
	seg, ok := openSegment(status, id)
	if !ok {
		t.Fatalf("segment %d not found in status %+v", id, status)
	}
	if seg.State != "checking" {
		t.Fatalf("segment %d state = %q, want checking", id, seg.State)
	}
	if seg.BlockedBy != "waiting_for_check" {
		t.Fatalf("segment %d blocked_by = %q, want waiting_for_check", id, seg.BlockedBy)
	}
}

func checksRequireLanded(t *testing.T, f *Fixture, id int64, head string) {
	t.Helper()
	f.RequireState(id, "landed")
	status := f.MustStatus()
	if status.TargetHead != head {
		t.Fatalf("target head = %s, want %s", status.TargetHead, head)
	}
	if remote, ok := f.Repo.RemoteHead(f.Target); !ok || remote != head {
		t.Fatalf("remote %s head = %q (exists=%t), want %s", f.Target, remote, ok, head)
	}
}

func checksRequireCheckRunQuery(t *testing.T, f *Fixture, head string) fakegithub.Request {
	t.Helper()
	for _, req := range f.GitHub().Requests() {
		if req.Method != http.MethodGet || !strings.HasSuffix(req.Path, "/commits/"+head+"/check-runs") {
			continue
		}
		values, err := url.ParseQuery(req.Query)
		if err != nil {
			t.Fatalf("parsing query of %s %s: %v", req.Method, req.Path, err)
		}
		if values.Get("check_name") != "" || values.Get("app_id") != "" || values.Get("filter") != "" {
			continue
		}
		return req
	}
	t.Fatalf("no unfiltered check-runs query for head %s; requests:%s", head, checksRequestSummary(f))
	return fakegithub.Request{}
}

func checksRequireStatusRequest(t *testing.T, f *Fixture, head string) fakegithub.Request {
	t.Helper()
	for _, req := range f.GitHub().Requests() {
		if req.Method == http.MethodGet && strings.HasSuffix(req.Path, "/commits/"+head+"/status") {
			return req
		}
	}
	t.Fatalf("no commit status request for head %s; requests:%s", head, checksRequestSummary(f))
	return fakegithub.Request{}
}

func checksAssertNoStatusRequests(t *testing.T, f *Fixture, head string) {
	t.Helper()
	for _, req := range f.GitHub().Requests() {
		if req.Method == http.MethodGet && strings.HasSuffix(req.Path, "/commits/"+head+"/status") {
			t.Errorf("unexpected commit status request for head %s: %+v", head, req)
		}
	}
}

func checksRequestSummary(f *Fixture) string {
	var b strings.Builder
	for _, req := range f.GitHub().Requests() {
		b.WriteString("\n  ")
		b.WriteString(req.Method)
		b.WriteString(" ")
		b.WriteString(req.Path)
		if req.Query != "" {
			b.WriteString("?")
			b.WriteString(req.Query)
		}
		b.WriteString(" -> ")
		b.WriteString(http.StatusText(req.Status))
	}
	return b.String()
}

func checksLastSeq(f *Fixture) int {
	last := 0
	for _, req := range f.GitHub().Requests() {
		if req.Seq > last {
			last = req.Seq
		}
	}
	return last
}

func checksRequestsAfter(f *Fixture, seq int) []fakegithub.Request {
	var out []fakegithub.Request
	for _, req := range f.GitHub().Requests() {
		if req.Seq > seq {
			out = append(out, req)
		}
	}
	return out
}

func checksRequireRulesRead(t *testing.T, f *Fixture, afterSeq int, project, branch string) {
	t.Helper()
	protectionPath := "/repos/" + project + "/branches/" + branch + "/protection"
	rulesetPath := "/repos/" + project + "/rules/branches/" + branch
	var protectionSeen, rulesetSeen bool
	for _, req := range checksRequestsAfter(f, afterSeq) {
		if req.Method != http.MethodGet {
			continue
		}
		if req.Path == protectionPath {
			protectionSeen = true
		}
		if req.Path == rulesetPath {
			rulesetSeen = true
		}
	}
	if !protectionSeen || !rulesetSeen {
		t.Fatalf("target %q rules reads protection=%t ruleset=%t, want both; requests:%s", branch, protectionSeen, rulesetSeen, checksRequestSummary(f))
	}
}

func checksAssertNoRulesReads(t *testing.T, f *Fixture, afterSeq int, project, branch string) {
	t.Helper()
	protectionPath := "/repos/" + project + "/branches/" + branch + "/protection"
	rulesetPath := "/repos/" + project + "/rules/branches/" + branch
	for _, req := range checksRequestsAfter(f, afterSeq) {
		if req.Method != http.MethodGet {
			continue
		}
		if req.Path == protectionPath || req.Path == rulesetPath {
			t.Errorf("unexpected rules read for branch %q: %s %s", branch, req.Method, req.Path)
		}
	}
}

func checksRequirePlanLimitThenRuleset(t *testing.T, f *Fixture, afterSeq int, protectionPath, rulesetPath string) {
	t.Helper()
	protectionSeq := 0
	for _, req := range checksRequestsAfter(f, afterSeq) {
		if req.Method != http.MethodGet || req.Path != protectionPath {
			continue
		}
		if req.Status != http.StatusForbidden {
			t.Fatalf("post-injection protection request status = %d, want 403; requests:%s", req.Status, checksRequestSummary(f))
		}
		protectionSeq = req.Seq
		break
	}
	if protectionSeq == 0 {
		t.Fatalf("no post-injection protection request recorded; requests:%s", checksRequestSummary(f))
	}
	for _, req := range checksRequestsAfter(f, protectionSeq) {
		if req.Method == http.MethodGet && req.Path == rulesetPath {
			return
		}
	}
	t.Fatalf("no ruleset request after protection 403 at seq %d; requests:%s", protectionSeq, checksRequestSummary(f))
}

func checksHasRequestAfter(f *Fixture, afterSeq int, method, pathSuffix string) bool {
	for _, req := range checksRequestsAfter(f, afterSeq) {
		if req.Method == method && strings.HasSuffix(req.Path, pathSuffix) {
			return true
		}
	}
	return false
}

// checksWaitForStableClockWaiters waits until the manual clock's pending
// waiters stop growing, which means every periodic loop re-armed its timer
// after the previous periodic tick completed.
func checksWaitForStableClockWaiters(t *testing.T, f *Fixture) {
	t.Helper()
	last := -1
	stable := 0
	f.Harness.WaitFor("periodic clock waiters to settle", func() bool {
		current := f.Clock().Waiters()
		if current == last {
			stable++
		} else {
			last = current
			stable = 0
		}
		return stable >= 20
	})
}

func checksLogText(t *testing.T, f *Fixture) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.Harness.DataDir(), "logs", "devflow.log"))
	if err != nil {
		t.Fatalf("reading service log: %v", err)
	}
	return string(data)
}

// TestChecksSourcesPlanUnavailableProtection checks that a plan-limited
// branch protection 403 is treated as no declaration, falls back to ruleset
// required checks under direct and periodic ticks, and does not log a tick
// failure; a later non-plan 403 still fails the periodic tick.
func TestChecksSourcesPlanUnavailableProtection(t *testing.T) {
	f := checksStartFixture(t, WithTrainConfig(func(c *train.Config) {
		c.CleanupInterval = 2 * time.Hour
	}))
	protectionPath := "/repos/" + f.Name + "/branches/" + f.Target + "/protection"
	rulesetPath := "/repos/" + f.Name + "/rules/branches/" + f.Target

	injectedSeq := checksLastSeq(f)
	f.GitHub().Inject(fakegithub.Fault{
		Endpoint: "GET " + protectionPath,
		Status:   http.StatusForbidden,
		Body:     `{"message":"Upgrade to GitHub Pro or make this repository public to enable this feature."}`,
		Times:    3,
	})

	seg := checksStartChecking(t, f, "plan-unavailable")
	checksRequirePlanLimitThenRuleset(t, f, injectedSeq, protectionPath, rulesetPath)

	f.GitHub().SetChecks(f.Name, seg.Head, fakegithub.CheckRun{
		ID: 3101, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 3201,
	})
	periodicSeq := checksLastSeq(f)
	f.Advance(DefaultPollInterval)
	f.Harness.WaitFor("periodic tick to read checks for segment head", func() bool {
		return checksHasRequestAfter(f, periodicSeq, http.MethodGet, "/commits/"+seg.Head+"/status")
	})
	f.WaitIdle()
	checksRequireLanded(t, f, seg.ID, seg.Head)
	checksRequirePlanLimitThenRuleset(t, f, periodicSeq, protectionPath, rulesetPath)

	var unfilteredCheckRuns, statusRequests bool
	for _, req := range checksRequestsAfter(f, periodicSeq) {
		if req.Method != http.MethodGet {
			continue
		}
		switch {
		case strings.HasSuffix(req.Path, "/commits/"+seg.Head+"/check-runs"):
			values, err := url.ParseQuery(req.Query)
			if err != nil {
				t.Fatalf("parsing query of %s %s: %v", req.Method, req.Path, err)
			}
			if values.Get("check_name") == "" && values.Get("app_id") == "" {
				unfilteredCheckRuns = true
			}
		case strings.HasSuffix(req.Path, "/commits/"+seg.Head+"/status"):
			statusRequests = true
		}
	}
	if !unfilteredCheckRuns {
		t.Fatalf("no unfiltered check-runs query for head %s under All=true; requests:%s", seg.Head, checksRequestSummary(f))
	}
	if !statusRequests {
		t.Fatalf("no commit status request for head %s under All=true; requests:%s", seg.Head, checksRequestSummary(f))
	}

	const marker = "second-tick-marker"
	checksWaitForStableClockWaiters(t, f)
	f.GitHub().Inject(fakegithub.Fault{
		Endpoint: "GET " + protectionPath,
		Status:   http.StatusForbidden,
		Body:     `{"message":"Resource not accessible by integration ` + marker + `"}`,
		Times:    1,
	})
	f.Advance(DefaultPollInterval)
	logPath := filepath.Join(f.Harness.DataDir(), "logs", "devflow.log")
	f.Harness.WaitFor("second periodic tick failure in service log", func() bool {
		data, err := os.ReadFile(logPath)
		return err == nil && strings.Contains(string(data), marker)
	})
	f.WaitIdle()

	logText := checksLogText(t, f)
	var tickFailedLines []string
	for _, line := range strings.Split(logText, "\n") {
		if strings.Contains(line, "train target tick failed") {
			tickFailedLines = append(tickFailedLines, line)
		}
	}
	if len(tickFailedLines) != 1 {
		t.Fatalf("target tick failed log lines = %d, want 1 from the marked second tick:\n%s", len(tickFailedLines), logText)
	}
	if !strings.Contains(tickFailedLines[0], marker) {
		t.Fatalf("target tick failed log line = %q, want marker %q", tickFailedLines[0], marker)
	}
	if strings.Contains(logText, "Upgrade to GitHub Pro") {
		t.Fatalf("service log contains plan-limited protection error:\n%s", logText)
	}
}

// TestChecksSourcesUnionAndSingleSources checks that branch protection,
// rulesets and their union each contribute the required checks for the target
// branch, and that each source's bindings are honored.
func TestChecksSourcesUnionAndSingleSources(t *testing.T) {
	t.Run("branch protection only enforces its required check", func(t *testing.T) {
		f := checksStartFixture(t)
		f.GitHub().SetProtection(f.Name, f.Target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
		seg := checksStartChecking(t, f, "protection")
		f.GitHub().SetChecks(f.Name, seg.Head, fakegithub.CheckRun{
			ID: 1101, Name: "other", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 1201,
		})
		checksTick(t, f)
		checksRequireChecking(t, f, seg.ID)
		checksRequireCheckRunQuery(t, f, seg.Head)
		checksAssertNoStatusRequests(t, f, seg.Head)

		f.GitHub().SetChecks(f.Name, seg.Head, fakegithub.CheckRun{
			ID: 1102, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 1202,
		})
		checksTick(t, f)
		checksRequireLanded(t, f, seg.ID, seg.Head)
	})

	t.Run("ruleset only enforces its unbound check", func(t *testing.T) {
		f := checksStartFixture(t)
		f.GitHub().SetRuleset(f.Name, f.Target, fakegithub.RequiredCheck{Context: "lint"})
		seg := checksStartChecking(t, f, "ruleset")
		f.GitHub().SetChecks(f.Name, seg.Head, fakegithub.CheckRun{
			ID: 1301, Name: "other", AppID: 3, Status: "completed", Conclusion: "success", CheckSuiteID: 1401,
		})
		checksTick(t, f)
		checksRequireChecking(t, f, seg.ID)
		checksRequireCheckRunQuery(t, f, seg.Head)
		checksRequireStatusRequest(t, f, seg.Head)

		f.GitHub().SetChecks(f.Name, seg.Head, fakegithub.CheckRun{
			ID: 1302, Name: "lint", AppID: 7, Status: "completed", Conclusion: "success", CheckSuiteID: 1402,
		})
		checksTick(t, f)
		checksRequireLanded(t, f, seg.ID, seg.Head)
	})

	t.Run("union enforces ruleset check alongside protection", func(t *testing.T) {
		f := checksStartFixture(t)
		f.GitHub().SetProtection(f.Name, f.Target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
		f.GitHub().SetRuleset(f.Name, f.Target, fakegithub.RequiredCheck{Context: "lint"})
		seg := checksStartChecking(t, f, "union-ruleset")
		f.GitHub().SetChecks(f.Name, seg.Head,
			fakegithub.CheckRun{ID: 1501, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 1601},
			fakegithub.CheckRun{ID: 1502, Name: "other", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 1602},
		)
		checksTick(t, f)
		checksRequireChecking(t, f, seg.ID)
		checksRequireCheckRunQuery(t, f, seg.Head)

		f.GitHub().SetCommitStatuses(f.Name, seg.Head, fakegithub.Status{ID: 1, Context: "lint", State: "success"})
		checksTick(t, f)
		checksRequireLanded(t, f, seg.ID, seg.Head)
	})

	t.Run("union enforces protection check alongside ruleset", func(t *testing.T) {
		f := checksStartFixture(t)
		f.GitHub().SetProtection(f.Name, f.Target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
		f.GitHub().SetRuleset(f.Name, f.Target, fakegithub.RequiredCheck{Context: "lint"})
		seg := checksStartChecking(t, f, "union-protection")
		f.GitHub().SetCommitStatuses(f.Name, seg.Head, fakegithub.Status{ID: 2, Context: "lint", State: "success"})
		f.GitHub().SetChecks(f.Name, seg.Head, fakegithub.CheckRun{
			ID: 1701, Name: "other", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 1801,
		})
		checksTick(t, f)
		checksRequireChecking(t, f, seg.ID)
		checksRequireCheckRunQuery(t, f, seg.Head)

		f.GitHub().SetChecks(f.Name, seg.Head, fakegithub.CheckRun{
			ID: 1702, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 1802,
		})
		checksTick(t, f)
		checksRequireLanded(t, f, seg.ID, seg.Head)
	})
}

// TestChecksBindingAndCommitStatusIdentity checks that app-bound required
// checks accept only that app's check run, while unbound required checks can
// be satisfied by any app's check run or by a commit status with that context.
func TestChecksBindingAndCommitStatusIdentity(t *testing.T) {
	t.Run("bound check rejects wrong app and commit status", func(t *testing.T) {
		f := checksStartFixture(t)
		f.GitHub().SetProtection(f.Name, f.Target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
		seg := checksStartChecking(t, f, "bound")
		f.GitHub().SetChecks(f.Name, seg.Head,
			fakegithub.CheckRun{ID: 2101, Name: "unit", AppID: 2, Status: "completed", Conclusion: "success", CheckSuiteID: 2201},
			fakegithub.CheckRun{ID: 2102, Name: "other", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 2202},
		)
		f.GitHub().SetCommitStatuses(f.Name, seg.Head, fakegithub.Status{ID: 1, Context: "unit", State: "success"})
		checksTick(t, f)
		checksRequireChecking(t, f, seg.ID)
		checksRequireCheckRunQuery(t, f, seg.Head)
		checksAssertNoStatusRequests(t, f, seg.Head)

		f.GitHub().SetChecks(f.Name, seg.Head, fakegithub.CheckRun{
			ID: 2103, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 2203,
		})
		checksTick(t, f)
		checksRequireLanded(t, f, seg.ID, seg.Head)
	})

	t.Run("unbound check accepts any app check run", func(t *testing.T) {
		f := checksStartFixture(t)
		f.GitHub().SetProtection(f.Name, f.Target, fakegithub.RequiredCheck{Context: "lint"})
		seg := checksStartChecking(t, f, "unbound-run")
		f.GitHub().SetChecks(f.Name, seg.Head, fakegithub.CheckRun{
			ID: 2301, Name: "lint", AppID: 77, Status: "completed", Conclusion: "success", CheckSuiteID: 2401,
		})
		checksTick(t, f)
		checksRequireLanded(t, f, seg.ID, seg.Head)
		checksRequireCheckRunQuery(t, f, seg.Head)
	})

	t.Run("unbound check can be satisfied by commit status", func(t *testing.T) {
		f := checksStartFixture(t)
		f.GitHub().SetProtection(f.Name, f.Target, fakegithub.RequiredCheck{Context: "lint"})
		seg := checksStartChecking(t, f, "unbound-status")
		f.GitHub().SetChecks(f.Name, seg.Head, fakegithub.CheckRun{
			ID: 2501, Name: "other", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 2601,
		})
		f.GitHub().SetCommitStatuses(f.Name, seg.Head, fakegithub.Status{ID: 2, Context: "lint", State: "success", Description: "ok"})
		checksTick(t, f)
		checksRequireLanded(t, f, seg.ID, seg.Head)
		checksRequireCheckRunQuery(t, f, seg.Head)
		checksRequireStatusRequest(t, f, seg.Head)
	})
}

// TestChecksQueryFilterUsesLatest checks that the latest check run for a
// required context is selected by start time, so a newer result overrides an
// older one in either direction.
func TestChecksQueryFilterUsesLatest(t *testing.T) {
	t.Run("newer success overrides older failure", func(t *testing.T) {
		f := checksStartFixture(t)
		f.GitHub().SetProtection(f.Name, f.Target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
		seg := checksStartChecking(t, f, "latest-success")
		now := f.Clock().Now()
		f.GitHub().SetChecks(f.Name, seg.Head,
			fakegithub.CheckRun{
				ID: 2701, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 2801,
				StartedAt: now.Add(-2 * time.Minute), CompletedAt: now.Add(-2 * time.Minute),
			},
			fakegithub.CheckRun{
				ID: 2702, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 2802,
				StartedAt: now.Add(-time.Minute), CompletedAt: now.Add(-time.Minute),
			},
		)
		checksTick(t, f)
		checksRequireLanded(t, f, seg.ID, seg.Head)
		checksRequireCheckRunQuery(t, f, seg.Head)
	})

	t.Run("newer failure overrides older success", func(t *testing.T) {
		f := checksStartFixture(t)
		f.GitHub().SetProtection(f.Name, f.Target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
		seg := checksStartChecking(t, f, "latest-failure")
		now := f.Clock().Now()
		f.GitHub().SetChecks(f.Name, seg.Head,
			fakegithub.CheckRun{
				ID: 2901, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 3001,
				StartedAt: now.Add(-2 * time.Minute), CompletedAt: now.Add(-2 * time.Minute),
			},
			fakegithub.CheckRun{
				ID: 2902, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 3002,
				StartedAt: now.Add(-time.Minute), CompletedAt: now.Add(-time.Minute),
			},
		)
		checksTick(t, f)
		f.RequireState(seg.ID, "failed")
		checksRequireCheckRunQuery(t, f, seg.Head)
	})
}

// TestChecksSegmentAndTargetRules checks that required check rules come from
// the target branch only and that segment checks evaluate the segment head,
// not the target head.
func TestChecksSegmentAndTargetRules(t *testing.T) {
	t.Run("target branch rule sources stay scoped", func(t *testing.T) {
		f := checksStartFixture(t)
		f.GitHub().SetRuleset(f.Name, f.Target, fakegithub.RequiredCheck{Context: "lint"})
		f.GitHub().SetProtection(f.Name, "other", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
		f.GitHub().SetRuleset(f.Name, "other", fakegithub.RequiredCheck{Context: "unit", AppID: 1})

		before := checksLastSeq(f)
		seg := checksStartChecking(t, f, "target-rules")
		checksRequireRulesRead(t, f, before, f.Name, f.Target)
		checksAssertNoRulesReads(t, f, before, f.Name, "other")

		f.GitHub().SetChecks(f.Name, seg.Head,
			fakegithub.CheckRun{ID: 3301, Name: "lint", AppID: 7, Status: "completed", Conclusion: "success", CheckSuiteID: 3401},
			fakegithub.CheckRun{ID: 3302, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 3402},
		)
		checksTick(t, f)
		checksRequireLanded(t, f, seg.ID, seg.Head)
	})

	t.Run("segment checks evaluate the segment head", func(t *testing.T) {
		f := checksStartFixture(t)
		f.GitHub().SetRuleset(f.Name, f.Target, fakegithub.RequiredCheck{Context: "lint"})
		seg := checksStartChecking(t, f, "segment-head")
		targetHead := f.TargetHead()
		if targetHead == seg.Head {
			t.Fatalf("target head %s equals segment head; want a new segment commit", targetHead)
		}
		f.GitHub().SetChecks(f.Name, targetHead, fakegithub.CheckRun{
			ID: 3501, Name: "lint", AppID: 7, Status: "completed", Conclusion: "success", CheckSuiteID: 3601,
		})
		checksTick(t, f)
		checksRequireChecking(t, f, seg.ID)
		checksRequireCheckRunQuery(t, f, seg.Head)

		f.GitHub().SetChecks(f.Name, seg.Head, fakegithub.CheckRun{
			ID: 3502, Name: "lint", AppID: 7, Status: "completed", Conclusion: "success", CheckSuiteID: 3602,
		})
		checksTick(t, f)
		checksRequireLanded(t, f, seg.ID, seg.Head)
		checksRequireCheckRunQuery(t, f, seg.Head)
	})
}
