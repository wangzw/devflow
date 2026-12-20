package train

func init() {
	registerManagerStatusSeams()
}

// registerManagerStatusSeams installs only this unit's status source hook,
// leaving hooks owned by other split units untouched.
func registerManagerStatusSeams() {
	runtimeSeams.newStatusSource = newDefaultStatusSource
}

// newDefaultStatusSource adapts the default status source to the frozen
// runtimeSeams.newStatusSource hook and tolerates a nil Service.
func newDefaultStatusSource(s *Service) statusSource {
	if s == nil {
		return defaultStatusSource{}
	}
	return &serviceStatusSource{svc: s}
}
