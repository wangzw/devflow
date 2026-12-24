package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// TestNotifyStateOperationDeclared checks the notify.state descriptor: method,
// path, public access, absence of MCP tool export and the 410 failure response.
func TestNotifyStateOperationDeclared(t *testing.T) {
	t.Parallel()
	descriptor := notifyStateOperation.Descriptor()
	if descriptor.ID != "notify.state" || descriptor.Method != http.MethodGet || descriptor.Path != statePath {
		t.Errorf("operation = %s %s %s, want %s %s notify.state",
			descriptor.Method, descriptor.Path, descriptor.ID, http.MethodGet, statePath)
	}
	if descriptor.Access != speedhttp.AccessPublic {
		t.Errorf("access = %v, want public", descriptor.Access)
	}
	if descriptor.Tool != nil {
		t.Errorf("tool = %+v, want nil (not exported as an MCP tool)", descriptor.Tool)
	}
	if descriptor.Request != nil {
		t.Errorf("request = %+v, want nil", descriptor.Request)
	}
	if descriptor.Summary == "" || descriptor.Description == "" {
		t.Error("summary or description is empty, want English text")
	}
	statuses := make([]int, 0, len(descriptor.Responses))
	goneCount := 0
	for _, response := range descriptor.Responses {
		statuses = append(statuses, response.Status)
		if response.Status != http.StatusGone {
			continue
		}
		goneCount++
		if response.Description != "The identifier was taken over by another session, or the cursor has expired" {
			t.Errorf("410 description = %q, want the generic 410 description", response.Description)
		}
		if response.ProblemType != "" {
			t.Errorf("410 ProblemType = %q, want empty", response.ProblemType)
		}
	}
	if goneCount != 1 {
		t.Errorf("responses %v declare %d 410 responses, want 1", statuses, goneCount)
	}
	okCount := 0
	for _, response := range descriptor.Responses {
		if response.Status == http.StatusOK {
			okCount++
			if response.Body == nil || response.Body.MediaType != "application/json" {
				t.Errorf("200 body = %+v, want application/json", response.Body)
			}
		}
	}
	if okCount != 1 {
		t.Errorf("responses %v declare %d 200 responses, want 1", statuses, okCount)
	}
}

// TestNotifyStateHandler checks that a successful call returns the session
// name and that Require errors pass through unchanged and map to their apperr
// statuses over HTTP.
func TestNotifyStateHandler(t *testing.T) {
	t.Parallel()
	t.Run("success", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")

		out, err := f.mod.state(t.Context(), struct{}{})
		if err != nil {
			t.Fatalf("notify.state: %v", err)
		}
		if out.Session != "engineer-1" {
			t.Errorf("session = %q, want engineer-1", out.Session)
		}
		if f.session.requireCallCount() != 1 {
			t.Errorf("Require calls = %d, want 1", f.session.requireCallCount())
		}
		if f.session.namesCallCount() != 0 {
			t.Errorf("Names calls = %d, want 0", f.session.namesCallCount())
		}
		body, err := json.Marshal(out)
		if err != nil {
			t.Fatalf("marshal output: %v", err)
		}
		if got := string(body); got != `{"session":"engineer-1"}` {
			t.Errorf("response = %s, want {\"session\":\"engineer-1\"}", got)
		}
	})

	errorCases := []struct {
		name       string
		err        error
		wantCode   apperr.Code
		wantStatus int
		wantType   string
	}{
		{
			name:       "no session key",
			err:        apperr.New(apperr.NoSessionKey, "missing session key"),
			wantCode:   apperr.NoSessionKey,
			wantStatus: http.StatusUnauthorized,
			wantType:   "urn:devflow:no-session-key",
		},
		{
			name:       "not registered",
			err:        apperr.New(apperr.NotRegistered, "session is not registered"),
			wantCode:   apperr.NotRegistered,
			wantStatus: http.StatusUnauthorized,
			wantType:   "urn:devflow:not-registered",
		},
		{
			name:       "taken over",
			err:        apperr.New(apperr.TakenOver, "session key was taken over"),
			wantCode:   apperr.TakenOver,
			wantStatus: http.StatusGone,
			wantType:   "urn:devflow:taken-over",
		},
		{
			name:       "internal error",
			err:        errors.New("database unavailable"),
			wantStatus: http.StatusInternalServerError,
			wantType:   "urn:devflow:internal",
		},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newEventsToolFixture(t)
			f.setCaller(7, "engineer-1")
			f.session.setRequireErr(tc.err)

			out, err := f.mod.state(t.Context(), struct{}{})
			if tc.wantCode != "" {
				if !errors.Is(err, tc.err) {
					t.Fatalf("error = %v, want the Require error unchanged", err)
				}
				var problem *apperr.Error
				if !errors.As(err, &problem) || problem.Code != tc.wantCode {
					t.Fatalf("error = %v, want code %s", err, tc.wantCode)
				}
			} else if err == nil || !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want the internal error unchanged", err)
			}
			if out != (notifyStateOutput{}) {
				t.Errorf("output on error = %+v, want zero", out)
			}

			withEventsToolHTTPAssembly(t, f.clock, f.assembly, f.session, func(_ context.Context, dispatcher speedhttp.Dispatcher) {
				status, body := eventsToolDispatch(t, dispatcher, http.MethodGet, stateRoutePath, nil, nil)
				if status != tc.wantStatus {
					t.Fatalf("GET %s answered %d, want %d; body %s", stateRoutePath, status, tc.wantStatus, body)
				}
				var problem struct {
					Type   string `json:"type"`
					Status int    `json:"status"`
				}
				if err := json.Unmarshal(body, &problem); err != nil {
					t.Fatalf("decode problem %s: %v", body, err)
				}
				if problem.Type != tc.wantType || problem.Status != tc.wantStatus {
					t.Errorf("problem = %+v, want type %s status %d", problem, tc.wantType, tc.wantStatus)
				}
			})
		})
	}
}

type stateRow map[string]any

func stateTableRows(t *testing.T, db *gorm.DB, table, orderBy string) []stateRow {
	t.Helper()
	rows, err := db.Raw("SELECT * FROM " + table + " ORDER BY " + orderBy).Rows()
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("close %s rows: %v", table, closeErr)
		}
	}()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}
	var out []stateRow
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		row := make(stateRow, len(columns))
		for i, name := range columns {
			row[name] = values[i]
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s: %v", table, err)
	}
	return out
}

// TestNotifyStateReadOnlyAndNoSideEffects checks that notify.state runs
// Require once in a read-only transaction where writes are refused, leaves
// notify_reads, notification_recipients and notifications unchanged and
// triggers no wake send.
func TestNotifyStateReadOnlyAndNoSideEffects(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	peer := newFakePeers(clk)
	peer.SetRegistered(true)
	m, db := newWakeModule(t, clk, peer)
	sess, ok := m.session.(*fakeSession)
	if !ok {
		t.Fatalf("module session = %T, want *fakeSession", m.session)
	}
	sess.setCaller(session.Caller{
		Session: session.Session{ID: 1, Name: "engineer-1"},
		Key:     "engineer-1",
	})
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedWakeNotice(t, db, now, 1, 2)
	if err := db.Exec(`INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)`, 1, now).Error; err != nil {
		t.Fatalf("insert notify_reads: %v", err)
	}

	var hookWriteErr error
	sess.setRequireHook(func(_ context.Context, tx *gorm.DB) {
		if hookWriteErr != nil {
			return
		}
		hookWriteErr = tx.Exec(
			`INSERT INTO notifications (event, at, text, data, created_at) VALUES (?, ?, ?, ?, ?)`,
			"anomaly", now, "must not be written", `{}`, now,
		).Error
	})

	beforeReads := stateTableRows(t, db, "notify_reads", "session_id")
	beforeRecipients := stateTableRows(t, db, "notification_recipients", "session_id, number")
	beforeNotifications := stateTableRows(t, db, "notifications", "number")

	out, err := m.state(t.Context(), struct{}{})
	if err != nil {
		t.Fatalf("notify.state: %v", err)
	}
	if out.Session != "engineer-1" {
		t.Errorf("session = %q, want engineer-1", out.Session)
	}
	if sess.requireCallCount() != 1 {
		t.Errorf("Require calls = %d, want 1", sess.requireCallCount())
	}
	if hookWriteErr == nil {
		t.Fatal("writing inside Require's transaction succeeded, want refusal in a read-only transaction")
	}
	msg := strings.ToLower(hookWriteErr.Error())
	if !strings.Contains(msg, "readonly") && !strings.Contains(msg, "read-only") {
		t.Errorf("write error = %v, want a read-only refusal", hookWriteErr)
	}
	handle := sess.lastRequireHandle()
	if handle == nil {
		t.Fatal("Require did not receive a transaction handle")
	}
	if marker, ok := handle.Statement.ConnPool.(interface{ IsWriteTransaction() bool }); ok && marker.IsWriteTransaction() {
		t.Error("Require received a write transaction, want read-only")
	}

	if got := stateTableRows(t, db, "notify_reads", "session_id"); !reflect.DeepEqual(got, beforeReads) {
		t.Errorf("notify_reads changed:\nbefore %+v\nafter  %+v", beforeReads, got)
	}
	if got := stateTableRows(t, db, "notification_recipients", "session_id, number"); !reflect.DeepEqual(got, beforeRecipients) {
		t.Errorf("notification_recipients changed:\nbefore %+v\nafter  %+v", beforeRecipients, got)
	}
	if got := stateTableRows(t, db, "notifications", "number"); !reflect.DeepEqual(got, beforeNotifications) {
		t.Errorf("notifications changed:\nbefore %+v\nafter  %+v", beforeNotifications, got)
	}
	if peer.SendCalls() != 0 || peer.MembersCalls() != 0 {
		t.Errorf("peers send/members calls = %d/%d, want 0/0 (no wake triggered)",
			peer.SendCalls(), peer.MembersCalls())
	}
	if m.wake == nil {
		t.Error("fixture has no wake executor; cannot verify no wake send")
	}
}
