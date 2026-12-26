package ledger

import (
	"fmt"
	"math"
	"sort"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

type ledgerItem struct {
	ID     int64   `json:"id"`
	Kind   Kind    `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue" nullable:"true"`
	Status string  `json:"status"`
}

type ledgerBlocked struct {
	Step  Step      `json:"step"`
	Since time.Time `json:"since"`
}

type ledgerWait struct {
	ID              int64       `json:"id" description:"Wait record ID"`
	Item            *ledgerItem `json:"item" nullable:"true" description:"Item the wait belongs to; null when not attached to an item"`
	Kind            string      `json:"kind" description:"Wait kind: answer, load, conflict or external"`
	WaitedSession   *string     `json:"waited_session" nullable:"true" description:"Session waited on, as its current name; null unless kind is answer"`
	WaitedItem      *ledgerItem `json:"waited_item" nullable:"true" description:"Item waited on; null unless kind is conflict"`
	Reason          string      `json:"reason" description:"Why the session is waiting"`
	StartedAt       time.Time   `json:"started_at" description:"Time the wait was recorded"`
	StartedBy       string      `json:"started_by" description:"Session name that recorded the wait"`
	StartOccurredAt *time.Time  `json:"start_occurred_at" nullable:"true" description:"When the wait started; null when none was recorded"`
	EndedAt         *time.Time  `json:"ended_at" nullable:"true" description:"Time the wait ended; null while open"`
	EndedBy         *string     `json:"ended_by" nullable:"true" description:"Session name that ended the wait; null while open or when the service ended it"`
	EndedHow        *string     `json:"ended_how" nullable:"true" description:"How the wait ended: self, other or service; null while open"`
	EndOccurredAt   *time.Time  `json:"end_occurred_at" nullable:"true" description:"When the wait ended; null while open or when none was recorded"`
	HostLoad1       *float64    `json:"host_load1" nullable:"true" description:"1-minute load average at registration, rounded to two decimals; null unless the wait is a load wait and sampling succeeded"`
	HostCPUs        *int        `json:"host_cpus" nullable:"true" description:"Number of online logical CPUs at registration; null unless the wait is a load wait and sampling succeeded"`
	HostMemRatio    *float64    `json:"host_mem_available_ratio" nullable:"true" description:"Available memory at registration as a fraction of total memory, from 0 to 1, rounded to three decimals; null unless the wait is a load wait and sampling succeeded"`
}

type ledgerListItem struct {
	ID       int64          `json:"id"`
	Kind     Kind           `json:"kind"`
	Title    string         `json:"title"`
	Issue    *string        `json:"issue" nullable:"true"`
	Status   string         `json:"status"`
	Parent   *int64         `json:"parent" nullable:"true"`
	Owner    *string        `json:"owner" nullable:"true"`
	Assignee *string        `json:"assignee" nullable:"true"`
	Branch   *string        `json:"branch" nullable:"true"`
	StatusAt time.Time      `json:"status_at"`
	Blocked  *ledgerBlocked `json:"blocked" nullable:"true"`
}

func (s *service) wireItems(tx *gorm.DB, items []Item) ([]ledgerItem, error) {
	out := make([]ledgerItem, 0, len(items))
	if len(items) == 0 {
		return out, nil
	}
	projects := make(map[external.ProjectID]string)
	for _, it := range items {
		issue, err := s.wireIssue(tx, projects, it)
		if err != nil {
			return nil, err
		}
		out = append(out, ledgerItem{
			ID:     int64(it.ID),
			Kind:   it.Kind,
			Title:  it.Title,
			Issue:  issue,
			Status: it.Status.Label(),
		})
	}
	return out, nil
}

func (s *service) wireWaits(tx *gorm.DB, waits []Wait) ([]ledgerWait, error) {
	out := make([]ledgerWait, 0, len(waits))
	if len(waits) == 0 {
		return out, nil
	}

	itemSet := make(map[ItemID]bool)
	sessionSet := make(map[session.SessionID]bool)
	for _, wait := range waits {
		if wait.Item != 0 {
			itemSet[wait.Item] = true
		}
		if wait.WaitedItem != 0 {
			itemSet[wait.WaitedItem] = true
		}
		for _, id := range []session.SessionID{wait.StartedBy, wait.WaitedSession, wait.EndedBy} {
			if id != 0 {
				sessionSet[id] = true
			}
		}
	}

	itemIDs := make([]ItemID, 0, len(itemSet))
	for id := range itemSet {
		itemIDs = append(itemIDs, id)
	}
	sort.Slice(itemIDs, func(i, j int) bool { return itemIDs[i] < itemIDs[j] })
	itemsByID := make(map[ItemID]ledgerItem, len(itemIDs))
	if len(itemIDs) > 0 {
		items, err := s.loadItemsStatus(tx, itemIDs)
		if err != nil {
			return nil, err
		}
		wired, err := s.wireItems(tx, items)
		if err != nil {
			return nil, err
		}
		for _, item := range wired {
			itemsByID[ItemID(item.ID)] = item
		}
	}

	names, err := s.showSessionNames(tx, sessionSet)
	if err != nil {
		return nil, err
	}
	for _, wait := range waits {
		startedBy, err := showRecorderName(names, wait.StartedBy)
		if err != nil {
			return nil, err
		}
		shown := ledgerWait{
			ID:        int64(wait.ID),
			Kind:      wait.Kind,
			Reason:    wait.Reason,
			StartedAt: clock.Local(wait.StartedAt),
			StartedBy: startedBy,
		}
		if wait.Item != 0 {
			item, ok := itemsByID[wait.Item]
			if !ok {
				return nil, fmt.Errorf("ledger: wait %d item %d is missing", wait.ID, wait.Item)
			}
			shown.Item = &item
		}
		if wait.WaitedSession != 0 {
			waitedSession, err := wireSessionName(names, wait.WaitedSession)
			if err != nil {
				return nil, err
			}
			shown.WaitedSession = waitedSession
		}
		if wait.WaitedItem != 0 {
			item, ok := itemsByID[wait.WaitedItem]
			if !ok {
				return nil, fmt.Errorf("ledger: wait %d waited item %d is missing", wait.ID, wait.WaitedItem)
			}
			shown.WaitedItem = &item
		}
		if !wait.StartOccurredAt.IsZero() {
			value := clock.Local(wait.StartOccurredAt)
			shown.StartOccurredAt = &value
		}
		if !wait.EndedAt.IsZero() {
			value := clock.Local(wait.EndedAt)
			shown.EndedAt = &value
		}
		if wait.EndedBy != 0 {
			endedBy, err := wireSessionName(names, wait.EndedBy)
			if err != nil {
				return nil, err
			}
			shown.EndedBy = endedBy
		}
		if wait.EndedHow != "" {
			value := wait.EndedHow
			shown.EndedHow = &value
		}
		if !wait.EndOccurredAt.IsZero() {
			value := clock.Local(wait.EndOccurredAt)
			shown.EndOccurredAt = &value
		}
		if wait.HostLoad != nil {
			load1 := math.Round(wait.HostLoad.Load1*100) / 100
			cpus := wait.HostLoad.CPUs
			ratio := math.Round(wait.HostLoad.MemAvailableRatio*1000) / 1000
			shown.HostLoad1 = &load1
			shown.HostCPUs = &cpus
			shown.HostMemRatio = &ratio
		}
		out = append(out, shown)
	}
	return out, nil
}

func (s *service) wireListItems(tx *gorm.DB, items []Item) ([]ledgerListItem, error) {
	out := make([]ledgerListItem, 0, len(items))
	if len(items) == 0 {
		return out, nil
	}
	ids := make([]ItemID, 0, len(items))
	seenID := make(map[ItemID]bool, len(items))
	for _, it := range items {
		if !seenID[it.ID] {
			seenID[it.ID] = true
			ids = append(ids, it.ID)
		}
	}
	b, err := s.loadBook(tx, ids...)
	if err != nil {
		return nil, err
	}
	return s.wireListItemsWithBook(tx, items, b)
}

func (s *service) wireListItemsWithBook(tx *gorm.DB, items []Item, b book) ([]ledgerListItem, error) {
	out := make([]ledgerListItem, 0, len(items))
	if len(items) == 0 {
		return out, nil
	}

	sessionSet := make(map[session.SessionID]bool)
	for _, it := range items {
		if it.Owner != 0 {
			sessionSet[it.Owner] = true
		}
		if it.Assignee != 0 {
			sessionSet[it.Assignee] = true
		}
	}

	names := make(map[session.SessionID]string)
	if len(sessionSet) > 0 {
		sessionIDs := make([]session.SessionID, 0, len(sessionSet))
		for id := range sessionSet {
			sessionIDs = append(sessionIDs, id)
		}
		sort.Slice(sessionIDs, func(i, j int) bool { return sessionIDs[i] < sessionIDs[j] })
		var err error
		names, err = s.sessions.Names(tx, sessionIDs)
		if err != nil {
			return nil, fmt.Errorf("ledger: resolving session names: %w", err)
		}
	}

	projects := make(map[external.ProjectID]string)
	for _, it := range items {
		issue, err := s.wireIssue(tx, projects, it)
		if err != nil {
			return nil, err
		}
		owner, err := wireSessionName(names, it.Owner)
		if err != nil {
			return nil, err
		}
		assignee, err := wireSessionName(names, it.Assignee)
		if err != nil {
			return nil, err
		}
		var parent *int64
		if it.Parent != 0 {
			p := int64(it.Parent)
			parent = &p
		}
		var branch *string
		if it.Branch != "" {
			value := it.Branch
			branch = &value
		}
		var blocked *ledgerBlocked
		if d := derive(b, it.ID); d.Blocked != nil {
			blocked = &ledgerBlocked{Step: d.Blocked.Step, Since: clock.Local(d.Blocked.Since)}
		}
		out = append(out, ledgerListItem{
			ID:       int64(it.ID),
			Kind:     it.Kind,
			Title:    it.Title,
			Issue:    issue,
			Status:   it.Status.Label(),
			Parent:   parent,
			Owner:    owner,
			Assignee: assignee,
			Branch:   branch,
			StatusAt: clock.Local(it.StatusAt),
			Blocked:  blocked,
		})
	}
	return out, nil
}

func (s *service) wireIssue(tx *gorm.DB, projects map[external.ProjectID]string, it Item) (*string, error) {
	if it.Issue == 0 {
		return nil, nil
	}
	name, err := s.projectName(tx, projects, it.Project)
	if err != nil {
		return nil, err
	}
	issue := fmt.Sprintf("%s#%d", name, it.Issue)
	return &issue, nil
}

func (s *service) projectName(tx *gorm.DB, projects map[external.ProjectID]string, id external.ProjectID) (string, error) {
	if name, ok := projects[id]; ok {
		return name, nil
	}
	project, err := s.external.Get(tx, id)
	if err != nil {
		return "", fmt.Errorf("ledger: loading project %d: %w", id, err)
	}
	if project.Name == "" {
		return "", fmt.Errorf("ledger: project %d has no name", id)
	}
	projects[id] = project.Name
	return project.Name, nil
}

func wireSessionName(names map[session.SessionID]string, id session.SessionID) (*string, error) {
	if id == 0 {
		return nil, nil
	}
	name, ok := names[id]
	if !ok {
		return nil, fmt.Errorf("ledger: session %d has no name", id)
	}
	return &name, nil
}

// recorderName returns the session name for a recorder ID, or "service" for zero.
func recorderName(names map[session.SessionID]string, id session.SessionID) string {
	if id == 0 {
		return "service"
	}
	return names[id]
}
