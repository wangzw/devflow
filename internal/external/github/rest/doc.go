// Package rest provides the shared GitHub REST client boundary used by
// devflow and train. It is a read/write client core with budget accounting,
// ETag caching, pagination, rate limiting, metrics, and token redaction.
//
// Every view shares one concurrency-safe admission state machine that owns the
// quota token bucket, per-tick budget, purpose priority and wait queues,
// primary and secondary rate-limit windows, backoff probes, and low-quota and
// rejected-credential state. Policy selects TrainPolicy or ExternalReadPolicy
// behavior; Pause and Low expose admission state, and Token and Authenticate
// resolve credentials while credential changes clear admission state.
//
// Credentials come from Config.TokenSource. Errors are redacted through the
// package Redact helper using the shared "[masked]" placeholder.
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
package rest
