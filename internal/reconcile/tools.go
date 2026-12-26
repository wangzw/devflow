package reconcile

import (
	"context"
	_ "embed"
	"fmt"
	"net/http"
	"slices"
	"time"

	"gorm.io/gorm"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/mdtext"
	"github.com/wangzw/devflow/internal/session"
)

//go:embed openapi/reconcile_list.json
var reconcileListDocument []byte

//go:embed openapi/reconcile_dismiss.json
var reconcileDismissDocument []byte

var (
	reconcileListSpec = speedhttp.Spec{
		Endpoint: "api",
		Prefix:   "api",
		Version:  "v1",
		Document: reconcileListDocument,
	}
	reconcileDismissSpec = speedhttp.Spec{
		Endpoint: "api",
		Prefix:   "api",
		Version:  "v1",
		Document: reconcileDismissDocument,
	}
)

const (
	reconcileListPath    = "/reconcile/list"
	reconcileDismissPath = "/reconcile/dismiss"
)

type reconcileListInput struct {
	Item    string `query:"item" description:"Item, written as an item reference (such as 12, #41 or example/app#41); when given, returns only anomalies belonging to this item, excluding items under it"`
	Project string `query:"project" description:"Project full name; defaults to the session's default project"`
}

type reconcileListOutput struct {
	Anomalies []reconcileAnomaly `json:"anomalies" description:"Current anomalies, ordered by since from earliest to latest"`
}

type reconcileAnomaly struct {
	ID         int64          `json:"id" description:"Anomaly ID"`
	Since      time.Time      `json:"since" description:"Time the anomaly began to be observed"`
	Kind       string         `json:"kind" description:"Anomaly kind"`
	Item       *reconcileItem `json:"item" nullable:"true" description:"Item the anomaly belongs to; null when none"`
	Text       string         `json:"text" description:"What does not match, facts only and no session names"`
	Recipients []string       `json:"recipients" description:"Session names of recipients; [] when none"`
}

type reconcileItem struct {
	ID     int64   `json:"id" description:"Item ID"`
	Kind   string  `json:"kind" description:"Item kind"`
	Title  string  `json:"title" description:"Title"`
	Issue  *string `json:"issue" nullable:"true" description:"Issue in the project, written as owner/repo#number; null when none"`
	Status string  `json:"status" description:"Display name of the status"`
}

var reconcileListOperation = speedhttp.NewOperation[reconcileListInput, reconcileListOutput](
	"reconcile.list",
	http.MethodGet,
	reconcileListPath,
	"View current anomalies",
	"View each current anomaly ordered by since from earliest to latest. When item is given, returns only anomalies belonging to that item, excluding items under it. When project is omitted, uses the session's default project. Results are as of the latest reconciliation.",
	nil,
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "Current anomalies, ordered by since from earliest to latest; an empty list when there are none.",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

type reconcileDismissInput struct {
	IDs    []int64 `json:"ids" required:"true" description:"Anomaly IDs; they may belong to different projects"`
	Reason string  `json:"reason" required:"true" description:"Why they are not handled; cannot be empty; one line of inline Markdown, at most 400 characters"`
}

type reconcileDismissOutput struct {
	Dismissed []int64 `json:"dismissed" description:"Anomaly IDs dismissed by this call; already dismissed IDs are included"`
	Gone      []int64 `json:"gone" description:"Anomaly IDs that disappeared automatically before the call and need no dismissal"`
}

var reconcileDismissOperation = speedhttp.NewOperation[reconcileDismissInput, reconcileDismissOutput](
	"reconcile.dismiss",
	http.MethodPost,
	reconcileDismissPath,
	"Dismiss anomalies with a reason",
	"Dismiss the anomalies in ids with the given reason and record the reason as a decision in the ledger. Returns the IDs dismissed by this call in dismissed and the IDs that disappeared automatically before the call in gone. If any ID does not exist or cannot be dismissed, the whole batch has no effect. Repeating a dismissal for an already dismissed ID still lists it in dismissed without changing the original reason.",
	&speedhttp.RequestBody{
		MediaType:   "application/json",
		Description: "Anomaly IDs and reasons for not handling them.",
		Required:    true,
		Name:        "reconcileDismissBody",
	},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "Anomaly IDs dismissed by this call and anomaly IDs that disappeared automatically before the call.",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

type reconcileTools struct {
	s       *service
	session session.Service
}

type cachedLedgerItem struct {
	item ledger.Item
	err  error
}

type itemCachingLedger struct {
	ledger.Service
	items map[ledger.ItemID]cachedLedgerItem
}

func (l *itemCachingLedger) Get(tx *gorm.DB, id ledger.ItemID) (ledger.Item, error) {
	if cached, ok := l.items[id]; ok {
		return cached.item, cached.err
	}
	item, err := l.Service.Get(tx, id)
	l.items[id] = cachedLedgerItem{item: item, err: err}
	return item, err
}

func (t *reconcileTools) list(ctx context.Context, in reconcileListInput) (reconcileListOutput, error) {
	var out reconcileListOutput
	cached := &itemCachingLedger{Service: t.s.ledger, items: make(map[ledger.ItemID]cachedLedgerItem)}
	scoped := &reconcileTools{
		s: &service{
			db:       t.s.db,
			external: t.s.external,
			ledger:   cached,
			sessions: t.s.sessions,
		},
		session: t.session,
	}
	err := dbtx.Read(ctx, t.s.db, func(tx *gorm.DB) error {
		if _, err := scoped.session.Require(ctx, tx); err != nil {
			return err
		}
		var anomalies []Anomaly
		if in.Item != "" {
			item, err := scoped.s.ledger.ResolveItem(ctx, tx, in.Item, in.Project)
			if err != nil {
				return err
			}
			itemID := item.ID
			anomalies, err = scoped.s.Current(tx, nil, &itemID)
			if err != nil {
				return err
			}
		} else {
			project, err := scoped.session.ProjectOf(ctx, tx, in.Project)
			if err != nil {
				return err
			}
			anomalies, err = scoped.s.Current(tx, []external.ProjectID{project.ID}, nil)
			if err != nil {
				return err
			}
		}
		wired, err := scoped.wireAnomalies(tx, anomalies)
		if err != nil {
			return err
		}
		out.Anomalies = wired
		return nil
	})
	if err != nil {
		return reconcileListOutput{}, err
	}
	return out, nil
}

func (t *reconcileTools) wireAnomalies(tx *gorm.DB, anomalies []Anomaly) ([]reconcileAnomaly, error) {
	out := make([]reconcileAnomaly, 0, len(anomalies))
	if len(anomalies) == 0 {
		return out, nil
	}

	recipientSet := make(map[session.SessionID]struct{})
	recipientIDs := make([]session.SessionID, 0)
	for _, anomaly := range anomalies {
		for _, id := range anomaly.Recipients {
			if id == 0 {
				continue
			}
			if _, ok := recipientSet[id]; ok {
				continue
			}
			recipientSet[id] = struct{}{}
			recipientIDs = append(recipientIDs, id)
		}
	}
	slices.Sort(recipientIDs)
	names := make(map[session.SessionID]string)
	if len(recipientIDs) > 0 {
		var err error
		names, err = t.session.Names(tx, recipientIDs)
		if err != nil {
			return nil, err
		}
	}

	projects := make(map[external.ProjectID]string)
	items := make(map[ledger.ItemID]reconcileItem)
	for _, anomaly := range anomalies {
		var item *reconcileItem
		if anomaly.Item != nil {
			wired, ok := items[*anomaly.Item]
			if !ok {
				var err error
				wired, err = t.wireItem(tx, projects, *anomaly.Item)
				if err != nil {
					return nil, err
				}
				items[*anomaly.Item] = wired
			}
			copy := wired
			item = &copy
		}

		recipients := make([]string, 0, len(anomaly.Recipients))
		for _, id := range anomaly.Recipients {
			if id == 0 {
				continue
			}
			name, ok := names[id]
			if !ok || name == "" {
				return nil, fmt.Errorf("reconcile: session %d has no name", id)
			}
			recipients = append(recipients, name)
		}

		out = append(out, reconcileAnomaly{
			ID:         int64(anomaly.ID),
			Since:      clock.Local(anomaly.Since),
			Kind:       string(anomaly.Kind),
			Item:       item,
			Text:       anomaly.Text,
			Recipients: recipients,
		})
	}
	return out, nil
}

func (t *reconcileTools) wireItem(tx *gorm.DB, projects map[external.ProjectID]string, id ledger.ItemID) (reconcileItem, error) {
	it, err := t.s.ledger.Get(tx, id)
	if err != nil {
		return reconcileItem{}, err
	}
	out := reconcileItem{
		ID:     int64(it.ID),
		Kind:   string(it.Kind),
		Title:  it.Title,
		Status: it.Status.Label(),
	}
	if it.Issue == 0 {
		return out, nil
	}
	name, ok := projects[it.Project]
	if !ok {
		project, err := t.s.external.Get(tx, it.Project)
		if err != nil {
			return reconcileItem{}, err
		}
		if project.Name == "" {
			return reconcileItem{}, fmt.Errorf("reconcile: project %d has no name", it.Project)
		}
		name = project.Name
		projects[it.Project] = name
	}
	issue := fmt.Sprintf("%s#%d", name, it.Issue)
	out.Issue = &issue
	return out, nil
}

func (t *reconcileTools) dismiss(ctx context.Context, in reconcileDismissInput) (reconcileDismissOutput, error) {
	ids := make([]AnomalyID, len(in.IDs))
	for i, id := range in.IDs {
		ids[i] = AnomalyID(id)
	}
	var dismissed, gone []AnomalyID
	err := dbtx.Write(ctx, t.s.db, func(tx *gorm.DB) error {
		caller, err := t.session.Require(ctx, tx)
		if err != nil {
			return err
		}
		if err = mdtext.DismissReason.Check("reason", in.Reason); err != nil {
			return err
		}
		dismissed, gone, err = t.s.dismiss(tx, caller.Session.ID, ids, in.Reason, t.s.clock.Now())
		return err
	})
	if err != nil {
		return reconcileDismissOutput{}, err
	}
	return reconcileDismissOutput{
		Dismissed: anomalyIDsToInt64(dismissed),
		Gone:      anomalyIDsToInt64(gone),
	}, nil
}

func anomalyIDsToInt64(ids []AnomalyID) []int64 {
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		out = append(out, int64(id))
	}
	return out
}
