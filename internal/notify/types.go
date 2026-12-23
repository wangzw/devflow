package notify

import (
	"encoding/json"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
)

// EventAnomaly is the notification event published by reconcile.
const EventAnomaly = recipients.EventAnomaly

// Notice is a notification saved by Service.
type Notice struct {
	Project    external.ProjectID  // Zero if it belongs to no project.
	Item       ledger.ItemID       // Zero if there is no item.
	Event      string              // One of the event names in package recipients.
	Text       string              // Notification body.
	Data       json.RawMessage     // {"anomalies": [id]} for an anomaly.
	Recipients []session.SessionID // Sessions to notify.
	At         time.Time           // When the event happened; zero uses the current time.
}

// ShelvedChange is a change whose repeated failures caused it to be shelved.
type ShelvedChange struct {
	Project       external.ProjectID // Zero when the project cannot be identified.
	Source        string             // ledger, external, or train.
	Seq           int64
	Attempts      int
	LastError     string
	FirstFailedAt time.Time
	LastFailedAt  time.Time
}

// Service saves notifications.
type Service interface {
	// Publish saves n in the caller's transaction and returns its number. It
	// drops duplicate and zero recipients; if none remain, nothing is saved and
	// 0 is returned. Event must be one of the event names in package recipients;
	// any other value returns an error and saves nothing. An Item of another
	// Project, anomaly Data without valid anomaly numbers, or Data on any other
	// event returns an error and saves nothing. A zero At uses the current time.
	// Text longer than 8 KiB is truncated at whole-line boundaries; an overlong
	// first line is cut at a character boundary.
	Publish(tx *gorm.DB, n Notice) (int64, error)
}
