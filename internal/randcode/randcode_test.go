package randcode

import (
	"bytes"
	"crypto/rand"
	"strings"
	"testing"
)

// Generated codes are n characters from the base62 alphabet (ADR-00028,
// ADR-00060), for each length in use.
func TestNewIsNBase62Characters(t *testing.T) {
	for _, n := range []int{8, 22} {
		seen := map[byte]bool{}
		for range 2000 {
			code, err := New(rand.Reader, n)
			if err != nil {
				t.Fatal(err)
			}
			if len(code) != n || !Valid(code, n) {
				t.Fatalf("code %q is not %d base62 characters", code, n)
			}
			for i := 0; i < len(code); i++ {
				if !strings.ContainsRune(Alphabet, rune(code[i])) {
					t.Fatalf("code %q has %q, outside the alphabet", code, code[i])
				}
				seen[code[i]] = true
			}
		}
		// 16000 uniform draws miss a given character with odds near e^-258.
		if len(seen) != len(Alphabet) {
			t.Errorf("n=%d: 2000 codes used %d of the %d characters", n, len(seen), len(Alphabet))
		}
	}
}

// A byte at or above 248 would make the first eight characters likelier than
// the rest, so it is thrown away and another byte drawn.
func TestNewDiscardsBytesThatWouldBiasIt(t *testing.T) {
	// The source is read eight bytes at a time; nothing after 35 is used.
	src := []byte{248, 255, 0, 61, 62, 247, 9, 10, 36, 250, 35, 100, 1, 2, 3, 4}
	got, err := New(bytes.NewReader(src), 8)
	if err != nil {
		t.Fatal(err)
	}
	// 0→'0', 61→'z', 62→'0', 247→'z' (247%62=61), 9→'9', 10→'A', 36→'a', 35→'Z'.
	if want := "0z0z9AaZ"; got != want {
		t.Errorf("New = %q, want %q", got, want)
	}
}

func TestNewFailsWhenTheSourceDoes(t *testing.T) {
	if _, err := New(bytes.NewReader([]byte{1, 2, 3}), 8); err == nil {
		t.Error("New from a source that ran dry succeeded")
	}
}

func TestNewRefusesANonPositiveLength(t *testing.T) {
	for _, n := range []int{0, -1} {
		if _, err := New(rand.Reader, n); err == nil {
			t.Errorf("New(n=%d) succeeded", n)
		}
	}
}

func TestValid(t *testing.T) {
	for _, c := range []struct {
		s    string
		n    int
		want bool
	}{
		{"aZ09bY18", 8, true},
		{"00000000", 8, true},
		{"aZ09bY1", 8, false},
		{"aZ09bY18x", 8, false},
		{"aZ09-Y18", 8, false},
		{"aZ09bY1é", 8, false},
		{"", 8, false},
		{strings.Repeat("a", 22), 22, true},
		{strings.Repeat("a", 22), 8, false},
	} {
		if got := Valid(c.s, c.n); got != c.want {
			t.Errorf("Valid(%q, %d) = %v, want %v", c.s, c.n, got, c.want)
		}
	}
}
