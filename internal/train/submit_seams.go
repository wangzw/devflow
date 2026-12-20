package train

func init() {
	registerCleanupLoopSeam()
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
