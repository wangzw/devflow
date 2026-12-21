package external

import "github.com/wangzw/devflow/internal/external/github/rest"

// DefaultGitHubAPI is the default GitHub REST API base URL.
const DefaultGitHubAPI = rest.DefaultBaseURL

// ValidateGitHubAPI reports whether raw is an accepted external.github-api
// value. Errors never include the raw user information.
func ValidateGitHubAPI(raw string) error {
	return rest.ValidateBaseURL(raw)
}
