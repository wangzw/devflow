package session

import (
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

func (s *service) rename(tx *gorm.DB, to, from string, c claim) (out claimed, err error) {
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
	if from != "" {
		if err := s.checkPreviousProject(tx, id, from, project); err != nil {
			return claimed{}, err
		}
	}

	if from == "" {
		if id.State != keyCurrent {
			return claimed{}, id.err()
		}
		return s.renameCurrent(tx, to, id.Session, project, c.PeersAddress)
	}
	if id.State == keyCurrent {
		return s.renameWithFromCurrent(tx, to, from, id.Session, project, c.PeersAddress)
	}
	return s.renameWithFromReconnect(tx, to, from, id, project, c)
}

func (s *service) renameCurrent(tx *gorm.DB, to string, current Session, known external.Project, peersAddress string) (claimed, error) {
	if to == current.Name {
		return s.renameUnchanged(tx, current, known, peersAddress)
	}
	_, found, err := s.findSessionRow(tx, to)
	if err != nil {
		return claimed{}, err
	}
	if found {
		return claimed{}, errNameHasRecord(to)
	}
	if err = s.renameSessionRow(tx, current.ID, to, peersAddress); err != nil {
		return claimed{}, err
	}
	updated := current
	updated.Name = to
	updated.PeersAddress = reportedPeersAddress(current.PeersAddress, peersAddress)
	project, err := s.claimedProject(tx, updated, known)
	if err != nil {
		return claimed{}, err
	}
	return claimed{Session: updated, Project: project}, nil
}

func (s *service) renameWithFromCurrent(tx *gorm.DB, to, from string, current Session, known external.Project, peersAddress string) (claimed, error) {
	if to == current.Name {
		if from == current.Name {
			return s.renameUnchanged(tx, current, known, peersAddress)
		}
		_, found, err := s.findSessionRow(tx, from)
		if err != nil {
			return claimed{}, err
		}
		if !found {
			return s.renameUnchanged(tx, current, known, peersAddress)
		}
		return claimed{}, errAlreadyRegisteredFrom(current.Name, from, true)
	}
	if from == current.Name {
		return s.renameCurrent(tx, to, current, known, peersAddress)
	}
	_, found, err := s.findSessionRow(tx, from)
	if err != nil {
		return claimed{}, err
	}
	return claimed{}, errAlreadyRegisteredFrom(current.Name, from, found)
}

func (s *service) renameUnchanged(tx *gorm.DB, current Session, known external.Project, peersAddress string) (claimed, error) {
	project, err := s.claimedProject(tx, current, known)
	if err != nil {
		return claimed{}, err
	}
	updated := current
	if peersAddress != "" {
		if err := s.updatePeersAddress(tx, current.ID, peersAddress); err != nil {
			return claimed{}, err
		}
		updated.PeersAddress = peersAddress
	}
	return claimed{Session: updated, Project: project}, nil
}

func (s *service) renameWithFromReconnect(tx *gorm.DB, to, from string, id identity, project external.Project, c claim) (claimed, error) {
	fromRow, found, err := s.findSessionRow(tx, from)
	if err != nil {
		return claimed{}, err
	}
	if !found {
		_, byNameErr := s.ByName(tx, from)
		if byNameErr == nil {
			byNameErr = apperr.New(apperr.UnknownSession, "no such session")
		}
		return claimed{}, byNameErr
	}
	if fromRow.RetiredAt != nil {
		return claimed{}, errNameRetired(from)
	}

	onlineAt, online := s.lastCall(fromRow.Key)
	if online && !c.Takeover {
		return claimed{}, errNameInUseOnline(from, onlineAt)
	}

	if to != from {
		_, toFound, err := s.findSessionRow(tx, to)
		if err != nil {
			return claimed{}, err
		}
		if toFound {
			return claimed{}, errNameHasRecord(to)
		}
	}

	now := s.clock.Now()
	if err := s.reconnectSessionRow(tx, fromRow, to, c, project, now, id.State == keyDisplaced); err != nil {
		return claimed{}, err
	}
	if err := s.addClone(tx, project, c.Clone); err != nil {
		return claimed{}, err
	}
	s.noteCall(c.Key)
	session := Session{
		ID:           fromRow.ID,
		Name:         to,
		Project:      project.ID,
		Directory:    c.Directory,
		RegisteredAt: now.UTC(),
		PeersAddress: c.PeersAddress,
	}
	return claimed{
		Session:   session,
		Project:   project,
		Noted:     c.Key,
		Displaced: fromRow.Key,
	}, nil
}
