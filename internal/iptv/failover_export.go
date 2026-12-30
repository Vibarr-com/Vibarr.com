package iptv

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	ExportTokenPrefix = "vbr_iptv_"
	sourceCooldownTTL = 2 * time.Minute
)

// errSourceRefused is a provider turning the connection down (its connection limit, or the login),
// which says nothing about whether the source itself works.
var errSourceRefused = errors.New("provider refused the connection")

type LogicalSource struct {
	ChannelID     int64  `json:"channel_id"`
	ChannelName   string `json:"channel_name"`
	PlaylistID    int64  `json:"playlist_id"`
	PlaylistName  string `json:"playlist_name"`
	Priority      int    `json:"priority"`
	CooldownUntil string `json:"cooldown_until,omitempty"`
}

type LogicalChannel struct {
	ID            int64           `json:"id"`
	Name          string          `json:"name"`
	ChannelNumber int             `json:"channel_number"`
	GroupTitle    string          `json:"group_title"`
	TvgID         string          `json:"tvg_id"`
	LogoURL       string          `json:"logo_url"`
	Enabled       bool            `json:"enabled"`
	KidSafe       bool            `json:"kid_safe"`
	Sources       []LogicalSource `json:"sources"`
	CreatedAt     string          `json:"created_at"`
	UpdatedAt     string          `json:"updated_at"`
}

type CreateLogicalInput struct {
	Name          string  `json:"name"`
	ChannelNumber int     `json:"channel_number"`
	GroupTitle    string  `json:"group_title"`
	TvgID         string  `json:"tvg_id"`
	LogoURL       string  `json:"logo_url"`
	KidSafe       bool    `json:"kid_safe"`
	SourceIDs     []int64 `json:"source_ids"`
}

type FailoverSuggestion struct {
	Key        string          `json:"key"`
	Name       string          `json:"name"`
	TvgID      string          `json:"tvg_id"`
	GroupTitle string          `json:"group_title"`
	Sources    []LogicalSource `json:"sources"`
}

type ExportToken struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	TokenPrefix string `json:"token_prefix"`
	LastUsedAt  string `json:"last_used_at,omitempty"`
	CreatedAt   string `json:"created_at"`
}

type CreatedExportToken struct {
	Token       ExportToken `json:"token"`
	RawToken    string      `json:"raw_token"`
	PlaylistURL string      `json:"playlist_url,omitempty"`
	GuideURL    string      `json:"guide_url,omitempty"`
}

func hashExportToken(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

func (s *Service) CreateLogicalChannel(ctx context.Context, in CreateLogicalInput) (LogicalChannel, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return LogicalChannel{}, inputErr("channel name is required")
	}
	if len(in.SourceIDs) == 0 {
		return LogicalChannel{}, inputErr("select at least one source channel")
	}
	if len(in.SourceIDs) > 10 {
		return LogicalChannel{}, inputErr("at most 10 failover sources may be linked to one logical channel")
	}
	seen := map[int64]bool{}
	ordered := make([]int64, 0, len(in.SourceIDs))
	for _, cid := range in.SourceIDs {
		if cid > 0 && !seen[cid] {
			seen[cid] = true
			ordered = append(ordered, cid)
		}
	}
	if len(ordered) == 0 {
		return LogicalChannel{}, inputErr("valid source channel IDs are required")
	}

	now := s.now().UTC().Format(tsFormat)
	var id int64
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO iptv_logical_channels (name, channel_number, group_title, tvg_id, logo_url, enabled, kid_safe, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?) RETURNING id`,
			name, in.ChannelNumber, strings.TrimSpace(in.GroupTitle), strings.TrimSpace(in.TvgID),
			strings.TrimSpace(in.LogoURL), boolInt(in.KidSafe), now, now,
		).Scan(&id); err != nil {
			return err
		}
		for i, cid := range ordered {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO iptv_logical_sources (logical_channel_id, channel_id, priority, cooldown_until) VALUES (?, ?, ?, '')",
				id, cid, i+1,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return LogicalChannel{}, err
	}
	return s.GetLogicalChannel(ctx, id)
}

func (s *Service) GetLogicalChannel(ctx context.Context, id int64) (LogicalChannel, error) {
	var lc LogicalChannel
	var en, ks int
	err := s.db.ReadMain().QueryRowContext(ctx,
		`SELECT id, name, channel_number, group_title, tvg_id, logo_url, enabled, kid_safe, created_at, updated_at
		 FROM iptv_logical_channels WHERE id = ?`, id,
	).Scan(&lc.ID, &lc.Name, &lc.ChannelNumber, &lc.GroupTitle, &lc.TvgID, &lc.LogoURL, &en, &ks, &lc.CreatedAt, &lc.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return LogicalChannel{}, ErrNotFound
	}
	if err != nil {
		return LogicalChannel{}, err
	}
	lc.Enabled = en != 0
	lc.KidSafe = ks != 0
	sources, err := s.loadLogicalSources(ctx, lc.ID)
	if err != nil {
		return LogicalChannel{}, err
	}
	lc.Sources = sources
	return lc, nil
}

func (s *Service) loadLogicalSources(ctx context.Context, logicalID int64) ([]LogicalSource, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx,
		`SELECT ls.channel_id, c.name, c.playlist_id, COALESCE(p.name, ''), ls.priority, ls.cooldown_until
		 FROM iptv_logical_sources ls
		 INNER JOIN iptv_channels c ON c.id = ls.channel_id
		 LEFT JOIN iptv_playlists p ON p.id = c.playlist_id
		 WHERE ls.logical_channel_id = ? AND c.enabled = 1 AND c.missing_since = ''
		 ORDER BY ls.priority ASC, ls.channel_id ASC`, logicalID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LogicalSource{}
	for rows.Next() {
		var src LogicalSource
		if err := rows.Scan(&src.ChannelID, &src.ChannelName, &src.PlaylistID, &src.PlaylistName, &src.Priority, &src.CooldownUntil); err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

func (s *Service) ListLogicalChannels(ctx context.Context, kidsOnly bool) ([]LogicalChannel, error) {
	q := `SELECT id, name, channel_number, group_title, tvg_id, logo_url, enabled, kid_safe, created_at, updated_at
	      FROM iptv_logical_channels WHERE enabled = 1`
	if kidsOnly {
		q += " AND kid_safe = 1"
	}
	q += " ORDER BY CASE WHEN channel_number > 0 THEN channel_number ELSE 999999 END ASC, name ASC"
	rows, err := s.db.ReadMain().QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LogicalChannel{}
	for rows.Next() {
		var lc LogicalChannel
		var en, ks int
		if err := rows.Scan(&lc.ID, &lc.Name, &lc.ChannelNumber, &lc.GroupTitle, &lc.TvgID, &lc.LogoURL, &en, &ks, &lc.CreatedAt, &lc.UpdatedAt); err != nil {
			return nil, err
		}
		lc.Enabled = en != 0
		lc.KidSafe = ks != 0
		out = append(out, lc)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		srcs, err := s.loadLogicalSources(ctx, out[i].ID)
		if err == nil {
			out[i].Sources = srcs
		}
	}
	return out, nil
}

func (s *Service) DeleteLogicalChannel(ctx context.Context, id int64) error {
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM iptv_logical_channels WHERE id = ?", id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// SuggestFailoverGroups detects duplicate enabled channels sharing the same normalized tvg_id across sources.
func (s *Service) SuggestFailoverGroups(ctx context.Context) ([]FailoverSuggestion, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx,
		`SELECT c.id, c.name, c.tvg_id, c.group_title, c.playlist_id, COALESCE(p.name, '')
		 FROM iptv_channels c
		 LEFT JOIN iptv_playlists p ON p.id = c.playlist_id
		 WHERE c.enabled = 1 AND c.missing_since = '' AND TRIM(c.tvg_id) != ''
		 ORDER BY LOWER(TRIM(c.tvg_id)) ASC, c.id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	groups := map[string]*FailoverSuggestion{}
	var order []string
	for rows.Next() {
		var cid, pid int64
		var name, tvgID, grp, pname string
		if err := rows.Scan(&cid, &name, &tvgID, &grp, &pid, &pname); err != nil {
			return nil, err
		}
		key := strings.ToLower(strings.TrimSpace(tvgID))
		g, ok := groups[key]
		if !ok {
			g = &FailoverSuggestion{Key: key, Name: name, TvgID: strings.TrimSpace(tvgID), GroupTitle: grp}
			groups[key] = g
			order = append(order, key)
		}
		g.Sources = append(g.Sources, LogicalSource{
			ChannelID:    cid,
			ChannelName:  name,
			PlaylistID:   pid,
			PlaylistName: pname,
			Priority:     len(g.Sources) + 1,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []FailoverSuggestion{}
	for _, k := range order {
		if g := groups[k]; len(g.Sources) >= 2 {
			out = append(out, *g)
			if len(out) >= 50 {
				break
			}
		}
	}
	return out, nil
}

// ResolveLogicalStreamTarget probes failover sources in priority order (skipping cooled-down sources first)
// BEFORE response headers are committed, marking failed upstream sources with a temporary 2-minute cooldown.
// A source whose provider refused the connection is passed over for this start only.
func (s *Service) ResolveLogicalStreamTarget(ctx context.Context, logicalID int64, kidsOnly bool) (StreamTarget, error) {
	return s.resolveLogicalStreamTarget(ctx, logicalID, kidsOnly, true)
}

// ResolveLogicalStreamTargetNoProbe returns the highest-priority non-cooled-down source without an extra
// upstream probe; used for already-signed HLS segment requests (?seg=...).
func (s *Service) ResolveLogicalStreamTargetNoProbe(ctx context.Context, logicalID int64, kidsOnly bool) (StreamTarget, error) {
	return s.resolveLogicalStreamTarget(ctx, logicalID, kidsOnly, false)
}

func (s *Service) resolveLogicalStreamTarget(ctx context.Context, logicalID int64, kidsOnly bool, probe bool) (StreamTarget, error) {
	lc, err := s.GetLogicalChannel(ctx, logicalID)
	if err != nil {
		return StreamTarget{}, err
	}
	if !lc.Enabled || (kidsOnly && !lc.KidSafe) {
		return StreamTarget{}, ErrNotFound
	}
	if len(lc.Sources) == 0 {
		return StreamTarget{}, errors.New("logical channel has no active sources")
	}

	now := s.now().UTC()
	nowStr := now.Format(tsFormat)
	var ready, cooling []LogicalSource
	for _, src := range lc.Sources {
		if src.CooldownUntil != "" && src.CooldownUntil > nowStr {
			cooling = append(cooling, src)
		} else {
			ready = append(ready, src)
		}
	}
	candidates := append(ready, cooling...)

	var lastErr error
	for _, src := range candidates {
		target, gerr := s.GetChannelForStream(ctx, src.ChannelID, false)
		if gerr != nil {
			lastErr = gerr
			continue
		}
		if !probe || len(candidates) == 1 {
			return target, nil
		}
		if perr := s.probeUpstreamStream(ctx, target); perr == nil {
			return target, nil
		} else {
			lastErr = perr
			if errors.Is(perr, errSourceRefused) {
				continue
			}
			coolUntil := now.Add(sourceCooldownTTL).Format(tsFormat)
			_ = s.db.WriteMain(ctx, func(tx *sql.Tx) error {
				_, e := tx.ExecContext(ctx,
					"UPDATE iptv_logical_sources SET cooldown_until = ? WHERE logical_channel_id = ? AND channel_id = ?",
					coolUntil, logicalID, src.ChannelID,
				)
				return e
			})
		}
	}
	if lastErr != nil {
		return StreamTarget{}, lastErr
	}
	return StreamTarget{}, errors.New("all failover sources failed")
}

func (s *Service) probeUpstreamStream(ctx context.Context, target StreamTarget) error {
	if _, err := ValidateURL(target.URL); err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(withStreamGuardForTarget(ctx, target.URL, target.PublicOrigin), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, target.URL, nil)
	if err != nil {
		return err
	}
	if err := checkStreamTarget(probeCtx, req.URL); err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := s.streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return fmt.Errorf("%w: upstream HTTP %d", errSourceRefused, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("upstream HTTP %d", resp.StatusCode)
	}
	// Peek up to 256 bytes to reject HTML error pages returned with HTTP 200.
	buf := make([]byte, 256)
	n, _ := io.ReadAtLeast(resp.Body, buf, 1)
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if n > 0 && strings.Contains(ct, "text/html") {
		return errors.New("upstream returned HTML error page")
	}
	return nil
}

// CreateExportToken mints a revocable token for cleaned M3U & XMLTV exports (shown once).
func (s *Service) CreateExportToken(ctx context.Context, name string) (CreatedExportToken, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "External Player"
	}
	if r := []rune(name); len(r) > 64 {
		name = string(r[:64])
	}
	var prefixBuf [4]byte
	var secretBuf [24]byte
	if _, err := rand.Read(prefixBuf[:]); err != nil {
		return CreatedExportToken{}, err
	}
	if _, err := rand.Read(secretBuf[:]); err != nil {
		return CreatedExportToken{}, err
	}
	prefix := hex.EncodeToString(prefixBuf[:])
	raw := ExportTokenPrefix + prefix + "_" + base64.RawURLEncoding.EncodeToString(secretBuf[:])
	now := s.now().UTC().Format(tsFormat)

	var id int64
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			"INSERT INTO iptv_export_tokens (name, token_prefix, token_hash, created_at) VALUES (?, ?, ?, ?) RETURNING id",
			name, prefix, hashExportToken(raw), now,
		).Scan(&id)
	}); err != nil {
		return CreatedExportToken{}, err
	}
	return CreatedExportToken{
		Token: ExportToken{
			ID:          id,
			Name:        name,
			TokenPrefix: prefix,
			CreatedAt:   now,
		},
		RawToken: raw,
	}, nil
}

func (s *Service) ListExportTokens(ctx context.Context) ([]ExportToken, error) {
	rows, err := s.db.ReadMain().QueryContext(ctx,
		"SELECT id, name, token_prefix, last_used_at, created_at FROM iptv_export_tokens WHERE revoked_at = '' ORDER BY id DESC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExportToken{}
	for rows.Next() {
		var tk ExportToken
		if err := rows.Scan(&tk.ID, &tk.Name, &tk.TokenPrefix, &tk.LastUsedAt, &tk.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, tk)
	}
	return out, rows.Err()
}

func (s *Service) RevokeExportToken(ctx context.Context, id int64) error {
	now := s.now().UTC().Format(tsFormat)
	return s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE iptv_export_tokens SET revoked_at = ? WHERE id = ? AND revoked_at = ''", now, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Service) VerifyExportToken(ctx context.Context, raw string) (int64, error) {
	tok := strings.TrimSpace(raw)
	if !strings.HasPrefix(tok, ExportTokenPrefix) || len(tok) > 128 {
		return 0, errors.New("invalid export token")
	}
	wantHash := hashExportToken(tok)
	var id int64
	var storedHash string
	err := s.db.ReadMain().QueryRowContext(ctx,
		"SELECT id, token_hash FROM iptv_export_tokens WHERE token_hash = ? AND revoked_at = ''",
		wantHash,
	).Scan(&id, &storedHash)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errors.New("invalid or revoked export token")
	}
	if err != nil {
		return 0, err
	}
	if subtle.ConstantTimeCompare([]byte(storedHash), []byte(wantHash)) != 1 {
		return 0, errors.New("invalid export token")
	}
	return id, nil
}

func sanitizeM3UAttr(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, `"`, "'")
	return strings.TrimSpace(s)
}

// ExportCleanedM3U emits a cleaned M3U lineup pointing exclusively at Vibarr's own proxy endpoints
// (never exposing upstream provider URLs or credentials).
func (s *Service) ExportCleanedM3U(ctx context.Context, baseURL, rawToken string) (string, error) {
	base := strings.TrimRight(sanitizeM3UAttr(baseURL), "/")
	qTok := url.QueryEscape(strings.TrimSpace(rawToken))

	var b strings.Builder
	b.WriteString("#EXTM3U\n")

	// 1. Logical multi-source failover channels first; track covered raw channel IDs so we don't duplicate.
	covered := map[int64]bool{}
	logical, err := s.ListLogicalChannels(ctx, false)
	if err != nil {
		return "", err
	}
	for _, lc := range logical {
		if len(lc.Sources) == 0 {
			continue
		}
		for _, src := range lc.Sources {
			covered[src.ChannelID] = true
		}
		chno := ""
		if lc.ChannelNumber > 0 {
			chno = fmt.Sprintf(` tvg-chno="%d"`, lc.ChannelNumber)
		}
		fmt.Fprintf(&b, `#EXTINF:-1 tvg-id="%s" tvg-name="%s" group-title="%s"%s,%s`+"\n",
			sanitizeM3UAttr(lc.TvgID), sanitizeM3UAttr(lc.Name), sanitizeM3UAttr(lc.GroupTitle), chno, sanitizeM3UAttr(lc.Name))
		fmt.Fprintf(&b, "%s/api/v1/iptv/export/stream/logical/%d?token=%s\n", base, lc.ID, qTok)
	}

	// 2. Remaining enabled channels not already grouped into a logical channel.
	rows, err := s.db.ReadMain().QueryContext(ctx,
		`SELECT c.id, c.name, c.tvg_id, c.group_title, c.number
		 FROM iptv_channels c JOIN iptv_playlists p ON p.id = c.playlist_id AND p.enabled = 1
		 WHERE c.enabled = 1 AND c.missing_since = ''
		 ORDER BY c.is_favorite DESC, c.playlist_id, c.sort_order, c.id`,
	)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int64
		var name, tvgID, grp, num string
		if err := rows.Scan(&cid, &name, &tvgID, &grp, &num); err != nil {
			return "", err
		}
		if covered[cid] {
			continue
		}
		chno := ""
		if nClean := sanitizeM3UAttr(num); nClean != "" {
			chno = fmt.Sprintf(` tvg-chno="%s"`, nClean)
		}
		fmt.Fprintf(&b, `#EXTINF:-1 tvg-id="%s" tvg-name="%s" group-title="%s"%s,%s`+"\n",
			sanitizeM3UAttr(tvgID), sanitizeM3UAttr(name), sanitizeM3UAttr(grp), chno, sanitizeM3UAttr(name))
		fmt.Fprintf(&b, "%s/api/v1/iptv/export/stream/channel/%d?token=%s\n", base, cid, qTok)
	}
	return b.String(), rows.Err()
}

type xmlTVDoc struct {
	XMLName    xml.Name         `xml:"tv"`
	Generator  string           `xml:"generator-info-name,attr"`
	Channels   []xmlTVChannel   `xml:"channel"`
	Programmes []xmlTVProgramme `xml:"programme"`
}

type xmlTVChannel struct {
	ID          string `xml:"id,attr"`
	DisplayName string `xml:"display-name"`
}

type xmlTVProgramme struct {
	Start   string `xml:"start,attr"`
	Stop    string `xml:"stop,attr"`
	Channel string `xml:"channel,attr"`
	Title   string `xml:"title"`
	Sub     string `xml:"sub-title,omitempty"`
	Desc    string `xml:"desc,omitempty"`
}

func formatXMLTVTime(utcISO string) string {
	t, err := time.Parse(tsFormat, strings.TrimSpace(utcISO))
	if err != nil {
		t, err = time.Parse(time.RFC3339, strings.TrimSpace(utcISO))
		if err != nil {
			return ""
		}
	}
	return t.UTC().Format("20060102150405 +0000")
}

// ExportCleanedXMLTV builds a cleaned XMLTV guide for active channels using cached EPG programmes.
func (s *Service) ExportCleanedXMLTV(ctx context.Context) ([]byte, error) {
	doc := xmlTVDoc{Generator: "Vibarr"}
	seenCh := map[string]bool{}
	var tvgIDs []string

	logical, err := s.ListLogicalChannels(ctx, false)
	if err != nil {
		return nil, err
	}
	for _, lc := range logical {
		tid := strings.TrimSpace(lc.TvgID)
		if tid == "" || seenCh[tid] {
			continue
		}
		seenCh[tid] = true
		tvgIDs = append(tvgIDs, tid)
		doc.Channels = append(doc.Channels, xmlTVChannel{ID: tid, DisplayName: lc.Name})
	}
	chRows, err := s.db.ReadMain().QueryContext(ctx,
		`SELECT c.name, c.tvg_id
		 FROM iptv_channels c JOIN iptv_playlists p ON p.id = c.playlist_id AND p.enabled = 1
		 WHERE c.enabled = 1 AND c.missing_since = '' AND TRIM(c.tvg_id) != ''
		 ORDER BY c.is_favorite DESC, c.playlist_id, c.sort_order, c.id`,
	)
	if err != nil {
		return nil, err
	}
	for chRows.Next() {
		var name, tid string
		if chRows.Scan(&name, &tid) == nil {
			tid = strings.TrimSpace(tid)
			if tid != "" && !seenCh[tid] {
				seenCh[tid] = true
				tvgIDs = append(tvgIDs, tid)
				doc.Channels = append(doc.Channels, xmlTVChannel{ID: tid, DisplayName: name})
			}
		}
	}
	err = chRows.Err()
	_ = chRows.Close()
	if err != nil {
		return nil, err
	}

	if s.db.Cache != nil && len(tvgIDs) > 0 {
		// The guide is built in memory: room for the next programmes of every channel, within a bound.
		maxExportProgrammes := max(10000, min(10*len(tvgIDs), 100000))
		const tvgBatchSize = 200
		now := s.now().UTC()
		winStart := now.Add(-2 * time.Hour).Format(tsFormat)
		winEnd := now.Add(48 * time.Hour).Format(tsFormat)
		for start := 0; start < len(tvgIDs) && len(doc.Programmes) < maxExportProgrammes; start += tvgBatchSize {
			end := start + tvgBatchSize
			if end > len(tvgIDs) {
				end = len(tvgIDs)
			}
			batch := tvgIDs[start:end]
			remaining := maxExportProgrammes - len(doc.Programmes)
			// Every channel gets an equal share of what is left, soonest programmes first, so the
			// cap shortens each guide instead of leaving the later channels with none.
			perChannel := max(remaining/(len(tvgIDs)-start), 1)
			placeholders := strings.Repeat("?,", len(batch))
			placeholders = placeholders[:len(placeholders)-1]
			// Programmes that are already over count last, so a short share goes to what is on now and next.
			args := make([]any, 0, len(batch)+5)
			args = append(args, now.Format(tsFormat))
			for _, id := range batch {
				args = append(args, id)
			}
			args = append(args, winStart, winEnd, perChannel, remaining)
			rows, err := s.db.Cache.QueryContext(ctx,
				`SELECT channel_tvg_id, title, subtitle, description, start_utc, end_utc FROM (
				   SELECT channel_tvg_id, title, subtitle, description, start_utc, end_utc,
				          ROW_NUMBER() OVER (PARTITION BY channel_tvg_id ORDER BY (end_utc < ?) ASC, start_utc ASC) AS rn
				   FROM iptv_epg_programs
				   WHERE channel_tvg_id IN (`+placeholders+`) AND end_utc >= ? AND start_utc <= ?
				 ) WHERE rn <= ?
				 ORDER BY channel_tvg_id ASC, start_utc ASC LIMIT ?`,
				args...,
			)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var chID, title, sub, desc, st, en string
				if rows.Scan(&chID, &title, &sub, &desc, &st, &en) == nil {
					chID = strings.TrimSpace(chID)
					if !seenCh[chID] {
						continue
					}
					xStart, xStop := formatXMLTVTime(st), formatXMLTVTime(en)
					if xStart == "" || xStop == "" {
						continue
					}
					doc.Programmes = append(doc.Programmes, xmlTVProgramme{
						Start:   xStart,
						Stop:    xStop,
						Channel: chID,
						Title:   title,
						Sub:     sub,
						Desc:    desc,
					})
				}
			}
			err = rows.Err()
			_ = rows.Close()
			if err != nil {
				return nil, err
			}
		}
	}

	raw, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), raw...), nil
}
