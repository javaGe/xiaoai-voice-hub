package geminilive

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/genai"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
	"github.com/javaGe/xiaoai-voice-hub/internal/engine"
	"github.com/javaGe/xiaoai-voice-hub/internal/skills"
)

var errGoAwayReconnect = errors.New("gemini GoAway graceful reconnect")

type Engine struct {
	cfg      config.NativeLiveEngineConfig
	registry *skills.Registry
	mgr      *SessionManager

	mu           sync.Mutex
	callbacks    engine.Callbacks
	resumeHandle string
	seedContext  string

	turnInProgress       atomic.Bool
	dropCurrentTurnAudio atomic.Bool
	userSpeechRefNs      atomic.Int64
}

func NewEngine(cfg config.NativeLiveEngineConfig, registry *skills.Registry) *Engine {
	return &Engine{
		cfg:      cfg,
		registry: registry,
		mgr:      NewSessionManager(DefaultAudioBufBytes),
	}
}

func (e *Engine) Mode() engine.Mode { return engine.ModeNativeLive }

func (e *Engine) SentChunks() uint64 { return e.mgr.SentChunks.Load() }

func (e *Engine) SetResumeHandle(handle string) {
	e.mu.Lock()
	e.resumeHandle = handle
	e.mu.Unlock()
}

func (e *Engine) GetResumeHandle() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.resumeHandle
}

func (e *Engine) ClearResumeHandle() {
	e.mu.Lock()
	e.resumeHandle = ""
	e.mu.Unlock()
}

func (e *Engine) Start(ctx context.Context, callbacks engine.Callbacks) error {
	e.mu.Lock()
	e.callbacks = callbacks
	e.mu.Unlock()

	e.mgr.OnActivateCb = func(needsConnect bool) {
		if needsConnect && callbacks.OnConnecting != nil {
			callbacks.OnConnecting()
		}
	}

	for ctx.Err() == nil {
		if !e.mgr.WaitUntilActive(ctx) {
			break
		}
		sessCtx, cancelSess, ok := e.mgr.BeginSession(ctx)
		if !ok {
			continue
		}
		err := e.runSession(sessCtx)
		e.mgr.EndSession(cancelSess)
		if ctx.Err() != nil {
			break
		}
		if !e.mgr.IsActive() {
			if callbacks.OnStandby != nil {
				callbacks.OnStandby()
			}
			log.Println("💤 Gemini Live 会话已按需关闭（休眠待命）")
			continue
		}
		if errors.Is(err, errGoAwayReconnect) {
			if callbacks.OnDisconnected != nil {
				callbacks.OnDisconnected(nil, true)
			}
			log.Println("🔄 Gemini GoAway 平滑重连，150ms 后续传上下文...")
			sleepWithContext(ctx, 150*time.Millisecond)
			continue
		}
		idle := isIdleDisconnectError(err)
		if callbacks.OnDisconnected != nil {
			callbacks.OnDisconnected(err, idle)
		}
		if idle {
			log.Println("ℹ️ Gemini Live 会话空闲断开，1 秒后自动重连...")
		} else {
			log.Printf("🔄 Gemini Live 会话断开 (%v)，1 秒后自动重连...", err)
		}
		sleepWithContext(ctx, 1*time.Second)
	}
	return nil
}

func (e *Engine) Activate(_ context.Context, reason string, seedContext string) error {
	if strings.TrimSpace(seedContext) != "" {
		e.mu.Lock()
		e.seedContext = strings.TrimSpace(seedContext)
		e.mu.Unlock()
	}
	e.mgr.Activate(reason)
	return nil
}

func (e *Engine) Deactivate(_ context.Context, reason string) error {
	e.ClearResumeHandle()
	e.turnInProgress.Store(false)
	e.dropCurrentTurnAudio.Store(false)
	e.mgr.Deactivate(reason)
	return nil
}

func (e *Engine) PushAudio(pcm16k []byte) error {
	e.mgr.SendAudio(pcm16k)
	return nil
}

func (e *Engine) EndOfSpeech() error {
	e.userSpeechRefNs.Store(time.Now().UnixNano())
	e.mgr.SendStreamEnd()
	return nil
}

func (e *Engine) Interrupt() error {
	if e.turnInProgress.Load() {
		e.dropCurrentTurnAudio.Store(true)
	}
	return nil
}

func (e *Engine) ResetSession() {
	e.ClearResumeHandle()
	e.turnInProgress.Store(false)
	e.dropCurrentTurnAudio.Store(false)
}

func (e *Engine) runSession(ctx context.Context) error {
	if strings.TrimSpace(e.cfg.APIKey) == "" {
		return errors.New("missing GEMINI_API_KEY")
	}

	clientCfg := &genai.ClientConfig{
		APIKey:  e.cfg.APIKey,
		Backend: genai.BackendGeminiAPI,
	}
	if proxyRaw := strings.TrimSpace(e.cfg.Proxy); proxyRaw != "" {
		proxyURL, err := url.Parse(proxyRaw)
		if err != nil {
			log.Printf("⚠️ 无效的代理地址 %q: %v，将直连", proxyRaw, err)
		} else {
			transport := http.DefaultTransport.(*http.Transport).Clone()
			transport.Proxy = http.ProxyURL(proxyURL)
			clientCfg.HTTPClient = &http.Client{Transport: transport}
			_ = os.Setenv("HTTPS_PROXY", proxyRaw)
			_ = os.Setenv("HTTP_PROXY", proxyRaw)
			_ = os.Setenv("ALL_PROXY", proxyRaw)
		}
	}

	client, err := genai.NewClient(ctx, clientCfg)
	if err != nil {
		return err
	}

	e.mu.Lock()
	cb := e.callbacks
	resumeHandle := e.resumeHandle
	seed := e.seedContext
	e.seedContext = ""
	e.mu.Unlock()

	sysInst := strings.TrimSpace(e.cfg.SystemInstruction)
	if sysInst == "" {
		sysInst = "你是小爱音箱上的实时语音助手，请使用清晰自然的口语回答。"
	}
	if seed != "" {
		sysInst = sysInst + "\n\n最近对话背景摘要：\n" + seed
	}

	lang := resolveSpeechLanguage(e.cfg.Speech.Language)
	voice := strings.TrimSpace(e.cfg.Speech.Voice)
	if voice == "" {
		voice = "Leda"
	}
	prefixPad := int32(e.cfg.VAD.PrefixPaddingMs)
	if prefixPad <= 0 {
		prefixPad = 100
	}
	silenceDur := int32(e.cfg.VAD.SilenceDurationMs)
	if silenceDur <= 0 {
		silenceDur = 600
	}

	liveCfg := &genai.LiveConnectConfig{
		ResponseModalities: []genai.Modality{genai.ModalityAudio},
		SystemInstruction: &genai.Content{
			Parts: []*genai.Part{{Text: sysInst}},
		},
		SpeechConfig: &genai.SpeechConfig{
			LanguageCode: lang,
			VoiceConfig: &genai.VoiceConfig{
				PrebuiltVoiceConfig: &genai.PrebuiltVoiceConfig{VoiceName: voice},
			},
		},
		RealtimeInputConfig: &genai.RealtimeInputConfig{
			AutomaticActivityDetection: &genai.AutomaticActivityDetection{
				StartOfSpeechSensitivity: parseStartSensitivity(e.cfg.VAD.StartSensitivity),
				EndOfSpeechSensitivity:   parseEndSensitivity(e.cfg.VAD.EndSensitivity),
				PrefixPaddingMs:          &prefixPad,
				SilenceDurationMs:        &silenceDur,
			},
		},
		SessionResumption: &genai.SessionResumptionConfig{
			Handle: resumeHandle,
		},
		ContextWindowCompression: &genai.ContextWindowCompressionConfig{
			SlidingWindow: &genai.SlidingWindow{},
		},
		InputAudioTranscription:  &genai.AudioTranscriptionConfig{},
		OutputAudioTranscription: &genai.AudioTranscriptionConfig{},
	}
	if e.registry != nil {
		liveCfg.Tools = e.registry.GeminiTools()
	}

	model := strings.TrimSpace(e.cfg.Model)
	if model == "" {
		model = "gemini-3.1-flash-live-preview"
	}

	connectStart := time.Now()
	session, err := client.Live.Connect(ctx, model, liveCfg)
	if err != nil {
		if resumeHandle != "" {
			log.Printf("⚠️ 使用续传句柄重连失败 (%v)，清空句柄后改建新会话", err)
			e.ClearResumeHandle()
		}
		return err
	}

	var (
		turnInProgress  bool
		turnAudioBytes  int
		turnOutText     string
		turnInText      string
		turnLatencyMS   int64
		goAwayPending   bool
	)

	defer func() {
		e.mgr.Detach(session)
		_ = session.Close()
		if cb.OnDraftClear != nil {
			cb.OnDraftClear()
		}
		if turnInProgress {
			turnInProgress = false
			e.turnInProgress.Store(false)
			e.dropCurrentTurnAudio.Store(false)
			if cb.OnTurnAborted != nil {
				cb.OnTurnAborted(errors.New("gemini live session disconnected mid-turn"))
			}
		}
	}()

	flushedChunks, flushedEnd, attached := e.mgr.AttachAndFlush(session)
	if !attached {
		return nil
	}
	connectMS := time.Since(connectStart).Milliseconds()
	if cb.OnReady != nil {
		cb.OnReady(connectMS)
	}
	log.Printf("🔊 Gemini Live ready (connect=%dms, resumed=%v, flushed=%d chunks, end=%v)",
		connectMS, resumeHandle != "", flushedChunks, flushedEnd)

	for {
		if ctx.Err() != nil {
			return nil
		}
		msg, err := session.Receive()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if isIdleDisconnectError(err) {
				e.ClearResumeHandle()
			}
			return err
		}

		if msg.SetupComplete != nil {
			continue
		}
		if msg.SessionResumptionUpdate != nil {
			upd := msg.SessionResumptionUpdate
			if upd.Resumable && upd.NewHandle != "" {
				e.SetResumeHandle(upd.NewHandle)
			}
			continue
		}
		if msg.GoAway != nil {
			log.Printf("⚠️ 收到 Gemini GoAway 信号 (剩余 %s)，准备平滑重连续传", msg.GoAway.TimeLeft)
			goAwayPending = true
			if !turnInProgress {
				return errGoAwayReconnect
			}
			continue
		}
		if msg.ToolCall != nil {
			e.handleToolCall(ctx, session, msg.ToolCall)
			continue
		}
		if msg.ToolCallCancellation != nil {
			log.Printf("ℹ️ Gemini ToolCallCancellation ids=%v", msg.ToolCallCancellation.IDs)
			continue
		}
		if msg.UsageMetadata != nil && cb.OnUsage != nil {
			cb.OnUsage(
				msg.UsageMetadata.PromptTokenCount,
				msg.UsageMetadata.ResponseTokenCount,
				msg.UsageMetadata.TotalTokenCount,
			)
		}
		if msg.ServerContent == nil {
			continue
		}

		sc := msg.ServerContent

		if sc.Interrupted {
			wasMuted := e.dropCurrentTurnAudio.Swap(false)
			turnInProgress = false
			e.turnInProgress.Store(false)
			turnAudioBytes = 0
			turnOutText = ""
			turnInText = ""
			if cb.OnDraftClear != nil {
				cb.OnDraftClear()
			}
			if !wasMuted && cb.OnInterruptedByServer != nil {
				cb.OnInterruptedByServer()
			}
			if goAwayPending {
				return errGoAwayReconnect
			}
			continue
		}

		if sc.ModelTurn != nil {
			for _, part := range sc.ModelTurn.Parts {
				if part.InlineData != nil && len(part.InlineData.Data) > 0 {
					if e.dropCurrentTurnAudio.Load() {
						continue
					}
					if !turnInProgress {
						turnInProgress = true
						e.turnInProgress.Store(true)
						if ref := e.userSpeechRefNs.Swap(0); ref > 0 {
							turnLatencyMS = (time.Now().UnixNano() - ref) / int64(time.Millisecond)
						}
						if cb.OnTurnStart != nil {
							cb.OnTurnStart()
						}
					}
					turnAudioBytes += len(part.InlineData.Data)
					if cb.OnAudio24k != nil {
						cb.OnAudio24k(part.InlineData.Data)
					}
				}
				if part.Text != "" && !e.dropCurrentTurnAudio.Load() && cb.OnAIText != nil {
					cb.OnAIText(part.Text)
				}
			}
		}

		if sc.InputTranscription != nil && sc.InputTranscription.Text != "" {
			turnInText += sc.InputTranscription.Text
			e.userSpeechRefNs.Store(time.Now().UnixNano())
			if cb.OnDraftUpdate != nil {
				cb.OnDraftUpdate(turnInText, turnOutText)
			}
			if cb.OnUserTranscript != nil {
				cb.OnUserTranscript(sc.InputTranscription.Text, false)
			}
		}
		if sc.OutputTranscription != nil && sc.OutputTranscription.Text != "" && !e.dropCurrentTurnAudio.Load() {
			turnOutText += sc.OutputTranscription.Text
			if cb.OnDraftUpdate != nil {
				cb.OnDraftUpdate(turnInText, turnOutText)
			}
		}

		if sc.TurnComplete {
			wasMuted := e.dropCurrentTurnAudio.Swap(false)
			hadActiveTurn := turnInProgress
			userText := strings.TrimSpace(turnInText)
			aiText := strings.TrimSpace(turnOutText)
			audioMS := int64(turnAudioBytes) * 1000 / 48000
			latencyMS := turnLatencyMS

			if cb.OnDraftClear != nil {
				cb.OnDraftClear()
			}
			turnInProgress = false
			e.turnInProgress.Store(false)
			turnAudioBytes = 0
			turnOutText = ""
			turnInText = ""
			turnLatencyMS = 0

			if wasMuted {
				log.Println("🔇 已丢弃被打断回合的残留 TurnComplete，继续监听新指令")
			} else if hadActiveTurn {
				if cb.OnTurnFinished != nil {
					cb.OnTurnFinished(userText, aiText, audioMS, latencyMS)
				}
			}
			if goAwayPending {
				return errGoAwayReconnect
			}
		}
	}
}

func (e *Engine) handleToolCall(ctx context.Context, session *genai.Session, tc *genai.LiveServerToolCall) {
	if session == nil || tc == nil || len(tc.FunctionCalls) == 0 {
		return
	}
	responses := make([]*genai.FunctionResponse, 0, len(tc.FunctionCalls))
	for _, call := range tc.FunctionCalls {
		if call == nil {
			continue
		}
		log.Printf("🛠️ 工具调用: %s (id=%s)", call.Name, call.ID)
		var result map[string]any
		if e.registry == nil {
			result = map[string]any{"error": "no tool registry configured"}
		} else {
			res, _ := e.registry.Execute(ctx, call.Name, call.Args)
			result = res
		}
		responses = append(responses, &genai.FunctionResponse{
			ID:       call.ID,
			Name:     call.Name,
			Response: result,
		})
	}
	if len(responses) == 0 {
		return
	}
	if err := session.SendToolResponse(genai.LiveToolResponseInput{
		FunctionResponses: responses,
	}); err != nil {
		log.Printf("❌ SendToolResponse 失败: %v", err)
	}
}

func resolveSpeechLanguage(raw string) string {
	lang := strings.TrimSpace(raw)
	if lang == "" || strings.EqualFold(lang, "auto") {
		return ""
	}
	return lang
}

func parseStartSensitivity(raw string) genai.StartSensitivity {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "high":
		return genai.StartSensitivityHigh
	default:
		return genai.StartSensitivityLow
	}
}

func parseEndSensitivity(raw string) genai.EndSensitivity {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "low":
		return genai.EndSensitivityLow
	default:
		return genai.EndSensitivityHigh
	}
}

func isIdleDisconnectError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Session closed due to client inactivity") ||
		strings.Contains(msg, "The operation was aborted")
}

func sleepWithContext(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
