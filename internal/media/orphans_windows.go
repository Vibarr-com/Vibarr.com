package media

import "context"

// KillOrphanedEncoders is not implemented on Windows; an encoder orphaned by a hard kill of the server
// keeps running until it finishes and its output is ignored.
func KillOrphanedEncoders(_ context.Context, _ []string) int {
	return 0
}
