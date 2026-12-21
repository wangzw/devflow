package fakegithub

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

func init() {
	addRoutes(func(s *Server) {
		s.routeWithCanonical(http.MethodGet, "/compare/{range}", "/compare/{base}...{head}", s.compareCommits)
		s.writeRoute(http.MethodPatch, "/git/refs/heads/{branch...}", s.patchRef)
		s.writeRoute(http.MethodDelete, "/git/refs/heads/{branch...}", s.deleteRef)
	})
}

type refsAPIErrorItem struct {
	Resource string `json:"resource,omitempty"`
	Code     string `json:"code,omitempty"`
	Field    string `json:"field,omitempty"`
	Message  string `json:"message,omitempty"`
}

type refsErrorBody struct {
	Message string             `json:"message"`
	Errors  []refsAPIErrorItem `json:"errors,omitempty"`
}

func refsValidationErrorReply(message string, items ...refsAPIErrorItem) reply {
	return reply{
		Status: http.StatusUnprocessableEntity,
		Body:   refsErrorBody{Message: message, Errors: items},
	}
}

func refsProtectedBranchReply(rule string) reply {
	message := "branch is protected by push restriction"
	if rule != "" {
		message = fmt.Sprintf("branch is protected by push restriction %q", rule)
	}
	return refsValidationErrorReply("Cannot update protected ref", refsAPIErrorItem{
		Resource: "ProtectedBranch",
		Code:     "protected",
		Message:  message,
	})
}

// setPushRestriction stores the push restriction checked by ref updates for
// branch; an empty rule clears it. SetPushRestriction exposes this storage.
func (s *Server) setPushRestriction(project, branch, rule string) {
	s.repoMu.Lock()
	defer s.repoMu.Unlock()

	repo := s.repoForSet(project, "SetPushRestriction")
	if repo == nil {
		return
	}
	if repo.pushRestrictions == nil {
		repo.pushRestrictions = map[string]string{}
	}
	if rule == "" {
		delete(repo.pushRestrictions, branch)
		return
	}
	repo.pushRestrictions[branch] = rule
}

func (r *repository) pushRestrictionFor(branch string) string {
	if r.pushRestrictions == nil {
		return ""
	}
	return r.pushRestrictions[branch]
}

func (r *repository) pushRequiredCheckFailureFor(branch string) string {
	if r.pushRequiredCheckFailures == nil {
		return ""
	}
	return r.pushRequiredCheckFailures[branch]
}

type updateRefPayload struct {
	SHA   string `json:"sha"`
	Force bool   `json:"force"`
}

func (s *Server) patchRef(r *repository, req *http.Request) reply {
	branch := req.PathValue("branch")
	if rule := r.pushRestrictionFor(branch); rule != "" {
		return refsProtectedBranchReply(rule)
	}
	if message := r.pushRequiredCheckFailureFor(branch); message != "" {
		return requiredCheckFailureReply(message)
	}
	var payload updateRefPayload
	if err := decodeJSONRequest(req, &payload); err != nil {
		return refsValidationErrorReply("Validation Failed", refsAPIErrorItem{
			Resource: "Reference",
			Code:     "invalid",
			Message:  "request body must be valid JSON",
		})
	}
	if payload.Force {
		return fakeErrorReply(http.StatusUnprocessableEntity, "Force updates are not allowed")
	}
	sha := strings.TrimSpace(payload.SHA)
	if sha == "" {
		return refsValidationErrorReply("Validation Failed", refsAPIErrorItem{
			Resource: "Reference",
			Code:     "invalid",
			Field:    "sha",
			Message:  "sha is required",
		})
	}
	if r.remote == nil {
		return fakeErrorReply(http.StatusInternalServerError, "remote repository is not configured")
	}
	if err := r.remote.UpdateRemoteRef(branch, sha); err != nil {
		var failure RefUpdateFailure
		if errors.As(err, &failure) {
			switch {
			case failure.IsNotFastForward():
				return fakeErrorReply(http.StatusUnprocessableEntity, "Update is not a fast forward")
			case failure.IsRefNotFound():
				return fakeErrorReply(http.StatusUnprocessableEntity, failure.Error())
			}
		}
		s.recordFailure("fakegithub: PATCH ref refs/heads/%s: %v", branch, err)
		return fakeErrorReply(http.StatusInternalServerError, err.Error())
	}
	resolved, ok := r.remote.RemoteHead(branch)
	if !ok {
		resolveErr := fmt.Errorf("remote ref refs/heads/%s not found after update", branch)
		s.recordFailure("fakegithub: PATCH ref refs/heads/%s: %v", branch, resolveErr)
		return fakeErrorReply(http.StatusInternalServerError, "remote repository error: "+resolveErr.Error())
	}
	return reply{Body: branchRefResponse{
		Ref: "refs/heads/" + branch,
		Object: branchRefObject{
			SHA:  resolved,
			Type: "commit",
		},
	}}
}

func (s *Server) deleteRef(r *repository, req *http.Request) reply {
	branch := req.PathValue("branch")
	if r.remote == nil {
		return fakeErrorReply(http.StatusInternalServerError, "remote repository is not configured")
	}
	if err := r.remote.DeleteRemoteRef(branch); err != nil {
		var failure RefUpdateFailure
		if errors.As(err, &failure) && failure.IsRefNotFound() {
			return fakeErrorReply(http.StatusNotFound, "Not Found: refs/heads/"+branch)
		}
		s.recordFailure("fakegithub: DELETE ref refs/heads/%s: %v", branch, err)
		return fakeErrorReply(http.StatusInternalServerError, err.Error())
	}
	return reply{Status: http.StatusNoContent}
}

func (s *Server) compareCommits(r *repository, req *http.Request) reply {
	base, head, ok := strings.Cut(req.PathValue("range"), "...")
	if !ok || base == "" || head == "" {
		return fakeErrorReply(http.StatusNotFound, "Not Found")
	}
	if r.remote == nil {
		return fakeErrorReply(http.StatusNotFound, "Not Found")
	}
	comparer, ok := r.remote.(RemoteComparer)
	if !ok {
		return fakeErrorReply(http.StatusNotFound, "Not Found")
	}
	relation, found, err := comparer.CompareRemoteCommits(base, head)
	if err != nil {
		s.recordFailure("fakegithub: compare %s...%s: %v", base, head, err)
		return fakeErrorReply(http.StatusInternalServerError, fmt.Sprintf("remote repository error: %v", err))
	}
	if !found {
		return fakeErrorReply(http.StatusNotFound, fmt.Sprintf("Not Found: commit %s or %s", base, head))
	}
	aheadBy, behindBy, totalCommits := compareRelationCounts(relation)
	return reply{Body: map[string]any{
		"status":        relation,
		"ahead_by":      aheadBy,
		"behind_by":     behindBy,
		"total_commits": totalCommits,
		"base_commit":   map[string]string{"sha": base},
		"head_commit":   map[string]string{"sha": head},
		"commits":       []any{},
		"files":         []any{},
	}}
}

// compareRelationCounts maps the bridge relation to representative GitHub
// compare counts, which the bridge interface reports only as a relation.
func compareRelationCounts(relation string) (aheadBy, behindBy, totalCommits int) {
	switch relation {
	case "ahead":
		return 1, 0, 1
	case "behind":
		return 0, 1, 0
	case "diverged":
		return 1, 1, 1
	default:
		return 0, 0, 0
	}
}

func decodeJSONRequest(req *http.Request, out any) error {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
