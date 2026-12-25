package reconcile

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

type checked struct {
	Project external.ProjectID
	Now     time.Time
	Result  judgement
	Scope   map[ledger.ItemID]bool
	Waits   []ledger.Wait // open waits read for this check; nil loads from the ledger when resolving recipients
}

type listActionType int

const (
	listKeep listActionType = iota
	listUpdate
	listRaise
	listClear
	listDelete
	listCreateWatch
	listCreateRaise
)

type listAction struct {
	Action    listActionType
	Row       anomalyRow
	Candidate candidate
	RaisedAt  time.Time
}

type listInput struct {
	Now         time.Time
	Grace       time.Duration
	Project     external.ProjectID
	Rows        []anomalyRow
	Result      judgement
	Scope       map[ledger.ItemID]bool
	Outages     []external.Outage
	LatestGapTo time.Time
}

func compareList(in listInput) ([]listAction, error) {
	frozen := newFreezeSet(in.Result.Frozen)
	inScope := func(item ledger.ItemID) bool {
		return len(in.Scope) == 0 || (item != 0 && in.Scope[item])
	}

	candidates := make(map[candidateKey]candidate)
	candidateOrder := make([]candidate, 0, len(in.Result.Found))
	for _, cand := range in.Result.Found {
		if !inScope(cand.Item) {
			continue
		}
		if _, exists := candidates[cand.candidateKey]; exists {
			return nil, fmt.Errorf("duplicate candidate in judgement: kind %s, key %s", cand.Kind, cand.Key)
		}
		candidates[cand.candidateKey] = cand
		candidateOrder = append(candidateOrder, cand)
	}

	actions := make([]listAction, 0, len(in.Rows)+len(candidateOrder))
	skipped := make(map[candidateKey]bool)
	matched := make(map[candidateKey]bool)

	for _, row := range in.Rows {
		key := candidateKey{Kind: row.Kind, Key: row.Key}
		if row.ClearedAt != nil {
			actions = append(actions, listAction{Action: listKeep, Row: row})
			continue
		}
		if row.DismissedAt != nil && !row.DismissedAt.Before(in.Now) {
			skipped[key] = true
			actions = append(actions, listAction{Action: listKeep, Row: row})
			continue
		}
		if !inScope(row.itemID()) {
			actions = append(actions, listAction{Action: listKeep, Row: row})
			continue
		}
		if frozen.frozen(key) {
			actions = append(actions, listAction{Action: listKeep, Row: row})
			continue
		}

		cand, found := candidates[key]
		if found {
			matched[key] = true
		}
		switch {
		case row.DismissedAt != nil:
			if !found {
				if dismissedClearsWhenGone(row.Kind) {
					actions = append(actions, listAction{Action: listClear, Row: row})
				} else {
					actions = append(actions, listAction{Action: listKeep, Row: row})
				}
				continue
			}
			changed, err := basisChanged(cand, row.DismissedBasis)
			if err != nil {
				return nil, err
			}
			if !changed {
				actions = append(actions, listAction{Action: listKeep, Row: row})
				continue
			}
			actions = append(actions, listAction{Action: listClear, Row: row})
			actions = append(actions, newRowAction(cand, in))
		case row.RaisedAt == nil:
			if !found {
				actions = append(actions, listAction{Action: listDelete, Row: row})
				continue
			}
			if raiseDue(cand, row.Since, in) {
				actions = append(actions, listAction{Action: listRaise, Row: row, Candidate: cand, RaisedAt: in.Now})
			} else {
				actions = append(actions, listAction{Action: listUpdate, Row: row, Candidate: cand})
			}
		default:
			if !found {
				actions = append(actions, listAction{Action: listClear, Row: row})
			} else {
				actions = append(actions, listAction{Action: listUpdate, Row: row, Candidate: cand})
			}
		}
	}

	for _, cand := range candidateOrder {
		key := cand.candidateKey
		if matched[key] || skipped[key] || frozen.frozen(key) {
			continue
		}
		actions = append(actions, newRowAction(cand, in))
	}
	return actions, nil
}

func dismissedClearsWhenGone(kind Kind) bool {
	switch kind {
	case KindBranchMissing, KindContentIncorrect, KindOriginConflict, KindOriginUnrecorded, KindOriginUnknown,
		KindLongDependencyChain, KindParallelismImbalance, KindSharedIdlePrerequisite, KindTaskCloseoutGate:
		return true
	default:
		return false
	}
}

func newRowAction(cand candidate, in listInput) listAction {
	since := in.Now
	if !cand.GraceFrom.IsZero() {
		since = cand.GraceFrom
	}
	if raiseDue(cand, since, in) {
		return listAction{Action: listCreateRaise, Candidate: cand, RaisedAt: in.Now}
	}
	return listAction{Action: listCreateWatch, Candidate: cand}
}

func raiseDue(cand candidate, since time.Time, in listInput) bool {
	if len(in.Scope) > 0 || !cand.Grace {
		return true
	}
	if in.LatestGapTo.After(in.Now) {
		return false
	}
	start := since
	if recovery := latestRecovery(in.Outages, cand.Sources); recovery.After(start) {
		start = recovery
	}
	if in.LatestGapTo.After(start) {
		start = in.LatestGapTo
	}
	return in.Now.Sub(start) >= in.Grace
}

func basisChanged(cand candidate, stored *string) (bool, error) {
	if cand.Basis == "" {
		return false, nil
	}
	var old storedBasis
	if stored != nil {
		decoded, err := decodeBasis(*stored)
		if err != nil {
			return false, err
		}
		old = decoded
	}
	if cand.Kind == KindContentIncorrect {
		return contentBasisAdded(cand.Basis, old.Basis), nil
	}
	if cand.Kind == KindSizeDrift {
		return sizeDriftBasisChanged(cand.Basis, old.Basis), nil
	}
	if cand.Basis != old.Basis {
		return true, nil
	}
	for _, tip := range cand.Tips {
		seen := false
		for _, oldTip := range old.Tips {
			if ledger.SameCommit(tip, oldTip) {
				seen = true
				break
			}
		}
		if !seen {
			return true, nil
		}
	}
	return false, nil
}

func contentBasisAdded(candidate, old string) bool {
	if candidate == "" {
		return false
	}
	seen := make(map[string]bool)
	for _, id := range strings.Split(old, contentBasisSeparator) {
		if id != "" {
			seen[id] = true
		}
	}
	for _, id := range strings.Split(candidate, contentBasisSeparator) {
		if id != "" && !seen[id] {
			return true
		}
	}
	return false
}

func (s *service) apply(tx *gorm.DB, c checked) ([]Anomaly, error) {
	var rows []anomalyRow
	if err := tx.Model(&anomalyRow{}).
		Where("project_id = ? AND cleared_at IS NULL", c.Project).
		Order("id").
		Find(&rows).Error; err != nil {
		return nil, err
	}

	var outages []external.Outage
	if since, ok := outageSince(rows, c.Result.Found); ok {
		var err error
		outages, err = s.external.Outages(tx, c.Project, since)
		if err != nil {
			return nil, err
		}
	}
	gapEnd, err := latestGapEnd(tx)
	if err != nil {
		return nil, err
	}

	actions, err := compareList(listInput{
		Now:         c.Now,
		Grace:       s.grace,
		Project:     c.Project,
		Rows:        rows,
		Result:      c.Result,
		Scope:       c.Scope,
		Outages:     outages,
		LatestGapTo: gapEnd,
	})
	if err != nil {
		return nil, err
	}

	// Free unique live keys before replacement rows are inserted.
	for _, action := range actions {
		switch action.Action {
		case listDelete:
			if err := tx.Where("id = ?", action.Row.ID).Delete(&anomalyRow{}).Error; err != nil {
				return nil, err
			}
		case listClear:
			if err := tx.Model(&anomalyRow{}).Where("id = ?", action.Row.ID).Update("cleared_at", c.Now).Error; err != nil {
				return nil, err
			}
		}
	}

	for _, action := range actions {
		if action.Action != listUpdate && action.Action != listRaise {
			continue
		}
		tell, basis, err := encodeCandidateFields(action.Candidate)
		if err != nil {
			return nil, err
		}
		updates := map[string]any{
			"text":  action.Candidate.Text,
			"tell":  tell,
			"basis": basis,
		}
		if action.Action == listRaise {
			updates["raised_at"] = c.Now
		}
		if err := tx.Model(&anomalyRow{}).Where("id = ?", action.Row.ID).Updates(updates).Error; err != nil {
			return nil, err
		}
	}

	for _, action := range actions {
		if action.Action != listCreateWatch && action.Action != listCreateRaise {
			continue
		}
		tell, basis, err := encodeCandidateFields(action.Candidate)
		if err != nil {
			return nil, err
		}
		row := anomalyRow{
			ProjectID: c.Project,
			Kind:      action.Candidate.Kind,
			Key:       action.Candidate.Key,
			ItemID:    itemIDPointer(action.Candidate.Item),
			Since:     c.Now,
			Text:      action.Candidate.Text,
			Tell:      tell,
			Basis:     basis,
		}
		if !action.Candidate.GraceFrom.IsZero() {
			row.Since = action.Candidate.GraceFrom
		}
		if action.Action == listCreateRaise {
			raised := c.Now
			row.RaisedAt = &raised
		}
		if err := tx.Create(&row).Error; err != nil {
			return nil, err
		}
	}

	return s.pendingNotices(tx, c)
}

func (s *service) pendingNotices(tx *gorm.DB, c checked) ([]Anomaly, error) {
	out, err := s.currentToNotify(tx, c)
	if err != nil {
		return nil, err
	}
	for _, anomaly := range out {
		recipients := canonicalRecipients(anomaly.Recipients)
		if len(recipients) == 0 {
			continue
		}
		raisedTo, encodeErr := encodeRaisedTo(recipients)
		if encodeErr != nil {
			return nil, encodeErr
		}
		if updateErr := tx.Model(&anomalyRow{}).Where("id = ?", anomaly.ID).Update("raised_to", raisedTo).Error; updateErr != nil {
			return nil, updateErr
		}
	}
	return out, nil
}

func encodeCandidateFields(cand candidate) (string, string, error) {
	tell, err := encodeTell(cand.Tell)
	if err != nil {
		return "", "", err
	}
	basis, err := encodeBasis(cand.Basis, cand.Tips)
	if err != nil {
		return "", "", err
	}
	return tell, basis, nil
}

// outageSince returns the earliest time the outage lookup must cover: the
// earliest watching row's since and any candidate's grace start.
func outageSince(rows []anomalyRow, candidates []candidate) (time.Time, bool) {
	earliest, found := watchingSince(rows)
	for _, cand := range candidates {
		if cand.GraceFrom.IsZero() {
			continue
		}
		if !found || cand.GraceFrom.Before(earliest) {
			earliest = cand.GraceFrom
			found = true
		}
	}
	return earliest, found
}

func watchingSince(rows []anomalyRow) (time.Time, bool) {
	var earliest time.Time
	found := false
	for _, row := range rows {
		if row.ClearedAt != nil || row.RaisedAt != nil || row.DismissedAt != nil {
			continue
		}
		if !found || row.Since.Before(earliest) {
			earliest = row.Since
			found = true
		}
	}
	return earliest, found
}

func (s *service) currentToNotify(tx *gorm.DB, c checked) ([]Anomaly, error) {
	var rows []anomalyRow
	if err := tx.Model(&anomalyRow{}).
		Where("project_id = ? AND raised_at IS NOT NULL AND dismissed_at IS NULL AND cleared_at IS NULL AND notified_at IS NULL", c.Project).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Anomaly, 0, len(rows))
	events := make(map[ledger.ItemID][]ledger.EventRecord)
	waits := make(map[external.ProjectID][]ledger.Wait)
	if c.Waits != nil {
		waits[c.Project] = c.Waits
	}
	for _, row := range rows {
		if len(c.Scope) > 0 {
			item := row.itemID()
			if item == 0 || !c.Scope[item] {
				continue
			}
		}
		tell, err := decodeTell(row.Tell)
		if err != nil {
			return nil, err
		}
		recipients, err := s.recipientsForRow(tx, row, tell, events, waits)
		if err != nil {
			return nil, err
		}
		anomaly := row.anomaly()
		anomaly.Recipients = recipients
		out = append(out, anomaly)
	}
	slices.SortFunc(out, func(a, b Anomaly) int {
		if a.Since.Before(b.Since) {
			return -1
		}
		if a.Since.After(b.Since) {
			return 1
		}
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		default:
			return 0
		}
	})
	return out, nil
}

func (s *service) markNotified(tx *gorm.DB, ids []AnomalyID, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	return tx.Model(&anomalyRow{}).
		Where("id IN ? AND notified_at IS NULL", ids).
		Update("notified_at", at).Error
}

func (s *service) dismissedAt(tx *gorm.DB, id external.ProjectID) (map[candidateKey]time.Time, error) {
	var rows []anomalyRow
	if err := tx.Model(&anomalyRow{}).
		Select(`kind, "key" AS key, dismissed_at`).
		Where("project_id = ? AND dismissed_at IS NOT NULL", id).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[candidateKey]time.Time)
	for _, row := range rows {
		if row.DismissedAt == nil {
			continue
		}
		key := candidateKey{Kind: row.Kind, Key: row.Key}
		if previous, ok := out[key]; !ok || row.DismissedAt.After(previous) {
			out[key] = *row.DismissedAt
		}
	}
	return out, nil
}

func (s *service) flowItems(tx *gorm.DB, id external.ProjectID) (map[ledger.ItemID]bool, error) {
	kinds := []Kind{KindPreviousMismatch, KindCommitMismatch, KindApprovalContentChanged, KindConditionUnmet}
	var rows []anomalyRow
	if err := tx.Model(&anomalyRow{}).
		Select("item_id").
		Where("project_id = ? AND item_id IS NOT NULL AND cleared_at IS NULL AND ((kind IN ? AND raised_at IS NOT NULL AND dismissed_at IS NULL) OR kind = ?)", id, kinds, KindContentIncorrect).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[ledger.ItemID]bool)
	for _, row := range rows {
		item := row.itemID()
		if item != 0 {
			out[item] = true
		}
	}
	return out, nil
}
