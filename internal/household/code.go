package household

import (
	"errors"
	"fmt"
	"io"

	"github.com/kaecyra/gobbler/internal/randcode"
)

// An invitation's code is its only identifier outside the database
// (ADR-00028): CodeLength base62 characters, drawn uniformly from a
// cryptographically secure source (internal/randcode).
const (
	CodeLength = 8
	// codeDraws bounds how many fresh codes Invite tries when each collides
	// with an existing one. At 47 bits a single collision is already
	// improbable; running out means the random source is broken.
	codeDraws = 5
)

// errCodeTaken marks an insert that collided with an existing code.
var errCodeTaken = errors.New("invitation code already in use")

// ValidCode reports whether s has the shape of an invitation code. It says
// nothing about whether an invitation has that code.
func ValidCode(s string) bool { return randcode.Valid(s, CodeLength) }

// newCode draws a code from src by rejection sampling.
func newCode(src io.Reader) (string, error) {
	code, err := randcode.New(src, CodeLength)
	if err != nil {
		return "", fmt.Errorf("draw invitation code: %w", err)
	}
	return code, nil
}
