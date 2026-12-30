package diagnostics

import (
	"errors"
	"os"
	"strings"
	"sync"
	"time"
)

// VolumeFree reports read-only free space for a single configured directory without writing to disk.
type VolumeFree struct {
	Path   string  `json:"path"`
	FreeGB float64 `json:"free_gb"`
	Below  bool    `json:"below"`
	Err    string  `json:"err,omitempty"`
}

// DiskFloorReport is the lightweight, zero-write result used by the worker's periodic disk_sweep.
type DiskFloorReport struct {
	FloorGB   float64     `json:"floor_gb"`
	Config    VolumeFree  `json:"config"`
	Staging   VolumeFree  `json:"staging"`
	Media     *VolumeFree `json:"media,omitempty"`
	BrakeOn   bool        `json:"brake_on"`
	MinFreeGB float64     `json:"min_free_gb"`
	Trigger   string      `json:"trigger,omitempty"` // "" | "config" | "staging" | "both"
}

var freeSpaceFn = freeSpaceGB

// DiskSpaceBytes returns free and total bytes for path using platform statfs/GetDiskFreeSpaceEx.
func DiskSpaceBytes(path string) (freeBytes, totalBytes int64, err error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0, 0, errors.New("empty path")
	}
	fgb, err := freeSpaceGB(path)
	if err != nil {
		return 0, 0, err
	}
	tgb, err := totalSpaceGB(path)
	if err != nil {
		return 0, 0, err
	}
	const gib = 1024.0 * 1024.0 * 1024.0
	return int64(fgb * gib), int64(tgb * gib), nil
}

// volumeProbeTimeout bounds how long one volume may take to answer. stat and statfs cannot be cancelled,
// and on a network share that has stopped responding they block until the share comes back.
var volumeProbeTimeout = 5 * time.Second

var errVolumeUnresponsive = errors.New("volume did not respond in time")

// probesInFlight holds the paths whose probe is still blocked, so repeated checks never stack more than
// one waiting goroutine per unresponsive path.
var probesInFlight sync.Map

type probeFlight struct {
	done   chan struct{}
	freeGB float64
	err    error
}

// probeFreeSpace measures free space on path without ever blocking longer than volumeProbeTimeout.
// Concurrent callers probing the same path share one in-flight statfs call instead of falsely
// reporting the volume unresponsive.
func probeFreeSpace(path string, mustBeDir bool, unavailable string) (float64, error) {
	flight := &probeFlight{done: make(chan struct{})}
	actual, loaded := probesInFlight.LoadOrStore(path, flight)
	if loaded {
		flight = actual.(*probeFlight)
	} else {
		measure := freeSpaceFn
		go func() {
			var free float64
			var err error
			if mustBeDir {
				if fi, serr := os.Stat(path); serr != nil || !fi.IsDir() {
					err = errors.New(unavailable)
				}
			}
			if err == nil {
				free, err = measure(path)
			}
			flight.freeGB = free
			flight.err = err
			// Clear the in-flight slot before releasing waiters so a subsequent probe never sees a stale marker.
			probesInFlight.Delete(path)
			close(flight.done)
		}()
	}
	timer := time.NewTimer(volumeProbeTimeout)
	defer timer.Stop()
	select {
	case <-flight.done:
		return flight.freeGB, flight.err
	case <-timer.C:
		return 0, errVolumeUnresponsive
	}
}

// CheckDiskFloor inspects free space on configDir, stagingDir, and mediaDir using read-only statfs calls.
// It NEVER runs SQLite PRAGMA quick_check or creates hardlink probe files.
// Low-disk brake engages when either configDir or an existing stagingDir drops below floorGB.
func CheckDiskFloor(configDir, stagingDir, mediaDir string, floorGB float64) DiskFloorReport {
	if floorGB <= 0 {
		floorGB = 10.0
	}
	rep := DiskFloorReport{FloorGB: floorGB}

	cfgPath := strings.TrimSpace(configDir)
	rep.Config = VolumeFree{Path: cfgPath}
	hasMin := false
	if free, err := probeFreeSpace(cfgPath, false, ""); err != nil {
		rep.Config.Err = err.Error()
	} else {
		rep.Config.FreeGB = free
		rep.Config.Below = free < floorGB
		rep.MinFreeGB = free
		hasMin = true
	}

	stPath := strings.TrimSpace(stagingDir)
	if stPath != "" {
		rep.Staging = VolumeFree{Path: stPath}
		if free, err := probeFreeSpace(stPath, true, "staging directory unavailable"); err != nil {
			rep.Staging.Err = err.Error()
		} else {
			rep.Staging.FreeGB = free
			rep.Staging.Below = free < floorGB
			if !hasMin || free < rep.MinFreeGB {
				rep.MinFreeGB = free
				hasMin = true
			}
		}
	}

	mdPath := strings.TrimSpace(mediaDir)
	if mdPath != "" {
		mv := VolumeFree{Path: mdPath}
		if free, err := probeFreeSpace(mdPath, true, "media directory unavailable"); err != nil {
			mv.Err = err.Error()
		} else {
			mv.FreeGB = free
			mv.Below = free < floorGB
			if !hasMin || free < rep.MinFreeGB {
				rep.MinFreeGB = free
				hasMin = true
			}
		}
		rep.Media = &mv
	}

	mediaBelow := rep.Media != nil && rep.Media.Below
	switch {
	case rep.Config.Below && rep.Staging.Below:
		rep.BrakeOn = true
		rep.Trigger = "both"
	case rep.Config.Below:
		rep.BrakeOn = true
		rep.Trigger = "config"
	case rep.Staging.Below:
		rep.BrakeOn = true
		rep.Trigger = "staging"
	case mediaBelow:
		rep.BrakeOn = true
		rep.Trigger = "media"
	}
	return rep
}
