package downloads

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"fmt"
	"hash/crc32"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
)

func testEncodeYEnc(data []byte) []byte {
	var buf bytes.Buffer
	col := 0
	for _, b := range data {
		enc := (b + 42) & 0xFF
		if enc == 0x00 || enc == '\r' || enc == '\n' || enc == '=' || (col == 0 && enc == '.') {
			buf.WriteByte('=')
			buf.WriteByte((enc + 64) & 0xFF)
			col += 2
		} else {
			buf.WriteByte(enc)
			col++
		}
		if col >= 128 {
			buf.WriteString("\r\n")
			col = 0
		}
	}
	if col > 0 {
		buf.WriteString("\r\n")
	}
	return buf.Bytes()
}

func testYEncPart(name string, totalSize int64, part, total int, begin, end int64, data []byte) []byte {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "=ybegin part=%d total=%d line=128 size=%d name=%s\r\n", part, total, totalSize, name)
	fmt.Fprintf(&buf, "=ypart begin=%d end=%d\r\n", begin, end)
	buf.Write(testEncodeYEnc(data))
	fmt.Fprintf(&buf, "=yend size=%d part=%d pcrc32=%08x\r\n", len(data), part, crc32.ChecksumIEEE(data))
	return buf.Bytes()
}

func startTestNNTP(t *testing.T, user, pass string, articles map[string][]byte) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen nntp: %v", err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(nc net.Conn) {
				defer nc.Close()
				rw := bufio.NewReadWriter(bufio.NewReader(nc), bufio.NewWriter(nc))
				_, _ = rw.WriteString("200 Vibarr Mock NNTP Ready\r\n")
				_ = rw.Flush()
				authed := user == ""
				var gotUser string
				for {
					line, err := rw.ReadString('\n')
					if err != nil {
						return
					}
					cmd := strings.TrimSpace(line)
					upper := strings.ToUpper(cmd)
					switch {
					case strings.HasPrefix(upper, "AUTHINFO USER "):
						gotUser = strings.TrimSpace(cmd[len("AUTHINFO USER "):])
						_, _ = rw.WriteString("381 Password required\r\n")
					case strings.HasPrefix(upper, "AUTHINFO PASS "):
						gotPass := strings.TrimSpace(cmd[len("AUTHINFO PASS "):])
						if gotUser == user && gotPass == pass {
							authed = true
							_, _ = rw.WriteString("281 OK\r\n")
						} else {
							_, _ = rw.WriteString("481 Denied\r\n")
						}
					case strings.HasPrefix(upper, "BODY "):
						if !authed {
							_, _ = rw.WriteString("480 Auth required\r\n")
							break
						}
						mid := strings.Trim(strings.TrimSpace(cmd[len("BODY "):]), "<>")
						body, ok := articles[mid]
						if !ok {
							_, _ = rw.WriteString("430 Missing\r\n")
							break
						}
						_, _ = rw.WriteString("222 0 <" + mid + "> body\r\n")
						for _, bl := range bytes.Split(bytes.TrimSuffix(body, []byte("\r\n")), []byte("\r\n")) {
							if bytes.HasPrefix(bl, []byte(".")) {
								_, _ = rw.WriteString(".")
							}
							_, _ = rw.Write(bl)
							_, _ = rw.WriteString("\r\n")
						}
						_, _ = rw.WriteString(".\r\n")
					case upper == "QUIT":
						_, _ = rw.WriteString("205 Bye\r\n")
						_ = rw.Flush()
						return
					default:
						_, _ = rw.WriteString("500 Unknown\r\n")
					}
					_ = rw.Flush()
				}
			}(conn)
		}
	}()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return fmt.Sprintf("nntp://%s:%d?conns=2", host, port), func() { _ = ln.Close() }
}

func TestNativeUsenetEndToEndWithForeignArticleFailover(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()

	stagingDir := filepath.Join(dir, "staging")
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}

	// Build a valid ZIP archive containing a dummy MKV file.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f, err := zw.Create("Inception.2010.1080p.mkv")
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	mkvPayload := bytes.Repeat([]byte("VIBARR-NATIVE-USENET-VIDEO-DATA!"), 64)
	if _, err := f.Write(mkvPayload); err != nil {
		t.Fatalf("zip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	zipBytes := zipBuf.Bytes()
	mid := len(zipBytes) / 2
	part1 := zipBytes[:mid]
	part2 := zipBytes[mid:]

	art1 := testYEncPart("release.zip", int64(len(zipBytes)), 1, 2, 1, int64(len(part1)), part1)
	art2 := testYEncPart("release.zip", int64(len(zipBytes)), 2, 2, int64(len(part1)+1), int64(len(zipBytes)), part2)
	// Foreign article: valid CRC32 but wrong filename & part!
	foreignPayload := []byte("FOREIGN-CORRUPT-DATA")
	foreignArt := testYEncPart("unrelated.bin", int64(len(foreignPayload)), 9, 9, 1, int64(len(foreignPayload)), foreignPayload)

	// Primary server serves part1 cleanly, returns foreign article for part2.
	primaryURL, stopPrimary := startTestNNTP(t, "u1", "p1", map[string][]byte{
		"seg1@vibarr.test": art1,
		"seg2@vibarr.test": foreignArt,
	})
	defer stopPrimary()

	// Backup fill server serves the genuine part2!
	backupURL, stopBackup := startTestNNTP(t, "u2", "p2", map[string][]byte{
		"seg2@vibarr.test": art2,
	})
	defer stopBackup()

	nzbXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="test@vibarr.local" date="1700000000" subject='Inception 2010 "release.zip" yEnc (1/2)'>
    <groups><group>alt.binaries.movies</group></groups>
    <segments>
      <segment bytes="%d" number="1">seg1@vibarr.test</segment>
      <segment bytes="%d" number="2">seg2@vibarr.test</segment>
    </segments>
  </file>
</nzb>`, len(part1), len(part2))

	nzbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-nzb")
		_, _ = w.Write([]byte(nzbXML))
	}))
	defer nzbSrv.Close()

	svc := NewService(dbm)
	defer svc.Close()
	svc.SetNativeStagingDir(stagingDir)
	svc.SetNativeAllowLoopbackForTest(true)

	ctx := context.Background()
	c1, err := svc.AddClient(ctx, AddClientInput{
		Name: "Primary Usenet", Kind: ClientKindVibarrUsenet, BaseURL: primaryURL, Username: "u1", Secret: "p1",
	})
	if err != nil {
		t.Fatalf("AddClient primary: %v", err)
	}
	if _, err := svc.AddClient(ctx, AddClientInput{
		Name: "Backup Usenet", Kind: ClientKindVibarrUsenet, BaseURL: backupURL, Username: "u2", Secret: "p2",
	}); err != nil {
		t.Fatalf("AddClient backup: %v", err)
	}

	// Test live NNTP connection check.
	tr, err := svc.TestClient(ctx, c1.ID)
	if err != nil || !tr.OK {
		t.Fatalf("TestClient failed: res=%+v err=%v", tr, err)
	}

	// Speed limit round-trip on built-in Usenet.
	if _, err := svc.ControlSpeedLimit(ctx, SpeedLimitInput{ClientID: c1.ID, LimitKBps: 5000}); err != nil {
		t.Fatalf("ControlSpeedLimit set: %v", err)
	}
	lims := svc.PollClientSpeedLimits(ctx)
	if len(lims) < 1 || lims[0].LimitKBps != 5000 {
		t.Fatalf("PollClientSpeedLimits got %+v, want 5000 KiB/s", lims)
	}
	if _, err := svc.ControlSpeedLimit(ctx, SpeedLimitInput{ClientID: c1.ID, LimitKBps: 0}); err != nil {
		t.Fatalf("ControlSpeedLimit clear: %v", err)
	}

	// Grab NZB -> native Usenet downloads, rejects foreign part2 from primary, fails over to backup, unpacks ZIP!
	item, disp, err := svc.Grab(ctx, GrabInput{
		ReleaseTitle: "Inception.2010.1080p.WEB-DL",
		Link:         nzbSrv.URL + "/inception.nzb",
		Protocol:     "usenet",
	})
	if err != nil {
		t.Fatalf("Grab failed: %v", err)
	}
	if !disp.Dispatched || disp.ClientKind != ClientKindVibarrUsenet || !strings.HasPrefix(disp.ExternalID, "vibarr_nzb_") {
		t.Fatalf("unexpected dispatch: %+v item=%+v", disp, item)
	}

	deadline := time.Now().Add(5 * time.Second)
	var doneItem *CompletedDownload
	for time.Now().Before(deadline) {
		completed, errs := svc.PollCompleted(ctx)
		if len(errs) > 0 {
			t.Fatalf("PollCompleted errors: %v", errs)
		}
		for i := range completed {
			if completed[i].ExternalID == disp.ExternalID {
				doneItem = &completed[i]
				break
			}
		}
		if doneItem != nil {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if doneItem == nil {
		t.Fatalf("native Usenet download did not complete in time")
	}
	if doneItem.Failed {
		t.Fatalf("native Usenet download failed: %s", doneItem.FailReason)
	}

	extractedPath := filepath.Join(doneItem.OutputPath, "Inception.2010.1080p.mkv")
	gotBytes, err := os.ReadFile(extractedPath)
	if err != nil {
		t.Fatalf("expected unpacked MKV at %s: %v", extractedPath, err)
	}
	if !bytes.Equal(gotBytes, mkvPayload) {
		t.Fatalf("extracted MKV bytes mismatch (len %d vs %d)", len(gotBytes), len(mkvPayload))
	}

	// Remove completed item with deleteFiles=true cleans up staging folder cleanly.
	if err := svc.RemoveFromClient(ctx, c1.ID, disp.ExternalID, true); err != nil {
		t.Fatalf("RemoveFromClient failed: %v", err)
	}
	if _, err := os.Stat(doneItem.OutputPath); !os.IsNotExist(err) {
		t.Fatalf("expected staging output dir %s to be deleted", doneItem.OutputPath)
	}
}

func TestDownloaderModeIsAlwaysBuiltin(t *testing.T) {
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbm.Close()
	ctx := context.Background()

	if got := EffectiveDownloaderMode(ctx, dbm); got != DownloaderModeBuiltin {
		t.Fatalf("fresh EffectiveDownloaderMode = %q, want builtin", got)
	}
	for _, in := range []string{"", "builtin", "internal", "external", "3rd_party", "both", "bogus"} {
		if norm := NormalizeDownloaderMode(in); norm != DownloaderModeBuiltin {
			t.Fatalf("NormalizeDownloaderMode(%q) = %q", in, norm)
		}
	}

	if _, err := dbm.Main.ExecContext(ctx, `INSERT INTO download_clients (name, kind, base_url, enabled, created_at, updated_at) VALUES ('Old', 'sabnzbd', 'http://127.0.0.1:8080', 1, 't', 't')`); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	if got := EffectiveDownloaderMode(ctx, dbm); got != DownloaderModeBuiltin {
		t.Fatalf("legacy row EffectiveDownloaderMode = %q, want builtin", got)
	}
}
