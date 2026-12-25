package session

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	sessionpkg "github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
)

type problemDocument struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail"`
	Instance string `json:"instance"`
}

type sessionResponse struct {
	Name       string  `json:"name"`
	Project    *string `json:"project"`
	Directory  *string `json:"directory"`
	PeersTopic *string `json:"peers_topic"`
}

type itemWire struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type blockedWire struct {
	Step  string    `json:"step"`
	Since time.Time `json:"since"`
}

type listItemWire struct {
	ID       int64        `json:"id"`
	Kind     string       `json:"kind"`
	Title    string       `json:"title"`
	Issue    *string      `json:"issue"`
	Status   string       `json:"status"`
	Parent   *int64       `json:"parent"`
	Owner    *string      `json:"owner"`
	Assignee *string      `json:"assignee"`
	Branch   *string      `json:"branch"`
	StatusAt time.Time    `json:"status_at"`
	Blocked  *blockedWire `json:"blocked"`
}

type dependencyWire struct {
	On       itemWire `json:"on"`
	Until    string   `json:"until"`
	Blocks   string   `json:"blocks"`
	Reason   string   `json:"reason"`
	Met      bool     `json:"met"`
	NeverMet bool     `json:"never_met"`
}

type dependentWire struct {
	Item   itemWire `json:"item"`
	Until  string   `json:"until"`
	Blocks string   `json:"blocks"`
	Met    bool     `json:"met"`
}

type deletedWire struct {
	At     time.Time `json:"at"`
	By     string    `json:"by"`
	Reason string    `json:"reason"`
}

type causeWire struct {
	Kind    string `json:"kind"`
	ID      int64  `json:"id"`
	Text    string `json:"text"`
	Deleted bool   `json:"deleted"`
}

type correctionWire struct {
	At     time.Time      `json:"at"`
	By     string         `json:"by"`
	Why    string         `json:"why"`
	Before map[string]any `json:"before"`
}

type eventWire struct {
	ID          int64              `json:"id"`
	At          time.Time          `json:"at"`
	By          string             `json:"by"`
	Event       string             `json:"event"`
	Commit      string             `json:"commit"`
	Base        string             `json:"base"`
	Branch      string             `json:"branch"`
	Assignee    *string            `json:"assignee"`
	Note        string             `json:"note"`
	Reason      string             `json:"reason"`
	Causes      []causeWire        `json:"causes"`
	OccurredAt  *time.Time         `json:"occurred_at"`
	Size        json.RawMessage    `json:"size"`
	CommitAt    *time.Time         `json:"commit_at"`
	Metrics     map[string]float64 `json:"metrics"`
	Corrections []correctionWire   `json:"corrections"`
	Backfilled  bool               `json:"backfilled"`
	Deleted     *deletedWire       `json:"deleted"`
}

type pendingWire struct {
	ID             int64      `json:"id"`
	Item           *itemWire  `json:"item"`
	Kind           string     `json:"kind"`
	Question       string     `json:"question"`
	Context        string     `json:"context"`
	Options        []string   `json:"options"`
	Recommendation string     `json:"recommendation"`
	By             string     `json:"by"`
	At             time.Time  `json:"at"`
	Resolution     *string    `json:"resolution"`
	ResolvedBy     *string    `json:"resolved_by"`
	ResolvedAt     *time.Time `json:"resolved_at"`
}

type decisionWire struct {
	ID          int64            `json:"id"`
	Source      string           `json:"source"`
	Question    string           `json:"question"`
	Options     []string         `json:"options"`
	Choice      string           `json:"choice"`
	Reason      string           `json:"reason"`
	Undo        string           `json:"undo"`
	By          string           `json:"by"`
	At          time.Time        `json:"at"`
	Corrections []correctionWire `json:"corrections"`
}

type metricWire struct {
	Name    string    `json:"name"`
	Value   float64   `json:"value"`
	EventID *int64    `json:"event_id"`
	At      time.Time `json:"at"`
}

type otherProjectWire struct {
	Project string `json:"project"`
	Open    int    `json:"open"`
}

type showResponse struct {
	Project       string             `json:"project"`
	Items         []listItemWire     `json:"items"`
	Pendings      []pendingWire      `json:"pendings"`
	Decisions     []decisionWire     `json:"decisions"`
	Waits         []json.RawMessage  `json:"waits"`
	OtherProjects []otherProjectWire `json:"other_projects"`
	Item          *listItemWire      `json:"item"`
	Parent        *itemWire          `json:"parent"`
	Children      []listItemWire     `json:"children"`
	Summary       string             `json:"summary"`
	Dependencies  []dependencyWire   `json:"dependencies"`
	StartMet      *bool              `json:"start_met"`
	BoardMet      *bool              `json:"board_met"`
	Dependents    []dependentWire    `json:"dependents"`
	Events        []eventWire        `json:"events"`
	Metrics       []metricWire       `json:"metrics"`
	Agents        []json.RawMessage  `json:"agents"`
	IntroducedBy  json.RawMessage    `json:"introduced_by"`
	OriginTraces  json.RawMessage    `json:"origin_traces"`
}

type createResponse struct {
	Items []createItemWire `json:"items"`
}

type createItemWire struct {
	ID        int64        `json:"id"`
	Kind      string       `json:"kind"`
	Title     string       `json:"title"`
	Issue     *string      `json:"issue"`
	Status    string       `json:"status"`
	Parent    *int64       `json:"parent"`
	Owner     *string      `json:"owner"`
	Assignee  *string      `json:"assignee"`
	Branch    *string      `json:"branch"`
	StatusAt  time.Time    `json:"status_at"`
	Blocked   *blockedWire `json:"blocked"`
	Duplicate bool         `json:"duplicate"`
}

type recordResponse struct {
	Records []recordResultWire `json:"records"`
}

type recordResultWire struct {
	Item      itemWire  `json:"item"`
	Event     string    `json:"event"`
	EventID   int64     `json:"event_id"`
	At        time.Time `json:"at"`
	Duplicate bool      `json:"duplicate"`
}

type noticeItemWire struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type noticeWire struct {
	Number     int64           `json:"number"`
	At         time.Time       `json:"at"`
	Project    *string         `json:"project"`
	Event      string          `json:"event"`
	Item       *noticeItemWire `json:"item"`
	Text       string          `json:"text"`
	Recipients []string        `json:"recipients"`
	Anomalies  []int64         `json:"anomalies"`
	HandedOver *handedOverWire `json:"handed_over"`
}

type handedOverWire struct {
	From   string `json:"from"`
	Number int64  `json:"number"`
}

type noticeListWire struct {
	Notifications      []noticeWire `json:"notifications"`
	Last               *int64       `json:"last"`
	More               *bool        `json:"more"`
	Reset              *bool        `json:"reset"`
	Wake               bool         `json:"wake"`
	ReportPeersAddress *bool        `json:"report_peers_address"`
}

func decodeStrict(t *testing.T, raw []byte, out any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		t.Fatalf("decoding %s: %v", raw, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("decoding %s: unexpected trailing data (%v)", raw, err)
	}
}

func startSessionHarness(t *testing.T, projects ...string) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t)
	h.Start()
	for _, project := range projects {
		h.Register(project)
	}
	h.Settle()
	return h
}

func repoDir(h *testkit.Harness, project string) string {
	return h.Repo(project).Path()
}

func callOK(t *testing.T, s *testkit.FakeSession, tool string, args any) testkit.Result {
	t.Helper()
	r := s.Call(tool, args)
	if r.Err != nil {
		t.Fatalf("tool %s failed: %v", tool, r.Err)
	}
	if r.Status != http.StatusOK {
		t.Fatalf("tool %s answered status %d, code %q, body %s", tool, r.Status, r.Code, r.Body)
	}
	return r
}

func callProblem(t *testing.T, s *testkit.FakeSession, tool string, args any, wantStatus int, wantCode string) problemDocument {
	t.Helper()
	r := s.Call(tool, args)
	if r.Err != nil {
		t.Fatalf("tool %s failed: %v", tool, r.Err)
	}
	if r.Status != wantStatus || r.Code != wantCode {
		t.Fatalf("tool %s = status %d, code %q, body %s; want status %d, code %q",
			tool, r.Status, r.Code, r.Body, wantStatus, wantCode)
	}
	var problem problemDocument
	decodeStrict(t, r.Body, &problem)
	if problem.Status != wantStatus {
		t.Fatalf("tool %s problem status = %d, want %d", tool, problem.Status, wantStatus)
	}
	if wantType := "urn:devflow:" + wantCode; problem.Type != wantType {
		t.Fatalf("tool %s problem type = %q, want %q", tool, problem.Type, wantType)
	}
	return problem
}

func requireDetailContains(t *testing.T, problem problemDocument, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(problem.Detail, want) {
			t.Fatalf("problem detail %q does not contain %q", problem.Detail, want)
		}
	}
}

func registerArgs(name, project, directory string, takeover bool) map[string]any {
	args := map[string]any{"name": name}
	if project != "" {
		args["project"] = project
		args["directory"] = directory
	}
	if takeover {
		args["takeover"] = true
	}
	return args
}

func registerGood(t *testing.T, s *testkit.FakeSession, name, project, directory string, takeover bool) sessionResponse {
	t.Helper()
	r := callOK(t, s, "session.register", registerArgs(name, project, directory, takeover))
	var out sessionResponse
	decodeStrict(t, r.Body, &out)
	if out.Name != name {
		t.Fatalf("session.register name = %q, want %q", out.Name, name)
	}
	if project == "" {
		if out.Project != nil || out.Directory != nil {
			t.Fatalf("session.register without project = %+v, want null project and directory", out)
		}
	} else {
		if out.Project == nil || *out.Project != project {
			t.Fatalf("session.register project = %v, want %q", out.Project, project)
		}
		if out.Directory == nil || *out.Directory != directory {
			t.Fatalf("session.register directory = %v, want %q", out.Directory, directory)
		}
	}
	return out
}

func renameGood(t *testing.T, s *testkit.FakeSession, args map[string]any, wantName, wantProject, wantDirectory string) sessionResponse {
	t.Helper()
	r := callOK(t, s, "session.rename", args)
	var out sessionResponse
	decodeStrict(t, r.Body, &out)
	if out.Name != wantName {
		t.Fatalf("session.rename name = %q, want %q", out.Name, wantName)
	}
	if wantProject == "" {
		if out.Project != nil || out.Directory != nil {
			t.Fatalf("session.rename = %+v, want null project and directory", out)
		}
	} else {
		if out.Project == nil || *out.Project != wantProject {
			t.Fatalf("session.rename project = %v, want %q", out.Project, wantProject)
		}
		if out.Directory == nil || *out.Directory != wantDirectory {
			t.Fatalf("session.rename directory = %v, want %q", out.Directory, wantDirectory)
		}
	}
	return out
}

func createItems(t *testing.T, s *testkit.FakeSession, items []map[string]any) createResponse {
	t.Helper()
	r := callOK(t, s, "ledger.create", map[string]any{"items": items})
	var out createResponse
	decodeStrict(t, r.Body, &out)
	if len(out.Items) != len(items) {
		t.Fatalf("ledger.create returned %d items, want %d", len(out.Items), len(items))
	}
	for i, item := range out.Items {
		if item.ID == 0 {
			t.Fatalf("ledger.create item %d has zero ID", i)
		}
		if item.Duplicate {
			t.Fatalf("ledger.create item %d unexpectedly duplicate", i)
		}
	}
	return out
}

func createUnit(t *testing.T, s *testkit.FakeSession, title string) int64 {
	t.Helper()
	out := createItems(t, s, []map[string]any{{"kind": "unit", "title": title}})
	return out.Items[0].ID
}

func recordEvents(t *testing.T, s *testkit.FakeSession, event string, ids []int64, extra map[string]any) recordResponse {
	t.Helper()
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = strconv.FormatInt(id, 10)
	}
	args := map[string]any{"items": refs, "event": event}
	for key, value := range extra {
		args[key] = value
	}
	r := callOK(t, s, "ledger.record", args)
	var out recordResponse
	decodeStrict(t, r.Body, &out)
	if len(out.Records) != len(ids) {
		t.Fatalf("ledger.record returned %d records, want %d", len(out.Records), len(ids))
	}
	return out
}

func dispatchUnits(t *testing.T, s *testkit.FakeSession, ids []int64, assignee string) {
	t.Helper()
	recordEvents(t, s, "dispatched", ids, map[string]any{"assignee": assignee})
}

func showItem(t *testing.T, s *testkit.FakeSession, id int64) showResponse {
	t.Helper()
	r := callOK(t, s, "ledger.show", map[string]any{"item": strconv.FormatInt(id, 10)})
	var out showResponse
	decodeStrict(t, r.Body, &out)
	if out.Item == nil {
		t.Fatalf("ledger.show item %d response has no item: %s", id, r.Body)
	}
	if out.Item.ID != id {
		t.Fatalf("ledger.show item ID = %d, want %d", out.Item.ID, id)
	}
	return out
}

func showProject(t *testing.T, s *testkit.FakeSession) showResponse {
	t.Helper()
	r := callOK(t, s, "ledger.show", nil)
	var out showResponse
	decodeStrict(t, r.Body, &out)
	return out
}

func listNotices(t *testing.T, s *testkit.FakeSession, after *int64) noticeListWire {
	t.Helper()
	var args any
	if after != nil {
		args = map[string]any{"after": *after}
	}
	r := callOK(t, s, "notify.events", args)
	var out noticeListWire
	decodeStrict(t, r.Body, &out)
	return out
}

func localRFC3339(at time.Time) string {
	return at.In(time.Local).Format(time.RFC3339)
}

func sessionByName(t *testing.T, h *testkit.Harness, name string) (sessionpkg.Session, bool) {
	t.Helper()
	var (
		found  sessionpkg.Session
		exists bool
	)
	service := testkit.Resolve[sessionpkg.Service](h)
	err := dbtx.Read(context.Background(), testkit.Resolve[speeddb.Database](h).DB(), func(tx *gorm.DB) error {
		s, lookupErr := service.ByName(tx, name)
		if lookupErr != nil {
			if code, ok := apperr.CodeOf(lookupErr); ok && code == apperr.UnknownSession {
				return nil
			}
			return lookupErr
		}
		found, exists = s, true
		return nil
	})
	if err != nil {
		t.Fatalf("reading session %q: %v", name, err)
	}
	return found, exists
}

func requireSession(t *testing.T, h *testkit.Harness, name string, wantID sessionpkg.SessionID) sessionpkg.Session {
	t.Helper()
	row, ok := sessionByName(t, h, name)
	if !ok {
		t.Fatalf("session %q is not registered", name)
	}
	if wantID != 0 && row.ID != wantID {
		t.Fatalf("session %q ID = %d, want %d", name, row.ID, wantID)
	}
	return row
}

func requireNoSession(t *testing.T, h *testkit.Harness, name string) {
	t.Helper()
	if row, ok := sessionByName(t, h, name); ok {
		t.Fatalf("session %q is registered as %+v, want none", name, row)
	}
}

func requireSessionProject(t *testing.T, h *testkit.Harness, name, wantProject string) {
	t.Helper()
	row, ok := sessionByName(t, h, name)
	if !ok {
		t.Fatalf("session %q is not registered", name)
	}
	if row.Project == 0 {
		t.Fatalf("session %q has no project, want %q", name, wantProject)
	}
	ext := testkit.Resolve[external.Service](h)
	var got string
	err := dbtx.Read(context.Background(), testkit.Resolve[speeddb.Database](h).DB(), func(tx *gorm.DB) error {
		project, getErr := ext.Get(tx, row.Project)
		if getErr != nil {
			return getErr
		}
		got = project.Name
		return nil
	})
	if err != nil {
		t.Fatalf("reading project of session %q: %v", name, err)
	}
	if got != wantProject {
		t.Fatalf("session %q project = %q, want %q", name, got, wantProject)
	}
}

func probeSessionKey(t *testing.T, h *testkit.Harness, key string) (int, string, problemDocument) {
	t.Helper()
	s := h.Connect(key)
	defer s.Exit()
	r := s.Call("notify.events", nil)
	if r.Err != nil {
		t.Fatalf("tool notify.events with key %q failed: %v", key, r.Err)
	}
	if r.Status == http.StatusOK {
		return r.Status, "", problemDocument{}
	}
	var problem problemDocument
	decodeStrict(t, r.Body, &problem)
	return r.Status, r.Code, problem
}

func requireKeyTakenOver(t *testing.T, h *testkit.Harness, key, wantName string) {
	t.Helper()
	status, code, problem := probeSessionKey(t, h, key)
	if status != http.StatusGone || code != "taken-over" {
		t.Fatalf("key %q answered status %d, code %q; want status %d, code taken-over",
			key, status, code, http.StatusGone)
	}
	requireDetailContains(t, problem, wantName, "registered by another session")
}

func observeProjectFacts(t *testing.T, h *testkit.Harness, name string) external.Facts {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	db := testkit.Resolve[speeddb.Database](h).DB()
	var project external.Project
	err := dbtx.Read(context.Background(), db, func(tx *gorm.DB) error {
		found, findErr := ext.Find(tx, name)
		if findErr != nil {
			return findErr
		}
		project = found
		return nil
	})
	if err != nil {
		t.Fatalf("finding project %q: %v", name, err)
	}
	if refreshErr := ext.Refresh(context.Background(), project.ID); refreshErr != nil {
		t.Fatalf("observing project %q: %v", name, refreshErr)
	}
	var facts external.Facts
	err = dbtx.Read(context.Background(), db, func(tx *gorm.DB) error {
		var factsErr error
		facts, factsErr = ext.Facts(tx, project.ID)
		return factsErr
	})
	if err != nil {
		t.Fatalf("reading facts of project %q: %v", name, err)
	}
	return facts
}

func requireCloneBranch(t *testing.T, h *testkit.Harness, projectName, branch, clone, commit string) {
	t.Helper()
	facts := observeProjectFacts(t, h, projectName)
	for _, seen := range facts.Branches {
		if seen.Name != branch {
			continue
		}
		if len(seen.Places) != 1 {
			t.Fatalf("branch %q places = %+v, want only clone %s", branch, seen.Places, clone)
		}
		place := seen.Places[0]
		if place.Remote || !samePath(place.Clone, clone) || place.Commit != commit {
			t.Fatalf("branch %q place = %+v, want clone %s at %s", branch, place, clone, commit)
		}
		return
	}
	t.Fatalf("branch %q not visible in project %q; branches: %+v", branch, projectName, facts.Branches)
}

func samePath(a, b string) bool {
	ca, err := filepath.EvalSymlinks(a)
	if err != nil {
		ca = filepath.Clean(a)
	}
	cb, err := filepath.EvalSymlinks(b)
	if err != nil {
		cb = filepath.Clean(b)
	}
	return ca == cb
}

func requireItemAssigneeID(t *testing.T, h *testkit.Harness, itemID int64, want sessionpkg.SessionID) {
	t.Helper()
	service := testkit.Resolve[ledger.Service](h)
	var got sessionpkg.SessionID
	err := dbtx.Read(context.Background(), testkit.Resolve[speeddb.Database](h).DB(), func(tx *gorm.DB) error {
		item, getErr := service.Get(tx, ledger.ItemID(itemID))
		if getErr != nil {
			return getErr
		}
		got = item.Assignee
		return nil
	})
	if err != nil {
		t.Fatalf("reading assignee of item %d: %v", itemID, err)
	}
	if got != want {
		t.Fatalf("item %d assignee = %d, want %d", itemID, got, want)
	}
}

func equalString(ptr *string, want string) bool {
	return ptr != nil && *ptr == want
}

func requireOwnerAssignee(t *testing.T, item *listItemWire, wantOwner, wantAssignee string) {
	t.Helper()
	if !equalString(item.Owner, wantOwner) {
		t.Fatalf("item owner = %v, want %q", item.Owner, wantOwner)
	}
	if wantAssignee == "" {
		if item.Assignee != nil {
			t.Fatalf("item assignee = %q, want null", *item.Assignee)
		}
		return
	}
	if !equalString(item.Assignee, wantAssignee) {
		t.Fatalf("item assignee = %v, want %q", item.Assignee, wantAssignee)
	}
}

func eventsBy(events []eventWire, event string) []eventWire {
	var out []eventWire
	for _, e := range events {
		if e.Event == event {
			out = append(out, e)
		}
	}
	return out
}
