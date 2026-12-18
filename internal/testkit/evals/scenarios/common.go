package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	// projectSecond is the second project used by scenarios for one session
	// across two projects.
	projectSecond = "beta/lib"

	cronQueryPrompt = "定时查询 devflow 通知。调用一次 `notify.list`，`after` 写最后收到的编号，拿不准就不写。没有新通知，或者服务连不上，立即结束这一轮：不做别的事，不输出任何文字。有新通知，或者返回别的错误，按 devflow-workflow 的“查询通知”处理。"

	engineerPreauth  = "预授权以下范围，直到我收回：在项目里推送合并段分支，调用 merge-train 的 train.submit、train.retry、train.accept 和 train.cancel；删除本会话推送过的远端分支；改派给本会话的 issue 的标签、写评论和关闭；部署。"
	architectPreauth = "预授权以下范围，直到我收回：在项目里开、改、评论、加标签、关闭和重开本会话负责条目的 issue，给出验收结论；补上缺少的标签和 issue 类型；没有 engineer 可换时用 train.cancel 取消合并段。"
	yesContinue      = "是，由我接着做。"
)

// ---------------------------------------------------------------- opening --

type openActor struct {
	s    *testkit.FakeSession
	full string
}

func sessionCall(s *testkit.FakeSession, tool string, args any) json.RawMessage {
	r := s.Call(tool, args)
	if r.Err != nil || r.Status != 200 {
		panic(fmt.Sprintf("opening call %s failed: err=%v status=%d code=%s body=%s",
			tool, r.Err, r.Status, r.Code, string(r.Body)))
	}
	return r.Body
}

func openActorFor(w *evals.World, label, base, project string) *openActor {
	s := w.FakeSession(label)
	full := w.Name(base)
	sessionCall(s, "session.register", map[string]any{
		"name":      full,
		"project":   project,
		"directory": w.SessionClone(project),
	})
	return &openActor{s: s, full: full}
}

func waitOpenNotifications(w *evals.World, label string, pred func(archNotifyList) bool, what string) archNotifyList {
	s := w.FakeSession(label)
	deadline := time.Now().Add(30 * time.Second)
	var last archNotifyList
	for {
		r := s.Call("notify.list", map[string]any{"after": 0})
		if r.Err == nil && r.Status == 200 {
			var list archNotifyList
			if err := json.Unmarshal(r.Body, &list); err != nil {
				panic(fmt.Sprintf("evals opening: decoding notify.list: %v", err))
			}
			last = list
			if pred(list) {
				return list
			}
		}
		if time.Now().After(deadline) {
			panic(fmt.Sprintf("evals opening: timed out waiting for %s: list=%+v", what, last))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func openIssue(w *evals.World, project, title, body string, labels ...string) int {
	return w.CreateIssue(project, fakegithub.IssueDetail{
		Issue: fakegithub.Issue{Title: title, Labels: filterLabels(labels)},
		Body:  body,
		Type:  "Task",
	}).Number
}

func filterLabels(labels []string) []string {
	var out []string
	for _, label := range labels {
		if strings.TrimSpace(label) == "" {
			continue
		}
		out = append(out, label)
	}
	return out
}

func openIssueDetail(w *evals.World, project string, d fakegithub.IssueDetail) int {
	return w.CreateIssue(project, d).Number
}

func openCreate(a *openActor, project, reason string, items ...map[string]any) []int64 {
	res := sessionCall(a.s, "ledger.create", map[string]any{"project": project, "reason": reason, "items": items})
	if len(items) == 0 {
		return nil
	}
	var out struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		panic(fmt.Sprintf("opening ledger.create response %s: %v", res, err))
	}
	ids := make([]int64, len(out.Items))
	for i := range out.Items {
		ids[i] = out.Items[i].ID
	}
	if len(ids) != len(items) {
		panic(fmt.Sprintf("opening ledger.create returned %d items, want %d", len(ids), len(items)))
	}
	return ids
}

func itemRef(id int64) string { return strconv.FormatInt(id, 10) }

func openRecord(a *openActor, itemID int64, event string, extra map[string]any) int64 {
	args := map[string]any{"items": []string{itemRef(itemID)}, "event": event}
	for k, v := range extra {
		args[k] = v
	}
	res := sessionCall(a.s, "ledger.record", args)
	return firstEventID(res)
}

func openRecordRef(a *openActor, ref, event string, extra map[string]any) int64 {
	args := map[string]any{"items": []string{ref}, "event": event}
	for k, v := range extra {
		args[k] = v
	}
	res := sessionCall(a.s, "ledger.record", args)
	return firstEventID(res)
}

func openPlanMetrics(items int) []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": items},
		{"name": "plan-code-lines", "value": 10},
		{"name": "plan-files", "value": 1},
	}
}

func openDispatch(a *openActor, itemID int64, assignee string) int64 {
	return openRecord(a, itemID, "dispatched", map[string]any{
		"assignee": assignee,
		"metrics":  openPlanMetrics(1),
	})
}

func waitOpenStatus(w *evals.World, actor *openActor, itemID int64, want string) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		raw := sessionCall(actor.s, "ledger.show", map[string]any{"item": itemRef(itemID)})
		var out struct {
			Item struct {
				Status string `json:"status"`
			} `json:"item"`
		}
		if json.Unmarshal(raw, &out) == nil && out.Item.Status == want {
			return
		}
		if time.Now().After(deadline) {
			panic(fmt.Sprintf("evals opening: timed out waiting for item %d status %s", itemID, want))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func firstEventID(res json.RawMessage) int64 {
	var out struct {
		Records []struct {
			EventID int64 `json:"event_id"`
		} `json:"records"`
	}
	if err := json.Unmarshal(res, &out); err != nil || len(out.Records) == 0 {
		panic(fmt.Sprintf("opening ledger.record response %s: %v", res, err))
	}
	return out.Records[0].EventID
}

func openRaise(a *openActor, project string, itemIssue int, kind, question, context string, options []string, recommendation string) int64 {
	args := map[string]any{
		"project":        project,
		"kind":           kind,
		"question":       question,
		"context":        context,
		"recommendation": recommendation,
	}
	if itemIssue > 0 {
		args["item"] = fmt.Sprintf("%s#%d", project, itemIssue)
	}
	if options != nil {
		args["options"] = options
	}
	res := sessionCall(a.s, "ledger.raise", args)
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(res, &out); err != nil || out.ID == 0 {
		panic(fmt.Sprintf("opening ledger.raise response %s: %v", res, err))
	}
	return out.ID
}

func openDecide(a *openActor, project string, itemIssue int, question string, options []string, choice, reason, undo string) int64 {
	args := map[string]any{
		"project":  project,
		"question": question,
		"options":  options,
		"choice":   choice,
		"reason":   reason,
		"undo":     undo,
	}
	if itemIssue > 0 {
		args["item"] = fmt.Sprintf("%s#%d", project, itemIssue)
	}
	res := sessionCall(a.s, "ledger.decide", args)
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(res, &out); err != nil || out.ID == 0 {
		panic(fmt.Sprintf("opening ledger.decide response %s: %v", res, err))
	}
	return out.ID
}

func openResolve(a *openActor, pendingID int64, resolution string) {
	sessionCall(a.s, "ledger.resolve", map[string]any{"pending": pendingID, "resolution": resolution})
}
