package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseExpandsEnvAndValidatesExampleConfig(t *testing.T) {
	examplePath := filepath.Join("..", "..", "configs", "config.example.yaml")
	raw, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatalf("read example config: %v", err)
	}

	env := map[string]string{
		"XIAOAI_WS_PASSWORD": "test-ws-secret",
		"GEMINI_API_KEY":     "test-gemini-key",
		"AGENT_API_KEY":      "test-agent-key",
		"HA_TOKEN":           "test-ha-token",
	}
	lookup := func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}

	cfg, err := Parse(raw, lookup)
	if err != nil {
		t.Fatalf("parse example config: %v", err)
	}

	if cfg.Server.Port != 4399 || cfg.Server.PlayChunkMaxBytes != 8192 {
		t.Fatalf("unexpected server config: %+v", cfg.Server)
	}
	if !cfg.Auth.RequiresAuth() || !cfg.Auth.Validate("xiaoai", "test-ws-secret") {
		t.Fatalf("expected basic auth validation to succeed")
	}
	if cfg.Auth.Validate("xiaoai", "wrong") {
		t.Fatalf("expected wrong password to fail")
	}
	if cfg.Engines.NativeLive.APIKey != "test-gemini-key" {
		t.Fatalf("expected expanded GEMINI_API_KEY, got %q", cfg.Engines.NativeLive.APIKey)
	}
	if cfg.Speaker.CaptureBackend != "usock" {
		t.Fatalf("expected capture backend usock, got %q", cfg.Speaker.CaptureBackend)
	}
}

func TestParseRejectsOversizedPlayChunk(t *testing.T) {
	raw := []byte(`
server:
  port: 4399
  play_chunk_max_bytes: 16384
`)
	if _, err := Parse(raw, nil); err == nil {
		t.Fatalf("expected error when play_chunk_max_bytes exceeds 8192")
	}
}

func TestParseRejectsInvalidCaptureBackend(t *testing.T) {
	raw := []byte(`
server:
  port: 4399
speaker:
  capture_backend: alsa
`)
	if _, err := Parse(raw, nil); err == nil {
		t.Fatalf("expected error for invalid capture_backend")
	}
}

func TestParseRejectsNonLoopbackMediaControlAddr(t *testing.T) {
	raw := []byte(`
server:
  port: 4399
media:
  enabled: true
  public_base_url: "https://voice.example.com"
  control_addr: "0.0.0.0:4398"
`)
	if _, err := Parse(raw, nil); err == nil {
		t.Fatalf("expected error when media.control_addr is not loopback")
	}
}
