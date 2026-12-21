package github

import (
	"slices"
	"testing"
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
}
