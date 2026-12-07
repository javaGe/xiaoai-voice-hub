package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
)

func TestOpenAICompatClientHermesStream(t *testing.T) {
	var gotAuth string
	var gotSessionKey string
	var gotSessionID string
	var gotReasoningEffort string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotSessionKey = r.Header.Get("X-Hermes-Session-Key")
		gotSessionID = r.Header.Get("X-Hermes-Session-Id")
		var payload struct {
			ModelOptions map[string]any `json:"model_options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err == nil && payload.ModelOptions != nil {
			if v, ok := payload.ModelOptions["reasoning_effort"].(string); ok {
				gotReasoningEffort = v
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		chunks := []string{"你好，", "我是", "Hermes助手。"}
		for _, part := range chunks {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", part)
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer srv.Close()

	client, err := NewProvider(config.AgentConfig{
		Provider:        "hermes",
		Endpoint:        srv.URL,
		APIKey:          "test-token",
		Model:           "hermes-agent",
		SessionKey:      "xiaoai-home",
		ReasoningEffort: "low",
		TimeoutSec:      5,
	})
	if err != nil {
		t.Fatalf("NewProvider failed: %v", err)
	}

	var deltas []string
	full, err := client.StreamReply(context.Background(), "xiaoai-home-1", "请口语化回答", nil, "你好", StreamCallbacks{
		OnDelta: func(delta string) {
			deltas = append(deltas, delta)
		},
	})
	if err != nil {
		t.Fatalf("StreamReply failed: %v", err)
	}
	if gotAuth != "Bearer test-token" {
		t.Fatalf("unexpected auth header: %q", gotAuth)
	}
	if gotSessionKey != "xiaoai-home" {
		t.Fatalf("unexpected session key header: %q", gotSessionKey)
	}
	if gotSessionID != "xiaoai-home-1" {
		t.Fatalf("unexpected session id header: %q", gotSessionID)
	}
	if gotReasoningEffort != "low" {
		t.Fatalf("unexpected reasoning_effort: %q", gotReasoningEffort)
	}
	if full != "你好，我是Hermes助手。" {
		t.Fatalf("unexpected full reply: %q", full)
	}
	if strings.Join(deltas, "") != full {
		t.Fatalf("deltas mismatch: %v", deltas)
	}
}

func TestOpenAICompatClientNonStreamingFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"已帮你记好了。"}}]}`))
	}))
	defer srv.Close()

	client, err := NewProvider(config.AgentConfig{
		Provider: "openai_compat",
		Endpoint: srv.URL,
		Model:    "gpt-test",
	})
	if err != nil {
		t.Fatalf("NewProvider failed: %v", err)
	}
	full, err := client.StreamReply(context.Background(), "", "", nil, "记一下", StreamCallbacks{})
	if err != nil {
		t.Fatalf("StreamReply failed: %v", err)
	}
	if full != "已帮你记好了。" {
		t.Fatalf("unexpected reply: %q", full)
	}
}
