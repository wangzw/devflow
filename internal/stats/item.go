package stats

import (
	"fmt"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

// newItemView builds the display form of an item, resolving its issue number
// through projectNames.
func newItemView(it ledger.Item, projectNames map[external.ProjectID]string) ItemView {
	var issue *string
	if it.Issue != 0 {
		formatted := fmt.Sprintf("%s#%d", projectNames[it.Project], it.Issue)
		issue = &formatted
	}
	return ItemView{
		ID:     it.ID,
		Kind:   it.Kind,
		Title:  it.Title,
		Issue:  issue,
		Status: it.Status.Label(),
	}
}
