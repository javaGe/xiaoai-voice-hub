package geminilive

import (
	"context"
	"testing"

	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/config"
)

func TestResumeHandleLifecycleAndInterruptMute(t *testing.T) {
	eng := NewEngine(config.NativeLiveEngineConfig{Model: "gemini-3.1-flash-live-preview"}, nil)

	eng.SetResumeHandle("handle-123")
	if got := eng.GetResumeHandle(); got != "handle-123" {
		t.Fatalf("expected handle-123, got %q", got)
	}

	// Interrupt while turn is active sets dropCurrentTurnAudio
	eng.turnInProgress.Store(true)
	if err := eng.Interrupt(); err != nil {
		t.Fatalf("Interrupt failed: %v", err)
	}
	if !eng.dropCurrentTurnAudio.Load() {
		t.Fatalf("expected dropCurrentTurnAudio=true after Interrupt during active turn")
	}

	// Deactivate clears resume handle and turn flags
	if err := eng.Deactivate(context.Background(), "sleep"); err != nil {
		t.Fatalf("Deactivate failed: %v", err)
	}
	if got := eng.GetResumeHandle(); got != "" {
		t.Fatalf("expected empty resume handle after Deactivate, got %q", got)
	}
	if eng.dropCurrentTurnAudio.Load() || eng.turnInProgress.Load() {
		t.Fatalf("expected turn flags cleared after Deactivate")
	}
}
