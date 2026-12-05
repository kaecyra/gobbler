// Package randcode draws short random codes from the base62 alphabet with a
// caller-chosen length: an invitation's eight-character code (ADR-00028) and a
// share link's 22-character token (ADR-00060). The source is the caller's, so
// production passes crypto/rand.Reader and a test passes fixed bytes.
package randcode

import (
	"fmt"
	"io"
	"strings"
)

const (
	// Alphabet is the 62 characters a code is drawn from.
	Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	// byteLimit is the largest multiple of len(Alphabet) a byte can hold. A
	// byte at or above it is discarded, so byte % 62 favours no character.
	byteLimit = 256 - 256%len(Alphabet)
)

// New draws a code of n characters from src, uniformly, by rejection
// sampling. For an unbiased code src must be a cryptographically secure
// source. n must be positive.
func New(src io.Reader, n int) (string, error) {
	if n <= 0 {
		return "", fmt.Errorf("draw a code of %d characters: length must be positive", n)
	}
	out := make([]byte, 0, n)
	buf := make([]byte, n)
	for len(out) < n {
		if _, err := io.ReadFull(src, buf); err != nil {
			return "", fmt.Errorf("draw a code of %d characters: %w", n, err)
		}
		for _, b := range buf {
			if int(b) < byteLimit && len(out) < n {
				out = append(out, Alphabet[int(b)%len(Alphabet)])
			}
		}
	}
	return string(out), nil
}

// Valid reports whether s is n characters, all from Alphabet. It says nothing
// about whether anything has that code.
func Valid(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(Alphabet, s[i]) < 0 {
			return false
		}
	}
	return true
}
