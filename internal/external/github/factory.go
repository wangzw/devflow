package github

import (
	"context"
	"errors"
	"strings"
	"time"
)

type factory struct {
	*Core

	owner string
	repo  string
}

type clientView struct {
	factory *factory
	target  string
	tick    *tickCounter
}

// New builds a Factory that shares one Core (HTTP client, read cache,
// admission state, budget, and credentials) across all views. It returns an
// error when Owner, Repo, credentials, or BaseURL are invalid.
func New(cfg Config) (Factory, error) {
	owner := strings.TrimSpace(cfg.Owner)
	if owner == "" {
		return nil, errors.New("github: Owner is required")
	}
	repo := strings.TrimSpace(cfg.Repo)
	if repo == "" {
		return nil, errors.New("github: Repo is required")
	}
	policy := resolvePolicy(cfg)
	core, err := newCore(CoreConfig{
		BaseURL:              cfg.BaseURL,
		Credentials:          cfg.Credentials,
		TokenSource:          cfg.TokenSource,
		Token:                cfg.Token,
		GH:                   cfg.GH,
		Clock:                cfg.Clock,
		HTTPClient:           cfg.HTTPClient,
		APIVersion:           cfg.APIVersion,
		UserAgent:            cfg.UserAgent,
		Now:                  cfg.Now,
		After:                cfg.After,
		RequestTimeout:       cfg.RequestTimeout,
		BackoffMax:           cfg.BackoffMax,
		ETagCapacity:         cfg.ETagCapacity,
		ETagMaxBytes:         cfg.ETagMaxBytes,
		Policy:               policy,
		Recorder:             cfg.Recorder,
		maxResponseBodyBytes: cfg.maxResponseBodyBytes,
	}, policy)
	if err != nil {
		return nil, err
	}
	return &factory{Core: core, owner: owner, repo: repo}, nil
}

// View returns a Client bound to target with a fresh per-tick budget counter
// when the selected policy enables ticks.
func (f *factory) View(target string) Client {
	var tick *tickCounter
	if f.policy.tickEnabled {
		tick = newTickCounter(f.admission.perTick)
	}
	return &clientView{
		factory: f,
		target:  target,
		tick:    tick,
	}
}

// Pause reports whether the selected policy currently pauses requests and
// until when; see Core.Pause.
func (v *clientView) Pause() (time.Time, bool) {
	return v.factory.Pause()
}

// Low reports whether remaining quota is below the policy threshold and until
// when the quota resets; see Core.Low.
func (v *clientView) Low() (time.Time, bool) {
	return v.factory.Low()
}

// Token returns the current GitHub token; see Core.Token.
func (v *clientView) Token(ctx context.Context) (string, error) {
	return v.factory.Token(ctx)
}

// Authenticate verifies that credentials are available; see Core.Authenticate.
func (v *clientView) Authenticate(ctx context.Context) error {
	return v.factory.Authenticate(ctx)
}

var (
	_ Factory = (*factory)(nil)
	_ Client  = (*clientView)(nil)
)
