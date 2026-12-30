package auth

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/vibarr/vibarr/internal/auth/passkeytest"
)

func unhex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("bad hex %q: %v", s, err)
	}
	return b
}

func TestCBORDecodesTheItemTypesPasskeysUse(t *testing.T) {
	cases := []struct {
		name string
		hex  string
		want func(cborValue) bool
	}{
		{"zero", "00", func(v cborValue) bool { n, ok := v.int64Value(); return ok && n == 0 }},
		{"23 in one byte", "17", func(v cborValue) bool { n, ok := v.int64Value(); return ok && n == 23 }},
		{"24 in two bytes", "1818", func(v cborValue) bool { n, ok := v.int64Value(); return ok && n == 24 }},
		{"1000", "1903e8", func(v cborValue) bool { n, ok := v.int64Value(); return ok && n == 1000 }},
		{"one million", "1a000f4240", func(v cborValue) bool { n, ok := v.int64Value(); return ok && n == 1000000 }},
		{"2^32", "1b0000000100000000", func(v cborValue) bool { n, ok := v.int64Value(); return ok && n == 1<<32 }},
		{"minus one", "20", func(v cborValue) bool { n, ok := v.int64Value(); return ok && n == -1 }},
		{"minus 257", "390100", func(v cborValue) bool { n, ok := v.int64Value(); return ok && n == -257 }},
		{"uint beyond int64", "1bffffffffffffffff", func(v cborValue) bool { _, ok := v.int64Value(); return v.kind == cborUint && !ok }},
		{"negative beyond int64", "3bffffffffffffffff", func(v cborValue) bool { _, ok := v.int64Value(); return v.kind == cborNegInt && !ok }},
		{"empty bytes", "40", func(v cborValue) bool { return v.kind == cborBytes && len(v.bytes) == 0 }},
		{"bytes", "4401020304", func(v cborValue) bool { return v.kind == cborBytes && bytes.Equal(v.bytes, []byte{1, 2, 3, 4}) }},
		{"text", "6449455446", func(v cborValue) bool { return v.kind == cborText && string(v.bytes) == "IETF" }},
		{"text with multibyte rune", "62c3bc", func(v cborValue) bool { return v.kind == cborText && string(v.bytes) == "ü" }},
		{"empty array", "80", func(v cborValue) bool { return v.kind == cborArray && len(v.items) == 0 }},
		{"nested array", "8301820203820405", func(v cborValue) bool { return v.kind == cborArray && len(v.items) == 3 && len(v.items[1].items) == 2 }},
		{"empty map", "a0", func(v cborValue) bool { return v.kind == cborMap && len(v.pairs) == 0 }},
		{"int keyed map", "a201020304", func(v cborValue) bool { x, ok := v.intKey(3); n, _ := x.int64Value(); return ok && n == 4 }},
		{"text keyed map", "a26161016162820203", func(v cborValue) bool { x, ok := v.textKey("b"); return ok && x.kind == cborArray }},
		{"false", "f4", func(v cborValue) bool { return v.kind == cborBool && v.num == 0 }},
		{"true", "f5", func(v cborValue) bool { return v.kind == cborBool && v.num == 1 }},
		{"null", "f6", func(v cborValue) bool { return v.kind == cborNull }},
	}
	for _, tc := range cases {
		for _, canonical := range []bool{true, false} {
			v, err := decodeCBOR(unhex(t, tc.hex), canonical)
			if err != nil {
				t.Errorf("%s (canonical=%v): %v", tc.name, canonical, err)
				continue
			}
			if !tc.want(v) {
				t.Errorf("%s (canonical=%v): decoded to %+v", tc.name, canonical, v)
			}
		}
	}
}

func TestCBORRefusesEverythingOutsideThatSubset(t *testing.T) {
	cases := []struct {
		name string
		hex  string
		want error
	}{
		{"empty input", "", errCBORTruncated},
		{"trailing byte", "0000", errCBORTrailing},
		{"trailing item after map", "a000", errCBORTrailing},
		{"truncated integer argument", "19ff", errCBORTruncated},
		{"truncated byte string", "44010203", errCBORTruncated},
		{"byte string longer than input", "5affffffff00", errCBORTruncated},
		{"byte string of 2^64-1 bytes", "5bffffffffffffffff", errCBORTruncated},
		{"array length beyond input", "9affffffff", errCBORTruncated},
		{"array of 2^64-1 items", "9bffffffffffffffff", errCBORTruncated},
		{"map length beyond input", "baffffffff01", errCBORTruncated},
		{"map missing a value", "a101", errCBORTruncated},
		{"tag", "c11a514b67b0", errCBORUnsupported},
		{"bignum tag", "c249010000000000000000", errCBORUnsupported},
		{"half float", "f93c00", errCBORUnsupported},
		{"single float", "fa47c35000", errCBORUnsupported},
		{"double float", "fb3ff199999999999a", errCBORUnsupported},
		{"undefined", "f7", errCBORUnsupported},
		{"simple value 16", "f0", errCBORUnsupported},
		{"simple value in two bytes", "f8ff", errCBORUnsupported},
		{"reserved additional information 28", "1c", errCBORMalformed},
		{"reserved additional information 30", "5e", errCBORMalformed},
		{"lone break code", "ff", errCBORMalformed},
		{"indefinite integer", "1f", errCBORMalformed},
		{"invalid UTF-8 text", "62c328", errCBORInvalidText},
		{"duplicate integer key", "a201020103", errCBORDuplicateKey},
		{"duplicate text key", "a2616101616102", errCBORDuplicateKey},
		{"byte string as map key", "a1410101", errCBORKeyType},
		{"array as map key", "a1800101", errCBORKeyType},
		{"boolean as map key", "a1f501", errCBORKeyType},
	}
	for _, tc := range cases {
		for _, canonical := range []bool{true, false} {
			_, err := decodeCBOR(unhex(t, tc.hex), canonical)
			if !errors.Is(err, tc.want) {
				t.Errorf("%s (canonical=%v): err = %v, want %v", tc.name, canonical, err, tc.want)
			}
		}
	}
}

func TestCBORCanonicalFormIsEnforcedOnlyWhereAsked(t *testing.T) {
	cases := []struct {
		name string
		hex  string
	}{
		{"integer 0 in two bytes", "1800"},
		{"integer 23 in two bytes", "1817"},
		{"integer 255 in three bytes", "1900ff"},
		{"integer 65535 in five bytes", "1a0000ffff"},
		{"integer 2^32-1 in nine bytes", "1b00000000ffffffff"},
		{"negative integer in long form", "3800"},
		{"byte string length in long form", "580101"},
		{"array length in long form", "980101"},
		{"map length in long form", "b8010102"},
		{"map keys in descending order", "a202010102"},
		{"negative key before unsigned key", "a220010102"},
		{"longer key before shorter key", "a21818010203"},
		{"text key before integer key", "a26161010102"},
		{"indefinite-length byte string", "5f42010243030405ff"},
		{"indefinite-length text string", "7f657374726561646d696e67ff"},
		{"indefinite-length array", "9f0102ff"},
		{"indefinite-length map", "bf61610161629f0203ffff"},
	}
	for _, tc := range cases {
		raw := unhex(t, tc.hex)
		if _, err := decodeCBOR(raw, true); err == nil {
			t.Errorf("%s: accepted in canonical mode", tc.name)
		}
		if _, err := decodeCBOR(raw, false); err != nil {
			t.Errorf("%s: refused in lenient mode: %v", tc.name, err)
		}
	}
}

func TestCBORIndefiniteLengthItemsAreReassembledAndBounded(t *testing.T) {
	v, err := decodeCBOR(unhex(t, "5f42010243030405ff"), false)
	if err != nil || !bytes.Equal(v.bytes, []byte{1, 2, 3, 4, 5}) {
		t.Fatalf("chunked byte string = %x, %v", v.bytes, err)
	}
	for name, raw := range map[string]string{
		"chunk of another major type":   "5f6161ff",
		"nested indefinite chunk":       "5f5f4101ffff",
		"missing break":                 "9f0102",
		"break inside definite array":   "8201ff",
		"indefinite map with odd items": "bf6161ff",
	} {
		if _, err := decodeCBOR(unhex(t, raw), false); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCBORNestingAndItemCountAreBounded(t *testing.T) {
	nested := bytes.Repeat([]byte{0x81}, cborMaxDepth)
	if _, err := decodeCBOR(append(nested, 0x00), true); err != nil {
		t.Fatalf("nesting at the limit refused: %v", err)
	}
	deeper := bytes.Repeat([]byte{0x81}, cborMaxDepth+1)
	if _, err := decodeCBOR(append(deeper, 0x00), true); !errors.Is(err, errCBORDepth) {
		t.Fatalf("nesting past the limit: err = %v, want %v", err, errCBORDepth)
	}
	// A megabyte of nested array heads must be refused at the depth limit, not recursed into.
	if _, err := decodeCBOR(bytes.Repeat([]byte{0x81}, 1<<20), false); !errors.Is(err, errCBORDepth) {
		t.Fatalf("deep nesting: err = %v, want %v", err, errCBORDepth)
	}

	items := make([][]byte, cborMaxItems)
	for i := range items {
		items[i] = []byte{0x00}
	}
	if _, err := decodeCBOR(passkeytest.CBORArray(items...), true); !errors.Is(err, errCBORTooManyItems) {
		t.Fatalf("array of %d items: err = %v, want %v", len(items), err, errCBORTooManyItems)
	}
	if _, err := decodeCBOR(passkeytest.CBORArray(items[:cborMaxItems-1]...), true); err != nil {
		t.Fatalf("array just under the item limit refused: %v", err)
	}
	chunked := []byte{0x5f}
	for i := 0; i < cborMaxItems; i++ {
		chunked = append(chunked, 0x41, 0x00)
	}
	if _, err := decodeCBOR(append(chunked, 0xff), false); !errors.Is(err, errCBORTooManyItems) {
		t.Fatalf("byte string in %d chunks: err = %v, want %v", cborMaxItems, err, errCBORTooManyItems)
	}
}

func TestCBORPrefixReportsBytesUsedAndLeavesTheRest(t *testing.T) {
	raw := unhex(t, "a10102"+"f5"+"00")
	v, used, err := decodeCBORPrefix(raw, true)
	if err != nil || used != 3 || v.kind != cborMap {
		t.Fatalf("prefix = %+v used=%d err=%v, want a map in 3 bytes", v, used, err)
	}
}

func TestCBORCanonicalKeyOrderFollowsMajorTypeThenLengthThenBytes(t *testing.T) {
	enc := passkeytest.CBORMap
	i, s := passkeytest.CBORInt, passkeytest.CBORText
	one := i(1)
	ordered := enc(i(1), one, i(3), one, i(24), one, i(1000), one, i(-1), one, i(-2), one, i(-257), one, s("a"), one, s("b"), one, s("aa"), one)
	if _, err := decodeCBOR(ordered, true); err != nil {
		t.Fatalf("canonically ordered keys refused: %v", err)
	}
	for name, raw := range map[string][]byte{
		"negative before a longer unsigned": enc(i(-1), one, i(1000), one),
		"longer text before shorter text":   enc(s("aa"), one, s("b"), one),
		"equal-length text out of order":    enc(s("b"), one, s("a"), one),
		"larger integer first":              enc(i(3), one, i(1), one),
	} {
		if _, err := decodeCBOR(raw, true); !errors.Is(err, errCBORNotCanonical) {
			t.Errorf("%s: err = %v, want %v", name, err, errCBORNotCanonical)
		}
	}
}

// FuzzCBORDecode checks that no input makes the decoder panic, run away, or return a value that
// breaks its own promises (bounded size, canonical inputs also valid leniently, exact length use).
func FuzzCBORDecode(f *testing.F) {
	for _, seed := range []string{
		"00", "1818", "390100", "4401020304", "6449455446", "8301820203820405", "a201020304",
		"a26161016162820203", "f4", "f6", "5f42010243030405ff", "9f0102ff", "bf61610161629f0203ffff",
		"a50102032620012158200000000000000000000000000000000000000000000000000000000000000000225820" +
			"0000000000000000000000000000000000000000000000000000000000000000",
		"a363666d74646e6f6e656761747453746d74a068617574684461746141ff",
		"c11a514b67b0", "fb3ff199999999999a", "ff", "1f", "9bffffffffffffffff", "5bffffffffffffffff",
	} {
		raw, _ := hex.DecodeString(seed)
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		lenient, lenientUsed, lenientErr := decodeCBORPrefix(data, false)
		strict, strictUsed, strictErr := decodeCBORPrefix(data, true)
		if strictErr == nil {
			if lenientErr != nil {
				t.Fatalf("canonical input refused leniently: %v", lenientErr)
			}
			if strictUsed != lenientUsed {
				t.Fatalf("readers disagree on length: canonical %d, lenient %d", strictUsed, lenientUsed)
			}
			if count := countCBORItems(strict); count > cborMaxItems {
				t.Fatalf("decoded %d items, limit is %d", count, cborMaxItems)
			}
			// A canonical item decodes the same way when it stands alone.
			if _, err := decodeCBOR(data[:strictUsed], true); err != nil {
				t.Fatalf("canonical prefix does not decode alone: %v", err)
			}
		}
		if lenientErr == nil {
			if lenientUsed <= 0 || lenientUsed > len(data) {
				t.Fatalf("used %d of %d bytes", lenientUsed, len(data))
			}
			if depth := cborDepth(lenient); depth > cborMaxDepth+1 {
				t.Fatalf("decoded nesting depth %d, limit is %d", depth, cborMaxDepth)
			}
		}
		// The key parser sits on top of the decoder and must not panic either.
		_, _ = parseCOSEPublicKey(data)
		_, _ = parsePasskeyAuthData(data)
	})
}

func countCBORItems(v cborValue) int {
	n := 1
	for _, it := range v.items {
		n += countCBORItems(it)
	}
	for _, p := range v.pairs {
		n += countCBORItems(p.key) + countCBORItems(p.value)
	}
	return n
}

func cborDepth(v cborValue) int {
	deepest := 0
	for _, it := range v.items {
		deepest = max(deepest, cborDepth(it))
	}
	for _, p := range v.pairs {
		deepest = max(deepest, cborDepth(p.value))
	}
	return deepest + 1
}
