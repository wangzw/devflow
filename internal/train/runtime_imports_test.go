package train

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var (
	runtimeImportLegacySQL    = regexp.MustCompile(`(?is)\b(?:FROM|INTO|UPDATE|JOIN|TABLE|IN|EXISTS|REFERENCES|ON)\b\s*(?:\(\s*)?(?:OR\s+[A-Za-z_]+\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(?:main\s*\.\s*)?["\x60\[]?(?:workflow_runs|check_runs|failures|segments|actions|targets|events|runs)\b`)
	runtimeImportSQLStatement = regexp.MustCompile(`(?is)^\s*(?:SELECT|INSERT|UPDATE|DELETE|CREATE|ALTER|DROP|REPLACE|WITH|REFERENCES|TRUNCATE)\b`)
	runtimeImportLegacyName   = regexp.MustCompile(`(?i)^(?:workflow_runs|check_runs|failures|segments|actions|targets|events|runs)$`)
	runtimeImportEnvIdent     = regexp.MustCompile(`(?i)(token|secret)`)
)

func runtimeImportLooksLikeSQL(value string) bool {
	return runtimeImportSQLStatement.MatchString(value)
}

// runtimeImportLegacySQLInLiteral only treats SQL-shaped literals as
// statements so ordinary prose containing words like "update targets" is not
// reported.
func runtimeImportLegacySQLInLiteral(value string) string {
	if !runtimeImportLooksLikeSQL(value) {
		return ""
	}
	return runtimeImportLegacySQL.FindString(value)
}

func runtimeImportIsEnvDumpGetter(name string) bool {
	switch name {
	case "Environ", "Environment":
		return true
	default:
		return false
	}
}

func runtimeImportIsTokenEnvName(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if upper == "" {
		return false
	}
	for _, r := range upper {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	hasGitHub := strings.Contains(upper, "GITHUB") || upper == "GH" || strings.HasPrefix(upper, "GH_")
	hasSecret := strings.Contains(upper, "TOKEN") || strings.Contains(upper, "SECRET") || upper == "PAT" || strings.HasSuffix(upper, "_PAT")
	return hasGitHub && hasSecret
}

func runtimeImportIsEnvGetter(name string) bool {
	switch name {
	case "Getenv", "LookupEnv", "Environ", "Environment":
		return true
	default:
		return false
	}
}

type runtimeImportViolation struct {
	kind string
	pos  string
	msg  string
}

type runtimeImportScannedFile struct {
	rel        string
	fset       *token.FileSet
	file       *ast.File
	imports    map[string]string
	dotImports map[string]bool
}

func runtimeImportUnquote(lit *ast.BasicLit) string {
	if lit == nil || lit.Kind != token.STRING {
		return ""
	}
	value, err := strconv.Unquote(lit.Value)
	if err != nil {
		return lit.Value
	}
	return value
}

func runtimeImportPosition(root string, fset *token.FileSet, pos token.Pos) string {
	position := fset.Position(pos)
	rel, err := filepath.Rel(root, position.Filename)
	if err != nil {
		rel = position.Filename
	}
	return fmt.Sprintf("%s:%d", filepath.ToSlash(rel), position.Line)
}

func runtimeImportTruncate(value string) string {
	const limit = 120
	value = strings.Join(strings.Fields(value), " ")
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}

func TestRuntimeImportGuard(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed to locate the train package directory")
	}
	root := filepath.Dir(thisFile)

	var prodFiles, sqlFiles []string
	err := filepath.WalkDir(root, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case strings.HasSuffix(p, ".sql"):
			sqlFiles = append(sqlFiles, p)
		case strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go"):
			prodFiles = append(prodFiles, p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking internal/train: %v", err)
	}
	sort.Strings(prodFiles)
	sort.Strings(sqlFiles)
	if len(prodFiles) == 0 {
		t.Fatal("runtime import guard found no production Go files to scan")
	}
	if len(sqlFiles) == 0 {
		t.Fatal("runtime import guard found no production SQL files to scan")
	}

	var violations []runtimeImportViolation
	for _, p := range prodFiles {
		fset := token.NewFileSet()
		file, parseErr := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			t.Fatalf("parsing production file %s: %v", p, parseErr)
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			rel = p
		}
		found, scanErr := runtimeImportCollect(root, filepath.ToSlash(rel), fset, file)
		if scanErr != nil {
			t.Fatalf("scanning production file %s: %v", p, scanErr)
		}
		violations = append(violations, found...)
	}
	for _, p := range sqlFiles {
		content, readErr := os.ReadFile(p)
		if readErr != nil {
			t.Fatalf("reading SQL file %s: %v", p, readErr)
		}
		if matched := runtimeImportLegacySQL.FindString(string(content)); matched != "" {
			rel, relErr := filepath.Rel(root, p)
			if relErr != nil {
				rel = p
			}
			violations = append(violations, runtimeImportViolation{
				kind: "sql",
				pos:  filepath.ToSlash(rel),
				msg:  fmt.Sprintf("legacy un-prefixed table in SQL (matched %q); use train_* tables", matched),
			})
		}
	}

	sort.Slice(violations, func(i, j int) bool {
		if violations[i].kind != violations[j].kind {
			return violations[i].kind < violations[j].kind
		}
		if violations[i].pos != violations[j].pos {
			return violations[i].pos < violations[j].pos
		}
		return violations[i].msg < violations[j].msg
	})

	subtests := []struct {
		name string
		kind string
	}{
		{name: "no exec or git shell out", kind: "exec"},
		{name: "no GitHub token environment reads", kind: "token"},
		{name: "no legacy table names in SQL", kind: "sql"},
	}
	for _, sub := range subtests {
		t.Run(sub.name, func(t *testing.T) {
			var matched []string
			for _, v := range violations {
				if v.kind == sub.kind {
					matched = append(matched, fmt.Sprintf("%s: %s", v.pos, v.msg))
				}
			}
			if len(matched) > 0 {
				t.Errorf("production files in internal/train violated the runtime import guard:\n  %s", strings.Join(matched, "\n  "))
			}
		})
	}
}

func runtimeImportCollect(root, rel string, fset *token.FileSet, file *ast.File) ([]runtimeImportViolation, error) {
	scanned := &runtimeImportScannedFile{
		rel:        rel,
		fset:       fset,
		file:       file,
		imports:    make(map[string]string),
		dotImports: make(map[string]bool),
	}
	var violations []runtimeImportViolation
	add := func(kind, pos, msg string) {
		violations = append(violations, runtimeImportViolation{kind: kind, pos: pos, msg: msg})
	}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("unquoting import %s: %w", spec.Path.Value, err)
		}
		if importPath == "os/exec" {
			violations = append(violations, runtimeImportViolation{
				kind: "exec",
				pos:  runtimeImportPosition(root, fset, spec.Pos()),
				msg:  "imports os/exec; train production code must not spawn processes",
			})
		}
		local := path.Base(importPath)
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if local == "_" {
			continue
		}
		if local == "." {
			scanned.dotImports[importPath] = true
		} else {
			scanned.imports[local] = importPath
		}
	}
	runtimeImportScanFile(root, scanned, add)
	return violations, nil
}

func runtimeImportScanSource(rel, src string) ([]runtimeImportViolation, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	return runtimeImportCollect(".", rel, fset, file)
}

func runtimeImportScanFile(root string, scanned *runtimeImportScannedFile, add func(kind, pos, msg string)) {
	fset := scanned.fset
	ast.Inspect(scanned.file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.BasicLit:
			if n.Kind != token.STRING {
				return true
			}
			value := runtimeImportUnquote(n)
			pos := runtimeImportPosition(root, fset, n.Pos())
			if runtimeImportIsTokenEnvName(value) {
				add("token", pos, fmt.Sprintf("string literal %q names a GitHub token environment variable", value))
			}
			if matched := runtimeImportLegacySQLInLiteral(value); matched != "" {
				add("sql", pos, fmt.Sprintf("legacy un-prefixed table in SQL literal %q (matched %q); use train_* tables", runtimeImportTruncate(value), matched))
			}
		case *ast.FuncDecl:
			if n.Name.Name != "TableName" || n.Body == nil {
				return true
			}
			ast.Inspect(n.Body, func(inner ast.Node) bool {
				ret, ok := inner.(*ast.ReturnStmt)
				if !ok {
					return true
				}
				for _, result := range ret.Results {
					lit, ok := result.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					table := runtimeImportUnquote(lit)
					if table == "" || strings.HasPrefix(table, "train_") {
						continue
					}
					add("sql", runtimeImportPosition(root, fset, lit.Pos()), fmt.Sprintf("TableName returns %q; train tables must be prefixed with train_", table))
				}
				return true
			})
		case *ast.CallExpr:
			runtimeImportScanCall(root, scanned, n, add)
		}
		return true
	})
}

func runtimeImportScanCall(root string, scanned *runtimeImportScannedFile, call *ast.CallExpr, add func(kind, pos, msg string)) {
	fset := scanned.fset
	pos := runtimeImportPosition(root, fset, call.Pos())

	callee := ""
	var receiver *ast.Ident
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		callee = f.Sel.Name
		receiver, _ = f.X.(*ast.Ident)
	case *ast.Ident:
		callee = f.Name
	}

	if receiver != nil {
		if importPath, ok := scanned.imports[receiver.Name]; ok {
			switch {
			case importPath == "os/exec":
				add("exec", pos, fmt.Sprintf("call to os/exec.%s; train production code must not spawn processes", callee))
			case importPath == "os" && callee == "StartProcess":
				add("exec", pos, "call to os.StartProcess; train production code must not spawn processes")
			case importPath == "syscall" && (callee == "Exec" || callee == "ForkExec" || callee == "StartProcess"):
				add("exec", pos, fmt.Sprintf("call to syscall.%s; train production code must not spawn processes", callee))
			case (importPath == "os" || importPath == "syscall") && runtimeImportIsEnvGetter(callee):
				runtimeImportCheckEnvCall(root, fset, call.Pos(), callee, call.Args, add)
			}
		}
		if (callee == "Command" || callee == "CommandContext") && receiver.Name == "exec" && runtimeImportCallRunsGit(call) {
			add("exec", pos, "exec command shells out to git; train production code must use the external boundary")
		}
	}
	if callee == "" {
		return
	}
	if (scanned.dotImports["os"] || scanned.dotImports["syscall"]) && runtimeImportIsEnvGetter(callee) {
		runtimeImportCheckEnvCall(root, fset, call.Pos(), callee, call.Args, add)
	}
	if (scanned.dotImports["os/exec"] || (receiver == nil && callee == "Command" && runtimeImportCallRunsGit(call))) && (callee == "Command" || callee == "CommandContext" || callee == "LookPath") {
		add("exec", pos, fmt.Sprintf("call to %s from os/exec; train production code must not spawn processes", callee))
	}

	switch callee {
	case "Table":
		if len(call.Args) == 0 {
			return
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return
		}
		table := strings.TrimSpace(runtimeImportUnquote(lit))
		if table == "" || strings.HasPrefix(table, "train_") {
			return
		}
		add("sql", runtimeImportPosition(root, fset, lit.Pos()), fmt.Sprintf("Table(%q) must use a train_* table name", table))
	case "Raw", "Exec", "Query", "QueryRow", "QueryContext", "ExecContext":
		for _, arg := range call.Args {
			lit, ok := arg.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			value := strings.TrimSpace(runtimeImportUnquote(lit))
			if runtimeImportLegacyName.MatchString(value) {
				add("sql", runtimeImportPosition(root, fset, lit.Pos()), fmt.Sprintf("%s argument %q uses a legacy table name; use train_* tables", callee, value))
				continue
			}
			if !runtimeImportLooksLikeSQL(value) {
				if matched := runtimeImportLegacySQL.FindString(value); matched != "" {
					add("sql", runtimeImportPosition(root, fset, lit.Pos()), fmt.Sprintf("%s SQL argument uses a legacy un-prefixed table (matched %q); use train_* tables", callee, matched))
				}
			}
		}
	}
}

func runtimeImportCheckEnvCall(root string, fset *token.FileSet, pos token.Pos, callee string, args []ast.Expr, add func(kind, pos, msg string)) {
	position := runtimeImportPosition(root, fset, pos)
	if runtimeImportIsEnvDumpGetter(callee) {
		add("token", position, fmt.Sprintf("%s reads the whole process environment, including GitHub token variables", callee))
		return
	}
	for _, arg := range args {
		switch a := arg.(type) {
		case *ast.BasicLit:
			if a.Kind != token.STRING {
				continue
			}
			value := runtimeImportUnquote(a)
			if runtimeImportIsTokenEnvName(value) {
				add("token", position, fmt.Sprintf("%s reads GitHub token environment variable %q", callee, value))
			}
		case *ast.Ident:
			if runtimeImportEnvIdent.MatchString(a.Name) {
				add("token", position, fmt.Sprintf("%s uses token-like environment variable identifier %q", callee, a.Name))
			}
		}
	}
}

func runtimeImportCallRunsGit(call *ast.CallExpr) bool {
	if call == nil || len(call.Args) == 0 {
		return false
	}
	arg := call.Args[0]
	for {
		switch inner := arg.(type) {
		case *ast.BasicLit:
			value := strings.TrimSpace(runtimeImportUnquote(inner))
			return value == "git" || path.Base(value) == "git"
		case *ast.ParenExpr:
			arg = inner.X
			continue
		default:
			return false
		}
	}
}

func TestRuntimeImportGuardPatterns(t *testing.T) {
	legacySQL := []string{
		"SELECT * FROM events",
		"SELECT * FROM train_targets JOIN actions ON actions.target = train_targets.target",
		`INSERT INTO "segments" (branch) VALUES (?)`,
		"UPDATE targets SET next_base = ?",
		"DELETE FROM `check_runs` WHERE id = ?",
		"SELECT 1 FROM main.failures",
		"CREATE TABLE IF NOT EXISTS segments (id integer)",
		"SELECT * FROM workflow_runs WHERE id IN (SELECT id FROM runs)",
		"SELECT EXISTS(SELECT 1 FROM events WHERE id = ?)",
		"REFERENCES actions (id)",
		"CREATE INDEX idx_segments_target ON segments (target)",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_actions ON main.actions (id)",
		"CREATE TRIGGER trg_events AFTER INSERT ON events BEGIN SELECT 1; END",
		"CREATE TRIGGER trg_actions BEFORE DELETE ON `actions` BEGIN SELECT 1; END",
		"SELECT * FROM train_segments JOIN segments ON segments.id = train_segments.id",
	}
	for _, sql := range legacySQL {
		if !runtimeImportLegacySQL.MatchString(sql) {
			t.Errorf("legacy SQL guard did not match %q", sql)
		}
		if runtimeImportLegacySQLInLiteral(sql) == "" {
			t.Errorf("legacy SQL literal guard did not match %q", sql)
		}
	}
	trainSQL := []string{
		"SELECT * FROM train_events",
		"INSERT INTO train_actions (repo, target) VALUES (?, ?)",
		"UPDATE train_segments SET state = ?",
		"CREATE TABLE train_check_runs (id integer)",
		"SELECT * FROM train_failures",
		"REFERENCES train_segments (id)",
		"CREATE INDEX idx_train_segments ON train_segments (target)",
		"CREATE TRIGGER trg_train_events AFTER INSERT ON train_events BEGIN SELECT 1; END",
		"SELECT * FROM train_targets JOIN train_segments ON train_segments.id = train_targets.id",
	}
	for _, sql := range trainSQL {
		if match := runtimeImportLegacySQL.FindString(sql); match != "" {
			t.Errorf("legacy SQL guard matched train_* SQL %q via %q", sql, match)
		}
		if match := runtimeImportLegacySQLInLiteral(sql); match != "" {
			t.Errorf("legacy SQL literal guard matched train_* SQL %q via %q", sql, match)
		}
	}
	prose := []string{
		"failed to update targets",
		"failed to delete from events",
		"cannot insert into actions",
		"could not join segments",
		"error updating runs table",
	}
	for _, text := range prose {
		if match := runtimeImportLegacySQLInLiteral(text); match != "" {
			t.Errorf("legacy SQL literal guard matched prose %q via %q", text, match)
		}
	}
	for _, name := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "MERGE_TRAIN_GITHUB_TOKEN", "GITHUB_PAT"} {
		if !runtimeImportIsTokenEnvName(name) {
			t.Errorf("token environment pattern did not match %q", name)
		}
	}
	for _, name := range []string{"HOME", "PATH", "GITHUB_API", "GITHUB_REPOSITORY", "TOKEN_BUCKET_SIZE"} {
		if runtimeImportIsTokenEnvName(name) {
			t.Errorf("token environment pattern unexpectedly matched %q", name)
		}
	}
}

func TestRuntimeImportGuardBypassPatterns(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		kind    string
		wantHit bool
	}{
		{
			name:    "blank os/exec import",
			src:     "package train\n\nimport _ \"os/exec\"\n",
			kind:    "exec",
			wantHit: true,
		},
		{
			name:    "aliased os/exec import",
			src:     "package train\n\nimport e \"os/exec\"\n\nvar _ = e.Command\n",
			kind:    "exec",
			wantHit: true,
		},
		{
			name:    "os.Environ without token arguments",
			src:     "package train\n\nimport \"os\"\n\nfunc f() { _ = os.Environ() }\n",
			kind:    "token",
			wantHit: true,
		},
		{
			name:    "syscall.Environ without token arguments",
			src:     "package train\n\nimport \"syscall\"\n\nfunc f() { _ = syscall.Environ() }\n",
			kind:    "token",
			wantHit: true,
		},
		{
			name:    "dot-imported Environ without token arguments",
			src:     "package train\n\nimport . \"os\"\n\nfunc f() { _ = Environ() }\n",
			kind:    "token",
			wantHit: true,
		},
		{
			name:    "prose string literal is not SQL",
			src:     "package train\n\nconst msg = \"failed to update targets\"\n",
			kind:    "sql",
			wantHit: false,
		},
		{
			name:    "SQL-shaped index literal is reported",
			src:     "package train\n\nconst q = \"CREATE INDEX idx ON segments (target)\"\n",
			kind:    "sql",
			wantHit: true,
		},
		{
			name:    "SQL-shaped trigger literal is reported",
			src:     "package train\n\nconst q = \"CREATE TRIGGER trg AFTER INSERT ON events BEGIN SELECT 1; END\"\n",
			kind:    "sql",
			wantHit: true,
		},
		{
			name:    "raw SQL fragment argument is reported",
			src:     "package train\n\nimport \"database/sql\"\n\nfunc f(db *sql.DB) { _, _ = db.Exec(\"JOIN segments ON segments.id = 1\") }\n",
			kind:    "sql",
			wantHit: true,
		},
		{
			name:    "normal env getter with safe argument is allowed",
			src:     "package train\n\nimport \"os\"\n\nfunc f() string { return os.Getenv(\"HOME\") }\n",
			kind:    "token",
			wantHit: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			violations, err := runtimeImportScanSource("bypass.go", tc.src)
			if err != nil {
				t.Fatalf("scanning source: %v", err)
			}
			var hits int
			for _, v := range violations {
				if v.kind == tc.kind {
					hits++
				}
			}
			if tc.wantHit && hits == 0 {
				t.Errorf("expected %s violation, got %+v", tc.kind, violations)
			}
			if !tc.wantHit && hits != 0 {
				t.Errorf("unexpected %s violation: %+v", tc.kind, violations)
			}
		})
	}
}
