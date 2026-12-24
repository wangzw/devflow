package reconcile

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type shelvedWriteTransaction interface {
	IsWriteTransaction() bool
}

func shelvedTestChange(project external.ProjectID, source string, seq int64, attempts int, lastError string, first, last time.Time) notify.ShelvedChange {
	return notify.ShelvedChange{
		Project:       project,
		Source:        source,
		Seq:           seq,
		Attempts:      attempts,
		LastError:     lastError,
		FirstFailedAt: first,
		LastFailedAt:  last,
	}
}

func TestShelved(t *testing.T) {
	t.Parallel()

	project := external.Project{ID: 1, Name: "example/app"}

	t.Run("candidate from project changes", func(t *testing.T) {
		t.Parallel()

		first := time.Date(2026, 6, 1, 2, 0, 0, 0, time.UTC)
		last := first.Add(3 * time.Hour)
		changes := []notify.ShelvedChange{
			shelvedTestChange(1, "external", 4, 2, "bad payload", first, last),
			shelvedTestChange(1, "ledger", 2, 1, "older error", first.Add(-time.Hour), first),
			shelvedTestChange(2, "train", 7, 1, "other project", first, last),
			shelvedTestChange(0, "ledger", 9, 1, "unknown project", first, last),
		}

		cand, ok := shelvedCandidate(project, changes)
		if !ok {
			t.Fatal("shelvedCandidate returned no candidate for project changes")
		}
		if cand.Kind != KindNotificationShelved || cand.Key != "project" {
			t.Errorf("candidate key = %s/%s, want notification-shelved/project", cand.Kind, cand.Key)
		}
		if cand.Kind != Kind("notification-shelved") {
			t.Errorf("kind = %q, want exact string notification-shelved", cand.Kind)
		}
		if cand.Project != 1 || cand.Item != 0 {
			t.Errorf("candidate project/item = %d/%d, want 1/0", cand.Project, cand.Item)
		}
		if !slices.Equal(cand.Tell, []rules.Role{rules.RoleOwner}) {
			t.Errorf("candidate tell = %v, want [owner]", cand.Tell)
		}
		if cand.Grace || !cand.GraceFrom.IsZero() {
			t.Errorf("candidate grace = %v from %v, want false and zero", cand.Grace, cand.GraceFrom)
		}
		if len(cand.Sources) != 0 {
			t.Errorf("candidate sources = %v, want none", cand.Sources)
		}
		if cand.Basis == "" || cand.Text == "" {
			t.Errorf("candidate basis/text = %q/%q, want both non-empty", cand.Basis, cand.Text)
		}
		if !strings.Contains(cand.Text, "example/app") || !strings.Contains(cand.Text, "2") {
			t.Errorf("candidate text = %q, want project name and count", cand.Text)
		}
		if strings.Contains(cand.Basis, "other project") || strings.Contains(cand.Basis, "unknown project") {
			t.Errorf("candidate basis leaks other projects: %q", cand.Basis)
		}

		reordered := []notify.ShelvedChange{changes[1], changes[0], changes[3], changes[2]}
		again, ok := shelvedCandidate(project, reordered)
		if !ok || !reflect.DeepEqual(again, cand) {
			t.Errorf("candidate changed with input order: %+v, want %+v", again, cand)
		}

		if _, ok := shelvedCandidate(project, changes[2:]); ok {
			t.Error("candidate created for other projects or project zero")
		}
		if _, ok := shelvedCandidate(project, nil); ok {
			t.Error("candidate created with no shelved changes")
		}
	})

	t.Run("basis follows stable facts", func(t *testing.T) {
		t.Parallel()

		first := time.Date(2026, 6, 1, 2, 0, 0, 0, time.UTC)
		last := first.Add(3 * time.Hour)
		base := []notify.ShelvedChange{
			shelvedTestChange(1, "ledger", 1, 1, "ledger failed", first, first.Add(time.Hour)),
			shelvedTestChange(1, "external", 2, 2, "external failed", first.Add(-time.Hour), last),
		}
		one, ok := shelvedCandidate(project, base)
		if !ok {
			t.Fatal("base candidate missing")
		}
		shuffled, _ := shelvedCandidate(project, []notify.ShelvedChange{base[1], base[0]})
		if shuffled.Basis != one.Basis {
			t.Errorf("basis changed with input order: %q, want %q", shuffled.Basis, one.Basis)
		}
		if !strings.Contains(one.Basis, "sources=external,ledger") {
			t.Errorf("basis = %q, want sorted sources external,ledger", one.Basis)
		}

		more := append(slices.Clone(base), shelvedTestChange(1, "train", 3, 1, "train failed", first, last))
		added, _ := shelvedCandidate(project, more)
		if added.Basis == one.Basis {
			t.Errorf("basis did not change after adding a shelved change: %q", added.Basis)
		}

		changedError := slices.Clone(base)
		changedError[1].LastError = "different error"
		updated, _ := shelvedCandidate(project, changedError)
		if updated.Basis == one.Basis {
			t.Errorf("basis did not change after latest error changed: %q", updated.Basis)
		}

		earlierFirst := slices.Clone(base)
		earlierFirst[0].FirstFailedAt = first.Add(-2 * time.Hour)
		earlier, _ := shelvedCandidate(project, earlierFirst)
		if earlier.Basis == one.Basis {
			t.Errorf("basis did not change after earliest failure changed: %q", earlier.Basis)
		}
	})

	t.Run("text states the shelved facts", func(t *testing.T) {
		t.Parallel()

		first := time.Date(2026, 6, 1, 2, 0, 0, 0, time.UTC)
		changes := []notify.ShelvedChange{
			shelvedTestChange(1, "ledger", 2, 1, "older error", first.Add(time.Hour), first.Add(2*time.Hour)),
			shelvedTestChange(1, "external", 1, 3, "latest error", first, first.Add(3*time.Hour)),
			shelvedTestChange(1, "ledger", 1, 1, "middle error", first.Add(2*time.Hour), first.Add(2*time.Hour)),
		}
		facts := summarizeShelved(changes)
		want := fmt.Sprintf("example/app: 3 shelved notification changes from external, ledger; first failed at %s; latest error: latest error", clock.Local(first).Format(time.RFC3339))
		if got := shelvedText("example/app", facts); got != want {
			t.Errorf("shelvedText = %q, want %q", got, want)
		}

		tiedAt := first.Add(4 * time.Hour)
		tie := []notify.ShelvedChange{
			shelvedTestChange(1, "ledger", 2, 1, "ledger low sequence", first, tiedAt),
			shelvedTestChange(1, "external", 9, 1, "external error", first, tiedAt),
			shelvedTestChange(1, "ledger", 9, 1, "ledger high sequence", first, tiedAt),
		}
		tieFacts := summarizeShelved(tie)
		if tieFacts.latest.Source != "ledger" || tieFacts.latest.Seq != 9 || tieFacts.latest.LastError != "ledger high sequence" {
			t.Errorf("latest tied failure = %+v, want ledger sequence 9", tieFacts.latest)
		}
		if got := shelvedText("example/app", tieFacts); !strings.HasSuffix(got, "latest error: ledger high sequence") {
			t.Errorf("tie text = %q, want ledger high sequence", got)
		}
	})
}

func TestCheckNotificationShelved(t *testing.T) {
	t.Parallel()

	firstFailure := checkBase.Add(-3 * time.Hour)
	secondFailure := checkBase.Add(-2 * time.Hour)

	newFixture := func(t *testing.T, now time.Time, grace time.Duration) *checkFixture {
		t.Helper()
		f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: grace})
		f.addProject(1, "example/app")
		f.led.putOwners(1, 103, 101)
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		return f
	}

	t.Run("raises and notifies without grace", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newFixture(t, now, 20*time.Minute)
		f.notifier.setShelved(
			shelvedTestChange(1, "external", 2, 1, "bad payload", firstFailure.Add(-time.Hour), secondFailure),
			shelvedTestChange(1, "ledger", 1, 2, "ledger failed", firstFailure, firstFailure.Add(time.Hour)),
		)

		var sawReadTx, sawWriteTx bool
		f.notifier.setShelvedHook(func(tx *gorm.DB) {
			if tx == nil || tx.Statement == nil {
				t.Errorf("Shelved got no transaction")
				return
			}
			if marker, ok := tx.Statement.ConnPool.(shelvedWriteTransaction); ok && marker.IsWriteTransaction() {
				sawWriteTx = true
				return
			}
			sawReadTx = true
		})

		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if got := f.notifier.shelvedCallCount(); got != 1 {
			t.Errorf("Shelved calls = %d, want 1", got)
		}
		if !sawReadTx || sawWriteTx {
			t.Errorf("Shelved transaction read=%v write=%v, want read transaction only", sawReadTx, sawWriteTx)
		}

		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 {
			t.Fatalf("anomalies = %d, want 1: %+v", len(rows), rows)
		}
		row := rows[0]
		if row.Kind != KindNotificationShelved || row.Key != "project" || row.ItemID != nil {
			t.Errorf("anomaly = %+v, want project notification-shelved without item", row)
		}
		if !row.Since.Equal(now) || row.RaisedAt == nil || !row.RaisedAt.Equal(now) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(now) || row.ClearedAt != nil {
			t.Errorf("anomaly times since=%v raised=%v notified=%v cleared=%v, want raised and notified at %v", row.Since, row.RaisedAt, row.NotifiedAt, row.ClearedAt, now)
		}
		tell, err := decodeTell(row.Tell)
		if err != nil || !slices.Equal(tell, []rules.Role{rules.RoleOwner}) {
			t.Errorf("tell = %v (err %v), want [owner]", tell, err)
		}
		if row.Basis == "" || row.Text == "" {
			t.Errorf("anomaly basis/text = %q/%q, want both non-empty", row.Basis, row.Text)
		}

		notices := loadStandInNotices(t, f.db)
		if len(notices) != 1 {
			t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
		}
		notice := notices[0]
		if notice.ProjectID != 1 || notice.ItemID != 0 || notice.Event != notify.EventAnomaly || !notice.At.Equal(now) {
			t.Errorf("notice project=%d item=%d event=%q at=%v", notice.ProjectID, notice.ItemID, notice.Event, notice.At)
		}
		if !slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{101, 103}) {
			t.Errorf("notice recipients = %v, want [101 103]", noticeRowRecipients(t, notice))
		}
		if ids := noticeRowDataIDs(t, notice); !slices.Equal(ids, []int64{int64(row.ID)}) {
			t.Errorf("notice data ids = %v, want [%d]", ids, row.ID)
		}
		if want := fmt.Sprintf("%d  %s", row.ID, row.Text); notice.Text != want {
			t.Errorf("notice text = %q, want %q", notice.Text, want)
		}

		current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
		if err != nil {
			t.Fatalf("Current: %v", err)
		}
		if len(current) != 1 || current[0].Kind != KindNotificationShelved || current[0].Item != nil ||
			!slices.Equal(current[0].Recipients, []session.SessionID{101, 103}) {
			t.Errorf("current anomalies = %+v, want project anomaly for [101 103]", current)
		}
	})

	t.Run("separates projects and ignores project zero", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newFixture(t, now, 20*time.Minute)
		f.addProject(2, "other/repo")
		f.led.putOwners(2, 202)
		f.ext.putFacts(2, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.notifier.setShelved(
			shelvedTestChange(1, "ledger", 1, 1, "project one failed", firstFailure, secondFailure),
			shelvedTestChange(2, "external", 2, 1, "project two failed", firstFailure, secondFailure),
			shelvedTestChange(0, "train", 3, 1, "project zero failed", firstFailure, secondFailure),
		)

		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check project 1: %v", err)
		}
		req.Project = 2
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check project 2: %v", err)
		}

		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("anomalies = %d, want 2: %+v", len(rows), rows)
		}
		for _, row := range rows {
			if row.Kind != KindNotificationShelved || row.Key != "project" || row.ItemID != nil {
				t.Errorf("anomaly = %+v, want project notification-shelved", row)
			}
			switch row.ProjectID {
			case 1:
				if !strings.Contains(row.Basis, "sources=ledger") || strings.Contains(row.Basis, "project two") || strings.Contains(row.Basis, "project zero") {
					t.Errorf("project 1 basis = %q, want only project 1 facts", row.Basis)
				}
			case 2:
				if !strings.Contains(row.Basis, "sources=external") || strings.Contains(row.Basis, "project one") || strings.Contains(row.Basis, "project zero") {
					t.Errorf("project 2 basis = %q, want only project 2 facts", row.Basis)
				}
			default:
				t.Errorf("unexpected anomaly project %d: %+v", row.ProjectID, row)
			}
		}

		notices := loadStandInNotices(t, f.db)
		if len(notices) != 2 {
			t.Fatalf("notices = %d, want 2: %+v", len(notices), notices)
		}
		for _, notice := range notices {
			switch notice.ProjectID {
			case 1:
				if !slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{101, 103}) {
					t.Errorf("project 1 recipients = %v", noticeRowRecipients(t, notice))
				}
			case 2:
				if !slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{202}) {
					t.Errorf("project 2 recipients = %v", noticeRowRecipients(t, notice))
				}
			default:
				t.Errorf("unexpected notice project %d", notice.ProjectID)
			}
		}
	})

	t.Run("no rows leaves no candidate", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newFixture(t, now, 20*time.Minute)
		f.notifier.setShelved(shelvedTestChange(2, "ledger", 1, 1, "other project", firstFailure, secondFailure))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Errorf("anomalies = %+v, want none", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Errorf("notices = %+v, want none", notices)
		}
	})

	t.Run("updates, clears and reappears", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newFixture(t, now, 20*time.Minute)
		f.notifier.setShelved(shelvedTestChange(1, "external", 1, 1, "first failure", firstFailure, secondFailure))

		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 {
			t.Fatalf("anomalies after first check = %d, want 1: %+v", len(rows), rows)
		}
		first := rows[0]
		if first.RaisedAt == nil || first.NotifiedAt == nil {
			t.Fatalf("first anomaly not raised and notified: %+v", first)
		}
		if got := len(loadStandInNotices(t, f.db)); got != 1 {
			t.Fatalf("notices after first check = %d, want 1", got)
		}

		later := now.Add(time.Hour)
		f.notifier.setShelved(
			shelvedTestChange(1, "external", 1, 1, "first failure", firstFailure, secondFailure),
			shelvedTestChange(1, "ledger", 2, 1, "second failure", firstFailure.Add(-time.Hour), later),
		)
		req.Now = later
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("second check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 {
			t.Fatalf("anomalies after second check = %d, want 1: %+v", len(rows), rows)
		}
		second := rows[0]
		if second.ID != first.ID {
			t.Errorf("anomaly ID = %d, want %d", second.ID, first.ID)
		}
		if second.RaisedAt == nil || !second.RaisedAt.Equal(*first.RaisedAt) || second.NotifiedAt == nil || !second.NotifiedAt.Equal(*first.NotifiedAt) {
			t.Errorf("raised/notified changed: raised=%v notified=%v, want %v/%v", second.RaisedAt, second.NotifiedAt, first.RaisedAt, first.NotifiedAt)
		}
		if second.ClearedAt != nil {
			t.Errorf("cleared_at = %v while shelved changes remain, want nil", second.ClearedAt)
		}
		if second.Text == first.Text || second.Basis == first.Basis {
			t.Errorf("text/basis did not update: text %q -> %q, basis %q -> %q", first.Text, second.Text, first.Basis, second.Basis)
		}
		if got := len(loadStandInNotices(t, f.db)); got != 1 {
			t.Errorf("notices after update = %d, want 1 (no duplicate notice)", got)
		}

		clearedAt := later.Add(time.Hour)
		f.notifier.setShelved()
		req.Now = clearedAt
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("third check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].ID != first.ID {
			t.Fatalf("anomalies after clear = %+v, want original row %d", rows, first.ID)
		}
		if rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(clearedAt) {
			t.Errorf("cleared_at = %v, want %v", rows[0].ClearedAt, clearedAt)
		}
		current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
		if err != nil {
			t.Fatalf("Current after clear: %v", err)
		}
		if len(current) != 0 {
			t.Errorf("current after clear = %+v, want none", current)
		}
		if got := len(loadStandInNotices(t, f.db)); got != 1 {
			t.Errorf("notices after clear = %d, want 1", got)
		}

		reappear := clearedAt.Add(time.Hour)
		f.notifier.setShelved(shelvedTestChange(1, "train", 3, 1, "train failure", firstFailure, later))
		req.Now = reappear
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("fourth check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("anomalies after reappear = %d, want 2: %+v", len(rows), rows)
		}
		newest := rows[1]
		if newest.ID == first.ID || newest.RaisedAt == nil || !newest.RaisedAt.Equal(reappear) || newest.NotifiedAt == nil || !newest.NotifiedAt.Equal(reappear) || newest.ClearedAt != nil {
			t.Errorf("new anomaly = %+v, want new row raised and notified at %v", newest, reappear)
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 2 {
			t.Errorf("notices after reappear = %d, want 2", len(notices))
		} else if ids := noticeRowDataIDs(t, notices[1]); !slices.Equal(ids, []int64{int64(newest.ID)}) {
			t.Errorf("new notice ids = %v, want [%d]", ids, newest.ID)
		}
	})

	t.Run("outages and invalid rules do not freeze it", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newFixture(t, now, 20*time.Minute)
		f.ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: now.Add(-5 * time.Minute), Detail: "cannot read"})
		f.notifier.setShelved(shelvedTestChange(1, "external", 1, 1, "external failure", firstFailure, secondFailure))

		problem := "example rules file: line 1 is missing a field"
		req := checkRequest{Project: 1, Now: now, Rules: nil, RulesProblem: problem}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		kinds := make(map[Kind]anomalyRow, len(rows))
		for _, row := range rows {
			kinds[row.Kind] = row
		}
		shelved, ok := kinds[KindNotificationShelved]
		if !ok {
			t.Fatalf("missing notification-shelved anomaly with outage and invalid rules: %+v", rows)
		}
		if shelved.RaisedAt == nil || !shelved.RaisedAt.Equal(now) || shelved.NotifiedAt == nil || !shelved.NotifiedAt.Equal(now) {
			t.Errorf("notification-shelved = %+v, want raised and notified despite outage and rules problem", shelved)
		}
		if _, ok := kinds[KindExternalUnreadable]; !ok {
			t.Errorf("missing external-unreadable anomaly: %+v", rows)
		}
		if _, ok := kinds[KindRulesInvalid]; !ok {
			t.Errorf("missing rules-invalid anomaly: %+v", rows)
		}

		later := now.Add(time.Hour)
		f.notifier.setShelved(
			shelvedTestChange(1, "external", 1, 1, "external failure", firstFailure, secondFailure),
			shelvedTestChange(1, "ledger", 2, 1, "ledger failure", firstFailure, later),
		)
		req.Now = later
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("second check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		var updated anomalyRow
		for _, row := range rows {
			if row.Kind == KindNotificationShelved {
				updated = row
			}
		}
		if updated.ID != shelved.ID || updated.Text == shelved.Text || updated.Basis == shelved.Basis {
			t.Errorf("notification-shelved after update = %+v, want same ID %d with updated text/basis", updated, shelved.ID)
		}
		if updated.RaisedAt == nil || !updated.RaisedAt.Equal(now) || updated.NotifiedAt == nil || !updated.NotifiedAt.Equal(now) {
			t.Errorf("notification-shelved raised/notified changed: %+v", updated)
		}
	})

	t.Run("train source rows are held until removed", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newFixture(t, now, 20*time.Minute)
		f.notifier.setShelved(shelvedTestChange(1, "train", 8, 1, "train change failed", firstFailure, secondFailure))

		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].Kind != KindNotificationShelved || rows[0].RaisedAt == nil {
			t.Fatalf("anomalies = %+v, want raised notification-shelved for train source", rows)
		}
		first := rows[0]

		later := now.Add(time.Hour)
		req.Now = later
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("second check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].ID != first.ID || rows[0].ClearedAt != nil {
			t.Errorf("anomalies while train row remains = %+v, want row %d still live", rows, first.ID)
		}
		if got := len(loadStandInNotices(t, f.db)); got != 1 {
			t.Errorf("notices = %d, want 1", got)
		}

		removed := later.Add(time.Hour)
		f.notifier.setShelved()
		req.Now = removed
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("third check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(removed) {
			t.Errorf("anomalies after train row removed = %+v, want cleared at %v", rows, removed)
		}
	})

	t.Run("shelved error leaves state unchanged", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newFixture(t, now, 20*time.Minute)
		f.notifier.setShelved(shelvedTestChange(1, "external", 1, 1, "external failure", firstFailure, secondFailure))
		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		beforeRows := loadCheckAnomalies(t, f.db)
		beforeNotices := loadStandInNotices(t, f.db)
		beforePos, beforePosOK := checkFlowPosition(t, f.db, 1)

		shelvedErr := errors.New("shelved read failed")
		f.notifier.setShelvedErr(shelvedErr)
		req.Now = now.Add(time.Hour)
		err := f.svc.check(t.Context(), req)
		if !errors.Is(err, shelvedErr) {
			t.Fatalf("check error = %v, want %v", err, shelvedErr)
		}
		afterRows := loadCheckAnomalies(t, f.db)
		if len(afterRows) != len(beforeRows) || (len(afterRows) > 0 && (afterRows[0].Text != beforeRows[0].Text || afterRows[0].Basis != beforeRows[0].Basis || afterRows[0].NotifiedAt == nil || beforeRows[0].NotifiedAt == nil || !afterRows[0].NotifiedAt.Equal(*beforeRows[0].NotifiedAt))) {
			t.Errorf("anomalies changed after Shelved error: before %+v after %+v", beforeRows, afterRows)
		}
		if afterNotices := loadStandInNotices(t, f.db); len(afterNotices) != len(beforeNotices) {
			t.Errorf("notices changed after Shelved error: before %d after %d", len(beforeNotices), len(afterNotices))
		}
		afterPos, afterPosOK := checkFlowPosition(t, f.db, 1)
		posAtChanged := (beforePos.At == nil) != (afterPos.At == nil) || (beforePos.At != nil && !beforePos.At.Equal(*afterPos.At))
		if beforePosOK != afterPosOK || (beforePosOK && (beforePos.Seq != afterPos.Seq || posAtChanged)) {
			t.Errorf("flow position changed after Shelved error: before %+v (present %v) after %+v (present %v)", beforePos, beforePosOK, afterPos, afterPosOK)
		}
	})

	t.Run("missing notifier returns an error", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newFixture(t, now, 20*time.Minute)
		f.svc.notifier = nil
		err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)})
		if err == nil || !strings.Contains(err.Error(), "notify") {
			t.Fatalf("check error = %v, want missing notify service error", err)
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Errorf("anomalies created without notifier: %+v", rows)
		}
	})
}

func newShelvedNoticeFixture(t *testing.T, now time.Time, grace time.Duration) *checkFixture {
	t.Helper()
	f := newCheckFixture(t, now, Options{Interval: time.Minute, Grace: grace})
	f.addProject(1, "example/app")
	f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
	return f
}

func TestNotificationShelvedNotice(t *testing.T) {
	t.Parallel()

	t.Run("content and recipients", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newShelvedNoticeFixture(t, now, 20*time.Minute)
		f.led.putOwners(1, 103, 101)
		earliest := now.Add(-4 * time.Hour)
		f.notifier.setShelved(
			shelvedTestChange(1, "external", 2, 2, "bad payload", earliest, now.Add(-2*time.Hour)),
			shelvedTestChange(1, "ledger", 1, 1, "older ledger error", now.Add(-3*time.Hour), now.Add(-time.Hour)),
		)
		wantText := fmt.Sprintf("example/app: 2 shelved notification changes from external, ledger; first failed at %s; latest error: older ledger error", clock.Local(earliest).Format(time.RFC3339))

		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
			t.Fatalf("check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 {
			t.Fatalf("anomalies = %d, want 1: %+v", len(rows), rows)
		}
		row := rows[0]
		if row.Text != wantText {
			t.Errorf("anomaly text = %q, want %q", row.Text, wantText)
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 1 {
			t.Fatalf("notices = %d, want 1: %+v", len(notices), notices)
		}
		notice := notices[0]
		if notice.ProjectID != 1 || notice.ItemID != 0 || notice.Event != notify.EventAnomaly || !notice.At.Equal(now) {
			t.Errorf("notice project=%d item=%d event=%q at=%v", notice.ProjectID, notice.ItemID, notice.Event, notice.At)
		}
		if want := fmt.Sprintf("%d  %s", row.ID, wantText); notice.Text != want {
			t.Errorf("notice text = %q, want %q", notice.Text, want)
		}
		if ids := noticeRowDataIDs(t, notice); !slices.Equal(ids, []int64{int64(row.ID)}) {
			t.Errorf("notice data ids = %v, want [%d]", ids, row.ID)
		}
		if !slices.Equal(noticeRowRecipients(t, notice), []session.SessionID{101, 103}) {
			t.Errorf("notice recipients = %v, want [101 103]", noticeRowRecipients(t, notice))
		}
		if strings.Contains(notice.Text, "engineer") || strings.Contains(notice.Text, "architect") {
			t.Errorf("notice text contains session names: %q", notice.Text)
		}

		f.led.putOwners(1, 202)
		current, err := f.svc.Current(f.db, []external.ProjectID{1}, nil)
		if err != nil {
			t.Fatalf("Current after owner switch: %v", err)
		}
		if len(current) != 1 || !slices.Equal(current[0].Recipients, []session.SessionID{202}) {
			t.Errorf("current after owner switch = %+v, want recipients [202]", current)
		}
		if again := loadStandInNotices(t, f.db); len(again) != 1 || !slices.Equal(noticeRowRecipients(t, again[0]), []session.SessionID{101, 103}) {
			t.Errorf("published notice recipients changed after owner switch: %+v", again)
		}
	})

	t.Run("single row uses its own facts", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newShelvedNoticeFixture(t, now, 20*time.Minute)
		f.led.putOwners(1, 55)
		first := now.Add(-2 * time.Hour)
		last := now.Add(-30 * time.Minute)
		f.notifier.setShelved(shelvedTestChange(1, "train", 3, 4, "train change failed", first, last))
		wantText := fmt.Sprintf("example/app: 1 shelved notification changes from train; first failed at %s; latest error: train change failed", clock.Local(first).Format(time.RFC3339))

		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
			t.Fatalf("check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].Text != wantText {
			t.Fatalf("anomalies = %+v, want text %q", rows, wantText)
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 1 || !slices.Equal(noticeRowRecipients(t, notices[0]), []session.SessionID{55}) {
			t.Fatalf("notices = %+v, want one notice to [55]", notices)
		}
	})

	t.Run("empty recipients notified later", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newShelvedNoticeFixture(t, now, 20*time.Minute)
		f.notifier.setShelved(shelvedTestChange(1, "external", 1, 1, "external failure", now.Add(-time.Hour), now.Add(-time.Minute)))
		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].RaisedAt == nil || rows[0].NotifiedAt != nil {
			t.Fatalf("anomalies without owners = %+v, want raised notification-shelved without notified_at", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Fatalf("notices without owners = %+v, want none", notices)
		}

		f.led.putOwners(1, 55)
		later := now.Add(time.Minute)
		req.Now = later
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("second check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(later) || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(now) {
			t.Errorf("anomaly after owner exists = %+v, want raised at %v and notified at %v", rows, now, later)
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 1 || !slices.Equal(noticeRowRecipients(t, notices[0]), []session.SessionID{55}) {
			t.Fatalf("notices after owner exists = %+v, want one to [55]", notices)
		}
	})

	t.Run("change keeps one notice and clear adds none", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newShelvedNoticeFixture(t, now, 20*time.Minute)
		f.led.putOwners(1, 101)
		f.notifier.setShelved(shelvedTestChange(1, "external", 1, 1, "first failure", now.Add(-2*time.Hour), now.Add(-time.Hour)))
		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("first check: %v", err)
		}
		firstRows := loadCheckAnomalies(t, f.db)
		if len(firstRows) != 1 {
			t.Fatalf("anomalies = %+v, want 1", firstRows)
		}
		if got := len(loadStandInNotices(t, f.db)); got != 1 {
			t.Fatalf("notices after first check = %d, want 1", got)
		}

		later := now.Add(time.Hour)
		f.notifier.setShelved(
			shelvedTestChange(1, "external", 1, 1, "first failure", now.Add(-2*time.Hour), now.Add(-time.Hour)),
			shelvedTestChange(1, "ledger", 2, 1, "second failure", now.Add(-2*time.Hour), later),
		)
		req.Now = later
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("second check: %v", err)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].ID != firstRows[0].ID || rows[0].Text == firstRows[0].Text {
			t.Errorf("anomalies after update = %+v, want same row %d with updated text", rows, firstRows[0].ID)
		}
		if rows[0].NotifiedAt == nil || firstRows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(*firstRows[0].NotifiedAt) {
			t.Errorf("notified_at changed on update: %v -> %v", firstRows[0].NotifiedAt, rows[0].NotifiedAt)
		}
		if got := len(loadStandInNotices(t, f.db)); got != 1 {
			t.Errorf("notices after update = %d, want 1", got)
		}

		cleared := later.Add(time.Hour)
		f.notifier.setShelved()
		req.Now = cleared
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("third check: %v", err)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].ClearedAt == nil || !rows[0].ClearedAt.Equal(cleared) {
			t.Errorf("anomalies after clear = %+v, want cleared at %v", rows, cleared)
		}
		if got := len(loadStandInNotices(t, f.db)); got != 1 {
			t.Errorf("notices after clear = %d, want no new notice", got)
		}
	})
}

func TestCheckPublishedAfterCommit(t *testing.T) {
	t.Parallel()

	now := checkBase
	f := newShelvedNoticeFixture(t, now, 20*time.Minute)
	f.led.putOwners(1, 101)
	f.ext.putOutages(1, external.Outage{Source: external.SourceGitHub, From: now.Add(-5 * time.Minute), Detail: "cannot read"})
	f.notifier.setShelved(shelvedTestChange(1, "external", 1, 1, "external failure", now.Add(-time.Hour), now.Add(-time.Minute)))

	var hookCalls int
	f.notifier.setPublishedHook(func() {
		hookCalls++
		checkNoOpenTransaction(t, f.db)
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 2 {
			t.Errorf("Published saw %d committed anomalies, want 2: %+v", len(rows), rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 2 {
			t.Errorf("Published saw %d committed notices, want 2: %+v", len(notices), notices)
		}
	})

	if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
		t.Fatalf("check: %v", err)
	}
	if hookCalls != 1 || f.notifier.publishedCallCount() != 1 {
		t.Errorf("Published calls hook=%d total=%d, want 1", hookCalls, f.notifier.publishedCallCount())
	}
	if rows := loadCheckAnomalies(t, f.db); len(rows) != 2 {
		t.Errorf("anomalies = %d, want 2: %+v", len(rows), rows)
	}
	if notices := loadStandInNotices(t, f.db); len(notices) != 2 {
		t.Errorf("notices = %d, want 2: %+v", len(notices), notices)
	}
}

func TestCheckPublishedNotOnErrors(t *testing.T) {
	t.Parallel()

	t.Run("publish error", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newShelvedNoticeFixture(t, now, 20*time.Minute)
		f.led.putOwners(1, 101)
		f.notifier.setShelved(shelvedTestChange(1, "external", 1, 1, "external failure", now.Add(-time.Hour), now.Add(-time.Minute)))
		publishErr := errors.New("notify unavailable")
		f.notifier.setHook(func(tx *gorm.DB, n notify.Notice) error { return publishErr })
		err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)})
		if !errors.Is(err, publishErr) {
			t.Fatalf("check error = %v, want %v", err, publishErr)
		}
		if got := f.notifier.publishedCallCount(); got != 0 {
			t.Errorf("Published calls = %d, want 0 after publish error", got)
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Errorf("anomalies after publish error = %+v, want none", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Errorf("notices after publish error = %+v, want none", notices)
		}
	})

	t.Run("write rollback after publish", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		fault := dbtest.NewWriteFault()
		faultModule := core.Module{
			Name:      "test-check-published-write-fault",
			Resources: []any{fault.Plugin()},
		}
		db := dbtest.Open(t, Module(Options{}), standInNoticeTableModule(t), faultModule)
		f := newCheckFixtureOnDB(t, db, now, Options{Interval: time.Minute, Grace: 20 * time.Minute})
		f.addProject(1, "example/app")
		f.ext.putFacts(1, external.Facts{ReadAt: checkReadAt(now.Add(-time.Minute))})
		f.led.putOwners(1, 101)
		f.notifier.setShelved(shelvedTestChange(1, "external", 1, 1, "external failure", now.Add(-time.Hour), now.Add(-time.Minute)))

		fault.Arm(4)
		err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)})
		if err == nil {
			t.Fatal("check succeeded with an injected write failure")
		}
		if !fault.Fired() {
			t.Fatalf("write fault did not fire for the fourth write: %v", err)
		}
		if got := f.notifier.publishedCallCount(); got != 0 {
			t.Errorf("Published calls = %d, want 0 after rolled-back write", got)
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Errorf("anomalies after rolled-back write = %+v, want none", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Errorf("notices after rolled-back write = %+v, want none", notices)
		}
	})

	t.Run("clock rollback", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newShelvedNoticeFixture(t, now, 20*time.Minute)
		f.led.putOwners(1, 101)
		f.notifier.setShelved(shelvedTestChange(1, "external", 1, 1, "external failure", now.Add(-time.Hour), now.Add(-time.Minute)))
		earlier := now.Add(-time.Hour)
		if err := f.db.Create(&positionRow{Name: positionNameAlive, ProjectID: 0, At: &earlier}).Error; err != nil {
			t.Fatalf("insert alive position: %v", err)
		}
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if got := f.notifier.publishedCallCount(); got != 0 {
			t.Errorf("Published calls = %d, want 0 after clock rollback", got)
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 0 {
			t.Errorf("anomalies after clock rollback = %+v, want none", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Errorf("notices after clock rollback = %+v, want none", notices)
		}
	})

	t.Run("no notices", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newShelvedNoticeFixture(t, now, 20*time.Minute)
		f.notifier.setShelved(shelvedTestChange(1, "external", 1, 1, "external failure", now.Add(-time.Hour), now.Add(-time.Minute)))
		if err := f.svc.check(t.Context(), checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t)}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if rows := loadCheckAnomalies(t, f.db); len(rows) != 1 {
			t.Fatalf("anomalies = %+v, want 1 raised without recipients", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Fatalf("notices = %+v, want none without recipients", notices)
		}
		if got := f.notifier.publishedCallCount(); got != 0 {
			t.Errorf("Published calls = %d, want 0 when nothing was published", got)
		}
	})
}

func TestCheckNotificationShelvedImmediate(t *testing.T) {
	t.Parallel()

	seedShelved := func(t *testing.T, f *checkFixture, now time.Time, text string, notified bool) anomalyRow {
		t.Helper()
		raised := now.Add(-time.Hour)
		row := anomalyRow{
			ProjectID: 1,
			Kind:      KindNotificationShelved,
			Key:       "project",
			Since:     raised,
			Text:      text,
			Tell:      listTestTell(t, rules.RoleOwner),
			Basis:     listTestBasis(t, "old basis"),
			RaisedAt:  &raised,
		}
		if notified {
			row.NotifiedAt = &raised
		}
		if err := f.db.Create(&row).Error; err != nil {
			t.Fatalf("insert notification-shelved anomaly: %v", err)
		}
		return row
	}

	t.Run("keeps notified row and still checks item anomalies", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newShelvedNoticeFixture(t, now, 20*time.Minute)
		f.led.putOwners(1, 101)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Completed task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 101})
		f.led.putItem(ledger.Item{ID: 11, Parent: 10, Project: 1, Kind: ledger.KindUnit, Title: "Ended unit", Issue: 41, Status: ledger.EventLanded, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 101})
		f.led.putEvents(11,
			ledger.EventRecord{ID: 1, Item: 11, Event: ledger.EventCreated, ChangesStatus: true, At: now.Add(-3 * time.Hour)},
			ledger.EventRecord{ID: 2, Item: 11, Event: ledger.EventStarted, ChangesStatus: true, At: now.Add(-2 * time.Hour)},
			ledger.EventRecord{ID: 3, Item: 11, Event: ledger.EventLanded, ChangesStatus: true, At: now.Add(-time.Hour)},
		)
		f.ext.putFacts(1, external.Facts{
			Issues: []external.Issue{{Number: 41, Title: "Still-open issue", Open: true}},
			ReadAt: checkReadAt(now.Add(-time.Minute)),
		})
		seeded := seedShelved(t, f, now, "old shelved text", true)
		oldBasis := seeded.Basis
		f.notifier.setShelved(
			shelvedTestChange(1, "external", 1, 1, "new failure", now.Add(-time.Hour), now.Add(-time.Minute)),
			shelvedTestChange(1, "ledger", 2, 1, "another failure", now.Add(-2*time.Hour), now.Add(-time.Minute)),
		)

		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t), Task: 10}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("immediate check: %v", err)
		}
		if got := f.notifier.shelvedCallCount(); got != 0 {
			t.Errorf("Shelved calls during immediate check = %d, want 0", got)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("anomalies = %d, want seeded notification-shelved and issue-left-open: %+v", len(rows), rows)
		}
		var foundSeed, foundIssue bool
		for _, row := range rows {
			switch {
			case row.ID == seeded.ID:
				foundSeed = true
				if row.Text != "old shelved text" || row.Basis != oldBasis {
					t.Errorf("seeded row text/basis changed: %q/%q, want old text/base", row.Text, row.Basis)
				}
				if row.RaisedAt == nil || !row.RaisedAt.Equal(*seeded.RaisedAt) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(*seeded.NotifiedAt) || row.ClearedAt != nil {
					t.Errorf("seeded row times changed: %+v", row)
				}
			case row.Kind == KindIssueLeftOpen:
				foundIssue = true
				if row.ItemID == nil || ledger.ItemID(*row.ItemID) != 11 || row.RaisedAt == nil || !row.RaisedAt.Equal(now) || row.NotifiedAt == nil || !row.NotifiedAt.Equal(now) {
					t.Errorf("issue-left-open row = %+v, want item 11 raised and notified at %v", row, now)
				}
				noticeIDs := []int64{int64(row.ID)}
				notices := loadStandInNotices(t, f.db)
				if len(notices) != 1 || !slices.Equal(noticeRowDataIDs(t, notices[0]), noticeIDs) {
					t.Errorf("notices = %+v, want one notice for issue-left-open %d only", notices, row.ID)
				}
			}
		}
		if !foundSeed || !foundIssue {
			t.Errorf("anomalies = %+v, want seeded row %d and issue-left-open", rows, seeded.ID)
		}
		if pos, ok := checkFlowPosition(t, f.db, 1); ok {
			t.Errorf("immediate check advanced flow position: %+v", pos)
		}
	})

	t.Run("does not clear notified row when shelved is empty", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newShelvedNoticeFixture(t, now, 20*time.Minute)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Completed task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour)})
		seeded := seedShelved(t, f, now, "old shelved text", true)
		oldBasis := seeded.Basis
		f.notifier.setShelved()

		req := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t), Task: 10}
		if err := f.svc.check(t.Context(), req); err != nil {
			t.Fatalf("immediate check: %v", err)
		}
		if got := f.notifier.shelvedCallCount(); got != 0 {
			t.Errorf("Shelved calls during immediate check = %d, want 0", got)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].ID != seeded.ID {
			t.Fatalf("anomalies = %+v, want only seeded row %d", rows, seeded.ID)
		}
		if rows[0].ClearedAt != nil || rows[0].Text != "old shelved text" || rows[0].Basis != oldBasis || rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(*seeded.NotifiedAt) {
			t.Errorf("seeded row changed after immediate check: %+v", rows[0])
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Errorf("notices = %+v, want none", notices)
		}
	})

	t.Run("keeps unnotified row until scheduled check", func(t *testing.T) {
		t.Parallel()

		now := checkBase
		f := newShelvedNoticeFixture(t, now, 20*time.Minute)
		f.led.putOwners(1, 101)
		f.led.putItem(ledger.Item{ID: 10, Project: 1, Kind: ledger.KindTask, Title: "Completed task", Status: ledger.EventCompleted, Ended: true, EndedAt: now.Add(-time.Hour), Owner: 101})
		seeded := seedShelved(t, f, now, "stale shelved text", false)
		f.notifier.setShelved(shelvedTestChange(1, "external", 1, 1, "new failure", now.Add(-time.Hour), now.Add(-time.Minute)))

		immediate := checkRequest{Project: 1, Now: now, Rules: checkEmptyRules(t), Task: 10}
		if err := f.svc.check(t.Context(), immediate); err != nil {
			t.Fatalf("immediate check: %v", err)
		}
		if got := f.notifier.shelvedCallCount(); got != 0 {
			t.Errorf("Shelved calls during immediate check = %d, want 0", got)
		}
		rows := loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].ID != seeded.ID || rows[0].NotifiedAt != nil || rows[0].ClearedAt != nil || rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(*seeded.RaisedAt) {
			t.Fatalf("unnotified row after immediate check = %+v, want unchanged", rows)
		}
		if notices := loadStandInNotices(t, f.db); len(notices) != 0 {
			t.Fatalf("notices after immediate check = %+v, want none", notices)
		}

		later := now.Add(time.Minute)
		scheduled := checkRequest{Project: 1, Now: later, Rules: checkEmptyRules(t)}
		if err := f.svc.check(t.Context(), scheduled); err != nil {
			t.Fatalf("scheduled check: %v", err)
		}
		if got := f.notifier.shelvedCallCount(); got != 1 {
			t.Errorf("Shelved calls after scheduled check = %d, want 1", got)
		}
		rows = loadCheckAnomalies(t, f.db)
		if len(rows) != 1 || rows[0].ID != seeded.ID {
			t.Fatalf("anomalies after scheduled check = %+v, want row %d", rows, seeded.ID)
		}
		if rows[0].NotifiedAt == nil || !rows[0].NotifiedAt.Equal(later) {
			t.Errorf("notified_at = %v, want %v", rows[0].NotifiedAt, later)
		}
		if rows[0].RaisedAt == nil || !rows[0].RaisedAt.Equal(*seeded.RaisedAt) {
			t.Errorf("raised_at changed by scheduled notify: %v, want %v", rows[0].RaisedAt, seeded.RaisedAt)
		}
		if rows[0].Text == "stale shelved text" {
			t.Errorf("scheduled check did not update stale text: %q", rows[0].Text)
		}
		notices := loadStandInNotices(t, f.db)
		if len(notices) != 1 || !slices.Equal(noticeRowDataIDs(t, notices[0]), []int64{int64(seeded.ID)}) {
			t.Errorf("notices after scheduled check = %+v, want one for %d", notices, seeded.ID)
		}
	})
}
