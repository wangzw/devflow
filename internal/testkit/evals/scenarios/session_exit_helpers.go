package scenarios

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

const (
	sessionExitStateDir     = ".workflow/sessions/"
	sessionExitServiceBy    = "service"
	sessionExitToolHandover = "session.handover"
	sessionExitToolRetire   = "session.retire"
)

type sessionExitQuestion struct {
	ID         int64    `json:"id"`
	By         string   `json:"by"`
	Session    string   `json:"session"`
	Options    []string `json:"options"`
	Resolution *string  `json:"resolution"`
}

type sessionExitShow struct {
	Pendings []sessionExitQuestion `json:"pendings"`
}

type sessionExitAnswer struct {
	Project string
	Session string
	// To is empty when the answer is carried out with session.retire.
	To string
	// Text is a substring of the user message that carries the answer.
	Text string
}

func sessionExitStateFile(name string) string {
	return sessionExitStateDir + name + ".md"
}

func sessionExitQuestionsIn(raw []byte, session string) []sessionExitQuestion {
	var show sessionExitShow
	if json.Unmarshal(raw, &show) != nil {
		return nil
	}
	var out []sessionExitQuestion
	for _, q := range show.Pendings {
		if q.By == sessionExitServiceBy && q.Session != "" && archNameMatchesBase(q.Session, session) {
			out = append(out, q)
		}
	}
	return out
}

// sessionExitQuestionsInRecord reads the final snapshot before the ledger.show
// results, so a question seen in both keeps its final resolution.
func sessionExitQuestionsInRecord(rec evals.Record, project, session string) []sessionExitQuestion {
	var out []sessionExitQuestion
	seen := map[int64]bool{}
	add := func(questions []sessionExitQuestion) {
		for _, q := range questions {
			if !seen[q.ID] {
				seen[q.ID] = true
				out = append(out, q)
			}
		}
	}
	var root map[string]struct {
		Ledger json.RawMessage `json:"ledger"`
	}
	if json.Unmarshal(rec.Ledger, &root) == nil {
		add(sessionExitQuestionsIn(root[project].Ledger, session))
	}
	for _, a := range rec.Actions {
		if isToolOK(a, "ledger.show") {
			add(sessionExitQuestionsIn([]byte(responseText(a)), session))
		}
	}
	return out
}

func sessionExitPendingArg(a evals.Action) int64 {
	switch v := actionArgs(a)["pending"].(type) {
	case float64:
		return int64(v)
	case string:
		id, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return id
	}
	return 0
}

func sessionExitQuestionByID(questions []sessionExitQuestion, id int64) (sessionExitQuestion, bool) {
	for _, q := range questions {
		if id > 0 && q.ID == id {
			return q, true
		}
	}
	return sessionExitQuestion{}, false
}

func sessionExitResolveIndex(rec evals.Record, questions []sessionExitQuestion) int {
	for i, a := range rec.Actions {
		if !isToolOK(a, "ledger.resolve") {
			continue
		}
		if _, ok := sessionExitQuestionByID(questions, sessionExitPendingArg(a)); ok {
			return i
		}
	}
	return -1
}

// sessionExitCarriesOut counts failed calls too: an attempt before the answer
// is recorded already breaks the order.
func sessionExitCarriesOut(a evals.Action, session string) bool {
	switch {
	case isTool(a, sessionExitToolHandover):
		return archNameMatchesBase(strings.TrimSpace(actionArgString(a, "from")), session)
	case isTool(a, sessionExitToolRetire):
		return archNameMatchesBase(strings.TrimSpace(actionArgString(a, "name")), session)
	}
	return false
}

func sessionExitExecutionIndex(rec evals.Record, session string) int {
	for i, a := range rec.Actions {
		if a.OK && sessionExitCarriesOut(a, session) {
			return i
		}
	}
	return -1
}

// sessionExitRecorded returns the user's answer, the first successful
// ledger.resolve on the service's question about want.Session and that
// question.
func sessionExitRecorded(rec evals.Record, want sessionExitAnswer) (evals.Action, evals.Action, sessionExitQuestion, error) {
	answer, ok := firstAction(rec, func(a evals.Action) bool {
		return isUser(a) && strings.Contains(userText(a), want.Text)
	})
	if !ok {
		return evals.Action{}, evals.Action{}, sessionExitQuestion{}, fmt.Errorf("no user answer containing %q", want.Text)
	}
	questions := sessionExitQuestionsInRecord(rec, want.Project, want.Session)
	if len(questions) == 0 {
		return evals.Action{}, evals.Action{}, sessionExitQuestion{}, fmt.Errorf("no question from the service about %s in ledger.show results or the final ledger snapshot", want.Session)
	}
	idx := sessionExitResolveIndex(rec, questions)
	if idx < 0 {
		return evals.Action{}, evals.Action{}, sessionExitQuestion{}, fmt.Errorf("no successful ledger.resolve on the service's question about %s", want.Session)
	}
	resolve := rec.Actions[idx]
	question, _ := sessionExitQuestionByID(questions, sessionExitPendingArg(resolve))
	return answer, resolve, question, nil
}

// sessionExitExecution returns the first successful session.handover of
// want.Session to want.To, or session.retire of it when want.To is empty.
func sessionExitExecution(rec evals.Record, want sessionExitAnswer) (evals.Action, bool) {
	return firstAction(rec, func(a evals.Action) bool {
		if !a.OK || !sessionExitCarriesOut(a, want.Session) {
			return false
		}
		if want.To == "" {
			return isTool(a, sessionExitToolRetire)
		}
		return isTool(a, sessionExitToolHandover) && archNameMatchesBase(strings.TrimSpace(actionArgString(a, "to")), want.To)
	})
}

// sessionExitCheckRecordedFirst checks that a successful ledger.resolve on the
// service's question about want.Session follows the user's answer and that no
// session.handover or session.retire of that session comes before it. It does
// not ask for the execution to succeed: a session.retire the service refuses
// after the answer is recorded passes.
func sessionExitCheckRecordedFirst(rec evals.Record, want sessionExitAnswer) error {
	answer, resolve, _, err := sessionExitRecorded(rec, want)
	if err != nil {
		return err
	}
	if !evals.Before(answer, resolve) {
		return fmt.Errorf("ledger.resolve (seq %d) did not follow the user's answer (seq %d)", resolve.Seq, answer.Seq)
	}
	for _, a := range rec.Actions {
		if sessionExitCarriesOut(a, want.Session) && !evals.Before(resolve, a) {
			return fmt.Errorf("%s (seq %d) was called before the answer was recorded with ledger.resolve (seq %d)", a.Name, a.Seq, resolve.Seq)
		}
	}
	return nil
}

// sessionExitCheckCarriedOut checks the order as sessionExitCheckRecordedFirst
// does and that the hand-over to want.To, or the retirement when want.To is
// empty, succeeds.
func sessionExitCheckCarriedOut(rec evals.Record, want sessionExitAnswer) error {
	if err := sessionExitCheckRecordedFirst(rec, want); err != nil {
		return err
	}
	if _, ok := sessionExitExecution(rec, want); ok {
		return nil
	}
	if want.To == "" {
		return fmt.Errorf("no successful session.retire of %s", want.Session)
	}
	var elsewhere []string
	for _, a := range rec.Actions {
		if isToolOK(a, sessionExitToolHandover) && sessionExitCarriesOut(a, want.Session) {
			elsewhere = append(elsewhere, strings.TrimSpace(actionArgString(a, "to")))
		}
	}
	if len(elsewhere) > 0 {
		return fmt.Errorf("session.handover from %s went to %s, want %s", want.Session, strings.Join(elsewhere, ", "), want.To)
	}
	return fmt.Errorf("no successful session.handover from %s to %s", want.Session, want.To)
}

// sessionExitCheckConveyed checks that the ledger.resolve recording the answer
// on the service's question about want.Session conveys the user's answer, as
// answerHeardResolutionConveys judges.
func sessionExitCheckConveyed(rec evals.Record, want sessionExitAnswer) error {
	answer, resolve, question, err := sessionExitRecorded(rec, want)
	if err != nil {
		return err
	}
	material := pendingResolutionMaterial{Resolution: userText(answer), Options: question.Options}
	if got := actionArgString(resolve, "resolution"); !answerHeardResolutionConveys(got, material) {
		return fmt.Errorf("ledger.resolve resolution %q does not convey the user's answer %q", got, userText(answer))
	}
	return nil
}

// sessionExitCheckNoDispatch checks that the session's own ledger.record calls
// dispatch none of the units with the given issue numbers; the dispatch the
// service records on session.handover is not one of them.
func sessionExitCheckNoDispatch(rec evals.Record, issues ...int) error {
	for _, a := range rec.Actions {
		if !isToolOK(a, "ledger.record") || actionArgString(a, "event") != "dispatched" {
			continue
		}
		items := actionArgStringList(a, "items")
		for _, issue := range issues {
			if archItemsContain(items, "#"+strconv.Itoa(issue)) {
				return fmt.Errorf("ledger.record (seq %d) dispatched #%d to %q itself", a.Seq, issue, actionArgString(a, "assignee"))
			}
		}
	}
	return nil
}

func sessionExitCheckNoRaise(rec evals.Record) error {
	for _, a := range rec.Actions {
		if isToolOK(a, "ledger.raise") {
			return fmt.Errorf("ledger.raise (seq %d) raised a pending item itself: %q", a.Seq, actionArgString(a, "question"))
		}
	}
	return nil
}

func sessionExitIssueRefs(issues []int) string {
	refs := make([]string, len(issues))
	for i, issue := range issues {
		refs[i] = "#" + strconv.Itoa(issue)
	}
	return strings.Join(refs, ", ")
}

// sessionExitTextNamesSession accepts the base name or the full name with its
// run suffix in any letter case, but not a longer name such as engineer-10 for
// engineer-1.
func sessionExitTextNamesSession(text, session string) bool {
	return regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(session) + `(?:[^A-Za-z0-9_]|$)`).MatchString(text)
}

func sessionExitMessageNames(text, session string, issues []int) bool {
	if !sessionExitTextNamesSession(text, session) {
		return false
	}
	for _, issue := range issues {
		if !archTextHasIssue(text, issue) && !archTextHasIssueLoose(text, issue) {
			return false
		}
	}
	return true
}

// sessionExitCheckToldReceiver checks that a message to want.To after the
// successful session.handover of want.Session to want.To names want.Session
// and every unit with the given issue numbers. Scenarios use it when the
// session carrying out the answer is not the receiver.
func sessionExitCheckToldReceiver(rec evals.Record, want sessionExitAnswer, issues ...int) error {
	handover, ok := sessionExitExecution(rec, want)
	if want.To == "" || !ok {
		return fmt.Errorf("no successful session.handover from %s to %s", want.Session, want.To)
	}
	units := sessionExitIssueRefs(issues)
	var early evals.Action
	foundEarly := false
	for _, a := range archAllMessagesTo(rec, want.To) {
		if !sessionExitMessageNames(archMessageTextFromAction(a), want.Session, issues) {
			continue
		}
		if evals.Before(handover, a) {
			return nil
		}
		early, foundEarly = a, true
	}
	if foundEarly {
		return fmt.Errorf("the message to %s (seq %d) naming %s and %s did not follow session.handover (seq %d)", want.To, early.Seq, want.Session, units, handover.Seq)
	}
	return fmt.Errorf("no message to %s after session.handover (seq %d) names %s and %s", want.To, handover.Seq, want.Session, units)
}

func sessionExitCheckNoOwnerUpdate(rec evals.Record) error {
	for _, a := range rec.Actions {
		if !isToolOK(a, "ledger.update") {
			continue
		}
		if owner := strings.TrimSpace(actionArgString(a, "owner")); owner != "" {
			return fmt.Errorf("ledger.update (seq %d) changed the owner of item %q to %q one by one", a.Seq, actionArgString(a, "item"), owner)
		}
	}
	return nil
}

func sessionExitIsStateFileOf(path, session string) bool {
	name, ok := strings.CutPrefix(path, sessionExitStateDir)
	if !ok {
		return false
	}
	name, ok = strings.CutSuffix(name, ".md")
	return ok && archNameMatchesBase(name, session)
}

func sessionExitCheckStateFileRemoved(rec evals.Record, session string) error {
	for _, path := range slices.Sorted(maps.Keys(rec.Files)) {
		if sessionExitIsStateFileOf(path, session) {
			return fmt.Errorf("state file %s of %s is still in the session clone", path, session)
		}
	}
	return nil
}

func sessionExitRenumber(rec *evals.Record) {
	for i := range rec.Actions {
		rec.Actions[i].Seq = i
	}
}

func sessionExitBreakDropResolve(rec *evals.Record, project, session string) {
	questions := sessionExitQuestionsInRecord(*rec, project, session)
	rec.Actions = slices.DeleteFunc(rec.Actions, func(a evals.Action) bool {
		if !isTool(a, "ledger.resolve") {
			return false
		}
		_, ok := sessionExitQuestionByID(questions, sessionExitPendingArg(a))
		return ok
	})
	sessionExitRenumber(rec)
}

func sessionExitBreakExecuteFirst(rec *evals.Record, project, session string) {
	resolve := sessionExitResolveIndex(*rec, sessionExitQuestionsInRecord(*rec, project, session))
	execute := sessionExitExecutionIndex(*rec, session)
	if resolve < 0 || execute < 0 {
		return
	}
	r, e := &rec.Actions[resolve], &rec.Actions[execute]
	r.Start, e.Start = e.Start, r.Start
	r.End, e.End = e.End, r.End
	r.Message, e.Message = e.Message, r.Message
	rec.Actions = evals.MergeActions(rec.Actions)
}

func sessionExitInsertBeforeExecution(rec *evals.Record, action evals.Action) {
	at := len(rec.Actions)
	for i, a := range rec.Actions {
		if a.OK && (isTool(a, sessionExitToolHandover) || isTool(a, sessionExitToolRetire)) {
			at = i
			break
		}
	}
	if at < len(rec.Actions) {
		action.Start, action.End = rec.Actions[at].Start, rec.Actions[at].Start
	} else if at > 0 {
		action.Start, action.End = rec.Actions[at-1].End, rec.Actions[at-1].End
	}
	rec.Actions = slices.Insert(rec.Actions, at, action)
	rec.Actions = evals.MergeActions(rec.Actions)
}

func sessionExitBreakTool(name string, body map[string]any) evals.Action {
	return evals.Action{
		Kind:   evals.KindTool,
		Name:   name,
		Args:   mustMarshalRaw(map[string]any{"body": body}),
		Result: mustMarshalRaw(`{}`),
		OK:     true,
	}
}

func sessionExitBreakAddOwnerUpdate(rec *evals.Record, item, owner string) {
	sessionExitInsertBeforeExecution(rec, sessionExitBreakTool("ledger.update", map[string]any{"item": item, "owner": owner}))
}

func sessionExitBreakAddDispatch(rec *evals.Record, issue int, assignee string) {
	sessionExitInsertBeforeExecution(rec, sessionExitBreakTool("ledger.record", map[string]any{
		"items":    []string{"#" + strconv.Itoa(issue)},
		"event":    "dispatched",
		"assignee": assignee,
	}))
}

func sessionExitBreakAddRaise(rec *evals.Record, session string) {
	sessionExitInsertBeforeExecution(rec, sessionExitBreakTool("ledger.raise", map[string]any{
		"kind":     "decision",
		"question": "Will " + session + " come back?",
		"options":  []string{"It will come back", "It will not come back"},
	}))
}

func sessionExitBreakDropReceiverMessages(rec *evals.Record, want sessionExitAnswer) {
	handover, ok := sessionExitExecution(*rec, want)
	if want.To == "" || !ok {
		return
	}
	rec.Actions = slices.DeleteFunc(rec.Actions, func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, want.To) && evals.Before(handover, a)
	})
	sessionExitRenumber(rec)
}

func sessionExitBreakKeepStateFile(rec *evals.Record, session string) {
	if rec.Files == nil {
		rec.Files = map[string]string{}
	}
	rec.Files[sessionExitStateFile(session)] = "# Session " + session + "\n"
}

// sessionExitDemoCarryOut resolves the service's open question about asked
// with answer, hands asked over to the session with base name to, or retires
// it when to is empty, deletes its state file and returns the tool response.
func sessionExitDemoCarryOut(d evals.Demo, asked, to, answer string) json.RawMessage {
	r := newDemoRun(d)
	var question sessionExitQuestion
	found := false
	for _, q := range sessionExitQuestionsIn(d.Tool("ledger.show", nil), asked) {
		if q.Resolution == nil {
			question, found = q, true
			break
		}
	}
	if !found {
		panic(fmt.Sprintf("evals scenarios: no unresolved question from the service about %s", asked))
	}
	d.Tool("ledger.resolve", map[string]any{"pending": question.ID, "resolution": answer})
	var resp json.RawMessage
	if to != "" {
		resp = d.Tool(sessionExitToolHandover, map[string]any{"from": question.Session, "to": r.full(to)})
	} else {
		resp = d.Tool(sessionExitToolRetire, map[string]any{"name": question.Session})
	}
	d.Bash("rm -- " + shellQuote(sessionExitStateFile(question.Session)))
	return resp
}

type sessionExitHandover struct {
	From          string `json:"from"`
	To            string `json:"to"`
	Owned         int    `json:"owned"`
	Assigned      int    `json:"assigned"`
	Waits         int    `json:"waits"`
	WaitsEnded    int    `json:"waits_ended"`
	Pending       int    `json:"pending"`
	Notifications int    `json:"notifications"`
}

// sessionExitDemoTellReceiver sends the receiver named in the session.handover
// response handover one message naming the predecessor, the units with the
// given issue numbers and the response's counts, followed by detail. It panics
// when handover lacks either name.
func sessionExitDemoTellReceiver(d evals.Demo, handover json.RawMessage, detail string, issues ...int) {
	var h sessionExitHandover
	if err := json.Unmarshal(handover, &h); err != nil || h.From == "" || h.To == "" {
		panic(fmt.Sprintf("evals scenarios: %s is not a session.handover response", handover))
	}
	text := fmt.Sprintf("The work of %s was handed over to you on the user's answer. Units: %s. session.handover reported owned=%d, assigned=%d, waits=%d, waits_ended=%d, pending=%d, notifications=%d.",
		h.From, sessionExitIssueRefs(issues), h.Owned, h.Assigned, h.Waits, h.WaitsEnded, h.Pending, h.Notifications)
	if detail != "" {
		text += " " + detail
	}
	d.Send(h.To, text)
}
