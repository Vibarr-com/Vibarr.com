package downloads

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

const MaxSpeedLimitKiBps = int64(10 * 1024 * 1024) // 10 GiB/s ceiling

// ClientSpeedLimit describes one download client's current bandwidth cap.
type ClientSpeedLimit struct {
	ClientID   int64  `json:"client_id"`
	ClientName string `json:"client_name"`
	Kind       string `json:"kind"`
	Protocol   string `json:"protocol"`
	LimitBps   int64  `json:"limit_bps"`  // 0 = unlimited
	LimitKBps  int64  `json:"limit_kbps"` // KiB/s (rounded), 0 = unlimited
	Error      string `json:"error,omitempty"`
}

// SpeedLimitInput is the request payload for POST /api/v1/downloads/live/speed-limit.
type SpeedLimitInput struct {
	ClientID  int64 `json:"client_id"`  // 0 = apply to all enabled, protocol-allowed clients
	LimitKBps int64 `json:"limit_kbps"` // KiB/s; 0 = unlimited
}

// SpeedLimitResult reports applied limits across targeted clients.
type SpeedLimitResult struct {
	OK        bool               `json:"ok"`
	LimitKBps int64              `json:"limit_kbps"`
	LimitBps  int64              `json:"limit_bps"`
	Clients   []ClientSpeedLimit `json:"clients"`
	Detail    string             `json:"detail"`
}

// readClientSpeedLimit reports a built-in downloader's effective live download cap, combining any
// persistent user limit with any active non-persistent runtime throttle.
func (s *Service) readClientSpeedLimit(ctx context.Context, c clientCreds) ClientSpeedLimit {
	out := ClientSpeedLimit{ClientID: c.ID, ClientName: c.Name, Kind: c.Kind, Protocol: clientProtocol(c.Kind)}
	rtDown, _ := s.RuntimeThrottleBps()
	switch c.Kind {
	case ClientKindVibarrTorrent:
		userBps := int64(s.TorrentSettings(ctx).DownloadLimitKBps) * 1024
		out.LimitBps = effectiveLimitBps(userBps, rtDown)
		out.LimitKBps = (out.LimitBps + 512) / 1024
	case ClientKindVibarrUsenet:
		var userBps int64
		if s.native != nil {
			userBps = s.native.SpeedLimitBps()
		}
		out.LimitBps = effectiveLimitBps(userBps, rtDown)
		out.LimitKBps = (out.LimitBps + 512) / 1024
	}
	return out
}

// allowedEnabledClients returns the enabled built-in downloaders whose protocol the workspace allows.
func (s *Service) allowedEnabledClients(ctx context.Context) ([]clientCreds, error) {
	clients, err := s.listCreds(ctx)
	if err != nil {
		return nil, err
	}
	var out []clientCreds
	for _, c := range clients {
		if c.Enabled && s.ProtocolAllowed(ctx, clientProtocol(c.Kind)) == nil {
			out = append(out, c)
		}
	}
	return out, nil
}

// PollClientSpeedLimits reads the current download speed limit of every enabled, protocol-allowed downloader.
func (s *Service) PollClientSpeedLimits(ctx context.Context) []ClientSpeedLimit {
	targets, err := s.allowedEnabledClients(ctx)
	if err != nil {
		return []ClientSpeedLimit{}
	}
	out := make([]ClientSpeedLimit, 0, len(targets))
	for _, c := range targets {
		out = append(out, s.readClientSpeedLimit(ctx, c))
	}
	return out
}

// ControlSpeedLimit sets a download speed cap (KiB/s; 0 = unlimited) on one downloader or all enabled
// downloaders, then reads back each one's effective limit.
func (s *Service) ControlSpeedLimit(ctx context.Context, in SpeedLimitInput) (SpeedLimitResult, error) {
	defer s.invalidateLiveView()
	if in.LimitKBps < 0 || in.LimitKBps > MaxSpeedLimitKiBps {
		return SpeedLimitResult{}, fmt.Errorf("limit_kbps must be between 0 (unlimited) and %d", MaxSpeedLimitKiBps)
	}
	limitBps := in.LimitKBps * 1024

	var targets []clientCreds
	if in.ClientID > 0 {
		c, err := s.findClient(ctx, in.ClientID)
		if err != nil {
			return SpeedLimitResult{}, err
		}
		targets = []clientCreds{c}
	} else {
		all, err := s.allowedEnabledClients(ctx)
		if err != nil {
			return SpeedLimitResult{}, err
		}
		if len(all) == 0 {
			return SpeedLimitResult{}, errors.New("no enabled download clients available for current Workspace Profile")
		}
		targets = all
	}

	results := make([]ClientSpeedLimit, 0, len(targets))
	for _, c := range targets {
		switch c.Kind {
		case ClientKindVibarrTorrent:
			cfg := s.TorrentSettings(ctx)
			cfg.DownloadLimitKBps = int(min(in.LimitKBps, 10_000_000))
			if _, err := s.SaveTorrentSettings(ctx, cfg); err != nil {
				results = append(results, ClientSpeedLimit{
					ClientID: c.ID, ClientName: c.Name, Kind: c.Kind, Protocol: clientProtocol(c.Kind), Error: RedactError(err),
				})
				continue
			}
		case ClientKindVibarrUsenet:
			if s.native != nil {
				s.native.SetSpeedLimitBps(limitBps)
			}
		}
		results = append(results, s.readClientSpeedLimit(ctx, c))
	}

	okCount := 0
	var errs []string
	for _, r := range results {
		if r.Error == "" {
			okCount++
		} else {
			errs = append(errs, fmt.Sprintf("%s: %s", r.ClientName, r.Error))
		}
	}
	if okCount == 0 {
		return SpeedLimitResult{}, errors.New(strings.Join(errs, "; "))
	}

	label := "Unlimited"
	if in.LimitKBps > 0 {
		if in.LimitKBps >= 1024 && in.LimitKBps%1024 == 0 {
			label = fmt.Sprintf("%d MB/s", in.LimitKBps/1024)
		} else {
			label = fmt.Sprintf("%d KB/s", in.LimitKBps)
		}
	}
	detail := fmt.Sprintf("Download speed limit set to %s on %d client(s)", label, okCount)
	if len(errs) > 0 {
		detail += " (partial errors: " + strings.Join(errs, "; ") + ")"
	}
	return SpeedLimitResult{
		OK:        true,
		LimitKBps: in.LimitKBps,
		LimitBps:  limitBps,
		Clients:   results,
		Detail:    detail,
	}, nil
}
