package router_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/ingest"
	"github.com/kaecyra/gobbler/internal/llm"
	"github.com/kaecyra/gobbler/internal/llm/claude"
	"github.com/kaecyra/gobbler/internal/llm/router"
)

// ADR-00062: no LLM call runs for a suspended household. The refusal comes
// before the provider is built or called, and lifting the suspension lets the
// next call through.
func TestNoLLMCallRunsForASuspendedHousehold(t *testing.T) {
	s, d := openStore(t, testKey)
	api := fakeClaude(t)
	rt := router.New(s, slog.New(slog.DiscardHandler), router.WithClaudeOptions(claude.WithBaseURL(api.srv.URL)))
	setSecret(t, s, llm.FieldAnthropicKey, claudeKey)
	setValue(t, s, llm.FieldTextProvider, llm.ProviderClaude)
	setValue(t, s, llm.FieldTextModel, claudeModel)
	setValue(t, s, llm.FieldVisionProvider, llm.ProviderClaude)
	setValue(t, s, llm.FieldVisionModel, claudeModel)

	hs := household.New(d)
	bg := context.Background()
	h, err := hs.Create(bg, "Smiths", "ann@example.com")
	if err != nil {
		t.Fatal(err)
	}
	p := router.RefuseSuspended(rt, hs)
	ctx := household.WithContext(bg, h)
	if err := hs.Suspend(bg, h.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := p.Structure(ctx, ingest.Request{Text: "Toast"}); !errors.Is(err, router.ErrSuspended) {
		t.Errorf("Structure = %v, want ErrSuspended", err)
	}
	if _, err := p.Transcribe(ctx, ingest.TranscribeRequest{Image: photo.Image, ImageMIME: "image/png"}); !errors.Is(err, router.ErrSuspended) {
		t.Errorf("Transcribe = %v, want ErrSuspended", err)
	}
	if _, err := router.RefuseSuspendedClassifier(rt, hs).ClassifyIngredients(ctx, complete.Request{}); !errors.Is(err, router.ErrSuspended) {
		t.Errorf("ClassifyIngredients = %v, want ErrSuspended", err)
	}
	if n := api.count(); n != 0 {
		t.Fatalf("the provider was called %d times for a suspended household, want 0", n)
	}
	// Availability is the provider's own: the refusal is made at the call, so
	// it reaches the person instead of the LLM quietly being off.
	if a, ok := p.(ingest.Availability); !ok || !a.Available(ctx, ingest.TaskText) {
		t.Errorf("the wrapped router reports the text task unavailable")
	}

	if err := hs.Unsuspend(bg, h.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Structure(ctx, ingest.Request{Text: "Toast"}); err != nil {
		t.Fatalf("Structure after unsuspending: %v", err)
	}
	if n := api.count(); n != 1 {
		t.Errorf("after unsuspending the provider was called %d times, want 1", n)
	}
}

// A call with no household on its context is passed on; one whose household's
// suspension cannot be read fails rather than calling the provider.
func TestRefuseSuspendedWithoutAHouseholdAndWithAFailedRead(t *testing.T) {
	s, d := openStore(t, testKey)
	api := fakeClaude(t)
	rt := router.New(s, slog.New(slog.DiscardHandler), router.WithClaudeOptions(claude.WithBaseURL(api.srv.URL)))
	setSecret(t, s, llm.FieldAnthropicKey, claudeKey)
	setValue(t, s, llm.FieldTextProvider, llm.ProviderClaude)
	setValue(t, s, llm.FieldTextModel, claudeModel)
	p := router.RefuseSuspended(rt, household.New(d))

	if _, err := p.Structure(context.Background(), ingest.Request{Text: "Toast"}); err != nil {
		t.Fatalf("Structure with no household: %v", err)
	}
	gone := household.WithContext(context.Background(), household.Household{ID: 404})
	_, err := p.Structure(gone, ingest.Request{Text: "Toast"})
	if err == nil || errors.Is(err, router.ErrSuspended) || !errors.Is(err, household.ErrNotFound) {
		t.Errorf("Structure for a household that cannot be read = %v, want its read error", err)
	}
	if n := api.count(); n != 1 {
		t.Errorf("provider calls = %d, want 1 (only the call with no household)", n)
	}
}

func TestRefuseSuspendedKeepsANilProviderNil(t *testing.T) {
	if p := router.RefuseSuspended(nil, nil); p != nil {
		t.Errorf("RefuseSuspended(nil) = %v, want nil", p)
	}
}
