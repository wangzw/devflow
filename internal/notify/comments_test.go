package notify

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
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

func seedShelvedExternal(t *testing.T, db *gorm.DB, seq int64, project external.ProjectID) {
	t.Helper()
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	if err := insertShelved(db, ShelvedChange{
		Project:       project,
		Source:        streamExternal,
		Seq:           seq,
		Attempts:      1,
		LastError:     "failed",
		FirstFailedAt: at,
		LastFailedAt:  at,
	}); err != nil {
		t.Fatalf("insert shelved external change %d: %v", seq, err)
	}
}

func storedIssueMarks(t *testing.T, db *gorm.DB) map[issueKey]int64 {
	t.Helper()
	var rows []struct {
		ProjectID int64 `gorm:"column:project_id"`
		Issue     int   `gorm:"column:issue"`
		Seq       int64 `gorm:"column:seq"`
	}
	if err := db.Raw("SELECT project_id, issue, seq FROM notify_issue_marks").Scan(&rows).Error; err != nil {
		t.Fatalf("read notify_issue_marks: %v", err)
	}
	out := make(map[issueKey]int64, len(rows))
	for _, row := range rows {
		out[issueKey{project: external.ProjectID(row.ProjectID), number: row.Issue}] = row.Seq
	}
	return out
}

func requireIssueMark(t *testing.T, db *gorm.DB, project external.ProjectID, issue int, want int64) {
	t.Helper()
	marks := storedIssueMarks(t, db)
	got, ok := marks[issueKey{project: project, number: issue}]
	if !ok || got != want {
		t.Fatalf("issue mark (%d,%d) = %d (present %v), want %d", project, issue, got, ok, want)
	}
}

func requireNoIssueMark(t *testing.T, db *gorm.DB, project external.ProjectID, issue int) {
	t.Helper()
	if got, ok := storedIssueMarks(t, db)[issueKey{project: project, number: issue}]; ok {
		t.Fatalf("issue mark (%d,%d) = %d, want absent", project, issue, got)
	}
}

func (f *handleFixture) requireNoticesNoPositions(t *testing.T, want ...expectedNotice) {
	t.Helper()
	rows := f.storedNotices(t)
	if len(rows) != len(want) {
		t.Fatalf("notification count = %d, want %d: %+v", len(rows), len(want), rows)
	}
	for i, expected := range want {
		row := rows[i]
		if row.Number != int64(i+1) {
			t.Errorf("notification %d number = %d, want %d", i, row.Number, i+1)
		}
		if row.ProjectID != int64(expected.Project) {
			t.Errorf("notification %d project_id = %d, want %d", row.Number, row.ProjectID, expected.Project)
		}
		if row.ItemID != int64(expected.Item) {
			t.Errorf("notification %d item_id = %d, want %d", row.Number, row.ItemID, expected.Item)
		}
		if row.Event != expected.Event {
			t.Errorf("notification %d event = %q, want %q", row.Number, row.Event, expected.Event)
		}
		if !row.At.Equal(expected.At.UTC()) {
			t.Errorf("notification %d at = %v, want %v", row.Number, row.At, expected.At.UTC())
		}
		if row.Text != expected.Text {
			t.Errorf("notification %d text = %q, want %q", row.Number, row.Text, expected.Text)
		}
		if row.Data != expected.Data {
			t.Errorf("notification %d data = %s, want %s", row.Number, row.Data, expected.Data)
		}
		if !row.CreatedAt.Equal(f.clock.Now().UTC()) {
			t.Errorf("notification %d created_at = %v, want %v", row.Number, row.CreatedAt, f.clock.Now().UTC())
		}
		if got := f.recipientsOf(t, row.Number); !slices.Equal(got, expected.Recipients) {
			t.Errorf("notification %d recipients = %v, want %v", row.Number, got, expected.Recipients)
		}
	}
}

func externalCommentChange(t *testing.T, seq int64, project external.ProjectID, issue int, at time.Time) external.Change {
	t.Helper()
	return external.Change{
		Seq: seq, ProjectID: project, Kind: external.ChangeIssueComment, At: at,
		Data: mustChangeJSON(t, external.IssueCommentData{
			Issue: issue, CommentID: seq, Author: "user", Body: "comment body", URL: "https://example.test/comment",
		}),
	}
}

func TestIssueCommentMarkAdvance(t *testing.T) {
	t.Parallel()
	t.Run("writes increasing target only", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		if err := advanceIssueMark(f.db, f.ext, 2, 41, 0, 0); err != nil {
			t.Fatalf("advanceIssueMark zero: %v", err)
		}
		requireNoIssueMark(t, f.db, 2, 41)
		if err := advanceIssueMark(f.db, f.ext, 2, 41, 5, 0); err != nil {
			t.Fatalf("advanceIssueMark 5: %v", err)
		}
		requireIssueMark(t, f.db, 2, 41, 5)
		if err := advanceIssueMark(f.db, f.ext, 2, 41, 3, 0); err != nil {
			t.Fatalf("advanceIssueMark 3: %v", err)
		}
		requireIssueMark(t, f.db, 2, 41, 5)
		if err := advanceIssueMark(f.db, f.ext, 2, 41, 7, 0); err != nil {
			t.Fatalf("advanceIssueMark 7: %v", err)
		}
		requireIssueMark(t, f.db, 2, 41, 7)
	})

	t.Run("clamps before earliest shelved comment for issue", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		seedShelvedExternal(t, f.db, 4, 2)
		seedShelvedExternal(t, f.db, 3, 2)
		f.ext.putChange(externalCommentChange(t, 3, 2, 41, f.clock.Now()))
		f.ext.putChange(externalCommentChange(t, 4, 2, 41, f.clock.Now()))
		err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			f.ext.resetHandles()
			callErr := advanceIssueMark(tx, f.ext, 2, 41, 6, 0)
			for _, call := range f.ext.handlesSnapshot() {
				requireCallerTransaction(t, "external."+call.method, call.handle, tx)
			}
			return callErr
		})
		if err != nil {
			t.Fatalf("advanceIssueMark: %v", err)
		}
		requireIssueMark(t, f.db, 2, 41, 2)
	})

	t.Run("ignores other issue project non-comment and mismatched sequence", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		seedShelvedExternal(t, f.db, 2, 2)
		seedShelvedExternal(t, f.db, 3, 3)
		seedShelvedExternal(t, f.db, 4, 2)
		seedShelvedExternal(t, f.db, 5, 2)
		f.ext.putChange(externalCommentChange(t, 2, 2, 99, f.clock.Now()))
		f.ext.putChange(externalCommentChange(t, 3, 3, 41, f.clock.Now()))
		f.ext.putChange(external.Change{Seq: 4, ProjectID: 2, Kind: external.ChangeTargetMoved, At: f.clock.Now()})
		f.ext.putChange(externalCommentChange(t, 7, 2, 41, f.clock.Now()))
		if err := advanceIssueMark(f.db, f.ext, 2, 41, 8, 0); err != nil {
			t.Fatalf("advanceIssueMark: %v", err)
		}
		requireIssueMark(t, f.db, 2, 41, 8)
	})

	t.Run("missing matching change ignored", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		seedShelvedExternal(t, f.db, 2, 2)
		if err := advanceIssueMark(f.db, f.ext, 2, 41, 5, 0); err != nil {
			t.Fatalf("advanceIssueMark: %v", err)
		}
		requireIssueMark(t, f.db, 2, 41, 5)
	})

	t.Run("excludes the retrying comment", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		seedShelvedExternal(t, f.db, 5, 2)
		f.ext.putChange(externalCommentChange(t, 5, 2, 41, f.clock.Now()))
		if err := advanceIssueMark(f.db, f.ext, 2, 41, 5, 5); err != nil {
			t.Fatalf("advanceIssueMark self: %v", err)
		}
		requireIssueMark(t, f.db, 2, 41, 5)
	})

	t.Run("earlier shelved comment still clamps retrying target", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		seedShelvedExternal(t, f.db, 3, 2)
		seedShelvedExternal(t, f.db, 5, 2)
		f.ext.putChange(externalCommentChange(t, 3, 2, 41, f.clock.Now()))
		f.ext.putChange(externalCommentChange(t, 5, 2, 41, f.clock.Now()))
		if err := advanceIssueMark(f.db, f.ext, 2, 41, 5, 5); err != nil {
			t.Fatalf("advanceIssueMark earlier: %v", err)
		}
		requireIssueMark(t, f.db, 2, 41, 2)
	})

	t.Run("errors propagate without writing", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		seedShelvedExternal(t, f.db, 2, 2)
		sentinel := errors.New("changes failed")
		f.ext.setChangesErr(sentinel)
		err := advanceIssueMark(f.db, f.ext, 2, 41, 5, 0)
		if !errors.Is(err, sentinel) {
			t.Fatalf("advanceIssueMark error = %v, want %v", err, sentinel)
		}
		requireNoIssueMark(t, f.db, 2, 41)
	})

	t.Run("decode error propagates without writing", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		seedShelvedExternal(t, f.db, 2, 2)
		f.ext.putChange(external.Change{
			Seq: 2, ProjectID: 2, Kind: external.ChangeIssueComment,
			At: f.clock.Now(), Data: json.RawMessage(`{`),
		})
		err := advanceIssueMark(f.db, f.ext, 2, 41, 5, 0)
		if err == nil || !strings.Contains(err.Error(), "decode shelved issue comment") {
			t.Fatalf("advanceIssueMark error = %v, want decode error", err)
		}
		requireNoIssueMark(t, f.db, 2, 41)
	})

	t.Run("isolates projects and issues", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		seedShelvedExternal(t, f.db, 2, 3)
		f.ext.putChange(externalCommentChange(t, 2, 3, 41, f.clock.Now()))
		if err := advanceIssueMark(f.db, f.ext, 2, 41, 5, 0); err != nil {
			t.Fatalf("advance project 2 issue 41: %v", err)
		}
		if err := advanceIssueMark(f.db, f.ext, 3, 41, 4, 0); err != nil {
			t.Fatalf("advance project 3 issue 41: %v", err)
		}
		if err := advanceIssueMark(f.db, f.ext, 2, 42, 3, 0); err != nil {
			t.Fatalf("advance project 2 issue 42: %v", err)
		}
		marks := storedIssueMarks(t, f.db)
		if marks[issueKey{2, 41}] != 5 || marks[issueKey{3, 41}] != 1 || marks[issueKey{2, 42}] != 3 {
			t.Fatalf("issue marks = %v, want (2,41)=5 (3,41)=1 (2,42)=3", marks)
		}
	})
}

func TestHandleIssueCommentsRegistrationAndMark(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventStarted,
	}
	f.led.putItem(item)
	f.led.putByIssue(2, 41, item)
	at := time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)

	f.mustExternal(t, "registered comment", externalCommentChange(t, 1, 2, 41, at))
	requireIssueMark(t, f.db, 2, 41, 1)
	f.mustExternal(t, "second registered comment", externalCommentChange(t, 2, 2, 41, at.Add(time.Minute)))
	requireIssueMark(t, f.db, 2, 41, 2)
	f.mustExternal(t, "unregistered comment", externalCommentChange(t, 3, 2, 99, at.Add(2*time.Minute)))
	requireNoIssueMark(t, f.db, 2, 99)

	notices := f.storedNotices(t)
	if len(notices) != 2 {
		t.Fatalf("notifications = %+v, want 2 issue-comment notifications", notices)
	}
	for i, row := range notices {
		if row.Event != recipients.EventIssueComment {
			t.Errorf("notification %d event = %q, want %q", i+1, row.Event, recipients.EventIssueComment)
		}
		if strings.Contains(row.Data, `"delayed"`) {
			t.Errorf("notification %d data = %s, want no delayed metadata", i+1, row.Data)
		}
	}
}

func TestHandleIssueCommentsTruncatesMarkAtShelvedComment(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventStarted,
	}
	f.led.putItem(item)
	f.led.putByIssue(2, 41, item)
	at := time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)
	seedShelvedExternal(t, f.db, 2, 2)
	f.ext.putChange(externalCommentChange(t, 2, 2, 41, at))
	f.mustExternal(t, "registered comment past shelved comment", externalCommentChange(t, 5, 2, 41, at))
	requireIssueMark(t, f.db, 2, 41, 1)
	if got := len(f.storedNotices(t)); got != 1 {
		t.Fatalf("notifications = %d, want 1", got)
	}
}

func TestIssueCommentMarkUnregisteredAdvancesSource(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	change := externalCommentChange(t, 4, 2, 99, f.clock.Now())
	p := newProcessor(f.mod, f.h)
	if err := p.apply(t.Context(), nextChange{
		key: changeKey{stream: streamExternal, seq: change.Seq}, at: change.At, external: change,
	}); err != nil {
		t.Fatalf("apply unregistered comment: %v", err)
	}
	requireNoIssueMark(t, f.db, 2, 99)
	if len(f.storedNotices(t)) != 0 {
		t.Fatal("unregistered comment saved a notification")
	}
	positions, err := readPositions(f.db)
	if err != nil {
		t.Fatalf("read positions: %v", err)
	}
	if positions[streamExternal] != 4 {
		t.Fatalf("external position = %d, want 4", positions[streamExternal])
	}
}

func TestHandleIssueCommentsPendingBindingChangeIsUnregistered(t *testing.T) {
	t.Parallel()
	t.Run("unshelved pending binding", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		item := ledger.Item{
			ID: 12, Project: 2, Kind: ledger.KindUnit,
			Title: "Use default on truncation", Issue: 41,
			Owner: 30, Assignee: 40, Status: ledger.EventStarted,
		}
		f.led.putItem(item)
		f.led.putByIssue(2, 41, item)
		issue := 41
		f.led.putChange(createdIssueChange(t, 11, 2, &issue))
		if err := writePosition(f.db, streamLedger, 10); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}
		f.mustExternal(t, "pending binding comment", externalCommentChange(t, 1, 2, 41, f.clock.Now()))
		requireNoIssueMark(t, f.db, 2, 41)
		if len(f.storedNotices(t)) != 0 {
			t.Fatal("comment while binding change is pending saved a notification")
		}

		if err := writePosition(f.db, streamLedger, 11); err != nil {
			t.Fatalf("advance ledger position: %v", err)
		}
		f.mustExternal(t, "registered comment", externalCommentChange(t, 2, 2, 41, f.clock.Now()))
		requireIssueMark(t, f.db, 2, 41, 2)
		if got := len(f.storedNotices(t)); got != 1 {
			t.Fatalf("notifications = %d, want 1", got)
		}
	})

	t.Run("shelved binding change", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		item := ledger.Item{
			ID: 12, Project: 2, Kind: ledger.KindUnit,
			Title: "Use default on truncation", Issue: 41,
			Owner: 30, Assignee: 40, Status: ledger.EventStarted,
		}
		f.led.putItem(item)
		f.led.putByIssue(2, 41, item)
		issue := 41
		f.led.putChange(createdIssueChange(t, 11, 2, &issue))
		if err := writePosition(f.db, streamLedger, 11); err != nil {
			t.Fatalf("write ledger position: %v", err)
		}
		seedShelvedLedger(t, f.db, 11)
		f.mustExternal(t, "comment while binding shelved", externalCommentChange(t, 1, 2, 41, f.clock.Now()))
		requireNoIssueMark(t, f.db, 2, 41)
		if len(f.storedNotices(t)) != 0 {
			t.Fatal("comment while binding change is shelved saved a notification")
		}
	})
}

func TestIssueCommentsBeforeSummary(t *testing.T) {
	t.Parallel()
	issue := 41
	latest := time.Date(2026, 12, 15, 6, 20, 0, 0, time.UTC)
	latestText := clock.Local(latest).Format(time.RFC3339)
	itemWithIssue := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventStarted,
	}
	wantData := `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"In progress"}}`
	wantText := "Unit 12 (example/app#41 Use default on truncation) has earlier issue comments\n" +
		"2 comments, latest at " + latestText

	t.Run("created event summarizes earlier comments", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		f.led.putItem(itemWithIssue)
		f.led.putByIssue(2, 41, itemWithIssue)
		f.ext.putIssueComment(2, 41, 1, latest.Add(-time.Hour))
		f.ext.putIssueComment(2, 41, 2, latest)
		if err := writePosition(f.db, streamExternal, 2); err != nil {
			t.Fatalf("write external position: %v", err)
		}
		at := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
		change := ledger.Change{
			Seq: 5, Project: 2, Item: 12, Kind: ledger.ChangeEvent, Ref: 1, At: at,
			Data: mustChangeJSON(t, ledger.EventData{
				Event: ledger.EventCreated,
				Item:  &ledger.ItemSnapshot{Issue: &issue},
			}),
		}
		run := func() error { return f.runLedger(t, change) }
		if err := run(); err != nil {
			t.Fatalf("ledgerChange: %v", err)
		}
		f.requireNoticesNoPositions(t, expectedNotice{
			Event:   recipients.EventIssueCommentsBefore,
			Project: 2, Item: 12, At: at,
			Text:       wantText,
			Recipients: []session.SessionID{30},
			Data:       wantData,
		})
		requireIssueMark(t, f.db, 2, 41, 2)
		queries := f.ext.issueCommentsQueries()
		if len(queries) != 1 {
			t.Fatalf("IssueComments calls = %d, want 1", len(queries))
		}
		q := queries[0]
		if q.project != 2 || q.issue != 41 || q.after != 0 || q.through != 2 || len(q.except) != 0 {
			t.Errorf("IssueComments query = %+v, want project 2 issue 41 after 0 through 2 no except", q)
		}
	})

	t.Run("item-updated adding issue summarizes", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		f.led.putItem(itemWithIssue)
		f.ext.putIssueComment(2, 41, 1, latest.Add(-time.Hour))
		f.ext.putIssueComment(2, 41, 2, latest)
		if err := writePosition(f.db, streamExternal, 2); err != nil {
			t.Fatalf("write external position: %v", err)
		}
		at := time.Date(2026, 12, 17, 14, 5, 0, 0, time.UTC)
		change := itemUpdatedIssueChange(t, 3, 2, json.RawMessage("41"))
		change.Item = 12
		change.At = at
		if err := f.runLedger(t, change); err != nil {
			t.Fatalf("ledgerChange: %v", err)
		}
		f.requireNoticesNoPositions(t, expectedNotice{
			Event:   recipients.EventIssueCommentsBefore,
			Project: 2, Item: 12, At: at,
			Text:       wantText,
			Recipients: []session.SessionID{30},
			Data:       wantData,
		})
		requireIssueMark(t, f.db, 2, 41, 2)
	})

	t.Run("no earlier comments advances mark only", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		f.led.putItem(itemWithIssue)
		if err := writePosition(f.db, streamExternal, 4); err != nil {
			t.Fatalf("write external position: %v", err)
		}
		change := itemUpdatedIssueChange(t, 3, 2, json.RawMessage("41"))
		change.Item = 12
		if err := f.runLedger(t, change); err != nil {
			t.Fatalf("ledgerChange: %v", err)
		}
		f.requireNoticesNoPositions(t)
		requireIssueMark(t, f.db, 2, 41, 4)
		if got := f.ext.getCount(); got != 0 {
			t.Errorf("external.Get calls with no comments = %d, want 0", got)
		}
	})

	t.Run("owner missing saves nothing and consumes no number", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		noOwner := itemWithIssue
		noOwner.Owner = 0
		second := ledger.Item{
			ID: 13, Project: 2, Kind: ledger.KindUnit,
			Title: "Another item", Issue: 42,
			Owner: 50, Assignee: 40, Status: ledger.EventStarted,
		}
		f.led.putItem(noOwner)
		f.led.putItem(second)
		f.ext.putIssueComment(2, 41, 1, latest)
		f.ext.putIssueComment(2, 42, 2, latest.Add(time.Hour))
		if err := writePosition(f.db, streamExternal, 2); err != nil {
			t.Fatalf("write external position: %v", err)
		}
		first := itemUpdatedIssueChange(t, 3, 2, json.RawMessage("41"))
		first.Item = 12
		if err := f.runLedger(t, first); err != nil {
			t.Fatalf("ownerless binding: %v", err)
		}
		requireIssueMark(t, f.db, 2, 41, 2)
		if len(f.storedNotices(t)) != 0 {
			t.Fatal("ownerless summary saved a notification")
		}

		secondChange := itemUpdatedIssueChange(t, 4, 2, json.RawMessage("42"))
		secondChange.Item = 13
		if err := f.runLedger(t, secondChange); err != nil {
			t.Fatalf("second binding: %v", err)
		}
		rows := f.storedNotices(t)
		if len(rows) != 1 || rows[0].Number != 1 {
			t.Fatalf("notifications after ownerless summary = %+v, want one numbered 1", rows)
		}
		if rows[0].Event != recipients.EventIssueCommentsBefore || rows[0].ItemID != 13 {
			t.Errorf("notification = %+v, want issue-comments-before for item 13", rows[0])
		}
		requireIssueMark(t, f.db, 2, 42, 2)
	})

	t.Run("mark is lower bound and shelved comment excluded", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		f.led.putItem(itemWithIssue)
		if err := advanceIssueMark(f.db, f.ext, 2, 41, 2, 0); err != nil {
			t.Fatalf("seed mark: %v", err)
		}
		for seq := int64(1); seq <= 5; seq++ {
			f.ext.putIssueComment(2, 41, seq, latest.Add(time.Duration(seq)*time.Minute))
		}
		if err := writePosition(f.db, streamExternal, 5); err != nil {
			t.Fatalf("write external position: %v", err)
		}
		seedShelvedExternal(t, f.db, 5, 2)
		f.ext.putChange(externalCommentChange(t, 5, 2, 41, latest))
		change := itemUpdatedIssueChange(t, 3, 2, json.RawMessage("41"))
		change.Item = 12
		if err := f.runLedger(t, change); err != nil {
			t.Fatalf("ledgerChange: %v", err)
		}
		rows := f.storedNotices(t)
		if len(rows) != 1 {
			t.Fatalf("notifications = %+v, want one summary", rows)
		}
		if !strings.Contains(rows[0].Text, "2 comments, latest at "+clock.Local(latest.Add(4*time.Minute)).Format(time.RFC3339)) {
			t.Errorf("summary text = %q, want 2 comments through seq 4", rows[0].Text)
		}
		requireIssueMark(t, f.db, 2, 41, 4)
		q := f.ext.issueCommentsQueries()[0]
		if q.after != 2 || q.through != 5 || !slices.Equal(q.except, []int64{5}) {
			t.Errorf("IssueComments query = %+v, want after 2 through 5 except [5]", q)
		}
	})

	t.Run("remove and write back does not recount", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		f.led.putItem(itemWithIssue)
		f.led.putByIssue(2, 41, itemWithIssue)
		for seq := int64(1); seq <= 3; seq++ {
			f.ext.putIssueComment(2, 41, seq, latest.Add(time.Duration(seq)*time.Minute))
		}
		if err := writePosition(f.db, streamExternal, 3); err != nil {
			t.Fatalf("write external position: %v", err)
		}
		first := itemUpdatedIssueChange(t, 3, 2, json.RawMessage("41"))
		first.Item = 12
		if err := f.runLedger(t, first); err != nil {
			t.Fatalf("initial binding: %v", err)
		}
		requireIssueMark(t, f.db, 2, 41, 3)
		if got := len(f.storedNotices(t)); got != 1 {
			t.Fatalf("notifications after initial binding = %d, want 1", got)
		}

		remove := itemUpdatedIssueChange(t, 4, 2, json.RawMessage("null"))
		remove.Item = 12
		if err := f.runLedger(t, remove); err != nil {
			t.Fatalf("remove issue: %v", err)
		}
		if got := len(f.ext.issueCommentsQueries()); got != 1 {
			t.Fatalf("IssueComments calls after removal = %d, want 1", got)
		}
		requireIssueMark(t, f.db, 2, 41, 3)

		writeBack := itemUpdatedIssueChange(t, 5, 2, json.RawMessage("41"))
		writeBack.Item = 12
		if err := f.runLedger(t, writeBack); err != nil {
			t.Fatalf("write back issue: %v", err)
		}
		if got := len(f.storedNotices(t)); got != 1 {
			t.Fatalf("notifications after write back = %d, want still 1", got)
		}
		requireIssueMark(t, f.db, 2, 41, 3)

		f.mustExternal(t, "new comment", externalCommentChange(t, 4, 2, 41, latest.Add(10*time.Minute)))
		requireIssueMark(t, f.db, 2, 41, 4)
		if got := len(f.storedNotices(t)); got != 2 {
			t.Fatalf("notifications after new comment = %d, want 2", got)
		}
	})

	t.Run("issue moved to new issue summarizes only new issue", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		f.led.putItem(itemWithIssue)
		f.ext.putIssueComment(2, 41, 1, latest)
		f.ext.putIssueComment(2, 42, 2, latest.Add(time.Hour))
		if err := writePosition(f.db, streamExternal, 2); err != nil {
			t.Fatalf("write external position: %v", err)
		}
		first := itemUpdatedIssueChange(t, 3, 2, json.RawMessage("41"))
		first.Item = 12
		if err := f.runLedger(t, first); err != nil {
			t.Fatalf("issue 41 binding: %v", err)
		}
		requireIssueMark(t, f.db, 2, 41, 2)
		second := itemUpdatedIssueChange(t, 4, 2, json.RawMessage("42"))
		second.Item = 12
		if err := f.runLedger(t, second); err != nil {
			t.Fatalf("issue 42 binding: %v", err)
		}
		rows := f.storedNotices(t)
		if len(rows) != 2 {
			t.Fatalf("notifications = %+v, want two summaries", rows)
		}
		if got := rows[1].Text; !strings.Contains(got, "1 comment, latest at "+clock.Local(latest.Add(time.Hour)).Format(time.RFC3339)) {
			t.Errorf("issue 42 summary text = %q, want one comment", got)
		}
		requireIssueMark(t, f.db, 2, 41, 2)
		requireIssueMark(t, f.db, 2, 42, 2)
	})

	t.Run("issue comments lookup error propagates", func(t *testing.T) {
		t.Parallel()
		f := newHandleFixture(t)
		f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		f.led.putItem(itemWithIssue)
		sentinel := errors.New("issue comments failed")
		f.ext.setIssueCommentsErr(sentinel)
		if err := writePosition(f.db, streamExternal, 2); err != nil {
			t.Fatalf("write external position: %v", err)
		}
		before := dbtest.Dump(t, f.db)
		change := itemUpdatedIssueChange(t, 3, 2, json.RawMessage("41"))
		change.Item = 12
		err := f.runLedger(t, change)
		if !errors.Is(err, sentinel) {
			t.Fatalf("ledgerChange error = %v, want %v", err, sentinel)
		}
		if after := dbtest.Dump(t, f.db); after != before {
			t.Fatalf("failed summary changed the database\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
}

func TestIssueCommentsBeforeSummaryRollsBackByProcessor(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventStarted,
	}
	f.led.putItem(item)
	f.ext.putIssueComment(2, 41, 1, time.Date(2026, 12, 15, 6, 20, 0, 0, time.UTC))
	if err := writePosition(f.db, streamExternal, 1); err != nil {
		t.Fatalf("write external position: %v", err)
	}
	change := itemUpdatedIssueChange(t, 3, 2, json.RawMessage("41"))
	change.Item = 12
	change.At = time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	p := newProcessor(f.mod, f.h)
	before := dbtest.Dump(t, f.db)
	if err := p.apply(t.Context(), nextChange{
		key: changeKey{stream: streamLedger, seq: change.Seq}, at: change.At, ledger: change,
	}); err != nil {
		t.Fatalf("apply summary: %v", err)
	}
	if after := dbtest.Dump(t, f.db); !strings.Contains(after, "issue-comments-before") {
		t.Fatalf("summary not saved; before:\n%s\nafter:\n%s", before, after)
	}
	f.requireNoticesNoPositions(t, expectedNotice{
		Event:   recipients.EventIssueCommentsBefore,
		Project: 2, Item: 12, At: change.At,
		Text: "Unit 12 (example/app#41 Use default on truncation) has earlier issue comments\n" +
			"1 comment, latest at " + clock.Local(time.Date(2026, 12, 15, 6, 20, 0, 0, time.UTC)).Format(time.RFC3339),
		Recipients: []session.SessionID{30},
		Data:       `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"In progress"}}`,
	})
	requireIssueMark(t, f.db, 2, 41, 1)
}

func TestIssueCommentsBeforeAcceptedDuplicateAfterShelvedComment(t *testing.T) {
	t.Parallel()
	f := newHandleFixture(t)
	f.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventStarted,
	}
	base := time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC)
	for seq := int64(1); seq <= 3; seq++ {
		f.ext.putIssueComment(2, 41, seq, base.Add(time.Duration(seq)*time.Hour))
		change := externalCommentChange(t, seq, 2, 41, base.Add(time.Duration(seq)*time.Hour))
		f.ext.putChange(change)
	}
	// C0 processed unregistered.
	f.mustExternal(t, "C0", externalCommentChange(t, 1, 2, 41, base.Add(time.Hour)))
	if err := writePosition(f.db, streamExternal, 1); err != nil {
		t.Fatalf("position after C0: %v", err)
	}
	// C1 fails and is shelved; the source position advances past it.
	seedShelvedExternal(t, f.db, 2, 2)
	if err := writePosition(f.db, streamExternal, 2); err != nil {
		t.Fatalf("position after C1 shelved: %v", err)
	}
	// C2 processed unregistered.
	f.mustExternal(t, "C2", externalCommentChange(t, 3, 2, 41, base.Add(3*time.Hour)))
	if err := writePosition(f.db, streamExternal, 3); err != nil {
		t.Fatalf("position after C2: %v", err)
	}
	requireNoIssueMark(t, f.db, 2, 41)

	// Register the unit with issue 41.
	f.led.putItem(item)
	f.led.putByIssue(2, 41, item)
	issue := 41
	register := ledger.Change{
		Seq: 1, Project: 2, Item: 12, Kind: ledger.ChangeEvent, Ref: 1,
		At: base.Add(4 * time.Hour),
		Data: mustChangeJSON(t, ledger.EventData{
			Event: ledger.EventCreated, Item: &ledger.ItemSnapshot{Issue: &issue},
		}),
	}
	if err := f.runLedger(t, register); err != nil {
		t.Fatalf("register unit: %v", err)
	}
	requireIssueMark(t, f.db, 2, 41, 1)
	rows := f.storedNotices(t)
	if len(rows) != 1 || rows[0].Event != recipients.EventIssueCommentsBefore {
		t.Fatalf("notifications after register = %+v, want one summary", rows)
	}
	if !strings.Contains(rows[0].Text, "2 comments, latest at "+clock.Local(base.Add(3*time.Hour)).Format(time.RFC3339)) {
		t.Errorf("register summary text = %q, want C0 and C2", rows[0].Text)
	}

	// Remove issue 41, then retry C1 while unregistered.
	remove := itemUpdatedIssueChange(t, 2, 2, json.RawMessage("null"))
	remove.Item = 12
	if err := f.runLedger(t, remove); err != nil {
		t.Fatalf("remove issue: %v", err)
	}
	f.led.setByIssueErr(nil)
	// Model ledger.ByIssue returning not-recorded after removal.
	f.led.mu.Lock()
	delete(f.led.byIssue, issueKey{project: 2, number: 41})
	f.led.mu.Unlock()
	f.mustExternal(t, "C1 retry unregistered", externalCommentChange(t, 2, 2, 41, base.Add(2*time.Hour)))
	if err := deleteShelved(f.db, streamExternal, 2); err != nil {
		t.Fatalf("delete shelved C1: %v", err)
	}
	if len(f.storedNotices(t)) != 1 {
		t.Fatalf("notifications after unregistered C1 retry = %d, want 1", len(f.storedNotices(t)))
	}
	requireIssueMark(t, f.db, 2, 41, 1)

	// Write issue 41 back: C1 and C2 are summarized, C2 is the accepted duplicate.
	writeBack := itemUpdatedIssueChange(t, 3, 2, json.RawMessage("41"))
	writeBack.Item = 12
	f.led.putByIssue(2, 41, item)
	if err := f.runLedger(t, writeBack); err != nil {
		t.Fatalf("write back issue: %v", err)
	}
	rows = f.storedNotices(t)
	if len(rows) != 2 || rows[1].Event != recipients.EventIssueCommentsBefore {
		t.Fatalf("notifications after write back = %+v, want second summary", rows)
	}
	if !strings.Contains(rows[1].Text, "2 comments, latest at "+clock.Local(base.Add(3*time.Hour)).Format(time.RFC3339)) {
		t.Errorf("write back summary text = %q, want C1 and C2", rows[1].Text)
	}
	requireIssueMark(t, f.db, 2, 41, 3)
}

func TestIssueCommentMarkRetry(t *testing.T) {
	t.Parallel()
	t.Run("registered retry notifies delayed and excludes self", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		base := e.base
		e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		item := ledger.Item{
			ID: 12, Project: 2, Kind: ledger.KindUnit,
			Title: "Use default on truncation", Issue: 41,
			Owner: 30, Assignee: 40, Status: ledger.EventStarted,
		}
		e.led.putItem(item)
		e.led.putByIssue(2, 41, item)
		change := externalCommentChange(t, 2, 2, 41, base)
		e.ext.putChange(change)
		if err := insertShelved(e.db, ShelvedChange{
			Project: 2, Source: streamExternal, Seq: 2, Attempts: 1, LastError: "failed",
			FirstFailedAt: base.Add(-time.Hour), LastFailedAt: base.Add(-time.Hour),
		}); err != nil {
			t.Fatalf("seed shelved comment: %v", err)
		}
		m := e.newModule(e.clock)
		p := newProcessor(m, newHandler(m))
		if err := p.runShelvedRetries(t.Context()); err != nil {
			t.Fatalf("runShelvedRetries: %v", err)
		}
		rows := processorRetryNotices(t, e.db)
		if len(rows) != 1 || rows[0].Event != recipients.EventIssueComment {
			t.Fatalf("notifications = %+v, want one issue-comment", rows)
		}
		if data := storedNotificationData(t, rows[0].Data); !data.Delayed {
			t.Errorf("retry notification data = %s, want delayed true", rows[0].Data)
		}
		if got := processorRecipients(t, e.db, rows[0].Number); !slices.Equal(got, []session.SessionID{30}) {
			t.Errorf("recipients = %v, want [30]", got)
		}
		requireIssueMark(t, e.db, 2, 41, 2)
		if got := processorShelvedRows(t, e.db); len(got) != 0 {
			t.Fatalf("shelved rows after retry = %+v, want none", got)
		}
	})

	t.Run("earlier shelved comment still clamps retried comment", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		base := e.base
		e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		item := ledger.Item{
			ID: 12, Project: 2, Kind: ledger.KindUnit,
			Title: "Use default on truncation", Issue: 41,
			Owner: 30, Assignee: 40, Status: ledger.EventStarted,
		}
		e.led.putItem(item)
		e.led.putByIssue(2, 41, item)
		e.ext.putChange(externalCommentChange(t, 1, 2, 41, base))
		e.ext.putChange(externalCommentChange(t, 2, 2, 41, base))
		for _, seq := range []int64{1, 2} {
			if err := insertShelved(e.db, ShelvedChange{
				Project: 2, Source: streamExternal, Seq: seq, Attempts: 1, LastError: "failed",
				FirstFailedAt: base.Add(-2 * time.Hour), LastFailedAt: base.Add(-time.Hour),
			}); err != nil {
				t.Fatalf("seed shelved comment %d: %v", seq, err)
			}
		}
		m := e.newModule(e.clock)
		p := newProcessor(m, newHandler(m))
		row := ShelvedChange{
			Project: 2, Source: streamExternal, Seq: 2, Attempts: 1, LastError: "failed",
			FirstFailedAt: base.Add(-2 * time.Hour), LastFailedAt: base.Add(-time.Hour),
		}
		if err := p.retryApplyShelved(t.Context(), row, externalShelvedSource{svc: e.ext}); err != nil {
			t.Fatalf("retryApplyShelved: %v", err)
		}
		// The earlier shelved comment at seq 1 clamps the mark to 0, so no row exists.
		requireNoIssueMark(t, e.db, 2, 41)
		if got := len(processorRetryNotices(t, e.db)); got != 1 {
			t.Fatalf("notifications = %d, want 1", got)
		}
		if got := processorShelvedRows(t, e.db); len(got) != 1 || got[0].Seq != 1 {
			t.Fatalf("shelved rows = %+v, want only seq 1", got)
		}
	})

	t.Run("unregistered retry notifies nothing and leaves mark", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		base := e.base
		e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		e.ext.putChange(externalCommentChange(t, 2, 2, 41, base))
		if err := insertShelved(e.db, ShelvedChange{
			Project: 2, Source: streamExternal, Seq: 2, Attempts: 1, LastError: "failed",
			FirstFailedAt: base.Add(-time.Hour), LastFailedAt: base.Add(-time.Hour),
		}); err != nil {
			t.Fatalf("seed shelved comment: %v", err)
		}
		m := e.newModule(e.clock)
		p := newProcessor(m, newHandler(m))
		if err := p.runShelvedRetries(t.Context()); err != nil {
			t.Fatalf("runShelvedRetries: %v", err)
		}
		if len(processorRetryNotices(t, e.db)) != 0 {
			t.Fatal("unregistered retry saved a notification")
		}
		requireNoIssueMark(t, e.db, 2, 41)
		if got := processorShelvedRows(t, e.db); len(got) != 0 {
			t.Fatalf("shelved rows after unregistered retry = %+v, want none", got)
		}
	})

	t.Run("binding retry summarizes with delayed metadata", func(t *testing.T) {
		t.Parallel()
		e := newProcessorEnv(t)
		base := e.base
		e.ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
		item := ledger.Item{
			ID: 12, Project: 2, Kind: ledger.KindUnit,
			Title: "Use default on truncation", Issue: 41,
			Owner: 30, Assignee: 40, Status: ledger.EventStarted,
		}
		e.led.putItem(item)
		e.ext.putIssueComment(2, 41, 1, base.Add(-time.Hour))
		e.setPosition(t, streamExternal, 1)
		issue := 41
		change := ledger.Change{
			Seq: 7, Project: 2, Item: 12, Kind: ledger.ChangeEvent, Ref: 1,
			At: base.Add(-2 * time.Hour),
			Data: handleData(t, ledger.EventData{
				Event: ledger.EventCreated, Item: &ledger.ItemSnapshot{Issue: &issue},
			}),
		}
		e.led.putChange(change)
		seedProcessorShelved(t, e.db, ShelvedChange{
			Project: 2, Source: streamLedger, Seq: 7, Attempts: 1, LastError: "failed",
			FirstFailedAt: base.Add(-time.Hour), LastFailedAt: base.Add(-time.Hour),
		})
		m := e.newModule(e.clock)
		p := newProcessor(m, newHandler(m))
		if err := p.runShelvedRetries(t.Context()); err != nil {
			t.Fatalf("runShelvedRetries: %v", err)
		}
		rows := processorRetryNotices(t, e.db)
		if len(rows) != 1 || rows[0].Event != recipients.EventIssueCommentsBefore {
			t.Fatalf("notifications = %+v, want one issue-comments-before", rows)
		}
		if data := storedNotificationData(t, rows[0].Data); !data.Delayed {
			t.Errorf("binding retry data = %s, want delayed true", rows[0].Data)
		}
		requireIssueMark(t, e.db, 2, 41, 1)
		if got := processorShelvedRows(t, e.db); len(got) != 0 {
			t.Fatalf("shelved rows after retry = %+v, want none", got)
		}
	})
}

func TestIssueCommentMarkRollbackFaultInjection(t *testing.T) {
	t.Parallel()
	fault := dbtest.NewWriteFault()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	db := dbtest.Open(t, Module(Options{Clock: clk, Retention: time.Hour}), core.Module{
		Name:      "notify-issue-comment-fault",
		Resources: []any{fault.Plugin()},
	})
	ext := &fakeExternal{}
	led := &fakeLedger{}
	mod := &module{clock: clk, retention: time.Hour, db: db, external: ext, ledger: led, session: &fakeSession{}}
	h := newHandler(mod)
	ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventStarted,
	}
	led.putItem(item)
	led.putByIssue(2, 41, item)
	change := externalCommentChange(t, 1, 2, 41, clk.Now())
	p := newProcessor(mod, h)
	do := func() error {
		return p.apply(t.Context(), nextChange{
			key: changeKey{stream: streamExternal, seq: change.Seq}, at: change.At, external: change,
		})
	}
	dbtest.FailEachWrite(t, db, fault, do)
	requireIssueMark(t, db, 2, 41, 1)
	if got := len(processorRetryNotices(t, db)); got != 1 {
		t.Fatalf("notifications after retry = %d, want 1", got)
	}
	positions, err := readPositions(db)
	if err != nil {
		t.Fatalf("read positions: %v", err)
	}
	if positions[streamExternal] != 1 {
		t.Fatalf("external position = %d, want 1", positions[streamExternal])
	}
}

func TestIssueCommentsBeforeRollbackFaultInjection(t *testing.T) {
	t.Parallel()
	fault := dbtest.NewWriteFault()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	db := dbtest.Open(t, Module(Options{Clock: clk, Retention: time.Hour}), core.Module{
		Name:      "notify-summary-fault",
		Resources: []any{fault.Plugin()},
	})
	ext := &fakeExternal{}
	led := &fakeLedger{}
	mod := &module{clock: clk, retention: time.Hour, db: db, external: ext, ledger: led, session: &fakeSession{}}
	h := newHandler(mod)
	ext.putProject(external.Project{ID: 2, Name: "example/app", Target: "main"})
	item := ledger.Item{
		ID: 12, Project: 2, Kind: ledger.KindUnit,
		Title: "Use default on truncation", Issue: 41,
		Owner: 30, Assignee: 40, Status: ledger.EventStarted,
	}
	led.putItem(item)
	ext.putIssueComment(2, 41, 1, clk.Now())
	if err := writePosition(db, streamExternal, 1); err != nil {
		t.Fatalf("write external position: %v", err)
	}
	change := itemUpdatedIssueChange(t, 3, 2, json.RawMessage("41"))
	change.Item = 12
	change.At = clk.Now()
	p := newProcessor(mod, h)
	do := func() error {
		return p.apply(t.Context(), nextChange{
			key: changeKey{stream: streamLedger, seq: change.Seq}, at: change.At, ledger: change,
		})
	}
	dbtest.FailEachWrite(t, db, fault, do)
	requireIssueMark(t, db, 2, 41, 1)
	rows := processorRetryNotices(t, db)
	if len(rows) != 1 || rows[0].Event != recipients.EventIssueCommentsBefore {
		t.Fatalf("notifications after retry = %+v, want one summary", rows)
	}
	positions, err := readPositions(db)
	if err != nil {
		t.Fatalf("read positions: %v", err)
	}
	if positions[streamLedger] != 3 {
		t.Fatalf("ledger position = %d, want 3", positions[streamLedger])
	}
}
