package github

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
)

const baseURLRequirement = "only https://api.github.com, or an http or https address whose host is a loopback address (127.0.0.0/8, ::1, localhost)"

// ValidateBaseURL reports whether raw is an accepted GitHub REST base URL.
// It accepts https://api.github.com with an optional path prefix and http or
// https loopback addresses; empty values are rejected. Errors never include
// the raw user information.
func ValidateBaseURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("must be an http or https URL")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		if strings.Contains(err.Error(), "invalid port") {
			return errors.New("port must be an integer from 1 to 65535")
		}
		return errors.New("must be an http or https URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("scheme must be http or https")
	}
	if parsed.Opaque != "" {
		return errors.New("must be an http or https URL")
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return errors.New("must be an http or https URL")
	}
	if parsed.User != nil {
		return errors.New("must not contain user information")
	}
	if parsed.RawQuery != "" || parsed.ForceQuery {
		return errors.New("must not contain a query")
	}
	if parsed.Fragment != "" || parsed.RawFragment != "" || strings.Contains(raw, "#") {
		return errors.New("must not contain a fragment")
	}
	if strings.HasSuffix(parsed.Host, ":") {
		return errors.New("port must be an integer from 1 to 65535")
	}
	if portText := parsed.Port(); portText != "" {
		if !allASCIIDigits(portText) {
			return errors.New("port must be an integer from 1 to 65535")
		}
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			return errors.New("port must be an integer from 1 to 65535")
		}
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if host == "api.github.com" {
		if parsed.Scheme != "https" {
			return errors.New("https://api.github.com can only use https; " + baseURLRequirement)
		}
		return nil
	}
	if loopbackHost(host) {
		return nil
	}
	return errors.New(baseURLRequirement)
}

// ParseBaseURL validates raw and returns it without trailing path slashes.
// An empty value uses DefaultBaseURL; any validation failure returns its error.
func ParseBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = DefaultBaseURL
	}
	if err := ValidateBaseURL(raw); err != nil {
		return "", err
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("must be an http or https URL")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawPath = ""
	return parsed.String(), nil
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func allASCIIDigits(text string) bool {
	if text == "" {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}
