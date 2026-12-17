package dbtest_test

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func dumpOpenSeeded(t *testing.T, reverse bool) (*gorm.DB, string) {
	t.Helper()
	db := faultOpenDB(t, nil)
	for _, statement := range []string{
		`CREATE TABLE alpha (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, qty INTEGER, payload BLOB)`,
		`CREATE TABLE beta (code TEXT PRIMARY KEY, note TEXT NOT NULL)`,
		`CREATE TABLE empty_table (k TEXT, v INTEGER)`,
		`CREATE TABLE db_migrations (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("exec %q: %v", statement, err)
		}
	}
	inserts := []string{
		`INSERT INTO alpha(id, name, qty, payload) VALUES (2, 'b', NULL, X'0001ff')`,
		`INSERT INTO alpha(id, name, qty, payload) VALUES (1, 'a', 7, NULL)`,
		`INSERT INTO beta(code, note) VALUES ('x', 'n1')`,
		`INSERT INTO beta(code, note) VALUES ('a', 'n2')`,
		`INSERT INTO db_migrations(id, name) VALUES (1, '0001_secret_marker')`,
	}
	if reverse {
		for i, j := 0, len(inserts)-1; i < j; i, j = i+1, j-1 {
			inserts[i], inserts[j] = inserts[j], inserts[i]
		}
	}
	for _, statement := range inserts {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("exec %q: %v", statement, err)
		}
	}
	return db, dbtest.Dump(t, db)
}

// TestDumpIncludesEveryTableColumnAndRow checks that Dump contains all user
// tables, column names, rows, SQLite's sqlite_sequence table and not speed's
// migration table.
func TestDumpIncludesEveryTableColumnAndRow(t *testing.T) {
	t.Parallel()
	_, dump := dumpOpenSeeded(t, false)

	for _, want := range []string{
		`table "alpha"`,
		`table "beta"`,
		`table "empty_table"`,
		`table "sqlite_sequence"`,
		`"id"`, `"name"`, `"qty"`, `"payload"`,
		`"code"`, `"note"`,
		`"k"`, `"v"`,
		`rows: (empty)`,
		`"id"=1, "name"="a", "qty"=7, "payload"=NULL`,
		`"id"=2, "name"="b", "qty"=NULL, "payload"=x'0001ff'`,
		`"code"="a", "note"="n2"`,
		`"code"="x", "note"="n1"`,
		`"name"="alpha", "seq"=2`,
	} {
		if !strings.Contains(dump, want) {
			t.Errorf("Dump missing %q:\n%s", want, dump)
		}
	}
	for _, unwanted := range []string{"db_migrations", "0001_secret_marker"} {
		if strings.Contains(dump, unwanted) {
			t.Errorf("Dump contains %q:\n%s", unwanted, dump)
		}
	}

	alpha := strings.Index(dump, `table "alpha"`)
	beta := strings.Index(dump, `table "beta"`)
	empty := strings.Index(dump, `table "empty_table"`)
	sequence := strings.Index(dump, `table "sqlite_sequence"`)
	if alpha < 0 || beta < 0 || empty < 0 || sequence < 0 || alpha >= beta || beta >= empty || empty >= sequence {
		t.Errorf("tables are not in name order:\n%s", dump)
	}
	if strings.Index(dump, `"code"="a"`) >= strings.Index(dump, `"code"="x"`) {
		t.Errorf("beta rows are not in column order:\n%s", dump)
	}
}

// TestDumpIsStableForSameContent checks that calling Dump again or inserting
// the same rows in a different order produces the same text.
func TestDumpIsStableForSameContent(t *testing.T) {
	t.Parallel()
	db, first := dumpOpenSeeded(t, false)
	if again := dbtest.Dump(t, db); again != first {
		t.Fatalf("second Dump differs from first:\nfirst:\n%s\nsecond:\n%s", first, again)
	}
	_, reversed := dumpOpenSeeded(t, true)
	if reversed != first {
		t.Fatalf("Dump for rows inserted in a different order differs:\nforward:\n%s\nreverse:\n%s", first, reversed)
	}
}

// TestDumpWorksInCleanup checks that Dump called from a cleanup registered
// after the handle was opened still reads the open database and returns the
// same text as a dump taken during the test.
func TestDumpWorksInCleanup(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, dbtest.Migrations(t, map[string]string{
		"0001_items.sql": "CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, qty INTEGER NOT NULL);\nINSERT INTO items (name, qty) VALUES ('cleanup', 1);",
	}))
	want := dbtest.Dump(t, db)
	t.Cleanup(func() {
		if got := dbtest.Dump(t, db); got != want {
			t.Errorf("Dump in cleanup differs:\nwant:\n%s\ngot:\n%s", want, got)
		}
	})
}

func dumpStorageValue(t *testing.T, schema, insert string) string {
	t.Helper()
	db := faultOpenDB(t, nil)
	if err := db.Exec(schema).Error; err != nil {
		t.Fatalf("exec schema: %v", err)
	}
	if err := db.Exec(insert).Error; err != nil {
		t.Fatalf("exec %q: %v", insert, err)
	}
	return dbtest.Dump(t, db)
}

// TestDumpDistinguishesStoredValues checks that Dump differs whenever the
// stored storage class or content of a value differs.
func TestDumpDistinguishesStoredValues(t *testing.T) {
	t.Parallel()
	const schema = `CREATE TABLE vals (
		id INTEGER PRIMARY KEY,
		at DATETIME,
		on_date DATE,
		ts TIMESTAMP,
		v,
		t TEXT,
		b BLOB
	)`
	cases := []struct {
		name string
		a    string
		b    string
	}{
		{
			name: "same instant datetime text forms",
			a:    `INSERT INTO vals(at) VALUES ('2026-01-02 03:04:05+00:00')`,
			b:    `INSERT INTO vals(at) VALUES ('2026-01-02T03:04:05Z')`,
		},
		{
			name: "same instant timestamp text forms",
			a:    `INSERT INTO vals(ts) VALUES ('2026-01-02 03:04:05+00:00')`,
			b:    `INSERT INTO vals(ts) VALUES ('2026-01-02T03:04:05Z')`,
		},
		{
			name: "date text forms",
			a:    `INSERT INTO vals(on_date) VALUES ('2026-01-02')`,
			b:    `INSERT INTO vals(on_date) VALUES ('2026-01-02 00:00:00')`,
		},
		{
			name: "untyped integer and real",
			a:    `INSERT INTO vals(v) VALUES (1)`,
			b:    `INSERT INTO vals(v) VALUES (1.0)`,
		},
		{
			name: "empty text and null",
			a:    `INSERT INTO vals(t) VALUES ('')`,
			b:    `INSERT INTO vals(t) VALUES (NULL)`,
		},
		{
			name: "empty blob and null",
			a:    `INSERT INTO vals(b) VALUES (X'')`,
			b:    `INSERT INTO vals(b) VALUES (NULL)`,
		},
		{
			name: "blob and text same content",
			a:    `INSERT INTO vals(v) VALUES (X'61')`,
			b:    `INSERT INTO vals(v) VALUES ('a')`,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dumpA := dumpStorageValue(t, schema, tc.a)
			dumpB := dumpStorageValue(t, schema, tc.b)
			if dumpA == dumpB {
				t.Fatalf("Dump is the same for %q and %q:\n%s", tc.a, tc.b, dumpA)
			}
		})
	}
}

// TestDumpShowsTextPlainly checks that TEXT values appear as plain text and
// not as hexadecimal.
func TestDumpShowsTextPlainly(t *testing.T) {
	t.Parallel()
	const sessionID = "sess-01hq5m7z9abc"
	dump := dumpStorageValue(t,
		`CREATE TABLE sessions (id INTEGER PRIMARY KEY, session_id TEXT NOT NULL)`,
		`INSERT INTO sessions(id, session_id) VALUES (1, '`+sessionID+`')`,
	)
	if !strings.Contains(dump, `"session_id"="`+sessionID+`"`) {
		t.Fatalf("Dump does not show the session id as plain text:\n%s", dump)
	}
	if strings.Contains(strings.ToLower(dump), "736573732d30316871356d377a39616263") {
		t.Fatalf("Dump shows the session id in hexadecimal:\n%s", dump)
	}
}

// TestDumpDistinguishesTextContainingNUL checks that TEXT values containing a
// NUL byte are not truncated and differ from each other and from plain text.
func TestDumpDistinguishesTextContainingNUL(t *testing.T) {
	t.Parallel()
	const schema = `CREATE TABLE vals (id INTEGER PRIMARY KEY, t TEXT)`
	pairs := []struct {
		name string
		a    string
		b    string
	}{
		{
			name: "different text after NUL",
			a:    `'a'||char(0)||'b'`,
			b:    `'a'||char(0)||'c'`,
		},
		{
			name: "text ending in NUL and plain text",
			a:    `'a'||char(0)`,
			b:    `'a'`,
		},
	}
	for _, tc := range pairs {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dumpA := dumpStorageValue(t, schema, `INSERT INTO vals(t) VALUES (`+tc.a+`)`)
			dumpB := dumpStorageValue(t, schema, `INSERT INTO vals(t) VALUES (`+tc.b+`)`)
			if dumpA == dumpB {
				t.Fatalf("Dump is the same for %s and %s:\n%s", tc.a, tc.b, dumpA)
			}
		})
	}
}

// TestDumpOrdersRowsByOutputWithNOCASEColumn checks that rows differing only
// in letter case under a NOCASE column are ordered by their output text
// regardless of insertion order.
func TestDumpOrdersRowsByOutputWithNOCASEColumn(t *testing.T) {
	t.Parallel()
	build := func(order []string) string {
		db := faultOpenDB(t, nil)
		if err := db.Exec(`CREATE TABLE nc (k TEXT COLLATE NOCASE)`).Error; err != nil {
			t.Fatalf("create table: %v", err)
		}
		for _, value := range order {
			if err := db.Exec(`INSERT INTO nc(k) VALUES (?)`, value).Error; err != nil {
				t.Fatalf("insert %q: %v", value, err)
			}
		}
		return dbtest.Dump(t, db)
	}
	first := build([]string{"a", "A"})
	second := build([]string{"A", "a"})
	if first != second {
		t.Fatalf("Dump differs by insertion order in a NOCASE column:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
	if !strings.Contains(first, `"k"="A"`) || !strings.Contains(first, `"k"="a"`) {
		t.Fatalf("Dump does not contain both rows:\n%s", first)
	}
}

// TestDumpLeavesArmedWriteUntouched checks that reading a dump does not count
// as a write statement for an armed WriteFault.
func TestDumpLeavesArmedWriteUntouched(t *testing.T) {
	t.Parallel()
	f := dbtest.NewWriteFault()
	db := faultOpenDB(t, f)
	faultCreateSchema(t, db)
	if err := db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "seed", 1).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	f.Arm(1)
	before := dbtest.Dump(t, db)
	if f.Fired() {
		t.Fatal("Dump fired the armed write fault")
	}
	err := db.Exec("INSERT INTO items(name, qty) VALUES (?, ?)", "fault", 2).Error
	if !errors.Is(err, dbtest.ErrInjected) {
		t.Fatalf("write after Dump: err = %v, want ErrInjected", err)
	}
	if after := dbtest.Dump(t, db); after != before {
		t.Fatalf("failed write changed database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}
