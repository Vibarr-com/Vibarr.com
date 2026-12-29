package auth

import (
	"bytes"
	"errors"
	"unicode/utf8"
)

// A small CBOR reader (RFC 8949) for the three structures a passkey ceremony carries: the
// attestation object, the credential public key (COSE_Key) and the authenticator extension map.
// It accepts integers, byte strings, text strings, arrays, maps, booleans and null. Tags, floats,
// undefined and every other simple value are refused, as are duplicate map keys, and nesting and
// item counts are bounded so hostile input cannot make it allocate or recurse without limit.

type cborKind uint8

const (
	cborUint cborKind = iota
	cborNegInt
	cborBytes
	cborText
	cborArray
	cborMap
	cborBool
	cborNull
)

// cborValue is one decoded data item. Byte and text strings alias the input unless they arrived in
// indefinite-length chunks.
type cborValue struct {
	kind  cborKind
	num   uint64 // cborUint: the value; cborNegInt: n, where the value is -1-n; cborBool: 0 or 1
	bytes []byte // cborBytes, cborText
	items []cborValue
	pairs []cborPair
}

type cborPair struct {
	key   cborValue
	value cborValue
}

const (
	cborMaxDepth = 8
	cborMaxItems = 512
)

var (
	errCBORTruncated    = errors.New("cbor: input ends inside an item")
	errCBORTrailing     = errors.New("cbor: data after the item")
	errCBORDepth        = errors.New("cbor: nested too deeply")
	errCBORTooManyItems = errors.New("cbor: too many items")
	errCBORUnsupported  = errors.New("cbor: unsupported item type")
	errCBORNotCanonical = errors.New("cbor: not in canonical form")
	errCBORDuplicateKey = errors.New("cbor: duplicate map key")
	errCBORInvalidText  = errors.New("cbor: text string is not valid UTF-8")
	errCBORMalformed    = errors.New("cbor: malformed item")
	errCBORKeyType      = errors.New("cbor: map key is not an integer or text string")
)

// cborDecoder reads items from buf. With canonical set it enforces the CTAP2 canonical form
// (definite lengths, shortest-form integers and lengths, map keys in canonical order), which the
// Web Authentication specification requires for the credential public key and for extensions.
type cborDecoder struct {
	buf       []byte
	pos       int
	items     int
	canonical bool
}

// decodeCBOR decodes exactly one item and refuses anything after it.
func decodeCBOR(data []byte, canonical bool) (cborValue, error) {
	v, n, err := decodeCBORPrefix(data, canonical)
	if err != nil {
		return cborValue{}, err
	}
	if n != len(data) {
		return cborValue{}, errCBORTrailing
	}
	return v, nil
}

// decodeCBORPrefix decodes the single item at the start of data and reports how many bytes it used.
func decodeCBORPrefix(data []byte, canonical bool) (cborValue, int, error) {
	d := &cborDecoder{buf: data, canonical: canonical}
	v, err := d.item(0)
	if err != nil {
		return cborValue{}, 0, err
	}
	return v, d.pos, nil
}

func (d *cborDecoder) remaining() int { return len(d.buf) - d.pos }

// head reads an initial byte and its argument. indefinite is true for additional information 31.
func (d *cborDecoder) head() (major byte, arg uint64, indefinite bool, err error) {
	if d.remaining() < 1 {
		return 0, 0, false, errCBORTruncated
	}
	first := d.buf[d.pos]
	d.pos++
	major = first >> 5
	info := first & 0x1f
	switch {
	case info < 24:
		return major, uint64(info), false, nil
	case info <= 27:
		size := 1 << (info - 24)
		if d.remaining() < size {
			return 0, 0, false, errCBORTruncated
		}
		for i := 0; i < size; i++ {
			arg = arg<<8 | uint64(d.buf[d.pos+i])
		}
		d.pos += size
		if d.canonical && major != 7 {
			// Shortest form: each wider encoding must carry a value the narrower one cannot.
			floor := [4]uint64{24, 1 << 8, 1 << 16, 1 << 32}[info-24]
			if arg < floor {
				return 0, 0, false, errCBORNotCanonical
			}
		}
		return major, arg, false, nil
	case info == 31:
		return major, 0, true, nil
	default:
		return 0, 0, false, errCBORMalformed
	}
}

func (d *cborDecoder) item(depth int) (cborValue, error) {
	if depth > cborMaxDepth {
		return cborValue{}, errCBORDepth
	}
	d.items++
	if d.items > cborMaxItems {
		return cborValue{}, errCBORTooManyItems
	}
	major, arg, indefinite, err := d.head()
	if err != nil {
		return cborValue{}, err
	}
	if indefinite && (d.canonical || major < 2 || major > 5) {
		if major >= 2 && major <= 5 {
			return cborValue{}, errCBORNotCanonical
		}
		// Additional information 31 on an integer or tag is not well-formed; on major type 7 it is
		// a break code with no open indefinite-length item.
		return cborValue{}, errCBORMalformed
	}
	switch major {
	case 0:
		return cborValue{kind: cborUint, num: arg}, nil
	case 1:
		return cborValue{kind: cborNegInt, num: arg}, nil
	case 2, 3:
		var raw []byte
		if indefinite {
			raw, err = d.chunks(major)
		} else {
			raw, err = d.take(arg)
		}
		if err != nil {
			return cborValue{}, err
		}
		if major == 2 {
			return cborValue{kind: cborBytes, bytes: raw}, nil
		}
		if !utf8.Valid(raw) {
			return cborValue{}, errCBORInvalidText
		}
		return cborValue{kind: cborText, bytes: raw}, nil
	case 4:
		return d.array(arg, indefinite, depth)
	case 5:
		return d.mapItem(arg, indefinite, depth)
	case 7:
		switch arg {
		case 20:
			return cborValue{kind: cborBool, num: 0}, nil
		case 21:
			return cborValue{kind: cborBool, num: 1}, nil
		case 22:
			return cborValue{kind: cborNull}, nil
		}
	}
	return cborValue{}, errCBORUnsupported
}

func (d *cborDecoder) take(n uint64) ([]byte, error) {
	if n > uint64(d.remaining()) {
		return nil, errCBORTruncated
	}
	out := d.buf[d.pos : d.pos+int(n)]
	d.pos += int(n)
	return out, nil
}

// atBreak consumes a break code if one is next.
func (d *cborDecoder) atBreak() (bool, error) {
	if d.remaining() < 1 {
		return false, errCBORTruncated
	}
	if d.buf[d.pos] == 0xff {
		d.pos++
		return true, nil
	}
	return false, nil
}

// chunks reads the definite-length chunks of an indefinite-length string up to its break code.
func (d *cborDecoder) chunks(major byte) ([]byte, error) {
	var out []byte
	for {
		done, err := d.atBreak()
		if err != nil {
			return nil, err
		}
		if done {
			return out, nil
		}
		d.items++
		if d.items > cborMaxItems {
			return nil, errCBORTooManyItems
		}
		chunkMajor, arg, indefinite, err := d.head()
		if err != nil {
			return nil, err
		}
		if chunkMajor != major || indefinite {
			return nil, errCBORMalformed
		}
		part, err := d.take(arg)
		if err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
}

func (d *cborDecoder) array(n uint64, indefinite bool, depth int) (cborValue, error) {
	// Every element needs at least one byte, so a declared length beyond the input is refused
	// before anything is allocated.
	if !indefinite && n > uint64(d.remaining()) {
		return cborValue{}, errCBORTruncated
	}
	v := cborValue{kind: cborArray}
	for i := uint64(0); indefinite || i < n; i++ {
		if indefinite {
			done, err := d.atBreak()
			if err != nil {
				return cborValue{}, err
			}
			if done {
				break
			}
		}
		el, err := d.item(depth + 1)
		if err != nil {
			return cborValue{}, err
		}
		v.items = append(v.items, el)
	}
	return v, nil
}

func (d *cborDecoder) mapItem(n uint64, indefinite bool, depth int) (cborValue, error) {
	if !indefinite && n > uint64(d.remaining())/2 {
		return cborValue{}, errCBORTruncated
	}
	v := cborValue{kind: cborMap}
	var prevKey []byte
	for i := uint64(0); indefinite || i < n; i++ {
		if indefinite {
			done, err := d.atBreak()
			if err != nil {
				return cborValue{}, err
			}
			if done {
				break
			}
		}
		start := d.pos
		key, err := d.item(depth + 1)
		if err != nil {
			return cborValue{}, err
		}
		if key.kind != cborUint && key.kind != cborNegInt && key.kind != cborText {
			return cborValue{}, errCBORKeyType
		}
		rawKey := d.buf[start:d.pos]
		for _, p := range v.pairs {
			if p.key.kind == key.kind && p.key.num == key.num && bytes.Equal(p.key.bytes, key.bytes) {
				return cborValue{}, errCBORDuplicateKey
			}
		}
		if d.canonical {
			if prevKey != nil && !canonicalKeyLess(prevKey, rawKey) {
				return cborValue{}, errCBORNotCanonical
			}
			prevKey = rawKey
		}
		val, err := d.item(depth + 1)
		if err != nil {
			return cborValue{}, err
		}
		v.pairs = append(v.pairs, cborPair{key: key, value: val})
	}
	return v, nil
}

// canonicalKeyLess orders two shortest-form encoded keys the CTAP2 way: lower major type first,
// then the shorter encoding, then byte-wise.
func canonicalKeyLess(a, b []byte) bool {
	if ma, mb := a[0]>>5, b[0]>>5; ma != mb {
		return ma < mb
	}
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return bytes.Compare(a, b) < 0
}

// int64Value returns the item as a signed integer when it is an integer that fits.
func (v cborValue) int64Value() (int64, bool) {
	switch v.kind {
	case cborUint:
		if v.num <= 1<<63-1 {
			return int64(v.num), true
		}
	case cborNegInt:
		if v.num <= 1<<63-1 {
			return -1 - int64(v.num), true
		}
	}
	return 0, false
}

// intKey returns the value stored under an integer map key.
func (v cborValue) intKey(label int64) (cborValue, bool) {
	for _, p := range v.pairs {
		if n, ok := p.key.int64Value(); ok && n == label {
			return p.value, true
		}
	}
	return cborValue{}, false
}

// textKey returns the value stored under a text map key.
func (v cborValue) textKey(name string) (cborValue, bool) {
	for _, p := range v.pairs {
		if p.key.kind == cborText && string(p.key.bytes) == name {
			return p.value, true
		}
	}
	return cborValue{}, false
}
