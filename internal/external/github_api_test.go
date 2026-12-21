package external

import (
	"strings"
	"testing"
)

// TestDefaultGitHubAPI checks the default external.github-api value.
func TestDefaultGitHubAPI(t *testing.T) {
	if DefaultGitHubAPI != "https://api.github.com" {
		t.Fatalf("DefaultGitHubAPI = %q, want https://api.github.com", DefaultGitHubAPI)
	}
}

// TestValidateGitHubAPI checks the delegated base URL acceptance and rejection
// rules.
func TestValidateGitHubAPI(t *testing.T) {
	for _, raw := range []string{
		"https://api.github.com",
		"https://api.github.com/api/v3/",
		"http://127.0.0.1:9000/api/v3/",
		"http://[::1]:9000",
		"https://localhost:9000",
	} {
		t.Run("accept "+raw, func(t *testing.T) {
			if err := ValidateGitHubAPI(raw); err != nil {
				t.Fatalf("ValidateGitHubAPI(%q) error = %v, want nil", raw, err)
			}
		})
	}

	rejected := []struct {
		name   string
		raw    string
		wants  []string
		forbid []string
	}{
		{"enterprise test host", "https://ghe.example.test/api/v3", []string{"api.github.com", "loopback address", "127.0.0.0/8", "::1", "localhost"}, nil},
		{"port zero", "https://127.0.0.1:0/api", []string{"1 to 65535"}, nil},
		{"plain http on api.github.com", "http://api.github.com", []string{"https://api.github.com", "loopback address"}, nil},
		{"userinfo", "https://user:hunter2-secret@api.github.com", []string{"user information"}, []string{"hunter2-secret", "user:"}},
	}
	for _, tc := range rejected {
		t.Run("reject "+tc.name, func(t *testing.T) {
			err := ValidateGitHubAPI(tc.raw)
			if err == nil {
				t.Fatalf("ValidateGitHubAPI(%q) error = nil, want error", tc.raw)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("ValidateGitHubAPI(%q) error %q does not contain %q", tc.raw, err, want)
				}
			}
			for _, forbid := range tc.forbid {
				if strings.Contains(err.Error(), forbid) {
					t.Errorf("ValidateGitHubAPI(%q) error %q contains %q", tc.raw, err, forbid)
				}
			}
		})
	}
}
