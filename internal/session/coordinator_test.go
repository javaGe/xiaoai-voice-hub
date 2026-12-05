package session

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/audio"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/config"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/engine"
)

type fakeEngine struct {
	mode         engine.Mode
	activates    atomic.Int32
	deactivates  atomic.Int32
	interrupts   atomic.Int32
	pushedChunks atomic.Int32
	streamEnds   atomic.Int32
}

func (f *fakeEngine) Mode() engine.Mode                                    { return f.mode }
func (f *fakeEngine) Start(context.Context, engine.Callbacks) error        { return nil }
func (f *fakeEngine) Activate(context.Context, string, string) error       { f.activates.Add(1); return nil }
func (f *fakeEngine) Deactivate(context.Context, string) error             { f.deactivates.Add(1); return nil }
func (f *fakeEngine) PushAudio([]byte) error                               { f.pushedChunks.Add(1); return nil }
func (f *fakeEngine) EndOfSpeech() error                                   { f.streamEnds.Add(1); return nil }
func (f *fakeEngine) Interrupt() error                                     { f.interrupts.Add(1); return nil }
func (f *fakeEngine) ResetSession()                                        {}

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
