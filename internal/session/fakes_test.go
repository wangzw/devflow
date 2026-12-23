package session

import (
	"context"
	"strings"
	"sync"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/peers"
)

type fakeLocateCall struct {
	Ctx context.Context
	Dir string
}

type fakeFindCall struct {
	Tx   *gorm.DB
	Name string
}

type fakeGetCall struct {
	Tx *gorm.DB
	ID external.ProjectID
}

type fakeAddCloneCall struct {
	Tx    *gorm.DB
	ID    external.ProjectID
	Clone string
}

type fakeExternal struct {
	external.Service

	mu       sync.Mutex
	projects map[external.ProjectID]external.Project
	nextID   external.ProjectID

	locateClone string
	locateName  string
	locateErr   error
	findResult  external.Project
	findErr     error
	getResult   external.Project
	getErr      error
	addCloneErr error

	locateFn   func(ctx context.Context, dir string) (clone, name string, err error)
	findFn     func(tx *gorm.DB, name string) (external.Project, error)
	getFn      func(tx *gorm.DB, id external.ProjectID) (external.Project, error)
	addCloneFn func(tx *gorm.DB, id external.ProjectID, clone string) error

	locates   []fakeLocateCall
	finds     []fakeFindCall
	gets      []fakeGetCall
	addClones []fakeAddCloneCall
}

var _ external.Service = (*fakeExternal)(nil)

func newFakeExternal() *fakeExternal {
	return &fakeExternal{projects: make(map[external.ProjectID]external.Project)}
}

func (f *fakeExternal) addProject(name string) external.Project {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	p := external.Project{ID: f.nextID, Name: name}
	f.projects[p.ID] = p
	return p
}

func (f *fakeExternal) Locate(ctx context.Context, dir string) (string, string, error) {
	f.mu.Lock()
	f.locates = append(f.locates, fakeLocateCall{Ctx: ctx, Dir: dir})
	fn := f.locateFn
	clone, name, err := f.locateClone, f.locateName, f.locateErr
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, dir)
	}
	return clone, name, err
}

func (f *fakeExternal) Find(tx *gorm.DB, name string) (external.Project, error) {
	f.mu.Lock()
	f.finds = append(f.finds, fakeFindCall{Tx: tx, Name: name})
	fn := f.findFn
	result, err := f.findResult, f.findErr
	found := false
	if fn == nil && err == nil && result == (external.Project{}) {
		for _, project := range f.projects {
			if strings.EqualFold(project.Name, name) {
				result, found = project, true
				break
			}
		}
	}
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, name)
	}
	if err != nil {
		return external.Project{}, err
	}
	if found || result != (external.Project{}) {
		return result, nil
	}
	return external.Project{}, apperr.New(apperr.UnknownProject, "project is not registered")
}

func (f *fakeExternal) Get(tx *gorm.DB, id external.ProjectID) (external.Project, error) {
	f.mu.Lock()
	f.gets = append(f.gets, fakeGetCall{Tx: tx, ID: id})
	fn := f.getFn
	result, err := f.getResult, f.getErr
	found := false
	if fn == nil && err == nil && result == (external.Project{}) {
		result, found = f.projects[id]
	}
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, id)
	}
	if err != nil {
		return external.Project{}, err
	}
	if found || result != (external.Project{}) {
		return result, nil
	}
	return external.Project{}, apperr.New(apperr.UnknownProject, "project is not registered")
}

func (f *fakeExternal) AddClone(tx *gorm.DB, id external.ProjectID, clone string) error {
	f.mu.Lock()
	f.addClones = append(f.addClones, fakeAddCloneCall{Tx: tx, ID: id, Clone: clone})
	fn := f.addCloneFn
	err := f.addCloneErr
	f.mu.Unlock()
	if fn != nil {
		return fn(tx, id, clone)
	}
	return err
}

func (f *fakeExternal) findCalls() []fakeFindCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeFindCall(nil), f.finds...)
}

func (f *fakeExternal) getCalls() []fakeGetCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeGetCall(nil), f.gets...)
}

func (f *fakeExternal) addCloneCalls() []fakeAddCloneCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeAddCloneCall(nil), f.addClones...)
}

func (f *fakeExternal) setFindErr(err error) {
	f.mu.Lock()
	f.findErr = err
	f.mu.Unlock()
}

func (f *fakeExternal) setAddCloneErr(err error) {
	f.mu.Lock()
	f.addCloneErr = err
	f.mu.Unlock()
}

func (f *fakeExternal) setAddCloneFn(fn func(tx *gorm.DB, id external.ProjectID, clone string) error) {
	f.mu.Lock()
	f.addCloneFn = fn
	f.mu.Unlock()
}

type fakeTopicSource struct {
	mu    sync.Mutex
	topic string
	calls int
	fn    func() string
}

var _ topicSource = (*fakeTopicSource)(nil)

func newFakeTopicSource(topic string) *fakeTopicSource {
	return &fakeTopicSource{topic: topic}
}

func (f *fakeTopicSource) Topic() string {
	f.mu.Lock()
	f.calls++
	fn := f.fn
	topic := f.topic
	f.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return topic
}

func (f *fakeTopicSource) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeTopicSource) setTopic(topic string) {
	f.mu.Lock()
	f.topic = topic
	f.mu.Unlock()
}

func (f *fakeTopicSource) setFunc(fn func() string) {
	f.mu.Lock()
	f.fn = fn
	f.mu.Unlock()
}

type fakePeersService struct {
	*fakeTopicSource
}

var _ peers.Service = (*fakePeersService)(nil)

func newFakePeersService(topic string) *fakePeersService {
	return &fakePeersService{fakeTopicSource: newFakeTopicSource(topic)}
}

func (f *fakePeersService) Registered() bool    { return false }
func (f *fakePeersService) OnRegistered(func()) {}
func (f *fakePeersService) Members(context.Context) ([]string, error) {
	return nil, peers.ErrNotRegistered
}

func (f *fakePeersService) Send(context.Context, string, string) error {
	return peers.ErrNotRegistered
}

type fakeDatabase struct {
	handle *gorm.DB
}

var _ db.Database = (*fakeDatabase)(nil)

func (f *fakeDatabase) DB() *gorm.DB { return f.handle }

func (f *fakeDatabase) Dialect() db.Dialect { panic("fakeDatabase.Dialect is unused") }

func (f *fakeDatabase) BlindIndex(string) string { panic("fakeDatabase.BlindIndex is unused") }

func (f *fakeDatabase) Open(context.Context, string) (*gorm.DB, error) {
	panic("fakeDatabase.Open is unused")
}
