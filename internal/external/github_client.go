package external

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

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
	if _, err := rest.ParseBaseURL(cfg.BaseURL); err != nil {
		return nil, fmt.Errorf("invalid external.github-api configuration: %w; only https://api.github.com or local loopback addresses (127.0.0.0/8, ::1, localhost) are accepted", err)
	}
	core, err := rest.NewCore(cfg)
	if err != nil {
		return nil, err
	}
	return core, nil
}

// pageReader is the shared Core read operation used by external read paths
// and list helpers.
type pageReader interface {
	ReadPage(ctx context.Context, path string, query url.Values, opts rest.ReadOptions) (rest.Page, error)
}

// readGitHubPage reads one conditional page from the shared Core with the
// redirect policy external used before the shared client migration.
func readGitHubPage(ctx context.Context, c pageReader, path string, query url.Values) (rest.Page, error) {
	return c.ReadPage(ctx, path, query, rest.ReadOptions{Conditional: true, Redirect: rest.RedirectSameOrigin})
}

// githubReadMissing reports whether a read error means the resource does not
// exist. The legacy read client classified HTTP 409 as not found as well.
func githubReadMissing(err error) bool {
	var apiErr *rest.Error
	if !errors.As(err, &apiErr) || apiErr == nil {
		return false
	}
	return apiErr.Kind == rest.NotFound || apiErr.Status == http.StatusConflict
}
