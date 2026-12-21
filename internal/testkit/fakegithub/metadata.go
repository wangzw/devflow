package fakegithub

import (
	"net/http"
	"net/url"
	"strings"
)

func init() {
	addRoutes(func(s *Server) {
		s.route("/branches/{branch}/protection", readBranchProtection)
		s.route("/rules/branches/{branch}", readBranchRules)
	})
}

type messageBody struct {
	Message string `json:"message"`
}

// rewriteBranchMetaPath sets URL.RawPath for branch protection and ruleset
// paths whose branch contains slashes so ServeMux matches the single-segment
// {branch} wildcard while URL.Path stays decoded.
func rewriteBranchMetaPath(req *http.Request) {
	if req.URL.RawPath != "" {
		return
	}
	segments := strings.Split(strings.TrimPrefix(req.URL.Path, "/"), "/")
	var prefixLen int
	tail := ""
	switch {
	case len(segments) >= 6 && segments[0] == "repos" && segments[3] == "branches" && segments[len(segments)-1] == "protection":
		prefixLen = 4
		tail = "protection"
	case len(segments) >= 5 && segments[0] == "repositories" && segments[2] == "branches" && segments[len(segments)-1] == "protection":
		prefixLen = 3
		tail = "protection"
	case len(segments) >= 6 && segments[0] == "repos" && segments[3] == "rules" && segments[4] == "branches":
		prefixLen = 5
	case len(segments) >= 5 && segments[0] == "repositories" && segments[2] == "rules" && segments[3] == "branches":
		prefixLen = 4
	default:
		return
	}
	branchEnd := len(segments)
	if tail != "" {
		branchEnd--
	}
	branchParts := segments[prefixLen:branchEnd]
	if len(branchParts) <= 1 {
		return
	}
	raw := "/" + strings.Join(segments[:prefixLen], "/") + "/" + url.PathEscape(strings.Join(branchParts, "/"))
	if tail != "" {
		raw += "/" + tail
	}
	req.URL.RawPath = raw
}
