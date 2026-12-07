package session

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javaGe/xiaoai-voice-hub/internal/audio"
	"github.com/javaGe/xiaoai-voice-hub/internal/config"
	"github.com/javaGe/xiaoai-voice-hub/internal/engine"
	"github.com/javaGe/xiaoai-voice-hub/internal/gateway"
)

type fakeEngine struct {
	mode         engine.Mode
	activates    atomic.Int32
	deactivates  atomic.Int32
	interrupts   atomic.Int32
	pushedChunks atomic.Int32
	streamEnds   atomic.Int32
	resets       atomic.Int32
}

func (f *fakeEngine) Mode() engine.Mode                                    { return f.mode }
func (f *fakeEngine) Start(context.Context, engine.Callbacks) error        { return nil }
func (f *fakeEngine) Activate(context.Context, string, string) error       { f.activates.Add(1); return nil }
func (f *fakeEngine) Deactivate(context.Context, string) error             { f.deactivates.Add(1); return nil }
func (f *fakeEngine) PushAudio([]byte) error                               { f.pushedChunks.Add(1); return nil }
func (f *fakeEngine) EndOfSpeech() error                                   { f.streamEnds.Add(1); return nil }
func (f *fakeEngine) Interrupt() error                                     { f.interrupts.Add(1); return nil }
func (f *fakeEngine) ResetSession()                                        { f.resets.Add(1) }

type fakeSpeaker struct {
	restarts  atomic.Int32
	continues atomic.Int32
	rearms    atomic.Int32
}

func (s *fakeSpeaker) RestartPlaybackForBargeIn() error { s.restarts.Add(1); return nil }
func (s *fakeSpeaker) ContinueDialog() error            { s.continues.Add(1); return nil }
func (s *fakeSpeaker) ReArmRecordingForSleep() error    { s.rearms.Add(1); return nil }

func TestCoordinatorPairedWakeBargeInDeduplication(t *testing.T) {
	cfg := config.Default()
	cfg.Speaker.CaptureBackend = "usock"
	cfg.Speaker.Pacer.TailGuardMs = 20
	cfg.Dialog.IdleTimeoutSec = 10

	eng := &fakeEngine{mode: engine.ModeNativeLive}
	router := engine.NewRouter(engine.ModeNativeLive)
	router.Register(eng)

	pacer := audio.NewPacer(48000, 4800, 0, nil)
	defer pacer.Close()
	spk := &fakeSpeaker{}

	coord := NewCoordinator(cfg, router, pacer, spk, nil)
	coord.bargeInResetFn = func() { _ = spk.RestartPlaybackForBargeIn() }

	coord.OnWakeUp("kws")
	coord.OnTurnStart()
	if !coord.IsAISpeaking() {
		t.Fatalf("expected isAISpeaking=true after OnTurnStart")
	}

	// Paired kws + speech:Keyword during speaking should trigger barge-in reset ONLY ONCE
	coord.OnWakeUp("kws")
	coord.OnWakeUp("speech:Keyword")

	if spk.restarts.Load() != 1 {
		t.Fatalf("expected exactly 1 playback restart for paired wake events, got %d", spk.restarts.Load())
	}
	if eng.interrupts.Load() != 1 {
		t.Fatalf("expected exactly 1 engine interrupt, got %d", eng.interrupts.Load())
	}
	if coord.IsAISpeaking() {
		t.Fatalf("expected mic unlocked immediately after barge-in")
	}
}

func TestCoordinatorTurnAbortUnlocksMic(t *testing.T) {
	cfg := config.Default()
	cfg.Speaker.CaptureBackend = "usock"
	cfg.Speaker.Pacer.TailGuardMs = 20
	cfg.Dialog.IdleTimeoutSec = 10

	eng := &fakeEngine{mode: engine.ModeNativeLive}
	router := engine.NewRouter(engine.ModeNativeLive)
	router.Register(eng)
	pacer := audio.NewPacer(48000, 4800, 0, nil)
	defer pacer.Close()
	spk := &fakeSpeaker{}

	coord := NewCoordinator(cfg, router, pacer, spk, nil)
	coord.OnWakeUp("kws")
	coord.OnTurnStart()
	coord.OnTurnAborted(errors.New("upstream EOF"))

	time.Sleep(100 * time.Millisecond)
	if coord.IsAISpeaking() {
		t.Fatalf("expected OnTurnAborted to unlock mic")
	}
	if spk.continues.Load() != 1 {
		t.Fatalf("expected ContinueDialog after abort recovery, got %d", spk.continues.Load())
	}
}

func TestCoordinatorEndKeywordTriggersSleep(t *testing.T) {
	cfg := config.Default()
	cfg.Speaker.CaptureBackend = "usock"
	cfg.Speaker.Pacer.TailGuardMs = 20
	cfg.Dialog.IdleTimeoutSec = 10

	eng := &fakeEngine{mode: engine.ModeNativeLive}
	router := engine.NewRouter(engine.ModeNativeLive)
	router.Register(eng)
	pacer := audio.NewPacer(48000, 4800, 0, nil)
	defer pacer.Close()
	spk := &fakeSpeaker{}

	coord := NewCoordinator(cfg, router, pacer, spk, nil)
	coord.OnWakeUp("kws")
	coord.OnTurnStart()
	coord.OnTurnFinished("好的，再见！")

	time.Sleep(100 * time.Millisecond)
	if coord.IsDialogActive() {
		t.Fatalf("expected sleep after end keyword")
	}
	if spk.rearms.Load() != 1 {
		t.Fatalf("expected ReArmRecordingForSleep to be called once, got %d", spk.rearms.Load())
	}
	if eng.deactivates.Load() != 1 {
		t.Fatalf("expected engine Deactivate on sleep, got %d", eng.deactivates.Load())
	}
}

func TestMatchEndKeyword(t *testing.T) {
	kws := []string{"再见", "结束对话", "bye", "good bye"}
	if kw, ok := MatchEndKeyword("那今天就到这吧，再见！", kws); !ok || kw != "再见" {
		t.Fatalf("expected match 再见, got %q %v", kw, ok)
	}
	if _, ok := MatchEndKeyword("I went by the store", kws); ok {
		t.Fatalf("unexpected match for non-end sentence")
	}
	if kw, ok := MatchEndKeyword("bye!", kws); !ok || kw != "bye" {
		t.Fatalf("expected exact short ascii match bye, got %q %v", kw, ok)
	}
}

func TestCoordinatorDualModeSwitchingAndSleepReset(t *testing.T) {
	cfg := config.Default()
	cfg.Speaker.CaptureBackend = "usock"
	cfg.Speaker.Pacer.TailGuardMs = 15
	cfg.Dialog.DefaultMode = "modular"
	cfg.Dialog.ResetModeOnSleep = true

	modEng := &fakeEngine{mode: engine.ModeModular}
	liveEng := &fakeEngine{mode: engine.ModeNativeLive}
	router := engine.NewRouter(engine.ModeModular)
	router.Register(modEng)
	router.Register(liveEng)

	pacer := audio.NewPacer(48000, 4800, 0, nil)
	defer pacer.Close()
	spk := &fakeSpeaker{}

	coord := NewCoordinator(cfg, router, pacer, spk, nil)
	coord.OnWakeUp("kws")

	// Mode A -> say "切换语音模式" -> intercepted & switched to Mode B after turn finishes
	reply, handled := coord.TryInterceptCommand("帮我切换语音模式")
	if !handled || reply == "" {
		t.Fatalf("expected mode switch command to be intercepted, got handled=%v reply=%q", handled, reply)
	}
	coord.OnTurnStart()
	coord.OnTurnFinished("帮我切换语音模式")
	time.Sleep(80 * time.Millisecond)

	if router.ActiveMode() != engine.ModeNativeLive {
		t.Fatalf("expected active mode native_live, got %s", router.ActiveMode())
	}
	if liveEng.activates.Load() != 1 {
		t.Fatalf("expected native_live engine activated once, got %d", liveEng.activates.Load())
	}

	// Mode B -> say "切换智能模式" -> switched back to Mode A and Gemini Live deactivated
	coord.OnTurnStart()
	coord.OnTurnFinished("切换智能模式")
	time.Sleep(80 * time.Millisecond)

	if router.ActiveMode() != engine.ModeModular {
		t.Fatalf("expected active mode modular, got %s", router.ActiveMode())
	}
	if liveEng.deactivates.Load() != 1 {
		t.Fatalf("expected native_live deactivated on switch back, got %d", liveEng.deactivates.Load())
	}
}

func TestCoordinatorTurnAbortBeforeSpeakingUnlocksMic(t *testing.T) {
	cfg := config.Default()
	cfg.Speaker.CaptureBackend = "usock"
	cfg.Speaker.Pacer.TailGuardMs = 20

	eng := &fakeEngine{mode: engine.ModeModular}
	router := engine.NewRouter(engine.ModeModular)
	router.Register(eng)
	pacer := audio.NewPacer(48000, 4800, 0, nil)
	defer pacer.Close()
	spk := &fakeSpeaker{}

	coord := NewCoordinator(cfg, router, pacer, spk, nil)
	coord.OnWakeUp("kws")
	// Simulate STT error before OnTurnStart (pacer.BeginTurn was never called)
	coord.OnTurnAborted(errors.New("empty stt transcript"))

	time.Sleep(60 * time.Millisecond)
	if spk.continues.Load() != 1 {
		t.Fatalf("expected ContinueDialog even when abort occurs before speaking, got %d", spk.continues.Load())
	}
}

func TestCoordinatorThinkingPausesSleepGatesMicAndAllowsWakeInterrupt(t *testing.T) {
	cfg := config.Default()
	cfg.Speaker.CaptureBackend = "usock"
	cfg.Dialog.IdleTimeoutSec = 1
	cfg.Speaker.Pacer.TailGuardMs = 10

	eng := &fakeEngine{mode: engine.ModeModular}
	router := engine.NewRouter(engine.ModeModular)
	router.Register(eng)
	pacer := audio.NewPacer(48000, 4800, 0, nil)
	defer pacer.Close()
	spk := &fakeSpeaker{}

	coord := NewCoordinator(cfg, router, pacer, spk, nil)
	coord.idleTimeout = 80 * time.Millisecond
	coord.OnWakeUp("kws")
	coord.OnTurnThinking()

	// Ambient audio during thinking must be dropped without forwarding to engine.
	coord.OnRecordAudio(make([]byte, 320))
	if coord.SentAudioChunks.Load() != 0 {
		t.Fatalf("expected ambient audio dropped while thinking, sent=%d", coord.SentAudioChunks.Load())
	}

	// Wait longer than idleTimeout: must NOT sleep while thinking!
	time.Sleep(140 * time.Millisecond)
	if !coord.IsDialogActive() || !coord.IsAIThinking() {
		t.Fatalf("expected dialog active and thinking past idleTimeout, active=%v thinking=%v",
			coord.IsDialogActive(), coord.IsAIThinking())
	}

	// Wake word during thinking must interrupt once (deduplicated across paired kws + speech:Keyword).
	coord.OnWakeUp("kws")
	coord.OnWakeUp("speech:Keyword")
	if coord.IsAIThinking() {
		t.Fatal("expected thinking cleared after wake-word interrupt")
	}
	if eng.interrupts.Load() != 1 {
		t.Fatalf("expected exactly 1 interrupt on paired wake-word during thinking, got %d", eng.interrupts.Load())
	}
}

func TestCoordinatorResetDialogCommand(t *testing.T) {
	cfg := config.Default()
	cfg.Speaker.CaptureBackend = "usock"
	cfg.Speaker.Pacer.TailGuardMs = 10

	eng := &fakeEngine{mode: engine.ModeModular}
	router := engine.NewRouter(engine.ModeModular)
	router.Register(eng)
	pacer := audio.NewPacer(48000, 4800, 0, nil)
	defer pacer.Close()
	spk := &fakeSpeaker{}

	coord := NewCoordinator(cfg, router, pacer, spk, nil)
	coord.OnWakeUp("kws")

	reply, handled := coord.TryInterceptCommand("开启新对话")
	if !handled || reply == "" {
		t.Fatalf("expected reset command intercepted, got handled=%v reply=%q", handled, reply)
	}
	coord.OnTurnStart()
	coord.OnTurnFinished("开启新对话")
	time.Sleep(60 * time.Millisecond)

	if eng.resets.Load() != 1 {
		t.Fatalf("expected engine ResetSession called once after confirmation turn, got %d", eng.resets.Load())
	}
}

type fakeMediaController struct {
	wakeups       atomic.Int32
	sleeps        atomic.Int32
	playingEvents atomic.Int32
	deferred      atomic.Bool
	consumed      atomic.Int32
}

func (f *fakeMediaController) IsMediaSessionActive() bool         { return true }
func (f *fakeMediaController) OnVoiceWakeUp()                     { f.wakeups.Add(1) }
func (f *fakeMediaController) OnDialogSleep()                     { f.sleeps.Add(1) }
func (f *fakeMediaController) OnSpeakerPlayingEvent(_ []byte)     { f.playingEvents.Add(1) }
func (f *fakeMediaController) ConsumeDeferredPlayback() bool {
	if f.deferred.Swap(false) {
		f.consumed.Add(1)
		return true
	}
	return false
}
func (f *fakeMediaController) HandleVoiceControl(_ context.Context, userText string) (string, bool, bool) {
	if userText == "下一首" {
		f.deferred.Store(true)
		return "好的，下一首。", true, true
	}
	return "", false, false
}

func TestCoordinatorMediaHooksAndDeferredSleep(t *testing.T) {
	cfg := config.Default()
	cfg.Speaker.CaptureBackend = "usock"
	cfg.Speaker.Pacer.TailGuardMs = 10

	eng := &fakeEngine{mode: engine.ModeModular}
	router := engine.NewRouter(engine.ModeModular)
	router.Register(eng)
	pacer := audio.NewPacer(48000, 4800, 0, nil)
	defer pacer.Close()
	spk := &fakeSpeaker{}
	mediaCtrl := &fakeMediaController{}

	coord := NewCoordinator(cfg, router, pacer, spk, nil)
	coord.SetMediaController(mediaCtrl)

	rawPlaying := json.RawMessage(`"Idle"`)
	coord.OnSpeakerEvent(gateway.Event{Event: "playing", Data: &rawPlaying})
	if mediaCtrl.playingEvents.Load() != 1 {
		t.Fatalf("expected playing event forwarded to media controller")
	}

	coord.OnWakeUp("kws")
	if mediaCtrl.wakeups.Load() != 1 {
		t.Fatalf("expected OnVoiceWakeUp called")
	}

	reply, handled := coord.TryInterceptCommand("下一首")
	if !handled || reply == "" {
		t.Fatalf("expected media voice control intercepted")
	}
	coord.OnTurnStart()
	coord.OnTurnFinished("下一首")
	time.Sleep(60 * time.Millisecond)

	if mediaCtrl.consumed.Load() != 1 {
		t.Fatalf("expected ConsumeDeferredPlayback called after TTS confirmation")
	}
	if coord.IsDialogActive() {
		t.Fatalf("expected speaker to enter sleep so music plays cleanly")
	}
}

func TestMatchStandaloneEndCommandAndLocalSleep(t *testing.T) {
	kws := []string{"再见", "拜拜", "停止", "结束", "结束对话", "退出对话", "bye"}

	shouldMatch := map[string]string{
		"再见":         "再见",
		"好的，再见！":     "再见",
		"嗯，没事了，拜拜啦":  "拜拜",
		"好了，停止吧":     "停止",
		"小爱同学，退出对话吧": "退出对话",
		"就这样结束吧":     "结束",
		"ok bye!":    "bye",
	}
	for input, wantKw := range shouldMatch {
		gotKw, ok := MatchStandaloneEndCommand(input, kws)
		if !ok || gotKw != wantKw {
			t.Fatalf("MatchStandaloneEndCommand(%q) = (%q, %v), want (%q, true)", input, gotKw, ok, wantKw)
		}
	}

	shouldNotMatch := []string{
		"帮我停止刚才那个后台任务",
		"把飞书定时任务结束掉",
		"停止播放",
		"顺便查一下今天天气，再见",
		"电影什么时候结束",
		"stop the background job",
	}
	for _, input := range shouldNotMatch {
		if gotKw, ok := MatchStandaloneEndCommand(input, kws); ok {
			t.Fatalf("expected %q NOT matched as standalone end command, got %q", input, gotKw)
		}
	}

	cfg := config.Default()
	cfg.Speaker.CaptureBackend = "usock"
	cfg.Speaker.Pacer.TailGuardMs = 10
	cfg.Dialog.EndKeywords = kws

	eng := &fakeEngine{mode: engine.ModeModular}
	router := engine.NewRouter(engine.ModeModular)
	router.Register(eng)
	pacer := audio.NewPacer(48000, 4800, 0, nil)
	defer pacer.Close()
	spk := &fakeSpeaker{}

	coord := NewCoordinator(cfg, router, pacer, spk, nil)
	coord.OnWakeUp("kws")

	if _, handled := coord.TryInterceptCommand("帮我停止刚才那个后台任务"); handled {
		t.Fatalf("expected long task stop command NOT intercepted locally")
	}

	reply, handled := coord.TryInterceptCommand("ok bye")
	if !handled || reply != localFarewellReply {
		t.Fatalf("expected standalone farewell intercepted, got handled=%v reply=%q", handled, reply)
	}
	coord.OnTurnStart()
	coord.OnTurnFinished("ok bye")
	time.Sleep(60 * time.Millisecond)

	if coord.IsDialogActive() {
		t.Fatalf("expected speaker to enter sleep after local farewell")
	}
	if spk.rearms.Load() != 1 {
		t.Fatalf("expected ReArmRecordingForSleep called once, got %d", spk.rearms.Load())
	}
}
