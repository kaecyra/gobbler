package openai_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/ingest"
	"github.com/kaecyra/gobbler/internal/llm"
	"github.com/kaecyra/gobbler/internal/llm/llmtest"
	"github.com/kaecyra/gobbler/internal/llm/openai"
)

// Placeholder model name: model identifiers live only in configuration.
const model = "test-model"

// captured is what the fake server saw on its last request.
type captured struct {
	mu     sync.Mutex
	path   string
	header http.Header
	body   map[string]any
}

func (c *captured) set(path string, h http.Header, body map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.path, c.header, c.body = path, h, body
}

func (c *captured) get() (string, http.Header, map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.path, c.header, c.body
}

// completion is a chat completions response whose message holds content.
func completion(content, finish string, in, out int) string {
	return fmt.Sprintf(`{"id":"chatcmpl-test","object":"chat.completion","model":%q,"choices":[{"index":0,`+
		`"message":{"role":"assistant","content":%q},"finish_reason":%q}],`+
		`"usage":{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}}`, model, content, finish, in, out, in+out)
}

// wire serves scenario sc in the chat completions wire format.
func wire(sc llmtest.Scenario, seen *captured) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		seen.set(r.URL.Path, r.Header.Clone(), body)

		switch sc.Behavior {
		case llmtest.Hang:
			// Bounded, so a provider that ignores its timeout fails the suite
			// instead of hanging server shutdown.
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
		case llmtest.Unavailable:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"overloaded","type":"server_error"}}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, completion(string(sc.Payload), "stop", sc.Input, sc.Output))
		}
	})
}

func serve(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func settings(srv *httptest.Server, key string, timeout time.Duration) llm.Settings {
	return llm.Settings{
		Provider: llm.ProviderOpenAI, Model: model, APIKey: config.NewSecret(key),
		Timeout: timeout, BaseURL: srv.URL + "/v1",
	}
}

func newProvider(t *testing.T, srv *httptest.Server, key string, timeout time.Duration, logger *slog.Logger) *openai.Provider {
	t.Helper()
	p, err := openai.New(context.Background(), settings(srv, key, timeout), logger)
	if err != nil {
		t.Fatalf("openai.New: %v", err)
	}
	return p
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestContract(t *testing.T) {
	llmtest.RunContract(t, func(t *testing.T, env llmtest.Env) ingest.Provider {
		return newProvider(t, serve(t, wire(env.Scenario, &captured{})), env.APIKey, env.Timeout, env.Logger)
	})
}

func TestTranscribeContract(t *testing.T) {
	llmtest.RunTranscribeContract(t, func(t *testing.T, env llmtest.Env) ingest.Provider {
		return newProvider(t, serve(t, wire(env.Scenario, &captured{})), env.APIKey, env.Timeout, env.Logger)
	})
}

func TestClassifyContract(t *testing.T) {
	llmtest.RunClassifyContract(t, func(t *testing.T, env llmtest.Env) complete.Classifier {
		return newProvider(t, serve(t, wire(env.Scenario, &captured{})), env.APIKey, env.Timeout, env.Logger)
	})
}

const minimalPayload = `{"name":"Toast","components":[{"ingredients":["2 slices bread"]}]}`

func respond(payload string) http.Handler {
	return wire(llmtest.Scenario{Behavior: llmtest.Respond, Payload: []byte(payload), Input: 3, Output: 4}, &captured{})
}

// A text request goes to /chat/completions under the base URL with the bearer
// key and the model, the source as a plain string, and the recipe schema as a
// strict json_schema response format.
func TestTextRequestShape(t *testing.T) {
	seen := &captured{}
	srv := serve(t, wire(llmtest.Scenario{Behavior: llmtest.Respond, Payload: []byte(minimalPayload)}, seen))
	p := newProvider(t, srv, "key-123", time.Second, quiet())
	got, err := p.Structure(context.Background(), ingest.Request{Text: "Toast. 2 slices bread."})
	if err != nil || got.Name != "Toast" {
		t.Fatalf("Structure = %+v, %v", got, err)
	}
	path, h, body := seen.get()
	if path != "/v1/chat/completions" {
		t.Errorf("path = %q, want /v1/chat/completions", path)
	}
	if a := h.Get("Authorization"); a != "Bearer key-123" {
		t.Errorf("Authorization = %q, want the configured key as a bearer token", a)
	}
	if body["model"] != model {
		t.Errorf("model = %v, want %s", body["model"], model)
	}
	if body["max_tokens"] != float64(8192) {
		t.Errorf("max_tokens = %v, want 8192", body["max_tokens"])
	}
	rf, _ := body["response_format"].(map[string]any)
	js, _ := rf["json_schema"].(map[string]any)
	if rf["type"] != "json_schema" || js["name"] != "record_recipe" || js["strict"] != true {
		t.Fatalf("response_format = %v, want a strict json_schema", rf)
	}
	schema, _ := js["schema"].(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	if schema["additionalProperties"] != false || props["components"] == nil || props["equipment"] == nil || props["step_graph"] == nil {
		t.Errorf("schema is not the ingestion schema: %v", schema)
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %v, want a system and a user message", msgs)
	}
	user, _ := msgs[1].(map[string]any)
	if text, _ := user["content"].(string); !strings.Contains(text, "Toast. 2 slices bread.") {
		t.Errorf("source text missing from the user message: %v", user["content"])
	}
}

// A photo is sent as an image_url data URL ahead of the text, with the same
// schema (ADR-00053: the vision task may also structure from an image).
func TestVisionRequestSendsTheImageAsADataURL(t *testing.T) {
	seen := &captured{}
	srv := serve(t, wire(llmtest.Scenario{Behavior: llmtest.Respond, Payload: []byte(minimalPayload)}, seen))
	p := newProvider(t, srv, "k", time.Second, quiet())
	if _, err := p.Structure(context.Background(), ingest.Request{Image: []byte{0x89, 'P', 'N', 'G'}, ImageMIME: "image/png"}); err != nil {
		t.Fatalf("Structure: %v", err)
	}
	_, _, body := seen.get()
	msgs, _ := body["messages"].([]any)
	user, _ := msgs[1].(map[string]any)
	parts, _ := user["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("user content = %v, want an image part and a text part", user["content"])
	}
	img, _ := parts[0].(map[string]any)
	url, _ := img["image_url"].(map[string]any)["url"].(string)
	if img["type"] != "image_url" || url != "data:image/png;base64,iVBORw==" {
		t.Errorf("image part = %v, want a PNG data URL", img)
	}
	if _, ok := body["response_format"]; !ok {
		t.Error("a vision Structure sent no response_format")
	}
}

// ADR-00053: a transcription sends the photo, asks for text, and sets no
// response format, so the model cannot structure the page.
func TestTranscribeRequestShape(t *testing.T) {
	seen := &captured{}
	srv := serve(t, wire(llmtest.Scenario{Behavior: llmtest.Respond, Payload: []byte("Toast\n2 slices bread")}, seen))
	p := newProvider(t, srv, "key-123", time.Second, quiet())
	got, err := p.Transcribe(context.Background(), ingest.TranscribeRequest{Image: []byte{0x89, 'P', 'N', 'G'}, ImageMIME: "image/png"})
	if err != nil || got != "Toast\n2 slices bread" {
		t.Fatalf("Transcribe = %q, %v", got, err)
	}
	_, _, body := seen.get()
	if body["model"] != model {
		t.Errorf("model = %v, want %s", body["model"], model)
	}
	if _, ok := body["response_format"]; ok {
		t.Errorf("response_format sent with a transcription: %v", body["response_format"])
	}
	raw, _ := json.Marshal(body["messages"])
	if !strings.Contains(string(raw), `"type":"image_url"`) || !strings.Contains(string(raw), "Do not interpret") {
		t.Errorf("transcription lacks the image or the prompt that forbids interpretation: %s", raw)
	}
}

func TestClassifyRequestUsesItsSchema(t *testing.T) {
	seen := &captured{}
	payload := `{"ingredients":[{"name":"gochujang","aisle":"condiments & sauces","aisle_sure":true,"food":"none","food_sure":true,` +
		`"same_as":"none","same_as_sure":true,"plain_grocery":true,"plain_grocery_sure":false}]}`
	srv := serve(t, wire(llmtest.Scenario{Behavior: llmtest.Respond, Payload: []byte(payload)}, seen))
	p := newProvider(t, srv, "k", time.Second, quiet())
	if _, err := p.ClassifyIngredients(context.Background(), complete.Request{}); err != nil {
		t.Fatalf("ClassifyIngredients: %v", err)
	}
	_, _, body := seen.get()
	js, _ := body["response_format"].(map[string]any)["json_schema"].(map[string]any)
	if js["name"] != "file_ingredients" || js["strict"] != true {
		t.Errorf("json_schema = %v, want the strict file_ingredients schema", js)
	}
}

func TestRuleDraftSentWithoutSnapshot(t *testing.T) {
	seen := &captured{}
	srv := serve(t, wire(llmtest.Scenario{Behavior: llmtest.Respond, Payload: []byte(minimalPayload)}, seen))
	p := newProvider(t, srv, "k", time.Second, quiet())
	req := ingest.Request{Text: "x", RuleDraft: ingest.Draft{
		Source: ingest.Source{Content: []byte("SNAPSHOT-BYTES")},
		Name:   ingest.Field[string]{Value: "Rule Name"},
		Issues: []string{"rule issue text"},
		Components: []ingest.Component{{Name: "Rule Component", Lines: []ingest.Line{{Raw: "1 cup rule line"}},
			Steps: []ingest.Step{{Text: "Rule step."}}}},
		Equipment: []ingest.Equipment{{Name: "rule dutch oven"}},
	}}
	if _, err := p.Structure(context.Background(), req); err != nil {
		t.Fatalf("Structure: %v", err)
	}
	_, _, body := seen.get()
	msgs, _ := json.Marshal(body["messages"])
	for _, want := range []string{"Rule Name", "Rule Component", "1 cup rule line", "Rule step.", "Known issue: rule issue text", "rule dutch oven"} {
		if !strings.Contains(string(msgs), want) {
			t.Errorf("rule draft detail %q not sent", want)
		}
	}
	if strings.Contains(string(msgs), "SNAPSHOT-BYTES") {
		t.Error("the source snapshot was sent as part of the rule draft")
	}
}

func TestGapFillSendsOnlyTheGaps(t *testing.T) { // ADR-00020 decision 2
	seen := &captured{}
	srv := serve(t, wire(llmtest.Scenario{Behavior: llmtest.Respond, Payload: []byte(minimalPayload)}, seen))
	p := newProvider(t, srv, "k", time.Second, quiet())
	req := ingest.Request{Text: "x", Gaps: ingest.Gaps{Author: true, Lines: []ingest.GapLine{{Raw: "WEAK-LINE-MARKER"}}}}
	if _, err := p.Structure(context.Background(), req); err != nil {
		t.Fatalf("Structure: %v", err)
	}
	_, _, body := seen.get()
	raw, _ := json.Marshal(body["messages"])
	for _, want := range []string{"WEAK-LINE-MARKER", "author", "Fill only these gaps"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("gap detail %q not sent", want)
		}
	}
	if strings.Contains(string(raw), "Rule-based reading") {
		t.Error("a gap-fill request must not carry the whole rule-based reading")
	}
}

// A response the model cut off or declined is an error, never a draft.
func TestUnusableResponsesAreErrors(t *testing.T) {
	tests := map[string]string{
		"truncated":      completion(minimalPayload, "length", 1, 1),
		"content filter": completion(minimalPayload, "content_filter", 1, 1),
		"refusal":        `{"choices":[{"message":{"role":"assistant","content":null,"refusal":"no"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		"no choices":     `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":0}}`,
		"not json":       `<html>gateway</html>`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, body)
			}))
			p := newProvider(t, srv, "k", time.Second, quiet())
			if got, err := p.Structure(context.Background(), ingest.Request{Text: "x"}); err == nil {
				t.Fatalf("accepted as %+v", got)
			}
		})
	}
}

// The contract fixtures cover shape errors; these cover fields outside the
// schema, which the strict decoder must refuse although the server was asked
// to constrain the model.
func TestSchemaDeviationsAreErrors(t *testing.T) {
	for name, payload := range map[string]string{
		"unknown top-level field": `{"name":"Toast","rating":5,"components":[{"ingredients":["2 slices bread"]}]}`,
		"unknown component field": `{"name":"Toast","components":[{"ingredients":["2 slices bread"],"notes":"x"}]}`,
		"blank name":              `{"name":"  ","components":[{"ingredients":["2 slices bread"]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t, serve(t, respond(payload)), "k", time.Second, quiet())
			if got, err := p.Structure(context.Background(), ingest.Request{Text: "x"}); err == nil {
				t.Fatalf("accepted as %+v", got)
			}
		})
	}
}

// A backend failure is not a timeout, carries the status and the server's own
// message, and never the raw body, which a gateway may fill with the prompt.
func TestBackendFailureIsNotATimeout(t *testing.T) {
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"bad key","type":"auth"},"echo":"SECRET-RECIPE-TEXT"}`)
	}))
	// A key that is not a substring of the message, which would be redacted.
	p := newProvider(t, srv, "key-123", time.Second, quiet())
	_, err := p.Structure(context.Background(), ingest.Request{Text: "x"})
	if err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want a plain backend error", err)
	}
	if !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "bad key") || strings.Contains(err.Error(), "SECRET-RECIPE-TEXT") {
		t.Errorf("err = %v, want the status and message and not the body", err)
	}
}

func TestTokensAreReportedAndLoggedWithoutPromptOrKey(t *testing.T) {
	const prompt = "UNIQUE-PROMPT-MARKER"
	srv := serve(t, respond(minimalPayload))
	var logs strings.Builder
	p := newProvider(t, srv, "key-in-no-log", time.Second, slog.New(slog.NewJSONHandler(&logs, nil)))
	ctx, report := llm.WithUsageReport(context.Background())
	if _, err := p.Structure(ctx, ingest.Request{Text: prompt, Image: []byte("IMG"), ImageMIME: "image/png"}); err != nil {
		t.Fatal(err)
	}
	if u := report.Usage(); u.Input != 3 || u.Output != 4 {
		t.Errorf("usage = %+v, want 3 in and 4 out", u)
	}
	for _, leak := range []string{prompt, "key-in-no-log", "SU1H", "Toast"} {
		if strings.Contains(logs.String(), leak) {
			t.Errorf("log carries %q: %s", leak, logs.String())
		}
	}
}

// ADR-00065 obligation 2 on the failure path: a gateway that echoes the bearer
// key in its error message must not put the key in the error or the log.
func TestEchoedKeyIsInNoErrorOrLog(t *testing.T) {
	const key = "key-echoed-back"
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"invalid key `+key+`","type":"auth"}}`)
	}))
	var logs strings.Builder
	p := newProvider(t, srv, key, time.Second, slog.New(slog.NewJSONHandler(&logs, nil)))
	_, err := p.Structure(context.Background(), ingest.Request{Text: "x"})
	if err == nil || !strings.Contains(err.Error(), "invalid key [REDACTED]") {
		t.Fatalf("err = %v, want the server's message with the key redacted", err)
	}
	if strings.Contains(err.Error(), key) || strings.Contains(logs.String(), key) {
		t.Errorf("key leaked: err = %v, log = %s", err, logs.String())
	}
	if !strings.Contains(logs.String(), "llm call failed") {
		t.Errorf("the failure was not logged: %s", logs.String())
	}
	if _, err := openai.ListModels(context.Background(), srv.URL, config.NewSecret(key), llm.TaskText); err == nil || strings.Contains(err.Error(), key) {
		t.Errorf("ListModels err = %v, want an error without the key", err)
	}
}

// Strict structured outputs (OpenAI's own, or a gateway route to it) refuse a
// schema in which any object leaves a property out of required or allows
// additional properties, so every object in the recipe schema must list them all.
func TestRecipeSchemaIsStrictConformant(t *testing.T) {
	seen := &captured{}
	srv := serve(t, wire(llmtest.Scenario{Behavior: llmtest.Respond, Payload: []byte(minimalPayload)}, seen))
	if _, err := newProvider(t, srv, "k", time.Second, quiet()).Structure(context.Background(), ingest.Request{Text: "x"}); err != nil {
		t.Fatalf("Structure: %v", err)
	}
	_, _, body := seen.get()
	js, _ := body["response_format"].(map[string]any)["json_schema"].(map[string]any)
	var walk func(path string, node any)
	walk = func(path string, node any) {
		obj, ok := node.(map[string]any)
		if !ok {
			return
		}
		if props, ok := obj["properties"].(map[string]any); ok {
			required := map[string]bool{}
			reqs, _ := obj["required"].([]any)
			for _, r := range reqs {
				required[r.(string)] = true
			}
			for name, sub := range props {
				if !required[name] {
					t.Errorf("%s.%s is not in required", path, name)
				}
				walk(path+"."+name, sub)
			}
			if obj["additionalProperties"] != false {
				t.Errorf("%s allows additional properties", path)
			}
		}
		walk(path+"[]", obj["items"])
	}
	walk("$", js["schema"])
}

// Strict mode answers every optional field, with null when it is absent; a
// null reads as the field left out.
func TestNullOptionalFieldsReadAsAbsent(t *testing.T) {
	payload := `{"name":"Toast","author":null,"description":null,"yield":null,"prep_time":null,"cook_time":null,` +
		`"total_time":null,"equipment":null,"components":[{"name":null,"ingredients":["2 slices bread"],"steps":null}],"step_graph":null}`
	got, err := newProvider(t, serve(t, respond(payload)), "k", time.Second, quiet()).Structure(context.Background(), ingest.Request{Text: "x"})
	if err != nil {
		t.Fatalf("Structure: %v", err)
	}
	c := got.Components[0]
	if got.Author != "" || got.Yield != "" || got.Equipment != nil || got.StepGraph != nil || c.Name != "" || c.Steps != nil || len(c.Ingredients) != 1 {
		t.Errorf("Structure = %+v, want the nulls read as absent", got)
	}
}

func TestNewRejectsIncompleteConfig(t *testing.T) {
	srv := serve(t, respond(minimalPayload))
	good := settings(srv, "k", time.Second)
	edit := func(f func(*llm.Settings)) llm.Settings { c := good; f(&c); return c }
	for name, cfg := range map[string]llm.Settings{
		"no base URL":    edit(func(c *llm.Settings) { c.BaseURL = "" }),
		"no key":         edit(func(c *llm.Settings) { c.APIKey = config.Secret{} }),
		"no model":       edit(func(c *llm.Settings) { c.Model = "" }),
		"no timeout":     edit(func(c *llm.Settings) { c.Timeout = 0 }),
		"wrong provider": edit(func(c *llm.Settings) { c.Provider = llm.ProviderGemini }),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := openai.New(context.Background(), cfg, quiet()); err == nil {
				t.Fatal("New accepted an incomplete configuration")
			}
		})
	}
	if _, err := openai.New(context.Background(), good, nil); err != nil {
		t.Fatalf("good configuration rejected: %v", err)
	}
}

func TestTranscribeRefusesNoImage(t *testing.T) {
	p := newProvider(t, serve(t, respond("x")), "k", time.Second, quiet())
	if _, err := p.Transcribe(context.Background(), ingest.TranscribeRequest{}); err == nil {
		t.Fatal("no image was accepted")
	}
}

func TestListModels(t *testing.T) {
	var path, auth string
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"fixture-a","object":"model"},{"id":"","object":"model"},{"id":"fixture-b"}]}`)
	}))
	got, err := openai.ListModels(context.Background(), srv.URL+"/v1/", config.NewSecret("key-9"), llm.TaskVision)
	if err != nil || len(got) != 2 || got[0].ID != "fixture-a" || got[1].Name != "fixture-b" {
		t.Fatalf("ListModels = %v, %v", got, err)
	}
	if path != "/v1/models" || auth != "Bearer key-9" {
		t.Errorf("listing used %q with %q, want /v1/models and the bearer key", path, auth)
	}
	if _, err := openai.ListModels(context.Background(), "", config.NewSecret("k"), llm.TaskText); err == nil {
		t.Error("no base URL was accepted")
	}
	failing := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	if got, err := openai.ListModels(context.Background(), failing.URL, config.NewSecret("k"), llm.TaskText); err == nil || got != nil {
		t.Errorf("a failed listing gave %v, %v; want an error and no list", got, err)
	}
}

// A key that straddles the maxErrorText cut must not leave its first part in the
// error: the message is redacted before it is cut.
func TestKeyAcrossTheErrorCutIsRedacted(t *testing.T) {
	const key = "key-straddling-the-cut-0123456789"
	pad := strings.Repeat("x", 190)
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"`+pad+key+`","type":"bad"}}`)
	}))
	var logs strings.Builder
	p := newProvider(t, srv, key, time.Second, slog.New(slog.NewJSONHandler(&logs, nil)))
	_, err := p.Structure(context.Background(), ingest.Request{Text: "x"})
	if err == nil {
		t.Fatal("want an error")
	}
	for _, leak := range []string{key, key[:10]} {
		if strings.Contains(err.Error(), leak) || strings.Contains(logs.String(), leak) {
			t.Errorf("key fragment %q leaked: err = %v, log = %s", leak, err, logs.String())
		}
	}
}
