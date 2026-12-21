package fakegithub

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestMetadataReads checks branch protection, branch rules, check runs and
// commit statuses read routes answer as unconfigured repositories.
func TestMetadataReads(t *testing.T) {
	t.Parallel()

	s := New(t, nil)
	s.SetRepo("acme/repo", Repo{ID: 7})

	for _, base := range []string{s.URL() + "/repos/acme/repo", s.URL() + "/repositories/7"} {
		resp, body := request(t, nil, http.MethodGet, base+"/branches/main/protection", nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s/protection: status = %d, want 404 (body %s)", base, resp.StatusCode, body)
		} else {
			var got messageBody
			if err := json.Unmarshal(body, &got); err != nil || got.Message == "" {
				t.Errorf("%s/protection: body %s, want a GitHub-style message", base, body)
			}
		}

		resp, body = request(t, nil, http.MethodGet, base+"/rules/branches/main", nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s/rules: status = %d, want 200 (body %s)", base, resp.StatusCode, body)
		} else if string(body) != "[]" {
			t.Errorf("%s/rules: body = %s, want []", base, body)
		}

		resp, body = request(t, nil, http.MethodGet, base+"/commits/abc/check-runs", nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s/check-runs: status = %d, want 200 (body %s)", base, resp.StatusCode, body)
		} else {
			var got struct {
				TotalCount int   `json:"total_count"`
				CheckRuns  []any `json:"check_runs"`
			}
			if err := json.Unmarshal(body, &got); err != nil || got.TotalCount != 0 || len(got.CheckRuns) != 0 {
				t.Errorf("%s/check-runs: body = %s, want empty check_runs", base, body)
			}
		}

		resp, body = request(t, nil, http.MethodGet, base+"/commits/abc/status", nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s/status: status = %d, want 200 (body %s)", base, resp.StatusCode, body)
		} else {
			var got struct {
				Statuses []any `json:"statuses"`
			}
			if err := json.Unmarshal(body, &got); err != nil || len(got.Statuses) != 0 {
				t.Errorf("%s/status: body = %s, want empty statuses", base, body)
			}
		}
	}
}
