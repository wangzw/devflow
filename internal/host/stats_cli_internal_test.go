package host

import (
	"errors"
	"fmt"
	"testing"

	"github.com/vislake/speed/pkg/config"
)

// TestCliStatsArgumentErrorClassifiesSentinels checks that reworded wrapped sentinels classify and old message text alone does not.
func TestCliStatsArgumentErrorClassifiesSentinels(t *testing.T) {
	cases := []struct {
		name string
		args []string
		err  error
		want string
		ok   bool
	}{
		{
			name: "reworded unknown key",
			args: []string{"stats", "origins", "--table", "units"},
			err:  fmt.Errorf("reworded: %w", config.ErrUnknownKey),
			want: `--table is only allowed with --format csv on stats (current value "units")`,
			ok:   true,
		},
		{
			name: "nested reworded malformed command line",
			args: []string{"stats", "--project", "example/app", "extra"},
			err:  fmt.Errorf("outer: %w", fmt.Errorf("reworded: %w", config.ErrMalformedCommandLine)),
			want: `invalid command-line arguments: devflow stats takes no positional arguments (current value "extra")`,
			ok:   true,
		},
		{
			name: "old table text without sentinel",
			args: []string{"stats", "origins", "--table", "units"},
			err:  errors.New(`client command "stats origins" has no argument --table`),
		},
		{
			name: "old positional text without sentinel",
			args: []string{"stats", "--project", "example/app", "extra"},
			err:  errors.New(`client command "stats" takes 0 positional argument(s)`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := cliStatsArgumentError(tc.args, tc.err)
			if ok != tc.ok || got != tc.want {
				t.Errorf("cliStatsArgumentError(%q, %v) = %q, %v; want %q, %v", tc.args, tc.err, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestCliStatsArgumentErrorBoundaryGuards checks that argv guards keep missing-value, syntax and first-unknown-flag diagnostics.
func TestCliStatsArgumentErrorBoundaryGuards(t *testing.T) {
	cases := []struct {
		name string
		args []string
		err  error
		want string
		ok   bool
	}{
		{
			name: "unknown flag before table",
			args: []string{"stats", "origins", "--nonesuch", "--table", "units"},
			err:  config.ErrUnknownKey,
		},
		{
			name: "table before unknown flag",
			args: []string{"stats", "origins", "--table", "units", "--nonesuch"},
			err:  config.ErrUnknownKey,
			want: `--table is only allowed with --format csv on stats (current value "units")`,
			ok:   true,
		},
		{
			name: "missing value at argv end",
			args: []string{"stats", "--project", "example/app", "extra", "--to"},
			err:  config.ErrMalformedCommandLine,
		},
		{
			name: "bad flag syntax",
			args: []string{"stats", "--project", "example/app", "extra", "---bad"},
			err:  config.ErrMalformedCommandLine,
		},
		{
			name: "value flag consumes next word",
			args: []string{"stats", "--project", "example/app", "--to", "2026-12-07", "extra"},
			err:  config.ErrMalformedCommandLine,
			want: `invalid command-line arguments: devflow stats takes no positional arguments (current value "extra")`,
			ok:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := cliStatsArgumentError(tc.args, tc.err)
			if ok != tc.ok || got != tc.want {
				t.Errorf("cliStatsArgumentError(%q, %v) = %q, %v; want %q, %v", tc.args, tc.err, got, ok, tc.want, tc.ok)
			}
		})
	}
}
