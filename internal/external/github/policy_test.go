package github

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestPolicyNamedDefaults checks the matrix fields and defaults of both named
// admission policies.
func TestPolicyNamedDefaults(t *testing.T) {
	cases := []struct {
		name string
		got  Policy
		want Policy
	}{
		{
			name: "train",
			got:  TrainPolicy(),
			want: Policy{
				kind:                       policyTrain,
				maxAttempts:                3,
				waitOnRateLimit:            true,
				serviceDeadlineRateLimited: true,
				tickEnabled:                true,
				perTick:                    64,
				quotaEnabled:               true,
				quotaLimit:                 5000,
				quotaReserve:               500,
				quotaReserveOverride:       false,
				quotaRefillPerSecond:       quotaRefillRate(5000),
				priorityEnabled:            true,
				retryServerError:           true,
				retryTransportError:        true,
				backoffEnabled:             true,
				backoffBase:                time.Second,
				backoffMax:                 20 * time.Second,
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
				requestTimeout:             20 * time.Second,
				callerEndedContext:         false,
				deadlineToGitHubTimeout:    true,
				maxRedirects:               MaxRedirects,
				readRedirect:               policyRedirectSameOrigin,
				jobLogRedirect:             policyRedirectCrossOriginStripAuth,
				writeRedirect:              policyRedirectNone,
				writesEnabled:              true,
				rerunFailedJobsAttempts:    1,
				updateRefAttempts:          3,
				writeUnknownResult:         true,
			},
		},
		{
			name: "external read",
			got:  ExternalReadPolicy(),
			want: Policy{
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
				unauthorizedBlockWindow:    10 * time.Minute,
				unauthorizedProbe:          true,
				rateLimitMinWait:           time.Minute,
				rateLimitMaxWait:           time.Hour,
				rateLimitPauseCap:          65 * time.Minute,
				timeoutMode:                policyTimeoutTotal,
				requestTimeout:             20 * time.Second,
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
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("policy = %+v, want %+v", tc.got, tc.want)
			}
		})
	}
}

// TestPolicyZeroValueResolvesToTrain checks a zero Policy resolves to
// TrainPolicy both directly and through New.
func TestPolicyZeroValueResolvesToTrain(t *testing.T) {
	if got := resolvePolicy(Config{}); got != TrainPolicy() {
		t.Fatalf("resolvePolicy(zero) = %+v, want TrainPolicy()", got)
	}
	f, err := New(Config{Owner: "owner", Repo: "repo", Token: "tok"})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	if fac := f.(*factory); fac.policy != TrainPolicy() {
		t.Fatalf("factory policy = %+v, want TrainPolicy()", fac.policy)
	}
	f, err = New(Config{Owner: "owner", Repo: "repo", Token: "tok", Policy: TrainPolicy()})
	if err != nil {
		t.Fatalf("New(TrainPolicy) error = %v, want nil", err)
	}
	if fac := f.(*factory); fac.policy != TrainPolicy() {
		t.Fatalf("factory policy = %+v, want TrainPolicy()", fac.policy)
	}
}

// TestPolicyNewSelectsNamedPolicy checks New stores an explicitly selected
// policy unchanged.
func TestPolicyNewSelectsNamedPolicy(t *testing.T) {
	f, err := New(Config{
		Owner:  "owner",
		Repo:   "repo",
		Token:  "tok",
		Policy: ExternalReadPolicy(),
	})
	if err != nil {
		t.Fatalf("New(ExternalReadPolicy) error = %v, want nil", err)
	}
	fac := f.(*factory)
	if fac.policy != ExternalReadPolicy() {
		t.Fatalf("factory policy = %+v, want ExternalReadPolicy()", fac.policy)
	}
	if fac.requestTimeout != DefaultRequestTimeout {
		t.Fatalf("requestTimeout = %v, want fixed 20s for ExternalRead", fac.requestTimeout)
	}
}

// TestPolicyConfigOverridePrecedence checks Train config overrides follow
// BackoffMax, Budget, default priority and ExternalRead ignores Train overrides.
func TestPolicyConfigOverridePrecedence(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want func() Policy
	}{
		{
			name: "zero policy uses train defaults",
			cfg:  Config{},
			want: TrainPolicy,
		},
		{
			name: "explicit train policy uses train defaults",
			cfg:  Config{Policy: TrainPolicy()},
			want: TrainPolicy,
		},
		{
			name: "budget tick and quota overrides",
			cfg: Config{Budget: Budget{
				perTick: 10,
				limit:   1000,
			}},
			want: func() Policy {
				p := TrainPolicy()
				p.perTick = 10
				p.quotaLimit = 1000
				p.quotaReserve = 200
				p.quotaRefillPerSecond = quotaRefillRate(1000)
				return p
			},
		},
		{
			name: "budget explicit reserve override",
			cfg: Config{Budget: Budget{
				limit:   1000,
				reserve: 7,
			}},
			want: func() Policy {
				p := TrainPolicy()
				p.quotaLimit = 1000
				p.quotaReserve = 7
				p.quotaReserveOverride = true
				p.quotaRefillPerSecond = quotaRefillRate(1000)
				return p
			},
		},
		{
			name: "budget backoff max used when BackoffMax empty",
			cfg:  Config{Budget: Budget{backoffMax: 5 * time.Second}},
			want: func() Policy {
				p := TrainPolicy()
				p.backoffMax = 5 * time.Second
				return p
			},
		},
		{
			name: "BackoffMax overrides Budget backoff max",
			cfg: Config{
				BackoffMax: 9 * time.Second,
				Budget:     Budget{backoffMax: 5 * time.Second},
			},
			want: func() Policy {
				p := TrainPolicy()
				p.backoffMax = 9 * time.Second
				return p
			},
		},
		{
			name: "RequestTimeout overrides train default",
			cfg:  Config{RequestTimeout: 7 * time.Second},
			want: func() Policy {
				p := TrainPolicy()
				p.requestTimeout = 7 * time.Second
				return p
			},
		},
		{
			name: "combined train overrides",
			cfg: Config{
				RequestTimeout: 7 * time.Second,
				BackoffMax:     9 * time.Second,
				Budget: Budget{
					perTick:    12,
					limit:      1500,
					reserve:    11,
					backoffMax: 5 * time.Second,
				},
			},
			want: func() Policy {
				p := TrainPolicy()
				p.perTick = 12
				p.quotaLimit = 1500
				p.quotaReserve = 11
				p.quotaReserveOverride = true
				p.quotaRefillPerSecond = quotaRefillRate(1500)
				p.backoffMax = 9 * time.Second
				p.requestTimeout = 7 * time.Second
				return p
			},
		},
		{
			name: "external read ignores train overrides",
			cfg: Config{
				Policy:         ExternalReadPolicy(),
				RequestTimeout: 7 * time.Second,
				BackoffMax:     9 * time.Second,
				Budget: Budget{
					perTick:    12,
					limit:      1500,
					reserve:    11,
					backoffMax: 5 * time.Second,
				},
			},
			want: ExternalReadPolicy,
		},
		{
			name: "external read stays fixed with zero overrides",
			cfg:  Config{Policy: ExternalReadPolicy()},
			want: ExternalReadPolicy,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolvePolicy(tc.cfg)
			want := tc.want()
			if got != want {
				t.Fatalf("resolvePolicy() = %+v, want %+v", got, want)
			}
		})
	}
}

// TestPolicyConstructionNoIO checks policy resolution and New do not run gh
// or wait on the clock while a policy is constructed.
func TestPolicyConstructionNoIO(t *testing.T) {
	_ = TrainPolicy()
	_ = ExternalReadPolicy()

	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := filepath.Join(dir, "gh")
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + calls + "'\nprintf '%s\\n' 'token'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write gh script: %v", err)
	}
	waited := false
	f, err := New(Config{
		Owner:       "owner",
		Repo:        "repo",
		Policy:      ExternalReadPolicy(),
		Credentials: NewCredentials(script, nil),
		After: func(time.Duration) <-chan time.Time {
			waited = true
			return make(chan time.Time)
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	if _, statErr := os.Stat(calls); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("policy construction ran gh: stat calls = %v", statErr)
	}
	if waited {
		t.Fatal("policy construction called After")
	}
	if fac := f.(*factory); fac.policy != ExternalReadPolicy() {
		t.Fatalf("factory policy = %+v, want ExternalReadPolicy()", fac.policy)
	}
}
