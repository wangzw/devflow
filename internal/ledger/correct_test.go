package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type corrBeforeDoc struct {
	Reason     *string             `json:"reason"`
	Causes     *[]causeJSON        `json:"causes"`
	Note       *string             `json:"note"`
	OccurredAt json.RawMessage     `json:"occurred_at"`
	Base       *string             `json:"base"`
	Metrics    map[string]*float64 `json:"metrics"`
	Question   *string             `json:"question"`
	Choice     *string             `json:"choice"`
}

var corrNextStepTerms = []string{
	"next step", "next", "please", "should", "suggest", "retry", "ought",
	"try", "consider", "recommend", "you can", "need to",
}

var corrNextStepPattern = func() *regexp.Regexp {
	quoted := make([]string, len(corrNextStepTerms))
	for i, term := range corrNextStepTerms {
		quoted[i] = regexp.QuoteMeta(term)
	}
	return regexp.MustCompile(`(?i)\b(?:` + strings.Join(quoted, "|") + `)\b`)
}()

func corrRequireDetail(t *testing.T, label, detail string, want ...string) {
	t.Helper()
	if strings.TrimSpace(detail) == "" {
		t.Errorf("%s: error detail is empty", label)
		return
	}
	for _, part := range want {
		if !strings.Contains(detail, part) {
			t.Errorf("%s: error detail %q does not contain %q", label, detail, part)
		}
	}
	if term := corrNextStepPattern.FindString(detail); term != "" {
		t.Errorf("%s: error detail %q contains next-step wording %q", label, detail, term)
	}
}

func (e *recEnv) correct(as string, args any) toolResult {
	e.t.Helper()
	return e.f.call(e.t, as, "correct", args)
}

func (e *recEnv) correctOK(as string, args any) ledgerCorrectOutput {
	e.t.Helper()
	res := e.correct(as, args)
	if res.Status != http.StatusOK || res.Code != "" {
		e.t.Fatalf("ledger.correct status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(res.Body, &raw); err != nil {
		e.t.Fatalf("decoding ledger.correct response object %s: %v", res.Body, err)
	}
	if len(raw) != 1 {
		e.t.Fatalf("ledger.correct response has %d fields, want only event or decision: %s", len(raw), res.Body)
	}
	var out ledgerCorrectOutput
	if err := json.Unmarshal(res.Body, &out); err != nil {
		e.t.Fatalf("decoding ledger.correct response %s: %v", res.Body, err)
	}
	if out.Event == nil && out.Decision == nil {
		e.t.Fatalf("ledger.correct returned neither event nor decision: %s", res.Body)
	}
	return out
}

func (e *recEnv) correctFail(as string, args any, want apperr.Code) string {
	e.t.Helper()
	return corrRequireError(e.t, e.correct(as, args), want)
}

func corrRequireError(t *testing.T, res toolResult, want apperr.Code) string {
	t.Helper()
	if res.Status < 400 {
		t.Fatalf("ledger.correct status = %d, want an error; body = %s", res.Status, res.Body)
	}
	if res.Code != want {
		t.Fatalf("ledger.correct error code = %q, want %q; status = %d; body = %s", res.Code, want, res.Status, res.Body)
	}
	if status := apperr.Status(want); res.Status != status {
		t.Fatalf("ledger.correct status = %d, want %d for code %q", res.Status, status, want)
	}
	var problem struct {
		Type   string `json:"type"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(res.Body, &problem); err != nil {
		t.Fatalf("decoding problem %s: %v", res.Body, err)
	}
	return problem.Detail
}

func (e *recEnv) userDecision(as string, item ItemID, project, question, choice string) DecisionID {
	e.t.Helper()
	args := map[string]any{"source": "user", "question": question, "choice": choice}
	if item != 0 {
		args["item"] = strconv.Itoa(int(item))
	}
	if project != "" {
		args["project"] = project
	}
	res := e.f.call(e.t, as, "decide", args)
	if res.Status != http.StatusOK || res.Code != "" {
		e.t.Fatalf("ledger.decide status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
	var out struct {
		ID DecisionID `json:"id"`
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		e.t.Fatalf("decoding ledger.decide response %s: %v", res.Body, err)
	}
	return out.ID
}

func corrRows(t *testing.T, f *fixture) []correctionRow {
	t.Helper()
	var rows []correctionRow
	if err := f.db.Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("loading corrections: %v", err)
	}
	return rows
}

func corrLatest(t *testing.T, f *fixture) (correctionRow, corrBeforeDoc, map[string]bool) {
	t.Helper()
	rows := corrRows(t, f)
	if len(rows) == 0 {
		t.Fatal("no corrections recorded")
	}
	row := rows[len(rows)-1]
	var doc corrBeforeDoc
	if err := json.Unmarshal([]byte(row.Before), &doc); err != nil {
		t.Fatalf("decoding correction before %q: %v", row.Before, err)
	}
	keys := make(map[string]bool)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(row.Before), &raw); err != nil {
		t.Fatalf("decoding correction before keys %q: %v", row.Before, err)
	}
	for name := range raw {
		keys[name] = true
	}
	return row, doc, keys
}

func corrRequireKeys(t *testing.T, raw string, want ...string) {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		t.Fatalf("decoding JSON object %q: %v", raw, err)
	}
	if len(obj) != len(want) {
		t.Fatalf("JSON keys of %s = %d, want %v", raw, len(obj), want)
	}
	for _, key := range want {
		if _, ok := obj[key]; !ok {
			t.Errorf("JSON %s lacks key %q; want %v", raw, key, want)
		}
	}
}

func corrRequireEventCorrection(
	t *testing.T,
	row correctionRow,
	project external.ProjectID,
	event EventID,
	at time.Time,
	by session.SessionID,
	why string,
) {
	t.Helper()
	if row.ProjectID != project {
		t.Errorf("correction project = %d, want %d", row.ProjectID, project)
	}
	if row.EventID == nil || *row.EventID != event || row.DecisionID != nil {
		t.Errorf("correction targets = {event:%v decision:%v}, want event %d", row.EventID, row.DecisionID, event)
	}
	if !row.At.Equal(at) {
		t.Errorf("correction at = %v, want %v", row.At, at)
	}
	if writeSessionValue(row.By) != by {
		t.Errorf("correction by = %d, want %d", writeSessionValue(row.By), by)
	}
	if row.Why != why {
		t.Errorf("correction why = %q, want %q", row.Why, why)
	}
}

func corrRequireDecisionCorrection(
	t *testing.T,
	row correctionRow,
	project external.ProjectID,
	decision DecisionID,
	at time.Time,
	by session.SessionID,
	why string,
) {
	t.Helper()
	if row.ProjectID != project {
		t.Errorf("correction project = %d, want %d", row.ProjectID, project)
	}
	if row.DecisionID == nil || *row.DecisionID != decision || row.EventID != nil {
		t.Errorf("correction targets = {event:%v decision:%v}, want decision %d", row.EventID, row.DecisionID, decision)
	}
	if !row.At.Equal(at) {
		t.Errorf("correction at = %v, want %v", row.At, at)
	}
	if writeSessionValue(row.By) != by {
		t.Errorf("correction by = %d, want %d", writeSessionValue(row.By), by)
	}
	if row.Why != why {
		t.Errorf("correction why = %q, want %q", row.Why, why)
	}
}

func corrFields(t *testing.T, data string) []string {
	t.Helper()
	var doc struct {
		Fields []string `json:"fields"`
	}
	if err := json.Unmarshal([]byte(data), &doc); err != nil {
		t.Fatalf("decoding change data %q: %v", data, err)
	}
	return doc.Fields
}

func corrRequireSingleChange(
	t *testing.T,
	e *recEnv,
	baseline int64,
	kind string,
	project external.ProjectID,
	item ItemID,
	ref int64,
	fields []string,
	at time.Time,
	by session.SessionID,
) changeRow {
	t.Helper()
	rows := e.changes(baseline)
	if len(rows) != 1 {
		t.Fatalf("changes after correction = %d, want 1: %+v", len(rows), rows)
	}
	row := rows[0]
	corrRequireKeys(t, row.Data, "fields")
	if row.Kind != kind {
		t.Errorf("change kind = %q, want %q", row.Kind, kind)
	}
	if row.ProjectID != project {
		t.Errorf("change project = %d, want %d", row.ProjectID, project)
	}
	if loadItemIDValue(row.ItemID) != item {
		t.Errorf("change item = %d, want %d", loadItemIDValue(row.ItemID), item)
	}
	if row.Ref == nil || *row.Ref != ref {
		t.Errorf("change ref = %v, want %d", row.Ref, ref)
	}
	if !row.At.Equal(at) {
		t.Errorf("change at = %v, want %v", row.At, at)
	}
	if writeSessionValue(row.By) != by {
		t.Errorf("change by = %d, want %d", writeSessionValue(row.By), by)
	}
	if got := corrFields(t, row.Data); !slices.Equal(got, fields) {
		t.Errorf("change fields = %v, want %v", got, fields)
	}
	return row
}

func corrAddMetric(t *testing.T, e *recEnv, project external.ProjectID, item ItemID, event EventID, name string, value float64, at time.Time) {
	t.Helper()
	itemValue := item
	eventValue := event
	row := metricRow{
		ProjectID: project,
		ItemID:    &itemValue,
		EventID:   &eventValue,
		Name:      name,
		Value:     value,
		At:        at,
	}
	if err := e.f.db.Create(&row).Error; err != nil {
		t.Fatalf("creating metric %q: %v", name, err)
	}
}

func corrDecisions(t *testing.T, e *recEnv, f Filter) []Decision {
	t.Helper()
	var out []Decision
	err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var readErr error
		out, readErr = e.f.svc.Decisions(tx, f)
		return readErr
	})
	if err != nil {
		t.Fatalf("loading decisions: %v", err)
	}
	return out
}

func corrFindDecision(t *testing.T, e *recEnv, id DecisionID) Decision {
	t.Helper()
	for _, decision := range corrDecisions(t, e, Filter{}) {
		if decision.ID == id {
			return decision
		}
	}
	t.Fatalf("decision %d not found", id)
	return Decision{}
}

func corrEventRow(t *testing.T, e *recEnv, id EventID) eventRow {
	t.Helper()
	var rows []eventRow
	recMust(t, e.f.db.Where("id = ?", id).Limit(1).Find(&rows).Error, "loading event row")
	if len(rows) != 1 {
		t.Fatalf("event %d has %d rows", id, len(rows))
	}
	return rows[0]
}

func corrDecisionRow(t *testing.T, e *recEnv, id DecisionID) decisionRow {
	t.Helper()
	var rows []decisionRow
	recMust(t, e.f.db.Where("id = ?", id).Limit(1).Find(&rows).Error, "loading decision row")
	if len(rows) != 1 {
		t.Fatalf("decision %d has %d rows", id, len(rows))
	}
	return rows[0]
}

func corrUserDecision(
	t *testing.T,
	e *recEnv,
	as string,
	item ItemID,
	question, choice string,
	options []string,
	reason, undo string,
) DecisionID {
	t.Helper()
	args := map[string]any{"source": "user", "question": question, "choice": choice}
	if item != 0 {
		args["item"] = strconv.Itoa(int(item))
	}
	if options != nil {
		args["options"] = options
	}
	if reason != "" {
		args["reason"] = reason
	}
	if undo != "" {
		args["undo"] = undo
	}
	res := e.f.call(t, as, "decide", args)
	if res.Status != http.StatusOK || res.Code != "" {
		t.Fatalf("ledger.decide status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
	var out struct {
		ID DecisionID `json:"id"`
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatalf("decoding ledger.decide response %s: %v", res.Body, err)
	}
	return out.ID
}

func corrLoadDependencies(t *testing.T, e *recEnv, id ItemID) []Dependency {
	t.Helper()
	var out []Dependency
	err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var readErr error
		out, readErr = e.f.svc.Dependencies(tx, id)
		return readErr
	})
	if err != nil {
		t.Fatalf("loading dependencies of item %d: %v", id, err)
	}
	return out
}

func corrString(s string) *string { return &s }

func corrInt64(v int64) *int64 { return &v }

func corrFloat(v float64) *float64 { return &v }

func corrBeforeTime(t *testing.T, raw json.RawMessage) time.Time {
	t.Helper()
	if len(raw) == 0 || string(raw) == "null" {
		return time.Time{}
	}
	var parsed time.Time
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("decoding before time %s: %v", raw, err)
	}
	return parsed
}

// TestCorrectParametersValidation covers every invalid argument row of ledger.correct.
func TestCorrectParametersValidation(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	name := "architect-a"
	sid := e.session(name)
	e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)
	created := e.events(unit)[0].ID
	target := e.event(name, newEvent{Item: unit, Event: EventApproved, Commit: recFullC1, Reason: "old"})
	later := e.event(name, newEvent{Item: unit, Event: EventCompleted})
	deleted := e.event(name, newEvent{Item: unit, Event: EventApproved, Commit: recFullC2})
	e.deleteEvent(deleted, sid, "wrong")
	serviceEvent := e.event("", newEvent{Item: unit, Event: EventLanded, Commit: recFullC1})
	noteRequired := make(map[Event]EventID)
	for _, ev := range []Event{EventReplanned, EventReturned, EventUnboarded, EventWithdrawn, EventReopened} {
		noteRequired[ev] = e.event(name, newEvent{Item: unit, Event: ev, Note: "reason text"})
	}
	noteRequired[EventSubmitted] = e.event(name, newEvent{Item: unit, Event: EventSubmitted, Note: "text"})
	submittedWithCommit := e.event(name, newEvent{Item: unit, Event: EventSubmitted, Commit: recFullC1})
	dispatched := e.event(name, newEvent{Item: unit, Event: EventDispatched})
	replanned := noteRequired[EventReplanned]
	if dispatched == 0 || replanned == 0 || submittedWithCommit == 0 {
		t.Fatal("missing fixture event")
	}
	returned := noteRequired[EventReturned]
	decisionUser := e.userDecision(name, unit, "", "What?", "A")
	decRes := e.f.call(t, name, "decide", map[string]any{
		"question": "Question?", "options": []string{"A", "B"}, "choice": "A", "reason": "why", "undo": "undo",
	})
	if decRes.Status != http.StatusOK {
		t.Fatalf("decide session decision: %d %s", decRes.Status, decRes.Body)
	}
	var sessionDecision struct {
		ID DecisionID `json:"id"`
	}
	if err := json.Unmarshal(decRes.Body, &sessionDecision); err != nil {
		t.Fatalf("decoding session decision: %v", err)
	}
	before := dbtest.Dump(t, e.f.db)

	fail := func(label string, args any, want apperr.Code, detailParts ...string) {
		t.Helper()
		detail := e.correctFail(name, args, want)
		corrRequireDetail(t, label, detail, detailParts...)
	}
	eventArgs := func(event EventID, fields map[string]any) map[string]any {
		args := map[string]any{"event": int64(event), "why": "fix"}
		for k, v := range fields {
			args[k] = v
		}
		return args
	}
	decisionArgs := func(decision DecisionID, fields map[string]any) map[string]any {
		args := map[string]any{"decision": int64(decision), "why": "fix"}
		for k, v := range fields {
			args[k] = v
		}
		return args
	}

	fail("both event and decision", map[string]any{"event": int64(target), "decision": int64(decisionUser), "why": "fix", "reason": "x"}, apperr.InvalidArgument, "event", "decision")
	fail("neither event nor decision", map[string]any{"why": "fix", "reason": "x"}, apperr.InvalidArgument, "event", "decision")
	fail("event id zero", eventArgs(0, map[string]any{"reason": "x"}), apperr.InvalidArgument, "event", "greater than zero", "0")
	fail("decision id negative", map[string]any{"decision": int64(-1), "why": "fix", "question": "q"}, apperr.InvalidArgument, "decision", "greater than zero", "-1")
	fail("why empty", map[string]any{"event": int64(target), "why": "  ", "reason": "x"}, apperr.InvalidArgument, "required", "why")
	fail("why missing", map[string]any{"event": int64(target), "reason": "x"}, apperr.InvalidArgument, "required", "why")
	fail("no content field", map[string]any{"event": int64(target), "why": "fix"}, apperr.InvalidArgument, "at least one field")
	fail("decision no content field", map[string]any{"decision": int64(decisionUser), "why": "fix"}, apperr.InvalidArgument, "at least one field")
	fail("event nonexistent", eventArgs(999999, map[string]any{"reason": "x"}), apperr.NotFound, "event", "999999", "does not exist")
	fail("event deleted", eventArgs(deleted, map[string]any{"reason": "x"}), apperr.InvalidArgument, "event", fmt.Sprint(deleted), "deleted")
	fail("decision nonexistent", decisionArgs(999999, map[string]any{"question": "q"}), apperr.NotFound, "decision", "999999", "does not exist")
	fail("decision source session", decisionArgs(sessionDecision.ID, map[string]any{"question": "q"}), apperr.InvalidArgument, "decision", fmt.Sprint(sessionDecision.ID), "user")
	for _, field := range []string{"causes", "note", "occurred_at", "base", "metrics"} {
		var value any
		switch field {
		case "causes":
			value = []ledgerCauseInput{}
		case "note":
			value = ""
		case "occurred_at":
			value = ""
		case "base":
			value = ""
		case "metrics":
			value = []ledgerCorrectMetric{}
		}
		fail("service event "+field, eventArgs(serviceEvent, map[string]any{field: value}), apperr.InvalidArgument,
			"event", fmt.Sprint(serviceEvent), "service", "reason")
	}
	fail("event writes question", eventArgs(target, map[string]any{"question": "q"}), apperr.InvalidArgument, "question", "choice", "decision")
	fail("event writes choice", eventArgs(target, map[string]any{"choice": "c"}), apperr.InvalidArgument, "question", "choice", "decision")
	fail("event writes empty question", eventArgs(target, map[string]any{"question": ""}), apperr.InvalidArgument, "question", "choice", "decision")
	fail("event writes empty choice", eventArgs(target, map[string]any{"choice": ""}), apperr.InvalidArgument, "question", "choice", "decision")
	for _, field := range []string{"reason", "causes", "note", "occurred_at", "base", "metrics"} {
		var value any
		switch field {
		case "reason":
			value = "r"
		case "causes":
			value = []ledgerCauseInput{}
		case "note":
			value = "n"
		case "occurred_at":
			value = ""
		case "base":
			value = ""
		case "metrics":
			value = []ledgerCorrectMetric{}
		}
		fail("decision writes "+field, decisionArgs(decisionUser, map[string]any{field: value}), apperr.InvalidArgument, field, "event")
	}
	fail("decision writes empty reason", decisionArgs(decisionUser, map[string]any{"reason": ""}), apperr.InvalidArgument, "reason", "event")
	fail("decision writes empty note", decisionArgs(decisionUser, map[string]any{"note": ""}), apperr.InvalidArgument, "note", "event")
	for _, ev := range []Event{EventReplanned, EventReturned, EventUnboarded, EventWithdrawn, EventReopened, EventSubmitted} {
		fail("clear required note "+string(ev), eventArgs(noteRequired[ev], map[string]any{"note": ""}), apperr.InvalidArgument,
			"note", string(ev), fmt.Sprint(noteRequired[ev]))
		fail("clear required note whitespace "+string(ev), eventArgs(noteRequired[ev], map[string]any{"note": "  \t"}), apperr.InvalidArgument,
			"note", string(ev), fmt.Sprint(noteRequired[ev]))
	}
	fail("clear user decision question", decisionArgs(decisionUser, map[string]any{"question": ""}), apperr.InvalidArgument, "question", "empty")
	fail("clear user decision question whitespace", decisionArgs(decisionUser, map[string]any{"question": " \t"}), apperr.InvalidArgument, "question", "empty")
	fail("clear user decision choice", decisionArgs(decisionUser, map[string]any{"choice": ""}), apperr.InvalidArgument, "choice", "empty")
	fail("occurred_at parse failure", eventArgs(target, map[string]any{"occurred_at": "not-a-time"}), apperr.InvalidArgument, "occurred_at", "RFC 3339", "not-a-time")
	fail("occurred_at no timezone", eventArgs(target, map[string]any{"occurred_at": "2026-01-02T02:00:00"}), apperr.InvalidArgument, "occurred_at", "RFC 3339", "2026-01-02T02:00:00")
	fail("occurred_at later than registration", eventArgs(target, map[string]any{"occurred_at": "2026-01-02T04:00:00Z"}), apperr.InvalidArgument, "occurred_at", "recording time")
	fail("base on approved event", eventArgs(target, map[string]any{"base": "abcdef1"}), apperr.InvalidArgument, "base", "submitted", "commit", "land record")
	fail("base on submitted without commit", eventArgs(noteRequired[EventSubmitted], map[string]any{"base": "abcdef1"}), apperr.InvalidArgument, "base", "submitted", "commit", "land record")
	fail("clear base on approved event", eventArgs(target, map[string]any{"base": ""}), apperr.InvalidArgument, "base", "submitted", "commit", "land record")
	fail("clear base on submitted without commit", eventArgs(noteRequired[EventSubmitted], map[string]any{"base": ""}), apperr.InvalidArgument, "base", "submitted", "commit", "land record")
	fail("base bad hex", eventArgs(submittedWithCommit, map[string]any{"base": "nothex1"}), apperr.InvalidArgument, "base", "hexadecimal", "nothex1")
	fail("base too short", eventArgs(submittedWithCommit, map[string]any{"base": "abc12"}), apperr.InvalidArgument, "base", "hexadecimal", "abc12")
	fail("cause self", eventArgs(target, map[string]any{"causes": []ledgerCauseInput{reportedCause("event", int64(target))}}), apperr.InvalidArgument, "cause", "event", fmt.Sprint(target), "itself")
	fail("cause later event", eventArgs(target, map[string]any{"causes": []ledgerCauseInput{reportedCause("event", int64(later))}}), apperr.InvalidArgument, "cause", "event", fmt.Sprint(later), "after")
	fail("cause bad kind", eventArgs(target, map[string]any{"causes": []ledgerCauseInput{reportedCause("item", 1)}}), apperr.InvalidArgument, "cause", "kind", "item")
	fail("cause missing event", eventArgs(target, map[string]any{"causes": []ledgerCauseInput{reportedCause("event", 999999)}}), apperr.NotFound, "cause", "event", "999999", "does not exist")
	fail("cause deleted event", eventArgs(target, map[string]any{"causes": []ledgerCauseInput{reportedCause("event", int64(deleted))}}), apperr.NotFound, "cause", "event", fmt.Sprint(deleted), "deleted")
	fail("cause missing decision", eventArgs(target, map[string]any{"causes": []ledgerCauseInput{reportedCause("decision", 999999)}}), apperr.NotFound, "cause", "decision", "999999", "does not exist")
	fail("cause missing pending", eventArgs(target, map[string]any{"causes": []ledgerCauseInput{reportedCause("pending", 999999)}}), apperr.NotFound, "cause", "pending", "999999", "does not exist")

	fail("metric empty name", eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "", Value: corrFloat(1)}}}), apperr.InvalidArgument, "metric", "name", "lowercase")
	fail("metric invalid name", eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "Tokens", Value: corrFloat(1)}}}), apperr.InvalidArgument, "metric", "Tokens", "lowercase")
	fail("metric duplicate name", eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "tokens", Value: corrFloat(1)}, {Name: "tokens", Value: corrFloat(2)}}}), apperr.InvalidArgument, "metric", "tokens", "repeated")
	fail("metric negative", eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "latency", Value: corrFloat(-1)}}}), apperr.InvalidArgument, "metric", "latency", "negative")
	fail("metric missing value", eventArgs(target, map[string]any{"metrics": []any{map[string]any{"name": "latency"}}}), apperr.InvalidArgument, "metric", "missing", "value")
	for _, name := range []string{"target-ci", "plan-work-items", "plan-longest-chain", "plan-first-batch"} {
		fail("metric reserved "+name, eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: name, Value: corrFloat(1)}}}), apperr.InvalidArgument, "metric", name, "service")
		fail("metric reserved removal "+name, eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: name}}}), apperr.InvalidArgument, "metric", name, "service")
	}
	fail("tokens negative", eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "tokens", Value: corrFloat(-1)}}}), apperr.InvalidArgument, "tokens", "negative")
	fail("tokens fractional", eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "tokens", Value: corrFloat(1.5)}}}), apperr.InvalidArgument, "tokens", "integer")
	fail("plan-declared-items wrong event", eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "plan-declared-items", Value: corrFloat(1)}}}), apperr.InvalidArgument, "plan-declared-items", "approved")
	fail("plan-declared-items below minimum", eventArgs(dispatched, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "plan-declared-items", Value: corrFloat(0)}}}), apperr.InvalidArgument, "plan-declared-items", "at least 1")
	fail("plan-declared-items fractional", eventArgs(dispatched, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "plan-declared-items", Value: corrFloat(1.5)}}}), apperr.InvalidArgument, "plan-declared-items", "integer")
	fail("plan-code-lines wrong event", eventArgs(returned, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "plan-code-lines", Value: corrFloat(1)}}}), apperr.InvalidArgument, "plan-code-lines", "returned")
	fail("plan-code-lines fractional", eventArgs(replanned, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "plan-code-lines", Value: corrFloat(1.5)}}}), apperr.InvalidArgument, "plan-code-lines", "integer")
	fail("plan-files wrong event", eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "plan-files", Value: corrFloat(1)}}}), apperr.InvalidArgument, "plan-files", "approved")
	fail("plan-files fractional", eventArgs(replanned, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "plan-files", Value: corrFloat(1.5)}}}), apperr.InvalidArgument, "plan-files", "integer")
	fail("returned-items wrong event", eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "returned-items", Value: corrFloat(1)}}}), apperr.InvalidArgument, "returned-items", "approved")
	fail("returned-items below minimum", eventArgs(returned, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "returned-items", Value: corrFloat(0)}}}), apperr.InvalidArgument, "returned-items", "at least 1")
	fail("returned-items fractional", eventArgs(returned, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "returned-items", Value: corrFloat(1.5)}}}), apperr.InvalidArgument, "returned-items", "integer")
	fail("handled-items wrong event", eventArgs(target, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "handled-items", Value: corrFloat(1)}}}), apperr.InvalidArgument, "handled-items", "approved")
	fail("handled-items fractional", eventArgs(submittedWithCommit, map[string]any{"metrics": []ledgerCorrectMetric{{Name: "handled-items", Value: corrFloat(1.5)}}}), apperr.InvalidArgument, "handled-items", "integer")

	unknownTop := map[string]any{"event": int64(target), "why": "fix", "reason": "x", "bogus": true}
	// Request binding refuses unknown members before the handler runs, so these
	// refusals carry the invalid-argument code without a detail.
	e.correctFail(name, unknownTop, apperr.InvalidArgument)
	unknownMetric := eventArgs(target, map[string]any{"metrics": []any{map[string]any{"name": "tokens", "value": 1, "extra": true}}})
	e.correctFail(name, unknownMetric, apperr.InvalidArgument)
	unknownCause := eventArgs(target, map[string]any{"causes": []any{map[string]any{"kind": "event", "id": int64(created), "extra": true}}})
	e.correctFail(name, unknownCause, apperr.InvalidArgument)
	if after := dbtest.Dump(t, e.f.db); after != before {
		t.Fatalf("failed calls changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestCorrectEventReason checks changing, clearing and repeating a reason.
func TestCorrectEventReason(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	event := e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Reason: "old reason"})
	itemBefore := e.loadItem(unit)
	eventsBefore := e.events(unit)
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()

	out := e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "fix reason", "reason": "new reason"})
	if out.Event == nil || out.Event.ID != int64(event) || out.Event.Reason != "new reason" || out.Event.Note != "" ||
		out.Event.Event != EventApproved || len(out.Event.Corrections) != 1 ||
		!out.Event.Corrections[0].At.Equal(at) || out.Event.Corrections[0].By != "architect-a" ||
		out.Event.Corrections[0].Why != "fix reason" ||
		string(out.Event.Corrections[0].Before["reason"]) != `"old reason"` {
		t.Fatalf("corrected event response = %+v, want event %d with reason and correction", out.Event, event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if got := reportedLatestByID(t, e.f, unit, event); got.Reason != "new reason" {
		t.Fatalf("reason = %q, want new reason", got.Reason)
	}
	row, before, _ := corrLatest(t, e.f)
	corrRequireEventCorrection(t, row, e.project, event, at, sid, "fix reason")
	corrRequireKeys(t, row.Before, "reason")
	if before.Reason == nil || *before.Reason != "old reason" {
		t.Errorf("before reason = %v, want old reason", before.Reason)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"reason"}, at, sid)
	if after := e.loadItem(unit); !reflect.DeepEqual(itemBefore, after) {
		t.Errorf("item changed after correction: before %+v after %+v", itemBefore, after)
	}
	eventsAfter := e.events(unit)
	if len(eventsAfter) != len(eventsBefore) {
		t.Fatalf("event count changed from %d to %d", len(eventsBefore), len(eventsAfter))
	}
	for i := range eventsBefore {
		if eventsBefore[i].ID != eventsAfter[i].ID || eventsBefore[i].Position != eventsAfter[i].Position ||
			eventsBefore[i].Event != eventsAfter[i].Event || !eventsBefore[i].At.Equal(eventsAfter[i].At) ||
			writeSessionValue(eventsBefore[i].By) != writeSessionValue(eventsAfter[i].By) {
			t.Errorf("event %d changed identity, position, time or recorder: before %+v after %+v", i, eventsBefore[i], eventsAfter[i])
		}
	}

	e.f.clock.Advance(time.Minute)
	correctionsBefore := len(corrRows(t, e.f))
	changesBefore := len(e.changes(baseline))
	dump := dbtest.Dump(t, e.f.db)
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "same", "reason": "new reason"})
	if out.Event == nil || out.Event.ID != int64(event) || out.Event.Reason != "new reason" ||
		len(out.Event.Corrections) != 1 || out.Event.Corrections[0].Why != "fix reason" {
		t.Fatalf("repeated correction response = %+v, want event %d with existing correction", out.Event, event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if after := dbtest.Dump(t, e.f.db); after != dump {
		t.Fatalf("same correction changed the database\nbefore:\n%s\nafter:\n%s", dump, after)
	}
	if len(corrRows(t, e.f)) != correctionsBefore || len(e.changes(baseline)) != changesBefore {
		t.Error("same correction added a correction or change record")
	}

	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	baseline = e.lastSeq()
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "clear", "reason": ""})
	if got := reportedLatestByID(t, e.f, unit, event); got.Reason != "" {
		t.Fatalf("cleared reason = %q, want empty", got.Reason)
	}
	row, before, _ = corrLatest(t, e.f)
	corrRequireEventCorrection(t, row, e.project, event, at, sid, "clear")
	corrRequireKeys(t, row.Before, "reason")
	if before.Reason == nil || *before.Reason != "new reason" {
		t.Errorf("before cleared reason = %v, want new reason", before.Reason)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"reason"}, at, sid)
	if out.Event == nil || out.Event.ID != int64(event) || out.Event.Reason != "" || len(out.Event.Corrections) != 2 {
		t.Fatalf("cleared reason response = %+v, want event %d with empty reason and two corrections", out.Event, event)
	}
	corrRequireEventResponse(t, e, out, unit, event)

	baseline = e.lastSeq()
	dump = dbtest.Dump(t, e.f.db)
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "clear again", "reason": ""})
	if out.Event == nil || out.Event.Reason != "" || len(out.Event.Corrections) != 2 {
		t.Fatalf("clearing empty reason response = %+v, want unchanged event with two corrections", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if after := dbtest.Dump(t, e.f.db); after != dump {
		t.Fatalf("clearing empty reason changed the database")
	}
	if len(e.changes(baseline)) != 0 {
		t.Error("clearing empty reason appended a change")
	}

	serviceUnit := e.item(KindUnit, 0, "service", 0)
	serviceEvent := e.event("", newEvent{Item: serviceUnit, Event: EventLanded, Commit: recFullC1})
	if got := reportedLatestByID(t, e.f, serviceUnit, serviceEvent); got.By != 0 {
		t.Fatalf("fixture event recorder = %d, want service", got.By)
	}
	baseline = e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	out = e.correctOK("architect-a", map[string]any{"event": int64(serviceEvent), "why": "add reason", "reason": "landed by train"})
	if out.Event == nil || out.Event.ID != int64(serviceEvent) || out.Event.By != "service" ||
		out.Event.Reason != "landed by train" || len(out.Event.Corrections) != 1 ||
		string(out.Event.Corrections[0].Before["reason"]) != `""` {
		t.Fatalf("service event reason response = %+v", out.Event)
	}
	corrRequireEventResponse(t, e, out, serviceUnit, serviceEvent)
	if got := reportedLatestByID(t, e.f, serviceUnit, serviceEvent); got.Reason != "landed by train" {
		t.Fatalf("service event reason = %q", got.Reason)
	}
	row, before, _ = corrLatest(t, e.f)
	corrRequireEventCorrection(t, row, e.project, serviceEvent, at, sid, "add reason")
	corrRequireKeys(t, row.Before, "reason")
	if before.Reason == nil || *before.Reason != "" {
		t.Errorf("before reason = %v, want empty string", before.Reason)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, serviceUnit, int64(serviceEvent), []string{"reason"}, at, sid)

	submittedUnit := e.item(KindUnit, 0, "submitted", 0)
	submitted := e.event("architect-a", newEvent{Item: submittedUnit, Event: EventSubmitted, Commit: recFullC1, Note: "some note"})
	out = e.correctOK("architect-a", map[string]any{"event": int64(submitted), "why": "clear note", "note": ""})
	if out.Event == nil || out.Event.Note != "" || len(out.Event.Corrections) != 1 ||
		string(out.Event.Corrections[0].Before["note"]) != `"some note"` {
		t.Fatalf("cleared note response = %+v, want empty note and correction", out.Event)
	}
	corrRequireEventResponse(t, e, out, submittedUnit, submitted)
	if got := reportedLatestByID(t, e.f, submittedUnit, submitted); got.Note != "" {
		t.Fatalf("note = %q, want empty", got.Note)
	}
}

// TestCorrectEventCauses checks replacing, clearing and repeating causes.
func TestCorrectEventCauses(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	created := e.events(unit)[0].ID
	decision := reportedDecision(t, e.f, e.project, "cause decision")
	pending := reportedPending(t, e.f, e.project, "cause pending")
	otherProject := e.addProject("other/lib")
	otherUnit := e.itemIn(otherProject, KindUnit, 0, "other unit", 0)
	otherEvent := e.events(otherUnit)[0].ID
	event := e.event("architect-a", newEvent{
		Item: unit, Event: EventApproved, Causes: []Cause{
			reportedWantCause("event", int64(created)),
			reportedWantCause("decision", int64(decision)),
		},
	})
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()

	replacement := []ledgerCauseInput{
		reportedCause("pending", int64(pending)),
		reportedCause("event", int64(otherEvent)),
		reportedCause("pending", int64(pending)),
		reportedCause("event", int64(created)),
	}
	out := e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "wrong cause", "causes": replacement})
	if out.Event == nil || out.Event.ID != int64(event) {
		t.Fatal("correction response lacks event")
	}
	wantCauses := []Cause{
		reportedWantCause("pending", int64(pending)),
		reportedWantCause("event", int64(otherEvent)),
		reportedWantCause("event", int64(created)),
	}
	if !corrSameCauseIDs(out.Event.Causes, wantCauses) || len(out.Event.Corrections) != 1 ||
		string(out.Event.Corrections[0].Before["causes"]) != `[{"kind":"event","id":`+strconv.FormatInt(int64(created), 10)+`},{"kind":"decision","id":`+strconv.FormatInt(int64(decision), 10)+`}]` {
		t.Fatalf("correction response = %+v, want causes %+v and old causes before", out.Event, wantCauses)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if got := reportedLatestByID(t, e.f, unit, event); !reflect.DeepEqual(got.Causes, wantCauses) {
		t.Fatalf("causes = %+v, want %+v", got.Causes, wantCauses)
	}
	row, before, _ := corrLatest(t, e.f)
	corrRequireEventCorrection(t, row, e.project, event, at, sid, "wrong cause")
	corrRequireKeys(t, row.Before, "causes")
	wantBefore := []causeJSON{
		{Kind: "event", ID: int64(created)},
		{Kind: "decision", ID: int64(decision)},
	}
	if before.Causes == nil || !reflect.DeepEqual(*before.Causes, wantBefore) {
		t.Errorf("before causes = %v, want %+v", before.Causes, wantBefore)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"causes"}, at, sid)

	baseline = e.lastSeq()
	dump := dbtest.Dump(t, e.f.db)
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "same", "causes": replacement})
	if out.Event == nil || !corrSameCauseIDs(out.Event.Causes, wantCauses) || len(out.Event.Corrections) != 1 {
		t.Fatalf("repeated causes response = %+v, want %+v with one correction", out.Event, wantCauses)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if after := dbtest.Dump(t, e.f.db); after != dump || len(e.changes(baseline)) != 0 {
		t.Fatal("repeating the same causes changed the database")
	}

	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	baseline = e.lastSeq()
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "clear causes", "causes": []ledgerCauseInput{}})
	if out.Event == nil || len(out.Event.Causes) != 0 || len(out.Event.Corrections) != 2 ||
		string(out.Event.Corrections[1].Before["causes"]) != `[{"kind":"pending","id":`+strconv.FormatInt(int64(pending), 10)+`},{"kind":"event","id":`+strconv.FormatInt(int64(otherEvent), 10)+`},{"kind":"event","id":`+strconv.FormatInt(int64(created), 10)+`}]` {
		t.Fatalf("cleared causes response = %+v, want empty causes and two corrections", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if got := reportedLatestByID(t, e.f, unit, event); len(got.Causes) != 0 {
		t.Fatalf("cleared causes = %+v, want empty", got.Causes)
	}
	row, before, _ = corrLatest(t, e.f)
	corrRequireKeys(t, row.Before, "causes")
	if before.Causes == nil || !reflect.DeepEqual(*before.Causes, []causeJSON{
		{Kind: "pending", ID: int64(pending)},
		{Kind: "event", ID: int64(otherEvent)},
		{Kind: "event", ID: int64(created)},
	}) {
		t.Errorf("before cleared causes = %v", before.Causes)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"causes"}, at, sid)
}

// TestCorrectEventNoteAndOccurredAt checks note and occurred_at changes, clears and repeats.
func TestCorrectEventNoteAndOccurredAt(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	occ0 := time.Date(2026, 1, 2, 2, 5, 0, 0, time.UTC)
	registeredAt := e.f.clock.Now()
	event := e.event("architect-a", newEvent{Item: unit, Event: EventCompleted, Note: "first"})
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()

	out := e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "fix note", "note": "second",
	})
	if out.Event == nil || out.Event.Note != "second" || len(out.Event.Corrections) != 1 ||
		string(out.Event.Corrections[0].Before["note"]) != `"first"` {
		t.Fatalf("corrected event response = %+v, want note second and correction", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if got := reportedLatestByID(t, e.f, unit, event); got.Note != "second" {
		t.Fatalf("note = %q, want second", got.Note)
	}
	row, before, _ := corrLatest(t, e.f)
	corrRequireEventCorrection(t, row, e.project, event, at, sid, "fix note")
	corrRequireKeys(t, row.Before, "note")
	if before.Note == nil || *before.Note != "first" {
		t.Errorf("before note = %v, want first", before.Note)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"note"}, at, sid)

	baseline = e.lastSeq()
	dump := dbtest.Dump(t, e.f.db)
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "same note", "note": "second"})
	if out.Event == nil || out.Event.Note != "second" || len(out.Event.Corrections) != 1 {
		t.Fatalf("repeated note response = %+v, want unchanged event with one correction", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if after := dbtest.Dump(t, e.f.db); after != dump || len(e.changes(baseline)) != 0 {
		t.Fatal("repeating the same note changed the database")
	}

	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	baseline = e.lastSeq()
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "clear note", "note": ""})
	if out.Event == nil || out.Event.Note != "" || len(out.Event.Corrections) != 2 ||
		string(out.Event.Corrections[1].Before["note"]) != `"second"` {
		t.Fatalf("cleared note response = %+v, want empty note and two corrections", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if got := reportedLatestByID(t, e.f, unit, event); got.Note != "" {
		t.Fatalf("cleared note = %q, want empty", got.Note)
	}
	row, before, _ = corrLatest(t, e.f)
	corrRequireKeys(t, row.Before, "note")
	if before.Note == nil || *before.Note != "second" {
		t.Errorf("before cleared note = %v, want second", before.Note)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"note"}, at, sid)

	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	baseline = e.lastSeq()
	out = e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "set occurred", "occurred_at": "2026-01-02T10:05:00+08:00",
	})
	if out.Event == nil || out.Event.OccurredAt == nil || !out.Event.OccurredAt.Equal(occ0) ||
		len(out.Event.Corrections) != 3 || string(out.Event.Corrections[2].Before["occurred_at"]) != "null" {
		t.Fatalf("set occurred_at response = %+v, want %v with null before", out.Event, occ0)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if got := reportedLatestByID(t, e.f, unit, event); !got.OccurredAt.Equal(occ0) {
		t.Fatalf("occurred_at = %v, want %v", got.OccurredAt, occ0)
	}
	row, before, _ = corrLatest(t, e.f)
	corrRequireKeys(t, row.Before, "occurred_at")
	if !corrBeforeTime(t, before.OccurredAt).IsZero() {
		t.Errorf("before occurred_at = %s, want empty", before.OccurredAt)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"occurred_at"}, at, sid)

	baseline = e.lastSeq()
	dump = dbtest.Dump(t, e.f.db)
	out = e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "same occurred", "occurred_at": "2026-01-02T02:05:00Z",
	})
	if out.Event == nil || out.Event.OccurredAt == nil || !out.Event.OccurredAt.Equal(occ0) ||
		len(out.Event.Corrections) != 3 {
		t.Fatalf("repeated occurred_at response = %+v, want unchanged occurred_at and three corrections", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if after := dbtest.Dump(t, e.f.db); after != dump || len(e.changes(baseline)) != 0 {
		t.Fatal("repeating the same occurred_at changed the database")
	}

	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	occ1 := occ0.Add(time.Minute)
	baseline = e.lastSeq()
	out = e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "change occurred", "occurred_at": occ1.Format(time.RFC3339),
	})
	if out.Event == nil || out.Event.OccurredAt == nil || !out.Event.OccurredAt.Equal(occ1) ||
		len(out.Event.Corrections) != 4 {
		t.Fatalf("changed occurred_at response = %+v, want %v with four corrections", out.Event, occ1)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	row, before, _ = corrLatest(t, e.f)
	corrRequireKeys(t, row.Before, "occurred_at")
	if got := corrBeforeTime(t, before.OccurredAt); !got.Equal(occ0) {
		t.Errorf("before changed occurred_at = %v, want %v", got, occ0)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"occurred_at"}, at, sid)

	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	baseline = e.lastSeq()
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "clear occurred", "occurred_at": ""})
	if out.Event == nil || out.Event.OccurredAt != nil || len(out.Event.Corrections) != 5 ||
		string(out.Event.Corrections[4].Before["occurred_at"]) == "null" {
		t.Fatalf("cleared occurred_at response = %+v, want null occurred_at and five corrections", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if got := reportedLatestByID(t, e.f, unit, event); !got.OccurredAt.IsZero() {
		t.Fatalf("cleared occurred_at = %v, want zero", got.OccurredAt)
	}
	row, before, _ = corrLatest(t, e.f)
	corrRequireKeys(t, row.Before, "occurred_at")
	if got := corrBeforeTime(t, before.OccurredAt); !got.Equal(occ1) {
		t.Errorf("before cleared occurred_at = %v, want %v", got, occ1)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"occurred_at"}, at, sid)

	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	baseline = e.lastSeq()
	out = e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "occurred at registration",
		"occurred_at": registeredAt.UTC().Format(time.RFC3339),
	})
	if out.Event == nil || out.Event.OccurredAt == nil || !out.Event.OccurredAt.Equal(registeredAt) ||
		len(out.Event.Corrections) != 6 || string(out.Event.Corrections[5].Before["occurred_at"]) != "null" {
		t.Fatalf("occurred_at equal to registration response = %+v, want %v with six corrections", out.Event, registeredAt)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if got := reportedLatestByID(t, e.f, unit, event); !got.OccurredAt.Equal(registeredAt) {
		t.Fatalf("occurred_at equal to registration = %v, want %v", got.OccurredAt, registeredAt)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"occurred_at"}, at, sid)

	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	baseline = e.lastSeq()
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "clear for offset", "occurred_at": ""})
	if out.Event == nil || out.Event.OccurredAt != nil || len(out.Event.Corrections) != 7 {
		t.Fatalf("cleared occurred_at response = %+v, want nil occurred_at and seven corrections", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"occurred_at"}, at, sid)

	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	baseline = e.lastSeq()
	offset := registeredAt.In(time.FixedZone("UTC+8", 8*3600)).Format(time.RFC3339)
	out = e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "occurred at registration offset", "occurred_at": offset,
	})
	if out.Event == nil || out.Event.OccurredAt == nil || !out.Event.OccurredAt.Equal(registeredAt) ||
		len(out.Event.Corrections) != 8 || string(out.Event.Corrections[7].Before["occurred_at"]) != "null" {
		t.Fatalf("offset occurred_at equal to registration response = %+v, want %v with eight corrections", out.Event, registeredAt)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if got := reportedLatestByID(t, e.f, unit, event); !got.OccurredAt.Equal(registeredAt) {
		t.Fatalf("offset occurred_at equal to registration = %v, want %v", got.OccurredAt, registeredAt)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"occurred_at"}, at, sid)

	e.f.clock.Advance(time.Hour)
	dump = dbtest.Dump(t, e.f.db)
	detail := e.correctFail("architect-a", map[string]any{
		"event": int64(event), "why": "after original", "occurred_at": "2026-01-02T03:05:00Z",
	}, apperr.InvalidArgument)
	corrRequireDetail(t, "occurred_at later than original", detail, "occurred_at", "recording time")
	if after := dbtest.Dump(t, e.f.db); after != dump {
		t.Fatal("occurred_at later than original registration changed the database")
	}
}

// TestCorrectEventBase checks submitted base correction, clearing and validation.
func TestCorrectEventBase(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	recResolveTable(e, map[string]string{
		"abcdef1": recFullC1,
		"1234567": recFullBase,
		"7654321": recFullOther,
	})
	var segmentCalls int
	e.f.external.SegmentCommitsFn = func(_ context.Context, project external.ProjectID, tip, base string) ([]string, error) {
		segmentCalls++
		if project != e.project || tip != recFullC1 || base != recFullOther {
			t.Errorf("SegmentCommits(%d, %q, %q), want project %d, %s and %s", project, tip, base, e.project, recFullC1, recFullOther)
		}
		return []string{"ignored"}, nil
	}
	event := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: recFullC1, Base: recFullBase})
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()

	out := e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "wrong base", "base": "7654321"})
	if out.Event == nil || out.Event.Base != recFullOther || len(out.Event.Corrections) != 1 ||
		string(out.Event.Corrections[0].Before["base"]) != `"`+recFullBase+`"` {
		t.Fatalf("corrected base response = %+v, want %s and old base before", out.Event, recFullOther)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if segmentCalls != 1 {
		t.Errorf("SegmentCommits calls = %d, want 1", segmentCalls)
	}
	if got := reportedLatestByID(t, e.f, unit, event); got.Base != recFullOther {
		t.Fatalf("base = %q, want %s", got.Base, recFullOther)
	}
	if rows := e.segments(event); len(rows) != 0 {
		t.Errorf("submitted correction stored segment commits %+v", rows)
	}
	row, before, _ := corrLatest(t, e.f)
	corrRequireEventCorrection(t, row, e.project, event, at, sid, "wrong base")
	corrRequireKeys(t, row.Before, "base")
	if before.Base == nil || *before.Base != recFullBase {
		t.Errorf("before base = %v, want %s", before.Base, recFullBase)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"base"}, at, sid)

	baseline = e.lastSeq()
	dump := dbtest.Dump(t, e.f.db)
	callsBefore := segmentCalls
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "same base", "base": "7654321"})
	if out.Event == nil || out.Event.Base != recFullOther || len(out.Event.Corrections) != 1 {
		t.Fatalf("repeated base response = %+v, want unchanged base and one correction", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if after := dbtest.Dump(t, e.f.db); after != dump || len(e.changes(baseline)) != 0 {
		t.Fatal("repeating the same base changed the database")
	}
	if segmentCalls != callsBefore+1 {
		t.Errorf("same base check called SegmentCommits %d times, want 1", segmentCalls-callsBefore)
	}

	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	baseline = e.lastSeq()
	callsBefore = segmentCalls
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "clear base", "base": ""})
	if out.Event == nil || out.Event.Base != "" || len(out.Event.Corrections) != 2 ||
		string(out.Event.Corrections[1].Before["base"]) != `"`+recFullOther+`"` {
		t.Fatalf("cleared base response = %+v, want empty base and two corrections", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if got := reportedLatestByID(t, e.f, unit, event); got.Base != "" {
		t.Fatalf("cleared base = %q, want empty", got.Base)
	}
	if segmentCalls != callsBefore {
		t.Errorf("clearing base called SegmentCommits %d times", segmentCalls-callsBefore)
	}
	row, before, _ = corrLatest(t, e.f)
	corrRequireKeys(t, row.Before, "base")
	if before.Base == nil || *before.Base != recFullOther {
		t.Errorf("before cleared base = %v, want %s", before.Base, recFullOther)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"base"}, at, sid)

	failBefore := dbtest.Dump(t, e.f.db)
	detail := e.correctFail("architect-a", map[string]any{"event": int64(event), "why": "missing base", "base": "9999999"}, apperr.CommitNotFound)
	corrRequireDetail(t, "missing base", detail, "base", "9999999", "does not exist")
	if after := dbtest.Dump(t, e.f.db); after != failBefore {
		t.Fatal("missing base changed the database")
	}
	recResolveTable(e, map[string]string{"c1c1c1c": recFullC1})
	detail = e.correctFail("architect-a", map[string]any{"event": int64(event), "why": "same commit", "base": "c1c1c1c"}, apperr.InvalidArgument)
	corrRequireDetail(t, "base equal to commit", detail, "base", "same commit", recFullC1)
	if after := dbtest.Dump(t, e.f.db); after != failBefore {
		t.Fatal("base equal to commit changed the database")
	}
	recResolveTable(e, map[string]string{"7654321": recFullOther})
	e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
		return nil, apperr.New(apperr.InvalidArgument, "base is not an ancestor of commit")
	}
	segmentCalls = 0
	detail = e.correctFail("architect-a", map[string]any{"event": int64(event), "why": "not ancestor", "base": "7654321"}, apperr.InvalidArgument)
	corrRequireDetail(t, "base not ancestor", detail, "base", "ancestor")
	if after := dbtest.Dump(t, e.f.db); after != failBefore {
		t.Fatal("base not an ancestor changed the database")
	}
	e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
		return nil, errors.New("git unavailable")
	}
	baseline = e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	out = e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "uncomputable base", "base": "7654321"})
	if out.Event == nil || out.Event.Base != recFullOther || len(out.Event.Corrections) != 3 ||
		string(out.Event.Corrections[2].Before["base"]) != `""` {
		t.Fatalf("uncomputable base response = %+v, want base %s and three corrections", out.Event, recFullOther)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	if got := reportedLatestByID(t, e.f, unit, event); got.Base != recFullOther {
		t.Fatalf("base after uncomputable check = %q, want %s", got.Base, recFullOther)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"base"}, at, sid)

	wakeUnit := e.item(KindUnit, 0, "wake", 0)
	wakeEvent := e.event("architect-a", newEvent{Item: wakeUnit, Event: EventSubmitted, Commit: recFullC1, Base: recFullBase})
	recResolveTable(e, map[string]string{"7654321": recFullOther})
	e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
		return nil, nil
	}
	ctx := withSession(t.Context(), "architect-a")
	apply := func(in ledgerCorrectInput) (wake, changed bool) {
		t.Helper()
		var prep *correctionPrep
		err := dbtx.Read(ctx, e.f.db, func(tx *gorm.DB) error {
			req, parseErr := parseCorrectionRequest(in)
			if parseErr != nil {
				return parseErr
			}
			var prepErr error
			prep, prepErr = e.f.svc.prepareCorrection(ctx, tx, req)
			return prepErr
		})
		if err != nil {
			t.Fatalf("prepare correction: %v", err)
		}
		if resolveErr := e.f.svc.resolveCorrectionExternal(ctx, prep); resolveErr != nil {
			t.Fatalf("resolve correction: %v", resolveErr)
		}
		err = dbtx.Write(ctx, e.f.db, func(tx *gorm.DB) error {
			w := &writer{s: e.f.svc, tx: tx, at: e.f.clock.Now(), state: newWriteState()}
			if requireErr := w.require(ctx); requireErr != nil {
				return requireErr
			}
			if _, applyErr := e.f.svc.applyCorrection(w, prep); applyErr != nil {
				return applyErr
			}
			ws := w.st()
			wake, changed = ws.wakeLanding, ws.changedAny
			return nil
		})
		if err != nil {
			t.Fatalf("apply correction: %v", err)
		}
		return wake, changed
	}
	wake, changed := apply(ledgerCorrectInput{Event: corrInt64(int64(wakeEvent)), Why: "reason only", Reason: corrString("r")})
	if wake || !changed {
		t.Errorf("reason correction set wakeLanding=%t changedAny=%t, want false true", wake, changed)
	}
	e.f.clock.Advance(time.Minute)
	wake, changed = apply(ledgerCorrectInput{Event: corrInt64(int64(wakeEvent)), Why: "base", Base: corrString("7654321")})
	if !wake || !changed {
		t.Errorf("base correction set wakeLanding=%t changedAny=%t, want true true", wake, changed)
	}
	e.f.clock.Advance(time.Minute)
	wake, changed = apply(ledgerCorrectInput{Event: corrInt64(int64(wakeEvent)), Why: "same base", Base: corrString("7654321")})
	if wake || changed {
		t.Errorf("same base set wakeLanding=%t changedAny=%t, want false false", wake, changed)
	}
}

// TestCorrectEventMetrics checks metric updates, additions, removals, no-ops and metric times.
func TestCorrectEventMetrics(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	at0 := e.f.clock.Now()
	event := e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Reason: "old"})
	corrAddMetric(t, e, e.project, unit, event, "tokens", 5, at0)
	corrAddMetric(t, e, e.project, unit, event, "latency", 2.5, at0)
	corrAddMetric(t, e, e.project, unit, event, "keep", 1.5, at0)
	baseline := e.lastSeq()
	e.f.clock.Advance(5 * time.Minute)
	at := e.f.clock.Now()

	out := e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "fix metrics",
		"metrics": []any{
			map[string]any{"name": "tokens", "value": 7},
			map[string]any{"name": "latency", "value": nil},
			map[string]any{"name": "delta", "value": 0.5},
		},
	})
	if out.Event == nil || out.Event.ID != int64(event) {
		t.Fatal("correction response lacks event")
	}
	rec := reportedLatestByID(t, e.f, unit, event)
	wantMetrics := map[string]float64{"tokens": 7, "delta": 0.5, "keep": 1.5}
	if !reflect.DeepEqual(rec.Metrics, wantMetrics) {
		t.Fatalf("metrics = %v, want %v", rec.Metrics, wantMetrics)
	}
	if out.Event == nil || !reflect.DeepEqual(out.Event.Metrics, wantMetrics) || len(out.Event.Corrections) != 1 {
		t.Fatalf("metrics response = %+v, want metrics %v and one correction", out.Event, wantMetrics)
	}
	if string(out.Event.Corrections[0].Before["metrics"]) != `{"delta":null,"latency":2.5,"tokens":5}` {
		t.Errorf("metrics before = %s, want old tokens, latency and null delta", out.Event.Corrections[0].Before["metrics"])
	}
	corrRequireEventResponse(t, e, out, unit, event)
	rows := e.metrics(unit)
	byName := make(map[string]metricRow, len(rows))
	for _, row := range rows {
		if row.EventID != nil && *row.EventID == event {
			byName[row.Name] = row
		}
	}
	if len(byName) != 3 {
		t.Fatalf("event metric rows = %+v, want 3", byName)
	}
	for _, name := range []string{"tokens", "delta", "keep"} {
		row, ok := byName[name]
		if !ok {
			t.Fatalf("metric %q missing", name)
		}
		if !row.At.Equal(at0) {
			t.Errorf("metric %q at = %v, want event registration time %v", name, row.At, at0)
		}
		if row.ItemID == nil || *row.ItemID != unit || row.EventID == nil || *row.EventID != event || row.ProjectID != e.project {
			t.Errorf("metric %q keys = {project:%d item:%v event:%v}", name, row.ProjectID, row.ItemID, row.EventID)
		}
	}
	if byName["tokens"].Value != 7 || byName["delta"].Value != 0.5 || byName["keep"].Value != 1.5 {
		t.Errorf("metric values = %+v", byName)
	}
	row, before, _ := corrLatest(t, e.f)
	corrRequireEventCorrection(t, row, e.project, event, at, sid, "fix metrics")
	corrRequireKeys(t, row.Before, "metrics")
	if len(before.Metrics) != 3 {
		t.Fatalf("before metrics = %v, want tokens, latency and delta", before.Metrics)
	}
	if before.Metrics["tokens"] == nil || *before.Metrics["tokens"] != 5 {
		t.Errorf("before tokens = %v, want 5", before.Metrics["tokens"])
	}
	if before.Metrics["latency"] == nil || *before.Metrics["latency"] != 2.5 {
		t.Errorf("before latency = %v, want 2.5", before.Metrics["latency"])
	}
	if value, ok := before.Metrics["delta"]; !ok || value != nil {
		t.Errorf("before delta = (%v, %v), want present null", value, ok)
	}
	if _, ok := before.Metrics["keep"]; ok {
		t.Errorf("before metrics contains unchanged keep: %v", before.Metrics)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"metrics"}, at, sid)

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"same metrics", map[string]any{"event": int64(event), "why": "same", "metrics": []any{map[string]any{"name": "tokens", "value": 7}}}},
		{"remove missing", map[string]any{"event": int64(event), "why": "missing", "metrics": []any{map[string]any{"name": "missing", "value": nil}}}},
		{"empty metrics", map[string]any{"event": int64(event), "why": "empty", "metrics": []any{}}},
	} {
		baseline = e.lastSeq()
		dump := dbtest.Dump(t, e.f.db)
		out = e.correctOK("architect-a", tc.args)
		if out.Event == nil || !reflect.DeepEqual(out.Event.Metrics, wantMetrics) || len(out.Event.Corrections) != 1 {
			t.Fatalf("%s response = %+v, want unchanged metrics and one correction", tc.name, out.Event)
		}
		corrRequireEventResponse(t, e, out, unit, event)
		if after := dbtest.Dump(t, e.f.db); after != dump {
			t.Fatalf("%s changed the database", tc.name)
		}
		if len(e.changes(baseline)) != 0 {
			t.Fatalf("%s appended a change", tc.name)
		}
	}

	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	baseline = e.lastSeq()
	out = e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "update and remove",
		"metrics": []any{
			map[string]any{"name": "delta", "value": 1},
			map[string]any{"name": "keep", "value": nil},
		},
	})
	wantUpdated := map[string]float64{"tokens": 7, "delta": 1}
	if out.Event == nil || !reflect.DeepEqual(out.Event.Metrics, wantUpdated) || len(out.Event.Corrections) != 2 ||
		string(out.Event.Corrections[1].Before["metrics"]) != `{"delta":0.5,"keep":1.5}` {
		t.Fatalf("updated metrics response = %+v, want metrics %v and two corrections", out.Event, wantUpdated)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	rec = reportedLatestByID(t, e.f, unit, event)
	if !reflect.DeepEqual(rec.Metrics, wantUpdated) {
		t.Fatalf("updated metrics = %v", rec.Metrics)
	}
	row, before, _ = corrLatest(t, e.f)
	corrRequireKeys(t, row.Before, "metrics")
	if before.Metrics["delta"] == nil || *before.Metrics["delta"] != 0.5 ||
		before.Metrics["keep"] == nil || *before.Metrics["keep"] != 1.5 || len(before.Metrics) != 2 {
		t.Errorf("before updated metrics = %v", before.Metrics)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"metrics"}, at, sid)
	for _, row := range e.metrics(unit) {
		if row.EventID != nil && *row.EventID == event && row.Name == "delta" && !row.At.Equal(at0) {
			t.Errorf("existing delta metric time = %v, want %v", row.At, at0)
		}
	}
}

// TestCorrectEventMultipleFieldsAndOrder checks multiple corrections, before content and field order.
func TestCorrectEventMultipleFieldsAndOrder(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	created := e.events(unit)[0].ID
	decision := reportedDecision(t, e.f, e.project, "cause")
	occ0 := time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC)
	event := e.event("architect-a", newEvent{
		Item: unit, Event: EventApproved, Reason: "r0", Note: "n0", OccurredAt: occ0,
		Causes: []Cause{reportedWantCause("event", int64(created))},
	})
	corrAddMetric(t, e, e.project, unit, event, "tokens", 1, e.f.clock.Now())
	e.f.clock.Advance(time.Minute)
	t1 := e.f.clock.Now()
	out := e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "first", "reason": "r1", "note": "n1",
	})
	if out.Event == nil || out.Event.Reason != "r1" || out.Event.Note != "n1" || len(out.Event.Corrections) != 1 {
		t.Fatalf("first correction response = %+v, want r1/n1 and one correction", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)

	e.f.clock.Advance(time.Minute)
	t2 := e.f.clock.Now()
	out = e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "second", "note": "n2", "occurred_at": "",
		"metrics": []any{map[string]any{"name": "tokens", "value": 2}},
	})
	if out.Event == nil || out.Event.Reason != "r1" || out.Event.Note != "n2" || out.Event.OccurredAt != nil ||
		!reflect.DeepEqual(out.Event.Metrics, map[string]float64{"tokens": 2}) || len(out.Event.Corrections) != 2 {
		t.Fatalf("second correction response = %+v, want r1/n2, cleared occurred_at, tokens 2 and two corrections", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)

	e.f.clock.Advance(time.Minute)
	t3 := e.f.clock.Now()
	out = e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "third", "reason": "r3",
		"causes": []ledgerCauseInput{reportedCause("decision", int64(decision))},
	})
	if out.Event == nil || out.Event.Reason != "r3" || out.Event.Note != "n2" ||
		!corrSameCauseIDs(out.Event.Causes, []Cause{reportedWantCause("decision", int64(decision))}) ||
		len(out.Event.Corrections) != 3 {
		t.Fatalf("third correction response = %+v, want r3, causes and three corrections", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)

	rows := corrRows(t, e.f)
	if len(rows) != 3 {
		t.Fatalf("corrections = %d, want 3", len(rows))
	}
	wantTimes := []time.Time{t1, t2, t3}
	wantKeys := [][]string{
		{"reason", "note"},
		{"note", "occurred_at", "metrics"},
		{"reason", "causes"},
	}
	for i, row := range rows {
		corrRequireEventCorrection(t, row, e.project, event, wantTimes[i], sid, []string{"first", "second", "third"}[i])
		corrRequireKeys(t, row.Before, wantKeys[i]...)
	}
	var first, second, third corrBeforeDoc
	if err := json.Unmarshal([]byte(rows[0].Before), &first); err != nil {
		t.Fatal(err)
	}
	if first.Reason == nil || *first.Reason != "r0" || first.Note == nil || *first.Note != "n0" {
		t.Errorf("first before = %+v", first)
	}
	if first.Causes != nil || first.Metrics != nil || first.OccurredAt != nil || first.Base != nil {
		t.Errorf("first before has untouched fields: %s", rows[0].Before)
	}
	if err := json.Unmarshal([]byte(rows[1].Before), &second); err != nil {
		t.Fatal(err)
	}
	if second.Note == nil || *second.Note != "n1" {
		t.Errorf("second before note = %v, want n1", second.Note)
	}
	if got := corrBeforeTime(t, second.OccurredAt); !got.Equal(occ0) {
		t.Errorf("second before occurred_at = %v, want %v", got, occ0)
	}
	if second.Metrics["tokens"] == nil || *second.Metrics["tokens"] != 1 || len(second.Metrics) != 1 {
		t.Errorf("second before metrics = %v, want tokens 1", second.Metrics)
	}
	if second.Reason != nil || second.Causes != nil || second.Base != nil {
		t.Errorf("second before has untouched fields: %s", rows[1].Before)
	}
	if err := json.Unmarshal([]byte(rows[2].Before), &third); err != nil {
		t.Fatal(err)
	}
	if third.Reason == nil || *third.Reason != "r1" {
		t.Errorf("third before reason = %v, want r1", third.Reason)
	}
	if third.Causes == nil || !reflect.DeepEqual(*third.Causes, []causeJSON{{Kind: "event", ID: int64(created)}}) {
		t.Errorf("third before causes = %v", third.Causes)
	}
	if third.Note != nil || third.OccurredAt != nil || third.Metrics != nil || third.Base != nil {
		t.Errorf("third before has untouched fields: %s", rows[2].Before)
	}
	rec := reportedLatestByID(t, e.f, unit, event)
	if rec.Reason != "r3" || rec.Note != "n2" || !rec.OccurredAt.IsZero() ||
		!reflect.DeepEqual(rec.Causes, []Cause{reportedWantCause("decision", int64(decision))}) ||
		!reflect.DeepEqual(rec.Metrics, map[string]float64{"tokens": 2}) {
		t.Errorf("event after corrections = %+v", rec)
	}
}

// TestCorrectDecision checks user decision corrections, before history and response.
func TestCorrectDecision(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	decision := e.userDecision("architect-a", unit, "", "Q1", "C1")
	original := corrFindDecision(t, e, decision)
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()

	out := e.correctOK("architect-a", map[string]any{
		"decision": int64(decision), "why": "misreported", "question": "Q2", "choice": "C2",
	})
	if out.Decision == nil || out.Decision.ID != int64(decision) || out.Decision.Source != "user" ||
		out.Decision.Question != "Q2" || out.Decision.Choice != "C2" || out.Decision.Reason != "" ||
		out.Decision.Undo != "" || out.Decision.Options == nil || len(out.Decision.Options) != 0 ||
		out.Decision.By != "architect-a" || !out.Decision.At.Equal(original.At) ||
		len(out.Decision.Corrections) != 1 || !out.Decision.Corrections[0].At.Equal(at) ||
		out.Decision.Corrections[0].By != "architect-a" || out.Decision.Corrections[0].Why != "misreported" ||
		string(out.Decision.Corrections[0].Before["question"]) != `"Q1"` ||
		string(out.Decision.Corrections[0].Before["choice"]) != `"C1"` {
		t.Fatalf("corrected decision response = %+v", out.Decision)
	}
	corrRequireDecisionResponse(t, e, out, decision, unit)
	got := corrFindDecision(t, e, decision)
	if got.Question != "Q2" || got.Choice != "C2" || got.Source != "user" || got.Project != e.project ||
		got.Item != unit || !got.At.Equal(original.At) || got.By != original.By {
		t.Errorf("corrected decision = %+v, want original identity with Q2/C2", got)
	}
	if !got.CorrectedAt.Equal(at) {
		t.Errorf("CorrectedAt = %v, want %v", got.CorrectedAt, at)
	}
	row, before, _ := corrLatest(t, e.f)
	corrRequireDecisionCorrection(t, row, e.project, decision, at, sid, "misreported")
	corrRequireKeys(t, row.Before, "question", "choice")
	if before.Question == nil || *before.Question != "Q1" || before.Choice == nil || *before.Choice != "C1" {
		t.Errorf("before decision = %+v, want Q1/C1", before)
	}
	corrRequireSingleChange(t, e, baseline, ChangeDecisionCorrected, e.project, unit, int64(decision), []string{"question", "choice"}, at, sid)

	baseline = e.lastSeq()
	dump := dbtest.Dump(t, e.f.db)
	out = e.correctOK("architect-a", map[string]any{
		"decision": int64(decision), "why": "same", "question": "Q2", "choice": "C2",
	})
	if after := dbtest.Dump(t, e.f.db); after != dump || len(e.changes(baseline)) != 0 {
		t.Fatal("repeating the same decision correction changed the database")
	}
	if out.Decision == nil || out.Decision.Source != "user" || out.Decision.Question != "Q2" ||
		out.Decision.Choice != "C2" || out.Decision.Options == nil || len(out.Decision.Options) != 0 ||
		len(out.Decision.Corrections) != 1 || !out.Decision.Corrections[0].At.Equal(at) {
		t.Fatalf("repeated decision response = %+v, want unchanged decision and one correction", out.Decision)
	}
	corrRequireDecisionResponse(t, e, out, decision, unit)

	noItem := e.userDecision("architect-a", 0, "", "Qx", "Cx")
	baseline = e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	out = e.correctOK("architect-a", map[string]any{
		"decision": int64(noItem), "why": "fix choice", "choice": "Cy",
	})
	if out.Decision == nil || out.Decision.Question != "Qx" || out.Decision.Choice != "Cy" ||
		out.Decision.Source != "user" || out.Decision.Options == nil || len(out.Decision.Options) != 0 ||
		len(out.Decision.Corrections) != 1 ||
		string(out.Decision.Corrections[0].Before["choice"]) != `"Cx"` {
		t.Fatalf("no-item decision response = %+v", out.Decision)
	}
	corrRequireDecisionResponse(t, e, out, noItem, 0)
	row, before, _ = corrLatest(t, e.f)
	corrRequireDecisionCorrection(t, row, e.project, noItem, at, sid, "fix choice")
	corrRequireKeys(t, row.Before, "choice")
	if before.Choice == nil || *before.Choice != "Cx" {
		t.Errorf("before choice = %v, want Cx", before.Choice)
	}
	corrRequireSingleChange(t, e, baseline, ChangeDecisionCorrected, e.project, 0, int64(noItem), []string{"choice"}, at, sid)

	e.f.clock.Advance(time.Minute)
	t1 := e.f.clock.Now()
	out = e.correctOK("architect-a", map[string]any{"decision": int64(decision), "why": "question again", "question": "Q3"})
	if out.Decision == nil || out.Decision.Question != "Q3" || out.Decision.Choice != "C2" ||
		len(out.Decision.Corrections) != 2 ||
		string(out.Decision.Corrections[1].Before["question"]) != `"Q2"` {
		t.Fatalf("second decision question response = %+v", out.Decision)
	}
	corrRequireDecisionResponse(t, e, out, decision, unit)
	e.f.clock.Advance(time.Minute)
	t2 := e.f.clock.Now()
	out = e.correctOK("architect-a", map[string]any{"decision": int64(noItem), "why": "question", "question": "Qy"})
	if out.Decision == nil || out.Decision.Question != "Qy" || out.Decision.Choice != "Cy" ||
		len(out.Decision.Corrections) != 2 ||
		string(out.Decision.Corrections[1].Before["question"]) != `"Qx"` {
		t.Fatalf("second no-item decision question response = %+v", out.Decision)
	}
	corrRequireDecisionResponse(t, e, out, noItem, 0)
	rows := corrRows(t, e.f)
	if len(rows) != 4 {
		t.Fatalf("decision corrections = %d, want 4", len(rows))
	}
	if !rows[2].At.Equal(t1) || !rows[3].At.Equal(t2) {
		t.Errorf("decision correction times = %v, %v; want %v, %v", rows[2].At, rows[3].At, t1, t2)
	}
	if got := corrFindDecision(t, e, noItem); !got.CorrectedAt.Equal(t2) || got.Question != "Qy" {
		t.Errorf("decision after corrections = %+v", got)
	}
}

// TestCorrectInvariantsREQ063And064 checks returned count correction keeps status,
// dependencies, order and IDs, and keeps the original content in corrections.
func TestCorrectInvariantsREQ063And064(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	engineer := e.session("engineer-1")
	unit := e.item(KindUnit, 0, "unit", 0)
	waiter := e.item(KindUnit, 0, "waiter", 0)
	if err := e.f.db.Create(&dependencyRow{
		ItemID: waiter, DependsOn: unit, Until: EventSubmitted, Blocks: StepStart, Reason: "wait for submit",
	}).Error; err != nil {
		t.Fatalf("creating dependency: %v", err)
	}
	recDecode(t, e.record("engineer-1", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "abcdef1",
	}))
	recResolveTable(e, map[string]string{"abcdef1": recFullC1})
	returnedOut := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventReturned, Note: "issues remained",
		Metrics: []ledgerRecordMetric{recMetric("returned-items", 5)},
	}))
	returnedID := EventID(returnedOut.Records[0].EventID)
	itemBefore := e.loadItem(unit)
	depsBefore := corrLoadDependencies(t, e, waiter)
	eventsBefore := e.events(unit)
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()

	out := e.correctOK("engineer-1", map[string]any{
		"event": int64(returnedID), "why": "misreported count",
		"metrics": []any{map[string]any{"name": "returned-items", "value": 3}},
	})
	if out.Event == nil || out.Event.ID != int64(returnedID) || out.Event.Event != EventReturned ||
		out.Event.Note != "issues remained" || !reflect.DeepEqual(out.Event.Metrics, map[string]float64{"returned-items": 3}) ||
		len(out.Event.Corrections) != 1 ||
		string(out.Event.Corrections[0].Before["metrics"]) != `{"returned-items":5}` {
		t.Fatalf("returned event response = %+v, want metrics 3 and before 5", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, returnedID)
	got := reportedLatestByID(t, e.f, unit, returnedID)
	if got.Metrics["returned-items"] != 3 {
		t.Fatalf("returned-items = %v, want 3", got.Metrics["returned-items"])
	}
	row, before, _ := corrLatest(t, e.f)
	corrRequireEventCorrection(t, row, e.project, returnedID, at, engineer, "misreported count")
	corrRequireKeys(t, row.Before, "metrics")
	if before.Metrics["returned-items"] == nil || *before.Metrics["returned-items"] != 5 {
		t.Errorf("before returned-items = %v, want 5", before.Metrics["returned-items"])
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(returnedID), []string{"metrics"}, at, engineer)
	itemAfter := e.loadItem(unit)
	if itemAfter.Status != EventReturned {
		t.Errorf("status = %q, want returned", itemAfter.Status)
	}
	if !reflect.DeepEqual(itemBefore, itemAfter) {
		t.Errorf("item changed: before %+v after %+v", itemBefore, itemAfter)
	}
	if depsAfter := corrLoadDependencies(t, e, waiter); !reflect.DeepEqual(depsBefore, depsAfter) {
		t.Errorf("dependencies changed: before %+v after %+v", depsBefore, depsAfter)
	}
	eventsAfter := e.events(unit)
	if len(eventsAfter) != len(eventsBefore) {
		t.Fatalf("event count changed from %d to %d", len(eventsBefore), len(eventsAfter))
	}
	for i := range eventsBefore {
		if eventsBefore[i].ID != eventsAfter[i].ID || eventsBefore[i].Position != eventsAfter[i].Position ||
			eventsBefore[i].Event != eventsAfter[i].Event || !eventsBefore[i].At.Equal(eventsAfter[i].At) ||
			eventsBefore[i].Note != eventsAfter[i].Note {
			t.Errorf("event %d changed: before %+v after %+v", i, eventsBefore[i], eventsAfter[i])
		}
	}
}

// TestCorrectLandedSegmentCommits checks replacing, clearing and failing to compute segment commits.
func TestCorrectLandedSegmentCommits(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	sid := e.session("architect-a")
	makeLanded := func(title string) (ItemID, EventID) {
		t.Helper()
		unit := e.item(KindUnit, 0, title, 0)
		event := e.event("architect-a", newEvent{
			Item: unit, Event: EventLanded, Commit: recFullC1, Base: recFullBase,
			Commits: []string{"old1", "old2"},
		})
		if rows := e.segments(event); len(rows) != 2 {
			t.Fatalf("initial segment commits = %+v, want 2", rows)
		}
		return unit, event
	}
	segmentValues := func(event EventID) []string {
		t.Helper()
		rows := e.segments(event)
		out := make([]string, len(rows))
		for i, row := range rows {
			out[i] = row.Commit
		}
		return out
	}

	unitReplace, eventReplace := makeLanded("replace")
	recResolveTable(e, map[string]string{"7654321": recFullOther})
	var calls int
	e.f.external.SegmentCommitsFn = func(_ context.Context, project external.ProjectID, tip, base string) ([]string, error) {
		calls++
		if project != e.project || tip != recFullC1 || base != recFullOther {
			t.Errorf("SegmentCommits(%d, %q, %q), want project %d, %s, %s", project, tip, base, e.project, recFullC1, recFullOther)
		}
		return []string{"new1", "new2"}, nil
	}
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()
	out := e.correctOK("architect-a", map[string]any{"event": int64(eventReplace), "why": "wrong base", "base": "7654321"})
	if out.Event == nil || out.Event.Base != recFullOther || out.Event.Event != EventLanded ||
		len(out.Event.Corrections) != 1 ||
		string(out.Event.Corrections[0].Before["base"]) != `"`+recFullBase+`"` {
		t.Fatalf("corrected landed response = %+v", out.Event)
	}
	corrRequireEventResponse(t, e, out, unitReplace, eventReplace)
	if calls != 1 {
		t.Errorf("SegmentCommits calls = %d, want 1", calls)
	}
	if got := reportedLatestByID(t, e.f, unitReplace, eventReplace); got.Base != recFullOther {
		t.Fatalf("base = %q, want %s", got.Base, recFullOther)
	}
	if got := segmentValues(eventReplace); !slices.Equal(got, []string{"new1", "new2"}) {
		t.Fatalf("segment commits = %v, want [new1 new2]", got)
	}
	row, before, _ := corrLatest(t, e.f)
	corrRequireEventCorrection(t, row, e.project, eventReplace, at, sid, "wrong base")
	corrRequireKeys(t, row.Before, "base")
	if before.Base == nil || *before.Base != recFullBase {
		t.Errorf("before base = %v, want %s", before.Base, recFullBase)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unitReplace, int64(eventReplace), []string{"base"}, at, sid)
	baseline = e.lastSeq()
	dump := dbtest.Dump(t, e.f.db)
	out = e.correctOK("architect-a", map[string]any{"event": int64(eventReplace), "why": "same", "base": "7654321"})
	if out.Event == nil || out.Event.Base != recFullOther || len(out.Event.Corrections) != 1 {
		t.Fatalf("repeated landed base response = %+v, want unchanged base and one correction", out.Event)
	}
	corrRequireEventResponse(t, e, out, unitReplace, eventReplace)
	if after := dbtest.Dump(t, e.f.db); after != dump || len(e.changes(baseline)) != 0 {
		t.Fatal("repeating the same landed base changed the database")
	}
	if calls != 2 {
		t.Errorf("same landed base called SegmentCommits %d times, want 2 total", calls)
	}

	unitUncomputable, eventUncomputable := makeLanded("uncomputable")
	e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
		return nil, apperr.New(apperr.ExternalUnavailable, "git unavailable")
	}
	baseline = e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	out = e.correctOK("architect-a", map[string]any{"event": int64(eventUncomputable), "why": "wrong base", "base": "7654321"})
	if out.Event == nil || out.Event.Base != recFullOther || len(out.Event.Corrections) != 1 ||
		string(out.Event.Corrections[0].Before["base"]) != `"`+recFullBase+`"` {
		t.Fatalf("uncomputable landed response = %+v, want base %s and correction", out.Event, recFullOther)
	}
	corrRequireEventResponse(t, e, out, unitUncomputable, eventUncomputable)
	if rows := e.segments(eventUncomputable); len(rows) != 0 {
		t.Fatalf("segment commits after uncomputable correction = %+v, want empty", rows)
	}
	if got := reportedLatestByID(t, e.f, unitUncomputable, eventUncomputable); got.Base != recFullOther {
		t.Fatalf("base = %q, want %s", got.Base, recFullOther)
	}
	row, before, _ = corrLatest(t, e.f)
	corrRequireKeys(t, row.Before, "base")
	if before.Base == nil || *before.Base != recFullBase {
		t.Errorf("before base = %v, want %s", before.Base, recFullBase)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unitUncomputable, int64(eventUncomputable), []string{"base"}, at, sid)
	recResolveTable(e, map[string]string{
		recFullC1:    recFullC1,
		recFullOther: recFullOther,
	})
	e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
		if tip != recFullC1 || base != recFullOther {
			t.Errorf("background SegmentCommits(%q, %q), want %q, %q", tip, base, recFullC1, recFullOther)
		}
		return []string{"filled"}, nil
	}
	if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
		t.Fatalf("fillSegments: %v", err)
	}
	if got := segmentValues(eventUncomputable); !slices.Equal(got, []string{"filled"}) {
		t.Fatalf("segment commits after background fill = %v, want [filled]", got)
	}

	unitClear, eventClear := makeLanded("clear")
	resolveBefore := e.f.external.callCount("ResolveCommit")
	segmentBefore := e.f.external.callCount("SegmentCommits")
	baseline = e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at = e.f.clock.Now()
	out = e.correctOK("architect-a", map[string]any{"event": int64(eventClear), "why": "no base", "base": ""})
	if out.Event == nil || out.Event.Base != "" || len(out.Event.Corrections) != 1 ||
		string(out.Event.Corrections[0].Before["base"]) != `"`+recFullBase+`"` {
		t.Fatalf("cleared landed base response = %+v, want empty base and correction", out.Event)
	}
	corrRequireEventResponse(t, e, out, unitClear, eventClear)
	if got := reportedLatestByID(t, e.f, unitClear, eventClear); got.Base != "" {
		t.Fatalf("base = %q, want empty", got.Base)
	}
	if rows := e.segments(eventClear); len(rows) != 0 {
		t.Fatalf("segment commits after clearing base = %+v, want empty", rows)
	}
	if got := e.f.external.callCount("ResolveCommit"); got != resolveBefore {
		t.Errorf("clearing base called ResolveCommit %d times", got-resolveBefore)
	}
	if got := e.f.external.callCount("SegmentCommits"); got != segmentBefore {
		t.Errorf("clearing base called SegmentCommits %d times", got-segmentBefore)
	}
	row, before, _ = corrLatest(t, e.f)
	corrRequireKeys(t, row.Before, "base")
	if before.Base == nil || *before.Base != recFullBase {
		t.Errorf("before base = %v, want %s", before.Base, recFullBase)
	}
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unitClear, int64(eventClear), []string{"base"}, at, sid)
}

// TestCorrectLandedBaseFailuresKeepSegments checks failed base corrections keep
// the old base and segment commits, and an unchanged base records only the other field.
func TestCorrectLandedBaseFailuresKeepSegments(t *testing.T) {
	t.Parallel()
	segmentValues := func(t *testing.T, e *recEnv, event EventID) []string {
		t.Helper()
		rows := e.segments(event)
		out := make([]string, len(rows))
		for i, row := range rows {
			out[i] = row.Commit
		}
		slices.Sort(out)
		return out
	}
	failures := []struct {
		name   string
		base   string
		want   apperr.Code
		detail []string
		setup  func(t *testing.T, e *recEnv)
	}{
		{
			name: "missing base", base: "9999999", want: apperr.CommitNotFound,
			detail: []string{"base", "9999999", "does not exist"},
			setup: func(_ *testing.T, e *recEnv) {
				recResolveTable(e, map[string]string{})
			},
		},
		{
			name: "base equals commit", base: "c1c1c1c", want: apperr.InvalidArgument,
			detail: []string{"base", "same commit", recFullC1},
			setup: func(t *testing.T, e *recEnv) {
				recResolveTable(e, map[string]string{"c1c1c1c": recFullC1})
				e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
					t.Error("SegmentCommits called when base equals commit")
					return nil, nil
				}
			},
		},
		{
			name: "base not ancestor", base: "7654321", want: apperr.InvalidArgument,
			detail: []string{"base", "ancestor"},
			setup: func(_ *testing.T, e *recEnv) {
				recResolveTable(e, map[string]string{"7654321": recFullOther})
				e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
					return nil, apperr.New(apperr.InvalidArgument, "base is not an ancestor of commit")
				}
			},
		},
		{
			name: "invalid hex base", base: "nothex1", want: apperr.InvalidArgument,
			detail: []string{"base", "hexadecimal", "nothex1"},
			setup: func(t *testing.T, e *recEnv) {
				e.f.external.ResolveCommitFn = func(context.Context, external.ProjectID, string) (external.Commit, external.CommitState, error) {
					t.Error("ResolveCommit called for invalid hex base")
					return external.Commit{}, external.CommitMissing, nil
				}
			},
		},
	}
	for _, tc := range failures {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newRecEnv(t)
			unit := e.item(KindUnit, 0, "unit", 0)
			event := e.event("architect-a", newEvent{
				Item: unit, Event: EventLanded, Commit: recFullC1, Base: recFullBase,
				Commits: []string{"old1", "old2"},
			})
			tc.setup(t, e)
			before := dbtest.Dump(t, e.f.db)
			detail := e.correctFail("architect-a", map[string]any{
				"event": int64(event), "why": "bad base", "base": tc.base,
			}, tc.want)
			corrRequireDetail(t, tc.name, detail, tc.detail...)
			if after := dbtest.Dump(t, e.f.db); after != before {
				t.Fatalf("%s changed the database\nbefore:\n%s\nafter:\n%s", tc.name, before, after)
			}
			if row := corrEventRow(t, e, event); row.Base != recFullBase {
				t.Errorf("base = %q, want %s", row.Base, recFullBase)
			}
			if got := segmentValues(t, e, event); !slices.Equal(got, []string{"old1", "old2"}) {
				t.Errorf("segment commits = %v, want [old1 old2]", got)
			}
		})
	}

	t.Run("same base with changed reason records only reason", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		sid := e.session("architect-a")
		unit := e.item(KindUnit, 0, "unit", 0)
		event := e.event("architect-a", newEvent{
			Item: unit, Event: EventLanded, Commit: recFullC1, Base: recFullBase,
			Reason: "old", Commits: []string{"old1", "old2"},
		})
		recResolveTable(e, map[string]string{recFullBase: recFullBase})
		calls := 0
		e.f.external.SegmentCommitsFn = func(_ context.Context, project external.ProjectID, tip, base string) ([]string, error) {
			calls++
			if project != e.project || tip != recFullC1 || base != recFullBase {
				t.Errorf("SegmentCommits(%d, %q, %q), want project %d, %s, %s", project, tip, base, e.project, recFullC1, recFullBase)
			}
			return []string{"new1", "new2"}, nil
		}
		baseline := e.lastSeq()
		e.f.clock.Advance(time.Minute)
		at := e.f.clock.Now()
		out := e.correctOK("architect-a", map[string]any{
			"event": int64(event), "why": "same base reason", "base": recFullBase, "reason": "new",
		})
		if out.Event == nil || out.Event.Reason != "new" || out.Event.Base != recFullBase ||
			len(out.Event.Corrections) != 1 || string(out.Event.Corrections[0].Before["reason"]) != `"old"` {
			t.Fatalf("same base reason response = %+v, want new reason and one reason correction", out.Event)
		}
		corrRequireEventResponse(t, e, out, unit, event)
		if calls != 1 {
			t.Errorf("SegmentCommits calls = %d, want 1", calls)
		}
		row, before, _ := corrLatest(t, e.f)
		corrRequireEventCorrection(t, row, e.project, event, at, sid, "same base reason")
		corrRequireKeys(t, row.Before, "reason")
		if before.Reason == nil || *before.Reason != "old" {
			t.Errorf("before reason = %v, want old", before.Reason)
		}
		corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"reason"}, at, sid)
		if row := corrEventRow(t, e, event); row.Base != recFullBase {
			t.Errorf("base = %q, want %s", row.Base, recFullBase)
		}
		if got := segmentValues(t, e, event); !slices.Equal(got, []string{"old1", "old2"}) {
			t.Errorf("segment commits = %v, want [old1 old2]", got)
		}
	})
}

// TestCorrectBaseUnresolvable checks a base that external lookup cannot resolve
// is kept and a landed event's segment commits are left for background filling.
func TestCorrectBaseUnresolvable(t *testing.T) {
	t.Parallel()
	outcomes := []struct {
		name  string
		state external.CommitState
		err   error
	}{
		{name: "unknown", state: external.CommitUnknown},
		{name: "error", err: apperr.New(apperr.ExternalUnavailable, "external system unavailable")},
	}
	for _, eventType := range []Event{EventSubmitted, EventLanded} {
		for _, outcome := range outcomes {
			eventType := eventType
			outcome := outcome
			t.Run(fmt.Sprintf("%s/%s", eventType, outcome.name), func(t *testing.T) {
				t.Parallel()
				e := newRecEnv(t)
				sid := e.session("architect-a")
				unit := e.item(KindUnit, 0, "unit", 0)
				var oldCommits []string
				if eventType == EventLanded {
					oldCommits = []string{"old1", "old2"}
				}
				event := e.event("architect-a", newEvent{
					Item: unit, Event: eventType, Commit: recFullC1, Base: recFullBase, Commits: oldCommits,
				})
				e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
					return external.Commit{SHA: sha}, outcome.state, outcome.err
				}
				e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
					return nil, apperr.New(apperr.ExternalUnavailable, "segment unavailable")
				}
				baseline := e.lastSeq()
				e.f.clock.Advance(time.Minute)
				at := e.f.clock.Now()
				out := e.correctOK("architect-a", map[string]any{
					"event": int64(event), "why": "unresolved base", "base": "abcdef2",
				})
				if out.Event == nil || out.Event.Base != "abcdef2" || len(out.Event.Corrections) != 1 ||
					string(out.Event.Corrections[0].Before["base"]) != `"`+recFullBase+`"` {
					t.Fatalf("corrected event base = %+v, want abcdef2 and old base before", out.Event)
				}
				corrRequireEventResponse(t, e, out, unit, event)
				if got := reportedLatestByID(t, e.f, unit, event); got.Base != "abcdef2" {
					t.Fatalf("stored base = %q, want abcdef2", got.Base)
				}
				if segs := e.segments(event); len(segs) != 0 {
					t.Fatalf("segment commits after unresolved base = %+v, want none", segs)
				}
				if got := e.f.external.callCount("SegmentCommits"); got != 1 {
					t.Errorf("SegmentCommits calls = %d, want 1", got)
				}
				row, before, _ := corrLatest(t, e.f)
				corrRequireEventCorrection(t, row, e.project, event, at, sid, "unresolved base")
				corrRequireKeys(t, row.Before, "base")
				if before.Base == nil || *before.Base != recFullBase {
					t.Errorf("before base = %v, want %s", before.Base, recFullBase)
				}
				corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), []string{"base"}, at, sid)
				if eventType == EventLanded {
					recResolveTable(e, map[string]string{
						recFullC1: recFullC1, "abcdef2": "abcdef2",
					})
					e.f.external.SegmentCommitsFn = func(_ context.Context, _ external.ProjectID, tip, base string) ([]string, error) {
						if tip != recFullC1 || base != "abcdef2" {
							t.Errorf("background SegmentCommits(%q, %q), want %q, abcdef2", tip, base, recFullC1)
						}
						return []string{"bg1", "bg2"}, nil
					}
					if err := e.f.svc.landing.fillSegments(t.Context()); err != nil {
						t.Fatalf("fillSegments: %v", err)
					}
					segs := e.segments(event)
					if len(segs) != 2 || segs[0].Commit != "bg1" || segs[1].Commit != "bg2" {
						t.Fatalf("background segment commits = %+v, want bg1 and bg2", segs)
					}
				}
			})
		}
	}
}

// TestCorrectWakesLandingAndSubscribers checks a base correction through
// ledger.correct wakes subscribers and the running landing loop, which fills
// new segment commits without a manual fillSegments call.
func TestCorrectWakesLandingAndSubscribers(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	event := e.event("architect-a", newEvent{
		Item: unit, Event: EventLanded, Commit: recFullC1, Base: recFullBase,
		Commits: []string{"old1", "old2"},
	})
	recResolveTable(e, map[string]string{
		"7654321":    recFullOther,
		recFullC1:    recFullC1,
		recFullOther: recFullOther,
	})
	var callsMu sync.Mutex
	segmentCalls := 0
	e.f.external.SegmentCommitsFn = func(_ context.Context, project external.ProjectID, tip, base string) ([]string, error) {
		callsMu.Lock()
		segmentCalls++
		call := segmentCalls
		callsMu.Unlock()
		if call == 1 {
			return nil, apperr.New(apperr.ExternalUnavailable, "segment unavailable")
		}
		if project != e.project || tip != recFullC1 || base != recFullOther {
			t.Errorf("SegmentCommits(%d, %q, %q), want project %d, %s, %s", project, tip, base, e.project, recFullC1, recFullOther)
		}
		return []string{"new1", "new2"}, nil
	}
	segmentValues := func() []string {
		rows := e.segments(event)
		out := make([]string, len(rows))
		for i, row := range rows {
			out[i] = row.Commit
		}
		slices.Sort(out)
		return out
	}

	startLandingService(t, e.f.svc, t.Context())
	landingLoopWaitIdle(t, e.f.svc)
	if got := e.f.external.callCount("SegmentCommits"); got != 0 {
		t.Fatalf("SegmentCommits calls before correction = %d, want 0", got)
	}
	signals := e.f.svc.Subscribe()
	e.f.clock.Advance(time.Minute)
	out := e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "wake landing", "base": "7654321",
	})
	if out.Event == nil || out.Event.Base != recFullOther || len(out.Event.Corrections) != 1 ||
		string(out.Event.Corrections[0].Before["base"]) != `"`+recFullBase+`"` {
		t.Fatalf("corrected event response = %+v", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	select {
	case <-signals:
	case <-time.After(2 * time.Second):
		t.Fatal("event correction did not wake subscribers")
	}
	landingLoopWaitFor(t, "segment commits filled by the woken landing loop", func() bool {
		got := segmentValues()
		return slices.Equal(got, []string{"new1", "new2"})
	})
	landingLoopWaitIdle(t, e.f.svc)
	callsMu.Lock()
	calls := segmentCalls
	callsMu.Unlock()
	if calls != 2 {
		t.Errorf("SegmentCommits calls = %d, want correction failure and background fill", calls)
	}
	if got := segmentValues(); !slices.Equal(got, []string{"new1", "new2"}) {
		t.Fatalf("segment commits after wake = %v, want [new1 new2]", got)
	}
}

// TestCorrectDecisionFailEachWrite checks every write step of a decision
// correction rolls back all decision state.
func TestCorrectDecisionFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	decision := corrUserDecision(t, e, "architect-a", unit, "Q1", "A", []string{"A", "B"}, "because", "revert")
	baseline := e.lastSeq()
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()
	input := map[string]any{
		"decision": int64(decision), "why": "fix decision", "question": "Q2", "choice": "B",
	}
	var out ledgerCorrectOutput
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		res := e.correct("architect-a", input)
		if res.Status != http.StatusOK {
			return fmt.Errorf("status %d code %q body %s", res.Status, res.Code, res.Body)
		}
		if err := json.Unmarshal(res.Body, &out); err != nil {
			return fmt.Errorf("decoding correction response %s: %w", res.Body, err)
		}
		return nil
	})
	if out.Decision == nil || out.Decision.Question != "Q2" || out.Decision.Choice != "B" ||
		!slices.Equal(out.Decision.Options, []string{"A", "B"}) || out.Decision.Reason != "because" ||
		out.Decision.Undo != "revert" || len(out.Decision.Corrections) != 1 {
		t.Fatalf("corrected decision response = %+v", out.Decision)
	}
	corrRequireDecisionResponse(t, e, out, decision, unit)
	got := corrFindDecision(t, e, decision)
	if got.Question != "Q2" || got.Choice != "B" || !slices.Equal(got.Options, []string{"A", "B"}) ||
		got.Reason != "because" || got.Undo != "revert" || got.Source != "user" || !got.CorrectedAt.Equal(at) {
		t.Errorf("corrected decision = %+v", got)
	}
	rows := corrRows(t, e.f)
	if len(rows) != 1 {
		t.Fatalf("decision corrections = %d, want 1", len(rows))
	}
	corrRequireDecisionCorrection(t, rows[0], e.project, decision, at, sid, "fix decision")
	corrRequireKeys(t, rows[0].Before, "question", "choice")
	corrRequireSingleChange(t, e, baseline, ChangeDecisionCorrected, e.project, unit, int64(decision), []string{"question", "choice"}, at, sid)
}

// TestCorrectUnwrittenFieldsUnchanged checks corrections leave fields not
// written in the request unchanged, including event commit/base/branch/assignee
// and decision options/reason/undo.
func TestCorrectUnwrittenFieldsUnchanged(t *testing.T) {
	t.Parallel()

	t.Run("event keeps unwritten commit base branch and assignee", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		sid := e.session("architect-a")
		unit := e.item(KindUnit, 0, "unit", 0)
		commitAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		occurredAt := time.Date(2026, 1, 1, 11, 30, 0, 0, time.UTC)
		event := e.event("architect-a", newEvent{
			Item: unit, Event: EventSubmitted, Commit: recFullC1, CommitAt: commitAt, Base: recFullBase,
			Branch: "feature/keep", Assignee: sid, Note: "keep note", Reason: "old reason", OccurredAt: occurredAt,
		})
		before := corrEventRow(t, e, event)
		if before.Commit != recFullC1 || before.Base != recFullBase || before.Branch != "feature/keep" ||
			before.Assignee == nil || *before.Assignee != sid || before.CommitAt == nil ||
			!before.CommitAt.Equal(commitAt) || before.Note != "keep note" || before.OccurredAt == nil ||
			!before.OccurredAt.Equal(occurredAt) {
			t.Fatalf("fixture event row = %+v, want commit, base, branch, assignee, note and times", before)
		}
		expected := before
		expected.Reason = "new reason"
		e.f.clock.Advance(time.Minute)
		out := e.correctOK("architect-a", map[string]any{
			"event": int64(event), "why": "fix reason", "reason": "new reason",
		})
		after := corrEventRow(t, e, event)
		if !reflect.DeepEqual(expected, after) {
			t.Fatalf("event row after correction = %+v, want only reason changed from %+v", after, before)
		}
		if out.Event == nil || out.Event.Commit != recFullC1 || out.Event.Base != recFullBase ||
			out.Event.Branch != "feature/keep" || out.Event.Assignee == nil || *out.Event.Assignee != "architect-a" ||
			out.Event.Note != "keep note" || out.Event.CommitAt == nil || !out.Event.CommitAt.Equal(commitAt) ||
			out.Event.OccurredAt == nil || !out.Event.OccurredAt.Equal(occurredAt) {
			t.Fatalf("event correction response = %+v, want unwritten fields preserved", out.Event)
		}
		corrRequireEventResponse(t, e, out, unit, event)
		rec := reportedLatestByID(t, e.f, unit, event)
		if rec.Commit != recFullC1 || rec.Base != recFullBase || rec.Branch != "feature/keep" ||
			rec.Assignee != sid || rec.Note != "keep note" || !rec.CommitAt.Equal(commitAt) ||
			!rec.OccurredAt.Equal(occurredAt) || rec.Reason != "new reason" {
			t.Errorf("record after correction = %+v, want unwritten fields preserved", rec)
		}
	})

	t.Run("decision keeps unwritten options reason and undo", func(t *testing.T) {
		t.Parallel()
		e := newRecEnv(t)
		unit := e.item(KindUnit, 0, "unit", 0)
		decision := corrUserDecision(t, e, "architect-a", unit, "Keep question?", "A",
			[]string{"A", "B"}, "because", "revert")
		before := corrDecisionRow(t, e, decision)
		original := corrFindDecision(t, e, decision)
		if before.Source != "user" || !slices.Equal(original.Options, []string{"A", "B"}) ||
			before.Reason != "because" || before.Undo != "revert" {
			t.Fatalf("fixture decision = %+v record = %+v, want options, reason and undo", original, before)
		}
		expected := before
		expected.Choice = "B"
		e.f.clock.Advance(time.Minute)
		out := e.correctOK("architect-a", map[string]any{
			"decision": int64(decision), "why": "fix choice", "choice": "B",
		})
		after := corrDecisionRow(t, e, decision)
		if !reflect.DeepEqual(expected, after) {
			t.Fatalf("decision row after correction = %+v, want only choice changed from %+v", after, before)
		}
		if out.Decision == nil || out.Decision.Question != "Keep question?" || out.Decision.Choice != "B" ||
			out.Decision.Source != "user" || !slices.Equal(out.Decision.Options, []string{"A", "B"}) ||
			out.Decision.Reason != "because" || out.Decision.Undo != "revert" ||
			len(out.Decision.Corrections) != 1 ||
			string(out.Decision.Corrections[0].Before["choice"]) != `"A"` {
			t.Fatalf("decision correction response = %+v, want unwritten fields preserved", out.Decision)
		}
		corrRequireDecisionResponse(t, e, out, decision, unit)
		got := corrFindDecision(t, e, decision)
		if got.Question != "Keep question?" || got.Choice != "B" || !slices.Equal(got.Options, []string{"A", "B"}) ||
			got.Reason != "because" || got.Undo != "revert" || got.Source != "user" {
			t.Errorf("decision after correction = %+v, want unwritten fields preserved", got)
		}
	})
}

// TestCorrectFixedMetrics checks updating and removing every fixed metric name
// on an event that allows it.
func TestCorrectFixedMetrics(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		event   ledgerRecordInput
		initial float64
		changed float64
	}{
		{name: "tokens", event: ledgerRecordInput{Event: EventCompleted}, initial: 2, changed: 5},
		{name: "plan-declared-items", event: ledgerRecordInput{Event: EventDispatched, Assignee: "architect-a"}, initial: 1, changed: 3},
		{name: "plan-code-lines", event: ledgerRecordInput{Event: EventReplanned, Note: "plan"}, initial: 10, changed: 25},
		{name: "plan-files", event: ledgerRecordInput{Event: EventDispatched, Assignee: "architect-a"}, initial: 2, changed: 4},
		{name: "returned-items", event: ledgerRecordInput{Event: EventReturned, Note: "returned"}, initial: 1, changed: 3},
		{name: "handled-items", event: ledgerRecordInput{Event: EventSubmitted, Note: "submitted"}, initial: 0, changed: 2},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newRecEnv(t)
			sid := e.session("architect-a")
			unit := e.item(KindUnit, 0, "unit", 0)
			in := tc.event
			in.Items = []string{fmt.Sprint(unit)}
			in.Metrics = []ledgerRecordMetric{recMetric(tc.name, tc.initial)}
			recorded := recDecode(t, e.record("architect-a", in))
			eventID := EventID(recorded.Records[0].EventID)
			eventBefore := corrEventRow(t, e, eventID)
			registeredAt := eventBefore.At
			findMetric := func() (metricRow, bool) {
				for _, row := range e.metrics(unit) {
					if row.Name == tc.name && row.EventID != nil && *row.EventID == eventID {
						return row, true
					}
				}
				return metricRow{}, false
			}
			row, ok := findMetric()
			if !ok {
				t.Fatalf("metric %q missing before correction", tc.name)
			}
			if row.Value != tc.initial || row.ProjectID != e.project || row.ItemID == nil || *row.ItemID != unit ||
				!row.At.Equal(registeredAt) {
				t.Fatalf("initial metric row = %+v, want %s = %v at event time %v", row, tc.name, tc.initial, registeredAt)
			}

			baseline := e.lastSeq()
			e.f.clock.Advance(time.Minute)
			at := e.f.clock.Now()
			out := e.correctOK("architect-a", map[string]any{
				"event": int64(eventID), "why": "update fixed metric",
				"metrics": []any{map[string]any{"name": tc.name, "value": tc.changed}},
			})
			if out.Event == nil || out.Event.Metrics[tc.name] != tc.changed || len(out.Event.Corrections) != 1 {
				t.Fatalf("updated fixed metric response = %+v, want %s = %v", out.Event, tc.name, tc.changed)
			}
			corrRequireEventResponse(t, e, out, unit, eventID)
			row, ok = findMetric()
			if !ok {
				t.Fatalf("metric %q missing after update", tc.name)
			}
			if row.Value != tc.changed || row.ProjectID != e.project || row.ItemID == nil || *row.ItemID != unit ||
				row.EventID == nil || *row.EventID != eventID || !row.At.Equal(registeredAt) {
				t.Errorf("updated metric row = %+v, want %s = %v at event time %v", row, tc.name, tc.changed, registeredAt)
			}
			corrRow, before, _ := corrLatest(t, e.f)
			corrRequireEventCorrection(t, corrRow, e.project, eventID, at, sid, "update fixed metric")
			corrRequireKeys(t, corrRow.Before, "metrics")
			if before.Metrics[tc.name] == nil || *before.Metrics[tc.name] != tc.initial {
				t.Errorf("before updated %s = %v, want %v", tc.name, before.Metrics[tc.name], tc.initial)
			}
			corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(eventID), []string{"metrics"}, at, sid)

			e.f.clock.Advance(time.Minute)
			at = e.f.clock.Now()
			baseline = e.lastSeq()
			out = e.correctOK("architect-a", map[string]any{
				"event": int64(eventID), "why": "remove fixed metric",
				"metrics": []any{map[string]any{"name": tc.name, "value": nil}},
			})
			if out.Event == nil || len(out.Event.Corrections) != 2 {
				t.Fatalf("removed fixed metric response = %+v, want two corrections", out.Event)
			}
			if _, exists := out.Event.Metrics[tc.name]; exists {
				t.Errorf("removed metric response still has %q: %v", tc.name, out.Event.Metrics)
			}
			corrRequireEventResponse(t, e, out, unit, eventID)
			if row, ok := findMetric(); ok {
				t.Fatalf("metric %q still present after null removal: %+v", tc.name, row)
			}
			corrRow, before, _ = corrLatest(t, e.f)
			corrRequireEventCorrection(t, corrRow, e.project, eventID, at, sid, "remove fixed metric")
			corrRequireKeys(t, corrRow.Before, "metrics")
			if before.Metrics[tc.name] == nil || *before.Metrics[tc.name] != tc.changed {
				t.Errorf("before removed %s = %v, want %v", tc.name, before.Metrics[tc.name], tc.changed)
			}
			corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(eventID), []string{"metrics"}, at, sid)
			eventAfter := corrEventRow(t, e, eventID)
			if eventAfter.ID != eventBefore.ID || eventAfter.Event != eventBefore.Event || !eventAfter.At.Equal(registeredAt) {
				t.Errorf("event row changed after metric correction: before %+v after %+v", eventBefore, eventAfter)
			}
		})
	}
}

type corrCallResult struct {
	out ledgerCorrectOutput
	err error
}

func corrStartDirect(t *testing.T, e *recEnv, ctx context.Context, in ledgerCorrectInput) <-chan corrCallResult {
	t.Helper()
	results := make(chan corrCallResult, 1)
	go func() {
		out, err := e.f.svc.correct(ctx, in)
		results <- corrCallResult{out: out, err: err}
	}()
	return results
}

func corrAwaitResult(t *testing.T, results <-chan corrCallResult) corrCallResult {
	t.Helper()
	select {
	case result := <-results:
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("correction did not return within 3s")
		return corrCallResult{}
	}
}

func corrPostCorrect(t *testing.T, assembly *recDrainAssembly, payload []byte) <-chan recHTTPOutcome {
	t.Helper()
	outcomes := make(chan recHTTPOutcome, 1)
	go func() {
		response, err := assembly.postTo(context.Background(), "/api/v1/ledger/correct", payload)
		outcomes <- recHTTPOutcome{response: response, err: err}
	}()
	return outcomes
}

// TestCorrectExternalControl checks correction base lookups obey cancellation,
// draining and stopping for ResolveCommit and SegmentCommits.
func TestCorrectExternalControl(t *testing.T) {
	t.Parallel()
	corrEvent := func(t *testing.T, e *recEnv) (ItemID, EventID) {
		t.Helper()
		unit := e.item(KindUnit, 0, "unit", 0)
		event := e.event("architect-a", newEvent{
			Item: unit, Event: EventSubmitted, Commit: recFullC1, Base: recFullBase,
		})
		return unit, event
	}
	corrInput := func(event EventID) ledgerCorrectInput {
		return ledgerCorrectInput{Event: corrInt64(int64(event)), Why: "fix base", Base: corrString("abcdef2")}
	}

	for _, method := range []string{"ResolveCommit", "SegmentCommits"} {
		method := method
		t.Run(method+"/cancel", func(t *testing.T) {
			t.Parallel()
			e := newRecEnv(t)
			e.session("architect-a")
			_, event := corrEvent(t, e)
			hang := newRecHang(t)
			if method == "ResolveCommit" {
				e.f.external.ResolveCommitFn = func(ctx context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
					return external.Commit{}, external.CommitUnknown, hang.block(ctx)
				}
			} else {
				recResolveTable(e, map[string]string{"abcdef2": recFullC2})
				e.f.external.SegmentCommitsFn = func(ctx context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
					return nil, hang.block(ctx)
				}
			}
			before := dbtest.Dump(t, e.f.db)
			ctx, cancel := context.WithCancel(withSession(context.Background(), "architect-a"))
			results := corrStartDirect(t, e, ctx, corrInput(event))
			hang.requireEntered(t)
			cancel()
			result := corrAwaitResult(t, results)
			if !errors.Is(result.err, context.Canceled) {
				t.Fatalf("correction error = %v, want context.Canceled", result.err)
			}
			hang.requireCanceled(t)
			recRequireUnchanged(t, e, before)
		})

		t.Run(method+"/drain returns stopping", func(t *testing.T) {
			t.Parallel()
			e := newRecEnv(t)
			e.session("architect-a")
			_, event := corrEvent(t, e)
			hang := newRecHang(t)
			if method == "ResolveCommit" {
				e.f.external.ResolveCommitFn = func(ctx context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
					return external.Commit{}, external.CommitUnknown, hang.block(ctx)
				}
			} else {
				recResolveTable(e, map[string]string{"abcdef2": recFullC2})
				e.f.external.SegmentCommitsFn = func(ctx context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
					return nil, hang.block(ctx)
				}
			}
			before := dbtest.Dump(t, e.f.db)
			assembly := newRecDrainAssembly(t, e)
			payload, err := json.Marshal(corrInput(event))
			recMust(t, err, "encoding the correct request")
			outcomes := corrPostCorrect(t, assembly, payload)
			hang.requireEntered(t)
			assembly.startDrain()
			select {
			case outcome := <-outcomes:
				recAwaitStopping(t, outcome)
			case <-time.After(2 * time.Second):
				t.Fatal("correction did not return stopping within 2s after drain began")
			}
			hang.requireCanceled(t)
			if err := assembly.stop(); err != nil {
				t.Fatalf("stopping the listener assembly: %v", err)
			}
			recRequireUnchanged(t, e, before)
		})

		t.Run(method+"/external stopping", func(t *testing.T) {
			t.Parallel()
			e := newRecEnv(t)
			e.session("architect-a")
			_, event := corrEvent(t, e)
			if method == "ResolveCommit" {
				e.f.external.ResolveCommitFn = func(context.Context, external.ProjectID, string) (external.Commit, external.CommitState, error) {
					return external.Commit{}, "", apperr.New(apperr.Stopping, "service is stopping")
				}
			} else {
				recResolveTable(e, map[string]string{"abcdef2": recFullC2})
				e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
					return nil, apperr.New(apperr.Stopping, "service is stopping")
				}
			}
			before := dbtest.Dump(t, e.f.db)
			out, err := e.f.svc.correct(withSession(t.Context(), "architect-a"), corrInput(event))
			if code, ok := apperr.CodeOf(err); !ok || code != apperr.Stopping {
				t.Fatalf("correction error = %v (out %+v), want stopping", err, out)
			}
			recRequireUnchanged(t, e, before)
		})
	}
}

// TestCorrectFailEachWrite checks every write step rolls back all correction state.
func TestCorrectFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	created := e.events(unit)[0].ID
	decision := reportedDecision(t, e.f, e.project, "cause")
	occ0 := time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC)
	at0 := e.f.clock.Now()
	event := e.event("architect-a", newEvent{
		Item: unit, Event: EventLanded, Commit: recFullC1, Base: recFullBase, Reason: "old reason",
		Note: "old note", OccurredAt: occ0,
		Causes:  []Cause{reportedWantCause("event", int64(created))},
		Commits: []string{"old1", "old2"},
	})
	corrAddMetric(t, e, e.project, unit, event, "tokens", 5, at0)
	corrAddMetric(t, e, e.project, unit, event, "remove-me", 3, at0)
	corrAddMetric(t, e, e.project, unit, event, "keep", 4, at0)
	recResolveTable(e, map[string]string{"7654321": recFullOther})
	e.f.external.SegmentCommitsFn = func(_ context.Context, project external.ProjectID, tip, base string) ([]string, error) {
		if project != e.project || tip != recFullC1 || base != recFullOther {
			t.Errorf("SegmentCommits(%d, %q, %q), want project %d, %s, %s", project, tip, base, e.project, recFullC1, recFullOther)
		}
		return []string{"segA", "segB"}, nil
	}
	e.f.clock.Advance(time.Minute)
	at := e.f.clock.Now()
	baseline := e.lastSeq()
	occ1 := occ0.Add(time.Hour)
	input := map[string]any{
		"event": int64(event), "why": "fix all fields",
		"reason": "new reason", "note": "new note", "occurred_at": occ1.Format(time.RFC3339),
		"base":   "7654321",
		"causes": []ledgerCauseInput{reportedCause("decision", int64(decision))},
		"metrics": []any{
			map[string]any{"name": "tokens", "value": 7},
			map[string]any{"name": "remove-me", "value": nil},
			map[string]any{"name": "new-metric", "value": 2.5},
		},
	}
	var out ledgerCorrectOutput
	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		res := e.correct("architect-a", input)
		if res.Status != http.StatusOK {
			return fmt.Errorf("status %d code %q body %s", res.Status, res.Code, res.Body)
		}
		if err := json.Unmarshal(res.Body, &out); err != nil {
			return fmt.Errorf("decoding correction response %s: %w", res.Body, err)
		}
		return nil
	})
	rec := reportedLatestByID(t, e.f, unit, event)
	if rec.Reason != "new reason" || rec.Note != "new note" || !rec.OccurredAt.Equal(occ1) ||
		rec.Base != recFullOther ||
		!reflect.DeepEqual(rec.Causes, []Cause{reportedWantCause("decision", int64(decision))}) ||
		!reflect.DeepEqual(rec.Metrics, map[string]float64{"tokens": 7, "new-metric": 2.5, "keep": 4}) {
		t.Errorf("event after correction = %+v", rec)
	}
	rows := e.segments(event)
	gotSegments := make([]string, len(rows))
	for i, row := range rows {
		gotSegments[i] = row.Commit
	}
	if !slices.Equal(gotSegments, []string{"segA", "segB"}) {
		t.Errorf("segment commits = %v, want [segA segB]", gotSegments)
	}
	corrections := corrRows(t, e.f)
	if len(corrections) != 1 {
		t.Fatalf("corrections = %d, want 1", len(corrections))
	}
	corrRequireEventCorrection(t, corrections[0], e.project, event, at, sid, "fix all fields")
	fields := []string{"reason", "causes", "note", "occurred_at", "base", "metrics"}
	corrRequireKeys(t, corrections[0].Before, fields...)
	_, before, _ := corrLatest(t, e.f)
	if before.Reason == nil || *before.Reason != "old reason" || before.Note == nil || *before.Note != "old note" ||
		before.Base == nil || *before.Base != recFullBase {
		t.Errorf("before scalar fields = %+v", before)
	}
	if got := corrBeforeTime(t, before.OccurredAt); !got.Equal(occ0) {
		t.Errorf("before occurred_at = %v, want %v", got, occ0)
	}
	wantBeforeCauses := []causeJSON{{Kind: "event", ID: int64(created)}}
	if before.Causes == nil || !reflect.DeepEqual(*before.Causes, wantBeforeCauses) {
		t.Errorf("before causes = %v", before.Causes)
	}
	if before.Metrics["tokens"] == nil || *before.Metrics["tokens"] != 5 ||
		before.Metrics["remove-me"] == nil || *before.Metrics["remove-me"] != 3 {
		t.Errorf("before metrics = %v", before.Metrics)
	}
	if value, ok := before.Metrics["new-metric"]; !ok || value != nil {
		t.Errorf("before new-metric = (%v, %v), want null", value, ok)
	}
	if _, ok := before.Metrics["keep"]; ok {
		t.Errorf("before contains untouched keep: %v", before.Metrics)
	}
	if out.Event == nil || out.Event.Reason != "new reason" || out.Event.Note != "new note" ||
		out.Event.Base != recFullOther || out.Event.OccurredAt == nil || !out.Event.OccurredAt.Equal(occ1) ||
		!reflect.DeepEqual(out.Event.Metrics, map[string]float64{"tokens": 7, "new-metric": 2.5, "keep": 4}) ||
		len(out.Event.Corrections) != 1 || !out.Event.Corrections[0].At.Equal(at) ||
		out.Event.Corrections[0].By != "architect-a" || out.Event.Corrections[0].Why != "fix all fields" {
		t.Fatalf("corrected event response = %+v", out.Event)
	}
	for _, field := range fields {
		if _, ok := out.Event.Corrections[0].Before[field]; !ok {
			t.Errorf("response correction before lacks %q: %+v", field, out.Event.Corrections[0].Before)
		}
	}
	if string(out.Event.Corrections[0].Before["reason"]) != `"old reason"` ||
		string(out.Event.Corrections[0].Before["note"]) != `"old note"` ||
		string(out.Event.Corrections[0].Before["base"]) != `"`+recFullBase+`"` {
		t.Errorf("response correction before = %+v", out.Event.Corrections[0].Before)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	corrRequireSingleChange(t, e, baseline, ChangeEventCorrected, e.project, unit, int64(event), fields, at, sid)
}

// TestCorrectionsCount checks Corrections counts event and decision corrections in the project since a time.
func TestCorrectionsCount(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	e.session("architect-a")
	other := e.addProject("other/lib")
	unit := e.item(KindUnit, 0, "unit", 0)
	event := e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Reason: "r0"})
	decision := e.userDecision("architect-a", unit, "", "Q1", "C1")
	otherUnit := e.itemIn(other, KindUnit, 0, "other", 0)
	otherEvent := e.event("architect-a", newEvent{Item: otherUnit, Event: EventApproved, Reason: "o0"})

	t0 := e.f.clock.Now()
	e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "first", "reason": "r1"})
	e.f.clock.Advance(time.Minute)
	t1 := e.f.clock.Now()
	e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "second", "reason": "r2"})
	e.correctOK("architect-a", map[string]any{"decision": int64(decision), "why": "decision", "question": "Q2"})
	e.correctOK("architect-a", map[string]any{"event": int64(otherEvent), "why": "other", "reason": "o1"})

	var logBuf bytes.Buffer
	e.f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	count := func(project external.ProjectID, since time.Time) int {
		t.Helper()
		var got int
		err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
			var readErr error
			got, readErr = e.f.svc.Corrections(tx, project, since)
			return readErr
		})
		if err != nil {
			t.Fatalf("counting corrections: %v", err)
		}
		return got
	}
	if got := count(e.project, time.Time{}); got != 3 {
		t.Errorf("Corrections(zero) = %d, want 3", got)
	}
	if got := count(e.project, t0); got != 3 {
		t.Errorf("Corrections(t0) = %d, want 3 (equal time included)", got)
	}
	if got := count(e.project, t0.Add(time.Second)); got != 2 {
		t.Errorf("Corrections(t0+1s) = %d, want 2", got)
	}
	if got := count(e.project, t1); got != 2 {
		t.Errorf("Corrections(t1) = %d, want 2", got)
	}
	if got := count(e.project, t1.Add(time.Second)); got != 0 {
		t.Errorf("Corrections(t1+1s) = %d, want 0", got)
	}
	if got := count(other, t0); got != 1 {
		t.Errorf("Corrections(other project) = %d, want 1", got)
	}
	if logBuf.Len() != 0 {
		t.Errorf("successful Corrections wrote logs: %q", logBuf.String())
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	since := t1
	if got, err := e.f.svc.Corrections(e.f.db.WithContext(ctx), e.project, since); !errors.Is(err, context.Canceled) || got != 0 {
		t.Errorf("Corrections with canceled context = (%d, %v), want (0, context canceled)", got, err)
	}
	if logBuf.Len() != 0 {
		t.Errorf("canceled Corrections wrote logs: %q", logBuf.String())
	}

	const callbackName = "ledger-test-fail-corrections-count"
	if err := e.f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "corrections" {
			tx.AddError(errors.New("corrections count injected failure"))
		}
	}); err != nil {
		t.Fatalf("registering corrections count failure: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Query().Remove(callbackName); err != nil {
			t.Errorf("removing corrections count failure: %v", err)
		}
	})
	if got, err := e.f.svc.Corrections(e.f.db, e.project, since); err == nil || got != 0 {
		t.Errorf("Corrections with failed query = (%d, %v), want (0, error)", got, err)
	}
	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("failed Corrections log lines = %q, want one Warn record", logBuf.String())
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("decoding Corrections log %q: %v", lines[0], err)
	}
	if record["level"] != "WARN" {
		t.Errorf("Corrections log level = %v, want WARN", record["level"])
	}
	if record["msg"] != "ledger: counting corrections failed" {
		t.Errorf("Corrections log msg = %v", record["msg"])
	}
	if got, ok := record["project"].(float64); !ok || got != float64(e.project) {
		t.Errorf("Corrections log project = %v, want %d", record["project"], e.project)
	}
	sinceText, ok := record["since"].(string)
	if !ok {
		t.Errorf("Corrections log since = %v, want time string", record["since"])
	} else if parsed, err := time.Parse(time.RFC3339Nano, sinceText); err != nil || !parsed.Equal(since.UTC()) {
		t.Errorf("Corrections log since = %q (parsed %v, err %v), want %v", sinceText, parsed, err, since.UTC())
	}
	errText, _ := record["error"].(string)
	if !strings.Contains(errText, "corrections count injected failure") {
		t.Errorf("Corrections log error = %v, want corrections count injected failure", record["error"])
	}
}

// TestCorrectDuplicateInitialVersion checks duplicate detection compares the originally registered version.
func TestCorrectDuplicateInitialVersion(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	sid := e.session("architect-a")

	unit := e.item(KindUnit, 0, "note", 0)
	first := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventCompleted, Note: "first",
	}))
	event := EventID(first.Records[0].EventID)
	e.f.clock.Advance(time.Minute)
	e.correctOK("architect-a", map[string]any{"event": int64(event), "why": "fix note", "note": "second"})
	countBefore := len(e.events(unit))
	retryOriginal := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventCompleted, Note: "first",
	}))
	if !retryOriginal.Records[0].Duplicate || EventID(retryOriginal.Records[0].EventID) != event {
		t.Fatalf("retry original note = %+v, want duplicate %d", retryOriginal.Records[0], event)
	}
	if len(e.events(unit)) != countBefore {
		t.Fatalf("retry original note added an event")
	}
	retryCorrected := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventCompleted, Note: "second",
	}))
	if retryCorrected.Records[0].Duplicate || EventID(retryCorrected.Records[0].EventID) == event {
		t.Fatalf("retry corrected note = %+v, want a new event distinct from %d", retryCorrected.Records[0], event)
	}
	if len(e.events(unit)) != countBefore+1 {
		t.Fatalf("retry corrected note event count = %d, want %d", len(e.events(unit)), countBefore+1)
	}

	multiUnit := e.item(KindUnit, 0, "multi-note", 0)
	multiFirst := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(multiUnit)}, Event: EventCompleted, Note: "a",
	}))
	multiEvent := EventID(multiFirst.Records[0].EventID)
	e.f.clock.Advance(time.Minute)
	e.correctOK("architect-a", map[string]any{"event": int64(multiEvent), "why": "b", "note": "b"})
	e.f.clock.Advance(time.Minute)
	e.correctOK("architect-a", map[string]any{"event": int64(multiEvent), "why": "c", "note": "c"})
	retryMultiOriginal := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(multiUnit)}, Event: EventCompleted, Note: "a",
	}))
	if !retryMultiOriginal.Records[0].Duplicate || EventID(retryMultiOriginal.Records[0].EventID) != multiEvent {
		t.Fatalf("retry original multi note = %+v, want duplicate %d", retryMultiOriginal.Records[0], multiEvent)
	}
	retryMultiCorrected := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(multiUnit)}, Event: EventCompleted, Note: "c",
	}))
	if retryMultiCorrected.Records[0].Duplicate || EventID(retryMultiCorrected.Records[0].EventID) == multiEvent {
		t.Fatalf("retry corrected multi note = %+v, want new event distinct from %d", retryMultiCorrected.Records[0], multiEvent)
	}

	deleteUnit := e.item(KindUnit, 0, "deleted", 0)
	deleteFirst := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(deleteUnit)}, Event: EventCompleted, Note: "gone",
	}))
	deletedEvent := EventID(deleteFirst.Records[0].EventID)
	e.correctOK("architect-a", map[string]any{"event": int64(deletedEvent), "why": "fix", "note": "gone2"})
	e.deleteEvent(deletedEvent, sid, "wrong")
	again := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(deleteUnit)}, Event: EventCompleted, Note: "gone",
	}))
	if again.Records[0].Duplicate || EventID(again.Records[0].EventID) == deletedEvent {
		t.Fatalf("register after delete = %+v, want new event distinct from %d", again.Records[0], deletedEvent)
	}

	recResolveTable(e, map[string]string{
		"abcdef1": recFullC1,
		"1234567": recFullBase,
		"7654321": recFullOther,
	})
	e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
		return []string{"seg"}, nil
	}
	landedUnit := e.item(KindUnit, 0, "landed", 0)
	landedFirst := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(landedUnit)}, Event: EventLanded, Commit: "abcdef1", Base: "1234567",
	}))
	landedEvent := EventID(landedFirst.Records[0].EventID)
	e.f.clock.Advance(time.Minute)
	e.correctOK("architect-a", map[string]any{"event": int64(landedEvent), "why": "wrong base", "base": "7654321"})
	retryLandedOriginal := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(landedUnit)}, Event: EventLanded, Commit: "abcdef1", Base: "1234567",
	}))
	if !retryLandedOriginal.Records[0].Duplicate || EventID(retryLandedOriginal.Records[0].EventID) != landedEvent {
		t.Fatalf("retry original base = %+v, want duplicate %d", retryLandedOriginal.Records[0], landedEvent)
	}
	retryLandedCorrected := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(landedUnit)}, Event: EventLanded, Commit: "abcdef1", Base: "7654321",
	}))
	if retryLandedCorrected.Records[0].Duplicate || EventID(retryLandedCorrected.Records[0].EventID) == landedEvent {
		t.Fatalf("retry corrected base = %+v, want new event distinct from %d", retryLandedCorrected.Records[0], landedEvent)
	}

	submittedUnit := e.item(KindUnit, 0, "submitted", 0)
	submittedFirst := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(submittedUnit)}, Event: EventSubmitted, Commit: "abcdef1", Base: "1234567",
	}))
	submittedEvent := EventID(submittedFirst.Records[0].EventID)
	e.f.clock.Advance(time.Minute)
	e.correctOK("architect-a", map[string]any{"event": int64(submittedEvent), "why": "wrong base", "base": "7654321"})
	for _, base := range []string{"1234567", "7654321"} {
		retry := recDecode(t, e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(submittedUnit)}, Event: EventSubmitted, Commit: "abcdef1", Base: base,
		}))
		if !retry.Records[0].Duplicate || EventID(retry.Records[0].EventID) != submittedEvent {
			t.Errorf("retry submitted base %s = %+v, want duplicate %d", base, retry.Records[0], submittedEvent)
		}
	}
	submittedCount := 0
	for _, row := range e.events(submittedUnit) {
		if row.Event == EventSubmitted {
			submittedCount++
		}
	}
	if submittedCount != 1 {
		t.Errorf("submitted events = %d, want 1", submittedCount)
	}

	original := e.userDecision("architect-a", 0, "", "Q1", "C1")
	e.f.clock.Advance(time.Minute)
	e.correctOK("architect-a", map[string]any{"decision": int64(original), "why": "fix question", "question": "Q2"})
	if got := e.userDecision("architect-a", 0, "", "Q1", "C1"); got != original {
		t.Fatalf("retry original question returned %d, want %d", got, original)
	}
	if got := e.userDecision("architect-a", 0, "", "Q2", "C1"); got == original {
		t.Fatalf("retry corrected question returned original %d, want new decision", original)
	}
	choiceOrig := e.userDecision("architect-a", 0, "", "CQ", "X")
	e.f.clock.Advance(time.Minute)
	e.correctOK("architect-a", map[string]any{"decision": int64(choiceOrig), "why": "fix choice", "choice": "Y"})
	if got := e.userDecision("architect-a", 0, "", "CQ", "X"); got != choiceOrig {
		t.Fatalf("retry original choice returned %d, want %d", got, choiceOrig)
	}
	if got := e.userDecision("architect-a", 0, "", "CQ", "Y"); got == choiceOrig {
		t.Fatalf("retry corrected choice returned original %d, want new decision", choiceOrig)
	}
	multiDecision := e.userDecision("architect-a", 0, "", "MQ1", "C1")
	e.f.clock.Advance(time.Minute)
	e.correctOK("architect-a", map[string]any{"decision": int64(multiDecision), "why": "mq2", "question": "MQ2"})
	e.f.clock.Advance(time.Minute)
	e.correctOK("architect-a", map[string]any{"decision": int64(multiDecision), "why": "mq3", "question": "MQ3"})
	if got := e.userDecision("architect-a", 0, "", "MQ1", "C1"); got != multiDecision {
		t.Fatalf("retry original multi-corrected decision returned %d, want %d", got, multiDecision)
	}
	if got := e.userDecision("architect-a", 0, "", "MQ3", "C1"); got == multiDecision {
		t.Fatalf("retry corrected multi decision returned original %d, want new decision", multiDecision)
	}

	unitA := e.item(KindUnit, 0, "compare-a", 0)
	unitB := e.item(KindUnit, 0, "compare-b", 0)
	decide := func(args map[string]any) DecisionID {
		t.Helper()
		res := e.f.call(t, "architect-a", "decide", args)
		if res.Status != http.StatusOK {
			t.Fatalf("decide: %d %s", res.Status, res.Body)
		}
		var out struct {
			ID DecisionID `json:"id"`
		}
		if err := json.Unmarshal(res.Body, &out); err != nil {
			t.Fatal(err)
		}
		return out.ID
	}
	base := map[string]any{
		"source": "user", "question": "FQ", "choice": "C",
		"item": strconv.Itoa(int(unitA)), "options": []string{"A", "B"},
	}
	fieldDecision := decide(base)
	e.f.clock.Advance(time.Minute)
	e.correctOK("architect-a", map[string]any{"decision": int64(fieldDecision), "why": "fix", "question": "FQ2"})
	if got := decide(base); got != fieldDecision {
		t.Fatalf("original decision retry = %d, want %d", got, fieldDecision)
	}
	for name, mutate := range map[string]func(map[string]any){
		"source": func(m map[string]any) {
			m["source"] = "session"
			m["options"] = []string{"A"}
			m["reason"] = "r"
			m["undo"] = "u"
		},
		"options order": func(m map[string]any) { m["options"] = []string{"B", "A"} },
		"item":          func(m map[string]any) { m["item"] = strconv.Itoa(int(unitB)) },
		"project only":  func(m map[string]any) { delete(m, "item") },
	} {
		args := map[string]any{}
		for k, v := range base {
			args[k] = v
		}
		mutate(args)
		if got := decide(args); got == fieldDecision {
			t.Errorf("%s change returned original decision %d, want new decision", name, fieldDecision)
		}
	}
}

type corrRollbackClock struct {
	now time.Time
}

func (c *corrRollbackClock) Now() time.Time {
	return c.now
}

func (c *corrRollbackClock) After(d time.Duration) <-chan time.Time {
	return time.After(d)
}

func corrShowEvent(t *testing.T, e *recEnv, unit ItemID, event EventID) ledgerEvent {
	t.Helper()
	res := e.f.call(t, "architect-a", "show", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	if res.Status != http.StatusOK || res.Code != "" {
		t.Fatalf("ledger.show status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
	out := showDecode(t, res.Body)
	for _, candidate := range out.Events {
		if candidate.ID == int64(event) {
			return candidate
		}
	}
	t.Fatalf("event %d missing from show output %+v", event, out.Events)
	return ledgerEvent{}
}

func corrShowDecision(t *testing.T, e *recEnv, decision DecisionID, item ItemID) ledgerDecision {
	t.Helper()
	args := map[string]string{}
	if item != 0 {
		args["item"] = strconv.FormatInt(int64(item), 10)
	}
	res := e.f.call(t, "architect-a", "show", args)
	if res.Status != http.StatusOK || res.Code != "" {
		t.Fatalf("ledger.show status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
	out := showDecode(t, res.Body)
	for _, candidate := range out.Decisions {
		if candidate.ID == int64(decision) {
			return candidate
		}
	}
	t.Fatalf("decision %d missing from show output %+v", decision, out.Decisions)
	return ledgerDecision{}
}

func corrRequireEventResponse(t *testing.T, e *recEnv, out ledgerCorrectOutput, unit ItemID, event EventID) {
	t.Helper()
	if out.Event == nil {
		t.Fatalf("ledger.correct response has no event, want event %d", event)
	}
	corrRequireSameEvent(t, *out.Event, corrShowEvent(t, e, unit, event))
}

func corrRequireSameEvent(t *testing.T, got, want ledgerEvent) {
	t.Helper()
	if got.ID != want.ID || !got.At.Equal(want.At) || got.By != want.By || got.Event != want.Event ||
		got.Commit != want.Commit || got.Base != want.Base || got.Branch != want.Branch ||
		!corrSameStringPtr(got.Assignee, want.Assignee) || got.Note != want.Note || got.Reason != want.Reason ||
		!corrSameTimePtr(got.OccurredAt, want.OccurredAt) || !corrSameTimePtr(got.CommitAt, want.CommitAt) ||
		!reflect.DeepEqual(got.Metrics, want.Metrics) || !reflect.DeepEqual(got.Causes, want.Causes) ||
		got.Backfilled != want.Backfilled || !corrSameDeleted(got.Deleted, want.Deleted) ||
		len(got.Corrections) != len(want.Corrections) ||
		(got.Corrections == nil) != (want.Corrections == nil) {
		t.Fatalf("event response = %+v, want %+v", got, want)
	}
	corrRequireSameCorrections(t, got.Corrections, want.Corrections)
}

func corrRequireDecisionResponse(t *testing.T, e *recEnv, out ledgerCorrectOutput, decision DecisionID, item ItemID) {
	t.Helper()
	if out.Decision == nil {
		t.Fatalf("ledger.correct response has no decision, want decision %d", decision)
	}
	corrRequireSameDecision(t, *out.Decision, corrShowDecision(t, e, decision, item))
}

func corrRequireSameDecision(t *testing.T, got, want ledgerDecision) {
	t.Helper()
	if got.ID != want.ID || got.Source != want.Source || got.Question != want.Question ||
		got.Choice != want.Choice || got.Reason != want.Reason || got.Undo != want.Undo ||
		got.By != want.By || !got.At.Equal(want.At) ||
		!reflect.DeepEqual(got.Options, want.Options) ||
		len(got.Corrections) != len(want.Corrections) ||
		(got.Corrections == nil) != (want.Corrections == nil) {
		t.Fatalf("decision response = %+v, want %+v", got, want)
	}
	corrRequireSameCorrections(t, got.Corrections, want.Corrections)
}

func corrRequireSameCorrections(t *testing.T, got, want []ledgerCorrection) {
	t.Helper()
	for i := range want {
		g, w := got[i], want[i]
		if !g.At.Equal(w.At) || g.By != w.By || g.Why != w.Why ||
			len(g.Before) != len(w.Before) || (g.Before == nil) != (w.Before == nil) {
			t.Fatalf("correction[%d] = %+v, want %+v", i, g, w)
		}
		for key, wantValue := range w.Before {
			gotValue, ok := g.Before[key]
			if !ok || string(gotValue) != string(wantValue) {
				t.Errorf("correction[%d] before[%q] = %s, want %s", i, key, gotValue, wantValue)
			}
		}
	}
}

func corrSameCauseIDs(got []ledgerCause, want []Cause) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i].Kind != want[i].Kind || got[i].ID != want[i].ID || got[i].Deleted {
			return false
		}
	}
	return true
}

func corrSameStringPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func corrSameTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func corrSameDeleted(a, b *ledgerDeleted) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.At.Equal(b.At) && a.By == b.By && a.Reason == b.Reason
}

// TestCorrectConcurrentReversedTimesUseWriteOrder checks the correction chain, original
// content and display use write order when concurrent corrections carry reversed times.
func TestCorrectConcurrentReversedTimesUseWriteOrder(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	event := e.event("architect-a", newEvent{
		Item: unit, Event: EventLanded, Commit: recFullC1, Base: recFullBase, Note: "A",
	})
	entered := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	var gate sync.Once
	e.f.external.ResolveCommitFn = func(_ context.Context, _ external.ProjectID, sha string) (external.Commit, external.CommitState, error) {
		switch sha {
		case "c1c1c1c":
			return external.Commit{SHA: recFullC1}, external.CommitExists, nil
		case "b0b0b0b":
			return external.Commit{SHA: recFullBase}, external.CommitExists, nil
		case "abcdef1":
			return external.Commit{SHA: recFullC2}, external.CommitExists, nil
		case "7654321":
			gate.Do(func() {
				close(entered)
				<-release
			})
			return external.Commit{SHA: recFullOther}, external.CommitExists, nil
		default:
			return external.Commit{}, external.CommitMissing, nil
		}
	}
	e.f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
		return nil, nil
	}
	firstAt := e.f.clock.Now()
	firstInput := ledgerCorrectInput{
		Event: corrInt64(int64(event)), Why: "first", Note: corrString("B"), Base: corrString("7654321"),
	}
	type result struct {
		out ledgerCorrectOutput
		err error
	}
	first := make(chan result, 1)
	ctx := withSession(context.Background(), "architect-a")
	go func() {
		out, err := e.f.svc.correct(ctx, firstInput)
		first <- result{out: out, err: err}
	}()
	<-entered
	e.f.clock.Advance(time.Minute)
	secondAt := e.f.clock.Now()
	out := e.correctOK("architect-a", map[string]any{
		"event": int64(event), "why": "second", "note": "C", "base": "abcdef1",
	})
	if out.Event == nil || out.Event.Note != "C" || out.Event.Base != recFullC2 || len(out.Event.Corrections) != 1 ||
		!out.Event.Corrections[0].At.Equal(secondAt) || out.Event.Corrections[0].Why != "second" ||
		string(out.Event.Corrections[0].Before["note"]) != `"A"` ||
		string(out.Event.Corrections[0].Before["base"]) != `"`+recFullBase+`"` {
		t.Fatalf("second correction response = %+v", out.Event)
	}
	corrRequireEventResponse(t, e, out, unit, event)
	close(release)
	firstResult := <-first
	if firstResult.err != nil {
		t.Fatalf("first correction: %v", firstResult.err)
	}
	if firstResult.out.Event == nil || firstResult.out.Event.Note != "B" || firstResult.out.Event.Base != recFullOther ||
		len(firstResult.out.Event.Corrections) != 2 ||
		!firstResult.out.Event.Corrections[0].At.Equal(secondAt) || firstResult.out.Event.Corrections[0].Why != "second" ||
		!firstResult.out.Event.Corrections[1].At.Equal(firstAt) || firstResult.out.Event.Corrections[1].Why != "first" ||
		string(firstResult.out.Event.Corrections[1].Before["note"]) != `"C"` ||
		string(firstResult.out.Event.Corrections[1].Before["base"]) != `"`+recFullC2+`"` {
		t.Fatalf("first correction response = %+v", firstResult.out.Event)
	}
	corrRequireEventResponse(t, e, firstResult.out, unit, event)

	rows := corrRows(t, e.f)
	if len(rows) != 2 {
		t.Fatalf("corrections = %d, want 2", len(rows))
	}
	if !rows[0].At.Equal(secondAt) || !rows[1].At.Equal(firstAt) {
		t.Fatalf("correction at = [%v, %v], want [%v, %v]", rows[0].At, rows[1].At, secondAt, firstAt)
	}
	var firstBefore, secondBefore corrBeforeDoc
	if err := json.Unmarshal([]byte(rows[0].Before), &firstBefore); err != nil {
		t.Fatalf("decoding first before: %v", err)
	}
	if err := json.Unmarshal([]byte(rows[1].Before), &secondBefore); err != nil {
		t.Fatalf("decoding second before: %v", err)
	}
	if firstBefore.Note == nil || *firstBefore.Note != "A" || firstBefore.Base == nil || *firstBefore.Base != recFullBase ||
		secondBefore.Note == nil || *secondBefore.Note != "C" || secondBefore.Base == nil || *secondBefore.Base != recFullC2 {
		t.Fatalf("before contents = first %+v second %+v", firstBefore, secondBefore)
	}

	shown := corrShowEvent(t, e, unit, event)
	if shown.Note != "B" || shown.Base != recFullOther || len(shown.Corrections) != 2 {
		t.Fatalf("shown event = %+v", shown)
	}
	if !shown.Corrections[0].At.Equal(secondAt) || shown.Corrections[0].Why != "second" ||
		string(shown.Corrections[0].Before["note"]) != `"A"` || string(shown.Corrections[0].Before["base"]) != `"`+recFullBase+`"` {
		t.Errorf("shown first correction = %+v", shown.Corrections[0])
	}
	if !shown.Corrections[1].At.Equal(firstAt) || shown.Corrections[1].Why != "first" ||
		string(shown.Corrections[1].Before["note"]) != `"C"` || string(shown.Corrections[1].Before["base"]) != `"`+recFullC2+`"` {
		t.Errorf("shown second correction = %+v", shown.Corrections[1])
	}

	original := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "c1c1c1c", Base: "b0b0b0b", Note: "A",
	}))
	if !original.Records[0].Duplicate || EventID(original.Records[0].EventID) != event {
		t.Fatalf("retry original = %+v, want duplicate %d", original.Records[0], event)
	}
	intermediate := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "c1c1c1c", Base: "abcdef1", Note: "C",
	}))
	if intermediate.Records[0].Duplicate || EventID(intermediate.Records[0].EventID) == event {
		t.Fatalf("retry intermediate = %+v, want a new event", intermediate.Records[0])
	}
	current := recDecode(t, e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "c1c1c1c", Base: "7654321", Note: "B",
	}))
	if current.Records[0].Duplicate || EventID(current.Records[0].EventID) == event {
		t.Fatalf("retry corrected = %+v, want a new event", current.Records[0])
	}
}

// TestCorrectDecisionClockRollbackUsesWriteOrder checks decision original content,
// duplicate detection and display use write order after the clock moves backward.
func TestCorrectDecisionClockRollbackUsesWriteOrder(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	e.session("architect-a")
	unit := e.item(KindUnit, 0, "unit", 0)
	decision := e.userDecision("architect-a", unit, "", "Q0", "C0")
	baseAt := e.f.clock.Now()
	clk := &corrRollbackClock{now: baseAt.Add(2 * time.Minute)}
	e.f.svc.clock = clk
	highAt := clk.now
	out := e.correctOK("architect-a", map[string]any{
		"decision": int64(decision), "why": "first", "question": "Q1", "choice": "C1",
	})
	if out.Decision == nil || out.Decision.Source != "user" || out.Decision.Question != "Q1" ||
		out.Decision.Choice != "C1" || out.Decision.Options == nil || len(out.Decision.Options) != 0 ||
		len(out.Decision.Corrections) != 1 || !out.Decision.Corrections[0].At.Equal(highAt) ||
		string(out.Decision.Corrections[0].Before["question"]) != `"Q0"` ||
		string(out.Decision.Corrections[0].Before["choice"]) != `"C0"` {
		t.Fatalf("first decision revision = %+v", out.Decision)
	}
	corrRequireDecisionResponse(t, e, out, decision, unit)
	clk.now = baseAt.Add(time.Minute)
	lowAt := clk.now
	out = e.correctOK("architect-a", map[string]any{
		"decision": int64(decision), "why": "second", "question": "Q2", "choice": "C2",
	})
	if out.Decision == nil || out.Decision.Question != "Q2" || out.Decision.Choice != "C2" ||
		len(out.Decision.Corrections) != 2 || !out.Decision.Corrections[0].At.Equal(highAt) ||
		out.Decision.Corrections[0].Why != "first" || !out.Decision.Corrections[1].At.Equal(lowAt) ||
		out.Decision.Corrections[1].Why != "second" ||
		string(out.Decision.Corrections[1].Before["question"]) != `"Q1"` ||
		string(out.Decision.Corrections[1].Before["choice"]) != `"C1"` {
		t.Fatalf("second decision revision = %+v", out.Decision)
	}
	corrRequireDecisionResponse(t, e, out, decision, unit)

	res := e.f.call(t, "architect-a", "show", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	if res.Status != http.StatusOK || res.Code != "" {
		t.Fatalf("ledger.show status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
	shown := showDecode(t, res.Body)
	var found *ledgerDecision
	for i := range shown.Decisions {
		if shown.Decisions[i].ID == int64(decision) {
			found = &shown.Decisions[i]
		}
	}
	if found == nil {
		t.Fatalf("decision %d missing from show output %+v", decision, shown.Decisions)
	}
	if found.Question != "Q2" || found.Choice != "C2" || len(found.Corrections) != 2 {
		t.Fatalf("shown decision = %+v", found)
	}
	if !found.Corrections[0].At.Equal(highAt) || found.Corrections[0].Why != "first" ||
		string(found.Corrections[0].Before["question"]) != `"Q0"` || string(found.Corrections[0].Before["choice"]) != `"C0"` {
		t.Errorf("shown first decision correction = %+v", found.Corrections[0])
	}
	if !found.Corrections[1].At.Equal(lowAt) || found.Corrections[1].Why != "second" ||
		string(found.Corrections[1].Before["question"]) != `"Q1"` || string(found.Corrections[1].Before["choice"]) != `"C1"` {
		t.Errorf("shown second decision correction = %+v", found.Corrections[1])
	}

	if got := e.userDecision("architect-a", unit, "", "Q0", "C0"); got != decision {
		t.Fatalf("retry original decision = %d, want %d", got, decision)
	}
	if got := e.userDecision("architect-a", unit, "", "Q2", "C2"); got == decision {
		t.Fatalf("retry corrected decision returned original %d, want new decision", decision)
	}
	if got := e.userDecision("architect-a", unit, "", "Q1", "C1"); got == decision {
		t.Fatalf("retry intermediate decision returned original %d, want new decision", decision)
	}
}

// TestCorrectToolDeclaration checks ledger.correct is declared, implemented and exported in the fragment.
func TestCorrectToolDeclaration(t *testing.T) {
	t.Parallel()
	found := false
	for _, tl := range tools() {
		if !tl.implemented() {
			continue
		}
		desc := tl.operation.Descriptor()
		if desc.ID != "ledger.correct" {
			continue
		}
		found = true
		if desc.Method != http.MethodPost || desc.Path != "/ledger/correct" {
			t.Errorf("ledger.correct method/path = %s %s, want POST /ledger/correct", desc.Method, desc.Path)
		}
		if desc.Summary == "" || desc.Description == "" {
			t.Errorf("ledger.correct has empty summary or description")
		}
	}
	if !found {
		t.Fatal("ledger.correct is not in the implemented tool list")
	}
	var document struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Required   []string                   `json:"required"`
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(ledgerCorrectDocument, &document); err != nil {
		t.Fatalf("decoding embedded ledger_correct.json: %v", err)
	}
	if _, ok := document.Paths["/ledger/correct"]["post"]; !ok {
		t.Fatal("ledger_correct.json lacks POST /ledger/correct")
	}
	body, ok := document.Components.Schemas["ledgerCorrectBody"]
	if !ok {
		t.Fatal("ledger_correct.json lacks ledgerCorrectBody schema")
	}
	if !slices.Contains(body.Required, "why") {
		t.Errorf("ledgerCorrectBody required = %v, want why", body.Required)
	}
	for _, field := range []string{"event", "decision", "why", "reason", "causes", "note", "occurred_at", "base", "metrics", "question", "choice"} {
		if _, exists := body.Properties[field]; !exists {
			t.Errorf("ledgerCorrectBody properties lack %q", field)
		}
	}
	metric, ok := document.Components.Schemas["ledgerCorrectMetric"]
	if !ok {
		t.Fatal("ledger_correct.json lacks ledgerCorrectMetric schema")
	}
	if !slices.Contains(metric.Required, "name") || !slices.Contains(metric.Required, "value") {
		t.Errorf("ledgerCorrectMetric required = %v, want name and value", metric.Required)
	}
	if _, ok := document.Components.Schemas["ledgerCorrectOutput"]; !ok {
		t.Fatal("ledger_correct.json lacks ledgerCorrectOutput schema")
	}
}
