package session

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
)

// SessionID is a session's database identifier; zero means none.
type SessionID int64

// Session is a registered Claude Code session.
type Session struct {
	ID           SessionID
	Name         string
	Project      external.ProjectID // default project; zero when none.
	Directory    string             // directory of registration; empty when none.
	RegisteredAt time.Time          // most recent registration of the name.
}

// Caller is the session making the current request and its session key.
type Caller struct {
	Session Session
	Key     string
}

// Presence reports whether a session is waiting for notifications. It is implemented by notify and injected through Service.SetPresence.
type Presence interface {
	// Watching reports whether the session is waiting for notifications. It is called inside write transactions and must read memory only without blocking.
	Watching(id SessionID) bool
}

// Service is the session module's interface to other modules.
type Service interface {
	// Require returns the caller for the current request. It returns no-session-key, not-registered or taken-over errors.
	Require(ctx context.Context, tx *gorm.DB) (Caller, error)
	// ProjectOf returns explicit when non-empty, otherwise the session's registered project. It returns invalid-argument when neither exists and unknown-project when the project is not registered.
	ProjectOf(ctx context.Context, tx *gorm.DB, explicit string) (external.Project, error)
	// ByName looks up a session by name. It returns unknown-session when none matches.
	ByName(tx *gorm.DB, name string) (Session, error)
	// Names returns the current names for the given session IDs.
	Names(tx *gorm.DB, ids []SessionID) (map[SessionID]string, error)
	// All returns all sessions in name order.
	All(tx *gorm.DB) ([]Session, error)
	// SetPresence sets the presence check. Host calls it once before opening listeners; until then no session is treated as waiting.
	SetPresence(p Presence)
}
