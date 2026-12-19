package ledger

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/external"
)

type blameKey struct{}

// TestFakeExternalBlameRecordsCall checks the fake records the call and passes its arguments to the callback.
func TestFakeExternalBlameRecordsCall(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	want := []external.Blamed{
		{Commit: "2222222222222222222222222222222222222222", Lines: 3},
		{Commit: "1111111111111111111111111111111111111111", Lines: 1},
	}
	ctx := context.WithValue(t.Context(), blameKey{}, "marker")
	f.external.BlameFn = func(gotCtx context.Context, id external.ProjectID, commit string) ([]external.Blamed, error) {
		if gotCtx.Value(blameKey{}) != "marker" {
			t.Errorf("callback context marker = %v, want marker", gotCtx.Value(blameKey{}))
		}
		if id != project {
			t.Errorf("callback project = %d, want %d", id, project)
		}
		if commit != "2222222" {
			t.Errorf("callback commit = %q, want %q", commit, "2222222")
		}
		return want, nil
	}

	got, err := f.external.Blame(ctx, project, "2222222")
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Blame = %+v, want %+v", got, want)
	}
	if n := f.external.callCount("Blame"); n != 1 {
		t.Errorf("Blame call count = %d, want 1", n)
	}
}

// TestFakeExternalBlameReturnsCallbackError checks the fake returns the callback error.
func TestFakeExternalBlameReturnsCallbackError(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	wantErr := errors.New("cannot blame commit")
	called := false
	f.external.BlameFn = func(ctx context.Context, id external.ProjectID, commit string) ([]external.Blamed, error) {
		called = true
		return nil, wantErr
	}

	got, err := f.external.Blame(t.Context(), project, "2222222")
	if !errors.Is(err, wantErr) {
		t.Fatalf("Blame error = %v, want %v", err, wantErr)
	}
	if !called {
		t.Fatal("BlameFn was not called")
	}
	if len(got) != 0 {
		t.Errorf("Blame = %+v, want empty", got)
	}
	if n := f.external.callCount("Blame"); n != 1 {
		t.Errorf("Blame call count = %d, want 1", n)
	}
}

// TestFakeExternalBlameReportsInsideWrite checks a call inside a write transaction is reported and skips the callback.
func TestFakeExternalBlameReportsInsideWrite(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	recorder := &recordingTB{TB: t}
	old := f.external.t
	f.external.t = recorder
	defer func() { f.external.t = old }()
	called := false
	f.external.BlameFn = func(ctx context.Context, id external.ProjectID, commit string) ([]external.Blamed, error) {
		called = true
		return nil, nil
	}

	var got []external.Blamed
	err := f.svc.write(t.Context(), f.clock.Now(), func(w *writer) error {
		var callErr error
		got, callErr = f.external.Blame(t.Context(), project, "2222222")
		return callErr
	})
	if err != nil {
		t.Fatalf("write calling external service: %v", err)
	}
	if got == nil {
		t.Error("Blame inside a write transaction = nil, want non-nil empty slice")
	} else if len(got) != 0 {
		t.Errorf("Blame inside a write transaction = %+v, want empty", got)
	}
	if called {
		t.Fatal("BlameFn was called inside a write transaction")
	}
	reports := recorder.recorded()
	if len(reports) == 0 {
		t.Fatal("Blame inside a write transaction was not reported")
	}
	if !strings.Contains(reports[0], "must run outside a write transaction") {
		t.Errorf("report = %q, want the outside-transaction error", reports[0])
	}
	if n := f.external.callCount("Blame"); n != 1 {
		t.Errorf("Blame call count = %d, want 1", n)
	}
}

// TestFakeExternalBlameDefaultEmpty checks the fake returns an empty result when no callback is set.
func TestFakeExternalBlameDefaultEmpty(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")

	got, err := f.external.Blame(t.Context(), project, "2222222")
	if err != nil {
		t.Fatalf("Blame: %v", err)
	}
	if got == nil {
		t.Error("Blame = nil, want non-nil empty slice")
	} else if len(got) != 0 {
		t.Errorf("Blame = %+v, want empty", got)
	}
	if n := f.external.callCount("Blame"); n != 1 {
		t.Errorf("Blame call count = %d, want 1", n)
	}
}
