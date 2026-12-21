package fakegithub

func init() {
	addRoutes(func(s *Server) {
		s.route("/branches/{branch}/protection", readBranchProtection)
		s.route("/rules/branches/{branch}", readBranchRules)
	})
}

type messageBody struct {
	Message string `json:"message"`
}
