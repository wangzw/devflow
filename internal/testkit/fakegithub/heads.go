package fakegithub

import "net/http"

func init() {
	addRoutes(func(s *Server) {
		s.route("/git/ref/heads/{ref...}", readBranchHead)
	})
}

type branchRefResponse struct {
	Ref    string          `json:"ref"`
	Object branchRefObject `json:"object"`
}

type branchRefObject struct {
	SHA  string `json:"sha"`
	Type string `json:"type"`
}

func readBranchHead(r *repository, req *http.Request) reply {
	branch := req.PathValue("ref")
	if r.remote != nil {
		sha, ok := r.remote.RemoteHead(branch)
		if !ok {
			return fakeErrorReply(http.StatusNotFound, "Not Found: refs/heads/"+branch)
		}
		return reply{Body: branchRefResponse{
			Ref: "refs/heads/" + branch,
			Object: branchRefObject{
				SHA:  sha,
				Type: "commit",
			},
		}}
	}
	var heads map[string]string
	if r.heads != nil {
		heads = r.heads()
	}
	sha, ok := heads[branch]
	if !ok {
		return reply{
			Status: http.StatusNotFound,
			Body: struct {
				Message string `json:"message"`
			}{Message: "Not Found"},
		}
	}
	return reply{Body: branchRefResponse{
		Ref: "refs/heads/" + branch,
		Object: branchRefObject{
			SHA:  sha,
			Type: "commit",
		},
	}}
}
