package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

type Mode string

const (
	ModeModular    Mode = "modular"
	ModeNativeLive Mode = "native_live"
)

var ErrEngineNotRegistered = errors.New("voice engine not registered for mode")

// Callbacks bridges engine events back to the Dialog Coordinator and AudioPacer.
type Callbacks struct {
	OnConnecting          func()
	OnReady               func(connectMS int64)
	OnStandby             func()
	OnDisconnected        func(err error, idle bool)
	OnUserTranscript      func(text string, final bool)
	TryInterceptCommand   func(userText string) (spokenReply string, handled bool)
	OnDraftUpdate         func(userText, aiText string)
	OnDraftClear          func()
	OnTurnThinking        func()
	OnTurnStart           func()
	OnAudio24k            func(pcm24k []byte)
	OnAIText              func(text string)
	OnTurnFinished        func(userText, aiText string, audioMS, latencyMS int64)
	OnTurnAborted         func(err error)
	OnInterruptedByServer func()
	OnUsage               func(prompt, response, total int32)
}

// VoiceEngine abstracts Mode A (Modular STT->Agent->TTS) and Mode B (Gemini Live).
type VoiceEngine interface {
	Mode() Mode
	Start(ctx context.Context, callbacks Callbacks) error
	Activate(ctx context.Context, reason string, seedContext string) error
	Deactivate(ctx context.Context, reason string) error
	PushAudio(pcm16k []byte) error
	EndOfSpeech() error
	Interrupt() error
	ResetSession()
}

// Router coordinates registered VoiceEngine implementations and active mode switching.
type Router struct {
	mu          sync.RWMutex
	engines     map[Mode]VoiceEngine
	defaultMode Mode
	activeMode  Mode
}

func NewRouter(defaultMode Mode) *Router {
	return &Router{
		engines:     make(map[Mode]VoiceEngine),
		defaultMode: defaultMode,
		activeMode:  defaultMode,
	}
}

func (r *Router) Register(eng VoiceEngine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.engines[eng.Mode()] = eng
}

func (r *Router) DefaultMode() Mode {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.defaultMode
}

func (r *Router) ActiveMode() Mode {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.activeMode
}

func (r *Router) ActiveEngine() (VoiceEngine, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	eng, ok := r.engines[r.activeMode]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrEngineNotRegistered, r.activeMode)
	}
	return eng, nil
}

// SwitchMode deactivates the current engine and switches activeMode to target.
func (r *Router) SwitchMode(ctx context.Context, target Mode, seedContext string) error {
	r.mu.Lock()
	next, ok := r.engines[target]
	if !ok {
		r.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrEngineNotRegistered, target)
	}
	prev := r.engines[r.activeMode]
	if r.activeMode == target {
		r.mu.Unlock()
		return nil
	}
	r.activeMode = target
	r.mu.Unlock()

	if prev != nil {
		_ = prev.Deactivate(ctx, "mode_switch")
	}
	return next.Activate(ctx, "mode_switch", seedContext)
}

// ResetToDefault deactivates the active engine and restores defaultMode (used on sleep).
func (r *Router) ResetToDefault(ctx context.Context, reason string) error {
	r.mu.Lock()
	prev := r.engines[r.activeMode]
	if _, ok := r.engines[r.defaultMode]; ok {
		r.activeMode = r.defaultMode
	}
	r.mu.Unlock()

	if prev != nil {
		return prev.Deactivate(ctx, reason)
	}
	return nil
}
