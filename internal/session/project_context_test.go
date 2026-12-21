package session

import (
	"context"
	"sync"
	"testing"
)

// TestProjectFromContext checks the project noted by the session call context.
func TestProjectFromContext(t *testing.T) {
	t.Run("nil context", func(t *testing.T) {
		if project, ok := ProjectFromContext(nil); ok || project != "" { //nolint:staticcheck // nil context must be safe
			t.Fatalf("ProjectFromContext(nil) = (%q, %v), want (\"\", false)", project, ok)
		}
	})

	t.Run("no call context", func(t *testing.T) {
		if project, ok := ProjectFromContext(context.Background()); ok || project != "" {
			t.Fatalf("ProjectFromContext(background) = (%q, %v), want (\"\", false)", project, ok)
		}
	})

	t.Run("call without project", func(t *testing.T) {
		ctx, _ := withCall(context.Background(), "key")
		if project, ok := ProjectFromContext(ctx); ok || project != "" {
			t.Fatalf("ProjectFromContext(empty call) = (%q, %v), want (\"\", false)", project, ok)
		}
	})

	t.Run("session default project", func(t *testing.T) {
		ctx, c := withCall(context.Background(), "key")
		c.noteSession("alpha", "acme/default")
		if project, ok := ProjectFromContext(ctx); !ok || project != "acme/default" {
			t.Fatalf("ProjectFromContext(session default) = (%q, %v), want (\"acme/default\", true)", project, ok)
		}
	})

	t.Run("explicit project overrides default", func(t *testing.T) {
		ctx, c := withCall(context.Background(), "key")
		c.noteSession("alpha", "acme/default")
		c.noteProject("acme/explicit")
		c.noteProject("acme/second")
		if project, ok := ProjectFromContext(ctx); !ok || project != "acme/explicit" {
			t.Fatalf("ProjectFromContext(explicit) = (%q, %v), want (\"acme/explicit\", true)", project, ok)
		}
	})

	t.Run("noted empty project stays unavailable", func(t *testing.T) {
		ctx, c := withCall(context.Background(), "key")
		c.noteSession("alpha", "acme/default")
		c.noteProject("")
		if project, ok := ProjectFromContext(ctx); ok || project != "" {
			t.Fatalf("ProjectFromContext(noted empty) = (%q, %v), want (\"\", false)", project, ok)
		}
	})

	t.Run("concurrent reads while noting", func(t *testing.T) {
		ctx, c := withCall(context.Background(), "key")
		c.noteSession("alpha", "acme/default")
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 200; j++ {
					if _, ok := ProjectFromContext(ctx); !ok {
						t.Error("ProjectFromContext returned false for noted session project")
						return
					}
				}
			}()
		}
		for i := 0; i < 200; i++ {
			c.noteProject("acme/explicit")
		}
		wg.Wait()
		if project, ok := ProjectFromContext(ctx); !ok || project != "acme/explicit" {
			t.Fatalf("ProjectFromContext after concurrent noting = (%q, %v), want (\"acme/explicit\", true)", project, ok)
		}
	})

	t.Run("isolated call contexts", func(t *testing.T) {
		ctxA, callA := withCall(context.Background(), "key-a")
		ctxB, callB := withCall(context.Background(), "key-b")
		callA.noteProject("acme/a")
		callB.noteProject("acme/b")
		if project, ok := ProjectFromContext(ctxA); !ok || project != "acme/a" {
			t.Fatalf("ProjectFromContext(ctxA) = (%q, %v), want (\"acme/a\", true)", project, ok)
		}
		if project, ok := ProjectFromContext(ctxB); !ok || project != "acme/b" {
			t.Fatalf("ProjectFromContext(ctxB) = (%q, %v), want (\"acme/b\", true)", project, ok)
		}
	})
}
