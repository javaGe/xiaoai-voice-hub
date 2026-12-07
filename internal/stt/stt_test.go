package stt

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
)

func TestWrapPCM16kWAV(t *testing.T) {
	pcm := make([]byte, 3200)
	wav := WrapPCM16kWAV(pcm)
	if len(wav) != 44+len(pcm) {
		t.Fatalf("expected length %d, got %d", 44+len(pcm), len(wav))
	}
	if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[36:40]) != "data" {
		t.Fatalf("invalid wav headers")
	}
	if got := binary.LittleEndian.Uint32(wav[24:28]); got != 16000 {
		t.Fatalf("expected 16000 sample rate, got %d", got)
	}
	if got := binary.LittleEndian.Uint32(wav[40:44]); got != uint32(len(pcm)) {
		t.Fatalf("expected data chunk size %d, got %d", len(pcm), got)
	}
}

func TestCleanTranscript(t *testing.T) {
	raw := "<|zh|><|NEUTRAL|><|Speech|><|woitn|> 今天天气怎么样？\n"
	if got := CleanTranscript(raw); got != "今天天气怎么样？" {
		t.Fatalf("unexpected cleaned transcript: %q", got)
	}
}

func TestHTTPClientTranscribe(t *testing.T) {
	var receivedWavLen int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			t.Errorf("missing multipart file: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		defer file.Close()
		data, _ := io.ReadAll(file)
		receivedWavLen = len(data)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"text": "<|zh|><|NEUTRAL|>切换语音模式",
		})
	}))
	defer srv.Close()

	client, err := NewTranscriber(config.STTConfig{
		Provider:  "sensevoice_local",
		Endpoint:  srv.URL,
		Language:  "auto",
		TimeoutMs: 3000,
	})
	if err != nil {
		t.Fatalf("NewTranscriber failed: %v", err)
	}

	text, err := client.Transcribe(context.Background(), make([]byte, 6400))
	if err != nil {
		t.Fatalf("Transcribe failed: %v", err)
	}
	if text != "切换语音模式" {
		t.Fatalf("expected 切换语音模式, got %q", text)
	}
	if receivedWavLen != 6444 {
		t.Fatalf("expected 6444 WAV bytes, got %d", receivedWavLen)
	}
}
