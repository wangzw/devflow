package session

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

type retirementOutcome struct {
	From   Session
	To     Session // zero when the record is retired without a hand-over.
	By     Session
	At     time.Time
	Counts HandoverResult

	retiredKey  string
	afterCommit []func()
}

func (s *service) handleHandover(ctx context.Context, in sessionHandoverRequest) (sessionHandoverResponse, error) {
	out, err := s.retireRecord(ctx, in.From, in.To, func() error { return validateHandoverRequest(in) })
	if err != nil {
		return sessionHandoverResponse{}, err
	}
	return sessionHandoverResponse{
		From:          out.From.Name,
		To:            out.To.Name,
		By:            out.By.Name,
		RetiredAt:     clock.Local(out.At),
		Owned:         out.Counts.Owned,
		Assigned:      out.Counts.Assigned,
		Waits:         out.Counts.Waits,
		WaitsEnded:    out.Counts.WaitsEnded,
		Pending:       out.Counts.Pending,
		Notifications: out.Counts.Notifications,
	}, nil
}

func (s *service) handleRetire(ctx context.Context, in sessionRetireRequest) (sessionRetireResponse, error) {
	out, err := s.retireRecord(ctx, in.Name, "", func() error { return validateRetireRequest(in) })
	if err != nil {
		return sessionRetireResponse{}, err
	}
	return sessionRetireResponse{
		Name:      out.From.Name,
		By:        out.By.Name,
		RetiredAt: clock.Local(out.At),
		Ended:     out.Counts.Ended,
		Unread:    out.Counts.Unread,
	}, nil
}

// retireRecord retires the record named fromName and hands its work over to the
// session named toName, or retires it alone when toName is empty.
func (s *service) retireRecord(ctx context.Context, fromName, toName string, validate func() error) (retirementOutcome, error) {
	if callFrom(ctx).key() == "" {
		return retirementOutcome{}, errNoKey()
	}
	out, err := s.commitRetirement(ctx, fromName, toName, validate)
	if err != nil {
		return retirementOutcome{}, err
	}
	for _, after := range out.afterCommit {
		after()
	}
	return out, nil
}

func (s *service) commitRetirement(ctx context.Context, fromName, toName string, validate func() error) (retirementOutcome, error) {
	s.claimCommitMu.Lock()
	defer s.claimCommitMu.Unlock()

	var out retirementOutcome
	err := dbtx.Write(ctx, s.db, func(tx *gorm.DB) error {
		var err error
		out, err = s.retire(ctx, tx, fromName, toName, validate)
		return err
	})
	if err != nil {
		return retirementOutcome{}, err
	}
	s.forgetCall(out.retiredKey)
	s.applyDisplacedCommit(out.retiredKey, "")
	return out, nil
}

func (s *service) retire(ctx context.Context, tx *gorm.DB, fromName, toName string, validate func() error) (retirementOutcome, error) {
	caller, err := s.Require(ctx, tx)
	if err != nil {
		return retirementOutcome{}, err
	}
	if err = validate(); err != nil {
		return retirementOutcome{}, err
	}
	fromRow, err := s.namedRow(tx, fromName)
	if err != nil {
		return retirementOutcome{}, err
	}
	handOver := toName != ""
	var toRow sessionRow
	if handOver {
		if toRow, err = s.namedRow(tx, toName); err != nil {
			return retirementOutcome{}, err
		}
	}
	from := fromRow.session()
	var to Session
	if handOver {
		to = toRow.session()
	}
	if err = s.checkRetirable(tx, fromRow, toRow, handOver, caller.Session.ID); err != nil {
		return retirementOutcome{}, err
	}
	steps := s.handoverStepList()
	if len(steps) == 0 {
		return retirementOutcome{}, apperr.New(apperr.Internal, "the hand-over steps are not assembled; nothing was changed")
	}

	at := s.clock.Now()
	if err = s.retireSessionRow(tx, fromRow, caller.Session.ID, to.ID, at); err != nil {
		return retirementOutcome{}, err
	}
	out := retirementOutcome{From: from, To: to, By: caller.Session, At: at, retiredKey: fromRow.Key}
	for _, step := range steps {
		var result HandoverResult
		if result, err = step.HandOver(tx, from, to, caller.Session, at); err != nil {
			return retirementOutcome{}, err
		}
		out.Counts.add(result)
		if result.AfterCommit != nil {
			out.afterCommit = append(out.afterCommit, result.AfterCommit)
		}
	}
	return out, nil
}

// checkRetirable checks that the record is not retired and is offline and, for a hand-over, that the receiver is
// running in the same default project. A session retiring itself skips the offline check.
func (s *service) checkRetirable(tx *gorm.DB, fromRow, toRow sessionRow, handOver bool, caller SessionID) error {
	if fromRow.RetiredAt != nil {
		return s.errAlreadyRetired(tx, fromRow.session())
	}
	if handOver || fromRow.ID != caller {
		if err := s.checkOffline(fromRow, caller); err != nil {
			return err
		}
	}
	if !handOver {
		return nil
	}
	if err := s.checkReceiver(toRow, caller); err != nil {
		return err
	}
	return s.checkSameProject(tx, fromRow.session(), toRow.session())
}

func (r *HandoverResult) add(other HandoverResult) {
	r.Owned += other.Owned
	r.Assigned += other.Assigned
	r.Waits += other.Waits
	r.WaitsEnded += other.WaitsEnded
	r.Pending += other.Pending
	r.Notifications += other.Notifications
	r.Ended += other.Ended
	r.Unread += other.Unread
}

func (s *service) namedRow(tx *gorm.DB, name string) (sessionRow, error) {
	row, found, err := s.findSessionRow(tx, name)
	if err != nil {
		return sessionRow{}, err
	}
	if found {
		return row, nil
	}
	if _, err := s.ByName(tx, name); err != nil {
		return sessionRow{}, err
	}
	return sessionRow{}, apperr.New(apperr.UnknownSession, "no such session")
}

func (s *service) errAlreadyRetired(tx *gorm.DB, retired Session) error {
	id, err := s.retiredIdentity(tx, keyRetired, retired)
	if err != nil {
		return err
	}
	at := clock.Local(retired.RetiredAt).Format(time.RFC3339)
	if retired.HandedOverTo == 0 {
		return apperr.New(apperr.InvalidState, "session %q was already retired at %s without a hand-over; a retired record cannot be handed over or retired again", retired.Name, at)
	}
	successor := fmt.Sprintf("the session now named %q", id.Successor)
	if id.Successor == "" {
		successor = fmt.Sprintf("session %d", retired.HandedOverTo)
	}
	return apperr.New(apperr.InvalidState, "session %q was already retired at %s and its work was handed over to %s; a retired record cannot be handed over or retired again", retired.Name, at, successor)
}

// lastSuccessfulCall returns the later of the in-memory call time of the record's
// current key and its saved last call time, or zero when neither is known.
func (s *service) lastSuccessfulCall(row sessionRow) time.Time {
	last := utcOrZero(row.LastCallAt)
	if at, _ := s.lastCall(row.Key); at.After(last) {
		last = at.UTC()
	}
	return last
}

func (s *service) checkOffline(row sessionRow, caller SessionID) error {
	last := s.lastSuccessfulCall(row)
	if row.OfflineSince == nil {
		called := "no successful call of it is recorded"
		if !last.IsZero() {
			called = "its last successful call was at " + clock.Local(last).Format(time.RFC3339)
		}
		return apperr.New(apperr.InvalidState, "session %q is not marked offline; %s. Only a session marked offline can be handed over or retired, and this check cannot be skipped", row.Name, called)
	}
	if last.After(row.OfflineSince.UTC()) {
		return apperr.New(apperr.InvalidState, "session %q was marked offline at %s but made a successful call at %s, so it is no longer offline; it cannot be handed over or retired, and this check cannot be skipped",
			row.Name, clock.Local(*row.OfflineSince).Format(time.RFC3339), clock.Local(last).Format(time.RFC3339))
	}
	if row.ID == caller {
		return apperr.New(apperr.InvalidState, "session %q is the calling session itself and it is running, so it cannot be handed over or retired; nothing was changed, and this check cannot be skipped", row.Name)
	}
	return nil
}

func (s *service) checkReceiver(row sessionRow, caller SessionID) error {
	if row.RetiredAt != nil {
		return apperr.New(apperr.InvalidState, "the receiving session %q was retired at %s; to must name a running session", row.Name, clock.Local(*row.RetiredAt).Format(time.RFC3339))
	}
	// The caller is running even while marked offline: this call shows it.
	if row.ID != caller && row.OfflineSince != nil && !s.lastSuccessfulCall(row).After(row.OfflineSince.UTC()) {
		return apperr.New(apperr.InvalidState, "the receiving session %q is marked offline since %s; to must name a running session", row.Name, clock.Local(*row.OfflineSince).Format(time.RFC3339))
	}
	return nil
}

func (s *service) checkSameProject(tx *gorm.DB, from, to Session) error {
	if from.Project == to.Project {
		return nil
	}
	fromProject, err := s.projectLabel(tx, from.Project)
	if err != nil {
		return err
	}
	toProject, err := s.projectLabel(tx, to.Project)
	if err != nil {
		return err
	}
	return apperr.New(apperr.ProjectMismatch, "session %q has default project %s and session %q has default project %s; a hand-over needs both to have the same default project", from.Name, fromProject, to.Name, toProject)
}

func (s *service) projectLabel(tx *gorm.DB, id external.ProjectID) (string, error) {
	if id == 0 {
		return "none", nil
	}
	project, err := s.ext.Get(tx, id)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%q", project.Name), nil
}

func retiredPlaceholderKey(id SessionID) string {
	return fmt.Sprintf("retired:%d", id)
}

func (s *service) retireSessionRow(tx *gorm.DB, row sessionRow, by, to SessionID, at time.Time) error {
	if err := s.insertDisplacedKey(tx, row.Key, row.ID, at); err != nil {
		return err
	}
	var handedOverTo any
	if to != 0 {
		handedOverTo = int64(to)
	}
	if err := tx.Exec(
		`UPDATE sessions SET "key" = ?, retired_at = ?, retired_by = ?, handed_over_to = ?, peers_address = NULL WHERE id = ?`,
		retiredPlaceholderKey(row.ID), at.UTC(), int64(by), handedOverTo, int64(row.ID),
	).Error; err != nil {
		return apperr.Wrap(apperr.Internal, err, "")
	}
	return nil
}
