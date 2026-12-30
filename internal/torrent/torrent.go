package torrent

import (
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vibarr/vibarr/internal/diagnostics"
)

const (
	maxPartialBytes    = 64 << 20
	maxKnownPeers      = 1000
	maxConcurrentDials = 16
	uploadSlots        = 8
	stalledRequestAge  = 45 * time.Second
	metaRequestAge     = 20 * time.Second
	pexEvery           = 60 * time.Second
	dialTimeout        = 6 * time.Second
	handshakeTimeout   = 8 * time.Second
	announceRetryMax   = 30 * time.Minute
	stoppedAnnounceMax = 5 * time.Second
	// maxMetadataBytes caps the info dictionary a magnet will accept from peers.
	maxMetadataBytes = MaxTorrentFileBytes
	// defaultMetadataTimeout fails a magnet that gets no metadata from any peer for this long.
	defaultMetadataTimeout = 15 * time.Minute
	// minFreeBytes is the space a download always leaves free on the drive it saves to.
	minFreeBytes = 2 << 30
)

// announceRetryMin is the wait after a first failed announce; it doubles with every further one.
var announceRetryMin = 15 * time.Second

// diskCheckEvery is how often a download looks at the free space while it has nothing to write.
var diskCheckEvery = 5 * time.Second

// idleSlotAfter is how long a download may receive nothing before waiting ones go first.
var idleSlotAfter = 10 * time.Minute

var (
	freeBytes  = diagnostics.FreeBytes
	driveBytes = diagnostics.DiskSpaceBytes
)

const metadataTimeoutMsg = "no peer sent the torrent's metadata in time; the magnet link may be dead"

// Both start with "could not", which marks a problem on this server rather than a bad release.
const (
	filesMissingMsg    = "could not find the downloaded files in the save folder; reconnect the drive and resume, or remove the torrent and add it again"
	filesUnreadableMsg = "could not read the downloaded files: "
)

type partialPiece struct {
	buf          []byte
	state        []uint8 // 0 missing, 1 requested, 2 received
	reqs         []uint8
	got          int
	contributors map[*peerConn]struct{}
}

type candidate struct {
	added   time.Time
	lastTry time.Time
	fails   int
}

// pendingPiece is a fully downloaded piece waiting for the writer to hash and store it.
type pendingPiece struct {
	from []*peerConn
	idx  int
	buf  []byte
}

type torrent struct {
	e    *Engine
	hash InfoHash
	mu   sync.Mutex

	info     *MetaInfo
	store    *storage
	saveDir  string
	name     string
	title    string
	category string
	trackers []string
	webSeeds []string
	stream   *streamState

	have      bitset
	haveCount int
	doneBytes int64
	partial   map[int]*partialPiece
	verifying map[int]bool
	writeQ    []pendingPiece
	writeWake chan struct{}
	// partialLimit bounds the bytes held for pieces being downloaded, hashed or written.
	partialLimit int64
	avail        []int

	metaSize  int
	metaBuf   []byte
	metaGot   []bool
	metaFrom  []*peerConn
	metaFault map[*peerConn]int
	metaReq   []time.Time
	metaSince time.Time
	// metaSilent holds peers that offered metadata but did not deliver when asked.
	metaSilent map[*peerConn]struct{}
	// After metadata assembled from several peers failed its hash, it is fetched from one peer
	// at a time so the next failure names the sender.
	metaStrict bool
	metaSolo   *peerConn
	metaSoloAt time.Time

	peers   map[*peerConn]struct{}
	known   map[netip.AddrPort]*candidate
	dialing int
	// banned holds addresses of peers dropped for sending corrupt data on their own.
	banned map[netip.Addr]struct{}

	paused     bool
	stopped    bool
	queued     bool
	checking   bool
	finalizing bool
	needsCheck bool
	errMsg     string
	vpnBlocked bool
	vpnReason  string
	// lowDisk holds the download while its drive is nearly full.
	lowDisk bool
	// gainAt is when the download last received data, or last could not have received any. idleAt
	// is when it was found to be idle; idleTurn asks the engine to let a waiting one go first.
	gainAt, idleAt time.Time
	idleTurn       bool

	running    atomic.Bool
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	wake       chan struct{}
	started    bool
	sentDone   bool
	limitTicks int

	uploaded   atomic.Int64
	downloaded atomic.Int64

	addedAt     time.Time
	completedAt time.Time
	seedSeconds float64
	lastTick    time.Time
	seedRatio   *float64
	seedMinutes *int

	downRate     float64
	upRate       float64
	lastDown     int64
	lastUp       int64
	trackerSeeds int
	trackerPeers int
	trackerErr   string
}

func newTorrent(e *Engine, hash InfoHash) *torrent {
	return &torrent{
		e: e, hash: hash,
		partial:   map[int]*partialPiece{},
		verifying: map[int]bool{},
		peers:     map[*peerConn]struct{}{},
		known:     map[netip.AddrPort]*candidate{},
		wake:      make(chan struct{}, 1),
		writeWake: make(chan struct{}, 1),
		addedAt:   time.Now(),

		partialLimit: maxPartialBytes,
	}
}

func (t *torrent) runCtx() context.Context {
	if t.ctx != nil {
		return t.ctx
	}
	return context.Background()
}

func (t *torrent) completeLocked() bool {
	return t.info != nil && t.haveCount == t.info.NumPieces() && !t.finalizing
}

func (t *torrent) pexAllowed() bool {
	cfg := t.e.Config()
	if !cfg.EnablePEX {
		return false
	}
	t.mu.Lock()
	private := t.info != nil && t.info.Private
	t.mu.Unlock()
	return !(private && cfg.PrivateOnlyNoPEX)
}

func (t *torrent) stateLocked() string {
	switch {
	case t.errMsg != "":
		return "error"
	case t.paused:
		return "paused"
	case t.stopped:
		return "completed"
	case t.checking:
		return "checking"
	case t.lowDisk:
		return "paused"
	case t.queued:
		return "queued"
	case t.info == nil:
		return "metadata"
	case t.completeLocked():
		return "seeding"
	default:
		return "downloading"
	}
}

// eligibleLocked reports whether the torrent wants to run, ignoring queue limits.
func (t *torrent) eligibleLocked() bool {
	return !t.paused && !t.stopped && t.errMsg == ""
}

func (t *torrent) setInfoLocked(mi *MetaInfo) error {
	if mi.InfoHash != t.hash {
		return errors.New("metadata does not match the infohash")
	}
	var st *storage
	if t.stream == nil {
		if t.saveDir == "" {
			t.saveDir = t.e.saveDir()
		}
		dir, err := t.contentDirLocked()
		if err != nil {
			return err
		}
		var err2 error
		st, err2 = newStorage(dir, mi)
		if err2 != nil {
			return err2
		}
		if t.errMsg == filesMissingMsg && st.AnyFileExists() {
			t.errMsg = ""
		}
	}
	t.info, t.store = mi, st
	if t.name == "" {
		t.name = mi.Name
	}
	if len(t.trackers) == 0 {
		t.trackers = mi.Trackers
	}
	if len(t.webSeeds) == 0 && len(mi.URLList) > 0 {
		t.webSeeds = append([]string(nil), mi.URLList...)
	}
	n := mi.NumPieces()
	if len(t.have) != (n+7)/8 {
		t.have, t.haveCount, t.doneBytes = newBitset(n), 0, 0
	}
	t.avail = make([]int, n)
	t.metaBuf, t.metaGot, t.metaReq = nil, nil, nil
	if t.stream != nil {
		if err := t.initStreamLayoutLocked(mi); err != nil {
			t.info, t.store = nil, nil
			return err
		}
	}
	for p := range t.peers {
		t.adoptPeerBitsLocked(p)
	}
	return nil
}

// contentDirLocked returns the torrent's folder, creating it when needed. A torrent that already
// has data does not create a missing save folder: its drive is probably not connected.
func (t *torrent) contentDirLocked() (string, error) {
	if t.downloaded.Load() > 0 || !t.completedAt.IsZero() {
		root, err := filepath.Abs(t.saveDir)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
			return filepath.Join(root, "torrents", t.hash.Hex()), nil
		}
	}
	return torrentDir(t.saveDir, t.hash)
}

// adoptPeerBitsLocked re-reads a peer's pieces once the piece count is known.
func (t *torrent) adoptPeerBitsLocked(p *peerConn) {
	n := t.info.NumPieces()
	want := (n + 7) / 8
	if len(p.have) > want {
		p.have = p.have[:want]
	} else if len(p.have) < want {
		p.have = append(p.have, make([]byte, want-len(p.have))...)
	}
	if n%8 != 0 && want > 0 {
		p.have[want-1] &= byte(0xff << (8 - uint(n%8)))
	}
	p.haveCount = 0
	for i := 0; i < n; i++ {
		if p.have.get(i) {
			p.haveCount++
			t.avail[i]++
		}
	}
	t.updateInterestLocked(p)
	t.fillRequestsLocked(p)
}

func (t *torrent) onHaveLocked(p *peerConn, idx int) error {
	if t.info != nil {
		if idx < 0 || idx >= t.info.NumPieces() {
			return errBadMessage
		}
		if !p.have.get(idx) {
			p.have.set(idx)
			p.haveCount++
			t.avail[idx]++
		}
		if !t.have.get(idx) && !p.amInterested {
			p.amInterested = true
			p.send(encodeMessage(msgInterested))
		}
		t.fillRequestsLocked(p)
		return nil
	}
	if idx < 0 || idx/8 >= maxPreMetaBitset {
		return errBadMessage
	}
	if need := idx/8 + 1; len(p.have) < need {
		p.have = append(p.have, make([]byte, need-len(p.have))...)
	}
	p.have.set(idx)
	return nil
}

func (t *torrent) onBitfieldLocked(p *peerConn, bits []byte) error {
	if t.info == nil {
		if len(bits) > maxPreMetaBitset {
			return errBadMessage
		}
		p.have = append(bitset(nil), bits...)
		return nil
	}
	n := t.info.NumPieces()
	if len(bits) != (n+7)/8 {
		return errBadMessage
	}
	for i := 0; i < n; i++ {
		if p.have.get(i) {
			t.avail[i]--
		}
	}
	p.have = append(bitset(nil), bits...)
	t.adoptPeerBitsLocked(p)
	return nil
}

func (t *torrent) updateInterestLocked(p *peerConn) {
	if t.info == nil {
		return
	}
	want := false
	if !t.completeLocked() {
		for i := 0; i < t.info.NumPieces(); i++ {
			if p.have.get(i) && !t.have.get(i) {
				want = true
				break
			}
		}
	}
	if want != p.amInterested {
		p.amInterested = want
		if want {
			p.send(encodeMessage(msgInterested))
		} else {
			p.send(encodeMessage(msgNotInterested))
		}
	}
}

func (t *torrent) maybeUnchokeLocked(p *peerConn) {
	if !p.peerInterested || !p.amChoking || t.info == nil || t.haveCount == 0 {
		return
	}
	unchoked := 0
	for q := range t.peers {
		if !q.amChoking {
			unchoked++
		}
	}
	if unchoked < uploadSlots {
		p.amChoking = false
		p.send(encodeMessage(msgUnchoke))
	}
}

func (t *torrent) blockLen(idx, bi int) int {
	size := t.info.PieceSize(idx)
	start := int64(bi) * BlockSize
	return int(min(int64(BlockSize), size-start))
}

// partialBytesLocked counts pieces in memory: downloading, queued for hashing, or being written.
func (t *torrent) partialBytesLocked() int64 {
	var total int64
	for idx := range t.partial {
		total += t.info.PieceSize(idx)
	}
	for idx := range t.verifying {
		total += t.info.PieceSize(idx)
	}
	return total
}

// refillPeersLocked hands free blocks to every connected peer except skip.
func (t *torrent) refillPeersLocked(skip *peerConn) {
	if t.info == nil {
		return
	}
	for q := range t.peers {
		if q != skip {
			t.fillRequestsLocked(q)
		}
	}
}

// fillRequestsLocked keeps up to requestPipeline block requests outstanding to p.
func (t *torrent) fillRequestsLocked(p *peerConn) {
	if t.info == nil || p.peerChoking || !p.amInterested || t.checking || !t.running.Load() || t.vpnBlocked || t.lowDisk {
		return
	}
	now := time.Now()
	for len(p.inflight) < requestPipeline {
		idx, bi, ok := t.pickBlockLocked(p)
		if !ok {
			return
		}
		pp := t.partial[idx]
		if pp.state[bi] == 0 {
			pp.state[bi] = 1
		}
		pp.reqs[bi]++
		begin := bi * BlockSize
		p.inflight[blockKey{idx, begin}] = now
		if len(p.inflight) == 1 {
			p.lastBlockAt = now
		}
		p.send(blockMessage(msgRequest, idx, begin, t.blockLen(idx, bi)))
	}
}

func (t *torrent) pickBlockLocked(p *peerConn) (int, int, bool) {
	if t.stream != nil {
		return t.pickStreamBlockLocked(p)
	}
	for idx, pp := range t.partial {
		if !p.have.get(idx) {
			continue
		}
		for bi, st := range pp.state {
			if st == 0 {
				return idx, bi, true
			}
		}
	}
	n := t.info.NumPieces()
	if (len(t.partial) == 0 && len(t.verifying) == 0) || t.partialBytesLocked()+t.info.PieceLength <= t.partialLimit {
		best, bestAvail := -1, int(^uint(0)>>1)
		start := rand.IntN(n)
		for k := 0; k < n; k++ {
			i := (start + k) % n
			if t.have.get(i) || !p.have.get(i) || t.partial[i] != nil || t.verifying[i] {
				continue
			}
			if t.avail[i] < bestAvail {
				best, bestAvail = i, t.avail[i]
			}
		}
		if best >= 0 {
			size := t.info.PieceSize(best)
			nb := int((size + BlockSize - 1) / BlockSize)
			t.partial[best] = &partialPiece{buf: make([]byte, size), state: make([]uint8, nb), reqs: make([]uint8, nb)}
			return best, 0, true
		}
	}
	// End game: ask a second peer for blocks still in flight elsewhere.
	for idx, pp := range t.partial {
		if !p.have.get(idx) {
			continue
		}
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

func (t *torrent) releaseRequestsLocked(p *peerConn) {
	for k := range p.inflight {
		if pp := t.partial[k.idx]; pp != nil {
			bi := k.begin / BlockSize
			if bi < len(pp.state) && pp.state[bi] == 1 {
				if pp.reqs[bi] > 0 {
					pp.reqs[bi]--
				}
				if pp.reqs[bi] == 0 {
					pp.state[bi] = 0
				}
			}
		}
		delete(p.inflight, k)
	}
}

func (t *torrent) onBlock(p *peerConn, idx, begin int, data []byte) error {
	t.mu.Lock()
	key := blockKey{idx, begin}
	if _, asked := p.inflight[key]; !asked || t.info == nil {
		t.mu.Unlock()
		return nil
	}
	delete(p.inflight, key)
	p.lastBlockAt = time.Now()
	pp := t.partial[idx]
	bi := begin / BlockSize
	if pp == nil || begin%BlockSize != 0 || bi >= len(pp.state) || len(data) != t.blockLen(idx, bi) {
		t.fillRequestsLocked(p)
		t.mu.Unlock()
		return nil
	}
	if pp.reqs[bi] > 0 {
		pp.reqs[bi]--
	}
	if pp.state[bi] != 2 {
		copy(pp.buf[begin:], data)
		pp.state[bi] = 2
		pp.got++
		if pp.contributors == nil {
			pp.contributors = map[*peerConn]struct{}{}
		}
		pp.contributors[p] = struct{}{}
		t.downloaded.Add(int64(len(data)))
		t.e.totalDown.Add(int64(len(data)))
		for q := range t.peers {
			if q == p {
				continue
			}
			if _, ok := q.inflight[key]; ok {
				delete(q.inflight, key)
				q.send(blockMessage(msgCancel, idx, begin, len(data)))
			}
		}
	}
	if pp.got == len(pp.state) {
		delete(t.partial, idx)
		t.verifying[idx] = true
		contribs := make([]*peerConn, 0, len(pp.contributors))
		for c := range pp.contributors {
			contribs = append(contribs, c)
		}
		t.writeQ = append(t.writeQ, pendingPiece{from: contribs, idx: idx, buf: pp.buf})
		select {
		case t.writeWake <- struct{}{}:
		default:
		}
	}
	t.fillRequestsLocked(p)
	t.mu.Unlock()
	return nil
}

// writeLoop hashes and stores finished pieces one at a time, so a slow disk never stalls the
// peer read loops. It drains what is already queued before returning on cancel, unless the drive
// is nearly full: then the pieces stay in memory until there is room again.
func (t *torrent) writeLoop(ctx context.Context) {
	defer t.wg.Done()
	t.mu.Lock()
	if t.store != nil && t.haveCount == 0 {
		// Nothing is lost by starting in a new folder; a failure shows up on the first write.
		_, _ = torrentDir(t.saveDir, t.hash)
	}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.lowDisk = false
		t.mu.Unlock()
	}()
	recheck := time.NewTicker(diskCheckEvery)
	defer recheck.Stop()
	for {
		room := t.checkDiskSpace()
		t.mu.Lock()
		if len(t.writeQ) == 0 || !room {
			t.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-t.writeWake:
			case <-recheck.C:
			}
			continue
		}
		job := t.writeQ[0]
		t.writeQ[0] = pendingPiece{}
		t.writeQ = t.writeQ[1:]
		t.mu.Unlock()
		t.finishPiece(job.from, job.idx, job.buf)
	}
}

// reportsSize is false for a drive that gives its total size as zero. Some network and cloud mounts
// do that, and their free space of zero does not mean they are full.
func reportsSize(dir string) bool {
	_, total, err := driveBytes(dir)
	return err == nil && total != 0
}

// checkDiskSpace reports whether the save folder has room for more pieces, and holds or releases
// the download to match. It runs only on the writer, so a drive that stopped answering cannot
// stall anything else.
func (t *torrent) checkDiskSpace() bool {
	t.mu.Lock()
	dir, low := t.saveDir, t.lowDisk
	saves := t.store != nil && !t.completeLocked()
	t.mu.Unlock()
	var free uint64
	if saves {
		// When the space cannot be read, nothing changes; a drive that is gone fails the write.
		if n, err := freeBytes(dir); err == nil && (n >= minFreeBytes || reportsSize(dir)) {
			free, low = n, n < minFreeBytes
		}
	} else {
		low = false
	}
	t.mu.Lock()
	changed := t.lowDisk != low
	t.lowDisk = low
	if changed && !low {
		t.refillPeersLocked(nil)
	}
	t.mu.Unlock()
	switch {
	case changed && low:
		t.e.logWarn("torrent download paused: the drive it saves to is almost full; it continues on its own once there is room",
			"torrent", t.hash.Hex(), "free_mb", free>>20, "needed_mb", minFreeBytes>>20)
	case changed:
		slog.Info("torrent download continues: its drive has room again", "torrent", t.hash.Hex())
	}
	return !low
}

// finishPiece verifies a downloaded piece and writes it to disk (or the rolling stream cache)
// only when the hash matches.
func (t *torrent) finishPiece(from []*peerConn, idx int, buf []byte) {
	t.mu.Lock()
	want := t.info.Pieces[idx]
	store := t.store
	st := t.stream
	t.mu.Unlock()
	if sha1.Sum(buf) != want {
		t.mu.Lock()
		delete(t.verifying, idx)
		limit := maxPeerHashFaults
		if len(from) > 1 {
			limit = maxPeerHashFaults * 2
		}
		var drop []*peerConn
		for _, peer := range from {
			if peer == nil {
				continue
			}
			peer.hashFaults++
			if peer.hashFaults >= limit {
				drop = append(drop, peer)
			}
		}
		if len(from) == 1 && len(drop) == 1 {
			t.banPeerLocked(drop[0])
		}
		if len(drop) == 1 {
			t.refillPeersLocked(drop[0])
		} else {
			t.refillPeersLocked(nil)
		}
		t.mu.Unlock()
		for _, peer := range drop {
			peer.close()
		}
		return
	}
	if st != nil {
		if err := st.cache.Put(int64(idx), buf); err != nil {
			t.mu.Lock()
			delete(t.verifying, idx)
			t.mu.Unlock()
			t.e.logWarn("stream cache write failed", "torrent", t.hash.Hex(), "piece", idx, "err", err)
			return
		}
		t.mu.Lock()
		delete(t.verifying, idx)
		if !t.have.get(idx) {
			t.have.set(idx)
			t.haveCount++
			t.doneBytes += t.info.PieceSize(idx)
		}
		t.refillPeersLocked(nil)
		st.notifyLocked()
		t.mu.Unlock()
		return
	}
	if err := store.WritePiece(idx, buf); err != nil {
		t.mu.Lock()
		delete(t.verifying, idx)
		t.errMsg = "could not write to the save folder: " + cleanErr(err)
		t.mu.Unlock()
		t.e.logWarn("torrent write failed", "torrent", t.hash.Hex(), "err", err)
		go t.e.reschedule()
		return
	}
	t.mu.Lock()
	delete(t.verifying, idx)
	if !t.have.get(idx) {
		t.have.set(idx)
		t.haveCount++
		t.doneBytes += t.info.PieceSize(idx)
	}
	msg := haveMessage(idx)
	for q := range t.peers {
		q.send(msg)
	}
	allPieces := t.info != nil && t.haveCount == t.info.NumPieces()
	startFinalize := allPieces && !t.finalizing && t.completedAt.IsZero()
	if startFinalize {
		t.finalizing = true
	} else if !allPieces {
		t.refillPeersLocked(nil)
	}
	t.mu.Unlock()
	if startFinalize {
		// Create empty files and sync without holding t.mu so API status and peers stay responsive.
		if err := store.Finalize(); err != nil {
			t.e.logWarn("torrent finalize failed", "torrent", t.hash.Hex(), "err", err)
			t.mu.Lock()
			t.finalizing = false
			t.errMsg = "could not write to the save folder: " + cleanErr(err)
			t.needsCheck = true
			t.mu.Unlock()
			t.e.markDirty()
			go t.e.reschedule()
			return
		}
		t.mu.Lock()
		t.finalizing = false
		completed := false
		if t.info != nil && t.haveCount == t.info.NumPieces() {
			t.completedAt = time.Now()
			completed = true
			for q := range t.peers {
				t.updateInterestLocked(q)
				t.releaseRequestsLocked(q)
			}
		}
		t.mu.Unlock()
		if completed {
			t.e.notifyCompleted(t.hash)
		}
	}
	t.e.markDirty()
	if startFinalize {
		t.signal()
		go t.e.reschedule()
	}
}

func (t *torrent) signal() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// onExtHandshakeLocked starts metadata exchange with a peer that offers it.
func (t *torrent) onExtHandshakeLocked(p *peerConn) {
	if t.info != nil {
		return
	}
	size := p.remoteExt.MetadataSize
	if size <= 0 || size > maxMetadataBytes || p.remoteExt.IDs["ut_metadata"] == 0 {
		return
	}
	if t.metaSize == 0 {
		t.metaSize = size
		n := (size + metadataPieceSize - 1) / metadataPieceSize
		t.metaBuf = make([]byte, size)
		t.metaGot = make([]bool, n)
		t.metaFrom = make([]*peerConn, n)
		t.metaReq = make([]time.Time, n)
	}
	if size == t.metaSize {
		t.requestMetadataLocked(p)
	}
}

// metaSilentLocked notes that p did not deliver metadata it was asked for.
func (t *torrent) metaSilentLocked(p *peerConn) {
	if t.metaSilent == nil {
		t.metaSilent = map[*peerConn]struct{}{}
	}
	t.metaSilent[p] = struct{}{}
}

func (t *torrent) requestMetadataLocked(p *peerConn) {
	if t.info != nil || t.metaSize == 0 || p.remoteExt.MetadataSize != t.metaSize {
		return
	}
	rid := p.remoteExt.IDs["ut_metadata"]
	if rid == 0 {
		return
	}
	now := time.Now()
	if t.metaStrict {
		if _, ok := t.peers[t.metaSolo]; !ok || (t.metaSolo != p && now.Sub(t.metaSoloAt) > metaRequestAge) {
			t.metaSolo, t.metaSoloAt = p, now
		}
		if t.metaSolo != p {
			return
		}
	}
	for i := range t.metaGot {
		if len(p.metaInflight) >= maxMetaInflight {
			return
		}
		if t.metaGot[i] || (!t.metaReq[i].IsZero() && now.Sub(t.metaReq[i]) < metaRequestAge) {
			continue
		}
		t.metaReq[i] = now
		p.metaInflight[i] = now
		p.send(buildMetadataMsg(rid, 0, i, 0, nil))
	}
}

func (t *torrent) onMetadataMsg(p *peerConn, mm metadataMsg) error {
	t.mu.Lock()
	switch mm.Type {
	case 0:
		rid := p.remoteExt.IDs["ut_metadata"]
		if rid == 0 {
			t.mu.Unlock()
			return nil
		}
		if t.info == nil {
			p.send(buildMetadataMsg(rid, 2, mm.Piece, 0, nil))
			t.mu.Unlock()
			return nil
		}
		raw := t.info.InfoBytes
		start := mm.Piece * metadataPieceSize
		// Each peer may fetch the metadata twice per connection; more is refused.
		budget := 2 * ((len(raw) + metadataPieceSize - 1) / metadataPieceSize)
		if start >= len(raw) || p.metaServed >= budget {
			p.send(buildMetadataMsg(rid, 2, mm.Piece, 0, nil))
		} else {
			p.metaServed++
			end := min(start+metadataPieceSize, len(raw))
			p.send(buildMetadataMsg(rid, 1, mm.Piece, len(raw), raw[start:end]))
		}
		t.mu.Unlock()
		return nil
	case 2:
		if _, asked := p.metaInflight[mm.Piece]; asked && t.info == nil {
			t.metaSilentLocked(p)
		}
		delete(p.metaInflight, mm.Piece)
		if mm.Piece < len(t.metaReq) {
			t.metaReq[mm.Piece] = time.Time{}
		}
		t.mu.Unlock()
		return nil
	case 1:
	default:
		t.mu.Unlock()
		return nil
	}
	if _, asked := p.metaInflight[mm.Piece]; !asked {
		t.mu.Unlock()
		return nil
	}
	delete(p.metaInflight, mm.Piece)
	if t.info == nil && mm.Total != t.metaSize {
		t.metaSilentLocked(p)
	}
	if t.info != nil || t.metaSize == 0 || mm.Total != t.metaSize || mm.Piece >= len(t.metaGot) {
		t.mu.Unlock()
		return nil
	}
	start := mm.Piece * metadataPieceSize
	want := min(metadataPieceSize, t.metaSize-start)
	if len(mm.Data) != want {
		t.mu.Unlock()
		return errBadMessage
	}
	delete(t.metaSilent, p)
	if !t.metaGot[mm.Piece] {
		copy(t.metaBuf[start:], mm.Data)
		t.metaGot[mm.Piece] = true
		if mm.Piece < len(t.metaFrom) {
			t.metaFrom[mm.Piece] = p
		}
		t.metaSince = time.Now()
		if t.metaSolo == p {
			t.metaSoloAt = t.metaSince
		}
	}
	for _, g := range t.metaGot {
		if !g {
			t.requestMetadataLocked(p)
			t.mu.Unlock()
			return nil
		}
	}
	buf := t.metaBuf
	if sha1.Sum(buf) != t.hash {
		senders := map[*peerConn]struct{}{p: {}}
		for _, sender := range t.metaFrom {
			if sender != nil {
				senders[sender] = struct{}{}
			}
		}
		// A lone sender is at fault at once; with several, each failure counts against all of
		// them, so the one that keeps spoiling the metadata is dropped too.
		soleSender := len(senders) == 1
		limit := 1
		if !soleSender {
			limit = maxPeerHashFaults
		}
		if t.metaFault == nil {
			t.metaFault = map[*peerConn]int{}
		}
		var drop []*peerConn
		for sender := range senders {
			if _, connected := t.peers[sender]; !connected {
				continue
			}
			t.metaFault[sender]++
			if t.metaFault[sender] >= limit {
				drop = append(drop, sender)
			}
		}
		t.metaSize, t.metaBuf, t.metaGot, t.metaFrom, t.metaReq = 0, nil, nil, nil, nil
		for q := range t.peers {
			clear(q.metaInflight)
		}
		for _, sender := range drop {
			t.banPeerLocked(sender)
		}
		if !soleSender {
			t.metaStrict = true
		}
		t.mu.Unlock()
		dropSelf := false
		for _, sender := range drop {
			if sender == p {
				dropSelf = true
				continue
			}
			sender.close()
		}
		if dropSelf {
			return errors.New("peer sent metadata with the wrong hash")
		}
		return nil
	}
	t.mu.Unlock()
	mi, err := ParseInfoDict(buf)
	if err != nil {
		t.mu.Lock()
		t.errMsg = "the torrent's metadata is not usable: " + err.Error()
		t.mu.Unlock()
		go t.e.reschedule()
		return nil
	}
	t.mu.Lock()
	if t.info == nil {
		if err := t.setInfoLocked(mi); err != nil {
			t.errMsg = "could not prepare the save folder: " + cleanErr(err)
			// Reset metadata buffers so a subsequent Resume can retry fetching metadata
			// instead of timing out with a half-consumed metadata state.
			t.metaBuf, t.metaGot, t.metaReq = nil, nil, nil
			t.mu.Unlock()
			go t.e.reschedule()
			return nil
		}
		if t.store != nil && t.store.AnyFileExists() {
			t.needsCheck = true
		}
		t.metaFault, t.metaSilent = nil, nil
	}
	recheck := t.needsCheck
	if t.stream != nil {
		t.stream.notifyLocked()
	}
	t.mu.Unlock()
	t.e.saveInfo(t.hash, buf)
	t.e.markDirty()
	if recheck {
		go t.e.restartTorrent(t)
	}
	return nil
}

const maxBannedPeers = 256

// banPeerLocked keeps a peer that sent corrupt data from coming straight back to this torrent.
func (t *torrent) banPeerLocked(p *peerConn) {
	if !p.addr.IsValid() || len(t.banned) >= maxBannedPeers {
		return
	}
	if t.banned == nil {
		t.banned = map[netip.Addr]struct{}{}
	}
	t.banned[p.addr.Addr().Unmap()] = struct{}{}
}

func (t *torrent) bannedLocked(a netip.Addr) bool {
	_, bad := t.banned[a.Unmap()]
	return bad
}

func (t *torrent) addCandidateLocked(ap netip.AddrPort) {
	if !PeerAddrAllowed(ap, t.e.opts.AllowLocal) {
		return
	}
	ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	if _, ok := t.known[ap]; ok {
		return
	}
	if len(t.known) >= maxKnownPeers && !t.evictCandidateLocked() {
		return
	}
	t.known[ap] = &candidate{added: time.Now()}
}

// evictCandidateLocked drops the known address that failed most often, the oldest on a tie,
// skipping peers that are connected right now.
func (t *torrent) evictCandidateLocked() bool {
	connected := make(map[netip.AddrPort]bool, len(t.peers))
	for p := range t.peers {
		connected[p.addr] = true
		if a := p.pexAddr(); a.IsValid() {
			connected[a] = true
		}
	}
	var victim netip.AddrPort
	var worst *candidate
	for ap, c := range t.known {
		if connected[ap] {
			continue
		}
		if worst == nil || c.fails > worst.fails || (c.fails == worst.fails && c.added.Before(worst.added)) {
			victim, worst = ap, c
		}
	}
	if worst == nil {
		return false
	}
	delete(t.known, victim)
	return true
}

func (t *torrent) removePeer(p *peerConn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.peers[p]; !ok {
		return
	}
	delete(t.peers, p)
	delete(t.metaFault, p)
	delete(t.metaSilent, p)
	t.releaseRequestsLocked(p)
	for i := range p.metaInflight {
		if i < len(t.metaReq) {
			t.metaReq[i] = time.Time{}
		}
	}
	if t.info != nil {
		for i := 0; i < t.info.NumPieces() && i < len(t.avail); i++ {
			if p.have.get(i) && t.avail[i] > 0 {
				t.avail[i]--
			}
		}
		t.refillPeersLocked(nil)
		return
	}
	t.resetStaleMetadataLocked(time.Now())
	for q := range t.peers {
		if q.gotExt {
			t.onExtHandshakeLocked(q)
		}
	}
}

// resetStaleMetadataLocked forgets the expected metadata size once no connected peer offers it,
// or once every peer offering it failed to deliver and another size is on offer
// (immediately if nothing arrived yet, or after metaRequestAge so a rogue partial sender cannot
// poison metadata for the full 15-minute timeout while brief honest disconnects keep progress).
func (t *torrent) resetStaleMetadataLocked(now time.Time) {
	if t.metaSize == 0 {
		return
	}
	hasProgress := false
	for _, g := range t.metaGot {
		if g {
			hasProgress = true
			break
		}
	}
	if hasProgress && !t.metaSince.IsZero() && now.Sub(t.metaSince) < metaRequestAge {
		return
	}
	offered, untried := false, false
	var tried []*peerConn
	for q := range t.peers {
		size := q.remoteExt.MetadataSize
		if size <= 0 || size > maxMetadataBytes || q.remoteExt.IDs["ut_metadata"] == 0 {
			continue
		}
		_, silent := t.metaSilent[q]
		switch {
		case size == t.metaSize && !silent:
			return
		case size == t.metaSize:
			offered = true
		case silent:
			tried = append(tried, q)
		default:
			untried = true
		}
	}
	if offered && !untried {
		if len(tried) == 0 {
			return
		}
		// Every size failed once; the others get another turn.
		for _, q := range tried {
			delete(t.metaSilent, q)
		}
	}
	t.metaSize, t.metaBuf, t.metaGot, t.metaFrom, t.metaReq = 0, nil, nil, nil, nil
	var last []*peerConn
	for q := range t.peers {
		clear(q.metaInflight)
		if !q.gotExt {
			continue
		}
		if _, silent := t.metaSilent[q]; silent {
			last = append(last, q)
			continue
		}
		t.onExtHandshakeLocked(q)
	}
	for _, q := range last {
		t.onExtHandshakeLocked(q)
	}
}

func (t *torrent) seedCountLocked() int {
	if t.info == nil {
		return 0
	}
	n, total := 0, t.info.NumPieces()
	for p := range t.peers {
		if p.haveCount == total {
			n++
		}
	}
	return n
}

// maxPeersPerHost caps one torrent's connections to a single host, so one machine cannot
// take every peer slot.
const maxPeersPerHost = 4

// peerHost groups addresses that one machine controls: an IPv4 address or an IPv6 /64.
// Loopback and private addresses are not grouped.
func peerHost(a netip.Addr) netip.Prefix {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() {
		return netip.Prefix{}
	}
	bits := 32
	if a.Is6() {
		bits = 64
	}
	p, _ := a.Prefix(bits)
	return p
}

// addPeer registers a connected, handshaken peer and starts its loops.
func (t *torrent) addPeer(conn net.Conn, addr netip.AddrPort, h handshake, outbound bool) bool {
	cfg := t.e.Config()
	t.mu.Lock()
	if !t.running.Load() || t.vpnBlocked || len(t.peers) >= cfg.MaxPeersPerTorrent || h.PeerID == t.e.peerID ||
		t.bannedLocked(addr.Addr()) {
		t.mu.Unlock()
		return false
	}
	host, sameHost := peerHost(addr.Addr()), 0
	for q := range t.peers {
		if q.id == h.PeerID {
			t.mu.Unlock()
			return false
		}
		if host.IsValid() && peerHost(q.addr.Addr()) == host {
			sameHost++
		}
	}
	if sameHost >= maxPeersPerHost {
		t.mu.Unlock()
		return false
	}
	p := newPeerConn(t, conn, addr, h.PeerID, outbound, h.supportsExtensions())
	t.peers[p] = struct{}{}
	if t.info != nil {
		p.have = newBitset(t.info.NumPieces())
		if t.haveCount > 0 {
			p.send(encodeMessage(msgBitfield, t.have))
		}
	}
	if p.ext {
		metaSize := 0
		if t.info != nil {
			metaSize = len(t.info.InfoBytes)
		}
		pex := cfg.EnablePEX && !(t.info != nil && t.info.Private && cfg.PrivateOnlyNoPEX)
		p.send(buildExtHandshake(metaSize, t.e.ListenPort(), pex))
	}
	t.wg.Add(2)
	t.mu.Unlock()
	go func() { defer t.wg.Done(); p.writeLoop() }()
	go func() { defer t.wg.Done(); p.readLoop() }()
	return true
}

func (t *torrent) dial(ctx context.Context, ap netip.AddrPort) {
	defer t.wg.Done()
	ok := false
	defer func() {
		t.mu.Lock()
		t.dialing--
		if c := t.known[ap]; c != nil {
			if ok {
				c.fails = 0
			} else {
				c.fails++
			}
		}
		t.mu.Unlock()
	}()
	if !t.e.vpnAllowed(ctx) {
		return
	}
	d := net.Dialer{Timeout: dialTimeout, Control: t.e.peerDialControl}
	conn, err := d.DialContext(ctx, "tcp", ap.String())
	if err != nil {
		return
	}
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	if err := writeHandshake(conn, t.hash, t.e.peerID); err != nil {
		_ = conn.Close()
		return
	}
	h, err := readHandshake(conn)
	if err != nil || h.InfoHash != t.hash {
		_ = conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	if !t.addPeer(conn, ap, h, true) {
		_ = conn.Close()
		return
	}
	ok = true
}

// noteIdleLocked watches for a download that receives nothing. Time in which it could not receive
// anything, such as while the VPN is away or its drive is full, does not count. A magnet link still
// looking for its file list has a time limit of its own, and a stream ends with its viewer.
func (t *torrent) noteIdleLocked(now time.Time, gained bool) {
	switch {
	case gained:
		t.gainAt, t.idleAt = now, time.Time{}
	case t.gainAt.IsZero() || t.vpnBlocked || t.checking || t.lowDisk || t.info == nil || t.stream != nil || t.completeLocked():
		t.gainAt = now
	case now.Sub(t.gainAt) >= idleSlotAfter:
		t.gainAt, t.idleAt, t.idleTurn = now, now, true
	}
}

// tick runs the torrent's periodic work: rates, seeding limits, stalled requests, choking,
// peer exchange and new connections.
func (t *torrent) tick(now time.Time, cfg EngineConfig) (stopForLimit bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	dt := now.Sub(t.lastTick).Seconds()
	if t.lastTick.IsZero() || dt <= 0 {
		dt = 0
	}
	t.lastTick = now
	down, up := t.downloaded.Load(), t.uploaded.Load()
	if dt > 0 {
		t.downRate = 0.5*t.downRate + 0.5*float64(down-t.lastDown)/dt
		t.upRate = 0.5*t.upRate + 0.5*float64(up-t.lastUp)/dt
	}
	gained := down > t.lastDown
	t.lastDown, t.lastUp = down, up
	if !t.running.Load() {
		t.downRate, t.upRate = 0, 0
		return false
	}
	t.noteIdleLocked(now, gained)
	if t.completeLocked() && !t.checking {
		if !t.vpnBlocked {
			t.seedSeconds += dt
		}
		if cfg.StopOnSeedLimit && t.seedLimitReachedLocked(cfg) {
			pending := 0
			for p := range t.peers {
				pending += p.pendingUploads()
			}
			if pending == 0 {
				t.limitTicks++
			}
			if t.limitTicks >= 2 {
				t.stopped = true
				return true
			}
		} else {
			t.limitTicks = 0
		}
	}
	if t.info == nil && (t.vpnBlocked || t.metaSince.IsZero()) {
		t.metaSince = now
	}
	if t.info == nil {
		t.resetStaleMetadataLocked(now)
	}
	if t.info == nil && now.Sub(t.metaSince) > t.e.metadataTimeout() {
		t.errMsg = metadataTimeoutMsg
		return true
	}
	if t.vpnBlocked || t.checking {
		return false
	}
	for p := range t.peers {
		if len(p.inflight) > 0 && now.Sub(p.lastBlockAt) > stalledRequestAge {
			go p.close()
			continue
		}
		for i, at := range p.metaInflight {
			if now.Sub(at) > metaRequestAge {
				delete(p.metaInflight, i)
				if t.info == nil {
					t.metaSilentLocked(p)
				}
			}
		}
		if p.peerInterested && p.amChoking {
			t.maybeUnchokeLocked(p)
		}
		if t.info == nil && p.gotExt {
			t.onExtHandshakeLocked(p)
		} else {
			t.fillRequestsLocked(p)
		}
	}
	if cfg.EnablePEX && !(t.info != nil && t.info.Private && cfg.PrivateOnlyNoPEX) {
		t.sendPexLocked(now)
	}
	t.dialMoreLocked(now, cfg)
	return false
}

func (t *torrent) seedLimitReachedLocked(cfg EngineConfig) bool {
	ratio := cfg.DefaultSeedRatio
	if t.seedRatio != nil {
		ratio = *t.seedRatio
	}
	minutes := cfg.DefaultSeedMinutes
	if t.seedMinutes != nil {
		minutes = *t.seedMinutes
	}
	if ratio > 0 && t.info != nil && t.info.TotalLength > 0 &&
		float64(t.uploaded.Load())/float64(t.info.TotalLength) >= ratio {
		return true
	}
	return minutes > 0 && t.seedSeconds >= float64(minutes)*60
}

func (t *torrent) sendPexLocked(now time.Time) {
	current := map[netip.AddrPort]bool{}
	for q := range t.peers {
		if a := q.pexAddr(); a.IsValid() {
			current[a] = true
		}
	}
	for p := range t.peers {
		rid := p.remoteExt.IDs["ut_pex"]
		if rid == 0 || now.Sub(p.lastPexAt) < pexEvery {
			continue
		}
		p.lastPexAt = now
		var added, dropped []netip.AddrPort
		self := p.pexAddr()
		for a := range current {
			if a != self && !p.pexSent[a] && len(added) < maxPexPeers {
				added = append(added, a)
				p.pexSent[a] = true
			}
		}
		for a := range p.pexSent {
			if !current[a] && len(dropped) < maxPexPeers {
				dropped = append(dropped, a)
				delete(p.pexSent, a)
			}
		}
		if len(added) > 0 || len(dropped) > 0 {
			p.send(buildPexMsg(rid, added, dropped))
		}
	}
}

func (t *torrent) dialMoreLocked(now time.Time, cfg EngineConfig) {
	if t.completeLocked() {
		return
	}
	connected := map[netip.AddrPort]bool{}
	for p := range t.peers {
		connected[p.addr] = true
		if a := p.pexAddr(); a.IsValid() {
			connected[a] = true
		}
	}
	for ap, c := range t.known {
		if t.dialing >= maxConcurrentDials || len(t.peers)+t.dialing >= cfg.MaxPeersPerTorrent {
			return
		}
		if connected[ap] || t.bannedLocked(ap.Addr()) {
			continue
		}
		backoff := time.Duration(1<<min(c.fails, 6)) * 15 * time.Second
		if c.fails > 0 && now.Sub(c.lastTry) < backoff {
			continue
		}
		if c.fails == 0 && !c.lastTry.IsZero() && now.Sub(c.lastTry) < 15*time.Second {
			continue
		}
		c.lastTry = now
		t.dialing++
		t.wg.Add(1)
		go t.dial(t.ctx, ap)
	}
}

// announceLoop announces to every tracker: "started" first, "completed" when done, and
// periodic updates in between. Nothing is sent while the VPN gate is closed.
func (t *torrent) announceLoop(ctx context.Context) {
	defer t.wg.Done()
	event := "started"
	wait := time.Duration(0)
	failures := 0
	for {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			case <-t.wake:
				timer.Stop()
				failures = 0
			}
		}
		if ctx.Err() != nil {
			return
		}
		t.mu.Lock()
		checking := t.checking
		complete := t.completeLocked()
		if complete && t.started && !t.sentDone {
			event = "completed"
		}
		t.mu.Unlock()
		if checking {
			wait = time.Second
			continue
		}
		if ok, reason := t.e.vpnCheck(ctx); !ok {
			t.e.blockTorrent(t, reason)
			wait = 2 * time.Second
			continue
		}
		interval, ok := t.announceAll(ctx, event)
		if ctx.Err() != nil {
			return
		}
		if !ok {
			failures++
			wait = announceRetryWait(failures)
			continue
		}
		failures = 0
		t.mu.Lock()
		if event == "started" {
			t.started = true
			if complete {
				t.sentDone = true
			}
		}
		if event == "completed" {
			t.sentDone = true
		}
		noPeers := len(t.peers) == 0 && !t.completeLocked()
		t.mu.Unlock()
		event = ""
		wait = interval
		if noPeers && wait > 2*minAnnounceInterval {
			wait = 2 * minAnnounceInterval
		}
	}
}

// announceRetryWait is how long to wait after this many failed announces in a row, so a tracker
// that refuses a torrent is not asked over and over.
func announceRetryWait(failures int) time.Duration {
	return min(announceRetryMin<<min(max(failures-1, 0), 10), announceRetryMax)
}

func (t *torrent) announceRequest(event string) AnnounceRequest {
	t.mu.Lock()
	defer t.mu.Unlock()
	left := int64(1)
	if t.info != nil {
		left = t.info.TotalLength - t.doneBytes
	}
	return AnnounceRequest{
		InfoHash: t.hash, PeerID: t.e.peerID, Port: t.e.ListenPort(),
		Uploaded: t.uploaded.Load(), Downloaded: t.downloaded.Load(), Left: left,
		Event: event, NumWant: 50, Key: t.e.announceKey,
	}
}

func (t *torrent) announceAll(ctx context.Context, event string) (time.Duration, bool) {
	t.mu.Lock()
	trackers := append([]string(nil), t.trackers...)
	t.mu.Unlock()
	if len(trackers) == 0 {
		return maxAnnounceInterval, false
	}
	req := t.announceRequest(event)
	type result struct {
		resp AnnounceResponse
		err  error
	}
	results := make([]result, len(trackers))
	var wg sync.WaitGroup
	for i, tr := range trackers {
		wg.Add(1)
		go func(i int, tr string) {
			defer wg.Done()
			actx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			resp, err := t.e.tracker.Announce(actx, tr, req)
			results[i] = result{resp, err}
			if err != nil {
				return
			}
			// Peers are usable at once; a slow tracker must not hold back the others.
			t.mu.Lock()
			defer t.mu.Unlock()
			for _, ap := range resp.Peers {
				t.addCandidateLocked(ap)
			}
		}(i, tr)
	}
	wg.Wait()
	interval := maxAnnounceInterval
	ok := false
	var lastErr string
	t.mu.Lock()
	defer t.mu.Unlock()
	seeds, leech := 0, 0
	for _, r := range results {
		if r.err != nil {
			lastErr = r.err.Error()
			continue
		}
		ok = true
		interval = min(interval, r.resp.Interval)
		seeds, leech = max(seeds, r.resp.Seeders), max(leech, r.resp.Leechers)
	}
	if ok {
		t.trackerErr = ""
		t.trackerSeeds, t.trackerPeers = seeds, leech
	} else if ctx.Err() == nil {
		t.trackerErr = lastErr
	}
	return interval, ok
}

// sendStopped tells the trackers this torrent is leaving, bounded by a short timeout.
func (t *torrent) sendStopped(ctx context.Context) {
	t.mu.Lock()
	started := t.started
	t.started, t.sentDone = false, false
	t.mu.Unlock()
	if !started {
		return
	}
	if ok, _ := t.e.vpnCheck(ctx); !ok {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, stoppedAnnounceMax)
	defer cancel()
	t.announceAll(sctx, "stopped")
}

// check hashes every piece on disk and records which ones are complete. When files the torrent
// already had are gone or unreadable it stops with an error and keeps the recorded pieces.
func (t *torrent) check(ctx context.Context) {
	t.mu.Lock()
	info, store := t.info, t.store
	had, hadCount := append(bitset(nil), t.have...), t.haveCount
	t.mu.Unlock()
	if info == nil || store == nil {
		t.mu.Lock()
		t.checking, t.needsCheck = false, false
		t.mu.Unlock()
		return
	}
	n := info.NumPieces()
	have := newBitset(n)
	count := 0
	var done int64
	buf := make([]byte, info.PieceLength)
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			return
		}
		size := info.PieceSize(i)
		b := buf[:size]
		if err := store.ReadAt(b, int64(i)*info.PieceLength); err != nil {
			gone := errors.Is(err, fs.ErrNotExist) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
			if !gone && had.get(i) && store.AnyFileExists() {
				t.failCheck(store, filesUnreadableMsg+cleanErr(err))
				return
			}
			continue
		}
		if sha1.Sum(b) == info.Pieces[i] {
			have.set(i)
			count++
			done += size
		}
	}
	if hadCount > 0 && !store.AnyFileExists() {
		t.failCheck(store, filesMissingMsg)
		return
	}
	var finalizeErr error
	if count == n {
		finalizeErr = store.Finalize()
	}
	t.mu.Lock()
	t.have, t.haveCount, t.doneBytes = have, count, done
	t.partial = map[int]*partialPiece{}
	t.checking, t.needsCheck = false, false
	if t.errMsg == filesMissingMsg || strings.HasPrefix(t.errMsg, filesUnreadableMsg) {
		t.errMsg = ""
	}
	if finalizeErr != nil {
		t.errMsg = "could not write to the save folder: " + cleanErr(finalizeErr)
		t.needsCheck = true
	}
	for p := range t.peers {
		clear(p.inflight)
		t.updateInterestLocked(p)
	}
	complete := t.completeLocked()
	completed := complete && t.completedAt.IsZero() && finalizeErr == nil
	if completed {
		t.completedAt = time.Now()
	}
	t.mu.Unlock()
	if completed {
		t.e.notifyCompleted(t.hash)
	}
	t.e.markDirty()
	t.signal()
	go t.e.reschedule()
}

// failCheck stops the torrent with msg, keeping its recorded pieces for the next check.
func (t *torrent) failCheck(store *storage, msg string) {
	store.Close()
	t.mu.Lock()
	t.errMsg = msg
	t.checking, t.needsCheck = false, true
	t.mu.Unlock()
	t.e.markDirty()
	go t.e.reschedule()
}

func cleanErr(err error) string {
	s := err.Error()
	if len(s) > 200 {
		s = s[:200]
	}
	return string(bytes.ToValidUTF8([]byte(sanitizeText(s)), []byte("?")))
}
