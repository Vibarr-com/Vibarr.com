package torrent

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestParseMetainfoRejectsMultiFileLengthOverflow(t *testing.T) {
	// Two files whose lengths sum past math.MaxInt64 wrap negative if summed naively.
	halfPlus := fmt.Sprintf("%d", int64(math.MaxInt64/2)+1024)
	pieces := strings.Repeat("a", 20)
	raw := fmt.Sprintf(
		"d4:infod5:filesld6:lengthi%se4:pathl5:a.mkveed6:lengthi%se4:pathl5:b.mkveee4:name4:test12:piece lengthi16384e6:pieces20:%see",
		halfPlus, halfPlus, pieces,
	)
	if _, err := ParseMetaInfo([]byte(raw)); err == nil {
		t.Fatalf("expected ParseMetaInfo to reject multi-file total length overflow")
	}
}
