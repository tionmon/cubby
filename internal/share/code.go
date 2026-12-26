package share

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

// Crockford Base32 alphabet: excludes I, L, O, U to eliminate visual ambiguity.
const CrockfordAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var codeReplacer = strings.NewReplacer(
	"-", "",
	" ", "",
	"\t", "",
	"\r", "",
	"\n", "",
	"I", "1",
	"L", "1",
	"O", "0",
)

// NewCode generates an unbiased random Crockford Base32 string of length n using rejection sampling.
func NewCode(n int) string {
	if n <= 0 {
		n = 6
	}
	out := make([]byte, n)
	buf := make([]byte, n*2)
	filled := 0
	for filled < n {
		_, _ = rand.Read(buf)
		for _, b := range buf {
			// 224 = 7 * 32: uniform distribution across [0, 31] without modulo bias.
			if b >= 224 {
				continue
			}
			out[filled] = CrockfordAlphabet[b&31]
			filled++
			if filled == n {
				break
			}
		}
	}
	return string(out)
}

// NormalizeCode strips separators, uppercases, and corrects I/L->1 and O->0.
func NormalizeCode(in string) string {
	return codeReplacer.Replace(strings.ToUpper(strings.TrimSpace(in)))
}

// FormatCode displays 6-char codes as ABC-DEF and 8-char codes as ABCD-EFGH.
func FormatCode(clean string) string {
	c := NormalizeCode(clean)
	switch len(c) {
	case 6:
		return c[:3] + "-" + c[3:]
	case 8:
		return c[:4] + "-" + c[4:]
	default:
		return c
	}
}

// NewToken generates a 128-bit random URL-safe hex token.
func NewToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
