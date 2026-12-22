package github

import (
	"sort"
	"strings"

	"github.com/vislake/speed/pkg/log"
)

const redactedPlaceholder = "[masked]"

// Redact replaces every GitHub token shape and every occurrence of secrets in
// text with "[masked]", longest match first. Empty and blank secrets are
// ignored. It does not register process-wide log redaction rules.
func Redact(text string, secrets ...string) string {
	if text == "" {
		return text
	}
	var spans []log.Span
	if literal := log.LiteralMatcher(secrets...); literal != nil {
		spans = append(spans, literal(text)...)
	}
	spans = append(spans, githubTokenMatcher(text)...)
	if len(spans) == 0 {
		return text
	}
	accepted := selectRedactSpans(spans, len(text))
	if len(accepted) == 0 {
		return text
	}

	var out strings.Builder
	out.Grow(len(text))
	last := 0
	for _, s := range accepted {
		out.WriteString(text[last:s.Start])
		out.WriteString(redactedPlaceholder)
		last = s.End
	}
	out.WriteString(text[last:])
	return out.String()
}

// selectRedactSpans accepts non-overlapping spans longest first, then leftmost,
// and returns them ordered by Start. Adjacent spans stay separate.
func selectRedactSpans(spans []log.Span, textLen int) []log.Span {
	ordered := append([]log.Span(nil), spans...)
	sort.Slice(ordered, func(i, j int) bool {
		li := ordered[i].End - ordered[i].Start
		lj := ordered[j].End - ordered[j].Start
		if li != lj {
			return li > lj
		}
		return ordered[i].Start < ordered[j].Start
	})
	accepted := make([]log.Span, 0, len(ordered))
	for _, span := range ordered {
		if span.Start < 0 || span.End > textLen || span.End <= span.Start {
			continue
		}
		if overlapsRedactSpan(accepted, span.Start, span.End) {
			continue
		}
		i := sort.Search(len(accepted), func(i int) bool {
			return accepted[i].Start > span.Start
		})
		accepted = append(accepted, log.Span{})
		copy(accepted[i+1:], accepted[i:])
		accepted[i] = span
	}
	return accepted
}

// overlapsRedactSpan reports whether [start, end) overlaps a span in spans,
// which must be sorted by Start and non-overlapping.
func overlapsRedactSpan(spans []log.Span, start, end int) bool {
	i := sort.Search(len(spans), func(i int) bool {
		return spans[i].End > start
	})
	return i < len(spans) && spans[i].Start < end
}

// githubTokenMatcher reports classic gh[pousr]_ and fine-grained github_pat_
// GitHub token shapes as byte spans. Matching is case-sensitive and ends at
// the first byte outside [A-Za-z0-9_].
func githubTokenMatcher(value string) []log.Span {
	const fineGrainedPrefix = "github_pat_"
	var spans []log.Span
	for i := 0; i < len(value); {
		start, body := -1, -1
		if strings.HasPrefix(value[i:], fineGrainedPrefix) {
			start, body = i, i+len(fineGrainedPrefix)
		} else if i+4 <= len(value) && value[i] == 'g' && value[i+1] == 'h' &&
			strings.IndexByte("pousr", value[i+2]) >= 0 && value[i+3] == '_' {
			start, body = i, i+4
		}
		if start < 0 {
			i++
			continue
		}
		end := body
		for end < len(value) && isGitHubTokenByte(value[end]) {
			end++
		}
		if end == body {
			i = start + 1
			continue
		}
		spans = append(spans, log.Span{Start: start, End: end})
		i = end
	}
	return spans
}

func isGitHubTokenByte(b byte) bool {
	return b == '_' ||
		(b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9')
}
