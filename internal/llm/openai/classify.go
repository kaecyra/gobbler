package openai

import (
	"context"
	"fmt"

	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/llm"
)

const classifySchemaName = "file_ingredients"

var _ complete.Classifier = (*Provider)(nil)

// ClassifyIngredients asks the model to judge the new ingredients in req
// (ADR-00064). Timeouts and cancellation wrap the context errors as
// Structure's do.
func (p *Provider) ClassifyIngredients(ctx context.Context, req complete.Request) (complete.Answer, error) {
	var out complete.Answer
	err := p.run(ctx, "classify", func(ctx context.Context) (llm.Usage, error) {
		text, usage, err := p.chat(ctx, complete.SystemPrompt, []part{textPart(req.Describe())}, schemaFormat(classifySchemaName, classifySchema()))
		if err != nil {
			return usage, err
		}
		if out, err = complete.DecodeAnswer([]byte(text)); err != nil {
			return usage, fmt.Errorf("openai response from %s: %w", p.model, err)
		}
		return usage, nil
	})
	if err != nil {
		return complete.Answer{}, err
	}
	return out, nil
}

// classifySchema is the JSON schema of complete.Answer.
func classifySchema() map[string]any {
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
	return map[string]any{
		"type": "object",
		"properties": map[string]any{"ingredients": map[string]any{
			"type":        "array",
			"description": "One entry per new ingredient, in the order given.",
			"items":       map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false},
		}},
		"required":             []string{"ingredients"},
		"additionalProperties": false,
	}
}
