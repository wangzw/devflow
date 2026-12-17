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
	Event  int64  `json:"event" required:"true" description:"要删除的事件编号"`
	Reason string `json:"reason" required:"true" description:"为什么删除，不能为空"`
}

type ledgerDeleteOutput struct {
	Item      ledgerListItem `json:"item" description:"被删除的事件所属的条目和它现在的状态"`
	Duplicate bool           `json:"duplicate" description:"为真表示这件事已经删除过，这次没有改变任何内容"`
}

var deleteOperation = speedhttp.NewOperation[ledgerDeleteInput, ledgerDeleteOutput](
	"ledger.delete",
	http.MethodPost,
	"/ledger/delete",
	"删除登记错的一件事",
	"删除一件事并写明原因。删除之后条目的状态、依赖是否满足、负责人、工作分支和统计信息与没有登记过它时相同；已经删除过的再次调用返回原来的结果。",
	&speedhttp.RequestBody{
		MediaType:   "application/json",
		Description: "要删除的事件和原因。",
		Required:    true,
		Name:        "ledgerDeleteBody",
	},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "被删除的事件所属的条目和它现在的状态。",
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
		return 0, false, apperr.New(apperr.InvalidArgument, "缺少必填字段 event，事件编号必须大于零")
	}
	if !hasText(in.Reason) {
		return 0, false, apperr.New(apperr.InvalidArgument, "缺少必填字段 reason，删除必须写明原因")
	}
	rows, fetchErr := w.fetchEventRows(EventID(in.Event))
	if fetchErr != nil {
		return 0, false, fetchErr
	}
	if len(rows) == 0 {
		return 0, false, apperr.New(apperr.NotFound, "事件 %d 不存在", in.Event)
	}
	row := rows[0]
	duplicate := row.DeletedAt != nil

	if !duplicate {
		if row.Event == EventCreated {
			return 0, false, apperr.New(apperr.InvalidArgument,
				"事件 %d 是 created，不能删除；条目建错了用 withdrawn 撤回", row.ID)
		}
		if row.Event == EventLanded && writeSessionValue(row.By) == 0 {
			return 0, false, apperr.New(apperr.InvalidArgument,
				"事件 %d 是服务登记的落地，不能删除；合并段还在目标分支上，删除之后会再次登记", row.ID)
		}
		item, found, itemErr := w.fetchWriterItem(row.ItemID)
		if itemErr != nil {
			return 0, false, itemErr
		}
		if !found {
			return 0, false, apperr.New(apperr.NotFound, "条目 %d 不存在", row.ItemID)
		}
		if err := w.touch(row.ItemID); err != nil {
			return 0, false, err
		}
		if err := w.tx.Model(&eventRow{}).Where("id = ?", row.ID).Updates(map[string]any{
			"deleted_at":    w.at,
			"deleted_by":    w.by,
			"delete_reason": in.Reason,
		}).Error; err != nil {
			return 0, false, err
		}
		if err := w.tx.Where("event_id = ?", row.ID).Delete(&segmentCommitRow{}).Error; err != nil {
			return 0, false, err
		}
		if err := w.tx.Where("event_id = ?", row.ID).Delete(&metricRow{}).Error; err != nil {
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
