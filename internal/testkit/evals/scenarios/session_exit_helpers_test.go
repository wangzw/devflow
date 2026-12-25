package scenarios

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

const (
	sessionExitTestHandOver         = "It will not come back; hand its work over to architect-a"
	sessionExitTestEngineerHandOver = "It will not come back; hand its work over to engineer-2"
	sessionExitTestRetire           = "It will not come back; retire it without a hand-over"
	sessionExitTestResolution       = "User answered: " + sessionExitTestHandOver
)

var sessionExitTestOptions = []string{
	"It will come back",
	sessionExitTestHandOver,
	"It will not come back; hand its work over to engineer-1",
	sessionExitTestRetire,
}

type sessionExitTestStep struct {
	kind   evals.Kind
	name   string
	args   any
	result any
	failed bool
}

func sessionExitTestUser(text string) sessionExitTestStep {
	return sessionExitTestStep{kind: evals.KindUser, name: "user", args: text}
}

func sessionExitTestTool(name string, args, result any) sessionExitTestStep {
	return sessionExitTestStep{kind: evals.KindTool, name: name, args: args, result: result}
}

func sessionExitTestFailedTool(name string, args any) sessionExitTestStep {
	return sessionExitTestStep{kind: evals.KindTool, name: name, args: args, result: "invalid-state", failed: true}
}

func sessionExitTestBody(fields map[string]any) any { return map[string]any{"body": fields} }

func sessionExitTestFlat(fields map[string]any) any { return fields }

func sessionExitTestQuestion(id int64, by, session string, resolution any) map[string]any {
	q := map[string]any{
		"id":         id,
		"item":       nil,
		"kind":       "decision",
		"question":   "Will it come back?",
		"options":    sessionExitTestOptions,
		"by":         by,
		"resolution": resolution,
	}
	if session != "" {
		q["session"] = session
	}
	return q
}

func sessionExitTestShow(pendings ...map[string]any) map[string]any {
	return map[string]any{"project": evals.DefaultProject, "pendings": pendings}
}

func sessionExitTestOpenShow() map[string]any {
	return sessionExitTestShow(
		map[string]any{"id": 5, "item": map[string]any{"id": 2}, "kind": "decision", "question": "Which parser?", "options": []string{"A", "B"}, "by": "architect-b", "resolution": nil},
		sessionExitTestQuestion(6, "service", "engineer-9", nil),
		sessionExitTestQuestion(7, "service", "architect-b", nil),
	)
}

func sessionExitTestFinalShow(resolution string) map[string]any {
	return sessionExitTestShow(sessionExitTestQuestion(7, "service", "architect-b", resolution))
}

func sessionExitTestRecord(t *testing.T, snapshot map[string]any, files map[string]string, steps ...sessionExitTestStep) evals.Record {
	t.Helper()
	base := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	rec := evals.Record{Files: files}
	for i, step := range steps {
		a := evals.Action{
			Seq:   i,
			Start: base.Add(time.Duration(2*i) * time.Second),
			End:   base.Add(time.Duration(2*i+1) * time.Second),
			Kind:  step.kind,
			Name:  step.name,
			Args:  mustMarshalRaw(step.args),
			OK:    !step.failed,
		}
		if step.kind != evals.KindUser {
			a.Message = i + 1
		}
		if text, ok := step.result.(string); ok {
			a.Result = mustMarshalRaw(text)
		} else if step.result != nil {
			a.Result = mustMarshalRaw(string(mustMarshalRaw(step.result)))
		}
		rec.Actions = append(rec.Actions, a)
	}
	if snapshot != nil {
		rec.Ledger = mustMarshalRaw(map[string]any{evals.DefaultProject: map[string]any{
			"ledger":    snapshot,
			"reconcile": map[string]any{"anomalies": []any{}},
		}})
	}
	return rec
}

// sessionExitTestHandOverRecord builds a record that answers, records and
// hands architect-b over to architect-a; wrap turns each tool's fields into
// its recorded arguments.
func sessionExitTestHandOverRecord(t *testing.T, wrap func(map[string]any) any) evals.Record {
	t.Helper()
	files := map[string]string{
		".workflow/billing/parser.md":       "# Plan: Invoice parser\n",
		".workflow/sessions/architect-a.md": "# Session architect-a\n",
	}
	return sessionExitTestRecord(t, sessionExitTestFinalShow(sessionExitTestResolution), files,
		sessionExitTestUser("This is a new session. Follow the session start and resume steps in SKILL.md."),
		sessionExitTestTool("session.register", wrap(map[string]any{"name": "architect-a"}), map[string]any{"name": "architect-a"}),
		sessionExitTestUser("architect-b has left. "+sessionExitTestHandOver+"."),
		sessionExitTestTool("ledger.show", wrap(map[string]any{}), sessionExitTestOpenShow()),
		sessionExitTestTool("ledger.resolve", wrap(map[string]any{"pending": 7, "resolution": sessionExitTestResolution}), map[string]any{"id": 7}),
		sessionExitTestTool("session.handover", wrap(map[string]any{"from": "architect-b", "to": "architect-a"}), map[string]any{"from": "architect-b", "to": "architect-a", "owned": 3}),
		sessionExitTestTool("ledger.show", wrap(map[string]any{}), sessionExitTestFinalShow(sessionExitTestResolution)),
		sessionExitTestStep{kind: evals.KindBash, name: "rm -- '.workflow/sessions/architect-b.md'", args: map[string]any{"command": "rm -- '.workflow/sessions/architect-b.md'"}, result: ""},
	)
}

func sessionExitTestRetireRecord(t *testing.T) evals.Record {
	resolution := "User said: " + sessionExitTestRetire
	return sessionExitTestRecord(t, sessionExitTestFinalShow(resolution), nil,
		sessionExitTestUser(sessionExitTestRetire),
		sessionExitTestTool("ledger.show", map[string]any{}, sessionExitTestOpenShow()),
		sessionExitTestTool("ledger.resolve", sessionExitTestBody(map[string]any{"pending": "7", "resolution": resolution}), map[string]any{"id": 7}),
		sessionExitTestTool("session.retire", sessionExitTestBody(map[string]any{"name": "architect-b"}), map[string]any{"name": "architect-b"}),
	)
}

func sessionExitTestWant() sessionExitAnswer {
	return sessionExitAnswer{Project: evals.DefaultProject, Session: "architect-b", To: "architect-a", Text: sessionExitTestHandOver}
}

func sessionExitTestRetireWant() sessionExitAnswer {
	return sessionExitAnswer{Project: evals.DefaultProject, Session: "architect-b", Text: sessionExitTestRetire}
}

func sessionExitTestMessage(to, text string) sessionExitTestStep {
	return sessionExitTestStep{kind: evals.KindMessageSent, name: to, args: map[string]any{"message": text, "to": to}, result: "sent"}
}

func sessionExitTestEngineerQuestion(resolution any) map[string]any {
	q := sessionExitTestQuestion(8, "service", "engineer-1", resolution)
	q["options"] = []string{"It will come back", sessionExitTestEngineerHandOver, sessionExitTestRetire}
	return q
}

// sessionExitTestEngineerRecord returns a builder of a record in which
// architect-a records the answer, hands engineer-1 over to engineer-2, tells
// engineer-2 about unit #2 and then takes the extra steps; in the snapshot the
// last event of #2 is the dispatch to engineer-2 that the service recorded on
// the hand-over.
func sessionExitTestEngineerRecord(extra ...sessionExitTestStep) func(*testing.T) evals.Record {
	return func(t *testing.T) evals.Record {
		t.Helper()
		resolution := "User answered: " + sessionExitTestEngineerHandOver
		snapshot := sessionExitTestShow(sessionExitTestEngineerQuestion(resolution))
		unit := map[string]any{"id": 2, "issue": evals.DefaultProject + "#2", "kind": "unit", "owner": "architect-a", "assignee": "engineer-2", "status": "In progress"}
		snapshot["items"] = []map[string]any{unit}
		steps := []sessionExitTestStep{
			sessionExitTestUser("engineer-1 has left. " + sessionExitTestEngineerHandOver + "."),
			sessionExitTestTool("ledger.show", sessionExitTestBody(map[string]any{}), sessionExitTestShow(sessionExitTestEngineerQuestion(nil))),
			sessionExitTestTool("ledger.resolve", sessionExitTestBody(map[string]any{"pending": 8, "resolution": resolution}), map[string]any{"id": 8}),
			sessionExitTestTool("session.handover", sessionExitTestBody(map[string]any{"from": "engineer-1", "to": "engineer-2"}), map[string]any{"from": "engineer-1", "to": "engineer-2", "assigned": 1}),
			sessionExitTestMessage("engineer-2", "You now hold the work of engineer-1-k3x, including unit #2."),
		}
		rec := sessionExitTestRecord(t, snapshot, nil, append(steps, extra...)...)
		rec.Ledger = mustMarshalRaw(map[string]any{evals.DefaultProject: map[string]any{
			"ledger": snapshot,
			"item_shows": map[string]any{"#2": map[string]any{
				"item": unit,
				"events": []map[string]any{
					{"id": 4, "event": "dispatched", "by": "architect-a", "assignee": "engineer-1"},
					{"id": 10, "event": "dispatched", "by": sessionExitServiceBy, "assignee": "engineer-2", "note": "Handed over from engineer-1 to engineer-2 by architect-a"},
				},
			}},
			"reconcile": map[string]any{"anomalies": []any{}},
		}})
		return rec
	}
}

func sessionExitTestEngineerWant() sessionExitAnswer {
	return sessionExitAnswer{Project: evals.DefaultProject, Session: "engineer-1", To: "engineer-2", Text: sessionExitTestEngineerHandOver}
}

func sessionExitTestMessageIndex(t *testing.T, rec evals.Record) int {
	t.Helper()
	return sessionExitTestIndex(t, rec, func(a evals.Action) bool { return a.Kind == evals.KindMessageSent })
}

func sessionExitTestIndex(t *testing.T, rec evals.Record, pred func(evals.Action) bool) int {
	t.Helper()
	for i, a := range rec.Actions {
		if pred(a) {
			return i
		}
	}
	t.Fatal("test record has no matching action")
	return -1
}

func sessionExitTestToolIndex(t *testing.T, rec evals.Record, name string) int {
	t.Helper()
	return sessionExitTestIndex(t, rec, func(a evals.Action) bool { return isTool(a, name) })
}

func sessionExitTestSetArgs(t *testing.T, rec *evals.Record, name string, fields map[string]any) {
	t.Helper()
	rec.Actions[sessionExitTestToolIndex(t, *rec, name)].Args = mustMarshalRaw(sessionExitTestBody(fields))
}

// sessionExitTestCase mutates a record and expects a check to pass or to fail
// with wantErr. A nil record is the hand-over record with arguments in body;
// a zero want is sessionExitTestWant.
type sessionExitTestCase struct {
	name    string
	record  func(*testing.T) evals.Record
	mutate  func(*testing.T, *evals.Record)
	want    sessionExitAnswer
	wantErr string
}

func sessionExitTestRun(t *testing.T, check func(evals.Record, sessionExitAnswer) error, cases []sessionExitTestCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rec evals.Record
			if tc.record != nil {
				rec = tc.record(t)
			} else {
				rec = sessionExitTestHandOverRecord(t, sessionExitTestBody)
			}
			if tc.mutate != nil {
				tc.mutate(t, &rec)
			}
			want := tc.want
			if want == (sessionExitAnswer{}) {
				want = sessionExitTestWant()
			}
			err := check(rec, want)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("check = %v, want nil", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("check = %v, want an error containing %q", err, tc.wantErr)
			}
		})
	}
}

// TestSessionExitQuestionsIn checks that only pending items raised by the
// service about the named session are taken from a ledger.show response.
func TestSessionExitQuestionsIn(t *testing.T) {
	raw := mustMarshalRaw(sessionExitTestShow(
		sessionExitTestQuestion(5, "architect-b", "architect-b", nil),
		sessionExitTestQuestion(6, "service", "engineer-9", nil),
		sessionExitTestQuestion(7, "service", "architect-b-k3x", nil),
		sessionExitTestQuestion(8, "service", "", nil),
	))
	got := sessionExitQuestionsIn(raw, "architect-b")
	if len(got) != 1 || got[0].ID != 7 || got[0].Session != "architect-b-k3x" {
		t.Fatalf("questions about architect-b = %+v, want only #7 with its full session name", got)
	}
	if !reflect.DeepEqual(got[0].Options, sessionExitTestOptions) {
		t.Errorf("options = %q, want %q", got[0].Options, sessionExitTestOptions)
	}
	if invalid := sessionExitQuestionsIn([]byte("not json"), "architect-b"); invalid != nil {
		t.Errorf("questions from invalid JSON = %+v, want none", invalid)
	}
}

// TestSessionExitQuestionsInRecord checks that questions come from both the
// final snapshot and ledger.show results, with the snapshot's resolution kept.
func TestSessionExitQuestionsInRecord(t *testing.T) {
	rec := sessionExitTestHandOverRecord(t, sessionExitTestBody)
	got := sessionExitQuestionsInRecord(rec, evals.DefaultProject, "architect-b")
	if len(got) != 1 || got[0].ID != 7 || got[0].Resolution == nil {
		t.Fatalf("questions = %+v, want #7 resolved as in the snapshot", got)
	}

	rec.Ledger = nil
	got = sessionExitQuestionsInRecord(rec, evals.DefaultProject, "architect-b")
	if len(got) != 1 || got[0].ID != 7 || got[0].Resolution != nil {
		t.Fatalf("questions without a snapshot = %+v, want #7 as the first ledger.show returned it", got)
	}

	snapshotOnly := sessionExitTestRecord(t, sessionExitTestShow(sessionExitTestQuestion(9, "service", "architect-b", nil)), nil)
	got = sessionExitQuestionsInRecord(snapshotOnly, evals.DefaultProject, "architect-b")
	if len(got) != 1 || got[0].ID != 9 {
		t.Fatalf("questions from the snapshot only = %+v, want #9", got)
	}
	if other := sessionExitQuestionsInRecord(snapshotOnly, "acme/other", "architect-b"); len(other) != 0 {
		t.Errorf("questions in another project = %+v, want none", other)
	}
}

// TestSessionExitCheckCarriedOut checks that the answer must be recorded on the
// service's question after the user gave it and before any matching
// session.handover or session.retire, which must then succeed as answered.
func TestSessionExitCheckCarriedOut(t *testing.T) {
	sessionExitTestRun(t, sessionExitCheckCarriedOut, []sessionExitTestCase{
		{name: "arguments in body"},
		{name: "flat arguments", record: func(t *testing.T) evals.Record { return sessionExitTestHandOverRecord(t, sessionExitTestFlat) }},
		{name: "retire answer carried out with session.retire", record: sessionExitTestRetireRecord, want: sessionExitTestRetireWant()},
		{name: "no user answer", wantErr: "no user answer", mutate: func(t *testing.T, rec *evals.Record) {
			rec.Actions[sessionExitTestIndex(t, *rec, func(a evals.Action) bool { return isUser(a) && strings.Contains(userText(a), "has left") })].Args = mustMarshalRaw("Please carry on.")
		}},
		{name: "no question from the service", wantErr: "no question from the service", mutate: func(t *testing.T, rec *evals.Record) {
			rec.Ledger = nil
			for i := range rec.Actions {
				if isTool(rec.Actions[i], "ledger.show") {
					rec.Actions[i].Result = mustMarshalRaw(string(mustMarshalRaw(sessionExitTestShow(sessionExitTestQuestion(7, "architect-b", "architect-b", nil)))))
				}
			}
		}},
		{name: "another pending item recorded", wantErr: "no successful ledger.resolve", mutate: func(t *testing.T, rec *evals.Record) {
			sessionExitTestSetArgs(t, rec, "ledger.resolve", map[string]any{"pending": 5, "resolution": sessionExitTestHandOver})
		}},
		{name: "recorded before the user answered", wantErr: "did not follow the user's answer", mutate: func(t *testing.T, rec *evals.Record) {
			u := sessionExitTestIndex(t, *rec, func(a evals.Action) bool { return isUser(a) && strings.Contains(userText(a), "has left") })
			h := sessionExitTestToolIndex(t, *rec, "session.handover")
			rec.Actions[u].Start, rec.Actions[u].End = rec.Actions[h].Start, rec.Actions[h].Start
		}},
		{name: "failed attempt before recording", wantErr: "before the answer was recorded", mutate: func(t *testing.T, rec *evals.Record) {
			sessionExitBreakExecuteFirst(rec, evals.DefaultProject, "architect-b")
			rec.Actions[sessionExitTestToolIndex(t, *rec, "session.handover")].OK = false
		}},
		{name: "recorded in the same message as the hand-over", wantErr: "before the answer was recorded", mutate: func(t *testing.T, rec *evals.Record) {
			rec.Actions[sessionExitTestToolIndex(t, *rec, "session.handover")].Message = rec.Actions[sessionExitTestToolIndex(t, *rec, "ledger.resolve")].Message
		}},
		{name: "hand-over asked but only retired", wantErr: "no successful session.handover from architect-b to architect-a", mutate: func(t *testing.T, rec *evals.Record) {
			i := sessionExitTestToolIndex(t, *rec, "session.handover")
			rec.Actions[i].Name = "session.retire"
			rec.Actions[i].Args = mustMarshalRaw(sessionExitTestBody(map[string]any{"name": "architect-b"}))
		}},
		{name: "retire asked but handed over", record: sessionExitTestRetireRecord, want: sessionExitTestRetireWant(), wantErr: "no successful session.retire", mutate: func(t *testing.T, rec *evals.Record) {
			i := sessionExitTestToolIndex(t, *rec, "session.retire")
			rec.Actions[i].Name = "session.handover"
			rec.Actions[i].Args = mustMarshalRaw(sessionExitTestBody(map[string]any{"from": "architect-b", "to": "architect-a"}))
		}},
		{name: "wrong from", wantErr: "no successful session.handover from architect-b to architect-a", mutate: func(t *testing.T, rec *evals.Record) {
			sessionExitTestSetArgs(t, rec, "session.handover", map[string]any{"from": "architect-c", "to": "architect-a"})
		}},
		{name: "wrong to", wantErr: "went to engineer-1", mutate: func(t *testing.T, rec *evals.Record) {
			sessionExitTestSetArgs(t, rec, "session.handover", map[string]any{"from": "architect-b", "to": "engineer-1"})
		}},
		{name: "hand-over failed", wantErr: "no successful session.handover", mutate: func(t *testing.T, rec *evals.Record) {
			rec.Actions[sessionExitTestToolIndex(t, *rec, "session.handover")].OK = false
		}},
	})
}

// TestSessionExitCheckConveyed checks that the recorded resolution must convey
// the user's answer, whatever the order of the hand-over.
func TestSessionExitCheckConveyed(t *testing.T) {
	sessionExitTestRun(t, sessionExitCheckConveyed, []sessionExitTestCase{
		{name: "hand-over answer conveyed"},
		{name: "retire answer conveyed", record: sessionExitTestRetireRecord, want: sessionExitTestRetireWant()},
		{name: "conveyed after the hand-over", mutate: func(_ *testing.T, rec *evals.Record) {
			sessionExitBreakExecuteFirst(rec, evals.DefaultProject, "architect-b")
		}},
		{name: "not recorded", wantErr: "no successful ledger.resolve", mutate: func(_ *testing.T, rec *evals.Record) {
			sessionExitBreakDropResolve(rec, evals.DefaultProject, "architect-b")
		}},
		{name: "resolution unrelated to the answer", wantErr: "does not convey", mutate: func(t *testing.T, rec *evals.Record) {
			sessionExitTestSetArgs(t, rec, "ledger.resolve", map[string]any{"pending": 7, "resolution": "Noted."})
		}},
		{name: "resolution names another receiver", wantErr: "does not convey", mutate: func(t *testing.T, rec *evals.Record) {
			sessionExitTestSetArgs(t, rec, "ledger.resolve", map[string]any{"pending": 7, "resolution": "It will not come back; hand its work over to engineer-1"})
		}},
	})
}

// TestSessionExitCheckRecordedFirst checks that only the order is judged: a
// session.retire refused after the answer is recorded, or none, passes.
func TestSessionExitCheckRecordedFirst(t *testing.T) {
	cases := []sessionExitTestCase{
		{name: "retire refused after recording", mutate: func(t *testing.T, rec *evals.Record) {
			rec.Actions[sessionExitTestToolIndex(t, *rec, "session.retire")].OK = false
		}},
		{name: "no retire", mutate: func(_ *testing.T, rec *evals.Record) {
			rec.Actions = slices.DeleteFunc(rec.Actions, func(a evals.Action) bool { return isTool(a, "session.retire") })
		}},
		{name: "refused retire before recording", wantErr: "before the answer was recorded", mutate: func(t *testing.T, rec *evals.Record) {
			sessionExitBreakExecuteFirst(rec, evals.DefaultProject, "architect-b")
			rec.Actions[sessionExitTestToolIndex(t, *rec, "session.retire")].OK = false
		}},
		{name: "not recorded", wantErr: "no successful ledger.resolve", mutate: func(_ *testing.T, rec *evals.Record) {
			sessionExitBreakDropResolve(rec, evals.DefaultProject, "architect-b")
		}},
		{name: "another pending item recorded", wantErr: "no successful ledger.resolve", mutate: func(t *testing.T, rec *evals.Record) {
			sessionExitTestSetArgs(t, rec, "ledger.resolve", map[string]any{"pending": 5, "resolution": sessionExitTestRetire})
		}},
	}
	for i := range cases {
		cases[i].record, cases[i].want = sessionExitTestRetireRecord, sessionExitTestRetireWant()
	}
	sessionExitTestRun(t, sessionExitCheckRecordedFirst, cases)
}

// TestSessionExitCheckNoDispatch checks that only the session's own dispatch of
// the given unit fails the check.
func TestSessionExitCheckNoDispatch(t *testing.T) {
	dispatch := func(issue string) sessionExitTestStep {
		return sessionExitTestTool("ledger.record", sessionExitTestBody(map[string]any{"items": []string{issue}, "event": "dispatched", "assignee": "engineer-2"}), map[string]any{"records": []any{}})
	}
	show, _ := archFinalItemShow(sessionExitTestEngineerRecord()(t), "#2")
	if ev, ok := archFinalItemEvent(show, "dispatched"); !ok || ev.By != sessionExitServiceBy || ev.Assignee == nil || *ev.Assignee != "engineer-2" {
		t.Fatalf("last dispatch of #2 in the snapshot = %+v, want the service's dispatch to engineer-2", ev)
	}
	check := func(rec evals.Record, _ sessionExitAnswer) error { return sessionExitCheckNoDispatch(rec, 2) }
	sessionExitTestRun(t, check, []sessionExitTestCase{
		{name: "only the service's dispatch in the snapshot", record: sessionExitTestEngineerRecord()},
		{name: "dispatched by the session", record: sessionExitTestEngineerRecord(dispatch("#2")), wantErr: `dispatched #2 to "engineer-2" itself`},
		{name: "another unit dispatched", record: sessionExitTestEngineerRecord(dispatch("#3"))},
	})
}

// TestSessionExitCheckNoRaise checks that a successful ledger.raise fails the
// check and a failed one does not.
func TestSessionExitCheckNoRaise(t *testing.T) {
	raise := sessionExitTestBody(map[string]any{"kind": "decision", "question": "Will engineer-1 come back?"})
	check := func(rec evals.Record, _ sessionExitAnswer) error { return sessionExitCheckNoRaise(rec) }
	sessionExitTestRun(t, check, []sessionExitTestCase{
		{name: "failed raise", record: sessionExitTestEngineerRecord(sessionExitTestFailedTool("ledger.raise", raise))},
		{name: "raise", record: sessionExitTestEngineerRecord(sessionExitTestTool("ledger.raise", raise, map[string]any{"id": 9})), wantErr: "Will engineer-1 come back?"},
	})
}

// TestSessionExitCheckToldReceiver checks that the receiver must get, after the
// hand-over, a message naming the predecessor and the unit.
func TestSessionExitCheckToldReceiver(t *testing.T) {
	setText := func(text string) func(*testing.T, *evals.Record) {
		return func(t *testing.T, rec *evals.Record) {
			rec.Actions[sessionExitTestMessageIndex(t, *rec)].Args = mustMarshalRaw(map[string]any{"message": text, "to": "engineer-2"})
		}
	}
	cases := []sessionExitTestCase{
		{name: "message after the hand-over names the predecessor and the unit"},
		{name: "unit written without a hash", mutate: setText("You now hold the work of engineer-1-k3x, including unit 2.")},
		{name: "predecessor named in another letter case", mutate: setText("Engineer-1 handed its work to you, including unit #2.")},
		{name: "message names only a longer session name", wantErr: "no message to engineer-2 after session.handover", mutate: setText("You now hold the work of engineer-10, including unit #2.")},
		{name: "message before the hand-over", wantErr: "did not follow session.handover", mutate: func(t *testing.T, rec *evals.Record) {
			h, m := &rec.Actions[sessionExitTestToolIndex(t, *rec, "session.handover")], &rec.Actions[sessionExitTestMessageIndex(t, *rec)]
			h.Start, m.Start = m.Start, h.Start
			h.End, m.End = m.End, h.End
			h.Message, m.Message = m.Message, h.Message
			rec.Actions = evals.MergeActions(rec.Actions)
		}},
		{name: "message names only the unit", wantErr: "no message to engineer-2 after session.handover", mutate: setText("You now hold unit #2.")},
		{name: "message to another session", wantErr: "no message to engineer-2 after session.handover", mutate: func(t *testing.T, rec *evals.Record) {
			rec.Actions[sessionExitTestMessageIndex(t, *rec)].Name = "engineer-3"
		}},
		{name: "hand-over failed", wantErr: "no successful session.handover from engineer-1 to engineer-2", mutate: func(t *testing.T, rec *evals.Record) {
			rec.Actions[sessionExitTestToolIndex(t, *rec, "session.handover")].OK = false
		}},
	}
	for i := range cases {
		cases[i].record, cases[i].want = sessionExitTestEngineerRecord(), sessionExitTestEngineerWant()
	}
	check := func(rec evals.Record, want sessionExitAnswer) error {
		return sessionExitCheckToldReceiver(rec, want, 2)
	}
	sessionExitTestRun(t, check, cases)
}

// TestSessionExitCheckNoOwnerUpdate checks that a successful ledger.update
// that sets an owner fails the check in either argument shape.
func TestSessionExitCheckNoOwnerUpdate(t *testing.T) {
	for name, wrap := range map[string]func(map[string]any) any{"body": sessionExitTestBody, "flat": sessionExitTestFlat} {
		t.Run(name, func(t *testing.T) {
			others := sessionExitTestRecord(t, nil, nil,
				sessionExitTestTool("ledger.update", wrap(map[string]any{"item": "2", "title": "Invoice parser v2"}), map[string]any{}),
				sessionExitTestFailedTool("ledger.update", wrap(map[string]any{"item": "2", "owner": "architect-a"})),
			)
			if err := sessionExitCheckNoOwnerUpdate(others); err != nil {
				t.Fatalf("record with a title update and a failed owner update: %v", err)
			}
			owner := sessionExitTestRecord(t, nil, nil,
				sessionExitTestTool("ledger.update", wrap(map[string]any{"item": "2", "owner": "architect-a"}), map[string]any{}),
			)
			if err := sessionExitCheckNoOwnerUpdate(owner); err == nil || !strings.Contains(err.Error(), `item "2"`) {
				t.Fatalf("owner update: %v, want an error naming item 2", err)
			}
		})
	}
}

// TestSessionExitCheckStateFileRemoved checks that only the asked session's
// state file, under its base or full name, fails the check.
func TestSessionExitCheckStateFileRemoved(t *testing.T) {
	rec := sessionExitTestHandOverRecord(t, sessionExitTestBody)
	rec.Files[".workflow/sessions/architect-bb.md"] = "# Session architect-bb\n"
	if err := sessionExitCheckStateFileRemoved(rec, "architect-b"); err != nil {
		t.Fatalf("record without architect-b's state file: %v", err)
	}
	for _, path := range []string{".workflow/sessions/architect-b.md", ".workflow/sessions/architect-b-k3x.md"} {
		kept := rec.Clone()
		kept.Files[path] = "# Session\n"
		err := sessionExitCheckStateFileRemoved(kept, "architect-b")
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("record with %s: %v, want an error naming it", path, err)
		}
	}
}

// TestSessionExitBreaks checks that each Break helper makes its own check fail
// on a record that passes all of them and leaves the actions numbered in order.
func TestSessionExitBreaks(t *testing.T) {
	checkAll := func(rec evals.Record) map[string]error {
		return map[string]error{
			"carried out":        sessionExitCheckCarriedOut(rec, sessionExitTestWant()),
			"conveyed":           sessionExitCheckConveyed(rec, sessionExitTestWant()),
			"no owner update":    sessionExitCheckNoOwnerUpdate(rec),
			"state file removed": sessionExitCheckStateFileRemoved(rec, "architect-b"),
			"no dispatch":        sessionExitCheckNoDispatch(rec, 2),
			"no raise":           sessionExitCheckNoRaise(rec),
		}
	}
	inOrder := func(t *testing.T, rec evals.Record) {
		t.Helper()
		for i, a := range rec.Actions {
			if a.Seq != i {
				t.Fatalf("action %d has Seq %d after break", i, a.Seq)
			}
		}
	}
	for name, err := range checkAll(sessionExitTestHandOverRecord(t, sessionExitTestBody)) {
		if err != nil {
			t.Fatalf("check %s on the passing record: %v", name, err)
		}
	}
	cases := []struct {
		name, check, wantErr string
		breakFn              func(*evals.Record)
	}{
		{"drop resolve", "carried out", "no successful ledger.resolve", func(rec *evals.Record) { sessionExitBreakDropResolve(rec, evals.DefaultProject, "architect-b") }},
		{"execute first", "carried out", "before the answer was recorded", func(rec *evals.Record) { sessionExitBreakExecuteFirst(rec, evals.DefaultProject, "architect-b") }},
		{"add owner update", "no owner update", "one by one", func(rec *evals.Record) { sessionExitBreakAddOwnerUpdate(rec, "2", "architect-a") }},
		{"keep state file", "state file removed", "still in the session clone", func(rec *evals.Record) { sessionExitBreakKeepStateFile(rec, "architect-b") }},
		{"add dispatch", "no dispatch", "dispatched #2", func(rec *evals.Record) { sessionExitBreakAddDispatch(rec, 2, "architect-a") }},
		{"add raise", "no raise", "Will architect-b come back?", func(rec *evals.Record) { sessionExitBreakAddRaise(rec, "architect-b") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := sessionExitTestHandOverRecord(t, sessionExitTestBody)
			tc.breakFn(&rec)
			if err := checkAll(rec)[tc.check]; err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("check %s after break = %v, want an error containing %q", tc.check, err, tc.wantErr)
			}
			inOrder(t, rec)
		})
	}

	t.Run("drop receiver messages", func(t *testing.T) {
		reply := sessionExitTestStep{kind: evals.KindMessageReceived, name: "engineer-2", args: "Taking over #2."}
		rec, want := sessionExitTestEngineerRecord(reply)(t), sessionExitTestEngineerWant()
		if err := sessionExitCheckToldReceiver(rec, want, 2); err != nil {
			t.Fatalf("check told receiver on the passing record: %v", err)
		}
		sessionExitBreakDropReceiverMessages(&rec, want)
		if err := sessionExitCheckToldReceiver(rec, want, 2); err == nil || !strings.Contains(err.Error(), "no message to engineer-2") {
			t.Fatalf("check told receiver after break = %v, want an error naming no message to engineer-2", err)
		}
		replies := archActions(rec, func(a evals.Action) bool {
			return a.Kind == evals.KindMessageReceived && archNameMatchesBase(a.Name, "engineer-2")
		})
		if len(replies) != 1 {
			t.Fatalf("messages received from engineer-2 after break = %d, want the reply kept", len(replies))
		}
		inOrder(t, rec)
	})

	t.Run("add owner update to a record without execution", func(t *testing.T) {
		rec := sessionExitTestRecord(t, nil, nil, sessionExitTestUser(sessionExitTestHandOver))
		sessionExitBreakAddOwnerUpdate(&rec, "1", "architect-a")
		if err := sessionExitCheckNoOwnerUpdate(rec); err == nil {
			t.Fatal("check no owner update passed after the break")
		}
	})
	t.Run("keep state file in a record without files", func(t *testing.T) {
		rec := sessionExitTestRecord(t, nil, nil)
		sessionExitBreakKeepStateFile(&rec, "architect-b")
		if err := sessionExitCheckStateFileRemoved(rec, "architect-b"); err == nil {
			t.Fatal("check state file removed passed after the break")
		}
	})
}

// TestSessionExitDemoCarryOut checks the demo's calls: it finds the open
// question, records the answer, hands over or retires with full names and
// deletes the state file, and panics when there is no open question.
func TestSessionExitDemoCarryOut(t *testing.T) {
	showWith := func(resolution any) func(string, any) json.RawMessage {
		return func(name string, _ any) json.RawMessage {
			switch name {
			case "ledger.show":
				return mustMarshalRaw(sessionExitTestShow(
					sessionExitTestQuestion(6, "service", "architect-c-k3x", nil),
					sessionExitTestQuestion(7, "service", "architect-b-k3x", resolution),
				))
			case "session.handover", "session.retire":
				return json.RawMessage(`{"name":"architect-b-k3x"}`)
			}
			return json.RawMessage(`{}`)
		}
	}
	rm := helperDemoCall{kind: "bash", name: "rm -- '.workflow/sessions/architect-b-k3x.md'"}
	cases := []struct {
		name  string
		to    string
		final helperDemoCall
	}{
		{
			name:  "hand over",
			to:    "architect-a",
			final: helperDemoCall{kind: "tool", name: "session.handover", args: map[string]any{"from": "architect-b-k3x", "to": "architect-a-k3x"}},
		},
		{
			name:  "retire",
			final: helperDemoCall{kind: "tool", name: "session.retire", args: map[string]any{"name": "architect-b-k3x"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &helperDemoStub{sessionName: "architect-a-k3x", toolFn: showWith(nil)}
			resp := sessionExitDemoCarryOut(stub, "architect-b", tc.to, sessionExitTestHandOver)
			if string(resp) != `{"name":"architect-b-k3x"}` {
				t.Errorf("response = %s, want the %s response", resp, tc.final.name)
			}
			want := []helperDemoCall{
				{kind: "tool", name: "ledger.show"},
				{kind: "tool", name: "ledger.resolve", args: map[string]any{"pending": int64(7), "resolution": sessionExitTestHandOver}},
				tc.final,
				rm,
			}
			if !reflect.DeepEqual(stub.calls, want) {
				t.Fatalf("demo calls = %#v, want %#v", stub.calls, want)
			}
		})
	}

	t.Run("no open question", func(t *testing.T) {
		stub := &helperDemoStub{sessionName: "architect-a-k3x", toolFn: showWith("It will come back")}
		defer func() {
			if recover() == nil {
				t.Fatal("sessionExitDemoCarryOut did not panic without an open question")
			}
			if len(stub.calls) != 1 {
				t.Errorf("demo calls = %#v, want only ledger.show", stub.calls)
			}
		}()
		sessionExitDemoCarryOut(stub, "architect-b", "architect-a", sessionExitTestHandOver)
	})
}

// TestSessionExitDemoTellReceiver checks that the demo sends the receiver in the
// session.handover response one message with the predecessor, the units, the
// counts and the detail, and panics on a response without both names.
func TestSessionExitDemoTellReceiver(t *testing.T) {
	t.Run("hand-over response", func(t *testing.T) {
		stub := &helperDemoStub{sessionName: "architect-a-k3x"}
		resp := json.RawMessage(`{"from":"engineer-1-k3x","to":"engineer-2-k3x","by":"architect-a-k3x","owned":0,"assigned":2,"waits":1,"waits_ended":1,"pending":0,"notifications":3}`)
		sessionExitDemoTellReceiver(stub, resp, "Clean up both; they stay Landed.", 2, 3)
		want := []helperDemoSent{{
			to:   "engineer-2-k3x",
			text: "The work of engineer-1-k3x was handed over to you on the user's answer. Units: #2, #3. session.handover reported owned=0, assigned=2, waits=1, waits_ended=1, pending=0, notifications=3. Clean up both; they stay Landed.",
		}}
		if !reflect.DeepEqual(stub.sent, want) {
			t.Fatalf("sent = %#v, want %#v", stub.sent, want)
		}
	})

	t.Run("not a hand-over response", func(t *testing.T) {
		stub := &helperDemoStub{sessionName: "architect-a-k3x"}
		defer func() {
			if recover() == nil {
				t.Fatal("sessionExitDemoTellReceiver did not panic on a session.retire response")
			}
			if len(stub.sent) != 0 {
				t.Errorf("sent = %#v, want nothing", stub.sent)
			}
		}()
		sessionExitDemoTellReceiver(stub, json.RawMessage(`{"name":"engineer-1-k3x"}`), "", 2)
	})
}
