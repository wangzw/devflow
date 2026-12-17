package notify

import (
	"fmt"
	"sync"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

type fakeExternal struct {
	external.Service

	mu        sync.Mutex
	projects  map[external.ProjectID]external.Project
	getErr    error
	getCalls  int
	getHandle *gorm.DB
}

func (f *fakeExternal) putProject(p external.Project) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.projects == nil {
		f.projects = make(map[external.ProjectID]external.Project)
	}
	f.projects[p.ID] = p
}

func (f *fakeExternal) setGetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getErr = err
}

func (f *fakeExternal) lastGetHandle() *gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getHandle
}

func (f *fakeExternal) Get(handle *gorm.DB, id external.ProjectID) (external.Project, error) {
	f.mu.Lock()
	project, ok := f.projects[id]
	err := f.getErr
	f.getCalls++
	f.getHandle = handle
	f.mu.Unlock()
	if err != nil {
		return external.Project{}, err
	}
	if !ok {
		return external.Project{}, fmt.Errorf("fakeExternal: project %d not found", id)
	}
	return project, nil
}

type fakeSession struct {
	session.Service
}

type fakeLedger struct {
	ledger.Service

	mu        sync.Mutex
	items     map[ledger.ItemID]ledger.Item
	getErr    error
	getCalls  int
	getHandle *gorm.DB
}

func (f *fakeLedger) putItem(item ledger.Item) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.items == nil {
		f.items = make(map[ledger.ItemID]ledger.Item)
	}
	f.items[item.ID] = item
}

func (f *fakeLedger) setGetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getErr = err
}

func (f *fakeLedger) lastGetHandle() *gorm.DB {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getHandle
}

func (f *fakeLedger) Get(handle *gorm.DB, id ledger.ItemID) (ledger.Item, error) {
	f.mu.Lock()
	item, ok := f.items[id]
	err := f.getErr
	f.getCalls++
	f.getHandle = handle
	f.mu.Unlock()
	if err != nil {
		return ledger.Item{}, err
	}
	if !ok {
		return ledger.Item{}, fmt.Errorf("fakeLedger: item %d not found", id)
	}
	return item, nil
}
