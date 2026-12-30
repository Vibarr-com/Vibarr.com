package ondemand

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// crowdedVolume is a stored video followed by extra tiny files.
func crowdedVolume(vol, extra int) []byte {
	video := testVideo(4 << 10)
	entries := []rar4TestEntry{{name: "movie.mkv", payload: video, unpackedTotal: int64(len(video)), method: 0x30}}
	for i := 0; i < extra; i++ {
		entries = append(entries, rar4TestEntry{name: fmt.Sprintf("v%d-%d", vol, i), payload: []byte{1}, unpackedTotal: 1, method: 0x30})
	}
	return buildRAR4MultiEntryVolume(entries)
}

func TestUsenetRefusesArchivesListingTooManyFiles(t *testing.T) {
	for _, tc := range []struct {
		name           string
		volumes, extra int
		refused        bool
	}{
		{"a few files", 2, 20, false},
		{"one crowded volume", 1, 2000, true},
		{"crowded second volume", 2, 2000, true},
		{"too many across volumes", 10000/1500 + 1, 1500, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts []namedPost
			for v := 0; v < tc.volumes; v++ {
				name := fmt.Sprintf("movie.part%02d.rar", v+1)
				posts = append(posts, namedPost{name, name, crowdedVolume(v, tc.extra)})
			}
			articles := map[string][]byte{}
			nzb := buildNamedNZB(posts, 8<<10, articles)
			cache, err := NewChunkCache(ChunkCacheOptions{Dir: filepath.Join(t.TempDir(), "c")})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cache.Close() }()
			sess, err := OpenUsenetSession(context.Background(), nzb, &mockNNTPFetcher{articles: articles}, cache)
			if sess != nil {
				defer func() { _ = sess.Close() }()
			}
			if tc.refused != errors.Is(err, ErrNoStreamableVideo) || (!tc.refused && err != nil) {
				t.Fatalf("refused = %v, want %v (err %v)", err != nil, tc.refused, err)
			}
		})
	}
}
