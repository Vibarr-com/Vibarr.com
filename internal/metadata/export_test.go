package metadata

import "net/http"

// SetTransportForTest replaces the underlying HTTP transport for deterministic unit tests without allowing SSRF in prod.
func SetTransportForTest(c *Client, rt http.RoundTripper) {
	c.http.Transport = rt
}
