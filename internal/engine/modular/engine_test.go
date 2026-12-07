package modular

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javaGe/xiaoai-voice-hub/internal/agent"
	"github.com/javaGe/xiaoai-voice-hub/internal/config"
	"github.com/javaGe/xiaoai-voice-hub/internal/engine"
)

type fakeSTT struct {
	text string
	err  error
}

func (f *fakeSTT) Transcribe(_ context.Context, _ []byte) (string, error) {
	return f.text, f.err
}

type fakeAgent struct {
	deltas []string
	delay  time.Duration
	err    error
	called atomic.Int32
}

func (f *fakeAgent) StreamReply(ctx context.Context, _ string, _ string, _ []agent.ChatMessage, _ string, cb agent.StreamCallbacks) (string, error) {
	f.called.Add(1)
	if f.err != nil {
		return "", f.err
	}
	var full string
	for _, d := range f.deltas {
		if f.delay > 0 {
			select {
			case <-time.After(f.delay):
			case <-ctx.Done():
				return full, ctx.Err()
			}
		}
		full += d
		if cb.OnDelta != nil {
			cb.OnDelta(d)
		}
	}
	return full, nil
}

type fakeTTS struct {
	mu        sync.Mutex
	sentences []string
	err       error
}

func (f *fakeTTS) Synthesize(_ context.Context, text string, onPCM24k func([]byte)) error {
	f.mu.Lock()
	f.sentences = append(f.sentences, text)
	f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	onPCM24k(make([]byte, 4800))
	return nil
}

func loudPCM16k(durationMS int) []byte {
	samples := 16 * durationMS
	buf := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		val := int16(2000)
		if i%2 == 1 {
			val = -2000
		}
		binary.LittleEndian.PutUint16(buf[i*2:i*2+2], uint16(val))
	}
	return buf
}

func TestModularEngineStreamingTurn(t *testing.T) {
	cfg := config.Default().Engines.Modular
	st := &fakeSTT{text: "今天天气怎么样"}
	ag := &fakeAgent{deltas: []string{"今天北京晴朗，", "最高气温 22 度。"}}
	tt := &fakeTTS{}

	eng := NewEngine(cfg, st, ag, tt)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	doneCh := make(chan string, 1)
	var audioBytes atomic.Int64
	go func() {
		_ = eng.Start(ctx, engine.Callbacks{
			OnAudio24k: func(pcm []byte) {
				audioBytes.Add(int64(len(pcm)))
			},
			OnTurnFinished: func(_ string, aiText string, _ int64, _ int64) {
				doneCh <- aiText
			},
		})
	}()

	time.Sleep(20 * time.Millisecond)
	_ = eng.Activate(ctx, "test", "")
	_ = eng.PushAudio(loudPCM16k(500))
	_ = eng.EndOfSpeech()

	select {
	case got := <-doneCh:
		if got != "今天北京晴朗，最高气温 22 度。" {
			t.Fatalf("unexpected reply: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for turn finish")
	}
	if audioBytes.Load() == 0 {
		t.Fatal("expected non-zero PCM audio output")
	}
}

func TestModularEngineInterceptCommandSkipsAgent(t *testing.T) {
	cfg := config.Default().Engines.Modular
	st := &fakeSTT{text: "切换语音模式"}
	ag := &fakeAgent{deltas: []string{"不应调用"}}
	tt := &fakeTTS{}

	eng := NewEngine(cfg, st, ag, tt)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	doneCh := make(chan string, 1)
	go func() {
		_ = eng.Start(ctx, engine.Callbacks{
			TryInterceptCommand: func(userText string) (string, bool) {
				if userText == "切换语音模式" {
					return "好的，已切换到语音模式", true
				}
				return "", false
			},
			OnTurnFinished: func(_ string, aiText string, _ int64, _ int64) {
				doneCh <- aiText
			},
		})
	}()

	time.Sleep(20 * time.Millisecond)
	_ = eng.Activate(ctx, "test", "")
	_ = eng.PushAudio(loudPCM16k(400))
	_ = eng.EndOfSpeech()

	select {
	case got := <-doneCh:
		if got != "好的，已切换到语音模式" {
			t.Fatalf("unexpected confirmation text: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for command confirmation")
	}
	if ag.called.Load() != 0 {
		t.Fatalf("expected agent not to be called on intercepted command, got %d", ag.called.Load())
	}
}

func TestModularEngineErrorTriggersTurnAborted(t *testing.T) {
	cfg := config.Default().Engines.Modular
	st := &fakeSTT{err: errors.New("stt offline")}
	ag := &fakeAgent{}
	tt := &fakeTTS{}

	eng := NewEngine(cfg, st, ag, tt)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	abortCh := make(chan error, 1)
	go func() {
		_ = eng.Start(ctx, engine.Callbacks{
			OnTurnAborted: func(err error) {
				abortCh <- err
			},
		})
	}()

	time.Sleep(20 * time.Millisecond)
	_ = eng.Activate(ctx, "test", "")
	_ = eng.PushAudio(loudPCM16k(400))
	_ = eng.EndOfSpeech()

	select {
	case err := <-abortCh:
		if err == nil {
			t.Fatal("expected non-nil abort error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnTurnAborted")
	}
}

func TestModularEngineIgnoresPunctuationNoise(t *testing.T) {
	cfg := config.Default().Engines.Modular
	st := &fakeSTT{text: "."}
	ag := &fakeAgent{deltas: []string{"不应触发"}}
	tt := &fakeTTS{}

	eng := NewEngine(cfg, st, ag, tt)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	abortCh := make(chan error, 1)
	var thinkingCalled atomic.Int32
	go func() {
		_ = eng.Start(ctx, engine.Callbacks{
			OnTurnThinking: func() { thinkingCalled.Add(1) },
			OnTurnAborted:  func(err error) { abortCh <- err },
		})
	}()

	time.Sleep(20 * time.Millisecond)
	_ = eng.Activate(ctx, "test", "")
	_ = eng.PushAudio(loudPCM16k(400))
	_ = eng.EndOfSpeech()

	select {
	case <-abortCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for noise abort")
	}
	if ag.called.Load() != 0 {
		t.Fatalf("expected agent not called for punctuation noise, got %d", ag.called.Load())
	}
	if thinkingCalled.Load() != 0 {
		t.Fatalf("expected OnTurnThinking not called for punctuation noise, got %d", thinkingCalled.Load())
	}
}

func TestModularEngineWaitFeedbackAndSpokenTimeoutFallback(t *testing.T) {
	cfg := config.Default().Engines.Modular
	st := &fakeSTT{text: "帮我查飞书多维表格"}
	ag := &fakeAgent{deltas: []string{"建好了。"}, delay: 120 * time.Millisecond}
	tt := &fakeTTS{}

	eng := NewEngine(cfg, st, ag, tt)
	eng.ackDelay = 25 * time.Millisecond
	eng.progressDelay = 75 * time.Millisecond
	eng.longProgressDelay = 0

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	doneCh := make(chan string, 1)
	var thinkingCalled atomic.Int32
	go func() {
		_ = eng.Start(ctx, engine.Callbacks{
			OnTurnThinking: func() { thinkingCalled.Add(1) },
			OnTurnFinished: func(_ string, aiText string, _ int64, _ int64) { doneCh <- aiText },
		})
	}()

	time.Sleep(20 * time.Millisecond)
	_ = eng.Activate(ctx, "test", "")
	_ = eng.PushAudio(loudPCM16k(400))
	_ = eng.EndOfSpeech()

	select {
	case got := <-doneCh:
		if got != "建好了。" {
			t.Fatalf("unexpected final reply: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow agent turn")
	}
	if thinkingCalled.Load() != 1 {
		t.Fatalf("expected OnTurnThinking called once, got %d", thinkingCalled.Load())
	}
	tt.mu.Lock()
	gotSentences := append([]string(nil), tt.sentences...)
	tt.mu.Unlock()
	if len(gotSentences) < 2 || gotSentences[0] != phraseAck {
		t.Fatalf("expected ack feedback before reply, got %#v", gotSentences)
	}

	// Timeout error should speak fallback instead of dying silently.
	st.text = "查一下很慢的任务"
	ag.err = context.DeadlineExceeded
	ag.delay = 0
	_ = eng.PushAudio(loudPCM16k(400))
	_ = eng.EndOfSpeech()

	select {
	case got := <-doneCh:
		if got != phraseTimeoutErr {
			t.Fatalf("expected spoken timeout fallback %q, got %q", phraseTimeoutErr, got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for spoken timeout fallback")
	}
}

func TestModularEngineLocalFarewellUsesPrewarmedCacheWithoutAgent(t *testing.T) {
	cfg := config.Default().Engines.Modular
	st := &fakeSTT{text: "再见"}
	ag := &fakeAgent{deltas: []string{"不应该被调用"}}
	tt := &fakeTTS{}

	eng := NewEngine(cfg, st, ag, tt)
	eng.PrewarmFeedback(context.Background())

	tt.mu.Lock()
	prewarmCalls := len(tt.sentences)
	tt.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	doneCh := make(chan string, 1)
	go func() {
		_ = eng.Start(ctx, engine.Callbacks{
			TryInterceptCommand: func(userText string) (string, bool) {
				if userText == "再见" {
					return phraseFarewell, true
				}
				return "", false
			},
			OnTurnFinished: func(_ string, aiText string, _ int64, _ int64) {
				doneCh <- aiText
			},
		})
	}()

	time.Sleep(20 * time.Millisecond)
	_ = eng.Activate(ctx, "test", "")
	_ = eng.PushAudio(loudPCM16k(400))
	_ = eng.EndOfSpeech()

	select {
	case got := <-doneCh:
		if got != phraseFarewell {
			t.Fatalf("unexpected farewell reply: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for local farewell reply")
	}

	if ag.called.Load() != 0 {
		t.Fatalf("expected agent NOT called for local farewell, got %d", ag.called.Load())
	}
	tt.mu.Lock()
	afterCalls := len(tt.sentences)
	tt.mu.Unlock()
	if afterCalls != prewarmCalls {
		t.Fatalf("expected prewarmed TTS cache hit with zero extra synth calls, before=%d after=%d", prewarmCalls, afterCalls)
	}
}
