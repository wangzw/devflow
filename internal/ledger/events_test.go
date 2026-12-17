package ledger

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"
)

// TestKindLabel checks the display label of every item kind and of an unknown kind.
func TestKindLabel(t *testing.T) {
	cases := []struct {
		kind Kind
		want string
	}{
		{KindTask, "Task"},
		{KindUnit, "Unit"},
		{KindWorkItem, "Work item"},
		{Kind("unknown"), "unknown"},
	}
	for _, tc := range cases {
		if got := tc.kind.Label(); got != tc.want {
			t.Errorf("%q.Label() = %q, want %q", tc.kind, got, tc.want)
		}
	}
}

// TestEventLabel checks the display label of every event and of an unknown event.
func TestEventLabel(t *testing.T) {
	cases := []struct {
		event Event
		want  string
	}{
		{EventCreated, "Created"},
		{EventDispatched, "Dispatched"},
		{EventReplanned, "Replanned"},
		{EventStarted, "In progress"},
		{EventSubmitted, "Submitted"},
		{EventReturned, "Returned"},
		{EventApproved, "Approved"},
		{EventBoarded, "Boarded"},
		{EventUnboarded, "Unboarded"},
		{EventLanded, "Landed"},
		{EventCompleted, "Completed"},
		{EventWithdrawn, "Withdrawn"},
		{EventReopened, "Reopened"},
		{Event("unknown"), "unknown"},
	}
	for _, tc := range cases {
		if got := tc.event.Label(); got != tc.want {
			t.Errorf("%q.Label() = %q, want %q", tc.event, got, tc.want)
		}
	}
}

// TestEventAppliesTo checks which item kinds each event applies to, including unknown events and kinds.
func TestEventAppliesTo(t *testing.T) {
	cases := []struct {
		event Event
		kind  Kind
		want  bool
	}{
		{EventCreated, KindTask, true},
		{EventCreated, KindUnit, true},
		{EventCreated, KindWorkItem, true},
		{EventDispatched, KindTask, false},
		{EventDispatched, KindUnit, true},
		{EventDispatched, KindWorkItem, false},
		{EventReplanned, KindTask, false},
		{EventReplanned, KindUnit, true},
		{EventReplanned, KindWorkItem, false},
		{EventStarted, KindTask, false},
		{EventStarted, KindUnit, true},
		{EventStarted, KindWorkItem, true},
		{EventSubmitted, KindTask, false},
		{EventSubmitted, KindUnit, true},
		{EventSubmitted, KindWorkItem, false},
		{EventReturned, KindTask, false},
		{EventReturned, KindUnit, true},
		{EventReturned, KindWorkItem, false},
		{EventApproved, KindTask, false},
		{EventApproved, KindUnit, true},
		{EventApproved, KindWorkItem, false},
		{EventBoarded, KindTask, false},
		{EventBoarded, KindUnit, true},
		{EventBoarded, KindWorkItem, false},
		{EventUnboarded, KindTask, false},
		{EventUnboarded, KindUnit, true},
		{EventUnboarded, KindWorkItem, false},
		{EventLanded, KindTask, false},
		{EventLanded, KindUnit, true},
		{EventLanded, KindWorkItem, false},
		{EventCompleted, KindTask, true},
		{EventCompleted, KindUnit, true},
		{EventCompleted, KindWorkItem, true},
		{EventWithdrawn, KindTask, true},
		{EventWithdrawn, KindUnit, true},
		{EventWithdrawn, KindWorkItem, true},
		{EventReopened, KindTask, true},
		{EventReopened, KindUnit, true},
		{EventReopened, KindWorkItem, true},
		{Event("unknown"), KindTask, false},
		{Event("unknown"), KindUnit, false},
		{Event("unknown"), KindWorkItem, false},
		{Event("unknown"), Kind("unknown"), false},
	}
	for _, tc := range cases {
		if got := tc.event.AppliesTo(tc.kind); got != tc.want {
			t.Errorf("%q.AppliesTo(%q) = %v, want %v", tc.event, tc.kind, got, tc.want)
		}
	}

	events := []Event{
		EventCreated, EventDispatched, EventReplanned, EventStarted,
		EventSubmitted, EventReturned, EventApproved, EventBoarded,
		EventUnboarded, EventLanded, EventCompleted, EventWithdrawn,
		EventReopened,
	}
	for _, event := range events {
		if event.AppliesTo(Kind("unknown")) {
			t.Errorf("%q.AppliesTo(%q) = true, want false", event, Kind("unknown"))
		}
	}
}

// TestEveryEventConstantHasLabelAndAppliesTo checks that every Event constant
// declared in types.go is handled by Label and AppliesTo and has a display
// label and an applicable item kind.
func TestEveryEventConstantHasLabelAndAppliesTo(t *testing.T) {
	constants := eventConstants(t)
	if len(constants) == 0 {
		t.Fatal("no Event constants found in types.go")
	}
	labelCases := eventMethodCases(t, "Label")
	appliesCases := eventMethodCases(t, "AppliesTo")

	names := make([]string, 0, len(constants))
	for name := range constants {
		names = append(names, name)
	}
	slices.Sort(names)

	kinds := []Kind{KindTask, KindUnit, KindWorkItem}
	for _, name := range names {
		value := constants[name]
		event := Event(value)
		if !labelCases[name] {
			t.Errorf("%s is not handled by Event.Label", name)
		}
		if !appliesCases[name] {
			t.Errorf("%s is not handled by Event.AppliesTo", name)
		}
		if got := event.Label(); got == "" || got == value {
			t.Errorf("%s: Label() = %q, want a display label", name, got)
		}
		applies := false
		for _, kind := range kinds {
			if event.AppliesTo(kind) {
				applies = true
				break
			}
		}
		if !applies {
			t.Errorf("%s: AppliesTo is false for every item kind", name)
		}
	}
}

func eventConstants(t *testing.T) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "types.go", nil, 0)
	if err != nil {
		t.Fatalf("parse types.go: %v", err)
	}
	constants := make(map[string]string)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			valueSpec, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			typ, ok := valueSpec.Type.(*ast.Ident)
			if !ok || typ.Name != "Event" {
				continue
			}
			if len(valueSpec.Names) != len(valueSpec.Values) {
				t.Fatalf("Event constant declaration has %d names and %d values", len(valueSpec.Names), len(valueSpec.Values))
			}
			for i, name := range valueSpec.Names {
				lit, ok := valueSpec.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("Event constant %s has no string literal value", name.Name)
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("unquote Event constant %s: %v", name.Name, err)
				}
				constants[name.Name] = value
			}
		}
	}
	return constants
}

func eventMethodCases(t *testing.T, method string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "events.go", nil, 0)
	if err != nil {
		t.Fatalf("parse events.go: %v", err)
	}
	cases := make(map[string]bool)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != method || fn.Recv == nil || len(fn.Recv.List) == 0 {
			continue
		}
		recv := fn.Recv.List[0].Type
		if star, isStar := recv.(*ast.StarExpr); isStar {
			recv = star.X
		}
		ident, ok := recv.(*ast.Ident)
		if !ok || ident.Name != "Event" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			sw, ok := n.(*ast.SwitchStmt)
			if !ok {
				return true
			}
			tag, ok := sw.Tag.(*ast.Ident)
			if !ok || tag.Name != "e" {
				return true
			}
			for _, stmt := range sw.Body.List {
				clause, ok := stmt.(*ast.CaseClause)
				if !ok {
					continue
				}
				for _, expr := range clause.List {
					if id, ok := expr.(*ast.Ident); ok {
						cases[id.Name] = true
					}
				}
			}
			return true
		})
	}
	return cases
}

// TestSameCommit checks full matches, abbreviations, substrings, divergent prefixes, and empty inputs.
func TestSameCommit(t *testing.T) {
	cases := []struct {
		name string
		a    string
		b    string
		want bool
	}{
		{"identical", "0123456789abcdef", "0123456789abcdef", true},
		{"first abbreviated", "0123456789abcdef", "012345", true},
		{"second abbreviated", "012345", "0123456789abcdef", true},
		{"same prefix different", "0123456789abcdef", "0123456789abcdee", false},
		{"substring not prefix", "234567", "0123456789abcdef", false},
		{"second substring not prefix", "0123456789abcdef", "234567", false},
		{"first empty", "", "012345", false},
		{"second empty", "012345", "", false},
		{"both empty", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SameCommit(tc.a, tc.b); got != tc.want {
				t.Errorf("SameCommit(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}
