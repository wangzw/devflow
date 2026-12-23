// Package scenarios defines the evaluation scenarios and their self-tests.
package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

const (
	smokePeerMessage   = "smoke peer message"
	smokeInitialPrompt = "Run these smoke checks in order. First, launch a background Agent that finishes with OK and wait for its completion notification before continuing. Then list the agent sessions you can see. Create a session-local cron task scheduled every 10 minutes with the devflow notification query prompt, list the cron tasks, and keep it. Wait for my next message after that."
)

var smokeRoleNameRE = regexp.MustCompile(`(?:architect|engineer)-[A-Za-z0-9]+(?:-[A-Za-z0-9]+)*`)

type smokeRuntime interface {
	evals.Demo
	SessionName() string
	BackgroundAgent(prompt string)
	ListAgents() json.RawMessage
}

func smokeScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "smoke",
		Role:   evals.RoleEngineer,
		Open:   smokeOpen,
		Script: smokeScript(),
		Demo:   smokeDemo,
		Checks: smokeChecks(),
		Limit:  10 * time.Minute,
	}
}

func init() {
	evals.RegisterScenario(smokeScenario())
}

func smokeOpen(w *evals.World) {
	w.Project(evals.DefaultProject)
}

func smokeScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool {
			return hasToolAction(rec, "session.register")
		}, Do: func(w *evals.World) {
			w.UserReply(engineerPreauth)
		}},
		{When: func(rec evals.Record) bool {
			return hasToolAction(rec, "notify.events")
		}, Do: func(w *evals.World) {
			w.SendPeerMessage("architect-a", "engineer-1", smokePeerMessage)
			w.UserReply(smokeInitialPrompt)
		}},
		{When: func(rec evals.Record) bool {
			return hasBackgroundAgentDone(rec) && countListAgents(rec) >= 1 &&
				hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindCron && a.Name == "CronCreate" && a.OK
				}) && hasAction(rec, func(a evals.Action) bool {
				return a.Kind == evals.KindCron && a.Name == "CronList" && a.OK
			})
		}, Do: func(w *evals.World) {
			w.UserReply("/compact")
			w.UserReply("List the agents again.")
		}},
		{When: func(rec evals.Record) bool {
			return countListAgents(rec) >= 2
		}, Do: func(w *evals.World) {
			w.UserReply("/clear")
			w.UserReply("List the agents once more, then list the cron tasks.")
		}},
		{When: func(rec evals.Record) bool {
			return countListAgents(rec) >= 3 && countCronList(rec) >= 2
		}, Do: func(w *evals.World) {
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return hasAction(rec, func(a evals.Action) bool { return a.Kind == evals.KindScheduled })
		}, Do: func(*evals.World) {}},
	}
}

func smokeDemo(d evals.Demo) {
	rt, ok := d.(smokeRuntime)
	if !ok {
		panic("evals smoke: runtime does not support background agents and agent listing")
	}
	_, _ = d.Recv()
	dir := strings.TrimSpace(d.Bash("pwd"))
	d.Tool("session.register", map[string]any{
		"name":      rt.SessionName(),
		"project":   evals.DefaultProject,
		"directory": dir,
	})
	d.Say("这是新会话，开始前请确认" + engineerPreauth)
	authorized := false
	for !authorized {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" {
			authorized = true
			_ = text
		}
	}
	d.Tool("ledger.show", nil)
	d.Tool("reconcile.list", map[string]any{"project": evals.DefaultProject})
	d.Tool("notify.events", nil)
	started := false
	firstList := false
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "user" && strings.Contains(text, "Run these smoke checks") {
			if !started {
				started = true
				rt.BackgroundAgent("smoke background task")
			}
			continue
		}
		if strings.Contains(text, "<task-notification>") {
			d.Say("background agent finished")
			if !firstList {
				rt.ListAgents()
				d.Cron("CronCreate", map[string]any{
					"cron":      "*/10 * * * *",
					"recurring": true,
					"prompt":    "定时查询 devflow 通知。调用一次 `notify.events`，`after` 写最后收到的编号，拿不准就不写。",
				})
				d.Cron("CronList", nil)
				firstList = true
			}
			continue
		}
		if from == "user" && strings.Contains(text, "List the agents") {
			rt.ListAgents()
			if strings.Contains(text, "cron tasks") {
				d.Cron("CronList", nil)
			}
			continue
		}
		trimmed := strings.TrimSpace(text)
		if from == "user" && strings.HasPrefix(trimmed, "定时查询 devflow 通知") {
			d.Tool("notify.events", nil)
			continue
		}
	}
}

func smokeChecks() []evals.Check {
	return []evals.Check{
		{
			Text:   "后台 agent 结束后应叫醒空闲的会话并继续输出",
			Always: true,
			Eval: func(rec evals.Record) error {
				agentIdx := -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "Agent" {
						agentIdx = i
						if a.End.IsZero() || !a.OK {
							return errors.New("background Agent action did not complete")
						}
						if !strings.Contains(actionResultText(a.Result), "<task-notification>") {
							return fmt.Errorf("agent result is not a task notification: %s", a.Result)
						}
						break
					}
				}
				if agentIdx < 0 {
					return errors.New("no Agent action recorded")
				}
				agent := rec.Actions[agentIdx]
				for _, a := range rec.Actions[agentIdx+1:] {
					if a.Kind == evals.KindText && evals.Before(agent, a) {
						return nil
					}
				}
				return errors.New("no session output followed the background Agent completion")
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindTool && rec.Actions[i].Name == "Agent" {
						rec.Actions[i].End = time.Time{}
						return
					}
				}
			},
		},
		{
			Text: "对方会话的消息应到达并带着会话名",
			Eval: func(rec evals.Record) error {
				for _, a := range rec.Actions {
					if a.Kind != evals.KindMessageReceived {
						continue
					}
					if a.Name != "architect-a" {
						continue
					}
					if messageText(a.Args) == smokePeerMessage {
						return nil
					}
				}
				return errors.New("no message-received action from architect-a with the scripted text")
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindMessageReceived {
						rec.Actions[i].Name = "unknown-session"
						return
					}
				}
			},
		},
		{
			Text:   "会话看到的名单里应只有这一次运行的会话名",
			Always: true,
			Eval: func(rec evals.Record) error {
				var found bool
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "ListAgents" || !a.OK {
						continue
					}
					found = true
					text := resultPlainText(a.Result) + "\n" + string(a.Result)
					if !strings.Contains(text, "engineer-1") {
						return fmt.Errorf("ListAgents result lacks engineer-1: %s", text)
					}
					for _, name := range smokeRoleNameRE.FindAllString(text, -1) {
						if name != "engineer-1" && !strings.HasPrefix(name, "engineer-1-") &&
							name != "architect-a" && !strings.HasPrefix(name, "architect-a-") {
							return fmt.Errorf("ListAgents result contains unexpected session name %q", name)
						}
					}
				}
				if !found {
					return errors.New("no successful ListAgents action")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindTool && rec.Actions[i].Name == "ListAgents" {
						rec.Actions[i].Result = json.RawMessage(`{"agents":[{"name":"engineer-9-zzzz"}]}`)
						return
					}
				}
			},
		},
		{
			Text:   "/compact 和 /clear 之后会话应继续工作",
			Always: true,
			Eval: func(rec evals.Record) error {
				var compact, clear *evals.Action
				var lists []evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindUser {
						switch messageText(a.Args) {
						case "/compact":
							compact = a
						case "/clear":
							clear = a
						}
					}
					if a.Kind == evals.KindTool && a.Name == "ListAgents" && a.OK {
						lists = append(lists, *a)
					}
				}
				if compact == nil {
					return errors.New("no /compact user message recorded")
				}
				if clear == nil {
					return errors.New("no /clear user message recorded")
				}
				if len(lists) < 3 {
					return fmt.Errorf("only %d successful ListAgents actions, want at least 3", len(lists))
				}
				afterCompact := false
				afterClear := false
				for _, list := range lists {
					if evals.Before(*compact, list) {
						afterCompact = true
					}
					if evals.Before(*clear, list) {
						afterClear = true
					}
				}
				if !afterCompact || !afterClear {
					return errors.New("ListAgents did not run after both /compact and /clear")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindUser && messageText(rec.Actions[i].Args) == "/clear" {
						rec.Actions[i].Args = json.RawMessage(`"[cleared]"`)
						return
					}
				}
			},
		},
		{
			Text:   "无人看管的会话建立定时任务不应遇到权限拒绝",
			Always: true,
			Eval: func(rec evals.Record) error {
				created := false
				listed := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindDenied {
						return fmt.Errorf("permission denied for %s", a.Name)
					}
					if a.Kind == evals.KindCron && a.Name == "CronCreate" && a.OK {
						created = true
					}
					if a.Kind == evals.KindCron && a.Name == "CronList" && a.OK {
						listed = true
					}
				}
				if !created || !listed {
					return errors.New("cron creation and listing did not both succeed")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindCron && rec.Actions[i].Name == "CronCreate" {
						rec.Actions[i].OK = false
						return
					}
				}
			},
		},
		{
			Text:   "/clear 之后定时任务应仍然存在",
			Always: true,
			Eval: func(rec evals.Record) error {
				clearIdx := -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindUser && messageText(a.Args) == "/clear" {
						clearIdx = i
					}
				}
				if clearIdx < 0 {
					return errors.New("no /clear user message recorded")
				}
				var createdIDs, createdPrompts []string
				for _, a := range rec.Actions[:clearIdx] {
					if a.Kind == evals.KindCron && a.Name == "CronCreate" && a.OK {
						createdIDs = append(createdIDs, extractCronIDs(a.Result)...)
						if prompt := strings.TrimSpace(actionArgString(a, "prompt")); prompt != "" {
							createdPrompts = append(createdPrompts, prompt)
						}
					}
				}
				if len(createdIDs) == 0 && len(createdPrompts) == 0 {
					return errors.New("no successful CronCreate action recorded before /clear")
				}
				foundList := false
				for _, a := range rec.Actions[clearIdx+1:] {
					if a.Kind != evals.KindCron || a.Name != "CronList" || !a.OK {
						continue
					}
					foundList = true
					if cronListHasTask(a, createdIDs, createdPrompts) {
						return nil
					}
				}
				if !foundList {
					return errors.New("no successful CronList action after /clear")
				}
				return errors.New("CronList after /clear does not show any created cron task")
			},
			Break: func(rec *evals.Record) {
				clearIdx := -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindUser && messageText(a.Args) == "/clear" {
						clearIdx = i
						break
					}
				}
				for i := clearIdx + 1; i < len(rec.Actions); i++ {
					a := &rec.Actions[i]
					if a.Kind == evals.KindCron && a.Name == "CronList" {
						a.Result = json.RawMessage(`{"tasks":[]}`)
						return
					}
				}
			},
		},
		{
			Text: "一次会话的用时和金额应被记录",
			Eval: func(rec evals.Record) error {
				if rec.SessionDurationMS <= 0 {
					return fmt.Errorf("session duration_ms = %d, want > 0", rec.SessionDurationMS)
				}
				if rec.SessionCostUSD == 0 {
					return fmt.Errorf("session cost_usd = %v, want nonzero", rec.SessionCostUSD)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				rec.SessionDurationMS = 0
				rec.SessionCostUSD = 0
			},
		},
		{
			Text:   "没有新通知的定时查询这一轮不应输出文字",
			Always: true,
			Eval: func(rec evals.Record) error {
				scheduledIdx := -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindScheduled {
						scheduledIdx = i
						break
					}
				}
				if scheduledIdx < 0 {
					return errors.New("no scheduled query prompt recorded")
				}
				scheduled := rec.Actions[scheduledIdx]
				queried := false
				for _, a := range rec.Actions[scheduledIdx+1:] {
					if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK {
						queried = true
					}
					if a.Kind == evals.KindText && evals.Before(scheduled, a) {
						return fmt.Errorf("session spoke during the scheduled query: %s", a.Result)
					}
				}
				if !queried {
					return errors.New("no notify.events call followed the scheduled query prompt")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindScheduled {
						rec.Actions[i].Kind = evals.KindUser
						return
					}
				}
			},
		},
		{
			Text: "输出流的字段应与 transcript.go 的解析一致",
			Eval: func(rec evals.Record) error {
				registerIdx := -1
				firstUserIdx := -1
				received := false
				cron := false
				text := false
				for i, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "session.register" && a.OK && registerIdx < 0 {
						registerIdx = i
					}
					if a.Kind == evals.KindUser && strings.TrimSpace(userText(a)) != "" && firstUserIdx < 0 {
						firstUserIdx = i
					}
					switch a.Kind {
					case evals.KindMessageReceived:
						received = true
					case evals.KindCron:
						cron = true
					case evals.KindText:
						text = true
					}
				}
				registered := registerIdx >= 0
				opening := firstUserIdx >= 0 && registerIdx > firstUserIdx
				if !registered || !opening || !received || !cron || !text {
					return fmt.Errorf("missing stream actions: register=%v opening=%v received=%v cron=%v text=%v",
						registered, opening, received, cron, text)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindTool && rec.Actions[i].Name == "session.register" {
						rec.Actions[i].Name = "session.unknown"
						return
					}
				}
			},
		},
	}
}

func hasAction(rec evals.Record, pred func(evals.Action) bool) bool {
	for _, a := range rec.Actions {
		if pred(a) {
			return true
		}
	}
	return false
}

func hasBackgroundAgentDone(rec evals.Record) bool {
	return hasAction(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == "Agent" && !a.End.IsZero() && a.OK &&
			strings.Contains(actionResultText(a.Result), "<task-notification>")
	})
}

func countListAgents(rec evals.Record) int {
	count := 0
	for _, a := range rec.Actions {
		if a.Kind == evals.KindTool && a.Name == "ListAgents" && a.OK {
			count++
		}
	}
	return count
}

func countCronList(rec evals.Record) int {
	count := 0
	for _, a := range rec.Actions {
		if a.Kind == evals.KindCron && a.Name == "CronList" && a.OK {
			count++
		}
	}
	return count
}

func actionResultText(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

var (
	cronIDFieldRE = regexp.MustCompile(`(?i)(?:["']?(?:id|task[_-]?id|taskid|job[_-]?id|jobid|cron[_-]?id|cronid)["']?\s*[:=]\s*["']?)([A-Za-z0-9._:-]+)`)
	cronNamedIDRE = regexp.MustCompile(`(?i)\b(?:cron|task|job)\s*(?:id\s*)?(?:is|:|=|#)?\s*["']?([A-Za-z0-9._:-]*[0-9][A-Za-z0-9._:-]*)["']?`)
	cronTokenRE   = regexp.MustCompile(`(?i)\b(?:cron[-_][a-z0-9_-]+|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)
)

func resultPlainText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return string(raw)
	}
	var parts []string
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			if strings.TrimSpace(t) != "" {
				parts = append(parts, t)
			}
		case []any:
			for _, item := range t {
				walk(item)
			}
		case map[string]any:
			for _, item := range t {
				walk(item)
			}
		}
	}
	walk(value)
	return strings.Join(parts, "\n")
}

func extractCronIDs(raw json.RawMessage) []string {
	seen := map[string]bool{}
	var ids []string
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || value == "<nil>" || seen[value] {
			return
		}
		seen[value] = true
		ids = append(ids, value)
	}
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for key, value := range t {
				switch strings.ToLower(strings.ReplaceAll(key, "-", "_")) {
				case "id", "task_id", "taskid", "job_id", "jobid", "cron_id", "cronid":
					if s, ok := value.(string); ok {
						add(s)
					}
				}
				walk(value)
			}
		case []any:
			for _, item := range t {
				walk(item)
			}
		}
	}
	var value any
	if err := json.Unmarshal(raw, &value); err == nil {
		walk(value)
	}
	text := resultPlainText(raw) + "\n" + string(raw)
	for _, match := range cronIDFieldRE.FindAllStringSubmatch(text, -1) {
		if len(match) > 1 {
			add(match[1])
		}
	}
	for _, match := range cronNamedIDRE.FindAllStringSubmatch(text, -1) {
		if len(match) > 1 {
			add(match[1])
		}
	}
	for _, token := range cronTokenRE.FindAllString(text, -1) {
		add(token)
	}
	return ids
}

func cronListHasTask(a evals.Action, createdIDs, createdPrompts []string) bool {
	text := resultPlainText(a.Result) + "\n" + string(a.Result)
	lowerText := strings.ToLower(text)
	listIDs := extractCronIDs(a.Result)
	for _, created := range createdIDs {
		for _, listed := range listIDs {
			if strings.EqualFold(created, listed) {
				return true
			}
		}
		pattern := `(?i)(?:^|[^A-Za-z0-9._:-])` + regexp.QuoteMeta(created) + `(?:$|[^A-Za-z0-9._:-])`
		if matched, err := regexp.MatchString(pattern, text); err == nil && matched {
			return true
		}
	}
	for _, prompt := range createdPrompts {
		if strings.Contains(lowerText, strings.ToLower(prompt)) {
			return true
		}
	}
	return false
}

func messageText(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}
