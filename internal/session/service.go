package session

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/worker"
)

type keyState int

const (
	keyFresh keyState = iota
	keyCurrent
	keyDisplaced
	// keyRetired is a retired record's placeholder key, which can never become a current key again.
	keyRetired
)

type identity struct {
	State     keyState
	Session   Session
	Successor string
}

// topicSource is the private seam for the optional peers service's Topic.
type topicSource interface {
	Topic() string
}

type service struct {
	ext          external.Service
	clock        clock.Clock
	db           *gorm.DB
	topicSource  topicSource
	logger       *slog.Logger
	offlineAfter time.Duration
	presenceOn   bool
	presence     *worker.Loop

	mu        sync.Mutex
	online    map[string]time.Time
	unsaved   map[string]time.Time
	offline   map[string]offlineMark
	startedAt time.Time

	displacedMu sync.Mutex
	displaced   map[string]*displacedEntry

	// claimCommitMu must stay held from before the transaction until the post-commit
	// forgetCall returns so a delayed forget cannot clear a newer registration's call time.
	claimCommitMu sync.Mutex

	handoverMu    sync.RWMutex
	handoverSteps []HandoverStep
}

var _ Service = (*service)(nil)

const defaultNameWindow = 30 * time.Minute

func newService(db *gorm.DB, ext external.Service, c clock.Clock) *service {
	if c == nil {
		c = clock.Real()
	}
	s := &service{
		ext:          ext,
		clock:        c,
		db:           db,
		offlineAfter: defaultNameWindow,
		online:       make(map[string]time.Time),
		unsaved:      make(map[string]time.Time),
		offline:      make(map[string]offlineMark),
		displaced:    make(map[string]*displacedEntry),
	}
	s.presence = newPresenceLoop(s)
	return s
}

type sessionRow struct {
	ID           SessionID  `gorm:"column:id;primaryKey;autoIncrement"`
	Name         string     `gorm:"column:name"`
	Key          string     `gorm:"column:key"`
	ProjectID    *int64     `gorm:"column:project_id"`
	Directory    *string    `gorm:"column:directory"`
	RegisteredAt time.Time  `gorm:"column:registered_at"`
	PeersAddress *string    `gorm:"column:peers_address"`
	RetiredAt    *time.Time `gorm:"column:retired_at"`
	RetiredBy    *int64     `gorm:"column:retired_by"`
	HandedOverTo *int64     `gorm:"column:handed_over_to"`
	LastCallAt   *time.Time `gorm:"column:last_call_at"`
	OfflineSince *time.Time `gorm:"column:offline_since"`
}

func (r sessionRow) session() Session {
	s := Session{
		ID:           r.ID,
		Name:         r.Name,
		RegisteredAt: r.RegisteredAt.UTC(),
		RetiredAt:    utcOrZero(r.RetiredAt),
		RetiredBy:    sessionIDOrZero(r.RetiredBy),
		HandedOverTo: sessionIDOrZero(r.HandedOverTo),
		LastCallAt:   utcOrZero(r.LastCallAt),
		OfflineSince: utcOrZero(r.OfflineSince),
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

func utcOrZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

func sessionIDOrZero(id *int64) SessionID {
	if id == nil {
		return 0
	}
	return SessionID(*id)
}

func errNoKey() error {
	return apperr.New(apperr.NoSessionKey, "session has no identifier; start it with the startup script")
}

func (i identity) err() error {
	switch i.State {
	case keyCurrent:
		return nil
	case keyDisplaced, keyRetired:
		if !i.Session.RetiredAt.IsZero() {
			return i.retiredErr()
		}
		return apperr.New(apperr.TakenOver, "the name was registered by another session; the session that took it over is now named %q. If the other session used the name by mistake, shut it down first without renaming it, then have this session explicitly take over (takeover true) and register again. If the name given differs from this session's original name, the other session has been renamed; after shutting it down, switch back with session.rename using from and takeover, with from set to this name.", i.Session.Name)
	default:
		return apperr.New(apperr.NotRegistered, "register first")
	}
}

// retired reports whether the key belongs to a retired record: its placeholder key or any key it had before.
func (i identity) retired() bool {
	return i.State == keyRetired || (i.State == keyDisplaced && !i.Session.RetiredAt.IsZero())
}

func (i identity) retiredErr() error {
	at := clock.Local(i.Session.RetiredAt).Format(time.RFC3339)
	if i.Session.HandedOverTo == 0 {
		return apperr.New(apperr.TakenOver, "this session's record %q was retired at %s without a hand-over; no session took over its work. Stop and tell the user.", i.Session.Name, at)
	}
	successor := fmt.Sprintf("the session now named %q", i.Successor)
	if i.Successor == "" {
		successor = fmt.Sprintf("session %d", i.Session.HandedOverTo)
	}
	return apperr.New(apperr.TakenOver, "this session's record %q was retired at %s and its work was handed over to %s. Stop and tell the user.", i.Session.Name, at, successor)
}

func (s *service) identify(tx *gorm.DB, key string) (identity, error) {
	rows := make([]sessionRow, 0, 1)
	if err := tx.Table("sessions").Where("\"key\" = ?", key).Limit(1).Find(&rows).Error; err != nil {
		return identity{}, apperr.Wrap(apperr.Internal, err, "")
	}
	if len(rows) > 0 {
		if rows[0].RetiredAt != nil {
			return s.retiredIdentity(tx, keyRetired, rows[0].session())
		}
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
		if displaced[0].RetiredAt != nil {
			return s.retiredIdentity(tx, keyDisplaced, displaced[0].session())
		}
		return identity{State: keyDisplaced, Session: displaced[0].session()}, nil
	}
	return identity{State: keyFresh}, nil
}

func (s *service) retiredIdentity(tx *gorm.DB, state keyState, retired Session) (identity, error) {
	id := identity{State: state, Session: retired}
	if retired.HandedOverTo == 0 {
		return id, nil
	}
	names, err := s.Names(tx, []SessionID{retired.HandedOverTo})
	if err != nil {
		return identity{}, err
	}
	id.Successor = names[retired.HandedOverTo]
	return id, nil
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
	s.recordCall(key)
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
	return at, s.clock.Now().Sub(at) < s.offlineAfter
}

func (s *service) forgetCall(key string) {
	if key == "" {
		return
	}
	s.mu.Lock()
	delete(s.online, key)
	delete(s.unsaved, key)
	delete(s.offline, key)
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
	unique := uniqueSessionIDs(ids)
	out := make(map[SessionID]string, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	rows := make([]sessionRow, 0, len(unique))
	if err := tx.Table("sessions").Select("id, name").Where("id IN ?", rawSessionIDs(unique)).Find(&rows).Error; err != nil {
		return nil, apperr.Wrap(apperr.Internal, err, "")
	}
	for _, row := range rows {
		out[row.ID] = row.Name
	}
	return out, nil
}

func uniqueSessionIDs(ids []SessionID) []SessionID {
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
	return unique
}

func rawSessionIDs(ids []SessionID) []int64 {
	raw := make([]int64, len(ids))
	for i, id := range ids {
		raw[i] = int64(id)
	}
	return raw
}

type retirement struct {
	retired bool
	next    SessionID
}

// CurrentOf maps every nonzero ID to the session now responsible for its work.
func (s *service) CurrentOf(tx *gorm.DB, ids []SessionID) (map[SessionID]SessionID, error) {
	starts := uniqueSessionIDs(ids)
	out := make(map[SessionID]SessionID, len(starts))
	known := make(map[SessionID]retirement, len(starts))
	missing := starts
	for len(missing) > 0 {
		if err := s.loadRetirements(tx, missing, known); err != nil {
			return nil, err
		}
		next := make([]SessionID, 0)
		for _, id := range starts {
			if _, done := out[id]; done {
				continue
			}
			current, unloaded, err := followHandOvers(known, id)
			if err != nil {
				return nil, err
			}
			if unloaded != 0 {
				next = append(next, unloaded)
				continue
			}
			out[id] = current
		}
		missing = uniqueSessionIDs(next)
	}
	return out, nil
}

func (s *service) loadRetirements(tx *gorm.DB, ids []SessionID, known map[SessionID]retirement) error {
	rows := make([]sessionRow, 0, len(ids))
	if err := tx.Table("sessions").Select("id, retired_at, handed_over_to").Where("id IN ?", rawSessionIDs(ids)).Find(&rows).Error; err != nil {
		return apperr.Wrap(apperr.Internal, err, "")
	}
	for _, id := range ids {
		known[id] = retirement{}
	}
	for _, row := range rows {
		known[row.ID] = retirement{retired: row.RetiredAt != nil, next: sessionIDOrZero(row.HandedOverTo)}
	}
	return nil
}

// followHandOvers walks the hand-over chain from id through the loaded records. It returns the
// responsible session, or a nonzero unloaded ID when the chain reaches a record not loaded yet.
func followHandOvers(known map[SessionID]retirement, id SessionID) (current, unloaded SessionID, err error) {
	seen := make(map[SessionID]struct{})
	for at := id; ; {
		r, ok := known[at]
		switch {
		case !ok:
			return 0, at, nil
		case !r.retired:
			return at, 0, nil
		case r.next == 0:
			return 0, 0, nil
		}
		if _, loop := seen[at]; loop {
			return 0, 0, apperr.New(apperr.Internal, "the hand-over chain of session %d loops", id)
		}
		seen[at] = struct{}{}
		at = r.next
	}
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
	case keyCurrent, keyDisplaced, keyRetired:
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
