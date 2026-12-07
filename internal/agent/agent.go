package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
)

type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type StreamCallbacks struct {
	OnDelta func(delta string)
}

type Provider interface {
	StreamReply(
		ctx context.Context,
		sessionKey string,
		systemPrompt string,
		history []ChatMessage,
		userText string,
		cb StreamCallbacks,
	) (string, error)
}

type OpenAICompatClient struct {
	provider        string
	endpoint        string
	apiKey          string
	model           string
	baseSessionKey  string
	reasoningEffort string
	httpClient      *http.Client
}

func NewProvider(cfg config.AgentConfig) (Provider, error) {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return nil, fmt.Errorf("agent endpoint is required")
	}
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = "hermes-agent"
	}
	return &OpenAICompatClient{
		provider:        strings.ToLower(strings.TrimSpace(cfg.Provider)),
		endpoint:        endpoint,
		apiKey:          strings.TrimSpace(cfg.APIKey),
		model:           model,
		baseSessionKey:  strings.TrimSpace(cfg.SessionKey),
		reasoningEffort: strings.TrimSpace(cfg.ReasoningEffort),
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}, nil
}

func (c *OpenAICompatClient) StreamReply(
	ctx context.Context,
	sessionKey string,
	systemPrompt string,
	history []ChatMessage,
	userText string,
	cb StreamCallbacks,
) (string, error) {
	messages := make([]ChatMessage, 0, len(history)+2)
	if trimmed := strings.TrimSpace(systemPrompt); trimmed != "" {
		messages = append(messages, ChatMessage{Role: "system", Content: trimmed})
	}
	// Hermes manages persistent memory server-side via X-Hermes-Session-Key, so avoid duplicating full history
	// unless no session key is provided.
	if c.provider != "hermes" || strings.TrimSpace(sessionKey) == "" {
		messages = append(messages, history...)
	}
	messages = append(messages, ChatMessage{Role: "user", Content: userText})

	reqPayload := map[string]any{
		"model":    c.model,
		"messages": messages,
		"stream":   true,
	}
	if c.provider == "hermes" && c.reasoningEffort != "" {
		reqPayload["model_options"] = map[string]any{
			"reasoning_effort": c.reasoningEffort,
		}
	}
	payloadBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return "", fmt.Errorf("marshal agent request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payloadBytes))
	if err != nil {
		return "", fmt.Errorf("build agent request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	if c.provider == "hermes" {
		activeSessionID := strings.TrimSpace(sessionKey)
		scopeKey := c.baseSessionKey
		if scopeKey == "" {
			scopeKey = activeSessionID
		}
		if scopeKey != "" {
			req.Header.Set("X-Hermes-Session-Key", scopeKey)
		}
		if activeSessionID != "" {
			req.Header.Set("X-Hermes-Session-Id", activeSessionID)
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("agent request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("agent server status %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "application/json") {
		return parseNonStreamingJSON(resp.Body, cb)
	}
	return parseSSEStream(ctx, resp.Body, cb)
}

func parseNonStreamingJSON(body io.Reader, cb StreamCallbacks) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(body, 2<<20))
	if err != nil {
		return "", fmt.Errorf("read agent json response: %w", err)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("parse agent json response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return "", nil
	}
	content := parsed.Choices[0].Message.Content
	if content != "" && cb.OnDelta != nil {
		cb.OnDelta(content)
	}
	return content, nil
}

func parseSSEStream(ctx context.Context, body io.Reader, cb StreamCallbacks) (string, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 16*1024), 1024*1024)

	var full strings.Builder
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return full.String(), err
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			break
		}

		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta.Content
		if delta == "" {
			delta = chunk.Choices[0].Message.Content
		}
		if delta != "" {
			full.WriteString(delta)
			if cb.OnDelta != nil {
				cb.OnDelta(delta)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return full.String(), ctx.Err()
		}
		return full.String(), fmt.Errorf("read agent sse stream: %w", err)
	}
	return full.String(), nil
}
