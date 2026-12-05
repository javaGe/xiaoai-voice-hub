package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/config"
)

func TestServerAuthChunkingRPCAndSingleGreeting(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Users = []config.AuthUser{{Username: "xiaoai", Password: "secret"}}
	cfg.Speaker.Greeting = "已连接"
	cfg.Server.PlayChunkMaxBytes = 8192

	var (
		mu          sync.Mutex
		gotEvents   []string
		gotRecBytes int
	)
	srv := NewServer(cfg, Callbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			gotEvents = append(gotEvents, ev.Event)
			mu.Unlock()
		},
		OnRecordStream: func(pcm []byte) {
			mu.Lock()
			gotRecBytes += len(pcm)
			mu.Unlock()
		},
	})
	srv.initDelay = 20 * time.Millisecond

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Reject missing auth with 401
	resp, err := http.Get(ts.URL)
	if err != nil {
		t.Fatalf("http get: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", resp.StatusCode)
	}

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	authHeader := http.Header{
		"Authorization": []string{"Basic " + base64.StdEncoding.EncodeToString([]byte("xiaoai:secret"))},
	}

	connectSpeaker := func() (*websocket.Conn, chan []byte, chan string) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: authHeader})
		if err != nil {
			t.Fatalf("dial ws: %v", err)
		}
		playFrames := make(chan []byte, 32)
		commands := make(chan string, 16)
		go func() {
			for {
				msgType, data, err := conn.Read(context.Background())
				if err != nil {
					return
				}
				if msgType == websocket.MessageText {
					msg, err := ParseTextMessage(data)
					if err == nil && msg.Request != nil {
						commands <- msg.Request.Command
						code := 0
						okMsg := "success"
						reply, _ := MarshalResponse(Response{ID: msg.Request.ID, Code: &code, Msg: &okMsg})
						_ = conn.Write(context.Background(), websocket.MessageText, reply)
					}
				} else if msgType == websocket.MessageBinary {
					stream, err := ParseStreamMessage(data)
					if err == nil && stream.Tag == "play" {
						playFrames <- stream.Bytes
					}
				}
			}
		}()
		return conn, playFrames, commands
	}

	conn1, playFrames, commands1 := connectSpeaker()
	defer conn1.CloseNow()

	// Collect bootstrap commands (run_shell greeting + start_recording + start_play)
	seenGreeting := 0
	deadline := time.After(2 * time.Second)
	for seenCount := 0; seenCount < 3; {
		select {
		case cmd := <-commands1:
			seenCount++
			if cmd == "run_shell" {
				seenGreeting++
			}
		case <-deadline:
			t.Fatalf("timed out waiting for bootstrap RPC commands")
		}
	}
	if seenGreeting != 1 {
		t.Fatalf("expected 1 greeting on first connect, got %d", seenGreeting)
	}

	// 2. Verify 20000B payload is split into chunks <= 8192B
	if err := srv.SendPlayStream(make([]byte, 20000)); err != nil {
		t.Fatalf("SendPlayStream: %v", err)
	}
	totalReceived := 0
	chunks := 0
	for totalReceived < 20000 {
		select {
		case chunk := <-playFrames:
			if len(chunk) > 8192 {
				t.Fatalf("chunk exceeded 8192B hard limit: %d", len(chunk))
			}
			totalReceived += len(chunk)
			chunks++
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for play chunks, got %d/20000", totalReceived)
		}
	}
	if chunks != 3 {
		t.Fatalf("expected 3 chunks (8192+8192+3616), got %d", chunks)
	}

	// 3. Verify event and record stream callbacks
	evBytes, _ := json.Marshal(AppMessage{Event: &Event{ID: "e1", Event: "kws"}})
	_ = conn1.Write(context.Background(), websocket.MessageText, evBytes)
	recBytes, _ := json.Marshal(NewStream("record", make([]byte, 320)))
	_ = conn1.Write(context.Background(), websocket.MessageBinary, recBytes)

	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	if len(gotEvents) != 1 || gotEvents[0] != "kws" || gotRecBytes != 320 {
		mu.Unlock()
		t.Fatalf("unexpected callbacks: events=%v recBytes=%d", gotEvents, gotRecBytes)
	}
	mu.Unlock()

	// 4. Reconnect replaces old connection and does NOT replay greeting
	conn2, _, commands2 := connectSpeaker()
	defer conn2.CloseNow()

	seenOnReconnect := make([]string, 0, 2)
	reconnectDeadline := time.After(2 * time.Second)
	for len(seenOnReconnect) < 2 {
		select {
		case cmd := <-commands2:
			seenOnReconnect = append(seenOnReconnect, cmd)
		case <-reconnectDeadline:
			t.Fatalf("timed out waiting for reconnect bootstrap RPCs")
		}
	}
	for _, cmd := range seenOnReconnect {
		if cmd == "run_shell" {
			t.Fatalf("greeting must not be replayed on reconnect: %v", seenOnReconnect)
		}
	}
}
