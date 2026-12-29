package netguard

import "testing"

func TestUnicodeLookalikeHostsAreFolded(t *testing.T) {
	bad := []string{
		"https://１２７.０.０.１/poster.jpg",
		"https://127。0。0。1/poster.jpg",
		"https://127．0．0．1/poster.jpg",
		"https://192｡168｡1｡1/poster.jpg",
		"https://%EF%BC%91%EF%BC%92%EF%BC%97.0.0.1/poster.jpg",
		"https://①⑥⑨.②⑤④.①⑥⑨.②⑤④/latest/meta-data/",
		"https://ⓝⓐⓢ.ⓛⓞⓒⓐⓛ/poster.jpg",
		"https://nas。local/poster.jpg",
		"https://ｌｏｃａｌｈｏｓｔ/poster.jpg",
		"https://app.ⓛⓞⓒⓐⓛⓗⓞⓢⓣ/poster.jpg",
		"https://ｍｅｔａｄａｔａ.google.internal/computeMetadata/v1/",
		"https://０ｘ７ｆ.1/poster.jpg",
	}
	for _, raw := range bad {
		if _, err := ValidatePublicHTTPSURL(raw, 1024); err == nil {
			t.Errorf("ValidatePublicHTTPSURL(%q) succeeded, want error", raw)
		}
	}
	for _, host := range []string{"ｌｏｃａｌｈｏｓｔ", "app.ⓛⓞⓒⓐⓛⓗⓞⓢⓣ", "ｍｅｔａｄａｔａ.google.internal", "１２７.１", "metadata。google。internal"} {
		if !IsBlockedHostname(host, true, false) {
			t.Errorf("IsBlockedHostname(%q) = false, want blocked", host)
		}
	}
	for _, raw := range []string{"https://bücher.example/feed.xml", "https://例え.jp/feed.xml"} {
		if _, err := ValidatePublicHTTPSURL(raw, 1024); err != nil {
			t.Errorf("ValidatePublicHTTPSURL(%q) failed: %v", raw, err)
		}
	}
}

func TestInvisibleCharactersInHostsAreIgnored(t *testing.T) {
	bad := []string{
		"https://nas.loc\u00adal/poster.jpg",
		"https://app.local\u200bhost/poster.jpg",
		"https://app.lo\u200dcal\u2060host/poster.jpg",
		"https://127.0.0.\u00ad1/poster.jpg",
		"https://meta\ufeffdata.google.internal/computeMetadata/v1/",
		"https://router.la\ufe0fn/poster.jpg",
		"https://nas.loc\U000e0101al/poster.jpg",
		"https://nas.lo\u2064cal/poster.jpg",
		"https://router.l\u180fan/poster.jpg",
	}
	for _, raw := range bad {
		if _, err := ValidatePublicHTTPSURL(raw, 1024); err == nil {
			t.Errorf("ValidatePublicHTTPSURL(%q) succeeded, want error", raw)
		}
	}
	if !IsBlockedHostname("local\u00adhost", true, false) {
		t.Error("localhost with a soft hyphen was not blocked")
	}
}
