package external

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external/git"
)

const (
	changeSizeLimit     = 30 * time.Second
	changeSizeMinGitMaj = 2
	changeSizeMinGitMin = 41
)

// ChangeSize computes the net change between base and tip from the clones
// already present for the project, deriving base from the target branch when
// base is empty.
func (m *module) ChangeSize(ctx context.Context, id ProjectID, tip, base string) (Size, error) {
	if err := ctx.Err(); err != nil {
		return Size{}, context.Cause(ctx)
	}
	limited, cancel := withLimit(ctx, m.clock, changeSizeLimit)
	defer cancel()

	var project Project
	var targetHead string
	readErr := dbtx.Read(limited, m.db, func(tx *gorm.DB) error {
		var err error
		project, err = m.Get(tx, id)
		if err != nil {
			return err
		}
		if base == "" {
			targetHead, err = m.targetHead(tx, id)
		}
		return err
	})
	if readErr != nil {
		return Size{}, changeSizeError(ctx, limited, readErr, "reading project", "", changeSizeBranch(project.Target), true)
	}
	if err := validateCommitID("tip", tip); err != nil {
		return Size{}, err
	}
	if base != "" {
		if err := validateCommitID("base", base); err != nil {
			return Size{}, err
		}
	}

	version, err := m.git.Version(limited)
	if err != nil {
		return Size{}, changeSizeError(ctx, limited, err, "checking git version", "", changeSizeBranch(project.Target), true)
	}
	if !gitVersionAtLeast(version, changeSizeMinGitMaj, changeSizeMinGitMin) {
		return Size{}, apperr.New(apperr.ExternalUnavailable, "requires git %d.%d or newer (found %s)",
			changeSizeMinGitMaj, changeSizeMinGitMin, version)
	}

	set, err := m.openClones(limited, id)
	if err != nil {
		return Size{}, changeSizeError(ctx, limited, err, "reading clones", "", changeSizeBranch(project.Target), true)
	}
	if len(set.unreadable) > 0 {
		return Size{}, apperr.New(apperr.ExternalUnavailable, "cannot open clone: %s", set.unreadableDetails())
	}

	candidates := changeSizeExecutableClones(set)
	selected, tipFull := "", ""
	for _, candidate := range candidates {
		found, lookupErr := m.git.Exists(limited, candidate, nil, []string{tip})
		if lookupErr != nil {
			return Size{}, changeSizeError(ctx, limited, lookupErr, "looking up tip commit", candidate, "", false)
		}
		if full := found[tip]; full != "" {
			selected, tipFull = candidate, full
			break
		}
	}
	if selected == "" {
		shallowFound, shallowPath, shallowErr := m.changeSizeShallowExists(limited, set, []string{tip})
		if shallowErr != nil {
			return Size{}, changeSizeError(ctx, limited, shallowErr, "looking up tip commit in shallow clones", shallowPath, changeSizeBranch(project.Target), false)
		}
		if shallowFound.found[tip] != "" {
			return Size{}, changeSizeComputationError("tip commit %s is only in shallow clone %s, which has incomplete history", tip, strings.Join(shallowFound.holders[tip], ", "))
		}
		return Size{}, apperr.New(apperr.InvalidArgument, "cannot find tip commit %s in any clone", tip)
	}
	alternates := changeSizeAlternates(candidates, selected)

	derived := false
	var baseFull string
	if base != "" {
		found, lookupErr := m.git.Exists(limited, selected, alternates, []string{base})
		if lookupErr != nil {
			return Size{}, changeSizeError(ctx, limited, lookupErr, "looking up base commit", selected, "", false)
		}
		baseFull = found[base]
		if baseFull == "" {
			shallowFound, shallowPath, shallowErr := m.changeSizeShallowExists(limited, set, []string{base})
			if shallowErr != nil {
				return Size{}, changeSizeError(ctx, limited, shallowErr, "looking up base commit in shallow clones", shallowPath, changeSizeBranch(project.Target), false)
			}
			if shallowFound.found[base] != "" {
				return Size{}, changeSizeComputationError("base commit %s is only in shallow clone %s, which has incomplete history", base, strings.Join(shallowFound.holders[base], ", "))
			}
			return Size{}, apperr.New(apperr.InvalidArgument, "cannot find base commit %s in any clone", base)
		}
		if baseFull == tipFull {
			return Size{}, apperr.New(apperr.InvalidArgument, "base %s is already tip %s", base, tip)
		}
		ancestor, ancestorErr := m.git.IsAncestor(limited, selected, alternates, baseFull, tipFull)
		if ancestorErr != nil {
			return Size{}, changeSizeError(ctx, limited, ancestorErr, "checking whether base is an ancestor of tip", selected, "", false)
		}
		if !ancestor {
			return Size{}, apperr.New(apperr.InvalidArgument, "base %s is not an ancestor of tip %s", base, tip)
		}
	} else {
		if targetHead == "" {
			return Size{}, apperr.New(apperr.ExternalUnavailable, "%s has not been read yet", changeSizeBranch(project.Target))
		}
		found, lookupErr := m.git.Exists(limited, selected, alternates, []string{targetHead})
		if lookupErr != nil {
			return Size{}, changeSizeError(ctx, limited, lookupErr, "looking up target branch tip", selected, "", false)
		}
		targetFull := found[targetHead]
		if targetFull == "" {
			shallowFound, shallowPath, shallowErr := m.changeSizeShallowExists(limited, set, []string{targetHead})
			if shallowErr != nil {
				return Size{}, changeSizeError(ctx, limited, shallowErr, "looking up target branch tip in shallow clones", shallowPath, changeSizeBranch(project.Target), false)
			}
			if shallowFound.found[targetHead] != "" {
				return Size{}, changeSizeComputationError("%s tip %s is only in shallow clone %s, which has incomplete history", changeSizeBranch(project.Target), targetHead, strings.Join(shallowFound.holders[targetHead], ", "))
			}
			return Size{}, apperr.New(apperr.ExternalUnavailable, "%s tip %s is not in any clone", changeSizeBranch(project.Target), targetHead)
		}
		common, mergeErr := m.git.MergeBase(limited, selected, alternates, tipFull, targetFull)
		if mergeErr != nil {
			return Size{}, changeSizeError(ctx, limited, mergeErr, "computing merge base", selected, "", false)
		}
		if common == "" {
			return Size{}, apperr.New(apperr.InvalidArgument, "tip %s and %s have no common ancestor", tip, changeSizeBranch(project.Target))
		}
		if common == tipFull {
			return Size{}, apperr.New(apperr.InvalidArgument, "tip %s is already on %s", tip, changeSizeBranch(project.Target))
		}
		baseFull = common
		derived = true
	}

	commits, err := m.git.RevList(limited, selected, alternates, []string{tipFull}, []string{baseFull})
	if err != nil {
		return Size{}, changeSizeError(ctx, limited, err, "listing commits", selected, "", false)
	}
	if len(commits) == 0 {
		return Size{}, changeSizeComputationError("cannot list commits between base %s and tip %s in clone %s", baseFull, tipFull, selected)
	}

	stats, err := m.git.Numstat(limited, selected, alternates, baseFull, tipFull)
	if err != nil {
		return Size{}, changeSizeError(ctx, limited, err, "reading diff", selected, "", false)
	}
	paths := changeSizePaths(stats)
	attrs := map[string]map[string]string{}
	if len(paths) > 0 {
		attrs, err = m.git.CheckAttrs(limited, selected, alternates, tipFull, paths)
		if err != nil {
			return Size{}, changeSizeError(ctx, limited, err, "reading file attributes", selected, "", false)
		}
	}

	size := Size{
		Base:        baseFull,
		BaseDerived: derived,
		Commits:     commits,
		Rules:       sizeRulesVersion,
	}
	lines := []*Lines{&size.Code, &size.Test, &size.Docs, &size.Generated}
	for _, stat := range stats {
		cat := classifyChange(stat.Path, attrs[stat.Path])
		count := lines[int(cat)]
		count.Files++
		if !stat.Binary {
			count.Added += stat.Added
			count.Deleted += stat.Deleted
		}
	}
	return size, nil
}

// changeSizeExecutableClones lists complete clones in execution preference order:
// the registered clone first, then the other complete clones by path.
func changeSizeExecutableClones(set cloneSet) []string {
	seen := make(map[string]struct{}, 1+len(set.complete))
	candidates := make([]string, 0, 1+len(set.complete))
	add := func(path string) {
		if path == "" {
			return
		}
		if _, ok := seen[path]; ok {
			return
		}
		seen[path] = struct{}{}
		candidates = append(candidates, path)
	}
	if !set.registeredShallow() {
		add(set.registered)
	}
	for _, path := range set.complete {
		add(path)
	}
	return candidates
}

func changeSizeAlternates(candidates []string, selected string) []string {
	alternates := make([]string, 0, len(candidates)-1)
	for _, candidate := range candidates {
		if candidate != selected {
			alternates = append(alternates, candidate)
		}
	}
	return alternates
}

type changeSizeShallowMatches struct {
	found   map[string]string
	holders map[string][]string
}

func (m *module) changeSizeShallowExists(ctx context.Context, set cloneSet, ids []string) (changeSizeShallowMatches, string, error) {
	matches := changeSizeShallowMatches{
		found:   make(map[string]string),
		holders: make(map[string][]string, len(ids)),
	}
	for _, path := range set.shallow {
		got, err := m.git.Exists(ctx, path, nil, ids)
		if err != nil {
			return changeSizeShallowMatches{}, path, err
		}
		for id, full := range got {
			if full != "" {
				matches.found[id] = full
				matches.holders[id] = append(matches.holders[id], path)
			}
		}
	}
	return matches, "", nil
}

func changeSizeComputationError(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}

func changeSizePaths(stats []git.FileStat) []string {
	paths := make([]string, 0, len(stats))
	seen := make(map[string]struct{}, len(stats))
	for _, stat := range stats {
		if _, ok := seen[stat.Path]; ok {
			continue
		}
		seen[stat.Path] = struct{}{}
		paths = append(paths, stat.Path)
	}
	return paths
}

func changeSizeError(parent, limited context.Context, err error, action, clonePath, branch string, unavailable bool) error {
	if err == nil {
		return nil
	}
	if parent.Err() != nil {
		return context.Cause(parent)
	}
	if limitTimedOut(parent, limited) {
		detail := fmt.Sprintf("%s timed out (%s)", action, limitText(changeSizeLimit))
		if clonePath != "" {
			detail += " in clone " + clonePath
		}
		if branch != "" {
			detail += " for " + branch
		}
		return apperr.New(apperr.ExternalUnavailable, "%s", detail)
	}
	if _, ok := apperr.CodeOf(err); ok {
		return err
	}
	if unavailable {
		return apperr.Wrap(apperr.ExternalUnavailable, err, "%s failed: %v", action, err)
	}
	return changeSizeComputationError("%s failed: %s", action, err)
}

func changeSizeBranch(target string) string {
	if target == "" {
		return "target branch"
	}
	return "target branch " + target
}

func gitVersionAtLeast(version string, major, minor int) bool {
	v := strings.TrimSpace(version)
	if i := strings.IndexAny(v, " \t"); i >= 0 {
		v = v[:i]
	}
	dot := strings.IndexByte(v, '.')
	if dot <= 0 || dot == len(v)-1 {
		return false
	}
	maj, err := strconv.Atoi(leadingDecimal(v[:dot]))
	if err != nil {
		return false
	}
	min, err := strconv.Atoi(leadingDecimal(v[dot+1:]))
	if err != nil {
		return false
	}
	if maj != major {
		return maj > major
	}
	return min >= minor
}

func leadingDecimal(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}
