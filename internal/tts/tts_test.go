package tts

import (
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
)

func TestGenerateSecMSGECFormat(t *testing.T) {
	token := GenerateSecMSGEC(time.Unix(1735689600, 0).UTC())
	if len(token) != 64 {
		t.Fatalf("expected 64-char SHA-256 hex, got %d (%q)", len(token), token)
	}
	for _, r := range token {
		if !((r >= '0' && r <= '9') || (r >= 'A' && r <= 'F')) {
			t.Fatalf("expected uppercase hex token, got %q", token)
		}
	}
}

func TestStereoS16ToMono(t *testing.T) {
	stereo := make([]byte, 8)
	binary.LittleEndian.PutUint16(stereo[0:2], uint16(1000))
	binary.LittleEndian.PutUint16(stereo[2:4], uint16(3000))
	binary.LittleEndian.PutUint16(stereo[4:6], uint16(uint16(0xFC18))) // -1000
	binary.LittleEndian.PutUint16(stereo[6:8], uint16(uint16(0xF448))) // -3000

	mono := stereoS16ToMono(stereo)
	if len(mono) != 4 {
		t.Fatalf("expected 4 bytes, got %d", len(mono))
	}
	if s0 := int16(binary.LittleEndian.Uint16(mono[0:2])); s0 != 2000 {
		t.Fatalf("expected sample 0 = 2000, got %d", s0)
	}
	if s1 := int16(binary.LittleEndian.Uint16(mono[2:4])); s1 != -2000 {
		t.Fatalf("expected sample 1 = -2000, got %d", s1)
	}
}

func TestHTTPSynthesizerPCM(t *testing.T) {
	expected := make([]byte, 4800)
	for i := range expected {
		expected[i] = byte(i % 251)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(expected)
	}))
	defer srv.Close()

	synth, err := NewHTTPSynthesizer(config.TTSConfig{
		Provider: "http_tts",
		Endpoint: srv.URL,
		Voice:    "zh-CN-XiaoxiaoNeural",
	})
	if err != nil {
		t.Fatalf("NewHTTPSynthesizer failed: %v", err)
	}

	var got []byte
	if err := synth.Synthesize(context.Background(), "测试语音", func(chunk []byte) {
		got = append(got, chunk...)
	}); err != nil {
		t.Fatalf("Synthesize failed: %v", err)
	}
	if len(got) != len(expected) {
		t.Fatalf("expected %d bytes, got %d", len(expected), len(got))
	}
}
