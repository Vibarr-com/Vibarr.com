package webhooks

import "testing"

func TestDialRefusesCloudPlatformServiceAddress(t *testing.T) {
	for _, addr := range []string{"168.63.129.16:80", "[::ffff:168.63.129.16]:80", "[64:ff9b::a83f:8110]:80"} {
		if err := CheckDialAddress(addr); err == nil {
			t.Errorf("%s should be refused", addr)
		}
	}
	for _, addr := range []string{"168.63.129.17:80", "192.168.1.20:8123", "127.0.0.1:8080"} {
		if err := CheckDialAddress(addr); err != nil {
			t.Errorf("%s should stay allowed: %v", addr, err)
		}
	}
}
