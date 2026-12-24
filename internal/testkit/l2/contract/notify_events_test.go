package contract

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/testkit"
)

type notifyEventsOpenAPIOperation struct {
	OperationID string `json:"operationId"`
	Description string `json:"description"`
	Parameters  []struct {
		Name        string `json:"name"`
		In          string `json:"in"`
		Required    bool   `json:"required"`
		Description string `json:"description"`
		Schema      struct {
			Type string `json:"type"`
		} `json:"schema"`
	} `json:"parameters"`
}

func notifyEventsHTTP(t *testing.T, h *testkit.Harness, key, query string) (int, []byte) {
	t.Helper()
	target := h.URL() + "/api/v1/notify/events"
	if query != "" {
		target += "?" + query
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("building GET %s: %v", target, err)
	}
	if key != "" {
		req.Header.Set("Devflow-Session", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("closing GET %s response: %v", target, closeErr)
		}
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading GET %s response: %v", target, err)
	}
	return resp.StatusCode, body
}

func requireNotifyProblemBytes(t *testing.T, what string, status int, body []byte,
	wantStatus int, wantDetail string,
) problemDocument {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("%s status = %d, want %d; body %s", what, status, wantStatus, body)
	}
	var problem problemDocument
	decodeStrict(t, body, &problem)
	if problem.Status != wantStatus {
		t.Fatalf("%s problem status = %d, want %d", what, problem.Status, wantStatus)
	}
	if problem.Type != "urn:devflow:invalid-argument" {
		t.Fatalf("%s problem type = %q, want urn:devflow:invalid-argument", what, problem.Type)
	}
	if problem.Title != "Bad Request" {
		t.Fatalf("%s problem title = %q, want Bad Request", what, problem.Title)
	}
	if wantDetail != "" && !strings.Contains(problem.Detail, wantDetail) {
		t.Fatalf("%s problem detail = %q, want it to contain %q", what, problem.Detail, wantDetail)
	}
	if wantDetail == "" && problem.Detail != "" {
		t.Fatalf("%s problem detail = %q, want empty", what, problem.Detail)
	}
	return problem
}

func decodeNotifyEventsSuccess(t *testing.T, what string, body []byte) noticeListWire {
	t.Helper()
	var page noticeListWire
	decodeStrict(t, body, &page)
	if page.Notifications == nil {
		t.Fatalf("%s notifications is null, want list; body %s", what, body)
	}
	return page
}

func TestNotifyEventsPushedToolSchemaAndOpenAPI(t *testing.T) {
	h := startHarness(t, projectA)
	var toolSchema rawInputSchema
	var description string
	for _, tool := range listTools(t, h) {
		if tool.Name != "notify.events" {
			continue
		}
		description = tool.Description
		toolSchema = decodeInputSchema(t, tool.Name, tool.InputSchema)
		break
	}
	if description == "" {
		t.Fatal("tools/list lacks notify.events or its description is empty")
	}
	for _, want := range []string{
		"pushed confirms a subscription-written notification number",
		"woken confirms a wake message number",
		"independent",
		"given together",
	} {
		if !strings.Contains(description, want) {
			t.Errorf("notify.events description %q does not mention %q", description, want)
		}
	}

	gotProperties := sortedKeys(toolSchema.Properties)
	wantProperties := []string{"after", "pushed", "woken"}
	if strings.Join(gotProperties, ",") != strings.Join(wantProperties, ",") {
		t.Fatalf("notify.events input properties = %v, want %v", gotProperties, wantProperties)
	}
	for _, name := range wantProperties {
		property, ok := toolSchema.Properties[name]
		if !ok {
			t.Fatalf("notify.events input schema lacks property %q", name)
		}
		if property.Type != "integer" {
			t.Errorf("notify.events property %q type = %q, want integer", name, property.Type)
		}
	}
	if !strings.Contains(toolSchema.Properties["pushed"].Description, "subscription write") ||
		!strings.Contains(toolSchema.Properties["pushed"].Description, "Must be positive") {
		t.Errorf("notify.events pushed property description = %q, want subscription write and positive wording",
			toolSchema.Properties["pushed"].Description)
	}
	if len(toolSchema.Required) != 0 {
		t.Errorf("notify.events required = %v, want every query parameter optional", toolSchema.Required)
	}

	response, err := http.Get(h.URL() + "/openapi.json")
	if err != nil {
		t.Fatalf("GET /openapi.json: %v", err)
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			t.Errorf("closing /openapi.json response: %v", closeErr)
		}
	}()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /openapi.json answered %d, want 200", response.StatusCode)
	}
	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.NewDecoder(response.Body).Decode(&document); err != nil {
		t.Fatalf("decoding /openapi.json: %v", err)
	}
	rawOperation, ok := document.Paths["/api/v1/notify/events"]["get"]
	if !ok {
		t.Fatal("/openapi.json lacks GET /api/v1/notify/events")
	}
	var operation notifyEventsOpenAPIOperation
	if err := json.Unmarshal(rawOperation, &operation); err != nil {
		t.Fatalf("decoding GET /api/v1/notify/events operation: %v", err)
	}
	if operation.OperationID != "notify.events" {
		t.Errorf("operationId = %q, want notify.events", operation.OperationID)
	}
	if !strings.Contains(operation.Description, "pushed confirms a subscription-written notification number") ||
		!strings.Contains(operation.Description, "independent") ||
		!strings.Contains(operation.Description, "given together") {
		t.Errorf("OpenAPI description %q lacks pushed semantics", operation.Description)
	}
	parameters := make(map[string]struct {
		in       string
		required bool
		typ      string
	}, len(operation.Parameters))
	for _, parameter := range operation.Parameters {
		parameters[parameter.Name] = struct {
			in       string
			required bool
			typ      string
		}{in: parameter.In, required: parameter.Required, typ: parameter.Schema.Type}
	}
	if len(operation.Parameters) != 3 {
		t.Fatalf("OpenAPI parameters = %+v, want after, woken and pushed", operation.Parameters)
	}
	for _, name := range wantProperties {
		parameter, present := parameters[name]
		if !present {
			t.Fatalf("OpenAPI parameters lack %q", name)
		}
		if parameter.in != "query" || parameter.typ != "integer" || parameter.required {
			t.Errorf("OpenAPI parameter %q = %+v, want optional query integer", name, parameter)
		}
	}
}

func TestNotifyEventsPushedMCPAndHTTPContract(t *testing.T) {
	h := startHarness(t, projectA)
	architect := h.Session(projectA, "architect-notify-pushed")
	engineer := h.Session(projectA, "engineer-notify-pushed")
	const recipient = "engineer-notify-pushed"

	commit := h.Repo(projectA).RemoteHeads()["main"]
	if commit == "" {
		t.Fatal("project has no main commit")
	}
	created := createItems(t, architect, []map[string]any{{"kind": "unit", "title": "notify pushed contract"}})
	id := created.Items[0].ID
	recordEvents(t, architect, "dispatched", []int64{id}, map[string]any{"assignee": recipient})
	recordEvents(t, architect, "landed", []int64{id}, map[string]any{"commit": commit})
	h.Settle()

	var page noticeListWire
	r := callOK(t, engineer, "notify.events", map[string]any{"after": 0})
	decodeStrict(t, r.Body, &page)
	if len(page.Notifications) != 1 {
		t.Fatalf("prepared notify.events returned %d notifications, want 1; body %s", len(page.Notifications), r.Body)
	}
	number := page.Notifications[0].Number

	t.Run("valid-pushed-matches-http", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			args  map[string]any
			query string
			empty bool
			reset bool
			wake  bool
		}{
			{name: "after and pushed", args: map[string]any{"after": 0, "pushed": number}, query: "after=0&pushed=" + strconv.FormatInt(number, 10), wake: false},
			{name: "pushed alone", args: map[string]any{"pushed": number}, query: "pushed=" + strconv.FormatInt(number, 10), wake: false},
			{name: "pushed and woken together", args: map[string]any{"after": 0, "woken": 1, "pushed": number}, query: "after=0&woken=1&pushed=" + strconv.FormatInt(number, 10), wake: false},
			{name: "pushed beyond offered resets", args: map[string]any{"after": number + 10, "pushed": number}, query: "after=" + strconv.FormatInt(number+10, 10) + "&pushed=" + strconv.FormatInt(number, 10), reset: true, wake: false},
			{name: "empty result", args: map[string]any{"after": number, "pushed": number}, query: "after=" + strconv.FormatInt(number, 10) + "&pushed=" + strconv.FormatInt(number, 10), empty: true, wake: false},
		} {
			httpStatus := 200
			r := engineer.Call("notify.events", tc.args)
			if r.Err != nil || r.Status != httpStatus {
				t.Fatalf("%s: MCP = status %d code %q err %v body %s", tc.name, r.Status, r.Code, r.Err, r.Body)
			}
			mcpPage := decodeNotifyEventsSuccess(t, tc.name+" MCP", r.Body)
			status, httpBody := notifyEventsHTTP(t, h, engineer.Key(), tc.query)
			if status != httpStatus {
				t.Fatalf("%s: HTTP status = %d, want %d; body %s", tc.name, status, httpStatus, httpBody)
			}
			httpPage := decodeNotifyEventsSuccess(t, tc.name+" HTTP", httpBody)
			if !bytes.Equal(r.Body, httpBody) {
				t.Errorf("%s: MCP body %s differs from HTTP body %s", tc.name, r.Body, httpBody)
			}
			if mcpPage.Wake != tc.wake || httpPage.Wake != tc.wake {
				t.Errorf("%s: wake MCP=%v HTTP=%v, want %v", tc.name, mcpPage.Wake, httpPage.Wake, tc.wake)
			}
			if tc.reset != (mcpPage.Reset != nil && *mcpPage.Reset) {
				t.Errorf("%s: reset = %v, want %v", tc.name, mcpPage.Reset, tc.reset)
			}
			if tc.empty && len(mcpPage.Notifications) != 0 {
				t.Errorf("%s: notifications = %d, want empty", tc.name, len(mcpPage.Notifications))
			}
			if !tc.empty && (len(mcpPage.Notifications) != 1 || mcpPage.Notifications[0].Number != number) {
				t.Errorf("%s: notifications = %+v, want one notification %d", tc.name, mcpPage.Notifications, number)
			}
		}
	})

	t.Run("invalid-pushed-matches-http", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			value      any
			query      string
			wantDetail string
		}{
			{name: "zero", value: 0, query: "pushed=0", wantDetail: "pushed"},
			{name: "negative", value: -1, query: "pushed=-1", wantDetail: "pushed"},
			{name: "float", value: 1.5, query: "pushed=1.5"},
			{name: "string", value: "bad", query: "pushed=bad"},
			{name: "boolean true", value: true, query: "pushed=true"},
			{name: "boolean false", value: false, query: "pushed=false"},
		} {
			r := engineer.Call("notify.events", map[string]any{"after": 0, "pushed": tc.value})
			mcpProblem := requireProblem(t, "notify.events", r, http.StatusBadRequest, "invalid-argument")
			if tc.wantDetail != "" && !strings.Contains(mcpProblem.Detail, tc.wantDetail) {
				t.Errorf("%s: MCP detail = %q, want it to name %q", tc.name, mcpProblem.Detail, tc.wantDetail)
			}
			if tc.wantDetail == "" && mcpProblem.Detail != "" {
				t.Errorf("%s: MCP detail = %q, want empty", tc.name, mcpProblem.Detail)
			}
			status, body := notifyEventsHTTP(t, h, engineer.Key(), "after=0&"+tc.query)
			httpProblem := requireNotifyProblemBytes(t, tc.name+" HTTP", status, body, http.StatusBadRequest, tc.wantDetail)
			if httpProblem.Type != mcpProblem.Type || httpProblem.Status != mcpProblem.Status ||
				httpProblem.Title != mcpProblem.Title || httpProblem.Detail != mcpProblem.Detail {
				t.Errorf("%s: HTTP problem %+v differs from MCP problem %+v", tc.name, httpProblem, mcpProblem)
			}
			if bytes.Contains(r.Body, []byte(`"reset"`)) || bytes.Contains(body, []byte(`"reset"`)) {
				t.Errorf("%s: error response mentions reset; MCP %s HTTP %s", tc.name, r.Body, body)
			}
		}
	})
}
