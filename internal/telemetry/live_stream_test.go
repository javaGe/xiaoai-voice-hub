package telemetry

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLiveStreamAuthAndMethodGuards(t *testing.T) {
	hub := NewLiveHub(2)
	store, err := NewStore(Options{Enabled: true, DataDir: t.TempDir(), CaptureBackend: "usock"})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	handler := NewLiveStreamHandler("secret-token-123", hub, store)

	req := httptest.NewRequest(http.MethodGet, "/live/stream", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/live/stream", nil)
	req.Header.Set("X-Monitor-Token", "wrong")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/live/stream", nil)
	req.Header.Set("X-Monitor-Token", "secret-token-123")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST, got %d", rec.Code)
	}
}

func TestLiveStreamEventsRedactionAndMaxClients(t *testing.T) {
	hub := NewLiveHub(1)
	store, err := NewStore(Options{Enabled: true, DataDir: t.TempDir(), CaptureBackend: "usock"})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	store.SetLiveHub(hub)

	srv := httptest.NewServer(NewLiveStreamHandler("tok-xyz", hub, store))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/live/stream", nil)
	req.Header.Set("X-Monitor-Token", "tok-xyz")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("SSE connect failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE response: status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	req2, _ := http.NewRequest(http.MethodGet, srv.URL+"/live/stream", nil)
	req2.Header.Set("X-Monitor-Token", "tok-xyz")
	resp2, err := srv.Client().Do(req2)
	if err != nil {
		t.Fatalf("second client request failed: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when maxClients reached, got %d", resp2.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	readEvent := func() (string, string) {
		var ev, data string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read SSE line: %v", err)
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if ev != "" || data != "" {
					return ev, data
				}
				continue
			}
			if strings.HasPrefix(line, "event: ") {
				ev = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				data = strings.TrimPrefix(line, "data: ")
			}
		}
	}

	ev, data := readEvent()
	if ev != "init" {
		t.Fatalf("expected init event, got %q", ev)
	}
	var initObj map[string]any
	if err := json.Unmarshal([]byte(data), &initObj); err != nil {
		t.Fatalf("invalid init JSON: %v", err)
	}

	dummyKey := "AIza" + "SyDummySecretKey123456789012345"
	hub.UpdateDraft("s-1", "帮 我 查 下", dummyKey)
	ev, data = readEvent()
	if ev != "draft" || strings.Contains(data, "AIzaSyDummy") || !strings.Contains(data, "[REDACTED_KEY]") {
		t.Fatalf("expected redacted draft event, got ev=%q data=%s", ev, data)
	}

	hub.ClearDraft()
	ev, data = readEvent()
	if ev != "draft" || !strings.Contains(data, `"active":false`) {
		t.Fatalf("expected cleared draft event, got ev=%q data=%s", ev, data)
	}

	hub.PublishMedia(json.RawMessage(`{"state":"playing","volume":50,"current":{"title":"晴天"}}`))
	ev, data = readEvent()
	if ev != "media" || !strings.Contains(data, `"title":"晴天"`) {
		t.Fatalf("expected media event, got ev=%q data=%s", ev, data)
	}

	cancel()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if hub.ClientCount() == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected client unsubscribed after cancel, count=%d", hub.ClientCount())
}
