package iptv

import (
	"context"
	"database/sql"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ── EPG sources ──────────────────────────────────────────────────────────────

// epgTimeOffsets returns the saved time offset (minutes) of every guide source that has one.
func (s *Service) epgTimeOffsets(ctx context.Context) (map[int64]int, error) {
	rows, err := s.db.Main.QueryContext(ctx, `SELECT id, time_offset_minutes FROM iptv_epg_sources WHERE time_offset_minutes != 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var minutes int
		if err := rows.Scan(&id, &minutes); err != nil {
			return nil, err
		}
		out[id] = minutes
	}
	return out, rows.Err()
}

func (s *Service) ListEPGSources(ctx context.Context) ([]EPGSource, error) {
	rows, err := s.listSources(ctx, epgKind)
	if err != nil {
		return nil, err
	}
	offsets, err := s.epgTimeOffsets(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]EPGSource, 0, len(rows))
	for _, r := range rows {
		src := epgFromRow(r)
		src.TimeOffsetMinutes = offsets[r.ID]
		out = append(out, src)
	}
	return out, nil
}

func (s *Service) GetEPGSource(ctx context.Context, id int64) (EPGSource, error) {
	r, err := s.getSource(ctx, epgKind, id)
	if err != nil {
		return epgFromRow(r), err
	}
	src := epgFromRow(r)
	offsets, err := s.epgTimeOffsets(ctx)
	src.TimeOffsetMinutes = offsets[id]
	return src, err
}

func (s *Service) CreateEPGSource(ctx context.Context, in SourceInput) (EPGSource, error) {
	r, err := s.createSource(ctx, epgKind, in)
	return epgFromRow(r), err
}

// UpdateEPGSource edits a guide source. The time offset takes effect at once; no re-sync is needed.
func (s *Service) UpdateEPGSource(ctx context.Context, id int64, p SourcePatch) (EPGSource, error) {
	if p.TimeOffsetMinutes != nil {
		if m := *p.TimeOffsetMinutes; m < -maxGuideShiftMinutes || m > maxGuideShiftMinutes {
			return EPGSource{}, inputErr("time_offset_minutes must be between %d and %d", -maxGuideShiftMinutes, maxGuideShiftMinutes)
		}
	}
	if _, err := s.updateSource(ctx, epgKind, id, p); err != nil {
		return EPGSource{}, err
	}
	return s.GetEPGSource(ctx, id)
}

func (s *Service) DeleteEPGSource(ctx context.Context, id int64) error {
	if err := s.deleteSource(ctx, epgKind, id); err != nil {
		return err
	}
	_ = s.db.WriteCache(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM iptv_epg_programs WHERE source_id = ?`, id)
		return err
	})
	return nil
}

// SyncEPG fetches/reads the XMLTV guide and replaces this source's programs for [now-2h, now+48h].
func (s *Service) SyncEPG(ctx context.Context, id int64) (SyncResult, error) {
	mu := s.lockFor("epg:" + strconv.FormatInt(id, 10))
	if !mu.TryLock() {
		return SyncResult{}, ErrSyncInProgress
	}
	defer s.forgetIfDeleted(ctx, epgKind, id)
	defer mu.Unlock()

	row, err := s.getSource(ctx, epgKind, id)
	if err != nil {
		return SyncResult{}, err
	}
	rc, _, err := s.openSource(ctx, epgKind, row, nil)
	if err != nil {
		s.recordSyncError(ctx, epgKind, id, err.Error())
		return SyncResult{}, &SyncError{Msg: err.Error()}
	}
	progCap := s.epgProgramCap
	if progCap <= 0 {
		progCap = maxXMLTVPrograms
	}
	progs, err := parseXMLTVForLineup(rc, s.now(), MaxEPGBytes, progCap, s.lineupFilter(ctx))
	_ = rc.Close()
	if err != nil {
		msg := "parse guide: " + redactErr(row.URL, err)
		s.recordSyncError(ctx, epgKind, id, msg)
		return SyncResult{}, &SyncError{Msg: msg}
	}
	if len(progs) == 0 && row.Count > 0 {
		// An empty reply (provider outage, expired plan) must not blank a guide that still has listings.
		msg := "the guide file has no current programs, so the saved guide was kept"
		s.recordSyncError(ctx, epgKind, id, msg)
		return SyncResult{}, &SyncError{Msg: msg}
	}
	now := nowStamp(s.now())
	res := SyncResult{ID: id}
	// Replace this source's programs inside cache.db using a new generation so vibarr.db is never
	// locked during large XMLTV imports and readers never observe a half-written guide.
	err = s.db.WriteCache(ctx, func(tx *sql.Tx) error {
		var maxGen int64
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(generation), 0) FROM iptv_epg_programs WHERE source_id = ?`, id).Scan(&maxGen)
		nextGen := maxGen + 1
		if len(progs) > 0 {
			const epgBatchSize = 100
			var fullStmt *sql.Stmt
			if len(progs) >= epgBatchSize {
				fullStmt, err = tx.PrepareContext(ctx, buildMultiInsertSQL(
					`INSERT INTO iptv_epg_programs (source_id, generation, channel_tvg_id, channel_name, title, subtitle, description, category, start_utc, end_utc) VALUES `,
					`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					epgBatchSize,
				))
				if err != nil {
					return err
				}
				defer fullStmt.Close()
			}
			args := make([]any, 0, epgBatchSize*10)
			for start := 0; start < len(progs); start += epgBatchSize {
				end := start + epgBatchSize
				if end > len(progs) {
					end = len(progs)
				}
				chunk := progs[start:end]
				args = args[:0]
				for _, p := range chunk {
					args = append(args, id, nextGen, truncate(p.ChannelID, 300), truncate(p.ChannelName, 300), truncate(p.Title, 500),
						truncate(p.Subtitle, 500), truncate(p.Description, 4000), truncate(p.Category, 200), nowStamp(p.Start), nowStamp(p.End))
				}
				if len(chunk) == epgBatchSize && fullStmt != nil {
					if _, err := fullStmt.ExecContext(ctx, args...); err != nil {
						return err
					}
				} else {
					q := buildMultiInsertSQL(
						`INSERT INTO iptv_epg_programs (source_id, generation, channel_tvg_id, channel_name, title, subtitle, description, category, start_utc, end_utc) VALUES `,
						`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
						len(chunk),
					)
					if _, err := tx.ExecContext(ctx, q, args...); err != nil {
						return err
					}
				}
			}
		}
		del, err := tx.ExecContext(ctx, `DELETE FROM iptv_epg_programs WHERE source_id = ? AND generation < ?`, id, nextGen)
		if err != nil {
			return err
		}
		if n, err := del.RowsAffected(); err == nil {
			res.Removed = int(n)
		}
		res.Added = len(progs)
		res.Count = len(progs)
		return nil
	})
	parsed := len(progs)
	progs = nil // let the parsed guide be collected before releasing memory
	releaseBurstMemory(parsed)
	if err != nil {
		return SyncResult{}, err
	}
	gone := false
	if err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		upd, err := tx.ExecContext(ctx, `UPDATE iptv_epg_sources SET last_synced_at = ?, last_error = '', program_count = ?, updated_at = ? WHERE id = ?`, now, res.Count, now, id)
		if err != nil {
			return err
		}
		n, err := upd.RowsAffected()
		gone = err == nil && n == 0
		return nil
	}); err != nil {
		return SyncResult{}, err
	}
	if gone {
		// The guide was deleted while it was syncing; its listings must not outlive it.
		cleanupCtx := context.WithoutCancel(ctx)
		_ = s.db.WriteCache(cleanupCtx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(cleanupCtx, `DELETE FROM iptv_epg_programs WHERE source_id = ?`, id)
			return err
		})
		return SyncResult{}, ErrNotFound
	}
	res.SyncedAt = now
	return res, nil
}

// ── Channels & guide ─────────────────────────────────────────────────────────

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func channelFilterWhere(f ChannelFilter, onlyID int64) (string, []any) {
	where := `WHERE c.missing_since = ''`
	var args []any
	if onlyID > 0 {
		where += ` AND c.id = ?`
		args = append(args, onlyID)
	}
	if !f.IncludeDisabled || f.KidsOnly {
		where += ` AND c.enabled = 1 AND p.enabled = 1`
	}
	if f.KidsOnly {
		where += ` AND c.kid_safe = 1`
	}
	if f.FavoritesOnly {
		where += ` AND c.is_favorite = 1`
	}
	if f.PlaylistID > 0 {
		where += ` AND c.playlist_id = ?`
		args = append(args, f.PlaylistID)
	}
	if g := strings.TrimSpace(f.Group); g != "" {
		where += ` AND c.group_title = ? COLLATE NOCASE`
		args = append(args, g)
	}
	if qs := strings.TrimSpace(f.Query); qs != "" {
		like := "%" + escapeLike(qs) + "%"
		where += ` AND (c.name LIKE ? ESCAPE '\' OR c.group_title LIKE ? ESCAPE '\' OR c.tvg_id LIKE ? ESCAPE '\' OR c.number = ?)`
		args = append(args, like, like, like, qs)
	}
	return where, args
}

// CountChannels returns the total number of channels matching f (ignoring Limit/Offset).
func (s *Service) CountChannels(ctx context.Context, f ChannelFilter) (int, error) {
	where, args := channelFilterWhere(f, 0)
	var total int
	err := s.db.Main.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM iptv_channels c JOIN iptv_playlists p ON p.id = c.playlist_id `+where,
		args...,
	).Scan(&total)
	return total, err
}

func (s *Service) queryChannels(ctx context.Context, f ChannelFilter, onlyID int64) ([]Channel, error) {
	needStreamURL := f.ShowSource || onlyID > 0
	urlCol := `''`
	if needStreamURL {
		urlCol = `c.stream_url`
	}
	where, args := channelFilterWhere(f, onlyID)
	q := `SELECT c.id, c.playlist_id, c.tvg_id, c.name, c.number, c.group_title, c.logo_url, ` + urlCol + `, c.enabled, c.kid_safe, c.is_favorite, c.sort_order, c.updated_at, c.guide_shift_minutes
	      FROM iptv_channels c JOIN iptv_playlists p ON p.id = c.playlist_id ` + where +
		` ORDER BY c.is_favorite DESC, c.playlist_id, c.sort_order, c.id`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
		if f.Offset > 0 {
			q += ` OFFSET ?`
			args = append(args, f.Offset)
		}
	} else if f.Offset > 0 {
		q += ` LIMIT -1 OFFSET ?`
		args = append(args, f.Offset)
	}
	rows, err := s.db.Main.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Channel{}
	for rows.Next() {
		var c Channel
		var en, kid, fav, shift int
		if err := rows.Scan(&c.ID, &c.PlaylistID, &c.TvgID, &c.Name, &c.Number, &c.GroupTitle, &c.LogoURL, &c.streamURL, &en, &kid, &fav, &c.SortOrder, &c.UpdatedAt, &shift); err != nil {
			return nil, err
		}
		c.guideShift = time.Duration(shift) * time.Minute
		if needStreamURL {
			c.streamURL = s.db.MustDecryptSecret("iptv.stream_url", c.streamURL)
		}
		c.Enabled, c.KidSafe, c.IsFavorite = en != 0, kid != 0, fav != 0
		c.StreamPath = "/api/v1/player/iptv/stream/" + strconv.FormatInt(c.ID, 10)
		if f.ShowSource {
			c.RedactedURL = RedactURL(c.streamURL)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// lineupFilter returns a test for guide channels that match a playlist channel. It reads the lineup
// only when first asked (a guide over the listing cap) and keeps everything when there is no lineup.
func (s *Service) lineupFilter(ctx context.Context) func(channelID, name string) bool {
	var (
		loaded  bool
		matcher *channelMatcher
	)
	return func(channelID, name string) bool {
		if !loaded {
			loaded = true
			rows, err := s.db.Main.QueryContext(ctx, `SELECT tvg_id, name FROM iptv_channels`)
			if err == nil {
				var chans []Channel
				for rows.Next() {
					var c Channel
					if rows.Scan(&c.TvgID, &c.Name) == nil {
						chans = append(chans, c)
					}
				}
				if rows.Err() == nil && len(chans) > 0 {
					matcher = newChannelMatcher(chans)
				}
				_ = rows.Close()
			}
		}
		if matcher == nil {
			return true
		}
		_, _, _, ok := matcher.wants(channelID, name)
		return ok
	}
}

// buildMultiInsertSQL constructs a batched multi-row INSERT statement with `rows` value tuples.
func buildMultiInsertSQL(prefix, tuple string, rows int) string {
	var b strings.Builder
	b.Grow(len(prefix) + rows*(len(tuple)+1))
	b.WriteString(prefix)
	for i := 0; i < rows; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(tuple)
	}
	return b.String()
}

// programIndex maps channel identifiers to guide programs.
type programIndex struct {
	byID   map[string][]*Program
	byNorm map[string][]*Program
}

type channelMatcher struct {
	ids   map[string]struct{}
	norms map[string]struct{}
}

func newChannelMatcher(chans []Channel) *channelMatcher {
	m := &channelMatcher{
		ids:   make(map[string]struct{}, len(chans)),
		norms: make(map[string]struct{}, len(chans)),
	}
	for _, c := range chans {
		if id := strings.ToLower(strings.TrimSpace(c.TvgID)); id != "" {
			m.ids[id] = struct{}{}
			if n := NormalizeChannelName(c.TvgID); n != "" {
				m.norms[n] = struct{}{}
			}
		}
		if n := NormalizeChannelName(c.Name); n != "" {
			m.norms[n] = struct{}{}
		}
	}
	return m
}

func (m *channelMatcher) wants(tvgID, chName string) (idLow, normID, normName string, ok bool) {
	idLow = strings.ToLower(strings.TrimSpace(tvgID))
	normID = NormalizeChannelName(tvgID)
	normName = NormalizeChannelName(chName)
	if m == nil {
		return idLow, normID, normName, true
	}
	if idLow != "" {
		if _, hit := m.ids[idLow]; hit {
			return idLow, normID, normName, true
		}
	}
	if normID != "" {
		if _, hit := m.norms[normID]; hit {
			return idLow, normID, normName, true
		}
	}
	if normName != "" {
		if _, hit := m.norms[normName]; hit {
			return idLow, normID, normName, true
		}
	}
	return idLow, normID, normName, false
}

// loadPrograms indexes EPG programs overlapping [from, to]. When matcher is non-nil,
// programs for channels outside the requested set are discarded without allocating heap structs;
// when includeDesc is false (channel-list On Now / Up Next), 4 KB description blobs are omitted.
// Programme times are moved by their guide source's time offset here; chans widen the search window by
// their own tvg-shift, which shiftedPrograms then applies per channel.
func (s *Service) loadPrograms(ctx context.Context, from, to time.Time, chans []Channel, matcher *channelMatcher, includeDesc bool) (*programIndex, error) {
	descExpr := `''`
	if includeDesc {
		descExpr = `p.description`
	}
	var slack time.Duration
	for _, c := range chans {
		slack = max(slack, c.guideShift.Abs())
	}
	enabledOffsets, maxOffset, err := s.enabledEPGSourceOffsets(ctx)
	if err != nil {
		return nil, err
	}
	idx := &programIndex{byID: map[string][]*Program{}, byNorm: map[string][]*Program{}}
	if len(enabledOffsets) == 0 || s.db.Cache == nil {
		return idx, nil
	}
	sourceIDs := make([]any, 0, len(enabledOffsets))
	for id := range enabledOffsets {
		sourceIDs = append(sourceIDs, id)
	}
	sourceIn := `(?` + strings.Repeat(",?", len(sourceIDs)-1) + `)`

	slack += time.Duration(maxOffset) * time.Minute
	lo, hi := nowStamp(from.Add(-slack)), nowStamp(to.Add(slack))
	cols := `p.source_id, p.channel_tvg_id, p.channel_name, p.title, p.subtitle, ` + descExpr + `, p.category, p.start_utc, p.end_utc`
	add := func(r programRow) {
		idLow, normID, normName, ok := matcher.wants(r.tvgID, r.chName)
		if !ok {
			return
		}
		p := &Program{
			sourceID:     r.sourceID,
			ChannelTvgID: r.tvgID,
			ChannelName:  r.chName,
			Title:        r.title,
			Subtitle:     r.subtitle,
			Description:  r.desc,
			Category:     r.cat,
			Start:        r.start,
			End:          r.end,
		}
		p.start, _ = time.Parse(tsFormat, p.Start)
		p.end, _ = time.Parse(tsFormat, p.End)
		if r.offset != 0 {
			p.shift(time.Duration(r.offset) * time.Minute)
		}
		if idLow != "" {
			idx.byID[idLow] = append(idx.byID[idLow], p)
		}
		seen := ""
		for _, k := range []string{normID, normName} {
			if k != "" && k != seen {
				idx.byNorm[k] = append(idx.byNorm[k], p)
				seen = k
			}
		}
	}
	if matcher != nil && len(chans) <= narrowGuideChannels {
		var recs []programRow
		ids, err := s.wantedProgramIDs(ctx, lo, hi, sourceIn, sourceIDs, matcher)
		if err != nil {
			return nil, err
		}
		for start := 0; start < len(ids); start += programIDChunk {
			chunk := ids[start:min(start+programIDChunk, len(ids))]
			args := make([]any, len(chunk))
			for i, id := range chunk {
				args[i] = id
			}
			err := s.scanProgramRows(ctx, enabledOffsets, func(r programRow) { recs = append(recs, r) }, `SELECT p.id, `+cols+`
				 FROM iptv_epg_programs p
				 WHERE p.id IN (?`+strings.Repeat(",?", len(chunk)-1)+`)`, args...)
			if err != nil {
				return nil, err
			}
		}
		sort.Slice(recs, func(i, j int) bool {
			a, b := recs[i], recs[j]
			if a.start != b.start {
				return a.start < b.start
			}
			if a.sourceID != b.sourceID {
				return a.sourceID < b.sourceID
			}
			return a.id < b.id
		})
		for _, r := range recs {
			add(r)
		}
		return idx, nil
	}
	queryArgs := append([]any{}, sourceIDs...)
	queryArgs = append(queryArgs, lo, hi)
	err = s.scanProgramRows(ctx, enabledOffsets, add, `SELECT p.id, `+cols+`
		 FROM iptv_epg_programs p
		 WHERE p.source_id IN `+sourceIn+` AND p.end_utc > ? AND p.start_utc < ?
		 ORDER BY p.start_utc, p.source_id, p.id`, queryArgs...)
	if err != nil {
		return nil, err
	}
	return idx, nil
}

func (s *Service) enabledEPGSourceOffsets(ctx context.Context) (map[int64]int, int, error) {
	rows, err := s.db.Main.QueryContext(ctx, `SELECT id, time_offset_minutes FROM iptv_epg_sources WHERE enabled = 1`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	offsets := map[int64]int{}
	maxOffset := 0
	for rows.Next() {
		var id int64
		var off int
		if err := rows.Scan(&id, &off); err != nil {
			return nil, 0, err
		}
		offsets[id] = off
		absOff := off
		if absOff < 0 {
			absOff = -absOff
		}
		if absOff > maxOffset {
			maxOffset = absOff
		}
	}
	return offsets, maxOffset, rows.Err()
}

// narrowGuideChannels is the largest channel set for which loadPrograms first picks the wanted
// programme ids from a light scan and then reads only those rows in full.
const narrowGuideChannels = 1000

// programIDChunk bounds the number of ids bound into one IN list.
const programIDChunk = 500

type programRow struct {
	id, sourceID                                          int64
	tvgID, chName, title, subtitle, desc, cat, start, end string
	offset                                                int
}

// wantedProgramIDs returns the ids of programmes in the window whose channel the matcher wants,
// reading only the channel columns.
func (s *Service) wantedProgramIDs(ctx context.Context, lo, hi, sourceIn string, sourceIDs []any, matcher *channelMatcher) ([]int64, error) {
	args := append([]any{}, sourceIDs...)
	args = append(args, lo, hi)
	rows, err := s.db.Cache.QueryContext(ctx,
		`SELECT p.id, p.channel_tvg_id, p.channel_name
		 FROM iptv_epg_programs p
		 WHERE p.source_id IN `+sourceIn+` AND p.end_utc > ? AND p.start_utc < ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		var tvgID, chName string
		if err := rows.Scan(&id, &tvgID, &chName); err != nil {
			return nil, err
		}
		if _, _, _, ok := matcher.wants(tvgID, chName); ok {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

func (s *Service) scanProgramRows(ctx context.Context, offsets map[int64]int, fn func(programRow), query string, args ...any) error {
	rows, err := s.db.Cache.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r programRow
		if err := rows.Scan(&r.id, &r.sourceID, &r.tvgID, &r.chName, &r.title, &r.subtitle, &r.desc, &r.cat, &r.start, &r.end); err != nil {
			return err
		}
		r.offset = offsets[r.sourceID]
		fn(r)
	}
	return rows.Err()
}

// programsFor returns one source's programs for a channel (lowest source id wins to avoid duplicates).
func (idx *programIndex) programsFor(c Channel) []*Program {
	var cands []*Program
	if id := strings.ToLower(strings.TrimSpace(c.TvgID)); id != "" {
		cands = idx.byID[id]
	}
	if len(cands) == 0 && c.TvgID != "" {
		cands = idx.byNorm[NormalizeChannelName(c.TvgID)]
	}
	if len(cands) == 0 {
		cands = idx.byNorm[NormalizeChannelName(c.Name)]
	}
	if len(cands) == 0 {
		return nil
	}
	best := cands[0].sourceID
	for _, p := range cands {
		if p.sourceID < best {
			best = p.sourceID
		}
	}
	out := make([]*Program, 0, len(cands))
	for _, p := range cands {
		if p.sourceID == best {
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].start.Before(out[j].start) })
	return out
}

// shift moves a programme in time.
func (p *Program) shift(d time.Duration) {
	p.start, p.end = p.start.Add(d), p.end.Add(d)
	p.Start, p.End = nowStamp(p.start), nowStamp(p.end)
}

// shiftedPrograms returns a channel's programmes with its tvg-shift applied, limited to those that
// overlap [from, to).
func shiftedPrograms(progs []*Program, shift time.Duration, from, to time.Time) []*Program {
	out := make([]*Program, 0, len(progs))
	for _, p := range progs {
		if shift != 0 {
			p = clone(p)
			p.shift(shift)
		}
		if p.end.After(from) && p.start.Before(to) {
			out = append(out, p)
		}
	}
	return out
}

// NormalizeChannelName lowercases, strips punctuation/spaces and quality suffixes (HD, FHD, UHD, 4K, SD)
// so "CNN HD", "cnn" and "C.N.N." match.
func NormalizeChannelName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	out := b.String()
	for _, suf := range []string{"fhd", "uhd", "hd", "4k", "sd"} {
		if len(out) > len(suf) && strings.HasSuffix(out, suf) {
			out = strings.TrimSuffix(out, suf)
			break
		}
	}
	return out
}

// pickNowNext returns the airing program and the one after it.
func pickNowNext(progs []*Program, now time.Time) (*Program, *Program) {
	var cur, next *Program
	for _, p := range progs {
		if !p.start.After(now) && p.end.After(now) {
			cur = p
			break
		}
	}
	threshold := now
	if cur != nil {
		threshold = cur.end
	}
	for _, p := range progs {
		if p != cur && !p.start.Before(threshold) {
			next = p
			break
		}
	}
	if next == nil {
		for _, p := range progs {
			if p != cur && p.start.After(now) {
				next = p
				break
			}
		}
	}
	return clone(cur), clone(next)
}

func clone(p *Program) *Program {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// ListChannels returns visible channels with their on-now and up-next programs attached.
func (s *Service) ListChannels(ctx context.Context, f ChannelFilter) ([]Channel, error) {
	chans, err := s.queryChannels(ctx, f, 0)
	if err != nil || len(chans) == 0 {
		return chans, err
	}
	now := s.now()
	matcher := newChannelMatcher(chans)
	// Channel cards only display On Now / Up Next (title + time range), so omit 4 KB description blobs
	// and restrict lookahead to 6h for dramatically lower RAM use on 20,000-channel providers.
	until := now.Add(6 * time.Hour)
	idx, err := s.loadPrograms(ctx, now, until, chans, matcher, false)
	if err != nil {
		return nil, err
	}
	for i := range chans {
		chans[i].OnNow, chans[i].UpNext = pickNowNext(shiftedPrograms(idx.programsFor(chans[i]), chans[i].guideShift, now, until), now)
	}
	return chans, nil
}

// ListGuide returns channels and their programs overlapping the next `hours` hours (1-48).
func (s *Service) ListGuide(ctx context.Context, f ChannelFilter, hours int) (Guide, error) {
	if hours <= 0 {
		hours = 6
	}
	if hours > 48 {
		hours = 48
	}
	start := s.now().Truncate(30 * time.Minute)
	end := start.Add(time.Duration(hours) * time.Hour)
	g := Guide{Start: nowStamp(start), End: nowStamp(end), Hours: hours, Channels: []GuideChannel{}}
	chans, err := s.queryChannels(ctx, f, 0)
	if err != nil {
		return g, err
	}
	if len(chans) == 0 {
		return g, nil
	}
	idx, err := s.loadPrograms(ctx, start, end, chans, newChannelMatcher(chans), true)
	if err != nil {
		return g, err
	}
	for _, c := range chans {
		gc := GuideChannel{Channel: c, Programs: []Program{}}
		for _, p := range shiftedPrograms(idx.programsFor(c), c.guideShift, start, end) {
			gc.Programs = append(gc.Programs, *p)
		}
		g.Channels = append(g.Channels, gc)
	}
	return g, nil
}

// GetChannel returns a single channel (owner view, including disabled).
func (s *Service) GetChannel(ctx context.Context, id int64, f ChannelFilter) (Channel, error) {
	list, err := s.queryChannels(ctx, f, id)
	if err != nil {
		return Channel{}, err
	}
	if len(list) == 0 {
		return Channel{}, ErrNotFound
	}
	return list[0], nil
}

// UpdateChannel toggles enabled / kid_safe / is_favorite for one channel.
func (s *Service) UpdateChannel(ctx context.Context, id int64, in ChannelUpdate) (Channel, error) {
	if in.Enabled == nil && in.KidSafe == nil && in.IsFavorite == nil {
		return Channel{}, inputErr("nothing to update (enabled, kid_safe or is_favorite)")
	}
	var found bool
	err := s.db.WriteMain(ctx, func(tx *sql.Tx) error {
		sets := []string{"updated_at = ?"}
		args := []any{nowStamp(s.now())}
		if in.Enabled != nil {
			sets = append(sets, "enabled = ?")
			args = append(args, boolInt(*in.Enabled))
		}
		if in.KidSafe != nil {
			sets = append(sets, "kid_safe = ?")
			args = append(args, boolInt(*in.KidSafe))
		}
		if in.IsFavorite != nil {
			sets = append(sets, "is_favorite = ?")
			args = append(args, boolInt(*in.IsFavorite))
		}
		args = append(args, id)
		res, err := tx.ExecContext(ctx, `UPDATE iptv_channels SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		found = n > 0
		return nil
	})
	if err != nil {
		return Channel{}, err
	}
	if !found {
		return Channel{}, ErrNotFound
	}
	return s.GetChannel(ctx, id, ChannelFilter{IncludeDisabled: true, ShowSource: true})
}

// GetChannelForStream resolves the upstream URL for playback, enforcing enabled state and the kids filter.
// Hidden channels are reported as ErrNotFound so their existence is not disclosed.
func (s *Service) GetChannelForStream(ctx context.Context, id int64, kidsOnly bool) (StreamTarget, error) {
	c, err := s.GetChannel(ctx, id, ChannelFilter{KidsOnly: kidsOnly})
	if err != nil {
		return StreamTarget{}, err
	}
	if _, err := ValidateURL(c.streamURL); err != nil {
		return StreamTarget{}, ErrNotFound
	}
	return StreamTarget{
		ID:           c.ID,
		Name:         c.Name,
		URL:          c.streamURL,
		PublicOrigin: s.playlistIsPublic(ctx, c.PlaylistID),
	}, nil
}

// GroupCount summarizes one visible channel group for paged IPTV browsing.
type GroupCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// ChannelSummary reports group counts and totals without loading or decrypting every channel row.
type ChannelSummary struct {
	Total     int          `json:"total"`
	Favorites int          `json:"favorites"`
	Groups    []GroupCount `json:"groups"`
}

// ChannelSummary computes total, favorite, and per-group counts for the caller's visibility scope.
func (s *Service) ChannelSummary(ctx context.Context, f ChannelFilter) (ChannelSummary, error) {
	where, args := channelFilterWhere(ChannelFilter{
		KidsOnly:        f.KidsOnly,
		IncludeDisabled: f.IncludeDisabled,
		PlaylistID:      f.PlaylistID,
	}, 0)
	rows, err := s.db.Main.QueryContext(ctx,
		`SELECT c.group_title, COUNT(*), COALESCE(SUM(CASE WHEN c.is_favorite = 1 THEN 1 ELSE 0 END), 0)
		 FROM iptv_channels c JOIN iptv_playlists p ON p.id = c.playlist_id `+where+`
		 GROUP BY c.group_title`,
		args...,
	)
	if err != nil {
		return ChannelSummary{}, err
	}
	defer rows.Close()
	out := ChannelSummary{Groups: []GroupCount{}}
	byLow := map[string]int{}
	for rows.Next() {
		var grp string
		var cnt, favs int
		if err := rows.Scan(&grp, &cnt, &favs); err != nil {
			return ChannelSummary{}, err
		}
		out.Total += cnt
		out.Favorites += favs
		name := strings.TrimSpace(grp)
		if name == "" {
			continue
		}
		low := strings.ToLower(name)
		if idx, ok := byLow[low]; ok {
			out.Groups[idx].Count += cnt
		} else {
			byLow[low] = len(out.Groups)
			out.Groups = append(out.Groups, GroupCount{Name: name, Count: cnt})
		}
	}
	if err := rows.Err(); err != nil {
		return ChannelSummary{}, err
	}
	sort.Slice(out.Groups, func(i, j int) bool {
		a, b := strings.ToLower(out.Groups[i].Name), strings.ToLower(out.Groups[j].Name)
		if a != b {
			return a < b
		}
		return out.Groups[i].Name < out.Groups[j].Name
	})
	return out, nil
}

// Groups lists distinct visible group titles without loading or decrypting every channel row.
func (s *Service) Groups(ctx context.Context, f ChannelFilter) ([]string, error) {
	where, args := channelFilterWhere(ChannelFilter{KidsOnly: f.KidsOnly, IncludeDisabled: f.IncludeDisabled}, 0)
	rows, err := s.db.Main.QueryContext(ctx,
		`SELECT DISTINCT c.group_title FROM iptv_channels c JOIN iptv_playlists p ON p.id = c.playlist_id `+where+` AND c.group_title != ''`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	out := []string{}
	for rows.Next() {
		var grp string
		if err := rows.Scan(&grp); err != nil {
			return nil, err
		}
		low := strings.ToLower(grp)
		if grp != "" && !seen[low] {
			seen[low] = true
			out = append(out, grp)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}
