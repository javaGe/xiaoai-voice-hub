package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
	"github.com/javaGe/xiaoai-voice-hub/internal/gateway"
)

type fakeSpeakerBridge struct {
	mu        sync.Mutex
	commands  []string
	statusOut string
}

func (b *fakeSpeakerBridge) IsConnected() bool { return true }

func (b *fakeSpeakerBridge) RunShell(_ context.Context, shellCmd string) (gateway.Response, error) {
	b.mu.Lock()
	b.commands = append(b.commands, shellCmd)
	out := b.statusOut
	b.mu.Unlock()

	if out == "" {
		out = `{"info":"{\"status\":0}"}`
	}
	payload, _ := json.Marshal(map[string]any{"stdout": out, "stderr": "", "exit_code": 0})
	raw := json.RawMessage(payload)
	code := 0
	return gateway.Response{Code: &code, Data: &raw}, nil
}

func (b *fakeSpeakerBridge) countMatching(substr string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, cmd := range b.commands {
		if strings.Contains(cmd, substr) {
			n++
		}
	}
	return n
}

type fakeProvider struct {
	mu       sync.Mutex
	cache    *RollingCache
	related  map[string][]string
	resolved []string
}

func (p *fakeProvider) Name() string { return "fake" }

func (p *fakeProvider) Resolve(_ context.Context, query string) (*Track, error) {
	if err := p.cache.EnsureDir(); err != nil {
		return nil, err
	}
	path := p.cache.PathForKey("fake:" + query)
	content := []byte("ID3-MOCK-MP3-DATA-FOR-" + query)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.resolved = append(p.resolved, query)
	p.mu.Unlock()
	return &Track{
		ID:          trackIDFromKey("fake:" + query),
		Title:       query,
		Artist:      "TestArtist",
		Query:       query,
		Source:      "youtube",
		SourceID:    "vid_" + trackIDFromKey(query)[:8],
		LocalPath:   path,
		DurationSec: 180,
		FileSize:    int64(len(content)),
		TempFile:    true,
	}, nil
}

func (p *fakeProvider) Related(_ context.Context, track *Track, limit int) ([]string, error) {
	if p.related == nil || track == nil {
		return nil, nil
	}
	list := p.related[track.Query]
	if len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

func TestValidateSafeMediaURLRejectsInjection(t *testing.T) {
	valid := []string{
		"https://voice.example.com/media/stream/abc123.mp3?exp=1700000000&sig=deadbeef",
		"http://192.168.1.10:4399/media/stream/track.mp3",
	}
	for _, raw := range valid {
		if err := ValidateSafeMediaURL(raw); err != nil {
			t.Fatalf("expected valid url %q, got err: %v", raw, err)
		}
	}

	invalid := []string{
		"",
		"file:///etc/passwd",
		"https://voice.example.com/a.mp3';reboot;'",
		"https://voice.example.com/a.mp3\" && id",
		"https://voice.example.com/a.mp3$(whoami)",
		"https://voice.example.com/a.mp3`id`",
		"https://voice.example.com/a b.mp3",
	}
	for _, raw := range invalid {
		if err := ValidateSafeMediaURL(raw); err == nil {
			t.Fatalf("expected injection/invalid url %q to be rejected", raw)
		}
	}
}

func TestStreamSignerAndRangeServing(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir
	cfg.StreamSecret = "unit-test-secret"

	bridge := &fakeSpeakerBridge{}
	cache := NewRollingCache(dir, 16, true)
	prov := &fakeProvider{cache: cache}
	mgr := NewManager(cfg, bridge, prov)
	defer mgr.Close()

	tr, err := prov.Resolve(context.Background(), "晴天")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	signedURL, err := mgr.StreamURLForTrack(tr)
	if err != nil {
		t.Fatalf("StreamURLForTrack: %v", err)
	}

	ts := httptest.NewServer(mgr.StreamHandler())
	defer ts.Close()

	reqPath := strings.TrimPrefix(signedURL, cfg.PublicBaseURL)
	req, _ := http.NewRequest(http.MethodGet, ts.URL+reqPath, nil)
	req.Header.Set("Range", "bytes=0-9")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("range request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", resp.StatusCode)
	}
	if len(body) != 10 {
		t.Fatalf("expected 10 bytes, got %d", len(body))
	}

	// Tampered signature must be rejected with 403
	badResp, err := http.Get(ts.URL + reqPath + "0")
	if err != nil {
		t.Fatalf("bad sig request: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for tampered signature, got %d", badResp.StatusCode)
	}
}

func TestRollingCacheDeleteAfterPlayAndLRULimit(t *testing.T) {
	dir := t.TempDir()
	cache := NewRollingCache(dir, 1, true) // 1 MB limit, delete after play

	fileA := filepath.Join(dir, "a.mp3")
	fileB := filepath.Join(dir, "b.mp3")
	fileC := filepath.Join(dir, "c.mp3")
	chunk := bytes.Repeat([]byte("A"), 600*1024)

	if err := os.WriteFile(fileA, chunk, 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(fileB, chunk, 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(fileC, chunk, 0o644); err != nil {
		t.Fatal(err)
	}

	// Protect oldest fileA -> LRU must evict fileB instead of protected fileA
	cache.Protect(fileA)
	cache.EnforceLimit()
	if _, err := os.Stat(fileA); err != nil {
		t.Fatalf("expected protected fileA to survive eviction: %v", err)
	}
	if _, err := os.Stat(fileB); !os.IsNotExist(err) {
		t.Fatalf("expected unprotected older fileB to be evicted")
	}

	// Unprotect and finish temp track -> deleted immediately
	cache.Unprotect(fileA)
	cache.OnTrackFinished(&Track{LocalPath: fileA, TempFile: true})
	if _, err := os.Stat(fileA); !os.IsNotExist(err) {
		t.Fatalf("expected temp fileA to be deleted after playback")
	}
}

func TestManagerPlayAutoAdvanceRadioAndCleanup(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir
	cfg.DeleteAfterPlay = true
	cfg.AutoRadio = true

	bridge := &fakeSpeakerBridge{}
	cache := NewRollingCache(dir, 64, true)
	prov := &fakeProvider{
		cache: cache,
		related: map[string][]string{
			"稻香": {"夜曲", "七里香"},
		},
	}
	mgr := NewManager(cfg, bridge, prov)
	mgr.idleGracePeriod = 0
	mgr.cache = cache
	defer mgr.Close()

	status, err := mgr.Play(context.Background(), PlayRequest{
		Query:      "晴天",
		SeedTracks: []string{"稻香"},
	})
	if err != nil {
		t.Fatalf("Play failed: %v", err)
	}
	if status.Current == nil || status.Current.Title != "晴天" {
		t.Fatalf("expected current track 晴天, got %+v", status.Current)
	}
	firstFile := mgr.current.LocalPath

	// Simulate track 1 finishing -> auto-advance to seed track "稻香"
	mgr.OnSpeakerPlayingEvent([]byte(`"Idle"`))

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := mgr.Status()
		if st.Current != nil && st.Current.Title == "稻香" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st := mgr.Status(); st.Current == nil || st.Current.Title != "稻香" {
		t.Fatalf("expected auto-advance to 稻香, got %+v", st.Current)
	}

	// Track 1 temp file should be cleaned up automatically
	if _, err := os.Stat(firstFile); !os.IsNotExist(err) {
		t.Fatalf("expected first track temp file %s to be deleted after advancing", firstFile)
	}

	// Simulate track 2 finishing -> should continue into auto-radio replenished track "夜曲"
	time.Sleep(40 * time.Millisecond)
	mgr.OnSpeakerPlayingEvent([]byte(`{"state":"stopped"}`))

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := mgr.Status()
		if st.Current != nil && st.Current.Title == "夜曲" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st := mgr.Status(); st.Current == nil || st.Current.Title != "夜曲" {
		t.Fatalf("expected auto-radio continuation to 夜曲, got %+v", st.Current)
	}
}

func TestManagerDeferredPlaybackAndWakeDucking(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir
	cfg.DuckOnWake = true

	bridge := &fakeSpeakerBridge{}
	cache := NewRollingCache(dir, 64, true)
	prov := &fakeProvider{cache: cache}
	mgr := NewManager(cfg, bridge, prov)
	mgr.cache = cache
	defer mgr.Close()

	// Defer play while TTS speaks confirmation
	st, err := mgr.Play(context.Background(), PlayRequest{
		Query: "富士山下",
		Defer: true,
	})
	if err != nil {
		t.Fatalf("deferred Play: %v", err)
	}
	if !st.DeferredStart {
		t.Fatalf("expected DeferredStart=true")
	}
	if bridge.countMatching("player_play_url") != 0 {
		t.Fatalf("expected no speaker play before TTS completes")
	}

	if !mgr.ConsumeDeferredPlayback() {
		t.Fatalf("expected ConsumeDeferredPlayback to return true")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Status().State == StatePlaying {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if mgr.Status().State != StatePlaying {
		t.Fatalf("expected StatePlaying after deferred start, got %s", mgr.Status().State)
	}

	// Paired wake-up events should duck ONLY ONCE
	mgr.OnVoiceWakeUp()
	mgr.OnVoiceWakeUp()
	time.Sleep(40 * time.Millisecond)
	if got := bridge.countMatching(`"action":"start"`); got != 1 {
		t.Fatalf("expected exactly 1 duck start for paired wakes, got %d", got)
	}

	// Dialog sleep restores music when user didn't pause/stop
	mgr.OnDialogSleep()
	time.Sleep(40 * time.Millisecond)
	if got := bridge.countMatching(`"action":"stop"`); got != 1 {
		t.Fatalf("expected 1 duck stop on dialog sleep, got %d", got)
	}
	if mgr.Status().State != StatePlaying {
		t.Fatalf("expected StatePlaying restored after sleep, got %s", mgr.Status().State)
	}
}

func TestManagerVoiceControlAndControlAPI(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir

	bridge := &fakeSpeakerBridge{}
	cache := NewRollingCache(dir, 64, true)
	prov := &fakeProvider{cache: cache}
	mgr := NewManager(cfg, bridge, prov)
	mgr.cache = cache
	defer mgr.Close()

	// Ambiguous short "暂停" should NOT intercept when idle
	if _, _, handled := mgr.HandleVoiceControl(context.Background(), "暂停"); handled {
		t.Fatalf("expected short pause not to intercept when idle")
	}

	// Volume command works anytime
	reply, _, handled := mgr.HandleVoiceControl(context.Background(), "音量调到60")
	if !handled || !strings.Contains(reply, "60") {
		t.Fatalf("expected volume command handled, got handled=%v reply=%q", handled, reply)
	}
	if mgr.Status().Volume != 60 {
		t.Fatalf("expected volume 60, got %d", mgr.Status().Volume)
	}

	// Control API token enforcement
	ts := httptest.NewServer(mgr.ControlHandler("local-secret"))
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/media/status")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/media/play", strings.NewReader(`{"query":"后来","seed_tracks":["勇气"]}`))
	req.Header.Set("Authorization", "Bearer local-secret")
	req.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on authorized play, got %d", resp2.StatusCode)
	}
	if mgr.Status().Current == nil || mgr.Status().Current.Title != "后来" {
		t.Fatalf("expected current track 后来, got %+v", mgr.Status().Current)
	}
}

func TestExternalHTTPProviderLxGoCompatible(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/music/search", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("keyword") != "稻香" {
			http.Error(w, "bad keyword", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"list": []map[string]any{
					{"id": "186016", "name": "稻香", "singer": "周杰伦", "interval": 223},
				},
			},
		})
	})
	mux.HandleFunc("/api/music/url", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("songId") != "186016" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"url": fmt.Sprintf("https://cdn.example.com/audio/%s.mp3", r.URL.Query().Get("songId")),
		})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	prov := NewExternalHTTPProvider(config.MediaExternalHTTPConfig{
		Enabled:    true,
		BaseURL:    ts.URL,
		Sources:    "wy",
		Quality:    "128k",
		TimeoutSec: 5,
	})
	tr, err := prov.Resolve(context.Background(), "稻香")
	if err != nil {
		t.Fatalf("Resolve external_http: %v", err)
	}
	if tr.Title != "稻香" || tr.Artist != "周杰伦" || tr.DirectURL != "https://cdn.example.com/audio/186016.mp3" {
		t.Fatalf("unexpected external track: %+v", tr)
	}
}
