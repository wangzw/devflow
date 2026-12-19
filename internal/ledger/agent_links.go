package ledger

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/session"
)

//go:embed openapi/ledger_link_agent.json
var ledgerLinkAgentDocument []byte

//go:embed openapi/ledger_unlink_agent.json
var ledgerUnlinkAgentDocument []byte

type ledgerLinkAgentInput struct {
	Item string `json:"item" required:"true" description:"Item to link, a unit or work item, written as an item reference (such as 12, #41 or example/app#41); #41 refers to the session's default project"`
	Kind string `json:"kind" required:"true" description:"Agent link kind: workflow (a Workflow run) or agent (a subagent)"`
	Ref  string `json:"ref" required:"true" description:"Identifier given by Claude Code: a Workflow run starts with wf_, a subagent starts with a, followed by ASCII letters, digits, _ or - and at most 64 characters in total"`
}

type ledgerLinkAgentOutput struct {
	Link      ledgerAgent `json:"link" description:"Agent link"`
	Duplicate bool        `json:"duplicate" description:"True when an existing active link was returned and nothing was added"`
}

type ledgerUnlinkAgentInput struct {
	Link   int64  `json:"link" required:"true" description:"Agent link ID"`
	Reason string `json:"reason" required:"true" description:"Why the link is being removed; cannot be empty"`
}

type ledgerUnlinkAgentOutput struct {
	Link      ledgerAgent `json:"link" description:"Agent link"`
	Duplicate bool        `json:"duplicate" description:"True when the link was already removed and the original result was returned"`
}

type ledgerAgent struct {
	ID           int64      `json:"id" description:"Agent link ID"`
	Item         ledgerItem `json:"item" description:"Item the link belongs to"`
	Kind         string     `json:"kind" description:"Agent link kind: workflow or agent"`
	Ref          string     `json:"ref" description:"Identifier given by Claude Code"`
	At           time.Time  `json:"at" description:"Time the link was recorded"`
	By           string     `json:"by" description:"Session name that recorded the link"`
	RemovedAt    *time.Time `json:"removed_at" nullable:"true" description:"Time the link was removed; null while active"`
	RemovedBy    *string    `json:"removed_by" nullable:"true" description:"Session name that removed the link; null while active"`
	RemoveReason *string    `json:"remove_reason" nullable:"true" description:"Why the link was removed; null while active"`
}

// AgentLinks returns the agent links matching f ordered by ID.
func (s *service) AgentLinks(tx *gorm.DB, f LinkFilter) ([]AgentLink, error) {
	return loadAgentLinks(tx, f)
}

func linkAgentTool() tool {
	op := speedhttp.NewOperation[ledgerLinkAgentInput, ledgerLinkAgentOutput](
		"ledger.link_agent",
		http.MethodPost,
		"/ledger/link_agent",
		"Link an agent to an item",
		"Record that a Workflow run or subagent works on a unit or work item. Linking the same kind and ref to the same item again returns the original link; linking it to another item while active is rejected.",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "Agent link to record.",
			Required:    true,
			Name:        "ledgerLinkAgentBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "Agent link and whether it was an existing one.",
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
			Document: ledgerLinkAgentDocument,
		},
		operation: op,
		handler: func(s *service) gin.HandlerFunc {
			return op.Handle(apperr.Handler(func(ctx context.Context, in ledgerLinkAgentInput) (ledgerLinkAgentOutput, error) {
				return s.linkAgent(ctx, in)
			}))
		},
	}
}

func unlinkAgentTool() tool {
	op := speedhttp.NewOperation[ledgerUnlinkAgentInput, ledgerUnlinkAgentOutput](
		"ledger.unlink_agent",
		http.MethodPost,
		"/ledger/unlink_agent",
		"Remove an agent link",
		"Record that an agent link was registered by mistake, with a reason. Removing an already removed link returns its original result without changes.",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "Agent link to remove.",
			Required:    true,
			Name:        "ledgerUnlinkAgentBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "Agent link and whether it was already removed.",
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
			Document: ledgerUnlinkAgentDocument,
		},
		operation: op,
		handler: func(s *service) gin.HandlerFunc {
			return op.Handle(apperr.Handler(func(ctx context.Context, in ledgerUnlinkAgentInput) (ledgerUnlinkAgentOutput, error) {
				return s.unlinkAgent(ctx, in)
			}))
		},
	}
}

func (s *service) wireAgentLinks(tx *gorm.DB, links []AgentLink) ([]ledgerAgent, error) {
	out := make([]ledgerAgent, 0, len(links))
	if len(links) == 0 {
		return out, nil
	}

	itemSet := make(map[ItemID]bool)
	sessionSet := make(map[session.SessionID]bool)
	for _, link := range links {
		if link.Item != 0 {
			itemSet[link.Item] = true
		}
		if link.By != 0 {
			sessionSet[link.By] = true
		}
		if link.RemovedBy != 0 {
			sessionSet[link.RemovedBy] = true
		}
	}

	itemIDs := make([]ItemID, 0, len(itemSet))
	for id := range itemSet {
		itemIDs = append(itemIDs, id)
	}
	sort.Slice(itemIDs, func(i, j int) bool { return itemIDs[i] < itemIDs[j] })
	itemsByID := make(map[ItemID]ledgerItem, len(itemIDs))
	if len(itemIDs) > 0 {
		items, err := s.loadItemsStatus(tx, itemIDs)
		if err != nil {
			return nil, err
		}
		wired, err := s.wireItems(tx, items)
		if err != nil {
			return nil, err
		}
		for _, item := range wired {
			itemsByID[ItemID(item.ID)] = item
		}
	}

	names, err := s.showSessionNames(tx, sessionSet)
	if err != nil {
		return nil, err
	}
	for _, link := range links {
		item, ok := itemsByID[link.Item]
		if !ok {
			return nil, fmt.Errorf("ledger: agent link %d item %d is missing", link.ID, link.Item)
		}
		by, err := showRecorderName(names, link.By)
		if err != nil {
			return nil, err
		}
		shown := ledgerAgent{
			ID:   int64(link.ID),
			Item: item,
			Kind: link.Kind,
			Ref:  link.Ref,
			At:   clock.Local(link.At),
			By:   by,
		}
		if !link.RemovedAt.IsZero() {
			removedAt := clock.Local(link.RemovedAt)
			shown.RemovedAt = &removedAt
			if link.RemovedBy != 0 {
				removedBy, err := wireSessionName(names, link.RemovedBy)
				if err != nil {
					return nil, err
				}
				shown.RemovedBy = removedBy
			}
			reason := link.RemoveReason
			shown.RemoveReason = &reason
		}
		out = append(out, shown)
	}
	return out, nil
}

func validAgentRef(kind, ref string) bool {
	var prefix string
	switch kind {
	case LinkWorkflow:
		prefix = "wf_"
	case LinkAgent:
		prefix = "a"
	default:
		return false
	}
	if len(ref) > 64 || !strings.HasPrefix(ref, prefix) {
		return false
	}
	rest := ref[len(prefix):]
	if rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func (s *service) linkAgent(ctx context.Context, in ledgerLinkAgentInput) (ledgerLinkAgentOutput, error) {
	at := s.clock.Now()
	var out ledgerLinkAgentOutput
	err := s.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		itemRef := normalizedText(in.Item)
		if itemRef == "" {
			return apperr.New(apperr.InvalidArgument, "missing required field item")
		}
		if !hasText(in.Kind) {
			return apperr.New(apperr.InvalidArgument, "missing required field kind")
		}
		if !hasText(in.Ref) {
			return apperr.New(apperr.InvalidArgument, "missing required field ref")
		}
		kind := in.Kind
		ref := in.Ref
		switch kind {
		case LinkWorkflow, LinkAgent:
		default:
			return apperr.New(apperr.InvalidArgument,
				"kind must be workflow or agent, got %q", kind)
		}
		if !validAgentRef(kind, ref) {
			return apperr.New(apperr.InvalidArgument,
				"ref %q is not valid for kind %s; it must start with wf_ for workflow or a for agent, contain only ASCII letters, digits, _ or - after the prefix, and have at most 64 characters in total",
				ref, kind)
		}

		item, err := s.ResolveItem(ctx, w.tx, itemRef, "")
		if err != nil {
			return err
		}
		if item.Kind == KindTask {
			return apperr.New(apperr.InvalidArgument,
				"item %d is a task; an agent link can only be registered on a unit or work item", item.ID)
		}

		active, err := loadAgentLinks(w.tx, LinkFilter{Kind: kind, Ref: ref, Active: true})
		if err != nil {
			return err
		}
		if len(active) > 0 {
			existing := active[0]
			if existing.Item == item.ID {
				shown, wireErr := s.wireAgentLinks(w.tx, []AgentLink{existing})
				if wireErr != nil {
					return wireErr
				}
				if len(shown) != 1 {
					return fmt.Errorf("ledger: wireAgentLinks returned %d links for link %d", len(shown), existing.ID)
				}
				out = ledgerLinkAgentOutput{Link: shown[0], Duplicate: true}
				return nil
			}
			other, getErr := s.Get(w.tx, existing.Item)
			if getErr != nil {
				return getErr
			}
			return apperr.New(apperr.InvalidArgument,
				"agent link %s %q is already registered on item %d (%s %q)",
				kind, ref, other.ID, other.Kind.Label(), other.Title)
		}

		row := agentLinkRowFromAgentLink(AgentLink{
			Project: item.Project,
			Item:    item.ID,
			Kind:    kind,
			Ref:     ref,
			At:      at,
			By:      w.by,
		})
		if err := w.tx.Create(&row).Error; err != nil {
			return fmt.Errorf("ledger: creating agent link: %w", err)
		}
		data, err := json.Marshal(AgentLinkData{Kind: kind, Ref: ref})
		if err != nil {
			return fmt.Errorf("ledger: encoding agent-linked change data: %w", err)
		}
		if err := w.note(Change{
			Project: item.Project,
			Item:    item.ID,
			Kind:    ChangeAgentLinked,
			Ref:     int64(row.ID),
			Data:    data,
		}); err != nil {
			return err
		}
		shown, err := s.wireAgentLinks(w.tx, []AgentLink{row.agentLink()})
		if err != nil {
			return err
		}
		if len(shown) != 1 {
			return fmt.Errorf("ledger: wireAgentLinks returned %d links for link %d", len(shown), row.ID)
		}
		out = ledgerLinkAgentOutput{Link: shown[0], Duplicate: false}
		return nil
	})
	if err != nil {
		return ledgerLinkAgentOutput{}, err
	}
	return out, nil
}

func (s *service) unlinkAgent(ctx context.Context, in ledgerUnlinkAgentInput) (ledgerUnlinkAgentOutput, error) {
	at := s.clock.Now()
	var out ledgerUnlinkAgentOutput
	err := s.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		if in.Link <= 0 {
			if in.Link == 0 {
				return apperr.New(apperr.InvalidArgument, "missing required field link")
			}
			return apperr.New(apperr.InvalidArgument, "link must be greater than zero, got %d", in.Link)
		}
		var rows []agentLinkRow
		if err := w.tx.Where("id = ?", in.Link).Limit(1).Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: loading agent link %d: %w", in.Link, err)
		}
		if len(rows) == 0 {
			return apperr.New(apperr.NotFound, "agent link %d does not exist", in.Link)
		}
		row := rows[0]
		if row.RemovedAt != nil {
			shown, wireErr := s.wireAgentLinks(w.tx, []AgentLink{row.agentLink()})
			if wireErr != nil {
				return wireErr
			}
			if len(shown) != 1 {
				return fmt.Errorf("ledger: wireAgentLinks returned %d links for link %d", len(shown), row.ID)
			}
			out = ledgerUnlinkAgentOutput{Link: shown[0], Duplicate: true}
			return nil
		}

		reason := normalizedText(in.Reason)
		if reason == "" {
			return apperr.New(apperr.InvalidArgument, "missing required field reason")
		}
		if err := w.tx.Model(&agentLinkRow{}).Where("id = ?", row.ID).Updates(map[string]any{
			"removed_at":    w.at,
			"removed_by":    w.by,
			"remove_reason": reason,
		}).Error; err != nil {
			return fmt.Errorf("ledger: removing agent link %d: %w", row.ID, err)
		}
		removedAt := w.at.UTC()
		removedBy := w.by
		row.RemovedAt = &removedAt
		row.RemovedBy = &removedBy
		row.RemoveReason = reason

		data, err := json.Marshal(AgentLinkData{Kind: row.Kind, Ref: row.Ref})
		if err != nil {
			return fmt.Errorf("ledger: encoding agent-unlinked change data: %w", err)
		}
		if err := w.note(Change{
			Project: row.ProjectID,
			Item:    row.ItemID,
			Kind:    ChangeAgentUnlinked,
			Ref:     int64(row.ID),
			Data:    data,
		}); err != nil {
			return err
		}
		shown, err := s.wireAgentLinks(w.tx, []AgentLink{row.agentLink()})
		if err != nil {
			return err
		}
		if len(shown) != 1 {
			return fmt.Errorf("ledger: wireAgentLinks returned %d links for link %d", len(shown), row.ID)
		}
		out = ledgerUnlinkAgentOutput{Link: shown[0], Duplicate: false}
		return nil
	})
	if err != nil {
		return ledgerUnlinkAgentOutput{}, err
	}
	return out, nil
}
