package telemetry

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxLiveClients = 6
	liveClientQueueSize   = 32
	liveKeepaliveInterval = 20 * time.Second
	liveDraftThrottle     = 120 * time.Millisecond
	liveRecentWindowSec   = 15 * 60
	liveMaxRecentRecords  = 80
)

var liveSecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`AIza[0-9A-Za-z_\-]{20,}`),
	regexp.MustCompile(`sk-[A-Za-z0-9]{20,}`),
}

type LiveDraft struct {
	Active    bool   `json:"active"`
	SessionID string `json:"session_id,omitempty"`
	UserText  string `json:"user,omitempty"`
	AIText    string `json:"ai,omitempty"`
	TS        int64  `json:"ts"`
}

type liveMessage struct {
	event string
	data  []byte
}

// LiveHub broadcasts state, turn records, and streaming transcription drafts to SSE monitors
// without ever blocking the audio pipeline.
type LiveHub struct {
	mu          sync.Mutex
	clients     map[chan liveMessage]struct{}
	maxClients  int
	draft       LiveDraft
	lastDraftAt time.Time
	media       json.RawMessage
	mediaGetter func() json.RawMessage
}

func NewLiveHub(maxClients int) *LiveHub {
	if maxClients <= 0 {
		maxClients = defaultMaxLiveClients
	}
	return &LiveHub{
		clients:    make(map[chan liveMessage]struct{}),
		maxClients: maxClients,
	}
}

func SanitizeLiveSecret(input string) string {
	for _, pat := range liveSecretPatterns {
		input = pat.ReplaceAllString(input, "[REDACTED_KEY]")
	}
	return input
}

func (h *LiveHub) Subscribe() (chan liveMessage, bool) {
	if h == nil {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients) >= h.maxClients {
		return nil, false
	}
	ch := make(chan liveMessage, liveClientQueueSize)
	h.clients[ch] = struct{}{}
	return ch, true
}

func (h *LiveHub) Unsubscribe(ch chan liveMessage) {
	if h == nil || ch == nil {
		return
	}
	h.mu.Lock()
	delete(h.clients, ch)
	h.mu.Unlock()
}

func (h *LiveHub) ClientCount() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

func (h *LiveHub) broadcast(event string, payload any) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if len(h.clients) == 0 {
		h.mu.Unlock()
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		h.mu.Unlock()
		return
	}
	msg := liveMessage{event: event, data: data}
	for ch := range h.clients {
		select {
		case ch <- msg:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- msg:
			default:
			}
		}
	}
	h.mu.Unlock()
}

func (h *LiveHub) PublishState(st RuntimeState) {
	h.broadcast("state", st)
}

func (h *LiveHub) PublishMedia(raw json.RawMessage) {
	if h == nil || len(raw) == 0 {
		return
	}
	sanitized := json.RawMessage(SanitizeLiveSecret(string(raw)))
	h.mu.Lock()
	h.media = append(json.RawMessage(nil), sanitized...)
	h.mu.Unlock()
	h.broadcast("media", sanitized)
}

func (h *LiveHub) CurrentMedia() json.RawMessage {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	getter := h.mediaGetter
	cached := append(json.RawMessage(nil), h.media...)
	h.mu.Unlock()
	if getter != nil {
		if fresh := getter(); len(fresh) > 0 {
			return json.RawMessage(SanitizeLiveSecret(string(fresh)))
		}
	}
	if len(cached) == 0 {
		return nil
	}
	return cached
}

func (h *LiveHub) SetMediaProvider(fn func() json.RawMessage) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.mediaGetter = fn
	h.mu.Unlock()
}

func (h *LiveHub) PublishRecord(rec Record) {
	rec.UserText = SanitizeLiveSecret(rec.UserText)
	rec.AIText = SanitizeLiveSecret(rec.AIText)
	rec.Reason = SanitizeLiveSecret(rec.Reason)
	h.broadcast("record", rec)
}

func (h *LiveHub) UpdateDraft(sessionID, userText, aiText string) {
	if h == nil {
		return
	}
	cleanUser := truncateText(SanitizeLiveSecret(CleanTranscriptText(userText)), 1000)
	cleanAI := truncateText(SanitizeLiveSecret(CleanTranscriptText(aiText)), 2000)
	if cleanUser == "" && cleanAI == "" {
		return
	}
	now := time.Now()
	h.mu.Lock()
	changed := h.draft.UserText != cleanUser || h.draft.AIText != cleanAI || !h.draft.Active || h.draft.SessionID != sessionID
	if !changed {
		h.mu.Unlock()
		return
	}
	wasActive := h.draft.Active
	h.draft = LiveDraft{
		Active:    true,
		SessionID: sessionID,
		UserText:  cleanUser,
		AIText:    cleanAI,
		TS:        now.Unix(),
	}
	shouldSend := !wasActive || now.Sub(h.lastDraftAt) >= liveDraftThrottle
	draftCopy := h.draft
	if shouldSend {
		h.lastDraftAt = now
	}
	h.mu.Unlock()

	if shouldSend {
		h.broadcast("draft", draftCopy)
	}
}

func (h *LiveHub) ClearDraft() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if !h.draft.Active {
		h.mu.Unlock()
		return
	}
	h.draft = LiveDraft{Active: false, TS: time.Now().Unix()}
	h.lastDraftAt = time.Time{}
	draftCopy := h.draft
	h.mu.Unlock()

	h.broadcast("draft", draftCopy)
}

func (h *LiveHub) CurrentDraft() LiveDraft {
	if h == nil {
		return LiveDraft{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.draft
}

func (s *Store) SnapshotForLive() (RuntimeState, []Record) {
	if s == nil {
		return RuntimeState{}, nil
	}
	s.mu.Lock()
	if s.micCounterProvider != nil {
		chunks, sent, dropped := s.micCounterProvider()
		s.state.MicChunks = chunks
		s.state.MicSentChunks = sent
		s.state.MicDroppedChunks = dropped
	}
	st := s.state
	st.UpdatedTS = time.Now().Unix()
	dialogsPath := s.dialogsPath
	s.mu.Unlock()

	cutoff := time.Now().Unix() - liveRecentWindowSec
	var recent []Record
	fh, err := os.Open(dialogsPath)
	if err == nil {
		scanner := bufio.NewScanner(fh)
		scanner.Buffer(make([]byte, 0, 16*1024), 128*1024)
		for scanner.Scan() {
			raw := strings.TrimSpace(scanner.Text())
			if raw == "" {
				continue
			}
			var rec Record
			if err := json.Unmarshal([]byte(raw), &rec); err != nil {
				continue
			}
			if rec.TS >= cutoff {
				rec.UserText = SanitizeLiveSecret(rec.UserText)
				rec.AIText = SanitizeLiveSecret(rec.AIText)
				rec.Reason = SanitizeLiveSecret(rec.Reason)
				recent = append(recent, rec)
			}
		}
		_ = fh.Close()
	}
	if len(recent) > liveMaxRecentRecords {
		recent = recent[len(recent)-liveMaxRecentRecords:]
	}
	return st, recent
}

func NewLiveStreamHandler(token string, hub *LiveHub, store *Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/live/stream", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		got := r.Header.Get("X-Monitor-Token")
		if token == "" || len(got) != len(token) || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
			return
		}

		ch, ok := hub.Subscribe()
		if !ok {
			http.Error(w, "Too many live stream clients", http.StatusServiceUnavailable)
			return
		}
		defer hub.Unsubscribe(ch)

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		st, recent := store.SnapshotForLive()
			initMedia := hub.CurrentMedia()
			if len(initMedia) == 0 {
				initMedia = st.Media
			}
		initPayload := struct {
				TS            int64           `json:"ts"`
				State         RuntimeState    `json:"state"`
				Draft         LiveDraft       `json:"draft"`
				Media         json.RawMessage `json:"media,omitempty"`
				RecentRecords []Record        `json:"recent_records"`
		}{
			TS:            time.Now().Unix(),
			State:         st,
			Draft:         hub.CurrentDraft(),
				Media:         initMedia,
			RecentRecords: recent,
		}
		if encoded, err := json.Marshal(initPayload); err == nil {
			_, _ = fmt.Fprintf(w, "event: init\ndata: %s\n\n", encoded)
			flusher.Flush()
		}

		keepalive := time.NewTicker(liveKeepaliveInterval)
		defer keepalive.Stop()

		reqCtx := r.Context()
		for {
			select {
			case <-reqCtx.Done():
				return
			case msg := <-ch:
				if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", msg.event, msg.data); err != nil {
					return
				}
				flusher.Flush()
			case <-keepalive.C:
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	})
	return mux
}

func StartLiveStreamServer(ctx context.Context, addr, token string, hub *LiveHub, store *Store) {
	addr = strings.TrimSpace(addr)
	token = strings.TrimSpace(token)
	if addr == "" {
		return
	}
	if token == "" {
		log.Printf("⚠️ telemetry.live_addr 已配置 (%s) 但未设置令牌，拒绝启动无鉴权 SSE 端点", addr)
		return
	}

	var (
		ln  net.Listener
		err error
	)
	for attempt := 1; attempt <= 15; attempt++ {
		ln, err = net.Listen("tcp", addr)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return
		}
		log.Printf("⏳ 等待内网 SSE 监听地址 %s 就绪 (%d/15): %v", addr, attempt, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
	if err != nil {
		log.Printf("❌ 实时 SSE 监听失败 (%s): %v", addr, err)
		return
	}

	srv := &http.Server{
		Handler:           NewLiveStreamHandler(token, hub, store),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	log.Printf("📡 实时监控 SSE 已启动: http://%s/live/stream (令牌鉴权已启用)", addr)
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		log.Printf("❌ 实时监控 SSE 异常退出: %v", err)
	}
}
