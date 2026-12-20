// Package git executes host git commands for the external module without
// prompting, with a fixed locale, and without changing the user's clones,
// except that FetchTarget advances refs/remotes/origin/<target> and
// FetchCommits writes fetched objects and, when its fallback runs, updates
// refs/remotes/origin/*. No method changes worktrees, local branches, tags or
// FETCH_HEAD, and no method runs hooks.
package git
