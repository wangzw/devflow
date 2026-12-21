package fakegithub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type protectionTestCheckJSON struct {
	Context string          `json:"context"`
	AppID   json.RawMessage `json:"app_id"`
}

type protectionTestProtection struct {
	RequiredStatusChecks struct {
		Contexts []string                  `json:"contexts"`
		Checks   []protectionTestCheckJSON `json:"checks"`
	} `json:"required_status_checks"`
}

type protectionTestRulesetCheck struct {
	Context       string `json:"context"`
	IntegrationID int64  `json:"integration_id"`
}

type protectionTestRuleset []struct {
	Type       string `json:"type"`
	Parameters struct {
		RequiredStatusChecks []protectionTestRulesetCheck `json:"required_status_checks"`
	} `json:"parameters"`
}

func protectionTestDecode(t *testing.T, body []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(body, out); err != nil {
		t.Fatalf("decode JSON %q: %v", body, err)
	}
}

func protectionTestFetchProtection(t *testing.T, rawURL string) (protectionTestProtection, *http.Response, []byte) {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200 (body %s)", rawURL, resp.StatusCode, body)
	}
	var out protectionTestProtection
	protectionTestDecode(t, body, &out)
	return out, resp, body
}

func protectionTestFetchRules(t *testing.T, rawURL string) (protectionTestRuleset, *http.Response, []byte) {
	t.Helper()
	resp, body := request(t, nil, http.MethodGet, rawURL, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200 (body %s)", rawURL, resp.StatusCode, body)
	}
	var out protectionTestRuleset
	protectionTestDecode(t, body, &out)
	return out, resp, body
}

func protectionTestAppID(t *testing.T, raw json.RawMessage) int64 {
	t.Helper()
	if len(raw) == 0 {
		t.Fatalf("check missing app_id")
	}
	if string(raw) == "null" {
		return 0
	}
	var id int64
	if err := json.Unmarshal(raw, &id); err != nil {
		t.Fatalf("decode app_id %s: %v", raw, err)
	}
	if id == 0 {
		t.Fatalf("app_id = %s, want null for unbound", raw)
	}
	return id
}

func protectionTestProtectionChecks(t *testing.T, protection protectionTestProtection) []RequiredCheck {
	t.Helper()
	checks := make([]RequiredCheck, len(protection.RequiredStatusChecks.Checks))
	for i, check := range protection.RequiredStatusChecks.Checks {
		checks[i] = RequiredCheck{Context: check.Context, AppID: protectionTestAppID(t, check.AppID)}
	}
	return checks
}

func protectionTestRulesetChecks(rules protectionTestRuleset) []RequiredCheck {
	var checks []RequiredCheck
	for _, rule := range rules {
		if rule.Type != "required_status_checks" {
			continue
		}
		for _, check := range rule.Parameters.RequiredStatusChecks {
			checks = append(checks, RequiredCheck{Context: check.Context, AppID: check.IntegrationID})
		}
	}
	return checks
}

func protectionTestUnion(groups ...[]RequiredCheck) []RequiredCheck {
	seen := map[RequiredCheck]bool{}
	out := []RequiredCheck{}
	for _, group := range groups {
		for _, check := range group {
			if seen[check] {
				continue
			}
			seen[check] = true
			out = append(out, check)
		}
	}
	return out
}

func protectionTestMessageOnly(t *testing.T, body []byte) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("decode error body %q: %v", body, err)
	}
	if _, present := fields["errors"]; present {
		t.Fatalf("body %s carries structured errors, want message-only 422", body)
	}
	if len(fields) != 1 {
		t.Fatalf("body %s fields = %v, want message-only", body, fields)
	}
	var message string
	raw, ok := fields["message"]
	if !ok {
		t.Fatalf("body %s lacks message", body)
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatalf("decode message %s: %v", raw, err)
	}
	return message
}

func protectionTestRequireErrorField(t *testing.T, body []byte, resource, code, messagePart string) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("decode error body %q: %v", body, err)
	}
	if _, present := fields["message"]; !present {
		t.Fatalf("body %s lacks top-level message", body)
	}
	if _, present := fields["errors"]; !present {
		t.Fatalf("body %s lacks errors array", body)
	}
	errBody := requireRefTestError(t, body, resource, code)
	if messagePart != "" && !strings.Contains(string(body), messagePart) && !strings.Contains(errBody.Message, messagePart) {
		t.Fatalf("error body %s lacks %q", body, messagePart)
	}
}

// TestProtectionAndRulesetResponses checks protection and ruleset read shapes,
// unbound and bound app ids, empty and unset responses, conditional GETs,
// slash branch encoding, replacement and request recording.
func TestProtectionAndRulesetResponses(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 7})
	s.SetRepo("acme/other", Repo{ID: 8})

	repoBase := s.URL() + "/repos/acme/repo"
	byIDBase := s.URL() + "/repositories/7"

	for _, base := range []string{repoBase, byIDBase} {
		resp, body := request(t, nil, http.MethodGet, base+"/branches/main/protection", nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s protection unset status = %d, want 404 (body %s)", base, resp.StatusCode, body)
		}
		if got := protectionTestMessageOnly(t, body); got != "Branch not protected" {
			t.Errorf("%s protection unset message = %q, want Branch not protected", base, got)
		}
		resp, body = request(t, nil, http.MethodGet, base+"/rules/branches/main", nil)
		if resp.StatusCode != http.StatusOK || string(body) != "[]" {
			t.Fatalf("%s rules unset status=%d body=%q, want 200 []", base, resp.StatusCode, body)
		}
		if resp.Header.Get("ETag") == "" {
			t.Errorf("%s rules unset response has no ETag", base)
		}
	}

	input := []RequiredCheck{
		{Context: "unit"},
		{Context: "lint", AppID: 42},
		{Context: "unbound-negative", AppID: -5},
	}
	s.SetProtection("ACME/REPO", "main", input...)
	input[0].Context = "mutated"
	s.SetRuleset("Acme/Repo", "main",
		RequiredCheck{Context: "docs", AppID: 7},
		RequiredCheck{Context: "e2e"},
		RequiredCheck{Context: "negative", AppID: -3},
	)

	protection, resp, _ := protectionTestFetchProtection(t, repoBase+"/branches/main/protection")
	if !reflect.DeepEqual(protection.RequiredStatusChecks.Contexts, []string{"unit", "lint", "unbound-negative"}) {
		t.Errorf("protection contexts = %v", protection.RequiredStatusChecks.Contexts)
	}
	checks := protectionTestProtectionChecks(t, protection)
	wantChecks := []RequiredCheck{{Context: "unit"}, {Context: "lint", AppID: 42}, {Context: "unbound-negative"}}
	if !reflect.DeepEqual(checks, wantChecks) {
		t.Errorf("protection checks = %+v, want %+v", checks, wantChecks)
	}
	if got := string(protection.RequiredStatusChecks.Checks[0].AppID); got != "null" {
		t.Errorf("unbound app_id = %s, want null", got)
	}
	if got := string(protection.RequiredStatusChecks.Checks[1].AppID); got != "42" {
		t.Errorf("bound app_id = %s, want 42", got)
	}
	protectionETag := resp.Header.Get("ETag")
	if protectionETag == "" {
		t.Fatal("protection response has no ETag")
	}
	conditional, conditionalBody := request(t, nil, http.MethodGet, repoBase+"/branches/main/protection", map[string]string{"If-None-Match": protectionETag})
	if conditional.StatusCode != http.StatusNotModified || len(conditionalBody) != 0 || conditional.Header.Get("ETag") != protectionETag {
		t.Fatalf("protection conditional status=%d body=%q ETag=%q", conditional.StatusCode, conditionalBody, conditional.Header.Get("ETag"))
	}

	rules, resp, _ := protectionTestFetchRules(t, repoBase+"/rules/branches/main")
	if len(rules) != 1 || rules[0].Type != "required_status_checks" {
		t.Fatalf("ruleset = %+v, want one required_status_checks rule", rules)
	}
	ruleChecks := rules[0].Parameters.RequiredStatusChecks
	wantRuleChecks := []protectionTestRulesetCheck{
		{Context: "docs", IntegrationID: 7},
		{Context: "e2e", IntegrationID: 0},
		{Context: "negative", IntegrationID: 0},
	}
	if !reflect.DeepEqual(ruleChecks, wantRuleChecks) {
		t.Errorf("ruleset checks = %+v, want %+v", ruleChecks, wantRuleChecks)
	}
	rulesETag := resp.Header.Get("ETag")
	if rulesETag == "" {
		t.Fatal("ruleset response has no ETag")
	}
	conditional, conditionalBody = request(t, nil, http.MethodGet, repoBase+"/rules/branches/main", map[string]string{"If-None-Match": rulesETag})
	if conditional.StatusCode != http.StatusNotModified || len(conditionalBody) != 0 || conditional.Header.Get("ETag") != rulesETag {
		t.Fatalf("ruleset conditional status=%d body=%q ETag=%q", conditional.StatusCode, conditionalBody, conditional.Header.Get("ETag"))
	}

	byID, _, _ := protectionTestFetchProtection(t, byIDBase+"/branches/main/protection")
	if !reflect.DeepEqual(byID.RequiredStatusChecks.Contexts, []string{"unit", "lint", "unbound-negative"}) {
		t.Errorf("by-ID protection = %+v", byID)
	}

	s.SetProtection("acme/repo", "main", RequiredCheck{Context: "only"})
	protection, _, _ = protectionTestFetchProtection(t, repoBase+"/branches/main/protection")
	if !reflect.DeepEqual(protection.RequiredStatusChecks.Contexts, []string{"only"}) || len(protection.RequiredStatusChecks.Checks) != 1 {
		t.Errorf("replaced protection = %+v, want only check", protection)
	}
	rules, _, _ = protectionTestFetchRules(t, repoBase+"/rules/branches/main")
	if got := protectionTestRulesetChecks(rules); !reflect.DeepEqual(got, []RequiredCheck{{Context: "docs", AppID: 7}, {Context: "e2e"}, {Context: "negative"}}) {
		t.Errorf("protection replacement altered ruleset checks = %+v", got)
	}

	s.SetProtection("acme/repo", "release")
	protection, _, body := protectionTestFetchProtection(t, repoBase+"/branches/release/protection")
	if len(protection.RequiredStatusChecks.Contexts) != 0 || len(protection.RequiredStatusChecks.Checks) != 0 {
		t.Errorf("empty protection checks = %+v", protection)
	}
	if !bytes.Contains(body, []byte(`"contexts":[]`)) || !bytes.Contains(body, []byte(`"checks":[]`)) {
		t.Errorf("empty protection body = %s, want empty arrays", body)
	}

	s.SetRuleset("acme/repo", "main", RequiredCheck{Context: "rule-only"})
	rules, _, _ = protectionTestFetchRules(t, repoBase+"/rules/branches/main")
	if got := protectionTestRulesetChecks(rules); !reflect.DeepEqual(got, []RequiredCheck{{Context: "rule-only"}}) {
		t.Errorf("replaced ruleset = %+v", rules)
	}
	s.SetRuleset("acme/repo", "empty")
	rules, _, _ = protectionTestFetchRules(t, repoBase+"/rules/branches/empty")
	if len(rules) != 1 || rules[0].Type != "required_status_checks" || len(rules[0].Parameters.RequiredStatusChecks) != 0 {
		t.Errorf("ruleset set with no checks = %+v, want empty required_status_checks rule", rules)
	}

	slashBranch := "train/main/2026-12-14"
	slashEncoded := "train%2Fmain%2F2026-12-14"
	s.SetProtection("acme/repo", slashBranch, RequiredCheck{Context: "slash-protection"})
	s.SetRuleset("acme/repo", slashBranch, RequiredCheck{Context: "slash-ruleset"})
	protection, _, _ = protectionTestFetchProtection(t, repoBase+"/branches/"+slashEncoded+"/protection")
	if !reflect.DeepEqual(protection.RequiredStatusChecks.Contexts, []string{"slash-protection"}) {
		t.Errorf("slash protection = %+v", protection)
	}
	rules, _, _ = protectionTestFetchRules(t, repoBase+"/rules/branches/"+slashEncoded)
	if got := protectionTestRulesetChecks(rules); !reflect.DeepEqual(got, []RequiredCheck{{Context: "slash-ruleset"}}) {
		t.Errorf("slash ruleset = %+v", rules)
	}

	otherBase := s.URL() + "/repos/acme/other"
	resp, body = request(t, nil, http.MethodGet, otherBase+"/branches/main/protection", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("other project protection status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	rules, _, _ = protectionTestFetchRules(t, otherBase+"/rules/branches/main")
	if len(rules) != 0 {
		t.Errorf("other project ruleset = %+v, want empty", rules)
	}

	reqs := s.Requests()
	foundProtection, foundRules := false, false
	for _, req := range reqs {
		if req.Method != http.MethodGet {
			continue
		}
		switch req.Route {
		case "/repos/Acme/Repo/branches/{branch}/protection":
			foundProtection = true
			if req.Status != http.StatusOK && req.Status != http.StatusNotFound && req.Status != http.StatusNotModified {
				t.Errorf("protection request = %+v, want modelled response", req)
			}
		case "/repos/Acme/Repo/rules/branches/{branch}":
			foundRules = true
			if req.Status != http.StatusOK && req.Status != http.StatusNotModified {
				t.Errorf("rules request = %+v, want modelled response", req)
			}
		}
	}
	if !foundProtection || !foundRules {
		t.Errorf("recorded request routes lack protection=%v rules=%v", foundProtection, foundRules)
	}
}

// TestProtectionRulesetUnionSingleSourceAppBinding checks independent protection
// and ruleset sources combine as a union, single-source branches stay distinct,
// and app-bound checks stay separate from unbound checks.
func TestProtectionRulesetUnionSingleSourceAppBinding(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1})
	s.SetRepo("acme/other", Repo{ID: 2})

	s.SetProtection("acme/repo", "both",
		RequiredCheck{Context: "unit"},
		RequiredCheck{Context: "lint", AppID: 42},
	)
	s.SetRuleset("acme/repo", "both",
		RequiredCheck{Context: "unit"},
		RequiredCheck{Context: "e2e"},
		RequiredCheck{Context: "lint", AppID: 7},
	)
	s.SetProtection("acme/repo", "protected-only", RequiredCheck{Context: "protected-check"})
	s.SetRuleset("acme/repo", "rules-only",
		RequiredCheck{Context: "docs", AppID: 7},
		RequiredCheck{Context: "e2e"},
	)
	s.SetProtection("acme/other", "both", RequiredCheck{Context: "other-protection"})
	s.SetRuleset("acme/other", "both", RequiredCheck{Context: "other-ruleset", AppID: 9})

	base := s.URL() + "/repos/acme/repo"
	protection, _, _ := protectionTestFetchProtection(t, base+"/branches/both/protection")
	rules, _, _ := protectionTestFetchRules(t, base+"/rules/branches/both")
	union := protectionTestUnion(protectionTestProtectionChecks(t, protection), protectionTestRulesetChecks(rules))
	wantUnion := []RequiredCheck{
		{Context: "unit"},
		{Context: "lint", AppID: 42},
		{Context: "e2e"},
		{Context: "lint", AppID: 7},
	}
	if !reflect.DeepEqual(union, wantUnion) {
		t.Errorf("union = %+v, want %+v", union, wantUnion)
	}

	protection, _, _ = protectionTestFetchProtection(t, base+"/branches/protected-only/protection")
	rules, _, body := protectionTestFetchRules(t, base+"/rules/branches/protected-only")
	if got := protectionTestRulesetChecks(rules); len(got) != 0 || string(body) != "[]" {
		t.Errorf("protected-only ruleset = %+v body %s, want empty", rules, body)
	}
	if got := protectionTestProtectionChecks(t, protection); !reflect.DeepEqual(got, []RequiredCheck{{Context: "protected-check"}}) {
		t.Errorf("protected-only protection = %+v", got)
	}

	resp, body := request(t, nil, http.MethodGet, base+"/branches/rules-only/protection", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("rules-only protection status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	rules, _, _ = protectionTestFetchRules(t, base+"/rules/branches/rules-only")
	if got := protectionTestRulesetChecks(rules); !reflect.DeepEqual(got, []RequiredCheck{{Context: "docs", AppID: 7}, {Context: "e2e"}}) {
		t.Errorf("rules-only ruleset = %+v", got)
	}

	resp, body = request(t, nil, http.MethodGet, base+"/branches/neither/protection", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("neither protection status = %d, want 404 (body %s)", resp.StatusCode, body)
	}
	rules, _, body = protectionTestFetchRules(t, base+"/rules/branches/neither")
	if len(rules) != 0 || string(body) != "[]" {
		t.Errorf("neither ruleset = %+v body %s, want empty", rules, body)
	}

	otherBase := s.URL() + "/repos/acme/other"
	otherProtection, _, _ := protectionTestFetchProtection(t, otherBase+"/branches/both/protection")
	otherRules, _, _ := protectionTestFetchRules(t, otherBase+"/rules/branches/both")
	otherUnion := protectionTestUnion(protectionTestProtectionChecks(t, otherProtection), protectionTestRulesetChecks(otherRules))
	wantOther := []RequiredCheck{{Context: "other-protection"}, {Context: "other-ruleset", AppID: 9}}
	if !reflect.DeepEqual(otherUnion, wantOther) {
		t.Errorf("other project union = %+v, want %+v", otherUnion, wantOther)
	}
}

// TestPushRestrictionExportedSetterAnd422Shape checks the exported
// SetPushRestriction ref update 422 ProtectedBranch shape, rule message,
// precedence, clearing, branch and project isolation.
func TestPushRestrictionExportedSetterAnd422Shape(t *testing.T) {
	t.Parallel()

	bridge := newRefTestBridge(map[string]string{"main": "base-sha", "other": "other-sha", "train/main/x": "slash-sha"})
	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	s.SetRepo("acme/other", Repo{ID: 2, WriteEnabled: true, Remote: newRefTestBridge(map[string]string{"main": "other-base"})})
	headers := map[string]string{"Content-Type": "application/json"}
	patchPath := s.URL() + "/repos/acme/repo/git/refs/heads/main"

	s.SetPushRestriction("Acme/Repo", "main", "protected-main")
	resp, body := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("restricted PATCH status = %d, want 422 (body %s)", resp.StatusCode, body)
	}
	errBody := requireRefTestError(t, body, "ProtectedBranch", "protected")
	if errBody.Message != "Cannot update protected ref" {
		t.Errorf("protected message = %q, want Cannot update protected ref", errBody.Message)
	}
	if len(errBody.Errors) != 1 || errBody.Errors[0].Message != `branch is protected by push restriction "protected-main"` {
		t.Errorf("protected errors = %+v", errBody.Errors)
	}
	if updates := bridge.updateSnapshot(); len(updates) != 0 {
		t.Fatalf("restricted PATCH reached remote: %+v", updates)
	}

	// Restriction is checked before body validation and force rejection.
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "invalid json", body: "not-json"},
		{name: "force", body: `{"sha":"next","force":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caseResp, caseBody := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(tc.body), headers)
			if caseResp.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422 (body %s)", caseResp.StatusCode, caseBody)
			}
			requireRefTestError(t, caseBody, "ProtectedBranch", "protected")
		})
	}

	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/other", []byte(`{"sha":"other-next","force":false}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unrestricted branch status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/other/git/refs/heads/main", []byte(`{"sha":"other-next","force":false}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("other project branch status = %d, want 200 (body %s)", resp.StatusCode, body)
	}

	s.SetPushRestriction("acme/repo", "train/main/x", "slash-rule")
	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/train%2Fmain%2Fx", []byte(`{"sha":"slash-next","force":false}`), headers)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("slash restricted PATCH status = %d, want 422 (body %s)", resp.StatusCode, body)
	}
	errBody = requireRefTestError(t, body, "ProtectedBranch", "protected")
	if !strings.Contains(errBody.Errors[0].Message, "slash-rule") {
		t.Errorf("slash protected errors = %+v, want rule name", errBody.Errors)
	}

	s.SetPushRestriction("Acme/Repo", "main", "")
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH after clearing restriction status = %d, want 200 (body %s)", resp.StatusCode, body)
	}
	if head, ok := bridge.head("main"); !ok || head != "next" {
		t.Errorf("main head after clearing restriction = %q,%v, want next", head, ok)
	}

	reqs := s.Requests()
	if len(reqs) != 7 {
		t.Fatalf("recorded %d requests, want 7", len(reqs))
	}
	wantStatuses := []int{
		http.StatusUnprocessableEntity,
		http.StatusUnprocessableEntity,
		http.StatusUnprocessableEntity,
		http.StatusOK,
		http.StatusOK,
		http.StatusUnprocessableEntity,
		http.StatusOK,
	}
	wantRoutes := []string{
		"/repos/Acme/Repo/git/refs/heads/{branch}",
		"/repos/Acme/Repo/git/refs/heads/{branch}",
		"/repos/Acme/Repo/git/refs/heads/{branch}",
		"/repos/Acme/Repo/git/refs/heads/{branch}",
		"/repos/acme/other/git/refs/heads/{branch}",
		"/repos/Acme/Repo/git/refs/heads/{branch}",
		"/repos/Acme/Repo/git/refs/heads/{branch}",
	}
	for i, req := range reqs {
		if req.Status != wantStatuses[i] || !req.Modelled || req.Route != wantRoutes[i] {
			t.Errorf("request %d = %+v, want modelled status %d route %q", i, req, wantStatuses[i], wantRoutes[i])
		}
	}
}

// TestRequiredCheckPushFailure422Messages checks message-only required status
// check 422 responses, their distinction from structured protection 422 and
// ordinary validation 422, clearing, precedence, isolation and fault precedence.
func TestRequiredCheckPushFailure422Messages(t *testing.T) {
	t.Parallel()

	messages := []string{
		`Required status check "unit" is failing.`,
		`Required status check "unit" is expected.`,
		`Required status check "unit" is queued.`,
		`Required status checks must pass`,
		`Required status check "ci/test" is failing.`,
		`  required   STATUS check "unit"   IS   FAILING.  `,
	}
	for i, message := range messages {
		message := message
		t.Run(fmt.Sprintf("message %d", i), func(t *testing.T) {
			bridge := newRefTestBridge(map[string]string{"main": "base-sha"})
			s := New(t, nil)
			s.SetRepo("Acme/Repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
			s.SetRequiredCheckFailure("Acme/Repo", "main", message)

			resp, body := doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/main", []byte(`{"sha":"next","force":false}`), map[string]string{"Content-Type": "application/json"})
			if resp.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422 (body %s)", resp.StatusCode, body)
			}
			if got := protectionTestMessageOnly(t, body); got != message {
				t.Errorf("message = %q, want %q", got, message)
			}
			if updates := bridge.updateSnapshot(); len(updates) != 0 {
				t.Fatalf("required-check rejected PATCH reached remote: %+v", updates)
			}

			s.SetRequiredCheckFailure("Acme/Repo", "main", "")
			resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/main", []byte(`{"sha":"next","force":false}`), map[string]string{"Content-Type": "application/json"})
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("PATCH after clearing required-check failure status = %d, want 200 (body %s)", resp.StatusCode, body)
			}
			if head, ok := bridge.head("main"); !ok || head != "next" {
				t.Errorf("main head after clearing = %q,%v, want next", head, ok)
			}
		})
	}

	t.Run("distinguishable 422 categories and precedence", func(t *testing.T) {
		bridge := newRefTestBridge(map[string]string{
			"main":  "base-sha",
			"other": "other-sha",
		})
		s := New(t, nil)
		s.SetRepo("Acme/Repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
		s.SetRepo("acme/other", Repo{ID: 2, WriteEnabled: true, Remote: newRefTestBridge(map[string]string{"main": "other-base"})})
		headers := map[string]string{"Content-Type": "application/json"}
		patchPath := s.URL() + "/repos/acme/repo/git/refs/heads/main"
		const requiredMessage = `Required status check "unit" is failing.`

		// Structured protection marker (ProtectedBranch/protected).
		s.SetPushRestriction("Acme/Repo", "main", "protected-main")
		resp, structuredBody := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("structured status = %d, want 422 (body %s)", resp.StatusCode, structuredBody)
		}
		protectionTestRequireErrorField(t, structuredBody, "ProtectedBranch", "protected", "protected-main")

		// Both configured: push restriction takes precedence.
		s.SetRequiredCheckFailure("Acme/Repo", "main", requiredMessage)
		resp, body := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("restriction precedence status = %d, want 422 (body %s)", resp.StatusCode, body)
		}
		protectionTestRequireErrorField(t, body, "ProtectedBranch", "protected", "protected-main")

		// Message-only required-check 422 without structured marker.
		s.SetPushRestriction("Acme/Repo", "main", "")
		resp, requiredBody := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("required status = %d, want 422 (body %s)", resp.StatusCode, requiredBody)
		}
		if got := protectionTestMessageOnly(t, requiredBody); got != requiredMessage {
			t.Errorf("required message = %q, want %q", got, requiredMessage)
		}

		// Ordinary validation 422 with Reference/invalid marker.
		s.SetRequiredCheckFailure("Acme/Repo", "main", "")
		resp, validationBody := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{`), headers)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("validation status = %d, want 422 (body %s)", resp.StatusCode, validationBody)
		}
		protectionTestRequireErrorField(t, validationBody, "Reference", "invalid", "Validation Failed")

		// Ordinary force 422 is message-only but not required-check wording.
		resp, forceBody := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":true}`), headers)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("force status = %d, want 422 (body %s)", resp.StatusCode, forceBody)
		}
		if got := protectionTestMessageOnly(t, forceBody); got != "Force updates are not allowed" {
			t.Errorf("force message = %q, want Force updates are not allowed", got)
		}

		// Non-fast-forward 422 stays a distinct message.
		bridge.setField(func(b *refTestBridge) { b.updateErr = testRefUpdateFailure{notFastForward: true} })
		defer bridge.setField(func(b *refTestBridge) { b.updateErr = nil })
		resp, conflictBody := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("conflict status = %d, want 422 (body %s)", resp.StatusCode, conflictBody)
		}
		if got := protectionTestMessageOnly(t, conflictBody); got != "Update is not a fast forward" {
			t.Errorf("conflict message = %q, want Update is not a fast forward", got)
		}
		bridge.setField(func(b *refTestBridge) { b.updateErr = nil })

		if bytes.Equal(structuredBody, requiredBody) || bytes.Equal(validationBody, requiredBody) || bytes.Equal(forceBody, requiredBody) {
			t.Fatal("required-check 422 body is not distinguishable from protected/validation/force 422")
		}

		s.SetRequiredCheckFailure("Acme/Repo", "main", requiredMessage)
		resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/other", []byte(`{"sha":"other-next","force":false}`), headers)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("unaffected branch status = %d, want 200 (body %s)", resp.StatusCode, body)
		}
		resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/other/git/refs/heads/main", []byte(`{"sha":"other-next","force":false}`), headers)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("unaffected project status = %d, want 200 (body %s)", resp.StatusCode, body)
		}

		s.Fail(Fault{Kind: "server-error"})
		resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("faulted required-check PATCH status = %d, want 502 (body %s)", resp.StatusCode, body)
		}
		s.Fail(Fault{})
		resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("PATCH after clearing fault status = %d, want 422 (body %s)", resp.StatusCode, body)
		}
		if got := protectionTestMessageOnly(t, body); got != requiredMessage {
			t.Errorf("message after clearing fault = %q, want %q", got, requiredMessage)
		}
	})
}

// TestProtectionRulesetFaultsOnReadsAndWrites checks auth, rate-limit and
// server-error faults apply to protection and ruleset reads and protected ref writes.
func TestProtectionRulesetFaultsOnReadsAndWrites(t *testing.T) {
	t.Parallel()

	bridge := newRefTestBridge(map[string]string{"main": "base-sha"})
	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	s.SetProtection("acme/repo", "main", RequiredCheck{Context: "unit"})
	s.SetRuleset("acme/repo", "main", RequiredCheck{Context: "lint"})
	s.SetRequiredCheckFailure("acme/repo", "main", `Required status check "unit" is failing.`)
	protectionPath := s.URL() + "/repos/acme/repo/branches/main/protection"
	rulesPath := s.URL() + "/repos/acme/repo/rules/branches/main"
	patchPath := s.URL() + "/repos/acme/repo/git/refs/heads/main"
	headers := map[string]string{"Content-Type": "application/json"}

	s.Fail(Fault{Kind: "auth"})
	resp, body := request(t, nil, http.MethodGet, protectionPath, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("auth fault protection status = %d, want 401 (body %s)", resp.StatusCode, body)
	}
	s.Fail(Fault{})
	resp, body = request(t, nil, http.MethodGet, protectionPath, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"unit"`)) {
		t.Fatalf("protection after auth fault status=%d body=%s, want 200 unit", resp.StatusCode, body)
	}

	s.Fail(Fault{Kind: "rate-limit", RetryAfter: 30 * time.Second})
	resp, body = request(t, nil, http.MethodGet, rulesPath, nil)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "30" {
		t.Fatalf("rate-limit fault rules status=%d retry-after=%q body=%s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	s.Fail(Fault{})
	resp, body = request(t, nil, http.MethodGet, rulesPath, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"lint"`)) {
		t.Fatalf("rules after rate-limit fault status=%d body=%s, want 200 lint", resp.StatusCode, body)
	}

	s.Fail(Fault{Kind: "server-error"})
	resp, body = request(t, nil, http.MethodGet, protectionPath, nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("server-error fault protection status = %d, want 502 (body %s)", resp.StatusCode, body)
	}
	s.Fail(Fault{})

	s.Fail(Fault{Kind: "auth"})
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("auth fault PATCH status = %d, want 401 (body %s)", resp.StatusCode, body)
	}
	s.Fail(Fault{Kind: "rate-limit", RetryAfter: 5 * time.Second})
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "5" {
		t.Fatalf("rate-limit fault PATCH status=%d retry-after=%q body=%s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	s.Fail(Fault{Kind: "server-error"})
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("server-error fault PATCH status = %d, want 502 (body %s)", resp.StatusCode, body)
	}
	if updates := bridge.updateSnapshot(); len(updates) != 0 {
		t.Fatalf("faulted PATCH reached remote: %+v", updates)
	}
	s.Fail(Fault{})
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("PATCH after faults status = %d, want 422 (body %s)", resp.StatusCode, body)
	}
	if got := protectionTestMessageOnly(t, body); !strings.Contains(got, "Required status check") {
		t.Errorf("PATCH after faults message = %q, want required status check", got)
	}

	reqs := s.Requests()
	if len(reqs) != 9 {
		t.Fatalf("recorded %d requests, want 9", len(reqs))
	}
	wantRoutes := []string{
		"/repos/acme/repo/branches/{branch}/protection",
		"/repos/acme/repo/branches/{branch}/protection",
		"/repos/acme/repo/rules/branches/{branch}",
		"/repos/acme/repo/rules/branches/{branch}",
		"/repos/acme/repo/branches/{branch}/protection",
		"/repos/acme/repo/git/refs/heads/{branch}",
		"/repos/acme/repo/git/refs/heads/{branch}",
		"/repos/acme/repo/git/refs/heads/{branch}",
		"/repos/acme/repo/git/refs/heads/{branch}",
	}
	for i, req := range reqs {
		if !req.Modelled || req.Route != wantRoutes[i] {
			t.Errorf("request %d = %+v, want modelled route %q", i, req, wantRoutes[i])
		}
	}
}

// TestProtectionSettersRequireSetRepo checks protection setters fail the test
// and name the project when the project has no repository.
func TestProtectionSettersRequireSetRepo(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		call func(s *Server)
	}{
		{"SetProtection", func(s *Server) {
			s.SetProtection("owner/missing", "main", RequiredCheck{Context: "unit"})
		}},
		{"SetRuleset", func(s *Server) {
			s.SetRuleset("owner/missing", "main", RequiredCheck{Context: "lint"})
		}},
		{"SetPushRestriction", func(s *Server) {
			s.SetPushRestriction("owner/missing", "main", "rule")
		}},
		{"SetRequiredCheckFailure", func(s *Server) {
			s.SetRequiredCheckFailure("owner/missing", "main", `Required status check "unit" is failing.`)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tb := newRecordingTB(t)
			s := New(tb, nil)
			if callAndWait(func() { tc.call(s) }) {
				t.Errorf("%s on a project without SetRepo returned normally, want immediate failure", tc.name)
			}
			if !tb.hasFailed() {
				t.Fatalf("%s on a project without SetRepo did not fail the test", tc.name)
			}
			joined := strings.Join(tb.messagesCopy(), "\n")
			if !strings.Contains(joined, "owner/missing") {
				t.Errorf("%s failure message %q does not name project owner/missing", tc.name, joined)
			}
			tb.runCleanups()
		})
	}
}
