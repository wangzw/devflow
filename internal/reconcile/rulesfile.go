package reconcile

import (
	"bytes"
	"errors"
	"fmt"
	"os"

	"github.com/wangzw/devflow/internal/reconcile/rules"
)

// rulesFile caches the parsed rules file. It is not safe for concurrent use:
// refresh and current must run under the lock that serializes scheduled and
// immediate checks, and the returned *rules.Rules must not be modified.
type rulesFile struct {
	path    string
	parse   func([]byte) (*rules.Rules, error)
	onValid func(*rules.Rules)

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

// refresh reads the file, reparsing only when its content changed, and returns
// the rules last parsed successfully. problem is non-empty only after two
// consecutive invalid reads or parses.
func (f *rulesFile) refresh() (*rules.Rules, string) {
	content, err := os.ReadFile(f.path)
	if err != nil {
		f.loaded = false
		f.invalid++
		f.lastErr = err
		return f.current()
	}
	if f.loaded && bytes.Equal(content, f.content) {
		if f.lastValid {
			f.invalid = 0
			f.lastErr = nil
			f.publish(f.rules)
			return f.rules, ""
		}
		f.invalid++
		return f.current()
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
		return f.current()
	}
	f.lastValid = true
	f.rules = parsed
	f.invalid = 0
	f.lastErr = nil
	f.publish(parsed)
	return parsed, ""
}

func (f *rulesFile) publish(r *rules.Rules) {
	if f.onValid != nil {
		f.onValid(r)
	}
}

// current returns the result of the latest refresh without reading the file or
// advancing the invalid count. It returns nil rules before the first refresh.
func (f *rulesFile) current() (*rules.Rules, string) {
	if f.invalid < 2 {
		return f.rules, ""
	}
	return f.rules, f.problem()
}

func (f *rulesFile) problem() string {
	var pathErr *os.PathError
	if errors.As(f.lastErr, &pathErr) {
		return f.lastErr.Error()
	}
	return fmt.Sprintf("%s: %v", f.path, f.lastErr)
}
