package fakegithub

import "net/http"

func init() {
	addRoutes(func(s *Server) {
		s.route("/branches/{branch}/protection", readBranchProtection)
		s.route("/rules/branches/{branch}", readBranchRules)
	})
}

type messageBody struct {
	Message string `json:"message"`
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
