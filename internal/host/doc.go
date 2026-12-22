// Package host runs the devflow service: it parses the command line, loads and
// validates configuration, enforces a single instance per data directory, and
// assembles and runs the other modules.
//
// The configuration file is one YAML document. In addition to the host,
// external, reconcile, notify, telemetry, http and log sections, it may set
// host.backup-keep (default 5, minimum 1) and an optional train section.
// train accepts the global boolean enabled (default true), allowed-targets,
// max-targets, train-capacity, poll-interval, failure-timeout,
// max-concurrent-jobs, self-hosted-labels, history-retention, event-retention,
// cleanup-interval and projects. Train settings are parsed and validated even
// when enabled is false. train.enabled controls host module assembly: when
// false, DefaultModules omits the train module, so no train Manager, routes,
// MCP tools, event source, migrations, schema fingerprint contribution,
// background GitHub work or stop drain exists and devflow behaves as before
// train integration; when true, the train module serves every registered
// project. train.projects maps an owner/repo project name to a mapping that
// overrides the same keys except projects; enabled is global only and a
// project-level enabled is rejected as an unknown key. keys match registered
// project names case-insensitively. The train section does not accept
// default-target, github.* or observe.*: the effective default target is always
// the registered project target branch, and Config.EffectiveTrainConfig
// resolves the per-project configuration.
//
// observe.enabled also defaults to true in a loaded config and requires
// train.enabled=true: an effective observe enabled with train disabled is a
// configuration error telling the operator to set observe.enabled: false. A
// zero Config value keeps both switches false.
//
// `devflow migrate --config FILE` applies all declared module migrations
// offline under the same data directory lock as serve, without opening an HTTP
// listener or reading GitHub credentials. Because migrate uses DefaultModules,
// train migration declarations and fingerprint contributions follow
// train.enabled: disabled migration leaves no train tables or migrations rows
// and keeps the baseline fingerprint, while enabling on an existing database
// changes the fingerprint and takes a safety backup before applying train
// migrations. Enabling train on a data directory is one-way in this version:
// disabling it afterwards makes the conservative migration check report the
// recorded train migrations as unknown without altering the database; train
// tables are never dropped automatically. Before schema changes, both serve
// and migrate take a safety snapshot in <data-dir>/backups/state-<UTC>.db when
// the existing database's schema fingerprint is missing or differs, and record
// the migrations' fingerprint in <data-dir>/schema.fingerprint after success.
// The backup is a migration safety snapshot, not a general ledger backup.
package host
