package host_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/host"
)

// TestConfigPeersDefaultsAndExplicit checks that peers.enabled defaults to
// true when the section is omitted, empty, null or has a null enabled value,
// preserves explicit YAML booleans and accepts the dotted key form.
func TestConfigPeersDefaultsAndExplicit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cases := []struct {
		name string
		body string
		want bool
	}{
		{name: "omitted", body: "", want: true},
		{name: "empty section", body: "peers: {}\n", want: true},
		{name: "null section", body: "peers: null\n", want: true},
		{name: "null enabled", body: "peers:\n  enabled: null\n", want: true},
		{name: "explicit true", body: "peers:\n  enabled: true\n", want: true},
		{name: "explicit false", body: "peers:\n  enabled: false\n", want: false},
		{name: "dotted false", body: "peers.enabled: false\n", want: false},
		{name: "dotted true", body: "peers.enabled: true\n", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rules := configTestRules(t, dir)
			path := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
				fmt.Sprintf("%sreconcile:\n  rules: %s\n", tc.body, configTestQuote(rules)))
			got, err := host.LoadConfig(path)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if got.Peers.Enabled != tc.want {
				t.Errorf("Peers.Enabled = %v, want %v", got.Peers.Enabled, tc.want)
			}
		})
	}
}

// TestConfigPeersZeroValue checks that the Go zero value Config keeps peers off,
// independently of the loaded-config default.
func TestConfigPeersZeroValue(t *testing.T) {
	var cfg host.Config
	if cfg.Peers.Enabled {
		t.Error("Config{}.Peers.Enabled = true, want false")
	}
}

// TestConfigPeersCombinationsWithTrainAndObserve checks that peers.enabled is
// independent of train.enabled and observe.enabled while the existing
// observe-requires-train validation stays in effect.
func TestConfigPeersCombinationsWithTrainAndObserve(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cases := []struct {
		name    string
		body    string
		peers   bool
		train   bool
		observe bool
		wantErr []string
	}{
		{name: "all defaults", body: "", peers: true, train: true, observe: true},
		{
			name:    "peers enabled with train and observe disabled",
			body:    "train:\n  enabled: false\nobserve:\n  enabled: false\n",
			peers:   true,
			train:   false,
			observe: false,
		},
		{
			name:    "peers disabled with train and observe defaults",
			body:    "peers:\n  enabled: false\n",
			peers:   false,
			train:   true,
			observe: true,
		},
		{
			name:    "all explicitly disabled",
			body:    "peers:\n  enabled: false\ntrain:\n  enabled: false\nobserve:\n  enabled: false\n",
			peers:   false,
			train:   false,
			observe: false,
		},
		{
			name:    "peers enabled with only observe disabled",
			body:    "observe:\n  enabled: false\n",
			peers:   true,
			train:   true,
			observe: false,
		},
		{
			name:    "peers disabled with observe dependency error",
			body:    "peers:\n  enabled: false\ntrain:\n  enabled: false\n",
			wantErr: []string{"observe.enabled", "requires train.enabled=true"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rules := configTestRules(t, dir)
			path := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
				fmt.Sprintf("%sreconcile:\n  rules: %s\n", tc.body, configTestQuote(rules)))
			got, err := host.LoadConfig(path)
			if len(tc.wantErr) > 0 {
				configTestAssertError(t, err, path, tc.wantErr...)
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if got.Peers.Enabled != tc.peers || got.TrainEnabled != tc.train || got.Observe.Enabled != tc.observe {
				t.Errorf("loaded peers=%v train=%v observe=%v, want %v/%v/%v",
					got.Peers.Enabled, got.TrainEnabled, got.Observe.Enabled, tc.peers, tc.train, tc.observe)
			}
		})
	}
}

// TestConfigPeersValidationErrors checks that wrong types, unknown keys and
// section mapping errors reject the configuration with the key and value.
func TestConfigPeersValidationErrors(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cases := []struct {
		name   string
		body   string
		wants  []string
		forbid []string
	}{
		{
			name:  "string enabled",
			body:  "peers:\n  enabled: yes\n",
			wants: []string{`key "peers.enabled"`, `"yes"`, "has the wrong type", "must be true or false"},
		},
		{
			name:  "number enabled",
			body:  "peers:\n  enabled: 1\n",
			wants: []string{`key "peers.enabled"`, "1", "has the wrong type", "must be true or false"},
		},
		{
			name:  "list enabled",
			body:  "peers:\n  enabled: [false]\n",
			wants: []string{`key "peers.enabled"`, "[false]", "has the wrong type", "must be true or false"},
		},
		{
			name:  "unknown topic key",
			body:  "peers:\n  topic: devflow-0123456789abcdef\n",
			wants: []string{"peers.topic", `"devflow-0123456789abcdef"`, "unknown key"},
		},
		{
			name:  "unknown foo key",
			body:  "peers:\n  foo: 1\n",
			wants: []string{"peers.foo", "1", "unknown key"},
		},
		{
			name:   "section scalar",
			body:   "peers: x\n",
			wants:  []string{"peers", `"x"`, "must be a mapping"},
			forbid: []string{"unknown key"},
		},
		{
			name:   "section list",
			body:   "peers: []\n",
			wants:  []string{"peers", "[]", "must be a mapping"},
			forbid: []string{"unknown key"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rules := configTestRules(t, dir)
			path := configTestWriteFile(t, filepath.Join(dir, "config.yaml"),
				fmt.Sprintf("%sreconcile:\n  rules: %s\n", tc.body, configTestQuote(rules)))
			_, err := host.LoadConfig(path)
			configTestAssertError(t, err, path, tc.wants...)
			if err != nil {
				for _, forbidden := range tc.forbid {
					if strings.Contains(err.Error(), forbidden) {
						t.Errorf("error %q contains forbidden %q", err, forbidden)
					}
				}
			}
		})
	}
}

// TestConfigPeersDoesNotWriteDataDir checks that LoadConfig neither creates the
// configured data directory nor the peers.topic file.
func TestConfigPeersDoesNotWriteDataDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base := t.TempDir()
	dir := filepath.Join(base, "config")
	rules := configTestRules(t, dir)
	dataDir := filepath.Join(base, "data")
	path := configTestWriteFile(t, filepath.Join(dir, "config.yaml"), fmt.Sprintf(`host:
  data-dir: %s
peers:
  enabled: true
reconcile:
  rules: %s
`, configTestQuote(dataDir), configTestQuote(rules)))

	got, err := host.LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !got.Peers.Enabled {
		t.Error("Peers.Enabled = false, want true")
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Errorf("LoadConfig created data directory %s: %v", dataDir, err)
	}
	topic := filepath.Join(dataDir, "peers.topic")
	if _, err := os.Stat(topic); !os.IsNotExist(err) {
		t.Errorf("LoadConfig created %s: %v", topic, err)
	}
}
