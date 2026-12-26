package ledger

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/session"
)

//go:embed openapi/ledger_update.json
var ledgerUpdateDocument []byte

type ledgerUpdateInput struct {
	Item               string                         `json:"item" required:"true" description:"Item to modify, written as an item reference (such as 12, #41 or example/app#41); #41 refers to the session's default project"`
	Title              *string                        `json:"title" description:"New title; plain text on one line, at most 80 characters"`
	Issue              *int                           `json:"issue" description:"New issue number; 0 removes it"`
	Parent             *string                        `json:"parent" description:"New parent, written as an item reference (such as 12, #41 or example/app#41); an empty string on a unit removes the parent; #41 refers to the session's default project"`
	Owner              *string                        `json:"owner" description:"New owner, written as a session name"`
	AddDependencies    []ledgerDependencyInput        `json:"add_dependencies" description:"Dependencies to add"`
	RemoveDependencies []ledgerUpdateRemoveDependency `json:"remove_dependencies" description:"Dependencies to remove"`
	IntroducedBy       *ledgerIntroducedByInput       `json:"introduced_by" description:"New introduced by, written as {items[], unknown}, replacing the current value; only units can write it, and it cannot be removed"`
}

type ledgerUpdateRemoveDependency struct {
	On     string `json:"on" required:"true" description:"Item whose dependency is removed, written as an item reference (such as 12, #41 or example/app#41); #41 refers to the session's default project"`
	Until  *Event `json:"until" description:"Only remove dependencies waiting for this event; for a waited Task use completed, for a Unit use started, submitted, approved, boarded, landed, completed, and for a Work item use started, completed"`
	Blocks *Step  `json:"blocks" description:"Only remove dependencies blocking this step: start or board; board is only for Units"`
}

func (d *ledgerUpdateRemoveDependency) UnmarshalJSON(data []byte) error {
	if err := rejectUnknownJSONFields(data, "on", "until", "blocks"); err != nil {
		return err
	}
	type plain ledgerUpdateRemoveDependency
	var value plain
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*d = ledgerUpdateRemoveDependency(value)
	return nil
}

func updateTool() tool {
	op := speedhttp.NewOperation[ledgerUpdateInput, ledgerListItem](
		"ledger.update",
		http.MethodPost,
		"/ledger/update",
		"Modify an item in the ledger",
		"Modify an item's title, issue, parent, owner, dependencies and introduced_by without creating events.",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "Item to modify and the changes.",
			Required:    true,
			Name:        "ledgerUpdateBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "Updated item.",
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
			Document: ledgerUpdateDocument,
		},
		operation: op,
		handler: func(s *service) gin.HandlerFunc {
			return op.Handle(apperr.Handler(func(ctx context.Context, in ledgerUpdateInput) (ledgerListItem, error) {
				return s.updateItem(ctx, in)
			}))
		},
	}
}

type updateDepKey struct {
	on     ItemID
	until  Event
	blocks Step
}

type updateDepRow struct {
	key    updateDepKey
	reason string
}

func (s *service) updateItem(ctx context.Context, in ledgerUpdateInput) (ledgerListItem, error) {
	at := s.clock.Now()
	var out ledgerListItem
	err := s.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		item, err := s.applyUpdate(ctx, w, in)
		if err != nil {
			return err
		}
		itemID := item.ID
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
				return fmt.Errorf("ledger: update loaded %d items for item %d", len(wired), itemID)
			}
			out = wired[0]
			return nil
		})
		return nil
	})
	if err != nil {
		return ledgerListItem{}, err
	}
	return out, nil
}

func (s *service) applyUpdate(ctx context.Context, w *writer, in ledgerUpdateInput) (Item, error) {
	if strings.TrimSpace(in.Item) == "" {
		return Item{}, apperr.New(apperr.InvalidArgument, "missing required field item")
	}
	item, itemErr := s.ResolveItem(ctx, w.tx, in.Item, "")
	if itemErr != nil {
		return Item{}, appendErrorPrefix(itemErr, "item: ")
	}
	if item.Kind == KindTask && in.Parent != nil {
		return Item{}, apperr.New(apperr.InvalidArgument, "item %d is a task and cannot have a parent", item.ID)
	}
	if item.Kind == KindTask {
		if in.AddDependencies != nil {
			return Item{}, apperr.New(apperr.InvalidArgument,
				"add_dependencies: item %d (%s %q) is a task; tasks cannot have dependencies, write them on its units",
				item.ID, item.Kind.Label(), item.Title)
		}
		if in.RemoveDependencies != nil {
			return Item{}, apperr.New(apperr.InvalidArgument,
				"remove_dependencies: item %d (%s %q) is a task; tasks cannot have dependencies, write them on its units",
				item.ID, item.Kind.Label(), item.Title)
		}
	}
	if item.Kind == KindWorkItem {
		if in.Issue != nil {
			return Item{}, apperr.New(apperr.InvalidArgument, "item %d is a work item and cannot set issue", item.ID)
		}
		if in.Owner != nil {
			return Item{}, apperr.New(apperr.InvalidArgument, "item %d is a work item and cannot set owner", item.ID)
		}
		if in.Parent != nil && *in.Parent == "" {
			return Item{}, apperr.New(apperr.InvalidArgument, "item %d is a work item; an empty parent cannot remove its parent", item.ID)
		}
	}

	titleChanged := false
	var newTitle string
	if in.Title != nil {
		if strings.TrimSpace(*in.Title) == "" {
			return Item{}, apperr.New(apperr.InvalidArgument, "title cannot be empty")
		}
		if err := mdtext.Title.Check("title", *in.Title); err != nil {
			return Item{}, err
		}
		newTitle = *in.Title
		titleChanged = newTitle != item.Title
	}

	issueChanged := false
	var newIssue int
	if in.Issue != nil {
		if *in.Issue < 0 {
			return Item{}, apperr.New(apperr.InvalidArgument, "issue cannot be negative")
		}
		newIssue = *in.Issue
		if newIssue != item.Issue {
			if newIssue > 0 {
				var existing []itemRow
				if err := w.tx.Where("project_id = ? AND issue = ? AND id <> ?", item.Project, newIssue, item.ID).
					Limit(1).Find(&existing).Error; err != nil {
					return Item{}, err
				}
				if len(existing) > 0 {
					return Item{}, apperr.New(apperr.IssueTaken, "issue #%d already corresponds to item %d (%s %q)", newIssue, existing[0].ID, existing[0].Kind.Label(), existing[0].Title)
				}
			}
			issueChanged = true
		}
	}

	ownerChanged := false
	var newOwner session.SessionID
	if in.Owner != nil {
		target, byNameErr := s.writableSession(w.tx, "owner", *in.Owner)
		if byNameErr != nil {
			return Item{}, byNameErr
		}
		newOwner = target.ID
		ownerChanged = newOwner != item.Owner
	}

	parentChanged := false
	newParentEnded := false
	var newParent ItemID
	if in.Parent != nil {
		switch item.Kind {
		case KindUnit:
			if *in.Parent == "" {
				parentChanged = item.Parent != 0
			} else {
				target, resolveErr := s.ResolveItem(ctx, w.tx, *in.Parent, "")
				if resolveErr != nil {
					return Item{}, appendErrorPrefix(resolveErr, "parent: ")
				}
				if target.Kind != KindTask || target.Project != item.Project {
					return Item{}, apperr.New(apperr.InvalidArgument,
						"item %d parent must be a task in the same project, got item %d (%s %q)",
						item.ID, target.ID, target.Kind.Label(), target.Title)
				}
				newParent = target.ID
				parentChanged = newParent != item.Parent
			}
		case KindWorkItem:
			target, resolveErr := s.ResolveItem(ctx, w.tx, *in.Parent, "")
			if resolveErr != nil {
				return Item{}, appendErrorPrefix(resolveErr, "parent: ")
			}
			if target.Kind != KindUnit || target.Project != item.Project {
				return Item{}, apperr.New(apperr.InvalidArgument,
					"item %d parent must be a unit in the same project, got item %d (%s %q)",
					item.ID, target.ID, target.Kind.Label(), target.Title)
			}
			newParent = target.ID
			parentChanged = newParent != item.Parent
			newParentEnded = target.Ended
		}
	}

	var depRows []dependencyRow
	if err := w.tx.Where("item_id = ?", item.ID).Find(&depRows).Error; err != nil {
		return Item{}, err
	}
	originalDeps := make(map[updateDepKey]string, len(depRows))
	for _, row := range depRows {
		originalDeps[updateDepKey{on: row.DependsOn, until: row.Until, blocks: row.Blocks}] = row.Reason
	}
	finalDeps := make(map[updateDepKey]string, len(originalDeps))
	for key, reason := range originalDeps {
		finalDeps[key] = reason
	}

	for i, entry := range in.RemoveDependencies {
		prefix := updateRemoveDependencyPrefix(i)
		if entry.On == "" {
			return Item{}, apperr.New(apperr.InvalidArgument, "%s is missing required field on", prefix)
		}
		target, err := s.ResolveItem(ctx, w.tx, entry.On, "")
		if err != nil {
			return Item{}, appendErrorPrefix(err, prefix+" on: ")
		}
		if entry.Until != nil {
			if !dependencyUntilAllowed(target.Kind, *entry.Until) {
				return Item{}, apperr.New(apperr.InvalidArgument,
					"%s until %q cannot be used for the waited %s; allowed values are %s",
					prefix, string(*entry.Until), target.Kind.Label(), dependencyUntilList(target.Kind))
			}
		}
		if entry.Blocks != nil {
			switch *entry.Blocks {
			case StepStart, StepBoard:
			default:
				return Item{}, apperr.New(apperr.InvalidArgument, "%s has an invalid blocks value, got %q", prefix, string(*entry.Blocks))
			}
		}
		for key := range finalDeps {
			if key.on != target.ID {
				continue
			}
			if entry.Until != nil && key.until != *entry.Until {
				continue
			}
			if entry.Blocks != nil && key.blocks != *entry.Blocks {
				continue
			}
			delete(finalDeps, key)
		}
	}

	for i, entry := range in.AddDependencies {
		prefix := updateAddDependencyPrefix(i)
		if strings.TrimSpace(entry.On) == "" {
			return Item{}, apperr.New(apperr.InvalidArgument, "%s is missing required field on", prefix)
		}
		target, err := s.ResolveItem(ctx, w.tx, entry.On, "")
		if err != nil {
			return Item{}, appendErrorPrefix(err, prefix+" on: ")
		}
		if err := checkDependency(item, target, dependencyInput(entry)); err != nil {
			return Item{}, appendErrorPrefix(err, prefix+": ")
		}
		finalDeps[updateDepKey{on: target.ID, until: Event(entry.Until), blocks: Step(entry.Blocks)}] = entry.Reason
	}

	dependenciesChanged := len(finalDeps) != len(originalDeps)
	if !dependenciesChanged {
		for key, reason := range finalDeps {
			if original, ok := originalDeps[key]; !ok || original != reason {
				dependenciesChanged = true
				break
			}
		}
	}

	introducedByChanged := false
	var newOrigin introducedByValue
	var beforeIntroducedBy, afterIntroducedBy *DefectOriginSnapshot
	if in.IntroducedBy != nil {
		value, err := parseIntroducedBy(item, in.IntroducedBy, s.updateIntroducedByResolver(ctx, w.tx))
		if err != nil {
			return Item{}, err
		}
		origins, err := loadDefectOrigins(w.tx, []ItemID{item.ID})
		if err != nil {
			return Item{}, err
		}
		current, hasCurrent := origins[item.ID]
		if hasCurrent {
			beforeIntroducedBy = defectOriginSnapshot(current)
		}
		if !hasCurrent || !introducedByMatches(value, current) {
			introducedByChanged = true
			newOrigin = value
			items := make([]ItemID, len(value.items))
			copy(items, value.items)
			afterIntroducedBy = &DefectOriginSnapshot{
				Items:   items,
				Unknown: value.unknown,
				At:      w.at.UTC(),
				By:      w.by,
			}
		}
	}

	fields := make([]string, 0, 6)
	if titleChanged {
		fields = append(fields, "title")
	}
	if issueChanged {
		fields = append(fields, "issue")
	}
	if parentChanged {
		fields = append(fields, "parent")
	}
	if ownerChanged {
		fields = append(fields, "owner")
	}
	if dependenciesChanged {
		fields = append(fields, "dependencies")
	}
	if introducedByChanged {
		fields = append(fields, "introduced_by")
	}
	if len(fields) == 0 {
		return item, nil
	}

	touchIDs := []ItemID{item.ID}
	if parentChanged && newParent != 0 {
		touchIDs = append(touchIDs, newParent)
	}
	if err := w.touch(touchIDs...); err != nil {
		return Item{}, err
	}

	values := make(map[string]any)
	if titleChanged {
		values["title"] = newTitle
	}
	if issueChanged {
		if newIssue == 0 {
			values["issue"] = nil
		} else {
			values["issue"] = newIssue
		}
	}
	if parentChanged {
		if newParent == 0 {
			values["parent"] = nil
		} else {
			values["parent"] = newParent
		}
	}
	if ownerChanged {
		values["owner"] = newOwner
	}
	if len(values) > 0 {
		if err := w.tx.Model(&itemRow{}).Where("id = ?", item.ID).Updates(values).Error; err != nil {
			return Item{}, err
		}
	}

	if parentChanged && item.Kind == KindWorkItem && newParentEnded {
		if err := w.endServiceWaits([]ItemID{item.ID}, nil); err != nil {
			return Item{}, err
		}
	}

	if introducedByChanged {
		if err := replaceIntroducedBy(w.tx, item.ID, newOrigin, w.at, w.by); err != nil {
			return Item{}, err
		}
	}

	if dependenciesChanged {
		var deletes, inserts, updates []updateDepRow
		for key := range originalDeps {
			if _, ok := finalDeps[key]; !ok {
				deletes = append(deletes, updateDepRow{key: key})
			}
		}
		for key, reason := range finalDeps {
			if original, ok := originalDeps[key]; !ok {
				inserts = append(inserts, updateDepRow{key: key, reason: reason})
			} else if original != reason {
				updates = append(updates, updateDepRow{key: key, reason: reason})
			}
		}
		sortUpdateDepRows(deletes)
		sortUpdateDepRows(inserts)
		sortUpdateDepRows(updates)
		for _, row := range deletes {
			if err := w.tx.Where("item_id = ? AND depends_on = ? AND until = ? AND blocks = ?",
				item.ID, row.key.on, row.key.until, row.key.blocks).Delete(&dependencyRow{}).Error; err != nil {
				return Item{}, err
			}
		}
		for _, row := range updates {
			if err := w.tx.Model(&dependencyRow{}).
				Where("item_id = ? AND depends_on = ? AND until = ? AND blocks = ?",
					item.ID, row.key.on, row.key.until, row.key.blocks).
				Update("reason", row.reason).Error; err != nil {
				return Item{}, err
			}
		}
		for _, row := range inserts {
			if err := w.tx.Create(&dependencyRow{
				ItemID:    item.ID,
				DependsOn: row.key.on,
				Until:     row.key.until,
				Blocks:    row.key.blocks,
				Reason:    row.reason,
			}).Error; err != nil {
				return Item{}, err
			}
		}
	}

	if parentChanged || dependenciesChanged {
		if err := s.checkCycle(w.tx, []ItemID{item.ID}, nil); err != nil {
			return Item{}, err
		}
	}

	before := collectItemUpdateBefore(item, originalDeps, beforeIntroducedBy)
	after := itemUpdateAfter(newTitle, newIssue, newParent, newOwner, finalDeps, afterIntroducedBy)
	data, err := encodeItemUpdatedChange(before, after, fields)
	if err != nil {
		return Item{}, err
	}
	if err := w.note(Change{
		Project: item.Project,
		Item:    item.ID,
		Kind:    ChangeItemUpdated,
		Data:    data,
	}); err != nil {
		return Item{}, err
	}
	return item, nil
}

func updateAddDependencyPrefix(index int) string {
	return fmt.Sprintf("item %d (add_dependencies[%d])", index+1, index)
}

func introducedByMatches(value introducedByValue, origin DefectOrigin) bool {
	if value.unknown != origin.Unknown || len(value.items) != len(origin.Items) {
		return false
	}
	for i := range value.items {
		if value.items[i] != origin.Items[i] {
			return false
		}
	}
	return true
}

func updateRemoveDependencyPrefix(index int) string {
	return fmt.Sprintf("item %d (remove_dependencies[%d])", index+1, index)
}

func sortUpdateDepRows(rows []updateDepRow) {
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i].key, rows[j].key
		if a.on != b.on {
			return a.on < b.on
		}
		if a.until != b.until {
			return a.until < b.until
		}
		return a.blocks < b.blocks
	})
}

// writableSession looks up the session that field names for the ledger to write
// and refuses a retired one with invalid-state.
func (s *service) writableSession(tx *gorm.DB, field, name string) (session.Session, error) {
	target, err := s.sessions.ByName(tx, name)
	if err != nil {
		return session.Session{}, err
	}
	if target.RetiredAt.IsZero() {
		return target, nil
	}
	return session.Session{}, s.retiredSessionErr(tx, field, target)
}

// recheckWritable refuses, in the write transaction, a session that writableSession accepted in an
// earlier read transaction and that has been retired since; a zero id passes.
func (s *service) recheckWritable(tx *gorm.DB, field string, id session.SessionID) error {
	if id == 0 {
		return nil
	}
	current, err := s.sessions.CurrentOf(tx, []session.SessionID{id})
	if err != nil {
		return err
	}
	if to, ok := current[id]; !ok || to == id {
		return nil
	}
	names, err := s.sessions.Names(tx, []session.SessionID{id})
	if err != nil {
		return err
	}
	if _, err := s.writableSession(tx, field, names[id]); err != nil {
		return err
	}
	return apperr.New(apperr.Internal, "%s: session %d no longer carries its own work but is not retired", field, id)
}

func (s *service) retiredSessionErr(tx *gorm.DB, field string, target session.Session) error {
	if target.HandedOverTo == 0 {
		return apperr.New(apperr.InvalidState,
			"%s: session %q has been retired without a hand-over and no session took over its work; write another session's name",
			field, target.Name)
	}
	current, err := s.sessions.CurrentOf(tx, []session.SessionID{target.ID})
	if err != nil {
		return err
	}
	successorID, ok := current[target.ID]
	if !ok {
		successorID = target.HandedOverTo
	}
	if successorID == 0 {
		return apperr.New(apperr.InvalidState,
			"%s: session %q has been retired and no session carries its work now, as the last session on its hand-over chain was retired without a hand-over; write another session's name",
			field, target.Name)
	}
	names, err := s.sessions.Names(tx, []session.SessionID{successorID})
	if err != nil {
		return err
	}
	successor := fmt.Sprintf("session %d", successorID)
	if successorName, ok := names[successorID]; ok {
		successor = fmt.Sprintf("the session now named %q", successorName)
	}
	return apperr.New(apperr.InvalidState,
		"%s: session %q has been retired and its work was handed over to %s; write that session's name instead",
		field, target.Name, successor)
}
