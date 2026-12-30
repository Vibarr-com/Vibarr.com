package player_test

import (
	"testing"

	"github.com/vibarr/vibarr/internal/player"
)

func FuzzSubtitleDecodeAndRender(f *testing.F) {
	f.Add([]byte("1\r\n00:00:01,000 --> 00:00:02,500\r\nHello <i>there</i>\r\n\r\n2\r\n00:00:03,000 --> 00:00:04,000 X1:0 X2:10\r\nBye\r\n"), int64(0))
	f.Add([]byte("WEBVTT\n\n00:01.000 --> 00:02.000 align:start\nLine\n\nNOTE x\n"), int64(-5000))
	f.Add([]byte{0xff, 0xfe, '1', 0, '\n', 0}, int64(1500))
	f.Add([]byte{0xef, 0xbb, 0xbf, '1', '\n', '9', '9', ':', '9', '9', ':', '9', '9', ',', '9', '9', '9', ' ', '-', '-', '>', ' ', '0', '\n'}, int64(9223372036854775807))
	f.Add([]byte("caf\xe9 \x00\x00"), int64(-9223372036854775808))
	f.Add([]byte(""), int64(0))
	f.Fuzz(func(t *testing.T, raw []byte, offset int64) {
		text := player.DecodeSubtitleText(raw)
		_ = player.RenderVTT(text, offset)
	})
}
