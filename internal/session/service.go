package session

import (
	"context"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
)

const onlineWindow = 30 * time.Minute

type keyState int

const (
	keyFresh keyState = iota
	keyCurrent
	keyDisplaced
)

type identity struct {
	State   keyState
	Session Session
}

// topicSource is the private seam for the optional peers service's Topic.
type topicSource interface {
	Topic() string
}

type service struct {
	ext         external.Service
	clock       clock.Clock
	db          *gorm.DB
	topicSource topicSource

	mu     sync.Mutex
	online map[string]time.Time

	displacedMu sync.Mutex
	displaced   map[string]*displacedEntry

	// claimCommitMu must stay held from before the transaction until the post-commit
	// forgetCall returns so a delayed forget cannot clear a newer registration's call time.
	claimCommitMu sync.Mutex
}

var _ Service = (*service)(nil)

func newService(db *gorm.DB, ext external.Service, c clock.Clock) *service {
	if c == nil {
		c = clock.Real()
	}
	return &service{
		ext:       ext,
		clock:     c,
		db:        db,
		online:    make(map[string]time.Time),
		displaced: make(map[string]*displacedEntry),
	}
}

type sessionRow struct {
	ID           SessionID `gorm:"column:id;primaryKey;autoIncrement"`
	Name         string    `gorm:"column:name"`
	Key          string    `gorm:"column:key"`
	ProjectID    *int64    `gorm:"column:project_id"`
	Directory    *string   `gorm:"column:directory"`
	RegisteredAt time.Time `gorm:"column:registered_at"`
	PeersAddress *string   `gorm:"column:peers_address"`
}

func (r sessionRow) session() Session {
	s := Session{
		ID:           r.ID,
		Name:         r.Name,
		RegisteredAt: r.RegisteredAt.UTC(),
	}
	if r.ProjectID != nil {
		s.Project = external.ProjectID(*r.ProjectID)
	}
	if r.Directory != nil {
		s.Directory = *r.Directory
	}
	if r.PeersAddress != nil {
		s.PeersAddress = *r.PeersAddress
	}
	return s
}

func errNoKey() error {
	return apperr.New(apperr.NoSessionKey, "session has no identifier; start it with the startup script")
}

func (i identity) err() error {
	switch i.State {
	case keyCurrent:
		return nil
	case keyDisplaced:
		return apperr.New(apperr.TakenOver, "the name was registered by another session; the session that took it over is now named %q. If the other session used the name by mistake, shut it down first without renaming it, then have this session explicitly take over (takeover true) and register again. If the name given differs from this session's original name, the other session has been renamed; after shutting it down, switch back with session.rename using from and takeover, with from set to this name.", i.Session.Name)
	default:
		return apperr.New(apperr.NotRegistered, "register first")
	}
}

func (s *service) identify(tx *gorm.DB, key string) (identity, error) {
	rows := make([]sessionRow, 0, 1)
	if err := tx.Table("sessions").Where("\"key\" = ?", key).Limit(1).Find(&rows).Error; err != nil {
		return identity{}, apperr.Wrap(apperr.Internal, err, "")
	}
	if len(rows) > 0 {
		return identity{State: keyCurrent, Session: rows[0].session()}, nil
	}

	displaced := make([]sessionRow, 0, 1)
	if err := tx.Table("displaced_keys AS d").
		Select("s.*").
		Joins("JOIN sessions AS s ON s.id = d.session_id").
		Where("d.\"key\" = ?", key).
		Limit(1).
		Find(&displaced).Error; err != nil {
		return identity{}, apperr.Wrap(apperr.Internal, err, "")
	}
	if len(displaced) > 0 {
		return identity{State: keyDisplaced, Session: displaced[0].session()}, nil
	}
	return identity{State: keyFresh}, nil
}

// peersTopic reads the optional peers service's dedicated topic once after a
// successful write transaction. A nil source means peers is not assembled.
func (s *service) peersTopic() string {
	if s.topicSource == nil {
		return ""
	}
	return s.topicSource.Topic()
}

func (s *service) noteCall(key string) {
	if key == "" {
		return
	}
	at := s.clock.Now()
	s.mu.Lock()
	if s.online == nil {
		s.online = make(map[string]time.Time)
	}
	s.online[key] = at
	s.mu.Unlock()
}

func (s *service) lastCall(key string) (time.Time, bool) {
	if key == "" {
		return time.Time{}, false
	}
	s.mu.Lock()
	at, ok := s.online[key]
	s.mu.Unlock()
	if !ok {
		return time.Time{}, false
	}
	return at, s.clock.Now().Sub(at) < onlineWindow
}

func (s *service) forgetCall(key string) {
	if key == "" {
		return
	}
	s.mu.Lock()
	delete(s.online, key)
	s.mu.Unlock()
}

// Require returns the caller for the current request. It does not cache
// session lookups between calls.
func (s *service) Require(ctx context.Context, tx *gorm.DB) (Caller, error) {
	c := callFrom(ctx)
	key := c.key()
	if key == "" {
		return Caller{}, errNoKey()
	}
	id, err := s.identify(tx, key)
	if err != nil {
		return Caller{}, err
	}
	if err := id.err(); err != nil {
		return Caller{}, err
	}

	projectName := ""
	if id.Session.Project != 0 {
		project, err := s.ext.Get(tx, id.Session.Project)
		if err != nil {
			return Caller{}, err
		}
		projectName = project.Name
	}
	c.noteSession(id.Session.Name, projectName)
	return Caller{Session: id.Session, Key: key}, nil
}

// ProjectOf returns the explicit project when given, otherwise the caller's
// default project.
func (s *service) ProjectOf(ctx context.Context, tx *gorm.DB, explicit string) (external.Project, error) {
	c := callFrom(ctx)
	if explicit != "" {
		project, err := s.ext.Find(tx, explicit)
		if err != nil {
			return external.Project{}, err
		}
		c.noteProject(project.Name)
		return project, nil
	}

	key := c.key()
	if key == "" {
		return external.Project{}, errNoKey()
	}
	id, err := s.identify(tx, key)
	if err != nil {
		return external.Project{}, err
	}
	if stateErr := id.err(); stateErr != nil {
		return external.Project{}, stateErr
	}
	if id.Session.Project == 0 {
		return external.Project{}, apperr.New(apperr.InvalidArgument, "session was registered without a project; this call must specify project")
	}
	project, err := s.ext.Get(tx, id.Session.Project)
	if err != nil {
		return external.Project{}, err
	}
	c.noteProject(project.Name)
	return project, nil
}

// ByName looks up a session by its exact, case-sensitive name.
func (s *service) ByName(tx *gorm.DB, name string) (Session, error) {
	rows := make([]sessionRow, 0, 1)
	if err := tx.Table("sessions").Where("name = ?", name).Limit(1).Find(&rows).Error; err != nil {
		return Session{}, apperr.Wrap(apperr.Internal, err, "")
	}
	if len(rows) > 0 {
		return rows[0].session(), nil
	}
	var names []string
	if err := tx.Table("sessions").Order("name").Pluck("name", &names).Error; err != nil {
		return Session{}, apperr.Wrap(apperr.Internal, err, "")
	}
	if len(names) == 0 {
		return Session{}, apperr.New(apperr.UnknownSession, "session has never been registered")
	}
	return Session{}, apperr.New(apperr.UnknownSession, "no such session; existing names: %s", strings.Join(names, ", "))
}

// Names returns the current names for the existing nonzero session IDs.
func (s *service) Names(tx *gorm.DB, ids []SessionID) (map[SessionID]string, error) {
	unique := make([]SessionID, 0, len(ids))
	seen := make(map[SessionID]struct{}, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	out := make(map[SessionID]string, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	raw := make([]int64, len(unique))
	for i, id := range unique {
		raw[i] = int64(id)
	}
	rows := make([]sessionRow, 0, len(unique))
	if err := tx.Table("sessions").Select("id, name").Where("id IN ?", raw).Find(&rows).Error; err != nil {
		return nil, apperr.Wrap(apperr.Internal, err, "")
	}
	for _, row := range rows {
		out[row.ID] = row.Name
	}
	return out, nil
}

// All returns every session ordered by name bytes.
func (s *service) All(tx *gorm.DB) ([]Session, error) {
	rows := make([]sessionRow, 0)
	if err := tx.Table("sessions").Order("name").Find(&rows).Error; err != nil {
		return nil, apperr.Wrap(apperr.Internal, err, "")
	}
	out := make([]Session, len(rows))
	for i, row := range rows {
		out[i] = row.session()
	}
	return out, nil
}

// ByKey returns the session that owns key or previously owned it. It does not
// change the last successful call time.
func (s *service) ByKey(tx *gorm.DB, key string) (SessionID, bool, error) {
	id, err := s.identify(tx, key)
	if err != nil {
		return 0, false, err
	}
	switch id.State {
	case keyCurrent, keyDisplaced:
		return id.Session.ID, true, nil
	default:
		return 0, false, nil
	}
}

// PeersAddress returns the saved peers address for id, or the empty string
// when none is saved.
func (s *service) PeersAddress(tx *gorm.DB, id SessionID) (string, error) {
	rows := make([]sessionRow, 0, 1)
	if err := tx.Table("sessions").Select("id, peers_address").Where("id = ?", int64(id)).Limit(1).Find(&rows).Error; err != nil {
		return "", apperr.Wrap(apperr.Internal, err, "")
	}
	if len(rows) == 0 {
		return "", apperr.New(apperr.UnknownSession, "no session with ID %d", id)
	}
	if rows[0].PeersAddress == nil {
		return "", nil
	}
	return *rows[0].PeersAddress, nil
}

// PeersAddresses returns every saved non-empty peers address keyed by session ID.
func (s *service) PeersAddresses(tx *gorm.DB) (map[SessionID]string, error) {
	rows := make([]sessionRow, 0)
	if err := tx.Table("sessions").
		Select("id, peers_address").
		Where("peers_address IS NOT NULL AND peers_address <> ''").
		Order("id").
		Find(&rows).Error; err != nil {
		return nil, apperr.Wrap(apperr.Internal, err, "")
	}
	out := make(map[SessionID]string, len(rows))
	for _, row := range rows {
		if row.PeersAddress == nil || *row.PeersAddress == "" {
			continue
		}
		out[row.ID] = *row.PeersAddress
	}
	return out, nil
}
