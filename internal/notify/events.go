package notify

import (
	"context"
	_ "embed"
	"net/http"

	speedhttp "github.com/vislake/speed/pkg/http"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
)

const (
	eventsOperationID = "notify.events"
	eventsPath        = "/notify/events"
	eventsRoutePath   = "/api/v1/notify/events"
	eventsDescription = "Immediately return notifications sent to this session with a number greater than the read start; does not wait for new notifications. " +
		"after is optional: an after no greater than this session's offered position is adopted as the read start and advances the acknowledged position to at least after; an after greater than offered is not adopted, sets reset to true, and reads from the acknowledged position: when a retained notification for this session exists between the acknowledged position and after, the response returns only notifications numbered below after, and otherwise reads without an upper bound. " +
		"When after is omitted, reading starts after the acknowledged position. " +
		"last is the highest number returned by this call, to pass as after in the next query. " +
		"more is present as true only when a notification for this session with a number greater than the last returned number remains, including numbers at or above an unadopted after; when no notifications are returned, it is present only when one remains after the read start. " +
		"reset is present as true only when after was not adopted. " +
		"wake always reports whether the session can be woken, and report_peers_address is present when the session should report its peers address again. " +
		"When there are no notifications, notifications is an empty list and last, more and report_peers_address are omitted. " +
		"woken confirms a wake message number without changing which notifications are returned, and pushed confirms a subscription-written notification number without changing which notifications are returned; woken and pushed are independent and may be given together."
)

//go:embed openapi/notify_events.json
var notifyEventsDocument []byte

type notifyEventsInput struct {
	After  *int64 `query:"after" description:"Notification number from the last query response. Adopted when no greater than the session's offered position; otherwise reading starts after the acknowledged position and reset is true, and when a retained notification for this session exists between the acknowledged position and after only notifications numbered below after are returned. When omitted, reading starts after the acknowledged position"`
	Woken  *int64 `query:"woken" description:"Notification number from a wake message; confirms wake delivery without changing the notifications returned. Must be positive"`
	Pushed *int64 `query:"pushed" description:"Notification number from a subscription write; confirms the subscription without changing the notifications returned. Must be positive"`
}

type notifyEventsOutput struct {
	Notifications      []notifyNotification `json:"notifications" required:"true" description:"Notifications returned by this query, ordered by number ascending"`
	Last               *int64               `json:"last,omitempty" description:"Highest number returned by this call"`
	More               *bool                `json:"more,omitempty" description:"Present as true only when a notification for this session with a number greater than the last returned number remains, including numbers at or above an unadopted after; when no notifications are returned, only when one remains after the read start"`
	Reset              bool                 `json:"reset,omitempty" description:"Present as true only when after was not adopted"`
	Wake               bool                 `json:"wake" required:"true" description:"Whether the session can be woken"`
	ReportPeersAddress bool                 `json:"report_peers_address,omitempty" description:"Present as true when the session should report its peers address again"`
}

var notifyEventsOperation = speedhttp.NewOperation[notifyEventsInput, notifyEventsOutput](
	eventsOperationID,
	http.MethodGet,
	eventsPath,
	"Query new notifications for this session",
	eventsDescription,
	nil,
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "Notifications returned by this query; only an empty list when there are no new notifications.",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}, ReadOnly: boolPtr(false), Idempotent: boolPtr(false)}),
)

func boolPtr(value bool) *bool { return &value }

func (m *module) events(ctx context.Context, in notifyEventsInput) (notifyEventsOutput, error) {
	var (
		out          notifyEventsOutput
		callerID     session.SessionID
		queryTx      bool
		wokenMatched bool
		addressCheck wakeQueryCheck
		samples      []deliverySample
	)
	err := dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		samples = nil
		caller, err := m.session.Require(ctx, tx)
		if err != nil {
			return err
		}
		callerID = caller.Session.ID
		queryTx = m.beginSubscriptionQueryTx(callerID)
		if err = validateEventsInput(in); err != nil {
			return err
		}
		plan, err := planQueryRead(tx, caller.Session.ID, in.After)
		if err != nil {
			return err
		}
		result, err := m.readPageWindow(tx, caller.Session.ID, plan.readAfter, plan.before)
		if err != nil {
			return err
		}
		if err = m.updateQueriedAt(tx, caller.Session.ID, plan, result); err != nil {
			return err
		}
		numbers := make([]int64, 0, len(result.Notifications))
		for _, notification := range result.Notifications {
			numbers = append(numbers, notification.Number)
		}
		samples, err = m.writeFirstDelivery(
			tx, caller.Session.ID, numbers, m.clock.Now().UTC(), queryDeliveryChannel(in),
		)
		if err != nil {
			return err
		}
		if in.Woken != nil {
			wokenMatched = m.checkQueryWake(caller.Session.ID, *in.Woken)
		}
		if in.Pushed != nil {
			m.confirmSubscriptionPushed(caller.Session.ID, *in.Pushed, m.clock.Now().UTC())
		}
		addressCheck, err = m.queryWakeCheck(tx, caller.Session.ID)
		if err != nil {
			return err
		}
		if err = m.projectPage(tx, &result); err != nil {
			return err
		}
		out = notifyEventsOutput{
			Notifications: result.Notifications,
			Reset:         plan.reset,
		}
		if out.Notifications == nil {
			out.Notifications = make([]notifyNotification, 0)
		}
		if len(result.Notifications) > 0 {
			last := result.Last
			out.Last = &last
		}
		if result.More {
			more := true
			out.More = &more
		}
		return nil
	})
	if queryTx {
		m.endSubscriptionQueryTx(callerID)
	}
	if err != nil {
		return notifyEventsOutput{}, err
	}
	m.recordDeliverySamples(samples)
	out.Wake, out.ReportPeersAddress = m.afterQueryWake(ctx, callerID, in.Woken, wokenMatched, addressCheck)
	return out, nil
}
