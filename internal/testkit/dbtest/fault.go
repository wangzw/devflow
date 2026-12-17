package dbtest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

// ErrInjected is the error injected into a write statement that WriteFault
// fails. Callers can test for it with errors.Is.
var ErrInjected error = errors.New("dbtest: injected write failure")

// WriteFault fails selected write statements on GORM handles where its Plugin
// is installed. It counts GORM creates, updates and deletes only when they
// execute SQL, and raw INSERT, UPDATE, DELETE and REPLACE statements,
// including WITH-prefixed statements and writes issued through Raw scanning,
// Find, Row and Rows; queries, PRAGMA, savepoints and DDL are not counted.
// While armed, multi-statement SQL containing a write is rejected with an
// error because its statements cannot be failed individually. Counts
// aggregate across every connection using the plugin and are safe for
// concurrent use.
type WriteFault struct {
	mu              sync.Mutex
	armed           bool
	remaining       int
	fired           bool
	writes          int
	multiStatements int
}

// NewWriteFault returns a WriteFault that does not alter any statement until
// Arm is called. Each test should create its own instead of sharing one.
func NewWriteFault() *WriteFault {
	return &WriteFault{}
}

// Plugin returns the speed database plugin declaration that installs the
// fault callbacks on a GORM handle. Declare it in a test module's Resources
// passed to Open or testkit.WithPlugins.
func (f *WriteFault) Plugin() db.Plugin {
	return db.Plugin{Plugin: faultPlugin{fault: f}}
}

// Arm makes the nth write statement from now fail once with ErrInjected and
// leaves later statements unaffected. A value of zero or less disarms the
// fault; without an Arm call the plugin changes no behavior. Each Arm resets
// the write count reported to FailEachWrite and Fired.
func (f *WriteFault) Arm(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = 0
	f.multiStatements = 0
	if n <= 0 {
		f.armed = false
		f.remaining = 0
		f.fired = false
		return
	}
	f.armed = true
	f.remaining = n
	f.fired = false
}

// Fired reports whether the most recent Arm call has injected a failure.
// Calling Arm again resets it, including Arm(0).
func (f *WriteFault) Fired() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fired
}

func (f *WriteFault) writesSinceArm() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

func (f *WriteFault) multiStatementsSinceArm() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.multiStatements
}

func (f *WriteFault) rejectMultiStatement(statements, writes int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.armed {
		return nil
	}
	f.multiStatements++
	return fmt.Errorf("dbtest: write fault is armed: multi-statement SQL (%d statements, %d writes) cannot be faulted individually; execute one statement per call", statements, writes)
}

func (f *WriteFault) recordWrite() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.armed {
		return nil
	}
	f.writes++
	f.remaining--
	if f.remaining <= 0 {
		f.armed = false
		f.remaining = 0
		f.fired = true
		return ErrInjected
	}
	return nil
}

// Dump returns a deterministic text representation of every table's name,
// column names and rows, including SQLite's sqlite_sequence table and
// excluding speed's db_migrations table. Values show their stored type and
// content, and rows are ordered by their rendered text so equal contents
// produce equal text. It reads inside a read-only transaction and fails the
// test if the database cannot be read.
func Dump(t testing.TB, db *gorm.DB) string {
	t.Helper()
	var out string
	ctx := context.WithoutCancel(t.Context())
	err := dbtx.Read(ctx, db, func(tx *gorm.DB) error {
		var dumpErr error
		out, dumpErr = dumpContents(tx)
		return dumpErr
	})
	if err != nil {
		t.Fatalf("dbtest: dump database: %v", err)
	}
	return out
}

// FailEachWrite runs do with the fault set to fail its first write statement,
// then its second, and so on until a run completes without the plugin firing.
// On each run where the plugin fired, do must return an error and Dump must
// remain equal to the contents before the run; on the first run where it did
// not fire, do must return nil and that run must have executed exactly n-1
// write statements (zero when n is 1). The error returned by do need not be
// ErrInjected. A do that executes no write statement fails the test, as does
// a do that executes multi-statement SQL while the fault is armed, and the
// check gives up after 1000 failed writes in case do writes more statements
// on each call.
//
// FailEachWrite applies only to code that performs its writes in one write
// transaction per call; callers must wait for background writers to be idle
// before calling it.
func FailEachWrite(t testing.TB, db *gorm.DB, f *WriteFault, do func() error) {
	t.Helper()
	failEachWrite(t, db, f, do, maxFailEachWrite)
}

const maxFailEachWrite = 1000

func failEachWrite(t testing.TB, db *gorm.DB, f *WriteFault, do func() error, maxWrites int) {
	t.Helper()
	f.Arm(0)
	defer f.Arm(0)
	before := Dump(t, db)
	for n := 1; n <= maxWrites; n++ {
		f.Arm(n)
		err := do()
		if rejected := f.multiStatementsSinceArm(); rejected > 0 {
			t.Fatalf("dbtest: FailEachWrite: write %d: do executed multi-statement SQL that the write fault rejected", n)
		}
		if f.Fired() {
			if err == nil {
				t.Fatalf("dbtest: FailEachWrite: write %d failed with %v but do returned nil", n, ErrInjected)
			}
			after := Dump(t, db)
			if after != before {
				t.Fatalf("dbtest: FailEachWrite: write %d failed but the database changed\nbefore:\n%s\nafter:\n%s", n, before, after)
			}
			continue
		}
		actual := f.writesSinceArm()
		if n == 1 && actual == 0 {
			if err != nil {
				t.Fatalf("dbtest: FailEachWrite: do executed no write statement and returned error: %v", err)
			}
			t.Fatalf("dbtest: FailEachWrite: do executed no write statement")
		}
		if actual != n-1 && err != nil {
			t.Fatalf("dbtest: FailEachWrite: final run write statement count: expected %d, got %d; do returned error: %v", n-1, actual, err)
		}
		if actual != n-1 {
			t.Fatalf("dbtest: FailEachWrite: final run write statement count: expected %d, got %d", n-1, actual)
		}
		if err != nil {
			t.Fatalf("dbtest: FailEachWrite: do returned error after %d writes: %v", n-1, err)
		}
		return
	}
	t.Fatalf("dbtest: FailEachWrite: stopped after trying %d writes because every attempt failed; do may execute more write statements on each call", maxWrites)
}

type faultPlugin struct {
	fault *WriteFault
}

func (p faultPlugin) Name() string {
	return "dbtest:write-fault"
}

type callbackProcessor interface {
	Get(string) func(*gorm.DB)
	Replace(string, func(*gorm.DB)) error
}

func (p faultPlugin) Initialize(g *gorm.DB) error {
	registrations := []struct {
		name      string
		processor callbackProcessor
	}{
		{"gorm:create", g.Callback().Create()},
		{"gorm:update", g.Callback().Update()},
		{"gorm:delete", g.Callback().Delete()},
		{"gorm:raw", g.Callback().Raw()},
		{"gorm:query", g.Callback().Query()},
		{"gorm:row", g.Callback().Row()},
	}
	for _, registration := range registrations {
		original := registration.processor.Get(registration.name)
		if original == nil {
			return fmt.Errorf("dbtest: GORM callback %q not found", registration.name)
		}
		if err := registration.processor.Replace(registration.name, p.wrapExecution(original)); err != nil {
			return err
		}
	}
	return nil
}

func (p faultPlugin) wrapExecution(original func(*gorm.DB)) func(*gorm.DB) {
	return func(tx *gorm.DB) {
		if tx.Error != nil || tx.DryRun || tx.Statement == nil || tx.Statement.ConnPool == nil {
			original(tx)
			return
		}
		inner := tx.Statement.ConnPool
		tx.Statement.ConnPool = &faultConnPool{inner: inner, fault: p.fault}
		defer func() {
			tx.Statement.ConnPool = inner
		}()
		original(tx)
	}
}

type faultConnPool struct {
	inner gorm.ConnPool
	fault *WriteFault
}

func (p *faultConnPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return p.inner.PrepareContext(ctx, query)
}

func (p *faultConnPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := p.before(query); err != nil {
		return nil, err
	}
	return p.inner.ExecContext(ctx, query, args...)
}

func (p *faultConnPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := p.before(query); err != nil {
		return nil, err
	}
	return p.inner.QueryContext(ctx, query, args...)
}

func (p *faultConnPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if err := p.before(query); err != nil {
		return injectedRow(err)
	}
	return p.inner.QueryRowContext(ctx, query, args...)
}

func (p *faultConnPool) before(query string) error {
	statements := splitSQLStatements(query)
	writes := 0
	for _, statement := range statements {
		if isWriteStatement(statement) {
			writes++
		}
	}
	if writes == 0 {
		return nil
	}
	if len(statements) > 1 {
		return p.fault.rejectMultiStatement(len(statements), writes)
	}
	return p.fault.recordWrite()
}

type failingConnector struct {
	err error
}

func (c failingConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, c.err
}

func (c failingConnector) Driver() driver.Driver {
	return failingDriver(c)
}

type failingDriver struct {
	err error
}

func (d failingDriver) Open(string) (driver.Conn, error) {
	return nil, d.err
}

var (
	injectedRowOnce sync.Once
	injectedRowDB   *sql.DB
)

// injectedRow returns a query row whose deferred Scan error is err.
func injectedRow(err error) *sql.Row {
	if errors.Is(err, ErrInjected) {
		injectedRowOnce.Do(func() {
			injectedRowDB = sql.OpenDB(failingConnector{err: ErrInjected})
		})
		return injectedRowDB.QueryRowContext(context.Background(), "")
	}
	db := sql.OpenDB(failingConnector{err: err})
	row := db.QueryRowContext(context.Background(), "")
	_ = db.Close()
	return row
}

func dumpContents(tx *gorm.DB) (string, error) {
	rows, err := tx.Raw("SELECT name FROM sqlite_master WHERE type = 'table' AND name <> 'db_migrations' ORDER BY name").Rows()
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return "", err
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	sort.Strings(tables)

	var out strings.Builder
	for _, table := range tables {
		part, err := dumpTable(tx, table)
		if err != nil {
			return "", fmt.Errorf("table %s: %w", table, err)
		}
		out.WriteString(part)
	}
	return out.String(), nil
}

func dumpTable(tx *gorm.DB, table string) (string, error) {
	quotedTable := quoteIdentifier(table)
	columnRows, err := tx.Raw("SELECT * FROM " + quotedTable + " LIMIT 0").Rows()
	if err != nil {
		return "", err
	}
	defer func() { _ = columnRows.Close() }()
	columns, err := columnRows.Columns()
	if err != nil {
		return "", err
	}
	if err = columnRows.Err(); err != nil {
		return "", err
	}
	if err = columnRows.Close(); err != nil {
		return "", err
	}

	var out strings.Builder
	fmt.Fprintf(&out, "table %s\n  columns:", quotedTable)
	for _, column := range columns {
		out.WriteByte(' ')
		out.WriteString(quoteIdentifier(column))
	}
	out.WriteByte('\n')

	if len(columns) == 0 {
		out.WriteString("  rows: (empty)\n")
		return out.String(), nil
	}

	exprs := make([]string, 0, len(columns)*3)
	for _, column := range columns {
		quotedColumn := quoteIdentifier(column)
		exprs = append(exprs,
			"typeof("+quotedColumn+")",
			"quote("+quotedColumn+")",
			"hex("+quotedColumn+")",
		)
	}
	rows, err := tx.Raw("SELECT " + strings.Join(exprs, ", ") + " FROM " + quotedTable).Rows()
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	var lines []string
	for rows.Next() {
		values := make([]sql.NullString, len(columns)*3)
		dest := make([]any, len(values))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return "", err
		}
		var line strings.Builder
		line.WriteString("   ")
		for i, column := range columns {
			if i > 0 {
				line.WriteByte(',')
			}
			line.WriteByte(' ')
			line.WriteString(quoteIdentifier(column))
			line.WriteByte('=')
			line.WriteString(formatStoredValue(values[3*i], values[3*i+1], values[3*i+2]))
		}
		lines = append(lines, line.String())
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	sort.Strings(lines)
	if len(lines) == 0 {
		out.WriteString("  rows: (empty)\n")
		return out.String(), nil
	}
	out.WriteString("  rows:\n")
	for _, line := range lines {
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String(), nil
}

func quoteIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func formatStoredValue(storage, quoted, hexText sql.NullString) string {
	if !storage.Valid || !quoted.Valid {
		return "NULL"
	}
	switch storage.String {
	case "null":
		return "NULL"
	case "integer":
		return quoted.String
	case "real":
		value := quoted.String
		if !strings.ContainsAny(value, ".eE") {
			value += ".0"
		}
		return value
	case "text":
		return formatHexText(hexText)
	case "blob":
		return formatQuotedBlob(quoted.String)
	default:
		return quoted.String
	}
}

func formatHexText(encoded sql.NullString) string {
	if !encoded.Valid {
		return "NULL"
	}
	raw, err := hex.DecodeString(encoded.String)
	if err != nil {
		return encoded.String
	}
	return strconv.Quote(string(raw))
}

func formatQuotedBlob(quoted string) string {
	if len(quoted) >= 3 && (quoted[0] == 'x' || quoted[0] == 'X') && quoted[1] == '\'' && quoted[len(quoted)-1] == '\'' {
		return "x'" + strings.ToLower(quoted[2:len(quoted)-1]) + "'"
	}
	return strings.ToLower(quoted)
}

type sqlTokenKind byte

const (
	sqlWord sqlTokenKind = iota
	sqlOpen
	sqlClose
	sqlComma
	sqlSemicolon
	sqlOther
)

type sqlToken struct {
	kind   sqlTokenKind
	text   string
	quoted bool
	start  int
	end    int
}

func splitSQLStatements(sql string) []string {
	tokens := lexSQL(sql)
	var statements []string
	for i := 0; i < len(tokens); {
		if tokens[i].kind == sqlSemicolon {
			i++
			continue
		}
		if isCreateTrigger(tokens, i) {
			end, next := triggerStatementEnd(tokens, i)
			statements = append(statements, strings.TrimSpace(sql[tokens[i].start:tokens[end].end]))
			i = next
			continue
		}
		j := i
		for j < len(tokens) && tokens[j].kind != sqlSemicolon {
			j++
		}
		statements = append(statements, strings.TrimSpace(sql[tokens[i].start:tokens[j-1].end]))
		i = j + 1
	}
	return statements
}

func isCreateTrigger(tokens []sqlToken, i int) bool {
	if i >= len(tokens) || !isKeyword(tokens[i], "CREATE") {
		return false
	}
	j := i + 1
	if j < len(tokens) && (isKeyword(tokens[j], "TEMP") || isKeyword(tokens[j], "TEMPORARY")) {
		j++
	}
	return j < len(tokens) && isKeyword(tokens[j], "TRIGGER")
}

// triggerStatementEnd finds the END that closes a CREATE TRIGGER body,
// ignoring semicolons inside BEGIN ... END. CASE expressions contribute an
// END of their own, so both CASE and BEGIN increase the nesting depth.
func triggerStatementEnd(tokens []sqlToken, start int) (end, next int) {
	seenBegin := false
	depth := 0
	for j := start; j < len(tokens); j++ {
		token := tokens[j]
		if token.kind == sqlWord && !token.quoted {
			switch {
			case isKeyword(token, "BEGIN"):
				if !seenBegin {
					seenBegin = true
					depth = 1
				} else {
					depth++
				}
			case isKeyword(token, "CASE"):
				if seenBegin {
					depth++
				}
			case isKeyword(token, "END"):
				if seenBegin {
					depth--
				}
			}
		}
		if token.kind == sqlSemicolon {
			if !seenBegin {
				return j - 1, j + 1
			}
			if depth <= 0 {
				return j - 1, j + 1
			}
			continue
		}
		if seenBegin && depth <= 0 {
			next = j + 1
			if next < len(tokens) && tokens[next].kind == sqlSemicolon {
				next++
			}
			return j, next
		}
	}
	return len(tokens) - 1, len(tokens)
}

func isWriteStatement(sql string) bool {
	tokens := lexSQL(sql)
	if len(tokens) == 0 {
		return false
	}
	first := tokens[0]
	if first.kind != sqlWord || first.quoted {
		return false
	}
	if strings.EqualFold(first.text, "WITH") {
		keyword, ok := mainKeywordAfterWith(tokens[1:])
		if !ok {
			return false
		}
		return isWriteKeyword(keyword)
	}
	return isWriteKeyword(first.text)
}

// mainKeywordAfterWith walks the comma-separated CTE definitions after WITH
// and returns the keyword of the statement that follows them.
func mainKeywordAfterWith(tokens []sqlToken) (string, bool) {
	i := 0
	if i < len(tokens) && isKeyword(tokens[i], "RECURSIVE") {
		i++
	}
	for {
		if i >= len(tokens) || tokens[i].kind != sqlWord {
			return "", false
		}
		i++
		if i < len(tokens) && tokens[i].kind == sqlOpen {
			var ok bool
			i, ok = skipSQLParens(tokens, i)
			if !ok {
				return "", false
			}
		}
		if i >= len(tokens) || !isKeyword(tokens[i], "AS") {
			return "", false
		}
		i++
		if i+1 < len(tokens) && isKeyword(tokens[i], "NOT") && isKeyword(tokens[i+1], "MATERIALIZED") {
			i += 2
		} else if i < len(tokens) && isKeyword(tokens[i], "MATERIALIZED") {
			i++
		}
		if i >= len(tokens) || tokens[i].kind != sqlOpen {
			return "", false
		}
		var ok bool
		i, ok = skipSQLParens(tokens, i)
		if !ok {
			return "", false
		}
		if i < len(tokens) && tokens[i].kind == sqlComma {
			i++
			continue
		}
		if i >= len(tokens) || tokens[i].kind != sqlWord || tokens[i].quoted {
			return "", false
		}
		return tokens[i].text, true
	}
}

func skipSQLParens(tokens []sqlToken, i int) (int, bool) {
	if i >= len(tokens) || tokens[i].kind != sqlOpen {
		return i, false
	}
	depth := 0
	for ; i < len(tokens); i++ {
		switch tokens[i].kind {
		case sqlOpen:
			depth++
		case sqlClose:
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return i, false
}

func isWriteKeyword(word string) bool {
	return strings.EqualFold(word, "INSERT") ||
		strings.EqualFold(word, "UPDATE") ||
		strings.EqualFold(word, "DELETE") ||
		strings.EqualFold(word, "REPLACE")
}

func isKeyword(token sqlToken, keyword string) bool {
	return token.kind == sqlWord && !token.quoted && strings.EqualFold(token.text, keyword)
}

// lexSQL drops whitespace and comments and emits quoted names and strings as
// opaque tokens, so parentheses inside them cannot affect CTE matching.
func lexSQL(sql string) []sqlToken {
	var tokens []sqlToken
	for i := 0; i < len(sql); {
		c := sql[i]
		switch {
		case isSQLSpace(c):
			i++
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-':
			i += 2
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			i += 2
			for i+1 < len(sql) && (sql[i] != '*' || sql[i+1] != '/') {
				i++
			}
			if i+1 < len(sql) {
				i += 2
			} else {
				i = len(sql)
			}
		case c == '(':
			tokens = append(tokens, sqlToken{kind: sqlOpen, start: i, end: i + 1})
			i++
		case c == ')':
			tokens = append(tokens, sqlToken{kind: sqlClose, start: i, end: i + 1})
			i++
		case c == ',':
			tokens = append(tokens, sqlToken{kind: sqlComma, start: i, end: i + 1})
			i++
		case c == ';':
			tokens = append(tokens, sqlToken{kind: sqlSemicolon, start: i, end: i + 1})
			i++
		case c == '\'' || c == '"' || c == '`':
			quote := c
			start := i
			i++
			for i < len(sql) {
				if sql[i] == quote {
					if i+1 < len(sql) && sql[i+1] == quote {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			tokens = append(tokens, sqlToken{kind: sqlWord, quoted: true, start: start, end: i})
		case c == '[':
			start := i
			i++
			for i < len(sql) && sql[i] != ']' {
				i++
			}
			if i < len(sql) {
				i++
			}
			tokens = append(tokens, sqlToken{kind: sqlWord, quoted: true, start: start, end: i})
		case isSQLWordChar(c):
			start := i
			for i < len(sql) && isSQLWordChar(sql[i]) {
				i++
			}
			tokens = append(tokens, sqlToken{kind: sqlWord, text: sql[start:i], start: start, end: i})
		default:
			tokens = append(tokens, sqlToken{kind: sqlOther, start: i, end: i + 1})
			i++
		}
	}
	return tokens
}

func isSQLSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\f', '\v':
		return true
	default:
		return false
	}
}

func isSQLWordChar(c byte) bool {
	return c == '_' || c == '$' ||
		(c >= '0' && c <= '9') ||
		(c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		c >= 0x80
}
