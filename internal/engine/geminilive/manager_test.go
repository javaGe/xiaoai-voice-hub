package geminilive

import (
	"bytes"
	"sync"
	"testing"

	"google.golang.org/genai"
)

type fakeSender struct {
	mu     sync.Mutex
	chunks [][]byte
	ends   int
}

func (f *fakeSender) SendRealtimeInput(input genai.LiveRealtimeInput) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if input.Audio != nil {
		copied := make([]byte, len(input.Audio.Data))
		copy(copied, input.Audio.Data)
		f.chunks = append(f.chunks, copied)
	}
	if input.AudioStreamEnd {
		f.ends++
	}
	return nil
}

func TestSessionManagerBuffersDuringConnectAndFlushesInOrder(t *testing.T) {
	mgr := NewSessionManager(1024)

	// Inactive: audio should be ignored
	mgr.SendAudio([]byte("ignored"))
	mgr.SendStreamEnd()

	mgr.Activate("kws")
	mgr.SendAudio([]byte("part1"))
	mgr.SendAudio([]byte("part2"))
	mgr.SendStreamEnd()

	sender := &fakeSender{}
	flushedChunks, flushedEnd, attached := mgr.AttachAndFlush(sender)
	if !attached || flushedChunks != 2 || !flushedEnd {
		t.Fatalf("unexpected flush result: chunks=%d end=%v attached=%v", flushedChunks, flushedEnd, attached)
	}
	if len(sender.chunks) != 2 || !bytes.Equal(sender.chunks[0], []byte("part1")) || !bytes.Equal(sender.chunks[1], []byte("part2")) {
		t.Fatalf("unexpected flushed chunks: %q", sender.chunks)
	}
	if sender.ends != 1 {
		t.Fatalf("expected 1 AudioStreamEnd, got %d", sender.ends)
	}

	// Live send after attach
	mgr.SendAudio([]byte("live"))
	if len(sender.chunks) != 3 || !bytes.Equal(sender.chunks[2], []byte("live")) {
		t.Fatalf("expected live chunk after attach")
	}

	mgr.Deactivate("sleep")
	if mgr.IsActive() {
		t.Fatalf("expected inactive after Deactivate")
	}
}

func TestSessionManagerDropsOldestWhenBufferFull(t *testing.T) {
	mgr := NewSessionManager(10)
	mgr.Activate("kws")
	mgr.SendAudio([]byte("12345"))
	mgr.SendAudio([]byte("67890"))
	mgr.SendAudio([]byte("abcde"))

	sender := &fakeSender{}
	chunks, _, attached := mgr.AttachAndFlush(sender)
	if !attached || chunks != 2 {
		t.Fatalf("expected 2 newest chunks after eviction, got chunks=%d attached=%v", chunks, attached)
	}
	if !bytes.Equal(sender.chunks[0], []byte("67890")) || !bytes.Equal(sender.chunks[1], []byte("abcde")) {
		t.Fatalf("unexpected retained chunks: %q", sender.chunks)
	}
}
