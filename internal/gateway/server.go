package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
)

const (
	defaultRPCTimeout = 10 * time.Second
	maxPlayChunkLimit = 8192
)

var ErrNoSpeakerConnected = errors.New("no speaker connected")

type Callbacks struct {
	OnConnect      func(remoteAddr string)
	OnDisconnect   func(remoteAddr string)
	OnEvent        func(event Event)
	OnRecordStream func(pcm16k []byte)
}

type connSession struct {
	conn       *websocket.Conn
	remoteAddr string
	writeMu    sync.Mutex
	pendingMu  sync.Mutex
	pending    map[string]chan Response
	closed     chan struct{}
	closeOnce  sync.Once
}

func newConnSession(conn *websocket.Conn, remoteAddr string) *connSession {
	return &connSession{
		conn:       conn,
		remoteAddr: remoteAddr,
		pending:    make(map[string]chan Response),
		closed:     make(chan struct{}),
	}
}

func (s *connSession) closeAllPending() {
	s.closeOnce.Do(func() {
		close(s.closed)
		s.pendingMu.Lock()
		for id, ch := range s.pending {
			close(ch)
			delete(s.pending, id)
		}
		s.pendingMu.Unlock()
	})
}

func (s *connSession) writeText(ctx context.Context, payload []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(ctx, websocket.MessageText, payload)
}

func (s *connSession) writeBinary(ctx context.Context, payload []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(ctx, websocket.MessageBinary, payload)
}

// Server hosts the open-xiaoai compatible WebSocket gateway for a single speaker.
type Server struct {
	cfg           *config.Config
	callbacks     Callbacks
	initDelay     time.Duration
	rpcTimeout    time.Duration
	hasGreeted    atomic.Bool
	playRestartMu sync.RWMutex

	connMu  sync.RWMutex
	current *connSession

	routesMu    sync.RWMutex
	extraRoutes map[string]http.Handler
}

func NewServer(cfg *config.Config, cb Callbacks) *Server {
	return &Server{
		cfg:        cfg,
		callbacks:  cb,
		initDelay:  1 * time.Second,
		rpcTimeout: defaultRPCTimeout,
	}
}

func (s *Server) RecordAudioConfig() AudioConfig {
	rec := s.cfg.Speaker.Record
	return AudioConfig{
		Backend:       s.cfg.Speaker.CaptureBackend,
		PCM:           "noop",
		Channels:      rec.Channels,
		BitsPerSample: rec.BitsPerSample,
		SampleRate:    rec.SampleRate,
		PeriodSize:    rec.PeriodSize,
		BufferSize:    rec.BufferSize,
	}
}

func (s *Server) PlayAudioConfig() AudioConfig {
	play := s.cfg.Speaker.Play
	return AudioConfig{
		PCM:           "noop",
		Channels:      play.Channels,
		BitsPerSample: play.BitsPerSample,
		SampleRate:    play.SampleRate,
		PeriodSize:    play.PeriodSize,
		BufferSize:    play.BufferSize,
	}
}

func (s *Server) RegisterRoute(pattern string, handler http.Handler) {
	if strings.TrimSpace(pattern) == "" || handler == nil {
		return
	}
	s.routesMu.Lock()
	defer s.routesMu.Unlock()
	if s.extraRoutes == nil {
		s.extraRoutes = make(map[string]http.Handler)
	}
	s.extraRoutes[pattern] = handler
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.routesMu.RLock()
	for pattern, handler := range s.extraRoutes {
		mux.Handle(pattern, handler)
	}
	s.routesMu.RUnlock()
	mux.HandleFunc("/", s.handleWS)
	return mux
}

func (s *Server) ListenAndServe(ctx context.Context) error {
	addr := fmt.Sprintf("%s:%d", s.cfg.Server.Host, s.cfg.Server.Port)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("bind %s: %w", addr, err)
	}
	log.Printf("✅ Gateway 已监听: %s", addr)

	httpServer := &http.Server{Handler: s.Handler()}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	err = httpServer.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Auth.RequiresAuth() {
		user, pass, ok := parseBasicAuth(r)
		if !ok || !s.cfg.Auth.Validate(user, pass) {
			w.Header().Set("WWW-Authenticate", `Basic realm="xiaoai-voice-hub"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		log.Printf("❌ WebSocket accept: %v", err)
		return
	}

	s.handleConnection(conn, r.RemoteAddr)
}

func (s *Server) handleConnection(conn *websocket.Conn, remoteAddr string) {
	sess := newConnSession(conn, remoteAddr)
	replaced := s.attachSession(sess)
	if replaced {
		log.Printf("🔁 新连接 %s 顶替了已有音箱连接（旧连接已关闭）", remoteAddr)
	} else {
		log.Printf("✅ 音箱已连接: %s", remoteAddr)
	}

	if s.callbacks.OnConnect != nil {
		s.callbacks.OnConnect(remoteAddr)
	}

	connCtx, cancelConn := context.WithCancel(context.Background())
	defer cancelConn()

	go s.runKeepalive(connCtx, sess)
	go s.bootstrapSpeaker(connCtx, sess)

	err := s.readLoop(connCtx, sess)
	cancelConn()
	sess.closeAllPending()

	if s.detachSession(sess) {
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("❌ 音箱连接异常退出 (%s): %v", remoteAddr, err)
		}
		if s.callbacks.OnDisconnect != nil {
			s.callbacks.OnDisconnect(remoteAddr)
		}
		log.Printf("❌ 音箱已断开: %s", remoteAddr)
	} else {
		log.Printf("ℹ️ 旧音箱连接已释放: %s（不影响当前活跃连接）", remoteAddr)
	}
}

func (s *Server) attachSession(next *connSession) (replaced bool) {
	s.connMu.Lock()
	prev := s.current
	s.current = next
	s.connMu.Unlock()

	if prev != nil {
		prev.closeAllPending()
		_ = prev.conn.Close(websocket.StatusNormalClosure, "replaced by new speaker connection")
		return true
	}
	return false
}

func (s *Server) detachSession(target *connSession) bool {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.current != target {
		return false
	}
	s.current = nil
	return true
}

func (s *Server) currentSession() *connSession {
	s.connMu.RLock()
	defer s.connMu.RUnlock()
	return s.current
}

func (s *Server) IsConnected() bool {
	return s.currentSession() != nil
}

func (s *Server) runKeepalive(ctx context.Context, sess *connSession) {
	interval := time.Duration(s.cfg.Server.WSKeepaliveIntervalSec) * time.Second
	timeout := time.Duration(s.cfg.Server.WSKeepaliveTimeoutSec) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	consecutiveMisses := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, timeout)
			err := sess.conn.Ping(pingCtx)
			cancel()
			if err == nil {
				consecutiveMisses = 0
				continue
			}
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, context.DeadlineExceeded) {
				consecutiveMisses++
				if consecutiveMisses < 2 {
					log.Printf("⚠️ WebSocket 心跳第 %d 次超时 (%s): %v，暂不强制断开，等待下一轮检测", consecutiveMisses, sess.remoteAddr, err)
					continue
				}
			}
			log.Printf("⚠️ WebSocket 心跳失败 (%s): %v，关闭连接等待重连", sess.remoteAddr, err)
			sess.conn.CloseNow()
			return
		}
	}
}

func (s *Server) bootstrapSpeaker(ctx context.Context, sess *connSession) {
	if s.initDelay > 0 {
		timer := time.NewTimer(s.initDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	if s.currentSession() != sess {
		return
	}

	if greeting := strings.TrimSpace(s.cfg.Speaker.Greeting); greeting != "" && s.hasGreeted.CompareAndSwap(false, true) {
		safeGreeting := strings.ReplaceAll(greeting, "'", "")
		if _, err := s.callSession(ctx, sess, "run_shell", "/usr/sbin/tts_play.sh '"+safeGreeting+"'"); err != nil {
			log.Printf("⚠️ greeting tts_play failed: %v", err)
		}
	}

	if _, err := s.callSession(ctx, sess, "start_recording", s.RecordAudioConfig()); err != nil {
		log.Printf("❌ start_recording failed: %v", err)
	} else {
		log.Printf("🎙️ start_recording OK (%dHz mono, backend=%s)", s.cfg.Speaker.Record.SampleRate, s.cfg.Speaker.CaptureBackend)
	}

	if _, err := s.callSession(ctx, sess, "start_play", s.PlayAudioConfig()); err != nil {
		log.Printf("❌ start_play failed: %v", err)
	} else {
		log.Printf("🔈 start_play OK (%dHz mono)", s.cfg.Speaker.Play.SampleRate)
	}
}

func (s *Server) readLoop(ctx context.Context, sess *connSession) error {
	for {
		msgType, data, err := sess.conn.Read(ctx)
		if err != nil {
			return err
		}
		switch msgType {
		case websocket.MessageText:
			appMsg, err := ParseTextMessage(data)
			if err != nil {
				log.Printf("⚠️ 忽略非法文本消息: %v", err)
				continue
			}
			switch {
			case appMsg.Response != nil:
				s.handleResponse(sess, *appMsg.Response)
			case appMsg.Event != nil:
				if s.callbacks.OnEvent != nil {
					s.callbacks.OnEvent(*appMsg.Event)
				}
			case appMsg.Request != nil:
				s.handleIncomingRequest(ctx, sess, *appMsg.Request)
			}
		case websocket.MessageBinary:
			stream, err := ParseStreamMessage(data)
			if err != nil {
				log.Printf("⚠️ 忽略非法二进制流消息: %v", err)
				continue
			}
			if stream.Tag == "record" && s.callbacks.OnRecordStream != nil {
				s.callbacks.OnRecordStream(stream.Bytes)
			}
		}
	}
}

func (s *Server) handleResponse(sess *connSession, resp Response) {
	sess.pendingMu.Lock()
	ch, ok := sess.pending[resp.ID]
	if ok {
		delete(sess.pending, resp.ID)
	}
	sess.pendingMu.Unlock()
	if ok {
		select {
		case ch <- resp:
		default:
		}
	}
}

func (s *Server) handleIncomingRequest(ctx context.Context, sess *connSession, req Request) {
	var resp Response
	switch req.Command {
	case "get_version":
		encoded, _ := json.Marshal(ProtocolVersion)
		raw := json.RawMessage(encoded)
		code := 0
		msg := "success"
		resp = Response{ID: req.ID, Code: &code, Msg: &msg, Data: &raw}
	default:
		code := -1
		msg := "unsupported command: " + req.Command
		resp = Response{ID: req.ID, Code: &code, Msg: &msg}
	}
	payload, err := MarshalResponse(resp)
	if err != nil {
		return
	}
	_ = sess.writeText(ctx, payload)
}

func (s *Server) CallRemote(ctx context.Context, command string, payload any) (Response, error) {
	sess := s.currentSession()
	if sess == nil {
		return Response{}, ErrNoSpeakerConnected
	}
	return s.callSession(ctx, sess, command, payload)
}

func (s *Server) callSession(ctx context.Context, sess *connSession, command string, payload any) (Response, error) {
	req, err := NewRequest(command, payload)
	if err != nil {
		return Response{}, err
	}
	wire, err := MarshalRequest(req)
	if err != nil {
		return Response{}, err
	}

	respCh := make(chan Response, 1)
	sess.pendingMu.Lock()
	select {
	case <-sess.closed:
		sess.pendingMu.Unlock()
		return Response{}, ErrNoSpeakerConnected
	default:
		sess.pending[req.ID] = respCh
	}
	sess.pendingMu.Unlock()

	cleanup := func() {
		sess.pendingMu.Lock()
		delete(sess.pending, req.ID)
		sess.pendingMu.Unlock()
	}

	callCtx, cancel := context.WithTimeout(ctx, s.rpcTimeout)
	defer cancel()

	if err := sess.writeText(callCtx, wire); err != nil {
		cleanup()
		return Response{}, fmt.Errorf("send rpc %q: %w", command, err)
	}

	select {
	case resp, ok := <-respCh:
		if !ok {
			return Response{}, ErrNoSpeakerConnected
		}
		if resp.Code != nil && *resp.Code != 0 {
			msg := "rpc error"
			if resp.Msg != nil {
				msg = *resp.Msg
			}
			return resp, fmt.Errorf("rpc %q failed (code=%d): %s", command, *resp.Code, msg)
		}
		return resp, nil
	case <-callCtx.Done():
		cleanup()
		return Response{}, fmt.Errorf("rpc %q timeout: %w", command, callCtx.Err())
	case <-sess.closed:
		cleanup()
		return Response{}, ErrNoSpeakerConnected
	}
}

// SendPlayStream writes 24kHz PCM chunks capped at <= 8192 bytes, guarded by playRestartMu.RLock.
func (s *Server) SendPlayStream(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	s.playRestartMu.RLock()
	defer s.playRestartMu.RUnlock()

	sess := s.currentSession()
	if sess == nil {
		return ErrNoSpeakerConnected
	}

	maxChunk := s.cfg.Server.PlayChunkMaxBytes
	if maxChunk <= 0 || maxChunk > maxPlayChunkLimit {
		maxChunk = maxPlayChunkLimit
	}

	writeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for offset := 0; offset < len(data); offset += maxChunk {
		end := offset + maxChunk
		if end > len(data) {
			end = len(data)
		}
		wire, err := json.Marshal(NewStream("play", data[offset:end]))
		if err != nil {
			return err
		}
		if err := sess.writeBinary(writeCtx, wire); err != nil {
			return err
		}
	}
	return nil
}

// RestartPlaybackForBargeIn stops and restarts aplay under playRestartMu.Lock to eliminate race with SendPlayStream.
func (s *Server) RestartPlaybackForBargeIn() error {
	s.playRestartMu.Lock()
	defer s.playRestartMu.Unlock()

	ctx := context.Background()
	if _, err := s.CallRemote(ctx, "stop_play", nil); err != nil {
		log.Printf("⚠️ 打断停止播放 (stop_play) 失败: %v", err)
	}
	if _, err := s.CallRemote(ctx, "start_play", s.PlayAudioConfig()); err != nil {
		return fmt.Errorf("restart playback start_play: %w", err)
	}
	return nil
}

func (s *Server) ContinueDialog() error {
	_, err := s.CallRemote(context.Background(), "continue_dialog", nil)
	return err
}

func (s *Server) ReArmRecordingForSleep() error {
	ctx := context.Background()
	if _, err := s.CallRemote(ctx, "stop_recording", nil); err != nil {
		log.Printf("⚠️ stop_recording (sleep) 失败: %v", err)
	}
	_, err := s.CallRemote(ctx, "start_recording", s.RecordAudioConfig())
	return err
}

func (s *Server) RunShell(ctx context.Context, shellCmd string) (Response, error) {
	return s.CallRemote(ctx, "run_shell", shellCmd)
}

func parseBasicAuth(r *http.Request) (username, password string, ok bool) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Basic ") {
		return "", "", false
	}
	payload, err := base64.StdEncoding.DecodeString(auth[6:])
	if err != nil {
		return "", "", false
	}
	pair := strings.SplitN(string(payload), ":", 2)
	if len(pair) != 2 {
		return "", "", false
	}
	return pair[0], pair[1], true
}
