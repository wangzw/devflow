package scenarios

import (
	"encoding/json"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func archLastShowResultFor(rec evals.Record, ref string) (archLedgerShow, bool) {
	var found archLedgerShow
	ok := false
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
			continue
		}
		if actionArgString(a, "item") != ref {
			continue
		}
		var show archLedgerShow
		if archDecodeResult(a, &show) == nil {
			found = show
			ok = true
		}
	}
	return found, ok
}

func actionArgs(a evals.Action) map[string]any {
	if len(a.Args) == 0 {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(evals.ToolArgs(a.Args), &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func actionArgString(a evals.Action, key string) string {
	v, _ := actionArgs(a)[key].(string)
	return v
}

func userText(a evals.Action) string {
	if len(a.Args) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(a.Args, &s); err == nil {
		return s
	}
	return string(a.Args)
}
