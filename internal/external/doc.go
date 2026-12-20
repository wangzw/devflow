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
package external
