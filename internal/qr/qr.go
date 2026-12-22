// Package qr draws the one size of QR code LANShare needs: version 4, error correction M,
// byte mode, for a link of up to 62 bytes.
package qr

import (
	"errors"
	"fmt"
	"strings"
)

const (
	// Size is the number of modules on a side, without the quiet zone.
	Size = 33
	// MaxBytes is the longest text that fits.
	MaxBytes = 62

	dataWords  = 64 // two blocks of 32
	blockWords = 32
	eccWords   = 18
)

// ErrTooLong reports text that does not fit in a version 4-M code.
var ErrTooLong = errors.New("text is too long for the QR code")

// Code is a finished QR code; true is a dark module.
type Code [Size][Size]bool

// Encode builds the code for text.
func Encode(text string) (*Code, error) {
	if len(text) > MaxBytes {
		return nil, fmt.Errorf("%w: %d bytes, at most %d", ErrTooLong, len(text), MaxBytes)
	}
	bits := interleave(dataCodewords(text))

	var best *Code
	bestScore := 0
	for mask := range 8 {
		c := draw(bits, mask)
		if score := c.penalty(); best == nil || score < bestScore {
			best, bestScore = c, score
		}
	}
	return best, nil
}

// Path returns the dark modules as SVG path data in a Size by Size box.
func (c *Code) Path() string {
	var b strings.Builder
	for y := range Size {
		for x := 0; x < Size; x++ {
			if !c[y][x] {
				continue
			}
			start := x
			for x < Size && c[y][x] {
				x++
			}
			fmt.Fprintf(&b, "M%d %dh%dv1h-%dz", start, y, x-start, x-start)
		}
	}
	return b.String()
}

func dataCodewords(text string) []byte {
	// Mode 0100, an 8-bit length, the bytes, then a 0000 terminator: all shifted by half a byte.
	out := make([]byte, 0, dataWords)
	n := byte(len(text))
	out = append(out, 0x40|n>>4)
	last := n << 4
	for i := range len(text) {
		out = append(out, last|text[i]>>4)
		last = text[i] << 4
	}
	out = append(out, last)
	for pad := byte(0xEC); len(out) < dataWords; pad ^= 0xEC ^ 0x11 {
		out = append(out, pad)
	}
	return out
}

func interleave(data []byte) []byte {
	a, b := data[:blockWords], data[blockWords:]
	ea, eb := remainder(a), remainder(b)
	out := make([]byte, 0, dataWords+2*eccWords)
	for i := range a {
		out = append(out, a[i], b[i])
	}
	for i := range ea {
		out = append(out, ea[i], eb[i])
	}
	return out
}

// gfMul multiplies in GF(2^8) modulo x^8+x^4+x^3+x^2+1.
func gfMul(a, b byte) byte {
	var p byte
	for ; b > 0; b >>= 1 {
		if b&1 != 0 {
			p ^= a
		}
		carry := a & 0x80
		a <<= 1
		if carry != 0 {
			a ^= 0x1D
		}
	}
	return p
}

// remainder is the Reed-Solomon error correction for one block.
func remainder(data []byte) []byte {
	gen := make([]byte, eccWords) // the leading 1 is implied
	gen[eccWords-1] = 1
	root := byte(1)
	for range eccWords {
		for j := range gen {
			gen[j] = gfMul(gen[j], root)
			if j+1 < len(gen) {
				gen[j] ^= gen[j+1]
			}
		}
		root = gfMul(root, 2)
	}
	rem := make([]byte, eccWords)
	for _, d := range data {
		factor := d ^ rem[0]
		copy(rem, rem[1:])
		rem[eccWords-1] = 0
		for j := range rem {
			rem[j] ^= gfMul(gen[j], factor)
		}
	}
	return rem
}

func draw(words []byte, mask int) *Code {
	var c, fixed Code
	set := func(x, y int, dark bool) { c[y][x], fixed[y][x] = dark, true }

	for i := range Size { // timing lines; the finders overwrite their ends
		set(6, i, i%2 == 0)
		set(i, 6, i%2 == 0)
	}
	for _, f := range [][2]int{{3, 3}, {Size - 4, 3}, {3, Size - 4}} {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := f[0]+dx, f[1]+dy
				if x < 0 || y < 0 || x >= Size || y >= Size {
					continue
				}
				d := max(abs(dx), abs(dy))
				set(x, y, d != 2 && d != 4)
			}
		}
	}
	for dy := -2; dy <= 2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			set(26+dx, 26+dy, max(abs(dx), abs(dy)) != 1)
		}
	}
	drawFormat(set, mask)

	i := 0
	for right := Size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for v := range Size {
			y := v
			if (right+1)&2 == 0 {
				y = Size - 1 - v
			}
			for _, x := range [2]int{right, right - 1} {
				if fixed[y][x] {
					continue
				}
				dark := i < len(words)*8 && words[i/8]>>(7-i%8)&1 != 0
				i++
				c[y][x] = dark != masked(mask, x, y)
			}
		}
	}
	return &c
}

func drawFormat(set func(x, y int, dark bool), mask int) {
	data := mask // level M is 00, so the five bits are just the mask
	rem := data
	for range 10 {
		rem = rem<<1 ^ (rem>>9)*0x537
	}
	bits := (data<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return bits>>i&1 != 0 }

	for i := range 6 {
		set(8, i, bit(i))
	}
	set(8, 7, bit(6))
	set(8, 8, bit(7))
	set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		set(14-i, 8, bit(i))
	}
	for i := range 8 {
		set(Size-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		set(8, Size-15+i, bit(i))
	}
	set(8, Size-8, true)
}

func masked(mask, x, y int) bool {
	switch mask {
	case 0:
		return (x+y)%2 == 0
	case 1:
		return y%2 == 0
	case 2:
		return x%3 == 0
	case 3:
		return (x+y)%3 == 0
	case 4:
		return (x/3+y/2)%2 == 0
	case 5:
		return x*y%2+x*y%3 == 0
	case 6:
		return (x*y%2+x*y%3)%2 == 0
	default:
		return ((x+y)%2+x*y%3)%2 == 0
	}
}

// penalty scores how hard the code is to scan, by the rules of the standard.
func (c *Code) penalty() int {
	score, dark := 0, 0
	at := func(line, i int, column bool) bool {
		if column {
			return c[i][line]
		}
		return c[line][i]
	}
	finder := [2][11]bool{
		{true, false, true, true, true, false, true, false, false, false, false},
		{false, false, false, false, true, false, true, true, true, false, true},
	}
	for _, column := range [2]bool{false, true} {
		for line := range Size {
			run := 0
			for i := range Size {
				if i > 0 && at(line, i, column) == at(line, i-1, column) {
					run++
				} else {
					run = 1
				}
				if run == 5 {
					score += 3
				} else if run > 5 {
					score++
				}
				for _, pattern := range finder {
					match := i+len(pattern) <= Size
					for j := 0; match && j < len(pattern); j++ {
						match = at(line, i+j, column) == pattern[j]
					}
					if match {
						score += 40
					}
				}
			}
		}
	}
	for y := range Size {
		for x := range Size {
			if c[y][x] {
				dark++
			}
			if x > 0 && y > 0 && c[y][x] == c[y-1][x] && c[y][x] == c[y][x-1] && c[y][x] == c[y-1][x-1] {
				score += 3
			}
		}
	}
	return score + abs(dark*20-Size*Size*10)/(Size*Size)*10
}

func abs(n int) int { return max(n, -n) }
