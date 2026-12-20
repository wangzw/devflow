package ledger

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

type ledgerDeleteInput struct {
	Event  int64  `json:"event" required:"true" description:"ID of the event to delete"`
	Reason string `json:"reason" required:"true" description:"Why it is deleted; cannot be empty"`
}

type ledgerDeleteOutput struct {
	Item      ledgerListItem `json:"item" description:"Item that owned the deleted event and its current status"`
	Duplicate bool           `json:"duplicate" description:"True when the event was already deleted and this call changed nothing"`
}

var deleteOperation = speedhttp.NewOperation[ledgerDeleteInput, ledgerDeleteOutput](
	"ledger.delete",
	http.MethodPost,
	"/ledger/delete",
	"Delete an event recorded by mistake",
	"Delete an event and state the reason. After deletion, the item's status, dependency satisfaction, owner, work branch and metrics are as if the event had never been recorded; calling again on an already deleted event returns the original result.",
	&speedhttp.RequestBody{
		MediaType:   "application/json",
		Description: "Event to delete and the reason.",
		Required:    true,
		Name:        "ledgerDeleteBody",
	},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "Item that owned the deleted event and its current status.",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

//go:embed openapi/ledger_delete.json
var deleteDocument []byte

func deleteTool() tool {
	return tool{
		spec: speedhttp.Spec{
			Endpoint: apiEndpoint,
			Prefix:   "api",
			Version:  "v1",
			Document: deleteDocument,
		},
		operation: deleteOperation,
		handler: func(s *service) gin.HandlerFunc {
			return deleteOperation.Handle(apperr.Handler(func(ctx context.Context, in ledgerDeleteInput) (ledgerDeleteOutput, error) {
				return s.deleteEvent(ctx, in)
			}))
		},
	}
}

func (s *service) deleteEvent(ctx context.Context, in ledgerDeleteInput) (ledgerDeleteOutput, error) {
	at := s.clock.Now()
	var out ledgerDeleteOutput
	err := s.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		itemID, duplicate, err := s.deleteEventInTx(w, in)
		if err != nil {
			return err
		}
		w.afterChanges(func(tx *gorm.DB) error {
			items, loadErr := s.loadItems(tx, itemID)
			if loadErr != nil {
				return loadErr
			}
			wired, wireErr := s.wireListItems(tx, items)
			if wireErr != nil {
				return wireErr
			}
			if len(wired) != 1 {
				return fmt.Errorf("ledger: delete loaded %d items for item %d", len(wired), itemID)
			}
			out = ledgerDeleteOutput{Item: wired[0], Duplicate: duplicate}
			return nil
		})
		return nil
	})
	if err != nil {
		return ledgerDeleteOutput{}, err
	}
	return out, nil
}

func (s *service) deleteEventInTx(w *writer, in ledgerDeleteInput) (ItemID, bool, error) {
	if in.Event <= 0 {
		return 0, false, apperr.New(apperr.InvalidArgument, "missing required field event; event ID must be greater than zero")
	}
	if !hasText(in.Reason) {
		return 0, false, apperr.New(apperr.InvalidArgument, "missing required field reason; deletion requires a reason")
	}
	rows, fetchErr := w.fetchEventRows(EventID(in.Event))
	if fetchErr != nil {
		return 0, false, fetchErr
	}
	if len(rows) == 0 {
		return 0, false, apperr.New(apperr.NotFound, "event %d does not exist", in.Event)
	}
	row := rows[0]
	duplicate := row.DeletedAt != nil

	if !duplicate {
		if row.Event == EventCreated {
			return 0, false, apperr.New(apperr.InvalidArgument,
				"event %d is created and cannot be deleted; use withdrawn to withdraw an item created by mistake", row.ID)
		}
		if row.Event == EventLanded && writeSessionValue(row.By) == 0 {
			return 0, false, apperr.New(apperr.InvalidArgument,
				"event %d is a landing recorded by the service and cannot be deleted; the segment is still on the target branch and would be recorded again after deletion", row.ID)
		}
		item, found, itemErr := w.fetchWriterItem(row.ItemID)
		if itemErr != nil {
			return 0, false, itemErr
		}
		if !found {
			return 0, false, apperr.New(apperr.NotFound, "item %d does not exist", row.ItemID)
		}
		if err := w.touch(row.ItemID); err != nil {
			return 0, false, err
		}
		// Deletion of a submitted or reopened event can change the anchor of
		// later approved events; snapshot before the soft delete hides the row.
		var anchorStates map[EventID]changeAnchorState
		if row.Event == EventSubmitted || row.Event == EventReopened {
			var anchorErr error
			anchorStates, anchorErr = approvedChangeAnchorStates(w.tx, row.ItemID)
			if anchorErr != nil {
				return 0, false, anchorErr
			}
		}
		deletedRow, changeErr := deleteEventChangeRow(w.tx, row.ID)
		if changeErr != nil {
			return 0, false, changeErr
		}
		if err := w.tx.Model(&eventRow{}).Where("id = ?", row.ID).Updates(map[string]any{
			"deleted_at":    w.at,
			"deleted_by":    w.by,
			"delete_reason": in.Reason,
		}).Error; err != nil {
			return 0, false, err
		}
		anchorsChanged := false
		if anchorStates != nil {
			var anchorErr error
			anchorsChanged, anchorErr = resetChangeRowsForAnchorChanges(w.tx, row.ItemID, anchorStates, w.at)
			if anchorErr != nil {
				return 0, false, anchorErr
			}
		}
		if deletedRow || anchorsChanged {
			w.st().wakeChanges = true
		}
		if row.Event == EventBoarded {
			if err := handleDeletedBoarded(w, row); err != nil {
				return 0, false, err
			}
		}
		if err := deleteOriginTrace(w.tx, row.ID); err != nil {
			return 0, false, err
		}
		if err := w.tx.Where("event_id = ?", row.ID).Delete(&segmentCommitRow{}).Error; err != nil {
			return 0, false, err
		}
		if err := w.tx.Where("event_id = ?", row.ID).Delete(&metricRow{}).Error; err != nil {
			return 0, false, err
		}
		if err := w.tx.Where("event_id = ?", row.ID).Delete(&sizeRow{}).Error; err != nil {
			return 0, false, err
		}
		if err := w.refreshCopies(row.ItemID); err != nil {
			return 0, false, err
		}
		if err := w.recomputeDurations(item); err != nil {
			return 0, false, err
		}
		data, dataErr := json.Marshal(EventDeletedData{Event: row.Event})
		if dataErr != nil {
			return 0, false, fmt.Errorf("ledger: encoding event-deleted change data: %w", dataErr)
		}
		if err := w.note(Change{
			Project: item.ProjectID,
			Item:    row.ItemID,
			Kind:    ChangeEventDeleted,
			Ref:     int64(row.ID),
			Data:    data,
		}); err != nil {
			return 0, false, err
		}
	}
	return row.ItemID, duplicate, nil
}

func (w *writer) recomputeDurations(item itemRow) error {
	if err := w.tx.Where("item_id = ? AND name LIKE ?", item.ID, "%..%").Delete(&metricRow{}).Error; err != nil {
		return err
	}
	rows, err := w.fetchItemEvents(item.ID)
	if err != nil {
		return err
	}
	events := make([]bookEvent, len(rows))
	for i, row := range rows {
		events[i] = bookEvent{
			ID:         row.ID,
			At:         row.At.UTC(),
			By:         writeSessionValue(row.By),
			Event:      row.Event,
			Commit:     row.Commit,
			Base:       row.Base,
			Branch:     row.Branch,
			Note:       row.Note,
			Assignee:   writeSessionValue(row.Assignee),
			Backfilled: row.Backfilled,
			Deleted:    row.DeletedAt != nil,
		}
	}
	computed := durationsOf(events)
	if len(computed) == 0 {
		return nil
	}
	metrics := make([]metricRow, 0, len(computed))
	for _, d := range computed {
		itemID := item.ID
		metrics = append(metrics, metricRow{
			ProjectID: item.ProjectID,
			ItemID:    &itemID,
			Name:      d.Name,
			Value:     d.Value.Seconds(),
			At:        d.At,
		})
	}
	return w.tx.Create(&metrics).Error
}
