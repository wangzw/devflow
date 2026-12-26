package notify

import (
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/train"
)

type handler interface {
	ledgerChange(tx *gorm.DB, c ledger.Change) error
	externalChange(tx *gorm.DB, c external.Change) error
	trainChange(tx *gorm.DB, ev train.SourceEvent) error
}

type changeHandler struct {
	m *module
}

var _ handler = (*changeHandler)(nil)

func newHandler(m *module) handler {
	return &changeHandler{m: m}
}

func (h *changeHandler) ledgerChange(tx *gorm.DB, c ledger.Change) error {
	var err error
	switch c.Kind {
	case ledger.ChangeEvent:
		err = h.handleEvent(tx, c)
	case ledger.ChangeDependencyMet, ledger.ChangeDependencyUnmet:
		err = h.handleDependency(tx, c)
	case ledger.ChangeChildrenEnded:
		err = h.handleChildrenEnded(tx, c)
	case ledger.ChangePendingResolved:
		err = h.handlePendingResolved(tx, c)
	case ledger.ChangeWaitStarted:
		err = h.handleWaitStarted(tx, c)
	case ledger.ChangeItemUpdated:
	default:
		return nil
	}
	if err != nil {
		return err
	}
	if c.Kind != ledger.ChangeEvent && c.Kind != ledger.ChangeItemUpdated {
		return nil
	}
	return h.handleIssueBinding(tx, c)
}

// handleIssueBinding summarizes earlier comments when a ledger change brings
// an issue onto an item.
func (h *changeHandler) handleIssueBinding(tx *gorm.DB, c ledger.Change) error {
	binding, ok, err := issueBindingOf(c)
	if err != nil || !ok {
		return err
	}
	item, err := h.m.ledger.Get(tx, c.Item)
	if err != nil {
		return err
	}
	after, _, err := readIssueMark(tx, int64(binding.Project), binding.Issue)
	if err != nil {
		return fmt.Errorf("notify: read issue mark for project %d issue %d: %w", binding.Project, binding.Issue, err)
	}
	positions, err := readPositions(tx)
	if err != nil {
		return err
	}
	through := positions[streamExternal]
	shelved, err := readShelved(tx)
	if err != nil {
		return err
	}
	except := make([]int64, 0, len(shelved))
	for _, row := range shelved {
		if row.Source == streamExternal {
			except = append(except, row.Seq)
		}
	}
	counts, err := h.m.external.IssueComments(tx, binding.Project, binding.Issue, after, through, except)
	if err != nil {
		return fmt.Errorf("notify: issue comments for project %d issue %d: %w", binding.Project, binding.Issue, err)
	}
	if counts.Count > 0 {
		project, err := h.m.external.Get(tx, binding.Project)
		if err != nil {
			return err
		}
		facts := recipients.Facts{Item: &item, Project: project}
		if err := h.publish(tx, binding.Project, c.Item, c.At,
			recipients.FromIssueCommentsBefore(facts, counts.Count, counts.Latest)); err != nil {
			return err
		}
	}
	return advanceIssueMark(tx, h.m.external, binding.Project, binding.Issue, through, 0)
}

func (h *changeHandler) handleEvent(tx *gorm.DB, c ledger.Change) error {
	item, err := h.m.ledger.Get(tx, c.Item)
	if err != nil {
		return err
	}
	events, err := h.m.ledger.Events(tx, c.Item)
	if err != nil {
		return err
	}
	var event, latest *ledger.EventRecord
	for i := range events {
		if events[i].ChangesStatus {
			latest = &events[i]
		}
		if events[i].ID == ledger.EventID(c.Ref) {
			event = &events[i]
		}
	}
	project, err := h.m.external.Get(tx, c.Project)
	if err != nil {
		return err
	}
	facts := recipients.Facts{
		Item:    &item,
		Event:   event,
		Latest:  event != nil && latest != nil && event.ID == latest.ID,
		Project: project,
	}
	return h.publish(tx, c.Project, c.Item, c.At, recipients.FromLedger(c, facts))
}

func (h *changeHandler) handleDependency(tx *gorm.DB, c ledger.Change) error {
	data := decodeChangeData[ledger.DependencyData](c.Data, "dependency")
	if data.Step == "" {
		panic("notify: dependency data requires a step")
	}
	item, err := h.m.ledger.Get(tx, c.Item)
	if err != nil {
		return err
	}
	cause, err := h.m.ledger.Get(tx, data.CausedByItem)
	if err != nil {
		return err
	}
	project, err := h.m.external.Get(tx, c.Project)
	if err != nil {
		return err
	}
	causeProject := project
	if cause.Project != c.Project {
		causeProject, err = h.m.external.Get(tx, cause.Project)
		if err != nil {
			return err
		}
	}
	facts := recipients.Facts{
		Item:         &item,
		Cause:        &cause,
		CauseProject: causeProject,
		Project:      project,
	}
	return h.publish(tx, c.Project, c.Item, c.At, recipients.FromLedger(c, facts))
}

func (h *changeHandler) handleChildrenEnded(tx *gorm.DB, c ledger.Change) error {
	item, err := h.m.ledger.Get(tx, c.Item)
	if err != nil {
		return err
	}
	summary, err := h.m.ledger.Summary(tx, c.Item)
	if err != nil {
		return err
	}
	project, err := h.m.external.Get(tx, c.Project)
	if err != nil {
		return err
	}
	facts := recipients.Facts{
		Item:    &item,
		Summary: summary,
		Project: project,
	}
	return h.publish(tx, c.Project, c.Item, c.At, recipients.FromLedger(c, facts))
}

func (h *changeHandler) handlePendingResolved(tx *gorm.DB, c ledger.Change) error {
	pendings, err := h.m.ledger.Pendings(tx, ledger.Filter{Pending: ledger.PendingID(c.Ref)})
	if err != nil {
		return err
	}
	if len(pendings) == 0 {
		return fmt.Errorf("notify: pending %d not found", c.Ref)
	}
	pending := pendings[0]
	var item *ledger.Item
	if c.Item != 0 {
		got, lookupErr := h.m.ledger.Get(tx, c.Item)
		if lookupErr != nil {
			return lookupErr
		}
		item = &got
	}
	project, err := h.m.external.Get(tx, c.Project)
	if err != nil {
		return err
	}
	facts := recipients.Facts{
		Item:    item,
		Pending: &pending,
		Project: project,
	}
	return h.publish(tx, c.Project, c.Item, c.At, recipients.FromLedger(c, facts))
}

func (h *changeHandler) handleWaitStarted(tx *gorm.DB, c ledger.Change) error {
	data := decodeChangeData[ledger.WaitStartedData](c.Data, "wait-started")
	if data.Kind != ledger.WaitLoad || c.Item == 0 {
		return nil
	}
	waits, err := h.m.ledger.Waits(tx, ledger.WaitFilter{ID: ledger.WaitID(c.Ref)})
	if err != nil {
		return err
	}
	if len(waits) == 0 {
		return fmt.Errorf("notify: wait %d not found", c.Ref)
	}
	wait := waits[0]
	item, err := h.m.ledger.Get(tx, c.Item)
	if err != nil {
		return err
	}
	project, err := h.m.external.Get(tx, c.Project)
	if err != nil {
		return err
	}
	names, err := h.m.session.Names(tx, []session.SessionID{wait.StartedBy})
	if err != nil {
		return err
	}
	facts := recipients.Facts{
		Item:          &item,
		Project:       project,
		Wait:          &wait,
		WaitStartedBy: sessionNameOr(names, wait.StartedBy),
	}
	return h.publish(tx, c.Project, c.Item, c.At, recipients.FromLedger(c, facts))
}

func (h *changeHandler) externalChange(tx *gorm.DB, c external.Change) error {
	switch c.Kind {
	case external.ChangeIssueComment:
		return h.handleIssueComment(tx, c)
	case external.ChangeTargetCIFailed:
		return h.handleTargetCIFailed(tx, c)
	case external.ChangeTargetCIRecovered:
		return h.handleTargetCIRecovered(tx, c)
	default:
		return nil
	}
}

func (h *changeHandler) handleIssueComment(tx *gorm.DB, c external.Change) error {
	data := decodeChangeData[external.IssueCommentData](c.Data, "issue-comment")
	item, registered, err := issueRegistration(tx, h.m.ledger, c.ProjectID, data.Issue)
	if err != nil {
		return err
	}
	if !registered {
		return nil
	}
	project, err := h.m.external.Get(tx, c.ProjectID)
	if err != nil {
		return err
	}
	facts := recipients.Facts{
		Item:    &item,
		Project: project,
	}
	if err := h.publish(tx, c.ProjectID, item.ID, c.At, recipients.FromExternal(c, facts)); err != nil {
		return err
	}
	return advanceIssueMark(tx, h.m.external, c.ProjectID, data.Issue, c.Seq, c.Seq)
}

func (h *changeHandler) handleTargetCIFailed(tx *gorm.DB, c external.Change) error {
	data := decodeChangeData[external.TargetCIFailedData](c.Data, "target-ci-failed")
	owners, err := h.m.ledger.Owners(tx, c.ProjectID)
	if err != nil {
		return err
	}
	project, err := h.m.external.Get(tx, c.ProjectID)
	if err != nil {
		return err
	}
	unitID, ok, err := h.m.ledger.UnitOf(tx, c.ProjectID, data.Commit)
	if err != nil {
		return err
	}
	var unit *ledger.Item
	if ok {
		got, err := h.m.ledger.Get(tx, unitID)
		if err != nil {
			return err
		}
		unit = &got
	}
	facts := recipients.Facts{
		Owners:  owners,
		Unit:    unit,
		Project: project,
	}
	return h.publish(tx, c.ProjectID, 0, c.At, recipients.FromExternal(c, facts))
}

func (h *changeHandler) handleTargetCIRecovered(tx *gorm.DB, c external.Change) error {
	owners, err := h.m.ledger.Owners(tx, c.ProjectID)
	if err != nil {
		return err
	}
	project, err := h.m.external.Get(tx, c.ProjectID)
	if err != nil {
		return err
	}
	facts := recipients.Facts{
		Owners:  owners,
		Project: project,
	}
	return h.publish(tx, c.ProjectID, 0, c.At, recipients.FromExternal(c, facts))
}

func (h *changeHandler) publish(tx *gorm.DB, project external.ProjectID, item ledger.ItemID, at time.Time, results []recipients.Result) error {
	meta := storedMetadataFor(tx)
	for _, result := range results {
		if _, err := h.m.publishWithMetadata(tx, Notice{
			Project:    project,
			Item:       item,
			Event:      result.Event,
			Text:       result.Text,
			Recipients: result.Recipients,
			At:         at,
		}, meta); err != nil {
			return err
		}
	}
	return nil
}

const storedMetadataSetting = "devflow.notify.storedMetadata"

func setStoredMetadata(tx *gorm.DB, meta storedMetadata) {
	if tx == nil || tx.Statement == nil {
		return
	}
	tx.Statement.Settings.Store(storedMetadataSetting, meta)
}

func storedMetadataFor(tx *gorm.DB) storedMetadata {
	if tx == nil || tx.Statement == nil {
		return storedMetadata{}
	}
	value, ok := tx.Statement.Settings.Load(storedMetadataSetting)
	if !ok {
		return storedMetadata{}
	}
	meta, _ := value.(storedMetadata)
	return meta
}

func decodeChangeData[T any](raw json.RawMessage, what string) T {
	var value *T
	if err := json.Unmarshal(raw, &value); err != nil {
		panic(fmt.Sprintf("notify: decode %s data: %v", what, err))
	}
	if value == nil {
		panic(fmt.Sprintf("notify: decode %s data: null", what))
	}
	return *value
}
