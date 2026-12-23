package notify

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"gorm.io/gorm"
)

type fakeAnomalyStates struct {
	mu      sync.Mutex
	closed  []int64
	err     error
	calls   int
	lastTx  *gorm.DB
	lastIDs []int64
}

func (f *fakeAnomalyStates) Closed(tx *gorm.DB, ids []int64) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.lastTx = tx
	f.lastIDs = append([]int64(nil), ids...)
	if f.err != nil {
		return nil, f.err
	}
	return append([]int64(nil), f.closed...), nil
}

func (f *fakeAnomalyStates) snapshot() (calls int, lastTx *gorm.DB, lastIDs []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.lastTx, append([]int64(nil), f.lastIDs...)
}

// TestAnomalyStatesUnsetAndSet checks SetAnomalyStates storage, closedAnomalies dispatch, nil reset, and unset behavior.
func TestAnomalyStatesUnsetAndSet(t *testing.T) {
	t.Parallel()
	m := &module{}

	if got := m.anomalyStates(); got != nil {
		t.Fatalf("anomalyStates before set = %#v, want nil", got)
	}
	closed, ok, err := m.closedAnomalies(nil, []int64{1, 2})
	if err != nil || ok || closed != nil {
		t.Fatalf("closedAnomalies unset = (%v, %v, %v), want (nil, false, nil)", closed, ok, err)
	}

	fake := &fakeAnomalyStates{closed: []int64{2}}
	m.SetAnomalyStates(fake)
	if got := m.anomalyStates(); got != fake {
		t.Fatalf("anomalyStates after set = %#v, want the installed implementation", got)
	}
	tx := &gorm.DB{}
	closed, ok, err = m.closedAnomalies(tx, []int64{1, 2, 3})
	if err != nil {
		t.Fatalf("closedAnomalies: %v", err)
	}
	if !ok || !slices.Equal(closed, []int64{2}) {
		t.Fatalf("closedAnomalies = (%v, %v), want ([2], true)", closed, ok)
	}
	calls, lastTx, lastIDs := fake.snapshot()
	if calls != 1 || lastTx != tx || !slices.Equal(lastIDs, []int64{1, 2, 3}) {
		t.Errorf("Closed call = (calls=%d, tx=%p, ids=%v), want (1, %p, [1 2 3])", calls, lastTx, lastIDs, tx)
	}

	closed, ok, err = m.closedAnomalies(tx, nil)
	if err != nil || ok || closed != nil {
		t.Errorf("closedAnomalies empty ids = (%v, %v, %v), want (nil, false, nil)", closed, ok, err)
	}
	if calls, _, _ := fake.snapshot(); calls != 1 {
		t.Errorf("Closed calls after empty ids = %d, want 1", calls)
	}

	wantErr := errors.New("closed lookup failed")
	fake.mu.Lock()
	fake.err = wantErr
	fake.mu.Unlock()
	closed, ok, err = m.closedAnomalies(tx, []int64{1})
	if !ok || !errors.Is(err, wantErr) || closed != nil {
		t.Errorf("closedAnomalies error = (%v, %v, %v), want (nil, true, %v)", closed, ok, err, wantErr)
	}

	m.SetAnomalyStates(nil)
	if got := m.anomalyStates(); got != nil {
		t.Fatalf("anomalyStates after nil set = %#v, want nil", got)
	}
	if _, ok, err := m.closedAnomalies(tx, []int64{1}); err != nil || ok {
		t.Errorf("closedAnomalies after nil set = (ok=%v, err=%v), want (false, nil)", ok, err)
	}
	if calls, _, _ := fake.snapshot(); calls != 2 {
		t.Errorf("Closed calls after nil set = %d, want 2", calls)
	}

	var nilModule *module
	nilModule.SetAnomalyStates(fake)
	if got := nilModule.anomalyStates(); got != nil {
		t.Errorf("nil module anomalyStates = %#v, want nil", got)
	}
}

// TestAnomalyStatesConcurrentSetAndRead checks SetAnomalyStates and closedAnomalies are safe under concurrent use.
func TestAnomalyStatesConcurrentSetAndRead(t *testing.T) {
	t.Parallel()
	m := &module{}
	first := &fakeAnomalyStates{closed: []int64{1}}
	second := &fakeAnomalyStates{closed: []int64{2}}
	impls := []AnomalyStates{first, second, nil}

	var wg sync.WaitGroup
	for writer := range 4 {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			for i := range 100 {
				m.SetAnomalyStates(impls[(offset+i)%len(impls)])
			}
		}(writer)
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				_ = m.anomalyStates()
				_, _, _ = m.closedAnomalies(nil, []int64{1, 2})
			}
		}()
	}
	wg.Wait()

	final := &fakeAnomalyStates{closed: []int64{1, 2}}
	m.SetAnomalyStates(final)
	closed, ok, err := m.closedAnomalies(nil, []int64{1, 2})
	if err != nil || !ok || !slices.Equal(closed, []int64{1, 2}) {
		t.Errorf("closedAnomalies after concurrent use = (%v, %v, %v), want ([1 2], true, nil)", closed, ok, err)
	}
}
