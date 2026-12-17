package fakegithub

import (
	"net/http"
	"strings"
)

func init() {
	addRoutes(func(s *Server) {
		s.route("", readRepo)
	})
}

type repoResponse struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	FullName      string     `json:"full_name"`
	Owner         ownerField `json:"owner"`
	Private       bool       `json:"private"`
	DefaultBranch string     `json:"default_branch"`
	HTMLURL       string     `json:"html_url"`
	CloneURL      string     `json:"clone_url"`
	SSHURL        string     `json:"ssh_url"`
}

type ownerField struct {
	Login string `json:"login"`
}

func readRepo(r *repository, req *http.Request) reply {
	owner, name := splitProject(r.name)
	return reply{Body: repoResponse{
		ID:            r.id,
		Name:          name,
		FullName:      r.name,
		Owner:         ownerField{Login: owner},
		Private:       r.private,
		DefaultBranch: r.defaultBranch,
		HTMLURL:       "https://github.com/" + r.name,
		CloneURL:      "https://github.com/" + r.name + ".git",
		SSHURL:        "git@github.com:" + r.name + ".git",
	}}
}

func splitProject(project string) (owner, name string) {
	owner, name, ok := strings.Cut(project, "/")
	if !ok {
		return "", project
	}
	return owner, name
}
