package notify

import (
	_ "embed"
	"time"
)

const (
	eventTypeName       = "notify.event"
	eventGuardOperation = "notify.state"
	eventServerName     = "devflow"
	eventPageSize       = 100
	eventPayloadLimit   = 16384
)

//go:embed openapi/notify_event_payload.json
var eventPayloadSchema []byte

// notifyEventPayload is the event payload of notify.event: a
// notifyNotification plus the optional details_omitted marker set when the
// payload had to be trimmed.
type notifyEventPayload struct {
	Number          int64                `json:"number"`
	At              time.Time            `json:"at"`
	Project         *string              `json:"project" nullable:"true"`
	Event           string               `json:"event"`
	Item            *notifyItem          `json:"item" nullable:"true"`
	Text            string               `json:"text"`
	Recipients      []string             `json:"recipients"`
	Anomalies       []int64              `json:"anomalies,omitempty"`
	ClosedAnomalies []int64              `json:"closed_anomalies,omitempty"`
	Train           *notifyTrainMetadata `json:"train,omitempty"`
	Delayed         bool                 `json:"delayed,omitempty"`
	HandedOver      *notifyHandedOver    `json:"handed_over,omitempty" description:"Present only on a notification republished by a hand-over: the original recipient and notification number"`
	DetailsOmitted  bool                 `json:"details_omitted,omitempty"`
}

// notifyEventMinimalPayload is the last trimming step: only the identifying
// fields remain.
type notifyEventMinimalPayload struct {
	Number         int64     `json:"number"`
	At             time.Time `json:"at"`
	Event          string    `json:"event"`
	DetailsOmitted bool      `json:"details_omitted"`
}

func notifyEventPayloadFromNotification(n notifyNotification) notifyEventPayload {
	return notifyEventPayload{
		Number:          n.Number,
		At:              n.At,
		Project:         n.Project,
		Event:           n.Event,
		Item:            n.Item,
		Text:            n.Text,
		Recipients:      n.Recipients,
		Anomalies:       n.Anomalies,
		ClosedAnomalies: n.ClosedAnomalies,
		Train:           n.Train,
		Delayed:         n.Delayed,
		HandedOver:      n.HandedOver,
	}
}
