package indexers

import (
	"strings"
	"testing"
)

func TestCycle160RedactSecretJSONEscapedAndPercentEncoded(t *testing.T) {
	// JSON-escaped \u0026apikey= in HTTP 429/500 body must never leak API keys.
	raw := `{"detail":"rate limited on /api?t=search\u0026apikey=LEAKED_INDEXER_KEY_42\u0026q=matrix"}`
	got := redactSecret(raw, "")
	if strings.Contains(got, "LEAKED_INDEXER_KEY_42") {
		t.Fatalf("JSON-escaped apikey leaked: %q", got)
	}

	rawEnc := `redirect failed: /api%3Ft%3Dcaps%26api_key%3DENC_KEY_888%26extended%3D1`
	gotEnc := redactSecret(rawEnc, "")
	if strings.Contains(gotEnc, "ENC_KEY_888") {
		t.Fatalf("URL-encoded api_key leaked: %q", gotEnc)
	}

	rawAmp := `bad response containing key\u0026withamp`
	gotAmp := redactSecret(rawAmp, "key&withamp")
	if strings.Contains(gotAmp, `key\u0026withamp`) {
		t.Fatalf("JSON-escaped secret with & leaked: %q", gotAmp)
	}
}
