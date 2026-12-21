package github

import "time"

type policyKind uint8

const (
	policyUnset policyKind = iota
	policyTrain
	policyExternalRead
)

type policyTimeoutMode uint8

const (
	policyTimeoutPerAttempt policyTimeoutMode = iota
	policyTimeoutTotal
)

type policyRedirectMode uint8

const (
	policyRedirectNone policyRedirectMode = iota
	policyRedirectSameOrigin
	policyRedirectCrossOriginStripAuth
)

func redirectPolicyFor(mode policyRedirectMode) RedirectPolicy {
	switch mode {
	case policyRedirectSameOrigin:
		return RedirectSameOrigin
	case policyRedirectCrossOriginStripAuth:
		return RedirectCrossOriginStripAuth
	default:
		return RedirectNone
	}
}

// Policy selects admission, retry, timeout, redirect, and write behavior for a
// GitHub client. Its zero value is equivalent to TrainPolicy. Callers configure
// it only through TrainPolicy, ExternalReadPolicy, and Config.Policy.
type Policy struct {
	kind policyKind

	maxAttempts int

	waitOnRateLimit            bool
	serviceDeadlineRateLimited bool

	tickEnabled bool
	perTick     int

	quotaEnabled         bool
	quotaLimit           int64
	quotaReserve         int64
	quotaReserveOverride bool
	quotaRefillPerSecond float64
	priorityEnabled      bool

	retryServerError    bool
	retryTransportError bool
	backoffEnabled      bool
	backoffBase         time.Duration
	backoffMax          time.Duration
	backoffJitter       bool
	probeOnBackoff      bool

	lowQuotaEnabled          bool
	lowQuotaThresholdPercent int

	unauthorizedBlock       bool
	unauthorizedBlockWindow time.Duration
	unauthorizedProbe       bool

	rateLimitMinWait  time.Duration
	rateLimitMaxWait  time.Duration
	rateLimitPauseCap time.Duration

	timeoutMode             policyTimeoutMode
	requestTimeout          time.Duration
	callerEndedContext      bool
	deadlineToGitHubTimeout bool

	maxRedirects   int
	readRedirect   policyRedirectMode
	jobLogRedirect policyRedirectMode
	writeRedirect  policyRedirectMode

	writesEnabled           bool
	rerunFailedJobsAttempts int
	updateRefAttempts       int
	writeUnknownResult      bool
}

// TrainPolicy returns the merge-train defaults preserved from the existing train client.
func TrainPolicy() Policy {
	return Policy{
		kind:                       policyTrain,
		maxAttempts:                maxRequestAttempts,
		waitOnRateLimit:            true,
		serviceDeadlineRateLimited: true,
		tickEnabled:                true,
		perTick:                    defaultPerTick,
		quotaEnabled:               true,
		quotaLimit:                 defaultQuotaLimit,
		quotaReserve:               defaultReserve(defaultQuotaLimit),
		quotaReserveOverride:       false,
		quotaRefillPerSecond:       quotaRefillRate(defaultQuotaLimit),
		priorityEnabled:            true,
		retryServerError:           true,
		retryTransportError:        true,
		backoffEnabled:             true,
		backoffBase:                time.Second,
		backoffMax:                 defaultBackoffMax,
		backoffJitter:              true,
		probeOnBackoff:             true,
		lowQuotaEnabled:            true,
		lowQuotaThresholdPercent:   20,
		unauthorizedBlock:          false,
		unauthorizedBlockWindow:    0,
		unauthorizedProbe:          false,
		rateLimitMinWait:           0,
		rateLimitMaxWait:           0,
		rateLimitPauseCap:          0,
		timeoutMode:                policyTimeoutPerAttempt,
		requestTimeout:             DefaultRequestTimeout,
		callerEndedContext:         false,
		deadlineToGitHubTimeout:    true,
		maxRedirects:               MaxRedirects,
		readRedirect:               policyRedirectSameOrigin,
		jobLogRedirect:             policyRedirectCrossOriginStripAuth,
		writeRedirect:              policyRedirectNone,
		writesEnabled:              true,
		rerunFailedJobsAttempts:    1,
		updateRefAttempts:          maxRequestAttempts,
		writeUnknownResult:         true,
	}
}

// ExternalReadPolicy returns the legacy external read-client behavior.
func ExternalReadPolicy() Policy {
	return Policy{
		kind:                       policyExternalRead,
		maxAttempts:                1,
		waitOnRateLimit:            false,
		serviceDeadlineRateLimited: false,
		tickEnabled:                false,
		perTick:                    0,
		quotaEnabled:               false,
		quotaLimit:                 0,
		quotaReserve:               0,
		quotaReserveOverride:       false,
		quotaRefillPerSecond:       0,
		priorityEnabled:            false,
		retryServerError:           false,
		retryTransportError:        false,
		backoffEnabled:             false,
		backoffBase:                0,
		backoffMax:                 0,
		backoffJitter:              false,
		probeOnBackoff:             false,
		lowQuotaEnabled:            true,
		lowQuotaThresholdPercent:   20,
		unauthorizedBlock:          true,
		unauthorizedBlockWindow:    externalRejectWindow,
		unauthorizedProbe:          true,
		rateLimitMinWait:           externalMinWait,
		rateLimitMaxWait:           externalMaxWait,
		rateLimitPauseCap:          externalMaxPause,
		timeoutMode:                policyTimeoutTotal,
		requestTimeout:             DefaultRequestTimeout,
		callerEndedContext:         true,
		deadlineToGitHubTimeout:    false,
		maxRedirects:               MaxRedirects,
		readRedirect:               policyRedirectSameOrigin,
		jobLogRedirect:             policyRedirectCrossOriginStripAuth,
		writeRedirect:              policyRedirectNone,
		writesEnabled:              false,
		rerunFailedJobsAttempts:    0,
		updateRefAttempts:          0,
		writeUnknownResult:         false,
	}
}

func resolvePolicy(cfg Config) Policy {
	policy := cfg.Policy
	if policy.kind == policyUnset {
		policy = TrainPolicy()
	}
	if policy.kind != policyTrain {
		return policy
	}
	if cfg.Budget.perTick > 0 {
		policy.perTick = cfg.Budget.perTick
	}
	if cfg.Budget.limit > 0 {
		policy.quotaLimit = cfg.Budget.limit
		policy.quotaReserve = defaultReserve(cfg.Budget.limit)
		policy.quotaReserveOverride = false
		policy.quotaRefillPerSecond = quotaRefillRate(cfg.Budget.limit)
	}
	if cfg.Budget.reserve > 0 {
		policy.quotaReserve = cfg.Budget.reserve
		policy.quotaReserveOverride = true
	}
	switch {
	case cfg.BackoffMax > 0:
		policy.backoffMax = cfg.BackoffMax
	case cfg.Budget.backoffMax > 0:
		policy.backoffMax = cfg.Budget.backoffMax
	}
	if cfg.RequestTimeout > 0 {
		policy.requestTimeout = cfg.RequestTimeout
	}
	return policy
}
