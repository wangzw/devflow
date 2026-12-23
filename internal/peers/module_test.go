package peers

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	speedlog "github.com/vislake/speed/pkg/log"

	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type moduleTestLogger struct {
	mu     sync.Mutex
	names  []string
	logger *slog.Logger
}

func (l *moduleTestLogger) Named(name string) *slog.Logger {
	l.mu.Lock()
	l.names = append(l.names, name)
	l.mu.Unlock()
	if l.logger == nil {
		return discardLogger()
	}
	return l.logger
}

func (l *moduleTestLogger) Redaction() speedlog.Redaction { return moduleTestRedaction{} }

func (l *moduleTestLogger) named() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.names...)
}

type moduleTestRedaction struct{}

func (moduleTestRedaction) AddKeys(...string)                   {}
func (moduleTestRedaction) AddPattern(string, speedlog.Matcher) {}

const moduleTestLoggerModule = "test-peers-logger"

func newModuleTestRegistry(logger speedlog.Logger, m core.Module) *core.Registry {
	reg := core.New()
	if logger != nil {
		reg.Register(core.Module{
			Name:     moduleTestLoggerModule,
			Provides: []core.Provision{{Token: (*speedlog.Logger)(nil)}},
		})
		reg.Supply(logger, moduleTestLoggerModule)
	}
	reg.Register(m)
	return reg
}

func useModuleGateway(t *testing.T, gw gateway) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	previous := newGateway
	newGateway = func(*slog.Logger) gateway {
		calls.Add(1)
		return gw
	}
	t.Cleanup(func() { newGateway = previous })
	return &calls
}

func driveModule(t *testing.T, reg *core.Registry, depth core.Stage, action func(context.Context, *core.Registry) error) {
	t.Helper()
	err := reg.Drive(t.Context(), core.Drive{
		Depth:        depth,
		Participants: []string{ModuleName},
		Action:       action,
	})
	if err != nil {
		t.Fatalf("drive peers module: %v", err)
	}
}

func TestModuleDescriptor(t *testing.T) {
	m := Module(Options{})
	if ModuleName != "peers" || m.Name != ModuleName {
		t.Fatalf("ModuleName = %q, module name = %q, want peers", ModuleName, m.Name)
	}
	wantRequires := []core.Requirement{
		{Token: (*speedlog.Logger)(nil), Optional: true},
	}
	if !reflect.DeepEqual(m.Requires, wantRequires) {
		t.Errorf("Requires = %#v, want %#v", m.Requires, wantRequires)
	}
	wantProvides := []core.Provision{
		{Token: (*Service)(nil)},
	}
	if !reflect.DeepEqual(m.Provides, wantProvides) {
		t.Errorf("Provides = %#v, want %#v", m.Provides, wantProvides)
	}
	if len(m.Resources) != 0 {
		t.Errorf("Resources = %#v, want empty", m.Resources)
	}
	if m.Init != nil {
		t.Error("Init is not nil")
	}
	if m.Migrate != nil {
		t.Error("Migrate is not nil")
	}
	if m.Serve != nil {
		t.Error("Serve is not nil")
	}
	if m.New == nil {
		t.Error("New is nil")
	}
	if m.Start == nil {
		t.Error("Start is nil")
	}
	if m.Stop == nil {
		t.Error("Stop is nil")
	}
}

func TestModuleRegistersInCoreRegistry(t *testing.T) {
	dir := t.TempDir()
	gw := newFakeGateway()
	factoryCalls := useModuleGateway(t, gw)
	reg := core.New()
	reg.Register(Module(Options{
		DataDir: dir,
		Clock:   testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
	}))

	driveModule(t, reg, core.StageNew, func(_ context.Context, reg *core.Registry) error {
		svc, err := core.Resolve[Service](reg)
		if err != nil {
			return err
		}
		if _, ok := svc.(*service); !ok {
			return fmt.Errorf("resolved Service has type %T, want *service", svc)
		}
		if got := svc.Topic(); got != "" {
			return fmt.Errorf("Topic() before Start = %q, want empty string", got)
		}
		if _, err := os.Stat(topicPath(dir)); err == nil || !errors.Is(err, fs.ErrNotExist) {
			if err == nil {
				return errors.New("peers.topic exists after New")
			}
			return fmt.Errorf("peers.topic exists after New: %w", err)
		}
		return nil
	})
	if got := factoryCalls.Load(); got != 0 {
		t.Fatalf("gateway factory calls after New = %d, want 0", got)
	}
	if registers, joins, closes := gw.counts(); registers != 0 || joins != 0 || closes != 0 {
		t.Fatalf("gateway calls after New = (%d, %d, %d), want none", registers, joins, closes)
	}
}

func TestModuleNewDoesNotTouchTopic(t *testing.T) {
	gw := newFakeGateway()
	useModuleGateway(t, gw)

	t.Run("missing file", func(t *testing.T) {
		dir := t.TempDir()
		m := Module(Options{DataDir: dir})
		inst, err := m.New(context.Background(), core.New())
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if svc, ok := inst.(*service); !ok || svc == nil {
			t.Fatalf("New returned %T, want *service", inst)
		}
		if _, err := os.Stat(topicPath(dir)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("peers.topic exists after New: %v", err)
		}
		assertNoTopicTempFiles(t, dir)
	})

	t.Run("malformed file unchanged", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(topicPath(dir), []byte("not-a-topic\n"), 0o600); err != nil {
			t.Fatalf("write malformed topic file: %v", err)
		}
		m := Module(Options{DataDir: dir})
		if _, err := m.New(context.Background(), core.New()); err != nil {
			t.Fatalf("New: %v", err)
		}
		data, err := os.ReadFile(topicPath(dir))
		if err != nil {
			t.Fatalf("read topic file: %v", err)
		}
		if string(data) != "not-a-topic\n" {
			t.Fatalf("peers.topic after New = %q, want unchanged malformed content", data)
		}
		assertNoTopicTempFiles(t, dir)
	})
}

func TestModuleStartTopicUnavailable(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T) string
	}{
		{
			name: "missing data directory",
			setup: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "missing")
			},
		},
		{
			name: "topic path is a directory",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				if err := os.Mkdir(topicPath(dir), 0o700); err != nil {
					t.Fatalf("create topic directory: %v", err)
				}
				return dir
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := tc.setup(t)
			gw := newFakeGateway()
			factoryCalls := useModuleGateway(t, gw)
			logger := &moduleTestLogger{logger: discardLogger()}
			reg := newModuleTestRegistry(logger, Module(Options{DataDir: dir}))

			driveModule(t, reg, core.StageStart, func(_ context.Context, reg *core.Registry) error {
				svc, err := core.Resolve[Service](reg)
				if err != nil {
					return err
				}
				if got := svc.Topic(); got != "" {
					return fmt.Errorf("Topic() = %q, want empty string", got)
				}
				if svc.Registered() {
					return errors.New("Registered() = true with unavailable topic")
				}
				_, err = svc.Members(context.Background())
				if err == nil {
					return errors.New("Members error = nil, want ErrNotRegistered")
				}
				if !errors.Is(err, ErrNotRegistered) {
					return fmt.Errorf("Members error = %w, want ErrNotRegistered", err)
				}
				err = svc.Send(context.Background(), "some-address", "text")
				if err == nil {
					return errors.New("Send error = nil, want ErrNotRegistered")
				}
				if !errors.Is(err, ErrNotRegistered) {
					return fmt.Errorf("Send error = %w, want ErrNotRegistered", err)
				}
				return nil
			})
			if got := factoryCalls.Load(); got != 0 {
				t.Fatalf("gateway factory calls = %d, want 0", got)
			}
			if got := logger.named(); len(got) != 1 || got[0] != ModuleName {
				t.Fatalf("logger Named calls = %v, want [%q]", got, ModuleName)
			}
		})
	}
}

func TestModuleStartGeneratesTopicFile(t *testing.T) {
	dir := t.TempDir()
	useTopicRand(t, deterministicBytes())
	gw := newFakeGateway()
	joined := make(chan string, 1)
	gw.setJoinFn(func(_ context.Context, topic string) error {
		joined <- topic
		return nil
	})
	useModuleGateway(t, gw)
	m := Module(Options{DataDir: dir, Clock: testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))})
	reg := core.New()
	inst, err := m.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err = m.Start(context.Background(), reg, inst); err != nil {
		t.Fatalf("Start: %v", err)
	}
	svc := inst.(Service)
	if got := svc.Topic(); got != deterministicTopic {
		t.Fatalf("Topic() = %q, want %q", got, deterministicTopic)
	}
	path := topicPath(dir)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat peers.topic: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("peers.topic mode = %o, want 0600", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read peers.topic: %v", err)
	}
	if string(data) != deterministicTopic+"\n" {
		t.Fatalf("peers.topic content = %q, want %q", data, deterministicTopic+"\n")
	}

	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireRegistered(context.Background())
	select {
	case got := <-joined:
		if got != deterministicTopic {
			t.Fatalf("Join topic = %q, want %q", got, deterministicTopic)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not join the generated topic")
	}
	if err := m.Stop(context.Background(), reg, inst); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestModuleStartDoesNotBlockOnBackground(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	gw := newFakeGateway()
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	gw.setRegisterFn(func(gatewayCallbacks) error {
		<-release
		return errors.New("no broker")
	})
	useModuleGateway(t, gw)
	m := Module(Options{DataDir: dir, Clock: testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))})
	reg := core.New()
	inst, err := m.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	returned := make(chan error, 1)
	go func() {
		returned <- m.Start(context.Background(), reg, inst)
	}()
	select {
	case err := <-returned:
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return while gateway registration was blocked")
	}
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	svc := inst.(Service)
	if got := svc.Topic(); got != deterministicTopic {
		t.Fatalf("Topic() = %q, want %q", got, deterministicTopic)
	}
	if svc.Registered() {
		t.Fatal("Registered() = true before registration completed")
	}

	close(release)
	released = true
	if err := m.Stop(context.Background(), reg, inst); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestModuleNoBroker(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	gw := newFakeGateway()
	gw.setRegisterFn(func(gatewayCallbacks) error {
		return errors.New("no broker at this host")
	})
	useModuleGateway(t, gw)
	logger := &moduleTestLogger{logger: discardLogger()}
	reg := newModuleTestRegistry(logger, Module(Options{
		DataDir: dir,
		Clock:   testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
	}))

	driveModule(t, reg, core.StageStart, func(_ context.Context, reg *core.Registry) error {
		svc, err := core.Resolve[Service](reg)
		if err != nil {
			return err
		}
		if got := svc.Topic(); got != deterministicTopic {
			return fmt.Errorf("Topic() = %q, want %q", got, deterministicTopic)
		}
		if svc.Registered() {
			return errors.New("Registered() = true with no broker")
		}
		_, err = svc.Members(context.Background())
		if err == nil {
			return errors.New("Members error = nil, want ErrNotRegistered")
		}
		if !errors.Is(err, ErrNotRegistered) {
			return fmt.Errorf("Members error = %w, want ErrNotRegistered", err)
		}
		err = svc.Send(context.Background(), "some-address", "text")
		if err == nil {
			return errors.New("Send error = nil, want ErrNotRegistered")
		}
		if !errors.Is(err, ErrNotRegistered) {
			return fmt.Errorf("Send error = %w, want ErrNotRegistered", err)
		}
		return nil
	})
	if registers, _, closes := gw.counts(); registers != 1 || closes != 1 {
		t.Fatalf("gateway counts = (registers %d, closes %d), want (1, 1)", registers, closes)
	}
}

func TestModuleVersionMismatch(t *testing.T) {
	dir := t.TempDir()
	writeTestTopic(t, dir, deterministicTopic)
	gw := newFakeGateway()
	useModuleGateway(t, gw)
	capture, handler := newCaptureLogger()
	logger := &moduleTestLogger{logger: capture}
	m := Module(Options{DataDir: dir, Clock: testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))})
	reg := newModuleTestRegistry(logger, m)
	inst, err := m.New(context.Background(), reg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := m.Start(context.Background(), reg, inst); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case <-gw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("background registration did not call gateway.Register")
	}
	gw.fireVersionMismatch()
	waitFor(t, "version mismatch warning", func() bool {
		records := handler.snapshot()
		return len(records) == 1 && records[0].level == slog.LevelWarn
	})
	if got := logger.named(); len(got) != 1 || got[0] != ModuleName {
		t.Fatalf("logger Named calls = %v, want [%q]", got, ModuleName)
	}
	svc := inst.(Service)
	if svc.Registered() {
		t.Fatal("Registered() = true after version mismatch")
	}
	if registers, _, _ := gw.counts(); registers != 1 {
		t.Fatalf("gateway Register calls = %d, want 1", registers)
	}
	if err := m.Stop(context.Background(), reg, inst); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, _, closes := gw.counts(); closes != 1 {
		t.Fatalf("gateway Close calls = %d, want 1", closes)
	}
}

func TestStartStopModuleLifecycle(t *testing.T) {
	t.Run("stop before start", func(t *testing.T) {
		dir := t.TempDir()
		gw := newFakeGateway()
		factoryCalls := useModuleGateway(t, gw)
		m := Module(Options{DataDir: dir})
		reg := core.New()
		inst, err := m.New(context.Background(), reg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := m.Stop(context.Background(), reg, inst); err != nil {
			t.Fatalf("first Stop before Start: %v", err)
		}
		if err := m.Stop(context.Background(), reg, inst); err != nil {
			t.Fatalf("second Stop before Start: %v", err)
		}
		if err := m.Start(context.Background(), reg, inst); err != nil {
			t.Fatalf("Start after Stop: %v", err)
		}
		if got := factoryCalls.Load(); got != 0 {
			t.Fatalf("gateway factory calls = %d, want 0", got)
		}
		if svc := inst.(Service); svc.Topic() != "" || svc.Registered() {
			t.Fatalf("Topic() = %q, Registered() = %v after Stop before Start", svc.Topic(), svc.Registered())
		}
		if _, err := os.Stat(topicPath(dir)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("peers.topic exists after Start following Stop: %v", err)
		}
	})

	t.Run("repeated start", func(t *testing.T) {
		dir := t.TempDir()
		writeTestTopic(t, dir, deterministicTopic)
		gw := newFakeGateway()
		factoryCalls := useModuleGateway(t, gw)
		m := Module(Options{DataDir: dir, Clock: testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))})
		reg := core.New()
		inst, err := m.New(context.Background(), reg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- m.Start(context.Background(), reg, inst)
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
		}
		if got := factoryCalls.Load(); got != 1 {
			t.Fatalf("gateway factory calls after repeated Start = %d, want 1", got)
		}
		waitFor(t, "gateway registration", func() bool {
			registers, _, _ := gw.counts()
			return registers == 1
		})
		if got := inst.(Service).Topic(); got != deterministicTopic {
			t.Fatalf("Topic() = %q, want %q", got, deterministicTopic)
		}
		if err := m.Stop(context.Background(), reg, inst); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if _, _, closes := gw.counts(); closes != 1 {
			t.Fatalf("gateway Close calls = %d, want 1", closes)
		}
	})

	t.Run("stop waits for background and repeats", func(t *testing.T) {
		dir := t.TempDir()
		writeTestTopic(t, dir, deterministicTopic)
		gw := newFakeGateway()
		joinEntered := make(chan struct{})
		joinRelease := make(chan struct{})
		gw.setJoinFn(func(ctx context.Context, _ string) error {
			close(joinEntered)
			<-joinRelease
			return ctx.Err()
		})
		useModuleGateway(t, gw)
		m := Module(Options{DataDir: dir, Clock: testclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))})
		reg := core.New()
		inst, err := m.New(context.Background(), reg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		stopWait := make(chan struct{})
		inst.(*service).onStopWaitHook = func() { close(stopWait) }
		if err := m.Start(context.Background(), reg, inst); err != nil {
			t.Fatalf("Start: %v", err)
		}
		select {
		case <-gw.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("background registration did not call gateway.Register")
		}
		gw.fireRegistered(context.Background())
		select {
		case <-joinEntered:
		case <-time.After(2 * time.Second):
			t.Fatal("join was not attempted")
		}

		stopErrs := make(chan error, 2)
		for i := 0; i < 2; i++ {
			go func() {
				stopErrs <- m.Stop(context.Background(), reg, inst)
			}()
		}
		select {
		case <-stopWait:
		case <-time.After(2 * time.Second):
			t.Fatal("Stop did not start waiting for the background")
		}
		select {
		case err := <-stopErrs:
			t.Fatalf("Stop returned %v before background exited", err)
		default:
		}
		if _, _, closes := gw.counts(); closes != 0 {
			t.Fatalf("gateway Close calls while background running = %d, want 0", closes)
		}

		close(joinRelease)
		for i := 0; i < 2; i++ {
			select {
			case err := <-stopErrs:
				if err != nil {
					t.Fatalf("Stop: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Stop did not return after background exited")
			}
		}
		if _, _, closes := gw.counts(); closes != 1 {
			t.Fatalf("gateway Close calls = %d, want 1", closes)
		}
		if err := m.Stop(context.Background(), reg, inst); err != nil {
			t.Fatalf("repeated Stop: %v", err)
		}
		if _, _, closes := gw.counts(); closes != 1 {
			t.Fatalf("gateway Close calls after repeated Stop = %d, want 1", closes)
		}
	})
}
