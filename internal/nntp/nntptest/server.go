// Package nntptest provides a scriptable fake NNTP (Usenet) server for tests. It serves
// yEnc-encoded articles for generated or file-backed payloads without holding them in memory,
// supports TLS and AUTHINFO, counts sockets, and can be told to misbehave per article
// (missing articles, resets, stalls, trickles, endless bodies, corrupt CRCs, wrong sizes, foreign articles, connection limits).
//
// The package only depends on the standard library so the same source can also be compiled as a
// stand-alone process for end-to-end runs against a real Vibarr instance.
package nntptest

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Fault tells the server how to answer one BODY request.
type Fault int

const (
	FaultNone      Fault = iota
	FaultMissing         // 430 No such article
	FaultReset           // send half of the body, then drop the TCP connection
	FaultStall           // send half of the body, then go silent (connection stays open)
	FaultCRC             // flip one payload byte so the yEnc pcrc32 no longer matches
	FaultWrongSize       // =yend size and =ypart range disagree with the payload
	FaultForeign         // answer with a valid article that belongs to a different file
	FaultConnLimit       // 502 Too many connections, then close
	FaultIdle            // 400 Idle timeout, then close
	FaultAuth            // 480 Authentication required (session lost)
	FaultFarOffset       // valid article whose =ypart range sits far beyond the real file size
	FaultServerErr       // 503 Internal fault, then close
	FaultTrickle         // send the body one line at a time with TrickleDelay between lines
	FaultEndless         // send body lines without end until the client hangs up
)

// File is one file posted to the fake server.
type File struct {
	Name    string // real file name carried in the yEnc header
	Subject string // file name shown in the NZB subject (obfuscated posts); defaults to Name
	Size    int64
	SegSize int    // decoded bytes per article; defaults to 700 KiB
	Seed    uint64 // generated content seed (ignored when Data or Path is set)
	Prefix  []byte // overrides the first bytes of generated content (magic numbers)
	Data    []byte // in-memory content
	Path    string // content read from a file on disk
	// OmitNZBBytes leaves the bytes="" attribute out of the NZB for this file.
	OmitNZBBytes bool
	// NamePerArticle gives every article of the file its own scrambled yEnc name.
	NamePerArticle bool
}

func (f *File) segSize() int {
	if f.SegSize > 0 {
		return f.SegSize
	}
	return 700 << 10
}

// Segments returns the number of articles the file is split into.
func (f *File) Segments() int {
	if f.Size <= 0 {
		return 1
	}
	return int((f.Size + int64(f.segSize()) - 1) / int64(f.segSize()))
}

func splitmix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// ReadAt fills p with the file content at off. Generated content is a pure function of
// (Seed, offset), so arbitrarily large payloads need no storage.
func (f *File) ReadAt(p []byte, off int64) (int, error) {
	if off >= f.Size {
		return 0, io.EOF
	}
	if int64(len(p)) > f.Size-off {
		p = p[:f.Size-off]
	}
	switch {
	case f.Data != nil:
		copy(p, f.Data[off:])
	case f.Path != "":
		fh, err := os.Open(f.Path)
		if err != nil {
			return 0, err
		}
		defer fh.Close()
		if _, err := fh.ReadAt(p, off); err != nil && err != io.EOF {
			return 0, err
		}
	default:
		for i := 0; i < len(p); {
			pos := off + int64(i)
			word := splitmix64(f.Seed + uint64(pos>>3))
			for b := int(pos & 7); b < 8 && i < len(p); b++ {
				p[i] = byte(word >> (8 * uint(b)))
				i++
			}
		}
		if off < int64(len(f.Prefix)) {
			copy(p, f.Prefix[off:])
		}
	}
	return len(p), nil
}

// WriteTo streams the whole file content (used by tests to hash the expected payload).
func (f *File) WriteTo(w io.Writer) (int64, error) {
	buf := make([]byte, 1<<20)
	var off int64
	for off < f.Size {
		n, err := f.ReadAt(buf, off)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return off, werr
			}
			off += int64(n)
		}
		if err != nil {
			return off, err
		}
	}
	return off, nil
}

// Stats are live counters exposed by the fake server.
type Stats struct {
	CurConns  int64
	PeakConns int64
	// PeakTransfers is the highest number of BODY requests answered at the same time.
	PeakTransfers int64
	TotalConns    int64
	Bodies        int64
	BytesOut      int64
	AuthFails     int64
	Rejected502   int64
}

// Server is a fake NNTP server.
type Server struct {
	// User / Pass enable AUTHINFO when User is non-empty.
	User, Pass string
	// AuthFailCode is the status sent for bad credentials (default 481).
	AuthFailCode int
	// MaxConns > 0 makes the server answer "502 Too many connections" to sockets above the limit.
	MaxConns int
	// LimitAfterAuth sends the 502 after AUTHINFO PASS instead of as the greeting.
	LimitAfterAuth bool
	// LimitReply replaces the connection-limit reply sent after AUTHINFO PASS.
	LimitReply string
	// SignInFault, when it returns a reply, sends that instead of checking the password and ends
	// the session. attempt starts at 1 and counts AUTHINFO PASS commands across all connections.
	SignInFault func(attempt int) string
	// NoGreeting accepts sockets and never says anything.
	NoGreeting bool
	// IdleTimeout > 0 closes idle sessions with "400 Idle timeout".
	IdleTimeout time.Duration
	// BodyDelay slows every BODY answer down.
	BodyDelay time.Duration
	// TrickleDelay is the pause between the lines of a FaultTrickle body (default 50 ms).
	TrickleDelay time.Duration
	// Fault decides how one BODY request is answered. attempt starts at 1 and counts requests
	// for that article across all connections.
	Fault func(set string, file, part, attempt int) Fault

	mu       sync.Mutex
	sets     map[string][]File
	attempts map[string]int
	conns    map[net.Conn]struct{}
	ln       net.Listener
	closed   bool
	wg       sync.WaitGroup

	cur, peak, total, bodies, bytesOut, authFails, rejected atomic.Int64
	transfers, peakTransfers, signIns                       atomic.Int64
}

// New returns an unstarted fake server.
func New() *Server {
	return &Server{
		sets:     map[string][]File{},
		attempts: map[string]int{},
		conns:    map[net.Conn]struct{}{},
	}
}

// AddSet registers the files of one release under a set name (letters, digits and dashes).
func (s *Server) AddSet(name string, files []File) {
	s.mu.Lock()
	s.sets[name] = files
	s.mu.Unlock()
}

// Files returns the files of a set.
func (s *Server) Files(set string) []File {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sets[set]
}

// MessageID returns the Message-ID (without angle brackets) for one article.
func MessageID(set string, file, part int) string {
	return fmt.Sprintf("p%d.f%d.%s@nntptest.invalid", part, file, set)
}

func parseMessageID(mid string) (set string, file, part int, ok bool) {
	mid = strings.Trim(strings.TrimSpace(mid), "<>")
	local, _, found := strings.Cut(mid, "@")
	if !found {
		return "", 0, 0, false
	}
	bits := strings.SplitN(local, ".", 3)
	if len(bits) != 3 || !strings.HasPrefix(bits[0], "p") || !strings.HasPrefix(bits[1], "f") {
		return "", 0, 0, false
	}
	p, perr := strconv.Atoi(bits[0][1:])
	f, ferr := strconv.Atoi(bits[1][1:])
	if perr != nil || ferr != nil {
		return "", 0, 0, false
	}
	return bits[2], f, p, true
}

func xmlEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NZB renders the NZB document for a set. password is emitted as <meta type="password"> when set.
func (s *Server) NZB(set, password string) []byte {
	files := s.Files(set)
	var b bytes.Buffer
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<nzb xmlns=\"http://www.newzbin.com/DTD/2003/nzb\">\n")
	if password != "" {
		fmt.Fprintf(&b, " <head><meta type=\"password\">%s</meta></head>\n", xmlEscape(password))
	}
	for fi := range files {
		f := &files[fi]
		subj := f.Subject
		if subj == "" {
			subj = f.Name
		}
		n := f.Segments()
		fmt.Fprintf(&b, " <file poster=\"poster@nntptest.invalid\" date=\"1700000000\" subject=\"[%d/%d] - &quot;%s&quot; yEnc (1/%d)\">\n  <groups><group>alt.binaries.test</group></groups>\n  <segments>\n",
			fi+1, len(files), xmlEscape(subj), n)
		for p := 1; p <= n; p++ {
			begin := int64(p-1) * int64(f.segSize())
			size := int64(f.segSize())
			if begin+size > f.Size {
				size = f.Size - begin
			}
			if f.OmitNZBBytes {
				fmt.Fprintf(&b, "   <segment number=\"%d\">%s</segment>\n", p, MessageID(set, fi, p))
			} else {
				// Real NZBs carry the encoded article size, which is a few percent above the payload.
				fmt.Fprintf(&b, "   <segment bytes=\"%d\" number=\"%d\">%s</segment>\n", size+size/32+512, p, MessageID(set, fi, p))
			}
		}
		b.WriteString("  </segments>\n </file>\n")
	}
	b.WriteString("</nzb>\n")
	return b.Bytes()
}

// Start listens on addr ("127.0.0.1:0" for an ephemeral port). tlsCfg may be nil for plain NNTP.
func (s *Server) Start(addr string, tlsCfg *tls.Config) (string, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			raw, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			s.mu.Lock()
			if s.closed {
				s.mu.Unlock()
				_ = raw.Close()
				return
			}
			s.conns[raw] = struct{}{}
			s.mu.Unlock()
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.serve(raw, tlsCfg)
			}()
		}
	}()
	return ln.Addr().String(), nil
}

// Close stops the listener and drops every open connection.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	ln := s.ln
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	s.wg.Wait()
}

// DropAll force-closes every open client connection (the listener keeps accepting).
func (s *Server) DropAll() {
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
}

// Stats returns a snapshot of the live counters.
func (s *Server) Stats() Stats {
	return Stats{
		CurConns:      s.cur.Load(),
		PeakConns:     s.peak.Load(),
		PeakTransfers: s.peakTransfers.Load(),
		TotalConns:    s.total.Load(),
		Bodies:        s.bodies.Load(),
		BytesOut:      s.bytesOut.Load(),
		AuthFails:     s.authFails.Load(),
		Rejected502:   s.rejected.Load(),
	}
}

func (s *Server) serve(raw net.Conn, tlsCfg *tls.Config) {
	defer func() {
		_ = raw.Close()
		s.mu.Lock()
		delete(s.conns, raw)
		s.mu.Unlock()
	}()
	var nc net.Conn = raw
	if tlsCfg != nil {
		tc := tls.Server(raw, tlsCfg)
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err != nil {
			return
		}
		_ = tc.SetDeadline(time.Time{})
		nc = tc
	}
	s.total.Add(1)
	cur := s.cur.Add(1)
	defer s.cur.Add(-1)
	for {
		pk := s.peak.Load()
		if cur <= pk || s.peak.CompareAndSwap(pk, cur) {
			break
		}
	}

	br := bufio.NewReaderSize(nc, 4<<10)
	bw := bufio.NewWriterSize(nc, 256<<10)
	say := func(line string) bool {
		_, _ = bw.WriteString(line + "\r\n")
		return bw.Flush() == nil
	}

	if s.NoGreeting {
		_, _ = io.Copy(io.Discard, nc) // hold the socket until the client gives up
		return
	}
	overLimit := s.MaxConns > 0 && cur > int64(s.MaxConns)
	if overLimit && !s.LimitAfterAuth {
		s.rejected.Add(1)
		say("502 Too many connections for your account")
		return
	}
	if !say("200 nntptest ready") {
		return
	}
	authed := s.User == ""
	gotUser := ""
	for {
		if s.IdleTimeout > 0 {
			_ = nc.SetReadDeadline(time.Now().Add(s.IdleTimeout))
		}
		line, err := br.ReadString('\n')
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() && s.IdleTimeout > 0 {
				say("400 Idle timeout, closing connection")
			}
			return
		}
		cmd := strings.TrimSpace(line)
		upper := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(upper, "AUTHINFO USER "):
			gotUser = strings.TrimSpace(cmd[len("AUTHINFO USER "):])
			if !say("381 Password required") {
				return
			}
		case strings.HasPrefix(upper, "AUTHINFO PASS "):
			if overLimit {
				s.rejected.Add(1)
				reply := s.LimitReply
				if reply == "" {
					reply = "502 Too many connections for your account"
				}
				say(reply)
				return
			}
			if s.SignInFault != nil {
				if reply := s.SignInFault(int(s.signIns.Add(1))); reply != "" {
					say(reply)
					return
				}
			}
			if gotUser == s.User && strings.TrimSpace(cmd[len("AUTHINFO PASS "):]) == s.Pass {
				authed = true
				if !say("281 Authentication accepted") {
					return
				}
				break
			}
			s.authFails.Add(1)
			code := s.AuthFailCode
			if code == 0 {
				code = 481
			}
			if !say(fmt.Sprintf("%d Authentication failed", code)) {
				return
			}
		case strings.HasPrefix(upper, "BODY "):
			if !authed {
				if !say("480 Authentication required") {
					return
				}
				break
			}
			if !s.body(nc, bw, strings.TrimSpace(cmd[len("BODY "):])) {
				return
			}
		case upper == "QUIT":
			say("205 Bye")
			return
		default:
			if !say("500 Unknown command") {
				return
			}
		}
	}
}

// body answers one BODY command. It returns false when the session must end.
func (s *Server) body(nc net.Conn, bw *bufio.Writer, rawMID string) bool {
	say := func(line string) bool {
		_, _ = bw.WriteString(line + "\r\n")
		return bw.Flush() == nil
	}
	active := s.transfers.Add(1)
	defer s.transfers.Add(-1)
	for {
		pk := s.peakTransfers.Load()
		if active <= pk || s.peakTransfers.CompareAndSwap(pk, active) {
			break
		}
	}
	set, fi, part, ok := parseMessageID(rawMID)
	s.mu.Lock()
	files := s.sets[set]
	key := strings.Trim(rawMID, "<>")
	s.attempts[key]++
	attempt := s.attempts[key]
	s.mu.Unlock()
	if !ok || fi < 0 || fi >= len(files) || part < 1 || part > files[fi].Segments() {
		return say("430 No such article")
	}
	fault := FaultNone
	if s.Fault != nil {
		fault = s.Fault(set, fi, part, attempt)
	}
	switch fault {
	case FaultMissing:
		return say("430 No such article")
	case FaultConnLimit:
		say("502 Too many connections for your account")
		return false
	case FaultIdle:
		say("400 Idle timeout, closing connection")
		return false
	case FaultAuth:
		return say("480 Authentication required")
	case FaultServerErr:
		say("503 Internal fault")
		return false
	}
	if s.BodyDelay > 0 {
		time.Sleep(s.BodyDelay)
	}
	if fault == FaultForeign {
		// A different, internally valid article: another file when there is one, else another name.
		if len(files) > 1 {
			fi = (fi + 1) % len(files)
			if part > files[fi].Segments() {
				part = 1
			}
		}
	}
	f := &files[fi]
	begin := int64(part-1) * int64(f.segSize())
	size := int64(f.segSize())
	if begin+size > f.Size {
		size = f.Size - begin
	}
	if size < 0 {
		size = 0
	}
	data := make([]byte, size)
	if size > 0 {
		if _, err := f.ReadAt(data, begin); err != nil && err != io.EOF {
			say("503 backing file error")
			return false
		}
	}
	crc := crc32.ChecksumIEEE(data)
	name := f.Name
	if fault == FaultForeign && len(files) == 1 {
		name = "foreign-" + name
	}
	if f.NamePerArticle {
		name = fmt.Sprintf("%016x", (f.Seed+1)*0x9e3779b97f4a7c15^uint64(part)*0xbf58476d1ce4e5b9)
	}
	hdrBegin, hdrEnd, endSize, fileSize := begin+1, begin+size, size, f.Size
	if fault == FaultForeign && len(files) == 1 {
		fileSize += 1 << 20
	}
	switch fault {
	case FaultCRC:
		if len(data) > 0 {
			data[len(data)/2] ^= 0x5a
		}
	case FaultWrongSize:
		endSize = size + 17
		hdrEnd = begin + size + 17
	case FaultFarOffset:
		hdrBegin += 1 << 50
		hdrEnd += 1 << 50
		fileSize = 0
	}

	var art bytes.Buffer
	art.Grow(len(data) + len(data)/32 + 512)
	fmt.Fprintf(&art, "=ybegin part=%d total=%d line=128 size=%d name=%s\r\n", part, f.Segments(), fileSize, name)
	fmt.Fprintf(&art, "=ypart begin=%d end=%d\r\n", hdrBegin, hdrEnd)
	encodeYEnc(&art, data)
	fmt.Fprintf(&art, "=yend size=%d part=%d pcrc32=%08x\r\n", endSize, part, crc)
	payload := art.Bytes()

	_, _ = bw.WriteString("222 0 <" + strings.Trim(rawMID, "<>") + "> body\r\n")
	if fault == FaultReset || fault == FaultStall {
		_, _ = bw.Write(payload[:len(payload)/2])
		_ = bw.Flush()
		if fault == FaultReset {
			if tc, isTCP := nc.(*net.TCPConn); isTCP {
				_ = tc.SetLinger(0)
			}
			return false
		}
		_, _ = io.Copy(io.Discard, nc) // stay silent until the client hangs up
		return false
	}
	if fault == FaultEndless {
		line := append(bytes.Repeat([]byte{'x'}, 126), '\r', '\n')
		for {
			if _, err := bw.Write(line); err != nil {
				return false
			}
		}
	}
	if fault == FaultTrickle {
		delay := s.TrickleDelay
		if delay <= 0 {
			delay = 50 * time.Millisecond
		}
		for len(payload) > 0 {
			end := bytes.IndexByte(payload, '\n') + 1
			if end == 0 {
				end = len(payload)
			}
			_, _ = bw.Write(payload[:end])
			if bw.Flush() != nil {
				return false
			}
			payload = payload[end:]
			time.Sleep(delay)
		}
	}
	_, _ = bw.Write(payload)
	_, _ = bw.WriteString(".\r\n")
	if bw.Flush() != nil {
		return false
	}
	s.bodies.Add(1)
	s.bytesOut.Add(int64(len(payload)))
	return true
}

// encodeYEnc writes yEnc payload lines (128 columns) for data, including NNTP dot-stuffing.
func encodeYEnc(dst *bytes.Buffer, data []byte) {
	col := 0
	for _, b := range data {
		enc := b + 42
		switch {
		case enc == 0x00 || enc == '\r' || enc == '\n' || enc == '=':
			dst.WriteByte('=')
			dst.WriteByte(enc + 64)
			col += 2
		case col == 0 && enc == '.':
			// NNTP dot-stuffing: a line starting with "." is sent as "..".
			dst.WriteString("..")
			col++
		default:
			dst.WriteByte(enc)
			col++
		}
		if col >= 128 {
			dst.WriteString("\r\n")
			col = 0
		}
	}
	if col > 0 {
		dst.WriteString("\r\n")
	}
}
