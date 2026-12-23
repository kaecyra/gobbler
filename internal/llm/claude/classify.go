package claude

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/llm"
)

// classifyTool is the tool the model answers ClassifyIngredients through.
const classifyTool = "file_ingredients"

var _ complete.Classifier = (*Provider)(nil)

// ClassifyIngredients asks Claude to judge the new ingredients in req
// (ADR-00064). Timeouts and cancellation wrap the context errors as
// Structure's do.
func (p *Provider) ClassifyIngredients(ctx context.Context, req complete.Request) (complete.Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	start := time.Now()
	out, usage, err := p.classify(ctx, req)
	attrs := []slog.Attr{
		slog.String("provider", providerName),
		slog.String("model", p.model),
		slog.String("task", "classify"),
		slog.Int64("latency_ms", time.Since(start).Milliseconds()),
	}
	llm.ReportUsage(ctx, llm.Usage{Input: usage.InputTokens, Output: usage.OutputTokens})
	if err != nil {
		p.log.LogAttrs(ctx, slog.LevelWarn, "llm call failed", append(attrs, slog.String("error", err.Error()))...)
		return complete.Answer{}, err
	}
	p.log.LogAttrs(ctx, slog.LevelInfo, "llm call", append(attrs,
		slog.Int64("input_tokens", usage.InputTokens),
		slog.Int64("output_tokens", usage.OutputTokens))...)
	return out, nil
}

func (p *Provider) classify(ctx context.Context, req complete.Request) (complete.Answer, anthropic.Usage, error) {
	resp, err := p.client.Messages.New(ctx, anthropic.MessageNewParams{
		Model:     anthropic.Model(p.model),
		MaxTokens: maxOutputTokens,
		System:    []anthropic.TextBlockParam{{Text: complete.SystemPrompt}},
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(
			anthropic.NewTextBlock(req.Describe() + "\nAnswer with the " + classifyTool + " tool."))},
		Tools: []anthropic.ToolUnionParam{{OfTool: &anthropic.ToolParam{
			Name:        classifyTool,
			Description: anthropic.String("Record the judgement of every new ingredient."),
			InputSchema: classifySchema(),
		}}},
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		}
		return complete.Answer{}, anthropic.Usage{}, fmt.Errorf("claude call to %s: %w", p.model, err)
	}
	// A response came back, so its tokens were billed whatever follows
	// (ADR-00058).
	out, err := decodeClassified(resp)
	if err != nil {
		return complete.Answer{}, resp.Usage, fmt.Errorf("claude response from %s: %w", p.model, err)
	}
	return out, resp.Usage, nil
}

func decodeClassified(resp *anthropic.Message) (complete.Answer, error) {
	raw, err := toolInput(resp, classifyTool)
	if err != nil {
		return complete.Answer{}, err
	}
	return complete.DecodeAnswer(raw)
}

// toolInput is the input of the response's call to tool, or an error when the
// model declined, was cut off, or did not call it.
func toolInput(resp *anthropic.Message, tool string) ([]byte, error) {
	switch resp.StopReason {
	case anthropic.StopReasonMaxTokens:
		return nil, errors.New("output cut off at the token limit")
	case anthropic.StopReasonRefusal:
		return nil, errors.New("the model declined the request")
	}
	for _, block := range resp.Content {
		if tu, ok := block.AsAny().(anthropic.ToolUseBlock); ok && tu.Name == tool {
			return tu.Input, nil
		}
	}
	return nil, fmt.Errorf("the model did not call %s", tool)
}

// classifySchema is the JSON schema of complete.Answer, as the tool's input.
func classifySchema() anthropic.ToolInputSchemaParam {
	props := map[string]any{}
	var required []string
	for _, f := range complete.Fields {
		kind := "string"
		if f.Bool {
			kind = "boolean"
		}
		props[f.Name] = map[string]any{"type": kind, "description": f.Description}
		required = append(required, f.Name)
	}
	return anthropic.ToolInputSchemaParam{
		Properties: map[string]any{"ingredients": map[string]any{
			"type":        "array",
			"description": "One entry per new ingredient, in the order given.",
			"items":       map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false},
		}},
		Required:    []string{"ingredients"},
		ExtraFields: map[string]any{"additionalProperties": false},
	}
}
