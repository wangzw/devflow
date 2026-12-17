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
	Item    string `query:"item" description:"条目，写条目引用（如 12、#41、example/app#41）；写了就只返回属于这个条目的异常，不含它下面的条目"`
	Project string `query:"project" description:"项目全名；不写时指会话的默认项目"`
}

type reconcileListOutput struct {
	Anomalies []reconcileAnomaly `json:"anomalies" description:"当前的异常，按 since 从早到晚"`
}

type reconcileAnomaly struct {
	ID         int64          `json:"id" description:"异常编号"`
	Since      time.Time      `json:"since" description:"异常开始被观察的时刻"`
	Kind       string         `json:"kind" description:"异常的种类"`
	Item       *reconcileItem `json:"item" nullable:"true" description:"异常所属的条目；没有时为 null"`
	Text       string         `json:"text" description:"对不上的是什么，只有事实，不含会话名"`
	Recipients []string       `json:"recipients" description:"接收者的会话名，没有时为 []"`
}

type reconcileItem struct {
	ID     int64   `json:"id" description:"条目编号"`
	Kind   string  `json:"kind" description:"条目种类"`
	Title  string  `json:"title" description:"标题"`
	Issue  *string `json:"issue" nullable:"true" description:"所属项目的 issue，写成 owner/repo#编号；没有时为 null"`
	Status string  `json:"status" description:"状态的显示名"`
}

var reconcileListOperation = speedhttp.NewOperation[reconcileListInput, reconcileListOutput](
	"reconcile.list",
	http.MethodGet,
	reconcileListPath,
	"查看当前的异常",
	"查看当前的异常，按 since 从早到晚。写了 item 时只返回属于这个条目的异常，不含它下面的条目。project 不写时指会话的默认项目。结果截至最近一次核对。",
	nil,
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "当前的异常，按 since 从早到晚；没有异常时是空列表。",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

type reconcileDismissInput struct {
	IDs    []int64 `json:"ids" required:"true" description:"异常的编号，可以属于不同的项目"`
	Reason string  `json:"reason" required:"true" description:"为什么不处理，不能为空"`
}

type reconcileDismissOutput struct {
	Dismissed []int64 `json:"dismissed" description:"这次说明的异常编号；已经说明过的编号也在其中"`
	Gone      []int64 `json:"gone" description:"调用之前已经自动消失的异常编号，不需要说明"`
}

var reconcileDismissOperation = speedhttp.NewOperation[reconcileDismissInput, reconcileDismissOutput](
	"reconcile.dismiss",
	http.MethodPost,
	reconcileDismissPath,
	"说明不处理异常的原因",
	"按 ids 说明不处理这些异常的原因 reason，原因作为决策记入账。返回这次说明的编号 dismissed 和调用之前已经自动消失的编号 gone。有一个编号不存在或者不能说明的，整批都不生效。已经说明过的编号再次说明仍列在 dismissed 里，不改变原来的原因。",
	&speedhttp.RequestBody{
		MediaType:   "application/json",
		Description: "异常编号和不处理的原因。",
		Required:    true,
		Name:        "reconcileDismissBody",
	},
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "这次说明的异常编号和调用之前已经自动消失的异常编号。",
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
