package ledger

import (
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/session"
)

// TestDecisionCorrectionsReadsHistory checks multiple decisions, ordering by
// correction time and ID, resolved session names, raw before fields, empty
// slices, project scoping and unknown IDs.
func TestDecisionCorrectionsReadsHistory(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	base := e.f.clock.Now()
	decisionA := e.seedDecision(decisionRow{
		ProjectID: e.app, At: base, By: e.sidPtr("architect"),
		Source: "user", Question: "Ship?", Choice: "yes",
	})
	decisionB := e.seedDecision(decisionRow{
		ProjectID: e.app, At: base, By: e.sidPtr("architect"),
		Source: "user", Question: "Wait?", Choice: "no",
	})
	otherDecision := e.seedDecision(decisionRow{
		ProjectID: e.web, At: base, By: e.sidPtr("web-architect"),
		Source: "user", Question: "Web?", Choice: "no",
	})
	e.write(func(tx *gorm.DB) error {
		rows := []correctionRow{
			{
				ProjectID: e.app, DecisionID: &decisionA, At: base.Add(2 * time.Minute),
				By: e.sidPtr("architect"), Why: "late first",
				Before: `{"question":"old late","extra":{"nested":true}}`,
			},
			{
				ProjectID: e.app, DecisionID: &decisionA, At: base.Add(time.Minute),
				By: e.sidPtr("engineer-1"), Why: "early second",
				Before: `{"question":"old early","choice":"old choice"}`,
			},
			{
				ProjectID: e.app, DecisionID: &decisionA, At: base.Add(time.Minute),
				By: nil, Why: "tie third",
				Before: `{"choice":"service choice"}`,
			},
			{
				ProjectID: e.web, DecisionID: &decisionA, At: base.Add(3 * time.Minute),
				By: e.sidPtr("engineer-2"), Why: "wrong project",
				Before: `{"question":"wrong project"}`,
			},
			{
				ProjectID: e.web, DecisionID: &otherDecision, At: base.Add(time.Minute),
				By: e.sidPtr("web-architect"), Why: "web correction",
				Before: `{"question":"old web"}`,
			},
		}
		for i := range rows {
			if err := tx.Create(&rows[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})

	got, err := e.f.svc.DecisionCorrections(e.f.db, e.app, []DecisionID{decisionA, decisionB, decisionA, 999999})
	if err != nil {
		t.Fatalf("DecisionCorrections: %v", err)
	}
	if _, ok := got[decisionB]; !ok {
		t.Fatalf("DecisionCorrections has no entry for uncorrected decision %d", decisionB)
	}
	if list := got[decisionB]; list == nil || len(list) != 0 {
		t.Errorf("uncorrected decision corrections = %#v, want non-nil empty slice", list)
	}
	if _, ok := got[999999]; ok {
		t.Errorf("DecisionCorrections included unknown decision ID")
	}
	if _, ok := got[otherDecision]; ok {
		t.Errorf("DecisionCorrections included another project's decision")
	}
	list := got[decisionA]
	if len(list) != 3 {
		t.Fatalf("decision A corrections = %#v, want 3", list)
	}
	if list[0].Why != "early second" || list[1].Why != "tie third" || list[2].Why != "late first" {
		t.Errorf("decision A correction order = [%q, %q, %q], want early, tie, late",
			list[0].Why, list[1].Why, list[2].Why)
	}
	if !list[0].At.Equal(base.Add(time.Minute)) || list[0].By != "engineer-1" ||
		!list[1].At.Equal(base.Add(time.Minute)) || list[1].By != "service" ||
		!list[2].At.Equal(base.Add(2*time.Minute)) || list[2].By != "architect" {
		t.Errorf("decision A correction fields = %+v", list)
	}
	if string(list[0].Before["question"]) != `"old early"` ||
		string(list[0].Before["choice"]) != `"old choice"` ||
		string(list[1].Before["choice"]) != `"service choice"` ||
		string(list[2].Before["question"]) != `"old late"` ||
		string(list[2].Before["extra"]) != `{"nested":true}` {
		t.Errorf("decision A correction before = %+v", list)
	}

	empty, err := e.f.svc.DecisionCorrections(e.f.db, e.app, nil)
	if err != nil {
		t.Fatalf("DecisionCorrections(nil): %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Errorf("DecisionCorrections(nil) = %#v, want non-nil empty map", empty)
	}

	scoped, err := e.f.svc.DecisionCorrections(e.f.db, e.app, []DecisionID{otherDecision})
	if err != nil {
		t.Fatalf("DecisionCorrections(other project): %v", err)
	}
	if len(scoped) != 0 {
		t.Errorf("DecisionCorrections for other project = %#v, want no entries", scoped)
	}
}

// TestDecisionCorrectionsErrors checks that missing session names and
// malformed before content return errors consistent with ledger.show.
func TestDecisionCorrectionsErrors(t *testing.T) {
	t.Parallel()
	t.Run("missing session name", func(t *testing.T) {
		e := newShowEnv(t)
		base := e.f.clock.Now()
		decision := e.seedDecision(decisionRow{
			ProjectID: e.app, At: base, By: e.sidPtr("architect"),
			Source: "user", Question: "Ship?", Choice: "yes",
		})
		missing := session.SessionID(999)
		e.write(func(tx *gorm.DB) error {
			return tx.Create(&correctionRow{
				ProjectID: e.app, DecisionID: &decision, At: base.Add(time.Minute),
				By: &missing, Why: "missing recorder", Before: `{"question":"old"}`,
			}).Error
		})
		got, err := e.f.svc.DecisionCorrections(e.f.db, e.app, []DecisionID{decision})
		if err == nil {
			t.Fatalf("DecisionCorrections succeeded with missing session name: %#v", got)
		}
		if !strings.Contains(err.Error(), "session 999 has no name") {
			t.Errorf("error = %v, want missing session 999 name", err)
		}
	})
	t.Run("bad before JSON", func(t *testing.T) {
		e := newShowEnv(t)
		base := e.f.clock.Now()
		decision := e.seedDecision(decisionRow{
			ProjectID: e.app, At: base, By: e.sidPtr("architect"),
			Source: "user", Question: "Ship?", Choice: "yes",
		})
		e.write(func(tx *gorm.DB) error {
			return tx.Create(&correctionRow{
				ProjectID: e.app, DecisionID: &decision, At: base.Add(time.Minute),
				By: e.sidPtr("architect"), Why: "bad before", Before: `{"question":`,
			}).Error
		})
		got, err := e.f.svc.DecisionCorrections(e.f.db, e.app, []DecisionID{decision})
		if err == nil {
			t.Fatalf("DecisionCorrections succeeded with malformed before: %#v", got)
		}
		if !strings.Contains(err.Error(), "decoding correction") {
			t.Errorf("error = %v, want decoding correction error", err)
		}
	})
}

// TestDecisionCorrectionsJoinsCallerTransaction checks the read sees
// uncommitted rows in the caller's transaction.
func TestDecisionCorrectionsJoinsCallerTransaction(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	tx := e.f.db.Begin()
	if tx.Error != nil {
		t.Fatalf("beginning transaction: %v", tx.Error)
	}
	defer func() { _ = tx.Rollback().Error }()
	base := e.f.clock.Now()
	decision := decisionRow{
		ProjectID: e.app, At: base, By: e.sidPtr("architect"),
		Source: "user", Question: "Tx decision", Choice: "yes",
	}
	if err := tx.Create(&decision).Error; err != nil {
		t.Fatalf("creating uncommitted decision: %v", err)
	}
	decisionID := decision.ID
	correction := correctionRow{
		ProjectID: e.app, DecisionID: &decisionID, At: base.Add(time.Minute),
		By: e.sidPtr("engineer-1"), Why: "tx correction", Before: `{"question":"Tx decision"}`,
	}
	if err := tx.Create(&correction).Error; err != nil {
		t.Fatalf("creating uncommitted correction: %v", err)
	}
	got, err := e.f.svc.DecisionCorrections(tx, e.app, []DecisionID{decisionID})
	if err != nil {
		t.Fatalf("DecisionCorrections in caller transaction: %v", err)
	}
	list := got[decisionID]
	if len(list) != 1 || list[0].Why != "tx correction" || list[0].By != "engineer-1" ||
		string(list[0].Before["question"]) != `"Tx decision"` {
		t.Errorf("DecisionCorrections in caller transaction = %#v, want uncommitted correction", got)
	}
}
