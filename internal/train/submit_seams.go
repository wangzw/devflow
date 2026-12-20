package train

func init() {
	registerCleanupLoopSeam()
	registerRunFollowerSeam()
}

// registerCleanupLoopSeam installs the cleanup loop provider without
// overwriting any hook another unit already set.
func registerCleanupLoopSeam() {
	if runtimeSeams.newCleanupLoop == nil {
		runtimeSeams.newCleanupLoop = newCleanupLoopForSeam
	}
}

func newCleanupLoopForSeam(s *Service) backgroundService {
	if s == nil {
		return nil
	}
	return newCleanupLoop(s)
}

// registerRunFollowerSeam installs the run follower provider without
// overwriting any hook another unit already set.
func registerRunFollowerSeam() {
	if runtimeSeams.newRunFollower == nil {
		runtimeSeams.newRunFollower = newRunFollowerForSeam
	}
}

func newRunFollowerForSeam(s *Service) backgroundService {
	if s == nil {
		return nil
	}
	return newRunFollower(s)
}
