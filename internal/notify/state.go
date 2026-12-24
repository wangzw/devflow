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
	stateOperationID = "notify.state"
	statePath        = "/notify/state"
	stateRoutePath   = "/api/v1/notify/state"
	stateDescription = "Read-only guard that checks whether the current session can continue subscribing and returns the current session name. " +
		"It does not write any table or trigger a wake, and it is not exported as an MCP tool."
)

//go:embed openapi/notify_state.json
var notifyStateDocument []byte

type notifyStateOutput struct {
	Session string `json:"session" required:"true" description:"Current session name"`
}

var notifyStateOperation = speedhttp.NewOperation[struct{}, notifyStateOutput](
	stateOperationID,
	http.MethodGet,
	statePath,
	"Check whether the current session can continue subscribing",
	stateDescription,
	nil,
	speedhttp.Failures(apperr.Responses(), speedhttp.Response{
		Status:      http.StatusOK,
		Description: "The current session name",
		Body:        &speedhttp.Body{MediaType: "application/json"},
	}),
	speedhttp.Public(),
)

var notifyStateSpec = speedhttp.Spec{
	Endpoint: apiEndpoint,
	Prefix:   "api",
	Version:  "v1",
	Document: notifyStateDocument,
}

func (m *module) state(ctx context.Context, _ struct{}) (notifyStateOutput, error) {
	var out notifyStateOutput
	err := dbtx.Read(ctx, m.db, func(tx *gorm.DB) error {
		caller, err := m.session.Require(ctx, tx)
		if err != nil {
			return err
		}
		out.Session = caller.Session.Name
		return nil
	})
	if err != nil {
		return notifyStateOutput{}, err
	}
	return out, nil
}
