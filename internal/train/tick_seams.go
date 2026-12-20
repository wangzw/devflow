package train

// registerTickSeams installs the tick/landing unit's runtime hooks. It is
// idempotent and leaves hooks owned by other units untouched.
func registerTickSeams() {
	runtimeSeams.runTick = (*targetActor).runActorTick
	runtimeSeams.tryTick = (*targetActor).tryActorTick
	registerTickPipelineSeams()
	registerPostCommitHooks()
}

// registerTickPipelineSeams installs only the tick pipeline hooks.
func registerTickPipelineSeams() {
	runtimeSeams.newTickExtension = newPipelineDeps
	runtimeSeams.newCapacityPoller = newCapacityPollerSeam
	runtimeSeams.bootstrapRuntime = bootstrapRuntimeService
}

// registerPostCommitHooks installs only the post-commit hook provider.
func registerPostCommitHooks() {
	runtimeSeams.newPostCommitHooks = buildPostCommitHooks
}

func init() {
	registerTickSeams()
}
