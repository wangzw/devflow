package external

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/external/github/rest"
)

// newGitHubCore constructs the shared GitHub Core used by the external module.
// Optional configure hooks inject test dependencies such as HTTPClient or
// TokenSource without changing Options.
func newGitHubCore(o Options, configure ...func(*rest.CoreConfig)) (*rest.Core, error) {
	clk := o.Clock
	if clk == nil {
		clk = clock.Real()
	}
	cfg := rest.CoreConfig{
		BaseURL:     o.GitHubAPI,
		Credentials: rest.NewCredentials(o.GH, clk),
		Clock:       clk,
		Now:         clk.Now,
		After:       clk.After,
		Policy:      rest.ExternalReadPolicy(),
	}
	for _, edit := range configure {
		if edit != nil {
			edit(&cfg)
		}
	}
	core, err := rest.NewCore(cfg)
	if err != nil {
		if strings.Contains(err.Error(), "invalid BaseURL") {
			return nil, fmt.Errorf("invalid external.github-api configuration: %w", err)
		}
		return nil, err
	}
	return core, nil
}

// readGitHubPage reads one conditional page from the shared Core with the
// redirect policy external used before the shared client migration.
func readGitHubPage(ctx context.Context, c *rest.Core, path string, query url.Values) (rest.Page, error) {
	return c.ReadPage(ctx, path, query, rest.ReadOptions{Conditional: true, Redirect: rest.RedirectSameOrigin})
}

// githubReadMissing reports whether a read error means the resource does not
// exist. The legacy read client classified HTTP 409 as not found as well.
func githubReadMissing(err error) bool {
	kind, ok := rest.KindOf(err)
	if !ok {
		return false
	}
	return kind == rest.NotFound || kind == rest.Conflict
}
