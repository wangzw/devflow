package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

type ledgerIntroducedByInput struct {
	Items   []string `json:"items" description:"Units that introduced the defect, written as item references (such as 12, #41 or example/app#41)"`
	Unknown string   `json:"unknown" description:"Reason the unit that introduced the defect is unknown; write either items or unknown"`
}

func (in *ledgerIntroducedByInput) UnmarshalJSON(data []byte) error {
	if err := rejectUnknownJSONFields(data, "items", "unknown"); err != nil {
		return err
	}
	type plain ledgerIntroducedByInput
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*in = ledgerIntroducedByInput(decoded)
	return nil
}

type introducedByShape struct {
	refs    []string
	unknown string
}

type introducedByValue struct {
	items   []ItemID
	unknown string
}

func introducedByItemLabel(item Item) string {
	if item.ID != 0 {
		return fmt.Sprintf("item %d (%s %q)", item.ID, item.Kind.Label(), item.Title)
	}
	return fmt.Sprintf("%s %q", item.Kind.Label(), item.Title)
}

func checkIntroducedByShape(owner Item, in *ledgerIntroducedByInput) (introducedByShape, error) {
	if owner.Kind != KindUnit {
		return introducedByShape{}, apperr.New(apperr.InvalidArgument,
			"introduced_by on %s: only units can write introduced_by", introducedByItemLabel(owner))
	}
	if in == nil {
		return introducedByShape{}, apperr.New(apperr.InvalidArgument,
			"introduced_by on %s must give either items or unknown", introducedByItemLabel(owner))
	}
	unknown := normalizedText(in.Unknown)
	if len(in.Items) > 0 && unknown != "" {
		return introducedByShape{}, apperr.New(apperr.InvalidArgument,
			"introduced_by on %s must give either items or unknown, not both", introducedByItemLabel(owner))
	}
	if len(in.Items) == 0 && unknown == "" {
		return introducedByShape{}, apperr.New(apperr.InvalidArgument,
			"introduced_by on %s must give either items or a non-empty unknown", introducedByItemLabel(owner))
	}
	return introducedByShape{refs: in.Items, unknown: unknown}, nil
}

func resolveIntroducedByItems(owner Item, refs []string, resolve func(string) (Item, error)) ([]ItemID, error) {
	if len(refs) > 0 && owner.ID == 0 {
		return nil, fmt.Errorf("ledger: resolving introduced_by references requires the owner item ID")
	}
	items := make([]ItemID, 0, len(refs))
	seen := make(map[ItemID]bool, len(refs))
	for i, ref := range refs {
		prefix := fmt.Sprintf("introduced_by.items[%d]: ", i)
		target, err := resolve(ref)
		if err != nil {
			return nil, appendErrorPrefix(err, prefix)
		}
		if target.Kind != KindUnit {
			return nil, apperr.New(apperr.InvalidArgument,
				"%sitem %d (%s %q) is not a unit; introduced_by items must be units",
				prefix, target.ID, target.Kind.Label(), target.Title)
		}
		if target.ID == 0 {
			return nil, fmt.Errorf("ledger: introduced_by item reference %q resolved without an item ID", ref)
		}
		if target.ID == owner.ID {
			return nil, apperr.New(apperr.InvalidArgument,
				"%sitem %d cannot name itself in introduced_by", prefix, owner.ID)
		}
		if !seen[target.ID] {
			seen[target.ID] = true
			items = append(items, target.ID)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i] < items[j] })
	return items, nil
}

func parseIntroducedBy(owner Item, in *ledgerIntroducedByInput, resolve func(string) (Item, error)) (introducedByValue, error) {
	shape, err := checkIntroducedByShape(owner, in)
	if err != nil {
		return introducedByValue{}, err
	}
	if shape.unknown != "" {
		return introducedByValue{items: []ItemID{}, unknown: shape.unknown}, nil
	}
	items, err := resolveIntroducedByItems(owner, shape.refs, resolve)
	if err != nil {
		return introducedByValue{}, err
	}
	return introducedByValue{items: items, unknown: ""}, nil
}

// createIntroducedByResolver resolves introduced_by references for a create
// batch. Same-batch references need the batch item IDs assigned before resolving.
func (s *service) createIntroducedByResolver(
	tx *gorm.DB,
	project external.Project,
	batchByIssue map[int]int,
	items []createItem,
) func(string) (Item, error) {
	return func(ref string) (Item, error) {
		target, err := s.resolveCreateRef(tx, ref, project, batchByIssue, items)
		if err != nil {
			return Item{}, err
		}
		return createTargetItem(target, items, project.ID), nil
	}
}

func (s *service) updateIntroducedByResolver(ctx context.Context, tx *gorm.DB) func(string) (Item, error) {
	return func(ref string) (Item, error) {
		return s.ResolveItem(ctx, tx, ref, "")
	}
}

func introducedByRowsValue(value introducedByValue) (string, []ItemID, error) {
	unknown := normalizedText(value.unknown)
	if len(value.items) > 0 && unknown != "" {
		return "", nil, fmt.Errorf("ledger: introduced_by cannot have both items and unknown")
	}
	if len(value.items) == 0 && unknown == "" {
		return "", nil, fmt.Errorf("ledger: introduced_by must have items or unknown")
	}
	return unknown, value.items, nil
}

func insertDefectOriginUnits(tx *gorm.DB, item ItemID, items []ItemID) error {
	if len(items) == 0 {
		return nil
	}
	rows := make([]defectOriginUnitRow, 0, len(items))
	for _, origin := range items {
		rows = append(rows, defectOriginUnitRow{ItemID: item, OriginItemID: origin})
	}
	if err := tx.Create(&rows).Error; err != nil {
		return fmt.Errorf("ledger: creating defect origin units: %w", err)
	}
	return nil
}

func insertIntroducedBy(tx *gorm.DB, item ItemID, value introducedByValue, at time.Time, by session.SessionID) error {
	unknown, items, err := introducedByRowsValue(value)
	if err != nil {
		return err
	}
	row := defectOriginRow{
		ItemID:  item,
		Unknown: unknown,
		At:      at.UTC(),
		By:      writeSessionPtr(by),
	}
	if err := tx.Create(&row).Error; err != nil {
		return fmt.Errorf("ledger: creating defect origin: %w", err)
	}
	return insertDefectOriginUnits(tx, item, items)
}

func replaceIntroducedBy(tx *gorm.DB, item ItemID, value introducedByValue, at time.Time, by session.SessionID) error {
	if _, _, err := introducedByRowsValue(value); err != nil {
		return err
	}
	if err := tx.Where("item_id = ?", item).Delete(&defectOriginUnitRow{}).Error; err != nil {
		return fmt.Errorf("ledger: deleting defect origin units: %w", err)
	}
	if err := tx.Where("item_id = ?", item).Delete(&defectOriginRow{}).Error; err != nil {
		return fmt.Errorf("ledger: deleting defect origin: %w", err)
	}
	return insertIntroducedBy(tx, item, value, at, by)
}

func loadDefectOrigins(tx *gorm.DB, ids []ItemID) (map[ItemID]DefectOrigin, error) {
	out := make(map[ItemID]DefectOrigin, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var originRows []defectOriginRow
	err := forEachIDChunk(ids, func(chunk []ItemID) error {
		var rows []defectOriginRow
		if err := tx.Where("item_id IN ?", loadInt64Items(chunk)).Order("item_id ASC").Find(&rows).Error; err != nil {
			return fmt.Errorf("ledger: loading defect origins: %w", err)
		}
		originRows = append(originRows, rows...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	var unitRows []defectOriginUnitRow
	err = forEachIDChunk(ids, func(chunk []ItemID) error {
		var rows []defectOriginUnitRow
		if loadErr := tx.Where("item_id IN ?", loadInt64Items(chunk)).
			Order("item_id ASC, origin_item_id ASC").Find(&rows).Error; loadErr != nil {
			return fmt.Errorf("ledger: loading defect origin units: %w", loadErr)
		}
		unitRows = append(unitRows, rows...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	units := make(map[ItemID][]ItemID, len(originRows))
	for _, row := range unitRows {
		units[row.ItemID] = append(units[row.ItemID], row.OriginItemID)
	}
	for _, row := range originRows {
		items := units[row.ItemID]
		if items == nil {
			items = []ItemID{}
		}
		out[row.ItemID] = DefectOrigin{
			Item:    row.ItemID,
			Items:   items,
			Unknown: row.Unknown,
			At:      row.At.UTC(),
			By:      loadSessionIDValue(row.By),
		}
	}
	return out, nil
}

func introducedByHistory(tx *gorm.DB, item ItemID) ([]json.RawMessage, error) {
	var rows []changeRow
	if err := tx.Select("seq, data").
		Where("item_id = ? AND kind = ?", item, ChangeItemUpdated).
		Order("seq ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("ledger: loading item-updated changes: %w", err)
	}
	out := make([]json.RawMessage, 0)
	for _, row := range rows {
		if row.Data == "" {
			continue
		}
		var data ItemUpdatedData
		if err := json.Unmarshal([]byte(row.Data), &data); err != nil {
			return nil, fmt.Errorf("ledger: decoding item-updated change %d: %w", row.Seq, err)
		}
		if !containsString(data.Fields, "introduced_by") {
			continue
		}
		raw, ok := data.Before["introduced_by"]
		if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			continue
		}
		out = append(out, append(json.RawMessage(nil), raw...))
	}
	return out, nil
}
