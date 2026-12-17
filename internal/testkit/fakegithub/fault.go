package fakegithub

import "net/http"

func (s *Server) injectFault(w http.ResponseWriter, req *http.Request) bool {
	return false
}
