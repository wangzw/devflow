package train

// newActionArbiterSeam adapts the concrete arbiter constructor to the frozen
// runtimeSeams.newArbiter hook, using the Service's effective configuration.
func newActionArbiterSeam(s *Service) failureArbiterRuntime {
	if s == nil {
		return nil
	}
	return newArbiter(s.cfg.SelfHostedLabels, s.cfg.MaxConcurrentJobs)
}

// newActionExecutorSeam adapts the concrete action executor constructor to the
// frozen runtimeSeams.newActionExecutor hook.
func newActionExecutorSeam(s *Service) actionRuntime {
	if s == nil {
		return nil
	}
	return newActionExecutor(s)
}

// registerActionArbiterSeams installs only the action and arbiter hooks,
// leaving other runtime seams untouched. Repeated calls are idempotent.
func registerActionArbiterSeams() {
	runtimeSeams.newArbiter = newActionArbiterSeam
	runtimeSeams.newActionExecutor = newActionExecutorSeam
}

func init() {
	registerActionArbiterSeams()
}
