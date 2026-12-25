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
	PeersAddress string             // peer address reported by the session; empty when none.
	RetiredAt    time.Time          // when the record was retired; zero when it is not retired.
	RetiredBy    SessionID          // session that retired the record; zero when none.
	HandedOverTo SessionID          // session the record's work was handed over to; zero when none.
	LastCallAt   time.Time          // most recent successful call saved for the record; zero when none.
	OfflineSince time.Time          // when the record was marked offline; zero when it is not offline.
}

// Caller is the session making the current request and its session key.
type Caller struct {
	Session Session
	Key     string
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
	// ByKey returns the session that owns key or previously owned it in displaced_keys.
	// It returns false when key was never registered and does not update the last call time.
	ByKey(tx *gorm.DB, key string) (SessionID, bool, error)
	// PeersAddress returns the saved peers address for id, or the empty string when none is saved.
	// It returns unknown-session when id does not exist.
	PeersAddress(tx *gorm.DB, id SessionID) (string, error)
	// PeersAddresses returns every saved non-empty peers address keyed by session ID.
	PeersAddresses(tx *gorm.DB) (map[SessionID]string, error)
	// CurrentOf maps every nonzero ID in ids to the session now responsible for its work: itself when it is not
	// retired or does not exist, the last session down its hand-over chain that is not retired, or zero when the
	// chain ends in a retirement without a hand-over. It only reads and may run in the caller's transaction.
	CurrentOf(tx *gorm.DB, ids []SessionID) (map[SessionID]SessionID, error)
	// Displaced returns the takeover channel for the caller's session key and a release function.
	// With no session key it returns a closed channel and a no-op release; calls for the same key share a channel while its entry remains, each adds a holder, and the last holder removes the entry. Release is idempotent per call and affects only the channel it obtained; the channel closes when session.register or session.rename replaces the key. Displaced does not access the database.
	Displaced(ctx context.Context) (<-chan struct{}, func())
	// SetHandoverSteps replaces the steps run by a hand-over or retirement with steps, kept in the given order.
	SetHandoverSteps(steps ...HandoverStep)
}
