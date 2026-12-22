package github

import (
	"slices"
	"testing"

	speedlog "github.com/vislake/speed/pkg/log"
)

// TestRedact checks that Redact masks every occurrence of each non-empty secret, longest first, without modifying the caller's slice.
func TestRedact(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		text    string
		secrets []string
		want    string
	}{
		{name: "empty text", text: "", secrets: []string{"secret"}, want: ""},
		{name: "no secrets", text: "hello", want: "hello"},
		{name: "empty secrets", text: "hello world", secrets: []string{"", "", ""}, want: "hello world"},
		{name: "repeated occurrences", text: "a secret b secret", secrets: []string{"secret"}, want: "a [masked] b [masked]"},
		{name: "longest first", text: "token token-prefix", secrets: []string{"token", "token-prefix"}, want: "[masked] [masked]"},
		{name: "longest first reversed input", text: "token-prefix token", secrets: []string{"token-prefix", "token"}, want: "[masked] [masked]"},
		{name: "ignores empty among secrets", text: "token", secrets: []string{"", "token", ""}, want: "[masked]"},
		{name: "overlapping repeated", text: "abcabc abc", secrets: []string{"abc", "bc", ""}, want: "[masked][masked] [masked]"},
		{name: "shorter secret inside placeholder", text: "long--a", secrets: []string{"a", "long"}, want: "[masked]--[masked]"},
		{name: "shorter secret inside placeholder reversed", text: "long--a", secrets: []string{"long", "a"}, want: "[masked]--[masked]"},
		{name: "longer secret overlapping shorter prefix", text: "abcde", secrets: []string{"ab", "bcde"}, want: "a[masked]"},
		{name: "longer secret overlapping shorter prefix reversed", text: "abcde", secrets: []string{"bcde", "ab"}, want: "a[masked]"},
		{name: "non-overlapping shorter kept", text: "abxbcde", secrets: []string{"ab", "bcde"}, want: "[masked]x[masked]"},
		{name: "multiline stdout prefix secret", text: "error: ghp_abcdef123456", secrets: []string{"error: ghp_", "ghp_abcdef123456"}, want: "error: [masked]"},
		{name: "unicode secret", text: "密码是秘密口令，秘密口令不能出现", secrets: []string{"秘密口令"}, want: "密码是[masked]，[masked]不能出现"},
		{name: "multibyte overlapping secrets", text: "前缀秘密口令后缀", secrets: []string{"秘密", "秘密口令"}, want: "前缀[masked]后缀"},
		{name: "duplicate secrets", text: "dup dup", secrets: []string{"dup", "dup"}, want: "[masked] [masked]"},
		{name: "overlapping self match keeps leftmost", text: "aaa", secrets: []string{"aa"}, want: "[masked]a"},
		{name: "trimmed secret", text: "value trimsecret end", secrets: []string{"  trimsecret  "}, want: "value [masked] end"},
		{name: "blank secrets ignored", text: "hello world", secrets: []string{" ", "\t\n"}, want: "hello world"},
		{name: "escaped secret forms", text: "raw tok en/path query tok+en%2Fpath path tok%20en%2Fpath", secrets: []string{"tok en/path"}, want: "raw [masked] query [masked] path [masked]"},
		{name: "classic token shapes", text: "tokens ghp_aaa gho_bbb ghu_ccc ghs_ddd ghr_eee", want: "tokens [masked] [masked] [masked] [masked] [masked]"},
		{name: "fine-grained token shape", text: "token github_pat_abc_123.", want: "token [masked]."},
		{name: "adjacent token shapes with punctuation", text: "ghp_one,ghp_two", want: "[masked],[masked]"},
		{name: "token shape stops at hyphen", text: "ghp_part-one", want: "[masked]-one"},
		{name: "non-token gh prefixes unchanged", text: "ghx_abc ghq_abc github_pat", want: "ghx_abc ghq_abc github_pat"},
		{name: "shape overlaps shorter literal", text: "ghp_abcdef123456", secrets: []string{"ghp_abcdef"}, want: "[masked]"},
		{name: "literal token with hyphen masked whole", text: "a ghp_multi-part-secret b", secrets: []string{"ghp_multi-part-secret"}, want: "a [masked] b"},
		{name: "existing placeholder kept", text: "[masked] ghp_ok", want: "[masked] [masked]"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := Redact(tc.text, tc.secrets...); got != tc.want {
				t.Errorf("Redact(%q, %q) = %q, want %q", tc.text, tc.secrets, got, tc.want)
			}
		})
	}

	secrets := []string{"short", "very-long-secret"}
	if got := Redact("very-long-secret short", secrets...); got != "[masked] [masked]" {
		t.Errorf("Redact = %q, want two placeholders", got)
	}
	if !slices.Equal(secrets, []string{"short", "very-long-secret"}) {
		t.Errorf("Redact reordered caller slice: %q", secrets)
	}

	const perCallSecret = "per-call-only-secret-552"
	text := "keep ghp_keep_shape and " + perCallSecret
	if got := Redact(text, perCallSecret); got != "keep [masked] and [masked]" {
		t.Errorf("Redact with shape and per-call secret = %q", got)
	}
	if got := speedlog.RedactString(text); got != text {
		t.Errorf("Redact registered a process redaction rule: RedactString = %q, want %q", got, text)
	}
}
