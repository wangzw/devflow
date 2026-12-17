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
	listDescription = "立即返回发给本会话、编号大于 after 的通知，不等待新的通知。" +
		"last 是本次返回的最大编号，与下一次查询的 after 对应。" +
		"没有新通知时只有空列表，没有 last 和 more。" +
		"after 不写或大于现有的最大编号时，返回保留期内的全部通知。"
)

//go:embed openapi/notify_list.json
var notifyListDocument []byte

type notifyListInput struct {
	After int64 `query:"after" description:"通知编号；返回编号大于它的通知，不写或大于现有的最大编号时返回保留期内的全部通知"`
}

type notifyListOutput struct {
	Notifications []notifyNotification `json:"notifications" description:"本次查询得到的通知，按编号从小到大"`
	Last          *int64               `json:"last,omitempty" description:"本次返回的最大编号"`
	More          *bool                `json:"more,omitempty" description:"是否还有没返回的通知"`
}

var notifyListOperation = speedhttp.NewOperation[notifyListInput, notifyListOutput](
	listOperationID,
	http.MethodGet,
	listPath,
	"查询发给本会话的新通知",
	listDescription,
	nil,
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "本次查询得到的通知；没有新通知时只有空列表。",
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
			return apperr.New(apperr.InvalidArgument, "after 不能为负数，收到的是 %d", in.After)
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
