// Package rest provides the shared GitHub REST client boundary used by
// devflow and train. It is a read/write client core with budget accounting,
// ETag caching, pagination, rate limiting, metrics, and token redaction.
//
// Every view shares one concurrency-safe admission state machine that owns the
// quota token bucket, per-tick budget, purpose priority and wait queues,
// primary and secondary rate-limit windows, backoff probes, and ExternalRead
// pause, low-quota, and rejected-credential state.
//
// Credentials come from Config.TokenSource. Errors are redacted through the
// package Redact helper using the shared "[masked]" placeholder.
//
// Ordinary reads use RedirectSameOrigin: 301, 302, 307 and 308 responses are
// followed only within the configured origin, keeping GET and the API headers,
// and cross-origin redirects are rejected without sending the target request.
package rest
