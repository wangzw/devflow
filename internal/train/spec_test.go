package train

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"
)

func operationInvalidArgumentProblemType(operationID string) string {
	if operationID == "train.pause" || operationID == "train.resume" {
		return problemTypeInvalidArgument
	}
	return problemTypeInvalidRequest
}

type specOperationExpectation struct {
	method      string
	path        string
	statuses    []int
	readOnly    bool
	destructive bool
	idempotent  bool
	response400 any
	response409 any
	response410 any
	exported    bool
}

// TestSpecDeclaresOperationsAndAnnotations checks operation declarations, paths, methods, annotations and MCP export hints.
func TestSpecDeclaresOperationsAndAnnotations(t *testing.T) {
	expected := map[string]specOperationExpectation{
		"train.status": {http.MethodGet, pathStatus, []int{200, 400, 404, 409, 500, 502, 503}, true, false, true, InvalidRequestErrorBody{}, ConflictErrorBody{}, nil, true},
		"train.submit": {http.MethodPost, pathSubmit, []int{200, 400, 404, 409, 415, 500, 502, 503}, false, true, true, InvalidRequestErrorBody{}, ConflictErrorBody{}, nil, true},
		"train.cancel": {http.MethodPost, pathCancel, []int{200, 400, 404, 409, 415, 500}, false, true, false, nil, ConflictErrorBody{}, nil, true},
		"train.retry":  {http.MethodPost, pathRetry, []int{200, 400, 404, 409, 415, 500}, false, false, false, nil, nil, nil, true},
		"train.accept": {http.MethodPost, pathAccept, []int{200, 400, 404, 409, 415, 500}, false, false, false, nil, nil, nil, true},
		"train.events": {http.MethodGet, pathEvents, []int{200, 400, 404, 410, 500}, true, false, true, EventsInvalidRequestErrorBody{}, nil, CursorExpiredErrorBody{}, true},
		"train.watch":  {http.MethodGet, pathWatch, []int{200, 400, 404, 409, 500, 502, 503}, true, false, true, InvalidRequestErrorBody{}, ConflictErrorBody{}, nil, false},
		"train.report": {http.MethodGet, pathReport, []int{200, 400, 404, 500}, true, false, true, InvalidRequestErrorBody{}, nil, nil, true},
		"train.sync":   {http.MethodPost, pathSync, []int{200, 400, 404, 409, 500, 502, 503, 504}, false, false, true, InvalidRequestErrorBody{}, nil, nil, true},
		"train.pause":  {http.MethodPost, pathPause, []int{200, 400, 404, 415, 500}, false, false, true, InvalidRequestErrorBody{}, nil, nil, true},
		"train.resume": {http.MethodPost, pathResume, []int{200, 400, 404, 409, 415, 500}, false, false, false, InvalidRequestErrorBody{}, nil, nil, true},
		"train.config": {http.MethodGet, pathConfig, []int{200, 400, 404, 500}, true, false, true, nil, nil, nil, true},
	}
	if len(trainOperations) != len(expected) {
		t.Fatalf("trainOperations has %d operations, want %d", len(trainOperations), len(expected))
	}
	seen := map[string]bool{}
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		want, ok := expected[descriptor.ID]
		if !ok {
			t.Errorf("unexpected operation %q", descriptor.ID)
			continue
		}
		seen[descriptor.ID] = true
		if descriptor.Method != want.method {
			t.Errorf("%s method = %s, want %s", descriptor.ID, descriptor.Method, want.method)
		}
		if descriptor.Path != want.path {
			t.Errorf("%s path = %s, want %s", descriptor.ID, descriptor.Path, want.path)
		}
		if descriptor.Summary == "" || descriptor.Description == "" {
			t.Errorf("%s summary or description is empty", descriptor.ID)
		}
		if descriptor.Access != speedhttp.AccessPublic {
			t.Errorf("%s access = %v, want public", descriptor.ID, descriptor.Access)
		}
		if !want.exported {
			if descriptor.Tool != nil {
				t.Errorf("%s exports a tool, want none", descriptor.ID)
			}
		} else if descriptor.Tool == nil {
			t.Errorf("%s exports no tool", descriptor.ID)
		} else {
			if !slices.Equal(descriptor.Tool.Servers, []string{"devflow"}) {
				t.Errorf("%s tool servers = %v, want [devflow]", descriptor.ID, descriptor.Tool.Servers)
			}
			extension := descriptor.Tool.Extension(descriptor.Method)
			if extension.ReadOnly != want.readOnly || extension.Destructive != want.destructive || extension.Idempotent != want.idempotent {
				t.Errorf("%s hints = readOnly:%v destructive:%v idempotent:%v, want %v/%v/%v",
					descriptor.ID, extension.ReadOnly, extension.Destructive, extension.Idempotent,
					want.readOnly, want.destructive, want.idempotent)
			}
		}
		var statuses []int
		for _, response := range descriptor.Responses {
			statuses = append(statuses, response.Status)
		}
		slices.Sort(statuses)
		if !slices.Equal(statuses, want.statuses) {
			t.Errorf("%s statuses = %v, want %v", descriptor.ID, statuses, want.statuses)
		}
		wantProblemType := operationInvalidArgumentProblemType(descriptor.ID)
		for _, response := range descriptor.Responses {
			if response.Status == http.StatusBadRequest && response.ProblemType != wantProblemType {
				t.Errorf("%s 400 problem type = %q, want %q", descriptor.ID, response.ProblemType, wantProblemType)
			}
			if response.Status == 200 {
				if descriptor.ID == "train.watch" {
					if response.Body == nil || response.Body.MediaType != "text/event-stream" {
						t.Errorf("train.watch 200 body = %+v, want text/event-stream", response.Body)
					}
				} else {
					if response.Body == nil || response.Body.MediaType != "application/json" {
						t.Errorf("%s 200 body = %+v, want application/json", descriptor.ID, response.Body)
					}
				}
			}
		}
		if want.response400 != nil {
			assertResponseStructure(t, descriptor, http.StatusBadRequest, reflect.TypeOf(want.response400))
		} else {
			assertResponseStructure(t, descriptor, http.StatusBadRequest, reflect.TypeOf(speedhttp.ProblemDocument{}))
		}
		assertResponseStructure(t, descriptor, http.StatusInternalServerError, reflect.TypeOf(speedhttp.ProblemDocument{}))
		for _, response := range descriptor.Responses {
			if response.Status == http.StatusInternalServerError && response.ProblemType != "" {
				t.Errorf("%s 500 problem type = %q, want base problem without a declared type", descriptor.ID, response.ProblemType)
			}
			if response.Status == http.StatusGatewayTimeout && descriptor.ID != "train.sync" {
				t.Errorf("%s declares timeout 504, which only train.sync may use", descriptor.ID)
			}
		}
		if want.response409 != nil {
			assertResponseStructure(t, descriptor, http.StatusConflict, reflect.TypeOf(want.response409))
		}
		if want.response410 != nil {
			assertResponseStructure(t, descriptor, http.StatusGone, reflect.TypeOf(want.response410))
		}
	}
	for id := range expected {
		if !seen[id] {
			t.Errorf("operation %q is missing from trainOperations", id)
		}
	}
	watch := operationDescriptor(t, trainOperations, "train.watch")
	if watch.Simple || watch.SuccessStatus != http.StatusOK || watch.SuccessBody != nil {
		t.Errorf("train.watch descriptor = simple:%v status:%d successBody:%v, want reply operation with nil success body", watch.Simple, watch.SuccessStatus, watch.SuccessBody)
	}
}

// TestSpecOperationDescriptions checks operation descriptions for documented behavior, project scope and error notes.
func TestSpecOperationDescriptions(t *testing.T) {
	accept := operationDescriptor(t, trainOperations, "train.accept")
	if !strings.Contains(accept.Description, "no GitHub action") {
		t.Errorf("train.accept description does not state that it triggers no GitHub action: %q", accept.Description)
	}
	descriptionNeedles := map[string][]string{
		"train.status": {"the target head in the snapshot was last recorded from GitHub", "updated by the periodic tick, sync or landing", "submit validation also reads GitHub but does not update it", "not the time of this query", "earlier than this call", "accepted_at of a segment in the same response"},
		"train.retry":  {"rerun passes", "lands as usual", "train.accept is not needed"},
		"train.accept": {"decides to land with this failure", "requiring a passing run", "intermittent failure"},
		"train.report": {"end after their segment is decided", "excludes runs the service itself stopped", "cancel_run action", "conclusion cancelled", "24 hours after it started", "each check when it completes", "still-running workflow", "appear only in performance.jobs"},
	}
	for id, needles := range descriptionNeedles {
		description := operationDescriptor(t, trainOperations, id).Description
		for _, needle := range needles {
			if !strings.Contains(description, needle) {
				t.Errorf("%s description lacks %q: %q", id, needle, description)
			}
		}
	}
	projectNeedles := []string{
		"project query parameter",
		"project full name owner/repo",
		"current session's default project",
		"HTTP calls without a session must provide it",
		"404 not-found when the project does not exist",
	}
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		for _, needle := range projectNeedles {
			if !strings.Contains(descriptor.Description, needle) {
				t.Errorf("%s description lacks project scope note %q: %q", descriptor.ID, needle, descriptor.Description)
			}
		}
		foundNotFound := false
		for _, response := range descriptor.Responses {
			if response.Status != http.StatusNotFound {
				continue
			}
			foundNotFound = true
			if !strings.Contains(response.Description, "project") {
				t.Errorf("%s 404 description = %q, want it to mention the project", descriptor.ID, response.Description)
			}
		}
		if !foundNotFound {
			t.Errorf("%s declares no 404 response", descriptor.ID)
		}
	}
	resume := operationDescriptor(t, trainOperations, "train.resume")
	if strings.Contains(resume.Description, "reason or requested_by is missing") {
		t.Errorf("train.resume description treats reason as required: %q", resume.Description)
	}
	var badRequest string
	for _, response := range resume.Responses {
		if response.Status == http.StatusBadRequest {
			badRequest = response.Description
		}
	}
	for _, want := range []string{"requested_by is missing", "optional reason"} {
		if !strings.Contains(badRequest, want) {
			t.Errorf("train.resume 400 description = %q, want it to mention %q", badRequest, want)
		}
	}
}

// TestSpecErrorContractMatchesScope checks only Pause and Resume declare the shared invalid-argument contract while other operations keep invalid-request.
func TestSpecErrorContractMatchesScope(t *testing.T) {
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		wantType := operationInvalidArgumentProblemType(descriptor.ID)
		wantText := "invalid-request"
		unwantedText := "invalid-argument"
		if wantType == problemTypeInvalidArgument {
			wantText = "invalid-argument"
			unwantedText = "invalid-request"
		}
		if !strings.Contains(descriptor.Description, wantText) {
			t.Errorf("%s description lacks %q: %q", descriptor.ID, wantText, descriptor.Description)
		}
		if strings.Contains(descriptor.Description, unwantedText) {
			t.Errorf("%s description contains %q: %q", descriptor.ID, unwantedText, descriptor.Description)
		}
		var found400 bool
		for _, response := range descriptor.Responses {
			if response.Status != http.StatusBadRequest {
				continue
			}
			found400 = true
			if response.ProblemType != wantType {
				t.Errorf("%s 400 ProblemType = %q, want %q", descriptor.ID, response.ProblemType, wantType)
			}
		}
		if !found400 {
			t.Errorf("%s declares no 400 response", descriptor.ID)
		}
	}
}

// TestSpecTrainDeclaration checks the train endpoint, prefix, version and embedded OpenAPI document declaration.
func TestSpecTrainDeclaration(t *testing.T) {
	if trainSpec.Endpoint != "api" || trainSpec.Prefix != "api" || trainSpec.Version != "v1" || trainSpec.Scope != "" {
		t.Errorf("trainSpec = {Endpoint:%q Prefix:%q Version:%q Scope:%q}", trainSpec.Endpoint, trainSpec.Prefix, trainSpec.Version, trainSpec.Scope)
	}
	if len(trainOpenAPIDocument) == 0 || !bytes.Equal(trainSpec.Document, trainOpenAPIDocument) {
		t.Errorf("trainSpec.Document is not the embedded train.json")
	}
	documentBytes := trainSpec.Document
	if os.Getenv("UPDATE") == "1" {
		generated, err := generateOpenAPIDocument()
		if err != nil {
			t.Fatalf("generating the document for inspection: %v", err)
		}
		documentBytes = generated
	}
	var document map[string]any
	if err := json.Unmarshal(documentBytes, &document); err != nil {
		t.Fatalf("trainSpec.Document is not valid JSON: %v", err)
	}
	if _, ok := document["openapi"]; !ok {
		t.Errorf("trainSpec.Document has no openapi field")
	}
	if got := trainSpec.ResolvePath(pathStatus); got != "/api/v1/trains/:target/status" {
		t.Errorf("ResolvePath(status) = %q, want /api/v1/trains/:target/status", got)
	}
	if got := trainSpec.APIRoot(); got != "/api/v1" {
		t.Errorf("APIRoot() = %q, want /api/v1", got)
	}
}

// TestSpecRequestAndResponseFields checks request and response schemas expose the documented fields and modes.
func TestSpecRequestAndResponseFields(t *testing.T) {
	jsonExpectations := []struct {
		name   string
		value  any
		fields []string
	}{
		{"StatusResponse", StatusResponse{}, []string{"target", "target_head", "next_base", "segments", "resources", "broken", "paused", "observed_at", "cursor"}},
		{"SegmentStatus", SegmentStatus{}, []string{"segment_id", "kind", "branch", "base", "head", "state", "check_pr", "tag", "requested_by", "accepted_at", "blocked_by", "blocked_detail", "failure"}},
		{"SubmitRequest", SubmitRequest{}, []string{"target", "branch", "head", "base", "tag", "requested_by", "mode", "reason"}},
		{"SubmitResponse", SubmitResponse{}, []string{"segment_id", "state", "position", "accepted_at", "voided_segments", "cursor"}},
		{"CancelRequest", CancelRequest{}, []string{"reason", "requested_by"}},
		{"CancelResponse", CancelResponse{}, []string{"voided_segments", "next_base", "cursor"}},
		{"RetryRequest", RetryRequest{}, []string{"requested_by"}},
		{"RetryResponse", RetryResponse{}, []string{"state", "cursor"}},
		{"AcceptRequest", AcceptRequest{}, []string{"reason", "requested_by"}},
		{"AcceptResponse", AcceptResponse{}, []string{"state", "cursor"}},
		{"EventsResponse", EventsResponse{}, []string{"events", "next_cursor", "has_more"}},
		{"ReportResponse", ReportResponse{}, []string{"target", "from", "to", "landed", "voided", "checks", "rates", "breakages", "retries", "urgent_inserts", "performance", "has_more"}},
		{"ReportLanded", ReportLanded{}, []string{"segment_id", "tag", "base", "head", "landed_at", "duration_seconds"}},
		{"ReportVoided", ReportVoided{}, []string{"segment_id", "tag", "reason", "reason_detail", "voided_at"}},
		{"ReportBreakage", ReportBreakage{}, []string{"since", "failing", "closed_at"}},
		{"ReportChecks", ReportChecks{}, []string{"runs", "passed", "failed", "median_run_seconds"}},
		{"ReportRates", ReportRates{}, []string{"first_pass", "first_pass_numerator", "first_pass_denominator", "median_time_to_land_seconds"}},
		{"ReportPerformance", ReportPerformance{}, []string{"histograms", "jobs"}},
		{"ReportHistogram", ReportHistogram{}, []string{"name", "labels", "bounds", "counts", "sum_seconds", "count", "p50_seconds", "p90_seconds", "p99_seconds"}},
		{"ReportJob", ReportJob{}, []string{"name", "runs", "passed", "failed", "median_seconds", "p90_seconds"}},
		{"ReportHasMore", ReportHasMore{}, []string{"landed", "voided", "breakages"}},
		{"SyncRequest", SyncRequest{}, nil},
		{"SyncResponse", SyncResponse{}, []string{"cursor", "observed_at"}},
		{"PauseRequest", PauseRequest{}, []string{"reason", "requested_by"}},
		{"PauseResponse", PauseResponse{}, []string{"state", "since", "reason", "landing_segment_id"}},
		{"ResumeRequest", ResumeRequest{}, []string{"reason", "requested_by"}},
		{"ResumeResponse", ResumeResponse{}, []string{"state"}},
		{"ConfigRequest", ConfigRequest{}, nil},
		{"ConfigResponse", ConfigResponse{}, []string{"default_target", "allowed_targets", "max_targets", "targets", "train_capacity", "poll_interval", "failure_timeout", "max_concurrent_jobs", "self_hosted_labels", "history_retention", "event_retention", "cleanup_interval"}},
		{"TargetConfig", TargetConfig{}, []string{"name", "source"}},
		{"FailureCheck", FailureCheck{}, []string{"check", "app_id", "source", "run_id", "job", "tests", "conclusion", "state", "log_url", "target_url"}},
		{"FailureEvidence", FailureEvidence{}, []string{"checks", "diff_files", "diff_file_count", "attempts"}},
		{"BreakageStatus", BreakageStatus{}, []string{"since", "failing", "last_passed"}},
	}
	for _, expectation := range jsonExpectations {
		got := jsonFieldNames(reflect.TypeOf(expectation.value))
		want := append([]string(nil), expectation.fields...)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s JSON fields = %v, want %v", expectation.name, got, want)
		}
		if slices.Contains(got, "project") {
			t.Errorf("%s JSON fields include project", expectation.name)
		}
	}

	pathAndQuery := []struct {
		name   string
		value  any
		tag    string
		fields []string
	}{
		{"StatusRequest", StatusRequest{}, "path", []string{"target"}},
		{"StatusRequest", StatusRequest{}, "query", []string{"project"}},
		{"SubmitRequest", SubmitRequest{}, "query", []string{"project"}},
		{"CancelRequest", CancelRequest{}, "path", []string{"id"}},
		{"CancelRequest", CancelRequest{}, "query", []string{"project"}},
		{"RetryRequest", RetryRequest{}, "path", []string{"id"}},
		{"RetryRequest", RetryRequest{}, "query", []string{"project"}},
		{"AcceptRequest", AcceptRequest{}, "path", []string{"id"}},
		{"AcceptRequest", AcceptRequest{}, "query", []string{"project"}},
		{"EventsRequest", EventsRequest{}, "path", []string{"target"}},
		{"EventsRequest", EventsRequest{}, "query", []string{"project", "since", "wait", "limit", "until"}},
		{"WatchRequest", WatchRequest{}, "path", []string{"target"}},
		{"WatchRequest", WatchRequest{}, "query", []string{"project"}},
		{"ReportRequest", ReportRequest{}, "path", []string{"target"}},
		{"ReportRequest", ReportRequest{}, "query", []string{"project", "since", "limit"}},
		{"SyncRequest", SyncRequest{}, "path", []string{"target"}},
		{"SyncRequest", SyncRequest{}, "query", []string{"project"}},
		{"PauseRequest", PauseRequest{}, "path", []string{"target"}},
		{"PauseRequest", PauseRequest{}, "query", []string{"project"}},
		{"ResumeRequest", ResumeRequest{}, "path", []string{"target"}},
		{"ResumeRequest", ResumeRequest{}, "query", []string{"project"}},
		{"ConfigRequest", ConfigRequest{}, "query", []string{"project"}},
	}
	for _, expectation := range pathAndQuery {
		got := taggedFieldNames(reflect.TypeOf(expectation.value), expectation.tag)
		want := append([]string(nil), expectation.fields...)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s %s tags = %v, want %v", expectation.name, expectation.tag, got, want)
		}
	}
}

// TestSpecAcceptedAtAndObservedAtFields checks SubmitResponse exposes accepted_at after position and StatusResponse describes observed_at.
func TestSpecAcceptedAtAndObservedAtFields(t *testing.T) {
	submitType := reflect.TypeOf(SubmitResponse{})
	var ordered []string
	for i := 0; i < submitType.NumField(); i++ {
		field := submitType.Field(i)
		ordered = append(ordered, strings.Split(field.Tag.Get("json"), ",")[0])
	}
	wantOrder := []string{"segment_id", "state", "position", "accepted_at", "voided_segments", "cursor"}
	if !slices.Equal(ordered, wantOrder) {
		t.Errorf("SubmitResponse JSON fields = %v, want %v", ordered, wantOrder)
	}
	acceptedAt, ok := submitType.FieldByName("AcceptedAt")
	if !ok {
		t.Fatalf("SubmitResponse has no AcceptedAt field")
	}
	if acceptedAt.Type != reflect.TypeOf(time.Time{}) {
		t.Errorf("SubmitResponse.AcceptedAt type = %v, want time.Time", acceptedAt.Type)
	}
	if got := acceptedAt.Tag.Get("required"); got != "true" {
		t.Errorf("SubmitResponse.AcceptedAt required tag = %q, want true", got)
	}
	if got := acceptedAt.Tag.Get("description"); got != "When the segment was accepted, in UTC." {
		t.Errorf("SubmitResponse.AcceptedAt description = %q, want the train.status accepted_at description", got)
	}
	observedAt, ok := reflect.TypeOf(StatusResponse{}).FieldByName("ObservedAt")
	if !ok {
		t.Fatalf("StatusResponse has no ObservedAt field")
	}
	observedDescription := observedAt.Tag.Get("description")
	for _, needle := range []string{
		"the target head in the snapshot was last recorded from GitHub",
		"updated by the periodic tick, sync or landing",
		"submit validation also reads GitHub but does not update it",
		"not the time of this query",
		"earlier than this call",
		"accepted_at of a segment in the same response",
	} {
		if !strings.Contains(observedDescription, needle) {
			t.Errorf("StatusResponse.ObservedAt description = %q, want it to mention %q", observedDescription, needle)
		}
	}
}

// TestSpecErrorBodyFields checks error bodies include the shared problem fields and declared extensions.
func TestSpecErrorBodyFields(t *testing.T) {
	base := jsonFieldNames(reflect.TypeOf(ErrorBody{}))
	for _, name := range []string{"type", "title", "status", "detail", "instance"} {
		if !slices.Contains(base, name) {
			t.Errorf("ErrorBody is missing %q: %v", name, base)
		}
	}
	cases := []struct {
		name   string
		value  any
		fields []string
	}{
		{"InvalidRequestErrorBody", InvalidRequestErrorBody{}, []string{"type", "title", "status", "detail", "instance", "target", "allowed_targets"}},
		{"EventsInvalidRequestErrorBody", EventsInvalidRequestErrorBody{}, []string{"type", "title", "status", "detail", "instance", "target", "allowed_targets", "latest_cursor"}},
		{"ConflictErrorBody", ConflictErrorBody{}, []string{"type", "title", "status", "detail", "instance", "next_base", "current_target_head", "insert_points", "actual_head", "branch_in_flight", "capacity", "max_targets", "landing_segment_id"}},
		{"CursorExpiredErrorBody", CursorExpiredErrorBody{}, []string{"type", "title", "status", "detail", "instance", "oldest_supported_cursor", "latest_cursor"}},
	}
	for _, testCase := range cases {
		got := jsonFieldNames(reflect.TypeOf(testCase.value))
		want := append([]string(nil), testCase.fields...)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s JSON fields = %v, want %v", testCase.name, got, want)
		}
		if required := requiredJSONFields(reflect.TypeOf(testCase.value)); slices.ContainsFunc(required, func(name string) bool {
			return !slices.Contains([]string{"type", "status"}, name)
		}) {
			t.Errorf("%s marks extension fields required: %v", testCase.name, required)
		}
	}
	conflict := reflect.TypeOf(ConflictErrorBody{})
	for _, field := range []string{"next_base", "current_target_head", "insert_points", "actual_head", "branch_in_flight", "capacity", "max_targets"} {
		if fieldIsRequired(conflict, field) {
			t.Errorf("ConflictErrorBody.%s is marked required", field)
		}
	}
}

func operationDescriptor(t *testing.T, operations speedhttp.Operations, id string) speedhttp.OperationDescriptor {
	t.Helper()
	for _, declared := range operations {
		descriptor := declared.Descriptor()
		if descriptor.ID == id {
			return descriptor
		}
	}
	t.Fatalf("operation %s is missing", id)
	return speedhttp.OperationDescriptor{}
}

func assertResponseStructure(t *testing.T, descriptor speedhttp.OperationDescriptor, status int, want reflect.Type) {
	t.Helper()
	for _, response := range descriptor.Responses {
		if response.Status != status {
			continue
		}
		if response.Body == nil || response.Body.Structure != want {
			got := any(nil)
			if response.Body != nil {
				got = response.Body.Structure
			}
			t.Errorf("%s %d response body structure = %v, want %v", descriptor.ID, status, got, want)
		}
		return
	}
	t.Errorf("%s has no %d response", descriptor.ID, status)
}

func jsonFieldNames(typ reflect.Type) []string {
	names := map[string]bool{}
	collectJSONFields(typ, names)
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func collectJSONFields(typ reflect.Type, names map[string]bool) {
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.PkgPath != "" && !field.Anonymous {
			continue
		}
		tag, hasTag := field.Tag.Lookup("json")
		name := ""
		if hasTag {
			name = strings.Split(tag, ",")[0]
		}
		if field.Anonymous && (!hasTag || name == "") {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				collectJSONFields(embedded, names)
				continue
			}
		}
		if name == "-" {
			continue
		}
		if !hasTag {
			if isParameterField(field) {
				continue
			}
			name = field.Name
		}
		names[name] = true
	}
}

func taggedFieldNames(typ reflect.Type, tagName string) []string {
	var names []string
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.PkgPath != "" {
			continue
		}
		if tag := field.Tag.Get(tagName); tag != "" {
			names = append(names, strings.Split(tag, ",")[0])
		}
	}
	slices.Sort(names)
	return names
}

func requiredJSONFields(typ reflect.Type) []string {
	var names []string
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.PkgPath != "" && !field.Anonymous {
			continue
		}
		if field.Anonymous {
			names = append(names, requiredJSONFields(field.Type)...)
			continue
		}
		if field.Tag.Get("required") == "true" {
			tag := field.Tag.Get("json")
			names = append(names, strings.Split(tag, ",")[0])
		}
	}
	slices.Sort(names)
	return names
}

func isParameterField(field reflect.StructField) bool {
	for _, source := range []string{"path", "query", "header", "cookie"} {
		if field.Tag.Get(source) != "" {
			return true
		}
	}
	return false
}

func fieldIsRequired(typ reflect.Type, fieldName string) bool {
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.Anonymous {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct && fieldIsRequired(embedded, fieldName) {
				return true
			}
			continue
		}
		if strings.Split(field.Tag.Get("json"), ",")[0] == fieldName {
			return field.Tag.Get("required") == "true"
		}
	}
	return false
}
