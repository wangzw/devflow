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
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/session"
)

//go:embed openapi/ledger_raise.json
var ledgerRaiseDocument []byte

//go:embed openapi/ledger_resolve.json
var ledgerResolveDocument []byte

type ledgerRaiseInput struct {
	Project        *string   `json:"project" description:"Project full name; used to interpret #41; when item is omitted, the project the item is registered in; defaults to the session's default project; returns invalid-argument when it does not match the item's project"`
	Item           *string   `json:"item" description:"Owning item, in one of three forms: 12, #41 or example/app#41; #41 refers to the project given in project, or the session's default project when project is omitted; when omitted, the pending item belongs to the project only"`
	Kind           string    `json:"kind" required:"true" description:"Pending item kind: decision for a user decision, blocker for something only the user can resolve"`
	Question       string    `json:"question" required:"true" description:"What needs to be decided or resolved; one line of inline Markdown, at most 200 characters"`
	Context        string    `json:"context" required:"true" description:"Context; Markdown with paragraphs, lists up to two levels, one level of blockquote, code and http or https links; no headings, horizontal rules or images; a paragraph at most 400 characters, a list item 300, a list 10 items, a code block 400, the whole value at most 1500 characters"`
	Options        *[]string `json:"options" description:"Options; each option one line of inline Markdown, at most 120 characters"`
	Recommendation *string   `json:"recommendation" description:"Recommendation; Markdown with paragraphs, lists up to two levels, one level of blockquote, code and http or https links; no headings, horizontal rules or images; a paragraph at most 400 characters, a list item 300, a list 10 items, a code block 400, the whole value at most 600 characters"`
}

type ledgerRaiseOutput struct {
	ID int64 `json:"id" description:"Pending item ID"`
}

type ledgerResolveInput struct {
	Pending    int64  `json:"pending" required:"true" description:"Pending item ID"`
	Resolution string `json:"resolution" required:"true" description:"The user's answer or how it was resolved; Markdown with paragraphs, lists up to two levels, one level of blockquote, code and http or https links; no headings, horizontal rules or images; a paragraph at most 400 characters, a list item 300, a list 10 items, a code block 400, the whole value at most 1000 characters"`
}

type ledgerResolveOutput struct {
	ID         int64     `json:"id" description:"Pending item ID"`
	ResolvedAt time.Time `json:"resolved_at" description:"Time the result was recorded"`
}

func raiseTool() tool {
	op := speedhttp.NewOperation[ledgerRaiseInput, ledgerRaiseOutput](
		"ledger.raise",
		http.MethodPost,
		"/ledger/raise",
		"Register a pending item",
		"Register a pending item waiting for a user decision or something only the user can resolve. When the same session registers identical content for an unresolved pending item, the original ID is returned; if it already has a result, a new one is recorded.",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "Pending item to register.",
			Required:    true,
			Name:        "ledgerRaiseBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "Pending item ID.",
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
		"Record a pending item result",
		"Record the result of a pending item; an identical existing result returns the original result, and a different existing result returns an error.",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "Pending item and its result.",
			Required:    true,
			Name:        "ledgerResolveBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "Pending item ID and time the result was recorded.",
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

func checkOptionsText(options []string) error {
	for i, option := range options {
		if err := mdtext.Option.Check(pendingOptionPrefix(i), option); err != nil {
			return err
		}
	}
	return nil
}

func pendingOptionPrefix(index int) string {
	return fmt.Sprintf("option %d (options[%d])", index+1, index)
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
		return 0, 0, apperr.New(apperr.UnknownProject, "project is not registered")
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
			return apperr.New(apperr.InvalidArgument, "missing required field kind")
		}
		if in.Kind != PendingDecision && in.Kind != PendingBlocker {
			return apperr.New(apperr.InvalidArgument, "kind must be decision or blocker, got %q", in.Kind)
		}
		if strings.TrimSpace(in.Question) == "" {
			return apperr.New(apperr.InvalidArgument, "missing required field question")
		}
		if strings.TrimSpace(in.Context) == "" {
			return apperr.New(apperr.InvalidArgument, "missing required field context")
		}
		var options []string
		if in.Options != nil {
			options = *in.Options
			for i, option := range options {
				if strings.TrimSpace(option) == "" {
					return apperr.New(apperr.InvalidArgument, "%s cannot be empty", pendingOptionPrefix(i))
				}
			}
		}
		if err := mdtext.Question.Check("question", in.Question); err != nil {
			return err
		}
		if err := mdtext.Context.Check("context", in.Context); err != nil {
			return err
		}
		if err := checkOptionsText(options); err != nil {
			return err
		}
		recommendation := ""
		if in.Recommendation != nil {
			recommendation = *in.Recommendation
		}
		if err := mdtext.Recommendation.Check("recommendation", recommendation); err != nil {
			return err
		}
		project, item, err := s.recordScope(ctx, w.tx, in.Item, in.Project)
		if err != nil {
			return err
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
				return apperr.New(apperr.InvalidArgument, "missing required field pending")
			}
			return apperr.New(apperr.InvalidArgument, "pending must be greater than zero, got %d", in.Pending)
		}
		if strings.TrimSpace(in.Resolution) == "" {
			return apperr.New(apperr.InvalidArgument, "missing required field resolution")
		}
		if err := mdtext.Resolution.Check("resolution", in.Resolution); err != nil {
			return err
		}

		var rows []pendingRow
		if err := w.tx.Where("id = ?", in.Pending).Limit(1).Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: loading pending item %d: %w", in.Pending, err)
		}
		if len(rows) == 0 {
			return apperr.New(apperr.NotFound, "pending item %d does not exist", in.Pending)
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
		"pending item %d already has result %q, recorded by session %s at %s",
		row.ID, row.Resolution, name, clock.Local(resolvedAt).Format(time.RFC3339))
}

func (s *service) Pendings(tx *gorm.DB, f Filter) ([]Pending, error) {
	empty, err := validateTimeRange(f.From, f.To)
	if err != nil {
		return nil, err
	}
	if empty {
		return []Pending{}, nil
	}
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
	if !f.From.IsZero() {
		const endExpr = "CASE WHEN resolved_at IS NULL THEN ? ELSE resolved_at END"
		query = query.Where("raised_at < ? AND "+endExpr+" >= ?", f.To.UTC(), s.clock.Now().UTC(), f.From.UTC())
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
		return nil, apperr.New(apperr.NotFound, "item %d does not exist", id)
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
