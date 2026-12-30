package apps

import (
	"crypto/x509"
	"net"
	"net/url"
	"strings"
	"testing"
)

func TestWithoutAddressHidesHost(t *testing.T) {
	cases := map[string]struct {
		host string
		err  error
	}{
		"certificate for another name": {"apps.example.test", x509.HostnameError{Certificate: &x509.Certificate{DNSNames: []string{"other.example.test"}}, Host: "apps.example.test"}},
		"blocked address":              {"169.254.1.1", &net.OpError{Op: "dial", Net: "tcp", Err: checkAppDialAddress("169.254.1.1:80")}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := withoutAddress(&url.Error{Op: "Get", URL: "https://" + tc.host, Err: tc.err}).Error()
			if got == "" || strings.Contains(got, tc.host) || strings.Contains(got, "example.test") {
				t.Fatalf("address shown: %q", got)
			}
		})
	}
}
