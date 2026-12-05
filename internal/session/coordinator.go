package session

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/audio"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/config"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/engine"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/gateway"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/telemetry"
)

type SpeakerController interface {
	RestartPlaybackForBargeIn() error
	ContinueDialog() error
	ReArmRecordingForSleep() error
}

type Coordinator struct {
	cfg       *config.Config
	router    *engine.Router
	pacer     *audio.Pacer
	speaker   SpeakerController
	telemetry *telemetry.Store

	usockActive  bool
	idleTimeout  time.Duration
	tailGuard    time.Duration
	endKeywords  []string
	dialogActive atomic.Bool
	isAISpeaking atomic.Bool
	dialogGen    atomic.Uint64
	turnGen      atomic.Uint64

	RecChunks       atomic.Uint64
	RecBytes        atomic.Uint64
	RecDropSpeaking atomic.Uint64
	SentAudioChunks atomic.Uint64

	bargeInResetFn func()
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
func (c *Coordinator) IsAISpeaking() bool   { return c.isAISpeaking.Load() }
func (c *Coordinator) TurnGen() uint64      { return c.turnGen.Load() }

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
		OnUserTranscript: func(_ string, _ bool) {
			c.OnUserSpeechActivity()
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

func (c *Coordinator) ResetForConnection() {
	c.dialogGen.Add(1)
	c.turnGen.Add(1)
	if c.pacer != nil {
		c.pacer.Reset()
	}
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
			if c.dialogActive.Load() && !c.isAISpeaking.Load() {
				c.telemetry.MarkUserSpeechRef()
				if eng, err := c.router.ActiveEngine(); err == nil {
					_ = eng.EndOfSpeech()
				}
			}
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
	if c.isAISpeaking.Load() {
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
	c.dialogActive.Store(true)

	if eng, err := c.router.ActiveEngine(); err == nil {
		_ = eng.Activate(context.Background(), source, "")
		if wasSpeaking {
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
	} else {
		log.Printf("👋 唤醒进入对话模式 (%s)", source)
	}

	c.telemetry.OnWakeUp(source)
	c.scheduleIdleSleep()
}

func (c *Coordinator) OnUserSpeechActivity() {
	if !c.usockActive || !c.dialogActive.Load() || c.isAISpeaking.Load() {
		return
	}
	c.scheduleIdleSleep()
}

func (c *Coordinator) OnTurnStart() {
	c.dialogGen.Add(1)
	gen := c.turnGen.Add(1)
	if c.pacer != nil {
		c.pacer.BeginTurn(gen)
	}
	c.isAISpeaking.Store(true)
	c.telemetry.SetDialogState("speaking")
}

func (c *Coordinator) OnTurnFinished(userText string) {
	gen := c.turnGen.Load()
	endKw, shouldEnd := MatchEndKeyword(userText, c.endKeywords)

	if c.pacer != nil {
		c.pacer.FinishTurn(gen, func(stats audio.PacerStats) {
			log.Printf("🔇 1.0x 播报推送完毕 (发送=%dB)，等待尾音 %s", stats.SentBytes, c.tailGuard)
			c.unlockMicAfterTurn(gen, shouldEnd, endKw, false)
		})
		return
	}
	go c.unlockMicAfterTurn(gen, shouldEnd, endKw, false)
}

func (c *Coordinator) OnTurnAborted(err error) {
	gen := c.turnGen.Load()
	log.Printf("⚠️ AI 回答中途异常中断 (%v)，准备恢复麦克风防止锁死", err)
	if c.pacer != nil {
		c.pacer.FinishTurn(gen, func(_ audio.PacerStats) {
			c.unlockMicAfterTurn(gen, false, "", true)
		})
		return
	}
	go c.unlockMicAfterTurn(gen, false, "", true)
}

func (c *Coordinator) OnInterruptedByServer() {
	c.turnGen.Add(1)
	if c.pacer != nil {
		c.pacer.Reset()
	}
	c.isAISpeaking.Store(false)
	c.telemetry.SetDialogState("listening")
	c.scheduleIdleSleep()
}

func (c *Coordinator) unlockMicAfterTurn(gen uint64, shouldEnd bool, endKw string, isAbort bool) {
	if c.tailGuard > 0 {
		time.Sleep(c.tailGuard)
	}
	if c.turnGen.Load() != gen {
		return
	}
	if shouldEnd && c.usockActive {
		c.EnterSleep("口令结束: " + endKw)
		return
	}
	if c.usockActive {
		if !c.dialogActive.Load() {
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
		if !c.dialogActive.Load() || c.isAISpeaking.Load() {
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
	c.isAISpeaking.Store(false)

	if c.cfg.Dialog.ResetModeOnSleep {
		_ = c.router.ResetToDefault(context.Background(), reason)
		c.telemetry.SetMode(string(c.router.ActiveMode()))
	} else if eng, err := c.router.ActiveEngine(); err == nil {
		_ = eng.Deactivate(context.Background(), reason)
	}

	if !wasActive {
		return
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
