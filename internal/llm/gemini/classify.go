package gemini

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/genai"

	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/llm"
)

var _ complete.Classifier = (*Provider)(nil)

// ClassifyIngredients asks Gemini to judge the new ingredients in req
// (ADR-00064). Timeouts and cancellation wrap the context errors as
// Structure's do.
func (p *Provider) ClassifyIngredients(ctx context.Context, req complete.Request) (complete.Answer, error) {
	start := time.Now()
	out, usage, err := p.classify(ctx, req)
	attrs := []any{
		slog.String("provider", providerName),
		slog.String("model", p.model),
		slog.String("task", "classify"),
		slog.Int64("latency_ms", time.Since(start).Milliseconds()),
	}
	llm.ReportUsage(ctx, geminiUsage(usage))
	if err != nil {
		p.log.ErrorContext(ctx, "llm call failed", append(attrs, slog.String("error", err.Error()))...)
		return complete.Answer{}, err
	}
	p.log.InfoContext(ctx, "llm call", append(attrs,
		slog.Int("input_tokens", int(usage.PromptTokenCount)),
		slog.Int("output_tokens", int(usage.CandidatesTokenCount+usage.ThoughtsTokenCount)))...)
	return out, nil
}

func (p *Provider) classify(ctx context.Context, req complete.Request) (complete.Answer, genai.GenerateContentResponseUsageMetadata, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	resp, err := p.client.Models.GenerateContent(ctx, p.model, genai.Text(req.Describe()), &genai.GenerateContentConfig{
		SystemInstruction: genai.NewContentFromText(complete.SystemPrompt, genai.RoleUser),
		ResponseMIMEType:  "application/json",
		ResponseSchema:    classifySchema(),
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		}
		return complete.Answer{}, genai.GenerateContentResponseUsageMetadata{}, fmt.Errorf("gemini call to %s: %w", p.model, err)
	}
	// A response came back, and its tokens were billed whatever follows
	// (ADR-00058).
	usage := usageOf(resp)
	text, err := answerText(resp)
	if err != nil {
		return complete.Answer{}, usage, err
	}
	out, err := complete.DecodeAnswer([]byte(text))
	if err != nil {
		return complete.Answer{}, usage, fmt.Errorf("gemini response: %w", err)
	}
	return out, usage, nil
}

// classifySchema is complete.Answer as a Gemini response schema.
func classifySchema() *genai.Schema {
	item := &genai.Schema{Type: genai.TypeObject, Properties: map[string]*genai.Schema{}}
	for _, f := range complete.Fields {
		kind := genai.TypeString
		if f.Bool {
			kind = genai.TypeBoolean
		}
		item.Properties[f.Name] = &genai.Schema{Type: kind, Description: f.Description}
		item.Required = append(item.Required, f.Name)
	}
	return &genai.Schema{
		Type: genai.TypeObject,
		Properties: map[string]*genai.Schema{"ingredients": {
			Type: genai.TypeArray, Description: "One entry per new ingredient, in the order given.", Items: item,
		}},
		Required: []string{"ingredients"},
	}
}
