package ledger

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

type ledgerDecideInput struct {
	Project  *string  `json:"project" description:"项目全名；用来解释 #41；没有写 item 时是登记所属的项目，不写时用会话的默认项目；与 item 的项目不符时返回 invalid-argument"`
	Item     *string  `json:"item" description:"条目引用，可写 12、#41、example/app#41 三种形式；#41 指 project 所指的项目，没有写 project 时是会话的默认项目；不写时决定只属于项目"`
	Question string   `json:"question" required:"true" description:"决定的是什么问题"`
	Options  []string `json:"options" required:"true" description:"有哪些选项，至少一个"`
	Choice   string   `json:"choice" required:"true" description:"选了哪个"`
	Reason   string   `json:"reason" required:"true" description:"理由"`
	Undo     string   `json:"undo" required:"true" description:"怎样撤销"`
}

type ledgerDecideOutput struct {
	ID int64 `json:"id" description:"决策编号"`
}

//go:embed openapi/ledger_decide.json
var ledgerDecideDocument []byte

func decideTool() tool {
	op := speedhttp.NewOperation[ledgerDecideInput, ledgerDecideOutput](
		"ledger.decide",
		http.MethodPost,
		"/ledger/decide",
		"登记会话自己作的决定",
		"登记决定的问题、选项、选择、理由和撤销的办法，可以属于一个条目或者只属于项目。同一个会话重复登记相同内容时返回原来的编号。",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "要登记的决策。",
			Required:    true,
			Name:        "ledgerDecideBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "决策的编号。",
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
			Document: ledgerDecideDocument,
		},
		operation: op,
		handler: func(s *service) gin.HandlerFunc {
			return op.Handle(apperr.Handler(func(ctx context.Context, in ledgerDecideInput) (ledgerDecideOutput, error) {
				return s.decide(ctx, in)
			}))
		},
	}
}

func (s *service) decide(ctx context.Context, in ledgerDecideInput) (ledgerDecideOutput, error) {
	at := s.clock.Now()
	var out ledgerDecideOutput
	err := s.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		id, err := s.recordDecision(ctx, w, in, at)
		if err != nil {
			return err
		}
		out.ID = int64(id)
		return nil
	})
	if err != nil {
		return ledgerDecideOutput{}, err
	}
	return out, nil
}

func (s *service) recordDecision(ctx context.Context, w *writer, in ledgerDecideInput, at time.Time) (DecisionID, error) {
	if strings.TrimSpace(in.Question) == "" {
		return 0, apperr.New(apperr.InvalidArgument, "缺少必填字段 question")
	}
	if len(in.Options) == 0 {
		return 0, apperr.New(apperr.InvalidArgument, "缺少必填字段 options")
	}
	for i, option := range in.Options {
		if strings.TrimSpace(option) == "" {
			return 0, apperr.New(apperr.InvalidArgument, "options[%d] 不能为空", i)
		}
	}
	if strings.TrimSpace(in.Choice) == "" {
		return 0, apperr.New(apperr.InvalidArgument, "缺少必填字段 choice")
	}
	if strings.TrimSpace(in.Reason) == "" {
		return 0, apperr.New(apperr.InvalidArgument, "缺少必填字段 reason")
	}
	if strings.TrimSpace(in.Undo) == "" {
		return 0, apperr.New(apperr.InvalidArgument, "缺少必填字段 undo")
	}

	d := Decision{
		Question: in.Question,
		Options:  in.Options,
		Choice:   in.Choice,
		Reason:   in.Reason,
		Undo:     in.Undo,
		By:       w.by,
		At:       at,
	}
	project, item, err := s.recordScope(ctx, w.tx, in.Item, in.Project)
	if err != nil {
		return 0, err
	}
	d.Project = project
	d.Item = item

	existing, found, err := s.duplicateDecision(w.tx, d)
	if err != nil {
		return 0, err
	}
	if found {
		return existing, nil
	}
	return s.AddDecision(w.tx, d)
}

func (s *service) duplicateDecision(tx *gorm.DB, d Decision) (DecisionID, bool, error) {
	var rows []decisionRow
	if err := tx.Where(`"by" = ?`, d.By).Order("id ASC").Find(&rows).Error; err != nil {
		return 0, false, err
	}
	for _, row := range rows {
		existing, err := row.decision()
		if err != nil {
			return 0, false, err
		}
		if sameDecisionContent(existing, d) {
			return existing.ID, true, nil
		}
	}
	return 0, false, nil
}

func sameDecisionContent(a, b Decision) bool {
	return a.Project == b.Project &&
		a.Item == b.Item &&
		a.Question == b.Question &&
		slices.Equal(a.Options, b.Options) &&
		a.Choice == b.Choice &&
		a.Reason == b.Reason &&
		a.Undo == b.Undo
}

func (s *service) Decisions(tx *gorm.DB, f Filter) ([]Decision, error) {
	query := tx.Model(&decisionRow{})
	if f.Project != 0 {
		query = query.Where("project_id = ?", f.Project)
	}
	if f.Item != 0 {
		query = query.Where("item_id = ?", f.Item)
	}
	var rows []decisionRow
	if err := query.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Decision, 0, len(rows))
	for _, row := range rows {
		decision, err := row.decision()
		if err != nil {
			return nil, err
		}
		if !f.Since.IsZero() && decision.At.Before(f.Since) {
			continue
		}
		out = append(out, decision)
	}
	return out, nil
}

func (s *service) AddDecision(tx *gorm.DB, d Decision) (DecisionID, error) {
	if d.Item != 0 {
		var items []itemRow
		if err := tx.Where("id = ?", d.Item).Limit(1).Find(&items).Error; err != nil {
			return 0, err
		}
		if len(items) == 0 {
			return 0, apperr.New(apperr.NotFound, "条目 %d 不存在", d.Item)
		}
		if items[0].ProjectID != d.Project {
			return 0, apperr.New(apperr.InvalidArgument, "条目 %d 不属于项目 %d", d.Item, d.Project)
		}
	}
	at := d.At
	if at.IsZero() {
		at = s.clock.Now()
	}
	at = at.UTC()
	options := ""
	if d.Options != nil {
		encoded, err := json.Marshal(d.Options)
		if err != nil {
			return 0, fmt.Errorf("ledger: encoding decision options: %w", err)
		}
		options = string(encoded)
	}
	row := decisionRow{
		ProjectID: d.Project,
		At:        at,
		By:        writeSessionPtr(d.By),
		Question:  d.Question,
		Options:   options,
		Choice:    d.Choice,
		Reason:    d.Reason,
		Undo:      d.Undo,
	}
	if d.Item != 0 {
		item := d.Item
		row.ItemID = &item
	}
	if err := tx.Create(&row).Error; err != nil {
		return 0, err
	}
	return row.ID, nil
}
