package audio

import (
	"log"
	"sync"
	"time"
)

const (
	DefaultBytesPerSec = 48000                  // 24kHz * 2 bytes * 1ch
	DefaultFrameBytes  = 4800                   // 100ms per frame
	DefaultPreRoll     = 600 * time.Millisecond // ~6 frames cushion on speaker
)

type PacerStats struct {
	EnqueuedBytes     uint64
	SentBytes         uint64
	PeakBufferedBytes int
}

// Pacer paces outgoing 24kHz S16LE PCM audio at strict 1.0x real-time rate so
// upstream bursts (1.36x Gemini Live or 5x-10x TTS) never overflow the speaker's
// 100-frame non-blocking playback queue.
type Pacer struct {
	bytesPerSec int
	frameBytes  int
	preRoll     time.Duration
	sendFn      func([]byte) error

	mu                sync.Mutex
	notifyCh          chan struct{}
	resetCh           chan struct{}
	stopCh            chan struct{}
	stopOnce          sync.Once
	activeGen         uint64
	buf               []byte
	readOff           int
	turnComplete      bool
	onDrained         func(PacerStats)
	clockStarted      bool
	clockStart        time.Time
	bytesSent         uint64
	enqueuedBytes     uint64
	peakBufferedBytes int
}

func NewPacer(bytesPerSec, frameBytes int, preRoll time.Duration, sendFn func([]byte) error) *Pacer {
	if bytesPerSec <= 0 {
		bytesPerSec = DefaultBytesPerSec
	}
	if frameBytes <= 0 {
		frameBytes = DefaultFrameBytes
	}
	if preRoll < 0 {
		preRoll = 0
	}
	if sendFn == nil {
		sendFn = func([]byte) error { return nil }
	}
	pacer := &Pacer{
		bytesPerSec: bytesPerSec,
		frameBytes:  frameBytes,
		preRoll:     preRoll,
		sendFn:      sendFn,
		notifyCh:    make(chan struct{}, 1),
		resetCh:     make(chan struct{}),
		stopCh:      make(chan struct{}),
	}
	go pacer.run()
	return pacer
}

func (p *Pacer) signalLocked() {
	select {
	case p.notifyCh <- struct{}{}:
	default:
	}
}

func (p *Pacer) replaceResetChLocked() {
	close(p.resetCh)
	p.resetCh = make(chan struct{})
}

func (p *Pacer) clearBufferLocked() {
	if cap(p.buf) > 4*1024*1024 {
		p.buf = nil
	} else {
		p.buf = p.buf[:0]
	}
	p.readOff = 0
}

func (p *Pacer) BeginTurn(gen uint64) {
	p.mu.Lock()
	p.clearBufferLocked()
	p.activeGen = gen
	p.turnComplete = false
	p.onDrained = nil
	p.clockStarted = false
	p.bytesSent = 0
	p.enqueuedBytes = 0
	p.peakBufferedBytes = 0
	p.replaceResetChLocked()
	p.signalLocked()
	p.mu.Unlock()
}

func (p *Pacer) Enqueue(gen uint64, data []byte) {
	if len(data) == 0 {
		return
	}
	p.mu.Lock()
	if gen == 0 || p.activeGen != gen {
		p.mu.Unlock()
		return
	}
	p.buf = append(p.buf, data...)
	p.enqueuedBytes += uint64(len(data))
	if avail := len(p.buf) - p.readOff; avail > p.peakBufferedBytes {
		p.peakBufferedBytes = avail
	}
	p.signalLocked()
	p.mu.Unlock()
}

func (p *Pacer) FinishTurn(gen uint64, onDrained func(PacerStats)) {
	p.mu.Lock()
	if gen == 0 || p.activeGen != gen {
		p.mu.Unlock()
		return
	}
	p.turnComplete = true
	p.onDrained = onDrained
	p.signalLocked()
	p.mu.Unlock()
}

func (p *Pacer) Reset() {
	p.mu.Lock()
	p.clearBufferLocked()
	p.activeGen = 0
	p.turnComplete = false
	p.onDrained = nil
	p.clockStarted = false
	p.bytesSent = 0
	p.enqueuedBytes = 0
	p.peakBufferedBytes = 0
	p.replaceResetChLocked()
	p.signalLocked()
	p.mu.Unlock()
}

func (p *Pacer) QueuedDuration() time.Duration {
	p.mu.Lock()
	avail := len(p.buf) - p.readOff
	bps := p.bytesPerSec
	p.mu.Unlock()
	if avail <= 0 || bps <= 0 {
		return 0
	}
	return time.Duration(avail) * time.Second / time.Duration(bps)
}

func (p *Pacer) Close() {
	p.stopOnce.Do(func() {
		p.Reset()
		close(p.stopCh)
	})
}

func (p *Pacer) run() {
	for {
		p.mu.Lock()
		gen := p.activeGen
		avail := len(p.buf) - p.readOff
		complete := p.turnComplete

		if gen == 0 {
			p.mu.Unlock()
			select {
			case <-p.notifyCh:
				continue
			case <-p.stopCh:
				return
			}
		}

		ready := avail >= p.frameBytes || (complete && avail > 0)
		if !ready {
			if complete && avail == 0 {
				callback := p.onDrained
				stats := PacerStats{
					EnqueuedBytes:     p.enqueuedBytes,
					SentBytes:         p.bytesSent,
					PeakBufferedBytes: p.peakBufferedBytes,
				}
				p.onDrained = nil
				p.activeGen = 0
				p.turnComplete = false
				p.clearBufferLocked()
				p.mu.Unlock()
				if callback != nil {
					go callback(stats)
				}
				continue
			}
			p.mu.Unlock()
			select {
			case <-p.notifyCh:
				continue
			case <-p.stopCh:
				return
			}
		}

		if !p.clockStarted {
			p.clockStarted = true
			p.clockStart = time.Now()
			p.bytesSent = 0
		}

		audioSentDur := time.Duration(p.bytesSent) * time.Second / time.Duration(p.bytesPerSec)
		now := time.Now()
		if now.After(p.clockStart.Add(audioSentDur)) {
			p.clockStart = now.Add(-audioSentDur)
		}

		nextSendAt := p.clockStart.Add(audioSentDur - p.preRoll)
		waitDur := time.Until(nextSendAt)
		resetCh := p.resetCh
		if waitDur > 0 {
			p.mu.Unlock()
			timer := time.NewTimer(waitDur)
			select {
			case <-timer.C:
			case <-resetCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				continue
			case <-p.stopCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				return
			}

			p.mu.Lock()
			if p.activeGen != gen {
				p.mu.Unlock()
				continue
			}
			avail = len(p.buf) - p.readOff
			if avail <= 0 {
				p.mu.Unlock()
				continue
			}
		}

		frameLen := p.frameBytes
		if avail < frameLen {
			frameLen = avail
		}
		frame := make([]byte, frameLen)
		copy(frame, p.buf[p.readOff:p.readOff+frameLen])
		p.readOff += frameLen
		if p.readOff >= len(p.buf) {
			p.clearBufferLocked()
		} else if p.readOff >= 256*1024 && p.readOff*2 >= len(p.buf) {
			remaining := copy(p.buf, p.buf[p.readOff:])
			p.buf = p.buf[:remaining]
			p.readOff = 0
		}
		p.bytesSent += uint64(frameLen)
		sendFn := p.sendFn
		p.mu.Unlock()

		if err := sendFn(frame); err != nil {
			log.Printf("❌ sendPlayStream (pacer): %v", err)
		}
	}
}
