//go:build race

package db

// raceEnabled lets size-sensitive tests shrink their inputs under the race detector.
const raceEnabled = true
