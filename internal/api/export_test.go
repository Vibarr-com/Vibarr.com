package api

import (
	"context"
	"time"

	"github.com/vibarr/vibarr/internal/email"
	"github.com/vibarr/vibarr/internal/metadata"
	"github.com/vibarr/vibarr/internal/movies"
	"github.com/vibarr/vibarr/internal/tv"
)

func (s *Server) SetTVSyncSourceForTest(src tv.SyncSource) {
	s.tvSyncMu.Lock()
	s.tvSyncSrc = src
	s.tvSyncMu.Unlock()
}

func (s *Server) SetMovieSyncSourceForTest(src movies.MetaSource) {
	s.movieSyncMu.Lock()
	s.movieSyncSrc = src
	s.movieSyncMu.Unlock()
}

func (s *Server) WaitTVSyncIdle() {
	s.tvSyncWG.Wait()
}

func (s *Server) MetaClientForTest() *metadata.Client {
	return s.meta
}

func (s *Server) EmailForTest() *email.Service {
	return s.email
}

func (s *Server) StartWorkerForTest(ctx context.Context) {
	s.worker.Start(ctx)
}

// UpgradeWorkspaceProfileForTest exposes the Workspace Profile read-upgrade to external tests.
func UpgradeWorkspaceProfileForTest(out map[string]any, saved map[string]bool) {
	upgradeWorkspaceProfile(out, saved)
}

// SetSSEHeartbeatForTest shortens the SSE heartbeat (which also drives stream re-authentication).
func SetSSEHeartbeatForTest(d time.Duration) (restore func()) {
	prev := sseHeartbeatInterval
	sseHeartbeatInterval = d
	return func() { sseHeartbeatInterval = prev }
}

// SetSSEWriteTimeoutForTest shortens how long an event stream waits for a client that stopped reading.
func SetSSEWriteTimeoutForTest(d time.Duration) (restore func()) {
	prev := sseWriteTimeout
	sseWriteTimeout = d
	return func() { sseWriteTimeout = prev }
}

// SetBodyReadTimeoutsForTest shortens the request-body read limits.
func SetBodyReadTimeoutsForTest(body, uploadStall time.Duration) (restore func()) {
	prevBody, prevStall := bodyReadTimeout, uploadStallTimeout
	bodyReadTimeout, uploadStallTimeout = body, uploadStall
	return func() { bodyReadTimeout, uploadStallTimeout = prevBody, prevStall }
}

// MaxEventStreamsPerUser exposes the per-account event stream cap.
const MaxEventStreamsPerUser = maxEventStreamsPerUser
