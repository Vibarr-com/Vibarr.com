package torrent

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
)

const (
	protocolID = "BitTorrent protocol"

	msgChoke         = 0
	msgUnchoke       = 1
	msgInterested    = 2
	msgNotInterested = 3
	msgHave          = 4
	msgBitfield      = 5
	msgRequest       = 6
	msgPiece         = 7
	msgCancel        = 8
	msgExtended      = 20

	// BlockSize is the request size used when downloading.
	BlockSize = 16 << 10
	// maxServedBlock is the largest block request Vibarr answers.
	maxServedBlock = 32 << 10
	maxMessageLen  = 256 << 10

	extHandshakeID = 0
	// Local extended message IDs announced in our extended handshake.
	localUTMetadata = 1
	localUTPex      = 2

	metadataPieceSize = 16 << 10
	maxPexPeers       = 50
)

var errBadMessage = errors.New("malformed peer message")

// handshake is the 68-byte BitTorrent handshake.
type handshake struct {
	Reserved [8]byte
	InfoHash InfoHash
	PeerID   [20]byte
}

func (h handshake) supportsExtensions() bool { return h.Reserved[5]&0x10 != 0 }

func writeHandshake(w io.Writer, hash InfoHash, peerID [20]byte) error {
	buf := make([]byte, 68)
	buf[0] = byte(len(protocolID))
	copy(buf[1:20], protocolID)
	buf[25] |= 0x10 // extension protocol
	copy(buf[28:48], hash[:])
	copy(buf[48:68], peerID[:])
	_, err := w.Write(buf)
	return err
}

func readHandshake(r io.Reader) (handshake, error) {
	var h handshake
	buf := make([]byte, 68)
	if _, err := io.ReadFull(r, buf); err != nil {
		return h, err
	}
	if buf[0] != byte(len(protocolID)) || string(buf[1:20]) != protocolID {
		return h, errors.New("not a BitTorrent handshake")
	}
	copy(h.Reserved[:], buf[20:28])
	copy(h.InfoHash[:], buf[28:48])
	copy(h.PeerID[:], buf[48:68])
	return h, nil
}

// message is one peer wire message; a nil message is a keep-alive.
type message struct {
	ID      byte
	Payload []byte
}

func readMessage(r io.Reader) (*message, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(lenBuf[:])
	if n == 0 {
		return nil, nil
	}
	if n > maxMessageLen {
		return nil, fmt.Errorf("peer message of %d bytes is too large", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return &message{ID: buf[0], Payload: buf[1:]}, nil
}

func encodeMessage(id byte, payload ...[]byte) []byte {
	n := 1
	for _, p := range payload {
		n += len(p)
	}
	out := make([]byte, 4+n)
	binary.BigEndian.PutUint32(out, uint32(n))
	out[4] = id
	off := 5
	for _, p := range payload {
		off += copy(out[off:], p)
	}
	return out
}

func keepAliveMessage() []byte { return []byte{0, 0, 0, 0} }

func haveMessage(idx int) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(idx))
	return encodeMessage(msgHave, b[:])
}

func blockMessage(id byte, idx, begin, length int) []byte {
	var b [12]byte
	binary.BigEndian.PutUint32(b[0:], uint32(idx))
	binary.BigEndian.PutUint32(b[4:], uint32(begin))
	binary.BigEndian.PutUint32(b[8:], uint32(length))
	return encodeMessage(id, b[:])
}

func pieceMessage(idx, begin int, data []byte) []byte {
	var b [8]byte
	binary.BigEndian.PutUint32(b[0:], uint32(idx))
	binary.BigEndian.PutUint32(b[4:], uint32(begin))
	return encodeMessage(msgPiece, b[:], data)
}

func parseBlockRef(p []byte) (idx, begin, length int, err error) {
	if len(p) != 12 {
		return 0, 0, 0, errBadMessage
	}
	return int(binary.BigEndian.Uint32(p[0:])), int(binary.BigEndian.Uint32(p[4:])), int(binary.BigEndian.Uint32(p[8:])), nil
}

func extendedMessage(id byte, body []byte, tail []byte) []byte {
	return encodeMessage(msgExtended, []byte{id}, body, tail)
}

// bitset is a piece bitfield in wire order (high bit first).
type bitset []byte

func newBitset(n int) bitset { return make(bitset, (n+7)/8) }

func (b bitset) get(i int) bool {
	return i >= 0 && i/8 < len(b) && b[i/8]&(0x80>>(uint(i)%8)) != 0
}

func (b bitset) set(i int) {
	if i >= 0 && i/8 < len(b) {
		b[i/8] |= 0x80 >> (uint(i) % 8)
	}
}

func (b bitset) clear(i int) {
	if i >= 0 && i/8 < len(b) {
		b[i/8] &^= 0x80 >> (uint(i) % 8)
	}
}

// extHandshake is the parsed BEP 10 extended handshake of a peer.
type extHandshake struct {
	IDs          map[string]int
	MetadataSize int
	ListenPort   int
	Client       string
}

func buildExtHandshake(metaSize int, listenPort int, pex bool) []byte {
	m := map[string]any{"ut_metadata": int64(localUTMetadata)}
	if pex {
		m["ut_pex"] = int64(localUTPex)
	}
	d := map[string]any{"m": m, "v": "Vibarr", "reqq": int64(250)}
	if metaSize > 0 {
		d["metadata_size"] = int64(metaSize)
	}
	if listenPort > 0 {
		d["p"] = int64(listenPort)
	}
	body, _ := Encode(d)
	return extendedMessage(extHandshakeID, body, nil)
}

func parseExtHandshake(p []byte) (extHandshake, error) {
	out := extHandshake{IDs: map[string]int{}}
	v, err := Decode(p)
	if err != nil {
		return out, err
	}
	d, ok := v.(map[string]any)
	if !ok {
		return out, errBadMessage
	}
	if m, ok := d["m"].(map[string]any); ok {
		for _, k := range []string{"ut_metadata", "ut_pex"} {
			if id, ok := m[k].(int64); ok && id > 0 && id < 256 {
				out.IDs[k] = int(id)
			}
		}
	}
	if n, ok := d["metadata_size"].(int64); ok && n > 0 && n <= MaxTorrentFileBytes {
		out.MetadataSize = int(n)
	}
	if n, ok := d["p"].(int64); ok && n > 0 && n <= 65535 {
		out.ListenPort = int(n)
	}
	if s, ok := d["v"].(string); ok && len(s) <= 64 {
		out.Client = sanitizeText(s)
	}
	return out, nil
}

// metadataMsg is a BEP 9 ut_metadata message.
type metadataMsg struct {
	Type  int // 0 request, 1 data, 2 reject
	Piece int
	Total int
	Data  []byte
}

func buildMetadataMsg(remoteID int, typ, piece, total int, data []byte) []byte {
	d := map[string]any{"msg_type": int64(typ), "piece": int64(piece)}
	if typ == 1 {
		d["total_size"] = int64(total)
	}
	body, _ := Encode(d)
	return extendedMessage(byte(remoteID), body, data)
}

func parseMetadataMsg(p []byte) (metadataMsg, error) {
	var out metadataMsg
	v, n, err := DecodePrefix(p)
	if err != nil {
		return out, err
	}
	d, ok := v.(map[string]any)
	if !ok {
		return out, errBadMessage
	}
	t, ok1 := d["msg_type"].(int64)
	piece, ok2 := d["piece"].(int64)
	if !ok1 || !ok2 || t < 0 || t > 0xff || piece < 0 || piece > MaxTorrentFileBytes/metadataPieceSize {
		return out, errBadMessage
	}
	out.Type, out.Piece = int(t), int(piece)
	if total, ok := d["total_size"].(int64); ok && total > 0 && total <= MaxTorrentFileBytes {
		out.Total = int(total)
	}
	out.Data = p[n:]
	return out, nil
}

// buildPexMsg builds a BEP 11 ut_pex message with IPv4/IPv6 added and dropped peers.
func buildPexMsg(remoteID int, added, dropped []netip.AddrPort) []byte {
	var a4, a6, d4, d6 bytes.Buffer
	put := func(v4, v6 *bytes.Buffer, ap netip.AddrPort) {
		a := ap.Addr().Unmap()
		var port [2]byte
		binary.BigEndian.PutUint16(port[:], ap.Port())
		if a.Is4() {
			b := a.As4()
			v4.Write(b[:])
			v4.Write(port[:])
		} else {
			b := a.As16()
			v6.Write(b[:])
			v6.Write(port[:])
		}
	}
	for _, ap := range added {
		put(&a4, &a6, ap)
	}
	for _, ap := range dropped {
		put(&d4, &d6, ap)
	}
	d := map[string]any{
		"added":    a4.Bytes(),
		"added.f":  bytes.Repeat([]byte{0}, a4.Len()/6),
		"dropped":  d4.Bytes(),
		"added6":   a6.Bytes(),
		"dropped6": d6.Bytes(),
	}
	body, _ := Encode(d)
	return extendedMessage(byte(remoteID), body, nil)
}

func parsePexMsg(p []byte) ([]netip.AddrPort, error) {
	v, err := Decode(p)
	if err != nil {
		return nil, err
	}
	d, ok := v.(map[string]any)
	if !ok {
		return nil, errBadMessage
	}
	var out []netip.AddrPort
	if s, ok := d["added"].(string); ok {
		out = append(out, parseCompactPeers([]byte(s), 6)...)
	}
	if s, ok := d["added6"].(string); ok {
		out = append(out, parseCompactPeers([]byte(s), 18)...)
	}
	if len(out) > maxPexPeers*2 {
		out = out[:maxPexPeers*2]
	}
	return out, nil
}
