// Command seed fills a fresh data directory with what the shared-page e2e spec
// opens: a recipe of the dev household with a private note, a made-it entry, a
// rating and an older revision, a maker with a display name, and three links to
// it, one live, one revoked and one expired. It prints the recipe id, the three
// tokens and the live link's expiry as JSON. It is test tooling (ADR-00013): it
// goes through the real store and profile packages. With "signup" after the
// directory it also turns on the operator's sign-up-from-shared-recipes setting
// (ADR-00060). Usage: seed <data-dir> [signup].
package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/kaecyra/gobbler/e2e/seedutil"
	"github.com/kaecyra/gobbler/internal/auth"
	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/profile"
	"github.com/kaecyra/gobbler/internal/quantity"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/settings"
	"github.com/kaecyra/gobbler/internal/store"
)

// The tokens are fixed so the spec can name them; each is 22 characters.
const (
	liveToken    = "E2ESharedLiveToken0001"
	revokedToken = "E2ESharedRevokedToken1"
	expiredToken = "E2ESharedExpiredToken1"
)

func main() {
	signup := len(os.Args) == 3 && os.Args[2] == "signup"
	if len(os.Args) != 2 && !signup {
		fmt.Fprintln(os.Stderr, "usage: seed <data-dir> [signup]")
		os.Exit(2)
	}
	if err := run(os.Args[1], signup); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func run(dir string, signup bool) error {
	ctx, d, closeDB, err := seedutil.Open(dir)
	if err != nil {
		return err
	}
	defer closeDB()

	if signup {
		values, err := settings.New(d, nil)
		if err != nil {
			return err
		}
		field := settings.Field{Integration: household.SignupIntegration, Name: household.SignupField}
		if err := values.SetValue(ctx, field, household.SignupOn); err != nil {
			return fmt.Errorf("turn sign-up from shared recipes on: %w", err)
		}
	}

	ps := profile.New(d)
	if _, err := ps.Ensure(ctx, auth.DevEmail); err != nil {
		return err
	}
	if err := ps.Rename(ctx, auth.DevEmail, "Sam Rivera"); err != nil {
		return err
	}

	cat := catalog.New(d)
	onion, ok, err := cat.MatchIngredient(ctx, "onion")
	if err != nil {
		return fmt.Errorf("find the central onion: %w", err)
	}
	if !ok || !onion.Central {
		return fmt.Errorf("the central catalog has no onion (found %v)", ok)
	}
	fruit, err := cat.CreateIngredient(ctx, catalog.Ingredient{Name: "e2e sender fruit", Aisle: "produce"})
	if err != nil {
		return err
	}

	r := recipe.Recipe{
		Name:        "Red wine braised short ribs",
		Description: "e2e older description that only a revision holds",
		Rating:      ptr(5),
		VideoID:     "dQw4w9WgXcQ",
		Servings:    exact("4"),
		Components: []recipe.Component{{
			Lines: []recipe.IngredientLine{
				line("2", onion.ID, "2 onions"),
				line("4", fruit.ID, "4 e2e sender fruit"),
			},
			Steps: []recipe.Step{{ID: "brown", Text: "Brown the ribs.", Title: "Brown the ribs"}, {ID: "braise", Text: "Braise for three hours.", Title: "Braise", DependsOn: []recipe.StepID{"brown"}}},
		}},
		AuthorNotes: []recipe.AuthorNote{{Text: "**Wine:** any dry red you would drink works."}},
	}
	rs := store.New(d)
	id, err := rs.CreateWithSnapshots(ctx, r, store.SnapshotInput{Kind: store.SnapshotText, Content: []byte("2 onions\n4 e2e sender fruit\nBrown the ribs.")})
	if err != nil {
		return err
	}
	if _, err := rs.AddNote(ctx, id, "e2e household private note", true); err != nil {
		return err
	}
	if _, err := rs.AddMadeIt(ctx, id, store.MadeIt{Comment: "e2e household private made comment"}); err != nil {
		return err
	}
	r.Description = "A slow oven braise with a sharp gremolata."
	if err := rs.Update(ctx, id, r); err != nil {
		return err
	}

	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8DwHwAFAAH/iZk9HQAAAABJRU5ErkJggg==")
	if err != nil {
		return err
	}
	if err := rs.SaveThumbnail(ctx, "dQw4w9WgXcQ", png, "image/png"); err != nil {
		return err
	}
	live, err := rs.MakeShareLink(ctx, id, liveToken)
	if err != nil {
		return err
	}
	revoked, err := rs.MakeShareLink(ctx, id, revokedToken)
	if err != nil {
		return err
	}
	if err := rs.RevokeShareLink(ctx, revoked.ID); err != nil {
		return err
	}
	if _, err := rs.MakeShareLink(ctx, id, expiredToken); err != nil {
		return err
	}
	if _, err := d.ExecContext(ctx, `UPDATE share_links SET expires_at = ? WHERE token = ?`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), expiredToken); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"recipe": id, "token": liveToken, "revoked": revokedToken, "expired": expiredToken,
		"expires": live.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

func exact(s string) quantity.Quantity {
	n, err := quantity.ParseRat(s)
	if err != nil {
		panic(err)
	}
	return quantity.Exact(n)
}

func line(qty string, ingredient int64, raw string) recipe.IngredientLine {
	return recipe.IngredientLine{
		Amount: quantity.Amount{Qty: exact(qty)}, Ingredient: recipe.IngredientID(ingredient),
		Rule: quantity.RuleLinear, Raw: raw,
	}
}

func ptr[T any](v T) *T { return &v }
