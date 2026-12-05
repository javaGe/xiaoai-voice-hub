package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/genai"
)

type RiskLevel int

const (
	RiskSafe RiskLevel = iota
	RiskMedium
	RiskHigh
)

func (r RiskLevel) String() string {
	switch r {
	case RiskSafe:
		return "safe"
	case RiskMedium:
		return "medium"
	case RiskHigh:
		return "high"
	default:
		return "unknown"
	}
}

var ErrConfirmationRequired = errors.New("high-risk tool requires voice confirmation")

type Tool interface {
	Name() string
	Description() string
	ParametersSchema() map[string]any
	Risk() RiskLevel
	Execute(ctx context.Context, args map[string]any) (map[string]any, error)
}

type RegistryOptions struct {
	MaxResultChars  int
	ConfirmHighRisk bool
	DefaultTimeout  time.Duration
}

type Registry struct {
	mu              sync.RWMutex
	tools           map[string]Tool
	maxResultChars  int
	confirmHighRisk bool
	defaultTimeout  time.Duration
}

func NewRegistry(opts RegistryOptions) *Registry {
	if opts.MaxResultChars <= 0 {
		opts.MaxResultChars = 600
	}
	if opts.DefaultTimeout <= 0 {
		opts.DefaultTimeout = 15 * time.Second
	}
	return &Registry{
		tools:           make(map[string]Tool),
		maxResultChars:  opts.MaxResultChars,
		confirmHighRisk: opts.ConfirmHighRisk,
		defaultTimeout:  opts.DefaultTimeout,
	}
}

func (r *Registry) Register(tool Tool) error {
	if tool == nil || strings.TrimSpace(tool.Name()) == "" {
		return errors.New("tool and tool name must not be empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	name := tool.Name()
	if _, exists := r.tools[name]; exists {
		return fmt.Errorf("duplicate tool name %q", name)
	}
	r.tools[name] = tool
	return nil
}

func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	tool, ok := r.tools[name]
	return tool, ok
}

func (r *Registry) List() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	result := make([]Tool, 0, len(names))
	for _, name := range names {
		result = append(result, r.tools[name])
	}
	return result
}

// Execute invokes a registered tool with timeout, risk check, and output truncation.
func (r *Registry) Execute(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	tool, ok := r.Get(name)
	if !ok {
		return map[string]any{"error": fmt.Sprintf("unsupported tool: %s", name)}, fmt.Errorf("unsupported tool: %s", name)
	}

	if tool.Risk() == RiskHigh && r.confirmHighRisk {
		confirmed, _ := args["confirmed"].(bool)
		if !confirmed {
			return map[string]any{
				"status":  "confirmation_required",
				"message": fmt.Sprintf("操作 %s 属于高风险操作，请先向用户语音确认后再重新调用并设置 confirmed=true。", name),
			}, ErrConfirmationRequired
		}
	}

	if err := validateRequiredArgs(tool.ParametersSchema(), args); err != nil {
		return map[string]any{"error": err.Error()}, err
	}

	execCtx, cancel := context.WithTimeout(ctx, r.defaultTimeout)
	defer cancel()

	res, err := tool.Execute(execCtx, args)
	if err != nil {
		return map[string]any{"error": truncateRunes(err.Error(), r.maxResultChars)}, err
	}
	return truncateResultMap(res, r.maxResultChars), nil
}

// GeminiTools exports all registered tools as Google GenAI FunctionDeclarations.
func (r *Registry) GeminiTools() []*genai.Tool {
	tools := r.List()
	if len(tools) == 0 {
		return nil
	}
	decls := make([]*genai.FunctionDeclaration, 0, len(tools))
	for _, tool := range tools {
		decls = append(decls, &genai.FunctionDeclaration{
			Name:        tool.Name(),
			Description: tool.Description(),
			Parameters:  jsonSchemaToGenaiSchema(tool.ParametersSchema()),
		})
	}
	return []*genai.Tool{{FunctionDeclarations: decls}}
}

// OpenAITools exports all registered tools as OpenAI-compatible tool definitions.
func (r *Registry) OpenAITools() []map[string]any {
	tools := r.List()
	out := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		params := tool.ParametersSchema()
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        tool.Name(),
				"description": tool.Description(),
				"parameters":  params,
			},
		})
	}
	return out
}

func validateRequiredArgs(schema map[string]any, args map[string]any) error {
	if schema == nil {
		return nil
	}
	reqRaw, ok := schema["required"]
	if !ok {
		return nil
	}
	switch req := reqRaw.(type) {
	case []string:
		for _, field := range req {
			if args == nil || args[field] == nil {
				return fmt.Errorf("missing required parameter %q", field)
			}
		}
	case []any:
		for _, item := range req {
			field, _ := item.(string)
			if field != "" && (args == nil || args[field] == nil) {
				return fmt.Errorf("missing required parameter %q", field)
			}
		}
	}
	return nil
}

func jsonSchemaToGenaiSchema(raw map[string]any) *genai.Schema {
	if raw == nil {
		return &genai.Schema{Type: genai.TypeObject}
	}
	schema := &genai.Schema{}
	if typeName, _ := raw["type"].(string); typeName != "" {
		switch strings.ToLower(typeName) {
		case "object":
			schema.Type = genai.TypeObject
		case "string":
			schema.Type = genai.TypeString
		case "integer":
			schema.Type = genai.TypeInteger
		case "number":
			schema.Type = genai.TypeNumber
		case "boolean":
			schema.Type = genai.TypeBoolean
		case "array":
			schema.Type = genai.TypeArray
		}
	}
	if desc, _ := raw["description"].(string); desc != "" {
		schema.Description = desc
	}
	if props, ok := raw["properties"].(map[string]any); ok {
		schema.Properties = make(map[string]*genai.Schema, len(props))
		for key, val := range props {
			if child, ok := val.(map[string]any); ok {
				schema.Properties[key] = jsonSchemaToGenaiSchema(child)
			}
		}
	}
	if req, ok := raw["required"].([]string); ok {
		schema.Required = append([]string(nil), req...)
	}
	return schema
}

func truncateResultMap(res map[string]any, maxChars int) map[string]any {
	if res == nil {
		return map[string]any{}
	}
	encoded, err := json.Marshal(res)
	if err == nil && len([]rune(string(encoded))) <= maxChars {
		return res
	}
	out := make(map[string]any, len(res))
	for key, val := range res {
		if text, ok := val.(string); ok {
			out[key] = truncateRunes(text, maxChars)
		} else {
			out[key] = val
		}
	}
	return out
}

func truncateRunes(text string, maxChars int) string {
	runes := []rune(text)
	if maxChars <= 0 || len(runes) <= maxChars {
		return text
	}
	return string(runes[:maxChars]) + "…"
}
