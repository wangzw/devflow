package dashboard

import (
	"io/fs"
	"strings"
	"testing"
)

const htmlHelperFile = "shared/ui.js"

var htmlSinks = []string{
	"innerHTML",
	"outerHTML",
	"insertAdjacentHTML",
	"DOMParser",
	"createContextualFragment",
	"document.write",
	"setHTMLUnsafe",
	"parseHTMLUnsafe",
}

// TestWebHTMLSinks checks that the page scripts turn HTML into nodes in one
// place only: the single innerHTML of the markup helper in shared/ui.js.
func TestWebHTMLSinks(t *testing.T) {
	t.Parallel()
	files := WebFS()
	helperUses := 0
	err := fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(name, ".js") {
			return err
		}
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		for index, line := range strings.Split(string(data), "\n") {
			for _, sink := range htmlSinks {
				count := strings.Count(line, sink)
				if count == 0 {
					continue
				}
				if name == htmlHelperFile && sink == "innerHTML" {
					helperUses += count
					continue
				}
				t.Errorf("%s:%d uses %s; insert HTML only through the markup helper in %s", name, index+1, sink, htmlHelperFile)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the web files: %v", err)
	}
	if helperUses != 1 {
		t.Errorf("%s uses innerHTML %d times, want exactly 1", htmlHelperFile, helperUses)
	}
}
