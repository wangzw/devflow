package telemetry

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	_ "time/tzdata"
)

const (
	testTimezoneUTCPlus8  = "Asia/Shanghai"
	testTimezoneUTCMinus5 = "America/Panama"
)

// runTimezoneChild runs the current test in a child test process with TZ set,
// so timezone assertions never mutate the process-global time.Local.
func runTimezoneChild(t *testing.T, envKey, childValue, tz string) {
	t.Helper()
	env := make([]string, 0, len(os.Environ())+2)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "TZ=") || strings.HasPrefix(entry, envKey+"=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "TZ="+tz, envKey+"="+childValue)

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1", "-test.v")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("timezone check in TZ=%s failed: %v\n%s", tz, err, out)
	}
}
