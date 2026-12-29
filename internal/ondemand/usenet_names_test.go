package ondemand

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"testing"
)

type namedPost struct {
	subject string
	article string
	data    []byte
}

// buildNamedNZB posts files whose subject and yEnc header carry different names.
func buildNamedNZB(files []namedPost, segSize int, articles map[string][]byte) []byte {
	var xml bytes.Buffer
	xml.WriteString(`<?xml version="1.0" encoding="UTF-8"?><nzb>`)
	for fi, f := range files {
		fmt.Fprintf(&xml, `<file subject="%s"><groups><group>alt.binaries.test</group></groups><segments>`, f.subject)
		total := (len(f.data) + segSize - 1) / segSize
		for pi := 0; pi < total; pi++ {
			lo := pi * segSize
			hi := min(lo+segSize, len(f.data))
			mid := fmt.Sprintf("n%d-p%d@test.local", fi, pi+1)
			enc := encodeYEncPart(f.article, int64(len(f.data)), pi+1, total, int64(lo+1), int64(hi), f.data[lo:hi])
			articles[mid] = enc
			fmt.Fprintf(&xml, `<segment bytes="%d" number="%d">%s</segment>`, len(enc), pi+1, mid)
		}
		xml.WriteString(`</segments></file>`)
	}
	xml.WriteString(`</nzb>`)
	return xml.Bytes()
}

func testVideo(size int) []byte {
	video := make([]byte, size)
	copy(video, []byte{0x1a, 0x45, 0xdf, 0xa3})
	for i := 4; i < len(video); i++ {
		video[i] = byte((i*31 + i/251) & 0xff)
	}
	return video
}

func streamAll(t *testing.T, nzb []byte, articles map[string][]byte) (string, []byte) {
	t.Helper()
	cache, err := NewChunkCache(ChunkCacheOptions{Dir: filepath.Join(t.TempDir(), "c")})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := OpenUsenetSession(context.Background(), nzb, &mockNNTPFetcher{articles: articles}, cache)
	if err != nil {
		_ = cache.Close()
		t.Fatalf("OpenUsenetSession: %v", err)
	}
	defer func() { _ = sess.Close() }()
	r, err := sess.OpenReader(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return sess.FileName(), got
}

func TestUsenetStreamsPostsWhoseSubjectDiffersFromTheArticleName(t *testing.T) {
	video := testVideo(80 << 10)
	for _, tc := range []struct{ subject, article, want string }{
		{"5f1c2d", "movie.mkv", "movie.mkv"},
		{"movie.mkv", "5f1c2d", "movie.mkv"},
		{"5f1c2d", "a9e07b", "stream.mkv"},
	} {
		articles := map[string][]byte{}
		nzb := buildNamedNZB([]namedPost{{tc.subject, tc.article, video}}, 16<<10, articles)
		name, got := streamAll(t, nzb, articles)
		if name != tc.want || !bytes.Equal(got, video) {
			t.Errorf("subject %q article %q: name %q (want %q), bytes equal: %v", tc.subject, tc.article, name, tc.want, bytes.Equal(got, video))
		}
	}
}

func TestUsenetOrdersVolumesByArticleNameWhenSubjectsAreScrambled(t *testing.T) {
	video := testVideo(90 << 10)
	cut1, cut2 := 30<<10, 60<<10
	total := int64(len(video))
	articles := map[string][]byte{}
	nzb := buildNamedNZB([]namedPost{
		{"c3", "movie.part01.rar", buildRAR4Volume("movie.mkv", video[:cut1], total, 0x30, false, true)},
		{"a1", "movie.part02.rar", buildRAR4Volume("movie.mkv", video[cut1:cut2], total, 0x30, true, true)},
		{"b2", "movie.part03.rar", buildRAR4Volume("movie.mkv", video[cut2:], total, 0x30, true, false)},
	}, 16<<10, articles)
	name, got := streamAll(t, nzb, articles)
	if name != "movie.mkv" || !bytes.Equal(got, video) {
		t.Fatalf("name %q, bytes equal: %v", name, bytes.Equal(got, video))
	}
}
