//go:build linux || darwin

package browser

import "testing"

// TestLeftoverArg checks which arguments mark a process as a leftover of the browser that uses a directory.
func TestLeftoverArg(t *testing.T) {
	const dir = "/work/devflow-test-browser-1"
	cases := []struct {
		arg  string
		want bool
	}{
		{"--user-data-dir=" + dir, true},
		{"--user-data-dir=" + dir + "X", false},
		{"--user-data-dir=" + dir + "/sub", false},
		{"--database=" + dir + "/x", true},
		{"--database=" + dir + "X/x", false},
		{"--database=" + dir + "/../x", false},
		{"--database=" + dir, false},
	}
	for _, tc := range cases {
		if got := leftoverArg(tc.arg, dir); got != tc.want {
			t.Errorf("leftoverArg(%q, %q) = %v, want %v", tc.arg, dir, got, tc.want)
		}
	}
}
