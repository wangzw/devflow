package external

import "strings"

const sizeRulesVersion = 2

type category int

const (
	categoryCode category = iota
	categoryTest
	categoryDocs
	categoryGenerated
)

const (
	attrLinguistGenerated     = "linguist-generated"
	attrLinguistDocumentation = "linguist-documentation"
	attrDevflowTest           = "devflow-test"
)

type attrMark int

const (
	attrUnmarked attrMark = iota
	attrMarked
	attrCancelled
)

func classifyChange(relPath string, attrs map[string]string) category {
	generated := attrState(attrs, attrLinguistGenerated)
	documentation := attrState(attrs, attrLinguistDocumentation)
	test := attrState(attrs, attrDevflowTest)
	switch {
	case generated == attrMarked:
		return categoryGenerated
	case documentation == attrMarked:
		return categoryDocs
	case test == attrMarked:
		return categoryTest
	}

	name, dirs := splitPath(relPath)
	if generated != attrCancelled && isLockFile(name) {
		return categoryGenerated
	}
	if test != attrCancelled && (isTestFileName(name) || hasDir(dirs, isTestDir)) {
		return categoryTest
	}
	if documentation != attrCancelled && (isDocsFileName(name) || hasDir(dirs, isDocsDir)) {
		return categoryDocs
	}
	return categoryCode
}

func attrState(attrs map[string]string, name string) attrMark {
	switch attrs[name] {
	case "set", "true":
		return attrMarked
	case "unset", "false":
		return attrCancelled
	default:
		return attrUnmarked
	}
}

func splitPath(relPath string) (name string, dirs []string) {
	if i := strings.LastIndexByte(relPath, '/'); i >= 0 {
		return relPath[i+1:], strings.Split(relPath[:i], "/")
	}
	return relPath, nil
}

func hasDir(dirs []string, match func(string) bool) bool {
	for _, dir := range dirs {
		if match(dir) {
			return true
		}
	}
	return false
}

func isLockFile(name string) bool {
	switch name {
	case "go.sum", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "Cargo.lock", "poetry.lock", "uv.lock":
		return true
	}
	return false
}

func isTestFileName(name string) bool {
	return strings.Contains(name, "_test.") ||
		strings.Contains(name, ".test.") ||
		strings.Contains(name, ".spec.") ||
		(strings.HasPrefix(name, "test_") && strings.HasSuffix(name, ".py")) ||
		isShellTestName(name)
}

func isShellTestName(name string) bool {
	if strings.HasSuffix(name, ".bats") {
		return true
	}
	shell := strings.HasSuffix(name, ".sh") || strings.HasSuffix(name, ".bash")
	if !shell {
		return false
	}
	return strings.HasSuffix(name, "-test.sh") || strings.HasSuffix(name, "-test.bash") ||
		strings.HasPrefix(name, "test-") || strings.HasPrefix(name, "test_")
}

func isTestDir(name string) bool {
	switch name {
	case "test", "tests", "testdata", "e2e", "fixtures", "__tests__", "__fixtures__", "__mocks__":
		return true
	}
	return false
}

func isDocsFileName(name string) bool {
	return strings.HasSuffix(name, ".md") ||
		strings.HasSuffix(name, ".rst") ||
		strings.HasSuffix(name, ".adoc") ||
		strings.HasPrefix(name, "LICENSE")
}

func isDocsDir(name string) bool {
	return name == "docs"
}
