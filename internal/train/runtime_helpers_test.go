package train

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
)

func TestWI5RuntimeHelpersSyncDeadline(t *testing.T) {
	if errSyncDeadline == nil || errSyncDeadline.Error() != "train: sync deadline has passed" {
		t.Fatalf("errSyncDeadline = %v", errSyncDeadline)
	}
	if _, ok := tickDeadlineFromContext(nil); ok { //nolint:staticcheck // Tests the nil context guard.
		t.Fatal("tickDeadlineFromContext(nil) = ok")
	}
	if _, ok := tickDeadlineFromContext(context.Background()); ok {
		t.Fatal("tickDeadlineFromContext(background) = ok")
	}
	if _, ok := tickDeadlineFromContext(withSyncDeadline(context.Background(), time.Time{})); ok {
		t.Fatal("zero deadline reported as set")
	}

	deadline := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	parent := context.WithValue(context.Background(), syncDeadlineKey{}, deadline)
	ctx := withSyncDeadline(nil, deadline) //nolint:staticcheck // Tests the nil context guard.
	got, ok := tickDeadlineFromContext(ctx)
	if !ok || !got.Equal(deadline) {
		t.Fatalf("tickDeadlineFromContext = (%v, %v), want (%v, true)", got, ok, deadline)
	}
	if v := withSyncDeadline(parent, deadline).Value(syncDeadlineKey{}); !v.(time.Time).Equal(deadline) {
		t.Fatalf("parent value not preserved: %v", v)
	}

	later := deadline.Add(time.Minute)
	nested := withSyncDeadline(ctx, later)
	if got, ok := tickDeadlineFromContext(nested); !ok || !got.Equal(later) {
		t.Fatalf("nested deadline = (%v, %v), want (%v, true)", got, ok, later)
	}
	if got, ok := tickDeadlineFromContext(ctx); !ok || !got.Equal(deadline) {
		t.Fatalf("parent deadline changed: (%v, %v)", got, ok)
	}

	canceled, cancel := context.WithCancel(nested)
	cancel()
	if got, ok := tickDeadlineFromContext(canceled); !ok || !got.Equal(later) {
		t.Fatalf("canceled context deadline = (%v, %v), want (%v, true)", got, ok, later)
	}
}

func TestWI5RuntimeHelpersSyncContextClassification(t *testing.T) {
	if errSyncAbandoned == nil || errSyncAbandoned.Error() != "train: sync request abandoned" {
		t.Errorf("errSyncAbandoned = %v", errSyncAbandoned)
	}
	if errSyncTimeout == nil || errSyncTimeout.Error() != "train: sync request timed out" {
		t.Errorf("errSyncTimeout = %v", errSyncTimeout)
	}
	if errors.Is(errSyncAbandoned, errSyncTimeout) || errors.Is(errSyncTimeout, errSyncAbandoned) {
		t.Error("errSyncAbandoned and errSyncTimeout must be distinct")
	}

	withCause := func(cause error) context.Context {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(cause)
		return ctx
	}
	wrappedAbandoned := fmt.Errorf("request gone: %w", errSyncAbandoned)
	wrappedTimeout := fmt.Errorf("request late: %w", errSyncTimeout)
	wrappedStopping := fmt.Errorf("service stopping: %w", errServiceStopping)

	cases := []struct {
		name          string
		ctx           context.Context
		wantAbandoned bool
		wantStopping  bool
	}{
		{name: "nil context", ctx: nil},
		{name: "background", ctx: context.Background()},
		{name: "canceled no cause", ctx: func() context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}()},
		{name: "deadline exceeded", ctx: func() context.Context {
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()
			return ctx
		}()},
		{name: "sync abandoned cause", ctx: withCause(errSyncAbandoned), wantAbandoned: true},
		{name: "wrapped sync abandoned cause", ctx: withCause(wrappedAbandoned), wantAbandoned: true},
		{name: "sync timeout cause", ctx: withCause(errSyncTimeout), wantAbandoned: true},
		{name: "wrapped sync timeout cause", ctx: withCause(wrappedTimeout), wantAbandoned: true},
		{name: "service stopping cause", ctx: withCause(errServiceStopping), wantStopping: true},
		{name: "wrapped service stopping cause", ctx: withCause(wrappedStopping), wantStopping: true},
		{name: "unrelated cause", ctx: withCause(errors.New("other cause"))},
		{name: "canceled cause", ctx: withCause(context.Canceled)},
		{name: "deadline cause", ctx: withCause(context.DeadlineExceeded)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := syncAbandoned(tc.ctx); got != tc.wantAbandoned {
				t.Errorf("syncAbandoned() = %v, want %v", got, tc.wantAbandoned)
			}
			if got := serviceStoppingContext(tc.ctx); got != tc.wantStopping {
				t.Errorf("serviceStoppingContext() = %v, want %v", got, tc.wantStopping)
			}
		})
	}
}

func TestWI5RuntimeHelpersCancelPreviousOpenHead(t *testing.T) {
	target := targetRow{TargetHead: "T0", LastLandedHead: "L1"}
	cases := []struct {
		name   string
		target targetRow
		open   []segmentRow
		id     int64
		want   string
		wantOK bool
	}{
		{name: "missing in empty queue", target: target, open: nil, id: 1},
		{name: "missing among open", target: target, open: []segmentRow{{ID: 1, Head: "H1"}}, id: 2},
		{name: "first open uses last landed", target: target, open: []segmentRow{{ID: 1, Head: "H1"}, {ID: 2, Head: "H2"}}, id: 1, want: "L1", wantOK: true},
		{name: "first open falls back to target head", target: targetRow{TargetHead: "T0"}, open: []segmentRow{{ID: 1, Head: "H1"}}, id: 1, want: "T0", wantOK: true},
		{name: "first open with no base", target: targetRow{}, open: []segmentRow{{ID: 1, Head: "H1"}}, id: 1, want: "", wantOK: true},
		{name: "middle open uses previous lower id", target: target, open: []segmentRow{{ID: 1, Head: "H1"}, {ID: 2, Head: "H2"}, {ID: 3, Head: "H3"}}, id: 2, want: "H1", wantOK: true},
		{name: "previous ignores queue order", target: target, open: []segmentRow{{ID: 5, Head: "H5"}, {ID: 2, Head: "H2"}, {ID: 6, Head: "H6"}, {ID: 4, Head: "H4"}}, id: 6, want: "H5", wantOK: true},
		{name: "higher ids are not previous", target: target, open: []segmentRow{{ID: 2, Head: "H2"}, {ID: 5, Head: "H5"}}, id: 2, want: "L1", wantOK: true},
		{name: "middle skips higher id", target: target, open: []segmentRow{{ID: 5, Head: "H5"}, {ID: 2, Head: "H2"}, {ID: 4, Head: "H4"}}, id: 4, want: "H2", wantOK: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := cancelPreviousOpenHead(tc.target, tc.open, tc.id)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("cancelPreviousOpenHead() = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestWI5RuntimeHelpersFloorReportDuration(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want int64
	}{
		{d: -2 * time.Second, want: 0},
		{d: -1500 * time.Millisecond, want: 0},
		{d: -time.Nanosecond, want: 0},
		{d: 0, want: 0},
		{d: time.Nanosecond, want: 0},
		{d: 999 * time.Millisecond, want: 0},
		{d: time.Second, want: 1},
		{d: 1999 * time.Millisecond, want: 1},
		{d: 2 * time.Second, want: 2},
		{d: 90*time.Second + 900*time.Millisecond, want: 90},
	}
	for _, tc := range cases {
		if got := floorReportDurationSeconds(tc.d); got != tc.want {
			t.Errorf("floorReportDurationSeconds(%s) = %d, want %d", tc.d, got, tc.want)
		}
	}
}

func TestWI5RuntimeHelpersUniqueNonEmptyStrings(t *testing.T) {
	if got := uniqueNonEmptyStrings(nil); got != nil {
		t.Errorf("uniqueNonEmptyStrings(nil) = %#v, want nil", got)
	}
	if got := uniqueNonEmptyStrings([]string{}); got != nil {
		t.Errorf("uniqueNonEmptyStrings(empty) = %#v, want nil", got)
	}
	cases := []struct {
		in   []string
		want []string
	}{
		{in: []string{" ", "\t", ""}, want: []string{}},
		{in: []string{" b ", "a", "b", " a ", "", "c", "b"}, want: []string{"b", "a", "c"}},
		{in: []string{"only"}, want: []string{"only"}},
		{in: []string{"x", " x", "x ", "  x  "}, want: []string{"x"}},
	}
	for _, tc := range cases {
		got := uniqueNonEmptyStrings(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("uniqueNonEmptyStrings(%#v) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

type wi5VoidHook struct {
	calls  *[]string
	err    error
	ctxVal any
	ids    []int64
}

func (h *wi5VoidHook) SegmentsVoided(ctx context.Context, target string, segmentIDs []int64) error {
	*h.calls = append(*h.calls, "voided:"+target)
	if h.ctxVal == nil {
		h.ctxVal = ctx.Value(wi5VoidHookEpochKey{})
	}
	h.ids = append(h.ids, segmentIDs...)
	if len(segmentIDs) > 0 {
		segmentIDs[0] = 999
	}
	return h.err
}

type wi5PendingHook struct {
	calls  *[]string
	err    error
	ctxVal any
	ids    []int64
}

func (h *wi5PendingHook) PendingActions(ctx context.Context, target string, actionIDs []int64) error {
	*h.calls = append(*h.calls, "pending:"+target)
	if h.ctxVal == nil {
		h.ctxVal = ctx.Value(wi5VoidHookEpochKey{})
	}
	h.ids = append(h.ids, actionIDs...)
	if len(actionIDs) > 0 {
		actionIDs[0] = 888
	}
	return h.err
}

type wi5VoidHookEpochKey struct{}

func TestWI5RuntimeHelpersVoidHooks(t *testing.T) {
	var nilSvc *Service
	if err := nilSvc.runVoidHooks(context.Background(), "main", voidOutcome{VoidedSegments: []int64{1}}); err != nil {
		t.Errorf("nil service error = %v, want nil", err)
	}
	var calls []string
	outcome := voidOutcome{VoidedSegments: []int64{1, 2}, ActionIDs: []int64{10, 20}}
	svc := &Service{}
	if err := svc.runVoidHooks(context.Background(), "main", outcome); err != nil {
		t.Errorf("no hooks error = %v, want nil", err)
	}
	svc = &Service{
		voidSegmentHook:   &wi5VoidHook{calls: &calls},
		pendingActionHook: &wi5PendingHook{calls: &calls},
	}
	if err := svc.runVoidHooks(context.Background(), "main", voidOutcome{}); err != nil {
		t.Errorf("empty outcome error = %v, want nil", err)
	}
	if len(calls) != 0 {
		t.Errorf("empty outcome calls = %v, want none", calls)
	}

	ctx := context.WithValue(context.Background(), wi5VoidHookEpochKey{}, "epoch-1")
	record := &runtimeErrorsTestHandler{}
	svc = &Service{
		logger:            slog.New(record),
		voidSegmentHook:   &wi5VoidHook{calls: &calls},
		pendingActionHook: &wi5PendingHook{calls: &calls},
	}
	if err := svc.runVoidHooks(ctx, "main", outcome); err != nil {
		t.Fatalf("hooks error = %v, want nil", err)
	}
	if !reflect.DeepEqual(calls, []string{"voided:main", "pending:main"}) {
		t.Errorf("hook order = %v, want voided then pending", calls)
	}
	if got := svc.voidSegmentHook.(*wi5VoidHook); got.ctxVal != "epoch-1" || !reflect.DeepEqual(got.ids, []int64{1, 2}) {
		t.Errorf("void hook got ctx=%v ids=%v", got.ctxVal, got.ids)
	}
	if got := svc.pendingActionHook.(*wi5PendingHook); got.ctxVal != "epoch-1" || !reflect.DeepEqual(got.ids, []int64{10, 20}) {
		t.Errorf("pending hook got ctx=%v ids=%v", got.ctxVal, got.ids)
	}
	if !reflect.DeepEqual(outcome.VoidedSegments, []int64{1, 2}) || !reflect.DeepEqual(outcome.ActionIDs, []int64{10, 20}) {
		t.Errorf("hook mutated caller outcome: %+v", outcome)
	}

	calls = nil
	errVoid := errors.New("void boom")
	errPending := errors.New("pending boom")
	record = &runtimeErrorsTestHandler{}
	svc = &Service{
		logger:            slog.New(record),
		voidSegmentHook:   &wi5VoidHook{calls: &calls, err: errVoid},
		pendingActionHook: &wi5PendingHook{calls: &calls, err: errPending},
	}
	err := svc.runVoidHooks(ctx, "release", outcome)
	if !errors.Is(err, errVoid) || !errors.Is(err, errPending) {
		t.Fatalf("joined error = %v, want both hook errors", err)
	}
	if !strings.Contains(err.Error(), "train: segments voided hook:") ||
		!strings.Contains(err.Error(), "train: pending actions hook:") {
		t.Errorf("error text = %q", err)
	}
	if !reflect.DeepEqual(calls, []string{"voided:release", "pending:release"}) {
		t.Errorf("errors stopped hook order: %v", calls)
	}
	records := record.snapshot()
	if len(records) != 2 || records[0].msg != "train post-commit hook failed" ||
		records[0].attrs["hook"] != "segments_voided" || records[0].attrs["target"] != "release" ||
		records[1].attrs["hook"] != "pending_actions" {
		t.Errorf("hook logs = %+v", records)
	}

	calls = nil
	one := &Service{voidSegmentHook: &wi5VoidHook{calls: &calls}}
	if hookErr := one.runVoidHooks(ctx, "main", outcome); hookErr != nil {
		t.Errorf("single hook error = %v", hookErr)
	}
	if !reflect.DeepEqual(calls, []string{"voided:main"}) {
		t.Errorf("single hook calls = %v", calls)
	}

	calls = nil
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	cancelHook := &wi5VoidHook{calls: &calls, err: context.Canceled}
	canceling := &Service{voidSegmentHook: cancelHook, pendingActionHook: &wi5PendingHook{calls: &calls}}
	err = canceling.runVoidHooks(canceled, "main", outcome)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("canceled hook error = %v, want context.Canceled", err)
	}
	if !reflect.DeepEqual(calls, []string{"voided:main", "pending:main"}) {
		t.Errorf("canceled ctx calls = %v, want both hooks", calls)
	}
}

type wi5RecordingAction struct {
	seamTestAction
	calls      int
	ctx        context.Context
	tx         *gorm.DB
	repo       string
	intent     actionIntent
	created    time.Time
	id         int64
	err        error
	appendHook func()
}

func (a *wi5RecordingAction) enqueueAction(ctx context.Context, tx *gorm.DB, repo string, intent actionIntent, created time.Time) (int64, error) {
	a.calls++
	a.ctx = ctx
	a.tx = tx
	a.repo = repo
	a.intent = intent
	a.created = created
	if a.appendHook != nil {
		a.appendHook()
	}
	return a.id, a.err
}

func TestWI5RuntimeHelpersEnqueueActionIntent(t *testing.T) {
	created := time.Date(2026, 12, 20, 12, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	intent := actionIntent{
		Kind:      actionKindLand,
		Target:    "main",
		SegmentID: 42,
		Branch:    "train/feat",
		Base:      "base-sha",
		Head:      "head-sha",
		SHA:       "head-sha",
	}
	ctx := context.WithValue(context.Background(), wi5VoidHookEpochKey{}, "enqueue")
	act := &wi5RecordingAction{id: 77}
	id, err := enqueueActionIntent(ctx, nil, act, nil, "project:1", intent, created)
	if err != nil || id != 77 {
		t.Fatalf("enqueueActionIntent(act) = (%d, %v), want (77, nil)", id, err)
	}
	if act.calls != 1 || act.ctx != ctx || act.repo != "project:1" || act.repo == "" ||
		!reflect.DeepEqual(act.intent, intent) || !act.created.Equal(created) || act.tx != nil {
		t.Errorf("action runtime call = %+v", act)
	}

	boom := errors.New("enqueue boom")
	act = &wi5RecordingAction{id: 3, err: boom}
	if got, enqErr := enqueueActionIntent(ctx, nil, act, nil, "project:1", intent, created); got != 3 || !errors.Is(enqErr, boom) {
		t.Fatalf("enqueue error = (%d, %v), want (3, boom)", got, enqErr)
	}

	if got, enqErr := enqueueActionIntent(ctx, nil, nil, nil, "project:1", intent, created); enqErr == nil || got != 0 {
		t.Fatalf("nil service/store = (%d, %v), want error", got, enqErr)
	}
	if got, enqErr := enqueueActionIntent(ctx, &Service{}, nil, nil, "project:1", intent, created); enqErr == nil || got != 0 {
		t.Fatalf("nil store = (%d, %v), want error", got, enqErr)
	}

	db := newStoreTestDB(t)
	svc := &Service{
		project: external.Project{ID: 9, Name: "acme/app", Target: "main"},
		db:      db,
		store:   newStore(db),
	}
	repo := svc.repoKey()
	id, err = enqueueActionIntent(ctx, svc, nil, nil, repo, intent, created)
	if err != nil || id <= 0 {
		t.Fatalf("direct insert = (%d, %v), want positive id", id, err)
	}
	var row actionRow
	if dbErr := db.Table("train_actions").Where("id = ?", id).Take(&row).Error; dbErr != nil {
		t.Fatalf("load inserted action: %v", dbErr)
	}
	if row.Repo != repo || row.Target != "main" || row.Kind != actionKindLand ||
		row.Status != string(actionPending) || row.Finished != nil ||
		!row.Created.Equal(created) || row.Created.Location() != time.UTC {
		t.Errorf("inserted action = %+v", row)
	}
	decoded, err := decodeActionIntent(row)
	if err != nil {
		t.Fatalf("decodeActionIntent: %v", err)
	}
	want := intent
	want.Kind = actionKindLand
	if !reflect.DeepEqual(decoded, want) {
		t.Errorf("decoded intent = %#v, want %#v", decoded, want)
	}

	var rolledID int64
	rollbackErr := errors.New("rollback")
	err = db.Transaction(func(tx *gorm.DB) error {
		var txErr error
		rolledID, txErr = enqueueActionIntent(ctx, svc, nil, tx, repo, actionIntent{
			Kind: actionKindLand, Target: "main", SegmentID: 43, Head: "rolled",
		}, created)
		if txErr != nil {
			return txErr
		}
		txAct := &wi5RecordingAction{id: 3}
		if acted, txErr := enqueueActionIntent(ctx, nil, txAct, tx, repo, intent, created); txErr != nil || acted != 3 || txAct.tx != tx {
			return fmt.Errorf("transactional action runtime = (%d, %w)", acted, txErr)
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("transaction error = %v, want rollback", err)
	}
	var count int64
	if dbErr := db.Table("train_actions").Where("id = ?", rolledID).Count(&count).Error; dbErr != nil {
		t.Fatalf("count rolled action: %v", dbErr)
	}
	if count != 0 {
		t.Errorf("rolled back action count = %d, want 0", count)
	}
}
