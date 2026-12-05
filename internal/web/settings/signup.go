package settings

import (
	"context"

	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
)

// SignupSection is the Households part of the page (ADR-00060): one switch,
// off unless the operator turns it on, that lets a signed-in person in no
// household start one from a shared recipe link. Wiring registers it on
// Integrations.Sections.
func SignupSection() Section {
	return Section{
		Integration: apihouseholds.SignupIntegration,
		Title:       "Households",
		Fields: []PlainField{{
			Name:   apihouseholds.SignupField,
			Label:  "Sign-up from shared recipes",
			Hint:   "Lets a signed-in person with no household start one from a shared recipe link. Households already made are not affected when this is turned off.",
			Select: true,
		}},
		Choices: func(context.Context) map[string]Choices {
			return map[string]Choices{apihouseholds.SignupField: {Options: []Choice{
				{Value: "", Label: "Off"},
				{Value: apihouseholds.SignupOn, Label: "On"},
			}}}
		},
		Validate: func(_ context.Context, values map[string]string, _ map[string]bool) string {
			if v := values[apihouseholds.SignupField]; v != "" && v != apihouseholds.SignupOn {
				return "Sign-up from shared recipes is either off or on."
			}
			return ""
		},
	}
}
