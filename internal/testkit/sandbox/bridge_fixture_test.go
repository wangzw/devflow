package sandbox

import (
	"maps"
	"testing"
)

// TestFixtureBridgeRefUpdates checks bridge compare, update and delete operations against a deterministic fixture.
func TestFixtureBridgeRefUpdates(t *testing.T) {
	r := LoadRepoFixture(t, "divergent")
	meta := fixtureReadMetadata(t, "divergent")
	mainHead := meta.ExpectedHeads["main"]
	featureHead := meta.ExpectedHeads["feature"]
	clone := r.Path()

	for _, tc := range []struct {
		base, head, want string
	}{
		{"main", "main", "identical"},
		{"main", "feature", "diverged"},
		{"feature", "main", "diverged"},
	} {
		relation, found, err := r.CompareRemoteCommits(tc.base, tc.head)
		if err != nil || !found || relation != tc.want {
			t.Errorf("CompareRemoteCommits(%q, %q) = %q, %v, %v, want %q, true, nil", tc.base, tc.head, relation, found, err, tc.want)
		}
	}
	notFF := requireRefUpdateError(t, r.UpdateRemoteRef("main", featureHead))
	if !notFF.IsNotFastForward() || notFF.IsRefNotFound() {
		t.Errorf("UpdateRemoteRef(main, feature) flags = (notFF=%v, notFound=%v), want notFF true", notFF.IsNotFastForward(), notFF.IsRefNotFound())
	}
	if got, ok := r.RemoteHead("main"); !ok || got != mainHead {
		t.Errorf("RemoteHead(main) after rejected update = %q, %v, want %s, true", got, ok, mainHead)
	}

	if _, err := r.Git(clone, "checkout", "-q", "-b", "segment"); err != nil {
		t.Fatalf("checkout segment: %v", err)
	}
	segment := r.Commit(clone, map[string]string{"segment.txt": "segment\n"})
	r.Push(clone, "segment")
	before := remoteSnapshot(t, r.env, clone)

	if err := r.UpdateRemoteRef("refs/heads/main", segment); err != nil {
		t.Fatalf("UpdateRemoteRef(main, segment): %v", err)
	}
	if got, ok := r.RemoteHead("main"); !ok || got != segment {
		t.Errorf("RemoteHead(main) after update = %q, %v, want %s, true", got, ok, segment)
	}
	for _, tc := range []struct {
		base, head, want string
	}{
		{"main", "segment", "identical"},
		{mainHead, "main", "ahead"},
		{"main", "feature", "diverged"},
	} {
		relation, found, err := r.CompareRemoteCommits(tc.base, tc.head)
		if err != nil || !found || relation != tc.want {
			t.Errorf("CompareRemoteCommits(%q, %q) = %q, %v, %v, want %q, true, nil", tc.base, tc.head, relation, found, err, tc.want)
		}
	}
	remoteAssertUnchanged(t, before, remoteSnapshot(t, r.env, clone))

	if err := r.DeleteRemoteRef("feature"); err != nil {
		t.Fatalf("DeleteRemoteRef(feature): %v", err)
	}
	if got, ok := r.RemoteHead("feature"); ok || got != "" {
		t.Errorf("RemoteHead(feature) after delete = %q, %v, want empty, false", got, ok)
	}
	missing := requireRefUpdateError(t, r.DeleteRemoteRef("feature"))
	if !missing.IsRefNotFound() || missing.IsNotFastForward() {
		t.Errorf("DeleteRemoteRef(feature) second call flags = (notFF=%v, notFound=%v), want notFound true", missing.IsNotFastForward(), missing.IsRefNotFound())
	}
	wantHeads := map[string]string{"main": segment, "segment": segment}
	if heads := r.RemoteHeads(); !maps.Equal(heads, wantHeads) {
		t.Errorf("RemoteHeads = %v, want %v", heads, wantHeads)
	}
	refUpdateAssertBare(t, r, wantHeads)
	remoteAssertUnchanged(t, before, remoteSnapshot(t, r.env, clone))
}
