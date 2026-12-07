package speaker

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
	"github.com/javaGe/xiaoai-voice-hub/internal/gateway"
	"github.com/javaGe/xiaoai-voice-hub/internal/media"
	"github.com/javaGe/xiaoai-voice-hub/internal/skills"
)

type noopBridge struct{}

func (noopBridge) IsConnected() bool { return true }
func (noopBridge) RunShell(_ context.Context, _ string) (gateway.Response, error) {
	code := 0
	raw := json.RawMessage(`{"stdout":"","stderr":"","exit_code":0}`)
	return gateway.Response{Code: &code, Data: &raw}, nil
}

type stubProvider struct {
	dir string
}

func (p stubProvider) Name() string { return "stub" }
func (p stubProvider) Resolve(_ context.Context, query string) (*media.Track, error) {
	path := p.dir + "/song.mp3"
	_ = os.WriteFile(path, []byte("mp3"), 0o644)
	return &media.Track{
		ID:        "stub1",
		Title:     query,
		Query:     query,
		Source:    "stub",
		LocalPath: path,
		TempFile:  true,
	}, nil
}
func (p stubProvider) Related(_ context.Context, _ *media.Track, _ int) ([]string, error) {
	return nil, nil
}

func TestMediaToolRegistrationAndExecution(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir

	mgr := media.NewManager(cfg, noopBridge{}, stubProvider{dir: dir})
	defer mgr.Close()

	reg := skills.NewRegistry(skills.RegistryOptions{})
	if err := reg.Register(NewMediaTool(mgr, 10)); err != nil {
		t.Fatalf("register speaker_media: %v", err)
	}
	if len(reg.OpenAITools()) != 1 || len(reg.GeminiTools()) != 1 {
		t.Fatalf("expected speaker_media exported for both OpenAI and Gemini")
	}

	res, err := reg.Execute(context.Background(), "speaker_media", map[string]any{
		"action":      "play",
		"query":       "晴天",
		"seed_tracks": []any{"稻香", "七里香"},
	})
	if err != nil {
		t.Fatalf("execute play: %v", err)
	}
	if res["deferred_start"] != true {
		t.Fatalf("expected deferred_start=true, got %+v", res)
	}

	volRes, err := reg.Execute(context.Background(), "speaker_media", map[string]any{
		"action": "set_volume",
		"volume": float64(45),
	})
	if err != nil {
		t.Fatalf("execute set_volume: %v", err)
	}
	if volRes["volume"] != 45 {
		t.Fatalf("expected volume=45, got %+v", volRes)
	}
}
