package cleanup

// SetDuplicateWalkMaxFiles lowers the per-folder file cap for a test and returns a restore func.
func SetDuplicateWalkMaxFiles(n int) func() {
	prev := duplicateWalkMaxFiles
	duplicateWalkMaxFiles = n
	return func() { duplicateWalkMaxFiles = prev }
}
