package ledger

import (
	"bytes"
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

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

type ledgerCreateInput struct {
	Project *string                 `json:"project" description:"项目全名；不写时是会话的默认项目"`
	Items   []ledgerCreateItemInput `json:"items" required:"true" description:"要登记的条目"`
}

type ledgerCreateItemInput struct {
	Kind      string                   `json:"kind" required:"true" description:"条目种类：task、unit 或 work-item"`
	Title     string                   `json:"title" required:"true" description:"标题"`
	Parent    *string                  `json:"parent" description:"上级条目，写条目引用（如 12、#41、example/app#41）；工作项必填；#41 指本次调用 project 所指的项目，没有 project 参数或没有写时指会话的默认项目"`
	Issue     *int                     `json:"issue" description:"issue 编号，整数；工作项不能写"`
	DependsOn *[]ledgerDependencyInput `json:"depends_on" description:"依赖；只有单元和工作项能写"`
}

type ledgerCreateOutput struct {
	Items []ledgerCreateItem `json:"items" description:"登记的条目，次序与输入相同"`
}

type ledgerCreateItem struct {
	ID        ItemID         `json:"id" description:"条目编号"`
	Kind      Kind           `json:"kind" description:"条目种类"`
	Title     string         `json:"title" description:"标题"`
	Issue     *string        `json:"issue" nullable:"true" description:"所属项目的 issue；没有时为 null"`
	Status    string         `json:"status" description:"状态的显示名"`
	Parent    *ItemID        `json:"parent" nullable:"true" description:"上级条目编号；没有时为 null"`
	Owner     *string        `json:"owner" nullable:"true" description:"owner 的会话名；没有时为 null"`
	Assignee  *string        `json:"assignee" nullable:"true" description:"assignee 的会话名；没有时为 null"`
	Branch    *string        `json:"branch" nullable:"true" description:"工作分支；没有时为 null"`
	StatusAt  time.Time      `json:"status_at" description:"当前状态的时刻"`
	Blocked   *ledgerBlocked `json:"blocked" nullable:"true" description:"正被哪一步的依赖挡住；没有时为 null"`
	Duplicate bool           `json:"duplicate" description:"为真表示返回的是原来的条目，没有新建，写的依赖也没有登记"`
}

func rejectUnknownJSONFields(data []byte, allowed ...string) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for name := range fields {
		known := false
		for _, candidate := range allowed {
			if name == candidate {
				known = true
				break
			}
		}
		if !known {
			return fmt.Errorf("unknown field %q", name)
		}
	}
	return nil
}

func (in *ledgerCreateItemInput) UnmarshalJSON(data []byte) error {
	if err := rejectUnknownJSONFields(data, "kind", "title", "parent", "issue", "depends_on"); err != nil {
		return err
	}
	type plain ledgerCreateItemInput
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*in = ledgerCreateItemInput(decoded)
	return nil
}

var createOperation = speedhttp.NewOperation[ledgerCreateInput, ledgerCreateOutput](
	"ledger.create",
	http.MethodPost,
	"/ledger/create",
	"登记一批条目和依赖",
	"一次登记任务、单元和工作项，连同它们之间的依赖。重复登记返回原来的条目，不新建，也不登记这次写的依赖。",
	&speedhttp.RequestBody{
		MediaType:   "application/json",
		Description: "要登记的条目和依赖。",
		Required:    true,
		Name:        "ledgerCreateBody",
	},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "登记的条目，次序与输入相同。",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

//go:embed openapi/ledger_create.json
var createDocument []byte

func createTool() tool {
	return tool{
		spec: speedhttp.Spec{
			Endpoint: apiEndpoint,
			Prefix:   "api",
			Version:  "v1",
			Document: createDocument,
		},
		operation: createOperation,
		handler: func(s *service) gin.HandlerFunc {
			return createOperation.Handle(apperr.Handler(func(ctx context.Context, in ledgerCreateInput) (ledgerCreateOutput, error) {
				return s.createItems(ctx, in)
			}))
		},
	}
}

type parentKeyKind int

const (
	parentNone parentKeyKind = iota
	parentExisting
	parentBatch
)

type parentKey struct {
	kind     parentKeyKind
	existing ItemID
	batch    int
}

type createRefTarget struct {
	batch    int
	existing Item
	kind     Kind
	project  external.ProjectID
}

type createItem struct {
	kind        Kind
	title       string
	parent      *string
	issue       *int
	issueValue  int
	deps        []dependencyInput
	depsPresent bool

	parentTarget createRefTarget
	hasParent    bool
	parentKey    parentKey

	duplicate    bool
	existingID   ItemID
	existingItem Item
	id           ItemID
	isNew        bool
}

type resolvedCreateDep struct {
	batch      int
	onExisting ItemID
	until      Event
	blocks     Step
	reason     string
}

type createDepKey struct {
	batch      int
	onExisting ItemID
	until      Event
	blocks     Step
}

func parseCreateKind(text string) (Kind, bool) {
	switch kind := Kind(text); kind {
	case KindTask, KindUnit, KindWorkItem:
		return kind, true
	default:
		return "", false
	}
}

func createItemPrefix(idx int) string {
	return fmt.Sprintf("第 %d 项（items[%d]）", idx+1, idx)
}

func createDependencyPrefix(itemIdx, depIdx int) string {
	return fmt.Sprintf("第 %d 项（items[%d]）的第 %d 条依赖（depends_on[%d]）",
		itemIdx+1, itemIdx, depIdx+1, depIdx)
}

func appendErrorPrefix(err error, prefix string) error {
	var coded *apperr.Error
	if errors.As(err, &coded) && coded != nil {
		return &apperr.Error{Code: coded.Code, Detail: prefix + coded.Detail, Cause: coded.Cause}
	}
	return err
}

func (s *service) createItems(ctx context.Context, in ledgerCreateInput) (ledgerCreateOutput, error) {
	at := s.clock.Now()
	var out ledgerCreateOutput
	err := s.write(ctx, at, func(w *writer) error {
		if err := w.require(ctx); err != nil {
			return err
		}
		result, err := s.createInTx(ctx, w, in)
		if err != nil {
			return err
		}
		out = result
		return nil
	})
	if err != nil {
		return ledgerCreateOutput{}, err
	}
	return out, nil
}

func (s *service) createInTx(ctx context.Context, w *writer, in ledgerCreateInput) (ledgerCreateOutput, error) {
	if len(in.Items) == 0 {
		return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument, "items 不能为空")
	}

	projectName := ""
	if in.Project != nil {
		projectName = *in.Project
	}
	project, projectErr := s.sessions.ProjectOf(ctx, w.tx, projectName)
	if projectErr != nil {
		return ledgerCreateOutput{}, projectErr
	}

	items := make([]createItem, len(in.Items))
	batchByIssue := make(map[int]int)
	for i, raw := range in.Items {
		it := createItem{
			parent: raw.Parent,
			issue:  raw.Issue,
		}
		kind, ok := parseCreateKind(raw.Kind)
		if !ok {
			if raw.Kind == "" {
				return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument, "%s缺少必填字段 kind", createItemPrefix(i))
			}
			return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument,
				"%skind 必须是 task、unit 或 work-item 之一，收到 %q", createItemPrefix(i), raw.Kind)
		}
		it.kind = kind
		if strings.TrimSpace(raw.Title) == "" {
			return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument, "%s的 title 不能为空", createItemPrefix(i))
		}
		it.title = raw.Title

		if raw.Issue != nil {
			if kind == KindWorkItem {
				return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument,
					"%s工作项不能写 issue", createItemPrefix(i))
			}
			if *raw.Issue <= 0 {
				return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument,
					"%sissue 必须大于零，收到 %d", createItemPrefix(i), *raw.Issue)
			}
			it.issueValue = *raw.Issue
			if prev, exists := batchByIssue[it.issueValue]; exists {
				return ledgerCreateOutput{}, apperr.New(apperr.IssueTaken,
					"issue #%d 已被同一批的第 %d 项（items[%d]，%s %q）使用，%s也写了它",
					it.issueValue, prev+1, prev, items[prev].kind.Label(), items[prev].title, createItemPrefix(i))
			}
			batchByIssue[it.issueValue] = i
		}

		if kind == KindTask && raw.Parent != nil {
			return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument,
				"%s是任务，不能写 parent", createItemPrefix(i))
		}
		if kind == KindWorkItem && raw.Parent == nil {
			return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument,
				"%s缺少必填字段 parent", createItemPrefix(i))
		}

		if raw.DependsOn != nil {
			it.depsPresent = true
			if kind == KindTask {
				issueText := ""
				if it.issue != nil {
					issueText = fmt.Sprintf("，issue #%d", it.issueValue)
				}
				return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument,
					"%s是任务（%q%s），不能写依赖（depends_on），依赖要写在它的单元上",
					createItemPrefix(i), it.title, issueText)
			}
			it.deps = make([]dependencyInput, len(*raw.DependsOn))
			for j, d := range *raw.DependsOn {
				it.deps[j] = dependencyInput(d)
			}
		}
		items[i] = it
	}

	for i := range items {
		it := &items[i]
		if it.parent == nil {
			continue
		}
		target, refErr := s.resolveCreateRef(w.tx, *it.parent, project, batchByIssue, items)
		if refErr != nil {
			return ledgerCreateOutput{}, appendErrorPrefix(refErr, createItemPrefix(i)+"的 parent：")
		}
		switch it.kind {
		case KindUnit:
			if target.kind != KindTask {
				return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument,
					"%s是单元，parent 必须是任务，写的是%s", createItemPrefix(i), target.kind.Label())
			}
		case KindWorkItem:
			if target.kind != KindUnit {
				return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument,
					"%s是工作项，parent 必须是单元，写的是%s", createItemPrefix(i), target.kind.Label())
			}
		}
		if target.project != project.ID {
			return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument,
				"%s的 parent 必须属于同一个项目", createItemPrefix(i))
		}
		it.parentTarget = target
		it.hasParent = true
	}

	for _, kind := range []Kind{KindTask, KindUnit, KindWorkItem} {
		for i := range items {
			it := &items[i]
			if it.kind != kind {
				continue
			}
			it.parentKey = createParentKey(it, items)
			if it.issue != nil {
				existing, found, findErr := s.findExistingByIssue(w.tx, project.ID, it.issueValue)
				if findErr != nil {
					return ledgerCreateOutput{}, findErr
				}
				if found {
					if createItemMatchesExisting(it, existing, it.parentKey, project.ID) && !existing.Ended {
						it.duplicate = true
						it.existingID = existing.ID
						it.existingItem = existing
					} else {
						return ledgerCreateOutput{}, apperr.New(apperr.IssueTaken,
							"issue #%d 已经对应条目 %d（%s %q）",
							it.issueValue, existing.ID, existing.Kind.Label(), existing.Title)
					}
				}
			} else {
				existing, found, err := s.findExistingNoIssue(w.tx, project.ID, it.kind, it.title, it.parentKey)
				if err != nil {
					return ledgerCreateOutput{}, err
				}
				if found {
					it.duplicate = true
					it.existingID = existing.ID
					it.existingItem = existing
				}
			}
		}
	}

	type batchLookupKey struct {
		kind   Kind
		title  string
		parent parentKey
	}
	seenBatch := make(map[batchLookupKey]int)
	for i := range items {
		it := &items[i]
		if it.issue != nil {
			continue
		}
		key := batchLookupKey{kind: it.kind, title: it.title, parent: it.parentKey}
		if prev, exists := seenBatch[key]; exists {
			return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument,
				"%s（%s %q）和第 %d 项（items[%d]）都是没有 issue 的条目，种类、标题和上级相同",
				createItemPrefix(i), it.kind.Label(), it.title, prev+1, prev)
		}
		seenBatch[key] = i
	}

	resolvedDeps := make([][]resolvedCreateDep, len(items))
	for i := range items {
		it := &items[i]
		if !it.depsPresent || len(it.deps) == 0 {
			continue
		}
		waiter := Item{Kind: it.kind, Title: it.title, Project: project.ID}
		if it.duplicate {
			waiter = it.existingItem
		}
		var built []resolvedCreateDep
		seenDeps := make(map[createDepKey]int)
		for j, d := range it.deps {
			if strings.TrimSpace(d.On) == "" {
				return ledgerCreateOutput{}, apperr.New(apperr.InvalidArgument,
					"%s缺少必填字段 on", createDependencyPrefix(i, j))
			}
			target, err := s.resolveCreateRef(w.tx, d.On, project, batchByIssue, items)
			if err != nil {
				return ledgerCreateOutput{}, appendErrorPrefix(err, createDependencyPrefix(i, j)+"的 on：")
			}
			onItem := createTargetItem(target, items, project.ID)
			if err := checkDependency(waiter, onItem, d); err != nil {
				return ledgerCreateOutput{}, appendErrorPrefix(err, createDependencyPrefix(i, j)+"：")
			}
			if it.duplicate {
				continue
			}
			dep := resolvedCreateDep{batch: -1, until: Event(d.Until), blocks: Step(d.Blocks), reason: d.Reason}
			key := createDepKey{batch: -1, until: dep.until, blocks: dep.blocks}
			if target.batch >= 0 {
				targetItem := &items[target.batch]
				if targetItem.duplicate {
					key.onExisting = targetItem.existingID
				} else {
					key.batch = target.batch
				}
			} else {
				key.onExisting = target.existing.ID
			}
			if idx, exists := seenDeps[key]; exists {
				built[idx].reason = d.Reason
			} else {
				seenDeps[key] = len(built)
				dep.batch = key.batch
				dep.onExisting = key.onExisting
				built = append(built, dep)
			}
		}
		if !it.duplicate {
			resolvedDeps[i] = built
		}
	}

	for i := range items {
		it := &items[i]
		if it.duplicate {
			it.id = it.existingID
			continue
		}
		row := itemRow{
			ProjectID: project.ID,
			Kind:      it.kind,
			Title:     it.title,
		}
		if it.issue != nil {
			issue := it.issueValue
			row.Issue = &issue
		}
		if it.kind != KindWorkItem && w.by != 0 {
			owner := w.by
			row.Owner = &owner
		}
		if it.hasParent && it.parentKey.kind == parentExisting {
			parent := it.parentKey.existing
			row.Parent = &parent
		}
		if err := w.tx.Create(&row).Error; err != nil {
			return ledgerCreateOutput{}, fmt.Errorf("ledger: creating item: %w", err)
		}
		it.id = row.ID
		it.isNew = true
	}

	for i := range items {
		it := &items[i]
		if !it.isNew || it.parentKey.kind != parentBatch {
			continue
		}
		parent := items[it.parentKey.batch].id
		if parent == 0 {
			return ledgerCreateOutput{}, fmt.Errorf("ledger: parent item %d has no ID", it.parentKey.batch)
		}
		if err := w.tx.Model(&itemRow{}).Where("id = ?", it.id).Update("parent", parent).Error; err != nil {
			return ledgerCreateOutput{}, fmt.Errorf("ledger: setting item parent: %w", err)
		}
	}

	var depRows []dependencyRow
	for i := range items {
		if !items[i].isNew {
			continue
		}
		for _, dep := range resolvedDeps[i] {
			onID := dep.onExisting
			if dep.batch >= 0 {
				onID = items[dep.batch].id
			}
			depRows = append(depRows, dependencyRow{
				ItemID:    items[i].id,
				DependsOn: onID,
				Until:     dep.until,
				Blocks:    dep.blocks,
				Reason:    dep.reason,
			})
		}
	}
	if len(depRows) > 0 {
		if err := w.tx.Create(&depRows).Error; err != nil {
			return ledgerCreateOutput{}, fmt.Errorf("ledger: creating dependencies: %w", err)
		}
	}

	var newIDs []ItemID
	for i := range items {
		if items[i].isNew {
			newIDs = append(newIDs, items[i].id)
		}
	}
	for _, id := range newIDs {
		if _, err := w.addEvent(newEvent{Item: id, Event: EventCreated}); err != nil {
			return ledgerCreateOutput{}, err
		}
	}
	created := make(map[ItemID]int)
	for i := range items {
		if items[i].isNew {
			created[items[i].id] = i
		}
	}
	if err := s.checkCycle(w.tx, newIDs, created); err != nil {
		return ledgerCreateOutput{}, err
	}

	ids := make([]ItemID, len(items))
	for i := range items {
		ids[i] = items[i].id
	}
	loaded, err := s.loadItems(w.tx, ids...)
	if err != nil {
		return ledgerCreateOutput{}, err
	}
	wired, err := s.wireListItems(w.tx, loaded)
	if err != nil {
		return ledgerCreateOutput{}, err
	}
	result := ledgerCreateOutput{Items: make([]ledgerCreateItem, 0, len(wired))}
	for i, item := range wired {
		result.Items = append(result.Items, ledgerCreateItem{
			ID:        item.ID,
			Kind:      item.Kind,
			Title:     item.Title,
			Issue:     item.Issue,
			Status:    item.Status,
			Parent:    item.Parent,
			Owner:     item.Owner,
			Assignee:  item.Assignee,
			Branch:    item.Branch,
			StatusAt:  item.StatusAt,
			Blocked:   item.Blocked,
			Duplicate: items[i].duplicate,
		})
	}
	return result, nil
}

func createParentKey(it *createItem, items []createItem) parentKey {
	if !it.hasParent {
		return parentKey{kind: parentNone}
	}
	target := it.parentTarget
	if target.batch < 0 {
		return parentKey{kind: parentExisting, existing: target.existing.ID}
	}
	parent := items[target.batch]
	if parent.duplicate {
		return parentKey{kind: parentExisting, existing: parent.existingID}
	}
	return parentKey{kind: parentBatch, batch: target.batch}
}

func createItemMatchesExisting(it *createItem, existing Item, key parentKey, projectID external.ProjectID) bool {
	if existing.Kind != it.kind || existing.Title != it.title || existing.Project != projectID {
		return false
	}
	switch key.kind {
	case parentNone:
		return existing.Parent == 0
	case parentExisting:
		return existing.Parent == key.existing
	default:
		return false
	}
}

func createTargetItem(target createRefTarget, items []createItem, projectID external.ProjectID) Item {
	if target.batch < 0 {
		return target.existing
	}
	item := items[target.batch]
	if item.duplicate {
		return item.existingItem
	}
	return Item{ID: item.id, Kind: item.kind, Title: item.title, Project: projectID}
}

func (s *service) resolveCreateRef(
	tx *gorm.DB,
	ref string,
	project external.Project,
	batchByIssue map[int]int,
	items []createItem,
) (createRefTarget, error) {
	batchTarget := func(idx int) createRefTarget {
		return createRefTarget{
			batch:   idx,
			kind:    items[idx].kind,
			project: project.ID,
		}
	}
	existingTarget := func(item Item) createRefTarget {
		return createRefTarget{
			batch:    -1,
			existing: item,
			kind:     item.Kind,
			project:  item.Project,
		}
	}

	switch {
	case strings.HasPrefix(ref, "#"):
		number, ok := parseItemRefNumber(ref[1:])
		if !ok {
			return createRefTarget{}, invalidItemRef(ref)
		}
		if idx, found := batchByIssue[number]; found {
			return batchTarget(idx), nil
		}
		item, err := s.ByIssue(tx, project.ID, number)
		if err != nil {
			return createRefTarget{}, err
		}
		return existingTarget(item), nil
	case strings.Contains(ref, "#"):
		if strings.Count(ref, "#") != 1 {
			return createRefTarget{}, invalidItemRef(ref)
		}
		hash := strings.IndexByte(ref, '#')
		name, numberText := ref[:hash], ref[hash+1:]
		if name == "" || strings.TrimSpace(name) != name {
			return createRefTarget{}, invalidItemRef(ref)
		}
		number, ok := parseItemRefNumber(numberText)
		if !ok {
			return createRefTarget{}, invalidItemRef(ref)
		}
		if strings.EqualFold(name, project.Name) {
			if idx, found := batchByIssue[number]; found {
				return batchTarget(idx), nil
			}
			item, err := s.ByIssue(tx, project.ID, number)
			if err != nil {
				return createRefTarget{}, err
			}
			return existingTarget(item), nil
		}
		p, err := s.external.Find(tx, name)
		if err != nil {
			return createRefTarget{}, err
		}
		if p.ID == project.ID {
			if idx, found := batchByIssue[number]; found {
				return batchTarget(idx), nil
			}
		}
		item, err := s.ByIssue(tx, p.ID, number)
		if err != nil {
			return createRefTarget{}, err
		}
		return existingTarget(item), nil
	default:
		id, ok := parseItemRefID(ref)
		if !ok {
			return createRefTarget{}, invalidItemRef(ref)
		}
		loaded, err := s.loadItems(tx, id)
		if err != nil {
			return createRefTarget{}, err
		}
		return existingTarget(loaded[0]), nil
	}
}

func (s *service) findExistingByIssue(tx *gorm.DB, project external.ProjectID, issue int) (Item, bool, error) {
	var rows []itemRow
	err := tx.Where("project_id = ? AND issue = ?", project, issue).Limit(1).Find(&rows).Error
	if err != nil {
		return Item{}, false, fmt.Errorf("ledger: finding item by issue: %w", err)
	}
	if len(rows) == 0 {
		return Item{}, false, nil
	}
	loaded, err := s.loadItems(tx, rows[0].ID)
	if err != nil {
		return Item{}, false, err
	}
	return loaded[0], true, nil
}

func (s *service) findExistingNoIssue(
	tx *gorm.DB,
	project external.ProjectID,
	kind Kind,
	title string,
	parent parentKey,
) (Item, bool, error) {
	if parent.kind == parentBatch {
		return Item{}, false, nil
	}
	query := tx.Where("project_id = ? AND kind = ? AND title = ?", project, kind, title)
	switch parent.kind {
	case parentNone:
		query = query.Where("parent IS NULL")
	case parentExisting:
		query = query.Where("parent = ?", parent.existing)
	}
	var rows []itemRow
	if err := query.Order("id ASC").Find(&rows).Error; err != nil {
		return Item{}, false, fmt.Errorf("ledger: finding duplicate item: %w", err)
	}
	if len(rows) == 0 {
		return Item{}, false, nil
	}
	ids := make([]ItemID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	loaded, err := s.loadItems(tx, ids...)
	if err != nil {
		return Item{}, false, err
	}
	for _, item := range loaded {
		if !item.Ended && item.Issue == 0 {
			return item, true, nil
		}
	}
	for _, item := range loaded {
		if !item.Ended {
			return item, true, nil
		}
	}
	return Item{}, false, nil
}
