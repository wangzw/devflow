package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/worker"
)

type serviceFixture struct {
	db    *gorm.DB
	ext   *fakeExternal
	clock *testclock.Clock
	svc   *service
}

func newServiceFixture(t *testing.T) *serviceFixture {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	ext := newFakeExternal()
	handle := dbtest.Open(t, Module(Options{Clock: clk}))
	return &serviceFixture{
		db:    handle,
		ext:   ext,
		clock: clk,
		svc:   newService(handle, ext, clk),
	}
}

type sessionSeed struct {
	name         string
	key          string
	project      external.ProjectID
	directory    string
	registeredAt time.Time
}

func insertSessionRow(t *testing.T, handle *gorm.DB, seed sessionSeed) error {
	t.Helper()
	if seed.registeredAt.IsZero() {
		seed.registeredAt = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	}
	var project any
	if seed.project != 0 {
		project = int64(seed.project)
	}
	var directory any
	if seed.directory != "" {
		directory = seed.directory
	}
	return handle.Exec(
		`INSERT INTO sessions (name, "key", project_id, directory, registered_at) VALUES (?, ?, ?, ?, ?)`,
		seed.name, seed.key, project, directory, seed.registeredAt.UTC(),
	).Error
}

func insertSession(t *testing.T, handle *gorm.DB, seed sessionSeed) SessionID {
	t.Helper()
	if err := insertSessionRow(t, handle, seed); err != nil {
		t.Fatalf("insert session %q: %v", seed.name, err)
	}
	var id SessionID
	if err := handle.Raw(`SELECT id FROM sessions WHERE "key" = ?`, seed.key).Scan(&id).Error; err != nil {
		t.Fatalf("read inserted session id: %v", err)
	}
	if id == 0 {
		t.Fatalf("inserted session %q has zero id", seed.name)
	}
	return id
}

func insertDisplacedRow(handle *gorm.DB, key string, id SessionID, at time.Time) error {
	return handle.Exec(
		`INSERT INTO displaced_keys ("key", session_id, at) VALUES (?, ?, ?)`,
		key, int64(id), at.UTC(),
	).Error
}

func insertDisplacedKey(t *testing.T, handle *gorm.DB, key string, id SessionID, at time.Time) {
	t.Helper()
	if err := insertDisplacedRow(handle, key, id, at); err != nil {
		t.Fatalf("insert displaced key %q: %v", key, err)
	}
}

func requireAppError(t *testing.T, err error, want apperr.Code, parts ...string) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %s", want)
	}
	var e *apperr.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %T = %v, want *apperr.Error", err, err)
	}
	if e.Code != want {
		t.Fatalf("code = %q, want %q (detail %q)", e.Code, want, e.Detail)
	}
	for _, part := range parts {
		if !strings.Contains(e.Detail, part) {
			t.Fatalf("detail %q does not contain %q", e.Detail, part)
		}
	}
	return e
}

func assertSession(t *testing.T, got, want Session) {
	t.Helper()
	if got.ID != want.ID || got.Name != want.Name || got.Project != want.Project || got.Directory != want.Directory || got.PeersAddress != want.PeersAddress {
		t.Fatalf("session = %+v, want %+v", got, want)
	}
	if !got.RegisteredAt.Equal(want.RegisteredAt) {
		t.Fatalf("registered_at = %v, want %v", got.RegisteredAt, want.RegisteredAt)
	}
	if got.RegisteredAt.Location() != time.UTC {
		t.Fatalf("registered_at location = %v, want UTC", got.RegisteredAt.Location())
	}
}

// TestModuleDescriptor checks the module name, requirements, provisions, migrations and lifecycle callbacks.
func TestModuleDescriptor(t *testing.T) {
	t.Parallel()
	mod := Module(Options{Clock: testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))})
	if mod.Name != ModuleName || ModuleName != "session" {
		t.Fatalf("module name = %q, want %q", mod.Name, ModuleName)
	}
	requirements := make(map[reflect.Type]core.Requirement, len(mod.Requires))
	for _, req := range mod.Requires {
		requirements[reflect.TypeOf(req.Token)] = req
	}
	wantRequirements := map[reflect.Type]bool{
		reflect.TypeOf((*db.Database)(nil)):      false,
		reflect.TypeOf((*speedhttp.Router)(nil)): false,
		reflect.TypeOf((*external.Service)(nil)): false,
		reflect.TypeOf((*peers.Service)(nil)):    true,
		reflect.TypeOf((*log.Logger)(nil)):       true,
	}
	if len(requirements) != len(wantRequirements) {
		t.Fatalf("requirements = %d, want %d", len(requirements), len(wantRequirements))
	}
	for typ, wantOptional := range wantRequirements {
		req, ok := requirements[typ]
		if !ok {
			t.Fatalf("missing requirement %v", typ)
		}
		if req.Optional != wantOptional {
			t.Fatalf("requirement %v optional = %v, want %v", typ, req.Optional, wantOptional)
		}
	}
	if len(mod.Provides) != 2 || mod.Provides[0].Token != any((*Service)(nil)) || mod.Provides[0].Exclusive ||
		mod.Provides[1].Token != any((*worker.Idler)(nil)) || mod.Provides[1].Exclusive {
		t.Fatalf("provides = %#v, want Service and worker.Idler", mod.Provides)
	}
	var migrations *db.Migrations
	for _, resource := range mod.Resources {
		if m, ok := resource.(db.Migrations); ok {
			copy := m
			migrations = &copy
		}
	}
	if migrations == nil || migrations.FS == nil {
		t.Fatal("module does not declare db.Migrations")
	}
	entries, err := fs.ReadDir(migrations.FS, "sqlite")
	if err != nil {
		t.Fatalf("read migration directory: %v", err)
	}
	migrationNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			migrationNames = append(migrationNames, entry.Name())
		}
	}
	if !slices.Equal(migrationNames, wantSessionMigrations) {
		t.Fatalf("migration files = %v, want %v", migrationNames, wantSessionMigrations)
	}
	if mod.New == nil {
		t.Fatal("module has no New")
	}
	if mod.Init == nil {
		t.Fatal("module has no Init to register the middleware")
	}
	if mod.Start == nil || mod.Stop == nil {
		t.Fatal("module has no Start and Stop for the presence work")
	}
	if mod.Migrate != nil || mod.Serve != nil || mod.Close != nil {
		t.Fatal("module declares lifecycle callbacks it must not have")
	}
}

// TestModuleNew checks that New resolves the database and external service from the registry.
func TestModuleNew(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	handle := dbtest.Open(t, Module(Options{Clock: clk}))
	ext := newFakeExternal()

	reg := core.New()
	reg.Register(core.Module{
		Name:     "test-db",
		Provides: []core.Provision{{Token: (*db.Database)(nil)}},
	})
	reg.Register(core.Module{
		Name:     "test-external",
		Provides: []core.Provision{{Token: (*external.Service)(nil)}},
	})
	reg.Supply(&fakeDatabase{handle: handle}, "test-db")
	reg.Supply(ext, "test-external")

	mod := Module(Options{Clock: clk})
	instance, err := mod.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc, ok := instance.(*service)
	if !ok || svc == nil {
		t.Fatalf("New instance = %T, want *service", instance)
	}
	if svc.db != handle || svc.ext != ext || svc.clock != clk {
		t.Fatalf("service fields = (%p, %v, %v), want injected dependencies", svc.db, svc.ext, svc.clock)
	}
	if svc.topicSource != nil {
		t.Fatalf("topicSource = %#v, want nil when peers is not assembled", svc.topicSource)
	}

	zeroClock, err := Module(Options{}).New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New with zero clock: %v", err)
	}
	if svcZero, ok := zeroClock.(*service); !ok || svcZero.clock == nil {
		t.Fatalf("New with zero clock = %T, want service with real clock", zeroClock)
	}
}

// TestModulePeerTopicOptional checks that Module resolves an optional peers
// service token and exposes its topic after commit, while a missing token still
// constructs the service and omits peers_topic.
func TestModulePeerTopicOptional(t *testing.T) {
	t.Parallel()
	const topic = "devflow-0123456789abcdef"
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	ext := newFakeExternal()

	newRegistry := func(handle *gorm.DB, peerService *fakePeersService) *core.Registry {
		reg := core.New()
		reg.Register(core.Module{
			Name:     "test-db",
			Provides: []core.Provision{{Token: (*db.Database)(nil)}},
		})
		reg.Register(core.Module{
			Name:     "test-external",
			Provides: []core.Provision{{Token: (*external.Service)(nil)}},
		})
		reg.Supply(&fakeDatabase{handle: handle}, "test-db")
		reg.Supply(ext, "test-external")
		if peerService != nil {
			reg.Register(core.Module{
				Name:     "test-peers",
				Provides: []core.Provision{{Token: (*peers.Service)(nil)}},
			})
			reg.Supply(peerService, "test-peers")
		}
		return reg
	}

	requireTopic := func(t *testing.T, out sessionResponse, want string) {
		t.Helper()
		if out.PeersTopic == nil || *out.PeersTopic != want {
			t.Fatalf("peers_topic = %v, want %q", out.PeersTopic, want)
		}
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got, ok := fields["peers_topic"]; !ok || string(got) != `"`+want+`"` {
			t.Fatalf("response JSON %s peers_topic = %s, want %q", raw, got, want)
		}
	}

	t.Run("peer service token resolved", func(t *testing.T) {
		handle := dbtest.Open(t, Module(Options{Clock: clk}))
		peerService := newFakePeersService(topic)
		reg := newRegistry(handle, peerService)
		instance, err := Module(Options{Clock: clk}).New(context.Background(), reg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		svc, ok := instance.(*service)
		if !ok || svc == nil {
			t.Fatalf("New instance = %T, want *service", instance)
		}
		if svc.topicSource != peerService {
			t.Fatalf("topicSource = %#v, want injected peers service", svc.topicSource)
		}

		ctx, _ := withCall(context.Background(), "key-peer-1")
		out, err := svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1"})
		if err != nil {
			t.Fatalf("handleRegister: %v", err)
		}
		requireTopic(t, out, topic)
		if peerService.callCount() != 1 {
			t.Fatalf("Topic calls after register = %d, want 1", peerService.callCount())
		}

		ctx, _ = withCall(context.Background(), "key-peer-1")
		out, err = svc.handleRename(ctx, sessionRenameRequest{To: "engineer-9"})
		if err != nil {
			t.Fatalf("handleRename: %v", err)
		}
		requireTopic(t, out, topic)
		if peerService.callCount() != 2 {
			t.Fatalf("Topic calls after rename = %d, want 2", peerService.callCount())
		}
	})

	t.Run("missing peer service token", func(t *testing.T) {
		handle := dbtest.Open(t, Module(Options{Clock: clk}))
		reg := newRegistry(handle, nil)
		instance, err := Module(Options{Clock: clk}).New(context.Background(), reg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		svc, ok := instance.(*service)
		if !ok || svc == nil {
			t.Fatalf("New instance = %T, want *service", instance)
		}
		if svc.topicSource != nil {
			t.Fatalf("topicSource = %#v, want nil without peers token", svc.topicSource)
		}

		ctx, _ := withCall(context.Background(), "key-peer-1")
		out, err := svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1"})
		if err != nil {
			t.Fatalf("handleRegister: %v", err)
		}
		requireResponsePeersTopicAbsent(t, out)

		ctx, _ = withCall(context.Background(), "key-peer-1")
		out, err = svc.handleRename(ctx, sessionRenameRequest{To: "engineer-9"})
		if err != nil {
			t.Fatalf("handleRename: %v", err)
		}
		requireResponsePeersTopicAbsent(t, out)
	})
}

func requireResponsePeersTopicAbsent(t *testing.T, out sessionResponse) {
	t.Helper()
	if out.PeersTopic != nil {
		t.Fatalf("peers_topic = %q, want omitted", *out.PeersTopic)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if _, ok := fields["peers_topic"]; ok {
		t.Fatalf("response JSON %s contains peers_topic, want omitted", raw)
	}
}

// TestPeersTopicRegister checks that a committed registration reads Topic once
// outside the transaction and includes valid non-empty topics unchanged.
func TestPeersTopicRegister(t *testing.T) {
	t.Parallel()
	const topic = "devflow-0123456789abcdef"

	t.Run("reads topic once after commit", func(t *testing.T) {
		f := newServiceFixture(t)
		src := newFakeTopicSource(topic)
		var (
			seen      Session
			seenErr   error
			seenCalls int
		)
		src.setFunc(func() string {
			seenCalls++
			seen, seenErr = f.svc.ByName(f.db, "engineer-1")
			return topic
		})
		f.svc.topicSource = src
		ctx, _ := withCall(context.Background(), "key-1")

		out, err := f.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1", PeersAddress: "peer address"})
		if err != nil {
			t.Fatalf("handleRegister: %v", err)
		}
		if out.PeersTopic == nil || *out.PeersTopic != topic {
			t.Fatalf("peers_topic = %v, want %q", out.PeersTopic, topic)
		}
		if src.callCount() != 1 || seenCalls != 1 {
			t.Fatalf("Topic calls = %d (callback %d), want 1", src.callCount(), seenCalls)
		}
		if seenErr != nil {
			t.Fatalf("Topic callback read committed session: %v", seenErr)
		}
		if seen.Name != "engineer-1" {
			t.Fatalf("topic callback saw session name %q, want engineer-1", seen.Name)
		}
		saved, err := f.svc.ByName(f.db, "engineer-1")
		if err != nil {
			t.Fatalf("ByName: %v", err)
		}
		if saved.PeersAddress != seen.PeersAddress {
			t.Fatalf("saved peers_address = %q, callback saw %q", saved.PeersAddress, seen.PeersAddress)
		}
	})

	t.Run("topic read does not change saved state", func(t *testing.T) {
		baseline := newServiceFixture(t)
		ctx, _ := withCall(context.Background(), "key-1")
		if _, err := baseline.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1", PeersAddress: "peer address"}); err != nil {
			t.Fatalf("baseline handleRegister: %v", err)
		}
		withTopic := newServiceFixture(t)
		src := newFakeTopicSource(topic)
		withTopic.svc.topicSource = src
		ctx, _ = withCall(context.Background(), "key-1")
		if _, err := withTopic.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1", PeersAddress: "peer address"}); err != nil {
			t.Fatalf("handleRegister with topic: %v", err)
		}
		if src.callCount() != 1 {
			t.Fatalf("Topic calls = %d, want 1", src.callCount())
		}
		if got, want := dbtest.Dump(t, withTopic.db), dbtest.Dump(t, baseline.db); got != want {
			t.Fatalf("saved state changed by Topic read\nwith topic:\n%s\nwithout topic:\n%s", got, want)
		}
	})

	t.Run("empty topic omitted", func(t *testing.T) {
		f := newServiceFixture(t)
		src := newFakeTopicSource("")
		f.svc.topicSource = src
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1"})
		if err != nil {
			t.Fatalf("handleRegister: %v", err)
		}
		requireResponsePeersTopicAbsent(t, out)
		if src.callCount() != 1 {
			t.Fatalf("Topic calls = %d, want 1", src.callCount())
		}
	})

	t.Run("nil topic source omitted", func(t *testing.T) {
		f := newServiceFixture(t)
		if f.svc.topicSource != nil {
			t.Fatalf("fixture topicSource = %#v, want nil", f.svc.topicSource)
		}
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1"})
		if err != nil {
			t.Fatalf("handleRegister: %v", err)
		}
		requireResponsePeersTopicAbsent(t, out)
	})

	t.Run("invalid topic omitted", func(t *testing.T) {
		f := newServiceFixture(t)
		src := newFakeTopicSource("bad\ntopic")
		f.svc.topicSource = src
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1"})
		if err != nil {
			t.Fatalf("handleRegister: %v", err)
		}
		requireResponsePeersTopicAbsent(t, out)
		if src.callCount() != 1 {
			t.Fatalf("Topic calls = %d, want 1", src.callCount())
		}
	})
}

// TestPeersTopicRename checks that a committed rename reads Topic once and
// includes valid non-empty topics unchanged.
func TestPeersTopicRename(t *testing.T) {
	t.Parallel()
	const topic = "devflow-fedcba9876543210"
	seedAt := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

	t.Run("reads topic once after commit", func(t *testing.T) {
		f := newServiceFixture(t)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", registeredAt: seedAt})
		src := newFakeTopicSource(topic)
		var seen Session
		var seenErr error
		src.setFunc(func() string {
			seen, seenErr = f.svc.ByName(f.db, "engineer-9")
			return topic
		})
		f.svc.topicSource = src
		ctx, _ := withCall(context.Background(), "key-1")

		out, err := f.svc.handleRename(ctx, sessionRenameRequest{To: "engineer-9", PeersAddress: "new address"})
		if err != nil {
			t.Fatalf("handleRename: %v", err)
		}
		if out.PeersTopic == nil || *out.PeersTopic != topic {
			t.Fatalf("peers_topic = %v, want %q", out.PeersTopic, topic)
		}
		if src.callCount() != 1 {
			t.Fatalf("Topic calls = %d, want 1", src.callCount())
		}
		if seenErr != nil {
			t.Fatalf("Topic callback read committed session: %v", seenErr)
		}
		if seen.Name != "engineer-9" {
			t.Fatalf("topic callback saw session name %q, want engineer-9", seen.Name)
		}
		saved, err := f.svc.ByName(f.db, "engineer-9")
		if err != nil {
			t.Fatalf("ByName: %v", err)
		}
		if saved.PeersAddress != seen.PeersAddress {
			t.Fatalf("saved peers_address = %q, callback saw %q", saved.PeersAddress, seen.PeersAddress)
		}
	})

	t.Run("no-op rename reads topic once", func(t *testing.T) {
		f := newServiceFixture(t)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", registeredAt: seedAt})
		src := newFakeTopicSource(topic)
		f.svc.topicSource = src
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRename(ctx, sessionRenameRequest{To: "engineer-1"})
		if err != nil {
			t.Fatalf("handleRename: %v", err)
		}
		if out.PeersTopic == nil || *out.PeersTopic != topic {
			t.Fatalf("peers_topic = %v, want %q", out.PeersTopic, topic)
		}
		if src.callCount() != 1 {
			t.Fatalf("Topic calls = %d, want 1", src.callCount())
		}
	})

	t.Run("empty topic omitted", func(t *testing.T) {
		f := newServiceFixture(t)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", registeredAt: seedAt})
		src := newFakeTopicSource("")
		f.svc.topicSource = src
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRename(ctx, sessionRenameRequest{To: "engineer-9"})
		if err != nil {
			t.Fatalf("handleRename: %v", err)
		}
		requireResponsePeersTopicAbsent(t, out)
		if src.callCount() != 1 {
			t.Fatalf("Topic calls = %d, want 1", src.callCount())
		}
	})

	t.Run("nil topic source omitted", func(t *testing.T) {
		f := newServiceFixture(t)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", registeredAt: seedAt})
		if f.svc.topicSource != nil {
			t.Fatalf("fixture topicSource = %#v, want nil", f.svc.topicSource)
		}
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRename(ctx, sessionRenameRequest{To: "engineer-9"})
		if err != nil {
			t.Fatalf("handleRename: %v", err)
		}
		requireResponsePeersTopicAbsent(t, out)
	})
}

// TestPeersTopicFailures checks that failed register and rename calls do not
// read Topic and return no peers_topic.
func TestPeersTopicFailures(t *testing.T) {
	t.Parallel()
	seedAt := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

	t.Run("register validation failure", func(t *testing.T) {
		f := newServiceFixture(t)
		src := newFakeTopicSource("devflow-0123456789abcdef")
		f.svc.topicSource = src
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1", PeersAddress: "bad\naddress"})
		requireAppError(t, err, apperr.InvalidArgument, "peers_address")
		requireResponsePeersTopicAbsent(t, out)
		if src.callCount() != 0 {
			t.Fatalf("Topic calls = %d, want 0", src.callCount())
		}
	})

	t.Run("register missing key", func(t *testing.T) {
		f := newServiceFixture(t)
		src := newFakeTopicSource("devflow-0123456789abcdef")
		f.svc.topicSource = src
		out, err := f.svc.handleRegister(context.Background(), sessionRegisterRequest{Name: "engineer-1"})
		requireAppError(t, err, apperr.NoSessionKey)
		requireResponsePeersTopicAbsent(t, out)
		if src.callCount() != 0 {
			t.Fatalf("Topic calls = %d, want 0", src.callCount())
		}
	})

	t.Run("register locate failure", func(t *testing.T) {
		f := newServiceFixture(t)
		src := newFakeTopicSource("devflow-0123456789abcdef")
		f.svc.topicSource = src
		f.ext.locateErr = errors.New("locate failed")
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1", Directory: "/tmp/x", Project: "acme/app"})
		if err == nil {
			t.Fatal("handleRegister error = nil, want locate failure")
		}
		requireResponsePeersTopicAbsent(t, out)
		if src.callCount() != 0 {
			t.Fatalf("Topic calls = %d, want 0", src.callCount())
		}
	})

	t.Run("register transaction failure", func(t *testing.T) {
		f, fault := newFaultFixture(t, claimTestStart)
		src := newFakeTopicSource("devflow-0123456789abcdef")
		f.svc.topicSource = src
		fault.Arm(1)
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRegister(ctx, sessionRegisterRequest{Name: "engineer-1", PeersAddress: "peer address"})
		if err == nil {
			t.Fatal("handleRegister error = nil, want transaction failure")
		}
		if !fault.Fired() {
			t.Fatal("write fault did not fire")
		}
		requireResponsePeersTopicAbsent(t, out)
		if src.callCount() != 0 {
			t.Fatalf("Topic calls = %d, want 0", src.callCount())
		}
	})

	t.Run("rename validation failure", func(t *testing.T) {
		f := newServiceFixture(t)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", registeredAt: seedAt})
		src := newFakeTopicSource("devflow-0123456789abcdef")
		f.svc.topicSource = src
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRename(ctx, sessionRenameRequest{To: "engineer-9", Directory: "/tmp/x", Project: "acme/app"})
		requireAppError(t, err, apperr.InvalidArgument, "from")
		requireResponsePeersTopicAbsent(t, out)
		if src.callCount() != 0 {
			t.Fatalf("Topic calls = %d, want 0", src.callCount())
		}
	})

	t.Run("rename missing key", func(t *testing.T) {
		f := newServiceFixture(t)
		src := newFakeTopicSource("devflow-0123456789abcdef")
		f.svc.topicSource = src
		out, err := f.svc.handleRename(context.Background(), sessionRenameRequest{To: "engineer-9"})
		requireAppError(t, err, apperr.NoSessionKey)
		requireResponsePeersTopicAbsent(t, out)
		if src.callCount() != 0 {
			t.Fatalf("Topic calls = %d, want 0", src.callCount())
		}
	})

	t.Run("rename state failure", func(t *testing.T) {
		f := newServiceFixture(t)
		src := newFakeTopicSource("devflow-0123456789abcdef")
		f.svc.topicSource = src
		ctx, _ := withCall(context.Background(), "fresh-key")
		out, err := f.svc.handleRename(ctx, sessionRenameRequest{To: "engineer-9"})
		requireAppError(t, err, apperr.NotRegistered, "register first")
		requireResponsePeersTopicAbsent(t, out)
		if src.callCount() != 0 {
			t.Fatalf("Topic calls = %d, want 0", src.callCount())
		}
	})

	t.Run("rename transaction failure", func(t *testing.T) {
		f, fault := newFaultFixture(t, claimTestStart)
		insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", registeredAt: seedAt})
		src := newFakeTopicSource("devflow-0123456789abcdef")
		f.svc.topicSource = src
		fault.Arm(1)
		ctx, _ := withCall(context.Background(), "key-1")
		out, err := f.svc.handleRename(ctx, sessionRenameRequest{To: "engineer-9", PeersAddress: "peer address"})
		if err == nil {
			t.Fatal("handleRename error = nil, want transaction failure")
		}
		if !fault.Fired() {
			t.Fatal("write fault did not fire")
		}
		requireResponsePeersTopicAbsent(t, out)
		if src.callCount() != 0 {
			t.Fatalf("Topic calls = %d, want 0", src.callCount())
		}
	})
}

var wantSessionColumns = map[string]string{
	"id":             "INTEGER",
	"name":           "TEXT",
	"key":            "TEXT",
	"project_id":     "INTEGER",
	"directory":      "TEXT",
	"registered_at":  "DATETIME",
	"peers_address":  "TEXT",
	"retired_at":     "DATETIME",
	"retired_by":     "INTEGER",
	"handed_over_to": "INTEGER",
	"last_call_at":   "DATETIME",
	"offline_since":  "DATETIME",
}

var wantSessionMigrations = []string{"0001_sessions.sql", "0002_sessions_peers_address.sql", "0003_sessions_retire_presence.sql"}

type pragmaColumn struct {
	Name string `gorm:"column:name"`
	Type string `gorm:"column:type"`
}

func tableColumns(t *testing.T, handle *gorm.DB, table string) map[string]string {
	t.Helper()
	var columns []pragmaColumn
	if err := handle.Raw("PRAGMA table_info(" + table + ")").Scan(&columns).Error; err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	out := make(map[string]string, len(columns))
	for _, column := range columns {
		out[column.Name] = column.Type
	}
	return out
}

// TestModuleTables checks both tables, their schema, constraints and AUTOINCREMENT behavior.
func TestModuleTables(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	handle := dbtest.Open(t, Module(Options{Clock: clk}))

	var tables []string
	if err := handle.Raw(`SELECT name FROM sqlite_master WHERE type = 'table' AND name IN ('sessions', 'displaced_keys') ORDER BY name`).Scan(&tables).Error; err != nil {
		t.Fatalf("list tables: %v", err)
	}
	if !slices.Equal(tables, []string{"displaced_keys", "sessions"}) {
		t.Fatalf("tables = %v, want displaced_keys and sessions", tables)
	}

	if got := tableColumns(t, handle, "sessions"); !reflect.DeepEqual(got, wantSessionColumns) {
		t.Fatalf("sessions columns = %v, want %v", got, wantSessionColumns)
	}
	wantDisplacedColumns := map[string]string{
		"key":        "TEXT",
		"session_id": "INTEGER",
		"at":         "DATETIME",
	}
	if got := tableColumns(t, handle, "displaced_keys"); !reflect.DeepEqual(got, wantDisplacedColumns) {
		t.Fatalf("displaced_keys columns = %v, want %v", got, wantDisplacedColumns)
	}

	first := insertSession(t, handle, sessionSeed{name: "auto-1", key: "auto-k1"})
	second := insertSession(t, handle, sessionSeed{name: "auto-2", key: "auto-k2"})
	if err := handle.Exec(`DELETE FROM sessions WHERE id = ?`, int64(second)).Error; err != nil {
		t.Fatalf("delete latest session: %v", err)
	}
	third := insertSession(t, handle, sessionSeed{name: "auto-3", key: "auto-k3"})
	if third <= second {
		t.Fatalf("new id = %d, want greater than deleted id %d", third, second)
	}

	var nulls struct {
		ProjectNull int `gorm:"column:project_null"`
		DirNull     int `gorm:"column:dir_null"`
		PeersNull   int `gorm:"column:peers_null"`
	}
	if err := handle.Raw(`SELECT project_id IS NULL AS project_null, directory IS NULL AS dir_null, peers_address IS NULL AS peers_null FROM sessions WHERE id = ?`, int64(first)).Scan(&nulls).Error; err != nil {
		t.Fatalf("read null columns: %v", err)
	}
	if nulls.ProjectNull != 1 || nulls.DirNull != 1 || nulls.PeersNull != 1 {
		t.Fatalf("null flags = (%d, %d, %d), want (1, 1, 1)", nulls.ProjectNull, nulls.DirNull, nulls.PeersNull)
	}

	if err := insertSessionRow(t, handle, sessionSeed{name: "auto-1", key: "unique-k1"}); err == nil {
		t.Fatal("duplicate session name was accepted")
	}
	if err := insertSessionRow(t, handle, sessionSeed{name: "unique-n1", key: "auto-k1"}); err == nil {
		t.Fatal("duplicate session key was accepted")
	}

	insertDisplacedKey(t, handle, "displaced-k1", first, clk.Now())
	if err := insertDisplacedRow(handle, "displaced-k1", first, clk.Now()); err == nil {
		t.Fatal("duplicate displaced key was accepted")
	}
	if err := insertDisplacedRow(handle, "displaced-k2", first+1000, clk.Now()); err == nil {
		t.Fatal("displaced key with missing session was accepted")
	}
}

type sessionColumnInfo struct {
	Name    string `gorm:"column:name"`
	Type    string `gorm:"column:type"`
	NotNull int    `gorm:"column:notnull"`
}

func sessionTableColumnInfo(t *testing.T, handle *gorm.DB, table string) []sessionColumnInfo {
	t.Helper()
	var columns []sessionColumnInfo
	if err := handle.Raw("PRAGMA table_info(" + table + ")").Scan(&columns).Error; err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	return columns
}

func sessionAppliedMigrations(t *testing.T, handle *gorm.DB) []string {
	t.Helper()
	var applied []struct {
		File string `gorm:"column:file"`
	}
	if err := handle.Raw(`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, ModuleName).Scan(&applied).Error; err != nil {
		t.Fatalf("read applied migrations: %v", err)
	}
	out := make([]string, len(applied))
	for i, row := range applied {
		out[i] = row.File
	}
	return out
}

func openSessionMigrationsAt(t *testing.T, path string, mod core.Module) (*gorm.DB, func()) {
	t.Helper()
	reg := core.New()
	reg.Register(sqlite.Module())
	reg.Register(config.Module())
	reg.Register(mod)
	declarations := []core.Declaration{{Name: mod.Name, AllResources: true}}
	reg.Supply(dbtest.ConfigReader(t, dbtx.DSN(path)), config.ModuleName)

	opened := make(chan *gorm.DB, 1)
	finished := make(chan error, 1)
	release := make(chan struct{})
	go func() {
		finished <- reg.Drive(t.Context(), core.Drive{
			Depth:         core.StageMigrate,
			Participants:  []string{sqlite.ModuleName},
			DeclaringOnly: declarations,
			Action: func(_ context.Context, r *core.Registry) error {
				database, err := core.Resolve[db.Database](r)
				if err != nil {
					return err
				}
				opened <- database.DB()
				<-release
				return nil
			},
		})
	}()

	select {
	case handle := <-opened:
		var once sync.Once
		closePool := func() {
			once.Do(func() {
				close(release)
				if err := <-finished; err != nil {
					t.Errorf("%v", err)
				}
			})
		}
		t.Cleanup(closePool)
		return handle, closePool
	case err := <-finished:
		t.Fatalf("%v", err)
		return nil, nil
	}
}

// TestSessionPeersMigration checks the new peers_address column on a fresh database
// and when upgrading a database that only has 0001_sessions.sql.
func TestSessionPeersMigration(t *testing.T) {
	t.Parallel()
	wantMigrations := wantSessionMigrations
	wantColumns := wantSessionColumns

	t.Run("fresh database", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		handle, closeDB := openSessionMigrationsAt(t, path, Module(Options{}))
		if got := sessionAppliedMigrations(t, handle); !slices.Equal(got, wantMigrations) {
			t.Fatalf("applied migrations = %v, want %v", got, wantMigrations)
		}
		if got := tableColumns(t, handle, "sessions"); !reflect.DeepEqual(got, wantColumns) {
			t.Fatalf("sessions columns = %v, want %v", got, wantColumns)
		}
		peersColumn := false
		for _, column := range sessionTableColumnInfo(t, handle, "sessions") {
			if column.Name == "peers_address" {
				peersColumn = true
				if column.Type != "TEXT" || column.NotNull != 0 {
					t.Fatalf("peers_address column = %+v, want nullable TEXT", column)
				}
			}
		}
		if !peersColumn {
			t.Fatal("sessions has no peers_address column")
		}
		closeDB()

		reopened, _ := openSessionMigrationsAt(t, path, Module(Options{}))
		if got := sessionAppliedMigrations(t, reopened); !slices.Equal(got, wantMigrations) {
			t.Fatalf("applied migrations after reopen = %v, want %v", got, wantMigrations)
		}
		var count int64
		if err := reopened.Raw(`SELECT COUNT(*) FROM db_migrations WHERE module = ?`, ModuleName).Scan(&count).Error; err != nil {
			t.Fatalf("count migration records: %v", err)
		}
		if count != int64(len(wantMigrations)) {
			t.Fatalf("db_migrations rows = %d, want %d", count, len(wantMigrations))
		}
	})

	t.Run("upgrade from 0001", func(t *testing.T) {
		t.Parallel()
		body, err := fs.ReadFile(sessionMigrations(), "sqlite/0001_sessions.sql")
		if err != nil {
			t.Fatalf("read 0001_sessions.sql: %v", err)
		}
		oldModule := core.Module{
			Name: ModuleName,
			Resources: []any{db.Migrations{FS: fstest.MapFS{
				"sqlite/0001_sessions.sql": &fstest.MapFile{Data: body},
			}}},
		}
		path := filepath.Join(t.TempDir(), "state.db")
		old, closeOld := openSessionMigrationsAt(t, path, oldModule)
		if got := sessionAppliedMigrations(t, old); !slices.Equal(got, wantMigrations[:1]) {
			t.Fatalf("pre-upgrade migrations = %v, want %v", got, wantMigrations[:1])
		}
		if _, ok := tableColumns(t, old, "sessions")["peers_address"]; ok {
			t.Fatal("pre-upgrade sessions already has peers_address")
		}

		at := time.Date(2026, 12, 17, 9, 15, 0, 0, time.UTC)
		id := insertSession(t, old, sessionSeed{
			name: "engineer-1", key: "key-1", project: 7, directory: "/work/app", registeredAt: at,
		})
		insertDisplacedKey(t, old, "old-key", id, at)
		closeOld()

		upgraded, closeUpgraded := openSessionMigrationsAt(t, path, Module(Options{}))
		if got := sessionAppliedMigrations(t, upgraded); !slices.Equal(got, wantMigrations) {
			t.Fatalf("upgraded migrations = %v, want %v", got, wantMigrations)
		}
		if got := tableColumns(t, upgraded, "sessions"); !reflect.DeepEqual(got, wantColumns) {
			t.Fatalf("upgraded sessions columns = %v, want %v", got, wantColumns)
		}
		for _, column := range sessionTableColumnInfo(t, upgraded, "sessions") {
			if column.Name == "peers_address" && (column.Type != "TEXT" || column.NotNull != 0) {
				t.Fatalf("peers_address column = %+v, want nullable TEXT", column)
			}
		}

		var nullFlag struct {
			PeersNull int `gorm:"column:peers_null"`
		}
		if scanErr := upgraded.Raw(`SELECT peers_address IS NULL AS peers_null FROM sessions WHERE id = ?`, int64(id)).Scan(&nullFlag).Error; scanErr != nil {
			t.Fatalf("read upgraded peers_address: %v", scanErr)
		}
		if nullFlag.PeersNull != 1 {
			t.Fatalf("upgraded row peers_address NULL flag = %d, want 1", nullFlag.PeersNull)
		}

		clk := testclock.New(at)
		svc := newService(upgraded, newFakeExternal(), clk)
		sessions, err := svc.All(upgraded)
		if err != nil {
			t.Fatalf("All after upgrade: %v", err)
		}
		if len(sessions) != 1 {
			t.Fatalf("sessions after upgrade = %+v, want 1", sessions)
		}
		assertSession(t, sessions[0], Session{
			ID: id, Name: "engineer-1", Project: 7, Directory: "/work/app", RegisteredAt: at,
		})

		var displaced struct {
			Key       string    `gorm:"column:key"`
			SessionID SessionID `gorm:"column:session_id"`
			At        time.Time `gorm:"column:at"`
		}
		if scanErr := upgraded.Raw(`SELECT "key", session_id, at FROM displaced_keys`).Scan(&displaced).Error; scanErr != nil {
			t.Fatalf("read displaced_keys after upgrade: %v", scanErr)
		}
		if displaced.Key != "old-key" || displaced.SessionID != id || !displaced.At.Equal(at) {
			t.Fatalf("displaced_keys after upgrade = %+v, want old-key/%d/%v", displaced, id, at)
		}

		const storedAddress = "self@alias#frame"
		if execErr := upgraded.Exec(`UPDATE sessions SET peers_address = ? WHERE id = ?`, storedAddress, int64(id)).Error; execErr != nil {
			t.Fatalf("store peers_address: %v", execErr)
		}
		closeUpgraded()

		reopened, _ := openSessionMigrationsAt(t, path, Module(Options{}))
		if got := sessionAppliedMigrations(t, reopened); !slices.Equal(got, wantMigrations) {
			t.Fatalf("reopened migrations = %v, want %v", got, wantMigrations)
		}
		var count int64
		if scanErr := reopened.Raw(`SELECT COUNT(*) FROM db_migrations WHERE module = ?`, ModuleName).Scan(&count).Error; scanErr != nil {
			t.Fatalf("count migration records: %v", scanErr)
		}
		if count != int64(len(wantMigrations)) {
			t.Fatalf("db_migrations rows after reopen = %d, want %d", count, len(wantMigrations))
		}
		svc = newService(reopened, newFakeExternal(), clk)
		got, err := svc.ByName(reopened, "engineer-1")
		if err != nil {
			t.Fatalf("ByName after reopen: %v", err)
		}
		assertSession(t, got, Session{
			ID: id, Name: "engineer-1", Project: 7, Directory: "/work/app", RegisteredAt: at, PeersAddress: storedAddress,
		})
	})
}

// TestSessionRetirePresenceMigration checks the retirement and presence columns on a fresh database
// and that upgrading a database leaves the five fields zero on existing records.
func TestSessionRetirePresenceMigration(t *testing.T) {
	t.Parallel()
	added := []string{"retired_at", "retired_by", "handed_over_to", "last_call_at", "offline_since"}
	checkAdded := func(t *testing.T, handle *gorm.DB) {
		t.Helper()
		columns := make(map[string]sessionColumnInfo)
		for _, column := range sessionTableColumnInfo(t, handle, "sessions") {
			columns[column.Name] = column
		}
		for _, name := range added {
			column, ok := columns[name]
			if !ok || column.Type != wantSessionColumns[name] || column.NotNull != 0 {
				t.Fatalf("column %s = %+v (present %v), want nullable %s", name, column, ok, wantSessionColumns[name])
			}
		}
	}

	t.Run("fresh database", func(t *testing.T) {
		t.Parallel()
		handle, _ := openSessionMigrationsAt(t, filepath.Join(t.TempDir(), "state.db"), Module(Options{}))
		if got := sessionAppliedMigrations(t, handle); !slices.Equal(got, wantSessionMigrations) {
			t.Fatalf("applied migrations = %v, want %v", got, wantSessionMigrations)
		}
		checkAdded(t, handle)
	})

	t.Run("upgrade from 0002", func(t *testing.T) {
		t.Parallel()
		files := fstest.MapFS{}
		for _, name := range wantSessionMigrations[:2] {
			body, err := fs.ReadFile(sessionMigrations(), "sqlite/"+name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			files["sqlite/"+name] = &fstest.MapFile{Data: body}
		}
		oldModule := core.Module{Name: ModuleName, Resources: []any{db.Migrations{FS: files}}}
		path := filepath.Join(t.TempDir(), "state.db")
		old, closeOld := openSessionMigrationsAt(t, path, oldModule)
		if _, ok := tableColumns(t, old, "sessions")["retired_at"]; ok {
			t.Fatal("pre-upgrade sessions already has retired_at")
		}
		ext := newFakeExternal()
		project := ext.addProject("acme/app")
		at := time.Date(2026, 12, 17, 9, 15, 0, 0, time.UTC)
		id := insertSession(t, old, sessionSeed{
			name: "engineer-1", key: "key-1", project: project.ID, directory: "/work/app", registeredAt: at,
		})
		updateSessionPeersAddress(t, old, id, "self@alias#frame")
		closeOld()

		upgraded, _ := openSessionMigrationsAt(t, path, Module(Options{}))
		if got := sessionAppliedMigrations(t, upgraded); !slices.Equal(got, wantSessionMigrations) {
			t.Fatalf("upgraded migrations = %v, want %v", got, wantSessionMigrations)
		}
		if got := tableColumns(t, upgraded, "sessions"); !reflect.DeepEqual(got, wantSessionColumns) {
			t.Fatalf("upgraded sessions columns = %v, want %v", got, wantSessionColumns)
		}
		checkAdded(t, upgraded)
		var nulls int
		if err := upgraded.Raw(`SELECT COUNT(*) FROM sessions WHERE id = ? AND retired_at IS NULL AND retired_by IS NULL
			AND handed_over_to IS NULL AND last_call_at IS NULL AND offline_since IS NULL`, int64(id)).Scan(&nulls).Error; err != nil {
			t.Fatalf("read upgraded columns: %v", err)
		}
		if nulls != 1 {
			t.Fatal("upgraded record has a non-NULL retirement or presence column")
		}

		want := Session{
			ID: id, Name: "engineer-1", Project: project.ID, Directory: "/work/app", RegisteredAt: at, PeersAddress: "self@alias#frame",
		}
		svc := newService(upgraded, ext, testclock.New(at))
		all, err := svc.All(upgraded)
		if err != nil || len(all) != 1 {
			t.Fatalf("All after upgrade = %+v, %v; want one session", all, err)
		}
		byName, err := svc.ByName(upgraded, "engineer-1")
		if err != nil {
			t.Fatalf("ByName after upgrade: %v", err)
		}
		ctx, _ := withCall(context.Background(), "key-1")
		caller, err := svc.Require(ctx, upgraded)
		if err != nil {
			t.Fatalf("Require after upgrade: %v", err)
		}
		for _, got := range []Session{all[0], byName, caller.Session} {
			assertSession(t, got, want)
			assertRetireFields(t, got, want)
		}
	})
}

func assertRetireFields(t *testing.T, got, want Session) {
	t.Helper()
	if !got.RetiredAt.Equal(want.RetiredAt) || got.RetiredBy != want.RetiredBy || got.HandedOverTo != want.HandedOverTo ||
		!got.LastCallAt.Equal(want.LastCallAt) || !got.OfflineSince.Equal(want.OfflineSince) {
		t.Fatalf("retirement and presence of %q = (%v, %d, %d, %v, %v), want (%v, %d, %d, %v, %v)", got.Name,
			got.RetiredAt, got.RetiredBy, got.HandedOverTo, got.LastCallAt, got.OfflineSince,
			want.RetiredAt, want.RetiredBy, want.HandedOverTo, want.LastCallAt, want.OfflineSince)
	}
	for _, at := range []time.Time{got.RetiredAt, got.LastCallAt, got.OfflineSince} {
		if !at.IsZero() && at.Location() != time.UTC {
			t.Fatalf("time %v of %q is not in UTC", at, got.Name)
		}
	}
}

type retireSeed struct {
	id          SessionID
	by          SessionID
	to          SessionID
	at          time.Time
	placeholder string
}

func retireSessionRow(t *testing.T, handle *gorm.DB, seed retireSeed) {
	t.Helper()
	var key string
	if err := handle.Raw(`SELECT "key" FROM sessions WHERE id = ?`, int64(seed.id)).Scan(&key).Error; err != nil || key == "" {
		t.Fatalf("read key of session %d = %q, %v", seed.id, key, err)
	}
	insertDisplacedKey(t, handle, key, seed.id, seed.at)
	nullable := func(id SessionID) any {
		if id == 0 {
			return nil
		}
		return int64(id)
	}
	if err := handle.Exec(
		`UPDATE sessions SET "key" = ?, retired_at = ?, retired_by = ?, handed_over_to = ?, peers_address = NULL WHERE id = ?`,
		seed.placeholder, seed.at.UTC(), nullable(seed.by), nullable(seed.to), int64(seed.id),
	).Error; err != nil {
		t.Fatalf("retire session %d: %v", seed.id, err)
	}
}

func updateSessionPeersAddress(t *testing.T, handle *gorm.DB, id SessionID, value any) {
	t.Helper()
	if err := handle.Exec(`UPDATE sessions SET peers_address = ? WHERE id = ?`, value, int64(id)).Error; err != nil {
		t.Fatalf("update peers_address for session %d: %v", id, err)
	}
}

// TestSessionPeersMigrationReadModel checks that All, ByName and Require map NULL,
// empty and non-empty peers_address values into Session.PeersAddress.
func TestSessionPeersMigrationReadModel(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

	idNull := insertSession(t, f.db, sessionSeed{name: "alpha", key: "key-alpha", registeredAt: at})
	idEmpty := insertSession(t, f.db, sessionSeed{
		name: "beta", key: "key-beta", project: project.ID, directory: "/work/beta", registeredAt: at.Add(time.Minute),
	})
	idValue := insertSession(t, f.db, sessionSeed{
		name: "gamma", key: "key-gamma", project: project.ID, directory: "/work/gamma", registeredAt: at.Add(2 * time.Minute),
	})
	const storedAddress = "  self@alias#abcd/café  "
	updateSessionPeersAddress(t, f.db, idNull, nil)
	updateSessionPeersAddress(t, f.db, idEmpty, "")
	updateSessionPeersAddress(t, f.db, idValue, storedAddress)

	var storage struct {
		NullNull   int    `gorm:"column:null_null"`
		EmptyValue string `gorm:"column:empty_value"`
		EmptyNull  int    `gorm:"column:empty_null"`
	}
	if err := f.db.Raw(`SELECT
		(SELECT peers_address IS NULL FROM sessions WHERE id = ?) AS null_null,
		(SELECT peers_address FROM sessions WHERE id = ?) AS empty_value,
		(SELECT peers_address IS NULL FROM sessions WHERE id = ?) AS empty_null`,
		int64(idNull), int64(idEmpty), int64(idEmpty)).Scan(&storage).Error; err != nil {
		t.Fatalf("read stored peers_address values: %v", err)
	}
	if storage.NullNull != 1 || storage.EmptyValue != "" || storage.EmptyNull != 0 {
		t.Fatalf("stored values = %+v, want NULL, empty, not NULL", storage)
	}

	want := []Session{
		{ID: idNull, Name: "alpha", RegisteredAt: at},
		{ID: idEmpty, Name: "beta", Project: project.ID, Directory: "/work/beta", RegisteredAt: at.Add(time.Minute)},
		{ID: idValue, Name: "gamma", Project: project.ID, Directory: "/work/gamma", RegisteredAt: at.Add(2 * time.Minute), PeersAddress: storedAddress},
	}

	all, err := f.svc.All(f.db)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if len(all) != len(want) {
		t.Fatalf("All sessions = %+v, want %d", all, len(want))
	}
	for i, session := range all {
		assertSession(t, session, want[i])
	}

	for _, expected := range want {
		got, err := f.svc.ByName(f.db, expected.Name)
		if err != nil {
			t.Fatalf("ByName(%q): %v", expected.Name, err)
		}
		assertSession(t, got, expected)

		ctx, _ := withCall(context.Background(), "key-"+expected.Name)
		caller, err := f.svc.Require(ctx, f.db)
		if err != nil {
			t.Fatalf("Require(%q): %v", expected.Name, err)
		}
		assertSession(t, caller.Session, expected)
		if caller.Key != "key-"+expected.Name {
			t.Fatalf("caller key = %q, want key-%s", caller.Key, expected.Name)
		}
	}
}

// TestServiceRequireStates checks every session key state and the error details Require returns.
func TestServiceRequireStates(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	at := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	id1 := insertSession(t, f.db, sessionSeed{
		name: "engineer-1", key: "key-1", project: project.ID, directory: "/work/app", registeredAt: at,
	})
	id2 := insertSession(t, f.db, sessionSeed{name: "engineer-2", key: "key-2", registeredAt: at})
	insertDisplacedKey(t, f.db, "old-key", id2, f.clock.Now())

	_, err := f.svc.Require(context.Background(), f.db)
	e := requireAppError(t, err, apperr.NoSessionKey)
	if e.Detail != "session has no identifier; start it with the startup script" {
		t.Fatalf("no-key detail = %q", e.Detail)
	}

	emptyCtx, emptyCall := withCall(context.Background(), "")
	_, err = f.svc.Require(emptyCtx, f.db)
	requireAppError(t, err, apperr.NoSessionKey)
	if name, proj := emptyCall.noted(); name != "" || proj != "" {
		t.Fatalf("call record after no-key = (%q, %q), want empty", name, proj)
	}

	freshCtx, _ := withCall(context.Background(), "fresh-key")
	_, err = f.svc.Require(freshCtx, f.db)
	e = requireAppError(t, err, apperr.NotRegistered)
	if e.Detail != "register first" {
		t.Fatalf("not-registered detail = %q", e.Detail)
	}

	ctx, c := withCall(context.Background(), "key-1")
	caller, err := f.svc.Require(ctx, f.db)
	if err != nil {
		t.Fatalf("Require current: %v", err)
	}
	assertSession(t, caller.Session, Session{
		ID: id1, Name: "engineer-1", Project: project.ID, Directory: "/work/app", RegisteredAt: at,
	})
	if caller.Key != "key-1" {
		t.Fatalf("caller key = %q, want key-1", caller.Key)
	}
	if name, proj := c.noted(); name != "engineer-1" || proj != "acme/app" {
		t.Fatalf("noted = (%q, %q), want (engineer-1, acme/app)", name, proj)
	}
	gets := f.ext.getCalls()
	if len(gets) != 1 || gets[0].ID != project.ID || gets[0].Tx != f.db {
		t.Fatalf("Get calls = %+v, want one with default project on the same tx", gets)
	}
	if lastAt, online := f.svc.lastCall("key-1"); !lastAt.IsZero() || online {
		t.Fatalf("lastCall after Require = (%v, %v), want zero and false", lastAt, online)
	}

	displacedCtx, displacedCall := withCall(context.Background(), "old-key")
	_, err = f.svc.Require(displacedCtx, f.db)
	requireAppError(t, err, apperr.TakenOver,
		"the name was registered by another session",
		"engineer-2",
		"differs from this session's original name",
		"shut it down first without renaming it",
		"explicitly take over",
		"takeover true",
		"register again",
		"session.rename using from and takeover",
		"with from set to this name",
	)
	if name, proj := displacedCall.noted(); name != "" || proj != "" {
		t.Fatalf("call record after taken-over = (%q, %q), want empty", name, proj)
	}
	if _, online := f.svc.lastCall("key-2"); online {
		t.Fatal("taken-over call marked the displacer session online")
	}
	if _, online := f.svc.lastCall("old-key"); online {
		t.Fatal("taken-over call marked the displaced key online")
	}

	if execErr := f.db.Exec(`UPDATE sessions SET name = ? WHERE id = ?`, "engineer-9", int64(id2)).Error; execErr != nil {
		t.Fatalf("rename displacer: %v", execErr)
	}
	_, err = f.svc.Require(displacedCtx, f.db)
	e = requireAppError(t, err, apperr.TakenOver,
		"engineer-9",
		"explicitly take over",
		"takeover true",
		"register again",
		"session.rename using from and takeover",
		"with from set to this name",
	)
	if strings.Contains(e.Detail, "engineer-2") {
		t.Fatalf("taken-over detail still has old name: %q", e.Detail)
	}
}

// TestServiceRequireSeesDirectChanges checks that Require rereads session name and key changes immediately.
func TestServiceRequireSeesDirectChanges(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	id := insertSession(t, f.db, sessionSeed{name: "old-name", key: "key-1", project: project.ID, directory: "/work", registeredAt: at})

	ctx1, c1 := withCall(context.Background(), "key-1")
	caller, err := f.svc.Require(ctx1, f.db)
	if err != nil {
		t.Fatalf("Require: %v", err)
	}
	if caller.Session.Name != "old-name" {
		t.Fatalf("name = %q, want old-name", caller.Session.Name)
	}
	if name, proj := c1.noted(); name != "old-name" || proj != "acme/app" {
		t.Fatalf("noted = (%q, %q)", name, proj)
	}

	if execErr := f.db.Exec(`UPDATE sessions SET name = ? WHERE id = ?`, "new-name", int64(id)).Error; execErr != nil {
		t.Fatalf("update name: %v", execErr)
	}
	ctx2, c2 := withCall(context.Background(), "key-1")
	caller, err = f.svc.Require(ctx2, f.db)
	if err != nil {
		t.Fatalf("Require after rename: %v", err)
	}
	if caller.Session.Name != "new-name" {
		t.Fatalf("name after direct update = %q, want new-name", caller.Session.Name)
	}
	if name, _ := c2.noted(); name != "new-name" {
		t.Fatalf("noted name after direct update = %q, want new-name", name)
	}

	if execErr := f.db.Exec(`UPDATE sessions SET "key" = ? WHERE id = ?`, "key-2", int64(id)).Error; execErr != nil {
		t.Fatalf("update key: %v", execErr)
	}
	ctxOld, _ := withCall(context.Background(), "key-1")
	_, err = f.svc.Require(ctxOld, f.db)
	requireAppError(t, err, apperr.NotRegistered)
	ctxNew, _ := withCall(context.Background(), "key-2")
	caller, err = f.svc.Require(ctxNew, f.db)
	if err != nil {
		t.Fatalf("Require with new key: %v", err)
	}
	if caller.Session.Name != "new-name" {
		t.Fatalf("name with new key = %q, want new-name", caller.Session.Name)
	}
}

// TestServiceRequireProjectAndRecord checks default project lookup and call record preservation on failure.
func TestServiceRequireProjectAndRecord(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	insertSession(t, f.db, sessionSeed{name: "with-project", key: "key-with", project: project.ID, registeredAt: at})
	insertSession(t, f.db, sessionSeed{name: "no-project", key: "key-none", registeredAt: at})

	ctx, c := withCall(context.Background(), "key-with")
	if _, err := f.svc.Require(ctx, f.db); err != nil {
		t.Fatalf("Require: %v", err)
	}
	if name, proj := c.noted(); name != "with-project" || proj != "acme/app" {
		t.Fatalf("noted = (%q, %q), want (with-project, acme/app)", name, proj)
	}

	sentinel := errors.New("get failed")
	f.ext.getErr = sentinel
	_, err := f.svc.Require(ctx, f.db)
	if err != sentinel { //nolint:errorlint // The contract requires the original error object unchanged.
		t.Fatalf("Require error = %v, want sentinel unchanged", err)
	}
	if name, proj := c.noted(); name != "with-project" || proj != "acme/app" {
		t.Fatalf("noted after failed Require = (%q, %q), want previous values", name, proj)
	}

	ctxFail, cFail := withCall(context.Background(), "key-with")
	_, err = f.svc.Require(ctxFail, f.db)
	if err != sentinel { //nolint:errorlint // The contract requires the original error object unchanged.
		t.Fatalf("Require error = %v, want sentinel unchanged", err)
	}
	if name, proj := cFail.noted(); name != "" || proj != "" {
		t.Fatalf("noted after first failure = (%q, %q), want empty", name, proj)
	}
	f.ext.getErr = nil

	beforeGets := len(f.ext.getCalls())
	ctxNoProject, cNoProject := withCall(context.Background(), "key-none")
	caller, err := f.svc.Require(ctxNoProject, f.db)
	if err != nil {
		t.Fatalf("Require without project: %v", err)
	}
	if caller.Session.Project != 0 || caller.Session.Directory != "" {
		t.Fatalf("session = %+v, want no project and no directory", caller.Session)
	}
	if got := len(f.ext.getCalls()); got != beforeGets {
		t.Fatalf("Get calls = %d, want %d", got, beforeGets)
	}
	if name, proj := cNoProject.noted(); name != "no-project" || proj != "" {
		t.Fatalf("noted = (%q, %q), want (no-project, empty)", name, proj)
	}
}

// TestServiceRequireInReadTx checks that Require and ProjectOf work inside dbtx.Read.
func TestServiceRequireInReadTx(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	id := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", project: project.ID, registeredAt: at})

	var txSeen *gorm.DB
	var caller Caller
	var gotProject external.Project
	var callCtx *call
	err := dbtx.Read(context.Background(), f.db, func(tx *gorm.DB) error {
		txSeen = tx
		ctx, c := withCall(context.Background(), "key-1")
		callCtx = c
		var err error
		caller, err = f.svc.Require(ctx, tx)
		if err != nil {
			return err
		}
		gotProject, err = f.svc.ProjectOf(ctx, tx, "")
		return err
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if caller.Session.ID != id || caller.Session.Name != "engineer-1" || caller.Key != "key-1" {
		t.Fatalf("caller = %+v", caller)
	}
	if gotProject.Name != "acme/app" {
		t.Fatalf("project = %+v, want acme/app", gotProject)
	}
	if name, proj := callCtx.noted(); name != "engineer-1" || proj != "acme/app" {
		t.Fatalf("noted = (%q, %q), want (engineer-1, acme/app)", name, proj)
	}
	for _, get := range f.ext.getCalls() {
		if get.Tx != txSeen {
			t.Fatal("external.Get did not receive the transaction from Require/ProjectOf")
		}
	}

	err = dbtx.Read(context.Background(), f.db, func(tx *gorm.DB) error {
		_, reqErr := f.svc.Require(context.Background(), tx)
		requireAppError(t, reqErr, apperr.NoSessionKey)
		_, reqErr = f.svc.ProjectOf(context.Background(), tx, "")
		requireAppError(t, reqErr, apperr.NoSessionKey)
		return nil
	})
	if err != nil {
		t.Fatalf("Read without call context: %v", err)
	}
}

// TestServiceProjectOf checks explicit projects, default projects, missing projects and first-project logging.
func TestServiceProjectOf(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	projectDefault := f.ext.addProject("acme/app")
	projectOther := f.ext.addProject("acme/other")
	projectThird := f.ext.addProject("acme/third")
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	insertSession(t, f.db, sessionSeed{name: "auth", key: "auth-key", project: projectDefault.ID, registeredAt: at})
	insertSession(t, f.db, sessionSeed{name: "noproj", key: "noproj-key", registeredAt: at})
	insertSession(t, f.db, sessionSeed{name: "missing", key: "missing-key", project: 999, registeredAt: at})
	displacer := insertSession(t, f.db, sessionSeed{name: "displacer", key: "displacer-key", registeredAt: at})
	insertDisplacedKey(t, f.db, "old-key", displacer, f.clock.Now())

	ctxExplicit, cExplicit := withCall(context.Background(), "")
	got, err := f.svc.ProjectOf(ctxExplicit, f.db, "acme/other")
	if err != nil {
		t.Fatalf("ProjectOf explicit: %v", err)
	}
	if got != projectOther {
		t.Fatalf("explicit project = %+v, want %+v", got, projectOther)
	}
	if cExplicit.key() != "" {
		t.Fatalf("explicit ProjectOf used call key %q", cExplicit.key())
	}
	if name, proj := cExplicit.noted(); name != "" || proj != "acme/other" {
		t.Fatalf("noted after explicit = (%q, %q), want (empty, acme/other)", name, proj)
	}
	if len(f.ext.getCalls()) != 0 {
		t.Fatal("explicit ProjectOf called external.Get")
	}
	finds := f.ext.findCalls()
	if len(finds) != 1 || finds[0].Tx != f.db || finds[0].Name != "acme/other" {
		t.Fatalf("Find calls = %+v, want one with acme/other on db", finds)
	}

	got, err = f.svc.ProjectOf(ctxExplicit, f.db, "acme/third")
	if err != nil {
		t.Fatalf("ProjectOf second explicit: %v", err)
	}
	if got != projectThird {
		t.Fatalf("second explicit project = %+v, want %+v", got, projectThird)
	}
	if _, proj := cExplicit.noted(); proj != "acme/other" {
		t.Fatalf("noted project after second explicit = %q, want first acme/other", proj)
	}

	ctxDefault, cDefault := withCall(context.Background(), "auth-key")
	got, err = f.svc.ProjectOf(ctxDefault, f.db, "")
	if err != nil {
		t.Fatalf("ProjectOf default: %v", err)
	}
	if got != projectDefault {
		t.Fatalf("default project = %+v, want default %+v", got, projectDefault)
	}
	if name, proj := cDefault.noted(); name != "" || proj != "acme/app" {
		t.Fatalf("noted default = (%q, %q), want (empty, acme/app)", name, proj)
	}
	if len(f.ext.findCalls()) != 2 {
		t.Fatalf("Find calls after default = %d, want 2", len(f.ext.findCalls()))
	}
	if lastAt, online := f.svc.lastCall("auth-key"); !lastAt.IsZero() || online {
		t.Fatalf("lastCall after ProjectOf = (%v, %v), want zero and false", lastAt, online)
	}

	ctxMixed, cMixed := withCall(context.Background(), "auth-key")
	got, err = f.svc.ProjectOf(ctxMixed, f.db, "acme/other")
	if err != nil {
		t.Fatalf("ProjectOf explicit with session key: %v", err)
	}
	if got != projectOther {
		t.Fatalf("explicit project with session key = %+v, want %+v", got, projectOther)
	}
	got, err = f.svc.ProjectOf(ctxMixed, f.db, "")
	if err != nil {
		t.Fatalf("ProjectOf default after explicit: %v", err)
	}
	if got != projectDefault {
		t.Fatalf("default project after explicit = %+v, want %+v", got, projectDefault)
	}
	if name, proj := cMixed.noted(); name != "" || proj != "acme/other" {
		t.Fatalf("noted after explicit then default = (%q, %q), want (empty, acme/other)", name, proj)
	}

	ctxNoProject, _ := withCall(context.Background(), "noproj-key")
	getsBefore := len(f.ext.getCalls())
	got, err = f.svc.ProjectOf(ctxNoProject, f.db, "")
	requireAppError(t, err, apperr.InvalidArgument, "registered without a project", "project")
	if got != (external.Project{}) {
		t.Fatalf("project = %+v, want zero", got)
	}
	if len(f.ext.getCalls()) != getsBefore {
		t.Fatal("ProjectOf called external.Get with no default project")
	}

	ctxMissingExplicit, _ := withCall(context.Background(), "")
	_, err = f.svc.ProjectOf(ctxMissingExplicit, f.db, "acme/missing")
	requireAppError(t, err, apperr.UnknownProject, "project is not registered")

	ctxMissingDefault, _ := withCall(context.Background(), "missing-key")
	_, err = f.svc.ProjectOf(ctxMissingDefault, f.db, "")
	requireAppError(t, err, apperr.UnknownProject, "project is not registered")

	sentinelFind := errors.New("find failed")
	f.ext.findErr = sentinelFind
	ctxFindError, cFindError := withCall(context.Background(), "")
	_, err = f.svc.ProjectOf(ctxFindError, f.db, "acme/other")
	if err != sentinelFind { //nolint:errorlint // The contract requires the original error object unchanged.
		t.Fatalf("explicit ProjectOf error = %v, want sentinel unchanged", err)
	}
	if name, proj := cFindError.noted(); name != "" || proj != "" {
		t.Fatalf("noted after failed explicit = (%q, %q), want empty", name, proj)
	}
	f.ext.findErr = nil

	sentinelGet := errors.New("get failed")
	f.ext.getErr = sentinelGet
	ctxGetError, cGetError := withCall(context.Background(), "auth-key")
	_, err = f.svc.ProjectOf(ctxGetError, f.db, "")
	if err != sentinelGet { //nolint:errorlint // The contract requires the original error object unchanged.
		t.Fatalf("default ProjectOf error = %v, want sentinel unchanged", err)
	}
	if name, proj := cGetError.noted(); name != "" || proj != "" {
		t.Fatalf("noted after failed default = (%q, %q), want empty", name, proj)
	}
	f.ext.getErr = nil

	_, err = f.svc.ProjectOf(context.Background(), f.db, "")
	requireAppError(t, err, apperr.NoSessionKey)
	ctxFresh, _ := withCall(context.Background(), "fresh-key")
	_, err = f.svc.ProjectOf(ctxFresh, f.db, "")
	requireAppError(t, err, apperr.NotRegistered)
	ctxOldKey, _ := withCall(context.Background(), "old-key")
	_, err = f.svc.ProjectOf(ctxOldKey, f.db, "")
	requireAppError(t, err, apperr.TakenOver, "displacer")
}

// TestServiceProjectOfUsesCanonicalName checks that ProjectOf records the full project name returned by external.Find, not the caller's spelling.
func TestServiceProjectOfUsesCanonicalName(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	canonical := external.Project{ID: 41, Name: "acme/other"}
	f.ext.findResult = canonical

	ctx, c := withCall(context.Background(), "")
	got, err := f.svc.ProjectOf(ctx, f.db, "ACME/Other")
	if err != nil {
		t.Fatalf("ProjectOf: %v", err)
	}
	if got != canonical {
		t.Fatalf("project = %+v, want %+v", got, canonical)
	}
	if name, project := c.noted(); name != "" || project != "acme/other" {
		t.Fatalf("noted = (%q, %q), want (empty, acme/other)", name, project)
	}
}

// TestServiceByName checks case-sensitive lookup and the unknown-session details.
func TestServiceByName(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)

	_, err := f.svc.ByName(f.db, "anyone")
	requireAppError(t, err, apperr.UnknownSession, "session has never been registered")

	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	id1 := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", project: 7, directory: "/work/a", registeredAt: at})
	id2 := insertSession(t, f.db, sessionSeed{name: "Engineer-1", key: "key-2", registeredAt: at.Add(time.Minute)})
	insertSession(t, f.db, sessionSeed{name: "engineer-2", key: "key-3", registeredAt: at.Add(2 * time.Minute)})

	got, err := f.svc.ByName(f.db, "engineer-1")
	if err != nil {
		t.Fatalf("ByName exact: %v", err)
	}
	assertSession(t, got, Session{ID: id1, Name: "engineer-1", Project: 7, Directory: "/work/a", RegisteredAt: at})

	got, err = f.svc.ByName(f.db, "Engineer-1")
	if err != nil {
		t.Fatalf("ByName different case: %v", err)
	}
	assertSession(t, got, Session{ID: id2, Name: "Engineer-1", RegisteredAt: at.Add(time.Minute)})

	_, err = f.svc.ByName(f.db, "ENGINEER-1")
	e := requireAppError(t, err, apperr.UnknownSession)
	for _, name := range []string{"engineer-1", "Engineer-1", "engineer-2"} {
		if !strings.Contains(e.Detail, name) {
			t.Fatalf("unknown-session detail %q does not list %q", e.Detail, name)
		}
	}
}

// TestServiceNames checks filtering, missing IDs and the no-query case.
func TestServiceNames(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	id1 := insertSession(t, f.db, sessionSeed{name: "one", key: "key-1", registeredAt: at})
	id2 := insertSession(t, f.db, sessionSeed{name: "two", key: "key-2", registeredAt: at})
	id3 := insertSession(t, f.db, sessionSeed{name: "three", key: "key-3", registeredAt: at})

	got, err := f.svc.Names(f.db, []SessionID{0, id3, id1, id1, 0, 999})
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	want := map[SessionID]string{id1: "one", id3: "three"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Names = %v, want %v", got, want)
	}
	if _, ok := got[id2]; ok {
		t.Fatalf("Names included unrequested id %d", id2)
	}

	empty, err := f.svc.Names(nil, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("Names(nil, nil) = (%v, %v), want empty map and nil error", empty, err)
	}
	empty, err = f.svc.Names(nil, []SessionID{0, 0})
	if err != nil || len(empty) != 0 {
		t.Fatalf("Names(nil, zeros) = (%v, %v), want empty map and nil error", empty, err)
	}
}

// TestServiceAll checks byte ordering and session field conversion.
func TestServiceAll(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	empty, err := f.svc.All(f.db)
	if err != nil || len(empty) != 0 {
		t.Fatalf("All on empty database = (%v, %v), want empty slice and nil error", empty, err)
	}

	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	seeds := []sessionSeed{
		{name: "b", key: "key-b", project: 5, directory: "/b", registeredAt: at.Add(3 * time.Minute)},
		{name: "a", key: "key-a", registeredAt: at.Add(2 * time.Minute)},
		{name: "Z", key: "key-Z", project: 6, directory: "/Z", registeredAt: at.Add(time.Minute)},
		{name: "A", key: "key-A", project: 7, directory: "/A", registeredAt: at},
	}
	ids := make(map[string]SessionID, len(seeds))
	for _, seed := range seeds {
		ids[seed.name] = insertSession(t, f.db, seed)
	}

	got, err := f.svc.All(f.db)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	var names []string
	for _, session := range got {
		names = append(names, session.Name)
	}
	if !slices.Equal(names, []string{"A", "Z", "a", "b"}) {
		t.Fatalf("names = %v, want byte order [A Z a b]", names)
	}
	for _, session := range got {
		var seed sessionSeed
		for _, candidate := range seeds {
			if candidate.name == session.Name {
				seed = candidate
				break
			}
		}
		assertSession(t, session, Session{
			ID:           ids[seed.name],
			Name:         seed.name,
			Project:      seed.project,
			Directory:    seed.directory,
			RegisteredAt: seed.registeredAt,
		})
	}
}

// TestServicePeersAddress checks saved addresses are returned verbatim, absent
// addresses return an empty string, unknown IDs fail, and reads have no side effects.
func TestServicePeersAddress(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	idValue := insertSession(t, f.db, sessionSeed{name: "value", key: "key-value", registeredAt: at})
	idEmpty := insertSession(t, f.db, sessionSeed{name: "empty", key: "key-empty", registeredAt: at})
	idNull := insertSession(t, f.db, sessionSeed{name: "null", key: "key-null", registeredAt: at})

	const address = "  self@alias#frame/café  "
	updateSessionPeersAddress(t, f.db, idValue, address)
	updateSessionPeersAddress(t, f.db, idEmpty, "")
	updateSessionPeersAddress(t, f.db, idNull, nil)

	beforeDump := dbtest.Dump(t, f.db)
	f.svc.noteCall("key-value")
	notedAt := f.clock.Now()
	f.clock.Advance(time.Minute)

	var gotValue, gotEmpty, gotNull string
	var unknownErr error
	err := dbtx.Read(context.Background(), f.db, func(tx *gorm.DB) error {
		var err error
		gotValue, err = f.svc.PeersAddress(tx, idValue)
		if err != nil {
			return err
		}
		gotEmpty, err = f.svc.PeersAddress(tx, idEmpty)
		if err != nil {
			return err
		}
		gotNull, err = f.svc.PeersAddress(tx, idNull)
		if err != nil {
			return err
		}
		_, unknownErr = f.svc.PeersAddress(tx, 9999)
		return nil
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if gotValue != address {
		t.Fatalf("PeersAddress saved = %q, want %q", gotValue, address)
	}
	if gotEmpty != "" || gotNull != "" {
		t.Fatalf("PeersAddress empty = (%q, %q), want both empty", gotEmpty, gotNull)
	}
	requireAppError(t, unknownErr, apperr.UnknownSession, "9999")

	if after := dbtest.Dump(t, f.db); after != beforeDump {
		t.Fatal("PeersAddress changed the database")
	}
	if lastAt, online := f.svc.lastCall("key-value"); !lastAt.Equal(notedAt) || !online {
		t.Fatalf("lastCall after PeersAddress = (%v, %v), want (%v, true)", lastAt, online, notedAt)
	}
	if lastAt, online := f.svc.lastCall("key-empty"); !lastAt.IsZero() || online {
		t.Fatalf("lastCall of unqueried key = (%v, %v), want zero and false", lastAt, online)
	}
}

// TestServicePeersAddresses checks only sessions with non-empty addresses appear,
// results are independent of name ordering, and an empty database returns an empty map.
func TestServicePeersAddresses(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)

	empty, err := f.svc.PeersAddresses(f.db)
	if err != nil {
		t.Fatalf("PeersAddresses on empty database: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("PeersAddresses on empty database = %#v, want empty non-nil map", empty)
	}

	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	idZulu := insertSession(t, f.db, sessionSeed{name: "zulu", key: "key-zulu", registeredAt: at})
	idAlpha := insertSession(t, f.db, sessionSeed{name: "alpha", key: "key-alpha", registeredAt: at.Add(time.Minute)})
	idMike := insertSession(t, f.db, sessionSeed{name: "Mike", key: "key-mike", registeredAt: at.Add(2 * time.Minute)})
	idBravo := insertSession(t, f.db, sessionSeed{name: "bravo", key: "key-bravo", registeredAt: at.Add(3 * time.Minute)})
	const zuluAddress = "  zulu@alias#frame/东京  "
	const bravoAddress = "  "
	updateSessionPeersAddress(t, f.db, idZulu, zuluAddress)
	updateSessionPeersAddress(t, f.db, idAlpha, nil)
	updateSessionPeersAddress(t, f.db, idMike, "")
	updateSessionPeersAddress(t, f.db, idBravo, bravoAddress)

	all, err := f.svc.All(f.db)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if len(all) != 4 || all[0].ID != idMike || all[1].ID != idAlpha || all[2].ID != idBravo || all[3].ID != idZulu {
		t.Fatalf("All is not in name order: %+v", all)
	}

	want := map[SessionID]string{idZulu: zuluAddress, idBravo: bravoAddress}
	beforeDump := dbtest.Dump(t, f.db)
	for i := 0; i < 2; i++ {
		err = dbtx.Read(context.Background(), f.db, func(tx *gorm.DB) error {
			got, readErr := f.svc.PeersAddresses(tx)
			if readErr != nil {
				return readErr
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("PeersAddresses = %#v, want %#v", got, want)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("Read %d: %v", i, err)
		}
	}
	if after := dbtest.Dump(t, f.db); after != beforeDump {
		t.Fatal("PeersAddresses changed the database")
	}

	noAddresses := newServiceFixture(t)
	insertSession(t, noAddresses.db, sessionSeed{name: "only", key: "key-only", registeredAt: at})
	got, err := noAddresses.svc.PeersAddresses(noAddresses.db)
	if err != nil {
		t.Fatalf("PeersAddresses without addresses: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("PeersAddresses without addresses = %#v, want empty non-nil map", got)
	}
}

// TestServicePeersSessionFields checks full session reads carry saved addresses
// while Names and ByKey keep their existing behavior.
func TestServicePeersSessionFields(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	const address = "  engineer-1@alias#frame/λ  "
	id1 := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", registeredAt: at})
	id2 := insertSession(t, f.db, sessionSeed{name: "engineer-2", key: "key-2", registeredAt: at})
	updateSessionPeersAddress(t, f.db, id1, address)

	all, err := f.svc.All(f.db)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if len(all) != 2 || all[0].ID != id1 || all[0].PeersAddress != address || all[1].ID != id2 || all[1].PeersAddress != "" {
		t.Fatalf("All = %+v, want addresses to match database", all)
	}

	byName, err := f.svc.ByName(f.db, "engineer-1")
	if err != nil {
		t.Fatalf("ByName: %v", err)
	}
	if byName.ID != id1 || byName.PeersAddress != address {
		t.Fatalf("ByName = %+v, want address %q", byName, address)
	}

	ctx, _ := withCall(context.Background(), "key-1")
	caller, err := f.svc.Require(ctx, f.db)
	if err != nil {
		t.Fatalf("Require: %v", err)
	}
	if caller.Session.ID != id1 || caller.Session.PeersAddress != address {
		t.Fatalf("Require = %+v, want address %q", caller.Session, address)
	}

	names, err := f.svc.Names(f.db, []SessionID{id1, id2, 999})
	if err != nil {
		t.Fatalf("Names: %v", err)
	}
	if want := map[SessionID]string{id1: "engineer-1", id2: "engineer-2"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("Names = %#v, want %#v", names, want)
	}

	id, ok, err := f.svc.ByKey(f.db, "key-1")
	if err != nil || !ok || id != id1 {
		t.Fatalf("ByKey current = (%d, %v, %v), want (%d, true, nil)", id, ok, err, id1)
	}
	id, ok, err = f.svc.ByKey(f.db, "missing")
	if err != nil || ok || id != 0 {
		t.Fatalf("ByKey missing = (%d, %v, %v), want (0, false, nil)", id, ok, err)
	}
}

// TestServiceLastCall checks online tracking by session key, the 30-minute
// boundary, forgetting and which calls do or do not refresh it.
func TestServiceLastCall(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	start := f.clock.Now()
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	insertSession(t, f.db, sessionSeed{name: "one", key: "key-1", project: project.ID, registeredAt: at})
	insertSession(t, f.db, sessionSeed{name: "two", key: "key-2", project: project.ID, registeredAt: at})
	insertSession(t, f.db, sessionSeed{name: "three", key: "key-3", registeredAt: at})

	if gotAt, online := f.svc.lastCall("key-1"); !gotAt.IsZero() || online {
		t.Fatalf("fresh lastCall = (%v, %v), want zero and false", gotAt, online)
	}
	if gotAt, online := f.svc.lastCall(""); !gotAt.IsZero() || online {
		t.Fatalf("empty-key lastCall = (%v, %v), want zero and false", gotAt, online)
	}
	f.svc.noteCall("")
	f.svc.forgetCall("")
	if gotAt, online := f.svc.lastCall(""); !gotAt.IsZero() || online {
		t.Fatalf("empty-key lastCall after note/forget = (%v, %v), want zero and false", gotAt, online)
	}

	ctx1, _ := withCall(context.Background(), "key-1")
	if _, err := f.svc.Require(ctx1, f.db); err != nil {
		t.Fatalf("Require: %v", err)
	}
	if gotAt, online := f.svc.lastCall("key-1"); !gotAt.IsZero() || online {
		t.Fatalf("lastCall after Require = (%v, %v), want zero and false", gotAt, online)
	}
	if _, err := f.svc.ProjectOf(ctx1, f.db, ""); err != nil {
		t.Fatalf("ProjectOf default: %v", err)
	}
	if gotAt, online := f.svc.lastCall("key-1"); !gotAt.IsZero() || online {
		t.Fatalf("lastCall after ProjectOf = (%v, %v), want zero and false", gotAt, online)
	}
	ctxExplicit, _ := withCall(context.Background(), "")
	if _, err := f.svc.ProjectOf(ctxExplicit, f.db, "acme/app"); err != nil {
		t.Fatalf("ProjectOf explicit: %v", err)
	}
	if gotAt, online := f.svc.lastCall(""); !gotAt.IsZero() || online {
		t.Fatalf("lastCall after explicit ProjectOf = (%v, %v), want zero and false", gotAt, online)
	}

	f.svc.noteCall("key-1")
	gotAt, online := f.svc.lastCall("key-1")
	if !gotAt.Equal(start) || !online {
		t.Fatalf("lastCall = (%v, %v), want (%v, true)", gotAt, online, start)
	}
	if gotAt, online := f.svc.lastCall("key-2"); !gotAt.IsZero() || online {
		t.Fatalf("other key lastCall = (%v, %v), want zero and false", gotAt, online)
	}
	f.clock.Advance(29*time.Minute + 59*time.Second)
	if gotAt, online := f.svc.lastCall("key-1"); !gotAt.Equal(start) || !online {
		t.Fatalf("lastCall at 29m59s = (%v, %v), want (%v, true)", gotAt, online, start)
	}
	f.clock.Advance(time.Second)
	if gotAt, online := f.svc.lastCall("key-1"); !gotAt.Equal(start) || online {
		t.Fatalf("lastCall at 30m = (%v, %v), want (%v, false)", gotAt, online, start)
	}

	refreshedAt := f.clock.Now()
	f.svc.noteCall("key-1")
	if gotAt, online := f.svc.lastCall("key-1"); !gotAt.Equal(refreshedAt) || !online {
		t.Fatalf("refreshed lastCall = (%v, %v), want (%v, true)", gotAt, online, refreshedAt)
	}

	f.clock.Advance(2 * time.Minute)
	ctxFail, _ := withCall(context.Background(), "key-1")
	sentinel := errors.New("get failed")
	f.ext.getErr = sentinel
	if _, err := f.svc.Require(ctxFail, f.db); err != sentinel { //nolint:errorlint // The contract requires the original error object unchanged.
		t.Fatalf("Require error = %v, want sentinel unchanged", err)
	}
	f.ext.getErr = nil
	if gotAt, online := f.svc.lastCall("key-1"); !gotAt.Equal(refreshedAt) || !online {
		t.Fatalf("lastCall after failed Require = (%v, %v), want (%v, true)", gotAt, online, refreshedAt)
	}
	if _, err := f.svc.Require(ctxFail, f.db); err != nil {
		t.Fatalf("Require after clearing error: %v", err)
	}
	if gotAt, online := f.svc.lastCall("key-1"); !gotAt.Equal(refreshedAt) || !online {
		t.Fatalf("lastCall after successful Require = (%v, %v), want (%v, true)", gotAt, online, refreshedAt)
	}

	ctxFresh, _ := withCall(context.Background(), "fresh-key")
	_, err := f.svc.Require(ctxFresh, f.db)
	requireAppError(t, err, apperr.NotRegistered)
	if gotAt, online := f.svc.lastCall("fresh-key"); !gotAt.IsZero() || online {
		t.Fatalf("lastCall after not-registered failure = (%v, %v), want zero and false", gotAt, online)
	}
	ctxNoProject, _ := withCall(context.Background(), "key-3")
	_, err = f.svc.ProjectOf(ctxNoProject, f.db, "")
	requireAppError(t, err, apperr.InvalidArgument)
	if gotAt, online := f.svc.lastCall("key-3"); !gotAt.IsZero() || online {
		t.Fatalf("lastCall after missing-project failure = (%v, %v), want zero and false", gotAt, online)
	}

	f.svc.noteCall("key-2")
	f.svc.forgetCall("key-1")
	f.svc.forgetCall("missing-key")
	if gotAt, online := f.svc.lastCall("key-1"); !gotAt.IsZero() || online {
		t.Fatalf("lastCall after forget = (%v, %v), want zero and false", gotAt, online)
	}
	if gotAt, online := f.svc.lastCall("key-2"); gotAt.IsZero() || !online {
		t.Fatalf("other key after forget = (%v, %v), want recorded and online", gotAt, online)
	}

	restarted := newService(f.db, f.ext, f.clock)
	if gotAt, online := restarted.lastCall("key-2"); !gotAt.IsZero() || online {
		t.Fatalf("lastCall on a restarted service = (%v, %v), want zero and false", gotAt, online)
	}
	if _, online := f.svc.lastCall("key-2"); !online {
		t.Fatal("fresh service changed the existing service's lastCall")
	}
}

// TestServiceLastCallConcurrent checks concurrent noteCall, lastCall, forgetCall and session lookups.
func TestServiceLastCallConcurrent(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	insertSession(t, f.db, sessionSeed{name: "s", key: "key-1", project: project.ID, registeredAt: at})

	const (
		workers = 4
		rounds  = 40
	)
	startCh := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-startCh
			for j := 0; j < rounds; j++ {
				switch (i + j) % 4 {
				case 0:
					f.svc.noteCall("key-1")
				case 1:
					_, _ = f.svc.lastCall("key-1")
				case 2:
					f.svc.forgetCall("key-1")
				case 3:
					ctx, _ := withCall(context.Background(), "key-1")
					var err error
					if j%2 == 0 {
						_, err = f.svc.Require(ctx, f.db)
					} else {
						_, err = f.svc.ProjectOf(ctx, f.db, "")
					}
					if err != nil {
						errs <- err
						return
					}
				}
			}
		}(i)
	}
	close(startCh)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent call: %v", err)
	}
	f.svc.noteCall("key-1")
	if gotAt, online := f.svc.lastCall("key-1"); gotAt.IsZero() || !online {
		t.Fatalf("lastCall = (%v, %v), want recorded time online", gotAt, online)
	}
}

// TestServiceLastCallInWriteTx checks that the in-memory call tracking works inside an open write transaction while other goroutines use it.
func TestServiceLastCallInWriteTx(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	start := f.clock.Now()

	const workers = 4
	startWorkers := make(chan struct{})
	started := make(chan int, workers)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-startWorkers
			key := fmt.Sprintf("worker-key-%d", i)
			signaled := false
			for {
				f.svc.noteCall(key)
				_, _ = f.svc.lastCall(key)
				f.svc.forgetCall(key)
				if !signaled {
					signaled = true
					started <- i
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		}(i)
	}
	defer func() {
		close(stop)
		wg.Wait()
	}()

	err := dbtx.Write(context.Background(), f.db, func(tx *gorm.DB) error {
		if tx == nil {
			t.Fatal("write transaction handle is nil")
		}
		f.svc.noteCall("tx-key")
		at, online := f.svc.lastCall("tx-key")
		if !at.Equal(start) || !online {
			t.Fatalf("lastCall after noteCall in write tx = (%v, %v), want (%v, true)", at, online, start)
		}
		close(startWorkers)
		for i := 0; i < workers; i++ {
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("worker goroutine did not run while the write transaction was open")
			}
		}
		f.svc.forgetCall("tx-key")
		if at, online := f.svc.lastCall("tx-key"); !at.IsZero() || online {
			t.Fatalf("lastCall after forgetCall in write tx = (%v, %v), want zero false", at, online)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
}

// TestServiceCallRecord checks what the call record keeps and which values win.
func TestServiceCallRecord(t *testing.T) {
	t.Parallel()
	fresh := callFrom(context.Background())
	if fresh == nil || fresh.key() != "" {
		t.Fatalf("fresh call = %v, want non-nil with empty key", fresh)
	}
	if name, project := fresh.noted(); name != "" || project != "" {
		t.Fatalf("fresh noted = (%q, %q), want empty", name, project)
	}
	empty := callFrom(nil) //nolint:staticcheck // callFrom must accept a nil context without panicking.
	if empty == nil || empty.key() != "" {
		t.Fatalf("callFrom(nil) = %v, want non-nil with empty key", empty)
	}

	ctx, c := withCall(context.Background(), "secret-key")
	if callFrom(ctx) != c {
		t.Fatal("callFrom did not return the call stored by withCall")
	}
	if c.key() != "secret-key" {
		t.Fatalf("key = %q, want secret-key", c.key())
	}
	c.noteSession("one", "proj/one")
	if name, project := c.noted(); name != "one" || project != "proj/one" {
		t.Fatalf("noted = (%q, %q), want (one, proj/one)", name, project)
	}
	c.noteSession("two", "proj/two")
	if name, project := c.noted(); name != "two" || project != "proj/two" {
		t.Fatalf("noted = (%q, %q), want (two, proj/two)", name, project)
	}
	c.noteProject("proj/explicit")
	c.noteProject("proj/later")
	c.noteSession("three", "proj/three")
	if name, project := c.noted(); name != "three" || project != "proj/explicit" {
		t.Fatalf("noted = (%q, %q), want (three, proj/explicit)", name, project)
	}

	_, fallback := withCall(context.Background(), "k")
	fallback.noteSession("only", "proj/default")
	if name, project := fallback.noted(); name != "only" || project != "proj/default" {
		t.Fatalf("fallback noted = (%q, %q), want (only, proj/default)", name, project)
	}
}

// TestServiceRetiredRecordTakenOver checks that every key of a retired record gets taken-over from the
// tools that identify the caller, naming the successor's current name or the lack of a hand-over.
func TestServiceRetiredRecordTakenOver(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	project := f.ext.addProject("acme/app")
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	retiredAt := time.Date(2026, 12, 17, 9, 45, 0, 0, time.UTC)
	when := clock.Local(retiredAt).Format(time.RFC3339)
	architect := insertSession(t, f.db, sessionSeed{name: "architect", key: "key-a", project: project.ID, registeredAt: at})
	handed := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", project: project.ID, registeredAt: at})
	successor := insertSession(t, f.db, sessionSeed{name: "engineer-2", key: "key-2", project: project.ID, registeredAt: at})
	alone := insertSession(t, f.db, sessionSeed{name: "engineer-3", key: "key-3", project: project.ID, registeredAt: at})
	insertDisplacedKey(t, f.db, "older-key-1", handed, at)
	retireSessionRow(t, f.db, retireSeed{id: handed, by: architect, to: successor, at: retiredAt, placeholder: "retired:1"})
	retireSessionRow(t, f.db, retireSeed{id: alone, by: architect, at: retiredAt, placeholder: "retired:3"})

	previousText := []string{"the name was registered by another session", "takeover", "register again"}
	check := func(t *testing.T, key string, parts []string, absent []string) {
		t.Helper()
		absent = append(slices.Clone(previousText), absent...)
		before := dbtest.Dump(t, f.db)
		calls := snapshotCalls(f.svc, key, "key-2")
		ctx, c := withCall(context.Background(), key)
		_, err := f.svc.Require(ctx, f.db)
		assertRejected(t, f, before, calls, err, apperr.TakenOver, parts, absent)
		if name, proj := c.noted(); name != "" || proj != "" {
			t.Fatalf("call record after taken-over = (%q, %q), want empty", name, proj)
		}
		ctx, _ = withCall(context.Background(), key)
		_, err = f.svc.ProjectOf(ctx, f.db, "")
		assertRejected(t, f, before, calls, err, apperr.TakenOver, parts, absent)

		_, err = commitRename(context.Background(), f.svc, "engineer-7", "", claim{Key: key})
		assertRejected(t, f, before, calls, err, apperr.TakenOver, parts, absent)
	}

	handedParts := []string{`"engineer-1"`, "retired at " + when, `handed over to the session now named "engineer-2"`, "Stop and tell the user"}
	for _, key := range []string{"key-1", "older-key-1", "retired:1"} {
		t.Run("handed over "+key, func(t *testing.T) {
			check(t, key, handedParts, []string{"without a hand-over"})
		})
	}
	aloneParts := []string{`"engineer-3"`, "retired at " + when, "without a hand-over", "Stop and tell the user"}
	for _, key := range []string{"key-3", "retired:3"} {
		t.Run("retired alone "+key, func(t *testing.T) {
			check(t, key, aloneParts, []string{"handed over to"})
		})
	}

	t.Run("successor renamed", func(t *testing.T) {
		if err := f.db.Exec(`UPDATE sessions SET name = ? WHERE id = ?`, "engineer-9", int64(successor)).Error; err != nil {
			t.Fatalf("rename successor: %v", err)
		}
		check(t, "key-1", []string{`"engineer-1"`, `handed over to the session now named "engineer-9"`}, []string{"engineer-2"})
	})

	t.Run("live session and telemetry lookup unchanged", func(t *testing.T) {
		ctx, _ := withCall(context.Background(), "key-2")
		if _, err := f.svc.Require(ctx, f.db); err != nil {
			t.Fatalf("Require successor: %v", err)
		}
		for _, key := range []string{"key-1", "older-key-1", "retired:1"} {
			id, found, err := f.svc.ByKey(f.db, key)
			if err != nil || !found || id != handed {
				t.Fatalf("ByKey(%q) = (%d, %v, %v), want (%d, true, nil)", key, id, found, err, handed)
			}
		}
	})
}

// TestServiceRetireFields checks that ByName, All and Require return the retirement and presence fields.
func TestServiceRetireFields(t *testing.T) {
	t.Parallel()
	f := newServiceFixture(t)
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	lastCall := time.Date(2026, 12, 17, 9, 10, 0, 0, time.UTC)
	offline := time.Date(2026, 12, 17, 9, 40, 0, 0, time.UTC)
	retiredAt := time.Date(2026, 12, 17, 9, 50, 0, 0, time.UTC)
	retired := insertSession(t, f.db, sessionSeed{name: "engineer-1", key: "key-1", registeredAt: at})
	successor := insertSession(t, f.db, sessionSeed{name: "engineer-2", key: "key-2", registeredAt: at})
	if err := f.db.Exec(`UPDATE sessions SET last_call_at = ?, offline_since = ? WHERE id = ?`, lastCall, offline, int64(retired)).Error; err != nil {
		t.Fatalf("mark engineer-1 offline: %v", err)
	}
	if err := f.db.Exec(`UPDATE sessions SET last_call_at = ? WHERE id = ?`, retiredAt, int64(successor)).Error; err != nil {
		t.Fatalf("save engineer-2 last call: %v", err)
	}
	retireSessionRow(t, f.db, retireSeed{id: retired, by: successor, to: successor, at: retiredAt, placeholder: "retired:1"})

	want := []Session{
		{
			ID: retired, Name: "engineer-1", RegisteredAt: at,
			RetiredAt: retiredAt, RetiredBy: successor, HandedOverTo: successor, LastCallAt: lastCall, OfflineSince: offline,
		},
		{ID: successor, Name: "engineer-2", RegisteredAt: at, LastCallAt: retiredAt},
	}
	all, err := f.svc.All(f.db)
	if err != nil || len(all) != len(want) {
		t.Fatalf("All = %+v, %v; want %d sessions", all, err, len(want))
	}
	for i, expected := range want {
		assertSession(t, all[i], expected)
		assertRetireFields(t, all[i], expected)
		got, byNameErr := f.svc.ByName(f.db, expected.Name)
		if byNameErr != nil {
			t.Fatalf("ByName(%q): %v", expected.Name, byNameErr)
		}
		assertSession(t, got, expected)
		assertRetireFields(t, got, expected)
	}
	ctx, _ := withCall(context.Background(), "key-2")
	caller, err := f.svc.Require(ctx, f.db)
	if err != nil {
		t.Fatalf("Require engineer-2: %v", err)
	}
	assertRetireFields(t, caller.Session, want[1])
}

// TestServiceCurrentOf checks how session IDs map to the sessions now responsible for their work.
func TestServiceCurrentOf(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	seed := func(t *testing.T, f *serviceFixture, names ...string) []SessionID {
		t.Helper()
		ids := make([]SessionID, len(names))
		for i, name := range names {
			ids[i] = insertSession(t, f.db, sessionSeed{name: name, key: "key-" + name, registeredAt: at})
		}
		return ids
	}
	currentOf := func(t *testing.T, f *serviceFixture, ids ...SessionID) map[SessionID]SessionID {
		t.Helper()
		got, err := f.svc.CurrentOf(f.db, ids)
		if err != nil {
			t.Fatalf("CurrentOf(%v): %v", ids, err)
		}
		if got == nil {
			t.Fatalf("CurrentOf(%v) = nil map", ids)
		}
		return got
	}
	const unknown = SessionID(999)

	t.Run("no retired records", func(t *testing.T) {
		t.Parallel()
		f := newServiceFixture(t)
		ids := seed(t, f, "a", "b", "c")
		got := currentOf(t, f, ids[0], ids[1], ids[2], 0, ids[0], unknown)
		want := map[SessionID]SessionID{ids[0]: ids[0], ids[1]: ids[1], ids[2]: ids[2], unknown: unknown}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("CurrentOf = %v, want %v", got, want)
		}
	})

	t.Run("hand-over chains", func(t *testing.T) {
		t.Parallel()
		f := newServiceFixture(t)
		ids := seed(t, f, "a", "b", "c", "d", "e", "g")
		a, b, c, d, e, g := ids[0], ids[1], ids[2], ids[3], ids[4], ids[5]
		retireSessionRow(t, f.db, retireSeed{id: a, by: c, to: b, at: at.Add(time.Hour), placeholder: "retired:a"})
		retireSessionRow(t, f.db, retireSeed{id: b, by: c, to: c, at: at.Add(2 * time.Hour), placeholder: "retired:b"})
		retireSessionRow(t, f.db, retireSeed{id: d, by: g, to: e, at: at.Add(time.Hour), placeholder: "retired:d"})
		retireSessionRow(t, f.db, retireSeed{id: e, by: g, at: at.Add(2 * time.Hour), placeholder: "retired:e"})

		got := currentOf(t, f, a, b, c, d, e, g, unknown, 0, a)
		want := map[SessionID]SessionID{a: c, b: c, c: c, d: 0, e: 0, g: g, unknown: unknown}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("CurrentOf = %v, want %v", got, want)
		}

		var inTx map[SessionID]SessionID
		if err := dbtx.Read(context.Background(), f.db, func(tx *gorm.DB) error {
			var err error
			inTx, err = f.svc.CurrentOf(tx, []SessionID{a, d})
			return err
		}); err != nil {
			t.Fatalf("CurrentOf in read transaction: %v", err)
		}
		if want := (map[SessionID]SessionID{a: c, d: 0}); !reflect.DeepEqual(inTx, want) {
			t.Fatalf("CurrentOf in read transaction = %v, want %v", inTx, want)
		}
	})

	t.Run("empty input", func(t *testing.T) {
		t.Parallel()
		f := newServiceFixture(t)
		seed(t, f, "a")
		for _, ids := range [][]SessionID{nil, {}, {0, 0}} {
			if got := currentOf(t, f, ids...); len(got) != 0 {
				t.Fatalf("CurrentOf(%v) = %v, want empty", ids, got)
			}
		}
	})

	t.Run("looping chain", func(t *testing.T) {
		t.Parallel()
		f := newServiceFixture(t)
		ids := seed(t, f, "x", "y")
		retireSessionRow(t, f.db, retireSeed{id: ids[0], to: ids[1], at: at.Add(time.Hour), placeholder: "retired:x"})
		retireSessionRow(t, f.db, retireSeed{id: ids[1], to: ids[0], at: at.Add(2 * time.Hour), placeholder: "retired:y"})
		_, err := f.svc.CurrentOf(f.db, []SessionID{ids[0]})
		requireAppError(t, err, apperr.Internal, "loops")
	})
}

type handoverStepStub struct {
	name string
}

func (*handoverStepStub) HandOver(*gorm.DB, Session, Session, Session, time.Time) (HandoverResult, error) {
	return HandoverResult{}, nil
}

func (s *handoverStepStub) String() string {
	return s.name
}

// TestSetHandoverSteps checks that the stored steps are the given ones in the given order and that a later call replaces them.
func TestSetHandoverSteps(t *testing.T) {
	t.Parallel()
	svc := newService(nil, nil, nil)
	if got := svc.handoverStepList(); len(got) != 0 {
		t.Fatalf("steps before SetHandoverSteps = %v, want none", got)
	}

	first := &handoverStepStub{name: "first"}
	second := &handoverStepStub{name: "second"}
	third := &handoverStepStub{name: "third"}

	given := []HandoverStep{first, second, third}
	var iface Service = svc
	iface.SetHandoverSteps(given...)
	if got, want := svc.handoverStepList(), []HandoverStep{first, second, third}; !slices.Equal(got, want) {
		t.Fatalf("steps = %v, want %v", got, want)
	}
	given[0] = third
	if got, want := svc.handoverStepList(), []HandoverStep{first, second, third}; !slices.Equal(got, want) {
		t.Fatalf("steps after the caller changed its slice = %v, want %v", got, want)
	}

	svc.SetHandoverSteps(third, first)
	if got, want := svc.handoverStepList(), []HandoverStep{third, first}; !slices.Equal(got, want) {
		t.Fatalf("steps after the second call = %v, want %v", got, want)
	}

	svc.SetHandoverSteps()
	if got := svc.handoverStepList(); len(got) != 0 {
		t.Fatalf("steps after an empty call = %v, want none", got)
	}
}
