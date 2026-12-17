package external

import (
	"context"
	"net/url"
	"strconv"
	"time"
)

type githubPull struct {
	Number    int            `json:"number"`
	Title     string         `json:"title"`
	Head      githubPullHead `json:"head"`
	Base      githubPullBase `json:"base"`
	CreatedAt time.Time      `json:"created_at"`
}

type githubPullHead struct {
	Label string          `json:"label"`
	Ref   string          `json:"ref"`
	SHA   string          `json:"sha"`
	Repo  *githubPullRepo `json:"repo"`
}

type githubPullBase struct {
	Repo *githubPullRepo `json:"repo"`
}

type githubPullRepo struct {
	ID int64 `json:"id"`
}

func (m *module) registerPulls() {
	m.register(part{
		source: SourceGitHub,
		name:   "pulls",
		read:   m.readPulls,
	})
}

func (m *module) readPulls(ctx context.Context, in roundInput) (apply, error) {
	now := m.clock.Now().UTC()
	query := url.Values{
		"state":     {"open"},
		"sort":      {"created"},
		"direction": {"desc"},
		"per_page":  {strconv.Itoa(listPageSize)},
	}
	raw, err := listAll[githubPull](ctx, m.gh, repositoryAPIPath(in.Project.Name)+"/pulls", query)
	if err != nil {
		return nil, readFailed("PR", err)
	}
	open := make([]PullRequest, 0, len(raw))
	for _, item := range raw {
		open = append(open, pullFromResponse(item))
	}
	return func(w *snapshotWriter) error {
		existing, err := w.PullRequests()
		if err != nil {
			return err
		}
		appeared := make(map[int]time.Time, len(existing))
		for _, pull := range existing {
			appeared[pull.Number] = pull.AppearedAt
		}
		for i := range open {
			if at, ok := appeared[open[i].Number]; ok {
				open[i].AppearedAt = at
			} else {
				open[i].AppearedAt = now
			}
		}
		return w.PutPullRequests(open)
	}, nil
}

func pullFromResponse(raw githubPull) PullRequest {
	return PullRequest{
		Number:   raw.Number,
		Title:    raw.Title,
		Branch:   pullBranch(raw.Head, raw.Base.Repo),
		Commit:   raw.Head.SHA,
		OpenedAt: raw.CreatedAt,
	}
}

func pullBranch(head githubPullHead, base *githubPullRepo) string {
	if head.Repo == nil || base == nil || head.Repo.ID != base.ID {
		return head.Label
	}
	return head.Ref
}
