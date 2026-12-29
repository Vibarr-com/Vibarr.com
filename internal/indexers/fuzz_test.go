package indexers

import (
	"net/url"
	"testing"
)

func FuzzFeedXML(f *testing.F) {
	f.Add([]byte(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0" xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/"><channel><item><title>Show.S01E01.1080p&nbsp;&mdash;</title><link>/getnzb/1</link><enclosure url="http://idx.local/getnzb/1" length="1234" type="application/x-nzb"/><newznab:attr name="size" value="1234"/><newznab:attr name="password" value="0"/></item></channel></rss>`))
	f.Add([]byte(`<?xml version="1.0" encoding="windows-1252"?><rss><channel><item><title>caf` + "\xe9\x01\x02" + `</title><torznab:attr name="magneturl" value="magnet:?xt=urn:btih:abc"/><torznab:attr name="infohash" value="0123456789abcdef0123456789abcdef01234567"/></item></channel></rss>`))
	f.Add([]byte(`<error code="429" description="slow down"/>`))
	f.Add([]byte(`<caps><server title="x"/><categories><category id="2000" name="Movies"><subcat id="2040" name="HD"/></category></categories><searching><search available="yes" supportedParams="q,imdbid"/></searching></caps>`))
	f.Add([]byte(`<html><body>login</body></html>`))
	f.Add([]byte(`<rss><channel><item>`))
	base, _ := url.Parse("http://idx.local/api")
	f.Fuzz(func(t *testing.T, raw []byte) {
		var feed rssFeed
		if unmarshalFeedXML(raw, &feed) == nil {
			for _, it := range feed.Channel.Items {
				_ = resolveFeedLink(base, it.Link)
				_ = resolveFeedLink(base, it.Enclosure.URL)
			}
		}
	})
}
