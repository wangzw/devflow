package freshgolden

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/wangzw/devflow/internal/testkit/evals"
	_ "github.com/wangzw/devflow/internal/testkit/evals/scenarios"
)

func TestMain(m *testing.M) {
	evals.Main(m)
}

// TestFreshRunsMatchGolden checks that fresh scenario runs match their stored
// golden records.
func TestFreshRunsMatchGolden(t *testing.T) {
	for _, scenarioName := range []string{"new-session", "plan-changed", "rebase-on-new-approval"} {
		t.Run(scenarioName, func(t *testing.T) {
			sc, ok := evals.LookupScenario(scenarioName)
			if !ok {
				t.Fatalf("scenario %q is not registered", scenarioName)
			}
			path := filepath.Join("..", "scenarios", "testdata", "records", scenarioName+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("reading golden record: %v", err)
			}
			var golden evals.Record
			if unmarshalErr := json.Unmarshal(data, &golden); unmarshalErr != nil {
				t.Fatalf("decoding golden record: %v", unmarshalErr)
			}
			goldenJSON, err := json.Marshal(golden)
			if err != nil {
				t.Fatalf("encoding golden record: %v", err)
			}
			result := evals.RunScenario(t, sc, evals.RunConfig{
				Model: "sonnet",
				Quiet: evals.FakeQuiet,
			})
			if !result.Valid {
				t.Fatalf("%s run was invalid: %v", scenarioName, result.InvalidReasons)
			}
			freshJSON, err := json.Marshal(result.Record)
			if err != nil {
				t.Fatalf("encoding fresh record: %v", err)
			}
			if !bytes.Equal(freshJSON, goldenJSON) {
				t.Fatalf("%s differs from golden record\nfresh:  %s\ngolden: %s", scenarioName, freshJSON, goldenJSON)
			}
		})
	}
}
