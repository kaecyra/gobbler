package llmtest

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/catalog/usda"
)

// ClassifierFactory is Factory for the provider's complete.Classifier.
type ClassifierFactory func(t *testing.T, env Env) complete.Classifier

// classified is a well-formed answer and what it must decode to.
const classified = `{"ingredients":[{"name":"gochujang","aisle":"condiments & sauces","aisle_sure":true,"food":"none","food_sure":true,` +
	`"same_as":"none","same_as_sure":true,"plain_grocery":true,"plain_grocery_sure":false}]}`

// RunClassifyContract runs the suite for complete.Classifier (ADR-00064)
// against providers built by newProvider, over a fake backend that follows
// env.Scenario. The suite checks that a well-formed answer comes back as it was
// given; that prose, an unknown field, a timeout, a cancellation and an
// unavailable backend are errors with no answer; and that every call logs the
// keys RunContract requires with the API key nowhere.
func RunClassifyContract(t *testing.T, newProvider ClassifierFactory) {
	t.Helper()
	respond := func(payload string) Scenario {
		return Scenario{Behavior: Respond, Payload: []byte(payload), Input: fixtureInputTokens, Output: fixtureOutputTokens}
	}
	t.Run("classify valid response", func(t *testing.T) {
		got, err := invokeClassify(context.Background(), t, newProvider, respond(classified), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		want := complete.Answer{Ingredients: []complete.Judgement{{
			Name: "gochujang", Aisle: "condiments & sauces", AisleSure: true, Food: complete.None, FoodSure: true,
			SameAs: complete.None, SameAsSure: true, PlainGrocery: true,
		}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("= %+v, want %+v", got, want)
		}
	})
	for name, payload := range map[string]string{
		"prose":         "It goes with the sauces.",
		"unknown field": `{"ingredients":[{"name":"gochujang","density":1.2}]}`,
	} {
		t.Run("classify "+name, func(t *testing.T) {
			if got, err := invokeClassify(context.Background(), t, newProvider, respond(payload), time.Minute); err == nil || got.Ingredients != nil {
				t.Errorf("= %+v, %v, want an error and no answer", got, err)
			}
		})
	}
	t.Run("classify timeout", func(t *testing.T) {
		if _, err := invokeClassify(context.Background(), t, newProvider, Scenario{Behavior: Hang}, callTimeout); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("= %v, want context.DeadlineExceeded", err)
		}
	})
	t.Run("classify caller cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(callTimeout, cancel)
		defer cancel()
		if _, err := invokeClassify(ctx, t, newProvider, Scenario{Behavior: Hang}, time.Minute); !errors.Is(err, context.Canceled) {
			t.Errorf("= %v, want context.Canceled", err)
		}
	})
	t.Run("classify backend unavailable", func(t *testing.T) {
		_, err := invokeClassify(context.Background(), t, newProvider, Scenario{Behavior: Unavailable}, time.Minute)
		if err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			t.Errorf("= %v, want a backend error", err)
		}
	})
}

// invokeClassify makes one call and runs the log and key checks every call
// owes.
func invokeClassify(ctx context.Context, t *testing.T, newProvider ClassifierFactory, sc Scenario, timeout time.Duration) (complete.Answer, error) {
	t.Helper()
	logs := newCapture()
	p := newProvider(t, Env{Scenario: sc, Timeout: timeout, Logger: slog.New(logs), APIKey: SentinelAPIKey})
	start := time.Now()
	got, err := p.ClassifyIngredients(ctx, complete.Request{
		Aisles: []string{"condiments & sauces"}, Existing: []string{"soy sauce"},
		Items: []complete.Item{{Name: "gochujang", Foods: []usda.Food{{ID: 7, Description: "Sauce, chili"}}}},
	})
	if elapsed := time.Since(start); elapsed > returnBound {
		t.Errorf("call took %s: the provider ignores its context or its timeout", elapsed)
	}
	if err != nil && strings.Contains(err.Error(), SentinelAPIKey) {
		t.Errorf("the API key appears in the error text: %v", err)
	}
	checkLogs(t, logs.records(), sc, err)
	return got, err
}
