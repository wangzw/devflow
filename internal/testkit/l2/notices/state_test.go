package notices

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"reflect"
	"testing"

	"gorm.io/gorm"
)

type notifyStateRow map[string]any

type notifyStateProblem struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail"`
	Instance string `json:"instance"`
}

func notifyStateTableRows(t *testing.T, db *gorm.DB, table, orderBy string) []notifyStateRow {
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
	var out []notifyStateRow
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		row := make(notifyStateRow, len(columns))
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

func notifyStateNotificationCount(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	if err := db.Raw(`SELECT COUNT(*) FROM notifications`).Scan(&count).Error; err != nil {
		t.Fatalf("count notifications: %v", err)
	}
	return count
}

func notifyStateGet(t *testing.T, address, key string) (int, string, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address+"/api/v1/notify/state", nil)
	if err != nil {
		t.Fatalf("build notify.state request: %v", err)
	}
	if key != "" {
		request.Header.Set("Devflow-Session", key)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /api/v1/notify/state: %v", err)
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			t.Errorf("close notify.state response: %v", closeErr)
		}
	}()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read notify.state response: %v", err)
	}
	return response.StatusCode, response.Header.Get("Content-Type"), body
}

// TestNotifyStateContract checks the notify.state guard contract over real HTTP
// and MCP assembly: identified callers get their session name, missing,
// unregistered and taken-over identifiers get their problem responses, the
// route writes no tables and sends no wake, it is absent from tools/list, and
// it appears in the merged OpenAPI document.
func TestNotifyStateContract(t *testing.T) {
	h, architect, commit := setupNotificationHarness(t)
	const recipient = "engineer-1-state"
	engineer := h.Session(project, recipient)
	createAndLand(t, architect, recipient, []string{"notify state contract"}, commit)
	h.Settle()

	_, _, page := notifyRaw(t, engineer, nil)
	if len(page.Notifications) == 0 {
		t.Fatal("prepared notification list is empty")
	}
	db := h.DB()
	if got := notifyStateTableRows(t, db, "notify_reads", "session_id"); len(got) == 0 {
		t.Fatal("prepared notify_reads is empty")
	}
	if got := notifyStateTableRows(t, db, "notification_recipients", "session_id, number"); len(got) == 0 {
		t.Fatal("prepared notification_recipients is empty")
	}

	invoke := func(name string, key string) (int, string, []byte) {
		t.Helper()
		readsBefore := notifyStateTableRows(t, db, "notify_reads", "session_id")
		recipientsBefore := notifyStateTableRows(t, db, "notification_recipients", "session_id, number")
		notificationsBefore := notifyStateNotificationCount(t, db)
		status, contentType, body := notifyStateGet(t, h.URL(), key)
		readsAfter := notifyStateTableRows(t, db, "notify_reads", "session_id")
		recipientsAfter := notifyStateTableRows(t, db, "notification_recipients", "session_id, number")
		notificationsAfter := notifyStateNotificationCount(t, db)
		if !reflect.DeepEqual(readsAfter, readsBefore) {
			t.Errorf("%s: notify_reads changed:\nbefore %+v\nafter  %+v", name, readsBefore, readsAfter)
		}
		if !reflect.DeepEqual(recipientsAfter, recipientsBefore) {
			t.Errorf("%s: notification_recipients changed:\nbefore %+v\nafter  %+v", name, recipientsBefore, recipientsAfter)
		}
		if notificationsAfter != notificationsBefore {
			t.Errorf("%s: notifications count = %d, want unchanged %d", name, notificationsAfter, notificationsBefore)
		}
		return status, contentType, body
	}

	expectProblem := func(name string, status int, body []byte, wantStatus int, wantType string) {
		t.Helper()
		if status != wantStatus {
			t.Fatalf("%s: status = %d, want %d; body %s", name, status, wantStatus, body)
		}
		var problem notifyStateProblem
		decodeStrict(t, body, &problem)
		if problem.Status != wantStatus {
			t.Errorf("%s: problem status = %d, want %d", name, problem.Status, wantStatus)
		}
		if problem.Type != wantType {
			t.Errorf("%s: problem type = %q, want %q", name, problem.Type, wantType)
		}
	}

	t.Run("current-session", func(t *testing.T) {
		status, contentType, body := invoke("current session", engineer.Key())
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body %s", status, body)
		}
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || mediaType != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", contentType)
		}
		var out struct {
			Session string `json:"session"`
		}
		decodeStrict(t, body, &out)
		if out.Session != recipient {
			t.Errorf("session = %q, want %q; body %s", out.Session, recipient, body)
		}
	})

	t.Run("no-session-key", func(t *testing.T) {
		status, _, body := invoke("no session key", "")
		expectProblem("no session key", status, body, http.StatusUnauthorized, "urn:devflow:no-session-key")
	})

	t.Run("not-registered", func(t *testing.T) {
		unregistered := h.Connect("notify-state-unregistered-key")
		status, _, body := invoke("not registered", unregistered.Key())
		expectProblem("not registered", status, body, http.StatusUnauthorized, "urn:devflow:not-registered")
	})

	t.Run("taken-over", func(t *testing.T) {
		const name = "engineer-1-state-taken"
		old := h.Session(project, name)
		_ = h.Session(project, name)
		status, _, body := invoke("taken over", old.Key())
		expectProblem("taken over", status, body, http.StatusGone, "urn:devflow:taken-over")
	})

	tools, err := engineer.Tools()
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	var sawEvents, sawState bool
	for _, tool := range tools {
		switch tool.Name {
		case "notify.events":
			sawEvents = true
		case "notify.state":
			sawState = true
		}
	}
	if sawState {
		t.Error("tools/list lists notify.state")
	}
	if !sawEvents {
		t.Error("tools/list lacks notify.events")
	}

	response, err := http.Get(h.URL() + "/openapi.json")
	if err != nil {
		t.Fatalf("GET /openapi.json: %v", err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close /openapi.json response: %v", err)
		}
	}()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /openapi.json answered %d, want 200", response.StatusCode)
	}
	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.NewDecoder(response.Body).Decode(&document); err != nil {
		t.Fatalf("decode /openapi.json: %v", err)
	}
	path, ok := document.Paths["/api/v1/notify/state"]
	if !ok {
		t.Fatal("/openapi.json lacks path /api/v1/notify/state")
	}
	var found bool
	for method, raw := range path {
		var operation struct {
			OperationID string `json:"operationId"`
		}
		if err := json.Unmarshal(raw, &operation); err != nil {
			t.Fatalf("decode %s /api/v1/notify/state: %v", method, err)
		}
		if operation.OperationID == "notify.state" {
			found = true
		}
	}
	if !found {
		t.Fatal("/openapi.json path /api/v1/notify/state lacks operationId notify.state")
	}
	var operationFound bool
	for _, item := range document.Paths {
		for _, raw := range item {
			var operation struct {
				OperationID string `json:"operationId"`
			}
			if err := json.Unmarshal(raw, &operation); err != nil {
				continue
			}
			if operation.OperationID == "notify.state" {
				operationFound = true
			}
		}
	}
	if !operationFound {
		t.Fatal("/openapi.json lacks operationId notify.state")
	}
}
