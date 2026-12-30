package unpack

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"sync/atomic"
	"time"
)

const defaultToolMaxRuntime = 4 * time.Hour

var (
	// toolActivityPoll is how often a running tool is checked for progress.
	toolActivityPoll   = 2 * time.Second
	par2ToolMaxRuntime = defaultToolMaxRuntime
)

// startToolWatch stops a tool (through cancel) once probe has not changed for idle, or once it
// has run for limit. Large archives on slow disks take hours, so only a tool that shows no
// progress is treated as hung. The returned stop function ends the watch and reports why the
// tool was stopped, or nil.
func startToolWatch(name string, idle, limit time.Duration, probe func() int64, cancel context.CancelFunc) (stop func() error) {
	done := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		poll := toolActivityPoll
		if idle > 0 && poll > idle/4 {
			poll = idle / 4
		}
		if poll <= 0 {
			poll = 10 * time.Millisecond
		}
		ticker := time.NewTicker(poll)
		defer ticker.Stop()
		start := time.Now()
		moved, seen := start, probe()
		for {
			select {
			case <-done:
				result <- nil
				return
			case now := <-ticker.C:
				if v := probe(); v != seen {
					seen, moved = v, now
				}
				var err error
				switch {
				case limit > 0 && now.Sub(start) >= limit:
					err = fmt.Errorf("%s did not finish within %s and was stopped", name, limit)
				case idle > 0 && now.Sub(moved) >= idle:
					err = fmt.Errorf("%s made no progress for %s and was stopped", name, idle)
				}
				if err != nil {
					result <- err
					cancel()
					return
				}
			}
		}
	}()
	return func() error {
		close(done)
		return <-result
	}
}

// writeActivity sums the sizes and latest modification time of the regular files below root
// (only root itself when shallow), so growth of a file or a rewrite in place both count.
func writeActivity(root string, shallow bool) int64 {
	var total, latest int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if shallow && p != root {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
			if m := info.ModTime().UnixNano(); m > latest {
				latest = m
			}
		}
		return nil
	})
	return total + latest
}

// byteCounter counts what a tool printed.
type byteCounter struct{ n atomic.Int64 }

func (c *byteCounter) Write(p []byte) (int, error) {
	c.n.Add(int64(len(p)))
	return len(p), nil
}
