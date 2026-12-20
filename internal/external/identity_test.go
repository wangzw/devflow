package external

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external/git"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

func changeIdentityRequireValid(t *testing.T, got ChangeIdentity) {
	t.Helper()
	if got.Version != ChangeIdentityVersion {
		t.Errorf("Version = %d, want %d", got.Version, ChangeIdentityVersion)
	}
	if got.Rules != ChangeIdentityRules {
		t.Errorf("Rules = %q, want %q", got.Rules, ChangeIdentityRules)
	}
	if got.ObjectFormat != "sha1" && got.ObjectFormat != "sha256" {
		t.Errorf("ObjectFormat = %q, want sha1 or sha256", got.ObjectFormat)
	}
	if len(got.Digest) != 64 {
		t.Errorf("Digest length = %d, want 64 (%q)", len(got.Digest), got.Digest)
	}
	for i := 0; i < len(got.Digest); i++ {
		c := got.Digest[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			t.Errorf("Digest = %q, want lowercase hex", got.Digest)
			break
		}
	}
	if got.Files < 0 {
		t.Errorf("Files = %d, want non-negative", got.Files)
	}
	oidLen := 40
	if got.ObjectFormat == "sha256" {
		oidLen = 64
	}
	for name, id := range map[string]string{"Base": got.Base, "Tip": got.Tip} {
		if len(id) != oidLen {
			t.Errorf("%s length = %d, want %d (%q)", name, len(id), oidLen, id)
		}
		for i := 0; i < len(id); i++ {
			c := id[i]
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				t.Errorf("%s = %q, want lowercase hex", name, id)
				break
			}
		}
	}
}

func changeIdentityTreeDeltaCall(t *testing.T, lines []string) (string, string) {
	t.Helper()
	for _, line := range lines {
		parts := strings.SplitN(line, "|", 4)
		if len(parts) != 4 {
			continue
		}
		if strings.Contains(parts[1], "diff-tree") {
			return parts[1], parts[3]
		}
	}
	t.Fatalf("no diff-tree git call found in log:\n%s", strings.Join(lines, "\n"))
	return "", ""
}

func changeIdentityCloneRecords(in []git.TreeDeltaRecord) []git.TreeDeltaRecord {
	out := make([]git.TreeDeltaRecord, len(in))
	for i, record := range in {
		record.Path = append([]byte(nil), record.Path...)
		out[i] = record
	}
	return out
}

func changeIdentityFixedRecords() []git.TreeDeltaRecord {
	return []git.TreeDeltaRecord{
		{
			Status:  'M',
			OldMode: "100644",
			NewMode: "100755",
			OldOID:  strings.Repeat("1", 40),
			NewOID:  strings.Repeat("2", 40),
			Path:    []byte("z file.txt"),
		},
		{
			Status:  'A',
			OldMode: "000000",
			NewMode: "100644",
			OldOID:  strings.Repeat("0", 40),
			NewOID:  strings.Repeat("a", 40),
			Path:    []byte{'a', '/', 0xff, '.', 't', 'x', 't'},
		},
	}
}

func TestChangeIdentityNetChangeAcrossBases(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/identity-net"
	repo, project := changeSizeRegister(t, f, projectName)
	clone := repo.Path()
	ctx := t.Context()

	base1 := repo.Commit(clone, map[string]string{
		"modify.go":  "package p\n",
		"delete.txt": "gone\n",
		"keep.txt":   "keep\n",
	})
	if _, err := repo.Git(clone, "branch", "feature/identity-one", base1); err != nil {
		t.Fatalf("create first feature branch: %v", err)
	}
	worktree1 := repo.Worktree(clone, "feature/identity-one")
	repo.Commit(worktree1, map[string]string{
		"modify.go": "package p\n\nvar X = 1\n",
		"added.txt": "added\n",
	})
	if _, err := repo.Git(worktree1, "rm", "-q", "--", "delete.txt"); err != nil {
		t.Fatalf("delete file in first branch: %v", err)
	}
	repo.Commit(worktree1, map[string]string{
		"modify.go": "package p\n\nvar X = 2\n",
		"temp.txt":  "temp\n",
	})
	tip1 := repo.Commit(worktree1, map[string]string{
		"dir with space/é.txt": "unicode\n",
	})

	base2 := repo.Commit(clone, map[string]string{"baseline2.txt": "b2\n"})
	if _, err := repo.Git(clone, "branch", "feature/identity-two", base2); err != nil {
		t.Fatalf("create second feature branch: %v", err)
	}
	worktree2 := repo.Worktree(clone, "feature/identity-two")
	if _, err := repo.Git(worktree2, "rm", "-q", "--", "delete.txt"); err != nil {
		t.Fatalf("delete file in second branch: %v", err)
	}
	tip2 := repo.Commit(worktree2, map[string]string{
		"modify.go":            "package p\n\nvar X = 2\n",
		"added.txt":            "added\n",
		"temp.txt":             "temp\n",
		"dir with space/é.txt": "unicode\n",
	})

	first, err := f.M.ChangeIdentity(ctx, project.ID, base1, tip1)
	if err != nil {
		t.Fatalf("ChangeIdentity first: %v", err)
	}
	changeIdentityRequireValid(t, first)
	if first.Base != base1 || first.Tip != tip1 {
		t.Errorf("first Base/Tip = %s/%s, want %s/%s", first.Base, first.Tip, base1, tip1)
	}
	if first.ObjectFormat != "sha1" || first.Files != 5 {
		t.Errorf("first ObjectFormat/Files = %s/%d, want sha1/5", first.ObjectFormat, first.Files)
	}

	second, err := f.M.ChangeIdentity(ctx, project.ID, strings.ToUpper(base2[:12]), strings.ToUpper(tip2[:10]))
	if err != nil {
		t.Fatalf("ChangeIdentity second: %v", err)
	}
	changeIdentityRequireValid(t, second)
	if second.Base != base2 || second.Tip != tip2 {
		t.Errorf("second Base/Tip = %s/%s, want %s/%s", second.Base, second.Tip, base2, tip2)
	}
	if first.Base == second.Base || first.Tip == second.Tip {
		t.Errorf("test bases/tips must differ: first %s/%s, second %s/%s", first.Base, first.Tip, second.Base, second.Tip)
	}
	if first.Digest != second.Digest || first.Files != second.Files || first.Version != second.Version ||
		first.Rules != second.Rules || first.ObjectFormat != second.ObjectFormat {
		t.Errorf("identities differ for same net change: first %+v, second %+v", first, second)
	}
}

func TestChangeIdentityCanonicalDigestVectorsAndFields(t *testing.T) {
	const (
		sha1Fixed   = "f6e5ad3331d27bf2cf466fb4bd65dc28ea80de5ec8bc8fecdd958736a4296192"
		emptySHA1   = "e6ded0bf108afe444832305e8e03801103a027cafe5d9b60a796fee28b2a53aa"
		emptySHA256 = "ff055d9f74b72df213a77233975fdee63730cb0e7a565c77c3f0e70e08bbd61e"
		sha256Fixed = "dc51c533b2e780ca1b112c6a0a3d1571ce32de18b4aa5e3fdd9cd73e87fda796"
	)
	records := changeIdentityFixedRecords()
	originalOrder := changeIdentityFixedRecords()

	if got := canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", records); got != sha1Fixed {
		t.Errorf("sha1 fixed vector = %q, want %q", got, sha1Fixed)
	}
	if !reflect.DeepEqual(records, originalOrder) {
		t.Errorf("digest mutated input records: got %+v, want %+v", records, originalOrder)
	}

	reversed := []git.TreeDeltaRecord{records[1], records[0]}
	if got := canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", reversed); got != sha1Fixed {
		t.Errorf("reversed records digest = %q, want %q", got, sha1Fixed)
	}

	if got := canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", nil); got != emptySHA1 {
		t.Errorf("empty sha1 digest = %q, want %q", got, emptySHA1)
	}
	if got := canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha256", []git.TreeDeltaRecord{}); got != emptySHA256 {
		t.Errorf("empty sha256 digest = %q, want %q", got, emptySHA256)
	}
	if emptySHA1 == emptySHA256 {
		t.Fatal("empty sha1 and sha256 digests must differ")
	}
	sha256Records := []git.TreeDeltaRecord{{
		Status:  'D',
		OldMode: "120000",
		NewMode: "000000",
		OldOID:  strings.Repeat("b", 64),
		NewOID:  strings.Repeat("0", 64),
		Path:    []byte{0xc3, 0xa9, '.', 't', 'x', 't'},
	}}
	if got := canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha256", sha256Records); got != sha256Fixed {
		t.Errorf("sha256 fixed vector = %q, want %q", got, sha256Fixed)
	}

	baseDigest := canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", records)
	cases := []struct {
		name   string
		digest func() string
	}{
		{"version", func() string {
			return canonicalChangeIdentityDigest(2, ChangeIdentityRules, "sha1", records)
		}},
		{"rules", func() string {
			return canonicalChangeIdentityDigest(1, "strict-tree-delta-v2", "sha1", records)
		}},
		{"object-format", func() string {
			return canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha256", records)
		}},
		{"count", func() string {
			mutated := changeIdentityCloneRecords(records)
			mutated = append(mutated, git.TreeDeltaRecord{
				Status: 'A', OldMode: "000000", NewMode: "100644",
				OldOID: strings.Repeat("0", 40), NewOID: strings.Repeat("c", 40), Path: []byte("extra"),
			})
			return canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", mutated)
		}},
		{"status", func() string {
			mutated := changeIdentityCloneRecords(records)
			mutated[0].Status = 'T'
			return canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", mutated)
		}},
		{"old-mode", func() string {
			mutated := changeIdentityCloneRecords(records)
			mutated[0].OldMode = "100755"
			return canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", mutated)
		}},
		{"new-mode", func() string {
			mutated := changeIdentityCloneRecords(records)
			mutated[0].NewMode = "100644"
			return canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", mutated)
		}},
		{"old-oid", func() string {
			mutated := changeIdentityCloneRecords(records)
			mutated[0].OldOID = strings.Repeat("3", 40)
			return canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", mutated)
		}},
		{"new-oid", func() string {
			mutated := changeIdentityCloneRecords(records)
			mutated[0].NewOID = strings.Repeat("4", 40)
			return canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", mutated)
		}},
		{"path-bytes", func() string {
			mutated := changeIdentityCloneRecords(records)
			mutated[0].Path = []byte("z file.txT")
			return canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", mutated)
		}},
		{"path-length", func() string {
			mutated := changeIdentityCloneRecords(records)
			mutated[0].Path = []byte("z file.txt!")
			return canonicalChangeIdentityDigest(1, ChangeIdentityRules, "sha1", mutated)
		}},
	}
	seen := map[string]string{baseDigest: "base"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.digest()
			if len(got) != 64 {
				t.Errorf("digest length = %d, want 64", len(got))
			}
			if got == baseDigest {
				t.Errorf("changing %s did not change digest %q", tc.name, got)
			}
			if prev, ok := seen[got]; ok {
				t.Errorf("changing %s produced digest also produced by %s: %q", tc.name, prev, got)
			}
			seen[got] = tc.name
		})
	}
}

func TestChangeIdentitySHA256ObjectFormat(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/identity-sha256"
	f.Repo(projectName)
	dir := filepath.Join(t.TempDir(), "sha256-repo")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("create SHA-256 directory: %v", err)
	}
	originRunGit(t, dir, "init", "-q", "-b", "main", "--object-format=sha256")
	originRunGit(t, dir, "remote", "add", "origin", "https://github.com/"+projectName+".git")
	changeSizeWriteFiles(t, dir, map[string]string{
		"keep.txt":   "keep\n",
		"delete.txt": "gone\n",
	})
	originRunGit(t, dir, "add", "-A")
	originRunGit(t, dir, "commit", "-q", "-m", "base")
	base := originRunGit(t, dir, "rev-parse", "HEAD")
	if len(base) != 64 {
		t.Fatalf("SHA-256 base length = %d, want 64", len(base))
	}
	changeSizeWriteFiles(t, dir, map[string]string{
		"keep.txt": "changed\n",
		"added.go": "package p\n",
	})
	originRunGit(t, dir, "rm", "-q", "--", "delete.txt")
	originRunGit(t, dir, "add", "-A")
	originRunGit(t, dir, "commit", "-q", "-m", "tip")
	tip := originRunGit(t, dir, "rev-parse", "HEAD")
	if len(tip) != 64 {
		t.Fatalf("SHA-256 tip length = %d, want 64", len(tip))
	}
	project, err := f.M.Register(t.Context(), dir, "")
	if err != nil {
		t.Fatalf("Register SHA-256 clone: %v", err)
	}
	got, err := f.M.ChangeIdentity(t.Context(), project.ID, base[:12], tip[:12])
	if err != nil {
		t.Fatalf("ChangeIdentity SHA-256: %v", err)
	}
	changeIdentityRequireValid(t, got)
	if got.Base != base || got.Tip != tip {
		t.Errorf("Base/Tip = %s/%s, want %s/%s", got.Base, got.Tip, base, tip)
	}
	if got.ObjectFormat != "sha256" || got.Files != 3 {
		t.Errorf("ObjectFormat/Files = %s/%d, want sha256/3", got.ObjectFormat, got.Files)
	}
}

func TestChangeIdentityErrorsAndBoundaries(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/identity-errors"
	repo, project := changeSizeRegister(t, f, projectName)
	clone := repo.Path()
	ctx := t.Context()

	base := repo.Commit(clone, map[string]string{"base.txt": "base\n"})
	tip := repo.Commit(clone, map[string]string{"tip.txt": "tip\n"})
	if _, err := repo.Git(clone, "branch", "side/identity", base); err != nil {
		t.Fatalf("create side branch: %v", err)
	}
	sideWorktree := repo.Worktree(clone, "side/identity")
	side := repo.Commit(sideWorktree, map[string]string{"side.txt": "side\n"})

	t.Run("unknown project", func(t *testing.T) {
		_, err := f.M.ChangeIdentity(ctx, ProjectID(999999), base, tip)
		originRequireCode(t, err, apperr.UnknownProject)
	})

	t.Run("malformed commit IDs", func(t *testing.T) {
		cases := []struct {
			name, base, tip, param string
		}{
			{"empty base", "", tip, "base"},
			{"short base", "abc123", tip, "base"},
			{"non-hex base", strings.Repeat("g", 7), tip, "base"},
			{"overlong base", strings.Repeat("a", 65), tip, "base"},
			{"empty tip", base, "", "tip"},
			{"short tip", base, "abc123", "tip"},
			{"non-hex tip", base, strings.Repeat("z", 7), "tip"},
			{"overlong tip", base, strings.Repeat("f", 65), "tip"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := f.M.ChangeIdentity(ctx, project.ID, tc.base, tc.tip)
				appErr := originRequireCode(t, err, apperr.InvalidArgument)
				if !strings.Contains(appErr.Detail, tc.param) {
					t.Errorf("detail = %q, want parameter %q", appErr.Detail, tc.param)
				}
			})
		}
	})

	t.Run("base equals tip", func(t *testing.T) {
		_, err := f.M.ChangeIdentity(ctx, project.ID, tip, tip)
		originRequireCode(t, err, apperr.InvalidArgument)
		_, err = f.M.ChangeIdentity(ctx, project.ID, tip, strings.ToUpper(tip[:9]))
		originRequireCode(t, err, apperr.InvalidArgument)
	})

	t.Run("base not ancestor", func(t *testing.T) {
		appErr := originRequireCode(t, func() error {
			_, err := f.M.ChangeIdentity(ctx, project.ID, side, tip)
			return err
		}(), apperr.InvalidArgument)
		if !strings.Contains(appErr.Detail, "ancestor") {
			t.Errorf("detail = %q, want ancestor", appErr.Detail)
		}
	})

	t.Run("missing commits", func(t *testing.T) {
		missing := strings.Repeat("deadbeef", 5)
		appErr := originRequireCode(t, func() error {
			_, err := f.M.ChangeIdentity(ctx, project.ID, base, missing)
			return err
		}(), apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "tip") {
			t.Errorf("missing tip detail = %q, want tip", appErr.Detail)
		}
		appErr = originRequireCode(t, func() error {
			_, err := f.M.ChangeIdentity(ctx, project.ID, missing, tip)
			return err
		}(), apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "base") {
			t.Errorf("missing base detail = %q, want base", appErr.Detail)
		}
	})

	t.Run("unreadable clone", func(t *testing.T) {
		const unreadableProject = "example/identity-unreadable"
		repo2, project2 := changeSizeRegister(t, f, unreadableProject)
		base2 := repo2.RemoteHeads()["main"]
		tip2 := repo2.Commit(repo2.Path(), map[string]string{"tip.go": "t\n"})
		missingClone := filepath.Join(t.TempDir(), "missing-clone")
		if err := f.M.AddClone(f.DB, project2.ID, missingClone); err != nil {
			t.Fatalf("AddClone unreadable: %v", err)
		}
		_, err := f.M.ChangeIdentity(ctx, project2.ID, base2, tip2)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, missingClone) || !strings.Contains(appErr.Detail, "not a git repository") {
			t.Errorf("detail = %q, want missing clone %s and reason", appErr.Detail, missingClone)
		}
	})

	t.Run("no clones", func(t *testing.T) {
		const noCloneProject = "example/identity-no-clones"
		repo3, project3 := changeSizeRegister(t, f, noCloneProject)
		base3 := repo3.RemoteHeads()["main"]
		tip3 := repo3.Commit(repo3.Path(), map[string]string{"tip.go": "t\n"})
		if err := f.DB.Exec(`UPDATE projects SET clone = '' WHERE id = ?`, project3.ID).Error; err != nil {
			t.Fatalf("clear project clone: %v", err)
		}
		if err := f.DB.Exec(`DELETE FROM clones WHERE project_id = ?`, project3.ID).Error; err != nil {
			t.Fatalf("delete clones: %v", err)
		}
		_, err := f.M.ChangeIdentity(ctx, project3.ID, base3, tip3)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if appErr.Detail != emptyRegisteredCloneDetail {
			t.Errorf("detail = %q, want %q", appErr.Detail, emptyRegisteredCloneDetail)
		}
	})

	t.Run("registered shallow clone", func(t *testing.T) {
		const shallowProject = "example/identity-shallow-only"
		repo4 := f.Repo(shallowProject)
		clone4 := repo4.Path()
		older := repo4.RemoteHeads()["main"]
		newer := repo4.Commit(clone4, map[string]string{"newer.txt": "n\n"})
		repo4.Push(clone4, "main")
		shallow := registerShallowClone(t, f, shallowProject)
		project4 := changeSizeRegisterShallowPath(t, f, shallow)
		_, err := f.M.ChangeIdentity(ctx, project4.ID, older, newer)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "shallow clone") || !strings.Contains(appErr.Detail, shallow) {
			t.Errorf("detail = %q, want shallow clone %s", appErr.Detail, shallow)
		}
	})

	t.Run("commits only in shallow clone", func(t *testing.T) {
		const shallowProject = "example/identity-shallow-commit"
		repo5, project5 := changeSizeRegister(t, f, shallowProject)
		clone5 := repo5.Path()
		base5 := repo5.RemoteHeads()["main"]
		holder := repo5.Clone("identity-shallow-holder")
		s1 := repo5.Commit(holder, map[string]string{"s1.txt": "s\n"})
		repo5.Push(holder, "main")
		shallow := registerShallowClone(t, f, shallowProject)
		if err := f.M.AddClone(f.DB, project5.ID, shallow); err != nil {
			t.Fatalf("AddClone shallow: %v", err)
		}
		_, err := f.M.ChangeIdentity(ctx, project5.ID, base5, s1)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "tip") || !strings.Contains(appErr.Detail, shallow) {
			t.Errorf("tip shallow detail = %q, want tip and %s", appErr.Detail, shallow)
		}
		treeOut, treeErr := repo5.Git(clone5, "rev-parse", base5+"^{tree}")
		if treeErr != nil {
			t.Fatalf("read base tree: %v", treeErr)
		}
		tipWithShallowBase := changeSizeWriteCommitObject(t, repo5, clone5, strings.TrimSpace(treeOut), s1, "tip with shallow base")
		_, err = f.M.ChangeIdentity(ctx, project5.ID, s1, tipWithShallowBase)
		appErr = originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "base") || !strings.Contains(appErr.Detail, shallow) {
			t.Errorf("base shallow detail = %q, want base and %s", appErr.Detail, shallow)
		}
	})

	t.Run("git version failure", func(t *testing.T) {
		const versionProject = "example/identity-git-version"
		repo6, project6 := changeSizeRegister(t, f, versionProject)
		clone6 := repo6.Path()
		base6 := repo6.RemoteHeads()["main"]
		tip6 := repo6.Commit(clone6, map[string]string{"version.go": "v\n"})
		logPath := filepath.Join(t.TempDir(), "git.log")
		changeSizeInstallGit(t, f, changeSizeVersionGitBody(changeSizeRealGit(t), logPath, "2.40.5"))
		_, err := f.M.ChangeIdentity(ctx, project6.ID, base6, tip6)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "2.41") || !strings.Contains(appErr.Detail, "2.40.5") {
			t.Errorf("detail = %q, want required 2.41 and found 2.40.5", appErr.Detail)
		}
	})

	t.Run("git command failure", func(t *testing.T) {
		const failureProject = "example/identity-git-failure"
		repo7, project7 := changeSizeRegister(t, f, failureProject)
		clone7 := repo7.Path()
		base7 := repo7.RemoteHeads()["main"]
		tip7 := repo7.Commit(clone7, map[string]string{"failure.go": "f\n"})
		script := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "diff-tree" ]; then
    printf 'fatal: simulated tree delta failure\n' >&2
    exit 128
  fi
done
exec %s "$@"
`, originShellQuote(changeSizeRealGit(t)))
		changeSizeInstallGit(t, f, script)
		_, err := f.M.ChangeIdentity(ctx, project7.ID, base7, tip7)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "simulated tree delta failure") {
			t.Errorf("detail = %q, want git failure text", appErr.Detail)
		}
	})

	t.Run("unparseable tree delta", func(t *testing.T) {
		const parseProject = "example/identity-git-parse"
		repo8, project8 := changeSizeRegister(t, f, parseProject)
		clone8 := repo8.Path()
		base8 := repo8.RemoteHeads()["main"]
		tip8 := repo8.Commit(clone8, map[string]string{"parse.go": "p\n"})
		script := fmt.Sprintf("#!/bin/sh\nfor arg in \"$@\"; do\n  if [ \"$arg\" = \"diff-tree\" ]; then\n    printf 'garbage\\000path\\000'\n    exit 0\n  fi\ndone\nexec %s \"$@\"\n", originShellQuote(changeSizeRealGit(t)))
		changeSizeInstallGit(t, f, script)
		_, err := f.M.ChangeIdentity(ctx, project8.ID, base8, tip8)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "cannot parse git diff-tree") {
			t.Errorf("detail = %q, want parse failure", appErr.Detail)
		}
	})

	t.Run("unsupported object format", func(t *testing.T) {
		const formatProject = "example/identity-git-format"
		repo9, project9 := changeSizeRegister(t, f, formatProject)
		clone9 := repo9.Path()
		base9 := repo9.RemoteHeads()["main"]
		tip9 := repo9.Commit(clone9, map[string]string{"format.go": "f\n"})
		script := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "--show-object-format" ]; then
    printf 'md5\n'
    exit 0
  fi
done
exec %s "$@"
`, originShellQuote(changeSizeRealGit(t)))
		changeSizeInstallGit(t, f, script)
		_, err := f.M.ChangeIdentity(ctx, project9.ID, base9, tip9)
		appErr := originRequireCode(t, err, apperr.ExternalUnavailable)
		if !strings.Contains(appErr.Detail, "unsupported git object format") || !strings.Contains(appErr.Detail, "md5") {
			t.Errorf("detail = %q, want unsupported object format md5", appErr.Detail)
		}
	})
}

func TestChangeIdentityTimeoutAndCancel(t *testing.T) {
	f := newFixture(t)
	const projectName = "example/identity-timeout"
	repo, project := changeSizeRegister(t, f, projectName)
	clone := repo.Path()
	base := repo.RemoteHeads()["main"]
	tip := repo.Commit(clone, map[string]string{"timeout.txt": "t\n"})

	t.Run("timeout", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := changeSizeHangGitBody(changeSizeRealGit(t), marker, pidfile, "diff-tree")
		changeSizeRunHangingCall(t, f, body, marker, pidfile, clone, func(ctx context.Context) error {
			_, err := f.M.ChangeIdentity(ctx, project.ID, base, tip)
			return err
		})
	})

	t.Run("caller cancel", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "started")
		pidfile := filepath.Join(t.TempDir(), "pid")
		body := changeSizeHangGitBody(changeSizeRealGit(t), marker, pidfile, "diff-tree")
		changeSizeInstallGit(t, f, body)
		drainClockWaiters(t, f)

		callCtx, cancel := context.WithCancelCause(context.Background())
		cause := errors.New("caller stopped change identity")
		result := make(chan error, 1)
		go func() {
			_, err := f.M.ChangeIdentity(callCtx, project.ID, base, tip)
			result <- err
		}()
		pid := changeSizeWaitStarted(t, marker, pidfile)
		cancel(cause)
		var err error
		select {
		case err = <-result:
		case <-time.After(5 * time.Second):
			t.Fatal("ChangeIdentity did not return after caller cancellation")
		}
		if !errors.Is(err, cause) {
			t.Fatalf("cancel error = %v, want cause %v", err, cause)
		}
		if err != cause { //nolint:errorlint // The contract requires context.Cause(ctx) returned unchanged.
			t.Errorf("cancel error = %v, want context cause returned unchanged", err)
		}
		if fetchAlive(pid) {
			t.Errorf("hanging git process %d is still running after cancellation", pid)
		}
		drainClockWaiters(t, f)

		preCanceled, cancelNow := context.WithCancelCause(context.Background())
		cancelNow(cause)
		_, err = f.M.ChangeIdentity(preCanceled, project.ID, base, tip)
		if err != cause { //nolint:errorlint // The contract requires context.Cause(ctx) returned unchanged.
			t.Errorf("pre-canceled error = %v, want cause %v unchanged", err, cause)
		}
	})
}

func TestChangeIdentityReadOnlyAndNoNetwork(t *testing.T) {
	fault := dbtest.NewWriteFault()
	f := newFixture(t, snapshotFaultModule(fault))
	const projectName = "example/identity-readonly"
	repo, project := changeSizeRegister(t, f, projectName)
	clone := repo.Path()
	ctx := t.Context()

	base := repo.Commit(clone, map[string]string{
		"modify.txt": "one\ntwo\n",
		"delete.txt": "gone\n",
	})
	if _, err := repo.Git(clone, "rm", "-q", "--", "delete.txt"); err != nil {
		t.Fatalf("remove delete.txt: %v", err)
	}
	tip := repo.Commit(clone, map[string]string{
		"modify.txt": "one\nTWO\nthree\n",
		"added.txt":  "new\n",
	})
	clean, err := f.M.ChangeIdentity(ctx, project.ID, base, tip)
	if err != nil {
		t.Fatalf("ChangeIdentity clean: %v", err)
	}

	publisher := repo.Clone("identity-readonly-publisher")
	repo.Commit(publisher, map[string]string{"remote.txt": "remote\n"})
	repo.Push(publisher, "main")
	repo.Break()
	t.Cleanup(repo.Break)
	originSetURL(t, repo, clone, "https://127.0.0.1:1/unreachable.git")

	hostileDir := t.TempDir()
	marker := filepath.Join(hostileDir, "ran")
	script := "#!/bin/sh\nprintf ran >> " + originShellQuote(marker) + "\nexit 0\n"
	extScript := changeSizeWriteScript(t, hostileDir, "ext.sh", script)
	if _, configErr := repo.Git(clone, "config", "diff.external", extScript); configErr != nil {
		t.Fatalf("set hostile diff.external: %v", configErr)
	}
	if _, configErr := repo.Git(clone, "config", "diff.renames", "true"); configErr != nil {
		t.Fatalf("set hostile diff.renames: %v", configErr)
	}
	t.Setenv("GIT_EXTERNAL_DIFF", extScript)

	refPath := filepath.Join(clone, ".git", "refs", "remotes", "origin", "main")
	reflogPath := filepath.Join(clone, ".git", "logs", "refs", "remotes", "origin", "main")
	fetchHeadPath := filepath.Join(clone, ".git", "FETCH_HEAD")
	refBefore := changeSizeReadFileState(t, refPath)
	reflogBefore := changeSizeReadFileState(t, reflogPath)
	fetchBefore := changeSizeReadFileState(t, fetchHeadPath)
	before := sandbox.Take(t, clone)

	logPath := filepath.Join(t.TempDir(), "git.log")
	changeSizeInstallGit(t, f, changeSizeLoggingGitBody(changeSizeRealGit(t), logPath))
	fault.Arm(1)
	got, err := f.M.ChangeIdentity(ctx, project.ID, base, tip)
	fired := fault.Fired()
	fault.Arm(0)
	if fired {
		t.Errorf("ChangeIdentity ran a database write statement (error: %v)", err)
	}
	if err != nil {
		t.Fatalf("ChangeIdentity read-only: %v", err)
	}
	if !reflect.DeepEqual(got, clean) {
		t.Errorf("identity under hostile config = %+v, want %+v", got, clean)
	}

	after := sandbox.Take(t, clone)
	sandbox.AssertReadOnly(t, before, after, project.Target)
	if got := changeSizeReadFileState(t, refPath); !reflect.DeepEqual(refBefore, got) {
		t.Errorf("origin/main ref changed: before %+v, after %+v", refBefore, got)
	}
	if got := changeSizeReadFileState(t, reflogPath); !reflect.DeepEqual(reflogBefore, got) {
		t.Errorf("origin/main reflog changed: before %+v, after %+v", reflogBefore, got)
	}
	if got := changeSizeReadFileState(t, fetchHeadPath); !reflect.DeepEqual(fetchBefore, got) {
		t.Errorf("FETCH_HEAD changed: before %+v, after %+v", fetchBefore, got)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("external diff script ran: stat error = %v", statErr)
	}
	diffCalls := 0
	for _, line := range changeSizeReadLog(t, logPath) {
		if strings.Contains(line, "diff-tree") {
			diffCalls++
		}
		for _, forbidden := range []string{"fetch", "ls-remote", "push", "remote"} {
			if strings.Contains(line, forbidden) {
				t.Errorf("read-only identity ran %s command: %s", forbidden, line)
			}
		}
	}
	if diffCalls != 1 {
		t.Errorf("diff-tree calls = %d, want 1", diffCalls)
	}
}

func TestChangeIdentityClonesAndAlternates(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()

	t.Run("tip only in added clone", func(t *testing.T) {
		const projectName = "example/identity-clones-tip"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		base := repo.Commit(clone, map[string]string{"base.txt": "b\n"})
		repo.Push(clone, "main")
		other := repo.Clone("clones/identity-tip-other")
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		tip := repo.Commit(other, map[string]string{
			"base.txt": "changed\n",
			"tip.txt":  "t\n",
		})
		logPath := filepath.Join(t.TempDir(), "git.log")
		changeSizeInstallGit(t, f, changeSizeLoggingGitBody(changeSizeRealGit(t), logPath))

		got, err := f.M.ChangeIdentity(ctx, project.ID, base, tip)
		if err != nil {
			t.Fatalf("ChangeIdentity tip in other clone: %v", err)
		}
		changeIdentityRequireValid(t, got)
		if got.Base != base || got.Tip != tip || got.Files != 2 {
			t.Errorf("ChangeIdentity = %+v, want base %s, tip %s, 2 files", got, base, tip)
		}
		args, alt := changeIdentityTreeDeltaCall(t, changeSizeReadLog(t, logPath))
		if !strings.Contains(args, "-C "+other) {
			t.Errorf("diff-tree args = %q, want execution in clone %s", args, other)
		}
		if !strings.Contains(alt, filepath.Join(clone, ".git", "objects")) {
			t.Errorf("alternates = %q, want registered clone objects %s", alt, filepath.Join(clone, ".git", "objects"))
		}
	})

	t.Run("base only in alternate clone", func(t *testing.T) {
		const projectName = "example/identity-clones-alt-base"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		head := repo.RemoteHeads()["main"]
		other := repo.Clone("clones/identity-alt-base")
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		base := repo.Commit(other, map[string]string{"base-only.txt": "base\n"})
		blobOut, blobErr := repo.Git(other, "rev-parse", base+":base-only.txt")
		if blobErr != nil {
			t.Fatalf("read base blob ID: %v", blobErr)
		}
		treeOut, err := repo.Git(clone, "rev-parse", head+"^{tree}")
		if err != nil {
			t.Fatalf("read tip tree: %v", err)
		}
		tip := changeSizeWriteCommitObject(t, repo, clone, strings.TrimSpace(treeOut), base, "tip with alternate base")
		logPath := filepath.Join(t.TempDir(), "git.log")
		changeSizeInstallGit(t, f, changeSizeLoggingGitBody(changeSizeRealGit(t), logPath))

		got, err := f.M.ChangeIdentity(ctx, project.ID, base, tip)
		if err != nil {
			t.Fatalf("ChangeIdentity base in alternate clone: %v", err)
		}
		changeIdentityRequireValid(t, got)
		wantDigest := canonicalChangeIdentityDigest(ChangeIdentityVersion, ChangeIdentityRules, "sha1", []git.TreeDeltaRecord{{
			Status:  'D',
			OldMode: "100644",
			NewMode: "000000",
			OldOID:  strings.TrimSpace(blobOut),
			NewOID:  strings.Repeat("0", 40),
			Path:    []byte("base-only.txt"),
		}})
		if got.Digest != wantDigest || got.Files != 1 {
			t.Errorf("ChangeIdentity digest/files = %s/%d, want %s/1", got.Digest, got.Files, wantDigest)
		}
		args, alt := changeIdentityTreeDeltaCall(t, changeSizeReadLog(t, logPath))
		if !strings.Contains(args, "-C "+clone) {
			t.Errorf("diff-tree args = %q, want execution in registered clone %s", args, clone)
		}
		if !strings.Contains(alt, filepath.Join(other, ".git", "objects")) {
			t.Errorf("alternates = %q, want other clone objects %s", alt, filepath.Join(other, ".git", "objects"))
		}

		extra := repo.Clone("clones/identity-alt-extra")
		if err = f.M.AddClone(f.DB, project.ID, extra); err != nil {
			t.Fatalf("AddClone extra: %v", err)
		}
		again, err := f.M.ChangeIdentity(ctx, project.ID, base, tip)
		if err != nil {
			t.Fatalf("ChangeIdentity with extra clone: %v", err)
		}
		if !reflect.DeepEqual(got, again) {
			t.Errorf("identity changed with extra clone: got %+v, want %+v", again, got)
		}
	})

	t.Run("registered clone preferred", func(t *testing.T) {
		const projectName = "example/identity-clones-prefer"
		repo, project := changeSizeRegister(t, f, projectName)
		clone := repo.Path()
		base := repo.Commit(clone, map[string]string{"base.txt": "base\n"})
		repo.Push(clone, "main")
		other := repo.Clone("clones/identity-pref-other")
		if err := f.M.AddClone(f.DB, project.ID, other); err != nil {
			t.Fatalf("AddClone other: %v", err)
		}
		tip := repo.Commit(clone, map[string]string{"tip.txt": "tip\n"})
		logPath := filepath.Join(t.TempDir(), "git.log")
		changeSizeInstallGit(t, f, changeSizeLoggingGitBody(changeSizeRealGit(t), logPath))

		got, err := f.M.ChangeIdentity(ctx, project.ID, base, tip)
		if err != nil {
			t.Fatalf("ChangeIdentity registered clone: %v", err)
		}
		changeIdentityRequireValid(t, got)
		args, alt := changeIdentityTreeDeltaCall(t, changeSizeReadLog(t, logPath))
		if !strings.Contains(args, "-C "+clone) {
			t.Errorf("diff-tree args = %q, want execution in registered clone %s", args, clone)
		}
		if !strings.Contains(alt, filepath.Join(other, ".git", "objects")) {
			t.Errorf("alternates = %q, want other clone objects %s", alt, filepath.Join(other, ".git", "objects"))
		}
	})
}

type changeIdentityServiceOnlyFake struct {
	Service
}

func TestChangeIdentityServiceCompatibility(t *testing.T) {
	f := newFixture(t)
	var svc Service = f.M
	if _, ok := any((*changeIdentityServiceOnlyFake)(nil)).(ChangeIdentityService); ok {
		t.Fatal("Service-only fake unexpectedly satisfies ChangeIdentityService")
	}
	identitySvc, ok := svc.(ChangeIdentityService)
	if !ok {
		t.Fatal("external module service does not implement ChangeIdentityService")
	}

	repo, project := changeSizeRegister(t, f, "example/identity-interface")
	clone := repo.Path()
	base := repo.Commit(clone, map[string]string{"base.txt": "base\n"})
	tip := repo.Commit(clone, map[string]string{"tip.txt": "tip\n"})
	got, err := identitySvc.ChangeIdentity(t.Context(), project.ID, base, tip)
	if err != nil {
		t.Fatalf("ChangeIdentity through interface: %v", err)
	}
	changeIdentityRequireValid(t, got)
	if got.Base != base || got.Tip != tip || got.Files != 1 {
		t.Errorf("ChangeIdentity = %+v, want base %s, tip %s, 1 file", got, base, tip)
	}
}
