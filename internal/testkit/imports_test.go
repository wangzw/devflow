package testkit

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/wangzw/devflow"

const (
	testkitImportPath            = modulePath + "/internal/testkit"
	statsImportPath              = modulePath + "/internal/stats"
	telemetryImportPath          = modulePath + "/internal/telemetry"
	externalImportPath           = modulePath + "/internal/external"
	externalGitHubImportPath     = modulePath + "/internal/external/github"
	externalGitHubRestImportPath = modulePath + "/internal/external/github/rest"
	externalGitImportPath        = modulePath + "/internal/external/git"
	trainImportPath              = modulePath + "/internal/train"
)

// businessPackages lists the business packages from highest to lowest in the dependency order.
var businessPackages = []string{"host", "dashboard", "observe", "stats", "telemetry", "reconcile", "notify", "ledger", "train", "session", "external"}

var commonPackages = []string{"clock", "apperr", "dbtx", "metrics", "worker"}

const (
	ruleTestkitTestOnly        = "testkit-test-only"
	ruleBusinessOrder          = "business-dependency-order"
	ruleStatsDependencies      = "stats-dependencies"
	ruleTelemetryDependencies  = "telemetry-dependencies"
	ruleCommonNoBusiness       = "common-no-business"
	ruleExternalInternal       = "external-internal-access"
	ruleOSExecRestricted       = "os-exec-restricted"
	ruleDeriveJudgeNoDatabase  = "derive-judge-no-database"
	ruleModuleImportClassified = "module-import-classified"
)

// importPair is one import edge. Importer is a package import path, or a repository-relative file path for file rules.
type importPair struct {
	importer string
	imported string
}

type violation struct {
	rule     string
	importer string
	imported string
}

func (v *violation) Error() string {
	return fmt.Sprintf("rule %s: importer %s imports %s", v.rule, v.importer, v.imported)
}

type importRule struct {
	name  string
	check func([]importPair) []violation
}

type packageClass int

const (
	packageUnknown packageClass = iota
	packageBusiness
	packageCommon
	packageTestkit
)

func classifyPackage(importPath string) (packageClass, string) {
	if isTestkitPackage(importPath) {
		return packageTestkit, "testkit"
	}
	owner, ok := internalOwner(importPath)
	if !ok {
		return packageUnknown, ""
	}
	if slices.Contains(businessPackages, owner) {
		return packageBusiness, owner
	}
	if slices.Contains(commonPackages, owner) {
		return packageCommon, owner
	}
	return packageUnknown, owner
}

func isTestkitPackage(importPath string) bool {
	return isPackageOrSubpackage(importPath, testkitImportPath)
}

func internalOwner(importPath string) (string, bool) {
	prefix := modulePath + "/internal/"
	if !strings.HasPrefix(importPath, prefix) {
		return "", false
	}
	owner, _, _ := strings.Cut(strings.TrimPrefix(importPath, prefix), "/")
	if owner == "" {
		return "", false
	}
	return owner, true
}

func businessRank(name string) (int, bool) {
	for i, p := range businessPackages {
		if p == name {
			return i, true
		}
	}
	return 0, false
}

func unknownInternalPackages(packages []string) []string {
	var unknown []string
	for _, p := range packages {
		if class, _ := classifyPackage(p); class == packageUnknown {
			unknown = append(unknown, p)
		}
	}
	sort.Strings(unknown)
	return unknown
}

func isPackageOrSubpackage(importPath, base string) bool {
	return importPath == base || strings.HasPrefix(importPath, base+"/")
}

func checkTestkitTestOnly(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if isPackageOrSubpackage(p.imported, testkitImportPath) && !isTestkitPackage(p.importer) {
			out = append(out, violation{ruleTestkitTestOnly, p.importer, p.imported})
		}
	}
	return out
}

func checkBusinessOrder(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		importerClass, importerName := classifyPackage(p.importer)
		if importerClass != packageBusiness {
			continue
		}
		importedClass, importedName := classifyPackage(p.imported)
		if importedClass != packageBusiness || importerName == importedName {
			continue
		}
		importerRank, _ := businessRank(importerName)
		importedRank, _ := businessRank(importedName)
		if importedRank < importerRank {
			out = append(out, violation{ruleBusinessOrder, p.importer, p.imported})
		}
	}
	return out
}

// statsForbiddenDependencies lists the business packages stats does not import: the layers above it and the modules it does not call.
var statsForbiddenDependencies = []string{"host", "dashboard", "observe", "notify"}

func checkStatsDependencies(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if !isPackageOrSubpackage(p.importer, statsImportPath) {
			continue
		}
		for _, dependency := range statsForbiddenDependencies {
			if isPackageOrSubpackage(p.imported, internalImport(dependency)) {
				out = append(out, violation{ruleStatsDependencies, p.importer, p.imported})
				break
			}
		}
	}
	return out
}

// telemetryForbiddenDependencies lists the business packages telemetry does not import: the layers above it and the modules it does not call.
var telemetryForbiddenDependencies = []string{"host", "dashboard", "observe", "reconcile", "notify", "external"}

func checkTelemetryDependencies(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if !isPackageOrSubpackage(p.importer, telemetryImportPath) {
			continue
		}
		for _, dependency := range telemetryForbiddenDependencies {
			if isPackageOrSubpackage(p.imported, internalImport(dependency)) {
				out = append(out, violation{ruleTelemetryDependencies, p.importer, p.imported})
				break
			}
		}
	}
	return out
}

func checkCommonNoBusiness(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		importerClass, _ := classifyPackage(p.importer)
		if importerClass != packageCommon {
			continue
		}
		importedClass, _ := classifyPackage(p.imported)
		if importedClass == packageBusiness {
			out = append(out, violation{ruleCommonNoBusiness, p.importer, p.imported})
		}
	}
	return out
}

func checkExternalInternalAccess(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if isTestkitPackage(p.importer) {
			continue
		}
		// The train module may import the shared GitHub REST client, but not the
		// raw external/github or external/git packages.
		if isPackageOrSubpackage(p.importer, trainImportPath) &&
			isPackageOrSubpackage(p.imported, externalGitHubRestImportPath) {
			continue
		}
		restricted := isPackageOrSubpackage(p.imported, externalGitHubImportPath) ||
			isPackageOrSubpackage(p.imported, externalGitImportPath)
		if restricted && !isPackageOrSubpackage(p.importer, externalImportPath) {
			out = append(out, violation{ruleExternalInternal, p.importer, p.imported})
		}
	}
	return out
}

func checkOSExecRestricted(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if p.imported != "os/exec" {
			continue
		}
		if isTestkitPackage(p.importer) || p.importer == externalGitImportPath || p.importer == externalGitHubImportPath || p.importer == externalGitHubRestImportPath {
			continue
		}
		out = append(out, violation{ruleOSExecRestricted, p.importer, p.imported})
	}
	return out
}

func checkDeriveJudgeNoDatabase(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if !isDeriveOrJudgeFile(p.importer) {
			continue
		}
		if isPackageOrSubpackage(p.imported, "gorm.io/gorm") ||
			isPackageOrSubpackage(p.imported, "database/sql") ||
			isPackageOrSubpackage(p.imported, internalImport("dbtx")) {
			out = append(out, violation{ruleDeriveJudgeNoDatabase, p.importer, p.imported})
		}
	}
	return out
}

func checkModuleImportClassified(pairs []importPair, scannedPackages []string) []violation {
	scanned := make(map[string]struct{}, len(scannedPackages))
	for _, pkg := range scannedPackages {
		scanned[pkg] = struct{}{}
	}
	var out []violation
	for _, p := range pairs {
		if isTestkitPackage(p.importer) || !isPackageOrSubpackage(p.imported, modulePath) {
			continue
		}
		if _, ok := scanned[p.imported]; ok {
			if class, _ := classifyPackage(p.imported); class != packageUnknown {
				continue
			}
		}
		out = append(out, violation{ruleModuleImportClassified, p.importer, p.imported})
	}
	return out
}

func isDeriveOrJudgeFile(file string) bool {
	file = path.Clean(filepath.ToSlash(file))
	base := path.Base(file)
	if strings.HasSuffix(base, "_test.go") {
		return false
	}
	dir := path.Dir(file)
	switch dir {
	case "internal/ledger":
		return strings.HasPrefix(base, "derive_") && strings.HasSuffix(base, ".go")
	case "internal/reconcile":
		return strings.HasPrefix(base, "judge_") && strings.HasSuffix(base, ".go")
	default:
		return false
	}
}

var packageRules = []importRule{
	{ruleTestkitTestOnly, checkTestkitTestOnly},
	{ruleBusinessOrder, checkBusinessOrder},
	{ruleStatsDependencies, checkStatsDependencies},
	{ruleTelemetryDependencies, checkTelemetryDependencies},
	{ruleCommonNoBusiness, checkCommonNoBusiness},
	{ruleExternalInternal, checkExternalInternalAccess},
	{ruleOSExecRestricted, checkOSExecRestricted},
}

func checkPackageImports(pairs []importPair, scannedPackages []string) []violation {
	var out []violation
	for _, rule := range packageRules {
		out = append(out, rule.check(pairs)...)
	}
	return append(out, checkModuleImportClassified(pairs, scannedPackages)...)
}

func checkFileImports(pairs []importPair) []violation {
	return checkDeriveJudgeNoDatabase(pairs)
}

type repositoryScan struct {
	productionPackages []string
	internalPackages   []string
	packagePairs       []importPair
	filePairs          []importPair
}

func scanRepository(root string) (repositoryScan, error) {
	packageImports := map[string]map[string]struct{}{}
	packageSet := map[string]struct{}{}
	internalSet := map[string]struct{}{}
	files := map[string][]string{}

	err := filepath.WalkDir(root, func(filePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, filePath)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if entry.IsDir() {
			if filePath != root {
				name := entry.Name()
				if name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
					return filepath.SkipDir
				}
			}
			return nil
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return nil
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		dir := path.Dir(relSlash)
		importPath := modulePath
		if dir != "." {
			importPath = modulePath + "/" + dir
		}
		if dir == "internal" || strings.HasPrefix(dir, "internal/") {
			internalSet[importPath] = struct{}{}
		}
		if strings.HasSuffix(name, "_test.go") {
			return nil
		}
		imports, err := parseFileImports(filePath)
		if err != nil {
			return err
		}
		packageSet[importPath] = struct{}{}
		if _, ok := packageImports[importPath]; !ok {
			packageImports[importPath] = map[string]struct{}{}
		}
		files[relSlash] = imports
		for _, imp := range imports {
			packageImports[importPath][imp] = struct{}{}
			if imp == modulePath+"/internal" || strings.HasPrefix(imp, modulePath+"/internal/") {
				internalSet[imp] = struct{}{}
			}
		}
		return nil
	})
	if err != nil {
		return repositoryScan{}, err
	}

	scan := repositoryScan{
		productionPackages: sortedKeys(packageSet),
		internalPackages:   sortedKeys(internalSet),
	}
	for _, pkg := range scan.productionPackages {
		for _, imp := range sortedKeys(packageImports[pkg]) {
			scan.packagePairs = append(scan.packagePairs, importPair{pkg, imp})
		}
	}
	filePaths := make([]string, 0, len(files))
	for rel := range files {
		filePaths = append(filePaths, rel)
	}
	sort.Strings(filePaths)
	for _, rel := range filePaths {
		for _, imp := range files[rel] {
			scan.filePairs = append(scan.filePairs, importPair{rel, imp})
		}
	}
	return scan, nil
}

func parseFileImports(filePath string) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filePath, nil, parser.ImportsOnly)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", filePath, err)
	}
	imports := make([]string, 0, len(file.Imports))
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("unquote import in %s: %w", filePath, err)
		}
		imports = append(imports, importPath)
	}
	sort.Strings(imports)
	return imports, nil
}

func sortedKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func internalImport(parts ...string) string {
	return modulePath + "/internal/" + strings.Join(parts, "/")
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate imports_test.go")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(filename), "..", ".."))
}

type ruleCase struct {
	name      string
	pair      importPair
	violating bool
}

func runRuleCases(t *testing.T, rule string, check func([]importPair) []violation, cases []ruleCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := check([]importPair{tc.pair})
			if !tc.violating {
				if len(got) != 0 {
					t.Fatalf("got %v, want no violation", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("got %v, want exactly one violation", got)
			}
			v := got[0]
			if v.rule != rule || v.importer != tc.pair.importer || v.imported != tc.pair.imported {
				t.Errorf("violation = %+v, want rule %s for %s importing %s", v, rule, tc.pair.importer, tc.pair.imported)
			}
			message := v.Error()
			for _, want := range []string{rule, tc.pair.importer, tc.pair.imported} {
				if !strings.Contains(message, want) {
					t.Errorf("error %q does not name %q", message, want)
				}
			}
		})
	}
}

// TestTestkitTestOnlyRule checks that production code outside testkit cannot import testkit or its subpackages.
func TestTestkitTestOnlyRule(t *testing.T) {
	runRuleCases(t, ruleTestkitTestOnly, checkTestkitTestOnly, []ruleCase{
		{"host imports ledger", importPair{internalImport("host"), internalImport("ledger")}, false},
		{"testkit imports subpackage", importPair{internalImport("testkit"), internalImport("testkit", "harness")}, false},
		{"testkit subpackage imports testkit", importPair{internalImport("testkit", "harness"), internalImport("testkit")}, false},
		{"host imports testkit", importPair{internalImport("host"), internalImport("testkit")}, true},
		{"host imports testkit subpackage", importPair{internalImport("host"), internalImport("testkit", "harness")}, true},
		{"clock imports testkit", importPair{internalImport("clock"), internalImport("testkit")}, true},
		{"command imports testkit", importPair{modulePath + "/cmd/devflow", internalImport("testkit")}, true},
		{"outside module imports testkit", importPair{"example.com/other", internalImport("testkit")}, true},
	})
}

// TestBusinessOrderRule checks that business packages only import business packages below them.
func TestBusinessOrderRule(t *testing.T) {
	runRuleCases(t, ruleBusinessOrder, checkBusinessOrder, []ruleCase{
		{"host imports dashboard", importPair{internalImport("host"), internalImport("dashboard")}, false},
		{"host imports external", importPair{internalImport("host"), internalImport("external")}, false},
		{"external subpackage imports sibling", importPair{internalImport("external", "git"), internalImport("external", "github")}, false},
		{"ledger imports own subpackage", importPair{internalImport("ledger"), internalImport("ledger", "derive")}, false},
		{"host imports common package", importPair{internalImport("host"), internalImport("clock")}, false},
		{"testkit imports host", importPair{internalImport("testkit"), internalImport("host")}, false},
		{"testkit subpackage imports notify", importPair{internalImport("testkit", "harness"), internalImport("notify")}, false},
		{"command imports business package", importPair{modulePath + "/cmd/devflow", internalImport("host")}, false},
		{"host imports standard library", importPair{internalImport("host"), "fmt"}, false},
		{"external imports ledger", importPair{internalImport("external"), internalImport("ledger")}, true},
		{"dashboard imports host", importPair{internalImport("dashboard"), internalImport("host")}, true},
		{"external subpackage imports ledger", importPair{internalImport("external", "git"), internalImport("ledger")}, true},
		{"notify imports reconcile", importPair{internalImport("notify"), internalImport("reconcile")}, true},
		{"dashboard imports stats", importPair{internalImport("dashboard"), internalImport("stats")}, false},
		{"stats imports telemetry", importPair{internalImport("stats"), internalImport("telemetry")}, false},
		{"stats imports notify", importPair{internalImport("stats"), internalImport("notify")}, false},
		{"dashboard imports telemetry", importPair{internalImport("dashboard"), internalImport("telemetry")}, false},
		{"telemetry imports session", importPair{internalImport("telemetry"), internalImport("session")}, false},
		{"telemetry imports external", importPair{internalImport("telemetry"), internalImport("external")}, false},
		{"telemetry imports stats", importPair{internalImport("telemetry"), internalImport("stats")}, true},
		{"reconcile imports telemetry", importPair{internalImport("reconcile"), internalImport("telemetry")}, true},
		{"host imports train", importPair{internalImport("host"), trainImportPath}, false},
		{"host imports observe", importPair{internalImport("host"), internalImport("observe")}, false},
		{"dashboard imports observe", importPair{internalImport("dashboard"), internalImport("observe")}, false},
		{"observe imports stats", importPair{internalImport("observe"), internalImport("stats")}, false},
		{"observe imports train", importPair{internalImport("observe"), trainImportPath}, false},
		{"observe imports external", importPair{internalImport("observe"), internalImport("external")}, false},
		{"observe imports dashboard", importPair{internalImport("observe"), internalImport("dashboard")}, true},
		{"observe imports host", importPair{internalImport("observe"), internalImport("host")}, true},
		{"stats imports observe", importPair{internalImport("stats"), internalImport("observe")}, true},
		{"train imports session", importPair{trainImportPath, internalImport("session")}, false},
		{"train imports external", importPair{trainImportPath, internalImport("external")}, false},
		{"train imports apperr", importPair{trainImportPath, internalImport("apperr")}, false},
		{"train imports github rest", importPair{trainImportPath, externalGitHubRestImportPath}, false},
		{"train imports ledger", importPair{trainImportPath, internalImport("ledger")}, true},
		{"train subpackage imports ledger", importPair{trainImportPath + "/store", internalImport("ledger")}, true},
		{"session imports train", importPair{internalImport("session"), trainImportPath}, true},
		{"external imports train", importPair{internalImport("external"), trainImportPath}, true},
	})
}

// TestStatsDependenciesRule checks that stats does not import higher layers or the business modules it does not call.
func TestStatsDependenciesRule(t *testing.T) {
	runRuleCases(t, ruleStatsDependencies, checkStatsDependencies, []ruleCase{
		{"stats imports ledger", importPair{internalImport("stats"), internalImport("ledger")}, false},
		{"stats imports external", importPair{internalImport("stats"), internalImport("external")}, false},
		{"stats imports reconcile", importPair{internalImport("stats"), internalImport("reconcile")}, false},
		{"stats imports telemetry", importPair{internalImport("stats"), internalImport("telemetry")}, false},
		{"stats imports session", importPair{internalImport("stats"), internalImport("session")}, false},
		{"stats imports clock", importPair{internalImport("stats"), internalImport("clock")}, false},
		{"stats imports dbtx", importPair{internalImport("stats"), internalImport("dbtx")}, false},
		{"stats imports standard library", importPair{internalImport("stats"), "time"}, false},
		{"stats imports own subpackage", importPair{internalImport("stats"), internalImport("stats", "store")}, false},
		{"stats imports ledger subpackage", importPair{internalImport("stats"), internalImport("ledger", "derive")}, false},
		{"dashboard imports stats", importPair{internalImport("dashboard"), internalImport("stats")}, false},
		{"telemetry imports ledger", importPair{internalImport("telemetry"), internalImport("ledger")}, false},
		{"command imports ledger", importPair{modulePath + "/cmd/devflow", internalImport("ledger")}, false},
		{"stats imports host", importPair{internalImport("stats"), internalImport("host")}, true},
		{"stats imports dashboard", importPair{internalImport("stats"), internalImport("dashboard")}, true},
		{"stats imports observe", importPair{internalImport("stats"), internalImport("observe")}, true},
		{"stats imports notify", importPair{internalImport("stats"), internalImport("notify")}, true},
		{"stats subpackage imports notify", importPair{internalImport("stats", "store"), internalImport("notify")}, true},
	})
}

// TestStatsImportViolation checks that the combined package check reports stats importing notify.
func TestStatsImportViolation(t *testing.T) {
	pairs := []importPair{{internalImport("stats"), internalImport("notify")}}
	got := checkPackageImports(pairs, []string{statsImportPath, internalImport("notify")})
	if len(got) != 1 {
		t.Fatalf("checkPackageImports = %v, want one stats-dependencies violation", got)
	}
	v := got[0]
	if v.rule != ruleStatsDependencies || v.importer != internalImport("stats") || v.imported != internalImport("notify") {
		t.Fatalf("violation = %+v, want stats-dependencies for stats importing notify", v)
	}
}

// TestTelemetryDependenciesRule checks that telemetry does not import higher layers or the business modules it does not call.
func TestTelemetryDependenciesRule(t *testing.T) {
	runRuleCases(t, ruleTelemetryDependencies, checkTelemetryDependencies, []ruleCase{
		{"telemetry imports session", importPair{internalImport("telemetry"), internalImport("session")}, false},
		{"telemetry imports clock", importPair{internalImport("telemetry"), internalImport("clock")}, false},
		{"telemetry imports dbtx", importPair{internalImport("telemetry"), internalImport("dbtx")}, false},
		{"telemetry imports standard library", importPair{internalImport("telemetry"), "time"}, false},
		{"telemetry imports own subpackage", importPair{internalImport("telemetry"), internalImport("telemetry", "store")}, false},
		{"dashboard imports telemetry", importPair{internalImport("dashboard"), internalImport("telemetry")}, false},
		{"reconcile imports ledger", importPair{internalImport("reconcile"), internalImport("ledger")}, false},
		{"command imports ledger", importPair{modulePath + "/cmd/devflow", internalImport("ledger")}, false},
		{"telemetry imports host", importPair{internalImport("telemetry"), internalImport("host")}, true},
		{"telemetry imports dashboard", importPair{internalImport("telemetry"), internalImport("dashboard")}, true},
		{"telemetry imports observe", importPair{internalImport("telemetry"), internalImport("observe")}, true},
		{"telemetry imports reconcile", importPair{internalImport("telemetry"), internalImport("reconcile")}, true},
		{"telemetry imports notify", importPair{internalImport("telemetry"), internalImport("notify")}, true},
		{"telemetry imports ledger", importPair{internalImport("telemetry"), internalImport("ledger")}, false},
		{"telemetry imports ledger subpackage", importPair{internalImport("telemetry"), internalImport("ledger", "derive")}, false},
		{"telemetry imports external", importPair{internalImport("telemetry"), internalImport("external")}, true},
		{"telemetry imports external subpackage", importPair{internalImport("telemetry"), internalImport("external", "github")}, true},
		{"telemetry subpackage imports reconcile", importPair{internalImport("telemetry", "store"), internalImport("reconcile")}, true},
	})
}

// TestTelemetryExternalImportViolation checks that the combined package check reports telemetry importing external.
func TestTelemetryExternalImportViolation(t *testing.T) {
	pairs := []importPair{{internalImport("telemetry"), internalImport("external")}}
	got := checkPackageImports(pairs, []string{externalImportPath})
	if len(got) != 1 {
		t.Fatalf("checkPackageImports = %v, want one telemetry-dependencies violation", got)
	}
	v := got[0]
	if v.rule != ruleTelemetryDependencies || v.importer != internalImport("telemetry") || v.imported != internalImport("external") {
		t.Fatalf("violation = %+v, want telemetry-dependencies for telemetry importing external", v)
	}
}

// TestCommonPackagesNoBusinessRule checks that common packages cannot import business packages.
func TestCommonPackagesNoBusinessRule(t *testing.T) {
	runRuleCases(t, ruleCommonNoBusiness, checkCommonNoBusiness, []ruleCase{
		{"clock imports standard library", importPair{internalImport("clock"), "time"}, false},
		{"testkit imports clock", importPair{internalImport("testkit"), internalImport("clock")}, false},
		{"testkit imports host", importPair{internalImport("testkit"), internalImport("host")}, false},
		{"testkit subpackage imports notify", importPair{internalImport("testkit", "harness"), internalImport("notify")}, false},
		{"business imports common", importPair{internalImport("host"), internalImport("clock")}, false},
		{"clock imports ledger", importPair{internalImport("clock"), internalImport("ledger")}, true},
		{"apperr imports external", importPair{internalImport("apperr"), internalImport("external")}, true},
		{"dbtx imports session", importPair{internalImport("dbtx"), internalImport("session")}, true},
		{"metrics imports standard library", importPair{internalImport("metrics"), "time"}, false},
		{"business imports metrics", importPair{internalImport("host"), internalImport("metrics")}, false},
		{"observe imports metrics", importPair{internalImport("observe"), internalImport("metrics")}, false},
		{"metrics imports observe", importPair{internalImport("metrics"), internalImport("observe")}, true},
		{"observe imports dbtx", importPair{internalImport("observe"), internalImport("dbtx")}, false},
		{"metrics imports ledger", importPair{internalImport("metrics"), internalImport("ledger")}, true},
		{"worker imports reconcile", importPair{internalImport("worker"), internalImport("reconcile")}, true},
	})
}

// TestExternalInternalAccessRule checks that, outside internal/testkit, production code imports external's github and git packages only from external and its subpackages, except that train may import the shared github/rest client.
func TestExternalInternalAccessRule(t *testing.T) {
	runRuleCases(t, ruleExternalInternal, checkExternalInternalAccess, []ruleCase{
		{"external imports github", importPair{internalImport("external"), internalImport("external", "github")}, false},
		{"external imports git", importPair{internalImport("external"), internalImport("external", "git")}, false},
		{"external imports github rest", importPair{internalImport("external"), externalGitHubRestImportPath}, false},
		{"external subpackage imports github", importPair{internalImport("external", "client"), internalImport("external", "github")}, false},
		{"github imports git", importPair{internalImport("external", "github"), internalImport("external", "git")}, false},
		{"ledger imports external", importPair{internalImport("ledger"), internalImport("external")}, false},
		{"train imports github rest", importPair{trainImportPath, externalGitHubRestImportPath}, false},
		{"train subpackage imports github rest", importPair{trainImportPath + "/github", externalGitHubRestImportPath}, false},
		{"observe imports external", importPair{internalImport("observe"), internalImport("external")}, false},
		{"testkit imports github", importPair{internalImport("testkit"), internalImport("external", "github")}, false},
		{"testkit subpackage imports git", importPair{internalImport("testkit", "harness"), internalImport("external", "git")}, false},
		{"ledger imports github", importPair{internalImport("ledger"), internalImport("external", "github")}, true},
		{"host imports git", importPair{internalImport("host"), internalImport("external", "git")}, true},
		{"train imports github", importPair{trainImportPath, externalGitHubImportPath}, true},
		{"train imports github subpackage", importPair{trainImportPath, internalImport("external", "github", "client")}, true},
		{"train imports git", importPair{trainImportPath, externalGitImportPath}, true},
		{"train subpackage imports git", importPair{trainImportPath + "/github", externalGitImportPath}, true},
		{"ledger imports github rest", importPair{internalImport("ledger"), externalGitHubRestImportPath}, true},
		{"observe imports github", importPair{internalImport("observe"), externalGitHubImportPath}, true},
		{"observe imports github rest", importPair{internalImport("observe"), externalGitHubRestImportPath}, true},
		{"observe imports git", importPair{internalImport("observe"), externalGitImportPath}, true},
		{"host imports github rest", importPair{internalImport("host"), externalGitHubRestImportPath}, true},
		{"clock imports github rest", importPair{internalImport("clock"), externalGitHubRestImportPath}, true},
		{"command imports github rest", importPair{modulePath + "/cmd/devflow", externalGitHubRestImportPath}, true},
		{"command imports github", importPair{modulePath + "/cmd/devflow", internalImport("external", "github")}, true},
		{"ledger imports github subpackage", importPair{internalImport("ledger"), internalImport("external", "github", "client")}, true},
	})
}

// TestOSExecRestrictionRule checks that, outside internal/testkit, production code imports os/exec only from external/git, external/github and, temporarily, external/github/rest.
func TestOSExecRestrictionRule(t *testing.T) {
	runRuleCases(t, ruleOSExecRestricted, checkOSExecRestricted, []ruleCase{
		{"git imports os/exec", importPair{internalImport("external", "git"), "os/exec"}, false},
		{"github imports os/exec", importPair{internalImport("external", "github"), "os/exec"}, false},
		{"github rest imports os/exec", importPair{externalGitHubRestImportPath, "os/exec"}, false},
		{"git imports os", importPair{internalImport("external", "git"), "os"}, false},
		{"ledger imports os", importPair{internalImport("ledger"), "os"}, false},
		{"testkit imports os/exec", importPair{internalImport("testkit"), "os/exec"}, false},
		{"testkit subpackage imports os/exec", importPair{internalImport("testkit", "sandbox"), "os/exec"}, false},
		{"external imports os/exec", importPair{internalImport("external"), "os/exec"}, true},
		{"github subpackage imports os/exec", importPair{internalImport("external", "github", "client"), "os/exec"}, true},
		{"github rest subpackage imports os/exec", importPair{externalGitHubRestImportPath + "/sub", "os/exec"}, true},
		{"train imports os/exec", importPair{trainImportPath, "os/exec"}, true},
		{"ledger imports os/exec", importPair{internalImport("ledger"), "os/exec"}, true},
		{"host imports os/exec", importPair{internalImport("host"), "os/exec"}, true},
		{"command imports os/exec", importPair{modulePath + "/cmd/devflow", "os/exec"}, true},
	})
}

// TestDeriveJudgeNoDatabaseRule checks that derive and judge files do not import gorm, database/sql, or dbtx.
func TestDeriveJudgeNoDatabaseRule(t *testing.T) {
	runRuleCases(t, ruleDeriveJudgeNoDatabase, checkDeriveJudgeNoDatabase, []ruleCase{
		{"derive imports ledger", importPair{"internal/ledger/derive_state.go", internalImport("ledger")}, false},
		{"derive imports time", importPair{"internal/ledger/derive_state.go", "time"}, false},
		{"ledger non-derive imports gorm", importPair{"internal/ledger/store.go", "gorm.io/gorm"}, false},
		{"ledger non-derive imports dbtx", importPair{"internal/ledger/store.go", internalImport("dbtx")}, false},
		{"reconcile non-judge imports sql", importPair{"internal/reconcile/state.go", "database/sql"}, false},
		{"derive test imports gorm", importPair{"internal/ledger/derive_state_test.go", "gorm.io/gorm"}, false},
		{"derive test imports dbtx", importPair{"internal/ledger/derive_state_test.go", internalImport("dbtx")}, false},
		{"other package derive file imports gorm", importPair{"internal/notify/derive_state.go", "gorm.io/gorm"}, false},
		{"other package derive file imports dbtx", importPair{"internal/notify/derive_state.go", internalImport("dbtx")}, false},
		{"derive imports gorm", importPair{"internal/ledger/derive_state.go", "gorm.io/gorm"}, true},
		{"derive imports sql", importPair{"internal/ledger/derive_state.go", "database/sql"}, true},
		{"derive imports dbtx", importPair{"internal/ledger/derive_state.go", internalImport("dbtx")}, true},
		{"derive imports dbtx subpackage", importPair{"internal/ledger/derive_state.go", internalImport("dbtx", "tx")}, true},
		{"derive imports gorm subpackage", importPair{"internal/ledger/derive_state.go", "gorm.io/gorm/clause"}, true},
		{"judge imports gorm", importPair{"internal/reconcile/judge_rules.go", "gorm.io/gorm"}, true},
		{"judge imports sql", importPair{"internal/reconcile/judge_rules.go", "database/sql"}, true},
		{"judge imports dbtx", importPair{"internal/reconcile/judge_rules.go", internalImport("dbtx")}, true},
		{"judge imports sql subpackage", importPair{"internal/reconcile/judge_rules.go", "database/sql/driver"}, true},
	})
}

// TestModuleImportClassifiedRule checks that production code only imports module packages that were scanned and classified.
func TestModuleImportClassifiedRule(t *testing.T) {
	scanned := []string{
		internalImport("host"),
		internalImport("ledger"),
		internalImport("clock"),
		internalImport("testkit"),
		externalGitHubRestImportPath,
		modulePath + "/cmd/devflow",
		modulePath + "/pkg/bridge",
	}
	check := func(pairs []importPair) []violation {
		return checkModuleImportClassified(pairs, scanned)
	}
	runRuleCases(t, ruleModuleImportClassified, check, []ruleCase{
		{"ledger imports scanned business package", importPair{internalImport("ledger"), internalImport("host")}, false},
		{"ledger imports scanned common package", importPair{internalImport("ledger"), internalImport("clock")}, false},
		{"ledger imports scanned github rest", importPair{internalImport("ledger"), externalGitHubRestImportPath}, false},
		{"ledger imports standard library", importPair{internalImport("ledger"), "fmt"}, false},
		{"ledger imports external module", importPair{internalImport("ledger"), "example.com/other"}, false},
		{"testkit imports unclassified package", importPair{internalImport("testkit"), modulePath + "/pkg/bridge"}, false},
		{"testkit imports unscanned package", importPair{internalImport("testkit"), internalImport("ledger", "testdata", "run")}, false},
		{"ledger imports scanned unclassified package", importPair{internalImport("ledger"), modulePath + "/pkg/bridge"}, true},
		{"ledger imports unscanned testdata package", importPair{internalImport("ledger"), internalImport("ledger", "testdata", "run")}, true},
		{"ledger imports unscanned internal package", importPair{internalImport("ledger"), internalImport("billing")}, true},
		{"ledger imports scanned unclassified command", importPair{internalImport("ledger"), modulePath + "/cmd/devflow"}, true},
		{"command imports unscanned package", importPair{modulePath + "/cmd/devflow", internalImport("missing")}, true},
	})
}

// TestClassifyInternalPackage checks how internal import paths map to business, common, testkit and unknown packages.
func TestClassifyInternalPackage(t *testing.T) {
	cases := []struct {
		importPath string
		wantClass  packageClass
		wantOwner  string
	}{
		{internalImport("host"), packageBusiness, "host"},
		{internalImport("stats"), packageBusiness, "stats"},
		{internalImport("observe"), packageBusiness, "observe"},
		{internalImport("telemetry"), packageBusiness, "telemetry"},
		{trainImportPath, packageBusiness, "train"},
		{internalImport("external", "github"), packageBusiness, "external"},
		{externalGitHubRestImportPath, packageBusiness, "external"},
		{internalImport("clock"), packageCommon, "clock"},
		{internalImport("apperr"), packageCommon, "apperr"},
		{internalImport("metrics"), packageCommon, "metrics"},
		{internalImport("testkit"), packageTestkit, "testkit"},
		{internalImport("testkit", "harness"), packageTestkit, "testkit"},
		{internalImport("billing"), packageUnknown, "billing"},
		{modulePath + "/pkg/bridge", packageUnknown, ""},
		{modulePath + "/internal", packageUnknown, ""},
		{"example.com/other/internal/host", packageUnknown, ""},
	}
	for _, tc := range cases {
		t.Run(tc.importPath, func(t *testing.T) {
			class, owner := classifyPackage(tc.importPath)
			if class != tc.wantClass || owner != tc.wantOwner {
				t.Errorf("classifyPackage(%q) = (%v, %q), want (%v, %q)", tc.importPath, class, owner, tc.wantClass, tc.wantOwner)
			}
		})
	}
}

// TestUnknownInternalPackages checks that unclassified internal packages are reported and known ones are filtered out.
func TestUnknownInternalPackages(t *testing.T) {
	got := unknownInternalPackages([]string{
		internalImport("testkit"),
		internalImport("billing"),
		internalImport("host"),
		internalImport("billing", "invoice"),
		modulePath + "/pkg/bridge",
		modulePath + "/internal",
	})
	want := []string{
		modulePath + "/internal",
		internalImport("billing"),
		internalImport("billing", "invoice"),
		modulePath + "/pkg/bridge",
	}
	if !slices.Equal(got, want) {
		t.Errorf("unknownInternalPackages = %v, want %v", got, want)
	}
}

// TestCheckPackageImportsReportsEveryRule checks that the combined package check reports a violation for every rule.
func TestCheckPackageImportsReportsEveryRule(t *testing.T) {
	pairs := []importPair{
		{internalImport("host"), internalImport("testkit")},
		{internalImport("external"), internalImport("ledger")},
		{internalImport("stats"), internalImport("notify")},
		{internalImport("telemetry"), internalImport("ledger")},
		{internalImport("telemetry"), internalImport("external")},
		{internalImport("clock"), internalImport("ledger")},
		{internalImport("host"), internalImport("external", "github")},
		{internalImport("host"), "os/exec"},
		{internalImport("ledger"), modulePath + "/pkg/bridge"},
	}
	scanned := []string{
		testkitImportPath,
		internalImport("ledger"),
		internalImport("external", "github"),
	}
	seen := map[string]bool{}
	for _, v := range checkPackageImports(pairs, scanned) {
		seen[v.rule] = true
	}
	for _, rule := range packageRules {
		if !seen[rule.name] {
			t.Errorf("checkPackageImports did not report rule %s", rule.name)
		}
	}
	if !seen[ruleModuleImportClassified] {
		t.Errorf("checkPackageImports did not report rule %s", ruleModuleImportClassified)
	}
}

func writeFile(t *testing.T, root, relPath, content string) {
	t.Helper()
	fullPath := filepath.Join(root, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(fullPath), err)
	}
	if err := os.WriteFile(fullPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", fullPath, err)
	}
}

// TestScanRepositorySkipsTestFiles checks that repository scanning reads production Go files only and skips ignored files and directories.
func TestScanRepositorySkipsTestFiles(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "internal/ledger/derive_state.go", "package ledger\nimport (\n\"database/sql\"\n\"gorm.io/gorm\"\n)\n")
	writeFile(t, root, "internal/ledger/derive_state_test.go", "package ledger\nimport \"gorm.io/gorm\"\n")
	writeFile(t, root, "internal/ledger/_ignored.go", "not go\n")
	writeFile(t, root, "internal/ledger/.ignored.go", "not go\n")
	writeFile(t, root, "internal/ledger/README.md", "docs\n")
	writeFile(t, root, "internal/ledger/_run/run.go", "package run\nimport \"os/exec\"\n")
	writeFile(t, root, "internal/ledger/testdata/run/run.go", "package run\nimport \"os/exec\"\n")
	writeFile(t, root, "internal/clock/clock.go", "package clock\n")
	writeFile(t, root, "cmd/devflow/main.go", "package main\nimport \"fmt\"\n")
	writeFile(t, root, "vendor/dep/dep.go", "package dep\nimport \"os/exec\"\n")
	writeFile(t, root, "internal/testdata/helper.go", "package testdata\nimport \"os/exec\"\n")

	scan, err := scanRepository(root)
	if err != nil {
		t.Fatalf("scanRepository: %v", err)
	}
	wantPackages := []string{
		modulePath + "/cmd/devflow",
		internalImport("clock"),
		internalImport("ledger"),
	}
	if !slices.Equal(scan.productionPackages, wantPackages) {
		t.Errorf("productionPackages = %v, want %v", scan.productionPackages, wantPackages)
	}
	wantInternal := []string{
		internalImport("clock"),
		internalImport("ledger"),
	}
	if !slices.Equal(scan.internalPackages, wantInternal) {
		t.Errorf("internalPackages = %v, want %v", scan.internalPackages, wantInternal)
	}
	wantFilePairs := []importPair{
		{"cmd/devflow/main.go", "fmt"},
		{"internal/ledger/derive_state.go", "database/sql"},
		{"internal/ledger/derive_state.go", "gorm.io/gorm"},
	}
	if !slices.Equal(scan.filePairs, wantFilePairs) {
		t.Errorf("filePairs = %v, want %v", scan.filePairs, wantFilePairs)
	}
	wantPackagePairs := []importPair{
		{modulePath + "/cmd/devflow", "fmt"},
		{internalImport("ledger"), "database/sql"},
		{internalImport("ledger"), "gorm.io/gorm"},
	}
	if !slices.Equal(scan.packagePairs, wantPackagePairs) {
		t.Errorf("packagePairs = %v, want %v", scan.packagePairs, wantPackagePairs)
	}
}

// TestPackageImports checks that production packages in the repository obey the import rules, including that only testkit code imports testkit, and every internal package is classified.
func TestPackageImports(t *testing.T) {
	root := repositoryRoot(t)
	scan, err := scanRepository(root)
	if err != nil {
		t.Fatalf("scanRepository(%s): %v", root, err)
	}
	if unknown := unknownInternalPackages(scan.internalPackages); len(unknown) > 0 {
		t.Fatalf("internal packages are not classified: %s; classify each as a business package, a common package, or testkit in imports_test.go",
			strings.Join(unknown, ", "))
	}
	if !slices.Contains(scan.productionPackages, testkitImportPath) {
		t.Fatalf("production packages %v do not include %s", scan.productionPackages, testkitImportPath)
	}
	violations := checkPackageImports(scan.packagePairs, scan.productionPackages)
	violations = append(violations, checkFileImports(scan.filePairs)...)
	for _, v := range violations {
		t.Error(&v)
	}
}
