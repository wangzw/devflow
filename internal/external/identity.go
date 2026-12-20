package external

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external/git"
)

// ChangeIdentityVersion is the current change identity algorithm version.
const ChangeIdentityVersion = 1

// ChangeIdentityRules is the current change identity rule-set identifier.
const ChangeIdentityRules = "strict-tree-delta-v1"

const changeIdentityLimit = 30 * time.Second

var _ ChangeIdentityService = (*module)(nil)

// ChangeIdentity is the canonical identity of the complete tree delta base..tip.
type ChangeIdentity struct {
	Base         string // full lowercase base commit ID
	Tip          string // full lowercase tip commit ID
	Version      int    // ChangeIdentityVersion
	Rules        string // ChangeIdentityRules
	ObjectFormat string // "sha1" or "sha256"
	Digest       string // lowercase hex SHA-256, 64 characters
	Files        int    // number of tree delta records; zero for an empty delta
}

// ChangeIdentityService is the read-only capability implemented by the external
// module and consumed by the ledger. The external module always provides it;
// callers that only need project/session methods do not need it on Service.
type ChangeIdentityService interface {
	ChangeIdentity(ctx context.Context, id ProjectID, base, tip string) (ChangeIdentity, error)
}

// ChangeIdentity returns the canonical identity of the complete tree delta from
// base to tip, read from the project's existing local clones without fetching,
// accessing the network, writing references, or changing the worktree or index.
// A malformed commit ID, base equal to tip, or base that is not an ancestor of
// tip returns invalid-argument. Missing commits, shallow or unreadable clones,
// git failures, parse failures and the 30-second limit return
// external-unavailable. Caller cancellation returns context.Cause(ctx).
func (m *module) ChangeIdentity(ctx context.Context, id ProjectID, base, tip string) (ChangeIdentity, error) {
	if err := ctx.Err(); err != nil {
		return ChangeIdentity{}, context.Cause(ctx)
	}
	limited, cancel := withLimit(ctx, m.clock, changeIdentityLimit)
	defer cancel()

	if err := dbtx.Read(limited, m.db, func(tx *gorm.DB) error {
		_, err := m.Get(tx, id)
		return err
	}); err != nil {
		return ChangeIdentity{}, changeIdentityError(ctx, limited, err, "reading project", "")
	}
	if err := validateCommitID("base", base); err != nil {
		return ChangeIdentity{}, err
	}
	if err := validateCommitID("tip", tip); err != nil {
		return ChangeIdentity{}, err
	}

	version, err := m.git.Version(limited)
	if err != nil {
		return ChangeIdentity{}, changeIdentityError(ctx, limited, err, "checking git version", "")
	}
	if !gitVersionAtLeast(version, changeSizeMinGitMaj, changeSizeMinGitMin) {
		return ChangeIdentity{}, apperr.New(apperr.ExternalUnavailable, "requires git %d.%d or newer (found %s)",
			changeSizeMinGitMaj, changeSizeMinGitMin, version)
	}

	set, err := m.openClones(limited, id)
	if err != nil {
		return ChangeIdentity{}, changeIdentityError(ctx, limited, err, "reading clones", "")
	}
	if len(set.unreadable) > 0 {
		return ChangeIdentity{}, apperr.New(apperr.ExternalUnavailable, "cannot open clone: %s", set.unreadableDetails())
	}
	candidates := changeSizeExecutableClones(set)
	if len(candidates) == 0 {
		if set.registeredPath == "" {
			return ChangeIdentity{}, apperr.New(apperr.ExternalUnavailable, "%s", emptyRegisteredCloneDetail)
		}
		if set.registeredShallow() {
			return ChangeIdentity{}, apperr.New(apperr.ExternalUnavailable, "registered clone %s is a shallow clone with incomplete history", set.registered)
		}
		return ChangeIdentity{}, apperr.New(apperr.ExternalUnavailable, "no complete clone is available")
	}

	selected, tipFull := "", ""
	for _, candidate := range candidates {
		found, lookupErr := m.git.Exists(limited, candidate, nil, []string{tip})
		if lookupErr != nil {
			return ChangeIdentity{}, changeIdentityError(ctx, limited, lookupErr, "looking up tip commit", candidate)
		}
		if full := found[tip]; full != "" {
			selected, tipFull = candidate, full
			break
		}
	}
	if selected == "" {
		shallowFound, shallowPath, shallowErr := m.changeSizeShallowExists(limited, set, []string{tip})
		if shallowErr != nil {
			return ChangeIdentity{}, changeIdentityError(ctx, limited, shallowErr, "looking up tip commit in shallow clones", shallowPath)
		}
		if shallowFound.found[tip] != "" {
			return ChangeIdentity{}, apperr.New(apperr.ExternalUnavailable,
				"tip commit %s is only in shallow clone %s, which has incomplete history",
				tip, strings.Join(shallowFound.holders[tip], ", "))
		}
		return ChangeIdentity{}, missingCommitError("tip", tip, set)
	}
	alternates := changeSizeAlternates(candidates, selected)

	found, err := m.git.Exists(limited, selected, alternates, []string{base})
	if err != nil {
		return ChangeIdentity{}, changeIdentityError(ctx, limited, err, "looking up base commit", selected)
	}
	baseFull := found[base]
	if baseFull == "" {
		shallowFound, shallowPath, shallowErr := m.changeSizeShallowExists(limited, set, []string{base})
		if shallowErr != nil {
			return ChangeIdentity{}, changeIdentityError(ctx, limited, shallowErr, "looking up base commit in shallow clones", shallowPath)
		}
		if shallowFound.found[base] != "" {
			return ChangeIdentity{}, apperr.New(apperr.ExternalUnavailable,
				"base commit %s is only in shallow clone %s, which has incomplete history",
				base, strings.Join(shallowFound.holders[base], ", "))
		}
		return ChangeIdentity{}, missingCommitError("base", base, set)
	}
	if baseFull == tipFull {
		return ChangeIdentity{}, apperr.New(apperr.InvalidArgument, "base %s is already tip %s", base, tip)
	}
	ancestor, err := m.git.IsAncestor(limited, selected, alternates, baseFull, tipFull)
	if err != nil {
		return ChangeIdentity{}, changeIdentityError(ctx, limited, err, "checking whether base is an ancestor of tip", selected)
	}
	if !ancestor {
		return ChangeIdentity{}, apperr.New(apperr.InvalidArgument, "base %s is not an ancestor of tip %s", base, tip)
	}

	delta, err := m.git.ReadTreeDelta(limited, selected, alternates, baseFull, tipFull)
	if err != nil {
		switch {
		case errors.Is(err, git.ErrSameCommit):
			return ChangeIdentity{}, apperr.New(apperr.InvalidArgument, "base %s is already tip %s", base, tip)
		case errors.Is(err, git.ErrNotAncestor):
			return ChangeIdentity{}, apperr.New(apperr.InvalidArgument, "base %s is not an ancestor of tip %s", base, tip)
		default:
			return ChangeIdentity{}, changeIdentityError(ctx, limited, err, "reading tree delta", selected)
		}
	}
	return ChangeIdentity{
		Base:         delta.Base,
		Tip:          delta.Tip,
		Version:      ChangeIdentityVersion,
		Rules:        ChangeIdentityRules,
		ObjectFormat: delta.ObjectFormat,
		Digest:       canonicalChangeIdentityDigest(ChangeIdentityVersion, ChangeIdentityRules, delta.ObjectFormat, delta.Records),
		Files:        len(delta.Records),
	}, nil
}

func changeIdentityError(parent, limited context.Context, err error, action, clonePath string) error {
	if err == nil {
		return nil
	}
	if parent.Err() != nil {
		return context.Cause(parent)
	}
	if limitTimedOut(parent, limited) {
		detail := fmt.Sprintf("%s timed out (%s)", action, limitText(changeIdentityLimit))
		if clonePath != "" {
			detail += " in clone " + clonePath
		}
		return apperr.New(apperr.ExternalUnavailable, "%s", detail)
	}
	if _, ok := apperr.CodeOf(err); ok {
		return err
	}
	return apperr.Wrap(apperr.ExternalUnavailable, err, "%s failed: %v", action, err)
}

// canonicalChangeIdentityDigest returns the lowercase hex SHA-256 of the
// canonical encoding for version, rules, objectFormat and records. Records are
// sorted by raw path bytes and base/tip commit IDs and clone paths are not
// part of the encoding.
func canonicalChangeIdentityDigest(version int, rules, objectFormat string, records []git.TreeDeltaRecord) string {
	sorted := append([]git.TreeDeltaRecord(nil), records...)
	sort.Slice(sorted, func(i, j int) bool {
		return bytes.Compare(sorted[i].Path, sorted[j].Path) < 0
	})

	var b bytes.Buffer
	b.WriteString("devflow.change-identity\x00")
	b.WriteString("version=")
	b.WriteString(strconv.Itoa(version))
	b.WriteString("\x00")
	b.WriteString("rules=")
	b.WriteString(rules)
	b.WriteString("\x00")
	b.WriteString("object-format=")
	b.WriteString(objectFormat)
	b.WriteString("\x00")
	b.WriteString("count=")
	b.WriteString(strconv.Itoa(len(sorted)))
	b.WriteString("\x00")
	for _, record := range sorted {
		b.WriteString("record\x00")
		b.WriteByte(record.Status)
		b.WriteString("\x00")
		b.WriteString("old-mode=")
		b.WriteString(record.OldMode)
		b.WriteString("\x00")
		b.WriteString("new-mode=")
		b.WriteString(record.NewMode)
		b.WriteString("\x00")
		b.WriteString("old-oid=")
		b.WriteString(record.OldOID)
		b.WriteString("\x00")
		b.WriteString("new-oid=")
		b.WriteString(record.NewOID)
		b.WriteString("\x00")
		b.WriteString("path-len=")
		b.WriteString(strconv.Itoa(len(record.Path)))
		b.WriteString("\x00")
		b.Write(record.Path)
		b.WriteString("\x00")
	}
	sum := sha256.Sum256(b.Bytes())
	return hex.EncodeToString(sum[:])
}
