package ledger

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/hostload"
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/session"
)

//go:embed openapi/ledger_start_wait.json
var ledgerStartWaitDocument []byte

//go:embed openapi/ledger_end_wait.json
var ledgerEndWaitDocument []byte

type ledgerStartWaitInput struct {
	Project       string `json:"project" description:"Project full name; used to interpret #41 and, when item is omitted, the project the wait belongs to; defaults to the session's default project"`
	Item          string `json:"item" description:"Item the wait belongs to, written as an item reference (such as 12, #41 or example/app#41); required except for kind answer; #41 refers to the project given in project, or the session's default project when project is omitted"`
	Kind          string `json:"kind" required:"true" description:"Wait kind: answer (waiting for another session's answer), load (waiting for local load), conflict (waiting for a conflicting item) or external (waiting for an external condition)"`
	WaitedSession string `json:"waited_session" description:"Session waited on, written as the session name; required for kind answer and not allowed for other kinds"`
	WaitedItem    string `json:"waited_item" description:"Conflicting item, written as an item reference; may belong to another project; required for kind conflict and not allowed for other kinds"`
	Reason        string `json:"reason" required:"true" description:"Why the session is waiting, one sentence; one line of inline Markdown, at most 200 characters"`
	OccurredAt    string `json:"occurred_at" description:"When the wait started, as RFC 3339 with a time zone"`
}

type ledgerStartWaitOutput struct {
	Wait      ledgerWait `json:"wait" description:"Wait record"`
	Duplicate bool       `json:"duplicate" description:"True when an existing open wait was returned and nothing was added"`
}

type ledgerEndWaitInput struct {
	Wait       int64  `json:"wait" required:"true" description:"Wait record ID"`
	OccurredAt string `json:"occurred_at" description:"When the wait ended, as RFC 3339 with a time zone"`
}

type ledgerEndWaitOutput struct {
	Wait      ledgerWait `json:"wait" description:"Wait record"`
	Duplicate bool       `json:"duplicate" description:"True when the wait was already ended and the original result was returned"`
}

func startWaitTool() tool {
	op := speedhttp.NewOperation[ledgerStartWaitInput, ledgerStartWaitOutput](
		"ledger.start_wait",
		http.MethodPost,
		"/ledger/start_wait",
		"Record a wait",
		"Record that a session waits for an answer, local load, a conflicting item or an external condition. Repeating an open wait with the same starter, project, item, kind and waited target returns the original wait; an ended wait is never reopened.",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "Wait record to create.",
			Required:    true,
			Name:        "ledgerStartWaitBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "Wait record and whether it was an existing one.",
			Body:        &speedhttp.Body{MediaType: "application/json"},
		}),
		speedhttp.Public(),
		speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
	)
	return tool{
		spec: speedhttp.Spec{
			Endpoint: apiEndpoint,
			Prefix:   "api",
			Version:  "v1",
			Document: ledgerStartWaitDocument,
		},
		operation: op,
		handler: func(s *service) gin.HandlerFunc {
			return op.Handle(apperr.Handler(func(ctx context.Context, in ledgerStartWaitInput) (ledgerStartWaitOutput, error) {
				return s.startWait(ctx, in)
			}))
		},
	}
}

func endWaitTool() tool {
	op := speedhttp.NewOperation[ledgerEndWaitInput, ledgerEndWaitOutput](
		"ledger.end_wait",
		http.MethodPost,
		"/ledger/end_wait",
		"End a wait",
		"Record when a wait ended and which session ended it. The recorder, the waited session of an answer wait, or the item's current owner or assignee may end it. An already ended wait returns its original result without changes.",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "Wait record to end.",
			Required:    true,
			Name:        "ledgerEndWaitBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "Wait record and whether it was already ended.",
			Body:        &speedhttp.Body{MediaType: "application/json"},
		}),
		speedhttp.Public(),
		speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
	)
	return tool{
		spec: speedhttp.Spec{
			Endpoint: apiEndpoint,
			Prefix:   "api",
			Version:  "v1",
			Document: ledgerEndWaitDocument,
		},
		operation: op,
		handler: func(s *service) gin.HandlerFunc {
			return op.Handle(apperr.Handler(func(ctx context.Context, in ledgerEndWaitInput) (ledgerEndWaitOutput, error) {
				return s.endWait(ctx, in)
			}))
		},
	}
}

type startWaitPrep struct {
	project       external.ProjectID
	item          ItemID
	kind          string
	waitedSession session.SessionID
	waitedItem    ItemID
	reason        string
	occurredAt    time.Time
}

func (s *service) prepareStartWait(
	ctx context.Context,
	in ledgerStartWaitInput,
	at time.Time,
) (startWaitPrep, error) {
	var prep startWaitPrep
	err := dbtx.Read(ctx, s.db, func(tx *gorm.DB) error {
		caller, err := s.sessions.Require(ctx, tx)
		if err != nil {
			return err
		}
		if !hasText(in.Kind) {
			return apperr.New(apperr.InvalidArgument, "missing required field kind")
		}
		kind := in.Kind
		switch kind {
		case WaitAnswer, WaitLoad, WaitConflict, WaitExternal:
		default:
			return apperr.New(apperr.InvalidArgument,
				"kind must be one of answer, load, conflict or external, got %q", kind)
		}
		reason := normalizedText(in.Reason)
		if reason == "" {
			return apperr.New(apperr.InvalidArgument, "missing required field reason")
		}
		if err := mdtext.WaitReason.Check("reason", reason); err != nil {
			return err
		}

		itemRef := normalizedText(in.Item)
		waitedSessionName := normalizedText(in.WaitedSession)
		waitedItemRef := normalizedText(in.WaitedItem)
		switch kind {
		case WaitAnswer:
			if waitedSessionName == "" {
				return apperr.New(apperr.InvalidArgument, "missing required field waited_session")
			}
			if waitedItemRef != "" {
				return apperr.New(apperr.InvalidArgument, "field waited_item is not allowed for kind answer")
			}
		case WaitConflict:
			if itemRef == "" {
				return apperr.New(apperr.InvalidArgument, "missing required field item for kind conflict")
			}
			if waitedItemRef == "" {
				return apperr.New(apperr.InvalidArgument, "missing required field waited_item")
			}
			if waitedSessionName != "" {
				return apperr.New(apperr.InvalidArgument, "field waited_session is not allowed for kind conflict")
			}
		default:
			if itemRef == "" {
				return apperr.New(apperr.InvalidArgument, "missing required field item for kind %s", kind)
			}
			if waitedSessionName != "" {
				return apperr.New(apperr.InvalidArgument, "field waited_session is not allowed for kind %s", kind)
			}
			if waitedItemRef != "" {
				return apperr.New(apperr.InvalidArgument, "field waited_item is not allowed for kind %s", kind)
			}
		}

		occurredAt, parseErr := parseReportedOccurredAt(in.OccurredAt)
		if parseErr != nil {
			return parseErr
		}
		if !occurredAt.IsZero() && occurredAt.After(at) {
			return apperr.New(apperr.InvalidArgument, "occurred_at cannot be later than the recording time")
		}

		projectRef := normalizedText(in.Project)
		var projectID external.ProjectID
		var itemID ItemID
		if itemRef != "" {
			item, resolveErr := s.ResolveItem(ctx, tx, itemRef, projectRef)
			if resolveErr != nil {
				return resolveErr
			}
			projectID = item.Project
			itemID = item.ID
		} else {
			project, projectErr := s.sessions.ProjectOf(ctx, tx, projectRef)
			if projectErr != nil {
				return projectErr
			}
			if project.ID == 0 {
				return apperr.New(apperr.UnknownProject, "project is not registered")
			}
			projectID = project.ID
		}

		var waitedSessionID session.SessionID
		if waitedSessionName != "" {
			target, byNameErr := s.writableSession(tx, "waited_session", waitedSessionName)
			if byNameErr != nil {
				return byNameErr
			}
			waitedSessionID = target.ID
			if waitedSessionID == caller.Session.ID {
				return apperr.New(apperr.InvalidArgument,
					"session %s cannot wait for its own answer", caller.Session.Name)
			}
		}

		var waitedItemID ItemID
		if waitedItemRef != "" {
			waitedProject := ""
			if strings.HasPrefix(waitedItemRef, "#") {
				waitedProject = projectRef
			}
			target, resolveErr := s.ResolveItem(ctx, tx, waitedItemRef, waitedProject)
			if resolveErr != nil {
				return resolveErr
			}
			waitedItemID = target.ID
			if itemID != 0 && waitedItemID == itemID {
				return apperr.New(apperr.InvalidArgument, "item %d cannot wait on itself", itemID)
			}
		}

		prep = startWaitPrep{
			project:       projectID,
			item:          itemID,
			kind:          kind,
			waitedSession: waitedSessionID,
			waitedItem:    waitedItemID,
			reason:        reason,
			occurredAt:    occurredAt,
		}
		return nil
	})
	if err != nil {
		return startWaitPrep{}, err
	}
	return prep, nil
}

func (s *service) sampleStartWaitHostLoad(ctx context.Context, kind string) *hostload.Sample {
	if kind != WaitLoad || s.hostLoad == nil {
		return nil
	}
	sample, err := s.hostLoad.Sample()
	if err == nil {
		return &sample
	}
	if !errors.Is(err, hostload.ErrUnsupported) {
		log.FromContext(ctx).Warn("ledger: local load sampling failed", "error", err)
	}
	return nil
}

func (s *service) startWait(ctx context.Context, in ledgerStartWaitInput) (ledgerStartWaitOutput, error) {
	at := s.clock.Now()
	prep, err := s.prepareStartWait(ctx, in, at)
	if err != nil {
		return ledgerStartWaitOutput{}, err
	}
	hostLoad := s.sampleStartWaitHostLoad(ctx, prep.kind)
	var out ledgerStartWaitOutput
	err = s.write(ctx, at, func(w *writer) error {
		if requireErr := w.require(ctx); requireErr != nil {
			return requireErr
		}
		if recheckErr := s.recheckWritable(w.tx, "waited_session", prep.waitedSession); recheckErr != nil {
			return recheckErr
		}
		if prep.item != 0 {
			item, getErr := s.Get(w.tx, prep.item)
			if getErr != nil {
				return getErr
			}
			if stateErr := s.checkWaitStartItem(w.tx, item, prep.kind); stateErr != nil {
				return stateErr
			}
		}
		if prep.waitedSession != 0 && prep.waitedSession == w.by {
			return apperr.New(apperr.InvalidArgument, "a session cannot wait for its own answer")
		}
		if prep.kind == WaitConflict && prep.waitedItem == prep.item {
			return apperr.New(apperr.InvalidArgument, "item %d cannot wait on itself", prep.item)
		}
		created, duplicate, createErr := createWait(w.tx, Wait{
			Project:         prep.project,
			Item:            prep.item,
			Kind:            prep.kind,
			WaitedSession:   prep.waitedSession,
			WaitedItem:      prep.waitedItem,
			Reason:          prep.reason,
			StartedAt:       at,
			StartedBy:       w.by,
			StartOccurredAt: prep.occurredAt,
			HostLoad:        hostLoad,
		})
		if createErr != nil {
			return createErr
		}
		if !duplicate {
			data, dataErr := json.Marshal(WaitStartedData{Kind: created.Kind})
			if dataErr != nil {
				return fmt.Errorf("ledger: encoding wait-started change data: %w", dataErr)
			}
			if noteErr := w.note(Change{
				Project: created.Project,
				Item:    created.Item,
				Kind:    ChangeWaitStarted,
				Ref:     int64(created.ID),
				Data:    data,
			}); noteErr != nil {
				return noteErr
			}
		}
		shown, wireErr := s.wireWaits(w.tx, []Wait{created})
		if wireErr != nil {
			return wireErr
		}
		if len(shown) != 1 {
			return fmt.Errorf("ledger: wireWaits returned %d waits for wait %d", len(shown), created.ID)
		}
		out = ledgerStartWaitOutput{Wait: shown[0], Duplicate: duplicate}
		return nil
	})
	if err != nil {
		return ledgerStartWaitOutput{}, err
	}
	return out, nil
}

func (s *service) checkWaitStartItem(tx *gorm.DB, item Item, kind string) error {
	if item.Ended {
		return apperr.New(apperr.InvalidArgument, "item %d has ended", item.ID)
	}
	if item.Kind == KindWorkItem && item.Parent != 0 {
		unit, err := s.Get(tx, item.Parent)
		if err != nil {
			return err
		}
		if unit.Ended {
			return apperr.New(apperr.InvalidArgument,
				"item %d has ended because its unit %d has ended", item.ID, unit.ID)
		}
	}
	if kind == WaitAnswer {
		return nil
	}
	switch item.Kind {
	case KindTask:
		return apperr.New(apperr.InvalidArgument,
			"task item %d is %s; %s wait is not allowed on a task", item.ID, item.Status.Label(), kind)
	case KindUnit:
		switch item.Status {
		case EventCreated, EventDispatched, EventReturned, EventReopened, EventUnboarded:
			return nil
		default:
			return apperr.New(apperr.InvalidArgument,
				"item %d is %s; %s wait requires Created, Dispatched, Returned, Reopened or Unboarded",
				item.ID, item.Status.Label(), kind)
		}
	case KindWorkItem:
		switch item.Status {
		case EventCreated, EventReopened:
			return nil
		default:
			return apperr.New(apperr.InvalidArgument,
				"item %d is %s; %s wait requires Created or Reopened",
				item.ID, item.Status.Label(), kind)
		}
	default:
		return apperr.New(apperr.InvalidArgument,
			"item %d has kind %s; %s wait is not applicable", item.ID, item.Kind, kind)
	}
}

func (s *service) endWait(ctx context.Context, in ledgerEndWaitInput) (ledgerEndWaitOutput, error) {
	at := s.clock.Now()
	var out ledgerEndWaitOutput
	err := s.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		if in.Wait <= 0 {
			if in.Wait == 0 {
				return apperr.New(apperr.InvalidArgument, "missing required field wait")
			}
			return apperr.New(apperr.InvalidArgument, "wait must be greater than zero, got %d", in.Wait)
		}
		var rows []waitRow
		if err := w.tx.Where("id = ?", in.Wait).Limit(1).Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: loading wait %d: %w", in.Wait, err)
		}
		if len(rows) == 0 {
			return apperr.New(apperr.NotFound, "wait %d does not exist", in.Wait)
		}
		row := rows[0]
		if row.EndedAt != nil {
			shown, wireErr := s.wireWaits(w.tx, []Wait{row.wait()})
			if wireErr != nil {
				return wireErr
			}
			if len(shown) != 1 {
				return fmt.Errorf("ledger: wireWaits returned %d waits for wait %d", len(shown), row.ID)
			}
			out = ledgerEndWaitOutput{Wait: shown[0], Duplicate: true}
			return nil
		}

		var item *Item
		if row.ItemID != nil && *row.ItemID != 0 {
			loaded, getErr := s.Get(w.tx, *row.ItemID)
			if getErr != nil {
				return getErr
			}
			item = &loaded
		}
		if !waitEndAllowed(row, item, w.by) {
			return s.waitEndForbidden(w.tx, row, item, w.by)
		}

		occurredAt, parseErr := parseReportedOccurredAt(in.OccurredAt)
		if parseErr != nil {
			return parseErr
		}
		recordedAt := w.waitEndTime(row.StartedAt)
		if !occurredAt.IsZero() && occurredAt.After(recordedAt) {
			return apperr.New(apperr.InvalidArgument, "occurred_at cannot be later than the recording time")
		}
		start := row.StartedAt
		if row.StartOccurredAt != nil && !row.StartOccurredAt.IsZero() {
			start = *row.StartOccurredAt
		}
		end := recordedAt
		if !occurredAt.IsZero() {
			end = occurredAt
		}
		if end.Before(start) {
			return apperr.New(apperr.InvalidArgument, "end time cannot be earlier than the start time")
		}

		endedHow := "other"
		if w.by == row.StartedBy {
			endedHow = "self"
		}
		updates := map[string]any{
			"ended_at":  recordedAt,
			"ended_by":  w.by,
			"ended_how": endedHow,
		}
		if !occurredAt.IsZero() {
			updates["end_occurred_at"] = occurredAt
		}
		if updateErr := w.tx.Model(&waitRow{}).Where("id = ?", row.ID).Updates(updates).Error; updateErr != nil {
			return fmt.Errorf("ledger: ending wait %d: %w", row.ID, updateErr)
		}
		endedAt := recordedAt
		endedBy := w.by
		how := endedHow
		row.EndedAt = &endedAt
		row.EndedBy = &endedBy
		row.EndedHow = &how
		if !occurredAt.IsZero() {
			value := occurredAt
			row.EndOccurredAt = &value
		}
		shown, wireErr := s.wireWaits(w.tx, []Wait{row.wait()})
		if wireErr != nil {
			return wireErr
		}
		if len(shown) != 1 {
			return fmt.Errorf("ledger: wireWaits returned %d waits for wait %d", len(shown), row.ID)
		}
		out = ledgerEndWaitOutput{Wait: shown[0], Duplicate: false}
		return nil
	})
	if err != nil {
		return ledgerEndWaitOutput{}, err
	}
	return out, nil
}

func waitEndAllowed(row waitRow, item *Item, caller session.SessionID) bool {
	if caller == row.StartedBy {
		return true
	}
	if row.Kind == WaitAnswer && row.WaitedSessionID != nil && *row.WaitedSessionID == caller {
		return true
	}
	if item != nil && (caller == item.Owner || caller == item.Assignee) {
		return true
	}
	return false
}

func (s *service) waitEndForbidden(
	tx *gorm.DB,
	row waitRow,
	item *Item,
	caller session.SessionID,
) error {
	sessionSet := map[session.SessionID]bool{caller: true, row.StartedBy: true}
	var waited, owner, assignee session.SessionID
	if row.WaitedSessionID != nil {
		waited = *row.WaitedSessionID
		if waited != 0 {
			sessionSet[waited] = true
		}
	}
	if item != nil {
		owner = item.Owner
		assignee = item.Assignee
		if owner != 0 {
			sessionSet[owner] = true
		}
		if assignee != 0 {
			sessionSet[assignee] = true
		}
	}
	names, err := s.showSessionNames(tx, sessionSet)
	if err != nil {
		return err
	}
	nameOf := func(id session.SessionID) (string, error) {
		name, ok := names[id]
		if !ok {
			return "", fmt.Errorf("ledger: session %d has no name", id)
		}
		return name, nil
	}
	callerName, err := nameOf(caller)
	if err != nil {
		return err
	}
	recorder, err := nameOf(row.StartedBy)
	if err != nil {
		return err
	}
	allowed := []string{fmt.Sprintf("the recorder %s", recorder)}
	if row.Kind == WaitAnswer && waited != 0 {
		waitedName, nameErr := nameOf(waited)
		if nameErr != nil {
			return nameErr
		}
		allowed = append(allowed, fmt.Sprintf("the waited session %s", waitedName))
	}
	if owner != 0 {
		ownerName, nameErr := nameOf(owner)
		if nameErr != nil {
			return nameErr
		}
		allowed = append(allowed, fmt.Sprintf("the item owner %s", ownerName))
	}
	if assignee != 0 {
		assigneeName, nameErr := nameOf(assignee)
		if nameErr != nil {
			return nameErr
		}
		allowed = append(allowed, fmt.Sprintf("the item assignee %s", assigneeName))
	}
	return apperr.New(apperr.InvalidArgument,
		"session %s cannot end wait %d; it may be ended only by %s",
		callerName, row.ID, strings.Join(allowed, ", "))
}
