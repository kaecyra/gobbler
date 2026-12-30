package openai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/llm"
)

// ListModels returns the models the server at baseURL lists for key
// (ADR-00056). The OpenAI listing says nothing of a model's capabilities, so
// the text and vision tasks get the same list and a model that cannot read
// images fails when it is called. The order is the server's. A failure to list
// is an error and no partial list.
func ListModels(ctx context.Context, baseURL string, key config.Secret, _ llm.Task) ([]llm.Model, error) {
	if baseURL == "" || !key.IsSet() {
		return nil, errors.New("openai: base URL and API key are required to list models")
	}
	var listing struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := doJSON(ctx, &http.Client{}, http.MethodGet, strings.TrimRight(baseURL, "/")+"/models", key.Reveal(), nil, &listing); err != nil {
		return nil, fmt.Errorf("openai: list models: %w", err)
	}
	var out []llm.Model
	for _, m := range listing.Data {
		if m.ID != "" {
			out = append(out, llm.Model{ID: m.ID, Name: m.ID})
		}
	}
	return out, nil
}
