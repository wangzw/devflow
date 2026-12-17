package notify

import (
	"context"
	_ "embed"
	"net/http"

	speedhttp "github.com/vislake/speed/pkg/http"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
)

const (
	listOperationID = "notify.list"
	listPath        = "/notify/list"
	listRoutePath   = "/api/v1/notify/list"
	listDescription = "Immediately return notifications sent to this session with a number greater than after; does not wait for new notifications. " +
		"last is the highest number returned by this call, to pass as after in the next query. " +
		"When there are no new notifications, only an empty list is returned, without last or more. " +
		"When after is omitted or greater than the highest existing number, all notifications within the retention period are returned."
)

//go:embed openapi/notify_list.json
var notifyListDocument []byte

type notifyListInput struct {
	After int64 `query:"after" description:"Notification number; returns notifications with a greater number. When omitted or greater than the highest existing number, returns all notifications within the retention period"`
}

type notifyListOutput struct {
	Notifications []notifyNotification `json:"notifications" description:"Notifications returned by this query, ordered by number ascending"`
	Last          *int64               `json:"last,omitempty" description:"Highest number returned by this call"`
	More          *bool                `json:"more,omitempty" description:"Whether more notifications remain unreturned"`
}

var notifyListOperation = speedhttp.NewOperation[notifyListInput, notifyListOutput](
	listOperationID,
	http.MethodGet,
	listPath,
	"Query new notifications for this session",
	listDescription,
	nil,
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "Notifications returned by this query; only an empty list when there are no new notifications.",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}),
	speedhttp.Public(),
	speedhttp.ExportTool(speedhttp.Tool{Servers: []string{"devflow"}}),
)

func (m *module) list(ctx context.Context, in notifyListInput) (notifyListOutput, error) {
	var out notifyListOutput
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		caller, err := m.session.Require(ctx, tx)
		if err != nil {
			return err
		}
		if in.After < 0 {
			return apperr.New(apperr.InvalidArgument, "after cannot be negative, got %d", in.After)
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
		if len(result.Notifications) == 0 {
			out.Notifications = make([]notifyNotification, 0)
			return nil
		}
		last := result.Last
		more := result.More
		out.Notifications = result.Notifications
		out.Last = &last
		out.More = &more
		return nil
	})
	if err != nil {
		return notifyListOutput{}, err
	}
	return out, nil
}
