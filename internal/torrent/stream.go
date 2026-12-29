package torrent

import (
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultStreamHeadTailBytes int64 = 2 << 20  // 2 MiB head + 2 MiB tail pinned (MP4 moov / MKV Cues)
	defaultStreamReadahead     int   = 12       // sliding readahead pieces
	maxStreamReadaheadBytes    int64 = 32 << 20 // never let readahead starve playhead
	webSeedTimeout                   = 25 * time.Second
	webSeedRetryMax                  = time.Minute
	webSeedMaxErrors                 = 8 // failed fetches in a row before a seed is left alone for the session
	webSeedMaxMismatches             = 3 // pieces with wrong bytes before a seed is left alone for the session
)

var (
	webSeedRetryMin        = 750 * time.Millisecond
	errWebSeedHashMismatch = errors.New("web-seed piece hash mismatch")
	errWebSeedBadResponse  = errors.New("web-seed bad response")
)

type webSeedHealth struct {
	errors, mismatches int
	off                bool
}

var (
	// ErrVPNBlocked is returned immediately to stream readers when the VPN Kill-Switch blocks peer traffic.
	ErrVPNBlocked = errors.New("torrent streaming paused: VPN tunnel is disconnected")
	// ErrStreamClosed is returned when reading from a closed stream session.
	ErrStreamClosed = errors.New("torrent stream session is closed")
	// ErrNoVideoFile is returned when a torrent contains no supported playable video file.
	ErrNoVideoFile = errors.New("torrent contains no supported video file")
)

// PieceCache stores verified pieces for an active on-demand stream.
type PieceCache interface {
	Put(key int64, data []byte) error
	ReadAt(key int64, p []byte, off int64) (int, error)
	Get(key int64) ([]byte, error)
	Has(key int64) bool
	Pin(key int64)
}

type streamState struct {
	cache           PieceCache
	fileIdx         int // -1 = auto-select primary video file
	fileName        string
	fileOffset      int64
	fileLength      int64
	firstPiece      int
	lastPiece       int
	headTailBytes   int64
	readaheadPieces int
	playhead        int
	pinned          map[int]bool
	webSeedBusy     map[int]bool
	notifyCh        chan struct{} // closed and replaced under t.mu whenever state changes
	closed          bool
}

func newStreamState(cache PieceCache, fileIdx int, headTailBytes int64, readahead int) *streamState {
	if headTailBytes <= 0 {
		headTailBytes = defaultStreamHeadTailBytes
	}
	if readahead <= 0 {
		readahead = defaultStreamReadahead
	}
	return &streamState{
		cache:           cache,
		fileIdx:         fileIdx,
		headTailBytes:   headTailBytes,
		readaheadPieces: readahead,
		pinned:          map[int]bool{},
		webSeedBusy:     map[int]bool{},
		notifyCh:        make(chan struct{}),
	}
}

// notifyLocked wakes every goroutine waiting for pieces, metadata, or error/VPN status.
// Caller holds t.mu.
func (s *streamState) notifyLocked() {
	if s.notifyCh != nil {
		close(s.notifyCh)
		s.notifyCh = make(chan struct{})
	}
}

func isPlayableVideoName(name string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	switch ext {
	case ".mkv", ".mp4", ".m4v", ".mov", ".webm":
		return true
	default:
		return false
	}
}

func looksLikeSample(parts []string) bool {
	for _, p := range parts {
		low := strings.ToLower(p)
		if low == "sample" || low == "samples" || strings.Contains(low, ".sample.") || strings.HasPrefix(low, "sample-") || strings.HasSuffix(strings.TrimSuffix(low, path.Ext(low)), "-sample") {
			return true
		}
	}
	return false
}

// PrimaryVideoFile picks the largest playable non-sample video file inside mi.
// If only sample video files exist, it falls back to the largest playable video file.
func PrimaryVideoFile(mi *MetaInfo) (int, FileEntry, bool) {
	if mi == nil || len(mi.Files) == 0 {
		return -1, FileEntry{}, false
	}
	bestIdx, bestSampleIdx := -1, -1
	var bestLen, bestSampleLen int64 = -1, -1
	for i, f := range mi.Files {
		name := mi.Name
		if len(f.Path) > 0 {
			name = f.Path[len(f.Path)-1]
		}
		if !isPlayableVideoName(name) || f.Length <= 0 {
			continue
		}
		if looksLikeSample(f.Path) {
			if f.Length > bestSampleLen {
				bestSampleIdx, bestSampleLen = i, f.Length
			}
			continue
		}
		if f.Length > bestLen {
			bestIdx, bestLen = i, f.Length
		}
	}
	if bestIdx >= 0 {
		return bestIdx, mi.Files[bestIdx], true
	}
	if bestSampleIdx >= 0 {
		return bestSampleIdx, mi.Files[bestSampleIdx], true
	}
	return -1, FileEntry{}, false
}

// initStreamLayoutLocked resolves the target file and pins head + tail pieces. Caller holds t.mu.
func (t *torrent) initStreamLayoutLocked(mi *MetaInfo) error {
	st := t.stream
	if st == nil || mi == nil {
		return nil
	}
	idx := st.fileIdx
	var fe FileEntry
	if idx >= 0 && idx < len(mi.Files) && mi.Files[idx].Length > 0 {
		fe = mi.Files[idx]
	} else {
		var ok bool
		idx, fe, ok = PrimaryVideoFile(mi)
		if !ok {
			return ErrNoVideoFile
		}
		st.fileIdx = idx
	}
	name := mi.Name
	if len(fe.Path) > 0 {
		name = fe.Path[len(fe.Path)-1]
	}
	st.fileName = name
	st.fileOffset = fe.Offset
	st.fileLength = fe.Length
	pl := mi.PieceLength
	st.firstPiece = int(fe.Offset / pl)
	st.lastPiece = int((fe.Offset + fe.Length - 1) / pl)
	st.playhead = st.firstPiece

	// Cap readahead pieces so total readahead never exceeds maxStreamReadaheadBytes.
	maxPiecesByBytes := int(maxStreamReadaheadBytes / pl)
	if maxPiecesByBytes < 2 {
		maxPiecesByBytes = 2
	}
	if st.readaheadPieces > maxPiecesByBytes {
		st.readaheadPieces = maxPiecesByBytes
	}

	// Pin Head (first headTailBytes) and Tail (last headTailBytes) permanently.
	htPieces := int((st.headTailBytes + pl - 1) / pl)
	if htPieces < 1 {
		htPieces = 1
	}
	st.pinned = map[int]bool{}
	for i := st.firstPiece; i < st.firstPiece+htPieces && i <= st.lastPiece; i++ {
		st.pinned[i] = true
		st.cache.Pin(int64(i))
	}
	for i := st.lastPiece; i > st.lastPiece-htPieces && i >= st.firstPiece; i-- {
		st.pinned[i] = true
		st.cache.Pin(int64(i))
	}
	return nil
}

// streamWantedPiecesLocked returns ordered piece indices the stream currently needs:
// Tier 0: Pinned head + tail pieces (container headers: moov / Cues)
// Tier 1: Playhead and playhead+1 (urgent active decode)
// Tier 2: Sliding readahead window [playhead+2 .. playhead+readahead]
// Caller holds t.mu.
func (t *torrent) streamWantedPiecesLocked() (urgent []int, normal []int) {
	st := t.stream
	if st == nil || t.info == nil || st.closed {
		return nil, nil
	}
	seen := map[int]bool{}
	add := func(idx int, isUrgent bool) {
		if idx < st.firstPiece || idx > st.lastPiece || seen[idx] {
			return
		}
		if t.have.get(idx) || t.verifying[idx] {
			return
		}
		seen[idx] = true
		if isUrgent {
			urgent = append(urgent, idx)
		} else {
			normal = append(normal, idx)
		}
	}

	// Tier 0: Head pieces first, then tail pieces (sorted deterministically).
	pl := t.info.PieceLength
	htPieces := int((st.headTailBytes + pl - 1) / pl)
	if htPieces < 1 {
		htPieces = 1
	}
	for i := st.firstPiece; i < st.firstPiece+htPieces && i <= st.lastPiece; i++ {
		if st.pinned[i] {
			add(i, true)
		}
	}
	for i := st.lastPiece - htPieces + 1; i <= st.lastPiece; i++ {
		if i >= st.firstPiece && st.pinned[i] {
			add(i, true)
		}
	}

	// Tier 1: Playhead + next piece urgent.
	ph := st.playhead
	if ph < st.firstPiece {
		ph = st.firstPiece
	}
	if ph > st.lastPiece {
		ph = st.lastPiece
	}
	add(ph, true)
	add(ph+1, true)

	// Tier 2: Capped sliding readahead window.
	for off := 2; off <= st.readaheadPieces; off++ {
		add(ph+off, false)
	}
	return urgent, normal
}

// pickStreamBlockLocked implements 4-tier playhead-first piece picking with instant endgame on
// Tier 0/1 pieces and strict readahead capping so prefetch never starves the playhead.
// Caller holds t.mu.
func (t *torrent) pickStreamBlockLocked(p *peerConn) (int, int, bool) {
	urgent, normal := t.streamWantedPiecesLocked()
	if len(urgent) == 0 && len(normal) == 0 {
		return 0, 0, false
	}

	tryPiece := func(idx int, allowEndgame bool) (int, int, bool) {
		if !p.have.get(idx) {
			return 0, 0, false
		}
		if pp := t.partial[idx]; pp != nil {
			for bi, st := range pp.state {
				if st == 0 {
					return idx, bi, true
				}
			}
			if allowEndgame {
				for bi, st := range pp.state {
					if st == 1 && pp.reqs[bi] < 2 {
						if _, mine := p.inflight[blockKey{idx, bi * BlockSize}]; !mine {
							return idx, bi, true
						}
					}
				}
			}
			return 0, 0, false
		}
		if (len(t.partial) == 0 && len(t.verifying) == 0) || t.partialBytesLocked()+t.info.PieceLength <= t.partialLimit {
			size := t.info.PieceSize(idx)
			nb := int((size + BlockSize - 1) / BlockSize)
			t.partial[idx] = &partialPiece{buf: make([]byte, size), state: make([]uint8, nb), reqs: make([]uint8, nb)}
			return idx, 0, true
		}
		return 0, 0, false
	}

	// Tier 0 & Tier 1: Unrequested blocks first, then immediate endgame duplicate requests.
	for _, idx := range urgent {
		if i, bi, ok := tryPiece(idx, false); ok {
			return i, bi, true
		}
	}
	for _, idx := range urgent {
		if i, bi, ok := tryPiece(idx, true); ok {
			return i, bi, true
		}
	}
	// Tier 2: Sliding readahead (never starve urgent pieces).
	for _, idx := range normal {
		if i, bi, ok := tryPiece(idx, false); ok {
			return i, bi, true
		}
	}
	return 0, 0, false
}

// dropStalePartialsLocked frees half-fetched pieces the picker no longer asks for: ones already
// stored, and ones outside the wanted window when the window needs their memory.
// Caller holds t.mu.
func (t *torrent) dropStalePartialsLocked() bool {
	if t.stream == nil || t.info == nil || len(t.partial) == 0 {
		return false
	}
	urgent, normal := t.streamWantedPiecesLocked()
	wanted := make(map[int]bool, len(urgent)+len(normal))
	var need int64
	for _, list := range [][]int{urgent, normal} {
		for _, idx := range list {
			wanted[idx] = true
			if t.partial[idx] == nil {
				need += t.info.PieceLength
			}
		}
	}
	dropped := false
	for {
		victim, stored := -1, false
		for idx, pp := range t.partial {
			if t.have.get(idx) {
				victim, stored = idx, true
				break
			}
			if wanted[idx] {
				continue
			}
			if victim < 0 || pp.got < t.partial[victim].got {
				victim = idx
			}
		}
		if victim < 0 || (!stored && t.partialBytesLocked()+need <= t.partialLimit) {
			return dropped
		}
		delete(t.partial, victim)
		for q := range t.peers {
			for k := range q.inflight {
				if k.idx == victim {
					delete(q.inflight, k)
					q.send(blockMessage(msgCancel, victim, k.begin, t.blockLen(victim, k.begin/BlockSize)))
				}
			}
		}
		dropped = true
	}
}

// webSeedLoop fetches high-priority streaming pieces from BEP 19 HTTP web-seeds when present.
// Uses TrackerClient's SSRF-safe HTTP client (blocking private/LAN/loopback unless AllowLocal).
func (t *torrent) webSeedLoop(ctx context.Context) {
	defer t.wg.Done()
	health := map[string]*webSeedHealth{}
	note := func(seed string, err error) {
		if ctx.Err() != nil {
			return
		}
		h := health[seed]
		if h == nil {
			h = &webSeedHealth{}
			health[seed] = h
		}
		switch {
		case err == nil:
			h.errors = 0
		case errors.Is(err, errWebSeedHashMismatch):
			h.mismatches++
		case errors.Is(err, errWebSeedBadResponse):
			h.errors++
		default:
			// Transient dial/DNS/timeout errors back off without permanently disabling the seed.
		}
		h.off = h.errors >= webSeedMaxErrors || h.mismatches >= webSeedMaxMismatches
	}
	retry := webSeedRetryMin
	for {
		if ctx.Err() != nil {
			return
		}
		t.mu.Lock()
		st := t.stream
		if st == nil || st.closed || t.info == nil || len(t.webSeeds) == 0 {
			var waitCh chan struct{}
			if st != nil {
				waitCh = st.notifyCh
			}
			t.mu.Unlock()
			if waitCh == nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-waitCh:
			case <-time.After(2 * time.Second):
			}
			continue
		}
		if t.vpnBlocked {
			waitCh := st.notifyCh
			t.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-waitCh:
			case <-time.After(time.Second):
			}
			continue
		}
		urgent, normal := t.streamWantedPiecesLocked()
		pick := -1
		for _, idx := range append(urgent, normal...) {
			if !st.webSeedBusy[idx] {
				pick = idx
				break
			}
		}
		if pick < 0 {
			waitCh := st.notifyCh
			t.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-waitCh:
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}
		seeds := make([]string, 0, len(t.webSeeds))
		for _, seed := range t.webSeeds {
			if h := health[seed]; h == nil || !h.off {
				seeds = append(seeds, seed)
			}
		}
		if len(seeds) == 0 {
			t.mu.Unlock()
			return
		}
		st.webSeedBusy[pick] = true
		mi := t.info
		t.mu.Unlock()

		buf, err := t.fetchWebSeedPiece(ctx, mi, seeds, pick, note)
		t.mu.Lock()
		delete(st.webSeedBusy, pick)
		alreadyHandled := t.have.get(pick) || t.verifying[pick]
		if err == nil && !alreadyHandled {
			t.verifying[pick] = true
		}
		t.mu.Unlock()

		if err == nil {
			retry = webSeedRetryMin
		}
		if err == nil && !alreadyHandled {
			t.downloaded.Add(int64(len(buf)))
			t.e.totalDown.Add(int64(len(buf)))
			t.finishPiece(nil, pick, buf)
			t.mu.Lock()
			if t.dropStalePartialsLocked() {
				t.refillPeersLocked(nil)
			}
			t.mu.Unlock()
		} else if err != nil && ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(retry):
			}
			retry = min(retry*2, webSeedRetryMax)
		}
	}
}

// fetchWebSeedPiece asks each seed in turn for piece idx and reports every seed's outcome to note.
func (t *torrent) fetchWebSeedPiece(ctx context.Context, mi *MetaInfo, seeds []string, idx int, note func(seed string, err error)) ([]byte, error) {
	pieceStart := int64(idx) * mi.PieceLength
	pieceSize := mi.PieceSize(idx)
	pieceEnd := pieceStart + pieceSize

	var lastErr error
	for _, base := range seeds {
		buf := make([]byte, pieceSize)
		ok := true
		for _, fe := range mi.Files {
			fStart, fEnd := fe.Offset, fe.Offset+fe.Length
			if fe.Length == 0 || fEnd <= pieceStart || fStart >= pieceEnd {
				continue
			}
			lo := max(pieceStart, fStart)
			hi := min(pieceEnd, fEnd)
			reqURL, err := buildBEP19URL(base, mi, fe)
			if err != nil {
				lastErr = err
				ok = false
				break
			}
			chunk, err := t.fetchHTTPRange(ctx, reqURL, lo-fStart, hi-fStart-1)
			if err != nil || int64(len(chunk)) != hi-lo {
				if err == nil {
					err = fmt.Errorf("%w: %w", errWebSeedBadResponse, io.ErrUnexpectedEOF)
				}
				lastErr = err
				ok = false
				break
			}
			copy(buf[lo-pieceStart:hi-pieceStart], chunk)
		}
		if ok && sha1.Sum(buf) == mi.Pieces[idx] {
			note(base, nil)
			return buf, nil
		}
		if ok {
			lastErr = errWebSeedHashMismatch
		}
		note(base, lastErr)
	}
	if lastErr == nil {
		lastErr = errors.New("no web-seed available")
	}
	return nil, lastErr
}

func buildBEP19URL(base string, mi *MetaInfo, fe FileEntry) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	u.RawPath = ""
	if !mi.MultiFile {
		if strings.HasSuffix(u.Path, "/") {
			u.Path += mi.Name
		}
		return u.String(), nil
	}
	parts := make([]string, 0, len(fe.Path)+1)
	parts = append(parts, mi.Name)
	parts = append(parts, fe.Path...)
	joined := strings.Join(parts, "/")
	if strings.HasSuffix(u.Path, "/") {
		u.Path += joined
	} else {
		u.Path += "/" + joined
	}
	return u.String(), nil
}

func (t *torrent) fetchHTTPRange(ctx context.Context, rawURL string, firstByte, lastByte int64) ([]byte, error) {
	rctx, cancel := context.WithTimeout(ctx, webSeedTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", firstByte, lastByte))
	resp, err := t.e.tracker.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	wantLen := lastByte - firstByte + 1
	if resp.StatusCode != http.StatusPartialContent && !(resp.StatusCode == http.StatusOK && firstByte == 0) {
		return nil, fmt.Errorf("%w: HTTP %d", errWebSeedBadResponse, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, wantLen+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > wantLen {
		data = data[:wantLen]
	}
	return data, nil
}

// StreamOptions configures an on-demand BitTorrent streaming session.
type StreamOptions struct {
	TorrentData     []byte     // raw .torrent bytes (optional if MagnetURI is set)
	MagnetURI       string     // magnet:?xt=urn:btih:... (optional if TorrentData is set)
	Cache           PieceCache // rolling chunk cache (required)
	FileIndex       int        // -1 = auto-select largest playable video file
	HeadTailBytes   int64      // bytes pinned at head & tail (default 2 MiB)
	ReadaheadPieces int        // sliding readahead count (default 12)
	MetadataTimeout time.Duration
}

// StreamStats summarizes live telemetry for an active BitTorrent streaming session.
type StreamStats struct {
	InfoHash     string  `json:"info_hash"`
	FileName     string  `json:"file_name"`
	FileSize     int64   `json:"file_size"`
	Peers        int     `json:"peers"`
	Seeds        int     `json:"seeds"`
	WebSeeds     int     `json:"web_seeds"`
	DownloadRate int64   `json:"download_rate"`
	BufferedPct  float64 `json:"buffered_pct"`
	PlayheadPct  float64 `json:"playhead_pct"`
	VPNBlocked   bool    `json:"vpn_blocked"`
	VPNReason    string  `json:"vpn_reason,omitempty"`
}

// StreamSession manages an ephemeral on-demand BitTorrent streaming session.
type StreamSession struct {
	eng   *Engine
	t     *torrent
	once  sync.Once
	close func()
}

// OpenStream starts an ephemeral streaming torrent inside e without touching permanent downloads.
// Callers typically run this on a dedicated streaming Engine configured with the session's VPN policy.
func (e *Engine) OpenStream(ctx context.Context, opts StreamOptions) (*StreamSession, error) {
	if opts.Cache == nil {
		return nil, errors.New("stream piece cache is required")
	}
	var mi *MetaInfo
	var hash InfoHash
	var name string
	var trackers, webSeeds []string

	switch {
	case len(opts.TorrentData) > 0:
		parsed, err := ParseMetaInfo(opts.TorrentData)
		if err != nil {
			return nil, err
		}
		mi = parsed
		hash = parsed.InfoHash
		name = parsed.Name
		trackers = parsed.Trackers
		webSeeds = parsed.URLList
	case strings.TrimSpace(opts.MagnetURI) != "":
		mag, err := ParseMagnet(opts.MagnetURI)
		if err != nil {
			return nil, err
		}
		hash = mag.InfoHash
		name = mag.Name
		trackers = mag.Trackers
		webSeeds = mag.WebSeeds
	default:
		return nil, errors.New("either torrent_data or magnet_uri is required")
	}

	st := newStreamState(opts.Cache, opts.FileIndex, opts.HeadTailBytes, opts.ReadaheadPieces)
	t := newTorrent(e, hash)
	t.name = name
	t.trackers = trackers
	t.webSeeds = webSeeds
	t.stream = st

	if mi != nil {
		t.mu.Lock()
		err := t.setInfoLocked(mi)
		t.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, ErrClosed
	}
	if _, exists := e.torrents[hash]; exists {
		e.mu.Unlock()
		return nil, errors.New("torrent is already active in engine")
	}
	e.torrents[hash] = t
	e.order = append(e.order, hash)
	e.mu.Unlock()

	e.startTorrent(t)

	// Wait for magnet metadata if needed.
	if mi == nil {
		timeout := opts.MetadataTimeout
		if timeout <= 0 {
			timeout = 45 * time.Second
		}
		mctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if err := t.waitStreamMetadata(mctx); err != nil {
			e.stopTorrent(t, true)
			e.unregister(hash)
			return nil, err
		}
	}

	ss := &StreamSession{
		eng: e,
		t:   t,
		close: func() {
			t.mu.Lock()
			if t.stream != nil {
				t.stream.closed = true
				t.stream.notifyLocked()
			}
			t.mu.Unlock()
			e.stopTorrent(t, true)
			e.mu.Lock()
			delete(e.torrents, hash)
			for i, h := range e.order {
				if h == hash {
					e.order = append(e.order[:i], e.order[i+1:]...)
					break
				}
			}
			e.mu.Unlock()
		},
	}
	return ss, nil
}

func (t *torrent) waitStreamMetadata(ctx context.Context) error {
	for {
		t.mu.Lock()
		if t.info != nil {
			t.mu.Unlock()
			return nil
		}
		if t.vpnBlocked {
			t.mu.Unlock()
			return ErrVPNBlocked
		}
		if t.errMsg != "" {
			err := errors.New(t.errMsg)
			t.mu.Unlock()
			return err
		}
		waitCh := t.stream.notifyCh
		t.mu.Unlock()
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for torrent metadata: %w", ctx.Err())
		case <-waitCh:
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// FileName returns the selected primary video filename.
func (s *StreamSession) FileName() string {
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	if s.t.stream == nil {
		return ""
	}
	return s.t.stream.fileName
}

// FileSize returns the byte length of the selected primary video file.
func (s *StreamSession) FileSize() int64 {
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	if s.t.stream == nil {
		return 0
	}
	return s.t.stream.fileLength
}

// InfoHash returns the hex infohash.
func (s *StreamSession) InfoHash() string { return s.t.hash.Hex() }

// MetaInfo returns the resolved torrent MetaInfo. Metadata fetched from peers names no trackers
// or web seeds, so those the stream was opened with are filled in.
func (s *StreamSession) MetaInfo() *MetaInfo {
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	if s.t.info == nil {
		return nil
	}
	mi := *s.t.info
	if len(mi.Trackers) == 0 {
		mi.Trackers = slices.Clone(s.t.trackers)
	}
	if len(mi.URLList) == 0 {
		mi.URLList = slices.Clone(s.t.webSeeds)
	}
	return &mi
}

// OnEvict clears pieceIdx from the torrent bitfield when the rolling cache evicts it so a
// subsequent backward seek cleanly re-downloads the piece instead of returning EOF.
func (s *StreamSession) OnEvict(pieceIdx int64) {
	idx := int(pieceIdx)
	s.t.mu.Lock()
	if s.t.info != nil && idx >= 0 && idx < s.t.info.NumPieces() && s.t.have.get(idx) {
		s.t.have.clear(idx)
		if s.t.haveCount > 0 {
			s.t.haveCount--
		}
		ps := s.t.info.PieceSize(idx)
		if s.t.doneBytes >= ps {
			s.t.doneBytes -= ps
		}
	}
	s.t.mu.Unlock()
}

// IsProtected reports whether pieceIdx is currently pinned or inside the active playhead/readahead window.
func (s *StreamSession) IsProtected(pieceIdx int64) bool {
	idx := int(pieceIdx)
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	st := s.t.stream
	if st == nil {
		return false
	}
	if st.pinned[idx] {
		return true
	}
	return idx >= st.playhead-1 && idx <= st.playhead+st.readaheadPieces
}

// Stats returns live streaming telemetry.
func (s *StreamSession) Stats() StreamStats {
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	st := s.t.stream
	out := StreamStats{
		InfoHash:     s.t.hash.Hex(),
		Peers:        len(s.t.peers),
		Seeds:        s.t.seedCountLocked(),
		WebSeeds:     len(s.t.webSeeds),
		DownloadRate: int64(s.t.downRate),
		VPNBlocked:   s.t.vpnBlocked,
		VPNReason:    s.t.vpnReason,
	}
	if st != nil {
		out.FileName = st.fileName
		out.FileSize = st.fileLength
		span := st.lastPiece - st.firstPiece + 1
		if span > 0 {
			haveInSpan := 0
			for i := st.firstPiece; i <= st.lastPiece; i++ {
				if s.t.have.get(i) {
					haveInSpan++
				}
			}
			out.BufferedPct = float64(haveInSpan) * 100 / float64(span)
			out.PlayheadPct = float64(st.playhead-st.firstPiece) * 100 / float64(span)
		}
	}
	return out
}

// Close stops the streaming torrent and wakes any blocked readers.
func (s *StreamSession) Close() error {
	s.once.Do(s.close)
	return nil
}

// OpenReader opens an independent, concurrent-safe io.ReadSeekCloser over the selected video file.
func (s *StreamSession) OpenReader(ctx context.Context) (io.ReadSeekCloser, error) {
	s.t.mu.Lock()
	st := s.t.stream
	if st == nil || st.closed || s.t.info == nil {
		s.t.mu.Unlock()
		return nil, ErrStreamClosed
	}
	fileLen := st.fileLength
	fileOff := st.fileOffset
	pieceLen := s.t.info.PieceLength
	s.t.mu.Unlock()
	return &streamReader{
		ctx:      ctx,
		t:        s.t,
		fileOff:  fileOff,
		fileLen:  fileLen,
		pieceLen: pieceLen,
	}, nil
}

type streamReader struct {
	ctx      context.Context
	t        *torrent
	fileOff  int64
	fileLen  int64
	pieceLen int64
	pos      int64
	closed   bool
}

func (r *streamReader) Seek(offset int64, whence int) (int64, error) {
	if r.closed {
		return 0, ErrStreamClosed
	}
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = r.pos + offset
	case io.SeekEnd:
		next = r.fileLen + offset
	default:
		return 0, errors.New("invalid seek whence")
	}
	if next < 0 {
		return 0, errors.New("negative seek offset")
	}
	r.pos = next
	if r.pos < r.fileLen {
		pieceIdx := int((r.fileOff + r.pos) / r.pieceLen)
		r.t.advancePlayhead(pieceIdx)
	}
	return r.pos, nil
}

func (t *torrent) advancePlayhead(pieceIdx int) {
	t.mu.Lock()
	st := t.stream
	if st != nil && !st.closed {
		if pieceIdx < st.firstPiece {
			pieceIdx = st.firstPiece
		}
		if pieceIdx > st.lastPiece {
			pieceIdx = st.lastPiece
		}
		if st.playhead != pieceIdx {
			st.playhead = pieceIdx
			t.dropStalePartialsLocked()
			t.refillPeersLocked(nil)
			st.notifyLocked()
		}
	}
	t.mu.Unlock()
}

func (r *streamReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, ErrStreamClosed
	}
	if r.pos >= r.fileLen {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	absOff := r.fileOff + r.pos
	pieceIdx := int(absOff / r.pieceLen)
	inPieceOff := absOff % r.pieceLen
	pieceSize := r.t.pieceSizeSafe(pieceIdx)
	remInPiece := pieceSize - inPieceOff
	remInFile := r.fileLen - r.pos
	want := min(int64(len(p)), min(remInPiece, remInFile))

	r.t.advancePlayhead(pieceIdx)

	for {
		if err := r.t.waitPieceReady(r.ctx, pieceIdx); err != nil {
			return 0, err
		}
		r.t.mu.Lock()
		st := r.t.stream
		if st == nil || st.closed {
			r.t.mu.Unlock()
			return 0, ErrStreamClosed
		}
		if r.t.vpnBlocked {
			r.t.mu.Unlock()
			return 0, ErrVPNBlocked
		}
		cache := st.cache
		r.t.mu.Unlock()

		n, err := cache.ReadAt(int64(pieceIdx), p[:want], inPieceOff)
		if n > 0 && (err == nil || errors.Is(err, io.EOF)) {
			r.pos += int64(n)
			return n, nil
		}
		if err != nil && !errors.Is(err, io.EOF) {
			// Only retry when the chunk was evicted from the rolling cache; return fatal
			// cache-closed or disk I/O errors immediately instead of spinning.
			if !strings.Contains(err.Error(), "not in rolling cache") {
				return 0, err
			}
		}
		// Piece was evicted right between waitPieceReady and ReadAt: clear bit and re-fetch cleanly.
		r.t.mu.Lock()
		if r.t.info != nil && r.t.have.get(pieceIdx) {
			r.t.have.clear(pieceIdx)
			if r.t.haveCount > 0 {
				r.t.haveCount--
			}
			ps := r.t.info.PieceSize(pieceIdx)
			if r.t.doneBytes >= ps {
				r.t.doneBytes -= ps
			}
			r.t.refillPeersLocked(nil)
			if r.t.stream != nil {
				r.t.stream.notifyLocked()
			}
		}
		r.t.mu.Unlock()
		if r.ctx.Err() != nil {
			return 0, r.ctx.Err()
		}
	}
}

func (r *streamReader) Close() error {
	r.closed = true
	return nil
}

func (t *torrent) pieceSizeSafe(idx int) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.info == nil {
		return 0
	}
	return t.info.PieceSize(idx)
}

func (t *torrent) waitPieceReady(ctx context.Context, idx int) error {
	for {
		t.mu.Lock()
		st := t.stream
		if st == nil || st.closed {
			t.mu.Unlock()
			return ErrStreamClosed
		}
		if t.vpnBlocked {
			t.mu.Unlock()
			return ErrVPNBlocked
		}
		if t.errMsg != "" {
			err := errors.New(t.errMsg)
			t.mu.Unlock()
			return err
		}
		if t.have.get(idx) {
			t.mu.Unlock()
			return nil
		}
		// Kick peers & web-seeds immediately for this urgent piece.
		if st.playhead != idx {
			st.playhead = idx
		}
		t.refillPeersLocked(nil)
		waitCh := st.notifyCh
		t.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// ImportSeededPieces adds mi as a regular persistent download on e and pre-populates any already
// verified pieces supplied by readPiece so 1-click "Download & Keep" never re-downloads cached bytes.
func (e *Engine) ImportSeededPieces(mi *MetaInfo, opts AddOptions, readPiece func(idx int) ([]byte, bool)) (TorrentStatus, error) {
	if mi == nil {
		return TorrentStatus{}, errors.New("metainfo is required")
	}
	e.ensureLoaded()
	saveDir := e.saveDir()
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return TorrentStatus{}, ErrClosed
	}
	if existing, ok := e.torrents[mi.InfoHash]; ok {
		e.mu.Unlock()
		return existing.status(), nil
	}
	if len(e.torrents) >= maxTorrents {
		e.mu.Unlock()
		return TorrentStatus{}, ErrTooMany
	}
	e.mu.Unlock()

	t := newTorrent(e, mi.InfoHash)
	t.saveDir = saveDir
	t.name = mi.Name
	t.title = strings.TrimSpace(opts.Title)
	t.category = strings.TrimSpace(opts.Category)
	t.trackers = append([]string(nil), mi.Trackers...)
	t.webSeeds = append([]string(nil), mi.URLList...)
	t.seedRatio = opts.SeedRatio
	t.seedMinutes = opts.SeedMinutes
	t.paused = opts.Paused

	t.mu.Lock()
	if err := t.setInfoLocked(mi); err != nil {
		t.mu.Unlock()
		return TorrentStatus{}, err
	}
	// Pre-populate verified pieces from the streaming cache before starting peers.
	if readPiece != nil {
		for i := 0; i < mi.NumPieces(); i++ {
			data, ok := readPiece(i)
			if !ok || int64(len(data)) != mi.PieceSize(i) || sha1.Sum(data) != mi.Pieces[i] {
				continue
			}
			if err := t.store.WritePiece(i, data); err == nil {
				t.have.set(i)
				t.haveCount++
				t.doneBytes += int64(len(data))
			}
		}
		if t.haveCount == mi.NumPieces() {
			_ = t.store.Finalize()
			t.completedAt = time.Now()
		}
		// Starting the torrent reopens what it needs.
		t.store.Close()
	}
	t.mu.Unlock()

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return TorrentStatus{}, ErrClosed
	}
	if existing, ok := e.torrents[mi.InfoHash]; ok {
		e.mu.Unlock()
		return existing.status(), nil
	}
	e.torrents[mi.InfoHash] = t
	e.order = append(e.order, mi.InfoHash)
	e.mu.Unlock()

	e.saveInfo(mi.InfoHash, mi.InfoBytes)
	e.markDirty()
	e.reschedule()
	return t.status(), nil
}
