package reconcile

import (
	"sort"
	"time"
)

func judgeBasisTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func sortJudgement(j *judgement) {
	sort.Slice(j.Found, func(i, k int) bool {
		if j.Found[i].Kind != j.Found[k].Kind {
			return j.Found[i].Kind < j.Found[k].Kind
		}
		return j.Found[i].Key < j.Found[k].Key
	})
	sort.Slice(j.Frozen, func(i, k int) bool {
		if j.Frozen[i].Kind != j.Frozen[k].Kind {
			return j.Frozen[i].Kind < j.Frozen[k].Kind
		}
		return j.Frozen[i].Key < j.Frozen[k].Key
	})
	if len(j.Frozen) < 2 {
		return
	}
	out := j.Frozen[:1]
	for _, k := range j.Frozen[1:] {
		if k != out[len(out)-1] {
			out = append(out, k)
		}
	}
	j.Frozen = out
}
