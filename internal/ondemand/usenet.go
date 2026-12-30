package ondemand

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vibarr/vibarr/internal/nntp"
	"github.com/vibarr/vibarr/internal/unpack"
)

var (
	// ErrCompressedArchive indicates a RAR/archive uses compression and cannot be streamed directly.
	ErrCompressedArchive = errors.New("archive is compressed and must be downloaded before playback")
	// ErrEncryptedArchive indicates a password-protected or header-encrypted archive cannot be streamed directly.
	ErrEncryptedArchive = errors.New("archive is encrypted and cannot be streamed directly")
	// ErrNoStreamableVideo indicates no playable video stream was found inside the NZB.
	ErrNoStreamableVideo = errors.New("no streamable video file found in NZB")
	// ErrMissingArticles indicates critical Usenet articles are missing (430/DMCA).
	ErrMissingArticles = errors.New("required Usenet articles are missing on configured servers")
)

const (
	usenetStatTimeout       = 5 * time.Second
	usenetBodyTimeout       = 20 * time.Second
	usenetMaxPrefetchConns  = 6  // leave dedicated connections for active playhead/seek reads
	usenetPrefetchAheadSegs = 24 // ~18 MB rolling readahead ahead of active playhead
	usenetMaxZeroFillRun    = 3  // adjacent missing articles one session may cover with zeros
	usenetMaxZeroFillTotal  = 16 // missing articles one session may cover with zeros in all
)

// missingBudget caps how many missing articles a session covers with zeros before it gives up.
type missingBudget struct {
	mu       sync.Mutex
	filled   int
	exceeded bool
	notified bool
	onExceed func()
}

func (b *missingBudget) take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.filled >= usenetMaxZeroFillTotal {
		return false
	}
	b.filled++
	return true
}

func (b *missingBudget) giveBack() {
	b.mu.Lock()
	if b.filled > 0 {
		b.filled--
	}
	b.mu.Unlock()
}

func (b *missingBudget) trip() {
	b.mu.Lock()
	b.exceeded = true
	fn := b.onExceed
	if fn == nil || b.notified {
		b.mu.Unlock()
		return
	}
	b.notified = true
	b.mu.Unlock()
	fn()
}

func (b *missingBudget) isExceeded() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.exceeded
}

func (b *missingBudget) setOnExceed(fn func()) {
	b.mu.Lock()
	b.onExceed = fn
	fire := fn != nil && b.exceeded && !b.notified
	if fire {
		b.notified = true
	}
	b.mu.Unlock()
	if fire {
		fn()
	}
}

// ArticleFetcher abstracts multi-provider NNTP STAT and BODY operations.
type ArticleFetcher interface {
	Stat(ctx context.Context, messageID string) (bool, error)
	FetchBody(ctx context.Context, messageID string) ([]byte, error)
}

// PoolChainFetcher queries a prioritized list of nntp.Pools (primary first, backups on 430)
// while keeping dedicated playhead slots free from background prefetch traffic.
type PoolChainFetcher struct {
	pools       []*nntp.Pool
	prefetchSem chan struct{}
	closeOnce   sync.Once
}

// Close releases all underlying NNTP connection pools cleanly.
func (f *PoolChainFetcher) Close() error {
	if f == nil {
		return nil
	}
	f.closeOnce.Do(func() {
		for _, p := range f.pools {
			if p != nil {
				p.Close()
			}
		}
	})
	return nil
}

// NewPoolChainFetcher wraps one or more NNTP pools with bounded prefetch concurrency.
func NewPoolChainFetcher(pools []*nntp.Pool, maxPrefetch int) *PoolChainFetcher {
	if maxPrefetch <= 0 {
		maxPrefetch = usenetMaxPrefetchConns
	}
	return &PoolChainFetcher{
		pools:       append([]*nntp.Pool(nil), pools...),
		prefetchSem: make(chan struct{}, maxPrefetch),
	}
}

func (f *PoolChainFetcher) Stat(ctx context.Context, messageID string) (bool, error) {
	if len(f.pools) == 0 {
		return false, errors.New("no Usenet servers configured")
	}
	var serverErr error
	for _, p := range f.pools {
		sctx, cancel := context.WithTimeout(ctx, usenetStatTimeout)
		ok, err := p.Stat(sctx, messageID)
		cancel()
		if err == nil && ok {
			return true, nil
		}
		if err != nil && !errors.Is(err, nntp.ErrArticleNotFound) && serverErr == nil {
			serverErr = err
		}
	}
	// Missing only when every server said so; a server that failed may still carry the article.
	if serverErr != nil {
		return false, serverErr
	}
	return false, nntp.ErrArticleNotFound
}

func (f *PoolChainFetcher) FetchBody(ctx context.Context, messageID string) ([]byte, error) {
	if len(f.pools) == 0 {
		return nil, errors.New("no Usenet servers configured")
	}
	var serverErr error
	for _, p := range f.pools {
		bctx, cancel := context.WithTimeout(ctx, usenetBodyTimeout)
		body, err := p.FetchBody(bctx, messageID)
		cancel()
		if err == nil {
			return body, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !errors.Is(err, nntp.ErrArticleNotFound) && serverErr == nil {
			serverErr = err
		}
	}
	if serverErr != nil {
		return nil, serverErr
	}
	return nil, nntp.ErrArticleNotFound
}

type segSpan struct {
	msgID  string
	segNum int
	begin  int64 // 0-based inclusive decoded byte offset
	end    int64 // 0-based exclusive decoded byte offset
	exact  bool  // true once confirmed from decoded =ypart / =ybegin
}

// nzbVirtualFile maps a single NZBFile's yEnc segments into a random-access io.ReaderAt
// using exact decoded =ypart byte ranges backed by a portable rolling ChunkCache.
type nzbVirtualFile struct {
	fileIdx       int
	filename      string
	articleName   string // name the first article gives; the post's subject may say something else
	fetcher       ArticleFetcher
	cache         *ChunkCache
	sessCtx       context.Context
	prefetchSem   chan struct{}
	mu            sync.Mutex
	totalSize     int64
	exactFileSize int64
	segSize       int64
	spans         []segSpan
	inflight      map[int]chan struct{}
	zeroFilled    map[int]struct{}
	missing       *missingBudget
}

// reserveZeroFill records segIdx as covered with zeros unless that would pass the session's limits.
func (vf *nzbVirtualFile) reserveZeroFill(segIdx int) bool {
	vf.mu.Lock()
	defer vf.mu.Unlock()
	if _, done := vf.zeroFilled[segIdx]; done {
		return true
	}
	run := 1
	for i := segIdx - 1; i >= 0; i-- {
		if _, ok := vf.zeroFilled[i]; !ok {
			break
		}
		run++
	}
	for i := segIdx + 1; i < len(vf.spans); i++ {
		if _, ok := vf.zeroFilled[i]; !ok {
			break
		}
		run++
	}
	if run > usenetMaxZeroFillRun || !vf.missing.take() {
		return false
	}
	vf.zeroFilled[segIdx] = struct{}{}
	return true
}

func (vf *nzbVirtualFile) releaseZeroFill(segIdx int) {
	vf.mu.Lock()
	_, done := vf.zeroFilled[segIdx]
	delete(vf.zeroFilled, segIdx)
	vf.mu.Unlock()
	if done {
		vf.missing.giveBack()
	}
}

func (vf *nzbVirtualFile) getTotalSize() int64 {
	vf.mu.Lock()
	sz := vf.totalSize
	vf.mu.Unlock()
	return sz
}

func cacheKeyForSegment(fileIdx, segIdx int) int64 {
	return (int64(fileIdx) << 32) | int64(segIdx)
}

func newNZBVirtualFile(ctx context.Context, fileIdx int, nf nntp.NZBFile, fetcher ArticleFetcher, cache *ChunkCache) (*nzbVirtualFile, error) {
	if len(nf.Segments) == 0 {
		return nil, errors.New("NZB file has no segments")
	}
	var pfSem chan struct{}
	if pc, ok := fetcher.(*PoolChainFetcher); ok && pc.prefetchSem != nil {
		pfSem = pc.prefetchSem
	} else {
		pfSem = make(chan struct{}, usenetMaxPrefetchConns)
	}
	vf := &nzbVirtualFile{
		fileIdx:     fileIdx,
		filename:    nf.Filename,
		fetcher:     fetcher,
		cache:       cache,
		prefetchSem: pfSem,
		spans:       make([]segSpan, len(nf.Segments)),
		inflight:    make(map[int]chan struct{}),
		zeroFilled:  make(map[int]struct{}),
		missing:     &missingBudget{},
	}
	for i, s := range nf.Segments {
		vf.spans[i].msgID = s.MessageID
		if s.Number > 0 {
			vf.spans[i].segNum = s.Number
		} else {
			vf.spans[i].segNum = i + 1
		}
	}

	// Fetch and decode segment 0 immediately to learn the authoritative decoded file size (=ybegin size)
	// and true decoded segment size (=ypart end - begin + 1), eliminating yEnc 2-4% XML offset drift.
	// OpenUsenetSession pins only the true head and tail segments once the final file/volume order is known.
	part0, err := vf.fetchAndDecodeSegment(ctx, 0, false)
	if err != nil {
		return nil, fmt.Errorf("probe first NZB segment: %w", err)
	}
	vf.articleName = part0.Name
	if vf.filename == "" || (!isPlayableVideoExt(vf.filename) && isPlayableVideoExt(part0.Name)) {
		vf.filename = part0.Name
	}
	decoded0 := int64(len(part0.Data))
	total := part0.FileSize
	if total <= 0 {
		total = decoded0
	}
	vf.totalSize = total
	vf.segSize = decoded0
	if vf.segSize <= 0 {
		vf.segSize = 1
	}

	// Initialize remaining segment spans from exact decoded segment size (self-corrected on each fetch).
	var cursor int64
	for i := range vf.spans {
		if i == 0 {
			b, e := decodedPartRange(part0, 0)
			vf.spans[0].begin = b
			vf.spans[0].end = e
			vf.spans[0].exact = true
			cursor = e
			continue
		}
		start := cursor
		end := min(start+vf.segSize, vf.totalSize)
		if end < start {
			end = start
		}
		vf.spans[i].begin = start
		vf.spans[i].end = end
		cursor = end
	}
	return vf, nil
}

func decodedPartRange(p *nntp.YEncPart, fallbackStart int64) (int64, int64) {
	if p.Begin > 0 && p.End >= p.Begin {
		// yEnc =ypart begin/end are 1-based inclusive.
		return p.Begin - 1, p.End
	}
	return fallbackStart, fallbackStart + int64(len(p.Data))
}

func (vf *nzbVirtualFile) fetchAndDecodeSegment(ctx context.Context, segIdx int, pin bool) (*nntp.YEncPart, error) {
	started := time.Now()
	msgID := vf.spans[segIdx].msgID
	raw, err := vf.fetcher.FetchBody(ctx, msgID)
	took := time.Since(started)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("ondemand usenet segment fetch failed",
				"file", vf.filename, "seg", segIdx, "total_segs", len(vf.spans),
				"took_ms", took.Milliseconds(), "err", err)
		}
		// Tolerate a few missing mid-file articles (430/DMCA) by zero-filling their spans so
		// FFmpeg's +discardcorrupt glides past a brief glitch instead of aborting the whole stream.
		// Head (seg 0) and tail (container headers/Cues/moov) remain strictly required.
		if errors.Is(err, nntp.ErrArticleNotFound) && segIdx > 0 && segIdx < len(vf.spans)-1 {
			vf.mu.Lock()
			sp := vf.spans[segIdx]
			sz := sp.end - sp.begin
			if sz <= 0 || sz > vf.segSize {
				sz = vf.segSize
			}
			total := vf.totalSize
			vf.mu.Unlock()
			if sz > 0 && sz <= 4<<20 {
				if !vf.reserveZeroFill(segIdx) {
					vf.missing.trip()
					return nil, fmt.Errorf("%w: segment %d of %d", ErrMissingArticles, segIdx+1, len(vf.spans))
				}
				zeros := make([]byte, sz)
				key := cacheKeyForSegment(vf.fileIdx, segIdx)
				if perr := vf.cache.Put(key, zeros); perr != nil {
					vf.releaseZeroFill(segIdx)
				} else {
					vf.mu.Lock()
					if vf.spans[segIdx].end-vf.spans[segIdx].begin > sz {
						vf.spans[segIdx].end = vf.spans[segIdx].begin + sz
					}
					vf.mu.Unlock()
					slog.Warn("ondemand usenet zero-filled missing mid-file segment",
						"file", vf.filename, "seg", segIdx, "bytes", sz)
					return &nntp.YEncPart{
						Name:     vf.filename,
						FileSize: total,
						Begin:    sp.begin + 1,
						End:      sp.begin + sz,
						Data:     zeros,
					}, nil
				}
			}
		}
		return nil, err
	}
	if took > 2*time.Second {
		slog.Warn("ondemand usenet slow segment",
			"file", vf.filename, "seg", segIdx, "total_segs", len(vf.spans),
			"bytes", len(raw), "took_ms", took.Milliseconds())
	}
	part, err := nntp.DecodeYEnc(raw)
	if err != nil {
		slog.Warn("ondemand usenet yEnc decode failed",
			"file", vf.filename, "seg", segIdx, "err", err)
		return nil, fmt.Errorf("decode yEnc segment %d: %w", segIdx, err)
	}
	vf.mu.Lock()
	expectedPart := vf.spans[segIdx].segNum
	expectedSize := vf.exactFileSize
	vf.mu.Unlock()
	// The first article is what names the file, so articleName is still empty for it.
	if err := nntp.ValidateYEncSegment(part, expectedPart, vf.articleName, expectedSize); err != nil {
		slog.Warn("ondemand usenet segment validation failed",
			"file", vf.filename, "seg", segIdx, "err", err)
		return nil, fmt.Errorf("validate yEnc segment %d: %w", segIdx, err)
	}
	// Update exact span offsets BEFORE placing the segment in cache so concurrent ensureSegment
	// callers never observe vf.cache.Has(key) == true while spans[segIdx] still holds estimates.
	vf.mu.Lock()
	b, e := decodedPartRange(part, vf.spans[segIdx].begin)
	vf.spans[segIdx].begin = b
	vf.spans[segIdx].end = e
	vf.spans[segIdx].exact = true
	if part.FileSize > 0 && vf.exactFileSize == 0 {
		vf.exactFileSize = part.FileSize
	}
	if part.FileSize > vf.totalSize {
		vf.totalSize = part.FileSize
	}
	// Re-align any non-exact neighbor spans right after segIdx to keep offsets monotonic.
	cursor := e
	for j := segIdx + 1; j < len(vf.spans) && !vf.spans[j].exact; j++ {
		vf.spans[j].begin = cursor
		end := min(cursor+vf.segSize, vf.totalSize)
		if end < cursor {
			end = cursor
		}
		vf.spans[j].end = end
		cursor = end
	}
	vf.mu.Unlock()
	key := cacheKeyForSegment(vf.fileIdx, segIdx)
	if pin {
		vf.cache.Pin(key)
	}
	if err := vf.cache.Put(key, part.Data); err != nil {
		return nil, err
	}
	return part, nil
}

func (vf *nzbVirtualFile) ensureSegment(ctx context.Context, segIdx int) error {
	key := cacheKeyForSegment(vf.fileIdx, segIdx)
	if vf.cache.Has(key) {
		return nil
	}
	for {
		vf.mu.Lock()
		if vf.cache.Has(key) {
			vf.mu.Unlock()
			return nil
		}
		if ch, busy := vf.inflight[segIdx]; busy {
			vf.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ch:
			}
			continue
		}
		ch := make(chan struct{})
		vf.inflight[segIdx] = ch
		vf.mu.Unlock()

		_, err := vf.fetchAndDecodeSegment(ctx, segIdx, false)
		vf.mu.Lock()
		delete(vf.inflight, segIdx)
		close(ch)
		vf.mu.Unlock()
		return err
	}
}

func (vf *nzbVirtualFile) segmentForOffset(off int64) (int, int64, int64, bool) {
	vf.mu.Lock()
	defer vf.mu.Unlock()
	if off < 0 || off >= vf.totalSize || len(vf.spans) == 0 {
		return -1, 0, 0, false
	}
	idx := sort.Search(len(vf.spans), func(i int) bool {
		return vf.spans[i].end > off
	})
	if idx >= len(vf.spans) {
		idx = len(vf.spans) - 1
	}
	sp := vf.spans[idx]
	if off < sp.begin || off >= sp.end {
		// Fall back to linear scan if self-correction shifted a neighbor span.
		for i, s := range vf.spans {
			if off >= s.begin && off < s.end {
				return i, s.begin, s.end, true
			}
		}
		return -1, 0, 0, false
	}
	return idx, sp.begin, sp.end, true
}

// triggerPrefetch launches bounded non-blocking background fetches for the next ahead segments
// ahead of segIdx so sequential playback never stalls on single-segment NNTP round-trips.
func (vf *nzbVirtualFile) triggerPrefetch(segIdx, ahead int) {
	pctx := vf.sessCtx
	if ahead <= 0 || pctx == nil || pctx.Err() != nil || vf.prefetchSem == nil {
		return
	}
	end := min(segIdx+1+ahead, len(vf.spans))
	for next := segIdx + 1; next < end; next++ {
		key := cacheKeyForSegment(vf.fileIdx, next)
		if vf.cache.Has(key) {
			continue
		}
		vf.mu.Lock()
		_, busy := vf.inflight[next]
		vf.mu.Unlock()
		if busy {
			continue
		}
		select {
		case vf.prefetchSem <- struct{}{}:
			idx := next
			go func() {
				defer func() { <-vf.prefetchSem }()
				if pctx.Err() != nil {
					return
				}
				// PoolChainFetcher applies per-provider timeouts internally, so passing pctx
				// directly allows backup Usenet servers to be tried if the primary times out.
				_ = vf.ensureSegment(pctx, idx)
			}()
		default:
			// Prefetch workers already saturated; playhead reads still run unblocked.
			return
		}
	}
}

// ReadAtContext reads len(p) bytes at decoded file offset off without triggering speculative readahead.
func (vf *nzbVirtualFile) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	return vf.readAtWithPrefetch(ctx, p, off, 0)
}

func (vf *nzbVirtualFile) readAtWithPrefetch(ctx context.Context, p []byte, off int64, prefetchAhead int) (int, error) {
	if off >= vf.getTotalSize() {
		return 0, io.EOF
	}
	totalRead := 0
	evictRetries := 0
	for totalRead < len(p) && off < vf.getTotalSize() {
		segIdx, begin, end, ok := vf.segmentForOffset(off)
		if !ok {
			if totalRead > 0 {
				return totalRead, nil
			}
			return 0, io.EOF
		}
		if prefetchAhead > 0 {
			vf.triggerPrefetch(segIdx, prefetchAhead)
		}
		if err := vf.ensureSegment(ctx, segIdx); err != nil {
			if totalRead > 0 {
				return totalRead, nil
			}
			return 0, err
		}
		// Refresh exact span after fetch in case =ypart shifted boundaries.
		vf.mu.Lock()
		sp := vf.spans[segIdx]
		vf.mu.Unlock()
		if off < sp.begin || off >= sp.end {
			// Self-corrected span no longer covers off; re-locate cleanly.
			segIdx, begin, end, ok = vf.segmentForOffset(off)
			if !ok {
				break
			}
			if err := vf.ensureSegment(ctx, segIdx); err != nil {
				if totalRead > 0 {
					return totalRead, nil
				}
				return 0, err
			}
			vf.mu.Lock()
			sp = vf.spans[segIdx]
			vf.mu.Unlock()
		}
		begin, end = sp.begin, sp.end
		inSegOff := off - begin
		avail := int(min(int64(len(p)-totalRead), end-off))
		if avail <= 0 {
			break
		}
		key := cacheKeyForSegment(vf.fileIdx, segIdx)
		n, err := vf.cache.ReadAt(key, p[totalRead:totalRead+avail], inSegOff)
		if errors.Is(err, ErrChunkNotFound) {
			evictRetries++
			if evictRetries > 3 {
				if totalRead > 0 {
					return totalRead, nil
				}
				return 0, fmt.Errorf("segment %d evicted repeatedly under cache pressure", segIdx)
			}
			// Re-fetch cleanly if evicted between ensureSegment and ReadAt.
			continue
		}
		evictRetries = 0
		if err != nil && !errors.Is(err, io.EOF) {
			if totalRead > 0 {
				return totalRead, nil
			}
			return 0, err
		}
		if n == 0 {
			if totalRead > 0 {
				return totalRead, nil
			}
			if off >= vf.getTotalSize() {
				return 0, io.EOF
			}
			return 0, io.ErrUnexpectedEOF
		}
		totalRead += n
		off += int64(n)
	}
	if totalRead == 0 && len(p) > 0 {
		if off >= vf.getTotalSize() {
			return 0, io.EOF
		}
		return 0, io.ErrUnexpectedEOF
	}
	return totalRead, nil
}

type ctxReaderAt struct {
	vf  *nzbVirtualFile
	ctx context.Context
}

func (r ctxReaderAt) ReadAt(p []byte, off int64) (int, error) {
	return r.vf.ReadAtContext(r.ctx, p, off)
}

// ReadAt satisfies io.ReaderAt (used by unpack.ProbeRARStreamEntries on already-cached header bytes).
func (vf *nzbVirtualFile) ReadAt(p []byte, off int64) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), usenetBodyTimeout)
	defer cancel()
	return vf.ReadAtContext(ctx, p, off)
}

type virtualSlice struct {
	vf         *nzbVirtualFile
	volOffset  int64 // offset inside vf
	length     int64
	logicalOff int64 // offset in the logical video stream
}

// UsenetSession exposes a direct video NZB or multi-volume Store-mode RAR4/RAR5 archive as
// concurrent-safe io.ReadSeekCloser cursors backed by a rolling ChunkCache.
type UsenetSession struct {
	fileName   string
	fileSize   int64
	isRAR      bool
	missing    *missingBudget
	slices     []virtualSlice
	cache      *ChunkCache
	fetcher    ArticleFetcher
	sessCtx    context.Context
	sessCancel context.CancelFunc
	onTouch    func()
	lastTouch  atomic.Int64
	mu         sync.Mutex
	closed     bool
}

// SetOnActivity registers a throttled callback invoked during active reads to keep session idle timers fresh.
func (s *UsenetSession) SetOnActivity(fn func()) {
	s.mu.Lock()
	s.onTouch = fn
	s.mu.Unlock()
}

// SetOnMissingArticles registers a callback run once when too many articles are missing to keep playing.
func (s *UsenetSession) SetOnMissingArticles(fn func()) {
	if s.missing != nil {
		s.missing.setOnExceed(fn)
	}
}

// MissingArticlesExceeded reports whether reads now fail with ErrMissingArticles.
func (s *UsenetSession) MissingArticlesExceeded() bool {
	return s.missing != nil && s.missing.isExceeded()
}

func (s *UsenetSession) noteActivity() {
	now := time.Now().Unix()
	prev := s.lastTouch.Load()
	if now-prev < 2 || !s.lastTouch.CompareAndSwap(prev, now) {
		return
	}
	s.mu.Lock()
	fn := s.onTouch
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

var (
	reRARPartNum = regexp.MustCompile(`(?i)\.part(\d+)\.rar$`)
	reRAROldExt  = regexp.MustCompile(`(?i)\.r(\d{2,3})$`)
)

func isIgnoredNZBAuxiliary(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.HasSuffix(low, ".par2"),
		strings.HasSuffix(low, ".nfo"),
		strings.HasSuffix(low, ".sfv"),
		strings.HasSuffix(low, ".txt"),
		strings.HasSuffix(low, ".jpg"),
		strings.HasSuffix(low, ".jpeg"),
		strings.HasSuffix(low, ".png"),
		strings.HasSuffix(low, ".srr"),
		strings.HasSuffix(low, ".nzb"),
		strings.HasSuffix(low, ".url"):
		return true
	}
	return false
}

func isPlayableVideoExt(name string) bool {
	switch strings.ToLower(path.Ext(strings.TrimSpace(name))) {
	case ".mkv", ".mp4", ".m4v", ".mov", ".webm":
		return true
	default:
		return false
	}
}

func sniffVideoExt(head []byte) string {
	// Matroska / WebM EBML header: 0x1A 0x45 0xDF 0xA3
	if len(head) >= 4 && head[0] == 0x1a && head[1] == 0x45 && head[2] == 0xdf && head[3] == 0xa3 {
		return ".mkv"
	}
	// ISO BMFF (MP4/MOV): bytes 4..8 == "ftyp"
	if len(head) >= 12 && bytes.Equal(head[4:8], []byte("ftyp")) {
		return ".mp4"
	}
	return ""
}

// rarNoOrder is the place of a name that carries no volume number.
const rarNoOrder = 1000000

func rarNameOrderKey(name string) (int, string) {
	low := strings.ToLower(name)
	if m := reRARPartNum.FindStringSubmatch(low); len(m) == 2 {
		n, _ := strconv.Atoi(m[1])
		return n, low
	}
	if strings.HasSuffix(low, ".rar") {
		return 0, low
	}
	if m := reRAROldExt.FindStringSubmatch(low); len(m) == 2 {
		n, _ := strconv.Atoi(m[1])
		return n + 1, low
	}
	return rarNoOrder, low
}

// Limits on the files a release's archives may list, so a hostile one cannot fill the memory.
const (
	maxRAREntriesPerVolume  = 2000
	maxRAREntriesPerRelease = 10000
)

var errTooManyRAREntries = fmt.Errorf("%w: the archive lists too many files", ErrNoStreamableVideo)

// useArticleNamesForOrder reports whether the names inside the articles give every volume its own place.
func useArticleNamesForOrder(vfs []*nzbVirtualFile) bool {
	seen := make(map[int]bool, len(vfs))
	for _, vf := range vfs {
		n, _ := rarNameOrderKey(vf.articleName)
		if n >= rarNoOrder || seen[n] {
			return false
		}
		seen[n] = true
	}
	return true
}

// OpenUsenetSession parses nzbData, validates streamability (direct video or Store-mode RAR4/RAR5),
// builds exact decoded =ypart and RAR data-slice maps, and returns a ready UsenetSession.
func OpenUsenetSession(ctx context.Context, nzbData []byte, fetcher ArticleFetcher, cache *ChunkCache) (*UsenetSession, error) {
	if fetcher == nil {
		return nil, errors.New("Usenet fetcher is required")
	}
	if cache == nil {
		return nil, errors.New("stream chunk cache is required")
	}
	doc, err := nntp.ParseNZB(nzbData)
	if err != nil {
		return nil, err
	}

	var contentFiles []nntp.NZBFile
	for _, f := range doc.Files {
		if len(f.Segments) == 0 || isIgnoredNZBAuxiliary(f.Filename) {
			continue
		}
		contentFiles = append(contentFiles, f)
	}
	if len(contentFiles) == 0 {
		return nil, ErrNoStreamableVideo
	}

	// Check if there is a direct playable video file first (by name or largest file magic).
	sort.SliceStable(contentFiles, func(i, j int) bool {
		return contentFiles[i].TotalBytes > contentFiles[j].TotalBytes
	})
	firstVF, err := newNZBVirtualFile(ctx, 0, contentFiles[0], fetcher, cache)
	if err != nil {
		return nil, err
	}
	missing := firstVF.missing
	var magic [32]byte
	mn, _ := firstVF.ReadAtContext(ctx, magic[:], 0)
	if sniffed := sniffVideoExt(magic[:mn]); sniffed != "" || isPlayableVideoExt(firstVF.filename) {
		name := firstVF.filename
		if !isPlayableVideoExt(name) {
			if sniffed == "" {
				sniffed = ".mkv"
			}
			name = "stream" + sniffed
		}
		// Pin head and tail segments so FFmpeg container headers/moov/Cues never evict, and pre-fetch tail.
		cache.Pin(cacheKeyForSegment(firstVF.fileIdx, 0))
		if len(firstVF.spans) > 1 {
			cache.Pin(cacheKeyForSegment(firstVF.fileIdx, len(firstVF.spans)-1))
			_ = firstVF.ensureSegment(ctx, len(firstVF.spans)-1)
		}
		sessCtx, sessCancel := context.WithCancel(context.Background())
		firstVF.sessCtx = sessCtx
		slog.Info("ondemand usenet session opened",
			"file", name, "size_mb", firstVF.totalSize>>20, "segments", len(firstVF.spans), "is_rar", false)
		return &UsenetSession{
			fileName:   name,
			fileSize:   firstVF.totalSize,
			isRAR:      false,
			missing:    missing,
			fetcher:    fetcher,
			sessCtx:    sessCtx,
			sessCancel: sessCancel,
			slices: []virtualSlice{{
				vf:         firstVF,
				volOffset:  0,
				length:     firstVF.totalSize,
				logicalOff: 0,
			}},
			cache: cache,
		}, nil
	}

	// Otherwise inspect as single or multi-volume RAR4 / RAR5 (supports obfuscated filenames via magic bytes).
	type probedVol struct {
		vf   *nzbVirtualFile
		meta unpack.RARStreamVolume
	}
	var vols []probedVol
	var entryCount atomic.Int64
	var tooMany atomic.Bool
	if m0 := unpack.ProbeRARStreamEntries(ctxReaderAt{vf: firstVF, ctx: ctx}, firstVF.totalSize); m0.Version > 0 {
		if m0.HeaderEncrypted {
			return nil, ErrEncryptedArchive
		}
		if len(m0.Entries) > maxRAREntriesPerVolume {
			return nil, errTooManyRAREntries
		}
		entryCount.Add(int64(len(m0.Entries)))
		vols = append(vols, probedVol{vf: firstVF, meta: m0})
	}
	const maxOnDemandProbeFiles = 300
	if len(contentFiles) > maxOnDemandProbeFiles {
		return nil, fmt.Errorf("%w: release contains too many files (%d) to stream on demand", ErrNoStreamableVideo, len(contentFiles))
	}
	if len(contentFiles) > 1 {
		// Probe multi-volume RAR headers concurrently (bounded to 8 in-flight) so 50+ volume
		// releases open in a couple of seconds instead of timing out sequentially.
		type probeOut struct {
			vf   *nzbVirtualFile
			meta unpack.RARStreamVolume
			err  error
		}
		outs := make([]probeOut, len(contentFiles)-1)
		sem := make(chan struct{}, 8)
		var wg sync.WaitGroup
		probeCtx, cancelProbe := context.WithCancel(ctx)
		defer cancelProbe()
		for i := 1; i < len(contentFiles); i++ {
			wg.Add(1)
			go func(idx int, cf nntp.NZBFile) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-probeCtx.Done():
					outs[idx-1].err = probeCtx.Err()
					return
				}
				vf, verr := newNZBVirtualFile(probeCtx, idx, cf, fetcher, cache)
				if verr != nil {
					outs[idx-1].err = verr
					cancelProbe()
					return
				}
				vf.missing = missing
				m := unpack.ProbeRARStreamEntries(ctxReaderAt{vf: vf, ctx: probeCtx}, vf.totalSize)
				if m.HeaderEncrypted {
					outs[idx-1].err = ErrEncryptedArchive
					cancelProbe()
					return
				}
				if len(m.Entries) > maxRAREntriesPerVolume ||
					entryCount.Add(int64(len(m.Entries))) > maxRAREntriesPerRelease {
					tooMany.Store(true)
					cancelProbe()
					return
				}
				outs[idx-1] = probeOut{vf: vf, meta: m}
			}(i, contentFiles[i])
		}
		wg.Wait()
		if tooMany.Load() {
			return nil, errTooManyRAREntries
		}
		for _, o := range outs {
			if o.err != nil {
				return nil, o.err
			}
			if o.meta.Version > 0 && o.vf != nil {
				vols = append(vols, probedVol{vf: o.vf, meta: o.meta})
			}
		}
	}
	if len(vols) == 0 {
		return nil, ErrNoStreamableVideo
	}

	// Sort RAR volumes accurately: prefer explicit RAR5/RAR4 VolumeNumber, else filename order.
	volFiles := make([]*nzbVirtualFile, len(vols))
	for i := range vols {
		volFiles[i] = vols[i].vf
	}
	orderName := func(vf *nzbVirtualFile) string { return vf.filename }
	if useArticleNamesForOrder(volFiles) {
		orderName = func(vf *nzbVirtualFile) string { return vf.articleName }
	}
	sort.SliceStable(vols, func(i, j int) bool {
		vi, vj := vols[i].meta.VolumeNumber, vols[j].meta.VolumeNumber
		if vi >= 0 && vj >= 0 && vi != vj {
			return vi < vj
		}
		ki, ni := rarNameOrderKey(orderName(vols[i].vf))
		kj, nj := rarNameOrderKey(orderName(vols[j].vf))
		if ki != kj {
			return ki < kj
		}
		return ni < nj
	})

	// Pin only the first segment of the first volume and the last segment of the final volume so
	// container headers and trailing Cues/moov stay resident without pinning hundreds of middle volumes.
	firstVol := vols[0].vf
	lastVol := vols[len(vols)-1].vf
	cache.Pin(cacheKeyForSegment(firstVol.fileIdx, 0))
	if len(lastVol.spans) > 0 {
		cache.Pin(cacheKeyForSegment(lastVol.fileIdx, len(lastVol.spans)-1))
	}

	// Pick the primary video entry across volumes (largest playable entry; fallback to largest entry
	// when filenames are obfuscated inside the archive).
	type candidateEntry struct {
		name         string
		unpackedSize int64
		storeOK      bool
		encrypted    bool
		slices       []virtualSlice
	}
	byName := map[string]*candidateEntry{}
	var orderNames []string

	for _, vol := range vols {
		for _, ent := range vol.meta.Entries {
			ce, ok := byName[ent.Name]
			if !ok {
				ce = &candidateEntry{
					name:         ent.Name,
					unpackedSize: ent.UnpackedSize,
					storeOK:      true,
				}
				byName[ent.Name] = ce
				orderNames = append(orderNames, ent.Name)
			}
			if ent.Encrypted {
				ce.encrypted = true
			}
			if !ent.StoreMode {
				ce.storeOK = false
			}
			if ent.UnpackedSize > ce.unpackedSize {
				ce.unpackedSize = ent.UnpackedSize
			}
			if ent.PackedSize > 0 {
				ce.slices = append(ce.slices, virtualSlice{
					vf:        vol.vf,
					volOffset: ent.DataOffset,
					length:    ent.PackedSize,
				})
			}
		}
	}

	var best *candidateEntry
	var sawCompressed, sawEncrypted bool
	for _, nm := range orderNames {
		ce := byName[nm]
		if ce.encrypted {
			sawEncrypted = true
			continue
		}
		if !ce.storeOK {
			sawCompressed = true
			continue
		}
		if best == nil || (isPlayableVideoExt(ce.name) && !isPlayableVideoExt(best.name)) ||
			(isPlayableVideoExt(ce.name) == isPlayableVideoExt(best.name) && ce.unpackedSize > best.unpackedSize) {
			best = ce
		}
	}
	if best == nil {
		if sawEncrypted {
			return nil, ErrEncryptedArchive
		}
		if sawCompressed {
			return nil, ErrCompressedArchive
		}
		return nil, ErrNoStreamableVideo
	}

	var logical int64
	for i := range best.slices {
		best.slices[i].logicalOff = logical
		logical += best.slices[i].length
	}
	if logical <= 0 {
		return nil, ErrNoStreamableVideo
	}

	// Resolve obfuscated inner filename via container magic bytes if needed.
	finalName := path.Base(strings.ReplaceAll(best.name, "\\", "/"))
	if !isPlayableVideoExt(finalName) {
		var hbuf [32]byte
		hn, _ := best.slices[0].vf.ReadAtContext(ctx, hbuf[:], best.slices[0].volOffset)
		if ext := sniffVideoExt(hbuf[:hn]); ext != "" {
			finalName = strings.TrimSuffix(finalName, path.Ext(finalName)) + ext
		} else {
			return nil, ErrNoStreamableVideo
		}
	}

	sessCtx, sessCancel := context.WithCancel(context.Background())
	for _, sl := range best.slices {
		if sl.vf != nil {
			sl.vf.sessCtx = sessCtx
		}
	}
	slog.Info("ondemand usenet session opened",
		"file", finalName, "size_mb", logical>>20, "rar_slices", len(best.slices), "is_rar", true)
	return &UsenetSession{
		fileName:   finalName,
		fileSize:   logical,
		isRAR:      true,
		missing:    missing,
		fetcher:    fetcher,
		sessCtx:    sessCtx,
		sessCancel: sessCancel,
		slices:     best.slices,
		cache:      cache,
	}, nil
}

// FileName returns the resolved video filename.
func (s *UsenetSession) FileName() string { return s.fileName }

// FileSize returns the exact logical byte size of the playable video stream.
func (s *UsenetSession) FileSize() int64 { return s.fileSize }

// IsRAR reports whether this stream is reading directly from a Store-mode RAR archive.
func (s *UsenetSession) IsRAR() bool { return s.isRAR }

// Close closes the session, releases its NNTP connection pools, and removes its rolling cache.
func (s *UsenetSession) Close() error {
	s.mu.Lock()
	s.closed = true
	cancel := s.sessCancel
	fetcher := s.fetcher
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if c, ok := fetcher.(io.Closer); ok {
		_ = c.Close()
	}
	if s.cache != nil {
		return s.cache.Close()
	}
	return nil
}

// OpenReader returns a fresh concurrent-safe io.ReadSeekCloser over the Usenet video stream.
func (s *UsenetSession) OpenReader(ctx context.Context) (io.ReadSeekCloser, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, ErrCacheClosed
	}
	return &usenetReader{ctx: ctx, s: s}, nil
}

type usenetReader struct {
	ctx      context.Context
	s        *UsenetSession
	pos      int64
	seqBytes int64
	closed   bool
}

func (r *usenetReader) Seek(offset int64, whence int) (int64, error) {
	if r.closed {
		return 0, ErrCacheClosed
	}
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = r.pos + offset
	case io.SeekEnd:
		next = r.s.fileSize + offset
	default:
		return 0, errors.New("invalid seek whence")
	}
	if next < 0 {
		return 0, errors.New("negative seek offset")
	}
	if next != r.pos {
		r.seqBytes = 0
	}
	r.pos = next
	return r.pos, nil
}

func (r *usenetReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, ErrCacheClosed
	}
	if r.pos >= r.s.fileSize {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	// Only enable aggressive speculative prefetch after a cursor has read >= 256 KiB sequentially,
	// so short ffprobe / Cues / header range requests never waste NNTP pool slots.
	prefetchAhead := 0
	if r.seqBytes >= 256<<10 {
		prefetchAhead = usenetPrefetchAheadSegs
	} else if r.seqBytes >= 64<<10 {
		prefetchAhead = 4
	}
	total := 0
	for total < len(p) && r.pos < r.s.fileSize {
		idx := sort.Search(len(r.s.slices), func(i int) bool {
			return r.s.slices[i].logicalOff+r.s.slices[i].length > r.pos
		})
		if idx >= len(r.s.slices) {
			break
		}
		sl := r.s.slices[idx]
		inSlice := r.pos - sl.logicalOff
		want := int(min(int64(len(p)-total), sl.length-inSlice))
		if want <= 0 {
			break
		}
		n, err := sl.vf.readAtWithPrefetch(r.ctx, p[total:total+want], sl.volOffset+inSlice, prefetchAhead)
		if n > 0 {
			total += n
			r.pos += int64(n)
			r.seqBytes += int64(n)
			r.s.noteActivity()
		}
		if err != nil {
			if total > 0 {
				return total, nil
			}
			return 0, err
		}
		if n == 0 {
			if total > 0 {
				return total, nil
			}
			if r.pos >= r.s.fileSize {
				return 0, io.EOF
			}
			return 0, io.ErrUnexpectedEOF
		}
	}
	if total == 0 && len(p) > 0 {
		if r.pos >= r.s.fileSize {
			return 0, io.EOF
		}
		return 0, io.ErrUnexpectedEOF
	}
	return total, nil
}

func (r *usenetReader) Close() error {
	r.closed = true
	return nil
}
