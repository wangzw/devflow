package github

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

// CoreConfig configures a shared GitHub client Core. Empty fields select the
// defaults described on Config; Policy's zero value is TrainPolicy.
type CoreConfig struct {
	// BaseURL is the GitHub REST root; empty uses DefaultBaseURL.
	BaseURL string
	// Credentials obtains and caches the GitHub token through gh and supports
	// refresh. It takes precedence over TokenSource and Token.
	Credentials *Credentials
	// TokenSource supplies a fresh token for each request; it takes precedence
	// over Token.
	TokenSource TokenSource
	// Token is the fixed bearer token used when Credentials and TokenSource are nil.
	Token string
	// GH is the gh executable for shared configuration; empty uses gh from PATH.
	GH string
	// Clock times credential acquisition and the ExternalRead total request limit.
	Clock clock.Clock
	// HTTPClient is the HTTP client to use; nil builds the shared default client.
	HTTPClient *http.Client
	// APIVersion is sent as X-GitHub-Api-Version; empty uses 2022-11-28.
	APIVersion string
	// UserAgent is sent as User-Agent; empty uses devflow.
	UserAgent string
	// Now returns the current time; nil uses time.Now.
	Now func() time.Time
	// After waits for a duration; nil uses time.After.
	After func(time.Duration) <-chan time.Time
	// RequestTimeout bounds one request attempt under TrainPolicy; under
	// ExternalReadPolicy reads use a fixed 20s total limit on Clock.
	RequestTimeout time.Duration
	// BackoffMax caps exponential backoff under TrainPolicy.
	BackoffMax time.Duration
	// ETagCapacity limits cached read entries; zero or negative uses 512.
	ETagCapacity int
	// ETagMaxBytes limits total cached body bytes; zero or negative uses 64 MiB.
	ETagMaxBytes int64
	// Policy selects admission and request behavior; zero value is TrainPolicy.
	Policy Policy
	// Recorder receives request duration histograms; nil skips recording.
	Recorder Recorder

	maxResponseBodyBytes int64
}

// Core is the shared, concurrency-safe GitHub client core used by the typed
// Client views and directly by callers that only read pages. It owns the HTTP
// client, credentials, admission state, read cache, and metrics recorder.
type Core struct {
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

type resolvedCoreConfig struct {
	baseURL              string
	baseURLParsed        *url.URL
	tokenSource          TokenSource
	gh                   string
	clock                clock.Clock
	apiVersion           string
	userAgent            string
	httpClient           *http.Client
	now                  func() time.Time
	after                func(time.Duration) <-chan time.Time
	requestTimeout       time.Duration
	etagCapacity         int
	etagMaxBytes         int64
	policy               Policy
	recorder             Recorder
	maxResponseBodyBytes int64
}

// NewCore validates cfg and builds a Core without performing any I/O.
func NewCore(cfg CoreConfig) (*Core, error) {
	policy := resolveCorePolicy(cfg)
	return newCore(cfg, policy)
}

func resolveCorePolicy(cfg CoreConfig) Policy {
	policy := cfg.Policy
	if policy.kind == policyUnset {
		policy = TrainPolicy()
	}
	if policy.kind != policyTrain {
		return policy
	}
	if cfg.RequestTimeout > 0 {
		policy.requestTimeout = cfg.RequestTimeout
	}
	if cfg.BackoffMax > 0 {
		policy.backoffMax = cfg.BackoffMax
	}
	return policy
}

func newCore(cfg CoreConfig, policy Policy) (*Core, error) {
	resolved, err := resolveCoreConfig(cfg, policy)
	if err != nil {
		return nil, err
	}
	c := &Core{
		baseURL:              resolved.baseURL,
		baseURLParsed:        resolved.baseURLParsed,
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
		cache:                newETagCache(resolved.etagCapacity, resolved.etagMaxBytes, resolved.now),
		admission:            newAdmissionPolicy(resolved.policy, resolved.now, resolved.after),
		recorder:             resolved.recorder,
		maxResponseBodyBytes: resolved.maxResponseBodyBytes,
	}
	c.noRedirectClient = clientWithoutRedirects(resolved.httpClient)

	c.addCredentialResetHook(c.admission.resetCredentialState)
	if creds, ok := resolved.tokenSource.(*Credentials); ok {
		creds.addChangeHook(c.resetCredentialState)
		c.credentialsHooked = true
	}
	return c, nil
}

func resolveCoreConfig(cfg CoreConfig, policy Policy) (resolvedCoreConfig, error) {
	baseURL, err := ParseBaseURL(cfg.BaseURL)
	if err != nil {
		return resolvedCoreConfig{}, fmt.Errorf("github: invalid BaseURL: %w", err)
	}
	baseURLParsed, err := url.Parse(baseURL)
	if err != nil {
		return resolvedCoreConfig{}, fmt.Errorf("github: invalid BaseURL: %w", err)
	}
	var tokenSource TokenSource
	switch {
	case cfg.Credentials != nil:
		tokenSource = cfg.Credentials
	case cfg.TokenSource != nil:
		tokenSource = cfg.TokenSource
	default:
		token := strings.TrimSpace(cfg.Token)
		if token == "" {
			return resolvedCoreConfig{}, errors.New("github: Token or TokenSource is required")
		}
		tokenSource = fixedTokenSource{token: token}
	}
	credentialClock := cfg.Clock
	if credentialClock == nil {
		credentialClock = clock.Real()
	}
	apiVersion := strings.TrimSpace(cfg.APIVersion)
	if apiVersion == "" {
		apiVersion = DefaultAPIVersion
	}
	userAgent := strings.TrimSpace(cfg.UserAgent)
	if userAgent == "" {
		userAgent = DefaultUserAgent
	}
	requestTimeout := policy.requestTimeout
	if requestTimeout <= 0 {
		requestTimeout = DefaultRequestTimeout
	}
	etagCapacity := cfg.ETagCapacity
	if etagCapacity <= 0 {
		etagCapacity = DefaultETagCapacity
	}
	etagMaxBytes := cfg.ETagMaxBytes
	if etagMaxBytes <= 0 {
		etagMaxBytes = DefaultETagMaxBytes
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	after := cfg.After
	if after == nil {
		after = time.After
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = defaultHTTPClient()
	}
	maxResponseBodyBytes := cfg.maxResponseBodyBytes
	if maxResponseBodyBytes <= 0 {
		maxResponseBodyBytes = MaxResponseBodyBytes
	}
	return resolvedCoreConfig{
		baseURL:              baseURL,
		baseURLParsed:        baseURLParsed,
		tokenSource:          tokenSource,
		gh:                   strings.TrimSpace(cfg.GH),
		clock:                credentialClock,
		apiVersion:           apiVersion,
		userAgent:            userAgent,
		httpClient:           httpClient,
		now:                  now,
		after:                after,
		requestTimeout:       requestTimeout,
		etagCapacity:         etagCapacity,
		etagMaxBytes:         etagMaxBytes,
		policy:               policy,
		recorder:             cfg.Recorder,
		maxResponseBodyBytes: maxResponseBodyBytes,
	}, nil
}

// addCredentialResetHook registers fn to clear admission state tied to a
// previous credential whenever the active credential changes.
func (c *Core) addCredentialResetHook(fn func()) {
	if fn == nil {
		return
	}
	c.credentialResetMu.Lock()
	c.credentialResetHooks = append(c.credentialResetHooks, fn)
	c.credentialResetMu.Unlock()
}

// resetCredentialState clears pause, low-quota, auth-rejection/probe and
// backoff state for the previous credential. The cache stays in place: its
// keys include the token digest, so a new credential cannot hit old entries.
func (c *Core) resetCredentialState() {
	c.credentialResetMu.Lock()
	hooks := append([]func(){}, c.credentialResetHooks...)
	c.credentialResetMu.Unlock()
	for _, hook := range hooks {
		hook()
	}
}

// Pause reports whether the selected policy currently pauses requests and
// until when.
func (c *Core) Pause() (time.Time, bool) {
	return c.admission.pause()
}

// Low reports whether remaining quota is below the policy threshold and until
// when the quota resets. It does not change request scheduling.
func (c *Core) Low() (time.Time, bool) {
	if !c.policy.lowQuotaEnabled {
		return time.Time{}, false
	}
	return c.admission.externalLow()
}

// Token returns the current GitHub token from the configured credential
// source. Caller-ended contexts preserve context.Cause; real credential
// failures and empty tokens are reported as *Error{Kind: Auth}.
func (c *Core) Token(ctx context.Context) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	token, err := c.tokens.Token(ctx)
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
func (c *Core) Authenticate(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return callerEndedError(ctx)
	}
	if refresher, ok := c.tokens.(TokenRefresher); ok {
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
		if changed && !c.credentialsHooked {
			c.resetCredentialState()
		}
		return nil
	}
	_, err := c.Token(ctx)
	return err
}

// CloseIdleConnections closes idle connections held by the shared HTTP client.
func (c *Core) CloseIdleConnections() {
	if c == nil || c.httpClient == nil {
		return
	}
	c.httpClient.CloseIdleConnections()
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
