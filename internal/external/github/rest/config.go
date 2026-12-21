package rest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	// DefaultBaseURL is the GitHub REST API root used when Config.BaseURL is empty.
	DefaultBaseURL = "https://api.github.com"
	// DefaultAPIVersion is sent as X-GitHub-Api-Version when Config.APIVersion is empty.
	DefaultAPIVersion = "2022-11-28"
	// DefaultUserAgent is sent as User-Agent when Config.UserAgent is empty.
	DefaultUserAgent = "devflow"
	// DefaultRequestTimeout bounds one GitHub request when Config.RequestTimeout is not positive.
	DefaultRequestTimeout = 20 * time.Second
	// MaxResponseBodyBytes is the largest GitHub response body accepted.
	MaxResponseBodyBytes = int64(64 << 20)
	// MaxRedirects is the maximum number of redirects a request may follow.
	MaxRedirects = 10

	defaultETagCapacity = 512
)

// Config configures a GitHub client Factory.
type Config struct {
	// Owner is the repository owner; required.
	Owner string
	// Repo is the repository name; required.
	Repo string
	// BaseURL is the GitHub REST root; empty uses DefaultBaseURL. Only
	// https://api.github.com with an optional path prefix and http or https
	// loopback addresses are accepted.
	BaseURL string
	// Token is the bearer token used when TokenSource is nil.
	Token string
	// TokenSource supplies a fresh token for each request; nil uses Token.
	TokenSource TokenSource
	// APIVersion is sent as X-GitHub-Api-Version; empty uses 2022-11-28.
	APIVersion string
	// UserAgent is sent as User-Agent; empty uses devflow.
	UserAgent string
	// HTTPClient is the HTTP client to use; nil builds one with the design
	// connection pool, HTTP/2 health checks, no overall timeout and no
	// automatic redirects.
	HTTPClient *http.Client
	// Now returns the current time; nil uses time.Now.
	Now func() time.Time
	// After waits for a duration; nil uses time.After.
	After func(time.Duration) <-chan time.Time
	// RequestTimeout bounds a single HTTP request; zero or negative uses 20s.
	RequestTimeout time.Duration
	// BackoffMax caps exponential backoff; zero or negative uses 20s.
	BackoffMax time.Duration
	// Budget configures the shared request budget; zero value uses the design defaults.
	Budget Budget
	// ETagCapacity limits cached ETag entries; zero or negative uses 512.
	ETagCapacity int
	// Recorder receives request duration histograms; nil skips recording.
	Recorder Recorder

	// maxResponseBodyBytes overrides MaxResponseBodyBytes for in-package tests;
	// zero or negative uses the 64 MiB production limit.
	maxResponseBodyBytes int64
}

type fixedTokenSource struct {
	token string
}

func (s fixedTokenSource) Token(context.Context) (string, error) {
	return s.token, nil
}

type resolvedConfig struct {
	owner                string
	repo                 string
	baseURL              string
	tokenSource          TokenSource
	apiVersion           string
	userAgent            string
	httpClient           *http.Client
	now                  func() time.Time
	after                func(time.Duration) <-chan time.Time
	requestTimeout       time.Duration
	backoffMax           time.Duration
	budget               Budget
	etagCapacity         int
	recorder             Recorder
	maxResponseBodyBytes int64
}

func resolveConfig(cfg Config) (resolvedConfig, error) {
	owner := strings.TrimSpace(cfg.Owner)
	if owner == "" {
		return resolvedConfig{}, errors.New("github: Owner is required")
	}
	repo := strings.TrimSpace(cfg.Repo)
	if repo == "" {
		return resolvedConfig{}, errors.New("github: Repo is required")
	}
	baseURL, err := ParseBaseURL(cfg.BaseURL)
	if err != nil {
		return resolvedConfig{}, fmt.Errorf("github: invalid BaseURL: %w", err)
	}
	tokenSource := cfg.TokenSource
	if tokenSource == nil {
		token := strings.TrimSpace(cfg.Token)
		if token == "" {
			return resolvedConfig{}, errors.New("github: Token or TokenSource is required")
		}
		tokenSource = fixedTokenSource{token: token}
	}
	apiVersion := strings.TrimSpace(cfg.APIVersion)
	if apiVersion == "" {
		apiVersion = DefaultAPIVersion
	}
	userAgent := strings.TrimSpace(cfg.UserAgent)
	if userAgent == "" {
		userAgent = DefaultUserAgent
	}
	requestTimeout := cfg.RequestTimeout
	if requestTimeout <= 0 {
		requestTimeout = DefaultRequestTimeout
	}
	backoffMax := cfg.BackoffMax
	if backoffMax <= 0 {
		backoffMax = cfg.Budget.backoffMax
	}
	if backoffMax <= 0 {
		backoffMax = defaultBackoffMax
	}
	etagCapacity := cfg.ETagCapacity
	if etagCapacity <= 0 {
		etagCapacity = defaultETagCapacity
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
	budget := cfg.Budget
	budget.backoffMax = backoffMax
	maxResponseBodyBytes := cfg.maxResponseBodyBytes
	if maxResponseBodyBytes <= 0 {
		maxResponseBodyBytes = MaxResponseBodyBytes
	}
	return resolvedConfig{
		owner:                owner,
		repo:                 repo,
		baseURL:              baseURL,
		tokenSource:          tokenSource,
		apiVersion:           apiVersion,
		userAgent:            userAgent,
		httpClient:           httpClient,
		now:                  now,
		after:                after,
		requestTimeout:       requestTimeout,
		backoffMax:           backoffMax,
		budget:               budget,
		etagCapacity:         etagCapacity,
		recorder:             cfg.Recorder,
		maxResponseBodyBytes: maxResponseBodyBytes,
	}, nil
}
