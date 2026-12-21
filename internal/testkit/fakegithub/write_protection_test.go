package fakegithub

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type protectionWire struct {
	RequiredStatusChecks struct {
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string          `json:"context"`
			AppID   json.RawMessage `json:"app_id"`
		} `json:"checks"`
	} `json:"required_status_checks"`
}

type rulesetWire []struct {
	Type       string `json:"type"`
	Parameters struct {
		RequiredStatusChecks []struct {
			Context       string `json:"context"`
			IntegrationID int64  `json:"integration_id"`
		} `json:"required_status_checks"`
	} `json:"parameters"`
}

func protectionChecks(t *testing.T, p protectionWire) []RequiredCheck {
	t.Helper()
	out := make([]RequiredCheck, len(p.RequiredStatusChecks.Checks))
	for i, check := range p.RequiredStatusChecks.Checks {
		var appID int64
		if string(check.AppID) != "null" {
			if err := json.Unmarshal(check.AppID, &appID); err != nil {
				t.Fatalf("decode app_id %s: %v", check.AppID, err)
			}
		}
		out[i] = RequiredCheck{Context: check.Context, AppID: appID}
	}
	return out
}

func rulesetChecks(rules rulesetWire) []RequiredCheck {
	var out []RequiredCheck
	for _, rule := range rules {
		if rule.Type != "required_status_checks" {
			continue
		}
		for _, check := range rule.Parameters.RequiredStatusChecks {
			out = append(out, RequiredCheck{Context: check.Context, AppID: check.IntegrationID})
		}
	}
	return out
}

func TestProtectionAndRulesetReads(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 7})
	s.SetRepo("acme/other", Repo{ID: 8})
	base := s.URL() + "/repos/acme/repo"
	for _, target := range []string{base, s.URL() + "/repositories/7"} {
		resp, body := request(t, nil, http.MethodGet, target+"/branches/main/protection", nil)
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "Branch not protected") {
			t.Errorf("%s unset protection status=%d body=%s", target, resp.StatusCode, body)
		}
		resp, body = request(t, nil, http.MethodGet, target+"/rules/branches/main", nil)
		if resp.StatusCode != http.StatusOK || string(body) != "[]" || resp.Header.Get("ETag") == "" {
			t.Errorf("%s unset rules status=%d body=%s etag=%q", target, resp.StatusCode, body, resp.Header.Get("ETag"))
		}
	}
	input := []RequiredCheck{{Context: "unit"}, {Context: "lint", AppID: 42}, {Context: "unbound-negative", AppID: -5}}
	s.SetProtection("ACME/REPO", "main", input...)
	input[0].Context = "mutated"
	s.SetRuleset("Acme/Repo", "main", RequiredCheck{Context: "docs", AppID: 7}, RequiredCheck{Context: "e2e"}, RequiredCheck{Context: "negative", AppID: -3})
	s.SetProtection("acme/other", "main", RequiredCheck{Context: "other"})

	protectionURL := base + "/branches/main/protection"
	resp, body := request(t, nil, http.MethodGet, protectionURL, nil)
	p := mustDecode[protectionWire](t, body)
	if resp.StatusCode != http.StatusOK || !reflect.DeepEqual(p.RequiredStatusChecks.Contexts, []string{"unit", "lint", "unbound-negative"}) ||
		!reflect.DeepEqual(protectionChecks(t, p), []RequiredCheck{{Context: "unit"}, {Context: "lint", AppID: 42}, {Context: "unbound-negative"}}) ||
		string(p.RequiredStatusChecks.Checks[0].AppID) != "null" || string(p.RequiredStatusChecks.Checks[1].AppID) != "42" {
		t.Errorf("protection status=%d body=%s", resp.StatusCode, body)
	}
	if etag := resp.Header.Get("ETag"); etag == "" {
		t.Error("protection has no ETag")
	} else if r304, b304 := request(t, nil, http.MethodGet, protectionURL, map[string]string{"If-None-Match": etag}); r304.StatusCode != http.StatusNotModified || len(b304) != 0 {
		t.Errorf("conditional protection status=%d body=%q", r304.StatusCode, b304)
	}
	rulesURL := base + "/rules/branches/main"
	resp, body = request(t, nil, http.MethodGet, rulesURL, nil)
	rules := mustDecode[rulesetWire](t, body)
	if resp.StatusCode != http.StatusOK || !reflect.DeepEqual(rulesetChecks(rules), []RequiredCheck{{Context: "docs", AppID: 7}, {Context: "e2e"}, {Context: "negative"}}) {
		t.Errorf("rules status=%d body=%s", resp.StatusCode, body)
	}
	s.SetProtection("acme/repo", "main", RequiredCheck{Context: "only"})
	_, body = request(t, nil, http.MethodGet, protectionURL, nil)
	if got := mustDecode[protectionWire](t, body); !reflect.DeepEqual(got.RequiredStatusChecks.Contexts, []string{"only"}) {
		t.Errorf("replacement protection = %s", body)
	}
	s.SetProtection("acme/repo", "main")
	_, body = request(t, nil, http.MethodGet, protectionURL, nil)
	if got := mustDecode[protectionWire](t, body); len(got.RequiredStatusChecks.Contexts) != 0 || len(got.RequiredStatusChecks.Checks) != 0 {
		t.Errorf("empty protection = %s", body)
	}
	s.SetRuleset("acme/repo", "main")
	_, body = request(t, nil, http.MethodGet, rulesURL, nil)
	if got := rulesetChecks(mustDecode[rulesetWire](t, body)); len(got) != 0 {
		t.Errorf("empty ruleset = %s", body)
	}

	slash := "train/main/x"
	slashEncoded := "train%2Fmain%2Fx"
	s.SetProtection("acme/repo", slash, RequiredCheck{Context: "slash-protection"})
	s.SetRuleset("acme/repo", slash, RequiredCheck{Context: "slash-ruleset", AppID: 3})
	for _, target := range []string{base, s.URL() + "/repositories/7"} {
		for _, branch := range []string{slash, slashEncoded} {
			_, body = request(t, nil, http.MethodGet, target+"/branches/"+branch+"/protection", nil)
			if got := mustDecode[protectionWire](t, body); !reflect.DeepEqual(protectionChecks(t, got), []RequiredCheck{{Context: "slash-protection"}}) {
				t.Errorf("%s slash protection (%s) = %s", target, branch, body)
			}
			_, body = request(t, nil, http.MethodGet, target+"/rules/branches/"+branch, nil)
			if got := rulesetChecks(mustDecode[rulesetWire](t, body)); !reflect.DeepEqual(got, []RequiredCheck{{Context: "slash-ruleset", AppID: 3}}) {
				t.Errorf("%s slash ruleset (%s) = %s", target, branch, body)
			}
		}
	}
	_, body = request(t, nil, http.MethodGet, s.URL()+"/repos/acme/other/branches/main/protection", nil)
	if got := mustDecode[protectionWire](t, body); !reflect.DeepEqual(got.RequiredStatusChecks.Contexts, []string{"other"}) {
		t.Errorf("other protection = %s", body)
	}
}

func TestPushRestrictionAndRequiredCheck422(t *testing.T) {
	t.Parallel()

	baseSHA := "1111111111111111111111111111111111111111"
	nextSHA := "2222222222222222222222222222222222222222"
	bridge := newTestBridge(map[string]string{"main": baseSHA, "slash": baseSHA})
	s := New(t, nil)
	s.SetRepo("Acme/Repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	s.SetRepo("acme/other", Repo{ID: 2, WriteEnabled: true, Remote: newTestBridge(map[string]string{"main": baseSHA})})
	headers := map[string]string{"Content-Type": "application/json"}
	patchPath := s.URL() + "/repos/acme/repo/git/refs/heads/main"
	patchBody := []byte(`{"sha":"` + nextSHA + `","force":false}`)

	s.SetPushRestriction("Acme/Repo", "main", "protected-main")
	resp, body := doBodyRequest(t, nil, http.MethodPatch, patchPath, patchBody, headers)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `"ProtectedBranch"`) || !strings.Contains(string(body), `"protected"`) || !strings.Contains(string(body), "protected-main") {
		t.Fatalf("push restriction status=%d body=%s", resp.StatusCode, body)
	}
	if len(bridge.updateSnapshot()) != 0 {
		t.Errorf("restricted PATCH reached remote")
	}
	// Push restriction is checked before body validation and required checks.
	s.SetProtection("Acme/Repo", "main", RequiredCheck{Context: "unit"})
	for _, b := range []string{"not-json", `{"sha":"next","force":true}`, string(patchBody)} {
		resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(b), headers)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `"ProtectedBranch"`) {
			t.Errorf("restriction precedence body=%s status=%d body=%s", b, resp.StatusCode, body)
		}
	}
	s.SetPushRestriction("Acme/Repo", "main", "")
	s.SetProtection("Acme/Repo", "main")

	// Protection without required checks, and branches or projects without
	// protection, accept ref updates even when the new commit has failing or
	// queued checks.
	s.SetRuleset("Acme/Repo", "main")
	for _, status := range []CheckRun{
		{ID: 1, Name: "unit", AppID: 5, Status: "completed", Conclusion: "failure"},
		{ID: 1, Name: "unit", AppID: 5, Status: "in_progress"},
	} {
		s.SetChecks("Acme/Repo", nextSHA, status)
		resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, patchBody, headers)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"refs/heads/main"`) || !strings.Contains(string(body), nextSHA) {
			t.Errorf("optional protection check status=%s status=%d body=%s", status.Status, resp.StatusCode, body)
		}
		slashPath := s.URL() + "/repos/acme/repo/git/refs/heads/slash"
		resp, body = doBodyRequest(t, nil, http.MethodPatch, slashPath, patchBody, headers)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"refs/heads/slash"`) || !strings.Contains(string(body), nextSHA) {
			t.Errorf("unprotected branch check status=%s status=%d body=%s", status.Status, resp.StatusCode, body)
		}
	}
	s.SetChecks("acme/other", nextSHA, CheckRun{ID: 1, Name: "unit", AppID: 5, Status: "completed", Conclusion: "failure"})
	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/other/git/refs/heads/main", patchBody, headers)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"refs/heads/main"`) || !strings.Contains(string(body), nextSHA) {
		t.Errorf("unprotected project check status=%d body=%s", resp.StatusCode, body)
	}

	// Required status checks come from protection and rulesets and are
	// evaluated against scripted check runs and commit statuses for the new SHA.
	s.SetProtection("Acme/Repo", "main", RequiredCheck{Context: "unit", AppID: 5})
	s.SetRuleset("Acme/Repo", "main")
	s.SetChecks("Acme/Repo", nextSHA, CheckRun{ID: 1, Name: "unit", AppID: 5, Status: "completed", Conclusion: "failure"})
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, patchBody, headers)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `Required status check \"unit\" is failing.`) {
		t.Fatalf("failing required check status=%d body=%s", resp.StatusCode, body)
	}
	s.SetChecks("Acme/Repo", nextSHA, CheckRun{ID: 1, Name: "unit", AppID: 5, Status: "in_progress"})
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, patchBody, headers)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `Required status check \"unit\" is queued.`) {
		t.Errorf("queued required check status=%d body=%s", resp.StatusCode, body)
	}
	s.SetChecks("Acme/Repo", nextSHA)
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, patchBody, headers)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `Required status check \"unit\" is expected.`) {
		t.Errorf("expected required check status=%d body=%s", resp.StatusCode, body)
	}
	s.SetChecks("Acme/Repo", nextSHA, CheckRun{ID: 1, Name: "unit", AppID: 7, Status: "completed", Conclusion: "success"})
	resp, _ = doBodyRequest(t, nil, http.MethodPatch, patchPath, patchBody, headers)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("wrong app binding status=%d, want 422", resp.StatusCode)
	}
	s.SetRuleset("Acme/Repo", "main", RequiredCheck{Context: "lint"})
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, patchBody, headers)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "Required status checks must pass") {
		t.Errorf("multiple unmet checks status=%d body=%s", resp.StatusCode, body)
	}
	s.SetRuleset("Acme/Repo", "main")
	s.SetProtection("Acme/Repo", "main", RequiredCheck{Context: "unit"})
	s.SetCommitStatuses("Acme/Repo", nextSHA, Status{Context: "unit", State: "success"})
	s.SetChecks("Acme/Repo", nextSHA)
	resp, body = doBodyRequest(t, nil, http.MethodPatch, patchPath, patchBody, headers)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"refs/heads/main"`) || !strings.Contains(string(body), nextSHA) {
		t.Fatalf("passing required check status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/repo/git/refs/heads/slash", []byte(`{"sha":"`+nextSHA+`","force":false}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("unprotected slash branch status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = doBodyRequest(t, nil, http.MethodPatch, s.URL()+"/repos/acme/other/git/refs/heads/main", []byte(`{"sha":"`+nextSHA+`","force":false}`), headers)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("other project unprotected PATCH status=%d body=%s", resp.StatusCode, body)
	}
}

func TestProtectionFaultsAndSettersRequireRepo(t *testing.T) {
	t.Parallel()

	bridge := newTestBridge(map[string]string{"main": "base"})
	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 1, WriteEnabled: true, Remote: bridge})
	s.SetProtection("acme/repo", "main", RequiredCheck{Context: "unit"})
	s.SetRuleset("acme/repo", "main", RequiredCheck{Context: "lint"})
	protectionPath := s.URL() + "/repos/acme/repo/branches/main/protection"
	rulesPath := s.URL() + "/repos/acme/repo/rules/branches/main"
	patchPath := s.URL() + "/repos/acme/repo/git/refs/heads/main"
	headers := map[string]string{"Content-Type": "application/json"}
	for _, fault := range []Fault{{Kind: "auth"}, {Kind: "rate-limit", RetryAfter: 5 * time.Second}, {Kind: "server-error"}} {
		s.Fail(fault)
		resp, _ := request(t, nil, http.MethodGet, protectionPath, nil)
		if resp.StatusCode != map[string]int{"auth": 401, "rate-limit": 429, "server-error": 502}[fault.Kind] {
			t.Errorf("%s protection read status=%d", fault.Kind, resp.StatusCode)
		}
		resp, _ = request(t, nil, http.MethodGet, rulesPath, nil)
		if resp.StatusCode != map[string]int{"auth": 401, "rate-limit": 429, "server-error": 502}[fault.Kind] {
			t.Errorf("%s rules read status=%d", fault.Kind, resp.StatusCode)
		}
		resp, _ = doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
		if resp.StatusCode != map[string]int{"auth": 401, "rate-limit": 429, "server-error": 502}[fault.Kind] {
			t.Errorf("%s PATCH status=%d", fault.Kind, resp.StatusCode)
		}
		s.Fail(Fault{})
	}
	if len(bridge.updateSnapshot()) != 0 {
		t.Errorf("faulted PATCH reached remote")
	}
	resp, _ := doBodyRequest(t, nil, http.MethodPatch, patchPath, []byte(`{"sha":"next","force":false}`), headers)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("PATCH after clearing fault status=%d, want 422 required check", resp.StatusCode)
	}

	cases := []struct {
		name string
		run  func(s *Server)
	}{
		{"SetProtection", func(s *Server) { s.SetProtection("owner/missing", "main", RequiredCheck{Context: "unit"}) }},
		{"SetRuleset", func(s *Server) { s.SetRuleset("owner/missing", "main", RequiredCheck{Context: "lint"}) }},
		{"SetPushRestriction", func(s *Server) { s.SetPushRestriction("owner/missing", "main", "rule") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tb := newRecordingTB(t)
			ms := New(tb, nil)
			if callAndWait(func() { tc.run(ms) }) {
				t.Errorf("%s on missing project returned normally", tc.name)
			}
			if !tb.hasFailed() || !strings.Contains(strings.Join(tb.messagesCopy(), "\n"), "owner/missing") {
				t.Errorf("%s missing project failure = %v", tc.name, tb.messagesCopy())
			}
			tb.runCleanups()
		})
	}
}
