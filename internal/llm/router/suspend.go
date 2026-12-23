package router

import (
	"context"
	"errors"
	"fmt"

	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/ingest"
)

// ErrSuspended is a call refused because it runs for a suspended household:
// no LLM call runs for one (ADR-00062). It is returned before any provider is
// built or called.
var ErrSuspended = errors.New("this household is suspended, so no LLM call runs for it")

// Suspensions says whether a household is suspended. *household.Store
// satisfies it.
type Suspensions interface {
	IsSuspended(ctx context.Context, householdID int64) (bool, error)
}

// RefuseSuspended returns p refusing every call made for a suspended household
// with ErrSuspended, before p is called. The household is the one on the call's
// context (household.FromContext), the same one a call is recorded against; a
// call with none is passed on. Suspension is read on every call, so lifting it
// takes effect on the next. Availability is p's own. A nil p stays nil, so a
// deployment with no LLM has none.
func RefuseSuspended(p ingest.Provider, s Suspensions) ingest.Provider {
	if p == nil {
		return nil
	}
	return refusing{p: p, s: s}
}

// RefuseSuspendedClassifier is RefuseSuspended for a complete.Classifier.
func RefuseSuspendedClassifier(c complete.Classifier, s Suspensions) complete.Classifier {
	return refusingClassifier{c: c, gate: refusing{s: s}}
}

type refusingClassifier struct {
	c    complete.Classifier
	gate refusing
}

func (r refusingClassifier) ClassifyIngredients(ctx context.Context, req complete.Request) (complete.Answer, error) {
	if err := r.gate.refuse(ctx); err != nil {
		return complete.Answer{}, err
	}
	return r.c.ClassifyIngredients(ctx, req)
}

type refusing struct {
	p ingest.Provider
	s Suspensions
}

var (
	_ ingest.Provider     = refusing{}
	_ ingest.Availability = refusing{}
)

// refuse returns ErrSuspended when the context's household is
// suspended, and the read's error when suspension cannot be read.
func (r refusing) refuse(ctx context.Context) error {
	h, ok := household.FromContext(ctx)
	if !ok {
		return nil
	}
	suspended, err := r.s.IsSuspended(ctx, h.ID)
	if err != nil {
		return fmt.Errorf("read whether household %d may call the LLM: %w", h.ID, err)
	}
	if suspended {
		// Unwrapped: the review screen shows a failed LLM step's message, and
		// the household's id is no use to the person reading it.
		return ErrSuspended
	}
	return nil
}

func (r refusing) Structure(ctx context.Context, req ingest.Request) (ingest.Structured, error) {
	if err := r.refuse(ctx); err != nil {
		return ingest.Structured{}, err
	}
	return r.p.Structure(ctx, req)
}

func (r refusing) Transcribe(ctx context.Context, req ingest.TranscribeRequest) (string, error) {
	if err := r.refuse(ctx); err != nil {
		return "", err
	}
	return r.p.Transcribe(ctx, req)
}

// Available is the wrapped provider's answer, or true for one that does not
// report it. A suspended household is refused at the call, not reported here,
// so the refusal reaches the person instead of the LLM quietly being off.
func (r refusing) Available(ctx context.Context, task ingest.Task) bool {
	if a, ok := r.p.(ingest.Availability); ok {
		return a.Available(ctx, task)
	}
	return true
}
