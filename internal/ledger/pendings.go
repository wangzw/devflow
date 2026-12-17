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
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

//go:embed openapi/ledger_raise.json
var ledgerRaiseDocument []byte

//go:embed openapi/ledger_resolve.json
var ledgerResolveDocument []byte

type ledgerRaiseInput struct {
	Project        *string   `json:"project" description:"项目全名；用来解释 #41；没有写 item 时是登记所属的项目，不写时用会话的默认项目；与 item 的项目不符时返回 invalid-argument"`
	Item           *string   `json:"item" description:"所属条目，可写 12、#41、example/app#41 三种形式；#41 指 project 所指的项目，没有写 project 时是会话的默认项目；不写时待定事项只属于项目"`
	Kind           string    `json:"kind" required:"true" description:"待定事项的种类：decision 要用户决定，blocker 只有用户能解决"`
	Question       string    `json:"question" required:"true" description:"要决定或解决什么"`
	Context        string    `json:"context" required:"true" description:"背景"`
	Options        *[]string `json:"options" description:"选项"`
	Recommendation *string   `json:"recommendation" description:"建议"`
}

type ledgerRaiseOutput struct {
	ID int64 `json:"id" description:"待定事项编号"`
}

type ledgerResolveInput struct {
	Pending    int64  `json:"pending" required:"true" description:"待定事项的编号"`
	Resolution string `json:"resolution" required:"true" description:"用户的答复，或者怎样解决的"`
}

type ledgerResolveOutput struct {
	ID         int64     `json:"id" description:"待定事项编号"`
	ResolvedAt time.Time `json:"resolved_at" description:"登记结果的时刻"`
}

func raiseTool() tool {
	op := speedhttp.NewOperation[ledgerRaiseInput, ledgerRaiseOutput](
		"ledger.raise",
		http.MethodPost,
		"/ledger/raise",
		"登记待定事项",
		"登记一个等用户决定或只有用户能解决的待定事项；同一会话对没有结果的待定事项重复登记相同内容时返回原来的编号，已有结果的另记一条。",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "要登记的待定事项。",
			Required:    true,
			Name:        "ledgerRaiseBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "待定事项的编号。",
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
			Document: ledgerRaiseDocument,
		},
		operation: op,
		handler: func(s *service) gin.HandlerFunc {
			return op.Handle(apperr.Handler(func(ctx context.Context, in ledgerRaiseInput) (ledgerRaiseOutput, error) {
				return s.raisePending(ctx, in)
			}))
		},
	}
}

func resolveTool() tool {
	op := speedhttp.NewOperation[ledgerResolveInput, ledgerResolveOutput](
		"ledger.resolve",
		http.MethodPost,
		"/ledger/resolve",
		"登记待定事项的结果",
		"登记待定事项的结果；已有相同结果时返回原来的结果，已有另一个结果时返回错误。",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "待定事项和它的结果。",
			Required:    true,
			Name:        "ledgerResolveBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "待定事项编号和登记结果的时刻。",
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
			Document: ledgerResolveDocument,
		},
		operation: op,
		handler: func(s *service) gin.HandlerFunc {
			return op.Handle(apperr.Handler(func(ctx context.Context, in ledgerResolveInput) (ledgerResolveOutput, error) {
				return s.resolvePending(ctx, in)
			}))
		},
	}
}

func pendingOptionPrefix(index int) string {
	return fmt.Sprintf("第 %d 项（options[%d]）", index+1, index)
}

func encodePendingOptions(options []string) (string, error) {
	if len(options) == 0 {
		return "", nil
	}
	data, err := json.Marshal(options)
	if err != nil {
		return "", fmt.Errorf("ledger: encoding pending options: %w", err)
	}
	return string(data), nil
}

func (s *service) recordScope(ctx context.Context, tx *gorm.DB, itemRef, projectRef *string) (external.ProjectID, ItemID, error) {
	projectName := ""
	if projectRef != nil {
		projectName = *projectRef
	}
	if itemRef != nil {
		item, err := s.ResolveItem(ctx, tx, *itemRef, projectName)
		if err != nil {
			return 0, 0, err
		}
		return item.Project, item.ID, nil
	}
	project, err := s.sessions.ProjectOf(ctx, tx, projectName)
	if err != nil {
		return 0, 0, err
	}
	if project.ID == 0 {
		return 0, 0, apperr.New(apperr.UnknownProject, "项目没有登记")
	}
	return project.ID, 0, nil
}

func (s *service) raisePending(ctx context.Context, in ledgerRaiseInput) (ledgerRaiseOutput, error) {
	at := s.clock.Now()
	var out ledgerRaiseOutput
	err := s.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		if strings.TrimSpace(in.Kind) == "" {
			return apperr.New(apperr.InvalidArgument, "缺少必填字段 kind")
		}
		if in.Kind != PendingDecision && in.Kind != PendingBlocker {
			return apperr.New(apperr.InvalidArgument, "kind 必须是 decision 或 blocker 之一，收到 %q", in.Kind)
		}
		if strings.TrimSpace(in.Question) == "" {
			return apperr.New(apperr.InvalidArgument, "缺少必填字段 question")
		}
		if strings.TrimSpace(in.Context) == "" {
			return apperr.New(apperr.InvalidArgument, "缺少必填字段 context")
		}
		var options []string
		if in.Options != nil {
			options = *in.Options
			for i, option := range options {
				if strings.TrimSpace(option) == "" {
					return apperr.New(apperr.InvalidArgument, "%s不能为空", pendingOptionPrefix(i))
				}
			}
		}
		project, item, err := s.recordScope(ctx, w.tx, in.Item, in.Project)
		if err != nil {
			return err
		}
		recommendation := ""
		if in.Recommendation != nil {
			recommendation = *in.Recommendation
		}

		var candidates []pendingRow
		if queryErr := pendingCandidates(w.tx, project, w.by).Find(&candidates).Error; queryErr != nil {
			return fmt.Errorf("ledger: finding duplicate pending: %w", queryErr)
		}
		for _, candidate := range candidates {
			p, decodeErr := candidate.pending()
			if decodeErr != nil {
				return fmt.Errorf("ledger: decoding pending %d: %w", candidate.ID, decodeErr)
			}
			if p.Project != project || p.Item != item || p.Kind != in.Kind ||
				p.Question != in.Question || p.Context != in.Context ||
				p.Recommendation != recommendation || !slices.Equal(p.Options, options) {
				continue
			}
			out = ledgerRaiseOutput{ID: int64(p.ID)}
			return nil
		}

		encoded, err := encodePendingOptions(options)
		if err != nil {
			return err
		}
		row := pendingRow{
			ProjectID:      project,
			Kind:           in.Kind,
			Question:       in.Question,
			Context:        in.Context,
			Options:        encoded,
			Recommendation: recommendation,
			RaisedAt:       w.at,
			RaisedBy:       writeSessionPtr(w.by),
		}
		if item != 0 {
			value := item
			row.ItemID = &value
		}
		if err := w.tx.Create(&row).Error; err != nil {
			return fmt.Errorf("ledger: creating pending item: %w", err)
		}
		if err := w.note(Change{
			Project: project,
			Item:    item,
			Kind:    ChangePendingRaised,
			Ref:     int64(row.ID),
		}); err != nil {
			return err
		}
		out = ledgerRaiseOutput{ID: int64(row.ID)}
		return nil
	})
	if err != nil {
		return ledgerRaiseOutput{}, err
	}
	return out, nil
}

func pendingCandidates(tx *gorm.DB, project external.ProjectID, by session.SessionID) *gorm.DB {
	return tx.Where("project_id = ? AND raised_by = ? AND resolved_at IS NULL", project, by).Order("id ASC")
}

func (s *service) resolvePending(ctx context.Context, in ledgerResolveInput) (ledgerResolveOutput, error) {
	at := s.clock.Now()
	var out ledgerResolveOutput
	err := s.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		if in.Pending <= 0 {
			if in.Pending == 0 {
				return apperr.New(apperr.InvalidArgument, "缺少必填字段 pending")
			}
			return apperr.New(apperr.InvalidArgument, "pending 必须大于零，收到 %d", in.Pending)
		}
		if strings.TrimSpace(in.Resolution) == "" {
			return apperr.New(apperr.InvalidArgument, "缺少必填字段 resolution")
		}

		var rows []pendingRow
		if err := w.tx.Where("id = ?", in.Pending).Limit(1).Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: loading pending item %d: %w", in.Pending, err)
		}
		if len(rows) == 0 {
			return apperr.New(apperr.NotFound, "待定事项 %d 不存在", in.Pending)
		}
		row := rows[0]
		if row.ResolvedAt != nil {
			if row.Resolution == in.Resolution {
				out = ledgerResolveOutput{ID: int64(row.ID), ResolvedAt: clock.Local(*row.ResolvedAt)}
				return nil
			}
			return s.pendingAlreadyResolvedError(w.tx, row)
		}

		updates := map[string]any{
			"resolution":  in.Resolution,
			"resolved_at": w.at,
			"resolved_by": w.by,
		}
		if err := w.tx.Model(&pendingRow{}).Where("id = ?", row.ID).Updates(updates).Error; err != nil {
			return fmt.Errorf("ledger: resolving pending item %d: %w", row.ID, err)
		}
		change := Change{
			Project: row.ProjectID,
			Kind:    ChangePendingResolved,
			Ref:     int64(row.ID),
		}
		if row.ItemID != nil {
			change.Item = *row.ItemID
		}
		if err := w.note(change); err != nil {
			return err
		}
		out = ledgerResolveOutput{ID: int64(row.ID), ResolvedAt: clock.Local(w.at)}
		return nil
	})
	if err != nil {
		return ledgerResolveOutput{}, err
	}
	return out, nil
}

func (s *service) pendingAlreadyResolvedError(tx *gorm.DB, row pendingRow) error {
	var resolvedBy session.SessionID
	if row.ResolvedBy != nil {
		resolvedBy = *row.ResolvedBy
	}
	name := recorderName(nil, resolvedBy)
	if resolvedBy != 0 {
		names, err := s.sessions.Names(tx, []session.SessionID{resolvedBy})
		if err != nil {
			return fmt.Errorf("ledger: resolving session name for pending %d: %w", row.ID, err)
		}
		name = recorderName(names, resolvedBy)
		if name == "" {
			name = fmt.Sprintf("%d", resolvedBy)
		}
	}
	resolvedAt := time.Time{}
	if row.ResolvedAt != nil {
		resolvedAt = *row.ResolvedAt
	}
	return apperr.New(apperr.AlreadyResolved,
		"待定事项 %d 已有结果 %q，由会话 %s 在 %s 登记",
		row.ID, row.Resolution, name, clock.Local(resolvedAt).Format(time.RFC3339))
}

func (s *service) Pendings(tx *gorm.DB, f Filter) ([]Pending, error) {
	query := tx.Model(&pendingRow{})
	if f.Pending != 0 {
		query = query.Where("id = ?", f.Pending)
	}
	if f.Project != 0 {
		query = query.Where("project_id = ?", f.Project)
	}
	if f.Item != 0 {
		query = query.Where("item_id = ?", f.Item)
	}
	if f.Unresolved {
		query = query.Where("resolved_at IS NULL")
	}
	var rows []pendingRow
	if err := query.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading pendings: %w", err)
	}
	out := make([]Pending, 0, len(rows))
	for _, row := range rows {
		p, err := row.pending()
		if err != nil {
			return nil, fmt.Errorf("ledger: decoding pending %d: %w", row.ID, err)
		}
		if !f.Since.IsZero() && p.RaisedAt.Before(f.Since) {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func (s *service) PendingSpans(tx *gorm.DB, id ItemID, since time.Time) ([]Span, error) {
	var items []itemRow
	if err := tx.Select("id").Where("id = ?", id).Limit(1).Find(&items).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading item %d: %w", id, err)
	}
	if len(items) == 0 {
		return nil, apperr.New(apperr.NotFound, "条目 %d 不存在", id)
	}

	var rows []pendingRow
	if err := tx.Where("item_id = ?", id).Order("raised_at ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading pending items for item %d: %w", id, err)
	}
	cutoff := since.UTC()
	spans := make([]Span, 0, len(rows))
	for _, row := range rows {
		p, err := row.pending()
		if err != nil {
			return nil, fmt.Errorf("ledger: decoding pending %d: %w", row.ID, err)
		}
		from := p.RaisedAt
		if from.Before(cutoff) {
			from = cutoff
		}
		if !p.ResolvedAt.IsZero() {
			if !p.ResolvedAt.After(cutoff) || !p.ResolvedAt.After(from) {
				continue
			}
		}
		if len(spans) == 0 {
			spans = append(spans, Span{From: from, To: p.ResolvedAt})
			continue
		}
		last := &spans[len(spans)-1]
		if last.To.IsZero() {
			continue
		}
		if !from.After(last.To) {
			if p.ResolvedAt.IsZero() || p.ResolvedAt.After(last.To) {
				last.To = p.ResolvedAt
			}
			continue
		}
		spans = append(spans, Span{From: from, To: p.ResolvedAt})
	}
	return spans, nil
}
