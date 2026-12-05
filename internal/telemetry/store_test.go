package telemetry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanTranscriptText(t *testing.T) {
	if got := CleanTranscriptText("你 好 ， 世 界 ! Hello   world"); got != "你好，世界 ! Hello world" {
		t.Fatalf("unexpected cleaned text: %q", got)
	}
}

func TestStoreWritesStateAndCompactsDialogs(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(Options{
		Enabled:        true,
		DataDir:        dir,
		MaxRecords:     3,
		MaxBytes:       120,
		CaptureBackend: "usock",
		Mode:           "native_live",
		Model:          "gemini-test",
		Voice:          "Leda",
		IdleTimeoutSec: 45,
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	store.OnSpeakerConnect()
	store.OnWakeUp("kws")
	for idx := 0; idx < 6; idx++ {
		store.RecordUsage(10, 20, 30)
		store.RecordTurn("现 在 几 点", "下 午 五 点", 1200, 350, "turn_complete")
	}
	store.OnSleep("idle")

	if _, err := os.Stat(filepath.Join(dir, "state.json")); err != nil {
		t.Fatalf("expected state.json to exist: %v", err)
	}
	rawDialogs, err := os.ReadFile(filepath.Join(dir, "dialogs.jsonl"))
	if err != nil {
		t.Fatalf("read dialogs.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawDialogs)), "\n")
	if len(lines) > 4 {
		t.Fatalf("expected compacted dialogs <= 4 lines, got %d", len(lines))
	}
}
