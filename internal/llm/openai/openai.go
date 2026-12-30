// Package openai is the OpenAI-compatible implementation of ingest.Provider
// (ADR-00007, ADR-00065): any server that speaks the chat completions API,
// such as a LiteLLM gateway in front of self-hosted models. It uses plain
// net/http, because the API surface is one POST and one GET and the official
// SDK would add a dependency for them.
//
// Structure is asked for with response_format json_schema, strict, so the
// server constrains the model to the ingestion schema, and the answer is
// validated again before use (an invalid response is an error, never a partial
// draft, ADR-00006). A photo is sent as an image_url data URL.
//
// The base URL, model, API key and timeout are the llm.Settings passed to New,
// read from the saved settings on each call (package router). The key goes in
// an Authorization header only; prompts and images are never logged.
package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/kaecyra/gobbler/internal/ingest"
	"github.com/kaecyra/gobbler/internal/llm"
)

const (
	providerName = "openai"
	// maxOutputTokens bounds one structured recipe; a response cut off by it
	// is an error, not a draft.
	maxOutputTokens = 8192
	// maxResponseBytes bounds a response read, so a runaway server cannot
	// fill memory.
	maxResponseBytes = 8 << 20
	// maxErrorText bounds the server's error message kept in an error.
	maxErrorText = 200
)

// Provider calls an OpenAI-compatible chat completions API. It is safe for
// concurrent use.
type Provider struct {
	client  *http.Client
	baseURL string
	key     string
	model   string
	timeout time.Duration
	log     *slog.Logger
}

var _ ingest.Provider = (*Provider)(nil)

// New builds a Provider from the configured settings, the same shape as
// claude.New. It fails when the base URL, the key, a model or the timeout is
// missing, so a misconfiguration surfaces when the call is made, with the
// reason. ctx is unused and exists so every provider constructor has one
// signature.
func New(_ context.Context, cfg llm.Settings, log *slog.Logger) (*Provider, error) {
	switch {
	case cfg.Provider != llm.ProviderOpenAI:
		return nil, fmt.Errorf("openai: configured provider is %q", cfg.Provider)
	case cfg.BaseURL == "":
		return nil, errors.New("openai: base URL is required")
	case !cfg.APIKey.IsSet():
		return nil, errors.New("openai: API key is required")
	case cfg.Model == "":
		return nil, errors.New("openai: model is required")
	case cfg.Timeout <= 0:
		return nil, errors.New("openai: timeout must be positive")
	}
	if log == nil {
		log = slog.Default()
	}
	return &Provider{
		// No client timeout: the call's context carries the configured one.
		client:  &http.Client{},
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		key:     cfg.APIKey.Reveal(),
		model:   cfg.Model,
		timeout: cfg.Timeout,
		log:     log,
	}, nil
}

// Structure asks the model for the recipe in req and returns it validated. The
// timeout and cancellation errors wrap context.DeadlineExceeded and
// context.Canceled; a backend failure wraps neither.
func (p *Provider) Structure(ctx context.Context, req ingest.Request) (ingest.Structured, error) {
	var out ingest.Structured
	err := p.run(ctx, "structure", func(ctx context.Context) (llm.Usage, error) {
		text, usage, err := p.chat(ctx, systemPrompt, userContent(req), schemaFormat(recipeSchemaName, recipeSchema()))
		if err != nil {
			return usage, err
		}
		if out, err = ingest.DecodeStructured([]byte(text)); err != nil {
			return usage, fmt.Errorf("openai response from %s: %w", p.model, err)
		}
		return usage, nil
	})
	if err != nil {
		return ingest.Structured{}, err
	}
	return out, nil
}

// Transcribe asks the model to read the photo in req into text, with the
// vision model. Timeouts and cancellation wrap the context errors as
// Structure's do.
func (p *Provider) Transcribe(ctx context.Context, req ingest.TranscribeRequest) (string, error) {
	if len(req.Image) == 0 {
		return "", errors.New("openai: no image to transcribe")
	}
	var out string
	err := p.run(ctx, "transcribe", func(ctx context.Context) (llm.Usage, error) {
		user := []part{imagePart(req.ImageMIME, req.Image), textPart("Transcribe the recipe page in the attached image.")}
		text, usage, err := p.chat(ctx, ingest.TranscribePrompt, user, nil)
		if err != nil {
			return usage, err
		}
		if out = strings.TrimSpace(text); out == "" {
			return usage, fmt.Errorf("openai response from %s: the model returned no text", p.model)
		}
		return usage, nil
	})
	if err != nil {
		return "", err
	}
	return out, nil
}

// run applies the call timeout around do, reports the usage it returns and
// logs the call: its provider, model, latency and tokens, and the error on a
// failure. Nothing the prompt or the answer held is logged. A response that
// came back was billed whatever followed, so usage is reported on an error too
// (ADR-00058).
func (p *Provider) run(ctx context.Context, task string, do func(ctx context.Context) (llm.Usage, error)) error {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	start := time.Now()
	usage, err := do(ctx)
	attrs := []slog.Attr{
		slog.String("provider", providerName),
		slog.String("model", p.model),
		slog.String("task", task),
		slog.Int64("latency_ms", time.Since(start).Milliseconds()),
	}
	llm.ReportUsage(ctx, usage)
	if err != nil {
		p.log.LogAttrs(ctx, slog.LevelWarn, "llm call failed", append(attrs, slog.String("error", err.Error()))...)
		return err
	}
	p.log.LogAttrs(ctx, slog.LevelInfo, "llm call", append(attrs,
		slog.Int64("input_tokens", usage.Input),
		slog.Int64("output_tokens", usage.Output))...)
	return nil
}

// part is one piece of a user message's content.
type part struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

func textPart(s string) part { return part{Type: "text", Text: s} }

// imagePart is the image as a data URL, the form every OpenAI-compatible
// server accepts.
func imagePart(mime string, data []byte) part {
	return part{Type: "image_url", ImageURL: &imageURL{URL: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)}}
}

type message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type chatRequest struct {
	Model          string         `json:"model"`
	Messages       []message      `json:"messages"`
	MaxTokens      int            `json:"max_tokens"`
	ResponseFormat map[string]any `json:"response_format,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
			Refusal string `json:"refusal"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
	} `json:"usage"`
}

// chat makes one chat completion and returns the answer text and the tokens
// billed. A text-only user turn is sent as a plain string, the form the oldest
// servers accept. format is the response_format, nil for free text.
func (p *Provider) chat(ctx context.Context, system string, user []part, format map[string]any) (string, llm.Usage, error) {
	var userContent any = user
	if len(user) == 1 && user[0].Type == "text" {
		userContent = user[0].Text
	}
	body, err := json.Marshal(chatRequest{
		Model:          p.model,
		Messages:       []message{{Role: "system", Content: system}, {Role: "user", Content: userContent}},
		MaxTokens:      maxOutputTokens,
		ResponseFormat: format,
	})
	if err != nil {
		return "", llm.Usage{}, fmt.Errorf("openai: encode request: %w", err)
	}
	var resp chatResponse
	if err := p.do(ctx, http.MethodPost, "/chat/completions", body, &resp); err != nil {
		return "", llm.Usage{}, fmt.Errorf("openai call to %s: %w", p.model, err)
	}
	usage := llm.Usage{Input: resp.Usage.PromptTokens, Output: resp.Usage.CompletionTokens}
	if len(resp.Choices) == 0 {
		return "", usage, fmt.Errorf("openai response from %s: no choices", p.model)
	}
	c := resp.Choices[0]
	switch {
	case c.FinishReason == "length":
		return "", usage, fmt.Errorf("openai response from %s: output cut off at the token limit", p.model)
	case c.FinishReason == "content_filter" || c.Message.Refusal != "":
		return "", usage, fmt.Errorf("openai response from %s: the model declined the request", p.model)
	}
	return c.Message.Content, usage, nil
}

// do sends one request to the server and decodes its JSON answer into out. The
// context ending is reported as itself, so callers can tell a timeout or a
// cancellation from a backend failure. A non-2xx answer is an error carrying
// the status and the server's own error message, cut short, with the key
// removed: it is sent only in the request header, but a gateway may echo it.
func (p *Provider) do(ctx context.Context, method, path string, body []byte, out any) error {
	return doJSON(ctx, p.client, method, p.baseURL+path, p.key, body, out)
}

func doJSON(ctx context.Context, client *http.Client, method, url, key string, body []byte, out any) error {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("status %d: %s", resp.StatusCode, errorText(raw, key))
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// errorText is the message of an OpenAI-style error body with key redacted,
// then cut to maxErrorText, or a note that the body had none. Redacting before
// cutting keeps a key that straddles the cut out of the result. The raw body is
// never kept: a gateway may echo what it was sent.
func errorText(raw []byte, key string) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Error.Message == "" {
		return "no error message"
	}
	msg := redactKey(e.Error.Message, key)
	if m := []rune(msg); len(m) > maxErrorText {
		return string(m[:maxErrorText]) + "..."
	}
	return msg
}

// redactKey removes key from msg, so a server that echoes the bearer key in its
// error message does not put it in a log or a stored error (ADR-00065).
func redactKey(msg, key string) string {
	if key == "" {
		return msg
	}
	return strings.ReplaceAll(msg, key, "[REDACTED]")
}
