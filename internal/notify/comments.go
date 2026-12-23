package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
)

const ledgerChangesPage = 500

type issueBinding struct {
	Project external.ProjectID
	Issue   int
	Kind    string
}

// issueBindingOf reports the issue brought onto an item by c, and whether the
// change created the item with that issue or added the issue later.
func issueBindingOf(c ledger.Change) (issueBinding, bool, error) {
	switch c.Kind {
	case ledger.ChangeEvent:
		data, err := decodeLedgerData[ledger.EventData](c.Data)
		if err != nil {
			return issueBinding{}, false, fmt.Errorf("notify: decode event change data: %w", err)
		}
		if data.Event != ledger.EventCreated || data.Item == nil || data.Item.Issue == nil || *data.Item.Issue <= 0 {
			return issueBinding{}, false, nil
		}
		return issueBinding{Project: c.Project, Issue: *data.Item.Issue, Kind: string(ledger.EventCreated)}, true, nil
	case ledger.ChangeItemUpdated:
		data, err := decodeLedgerData[ledger.ItemUpdatedData](c.Data)
		if err != nil {
			return issueBinding{}, false, fmt.Errorf("notify: decode item-updated change data: %w", err)
		}
		if !slices.Contains(data.Fields, "issue") {
			return issueBinding{}, false, nil
		}
		raw, ok := data.After["issue"]
		if !ok {
			return issueBinding{}, false, nil
		}
		var issue int
		if err := json.Unmarshal(raw, &issue); err != nil {
			return issueBinding{}, false, fmt.Errorf("notify: decode item-updated issue: %w", err)
		}
		if issue <= 0 {
			return issueBinding{}, false, nil
		}
		return issueBinding{Project: c.Project, Issue: issue, Kind: ledger.ChangeItemUpdated}, true, nil
	default:
		return issueBinding{}, false, nil
	}
}

// issueRegistration decides whether issue is registered in processing order:
// the ledger's current item must carry the issue and no unprocessed or shelved
// ledger change may still bind the issue.
func issueRegistration(tx *gorm.DB, svc ledger.Service, project external.ProjectID, issue int) (ledger.Item, bool, error) {
	positions, err := readPositions(tx)
	if err != nil {
		return ledger.Item{}, false, err
	}
	after := positions[streamLedger]
	for {
		changes, err := svc.Changes(tx, after, ledgerChangesPage)
		if err != nil {
			return ledger.Item{}, false, fmt.Errorf("notify: read ledger changes after %d: %w", after, err)
		}
		if len(changes) == 0 {
			break
		}
		for _, c := range changes {
			bound, err := changeBindsIssue(c, project, issue)
			if err != nil {
				return ledger.Item{}, false, err
			}
			if bound {
				return ledger.Item{}, false, nil
			}
		}
		next := changes[len(changes)-1].Seq
		if next <= after {
			return ledger.Item{}, false, fmt.Errorf("notify: ledger changes did not advance past %d", after)
		}
		after = next
	}

	shelved, err := readShelved(tx)
	if err != nil {
		return ledger.Item{}, false, err
	}
	for _, row := range shelved {
		if row.Source != streamLedger {
			continue
		}
		changes, err := svc.Changes(tx, row.Seq-1, 1)
		if err != nil {
			return ledger.Item{}, false, fmt.Errorf("notify: resolve shelved ledger change %d: %w", row.Seq, err)
		}
		if len(changes) == 0 || changes[0].Seq != row.Seq {
			return ledger.Item{}, false, fmt.Errorf("notify: shelved ledger change %d not found", row.Seq)
		}
		bound, err := changeBindsIssue(changes[0], project, issue)
		if err != nil {
			return ledger.Item{}, false, err
		}
		if bound {
			return ledger.Item{}, false, nil
		}
	}

	item, err := svc.ByIssue(tx, project, issue)
	if err != nil {
		if code, ok := apperr.CodeOf(err); ok && code == apperr.NotRecorded {
			return ledger.Item{}, false, nil
		}
		return ledger.Item{}, false, err
	}
	return item, true, nil
}

func changeBindsIssue(c ledger.Change, project external.ProjectID, issue int) (bool, error) {
	if c.Project != project {
		return false, nil
	}
	binding, ok, err := issueBindingOf(c)
	if err != nil || !ok {
		return false, err
	}
	return binding.Issue == issue, nil
}

func decodeLedgerData[T any](raw json.RawMessage) (T, error) {
	var out T
	var value *T
	if err := json.Unmarshal(raw, &value); err != nil {
		return out, err
	}
	if value == nil {
		return out, errors.New("null data")
	}
	return *value, nil
}
