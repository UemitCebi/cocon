package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"cocon.xebi.io/pkg/sdk"
)

// anthropicVersion is the Messages API version the adapter is written for.
const anthropicVersion = "2026-10-21"

// anthropic calls the Messages API (POST {base}/v1/messages). Structured
// answers use output_config.format (json_schema); current models refuse
// forced tool use and sampling parameters, so neither is sent.
type anthropic struct{ base string }

func (a anthropic) call(ctx context.Context, client *http.Client, c sdk.Credential, r request, record func(sdk.Usage)) (answer, error) {
	body := map[string]any{
		"model":      r.Model,
		"max_tokens": r.MaxTokens,
		"messages":   []any{map[string]any{"role": "user", "content": r.Prompt}},
	}
	if r.System != "" {
		body["system"] = r.System
	}
	cfg := map[string]any{}
	if r.Effort != "" {
		cfg["effort"] = r.Effort
	}
	if r.schemaJSON != nil {
		cfg["format"] = map[string]any{"type": "json_schema", "schema": json.RawMessage(r.schemaJSON)}
	}
	if len(cfg) > 0 {
		body["output_config"] = cfg
	}
	raw, err := post(ctx, client, a.base+"/v1/messages",
		map[string]string{"x-api-key": c.String("apiKey"), "anthropic-version": anthropicVersion}, body, anthropicError)
	if err != nil {
		return answer{}, err
	}
	var resp struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StopReason  string `json:"stop_reason"`
		StopDetails *struct {
			Category string `json:"category"`
		} `json:"stop_details"`
		Usage struct {
			InputTokens              int64 `json:"input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return answer{}, sdk.Retryable(fmt.Errorf("LLM API: unreadable response: %w", err))
	}
	u := sdk.Usage{InputTokens: resp.Usage.InputTokens + resp.Usage.CacheCreationInputTokens + resp.Usage.CacheReadInputTokens,
		OutputTokens: resp.Usage.OutputTokens}
	record(u)
	switch resp.StopReason {
	case "max_tokens":
		return answer{}, sdk.Permanent(fmt.Errorf("the answer was cut off at maxTokens (%d); raise maxTokens", r.MaxTokens))
	case "refusal":
		cat := ""
		if resp.StopDetails != nil && resp.StopDetails.Category != "" {
			cat = " (" + resp.StopDetails.Category + ")"
		}
		return answer{}, sdk.Permanent(errors.New("the model declined the request" + cat))
	}
	// Thinking blocks come first on current models; the answer is the text.
	var text strings.Builder
	for _, b := range resp.Content {
		if b.Type == "text" {
			text.WriteString(b.Text)
		}
	}
	if text.Len() == 0 {
		return answer{}, sdk.Retryable(fmt.Errorf("the model gave no text answer (stop reason %q)", resp.StopReason))
	}
	return answer{text: text.String(), usage: u}, nil
}

// anthropicError extracts {"error":{"type","message"}}.
func anthropicError(raw []byte) string {
	var e struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Error.Type == "" {
		return truncate(strings.TrimSpace(string(raw)), 300)
	}
	return e.Error.Type + ": " + truncate(e.Error.Message, 300)
}
