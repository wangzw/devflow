package train

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
)

func operationInvalidArgumentProblemType(string) string {
	return problemTypeInvalidArgument
}

// TestSpecDeclaresOperationsAndAnnotations checks operation declarations, paths, methods, annotations and MCP export hints.
func TestSpecDeclaresOperationsAndAnnotations(t *testing.T) {
	expected := make(map[string]contractOperationFixture, len(contractFixtureOperations))
	for _, fixture := range contractFixtureOperations {
		if _, duplicate := expected[fixture.ID]; duplicate {
			t.Fatalf("operation fixture %q appears more than once", fixture.ID)
		}
		expected[fixture.ID] = fixture
	}
	if len(trainOperations) != len(expected) {
		t.Fatalf("trainOperations has %d operations, want %d", len(trainOperations), len(expected))
	}
	seen := make(map[string]bool, len(trainOperations))
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		want, ok := expected[descriptor.ID]
		if !ok {
			t.Errorf("unexpected operation %q", descriptor.ID)
			continue
		}
		seen[descriptor.ID] = true
		assertOperationDeclaration(t, descriptor, want)
	}
	for id := range expected {
		if !seen[id] {
			t.Errorf("operation %q is missing from trainOperations", id)
		}
	}
	for _, removed := range []string{"train.events", "train.watch", "train.event"} {
		for _, declared := range trainOperations {
			if declared.Descriptor().ID == removed {
				t.Errorf("removed operation %q is still declared", removed)
			}
		}
	}
}

func assertSpecDeclaresOperationsByID(t *testing.T, ids ...string) {
	t.Helper()
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	seen := make(map[string]bool, len(ids))
	for _, fixture := range contractFixtureOperations {
		if !wanted[fixture.ID] {
			continue
		}
		seen[fixture.ID] = true
		assertOperationDeclaration(t, operationDescriptor(t, trainOperations, fixture.ID), fixture)
	}
	for _, id := range ids {
		if !seen[id] {
			t.Errorf("operation fixture %q is missing", id)
		}
	}
}

func assertOperationDeclaration(t *testing.T, descriptor speedhttp.OperationDescriptor, want contractOperationFixture) {
	t.Helper()
	if descriptor.Method != want.Method {
		t.Errorf("%s method = %s, want %s", descriptor.ID, descriptor.Method, want.Method)
	}
	if descriptor.Path != want.Path {
		t.Errorf("%s path = %s, want %s", descriptor.ID, descriptor.Path, want.Path)
	}
	if descriptor.Summary == "" || descriptor.Description == "" {
		t.Errorf("%s summary or description is empty", descriptor.ID)
	}
	if descriptor.Access != speedhttp.AccessPublic {
		t.Errorf("%s access = %v, want public", descriptor.ID, descriptor.Access)
	}
	if !want.Exported {
		if descriptor.Tool != nil {
			t.Errorf("%s exports a tool, want none", descriptor.ID)
		}
	} else if descriptor.Tool == nil {
		t.Errorf("%s exports no tool", descriptor.ID)
	} else {
		if !slices.Equal(descriptor.Tool.Servers, want.ToolServers) {
			t.Errorf("%s tool servers = %v, want %v", descriptor.ID, descriptor.Tool.Servers, want.ToolServers)
		}
		extension := descriptor.Tool.Extension(descriptor.Method)
		if extension.ReadOnly != want.ReadOnly || extension.Destructive != want.Destructive || extension.Idempotent != want.Idempotent {
			t.Errorf("%s hints = readOnly:%v destructive:%v idempotent:%v, want %v/%v/%v",
				descriptor.ID, extension.ReadOnly, extension.Destructive, extension.Idempotent,
				want.ReadOnly, want.Destructive, want.Idempotent)
		}
	}
	var statuses []int
	for _, response := range descriptor.Responses {
		statuses = append(statuses, response.Status)
	}
	slices.Sort(statuses)
	wantStatuses := append([]int(nil), want.DeclaredStatuses...)
	slices.Sort(wantStatuses)
	if !slices.Equal(statuses, wantStatuses) {
		t.Errorf("%s statuses = %v, want %v", descriptor.ID, statuses, wantStatuses)
	}
	wantProblemType := operationInvalidArgumentProblemType(descriptor.ID)
	for _, response := range descriptor.Responses {
		if response.Status == http.StatusBadRequest && response.ProblemType != wantProblemType {
			t.Errorf("%s 400 problem type = %q, want %q", descriptor.ID, response.ProblemType, wantProblemType)
		}
		if response.Status == http.StatusInternalServerError && response.ProblemType != "" {
			t.Errorf("%s 500 problem type = %q, want base problem without a declared type", descriptor.ID, response.ProblemType)
		}
		if response.Status == http.StatusOK {
			if response.Body == nil || response.Body.MediaType != want.SuccessMediaType {
				t.Errorf("%s 200 body = %+v, want %s", descriptor.ID, response.Body, want.SuccessMediaType)
			}
			continue
		}
		if response.Body == nil || baseMediaType(response.Body.MediaType) != "application/problem+json" {
			t.Errorf("%s %d body = %+v, want application/problem+json", descriptor.ID, response.Status, response.Body)
		}
		wantRef, ok := want.ResponseRefs[strconv.Itoa(response.Status)]
		if !ok {
			t.Errorf("%s %d response is missing from the response reference fixture", descriptor.ID, response.Status)
			continue
		}
		if wantStructure := contractResponseStructure(wantRef); wantStructure != nil {
			got := any(nil)
			if response.Body != nil {
				got = response.Body.Structure
			}
			if got != wantStructure {
				t.Errorf("%s %d response body structure = %v, want %v", descriptor.ID, response.Status, got, wantStructure)
			}
		}
	}
	if (descriptor.Request != nil) != want.HasRequestBody {
		t.Errorf("%s request body presence = %v, want %v", descriptor.ID, descriptor.Request != nil, want.HasRequestBody)
	}
	if descriptor.Request != nil && descriptor.Request.Required != want.RequestBodyRequired {
		t.Errorf("%s request body required = %v, want %v", descriptor.ID, descriptor.Request.Required, want.RequestBodyRequired)
	}
}

func contractResponseStructure(ref string) reflect.Type {
	switch ref {
	case "Problem":
		return reflect.TypeOf(speedhttp.ProblemDocument{})
	case "InvalidRequestErrorBody":
		return reflect.TypeOf(InvalidRequestErrorBody{})
	case "ConflictErrorBody":
		return reflect.TypeOf(ConflictErrorBody{})
	default:
		return nil
	}
}

// TestSpecOperationDescriptions checks operation descriptions for documented behavior, project scope and error notes.
func TestSpecOperationDescriptions(t *testing.T) {
	accept := operationDescriptor(t, trainOperations, "train.accept")
	if !strings.Contains(accept.Description, "no GitHub action") {
		t.Errorf("train.accept description does not state that it triggers no GitHub action: %q", accept.Description)
	}
	for id, needles := range contractFixtureOperationDescriptionNeedles {
		description := operationDescriptor(t, trainOperations, id).Description
		for _, needle := range needles {
			if !strings.Contains(description, needle) {
				t.Errorf("%s description lacks %q: %q", id, needle, description)
			}
		}
	}
	targetRouteOperations := map[string]string{
		"train.status":  "/trains/targets/:target/status",
		"train.report":  "/trains/targets/:target/report",
		"train.sync":    "/trains/targets/:target/sync",
		"train.pause":   "/trains/targets/:target/pause",
		"train.resume":  "/trains/targets/:target/resume",
		"train.claim":   "/trains/targets/:target/claim",
		"train.release": "/trains/targets/:target/release",
	}
	for id, wantPath := range targetRouteOperations {
		descriptor := operationDescriptor(t, trainOperations, id)
		if descriptor.Path != wantPath {
			t.Errorf("%s path = %q, want %q", id, descriptor.Path, wantPath)
		}
		for _, legacy := range []string{"/trains/{target}/", "/api/v1/trains/{target}/", "/trains/:target/", "/api/v1/trains/:target/"} {
			if strings.Contains(descriptor.Summary, legacy) || strings.Contains(descriptor.Description, legacy) {
				t.Errorf("%s still references legacy target path %q: %q %q", id, legacy, descriptor.Summary, descriptor.Description)
			}
		}
	}
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		text := descriptor.Summary + "\n" + descriptor.Description
		for _, forbidden := range []string{"train.events", "train.watch", "train.event", "/events", "/watch", "latest cursor", "cursor"} {
			if strings.Contains(text, forbidden) {
				t.Errorf("%s summary or description contains removed contract wording %q: %q", descriptor.ID, forbidden, text)
			}
		}
		if strings.Contains(descriptor.Path, "/events") || strings.Contains(descriptor.Path, "/watch") {
			t.Errorf("%s path %q is a removed event/watch route", descriptor.ID, descriptor.Path)
		}
		for _, needle := range contractFixtureProjectScopeNeedles {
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

// TestSpecErrorContractUsesUnifiedCodes checks every operation declares the shared invalid-argument 400 and a 503 covering rate limiting and stopping.
func TestSpecErrorContractUsesUnifiedCodes(t *testing.T) {
	rateLimitedOperations := map[string]bool{
		"train.status": true,
		"train.submit": true,
		"train.sync":   true,
		"train.claim":  true,
	}
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		wantType := apperr.ProblemType(apperr.InvalidArgument)
		if !strings.Contains(descriptor.Description, "invalid-argument") {
			t.Errorf("%s description lacks invalid-argument: %q", descriptor.ID, descriptor.Description)
		}
		if strings.Contains(descriptor.Description, "invalid-request") {
			t.Errorf("%s description contains invalid-request: %q", descriptor.ID, descriptor.Description)
		}
		var found400, found503 bool
		for _, response := range descriptor.Responses {
			if response.Status == http.StatusBadRequest {
				found400 = true
				if response.ProblemType != wantType {
					t.Errorf("%s 400 ProblemType = %q, want %q", descriptor.ID, response.ProblemType, wantType)
				}
			}
			if response.Status != http.StatusServiceUnavailable {
				continue
			}
			found503 = true
			if !strings.Contains(response.Description, "stopping") {
				t.Errorf("%s 503 description = %q, want it to cover stopping", descriptor.ID, response.Description)
			}
			hasRetryAfter := false
			for _, header := range response.Headers {
				if header.Name == "Retry-After" {
					hasRetryAfter = true
				}
			}
			if rateLimitedOperations[descriptor.ID] {
				if !strings.Contains(response.Description, "rate limit") {
					t.Errorf("%s 503 description = %q, want it to cover rate limiting", descriptor.ID, response.Description)
				}
				if !hasRetryAfter {
					t.Errorf("%s 503 response does not declare Retry-After", descriptor.ID)
				}
			} else if hasRetryAfter {
				t.Errorf("%s 503 response declares Retry-After, want only on rate-limited operations", descriptor.ID)
			}
		}
		if !found400 {
			t.Errorf("%s declares no 400 response", descriptor.ID)
		}
		if !found503 {
			t.Errorf("%s declares no 503 response", descriptor.ID)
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
	if got := trainSpec.ResolvePath(pathStatus); got != "/api/v1/trains/targets/:target/status" {
		t.Errorf("ResolvePath(status) = %q, want /api/v1/trains/targets/:target/status", got)
	}
	if got := trainSpec.ResolvePath(pathReport); got != "/api/v1/trains/targets/:target/report" {
		t.Errorf("ResolvePath(report) = %q, want /api/v1/trains/targets/:target/report", got)
	}
	if got := trainSpec.ResolvePath(pathSync); got != "/api/v1/trains/targets/:target/sync" {
		t.Errorf("ResolvePath(sync) = %q, want /api/v1/trains/targets/:target/sync", got)
	}
	if got := trainSpec.ResolvePath(pathPause); got != "/api/v1/trains/targets/:target/pause" {
		t.Errorf("ResolvePath(pause) = %q, want /api/v1/trains/targets/:target/pause", got)
	}
	if got := trainSpec.ResolvePath(pathResume); got != "/api/v1/trains/targets/:target/resume" {
		t.Errorf("ResolvePath(resume) = %q, want /api/v1/trains/targets/:target/resume", got)
	}
	for _, unchanged := range []struct {
		name string
		path string
		want string
	}{
		{"submit", pathSubmit, "/api/v1/trains/submit"},
		{"cancel", pathCancel, "/api/v1/trains/segments/:id/cancel"},
		{"retry", pathRetry, "/api/v1/trains/segments/:id/retry"},
		{"accept", pathAccept, "/api/v1/trains/segments/:id/accept"},
		{"segment", pathSegment, "/api/v1/trains/segments/:id"},
		{"config", pathConfig, "/api/v1/trains/config"},
	} {
		if got := trainSpec.ResolvePath(unchanged.path); got != unchanged.want {
			t.Errorf("ResolvePath(%s) = %q, want %q", unchanged.name, got, unchanged.want)
		}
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
		{"StatusResponse", StatusResponse{}, []string{"target", "target_head", "next_base", "segments", "resources", "broken", "paused", "submit_window", "observed_at"}},
		{"SegmentStatus", SegmentStatus{}, []string{"segment_id", "kind", "branch", "base", "head", "state", "check_pr", "tag", "requested_by", "accepted_at", "blocked_by", "blocked_detail", "failure"}},
		{"SegmentResponse", SegmentResponse{}, []string{"segment_id", "target", "branch", "base", "head", "tag", "state", "accepted_failure", "failed", "voided", "landed_at", "failure"}},
		{"SegmentVoided", SegmentVoided{}, []string{"reason", "reason_detail", "at"}},
		{"SubmitRequest", SubmitRequest{}, []string{"target", "branch", "head", "base", "tag", "requested_by", "mode", "reason"}},
		{"SubmitResponse", SubmitResponse{}, []string{"segment_id", "state", "position", "accepted_at", "voided_segments"}},
		{"CancelRequest", CancelRequest{}, []string{"reason", "requested_by"}},
		{"CancelResponse", CancelResponse{}, []string{"voided_segments", "next_base"}},
		{"RetryRequest", RetryRequest{}, []string{"requested_by"}},
		{"RetryResponse", RetryResponse{}, []string{"state"}},
		{"AcceptRequest", AcceptRequest{}, []string{"reason", "requested_by"}},
		{"AcceptResponse", AcceptResponse{}, []string{"state"}},
		{"ReportResponse", ReportResponse{}, []string{"target", "from", "to", "landed", "voided", "checks", "rates", "breakages", "retries", "urgent_inserts", "performance", "has_more"}},
		{"ReportLanded", ReportLanded{}, []string{"segment_id", "tag", "base", "head", "landed_at", "duration_seconds", "check_pr"}},
		{"ReportVoided", ReportVoided{}, []string{"segment_id", "tag", "reason", "reason_detail", "voided_at"}},
		{"ReportBreakage", ReportBreakage{}, []string{"since", "failing", "closed_at"}},
		{"ReportChecks", ReportChecks{}, []string{"runs", "passed", "failed", "median_run_seconds"}},
		{"ReportRates", ReportRates{}, []string{"first_pass", "first_pass_numerator", "first_pass_denominator", "median_time_to_land_seconds"}},
		{"ReportPerformance", ReportPerformance{}, []string{"histograms", "jobs"}},
		{"ReportHistogram", ReportHistogram{}, []string{"name", "labels", "bounds", "counts", "sum_seconds", "count", "p50_seconds", "p90_seconds", "p99_seconds"}},
		{"ReportJob", ReportJob{}, []string{"name", "runs", "passed", "failed", "median_seconds", "p90_seconds"}},
		{"ReportHasMore", ReportHasMore{}, []string{"landed", "voided", "breakages"}},
		{"SyncRequest", SyncRequest{}, nil},
		{"SyncResponse", SyncResponse{}, []string{"observed_at"}},
		{"PauseRequest", PauseRequest{}, []string{"reason", "requested_by"}},
		{"PauseResponse", PauseResponse{}, []string{"state", "since", "reason", "landing_segment_id"}},
		{"ResumeRequest", ResumeRequest{}, []string{"reason", "requested_by"}},
		{"ResumeResponse", ResumeResponse{}, []string{"state"}},
		{"ConfigRequest", ConfigRequest{}, nil},
		{"ConfigResponse", ConfigResponse{}, []string{"default_target", "allowed_targets", "max_targets", "targets", "train_capacity", "poll_interval", "failure_timeout", "submit_window_timeout", "max_concurrent_jobs", "self_hosted_labels", "history_retention", "event_retention", "cleanup_interval"}},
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
		{"SegmentRequest", SegmentRequest{}, "path", []string{"id"}},
		{"SegmentRequest", SegmentRequest{}, "query", []string{"project"}},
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
	wantOrder := []string{"segment_id", "state", "position", "accepted_at", "voided_segments"}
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
	for _, needle := range contractFixtureObservedAtNeedles {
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
	typeField, ok := reflect.TypeOf(ErrorBody{}).FieldByName("Type")
	if !ok || !strings.Contains(typeField.Tag.Get("description"), "urn:devflow:<code>") {
		t.Errorf("ErrorBody.Type description = %q, want urn:devflow:<code>", typeField.Tag.Get("description"))
	}
	cases := []struct {
		name   string
		value  any
		fields []string
	}{
		{"InvalidRequestErrorBody", InvalidRequestErrorBody{}, []string{"type", "title", "status", "detail", "instance", "target", "allowed_targets"}},
		{"ConflictErrorBody", ConflictErrorBody{}, []string{"type", "title", "status", "detail", "instance", "next_base", "current_target_head", "insert_points", "actual_head", "branch_in_flight", "capacity", "max_targets", "landing_segment_id", "window_holder"}},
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

func assertSpecObservedAtDescription(t *testing.T) {
	t.Helper()
	description := operationDescriptor(t, trainOperations, "train.status").Description
	for _, needle := range contractFixtureObservedAtNeedles {
		if !strings.Contains(description, needle) {
			t.Errorf("train.status description lacks %q: %q", needle, description)
		}
	}
	observedAt, ok := reflect.TypeOf(StatusResponse{}).FieldByName("ObservedAt")
	if !ok {
		t.Fatal("StatusResponse has no ObservedAt field")
	}
	fieldDescription := observedAt.Tag.Get("description")
	for _, needle := range contractFixtureObservedAtNeedles {
		if !strings.Contains(fieldDescription, needle) {
			t.Errorf("StatusResponse.ObservedAt description lacks %q: %q", needle, fieldDescription)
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
