package unpack

import (
	"context"
	"encoding/binary"
	"sync"
)

// Arithmetic in the finite field GF(2^16) that PAR2 uses, with the
// generator polynomial x^16 + x^12 + x^3 + x + 1.
const (
	gfPolynomial = 0x1100B
	gfOrder      = 65535
)

var (
	gfOnce sync.Once
	gfLog  []uint16
	gfExp  []uint16
)

func gfInit() {
	gfOnce.Do(func() {
		gfLog = make([]uint16, gfOrder+1)
		gfExp = make([]uint16, 2*gfOrder)
		v := 1
		for i := 0; i < gfOrder; i++ {
			gfExp[i] = uint16(v)
			gfExp[i+gfOrder] = uint16(v)
			gfLog[v] = uint16(i)
			v <<= 1
			if v&0x10000 != 0 {
				v ^= gfPolynomial
			}
		}
	})
}

func gfMul(a, b uint16) uint16 {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

func gfInv(a uint16) uint16 {
	return gfExp[gfOrder-int(gfLog[a])]
}

// gfPowLog returns the element whose logarithm is logBase*exponent.
func gfPowLog(logBase uint16, exponent uint32) uint16 {
	return gfExp[(uint64(logBase)*uint64(exponent))%gfOrder]
}

// gfSliceLogs returns, for each of the first n input slices, the logarithm of
// the constant PAR2 assigns to it: successive powers of two whose exponent
// shares no factor with 65535.
func gfSliceLogs(n int) []uint16 {
	logs := make([]uint16, 0, n)
	for e := 1; len(logs) < n; e++ {
		if e%3 != 0 && e%5 != 0 && e%17 != 0 && e%257 != 0 {
			logs = append(logs, uint16(e))
		}
	}
	return logs
}

// gfTable multiplies 16-bit little-endian words by one constant, one byte at a time.
type gfTable struct {
	lo, hi [256]uint16
}

func (t *gfTable) set(c uint16) {
	for b := 0; b < 256; b++ {
		t.lo[b] = gfMul(c, uint16(b))
		t.hi[b] = gfMul(c, uint16(b)<<8)
	}
}

// mulAdd adds c*in to out, where c is the constant the table was set to.
// The lengths must be equal and even.
func (t *gfTable) mulAdd(out, in []byte) {
	for len(in) >= 8 && len(out) >= 8 {
		x := binary.LittleEndian.Uint64(in)
		v := uint64(t.lo[byte(x)]^t.hi[byte(x>>8)]) |
			uint64(t.lo[byte(x>>16)]^t.hi[byte(x>>24)])<<16 |
			uint64(t.lo[byte(x>>32)]^t.hi[byte(x>>40)])<<32 |
			uint64(t.lo[byte(x>>48)]^t.hi[byte(x>>56)])<<48
		binary.LittleEndian.PutUint64(out, binary.LittleEndian.Uint64(out)^v)
		in, out = in[8:], out[8:]
	}
	for i := 0; i+1 < len(in); i += 2 {
		v := t.lo[in[i]] ^ t.hi[in[i+1]]
		out[i] ^= byte(v)
		out[i+1] ^= byte(v >> 8)
	}
}

// gfInvertMatrix inverts the square matrix m in place and reports whether it
// was invertible.
func gfInvertMatrix(m [][]uint16) bool {
	ok, _ := gfInvertMatrixCtx(context.Background(), m)
	return ok
}

// gfInvertMatrixCtx inverts the square matrix m in place while honoring context cancellation.
func gfInvertMatrixCtx(ctx context.Context, m [][]uint16) (bool, error) {
	n := len(m)
	inv := make([][]uint16, n)
	for i := range inv {
		inv[i] = make([]uint16, n)
		inv[i][i] = 1
	}
	for col := 0; col < n; col++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		pivot := -1
		for row := col; row < n; row++ {
			if m[row][col] != 0 {
				pivot = row
				break
			}
		}
		if pivot < 0 {
			return false, nil
		}
		m[col], m[pivot] = m[pivot], m[col]
		inv[col], inv[pivot] = inv[pivot], inv[col]
		if scale := gfInv(m[col][col]); scale != 1 {
			for j := 0; j < n; j++ {
				m[col][j] = gfMul(m[col][j], scale)
				inv[col][j] = gfMul(inv[col][j], scale)
			}
		}
		for row := 0; row < n; row++ {
			factor := m[row][col]
			if row == col || factor == 0 {
				continue
			}
			for j := 0; j < n; j++ {
				m[row][j] ^= gfMul(m[col][j], factor)
				inv[row][j] ^= gfMul(inv[col][j], factor)
			}
		}
	}
	copy(m, inv)
	return true, nil
}
