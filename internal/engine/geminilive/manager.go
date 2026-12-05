package geminilive

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/genai"
)

const DefaultAudioBufBytes = 256 * 1024 // ~8s of 16kHz S16LE PCM

type realtimeSender interface {
	SendRealtimeInput(input genai.LiveRealtimeInput) error
}

// SessionManager manages lazy activation of Gemini Live and buffers up to ~8s of
// incoming 16kHz PCM audio while the WebSocket handshake completes so the first
// syllables after wake-up are never lost.
type SessionManager struct {
	mu           sync.Mutex
	sendMu       sync.Mutex
	active       bool
	flushing     bool
	activatedAt  time.Time
	cancelSess   context.CancelFunc
	currentSess  realtimeSender
	pendingAudio [][]byte
	pendingBytes int
	pendingEnd   bool
	maxBufBytes  int
	droppedBuf   uint64
	wakeCh       chan struct{}

	SentChunks    atomic.Uint64
	SendErrCount  atomic.Uint64
	OnActivateCb  func(needsConnect bool)
}

func NewSessionManager(maxBufBytes int) *SessionManager {
	if maxBufBytes <= 0 {
		maxBufBytes = DefaultAudioBufBytes
	}
	return &SessionManager{
		maxBufBytes: maxBufBytes,
		wakeCh:      make(chan struct{}, 1),
	}
}

func (m *SessionManager) IsActive() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

func (m *SessionManager) Activate(reason string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	alreadyActive := m.active
	hasSess := m.currentSess != nil
	if !alreadyActive {
		m.active = true
		m.activatedAt = time.Now()
	}
	cb := m.OnActivateCb
	m.mu.Unlock()

	if !alreadyActive {
		log.Printf("⚡ 按需唤醒 Gemini Live 会话 (%s)", reason)
		if cb != nil {
			cb(!hasSess)
		}
		select {
		case m.wakeCh <- struct{}{}:
		default:
		}
		return true
	}
	return false
}

func (m *SessionManager) Deactivate(reason string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	wasActive := m.active
	cancel := m.cancelSess
	m.active = false
	m.flushing = false
	m.cancelSess = nil
	m.currentSess = nil
	m.pendingAudio = nil
	m.pendingBytes = 0
	m.pendingEnd = false
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if wasActive {
		log.Printf("💤 请求关闭 Gemini Live 会话 (%s)", reason)
	}
	return wasActive
}

func (m *SessionManager) WaitUntilActive(ctx context.Context) bool {
	for {
		if ctx.Err() != nil {
			return false
		}
		if m.IsActive() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-m.wakeCh:
		}
	}
}

func (m *SessionManager) BeginSession(parent context.Context) (context.Context, context.CancelFunc, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.active || parent.Err() != nil {
		return nil, nil, false
	}
	sessCtx, cancel := context.WithCancel(parent)
	m.cancelSess = cancel
	return sessCtx, cancel, true
}

func (m *SessionManager) EndSession(cancel context.CancelFunc) {
	m.mu.Lock()
	m.cancelSess = nil
	if !m.active {
		m.currentSess = nil
		m.flushing = false
		m.pendingAudio = nil
		m.pendingBytes = 0
		m.pendingEnd = false
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *SessionManager) AttachAndFlush(sess realtimeSender) (flushedChunks int, flushedEnd bool, attached bool) {
	m.sendMu.Lock()
	defer m.sendMu.Unlock()

	m.mu.Lock()
	if !m.active {
		m.mu.Unlock()
		return 0, false, false
	}
	m.currentSess = sess
	m.flushing = true
	m.mu.Unlock()

	for {
		m.mu.Lock()
		if !m.active || m.currentSess != sess {
			m.flushing = false
			m.mu.Unlock()
			return flushedChunks, flushedEnd, false
		}
		if len(m.pendingAudio) == 0 && !m.pendingEnd {
			m.flushing = false
			m.mu.Unlock()
			return flushedChunks, flushedEnd, true
		}
		batch := m.pendingAudio
		m.pendingAudio = nil
		m.pendingBytes = 0
		needEnd := m.pendingEnd
		m.pendingEnd = false
		m.mu.Unlock()

		for _, chunk := range batch {
			if err := sess.SendRealtimeInput(genai.LiveRealtimeInput{
				Audio: &genai.Blob{
					Data:     chunk,
					MIMEType: "audio/pcm;rate=16000",
				},
			}); err != nil {
				m.SendErrCount.Add(1)
				log.Printf("❌ flush buffered audio to Gemini: %v", err)
				m.mu.Lock()
				if m.currentSess == sess {
					m.flushing = false
				}
				m.mu.Unlock()
				return flushedChunks, flushedEnd, false
			}
			m.SentChunks.Add(1)
			flushedChunks++
		}

		if needEnd {
			if err := sess.SendRealtimeInput(genai.LiveRealtimeInput{
				AudioStreamEnd: true,
			}); err != nil {
				log.Printf("⚠️ flush AudioStreamEnd to Gemini: %v", err)
			} else {
				flushedEnd = true
			}
		}
	}
}

func (m *SessionManager) Detach(sess realtimeSender) {
	m.mu.Lock()
	if m.currentSess == sess {
		m.currentSess = nil
		m.flushing = false
	}
	m.mu.Unlock()
}

func (m *SessionManager) SendAudio(data []byte) {
	if m == nil || len(data) == 0 {
		return
	}

	m.mu.Lock()
	if !m.active {
		m.mu.Unlock()
		return
	}
	if m.currentSess == nil || m.flushing {
		chunk := make([]byte, len(data))
		copy(chunk, data)
		m.pendingAudio = append(m.pendingAudio, chunk)
		m.pendingBytes += len(chunk)
		for m.pendingBytes > m.maxBufBytes && len(m.pendingAudio) > 1 {
			dropped := m.pendingAudio[0]
			m.pendingAudio[0] = nil
			m.pendingAudio = m.pendingAudio[1:]
			m.pendingBytes -= len(dropped)
			m.droppedBuf++
		}
		m.mu.Unlock()
		return
	}
	sess := m.currentSess
	m.mu.Unlock()

	m.sendMu.Lock()
	err := sess.SendRealtimeInput(genai.LiveRealtimeInput{
		Audio: &genai.Blob{
			Data:     data,
			MIMEType: "audio/pcm;rate=16000",
		},
	})
	m.sendMu.Unlock()

	if err != nil {
		m.SendErrCount.Add(1)
		log.Printf("❌ send audio to Gemini: %v", err)
		return
	}
	m.SentChunks.Add(1)
}

func (m *SessionManager) SendStreamEnd() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if !m.active {
		m.mu.Unlock()
		return
	}
	if m.currentSess == nil || m.flushing {
		m.pendingEnd = true
		m.mu.Unlock()
		return
	}
	sess := m.currentSess
	m.mu.Unlock()

	m.sendMu.Lock()
	err := sess.SendRealtimeInput(genai.LiveRealtimeInput{
		AudioStreamEnd: true,
	})
	m.sendMu.Unlock()
	if err != nil {
		log.Printf("⚠️ send AudioStreamEnd to Gemini: %v", err)
	}
}
