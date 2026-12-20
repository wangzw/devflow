// Package host runs the devflow service: it parses the command line, loads and
// validates configuration, enforces a single instance per data directory, and
// assembles and runs the other modules.
//
// The configuration file is one YAML document. In addition to the host,
// external, reconcile, notify, telemetry, http and log sections, it may set
// host.backup-keep (default 5, minimum 1) and an optional train section.
// train accepts allowed-targets, max-targets, train-capacity, poll-interval,
// failure-timeout, max-concurrent-jobs, self-hosted-labels, history-retention,
// event-retention, cleanup-interval and projects. train.projects maps an
// owner/repo project name to a mapping that overrides the same keys except
// projects; keys match registered project names case-insensitively. The train
// section does not accept default-target, github.* or observe.*: the effective
// default target is always the registered project target branch, and
// Config.EffectiveTrainConfig resolves the per-project configuration.
//
// `devflow migrate --config FILE` applies all declared module migrations
// offline under the same data directory lock as serve, without opening an HTTP
// listener or reading GitHub credentials. Before schema changes, both serve and
// migrate take a safety snapshot in <data-dir>/backups/state-<UTC>.db when the
// existing database's schema fingerprint is missing or differs, and record the
// migrations' fingerprint in <data-dir>/schema.fingerprint after success. The
// backup is a migration safety snapshot, not a general ledger backup.
package host
