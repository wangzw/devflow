// Package rest provides the shared GitHub REST client boundary used by
// devflow and train. It is a read/write client core with budget accounting,
// ETag caching, pagination, rate limiting, metrics, and token redaction.
//
// Credentials come from Config.TokenSource. Errors are redacted through the
// package Redact helper using the shared "[masked]" placeholder.
package rest
