package external

import (
	"reflect"
	"testing"
	"time"
)

// TestMergeBranches checks how one merge replaces covered branch places and
// carries branch and place timestamps over from the previous snapshot.
func TestMergeBranches(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t0 := base
	t1 := base.Add(time.Hour)
	t2 := base.Add(2 * time.Hour)
	remoteOnly := func(clone string) bool { return clone == "" }
	clonesOnly := func(clone string) bool { return clone != "" }

	cases := []struct {
		name    string
		old     []Branch
		covered func(string) bool
		heads   []seenHead
		now     time.Time
		want    []Branch
	}{
		{
			name:    "first remote observation",
			covered: remoteOnly,
			heads: []seenHead{
				{Branch: "main", Commit: "a1"},
				{Branch: "feature", Commit: "b1"},
			},
			now: t1,
			want: []Branch{
				{Name: "feature", AppearedAt: t1, Places: []Place{
					{Remote: true, Commit: "b1", ChangedAt: t1},
				}},
				{Name: "main", AppearedAt: t1, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t1},
				}},
			},
		},
		{
			name:    "first clone observation",
			covered: clonesOnly,
			heads: []seenHead{
				{Branch: "main", Clone: "/repos/one", Commit: "a1"},
			},
			now: t1,
			want: []Branch{
				{Name: "main", AppearedAt: t1, Places: []Place{
					{Clone: "/repos/one", Commit: "a1", ChangedAt: t1},
				}},
			},
		},
		{
			name: "changed remote tip updates only that place",
			old: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
					{Clone: "/repos/one", Commit: "b1", ChangedAt: t0},
				}},
			},
			covered: remoteOnly,
			heads:   []seenHead{{Branch: "main", Commit: "a2"}},
			now:     t2,
			want: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a2", ChangedAt: t2},
					{Clone: "/repos/one", Commit: "b1", ChangedAt: t0},
				}},
			},
		},
		{
			name: "unchanged remote tip keeps ChangedAt",
			old: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
				}},
			},
			covered: remoteOnly,
			heads:   []seenHead{{Branch: "main", Commit: "a1"}},
			now:     t2,
			want: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
				}},
			},
		},
		{
			name: "future ChangedAt is pulled back to now while AppearedAt stays",
			old: []Branch{
				{Name: "main", AppearedAt: t2, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t2},
				}},
			},
			covered: remoteOnly,
			heads:   []seenHead{{Branch: "main", Commit: "a1"}},
			now:     t0,
			want: []Branch{
				{Name: "main", AppearedAt: t2, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
				}},
			},
		},
		{
			name: "future ChangedAt on kept place becomes now",
			old: []Branch{
				{Name: "main", AppearedAt: t2, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t1},
					{Clone: "/repos/one", Commit: "b1", ChangedAt: t2},
				}},
			},
			covered: remoteOnly,
			heads:   []seenHead{{Branch: "main", Commit: "a1"}},
			now:     t0,
			want: []Branch{
				{Name: "main", AppearedAt: t2, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
					{Clone: "/repos/one", Commit: "b1", ChangedAt: t0},
				}},
			},
		},
		{
			name: "changed clone tip keeps remote place",
			old: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
					{Clone: "/repos/one", Commit: "b1", ChangedAt: t0},
				}},
			},
			covered: clonesOnly,
			heads:   []seenHead{{Branch: "main", Clone: "/repos/one", Commit: "b2"}},
			now:     t2,
			want: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
					{Clone: "/repos/one", Commit: "b2", ChangedAt: t2},
				}},
			},
		},
		{
			name: "remote deletion leaves clone place",
			old: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
					{Clone: "/repos/one", Commit: "b1", ChangedAt: t0},
				}},
			},
			covered: remoteOnly,
			now:     t2,
			want: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Clone: "/repos/one", Commit: "b1", ChangedAt: t0},
				}},
			},
		},
		{
			name: "clone deletion leaves remote place",
			old: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
					{Clone: "/repos/one", Commit: "b1", ChangedAt: t0},
				}},
			},
			covered: clonesOnly,
			now:     t2,
			want: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
				}},
			},
		},
		{
			name: "dropped clone leaves no residual place",
			old: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
					{Clone: "/repos/gone", Commit: "b1", ChangedAt: t0},
					{Clone: "/repos/kept", Commit: "c1", ChangedAt: t0},
				}},
			},
			covered: clonesOnly,
			heads:   []seenHead{{Branch: "main", Clone: "/repos/kept", Commit: "c1"}},
			now:     t2,
			want: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
					{Clone: "/repos/kept", Commit: "c1", ChangedAt: t0},
				}},
			},
		},
		{
			name: "clone set replacement drops old clone and adds new one",
			old: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
					{Clone: "/repos/old", Commit: "b1", ChangedAt: t0},
				}},
			},
			covered: clonesOnly,
			heads:   []seenHead{{Branch: "main", Clone: "/repos/new", Commit: "c2"}},
			now:     t2,
			want: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
					{Clone: "/repos/new", Commit: "c2", ChangedAt: t2},
				}},
			},
		},
		{
			name: "branch with no places left is dropped",
			old: []Branch{
				{Name: "main", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
				}},
			},
			covered: remoteOnly,
			now:     t2,
			want:    []Branch{},
		},
		{
			name: "dropped branch does not affect another branch",
			old: []Branch{
				{Name: "alpha", AppearedAt: t0, Places: []Place{
					{Remote: true, Commit: "a1", ChangedAt: t0},
				}},
				{Name: "beta", AppearedAt: t0, Places: []Place{
					{Clone: "/repos/one", Commit: "b1", ChangedAt: t0},
				}},
			},
			covered: remoteOnly,
			now:     t2,
			want: []Branch{
				{Name: "beta", AppearedAt: t0, Places: []Place{
					{Clone: "/repos/one", Commit: "b1", ChangedAt: t0},
				}},
			},
		},
		{
			name:    "places and branches are sorted and deduplicated",
			covered: clonesOnly,
			heads: []seenHead{
				{Branch: "zeta", Clone: "/repos/two", Commit: "z2"},
				{Branch: "alpha", Clone: "/repos/two", Commit: "a2"},
				{Branch: "alpha", Clone: "/repos/one", Commit: "a1"},
				{Branch: "alpha", Clone: "/repos/one", Commit: "a1"},
			},
			now: t1,
			want: []Branch{
				{Name: "alpha", AppearedAt: t1, Places: []Place{
					{Clone: "/repos/one", Commit: "a1", ChangedAt: t1},
					{Clone: "/repos/two", Commit: "a2", ChangedAt: t1},
				}},
				{Name: "zeta", AppearedAt: t1, Places: []Place{
					{Clone: "/repos/two", Commit: "z2", ChangedAt: t1},
				}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := mergeBranches(tc.old, tc.covered, tc.heads, tc.now)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("mergeBranches() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestMergeBranchSequences checks AppearedAt and ChangedAt across consecutive
// observations of the same branch.
func TestMergeBranchSequences(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t1 := base.Add(time.Hour)
	t2 := base.Add(2 * time.Hour)
	t3 := base.Add(3 * time.Hour)
	t4 := base.Add(4 * time.Hour)
	t5 := base.Add(5 * time.Hour)
	t6 := base.Add(6 * time.Hour)
	t7 := base.Add(7 * time.Hour)
	remoteOnly := func(clone string) bool { return clone == "" }
	clonesOnly := func(clone string) bool { return clone != "" }

	type step struct {
		covered func(string) bool
		heads   []seenHead
		now     time.Time
		want    []Branch
	}
	cases := []struct {
		name  string
		steps []step
	}{
		{
			name: "all deleted then reappears",
			steps: []step{
				{
					covered: remoteOnly,
					heads:   []seenHead{{Branch: "main", Commit: "a1"}},
					now:     t1,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Remote: true, Commit: "a1", ChangedAt: t1},
						}},
					},
				},
				{
					covered: remoteOnly,
					now:     t2,
					want:    []Branch{},
				},
				{
					covered: remoteOnly,
					heads:   []seenHead{{Branch: "main", Commit: "a1"}},
					now:     t3,
					want: []Branch{
						{Name: "main", AppearedAt: t3, Places: []Place{
							{Remote: true, Commit: "a1", ChangedAt: t3},
						}},
					},
				},
			},
		},
		{
			name: "remote and clone alternate without overwriting",
			steps: []step{
				{
					covered: remoteOnly,
					heads:   []seenHead{{Branch: "main", Commit: "a1"}},
					now:     t1,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Remote: true, Commit: "a1", ChangedAt: t1},
						}},
					},
				},
				{
					covered: clonesOnly,
					heads:   []seenHead{{Branch: "main", Clone: "/repos/one", Commit: "b1"}},
					now:     t2,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Remote: true, Commit: "a1", ChangedAt: t1},
							{Clone: "/repos/one", Commit: "b1", ChangedAt: t2},
						}},
					},
				},
				{
					covered: remoteOnly,
					heads:   []seenHead{{Branch: "main", Commit: "a2"}},
					now:     t3,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Remote: true, Commit: "a2", ChangedAt: t3},
							{Clone: "/repos/one", Commit: "b1", ChangedAt: t2},
						}},
					},
				},
				{
					covered: clonesOnly,
					heads:   []seenHead{{Branch: "main", Clone: "/repos/one", Commit: "b2"}},
					now:     t4,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Remote: true, Commit: "a2", ChangedAt: t3},
							{Clone: "/repos/one", Commit: "b2", ChangedAt: t4},
						}},
					},
				},
				{
					covered: remoteOnly,
					now:     t5,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Clone: "/repos/one", Commit: "b2", ChangedAt: t4},
						}},
					},
				},
				{
					covered: clonesOnly,
					now:     t6,
					want:    []Branch{},
				},
				{
					covered: remoteOnly,
					heads:   []seenHead{{Branch: "main", Commit: "a2"}},
					now:     t7,
					want: []Branch{
						{Name: "main", AppearedAt: t7, Places: []Place{
							{Remote: true, Commit: "a2", ChangedAt: t7},
						}},
					},
				},
			},
		},
		{
			name: "place returning while branch stays elsewhere keeps AppearedAt",
			steps: []step{
				{
					covered: remoteOnly,
					heads:   []seenHead{{Branch: "main", Commit: "a1"}},
					now:     t1,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Remote: true, Commit: "a1", ChangedAt: t1},
						}},
					},
				},
				{
					covered: clonesOnly,
					heads:   []seenHead{{Branch: "main", Clone: "/repos/one", Commit: "b1"}},
					now:     t2,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Remote: true, Commit: "a1", ChangedAt: t1},
							{Clone: "/repos/one", Commit: "b1", ChangedAt: t2},
						}},
					},
				},
				{
					covered: remoteOnly,
					now:     t3,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Clone: "/repos/one", Commit: "b1", ChangedAt: t2},
						}},
					},
				},
				{
					covered: remoteOnly,
					heads:   []seenHead{{Branch: "main", Commit: "a1"}},
					now:     t4,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Remote: true, Commit: "a1", ChangedAt: t4},
							{Clone: "/repos/one", Commit: "b1", ChangedAt: t2},
						}},
					},
				},
			},
		},
		{
			name: "clone place removed then restored",
			steps: []step{
				{
					covered: clonesOnly,
					heads: []seenHead{
						{Branch: "main", Clone: "/repos/one", Commit: "a1"},
						{Branch: "main", Clone: "/repos/two", Commit: "b1"},
					},
					now: t1,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Clone: "/repos/one", Commit: "a1", ChangedAt: t1},
							{Clone: "/repos/two", Commit: "b1", ChangedAt: t1},
						}},
					},
				},
				{
					covered: clonesOnly,
					heads:   []seenHead{{Branch: "main", Clone: "/repos/one", Commit: "a1"}},
					now:     t2,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Clone: "/repos/one", Commit: "a1", ChangedAt: t1},
						}},
					},
				},
				{
					covered: clonesOnly,
					heads: []seenHead{
						{Branch: "main", Clone: "/repos/one", Commit: "a1"},
						{Branch: "main", Clone: "/repos/two", Commit: "b1"},
					},
					now: t3,
					want: []Branch{
						{Name: "main", AppearedAt: t1, Places: []Place{
							{Clone: "/repos/one", Commit: "a1", ChangedAt: t1},
							{Clone: "/repos/two", Commit: "b1", ChangedAt: t3},
						}},
					},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var old []Branch
			for i, st := range tc.steps {
				got := mergeBranches(old, st.covered, st.heads, st.now)
				if !reflect.DeepEqual(got, st.want) {
					t.Fatalf("step %d: mergeBranches() = %+v, want %+v", i, got, st.want)
				}
				old = got
			}
		})
	}
}

// TestMergeWorktrees checks worktree identity, AppearedAt handling and order.
func TestMergeWorktrees(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t0 := base
	t1 := base.Add(time.Hour)
	t2 := base.Add(2 * time.Hour)

	cases := []struct {
		name string
		old  []Worktree
		seen []Worktree
		now  time.Time
		want []Worktree
	}{
		{
			name: "first observation",
			seen: []Worktree{
				{Clone: "/repos/two", Path: "/repos/two/wt", Branch: "main", Commit: "a1"},
				{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "feature", Commit: "b1"},
			},
			now: t1,
			want: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "feature", Commit: "b1", AppearedAt: t1},
				{Clone: "/repos/two", Path: "/repos/two/wt", Branch: "main", Commit: "a1", AppearedAt: t1},
			},
		},
		{
			name: "commit change preserves AppearedAt",
			old: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a1", AppearedAt: t0},
			},
			seen: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a2"},
			},
			now: t2,
			want: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a2", AppearedAt: t0},
			},
		},
		{
			name: "branch change resets AppearedAt",
			old: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a1", AppearedAt: t0},
			},
			seen: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "feature", Commit: "a1"},
			},
			now: t2,
			want: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "feature", Commit: "a1", AppearedAt: t2},
			},
		},
		{
			name: "commit change with no branch preserves AppearedAt",
			old: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Commit: "a1", AppearedAt: t0},
			},
			seen: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Commit: "a2"},
			},
			now: t2,
			want: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Commit: "a2", AppearedAt: t0},
			},
		},
		{
			name: "branch appearing resets AppearedAt",
			old: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Commit: "a1", AppearedAt: t0},
			},
			seen: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a1"},
			},
			now: t2,
			want: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a1", AppearedAt: t2},
			},
		},
		{
			name: "removed directory drops worktree",
			old: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/a", Branch: "main", Commit: "a1", AppearedAt: t0},
				{Clone: "/repos/one", Path: "/repos/one/b", Branch: "feature", Commit: "b1", AppearedAt: t0},
			},
			seen: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/b", Branch: "feature", Commit: "b1"},
			},
			now: t2,
			want: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/b", Branch: "feature", Commit: "b1", AppearedAt: t0},
			},
		},
		{
			name: "same path in another clone is distinct",
			old: []Worktree{
				{Clone: "/repos/one", Path: "/repos/wt", Branch: "main", Commit: "a1", AppearedAt: t0},
			},
			seen: []Worktree{
				{Clone: "/repos/one", Path: "/repos/wt", Branch: "main", Commit: "a1"},
				{Clone: "/repos/two", Path: "/repos/wt", Branch: "main", Commit: "a1"},
			},
			now: t2,
			want: []Worktree{
				{Clone: "/repos/one", Path: "/repos/wt", Branch: "main", Commit: "a1", AppearedAt: t0},
				{Clone: "/repos/two", Path: "/repos/wt", Branch: "main", Commit: "a1", AppearedAt: t2},
			},
		},
		{
			name: "order and dedup",
			seen: []Worktree{
				{Clone: "/repos/two", Path: "/repos/two/b", Branch: "main", Commit: "a2"},
				{Clone: "/repos/one", Path: "/repos/one/b", Branch: "main", Commit: "a1"},
				{Clone: "/repos/one", Path: "/repos/one/a", Branch: "dev", Commit: "a0"},
				{Clone: "/repos/one", Path: "/repos/one/a", Branch: "dev", Commit: "a0"},
			},
			now: t1,
			want: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/a", Branch: "dev", Commit: "a0", AppearedAt: t1},
				{Clone: "/repos/one", Path: "/repos/one/b", Branch: "main", Commit: "a1", AppearedAt: t1},
				{Clone: "/repos/two", Path: "/repos/two/b", Branch: "main", Commit: "a2", AppearedAt: t1},
			},
		},
		{
			name: "all removed returns empty",
			old: []Worktree{
				{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a1", AppearedAt: t0},
			},
			now:  t2,
			want: []Worktree{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := mergeWorktrees(tc.old, tc.seen, tc.now)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("mergeWorktrees() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestMergeWorktreeSequences checks AppearedAt across branch switches, commit
// moves and removal at one worktree path.
func TestMergeWorktreeSequences(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t1 := base.Add(time.Hour)
	t2 := base.Add(2 * time.Hour)
	t3 := base.Add(3 * time.Hour)
	t4 := base.Add(4 * time.Hour)

	type step struct {
		seen []Worktree
		now  time.Time
		want []Worktree
	}
	cases := []struct {
		name  string
		steps []step
	}{
		{
			name: "branch switch then commit move",
			steps: []step{
				{
					seen: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a1"}},
					now:  t1,
					want: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a1", AppearedAt: t1}},
				},
				{
					seen: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "feature", Commit: "a1"}},
					now:  t2,
					want: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "feature", Commit: "a1", AppearedAt: t2}},
				},
				{
					seen: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "feature", Commit: "a2"}},
					now:  t3,
					want: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "feature", Commit: "a2", AppearedAt: t2}},
				},
				{
					seen: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a2"}},
					now:  t4,
					want: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a2", AppearedAt: t4}},
				},
			},
		},
		{
			name: "removed directory then reappears",
			steps: []step{
				{
					seen: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a1"}},
					now:  t1,
					want: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a1", AppearedAt: t1}},
				},
				{
					now:  t2,
					want: []Worktree{},
				},
				{
					seen: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a1"}},
					now:  t3,
					want: []Worktree{{Clone: "/repos/one", Path: "/repos/one/wt", Branch: "main", Commit: "a1", AppearedAt: t3}},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var old []Worktree
			for i, st := range tc.steps {
				got := mergeWorktrees(old, st.seen, st.now)
				if !reflect.DeepEqual(got, st.want) {
					t.Fatalf("step %d: mergeWorktrees() = %+v, want %+v", i, got, st.want)
				}
				old = got
			}
		})
	}
}
