package tts

import (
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

type HTTPSynthesizer struct {
	provider   string
	endpoint   string
	apiKey     string
	voice      string
	rate       string
	pitch      string
	httpClient *http.Client
}

func NewHTTPSynthesizer(cfg config.TTSConfig) (*HTTPSynthesizer, error) {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return nil, fmt.Errorf("http tts endpoint is required")
	}
	voice := strings.TrimSpace(cfg.Voice)
	if voice == "" {
		voice = "zh-CN-XiaoxiaoNeural"
	}
	return &HTTPSynthesizer{
		provider: strings.ToLower(strings.TrimSpace(cfg.Provider)),
		endpoint: endpoint,
		apiKey:   strings.TrimSpace(cfg.APIKey),
		voice:    voice,
		rate:     strings.TrimSpace(cfg.Rate),
		pitch:    strings.TrimSpace(cfg.Pitch),
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}, nil
}

func (h *HTTPSynthesizer) Synthesize(ctx context.Context, text string, onPCM24k func([]byte)) error {
	cleaned := strings.TrimSpace(text)
	if cleaned == "" {
		return nil
	}

	var payload map[string]any
	if h.provider == "openai_tts" {
		payload = map[string]any{
			"model":           "tts-1",
			"input":           cleaned,
			"voice":           h.voice,
			"response_format": "pcm",
		}
	} else {
		payload = map[string]any{
			"text":   cleaned,
			"voice":  h.voice,
			"rate":   h.rate,
			"pitch":  h.pitch,
			"format": "pcm_24k",
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal http tts payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return fmt.Errorf("build http tts request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if h.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+h.apiKey)
	}

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("http tts request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("http tts status %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("read http tts response: %w", err)
	}
	if len(raw) == 0 {
		return fmt.Errorf("http tts returned empty audio")
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "audio/mpeg") || strings.Contains(ct, "audio/mp3") {
		return DecodeMP3ToPCM24kMono(ctx, raw, onPCM24k)
	}

	if pcm, sampleRate, channels, isWAV := StripWAVHeaderIfPresent(raw); isWAV {
		if channels == 2 {
			pcm = stereoS16ToMono(pcm)
		}
		if sampleRate != TargetSampleRate {
			pcm = resampleS16MonoLinear(pcm, sampleRate, TargetSampleRate)
		}
		if len(pcm) > 0 && onPCM24k != nil {
			onPCM24k(pcm)
		}
		return nil
	}

	if onPCM24k != nil {
		onPCM24k(raw)
	}
	return nil
}
