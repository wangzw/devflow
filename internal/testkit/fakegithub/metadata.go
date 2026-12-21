package fakegithub

import "net/http"

func init() {
	addRoutes(func(s *Server) {
		s.route("/branches/{branch}/protection", readBranchProtection)
		s.route("/rules/branches/{branch}", readBranchRules)
		s.route("/commits/{sha}/check-runs", readCheckRuns)
		s.route("/commits/{sha}/status", readCommitStatus)
	})
}

type messageBody struct {
	Message string `json:"message"`
}

type checkRunsEnvelope struct {
	TotalCount int   `json:"total_count"`
	CheckRuns  []any `json:"check_runs"`
}

type commitStatusEnvelope struct {
	State      string `json:"state"`
	SHA        string `json:"sha"`
	TotalCount int    `json:"total_count"`
	Statuses   []any  `json:"statuses"`
}

func readBranchProtection(*repository, *http.Request) reply {
	return reply{
		Status: http.StatusNotFound,
		Body:   messageBody{Message: "Branch not protected"},
	}
}

func readBranchRules(*repository, *http.Request) reply {
	return reply{List: []any{}}
}

func readCheckRuns(*repository, *http.Request) reply {
	return reply{Body: checkRunsEnvelope{CheckRuns: []any{}}}
}

func readCommitStatus(_ *repository, req *http.Request) reply {
	return reply{Body: commitStatusEnvelope{State: "pending", SHA: req.PathValue("sha"), Statuses: []any{}}}
}
