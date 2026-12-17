package host

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func configInternalSetHostname(t *testing.T, name string) {
	t.Helper()
	old := configLocalHostname
	configLocalHostname = func() (string, error) { return name, nil }
	t.Cleanup(func() { configLocalHostname = old })
}

func configInternalRules(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "rules.yaml")
	if err := os.WriteFile(path, []byte("version: 1\n"), 0o644); err != nil {
		t.Fatalf("write rules: %v", err)
	}
	return path
}

func configInternalWrite(t *testing.T, dir, name, listenerAddress string, rules string) string {
	t.Helper()
	content := fmt.Sprintf("reconcile:\n  rules: %s\nhttp:\n  listeners:\n    main:\n      address: %s\n      write-timeout: 5m\n      drain-timeout: 10s\n",
		strconv.Quote(rules), strconv.Quote(listenerAddress))
	path := filepath.Join(dir, name+".yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestConfigListenerAddressForms(t *testing.T) {
	configInternalSetHostname(t, "devbox.example.com")
	dir := t.TempDir()
	rules := configInternalRules(t, dir)
	accepted := []string{
		"0.0.0.0:1",
		"0.0.0.0:65535",
		"[::]:1",
		"[::]:65535",
		"[::1]:1",
		"[::1]:65535",
		"127.0.0.1:1",
		"127.0.0.1:65535",
		"localhost:1",
		"localhost:65535",
		"LOCALHOST.:40700",
		"devbox.example.com:40700",
		"DEVBOX.EXAMPLE.COM.:1",
		"devbox.example.com:65535",
	}
	for i, address := range accepted {
		t.Run("accepted/"+address, func(t *testing.T) {
			path := configInternalWrite(t, dir, fmt.Sprintf("accepted-%d", i), address, rules)
			got, err := LoadConfig(path)
			if err != nil {
				t.Fatalf("LoadConfig(%q): %v", address, err)
			}
			if got.Address != address {
				t.Errorf("Config.Address = %q, want %q", got.Address, address)
			}
		})
	}

	rejected := []string{
		"127.0.0.256:40700",
		"127.0.0.0.1:40700",
		"127.0.0:40700",
		"127.0.0.01:40700",
		"0:40700",
		"127.0.0.256.:40700",
		"not-this-host.example.com:40700",
		"devbox.example.com..:40700",
	}
	for i, address := range rejected {
		t.Run("rejected/"+address, func(t *testing.T) {
			path := configInternalWrite(t, dir, fmt.Sprintf("rejected-%d", i), address, rules)
			_, err := LoadConfig(path)
			if err == nil {
				t.Fatalf("LoadConfig(%q) succeeded, want error", address)
			}
			message := err.Error()
			for _, want := range []string{path, "http.listeners.main.address", address, "IP address", "localhost", "local hostname"} {
				if !strings.Contains(message, want) {
					t.Errorf("error %q does not contain %q", message, want)
				}
			}
		})
	}

	t.Run("bare local hostname", func(t *testing.T) {
		configInternalSetHostname(t, "devbox")
		path := configInternalWrite(t, dir, "bare-hostname", "devbox:40700", rules)
		got, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if got.Address != "devbox:40700" {
			t.Errorf("Config.Address = %q, want devbox:40700", got.Address)
		}
	})
}

// TestConfigLocalHostnameWithUnderscore checks that a local hostname is
// accepted even when it contains an underscore, unless its last label is all digits.
func TestConfigLocalHostnameWithUnderscore(t *testing.T) {
	dir := t.TempDir()
	rules := configInternalRules(t, dir)

	t.Run("accepted", func(t *testing.T) {
		configInternalSetHostname(t, "dev_box")
		for _, address := range []string{"dev_box:40700", "DEV_BOX.:40700"} {
			path := configInternalWrite(t, dir, "underscore-"+strings.ReplaceAll(address, ":", "-"), address, rules)
			got, err := LoadConfig(path)
			if err != nil {
				t.Fatalf("LoadConfig(%q): %v", address, err)
			}
			if got.Address != address {
				t.Errorf("Config.Address = %q, want %q", got.Address, address)
			}
		}
	})

	t.Run("numeric last label rejected", func(t *testing.T) {
		configInternalSetHostname(t, "dev_box.123")
		path := configInternalWrite(t, dir, "numeric-local-hostname", "dev_box.123:40700", rules)
		_, err := LoadConfig(path)
		if err == nil {
			t.Fatal("LoadConfig succeeded, want error")
		}
		for _, want := range []string{"http.listeners.main.address", "dev_box.123:40700", "local hostname"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("underscore on another host rejected", func(t *testing.T) {
		configInternalSetHostname(t, "devbox.example.com")
		path := configInternalWrite(t, dir, "other-underscore", "dev_box.example.com:40700", rules)
		_, err := LoadConfig(path)
		if err == nil {
			t.Fatal("LoadConfig succeeded, want error")
		}
		for _, want := range []string{"http.listeners.main.address", "dev_box.example.com:40700", "local hostname"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
	})
}

func TestConfigAddressPorts(t *testing.T) {
	valid := []string{"127.0.0.1:1", "127.0.0.1:80", "127.0.0.1:65535", "[::1]:1", "[::1]:65535"}
	for _, address := range valid {
		if err := validateConfigAddress(address, "devbox.example.com"); err != nil {
			t.Errorf("validateConfigAddress(%q) error = %v", address, err)
		}
	}
	invalid := []string{
		"127.0.0.1:0",
		"127.0.0.1:65536",
		"127.0.0.1:+40700",
		"127.0.0.1:-1",
		"127.0.0.1:12a",
	}
	for _, address := range invalid {
		t.Run(address, func(t *testing.T) {
			err := validateConfigAddress(address, "devbox.example.com")
			if err == nil {
				t.Fatalf("validateConfigAddress(%q) succeeded, want error", address)
			}
			if !strings.Contains(err.Error(), "port must be an integer from 1 to 65535") {
				t.Errorf("error %q does not carry the port requirement", err)
			}
		})
	}
}
