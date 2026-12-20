package train

import (
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/problem"
)

// ModuleName is the module name in the speed registry.
const ModuleName = "train"

const (
	defaultMaxTargets       = 64
	maxTargetsLimit         = 1000
	defaultTrainCapacity    = 8
	defaultPollInterval     = 20 * time.Second
	defaultFailureTimeout   = 30 * time.Minute
	defaultHistoryRetention = 90 * 24 * time.Hour
	defaultEventRetention   = 90 * 24 * time.Hour
	defaultCleanupInterval  = time.Hour
	minRetention            = 30 * 24 * time.Hour
	minCleanupInterval      = time.Minute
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
		MaxTargets:       defaultMaxTargets,
		TrainCapacity:    defaultTrainCapacity,
		PollInterval:     defaultPollInterval,
		FailureTimeout:   defaultFailureTimeout,
		HistoryRetention: defaultHistoryRetention,
		EventRetention:   defaultEventRetention,
		CleanupInterval:  defaultCleanupInterval,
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
		return &problem.ConfigError{
			Key:    "train.default-target",
			Value:  normalized.DefaultTarget,
			Detail: "must be non-empty",
		}
	}
	if err := validateAllowedTargets(normalized.AllowedTargets); err != nil {
		return err
	}
	if !targetAllowed(normalized.AllowedTargets, normalized.DefaultTarget) {
		return &problem.ConfigError{
			Key:    "train.default-target",
			Value:  normalized.DefaultTarget,
			Detail: "must match allowed-targets",
		}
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
			return &problem.ConfigError{
				Key:    "train.allowed-targets",
				Value:  pattern,
				Detail: "pattern must be non-empty",
			}
		}
		if _, err := path.Match(pattern, ""); err != nil {
			return &problem.ConfigError{
				Key:    "train.allowed-targets",
				Value:  pattern,
				Detail: "pattern is not a valid path.Match pattern",
			}
		}
	}
	return nil
}

func validateConfigValues(c Config) error {
	if c.MaxTargets < 1 || c.MaxTargets > maxTargetsLimit {
		return &problem.ConfigError{
			Key:    "train.max-targets",
			Value:  strconv.Itoa(c.MaxTargets),
			Detail: "must be between 1 and 1000",
		}
	}
	if c.TrainCapacity < 1 {
		return &problem.ConfigError{
			Key:    "train.train-capacity",
			Value:  strconv.Itoa(c.TrainCapacity),
			Detail: "must be at least 1",
		}
	}
	if c.PollInterval <= 0 {
		return &problem.ConfigError{
			Key:    "train.poll-interval",
			Value:  c.PollInterval.String(),
			Detail: "must be greater than 0",
		}
	}
	if c.FailureTimeout <= 0 {
		return &problem.ConfigError{
			Key:    "train.failure-timeout",
			Value:  c.FailureTimeout.String(),
			Detail: "must be greater than 0",
		}
	}
	if c.MaxConcurrentJobs != nil && *c.MaxConcurrentJobs < 1 {
		return &problem.ConfigError{
			Key:    "train.max-concurrent-jobs",
			Value:  strconv.Itoa(*c.MaxConcurrentJobs),
			Detail: "must be at least 1",
		}
	}
	seenLabels := make(map[string]struct{}, len(c.SelfHostedLabels))
	for _, label := range c.SelfHostedLabels {
		if strings.TrimSpace(label) == "" {
			return &problem.ConfigError{
				Key:    "train.self-hosted-labels",
				Value:  label,
				Detail: "labels must be non-empty",
			}
		}
		if strings.EqualFold(strings.TrimSpace(label), "hosted") {
			return &problem.ConfigError{
				Key:    "train.self-hosted-labels",
				Value:  label,
				Detail: "must not contain the hosted pool",
			}
		}
		if _, duplicate := seenLabels[label]; duplicate {
			return &problem.ConfigError{
				Key:    "train.self-hosted-labels",
				Value:  label,
				Detail: "labels must be unique",
			}
		}
		seenLabels[label] = struct{}{}
	}
	if c.HistoryRetention < minRetention {
		return &problem.ConfigError{
			Key:    "train.history-retention",
			Value:  c.HistoryRetention.String(),
			Detail: "must be at least 720h",
		}
	}
	if c.EventRetention < minRetention {
		return &problem.ConfigError{
			Key:    "train.event-retention",
			Value:  c.EventRetention.String(),
			Detail: "must be at least 720h",
		}
	}
	if c.CleanupInterval < minCleanupInterval {
		return &problem.ConfigError{
			Key:    "train.cleanup-interval",
			Value:  c.CleanupInterval.String(),
			Detail: "must be at least 1m",
		}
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
