// Package external registers projects and tracks their GitHub, remote and
// local state.
//
// It is the single boundary for local git and GitHub access. It exposes the
// shared lazy GitHub credential through Service.Token and evaluates merge
// segments against a project's registered clone through
// Service.ValidateSegmentLinear, Service.SegmentDiffFiles and
// Service.LocalCommitRelation. Segment validation may fetch missing commits
// into the registered clone while keeping its worktree, local branches, tags
// and FETCH_HEAD unchanged.
//
// Change identity is a read-only capability provided by ChangeIdentityService
// separately from Service: it reads the complete tree delta base..tip from the
// project's existing local clones and computes a canonical SHA-256 digest
// without fetching, accessing the network, or writing references, indexes,
// FETCH_HEAD or worktrees. It differs from ChangeSize, which classifies changed
// lines and may derive a base from the target branch, and from the
// merge-segment interface, which reads commit lists and validates segment shape.
package external
