package indexers

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	indexerSecretParamRe        = regexp.MustCompile(`(?i)((?:\\u0026|[^a-z0-9_]|^)(?:apikey|api_key|passkey|token|password|pass|pwd|auth|secret|rsskey))=([^&\s"'\\]+)`)
	indexerEncodedSecretParamRe = regexp.MustCompile(`(?i)((?:%26|%3f|[^a-z0-9_]|^)(?:apikey|api_key|passkey|token|password|pass|pwd|auth|secret|rsskey))(%3d)([^%&\s"'\\]+)`)
)

const maxCapsBodyBytes = 2 << 20 // 2 MiB — accommodates large Prowlarr/Jackett /all <caps> feeds

type IndexerPreset struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Group    string `json:"group"`    // usenet | proxy | custom
	Protocol string `json:"protocol"` // newznab | torznab
	BaseURL  string `json:"base_url"`
	Note     string `json:"note"`
}

type TestFeedResult struct {
	OK          bool   `json:"ok"`
	Protocol    string `json:"protocol"`
	BaseURL     string `json:"base_url"`
	ServerTitle string `json:"server_title,omitempty"`
	Categories  int    `json:"categories,omitempty"`
	Detail      string `json:"detail"`
	// Prowlarr is set when the address is Prowlarr itself, so the form can offer to import its indexers.
	Prowlarr   bool          `json:"prowlarr,omitempty"`
	RetryAfter time.Duration `json:"-"`
}

// BuiltinPresets returns prefilled Newznab Usenet providers, Prowlarr/Jackett proxies, and custom entries.
func BuiltinPresets() []IndexerPreset {
	return []IndexerPreset{
		{ID: "nzbgeek", Name: "NZBgeek", Group: "usenet", Protocol: "newznab", BaseURL: "https://api.nzbgeek.info", Note: "Popular Usenet Newznab indexer"},
		{ID: "drunkenslug", Name: "DrunkenSlug", Group: "usenet", Protocol: "newznab", BaseURL: "https://drunkenslug.com", Note: "Curated Usenet Newznab indexer"},
		{ID: "dognzb", Name: "DOGnzb", Group: "usenet", Protocol: "newznab", BaseURL: "https://api.dognzb.cr", Note: "Usenet Newznab indexer"},
		{ID: "nzbfinder", Name: "NZBFinder.ws", Group: "usenet", Protocol: "newznab", BaseURL: "https://nzbfinder.ws", Note: "Usenet Newznab indexer"},
		{ID: "nzbplanet", Name: "nzbplanet.net", Group: "usenet", Protocol: "newznab", BaseURL: "https://api.nzbplanet.net", Note: "Usenet Newznab indexer"},
		{ID: "nzbsu", Name: "Nzb.su", Group: "usenet", Protocol: "newznab", BaseURL: "https://api.nzb.su", Note: "Usenet Newznab indexer"},
		{ID: "nzblife", Name: "Nzb.life", Group: "usenet", Protocol: "newznab", BaseURL: "https://api.nzb.life", Note: "Usenet Newznab indexer"},
		{ID: "nzbcat", Name: "NZBCat", Group: "usenet", Protocol: "newznab", BaseURL: "https://nzb.cat", Note: "Usenet Newznab indexer"},
		{ID: "simplynzbs", Name: "SimplyNZBs", Group: "usenet", Protocol: "newznab", BaseURL: "https://simplynzbs.com", Note: "Usenet Newznab indexer"},
		{ID: "tabularasa", Name: "Tabula Rasa", Group: "usenet", Protocol: "newznab", BaseURL: "https://www.tabula-rasa.pw/api/v1", Note: "Usenet Newznab indexer"},
		{ID: "althub", Name: "altHUB", Group: "usenet", Protocol: "newznab", BaseURL: "https://api.althub.co.za", Note: "Usenet Newznab indexer"},
		{ID: "ninjacentral", Name: "NinjaCentral", Group: "usenet", Protocol: "newznab", BaseURL: "https://ninjacentral.co.za", Note: "Usenet Newznab indexer"},
		{ID: "abnzb", Name: "abNZB", Group: "usenet", Protocol: "newznab", BaseURL: "https://abnzb.com", Note: "Usenet Newznab indexer"},
		{ID: "miatrix", Name: "Miatrix", Group: "usenet", Protocol: "newznab", BaseURL: "https://www.miatrix.com", Note: "Usenet Newznab indexer"},
		{ID: "usenetcrawler", Name: "Usenet Crawler", Group: "usenet", Protocol: "newznab", BaseURL: "https://www.usenet-crawler.com", Note: "Usenet Newznab indexer"},
		{ID: "prowlarr", Name: "Prowlarr Proxy", Group: "proxy", Protocol: "torznab", BaseURL: "http://127.0.0.1:9696/1", Note: "Enter Prowlarr's address and its API key, then press Import from Prowlarr to add all its indexers. To add just one, put its number after the address (/1)."},
		{ID: "jackett", Name: "Jackett Proxy", Group: "proxy", Protocol: "torznab", BaseURL: "http://127.0.0.1:9117/api/v2.0/indexers/all/results/torznab", Note: "Use Jackett's API key from the top right of Jackett"},
		{ID: "custom_newznab", Name: "Custom Newznab (Usenet)", Group: "custom", Protocol: "newznab", BaseURL: "", Note: "Enter any custom Newznab API URL"},
		{ID: "custom_torznab", Name: "Custom Torznab (Torrent)", Group: "custom", Protocol: "torznab", BaseURL: "", Note: "Enter any custom Torznab API URL"},
	}
}

func redactSecret(msg, secret string) string {
	out := msg
	if secret != "" {
		out = strings.ReplaceAll(out, secret, "[redacted]")
		if enc := url.QueryEscape(secret); enc != "" && enc != secret {
			out = strings.ReplaceAll(out, enc, "[redacted]")
		}
		if jb, err := json.Marshal(secret); err == nil && len(jb) >= 2 {
			jEsc := string(jb[1 : len(jb)-1])
			if jEsc != "" && jEsc != secret {
				out = strings.ReplaceAll(out, jEsc, "[redacted]")
			}
		}
	}
	// Scrub query-string credentials even when JSON-escaped with \u0026 or URL-encoded %3D.
	out = indexerSecretParamRe.ReplaceAllString(out, "$1=[redacted]")
	out = indexerEncodedSecretParamRe.ReplaceAllString(out, "$1$2[redacted]")
	return out
}

// TestFeed probes a Newznab/Torznab feed URL with t=caps before saving it to the database.
func (s *Service) TestFeed(ctx context.Context, protocol, rawBaseURL, apiKey string) (TestFeedResult, error) {
	proto := strings.ToLower(strings.TrimSpace(protocol))
	if proto != "newznab" && proto != "torznab" {
		proto = "newznab"
	}
	baseURL, key, err := normalizeIndexerURL(rawBaseURL, apiKey)
	if err != nil {
		return TestFeedResult{}, err
	}
	u, _ := url.Parse(baseURL)
	if u != nil && u.Port() == "9696" && (u.Path == "" || u.Path == "/") {
		return TestFeedResult{
			OK:       false,
			Protocol: proto,
			BaseURL:  baseURL,
			Prowlarr: true,
			Detail:   "This is Prowlarr's own address, not one of its indexers. Use \"Import from Prowlarr\" to add all its indexers at once, or add one indexer with its number after the address (for example " + baseURL + "/1).",
		}, nil
	}

	if s.ledger != nil && u != nil {
		_ = s.ledger.RecordOutboundHost(ctx, u.Host, "Indexer pre-save caps test")
	}

	endpoint := buildCapsURL(baseURL, key)
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	resp, err := s.doGetWithResetRetry(pctx, endpoint)
	if err != nil {
		return TestFeedResult{
			OK:       false,
			Protocol: proto,
			BaseURL:  baseURL,
			Detail:   indexerConnErrDetail(err, key),
		}, nil
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxCapsBodyBytes))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		if resp.StatusCode == http.StatusForbidden && isCloudflareChallenge(resp, raw) {
			return TestFeedResult{
				OK:         false,
				Protocol:   proto,
				BaseURL:    baseURL,
				Detail:     "Cloudflare / anti-bot challenge blocked this indexer (HTTP 403) — configure FlareSolverr in Prowlarr or use an API-key feed",
				RetryAfter: 10 * time.Minute,
			}, nil
		}
		return TestFeedResult{
			OK:       false,
			Protocol: proto,
			BaseURL:  baseURL,
			Detail:   fmt.Sprintf("HTTP %d — check your indexer API key", resp.StatusCode),
		}, nil
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		ra := strings.TrimSpace(resp.Header.Get("Retry-After"))
		wait, desc := rateLimitWait(ra, raw)
		detail := "HTTP 429 — indexer rate limited this test request"
		if desc != "" {
			detail += ": " + redactSecret(desc, key)
		}
		if ra != "" {
			detail += " (Retry-After: " + ra + ")"
		}
		return TestFeedResult{
			OK:         false,
			Protocol:   proto,
			BaseURL:    baseURL,
			Detail:     detail,
			RetryAfter: wait,
		}, nil
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		if isCloudflareChallenge(resp, raw) {
			return TestFeedResult{
				OK:         false,
				Protocol:   proto,
				BaseURL:    baseURL,
				Detail:     "Cloudflare / anti-bot challenge blocked this indexer (HTTP 503) — configure FlareSolverr in Prowlarr or use an API-key feed",
				RetryAfter: 10 * time.Minute,
			}, nil
		}
		ra := strings.TrimSpace(resp.Header.Get("Retry-After"))
		if ra != "" {
			return TestFeedResult{
				OK:         false,
				Protocol:   proto,
				BaseURL:    baseURL,
				Detail:     fmt.Sprintf("Indexer temporarily unavailable (HTTP 503, Retry-After: %s)", ra),
				RetryAfter: parseRetryAfter(ra),
			}, nil
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := fmt.Sprintf("Indexer returned HTTP %d", resp.StatusCode)
		if resp.StatusCode == http.StatusNotFound {
			detail = "Indexer returned HTTP 404 — check the API URL path (for example /api)"
		} else if resp.StatusCode >= 500 {
			detail = fmt.Sprintf("Indexer returned HTTP %d — the indexer server is having trouble; try again later", resp.StatusCode)
		}
		return TestFeedResult{
			OK:       false,
			Protocol: proto,
			BaseURL:  baseURL,
			Detail:   detail,
		}, nil
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return TestFeedResult{
			OK:       false,
			Protocol: proto,
			BaseURL:  baseURL,
			Detail:   "Indexer returned an empty response body",
		}, nil
	}

	// Check for Newznab/Torznab XML <error code="100" description="Incorrect user credentials"/>
	var errXML struct {
		XMLName     xml.Name `xml:"error"`
		Code        string   `xml:"code,attr"`
		Description string   `xml:"description,attr"`
	}
	if unmarshalFeedXML(raw, &errXML) == nil && errXML.XMLName.Local == "error" {
		code := strings.TrimSpace(errXML.Code)
		desc := strings.TrimSpace(errXML.Description)
		if desc == "" {
			desc = "API error " + code
		}
		res := TestFeedResult{
			OK:       false,
			Protocol: proto,
			BaseURL:  baseURL,
			Detail:   fmt.Sprintf("Indexer rejected credentials/request (%s: %s)", code, desc),
		}
		applyKeyOrLimitAnswer(&res, code, desc, key, resp.Header.Get("Retry-After"))
		return res, nil
	}

	var capsXML struct {
		XMLName xml.Name `xml:"caps"`
		Server  struct {
			Title string `xml:"title,attr"`
		} `xml:"server"`
		Categories struct {
			List []struct {
				ID string `xml:"id,attr"`
			} `xml:"category"`
		} `xml:"categories"`
	}
	if err := unmarshalFeedXML(raw, &capsXML); err != nil || capsXML.XMLName.Local != "caps" {
		if looksLikeProwlarrRoot(resp, raw) {
			return TestFeedResult{
				OK:       false,
				Protocol: proto,
				BaseURL:  baseURL,
				Prowlarr: true,
				Detail:   "This is Prowlarr's own address, not one of its indexers. Use \"Import from Prowlarr\" to add all its indexers at once, or add one indexer with its number after the address (for example " + baseURL + "/1).",
			}, nil
		}
		var root struct{ XMLName xml.Name }
		_ = unmarshalFeedXML(raw, &root)
		if looksLikeHTML(resp.Header.Get("Content-Type"), raw) || strings.EqualFold(root.XMLName.Local, "html") {
			return TestFeedResult{
				OK:       false,
				Protocol: proto,
				BaseURL:  baseURL,
				Detail:   "Received an HTML page instead of Newznab/Torznab XML — check the API base URL",
			}, nil
		}
		return TestFeedResult{
			OK:       false,
			Protocol: proto,
			BaseURL:  baseURL,
			Detail:   "Response was not valid Newznab/Torznab <caps> XML",
		}, nil
	}

	title := strings.TrimSpace(capsXML.Server.Title)
	catCount := len(capsXML.Categories.List)
	detail := "Connected cleanly"
	if title != "" && catCount > 0 {
		detail = fmt.Sprintf("Connected to %s (%d categories)", title, catCount)
	} else if title != "" {
		detail = fmt.Sprintf("Connected to %s", title)
	} else if catCount > 0 {
		detail = fmt.Sprintf("Connected (%d categories)", catCount)
	}
	if refused, ok := s.checkIndexerKey(ctx, proto, baseURL, key); ok {
		return refused, nil
	}
	return TestFeedResult{
		OK:          true,
		Protocol:    proto,
		BaseURL:     baseURL,
		ServerTitle: title,
		Categories:  catCount,
		Detail:      detail,
	}, nil
}

// applyKeyOrLimitAnswer fills in the plain answer for an indexer error that means "wrong key" or
// "limit reached" and reports whether the code was one of those.
func applyKeyOrLimitAnswer(res *TestFeedResult, code, desc, key, retryAfter string) bool {
	switch code {
	case "100", "101", "102", "910":
		if strings.TrimSpace(key) == "" {
			res.Detail = fmt.Sprintf("This indexer needs an API key. Copy it from your account page on the indexer's website. (The indexer said: %s)", desc)
		} else {
			res.Detail = fmt.Sprintf("The indexer did not accept this API key. Copy it again from your account page on the indexer's website. (The indexer said: %s)", desc)
		}
		return true
	case "429", "500", "501":
		res.Detail = fmt.Sprintf("The indexer says your request limit is reached (%s). This is not a setup mistake: it resets by itself, usually within a day. You can save the indexer now; Vibarr waits until it answers again.", desc)
		res.RetryAfter = time.Hour
		if code == "429" {
			res.RetryAfter = 10 * time.Minute
		}
		if ra := strings.TrimSpace(retryAfter); ra != "" {
			res.RetryAfter = parseRetryAfter(ra)
		}
		return true
	}
	return false
}

// checkIndexerKey asks for one release, because most indexers answer t=caps without looking at
// the API key. Only a clear "wrong key" or "limit reached" answer fails the test.
func (s *Service) checkIndexerKey(ctx context.Context, proto, baseURL, key string) (TestFeedResult, bool) {
	u, err := url.Parse(buildCapsURL(baseURL, key))
	if err != nil {
		return TestFeedResult{}, false
	}
	q := u.Query()
	q.Set("t", "search")
	q.Set("limit", "1")
	u.RawQuery = q.Encode()
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := s.doGetWithResetRetry(pctx, u.String())
	if err != nil {
		return TestFeedResult{}, false
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	var errXML struct {
		XMLName     xml.Name `xml:"error"`
		Code        string   `xml:"code,attr"`
		Description string   `xml:"description,attr"`
	}
	code, desc := "", ""
	if unmarshalFeedXML(raw, &errXML) == nil && errXML.XMLName.Local == "error" {
		code = strings.TrimSpace(errXML.Code)
		desc = redactSecret(strings.TrimSpace(errXML.Description), key)
	}
	res := TestFeedResult{Protocol: proto, BaseURL: baseURL}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		if isCloudflareChallenge(resp, raw) {
			return TestFeedResult{}, false
		}
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		if !applyKeyOrLimitAnswer(&res, code, desc, key, resp.Header.Get("Retry-After")) {
			applyKeyOrLimitAnswer(&res, "100", desc, key, "")
		}
		return res, true
	case http.StatusTooManyRequests:
		if code != "500" && code != "501" {
			code = "429"
		}
		if desc == "" {
			desc = "HTTP 429"
		}
		applyKeyOrLimitAnswer(&res, code, desc, key, resp.Header.Get("Retry-After"))
		res.RetryAfter, _ = rateLimitWait(resp.Header.Get("Retry-After"), raw)
		return res, true
	}
	if code == "" {
		return TestFeedResult{}, false
	}
	if desc == "" {
		desc = "API error " + code
	}
	return res, applyKeyOrLimitAnswer(&res, code, desc, key, resp.Header.Get("Retry-After"))
}

// looksLikeProwlarrRoot reports whether the answer came from Prowlarr's own API root rather than
// from one of its per-indexer feeds.
func looksLikeProwlarrRoot(resp *http.Response, raw []byte) bool {
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "json") {
		return false
	}
	var body struct {
		Current *string `json:"current"`
	}
	return json.Unmarshal(raw, &body) == nil && body.Current != nil
}

// indexerConnErrDetail turns a failed connection into a plain sentence that says what to check.
func indexerConnErrDetail(err error, key string) string {
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "no such host"):
		return "The indexer address could not be found. Check the URL for typos; if Vibarr runs in Docker, use the server's IP address instead of a name."
	case strings.Contains(low, "connection refused"):
		return "Nothing answered at this address. Check that the indexer is running and that the port in the URL is right."
	case strings.Contains(low, "http response to https client"):
		return "This address only speaks plain http. Change https:// to http:// in the URL."
	case strings.Contains(low, "x509:") || strings.Contains(low, "certificate"):
		return "The indexer's security certificate could not be verified. Check the URL, or use its plain http:// address on your own network."
	case strings.Contains(low, "deadline exceeded") || strings.Contains(low, "timeout"):
		return "The indexer did not answer in time. Check the URL and port, and that a firewall or VPN is not blocking it."
	}
	return "Connection failed: " + sanitizeIndexerErr(err, key)
}
