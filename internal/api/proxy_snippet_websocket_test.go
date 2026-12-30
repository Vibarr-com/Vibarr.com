package api

import (
	"strings"
	"testing"
)

// nginx drops the Upgrade and Connection headers unless told to pass them on, which stops the
// Desktop browser's live connection.
func TestNginxSnippetPassesWebSockets(t *testing.T) {
	for _, base := range []string{"", "/vibarr"} {
		_, content := GenerateProxySnippet("nginx", HostingConfig{BaseURL: base}, "media.example.com", 9705)
		for _, want := range []string{
			"proxy_set_header Upgrade $http_upgrade;",
			"proxy_set_header Connection $connection_upgrade;",
		} {
			if !strings.Contains(content, want) {
				t.Errorf("base %q: nginx snippet lacks %q:\n%s", base, want, content)
			}
		}
		// The map has to sit outside the server block or nginx refuses to load the file.
		at := strings.Index(content, "map $http_upgrade $connection_upgrade {")
		if at < 0 || at > strings.Index(content, "server {") {
			t.Errorf("base %q: the $connection_upgrade map is missing or inside the server block:\n%s", base, content)
		}
	}
}
