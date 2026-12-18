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
