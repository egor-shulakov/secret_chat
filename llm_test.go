package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestChatCompletionsURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://api.openai.com/v1", "https://api.openai.com/v1/chat/completions"},
		{"https://api.openai.com/v1/", "https://api.openai.com/v1/chat/completions"},
		{"https://generativelanguage.googleapis.com/v1beta/openai", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions"},
		{"http://localhost:11434/v1", "http://localhost:11434/v1/chat/completions"},
		{"https://openrouter.ai/api/v1", "https://openrouter.ai/api/v1/chat/completions"},
		{"https://example.test/v1/chat/completions", "https://example.test/v1/chat/completions"},
		{"https://example.test/v1/chat/completions/", "https://example.test/v1/chat/completions"},
		{"", defaultBaseURL + "/chat/completions"},
	}
	for _, tc := range cases {
		if got := chatCompletionsURL(tc.in); got != tc.want {
			t.Errorf("chatCompletionsURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestOpenAIClientComplete(t *testing.T) {
	var gotPath, gotAuth, gotContentType, gotUserAgent string
	var gotReq chatCompletionRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		gotUserAgent = r.Header.Get("User-Agent")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"Maybe\neveryone"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	cfg := Config{
		LLMAPIKey:      "test-key",
		LLMBaseURL:     srv.URL + "/v1/",
		LLMModel:       "test-model",
		LLMTimeout:     3 * time.Second,
		LLMTemperature: 0.3,
		LLMMaxTokens:   128,
	}
	client := NewOpenAIClient(cfg)
	got, err := client.Complete(context.Background(), []ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "hi"},
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got != "Maybe\neveryone" {
		t.Fatalf("content = %q", got)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("path = %q", gotPath)
	}
	if gotAuth != "Bearer test-key" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if !strings.HasPrefix(gotContentType, "application/json") {
		t.Errorf("Content-Type = %q", gotContentType)
	}
	if gotUserAgent != "StegaChat/1.0" {
		t.Errorf("User-Agent = %q", gotUserAgent)
	}
	if gotReq.Model != "test-model" || gotReq.Temperature != 0.3 || gotReq.MaxTokens != 128 || gotReq.Stream {
		t.Errorf("request payload = %+v", gotReq)
	}
	if len(gotReq.Messages) != 2 || gotReq.Messages[0].Content != "sys" || gotReq.Messages[1].Content != "hi" {
		t.Errorf("messages = %+v", gotReq.Messages)
	}
}

func TestOpenAIClientFullEndpointAndNoKey(t *testing.T) {
	var gotPath, gotAuth string
	var authSeen bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_, authSeen = r.Header["Authorization"]
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	client := NewOpenAIClient(Config{
		LLMBaseURL: srv.URL + "/v1/chat/completions",
		LLMModel:   "local-model",
		LLMTimeout: 2 * time.Second,
	})
	got, err := client.Complete(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}})
	if err != nil || got != "ok" {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("path = %q, want no duplicate /chat/completions", gotPath)
	}
	if authSeen || gotAuth != "" {
		t.Errorf("keyless request should not send Authorization, got %q", gotAuth)
	}
}

func TestOpenAIClientContentParts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"text","text":"Maybe\n"},{"type":"text","text":"everyone"}]},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	client := NewOpenAIClient(Config{LLMBaseURL: srv.URL, LLMModel: "m", LLMTimeout: 2 * time.Second})
	got, err := client.Complete(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got != "Maybe\neveryone" {
		t.Fatalf("content = %q", got)
	}
}

func TestOpenAIClientCompleteWithMaxTokens(t *testing.T) {
	var gotMaxTokens int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatCompletionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		gotMaxTokens = req.MaxTokens
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Maybe\neveryone"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	client := NewOpenAIClient(Config{LLMBaseURL: srv.URL, LLMModel: "m", LLMMaxTokens: 512, LLMTimeout: 2 * time.Second})
	got, err := client.CompleteWithMaxTokens(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}}, 2336)
	if err != nil {
		t.Fatalf("CompleteWithMaxTokens: %v", err)
	}
	if got != "Maybe\neveryone" {
		t.Fatalf("content = %q", got)
	}
	if gotMaxTokens != 2336 {
		t.Fatalf("request max_tokens = %d, want per-request budget 2336", gotMaxTokens)
	}

	// A non-positive override falls back to the configured allowance.
	if _, err := client.CompleteWithMaxTokens(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}}, 0); err != nil {
		t.Fatalf("CompleteWithMaxTokens fallback: %v", err)
	}
	if gotMaxTokens != 512 {
		t.Fatalf("fallback request max_tokens = %d, want configured 512", gotMaxTokens)
	}
}

func TestOpenAIClientTruncatedResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Still\nexperiencing\ncontainer\nrestarts\nevery\ntime\nmy\nenvironment\nspins"},"finish_reason":"length"}]}`))
	}))
	defer srv.Close()

	client := NewOpenAIClient(Config{LLMBaseURL: srv.URL, LLMModel: "m", LLMMaxTokens: 512, LLMTimeout: 2 * time.Second})
	_, err := client.Complete(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}})
	if err == nil {
		t.Fatal("expected truncation error instead of silently returning a partial cover")
	}
	var truncated *truncatedResponseError
	if !errors.As(err, &truncated) {
		t.Fatalf("error type = %T, want *truncatedResponseError: %v", err, err)
	}
	if truncated.FinishReason != "length" || !strings.Contains(truncated.Partial, "environment") {
		t.Fatalf("truncated error = %+v", truncated)
	}
	if !strings.Contains(err.Error(), "truncated") || !strings.Contains(err.Error(), "9 word") {
		t.Fatalf("error message = %q", err)
	}
}

func TestIsLengthFinishReason(t *testing.T) {
	for _, reason := range []string{"length", "LENGTH", " max_tokens ", "MAX_TOKENS", "max_output_tokens"} {
		if !isLengthFinishReason(reason) {
			t.Errorf("isLengthFinishReason(%q) = false, want true", reason)
		}
	}
	for _, reason := range []string{"", "stop", "content_filter", "tool_calls"} {
		if isLengthFinishReason(reason) {
			t.Errorf("isLengthFinishReason(%q) = true, want false", reason)
		}
	}
}

func TestOpenAIClientErrors(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantSub string
	}{
		{
			"structured provider error",
			429,
			`{"error":{"message":"Rate limited","type":"rate_limit_error"}}`,
			"HTTP 429: Rate limited",
		},
		{
			"string provider error",
			401,
			`{"error":"Incorrect API key provided"}`,
			"HTTP 401: Incorrect API key provided",
		},
		{
			"plain text gateway error",
			502,
			`<html><body>Bad Gateway</body></html>`,
			"HTTP 502: <html><body>Bad Gateway</body></html>",
		},
		{
			"empty error body",
			503,
			``,
			"HTTP 503: Service Unavailable",
		},
		{
			"invalid JSON with 200",
			200,
			`not json`,
			"invalid JSON (HTTP 200)",
		},
		{
			"no choices",
			200,
			`{"choices":[]}`,
			"no choices",
		},
		{
			"error object with 200",
			200,
			`{"error":{"message":"quota exhausted"}}`,
			"LLM endpoint error: quota exhausted",
		},
		{
			"empty content with finish reason",
			200,
			`{"choices":[{"message":{"content":""},"finish_reason":"length"}]}`,
			"empty message (finish_reason=length)",
		},
		{
			"refusal",
			200,
			`{"choices":[{"message":{"content":null,"refusal":"I cannot help with that"},"finish_reason":"stop"}]}`,
			"LLM refused the request: I cannot help with that",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			client := NewOpenAIClient(Config{
				LLMAPIKey:  "super-secret-key",
				LLMBaseURL: srv.URL,
				LLMModel:   "m",
				LLMTimeout: 2 * time.Second,
			})
			_, err := client.Complete(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}})
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err, tc.wantSub)
			}
			if strings.Contains(err.Error(), "super-secret-key") {
				t.Fatalf("error leaked API key: %q", err)
			}
		})
	}
}

func TestOpenAIClientUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	base := srv.URL
	srv.Close()

	client := NewOpenAIClient(Config{LLMBaseURL: base, LLMModel: "m", LLMTimeout: 500 * time.Millisecond})
	_, err := client.Complete(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}})
	if err == nil || !strings.Contains(err.Error(), "could not reach LLM endpoint") {
		t.Fatalf("error = %v, want unreachable endpoint error", err)
	}
}

func ExampleNewOpenAIClient() {
	client := NewOpenAIClient(Config{
		LLMAPIKey:      "sk-...",
		LLMBaseURL:     "https://api.openai.com/v1",
		LLMModel:       "gpt-4o-mini",
		LLMTimeout:     45 * time.Second,
		LLMTemperature: 0.8,
		LLMMaxTokens:   256,
	})
	fmt.Println(strings.HasSuffix(client.endpoint, "/chat/completions"))
	// Output: true
}
