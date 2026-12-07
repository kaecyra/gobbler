// Command seed sets up and changes what the suspension e2e spec opens
// (ADR-00062). It is test tooling (ADR-00013): it goes through the real store
// and household packages.
//
// "seed <data-dir> seed" gives the dev household a recipe with a live share
// link and suspends the household. "suspend" and "unsuspend" set or lift the
// dev household's suspension in a database a server is running on, as the
// operator's page would.
package main

import (
	"fmt"
	"os"

	"github.com/kaecyra/gobbler/e2e/seedutil"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/store"
)

// token is fixed so the spec can name it; a share token is 22 characters.
const token = "E2ESuspendedLinkToken1"

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: seed <data-dir> seed|suspend|unsuspend")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func run(dir, action string) error {
	ctx, d, closeDB, err := seedutil.Open(dir)
	if err != nil {
		return err
	}
	defer closeDB()
	h, ok := household.FromContext(ctx)
	if !ok {
		return fmt.Errorf("seedutil left no household on the context")
	}
	hs := household.New(d)
	switch action {
	case "seed":
		rs := store.New(d)
		id, err := rs.Create(ctx, recipe.Recipe{
			Name:       "Suspended household toast",
			Components: []recipe.Component{{Steps: []recipe.Step{{ID: "toast", Text: "Toast the bread."}}}},
		})
		if err != nil {
			return err
		}
		if _, err := rs.MakeShareLink(ctx, id, token); err != nil {
			return err
		}
		return hs.Suspend(ctx, h.ID)
	case "suspend":
		return hs.Suspend(ctx, h.ID)
	case "unsuspend":
		return hs.Unsuspend(ctx, h.ID)
	default:
		return fmt.Errorf("unknown action %q", action)
	}
}
