package observe

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

func requireObserveAppErr(t *testing.T, err error, wantCodes ...apperr.Code) *apperr.Error {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want *apperr.Error")
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr == nil {
		t.Fatalf("error type = %T, want *apperr.Error", err)
	}
	if len(wantCodes) > 0 {
		matched := false
		for _, code := range wantCodes {
			if appErr.Code == code {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("error code = %q, want one of %v", appErr.Code, wantCodes)
		}
	}
	return appErr
}

// TestObserveOptionsDefaultsAndValidation checks the observe options defaults,
// the enabled requirement, valid boundaries, and rejected values.
func TestObserveOptionsDefaultsAndValidation(t *testing.T) {
	t.Parallel()

	_, err := configFromOptions(Options{})
	requireObserveAppErr(t, err, apperr.InvalidArgument)
	if !strings.Contains(err.Error(), "observe.enabled must be true") {
		t.Errorf("error = %v, want observe.enabled must be true", err)
	}

	_, err = configFromOptions(Options{Metrics: true})
	requireObserveAppErr(t, err, apperr.InvalidArgument)

	cfg, err := configFromOptions(Options{Enabled: true})
	if err != nil {
		t.Fatalf("configFromOptions(Enabled=true) error = %v", err)
	}
	wantDefaults := config{
		Enabled:        true,
		PageSize:       200,
		ReportWindow:   24 * time.Hour,
		Metrics:        false,
		MetricsTimeout: 2 * time.Second,
	}
	if !reflect.DeepEqual(cfg, wantDefaults) {
		t.Errorf("defaults = %+v, want %+v", cfg, wantDefaults)
	}

	cfg, err = configFromOptions(Options{Enabled: true, Metrics: true})
	if err != nil {
		t.Fatalf("configFromOptions(Enabled=true, Metrics=true) error = %v", err)
	}
	if !cfg.Metrics {
		t.Error("Metrics = false, want true")
	}

	cfg, err = configFromOptions(Options{Enabled: true, Metrics: false})
	if err != nil {
		t.Fatalf("configFromOptions(Enabled=true, Metrics=false) error = %v", err)
	}
	if cfg.Metrics {
		t.Error("Metrics = true, want false")
	}

	valid := []Options{
		{Enabled: true, PageSize: 1, ReportWindow: time.Hour, MetricsTimeout: time.Nanosecond},
		{Enabled: true, PageSize: 1000, ReportWindow: maxReportWindow, MetricsTimeout: time.Second},
	}
	for index, options := range valid {
		if _, err := configFromOptions(options); err != nil {
			t.Errorf("valid[%d] configFromOptions() error = %v", index, err)
		}
	}

	cases := []struct {
		name     string
		options  Options
		wantText string
	}{
		{
			name:     "page size negative",
			options:  Options{Enabled: true, PageSize: -1},
			wantText: "observe.page-size",
		},
		{
			name:     "page size over maximum",
			options:  Options{Enabled: true, PageSize: 1001},
			wantText: "observe.page-size",
		},
		{
			name:     "report window below minimum",
			options:  Options{Enabled: true, ReportWindow: minReportWindow - time.Nanosecond},
			wantText: "observe.report-window",
		},
		{
			name:     "report window above maximum",
			options:  Options{Enabled: true, ReportWindow: maxReportWindow + time.Nanosecond},
			wantText: "observe.report-window",
		},
		{
			name:     "metrics timeout negative",
			options:  Options{Enabled: true, MetricsTimeout: -time.Second},
			wantText: "observe.metrics-timeout",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := configFromOptions(tc.options)
			requireObserveAppErr(t, err, apperr.InvalidArgument, apperr.Internal)
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error = %v, want detail containing %q", err, tc.wantText)
			}
		})
	}
}
