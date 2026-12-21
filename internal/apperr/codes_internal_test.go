package apperr

import "testing"

// TestCodeTableLength checks that the production code table has exactly the 29 documented codes.
func TestCodeTableLength(t *testing.T) {
	t.Parallel()

	if len(codeTable) != 29 {
		t.Fatalf("codeTable has %d entries, want 29", len(codeTable))
	}
}
