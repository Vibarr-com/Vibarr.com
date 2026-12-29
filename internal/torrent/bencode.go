// Package torrent is Vibarr's built-in BitTorrent engine: metainfo and magnet parsing, HTTP and
// UDP tracker announces, the peer wire protocol (with metadata exchange and peer exchange), and a
// manager that downloads, verifies, stores and seeds torrents inside one confined folder.
package torrent

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strconv"
)

// MaxBencodeDepth bounds list/dict nesting so hostile input cannot exhaust the stack.
const MaxBencodeDepth = 64

// maxBencodeValues bounds how many values one decode builds: an empty list is two bytes of input
// but far more in memory. Real torrents stay far below it.
const maxBencodeValues = 2_000_000

// dictExtraValues is what a dictionary counts for on top of its own value, because it takes far
// more memory than a list or a string.
const dictExtraValues = 4

var (
	ErrBencodeSyntax        = errors.New("bencode: malformed input")
	ErrBencodeDepth         = errors.New("bencode: nesting too deep")
	ErrBencodeTrailing      = errors.New("bencode: trailing data after value")
	ErrBencodeTooManyValues = errors.New("bencode: too many values")
)

// Decode parses exactly one bencoded value covering all of data. Byte strings decode to string,
// integers to int64, lists to []any and dictionaries to map[string]any.
func Decode(data []byte) (any, error) {
	v, n, err := DecodePrefix(data)
	if err != nil {
		return nil, err
	}
	if n != len(data) {
		return nil, ErrBencodeTrailing
	}
	return v, nil
}

// DecodePrefix parses one bencoded value at the start of data and reports how many bytes it used.
func DecodePrefix(data []byte) (any, int, error) {
	d := decoder{data: data}
	v, err := d.value(0)
	if err != nil {
		return nil, 0, err
	}
	return v, d.pos, nil
}

type decoder struct {
	data   []byte
	pos    int
	values int
}

func (d *decoder) value(depth int) (any, error) {
	if depth > MaxBencodeDepth {
		return nil, ErrBencodeDepth
	}
	if d.pos >= len(d.data) {
		return nil, ErrBencodeSyntax
	}
	if d.values++; d.values > maxBencodeValues {
		return nil, ErrBencodeTooManyValues
	}
	switch c := d.data[d.pos]; {
	case c == 'i':
		return d.integer()
	case c >= '0' && c <= '9':
		return d.str()
	case c == 'l':
		d.pos++
		out := []any{}
		for {
			if d.pos >= len(d.data) {
				return nil, ErrBencodeSyntax
			}
			if d.data[d.pos] == 'e' {
				d.pos++
				return out, nil
			}
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
	case c == 'd':
		d.pos++
		d.values += dictExtraValues
		out := map[string]any{}
		for {
			if d.pos >= len(d.data) {
				return nil, ErrBencodeSyntax
			}
			if d.data[d.pos] == 'e' {
				d.pos++
				return out, nil
			}
			if c := d.data[d.pos]; c < '0' || c > '9' {
				return nil, fmt.Errorf("%w: dictionary key is not a string", ErrBencodeSyntax)
			}
			k, err := d.str()
			if err != nil {
				return nil, err
			}
			key := k.(string)
			if _, dup := out[key]; dup {
				return nil, fmt.Errorf("%w: duplicate dictionary key", ErrBencodeSyntax)
			}
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			out[key] = v
		}
	default:
		return nil, ErrBencodeSyntax
	}
}

// skip moves past one value without building it.
func (d *decoder) skip(depth int) error {
	if depth > MaxBencodeDepth {
		return ErrBencodeDepth
	}
	if d.pos >= len(d.data) {
		return ErrBencodeSyntax
	}
	switch c := d.data[d.pos]; {
	case c == 'i':
		_, err := d.integer()
		return err
	case c >= '0' && c <= '9':
		_, err := d.rawStr()
		return err
	case c == 'l' || c == 'd':
		d.pos++
		for {
			if d.pos >= len(d.data) {
				return ErrBencodeSyntax
			}
			if d.data[d.pos] == 'e' {
				d.pos++
				return nil
			}
			if c == 'd' {
				if k := d.data[d.pos]; k < '0' || k > '9' {
					return ErrBencodeSyntax
				}
				if _, err := d.rawStr(); err != nil {
					return err
				}
			}
			if err := d.skip(depth + 1); err != nil {
				return err
			}
		}
	default:
		return ErrBencodeSyntax
	}
}

func (d *decoder) integer() (any, error) {
	end := bytes.IndexByte(d.data[d.pos:], 'e')
	if end < 0 {
		return nil, ErrBencodeSyntax
	}
	raw := string(d.data[d.pos+1 : d.pos+end])
	if raw == "" || raw == "-" || raw == "-0" ||
		(raw[0] == '0' && len(raw) > 1) || (len(raw) > 1 && raw[0] == '-' && raw[1] == '0') {
		return nil, fmt.Errorf("%w: invalid integer", ErrBencodeSyntax)
	}
	for i, c := range raw {
		if (c < '0' || c > '9') && !(i == 0 && c == '-') {
			return nil, fmt.Errorf("%w: invalid integer", ErrBencodeSyntax)
		}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: integer out of range", ErrBencodeSyntax)
	}
	d.pos += end + 1
	return n, nil
}

func (d *decoder) str() (any, error) {
	b, err := d.rawStr()
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// rawStr reads a byte string and returns it as a slice of the input.
func (d *decoder) rawStr() ([]byte, error) {
	colon := bytes.IndexByte(d.data[d.pos:], ':')
	if colon <= 0 || colon > 10 {
		return nil, ErrBencodeSyntax
	}
	raw := string(d.data[d.pos : d.pos+colon])
	if raw[0] == '0' && len(raw) > 1 {
		return nil, fmt.Errorf("%w: invalid string length", ErrBencodeSyntax)
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return nil, fmt.Errorf("%w: invalid string length", ErrBencodeSyntax)
	}
	start := d.pos + colon + 1
	if n > len(d.data)-start {
		return nil, fmt.Errorf("%w: string runs past end of input", ErrBencodeSyntax)
	}
	d.pos = start + n
	return d.data[start:d.pos], nil
}

// Encode bencodes v. Supported types: string, []byte, int, int64, uint32, bool (as 0/1),
// []any, []string, map[string]any and RawValue (copied verbatim).
func Encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := encodeTo(&buf, v, 0); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RawValue is an already-bencoded value embedded as is by Encode.
type RawValue []byte

func encodeTo(buf *bytes.Buffer, v any, depth int) error {
	if depth > MaxBencodeDepth {
		return ErrBencodeDepth
	}
	switch x := v.(type) {
	case string:
		buf.WriteString(strconv.Itoa(len(x)))
		buf.WriteByte(':')
		buf.WriteString(x)
	case []byte:
		buf.WriteString(strconv.Itoa(len(x)))
		buf.WriteByte(':')
		buf.Write(x)
	case RawValue:
		buf.Write(x)
	case int:
		fmt.Fprintf(buf, "i%de", x)
	case int64:
		fmt.Fprintf(buf, "i%de", x)
	case uint32:
		fmt.Fprintf(buf, "i%de", x)
	case bool:
		if x {
			buf.WriteString("i1e")
		} else {
			buf.WriteString("i0e")
		}
	case []string:
		buf.WriteByte('l')
		for _, s := range x {
			_ = encodeTo(buf, s, depth+1)
		}
		buf.WriteByte('e')
	case []any:
		buf.WriteByte('l')
		for _, e := range x {
			if err := encodeTo(buf, e, depth+1); err != nil {
				return err
			}
		}
		buf.WriteByte('e')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('d')
		for _, k := range keys {
			_ = encodeTo(buf, k, depth+1)
			if err := encodeTo(buf, x[k], depth+1); err != nil {
				return err
			}
		}
		buf.WriteByte('e')
	default:
		return fmt.Errorf("bencode: cannot encode %T", v)
	}
	return nil
}

// RawDictValue returns the exact bytes of key's value inside the top-level dictionary in data,
// so the info dictionary can be hashed exactly as it was written.
func RawDictValue(data []byte, key string) ([]byte, error) {
	if len(data) == 0 || data[0] != 'd' {
		return nil, fmt.Errorf("%w: not a dictionary", ErrBencodeSyntax)
	}
	d := decoder{data: data, pos: 1}
	for {
		if d.pos >= len(data) {
			return nil, ErrBencodeSyntax
		}
		if data[d.pos] == 'e' {
			return nil, fmt.Errorf("bencode: key %q not found", key)
		}
		if c := data[d.pos]; c < '0' || c > '9' {
			return nil, ErrBencodeSyntax
		}
		k, err := d.rawStr()
		if err != nil {
			return nil, err
		}
		start := d.pos
		if err := d.skip(1); err != nil {
			return nil, err
		}
		if string(k) == key {
			return data[start:d.pos], nil
		}
	}
}
