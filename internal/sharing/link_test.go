package sharing

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kaecyra/gobbler/internal/randcode"
	"github.com/kaecyra/gobbler/internal/store"
)

// fakeLinks is a LinkStore with a fixed set of taken tokens.
type fakeLinks struct {
	taken map[string]bool
	tried []string
}

func (f *fakeLinks) MakeShareLink(_ context.Context, id int64, token string) (store.ShareLink, error) {
	f.tried = append(f.tried, token)
	if f.taken[token] {
		return store.ShareLink{}, store.ErrShareTokenTaken
	}
	return store.ShareLink{ID: 1, RecipeID: id, Token: token}, nil
}
func (f *fakeLinks) ShareLinks(context.Context, int64) ([]store.ShareLink, error) { return nil, nil }
func (f *fakeLinks) RevokeShareLink(context.Context, int64) error                 { return nil }
func (f *fakeLinks) ResolveShareLink(context.Context, string) (store.SharedRecipe, error) {
	return store.SharedRecipe{}, store.ErrNotFound
}

func sequence(tokens ...string) TokenSource {
	i := 0
	return func() (string, error) {
		if i == len(tokens) {
			return "", errors.New("source exhausted")
		}
		i++
		return tokens[i-1], nil
	}
}

func TestMakeDrawsAgainWhenATokenIsTaken(t *testing.T) {
	s := &fakeLinks{taken: map[string]bool{"first": true, "second": true}}
	link, err := NewLinks(s, sequence("first", "second", "third")).Make(context.Background(), 7)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	if link.Token != "third" || len(s.tried) != 3 {
		t.Fatalf("token %q after %v", link.Token, s.tried)
	}
}

func TestMakeGivesUpWhenEveryDrawCollides(t *testing.T) {
	s := &fakeLinks{taken: map[string]bool{"x": true}}
	src := func() (string, error) { return "x", nil }
	_, err := NewLinks(s, src).Make(context.Background(), 7)
	if err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("err = %v", err)
	}
	if len(s.tried) != linkDraws {
		t.Fatalf("tried %d tokens, want %d", len(s.tried), linkDraws)
	}
}

func TestMakeReportsAFailedSource(t *testing.T) {
	_, err := NewLinks(&fakeLinks{}, sequence()).Make(context.Background(), 7)
	if err == nil || !strings.Contains(err.Error(), "source exhausted") {
		t.Fatalf("err = %v", err)
	}
}

// A share token is 22 base62 characters and no two draws agree (ADR-00060).
func TestNewTokenIs22Base62Characters(t *testing.T) {
	seen := map[string]bool{}
	for range 500 {
		tok, err := NewToken()
		if err != nil {
			t.Fatal(err)
		}
		if !randcode.Valid(tok, 22) {
			t.Fatalf("token %q is not 22 base62 characters", tok)
		}
		if seen[tok] {
			t.Fatalf("token %q drawn twice", tok)
		}
		seen[tok] = true
	}
}
