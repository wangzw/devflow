package reconcile

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

type shelvedFacts struct {
	count   int
	sources []string
	first   time.Time
	latest  notify.ShelvedChange
}

func summarizeShelved(changes []notify.ShelvedChange) shelvedFacts {
	facts := shelvedFacts{
		count:   len(changes),
		sources: make([]string, 0, len(changes)),
	}
	for i, change := range changes {
		facts.sources = append(facts.sources, change.Source)
		if i == 0 || change.FirstFailedAt.Before(facts.first) {
			facts.first = change.FirstFailedAt
		}
		if i == 0 || laterShelvedFailure(change, facts.latest) {
			facts.latest = change
		}
	}
	slices.Sort(facts.sources)
	facts.sources = slices.Compact(facts.sources)
	return facts
}

func laterShelvedFailure(c, latest notify.ShelvedChange) bool {
	if !c.LastFailedAt.Equal(latest.LastFailedAt) {
		return c.LastFailedAt.After(latest.LastFailedAt)
	}
	if c.Source != latest.Source {
		return c.Source > latest.Source
	}
	return c.Seq > latest.Seq
}

func shelvedCandidate(project external.Project, changes []notify.ShelvedChange) (candidate, bool) {
	mine := make([]notify.ShelvedChange, 0, len(changes))
	for _, change := range changes {
		if change.Project == project.ID && change.Project != 0 {
			mine = append(mine, change)
		}
	}
	if len(mine) == 0 {
		return candidate{}, false
	}
	facts := summarizeShelved(mine)
	return candidate{
		candidateKey: candidateKey{Kind: KindNotificationShelved, Key: "project"},
		Project:      project.ID,
		Tell:         []rules.Role{rules.RoleOwner},
		Basis:        shelvedBasis(project.ID, facts),
		Text:         shelvedText(project.Name, facts),
	}, true
}

func shelvedBasis(project external.ProjectID, facts shelvedFacts) string {
	return fmt.Sprintf("project=%d;count=%d;sources=%s;first=%s;last=%s;error=%s",
		project,
		facts.count,
		strings.Join(facts.sources, ","),
		facts.first.UTC().Format(time.RFC3339Nano),
		facts.latest.LastFailedAt.UTC().Format(time.RFC3339Nano),
		facts.latest.LastError,
	)
}

func shelvedText(projectName string, facts shelvedFacts) string {
	return fmt.Sprintf("%s: %d shelved notification changes from %s; first failed at %s; latest error: %s",
		projectName,
		facts.count,
		strings.Join(facts.sources, ", "),
		clock.Local(facts.first).Format(time.RFC3339),
		facts.latest.LastError,
	)
}
