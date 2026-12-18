package session

import (
	"context"
	"testing"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func TestServiceByKeyCurrentDisplacedAndUnknown(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	first := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1"})
	second := insertSession(t, f.db, sessionSeed{name: "engineer-2", key: "key-2"})
	insertDisplacedKey(t, f.db, "old-key", first, f.clock.Now())

	cases := []struct {
		key   string
		want  SessionID
		found bool
	}{
		{key: "key-1", want: first, found: true},
		{key: "old-key", want: first, found: true},
		{key: "key-2", want: second, found: true},
		{key: "missing-key", want: 0, found: false},
	}
	for _, tc := range cases {
		var got SessionID
		var found bool
		var queryErr error
		err := dbtx.Read(context.Background(), f.db, func(tx *gorm.DB) error {
			got, found, queryErr = f.svc.ByKey(tx, tc.key)
			return queryErr
		})
		if err != nil {
			t.Fatalf("ByKey(%q): %v", tc.key, err)
		}
		if got != tc.want || found != tc.found {
			t.Fatalf("ByKey(%q) = (%d, %v), want (%d, %v)", tc.key, got, found, tc.want, tc.found)
		}
		if at, online := f.svc.lastCall(tc.key); !at.IsZero() || online {
			t.Fatalf("ByKey(%q) changed lastCall to (%v, %v)", tc.key, at, online)
		}
	}
}

func TestServiceByKeyQueryFailure(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	empty := dbtest.Open(t)
	id, found, err := f.svc.ByKey(empty, "key-1")
	requireAppError(t, err, apperr.Internal)
	if id != 0 || found {
		t.Fatalf("ByKey after query failure = (%d, %v), want (0, false)", id, found)
	}
}

func TestServiceByKeyAfterRenameAndTakeover(t *testing.T) {
	t.Parallel()
	f := newClaimFixture(t, claimTestStart)
	ctx := context.Background()

	lookup := func(key string) (SessionID, bool) {
		t.Helper()
		var id SessionID
		var found bool
		err := dbtx.Read(ctx, f.db, func(tx *gorm.DB) error {
			var queryErr error
			id, found, queryErr = f.svc.ByKey(tx, key)
			return queryErr
		})
		if err != nil {
			t.Fatalf("ByKey(%q): %v", key, err)
		}
		return id, found
	}

	registered, err := commitRegister(ctx, f.svc, "engineer-1", claim{Key: "k1"})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	id := registered.Session.ID
	if got, found := lookup("k1"); got != id || !found {
		t.Fatalf("ByKey(k1) after register = (%d, %v), want (%d, true)", got, found, id)
	}

	if _, err = commitRename(ctx, f.svc, "engineer-2", "", claim{Key: "k1"}); err != nil {
		t.Fatalf("rename current: %v", err)
	}
	if got, found := lookup("k1"); got != id || !found {
		t.Fatalf("ByKey(k1) after rename = (%d, %v), want (%d, true)", got, found, id)
	}

	if _, err = commitRename(ctx, f.svc, "engineer-3", "engineer-2", claim{Key: "k2", Takeover: true}); err != nil {
		t.Fatalf("rename with new key: %v", err)
	}
	for _, key := range []string{"k1", "k2"} {
		if got, found := lookup(key); got != id || !found {
			t.Fatalf("ByKey(%q) after reconnect rename = (%d, %v), want (%d, true)", key, got, found, id)
		}
	}

	if _, err = commitRegister(ctx, f.svc, "engineer-3", claim{Key: "k3", Takeover: true}); err != nil {
		t.Fatalf("takeover register: %v", err)
	}
	for _, key := range []string{"k1", "k2", "k3"} {
		if got, found := lookup(key); got != id || !found {
			t.Fatalf("ByKey(%q) after takeover = (%d, %v), want (%d, true)", key, got, found, id)
		}
	}
	if got, found := lookup("k4"); got != 0 || found {
		t.Fatalf("ByKey(k4) = (%d, %v), want (0, false)", got, found)
	}
}
