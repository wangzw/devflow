package fakegithub

import (
	"net/http"
	"slices"
	"strings"
	"time"
)

type pullRepoRef struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

type pullHead struct {
	Label string       `json:"label"`
	Ref   string       `json:"ref"`
	SHA   string       `json:"sha"`
	Repo  *pullRepoRef `json:"repo"`
}

type pullBase struct {
	Repo *pullRepoRef `json:"repo"`
}

type pullResponse struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Head      pullHead  `json:"head"`
	Base      pullBase  `json:"base"`
}

func init() {
	addRoutes(func(s *Server) {
		s.route("/pulls", s.listPulls)
	})
}

func (s *Server) listPulls(r *repository, req *http.Request) reply {
	q := req.URL.Query()
	problems := fakeQueryProblems(q, true, "state", "sort", "direction", "head")

	state, msg := fakeQueryEnum(q, "state", "open", "open", "closed", "all")
	if msg != "" {
		problems = append(problems, msg)
	}
	sortKey, msg := fakeQueryEnum(q, "sort", "created", "created", "updated")
	if msg != "" {
		problems = append(problems, msg)
	}
	defaultDirection := "asc"
	if sortKey == "created" {
		defaultDirection = "desc"
	}
	direction, msg := fakeQueryEnum(q, "direction", defaultDirection, "asc", "desc")
	if msg != "" {
		problems = append(problems, msg)
	}
	if len(problems) > 0 {
		return s.invalidQueryReply(req, problems...)
	}

	baseOwner, _ := splitProject(r.name)
	headFilter := q.Get("head")
	var filterOwner, filterBranch string
	if headFilter != "" {
		filterOwner, filterBranch = splitPullHead(headFilter, baseOwner)
	}

	pulls := make([]PullRequest, 0, len(r.pulls))
	for _, pull := range r.pulls {
		if !issueStateMatches(state, pull.State) {
			continue
		}
		if headFilter != "" {
			headOwner, headBranch := splitPullHead(pull.Head, baseOwner)
			if !strings.EqualFold(headOwner, filterOwner) || headBranch != filterBranch {
				continue
			}
		}
		pulls = append(pulls, pull)
	}

	asc := direction == "asc"
	slices.SortStableFunc(pulls, func(a, b PullRequest) int {
		var cmp int
		if sortKey == "updated" {
			cmp = cmpTimeSeconds(a.UpdatedAt, b.UpdatedAt)
		} else {
			cmp = cmpTimeSeconds(a.CreatedAt, b.CreatedAt)
		}
		if cmp == 0 {
			cmp = cmpInt(a.Number, b.Number)
		}
		if !asc {
			cmp = -cmp
		}
		return cmp
	})

	items := make([]any, 0, len(pulls))
	for _, pull := range pulls {
		items = append(items, s.pullResponseFrom(r, pull))
	}
	return reply{List: items}
}

func (s *Server) pullResponseFrom(r *repository, pull PullRequest) pullResponse {
	baseOwner, baseName := splitProject(r.name)
	baseRepo := &pullRepoRef{ID: r.id, FullName: r.name}

	headOwner := baseOwner
	headRef := pull.Head
	if owner, branch, ok := strings.Cut(pull.Head, ":"); ok {
		headOwner = owner
		headRef = branch
	}

	var headRepo *pullRepoRef
	if headOwner == baseOwner {
		headRepo = baseRepo
	} else if target := s.repositoryByNameLocked(headOwner + "/" + baseName); target != nil {
		headRepo = &pullRepoRef{ID: target.id, FullName: target.name}
	}

	return pullResponse{
		Number:    pull.Number,
		Title:     pull.Title,
		State:     pull.State,
		CreatedAt: pull.CreatedAt,
		UpdatedAt: pull.UpdatedAt,
		Head: pullHead{
			Label: headOwner + ":" + headRef,
			Ref:   headRef,
			SHA:   pull.HeadSHA,
			Repo:  headRepo,
		},
		Base: pullBase{Repo: baseRepo},
	}
}
