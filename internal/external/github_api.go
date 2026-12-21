package external

import "github.com/wangzw/devflow/internal/external/github"

// DefaultGitHubAPI is the default GitHub REST API base URL.
const DefaultGitHubAPI = github.DefaultBaseURL

// ValidateGitHubAPI reports whether raw is an accepted external.github-api
// value. Errors never include the raw user information.
func ValidateGitHubAPI(raw string) error {
	return github.ValidateBaseURL(raw)
}
