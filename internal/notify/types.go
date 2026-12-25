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

// AnomalyStates reports which anomalies are closed.
type AnomalyStates interface {
	// Closed returns the IDs among ids that are closed, in ascending order.
	Closed(tx *gorm.DB, ids []int64) ([]int64, error)
}

// Wake is the wake state of a session.
type Wake string

const (
	// WakeSubscription means the session has an effective subscription.
	WakeSubscription Wake = "subscription"
	// WakePeers means the session can be woken through peers.
	WakePeers Wake = "peers"
	// WakeIneffective means peers is enabled but the wake channel is not effective.
	WakeIneffective Wake = "ineffective"
	// WakeNone means the session has no wake channel.
	WakeNone Wake = "none"
)

// ReadState is the notification read state of one session.
type ReadState struct {
	Session           session.SessionID
	Acked             int64      // acked, 0 without a notify_reads row.
	Offered           int64      // offered, 0 without a notify_reads row.
	Unread            int        // number of unread notifications.
	OldestUnreadAt    *time.Time // earliest unread notification created_at, nil when none.
	OldestUnofferedAt *time.Time // earliest unoffered notification created_at, nil when none.
	LastQueriedAt     *time.Time // nil when the session has never queried.
	Wake              Wake
}

// Service provides notification operations to other modules.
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
	// SetAnomalyStates installs the anomaly states used to project closed anomalies.
	SetAnomalyStates(a AnomalyStates)
	// ReadStates returns the read state of every session in the caller's transaction.
	ReadStates(tx *gorm.DB) ([]ReadState, error)
	// Shelved returns every shelved change in the caller's transaction.
	Shelved(tx *gorm.DB) ([]ShelvedChange, error)
	// HandOver is the notify step of a hand-over or retirement, run in the
	// session write transaction tx; it implements session.HandoverStep. With a
	// non-zero to.ID it republishes to to, as new notifications marked
	// handed_over, every notification sent to from above from's acknowledged
	// position that to did not already receive, and reports their count in
	// Notifications. With a zero to.ID it writes nothing and reports from's
	// unread notifications in Unread. It changes no read position and no
	// existing notification.
	HandOver(tx *gorm.DB, from, to, by session.Session, at time.Time) (session.HandoverResult, error)
}
