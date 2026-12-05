package audio

import (
	"bytes"
	"sync"
	"testing"
	"time"
)

func TestPacerBurstThrottlingAndByteIntegrity(t *testing.T) {
	var (
		mu   sync.Mutex
		sent []byte
	)
	// 10000 B/s, 1000 B/frame (100ms), 100ms pre-roll
	pacer := NewPacer(10000, 1000, 100*time.Millisecond, func(chunk []byte) error {
		mu.Lock()
		sent = append(sent, chunk...)
		mu.Unlock()
		return nil
	})
	defer pacer.Close()

	payload := make([]byte, 4500) // 450ms of audio
	for idx := range payload {
		payload[idx] = byte(idx % 251)
	}

	drained := make(chan PacerStats, 1)
	start := time.Now()
	pacer.BeginTurn(1)
	pacer.Enqueue(1, payload)
	pacer.FinishTurn(1, func(stats PacerStats) {
		drained <- stats
	})

	select {
	case stats := <-drained:
		elapsed := time.Since(start)
		// 450ms audio - 100ms pre-roll => at least ~250ms wall clock
		if elapsed < 220*time.Millisecond {
			t.Fatalf("pacer drained too fast: elapsed=%s", elapsed)
		}
		if stats.SentBytes != uint64(len(payload)) || stats.EnqueuedBytes != uint64(len(payload)) {
			t.Fatalf("unexpected stats: %+v", stats)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for pacer drain")
	}

	mu.Lock()
	defer mu.Unlock()
	if !bytes.Equal(sent, payload) {
		t.Fatalf("sent bytes mismatch: got %d bytes, want %d bytes", len(sent), len(payload))
	}
}

func TestPacerResetDropsPendingAndCancelsCallback(t *testing.T) {
	var (
		mu        sync.Mutex
		sentBytes int
	)
	pacer := NewPacer(10000, 1000, 50*time.Millisecond, func(chunk []byte) error {
		mu.Lock()
		sentBytes += len(chunk)
		mu.Unlock()
		return nil
	})
	defer pacer.Close()

	drainedCalled := make(chan struct{}, 1)
	pacer.BeginTurn(7)
	pacer.Enqueue(7, make([]byte, 10000)) // 1.0s audio
	pacer.FinishTurn(7, func(PacerStats) {
		drainedCalled <- struct{}{}
	})

	time.Sleep(120 * time.Millisecond)
	pacer.Reset()

	mu.Lock()
	afterReset := sentBytes
	mu.Unlock()

	time.Sleep(250 * time.Millisecond)
	mu.Lock()
	later := sentBytes
	mu.Unlock()

	if later != afterReset {
		t.Fatalf("pacer kept sending after Reset(): afterReset=%d later=%d", afterReset, later)
	}
	if afterReset >= 10000 {
		t.Fatalf("expected Reset() to cut off remaining buffer, sent=%d", afterReset)
	}
	select {
	case <-drainedCalled:
		t.Fatalf("onDrained should not fire after Reset()")
	default:
	}
}

func TestPacerUpstreamStallReanchorsClock(t *testing.T) {
	var (
		mu         sync.Mutex
		timestamps []time.Time
	)
	// 10000 B/s, 1000 B/frame (100ms), 0 pre-roll for deterministic timing
	pacer := NewPacer(10000, 1000, 0, func(_ []byte) error {
		mu.Lock()
		timestamps = append(timestamps, time.Now())
		mu.Unlock()
		return nil
	})
	defer pacer.Close()

	pacer.BeginTurn(2)
	pacer.Enqueue(2, make([]byte, 1000))
	time.Sleep(250 * time.Millisecond) // simulate upstream pause > frame duration

	burstStart := time.Now()
	drained := make(chan struct{}, 1)
	pacer.Enqueue(2, make([]byte, 3000)) // 3 frames after pause
	pacer.FinishTurn(2, func(PacerStats) {
		drained <- struct{}{}
	})

	select {
	case <-drained:
		if elapsed := time.Since(burstStart); elapsed < 170*time.Millisecond {
			t.Fatalf("expected re-anchored pacing after stall, drained too fast in %s", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for pacer drain after stall")
	}
}
