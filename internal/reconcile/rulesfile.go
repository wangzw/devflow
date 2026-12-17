package reconcile

import (
	"bytes"
	"fmt"
	"os"

	"github.com/wangzw/devflow/internal/reconcile/rules"
)

type rulesFile struct {
	path  string
	parse func([]byte) (*rules.Rules, error)

	content   []byte
	loaded    bool
	lastValid bool
	rules     *rules.Rules
	invalid   int
	lastErr   error
}

func newRulesFile(path string) *rulesFile {
	return &rulesFile{path: path}
}

func (f *rulesFile) refresh() (*rules.Rules, string) {
	content, err := os.ReadFile(f.path)
	if err != nil {
		f.loaded = false
		f.invalid++
		f.lastErr = err
		return f.result()
	}
	if f.loaded && bytes.Equal(content, f.content) {
		if f.lastValid {
			f.invalid = 0
			f.lastErr = nil
			return f.rules, ""
		}
		f.invalid++
		return f.result()
	}

	f.content = content
	f.loaded = true
	parse := f.parse
	if parse == nil {
		parse = rules.Parse
	}
	parsed, err := parse(content)
	if err != nil {
		f.lastValid = false
		f.invalid++
		f.lastErr = err
		return f.result()
	}
	f.lastValid = true
	f.rules = parsed
	f.invalid = 0
	f.lastErr = nil
	return parsed, ""
}

func (f *rulesFile) result() (*rules.Rules, string) {
	if f.invalid < 2 || f.lastErr == nil {
		return f.rules, ""
	}
	return f.rules, fmt.Sprintf("%s: %v", f.path, f.lastErr)
}
