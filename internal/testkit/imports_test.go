package testkit

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
)

const modulePath = "github.com/wangzw/devflow"

const (
	testkitImportPath          = modulePath + "/internal/testkit"
	statsImportPath            = modulePath + "/internal/stats"
	telemetryImportPath        = modulePath + "/internal/telemetry"
	externalImportPath         = modulePath + "/internal/external"
	externalGitHubImportPath   = modulePath + "/internal/external/github"
	externalGitImportPath      = modulePath + "/internal/external/git"
	peersImportPath            = modulePath + "/internal/peers"
	trainImportPath            = modulePath + "/internal/train"
	observeImportPath          = modulePath + "/internal/observe"
	metricsImportPath          = modulePath + "/internal/metrics"
	problemImportPath          = modulePath + "/internal/problem"
	modcontractImportPath      = modulePath + "/internal/modcontract"
	versionImportPath          = modulePath + "/internal/version"
	legacyModulePath           = "github.com/wangzw/merge-train"
	peersSDKImportPath         = "github.com/wangzw/peers"
	openAPIGeneratorImportPath = "github.com/vislake/speed/pkg/http/openapigen"
	observeOpenAPIRelativePath = "internal/observe/openapi"
)

// businessPackages lists the business packages from highest to lowest in the dependency order.
var businessPackages = []string{"host", "dashboard", "observe", "stats", "telemetry", "reconcile", "notify", "ledger", "train", "session", "external", "peers"}

var commonPackages = []string{"clock", "apperr", "dbtx", "hostload", "metrics", "mdtext", "worker"}

const (
	ruleTestkitTestOnly            = "testkit-test-only"
	ruleBusinessOrder              = "business-dependency-order"
	ruleStatsDependencies          = "stats-dependencies"
	ruleTelemetryDependencies      = "telemetry-dependencies"
	ruleCommonNoBusiness           = "common-no-business"
	ruleExternalInternal           = "external-internal-access"
	ruleOSExecRestricted           = "os-exec-restricted"
	ruleDeriveJudgeNoDatabase      = "derive-judge-no-database"
	ruleModuleImportClassified     = "module-import-classified"
	ruleTestkitFixtureIsolated     = "testkit-fixtures-isolated"
	ruleObserveDependencies        = "observe-dependencies"
	ruleLegacyImports              = "legacy-import-forbidden"
	ruleObserveOpenAPI             = "observe-openapi-forbidden"
	ruleOpenAPIGeneratorProduction = "openapi-generator-production-forbidden"
	ruleGitHubErrorBoundary        = "github-error-boundary"
	rulePeersSDKBoundary           = "peers-sdk-boundary"
	rulePeersImportBoundary        = "peers-import-boundary"
	ruleLegacyMarkers              = "legacy-marker-forbidden"
	ruleLegacyTables               = "legacy-table-forbidden"
	ruleErrorContract              = "error-contract-urn"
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
		// external owns GitHub and git access; its subpackages may use the
		// sibling packages except that the shared github client does not depend
		// on external/git.
		if isPackageOrSubpackage(p.importer, externalImportPath) &&
			(!isPackageOrSubpackage(p.importer, externalGitHubImportPath) ||
				!isPackageOrSubpackage(p.imported, externalGitImportPath)) {
			continue
		}
		// train may import the single shared github client, but not external/git.
		if isPackageOrSubpackage(p.importer, trainImportPath) &&
			isPackageOrSubpackage(p.imported, externalGitHubImportPath) {
			continue
		}
		if isPackageOrSubpackage(p.imported, externalGitHubImportPath) ||
			isPackageOrSubpackage(p.imported, externalGitImportPath) {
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
		if isTestkitPackage(p.importer) || p.importer == externalGitImportPath || p.importer == externalGitHubImportPath {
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

// testkitFixtureForbiddenImports lists production packages that the shared
// FakeGitHub and SandboxRepo fixtures must not import: fixtures stay
// independent of the production modules they stand in for.
var testkitFixtureForbiddenImports = []string{
	internalImport("train"),
	internalImport("observe"),
	internalImport("metrics"),
	internalImport("external", "github"),
}

func checkTestkitFixtureIsolation(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if !isPackageOrSubpackage(p.importer, internalImport("testkit", "fakegithub")) &&
			!isPackageOrSubpackage(p.importer, internalImport("testkit", "sandbox")) {
			continue
		}
		for _, forbidden := range testkitFixtureForbiddenImports {
			if isPackageOrSubpackage(p.imported, forbidden) {
				out = append(out, violation{ruleTestkitFixtureIsolated, p.importer, p.imported})
				break
			}
		}
	}
	return out
}

// observeForbiddenDependencies lists the business packages observe does not
// import: observe reads train and external (plus shared session resolution) and
// never calls the query, telemetry, notify, ledger or reconcile modules.
var observeForbiddenDependencies = []string{"host", "dashboard", "stats", "telemetry", "reconcile", "notify", "ledger"}

func checkObserveDependencies(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if !isPackageOrSubpackage(p.importer, observeImportPath) {
			continue
		}
		for _, dependency := range observeForbiddenDependencies {
			if isPackageOrSubpackage(p.imported, internalImport(dependency)) {
				out = append(out, violation{ruleObserveDependencies, p.importer, p.imported})
				break
			}
		}
	}
	return out
}

func isLegacyForbiddenImport(importPath string) bool {
	for _, forbidden := range []string{problemImportPath, modcontractImportPath, versionImportPath} {
		if isPackageOrSubpackage(importPath, forbidden) {
			return true
		}
	}
	if importPath == legacyModulePath || strings.HasPrefix(importPath, legacyModulePath+"/") {
		return true
	}
	for _, suffix := range []string{"/internal/problem", "/internal/modcontract", "/internal/version"} {
		if importPath == strings.TrimPrefix(suffix, "/") || strings.HasSuffix(importPath, suffix) {
			return true
		}
	}
	return false
}

func checkLegacyImports(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if isLegacyForbiddenImport(p.imported) {
			out = append(out, violation{ruleLegacyImports, p.importer, p.imported})
		}
	}
	return out
}

// checkObserveOpenAPIImports enforces the phase 4 deferral: observe code and
// tests must not import the OpenAPI generator or the observe OpenAPI package
// and no code may import the observe OpenAPI package. Phase 4 replaces this
// deferral with observe schema and path checks.
func checkObserveOpenAPIImports(pairs []importPair) []violation {
	var out []violation
	observePackage := internalImport("observe", "openapi")
	for _, p := range pairs {
		if isPackageOrSubpackage(p.imported, observePackage) {
			out = append(out, violation{ruleObserveOpenAPI, p.importer, p.imported})
			continue
		}
		if (isPackageOrSubpackage(p.importer, observeImportPath) ||
			isPackageOrSubpackage(p.importer, internalImport("testkit", "l2", "observe"))) &&
			isPackageOrSubpackage(p.imported, openAPIGeneratorImportPath) {
			out = append(out, violation{ruleObserveOpenAPI, p.importer, p.imported})
		}
	}
	return out
}

// checkOpenAPIGeneratorProductionImports keeps the OpenAPI fragment generator
// out of production code; only test files generate fragments.
func checkOpenAPIGeneratorProductionImports(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if isPackageOrSubpackage(p.imported, openAPIGeneratorImportPath) {
			out = append(out, violation{ruleOpenAPIGeneratorProduction, p.importer, p.imported})
		}
	}
	return out
}

// checkGitHubErrorBoundary keeps github.Error inside the shared github client;
// only internal/train maps its kinds to apperr.Error at the boundary.
func checkGitHubErrorBoundary(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if isPackageOrSubpackage(p.importer, externalGitHubImportPath) &&
			isPackageOrSubpackage(p.imported, internalImport("apperr")) {
			out = append(out, violation{ruleGitHubErrorBoundary, p.importer, p.imported})
		}
	}
	return out
}

// checkPeersSDKBoundary keeps the peers SDK inside internal/peers, not its
// subpackages.
func checkPeersSDKBoundary(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if p.importer != peersImportPath &&
			isPackageOrSubpackage(p.imported, peersSDKImportPath) {
			out = append(out, violation{rulePeersSDKBoundary, p.importer, p.imported})
		}
	}
	return out
}

// peersImportAllowedOwners lists the packages outside testkit that may import
// internal/peers.
var peersImportAllowedOwners = []string{"host", "session", "notify"}

// checkPeersImportBoundary allows only host, session, notify, testkit and peers
// itself to import internal/peers.
func checkPeersImportBoundary(pairs []importPair) []violation {
	var out []violation
	for _, p := range pairs {
		if !isPackageOrSubpackage(p.imported, peersImportPath) {
			continue
		}
		if isPeersAllowedImporter(p.importer) {
			continue
		}
		out = append(out, violation{rulePeersImportBoundary, p.importer, p.imported})
	}
	return out
}

func isPeersAllowedImporter(importPath string) bool {
	if isTestkitPackage(importPath) {
		return true
	}
	for _, owner := range peersImportAllowedOwners {
		if isPackageOrSubpackage(importPath, internalImport(owner)) {
			return true
		}
	}
	return isPackageOrSubpackage(importPath, peersImportPath)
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
	{ruleTestkitFixtureIsolated, checkTestkitFixtureIsolation},
	{ruleObserveDependencies, checkObserveDependencies},
	{ruleLegacyImports, checkLegacyImports},
	{ruleObserveOpenAPI, checkObserveOpenAPIImports},
	{ruleOpenAPIGeneratorProduction, checkOpenAPIGeneratorProductionImports},
	{ruleGitHubErrorBoundary, checkGitHubErrorBoundary},
	{rulePeersSDKBoundary, checkPeersSDKBoundary},
	{rulePeersImportBoundary, checkPeersImportBoundary},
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
	testPackagePairs   []importPair
	filePairs          []importPair
	testFilePairs      []importPair
}

func scanRepository(root string) (repositoryScan, error) {
	packageImports := map[string]map[string]struct{}{}
	testPackageImports := map[string]map[string]struct{}{}
	packageSet := map[string]struct{}{}
	internalSet := map[string]struct{}{}
	files := map[string][]string{}
	testFiles := map[string][]string{}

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
			testImports, parseErr := parseFileImports(filePath)
			if parseErr != nil {
				return parseErr
			}
			testFiles[relSlash] = testImports
			if _, ok := testPackageImports[importPath]; !ok {
				testPackageImports[importPath] = map[string]struct{}{}
			}
			for _, imp := range testImports {
				testPackageImports[importPath][imp] = struct{}{}
			}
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
	testPackagePaths := make([]string, 0, len(testPackageImports))
	for pkg := range testPackageImports {
		testPackagePaths = append(testPackagePaths, pkg)
	}
	sort.Strings(testPackagePaths)
	for _, pkg := range testPackagePaths {
		for _, imp := range sortedKeys(testPackageImports[pkg]) {
			scan.testPackagePairs = append(scan.testPackagePairs, importPair{pkg, imp})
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
	testFilePaths := make([]string, 0, len(testFiles))
	for rel := range testFiles {
		testFilePaths = append(testFilePaths, rel)
	}
	sort.Strings(testFilePaths)
	for _, rel := range testFilePaths {
		for _, imp := range testFiles[rel] {
			scan.testFilePairs = append(scan.testFilePairs, importPair{rel, imp})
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

type contentFile struct {
	path    string
	content string
}

type contentViolation struct {
	rule   string
	file   string
	detail string
}

func (v *contentViolation) Error() string {
	return fmt.Sprintf("rule %s: %s: %s", v.rule, v.file, v.detail)
}

type staticSources struct {
	productionGo     []contentFile
	testGo           []contentFile
	sql              []contentFile
	json             []contentFile
	docs             []contentFile
	openAPIFragments []contentFile
	paths            []string
}

func scanStaticSources(root string) (staticSources, error) {
	var out staticSources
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
				if name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
					return filepath.SkipDir
				}
				out.paths = append(out.paths, relSlash)
			}
			return nil
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return nil
		}
		out.paths = append(out.paths, relSlash)
		ext := path.Ext(relSlash)
		switch ext {
		case ".go", ".sql", ".json", ".md":
			if ext == ".md" && !strings.HasPrefix(relSlash, "docs/") && relSlash != "README.md" {
				return nil
			}
			data, err := os.ReadFile(filePath)
			if err != nil {
				return fmt.Errorf("read %s: %w", relSlash, err)
			}
			file := contentFile{path: relSlash, content: string(data)}
			switch {
			case ext == ".go" && strings.HasSuffix(name, "_test.go"):
				out.testGo = append(out.testGo, file)
			case ext == ".go":
				out.productionGo = append(out.productionGo, file)
			case ext == ".sql":
				out.sql = append(out.sql, file)
			case ext == ".json" && (strings.HasPrefix(relSlash, "openapi/") || strings.Contains(relSlash, "/openapi/")):
				out.openAPIFragments = append(out.openAPIFragments, file)
			case ext == ".json":
				out.json = append(out.json, file)
			case ext == ".md":
				out.docs = append(out.docs, file)
			}
		}
		return nil
	})
	if err != nil {
		return staticSources{}, err
	}
	for _, files := range [][]contentFile{
		out.productionGo, out.testGo, out.sql, out.json, out.docs, out.openAPIFragments,
	} {
		sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })
	}
	sort.Strings(out.paths)
	return out, nil
}

var legacyMarkerSubstrings = []string{
	"mcp__merge-train__",
	"/mcp/train",
	"merge-train-mcp.json",
	"MERGE_TRAIN_GITHUB_TOKEN",
	"internal/modcontract",
	"internal/version",
	legacyModulePath,
	".merge-train",
	"internal/problem",
	"problem.Error",
	"problem.ConfigError",
	"problem.Extensions",
	"merge_train_",
	"merge-train/observe",
	"merge-train.observe",
	"application/vnd.merge-train.observe+json",
	"X-Observe-Schema",
	"X-Observe-Cursor",
}

var (
	legacyErrorMessageURN = regexp.MustCompile(`\burn:merge-train:`)
	legacyObserveMetric   = regexp.MustCompile(`\bobserve_[a-z][A-Za-z0-9_]*\b`)
)

func checkLegacyMarkers(files []contentFile) []contentViolation {
	var out []contentViolation
	for _, f := range files {
		found := false
		for _, marker := range legacyMarkerSubstrings {
			if strings.Contains(f.content, marker) {
				out = append(out, contentViolation{ruleLegacyMarkers, f.path, fmt.Sprintf("contains legacy marker %q", marker)})
				found = true
				break
			}
		}
		if found {
			continue
		}
		if match := legacyErrorMessageURN.FindString(f.content); match != "" {
			out = append(out, contentViolation{ruleLegacyMarkers, f.path, fmt.Sprintf("contains legacy error URN %q", match)})
			continue
		}
		if match := legacyObserveMetric.FindString(f.content); match != "" {
			out = append(out, contentViolation{ruleLegacyMarkers, f.path, fmt.Sprintf("contains legacy observe metric name %q", match)})
		}
	}
	return out
}

var (
	legacyTableSQL      = regexp.MustCompile(`(?is)\b(?:FROM|INTO|UPDATE|JOIN|TABLE|IN|EXISTS|REFERENCES)\b\s*(?:IF\s+NOT\s+EXISTS\s+)?["` + "`" + `\[]?(?:workflow_runs|check_runs|failures|segments|actions|targets|events|runs)\b`)
	legacyTableCall     = regexp.MustCompile(`(?i)\.Table\(\s*"(?:workflow_runs|check_runs|failures|segments|actions|targets|events|runs)"\s*\)`)
	legacyTableNameFunc = regexp.MustCompile(`(?is)func\s*\([^)]*\)\s*TableName\(\)\s+string\s*\{\s*return\s+"(?:workflow_runs|check_runs|failures|segments|actions|targets|events|runs)"\s*\}`)
)

func checkLegacyTableNames(files []contentFile) []contentViolation {
	var out []contentViolation
	for _, f := range files {
		if !strings.HasPrefix(f.path, "internal/train/") {
			continue
		}
		switch {
		case strings.HasSuffix(f.path, ".sql"):
			if match := legacyTableSQL.FindString(f.content); match != "" {
				out = append(out, contentViolation{ruleLegacyTables, f.path, fmt.Sprintf("uses legacy un-prefixed table %q; train tables must use the train_ prefix", strings.TrimSpace(match))})
			}
		case strings.HasSuffix(f.path, ".go"):
			if match := legacyTableCall.FindString(f.content); match != "" {
				out = append(out, contentViolation{ruleLegacyTables, f.path, fmt.Sprintf("uses legacy Table call %q; train tables must use the train_ prefix", match)})
			}
			if match := legacyTableNameFunc.FindString(f.content); match != "" {
				out = append(out, contentViolation{ruleLegacyTables, f.path, "TableName returns a legacy un-prefixed table; train tables must use the train_ prefix"})
			}
		}
	}
	return out
}

func checkObserveOpenAPIFiles(paths []string, fragments []contentFile) []contentViolation {
	var out []contentViolation
	for _, p := range paths {
		if p == observeOpenAPIRelativePath ||
			strings.HasPrefix(p, observeOpenAPIRelativePath+"/") ||
			strings.HasPrefix(p, observeOpenAPIRelativePath+".") {
			out = append(out, contentViolation{ruleObserveOpenAPI, p, "observe OpenAPI fragment is deferred to phase 4"})
		}
	}
	for _, f := range fragments {
		if strings.Contains(f.content, "/api/v1/observe") || strings.Contains(f.content, `"observe.`) {
			out = append(out, contentViolation{ruleObserveOpenAPI, f.path, "OpenAPI document declares observe paths or operations; observe OpenAPI is deferred to phase 4"})
		}
	}
	return out
}

// errorContractAllowedTypes lists the non-final URNs that specific files use
// on purpose to test rejecting unknown or foreign error types.
var errorContractAllowedTypes = map[string]map[string]bool{
	"internal/apperr/codes_test.go": {
		"urn:devflow:NotFound":        true,
		"urn:devflow:no-such-code":    true,
		"urn:devflow:not-found:extra": true,
		"urn:other:not-found":         true,
		"urn:speed:not-found":         true,
	},
	"internal/apperr/responder_test.go": {
		"urn:devflow:evil": true,
	},
	"internal/apperr/response_test.go": {
		"urn:devflow:other": true,
	},
	"internal/host/assembly_test.go": {
		"urn:devflow:evil": true,
	},
	"internal/host/project_client_test.go": {
		"urn:devflow:no-such-code": true,
		"urn:other:not-found":      true,
	},
	"internal/host/stats_client_test.go": {
		"urn:devflow:no-such-code": true,
	},
	"internal/session/middleware_test.go": {
		"urn:devflow:no-such-code": true,
	},
	"internal/testkit/session_test.go": {
		"urn:devflow:future-code": true,
	},
}

var (
	problemURNToken    = regexp.MustCompile(`\burn:[A-Za-z0-9-]+(?::[A-Za-z0-9-]+)+`)
	legacyErrorMarkers = []string{
		"internal/problem",
		"urn:merge-train:",
		"problem.Error",
		"problem.ConfigError",
		"problem.Extensions",
		"旧 problem 错误类型",
		"旧 merge-train 错误 URN",
		"legacy problem error types",
		"legacy merge-train error URNs",
	}
)

var errorContractMarkerExemptFiles = map[string]bool{
	"internal/testkit/imports_test.go": true,
}

func checkErrorContractFiles(files []contentFile) []contentViolation {
	var out []contentViolation
	for _, f := range files {
		legacyFound := false
		if !errorContractMarkerExemptFiles[f.path] {
			for _, marker := range legacyErrorMarkers {
				if strings.Contains(f.content, marker) {
					out = append(out, contentViolation{ruleErrorContract, f.path, fmt.Sprintf("contains legacy error contract marker %q", marker)})
					legacyFound = true
				}
			}
		}
		// This rule file spells out every rejected token, so it cannot pass
		// its own token scan.
		if legacyFound || f.path == "internal/testkit/imports_test.go" {
			continue
		}
		allowedTypes := errorContractAllowedTypes[f.path]
		for _, token := range problemURNToken.FindAllString(f.content, -1) {
			if token == "urn:devflow" {
				continue
			}
			if _, ok := apperr.FromType(token); ok {
				continue
			}
			if allowedTypes[token] {
				continue
			}
			out = append(out, contentViolation{ruleErrorContract, f.path, fmt.Sprintf("problem type %q is not a final urn:devflow:<code> type", token)})
		}
	}
	return out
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
		{"train imports github", importPair{trainImportPath, externalGitHubImportPath}, false},
		{"train imports ledger", importPair{trainImportPath, internalImport("ledger")}, true},
		{"train subpackage imports ledger", importPair{trainImportPath + "/store", internalImport("ledger")}, true},
		{"session imports train", importPair{internalImport("session"), trainImportPath}, true},
		{"external imports train", importPair{internalImport("external"), trainImportPath}, true},
		{"observe imports metrics", importPair{observeImportPath, metricsImportPath}, false},
		{"train imports metrics", importPair{trainImportPath, metricsImportPath}, false},
		{"host imports host l3", importPair{internalImport("host"), internalImport("host", "l3")}, false},
		{"notify imports recipients", importPair{internalImport("notify"), internalImport("notify", "recipients")}, false},
		{"reconcile imports rules", importPair{internalImport("reconcile"), internalImport("reconcile", "rules")}, false},
		{"testkit l2 observe imports train", importPair{internalImport("testkit", "l2", "observe"), trainImportPath}, false},
		{"host imports peers", importPair{internalImport("host"), peersImportPath}, false},
		{"session imports peers", importPair{internalImport("session"), peersImportPath}, false},
		{"notify imports peers", importPair{internalImport("notify"), peersImportPath}, false},
		{"peers imports external", importPair{peersImportPath, internalImport("external")}, true},
		{"peers imports ledger", importPair{peersImportPath, internalImport("ledger")}, true},
		{"peers imports dashboard", importPair{peersImportPath, internalImport("dashboard")}, true},
		{"peers imports train", importPair{peersImportPath, trainImportPath}, true},
		{"external imports peers", importPair{internalImport("external"), peersImportPath}, false},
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
		{"metrics imports train", importPair{metricsImportPath, trainImportPath}, true},
		{"observe imports dbtx", importPair{internalImport("observe"), internalImport("dbtx")}, false},
		{"metrics imports ledger", importPair{internalImport("metrics"), internalImport("ledger")}, true},
		{"worker imports reconcile", importPair{internalImport("worker"), internalImport("reconcile")}, true},
		{"ledger imports mdtext", importPair{internalImport("ledger"), internalImport("mdtext")}, false},
		{"dashboard imports mdtext", importPair{internalImport("dashboard"), internalImport("mdtext")}, false},
		{"mdtext imports apperr", importPair{internalImport("mdtext"), internalImport("apperr")}, false},
		{"mdtext imports ledger", importPair{internalImport("mdtext"), internalImport("ledger")}, true},
	})
}

// TestExternalInternalAccessRule checks that, outside internal/testkit, production code imports external's github and git packages only from external and its subpackages, except that train may import the single shared github client.
func TestExternalInternalAccessRule(t *testing.T) {
	runRuleCases(t, ruleExternalInternal, checkExternalInternalAccess, []ruleCase{
		{"external imports github", importPair{internalImport("external"), internalImport("external", "github")}, false},
		{"external imports git", importPair{internalImport("external"), internalImport("external", "git")}, false},
		{"external imports shared github", importPair{internalImport("external"), externalGitHubImportPath}, false},
		{"external subpackage imports github", importPair{internalImport("external", "client"), internalImport("external", "github")}, false},
		{"external subpackage imports git", importPair{internalImport("external", "client"), externalGitImportPath}, false},
		{"git imports github", importPair{externalGitImportPath, externalGitHubImportPath}, false},
		{"github imports github subpackage", importPair{externalGitHubImportPath, internalImport("external", "github", "sub")}, false},
		{"github imports git", importPair{externalGitHubImportPath, externalGitImportPath}, true},
		{"github subpackage imports git", importPair{externalGitHubImportPath + "/sub", externalGitImportPath}, true},
		{"ledger imports external", importPair{internalImport("ledger"), internalImport("external")}, false},
		{"train imports github", importPair{trainImportPath, externalGitHubImportPath}, false},
		{"train imports github subpackage", importPair{trainImportPath, internalImport("external", "github", "client")}, false},
		{"train subpackage imports github", importPair{trainImportPath + "/github", externalGitHubImportPath}, false},
		{"train subpackage imports github subpackage", importPair{trainImportPath + "/github", internalImport("external", "github", "client")}, false},
		{"observe imports external", importPair{internalImport("observe"), internalImport("external")}, false},
		{"testkit imports github", importPair{internalImport("testkit"), internalImport("external", "github")}, false},
		{"testkit subpackage imports git", importPair{internalImport("testkit", "harness"), internalImport("external", "git")}, false},
		{"ledger imports github", importPair{internalImport("ledger"), externalGitHubImportPath}, true},
		{"host imports git", importPair{internalImport("host"), externalGitImportPath}, true},
		{"train imports git", importPair{trainImportPath, externalGitImportPath}, true},
		{"train subpackage imports git", importPair{trainImportPath + "/github", externalGitImportPath}, true},
		{"observe imports github", importPair{internalImport("observe"), externalGitHubImportPath}, true},
		{"observe imports git", importPair{internalImport("observe"), externalGitImportPath}, true},
		{"host imports github", importPair{internalImport("host"), externalGitHubImportPath}, true},
		{"clock imports github", importPair{internalImport("clock"), externalGitHubImportPath}, true},
		{"command imports github", importPair{modulePath + "/cmd/devflow", externalGitHubImportPath}, true},
		{"ledger imports github subpackage", importPair{internalImport("ledger"), internalImport("external", "github", "client")}, true},
	})
}

// TestOSExecRestrictionRule checks that, outside internal/testkit, production code imports os/exec only from external/git and external/github.
func TestOSExecRestrictionRule(t *testing.T) {
	runRuleCases(t, ruleOSExecRestricted, checkOSExecRestricted, []ruleCase{
		{"git imports os/exec", importPair{externalGitImportPath, "os/exec"}, false},
		{"github imports os/exec", importPair{externalGitHubImportPath, "os/exec"}, false},
		{"git imports os", importPair{externalGitImportPath, "os"}, false},
		{"ledger imports os", importPair{internalImport("ledger"), "os"}, false},
		{"testkit imports os/exec", importPair{internalImport("testkit"), "os/exec"}, false},
		{"testkit subpackage imports os/exec", importPair{internalImport("testkit", "sandbox"), "os/exec"}, false},
		{"external imports os/exec", importPair{internalImport("external"), "os/exec"}, true},
		{"github subpackage imports os/exec", importPair{externalGitHubImportPath + "/sub", "os/exec"}, true},
		{"train imports os/exec", importPair{trainImportPath, "os/exec"}, true},
		{"ledger imports os/exec", importPair{internalImport("ledger"), "os/exec"}, true},
		{"observe imports os/exec", importPair{observeImportPath, "os/exec"}, true},
		{"metrics imports os/exec", importPair{metricsImportPath, "os/exec"}, true},
		{"testkit l2 observe imports os/exec", importPair{internalImport("testkit", "l2", "observe"), "os/exec"}, false},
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
		externalGitHubImportPath,
		modulePath + "/cmd/devflow",
		modulePath + "/pkg/bridge",
	}
	check := func(pairs []importPair) []violation {
		return checkModuleImportClassified(pairs, scanned)
	}
	runRuleCases(t, ruleModuleImportClassified, check, []ruleCase{
		{"ledger imports scanned business package", importPair{internalImport("ledger"), internalImport("host")}, false},
		{"ledger imports scanned common package", importPair{internalImport("ledger"), internalImport("clock")}, false},
		{"ledger imports scanned github", importPair{internalImport("ledger"), externalGitHubImportPath}, false},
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

// TestImportTestkitFixtureRule checks that FakeGitHub and SandboxRepo do not import production modules.
func TestImportTestkitFixtureRule(t *testing.T) {
	runRuleCases(t, ruleTestkitFixtureIsolated, checkTestkitFixtureIsolation, []ruleCase{
		{"fakegithub imports train", importPair{internalImport("testkit", "fakegithub"), trainImportPath}, true},
		{"sandbox imports metrics", importPair{internalImport("testkit", "sandbox"), metricsImportPath}, true},
		{"sandbox subpackage imports observe", importPair{internalImport("testkit", "sandbox", "fixtures"), observeImportPath}, true},
		{"fakegithub imports github", importPair{internalImport("testkit", "fakegithub"), externalGitHubImportPath}, true},
		{"fakegithub imports testkit", importPair{internalImport("testkit", "fakegithub"), testkitImportPath}, false},
		{"sandbox imports standard library", importPair{internalImport("testkit", "sandbox"), "os/exec"}, false},
		{"root testkit imports train", importPair{testkitImportPath, trainImportPath}, false},
		{"l2 observe test package imports observe", importPair{internalImport("testkit", "l2", "observe"), observeImportPath}, false},
	})
}

// TestImportObserveDependenciesRule checks that observe only reads train and external among business modules.
func TestImportObserveDependenciesRule(t *testing.T) {
	runRuleCases(t, ruleObserveDependencies, checkObserveDependencies, []ruleCase{
		{"observe imports train", importPair{observeImportPath, trainImportPath}, false},
		{"observe imports external", importPair{observeImportPath, internalImport("external")}, false},
		{"observe imports session", importPair{observeImportPath, internalImport("session")}, false},
		{"observe imports metrics", importPair{observeImportPath, metricsImportPath}, false},
		{"observe imports standard library", importPair{observeImportPath, "net/http"}, false},
		{"observe imports dashboard", importPair{observeImportPath, internalImport("dashboard")}, true},
		{"observe imports host", importPair{observeImportPath, internalImport("host")}, true},
		{"observe imports stats", importPair{observeImportPath, internalImport("stats")}, true},
		{"observe imports telemetry", importPair{observeImportPath, internalImport("telemetry")}, true},
		{"observe imports reconcile", importPair{observeImportPath, internalImport("reconcile")}, true},
		{"observe imports notify", importPair{observeImportPath, internalImport("notify")}, true},
		{"observe imports ledger", importPair{observeImportPath, internalImport("ledger")}, true},
		{"observe subpackage imports ledger", importPair{observeImportPath + "/sub", internalImport("ledger")}, true},
		{"testkit l2 observe imports stats", importPair{internalImport("testkit", "l2", "observe"), internalImport("stats")}, false},
	})
}

// TestImportLegacyImportsRule checks that production code and tests do not import legacy or reference packages.
func TestImportLegacyImportsRule(t *testing.T) {
	runRuleCases(t, ruleLegacyImports, checkLegacyImports, []ruleCase{
		{"host imports problem", importPair{internalImport("host"), problemImportPath}, true},
		{"test imports problem", importPair{"internal/host/host_test.go", problemImportPath}, true},
		{"host imports problem subpackage", importPair{internalImport("host"), problemImportPath + "/sub"}, true},
		{"host imports modcontract", importPair{internalImport("host"), modcontractImportPath}, true},
		{"host imports version", importPair{internalImport("host"), versionImportPath}, true},
		{"host imports merge-train module", importPair{internalImport("host"), legacyModulePath + "/internal/train"}, true},
		{"host imports reference metrics", importPair{internalImport("host"), legacyModulePath + "/internal/metrics"}, true},
		{"host imports other problem package", importPair{internalImport("host"), "example.com/other/internal/problem"}, true},
		{"trailing slash problem package", importPair{"internal/host/host_test.go", "internal/problem"}, true},
		{"host imports apperr", importPair{internalImport("host"), internalImport("apperr")}, false},
		{"host imports own metrics", importPair{internalImport("host"), metricsImportPath}, false},
		{"host imports standard library", importPair{internalImport("host"), "fmt"}, false},
	})
}

// TestImportObserveOpenAPIRule checks that observe does not generate or declare OpenAPI fragments before phase 4.
func TestImportObserveOpenAPIRule(t *testing.T) {
	runRuleCases(t, ruleObserveOpenAPI, checkObserveOpenAPIImports, []ruleCase{
		{"observe imports openapigen", importPair{observeImportPath, openAPIGeneratorImportPath}, true},
		{"observe subpackage imports openapigen", importPair{observeImportPath + "/sub", openAPIGeneratorImportPath}, true},
		{"observe l2 imports openapigen", importPair{internalImport("testkit", "l2", "observe"), openAPIGeneratorImportPath}, true},
		{"host imports observe openapi package", importPair{internalImport("host"), internalImport("observe", "openapi")}, true},
		{"train imports openapigen", importPair{trainImportPath, openAPIGeneratorImportPath}, false},
		{"observe imports train", importPair{observeImportPath, trainImportPath}, false},
		{"observe imports standard library", importPair{observeImportPath, "net/http"}, false},
	})
}

// TestImportOpenAPIGeneratorProductionRule checks that production packages do not import the OpenAPI generator.
func TestImportOpenAPIGeneratorProductionRule(t *testing.T) {
	runRuleCases(t, ruleOpenAPIGeneratorProduction, checkOpenAPIGeneratorProductionImports, []ruleCase{
		{"train imports openapigen", importPair{trainImportPath, openAPIGeneratorImportPath}, true},
		{"train subpackage imports openapigen", importPair{trainImportPath + "/sub", openAPIGeneratorImportPath}, true},
		{"train imports openapigen subpackage", importPair{trainImportPath, openAPIGeneratorImportPath + "/sub"}, true},
		{"host imports openapigen", importPair{internalImport("host"), openAPIGeneratorImportPath}, true},
		{"train imports speed http", importPair{trainImportPath, "github.com/vislake/speed/pkg/http"}, false},
		{"train imports standard library", importPair{trainImportPath, "net/http"}, false},
	})
}

// TestImportOpenAPIGeneratorProductionRuleCoversTestFiles checks that test files and test-only packages may import openapigen while a production package import is reported.
func TestImportOpenAPIGeneratorProductionRuleCoversTestFiles(t *testing.T) {
	cases := []struct {
		name      string
		files     map[string]string
		violating []violation
	}{
		{
			name: "production file imports openapigen",
			files: map[string]string{
				"internal/train/tools_gen.go": "package train\nimport _ \"" + openAPIGeneratorImportPath + "\"\n",
			},
			violating: []violation{{ruleOpenAPIGeneratorProduction, trainImportPath, openAPIGeneratorImportPath}},
		},
		{
			name: "test file imports openapigen",
			files: map[string]string{
				"internal/train/tools_gen_test.go": "package train\nimport _ \"" + openAPIGeneratorImportPath + "\"\n",
			},
		},
		{
			name: "test-only package imports openapigen",
			files: map[string]string{
				"internal/testkit/l2/train/tools_gen_test.go": "package train\nimport _ \"" + openAPIGeneratorImportPath + "\"\n",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, root, "internal/testkit/testkit.go", "package testkit\n")
			for rel, content := range tc.files {
				writeFile(t, root, rel, content)
			}
			got := repositoryImportViolations(t, root)
			if !slices.Equal(got, tc.violating) {
				t.Errorf("violations = %v, want %v", got, tc.violating)
			}
		})
	}
}

// TestImportObserveOpenAPIRuleCoversTestFiles checks repository scanning feeds
// test file imports, including test-only packages, into the observe OpenAPI rule.
func TestImportObserveOpenAPIRuleCoversTestFiles(t *testing.T) {
	cases := []struct {
		name      string
		files     map[string]string
		violating []violation
	}{
		{
			name: "observe test imports openapigen",
			files: map[string]string{
				"internal/observe/handler.go":      "package observe\n",
				"internal/observe/handler_test.go": "package observe\nimport _ \"" + openAPIGeneratorImportPath + "\"\n",
			},
			violating: []violation{{ruleObserveOpenAPI, observeImportPath, openAPIGeneratorImportPath}},
		},
		{
			name: "l2 observe test-only package imports openapigen",
			files: map[string]string{
				"internal/testkit/l2/observe/observe_test.go": "package observe\nimport _ \"" + openAPIGeneratorImportPath + "\"\n",
			},
			violating: []violation{{ruleObserveOpenAPI, internalImport("testkit", "l2", "observe"), openAPIGeneratorImportPath}},
		},
		{
			name: "test file imports observe openapi package",
			files: map[string]string{
				"internal/host/host.go":      "package host\n",
				"internal/host/host_test.go": "package host\nimport _ \"" + internalImport("observe", "openapi") + "\"\n",
			},
			violating: []violation{{ruleObserveOpenAPI, internalImport("host"), internalImport("observe", "openapi")}},
		},
		{
			name: "clean observe test file",
			files: map[string]string{
				"internal/observe/handler.go":      "package observe\n",
				"internal/observe/handler_test.go": "package observe\nimport _ \"net/http\"\n",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, root, "internal/testkit/testkit.go", "package testkit\n")
			for rel, content := range tc.files {
				writeFile(t, root, rel, content)
			}
			got := repositoryImportViolations(t, root)
			if !slices.Equal(got, tc.violating) {
				t.Errorf("violations = %v, want %v", got, tc.violating)
			}
		})
	}
}

// TestImportObserveOpenAPIFilesRule checks observe OpenAPI paths and fragment declarations are absent before phase 4.
func TestImportObserveOpenAPIFilesRule(t *testing.T) {
	cases := []struct {
		name      string
		paths     []string
		fragments []contentFile
		violating bool
	}{
		{"observe openapi directory", []string{observeOpenAPIRelativePath}, nil, true},
		{"observe openapi json", []string{observeOpenAPIRelativePath + ".json"}, nil, true},
		{"observe openapi nested file", []string{observeOpenAPIRelativePath + "/observe_status.json"}, nil, true},
		{"other module openapi", []string{"internal/ledger/openapi"}, nil, false},
		{"observe path in fragment", nil, []contentFile{{"internal/host/openapi.json", `{"paths":{"/api/v1/observe":{"get":{}}}}`}}, true},
		{"observe operation in fragment", nil, []contentFile{{"internal/host/openapi.json", `{"paths":{"/api/v1/x":{"get":{"operationId":"observe.status"}}}}`}}, true},
		{"ledger fragment", nil, []contentFile{{"internal/ledger/openapi/ledger_show.json", `{"paths":{"/api/v1/ledger.show":{"post":{}}}}`}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := checkObserveOpenAPIFiles(tc.paths, tc.fragments)
			if !tc.violating {
				if len(got) != 0 {
					t.Fatalf("got %v, want no violation", got)
				}
				return
			}
			if len(got) != 1 || got[0].rule != ruleObserveOpenAPI {
				t.Fatalf("got %v, want exactly one %s violation", got, ruleObserveOpenAPI)
			}
		})
	}
}

// TestImportGitHubErrorBoundaryRule checks that github.Error stays inside the shared github client and is mapped in train.
func TestImportGitHubErrorBoundaryRule(t *testing.T) {
	runRuleCases(t, ruleGitHubErrorBoundary, checkGitHubErrorBoundary, []ruleCase{
		{"github imports apperr", importPair{externalGitHubImportPath, internalImport("apperr")}, true},
		{"github subpackage imports apperr", importPair{externalGitHubImportPath + "/sub", internalImport("apperr")}, true},
		{"train imports apperr", importPair{trainImportPath, internalImport("apperr")}, false},
		{"train imports github", importPair{trainImportPath, externalGitHubImportPath}, false},
		{"external imports apperr", importPair{internalImport("external"), internalImport("apperr")}, false},
		{"github imports standard library", importPair{externalGitHubImportPath, "net/http"}, false},
	})
}

// TestPeersImportBoundaryRule checks that only host, session, notify, testkit
// and peers itself import internal/peers.
func TestPeersImportBoundaryRule(t *testing.T) {
	runRuleCases(t, rulePeersImportBoundary, checkPeersImportBoundary, []ruleCase{
		{"host imports peers", importPair{internalImport("host"), peersImportPath}, false},
		{"host subpackage imports peers", importPair{internalImport("host", "l3"), peersImportPath}, false},
		{"session imports peers", importPair{internalImport("session"), peersImportPath}, false},
		{"notify imports peers", importPair{internalImport("notify"), peersImportPath}, false},
		{"testkit imports peers", importPair{internalImport("testkit"), peersImportPath}, false},
		{"testkit subpackage imports peers", importPair{internalImport("testkit", "l2", "notices"), peersImportPath}, false},
		{"peers subpackage imports peers", importPair{peersImportPath + "/sub", peersImportPath}, false},
		{"host imports ledger", importPair{internalImport("host"), internalImport("ledger")}, false},
		{"host imports standard library", importPair{internalImport("host"), "context"}, false},
		{"ledger imports peers", importPair{internalImport("ledger"), peersImportPath}, true},
		{"external imports peers", importPair{internalImport("external"), peersImportPath}, true},
		{"observe imports peers", importPair{internalImport("observe"), peersImportPath}, true},
		{"dashboard imports peers", importPair{internalImport("dashboard"), peersImportPath}, true},
		{"train imports peers", importPair{trainImportPath, peersImportPath}, true},
		{"stats imports peers", importPair{internalImport("stats"), peersImportPath}, true},
		{"reconcile imports peers", importPair{internalImport("reconcile"), peersImportPath}, true},
		{"telemetry imports peers", importPair{internalImport("telemetry"), peersImportPath}, true},
		{"command imports peers", importPair{modulePath + "/cmd/devflow", peersImportPath}, true},
		{"outside module imports peers", importPair{"example.com/other", peersImportPath}, true},
	})
}

// TestImportPeersSDKBoundary checks that only internal/peers imports the peers SDK.
func TestImportPeersSDKBoundary(t *testing.T) {
	runRuleCases(t, rulePeersSDKBoundary, checkPeersSDKBoundary, []ruleCase{
		{"peers imports peers SDK", importPair{peersImportPath, peersSDKImportPath + "/pkg/peers"}, false},
		{"peers imports peers SDK root", importPair{peersImportPath, peersSDKImportPath}, false},
		{"peers subpackage imports peers SDK", importPair{peersImportPath + "/sub", peersSDKImportPath + "/pkg/peers"}, true},
		{"peers subpackage imports peers SDK root", importPair{peersImportPath + "/sub", peersSDKImportPath}, true},
		{"peers imports standard library", importPair{peersImportPath, "context"}, false},
		{"host imports peers SDK", importPair{internalImport("host"), peersSDKImportPath + "/pkg/peers"}, true},
		{"session imports peers SDK", importPair{internalImport("session"), peersSDKImportPath + "/pkg/peers"}, true},
		{"notify imports peers SDK", importPair{internalImport("notify"), peersSDKImportPath + "/pkg/peers"}, true},
		{"testkit imports peers SDK", importPair{internalImport("testkit"), peersSDKImportPath + "/pkg/peers"}, true},
		{"command imports peers SDK", importPair{modulePath + "/cmd/devflow", peersSDKImportPath}, true},
	})
}

// TestImportPeersSDKBoundaryCoversTestFiles checks repository scanning feeds
// test imports into the peers SDK boundary rule.
func TestImportPeersSDKBoundaryCoversTestFiles(t *testing.T) {
	cases := []struct {
		name      string
		files     map[string]string
		violating []violation
	}{
		{
			name: "other package test imports peers SDK",
			files: map[string]string{
				"internal/host/host.go":      "package host\n",
				"internal/host/host_test.go": "package host\nimport _ \"" + peersSDKImportPath + "/pkg/peers\"\n",
			},
			violating: []violation{{rulePeersSDKBoundary, internalImport("host"), peersSDKImportPath + "/pkg/peers"}},
		},
		{
			name: "peers package test imports peers SDK",
			files: map[string]string{
				"internal/peers/adapter_test.go": "package peers\nimport _ \"" + peersSDKImportPath + "/pkg/peers\"\n",
			},
		},
		{
			name: "peers subpackage test imports peers SDK",
			files: map[string]string{
				"internal/peers/sub/sub_test.go": "package sub\nimport _ \"" + peersSDKImportPath + "/pkg/peers\"\n",
			},
			violating: []violation{{rulePeersSDKBoundary, peersImportPath + "/sub", peersSDKImportPath + "/pkg/peers"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, root, "internal/testkit/testkit.go", "package testkit\n")
			for rel, content := range tc.files {
				writeFile(t, root, rel, content)
			}
			got := repositoryImportViolations(t, root)
			if !slices.Equal(got, tc.violating) {
				t.Errorf("violations = %v, want %v", got, tc.violating)
			}
		})
	}
}

type contentRuleCase struct {
	name      string
	file      contentFile
	violating bool
}

func runContentRuleCases(t *testing.T, rule string, check func([]contentFile) []contentViolation, cases []contentRuleCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := check([]contentFile{tc.file})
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
			if v.rule != rule || v.file != tc.file.path {
				t.Errorf("violation = %+v, want rule %s for %s", v, rule, tc.file.path)
			}
			message := v.Error()
			for _, want := range []string{rule, tc.file.path} {
				if !strings.Contains(message, want) {
					t.Errorf("error %q does not name %q", message, want)
				}
			}
		})
	}
}

// TestImportLegacyMarkerRule checks that production code forbids old aliases, metric names and observe names.
func TestImportLegacyMarkerRule(t *testing.T) {
	runContentRuleCases(t, ruleLegacyMarkers, checkLegacyMarkers, []contentRuleCase{
		{"old MCP server", contentFile{"internal/train/x.go", `const s = "mcp__merge-train__train_status"`}, true},
		{"old MCP path", contentFile{"internal/train/x.go", `const s = "/mcp/train"`}, true},
		{"old MCP config", contentFile{"internal/train/x.go", `const s = "merge-train-mcp.json"`}, true},
		{"old token env", contentFile{"internal/train/x.go", `const s = "MERGE_TRAIN_GITHUB_TOKEN"`}, true},
		{"old modcontract", contentFile{"internal/host/x.go", `import "github.com/wangzw/devflow/internal/modcontract"`}, true},
		{"old version", contentFile{"internal/host/x.go", `import "github.com/wangzw/devflow/internal/version"`}, true},
		{"old merge-train module", contentFile{"internal/host/x.go", `import "github.com/wangzw/merge-train/internal/metrics"`}, true},
		{"old config dir", contentFile{"internal/host/x.go", `const s = ".merge-train/config.yaml"`}, true},
		{"old merge-train metric", contentFile{"internal/train/x.go", `const s = "merge_train_requests_total"`}, true},
		{"old observe metric", contentFile{"internal/observe/x.go", `const s = "observe_requests_total"`}, true},
		{"old observe scope", contentFile{"internal/train/x.go", `const s = "merge-train/observe"`}, true},
		{"old observe schema", contentFile{"internal/observe/x.go", `const s = "merge-train.observe.v1"`}, true},
		{"old observe accept", contentFile{"internal/observe/x.go", `const s = "application/vnd.merge-train.observe+json"`}, true},
		{"old observe header", contentFile{"internal/observe/x.go", `const s = "X-Observe-Schema"`}, true},
		{"old observe cursor header", contentFile{"internal/observe/x.go", `const s = "X-Observe-Cursor"`}, true},
		{"old error URN", contentFile{"internal/train/x.go", `const s = "urn:merge-train:not-found"`}, true},
		{"old problem import", contentFile{"internal/host/x.go", `import "github.com/wangzw/devflow/internal/problem"`}, true},
		{"old problem type", contentFile{"internal/host/x.go", `var e *problem.ConfigError`}, true},
		{"new observe schema", contentFile{"internal/observe/x.go", `const s = "devflow.observe.v1"`}, false},
		{"new observe accept", contentFile{"internal/observe/x.go", `const s = "application/vnd.devflow.observe+json"`}, false},
		{"new observe header", contentFile{"internal/observe/x.go", `const s = "X-Devflow-Observe-Schema"`}, false},
		{"new observe cursor", contentFile{"internal/observe/x.go", `const s = "X-Devflow-Observe-Cursor"`}, false},
		{"new observe metric", contentFile{"internal/metrics/x.go", `const s = "devflow_observe_requests_total"`}, false},
		{"new metric", contentFile{"internal/metrics/x.go", `const s = "devflow_requests_total"`}, false},
		{"merge-train prose", contentFile{"internal/external/x.go", `const s = "merge-train defaults"`}, false},
	})
}

// TestImportLegacyTableRule checks that train migrations and production code use train_* table names only.
func TestImportLegacyTableRule(t *testing.T) {
	runContentRuleCases(t, ruleLegacyTables, checkLegacyTableNames, []contentRuleCase{
		{"old table in migration", contentFile{"internal/train/migrations/sqlite/0001.sql", "CREATE TABLE segments (id integer);"}, true},
		{"old table in SQL query", contentFile{"internal/train/migrations/sqlite/0001.sql", "SELECT * FROM events;"}, true},
		{"old table call", contentFile{"internal/train/store.go", `db.Table("actions").Create(&row)`}, true},
		{"old TableName", contentFile{"internal/train/models.go", `func (row actionRow) TableName() string { return "events" }`}, true},
		{"new migration table", contentFile{"internal/train/migrations/sqlite/0001.sql", "CREATE TABLE train_segments (id integer);"}, false},
		{"new table call", contentFile{"internal/train/store.go", `db.Table("train_actions").Create(&row)`}, false},
		{"new TableName", contentFile{"internal/train/models.go", `func (row actionRow) TableName() string { return "train_events" }`}, false},
		{"other module events table", contentFile{"internal/ledger/migrations/sqlite/0001.sql", "CREATE TABLE events (id integer);"}, false},
		{"other module table call", contentFile{"internal/ledger/store.go", `db.Table("events").Find(&rows)`}, false},
	})
}

// TestImportErrorContractRule checks that error expectations use final urn:devflow: codes and no legacy problem types.
func TestImportErrorContractRule(t *testing.T) {
	runContentRuleCases(t, ruleErrorContract, checkErrorContractFiles, []contentRuleCase{
		{"final devflow code", contentFile{"docs/example.md", `type is "urn:devflow:not-found"`}, false},
		{"devflow prefix mention", contentFile{"docs/example.md", "uses urn:devflow: prefix"}, false},
		{"prose return colon", contentFile{"internal/testkit/l2/train/x_test.go", `"What does Greet return: extra?"`}, false},
		{"unknown devflow code", contentFile{"internal/testkit/l2/train/x_test.go", `"urn:devflow:future-code"`}, true},
		{"foreign speed URN", contentFile{"internal/testkit/l2/train/x_test.go", `"urn:speed:not-found"`}, true},
		{"old merge-train URN", contentFile{"internal/testkit/l2/train/x_test.go", `"urn:merge-train:not-found"`}, true},
		{"old problem import marker", contentFile{"docs/example.md", "import internal/problem"}, true},
		{"old problem type marker", contentFile{"docs/example.md", "problem.ConfigError"}, true},
		{"legacy problem placeholder", contentFile{"docs/example.md", "legacy problem error types"}, true},
		{"allowed non-final type in test file", contentFile{"internal/host/assembly_test.go", `const s = "urn:devflow:evil"`}, false},
		{"new non-final type in previously exempt file", contentFile{"internal/host/assembly_test.go", `const s = "urn:devflow:new-bad-code"`}, true},
		{"new non-final type in untouched test file", contentFile{"internal/host/observe_integration_test.go", `const s = "urn:devflow:new-bad-code"`}, true},
	})
}

// TestInternalPackageOrder checks the unified business ordering and the common metrics package.
func TestInternalPackageOrder(t *testing.T) {
	rank := func(name string) int {
		index, ok := businessRank(name)
		if !ok {
			t.Fatalf("businessPackages does not contain %q", name)
		}
		return index
	}
	if rank("host") >= rank("dashboard") || rank("dashboard") >= rank("observe") ||
		rank("observe") >= rank("stats") || rank("stats") >= rank("train") ||
		rank("train") >= rank("external") || rank("external") >= rank("peers") {
		t.Fatalf("businessPackages order = %v, want host < dashboard < observe < stats < train < external < peers", businessPackages)
	}
	if len(businessPackages) == 0 || businessPackages[len(businessPackages)-1] != "peers" {
		t.Fatalf("businessPackages = %v, want peers as the last item", businessPackages)
	}
	if slices.Contains(businessPackages, "metrics") {
		t.Fatalf("businessPackages = %v, must not include common package metrics", businessPackages)
	}
	if !slices.Contains(commonPackages, "metrics") {
		t.Fatalf("commonPackages = %v, want metrics", commonPackages)
	}
}

// TestClassifyInternalPackage checks how internal import paths map to business, common, testkit and unknown packages.
func TestClassifyInternalPackage(t *testing.T) {
	cases := []struct {
		importPath string
		wantClass  packageClass
		wantOwner  string
	}{
		{internalImport("host"), packageBusiness, "host"},
		{internalImport("host", "l3"), packageBusiness, "host"},
		{internalImport("stats"), packageBusiness, "stats"},
		{internalImport("observe"), packageBusiness, "observe"},
		{internalImport("telemetry"), packageBusiness, "telemetry"},
		{trainImportPath, packageBusiness, "train"},
		{internalImport("train", "mcp"), packageBusiness, "train"},
		{internalImport("external", "github"), packageBusiness, "external"},
		{externalGitHubImportPath, packageBusiness, "external"},
		{peersImportPath, packageBusiness, "peers"},
		{internalImport("peers", "sub"), packageBusiness, "peers"},
		{internalImport("notify", "recipients"), packageBusiness, "notify"},
		{internalImport("reconcile", "rules"), packageBusiness, "reconcile"},
		{internalImport("clock"), packageCommon, "clock"},
		{internalImport("apperr"), packageCommon, "apperr"},
		{internalImport("metrics"), packageCommon, "metrics"},
		{internalImport("mdtext"), packageCommon, "mdtext"},
		{internalImport("testkit"), packageTestkit, "testkit"},
		{internalImport("testkit", "harness"), packageTestkit, "testkit"},
		{internalImport("testkit", "fakegithub"), packageTestkit, "testkit"},
		{internalImport("testkit", "sandbox"), packageTestkit, "testkit"},
		{internalImport("testkit", "l1", "train"), packageTestkit, "testkit"},
		{internalImport("testkit", "l2", "observe"), packageTestkit, "testkit"},
		{internalImport("testkit", "evals", "scenarios"), packageTestkit, "testkit"},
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
		{internalImport("testkit", "fakegithub"), trainImportPath},
		{internalImport("observe"), internalImport("dashboard")},
		{internalImport("host"), problemImportPath},
		{observeImportPath, openAPIGeneratorImportPath},
		{trainImportPath, openAPIGeneratorImportPath},
		{externalGitHubImportPath, internalImport("apperr")},
		{internalImport("host"), peersSDKImportPath + "/pkg/peers"},
		{internalImport("external"), peersImportPath},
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
	writeFile(t, root, "internal/testkit/l2/observe/probe_test.go", "package observe\nimport \"net/http\"\n")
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
		internalImport("testkit", "l2", "observe"),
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
	wantTestFilePairs := []importPair{
		{"internal/ledger/derive_state_test.go", "gorm.io/gorm"},
		{"internal/testkit/l2/observe/probe_test.go", "net/http"},
	}
	if !slices.Equal(scan.testFilePairs, wantTestFilePairs) {
		t.Errorf("testFilePairs = %v, want %v", scan.testFilePairs, wantTestFilePairs)
	}
	wantTestPackagePairs := []importPair{
		{internalImport("ledger"), "gorm.io/gorm"},
		{internalImport("testkit", "l2", "observe"), "net/http"},
	}
	if !slices.Equal(scan.testPackagePairs, wantTestPackagePairs) {
		t.Errorf("testPackagePairs = %v, want %v", scan.testPackagePairs, wantTestPackagePairs)
	}
}

// TestPackageImports checks that production packages in the repository obey the import rules, including that only testkit code imports testkit, and every internal package is classified.
func TestPackageImports(t *testing.T) {
	checkRepositoryImports(t)
}

func checkRepositoryImports(t *testing.T) {
	t.Helper()
	for _, v := range repositoryImportViolations(t, repositoryRoot(t)) {
		t.Error(&v)
	}
}

func repositoryImportViolations(t *testing.T, root string) []violation {
	t.Helper()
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
	violations = append(violations, checkLegacyImports(scan.testFilePairs)...)
	violations = append(violations, checkObserveOpenAPIImports(scan.testPackagePairs)...)
	violations = append(violations, checkPeersSDKBoundary(scan.testPackagePairs)...)
	return violations
}

// TestImportRepositoryRules checks repository-wide static rules: legacy imports, aliases, old train table names, no observe OpenAPI fragment, and the final apperr error contract in tests, fixtures and docs.
func TestImportRepositoryRules(t *testing.T) {
	checkRepositoryImports(t)
	root := repositoryRoot(t)
	sources, err := scanStaticSources(root)
	if err != nil {
		t.Fatalf("scanStaticSources(%s): %v", root, err)
	}
	if len(sources.productionGo) == 0 || len(sources.json) == 0 || len(sources.docs) == 0 {
		t.Fatalf("scanStaticSources(%s) found incomplete sources: productionGo=%d json=%d docs=%d",
			root, len(sources.productionGo), len(sources.json), len(sources.docs))
	}
	var checkedForTables []contentFile
	checkedForTables = append(checkedForTables, sources.productionGo...)
	checkedForTables = append(checkedForTables, sources.sql...)
	violations := checkLegacyMarkers(checkedForTables)
	violations = append(violations, checkLegacyTableNames(checkedForTables)...)
	violations = append(violations, checkObserveOpenAPIFiles(sources.paths, sources.openAPIFragments)...)
	var errorContractFiles []contentFile
	errorContractFiles = append(errorContractFiles, sources.productionGo...)
	errorContractFiles = append(errorContractFiles, sources.testGo...)
	errorContractFiles = append(errorContractFiles, sources.json...)
	errorContractFiles = append(errorContractFiles, sources.docs...)
	violations = append(violations, checkErrorContractFiles(errorContractFiles)...)
	for _, v := range violations {
		t.Error(&v)
	}
}
