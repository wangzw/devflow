package ledger

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func textCheckDetail(t *testing.T, res toolResult) string {
	t.Helper()
	var problem struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(res.Body, &problem); err != nil {
		t.Fatalf("decoding problem %s: %v", res.Body, err)
	}
	return problem.Detail
}

func textCheckChars(n int) string {
	return strings.Repeat("a", n)
}

// TestToolsRejectInvalidText checks that every ledger tool that takes session text refuses text that does not follow
// the field's Markdown rules and limits, names the field and the problem, and leaves the ledger unchanged.
func TestToolsRejectInvalidText(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	task := e.item(KindTask, 0, "task", 0)
	taskRef := strconv.FormatInt(int64(task), 10)

	cases := []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{
			"raise context paragraph", "raise",
			map[string]any{"kind": "decision", "question": "q", "context": "intro\n\n" + textCheckChars(401)},
			"context: paragraph 2 (line 3) is 401 characters, at most 400",
		},
		{
			"raise context heading", "raise",
			map[string]any{"kind": "decision", "question": "q", "context": "# Title"},
			"context: heading (line 1) is not allowed",
		},
		{
			"raise question newline", "raise",
			map[string]any{"kind": "decision", "question": "a\nb", "context": "c"},
			"question: must be one line",
		},
		{
			"raise option length", "raise",
			map[string]any{"kind": "decision", "question": "q", "context": "c", "options": []string{"a", textCheckChars(121)}},
			"option 2 (options[1]): 121 characters, at most 120",
		},
		{
			"raise recommendation", "raise",
			map[string]any{"kind": "decision", "question": "q", "context": "c", "recommendation": "- a\n\n---\n\nb"},
			"recommendation: horizontal rule (line 3) is not allowed",
		},
		{
			"decide question", "decide",
			map[string]any{"question": textCheckChars(201), "options": []string{"a"}, "choice": "a", "reason": "r", "undo": "u"},
			"question: 201 characters, at most 200",
		},
		{
			"decide option", "decide",
			map[string]any{"question": "q", "options": []string{textCheckChars(121)}, "choice": "a", "reason": "r", "undo": "u"},
			"option 1 (options[0]): 121 characters, at most 120",
		},
		{
			"decide choice heading", "decide",
			map[string]any{"question": "q", "options": []string{"a"}, "choice": "## Choice", "reason": "r", "undo": "u"},
			"choice: heading (line 1) is not allowed",
		},
		{
			"decide reason paragraph", "decide",
			map[string]any{"question": "q", "options": []string{"a"}, "choice": "a", "reason": textCheckChars(401), "undo": "u"},
			"reason: paragraph 1 (line 1) is 401 characters, at most 400",
		},
		{
			"decide undo newline", "decide",
			map[string]any{"question": "q", "options": []string{"a"}, "choice": "a", "reason": "r", "undo": "a\nb"},
			"undo: must be one line",
		},
		{
			"decide user choice", "decide",
			map[string]any{"source": "user", "question": "q", "choice": "![x](https://a.b/c.png)"},
			"choice: image (line 1) is not allowed",
		},
		{
			"decide user optional reason", "decide",
			map[string]any{"source": "user", "question": "q", "choice": "a", "reason": "# h"},
			"reason: heading (line 1) is not allowed",
		},
		{
			"record reason newline", "record",
			map[string]any{"items": []string{taskRef}, "event": "completed", "reason": "a\nb"},
			"reason: must be one line",
		},
		{
			"record note paragraph", "record",
			map[string]any{"items": []string{taskRef}, "event": "completed", "note": textCheckChars(401)},
			"note: paragraph 1 (line 1) is 401 characters, at most 400",
		},
		{
			"create title length", "create",
			map[string]any{"items": []map[string]any{{"kind": "task", "title": textCheckChars(81)}}},
			"item 1 (items[0]) title: 81 characters, at most 80",
		},
		{
			"create title newline", "create",
			map[string]any{"items": []map[string]any{{"kind": "task", "title": "a\nb"}}},
			"item 1 (items[0]) title: must be one line",
		},
		{
			"create reason", "create",
			map[string]any{"reason": textCheckChars(201), "items": []map[string]any{{"kind": "task", "title": "t"}}},
			"reason: 201 characters, at most 200",
		},
		{
			"update title", "update",
			map[string]any{"item": taskRef, "title": textCheckChars(81)},
			"title: 81 characters, at most 80",
		},
		{
			"start_wait reason", "start_wait",
			map[string]any{"kind": "external", "item": taskRef, "reason": "a\nb"},
			"reason: must be one line",
		},
		{
			"correct why", "correct",
			map[string]any{"event": 1, "why": textCheckChars(301), "reason": "r"},
			"why: 301 characters, at most 300",
		},
		{
			"correct reason", "correct",
			map[string]any{"event": 1, "why": "w", "reason": "a\nb"},
			"reason: must be one line",
		},
		{
			"correct note", "correct",
			map[string]any{"event": 1, "why": "w", "note": "# h"},
			"note: heading (line 1) is not allowed",
		},
		{
			"correct question", "correct",
			map[string]any{"decision": 1, "why": "w", "question": "a\nb"},
			"question: must be one line",
		},
		{
			"correct choice", "correct",
			map[string]any{"decision": 1, "why": "w", "choice": "---"},
			"choice: horizontal rule (line 1) is not allowed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := dbtest.Dump(t, e.f.db)
			res := e.f.call(t, "architect-a", tc.tool, tc.args)
			if res.Code != apperr.InvalidArgument {
				t.Fatalf("%s: status = %d, code = %q, body = %s; want invalid-argument", tc.tool, res.Status, res.Code, res.Body)
			}
			if detail := textCheckDetail(t, res); !strings.Contains(detail, tc.want) {
				t.Fatalf("%s: detail = %q, want it to contain %q", tc.tool, detail, tc.want)
			}
			if after := dbtest.Dump(t, e.f.db); after != before {
				t.Fatalf("rejected %s call changed the database\nbefore:\n%s\nafter:\n%s", tc.tool, before, after)
			}
		})
	}

	t.Run("resolve resolution", func(t *testing.T) {
		raised := e.raise("architect-a", map[string]any{"kind": "decision", "question": "q", "context": "c"})
		if raised.Status != http.StatusOK {
			t.Fatalf("raise: status = %d, body = %s", raised.Status, raised.Body)
		}
		var out ledgerRaiseOutput
		if err := json.Unmarshal(raised.Body, &out); err != nil {
			t.Fatal(err)
		}
		before := dbtest.Dump(t, e.f.db)
		res := e.resolve("architect-a", map[string]any{"pending": out.ID, "resolution": "# Answer"})
		if res.Code != apperr.InvalidArgument {
			t.Fatalf("resolve: status = %d, code = %q, body = %s; want invalid-argument", res.Status, res.Code, res.Body)
		}
		if detail := textCheckDetail(t, res); !strings.Contains(detail, "resolution: heading (line 1) is not allowed") {
			t.Fatalf("resolve: detail = %q", detail)
		}
		if after := dbtest.Dump(t, e.f.db); after != before {
			t.Fatalf("rejected resolve changed the database\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
}

// TestToolsAcceptValidText checks that text at its limits and text that only looks like markup is registered unchanged.
func TestToolsAcceptValidText(t *testing.T) {
	t.Parallel()
	e := newPTEnv(t)
	e.session("architect-a")
	task := e.item(KindTask, 0, "task", 0)
	taskRef := strconv.FormatInt(int64(task), 10)

	atLimit := strings.Join([]string{textCheckChars(400), textCheckChars(400), textCheckChars(400), textCheckChars(294)}, "\n\n")
	if n := len([]rune(atLimit)); n != 1500 {
		t.Fatalf("test context has %d characters, want 1500", n)
	}
	e.session("engineer-1")
	question := "<base>..<head> is the range"

	t.Run("raise keeps the source text", func(t *testing.T) {
		res := e.raise("architect-a", map[string]any{
			"kind": "decision", "question": question, "context": atLimit,
			"options": []string{textCheckChars(120)}, "recommendation": "- 1\n- 2",
		})
		if res.Status != http.StatusOK {
			t.Fatalf("raise: status = %d, body = %s", res.Status, res.Body)
		}
		var out ledgerRaiseOutput
		if err := json.Unmarshal(res.Body, &out); err != nil {
			t.Fatal(err)
		}
		row := e.pendingRow(PendingID(out.ID))
		if row.Question != question || row.Context != atLimit {
			t.Fatalf("stored question %q, context length %d; want the source text", row.Question, len(row.Context))
		}
	})

	for _, tc := range []struct {
		name string
		tool string
		args map[string]any
	}{
		{"decide at limits", "decide", map[string]any{
			"question": textCheckChars(200), "options": []string{textCheckChars(120)}, "choice": atLimit[:1000],
			"reason": textCheckChars(400), "undo": textCheckChars(200),
		}},
		{"record at limits", "record", map[string]any{
			"items": []string{taskRef}, "event": "completed", "reason": textCheckChars(200), "note": atLimit,
		}},
		{"create title that looks like markup", "create", map[string]any{
			"items": []map[string]any{{"kind": "task", "title": "1. use `x`"}},
		}},
		{"create title at limit", "create", map[string]any{
			"items": []map[string]any{{"kind": "task", "title": textCheckChars(80)}},
		}},
		{"update title at limit", "update", map[string]any{"item": taskRef, "title": "# " + textCheckChars(78)}},
		{"start_wait at limit", "start_wait", map[string]any{"kind": "answer", "waited_session": "engineer-1", "reason": textCheckChars(200)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := e.f.call(t, "architect-a", tc.tool, tc.args)
			if res.Status != http.StatusOK {
				t.Fatalf("%s: status = %d, code = %q, body = %s", tc.tool, res.Status, res.Code, res.Body)
			}
		})
	}
}

// TestTextFieldDescriptionsStateLimits checks that each validated field's description carries the numbers of its spec,
// so the tool text and mdtext cannot drift apart.
func TestTextFieldDescriptionsStateLimits(t *testing.T) {
	t.Parallel()
	type field struct {
		in   any
		name string
		spec mdtext.Spec
	}
	fields := []field{
		{ledgerRaiseInput{}, "Question", mdtext.Question},
		{ledgerRaiseInput{}, "Context", mdtext.Context},
		{ledgerRaiseInput{}, "Options", mdtext.Option},
		{ledgerRaiseInput{}, "Recommendation", mdtext.Recommendation},
		{ledgerResolveInput{}, "Resolution", mdtext.Resolution},
		{ledgerDecideInput{}, "Question", mdtext.Question},
		{ledgerDecideInput{}, "Options", mdtext.Option},
		{ledgerDecideInput{}, "Choice", mdtext.Choice},
		{ledgerDecideInput{}, "Reason", mdtext.DecisionReason},
		{ledgerDecideInput{}, "Undo", mdtext.Undo},
		{ledgerRecordInput{}, "Note", mdtext.Note},
		{ledgerRecordInput{}, "Reason", mdtext.EventReason},
		{ledgerCreateInput{}, "Reason", mdtext.EventReason},
		{ledgerCreateItemInput{}, "Title", mdtext.Title},
		{ledgerUpdateInput{}, "Title", mdtext.Title},
		{ledgerStartWaitInput{}, "Reason", mdtext.WaitReason},
		{ledgerCorrectInput{}, "Why", mdtext.Why},
		{ledgerCorrectInput{}, "Reason", mdtext.EventReason},
		{ledgerCorrectInput{}, "Note", mdtext.Note},
		{ledgerCorrectInput{}, "Question", mdtext.Question},
		{ledgerCorrectInput{}, "Choice", mdtext.Choice},
	}
	for _, f := range fields {
		typ := reflect.TypeOf(f.in)
		sf, ok := typ.FieldByName(f.name)
		if !ok {
			t.Fatalf("%s has no field %s", typ.Name(), f.name)
		}
		desc := sf.Tag.Get("description")
		want := []string{strconv.Itoa(f.spec.Max())}
		if f.spec.Kind() == mdtext.Block {
			want = append(want, strconv.Itoa(mdtext.MaxParagraph), strconv.Itoa(mdtext.MaxListItem),
				strconv.Itoa(mdtext.MaxListItems), strconv.Itoa(mdtext.MaxCodeBlock))
		}
		for _, n := range want {
			if !strings.Contains(desc, n) {
				t.Errorf("%s.%s description %q does not state %s", typ.Name(), f.name, desc, n)
			}
		}
	}
}
