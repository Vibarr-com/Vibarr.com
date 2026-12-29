package nntp

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

// Stats counts what one Usenet server delivered. It is safe for concurrent use and holds no
// address, user name or password.
type Stats struct {
	bytes      atomic.Int64
	articles   atomic.Int64
	missing    atomic.Int64
	authErrors atomic.Int64
	connErrors atomic.Int64
	busyNanos  atomic.Int64
}

// StatsSnapshot is a point-in-time copy of Stats.
type StatsSnapshot struct {
	BytesDownloaded  int64 `json:"bytes_downloaded"`
	ArticlesOK       int64 `json:"articles_ok"`
	ArticlesMissing  int64 `json:"articles_missing"`
	AuthErrors       int64 `json:"auth_errors"`
	ConnectionErrors int64 `json:"connection_errors"`
	// AvgBytesPerSec is the average speed of one connection while it was transferring.
	AvgBytesPerSec int64 `json:"avg_bytes_per_sec"`
}

// Snapshot returns the current counts.
func (s *Stats) Snapshot() StatsSnapshot {
	if s == nil {
		return StatsSnapshot{}
	}
	out := StatsSnapshot{
		BytesDownloaded:  s.bytes.Load(),
		ArticlesOK:       s.articles.Load(),
		ArticlesMissing:  s.missing.Load(),
		AuthErrors:       s.authErrors.Load(),
		ConnectionErrors: s.connErrors.Load(),
	}
	if busy := s.busyNanos.Load(); busy > 0 {
		out.AvgBytesPerSec = int64(float64(out.BytesDownloaded) / (float64(busy) / float64(time.Second)))
	}
	return out
}

// record counts the outcome of one article request.
func (s *Stats) record(ctx context.Context, n int, took time.Duration, err error) {
	if s == nil {
		return
	}
	switch {
	case err == nil:
		s.bytes.Add(int64(n))
		s.articles.Add(1)
		s.busyNanos.Add(int64(took))
	case errors.Is(err, ErrArticleNotFound):
		s.missing.Add(1)
	case ctx.Err() != nil, errors.Is(err, ErrTooLarge):
	case errors.Is(err, ErrAuthFailed):
		s.authErrors.Add(1)
	default:
		s.connErrors.Add(1)
	}
}
