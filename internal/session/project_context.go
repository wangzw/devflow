package session

import "context"

// ProjectFromContext returns the project noted by the session middleware or
// call context. It returns ("", false) when no project has been noted.
func ProjectFromContext(ctx context.Context) (string, bool) {
	_, project := callFrom(ctx).noted()
	if project == "" {
		return "", false
	}
	return project, true
}
