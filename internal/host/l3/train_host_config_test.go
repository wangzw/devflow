// Legacy merge-train state exclusion coverage for devflow migrate and startup
// against a configured SandboxRepo project.

package l3

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/train"
)

const (
	trainHostLegacyStateSentinel = "legacy-merge-train-state-not-imported-460"
	trainHostLegacyProject       = "example/project"
)

var trainHostLegacyTableNames = []string{
	"targets",
	"segments",
	"runs",
	"check_runs",
	"failures",
	"actions",
	"events",
}

// trainHostSeedLegacyMergeTrainState creates the old merge-train state schema
// in the configured SandboxRepo project's .merge-train directory with one
// sentinel row per table.
func trainHostSeedLegacyMergeTrainState(t *testing.T, repo *sandbox.Repo) string {
	t.Helper()
	legacyDir := filepath.Join(repo.Path(), ".merge-train")
	dbPath := filepath.Join(legacyDir, "state.db")
	repo.Edit(repo.Path(), func() {
		if err := os.MkdirAll(legacyDir, 0o700); err != nil {
			t.Fatalf("create legacy state directory %s: %v", legacyDir, err)
		}
		wi445InitSQLite(t, dbPath,
			`CREATE TABLE targets (
				repo TEXT NOT NULL,
				target TEXT NOT NULL,
				target_head TEXT NOT NULL DEFAULT '',
				next_base TEXT NOT NULL DEFAULT '',
				last_landed_head TEXT NOT NULL DEFAULT '',
				last_cursor INTEGER NOT NULL DEFAULT 0,
				observed_at DATETIME,
				invalid_at DATETIME,
				broken_at DATETIME,
				broken_head TEXT NOT NULL DEFAULT '',
				broken_detail TEXT NOT NULL DEFAULT '',
				broken_last_passed TEXT NOT NULL DEFAULT '',
				fix_segment_id INTEGER,
				paused BOOLEAN NOT NULL DEFAULT 0,
				paused_since DATETIME,
				paused_reason TEXT NOT NULL DEFAULT '',
				updated DATETIME NOT NULL,
				cleaned_event_id INTEGER NOT NULL DEFAULT 0,
				CONSTRAINT targets_repo_target_key UNIQUE (repo, target)
			)`,
			`INSERT INTO targets (repo, target, target_head, next_base, last_landed_head, last_cursor, broken_detail, paused, paused_reason, updated, cleaned_event_id)
				VALUES ('`+trainHostLegacyProject+`', 'main', 'legacy-head-`+trainHostLegacyStateSentinel+`', 'legacy-base-`+trainHostLegacyStateSentinel+`',
					'legacy-landed-`+trainHostLegacyStateSentinel+`', 1, '`+trainHostLegacyStateSentinel+`', 1,
					'`+trainHostLegacyStateSentinel+`', '2026-01-01T00:00:00Z', 1)`,
			`CREATE TABLE segments (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				repo TEXT NOT NULL,
				target TEXT NOT NULL,
				branch TEXT NOT NULL,
				kind TEXT NOT NULL,
				base TEXT NOT NULL,
				head TEXT NOT NULL,
				tag TEXT NOT NULL DEFAULT '',
				requested_by TEXT NOT NULL,
				state TEXT NOT NULL,
				check_pr INTEGER,
				accepted_at DATETIME NOT NULL,
				ended DATETIME,
				why TEXT NOT NULL DEFAULT '',
				accepted_failure BOOLEAN NOT NULL DEFAULT 0,
				accept_reason TEXT NOT NULL DEFAULT '',
				failed_at DATETIME,
				diff_files TEXT NOT NULL DEFAULT '',
				check_wait_count INTEGER NOT NULL DEFAULT 0,
				check_wait_names TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE UNIQUE INDEX idx_segments_repo_branch_open ON segments (repo, branch) WHERE ended IS NULL`,
			`INSERT INTO segments (id, repo, target, branch, kind, base, head, tag, requested_by, state, accepted_at, ended, why)
				VALUES (41, '`+trainHostLegacyProject+`', 'main', 'legacy/segment', 'segment',
					'`+trainHostLegacyStateSentinel+`', '`+trainHostLegacyStateSentinel+`', '`+trainHostLegacyStateSentinel+`',
					'`+trainHostLegacyStateSentinel+`', 'landed', '2026-01-01T00:00:00Z', '2026-01-01T00:01:00Z', '`+trainHostLegacyStateSentinel+`')`,
			`CREATE TABLE runs (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				segment_id INTEGER NOT NULL,
				github_run_id INTEGER NOT NULL,
				run_attempt INTEGER NOT NULL DEFAULT 1,
				url TEXT NOT NULL DEFAULT '',
				started DATETIME,
				ended DATETIME,
				verdict TEXT NOT NULL DEFAULT '',
				demand_json TEXT NOT NULL DEFAULT '',
				conclusion TEXT NOT NULL DEFAULT '',
				failed_jobs TEXT NOT NULL DEFAULT '',
				failed_tests TEXT NOT NULL DEFAULT '',
				CONSTRAINT runs_github_run_attempt_key UNIQUE (github_run_id, run_attempt),
				CONSTRAINT runs_segment_id_fkey FOREIGN KEY (segment_id) REFERENCES segments (id) ON DELETE CASCADE
			)`,
			`INSERT INTO runs (id, segment_id, github_run_id, run_attempt, url, verdict, conclusion, failed_jobs, failed_tests)
				VALUES (51, 41, 9001, 1, 'https://example.invalid/`+trainHostLegacyStateSentinel+`',
					'`+trainHostLegacyStateSentinel+`', 'success', '`+trainHostLegacyStateSentinel+`', '`+trainHostLegacyStateSentinel+`')`,
			`CREATE TABLE check_runs (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				run_id INTEGER,
				segment_id INTEGER NOT NULL,
				check_run_id INTEGER NOT NULL,
				name TEXT NOT NULL,
				app_id INTEGER NOT NULL DEFAULT 0,
				conclusion TEXT NOT NULL DEFAULT '',
				state TEXT NOT NULL DEFAULT '',
				started DATETIME,
				completed DATETIME,
				CONSTRAINT check_runs_check_run_key UNIQUE (check_run_id),
				CONSTRAINT check_runs_run_check_key UNIQUE (run_id, check_run_id),
				CONSTRAINT check_runs_run_id_fkey FOREIGN KEY (run_id) REFERENCES runs (id) ON DELETE CASCADE,
				CONSTRAINT check_runs_segment_id_fkey FOREIGN KEY (segment_id) REFERENCES segments (id) ON DELETE CASCADE
			)`,
			`INSERT INTO check_runs (id, run_id, segment_id, check_run_id, name, app_id, conclusion, state)
				VALUES (61, 51, 41, 7001, '`+trainHostLegacyStateSentinel+`', 1, '`+trainHostLegacyStateSentinel+`', 'completed')`,
			`CREATE TABLE failures (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				segment_id INTEGER NOT NULL,
				run_id INTEGER,
				source TEXT NOT NULL,
				check_name TEXT NOT NULL,
				app_id INTEGER NOT NULL DEFAULT 0,
				context TEXT NOT NULL DEFAULT '',
				test TEXT NOT NULL DEFAULT '',
				job TEXT NOT NULL DEFAULT '',
				conclusion TEXT NOT NULL DEFAULT '',
				state TEXT NOT NULL DEFAULT '',
				log_url TEXT NOT NULL DEFAULT '',
				target_url TEXT NOT NULL DEFAULT '',
				evidence TEXT NOT NULL DEFAULT '',
				diff_files_json TEXT NOT NULL DEFAULT '',
				diff_file_count INTEGER NOT NULL DEFAULT 0,
				CONSTRAINT failures_segment_id_fkey FOREIGN KEY (segment_id) REFERENCES segments (id) ON DELETE CASCADE,
				CONSTRAINT failures_run_id_fkey FOREIGN KEY (run_id) REFERENCES runs (id) ON DELETE CASCADE
			)`,
			`INSERT INTO failures (id, segment_id, run_id, source, check_name, evidence)
				VALUES (71, 41, 51, 'check_run', '`+trainHostLegacyStateSentinel+`', '`+trainHostLegacyStateSentinel+`')`,
			`CREATE TABLE actions (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				repo TEXT NOT NULL,
				target TEXT NOT NULL,
				kind TEXT NOT NULL,
				intent TEXT NOT NULL,
				result TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL,
				created DATETIME NOT NULL,
				finished DATETIME
			)`,
			`INSERT INTO actions (id, repo, target, kind, intent, status, created)
				VALUES (81, '`+trainHostLegacyProject+`', 'main', '`+trainHostLegacyStateSentinel+`',
					'`+trainHostLegacyStateSentinel+`', 'done', '2026-01-01T00:00:00Z')`,
			`CREATE TABLE events (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				repo TEXT NOT NULL,
				target TEXT NOT NULL,
				at DATETIME NOT NULL,
				type TEXT NOT NULL,
				payload TEXT NOT NULL
			)`,
			`INSERT INTO events (id, repo, target, at, type, payload)
				VALUES (91, '`+trainHostLegacyProject+`', 'main', '2026-01-01T00:00:00Z', 'target_paused',
					'{"sentinel":"`+trainHostLegacyStateSentinel+`"}')`,
		)
	})
	return legacyDir
}

func trainHostAssertLegacyStateNotImported(t *testing.T, dbPath, dataDir string, wantProjects int) {
	t.Helper()
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("stat state database %s: %v", dbPath, err)
	}
	db := wi445OpenReadOnlyDB(t, dbPath)
	for _, table := range trainHostLegacyTableNames {
		if table == "events" {
			// devflow has its own ledger events table; verify it has none of
			// the legacy merge-train events columns.
			for _, column := range []string{"repo", "target", "type", "payload"} {
				if got := wi445QueryInt(t, db, `SELECT count(*) FROM pragma_table_info('events') WHERE name = ?`, column); got != 0 {
					t.Errorf("state database %s events table contains legacy column %s", dbPath, column)
				}
			}
			continue
		}
		if got := wi445QueryInt(t, db, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table); got != 0 {
			t.Errorf("state database %s contains legacy table %s", dbPath, table)
		}
	}
	for _, table := range trainIntegrationTrainTableNames {
		if got := wi445QueryInt(t, db, `SELECT count(*) FROM `+table); got != 0 {
			t.Errorf("%s rows = %d, want 0 in freshly migrated state", table, got)
		}
	}
	if got := wi445QueryInt(t, db, `SELECT count(*) FROM projects`); got != wantProjects {
		t.Errorf("projects rows = %d, want %d", got, wantProjects)
	}
	trainIntegrationAssertTrainTables(t, dbPath)
	trainHostAssertTreeNoString(t, dataDir, trainHostLegacyStateSentinel, nil)
}

// TestOldStateNotImported checks that migrate and startup create a fresh
// devflow database without importing a configured project's legacy
// .merge-train/state.db and leave the legacy tree untouched.
func TestOldStateNotImported(t *testing.T) {
	newFixture := func(t *testing.T) *trainFixture {
		t.Helper()
		return newTrainFixture(t,
			withTrainWritable(trainHostLegacyProject),
			withTrainProjectConfig(trainHostLegacyProject, func(c *train.Config) {
				c.PollInterval = time.Hour
				c.FailureTimeout = 24 * time.Hour
			}),
		)
	}

	t.Run("migrate ignores legacy state", func(t *testing.T) {
		f := newFixture(t)
		legacyDir := trainHostSeedLegacyMergeTrainState(t, f.Repo(trainHostLegacyProject))
		legacyBefore := wi445TreeSnapshot(t, legacyDir)

		res := f.run(t, "migrate", "--config", f.configPath)
		wi445AssertMigrateSuccess(t, res, "migrate with legacy .merge-train state")
		trainHostAssertLegacyStateNotImported(t, filepath.Join(f.dataDir, "state.db"), f.dataDir, 0)
		if requests := f.GitHub().Requests(); len(requests) != 0 {
			t.Errorf("migrate sent %d FakeGitHub requests, want none", len(requests))
		}
		if after := wi445TreeSnapshot(t, legacyDir); !wi445SnapshotsEqual(legacyBefore, after) {
			t.Errorf("legacy .merge-train changed during migrate: before=%v after=%v", legacyBefore, after)
		}
	})

	t.Run("startup ignores legacy state", func(t *testing.T) {
		f := newFixture(t)
		legacyDir := trainHostSeedLegacyMergeTrainState(t, f.Repo(trainHostLegacyProject))
		legacyBefore := wi445TreeSnapshot(t, legacyDir)

		f.Start()
		if requests := f.GitHub().Requests(); len(requests) != 0 {
			t.Errorf("startup sent %d FakeGitHub requests, want none", len(requests))
		}
		trainHostAssertLegacyStateNotImported(t, filepath.Join(f.dataDir, "state.db"), f.dataDir, 0)

		f.Register(trainHostLegacyProject, "main")
		trainHostAssertLegacyStateNotImported(t, filepath.Join(f.dataDir, "state.db"), f.dataDir, 1)
		if after := wi445TreeSnapshot(t, legacyDir); !wi445SnapshotsEqual(legacyBefore, after) {
			t.Errorf("legacy .merge-train changed during startup: before=%v after=%v", legacyBefore, after)
		}
		f.Stop()
		trainHostAssertLegacyStateNotImported(t, filepath.Join(f.dataDir, "state.db"), f.dataDir, 1)
		if after := wi445TreeSnapshot(t, legacyDir); !wi445SnapshotsEqual(legacyBefore, after) {
			t.Errorf("legacy .merge-train changed after stop: before=%v after=%v", legacyBefore, after)
		}
		f.AssertNoCredentialLeak()
	})
}
