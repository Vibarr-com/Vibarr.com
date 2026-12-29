package downloads

import (
	"context"
	"errors"

	"github.com/vibarr/vibarr/internal/nntp"
)

// ResolveStagingDir returns the active staging directory for temporary work and rolling stream caches.
func (s *Service) ResolveStagingDir(ctx context.Context) string {
	if s == nil || s.native == nil {
		return ""
	}
	return s.native.resolveStagingDir(ctx)
}

// OpenUsenetStreamPools opens priority-ordered NNTP connection pools for Vibarr's configured
// Built-In Usenet providers with per-pool concurrency capped so streaming never starves background queues.
func (s *Service) OpenUsenetStreamPools(ctx context.Context, maxConnsPerPool int) ([]*nntp.Pool, error) {
	if s == nil || s.native == nil {
		return nil, errors.New("Usenet engine is not available")
	}
	if maxConnsPerPool <= 0 {
		maxConnsPerPool = 6
	}
	creds, err := s.listCreds(ctx)
	if err != nil {
		return nil, err
	}
	ordered := orderUsenetProviders(creds, 0)
	if len(ordered) == 0 {
		return nil, errors.New("no enabled Vibarr Built-In Usenet server is configured")
	}
	ctrl := s.native.dialControl()
	pools := make([]*nntp.Pool, 0, len(ordered))
	for _, c := range ordered {
		cfg, perr := nntp.ParseServerURL(c.BaseURL)
		if perr != nil {
			continue
		}
		if cfg.MaxConns > maxConnsPerPool {
			cfg.MaxConns = maxConnsPerPool
		}
		cfg.Username = c.Username
		cfg.Password = c.Secret
		cfg.DialControl = ctrl
		pools = append(pools, nntp.NewPool(cfg))
	}
	if len(pools) == 0 {
		return nil, errors.New("configured Usenet server has an invalid NNTP URL")
	}
	return pools, nil
}

// FetchReleaseBytes downloads an HTTP(S) .torrent or .nzb payload using Vibarr's SSRF-hardened fetcher.
func (s *Service) FetchReleaseBytes(ctx context.Context, protocol, rawURL string) ([]byte, string, error) {
	originURL := s.resolveReleaseOriginURL(ctx, 0, "", rawURL)
	res, err := fetchReleasePayloadWithOrigin(ctx, protocol, rawURL, originURL)
	if err != nil {
		return nil, "", err
	}
	return res.Bytes, res.RedirectLink, nil
}
