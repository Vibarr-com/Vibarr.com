package vpn

import "testing"

func TestNormalizeControlURLBareHost(t *testing.T) {
	cases := []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{"gluetun:8000", "http://gluetun:8000", false},
		{" 127.0.0.1:18000/v1/publicip/ip ", "http://127.0.0.1:18000", false},
		{"https://vpn.lan:8000/", "https://vpn.lan:8000", false},
		{"ftp://gluetun:8000", "", true},
		{"javascript:alert(1)", "", true},
		{"http://user:pass@gluetun:8000", "", true},
	}
	for _, tc := range cases {
		got, err := NormalizeControlURL(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("NormalizeControlURL(%q) expected error, got %q", tc.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("NormalizeControlURL(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizeControlURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
