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
	runtimeImportLegacySQL  = regexp.MustCompile(`(?is)\b(?:FROM|INTO|UPDATE|JOIN|TABLE|IN|EXISTS|REFERENCES)\b\s*(?:\(\s*)?(?:OR\s+[A-Za-z_]+\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(?:main\s*\.\s*)?["\x60\[]?(?:workflow_runs|check_runs|failures|segments|actions|targets|events|runs)\b`)
	runtimeImportLegacyName = regexp.MustCompile(`(?i)^(?:workflow_runs|check_runs|failures|segments|actions|targets|events|runs)$`)
	runtimeImportEnvIdent   = regexp.MustCompile(`(?i)(token|secret)`)
)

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
	case "Getenv", "LookupEnv", "Environ":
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
		scanned := &runtimeImportScannedFile{
			rel:        filepath.ToSlash(rel),
			fset:       fset,
			file:       file,
			imports:    make(map[string]string),
			dotImports: make(map[string]bool),
		}
		for _, spec := range file.Imports {
			importPath, unquoteErr := strconv.Unquote(spec.Path.Value)
			if unquoteErr != nil {
				t.Fatalf("unquoting import %s in %s: %v", spec.Path.Value, p, unquoteErr)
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
			if importPath == "os/exec" {
				violations = append(violations, runtimeImportViolation{
					kind: "exec",
					pos:  runtimeImportPosition(root, fset, spec.Pos()),
					msg:  "imports os/exec; train production code must not spawn processes",
				})
			}
		}
		add := func(kind, pos, msg string) {
			violations = append(violations, runtimeImportViolation{kind: kind, pos: pos, msg: msg})
		}
		runtimeImportScanFile(root, scanned, add)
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
			if matched := runtimeImportLegacySQL.FindString(value); matched != "" {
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
			}
		}
	}
}

func runtimeImportCheckEnvCall(root string, fset *token.FileSet, pos token.Pos, callee string, args []ast.Expr, add func(kind, pos, msg string)) {
	position := runtimeImportPosition(root, fset, pos)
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
	}
	for _, sql := range legacySQL {
		if !runtimeImportLegacySQL.MatchString(sql) {
			t.Errorf("legacy SQL guard did not match %q", sql)
		}
	}
	trainSQL := []string{
		"SELECT * FROM train_events",
		"INSERT INTO train_actions (repo, target) VALUES (?, ?)",
		"UPDATE train_segments SET state = ?",
		"CREATE TABLE train_check_runs (id integer)",
		"SELECT * FROM train_failures",
		"REFERENCES train_segments (id)",
	}
	for _, sql := range trainSQL {
		if match := runtimeImportLegacySQL.FindString(sql); match != "" {
			t.Errorf("legacy SQL guard matched train_* SQL %q via %q", sql, match)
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
