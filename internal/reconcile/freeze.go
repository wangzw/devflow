package reconcile

import (
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

type freezeSet struct {
	kinds map[Kind]bool
	keys  map[candidateKey]bool
}

func newFreezeSet(frozen []candidateKey) freezeSet {
	set := freezeSet{
		kinds: make(map[Kind]bool),
		keys:  make(map[candidateKey]bool),
	}
	for _, key := range frozen {
		if key.Key == "" {
			set.kinds[key.Kind] = true
			continue
		}
		set.keys[key] = true
	}
	return set
}

func (f freezeSet) frozen(key candidateKey) bool {
	return f.kinds[key.Kind] || f.keys[key]
}

func latestRecovery(outages []external.Outage, sources []external.Source) time.Time {
	if len(sources) == 0 || len(outages) == 0 {
		return time.Time{}
	}
	wanted := make(map[external.Source]bool, len(sources))
	for _, source := range sources {
		wanted[source] = true
	}
	var latest time.Time
	for _, outage := range outages {
		if outage.To.IsZero() || !wanted[outage.Source] {
			continue
		}
		if outage.To.After(latest) {
			latest = outage.To
		}
	}
	return latest
}

func latestGapEnd(tx *gorm.DB) (time.Time, error) {
	var gaps []gapRow
	if err := tx.Model(&gapRow{}).Order(`"to" DESC, id DESC`).Limit(1).Find(&gaps).Error; err != nil {
		return time.Time{}, err
	}
	if len(gaps) == 0 {
		return time.Time{}, nil
	}
	return gaps[0].To, nil
}

func serviceFaults(id external.ProjectID, outages []external.Outage, rulesProblem string) []candidate {
	out := make([]candidate, 0, len(outages)+1)
	for _, outage := range outages {
		if !outage.To.IsZero() {
			continue
		}
		out = append(out, candidate{
			candidateKey: candidateKey{
				Kind: KindExternalUnreadable,
				Key:  string(outage.Source) + "/" + outage.From.UTC().Format(time.RFC3339Nano),
			},
			Project: id,
			Tell:    []rules.Role{rules.RoleOwner},
			Text:    outageFaultText(outage),
			Grace:   false,
		})
	}
	if rulesProblem != "" {
		out = append(out, candidate{
			candidateKey: candidateKey{Kind: KindRulesInvalid, Key: "file"},
			Project:      id,
			Tell:         []rules.Role{rules.RoleOwner},
			Text:         rulesProblem,
			Grace:        false,
		})
	}
	return out
}

func outageFaultText(outage external.Outage) string {
	label := string(outage.Source)
	switch outage.Source {
	case external.SourceGitHub:
		label = "GitHub"
	case external.SourceRemote:
		label = "remote repository"
	case external.SourceClone:
		label = "local clone"
	}
	at := clock.Local(outage.From).Format(time.RFC3339)
	if outage.Detail == "" {
		return fmt.Sprintf("cannot read %s since %s", label, at)
	}
	return fmt.Sprintf("cannot read %s since %s, %s", label, at, outage.Detail)
}
