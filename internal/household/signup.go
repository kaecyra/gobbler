package household

import (
	"context"
	"errors"
	"fmt"

	"github.com/kaecyra/gobbler/internal/settings"
)

// ErrSignupClosed is returned when a household is created from a shared page
// while the operator's sign-up setting is off (ADR-00060).
var ErrSignupClosed = errors.New("signing up from a shared recipe is not turned on")

// The operator setting that lets a signed-in person in no household start one
// from a shared recipe page (ADR-00060). It is a plain value in the settings
// store (ADR-00057), off unless it is SignupOn.
const (
	SignupIntegration = "households"
	SignupField       = "signup_from_shares"
	SignupOn          = "on"
)

// SignupSetting is the settings field of the sign-up setting.
var SignupSetting = settings.Field{Integration: SignupIntegration, Name: SignupField}

// SettingValues reads plain settings. *settings.Store satisfies it.
type SettingValues interface {
	Value(ctx context.Context, f settings.Field) (string, error)
}

// SignupEnabled reports whether the operator has turned sign-up from shared
// recipes on. A setting never saved is off; a read that failed is an error,
// not an answer.
func SignupEnabled(ctx context.Context, v SettingValues) (bool, error) {
	if v == nil {
		return false, nil
	}
	got, err := v.Value(ctx, SignupSetting)
	if errors.Is(err, settings.ErrUnset) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the sign-up setting: %w", err)
	}
	return got == SignupOn, nil
}
