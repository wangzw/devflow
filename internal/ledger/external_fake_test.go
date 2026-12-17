package ledger

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/external"
)

type changeSizeKey struct{}

// TestFakeExternalChangeSizeRecordsCall checks the fake records the call and passes its arguments to the callback.
func TestFakeExternalChangeSizeRecordsCall(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	want := external.Size{
		Base:        "1111111",
		BaseDerived: true,
		Commits:     []string{"2222222", "1111111"},
		Code:        external.Lines{Files: 2, Added: 10, Deleted: 3},
		Test:        external.Lines{Files: 1, Added: 4},
		Docs:        external.Lines{Files: 1, Deleted: 2},
		Generated:   external.Lines{Files: 1},
		Rules:       1,
	}
	ctx := context.WithValue(t.Context(), changeSizeKey{}, "marker")
	f.external.ChangeSizeFn = func(gotCtx context.Context, id external.ProjectID, tip, base string) (external.Size, error) {
		if gotCtx.Value(changeSizeKey{}) != "marker" {
			t.Errorf("callback context marker = %v, want marker", gotCtx.Value(changeSizeKey{}))
		}
		if id != project {
			t.Errorf("callback project = %d, want %d", id, project)
		}
		if tip != "2222222" || base != "1111111" {
			t.Errorf("callback tip, base = %q, %q, want %q, %q", tip, base, "2222222", "1111111")
		}
		return want, nil
	}

	got, err := f.external.ChangeSize(ctx, project, "2222222", "1111111")
	if err != nil {
		t.Fatalf("ChangeSize: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ChangeSize = %+v, want %+v", got, want)
	}
	if n := f.external.callCount("ChangeSize"); n != 1 {
		t.Errorf("ChangeSize call count = %d, want 1", n)
	}
}

// TestFakeExternalChangeSizeReturnsCallbackError checks the fake returns the callback error and a zero Size.
func TestFakeExternalChangeSizeReturnsCallbackError(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	wantErr := errors.New("cannot compute change size")
	called := false
	f.external.ChangeSizeFn = func(ctx context.Context, id external.ProjectID, tip, base string) (external.Size, error) {
		called = true
		return external.Size{}, wantErr
	}

	got, err := f.external.ChangeSize(t.Context(), project, "2222222", "1111111")
	if !errors.Is(err, wantErr) {
		t.Fatalf("ChangeSize error = %v, want %v", err, wantErr)
	}
	if !called {
		t.Fatal("ChangeSizeFn was not called")
	}
	if !reflect.DeepEqual(got, external.Size{}) {
		t.Errorf("ChangeSize = %+v, want zero Size", got)
	}
	if n := f.external.callCount("ChangeSize"); n != 1 {
		t.Errorf("ChangeSize call count = %d, want 1", n)
	}
}

// TestFakeExternalChangeSizeReportsInsideWrite checks a call inside a write transaction is reported and skips the callback.
func TestFakeExternalChangeSizeReportsInsideWrite(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	recorder := &recordingTB{TB: t}
	old := f.external.t
	f.external.t = recorder
	defer func() { f.external.t = old }()
	called := false
	f.external.ChangeSizeFn = func(ctx context.Context, id external.ProjectID, tip, base string) (external.Size, error) {
		called = true
		return external.Size{}, nil
	}

	err := f.svc.write(t.Context(), f.clock.Now(), func(w *writer) error {
		_, callErr := f.external.ChangeSize(t.Context(), project, "2222222", "1111111")
		return callErr
	})
	if err != nil {
		t.Fatalf("write calling external service: %v", err)
	}
	if called {
		t.Fatal("ChangeSizeFn was called inside a write transaction")
	}
	reports := recorder.recorded()
	if len(reports) == 0 {
		t.Fatal("ChangeSize inside a write transaction was not reported")
	}
	if !strings.Contains(reports[0], "must run outside a write transaction") {
		t.Errorf("report = %q, want the outside-transaction error", reports[0])
	}
	if n := f.external.callCount("ChangeSize"); n != 1 {
		t.Errorf("ChangeSize call count = %d, want 1", n)
	}
}

// TestFakeExternalChangeSizeDefaultZero checks the fake returns a zero Size when no callback is set.
func TestFakeExternalChangeSizeDefaultZero(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")

	got, err := f.external.ChangeSize(t.Context(), project, "2222222", "1111111")
	if err != nil {
		t.Fatalf("ChangeSize: %v", err)
	}
	if !reflect.DeepEqual(got, external.Size{}) {
		t.Errorf("ChangeSize = %+v, want zero Size", got)
	}
	if n := f.external.callCount("ChangeSize"); n != 1 {
		t.Errorf("ChangeSize call count = %d, want 1", n)
	}
}
