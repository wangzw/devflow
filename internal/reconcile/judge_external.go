package reconcile

func judgeExternal(in judgeInput) judgement {
	x := newJudgeIndex(in)
	var out judgement
	for _, judge := range []func(judgeInput, *judgeIndex) judgement{judgeIssues, judgeRefs, judgeCommits, judgeOrigins} {
		j := judge(in, x)
		out.Found = append(out.Found, j.Found...)
		out.Frozen = append(out.Frozen, j.Frozen...)
	}
	sortJudgement(&out)
	return out
}
