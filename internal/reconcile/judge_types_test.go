package reconcile

// These references only keep the unexported judge types referenced until the
// judge functions exist; they do not fix any signature.
var (
	_ func(judgeInput) judgement
	_ func(judgeInput) []reachQuery
)
