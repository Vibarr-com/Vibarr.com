package downloads

import (
	"context"
	"sort"
	"sync"

	"github.com/vibarr/vibarr/internal/nntp"
)

// ProviderScore is what one built-in Usenet server delivered since the program started. It holds
// no user name or password.
type ProviderScore struct {
	ClientID int64  `json:"client_id"`
	Name     string `json:"name"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	TLS      bool   `json:"tls"`
	Enabled  bool   `json:"enabled"`
	Backup   bool   `json:"backup"`
	nntp.StatsSnapshot
}

// providerStats keeps one counter set per configured server, shared by every job's pool.
type providerStats struct {
	mu   sync.Mutex
	byID map[int64]*nntp.Stats
}

// forServer returns the counters of a server, creating them on first use.
func (p *providerStats) forServer(id int64) *nntp.Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byID == nil {
		p.byID = map[int64]*nntp.Stats{}
	}
	st := p.byID[id]
	if st == nil {
		st = &nntp.Stats{}
		p.byID[id] = st
	}
	return st
}

// keepOnly forgets servers that are no longer configured, so the set stays as small as the list.
func (p *providerStats) keepOnly(ids map[int64]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id := range p.byID {
		if !ids[id] {
			delete(p.byID, id)
		}
	}
}

func (p *providerStats) snapshot(id int64) nntp.StatsSnapshot {
	p.mu.Lock()
	st := p.byID[id]
	p.mu.Unlock()
	return st.Snapshot()
}

// ProviderScorecard lists every configured built-in Usenet server with its counts.
func (s *Service) ProviderScorecard(ctx context.Context) ([]ProviderScore, error) {
	creds, err := s.listCreds(ctx)
	if err != nil {
		return nil, err
	}
	out := []ProviderScore{}
	ids := map[int64]bool{}
	for _, c := range creds {
		if c.Kind != ClientKindVibarrUsenet {
			continue
		}
		ids[c.ID] = true
		score := ProviderScore{ClientID: c.ID, Name: c.Name, Enabled: c.Enabled, Backup: c.isBackupProvider()}
		if cfg, perr := nntp.ParseServerURL(c.BaseURL); perr == nil {
			score.Host, score.Port, score.TLS = cfg.Host, cfg.Port, cfg.TLS
		}
		if s.native != nil {
			score.StatsSnapshot = s.native.providerStats.snapshot(c.ID)
		}
		out = append(out, score)
	}
	if s.native != nil {
		s.native.providerStats.keepOnly(ids)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ClientID < out[j].ClientID })
	return out, nil
}
