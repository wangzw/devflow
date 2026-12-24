package evals

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newGateTestWorld(t *testing.T) *World {
	t.Helper()
	return &World{t: t, tempRoot: t.TempDir()}
}

func waitForGateDirEmpty(t *testing.T, dir string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		entries, err := os.ReadDir(dir)
		if err == nil && len(entries) == 0 {
			return
		}
		if err != nil && errors.Is(err, os.ErrNotExist) {
			return
		}
		if !time.Now().Before(deadline) {
			var names []string
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			t.Fatalf("gate directory %s still contains %v (read error %v)", dir, names, err)
		}
		time.Sleep(gatePollInterval)
	}
}

func waitForNoGateGoroutines(t *testing.T, baseline int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		stack := string(buf[:n])
		active := strings.Contains(stack, "(*gateService).run")
		count := runtime.NumGoroutine()
		if !active && count <= baseline {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("gate service left goroutines running: count=%d baseline=%d active=%v", count, baseline, active)
		}
		time.Sleep(gatePollInterval)
	}
}

// TestGateDisabledByDefault checks that a world without EnableGate has no gate directory, starts no service, and treats client waits as no-ops.
func TestGateDisabledByDefault(t *testing.T) {
	w := newGateTestWorld(t)
	expectedDir, err := gateDirForTemp(w.tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	if w.gateEnabled() {
		t.Fatal("gate is enabled before EnableGate")
	}
	if dir := w.gateDir(); dir != "" {
		t.Fatalf("gateDir() = %q before EnableGate, want empty", dir)
	}
	if err = w.startGateService(); err != nil {
		t.Fatalf("startGateService() on disabled world: %v", err)
	}
	if w.gateServiceRunning() {
		t.Fatal("gate service is running after startGateService() on disabled world")
	}
	if _, err := os.Stat(expectedDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("gate directory %s exists or could not be checked: %v", expectedDir, err)
	}
	start := time.Now()
	if err := waitGateTool(w.gateDir(), "notify.events", 2*time.Second); err != nil {
		t.Fatalf("waitGateTool() with empty gate directory: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("waitGateTool() with empty gate directory waited for %s", elapsed)
	}
	w.stopGateService()
	if _, err := os.Stat(expectedDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("gate directory %s exists after stop on disabled world: %v", expectedDir, err)
	}
}

// TestGateEnabledCreatesDirAndDispatches checks explicit opt-in, handler dispatch with the tool request name, request cleanup, and stop cleanup.
func TestGateEnabledCreatesDirAndDispatches(t *testing.T) {
	w := newGateTestWorld(t)
	dir, err := gateDirForTemp(w.tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	w.EnableGate(func(_ *World, tool string) {
		mu.Lock()
		got = append(got, tool)
		mu.Unlock()
	})
	if !w.gateEnabled() {
		t.Fatal("gate is not enabled after EnableGate")
	}
	if gotDir := w.gateDir(); gotDir != dir {
		t.Fatalf("gateDir() = %q, want %q", gotDir, dir)
	}
	if _, err = os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("gate directory %s created before service start: %v", dir, err)
	}
	if err = w.startGateService(); err != nil {
		t.Fatalf("startGateService(): %v", err)
	}
	if !w.gateServiceRunning() {
		t.Fatal("gate service is not running after startGateService")
	}
	if info, statErr := os.Stat(dir); statErr != nil || !info.IsDir() {
		t.Fatalf("gate directory %s not created: %v", dir, statErr)
	}
	for _, tool := range []string{"notify.events", "ledger.show"} {
		if err = waitGateTool(dir, tool, 5*time.Second); err != nil {
			t.Fatalf("waitGateTool(%q): %v", tool, err)
		}
	}
	waitForGateDirEmpty(t, dir, time.Second)
	mu.Lock()
	gotCopy := append([]string(nil), got...)
	mu.Unlock()
	if len(gotCopy) != 2 || gotCopy[0] != "tool:notify.events" || gotCopy[1] != "tool:ledger.show" {
		t.Fatalf("handler requests = %v, want [tool:notify.events tool:ledger.show]", gotCopy)
	}
	w.stopGateService()
	if w.gateServiceRunning() {
		t.Fatal("gate service is still running after stopGateService")
	}
	if _, err = os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("gate directory %s still exists after stopGateService: %v", dir, err)
	}
}

// TestGateProcessesRequestsSequentially checks that queued requests run one at a time in request order without overlap.
func TestGateProcessesRequestsSequentially(t *testing.T) {
	w := newGateTestWorld(t)
	dir, err := gateDirForTemp(w.tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	firstEntered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	var mu sync.Mutex
	var order []string
	active := 0
	maxActive := 0
	w.EnableGate(func(_ *World, tool string) {
		mu.Lock()
		active++
		if active > maxActive {
			maxActive = active
		}
		order = append(order, tool)
		first := tool == "tool:first"
		mu.Unlock()
		if first {
			close(firstEntered)
			<-release
		}
		mu.Lock()
		active--
		mu.Unlock()
	})
	if err = w.startGateService(); err != nil {
		t.Fatalf("startGateService(): %v", err)
	}
	defer w.stopGateService()
	defer releaseFn()
	req1, err := sendGateRequest(dir, "tool:first")
	if err != nil {
		t.Fatalf("sendGateRequest(first): %v", err)
	}
	select {
	case <-firstEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("first gate request did not enter its handler")
	}
	req2, err := sendGateRequest(dir, "tool:second")
	if err != nil {
		t.Fatalf("sendGateRequest(second): %v", err)
	}
	releaseFn()
	if err := waitGateResponse(req1, 5*time.Second); err != nil {
		t.Fatalf("waitGateResponse(first): %v", err)
	}
	if err := waitGateResponse(req2, 5*time.Second); err != nil {
		t.Fatalf("waitGateResponse(second): %v", err)
	}
	waitForGateDirEmpty(t, dir, time.Second)
	mu.Lock()
	got := append([]string(nil), order...)
	gotMax := maxActive
	mu.Unlock()
	if gotMax != 1 {
		t.Fatalf("maximum concurrent gate handlers = %d, want 1", gotMax)
	}
	if len(got) != 2 || got[0] != "tool:first" || got[1] != "tool:second" {
		t.Fatalf("handler order = %v, want [tool:first tool:second]", got)
	}
}

// TestGateHandlerPanicPropagates checks that a handler panic reaches the requester as error text while the service continues handling requests.
func TestGateHandlerPanicPropagates(t *testing.T) {
	w := newGateTestWorld(t)
	dir, err := gateDirForTemp(w.tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	w.EnableGate(func(_ *World, tool string) {
		if tool == "tool:explode" {
			panic("boom")
		}
		mu.Lock()
		got = append(got, tool)
		mu.Unlock()
	})
	if err = w.startGateService(); err != nil {
		t.Fatalf("startGateService(): %v", err)
	}
	defer w.stopGateService()
	err = waitGateTool(dir, "explode", 5*time.Second)
	if err == nil {
		t.Fatal("waitGateTool(explode) succeeded after handler panic")
	}
	text := err.Error()
	for _, want := range []string{"tool:explode", "handler panic", "boom"} {
		if !strings.Contains(text, want) {
			t.Fatalf("panic error %q does not contain %q", text, want)
		}
	}
	waitForGateDirEmpty(t, dir, time.Second)
	if err := waitGateTool(dir, "after-panic", 5*time.Second); err != nil {
		t.Fatalf("waitGateTool(after-panic): %v", err)
	}
	waitForGateDirEmpty(t, dir, time.Second)
	mu.Lock()
	gotCopy := append([]string(nil), got...)
	mu.Unlock()
	if len(gotCopy) != 1 || gotCopy[0] != "tool:after-panic" {
		t.Fatalf("handler requests after panic = %v, want [tool:after-panic]", gotCopy)
	}
}

// TestGateStopStopsServiceAndCleansUp checks that stopping the service removes its goroutine and files and no longer processes requests.
func TestGateStopStopsServiceAndCleansUp(t *testing.T) {
	baseline := runtime.NumGoroutine()
	w := newGateTestWorld(t)
	dir, err := gateDirForTemp(w.tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	w.EnableGate(func(_ *World, _ string) {
		calls.Add(1)
	})
	if err = w.startGateService(); err != nil {
		t.Fatalf("startGateService(): %v", err)
	}
	if err = waitGateTool(dir, "one", 5*time.Second); err != nil {
		t.Fatalf("waitGateTool(one): %v", err)
	}
	waitForGateDirEmpty(t, dir, time.Second)
	w.stopGateService()
	w.stopGateService()
	if w.gateServiceRunning() {
		t.Fatal("gate service is still running after stopGateService")
	}
	if _, err = os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("gate directory %s still exists after stop: %v", dir, err)
	}
	waitForNoGateGoroutines(t, baseline, 2*time.Second)
	if err = os.MkdirAll(dir, gateDirPerm); err != nil {
		t.Fatalf("recreating gate directory for stopped-service check: %v", err)
	}
	req, err := sendGateRequest(dir, "tool:after-stop")
	if err != nil {
		t.Fatalf("sendGateRequest(after-stop): %v", err)
	}
	err = waitGateResponse(req, 40*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("waitGateResponse after stop = %v, want timeout error", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler calls after stop = %d, want 1", got)
	}
	waitForGateDirEmpty(t, dir, time.Second)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("removing recreated gate directory: %v", err)
	}
}

// TestWaitGateTimeoutCleansUp checks that an unanswered request times out with a clear error and leaves no files, including when the handler outlives the wait.
func TestWaitGateTimeoutCleansUp(t *testing.T) {
	t.Run("NoService", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "gate")
		if err := os.MkdirAll(dir, gateDirPerm); err != nil {
			t.Fatal(err)
		}
		err := waitGateTool(dir, "never", 40*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "tool:never") {
			t.Fatalf("waitGateTool(never) = %v, want timeout error naming tool:never", err)
		}
		entries, readErr := os.ReadDir(dir)
		if readErr != nil || len(entries) != 0 {
			t.Fatalf("gate directory after timeout has entries %v (read error %v)", entries, readErr)
		}
	})

	t.Run("RunningService", func(t *testing.T) {
		w := newGateTestWorld(t)
		dir, err := gateDirForTemp(w.tempRoot)
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
		handlerDone := make(chan struct{})
		w.EnableGate(func(_ *World, tool string) {
			if tool != "tool:blocked" {
				return
			}
			close(entered)
			<-release
			close(handlerDone)
		})
		if err = w.startGateService(); err != nil {
			t.Fatalf("startGateService(): %v", err)
		}
		defer w.stopGateService()
		defer releaseFn()
		result := make(chan error, 1)
		go func() {
			result <- waitGateTool(dir, "blocked", 40*time.Millisecond)
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("blocked gate request did not enter its handler")
		}
		err = <-result
		if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "tool:blocked") {
			t.Fatalf("waitGateTool(blocked) = %v, want timeout error naming tool:blocked", err)
		}
		waitForGateDirEmpty(t, dir, time.Second)
		releaseFn()
		select {
		case <-handlerDone:
		case <-time.After(5 * time.Second):
			t.Fatal("blocked gate handler did not finish after release")
		}
		if err := waitGateTool(dir, "after-timeout", 5*time.Second); err != nil {
			t.Fatalf("waitGateTool(after-timeout): %v", err)
		}
		waitForGateDirEmpty(t, dir, time.Second)
	})
}

// TestGateHandlerGoexitReportsErrorAndKeepsService checks that a handler that
// terminates with runtime.Goexit, such as a failed test wait, produces a
// non-empty error ack while the gate service keeps handling requests.
func TestGateHandlerGoexitReportsErrorAndKeepsService(t *testing.T) {
	w := newGateTestWorld(t)
	dir, err := gateDirForTemp(w.tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	w.EnableGate(func(_ *World, tool string) {
		if tool == "tool:goexit" {
			runtime.Goexit()
		}
	})
	if err = w.startGateService(); err != nil {
		t.Fatalf("startGateService(): %v", err)
	}
	defer w.stopGateService()
	err = waitGateTool(dir, "goexit", 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "handler aborted") {
		t.Fatalf("waitGateTool(goexit) = %v, want handler aborted error", err)
	}
	waitForGateDirEmpty(t, dir, time.Second)
	if err := waitGateTool(dir, "after-goexit", 5*time.Second); err != nil {
		t.Fatalf("waitGateTool(after-goexit): %v", err)
	}
	if !w.gateServiceRunning() {
		t.Fatal("gate service stopped after a handler Goexit")
	}
}

// TestGateHandlerWaitTimeoutReturnsErrorAck checks that a handler condition
// wait timeout returns an error rather than calling t.Fatalf, is reported as a
// non-empty ack, and leaves the gate service running.
func TestGateHandlerWaitTimeoutReturnsErrorAck(t *testing.T) {
	w := newGateTestWorld(t)
	dir, err := gateDirForTemp(w.tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.waitTimeout = 30 * time.Millisecond
	w.mu.Unlock()
	w.EnableGate(func(w *World, tool string) {
		if tool != "tool:wait-timeout" {
			return
		}
		if waitErr := w.waitForError("never satisfied condition", func() bool { return false }); waitErr != nil {
			panic(waitErr)
		}
	})
	if err = w.startGateService(); err != nil {
		t.Fatalf("startGateService(): %v", err)
	}
	defer w.stopGateService()
	err = waitGateTool(dir, "wait-timeout", 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "never satisfied condition") {
		t.Fatalf("waitGateTool(wait-timeout) = %v, want timeout error naming the condition", err)
	}
	waitForGateDirEmpty(t, dir, time.Second)
	if err := waitGateTool(dir, "after-timeout", 5*time.Second); err != nil {
		t.Fatalf("waitGateTool(after-timeout): %v", err)
	}
	if !w.gateServiceRunning() {
		t.Fatal("gate service stopped after a handler wait timeout")
	}
}

// TestGateShutdownBoundedWhileHandlerBlocked checks that stopping the service
// while a handler is blocked returns promptly and the handler can finish after
// its waiter is released.
func TestGateShutdownBoundedWhileHandlerBlocked(t *testing.T) {
	baseline := runtime.NumGoroutine()
	w := newGateTestWorld(t)
	dir, err := gateDirForTemp(w.tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	handlerDone := make(chan struct{})
	w.EnableGate(func(_ *World, tool string) {
		if tool != "tool:blocked" {
			return
		}
		close(entered)
		<-release
		close(handlerDone)
	})
	if err = w.startGateService(); err != nil {
		t.Fatalf("startGateService(): %v", err)
	}
	req, err := sendGateRequest(dir, "tool:blocked")
	if err != nil {
		t.Fatalf("sendGateRequest(blocked): %v", err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked gate request did not enter its handler")
	}
	start := time.Now()
	done := make(chan struct{})
	go func() {
		w.stopGateService()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stopGateService blocked while a handler was waiting")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stopGateService took %s, want bounded prompt shutdown", elapsed)
	}
	close(release)
	select {
	case <-handlerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked handler did not finish after release")
	}
	req.cleanup()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("gate directory %s still exists after stop: %v", dir, err)
	}
	waitForNoGateGoroutines(t, baseline, 2*time.Second)
}

// TestGateConcurrentRequestsSerialized checks that concurrent requesters are
// handled one at a time in request-file order without races.
func TestGateConcurrentRequestsSerialized(t *testing.T) {
	w := newGateTestWorld(t)
	dir, err := gateDirForTemp(w.tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []string
	active := 0
	maxActive := 0
	w.EnableGate(func(_ *World, tool string) {
		mu.Lock()
		active++
		if active > maxActive {
			maxActive = active
		}
		order = append(order, tool)
		mu.Unlock()
		for i := 0; i < 1000; i++ {
			runtime.Gosched()
		}
		mu.Lock()
		active--
		mu.Unlock()
	})
	if err = w.startGateService(); err != nil {
		t.Fatalf("startGateService(): %v", err)
	}
	defer w.stopGateService()
	const requests = 8
	reqs := make([]gateRequest, requests)
	var wg sync.WaitGroup
	errs := make(chan error, requests)
	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			req, sendErr := sendGateRequest(dir, fmt.Sprintf("tool:req-%d", index))
			if sendErr != nil {
				errs <- sendErr
				return
			}
			reqs[index] = req
		}(i)
	}
	wg.Wait()
	close(errs)
	for sendErr := range errs {
		t.Fatalf("sendGateRequest: %v", sendErr)
	}
	var responseWG sync.WaitGroup
	responseErrs := make(chan error, requests)
	for i := range reqs {
		responseWG.Add(1)
		go func(req gateRequest) {
			defer responseWG.Done()
			if responseErr := waitGateResponse(req, 5*time.Second); responseErr != nil {
				responseErrs <- responseErr
			}
		}(reqs[i])
	}
	responseWG.Wait()
	close(responseErrs)
	for responseErr := range responseErrs {
		t.Fatalf("waitGateResponse: %v", responseErr)
	}
	waitForGateDirEmpty(t, dir, time.Second)
	if maxActive != 1 {
		t.Fatalf("maximum concurrent gate handlers = %d, want 1", maxActive)
	}
	mu.Lock()
	got := append([]string(nil), order...)
	mu.Unlock()
	if len(got) != requests {
		t.Fatalf("handler calls = %d, want %d", len(got), requests)
	}
	seen := map[string]bool{}
	for _, tool := range got {
		seen[tool] = true
	}
	for i := 0; i < requests; i++ {
		if name := fmt.Sprintf("tool:req-%d", i); !seen[name] {
			t.Errorf("handler did not receive %s: %v", name, got)
		}
	}
}

// TestGateConcurrentWorldsIsolated checks that separate worlds enable and stop
// their gate services independently without cross-delivery.
func TestGateConcurrentWorldsIsolated(t *testing.T) {
	world := func(t *testing.T, label string) (*World, string, *[]string, *sync.Mutex) {
		t.Helper()
		w := newGateTestWorld(t)
		dir, err := gateDirForTemp(w.tempRoot)
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		seen := &[]string{}
		w.EnableGate(func(_ *World, tool string) {
			mu.Lock()
			*seen = append(*seen, tool)
			mu.Unlock()
		})
		if err = w.startGateService(); err != nil {
			t.Fatalf("startGateService(%s): %v", label, err)
		}
		return w, dir, seen, &mu
	}
	w1, dir1, seen1, mu1 := world(t, "one")
	w2, dir2, seen2, mu2 := world(t, "two")
	defer w1.stopGateService()
	defer w2.stopGateService()
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 2; i++ {
		wg.Add(2)
		go func(index int) {
			defer wg.Done()
			if err := waitGateTool(dir1, fmt.Sprintf("w1-%d", index), 5*time.Second); err != nil {
				errs <- err
			}
		}(i)
		go func(index int) {
			defer wg.Done()
			if err := waitGateTool(dir2, fmt.Sprintf("w2-%d", index), 5*time.Second); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent gate request: %v", err)
	}
	mu1.Lock()
	got1 := append([]string(nil), (*seen1)...)
	mu1.Unlock()
	mu2.Lock()
	got2 := append([]string(nil), (*seen2)...)
	mu2.Unlock()
	for _, tool := range got1 {
		if !strings.HasPrefix(tool, "tool:w1-") {
			t.Errorf("world one received foreign request %q", tool)
		}
	}
	for _, tool := range got2 {
		if !strings.HasPrefix(tool, "tool:w2-") {
			t.Errorf("world two received foreign request %q", tool)
		}
	}
	if len(got1) != 2 || len(got2) != 2 {
		t.Fatalf("handler requests = world1 %v, world2 %v", got1, got2)
	}
	w1.stopGateService()
	if _, err := os.Stat(dir1); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("world one gate dir still exists: %v", err)
	}
	if err := waitGateTool(dir2, "w2-after-stop", 5*time.Second); err != nil {
		t.Fatalf("world two gate after stopping world one: %v", err)
	}
}

// TestGateAckAbandonedRequestCleanup checks that an ack written for a request
// the requester already abandoned is removed instead of left as an orphan.
func TestGateAckAbandonedRequestCleanup(t *testing.T) {
	dir := t.TempDir()
	abandonedReq := filepath.Join(dir, "00000001-1.req")
	abandonedAck := filepath.Join(dir, "00000001-1.ack")
	publishGateAck(abandonedReq, abandonedAck, "late error")
	if _, err := os.Stat(abandonedAck); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan ack %s exists after publishing for an abandoned request: %v", abandonedAck, err)
	}

	liveReq := filepath.Join(dir, "00000002-1.req")
	liveAck := filepath.Join(dir, "00000002-1.ack")
	if err := os.WriteFile(liveReq, []byte("tool:x"), gateFilePerm); err != nil {
		t.Fatal(err)
	}
	publishGateAck(liveReq, liveAck, "response")
	if _, err := os.Stat(liveReq); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("request %s still exists after publish: %v", liveReq, err)
	}
	data, err := os.ReadFile(liveAck)
	if err != nil {
		t.Fatalf("reading live ack: %v", err)
	}
	if string(data) != "response" {
		t.Fatalf("live ack = %q, want response", data)
	}
}
