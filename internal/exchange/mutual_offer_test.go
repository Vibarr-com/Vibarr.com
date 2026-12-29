package exchange

import (
	"context"
	"errors"
	"testing"
)

func TestConnectWithPassKeepsThePassWhenTheReturnAddressIsUnusable(t *testing.T) {
	for _, addr := range []string{"", "bob.example.com", "https://metadata.google.internal"} {
		t.Run("address "+addr, func(t *testing.T) {
			ctx := context.Background()
			host, srv := passHost(t, nil)
			guest, _ := openTestExchangeService(t)
			guest.SetAllowLoopbackForTests(true)
			in := ConnectInput{PassCode: passFor(t, host, srv.URL), AllowPrivateNet: true, OfferMutual: true, MyServerURL: addr}
			if _, err := guest.ConnectWithPass(ctx, in); !errors.Is(err, ErrUnsafePeerURL) {
				t.Fatalf("connect = %v, want ErrUnsafePeerURL", err)
			}
			if n := peerRows(t, host, "1 = 1"); n != 0 {
				t.Fatalf("the pass was spent: the other server has %d link(s)", n)
			}
			in.OfferMutual = false
			if _, err := guest.ConnectWithPass(ctx, in); err != nil {
				t.Fatalf("the same pass must still connect without the offer: %v", err)
			}
		})
	}
}
