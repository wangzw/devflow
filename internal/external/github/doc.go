// Package github provides the shared GitHub REST client boundary at
// internal/external/github used by external and train. It is a read/write
// client core with budget accounting, ETag caching, pagination, rate
// limiting, metrics, and token redaction.
//
// Core is the shared concurrency-safe client core. NewCore builds a Core,
// Core.ReadPage performs conditional GET reads with same-origin redirect
// handling and returns Page with Body, absolute Next, and Modified, and Core
// exposes Token, Authenticate, Pause, Low, and CloseIdleConnections. New(Config)
// builds the typed Factory on the same Core with TrainPolicy and returns
// per-target Client views that share its state.
//
// Reads validate relative paths starting with "/" against the BaseURL path
// prefix, or accept full same-origin URLs returned as Page.Next, encode query
// parameters with url.Values.Encode, discard URL fragments, and parse Link
// rel="next" relative to the final response URL. Conditional reads send
// If-None-Match for a cached ETag; 200 responses store ETag, Link, and body,
// 304 responses return the cached body with Modified false and update Next from
// the 304 Link when present, 404 and responses without ETag delete the entry,
// and other errors keep the cached entry.
//
// The unified cache is keyed by GET, the absolute path including the BaseURL
// prefix, canonical query parameters, and the SHA-256 digest of the token. It
// holds at most 512 entries and 64 MiB of body bytes by default, evicting least
// recently used entries; credential changes switch token scope without
// clearing the cache.
//
// Every view shares one admission state machine that owns the quota token
// bucket, per-tick budget, purpose priority and wait queues, primary and
// secondary rate-limit windows, backoff probes, and low-quota and
// rejected-credential state. Policy selects TrainPolicy or ExternalReadPolicy
// behavior; Pause and Low expose admission state, and Token and Authenticate
// resolve credentials while credential changes clear admission state.
//
// Credentials come from CoreConfig.Credentials, TokenSource, or Token. Errors
// are redacted through the package Redact helper, which matches per-call
// secrets with speed log.LiteralMatcher and masks GitHub token shapes with the
// shared "[masked]" placeholder.
//
// external and train call RegisterRedaction at startup with the speed log
// Redaction, idempotently registering the fixed "github-token-shape" value rule
// that speed log handlers mask with MaskedText; per-call secrets are never
// registered.
//
// Ordinary reads use RedirectSameOrigin: 301, 302, 307 and 308 responses are
// followed only within the configured origin, keeping GET and the API headers,
// and cross-origin redirects are rejected without sending the target request.
//
// JobLog tail reads use RedirectCrossOriginStripAuth: only 302 responses are
// followed, across origins when needed. Authorization and X-GitHub-Api-Version
// are dropped after leaving the initial origin and are not restored later.
// Successful tails keep only the trailing maxBytes; error bodies and redirect
// bodies are bounded by MaxResponseBodyBytes.
//
// Writes use RedirectNone: any 3xx response is returned as a GitHub error
// without following Location or resending credentials or body, and is not
// retried. Redirect chains and response bodies share the per-attempt request
// deadline; redirect responses update quota observation while metrics record
// one final sample per attempt.
package github
