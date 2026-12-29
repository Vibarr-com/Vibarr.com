package desktopbrowser

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

const (
	opCont   = 0x0
	opText   = 0x1
	opBinary = 0x2
	opClose  = 0x8
	opPing   = 0x9
	opPong   = 0xA

	maxWSMessageBytes = 16 << 20 // 16 MiB cap for high-res screencast frames
)

// WSConn is a minimal, zero-dependency RFC 6455 WebSocket connection.
type WSConn struct {
	conn   net.Conn
	br     *bufio.Reader
	client bool
	wmu    sync.Mutex
	closed sync.Once
}

func computeAcceptKey(key string) string {
	h := sha1.Sum([]byte(strings.TrimSpace(key) + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

// UpgradeWS upgrades an authenticated HTTP request into a WebSocket connection.
func UpgradeWS(w http.ResponseWriter, r *http.Request) (*WSConn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil, errors.New("missing websocket upgrade header")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		return nil, errors.New("missing Sec-WebSocket-Key")
	}
	rc := http.NewResponseController(w)
	conn, rw, err := rc.Hijack()
	if err != nil {
		return nil, err
	}
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + computeAcceptKey(key) + "\r\n\r\n"
	if _, err := rw.WriteString(resp); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &WSConn{conn: conn, br: rw.Reader, client: false}, nil
}

// DialLocalWS connects a WebSocket client to a local ws://127.0.0.1 endpoint (for CDP).
func DialLocalWS(rawURL string, timeout time.Duration) (*WSConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "ws" || u.Host == "" {
		return nil, fmt.Errorf("invalid local ws url %q", rawURL)
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return nil, errors.New("CDP websocket must target loopback only")
	}
	conn, err := net.DialTimeout("tcp", u.Host, timeout)
	if err != nil {
		return nil, err
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	key := base64.StdEncoding.EncodeToString(nonce[:])

	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		path, u.Host, key)
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := io.WriteString(conn, req); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReaderSize(conn, 64<<10)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		_ = conn.Close()
		return nil, fmt.Errorf("websocket handshake rejected: %s", strings.TrimSpace(statusLine))
	}
	expected := computeAcceptKey(key)
	gotAccept := ""
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Sec-WebSocket-Accept") {
			gotAccept = strings.TrimSpace(v)
		}
	}
	if gotAccept != expected {
		_ = conn.Close()
		return nil, errors.New("websocket accept key mismatch")
	}
	_ = conn.SetDeadline(time.Time{})
	return &WSConn{conn: conn, br: br, client: true}, nil
}

// Close closes the underlying connection cleanly.
func (c *WSConn) Close() error {
	var err error
	c.closed.Do(func() {
		_ = c.writeFrame(opClose, nil)
		err = c.conn.Close()
	})
	return err
}

// WriteText sends a single UTF-8 text WebSocket frame safely across goroutines.
func (c *WSConn) WriteText(payload []byte) error {
	return c.writeFrame(opText, payload)
}

func (c *WSConn) writeFrame(opcode byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()

	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	n := len(payload)
	idx := 2
	maskBit := byte(0)
	if c.client {
		maskBit = 0x80
	}
	switch {
	case n < 126:
		hdr[1] = maskBit | byte(n)
	case n <= 65535:
		hdr[1] = maskBit | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		idx = 4
	default:
		hdr[1] = maskBit | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		idx = 10
	}

	var maskKey [4]byte
	if c.client {
		_, _ = rand.Read(maskKey[:])
		copy(hdr[idx:idx+4], maskKey[:])
		idx += 4
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if _, err := c.conn.Write(hdr[:idx]); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	if !c.client {
		_, err := c.conn.Write(payload)
		return err
	}
	masked := make([]byte, n)
	for i := 0; i < n; i++ {
		masked[i] = payload[i] ^ maskKey[i&3]
	}
	_, err := c.conn.Write(masked)
	return err
}

// ReadText reads the next full text message, handling fragmentation and ping/pong transparently.
func (c *WSConn) ReadText() ([]byte, error) {
	var msg []byte
	for {
		var h2 [2]byte
		if _, err := io.ReadFull(c.br, h2[:]); err != nil {
			return nil, err
		}
		fin := (h2[0] & 0x80) != 0
		op := h2[0] & 0x0f
		masked := (h2[1] & 0x80) != 0
		plen := uint64(h2[1] & 0x7f)

		if plen == 126 {
			var b2 [2]byte
			if _, err := io.ReadFull(c.br, b2[:]); err != nil {
				return nil, err
			}
			plen = uint64(binary.BigEndian.Uint16(b2[:]))
		} else if plen == 127 {
			var b8 [8]byte
			if _, err := io.ReadFull(c.br, b8[:]); err != nil {
				return nil, err
			}
			plen = binary.BigEndian.Uint64(b8[:])
		}
		if plen > maxWSMessageBytes || uint64(len(msg))+plen > maxWSMessageBytes {
			return nil, errors.New("websocket message too large")
		}
		var maskKey [4]byte
		if masked {
			if _, err := io.ReadFull(c.br, maskKey[:]); err != nil {
				return nil, err
			}
		}
		buf := make([]byte, int(plen))
		if plen > 0 {
			if _, err := io.ReadFull(c.br, buf); err != nil {
				return nil, err
			}
			if masked {
				for i := range buf {
					buf[i] ^= maskKey[i&3]
				}
			}
		}

		switch op {
		case opPing:
			_ = c.writeFrame(opPong, buf)
			continue
		case opPong:
			continue
		case opClose:
			return nil, io.EOF
		case opText, opBinary, opCont:
			msg = append(msg, buf...)
			if fin {
				return msg, nil
			}
		}
	}
}
