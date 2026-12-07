package stt

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
)

const (
	DefaultSampleRate    = 16000
	DefaultChannels      = 1
	DefaultBitsPerSample = 16
)

var senseVoiceTagPattern = regexp.MustCompile(`<\|[^|>]+\|>`)

type Transcriber interface {
	Transcribe(ctx context.Context, pcm16k []byte) (string, error)
}

type HTTPClient struct {
	provider   string
	endpoint   string
	apiKey     string
	language   string
	httpClient *http.Client
}

func NewTranscriber(cfg config.STTConfig) (Transcriber, error) {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return nil, fmt.Errorf("stt endpoint is required")
	}
	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	return &HTTPClient{
		provider: strings.TrimSpace(cfg.Provider),
		endpoint: endpoint,
		apiKey:   strings.TrimSpace(cfg.APIKey),
		language: strings.TrimSpace(cfg.Language),
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}, nil
}

// WrapPCM16kWAV prepends a standard 44-byte RIFF/WAVE header to 16kHz 16-bit mono PCM.
func WrapPCM16kWAV(pcm16k []byte) []byte {
	dataLen := uint32(len(pcm16k))
	riffLen := 36 + dataLen
	byteRate := uint32(DefaultSampleRate * DefaultChannels * (DefaultBitsPerSample / 8))
	blockAlign := uint16(DefaultChannels * (DefaultBitsPerSample / 8))

	buf := make([]byte, 44+len(pcm16k))
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], riffLen)
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], DefaultChannels)
	binary.LittleEndian.PutUint32(buf[24:28], DefaultSampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], byteRate)
	binary.LittleEndian.PutUint16(buf[32:34], blockAlign)
	binary.LittleEndian.PutUint16(buf[34:36], DefaultBitsPerSample)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], dataLen)
	copy(buf[44:], pcm16k)
	return buf
}

// CleanTranscript strips SenseVoice metadata tags like <|zh|><|NEUTRAL|><|Speech|> and extra whitespace.
func CleanTranscript(raw string) string {
	cleaned := senseVoiceTagPattern.ReplaceAllString(raw, "")
	cleaned = strings.ReplaceAll(cleaned, "\r", " ")
	cleaned = strings.ReplaceAll(cleaned, "\n", " ")
	return strings.TrimSpace(cleaned)
}

func (c *HTTPClient) Transcribe(ctx context.Context, pcm16k []byte) (string, error) {
	if len(pcm16k) == 0 {
		return "", nil
	}

	wavBytes := WrapPCM16kWAV(pcm16k)
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	part, err := writer.CreateFormFile("file", "audio.wav")
	if err != nil {
		return "", fmt.Errorf("create multipart audio field: %w", err)
	}
	if _, err := part.Write(wavBytes); err != nil {
		return "", fmt.Errorf("write wav payload: %w", err)
	}
	if c.language != "" && c.language != "auto" {
		_ = writer.WriteField("language", c.language)
	}
	if c.provider == "openai_asr" {
		_ = writer.WriteField("model", "whisper-1")
	}
	if err := writer.Close(); err != nil {
		return "", fmt.Errorf("finalize multipart form: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, &body)
	if err != nil {
		return "", fmt.Errorf("build stt request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("stt http request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read stt response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("stt server status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	var parsed struct {
		Text   string `json:"text"`
		Result string `json:"result"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return CleanTranscript(string(respBody)), nil
	}
	text := parsed.Text
	if text == "" {
		text = parsed.Result
	}
	return CleanTranscript(text), nil
}
