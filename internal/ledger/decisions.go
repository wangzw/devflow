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
	"github.com/wangzw/devflow/internal/mdtext"
)

const (
	decisionSourceSession = "session"
	decisionSourceUser    = "user"
)

type ledgerDecideInput struct {
	Project  *string  `json:"project" description:"Project full name; used to interpret #41; when item is omitted, the project the item is registered in; defaults to the session's default project; returns invalid-argument when it does not match the item's project"`
	Item     *string  `json:"item" description:"Item reference in one of three forms: 12, #41 or example/app#41; #41 refers to the project given in project, or the session's default project when project is omitted; when omitted, the decision belongs to the project only"`
	Source   *string  `json:"source" description:"Who made the decision: session or user; defaults to session"`
	Question string   `json:"question" required:"true" description:"Question being decided; one line of inline Markdown, at most 200 characters"`
	Options  []string `json:"options" description:"Available options; required when source is session; each option one line of inline Markdown, at most 120 characters"`
	Choice   string   `json:"choice" required:"true" description:"Chosen option; Markdown with paragraphs, lists up to two levels, one level of blockquote, code and http or https links; no headings, horizontal rules or images; a paragraph at most 400 characters, a list item 300, a list 10 items, a code block 400, the whole value at most 1000 characters"`
	Reason   string   `json:"reason" description:"Reason; required when source is session; Markdown with paragraphs, lists up to two levels, one level of blockquote, code and http or https links; no headings, horizontal rules or images; a paragraph at most 400 characters, a list item 300, a list 10 items, a code block 400, the whole value at most 800 characters"`
	Undo     string   `json:"undo" description:"How to undo; required when source is session; one line of inline Markdown, at most 200 characters"`
}

type ledgerDecideOutput struct {
	ID int64 `json:"id" description:"Decision ID"`
}

//go:embed openapi/ledger_decide.json
var ledgerDecideDocument []byte

func decideTool() tool {
	op := speedhttp.NewOperation[ledgerDecideInput, ledgerDecideOutput](
		"ledger.decide",
		http.MethodPost,
		"/ledger/decide",
		"Record a decision made by the session or the user",
		"Record a decision's question, choice and, when the session decided, options, reason and undo method; it may belong to an item or only to the project. When the same session registers identical content again, the original ID is returned.",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "Decision to record.",
			Required:    true,
			Name:        "ledgerDecideBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "Decision ID.",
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

func validateDecisionSource(source string) (string, error) {
	if source == decisionSourceSession || source == decisionSourceUser {
		return source, nil
	}
	return "", apperr.New(apperr.InvalidArgument, "source must be session or user, got %q", source)
}

func (s *service) recordDecision(ctx context.Context, w *writer, in ledgerDecideInput, at time.Time) (DecisionID, error) {
	source := decisionSourceSession
	if in.Source != nil {
		var err error
		source, err = validateDecisionSource(*in.Source)
		if err != nil {
			return 0, err
		}
	}
	if strings.TrimSpace(in.Question) == "" {
		return 0, apperr.New(apperr.InvalidArgument, "missing required field question")
	}
	if source == decisionSourceSession && len(in.Options) == 0 {
		return 0, apperr.New(apperr.InvalidArgument, "missing required field options")
	}
	for i, option := range in.Options {
		if strings.TrimSpace(option) == "" {
			return 0, apperr.New(apperr.InvalidArgument, "options[%d] cannot be empty", i)
		}
	}
	if strings.TrimSpace(in.Choice) == "" {
		return 0, apperr.New(apperr.InvalidArgument, "missing required field choice")
	}
	if source == decisionSourceSession {
		if strings.TrimSpace(in.Reason) == "" {
			return 0, apperr.New(apperr.InvalidArgument, "missing required field reason")
		}
		if strings.TrimSpace(in.Undo) == "" {
			return 0, apperr.New(apperr.InvalidArgument, "missing required field undo")
		}
	}
	if err := mdtext.Question.Check("question", in.Question); err != nil {
		return 0, err
	}
	if err := checkOptionsText(in.Options); err != nil {
		return 0, err
	}
	if err := mdtext.Choice.Check("choice", in.Choice); err != nil {
		return 0, err
	}
	if err := mdtext.DecisionReason.Check("reason", in.Reason); err != nil {
		return 0, err
	}
	if err := mdtext.Undo.Check("undo", in.Undo); err != nil {
		return 0, err
	}
	options := in.Options
	if options == nil {
		options = []string{}
	}

	d := Decision{
		Source:   source,
		Question: in.Question,
		Options:  options,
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
	originalQuestions, originalChoices, err := loadOriginalDecisionContent(tx, rows)
	if err != nil {
		return 0, false, err
	}
	for _, row := range rows {
		existing, err := row.decision()
		if err != nil {
			return 0, false, err
		}
		if original, ok := originalQuestions[existing.ID]; ok {
			existing.Question = original
		}
		if original, ok := originalChoices[existing.ID]; ok {
			existing.Choice = original
		}
		if sameDecisionContent(existing, d) {
			return existing.ID, true, nil
		}
	}
	return 0, false, nil
}

func sameDecisionContent(a, b Decision) bool {
	return a.Source == b.Source &&
		a.Project == b.Project &&
		a.Item == b.Item &&
		a.Question == b.Question &&
		slices.Equal(a.Options, b.Options) &&
		a.Choice == b.Choice &&
		a.Reason == b.Reason &&
		a.Undo == b.Undo
}

func (s *service) Decisions(tx *gorm.DB, f Filter) ([]Decision, error) {
	empty, rangeErr := validateTimeRange(f.From, f.To)
	if rangeErr != nil {
		return nil, rangeErr
	}
	if empty {
		return []Decision{}, nil
	}
	query := tx.Model(&decisionRow{})
	if f.Project != 0 {
		query = query.Where("project_id = ?", f.Project)
	}
	if f.Item != 0 {
		query = query.Where("item_id = ?", f.Item)
	}
	if !f.Since.IsZero() {
		query = query.Where("at >= ?", f.Since.UTC())
	}
	if !f.From.IsZero() {
		query = query.Where("at >= ? AND at < ?", f.From.UTC(), f.To.UTC())
	}
	var rows []decisionRow
	if err := query.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Decision, 0, len(rows))
	ids := make([]DecisionID, 0, len(rows))
	for _, row := range rows {
		decision, err := row.decision()
		if err != nil {
			return nil, err
		}
		out = append(out, decision)
		ids = append(ids, decision.ID)
	}
	corrected, err := loadDecisionCorrectedAt(tx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].CorrectedAt = corrected[out[i].ID]
	}
	return out, nil
}

func (s *service) AddDecision(tx *gorm.DB, d Decision) (DecisionID, error) {
	source := d.Source
	if source == "" {
		source = decisionSourceSession
	}
	source, err := validateDecisionSource(source)
	if err != nil {
		return 0, err
	}
	if d.Item != 0 {
		var items []itemRow
		if err := tx.Where("id = ?", d.Item).Limit(1).Find(&items).Error; err != nil {
			return 0, err
		}
		if len(items) == 0 {
			return 0, apperr.New(apperr.NotFound, "item %d does not exist", d.Item)
		}
		if items[0].ProjectID != d.Project {
			return 0, apperr.New(apperr.InvalidArgument, "item %d does not belong to project %d", d.Item, d.Project)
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
		Source:    source,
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
