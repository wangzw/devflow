package notify

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type issueRegistrationFixture struct {
	db  *gorm.DB
	led *fakeLedger
}

func newIssueRegistrationFixture(t *testing.T) *issueRegistrationFixture {
	t.Helper()
	return &issueRegistrationFixture{db: dbtest.Open(t, Module(Options{})), led: &fakeLedger{}}
}

func (f *issueRegistrationFixture) register(t *testing.T, project external.ProjectID, issue int) (ledger.Item, bool, error) {
	t.Helper()
	f.led.resetHandles()
	var item ledger.Item
	var ok bool
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var callErr error
		item, ok, callErr = issueRegistration(tx, f.led, project, issue)
		for _, call := range f.led.handlesSnapshot() {
			requireCallerTransaction(t, "ledger."+call.method, call.handle, tx)
		}
		return callErr
	})
	return item, ok, err
}

func mustChangeJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding change data: %v", err)
	}
	return raw
}

func createdIssueChange(t *testing.T, seq int64, project external.ProjectID, issue *int) ledger.Change {
	t.Helper()
	return ledger.Change{
		Seq:     seq,
		Project: project,
		Kind:    ledger.ChangeEvent,
		Data: mustChangeJSON(t, ledger.EventData{
			Event: ledger.EventCreated,
			Item:  &ledger.ItemSnapshot{Issue: issue},
		}),
	}
}

func itemUpdatedIssueChange(t *testing.T, seq int64, project external.ProjectID, issue json.RawMessage) ledger.Change {
	t.Helper()
	return ledger.Change{
		Seq:     seq,
		Project: project,
		Kind:    ledger.ChangeItemUpdated,
		Data: mustChangeJSON(t, ledger.ItemUpdatedData{
			Fields: []string{"issue"},
			After:  map[string]json.RawMessage{"issue": issue},
		}),
	}
}

func itemUpdatedTitleChange(t *testing.T, seq int64, project external.ProjectID) ledger.Change {
	t.Helper()
	return ledger.Change{
		Seq:     seq,
		Project: project,
		Kind:    ledger.ChangeItemUpdated,
		Data: mustChangeJSON(t, ledger.ItemUpdatedData{
			Fields: []string{"title"},
			After:  map[string]json.RawMessage{"title": json.RawMessage(`"new title"`)},
		}),
	}
}

func unrelatedLedgerChange(seq int64, project external.ProjectID) ledger.Change {
	return ledger.Change{Seq: seq, Project: project, Kind: ledger.ChangeAgentLinked}
}

func seedShelvedLedger(t *testing.T, db *gorm.DB, seq int64) {
	t.Helper()
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	if err := insertShelved(db, ShelvedChange{
		Source:        streamLedger,
		Seq:           seq,
		Attempts:      1,
		LastError:     "failed",
		FirstFailedAt: at,
		LastFailedAt:  at,
	}); err != nil {
		t.Fatalf("insert shelved ledger change: %v", err)
	}
}

func TestIssueRegistrationPendingBindingChanges(t *testing.T) {
	t.Parallel()
	issue := 41
	cases := []struct {
		name   string
		change func(*testing.T) ledger.Change
	}{
		{"created", func(t *testing.T) ledger.Change { return createdIssueChange(t, 12, 1, &issue) }},
		{"item-updated", func(t *testing.T) ledger.Change { return itemUpdatedIssueChange(t, 12, 1, json.RawMessage("41")) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newIssueRegistrationFixture(t)
			want := ledger.Item{ID: 9001, Project: 1, Issue: 41}
			f.led.putByIssue(1, 41, want)
			f.led.putChange(unrelatedLedgerChange(11, 1))
			f.led.putChange(tc.change(t))
			if err := writePosition(f.db, streamLedger, 10); err != nil {
				t.Fatalf("write ledger position: %v", err)
			}

			item, ok, err := f.register(t, 1, 41)
			if err != nil {
				t.Fatalf("issueRegistration: %v", err)
			}
			if ok || item.ID != 0 {
				t.Fatalf("issueRegistration = %+v, %v, want unregistered", item, ok)
			}
			if got := f.led.byIssueCount(); got != 0 {
				t.Errorf("ByIssue calls while a binding change is pending = %d, want 0", got)
			}

			if err := writePosition(f.db, streamLedger, 12); err != nil {
				t.Fatalf("advance ledger position: %v", err)
			}
			item, ok, err = f.register(t, 1, 41)
			if err != nil {
				t.Fatalf("issueRegistration after position advance: %v", err)
			}
			if !ok || item != want {
				t.Fatalf("issueRegistration after position advance = %+v, %v, want %+v, true", item, ok, want)
			}
			if got := f.led.byIssueCount(); got != 1 {
				t.Errorf("ByIssue calls after position advance = %d, want 1", got)
			}
		})
	}
}

func TestIssueRegistrationShelvedLedgerChanges(t *testing.T) {
	t.Parallel()
	t.Run("binding shelved change blocks", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		issue := 41
		f.led.putByIssue(1, 41, ledger.Item{ID: 9001, Project: 1, Issue: 41})
		f.led.putChange(createdIssueChange(t, 12, 1, &issue))
		if err := writePosition(f.db, streamLedger, 12); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}
		seedShelvedLedger(t, f.db, 12)

		item, ok, err := f.register(t, 1, 41)
		if err != nil {
			t.Fatalf("issueRegistration: %v", err)
		}
		if ok || item.ID != 0 {
			t.Fatalf("issueRegistration = %+v, %v, want unregistered", item, ok)
		}
		if got := f.led.byIssueCount(); got != 0 {
			t.Errorf("ByIssue calls while a binding change is shelved = %d, want 0", got)
		}
	})

	t.Run("unrelated shelved change does not block", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		f.led.putByIssue(1, 41, ledger.Item{ID: 9001, Project: 1, Issue: 41})
		f.led.putChange(itemUpdatedTitleChange(t, 12, 1))
		if err := writePosition(f.db, streamLedger, 12); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}
		seedShelvedLedger(t, f.db, 12)

		item, ok, err := f.register(t, 1, 41)
		if err != nil {
			t.Fatalf("issueRegistration: %v", err)
		}
		if !ok || item.ID != 9001 {
			t.Fatalf("issueRegistration = %+v, %v, want registered item 9001", item, ok)
		}
	})

	t.Run("shelved external change is ignored", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		issue := 41
		f.led.putByIssue(1, 41, ledger.Item{ID: 9001, Project: 1, Issue: 41})
		f.led.putChange(createdIssueChange(t, 12, 1, &issue))
		if err := writePosition(f.db, streamLedger, 12); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}
		if err := insertShelved(f.db, ShelvedChange{
			Source:        streamExternal,
			Seq:           12,
			Attempts:      1,
			LastError:     "failed",
			FirstFailedAt: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC),
			LastFailedAt:  time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC),
		}); err != nil {
			t.Fatalf("insert shelved external change: %v", err)
		}

		item, ok, err := f.register(t, 1, 41)
		if err != nil {
			t.Fatalf("issueRegistration: %v", err)
		}
		if !ok || item.ID != 9001 {
			t.Fatalf("issueRegistration = %+v, %v, want registered item 9001", item, ok)
		}
	})
}

func TestIssueRegistrationBindingForms(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		before json.RawMessage
	}{
		{"added from none", json.RawMessage("null")},
		{"changed to new issue", json.RawMessage("41")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newIssueRegistrationFixture(t)
			f.led.putByIssue(1, 41, ledger.Item{ID: 9001, Project: 1, Issue: 41})
			f.led.putByIssue(1, 42, ledger.Item{ID: 9002, Project: 1, Issue: 42})
			f.led.putChange(ledger.Change{
				Seq:     12,
				Project: 1,
				Kind:    ledger.ChangeItemUpdated,
				Data: mustChangeJSON(t, ledger.ItemUpdatedData{
					Fields: []string{"issue"},
					Before: map[string]json.RawMessage{"issue": tc.before},
					After:  map[string]json.RawMessage{"issue": json.RawMessage("42")},
				}),
			})
			if err := writePosition(f.db, streamLedger, 10); err != nil {
				t.Fatalf("write ledger position: %v", err)
			}

			item, ok, err := f.register(t, 1, 42)
			if err != nil {
				t.Fatalf("issueRegistration for new issue: %v", err)
			}
			if ok || item.ID != 0 {
				t.Fatalf("issueRegistration for new issue = %+v, %v, want unregistered", item, ok)
			}

			item, ok, err = f.register(t, 1, 41)
			if err != nil {
				t.Fatalf("issueRegistration for other issue: %v", err)
			}
			if !ok || item.ID != 9001 {
				t.Fatalf("issueRegistration for other issue = %+v, %v, want registered item 9001", item, ok)
			}
		})
	}

	t.Run("removal to null or zero is not binding", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			raw  json.RawMessage
		}{
			{"null", json.RawMessage("null")},
			{"zero", json.RawMessage("0")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newIssueRegistrationFixture(t)
				f.led.putByIssue(1, 41, ledger.Item{ID: 9001, Project: 1, Issue: 41})
				f.led.putChange(itemUpdatedIssueChange(t, 12, 1, tc.raw))
				if err := writePosition(f.db, streamLedger, 10); err != nil {
					t.Fatalf("write ledger position: %v", err)
				}

				item, ok, err := f.register(t, 1, 41)
				if err != nil {
					t.Fatalf("issueRegistration: %v", err)
				}
				if !ok || item.ID != 9001 {
					t.Fatalf("issueRegistration = %+v, %v, want registered item 9001", item, ok)
				}
			})
		}
	})

	t.Run("created without issue is not binding", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		f.led.putByIssue(1, 41, ledger.Item{ID: 9001, Project: 1, Issue: 41})
		f.led.putChange(createdIssueChange(t, 12, 1, nil))
		if err := writePosition(f.db, streamLedger, 10); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}

		item, ok, err := f.register(t, 1, 41)
		if err != nil {
			t.Fatalf("issueRegistration: %v", err)
		}
		if !ok || item.ID != 9001 {
			t.Fatalf("issueRegistration = %+v, %v, want registered item 9001", item, ok)
		}
	})
}

func TestIssueRegistrationBindingOfChange(t *testing.T) {
	t.Parallel()
	issue := 41
	cases := []struct {
		name    string
		change  ledger.Change
		want    issueBinding
		bound   bool
		wantErr bool
	}{
		{
			name:   "created with issue",
			change: createdIssueChange(t, 1, 2, &issue),
			want:   issueBinding{Project: 2, Issue: 41, Kind: string(ledger.EventCreated)},
			bound:  true,
		},
		{
			name:   "item-updated issue",
			change: itemUpdatedIssueChange(t, 1, 2, json.RawMessage("41")),
			want:   issueBinding{Project: 2, Issue: 41, Kind: ledger.ChangeItemUpdated},
			bound:  true,
		},
		{
			name:   "item-updated removes issue",
			change: itemUpdatedIssueChange(t, 1, 2, json.RawMessage("null")),
		},
		{
			name:   "item-updated zero issue",
			change: itemUpdatedIssueChange(t, 1, 2, json.RawMessage("0")),
		},
		{
			name:   "item-updated title",
			change: itemUpdatedTitleChange(t, 1, 2),
		},
		{
			name: "created without issue",
			change: ledger.Change{
				Seq:     1,
				Project: 2,
				Kind:    ledger.ChangeEvent,
				Data:    mustChangeJSON(t, ledger.EventData{Event: ledger.EventCreated, Item: &ledger.ItemSnapshot{}}),
			},
		},
		{
			name: "created without item snapshot",
			change: ledger.Change{
				Seq:     1,
				Project: 2,
				Kind:    ledger.ChangeEvent,
				Data:    mustChangeJSON(t, ledger.EventData{Event: ledger.EventCreated}),
			},
		},
		{
			name: "other event with issue snapshot",
			change: ledger.Change{
				Seq:     1,
				Project: 2,
				Kind:    ledger.ChangeEvent,
				Data:    mustChangeJSON(t, ledger.EventData{Event: ledger.EventStarted, Item: &ledger.ItemSnapshot{Issue: &issue}}),
			},
		},
		{
			name:   "other kind",
			change: unrelatedLedgerChange(1, 2),
		},
		{
			name: "malformed event data",
			change: ledger.Change{
				Seq:     1,
				Project: 2,
				Kind:    ledger.ChangeEvent,
				Data:    json.RawMessage(`{`),
			},
			wantErr: true,
		},
		{
			name: "malformed item-updated data",
			change: ledger.Change{
				Seq:     1,
				Project: 2,
				Kind:    ledger.ChangeItemUpdated,
				Data:    json.RawMessage(`{`),
			},
			wantErr: true,
		},
		{
			name: "malformed item-updated issue",
			change: ledger.Change{
				Seq:     1,
				Project: 2,
				Kind:    ledger.ChangeItemUpdated,
				Data:    mustChangeJSON(t, ledger.ItemUpdatedData{Fields: []string{"issue"}, After: map[string]json.RawMessage{"issue": json.RawMessage(`"41"`)}}),
			},
			wantErr: true,
		},
		{
			name: "null event data",
			change: ledger.Change{
				Seq:     1,
				Project: 2,
				Kind:    ledger.ChangeEvent,
				Data:    json.RawMessage(`null`),
			},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok, err := issueBindingOf(tc.change)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("issueBindingOf = %+v, %v, nil; want error", got, ok)
				}
				return
			}
			if err != nil {
				t.Fatalf("issueBindingOf: %v", err)
			}
			if ok != tc.bound || got != tc.want {
				t.Fatalf("issueBindingOf = %+v, %v, want %+v, %v", got, ok, tc.want, tc.bound)
			}
		})
	}
}

func TestIssueRegistrationNotRecordedAndErrors(t *testing.T) {
	t.Parallel()
	t.Run("not-recorded with pending removal is unregistered", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		f.led.putChange(itemUpdatedIssueChange(t, 12, 1, json.RawMessage("null")))
		if err := writePosition(f.db, streamLedger, 10); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}

		item, ok, err := f.register(t, 1, 41)
		if err != nil {
			t.Fatalf("issueRegistration: %v", err)
		}
		if ok || item.ID != 0 {
			t.Fatalf("issueRegistration = %+v, %v, want unregistered", item, ok)
		}
		if got := f.led.byIssueCount(); got != 1 {
			t.Errorf("ByIssue calls = %d, want 1", got)
		}
	})

	t.Run("ByIssue error propagates", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		f.led.setByIssueErr(errors.New("lookup failed"))
		item, ok, err := f.register(t, 1, 41)
		if err == nil || !strings.Contains(err.Error(), "lookup failed") {
			t.Fatalf("issueRegistration error = %v, want lookup failed", err)
		}
		if ok || item.ID != 0 {
			t.Fatalf("issueRegistration = %+v, %v, want unregistered on error", item, ok)
		}
	})

	t.Run("Changes error propagates", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		f.led.setChangesErr(errors.New("changes failed"))
		item, ok, err := f.register(t, 1, 41)
		if err == nil || !strings.Contains(err.Error(), "changes failed") {
			t.Fatalf("issueRegistration error = %v, want changes failed", err)
		}
		if ok || item.ID != 0 {
			t.Fatalf("issueRegistration = %+v, %v, want unregistered on error", item, ok)
		}
		if got := f.led.byIssueCount(); got != 0 {
			t.Errorf("ByIssue calls after Changes error = %d, want 0", got)
		}
	})

	t.Run("decode error in pending change propagates", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		f.led.putChange(ledger.Change{Seq: 11, Project: 1, Kind: ledger.ChangeEvent, Data: json.RawMessage(`{`)})
		if err := writePosition(f.db, streamLedger, 10); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}
		_, ok, err := f.register(t, 1, 41)
		if err == nil || !strings.Contains(err.Error(), "decode event change data") {
			t.Fatalf("issueRegistration error = %v, want decode event change data", err)
		}
		if ok {
			t.Fatal("issueRegistration reported registered after decode error")
		}
		if got := f.led.byIssueCount(); got != 0 {
			t.Errorf("ByIssue calls after decode error = %d, want 0", got)
		}
	})

	t.Run("shelved change missing sequence propagates", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		seedShelvedLedger(t, f.db, 13)
		if err := writePosition(f.db, streamLedger, 10); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}
		_, ok, err := f.register(t, 1, 41)
		if err == nil || !strings.Contains(err.Error(), "shelved ledger change 13 not found") {
			t.Fatalf("issueRegistration error = %v, want missing shelved change", err)
		}
		if ok {
			t.Fatal("issueRegistration reported registered after missing shelved change")
		}
	})

	t.Run("shelved change mismatched sequence propagates", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		f.led.putChange(unrelatedLedgerChange(14, 1))
		seedShelvedLedger(t, f.db, 13)
		if err := writePosition(f.db, streamLedger, 13); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}
		_, ok, err := f.register(t, 1, 41)
		if err == nil || !strings.Contains(err.Error(), "shelved ledger change 13 not found") {
			t.Fatalf("issueRegistration error = %v, want mismatched shelved change", err)
		}
		if ok {
			t.Fatal("issueRegistration reported registered after mismatched shelved change")
		}
	})

	t.Run("decode error in shelved change propagates", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		f.led.putChange(ledger.Change{Seq: 12, Project: 1, Kind: ledger.ChangeEvent, Data: json.RawMessage(`{`)})
		seedShelvedLedger(t, f.db, 12)
		if err := writePosition(f.db, streamLedger, 12); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}
		_, ok, err := f.register(t, 1, 41)
		if err == nil || !strings.Contains(err.Error(), "decode event change data") {
			t.Fatalf("issueRegistration error = %v, want decode event change data", err)
		}
		if ok {
			t.Fatal("issueRegistration reported registered after shelved decode error")
		}
	})

	t.Run("projects and issues are isolated", func(t *testing.T) {
		t.Parallel()
		f := newIssueRegistrationFixture(t)
		issue41, issue42 := 41, 42
		f.led.putByIssue(1, 41, ledger.Item{ID: 9001, Project: 1, Issue: 41})
		f.led.putChange(createdIssueChange(t, 11, 2, &issue41))
		f.led.putChange(createdIssueChange(t, 12, 1, &issue42))
		if err := writePosition(f.db, streamLedger, 10); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}

		item, ok, err := f.register(t, 1, 41)
		if err != nil {
			t.Fatalf("issueRegistration: %v", err)
		}
		if !ok || item.ID != 9001 {
			t.Fatalf("issueRegistration = %+v, %v, want registered item 9001", item, ok)
		}
	})
}

func TestIssueRegistrationPagination(t *testing.T) {
	t.Parallel()
	f := newIssueRegistrationFixture(t)
	f.led.putByIssue(1, 41, ledger.Item{ID: 9001, Project: 1, Issue: 41})
	for seq := int64(1); seq <= int64(ledgerChangesPage); seq++ {
		f.led.putChange(unrelatedLedgerChange(seq, 1))
	}
	issue := 41
	f.led.putChange(createdIssueChange(t, int64(ledgerChangesPage)+1, 1, &issue))

	item, ok, err := f.register(t, 1, 41)
	if err != nil {
		t.Fatalf("issueRegistration: %v", err)
	}
	if ok || item.ID != 0 {
		t.Fatalf("issueRegistration = %+v, %v, want unregistered", item, ok)
	}
	queries := f.led.changeQueries()
	if len(queries) < 2 {
		t.Fatalf("Changes calls = %d, want pagination across at least two pages", len(queries))
	}
	if queries[0].after != 0 || queries[0].limit != ledgerChangesPage {
		t.Errorf("first Changes query = %+v, want after 0 limit %d", queries[0], ledgerChangesPage)
	}
	if queries[1].after != ledgerChangesPage || queries[1].limit != ledgerChangesPage {
		t.Errorf("second Changes query = %+v, want after %d limit %d", queries[1], ledgerChangesPage, ledgerChangesPage)
	}
	if got := f.led.byIssueCount(); got != 0 {
		t.Errorf("ByIssue calls = %d, want 0", got)
	}
}

func TestIssueRegistrationReadOnly(t *testing.T) {
	t.Parallel()
	f := newIssueRegistrationFixture(t)
	issue := 41
	f.led.putByIssue(1, 41, ledger.Item{ID: 9001, Project: 1, Issue: 41})
	f.led.putChange(createdIssueChange(t, 11, 1, &issue))
	if err := writePosition(f.db, streamLedger, 10); err != nil {
		t.Fatalf("write ledger position: %v", err)
	}
	if err := writePosition(f.db, streamExternal, 20); err != nil {
		t.Fatalf("write external position: %v", err)
	}
	seedShelvedLedger(t, f.db, 12)
	before := dbtest.Dump(t, f.db)

	if _, ok, err := f.register(t, 1, 41); err != nil {
		t.Fatalf("issueRegistration: %v", err)
	} else if ok {
		t.Fatal("issueRegistration reported registered while a binding change is pending")
	}

	after := dbtest.Dump(t, f.db)
	if after != before {
		t.Fatalf("issueRegistration changed the database\nbefore:\n%s\nafter:\n%s", before, after)
	}
	var positions map[string]int64
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		positions, err = readPositions(tx)
		return err
	}); err != nil {
		t.Fatalf("read positions: %v", err)
	}
	if positions[streamLedger] != 10 || positions[streamExternal] != 20 {
		t.Fatalf("positions after issueRegistration = %v, want ledger 10 external 20", positions)
	}
}
