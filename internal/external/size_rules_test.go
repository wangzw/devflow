package external

import (
	"fmt"
	"testing"
)

const (
	genAttr  = "linguist-generated"
	docAttr  = "linguist-documentation"
	testAttr = "devflow-test"
)

type sizeRuleCase struct {
	name  string
	path  string
	attrs map[string]string
	want  category
}

func ruleAttrs(pairs ...string) map[string]string {
	attrs := make(map[string]string, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		attrs[pairs[i]] = pairs[i+1]
	}
	return attrs
}

func runSizeRuleCases(t *testing.T, cases []sizeRuleCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := classifyChange(tc.path, tc.attrs)
			if got != tc.want {
				t.Errorf("classifyChange(%q, %v) = %s, want %s", tc.path, tc.attrs, categoryText(got), categoryText(tc.want))
			}
		})
	}
}

func categoryText(c category) string {
	switch c {
	case categoryCode:
		return "code"
	case categoryTest:
		return "test"
	case categoryDocs:
		return "docs"
	case categoryGenerated:
		return "generated"
	default:
		return fmt.Sprintf("category(%d)", int(c))
	}
}

// TestSizeRulesVersion checks the built-in rules are at version 2.
func TestSizeRulesVersion(t *testing.T) {
	if sizeRulesVersion != 2 {
		t.Errorf("sizeRulesVersion = %d, want 2", sizeRulesVersion)
	}
}

// TestSizeRulesMarks checks that the three repository marks classify paths in priority order.
func TestSizeRulesMarks(t *testing.T) {
	runSizeRuleCases(t, []sizeRuleCase{
		{name: "generated set", path: "main.go", attrs: ruleAttrs(genAttr, "set"), want: categoryGenerated},
		{name: "generated true", path: "main.go", attrs: ruleAttrs(genAttr, "true"), want: categoryGenerated},
		{name: "documentation set", path: "main.go", attrs: ruleAttrs(docAttr, "set"), want: categoryDocs},
		{name: "documentation true", path: "main.go", attrs: ruleAttrs(docAttr, "true"), want: categoryDocs},
		{name: "test set", path: "main.go", attrs: ruleAttrs(testAttr, "set"), want: categoryTest},
		{name: "test true", path: "main.go", attrs: ruleAttrs(testAttr, "true"), want: categoryTest},
		{name: "generated before documentation", path: "main.go", attrs: ruleAttrs(genAttr, "set", docAttr, "set"), want: categoryGenerated},
		{name: "generated before test", path: "main.go", attrs: ruleAttrs(genAttr, "set", testAttr, "set"), want: categoryGenerated},
		{name: "documentation before test", path: "main.go", attrs: ruleAttrs(docAttr, "set", testAttr, "set"), want: categoryDocs},
		{name: "generated before both", path: "main.go", attrs: ruleAttrs(genAttr, "true", docAttr, "true", testAttr, "true"), want: categoryGenerated},
		{name: "generated unset leaves documentation", path: "main.go", attrs: ruleAttrs(genAttr, "unset", docAttr, "set"), want: categoryDocs},
		{name: "generated unset leaves test", path: "main.go", attrs: ruleAttrs(genAttr, "unset", testAttr, "set"), want: categoryTest},
		{name: "documentation unset leaves test", path: "main.go", attrs: ruleAttrs(docAttr, "unset", testAttr, "set"), want: categoryTest},
		{name: "documentation false leaves test", path: "main.go", attrs: ruleAttrs(docAttr, "false", testAttr, "true"), want: categoryTest},
		{name: "generated mark on text file", path: "notes.txt", attrs: ruleAttrs(genAttr, "set"), want: categoryGenerated},
		{name: "test mark on markdown file", path: "guide.md", attrs: ruleAttrs(testAttr, "set"), want: categoryTest},
	})
}

// TestSizeRulesLockFiles checks the seven lock file names at the root and in nested directories.
func TestSizeRulesLockFiles(t *testing.T) {
	cases := make([]sizeRuleCase, 0, 28)
	locks := []string{
		"go.sum",
		"package-lock.json",
		"pnpm-lock.yaml",
		"yarn.lock",
		"Cargo.lock",
		"poetry.lock",
		"uv.lock",
	}
	for _, lock := range locks {
		cases = append(cases,
			sizeRuleCase{name: "root " + lock, path: lock, want: categoryGenerated},
			sizeRuleCase{name: "nested " + lock, path: "pkg/deps/" + lock, want: categoryGenerated},
		)
	}
	cases = append(cases,
		sizeRuleCase{name: "backup suffix", path: "go.sum.bak", want: categoryCode},
		sizeRuleCase{name: "nested backup suffix", path: "pkg/go.sum.bak", want: categoryCode},
		sizeRuleCase{name: "uppercase go.sum", path: "GO.SUM", want: categoryCode},
		sizeRuleCase{name: "lowercase Cargo.lock", path: "cargo.lock", want: categoryCode},
		sizeRuleCase{name: "prefix before lock name", path: "mygo.sum", want: categoryCode},
		sizeRuleCase{name: "lock name as directory", path: "go.sum/notes.txt", want: categoryCode},
		sizeRuleCase{name: "lock in docs directory", path: "docs/go.sum", want: categoryGenerated},
		sizeRuleCase{name: "lock in tests directory", path: "tests/go.sum", want: categoryGenerated},
		sizeRuleCase{name: "lock below docsx", path: "docsx/uv.lock", want: categoryGenerated},
	)
	runSizeRuleCases(t, cases)
}

// TestSizeRulesTestRules checks built-in test directory names and file name patterns.
func TestSizeRulesTestRules(t *testing.T) {
	cases := make([]sizeRuleCase, 0, 64)
	dirs := []string{"test", "tests", "testdata", "e2e", "fixtures", "__tests__", "__fixtures__", "__mocks__"}
	for _, dir := range dirs {
		cases = append(cases,
			sizeRuleCase{name: "root dir " + dir, path: dir + "/main.go", want: categoryTest},
			sizeRuleCase{name: "nested dir " + dir, path: "pkg/" + dir + "/main.go", want: categoryTest},
		)
	}
	cases = append(cases,
		sizeRuleCase{name: "deep test directory", path: "a/b/test/c/main.go", want: categoryTest},
		sizeRuleCase{name: "testing directory", path: "testing/code.go", want: categoryCode},
		sizeRuleCase{name: "mytest directory", path: "mytest/x.go", want: categoryCode},
		sizeRuleCase{name: "testdata prefix directory", path: "testdata2/code.go", want: categoryCode},
		sizeRuleCase{name: "test prefix directory", path: "pretest/code.go", want: categoryCode},
		sizeRuleCase{name: "test suffix directory", path: "test-old/code.go", want: categoryCode},
		sizeRuleCase{name: "e2e suffix directory", path: "e2es/code.go", want: categoryCode},
		sizeRuleCase{name: "file named test", path: "test", want: categoryCode},
		sizeRuleCase{name: "file named tests", path: "pkg/tests", want: categoryCode},
		sizeRuleCase{name: "case Tests directory", path: "Tests/code.go", want: categoryCode},
		sizeRuleCase{name: "case TEST directory", path: "TEST/code.go", want: categoryCode},
		sizeRuleCase{name: "case Testdata directory", path: "Testdata/code.go", want: categoryCode},
		sizeRuleCase{name: "case __TESTS__ directory", path: "__TESTS__/code.go", want: categoryCode},

		sizeRuleCase{name: "root _test pattern", path: "foo_test.go", want: categoryTest},
		sizeRuleCase{name: "nested _test pattern", path: "pkg/foo_test.py", want: categoryTest},
		sizeRuleCase{name: "deep _test pattern", path: "a/b/foo_test.ts", want: categoryTest},
		sizeRuleCase{name: "root test_ pattern", path: "test_tool.py", want: categoryTest},
		sizeRuleCase{name: "nested test_ pattern", path: "pkg/test_tool.py", want: categoryTest},
		sizeRuleCase{name: "deep test_ pattern", path: "a/b/test_deep.py", want: categoryTest},
		sizeRuleCase{name: "root .test pattern", path: "app.test.js", want: categoryTest},
		sizeRuleCase{name: "nested .test pattern", path: "web/src/app.test.ts", want: categoryTest},
		sizeRuleCase{name: "root .spec pattern", path: "app.spec.ts", want: categoryTest},
		sizeRuleCase{name: "nested .spec pattern", path: "pkg/app.spec.js", want: categoryTest},

		sizeRuleCase{name: "_test without extension", path: "foo_test", want: categoryCode},
		sizeRuleCase{name: "_tests plural", path: "foo_tests.go", want: categoryCode},
		sizeRuleCase{name: "test_ wrong extension", path: "test_tool.txt", want: categoryCode},
		sizeRuleCase{name: "Test_ prefix case", path: "Test_tool.py", want: categoryCode},
		sizeRuleCase{name: "uppercase _test token", path: "foo_TEST.go", want: categoryCode},
		sizeRuleCase{name: "_test uppercase extension", path: "foo_test.GO", want: categoryTest},
		sizeRuleCase{name: "mytest_ prefix", path: "mytest_tool.py", want: categoryCode},
		sizeRuleCase{name: ".test without extension", path: "app.test", want: categoryCode},
		sizeRuleCase{name: ".tests plural", path: "app.tests.js", want: categoryCode},
		sizeRuleCase{name: ".spec without extension", path: "app.spec", want: categoryCode},
		sizeRuleCase{name: ".specs plural", path: "app.specs.js", want: categoryCode},
		sizeRuleCase{name: "test file name as directory", path: "foo_test.go/code.go", want: categoryCode},
		sizeRuleCase{name: "test pattern below docs directory", path: "docs/app.spec.ts", want: categoryTest},
		sizeRuleCase{name: "docs file below tests directory", path: "tests/README.md", want: categoryTest},
		sizeRuleCase{name: "license below tests directory", path: "tests/LICENSE", want: categoryTest},
		sizeRuleCase{name: "shell -test.sh", path: "tools/release-test.sh", want: categoryTest},
		sizeRuleCase{name: "shell -test.bash", path: "a/b-test.bash", want: categoryTest},
		sizeRuleCase{name: "shell test- prefix", path: "test-env.sh", want: categoryTest},
		sizeRuleCase{name: "shell test_ prefix", path: "test_helper.sh", want: categoryTest},
		sizeRuleCase{name: "bash test- prefix", path: "test-x.bash", want: categoryTest},
		sizeRuleCase{name: "bash test_ prefix", path: "test_x.bash", want: categoryTest},
		sizeRuleCase{name: "bats file", path: "check.bats", want: categoryTest},
		sizeRuleCase{name: "plain shell script", path: "tools/release.sh", want: categoryCode},
		sizeRuleCase{name: "latest shell script", path: "latest.sh", want: categoryCode},
		sizeRuleCase{name: "test.sh without separator", path: "test.sh", want: categoryCode},
		sizeRuleCase{name: "contest shell script", path: "contest.sh", want: categoryCode},
		sizeRuleCase{name: "shell test case-sensitive", path: "Foo-Test.sh", want: categoryCode},
		sizeRuleCase{name: "shell test wrong extension", path: "release-test.shx", want: categoryCode},
		sizeRuleCase{name: "test pattern below space path", path: "pkg with space/foo_test.go", want: categoryTest},
	)
	runSizeRuleCases(t, cases)
}

// TestSizeRulesDocsRules checks built-in documentation directory names and file name patterns.
func TestSizeRulesDocsRules(t *testing.T) {
	runSizeRuleCases(t, []sizeRuleCase{
		{name: "root docs directory", path: "docs/code.go", attrs: nil, want: categoryDocs},
		{name: "nested docs directory", path: "pkg/docs/code.go", want: categoryDocs},
		{name: "deep docs directory", path: "a/b/docs/guide.txt", want: categoryDocs},
		{name: "docsx directory with md file", path: "docsx/a.md", want: categoryDocs},
		{name: "docsx directory with go file", path: "docsx/a.go", want: categoryCode},
		{name: "doc directory", path: "doc/code.go", want: categoryCode},
		{name: "mydocs directory", path: "mydocs/code.go", want: categoryCode},
		{name: "case Docs directory", path: "Docs/code.go", want: categoryCode},
		{name: "case DOCS directory", path: "DOCS/code.go", want: categoryCode},
		{name: "file named docs", path: "docs", want: categoryCode},
		{name: "nested file named docs", path: "pkg/docs", want: categoryCode},
		{name: "docs.go file", path: "docs.go", want: categoryCode},
		{name: "nested docs.go file", path: "pkg/docs.go", want: categoryCode},

		{name: "root md pattern", path: "README.md", want: categoryDocs},
		{name: "nested md pattern", path: "pkg/README.md", want: categoryDocs},
		{name: "deep md pattern", path: "a/b/notes.md", want: categoryDocs},
		{name: "root rst pattern", path: "guide.rst", want: categoryDocs},
		{name: "nested rst pattern", path: "pkg/guide.rst", want: categoryDocs},
		{name: "root adoc pattern", path: "manual.adoc", want: categoryDocs},
		{name: "nested adoc pattern", path: "pkg/manual.adoc", want: categoryDocs},
		{name: "root LICENSE", path: "LICENSE", want: categoryDocs},
		{name: "root LICENSE.txt", path: "LICENSE.txt", want: categoryDocs},
		{name: "nested LICENSE", path: "src/LICENSE", want: categoryDocs},
		{name: "nested LICENSE suffix", path: "pkg/LICENSE-MIT", want: categoryDocs},
		{name: "LICENSE markdown", path: "LICENSE.md", want: categoryDocs},

		{name: "README without extension", path: "README", want: categoryCode},
		{name: "README text", path: "README.txt", want: categoryCode},
		{name: "README uppercase extension", path: "README.MD", want: categoryCode},
		{name: "md backup", path: "notes.md.bak", want: categoryCode},
		{name: "LICENSE directory", path: "LICENSE/code.go", want: categoryCode},
		{name: "lowercase licenses", path: "licenses", want: categoryCode},
		{name: "mixed case License", path: "License", want: categoryCode},
		{name: "prefix before LICENSE", path: "MYLICENSE", want: categoryCode},
		{name: "uppercase rst", path: "GUIDE.RST", want: categoryCode},
		{name: "adoc backup", path: "manual.adoc.old", want: categoryCode},
		{name: "plain text", path: "notes.txt", want: categoryCode},
		{name: "md name as directory", path: "notes.md/code.go", want: categoryCode},
		{name: "non-ASCII md path", path: "文档/说明.md", want: categoryDocs},
		{name: "space in directory", path: "my docs/guide.rst", want: categoryDocs},
		{name: "docs directory before generated lock", path: "docs/package-lock.json", want: categoryGenerated},
	})
}

// TestSizeRulesPriorityAndCancel checks conflicts between marks and built-in rules and fall-through after cancels.
func TestSizeRulesPriorityAndCancel(t *testing.T) {
	runSizeRuleCases(t, []sizeRuleCase{
		{name: "documentation mark overrides lock", path: "go.sum", attrs: ruleAttrs(docAttr, "set"), want: categoryDocs},
		{name: "documentation true overrides lock", path: "go.sum", attrs: ruleAttrs(docAttr, "true"), want: categoryDocs},
		{name: "test mark overrides lock", path: "go.sum", attrs: ruleAttrs(testAttr, "set"), want: categoryTest},
		{name: "generated mark on test file", path: "tests/a_test.go", attrs: ruleAttrs(genAttr, "set"), want: categoryGenerated},
		{name: "documentation mark on test file", path: "tests/a_test.go", attrs: ruleAttrs(docAttr, "set"), want: categoryDocs},
		{name: "generated mark on markdown", path: "README.md", attrs: ruleAttrs(genAttr, "true"), want: categoryGenerated},
		{name: "test mark on markdown", path: "README.md", attrs: ruleAttrs(testAttr, "true"), want: categoryTest},
		{name: "documentation mark on test pattern", path: "a_test.go", attrs: ruleAttrs(docAttr, "set"), want: categoryDocs},
		{name: "test mark on docs directory", path: "docs/a.go", attrs: ruleAttrs(testAttr, "set"), want: categoryTest},
		{name: "generated mark on docs directory", path: "docs/a.go", attrs: ruleAttrs(genAttr, "set"), want: categoryGenerated},
		{name: "lock before tests directory", path: "tests/go.sum", attrs: nil, want: categoryGenerated},
		{name: "test directory before docs pattern", path: "tests/README.md", want: categoryTest},
		{name: "test dir before docs dir", path: "test/docs/a.go", want: categoryTest},
		{name: "test directory before rst pattern", path: "e2e/guide.rst", want: categoryTest},

		{name: "generated cancel skips lock", path: "go.sum", attrs: ruleAttrs(genAttr, "unset"), want: categoryCode},
		{name: "generated false skips lock", path: "pkg/yarn.lock", attrs: ruleAttrs(genAttr, "false"), want: categoryCode},
		{name: "generated cancel keeps test built-in", path: "tests/a_test.go", attrs: ruleAttrs(genAttr, "unset"), want: categoryTest},
		{name: "generated cancel keeps docs built-in", path: "README.md", attrs: ruleAttrs(genAttr, "false"), want: categoryDocs},
		{name: "generated cancel falls to docs dir", path: "docs/go.sum", attrs: ruleAttrs(genAttr, "unset"), want: categoryDocs},
		{name: "generated cancel falls to tests dir", path: "tests/go.sum", attrs: ruleAttrs(genAttr, "unset"), want: categoryTest},
		{name: "generated cancel leaves docs mark", path: "go.sum", attrs: ruleAttrs(genAttr, "unset", docAttr, "set"), want: categoryDocs},
		{name: "generated false leaves test mark", path: "go.sum", attrs: ruleAttrs(genAttr, "false", testAttr, "set"), want: categoryTest},

		{name: "test cancel skips shell test", path: "tools/release-test.sh", attrs: ruleAttrs(testAttr, "unset"), want: categoryCode},
		{name: "test cancel skips _test pattern", path: "a_test.go", attrs: ruleAttrs(testAttr, "unset"), want: categoryCode},
		{name: "test false skips test_ pattern", path: "test_tool.py", attrs: ruleAttrs(testAttr, "false"), want: categoryCode},
		{name: "test cancel skips spec pattern", path: "app.spec.ts", attrs: ruleAttrs(testAttr, "unset"), want: categoryCode},
		{name: "test cancel skips tests dir", path: "tests/a.go", attrs: ruleAttrs(testAttr, "unset"), want: categoryCode},
		{name: "test false skips testdata dir", path: "pkg/testdata/a.go", attrs: ruleAttrs(testAttr, "false"), want: categoryCode},
		{name: "test cancel falls to docs pattern", path: "tests/README.md", attrs: ruleAttrs(testAttr, "unset"), want: categoryDocs},
		{name: "test cancel falls to LICENSE pattern", path: "tests/LICENSE", attrs: ruleAttrs(testAttr, "unset"), want: categoryDocs},
		{name: "test cancel falls to docs dir", path: "docs/a_test.go", attrs: ruleAttrs(testAttr, "unset"), want: categoryDocs},
		{name: "test cancel keeps lock", path: "go.sum", attrs: ruleAttrs(testAttr, "unset"), want: categoryGenerated},
		{name: "test cancel keeps lock in tests dir", path: "tests/go.sum", attrs: ruleAttrs(testAttr, "unset"), want: categoryGenerated},
		{name: "test cancel leaves generated mark", path: "a_test.go", attrs: ruleAttrs(testAttr, "unset", genAttr, "set"), want: categoryGenerated},

		{name: "documentation cancel skips md", path: "a.md", attrs: ruleAttrs(docAttr, "unset"), want: categoryCode},
		{name: "documentation false skips rst", path: "guide.rst", attrs: ruleAttrs(docAttr, "false"), want: categoryCode},
		{name: "documentation cancel skips docs dir", path: "docs/a.go", attrs: ruleAttrs(docAttr, "unset"), want: categoryCode},
		{name: "documentation cancel skips LICENSE", path: "LICENSE", attrs: ruleAttrs(docAttr, "unset"), want: categoryCode},
		{name: "documentation false skips nested LICENSE", path: "pkg/LICENSE.txt", attrs: ruleAttrs(docAttr, "false"), want: categoryCode},
		{name: "documentation cancel keeps lock", path: "go.sum", attrs: ruleAttrs(docAttr, "unset"), want: categoryGenerated},
		{name: "documentation cancel keeps test pattern", path: "a_test.go", attrs: ruleAttrs(docAttr, "unset"), want: categoryTest},
		{name: "documentation cancel keeps test dir with md", path: "tests/a.md", attrs: ruleAttrs(docAttr, "unset"), want: categoryTest},
		{name: "documentation cancel keeps test before docs dir", path: "docs/a_test.go", attrs: ruleAttrs(docAttr, "unset"), want: categoryTest},
		{name: "documentation cancel leaves test mark", path: "docs/a.go", attrs: ruleAttrs(docAttr, "unset", testAttr, "set"), want: categoryTest},
		{name: "documentation false leaves generated mark", path: "docs/a.go", attrs: ruleAttrs(docAttr, "false", genAttr, "set"), want: categoryGenerated},

		{name: "all cancels on lock", path: "go.sum", attrs: ruleAttrs(genAttr, "unset", docAttr, "unset", testAttr, "unset"), want: categoryCode},
		{name: "test and docs cancel on tests markdown", path: "tests/README.md", attrs: ruleAttrs(testAttr, "unset", docAttr, "unset"), want: categoryCode},
		{name: "test and docs cancel on docs code", path: "docs/a.go", attrs: ruleAttrs(testAttr, "unset", docAttr, "unset"), want: categoryCode},
		{name: "generated and test cancel on tests lock", path: "tests/go.sum", attrs: ruleAttrs(genAttr, "unset", testAttr, "unset"), want: categoryCode},
		{name: "generated and docs cancel on docs lock", path: "docs/go.sum", attrs: ruleAttrs(genAttr, "unset", docAttr, "unset"), want: categoryCode},

		{name: "unspecified generated keeps lock", path: "go.sum", attrs: ruleAttrs(genAttr, "unspecified"), want: categoryGenerated},
		{name: "unclear generated keeps lock", path: "go.sum", attrs: ruleAttrs(genAttr, "maybe"), want: categoryGenerated},
		{name: "empty generated keeps lock", path: "go.sum", attrs: ruleAttrs(genAttr, ""), want: categoryGenerated},
		{name: "unspecified documentation keeps md", path: "a.md", attrs: ruleAttrs(docAttr, "unspecified"), want: categoryDocs},
		{name: "unclear documentation keeps docs dir", path: "docs/a.go", attrs: ruleAttrs(docAttr, "maybe"), want: categoryDocs},
		{name: "empty documentation keeps rst", path: "README.rst", attrs: ruleAttrs(docAttr, ""), want: categoryDocs},
		{name: "unspecified test keeps test file", path: "a_test.go", attrs: ruleAttrs(testAttr, "unspecified"), want: categoryTest},
		{name: "unclear test keeps test dir", path: "tests/a.go", attrs: ruleAttrs(testAttr, "maybe"), want: categoryTest},
		{name: "empty test keeps spec", path: "app.spec.ts", attrs: ruleAttrs(testAttr, ""), want: categoryTest},
		{name: "all unspecified code", path: "main.go", attrs: ruleAttrs(genAttr, "unspecified", docAttr, "unspecified", testAttr, "unspecified"), want: categoryCode},
	})
}

// TestSizeRulesAttributeValues checks the set, true, unset, false, unspecified and absent attribute forms.
func TestSizeRulesAttributeValues(t *testing.T) {
	cases := []sizeRuleCase{
		{name: "generated set", path: "go.sum", attrs: ruleAttrs(genAttr, "set"), want: categoryGenerated},
		{name: "generated true", path: "go.sum", attrs: ruleAttrs(genAttr, "true"), want: categoryGenerated},
		{name: "generated unset", path: "go.sum", attrs: ruleAttrs(genAttr, "unset"), want: categoryCode},
		{name: "generated false", path: "go.sum", attrs: ruleAttrs(genAttr, "false"), want: categoryCode},
		{name: "generated unspecified", path: "go.sum", attrs: ruleAttrs(genAttr, "unspecified"), want: categoryGenerated},
		{name: "generated absent", path: "go.sum", attrs: nil, want: categoryGenerated},

		{name: "documentation set", path: "a.md", attrs: ruleAttrs(docAttr, "set"), want: categoryDocs},
		{name: "documentation true", path: "a.md", attrs: ruleAttrs(docAttr, "true"), want: categoryDocs},
		{name: "documentation unset", path: "a.md", attrs: ruleAttrs(docAttr, "unset"), want: categoryCode},
		{name: "documentation false", path: "a.md", attrs: ruleAttrs(docAttr, "false"), want: categoryCode},
		{name: "documentation unspecified", path: "a.md", attrs: ruleAttrs(docAttr, "unspecified"), want: categoryDocs},
		{name: "documentation absent", path: "a.md", attrs: nil, want: categoryDocs},

		{name: "test set", path: "a_test.go", attrs: ruleAttrs(testAttr, "set"), want: categoryTest},
		{name: "test true", path: "a_test.go", attrs: ruleAttrs(testAttr, "true"), want: categoryTest},
		{name: "test unset", path: "a_test.go", attrs: ruleAttrs(testAttr, "unset"), want: categoryCode},
		{name: "test false", path: "a_test.go", attrs: ruleAttrs(testAttr, "false"), want: categoryCode},
		{name: "test unspecified", path: "a_test.go", attrs: ruleAttrs(testAttr, "unspecified"), want: categoryTest},
		{name: "test absent", path: "a_test.go", attrs: nil, want: categoryTest},
	}
	runSizeRuleCases(t, cases)
}

// TestSizeRulesCodeFallback checks that unclassified paths are code.
func TestSizeRulesCodeFallback(t *testing.T) {
	runSizeRuleCases(t, []sizeRuleCase{
		{name: "go source", path: "main.go", attrs: nil, want: categoryCode},
		{name: "nested javascript", path: "src/util.js", want: categoryCode},
		{name: "makefile", path: "Makefile", want: categoryCode},
		{name: "readme boundary", path: "README", want: categoryCode},
		{name: "lock backup", path: "go.sum.bak", want: categoryCode},
		{name: "testing dir", path: "testing/a.go", want: categoryCode},
		{name: "mytest dir", path: "mytest/x.go", want: categoryCode},
		{name: "docsx go file", path: "docsx/a.go", want: categoryCode},
		{name: "plain text", path: "notes.txt", want: categoryCode},
		{name: "any cancel on code", path: "main.go", attrs: ruleAttrs(genAttr, "unset", docAttr, "false", testAttr, "unset"), want: categoryCode},
	})
}
