package github

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	perPage      = 100
	maxListPages = 50
)

func (c *Core) listJSON(ctx context.Context, tick *tickCounter, method, path string, query url.Values, conditional bool, onPage func([]byte) error) error {
	return c.listJSONWithTokens(ctx, tick, method, path, query, conditional, func(body []byte, _ string) error {
		if onPage == nil {
			return nil
		}
		return onPage(body)
	})
}

func (c *Core) listJSONWithTokens(ctx context.Context, tick *tickCounter, method, path string, query url.Values, conditional bool, onPage func([]byte, string) error) error {
	pageURL, err := c.buildURL(path, withPerPage(query))
	if err != nil {
		return err
	}
	for page := 1; page <= maxListPages; page++ {
		result, err := c.getPage(ctx, method, pageURL, conditional, tick)
		if err != nil {
			return err
		}
		if onPage != nil {
			if pageErr := onPage(result.Body, result.token); pageErr != nil {
				var classified *Error
				if errors.As(pageErr, &classified) {
					return pageErr
				}
				return scrubError(&Error{Kind: GitHub, Status: result.Status, Message: pageErr.Error()}, result.token)
			}
		}
		if result.Next == "" {
			return nil
		}
		if page == maxListPages {
			return &Error{Kind: GitHub, Message: "pagination exceeded 50 pages"}
		}
		nextURL, err := url.Parse(result.Next)
		if err != nil {
			return scrubError(&Error{Kind: GitHub, Message: "invalid Link header: " + err.Error()}, result.token)
		}
		pageURL = withPerPageURL(nextURL)
	}
	return nil
}

func withPerPage(query url.Values) url.Values {
	out := make(url.Values, len(query)+1)
	for key, values := range query {
		out[key] = append([]string(nil), values...)
	}
	out.Set("per_page", strconv.Itoa(perPage))
	return out
}

func withPerPageURL(u *url.URL) *url.URL {
	clone := *u
	query := clone.Query()
	query.Set("per_page", strconv.Itoa(perPage))
	clone.RawQuery = query.Encode()
	return &clone
}

func resolveNextLink(current *url.URL, ref string) (*url.URL, error) {
	parsed, err := url.Parse(ref)
	if err != nil {
		return nil, errors.New("invalid URL syntax")
	}
	resolved := current.ResolveReference(parsed)
	if resolved.Scheme == "" || resolved.Host == "" {
		return nil, errors.New("missing host")
	}
	if resolved.User != nil {
		return nil, errors.New("link URL cannot contain user information")
	}
	if !sameOrigin(current, resolved) {
		return nil, errors.New("cross-origin Link")
	}
	resolved.Fragment = ""
	resolved.RawFragment = ""
	return resolved, nil
}

func linkHeader(header http.Header) string {
	var values []string
	for key, vals := range header {
		if strings.EqualFold(key, "Link") {
			values = append(values, vals...)
		}
	}
	if len(values) == 0 {
		return ""
	}
	if len(values) == 1 {
		return values[0]
	}
	return strings.Join(values, ", ")
}

func parseNextLink(header string) string {
	if strings.TrimSpace(header) == "" {
		return ""
	}
	for _, entry := range splitLinkEntries(header) {
		ref, rel, ok := parseLinkEntry(entry)
		if !ok || ref == "" {
			continue
		}
		for _, value := range strings.Fields(strings.ToLower(rel)) {
			if value == "next" {
				return ref
			}
		}
	}
	return ""
}

func splitLinkEntries(header string) []string {
	var entries []string
	start := 0
	inAngle := false
	inQuote := false
	for i := 0; i < len(header); i++ {
		c := header[i]
		if inQuote {
			if c == '\\' {
				i++
				continue
			}
			if c == '"' {
				inQuote = false
			}
			continue
		}
		if inAngle {
			if c == '>' {
				inAngle = false
			}
			continue
		}
		switch c {
		case '<':
			inAngle = true
		case '"':
			inQuote = true
		case ',':
			entries = append(entries, strings.TrimSpace(header[start:i]))
			start = i + 1
		}
	}
	if tail := strings.TrimSpace(header[start:]); tail != "" {
		entries = append(entries, tail)
	}
	return entries
}

func parseLinkEntry(entry string) (string, string, bool) {
	open := strings.IndexByte(entry, '<')
	closeIdx := strings.IndexByte(entry, '>')
	if open < 0 || closeIdx < open {
		return "", "", false
	}
	ref := strings.TrimSpace(entry[open+1 : closeIdx])
	rest := entry[closeIdx+1:]
	rel := ""
	for _, param := range strings.Split(rest, ";") {
		param = strings.TrimSpace(param)
		if param == "" {
			continue
		}
		key, value, found := strings.Cut(param, "=")
		if !found || !strings.EqualFold(strings.TrimSpace(key), "rel") {
			continue
		}
		value = strings.TrimSpace(value)
		value = strings.Trim(value, `"`)
		rel = value
	}
	return ref, rel, true
}

func (v *clientView) listJSON(ctx context.Context, method, path string, query url.Values, conditional bool, onPage func([]byte) error) error {
	return v.factory.listJSON(ctx, v.tick, method, path, query, conditional, onPage)
}
