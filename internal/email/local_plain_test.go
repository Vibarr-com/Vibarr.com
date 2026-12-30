package email

import "testing"

func TestCheckSMTPDialAddrRequiresLoopbackForLocalPlain(t *testing.T) {
	ctrl := checkSMTPDialAddrPolicy(true, true)
	for _, okAddr := range []string{"127.0.0.1:25", "[::1]:2525"} {
		if err := ctrl("tcp", okAddr, nil); err != nil {
			t.Errorf("checkSMTPDialAddr(true, true)(%q) = %v, want nil", okAddr, err)
		}
	}
	for _, badAddr := range []string{"198.51.100.10:25", "192.168.1.5:25", "[2001:db8::1]:25"} {
		if err := ctrl("tcp", badAddr, nil); err == nil {
			t.Errorf("checkSMTPDialAddr(true, true)(%q) = nil, want error rejecting non-loopback IP", badAddr)
		}
	}
}
