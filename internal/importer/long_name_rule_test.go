package importer

import (
	"path"
	"strings"
	"testing"
	"unicode/utf8"
)

// longestNameTail is what can follow a file's stem on disk: extension, subtitle tag and temporary suffix.
const longestNameTail = len(".pt-BR.forced.sdh.srt") + len(upgradeTmpSuffix)

func checkLongTarget(t *testing.T, rel string) (folder, stem string) {
	t.Helper()
	if !utf8.ValidString(rel) {
		t.Fatalf("target is not valid UTF-8: %q", rel)
	}
	for _, seg := range strings.Split(rel, "/") {
		if len(seg)+longestNameTail > 255 {
			t.Fatalf("name is %d bytes, too long for a 255-byte file-name limit with its temporary and subtitle names: %q", len(seg), seg)
		}
	}
	parts := strings.Split(rel, "/")
	base := parts[len(parts)-1]
	stem = strings.TrimSuffix(base, path.Ext(base))
	if len(parts[1]) > safeNameBytes || len(stem) > safeNameBytes {
		t.Fatalf("folder (%d bytes) or file name (%d bytes) passes the %d-byte rule: %q", len(parts[1]), len(stem), safeNameBytes, rel)
	}
	return parts[1], stem
}

func TestLongTitleIsCutTheSameInFolderAndFileName(t *testing.T) {
	for name, title := range map[string]string{
		"ascii":    strings.Repeat("A Very Long Movie Title ", 12),
		"japanese": strings.Repeat("転生したら最強の剣だった件について", 6),
		"accents":  strings.Repeat("Élève à l'école où ça brûle ", 9),
	} {
		t.Run(name, func(t *testing.T) {
			rel, err := BuildTarget(Target{Kind: "movie", Title: title, Year: 2020, Ext: ".mkv"})
			if err != nil {
				t.Fatal(err)
			}
			folder, stem := checkLongTarget(t, rel)
			if stem != folder {
				t.Errorf("movie file name should match its folder name\nfolder %q\nfile   %q", folder, stem)
			}

			rel, err = BuildTarget(Target{Kind: "movie", Title: title, Year: 2020, Ext: ".mkv", SlotLabel: "4K"})
			if err != nil {
				t.Fatal(err)
			}
			labelFolder, stem := checkLongTarget(t, rel)
			if labelFolder != folder {
				t.Errorf("a version label must not change the title folder: %q vs %q", labelFolder, folder)
			}
			if stem != folder+" - [4K]" {
				t.Errorf("labelled file should be the folder name plus the label\nfolder %q\nfile   %q", folder, stem)
			}

			rel, err = BuildTarget(Target{Kind: "episode", Title: title, Season: 1, Episode: 2, Ext: ".mkv"})
			if err != nil {
				t.Fatal(err)
			}
			show, stem := checkLongTarget(t, rel)
			if stem != show+" - S01E02" {
				t.Errorf("episode file should be the show folder name plus the episode number\nfolder %q\nfile   %q", show, stem)
			}
			if !strings.HasPrefix(SafeName(title), show) || len(show) < titlePartBytes-4 {
				t.Errorf("show folder should be the title cut at about %d bytes, got %d: %q", titlePartBytes, len(show), show)
			}
		})
	}
}

func TestLongVersionLabelsStayApartAndFit(t *testing.T) {
	title := strings.Repeat("転生したら最強の剣だった件について", 6)
	common := strings.Repeat("ディレクターズカット版", 10)
	a, err := BuildTarget(Target{Kind: "movie", Title: title, Year: 2020, Ext: ".webm", SlotLabel: common + " A"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildTarget(Target{Kind: "movie", Title: title, Year: 2020, Ext: ".webm", SlotLabel: common + " B"})
	if err != nil {
		t.Fatal(err)
	}
	fa, sa := checkLongTarget(t, a)
	fb, sb := checkLongTarget(t, b)
	if fa != fb {
		t.Errorf("two versions of one movie must share a folder: %q vs %q", fa, fb)
	}
	if sa == sb {
		t.Errorf("two versions with long labels got one file name: %q", sa)
	}
	if !strings.HasPrefix(sa, fa+" - [") || !strings.HasSuffix(sa, "]") {
		t.Errorf("labelled file should be the folder name plus the label, got %q", sa)
	}
}
