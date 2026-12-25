package session

import (
	"bytes"
	"net/http"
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
		{"session.handover", "openapi/session_handover.json", sessionHandoverOperation, sessionHandoverDocument},
		{"session.retire", "openapi/session_retire.json", sessionRetireOperation, sessionRetireDocument},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			goneCount := 0
			for _, response := range tc.operation.Descriptor().Responses {
				if response.Status != http.StatusGone {
					continue
				}
				goneCount++
				if response.Description != "The identifier was taken over by another session, or the cursor has expired" {
					t.Errorf("operation %s 410 description = %q, want the generic 410 description", tc.name, response.Description)
				}
				if response.ProblemType != "" {
					t.Errorf("operation %s 410 ProblemType = %q, want empty", tc.name, response.ProblemType)
				}
			}
			if goneCount != 1 {
				t.Errorf("operation %s declares %d 410 responses, want 1", tc.name, goneCount)
			}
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
