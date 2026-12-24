package dashboard

import (
	"fmt"
	"os"
	"testing"

	"github.com/wangzw/devflow/internal/testkit/browser"
)

func TestMain(m *testing.M) {
	code := browser.Main(m)
	if err := stopReplayHTTPDispatcher(); err != nil {
		fmt.Fprintf(os.Stderr, "stopping replay HTTP assembly: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
