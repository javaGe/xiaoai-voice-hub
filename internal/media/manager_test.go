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
	"sync/atomic"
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

type delayedFakeProvider struct {
	*fakeProvider
	delay time.Duration
}

func (p *delayedFakeProvider) Resolve(ctx context.Context, query string) (*Track, error) {
	if p.delay > 0 {
		select {
		case <-time.After(p.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return p.fakeProvider.Resolve(ctx, query)
}

func TestManagerNoDoubleAdvanceOnSimultaneousWatchdogAndIdle(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir
	cfg.AutoRadio = false

	bridge := &fakeSpeakerBridge{statusOut: `{"info":"{\"status\":0}"}`}
	cache := NewRollingCache(dir, 64, true)
	prov := &delayedFakeProvider{
		fakeProvider: &fakeProvider{cache: cache},
		delay:        60 * time.Millisecond,
	}
	mgr := NewManager(cfg, bridge, prov)
	mgr.idleGracePeriod = 0
	mgr.cache = cache
	defer mgr.Close()

	if _, err := mgr.Play(context.Background(), PlayRequest{
		Query:      "红豆",
		SeedTracks: []string{"温柔", "盛夏的果实"},
	}); err != nil {
		t.Fatalf("Play failed: %v", err)
	}
	// Wait briefly for prefetch of "温柔" to start/complete, then fire BOTH watchdog and idle event concurrently.
	time.Sleep(80 * time.Millisecond)

	mgr.mu.Lock()
	gen := mgr.playGen
	mgr.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		mgr.handleWatchdogTick(gen, 0, 0)
	}()
	go func() {
		defer wg.Done()
		mgr.OnSpeakerPlayingEvent([]byte(`"idle"`))
	}()
	wg.Wait()

	// Wait long enough for any stale second advanceNext download to complete.
	time.Sleep(250 * time.Millisecond)

	st := mgr.Status()
	if st.Current == nil || st.Current.Title != "温柔" {
		t.Fatalf("expected current track to remain 温柔 without being overwritten by 盛夏的果实, got %+v", st.Current)
	}
	if got := bridge.countMatching("player_play_url"); got != 2 {
		t.Fatalf("expected exactly 2 PlayURL calls (红豆 + 温柔), got %d", got)
	}
}

func TestManagerWatchdogNeverForceSkipsWhilePlayingOrDucked(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir
	cfg.AutoRadio = false

	bridge := &fakeSpeakerBridge{statusOut: `{"info":"{\"status\":1,\"volume\":42}"}`}
	cache := NewRollingCache(dir, 64, true)
	prov := &fakeProvider{cache: cache}
	mgr := NewManager(cfg, bridge, prov)
	mgr.cache = cache
	mgr.watchdogRetryDelay = 15 * time.Millisecond
	defer mgr.Close()

	if _, err := mgr.Play(context.Background(), PlayRequest{
		Query:      "七里香",
		SeedTracks: []string{"稻香"},
	}); err != nil {
		t.Fatalf("Play failed: %v", err)
	}

	mgr.mu.Lock()
	gen := mgr.playGen
	mgr.mu.Unlock()

	// Trigger watchdog even at high retry counts: while speaker reports playing, must NOT skip.
	mgr.handleWatchdogTick(gen, 5, 0)
	time.Sleep(60 * time.Millisecond)
	if st := mgr.Status(); st.Current == nil || st.Current.Title != "七里香" {
		t.Fatalf("expected 七里香 to keep playing when speaker reports status=1, got %+v", st.Current)
	}

	// When ducked, watchdog must not advance even if speaker status flips to idle.
	mgr.OnVoiceWakeUp()
	bridge.mu.Lock()
	bridge.statusOut = `{"info":"{\"status\":0}"}`
	bridge.mu.Unlock()
	mgr.handleWatchdogTick(gen, 0, 0)
	time.Sleep(40 * time.Millisecond)
	if st := mgr.Status(); st.State != StateDucked || st.Current == nil || st.Current.Title != "七里香" {
		t.Fatalf("expected track to remain ducked without advancing, got state=%s current=%+v", st.State, st.Current)
	}
}

func TestManagerPlayNowClearsStaleAutoQueueAndEnqueueIdleNoDup(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir
	cfg.AutoRadio = false

	bridge := &fakeSpeakerBridge{}
	cache := NewRollingCache(dir, 64, true)
	prov := &fakeProvider{cache: cache}
	mgr := NewManager(cfg, bridge, prov)
	mgr.cache = cache
	mgr.idleGracePeriod = 0
	defer mgr.Close()

	// Enqueue when idle should play immediately without leaving a duplicate in userQueue.
	st, err := mgr.Play(context.Background(), PlayRequest{
		Query:      "十年",
		Mode:       "enqueue",
		SeedTracks: []string{"旧推荐A", "旧推荐B"},
	})
	if err != nil {
		t.Fatalf("Play enqueue idle: %v", err)
	}
	if st.UserQueueCount != 0 {
		t.Fatalf("expected UserQueueCount=0 when enqueueing while idle, got %d", st.UserQueueCount)
	}
	if st.AutoQueueCount != 2 {
		t.Fatalf("expected 2 seeds in autoQueue, got %d", st.AutoQueueCount)
	}

	// New play_now must discard stale autoQueue seeds and replace them with the new session's seeds.
	st2, err := mgr.Play(context.Background(), PlayRequest{
		Query:      "好久不见",
		Mode:       "play_now",
		SeedTracks: []string{"富士山下"},
	})
	if err != nil {
		t.Fatalf("Play play_now: %v", err)
	}
	if st2.AutoQueueCount != 1 || len(st2.Upcoming) != 1 || !strings.Contains(st2.Upcoming[0], "富士山下") {
		t.Fatalf("expected old autoQueue cleared and replaced with 富士山下, got upcoming=%v", st2.Upcoming)
	}
}

func TestManagerAdjustVolumeSyncsRealSpeakerVolume(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir

	bridge := &fakeSpeakerBridge{statusOut: `{"info":"{\"status\":1,\"volume\":35}"}`}
	mgr := NewManager(cfg, bridge, &fakeProvider{cache: NewRollingCache(dir, 64, true)})
	defer mgr.Close()

	st, err := mgr.AdjustVolume(context.Background(), 10)
	if err != nil {
		t.Fatalf("AdjustVolume: %v", err)
	}
	if st.Volume != 45 {
		t.Fatalf("expected synced volume 35+10=45, got %d", st.Volume)
	}
}

func TestManagerVoiceControlExtendedCommands(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir

	bridge := &fakeSpeakerBridge{statusOut: `{"info":"{\"status\":1,\"volume\":40}"}`}
	cache := NewRollingCache(dir, 64, true)
	prov := &fakeProvider{cache: cache}
	mgr := NewManager(cfg, bridge, prov)
	mgr.cache = cache
	defer mgr.Close()

	// Bare "停止" should NOT intercept when idle
	if _, _, handled := mgr.HandleVoiceControl(context.Background(), "停止。"); handled {
		t.Fatalf("expected bare 停止 not to intercept when idle")
	}

	if _, err := mgr.Play(context.Background(), PlayRequest{
		Query:      "夜曲",
		SeedTracks: []string{"晴天"},
	}); err != nil {
		t.Fatalf("Play: %v", err)
	}

	// "现在放的什么歌" should return current song locally with 0 tokens
	reply, shouldSleep, handled := mgr.HandleVoiceControl(context.Background(), "现在放的什么歌？")
	if !handled || !shouldSleep || !strings.Contains(reply, "夜曲") {
		t.Fatalf("expected now-playing reply with 夜曲, got handled=%v sleep=%v reply=%q", handled, shouldSleep, reply)
	}

	// Chinese non-multiple-of-10 volume parsing
	reply, _, handled = mgr.HandleVoiceControl(context.Background(), "把音量调到三十五")
	if !handled || !strings.Contains(reply, "35") || mgr.Status().Volume != 35 {
		t.Fatalf("expected volume 35, got handled=%v reply=%q vol=%d", handled, reply, mgr.Status().Volume)
	}

	// Natural "声音大点" syncs from speaker (40) + 10 = 50
	reply, _, handled = mgr.HandleVoiceControl(context.Background(), "声音大点")
	if !handled || !strings.Contains(reply, "50") || mgr.Status().Volume != 50 {
		t.Fatalf("expected volume 50 after sync, got handled=%v reply=%q vol=%d", handled, reply, mgr.Status().Volume)
	}

	// Manual Next should skip even when in repeat_one mode
	_, _ = mgr.SetPlayMode(ModeRepeatOne)
	if _, err := mgr.Next(context.Background()); err != nil {
		t.Fatalf("manual Next in repeat_one: %v", err)
	}
	if cur := mgr.Status().Current; cur == nil || cur.Title != "晴天" {
		t.Fatalf("expected manual Next in repeat_one to advance to 晴天, got %+v", cur)
	}

	// Bare "停止。" MUST intercept when media is active
	reply, shouldSleep, handled = mgr.HandleVoiceControl(context.Background(), "停止。")
	if !handled || !shouldSleep || mgr.Status().State != StateIdle {
		t.Fatalf("expected bare 停止 to stop active playback, got handled=%v sleep=%v state=%s reply=%q", handled, shouldSleep, mgr.Status().State, reply)
	}
}

func TestRollingCacheCleanupOnStartup(t *testing.T) {
	dir := t.TempDir()
	tmpFile := filepath.Join(dir, ".tmp-abc-123.webm")
	oldMP3 := filepath.Join(dir, "stale.mp3")
	if err := os.WriteFile(tmpFile, []byte("part"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldMP3, []byte("mp3"), 0o644); err != nil {
		t.Fatal(err)
	}

	// deleteAfterPlay=false removes only .tmp-*
	cKeep := NewRollingCache(dir, 64, false)
	cKeep.CleanupOnStartup()
	if _, err := os.Stat(tmpFile); !os.IsNotExist(err) {
		t.Fatalf("expected orphaned temp file to be removed")
	}
	if _, err := os.Stat(oldMP3); err != nil {
		t.Fatalf("expected cached mp3 to remain when deleteAfterPlay=false")
	}

	// deleteAfterPlay=true removes stale mp3 as well
	cClean := NewRollingCache(dir, 64, true)
	cClean.CleanupOnStartup()
	if _, err := os.Stat(oldMP3); !os.IsNotExist(err) {
		t.Fatalf("expected stale mp3 to be cleaned on startup when deleteAfterPlay=true")
	}
}

func makeSyntheticCBR128MP3(numFrames int) []byte {
	// ID3v2.3 header (10 bytes + 22 bytes padding = 32 bytes)
	id3 := make([]byte, 32)
	copy(id3[:3], "ID3")
	id3[3] = 3
	id3[9] = 22

	// MPEG-1 Layer III, 128 kbps (idx=9), 44100 Hz (idx=0), padding=0 -> frameLen = 144000*128/44100 = 417 bytes
	const frameLen = 417
	buf := make([]byte, 0, len(id3)+numFrames*frameLen)
	buf = append(buf, id3...)
	frame := make([]byte, frameLen)
	frame[0] = 0xFF
	frame[1] = 0xFB
	frame[2] = 0x90
	frame[3] = 0x00
	for i := 0; i < numFrames; i++ {
		frame[4] = byte(i & 0xFF)
		buf = append(buf, frame...)
	}
	return buf
}

func TestMP3SeekFrameAlignedAndSignedStartStream(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir
	cfg.StreamSecret = "seek-secret"

	mgr := NewManager(cfg, &fakeSpeakerBridge{})
	defer mgr.Close()

	mp3Bytes := makeSyntheticCBR128MP3(400) // ~10.4s worth of frames, ~166KB
	mp3Path := filepath.Join(dir, "sample.mp3")
	if err := os.WriteFile(mp3Path, mp3Bytes, 0o644); err != nil {
		t.Fatal(err)
	}

	file, err := os.Open(mp3Path)
	if err != nil {
		t.Fatal(err)
	}
	offset := findMP3SeekOffset(file, int64(len(mp3Bytes)), 100, 50)
	file.Close()
	if offset <= 32 || offset >= int64(len(mp3Bytes)) {
		t.Fatalf("expected midpoint frame-aligned offset, got %d (total=%d)", offset, len(mp3Bytes))
	}
	if mp3Bytes[offset] != 0xFF || mp3Bytes[offset+1] != 0xFB {
		t.Fatalf("expected offset %d to land on MPEG sync header, got %x %x", offset, mp3Bytes[offset], mp3Bytes[offset+1])
	}

	tr := &Track{
		ID:          "track_seek_1",
		Title:       "测试续播",
		LocalPath:   mp3Path,
		DurationSec: 100,
	}
	signedURL, err := mgr.StreamURLForTrackAt(tr, 50)
	if err != nil {
		t.Fatalf("StreamURLForTrackAt: %v", err)
	}
	if !strings.Contains(signedURL, "start=50") {
		t.Fatalf("expected start=50 in signed url, got %s", signedURL)
	}

	ts := httptest.NewServer(mgr.StreamHandler())
	defer ts.Close()

	reqPath := strings.TrimPrefix(signedURL, cfg.PublicBaseURL)
	resp, err := http.Get(ts.URL + reqPath)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for signed start stream, got %d", resp.StatusCode)
	}
	if int64(len(body)) != int64(len(mp3Bytes))-offset {
		t.Fatalf("expected sliced body len %d, got %d", int64(len(mp3Bytes))-offset, len(body))
	}
	if body[0] != 0xFF || body[1] != 0xFB {
		t.Fatalf("expected sliced stream to start on MP3 frame sync")
	}

	// Tampering with start= must fail HMAC verification with 403
	tampered := strings.Replace(reqPath, "start=50", "start=10", 1)
	badResp, err := http.Get(ts.URL + tampered)
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for tampered start offset, got %d", badResp.StatusCode)
	}
}

func TestManagerDialogSleepRestoresIdleStreamFromElapsedOffset(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir
	cfg.DuckOnWake = true

	// Simulate OH2P mediaplayer dropping to status=0 (idle) after wake-up
	bridge := &fakeSpeakerBridge{statusOut: `{"info":"{\"status\":0,\"volume\":30}"}`}
	cache := NewRollingCache(dir, 64, true)
	prov := &fakeProvider{cache: cache}
	mgr := NewManager(cfg, bridge, prov)
	mgr.cache = cache
	mgr.restoreCheckDelay = 10 * time.Millisecond

	fakeNow := time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC)
	var timeMu sync.Mutex
	mgr.nowFunc = func() time.Time {
		timeMu.Lock()
		defer timeMu.Unlock()
		return fakeNow
	}
	advanceClock := func(d time.Duration) {
		timeMu.Lock()
		fakeNow = fakeNow.Add(d)
		timeMu.Unlock()
	}
	defer mgr.Close()

	if _, err := mgr.Play(context.Background(), PlayRequest{Query: "好久不见"}); err != nil {
		t.Fatalf("Play: %v", err)
	}

	// 100s into the 180s song, user wakes up speaker and adjusts volume
	advanceClock(100 * time.Second)
	mgr.OnVoiceWakeUp()
	advanceClock(5 * time.Second)
	if _, _, handled := mgr.HandleVoiceControl(context.Background(), "把音量调到30%"); !handled {
		t.Fatalf("expected volume command handled")
	}
	advanceClock(5 * time.Second)
	mgr.OnDialogSleep()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if bridge.countMatching("start=100") > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := bridge.countMatching("start=100"); got != 1 {
		t.Fatalf("expected automatic PlayURL replay from start=100 when OH2P reports idle after duck, got %d (commands=%v)", got, bridge.commands)
	}
}

func TestManagerDialogSleepFallbackToMPHelperPlayWhenPaused(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir
	cfg.DuckOnWake = true

	// Simulate OH2P remaining paused (status=2) after player_wakeup stop
	bridge := &fakeSpeakerBridge{statusOut: `{"info":"{\"status\":2}"}`}
	cache := NewRollingCache(dir, 64, true)
	prov := &fakeProvider{cache: cache}
	mgr := NewManager(cfg, bridge, prov)
	mgr.cache = cache
	mgr.restoreCheckDelay = 10 * time.Millisecond
	defer mgr.Close()

	if _, err := mgr.Play(context.Background(), PlayRequest{Query: "稻香"}); err != nil {
		t.Fatalf("Play: %v", err)
	}
	mgr.OnVoiceWakeUp()
	mgr.OnDialogSleep()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if bridge.countMatching("mphelper play") > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := bridge.countMatching("mphelper play"); got == 0 {
		t.Fatalf("expected mphelper play fallback when speaker stays paused after duck stop")
	}
}

func TestManagerStatusQueueHistoryElapsedAndChangeHook(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default().Media
	cfg.Enabled = true
	cfg.PublicBaseURL = "https://voice.example.com"
	cfg.CacheDir = dir
	cfg.AutoRadio = false

	bridge := &fakeSpeakerBridge{}
	cache := NewRollingCache(dir, 64, false)
	prov := &fakeProvider{cache: cache}
	mgr := NewManager(cfg, bridge, prov)
	mgr.cache = cache
	defer mgr.Close()

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	mgr.nowFunc = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var changes atomic.Int32
	mgr.SetOnStatusChange(func(_ StatusSnapshot) {
		changes.Add(1)
	})

	if _, err := mgr.Play(context.Background(), PlayRequest{
		Query:      "晴天",
		SeedTracks: []string{"七里香", "稻香"},
	}); err != nil {
		t.Fatalf("Play: %v", err)
	}
	if _, err := mgr.Play(context.Background(), PlayRequest{
		Query: "夜曲",
		Mode:  "enqueue",
	}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	advance(42 * time.Second)
	st := mgr.Status()
	if st.ElapsedSec != 42 {
		t.Fatalf("expected elapsed_sec=42, got %d", st.ElapsedSec)
	}
	if len(st.Queue) != 3 {
		t.Fatalf("expected 3 structured queue items, got %d (%+v)", len(st.Queue), st.Queue)
	}
	if st.Queue[0].Kind != "user" || st.Queue[0].Query != "夜曲" {
		t.Fatalf("expected user queue item first, got %+v", st.Queue[0])
	}
	if st.Queue[1].Kind != "auto" || st.Queue[1].Query != "七里香" {
		t.Fatalf("expected auto queue item second, got %+v", st.Queue[1])
	}
	if len(st.History) != 1 || st.History[0].Query != "晴天" {
		t.Fatalf("expected history with current track, got %+v", st.History)
	}

	if _, err := mgr.Pause(context.Background()); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	advance(30 * time.Second)
	if pausedSt := mgr.Status(); pausedSt.ElapsedSec != 42 {
		t.Fatalf("expected paused elapsed_sec frozen at 42, got %d", pausedSt.ElapsedSec)
	}
	if changes.Load() == 0 {
		t.Fatalf("expected status change callback to fire")
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		cur := mgr.Status()
		if len(cur.Queue) >= 2 && cur.Queue[0].Prefetched && !cur.Queue[0].Prefetching && !cur.Queue[1].Prefetching {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if finalSt := mgr.Status(); len(finalSt.Queue) == 0 || !finalSt.Queue[0].Prefetched {
		t.Fatalf("expected first queue item prefetched, got %+v", finalSt.Queue)
	}
}
