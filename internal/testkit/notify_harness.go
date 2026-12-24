package testkit

import (
	"context"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/notify"
)

// ReadStates reads the notification read state of every session in a read-only
// transaction on the Harness database and returns the result from the running
// notify service. The returned order is not guaranteed; correlate by Session.
func (h *Harness) ReadStates() []notify.ReadState {
	h.t.Helper()
	svc := Resolve[notify.Service](h)
	if svc == nil {
		return nil
	}
	var states []notify.ReadState
	err := dbtx.Read(context.Background(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		states, readErr = svc.ReadStates(tx)
		return readErr
	})
	if err != nil {
		h.t.Fatalf("testkit: reading notify read states: %v", err)
		return nil
	}
	return states
}
