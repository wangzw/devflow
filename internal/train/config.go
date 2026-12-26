package train

import (
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
)

// ModuleName is the module name in the speed registry.
const ModuleName = "train"

const (
	defaultMaxTargets          = 64
	maxTargetsLimit            = 1000
	defaultTrainCapacity       = 8
	defaultPollInterval        = 20 * time.Second
	defaultFailureTimeout      = 30 * time.Minute
	defaultSubmitWindowTimeout = 5 * time.Minute
	defaultHistoryRetention    = 90 * 24 * time.Hour
	defaultEventRetention      = 90 * 24 * time.Hour
	defaultCleanupInterval     = time.Hour
	minRetention               = 30 * 24 * time.Hour
	minCleanupInterval         = time.Minute
)

// Config is the effective train configuration for one project.
type Config struct {
	// DefaultTarget is the target branch used when a target is omitted.
	DefaultTarget string
	// AllowedTargets are the branch name patterns accepted as targets.
	AllowedTargets []string
	// MaxTargets limits the number of registered target records.
	MaxTargets int
	// TrainCapacity limits the number of open segments per target.
	TrainCapacity int
	// PollInterval is the interval between GitHub polls.
	PollInterval time.Duration
	// FailureTimeout is how long a failed segment waits for an action.
	FailureTimeout time.Duration
	// SubmitWindowTimeout is the time limit of a held submit window.
	SubmitWindowTimeout time.Duration
	// MaxConcurrentJobs limits GitHub-hosted jobs; nil means no limit.
	MaxConcurrentJobs *int
	// SelfHostedLabels names the self-hosted runner labels to discover; empty disables discovery.
	SelfHostedLabels []string
	// HistoryRetention is the retention period for finished segment history.
	HistoryRetention time.Duration
	// EventRetention is the retention period for events.
	EventRetention time.Duration
	// CleanupInterval is the interval between retention cleanup runs.
	CleanupInterval time.Duration
}

// DefaultConfig returns the default train configuration.
func DefaultConfig() Config {
	return Config{
		MaxTargets:          defaultMaxTargets,
		TrainCapacity:       defaultTrainCapacity,
		PollInterval:        defaultPollInterval,
		FailureTimeout:      defaultFailureTimeout,
		SubmitWindowTimeout: defaultSubmitWindowTimeout,
		HistoryRetention:    defaultHistoryRetention,
		EventRetention:      defaultEventRetention,
		CleanupInterval:     defaultCleanupInterval,
	}
}

// Normalize returns a copy of the configuration with isolated slices and
// pointer values. AllowedTargets defaults to the default target when no
// patterns are configured and the default target is non-empty.
func (c Config) Normalize() Config {
	if len(c.AllowedTargets) == 0 && c.DefaultTarget != "" {
		c.AllowedTargets = []string{c.DefaultTarget}
	} else if c.AllowedTargets != nil {
		c.AllowedTargets = append([]string(nil), c.AllowedTargets...)
	}
	if c.SelfHostedLabels != nil {
		c.SelfHostedLabels = append([]string(nil), c.SelfHostedLabels...)
	}
	c.MaxConcurrentJobs = cloneInt(c.MaxConcurrentJobs)
	return c
}

// ValidateValues checks the configuration values without requiring or matching
// a default target.
func (c Config) ValidateValues() error {
	if err := validateAllowedTargets(c.AllowedTargets); err != nil {
		return err
	}
	return validateConfigValues(c)
}

// Validate normalizes the configuration, requires a non-empty default target
// matching the allowed targets, and validates every value.
func (c Config) Validate() error {
	normalized := c.Normalize()
	if strings.TrimSpace(normalized.DefaultTarget) == "" {
		return apperr.NewConfigError("train.default-target", normalized.DefaultTarget, "must be non-empty")
	}
	if err := validateAllowedTargets(normalized.AllowedTargets); err != nil {
		return err
	}
	if !targetAllowed(normalized.AllowedTargets, normalized.DefaultTarget) {
		return apperr.NewConfigError("train.default-target", normalized.DefaultTarget, "must match allowed-targets")
	}
	return validateConfigValues(normalized)
}

// AllowsTarget reports whether the target matches one of the allowed target
// patterns. The pattern "*" matches every target; malformed stored patterns do
// not match.
func (c Config) AllowsTarget(target string) bool {
	return targetAllowed(c.AllowedTargets, target)
}

func validateAllowedTargets(patterns []string) error {
	for _, pattern := range patterns {
		if pattern == "" {
			return apperr.NewConfigError("train.allowed-targets", pattern, "pattern must be non-empty")
		}
		if _, err := path.Match(pattern, ""); err != nil {
			return apperr.NewConfigError("train.allowed-targets", pattern, "pattern is not a valid path.Match pattern")
		}
	}
	return nil
}

func validateConfigValues(c Config) error {
	if c.MaxTargets < 1 || c.MaxTargets > maxTargetsLimit {
		return apperr.NewConfigError("train.max-targets", strconv.Itoa(c.MaxTargets), "must be between 1 and 1000")
	}
	if c.TrainCapacity < 1 {
		return apperr.NewConfigError("train.train-capacity", strconv.Itoa(c.TrainCapacity), "must be at least 1")
	}
	if c.PollInterval <= 0 {
		return apperr.NewConfigError("train.poll-interval", c.PollInterval.String(), "must be greater than 0")
	}
	if c.FailureTimeout <= 0 {
		return apperr.NewConfigError("train.failure-timeout", c.FailureTimeout.String(), "must be greater than 0")
	}
	if c.SubmitWindowTimeout <= 0 {
		return apperr.NewConfigError("train.submit-window-timeout", c.SubmitWindowTimeout.String(), "must be greater than 0")
	}
	if c.MaxConcurrentJobs != nil && *c.MaxConcurrentJobs < 1 {
		return apperr.NewConfigError("train.max-concurrent-jobs", strconv.Itoa(*c.MaxConcurrentJobs), "must be at least 1")
	}
	seenLabels := make(map[string]struct{}, len(c.SelfHostedLabels))
	for _, label := range c.SelfHostedLabels {
		if strings.TrimSpace(label) == "" {
			return apperr.NewConfigError("train.self-hosted-labels", label, "labels must be non-empty")
		}
		if strings.EqualFold(strings.TrimSpace(label), "hosted") {
			return apperr.NewConfigError("train.self-hosted-labels", label, "must not contain the hosted pool")
		}
		if _, duplicate := seenLabels[label]; duplicate {
			return apperr.NewConfigError("train.self-hosted-labels", label, "labels must be unique")
		}
		seenLabels[label] = struct{}{}
	}
	if c.HistoryRetention < minRetention {
		return apperr.NewConfigError("train.history-retention", c.HistoryRetention.String(), "must be at least 720h")
	}
	if c.EventRetention < minRetention {
		return apperr.NewConfigError("train.event-retention", c.EventRetention.String(), "must be at least 720h")
	}
	if c.CleanupInterval < minCleanupInterval {
		return apperr.NewConfigError("train.cleanup-interval", c.CleanupInterval.String(), "must be at least 1m")
	}
	return nil
}

func targetAllowed(patterns []string, target string) bool {
	for _, pattern := range patterns {
		if pattern == "*" {
			return true
		}
		if matched, err := path.Match(pattern, target); err == nil && matched {
			return true
		}
	}
	return false
}

func cloneInt(v *int) *int {
	if v == nil {
		return nil
	}
	copied := *v
	return &copied
}
