package downloads

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// PortSyncResult describes the outcome of applying the VPN's forwarded port to the built-in torrent engine.
type PortSyncResult struct {
	ClientID     int64  `json:"client_id"`
	ClientName   string `json:"client_name"`
	Port         int    `json:"port"`
	PreviousPort int    `json:"previous_port"`
	Updated      bool   `json:"updated"`
	Detail       string `json:"detail"`
}

// SyncTorrentPorts makes a validated forwarded VPN port (1024..65535) the peer port of Vibarr's
// built-in torrent engine. clientID 0 targets the enabled built-in torrent client; a non-zero
// clientID must name it.
func (s *Service) SyncTorrentPorts(ctx context.Context, clientID int64, port int) ([]PortSyncResult, error) {
	if port < 1024 || port > 65535 {
		return nil, errors.New("forwarded port must be between 1024 and 65535 (refusing to push port 0)")
	}
	var target clientCreds
	if clientID > 0 {
		c, err := s.getCreds(ctx, clientID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("download client %d not found", clientID)
			}
			return nil, err
		}
		if c.Kind != ClientKindVibarrTorrent {
			return nil, errors.New("forwarded port sync applies to Vibarr Built-In Torrent only")
		}
		target = c
	} else {
		all, err := s.listCreds(ctx)
		if err != nil {
			return nil, err
		}
		for _, c := range all {
			if c.Enabled && c.Kind == ClientKindVibarrTorrent {
				target = c
				break
			}
		}
		if target.ID == 0 {
			return nil, errors.New("Vibarr Built-In Torrent is not set up")
		}
	}

	cfg := s.TorrentSettings(ctx)
	res := PortSyncResult{ClientID: target.ID, ClientName: target.Name, Port: port, PreviousPort: cfg.ListenPort}
	if cfg.ListenPort == port {
		res.Detail = fmt.Sprintf("%s already listens on forwarded port %d", target.Name, port)
		return []PortSyncResult{res}, nil
	}
	cfg.ListenPort = port
	if _, err := s.SaveTorrentSettings(ctx, cfg); err != nil {
		return nil, fmt.Errorf("%s: %s", target.Name, RedactError(err))
	}
	res.Updated = true
	res.Detail = fmt.Sprintf("%s peer port changed from %d to forwarded port %d", target.Name, res.PreviousPort, port)
	return []PortSyncResult{res}, nil
}

// ListClientCategories returns the categories configured on enabled download clients so Queue
// Guard's Protected Categories picker can offer them as chips.
func (s *Service) ListClientCategories(ctx context.Context) []string {
	clients, err := s.listCreds(ctx)
	if err != nil {
		return []string{}
	}
	seen := map[string]bool{}
	for _, c := range clients {
		if cat := strings.TrimSpace(c.Category); c.Enabled && cat != "" && cat != "*" {
			seen[cat] = true
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
