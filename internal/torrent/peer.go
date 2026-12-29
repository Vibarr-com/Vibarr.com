package torrent

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"
)

const (
	peerReadTimeout   = 3 * time.Minute
	peerWriteTimeout  = 60 * time.Second
	keepAliveEvery    = 90 * time.Second
	maxUploadQueue    = 256
	ctrlQueueLen      = 512
	maxPreMetaBitset  = 64 << 10
	maxMetaInflight   = 4
	requestPipeline   = 32
	maxPeerHashFaults = 3
)

type blockKey struct{ idx, begin int }

type uploadReq struct {
	idx, begin, length int
}

// peerConn is one connected peer. Fields marked "t.mu" are guarded by the torrent's lock.
type peerConn struct {
	t        *torrent
	conn     net.Conn
	addr     netip.AddrPort
	id       [20]byte
	outbound bool
	ext      bool
	ctx      context.Context
	cancel   context.CancelFunc

	// t.mu
	remoteExt      extHandshake
	gotExt         bool
	amChoking      bool
	amInterested   bool
	peerChoking    bool
	peerInterested bool
	have           bitset
	haveCount      int
	inflight       map[blockKey]time.Time
	metaInflight   map[int]time.Time
	metaServed     int
	lastBlockAt    time.Time
	pexSent        map[netip.AddrPort]bool
	lastPexAt      time.Time
	lastPexInAt    time.Time
	hashFaults     int

	ctrl      chan []byte
	upMu      sync.Mutex
	upQueue   []uploadReq
	upWake    chan struct{}
	closeOnce sync.Once
	done      chan struct{}
}

func newPeerConn(t *torrent, conn net.Conn, addr netip.AddrPort, id [20]byte, outbound, ext bool) *peerConn {
	ctx, cancel := context.WithCancel(t.runCtx())
	return &peerConn{
		t: t, conn: conn, addr: addr, id: id, outbound: outbound, ext: ext,
		ctx: ctx, cancel: cancel,
		amChoking: true, peerChoking: true,
		inflight:     map[blockKey]time.Time{},
		metaInflight: map[int]time.Time{},
		pexSent:      map[netip.AddrPort]bool{},
		ctrl:         make(chan []byte, ctrlQueueLen),
		upWake:       make(chan struct{}, 1),
		done:         make(chan struct{}),
		lastBlockAt:  time.Now(),
	}
}

func (p *peerConn) close() {
	p.closeOnce.Do(func() {
		p.cancel()
		close(p.done)
		_ = p.conn.Close()
	})
}

// send queues a message without blocking; a peer that cannot keep up is dropped.
func (p *peerConn) send(msg []byte) {
	select {
	case <-p.done:
	case p.ctrl <- msg:
	default:
		go p.close()
	}
}

// pexAddr is the address other peers can dial to reach this peer.
func (p *peerConn) pexAddr() netip.AddrPort {
	if !p.outbound && p.remoteExt.ListenPort > 0 {
		return netip.AddrPortFrom(p.addr.Addr(), uint16(p.remoteExt.ListenPort))
	}
	if p.outbound {
		return p.addr
	}
	return netip.AddrPort{}
}

func (p *peerConn) writeLoop() {
	keep := time.NewTicker(keepAliveEvery)
	defer keep.Stop()
	for {
		select {
		case <-p.done:
			return
		case m := <-p.ctrl:
			if !p.write(m) {
				return
			}
			continue
		default:
		}
		if req, ok := p.popUpload(); ok {
			if !p.serve(req) {
				return
			}
			continue
		}
		select {
		case <-p.done:
			return
		case m := <-p.ctrl:
			if !p.write(m) {
				return
			}
		case <-p.upWake:
		case <-keep.C:
			if !p.write(keepAliveMessage()) {
				return
			}
		}
	}
}

func (p *peerConn) write(b []byte) bool {
	_ = p.conn.SetWriteDeadline(time.Now().Add(peerWriteTimeout))
	if _, err := p.conn.Write(b); err != nil {
		p.close()
		return false
	}
	return true
}

func (p *peerConn) popUpload() (uploadReq, bool) {
	p.upMu.Lock()
	defer p.upMu.Unlock()
	if len(p.upQueue) == 0 {
		return uploadReq{}, false
	}
	r := p.upQueue[0]
	p.upQueue = p.upQueue[1:]
	return r, true
}

func (p *peerConn) clearUploads() {
	p.upMu.Lock()
	p.upQueue = nil
	p.upMu.Unlock()
}

func (p *peerConn) pendingUploads() int {
	p.upMu.Lock()
	defer p.upMu.Unlock()
	return len(p.upQueue)
}

// serve reads one requested block from disk and sends it, honouring the upload limit.
func (p *peerConn) serve(r uploadReq) bool {
	t := p.t
	t.mu.Lock()
	ok := !p.amChoking && t.info != nil && t.have.get(r.idx) && t.store != nil
	store := t.store
	var off int64
	if ok {
		off = int64(r.idx)*t.info.PieceLength + int64(r.begin)
	}
	t.mu.Unlock()
	if !ok {
		return true
	}
	buf := make([]byte, r.length)
	if err := store.ReadAt(buf, off); err != nil {
		t.e.logWarn("could not read a block to upload", "torrent", t.hash.Hex(), "err", err)
		return true
	}
	if err := t.e.upBucket.Wait(p.ctx, r.length); err != nil {
		return false
	}
	if !p.write(pieceMessage(r.idx, r.begin, buf)) {
		return false
	}
	t.uploaded.Add(int64(r.length))
	t.e.totalUp.Add(int64(r.length))
	return true
}

func (p *peerConn) readLoop() {
	defer func() {
		p.close()
		p.t.removePeer(p)
	}()
	for {
		_ = p.conn.SetReadDeadline(time.Now().Add(peerReadTimeout))
		m, err := readMessage(p.conn)
		if err != nil {
			return
		}
		if m == nil {
			continue
		}
		if err := p.handle(m); err != nil {
			return
		}
	}
}

func (p *peerConn) handle(m *message) error {
	t := p.t
	switch m.ID {
	case msgChoke, msgUnchoke, msgInterested, msgNotInterested:
		if len(m.Payload) != 0 {
			return errBadMessage
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		switch m.ID {
		case msgChoke:
			p.peerChoking = true
			t.releaseRequestsLocked(p)
		case msgUnchoke:
			p.peerChoking = false
			t.fillRequestsLocked(p)
		case msgInterested:
			p.peerInterested = true
			t.maybeUnchokeLocked(p)
		case msgNotInterested:
			p.peerInterested = false
			if !p.amChoking {
				p.amChoking = true
				p.send(encodeMessage(msgChoke))
				p.clearUploads()
			}
		}
	case msgHave:
		if len(m.Payload) != 4 {
			return errBadMessage
		}
		idx := int(binary.BigEndian.Uint32(m.Payload))
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.onHaveLocked(p, idx)
	case msgBitfield:
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.onBitfieldLocked(p, m.Payload)
	case msgRequest:
		idx, begin, length, err := parseBlockRef(m.Payload)
		if err != nil {
			return err
		}
		return p.onRequest(idx, begin, length)
	case msgCancel:
		idx, begin, length, err := parseBlockRef(m.Payload)
		if err != nil {
			return err
		}
		p.upMu.Lock()
		for i, r := range p.upQueue {
			if r.idx == idx && r.begin == begin && r.length == length {
				p.upQueue = append(p.upQueue[:i], p.upQueue[i+1:]...)
				break
			}
		}
		p.upMu.Unlock()
	case msgPiece:
		if len(m.Payload) < 8 {
			return errBadMessage
		}
		idx := int(binary.BigEndian.Uint32(m.Payload[0:]))
		begin := int(binary.BigEndian.Uint32(m.Payload[4:]))
		data := m.Payload[8:]
		if len(data) > maxServedBlock {
			return errBadMessage
		}
		if err := t.e.downBucket.Wait(p.ctx, len(data)); err != nil {
			return err
		}
		return t.onBlock(p, idx, begin, data)
	case msgExtended:
		if len(m.Payload) < 1 {
			return errBadMessage
		}
		return p.onExtended(m.Payload[0], m.Payload[1:])
	}
	return nil
}

func (p *peerConn) onRequest(idx, begin, length int) error {
	t := p.t
	t.mu.Lock()
	info := t.info
	choking := p.amChoking
	have := info != nil && t.have.get(idx)
	t.mu.Unlock()
	if info == nil || choking {
		return nil
	}
	if idx < 0 || idx >= info.NumPieces() || length <= 0 || length > maxServedBlock || begin < 0 ||
		int64(begin)+int64(length) > info.PieceSize(idx) {
		return errBadMessage
	}
	if !have {
		return nil
	}
	p.upMu.Lock()
	if len(p.upQueue) >= maxUploadQueue {
		p.upMu.Unlock()
		return errors.New("peer exceeded the request queue")
	}
	p.upQueue = append(p.upQueue, uploadReq{idx: idx, begin: begin, length: length})
	p.upMu.Unlock()
	select {
	case p.upWake <- struct{}{}:
	default:
	}
	return nil
}

func (p *peerConn) onExtended(id byte, body []byte) error {
	t := p.t
	switch id {
	case extHandshakeID:
		h, err := parseExtHandshake(body)
		if err != nil {
			return err
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		p.remoteExt, p.gotExt = h, true
		t.onExtHandshakeLocked(p)
	case localUTMetadata:
		mm, err := parseMetadataMsg(body)
		if err != nil {
			return err
		}
		return t.onMetadataMsg(p, mm)
	case localUTPex:
		if !t.pexAllowed() {
			return nil
		}
		peers, err := parsePexMsg(body)
		if err != nil {
			return nil
		}
		const maxPexPerMsg = 50
		const pexMinInInterval = 30 * time.Second
		t.mu.Lock()
		now := time.Now()
		if !p.lastPexInAt.IsZero() && now.Sub(p.lastPexInAt) < pexMinInInterval {
			t.mu.Unlock()
			return nil
		}
		p.lastPexInAt = now
		if len(peers) > maxPexPerMsg {
			peers = peers[:maxPexPerMsg]
		}
		for _, ap := range peers {
			t.addCandidateLocked(ap)
		}
		t.mu.Unlock()
	}
	return nil
}
