package external

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/external/github"
)

const listPageSize = 100

type listBudget struct {
	maxRequests int
	maxDuration time.Duration
	started     time.Time
	now         func() time.Time
	requests    int
}

func (b *listBudget) take() bool {
	if b == nil {
		return true
	}
	if b.maxRequests > 0 && b.requests >= b.maxRequests {
		return false
	}
	if b.maxDuration > 0 && b.now != nil && !b.now().Before(b.started.Add(b.maxDuration)) {
		return false
	}
	b.requests++
	return true
}

type listContinue struct {
	since time.Time
	page  int
}

func listUpdated[T any](ctx context.Context, c pageReader, path string, query url.Values, since time.Time, updated func(T) time.Time) ([]T, error) {
	items, _, _, err := listUpdatedBounded[T](ctx, c, path, query, since, updated, nil, 1)
	return items, err
}

func listUpdatedBounded[T any](ctx context.Context, c pageReader, path string, query url.Values, since time.Time, updated func(T) time.Time, budget *listBudget, startPage int) ([]T, bool, listContinue, error) {
	base := cloneQuery(query)
	base.Set("per_page", strconv.Itoa(listPageSize))
	base.Set("sort", "updated")
	base.Set("direction", "asc")
	base.Del("page")

	currentSince := since.UTC().Truncate(time.Second)
	outerPage := startPage
	if outerPage < 1 {
		outerPage = 1
	}
	out := make([]T, 0)
	for {
		pageQuery := cloneQuery(base)
		pageQuery.Set("since", currentSince.Format(time.RFC3339))
		if outerPage > 1 {
			pageQuery.Set("page", strconv.Itoa(outerPage))
		}
		if !budget.take() {
			sortByUpdated(out, updated)
			return out, false, listContinue{since: currentSince, page: outerPage}, nil
		}
		items, page, err := readListPage[T](ctx, c, path, pageQuery)
		if err != nil {
			return nil, false, listContinue{}, err
		}
		out = append(out, items...)
		if len(items) < listPageSize {
			sortByUpdated(out, updated)
			return out, true, listContinue{}, nil
		}
		if uniformAt, uniform := uniformUpdated(items, updated); uniform {
			if uniformAt.After(currentSince) {
				currentSince = uniformAt
				if outerPage == 1 {
					// Page one of the old base is page one of the new base: no
					// earlier item exists to shift the pages, so continue at two.
					outerPage = 2
				} else {
					outerPage = 1
				}
				continue
			}
		} else if nextSince := latestUpdated(items, updated).UTC().Truncate(time.Second); nextSince.After(currentSince) {
			currentSince = nextSince
			outerPage = 1
			continue
		}

		currentPath := path
		currentQuery := pageQuery
		currentPage := outerPage
		for {
			if page.Next != "" {
				currentPath = page.Next
				currentQuery = nil
				currentPage = requestPage(currentPath, nil, currentPage)
			} else if page.Modified || len(items) != listPageSize || hasCursorQuery(currentPath, currentQuery) {
				sortByUpdated(out, updated)
				return out, true, listContinue{}, nil
			} else {
				// A 304 may come without Link even though a page was added, so a
				// cached full page without Next is followed by a read of the next page.
				nextPath, nextQuery, ok := followingPageRequest(currentPath, currentQuery)
				if !ok {
					sortByUpdated(out, updated)
					return out, true, listContinue{}, nil
				}
				currentPath, currentQuery = nextPath, nextQuery
				currentPage = requestPage(currentPath, currentQuery, currentPage)
			}
			if !budget.take() {
				sortByUpdated(out, updated)
				return out, false, listContinue{since: currentSince, page: currentPage}, nil
			}
			items, page, err = readListPage[T](ctx, c, currentPath, currentQuery)
			if err != nil {
				return nil, false, listContinue{}, err
			}
			out = append(out, items...)
			if len(items) < listPageSize {
				sortByUpdated(out, updated)
				return out, true, listContinue{}, nil
			}
			if uniformAt, uniform := uniformUpdated(items, updated); uniform {
				if uniformAt.After(currentSince) {
					currentSince = uniformAt
					outerPage = 1
					break
				}
				continue
			}
			if nextSince := latestUpdated(items, updated).UTC().Truncate(time.Second); nextSince.After(currentSince) {
				currentSince = nextSince
				outerPage = 1
				break
			}
		}
	}
}

func listAll[T any](ctx context.Context, c pageReader, path string, query url.Values) ([]T, error) {
	out := make([]T, 0)
	currentPath := path
	currentQuery := cloneQuery(query)
	for {
		items, page, err := readListPage[T](ctx, c, currentPath, currentQuery)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if page.Next != "" {
			currentPath = page.Next
			currentQuery = nil
			continue
		}
		if !page.Modified && len(items) == listPageSize {
			// A 304 may come without Link even though a page was added, so a
			// cached full page without Next is followed by a read of the next page.
			nextPath, nextQuery, ok := followingPageRequest(currentPath, currentQuery)
			if !ok {
				return out, nil
			}
			currentPath, currentQuery = nextPath, nextQuery
			continue
		}
		return out, nil
	}
}

func readListPage[T any](ctx context.Context, c pageReader, path string, query url.Values) ([]T, github.Page, error) {
	page, err := readGitHubPage(ctx, c, path, query)
	if err != nil {
		return nil, page, err
	}
	var items []T
	if err := json.Unmarshal(page.Body, &items); err != nil {
		return nil, page, fmt.Errorf("failed to parse list response for %s: %w", path, err)
	}
	return items, page, nil
}

func sortByUpdated[T any](items []T, updated func(T) time.Time) {
	slices.SortStableFunc(items, func(a, b T) int {
		return updated(a).Compare(updated(b))
	})
}

func latestUpdated[T any](items []T, updated func(T) time.Time) time.Time {
	var latest time.Time
	for i, item := range items {
		at := updated(item)
		if i == 0 || at.After(latest) {
			latest = at
		}
	}
	return latest
}

func uniformUpdated[T any](items []T, updated func(T) time.Time) (time.Time, bool) {
	if len(items) == 0 {
		return time.Time{}, true
	}
	at := updated(items[0]).UTC().Truncate(time.Second)
	for _, item := range items[1:] {
		if !updated(item).UTC().Truncate(time.Second).Equal(at) {
			return time.Time{}, false
		}
	}
	return at, true
}

func followingPageRequest(path string, query url.Values) (string, url.Values, bool) {
	if strings.HasPrefix(path, "/") {
		next := cloneQuery(query)
		next.Set("page", strconv.Itoa(pageNumber(next)+1))
		return path, next, true
	}
	u, err := url.Parse(path)
	if err != nil {
		return "", nil, false
	}
	next := u.Query()
	next.Set("page", strconv.Itoa(pageNumber(next)+1))
	u.RawQuery = next.Encode()
	return u.String(), nil, true
}

func hasCursorQuery(path string, query url.Values) bool {
	if query == nil {
		if strings.HasPrefix(path, "/") {
			return false
		}
		u, err := url.Parse(path)
		if err != nil {
			return false
		}
		query = u.Query()
	}
	return query.Has("after") || query.Has("before")
}

func pageNumber(query url.Values) int {
	n, err := strconv.Atoi(query.Get("page"))
	if err != nil || n < 1 {
		return 1
	}
	return n
}

func requestPage(path string, query url.Values, current int) int {
	if query != nil {
		if query.Has("page") {
			return pageNumber(query)
		}
		return current + 1
	}
	if strings.HasPrefix(path, "/") {
		return current + 1
	}
	u, err := url.Parse(path)
	if err != nil {
		return current + 1
	}
	if q := u.Query(); q.Has("page") {
		return pageNumber(q)
	}
	return current + 1
}

func cloneQuery(query url.Values) url.Values {
	if query == nil {
		return url.Values{}
	}
	out := make(url.Values, len(query))
	for key, values := range query {
		out[key] = append([]string(nil), values...)
	}
	return out
}
