package photos

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vibarr/vibarr/internal/library"
)

func makePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White}
	img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeFile(t *testing.T, path string, data []byte, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExtensionsAndContentTypes(t *testing.T) {
	allowed := map[string]string{
		".jpg":  "image/jpeg",
		".JPEG": "image/jpeg",
		".png":  "image/png",
		".gif":  "image/gif",
		".webp": "image/webp",
		".avif": "image/avif",
		".bmp":  "image/bmp",
		".heic": "image/heic",
	}
	for ext, want := range allowed {
		if !IsPhotoExt(ext) {
			t.Errorf("IsPhotoExt(%q) = false, want true", ext)
		}
		if got := PhotoContentType(ext); got != want {
			t.Errorf("PhotoContentType(%q) = %q, want %q", ext, got, want)
		}
	}
	for _, bad := range []string{".svg", ".SVG", ".html", ".js", ".mp4", ".mkv", ""} {
		if IsPhotoExt(bad) {
			t.Errorf("IsPhotoExt(%q) = true, want false", bad)
		}
		if got := PhotoContentType(bad); got != "" {
			t.Errorf("PhotoContentType(%q) = %q, want empty", bad, got)
		}
	}
	if !IsGIFExt(".gif") || !IsGIFExt(".GIF") || IsGIFExt(".jpg") {
		t.Error("unexpected IsGIFExt result")
	}
}

func TestSniffSafeImage(t *testing.T) {
	cases := []struct {
		name string
		ext  string
		hdr  []byte
		want bool
	}{
		{"valid jpeg", ".jpg", []byte{0xFF, 0xD8, 0xFF, 0xE0}, true},
		{"valid png", ".png", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0}, true},
		{"valid gif89a", ".gif", []byte("GIF89a\x01\x00"), true},
		{"valid gif87a", ".gif", []byte("GIF87a\x01\x00"), true},
		{"valid webp", ".webp", []byte("RIFF\x24\x00\x00\x00WEBPVP8 "), true},
		{"valid bmp", ".bmp", []byte("BM\x00\x00"), true},
		{"valid avif", ".avif", []byte{0, 0, 0, 0x1c, 'f', 't', 'y', 'p', 'a', 'v', 'i', 'f'}, true},
		{"valid heic", ".heic", []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'h', 'e', 'i', 'c'}, true},
		{"html disguised as jpg", ".jpg", []byte("<html><script>alert(1)</script></html>"), false},
		{"svg disguised as png", ".png", []byte("<svg onload=alert(1)></svg>"), false},
		{"svg ext always rejected", ".svg", []byte("<svg></svg>"), false},
		{"mismatched png as jpg", ".jpg", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, false},
		{"short riff", ".webp", []byte("RIFF\x00\x00\x00\x00WAVE"), false},
	}
	for _, tc := range cases {
		if got := SniffSafeImage(tc.hdr, tc.ext); got != tc.want {
			t.Errorf("%s: SniffSafeImage(%q) = %v, want %v", tc.name, tc.ext, got, tc.want)
		}
	}
}

func TestIsAllowedRelPathInRoot(t *testing.T) {
	cases := []struct {
		kind string
		rel  string
		want bool
	}{
		{library.KindPhotos, "beach.jpg", true},
		{library.KindPhotos, "Vacation/2026/sunset.png", true},
		{library.KindPhotos, ".hidden.jpg", false},
		{library.KindPhotos, ".vibarr-trash/a.jpg", false},
		{library.KindPhotos, "@eaDir/a.jpg", false},
		{library.KindPhotos, "../escape.jpg", false},
		{library.KindPhotos, "a/b.vibarr.tmp.jpg", false},
		{library.KindAny, "Photos/a.jpg", true},
		{library.KindAny, "pictures/sub/b.png", true},
		{library.KindAny, "GIFs/funny.gif", true},
		{library.KindAny, "Home Photos/family.jpg", true},
		{library.KindAny, "Movies/Inception/poster.jpg", false},
		{library.KindAny, "TV/Show/fanart.jpg", false},
		{library.KindAny, "poster.jpg", false},
		{library.KindMovie, "Photos/a.jpg", false},
		{library.KindTV, "Photos/a.jpg", false},
	}
	for _, tc := range cases {
		if got := IsAllowedRelPathInRoot(tc.kind, tc.rel); got != tc.want {
			t.Errorf("IsAllowedRelPathInRoot(%q, %q) = %v, want %v", tc.kind, tc.rel, got, tc.want)
		}
	}
}

func TestScanRootsAndAlbums(t *testing.T) {
	base := t.TempDir()
	anyDir := filepath.Join(base, "main")
	photosDir := filepath.Join(base, "photos")
	outsideDir := filepath.Join(base, "outside")

	now := time.Now().Truncate(time.Second)
	older := now.Add(-2 * time.Hour)

	// In "any" root: movie poster must NOT leak; Photos/ and GIFs/ MUST be scanned.
	writeFile(t, filepath.Join(anyDir, "Movies", "Film", "poster.jpg"), makeJPEG(t, 10, 10), now)
	writeFile(t, filepath.Join(anyDir, "Photos", "Trip", "a.jpg"), makeJPEG(t, 16, 12), older)
	writeFile(t, filepath.Join(anyDir, "Photos", "Trip", "b.png"), makePNG(t, 20, 10), now)
	writeFile(t, filepath.Join(anyDir, "GIFs", "cat.gif"), makeGIF(t, 8, 8), now)
	// Disguised HTML with .jpg extension must be skipped.
	writeFile(t, filepath.Join(anyDir, "Photos", "Trip", "evil.jpg"), []byte("<script>alert(1)</script>"), now)
	// SVG must be skipped.
	writeFile(t, filepath.Join(anyDir, "Photos", "Trip", "vec.svg"), []byte("<svg></svg>"), now)

	// In "photos" root: root-level and nested folders are scanned; hidden/NAS/trash/symlink escape skipped.
	writeFile(t, filepath.Join(photosDir, "top.png"), makePNG(t, 32, 24), now)
	writeFile(t, filepath.Join(photosDir, "@eaDir", "thumb.jpg"), makeJPEG(t, 4, 4), now)
	writeFile(t, filepath.Join(photosDir, "#recycle", "old.jpg"), makeJPEG(t, 4, 4), now)
	writeFile(t, filepath.Join(photosDir, ".vibarr-trash", "del.jpg"), makeJPEG(t, 4, 4), now)
	writeFile(t, filepath.Join(photosDir, ".hidden.jpg"), makeJPEG(t, 4, 4), now)

	// Symlink escaping root must be rejected.
	outsideFile := filepath.Join(outsideDir, "secret.png")
	writeFile(t, outsideFile, makePNG(t, 10, 10), now)
	if err := os.Symlink(outsideFile, filepath.Join(photosDir, "escape.png")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	roots := []RootSpec{
		{ID: "r-any", Label: "Main", Path: anyDir, MediaKind: library.KindAny},
		{ID: "r-photos", Label: "Family Photos", Path: photosDir, MediaKind: library.KindPhotos},
		{ID: "r-movie", Label: "Movies", Path: anyDir, MediaKind: library.KindMovie},
	}

	items, albums, truncated, err := ScanRoots(context.Background(), roots, 0)
	if err != nil {
		t.Fatalf("ScanRoots: %v", err)
	}
	if truncated {
		t.Fatalf("truncated = true, want false")
	}
	if len(items) != 4 {
		t.Fatalf("got %d items (%+v), want 4", len(items), items)
	}

	byRel := map[string]PhotoItem{}
	for _, it := range items {
		byRel[it.RootID+":"+it.RelPath] = it
	}
	if it, ok := byRel["r-any:Photos/Trip/b.png"]; !ok || it.Width != 20 || it.Height != 10 || it.Kind != "photo" {
		t.Fatalf("unexpected b.png item: %+v", it)
	}
	if it, ok := byRel["r-any:GIFs/cat.gif"]; !ok || it.Width != 8 || it.Height != 8 || it.Kind != "gif" {
		t.Fatalf("unexpected cat.gif item: %+v", it)
	}
	if it, ok := byRel["r-photos:top.png"]; !ok || it.Width != 32 || it.Height != 24 || it.Album != "" || it.AlbumName != "Family Photos" {
		t.Fatalf("unexpected top.png item: %+v", it)
	}

	if len(albums) != 3 {
		t.Fatalf("got %d albums (%+v), want 3", len(albums), albums)
	}
	for _, a := range albums {
		if a.RootID == "r-any" && a.Album == "Photos/Trip" {
			if a.Count != 2 || a.PhotoCount != 2 || a.GIFCount != 0 {
				t.Fatalf("unexpected Trip album counts: %+v", a)
			}
			if a.Cover == nil || a.Cover.Name != "b.png" {
				t.Fatalf("Trip cover = %+v, want newest b.png", a.Cover)
			}
		}
	}
}

func TestShuffleItemsDeterministicAndRandom(t *testing.T) {
	items := make([]PhotoItem, 20)
	for i := range items {
		items[i] = PhotoItem{ID: string(rune('a' + i)), RelPath: filepath.Join("Photos", string(rune('a'+i))+".jpg")}
	}
	a, seedA := ShuffleItems(items, 12345)
	b, seedB := ShuffleItems(items, 12345)
	if seedA != 12345 || seedB != 12345 {
		t.Fatalf("seeds = (%d, %d), want 12345", seedA, seedB)
	}
	for i := range a {
		if a[i].ID != b[i].ID {
			t.Fatalf("deterministic shuffle mismatch at %d", i)
		}
	}
	// Original slice must not be mutated.
	if items[0].ID != "a" || items[19].ID != string(rune('a'+19)) {
		t.Fatal("ShuffleItems mutated input slice")
	}

	_, genSeed := ShuffleItems(items, 0)
	if genSeed <= 0 {
		t.Fatalf("generated seed = %d, want > 0", genSeed)
	}
}

func TestScanRootsSymlinkRestrictionsAndSymlinkedPhotosDir(t *testing.T) {
	base := t.TempDir()
	anyDir := filepath.Join(base, "main")
	photosDir := filepath.Join(base, "photos")
	now := time.Now().Truncate(time.Second)

	// Any-root: movie poster, real Pictures dir, and symlinked Photos -> Pictures + GIFs -> Movies.
	poster := filepath.Join(anyDir, "Movies", "Film", "poster.jpg")
	writeFile(t, poster, makeJPEG(t, 12, 12), now)
	realPicDir := filepath.Join(anyDir, "Pictures")
	writeFile(t, filepath.Join(realPicDir, "Trip", "beach.png"), makePNG(t, 16, 16), now)
	if err := os.Symlink(realPicDir, filepath.Join(anyDir, "Photos")); err != nil {
		t.Fatalf("symlink Photos -> Pictures: %v", err)
	}
	if err := os.Symlink(filepath.Join(anyDir, "Movies"), filepath.Join(anyDir, "GIFs")); err != nil {
		t.Fatalf("symlink GIFs -> Movies: %v", err)
	}
	// Symlink inside Pictures pointing to a movie poster must be rejected after EvalSymlinks.
	if err := os.Symlink(poster, filepath.Join(realPicDir, "leak.jpg")); err != nil {
		t.Fatalf("symlink leak.jpg: %v", err)
	}

	// Photos-root: symlinks pointing to hidden or NAS metadata files must be rejected.
	hiddenFile := filepath.Join(photosDir, ".secret.png")
	nasFile := filepath.Join(photosDir, "@eaDir", "thumb.png")
	writeFile(t, hiddenFile, makePNG(t, 8, 8), now)
	writeFile(t, nasFile, makePNG(t, 8, 8), now)
	writeFile(t, filepath.Join(photosDir, "ok.png"), makePNG(t, 10, 10), now)
	if err := os.Symlink(hiddenFile, filepath.Join(photosDir, "link-hidden.png")); err != nil {
		t.Fatalf("symlink hidden: %v", err)
	}
	if err := os.Symlink(nasFile, filepath.Join(photosDir, "link-nas.png")); err != nil {
		t.Fatalf("symlink nas: %v", err)
	}

	items, _, truncated, err := ScanRoots(context.Background(), []RootSpec{
		{ID: "any", Label: "Main", Path: anyDir, MediaKind: library.KindAny},
		{ID: "ph", Label: "Photos", Path: photosDir, MediaKind: library.KindPhotos},
	}, 0)
	if err != nil {
		t.Fatalf("ScanRoots: %v", err)
	}
	if truncated {
		t.Fatal("truncated = true, want false")
	}

	got := map[string]bool{}
	for _, it := range items {
		got[it.RootID+":"+it.RelPath] = true
	}
	if !got["any:Photos/Trip/beach.png"] {
		t.Errorf("expected symlinked Photos/ directory to be walked; got %v", got)
	}
	if !got["any:Pictures/Trip/beach.png"] {
		t.Errorf("expected Pictures/Trip/beach.png; got %v", got)
	}
	if !got["ph:ok.png"] {
		t.Errorf("expected ph:ok.png; got %v", got)
	}
	for _, forbidden := range []string{
		"any:Pictures/leak.jpg",
		"any:Photos/leak.jpg",
		"any:GIFs/Film/poster.jpg",
		"ph:link-hidden.png",
		"ph:link-nas.png",
	} {
		if got[forbidden] {
			t.Errorf("forbidden symlink target leaked into scan: %s", forbidden)
		}
	}
}

func TestScanRootsTruncatedFlag(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Truncate(time.Second)
	for _, name := range []string{"a.png", "b.png", "c.png"} {
		writeFile(t, filepath.Join(dir, name), makePNG(t, 4, 4), now)
	}
	roots := []RootSpec{{ID: "ph", Label: "Photos", Path: dir, MediaKind: library.KindPhotos}}

	items, _, truncated, err := ScanRoots(context.Background(), roots, 3)
	if err != nil {
		t.Fatalf("ScanRoots(3): %v", err)
	}
	if len(items) != 3 || truncated {
		t.Fatalf("maxFiles=3: len=%d truncated=%v, want 3 false", len(items), truncated)
	}

	items, _, truncated, err = ScanRoots(context.Background(), roots, 2)
	if err != nil {
		t.Fatalf("ScanRoots(2): %v", err)
	}
	if len(items) != 2 || !truncated {
		t.Fatalf("maxFiles=2: len=%d truncated=%v, want 2 true", len(items), truncated)
	}
}
