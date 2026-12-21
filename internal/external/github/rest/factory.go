package rest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/wangzw/devflow/internal/clock"
)

type factory struct {
	owner                string
	repo                 string
	baseURL              string
	baseURLParsed        *url.URL
	apiVersion           string
	userAgent            string
	httpClient           *http.Client
	noRedirectClient     *http.Client
	tokens               TokenSource
	gh                   string
	clock                clock.Clock
	now                  func() time.Time
	after                func(time.Duration) <-chan time.Time
	requestTimeout       time.Duration
	policy               Policy
	cache                *etagCache
	admission            *admission
	recorder             Recorder
	maxResponseBodyBytes int64

	credentialResetMu    sync.Mutex
	credentialResetHooks []func()
	credentialsHooked    bool
}

type clientView struct {
	factory *factory
	target  string
	tick    *tickCounter
}

// New builds a Factory that shares one HTTP client, ETag cache, rate-limit gate
// and global budget across all views. It returns an error when Owner, Repo,
// credentials, or BaseURL are invalid.
func New(cfg Config) (Factory, error) {
	resolved, err := resolveConfig(cfg)
	if err != nil {
		return nil, err
	}
	baseURLParsed, err := url.Parse(resolved.baseURL)
	if err != nil {
		return nil, err
	}
	f := &factory{
		owner:                resolved.owner,
		repo:                 resolved.repo,
		baseURL:              resolved.baseURL,
		baseURLParsed:        baseURLParsed,
		apiVersion:           resolved.apiVersion,
		userAgent:            resolved.userAgent,
		httpClient:           resolved.httpClient,
		tokens:               resolved.tokenSource,
		gh:                   resolved.gh,
		clock:                resolved.clock,
		now:                  resolved.now,
		after:                resolved.after,
		requestTimeout:       resolved.requestTimeout,
		policy:               resolved.policy,
		cache:                newETagCache(resolved.etagCapacity, resolved.now),
		admission:            newAdmissionPolicy(resolved.policy, resolved.now, resolved.after),
		recorder:             resolved.recorder,
		maxResponseBodyBytes: resolved.maxResponseBodyBytes,
	}
	f.noRedirectClient = clientWithoutRedirects(resolved.httpClient)

	f.addCredentialResetHook(f.admission.resetCredentialState)
	if creds, ok := resolved.tokenSource.(*Credentials); ok {
		creds.addChangeHook(f.resetCredentialState)
		f.credentialsHooked = true
	}
	return f, nil
}

// addCredentialResetHook registers fn to clear admission state tied to a
// previous credential whenever the active credential changes. Later admission
// state components register here alongside the current admission reset.
func (f *factory) addCredentialResetHook(fn func()) {
	if fn == nil {
		return
	}
	f.credentialResetMu.Lock()
	f.credentialResetHooks = append(f.credentialResetHooks, fn)
	f.credentialResetMu.Unlock()
}

// resetCredentialState clears pause, low-quota, auth-rejection/probe and
// backoff state for the previous credential. The ETag cache stays in place:
// its keys include the token digest, so a new credential cannot hit old entries.
func (f *factory) resetCredentialState() {
	f.credentialResetMu.Lock()
	hooks := append([]func(){}, f.credentialResetHooks...)
	f.credentialResetMu.Unlock()
	for _, hook := range hooks {
		hook()
	}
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
// until when.
func (f *factory) Pause() (time.Time, bool) {
	return f.admission.pause()
}

// Low reports whether remaining quota is below the policy threshold and until
// when the quota resets. It does not change request scheduling.
func (f *factory) Low() (time.Time, bool) {
	if !f.policy.lowQuotaEnabled {
		return time.Time{}, false
	}
	return f.admission.externalLow()
}

// Token returns the current GitHub token from the configured credential
// source. Caller-ended contexts preserve context.Cause; real credential
// failures and empty tokens are reported as *Error{Kind: Auth}.
func (f *factory) Token(ctx context.Context) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	token, err := f.tokens.Token(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return "", callerEndedError(ctx)
		}
		return "", credentialError(ctx, err)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		if ctx.Err() != nil {
			return "", callerEndedError(ctx)
		}
		return "", &Error{Kind: Auth, Message: "GitHub token unavailable"}
	}
	return token, nil
}

// Authenticate verifies that credentials are available. A TokenRefresher is
// refreshed; other sources are verified through Token.
func (f *factory) Authenticate(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return callerEndedError(ctx)
	}
	if refresher, ok := f.tokens.(TokenRefresher); ok {
		changed, err := refresher.Refresh(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return callerEndedError(ctx)
			}
			return credentialError(ctx, err)
		}
		if ctx.Err() != nil {
			return callerEndedError(ctx)
		}
		if changed && !f.credentialsHooked {
			f.resetCredentialState()
		}
		return nil
	}
	_, err := f.Token(ctx)
	return err
}

const callerEndedCredentialPrefix = "caller ended before GitHub login credentials were obtained"

func credentialError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return callerEndedError(ctx)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		strings.HasPrefix(err.Error(), callerEndedCredentialPrefix) {
		if strings.HasPrefix(err.Error(), callerEndedCredentialPrefix) {
			return err
		}
		return fmt.Errorf("%s: %w", callerEndedCredentialPrefix, err)
	}
	var apiErr *Error
	if errors.As(err, &apiErr) && apiErr != nil && apiErr.Kind == Auth {
		return apiErr
	}
	return &Error{Kind: Auth, Message: "GitHub token unavailable"}
}

// Pause reports whether the selected policy currently pauses requests and
// until when; see factory.Pause.
func (v *clientView) Pause() (time.Time, bool) {
	return v.factory.Pause()
}

// Low reports whether remaining quota is below the policy threshold and until
// when the quota resets; see factory.Low.
func (v *clientView) Low() (time.Time, bool) {
	return v.factory.Low()
}

// Token returns the current GitHub token; see factory.Token.
func (v *clientView) Token(ctx context.Context) (string, error) {
	return v.factory.Token(ctx)
}

// Authenticate verifies that credentials are available; see factory.Authenticate.
func (v *clientView) Authenticate(ctx context.Context) error {
	return v.factory.Authenticate(ctx)
}

var (
	_ Factory = (*factory)(nil)
	_ Client  = (*clientView)(nil)
)
