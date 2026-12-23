package external

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"

	"github.com/wangzw/devflow/internal/external/github"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

var commentStart = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

const (
	commentProject = "example/app"
	commentPath    = "/repos/example/app/issues/comments"
)

type commentFixture struct {
	t       *testing.T
	m       *module
	server  *fakegithub.Server
	clock   *testclock.Clock
	id      ProjectID
	opts    Options
	p       part
	project string
}

func newCommentFixture(t *testing.T, extra ...core.Module) *commentFixture {
	t.Helper()
	return newCommentFixtureAt(t, commentStart, commentStart, extra...)
}

func newCommentFixtureAt(t *testing.T, clockStart, registeredAt time.Time, extra ...core.Module) *commentFixture {
	t.Helper()
	return newCommentFixtureNamed(t, commentProject, clockStart, registeredAt, extra...)
}

func newCommentFixtureNamed(t *testing.T, project string, clockStart, registeredAt time.Time, extra ...core.Module) *commentFixture {
	t.Helper()
	clk := testclock.New(clockStart)
	server := fakegithub.New(t, clk.Now)
	opts := Options{
		Clock:        clk,
		PollInterval: time.Minute,
		GitHubAPI:    server.URL(),
		GH:           testdataGH(t),
	}
	m := openModule(t, opts, extra...)
	m.registerComments()
	p := commentPart(t, m)
	id := addProject(t, m, Project{
		Name:         project,
		Target:       "main",
		Baseline:     "base",
		RegisteredAt: registeredAt,
	}, "")
	server.SetRepo(project, fakegithub.Repo{})
	return &commentFixture{t: t, m: m, server: server, clock: clk, id: id, opts: opts, p: p, project: project}
}

func commentPart(t *testing.T, m *module) part {
	t.Helper()
	for _, p := range m.parts {
		if p.name != commentsPartName {
			continue
		}
		if p.source != SourceGitHub {
			t.Fatalf("comments part source = %q, want %q", p.source, SourceGitHub)
		}
		if p.read == nil {
			t.Fatal("comments part has no read function")
		}
		return p
	}
	t.Fatalf("comments part is not registered; parts = %+v", m.parts)
	return part{}
}

func (f *commentFixture) run() error {
	f.t.Helper()
	return runPart(f.t, f.m, f.id, f.p)
}

func (f *commentFixture) runWithContext(ctx context.Context) error {
	f.t.Helper()
	in, err := f.m.loadRound(ctx, f.id)
	if err != nil {
		return err
	}
	if err = f.m.gh.Authenticate(ctx); err != nil {
		return err
	}
	a, err := f.p.read(ctx, in)
	if err != nil {
		return err
	}
	if a == nil {
		return nil
	}
	return f.m.commitPart(ctx, f.id, a, nil)
}

func (f *commentFixture) mustRun() {
	f.t.Helper()
	if err := f.run(); err != nil {
		f.t.Fatalf("run comments part: %v", err)
	}
}

func (f *commentFixture) addIssue(number int) {
	f.t.Helper()
	now := f.clock.Now()
	f.server.SetIssue(f.project, fakegithub.Issue{
		Number: number, Title: "issue", CreatedAt: now, UpdatedAt: now,
	})
}

func (f *commentFixture) addComment(issue int, body string) {
	f.t.Helper()
	f.server.AddComment(f.project, issue, body)
}

func (f *commentFixture) changes() []Change {
	f.t.Helper()
	return readChanges(f.t, f.m, 0, 1000)
}

func (f *commentFixture) position(key string) string {
	f.t.Helper()
	in, err := f.m.loadRound(f.t.Context(), f.id)
	if err != nil {
		f.t.Fatalf("loadRound: %v", err)
	}
	return in.Positions.Get(key)
}

func (f *commentFixture) cursor() (commentCursor, bool) {
	f.t.Helper()
	text := f.position(commentsCursorKey)
	if text == "" {
		return commentCursor{}, false
	}
	cursor, err := parseCommentCursor(text)
	if err != nil {
		f.t.Fatalf("parse stored comment cursor %q: %v", text, err)
	}
	return cursor, true
}

func (f *commentFixture) requireCursor(wantSince time.Time, wantPage int) {
	f.t.Helper()
	cursor, ok := f.cursor()
	if !ok {
		f.t.Fatalf("stored comment cursor is missing, want since %s page %d", wantSince.Format(time.RFC3339), wantPage)
	}
	if !cursor.since.Equal(wantSince) || cursor.page != wantPage {
		f.t.Errorf("stored comment cursor = since %s page %d, want since %s page %d",
			cursor.since.Format(time.RFC3339), cursor.page, wantSince.Format(time.RFC3339), wantPage)
	}
}

func (f *commentFixture) requireNoCursor() {
	f.t.Helper()
	if text := f.position(commentsCursorKey); text != "" {
		f.t.Errorf("stored comment cursor = %q, want cleared", text)
	}
}

func (f *commentFixture) rows() []issueCommentRow {
	f.t.Helper()
	return readIssueCommentRows(f.t, f.m.db)
}

func (f *commentFixture) useTransport(transport http.RoundTripper, configure ...func(*github.CoreConfig)) {
	f.t.Helper()
	f.m.gh = newTestGitHubCore(f.t, Options{
		GitHubAPI: f.server.URL(),
		GH:        testdataGH(f.t),
		Clock:     f.clock,
	}, func(cfg *github.CoreConfig) {
		cfg.HTTPClient = &http.Client{Transport: transport}
		for _, edit := range configure {
			if edit != nil {
				edit(cfg)
			}
		}
	})
}

type commentNoTimeoutClock struct {
	now func() time.Time
}

func (c commentNoTimeoutClock) Now() time.Time {
	return c.now()
}

func (c commentNoTimeoutClock) After(time.Duration) <-chan time.Time {
	return make(chan time.Time)
}

func commentPayloadJSON(id int64, issue int, body string, created, updated time.Time, issueURL, htmlURL string) string {
	raw, err := json.Marshal(map[string]any{
		"id":         id,
		"body":       body,
		"user":       map[string]string{"login": "commenter"},
		"created_at": created.UTC().Format(time.RFC3339),
		"updated_at": updated.UTC().Format(time.RFC3339),
		"issue_url":  issueURL,
		"html_url":   htmlURL,
	})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func commentListJSON(comments ...string) string {
	return "[" + strings.Join(comments, ",") + "]"
}

func commentDefaultIssueURL(project string, issue int) string {
	return "https://api.github.com/repos/" + project + "/issues/" + strconv.Itoa(issue)
}

func commentDefaultHTMLURL(project string, issue int, id int64) string {
	return "https://github.com/" + project + "/issues/" + strconv.Itoa(issue) + "#issuecomment-" + strconv.FormatInt(id, 10)
}

func commentWarnings(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if record["level"] == slog.LevelWarn.String() {
			out = append(out, record)
		}
	}
	return out
}

func decodeCommentData(t *testing.T, change Change) IssueCommentData {
	t.Helper()
	if change.Kind != ChangeIssueComment {
		t.Fatalf("change kind = %q, want %q", change.Kind, ChangeIssueComment)
	}
	var data IssueCommentData
	if err := json.Unmarshal(change.Data, &data); err != nil {
		t.Fatalf("decode comment change data: %v (%s)", err, change.Data)
	}
	return data
}

// TestCommentPartRegistration checks that registerComments adds the github
// comments part with a read function.
func TestCommentPartRegistration(t *testing.T) {
	t.Parallel()

	m := newModule(Options{Clock: testclock.New(commentStart)}, nil)
	if len(m.parts) != 0 {
		t.Fatalf("newModule parts = %d, want 0", len(m.parts))
	}
	m.registerComments()
	if len(m.parts) != 1 {
		t.Fatalf("registerComments registered %d parts, want 1", len(m.parts))
	}
	if p := commentPart(t, m); p.name != commentsPartName {
		t.Errorf("part name = %q, want %q", p.name, commentsPartName)
	}
}

// TestCommentGhostAuthorFromConstructedJSON checks comment conversion from
// constructed GitHub JSON, including a deleted author, pull request comments
// and comments created before the start.
func TestCommentGhostAuthorFromConstructedJSON(t *testing.T) {
	t.Parallel()

	const (
		pullHTML  = "https://github.com/example/app/pull/5#issuecomment-7"
		issueURL  = "https://api.github.com/repos/example/app/issues/3"
		issueHTML = "https://github.com/example/app/issues/3#issuecomment-7"
	)
	cases := []struct {
		name       string
		raw        string
		wantEmit   bool
		wantAuthor string
		wantErr    bool
	}{
		{
			name:       "null user",
			raw:        `{"id":7,"body":"hello","user":null,"created_at":"2026-06-01T10:01:00Z","updated_at":"2026-06-01T10:01:00Z","html_url":"` + issueHTML + `","issue_url":"` + issueURL + `"}`,
			wantEmit:   true,
			wantAuthor: "ghost",
		},
		{
			name:       "missing user",
			raw:        `{"id":7,"body":"hello","created_at":"2026-06-01T10:01:00Z","updated_at":"2026-06-01T10:01:00Z","html_url":"` + issueHTML + `","issue_url":"` + issueURL + `"}`,
			wantEmit:   true,
			wantAuthor: "ghost",
		},
		{
			name:       "empty login",
			raw:        `{"id":7,"body":"hello","user":{"login":""},"created_at":"2026-06-01T10:01:00Z","updated_at":"2026-06-01T10:01:00Z","html_url":"` + issueHTML + `","issue_url":"` + issueURL + `"}`,
			wantEmit:   true,
			wantAuthor: "ghost",
		},
		{
			name:       "login",
			raw:        `{"id":7,"body":"hello","user":{"login":"alice"},"created_at":"2026-06-01T10:01:00Z","updated_at":"2026-06-01T10:01:00Z","html_url":"` + issueHTML + `","issue_url":"` + issueURL + `"}`,
			wantEmit:   true,
			wantAuthor: "alice",
		},
		{
			name:     "pull request comment",
			raw:      `{"id":7,"body":"hello","user":null,"created_at":"2026-06-01T10:01:00Z","updated_at":"2026-06-01T10:01:00Z","html_url":"` + pullHTML + `","issue_url":"` + issueURL + `"}`,
			wantEmit: false,
		},
		{
			name:     "comment created before start",
			raw:      `{"id":7,"body":"hello","user":{"login":"alice"},"created_at":"2026-06-01T09:59:00Z","updated_at":"2026-06-01T10:01:00Z","html_url":"` + issueHTML + `","issue_url":"` + issueURL + `"}`,
			wantEmit: false,
		},
		{
			name:     "other repository issue url",
			raw:      `{"id":7,"body":"hello","user":{"login":"alice"},"created_at":"2026-06-01T10:01:00Z","updated_at":"2026-06-01T10:01:00Z","html_url":"` + issueHTML + `","issue_url":"https://api.github.com/repos/other/app/issues/3"}`,
			wantEmit: false,
		},
		{
			name:    "malformed issue url",
			raw:     `{"id":7,"body":"hello","user":{"login":"alice"},"created_at":"2026-06-01T10:01:00Z","updated_at":"2026-06-01T10:01:00Z","html_url":"` + issueHTML + `","issue_url":"https://api.github.com/repos/example/app/no-issue"}`,
			wantErr: true,
		},
		{
			name:    "malformed html url",
			raw:     `{"id":7,"body":"hello","user":{"login":"alice"},"created_at":"2026-06-01T10:01:00Z","updated_at":"2026-06-01T10:01:00Z","html_url":"https://github.com/example/app/other/3","issue_url":"` + issueURL + `"}`,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			record, data, emit, err := issueCommentChange([]byte(tc.raw), commentProject, commentStart)
			if tc.wantErr {
				if err == nil {
					t.Fatal("issueCommentChange succeeded, want an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("issueCommentChange: %v", err)
			}
			if emit != tc.wantEmit {
				t.Fatalf("emit = %v, want %v", emit, tc.wantEmit)
			}
			if !emit {
				return
			}
			if record.id != 7 {
				t.Errorf("record id = %d, want 7", record.id)
			}
			if !record.createdAt.Equal(commentStart.Add(time.Minute)) {
				t.Errorf("record createdAt = %v, want %v", record.createdAt, commentStart.Add(time.Minute))
			}
			want := IssueCommentData{
				Issue: 3, CommentID: 7, Author: tc.wantAuthor, Body: "hello", URL: issueHTML,
			}
			if data != want {
				t.Errorf("data = %+v, want %+v", data, want)
			}
		})
	}
}

// TestCommentRequestQueryAndRegistrationFloor checks the explicit list query
// parameters and that the start is the registration time truncated to a second.
func TestCommentRequestQueryAndRegistrationFloor(t *testing.T) {
	t.Parallel()

	registeredAt := commentStart.Add(700 * time.Millisecond)
	f := newCommentFixtureAt(t, registeredAt, registeredAt)
	f.addIssue(1)
	f.addComment(1, "same second")
	f.mustRun()

	reqs := f.server.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	if reqs[0].Path != commentPath {
		t.Errorf("request path = %q, want %q", reqs[0].Path, commentPath)
	}
	q := requestQuery(t, reqs[0])
	if q.Get("sort") != "updated" || q.Get("direction") != "asc" || q.Get("per_page") != "100" {
		t.Errorf("query = %q, want sort=updated direction=asc per_page=100", reqs[0].Query)
	}
	if got, want := q.Get("since"), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("since = %q, want %q", got, want)
	}
	if q.Get("page") != "" {
		t.Errorf("query = %q, unexpectedly has page", reqs[0].Query)
	}

	changes := f.changes()
	if len(changes) != 1 {
		t.Fatalf("changes = %d, want 1", len(changes))
	}
	data := decodeCommentData(t, changes[0])
	if data.Issue != 1 || data.CommentID != 1 || data.Author != "commenter" || data.Body != "same second" {
		t.Errorf("comment data = %+v", data)
	}
	if got, want := f.position(commentsSinceKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}
	wantRows := []issueCommentRow{
		{ProjectID: f.id, CommentID: 1, Issue: 1, CreatedAt: timeText(commentStart), Seq: 1},
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments = %+v, want %+v", got, wantRows)
	}
}

// TestCommentNewCommentsEmitChangeAtAndData checks that new issue comments each
// emit one change with the designed time and data.
func TestCommentNewCommentsEmitChangeAtAndData(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.addIssue(2)

	f.clock.Advance(time.Minute)
	t1 := f.clock.Now()
	f.addComment(1, "first body")
	f.clock.Advance(time.Minute)
	t2 := f.clock.Now()
	f.addComment(2, "second body")
	f.mustRun()

	changes := f.changes()
	if len(changes) != 2 {
		t.Fatalf("changes = %d, want 2", len(changes))
	}
	want := []struct {
		at   time.Time
		data IssueCommentData
	}{
		{
			at: t1,
			data: IssueCommentData{
				Issue: 1, CommentID: 1, Author: "commenter", Body: "first body",
				URL: "https://github.com/example/app/issues/1#issuecomment-1",
			},
		},
		{
			at: t2,
			data: IssueCommentData{
				Issue: 2, CommentID: 2, Author: "commenter", Body: "second body",
				URL: "https://github.com/example/app/issues/2#issuecomment-2",
			},
		},
	}
	for i, change := range changes {
		if change.Seq != int64(i+1) {
			t.Errorf("change %d seq = %d, want %d", i, change.Seq, i+1)
		}
		if change.ProjectID != f.id {
			t.Errorf("change %d project = %d, want %d", i, change.ProjectID, f.id)
		}
		if change.Kind != ChangeIssueComment {
			t.Errorf("change %d kind = %q, want %q", i, change.Kind, ChangeIssueComment)
		}
		if !change.At.Equal(want[i].at) || change.At.Location() != time.UTC {
			t.Errorf("change %d at = %v (%v), want %v UTC", i, change.At, change.At.Location(), want[i].at)
		}
		if data := decodeCommentData(t, change); data != want[i].data {
			t.Errorf("change %d data = %+v, want %+v", i, data, want[i].data)
		}
	}
	if got, want := f.position(commentsSinceKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}
	wantRows := []issueCommentRow{
		{ProjectID: f.id, CommentID: 1, Issue: 1, CreatedAt: timeText(t1), Seq: 1},
		{ProjectID: f.id, CommentID: 2, Issue: 2, CreatedAt: timeText(t2), Seq: 2},
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments = %+v, want %+v", got, wantRows)
	}
}

// TestCommentBeforeRegistrationNoChange checks that comments created before
// registration produce no change, even after they are edited later.
func TestCommentBeforeRegistrationNoChange(t *testing.T) {
	t.Parallel()

	f := newCommentFixtureAt(t, commentStart.Add(-time.Minute), commentStart)
	f.addIssue(1)
	f.clock.Advance(30 * time.Second)
	f.addComment(1, "old")
	f.clock.Advance(time.Minute)
	f.mustRun()
	if changes := f.changes(); len(changes) != 0 {
		t.Fatalf("changes before registration edit = %d, want 0", len(changes))
	}

	f.clock.Advance(30 * time.Second)
	f.server.EditComment(f.project, 1, 1, "old edited")
	f.mustRun()
	if changes := f.changes(); len(changes) != 0 {
		t.Fatalf("changes after editing old comment = %d, want 0", len(changes))
	}
	if rows := f.rows(); len(rows) != 0 {
		t.Errorf("external_issue_comments after old comment = %+v, want empty", rows)
	}
	if got, want := f.position(commentsSinceKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}
}

// TestCommentRereadSameRoundNoDuplicate checks that reading the same comments
// again in the same round emits nothing new and writes nothing.
func TestCommentRereadSameRoundNoDuplicate(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(time.Minute)
	f.addComment(1, "once")
	f.mustRun()
	first := f.changes()
	if len(first) != 1 {
		t.Fatalf("first changes = %d, want 1", len(first))
	}

	before := dbtest.Dump(t, f.m.db)
	f.mustRun()
	if after := dbtest.Dump(t, f.m.db); after != before {
		t.Errorf("same-round reread changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
	second := f.changes()
	if len(second) != 1 {
		t.Fatalf("changes after reread = %d, want 1", len(second))
	}
	if second[0].Seq != first[0].Seq || !second[0].At.Equal(first[0].At) || string(second[0].Data) != string(first[0].Data) {
		t.Errorf("change after reread = %+v, want %+v", second[0], first[0])
	}
	reqs := f.server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	if reqs[0].Status != http.StatusOK || reqs[1].Status != http.StatusNotModified {
		t.Errorf("statuses = [%d, %d], want [200, 304]", reqs[0].Status, reqs[1].Status)
	}
}

// TestCommentRestartNoDuplicateOrMiss checks that a new module instance reads
// the persisted dedupe rows and position without repeating old comments or losing new ones.
func TestCommentRestartNoDuplicateOrMiss(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(time.Minute)
	f.addComment(1, "first")
	f.mustRun()

	restarted := newModule(f.opts, f.m.db)
	restarted.registerComments()
	p := commentPart(t, restarted)
	f.clock.Advance(time.Minute)
	f.addComment(1, "second")
	if err := runPart(t, restarted, f.id, p); err != nil {
		t.Fatalf("run comments part after restart: %v", err)
	}

	changes := readChanges(t, restarted, 0, 100)
	if len(changes) != 2 {
		t.Fatalf("changes after restart = %d, want 2", len(changes))
	}
	wantBodies := []string{"first", "second"}
	for i, change := range changes {
		data := decodeCommentData(t, change)
		if data.CommentID != int64(i+1) || data.Body != wantBodies[i] {
			t.Errorf("change %d data = %+v, want comment %d body %q", i, data, i+1, wantBodies[i])
		}
	}
	reqs := f.server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	if reqs[1].Status != http.StatusOK {
		t.Errorf("request after restart status = %d, want 200", reqs[1].Status)
	}
}

// TestCommentTenDayOutageResumesWithoutRebaseline checks that a ten-day outage
// keeps the saved comment position and baseline, emits the comments added while
// stopped once, and advances a complete round to the round start minus the overlap.
func TestCommentTenDayOutageResumesWithoutRebaseline(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(time.Minute)
	oldAt := f.clock.Now()
	f.addComment(1, "before outage")
	f.clock.Advance(10 * time.Minute)
	f.mustRun()

	savedSince := commentStart.Add(6 * time.Minute).Format(time.RFC3339)
	if got := f.position(commentsSinceKey); got != savedSince {
		t.Fatalf("stored since before outage = %q, want %q", got, savedSince)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Fatalf("stored baseline before outage = %q, want %q", got, want)
	}

	f.clock.Advance(9 * 24 * time.Hour)
	firstOutageAt := f.clock.Now()
	f.addComment(1, "during outage one")
	f.clock.Advance(24 * time.Hour)
	secondOutageAt := f.clock.Now()
	f.addComment(1, "during outage two")
	restartAt := f.clock.Now()
	f.mustRun()

	reqs := f.server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests after restart = %d, want 2", len(reqs))
	}
	if got := requestQuery(t, reqs[1]).Get("since"); got != savedSince {
		t.Errorf("request since after restart = %q, want saved position %q", got, savedSince)
	}
	if got, want := f.position(commentsSinceKey), restartAt.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since after restart = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline after restart = %q, want unchanged %q", got, want)
	}
	wantRows := []issueCommentRow{
		{ProjectID: f.id, CommentID: 1, Issue: 1, CreatedAt: timeText(oldAt), Seq: 1},
		{ProjectID: f.id, CommentID: 2, Issue: 1, CreatedAt: timeText(firstOutageAt), Seq: 2},
		{ProjectID: f.id, CommentID: 3, Issue: 1, CreatedAt: timeText(secondOutageAt), Seq: 3},
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments after restart = %+v, want %+v", got, wantRows)
	}
	changes := f.changes()
	if len(changes) != 3 {
		t.Fatalf("changes after restart = %d, want 3", len(changes))
	}
	wantAt := []time.Time{oldAt, firstOutageAt, secondOutageAt}
	wantBodies := []string{"before outage", "during outage one", "during outage two"}
	for i, change := range changes {
		data := decodeCommentData(t, change)
		if data.CommentID != int64(i+1) || data.Body != wantBodies[i] {
			t.Errorf("change %d data = %+v, want comment %d body %q", i, data, i+1, wantBodies[i])
		}
		if !change.At.Equal(wantAt[i]) {
			t.Errorf("change %d at = %v, want %v", i, change.At, wantAt[i])
		}
	}

	f.clock.Advance(time.Minute)
	nextAt := f.clock.Now()
	f.mustRun()
	if got := len(f.server.Requests()); got != 3 {
		t.Errorf("requests after quiet follow-up round = %d, want 3", got)
	}
	if got := f.changes(); len(got) != 3 {
		t.Errorf("changes after quiet follow-up round = %d, want 3", len(got))
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments after quiet follow-up round = %+v, want %+v", got, wantRows)
	}
	if got, want := f.position(commentsSinceKey), nextAt.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since after quiet follow-up round = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline after quiet follow-up round = %q, want %q", got, want)
	}
}

// TestCommentEditOldCommentNoChange checks that editing an old issue comment
// produces no new change, both inside and after the overlap window.
func TestCommentEditOldCommentNoChange(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(time.Minute)
	f.addComment(1, "old")
	f.mustRun()

	f.clock.Advance(30 * time.Second)
	f.server.EditComment(f.project, 1, 1, "old edit in window")
	f.mustRun()
	if changes := f.changes(); len(changes) != 1 {
		t.Fatalf("changes after in-window edit = %d, want 1", len(changes))
	}

	f.clock.Advance(5*time.Minute + 30*time.Second)
	f.addComment(1, "new")
	f.mustRun()
	if changes := f.changes(); len(changes) != 2 {
		t.Fatalf("changes after second comment = %d, want 2", len(changes))
	}
	if got, want := f.position(commentsSinceKey), commentStart.Add(2*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
	wantRows := []issueCommentRow{
		{ProjectID: f.id, CommentID: 1, Issue: 1, CreatedAt: timeText(commentStart.Add(time.Minute)), Seq: 1},
		{ProjectID: f.id, CommentID: 2, Issue: 1, CreatedAt: timeText(commentStart.Add(7 * time.Minute)), Seq: 2},
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments after second comment = %+v, want %+v", got, wantRows)
	}

	f.clock.Advance(time.Minute)
	f.server.EditComment(f.project, 1, 1, "old edit after position advance")
	f.mustRun()
	if changes := f.changes(); len(changes) != 2 {
		t.Fatalf("changes after editing recorded old comment = %d, want 2", len(changes))
	}
	if got, want := f.position(commentsSinceKey), commentStart.Add(3*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments after late edit = %+v, want %+v", got, wantRows)
	}
}

// TestCommentPullRequestCommentNoChange checks that comments on pull requests
// produce no change while a new issue comment still does.
func TestCommentPullRequestCommentNoChange(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.server.SetPullRequest(commentProject, fakegithub.PullRequest{
		Number: 2, Title: "pr", Head: "topic", HeadSHA: "sha",
		CreatedAt: f.clock.Now(), UpdatedAt: f.clock.Now(),
	})
	f.clock.Advance(time.Minute)
	f.addComment(2, "pull request comment")
	f.mustRun()
	if changes := f.changes(); len(changes) != 0 {
		t.Fatalf("changes for pull request comment = %d, want 0", len(changes))
	}

	f.clock.Advance(time.Minute)
	f.addComment(1, "issue comment")
	f.mustRun()
	changes := f.changes()
	if len(changes) != 1 {
		t.Fatalf("changes after issue comment = %d, want 1", len(changes))
	}
	want := IssueCommentData{
		Issue: 1, CommentID: 2, Author: "commenter", Body: "issue comment",
		URL: "https://github.com/example/app/issues/1#issuecomment-2",
	}
	if data := decodeCommentData(t, changes[0]); data != want {
		t.Errorf("comment data = %+v, want %+v", data, want)
	}
}

// TestCommentPullNamedRepositoryAndOwner checks that a repository or owner named
// pull does not hide issue comments or turn pull request comments into changes.
func TestCommentPullNamedRepositoryAndOwner(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		project string
	}{
		{name: "repository named pull", project: "example/pull"},
		{name: "owner named pull", project: "pull/app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCommentFixtureNamed(t, tc.project, commentStart, commentStart)
			f.addIssue(1)
			f.server.SetPullRequest(tc.project, fakegithub.PullRequest{
				Number: 2, Title: "pr", Head: "topic", HeadSHA: "sha",
				CreatedAt: f.clock.Now(), UpdatedAt: f.clock.Now(),
			})
			f.clock.Advance(time.Minute)
			f.addComment(1, "issue comment")
			f.clock.Advance(time.Minute)
			f.addComment(2, "pull request comment")
			f.mustRun()

			changes := f.changes()
			if len(changes) != 1 {
				t.Fatalf("changes = %d, want 1", len(changes))
			}
			want := IssueCommentData{
				Issue: 1, CommentID: 1, Author: "commenter", Body: "issue comment",
				URL: "https://github.com/" + tc.project + "/issues/1#issuecomment-1",
			}
			if data := decodeCommentData(t, changes[0]); data != want {
				t.Errorf("comment data = %+v, want %+v", data, want)
			}
		})
	}
}

type hideFirstCommentTransport struct {
	base     http.RoundTripper
	path     string
	hideBody string

	mu   sync.Mutex
	seen bool
}

func (tr *hideFirstCommentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := tr.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if req.Method != http.MethodGet || req.URL.Path != tr.path {
		return resp, nil
	}
	tr.mu.Lock()
	hide := !tr.seen
	tr.seen = true
	tr.mu.Unlock()
	if !hide {
		return resp, nil
	}

	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	var items []map[string]any
	if unmarshalErr := json.Unmarshal(body, &items); unmarshalErr != nil {
		return nil, unmarshalErr
	}
	kept := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if text, ok := item["body"].(string); ok && text == tr.hideBody {
			continue
		}
		kept = append(kept, item)
	}
	filtered, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(filtered))
	resp.ContentLength = int64(len(filtered))
	resp.Header.Set("Content-Length", strconv.Itoa(len(filtered)))
	resp.Header.Del("ETag")
	return resp, nil
}

// TestCommentLateCommentWithinFiveMinutes checks that a comment omitted by an
// earlier response is still read after the start advances, because the start
// retreats five minutes from the latest update.
func TestCommentLateCommentWithinFiveMinutes(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(3 * time.Minute)
	lateAt := f.clock.Now()
	f.addComment(1, "late")
	f.clock.Advance(3 * time.Minute)
	visibleAt := f.clock.Now()
	f.addComment(1, "visible")

	transport := &hideFirstCommentTransport{base: http.DefaultTransport, path: commentPath, hideBody: "late"}
	f.m.gh = newTestGitHubCore(t, Options{
		GitHubAPI: f.server.URL(),
		GH:        testdataGH(t),
		Clock:     f.clock,
	}, func(cfg *github.CoreConfig) {
		cfg.HTTPClient = &http.Client{Transport: transport}
	})

	f.mustRun()
	first := f.changes()
	if len(first) != 1 {
		t.Fatalf("first changes = %d, want 1", len(first))
	}
	if data := decodeCommentData(t, first[0]); data.CommentID != 2 || data.Body != "visible" {
		t.Errorf("first change data = %+v, want visible comment 2", data)
	}
	if got, want := f.position(commentsSinceKey), visibleAt.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since after first round = %q, want %q", got, want)
	}

	f.mustRun()
	changes := f.changes()
	if len(changes) != 2 {
		t.Fatalf("changes after second round = %d, want 2", len(changes))
	}
	second := changes[1]
	data := decodeCommentData(t, second)
	if data.CommentID != 1 || data.Body != "late" {
		t.Errorf("second change data = %+v, want late comment 1", data)
	}
	if !second.At.Equal(lateAt) {
		t.Errorf("late change at = %v, want %v", second.At, lateAt)
	}
	reqs := f.server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	wantSinces := []string{commentStart.Format(time.RFC3339), visibleAt.Add(-commentOverlap).Format(time.RFC3339)}
	for i, req := range reqs {
		q := requestQuery(t, req)
		if q.Get("since") != wantSinces[i] {
			t.Errorf("request %d since = %q, want %q", i, q.Get("since"), wantSinces[i])
		}
		if q.Get("sort") != "updated" || q.Get("direction") != "asc" {
			t.Errorf("request %d query = %q", i, req.Query)
		}
		if req.Status != http.StatusOK {
			t.Errorf("request %d status = %d, want 200", i, req.Status)
		}
	}
}

// TestCommentWriteFailureRollsBackAndRetryEmitsOnce checks that failing any
// write leaves no change or position and that a later retry emits one change.
func TestCommentWriteFailureRollsBackAndRetryEmitsOnce(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	f := newCommentFixture(t, snapshotFaultModule(fault))
	f.addIssue(1)
	f.clock.Advance(time.Minute)
	at := f.clock.Now()
	f.addComment(1, "retry")
	dbtest.FailEachWrite(t, f.m.db, fault, func() error {
		return f.run()
	})

	changes := f.changes()
	if len(changes) != 1 {
		t.Fatalf("changes after FailEachWrite = %d, want 1", len(changes))
	}
	if !changes[0].At.Equal(at) {
		t.Errorf("change at = %v, want %v", changes[0].At, at)
	}
	if data := decodeCommentData(t, changes[0]); data.CommentID != 1 || data.Body != "retry" {
		t.Errorf("change data = %+v", data)
	}
	if got, want := f.position(commentsSinceKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}
	wantRows := []issueCommentRow{
		{ProjectID: f.id, CommentID: 1, Issue: 1, CreatedAt: timeText(at), Seq: 1},
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments = %+v, want %+v", got, wantRows)
	}
	f.mustRun()
	if got := len(f.changes()); got != 1 {
		t.Errorf("changes after retry = %d, want 1", got)
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments after retry = %+v, want %+v", got, wantRows)
	}
}

// TestCommentReadFailureWritesNothing checks that a failed list read leaves the
// database unchanged both without and with prior comment state.
func TestCommentReadFailureWritesNothing(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(time.Minute)
	f.addComment(1, "first")
	f.server.Fail(fakegithub.Fault{Kind: "server-error", Path: commentPath})

	before := dbtest.Dump(t, f.m.db)
	err := f.run()
	if err == nil {
		t.Fatal("run comments part succeeded, want an error")
	}
	if kind, ok := github.KindOf(err); !ok || kind != github.GitHub {
		t.Errorf("error = %v, want github-error", err)
	}
	if !strings.HasPrefix(err.Error(), "cannot read comments: ") {
		t.Errorf("error = %q, want it to start with cannot read comments: ", err.Error())
	}
	var readErr *readError
	if !errors.As(err, &readErr) || readErr.What != "comments" {
		t.Errorf("error = %v, want *readError with What comments", err)
	}
	if after := dbtest.Dump(t, f.m.db); after != before {
		t.Errorf("failed read changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}

	f.server.Fail(fakegithub.Fault{})
	f.mustRun()
	if changes := f.changes(); len(changes) != 1 {
		t.Fatalf("changes after recovery = %d, want 1", len(changes))
	}

	f.clock.Advance(time.Minute)
	f.addComment(1, "second")
	f.server.Fail(fakegithub.Fault{Kind: "server-error", Path: commentPath})
	before = dbtest.Dump(t, f.m.db)
	if err := f.run(); err == nil {
		t.Fatalf("second failed read error = %v, want github-error", err)
	} else if kind, ok := github.KindOf(err); !ok || kind != github.GitHub {
		t.Fatalf("second failed read error = %v, want github-error", err)
	}
	if after := dbtest.Dump(t, f.m.db); after != before {
		t.Errorf("second failed read changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if changes := f.changes(); len(changes) != 1 {
		t.Errorf("changes after second failed read = %d, want 1", len(changes))
	}

	f.server.Fail(fakegithub.Fault{})
	f.mustRun()
	if changes := f.changes(); len(changes) != 2 {
		t.Fatalf("changes after second recovery = %d, want 2", len(changes))
	}
}

// TestCommentProcessedAtBoundaryNotRepeated checks that a recorded comment
// updated exactly at the new start is not emitted again on the next read.
func TestCommentProcessedAtBoundaryNotRepeated(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(time.Minute)
	firstAt := f.clock.Now()
	f.addComment(1, "first")
	f.clock.Advance(5 * time.Minute)
	secondAt := f.clock.Now()
	f.addComment(1, "second")
	f.mustRun()

	if changes := f.changes(); len(changes) != 2 {
		t.Fatalf("changes after first round = %d, want 2", len(changes))
	}
	if got, want := f.position(commentsSinceKey), firstAt.Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
	wantRows := []issueCommentRow{
		{ProjectID: f.id, CommentID: 1, Issue: 1, CreatedAt: timeText(firstAt), Seq: 1},
		{ProjectID: f.id, CommentID: 2, Issue: 1, CreatedAt: timeText(secondAt), Seq: 2},
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Fatalf("external_issue_comments = %+v, want %+v", got, wantRows)
	}

	f.mustRun()
	changes := f.changes()
	if len(changes) != 2 {
		t.Fatalf("changes after second round = %d, want 2", len(changes))
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments after second round = %+v, want %+v", got, wantRows)
	}
}

// TestCommentKeepsLastDuplicateBody checks that a comment read twice in one
// round carries the body from its last occurrence.
func TestCommentKeepsLastDuplicateBody(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	for i := 1; i <= 100; i++ {
		f.clock.Advance(time.Second)
		f.addComment(1, "c"+strconv.Itoa(i))
	}
	transport := &updateAfterResponseTransport{
		base: http.DefaultTransport,
		afterFirst: func() {
			f.clock.Advance(5 * time.Second)
			f.server.EditComment(f.project, 1, 100, "c100 edited")
		},
	}
	f.m.gh = newTestGitHubCore(t, Options{
		GitHubAPI: f.server.URL(),
		GH:        testdataGH(t),
		Clock:     f.clock,
	}, func(cfg *github.CoreConfig) {
		cfg.HTTPClient = &http.Client{Transport: transport}
	})
	f.mustRun()

	changes := f.changes()
	if len(changes) != 100 {
		t.Fatalf("changes = %d, want 100", len(changes))
	}
	boundary := 0
	for _, change := range changes {
		data := decodeCommentData(t, change)
		if data.CommentID != 100 {
			continue
		}
		boundary++
		if data.Body != "c100 edited" {
			t.Errorf("comment 100 body = %q, want c100 edited", data.Body)
		}
	}
	if boundary != 1 {
		t.Errorf("changes for comment 100 = %d, want 1", boundary)
	}
}

// TestCommentKeepsDedupRowsWhilePositionAdvances checks that the dedupe table
// keeps every recorded comment while the position advances with rounds.
func TestCommentKeepsDedupRowsWhilePositionAdvances(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(time.Minute)
	firstAt := f.clock.Now()
	f.addComment(1, "first")
	f.mustRun()
	wantRows := []issueCommentRow{
		{ProjectID: f.id, CommentID: 1, Issue: 1, CreatedAt: timeText(firstAt), Seq: 1},
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Fatalf("external_issue_comments after round 1 = %+v, want %+v", got, wantRows)
	}

	f.clock.Advance(9 * time.Minute)
	secondAt := f.clock.Now()
	f.addComment(1, "second")
	f.mustRun()
	if got, want := f.position(commentsSinceKey), commentStart.Add(5*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("stored since after round 2 = %q, want %q", got, want)
	}
	wantRows = append(wantRows, issueCommentRow{ProjectID: f.id, CommentID: 2, Issue: 1, CreatedAt: timeText(secondAt), Seq: 2})
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Fatalf("external_issue_comments after round 2 = %+v, want %+v", got, wantRows)
	}

	f.clock.Advance(2 * time.Minute)
	thirdAt := f.clock.Now()
	f.addComment(1, "third")
	f.mustRun()
	if got, want := f.position(commentsSinceKey), commentStart.Add(7*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("stored since after round 3 = %q, want %q", got, want)
	}
	wantRows = append(wantRows, issueCommentRow{ProjectID: f.id, CommentID: 3, Issue: 1, CreatedAt: timeText(thirdAt), Seq: 3})
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments after round 3 = %+v, want %+v", got, wantRows)
	}
	if changes := f.changes(); len(changes) != 3 {
		t.Fatalf("changes after round 3 = %d, want 3", len(changes))
	}
}

// TestCommentDeduplicatesBoundaryAcrossPages checks that a comment returned
// again when a full first page restarts from its latest update emits once.
func TestCommentDeduplicatesBoundaryAcrossPages(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	for i := 1; i <= 100; i++ {
		f.clock.Advance(time.Second)
		f.addComment(1, "c"+strconv.Itoa(i))
	}
	f.mustRun()

	changes := f.changes()
	if len(changes) != 100 {
		t.Fatalf("changes = %d, want 100", len(changes))
	}
	for i, change := range changes {
		data := decodeCommentData(t, change)
		if data.CommentID != int64(i+1) {
			t.Errorf("change %d comment id = %d, want %d", i, data.CommentID, i+1)
		}
	}
	reqs := f.server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	second := requestQuery(t, reqs[1])
	wantSince := commentStart.Add(100 * time.Second).Format(time.RFC3339)
	if second.Get("since") != wantSince || second.Get("page") != "" {
		t.Errorf("second query = %q, want since=%s without page", reqs[1].Query, wantSince)
	}
	if got, want := f.position(commentsSinceKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}
}

// TestCommentMissingPositionsFallback checks that a project without comment
// positions reads from its registration time and stores it as the baseline.
func TestCommentMissingPositionsFallback(t *testing.T) {
	t.Parallel()

	f := newCommentFixtureAt(t, commentStart.Add(10*time.Minute), commentStart)
	f.addIssue(1)
	f.addComment(1, "new")
	f.mustRun()

	reqs := f.server.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	if got := requestQuery(t, reqs[0]).Get("since"); got != commentStart.Format(time.RFC3339) {
		t.Errorf("since = %q, want %q", got, commentStart.Format(time.RFC3339))
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}
	if got, want := f.position(commentsSinceKey), commentStart.Add(5*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
	if changes := f.changes(); len(changes) != 1 {
		t.Fatalf("changes = %d, want 1", len(changes))
	}
}

// TestCommentMissingBaselineUsesPosition checks that an upgraded project with
// only comments.since stores that position as its baseline and does not replay
// older edited comments.
func TestCommentMissingBaselineUsesPosition(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(30 * time.Minute)
	f.addComment(1, "old")
	f.clock.Advance(2 * time.Hour)
	f.server.EditComment(f.project, 1, 1, "old edited")
	f.addComment(1, "new")
	oldSince := commentStart.Add(2 * time.Hour)
	snapshotWrite(t, f.m, f.id, func(w *snapshotWriter) error {
		return w.SetPosition(commentsSinceKey, oldSince.Format(time.RFC3339))
	})
	f.clock.Advance(30 * time.Minute)
	f.mustRun()

	reqs := f.server.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	if got, want := requestQuery(t, reqs[0]).Get("since"), oldSince.Format(time.RFC3339); got != want {
		t.Errorf("since = %q, want %q", got, want)
	}
	changes := f.changes()
	if len(changes) != 1 {
		t.Fatalf("changes = %d, want 1", len(changes))
	}
	if data := decodeCommentData(t, changes[0]); data.CommentID != 2 || data.Body != "new" {
		t.Errorf("change data = %+v, want new comment 2", data)
	}
	if got, want := f.position(commentsBaselineKey), oldSince.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}
	if got, want := f.position(commentsSinceKey), commentStart.Add(2*time.Hour+55*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
	wantRows := []issueCommentRow{
		{ProjectID: f.id, CommentID: 2, Issue: 1, CreatedAt: timeText(oldSince.Add(30 * time.Minute)), Seq: 1},
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments = %+v, want %+v", got, wantRows)
	}
}

// TestCommentBadPositionsResetAndWarn checks that an unparseable position or
// baseline logs a warning and resets both comment positions to the round start.
func TestCommentBadPositionsResetAndWarn(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		since  string
		base   string
		badKey string
	}{
		{
			name:   "bad since",
			since:  "not-a-time",
			base:   commentStart.Format(time.RFC3339),
			badKey: commentsSinceKey,
		},
		{
			name:   "bad baseline",
			since:  commentStart.Add(10 * time.Minute).Format(time.RFC3339),
			base:   "not-a-time",
			badKey: commentsBaselineKey,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCommentFixture(t)
			f.addIssue(1)
			f.clock.Advance(30 * time.Minute)
			f.addComment(1, "old")
			f.clock.Advance(30 * time.Minute)
			resetAt := f.clock.Now()
			f.server.EditComment(f.project, 1, 1, "old edited")
			snapshotWrite(t, f.m, f.id, func(w *snapshotWriter) error {
				if err := w.SetPosition(commentsSinceKey, tc.since); err != nil {
					return err
				}
				if err := w.SetPosition(commentsCursorKey, `{"since":"2026-06-01T09:00:00Z","page":2}`); err != nil {
					return err
				}
				return w.SetPosition(commentsBaselineKey, tc.base)
			})

			ctx, logs := registerCapturedContext()
			if err := f.runWithContext(ctx); err != nil {
				t.Fatalf("run comments part: %v", err)
			}
			if changes := f.changes(); len(changes) != 0 {
				t.Fatalf("changes after reset = %d, want 0", len(changes))
			}
			if rows := f.rows(); len(rows) != 0 {
				t.Fatalf("external_issue_comments after reset = %+v, want empty", rows)
			}
			if got, want := f.position(commentsSinceKey), resetAt.Format(time.RFC3339); got != want {
				t.Errorf("stored since = %q, want %q", got, want)
			}
			if got, want := f.position(commentsBaselineKey), resetAt.Format(time.RFC3339); got != want {
				t.Errorf("stored baseline = %q, want %q", got, want)
			}
			f.requireNoCursor()
			warns := commentWarnings(t, logs.String())
			if len(warns) != 1 {
				t.Fatalf("warnings = %d, want 1; log=%s", len(warns), logs.String())
			}
			if warns[0]["project"] != f.project || warns[0]["key"] != tc.badKey {
				t.Errorf("warning fields = project %v key %v, want %q %q", warns[0]["project"], warns[0]["key"], f.project, tc.badKey)
			}

			f.clock.Advance(time.Minute)
			f.addComment(1, "new")
			f.mustRun()
			changes := f.changes()
			if len(changes) != 1 {
				t.Fatalf("changes after reset round = %d, want 1", len(changes))
			}
			if data := decodeCommentData(t, changes[0]); data.CommentID != 2 || data.Body != "new" {
				t.Errorf("change data = %+v, want new comment 2", data)
			}
			wantRows := []issueCommentRow{
				{ProjectID: f.id, CommentID: 2, Issue: 1, CreatedAt: timeText(resetAt.Add(time.Minute)), Seq: 1},
			}
			if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
				t.Errorf("external_issue_comments after new comment = %+v, want %+v", got, wantRows)
			}
			if got, want := f.position(commentsBaselineKey), resetAt.Format(time.RFC3339); got != want {
				t.Errorf("stored baseline after new comment = %q, want %q", got, want)
			}
		})
	}
}

// TestCommentBaselineFiltersBeforeAndAllowsAfter checks that comments created
// before the baseline are ignored while comments at or after it are emitted.
func TestCommentBaselineFiltersBeforeAndAllowsAfter(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	baseline := commentStart.Add(10 * time.Minute)
	snapshotWrite(t, f.m, f.id, func(w *snapshotWriter) error {
		if err := w.SetPosition(commentsSinceKey, commentStart.Add(5*time.Minute).Format(time.RFC3339)); err != nil {
			return err
		}
		return w.SetPosition(commentsBaselineKey, baseline.Format(time.RFC3339))
	})

	f.clock.Advance(9 * time.Minute)
	f.addComment(1, "before")
	f.clock.Advance(time.Minute)
	f.addComment(1, "exact")
	f.clock.Advance(time.Minute)
	f.addComment(1, "after")
	f.clock.Advance(time.Minute)
	f.mustRun()

	changes := f.changes()
	if len(changes) != 2 {
		t.Fatalf("changes = %d, want 2", len(changes))
	}
	if data := decodeCommentData(t, changes[0]); data.CommentID != 2 || data.Body != "exact" {
		t.Errorf("first change data = %+v, want exact comment 2", data)
	}
	if data := decodeCommentData(t, changes[1]); data.CommentID != 3 || data.Body != "after" {
		t.Errorf("second change data = %+v, want after comment 3", data)
	}
	wantRows := []issueCommentRow{
		{ProjectID: f.id, CommentID: 2, Issue: 1, CreatedAt: timeText(baseline), Seq: 1},
		{ProjectID: f.id, CommentID: 3, Issue: 1, CreatedAt: timeText(baseline.Add(time.Minute)), Seq: 2},
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments = %+v, want %+v", got, wantRows)
	}
	if got, want := f.position(commentsBaselineKey), baseline.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}
	if got, want := f.position(commentsSinceKey), commentStart.Add(7*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
}

// TestCommentRepositoryIdentityAndCase checks that issue comments from another
// repository are ignored and repository names match case-insensitively.
func TestCommentRepositoryIdentityAndCase(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(time.Minute)
	at := f.clock.Now()
	body := commentListJSON(
		commentPayloadJSON(1, 1, "other repo", at, at,
			"https://api.github.com/repos/other/repo/issues/1",
			"https://github.com/other/repo/issues/1#issuecomment-1"),
		commentPayloadJSON(2, 2, "ours", at, at,
			"https://api.github.com/repos/EXAMPLE/APP/issues/2",
			"https://github.com/EXAMPLE/APP/issues/2#issuecomment-2"),
	)
	f.useTransport(issueRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != commentPath {
			return issueJSONResponse(req, http.StatusNotFound, `{"message":"Not Found"}`), nil
		}
		return issueJSONResponse(req, http.StatusOK, body), nil
	}))
	f.mustRun()

	changes := f.changes()
	if len(changes) != 1 {
		t.Fatalf("changes = %d, want 1", len(changes))
	}
	want := IssueCommentData{
		Issue: 2, CommentID: 2, Author: "commenter", Body: "ours",
		URL: "https://github.com/EXAMPLE/APP/issues/2#issuecomment-2",
	}
	if data := decodeCommentData(t, changes[0]); data != want {
		t.Errorf("change data = %+v, want %+v", data, want)
	}
	wantRows := []issueCommentRow{
		{ProjectID: f.id, CommentID: 2, Issue: 2, CreatedAt: timeText(at), Seq: 1},
	}
	if got := f.rows(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("external_issue_comments = %+v, want %+v", got, wantRows)
	}
}

// TestCommentMalformedURLsFailWithoutWrites checks that malformed issue_url or
// html_url values fail the comments part and leave the database unchanged.
func TestCommentMalformedURLsFailWithoutWrites(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		issueURL string
		htmlURL  string
	}{
		{
			name:     "issue url without issue path",
			issueURL: "https://api.github.com/repos/example/app/no-issue",
			htmlURL:  commentDefaultHTMLURL(commentProject, 2, 2),
		},
		{
			name:     "issue url without issue number",
			issueURL: "https://api.github.com/repos/example/app/issues/0",
			htmlURL:  commentDefaultHTMLURL(commentProject, 2, 2),
		},
		{
			name:     "html url without issue or pull path",
			issueURL: commentDefaultIssueURL(commentProject, 2),
			htmlURL:  "https://github.com/example/app/other/2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCommentFixture(t)
			f.addIssue(1)
			f.addIssue(2)
			f.clock.Advance(time.Minute)
			at := f.clock.Now()
			body := commentListJSON(
				commentPayloadJSON(1, 1, "good", at, at,
					commentDefaultIssueURL(commentProject, 1),
					commentDefaultHTMLURL(commentProject, 1, 1)),
				commentPayloadJSON(2, 2, "bad", at, at,
					tc.issueURL, tc.htmlURL),
			)
			f.useTransport(issueRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path != commentPath {
					return issueJSONResponse(req, http.StatusNotFound, `{"message":"Not Found"}`), nil
				}
				return issueJSONResponse(req, http.StatusOK, body), nil
			}))
			before := dbtest.Dump(t, f.m.db)
			err := f.run()
			if err == nil {
				t.Fatal("run comments part succeeded, want error")
			}
			if !strings.HasPrefix(err.Error(), "cannot read comments: ") {
				t.Errorf("error = %q, want cannot read comments prefix", err.Error())
			}
			if after := dbtest.Dump(t, f.m.db); after != before {
				t.Errorf("failed read changed the database\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// TestCommentQuietRepoPositionAdvances checks that a complete round advances
// the position even when the repository has no comments.
func TestCommentQuietRepoPositionAdvances(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(10 * time.Minute)
	f.mustRun()
	if changes := f.changes(); len(changes) != 0 {
		t.Fatalf("first round changes = %d, want 0", len(changes))
	}
	if rows := f.rows(); len(rows) != 0 {
		t.Fatalf("external_issue_comments = %+v, want empty", rows)
	}
	if got, want := f.position(commentsSinceKey), commentStart.Add(5*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("stored since after first round = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}

	f.clock.Advance(10 * time.Minute)
	f.mustRun()
	if got, want := f.position(commentsSinceKey), commentStart.Add(15*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("stored since after second round = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline after second round = %q, want %q", got, want)
	}
}

// TestCommentPageLimitResumesNextRound checks that ten pages stop a round,
// advance the position from the latest processed update and continue later
// without duplicating comments.
func TestCommentPageLimitResumesNextRound(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	const total = 1200
	for i := 1; i <= total; i++ {
		f.clock.Advance(time.Second)
		f.addComment(1, "c"+strconv.Itoa(i))
	}

	f.mustRun()
	if got := len(f.server.Requests()); got != commentMaxPages {
		t.Fatalf("first round requests = %d, want %d", got, commentMaxPages)
	}
	first := readChanges(t, f.m, 0, total+10)
	if len(first) != 991 {
		t.Fatalf("first round changes = %d, want 991", len(first))
	}
	if got, want := f.position(commentsSinceKey), commentStart.Add(991*time.Second-5*time.Minute).Format(time.RFC3339); got != want {
		t.Errorf("stored since after first round = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}
	f.requireCursor(commentStart.Add(991*time.Second), 1)

	f.mustRun()
	reqs := f.server.Requests()
	if got := len(reqs); got != commentMaxPages+3 {
		t.Fatalf("total requests after second round = %d, want %d", got, commentMaxPages+3)
	}
	resume := requestQuery(t, reqs[commentMaxPages])
	wantResumeSince := commentStart.Add(991 * time.Second).Format(time.RFC3339)
	if resume.Get("since") != wantResumeSince || resume.Get("page") != "" {
		t.Errorf("resume request query = %q, want since %s without page", reqs[commentMaxPages].Query, wantResumeSince)
	}
	changes := readChanges(t, f.m, 0, total+10)
	if len(changes) != total {
		t.Fatalf("changes after second round = %d, want %d", len(changes), total)
	}
	seen := make(map[int64]bool, total)
	for i, change := range changes {
		data := decodeCommentData(t, change)
		if data.CommentID != int64(i+1) {
			t.Errorf("change %d comment id = %d, want %d", i, data.CommentID, i+1)
		}
		if seen[data.CommentID] {
			t.Errorf("duplicate change for comment %d", data.CommentID)
		}
		seen[data.CommentID] = true
	}
	if got, want := f.position(commentsSinceKey), commentStart.Add(900*time.Second).Format(time.RFC3339); got != want {
		t.Errorf("stored since after second round = %q, want %q", got, want)
	}
	if rows := f.rows(); len(rows) != total {
		t.Errorf("external_issue_comments rows = %d, want %d", len(rows), total)
	}
	f.requireNoCursor()

	f.mustRun()
	if got := len(readChanges(t, f.m, 0, total+10)); got != total {
		t.Errorf("changes after third round = %d, want %d", got, total)
	}
	f.requireNoCursor()
}

type commentClockAdvanceTransport struct {
	base  http.RoundTripper
	mu    sync.Mutex
	calls int
	after func(call int)
}

func (t *commentClockAdvanceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	t.calls++
	call := t.calls
	t.mu.Unlock()
	if t.after != nil {
		t.after(call)
	}
	return resp, nil
}

// TestCommentPartialRoundPositionDoesNotRetreat checks that a round stopped by
// the time limit never moves the position earlier than the previous one and
// that the next round reads the rest without losing or duplicating comments.
func TestCommentPartialRoundPositionDoesNotRetreat(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(150 * time.Second)
	const total = 150
	for i := 1; i <= total; i++ {
		f.clock.Advance(time.Second)
		f.addComment(1, "c"+strconv.Itoa(i))
	}
	f.useTransport(&commentClockAdvanceTransport{
		after: func(call int) {
			if call == 1 {
				f.clock.Advance(time.Minute)
			}
		},
	}, func(cfg *github.CoreConfig) {
		cfg.Clock = commentNoTimeoutClock{now: f.clock.Now}
		cfg.After = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	})
	f.mustRun()
	if got := len(f.server.Requests()); got != 1 {
		t.Fatalf("first round requests = %d, want 1", got)
	}
	if got := f.changes(); len(got) != 100 {
		t.Fatalf("first round changes = %d, want 100", len(got))
	}
	if got, want := f.position(commentsSinceKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored since after partial round = %q, want previous position %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline after partial round = %q, want %q", got, want)
	}
	f.requireCursor(commentStart.Add(250*time.Second), 1)

	f.useTransport(http.DefaultTransport)
	f.clock.Advance(10 * time.Minute)
	secondStart := f.clock.Now()
	f.mustRun()
	if got := len(f.server.Requests()); got != 2 {
		t.Fatalf("total requests after second round = %d, want 2", got)
	}
	f.requireNoCursor()
	changes := f.changes()
	if len(changes) != total {
		t.Fatalf("changes after second round = %d, want %d", len(changes), total)
	}
	for i, change := range changes {
		if data := decodeCommentData(t, change); data.CommentID != int64(i+1) {
			t.Errorf("change %d comment id = %d, want %d", i, data.CommentID, i+1)
		}
	}
	if got, want := f.position(commentsSinceKey), secondStart.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since after complete round = %q, want %q", got, want)
	}
	if got := f.rows(); len(got) != total {
		t.Errorf("external_issue_comments rows = %d, want %d", len(got), total)
	}
}

// TestCommentTimeLimitStopsRequests checks that reaching sixty seconds stops
// further list requests while the next round continues from the saved position.
func TestCommentTimeLimitStopsRequests(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(10 * time.Minute)
	const total = 150
	for i := 1; i <= total; i++ {
		f.clock.Advance(time.Second)
		f.addComment(1, "c"+strconv.Itoa(i))
	}

	f.useTransport(&commentClockAdvanceTransport{
		after: func(call int) {
			if call == 1 {
				f.clock.Advance(time.Minute)
			}
		},
	}, func(cfg *github.CoreConfig) {
		cfg.Clock = commentNoTimeoutClock{now: f.clock.Now}
		cfg.After = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	})
	f.mustRun()
	if got := len(f.server.Requests()); got != 1 {
		t.Fatalf("first round requests = %d, want 1", got)
	}
	if changes := f.changes(); len(changes) != 100 {
		t.Fatalf("first round changes = %d, want 100", len(changes))
	}
	if got, want := f.position(commentsSinceKey), commentStart.Add(400*time.Second).Format(time.RFC3339); got != want {
		t.Errorf("stored since after first round = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}
	f.requireCursor(commentStart.Add(700*time.Second), 1)

	f.useTransport(http.DefaultTransport)
	f.mustRun()
	if got := len(f.server.Requests()); got != 2 {
		t.Fatalf("total requests after second round = %d, want 2", got)
	}
	f.requireNoCursor()
	changes := f.changes()
	if len(changes) != total {
		t.Fatalf("changes after second round = %d, want %d", len(changes), total)
	}
	for i, change := range changes {
		data := decodeCommentData(t, change)
		if data.CommentID != int64(i+1) {
			t.Errorf("change %d comment id = %d, want %d", i, data.CommentID, i+1)
		}
	}
	if got, want := f.position(commentsSinceKey), commentStart.Add(510*time.Second).Format(time.RFC3339); got != want {
		t.Errorf("stored since after second round = %q, want %q", got, want)
	}
	if rows := f.rows(); len(rows) != total {
		t.Errorf("external_issue_comments rows = %d, want %d", len(rows), total)
	}
}

func addSameTimeComments(t *testing.T, f *commentFixture, count int, at time.Time) {
	t.Helper()
	comments := make([]fakegithub.IssueComment, count)
	for i := range comments {
		comments[i] = fakegithub.IssueComment{
			ID:        int64(i + 1),
			Body:      "c" + strconv.Itoa(i+1),
			CreatedAt: at,
		}
	}
	f.server.CreateIssue(f.project, fakegithub.IssueDetail{
		Issue:    fakegithub.Issue{Title: "issue", CreatedAt: commentStart, UpdatedAt: at},
		Comments: comments,
	})
}

func commentBlock(startID int64, count int, at time.Time) []fakegithub.IssueComment {
	comments := make([]fakegithub.IssueComment, count)
	for i := range comments {
		id := startID + int64(i)
		comments[i] = fakegithub.IssueComment{
			ID:        id,
			Body:      "c" + strconv.FormatInt(id, 10),
			CreatedAt: at,
		}
	}
	return comments
}

func addCommentBlocks(t *testing.T, f *commentFixture, updated time.Time, blocks ...[]fakegithub.IssueComment) {
	t.Helper()
	comments := make([]fakegithub.IssueComment, 0)
	for _, block := range blocks {
		comments = append(comments, block...)
	}
	f.server.CreateIssue(f.project, fakegithub.IssueDetail{
		Issue:    fakegithub.Issue{Title: "issue", CreatedAt: commentStart, UpdatedAt: updated},
		Comments: comments,
	})
}

func requireCommentIDs(t *testing.T, changes []Change, want int) {
	t.Helper()
	if len(changes) != want {
		t.Fatalf("changes = %d, want %d", len(changes), want)
	}
	for i, change := range changes {
		if data := decodeCommentData(t, change); data.CommentID != int64(i+1) {
			t.Errorf("change %d comment id = %d, want %d", i, data.CommentID, i+1)
		}
	}
}

// TestCommentSameUpdatedTimePagesCompleteWithinBudget checks that a full page
// whose comments all share one update time follows pagination instead of
// reading page 1 again, so all ten pages are read within the page budget.
func TestCommentSameUpdatedTimePagesCompleteWithinBudget(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	at := commentStart.Add(time.Minute)
	const total = 1000
	addSameTimeComments(t, f, total, at)
	f.clock.Advance(10 * time.Minute)
	roundStart := f.clock.Now()
	f.mustRun()

	changes := f.changes()
	if len(changes) != total {
		t.Fatalf("changes = %d, want %d", len(changes), total)
	}
	for i, change := range changes {
		if data := decodeCommentData(t, change); data.CommentID != int64(i+1) {
			t.Errorf("change %d comment id = %d, want %d", i, data.CommentID, i+1)
		}
	}
	reqs := f.server.Requests()
	if len(reqs) != commentMaxPages {
		t.Fatalf("requests = %d, want %d", len(reqs), commentMaxPages)
	}
	for i, req := range reqs {
		q := requestQuery(t, req)
		wantPage := ""
		if i > 0 {
			wantPage = strconv.Itoa(i + 1)
		}
		if q.Get("page") != wantPage {
			t.Errorf("request %d page = %q, want %q", i, q.Get("page"), wantPage)
		}
	}
	f.requireNoCursor()
	if got, want := f.position(commentsSinceKey), roundStart.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since after complete round = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline after complete round = %q, want %q", got, want)
	}
}

// TestCommentSameUpdatedTimeBudgetInterruptionContinuesNextRound checks that
// a time-limited round saves the start from the latest update and the next
// round reads the remaining pages of the same update time without skipping.
func TestCommentSameUpdatedTimeBudgetInterruptionContinuesNextRound(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	at := commentStart.Add(10 * time.Minute)
	const total = 1000
	addSameTimeComments(t, f, total, at)
	f.useTransport(&commentClockAdvanceTransport{
		after: func(call int) {
			if call == 1 {
				f.clock.Advance(time.Minute)
			}
		},
	}, func(cfg *github.CoreConfig) {
		cfg.Clock = commentNoTimeoutClock{now: f.clock.Now}
		cfg.After = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	})
	f.mustRun()
	if got := len(f.server.Requests()); got != 1 {
		t.Fatalf("first round requests = %d, want 1", got)
	}
	if got := len(f.changes()); got != 100 {
		t.Fatalf("first round changes = %d, want 100", got)
	}
	if got, want := f.position(commentsSinceKey), at.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since after interrupted round = %q, want %q", got, want)
	}
	f.requireCursor(at, 2)

	f.useTransport(http.DefaultTransport)
	f.mustRun()
	reqs := f.server.Requests()
	if got := len(reqs); got != commentMaxPages {
		t.Fatalf("total requests after second round = %d, want %d", got, commentMaxPages)
	}
	resume := requestQuery(t, reqs[1])
	if resume.Get("since") != at.Format(time.RFC3339) || resume.Get("page") != "2" {
		t.Errorf("resume request query = %q, want since %s page 2", reqs[1].Query, at.Format(time.RFC3339))
	}
	f.requireNoCursor()
	changes := f.changes()
	if len(changes) != total {
		t.Fatalf("changes after second round = %d, want %d", len(changes), total)
	}
	for i, change := range changes {
		if data := decodeCommentData(t, change); data.CommentID != int64(i+1) {
			t.Errorf("change %d comment id = %d, want %d", i, data.CommentID, i+1)
		}
	}
	if got := f.rows(); len(got) != total {
		t.Errorf("external_issue_comments rows = %d, want %d", len(got), total)
	}
}

type commentStepClock struct {
	base  *testclock.Clock
	calls int
}

func (c *commentStepClock) Now() time.Time {
	c.calls++
	if c.calls == 1 {
		return c.base.Now()
	}
	return c.base.Now().Add(time.Minute)
}

func (c *commentStepClock) After(d time.Duration) <-chan time.Time {
	return c.base.After(d)
}

// TestCommentIncompleteRoundWithoutLatestKeepsPosition checks that an
// incomplete round with no items leaves both comment positions unchanged.
func TestCommentIncompleteRoundWithoutLatestKeepsPosition(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(8 * time.Minute)
	f.addComment(1, "pending")
	// since is below roundStart-overlap, so a complete round would advance it.
	since := commentStart.Add(time.Minute)
	baseline := commentStart.Add(time.Minute)
	snapshotWrite(t, f.m, f.id, func(w *snapshotWriter) error {
		if err := w.SetPosition(commentsSinceKey, since.Format(time.RFC3339)); err != nil {
			return err
		}
		return w.SetPosition(commentsBaselineKey, baseline.Format(time.RFC3339))
	})
	f.m.clock = &commentStepClock{base: f.clock}
	f.mustRun()

	if reqs := f.server.Requests(); len(reqs) != 0 {
		t.Errorf("requests = %d, want 0", len(reqs))
	}
	if changes := f.changes(); len(changes) != 0 {
		t.Errorf("changes = %d, want 0", len(changes))
	}
	if rows := f.rows(); len(rows) != 0 {
		t.Errorf("external_issue_comments = %+v, want empty", rows)
	}
	if got, want := f.position(commentsSinceKey), since.Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want unchanged %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), baseline.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want unchanged %q", got, want)
	}
}

// TestCommentSameUpdatedTimeCrossesRoundsToCompletion checks that more than
// one thousand comments sharing one update time resume from the saved cursor
// page across rounds, finish without duplicates and clear the cursor.
func TestCommentSameUpdatedTimeCrossesRoundsToCompletion(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	at := commentStart.Add(10 * time.Minute)
	const total = 1200
	addSameTimeComments(t, f, total, at)

	f.mustRun()
	if got := len(f.server.Requests()); got != commentMaxPages {
		t.Fatalf("first round requests = %d, want %d", got, commentMaxPages)
	}
	if got := len(f.changes()); got != 1000 {
		t.Fatalf("first round changes = %d, want 1000", got)
	}
	if got, want := f.position(commentsSinceKey), at.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since after incomplete round = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline after incomplete round = %q, want %q", got, want)
	}
	f.requireCursor(at, commentMaxPages+1)

	f.clock.Advance(20 * time.Minute)
	secondStart := f.clock.Now()
	f.mustRun()
	reqs := f.server.Requests()
	if got := len(reqs); got != commentMaxPages+2 {
		t.Fatalf("total requests after second round = %d, want %d", got, commentMaxPages+2)
	}
	for i, wantPage := range []string{"11", "12"} {
		q := requestQuery(t, reqs[commentMaxPages+i])
		if q.Get("since") != at.Format(time.RFC3339) || q.Get("page") != wantPage {
			t.Errorf("resume request %d query = %q, want since %s page %s", i, reqs[commentMaxPages+i].Query, at.Format(time.RFC3339), wantPage)
		}
	}
	changes := readChanges(t, f.m, 0, total+10)
	if len(changes) != total {
		t.Fatalf("changes after completion = %d, want %d", len(changes), total)
	}
	for i, change := range changes {
		if data := decodeCommentData(t, change); data.CommentID != int64(i+1) {
			t.Errorf("change %d comment id = %d, want %d", i, data.CommentID, i+1)
		}
	}
	if got, want := f.position(commentsSinceKey), secondStart.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since after complete round = %q, want %q", got, want)
	}
	f.requireNoCursor()
	if got := f.rows(); len(got) != total {
		t.Errorf("external_issue_comments rows = %d, want %d", len(got), total)
	}
}

// TestCommentSameUpdatedTimeThenLaterComments checks that a cursor saved after
// a tied update-time block resumes at that block's next page and reads later
// comments after it completes.
func TestCommentSameUpdatedTimeThenLaterComments(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	t1 := commentStart.Add(10 * time.Minute)
	t2 := commentStart.Add(11 * time.Minute)
	const first, later = 1000, 50
	comments := make([]fakegithub.IssueComment, 0, first+later)
	for i := 0; i < first; i++ {
		comments = append(comments, fakegithub.IssueComment{
			ID:        int64(i + 1),
			Body:      "c" + strconv.Itoa(i+1),
			CreatedAt: t1,
		})
	}
	for i := 0; i < later; i++ {
		comments = append(comments, fakegithub.IssueComment{
			ID:        int64(first + i + 1),
			Body:      "later" + strconv.Itoa(i+1),
			CreatedAt: t2,
		})
	}
	f.server.CreateIssue(f.project, fakegithub.IssueDetail{
		Issue:    fakegithub.Issue{Title: "issue", CreatedAt: commentStart, UpdatedAt: t2},
		Comments: comments,
	})

	f.mustRun()
	if got := len(f.server.Requests()); got != commentMaxPages {
		t.Fatalf("first round requests = %d, want %d", got, commentMaxPages)
	}
	if got := len(f.changes()); got != first {
		t.Fatalf("first round changes = %d, want %d", got, first)
	}
	f.requireCursor(t1, commentMaxPages+1)

	f.clock.Advance(10 * time.Minute)
	f.mustRun()
	reqs := f.server.Requests()
	if got := len(reqs); got != commentMaxPages+1 {
		t.Fatalf("total requests after second round = %d, want %d", got, commentMaxPages+1)
	}
	q := requestQuery(t, reqs[commentMaxPages])
	if q.Get("since") != t1.Format(time.RFC3339) || q.Get("page") != "11" {
		t.Errorf("resume request query = %q, want since %s page 11", reqs[commentMaxPages].Query, t1.Format(time.RFC3339))
	}
	changes := readChanges(t, f.m, 0, first+later+10)
	if len(changes) != first+later {
		t.Fatalf("changes after completion = %d, want %d", len(changes), first+later)
	}
	for i, change := range changes {
		if data := decodeCommentData(t, change); data.CommentID != int64(i+1) {
			t.Errorf("change %d comment id = %d, want %d", i, data.CommentID, i+1)
		}
	}
	late := changes[first]
	if data := decodeCommentData(t, late); data.CommentID != first+1 || data.Body != "later1" {
		t.Errorf("first later change = %+v, want later1 comment %d", data, first+1)
	}
	f.requireNoCursor()
}

// TestCommentMixedFullPageInterruptedResumes checks that a full page with
// mixed update times stops the round on the time budget, saves the next base
// page one cursor, and resumes from that time without losing comments.
func TestCommentMixedFullPageInterruptedResumes(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(150 * time.Second)
	const total = 120
	for i := 1; i <= total; i++ {
		f.clock.Advance(time.Second)
		f.addComment(1, "c"+strconv.Itoa(i))
	}
	f.useTransport(&commentClockAdvanceTransport{
		after: func(call int) {
			if call == 1 {
				f.clock.Advance(time.Minute)
			}
		},
	}, func(cfg *github.CoreConfig) {
		cfg.Clock = commentNoTimeoutClock{now: f.clock.Now}
		cfg.After = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	})
	f.mustRun()
	if got := len(f.server.Requests()); got != 1 {
		t.Fatalf("first round requests = %d, want 1", got)
	}
	if got := len(f.changes()); got != 100 {
		t.Fatalf("first round changes = %d, want 100", got)
	}
	latest := commentStart.Add(250 * time.Second)
	f.requireCursor(latest, 1)
	if got, want := f.position(commentsSinceKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored since after interrupted round = %q, want previous position %q", got, want)
	}

	f.useTransport(http.DefaultTransport)
	f.clock.Advance(10 * time.Minute)
	secondStart := f.clock.Now()
	f.mustRun()
	reqs := f.server.Requests()
	if got := len(reqs); got != 2 {
		t.Fatalf("total requests after second round = %d, want 2", got)
	}
	q := requestQuery(t, reqs[1])
	if q.Get("since") != latest.Format(time.RFC3339) || q.Get("page") != "" {
		t.Errorf("resume request query = %q, want since %s without page", reqs[1].Query, latest.Format(time.RFC3339))
	}
	changes := readChanges(t, f.m, 0, total+10)
	if len(changes) != total {
		t.Fatalf("changes after completion = %d, want %d", len(changes), total)
	}
	for i, change := range changes {
		if data := decodeCommentData(t, change); data.CommentID != int64(i+1) {
			t.Errorf("change %d comment id = %d, want %d", i, data.CommentID, i+1)
		}
	}
	if got, want := f.position(commentsSinceKey), secondStart.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since after complete round = %q, want %q", got, want)
	}
	f.requireNoCursor()
}

// TestCommentCorruptCursorFallsBack checks that an unparseable or invalid
// cursor logs a warning naming the project and key, is deleted, and the round
// reads from comments.since as if no cursor were stored.
func TestCommentCorruptCursorFallsBack(t *testing.T) {
	t.Parallel()

	otherSince := commentStart.Add(30 * time.Second).Format(time.RFC3339)
	cases := []struct {
		name   string
		cursor string
	}{
		{name: "invalid json", cursor: "not-json"},
		{name: "zero page", cursor: `{"since":"` + otherSince + `","page":0}`},
		{name: "negative page", cursor: `{"since":"` + otherSince + `","page":-1}`},
		{name: "invalid since", cursor: `{"since":"not-a-time","page":2}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCommentFixture(t)
			f.addIssue(1)
			f.clock.Advance(time.Minute)
			at := f.clock.Now()
			f.addComment(1, "new")
			snapshotWrite(t, f.m, f.id, func(w *snapshotWriter) error {
				if err := w.SetPosition(commentsSinceKey, commentStart.Format(time.RFC3339)); err != nil {
					return err
				}
				if err := w.SetPosition(commentsBaselineKey, commentStart.Format(time.RFC3339)); err != nil {
					return err
				}
				return w.SetPosition(commentsCursorKey, tc.cursor)
			})

			ctx, logs := registerCapturedContext()
			if err := f.runWithContext(ctx); err != nil {
				t.Fatalf("run comments part: %v", err)
			}
			reqs := f.server.Requests()
			if len(reqs) != 1 {
				t.Fatalf("requests = %d, want 1", len(reqs))
			}
			q := requestQuery(t, reqs[0])
			if q.Get("since") != commentStart.Format(time.RFC3339) || q.Get("page") != "" {
				t.Errorf("request query = %q, want since %s without page", reqs[0].Query, commentStart.Format(time.RFC3339))
			}
			changes := f.changes()
			if len(changes) != 1 {
				t.Fatalf("changes = %d, want 1", len(changes))
			}
			data := decodeCommentData(t, changes[0])
			if data.CommentID != 1 || data.Body != "new" || !changes[0].At.Equal(at) {
				t.Errorf("change = %+v data %+v, want comment 1 new at %v", changes[0], data, at)
			}
			f.requireNoCursor()
			if got, want := f.position(commentsSinceKey), commentStart.Format(time.RFC3339); got != want {
				t.Errorf("stored since = %q, want unchanged %q", got, want)
			}
			if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
				t.Errorf("stored baseline = %q, want unchanged %q", got, want)
			}
			warns := commentWarnings(t, logs.String())
			if len(warns) != 1 {
				t.Fatalf("warnings = %d, want 1; log=%s", len(warns), logs.String())
			}
			if warns[0]["project"] != f.project || warns[0]["key"] != commentsCursorKey {
				t.Errorf("warning fields = project %v key %v, want %q %q", warns[0]["project"], warns[0]["key"], f.project, commentsCursorKey)
			}
		})
	}
}

// TestCommentTimeBudgetBoundary checks that a request just before sixty
// seconds still runs while a request at sixty seconds stops.
func TestCommentTimeBudgetBoundary(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	f.addIssue(1)
	f.clock.Advance(10 * time.Minute)
	const total = 350
	for i := 1; i <= total; i++ {
		f.clock.Advance(time.Second)
		f.addComment(1, "c"+strconv.Itoa(i))
	}
	f.useTransport(&commentClockAdvanceTransport{
		after: func(call int) {
			switch call {
			case 1:
				f.clock.Advance(59 * time.Second)
			case 2:
				f.clock.Advance(time.Second)
			}
		},
	}, func(cfg *github.CoreConfig) {
		cfg.Clock = commentNoTimeoutClock{now: f.clock.Now}
		cfg.After = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	})
	f.mustRun()
	if got := len(f.server.Requests()); got != 2 {
		t.Fatalf("first round requests = %d, want 2", got)
	}
	if got := len(f.changes()); got != 199 {
		t.Fatalf("first round changes = %d, want 199", got)
	}
	f.requireCursor(commentStart.Add(799*time.Second), 1)

	f.useTransport(http.DefaultTransport)
	f.mustRun()
	if got := len(f.server.Requests()); got != 4 {
		t.Fatalf("total requests = %d, want 4", got)
	}
	requireCommentIDs(t, readChanges(t, f.m, 0, total+10), total)
	if got := f.rows(); len(got) != total {
		t.Errorf("external_issue_comments rows = %d, want %d", len(got), total)
	}
	f.requireNoCursor()
}

// TestCommentUniformLaterBlockAcrossRounds checks that a uniform block with a
// later update time restarts from page one of the new base and continues on
// the next round without losing comments.
func TestCommentUniformLaterBlockAcrossRounds(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	t1 := commentStart.Add(10 * time.Minute)
	t2 := commentStart.Add(11 * time.Minute)
	addCommentBlocks(t, f, t2, commentBlock(1, 100, t1), commentBlock(101, 1050, t2))

	f.mustRun()
	if got := len(f.server.Requests()); got != commentMaxPages {
		t.Fatalf("first round requests = %d, want %d", got, commentMaxPages)
	}
	requireCommentIDs(t, f.changes(), 900)
	if got, want := f.position(commentsSinceKey), t2.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since after first round = %q, want %q", got, want)
	}
	f.requireCursor(t2, 9)

	f.mustRun()
	reqs := f.server.Requests()
	if got := len(reqs); got != commentMaxPages+3 {
		t.Fatalf("total requests = %d, want %d", got, commentMaxPages+3)
	}
	resume := requestQuery(t, reqs[commentMaxPages])
	if resume.Get("since") != t2.Format(time.RFC3339) || resume.Get("page") != "9" {
		t.Errorf("resume request query = %q, want since %s page 9", reqs[commentMaxPages].Query, t2.Format(time.RFC3339))
	}
	const total = 1150
	requireCommentIDs(t, readChanges(t, f.m, 0, total+10), total)
	if got := f.rows(); len(got) != total {
		t.Errorf("external_issue_comments rows = %d, want %d", len(got), total)
	}
	f.requireNoCursor()
}

// TestCommentTimeLimitAfterUniformBaseAdvance checks that a timeout after page
// two saves page one of the new base instead of a shifted old-base page.
func TestCommentTimeLimitAfterUniformBaseAdvance(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	t1 := commentStart.Add(10 * time.Minute)
	t2 := commentStart.Add(11 * time.Minute)
	addCommentBlocks(t, f, t2, commentBlock(1, 100, t1), commentBlock(101, 150, t2))
	f.useTransport(&commentClockAdvanceTransport{
		after: func(call int) {
			if call == 2 {
				f.clock.Advance(time.Minute)
			}
		},
	}, func(cfg *github.CoreConfig) {
		cfg.Clock = commentNoTimeoutClock{now: f.clock.Now}
		cfg.After = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	})
	f.mustRun()
	if got := len(f.server.Requests()); got != 2 {
		t.Fatalf("first round requests = %d, want 2", got)
	}
	requireCommentIDs(t, f.changes(), 200)
	if got, want := f.position(commentsSinceKey), t2.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since after first round = %q, want %q", got, want)
	}
	f.requireCursor(t2, 1)

	f.useTransport(http.DefaultTransport)
	f.mustRun()
	reqs := f.server.Requests()
	if got := len(reqs); got != 4 {
		t.Fatalf("total requests = %d, want 4", got)
	}
	resume := requestQuery(t, reqs[2])
	if resume.Get("since") != t2.Format(time.RFC3339) || resume.Get("page") != "" {
		t.Errorf("resume request query = %q, want since %s without page", reqs[2].Query, t2.Format(time.RFC3339))
	}
	const total = 250
	requireCommentIDs(t, readChanges(t, f.m, 0, total+10), total)
	if got := f.rows(); len(got) != total {
		t.Errorf("external_issue_comments rows = %d, want %d", len(got), total)
	}
	f.requireNoCursor()
}

// TestCommentInnerLoopUniformBaseAdvanceSavesPageOne checks that a fresh round
// whose first page is a full uniform block at the current base and whose
// second page is a full uniform block at a later time resets to page one of
// the later time and saves that page when the time budget runs out.
func TestCommentInnerLoopUniformBaseAdvanceSavesPageOne(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	t0 := commentStart.Add(10 * time.Minute)
	t2 := commentStart.Add(11 * time.Minute)
	addCommentBlocks(t, f, t2, commentBlock(1, 100, t0), commentBlock(101, 100, t2))
	snapshotWrite(t, f.m, f.id, func(w *snapshotWriter) error {
		if err := w.SetPosition(commentsSinceKey, t0.Format(time.RFC3339)); err != nil {
			return err
		}
		return w.SetPosition(commentsBaselineKey, commentStart.Format(time.RFC3339))
	})
	f.useTransport(&commentClockAdvanceTransport{
		after: func(call int) {
			if call == 2 {
				f.clock.Advance(time.Minute)
			}
		},
	}, func(cfg *github.CoreConfig) {
		cfg.Clock = commentNoTimeoutClock{now: f.clock.Now}
		cfg.After = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	})
	f.mustRun()
	reqs := f.server.Requests()
	if len(reqs) != 2 {
		t.Fatalf("first round requests = %d, want 2", len(reqs))
	}
	second := requestQuery(t, reqs[1])
	if second.Get("since") != t0.Format(time.RFC3339) || second.Get("page") != "2" {
		t.Errorf("second request query = %q, want since %s page 2", reqs[1].Query, t0.Format(time.RFC3339))
	}
	requireCommentIDs(t, f.changes(), 200)
	if got := f.rows(); len(got) != 200 {
		t.Errorf("external_issue_comments rows = %d, want 200", len(got))
	}
	if got, want := f.position(commentsSinceKey), t0.Format(time.RFC3339); got != want {
		t.Errorf("stored since after first round = %q, want %q", got, want)
	}
	f.requireCursor(t2, 1)

	f.useTransport(http.DefaultTransport)
	f.mustRun()
	reqs = f.server.Requests()
	if len(reqs) != 3 {
		t.Fatalf("total requests = %d, want 3", len(reqs))
	}
	resume := requestQuery(t, reqs[2])
	if resume.Get("since") != t2.Format(time.RFC3339) || resume.Get("page") != "" {
		t.Errorf("resume request query = %q, want since %s page 1", reqs[2].Query, t2.Format(time.RFC3339))
	}
	f.requireNoCursor()
	requireCommentIDs(t, readChanges(t, f.m, 0, 210), 200)
	if got := f.rows(); len(got) != 200 {
		t.Errorf("external_issue_comments rows after second round = %d, want 200", len(got))
	}
}

// TestCommentResumePageUniformLaterBlockResetsBase checks that resuming from
// page two onto a uniform later block restarts at page one of the new base
// rather than saving a shifted cursor page.
func TestCommentResumePageUniformLaterBlockResetsBase(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	t0 := commentStart.Add(10 * time.Minute)
	t1 := commentStart.Add(11 * time.Minute)
	addCommentBlocks(t, f, t1, commentBlock(1, 100, t0), commentBlock(101, 250, t1))
	f.useTransport(&commentClockAdvanceTransport{
		after: func(call int) {
			if call == 1 {
				f.clock.Advance(time.Minute)
			}
		},
	}, func(cfg *github.CoreConfig) {
		cfg.Clock = commentNoTimeoutClock{now: f.clock.Now}
		cfg.After = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	})
	f.mustRun()
	requireCommentIDs(t, f.changes(), 100)
	f.requireCursor(t0, 2)

	f.useTransport(&commentClockAdvanceTransport{
		after: func(call int) {
			if call == 1 {
				f.clock.Advance(time.Minute)
			}
		},
	}, func(cfg *github.CoreConfig) {
		cfg.Clock = commentNoTimeoutClock{now: f.clock.Now}
		cfg.After = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	})
	f.mustRun()
	if got := len(f.server.Requests()); got != 2 {
		t.Fatalf("requests after second round = %d, want 2", got)
	}
	requireCommentIDs(t, f.changes(), 200)
	f.requireCursor(t1, 1)

	f.useTransport(http.DefaultTransport)
	f.mustRun()
	const total = 350
	requireCommentIDs(t, readChanges(t, f.m, 0, total+10), total)
	if got := f.rows(); len(got) != total {
		t.Errorf("external_issue_comments rows = %d, want %d", len(got), total)
	}
	f.requireNoCursor()
}

type commentLinkless304Transport struct {
	base  http.RoundTripper
	match func(*http.Request) bool

	mu          sync.Mutex
	etag        string
	notModified int
}

func (t *commentLinkless304Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if t.match != nil && t.match(req) {
		t.mu.Lock()
		etag := t.etag
		t.mu.Unlock()
		if etag != "" && req.Header.Get("If-None-Match") == etag {
			t.mu.Lock()
			t.notModified++
			t.mu.Unlock()
			return &http.Response{
				StatusCode: http.StatusNotModified,
				Status:     "304 Not Modified",
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(nil)),
				Request:    req,
			}, nil
		}
		resp, err := base.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		if etag := resp.Header.Get("ETag"); etag != "" {
			t.mu.Lock()
			if t.etag == "" {
				t.etag = etag
			}
			t.mu.Unlock()
		}
		resp.Header.Del("Link")
		return resp, nil
	}
	return base.RoundTrip(req)
}

func (t *commentLinkless304Transport) NotModified() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.notModified
}

// TestCommentResumePageUniformLaterBlock304NoLink checks that a cached 304
// response without Link on a resumed page still restarts from page one of the
// new base and keeps all comments.
func TestCommentResumePageUniformLaterBlock304NoLink(t *testing.T) {
	t.Parallel()

	f := newCommentFixture(t)
	t0 := commentStart.Add(10 * time.Minute)
	t1 := commentStart.Add(11 * time.Minute)
	addCommentBlocks(t, f, t1, commentBlock(1, 100, t0), commentBlock(101, 150, t1))
	f.useTransport(&commentClockAdvanceTransport{
		after: func(call int) {
			if call == 1 {
				f.clock.Advance(time.Minute)
			}
		},
	}, func(cfg *github.CoreConfig) {
		cfg.Clock = commentNoTimeoutClock{now: f.clock.Now}
		cfg.After = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	})
	f.mustRun()
	requireCommentIDs(t, f.changes(), 100)
	f.requireCursor(t0, 2)

	transport := &commentLinkless304Transport{
		base: http.DefaultTransport,
		match: func(req *http.Request) bool {
			q := req.URL.Query()
			return req.URL.Path == commentPath &&
				q.Get("since") == t0.Format(time.RFC3339) &&
				q.Get("page") == "2"
		},
	}
	f.useTransport(transport)
	prime := url.Values{
		"since":     {t0.Format(time.RFC3339)},
		"per_page":  {"100"},
		"sort":      {"updated"},
		"direction": {"asc"},
		"page":      {"2"},
	}
	page, err := readGitHubPage(f.t.Context(), f.m.gh, commentPath, prime)
	if err != nil {
		t.Fatalf("prime cached page: %v", err)
	}
	if !page.Modified {
		t.Fatal("primed page was not a fresh response")
	}

	f.mustRun()
	if got := transport.NotModified(); got != 1 {
		t.Fatalf("304 responses = %d, want 1", got)
	}
	reqs := f.server.Requests()
	if len(reqs) != 4 {
		t.Fatalf("requests = %d, want 4", len(reqs))
	}
	wantRequests := []struct {
		since string
		page  string
	}{
		{since: commentStart.Format(time.RFC3339), page: "1"},
		{since: t0.Format(time.RFC3339), page: "2"},
		{since: t1.Format(time.RFC3339), page: "1"},
		{since: t1.Format(time.RFC3339), page: "2"},
	}
	for i, want := range wantRequests {
		q := requestQuery(t, reqs[i])
		page := q.Get("page")
		if page == "" {
			page = "1"
		}
		if reqs[i].Path != commentPath || q.Get("since") != want.since || page != want.page {
			t.Errorf("request %d = path %s query %q, want path %s since %s page %s",
				i, reqs[i].Path, reqs[i].Query, commentPath, want.since, want.page)
		}
	}
	const total = 250
	requireCommentIDs(t, readChanges(t, f.m, 0, total+10), total)
	if got := f.rows(); len(got) != total {
		t.Errorf("external_issue_comments rows = %d, want %d", len(got), total)
	}
	f.requireNoCursor()
}

// TestCommentIncompleteWriteFailureRollsBackCursor checks that a failed write
// in an incomplete round writing new comment rows, changes, positions and a
// cursor rolls all of them back, and a retry commits the work once.
func TestCommentIncompleteWriteFailureRollsBackCursor(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	f := newCommentFixture(t, snapshotFaultModule(fault))
	f.addIssue(1)
	f.clock.Advance(10 * time.Minute)
	const total = 150
	for i := 1; i <= total; i++ {
		f.clock.Advance(time.Second)
		f.addComment(1, "c"+strconv.Itoa(i))
	}
	const existing = 95
	for i := 1; i <= existing; i++ {
		if err := f.m.db.Exec(
			`INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq) VALUES (?, ?, ?, ?, ?)`,
			f.id, int64(i), 1, timeText(commentStart), i,
		).Error; err != nil {
			t.Fatalf("insert recorded comment %d: %v", i, err)
		}
	}
	snapshotWrite(t, f.m, f.id, func(w *snapshotWriter) error {
		return w.SetPosition(commentsSinceKey, commentStart.Format(time.RFC3339))
	})
	beforeRows := f.rows()
	f.useTransport(&commentClockAdvanceTransport{
		after: func(int) {
			f.clock.Advance(time.Minute)
		},
	}, func(cfg *github.CoreConfig) {
		cfg.Clock = commentNoTimeoutClock{now: f.clock.Now}
		cfg.After = func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	})
	dbtest.FailEachWrite(t, f.m.db, fault, func() error {
		err := f.run()
		if err == nil {
			return nil
		}
		if got := f.position(commentsCursorKey); got != "" {
			t.Errorf("failed incomplete round left cursor %q", got)
		}
		if got := f.rows(); !reflect.DeepEqual(got, beforeRows) {
			t.Errorf("failed incomplete round changed comment rows to %d, want %d unchanged", len(got), len(beforeRows))
		}
		if got := f.changes(); len(got) != 0 {
			t.Errorf("failed incomplete round left %d changes", len(got))
		}
		if got, want := f.position(commentsSinceKey), commentStart.Format(time.RFC3339); got != want {
			t.Errorf("failed incomplete round changed since to %q, want %q", got, want)
		}
		if got := f.position(commentsBaselineKey); got != "" {
			t.Errorf("failed incomplete round left baseline %q, want absent", got)
		}
		return err
	})

	latest := commentStart.Add(10*time.Minute + 100*time.Second)
	if got, want := f.position(commentsSinceKey), latest.Add(-commentOverlap).Format(time.RFC3339); got != want {
		t.Errorf("stored since = %q, want %q", got, want)
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline = %q, want %q", got, want)
	}
	f.requireCursor(latest, 1)
	changes := readChanges(t, f.m, 0, total+10)
	if len(changes) != 5 {
		t.Fatalf("changes after incomplete round = %d, want 5", len(changes))
	}
	for i, change := range changes {
		if data := decodeCommentData(t, change); data.CommentID != int64(existing+i+1) {
			t.Errorf("change %d comment id = %d, want %d", i, data.CommentID, existing+i+1)
		}
	}
	rows := f.rows()
	if len(rows) != listPageSize {
		t.Fatalf("external_issue_comments rows = %d, want %d", len(rows), listPageSize)
	}
	for i, row := range rows {
		if row.CommentID != int64(i+1) {
			t.Errorf("row %d comment id = %d, want %d", i, row.CommentID, i+1)
		}
	}

	f.useTransport(http.DefaultTransport)
	f.mustRun()
	changes = readChanges(t, f.m, 0, total+10)
	if len(changes) != total-existing {
		t.Fatalf("changes after retry = %d, want %d", len(changes), total-existing)
	}
	for i, change := range changes {
		if data := decodeCommentData(t, change); data.CommentID != int64(existing+i+1) {
			t.Errorf("retry change %d comment id = %d, want %d", i, data.CommentID, existing+i+1)
		}
	}
	rows = f.rows()
	if len(rows) != total {
		t.Fatalf("external_issue_comments rows after retry = %d, want %d", len(rows), total)
	}
	for i, row := range rows {
		if row.CommentID != int64(i+1) {
			t.Errorf("retry row %d comment id = %d, want %d", i, row.CommentID, i+1)
		}
	}
	if got, want := f.position(commentsBaselineKey), commentStart.Format(time.RFC3339); got != want {
		t.Errorf("stored baseline after retry = %q, want %q", got, want)
	}
	f.requireNoCursor()

	f.mustRun()
	if got := len(readChanges(t, f.m, 0, total+10)); got != total-existing {
		t.Errorf("changes after another round = %d, want %d", got, total-existing)
	}
	f.requireNoCursor()
}
