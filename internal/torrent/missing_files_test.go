package torrent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Starting while the save drive is away must keep the saved progress, say what is wrong, and
// leave the bare path alone. Once the drive is back the torrent is complete again.
func TestTorrentKeepsProgressWhenSaveFolderIsAway(t *testing.T) {
	for _, emptyMount := range []bool{false, true} {
		dir := t.TempDir()
		mount := filepath.Join(dir, "mnt")
		save := filepath.Join(mount, "save")
		opts := Options{
			ConfigDir: filepath.Join(dir, "config"), DefaultSaveDir: func() string { return save },
			AllowLocal: true, ListenHost: "127.0.0.1", TickInterval: 50 * time.Millisecond,
			VPNCheck: func(context.Context) (bool, string) { return true, "" },
		}
		cfg := DefaultConfig()
		cfg.Enabled, cfg.ListenPort = true, 0
		files := testFiles()
		data, _ := buildTorrent(t, "Saved.Show", files, 32<<10, nil, false)
		mi, err := ParseMetaInfo(data)
		if err != nil {
			t.Fatal(err)
		}
		hash := mi.InfoHash.Hex()
		placeSeedFiles(t, save, hash, "Saved.Show", files)

		run := func(add bool, settled func(TorrentStatus) bool) TorrentStatus {
			t.Helper()
			e := New(opts)
			defer e.Shutdown(context.Background())
			if err := e.ApplyConfig(cfg); err != nil {
				t.Fatal(err)
			}
			if add {
				if _, err := e.AddTorrentBytes(data, AddOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			var s TorrentStatus
			for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				if s, err = e.Get(hash); err != nil {
					t.Fatal(err)
				}
				if settled(s) {
					break
				}
			}
			return s
		}
		complete := func(s TorrentStatus) bool { return s.Complete && s.State == "seeding" }
		if s := run(true, complete); !complete(s) {
			t.Fatalf("setup: the torrent should be seeding, got %+v", s)
		}

		away := filepath.Join(dir, "away")
		if err := os.Rename(mount, away); err != nil {
			t.Fatal(err)
		}
		if emptyMount {
			if err := os.MkdirAll(save, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		s := run(false, func(s TorrentStatus) bool { return s.Error != "" })
		if s.State != "error" || s.Error != filesMissingMsg {
			t.Fatalf("empty mount %v: state %q, error %q, progress %v while the drive is away", emptyMount, s.State, s.Error, s.Progress)
		}
		if _, err := os.Stat(mount); err == nil && !emptyMount {
			t.Fatal("the save folder was created on the bare path")
		}

		if err := os.RemoveAll(mount); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(away, mount); err != nil {
			t.Fatal(err)
		}
		if s := run(false, complete); !complete(s) {
			t.Fatalf("empty mount %v: state %q, error %q, progress %v after the drive came back", emptyMount, s.State, s.Error, s.Progress)
		}
		checkFilesMatch(t, save, hash, "Saved.Show", files)
	}
}

// Rechecking a torrent whose files could not be found picks it up again once they are there.
func TestTorrentRecheckClearsMissingFilesError(t *testing.T) {
	files := testFiles()
	data, _ := buildTorrent(t, "Back.Again", files, 32<<10, nil, false)
	mi, err := ParseMetaInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.InfoHash.Hex()
	e := newTestEngine(t, nil)
	placeSeedFiles(t, e.save, hash, "Back.Again", files)
	if _, err := e.AddTorrentBytes(data, AddOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the first check", func() bool { return mustStatus(t, e, hash).Complete })
	content := filepath.Join(e.save, "torrents", hash, "Back.Again")
	if err := os.Rename(content, content+".away"); err != nil {
		t.Fatal(err)
	}
	if err := e.Recheck(hash); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the missing files error", func() bool { return mustStatus(t, e, hash).Error == filesMissingMsg })
	if err := os.Rename(content+".away", content); err != nil {
		t.Fatal(err)
	}
	if err := e.Recheck(hash); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "seeding again", func() bool { return mustStatus(t, e, hash).State == "seeding" })
}

// Messages that start with "could not" are treated as a problem on this server, so the release is
// not blocked and replaced while a drive is away.
func TestTorrentMissingFilesIsNotTheReleasesFault(t *testing.T) {
	for _, msg := range []string{filesMissingMsg, filesUnreadableMsg} {
		if !strings.HasPrefix(msg, "could not") {
			t.Errorf("%q would count as a bad release", msg)
		}
	}
}
