package unpack

import (
	"path/filepath"
	"testing"
)

const fixturePassword = "fixture-pass"

func TestEncryptedArchives(t *testing.T) {
	archives := []string{
		"locked/data5.rar", "locked/headers5.rar", "locked/data4.rar", "locked/headers4.rar",
		"locked/vol5.part1.rar", "sevenzip/data.7z", "sevenzip/headers.7z",
	}
	for _, archive := range archives {
		path := filepath.Join("testdata", filepath.FromSlash(archive))
		t.Run(archive+"/no password", func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "out")
			_, err := extract(t, path, Options{Dest: dest})
			wantKind(t, err, KindPasswordRequired)
			wantUntouched(t, dest)
		})
		t.Run(archive+"/wrong password", func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "out")
			_, err := extract(t, path, Options{Dest: dest, Passwords: []string{"not-it", "nor-this"}})
			wantKind(t, err, KindWrongPassword)
			wantUntouched(t, dest)
		})
		t.Run(archive+"/right password", func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "out")
			if _, err := extract(t, path, Options{Dest: dest, Passwords: []string{fixturePassword}}); err != nil {
				t.Fatalf("extract: %v", err)
			}
			wantSources(t, dest, "payload.bin")
		})
		t.Run(archive+"/right password among several", func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "out")
			if _, err := extract(t, path, Options{Dest: dest, Passwords: []string{"not-it", fixturePassword}}); err != nil {
				t.Fatalf("extract: %v", err)
			}
			wantSources(t, dest, "payload.bin")
		})
	}
}

func TestPasswordIsNotNeededForPlainArchive(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out")
	if _, err := extract(t, filepath.Join("testdata", "single", "stored5.rar"), Options{Dest: dest, Passwords: []string{"unused"}}); err != nil {
		t.Fatalf("a supplied password must not break a plain archive: %v", err)
	}
	wantSources(t, dest, "payload.bin", "notes.txt")
}

func TestErrorMessagesArePlainSentences(t *testing.T) {
	cases := map[string]*Error{
		"movie.rar is password-protected and no password was supplied":                                 {Kind: KindPasswordRequired, Archive: "movie.rar"},
		"the password supplied for movie.rar is wrong":                                                 {Kind: KindWrongPassword, Archive: "movie.rar"},
		"movie.part01.rar cannot be unpacked because volume movie.part03.rar is missing":               {Kind: KindMissingVolume, Archive: "movie.part01.rar", Volume: "movie.part03.rar"},
		"movie.rar is damaged: \"a.mkv\" does not match its checksum":                                  {Kind: KindCorrupt, Archive: "movie.rar", Detail: `"a.mkv" does not match its checksum`},
		"out of disk space while unpacking movie.rar (it needs 5.0 GiB and only 1.0 GiB is available)": {Kind: KindDiskFull, Archive: "movie.rar", Detail: "it needs 5.0 GiB and only 1.0 GiB is available"},
		"unpacking movie.rar was cancelled":                                                            {Kind: KindCancelled, Archive: "movie.rar"},
	}
	for want, err := range cases {
		if got := err.Error(); got != want {
			t.Errorf("message mismatch:\n got: %s\nwant: %s", got, want)
		}
	}
}
