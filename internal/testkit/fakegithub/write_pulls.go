package fakegithub

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

func init() {
	addRoutes(func(s *Server) {
		s.writeRoute(http.MethodPost, "/pulls", s.createPull)
		s.writeRoute(http.MethodPatch, "/pulls/{number}", s.patchPull)
	})
}

type writePullHeadJSON struct {
	Label string `json:"label"`
	Ref   string `json:"ref"`
	SHA   string `json:"sha"`
}

type writePullBaseJSON struct {
	Ref string `json:"ref"`
}

type writePullJSON struct {
	Number  int               `json:"number"`
	State   string            `json:"state"`
	Title   string            `json:"title"`
	Body    string            `json:"body"`
	URL     string            `json:"url"`
	HTMLURL string            `json:"html_url"`
	Head    writePullHeadJSON `json:"head"`
	Base    writePullBaseJSON `json:"base"`
}

type createPullPayload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Head  string `json:"head"`
	Base  string `json:"base"`
}

type patchPullPayload struct {
	State string `json:"state"`
}

func (s *Server) createPull(r *repository, req *http.Request) reply {
	var payload createPullPayload
	if err := decodeJSONRequest(req, &payload); err != nil {
		return refsValidationErrorReply("Validation Failed", refsAPIErrorItem{
			Resource: "PullRequest",
			Code:     "invalid",
			Message:  "request body must be valid JSON",
		})
	}
	headInput := strings.TrimSpace(payload.Head)
	base := strings.TrimSpace(payload.Base)
	if headInput == "" || base == "" {
		return refsValidationErrorReply("Validation Failed", refsAPIErrorItem{
			Resource: "PullRequest",
			Code:     "invalid",
			Message:  "head and base are required",
		})
	}
	owner := repoOwner(r.name)
	headBranch := headInput
	if inputOwner, branch, ok := strings.Cut(headInput, ":"); ok {
		if !strings.EqualFold(inputOwner, owner) {
			return refsValidationErrorReply("Validation Failed", refsAPIErrorItem{
				Resource: "PullRequest",
				Code:     "invalid",
				Field:    "head",
				Message:  "head repository does not match",
			})
		}
		headBranch = branch
	}
	if r.remote == nil {
		return refsValidationErrorReply("Validation Failed", refsAPIErrorItem{
			Resource: "PullRequest",
			Code:     "invalid",
			Field:    "head",
			Message:  "head branch does not exist",
		})
	}
	headSHA, ok := r.remote.RemoteHead(headBranch)
	if !ok {
		return refsValidationErrorReply("Validation Failed", refsAPIErrorItem{
			Resource: "PullRequest",
			Code:     "invalid",
			Field:    "head",
			Message:  fmt.Sprintf("head branch %s does not exist", headBranch),
		})
	}
	if _, ok := r.remote.RemoteHead(base); !ok {
		return refsValidationErrorReply("Validation Failed", refsAPIErrorItem{
			Resource: "PullRequest",
			Code:     "invalid",
			Field:    "base",
			Message:  fmt.Sprintf("base branch %s does not exist", base),
		})
	}
	for _, existing := range r.pulls {
		existingOwner, existingBranch := splitPullHead(existing.Head, owner)
		existingBase := existing.Base
		if existingBase == "" {
			existingBase = r.defaultBranch
		}
		if existing.State == "open" && strings.EqualFold(existingOwner, owner) &&
			existingBranch == headBranch && existingBase == base {
			return refsValidationErrorReply("Validation Failed", refsAPIErrorItem{
				Resource: "PullRequest",
				Code:     "already_exists",
				Field:    "head",
				Message:  fmt.Sprintf("A pull request already exists for %s:%s.", owner, headBranch),
			})
		}
	}

	number := nextIssueOrPullNumber(r)
	now := normalizeTime(s.now())
	pull := PullRequest{
		Number:    number,
		Title:     payload.Title,
		Body:      payload.Body,
		Head:      headBranch,
		HeadSHA:   headSHA,
		Base:      base,
		State:     "open",
		CreatedAt: now,
		UpdatedAt: now,
	}
	r.pulls[number] = pull
	return reply{Status: http.StatusCreated, Body: s.writePullResponseFrom(r, pull)}
}

func (s *Server) patchPull(r *repository, req *http.Request) reply {
	number, err := strconv.Atoi(req.PathValue("number"))
	if err != nil || number <= 0 {
		return fakeErrorReply(http.StatusNotFound, "Not Found")
	}
	var payload patchPullPayload
	if err := decodeJSONRequest(req, &payload); err != nil {
		return refsValidationErrorReply("Validation Failed", refsAPIErrorItem{
			Resource: "PullRequest",
			Code:     "invalid",
			Message:  "request body must be valid JSON",
		})
	}
	if payload.State != "" && payload.State != "open" && payload.State != "closed" {
		return refsValidationErrorReply("Validation Failed", refsAPIErrorItem{
			Resource: "PullRequest",
			Code:     "invalid",
			Field:    "state",
			Message:  "state must be open or closed",
		})
	}
	pull, ok := r.pulls[number]
	if !ok {
		return fakeErrorReply(http.StatusNotFound, "Not Found")
	}
	if payload.State != "" {
		pull.State = payload.State
		pull.UpdatedAt = normalizeTime(s.now())
		r.pulls[number] = pull
	}
	return reply{Body: s.writePullResponseFrom(r, pull)}
}

func (s *Server) writePullResponseFrom(r *repository, pull PullRequest) writePullJSON {
	owner := repoOwner(r.name)
	headOwner, headRef := splitPullHead(pull.Head, owner)
	headSHA := pull.HeadSHA
	if r.remote != nil {
		if sha, ok := r.remote.RemoteHead(headRef); ok {
			headSHA = sha
		}
	}
	baseRef := pull.Base
	if baseRef == "" {
		baseRef = r.defaultBranch
	}
	number := strconv.Itoa(pull.Number)
	return writePullJSON{
		Number:  pull.Number,
		State:   pull.State,
		Title:   pull.Title,
		Body:    pull.Body,
		URL:     s.url + "/repos/" + r.name + "/pulls/" + number,
		HTMLURL: s.url + "/" + r.name + "/pull/" + number,
		Head: writePullHeadJSON{
			Ref:   headRef,
			SHA:   headSHA,
			Label: headOwner + ":" + headRef,
		},
		Base: writePullBaseJSON{Ref: baseRef},
	}
}

func repoOwner(project string) string {
	owner, _ := splitProject(project)
	return owner
}

func splitPullHead(head, defaultOwner string) (owner, branch string) {
	if owner, branch, ok := strings.Cut(head, ":"); ok {
		return owner, branch
	}
	return defaultOwner, head
}

func nextIssueOrPullNumber(r *repository) int {
	number := 1
	for n := range r.issues {
		if n >= number {
			number = n + 1
		}
	}
	for n := range r.pulls {
		if n >= number {
			number = n + 1
		}
	}
	return number
}
