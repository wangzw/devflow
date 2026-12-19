package dashboard

import (
	"os"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	time.Local = time.FixedZone("UTC+8", 8*60*60)
	os.Exit(m.Run())
}
