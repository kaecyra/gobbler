package router_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kaecyra/gobbler/internal/ingest"
	"github.com/kaecyra/gobbler/internal/llm"
	"github.com/kaecyra/gobbler/internal/llm/router"
	"github.com/kaecyra/gobbler/internal/settings"
)

const (
	openaiModel = "fixture-openai-model"
	openaiKey   = "key-for-openai"
)

// fakeOpenAI answers chat completions with the recipe JSON, or with text for a
// request that sets no response_format (a transcription), and lists one model.
func fakeOpenAI(t *testing.T) *backend {
	t.Helper()
	b := &backend{}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		b.record(r.URL.Path, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = io.WriteString(w, `{"data":[{"id":"fixture-a"}]}`)
			return
		}
		text := recipeJSON
		if !strings.Contains(string(raw), "response_format") {
			text = "transcript from openai"
		}
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`, text)
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func saveOpenAI(t *testing.T, s *settings.Store, b *backend) {
	t.Helper()
	setValue(t, s, llm.FieldOpenAIBaseURL, b.srv.URL+"/v1")
	setSecret(t, s, llm.FieldOpenAIKey, openaiKey)
}

// The OpenAI-compatible provider answers a task that names it, with the saved
// base URL, key and model, and the other providers are not touched.
func TestTheOpenAIProviderAnswersItsTask(t *testing.T) {
	e := newEnv(t)
	oa := fakeOpenAI(t)
	saveOpenAI(t, e.store, oa)
	ctx := context.Background()
	setValue(t, e.store, llm.FieldTextProvider, llm.ProviderClaude)
	setValue(t, e.store, llm.FieldTextModel, claudeModel)
	setValue(t, e.store, llm.FieldVisionProvider, llm.ProviderOpenAI)
	setValue(t, e.store, llm.FieldVisionModel, openaiModel)

	if _, err := e.rt.Structure(ctx, photo); err != nil {
		t.Fatalf("image Structure: %v", err)
	}
	if h := oa.last(); oa.count() != 1 || h.key != openaiKey || h.path != "/v1/chat/completions" {
		t.Errorf("openai saw %d calls, last %+v; want one to /v1/chat/completions with its own key", oa.count(), h)
	}
	got, err := e.rt.Transcribe(ctx, ingest.TranscribeRequest{Image: photo.Image, ImageMIME: "image/png"})
	if err != nil || got != "transcript from openai" {
		t.Fatalf("Transcribe = %q, %v", got, err)
	}
	if e.claude.count() != 0 || e.gemini.count() != 0 {
		t.Errorf("claude=%d gemini=%d, want neither touched", e.claude.count(), e.gemini.count())
	}
}

// Without a base URL or a key the task is off, the same no-provider kind as
// for the other providers, and nothing is called.
func TestAnOpenAITaskWithNoURLOrKeyIsOff(t *testing.T) {
	for name, drop := range map[string]string{"base URL": llm.FieldOpenAIBaseURL, "key": llm.FieldOpenAIKey} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			oa := fakeOpenAI(t)
			saveOpenAI(t, e.store, oa)
			ctx := context.Background()
			setValue(t, e.store, llm.FieldTextProvider, llm.ProviderOpenAI)
			setValue(t, e.store, llm.FieldTextModel, openaiModel)
			if !e.rt.Available(ctx, ingest.TaskText) {
				t.Fatal("not available with everything saved")
			}
			if err := e.store.Clear(ctx, field(drop)); err != nil {
				t.Fatal(err)
			}
			if e.rt.Available(ctx, ingest.TaskText) {
				t.Error("available without the " + name)
			}
			if _, err := e.rt.Structure(ctx, ingest.Request{Text: "x"}); !errors.Is(err, ingest.ErrNoProvider) {
				t.Errorf("err = %v, want ErrNoProvider", err)
			}
			if oa.count() != 0 {
				t.Error("a call was made")
			}
		})
	}
}

func TestModelsListsFromTheSavedBaseURL(t *testing.T) {
	e := newEnv(t)
	oa := fakeOpenAI(t)
	ctx := context.Background()
	if _, err := e.rt.Models(ctx, llm.ProviderOpenAI, llm.TaskText); !errors.Is(err, llm.ErrNotConfigured) {
		t.Fatalf("nothing saved: err = %v, want ErrNotConfigured", err)
	}
	setSecret(t, e.store, llm.FieldOpenAIKey, openaiKey)
	if _, err := e.rt.Models(ctx, llm.ProviderOpenAI, llm.TaskText); !errors.Is(err, llm.ErrNotConfigured) {
		t.Fatalf("no base URL: err = %v, want ErrNotConfigured", err)
	}
	setValue(t, e.store, llm.FieldOpenAIBaseURL, oa.srv.URL+"/v1")
	got, err := e.rt.Models(ctx, llm.ProviderOpenAI, llm.TaskVision)
	if err != nil || len(got) != 1 || got[0].ID != "fixture-a" {
		t.Fatalf("Models = %v, %v", got, err)
	}
	if h := oa.last(); h.key != openaiKey || h.path != "/v1/models" {
		t.Errorf("listing saw %+v, want the saved key on /v1/models", h)
	}
}

// A server that echoes the key in its error must not get it onto the page.
func TestOpenAIModelsErrorNeverCarriesTheKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, `{"error":{"message":"invalid key %s"}}`, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	}))
	t.Cleanup(srv.Close)
	s, _ := openStore(t, testKey)
	setSecret(t, s, llm.FieldOpenAIKey, openaiKey)
	setValue(t, s, llm.FieldOpenAIBaseURL, srv.URL)
	_, err := router.New(s, nil).Models(context.Background(), llm.ProviderOpenAI, llm.TaskText)
	if err == nil || strings.Contains(err.Error(), openaiKey) || !strings.Contains(err.Error(), "invalid key") {
		t.Fatalf("err = %v, want the failure with the key redacted", err)
	}
}
