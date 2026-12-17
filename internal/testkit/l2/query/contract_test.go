package query

import (
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

func newQueryHarness(t *testing.T, projects ...string) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.Reconcile.Grace = 0
		c.External.PollInterval = time.Hour
	}))
	h.Start()
	h.Settle()
	for _, project := range projects {
		h.Register(project)
	}
	h.Settle()
	return h
}

// TestQueryContract checks the query and item-writing requirements.
func TestQueryContract(t *testing.T) {
	t.Run("REQ-ledger-043", func(t *testing.T) {
		h := newQueryHarness(t, decisionsProject)
		runShowProjectPendingsAndDecisions(t, h)
	})
	t.Run("REQ-ledger-041", func(t *testing.T) {
		h := newQueryHarness(t, statesProject)
		runQueryResponsesNoNextStep(t, h)
	})
	t.Run("REQ-ledger-036-037", func(t *testing.T) {
		h := newQueryHarness(t, showCaseProject)
		runShowItemDetails(t, h)
	})
	t.Run("REQ-ledger-038-040", func(t *testing.T) {
		h := newQueryHarness(t, appProject, webProject)
		runItemReferences(t, h)
	})
}
