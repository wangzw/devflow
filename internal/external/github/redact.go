package github

import (
	"sort"
	"strings"
)

const redactedPlaceholder = "[masked]"

// Redact replaces every occurrence of secrets in text with "[masked]",
// longest secret first. Empty secrets are ignored.
func Redact(text string, secrets ...string) string {
	ordered := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if secret != "" {
			ordered = append(ordered, secret)
		}
	}
	if len(ordered) == 0 || text == "" {
		return text
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return len(ordered[i]) > len(ordered[j])
	})

	var spans []redactSpan
	for _, secret := range ordered {
		sort.Slice(spans, func(i, j int) bool {
			return spans[i].start < spans[j].start
		})
		var found []redactSpan
		for pos := 0; pos < len(text); {
			idx := strings.Index(text[pos:], secret)
			if idx < 0 {
				break
			}
			start := pos + idx
			end := start + len(secret)
			if overlapsRedactSpan(spans, start, end) || overlapsRedactSpan(found, start, end) {
				pos = start + 1
				continue
			}
			found = append(found, redactSpan{start: start, end: end})
			pos = end
		}
		spans = append(spans, found...)
	}
	if len(spans) == 0 {
		return text
	}
	sort.Slice(spans, func(i, j int) bool {
		return spans[i].start < spans[j].start
	})

	var out strings.Builder
	out.Grow(len(text))
	last := 0
	for _, s := range spans {
		out.WriteString(text[last:s.start])
		out.WriteString(redactedPlaceholder)
		last = s.end
	}
	out.WriteString(text[last:])
	return out.String()
}

// redactSpan is a byte interval in text masked by Redact.
type redactSpan struct {
	start int
	end   int
}

// overlapsRedactSpan reports whether [start, end) overlaps a span in sorted spans.
func overlapsRedactSpan(spans []redactSpan, start, end int) bool {
	i := sort.Search(len(spans), func(i int) bool {
		return spans[i].end > start
	})
	return i < len(spans) && spans[i].start < end
}
