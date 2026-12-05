package skills

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type stubTool struct {
	name   string
	risk   RiskLevel
	schema map[string]any
	fn     func(ctx context.Context, args map[string]any) (map[string]any, error)
}

func (s stubTool) Name() string                     { return s.name }
func (s stubTool) Description() string              { return "stub " + s.name }
func (s stubTool) ParametersSchema() map[string]any { return s.schema }
func (s stubTool) Risk() RiskLevel                  { return s.risk }
func (s stubTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	return s.fn(ctx, args)
}

func TestRegistryValidationTruncationAndHighRiskGuard(t *testing.T) {
	reg := NewRegistry(RegistryOptions{
		MaxResultChars:  20,
		ConfirmHighRisk: true,
		DefaultTimeout:  100 * time.Millisecond,
	})

	_ = reg.Register(stubTool{
		name: "long_output",
		risk: RiskSafe,
		schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string"},
			},
			"required": []string{"query"},
		},
		fn: func(_ context.Context, _ map[string]any) (map[string]any, error) {
			return map[string]any{"text": strings.Repeat("甲", 50)}, nil
		},
	})
	_ = reg.Register(stubTool{
		name: "reboot_server",
		risk: RiskHigh,
		fn: func(_ context.Context, _ map[string]any) (map[string]any, error) {
			return map[string]any{"ok": true}, nil
		},
	})

	if _, err := reg.Execute(context.Background(), "long_output", map[string]any{}); err == nil {
		t.Fatalf("expected missing required parameter error")
	}

	out, err := reg.Execute(context.Background(), "long_output", map[string]any{"query": "hi"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := len([]rune(out["text"].(string))); got > 21 {
		t.Fatalf("expected truncated output <= 21 runes, got %d", got)
	}

	if _, err := reg.Execute(context.Background(), "reboot_server", map[string]any{}); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("expected ErrConfirmationRequired, got %v", err)
	}
	if out, err := reg.Execute(context.Background(), "reboot_server", map[string]any{"confirmed": true}); err != nil || out["ok"] != true {
		t.Fatalf("expected confirmed high-risk call to succeed, got out=%v err=%v", out, err)
	}

	if len(reg.GeminiTools()) != 1 || len(reg.GeminiTools()[0].FunctionDeclarations) != 2 {
		t.Fatalf("expected 2 exported Gemini tools")
	}
	if len(reg.OpenAITools()) != 2 {
		t.Fatalf("expected 2 exported OpenAI tools")
	}
}
