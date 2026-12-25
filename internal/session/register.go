package session

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

type claim struct {
	Key          string
	Directory    string
	Clone        string
	Project      string
	Takeover     bool
	PeersAddress string
}

type claimed struct {
	Session    Session
	Project    external.Project
	Noted      string
	Displaced  string
	RequestKey string
}

func (s *service) commitClaim(ctx context.Context, do func(tx *gorm.DB) (claimed, error)) (claimed, error) {
	s.claimCommitMu.Lock()
	defer s.claimCommitMu.Unlock()

	var result claimed
	committed := false
	defer func() {
		if committed {
			s.forgetCall(result.Displaced)
			return
		}
		s.forgetCall(result.Noted)
	}()

	err := dbtx.Write(ctx, s.db, func(tx *gorm.DB) error {
		var doErr error
		result, doErr = do(tx)
		return doErr
	})
	if err != nil {
		return claimed{}, err
	}
	committed = true
	s.applyDisplacedCommit(result.Displaced, result.RequestKey)
	return result, nil
}

func (s *service) register(tx *gorm.DB, name string, c claim) (out claimed, err error) {
	defer func() {
		if err == nil {
			out.RequestKey = c.Key
		}
	}()
	project, err := s.findClaimProject(tx, c)
	if err != nil {
		return claimed{}, err
	}
	id, err := s.identify(tx, c.Key)
	if err != nil {
		return claimed{}, err
	}
	if id.retired() {
		return claimed{}, id.err()
	}
	if err := s.checkPreviousProject(tx, id, name, project); err != nil {
		return claimed{}, err
	}

	switch id.State {
	case keyCurrent:
		if id.Session.Name != name {
			return claimed{}, errAlreadyRegisteredCurrent(id.Session.Name)
		}
		now := s.clock.Now()
		if err := s.updateCurrentSession(tx, id.Session.ID, c, project, now); err != nil {
			return claimed{}, err
		}
		if err := s.addClone(tx, project, c.Clone); err != nil {
			return claimed{}, err
		}
		session := Session{
			ID:           id.Session.ID,
			Name:         name,
			Project:      project.ID,
			Directory:    c.Directory,
			RegisteredAt: now.UTC(),
			PeersAddress: reportedPeersAddress(id.Session.PeersAddress, c.PeersAddress),
		}
		return claimed{Session: session, Project: project}, nil

	case keyFresh, keyDisplaced:
		existing, found, err := s.findSessionRow(tx, name)
		if err != nil {
			return claimed{}, err
		}
		if !found {
			now := s.clock.Now()
			session, err := s.createSessionRow(tx, name, c, project, now)
			if err != nil {
				return claimed{}, err
			}
			if id.State == keyDisplaced {
				if err := s.deleteDisplacedKey(tx, c.Key); err != nil {
					return claimed{}, err
				}
			}
			if err := s.addClone(tx, project, c.Clone); err != nil {
				return claimed{}, err
			}
			s.noteCall(c.Key)
			return claimed{Session: session, Project: project, Noted: c.Key}, nil
		}
		if existing.RetiredAt != nil {
			return claimed{}, errNameRetired(name)
		}

		onlineAt, online := s.lastCall(existing.Key)
		if online && !c.Takeover {
			return claimed{}, errNameInUseOnline(name, onlineAt)
		}
		now := s.clock.Now()
		if err := s.reconnectSessionRow(tx, existing, name, c, project, now, id.State == keyDisplaced); err != nil {
			return claimed{}, err
		}
		if err := s.addClone(tx, project, c.Clone); err != nil {
			return claimed{}, err
		}
		s.noteCall(c.Key)
		session := Session{
			ID:           existing.ID,
			Name:         name,
			Project:      project.ID,
			Directory:    c.Directory,
			RegisteredAt: now.UTC(),
			PeersAddress: c.PeersAddress,
		}
		return claimed{
			Session:   session,
			Project:   project,
			Noted:     c.Key,
			Displaced: existing.Key,
		}, nil

	default:
		return claimed{}, apperr.New(apperr.Internal, "unknown session ID state")
	}
}

func (s *service) findClaimProject(tx *gorm.DB, c claim) (external.Project, error) {
	if c.Project == "" {
		return external.Project{}, nil
	}
	return s.ext.Find(tx, c.Project)
}

func (s *service) checkPreviousProject(tx *gorm.DB, id identity, checkedName string, current external.Project) error {
	if id.State == keyCurrent && id.Session.Name == checkedName {
		return nil
	}
	existing, found, err := s.findSessionRow(tx, checkedName)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	var previousID external.ProjectID
	if existing.ProjectID != nil {
		previousID = external.ProjectID(*existing.ProjectID)
	}
	if previousID == current.ID {
		return nil
	}

	var previous external.Project
	previousHas := previousID != 0
	if previousHas {
		previous, err = s.ext.Get(tx, previousID)
		if err != nil {
			return err
		}
	}
	currentHas := current.ID != 0
	detail := projectMismatchDetail(checkedName, previousHas, previous.Name, currentHas, current.Name)
	return apperr.New(apperr.ProjectMismatch, "%s", detail)
}

func projectMismatchDetail(name string, previousHas bool, previousName string, currentHas bool, currentName string) string {
	switch {
	case !previousHas && currentHas:
		return fmt.Sprintf("the session previously registered as %q had no project; this time project %q was given", name, currentName)
	case previousHas && !currentHas:
		return fmt.Sprintf("the name %q belongs to a session in project %q; no project was given this time", name, previousName)
	default:
		return fmt.Sprintf("the name %q belongs to a session in project %q; project %q was given this time", name, previousName, currentName)
	}
}

func (s *service) findSessionRow(tx *gorm.DB, name string) (sessionRow, bool, error) {
	rows := make([]sessionRow, 0, 1)
	if err := tx.Table("sessions").Where("name = ?", name).Limit(1).Find(&rows).Error; err != nil {
		return sessionRow{}, false, apperr.Wrap(apperr.Internal, err, "")
	}
	if len(rows) == 0 {
		return sessionRow{}, false, nil
	}
	return rows[0], true, nil
}

func (s *service) createSessionRow(tx *gorm.DB, name string, c claim, project external.Project, now time.Time) (Session, error) {
	if err := tx.Exec(
		`INSERT INTO sessions (name, "key", project_id, directory, registered_at, peers_address) VALUES (?, ?, ?, ?, ?, ?)`,
		name, c.Key, nullableProject(project.ID), nullableDirectory(c.Directory), now.UTC(), nullablePeersAddress(c.PeersAddress),
	).Error; err != nil {
		return Session{}, apperr.Wrap(apperr.Internal, err, "")
	}
	var id SessionID
	if err := tx.Raw(`SELECT id FROM sessions WHERE "key" = ?`, c.Key).Scan(&id).Error; err != nil {
		return Session{}, apperr.Wrap(apperr.Internal, err, "")
	}
	if id == 0 {
		return Session{}, apperr.New(apperr.Internal, "new session has no ID")
	}
	return Session{
		ID:           id,
		Name:         name,
		Project:      project.ID,
		Directory:    c.Directory,
		RegisteredAt: now.UTC(),
		PeersAddress: c.PeersAddress,
	}, nil
}

func (s *service) updateCurrentSession(tx *gorm.DB, id SessionID, c claim, project external.Project, now time.Time) error {
	if err := tx.Exec(
		`UPDATE sessions SET project_id = ?, directory = ?, registered_at = ?, peers_address = COALESCE(?, peers_address) WHERE id = ?`,
		nullableProject(project.ID), nullableDirectory(c.Directory), now.UTC(), nullablePeersAddress(c.PeersAddress), int64(id),
	).Error; err != nil {
		return apperr.Wrap(apperr.Internal, err, "")
	}
	return nil
}

func (s *service) reconnectSessionRow(tx *gorm.DB, old sessionRow, name string, c claim, project external.Project, now time.Time, clearDisplaced bool) error {
	if err := s.insertDisplacedKey(tx, old.Key, old.ID, now); err != nil {
		return err
	}
	query := `UPDATE sessions SET name = ?, "key" = ?, project_id = ?, directory = ?, registered_at = ?, peers_address = ?, offline_since = NULL WHERE id = ?`
	args := []any{name, c.Key, nullableProject(project.ID), nullableDirectory(c.Directory), now.UTC(), nullablePeersAddress(c.PeersAddress), int64(old.ID)}
	if s.presenceOn {
		query = `UPDATE sessions SET name = ?, "key" = ?, project_id = ?, directory = ?, registered_at = ?, peers_address = ?, offline_since = NULL, last_call_at = ? WHERE id = ?`
		args = []any{name, c.Key, nullableProject(project.ID), nullableDirectory(c.Directory), now.UTC(), nullablePeersAddress(c.PeersAddress), now.UTC(), int64(old.ID)}
	}
	if err := tx.Exec(query, args...).Error; err != nil {
		return apperr.Wrap(apperr.Internal, err, "")
	}
	if clearDisplaced {
		if err := s.deleteDisplacedKey(tx, c.Key); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) renameSessionRow(tx *gorm.DB, id SessionID, name, peersAddress string) error {
	if err := tx.Exec(
		`UPDATE sessions SET name = ?, peers_address = COALESCE(?, peers_address) WHERE id = ?`,
		name, nullablePeersAddress(peersAddress), int64(id),
	).Error; err != nil {
		return apperr.Wrap(apperr.Internal, err, "")
	}
	return nil
}

func (s *service) updatePeersAddress(tx *gorm.DB, id SessionID, peersAddress string) error {
	if err := tx.Exec(
		`UPDATE sessions SET peers_address = ? WHERE id = ?`,
		nullablePeersAddress(peersAddress), int64(id),
	).Error; err != nil {
		return apperr.Wrap(apperr.Internal, err, "")
	}
	return nil
}

func (s *service) insertDisplacedKey(tx *gorm.DB, key string, id SessionID, at time.Time) error {
	if err := tx.Exec(
		`INSERT INTO displaced_keys ("key", session_id, at) VALUES (?, ?, ?)`,
		key, int64(id), at.UTC(),
	).Error; err != nil {
		return apperr.Wrap(apperr.Internal, err, "")
	}
	return nil
}

func (s *service) deleteDisplacedKey(tx *gorm.DB, key string) error {
	if err := tx.Exec(`DELETE FROM displaced_keys WHERE "key" = ?`, key).Error; err != nil {
		return apperr.Wrap(apperr.Internal, err, "")
	}
	return nil
}

func (s *service) addClone(tx *gorm.DB, project external.Project, clone string) error {
	if project.ID == 0 {
		return nil
	}
	return s.ext.AddClone(tx, project.ID, clone)
}

func (s *service) claimedProject(tx *gorm.DB, session Session, known external.Project) (external.Project, error) {
	if session.Project == 0 {
		return external.Project{}, nil
	}
	if known.ID == session.Project {
		return known, nil
	}
	return s.ext.Get(tx, session.Project)
}

func nullableProject(id external.ProjectID) any {
	if id == 0 {
		return nil
	}
	return int64(id)
}

func nullableDirectory(directory string) any {
	if directory == "" {
		return nil
	}
	return directory
}

func nullablePeersAddress(address string) any {
	if address == "" {
		return nil
	}
	return address
}

func reportedPeersAddress(current, reported string) string {
	if reported != "" {
		return reported
	}
	return current
}

func errAlreadyRegisteredCurrent(currentName string) error {
	return apperr.New(apperr.AlreadyRegistered, "currently registered name is %q; use session.rename to change the name", currentName)
}

func errAlreadyRegisteredFrom(currentName, from string, fromExists bool) error {
	if fromExists {
		return apperr.New(apperr.AlreadyRegistered, "currently registered name is %q; the session named %q is still another session, so the name was not recovered", currentName, from)
	}
	return apperr.New(apperr.AlreadyRegistered, "currently registered name is %q; no session is currently named %q", currentName, from)
}

func errNameInUseOnline(name string, at time.Time) error {
	return apperr.New(
		apperr.NameInUse,
		"the name %q is in use; that session last made a successful call at %s; if it is the same session, set takeover true to take it over",
		name, clock.Local(at).Format(time.RFC3339),
	)
}

func errNameRetired(name string) error {
	return apperr.New(apperr.NameInUse, "the name %q belongs to a session record that has been retired; it cannot be registered or taken back again, not even with takeover true", name)
}

func errNameHasRecord(name string) error {
	return apperr.New(apperr.NameInUse, "the name %q already has a record and cannot be used for a rename", name)
}
