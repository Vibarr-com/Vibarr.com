//go:build !race

package decision

// raceEnabled lets size-sensitive tests shrink their inputs under the race detector.
const raceEnabled = false
