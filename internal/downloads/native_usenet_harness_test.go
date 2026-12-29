package downloads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/db"
	"github.com/vibarr/vibarr/internal/nntp/nntptest"
)

// nativeHarness wires a real downloads.Service (with its built-in Usenet engine) to a fake NNTP server.
type nativeHarness struct {
	t       testing.TB
	dbm     *db.Manager
	svc     *Service
	srv     *nntptest.Server
	addr    string
	staging string
	cred    clientCreds
	conns   int
	// tune, when set, adjusts the engine timings on every boot.
	tune func(*nativeTuning)
}

func newNativeHarness(t testing.TB, srv *nntptest.Server, conns int) *nativeHarness {
	t.Helper()
	dir := t.TempDir()
	dbm, err := db.Open(filepath.Join(dir, "main.db"), filepath.Join(dir, "logs.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	staging := filepath.Join(dir, "staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}
	if srv.User == "" {
		srv.User, srv.Pass = "user", "pass"
	}
	addr, err := srv.Start("127.0.0.1:0", nil)
	if err != nil {
		t.Fatalf("start fake NNTP: %v", err)
	}
	h := &nativeHarness{t: t, dbm: dbm, srv: srv, addr: addr, staging: staging, conns: conns}
	h.boot()
	cl, err := h.svc.AddClient(context.Background(), AddClientInput{
		Name: "BuiltIn", Kind: ClientKindVibarrUsenet,
		BaseURL: fmt.Sprintf("nntp://%s?conns=%d", addr, conns), Username: "user", Secret: "pass",
	})
	if err != nil {
		t.Fatalf("AddClient: %v", err)
	}
	h.cred = clientCreds{ID: cl.ID, Name: cl.Name, Kind: ClientKindVibarrUsenet, Enabled: true}
	t.Cleanup(func() {
		h.svc.Close()
		srv.Close()
		_ = dbm.Close()
	})
	return h
}

// boot (re)creates the Service on the same database and Staging folder, like a process start.
func (h *nativeHarness) boot() {
	h.svc = NewService(h.dbm)
	h.svc.SetNativeStagingDir(h.staging)
	h.svc.SetNativeAllowLoopbackForTest(true)
	h.svc.native.SetFreeBytesForTest(func(string) (uint64, error) { return 1 << 40, nil })
	if h.tune != nil {
		h.svc.native.SetTuningForTest(h.tune)
	}
}

// reboot stops the Service gracefully and starts a new one on the same data.
func (h *nativeHarness) reboot() {
	h.t.Helper()
	h.svc.Close()
	h.waitIdle()
	h.boot()
}

// payloadFiles lists what a job left in its Staging folder, without the downloader's own marker.
func payloadFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var names []string
	for _, ent := range entries {
		if ent.Name() != nativeJobMarkerName {
			names = append(names, ent.Name())
		}
	}
	sort.Strings(names)
	return names
}

// crash abandons the running Service without any graceful shutdown work: the engine's
// goroutines are stopped (so the test does not leak) but nothing is persisted on the way out,
// which is what a SIGKILL or power loss leaves behind on disk.
func (h *nativeHarness) crash() {
	h.t.Helper()
	snap := h.snapshotState()
	h.svc.Close()
	h.waitIdle()
	h.restoreState(snap)
}

func (h *nativeHarness) stateDir() string { return filepath.Join(h.staging, nativeStateDirName) }

func (h *nativeHarness) snapshotState() map[string][]byte {
	out := map[string][]byte{}
	entries, _ := os.ReadDir(h.stateDir())
	for _, ent := range entries {
		if raw, err := os.ReadFile(filepath.Join(h.stateDir(), ent.Name())); err == nil {
			out[ent.Name()] = raw
		}
	}
	return out
}

func (h *nativeHarness) restoreState(snap map[string][]byte) {
	entries, _ := os.ReadDir(h.stateDir())
	for _, ent := range entries {
		_ = os.Remove(filepath.Join(h.stateDir(), ent.Name()))
	}
	for name, raw := range snap {
		_ = os.WriteFile(filepath.Join(h.stateDir(), name), raw, 0o600)
	}
}

// waitIdle waits until the fake server has no client sockets left.
func (h *nativeHarness) waitIdle() {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if h.srv.Stats().CurConns == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatalf("fake NNTP server still has %d open sockets", h.srv.Stats().CurConns)
}

func (h *nativeHarness) submit(set, title, password string) string {
	h.t.Helper()
	id, err := h.svc.native.Submit(context.Background(), h.cred, title, h.srv.NZB(set, password))
	if err != nil {
		h.t.Fatalf("Submit %s: %v", set, err)
	}
	return id
}

func (h *nativeHarness) queueItem(extID string) *LiveQueueItem {
	for _, it := range h.svc.native.PollQueue(0) {
		if it.ExternalID == extID {
			cp := it
			return &cp
		}
	}
	return nil
}

func (h *nativeHarness) completed(extID string) *CompletedDownload {
	for _, c := range h.svc.native.PollCompleted(0) {
		if c.ExternalID == extID {
			cp := c
			return &cp
		}
	}
	return nil
}

func (h *nativeHarness) waitCompleted(extID string, timeout time.Duration) *CompletedDownload {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c := h.completed(extID); c != nil {
			return c
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatalf("job %s did not finish within %s; queue=%+v", extID, timeout, h.svc.native.PollQueue(0))
	return nil
}

// waitQueue polls until cond accepts the live queue item (nil when the job left the queue).
func (h *nativeHarness) waitQueue(extID string, timeout time.Duration, what string, cond func(*LiveQueueItem) bool) *LiveQueueItem {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		it := h.queueItem(extID)
		if cond(it) {
			return it
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("timed out waiting for %s; item=%+v completed=%+v", what, h.queueItem(extID), h.completed(extID))
	return nil
}

func (h *nativeHarness) outputDir(extID string) string {
	h.t.Helper()
	entries, _ := os.ReadDir(h.staging)
	suffix := "-" + extID[len(extID)-6:]
	for _, ent := range entries {
		if ent.IsDir() && strings.HasSuffix(ent.Name(), suffix) {
			return filepath.Join(h.staging, ent.Name())
		}
	}
	h.t.Fatalf("no Staging folder for %s", extID)
	return ""
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer fh.Close()
	hsh := sha256.New()
	if _, err := io.Copy(hsh, fh); err != nil {
		t.Fatalf("hash %s: %v", path, err)
	}
	return hex.EncodeToString(hsh.Sum(nil))
}

func sha256Fake(t *testing.T, f *nntptest.File) string {
	t.Helper()
	hsh := sha256.New()
	if _, err := f.WriteTo(hsh); err != nil {
		t.Fatalf("hash fake file %s: %v", f.Name, err)
	}
	return hex.EncodeToString(hsh.Sum(nil))
}

// assertFilesIdentical checks every fake file landed in dir byte-for-byte.
func assertFilesIdentical(t *testing.T, dir string, files []nntptest.File) {
	t.Helper()
	for i := range files {
		f := &files[i]
		p := filepath.Join(dir, f.Name)
		st, err := os.Stat(p)
		if err != nil {
			t.Fatalf("expected %s in Staging: %v", f.Name, err)
		}
		if st.Size() != f.Size {
			t.Fatalf("%s is %d bytes, want %d", f.Name, st.Size(), f.Size)
		}
		if got, want := sha256File(t, p), sha256Fake(t, f); got != want {
			t.Fatalf("%s content differs from what was posted (sha256 %s, want %s)", f.Name, got, want)
		}
	}
}

// mkvMagic is a minimal EBML header declaring the "matroska" document type.
var mkvMagic = []byte{
	0x1a, 0x45, 0xdf, 0xa3, 0xa3, 0x42, 0x86, 0x81, 0x01, 0x42, 0xf7, 0x81, 0x01, 0x42, 0xf2, 0x81,
	0x04, 0x42, 0xf3, 0x81, 0x08, 0x42, 0x82, 0x88, 'm', 'a', 't', 'r', 'o', 's', 'k', 'a',
	0x42, 0x87, 0x81, 0x04, 0x42, 0x85, 0x81, 0x02, 0x18, 0x53, 0x80, 0x67,
}
