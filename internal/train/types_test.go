package train

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const wi1ProjectDescription = "Project full name owner/repo; omitted uses the current session's default project; HTTP calls without a session must provide it."

func wi1IntPtr(v int) *int          { return &v }
func wi1Int64Ptr(v int64) *int64    { return &v }
func wi1StringPtr(v string) *string { return &v }

func wi1JSONFields(typ reflect.Type) []string {
	fields := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		fields = append(fields, name)
	}
	slices.Sort(fields)
	return fields
}

func wi1JSONFieldIndex(typ reflect.Type) map[string]int {
	indexes := map[string]int{}
	for i := 0; i < typ.NumField(); i++ {
		name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		indexes[name] = i
	}
	return indexes
}

func wi1TagValues(typ reflect.Type, tag string) []string {
	values := make([]string, 0, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		if value := typ.Field(i).Tag.Get(tag); value != "" {
			values = append(values, strings.Split(value, ",")[0])
		}
	}
	slices.Sort(values)
	return values
}

// wi1DecodeJSONBody applies speed's JSON body rule: only json-tagged fields
// are described by the body schema and any other member is unknown.
func wi1DecodeJSONBody(typ reflect.Type, raw []byte) (reflect.Value, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		return reflect.Value{}, err
	}
	value := reflect.New(typ).Elem()
	indexes := wi1JSONFieldIndex(typ)
	for name, member := range members {
		index, ok := indexes[name]
		if !ok {
			return reflect.Value{}, fmt.Errorf("unknown member %q", name)
		}
		if err := json.Unmarshal(member, value.Field(index).Addr().Interface()); err != nil {
			return reflect.Value{}, err
		}
	}
	return value, nil
}

func wi1MapKeys(value map[string]any) []string {
	keys := make([]string, 0, len(value))
	for key := range value {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func wi1Decode(t *testing.T, encoded []byte) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("decoding %s: %v", encoded, err)
	}
	return fields
}

func TestTypesRequestProjectScope(t *testing.T) {
	cases := []struct {
		name       string
		value      any
		path       []string
		queries    []string
		jsonFields []string
	}{
		{"StatusRequest", StatusRequest{}, []string{"target"}, []string{"project"}, nil},
		{"SubmitRequest", SubmitRequest{}, nil, []string{"project"}, []string{"base", "branch", "head", "mode", "reason", "requested_by", "tag", "target"}},
		{"CancelRequest", CancelRequest{}, []string{"id"}, []string{"project"}, []string{"reason", "requested_by"}},
		{"RetryRequest", RetryRequest{}, []string{"id"}, []string{"project"}, []string{"requested_by"}},
		{"AcceptRequest", AcceptRequest{}, []string{"id"}, []string{"project"}, []string{"reason", "requested_by"}},
		{"SegmentRequest", SegmentRequest{}, []string{"id"}, []string{"project"}, nil},
		{"ReportRequest", ReportRequest{}, []string{"target"}, []string{"limit", "project", "since"}, nil},
		{"SyncRequest", SyncRequest{}, []string{"target"}, []string{"project"}, nil},
		{"PauseRequest", PauseRequest{}, []string{"target"}, []string{"project"}, []string{"reason", "requested_by"}},
		{"ResumeRequest", ResumeRequest{}, []string{"target"}, []string{"project"}, []string{"reason", "requested_by"}},
		{"ConfigRequest", ConfigRequest{}, nil, []string{"project"}, nil},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			typ := reflect.TypeOf(testCase.value)
			if got := wi1TagValues(typ, "path"); !slices.Equal(got, testCase.path) {
				t.Errorf("%s path parameters = %v, want %v", testCase.name, got, testCase.path)
			}
			if got := wi1TagValues(typ, "query"); !slices.Equal(got, testCase.queries) {
				t.Errorf("%s query parameters = %v, want %v", testCase.name, got, testCase.queries)
			}
			project, ok := typ.FieldByName("Project")
			if !ok {
				t.Fatalf("%s lacks Project field", testCase.name)
			}
			if project.Type.Kind() != reflect.String {
				t.Errorf("%s Project type = %v, want string", testCase.name, project.Type)
			}
			if got := project.Tag.Get("query"); got != "project" {
				t.Errorf("%s Project query tag = %q, want project", testCase.name, got)
			}
			if got := project.Tag.Get("description"); got != wi1ProjectDescription {
				t.Errorf("%s Project description = %q, want %q", testCase.name, got, wi1ProjectDescription)
			}
			if got := project.Tag.Get("json"); got != "" {
				t.Errorf("%s Project has json tag %q, want none", testCase.name, got)
			}
			fields := wi1JSONFields(typ)
			wantFields := append([]string(nil), testCase.jsonFields...)
			slices.Sort(wantFields)
			if !slices.Equal(fields, wantFields) {
				t.Errorf("%s JSON body fields = %v, want %v", testCase.name, fields, wantFields)
			}
			if slices.Contains(fields, "project") {
				t.Errorf("%s JSON body fields include project", testCase.name)
			}
		})
	}
}

func TestTypesConfigRequestShape(t *testing.T) {
	typ := reflect.TypeOf(ConfigRequest{})
	if typ.NumField() != 1 {
		t.Fatalf("ConfigRequest has %d fields, want only Project", typ.NumField())
	}
	field := typ.Field(0)
	if field.Name != "Project" || field.Type.Kind() != reflect.String {
		t.Errorf("ConfigRequest field = %s %v, want Project string", field.Name, field.Type)
	}
	if got := field.Tag.Get("query"); got != "project" {
		t.Errorf("ConfigRequest Project query tag = %q, want project", got)
	}
	if got := field.Tag.Get("description"); got != wi1ProjectDescription {
		t.Errorf("ConfigRequest Project description = %q", got)
	}
	if got := field.Tag.Get("json"); got != "" {
		t.Errorf("ConfigRequest Project json tag = %q, want none", got)
	}
	if got := field.Tag.Get("path"); got != "" {
		t.Errorf("ConfigRequest Project path tag = %q, want none", got)
	}
	value := ConfigRequest{Project: "owner/repo"}
	if value.Project != "owner/repo" {
		t.Errorf("ConfigRequest Project = %q", value.Project)
	}
}

func TestTypesRequestBodyRejectsProject(t *testing.T) {
	for _, value := range []any{
		SubmitRequest{},
		CancelRequest{},
		RetryRequest{},
		AcceptRequest{},
		PauseRequest{},
		ResumeRequest{},
	} {
		typ := reflect.TypeOf(value)
		t.Run(typ.Name(), func(t *testing.T) {
			_, err := wi1DecodeJSONBody(typ, []byte(`{"project":"owner/repo"}`))
			if err == nil {
				t.Fatalf("%s JSON body accepted project", typ.Name())
			}
			if !strings.Contains(err.Error(), `unknown member "project"`) {
				t.Errorf("%s project error = %v", typ.Name(), err)
			}
		})
	}
}

func TestTypesRequestBodyDecoding(t *testing.T) {
	submit, err := wi1DecodeJSONBody(reflect.TypeOf(SubmitRequest{}), []byte(`{
		"target":"main","branch":"train/main/1","head":"abc","base":"def",
		"tag":"pr-7","requested_by":"engineer","mode":"urgent","reason":"hotfix"
	}`))
	if err != nil {
		t.Fatalf("decoding SubmitRequest: %v", err)
	}
	gotSubmit := submit.Interface().(SubmitRequest)
	wantSubmit := SubmitRequest{
		Target: "main", Branch: "train/main/1", Head: "abc", Base: "def",
		Tag: "pr-7", RequestedBy: "engineer", Mode: "urgent", Reason: "hotfix",
	}
	if gotSubmit != wantSubmit {
		t.Errorf("SubmitRequest = %+v, want %+v", gotSubmit, wantSubmit)
	}

	cancel, err := wi1DecodeJSONBody(reflect.TypeOf(CancelRequest{}), []byte(`{"reason":"superseded","requested_by":"engineer"}`))
	if err != nil {
		t.Fatalf("decoding CancelRequest: %v", err)
	}
	if got := cancel.Interface().(CancelRequest); got.Reason != "superseded" || got.RequestedBy != "engineer" {
		t.Errorf("CancelRequest = %+v", got)
	}

	retry, err := wi1DecodeJSONBody(reflect.TypeOf(RetryRequest{}), []byte(`{"requested_by":"engineer"}`))
	if err != nil {
		t.Fatalf("decoding RetryRequest: %v", err)
	}
	if got := retry.Interface().(RetryRequest); got.RequestedBy != "engineer" {
		t.Errorf("RetryRequest = %+v", got)
	}

	pause, err := wi1DecodeJSONBody(reflect.TypeOf(PauseRequest{}), []byte(`{"reason":"incident","requested_by":"op"}`))
	if err != nil {
		t.Fatalf("decoding PauseRequest: %v", err)
	}
	if got := pause.Interface().(PauseRequest); got.Reason != "incident" || got.RequestedBy != "op" {
		t.Errorf("PauseRequest = %+v", got)
	}
}

func TestTypesStatusResponseWire(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 42, 10, 0, time.UTC)
	response := StatusResponse{
		Target:     "main",
		TargetHead: "1111111111111111111111111111111111111111",
		NextBase:   "2222222222222222222222222222222222222222",
		Segments: []SegmentStatus{{
			SegmentID:     42,
			Kind:          "urgent",
			Branch:        "train/main/urgent",
			Base:          "1111111111111111111111111111111111111111",
			Head:          "2222222222222222222222222222222222222222",
			State:         "failed",
			CheckPR:       wi1IntPtr(77),
			Tag:           "pr-7",
			RequestedBy:   "engineer",
			AcceptedAt:    at,
			BlockedBy:     "failure_pending",
			BlockedDetail: wi1StringPtr("waiting for review"),
			Failure: &FailureEvidence{
				Checks: []FailureCheck{{
					Check:      "unit",
					AppID:      15368,
					Source:     "check_run",
					RunID:      wi1Int64Ptr(902),
					Job:        wi1StringPtr("unit"),
					Tests:      []string{"TestCacheEviction"},
					Conclusion: wi1StringPtr("failure"),
					State:      nil,
					LogURL:     wi1StringPtr("https://example.test/log"),
					TargetURL:  nil,
				}},
				DiffFiles:     []string{"internal/cache/eviction.go"},
				DiffFileCount: 1,
				Attempts:      2,
			},
		}},
		Resources: map[string]ResourceStatus{
			"hosted": {MaxConcurrentJobs: wi1IntPtr(8), Pending: 1, Available: wi1IntPtr(6)},
		},
		Broken: &BreakageStatus{
			Since:      at,
			Failing:    []FailureCheck{},
			LastPassed: "0000000000000000000000000000000000000000",
		},
		Paused:     PausedStatus{Paused: true, Since: at.Add(-time.Hour), Reason: "incident"},
		ObservedAt: at,
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshalling StatusResponse: %v", err)
	}
	fields := wi1Decode(t, encoded)
	wantKeys := []string{
		"broken", "next_base", "observed_at", "paused",
		"resources", "segments", "submit_window", "target", "target_head",
	}
	if got := wi1MapKeys(fields); !slices.Equal(got, wantKeys) {
		t.Errorf("StatusResponse keys = %v, want %v", got, wantKeys)
	}
	if fields["paused"].(map[string]any)["reason"] != "incident" {
		t.Errorf("StatusResponse paused = %#v", fields["paused"])
	}
	segment := fields["segments"].([]any)[0].(map[string]any)
	failure := segment["failure"].(map[string]any)
	check := failure["checks"].([]any)[0].(map[string]any)
	if check["run_id"] != float64(902) || check["job"] != "unit" || check["conclusion"] != "failure" {
		t.Errorf("FailureCheck = %#v", check)
	}
	if check["state"] != nil || check["target_url"] != nil {
		t.Errorf("FailureCheck nullable fields = %#v, want null", check)
	}
	if check["log_url"] != "https://example.test/log" {
		t.Errorf("FailureCheck log_url = %#v", check["log_url"])
	}

	var decoded StatusResponse
	if err = json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshalling StatusResponse: %v", err)
	}
	if decoded.Target != "main" || !decoded.ObservedAt.Equal(at) {
		t.Errorf("StatusResponse decoded = %+v", decoded)
	}
	if len(decoded.Segments) != 1 || decoded.Segments[0].Failure == nil || decoded.Segments[0].Failure.Checks[0].Check != "unit" {
		t.Errorf("StatusResponse segments decoded = %+v", decoded.Segments)
	}
	if !decoded.Paused.Paused || decoded.Paused.Reason != "incident" {
		t.Errorf("StatusResponse paused decoded = %+v", decoded.Paused)
	}
	if decoded.Broken == nil || decoded.Broken.LastPassed != "0000000000000000000000000000000000000000" {
		t.Errorf("StatusResponse broken decoded = %+v", decoded.Broken)
	}

	var zero StatusResponse
	zeroEncoded, err := json.Marshal(zero)
	if err != nil {
		t.Fatalf("marshalling zero StatusResponse: %v", err)
	}
	zeroFields := wi1Decode(t, zeroEncoded)
	if got := wi1MapKeys(zeroFields); !slices.Equal(got, wantKeys) {
		t.Errorf("zero StatusResponse keys = %v, want %v", got, wantKeys)
	}
	if zeroFields["broken"] != nil {
		t.Errorf("zero StatusResponse broken = %#v, want null", zeroFields["broken"])
	}
	if zeroFields["submit_window"] != nil {
		t.Errorf("zero StatusResponse submit_window = %#v, want null", zeroFields["submit_window"])
	}
	if zeroFields["paused"] != false {
		t.Errorf("zero StatusResponse paused = %#v, want false", zeroFields["paused"])
	}
	if zeroFields["segments"] != nil || zeroFields["resources"] != nil {
		t.Errorf("zero StatusResponse slices/maps = segments %#v resources %#v, want null", zeroFields["segments"], zeroFields["resources"])
	}

	var minimalSegment SegmentStatus
	minimalEncoded, err := json.Marshal(minimalSegment)
	if err != nil {
		t.Fatalf("marshalling zero SegmentStatus: %v", err)
	}
	minimalFields := wi1Decode(t, minimalEncoded)
	for _, field := range []string{"check_pr", "blocked_detail", "failure"} {
		if minimalFields[field] != nil {
			t.Errorf("zero SegmentStatus %s = %#v, want null", field, minimalFields[field])
		}
	}
}

func TestTypesPausedStatusUnion(t *testing.T) {
	var unpaused PausedStatus
	encoded, err := json.Marshal(unpaused)
	if err != nil {
		t.Fatalf("marshalling false PausedStatus: %v", err)
	}
	if string(encoded) != "false" {
		t.Errorf("unpaused PausedStatus = %s, want false", encoded)
	}
	var decoded PausedStatus
	if err = json.Unmarshal([]byte("false"), &decoded); err != nil {
		t.Fatalf("unmarshalling false PausedStatus: %v", err)
	}
	if decoded.Paused || !decoded.Since.IsZero() || decoded.Reason != "" {
		t.Errorf("false PausedStatus decoded as %+v", decoded)
	}

	zone := time.FixedZone("UTC+8", 8*60*60)
	since := time.Date(2026, 12, 14, 17, 50, 0, 0, zone)
	paused := PausedStatus{Paused: true, Since: since, Reason: "GitHub incident"}
	encoded, err = json.Marshal(paused)
	if err != nil {
		t.Fatalf("marshalling paused PausedStatus: %v", err)
	}
	fields := wi1Decode(t, encoded)
	if fields["since"] != "2026-12-14T09:50:00Z" || fields["reason"] != "GitHub incident" {
		t.Errorf("paused PausedStatus = %s", encoded)
	}
	if got := wi1MapKeys(fields); !slices.Equal(got, []string{"reason", "since"}) {
		t.Errorf("paused PausedStatus keys = %v", got)
	}
	if err = json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshalling paused PausedStatus: %v", err)
	}
	if !decoded.Paused || !decoded.Since.Equal(since) || decoded.Reason != "GitHub incident" {
		t.Errorf("paused PausedStatus decoded as %+v", decoded)
	}
	if err = json.Unmarshal([]byte(`true`), &decoded); err == nil {
		t.Error("PausedStatus accepted true, want only false or an object")
	}

	schema, err := (PausedStatus{}).JSONSchemaBytes()
	if err != nil {
		t.Fatalf("PausedStatus JSONSchemaBytes: %v", err)
	}
	wantSchema := `{"oneOf":[{"type":"boolean","const":false},{"type":"object","properties":{"since":{"type":"string","format":"date-time","description":"When the target was paused."},"reason":{"type":"string","description":"Reason the target was paused."}},"required":["since","reason"],"additionalProperties":false}]}`
	if string(schema) != wantSchema {
		t.Errorf("PausedStatus schema = %s, want %s", schema, wantSchema)
	}
}

func TestTypesResourceStatusWire(t *testing.T) {
	cases := []struct {
		name     string
		value    ResourceStatus
		wantKeys []string
		want     map[string]any
	}{
		{
			name:     "hosted unlimited without in progress",
			value:    ResourceStatus{Pending: 1, Available: nil},
			wantKeys: []string{"available", "max_concurrent_jobs", "pending"},
			want:     map[string]any{"available": nil, "max_concurrent_jobs": nil, "pending": float64(1)},
		},
		{
			name:     "hosted limited with in progress",
			value:    ResourceStatus{MaxConcurrentJobs: wi1IntPtr(8), InProgress: wi1IntPtr(2), Pending: 1, Available: wi1IntPtr(5)},
			wantKeys: []string{"available", "in_progress", "max_concurrent_jobs", "pending"},
			want:     map[string]any{"available": float64(5), "in_progress": float64(2), "max_concurrent_jobs": float64(8), "pending": float64(1)},
		},
		{
			name:     "self-hosted online and busy",
			value:    ResourceStatus{Online: wi1IntPtr(3), Busy: wi1IntPtr(1), MaxConcurrentJobs: wi1IntPtr(8), InProgress: wi1IntPtr(4), Pending: 0, Available: wi1IntPtr(2)},
			wantKeys: []string{"available", "busy", "online", "pending"},
			want:     map[string]any{"available": float64(2), "busy": float64(1), "online": float64(3), "pending": float64(0)},
		},
		{
			name:     "self-hosted busy only",
			value:    ResourceStatus{Busy: wi1IntPtr(0), Pending: 0, Available: nil},
			wantKeys: []string{"available", "busy", "pending"},
			want:     map[string]any{"available": nil, "busy": float64(0), "pending": float64(0)},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			encoded, err := json.Marshal(testCase.value)
			if err != nil {
				t.Fatalf("marshalling ResourceStatus: %v", err)
			}
			fields := wi1Decode(t, encoded)
			if got := wi1MapKeys(fields); !slices.Equal(got, testCase.wantKeys) {
				t.Errorf("ResourceStatus keys = %v, want %v", got, testCase.wantKeys)
			}
			for key, want := range testCase.want {
				if !reflect.DeepEqual(fields[key], want) {
					t.Errorf("ResourceStatus %s = %#v, want %#v", key, fields[key], want)
				}
			}
		})
	}
}

func TestTypesResponsePayloads(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 42, 10, 0, time.UTC)
	responses := []struct {
		name     string
		value    any
		wantKeys []string
	}{
		{"SubmitResponse", SubmitResponse{}, []string{"accepted_at", "position", "segment_id", "state", "voided_segments"}},
		{"CancelResponse", CancelResponse{}, []string{"next_base", "voided_segments"}},
		{"RetryResponse", RetryResponse{}, []string{"state"}},
		{"AcceptResponse", AcceptResponse{}, []string{"state"}},
		{"ResumeResponse", ResumeResponse{}, []string{"state"}},
		{"SyncResponse", SyncResponse{}, []string{"observed_at"}},
	}
	for _, testCase := range responses {
		t.Run(testCase.name, func(t *testing.T) {
			encoded, err := json.Marshal(testCase.value)
			if err != nil {
				t.Fatalf("marshalling %s: %v", testCase.name, err)
			}
			fields := wi1Decode(t, encoded)
			if got := wi1MapKeys(fields); !slices.Equal(got, testCase.wantKeys) {
				t.Errorf("%s keys = %v, want %v", testCase.name, got, testCase.wantKeys)
			}
		})
	}

	submit := SubmitResponse{
		SegmentID:      42,
		State:          "accepted",
		Position:       1,
		AcceptedAt:     at,
		VoidedSegments: []int64{},
	}
	encoded, err := json.Marshal(submit)
	if err != nil {
		t.Fatalf("marshalling SubmitResponse: %v", err)
	}
	fields := wi1Decode(t, encoded)
	if voided, ok := fields["voided_segments"].([]any); !ok || len(voided) != 0 {
		t.Errorf("SubmitResponse voided_segments = %#v, want empty array", fields["voided_segments"])
	}
	var decoded SubmitResponse
	if err = json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshalling SubmitResponse: %v", err)
	}
	if decoded.SegmentID != 42 || decoded.Position != 1 || !decoded.AcceptedAt.Equal(at) || decoded.VoidedSegments == nil {
		t.Errorf("SubmitResponse decoded = %+v", decoded)
	}

	pause := PauseResponse{State: "paused", Since: at, Reason: "incident"}
	encoded, err = json.Marshal(pause)
	if err != nil {
		t.Fatalf("marshalling PauseResponse: %v", err)
	}
	fields = wi1Decode(t, encoded)
	if _, ok := fields["landing_segment_id"]; ok {
		t.Errorf("PauseResponse omitted landing_segment_id invented: %s", encoded)
	}
	pause.LandingSegmentID = 42
	encoded, err = json.Marshal(pause)
	if err != nil {
		t.Fatalf("marshalling PauseResponse with landing segment: %v", err)
	}
	fields = wi1Decode(t, encoded)
	if fields["landing_segment_id"] != float64(42) {
		t.Errorf("PauseResponse landing_segment_id = %#v, want 42", fields["landing_segment_id"])
	}
}

func TestTypesSegmentResponsePayloads(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 42, 10, 0, time.UTC)
	base := SegmentResponse{
		SegmentID: 7,
		Target:    "main",
		Branch:    "segment/7",
		Base:      "base",
		Head:      "head",
		State:     "accepted",
	}

	fields := wi1Decode(t, mustMarshalJSON(t, base))
	wantKeys := []string{"accepted_failure", "base", "branch", "failed", "head", "segment_id", "state", "tag", "target"}
	if got := wi1MapKeys(fields); !slices.Equal(got, wantKeys) {
		t.Errorf("SegmentResponse keys = %v, want %v", got, wantKeys)
	}
	if tag, ok := fields["tag"].(string); !ok || tag != "" {
		t.Errorf("SegmentResponse tag = %#v, want empty string", fields["tag"])
	}
	for _, optional := range []string{"voided", "landed_at", "failure"} {
		if _, ok := fields[optional]; ok {
			t.Errorf("SegmentResponse emitted %q for accepted state: %#v", optional, fields)
		}
	}

	landed := base
	landed.State = "landed"
	landed.LandedAt = &at
	fields = wi1Decode(t, mustMarshalJSON(t, landed))
	if fields["landed_at"] != at.Format(time.RFC3339) {
		t.Errorf("SegmentResponse landed_at = %#v, want %s", fields["landed_at"], at.Format(time.RFC3339))
	}
	for _, optional := range []string{"voided", "failure"} {
		if _, ok := fields[optional]; ok {
			t.Errorf("SegmentResponse emitted %q for landed state: %#v", optional, fields)
		}
	}

	voided := base
	voided.State = "voided"
	voided.Voided = &SegmentVoided{Reason: "cancelled", ReasonDetail: "no longer needed", At: at}
	fields = wi1Decode(t, mustMarshalJSON(t, voided))
	voidedObject, ok := fields["voided"].(map[string]any)
	if !ok {
		t.Fatalf("SegmentResponse voided = %#v, want object", fields["voided"])
	}
	if got := wi1MapKeys(voidedObject); !slices.Equal(got, []string{"at", "reason", "reason_detail"}) {
		t.Errorf("SegmentResponse voided keys = %v, want [at reason reason_detail]", got)
	}
	if voidedObject["reason"] != "cancelled" || voidedObject["reason_detail"] != "no longer needed" || voidedObject["at"] != at.Format(time.RFC3339) {
		t.Errorf("SegmentResponse voided = %#v", voidedObject)
	}
	for _, optional := range []string{"landed_at", "failure"} {
		if _, ok := fields[optional]; ok {
			t.Errorf("SegmentResponse emitted %q for voided state: %#v", optional, fields)
		}
	}

	failed := base
	failed.State = "failed"
	failed.Failed = true
	fields = wi1Decode(t, mustMarshalJSON(t, failed))
	if _, ok := fields["failure"]; ok {
		t.Errorf("SegmentResponse emitted failure without stored evidence: %#v", fields)
	}
	failed.Failure = &FailureEvidence{Checks: []FailureCheck{}, DiffFiles: []string{}, DiffFileCount: 0, Attempts: 1}
	fields = wi1Decode(t, mustMarshalJSON(t, failed))
	if _, ok := fields["failure"].(map[string]any); !ok {
		t.Errorf("SegmentResponse failure = %#v, want object", fields["failure"])
	}
	for _, optional := range []string{"voided", "landed_at"} {
		if _, ok := fields[optional]; ok {
			t.Errorf("SegmentResponse emitted %q for failed state: %#v", optional, fields)
		}
	}
}

func mustMarshalJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshalling %T: %v", value, err)
	}
	return encoded
}

func TestTypesReportPayloads(t *testing.T) {
	from := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	landedAt := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	report := ReportResponse{
		Target: "main",
		From:   from,
		To:     to,
		Landed: []ReportLanded{{
			SegmentID: 42, Tag: "pr-7", Base: "base", Head: "head", LandedAt: landedAt, DurationSeconds: 120,
		}},
		Voided: []ReportVoided{{
			SegmentID: 43, Tag: "", Reason: "cancelled", ReasonDetail: "no longer needed", VoidedAt: landedAt,
		}},
		Checks: ReportChecks{Runs: 4, Passed: 3, Failed: 1, MedianRunSeconds: 90},
		Rates: ReportRates{
			FirstPass:               nil,
			FirstPassNumerator:      3,
			FirstPassDenominator:    4,
			MedianTimeToLandSeconds: 300,
		},
		Breakages: []ReportBreakage{{
			Since:    from,
			Failing:  []FailureCheck{},
			ClosedAt: nil,
		}},
		Retries:       2,
		UrgentInserts: 1,
		Performance: ReportPerformance{
			Histograms: []ReportHistogram{{
				Name:       "run_duration_seconds",
				Labels:     map[string]string{"conclusion": "success"},
				Bounds:     []float64{60, 300},
				Counts:     []uint64{1, 3, 4},
				SumSeconds: 480,
				Count:      4,
				P50Seconds: 90,
				P90Seconds: 240,
				P99Seconds: 280,
			}},
			Jobs: []ReportJob{{
				Name: "unit", Runs: 4, Passed: 3, Failed: 1, MedianSeconds: 80, P90Seconds: 200,
			}},
		},
		HasMore: ReportHasMore{Landed: true},
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshalling ReportResponse: %v", err)
	}
	fields := wi1Decode(t, encoded)
	wantKeys := []string{
		"breakages", "checks", "from", "has_more", "landed", "performance",
		"rates", "retries", "target", "to", "urgent_inserts", "voided",
	}
	if got := wi1MapKeys(fields); !slices.Equal(got, wantKeys) {
		t.Errorf("ReportResponse keys = %v, want %v", got, wantKeys)
	}
	landed := fields["landed"].([]any)[0].(map[string]any)
	if landed["tag"] != "pr-7" || landed["duration_seconds"] != float64(120) {
		t.Errorf("ReportLanded = %#v", landed)
	}
	wantLandedKeys := []string{"base", "check_pr", "duration_seconds", "head", "landed_at", "segment_id", "tag"}
	if got := wi1MapKeys(landed); !slices.Equal(got, wantLandedKeys) {
		t.Errorf("ReportLanded keys = %v, want %v", got, wantLandedKeys)
	}
	if checkPR, ok := landed["check_pr"]; !ok || checkPR != nil {
		t.Errorf("ReportLanded check_pr = %#v (present %v), want null without a check request", checkPR, ok)
	}
	rates := fields["rates"].(map[string]any)
	if _, ok := rates["first_pass"]; ok {
		t.Errorf("ReportRates includes first_pass %s, want omitted when nil", encoded)
	}
	breakage := fields["breakages"].([]any)[0].(map[string]any)
	if _, ok := breakage["closed_at"]; ok {
		t.Errorf("ReportBreakage includes closed_at %s, want omitted when nil", encoded)
	}
	performance := fields["performance"].(map[string]any)
	histogram := performance["histograms"].([]any)[0].(map[string]any)
	for _, key := range []string{"name", "labels", "bounds", "counts", "sum_seconds", "count", "p50_seconds", "p90_seconds", "p99_seconds"} {
		if _, ok := histogram[key]; !ok {
			t.Errorf("ReportHistogram lacks %q: %#v", key, histogram)
		}
	}
	job := performance["jobs"].([]any)[0].(map[string]any)
	for _, key := range []string{"name", "runs", "passed", "failed", "median_seconds", "p90_seconds"} {
		if _, ok := job[key]; !ok {
			t.Errorf("ReportJob lacks %q: %#v", key, job)
		}
	}

	firstPass := 0.75
	closedAt := landedAt
	report.Rates.FirstPass = &firstPass
	report.Breakages[0].ClosedAt = &closedAt
	var decoded ReportResponse
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshalling populated ReportResponse: %v", err)
	}
	if err = json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshalling ReportResponse: %v", err)
	}
	if decoded.Rates.FirstPass == nil || *decoded.Rates.FirstPass != firstPass {
		t.Errorf("ReportRates first_pass decoded = %v", decoded.Rates.FirstPass)
	}
	if len(decoded.Breakages) != 1 || decoded.Breakages[0].ClosedAt == nil || !decoded.Breakages[0].ClosedAt.Equal(closedAt) {
		t.Errorf("ReportBreakage closed_at decoded = %+v", decoded.Breakages)
	}

	var zero ReportResponse
	zeroEncoded, err := json.Marshal(zero)
	if err != nil {
		t.Fatalf("marshalling zero ReportResponse: %v", err)
	}
	zeroFields := wi1Decode(t, zeroEncoded)
	if got := wi1MapKeys(zeroFields); !slices.Equal(got, wantKeys) {
		t.Errorf("zero ReportResponse keys = %v, want %v", got, wantKeys)
	}
}

func TestTypesConfigPayloads(t *testing.T) {
	response := ConfigResponse{
		DefaultTarget:       "main",
		AllowedTargets:      []string{"main", "release/*"},
		MaxTargets:          64,
		Targets:             []TargetConfig{{Name: "main", Source: "configured"}},
		TrainCapacity:       8,
		PollInterval:        "20s",
		FailureTimeout:      "30m",
		SubmitWindowTimeout: "5m",
		MaxConcurrentJobs:   nil,
		SelfHostedLabels:    []string{"self-hosted"},
		HistoryRetention:    "2160h",
		EventRetention:      "2160h",
		CleanupInterval:     "1h",
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshalling ConfigResponse: %v", err)
	}
	fields := wi1Decode(t, encoded)
	wantKeys := []string{
		"allowed_targets", "cleanup_interval", "default_target", "event_retention",
		"failure_timeout", "history_retention", "max_concurrent_jobs", "max_targets",
		"poll_interval", "self_hosted_labels", "submit_window_timeout", "targets",
		"train_capacity",
	}
	if got := wi1MapKeys(fields); !slices.Equal(got, wantKeys) {
		t.Errorf("ConfigResponse keys = %v, want %v", got, wantKeys)
	}
	if fields["max_concurrent_jobs"] != nil {
		t.Errorf("ConfigResponse max_concurrent_jobs = %#v, want null", fields["max_concurrent_jobs"])
	}
	target := fields["targets"].([]any)[0].(map[string]any)
	if target["name"] != "main" || target["source"] != "configured" {
		t.Errorf("TargetConfig = %#v", target)
	}

	limit := 4
	response.MaxConcurrentJobs = &limit
	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshalling ConfigResponse with limit: %v", err)
	}
	var decoded ConfigResponse
	if err = json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshalling ConfigResponse: %v", err)
	}
	if decoded.MaxConcurrentJobs == nil || *decoded.MaxConcurrentJobs != 4 {
		t.Errorf("ConfigResponse max_concurrent_jobs decoded = %v", decoded.MaxConcurrentJobs)
	}
	if decoded.DefaultTarget != "main" || decoded.CleanupInterval != "1h" {
		t.Errorf("ConfigResponse decoded = %+v", decoded)
	}

	var zero ConfigResponse
	zeroEncoded, err := json.Marshal(zero)
	if err != nil {
		t.Fatalf("marshalling zero ConfigResponse: %v", err)
	}
	zeroFields := wi1Decode(t, zeroEncoded)
	if got := wi1MapKeys(zeroFields); !slices.Equal(got, wantKeys) {
		t.Errorf("zero ConfigResponse keys = %v, want %v", got, wantKeys)
	}
	if zeroFields["max_concurrent_jobs"] != nil {
		t.Errorf("zero ConfigResponse max_concurrent_jobs = %#v, want null", zeroFields["max_concurrent_jobs"])
	}
}

func TestTypesEventDraft(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 42, 10, 0, time.UTC)
	payload := SegmentLandedPayload{Target: "main", SchemaVersion: 1, SegmentID: 42}
	draft := EventDraft{
		Type:    "segment_landed",
		At:      at,
		Payload: payload,
	}
	if draft.Type != "segment_landed" || !draft.At.Equal(at) {
		t.Errorf("EventDraft = %+v", draft)
	}
	if got, ok := draft.Payload.(SegmentLandedPayload); !ok || got.SegmentID != 42 {
		t.Errorf("EventDraft.Payload = %#v, want SegmentLandedPayload", draft.Payload)
	}

	var zero EventDraft
	if zero.Type != "" || !zero.At.IsZero() || zero.Payload != nil {
		t.Errorf("zero EventDraft = %+v, want zero fields", zero)
	}
}

func TestTypesErrorBodyPayloads(t *testing.T) {
	typeField, ok := reflect.TypeOf(ErrorBody{}).FieldByName("Type")
	if !ok || !strings.Contains(typeField.Tag.Get("description"), "urn:devflow:<code>") {
		t.Fatalf("ErrorBody.Type description = %q, want urn:devflow:<code>", typeField.Tag.Get("description"))
	}
	bodies := []struct {
		name     string
		value    any
		wantKeys []string
	}{
		{
			name:     "InvalidRequestErrorBody",
			value:    InvalidRequestErrorBody{ErrorBody: ErrorBody{Type: "urn:devflow:invalid-argument", Status: 400}},
			wantKeys: []string{"detail", "instance", "status", "title", "type"},
		},
		{
			name:     "ConflictErrorBody",
			value:    ConflictErrorBody{ErrorBody: ErrorBody{Type: "urn:devflow:conflict", Status: 409}},
			wantKeys: []string{"detail", "instance", "status", "title", "type"},
		},
	}
	for _, testCase := range bodies {
		t.Run(testCase.name, func(t *testing.T) {
			encoded, err := json.Marshal(testCase.value)
			if err != nil {
				t.Fatalf("marshalling %s: %v", testCase.name, err)
			}
			fields := wi1Decode(t, encoded)
			if got := wi1MapKeys(fields); !slices.Equal(got, testCase.wantKeys) {
				t.Errorf("%s keys = %v, want %v", testCase.name, got, testCase.wantKeys)
			}
		})
	}

	conflict := ConflictErrorBody{
		ErrorBody:         ErrorBody{Type: "urn:devflow:conflict", Title: "conflict", Status: 409, Detail: "base changed"},
		NextBase:          "abc",
		CurrentTargetHead: "def",
		InsertPoints:      []string{"def", "ghi"},
		ActualHead:        "jkl",
		BranchInFlight:    7,
		Capacity:          8,
		MaxTargets:        64,
		LandingSegmentID:  42,
	}
	encoded, err := json.Marshal(conflict)
	if err != nil {
		t.Fatalf("marshalling ConflictErrorBody: %v", err)
	}
	fields := wi1Decode(t, encoded)
	if fields["next_base"] != "abc" || fields["insert_points"].([]any)[0] != "def" || fields["landing_segment_id"] != float64(42) {
		t.Errorf("ConflictErrorBody = %s", encoded)
	}
	var decoded ConflictErrorBody
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshalling ConflictErrorBody: %v", err)
	}
	if decoded.Type != "urn:devflow:conflict" || decoded.Status != 409 || decoded.NextBase != "abc" || len(decoded.InsertPoints) != 2 {
		t.Errorf("ConflictErrorBody decoded = %+v", decoded)
	}
}

type frozenStructField struct {
	name string
	typ  reflect.Type
	tag  string
}

func assertFrozenStructFields(t *testing.T, name string, typ reflect.Type, want []frozenStructField) {
	t.Helper()
	if typ.Kind() != reflect.Struct {
		t.Fatalf("%s kind = %v, want struct", name, typ.Kind())
	}
	if typ.NumField() != len(want) {
		t.Errorf("%s has %d fields, want %d", name, typ.NumField(), len(want))
	}
	for i, expected := range want {
		if i >= typ.NumField() {
			t.Errorf("%s lacks field %d %s", name, i, expected.name)
			continue
		}
		field := typ.Field(i)
		if field.Name != expected.name || field.Type != expected.typ {
			t.Errorf("%s field %d = %s %v, want %s %v", name, i, field.Name, field.Type, expected.name, expected.typ)
		}
		if gotTag := field.Tag.Get("json"); gotTag != expected.tag {
			t.Errorf("%s.%s json tag = %q, want %q", name, field.Name, gotTag, expected.tag)
		}
	}
}

// TestEventStructFreeze freezes the I-11 Event union field set and JSON tags.
func TestEventStructFreeze(t *testing.T) {
	assertFrozenStructFields(t, "Event", reflect.TypeOf(Event{}), []frozenStructField{
		{"ID", reflect.TypeOf(int64(0)), "id"},
		{"Type", reflect.TypeOf(""), "type"},
		{"At", reflect.TypeOf(time.Time{}), "at"},
		{"Target", reflect.TypeOf(""), "target"},
		{"SchemaVersion", reflect.TypeOf(int(0)), "schema_version"},
		{"SegmentID", reflect.TypeOf(int64(0)), "segment_id,omitempty"},
		{"Kind", reflect.TypeOf(""), "kind,omitempty"},
		{"Branch", reflect.TypeOf(""), "branch,omitempty"},
		{"Base", reflect.TypeOf(""), "base,omitempty"},
		{"Head", reflect.TypeOf(""), "head,omitempty"},
		{"Tag", reflect.TypeOf(""), "tag,omitempty"},
		{"RequestedBy", reflect.TypeOf(""), "requested_by,omitempty"},
		{"Reason", reflect.TypeOf(""), "reason,omitempty"},
		{"ReasonDetail", reflect.TypeOf(""), "reason_detail,omitempty"},
		{"By", reflect.TypeOf(""), "by,omitempty"},
		{"NextBase", reflect.TypeOf(""), "next_base,omitempty"},
		{"VoidedSegments", reflect.TypeOf([]int64(nil)), "voided_segments,omitempty"},
		{"RunIDs", reflect.TypeOf([]int64(nil)), "run_ids,omitempty"},
		{"RunID", reflect.TypeOf(int64(0)), "run_id,omitempty"},
		{"RunURL", reflect.TypeOf(""), "run_url,omitempty"},
		{"Trigger", reflect.TypeOf(""), "trigger,omitempty"},
		{"StartedAt", reflect.TypeOf(time.Time{}), "started_at,omitzero"},
		{"EndedAt", reflect.TypeOf(time.Time{}), "ended_at,omitzero"},
		{"Verdict", reflect.TypeOf(""), "verdict,omitempty"},
		{"Conclusion", reflect.TypeOf(""), "conclusion,omitempty"},
		{"FailedJobs", reflect.TypeOf([]string(nil)), "failed_jobs,omitempty"},
		{"FailedTests", reflect.TypeOf([]string(nil)), "failed_tests,omitempty"},
		{"Failure", reflect.TypeOf((*FailureEvidence)(nil)), "failure,omitempty"},
		{"AcceptedFailure", reflect.TypeOf(false), "accepted_failure,omitempty"},
		{"LandedAt", reflect.TypeOf(time.Time{}), "landed_at,omitzero"},
		{"DurationSeconds", reflect.TypeOf(int64(0)), "duration_seconds,omitempty"},
		{"Since", reflect.TypeOf(time.Time{}), "since,omitzero"},
		{"ClosedAt", reflect.TypeOf(time.Time{}), "closed_at,omitzero"},
		{"Failing", reflect.TypeOf([]FailureCheck(nil)), "failing,omitempty"},
		{"LastPassed", reflect.TypeOf(""), "last_passed,omitempty"},
		{"FixedBy", reflect.TypeOf((*FixedBy)(nil)), "fixed_by,omitempty"},
		{"PreviousHead", reflect.TypeOf(""), "previous_head,omitempty"},
		{"NewHead", reflect.TypeOf(""), "new_head,omitempty"},
		{"LastHead", reflect.TypeOf(""), "last_head,omitempty"},
		{"BlockedBy", reflect.TypeOf(""), "blocked_by,omitempty"},
		{"Detail", reflect.TypeOf(""), "detail,omitempty"},
		{"Open", reflect.TypeOf(int(0)), "open,omitempty"},
		{"Capacity", reflect.TypeOf(int(0)), "capacity,omitempty"},
		{"WindowID", reflect.TypeOf(int64(0)), "window_id,omitempty"},
		{"Position", reflect.TypeOf(int(0)), "position,omitempty"},
		{"Segments", reflect.TypeOf(int(0)), "segments,omitempty"},
		{"Submitted", reflect.TypeOf(int(0)), "submitted,omitempty"},
		{"ExpiresAt", reflect.TypeOf(time.Time{}), "expires_at,omitzero"},
		{"Queued", reflect.TypeOf(false), "queued,omitempty"},
		{"EndReason", reflect.TypeOf(""), "end_reason,omitempty"},
		{"SubmittedSegmentID", reflect.TypeOf((*int64)(nil)), "submitted_segment_id,omitempty"},
	})
	for _, internal := range []string{"SegmentBranch", "SegmentHead", "SegmentSessionID", "ActorSessionID", "WindowSessionID"} {
		if _, ok := reflect.TypeOf(Event{}).FieldByName(internal); ok {
			t.Errorf("Event exposes internal field %s", internal)
		}
	}
}
