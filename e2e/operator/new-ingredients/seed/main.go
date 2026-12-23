// Command seed fills a fresh data directory for the new ingredients e2e spec
// (ADR-00064): the dev household's recipe over ingredients that arrived in it,
// judged as the LLM would have, so that each kind of outcome is on the
// operator's page. It prints their ids as JSON. It is test tooling
// (ADR-00013): it goes through the real catalog and recipe stores. Usage: seed
// <data-dir>.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/kaecyra/gobbler/e2e/seedutil"
	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/quantity"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/store"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: seed <data-dir>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

// paprikaFood and fishSauceFood are foods of the shipped extract.
const (
	paprikaFood   = 171329
	fishSauceFood = 174531
)

func run(dir string) error {
	dev, d, closeDB, err := seedutil.Open(dir)
	if err != nil {
		return err
	}
	defer closeDB()
	c, rec := catalog.New(d), store.New(d)
	rec.RegisterMergeHooks(c)

	central := household.WithoutHousehold(dev)
	known := func(name string) int64 {
		in, ok, merr := c.MatchIngredient(central, name)
		if merr != nil || !ok {
			err = fmt.Errorf("the seed has no %q: %w", name, merr)
		}
		return in.ID
	}
	paprika, fish := 0.46, 1.217
	arrived := []struct {
		name    string
		guess   catalog.Guess
		density *float64
	}{
		{"roma tomato", catalog.Guess{SameAs: known("tomato"), Aisle: "produce", AisleSure: true, Plain: true, PlainSure: true}, nil},
		{"hot smoked paprika", catalog.Guess{Aisle: "spices & seasonings", AisleSure: true, FoodID: paprikaFood, SameSure: true, Plain: true, PlainSure: true}, &paprika},
		{"rosa's red sauce", catalog.Guess{Aisle: "condiments & sauces", AisleSure: true, FoodSure: true, SameSure: true, PlainSure: true}, nil},
		{"golden mountain sauce", catalog.Guess{Aisle: "condiments & sauces", AisleSure: true, FoodID: fishSauceFood, FoodSure: true, SameSure: true, Plain: true, PlainSure: true}, &fish},
		{"gochujang", catalog.Guess{Aisle: "condiments & sauces", AisleSure: true, FoodSure: true, SameSure: true, Plain: true, PlainSure: true}, nil},
		{"freshly cracked black pepper", catalog.Guess{SameAs: known("black pepper"), SameSure: true}, nil},
	}
	if err != nil {
		return err
	}
	ids := map[string]int64{}
	comp := recipe.Component{Steps: []recipe.Step{{ID: "mix", Text: "Mix."}}}
	var queued []catalog.Queued
	for _, a := range arrived {
		in, err := c.CreateIngredient(dev, catalog.Ingredient{Name: a.name, Aisle: catalog.Uncategorised})
		if err != nil {
			return err
		}
		ids[a.name] = in.ID
		queued = append(queued, catalog.Queued{ID: in.ID, Name: a.name})
		comp.Lines = append(comp.Lines, recipe.IngredientLine{Ingredient: recipe.IngredientID(in.ID), Rule: quantity.RuleLinear, Raw: a.name})
	}
	id, err := rec.Create(dev, recipe.Recipe{Name: "E2E Arrivals", Components: []recipe.Component{comp}})
	if err != nil {
		return fmt.Errorf("create the recipe: %w", err)
	}
	ids["recipe"] = id
	for i, a := range arrived {
		if _, err := c.CompleteIngredient(context.WithoutCancel(central), queued[i], a.guess, a.density); err != nil {
			return fmt.Errorf("complete %q: %w", a.name, err)
		}
	}
	return json.NewEncoder(os.Stdout).Encode(ids)
}
