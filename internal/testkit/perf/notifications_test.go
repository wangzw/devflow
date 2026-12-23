package perf

import (
	"testing"

	"github.com/wangzw/devflow/internal/testkit"
)

func sessionNotifications(t *testing.T, session *testkit.FakeSession) []testkit.Notification {
	t.Helper()
	var all []testkit.Notification
	after := int64(0)
	for {
		page := session.Notifications(after)
		all = append(all, page.Notifications...)
		if !page.More {
			return all
		}
		if page.Last <= after {
			t.Fatalf("perf: notify.events pagination did not advance past %d", after)
		}
		after = page.Last
	}
}
