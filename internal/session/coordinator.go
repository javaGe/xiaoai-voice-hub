package session

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/javaGe/xiaoai-voice-hub/internal/audio"
	"github.com/javaGe/xiaoai-voice-hub/internal/config"
	"github.com/javaGe/xiaoai-voice-hub/internal/engine"
	"github.com/javaGe/xiaoai-voice-hub/internal/gateway"
	"github.com/javaGe/xiaoai-voice-hub/internal/telemetry"
)

type SpeakerController interface {
	RestartPlaybackForBargeIn() error
	ContinueDialog() error
	ReArmRecordingForSleep() error
}

type MediaController interface {
	IsMediaSessionActive() bool
	OnVoiceWakeUp()
	OnDialogSleep()
	OnSpeakerPlayingEvent(rawData []byte)
	ConsumeDeferredPlayback() bool
	HandleVoiceControl(ctx context.Context, userText string) (reply string, shouldSleep bool, handled bool)
}

type Coordinator struct {
	cfg       *config.Config
	router    *engine.Router
	pacer     *audio.Pacer
	speaker   SpeakerController
	telemetry *telemetry.Store
	liveHub   *telemetry.LiveHub
	media     MediaController

	usockActive  bool
	idleTimeout  time.Duration
	tailGuard    time.Duration
	endKeywords  []string
	toVoiceKws   []string
	toSmartKws   []string
	resetCtxKws  []string
	carryTurns   int
	dialogActive atomic.Bool
	isAIThinking atomic.Bool
	isAISpeaking atomic.Bool
	dialogGen    atomic.Uint64
	turnGen      atomic.Uint64

	switchMu            sync.Mutex
	pendingSwitchMode   engine.Mode
	pendingResetSession bool
	pendingMediaSleep   bool
	pendingEndKeyword   string
	recentTurns         []dialogTurn

	RecChunks       atomic.Uint64
	RecBytes        atomic.Uint64
	RecDropSpeaking atomic.Uint64
	SentAudioChunks atomic.Uint64

	bargeInResetFn func()
}

type dialogTurn struct {
	User string
	AI   string
}

func NewCoordinator(
	cfg *config.Config,
	router *engine.Router,
	pacer *audio.Pacer,
	speaker SpeakerController,
	tel *telemetry.Store,
) *Coordinator {
	c := &Coordinator{
		cfg:         cfg,
		router:      router,
		pacer:       pacer,
		speaker:     speaker,
		telemetry:   tel,
		usockActive: cfg.Speaker.CaptureBackend == "usock",
		idleTimeout: time.Duration(cfg.Dialog.IdleTimeoutSec) * time.Second,
		tailGuard:   time.Duration(cfg.Speaker.Pacer.TailGuardMs) * time.Millisecond,
		endKeywords: append([]string(nil), cfg.Dialog.EndKeywords...),
		toVoiceKws:  append([]string(nil), cfg.Dialog.ModeSwitch.ToNativeLiveKeywords...),
		toSmartKws:  append([]string(nil), cfg.Dialog.ModeSwitch.ToModularKeywords...),
		resetCtxKws: []string{"开启新对话", "清空上下文", "清空记忆", "重置对话", "忘记刚才的"},
		carryTurns:  cfg.Dialog.ModeSwitch.CarryContextTurns,
	}
	c.dialogActive.Store(!c.usockActive)
	c.bargeInResetFn = func() {
		if c.speaker != nil {
			go func() {
				if err := c.speaker.RestartPlaybackForBargeIn(); err != nil {
					log.Printf("❌ 打断重建播放器失败: %v", err)
				} else {
					log.Println("⚡ 已掐断当前播报并重置播放器，等待用户新指令")
				}
			}()
		}
	}
	return c
}

func (c *Coordinator) IsDialogActive() bool { return c.dialogActive.Load() }
func (c *Coordinator) IsAIThinking() bool   { return c.isAIThinking.Load() }
func (c *Coordinator) IsAISpeaking() bool   { return c.isAISpeaking.Load() }
func (c *Coordinator) TurnGen() uint64      { return c.turnGen.Load() }
func (c *Coordinator) SetLiveHub(hub *telemetry.LiveHub) {
	c.liveHub = hub
}

func (c *Coordinator) SetMediaController(ctrl MediaController) {
	c.media = ctrl
}

func (c *Coordinator) EngineCallbacks() engine.Callbacks {
	return engine.Callbacks{
		OnConnecting: func() {
			c.telemetry.OnEngineConnecting()
		},
		OnReady: func(connectMS int64) {
			c.telemetry.OnEngineReady(connectMS)
		},
		OnStandby: func() {
			c.telemetry.OnEngineStandby()
		},
		OnDisconnected: func(err error, idle bool) {
			c.telemetry.OnEngineDisconnected(err, idle)
		},
		OnUserTranscript: func(text string, final bool) {
			c.OnUserSpeechActivity()
			if final {
				c.detectModeSwitchTranscript(text)
			}
		},
		TryInterceptCommand: func(userText string) (string, bool) {
			return c.TryInterceptCommand(userText)
		},
		OnDraftUpdate: func(userText, aiText string) {
			if c.liveHub != nil {
				c.liveHub.UpdateDraft(c.telemetry.CurrentSessionID(), userText, aiText)
			}
		},
		OnDraftClear: func() {
			if c.liveHub != nil {
				c.liveHub.ClearDraft()
			}
		},
		OnTurnThinking: func() {
			c.OnTurnThinking()
		},
		OnTurnStart: func() {
			c.OnTurnStart()
		},
		OnAudio24k: func(pcm24k []byte) {
			if c.pacer != nil {
				c.pacer.Enqueue(c.turnGen.Load(), pcm24k)
			}
		},
		OnTurnFinished: func(userText, aiText string, audioMS, latencyMS int64) {
			c.recordRecentTurn(userText, aiText)
			c.telemetry.RecordTurn(userText, aiText, audioMS, latencyMS, "turn_complete")
			c.OnTurnFinished(userText)
		},
		OnTurnAborted: func(err error) {
			c.OnTurnAborted(err)
		},
		OnInterruptedByServer: func() {
			c.OnInterruptedByServer()
		},
		OnUsage: func(prompt, response, total int32) {
			c.telemetry.RecordUsage(prompt, response, total)
		},
	}
}

const localFarewellReply = "好的，再见。"

func (c *Coordinator) ResetForConnection() {
	c.dialogGen.Add(1)
	c.turnGen.Add(1)
	if c.pacer != nil {
		c.pacer.Reset()
	}
	c.clearPendingSwitch()
	c.isAIThinking.Store(false)
	c.isAISpeaking.Store(false)
	c.dialogActive.Store(!c.usockActive)

	if eng, err := c.router.ActiveEngine(); err == nil {
		eng.ResetSession()
		if !c.dialogActive.Load() {
			_ = eng.Deactivate(context.Background(), "speaker_connection_reset")
		} else {
			_ = eng.Activate(context.Background(), "speaker_connected_noop", "")
		}
	}
}

func (c *Coordinator) OnSpeakerEvent(ev gateway.Event) {
	switch ev.Event {
	case "kws":
		c.OnWakeUp("kws")
	case "speech":
		if ev.Data == nil {
			return
		}
		var payload gateway.SpeechEventPayload
		if err := json.Unmarshal(*ev.Data, &payload); err != nil {
			return
		}
		switch payload.Type {
		case "Keyword":
			c.OnWakeUp("speech:Keyword")
		case "FollowUp":
			c.dialogActive.Store(true)
			if eng, err := c.router.ActiveEngine(); err == nil {
				_ = eng.Activate(context.Background(), "speech:FollowUp", "")
			}
		case "End":
			if c.dialogActive.Load() && !c.isAISpeaking.Load() && !c.isAIThinking.Load() {
				c.telemetry.MarkUserSpeechRef()
				if eng, err := c.router.ActiveEngine(); err == nil {
					_ = eng.EndOfSpeech()
				}
			}
		}
	case "playing":
		if c.media != nil && ev.Data != nil {
			c.media.OnSpeakerPlayingEvent(*ev.Data)
		}
	}
}

func (c *Coordinator) OnRecordAudio(pcm16k []byte) {
	c.RecChunks.Add(1)
	c.RecBytes.Add(uint64(len(pcm16k)))
	if c.usockActive && !c.dialogActive.Load() {
		c.RecDropSpeaking.Add(1)
		return
	}
	if c.isAISpeaking.Load() || c.isAIThinking.Load() {
		c.RecDropSpeaking.Add(1)
		return
	}
	if eng, err := c.router.ActiveEngine(); err == nil {
		if err := eng.PushAudio(pcm16k); err == nil {
			c.SentAudioChunks.Add(1)
		}
	}
}

// OnWakeUp handles hardware wake-word events and deduplicates paired kws + speech:Keyword barge-ins.
func (c *Coordinator) OnWakeUp(source string) {
	wasSpeaking := c.isAISpeaking.Swap(false)
	wasThinking := c.isAIThinking.Swap(false)
	wasBusy := wasSpeaking || wasThinking
	c.consumePendingEndKeyword()
	c.dialogActive.Store(true)
	if c.media != nil {
		c.media.OnVoiceWakeUp()
	}

	if eng, err := c.router.ActiveEngine(); err == nil {
		_ = eng.Activate(context.Background(), source, "")
		if wasBusy {
			_ = eng.Interrupt()
		}
	}

	if wasSpeaking {
		c.turnGen.Add(1)
		if c.pacer != nil {
			c.pacer.Reset()
		}
		c.telemetry.SetDialogState("listening")
		log.Printf("⚡ 唤醒词打断 AI 播报 (%s)", source)
		if c.bargeInResetFn != nil {
			c.bargeInResetFn()
		}
	} else if wasThinking {
		c.turnGen.Add(1)
		if c.pacer != nil {
			c.pacer.Reset()
		}
		c.telemetry.SetDialogState("listening")
		log.Printf("⚡ 唤醒词打断 AI 思考 (%s)", source)
	} else {
		log.Printf("👋 唤醒进入对话模式 (%s)", source)
	}

	c.telemetry.OnWakeUp(source)
	c.scheduleIdleSleep()
}

func (c *Coordinator) OnUserSpeechActivity() {
	if !c.usockActive || !c.dialogActive.Load() || c.isAISpeaking.Load() || c.isAIThinking.Load() {
		return
	}
	c.scheduleIdleSleep()
}

func (c *Coordinator) OnTurnThinking() {
	c.dialogGen.Add(1)
	c.isAIThinking.Store(true)
	c.telemetry.SetDialogState("thinking")
}

func (c *Coordinator) OnTurnStart() {
	c.dialogGen.Add(1)
	gen := c.turnGen.Add(1)
	if c.pacer != nil {
		c.pacer.BeginTurn(gen)
	}
	c.isAIThinking.Store(false)
	c.isAISpeaking.Store(true)
	c.telemetry.SetDialogState("speaking")
}

func (c *Coordinator) OnTurnFinished(userText string) {
	gen := c.turnGen.Load()
	endKw, shouldEnd := c.consumePendingEndKeyword()
	if !shouldEnd {
		endKw, shouldEnd = MatchEndKeyword(userText, c.endKeywords)
	}
	if !shouldEnd {
		c.detectModeSwitchTranscript(userText)
	}

	if c.pacer != nil {
		c.pacer.FinishTurn(gen, func(stats audio.PacerStats) {
			log.Printf("🔇 1.0x 播报推送完毕 (发送=%dB)，等待尾音 %s", stats.SentBytes, c.tailGuard)
			c.unlockMicAfterTurn(gen, shouldEnd, endKw, false, true)
		})
		return
	}
	go c.unlockMicAfterTurn(gen, shouldEnd, endKw, false, true)
}

func (c *Coordinator) OnTurnAborted(err error) {
	gen := c.turnGen.Load()
	wasSpeaking := c.isAISpeaking.Load()
	endKw, shouldEnd := c.consumePendingEndKeyword()
	c.isAIThinking.Store(false)
	log.Printf("⚠️ AI 回答中途异常中断 (%v)，准备恢复麦克风防止锁死", err)
	if c.pacer != nil && wasSpeaking {
		c.pacer.FinishTurn(gen, func(_ audio.PacerStats) {
			c.unlockMicAfterTurn(gen, shouldEnd, endKw, true, true)
		})
		return
	}
	go c.unlockMicAfterTurn(gen, shouldEnd, endKw, true, wasSpeaking)
}

func (c *Coordinator) OnInterruptedByServer() {
	c.turnGen.Add(1)
	if c.pacer != nil {
		c.pacer.Reset()
	}
	c.isAIThinking.Store(false)
	c.isAISpeaking.Store(false)
	c.telemetry.SetDialogState("listening")
	c.scheduleIdleSleep()
}

func (c *Coordinator) unlockMicAfterTurn(gen uint64, shouldEnd bool, endKw string, isAbort bool, waitTailGuard bool) {
	if waitTailGuard && c.tailGuard > 0 {
		time.Sleep(c.tailGuard)
	}
	if c.turnGen.Load() != gen {
		return
	}
	if shouldEnd && c.usockActive {
		c.clearPendingSwitch()
		c.EnterSleep("口令结束: " + endKw)
		return
	}
	if c.media != nil && c.media.ConsumeDeferredPlayback() {
		c.consumePendingMediaSleep()
		if c.usockActive {
			c.EnterSleep("开始播放音乐")
			return
		}
	}
	if c.consumePendingMediaSleep() && c.usockActive {
		c.EnterSleep("媒体播控完成")
		return
	}
	if target, ok := c.consumePendingSwitch(); ok {
		c.applyModeSwitch(target)
	}
	if c.consumePendingReset() {
		c.applySessionReset()
	}
	if c.usockActive {
		if !c.dialogActive.Load() {
			c.isAIThinking.Store(false)
			c.isAISpeaking.Store(false)
			c.telemetry.SetDialogState("sleeping")
			return
		}
		if c.speaker != nil {
			if err := c.speaker.ContinueDialog(); err != nil {
				log.Printf("❌ speech.usock continue_dialog 失败 (abort=%v): %v", isAbort, err)
			}
		}
	}
	c.isAIThinking.Store(false)
	c.isAISpeaking.Store(false)
	c.telemetry.SetDialogState("listening")
	if isAbort {
		log.Println("🎤 mic 已解禁（会话中断自动恢复）")
	} else {
		log.Println("🎤 mic 已解禁（请讲）")
	}
	c.scheduleIdleSleep()
}

func (c *Coordinator) scheduleIdleSleep() {
	if !c.usockActive || c.idleTimeout <= 0 {
		return
	}
	gen := c.dialogGen.Add(1)
	wait := c.idleTimeout
	go func() {
		time.Sleep(wait)
		if c.dialogGen.Load() != gen {
			return
		}
		if !c.dialogActive.Load() || c.isAISpeaking.Load() || c.isAIThinking.Load() {
			return
		}
		c.EnterSleep(fmt.Sprintf("静音超时 %s", wait))
	}()
}

func (c *Coordinator) EnterSleep(reason string) {
	if !c.usockActive {
		return
	}
	wasActive := c.dialogActive.Swap(false)
	c.dialogGen.Add(1)
	c.turnGen.Add(1)
	if c.pacer != nil {
		c.pacer.Reset()
	}
	c.isAIThinking.Store(false)
	c.isAISpeaking.Store(false)

	if c.cfg.Dialog.ResetModeOnSleep {
		_ = c.router.ResetToDefault(context.Background(), reason)
		c.syncTelemetryForMode(c.router.ActiveMode())
	} else if eng, err := c.router.ActiveEngine(); err == nil {
		_ = eng.Deactivate(context.Background(), reason)
	}
	c.clearPendingSwitch()

	if !wasActive {
		return
	}
	if c.media != nil {
		c.media.OnDialogSleep()
	}
	c.telemetry.OnSleep(reason)
	log.Printf("💤 结束对话并进入休眠（%s），下次请喊「小爱同学」唤醒", reason)

	if c.speaker != nil {
		if err := c.speaker.ReArmRecordingForSleep(); err != nil {
			log.Printf("⚠️ 休眠复位 usock 录音失败: %v", err)
		}
	}
}

func isASCIIString(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

func normalizeCompact(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func normalizeSpaced(s string) string {
	var b strings.Builder
	lastSpace := true
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			b.WriteRune(r)
			lastSpace = false
		case r == '\'' || r == '’':
		default:
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func (c *Coordinator) TryInterceptCommand(userText string) (string, bool) {
	if c.router == nil {
		return "", false
	}
	active := c.router.ActiveMode()
	if target, matchedKw, ok := c.matchModeSwitchTarget(active, userText); ok {
		c.setPendingSwitch(target)
		if target == engine.ModeNativeLive {
			log.Printf("🔀 收到模式切换口令 (%q)，播报确认后切入模式 B（语音模式）", matchedKw)
			return "好的，已切换到语音模式。", true
		}
		log.Printf("🔀 收到模式切换口令 (%q)，播报确认后切入模式 A（智能模式）", matchedKw)
		return "好的，已切换到智能模式。", true
	}
	if kw, ok := MatchEndKeyword(userText, c.resetCtxKws); ok {
		c.setPendingReset()
		log.Printf("🧹 收到重置会话口令 (%q)，播报确认后清空对话上下文", kw)
		return "好的，已开启新对话，请说。", true
	}
	if c.media != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		reply, shouldSleep, handled := c.media.HandleVoiceControl(ctx, userText)
		cancel()
		if handled {
			if shouldSleep {
				c.setPendingMediaSleep()
			}
			return reply, true
		}
	}
	if c.usockActive {
		if kw, ok := MatchStandaloneEndCommand(userText, c.endKeywords); ok {
			c.setPendingEndKeyword(kw)
			log.Printf("👋 收到本地结束口令 (%q)，秒回道别后立即休眠", kw)
			return localFarewellReply, true
		}
	}
	return "", false
}

func (c *Coordinator) setPendingMediaSleep() {
	c.switchMu.Lock()
	c.pendingMediaSleep = true
	c.switchMu.Unlock()
}

func (c *Coordinator) consumePendingMediaSleep() bool {
	c.switchMu.Lock()
	defer c.switchMu.Unlock()
	if !c.pendingMediaSleep {
		return false
	}
	c.pendingMediaSleep = false
	return true
}

func (c *Coordinator) detectModeSwitchTranscript(userText string) {
	if c.router == nil {
		return
	}
	active := c.router.ActiveMode()
	target, matchedKw, ok := c.matchModeSwitchTarget(active, userText)
	if !ok {
		return
	}
	c.setPendingSwitch(target)
	log.Printf("🔀 检测到模式切换口令 (%q)，本轮结束后切换至 %s", matchedKw, target)
}

func (c *Coordinator) matchModeSwitchTarget(active engine.Mode, userText string) (engine.Mode, string, bool) {
	if active != engine.ModeNativeLive {
		if kw, ok := MatchEndKeyword(userText, c.toVoiceKws); ok {
			return engine.ModeNativeLive, kw, true
		}
	}
	if active != engine.ModeModular {
		if kw, ok := MatchEndKeyword(userText, c.toSmartKws); ok {
			return engine.ModeModular, kw, true
		}
	}
	return "", "", false
}

func (c *Coordinator) setPendingSwitch(target engine.Mode) {
	c.switchMu.Lock()
	c.pendingSwitchMode = target
	c.switchMu.Unlock()
}

func (c *Coordinator) clearPendingSwitch() {
	c.switchMu.Lock()
	c.pendingSwitchMode = ""
	c.pendingResetSession = false
	c.pendingMediaSleep = false
	c.pendingEndKeyword = ""
	c.switchMu.Unlock()
}

func (c *Coordinator) setPendingEndKeyword(kw string) {
	c.switchMu.Lock()
	c.pendingEndKeyword = kw
	c.switchMu.Unlock()
}

func (c *Coordinator) consumePendingEndKeyword() (string, bool) {
	c.switchMu.Lock()
	defer c.switchMu.Unlock()
	if c.pendingEndKeyword == "" {
		return "", false
	}
	kw := c.pendingEndKeyword
	c.pendingEndKeyword = ""
	return kw, true
}

func (c *Coordinator) setPendingReset() {
	c.switchMu.Lock()
	c.pendingResetSession = true
	c.switchMu.Unlock()
}

func (c *Coordinator) consumePendingReset() bool {
	c.switchMu.Lock()
	defer c.switchMu.Unlock()
	if !c.pendingResetSession {
		return false
	}
	c.pendingResetSession = false
	return true
}

func (c *Coordinator) applySessionReset() {
	c.switchMu.Lock()
	c.recentTurns = nil
	c.switchMu.Unlock()
	if c.router == nil {
		return
	}
	if eng, err := c.router.ActiveEngine(); err == nil {
		eng.ResetSession()
	}
	log.Println("🧹 已重置当前会话上下文")
}

func (c *Coordinator) consumePendingSwitch() (engine.Mode, bool) {
	c.switchMu.Lock()
	defer c.switchMu.Unlock()
	if c.pendingSwitchMode == "" {
		return "", false
	}
	target := c.pendingSwitchMode
	c.pendingSwitchMode = ""
	return target, true
}

func (c *Coordinator) applyModeSwitch(target engine.Mode) {
	if c.router == nil {
		return
	}
	seed := c.buildSeedContext()
	if err := c.router.SwitchMode(context.Background(), target, seed); err != nil {
		log.Printf("❌ 切换模式到 %s 失败: %v", target, err)
		return
	}
	c.syncTelemetryForMode(target)
	log.Printf("✅ 已切换至模式: %s", target)
}

func (c *Coordinator) syncTelemetryForMode(mode engine.Mode) {
	if c.telemetry == nil || c.cfg == nil {
		return
	}
	switch mode {
	case engine.ModeModular:
		c.telemetry.SetActiveEngine(string(mode), c.cfg.Engines.Modular.Agent.Model, c.cfg.Engines.Modular.TTS.Voice)
	default:
		c.telemetry.SetActiveEngine(string(mode), c.cfg.Engines.NativeLive.Model, c.cfg.Engines.NativeLive.Speech.Voice)
	}
}

func (c *Coordinator) recordRecentTurn(userText, aiText string) {
	if c.carryTurns <= 0 {
		return
	}
	u := strings.TrimSpace(userText)
	a := strings.TrimSpace(aiText)
	if u == "" && a == "" {
		return
	}
	c.switchMu.Lock()
	defer c.switchMu.Unlock()
	c.recentTurns = append(c.recentTurns, dialogTurn{User: u, AI: a})
	if len(c.recentTurns) > c.carryTurns {
		c.recentTurns = c.recentTurns[len(c.recentTurns)-c.carryTurns:]
	}
}

func (c *Coordinator) buildSeedContext() string {
	if c.carryTurns <= 0 {
		return ""
	}
	c.switchMu.Lock()
	turns := append([]dialogTurn(nil), c.recentTurns...)
	c.switchMu.Unlock()
	if len(turns) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, turn := range turns {
		if turn.User != "" {
			sb.WriteString("用户：")
			sb.WriteString(turn.User)
			sb.WriteByte('\n')
		}
		if turn.AI != "" {
			sb.WriteString("助手：")
			sb.WriteString(turn.AI)
			sb.WriteByte('\n')
		}
	}
	return strings.TrimSpace(sb.String())
}

func MatchEndKeyword(userText string, keywords []string) (string, bool) {
	if strings.TrimSpace(userText) == "" {
		return "", false
	}
	compactUser := normalizeCompact(userText)
	spacedUser := normalizeSpaced(userText)
	if compactUser == "" && spacedUser == "" {
		return "", false
	}

	for _, kw := range keywords {
		raw := strings.TrimSpace(kw)
		if raw == "" {
			continue
		}
		if !isASCIIString(raw) {
			compactKw := normalizeCompact(raw)
			if compactKw != "" && strings.Contains(compactUser, compactKw) {
				return raw, true
			}
			continue
		}

		spacedKw := normalizeSpaced(raw)
		if spacedKw == "" {
			continue
		}
		if !strings.Contains(spacedKw, " ") && len(spacedKw) <= 4 {
			if spacedUser == spacedKw {
				return raw, true
			}
			continue
		}
		if strings.Contains(" "+spacedUser+" ", " "+spacedKw+" ") {
			return raw, true
		}
	}
	return "", false
}

var (
	standaloneEndCNPrefixes = []string{
		"小爱同学", "不用了", "没事了", "可以了", "先这样", "就这样",
		"小爱", "好的", "好了", "好吧", "行吧", "那就", "嗯嗯",
		"好", "行", "嗯", "那", "先",
	}
	standaloneEndCNSuffixes = []string{
		"吧", "了", "啦", "啊", "呀", "咯", "哦", "哈", "呐", "呗",
	}
	standaloneEndASCIIPrefixes = []string{
		"okay ", "alright ", "please ", "well ", "hey ", "ok ",
	}
)

func trimStandaloneEndCN(compact string) string {
	trimmed := compact
	for {
		changed := false
		for _, prefix := range standaloneEndCNPrefixes {
			if strings.HasPrefix(trimmed, prefix) && len(trimmed) > len(prefix) {
				trimmed = trimmed[len(prefix):]
				changed = true
				break
			}
		}
		if !changed {
			break
		}
	}
	for {
		changed := false
		for _, suffix := range standaloneEndCNSuffixes {
			if strings.HasSuffix(trimmed, suffix) && len(trimmed) > len(suffix) {
				trimmed = trimmed[:len(trimmed)-len(suffix)]
				changed = true
				break
			}
		}
		if !changed {
			break
		}
	}
	return trimmed
}

func trimStandaloneEndASCII(spaced string) string {
	trimmed := spaced
	for {
		changed := false
		for _, prefix := range standaloneEndASCIIPrefixes {
			if strings.HasPrefix(trimmed, prefix) {
				trimmed = strings.TrimSpace(trimmed[len(prefix):])
				changed = true
				break
			}
		}
		if !changed {
			break
		}
	}
	return trimmed
}

// MatchStandaloneEndCommand matches only short/standalone farewell utterances for zero-latency local sleep,
// avoiding false interception of longer task commands such as "帮我停止刚才那个后台任务" or "停止播放".
func MatchStandaloneEndCommand(userText string, keywords []string) (string, bool) {
	if strings.TrimSpace(userText) == "" {
		return "", false
	}
	compactUser := normalizeCompact(userText)
	spacedUser := normalizeSpaced(userText)
	if compactUser == "" && spacedUser == "" {
		return "", false
	}
	trimmedCN := trimStandaloneEndCN(compactUser)
	trimmedASCII := trimStandaloneEndASCII(spacedUser)

	for _, kw := range keywords {
		raw := strings.TrimSpace(kw)
		if raw == "" {
			continue
		}
		if !isASCIIString(raw) {
			compactKw := normalizeCompact(raw)
			if compactKw != "" && (compactUser == compactKw || trimmedCN == compactKw) {
				return raw, true
			}
			continue
		}

		spacedKw := normalizeSpaced(raw)
		if spacedKw != "" && (spacedUser == spacedKw || trimmedASCII == spacedKw) {
			return raw, true
		}
	}
	return "", false
}
