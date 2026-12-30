package indexers

import (
	"strings"
	"testing"
)

func TestUnmarshalFeedXMLCapsItemsAtMaxFeedItems(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel>`)
	for i := 0; i < maxFeedItems+250; i++ {
		b.WriteString(`<item><title>Release.Item</title><link>https://indexer.example/get/1</link></item>`)
	}
	b.WriteString(`</channel></rss>`)

	var feed rssFeed
	if err := unmarshalFeedXML([]byte(b.String()), &feed); err != nil {
		t.Fatalf("unmarshalFeedXML failed: %v", err)
	}
	if len(feed.Channel.Items) != maxFeedItems {
		t.Fatalf("decoded %d items, want capped at %d", len(feed.Channel.Items), maxFeedItems)
	}
}

func TestCheckDialAddressBlocksSixToFourMetadata(t *testing.T) {
	// 2002:a9fe:a9fe::1 embeds 169.254.169.254 (link-local cloud metadata).
	if err := CheckDialAddress("[2002:a9fe:a9fe::1]:80"); err == nil {
		t.Fatal("expected CheckDialAddress to block 6to4-encoded metadata IPv4 address")
	}
	// 2002:7f00:0001::1 embeds 127.0.0.1 (loopback remains allowed for local self-hosted indexers).
	if err := CheckDialAddress("127.0.0.1:9696"); err != nil {
		t.Fatalf("expected local loopback indexer to remain allowed, got %v", err)
	}
}
