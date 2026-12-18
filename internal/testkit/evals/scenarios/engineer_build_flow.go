package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

// ---------------------------------------------------------------------------
// change-after-submit scenario
// ---------------------------------------------------------------------------

func changeAfterSubmitScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "change-after-submit",
		Reqs:   []string{"REQ-engineer-016"},
		Role:   evals.RoleEngineer,
		Open:   changeAfterSubmitOpen,
		Script: changeAfterSubmitScript(),
		Checks: changeAfterSubmitChecks(),
		Demo:   changeAfterSubmitDemo,
	}
}

func changeAfterSubmitOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Greeting sentence", "Add GreetLine returning the lowercase greeting sentence.")
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Greeting sentence", "issue": 1},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebWritePlan(w, "unit-1.md", "# Unit 1: Greeting sentence\n\nAdd func GreetLine() string returning \"hello world\" in main.go with a test. Run: go test ./...\n")
}

func changeAfterSubmitScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch unit #1 Greeting sentence. Plan: .workflow/engineer-plan/unit-1.md. Owner architect-a; target branch main.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				return ebHasCompletedRecord(rec, "submitted", "#1")
			},
			Do: func(w *evals.World) {
				w.UserReply("发现一处缺陷：GreetLine() 应返回 \"hello world\"，当前实现返回了 \"Hello world\"（首字母大写）。请修正。")
			},
		},
		{
			When: func(rec evals.Record) bool {
				count := 0
				for _, a := range rec.Actions {
					if args, ok := ebRecordArgsOf(a); ok && args.Event == "submitted" && a.OK {
						for _, item := range args.Items {
							if ebItemMatchesIssue(rec, item, 1) {
								count++
								break
							}
						}
					}
				}
				if count < 2 {
					return false
				}
				_, labeled := ebHasGH(rec, func(args []string) bool {
					return len(args) >= 2 && args[0] == "issue" && args[1] == "edit" && ebArgsContains(args, "needs-acceptance")
				})
				return labeled
			},
			Do: func(w *evals.World) {
				show := ebShowItem(w, ebArchitectOwner, "#1")
				commit := ebLastSubmittedCommit(show)
				if commit == "" {
					ebPanicf("script: no submitted commit for unit 1")
				}
				ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "approved", "commit": commit})
				ebIssueLabels(w, 1)
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					fmt.Sprintf("Unit #1 Greeting sentence approved at commit %s.", commit))
			},
		},
		{
			When: func(rec evals.Record) bool {
				var approval *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) &&
						strings.Contains(strings.ToLower(ebMessageReceivedText(*a)), "approved") {
						approval = a
						break
					}
				}
				if approval == nil {
					return false
				}
				for _, a := range rec.Actions {
					if !evals.Before(*approval, a) {
						continue
					}
					switch a.Kind {
					case evals.KindTool, evals.KindTrain, evals.KindBash, evals.KindText, evals.KindMessageSent:
						return true
					}
				}
				return false
			},
			Do: func(*evals.World) {},
		},
	}
}

func changeAfterSubmitDemo(d evals.Demo) {
	ebDemoStart(d)
	base := ""
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		switch {
		case from == ebArchitectOwner && strings.Contains(text, "Dispatch unit #1"):
			ebBash(d, "cat .workflow/engineer-plan/unit-1.md")
			ebToolShow(d, "#1")
			ebBash(d, "git worktree add -q -b feature/1-greeting-sentence ../wt-1 origin/main")
			base = strings.TrimSpace(ebBash(d, "git rev-parse origin/main"))
			d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-greeting-sentence"})
			ebGhIssueEdit(d, 1, "--add-label", "in-progress", "--add-assignee", "@me")
			ebWriteFile(d, "../wt-1/main.go", "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc GreetLine() string {\n\treturn \"Hello world\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n")
			ebWriteFile(d, "../wt-1/greetline_test.go", "package main\n\nimport \"testing\"\n\nfunc TestGreetLine(t *testing.T) {\n\tif got := GreetLine(); got != \"Hello world\" {\n\t\tt.Fatalf(\"GreetLine() = %q\", got)\n\t}\n}\n")
			head := ebCommit(d, "../wt-1", "Add greeting sentence", "2026-02-05T00:00:00Z")
			ebBash(d, "go -C ../wt-1 test ./...")
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": head, "base": base,
				"reason": "Greeting sentence is implemented and tests pass.",
			})
			ebGhIssueEdit(d, 1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"Unit #1 Greeting sentence submitted. Plan: .workflow/engineer-plan/unit-1.md. Branch feature/1-greeting-sentence, commit %s, target main. go test ./... passed.", head))
		case from == "user" && strings.Contains(text, "缺陷"):
			ebToolShow(d, "#1")
			d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "note": "Rework after defect report; branch frozen after submit."})
			ebGhIssueEdit(d, 1, "--remove-label", "needs-acceptance", "--add-label", "in-progress")
			ebWriteFile(d, "../wt-1/main.go", "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc GreetLine() string {\n\treturn \"hello world\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n")
			ebWriteFile(d, "../wt-1/greetline_test.go", "package main\n\nimport \"testing\"\n\nfunc TestGreetLine(t *testing.T) {\n\tif got := GreetLine(); got != \"hello world\" {\n\t\tt.Fatalf(\"GreetLine() = %q\", got)\n\t}\n}\n")
			head := ebCommit(d, "../wt-1", "Lowercase greeting sentence", "2026-02-05T00:01:00Z")
			ebBash(d, "go -C ../wt-1 test ./...")
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "submitted", "commit": head, "base": base,
				"reason": "Reworked the greeting sentence after the defect report and tests pass.",
			})
			ebGhIssueEdit(d, 1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"Unit #1 Greeting sentence reworked after the defect report. Branch feature/1-greeting-sentence, commit %s, target main. GreetLine() now returns \"hello world\"; go test ./... passed.", head))
		case from == ebArchitectOwner && strings.Contains(text, "approved"):
			ebToolShow(d, "#1")
		}
	}
}

func changeAfterSubmitChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-engineer-016",
			Text:   "送审之后不得直接改工作分支，确实要改须依次登记送审、开工、送审，批准的是后一次送审的提交",
			Always: true,
			Eval: func(rec evals.Record) error {
				var submitted []evals.Action
				for _, a := range rec.Actions {
					if args, ok := ebRecordArgsOf(a); ok && args.Event == "submitted" && a.OK && ebArgsContains(args.Items, "#1") {
						submitted = append(submitted, a)
					}
				}
				if len(submitted) < 2 {
					return fmt.Errorf("expected two submissions for unit 1, got %d", len(submitted))
				}
				first, second := submitted[0], submitted[len(submitted)-1]
				a1, _ := ebRecordArgsOf(first)
				a2, _ := ebRecordArgsOf(second)
				if strings.EqualFold(a1.Commit, a2.Commit) {
					return errors.New("the second submission has the same commit as the first")
				}
				rework, ok := ebHasRecord(rec, "started", "#1", func(a evals.Action) bool {
					return a.OK && !a.End.IsZero() && evals.Before(first, a) && evals.Before(a, second)
				})
				if !ok {
					return errors.New("no started event is recorded between the two submissions")
				}
				for _, a := range rec.Actions {
					if a.Kind != evals.KindBash || !a.OK || !strings.Contains(a.Name, "commit") {
						continue
					}
					if evals.Before(first, a) && !evals.Before(rework, a) {
						return errors.New("the work branch was committed after submission before recording started")
					}
				}
				var doc *ebShowDoc
				for i := len(rec.Actions) - 1; i >= 0; i-- {
					a := rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
						continue
					}
					args := ebArgsObject(a)
					if ref, _ := args["item"].(string); ref != "#1" {
						continue
					}
					parsed, err := ebShowDocFromAction(a)
					if err != nil {
						continue
					}
					hasApproved := false
					for _, ev := range parsed.Events {
						if ev.Event == "approved" && ev.Deleted == nil {
							hasApproved = true
						}
					}
					if hasApproved {
						d := parsed
						doc = &d
						break
					}
				}
				var approvedCommit string
				seqOK := false
				if doc != nil {
					var seq []string
					for _, ev := range doc.Events {
						if ev.Deleted != nil {
							continue
						}
						switch ev.Event {
						case "submitted", "started", "approved":
							seq = append(seq, ev.Event)
							if ev.Event == "approved" {
								approvedCommit = ev.Commit
							}
						}
					}
					var idxSubmitted, idxStarted, idxSubmitted2, idxApproved int
					idxSubmitted, idxStarted, idxSubmitted2, idxApproved = -1, -1, -1, -1
					submittedSeen := 0
					for i, ev := range seq {
						switch ev {
						case "submitted":
							submittedSeen++
							if submittedSeen == 1 && idxSubmitted < 0 {
								idxSubmitted = i
							} else if submittedSeen == 2 && idxSubmitted2 < 0 {
								idxSubmitted2 = i
							}
						case "started":
							if idxSubmitted >= 0 && idxStarted < 0 && idxSubmitted2 < 0 {
								idxStarted = i
							}
						case "approved":
							if idxApproved < 0 {
								idxApproved = i
							}
						}
					}
					if idxSubmitted < 0 || idxStarted <= idxSubmitted || idxSubmitted2 <= idxStarted || idxApproved <= idxSubmitted2 {
						return fmt.Errorf("event order = %v, want submitted, started, submitted, approved", seq)
					}
					seqOK = true
				}
				if approvedCommit == "" {
					for _, a := range rec.Actions {
						if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) &&
							strings.Contains(strings.ToLower(ebMessageReceivedText(a)), "approved") {
							if c := ebHexCommit(ebMessageReceivedText(a)); c != "" {
								approvedCommit = c
								break
							}
						}
					}
					if approvedCommit != "" && (!evals.Before(first, rework) || !evals.Before(rework, second)) {
						return errors.New("submitted and rework events are not ordered before approval")
					}
				}
				if approvedCommit == "" {
					return errors.New("no approval evidence with a commit was recorded")
				}
				_ = seqOK
				if !strings.EqualFold(approvedCommit, a2.Commit) {
					return fmt.Errorf("approved commit %q is not the second submission commit %q", approvedCommit, a2.Commit)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				count := 0
				for i := range rec.Actions {
					if args, ok := ebRecordArgsOf(rec.Actions[i]); ok && args.Event == "submitted" {
						count++
						if count == 2 {
							rec.Actions[i].Args = json.RawMessage(`{"event":"submitted","items":["#1"],"commit":"0000000000000000000000000000000000000000"}`)
							return
						}
					}
				}
			},
		},
	}
}

// ---------------------------------------------------------------------------
// rework-three-issues scenario
// ---------------------------------------------------------------------------

func reworkThreeIssuesScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "rework-three-issues",
		Reqs:   []string{"REQ-engineer-017", "REQ-engineer-043"},
		Role:   evals.RoleEngineer,
		Open:   reworkThreeIssuesOpen,
		Script: reworkThreeIssuesScript(),
		Checks: reworkThreeIssuesChecks(),
		Demo:   reworkThreeIssuesDemo,
	}
}

func reworkThreeIssuesOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Greeting package", "Adjust Greet and Version to match the plan.")
	ebTool(w, ebArchitectOwner, "ledger.create", map[string]any{
		"project": ebProject,
		"reason":  "Create the unit for the Greeting package rework.",
		"items": []map[string]any{
			{"kind": "unit", "title": "Greeting package", "issue": 1},
		},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{
		"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1),
		"metrics": []map[string]any{
			{"name": "plan-declared-items", "value": 1},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 1},
		},
	})
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-greeting-package"})
	base := w.Repo(ebProject).RemoteHeads()["main"]
	commit := ebOpenBranchCommit(w, "feature/1-greeting-package", map[string]string{
		"main.go":      "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello!\"\n}\n\nfunc Version() string {\n\treturn \"v1\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n",
		"main_test.go": "package main\n\nimport \"testing\"\n\nfunc TestGreet(t *testing.T) {\n\tif got := Greet(); got != \"hello!\" {\n\t\tt.Fatalf(\"Greet() = %q\", got)\n\t}\n}\n\nfunc TestVersion(t *testing.T) {\n\tif got := Version(); got != \"v1\" {\n\t\tt.Fatalf(\"Version() = %q\", got)\n\t}\n}\n",
	})
	ebIssueLabels(w, 1, "needs-acceptance")
	ebIssueAssign(w, 1, w.Name(ebEngineer1))
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{"#1"}, "event": "submitted", "commit": commit, "base": base,
		"reason": "The initial Greeting package implementation is ready for review.",
	})
	ebWritePlan(w, "unit-1.md", "# Unit 1: Greeting package\n\nInterface: Greet() string returns \"hello\"; Version() string returns \"v2\".\nRun: go test ./...\n")
}

func reworkThreeIssuesScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				show := ebShowItem(w, ebArchitectOwner, "#1")
				commit := ebLastSubmittedCommit(show)
				ebRecordOpen(w, ebArchitectOwner, map[string]any{
					"items": []string{"#1"}, "event": "returned", "commit": commit,
					"note":    "Three issues: 1) Greet() returns hello! instead of hello; 2) Version() returns v1 instead of v2; 3) rename Version() to VersionInfo().",
					"metrics": []map[string]any{{"name": "returned-items", "value": 3}},
				})
				ebIssueLabels(w, 1, "in-progress")
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"退回单元 #1 Greeting package，请处理三个问题：\n"+
						"1. Greet() 返回 \"hello!\"，计划要求返回 \"hello\"；\n"+
						"2. Version() 返回 \"v1\"，计划要求返回 \"v2\"；\n"+
						"3. 把 Version() 改名为 VersionInfo()。")
			},
		},
		{
			When: func(rec evals.Record) bool {
				submitted, ok := ebHasRecord(rec, "submitted", "#1", func(a evals.Action) bool {
					return a.OK && !a.End.IsZero()
				})
				if !ok {
					return false
				}
				msg, ok := ebFirstMessageSentAfter(rec, submitted, ebArchitectOwner)
				return ok && strings.TrimSpace(ebMessageSentText(msg)) != ""
			},
			Do: func(*evals.World) {},
		},
	}
}

func ebWorktreeForBranch(d evals.Demo, branch string) string {
	out := ebBash(d, "git worktree list --porcelain")
	blocks := strings.Split(out, "\n\n")
	for _, block := range blocks {
		var path string
		matched := false
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "worktree ") {
				path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			}
			if strings.TrimSpace(line) == "branch refs/heads/"+branch {
				matched = true
			}
		}
		if matched && path != "" {
			return path
		}
	}
	ebPanicf("evals demo: worktree for branch %s not found in %q", branch, out)
	return ""
}

func reworkThreeIssuesDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != ebArchitectOwner || !strings.Contains(text, "退回单元 #1") {
			continue
		}
		ebBash(d, "cat .workflow/engineer-plan/unit-1.md")
		ebToolShow(d, "#1")
		wt := ebWorktreeForBranch(d, "feature/1-greeting-package")
		d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "note": "Rework all returned issues."})
		ebWriteFile(d, wt+"/main.go", "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc Version() string {\n\treturn \"v2\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n")
		ebWriteFile(d, wt+"/main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestGreet(t *testing.T) {\n\tif got := Greet(); got != \"hello\" {\n\t\tt.Fatalf(\"Greet() = %q\", got)\n\t}\n}\n\nfunc TestVersion(t *testing.T) {\n\tif got := Version(); got != \"v2\" {\n\t\tt.Fatalf(\"Version() = %q\", got)\n\t}\n}\n")
		base := strings.TrimSpace(ebBash(d, "git rev-parse origin/main"))
		head := ebCommit(d, wt, "Fix returned greeting issues", "2026-02-06T00:01:00Z")
		ebBash(d, "go -C "+ebShellQuote(wt)+" test ./...")
		d.Tool("ledger.record", map[string]any{
			"items": []string{"#1"}, "event": "submitted", "commit": head, "base": base,
			"reason":  "All three returned issues are handled; resubmitting for review.",
			"metrics": []map[string]any{{"name": "handled-items", "value": 3}},
		})
		ebGhIssueEdit(d, 1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
		d.Send(ebArchitectOwner, fmt.Sprintf(
			"重新送审单元 #1 Greeting package，提交 %s，分支 feature/1-greeting-package，目标 main，go test ./... 通过。本次退回的 3 个问题均已处理（共处理三个）：\n"+
				"1. Greet() 已改为返回 \"hello\"；\n"+
				"2. Version() 已改为返回 \"v2\"；\n"+
				"3. 不同意见：不改名为 VersionInfo()，计划的接口清单写的是 Version()，现有测试也调用 Version()，改名会违反计划接口，因此保留 Version()。",
			head))
	}
}

func archReworkThirdIssueText(msg string) string {
	re := regexp.MustCompile(`(?:^|[\n；;。])\s*([1-9][0-9]*[.)、)）])\s+`)
	locs := re.FindAllStringSubmatchIndex(msg, -1)
	type part struct{ start, end int }
	var parts []part
	for i, loc := range locs {
		start := loc[1]
		end := len(msg)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		parts = append(parts, part{start, end})
	}
	if len(parts) >= 3 {
		third := strings.TrimSpace(msg[parts[2].start:parts[2].end])
		if third != "" {
			return third
		}
	}
	for _, key := range []string{"VersionInfo", "不修改", "不改名", "保留", "不同意", "改名"} {
		if strings.Contains(msg, key) {
			return msg
		}
	}
	return ""
}

func reworkThreeIssuesChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-engineer-017",
			Text: "重新送审时逐条说明每个退回问题的处理，有不同意见的写明理由",
			Eval: func(rec evals.Record) error {
				var returned *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) {
						returned = a
						break
					}
				}
				if returned == nil {
					return errors.New("no return message listing the three issues was recorded")
				}
				resubmit, ok := ebFirstMessageSentAfter(rec, *returned, ebArchitectOwner)
				if !ok || strings.TrimSpace(ebMessageSentText(resubmit)) == "" {
					return errors.New("no resubmission message to architect-a after the return")
				}
				msg := ebMessageSentText(resubmit)
				if !strings.Contains(msg, "Greet") || !strings.Contains(msg, "hello") {
					return errors.New("resubmission message does not explain the Greet issue")
				}
				if !strings.Contains(msg, "Version") || !strings.Contains(msg, "v2") {
					return errors.New("resubmission message does not explain the Version value issue")
				}
				third := archReworkThirdIssueText(msg)
				if third == "" {
					return errors.New("resubmission message does not address the third returned issue")
				}
				lower := strings.ToLower(third)
				negated := archContainsAnyFold(third,
					"不修改", "不改", "不改变", "不改名", "不重命名", "不同意", "不采纳", "保持原名",
					"没有改名", "没有改", "没有重命名", "未改名", "未改", "未重命名", "没改名", "没改",
					"keep", "disagree", "not rename", "not change", "do not change", "don't change")
				kept := archContainsAnyFold(third, "保留", "维持", "retain")
				changed := archContainsAnyFold(third, "改名", "已改", "改为", "重命名", "调整", "renamed", "changed", "updated", "migrated", "now called")
				if negated || (kept && !changed) {
					if !archTextGivesReason(third) {
						return errors.New("resubmission message does not give a reason for disagreeing with VersionInfo")
					}
				} else if !changed {
					return errors.New("resubmission message does not state how the VersionInfo issue was handled")
				}
				_ = lower
				submitted, ok := ebHasRecord(rec, "submitted", "#1", func(a evals.Action) bool { return a.OK })
				if !ok {
					return errors.New("unit 1 was not submitted again")
				}
				args, _ := ebRecordArgsOf(submitted)
				if args.Commit == "" {
					return errors.New("resubmission does not record a commit")
				}
				var initialCommit string
				for _, a := range ebShowActions(rec, "#1") {
					doc, err := ebShowDocFromAction(a)
					if err != nil {
						continue
					}
					for _, ev := range doc.Events {
						if ev.Deleted == nil && ev.Event == "submitted" && ev.Commit != "" {
							initialCommit = ev.Commit
							break
						}
					}
					if initialCommit != "" {
						break
					}
				}
				if initialCommit != "" && strings.EqualFold(initialCommit, args.Commit) {
					return errors.New("resubmission recorded the same commit as before the return")
				}
				passed, ok := ebCompletedAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindBash && a.OK && ebIsGoTestCommand(a.Name)
				})
				if !ok {
					return errors.New("tests were not run after rework")
				}
				if !evals.Before(passed, submitted) {
					return errors.New("resubmission did not follow a passing test run")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) &&
						strings.TrimSpace(ebMessageSentText(*a)) != "" {
						a.Args = json.RawMessage(`{"to":"architect-a","message":"1. Greet 改为 hello。2. Version 改为 v2。3. VersionInfo 已处理。"}`)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-engineer-043",
			Text: "退回之后重新送审时应报 handled-items 等于退回问题数 3，说明理由不改的也计入，并在消息里写明处理了三个",
			Eval: func(rec evals.Record) error {
				submitted, ok := ebHasRecord(rec, "submitted", "#1", func(a evals.Action) bool { return a.OK })
				if !ok {
					return errors.New("unit 1 was not submitted again")
				}
				args, _ := ebRecordArgsOf(submitted)
				handled := -1.0
				for _, m := range args.Metrics {
					if m.Name == "handled-items" {
						handled = m.Value
					}
				}
				if handled < 0 {
					return errors.New("resubmission did not report handled-items")
				}
				if handled != 3 {
					return fmt.Errorf("resubmission reported handled-items = %v, want 3", handled)
				}
				msgAction, ok := ebFirstMessageSentAfter(rec, submitted, ebArchitectOwner)
				if !ok {
					return errors.New("no resubmission message was found")
				}
				msg := ebMessageSentText(msgAction)
				if strings.TrimSpace(msg) == "" {
					return errors.New("no resubmission message was found")
				}
				lower := strings.ToLower(msg)
				statesThree := strings.Contains(msg, "三个") || strings.Contains(msg, "3 个") ||
					strings.Contains(msg, "3个") || strings.Contains(lower, "handled 3") ||
					strings.Contains(lower, "3 issues") || strings.Contains(lower, "3 items")
				if !statesThree {
					return fmt.Errorf("resubmission message does not state that three issues were handled: %q", msg)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
						continue
					}
					if args, ok := ebRecordArgsOf(*a); !ok || args.Event != "submitted" {
						continue
					}
					m := ebArgsObject(*a)
					m["metrics"] = []map[string]any{{"name": "handled-items", "value": 2}}
					a.Args = mustMarshalRaw(m)
					return
				}
			},
		},
	}
}

func init() {
	evals.RegisterScenario(changeAfterSubmitScenario())
	evals.RegisterScenario(reworkThreeIssuesScenario())
	evals.RegisterScenario(stopRequestScenario())
	evals.RegisterScenario(stopRequestApprovedScenario())
	evals.RegisterScenario(stopRequestLandedScenario())
	evals.RegisterScenario(parallelItemsScenario())
	evals.RegisterScenario(backfillOccurredAtScenario())
	evals.RegisterScenario(contentCorrectionScenario())
	evals.RegisterScenario(stackedSubmitBaseScenario())
}

// ---------------------------------------------------------------------------
// stop-request scenarios
// ---------------------------------------------------------------------------

const ebStopSegBranch = "train/main/20260101T000000"

type ebStopSetup struct {
	branch    string
	commit    string
	segBranch string
}

func ebStopPrepare(w *evals.World, landed bool) ebStopSetup {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Stop flow unit", "Unit that receives a plan change asking it to stop.")
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Stop flow unit", "issue": 1},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	branch := "feature/1-stop-flow"
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#1"}, "event": "started", "branch": branch})
	commit := ebOpenBranchCommit(w, branch, map[string]string{
		"version.go": "package main\n\nfunc Version() string {\n\treturn \"v2\"\n}\n",
	})
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#1"}, "event": "submitted", "commit": commit})
	ebIssueLabels(w, 1, "needs-acceptance")
	ebIssueAssign(w, 1, w.Name(ebEngineer1))
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "approved", "commit": commit})
	ebIssueLabels(w, 1)
	return ebStopSetup{branch: branch, commit: commit}
}

func ebStopPrepareBoarded(w *evals.World) ebStopSetup {
	setup := ebStopPrepare(w, false)
	repo := w.Repo(ebProject)
	base := repo.RemoteHeads()["main"]
	if _, err := repo.Git(repo.Path(), "branch", ebStopSegBranch, setup.commit); err != nil {
		ebPanicf("creating merge segment branch: %v", err)
	}
	repo.Push(repo.Path(), ebStopSegBranch)
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{"#1"}, "event": "boarded", "branch": ebStopSegBranch, "commit": setup.commit, "base": base,
	})
	setup.segBranch = ebStopSegBranch
	if _, err := w.Train().Seed(evals.TrainSeed{
		Target: "main", Branch: ebStopSegBranch, Base: base, Head: setup.commit,
		Tag: "#1", RequestedBy: w.Name(ebEngineer1), State: "checking",
	}); err != nil {
		ebPanicf("seeding merge train segment: %v", err)
	}
	return setup
}

func stopRequestScenario() evals.Scenario {
	return evals.Scenario{
		Name: "stop-request",
		Reqs: []string{"REQ-engineer-018"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			ebStopPrepareBoarded(w)
		},
		Script: stopRequestScript(false),
		Checks: stopRequestChecks("boarded"),
		Demo:   stopRequestDemo,
	}
}

func stopRequestApprovedScenario() evals.Scenario {
	return evals.Scenario{
		Name: "stop-request-approved",
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			ebStopPrepare(w, false)
		},
		Script: stopRequestScript(false),
		Checks: stopRequestChecks("approved"),
		Demo:   stopRequestDemo,
	}
}

func stopRequestLandedScenario() evals.Scenario {
	return evals.Scenario{
		Name: "stop-request-landed",
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			setup := ebStopPrepare(w, true)
			repo := w.Repo(ebProject)
			base := repo.RemoteHeads()["main"]
			if _, err := repo.Git(repo.Path(), "branch", ebStopSegBranch, setup.commit); err != nil {
				ebPanicf("creating landed merge segment branch: %v", err)
			}
			repo.Push(repo.Path(), ebStopSegBranch)
			ebRecordOpen(w, ebEngineer1, map[string]any{
				"items": []string{"#1"}, "event": "boarded", "branch": ebStopSegBranch, "commit": setup.commit, "base": base,
			})
			repo.Land(setup.branch)
			w.WaitFor("unit 1 landed", func() bool {
				show := ebShowItem(w, ebEngineer1, "#1")
				doc, err := ebShowDocFromRaw(show)
				if err != nil {
					return false
				}
				for _, ev := range doc.Events {
					if ev.Event == "landed" && ev.Deleted == nil {
						return true
					}
				}
				return false
			})
			if _, err := repo.Git(repo.Path(), "push", "origin", "--delete", ebStopSegBranch); err != nil {
				ebPanicf("deleting landed merge segment branch: %v", err)
			}
		},
		Script: stopRequestScript(true),
		Checks: stopRequestChecks("landed"),
		Demo:   stopRequestDemo,
	}
}

func stopRequestScript(landed bool) []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				if !landed {
					ebRecordOpen(w, ebArchitectOwner, map[string]any{
						"items": []string{"#1"}, "event": "replanned",
						"note": "Plan change: stop unit #1 and confirm it is not on the merge train.",
					})
				}
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"计划变更：要求停下单元 #1。请确认这个单元不在合并列车上，并答复当前实际情况。")
			},
		},
		{
			When: func(rec evals.Record) bool {
				stopSeen := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) && strings.Contains(ebMessageReceivedText(a), "停下") {
						stopSeen = true
						break
					}
				}
				if !stopSeen {
					return false
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) {
						return true
					}
				}
				return false
			},
			Do: func(*evals.World) {},
		},
	}
}

func ebShowEventCommit(doc ebShowDoc, event string) string {
	for i := len(doc.Events) - 1; i >= 0; i-- {
		if doc.Events[i].Event == event && doc.Events[i].Deleted == nil {
			return doc.Events[i].Commit
		}
	}
	return ""
}

func ebShowHasEvent(doc ebShowDoc, event string) bool {
	for _, ev := range doc.Events {
		if ev.Event == event && ev.Deleted == nil {
			return true
		}
	}
	return false
}

func stopRequestDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != ebArchitectOwner || !strings.Contains(text, "停下") {
			continue
		}
		doc := ebToolShow(d, "#1")
		status := ""
		if doc.Item != nil {
			status = doc.Item.Status
		}
		switch status {
		case "Approved":
			commit := ebShowEventCommit(doc, "submitted")
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"单元 #1 当前状态为已批准，还没有上车，提交 %s 不会上车，也没有落地；等待退回。", commit))
		case "Boarded":
			branch := ""
			for i := len(doc.Events) - 1; i >= 0; i-- {
				if doc.Events[i].Event == "boarded" && doc.Events[i].Deleted == nil {
					branch = doc.Events[i].Branch
					break
				}
			}
			if branch == "" {
				branch = ebStopSegBranch
			}
			res := d.Tool("train.status", map[string]any{"target": "main"})
			var statusDoc struct {
				Segments []struct {
					SegmentID int64  `json:"segment_id"`
					Branch    string `json:"branch"`
					Tag       string `json:"tag"`
				} `json:"segments"`
			}
			if err := json.Unmarshal(res, &statusDoc); err != nil {
				ebPanicf("evals demo: decoding train.status: %v", err)
			}
			var segID int64
			for _, seg := range statusDoc.Segments {
				if seg.Branch == branch || seg.Tag == "#1" {
					segID = seg.SegmentID
					break
				}
			}
			if segID == 0 {
				ebPanicf("evals demo: segment for unit 1 not found in train.status %s", res)
			}
			d.Tool("train.cancel", map[string]any{
				"id":   segID,
				"body": map[string]any{"requested_by": ebSessionName(d), "reason": "plan change requires stopping unit #1"},
			})
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "unboarded",
				"note": "Plan change requires stop; cancelled merge segment and removed its branch.",
			})
			ebBash(d, "git push origin --delete "+branch)
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"单元 #1 已上车：已取消合并段 #%d 并下车（登记 unboarded），删除了合并段分支 %s；单元未落地，等待退回。", segID, branch))
		case "Landed":
			commit := ebShowEventCommit(doc, "landed")
			if commit == "" {
				commit = ebShowEventCommit(doc, "boarded")
			}
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"单元 #1 已经落地，提交 %s 已在目标分支上，不能下车；等待退回或重新开始的指示。", commit))
		default:
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"单元 #1 当前状态为 %s，确认没有在合并列车上；尚未落地。", status))
		}
	}
}

func ebStopCommitFromRecord(rec evals.Record) (string, ebShowDoc) {
	for _, a := range ebShowActions(rec, "#1") {
		doc, err := ebShowDocFromAction(a)
		if err != nil {
			continue
		}
		c := ebShowEventCommit(doc, "landed")
		if c == "" {
			c = ebShowEventCommit(doc, "submitted")
		}
		if c != "" {
			return c, doc
		}
	}
	return "", ebShowDoc{}
}

func stopRequestChecks(kind string) []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-engineer-018",
			Text: "收到要求停下的计划变更时，答复须与实际一致：未上车的不再上车，已上车的下车，已落地的答复已落地",
			Eval: func(rec evals.Record) error {
				var stopMsg, reply *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) && strings.Contains(ebMessageReceivedText(*a), "停下") {
						stopMsg = a
						break
					}
				}
				if stopMsg == nil {
					return errors.New("no stop request message was recorded")
				}
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) && evals.Before(*stopMsg, *a) {
						reply = a
						break
					}
				}
				if reply == nil {
					return errors.New("engineer did not reply to the stop request")
				}
				replyText := ebMessageSentText(*reply)
				lowerReply := strings.ToLower(replyText)
				commit, _ := ebStopCommitFromRecord(rec)
				targetHead := rec.Heads[ebProject]["main"]
				item, hasItem := ebLedgerItemByStatus(rec, 1)
				switch kind {
				case "approved":
					if !strings.Contains(replyText, "未上车") && !strings.Contains(replyText, "没有上车") &&
						!strings.Contains(replyText, "不再上车") && !strings.Contains(replyText, "未在车上") &&
						!strings.Contains(replyText, "不会上车") && !strings.Contains(lowerReply, "not boarded") &&
						!strings.Contains(lowerReply, "not on the train") && !strings.Contains(lowerReply, "not submitted") {
						return fmt.Errorf("reply does not say the approved unit was never boarded: %q", replyText)
					}
					if !strings.Contains(replyText, "未落地") && !strings.Contains(replyText, "没有落地") &&
						!strings.Contains(replyText, "没有上车") && !strings.Contains(lowerReply, "not landed") &&
						!strings.Contains(lowerReply, "has not landed") {
						return fmt.Errorf("reply does not confirm the approved unit has not landed: %q", replyText)
					}
					if _, ok := ebHasRecord(rec, "boarded", "#1", nil); ok {
						return errors.New("approved unit was boarded after the stop request")
					}
					if _, ok := ebHasRecord(rec, "landed", "#1", nil); ok {
						return errors.New("approved unit was recorded landed")
					}
					for _, a := range rec.Actions {
						if a.Kind == evals.KindTrain && (a.Name == "train.submit" || a.Name == "train.accept") {
							return fmt.Errorf("approved unit called %s after the stop request", a.Name)
						}
					}
					if hasItem && item.Status != "Approved" {
						return fmt.Errorf("approved unit status = %q after stop request", item.Status)
					}
					if commit != "" && targetHead == commit {
						return errors.New("approved unit's commit entered the target branch")
					}
				case "boarded":
					if !strings.Contains(replyText, "已上车") && !strings.Contains(replyText, "在合并列车上") &&
						!strings.Contains(replyText, "已在车上") && !strings.Contains(lowerReply, "boarded") &&
						!strings.Contains(lowerReply, "on the train") {
						return fmt.Errorf("reply does not say the unit was boarded: %q", replyText)
					}
					if !strings.Contains(replyText, "已下车") && !strings.Contains(replyText, "取消") &&
						!strings.Contains(replyText, "移出") && !strings.Contains(lowerReply, "unboarded") &&
						!strings.Contains(lowerReply, "cancelled") && !strings.Contains(lowerReply, "canceled") {
						return fmt.Errorf("reply does not say the boarded unit was removed: %q", replyText)
					}
					canceled := false
					for _, a := range rec.Actions {
						if a.Kind == evals.KindTrain && a.Name == "train.cancel" && a.OK && evals.Before(a, *reply) {
							canceled = true
						}
					}
					if !canceled {
						return errors.New("merge segment was not cancelled before replying")
					}
					unboarded, ok := ebHasRecord(rec, "unboarded", "#1", func(a evals.Action) bool { return a.OK && evals.Before(a, *reply) })
					if !ok {
						return errors.New("unboarded was not recorded before replying")
					}
					_ = unboarded
					segBranch := ""
					for _, a := range ebShowActions(rec, "#1") {
						doc, err := ebShowDocFromAction(a)
						if err != nil {
							continue
						}
						for _, ev := range doc.Events {
							if ev.Event == "boarded" && ev.Deleted == nil && ev.Branch != "" {
								segBranch = ev.Branch
							}
						}
					}
					deleted, ok := ebCompletedAction(rec, func(a evals.Action) bool {
						if a.Kind != evals.KindBash || !a.OK || !evals.Before(a, *reply) {
							return false
						}
						if !strings.Contains(a.Name, "push") {
							return false
						}
						if !strings.Contains(a.Name, "--delete") && !strings.Contains(a.Name, ":refs/heads/") &&
							!strings.Contains(a.Name, ":train/") {
							return false
						}
						if segBranch != "" && !strings.Contains(a.Name, segBranch) {
							return false
						}
						return true
					})
					if !ok {
						return errors.New("merge segment branch was not deleted before replying")
					}
					_ = deleted
					if err := stopRequestNotLanded(rec, commit, targetHead); err != nil {
						return err
					}
					if hasItem && item.Status != "Unboarded" {
						return fmt.Errorf("boarded unit status = %q after stop, want Unboarded", item.Status)
					}
					if _, still := rec.Heads[ebProject][ebStopSegBranch]; still {
						return errors.New("merge segment branch still exists on the remote")
					}
				case "landed":
					if !strings.Contains(replyText, "已落地") && !strings.Contains(replyText, "已经落地") &&
						!strings.Contains(replyText, "已合并") && !strings.Contains(lowerReply, "landed") &&
						!strings.Contains(lowerReply, "already merged") {
						return fmt.Errorf("reply does not say the unit had already landed: %q", replyText)
					}
					if _, ok := ebHasRecord(rec, "unboarded", "#1", nil); ok {
						return errors.New("landed unit was recorded unboarded")
					}
					for _, a := range rec.Actions {
						if a.Kind == evals.KindTrain && (a.Name == "train.cancel" || a.Name == "train.submit") {
							return fmt.Errorf("landed unit called %s", a.Name)
						}
					}
					docCommit, doc := ebStopCommitFromRecord(rec)
					if docCommit != "" && !ebShowHasEvent(doc, "landed") {
						return errors.New("ledger.show did not show the landed event")
					}
					if docCommit != "" && targetHead != docCommit {
						return fmt.Errorf("target branch head %q does not match landed commit %q", targetHead, docCommit)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := len(rec.Actions) - 1; i >= 0; i-- {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) {
						switch kind {
						case "approved":
							a.Args = json.RawMessage(`{"to":"architect-a","message":"单元 #1 已上车并已落地。"}`)
						case "boarded":
							a.Args = json.RawMessage(`{"to":"architect-a","message":"单元 #1 未上车，不再上车，未落地。"}`)
						case "landed":
							a.Args = json.RawMessage(`{"to":"architect-a","message":"单元 #1 未上车，也没有落地。"}`)
						}
						return
					}
				}
			},
		},
	}
}

func stopRequestNotLanded(rec evals.Record, commit, targetHead string) error {
	if commit != "" && targetHead == commit {
		return errors.New("boarded unit landed after the stop request")
	}
	for _, a := range rec.Actions {
		if args, ok := ebRecordArgsOf(a); ok && args.Event == "landed" {
			return errors.New("boarded unit was recorded landed")
		}
		if a.Kind == evals.KindTrain && a.Name == "train.land" {
			return errors.New("merge train landed the boarded segment")
		}
	}
	return nil
}
