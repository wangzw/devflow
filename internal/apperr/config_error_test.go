package apperr_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
)

// TestConfigErrorFormatsExactly checks the character-for-character ConfigError format including empty fields.
func TestConfigErrorFormatsExactly(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		key   string
		value string
		extra string
		want  string
	}{
		{"all fields", "train.poll_interval", "0s", "must be positive", "config-error: train.poll_interval (0s): must be positive"},
		{"empty detail", "train.max_targets", "0", "", "config-error: train.max_targets (0): "},
		{"empty value", "github.token", "", "is required", "config-error: github.token (): is required"},
		{"empty key", "", "x", "unknown", "config-error:  (x): unknown"},
		{"all fields empty", "", "", "", "config-error:  (): "},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := apperr.NewConfigError(tc.key, tc.value, tc.extra)
			if e.Code != apperr.ConfigError {
				t.Errorf("Code = %q, want %q", e.Code, apperr.ConfigError)
			}
			if e.Detail != tc.extra {
				t.Errorf("Detail = %q, want %q", e.Detail, tc.extra)
			}
			var err error = e
			if got := err.Error(); got != tc.want {
				t.Errorf("Error() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestConfigErrorParts checks ConfigParts returns key, value and reason for NewConfigError and false for other errors.
func TestConfigErrorParts(t *testing.T) {
	t.Parallel()

	e := apperr.NewConfigError("train.max_targets", "0", "must be positive")
	key, value, reason, ok := e.ConfigParts()
	if !ok || key != "train.max_targets" || value != "0" || reason != "must be positive" {
		t.Errorf("ConfigParts() = (%q, %q, %q, %v), want (train.max_targets, 0, must be positive, true)", key, value, reason, ok)
	}

	wrapped := fmt.Errorf("load config: %w", e)
	var found *apperr.Error
	if !errors.As(wrapped, &found) {
		t.Fatal("errors.As did not find the config error")
	}
	key, value, reason, ok = found.ConfigParts()
	if !ok || key != "train.max_targets" || value != "0" || reason != "must be positive" {
		t.Errorf("wrapped ConfigParts() = (%q, %q, %q, %v), want the original parts", key, value, reason, ok)
	}

	var nilErr *apperr.Error
	others := []struct {
		name string
		err  *apperr.Error
	}{
		{"nil receiver", nilErr},
		{"New with ConfigError code", apperr.New(apperr.ConfigError, "bad value")},
		{"ConfigError literal without parts", &apperr.Error{Code: apperr.ConfigError, Detail: "bad value"}},
		{"other code", apperr.New(apperr.NotFound, "missing")},
	}
	for _, tc := range others {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			key, value, reason, ok := tc.err.ConfigParts()
			if ok || key != "" || value != "" || reason != "" {
				t.Errorf("ConfigParts() = (%q, %q, %q, %v), want empty values and false", key, value, reason, ok)
			}
		})
	}
}

// TestConfigErrorFromNewFallsBackToOrdinaryFormat checks that a ConfigError code created without parts uses ordinary formatting.
func TestConfigErrorFromNewFallsBackToOrdinaryFormat(t *testing.T) {
	t.Parallel()

	e := apperr.New(apperr.ConfigError, "invalid %s", "value")
	if got := e.Error(); got != "config-error: invalid value" {
		t.Errorf("Error() = %q, want config-error: invalid value", got)
	}
	if _, _, _, ok := e.ConfigParts(); ok {
		t.Error("ConfigParts() ok = true, want false")
	}

	empty := apperr.New(apperr.ConfigError, "")
	if got := empty.Error(); got != "config-error" {
		t.Errorf("Error() = %q, want config-error", got)
	}
}

// TestConfigErrorProblemMapping checks that Problem maps a config error to the config-error code, status, title and reason.
func TestConfigErrorProblemMapping(t *testing.T) {
	t.Parallel()

	e := apperr.NewConfigError("train.poll_interval", "0s", "must be positive")
	p := apperr.Problem(e)
	if p.Type != "urn:devflow:config-error" || p.Status != http.StatusInternalServerError || p.Title != "configuration error" || p.Detail != "must be positive" {
		t.Errorf("Problem(config error) = %+v, want config-error 500 configuration error with reason detail", p)
	}
	if p.Cause != nil {
		t.Errorf("Problem(config error).Cause = %v, want nil", p.Cause)
	}

	wrapped := fmt.Errorf("load config: %w", e)
	pwrapped := apperr.Problem(wrapped)
	if pwrapped.Type != p.Type || pwrapped.Status != p.Status || pwrapped.Title != p.Title || pwrapped.Detail != p.Detail {
		t.Errorf("Problem(wrapped config error) = %+v, want %+v", pwrapped, p)
	}

	wire := &apperr.Error{Code: apperr.ConfigError, Detail: e.Error()}
	pwire := apperr.Problem(wire)
	if pwire.Type != "urn:devflow:config-error" || pwire.Status != http.StatusInternalServerError || pwire.Title != "configuration error" ||
		pwire.Detail != "config-error: train.poll_interval (0s): must be positive" {
		t.Errorf("Problem(wire config error) = %+v, want config-error 500 with Error() detail", pwire)
	}
}
