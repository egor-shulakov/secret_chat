package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Completer is the single method the generation pipeline needs from an LLM.
type Completer interface {
	Complete(ctx context.Context, messages []ChatMessage) (string, error)
}

// BudgetedCompleter is implemented by clients that accept a per-request
// completion-token budget. The engine uses it to scale max_tokens with the
// number of cover words instead of relying on one small fixed limit.
type BudgetedCompleter interface {
	CompleteWithMaxTokens(ctx context.Context, messages []ChatMessage, maxTokens int) (string, error)
}

// truncatedResponseError signals that the provider stopped because it ran out
// of completion tokens (finish_reason=length). It is never treated as a valid
// cover; the engine uses it to retry with a larger token budget.
type truncatedResponseError struct {
	FinishReason string
	Partial      string
}

func (e *truncatedResponseError) Error() string {
	if strings.TrimSpace(e.Partial) == "" {
		return fmt.Sprintf("LLM returned an empty message (finish_reason=%s)", e.FinishReason)
	}
	return fmt.Sprintf(
		"LLM response was truncated (finish_reason=%s) after %d word(s); the max_tokens budget was too small",
		e.FinishReason, len(strings.Fields(e.Partial)),
	)
}

func isLengthFinishReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "length", "max_tokens", "max_output_tokens":
		return true
	default:
		return false
	}
}

// ChatMessage is one OpenAI-compatible chat message.
type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// OpenAIClient is a small stdlib-only client for any OpenAI-compatible
// /chat/completions endpoint (OpenAI, Gemini compat, Ollama, OpenRouter, ...).
type OpenAIClient struct {
	endpoint    string
	apiKey      string
	model       string
	temperature float64
	maxTokens   int
	httpClient  *http.Client
}

func NewOpenAIClient(cfg Config) *OpenAIClient {
	timeout := cfg.LLMTimeout
	if timeout <= 0 {
		timeout = defaultTimeoutS * time.Second
	}
	return &OpenAIClient{
		endpoint:    chatCompletionsURL(cfg.LLMBaseURL),
		apiKey:      cfg.LLMAPIKey,
		model:       cfg.LLMModel,
		temperature: cfg.LLMTemperature,
		maxTokens:   cfg.LLMMaxTokens,
		httpClient:  &http.Client{Timeout: timeout},
	}
}

func chatCompletionsURL(baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = defaultBaseURL
	}
	if strings.HasSuffix(strings.ToLower(base), "/chat/completions") {
		return base
	}
	return base + "/chat/completions"
}

type chatCompletionRequest struct {
	Model       string        `json:"model"`
	Messages    []ChatMessage `json:"messages"`
	Temperature float64       `json:"temperature"`
	MaxTokens   int           `json:"max_tokens,omitempty"`
	Stream      bool          `json:"stream"`
}

type chatCompletionResponse struct {
	Choices []struct {
		Message struct {
			Content json.RawMessage `json:"content"`
			Refusal *string         `json:"refusal"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Error *providerError `json:"error"`
}

type providerError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    any    `json:"code"`
}

func (c *OpenAIClient) Complete(ctx context.Context, messages []ChatMessage) (string, error) {
	return c.complete(ctx, messages, c.maxTokens)
}

// CompleteWithMaxTokens sends the request with an explicit completion-token
// allowance chosen by the engine for this cover's word count.
func (c *OpenAIClient) CompleteWithMaxTokens(ctx context.Context, messages []ChatMessage, maxTokens int) (string, error) {
	if maxTokens < 1 {
		maxTokens = c.maxTokens
	}
	return c.complete(ctx, messages, maxTokens)
}

func (c *OpenAIClient) complete(ctx context.Context, messages []ChatMessage, maxTokens int) (string, error) {
	payload := chatCompletionRequest{
		Model:       c.model,
		Messages:    messages,
		Temperature: c.temperature,
		MaxTokens:   maxTokens,
		Stream:      false,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build request for %q: %w", c.endpoint, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "StegaChat/1.0")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not reach LLM endpoint: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", fmt.Errorf("read LLM response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("LLM endpoint returned %s", describeProviderError(resp.StatusCode, respBody))
	}

	var parsed chatCompletionResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		snippet := truncateRunes(collapseWhitespace(string(respBody)), 180)
		return "", fmt.Errorf("LLM endpoint returned invalid JSON (HTTP %d): %s", resp.StatusCode, snippet)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return "", fmt.Errorf("LLM endpoint error: %s", truncateRunes(parsed.Error.Message, 280))
	}
	if len(parsed.Choices) == 0 {
		return "", fmt.Errorf("LLM response contained no choices")
	}

	choice := parsed.Choices[0]
	content, err := extractMessageContent(choice.Message.Content)
	if err != nil {
		return "", fmt.Errorf("decode LLM message content: %w", err)
	}
	if isLengthFinishReason(choice.FinishReason) {
		return "", &truncatedResponseError{FinishReason: choice.FinishReason, Partial: content}
	}
	if strings.TrimSpace(content) == "" {
		if choice.Message.Refusal != nil && strings.TrimSpace(*choice.Message.Refusal) != "" {
			return "", fmt.Errorf("LLM refused the request: %s", truncateRunes(*choice.Message.Refusal, 280))
		}
		if choice.FinishReason != "" {
			return "", fmt.Errorf("LLM returned an empty message (finish_reason=%s)", choice.FinishReason)
		}
		return "", fmt.Errorf("LLM returned an empty message")
	}
	return content, nil
}

// extractMessageContent accepts a normal string, null, or an array of
// {type, text} content parts that some compatible gateways return.
func extractMessageContent(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err == nil {
		return text, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &parts); err == nil {
		var b strings.Builder
		for _, part := range parts {
			b.WriteString(part.Text)
		}
		return b.String(), nil
	}
	return "", fmt.Errorf("unexpected content shape")
}

func describeProviderError(status int, body []byte) string {
	detail := ""
	var envelope struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(body, &envelope) == nil {
		if len(envelope.Error) > 0 {
			var nested providerError
			if json.Unmarshal(envelope.Error, &nested) == nil && nested.Message != "" {
				detail = nested.Message
			}
			if detail == "" {
				var simple string
				if json.Unmarshal(envelope.Error, &simple) == nil {
					detail = simple
				}
			}
		}
		if detail == "" && envelope.Message != "" {
			detail = envelope.Message
		}
	}
	if detail == "" {
		detail = collapseWhitespace(string(body))
	}
	detail = truncateRunes(detail, 280)
	if detail == "" {
		detail = http.StatusText(status)
	}
	return fmt.Sprintf("HTTP %d: %s", status, detail)
}
