// Package git executes host git commands for the external module without
// prompting, with a fixed locale, and without changing the user's clones,
// except that FetchTarget advances refs/remotes/origin/<target> and
// FetchCommits writes fetched objects and, when its fallback runs, updates
// refs/remotes/origin/*. No method changes worktrees, local branches, tags or
// FETCH_HEAD, and no method runs hooks.
//
// ObjectFormat and ReadTreeDelta are read-only tree-delta primitives for change
// identity. They resolve commits, verify ancestry, and run diff-tree in an
// isolated temporary git directory with fixed configuration, attribute,
// textconv and external-diff settings. They disable lazy fetch and never fetch,
// write refs, create FETCH_HEAD, or modify the clone's index or worktree.
package git
