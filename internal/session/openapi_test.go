package session

import (
	"bytes"
	"os"
	"testing"

	speedhttp "github.com/vislake/speed/pkg/http"
	"github.com/vislake/speed/pkg/http/openapigen"
)

// TestOpenAPIFragmentsMatchDeclarations checks that both embedded fragments match
// the generator output, rewriting them when UPDATE=1.
func TestOpenAPIFragmentsMatchDeclarations(t *testing.T) {
	if os.Getenv("UPDATE") != "1" {
		t.Parallel()
	}
	cases := []struct {
		name      string
		file      string
		operation speedhttp.Declared
		embedded  []byte
	}{
		{"session.register", "openapi/session_register.json", sessionRegisterOperation, sessionRegisterDocument},
		{"session.rename", "openapi/session_rename.json", sessionRenameOperation, sessionRenameDocument},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			generated, err := openapigen.Generate("devflow", "v1", speedhttp.Operations{tc.operation})
			if err != nil {
				t.Fatalf("generate fragment: %v", err)
			}
			if os.Getenv("UPDATE") == "1" {
				if writeErr := os.WriteFile(tc.file, generated, 0o644); writeErr != nil {
					t.Fatalf("rewrite %s: %v", tc.file, writeErr)
				}
				return
			}
			onDisk, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatalf("read %s: %v", tc.file, err)
			}
			if !bytes.Equal(onDisk, generated) {
				t.Fatalf("%s does not match the declarations; run UPDATE=1 go test ./internal/session -run TestOpenAPI", tc.file)
			}
			if !bytes.Equal(tc.embedded, generated) {
				t.Fatalf("the embedded fragment of %s does not match the declarations", tc.name)
			}
		})
	}
}
