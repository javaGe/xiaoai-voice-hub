package media

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const StreamPathPrefix = "/media/stream/"

// StreamHandler serves HMAC-signed cached/local MP3 files with full HTTP Range support
// so the speaker can fetch audio over the existing WSS tunnel without Basic Auth.
func (m *Manager) StreamHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, StreamPathPrefix)
		if name == "" || strings.Contains(name, "/") || strings.Contains(name, "..") {
			http.NotFound(w, r)
			return
		}
		trackID := strings.TrimSuffix(name, filepath.Ext(name))
		expStr := r.URL.Query().Get("exp")
		sig := r.URL.Query().Get("sig")
			startStr := strings.TrimSpace(r.URL.Query().Get("start"))
			startSec := 0
			signKey := trackID
			if startStr != "" {
				parsedStart, err := strconv.Atoi(startStr)
				if err != nil || parsedStart < 0 {
					http.Error(w, "invalid start offset", http.StatusBadRequest)
					return
				}
				startSec = parsedStart
				if startSec > 0 {
					signKey = streamSignKey(trackID, startSec)
				}
			}
		expUnix, err := strconv.ParseInt(expStr, 10, 64)
			if err != nil || !m.signer.Verify(signKey, sig, expUnix, m.nowFunc()) {
			http.Error(w, "invalid or expired media signature", http.StatusForbidden)
			return
		}

			meta, ok := m.lookupTrackMeta(trackID)
			if !ok || meta.Path == "" {
			http.NotFound(w, r)
			return
		}
			file, err := os.Open(meta.Path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer file.Close()

		info, err := file.Stat()
		if err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}

			var content io.ReadSeeker = file
			if startSec > 0 && strings.EqualFold(filepath.Ext(meta.Path), ".mp3") {
				if offset := findMP3SeekOffset(file, info.Size(), meta.DurationSec, startSec); offset > 0 && offset < info.Size() {
					content = io.NewSectionReader(file, offset, info.Size()-offset)
				}
			}

			w.Header().Set("Content-Type", contentTypeForExt(filepath.Ext(meta.Path)))
		w.Header().Set("Cache-Control", "private, max-age=300")
			http.ServeContent(w, r, filepath.Base(meta.Path), info.ModTime(), content)
	})
}

func contentTypeForExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".mp3":
		return "audio/mpeg"
	case ".m4a", ".aac":
		return "audio/mp4"
	case ".ogg":
		return "audio/ogg"
	case ".wav":
		return "audio/wav"
	case ".flac":
		return "audio/flac"
	default:
		return "application/octet-stream"
	}
}

// ControlHandler serves the localhost-only REST API for Hermes Agent and local tooling.
func (m *Manager) ControlHandler(token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/media/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		writeJSONOK(w, m.Status())
	})
	mux.HandleFunc("/api/media/play", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req PlayRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid json: "+err.Error())
			return
		}
		status, err := m.Play(r.Context(), req)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSONOK(w, status)
	})
	mux.HandleFunc("/api/media/play_list", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req PlayListRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid json: "+err.Error())
			return
		}
		status, err := m.PlayList(r.Context(), req)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSONOK(w, status)
	})
	mux.HandleFunc("/api/media/pause", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		status, err := m.Pause(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSONOK(w, status)
	})
	mux.HandleFunc("/api/media/resume", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		status, err := m.Resume(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSONOK(w, status)
	})
	mux.HandleFunc("/api/media/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		status, err := m.Stop(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSONOK(w, status)
	})
	mux.HandleFunc("/api/media/next", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		status, err := m.Next(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSONOK(w, status)
	})
	mux.HandleFunc("/api/media/prev", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		status, err := m.Prev(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSONOK(w, status)
	})
	mux.HandleFunc("/api/media/volume", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Volume *int `json:"volume"`
			Delta  *int `json:"delta"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid json: "+err.Error())
			return
		}
		var (
			status StatusSnapshot
			err    error
		)
		switch {
		case req.Volume != nil:
			status, err = m.SetVolume(r.Context(), *req.Volume)
		case req.Delta != nil:
			status, err = m.AdjustVolume(r.Context(), *req.Delta)
		default:
			writeJSONError(w, http.StatusBadRequest, "volume or delta is required")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSONOK(w, status)
	})
	mux.HandleFunc("/api/media/mode", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			Mode string `json:"mode"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid json: "+err.Error())
			return
		}
		status, err := m.SetPlayMode(PlayMode(strings.TrimSpace(req.Mode)))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSONOK(w, status)
	})

	trimmedToken := strings.TrimSpace(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if trimmedToken != "" {
			auth := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			if auth == "" {
				auth = strings.TrimSpace(r.Header.Get("X-Media-Token"))
			}
			if subtle.ConstantTimeCompare([]byte(auth), []byte(trimmedToken)) != 1 {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

// StartControlServer binds the local media control API strictly on a loopback address.
func StartControlServer(ctx context.Context, addr, token string, mgr *Manager) error {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return err
	}
	if !strings.EqualFold(host, "localhost") {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return errors.New("refusing to bind media control server on non-loopback address: " + addr)
		}
	}

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	log.Printf("🎵 Media 控制接口已监听 (仅本机): http://%s/api/media/", addr)

	srv := &http.Server{
		Handler:           mgr.ControlHandler(token),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	err = srv.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func writeJSONOK(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":   true,
		"data": data,
	})
}

func writeJSONError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":    false,
		"error": msg,
	})
}
