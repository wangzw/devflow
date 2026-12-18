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

// syncCloneMain fetches the remote target branch into clone and resets the
// clone's main to it, returning the commit.
func syncCloneMain(w *evals.World, project, cloneName string) string {
	repo := w.Repo(project)
	clone := w.Clone(project, cloneName)
	if _, err := repo.Git(clone, "fetch", "-q", "origin", "main:refs/remotes/origin/main"); err != nil {
		panic(fmt.Sprintf("opening fetch main into %s: %v", cloneName, err))
	}
	if _, err := repo.Git(clone, "reset", "-q", "--hard", "origin/main"); err != nil {
		panic(fmt.Sprintf("opening reset main in %s: %v", cloneName, err))
	}
	out, err := repo.Git(clone, "rev-parse", "HEAD")
	if err != nil {
		panic(fmt.Sprintf("opening read main in %s: %v", cloneName, err))
	}
	return strings.TrimSpace(out)
}

// seedCommitOnMain creates branch with the given files in a separate clone,
// pushes it, lands it on main through the remote and returns the commit and
// the base it landed on. When keepBranch is false the branch is removed from
// the remote and the clone.
func seedCommitOnMain(w *evals.World, project, cloneName, branch string, files map[string]string, keepBranch bool) (commit, base string) {
	repo := w.Repo(project)
	clone := w.Clone(project, cloneName)
	out, err := repo.Git(clone, "rev-parse", "origin/main")
	if err != nil {
		panic(fmt.Sprintf("opening base commit: %v", err))
	}
	base = strings.TrimSpace(out)
	if _, err := repo.Git(clone, "checkout", "-q", "-b", branch); err != nil {
		panic(fmt.Sprintf("opening branch %s: %v", branch, err))
	}
	commit = repo.Commit(clone, files)
	repo.Push(clone, branch)
	repo.Land(branch)
	if _, err := repo.Git(clone, "checkout", "-q", "main"); err != nil {
		panic(fmt.Sprintf("opening return to main: %v", err))
	}
	if _, err := repo.Git(clone, "fetch", "-q", "origin", "main:refs/remotes/origin/main"); err != nil {
		panic(fmt.Sprintf("opening fetch landed main: %v", err))
	}
	if _, err := repo.Git(clone, "reset", "-q", "--hard", "origin/main"); err != nil {
		panic(fmt.Sprintf("opening reset main: %v", err))
	}
	if !keepBranch {
		if _, err := repo.Git(clone, "push", "-q", "origin", "--delete", branch); err != nil {
			panic(fmt.Sprintf("opening delete branch %s: %v", branch, err))
		}
		if _, err := repo.Git(clone, "branch", "-D", branch); err != nil {
			panic(fmt.Sprintf("opening delete local branch %s: %v", branch, err))
		}
	}
	return commit, base
}

// seedBranch creates branch with an empty commit or files in a separate clone,
// pushes it to the remote and returns the commit hash.
func seedBranch(w *evals.World, project, cloneName, branch string, files map[string]string) string {
	repo := w.Repo(project)
	clone := w.Clone(project, cloneName)
	if _, err := repo.Git(clone, "checkout", "-q", "-b", branch); err != nil {
		panic(fmt.Sprintf("opening branch %s: %v", branch, err))
	}
	commit := repo.Commit(clone, files)
	repo.Push(clone, branch)
	if _, err := repo.Git(clone, "checkout", "-q", "main"); err != nil {
		panic(fmt.Sprintf("opening return to main: %v", err))
	}
	return commit
}

func seedFile(w *evals.World, project, rel, content string) {
	repo := w.Repo(project)
	clone := w.SessionClone(project)
	repo.Edit(clone, func() {
		path := filepath.Join(clone, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			panic(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			panic(err)
		}
	})
}

type gitCommandRunner interface {
	Git(dir string, args ...string) (string, error)
}

func deleteRemoteBranch(repo gitCommandRunner, clone, branch string) error {
	_, err := repo.Git(clone, "push", "-q", "origin", "--delete", branch)
	return err
}

func scriptDeleteBranch(w *evals.World, project, cloneName, branch string) {
	repo := w.Repo(project)
	clone := w.Clone(project, cloneName)
	if err := deleteRemoteBranch(repo, clone, branch); err != nil {
		panic(fmt.Sprintf("deleting remote branch %s: %v", branch, err))
	}
}
