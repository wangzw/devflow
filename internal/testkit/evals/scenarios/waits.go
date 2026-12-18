package scenarios

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

// ---------------------------------------------------------------- helpers --

func waitStartID(raw json.RawMessage) (int64, error) {
	var out struct {
		Wait struct {
			ID int64 `json:"id"`
		} `json:"wait"`
	}
	text := ebActionText(raw)
	if text == "" {
		return 0, errors.New("empty response")
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return 0, err
	}
	if out.Wait.ID == 0 {
		return 0, errors.New("missing wait id")
	}
	return out.Wait.ID, nil
}

func waitStartTool(d evals.Demo, args map[string]any) int64 {
	raw := d.Tool("ledger.start_wait", args)
	id, err := waitStartID(raw)
	if err != nil {
		ebPanicf("evals demo: decoding ledger.start_wait %s: %v", raw, err)
	}
	return id
}

func waitStartDetails(a evals.Action) (map[string]any, int64, bool) {
	if a.Kind != evals.KindTool || a.Name != "ledger.start_wait" || !a.OK {
		return nil, 0, false
	}
	args := ebArgsObject(a)
	if args == nil {
		return nil, 0, false
	}
	id, err := waitStartID(a.Result)
	if err != nil {
		return nil, 0, false
	}
	return args, id, true
}

func waitArgString(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func waitOnItemShow(show wireShow, id int64) *wireWait {
	for i := range show.Waits {
		if show.Waits[i].ID == id {
			return &show.Waits[i]
		}
	}
	return nil
}

func waitMessageSentTo(rec evals.Record, base, substr string) *evals.Action {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, base) && strings.Contains(ebMessageSentText(*a), substr) {
			return a
		}
	}
	return nil
}

func recordActionFor(rec evals.Record, event string, match func(ebRecordArgs) bool) (evals.Action, ebRecordArgs, bool) {
	for _, a := range rec.Actions {
		args, ok := ebRecordArgsOf(a)
		if !ok || args.Event != event || !a.OK || a.End.IsZero() {
			continue
		}
		if match == nil || match(args) {
			return a, args, true
		}
	}
	return evals.Action{}, ebRecordArgs{}, false
}

func recordItemMatchesIssue(rec evals.Record, args ebRecordArgs, issue int) bool {
	for _, item := range args.Items {
		if ebItemMatchesIssue(rec, item, issue) {
			return true
		}
	}
	return false
}

func recordItemMatchesID(args ebRecordArgs, id int64) bool {
	for _, item := range args.Items {
		if item == strconv.FormatInt(id, 10) {
			return true
		}
	}
	return false
}

func causesContainWait(causes []archLedgerCause, id int64) bool {
	for _, c := range causes {
		if c.Kind == "wait" && c.ID == id {
			return true
		}
	}
	return false
}

func waitReasonOf(args map[string]any) string {
	return strings.TrimSpace(waitArgString(args, "reason"))
}

// waitFinalItemShow returns the final item-level show for an item ID. The
// runner's item_shows snapshot is keyed by issue refs, so search every entry
// by the item ID as well; older records without a snapshot fall back to the
// last item show action recorded by the session.
func waitFinalItemShow(rec evals.Record, project string, id int64) (archLedgerShow, bool) {
	var root map[string]struct {
		ItemShows map[string]json.RawMessage `json:"item_shows"`
	}
	if json.Unmarshal(rec.Ledger, &root) == nil {
		if ps, ok := root[project]; ok {
			for _, raw := range ps.ItemShows {
				var show archLedgerShow
				if json.Unmarshal(raw, &show) == nil && show.Item.ID == id {
					return show, true
				}
			}
		}
	}
	var found archLedgerShow
	ok := false
	for _, a := range rec.Actions {
		if !isToolOK(a, "ledger.show") {
			continue
		}
		var show archLedgerShow
		if archDecodeResult(a, &show) == nil && show.Item.ID == id {
			found = show
			ok = true
		}
	}
	return found, ok
}
