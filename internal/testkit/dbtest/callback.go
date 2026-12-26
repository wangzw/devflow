package dbtest

import (
	"fmt"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"
)

// CallbackRegistrar is satisfied by db.Callback().<Op>() and by the result of
// .Before(name) or .After(name) on it.
type CallbackRegistrar interface {
	Register(name string, fn func(*gorm.DB)) error
}

var temporaryCallbackSeq atomic.Uint64

// TemporaryCallback registers fn on registrar and returns off, which makes the
// callback inert: the callback stays registered but no longer calls fn, and a
// call already running is not interrupted. off is safe to call more than once
// and from any goroutine; t calls it on cleanup. The registered name is name
// with a unique suffix, so a name may be used more than once. It fails t when
// registration fails.
func TemporaryCallback(t testing.TB, registrar CallbackRegistrar, name string, fn func(*gorm.DB)) (off func()) {
	t.Helper()
	var active atomic.Bool
	active.Store(true)
	unique := fmt.Sprintf("%s#%d", name, temporaryCallbackSeq.Add(1))
	if err := registrar.Register(unique, func(tx *gorm.DB) {
		if active.Load() {
			fn(tx)
		}
	}); err != nil {
		t.Fatalf("dbtest: registering callback %s: %v", name, err)
	}
	off = func() { active.Store(false) }
	t.Cleanup(off)
	return off
}
