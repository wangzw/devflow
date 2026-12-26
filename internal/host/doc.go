// Package host runs the devflow service: it parses the command line, loads and
// validates configuration, enforces a single instance per data directory, and
// assembles and runs the other modules.
//
// The configuration file is one YAML document. In addition to the host,
// external, reconcile, notify, telemetry, http and log sections, it may set
// host.backup-keep (default 5, minimum 1) and an optional train section.
// train accepts the global boolean enabled (default true), allowed-targets,
// max-targets, train-capacity, poll-interval, failure-timeout,
// submit-window-timeout, max-concurrent-jobs, self-hosted-labels,
// history-retention, event-retention, cleanup-interval and projects. Train settings are parsed and validated even
// when enabled is false. train.enabled controls host runtime module assembly:
// when false, DefaultModules omits the train module, so no train Manager,
// routes, MCP tools, event source, background GitHub work or stop drain
// exists. Migration and fingerprint handling stay dormant when the database
// already records shipped train migrations: checks, fingerprinting and
// pending shipped migrations still run while the recorded train schema and
// rows are preserved; a fresh or baseline-only database with train.enabled
// false stays on the pre-train baseline without train tables or migration
// rows. When true, the train module serves every registered project.
// train.projects maps an owner/repo project name to a mapping that
// overrides the same keys except projects; enabled is global only and a
// project-level enabled is rejected as an unknown key. keys match registered
// project names case-insensitively. The train section does not accept
// default-target, github.* or observe.*: the effective default target is always
// the registered project target branch, and Config.EffectiveTrainConfig
// resolves the per-project configuration.
//
// DefaultModules always assembles speed's changelog.db module between ledger
// and notify, regardless of the peers, train, observe, metrics or retention
// settings. changelog.db uses speed's own defaults (poll-interval 1s,
// retire-every 1h); devflow adds no changelog configuration key and writes no
// changelog section in the generated runtime configuration document.
//
// observe.enabled also defaults to true in a loaded config and requires
// train.enabled=true: an effective observe enabled with train disabled is a
// configuration error telling the operator to set observe.enabled: false.
//
// peers.enabled defaults to true in a loaded config and explicitly false
// omits the peers runtime module; a zero Config value keeps peers, train and
// observe false. The host records <data-dir>/peers.topic as an allowed data
// directory file owned by the peers module, but it never validates, creates,
// backs up, migrates or fingerprints it.
//
// `devflow migrate --config FILE` applies all declared module migrations
// offline under the same data directory lock as serve, without opening an HTTP
// listener or reading GitHub credentials. Because migrate uses DefaultModules,
// train migrations apply when train.enabled is true; a fresh or baseline-only
// database with train.enabled false keeps the baseline fingerprint without
// train tables or migration rows. When the database already records shipped
// train migrations, disabling train keeps the train schema dormant: migration
// checks and fingerprinting accept the recorded migrations, pending shipped
// train migrations apply, the fingerprint stays stable without backup churn,
// and train tables and rows are never dropped automatically. Enabling train on
// an existing baseline database changes the fingerprint and takes a safety
// backup before applying train migrations. Before schema changes, both serve
// and migrate take a safety snapshot in <data-dir>/backups/state-<UTC>.db when
// the existing database's schema fingerprint is missing or differs, and record
// the migrations' fingerprint in <data-dir>/schema.fingerprint after success.
// The backup is a migration safety snapshot, not a general ledger backup.
package host
