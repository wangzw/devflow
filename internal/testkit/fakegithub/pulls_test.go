package fakegithub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func decodePullsObject(t *testing.T, label string, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("%s: decode JSON object: %v (body %s)", label, err, body)
	}
	if out == nil {
		t.Fatalf("%s: JSON body is null, want object (body %s)", label, body)
	}
	return out
}

func decodePullsArray(t *testing.T, label string, body []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("%s: decode JSON array: %v (body %s)", label, err, body)
	}
	if out == nil {
		t.Fatalf("%s: JSON body is null, want array (body %s)", label, body)
	}
	return out
}

func assertPullsFields(t *testing.T, label string, got map[string]any, want ...string) {
	t.Helper()
	keys := make([]string, 0, len(got))
	for key := range got {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	sortedWant := slices.Clone(want)
	slices.Sort(sortedWant)
	if !slices.Equal(keys, sortedWant) {
		t.Errorf("%s fields = %v, want %v", label, keys, sortedWant)
	}
}

func pullsInt(t *testing.T, label string, value any) int {
	t.Helper()
	number, ok := value.(float64)
	if !ok {
		t.Fatalf("%s = %v, want number", label, value)
	}
	return int(number)
}

func pullsString(t *testing.T, label string, value any) string {
	t.Helper()
	text, ok := value.(string)
	if !ok {
		t.Fatalf("%s = %v, want string", label, value)
	}
	return text
}

func pullsTime(t *testing.T, label string, value any) time.Time {
	t.Helper()
	text := pullsString(t, label, value)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("%s = %q: %v", label, text, err)
	}
	return at
}

func pullsObject(t *testing.T, label string, value any) map[string]any {
	t.Helper()
	obj, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s = %v, want object", label, value)
	}
	return obj
}

func pullsNumbers(t *testing.T, label string, items []map[string]any) []int {
	t.Helper()
	numbers := make([]int, 0, len(items))
	for i, item := range items {
		numbers = append(numbers, pullsInt(t, fmt.Sprintf("%s[%d].number", label, i), item["number"]))
	}
	return numbers
}

func pullsItemByNumber(t *testing.T, label string, items []map[string]any, number int) map[string]any {
	t.Helper()
	for _, item := range items {
		if got, ok := item["number"].(float64); ok && int(got) == number {
			return item
		}
	}
	t.Fatalf("%s: no item with number %d in %v", label, number, items)
	return nil
}

func checkPullRepo(t *testing.T, label string, value any, wantID int, wantFullName string) {
	t.Helper()
	repo := pullsObject(t, label, value)
	assertPullsFields(t, label, repo, "id", "full_name")
	if got := pullsInt(t, label+".id", repo["id"]); got != wantID {
		t.Errorf("%s.id = %d, want %d", label, got, wantID)
	}
	if got := pullsString(t, label+".full_name", repo["full_name"]); got != wantFullName {
		t.Errorf("%s.full_name = %q, want %q", label, got, wantFullName)
	}
}

// TestPullsListFieldsOrderAndFilters checks pull list fields, repositories, filters, defaults and ordering.
func TestPullsListFieldsOrderAndFilters(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/repo", Repo{ID: 10})
	s.SetRepo("fork/repo", Repo{ID: 20})

	t1 := base.Add(time.Hour)
	t2 := base.Add(2 * time.Hour)
	t3 := base.Add(3 * time.Hour)
	t4 := base.Add(4 * time.Hour)
	s.SetPullRequest("acme/repo", PullRequest{
		Number:    1,
		Title:     "same repo",
		Head:      "topic",
		HeadSHA:   "sha1",
		CreatedAt: t1,
		UpdatedAt: t3,
	})
	s.SetPullRequest("acme/repo", PullRequest{
		Number:    2,
		Title:     "cross repo",
		Head:      "fork:topic",
		HeadSHA:   "sha2",
		CreatedAt: t2,
		UpdatedAt: t2,
	})
	s.SetPullRequest("acme/repo", PullRequest{
		Number:    3,
		Title:     "deleted fork",
		Head:      "gone:topic",
		HeadSHA:   "sha3",
		CreatedAt: t3,
		UpdatedAt: t1,
	})
	s.SetPullRequest("acme/repo", PullRequest{
		Number:    4,
		Title:     "closed pr",
		Head:      "closed-topic",
		HeadSHA:   "sha4",
		State:     "closed",
		CreatedAt: t4,
		UpdatedAt: t4,
	})

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/pulls", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("default pulls: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	items := decodePullsArray(t, "default pulls", body)
	if got, want := pullsNumbers(t, "default pulls", items), []int{3, 2, 1}; !slices.Equal(got, want) {
		t.Fatalf("default pulls numbers = %v, want %v", got, want)
	}

	pullFields := []string{"number", "title", "state", "created_at", "updated_at", "head", "base"}
	cross := pullsItemByNumber(t, "default pulls", items, 2)
	assertPullsFields(t, "PR 2", cross, pullFields...)
	if got := pullsString(t, "PR 2 title", cross["title"]); got != "cross repo" {
		t.Errorf("PR 2 title = %q, want cross repo", got)
	}
	if got := pullsString(t, "PR 2 state", cross["state"]); got != "open" {
		t.Errorf("PR 2 state = %q, want open", got)
	}
	if got := pullsTime(t, "PR 2 created_at", cross["created_at"]); !got.Equal(t2) {
		t.Errorf("PR 2 created_at = %v, want %v", got, t2)
	}
	if got := pullsTime(t, "PR 2 updated_at", cross["updated_at"]); !got.Equal(t2) {
		t.Errorf("PR 2 updated_at = %v, want %v", got, t2)
	}
	head := pullsObject(t, "PR 2 head", cross["head"])
	assertPullsFields(t, "PR 2 head", head, "label", "ref", "sha", "repo")
	if got := pullsString(t, "PR 2 head label", head["label"]); got != "fork:topic" {
		t.Errorf("PR 2 head.label = %q, want fork:topic", got)
	}
	if got := pullsString(t, "PR 2 head ref", head["ref"]); got != "topic" {
		t.Errorf("PR 2 head.ref = %q, want topic", got)
	}
	if got := pullsString(t, "PR 2 head sha", head["sha"]); got != "sha2" {
		t.Errorf("PR 2 head.sha = %q, want sha2", got)
	}
	checkPullRepo(t, "PR 2 head.repo", head["repo"], 20, "fork/repo")
	baseObj := pullsObject(t, "PR 2 base", cross["base"])
	assertPullsFields(t, "PR 2 base", baseObj, "repo")
	checkPullRepo(t, "PR 2 base.repo", baseObj["repo"], 10, "acme/repo")

	same := pullsItemByNumber(t, "default pulls", items, 1)
	sameHead := pullsObject(t, "PR 1 head", same["head"])
	if got := pullsString(t, "PR 1 head label", sameHead["label"]); got != "acme:topic" {
		t.Errorf("PR 1 head.label = %q, want acme:topic", got)
	}
	if got := pullsString(t, "PR 1 head ref", sameHead["ref"]); got != "topic" {
		t.Errorf("PR 1 head.ref = %q, want topic", got)
	}
	if got := pullsString(t, "PR 1 head sha", sameHead["sha"]); got != "sha1" {
		t.Errorf("PR 1 head.sha = %q, want sha1", got)
	}
	checkPullRepo(t, "PR 1 head.repo", sameHead["repo"], 10, "acme/repo")
	sameBase := pullsObject(t, "PR 1 base", same["base"])
	checkPullRepo(t, "PR 1 base.repo", sameBase["repo"], 10, "acme/repo")

	deletedFork := pullsItemByNumber(t, "default pulls", items, 3)
	deletedHead := pullsObject(t, "PR 3 head", deletedFork["head"])
	assertPullsFields(t, "PR 3 head", deletedHead, "label", "ref", "sha", "repo")
	if got := pullsString(t, "PR 3 head label", deletedHead["label"]); got != "gone:topic" {
		t.Errorf("PR 3 head.label = %q, want gone:topic", got)
	}
	repoValue, present := deletedHead["repo"]
	if !present || repoValue != nil {
		t.Errorf("PR 3 head.repo = %v (present %v), want null", repoValue, present)
	}
	deletedBase := pullsObject(t, "PR 3 base", deletedFork["base"])
	checkPullRepo(t, "PR 3 base.repo", deletedBase["repo"], 10, "acme/repo")

	cases := []struct {
		name  string
		query string
		want  []int
		check func(t *testing.T, items []map[string]any)
	}{
		{
			name:  "closed state",
			query: "state=closed",
			want:  []int{4},
		},
		{
			name:  "all created asc",
			query: "state=all&sort=created&direction=asc",
			want:  []int{1, 2, 3, 4},
		},
		{
			name:  "open updated asc",
			query: "state=open&sort=updated&direction=asc",
			want:  []int{3, 2, 1},
		},
		{
			name:  "all updated asc",
			query: "state=all&sort=updated&direction=asc",
			want:  []int{3, 2, 1, 4},
		},
		{
			name:  "all updated desc",
			query: "state=all&sort=updated&direction=desc",
			want:  []int{4, 1, 2, 3},
		},
		{
			name:  "all created default direction",
			query: "state=all&sort=created",
			want:  []int{4, 3, 2, 1},
		},
		{
			name:  "all updated default direction",
			query: "state=all&sort=updated",
			want:  []int{3, 2, 1, 4},
		},
		{
			name:  "closed pull fields",
			query: "state=closed",
			want:  []int{4},
			check: func(t *testing.T, items []map[string]any) {
				if got := pullsString(t, "PR 4 state", items[0]["state"]); got != "closed" {
					t.Errorf("PR 4 state = %q, want closed", got)
				}
				if got := pullsString(t, "PR 4 title", items[0]["title"]); got != "closed pr" {
					t.Errorf("PR 4 title = %q, want closed pr", got)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/pulls?"+tc.query, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("pulls?%s: status = %d, want 200 (body %s)", tc.query, resp.StatusCode, body)
			}
			items := decodePullsArray(t, "pulls?"+tc.query, body)
			if got := pullsNumbers(t, "pulls?"+tc.query, items); !slices.Equal(got, tc.want) {
				t.Fatalf("pulls?%s numbers = %v, want %v", tc.query, got, tc.want)
			}
			if tc.check != nil {
				tc.check(t, items)
			}
		})
	}
}

// TestPullsPaginationAndEmpty checks pull list pages, Link headers and an empty list.
func TestPullsPaginationAndEmpty(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 21, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetRepo("acme/empty", Repo{ID: 2})

	for i := 1; i <= 5; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		s.SetPullRequest("acme/repo", PullRequest{
			Number:    i,
			Title:     fmt.Sprintf("pull %d", i),
			Head:      fmt.Sprintf("topic-%d", i),
			HeadSHA:   fmt.Sprintf("sha-%d", i),
			CreatedAt: at,
			UpdatedAt: at,
		})
	}

	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/pulls?per_page=2&page=1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 1: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page1 := decodePullsArray(t, "page 1", body)
	if got := pullsNumbers(t, "page 1", page1); !slices.Equal(got, []int{5, 4}) {
		t.Fatalf("page 1 numbers = %v, want [5 4]", got)
	}
	links := parseLinks(t, resp.Header.Get("Link"))
	next, ok := links["next"]
	if !ok {
		t.Fatal("page 1 Link has no next")
	}
	if _, found := links["first"]; !found {
		t.Error("page 1 Link has no first")
	}
	if _, found := links["last"]; !found {
		t.Error("page 1 Link has no last")
	}
	if _, found := links["prev"]; found {
		t.Error("page 1 Link unexpectedly has prev")
	}

	resp, body = request(t, nil, http.MethodGet, next.String(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 2: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page2 := decodePullsArray(t, "page 2", body)
	if got := pullsNumbers(t, "page 2", page2); !slices.Equal(got, []int{3, 2}) {
		t.Fatalf("page 2 numbers = %v, want [3 2]", got)
	}
	links = parseLinks(t, resp.Header.Get("Link"))
	if _, found := links["prev"]; !found {
		t.Error("page 2 Link has no prev")
	}
	next, ok = links["next"]
	if !ok {
		t.Fatal("page 2 Link has no next")
	}

	resp, body = request(t, nil, http.MethodGet, next.String(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 3: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	page3 := decodePullsArray(t, "page 3", body)
	if got := pullsNumbers(t, "page 3", page3); !slices.Equal(got, []int{1}) {
		t.Fatalf("page 3 numbers = %v, want [1]", got)
	}
	if links = parseLinks(t, resp.Header.Get("Link")); links["next"] != nil {
		t.Errorf("page 3 unexpectedly has next link %s", links["next"])
	}

	resp, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/empty/pulls", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("empty pulls: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if got := bytes.TrimSpace(body); !bytes.Equal(got, []byte("[]")) {
		t.Errorf("empty pulls body = %s, want []", got)
	}
}

// TestPullsRenamedRepository checks pull reads and head repository classification after the base repository is renamed.
func TestPullsRenamedRepository(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 3, 22, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/old", Repo{ID: 5})
	s.SetPullRequest("acme/old", PullRequest{
		Number:    1,
		Title:     "same repo",
		Head:      "topic",
		HeadSHA:   "sha1",
		CreatedAt: base,
		UpdatedAt: base,
	})
	s.Rename("acme/old", "acme/new")
	s.SetRepo("fork/new", Repo{ID: 6})
	s.SetPullRequest("acme/new", PullRequest{
		Number:    2,
		Title:     "fork repo",
		Head:      "fork:topic",
		HeadSHA:   "sha2",
		CreatedAt: base.Add(time.Hour),
		UpdatedAt: base.Add(time.Hour),
	})

	query := "?sort=created&direction=asc"
	resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/new/pulls"+query, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("renamed pulls by new name: status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	items := decodePullsArray(t, "renamed pulls", body)
	if got, want := pullsNumbers(t, "renamed pulls", items), []int{1, 2}; !slices.Equal(got, want) {
		t.Fatalf("renamed pulls numbers = %v, want %v", got, want)
	}
	for _, item := range items {
		baseObj := pullsObject(t, "renamed base", item["base"])
		checkPullRepo(t, "renamed base.repo", baseObj["repo"], 5, "acme/new")
	}
	firstHead := pullsObject(t, "renamed PR 1 head", items[0]["head"])
	if got := pullsString(t, "renamed PR 1 head label", firstHead["label"]); got != "acme:topic" {
		t.Errorf("renamed PR 1 head.label = %q, want acme:topic", got)
	}
	checkPullRepo(t, "renamed PR 1 head.repo", firstHead["repo"], 5, "acme/new")
	secondHead := pullsObject(t, "renamed PR 2 head", items[1]["head"])
	if got := pullsString(t, "renamed PR 2 head label", secondHead["label"]); got != "fork:topic" {
		t.Errorf("renamed PR 2 head.label = %q, want fork:topic", got)
	}
	checkPullRepo(t, "renamed PR 2 head.repo", secondHead["repo"], 6, "fork/new")

	oldResp, oldBody := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/old/pulls"+query, nil)
	if oldResp.StatusCode != http.StatusOK {
		t.Fatalf("renamed pulls by old name: status = %d, want 200 (body %s)", oldResp.StatusCode, oldBody)
	}
	if !bytes.Equal(oldBody, body) {
		t.Errorf("renamed pulls by old name body differs:\n%s\nvs\n%s", oldBody, body)
	}

	byIDResp, byIDBody := request(t, nil, http.MethodGet, s.URL()+"/repositories/5/pulls"+query, nil)
	if byIDResp.StatusCode != http.StatusOK {
		t.Fatalf("renamed pulls by ID: status = %d, want 200 (body %s)", byIDResp.StatusCode, byIDBody)
	}
	if !bytes.Equal(byIDBody, body) {
		t.Errorf("renamed pulls by ID body differs:\n%s\nvs\n%s", byIDBody, body)
	}

	noFollow := noRedirectClient()
	redirectResp, _ := request(t, noFollow, http.MethodGet, s.URL()+"/repos/acme/old/pulls", nil)
	if redirectResp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("old name status = %d, want 301", redirectResp.StatusCode)
	}
	if got, want := redirectResp.Header.Get("Location"), s.URL()+"/repositories/5/pulls"; got != want {
		t.Errorf("old name Location = %q, want %q", got, want)
	}
}

// TestPullTimesNormalizedSorting checks pull request UTC second truncation and tie ordering by number.
func TestPullTimesNormalizedSorting(t *testing.T) {
	t.Parallel()

	zone := time.FixedZone("UTC+8", 8*60*60)
	base := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	s := New(t, newTestClock(base).Now)
	s.SetRepo("acme/repo", Repo{ID: 1})

	s.SetPullRequest("acme/repo", PullRequest{
		Number:    3,
		Title:     "three",
		Head:      "topic-3",
		HeadSHA:   "sha-3",
		CreatedAt: base.Add(500 * time.Millisecond),
		UpdatedAt: base.Add(400 * time.Millisecond),
	})
	s.SetPullRequest("acme/repo", PullRequest{
		Number:    1,
		Title:     "one",
		Head:      "topic-1",
		HeadSHA:   "sha-1",
		CreatedAt: time.Date(2026, 4, 1, 18, 0, 0, 900000000, zone),
		UpdatedAt: time.Date(2026, 4, 1, 18, 0, 0, 100000000, zone),
	})
	s.SetPullRequest("acme/repo", PullRequest{
		Number:    2,
		Title:     "two",
		Head:      "topic-2",
		HeadSHA:   "sha-2",
		CreatedAt: base.Add(200 * time.Millisecond),
		UpdatedAt: base.Add(800 * time.Millisecond),
	})

	checkOrder := func(t *testing.T, query string, want []int) []map[string]any {
		t.Helper()
		resp, body := request(t, nil, http.MethodGet, s.URL()+"/repos/acme/repo/pulls?"+query, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("pulls?%s: status = %d, want 200 (body %s)", query, resp.StatusCode, body)
		}
		items := decodePullsArray(t, "pulls?"+query, body)
		if got := pullsNumbers(t, "pulls?"+query, items); !slices.Equal(got, want) {
			t.Errorf("pulls?%s numbers = %v, want %v", query, got, want)
		}
		return items
	}

	items := checkOrder(t, "state=all&sort=created&direction=asc", []int{1, 2, 3})
	for _, item := range items {
		for _, field := range []string{"created_at", "updated_at"} {
			if got := pullsString(t, "pull "+field, item[field]); got != "2026-04-01T10:00:00Z" {
				t.Errorf("pull %v %s = %q, want 2026-04-01T10:00:00Z", item["number"], field, got)
			}
		}
	}
	checkOrder(t, "state=all&sort=created&direction=desc", []int{3, 2, 1})
	checkOrder(t, "state=all&sort=updated&direction=asc", []int{1, 2, 3})
	checkOrder(t, "state=all&sort=updated&direction=desc", []int{3, 2, 1})
}

// TestPullQueriesRejected checks that unsupported pull query values and parameters answer 422 and fail at cleanup.
func TestPullQueriesRejected(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		path   string
		needle string
	}{
		{"state value", "/repos/acme/repo/pulls?state=merged", "merged"},
		{"sort value", "/repos/acme/repo/pulls?sort=popularity", "popularity"},
		{"direction value", "/repos/acme/repo/pulls?direction=sideways", "sideways"},
		{"unsupported since parameter", "/repos/acme/repo/pulls?since=2026-01-01T00:00:00Z", "since"},
		{"unknown parameter", "/repos/acme/repo/pulls?base=main", "base"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tb := newRecordingTB(t)
			clk := newTestClock(time.Date(2026, 3, 23, 10, 0, 0, 0, time.UTC))
			s := New(tb, clk.Now)
			s.SetRepo("acme/repo", Repo{ID: 1})
			s.SetPullRequest("acme/repo", PullRequest{Number: 1, Title: "pr", Head: "topic", HeadSHA: "sha"})

			resp, body := request(t, nil, http.MethodGet, s.URL()+tc.path, nil)
			if resp.StatusCode != http.StatusUnprocessableEntity {
				t.Errorf("%s: status = %d, want 422 (body %s)", tc.path, resp.StatusCode, body)
			}
			message := pullsString(t, "error message", decodePullsObject(t, tc.path, body)["message"])
			if !strings.Contains(strings.ToLower(message), strings.ToLower(tc.needle)) {
				t.Errorf("%s: message %q does not mention %q", tc.path, message, tc.needle)
			}
			if tb.hasFailed() {
				t.Errorf("%s: unsupported query failed the test before cleanup: %v", tc.path, tb.messagesCopy())
			}
			if !callAndWait(tb.runCleanups) {
				t.Errorf("%s: cleanup did not return normally", tc.path)
			}
			if !tb.hasFailed() {
				t.Errorf("%s: unsupported query did not fail the test at cleanup", tc.path)
			}
			after := tb.messagesCopy()
			joined := strings.Join(after, "\n")
			if !strings.Contains(strings.ToLower(joined), strings.ToLower(tc.needle)) {
				t.Errorf("%s: failure messages %q do not mention %q", tc.path, joined, tc.needle)
			}
			if len(after) != 1 {
				t.Errorf("%s: cleanup reported %d failures, want 1: %v", tc.path, len(after), after)
			}
		})
	}
}
