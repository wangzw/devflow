package fakegithub

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	fakeAPIBase = "https://api.github.com"
	fakeWebBase = "https://github.com"
)

type fakeErrorBody struct {
	Message string `json:"message"`
}

type issueResponse struct {
	Number        int                   `json:"number"`
	Title         string                `json:"title"`
	State         string                `json:"state"`
	StateReason   *string               `json:"state_reason"`
	Labels        []issueLabel          `json:"labels"`
	Type          *issueTypeResponse    `json:"type,omitempty"`
	CreatedAt     time.Time             `json:"created_at"`
	UpdatedAt     time.Time             `json:"updated_at"`
	ClosedAt      *time.Time            `json:"closed_at"`
	RepositoryURL string                `json:"repository_url"`
	PullRequest   *issuePullRequestLink `json:"pull_request,omitempty"`
}

type issueLabel struct {
	Name string `json:"name"`
}

type issueTypeResponse struct {
	Name string `json:"name"`
}

type issuePullRequestLink struct {
	URL string `json:"url"`
}

type issueEventResponse struct {
	Event     string    `json:"event"`
	CreatedAt time.Time `json:"created_at"`
}

type issueEvent struct {
	event string
	at    time.Time
}

type issueUser struct {
	Login string `json:"login"`
}

type issueCommentResponse struct {
	ID        int64      `json:"id"`
	Body      string     `json:"body"`
	User      *issueUser `json:"user"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	HTMLURL   string     `json:"html_url"`
	IssueURL  string     `json:"issue_url"`
}

type issueListEntry struct {
	number      int
	title       string
	state       string
	labels      []string
	typ         string
	createdAt   time.Time
	updatedAt   time.Time
	closedAt    time.Time
	stateReason *string
	pull        *PullRequest
}

type issueCommentEntry struct {
	issue int
	isPR  bool
	entry comment
}

func init() {
	addRoutes(func(s *Server) {
		s.route("/issues", s.listIssues)
		s.route("/issues/comments", s.listIssueComments)
		s.route("/issues/{number}", s.getIssue)
		s.route("/issues/{number}/events", s.listIssueEvents)
	})
}

// EditComment replaces the body of the issue's nth comment, counting from 1,
// and updates only its body and updated time.
func (s *Server) EditComment(project string, issue, n int, body string) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "EditComment")
	comments := repo.comments[issue]
	if n < 1 || n > len(comments) {
		s.t.Fatalf("fakegithub: EditComment: issue %d has no comment %d", issue, n)
		return
	}
	comments[n-1].Body = body
	comments[n-1].UpdatedAt = normalizeTime(s.now())
	repo.comments[issue] = comments
}

func (s *Server) listIssues(r *repository, req *http.Request) reply {
	q := req.URL.Query()
	problems := fakeQueryProblems(q, true, "state", "sort", "direction", "since")

	state, msg := fakeQueryEnum(q, "state", "open", "open", "closed", "all")
	if msg != "" {
		problems = append(problems, msg)
	}
	sortKey, msg := fakeQueryEnum(q, "sort", "created", "created", "updated")
	if msg != "" {
		problems = append(problems, msg)
	}
	direction, msg := fakeQueryEnum(q, "direction", "desc", "asc", "desc")
	if msg != "" {
		problems = append(problems, msg)
	}
	since, hasSince, msg := fakeQuerySince(q)
	if msg != "" {
		problems = append(problems, msg)
	}
	if len(problems) > 0 {
		return s.invalidQueryReply(req, problems...)
	}

	entries := make([]issueListEntry, 0, len(r.issues)+len(r.pulls))
	for _, issue := range r.issues {
		if issue.Deleted || issue.TransferredTo != "" {
			continue
		}
		entries = append(entries, issueListEntryFromIssue(issue))
	}
	for _, pull := range r.pulls {
		entries = append(entries, issueListEntryFromPull(pull))
	}

	filtered := entries[:0]
	for _, entry := range entries {
		if !issueStateMatches(state, entry.state) {
			continue
		}
		if hasSince && cmpTimeSeconds(entry.updatedAt, since) < 0 {
			continue
		}
		filtered = append(filtered, entry)
	}

	asc := direction == "asc"
	slices.SortStableFunc(filtered, func(a, b issueListEntry) int {
		var cmp int
		if sortKey == "updated" {
			cmp = cmpTimeSeconds(a.updatedAt, b.updatedAt)
		} else {
			cmp = cmpTimeSeconds(a.createdAt, b.createdAt)
		}
		if cmp == 0 {
			cmp = cmpInt(a.number, b.number)
		}
		if !asc {
			cmp = -cmp
		}
		return cmp
	})

	items := make([]any, 0, len(filtered))
	for _, entry := range filtered {
		items = append(items, issueResponseFromEntry(r, entry))
	}
	return reply{List: items}
}

func (s *Server) getIssue(r *repository, req *http.Request) reply {
	if problems := fakeQueryProblems(req.URL.Query(), false); len(problems) > 0 {
		return s.invalidQueryReply(req, problems...)
	}
	number, ok := issueNumberFromRequest(req)
	if !ok {
		return fakeErrorReply(http.StatusNotFound, "Not Found")
	}
	issue, ok := r.issues[number]
	if !ok {
		if pull, exists := r.pulls[number]; exists {
			return reply{Body: issueResponseFromEntry(r, issueListEntryFromPull(pull))}
		}
		return fakeErrorReply(http.StatusNotFound, "Not Found")
	}
	if blocked := s.issueAccessReply(r, req, issue, ""); blocked != nil {
		return *blocked
	}
	return reply{Body: issueResponseFromEntry(r, issueListEntryFromIssue(issue))}
}

func (s *Server) listIssueEvents(r *repository, req *http.Request) reply {
	if problems := fakeQueryProblems(req.URL.Query(), true); len(problems) > 0 {
		return s.invalidQueryReply(req, problems...)
	}
	number, ok := issueNumberFromRequest(req)
	if !ok {
		return fakeErrorReply(http.StatusNotFound, "Not Found")
	}
	issue, ok := r.issues[number]
	if !ok {
		return fakeErrorReply(http.StatusNotFound, "Not Found")
	}
	if blocked := s.issueAccessReply(r, req, issue, "/events"); blocked != nil {
		return *blocked
	}

	events := issueEventsFrom(issue, r.closedEvents[number])
	items := make([]any, 0, len(events))
	for _, event := range events {
		items = append(items, issueEventResponse{Event: event.event, CreatedAt: event.at})
	}
	return reply{List: items}
}

func issueEventsFrom(issue Issue, closedEvents []time.Time) []issueEvent {
	reopens := slices.Clone(issue.ReopenedAt)
	slices.SortStableFunc(reopens, cmpTimeSeconds)
	var closures []time.Time
	if len(reopens) == 0 {
		if issue.State == "closed" && !issue.ClosedAt.IsZero() {
			closures = []time.Time{issue.ClosedAt}
		}
	} else {
		closures = slices.Clone(closedEvents)
		if issue.State == "closed" && !issue.ClosedAt.IsZero() {
			closures = append(closures, issue.ClosedAt)
		}
		slices.SortStableFunc(closures, cmpTimeSeconds)
		closures = uniqueTimes(closures)
		synthesized := make([]time.Time, 0, len(reopens))
		for i, reopen := range reopens {
			before := 0
			for _, closed := range closures {
				if cmpTimeSeconds(closed, reopen) <= 0 {
					before++
				}
			}
			for _, closed := range synthesized {
				if cmpTimeSeconds(closed, reopen) <= 0 {
					before++
				}
			}
			if before < i+1 {
				synthesized = append(synthesized, reopen)
			}
		}
		closures = append(closures, synthesized...)
		slices.SortStableFunc(closures, cmpTimeSeconds)
	}
	events := make([]issueEvent, 0, len(closures)+len(reopens))
	for _, at := range closures {
		events = append(events, issueEvent{event: "closed", at: at})
	}
	for _, at := range reopens {
		events = append(events, issueEvent{event: "reopened", at: at})
	}
	slices.SortStableFunc(events, func(a, b issueEvent) int {
		if cmp := cmpTimeSeconds(a.at, b.at); cmp != 0 {
			return cmp
		}
		return issueEventKindOrder(a.event) - issueEventKindOrder(b.event)
	})
	return events
}

func issueEventKindOrder(kind string) int {
	if kind == "closed" {
		return 0
	}
	return 1
}

func uniqueTimes(times []time.Time) []time.Time {
	out := times[:0]
	for _, at := range times {
		if len(out) == 0 || !out[len(out)-1].Equal(at) {
			out = append(out, at)
		}
	}
	return out
}

func (s *Server) listIssueComments(r *repository, req *http.Request) reply {
	q := req.URL.Query()
	problems := fakeQueryProblems(q, true, "sort", "direction", "since")

	sortKey, msg := fakeQueryEnum(q, "sort", "created", "created", "updated")
	if msg != "" {
		problems = append(problems, msg)
	}
	direction, msg := fakeQueryEnum(q, "direction", "asc", "asc", "desc")
	if msg != "" {
		problems = append(problems, msg)
	}
	if !q.Has("sort") {
		direction = "asc"
	}
	since, hasSince, msg := fakeQuerySince(q)
	if msg != "" {
		problems = append(problems, msg)
	}
	if len(problems) > 0 {
		return s.invalidQueryReply(req, problems...)
	}

	entries := make([]issueCommentEntry, 0)
	for issueNumber, comments := range r.comments {
		if issue, ok := r.issues[issueNumber]; ok && (issue.Deleted || issue.TransferredTo != "") {
			continue
		}
		_, isPR := r.pulls[issueNumber]
		for _, comment := range comments {
			if hasSince && cmpTimeSeconds(comment.UpdatedAt, since) < 0 {
				continue
			}
			entries = append(entries, issueCommentEntry{issue: issueNumber, isPR: isPR, entry: comment})
		}
	}

	asc := direction == "asc"
	slices.SortStableFunc(entries, func(a, b issueCommentEntry) int {
		var cmp int
		if sortKey == "updated" {
			cmp = cmpTimeSeconds(a.entry.UpdatedAt, b.entry.UpdatedAt)
		} else {
			cmp = cmpTimeSeconds(a.entry.CreatedAt, b.entry.CreatedAt)
		}
		if cmp == 0 {
			cmp = cmpInt64(a.entry.ID, b.entry.ID)
		}
		if !asc {
			cmp = -cmp
		}
		return cmp
	})

	items := make([]any, 0, len(entries))
	for _, entry := range entries {
		kind := "issues"
		if entry.isPR {
			kind = "pull"
		}
		issueText := strconv.Itoa(entry.issue)
		commentText := strconv.FormatInt(entry.entry.ID, 10)
		items = append(items, issueCommentResponse{
			ID:        entry.entry.ID,
			Body:      entry.entry.Body,
			User:      &issueUser{Login: entry.entry.Author},
			CreatedAt: entry.entry.CreatedAt,
			UpdatedAt: entry.entry.UpdatedAt,
			HTMLURL:   fakeWebBase + "/" + r.name + "/" + kind + "/" + issueText + "#issuecomment-" + commentText,
			IssueURL:  fakeAPIBase + "/repos/" + r.name + "/issues/" + issueText,
		})
	}
	return reply{List: items}
}

func issueNumberFromRequest(req *http.Request) (int, bool) {
	number, err := strconv.Atoi(req.PathValue("number"))
	if err != nil || number < 1 {
		return 0, false
	}
	return number, true
}

func issueListEntryFromIssue(issue Issue) issueListEntry {
	entry := issueListEntry{
		number:    issue.Number,
		title:     issue.Title,
		state:     issue.State,
		labels:    slices.Clone(issue.Labels),
		typ:       issue.Type,
		createdAt: issue.CreatedAt,
		updatedAt: issue.UpdatedAt,
		closedAt:  issue.ClosedAt,
	}
	if issue.State == "open" && len(issue.ReopenedAt) > 0 {
		reason := "reopened"
		entry.stateReason = &reason
	} else if issue.State == "closed" {
		reason := "completed"
		entry.stateReason = &reason
	}
	return entry
}

func issueListEntryFromPull(pull PullRequest) issueListEntry {
	return issueListEntry{
		number:    pull.Number,
		title:     pull.Title,
		state:     pull.State,
		createdAt: pull.CreatedAt,
		updatedAt: pull.UpdatedAt,
		pull:      &pull,
	}
}

func issueResponseFromEntry(r *repository, entry issueListEntry) issueResponse {
	labels := make([]issueLabel, len(entry.labels))
	for i, name := range entry.labels {
		labels[i] = issueLabel{Name: name}
	}
	var closedAt *time.Time
	if !entry.closedAt.IsZero() {
		closedAt = &entry.closedAt
	}
	var typ *issueTypeResponse
	if entry.typ != "" {
		typ = &issueTypeResponse{Name: entry.typ}
	}
	var pullLink *issuePullRequestLink
	if entry.pull != nil {
		pullLink = &issuePullRequestLink{
			URL: fakeAPIBase + "/repos/" + r.name + "/pulls/" + strconv.Itoa(entry.number),
		}
	}
	return issueResponse{
		Number:        entry.number,
		Title:         entry.title,
		State:         entry.state,
		StateReason:   entry.stateReason,
		Labels:        labels,
		Type:          typ,
		CreatedAt:     entry.createdAt,
		UpdatedAt:     entry.updatedAt,
		ClosedAt:      closedAt,
		RepositoryURL: fakeAPIBase + "/repos/" + r.name,
		PullRequest:   pullLink,
	}
}

func (s *Server) issueAccessReply(r *repository, req *http.Request, issue Issue, suffix string) *reply {
	if issue.Deleted {
		rp := fakeErrorReply(http.StatusGone, "This issue was deleted")
		return &rp
	}
	if issue.TransferredTo == "" {
		return nil
	}
	project, number, ok := parseTransferredTo(issue.TransferredTo)
	if !ok {
		s.recordFailure("fakegithub: issue %d has malformed TransferredTo %q", issue.Number, issue.TransferredTo)
		rp := fakeErrorReply(http.StatusNotFound, "Not Found")
		return &rp
	}
	target := s.repositoryByNameLocked(project)
	if target == nil {
		rp := fakeErrorReply(http.StatusNotFound, "Not Found")
		return &rp
	}
	location := fmt.Sprintf("/repos/%s/issues/%d%s", target.name, number, suffix)
	if req.URL.RawQuery != "" {
		location += "?" + req.URL.RawQuery
	}
	rp := reply{Status: http.StatusMovedPermanently, Location: location}
	return &rp
}

func parseTransferredTo(value string) (project string, number int, ok bool) {
	project, numberText, found := strings.Cut(value, "#")
	if !found || project == "" {
		return "", 0, false
	}
	number, err := strconv.Atoi(numberText)
	if err != nil || number < 1 {
		return "", 0, false
	}
	owner, name, hasSlash := strings.Cut(project, "/")
	if !hasSlash || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", 0, false
	}
	return project, number, true
}

func (s *Server) repositoryByNameLocked(project string) *repository {
	key := strings.ToLower(project)
	if id, ok := s.byName[key]; ok {
		return s.repos[id]
	}
	if id, ok := s.redirects[key]; ok {
		return s.repos[id]
	}
	return nil
}

func fakeQueryProblems(q url.Values, allowPagination bool, allowed ...string) []string {
	var unknown []string
	for key := range q {
		if allowPagination && (key == "page" || key == "per_page") {
			continue
		}
		if !slices.Contains(allowed, key) {
			unknown = append(unknown, key)
		}
	}
	slices.Sort(unknown)
	problems := make([]string, 0, len(unknown))
	for _, key := range unknown {
		problems = append(problems, fmt.Sprintf("unsupported query parameter %q", key))
	}
	return problems
}

func fakeQueryEnum(q url.Values, name, fallback string, allowed ...string) (string, string) {
	if !q.Has(name) {
		return fallback, ""
	}
	value := q.Get(name)
	if slices.Contains(allowed, value) {
		return value, ""
	}
	return "", fmt.Sprintf("unsupported %s %q (want %s)", name, value, strings.Join(allowed, ", "))
}

func fakeQuerySince(q url.Values) (time.Time, bool, string) {
	if !q.Has("since") {
		return time.Time{}, false, ""
	}
	raw := q.Get("since")
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false, fmt.Sprintf("invalid since %q: %v", raw, err)
	}
	return normalizeTime(at), true, ""
}

func (s *Server) invalidQueryReply(req *http.Request, problems ...string) reply {
	for _, problem := range problems {
		s.recordFailure("fakegithub: %s %s: %s", req.Method, req.URL.Path, problem)
	}
	return fakeErrorReply(http.StatusUnprocessableEntity, strings.Join(problems, "; "))
}

func fakeErrorReply(status int, message string) reply {
	return reply{Status: status, Body: fakeErrorBody{Message: message}}
}

func issueStateMatches(want, state string) bool {
	return want == "all" || want == state
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func cmpInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
