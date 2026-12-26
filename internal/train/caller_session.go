package train

import (
	"context"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
)

// callerSessionID resolves the calling session inside a read-only or write
// transaction. A missing session service or absent, unregistered or displaced
// caller yields zero; other errors propagate to the caller.
func (s *Service) callerSessionID(ctx context.Context, tx *gorm.DB) (session.SessionID, error) {
	if s == nil || s.sessions == nil {
		return 0, nil
	}
	caller, err := s.sessions.Require(ctx, tx)
	if err != nil {
		if code, ok := apperr.CodeOf(err); ok {
			switch code {
			case apperr.NoSessionKey, apperr.NotRegistered, apperr.TakenOver:
				return 0, nil
			}
		}
		return 0, err
	}
	return caller.Session.ID, nil
}

// setCallerSession resolves the calling session and records it on the event
// batch so every event appended in the transaction carries the same actor.
func (s *Service) setCallerSession(ctx context.Context, tx *gorm.DB, b *eventBatch) (session.SessionID, error) {
	id, err := s.callerSessionID(ctx, tx)
	if err != nil {
		return 0, err
	}
	if b != nil {
		b.actorSessionID = id
	}
	return id, nil
}

func sessionIDPtr(id session.SessionID) *int64 {
	if id == 0 {
		return nil
	}
	value := int64(id)
	return &value
}
