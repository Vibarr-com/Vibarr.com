package downloads

import (
	"fmt"
	"log/slog"
)

// runSafe runs fn and turns any panic into a returned error so a fault inside one per-client
// worker goroutine cannot take down the server.
func runSafe(op, clientName string, fn func()) (panicErr error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("download client worker panicked", "op", op, "client", clientName, "panic", fmt.Sprint(r))
			panicErr = fmt.Errorf("internal error in %s", op)
		}
	}()
	fn()
	return nil
}
