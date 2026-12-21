// Package observe provides the read-only observation surface for train state
// and runtime metrics.
package observe

import (
	"strconv"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/clock"
)

const (
	minPageSize = 1
	maxPageSize = 1000

	minReportWindow = time.Hour
	maxReportWindow = 696 * time.Hour

	defaultPageSize       = 200
	defaultReportWindow   = 24 * time.Hour
	defaultMetricsTimeout = 2 * time.Second
)

// Options configures the observe module. Enabled must be true when the module
// is constructed; zero values for PageSize, ReportWindow and MetricsTimeout
// use the defaults.
type Options struct {
	// Enabled turns on the observe module and its JSON routes.
	Enabled bool
	// PageSize is the maximum number of events in one change page.
	PageSize int
	// ReportWindow is the default report window when since is omitted.
	ReportWindow time.Duration
	// Metrics turns on the metrics endpoint, collection and OTel callbacks.
	Metrics bool
	// MetricsTimeout bounds one train read during metrics collection.
	MetricsTimeout time.Duration
	// Clock supplies time; nil uses clock.Real().
	Clock clock.Clock
}

type config struct {
	Enabled        bool
	PageSize       int
	ReportWindow   time.Duration
	Metrics        bool
	MetricsTimeout time.Duration
}

func defaultConfig() config {
	return config{
		PageSize:       defaultPageSize,
		ReportWindow:   defaultReportWindow,
		MetricsTimeout: defaultMetricsTimeout,
	}
}

func configFromOptions(o Options) (config, error) {
	cfg := defaultConfig()
	cfg.Enabled = o.Enabled
	if o.PageSize != 0 {
		cfg.PageSize = o.PageSize
	}
	if o.ReportWindow != 0 {
		cfg.ReportWindow = o.ReportWindow
	}
	if o.MetricsTimeout != 0 {
		cfg.MetricsTimeout = o.MetricsTimeout
	}
	cfg.Metrics = o.Metrics
	if !cfg.Enabled {
		return config{}, apperr.New(apperr.InvalidArgument, "observe.enabled must be true")
	}
	if err := cfg.validate(); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func (c config) validate() error {
	if c.PageSize < minPageSize || c.PageSize > maxPageSize {
		return apperr.New(
			apperr.InvalidArgument,
			"observe.page-size: invalid value %s, must be an integer between %d and %d",
			strconv.Itoa(c.PageSize), minPageSize, maxPageSize,
		)
	}
	if c.ReportWindow < minReportWindow || c.ReportWindow > maxReportWindow {
		return apperr.New(
			apperr.InvalidArgument,
			"observe.report-window: invalid value %s, must be between 1h and 696h",
			c.ReportWindow.String(),
		)
	}
	if c.MetricsTimeout <= 0 {
		return apperr.New(
			apperr.InvalidArgument,
			"observe.metrics-timeout: invalid value %s, must be greater than zero",
			c.MetricsTimeout.String(),
		)
	}
	return nil
}
