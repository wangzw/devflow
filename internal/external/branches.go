package external

import (
	"sort"
	"time"
)

type seenHead struct {
	Branch string
	Clone  string // empty for a remote.
	Commit string
}

type mergePlaceKey struct {
	remote bool
	clone  string
}

type mergeWorktreeKey struct {
	clone string
	path  string
}

// mergeBranches replaces covered places with heads and keeps the remaining
// places, carrying branch and place timestamps over from old.
func mergeBranches(old []Branch, covered func(clone string) bool, heads []seenHead, now time.Time) []Branch {
	oldAppeared := make(map[string]time.Time, len(old))
	oldPlaces := make(map[string]map[mergePlaceKey]Place, len(old))
	for _, branch := range old {
		if len(branch.Places) == 0 {
			continue
		}
		if _, ok := oldAppeared[branch.Name]; !ok {
			oldAppeared[branch.Name] = branch.AppearedAt
		}
		places := oldPlaces[branch.Name]
		if places == nil {
			places = make(map[mergePlaceKey]Place)
			oldPlaces[branch.Name] = places
		}
		for _, place := range branch.Places {
			places[mergePlaceKey{remote: place.Remote, clone: place.Clone}] = place
		}
	}

	merged := make(map[string]map[mergePlaceKey]Place)
	addPlace := func(name string, key mergePlaceKey, place Place) {
		places := merged[name]
		if places == nil {
			places = make(map[mergePlaceKey]Place)
			merged[name] = places
		}
		places[key] = place
	}

	for name, places := range oldPlaces {
		for key, place := range places {
			if covered(place.Clone) {
				continue
			}
			if place.ChangedAt.After(now) {
				place.ChangedAt = now
			}
			addPlace(name, key, place)
		}
	}

	for _, head := range heads {
		remote := head.Clone == ""
		key := mergePlaceKey{remote: remote, clone: head.Clone}
		place := Place{
			Remote:    remote,
			Clone:     head.Clone,
			Commit:    head.Commit,
			ChangedAt: now,
		}
		if oldPlaces[head.Branch] != nil {
			if previous, ok := oldPlaces[head.Branch][key]; ok && previous.Commit == head.Commit {
				place.ChangedAt = previous.ChangedAt
				if place.ChangedAt.After(now) {
					place.ChangedAt = now
				}
			}
		}
		addPlace(head.Branch, key, place)
	}

	names := make([]string, 0, len(merged))
	for name, places := range merged {
		if len(places) > 0 {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	result := make([]Branch, 0, len(names))
	for _, name := range names {
		places := make([]Place, 0, len(merged[name]))
		for _, place := range merged[name] {
			places = append(places, place)
		}
		sort.Slice(places, func(i, j int) bool {
			a, b := places[i], places[j]
			if a.Clone != b.Clone {
				return a.Clone < b.Clone
			}
			if a.Remote != b.Remote {
				return !a.Remote
			}
			return a.Commit < b.Commit
		})
		appearedAt := now
		if previous, ok := oldAppeared[name]; ok {
			appearedAt = previous
		}
		result = append(result, Branch{Name: name, Places: places, AppearedAt: appearedAt})
	}
	return result
}

// mergeWorktrees returns seen in clone and path order, carrying AppearedAt over
// for worktrees still present at the same path on the same branch.
func mergeWorktrees(old, seen []Worktree, now time.Time) []Worktree {
	previous := make(map[mergeWorktreeKey]Worktree, len(old))
	for _, worktree := range old {
		previous[mergeWorktreeKey{clone: worktree.Clone, path: worktree.Path}] = worktree
	}

	merged := make(map[mergeWorktreeKey]Worktree, len(seen))
	for _, worktree := range seen {
		key := mergeWorktreeKey{clone: worktree.Clone, path: worktree.Path}
		appearedAt := now
		if oldWorktree, ok := previous[key]; ok && oldWorktree.Branch == worktree.Branch {
			appearedAt = oldWorktree.AppearedAt
		}
		worktree.AppearedAt = appearedAt
		merged[key] = worktree
	}

	keys := make([]mergeWorktreeKey, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].clone != keys[j].clone {
			return keys[i].clone < keys[j].clone
		}
		return keys[i].path < keys[j].path
	})

	result := make([]Worktree, 0, len(keys))
	for _, key := range keys {
		result = append(result, merged[key])
	}
	return result
}
