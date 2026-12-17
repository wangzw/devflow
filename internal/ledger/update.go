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
	"github.com/wangzw/devflow/internal/session"
)

//go:embed openapi/ledger_update.json
var ledgerUpdateDocument []byte

type ledgerUpdateInput struct {
	Item               string                         `json:"item" required:"true" description:"要修改的条目，写条目引用（如 12、#41、example/app#41）；#41 指会话的默认项目"`
	Title              *string                        `json:"title" description:"新标题"`
	Issue              *int                           `json:"issue" description:"新的 issue 编号，0 表示去掉"`
	Parent             *string                        `json:"parent" description:"新的上级，写条目引用（如 12、#41、example/app#41）；单元写空字符串表示去掉上级；#41 指会话的默认项目"`
	Owner              *string                        `json:"owner" description:"新的 owner，写会话名"`
	AddDependencies    []ledgerDependencyInput        `json:"add_dependencies" description:"加上的依赖"`
	RemoveDependencies []ledgerUpdateRemoveDependency `json:"remove_dependencies" description:"去掉的依赖"`
}

type ledgerUpdateRemoveDependency struct {
	On     string `json:"on" required:"true" description:"去掉哪个条目的依赖，写条目引用（如 12、#41、example/app#41）；#41 指会话的默认项目"`
	Until  *Event `json:"until" description:"只去掉等到这件事的依赖；被等的是任务时可写 completed，单元时可写 started、submitted、approved、boarded、landed、completed，工作项时可写 started、completed"`
	Blocks *Step  `json:"blocks" description:"只去掉限制这一步的依赖：start（开工）或 board（上车）；board 只用于单元"`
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
		"修改账上的条目",
		"修改条目的标题、issue、上级、owner 和依赖，不产生事件。",
		&speedhttp.RequestBody{
			MediaType:   "application/json",
			Description: "要修改的条目和修改内容。",
			Required:    true,
			Name:        "ledgerUpdateBody",
		},
		speedhttp.Failures(apperr.Responses(), speedhttp.Response{
			Status:      http.StatusOK,
			Description: "更新后的条目。",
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
		return Item{}, apperr.New(apperr.InvalidArgument, "缺少必填字段 item")
	}
	item, itemErr := s.ResolveItem(ctx, w.tx, in.Item, "")
	if itemErr != nil {
		return Item{}, appendErrorPrefix(itemErr, "item：")
	}
	if item.Kind == KindTask && in.Parent != nil {
		return Item{}, apperr.New(apperr.InvalidArgument, "条目 %d 是任务，不能有上级", item.ID)
	}
	if item.Kind == KindTask {
		if in.AddDependencies != nil {
			return Item{}, apperr.New(apperr.InvalidArgument,
				"add_dependencies：条目 %d（%s %q）是任务，不能写依赖，依赖要写在它的单元上",
				item.ID, item.Kind.Label(), item.Title)
		}
		if in.RemoveDependencies != nil {
			return Item{}, apperr.New(apperr.InvalidArgument,
				"remove_dependencies：条目 %d（%s %q）是任务，不能写依赖，依赖要写在它的单元上",
				item.ID, item.Kind.Label(), item.Title)
		}
	}
	if item.Kind == KindWorkItem {
		if in.Issue != nil {
			return Item{}, apperr.New(apperr.InvalidArgument, "条目 %d 是工作项，不能写 issue", item.ID)
		}
		if in.Owner != nil {
			return Item{}, apperr.New(apperr.InvalidArgument, "条目 %d 是工作项，不能写 owner", item.ID)
		}
		if in.Parent != nil && *in.Parent == "" {
			return Item{}, apperr.New(apperr.InvalidArgument, "条目 %d 是工作项，parent 写空字符串不能去掉上级", item.ID)
		}
	}

	titleChanged := false
	var newTitle string
	if in.Title != nil {
		if strings.TrimSpace(*in.Title) == "" {
			return Item{}, apperr.New(apperr.InvalidArgument, "title 不能为空")
		}
		newTitle = *in.Title
		titleChanged = newTitle != item.Title
	}

	issueChanged := false
	var newIssue int
	if in.Issue != nil {
		if *in.Issue < 0 {
			return Item{}, apperr.New(apperr.InvalidArgument, "issue 不能为负数")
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
					return Item{}, apperr.New(apperr.IssueTaken, "issue #%d 已经对应条目 %d（%s %q）", newIssue, existing[0].ID, existing[0].Kind.Label(), existing[0].Title)
				}
			}
			issueChanged = true
		}
	}

	ownerChanged := false
	var newOwner session.SessionID
	if in.Owner != nil {
		target, byNameErr := s.sessions.ByName(w.tx, *in.Owner)
		if byNameErr != nil {
			return Item{}, byNameErr
		}
		newOwner = target.ID
		ownerChanged = newOwner != item.Owner
	}

	parentChanged := false
	var newParent ItemID
	if in.Parent != nil {
		switch item.Kind {
		case KindUnit:
			if *in.Parent == "" {
				parentChanged = item.Parent != 0
			} else {
				target, resolveErr := s.ResolveItem(ctx, w.tx, *in.Parent, "")
				if resolveErr != nil {
					return Item{}, appendErrorPrefix(resolveErr, "parent：")
				}
				if target.Kind != KindTask || target.Project != item.Project {
					return Item{}, apperr.New(apperr.InvalidArgument,
						"条目 %d 的 parent 必须是同一项目的任务，写的是条目 %d（%s %q）",
						item.ID, target.ID, target.Kind.Label(), target.Title)
				}
				newParent = target.ID
				parentChanged = newParent != item.Parent
			}
		case KindWorkItem:
			target, resolveErr := s.ResolveItem(ctx, w.tx, *in.Parent, "")
			if resolveErr != nil {
				return Item{}, appendErrorPrefix(resolveErr, "parent：")
			}
			if target.Kind != KindUnit || target.Project != item.Project {
				return Item{}, apperr.New(apperr.InvalidArgument,
					"条目 %d 的 parent 必须是同一项目的单元，写的是条目 %d（%s %q）",
					item.ID, target.ID, target.Kind.Label(), target.Title)
			}
			newParent = target.ID
			parentChanged = newParent != item.Parent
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
			return Item{}, apperr.New(apperr.InvalidArgument, "%s缺少必填字段 on", prefix)
		}
		target, err := s.ResolveItem(ctx, w.tx, entry.On, "")
		if err != nil {
			return Item{}, appendErrorPrefix(err, prefix+"的 on：")
		}
		if entry.Until != nil {
			if !dependencyUntilAllowed(target.Kind, *entry.Until) {
				return Item{}, apperr.New(apperr.InvalidArgument,
					"%s的 until %q 不能用于被等的%s，允许的取值有 %s",
					prefix, string(*entry.Until), target.Kind.Label(), dependencyUntilList(target.Kind))
			}
		}
		if entry.Blocks != nil {
			switch *entry.Blocks {
			case StepStart, StepBoard:
			default:
				return Item{}, apperr.New(apperr.InvalidArgument, "%s的 blocks 取值不对，收到 %q", prefix, string(*entry.Blocks))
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
			return Item{}, apperr.New(apperr.InvalidArgument, "%s缺少必填字段 on", prefix)
		}
		target, err := s.ResolveItem(ctx, w.tx, entry.On, "")
		if err != nil {
			return Item{}, appendErrorPrefix(err, prefix+"的 on：")
		}
		if err := checkDependency(item, target, dependencyInput(entry)); err != nil {
			return Item{}, appendErrorPrefix(err, prefix+"：")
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

	fields := make([]string, 0, 5)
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

	data, err := json.Marshal(ItemUpdatedData{Fields: fields})
	if err != nil {
		return Item{}, fmt.Errorf("ledger: encoding item-updated change data: %w", err)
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
	return fmt.Sprintf("第 %d 项（add_dependencies[%d]）", index+1, index)
}

func updateRemoveDependencyPrefix(index int) string {
	return fmt.Sprintf("第 %d 项（remove_dependencies[%d]）", index+1, index)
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
