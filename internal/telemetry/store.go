package telemetry

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

const (
	defaultRetention  = 14 * 24 * time.Hour
	defaultCompactGap = 6 * time.Hour
	cjkPunctRunes     = "，。！？、；：（）【】《》“”‘’—"
)

type Options struct {
	Enabled        bool
	DataDir        string
	MaxRecords     int
	MaxBytes       int64
	CaptureBackend string
	Mode           string
	Model          string
	Voice          string
	IdleTimeoutSec int
	LazyConnect    bool
}

type RuntimeState struct {
	UpdatedTS               int64  `json:"updated_ts"`
	StartedAtTS             int64  `json:"started_at_ts"`
	Mode                    string `json:"mode"`
	CaptureBackend          string `json:"capture_backend"`
	Model                   string `json:"model"`
	Voice                   string `json:"voice"`
	IdleTimeoutSec          int    `json:"idle_timeout_sec"`
	SpeakerConnected        bool   `json:"speaker_connected"`
	SpeakerConnectedAtTS    int64  `json:"speaker_connected_at_ts"`
	SpeakerLastDisconnectTS int64  `json:"speaker_last_disconnect_ts"`
	SpeakerDisconnects      uint64 `json:"speaker_disconnects"`
	EngineStatus            string `json:"engine_status"`
	GeminiMode              string `json:"gemini_mode"`
	GeminiState             string `json:"gemini_state"`
	GeminiReady             bool   `json:"gemini_ready"`
	GeminiReadyAtTS         int64  `json:"gemini_ready_at_ts"`
	LastConnectMS           int64  `json:"last_connect_ms"`
	GeminiIdleReconnects    uint64 `json:"gemini_idle_reconnects"`
	GeminiErrorReconnects   uint64 `json:"gemini_error_reconnects"`
	GeminiLastError         string `json:"gemini_last_error"`
	DialogState             string `json:"dialog_state"`
	CurrentSessionID        string `json:"current_session_id"`
	LastWakeupTS            int64  `json:"last_wakeup_ts"`
	LastSleepTS             int64  `json:"last_sleep_ts"`
	MicChunks               uint64 `json:"mic_chunks"`
	MicSentChunks           uint64 `json:"mic_sent_chunks"`
	MicDroppedChunks        uint64 `json:"mic_dropped_chunks"`
	Media                   json.RawMessage `json:"media,omitempty"`
}

type Record struct {
	Type           string `json:"type"`
	TS             int64  `json:"ts"`
	SessionID      string `json:"session_id,omitempty"`
	TurnID         string `json:"turn_id,omitempty"`
	Mode           string `json:"mode,omitempty"`
	Source         string `json:"source,omitempty"`
	UserText       string `json:"user_text,omitempty"`
	AIText         string `json:"ai_text,omitempty"`
	AudioMS        int64  `json:"audio_ms,omitempty"`
	LatencyMS      int64  `json:"latency_ms,omitempty"`
	PromptTokens   int32  `json:"prompt_tokens,omitempty"`
	ResponseTokens int32  `json:"response_tokens,omitempty"`
	TotalTokens    int32  `json:"total_tokens,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

type Store struct {
	enabled     bool
	statePath   string
	dialogsPath string
	maxRecords  int
	maxBytes    int64

	mu                 sync.Mutex
	state              RuntimeState
	liveHub            *LiveHub
	micCounterProvider func() (chunks, sent, dropped uint64)
	lastCompact        time.Time
	sessionSeq         atomic.Uint64
	turnSeq            atomic.Uint64
	userSpeechRefNs    atomic.Int64

	pendingPrompt   int32
	pendingResponse int32
	pendingTotal    int32
	pendingUsageTS  int64
}

func NewStore(opts Options) (*Store, error) {
	now := time.Now()
	if opts.MaxRecords <= 0 {
		opts.MaxRecords = 2000
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = 5 * 1024 * 1024
	}
	if opts.DataDir == "" {
		opts.DataDir = "./data"
	}
	geminiMode := "always_on"
	if opts.CaptureBackend == "usock" || opts.LazyConnect {
		geminiMode = "on_demand"
	}
	store := &Store{
		enabled:     opts.Enabled,
		statePath:   filepath.Join(opts.DataDir, "state.json"),
		dialogsPath: filepath.Join(opts.DataDir, "dialogs.jsonl"),
		maxRecords:  opts.MaxRecords,
		maxBytes:    opts.MaxBytes,
		lastCompact: now,
		state: RuntimeState{
			UpdatedTS:      now.Unix(),
			StartedAtTS:    now.Unix(),
			Mode:           opts.Mode,
			CaptureBackend: opts.CaptureBackend,
			Model:          opts.Model,
			Voice:          opts.Voice,
			IdleTimeoutSec: opts.IdleTimeoutSec,
			EngineStatus:   "standby",
			GeminiMode:     geminiMode,
			GeminiState:    "standby",
			DialogState:    "sleeping",
		},
	}
	if !opts.Enabled {
		return store, nil
	}
	if err := os.MkdirAll(opts.DataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create telemetry dir %q: %w", opts.DataDir, err)
	}
	store.mu.Lock()
	store.writeStateLocked()
	store.mu.Unlock()
	return store, nil
}

func (s *Store) SetLiveHub(hub *LiveHub) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.liveHub = hub
	s.mu.Unlock()
}

func (s *Store) SetMicCounterProvider(fn func() (chunks, sent, dropped uint64)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.micCounterProvider = fn
	s.mu.Unlock()
}

func (s *Store) CurrentSessionID() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.CurrentSessionID
}

func (s *Store) SetMode(mode string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.state.Mode = mode
	s.writeStateLocked()
	s.mu.Unlock()
}

func (s *Store) SetActiveEngine(mode, model, voice string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if mode != "" {
		s.state.Mode = mode
	}
	if model != "" {
		s.state.Model = model
	}
	if voice != "" {
		s.state.Voice = voice
	}
	s.writeStateLocked()
	s.mu.Unlock()
}

func (s *Store) SetDialogState(state string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.state.DialogState = state
	s.writeStateLocked()
	s.mu.Unlock()
}

func (s *Store) OnSpeakerConnect() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.state.SpeakerConnected = true
	s.state.SpeakerConnectedAtTS = time.Now().Unix()
	s.writeStateLocked()
	s.mu.Unlock()
}

func (s *Store) OnSpeakerDisconnect() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.state.SpeakerConnected = false
	s.state.SpeakerLastDisconnectTS = time.Now().Unix()
	s.state.SpeakerDisconnects++
	s.state.DialogState = "sleeping"
	s.state.CurrentSessionID = ""
	s.writeStateLocked()
	s.mu.Unlock()
}

func (s *Store) OnEngineConnecting() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.state.EngineStatus = "connecting"
	s.state.GeminiState = "connecting"
	s.state.GeminiReady = false
	s.writeStateLocked()
	s.mu.Unlock()
}

func (s *Store) OnEngineReady(connectMS int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.state.EngineStatus = "ready"
	s.state.GeminiState = "ready"
	s.state.GeminiReady = true
	s.state.GeminiReadyAtTS = time.Now().Unix()
	s.state.LastConnectMS = connectMS
	s.state.GeminiLastError = ""
	s.writeStateLocked()
	s.mu.Unlock()
}

func (s *Store) OnEngineStandby() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.state.EngineStatus = "standby"
	s.state.GeminiState = "standby"
	s.state.GeminiReady = false
	s.writeStateLocked()
	s.mu.Unlock()
}

func (s *Store) OnEngineDisconnected(err error, idle bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.state.GeminiReady = false
	if idle {
		s.state.EngineStatus = "standby"
		s.state.GeminiState = "standby"
		s.state.GeminiIdleReconnects++
	} else {
		s.state.EngineStatus = "reconnecting"
		s.state.GeminiState = "reconnecting"
		s.state.GeminiErrorReconnects++
		if err != nil {
			s.state.GeminiLastError = truncateText(err.Error(), 240)
		}
	}
	s.writeStateLocked()
	s.mu.Unlock()
}

func (s *Store) OnWakeUp(source string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	if s.state.CurrentSessionID == "" {
		sid := fmt.Sprintf("s-%d-%d", now, s.sessionSeq.Add(1))
		s.state.CurrentSessionID = sid
		s.appendRecordLocked(Record{
			Type:      "session_start",
			TS:        now,
			SessionID: sid,
			Mode:      s.state.Mode,
			Source:    source,
		})
	}
	s.state.DialogState = "listening"
	s.state.LastWakeupTS = now
	s.writeStateLocked()
}

func (s *Store) OnSleep(reason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	if s.state.CurrentSessionID != "" {
		s.appendRecordLocked(Record{
			Type:      "session_end",
			TS:        now,
			SessionID: s.state.CurrentSessionID,
			Mode:      s.state.Mode,
			Reason:    reason,
		})
		s.state.CurrentSessionID = ""
	}
	s.state.DialogState = "sleeping"
	s.state.LastSleepTS = now
	s.writeStateLocked()
}

func (s *Store) MarkUserSpeechRef() {
	if s == nil {
		return
	}
	s.userSpeechRefNs.Store(time.Now().UnixNano())
}

func (s *Store) ConsumeLatencyMS(nowNs int64) int64 {
	if s == nil {
		return 0
	}
	ref := s.userSpeechRefNs.Swap(0)
	if ref <= 0 || nowNs <= ref {
		return 0
	}
	return (nowNs - ref) / int64(time.Millisecond)
}

func (s *Store) RecordUsage(prompt, response, total int32) {
	if s == nil || total <= 0 {
		return
	}
	s.mu.Lock()
	s.pendingPrompt = prompt
	s.pendingResponse = response
	s.pendingTotal = total
	s.pendingUsageTS = time.Now().Unix()
	s.mu.Unlock()
}

func (s *Store) RecordTurn(userText, aiText string, audioMS, latencyMS int64, reason string) {
	if s == nil {
		return
	}
	cleanUser := CleanTranscriptText(userText)
	cleanAI := CleanTranscriptText(aiText)
	if cleanUser == "" && cleanAI == "" && audioMS <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().Unix()
	if s.state.CurrentSessionID == "" {
		sid := fmt.Sprintf("s-%d-%d", now, s.sessionSeq.Add(1))
		s.state.CurrentSessionID = sid
		s.appendRecordLocked(Record{
			Type:      "session_start",
			TS:        now,
			SessionID: sid,
			Mode:      s.state.Mode,
			Source:    "auto",
		})
	}

	rec := Record{
		Type:      "turn",
		TS:        now,
		SessionID: s.state.CurrentSessionID,
		TurnID:    fmt.Sprintf("t-%d-%d", now, s.turnSeq.Add(1)),
		Mode:      s.state.Mode,
		UserText:  truncateText(cleanUser, 1000),
		AIText:    truncateText(cleanAI, 2000),
		AudioMS:   audioMS,
		LatencyMS: latencyMS,
		Reason:    reason,
	}
	if s.pendingTotal > 0 && now-s.pendingUsageTS <= 5 {
		rec.PromptTokens = s.pendingPrompt
		rec.ResponseTokens = s.pendingResponse
		rec.TotalTokens = s.pendingTotal
		s.pendingPrompt = 0
		s.pendingResponse = 0
		s.pendingTotal = 0
	}
	s.appendRecordLocked(rec)
	s.writeStateLocked()
}

func (s *Store) UpdateMicCounters(chunks, sent, dropped uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.state.MicChunks = chunks
	s.state.MicSentChunks = sent
	s.state.MicDroppedChunks = dropped
	s.writeStateLocked()
	s.mu.Unlock()
}

func (s *Store) SetMediaSnapshot(raw json.RawMessage) {
	if s == nil {
		return
	}
	var copied json.RawMessage
	if len(raw) > 0 {
		copied = append(json.RawMessage(nil), raw...)
	}
	s.mu.Lock()
	s.state.Media = copied
	s.persistStateFileLocked()
	s.mu.Unlock()
}

func (s *Store) Snapshot() RuntimeState {
	if s == nil {
		return RuntimeState{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *Store) writeStateLocked() {
	if s.micCounterProvider != nil {
		chunks, sent, dropped := s.micCounterProvider()
		s.state.MicChunks = chunks
		s.state.MicSentChunks = sent
		s.state.MicDroppedChunks = dropped
	}
	s.state.UpdatedTS = time.Now().Unix()
	if s.liveHub != nil {
		s.liveHub.PublishState(s.state)
	}
	s.persistStateFileLocked()
}

func (s *Store) persistStateFileLocked() {
	if !s.enabled {
		return
	}
	encoded, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return
	}
	tmp := s.statePath + ".tmp"
	if err := os.WriteFile(tmp, encoded, 0o640); err != nil {
		return
	}
	_ = os.Rename(tmp, s.statePath)
}

func (s *Store) appendRecordLocked(rec Record) {
	if s.liveHub != nil {
		s.liveHub.PublishRecord(rec)
	}
	if !s.enabled {
		return
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(line, '\n')
	fh, err := os.OpenFile(s.dialogsPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return
	}
	_, _ = fh.Write(line)
	_ = fh.Close()

	now := time.Now()
	if info, err := os.Stat(s.dialogsPath); err == nil {
		if info.Size() > s.maxBytes || now.Sub(s.lastCompact) >= defaultCompactGap {
			s.compactDialogsLocked(now)
		}
	}
}

func (s *Store) compactDialogsLocked(now time.Time) {
	s.lastCompact = now
	fh, err := os.Open(s.dialogsPath)
	if err != nil {
		return
	}
	cutoff := now.Add(-defaultRetention).Unix()
	var kept [][]byte
	scanner := bufio.NewScanner(fh)
	scanner.Buffer(make([]byte, 0, 16*1024), 128*1024)
	for scanner.Scan() {
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		var hdr struct {
			TS int64 `json:"ts"`
		}
		if err := json.Unmarshal([]byte(raw), &hdr); err != nil {
			continue
		}
		if hdr.TS >= cutoff {
			kept = append(kept, []byte(raw))
		}
	}
	_ = fh.Close()

	if len(kept) > s.maxRecords {
		kept = kept[len(kept)-s.maxRecords:]
	}
	var builder strings.Builder
	for _, item := range kept {
		builder.Write(item)
		builder.WriteByte('\n')
	}
	tmp := s.dialogsPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(builder.String()), 0o640); err == nil {
		_ = os.Rename(tmp, s.dialogsPath)
	}
}

func isCJKOrCJKPunct(r rune) bool {
	return unicode.In(r, unicode.Han) || strings.ContainsRune(cjkPunctRunes, r)
}

// CleanTranscriptText removes stray spaces between adjacent CJK characters/punctuation while preserving English spacing.
func CleanTranscriptText(input string) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}
	runes := []rune(input)
	var builder strings.Builder
	builder.Grow(len(input))
	for idx := 0; idx < len(runes); idx++ {
		ch := runes[idx]
		if ch == ' ' || ch == '\t' {
			end := idx
			for end+1 < len(runes) && (runes[end+1] == ' ' || runes[end+1] == '\t') {
				end++
			}
			var prev, next rune
			if idx > 0 {
				prev = runes[idx-1]
			}
			if end+1 < len(runes) {
				next = runes[end+1]
			}
			idx = end
			if prev != 0 && next != 0 && isCJKOrCJKPunct(prev) && isCJKOrCJKPunct(next) {
				continue
			}
			builder.WriteByte(' ')
			continue
		}
		builder.WriteRune(ch)
	}
	return strings.TrimSpace(builder.String())
}

func truncateText(input string, maxRunes int) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}
	runes := []rune(input)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return input
}
