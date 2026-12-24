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
	eventsDescription = "Immediately return notifications sent to this session with a number greater than after; does not wait for new notifications. " +
		"last is the highest number returned by this call, to pass as after in the next query. " +
		"more is present as true only when more notifications remain unreturned. " +
		"wake always reports whether the session can be woken, and report_peers_address is present when the session should report its peers address again. " +
		"When there are no notifications, notifications is an empty list and last, more and report_peers_address are omitted. " +
		"woken confirms a wake message number without changing which notifications are returned. " +
		"When after is omitted or greater than the highest existing number, all notifications within the retention period are returned."
)

//go:embed openapi/notify_events.json
var notifyEventsDocument []byte

type notifyEventsInput struct {
	After int64  `query:"after" description:"Notification number; returns notifications with a greater number. When omitted or greater than the highest existing number, returns all notifications within the retention period"`
	Woken *int64 `query:"woken" description:"Notification number from a wake message; confirms wake delivery without changing the notifications returned. Must be positive"`
}

type notifyEventsOutput struct {
	Notifications      []notifyNotification `json:"notifications" required:"true" description:"Notifications returned by this query, ordered by number ascending"`
	Last               *int64               `json:"last,omitempty" description:"Highest number returned by this call"`
	More               *bool                `json:"more,omitempty" description:"Present as true only when more notifications remain unreturned"`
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
		wokenMatched bool
		addressCheck wakeQueryCheck
	)
	err := dbtx.Write(ctx, m.db, func(tx *gorm.DB) error {
		caller, err := m.session.Require(ctx, tx)
		if err != nil {
			return err
		}
		callerID = caller.Session.ID
		if err = validateEventsInput(in); err != nil {
			return err
		}
		after := in.After
		maximum, err := maxNumber(tx)
		if err != nil {
			return err
		}
		if after > maximum {
			after = 0
		}
		result, err := m.readPage(tx, caller.Session.ID, after)
		if err != nil {
			return err
		}
		if err = m.updateQueriedAt(tx, caller.Session.ID, result); err != nil {
			return err
		}
		if in.Woken != nil {
			wokenMatched = m.checkQueryWake(caller.Session.ID, *in.Woken)
		}
		addressCheck, err = m.queryWakeCheck(tx, caller.Session.ID)
		if err != nil {
			return err
		}
		out = notifyEventsOutput{
			Notifications: result.Notifications,
		}
		if out.Notifications == nil {
			out.Notifications = make([]notifyNotification, 0)
		}
		if len(result.Notifications) > 0 {
			last := result.Last
			out.Last = &last
			if result.More {
				more := true
				out.More = &more
			}
		}
		return nil
	})
	if err != nil {
		return notifyEventsOutput{}, err
	}
	out.Wake, out.ReportPeersAddress = m.afterQueryWake(ctx, callerID, in.Woken, wokenMatched, addressCheck)
	return out, nil
}
