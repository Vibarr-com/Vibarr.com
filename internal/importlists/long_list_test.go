package importlists

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestLongListWithoutTMDBIDsIsFullyImportedOverRepeatedSyncs(t *testing.T) {
	const total = 120
	resolver := &stubTMDBResolver{byIMDb: map[string]ResolvedMedia{}}
	var feed strings.Builder
	feed.WriteString(`<rss version="2.0"><channel>`)
	for i := 1; i <= total; i++ {
		imdb := fmt.Sprintf("tt%07d", i)
		resolver.byIMDb[imdb] = ResolvedMedia{TMDBID: int64(1000 + i), MediaType: "movie", Title: fmt.Sprintf("Film %d", i), Year: 2000}
		fmt.Fprintf(&feed, "<item><title>Film %d (2000)</title><link>https://www.imdb.com/title/%s/</link></item>", i, imdb)
	}
	feed.WriteString(`</channel></rss>`)

	svc, _, dbm := openTestImportListsEnv(t, resolver)
	list := newFeedList(t, svc, feed.String())
	perSync := MaxMaxPerSync
	if _, err := svc.Update(context.Background(), list.ID, UpdateInput{MaxPerSync: &perSync}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	for i := 0; i < 6; i++ {
		if _, err := svc.SyncList(context.Background(), list.ID); err != nil {
			t.Fatalf("sync %d: %v", i+1, err)
		}
	}
	var got int
	if err := dbm.ReadMain().QueryRow("SELECT COUNT(*) FROM requests").Scan(&got); err != nil {
		t.Fatalf("count requests: %v", err)
	}
	if got != total {
		t.Fatalf("after 6 syncs %d of %d titles were requested", got, total)
	}
}
