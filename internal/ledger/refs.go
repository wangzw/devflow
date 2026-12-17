package ledger

import (
	"context"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

const itemRefForms = "an item reference can be an item number (such as 12), #issue (such as #41) or project#issue (such as example/app#41)"

func (s *service) ResolveItem(ctx context.Context, tx *gorm.DB, ref, project string) (Item, error) {
	var explicit external.ProjectID
	projectName := project
	if project != "" {
		p, err := s.sessions.ProjectOf(ctx, tx, project)
		if err != nil {
			return Item{}, err
		}
		explicit = p.ID
		projectName = p.Name
	}

	var item Item
	switch {
	case strings.HasPrefix(ref, "#"):
		number, ok := parseItemRefNumber(ref[1:])
		if !ok {
			return Item{}, invalidItemRef(ref)
		}
		projectID := explicit
		if projectID == 0 {
			p, err := s.sessions.ProjectOf(ctx, tx, "")
			if err != nil {
				return Item{}, err
			}
			projectID = p.ID
		}
		resolved, err := s.ByIssue(tx, projectID, number)
		if err != nil {
			return Item{}, err
		}
		item = resolved
	case strings.Contains(ref, "#"):
		if strings.Count(ref, "#") != 1 {
			return Item{}, invalidItemRef(ref)
		}
		hash := strings.IndexByte(ref, '#')
		name, numberText := ref[:hash], ref[hash+1:]
		if name == "" || strings.TrimSpace(name) != name {
			return Item{}, invalidItemRef(ref)
		}
		number, ok := parseItemRefNumber(numberText)
		if !ok {
			return Item{}, invalidItemRef(ref)
		}
		p, err := s.external.Find(tx, name)
		if err != nil {
			return Item{}, err
		}
		resolved, err := s.ByIssue(tx, p.ID, number)
		if err != nil {
			return Item{}, err
		}
		item = resolved
	default:
		id, ok := parseItemRefID(ref)
		if !ok {
			return Item{}, invalidItemRef(ref)
		}
		items, err := s.loadItems(tx, id)
		if err != nil {
			return Item{}, err
		}
		if len(items) != 1 {
			return Item{}, apperr.New(apperr.NotFound, "item %d does not exist", id)
		}
		item = items[0]
	}

	if explicit != 0 && item.Project != explicit {
		return Item{}, apperr.New(apperr.InvalidArgument, "item %d does not belong to project %s", item.ID, projectName)
	}
	return item, nil
}

func parseItemRefID(text string) (ItemID, bool) {
	digits, ok := parseItemRefDigits(text)
	if !ok {
		return 0, false
	}
	value, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, false
	}
	return ItemID(value), true
}

func parseItemRefNumber(text string) (int, bool) {
	digits, ok := parseItemRefDigits(text)
	if !ok {
		return 0, false
	}
	value, err := strconv.Atoi(digits)
	if err != nil {
		return 0, false
	}
	return value, true
}

func parseItemRefDigits(text string) (string, bool) {
	if text == "" {
		return "", false
	}
	if len(text) > 1 && text[0] == '0' {
		return "", false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return "", false
		}
	}
	return text, true
}

func invalidItemRef(ref string) error {
	return apperr.New(apperr.InvalidArgument, "item reference %q is malformed; %s", ref, itemRefForms)
}
