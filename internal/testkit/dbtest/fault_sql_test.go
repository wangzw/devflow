package dbtest

import "testing"

// TestIsWriteStatement checks which SQL statements the write-fault plugin
// classifies as writes.
func TestIsWriteStatement(t *testing.T) {
	t.Parallel()
	cases := []struct {
		sql  string
		want bool
	}{
		{"", false},
		{"   ", false},
		{"SELECT 1", false},
		{"select * from items", false},
		{"INSERT INTO items VALUES (1)", true},
		{"insert into items values (1)", true},
		{"  \n\t UPDATE items SET qty = 1", true},
		{"DELETE FROM items", true},
		{"REPLACE INTO items VALUES (1)", true},
		{"INSERT OR REPLACE INTO items VALUES (1)", true},
		{"-- comment\nINSERT INTO items VALUES (1)", true},
		{"/* comment */ UPDATE items SET qty = 1", true},
		{"/* a */ -- b\nDELETE FROM items", true},
		{"CREATE TABLE t (id INTEGER)", false},
		{"ALTER TABLE t ADD COLUMN c TEXT", false},
		{"DROP TABLE t", false},
		{"PRAGMA foreign_keys = ON", false},
		{"SAVEPOINT sp", false},
		{"RELEASE SAVEPOINT sp", false},
		{"ROLLBACK TO SAVEPOINT sp", false},
		{"EXPLAIN INSERT INTO items VALUES (1)", false},
		{"WITH x AS (SELECT 1) SELECT * FROM x", false},
		{"WITH x AS (SELECT ')(' AS v) SELECT * FROM x", false},
		{"WITH x AS (SELECT 'INSERT INTO' AS s) SELECT * FROM x", false},
		{"WITH x AS (SELECT 1) INSERT INTO items SELECT * FROM x", true},
		{"WITH RECURSIVE x(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM x WHERE n < 3) UPDATE items SET qty = 1", true},
		{"WITH x(a, b) AS (SELECT 1, 2), y AS (SELECT ')' AS s) DELETE FROM items", true},
		{"WITH x AS MATERIALIZED (SELECT 1) REPLACE INTO items VALUES (1)", true},
		{"WITH x AS NOT MATERIALIZED (SELECT 1) INSERT INTO items VALUES (1)", true},
		{`WITH "select" AS (SELECT 1) INSERT INTO items VALUES (1)`, true},
		{"WITH `insert` AS (SELECT 1) UPDATE items SET qty = 1", true},
		{"WITH [delete] AS (SELECT 1) DELETE FROM items", true},
		{"WITH x AS (SELECT 1) /* c */ INSERT INTO items VALUES (1)", true},
		{"WITH x AS (SELECT 1) -- c\nDELETE FROM items", true},
		{"WITH x AS (SELECT 1)", false},
		{"WITH x AS (SELECT 1) INVALID", false},
		{"WITH x AS (SELECT (1)) UPDATE items SET qty = 1", true},
	}
	for _, tc := range cases {
		if got := isWriteStatement(tc.sql); got != tc.want {
			t.Errorf("isWriteStatement(%q) = %v, want %v", tc.sql, got, tc.want)
		}
	}
}

// TestSplitSQLStatements checks statement splitting for semicolons in quotes
// and comments, empty statements, and CREATE TRIGGER bodies.
func TestSplitSQLStatements(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		sql        string
		wantCount  int
		wantWrites int
	}{
		{"empty", "", 0, 0},
		{"only semicolons", " ; ; ", 0, 0},
		{"insert with trailing semicolon", "INSERT INTO t VALUES (1);", 1, 1},
		{"leading semicolon insert", "; INSERT INTO t VALUES (1)", 1, 1},
		{"two inserts", "INSERT INTO t VALUES (1); INSERT INTO t VALUES (2)", 2, 2},
		{"select then insert", "SELECT 1; INSERT INTO t VALUES (1)", 2, 1},
		{"semicolon in string", "INSERT INTO t VALUES ('a;b')", 1, 1},
		{"semicolon in quoted name", `INSERT INTO "a;b" VALUES (1)`, 1, 1},
		{"semicolon in bracket name", "INSERT INTO [a;b] VALUES (1)", 1, 1},
		{"semicolon in line comment", "INSERT INTO t VALUES (1) -- ;\n; INSERT INTO t VALUES (2)", 2, 2},
		{"semicolon in block comment", "INSERT INTO t VALUES (1) /* ; */; DELETE FROM t", 2, 2},
		{"only comments", "-- ;\n/* ; */", 0, 0},
		{"create trigger", "CREATE TRIGGER tr AFTER INSERT ON x BEGIN UPDATE x SET a = 1; INSERT INTO y VALUES (1); END;", 1, 0},
		{"create trigger without trailing semicolon", "CREATE TRIGGER tr AFTER INSERT ON x BEGIN UPDATE x SET a = 1; END", 1, 0},
		{"create temp trigger with case", "CREATE TEMP TRIGGER tr AFTER INSERT ON x BEGIN SELECT CASE WHEN 1 THEN 2 END; UPDATE x SET a = 1; END; INSERT INTO x VALUES (1)", 2, 1},
		{"trigger then select", "CREATE TRIGGER tr AFTER INSERT ON x BEGIN DELETE FROM y; END; SELECT 1", 2, 0},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			statements := splitSQLStatements(tc.sql)
			if len(statements) != tc.wantCount {
				t.Fatalf("splitSQLStatements(%q) returned %d statements %q, want %d", tc.sql, len(statements), statements, tc.wantCount)
			}
			writes := 0
			for _, statement := range statements {
				if isWriteStatement(statement) {
					writes++
				}
			}
			if writes != tc.wantWrites {
				t.Fatalf("splitSQLStatements(%q) classified %d writes, want %d: %q", tc.sql, writes, tc.wantWrites, statements)
			}
		})
	}
}
