package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type decEnv struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
	other   external.ProjectID
}

func newDecEnv(t *testing.T) *decEnv {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	other := f.external.addProject("other/lib")
	f.external.FindFn = func(_ *gorm.DB, name string) (external.Project, error) {
		p, ok := f.external.projectByName(name)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
		}
		return p, nil
	}
	f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		p, ok := f.external.projectByID(id)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
		}
		return p, nil
	}
	return &decEnv{t: t, f: f, project: project, other: other}
}

func (e *decEnv) session(name string) session.SessionID {
	return e.f.sessions.add(name, e.project)
}

func (e *decEnv) item(project external.ProjectID, kind Kind, title string, issue int) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: project, Kind: kind, Title: title}
	if issue != 0 {
		number := issue
		row.Issue = &number
	}
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("creating item: %v", err)
	}
	return row.ID
}

func (e *decEnv) decide(as string, args any) toolResult {
	e.t.Helper()
	return e.f.call(e.t, as, "decide", args)
}

func (e *decEnv) ok(as string, args any) DecisionID {
	e.t.Helper()
	res := e.decide(as, args)
	if res.Status != http.StatusOK || res.Code != "" {
		e.t.Fatalf("ledger.decide status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var out struct {
		ID DecisionID `json:"id"`
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		e.t.Fatalf("decoding ledger.decide response %s: %v", res.Body, err)
	}
	if out.ID == 0 {
		e.t.Fatalf("ledger.decide returned zero ID: %s", res.Body)
	}
	return out.ID
}

func (e *decEnv) fail(as string, args any, want apperr.Code) string {
	e.t.Helper()
	return decRequireError(e.t, e.decide(as, args), want)
}

func (e *decEnv) decisions(f Filter) []Decision {
	e.t.Helper()
	var out []Decision
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		out, err = e.f.svc.Decisions(tx, f)
		return err
	})
	if err != nil {
		e.t.Fatalf("loading decisions: %v", err)
	}
	return out
}

func (e *decEnv) find(id DecisionID) Decision {
	e.t.Helper()
	for _, decision := range e.decisions(Filter{}) {
		if decision.ID == id {
			return decision
		}
	}
	e.t.Fatalf("decision %d not found", id)
	return Decision{}
}

func (e *decEnv) decisionRows() int64 {
	e.t.Helper()
	var count int64
	if err := e.f.db.Model(&decisionRow{}).Count(&count).Error; err != nil {
		e.t.Fatalf("counting decisions: %v", err)
	}
	return count
}

func (e *decEnv) decisionRow(id DecisionID) decisionRow {
	e.t.Helper()
	var rows []decisionRow
	if err := e.f.db.Where("id = ?", id).Limit(1).Find(&rows).Error; err != nil {
		e.t.Fatalf("reading decision row %d: %v", id, err)
	}
	if len(rows) != 1 {
		e.t.Fatalf("read %d decision rows for %d, want 1", len(rows), id)
	}
	return rows[0]
}

func (e *decEnv) lastSeq() int64 {
	e.t.Helper()
	var seq int64
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		seq, err = e.f.svc.LastSeq(tx)
		return err
	})
	if err != nil {
		e.t.Fatalf("loading last sequence: %v", err)
	}
	return seq
}

func (e *decEnv) addDecision(d Decision) (DecisionID, error) {
	var id DecisionID
	err := dbtx.Write(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		id, err = e.f.svc.AddDecision(tx, d)
		return err
	})
	return id, err
}

func decDecisionArgs(item ItemID) map[string]any {
	args := map[string]any{
		"question": "Which option to use",
		"options":  []string{"A", "B"},
		"choice":   "A",
		"reason":   "reason",
		"undo":     "undo",
	}
	if item != 0 {
		args["item"] = strconv.Itoa(int(item))
	}
	return args
}

func decNamedArgs(item ItemID, question string) map[string]any {
	args := decDecisionArgs(item)
	args["question"] = question
	return args
}

func decUserArgs(item ItemID) map[string]any {
	args := map[string]any{
		"source":   "user",
		"question": "What did the user decide?",
		"choice":   "Use polling",
	}
	if item != 0 {
		args["item"] = strconv.Itoa(int(item))
	}
	return args
}

func decIDs(decisions []Decision) []DecisionID {
	ids := make([]DecisionID, len(decisions))
	for i, decision := range decisions {
		ids[i] = decision.ID
	}
	return ids
}

func decRequireError(t *testing.T, res toolResult, want apperr.Code) string {
	t.Helper()
	if res.Status < 400 {
		t.Fatalf("ledger.decide status = %d, want an error; body = %s", res.Status, res.Body)
	}
	if res.Code != want {
		t.Fatalf("ledger.decide error code = %q, want %q; status = %d; body = %s", res.Code, want, res.Status, res.Body)
	}
	if status := apperr.Status(want); res.Status != status {
		t.Fatalf("ledger.decide status = %d, want %d for code %q", res.Status, status, want)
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

func decRequireCode(t *testing.T, err error, want apperr.Code) string {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want code %q", want)
	}
	var coded *apperr.Error
	if !errors.As(err, &coded) || coded == nil {
		t.Fatalf("error %v is not an apperr error, want code %q", err, want)
	}
	if coded.Code != want {
		t.Fatalf("error code = %q, want %q; error = %v", coded.Code, want, err)
	}
	return coded.Detail
}

// TestDecisionAcceptanceREQ027 checks recording decisions on an item and on a project satisfies REQ-ledger-027.
func TestDecisionAcceptanceREQ027(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(e.project, KindUnit, "unit", 0)
	t0 := e.f.clock.Now()
	baseline := e.lastSeq()

	const (
		unitQuestion  = "How to implement the unit?"
		unitChoice    = "Build a prototype first"
		unitReason    = "Low risk"
		unitUndo      = "Switch back to editing directly"
		looseQuestion = "What is the project called?"
		looseChoice   = "devflow"
		looseReason   = "Project decided"
		looseUndo     = "rename"
	)

	unitArgs := decDecisionArgs(unit)
	unitArgs["question"] = unitQuestion
	unitArgs["options"] = []string{"Edit directly", "Build a prototype first"}
	unitArgs["choice"] = unitChoice
	unitArgs["reason"] = unitReason
	unitArgs["undo"] = unitUndo
	unitID := e.ok("architect-a", unitArgs)

	e.f.clock.Advance(2 * time.Hour)
	t1 := e.f.clock.Now()
	looseArgs := decDecisionArgs(0)
	looseArgs["question"] = looseQuestion
	looseArgs["options"] = []string{"devflow", "other"}
	looseArgs["choice"] = looseChoice
	looseArgs["reason"] = looseReason
	looseArgs["undo"] = looseUndo
	looseID := e.ok("architect-a", looseArgs)

	if unitID == looseID {
		t.Fatalf("two different decisions got the same ID %d", unitID)
	}
	all := e.decisions(Filter{})
	if len(all) != 2 {
		t.Fatalf("Decisions() returned %d decisions, want 2", len(all))
	}
	if all[0].ID != unitID || all[1].ID != looseID {
		t.Fatalf("Decisions() IDs = %v, want [%d %d]", decIDs(all), unitID, looseID)
	}

	gotUnit := all[0]
	if gotUnit.Project != e.project || gotUnit.Item != unit || gotUnit.Source != "session" || gotUnit.Question != unitQuestion ||
		!slices.Equal(gotUnit.Options, []string{"Edit directly", "Build a prototype first"}) || gotUnit.Choice != unitChoice ||
		gotUnit.Reason != unitReason || gotUnit.Undo != unitUndo || gotUnit.By != sid || !gotUnit.At.Equal(t0) {
		t.Errorf("decision of the unit = %+v", gotUnit)
	}
	gotLoose := all[1]
	if gotLoose.Project != e.project || gotLoose.Item != 0 || gotLoose.Source != "session" || gotLoose.Question != looseQuestion ||
		!slices.Equal(gotLoose.Options, []string{"devflow", "other"}) || gotLoose.Choice != looseChoice ||
		gotLoose.Reason != looseReason || gotLoose.Undo != looseUndo || gotLoose.By != sid || !gotLoose.At.Equal(t1) {
		t.Errorf("decision without item = %+v", gotLoose)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("decisions appended changes up to %d, want %d", seq, baseline)
	}
}

// TestDecisionDuplicates checks duplicate detection compares every decision field and session.
func TestDecisionDuplicates(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	e.session("architect-a")
	e.session("architect-b")
	unitA := e.item(e.project, KindUnit, "unit a", 0)
	unitOther := e.item(e.other, KindUnit, "other unit", 0)
	baseline := e.lastSeq()

	base := decDecisionArgs(unitA)
	id1 := e.ok("architect-a", base)

	e.f.clock.Advance(time.Minute)
	if retry := e.ok("architect-a", base); retry != id1 {
		t.Errorf("retry returned ID %d, want original %d", retry, id1)
	}

	idOtherSession := e.ok("architect-b", base)
	if idOtherSession == id1 {
		t.Errorf("another session with the same content got original ID %d", id1)
	}
	if retry := e.ok("architect-a", base); retry != id1 {
		t.Errorf("retry after another session's record returned ID %d, want original %d", retry, id1)
	}

	seen := map[DecisionID]bool{id1: true, idOtherSession: true}
	recordUnique := func(name string, args map[string]any) {
		t.Helper()
		id := e.ok("architect-a", args)
		if seen[id] {
			t.Errorf("%s returned existing ID %d, want a new one", name, id)
		}
		seen[id] = true
	}

	for _, mod := range []struct {
		name  string
		apply func(map[string]any)
	}{
		{"question", func(m map[string]any) { m["question"] = "Another question" }},
		{"choice", func(m map[string]any) { m["choice"] = "B" }},
		{"reason", func(m map[string]any) { m["reason"] = "Another reason" }},
		{"undo", func(m map[string]any) { m["undo"] = "Another undo" }},
		{"options order", func(m map[string]any) { m["options"] = []string{"B", "A"} }},
	} {
		args := decDecisionArgs(unitA)
		mod.apply(args)
		recordUnique(mod.name, args)
	}

	recordUnique("without item", decDecisionArgs(0))
	projectOther := decDecisionArgs(0)
	projectOther["project"] = "other/lib"
	recordUnique("other project", projectOther)
	recordUnique("other item", decDecisionArgs(unitOther))

	userBase := decDecisionArgs(unitA)
	userBase["source"] = "user"
	userID := e.ok("architect-a", userBase)
	if seen[userID] {
		t.Errorf("user source returned existing ID %d, want a new one", userID)
	}
	seen[userID] = true
	if retry := e.ok("architect-a", userBase); retry != userID {
		t.Errorf("user retry returned ID %d, want original %d", retry, userID)
	}
	userOtherSession := e.ok("architect-b", userBase)
	if seen[userOtherSession] {
		t.Errorf("another session's user decision returned existing ID %d, want a new one", userOtherSession)
	}
	seen[userOtherSession] = true
	for _, mod := range []struct {
		name  string
		apply func(map[string]any)
	}{
		{"user question", func(m map[string]any) { m["question"] = "Another user question" }},
		{"user choice", func(m map[string]any) { m["choice"] = "B" }},
		{"user reason", func(m map[string]any) { m["reason"] = "Another reason" }},
		{"user undo", func(m map[string]any) { m["undo"] = "Another undo" }},
		{"user options order", func(m map[string]any) { m["options"] = []string{"B", "A"} }},
	} {
		args := decDecisionArgs(unitA)
		args["source"] = "user"
		mod.apply(args)
		recordUnique(mod.name, args)
	}
	userLooseArgs := func() map[string]any {
		args := decUserArgs(0)
		args["options"] = []string{"A", "B"}
		args["reason"] = "reason"
		args["undo"] = "undo"
		return args
	}
	recordUnique("user without item", userLooseArgs())
	userOtherItem := userLooseArgs()
	userOtherItem["item"] = strconv.Itoa(int(unitOther))
	recordUnique("user other item", userOtherItem)
	userOtherProject := userLooseArgs()
	userOtherProject["project"] = "other/lib"
	recordUnique("user other project", userOtherProject)

	if rows := e.decisionRows(); rows != int64(len(seen)) {
		t.Errorf("decision rows = %d, want %d", rows, len(seen))
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("decisions appended changes up to %d, want %d", seq, baseline)
	}
}

// TestDecisionRequiredFields checks every required ledger.decide field is validated.
func TestDecisionRequiredFields(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	e.session("architect-a")
	baseline := e.lastSeq()

	cases := []struct {
		name  string
		args  func() map[string]any
		field string
	}{
		{"missing question", func() map[string]any {
			args := decDecisionArgs(0)
			delete(args, "question")
			return args
		}, "question"},
		{"blank question", func() map[string]any {
			args := decDecisionArgs(0)
			args["question"] = " \t "
			return args
		}, "question"},
		{"missing options", func() map[string]any {
			args := decDecisionArgs(0)
			delete(args, "options")
			return args
		}, "options"},
		{"empty options", func() map[string]any {
			args := decDecisionArgs(0)
			args["options"] = []string{}
			return args
		}, "options"},
		{"null options", func() map[string]any {
			args := decDecisionArgs(0)
			args["options"] = nil
			return args
		}, "options"},
		{"blank option", func() map[string]any {
			args := decDecisionArgs(0)
			args["options"] = []string{"A", "   "}
			return args
		}, "options[1]"},
		{"missing choice", func() map[string]any {
			args := decDecisionArgs(0)
			delete(args, "choice")
			return args
		}, "choice"},
		{"blank choice", func() map[string]any {
			args := decDecisionArgs(0)
			args["choice"] = "\n"
			return args
		}, "choice"},
		{"missing reason", func() map[string]any {
			args := decDecisionArgs(0)
			delete(args, "reason")
			return args
		}, "reason"},
		{"blank reason", func() map[string]any {
			args := decDecisionArgs(0)
			args["reason"] = "  "
			return args
		}, "reason"},
		{"missing undo", func() map[string]any {
			args := decDecisionArgs(0)
			delete(args, "undo")
			return args
		}, "undo"},
		{"blank undo", func() map[string]any {
			args := decDecisionArgs(0)
			args["undo"] = "\t"
			return args
		}, "undo"},
		{"user missing question", func() map[string]any {
			args := decUserArgs(0)
			delete(args, "question")
			return args
		}, "question"},
		{"user blank question", func() map[string]any {
			args := decUserArgs(0)
			args["question"] = " \t "
			return args
		}, "question"},
		{"user missing choice", func() map[string]any {
			args := decUserArgs(0)
			delete(args, "choice")
			return args
		}, "choice"},
		{"user blank choice", func() map[string]any {
			args := decUserArgs(0)
			args["choice"] = "\n"
			return args
		}, "choice"},
	}
	for _, tc := range cases {
		detail := e.fail("architect-a", tc.args(), apperr.InvalidArgument)
		if !strings.Contains(detail, tc.field) {
			t.Errorf("%s: detail %q does not contain %q", tc.name, detail, tc.field)
		}
	}
	if rows := e.decisionRows(); rows != 0 {
		t.Errorf("failed validation left %d decision rows", rows)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("failed validation appended changes up to %d, want %d", seq, baseline)
	}
}

// TestDecisionUserSourceREQ061 checks recording a decision the user stated satisfies REQ-ledger-061.
func TestDecisionUserSourceREQ061(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(e.project, KindUnit, "unit", 0)
	t0 := e.f.clock.Now()
	baseline := e.lastSeq()

	id := e.ok("architect-a", map[string]any{
		"item":     strconv.Itoa(int(unit)),
		"source":   "user",
		"question": "How should notifications work?",
		"choice":   "通知改为轮询",
	})
	got := e.find(id)
	if got.Source != "user" || got.By != sid || got.Project != e.project || got.Item != unit ||
		got.Question != "How should notifications work?" || got.Choice != "通知改为轮询" ||
		len(got.Options) != 0 || got.Reason != "" || got.Undo != "" || !got.At.Equal(t0) || !got.CorrectedAt.IsZero() {
		t.Errorf("user decision = %+v", got)
	}
	if row := e.decisionRow(id); row.Source != "user" || row.Options != "[]" {
		t.Errorf("stored user decision source=%q options=%q, want user and []", row.Source, row.Options)
	}
	if rows := e.decisionRows(); rows != 1 {
		t.Errorf("decision rows = %d, want 1", rows)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("ledger.decide appended changes up to %d, want %d", seq, baseline)
	}

	t1 := t0.Add(time.Hour)
	t2 := t0.Add(2 * time.Hour)
	for _, at := range []time.Time{t2, t1} {
		row := correctionRow{
			ProjectID:  e.project,
			DecisionID: &id,
			At:         at,
			By:         &sid,
			Why:        "fixed wording",
			Before:     `{"choice":"old"}`,
		}
		if err := e.f.db.Create(&row).Error; err != nil {
			t.Fatalf("creating decision correction: %v", err)
		}
	}
	got = e.find(id)
	if got.Source != "user" || !got.CorrectedAt.Equal(t2) {
		t.Errorf("decision after corrections = %+v, want source user and CorrectedAt %v", got, t2)
	}
	list := e.decisions(Filter{Item: unit})
	if len(list) != 1 || list[0].ID != id || list[0].Source != "user" || !list[0].CorrectedAt.Equal(t2) {
		t.Errorf("Decisions(item) = %+v, want user decision %d corrected at %v", list, id, t2)
	}
}

// TestDecisionSources checks the default source, the valid source values and invalid sources.
func TestDecisionSources(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	e.session("architect-a")
	baseline := e.lastSeq()

	defaultID := e.ok("architect-a", decNamedArgs(0, "default source"))
	if got := e.find(defaultID); got.Source != "session" {
		t.Errorf("default source = %q, want session", got.Source)
	}

	explicitSession := decNamedArgs(0, "explicit session")
	explicitSession["source"] = "session"
	sessionID := e.ok("architect-a", explicitSession)
	if got := e.find(sessionID); got.Source != "session" {
		t.Errorf("explicit session source = %q, want session", got.Source)
	}

	explicitUser := decNamedArgs(0, "explicit user")
	explicitUser["source"] = "user"
	userID := e.ok("architect-a", explicitUser)
	if got := e.find(userID); got.Source != "user" || !slices.Equal(got.Options, []string{"A", "B"}) ||
		got.Choice != "A" || got.Reason != "reason" || got.Undo != "undo" {
		t.Errorf("explicit user source = %+v", got)
	}

	before := e.decisionRows()
	for _, source := range []string{"bot", "", " ", "Session", "USER", "session ", "user\n"} {
		args := decNamedArgs(0, "invalid source")
		args["source"] = source
		detail := e.fail("architect-a", args, apperr.InvalidArgument)
		if !strings.Contains(detail, "source") {
			t.Errorf("source %q detail = %q, want source named", source, detail)
		}
	}
	if rows := e.decisionRows(); rows != before {
		t.Errorf("invalid sources changed decision rows from %d to %d", before, rows)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("ledger.decide appended changes up to %d, want %d", seq, baseline)
	}
}

// TestDecisionUserOptionalFields checks options, reason and undo are optional for a user decision and validated when given.
func TestDecisionUserOptionalFields(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	e.session("architect-a")
	unit := e.item(e.project, KindUnit, "unit", 0)
	baseline := e.lastSeq()

	omittedID := e.ok("architect-a", decUserArgs(unit))
	omitted := e.find(omittedID)
	if omitted.Source != "user" || omitted.Options == nil || len(omitted.Options) != 0 ||
		omitted.Reason != "" || omitted.Undo != "" {
		t.Errorf("user decision without options, reason and undo = %+v", omitted)
	}
	if row := e.decisionRow(omittedID); row.Options != "[]" {
		t.Errorf("stored options for omitted user options = %q, want []", row.Options)
	}

	providedArgs := decUserArgs(unit)
	providedArgs["question"] = "User decision with details"
	providedArgs["options"] = []string{" First ", "Second"}
	providedArgs["reason"] = " Low risk "
	providedArgs["undo"] = " Switch back "
	providedID := e.ok("architect-a", providedArgs)
	provided := e.find(providedID)
	if provided.Source != "user" || !slices.Equal(provided.Options, []string{" First ", "Second"}) ||
		provided.Reason != " Low risk " || provided.Undo != " Switch back " {
		t.Errorf("user decision with options, reason and undo = %+v", provided)
	}

	emptyListArgs := decUserArgs(unit)
	emptyListArgs["question"] = "Empty options list"
	emptyListArgs["options"] = []string{}
	emptyListID := e.ok("architect-a", emptyListArgs)
	if got := e.find(emptyListID); len(got.Options) != 0 || got.Options == nil {
		t.Errorf("user decision with empty options list = %+v", got)
	}
	if row := e.decisionRow(emptyListID); row.Options != "[]" {
		t.Errorf("stored options for empty user options = %q, want []", row.Options)
	}

	nullOptionsArgs := decUserArgs(unit)
	nullOptionsArgs["question"] = "Null options"
	nullOptionsArgs["options"] = nil
	nullOptionsID := e.ok("architect-a", nullOptionsArgs)
	if got := e.find(nullOptionsID); len(got.Options) != 0 || got.Options == nil {
		t.Errorf("user decision with null options = %+v", got)
	}
	if row := e.decisionRow(nullOptionsID); row.Options != "[]" {
		t.Errorf("stored options for null user options = %q, want []", row.Options)
	}

	before := e.decisionRows()
	for _, tc := range []struct {
		name  string
		apply func(map[string]any)
	}{
		{"blank option", func(m map[string]any) { m["options"] = []string{"A", "  "} }},
		{"blank first option", func(m map[string]any) { m["options"] = []string{""} }},
	} {
		args := decUserArgs(unit)
		args["question"] = "Bad user options"
		tc.apply(args)
		detail := e.fail("architect-a", args, apperr.InvalidArgument)
		if !strings.Contains(detail, "options[") {
			t.Errorf("%s detail = %q, want options index named", tc.name, detail)
		}
	}
	if rows := e.decisionRows(); rows != before {
		t.Errorf("invalid user options changed decision rows from %d to %d", before, rows)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("ledger.decide appended changes up to %d, want %d", seq, baseline)
	}
}

// TestDecideOpenAPISchema checks the decide schema makes source and the user-optional fields optional.
func TestDecideOpenAPISchema(t *testing.T) {
	t.Parallel()
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string `json:"required"`
				Properties map[string]struct {
					Type string `json:"type"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(ledgerDecideDocument, &document); err != nil {
		t.Fatalf("decoding ledger.decide fragment: %v", err)
	}
	body, ok := document.Components.Schemas["ledgerDecideBody"]
	if !ok {
		t.Fatal("ledger.decide fragment has no ledgerDecideBody schema")
	}
	gotProps := make([]string, 0, len(body.Properties))
	for name := range body.Properties {
		gotProps = append(gotProps, name)
	}
	slices.Sort(gotProps)
	wantProps := []string{"choice", "item", "options", "project", "question", "reason", "source", "undo"}
	if !slices.Equal(gotProps, wantProps) {
		t.Errorf("ledgerDecideBody properties = %v, want %v", gotProps, wantProps)
	}
	gotRequired := append([]string(nil), body.Required...)
	slices.Sort(gotRequired)
	if !slices.Equal(gotRequired, []string{"choice", "question"}) {
		t.Errorf("ledgerDecideBody required = %v, want [choice question]", gotRequired)
	}
	if body.Properties["source"].Type != "string" {
		t.Errorf("source type = %q, want string", body.Properties["source"].Type)
	}
	if body.Properties["options"].Type != "array" {
		t.Errorf("options type = %q, want array", body.Properties["options"].Type)
	}
}

// TestDecisionInputPreservation checks decide stores provided content verbatim.
func TestDecisionInputPreservation(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	e.session("architect-a")
	unit := e.item(e.project, KindUnit, "unit", 0)

	const (
		question = "  Which option to use?  "
		choice   = "Another approach"
		reason   = "\tLow risk "
		undo     = " Switch back to the original plan\n"
	)
	options := []string{" Edit directly ", "Build a prototype first"}
	args := decDecisionArgs(unit)
	args["question"] = question
	args["options"] = options
	args["choice"] = choice
	args["reason"] = reason
	args["undo"] = undo
	id := e.ok("architect-a", args)

	got := e.find(id)
	if got.Question != question || !slices.Equal(got.Options, options) || got.Choice != choice ||
		got.Reason != reason || got.Undo != undo {
		t.Errorf("stored decision = %+v, want content preserved verbatim", got)
	}
}

// TestDecisionProjectAndItemResolution checks decide resolves project and item from the same rule as ledger.raise.
func TestDecisionProjectAndItemResolution(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	e.session("architect-a")
	e.f.sessions.add("architect-b", e.other)
	unitA := e.item(e.project, KindUnit, "unit a", 0)
	unitB := e.item(e.other, KindUnit, "unit b", 0)
	issueUnit := e.item(e.project, KindUnit, "issue unit", 41)

	idDefault := e.ok("architect-a", decNamedArgs(0, "default project"))
	explicitArgs := decNamedArgs(0, "explicit project")
	explicitArgs["project"] = "other/lib"
	idExplicit := e.ok("architect-a", explicitArgs)
	idSessionDefault := e.ok("architect-b", decNamedArgs(0, "session default project"))
	idItemProject := e.ok("architect-a", decNamedArgs(unitB, "item's project"))
	matchingArgs := decNamedArgs(unitB, "matching project")
	matchingArgs["project"] = "other/lib"
	idItemMatching := e.ok("architect-a", matchingArgs)

	mismatchArgs := decNamedArgs(unitA, "mismatch")
	mismatchArgs["project"] = "other/lib"
	e.fail("architect-a", mismatchArgs, apperr.InvalidArgument)

	issueArgs := decNamedArgs(0, "issue ref")
	issueArgs["item"] = "#41"
	idIssue := e.ok("architect-a", issueArgs)
	fullArgs := decNamedArgs(0, "full ref")
	fullArgs["item"] = "example/app#41"
	idFull := e.ok("architect-a", fullArgs)

	missingArgs := decNamedArgs(ItemID(9999), "missing item")
	e.fail("architect-a", missingArgs, apperr.NotFound)

	emptyItemArgs := decNamedArgs(0, "empty item")
	emptyItemArgs["item"] = ""
	e.fail("architect-a", emptyItemArgs, apperr.InvalidArgument)

	nullItemArgs := decNamedArgs(0, "null item")
	nullItemArgs["item"] = nil
	idNullItem := e.ok("architect-a", nullItemArgs)

	unknownProjectArgs := decNamedArgs(0, "unknown project")
	unknownProjectArgs["project"] = "no/such"
	e.fail("architect-a", unknownProjectArgs, apperr.UnknownProject)

	cases := []struct {
		name    string
		id      DecisionID
		project external.ProjectID
		item    ItemID
	}{
		{"default project", idDefault, e.project, 0},
		{"explicit project", idExplicit, e.other, 0},
		{"session default project", idSessionDefault, e.other, 0},
		{"item's project", idItemProject, e.other, unitB},
		{"matching project", idItemMatching, e.other, unitB},
		{"issue ref", idIssue, e.project, issueUnit},
		{"full ref", idFull, e.project, issueUnit},
		{"null item", idNullItem, e.project, 0},
	}
	for _, tc := range cases {
		got := e.find(tc.id)
		if got.Project != tc.project || got.Item != tc.item {
			t.Errorf("%s: decision project/item = %d/%d, want %d/%d",
				tc.name, got.Project, got.Item, tc.project, tc.item)
		}
	}
	if rows := e.decisionRows(); rows != int64(len(cases)) {
		t.Errorf("decision rows = %d, want %d", rows, len(cases))
	}
}

// TestDecisionsFilters checks Decisions filters by project, item, and Since and ignores unrelated fields.
func TestDecisionsFilters(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	e.session("architect-a")
	u1 := e.item(e.project, KindUnit, "unit 1", 0)
	u2 := e.item(e.project, KindUnit, "unit 2", 0)
	u3 := e.item(e.other, KindUnit, "unit 3", 0)

	t1 := e.f.clock.Now()
	id1 := e.ok("architect-a", decNamedArgs(u1, "q1"))
	e.f.clock.Advance(time.Hour)
	t2 := e.f.clock.Now()
	id2 := e.ok("architect-a", decNamedArgs(u2, "q2"))
	e.f.clock.Advance(time.Hour)
	t3 := e.f.clock.Now()
	id3 := e.ok("architect-a", decNamedArgs(0, "q3"))
	e.f.clock.Advance(time.Hour)
	t4 := e.f.clock.Now()
	id4 := e.ok("architect-a", decNamedArgs(u3, "q4"))
	e.f.clock.Advance(time.Hour)
	t5 := e.f.clock.Now()
	id5 := e.ok("architect-a", decNamedArgs(u1, "q5"))

	cases := []struct {
		name   string
		filter Filter
		want   []DecisionID
	}{
		{"all", Filter{}, []DecisionID{id1, id2, id3, id4, id5}},
		{"project", Filter{Project: e.project}, []DecisionID{id1, id2, id3, id5}},
		{"other project", Filter{Project: e.other}, []DecisionID{id4}},
		{"item 1", Filter{Item: u1}, []DecisionID{id1, id5}},
		{"item 2", Filter{Item: u2}, []DecisionID{id2}},
		{"project and item", Filter{Project: e.project, Item: u1}, []DecisionID{id1, id5}},
		{"since inclusive", Filter{Since: t2}, []DecisionID{id2, id3, id4, id5}},
		{"since t3 inclusive", Filter{Since: t3}, []DecisionID{id3, id4, id5}},
		{"since between", Filter{Since: t3.Add(time.Nanosecond)}, []DecisionID{id4, id5}},
		{"since t5", Filter{Since: t5}, []DecisionID{id5}},
		{"since after all", Filter{Since: t5.Add(time.Second)}, nil},
		{"since in another zone", Filter{Since: t2.In(time.FixedZone("UTC+8", 8*3600))}, []DecisionID{id2, id3, id4, id5}},
		{"project and since", Filter{Project: e.project, Since: t3}, []DecisionID{id3, id5}},
	}
	for _, tc := range cases {
		got := decIDs(e.decisions(tc.filter))
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: Decisions() IDs = %v, want %v", tc.name, got, tc.want)
		}
	}

	ended := false
	ignored := Filter{
		Project:    e.project,
		Item:       u1,
		Since:      t1,
		Kinds:      []Kind{KindTask},
		Parent:     123,
		Ended:      &ended,
		EndedSince: t4,
		Pending:    77,
		Owner:      88,
		Assignee:   99,
		Unresolved: true,
		MetricName: "nope",
	}
	if got := decIDs(e.decisions(ignored)); !slices.Equal(got, []DecisionID{id1, id5}) {
		t.Errorf("unrelated filter fields changed Decisions() = %v, want [%d %d]", got, id1, id5)
	}
}

// TestDecisionsSinceFiltersInSQL checks Decisions applies the Since filter in
// the query rather than after loading every matching row.
func TestDecisionsSinceFiltersInSQL(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	e.session("architect-a")
	t0 := e.f.clock.Now()
	oldID, err := e.addDecision(Decision{Project: e.project, Question: "old", At: t0})
	if err != nil {
		t.Fatalf("AddDecision old: %v", err)
	}
	e.f.clock.Advance(time.Hour)
	cutoff := e.f.clock.Now()
	newID, err := e.addDecision(Decision{Project: e.project, Question: "new", At: cutoff})
	if err != nil {
		t.Fatalf("AddDecision new: %v", err)
	}

	var statements []string
	const callbackName = "ledger-test-decisions-since-sql"
	if err := e.f.db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		statements = append(statements, tx.Statement.SQL.String())
	}); err != nil {
		t.Fatalf("registering query capture: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Query().Remove(callbackName); err != nil {
			t.Errorf("removing query capture: %v", err)
		}
	})

	got := decIDs(e.decisions(Filter{Project: e.project, Since: cutoff}))
	if !slices.Equal(got, []DecisionID{newID}) {
		t.Errorf("Decisions since cutoff IDs = %v, want [%d] (not old %d)", got, newID, oldID)
	}
	found := false
	for _, statement := range statements {
		if !strings.Contains(statement, "decisions") {
			continue
		}
		if !strings.Contains(statement, "at >= ?") {
			t.Errorf("Decisions query does not filter Since in SQL: %s", statement)
		} else {
			found = true
		}
	}
	if !found {
		t.Fatalf("captured decisions queries = %v, want one with an at range", statements)
	}
}

// TestAddDecision checks AddDecision stores every field, skips duplicate checks, and validates the item project.
func TestAddDecision(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(e.project, KindUnit, "unit", 0)
	baseline := e.lastSeq()
	t0 := e.f.clock.Now()

	firstID, err := e.addDecision(Decision{
		ID:       999,
		Project:  e.project,
		Item:     unit,
		Question: "q1",
		Options:  []string{"a", "b"},
		Choice:   "a",
		Reason:   "r",
		Undo:     "u",
		By:       sid,
	})
	if err != nil {
		t.Fatalf("AddDecision: %v", err)
	}
	if firstID == 0 || firstID == 999 {
		t.Fatalf("AddDecision returned ID %d, want a generated ID other than 999", firstID)
	}
	want := Decision{
		ID:       firstID,
		Project:  e.project,
		Item:     unit,
		Question: "q1",
		Options:  []string{"a", "b"},
		Choice:   "a",
		Reason:   "r",
		Undo:     "u",
		By:       sid,
		At:       t0,
		Source:   "session",
	}
	if got := e.find(firstID); !reflect.DeepEqual(got, want) {
		t.Errorf("stored decision = %+v, want %+v", got, want)
	}

	secondID, err := e.addDecision(Decision{
		Project:  e.project,
		Item:     unit,
		Question: "q1",
		Options:  []string{"a", "b"},
		Choice:   "a",
		Reason:   "r",
		Undo:     "u",
		By:       sid,
	})
	if err != nil {
		t.Fatalf("AddDecision duplicate: %v", err)
	}
	if secondID == firstID {
		t.Errorf("AddDecision checked for duplicates and returned %d twice", firstID)
	}

	e.f.clock.Advance(time.Hour)
	explicitAt := t0.Add(30 * time.Minute)
	thirdID, err := e.addDecision(Decision{
		Project:  e.other,
		Question: "q3",
		Options:  []string{"x"},
		Choice:   "x",
		Reason:   "r3",
		Undo:     "u3",
		By:       sid,
		At:       explicitAt,
	})
	if err != nil {
		t.Fatalf("AddDecision with At: %v", err)
	}
	gotThird := e.find(thirdID)
	if gotThird.Project != e.other || gotThird.Item != 0 || !gotThird.At.Equal(explicitAt) {
		t.Errorf("AddDecision with project other and explicit time = %+v", gotThird)
	}

	fourthID, err := e.addDecision(Decision{Project: e.project, Question: "q4", By: sid})
	if err != nil {
		t.Fatalf("AddDecision without options: %v", err)
	}
	if got := e.find(fourthID); got.Options != nil || got.Item != 0 || got.Source != "session" || !got.At.Equal(e.f.clock.Now()) {
		t.Errorf("AddDecision with zero At and no options = %+v", got)
	}

	fifthID, err := e.addDecision(Decision{Project: e.project, Question: "q5", Source: "user", By: sid})
	if err != nil {
		t.Fatalf("AddDecision with user source: %v", err)
	}
	if got := e.find(fifthID); got.Source != "user" || got.Options != nil || got.Item != 0 {
		t.Errorf("AddDecision with user source = %+v", got)
	}

	suppliedCorrection := e.f.clock.Now().Add(time.Hour)
	sixthID, err := e.addDecision(Decision{
		Project:     e.project,
		Question:    "q6",
		Source:      "user",
		By:          sid,
		CorrectedAt: suppliedCorrection,
	})
	if err != nil {
		t.Fatalf("AddDecision with supplied CorrectedAt: %v", err)
	}
	if got := e.find(sixthID); got.Source != "user" || !got.CorrectedAt.IsZero() {
		t.Errorf("AddDecision with supplied CorrectedAt = %+v, want zero CorrectedAt", got)
	}
	tCorrection1 := t0.Add(2 * time.Hour)
	tCorrection2 := t0.Add(3 * time.Hour)
	for _, at := range []time.Time{tCorrection1, tCorrection2} {
		row := correctionRow{
			ProjectID:  e.project,
			DecisionID: &sixthID,
			At:         at,
			By:         &sid,
			Why:        "fix",
			Before:     "{}",
		}
		if createErr := e.f.db.Create(&row).Error; createErr != nil {
			t.Fatalf("creating decision correction: %v", createErr)
		}
	}
	if got := e.find(sixthID); !got.CorrectedAt.Equal(tCorrection2) {
		t.Errorf("AddDecision CorrectedAt = %v, want latest correction %v", got.CorrectedAt, tCorrection2)
	}

	beforeRows := e.decisionRows()
	_, err = e.addDecision(Decision{
		Project:  e.project,
		Item:     ItemID(424242),
		Question: "missing item",
		By:       sid,
	})
	decRequireCode(t, err, apperr.NotFound)
	_, err = e.addDecision(Decision{
		Project:  e.other,
		Item:     unit,
		Question: "project mismatch",
		By:       sid,
	})
	decRequireCode(t, err, apperr.InvalidArgument)
	_, err = e.addDecision(Decision{
		Project:  e.project,
		Question: "invalid source",
		Source:   "bot",
		By:       sid,
	})
	decRequireCode(t, err, apperr.InvalidArgument)
	_, err = e.addDecision(Decision{
		Project:  e.project,
		Question: "blank source",
		Source:   " ",
		By:       sid,
	})
	decRequireCode(t, err, apperr.InvalidArgument)
	if rows := e.decisionRows(); rows != beforeRows {
		t.Errorf("failed AddDecision calls changed rows from %d to %d", beforeRows, rows)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("AddDecision appended changes up to %d, want %d", seq, baseline)
	}
}

// TestAddDecisionStoresUTC checks AddDecision stores an explicit time in UTC.
func TestAddDecisionStoresUTC(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	sid := e.session("architect-a")
	at := time.Date(2026, 1, 2, 12, 0, 0, 0, time.FixedZone("UTC+8", 8*60*60))

	id, err := e.addDecision(Decision{
		Project:  e.project,
		Question: "q",
		Options:  []string{"a"},
		Choice:   "a",
		Reason:   "r",
		Undo:     "u",
		By:       sid,
		At:       at,
	})
	if err != nil {
		t.Fatalf("AddDecision: %v", err)
	}
	if got := e.find(id); !got.At.Equal(at) {
		t.Errorf("read decision time = %v, want %v", got.At, at)
	}
	var stored string
	if err := e.f.db.Raw("SELECT CAST(at AS TEXT) FROM decisions WHERE id = ?", id).Scan(&stored).Error; err != nil {
		t.Fatalf("reading stored decision time: %v", err)
	}
	if !strings.HasSuffix(stored, "+00:00") {
		t.Errorf("stored decision time = %q, want a UTC offset ending in +00:00", stored)
	}
}

// TestAddDecisionCallerTransaction checks AddDecision joins the caller transaction and rolls back with it.
func TestAddDecisionCallerTransaction(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(e.project, KindUnit, "unit", 0)
	baseline := e.lastSeq()

	sentinel := errors.New("caller rolled back")
	var insideID DecisionID
	err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		id, addErr := e.f.svc.AddDecision(tx, Decision{
			Project:  e.project,
			Item:     unit,
			Source:   "user",
			Question: "q",
			Choice:   "a",
			By:       sid,
		})
		if addErr != nil {
			return addErr
		}
		insideID = id
		seen, decErr := e.f.svc.Decisions(tx, Filter{})
		if decErr != nil {
			return decErr
		}
		if len(seen) != 1 || seen[0].ID != id || seen[0].Source != "user" || len(seen[0].Options) != 0 {
			return fmt.Errorf("Decisions in caller transaction = %+v, want only user decision ID %d", seen, id)
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("caller transaction error = %v, want sentinel", err)
	}
	if insideID == 0 {
		t.Fatal("AddDecision returned zero ID")
	}
	if rows := e.decisionRows(); rows != 0 {
		t.Errorf("rolled back transaction left %d decision rows", rows)
	}
	if got := e.decisions(Filter{}); len(got) != 0 {
		t.Errorf("rolled back transaction left decisions: %+v", got)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("rolled back AddDecision changed ledger_changes up to %d, want %d", seq, baseline)
	}

	committedID, err := e.addDecision(Decision{
		Project:  e.project,
		Item:     unit,
		Question: "committed",
		Options:  []string{"a", "b"},
		Choice:   "a",
		Reason:   "r",
		Undo:     "u",
		By:       sid,
	})
	if err != nil {
		t.Fatalf("committed AddDecision: %v", err)
	}
	if got := e.decisions(Filter{}); len(got) != 1 || got[0].ID != committedID || got[0].Source != "session" {
		t.Errorf("committed decisions = %+v, want only session decision ID %d", got, committedID)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("AddDecision appended changes up to %d, want %d", seq, baseline)
	}
}

// TestDecideFailEachWrite checks ledger.decide leaves one decision after failing each write.
func TestDecideFailEachWrite(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	e.session("architect-a")
	unit := e.item(e.project, KindUnit, "unit", 0)
	baseline := e.lastSeq()
	args := decNamedArgs(unit, "fail each write")

	dbtest.FailEachWrite(t, e.f.db, e.f.fault, func() error {
		res := e.decide("architect-a", args)
		if res.Status != http.StatusOK {
			return fmt.Errorf("ledger.decide status %d code %q body %s", res.Status, res.Code, res.Body)
		}
		return nil
	})
	if rows := e.decisionRows(); rows != 1 {
		t.Errorf("decision rows after FailEachWrite = %d, want 1", rows)
	}
	if got := e.decisions(Filter{}); len(got) != 1 || got[0].Question != "fail each write" {
		t.Errorf("decisions after FailEachWrite = %+v", got)
	}
	if seq := e.lastSeq(); seq != baseline {
		t.Errorf("ledger.decide appended changes up to %d, want %d", seq, baseline)
	}
}

// TestDecideRequiresSessionBeforeArguments checks ledger.decide reports session errors before argument validation.
func TestDecideRequiresSessionBeforeArguments(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	e.session("architect-a")

	decRequireError(t, e.decide("nobody", map[string]any{}), apperr.NotRegistered)
	decRequireError(t, e.decide("", map[string]any{"item": "bad"}), apperr.NoSessionKey)
	decRequireError(t, e.decide("architect-a", map[string]any{}), apperr.InvalidArgument)
	if rows := e.decisionRows(); rows != 0 {
		t.Errorf("failed calls left %d decision rows", rows)
	}
}

// TestDecisionResponseShape checks ledger.decide returns only a numeric id and rejects unknown fields.
func TestDecisionResponseShape(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	e.session("architect-a")

	res := e.decide("architect-a", decDecisionArgs(0))
	if res.Status != http.StatusOK || res.Code != "" {
		t.Fatalf("ledger.decide status = %d, code = %q, body = %s", res.Status, res.Code, res.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(res.Body, &raw); err != nil {
		t.Fatalf("decoding response object %s: %v", res.Body, err)
	}
	if len(raw) != 1 {
		t.Errorf("response has %d fields, want only id: %s", len(raw), res.Body)
	}
	idRaw, ok := raw["id"]
	if !ok {
		t.Fatalf("response lacks id: %s", res.Body)
	}
	if len(idRaw) == 0 || idRaw[0] == '"' {
		t.Errorf("id is not a JSON number: %s", idRaw)
	}
	var id DecisionID
	if err := json.Unmarshal(idRaw, &id); err != nil || id == 0 {
		t.Errorf("decoding id %s = %d, %v", idRaw, id, err)
	}

	unknown := decDecisionArgs(0)
	unknown["bogus"] = true
	decRequireError(t, e.decide("architect-a", unknown), apperr.InvalidArgument)
	if rows := e.decisionRows(); rows != 1 {
		t.Errorf("decision rows = %d, want 1", rows)
	}
}
