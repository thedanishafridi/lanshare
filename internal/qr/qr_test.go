package qr

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// The data and error words of a published version 1-M example ("HELLO WORLD") do not apply
// to this size, so the check is the property the code relies on: data followed by its
// remainder is divisible by the generator, i.e. zero at every one of its roots.
func TestRemainderIsAValidCodeword(t *testing.T) {
	block := dataCodewords("http://192.168.1.20:50123/#q83vEjRWeJCrze8SNFZ4kA")[:blockWords]
	word := append(bytes.Clone(block), remainder(block)...)
	root := byte(1)
	for i := range eccWords {
		var sum byte
		for _, w := range word {
			sum = gfMul(sum, root) ^ w
		}
		if sum != 0 {
			t.Fatalf("syndrome %d = %d, want 0", i, sum)
		}
		root = gfMul(root, 2)
	}
}

func TestEncodeLimitsLength(t *testing.T) {
	if _, err := Encode(strings.Repeat("a", MaxBytes)); err != nil {
		t.Fatalf("longest text: %v", err)
	}
	if _, err := Encode(strings.Repeat("a", MaxBytes+1)); !errors.Is(err, ErrTooLong) {
		t.Fatalf("err = %v, want ErrTooLong", err)
	}
}

// Recorded from npm's qrcode-terminal encoder (version 4, level M) for the same text and the
// mask this package picks, so the drawing is checked against another implementation.
func TestEncodeMatchesAnotherEncoder(t *testing.T) {
	c, err := Encode(goldenText)
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for y := range Size {
		for x := range Size {
			if c[y][x] {
				got.WriteByte('#')
			} else {
				got.WriteByte('.')
			}
		}
		got.WriteByte('\n')
	}
	if got.String() != strings.TrimPrefix(golden, "\n") {
		t.Fatalf("modules differ:\n%s", got.String())
	}
}
