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

// openAI calls chat completions (POST {base}/chat/completions), the API
// shape that OpenAI, Azure, Gemini, Ollama, vLLM, OpenRouter, LiteLLM and
// others accept. Structured answers use response_format json_schema.
type openAI struct {
	base     string
	official bool // api.openai.com: max_completion_tokens instead of max_tokens
}

func (o openAI) call(ctx context.Context, client *http.Client, c sdk.Credential, r request, record func(sdk.Usage)) (answer, error) {
	var msgs []any
	if r.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": r.System})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": r.Prompt})
	body := map[string]any{"model": r.Model, "messages": msgs}
	if o.official {
		body["max_completion_tokens"] = r.MaxTokens
	} else {
		body["max_tokens"] = r.MaxTokens
	}
	if r.schemaJSON != nil {
		body["response_format"] = map[string]any{"type": "json_schema",
			"json_schema": map[string]any{"name": "answer", "schema": json.RawMessage(r.schemaJSON)}}
	}
	headers := map[string]string{}
	if k := c.String("apiKey"); k != "" {
		headers["Authorization"] = "Bearer " + k
	}
	raw, err := post(ctx, client, o.base+"/chat/completions", headers, body, openAIError)
	if err != nil {
		return answer{}, err
	}
	var resp struct {
		Choices []struct {
			Message struct {
				Content *string `json:"content"`
				Refusal *string `json:"refusal"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return answer{}, sdk.Retryable(fmt.Errorf("LLM API: unreadable response: %w", err))
	}
	u := sdk.Usage{InputTokens: resp.Usage.PromptTokens, OutputTokens: resp.Usage.CompletionTokens}
	record(u)
	if len(resp.Choices) == 0 {
		return answer{}, sdk.Retryable(errors.New("the model gave no answer"))
	}
	ch := resp.Choices[0]
	switch {
	case ch.FinishReason == "length":
		return answer{}, sdk.Permanent(fmt.Errorf("the answer was cut off at maxTokens (%d); raise maxTokens", r.MaxTokens))
	case ch.FinishReason == "content_filter" || (ch.Message.Refusal != nil && *ch.Message.Refusal != ""):
		return answer{}, sdk.Permanent(errors.New("the model declined the request"))
	case ch.Message.Content == nil || *ch.Message.Content == "":
		return answer{}, sdk.Retryable(fmt.Errorf("the model gave no text answer (finish reason %q)", ch.FinishReason))
	}
	return answer{text: *ch.Message.Content, usage: u}, nil
}

// openAIError extracts {"error":{"message","type"|"code"}}; some compatible
// servers send {"error":"..."}.
func openAIError(raw []byte) string {
	var e struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && len(e.Error) > 0 {
		var obj struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		}
		if json.Unmarshal(e.Error, &obj) == nil && obj.Message != "" {
			return strings.TrimPrefix(obj.Type+": ", ": ") + truncate(obj.Message, 300)
		}
		var s string
		if json.Unmarshal(e.Error, &s) == nil && s != "" {
			return truncate(s, 300)
		}
	}
	return truncate(strings.TrimSpace(string(raw)), 300)
}
