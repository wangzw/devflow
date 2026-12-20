package train

func init() {
	runtimeSeams.registerCheckActions = registerCheckActions
	runtimeSeams.stages = checkLifecycleStages{}
}

func registerCheckActions(s *Service, arb failureArbiterRuntime, act actionRuntime) {
	if s == nil || act == nil {
		return
	}
	act.Register(actionKindCreateCheckRequest, createCheckRequestHandler(s, arb))
	registerRerunFailedJobsHandler(s, act)
}
