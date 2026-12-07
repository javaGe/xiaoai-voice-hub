package modular

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/javaGe/xiaoai-voice-hub/internal/agent"
	"github.com/javaGe/xiaoai-voice-hub/internal/config"
	"github.com/javaGe/xiaoai-voice-hub/internal/engine"
	"github.com/javaGe/xiaoai-voice-hub/internal/stt"
	"github.com/javaGe/xiaoai-voice-hub/internal/tts"
)

const (
	maxUtteranceBytes    = 16000 * 2 * 60 // 60 seconds of 16kHz S16LE mono PCM
	minUtteranceBytes    = 16000 * 2 / 4  // 250ms minimum utterance length
	defaultSpeechRMS     = 260.0
	defaultVADSilenceDur = 1100 * time.Millisecond
	pcm24kBytesPerMS     = 48 // 24000Hz * 2 bytes / 1000ms

	defaultAckDelay          = 3200 * time.Millisecond
	defaultProgressDelay     = 12 * time.Second
	defaultLongProgressDelay = 28 * time.Second

	phraseAck          = "收到，我想一下。"
	phraseProgress     = "还在帮你处理，请稍等。"
	phraseLongProgress = "任务稍微复杂一点，正在执行中。"
	phraseTimeoutErr   = "抱歉，刚才处理超时了，任务可能还在后台执行，你可以稍后看下 Telegram，或者再说一次。"
	phraseGeneralErr   = "抱歉，刚才处理时出了点小问题，请再试一次。"
	phraseFarewell     = "好的，再见。"
)

type Engine struct {
	cfg         config.ModularEngineConfig
	transcriber stt.Transcriber
	agentProv   agent.Provider
	synthesizer tts.Synthesizer

	mu           sync.Mutex
	cb           engine.Callbacks
	runCtx       context.Context
	active       bool
	audioBuf     []byte
	heardSpeech  bool
	lastSpeechAt time.Time
	seedContext  string
	history      []agent.ChatMessage
	sessionSeq   uint64

	turnGen    uint64
	turnCancel context.CancelFunc
	turnActive bool
	vadEnabled bool
	vadSilence time.Duration

	ackDelay          time.Duration
	progressDelay     time.Duration
	longProgressDelay time.Duration

	fillerMu    sync.RWMutex
	fillerCache map[string][]byte
}

func NewEngine(
	cfg config.ModularEngineConfig,
	transcriber stt.Transcriber,
	agentProv agent.Provider,
	synthesizer tts.Synthesizer,
) *Engine {
	return &Engine{
		cfg:               cfg,
		transcriber:       transcriber,
		agentProv:         agentProv,
		synthesizer:       synthesizer,
		vadEnabled:        true,
		vadSilence:        defaultVADSilenceDur,
		ackDelay:          defaultAckDelay,
		progressDelay:     defaultProgressDelay,
		longProgressDelay: defaultLongProgressDelay,
		fillerCache:       make(map[string][]byte),
	}
}

// PrewarmFeedback synthesizes short waiting/fallback phrases once into RAM so voice feedback has near-zero latency.
func (e *Engine) PrewarmFeedback(ctx context.Context) {
	if e.synthesizer == nil {
		return
	}
	phrases := []string{
		phraseAck,
		phraseProgress,
		phraseLongProgress,
		phraseTimeoutErr,
		phraseGeneralErr,
		phraseFarewell,
	}
	warmCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for _, phrase := range phrases {
		if warmCtx.Err() != nil {
			return
		}
		if _, ok := e.getCachedPCM(phrase); ok {
			continue
		}
		var buf []byte
		err := e.synthesizer.Synthesize(warmCtx, phrase, func(pcm24k []byte) {
			buf = append(buf, pcm24k...)
		})
		if err == nil && len(buf) > 0 {
			e.setCachedPCM(phrase, buf)
		}
	}
}

func (e *Engine) getCachedPCM(text string) ([]byte, bool) {
	e.fillerMu.RLock()
	defer e.fillerMu.RUnlock()
	pcm, ok := e.fillerCache[text]
	return pcm, ok
}

func (e *Engine) setCachedPCM(text string, pcm []byte) {
	e.fillerMu.Lock()
	e.fillerCache[text] = append([]byte(nil), pcm...)
	e.fillerMu.Unlock()
}

func (e *Engine) Mode() engine.Mode {
	return engine.ModeModular
}

func (e *Engine) Start(ctx context.Context, callbacks engine.Callbacks) error {
	e.mu.Lock()
	e.cb = callbacks
	e.runCtx = ctx
	e.mu.Unlock()

	<-ctx.Done()
	e.Interrupt()
	return nil
}

func (e *Engine) Activate(_ context.Context, reason string, seedContext string) error {
	e.mu.Lock()
	e.active = true
	e.audioBuf = e.audioBuf[:0]
	e.heardSpeech = false
	if strings.TrimSpace(seedContext) != "" {
		e.seedContext = strings.TrimSpace(seedContext)
	}
	cb := e.cb
	e.mu.Unlock()

	log.Printf("🧠 模式 A（智能模式）已激活 (%s)", reason)
	if cb.OnReady != nil {
		cb.OnReady(0)
	}
	return nil
}

func (e *Engine) Deactivate(_ context.Context, reason string) error {
	e.mu.Lock()
	e.active = false
	e.audioBuf = e.audioBuf[:0]
	e.heardSpeech = false
	cancel := e.turnCancel
	e.turnCancel = nil
	e.turnActive = false
	e.turnGen++
	cb := e.cb
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if cb.OnDraftClear != nil {
		cb.OnDraftClear()
	}
	if cb.OnStandby != nil {
		cb.OnStandby()
	}
	log.Printf("💤 模式 A（智能模式）进入待机 (%s)", reason)
	return nil
}

func (e *Engine) PushAudio(pcm16k []byte) error {
	if len(pcm16k) == 0 {
		return nil
	}

	now := time.Now()
	rms := computePCM16RMS(pcm16k)
	shouldFinalize := false

	e.mu.Lock()
	if !e.active || e.turnActive {
		e.mu.Unlock()
		return nil
	}
	if len(e.audioBuf)+len(pcm16k) > maxUtteranceBytes {
		keep := maxUtteranceBytes - len(pcm16k)
		if keep < 0 {
			keep = 0
		}
		if keep > 0 && keep < len(e.audioBuf) {
			e.audioBuf = append([]byte(nil), e.audioBuf[len(e.audioBuf)-keep:]...)
		} else if keep == 0 {
			e.audioBuf = e.audioBuf[:0]
		}
	}
	e.audioBuf = append(e.audioBuf, pcm16k...)
	if rms >= defaultSpeechRMS {
		e.heardSpeech = true
		e.lastSpeechAt = now
	} else if e.vadEnabled && e.heardSpeech && !e.lastSpeechAt.IsZero() && now.Sub(e.lastSpeechAt) >= e.vadSilence {
		shouldFinalize = true
	}
	e.mu.Unlock()

	if shouldFinalize {
		return e.EndOfSpeech()
	}
	return nil
}

func (e *Engine) EndOfSpeech() error {
	e.mu.Lock()
	if !e.active || e.turnActive {
		e.mu.Unlock()
		return nil
	}
	pcm := make([]byte, len(e.audioBuf))
	copy(pcm, e.audioBuf)
	e.audioBuf = e.audioBuf[:0]
	heardSpeech := e.heardSpeech
	e.heardSpeech = false
	e.lastSpeechAt = time.Time{}

	if len(pcm) < minUtteranceBytes {
		cb := e.cb
		e.mu.Unlock()
		if cb.OnTurnAborted != nil {
			cb.OnTurnAborted(errors.New("utterance too short"))
		}
		return nil
	}
	if !heardSpeech && computePCM16RMS(pcm) < defaultSpeechRMS*0.6 {
		cb := e.cb
		e.mu.Unlock()
		if cb.OnTurnAborted != nil {
			cb.OnTurnAborted(errors.New("silence ignored"))
		}
		return nil
	}

	parentCtx := e.runCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	turnCtx, cancel := context.WithCancel(parentCtx)
	e.turnGen++
	gen := e.turnGen
	e.turnCancel = cancel
	e.turnActive = true
	seed := e.seedContext
	e.seedContext = ""
	historySnap := append([]agent.ChatMessage(nil), e.history...)
	cb := e.cb
	e.mu.Unlock()

	go e.runTurn(turnCtx, gen, pcm, seed, historySnap, cb)
	return nil
}

func (e *Engine) Interrupt() error {
	e.mu.Lock()
	e.audioBuf = e.audioBuf[:0]
	e.heardSpeech = false
	e.lastSpeechAt = time.Time{}
	e.turnGen++
	cancel := e.turnCancel
	e.turnCancel = nil
	e.turnActive = false
	cb := e.cb
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if cb.OnDraftClear != nil {
		cb.OnDraftClear()
	}
	return nil
}

func (e *Engine) ResetSession() {
	_ = e.Interrupt()
	e.mu.Lock()
	e.history = nil
	e.seedContext = ""
	e.sessionSeq++
	e.mu.Unlock()
}

func (e *Engine) currentSessionKey() string {
	base := strings.TrimSpace(e.cfg.Agent.SessionKey)
	if base == "" {
		return ""
	}
	e.mu.Lock()
	seq := e.sessionSeq
	e.mu.Unlock()
	if seq == 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, seq)
}

func (e *Engine) finishTurnState(gen uint64) {
	e.mu.Lock()
	if e.turnGen == gen {
		if e.turnCancel != nil {
			e.turnCancel()
			e.turnCancel = nil
		}
		e.turnActive = false
	}
	e.mu.Unlock()
}

func (e *Engine) isCurrentTurn(gen uint64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.turnGen == gen
}

func (e *Engine) appendHistory(userText, aiText string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if strings.TrimSpace(userText) != "" {
		e.history = append(e.history, agent.ChatMessage{Role: "user", Content: userText})
	}
	if strings.TrimSpace(aiText) != "" {
		e.history = append(e.history, agent.ChatMessage{Role: "assistant", Content: aiText})
	}
	const maxHistoryMessages = 16
	if len(e.history) > maxHistoryMessages {
		e.history = e.history[len(e.history)-maxHistoryMessages:]
	}
}

func (e *Engine) runTurn(
	ctx context.Context,
	gen uint64,
	pcm16k []byte,
	seedContext string,
	history []agent.ChatMessage,
	cb engine.Callbacks,
) {
	defer e.finishTurnState(gen)

	turnStartAt := time.Now()

	// 1. Speech-to-Text
	sttStart := time.Now()
	userText, err := e.transcriber.Transcribe(ctx, pcm16k)
	sttMS := time.Since(sttStart).Milliseconds()
	if err != nil {
		if ctx.Err() != nil || !e.isCurrentTurn(gen) {
			return
		}
		log.Printf("❌ [模式A] STT 识别失败 (%dms): %v", sttMS, err)
		if cb.OnTurnAborted != nil {
			cb.OnTurnAborted(fmt.Errorf("stt failed: %w", err))
		}
		return
	}
	userText = strings.TrimSpace(userText)
	if userText == "" || !hasMeaningfulSpeech(userText) {
		if ctx.Err() != nil || !e.isCurrentTurn(gen) {
			return
		}
		if userText == "" {
			log.Printf("ℹ️ [模式A] STT 未识别出有效文本 (%dms)", sttMS)
		} else {
			log.Printf("ℹ️ [模式A] 忽略无意义标点/杂音 (%dms): %q", sttMS, userText)
		}
		if cb.OnTurnAborted != nil {
			cb.OnTurnAborted(errors.New("empty stt transcript"))
		}
		return
	}
	log.Printf("🗣️ [模式A] 用户说 (%dms): %s", sttMS, userText)

	if cb.OnTurnThinking != nil {
		cb.OnTurnThinking()
	}
	if cb.OnUserTranscript != nil {
		cb.OnUserTranscript(userText, true)
	}
	if cb.OnDraftUpdate != nil {
		cb.OnDraftUpdate(userText, "")
	}

	// 2. Check local command interception (e.g. "切换语音模式") before calling Agent.
	if cb.TryInterceptCommand != nil {
		if reply, handled := cb.TryInterceptCommand(userText); handled {
			e.speakSingleReply(ctx, gen, userText, reply, turnStartAt, cb)
			return
		}
	}

	// 3. Stream Agent reply -> SentenceSplitter -> sequential TTS -> AudioPacer
	type ttsItem struct {
		text      string
		cacheable bool
	}
	splitter := tts.NewSentenceSplitter(
		e.cfg.TTS.FirstSentenceMinChars,
		e.cfg.TTS.SentenceMaxChars,
	)
	sentenceCh := make(chan ttsItem, 32)

	var (
		ttsErrMu      sync.Mutex
		firstTTSErr   error
		turnStarted   bool
		totalPCMBytes int64
		firstAudioAt  time.Time
		ttsDone       = make(chan struct{})
		agentTTFTAt   time.Time
		draftBuilder  strings.Builder
	)

	emitPCM := func(pcm24k []byte) {
		if len(pcm24k) == 0 || ctx.Err() != nil || !e.isCurrentTurn(gen) {
			return
		}
		if !turnStarted {
			turnStarted = true
			firstAudioAt = time.Now()
			if cb.OnTurnStart != nil {
				cb.OnTurnStart()
			}
		}
		totalPCMBytes += int64(len(pcm24k))
		if cb.OnAudio24k != nil {
			cb.OnAudio24k(pcm24k)
		}
	}

	go func() {
		defer close(ttsDone)
		type ttsJob struct {
			item ttsItem
			done chan struct{}
			pcm  []byte
			err  error
		}
		const maxConcurrentTTS = 3
		sem := make(chan struct{}, maxConcurrentTTS)
		jobCh := make(chan *ttsJob, 32)
		ttsStop := make(chan struct{})
		defer close(ttsStop)

		go func() {
			defer close(jobCh)
			for item := range sentenceCh {
				if ctx.Err() != nil || !e.isCurrentTurn(gen) {
					return
				}
				job := &ttsJob{
					item: item,
					done: make(chan struct{}),
				}
				if item.cacheable {
					if cached, ok := e.getCachedPCM(item.text); ok && len(cached) > 0 {
						job.pcm = cached
						close(job.done)
						select {
						case jobCh <- job:
						case <-ttsStop:
							return
						case <-ctx.Done():
							return
						}
						continue
					}
				}
				select {
				case sem <- struct{}{}:
				case <-ttsStop:
					return
				case <-ctx.Done():
					return
				}
				select {
				case jobCh <- job:
				case <-ttsStop:
					<-sem
					return
				case <-ctx.Done():
					<-sem
					return
				}
				go func(j *ttsJob) {
					defer func() {
						<-sem
						close(j.done)
					}()
					if ctx.Err() != nil || !e.isCurrentTurn(gen) {
						return
					}
					ttsStart := time.Now()
					var buf []byte
					err := e.synthesizer.Synthesize(ctx, j.item.text, func(pcm24k []byte) {
						buf = append(buf, pcm24k...)
					})
					if err != nil {
						if ctx.Err() == nil && e.isCurrentTurn(gen) {
							log.Printf("❌ [模式A] TTS 合成失败 (%dms, text=%q): %v", time.Since(ttsStart).Milliseconds(), j.item.text, err)
						}
						j.err = err
						return
					}
					j.pcm = buf
					if j.item.cacheable && len(buf) > 0 {
						e.setCachedPCM(j.item.text, buf)
					}
				}(job)
			}
		}()

		for job := range jobCh {
			select {
			case <-job.done:
			case <-ctx.Done():
				return
			}
			if ctx.Err() != nil || !e.isCurrentTurn(gen) {
				return
			}
			if job.err != nil {
				ttsErrMu.Lock()
				if firstTTSErr == nil {
					firstTTSErr = job.err
				}
				ttsErrMu.Unlock()
				if job.item.cacheable {
					continue
				}
				return
			}
			if len(job.pcm) > 0 {
				emitPCM(job.pcm)
			}
		}
	}()

	feedbackStop := make(chan struct{})
	feedbackDone := make(chan struct{})
	var stopFeedbackOnce sync.Once
	stopFeedback := func() {
		stopFeedbackOnce.Do(func() { close(feedbackStop) })
	}

	go func() {
		defer close(feedbackDone)
		type stage struct {
			at   time.Duration
			text string
		}
		stages := []stage{
			{at: e.ackDelay, text: phraseAck},
			{at: e.progressDelay, text: phraseProgress},
			{at: e.longProgressDelay, text: phraseLongProgress},
		}
		var elapsed time.Duration
		for _, st := range stages {
			if st.at <= 0 || st.at <= elapsed {
				continue
			}
			wait := st.at - elapsed
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
				elapsed = st.at
			case <-feedbackStop:
				timer.Stop()
				return
			case <-ctx.Done():
				timer.Stop()
				return
			}
			if !e.isCurrentTurn(gen) {
				return
			}
			select {
			case sentenceCh <- ttsItem{text: st.text, cacheable: true}:
			case <-feedbackStop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()

	agentStart := time.Now()
	systemPrompt := e.cfg.Agent.SystemPrompt
	if seedContext != "" {
		systemPrompt = strings.TrimSpace(systemPrompt) + "\n\n最近跨模式对话上下文摘要：\n" + seedContext
	}

	fullReply, agentErr := e.agentProv.StreamReply(
		ctx,
		e.currentSessionKey(),
		systemPrompt,
		history,
		userText,
		agent.StreamCallbacks{
			OnDelta: func(delta string) {
				if delta == "" || ctx.Err() != nil || !e.isCurrentTurn(gen) {
					return
				}
				stopFeedback()
				if agentTTFTAt.IsZero() {
					agentTTFTAt = time.Now()
				}
				draftBuilder.WriteString(delta)
				if cb.OnDraftUpdate != nil {
					cb.OnDraftUpdate(userText, draftBuilder.String())
				}
				for _, sentence := range splitter.Push(delta) {
					select {
					case sentenceCh <- ttsItem{text: sentence}:
					case <-ctx.Done():
						return
					}
				}
			},
		},
	)
	stopFeedback()
	<-feedbackDone

	if agentErr == nil && ctx.Err() == nil && e.isCurrentTurn(gen) {
		if tail := splitter.Flush(); tail != "" {
			select {
			case sentenceCh <- ttsItem{text: tail}:
			case <-ctx.Done():
			}
		}
	}

	var fallbackSpoken string
	if agentErr != nil && ctx.Err() == nil && e.isCurrentTurn(gen) && draftBuilder.Len() == 0 {
		if isTimeoutErr(agentErr) {
			fallbackSpoken = phraseTimeoutErr
		} else {
			fallbackSpoken = phraseGeneralErr
		}
		select {
		case sentenceCh <- ttsItem{text: fallbackSpoken, cacheable: true}:
		case <-ctx.Done():
		}
	}

	close(sentenceCh)
	<-ttsDone

	if ctx.Err() != nil || !e.isCurrentTurn(gen) {
		return
	}

	if agentErr != nil {
		log.Printf("❌ [模式A] Agent 推理失败: %v", agentErr)
		if cb.OnDraftClear != nil {
			cb.OnDraftClear()
		}
		if fallbackSpoken != "" && turnStarted && totalPCMBytes > 0 {
			if cb.OnAIText != nil {
				cb.OnAIText(fallbackSpoken)
			}
			if cb.OnTurnFinished != nil {
				cb.OnTurnFinished(userText, fallbackSpoken, totalPCMBytes/pcm24kBytesPerMS, time.Since(turnStartAt).Milliseconds())
			}
			return
		}
		if cb.OnTurnAborted != nil {
			cb.OnTurnAborted(fmt.Errorf("agent failed: %w", agentErr))
		}
		return
	}

	ttsErrMu.Lock()
	ttsErr := firstTTSErr
	ttsErrMu.Unlock()
	if ttsErr != nil && totalPCMBytes == 0 {
		if cb.OnDraftClear != nil {
			cb.OnDraftClear()
		}
		if cb.OnTurnAborted != nil {
			cb.OnTurnAborted(fmt.Errorf("tts failed: %w", ttsErr))
		}
		return
	}

	cleanedReply := tts.SanitizeForSpeech(fullReply)
	if cleanedReply == "" {
		cleanedReply = strings.TrimSpace(fullReply)
	}
	e.appendHistory(userText, cleanedReply)

	var latencyMS int64
	if !firstAudioAt.IsZero() {
		latencyMS = firstAudioAt.Sub(turnStartAt).Milliseconds()
	} else {
		latencyMS = time.Since(turnStartAt).Milliseconds()
	}
	var ttftMS int64
	if !agentTTFTAt.IsZero() {
		ttftMS = agentTTFTAt.Sub(agentStart).Milliseconds()
	}
	audioMS := totalPCMBytes / pcm24kBytesPerMS

	log.Printf("🤖 [模式A] 完成 (stt=%dms, agent_ttft=%dms, first_audio=%dms, audio=%dms): %s",
		sttMS, ttftMS, latencyMS, audioMS, cleanedReply)

	if !turnStarted {
		// Agent returned non-speakable text (e.g. code-only) — safely unlock mic.
		if cb.OnDraftClear != nil {
			cb.OnDraftClear()
		}
		if cb.OnTurnAborted != nil {
			cb.OnTurnAborted(errors.New("no speakable audio generated"))
		}
		return
	}

	if cb.OnAIText != nil {
		cb.OnAIText(cleanedReply)
	}
	if cb.OnDraftClear != nil {
		cb.OnDraftClear()
	}
	if cb.OnTurnFinished != nil {
		cb.OnTurnFinished(userText, cleanedReply, audioMS, latencyMS)
	}
}

func (e *Engine) speakSingleReply(
	ctx context.Context,
	gen uint64,
	userText string,
	reply string,
	turnStartAt time.Time,
	cb engine.Callbacks,
) {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		if cb.OnDraftClear != nil {
			cb.OnDraftClear()
		}
		if cb.OnTurnAborted != nil {
			cb.OnTurnAborted(errors.New("command handled silently"))
		}
		return
	}
	if cb.OnDraftUpdate != nil {
		cb.OnDraftUpdate(userText, reply)
	}

	var (
		turnStarted   bool
		totalPCMBytes int64
		firstAudioAt  time.Time
	)
	emitChunk := func(pcm24k []byte) {
		if len(pcm24k) == 0 || ctx.Err() != nil || !e.isCurrentTurn(gen) {
			return
		}
		if !turnStarted {
			turnStarted = true
			firstAudioAt = time.Now()
			if cb.OnTurnStart != nil {
				cb.OnTurnStart()
			}
		}
		totalPCMBytes += int64(len(pcm24k))
		if cb.OnAudio24k != nil {
			cb.OnAudio24k(pcm24k)
		}
	}

	var err error
	if cached, ok := e.getCachedPCM(reply); ok && len(cached) > 0 {
		emitChunk(cached)
	} else {
		var cacheBuf []byte
		shouldCache := len([]rune(reply)) <= 24
		err = e.synthesizer.Synthesize(ctx, reply, func(pcm24k []byte) {
			if shouldCache {
				cacheBuf = append(cacheBuf, pcm24k...)
			}
			emitChunk(pcm24k)
		})
		if err == nil && shouldCache && len(cacheBuf) > 0 {
			e.setCachedPCM(reply, cacheBuf)
		}
	}
	if ctx.Err() != nil || !e.isCurrentTurn(gen) {
		return
	}
	if err != nil || !turnStarted {
		log.Printf("⚠️ [模式A] 指令确认播报失败: %v", err)
		if cb.OnDraftClear != nil {
			cb.OnDraftClear()
		}
		if cb.OnTurnAborted != nil {
			if err == nil {
				err = errors.New("empty confirmation audio")
			}
			cb.OnTurnAborted(err)
		}
		return
	}

	latencyMS := firstAudioAt.Sub(turnStartAt).Milliseconds()
	audioMS := totalPCMBytes / pcm24kBytesPerMS
	if cb.OnAIText != nil {
		cb.OnAIText(reply)
	}
	if cb.OnDraftClear != nil {
		cb.OnDraftClear()
	}
	if cb.OnTurnFinished != nil {
		cb.OnTurnFinished(userText, reply, audioMS, latencyMS)
	}
}

func computePCM16RMS(pcm []byte) float64 {
	samples := len(pcm) / 2
	if samples == 0 {
		return 0
	}
	var sumSq float64
	for i := 0; i < samples; i++ {
		sample := float64(int16(binary.LittleEndian.Uint16(pcm[i*2 : i*2+2])))
		sumSq += sample * sample
	}
	return math.Sqrt(sumSq / float64(samples))
}

func hasMeaningfulSpeech(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded")
}
