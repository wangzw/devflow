package ledger

import (
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

const (
	rulesTestSessionA session.SessionID = 201
	rulesTestSessionB session.SessionID = 202
)

func rulesTestTime(minute int) time.Time {
	return time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
}

func rulesTestEvent(id EventID, minute int, ev Event) bookEvent {
	return bookEvent{ID: id, At: rulesTestTime(minute), By: rulesTestSessionA, Event: ev}
}

func rulesTestSetField(f recordFields, field, value string) recordFields {
	switch field {
	case "assignee":
		f.Assignee = value
	case "commit":
		f.Commit = value
	case "base":
		f.Base = value
	case "branch":
		f.Branch = value
	case "note":
		f.Note = value
	}
	return f
}

func rulesTestCheckInvalid(t *testing.T, name string, f recordFields) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		err := checkEventFields(f)
		if err == nil {
			t.Fatalf("checkEventFields(%+v) = nil, want invalid-argument", f)
		}
		code, ok := apperr.CodeOf(err)
		if !ok || code != apperr.InvalidArgument {
			t.Fatalf("checkEventFields(%+v) = %v (code %q, %v), want invalid-argument", f, err, code, ok)
		}
	})
}

func rulesTestCheckValid(t *testing.T, name string, f recordFields) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		if err := checkEventFields(f); err != nil {
			t.Errorf("checkEventFields(%+v) = %v, want nil", f, err)
		}
	})
}

// TestRecordRulesCheckEventFields checks each row of the record event field
// table, including missing required fields, disallowed fields and blank text.
func TestRecordRulesCheckEventFields(t *testing.T) {
	t.Parallel()

	fieldNames := []string{"assignee", "commit", "base", "branch", "note"}
	type eventCase struct {
		name     string
		base     recordFields
		required []string
		either   []string
		allowed  []string
	}
	cases := []eventCase{
		{
			name:     "dispatched",
			base:     recordFields{Event: EventDispatched, Assignee: "engineer-1"},
			required: []string{"assignee"},
			allowed:  []string{"assignee", "note"},
		},
		{
			name:     "replanned",
			base:     recordFields{Event: EventReplanned, Note: "change the plan"},
			required: []string{"note"},
			allowed:  []string{"note"},
		},
		{
			name:    "started",
			base:    recordFields{Event: EventStarted},
			allowed: []string{"branch", "note"},
		},
		{
			name:    "submitted",
			base:    recordFields{Event: EventSubmitted, Commit: "abcdef1"},
			either:  []string{"commit", "note"},
			allowed: []string{"commit", "note", "base"},
		},
		{
			name:     "returned",
			base:     recordFields{Event: EventReturned, Note: "fix the tests"},
			required: []string{"note"},
			allowed:  []string{"commit", "note"},
		},
		{
			name:    "approved",
			base:    recordFields{Event: EventApproved},
			allowed: []string{"commit", "note"},
		},
		{
			name: "boarded",
			base: recordFields{
				Event:  EventBoarded,
				Branch: "feature/x",
				Commit: "abcdef1",
				Base:   "1234567",
			},
			required: []string{"branch", "commit", "base"},
			allowed:  []string{"branch", "commit", "base", "note"},
		},
		{
			name:     "unboarded",
			base:     recordFields{Event: EventUnboarded, Note: "left the train"},
			required: []string{"note"},
			allowed:  []string{"note"},
		},
		{
			name:     "landed",
			base:     recordFields{Event: EventLanded, Commit: "abcdef1"},
			required: []string{"commit"},
			allowed:  []string{"commit", "base", "note"},
		},
		{
			name:    "completed",
			base:    recordFields{Event: EventCompleted},
			allowed: []string{"note"},
		},
		{
			name:     "withdrawn",
			base:     recordFields{Event: EventWithdrawn, Note: "stop work"},
			required: []string{"note"},
			allowed:  []string{"note"},
		},
		{
			name:     "reopened",
			base:     recordFields{Event: EventReopened, Note: "resume work"},
			required: []string{"note"},
			allowed:  []string{"note"},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rulesTestCheckValid(t, "minimal", tc.base)
			if tc.name == "submitted" {
				rulesTestCheckValid(t, "note only", recordFields{Event: EventSubmitted, Note: "no commit"})
				rulesTestCheckValid(t, "commit and note", recordFields{Event: EventSubmitted, Commit: "abcdef1", Note: "with commit"})
				rulesTestCheckValid(t, "commit and base", recordFields{Event: EventSubmitted, Commit: "abcdef1", Base: "1234567"})
				rulesTestCheckInvalid(t, "base without commit", recordFields{Event: EventSubmitted, Note: "no commit", Base: "1234567"})
				rulesTestCheckValid(t, "blank base without commit", recordFields{Event: EventSubmitted, Note: "no commit", Base: " \t"})
			}

			for _, field := range tc.required {
				for _, blank := range []struct {
					name  string
					value string
				}{
					{"empty", ""},
					{"space", " "},
					{"tabs", "\t\n"},
				} {
					f := rulesTestSetField(tc.base, field, blank.value)
					rulesTestCheckInvalid(t, "missing "+field+" "+blank.name, f)
				}
			}
			if len(tc.either) > 0 {
				f := tc.base
				for _, field := range tc.either {
					f = rulesTestSetField(f, field, "")
				}
				rulesTestCheckInvalid(t, "missing all either", f)
				f = tc.base
				for _, field := range tc.either {
					f = rulesTestSetField(f, field, "  ")
				}
				rulesTestCheckInvalid(t, "blank all either", f)
				for _, present := range tc.either {
					f = tc.base
					for _, field := range tc.either {
						f = rulesTestSetField(f, field, "")
						if field == present {
							f = rulesTestSetField(f, field, "value")
						}
					}
					rulesTestCheckValid(t, "either "+present, f)
				}
			}

			for _, field := range tc.allowed {
				f := rulesTestSetField(tc.base, field, "value")
				rulesTestCheckValid(t, "allowed "+field, f)
			}
			for _, field := range fieldNames {
				if containsString(tc.allowed, field) {
					continue
				}
				rulesTestCheckInvalid(t, "disallowed "+field, rulesTestSetField(tc.base, field, "value"))
				rulesTestCheckValid(t, "blank "+field, rulesTestSetField(tc.base, field, " \t\n"))
			}
		})
	}

	t.Run("created", func(t *testing.T) {
		rulesTestCheckInvalid(t, "empty", recordFields{Event: EventCreated})
		rulesTestCheckInvalid(t, "with fields", recordFields{Event: EventCreated, Note: "x"})
	})
	t.Run("unknown", func(t *testing.T) {
		rulesTestCheckInvalid(t, "empty event", recordFields{})
		rulesTestCheckInvalid(t, "named", recordFields{Event: Event("unknown")})
		rulesTestCheckInvalid(t, "whitespace event", recordFields{Event: Event("   ")})
	})
}

// TestRecordRulesDuplicateOfSameEvent checks equal and differing event fields,
// including abbreviated commits and blank text.
func TestRecordRulesDuplicateOfSameEvent(t *testing.T) {
	t.Parallel()

	stored := bookEvent{
		ID:       2,
		At:       rulesTestTime(1),
		By:       rulesTestSessionA,
		Event:    EventStarted,
		Commit:   "abcdef1234567890",
		Base:     "1234567890abcdef",
		Branch:   "feature/x",
		Assignee: rulesTestSessionB,
		Note:     "work done",
	}
	events := []bookEvent{
		rulesTestEvent(1, 0, EventCreated),
		stored,
	}
	same := bookEvent{
		ID:       3,
		At:       rulesTestTime(2),
		By:       rulesTestSessionB,
		Event:    stored.Event,
		Commit:   stored.Commit,
		Base:     stored.Base,
		Branch:   stored.Branch,
		Assignee: stored.Assignee,
		Note:     stored.Note,
	}
	if id, ok := duplicateOf(events, 0, same); !ok || id != stored.ID {
		t.Fatalf("duplicateOf(same) = (%d, %v), want (%d, true)", id, ok, stored.ID)
	}

	cases := []struct {
		name   string
		change func(*bookEvent)
	}{
		{"commit", func(e *bookEvent) { e.Commit = "0bcdef1234567890" }},
		{"base", func(e *bookEvent) { e.Base = "0234567890abcdef" }},
		{"branch", func(e *bookEvent) { e.Branch = "feature/y" }},
		{"assignee", func(e *bookEvent) { e.Assignee = rulesTestSessionA }},
		{"note", func(e *bookEvent) { e.Note = "other" }},
	}
	for _, tc := range cases {
		e := same
		tc.change(&e)
		if id, ok := duplicateOf(events, 0, e); ok || id != 0 {
			t.Errorf("duplicateOf(%s different) = (%d, %v), want (0, false)", tc.name, id, ok)
		}
	}

	short := same
	short.Commit = "abcdef1"
	short.Base = "1234567"
	if id, ok := duplicateOf(events, 0, short); !ok || id != stored.ID {
		t.Errorf("duplicateOf(abbreviated commits) = (%d, %v), want (%d, true)", id, ok, stored.ID)
	}
	sameShort := same
	sameShort.Commit = "abcdef1234"
	sameShort.Base = "1234567890"
	if id, ok := duplicateOf(events, 0, sameShort); !ok || id != stored.ID {
		t.Errorf("duplicateOf(longer prefixes) = (%d, %v), want (%d, true)", id, ok, stored.ID)
	}

	emptyStored := bookEvent{
		ID:    2,
		At:    rulesTestTime(1),
		By:    rulesTestSessionA,
		Event: EventSubmitted,
	}
	emptyEvents := []bookEvent{rulesTestEvent(1, 0, EventCreated), emptyStored}
	if id, ok := duplicateOf(emptyEvents, 0, bookEvent{Event: EventSubmitted}); !ok || id != emptyStored.ID {
		t.Errorf("duplicateOf(both commits empty) = (%d, %v), want (%d, true)", id, ok, emptyStored.ID)
	}
	if id, ok := duplicateOf(emptyEvents, 0, bookEvent{Event: EventSubmitted, Commit: "abcdef1"}); ok || id != 0 {
		t.Errorf("duplicateOf(one commit empty) = (%d, %v), want (0, false)", id, ok)
	}
	if id, ok := duplicateOf(events, 0, bookEvent{Event: EventStarted, Commit: stored.Commit, Base: ""}); ok || id != 0 {
		t.Errorf("duplicateOf(one base empty) = (%d, %v), want (0, false)", id, ok)
	}

	ignored := same
	ignored.At = rulesTestTime(30)
	ignored.By = rulesTestSessionA
	if id, ok := duplicateOf(events, 0, ignored); !ok || id != stored.ID {
		t.Errorf("duplicateOf(other time and session) = (%d, %v), want (%d, true)", id, ok, stored.ID)
	}

	blankStored := stored
	blankStored.Branch = "  "
	blankStored.Note = "\t"
	blankEvents := []bookEvent{rulesTestEvent(1, 0, EventCreated), blankStored}
	blankNew := bookEvent{Event: stored.Event, Commit: stored.Commit, Base: stored.Base, Assignee: stored.Assignee}
	if id, ok := duplicateOf(blankEvents, 0, blankNew); !ok || id != blankStored.ID {
		t.Errorf("duplicateOf(blank text vs empty) = (%d, %v), want (%d, true)", id, ok, blankStored.ID)
	}
}

// TestRecordRulesDuplicateOfRange checks where the duplicate search stops:
// re-dispatches, returns, service landings, deleted events and backfilled events.
func TestRecordRulesDuplicateOfRange(t *testing.T) {
	t.Parallel()

	t.Run("redispatch cycle", func(t *testing.T) {
		events := []bookEvent{
			rulesTestEvent(1, 0, EventCreated),
			{ID: 2, At: rulesTestTime(1), By: rulesTestSessionA, Event: EventDispatched, Assignee: rulesTestSessionA},
			{ID: 3, At: rulesTestTime(2), By: rulesTestSessionA, Event: EventDispatched, Assignee: rulesTestSessionB},
		}
		if id, ok := duplicateOf(events, 0, bookEvent{Event: EventDispatched, Assignee: rulesTestSessionA}); ok || id != 0 {
			t.Errorf("third dispatch to engineer-1 = (%d, %v), want (0, false)", id, ok)
		}
		if id, ok := duplicateOf(events, 0, bookEvent{Event: EventDispatched, Assignee: rulesTestSessionB}); !ok || id != 3 {
			t.Errorf("retry dispatch to engineer-2 = (%d, %v), want (3, true)", id, ok)
		}
		events = append(events, bookEvent{
			ID: 4, At: rulesTestTime(3), By: rulesTestSessionA, Event: EventDispatched, Assignee: rulesTestSessionA,
		})
		if id, ok := duplicateOf(events, 0, bookEvent{Event: EventDispatched, Assignee: rulesTestSessionA}); !ok || id != 4 {
			t.Errorf("retry fourth dispatch = (%d, %v), want (4, true)", id, ok)
		}
		if id, ok := duplicateOf(events, 0, bookEvent{Event: EventDispatched, Assignee: rulesTestSessionB}); ok || id != 0 {
			t.Errorf("dispatch to engineer-2 after fourth dispatch = (%d, %v), want (0, false)", id, ok)
		}
	})

	t.Run("returned then resubmitted", func(t *testing.T) {
		events := []bookEvent{
			rulesTestEvent(1, 0, EventCreated),
			rulesTestEvent(2, 1, EventStarted),
			{ID: 3, At: rulesTestTime(2), By: rulesTestSessionA, Event: EventSubmitted, Commit: "abcdef1"},
			{ID: 4, At: rulesTestTime(3), By: rulesTestSessionA, Event: EventReturned, Note: "fix"},
		}
		if id, ok := duplicateOf(events, 0, bookEvent{Event: EventSubmitted, Commit: "abcdef1"}); ok || id != 0 {
			t.Errorf("resubmit after return = (%d, %v), want (0, false)", id, ok)
		}
	})

	t.Run("non-status-changing event does not stop", func(t *testing.T) {
		events := []bookEvent{
			rulesTestEvent(1, 0, EventCreated),
			{ID: 2, At: rulesTestTime(1), By: rulesTestSessionA, Event: EventSubmitted, Commit: "abcdef1"},
			{ID: 3, At: rulesTestTime(2), By: rulesTestSessionA, Event: EventReplanned, Note: "replan"},
		}
		if id, ok := duplicateOf(events, 0, bookEvent{Event: EventSubmitted, Commit: "abcdef1"}); !ok || id != 2 {
			t.Errorf("duplicate across replanned = (%d, %v), want (2, true)", id, ok)
		}
	})

	t.Run("service landing is crossed", func(t *testing.T) {
		boarded := bookEvent{
			ID:     2,
			At:     rulesTestTime(1),
			By:     rulesTestSessionA,
			Event:  EventBoarded,
			Branch: "feature/x",
			Commit: "abcdef1",
			Base:   "1234567",
		}
		events := []bookEvent{
			rulesTestEvent(1, 0, EventCreated),
			boarded,
			{ID: 3, At: rulesTestTime(2), By: 0, Event: EventLanded, Commit: "abcdef1"},
		}
		retry := bookEvent{Event: EventBoarded, Branch: boarded.Branch, Commit: boarded.Commit, Base: boarded.Base}
		if id, ok := duplicateOf(events, 0, retry); !ok || id != boarded.ID {
			t.Errorf("retry boarded across service landed = (%d, %v), want (%d, true)", id, ok, boarded.ID)
		}
	})

	t.Run("deleted events do not participate", func(t *testing.T) {
		events := []bookEvent{
			rulesTestEvent(1, 0, EventCreated),
			{ID: 2, At: rulesTestTime(1), By: rulesTestSessionA, Event: EventDispatched, Assignee: rulesTestSessionA, Deleted: true},
		}
		if id, ok := duplicateOf(events, 0, bookEvent{Event: EventDispatched, Assignee: rulesTestSessionA}); ok || id != 0 {
			t.Errorf("dispatched after deleting the same event = (%d, %v), want (0, false)", id, ok)
		}

		events = []bookEvent{
			rulesTestEvent(1, 0, EventCreated),
			{ID: 2, At: rulesTestTime(1), By: rulesTestSessionA, Event: EventDispatched, Assignee: rulesTestSessionA},
			{ID: 3, At: rulesTestTime(2), By: rulesTestSessionA, Event: EventDispatched, Assignee: rulesTestSessionB, Deleted: true},
		}
		if id, ok := duplicateOf(events, 0, bookEvent{Event: EventDispatched, Assignee: rulesTestSessionA}); !ok || id != 2 {
			t.Errorf("duplicate across deleted dispatch = (%d, %v), want (2, true)", id, ok)
		}

		events = []bookEvent{
			rulesTestEvent(1, 0, EventCreated),
			{ID: 2, At: rulesTestTime(1), By: rulesTestSessionA, Event: EventSubmitted, Commit: "abcdef1"},
			{ID: 3, At: rulesTestTime(2), By: rulesTestSessionA, Event: EventReturned, Note: "fix", Deleted: true},
		}
		if id, ok := duplicateOf(events, 0, bookEvent{Event: EventSubmitted, Commit: "abcdef1"}); !ok || id != 2 {
			t.Errorf("duplicate across deleted return = (%d, %v), want (2, true)", id, ok)
		}
	})

	t.Run("backfilled duplicate", func(t *testing.T) {
		approved := bookEvent{
			ID:         4,
			At:         rulesTestTime(2),
			By:         rulesTestSessionA,
			Event:      EventApproved,
			Commit:     "abcdef1",
			Backfilled: true,
		}
		events := []bookEvent{
			rulesTestEvent(1, 0, EventCreated),
			rulesTestEvent(2, 1, EventStarted),
			approved,
			{ID: 3, At: rulesTestTime(3), By: rulesTestSessionA, Event: EventSubmitted, Commit: "abcdef1"},
		}
		retry := bookEvent{Event: EventApproved, Commit: approved.Commit, Backfilled: true}
		if id, ok := duplicateOf(events, 3, retry); !ok || id != approved.ID {
			t.Errorf("retry backfilled approved = (%d, %v), want (%d, true)", id, ok, approved.ID)
		}
		if id, ok := duplicateOf(events, 3, bookEvent{Event: EventApproved, Commit: "0bcdef1", Backfilled: true}); ok || id != 0 {
			t.Errorf("different backfilled approved = (%d, %v), want (0, false)", id, ok)
		}
		if id, ok := duplicateOf(events, 1, retry); ok || id != 0 {
			t.Errorf("backfill before first event = (%d, %v), want (0, false)", id, ok)
		}
		if id, ok := duplicateOf(events, 99, retry); ok || id != 0 {
			t.Errorf("backfill before missing event = (%d, %v), want (0, false)", id, ok)
		}
	})

	t.Run("backfill range stops at session status change", func(t *testing.T) {
		events := []bookEvent{
			rulesTestEvent(1, 0, EventCreated),
			rulesTestEvent(2, 1, EventStarted),
			{ID: 3, At: rulesTestTime(2), By: rulesTestSessionA, Event: EventApproved, Commit: "abcdef1"},
			{ID: 4, At: rulesTestTime(3), By: rulesTestSessionA, Event: EventReturned, Note: "fix"},
			{ID: 5, At: rulesTestTime(4), By: rulesTestSessionA, Event: EventReplanned, Note: "replan"},
		}
		retry := bookEvent{Event: EventApproved, Commit: "abcdef1", Backfilled: true}
		if id, ok := duplicateOf(events, 5, retry); ok || id != 0 {
			t.Errorf("backfill across returned = (%d, %v), want (0, false)", id, ok)
		}
	})
}
