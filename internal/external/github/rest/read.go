package rest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Page is the result of one GitHub read.
type Page struct {
	// Body is the response body. It may share storage with the cache and must
	// not be modified; a 304 response returns the cached body.
	Body []byte
	// Next is the absolute URL of the next page, or empty for the last page.
	Next string
	// Modified is true when this call received a fresh 2xx response; false
	// when GitHub answered 304 and Body came from the cache.
	Modified bool
}

// ReadOptions configures Core.ReadPage. Redirect allows RedirectSameOrigin
// (the default, including the zero value) or RedirectNone.
type ReadOptions struct {
	Conditional bool
	Redirect    RedirectPolicy
}

// ReadPage performs one GET for path (starts with "/" resolved under the
// BaseURL path prefix) or a full same-origin URL from Page.Next (query must
// then be nil).
func (c *Core) ReadPage(ctx context.Context, path string, query url.Values, opts ReadOptions) (Page, error) {
	if opts.Redirect != RedirectNone && opts.Redirect != RedirectSameOrigin {
		return Page{}, &Error{Kind: GitHub, Message: "unsupported redirect policy for read"}
	}
	target, err := c.resolveReadURL(path, query)
	if err != nil {
		return Page{}, err
	}
	view := &clientView{factory: &factory{Core: c}}
	result, err := view.getPage(ctx, "GET", target, opts.Conditional)
	if err != nil {
		return Page{}, err
	}
	base := result.FinalURL
	if base == nil {
		base = target
	}
	next, err := resolveNextLinkHeader(result.Link, base)
	if err != nil {
		return Page{}, scrubError(&Error{Kind: GitHub, Status: result.Status, Message: "invalid Link header: " + err.Error()}, result.token)
	}
	return Page{
		Body:     result.Body,
		Next:     next,
		Modified: result.Status >= 200 && result.Status < 300,
	}, nil
}

// resolveReadURL validates path and query and returns the absolute request URL.
// Relative paths start with "/" and resolve under the BaseURL path prefix;
// full URLs must be same-origin http(s) URLs previously returned as Page.Next.
func (c *Core) resolveReadURL(path string, query url.Values) (*url.URL, error) {
	if path == "" {
		return nil, errors.New("GitHub request path is empty")
	}
	if strings.HasPrefix(path, "/") {
		if strings.HasPrefix(path, "//") || strings.ContainsAny(path, "?#") {
			return nil, errors.New("invalid GitHub request path: path must start with / and query parameters are passed separately")
		}
		ref, err := url.Parse(path)
		if err != nil || ref.Scheme != "" || ref.Host != "" || ref.User != nil ||
			!strings.HasPrefix(ref.Path, "/") || ref.RawQuery != "" || ref.ForceQuery ||
			ref.Fragment != "" || ref.RawFragment != "" {
			return nil, errors.New("invalid GitHub request path: path must start with / and query parameters are passed separately")
		}
		raw := c.baseURL + path
		if encoded := query.Encode(); encoded != "" {
			raw += "?" + encoded
		}
		parsed, err := url.Parse(raw)
		if err != nil {
			return nil, errors.New("invalid GitHub request path: path must start with / and query parameters are passed separately")
		}
		parsed.Fragment = ""
		parsed.RawFragment = ""
		return parsed, nil
	}

	ref, err := url.Parse(path)
	if err != nil || !ref.IsAbs() || ref.Host == "" || (ref.Scheme != "http" && ref.Scheme != "https") {
		return nil, errors.New("invalid GitHub URL: use a path starting with / or a full http(s) URL")
	}
	if ref.User != nil {
		return nil, errors.New("GitHub URL cannot contain user information")
	}
	if !sameOrigin(ref, c.baseURLParsed) {
		return nil, fmt.Errorf("host or scheme of %s does not match the configured API", redirectDisplayPath(ref))
	}
	if len(query) > 0 {
		return nil, errors.New("query parameters cannot be given with a full URL")
	}
	resolved := *ref
	resolved.Fragment = ""
	resolved.RawFragment = ""
	return &resolved, nil
}

func (c *Core) buildURL(path string, query url.Values) (*url.URL, error) {
	return c.resolveReadURL(path, query)
}

func resolveNextLinkHeader(header string, base *url.URL) (string, error) {
	ref := parseNextLink(header)
	if ref == "" {
		return "", nil
	}
	resolved, err := resolveNextLink(base, ref)
	if err != nil {
		return "", err
	}
	resolved.Fragment = ""
	resolved.RawFragment = ""
	return resolved.String(), nil
}

// updatedLinkHeader returns the Link header to cache from a 304 response.
// An empty or unparseable Link header, or one without a resolvable next link,
// leaves the cached Link and Next unchanged.
func updatedLinkHeader(header http.Header, base *url.URL) (string, bool) {
	link := linkHeader(header)
	if link == "" {
		return "", false
	}
	next, err := resolveNextLinkHeader(link, base)
	if err != nil || next == "" {
		return "", false
	}
	return link, true
}
