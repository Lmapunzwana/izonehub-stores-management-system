// Package ids generates identifiers and secrets.
package ids

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"math/big"
)

// NewUUID returns a random (v4) UUID string.
func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// Token returns n random bytes as unpadded base64url.
func Token(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// Digits returns n random decimal digits (uniform).
func Digits(n int) string {
	out := make([]byte, n)
	ten := big.NewInt(10)
	for i := range out {
		v, err := rand.Int(rand.Reader, ten)
		if err != nil {
			panic(err)
		}
		out[i] = byte('0' + v.Int64())
	}
	return string(out)
}
