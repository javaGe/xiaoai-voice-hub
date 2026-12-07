package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
)

const (
	defaultVolume             = 50
	maxHistoryEntries         = 50
	maxSnapshotQueueEntries   = 30
	maxSnapshotHistoryEntries = 15
	maxConsecutiveSkips       = 3
	radioReplenishTrigger     = 2
	maxWatchdogPlayingRetries = 60
	maxWatchdogErrRetries     = 3
)

type queueItem struct {
	Query       string
	Track       *Track
	Prefetching bool
}

type deferredJob struct {
	gen  uint64
	done chan struct{}
	tr   *Track
	err  error
}

type trackStreamMeta struct {
	Path        string
	DurationSec int
}

type Manager struct {
	cfg       config.MediaConfig
	cache     *RollingCache
	signer    *StreamSigner
	commander *SpeakerCommander
	providers []Provider

	idleGracePeriod    time.Duration
	watchdogExtra      time.Duration
	watchdogRetryDelay time.Duration
	restoreCheckDelay  time.Duration
	nowFunc            func() time.Time
	dialogActiveFunc   func() bool
	onStatusChange     func(StatusSnapshot)

	mu               sync.Mutex
	runCtx           context.Context
	cancelRun        context.CancelFunc
	state            PlaybackState
	playMode         PlayMode
	volume           int
	current          *Track
	playGen          uint64
	playStartedAt    time.Time
	lastPlayKickAt   time.Time
	pausedAt         time.Time
	pausedAccum      time.Duration
	userQueue        []*queueItem
	autoQueue        []*queueItem
	history          []*Track
	recentQueries    map[string]struct{}
	trackFiles       map[string]trackStreamMeta
	lastErr          string
	updatedAt        time.Time
	actedInVoiceTurn bool
	replenishing     bool
	deferred         *deferredJob
	deferredAction   func(context.Context)
	watchdogTimer    *time.Timer
}

func NewManager(
	cfg config.MediaConfig,
	bridge SpeakerBridge,
	providers ...Provider,
) *Manager {
	cache := NewRollingCache(cfg.CacheDir, cfg.CacheMaxMB, cfg.DeleteAfterPlay)
	cache.CleanupOnStartup()
	signer := NewStreamSigner(cfg.StreamSecret)
	if len(providers) == 0 {
		if len(cfg.LocalDirs) > 0 {
			providers = append(providers, NewLocalProvider(cfg.LocalDirs))
		}
		if cfg.YtDlp.Enabled {
			providers = append(providers, NewYtDlpProvider(cfg, cache))
		}
		if cfg.ExternalHTTP.Enabled {
			providers = append(providers, NewExternalHTTPProvider(cfg.ExternalHTTP))
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		cfg:                cfg,
		cache:              cache,
		signer:             signer,
		commander:          NewSpeakerCommander(bridge),
		providers:          providers,
		idleGracePeriod:    6 * time.Second,
		watchdogExtra:      15 * time.Second,
		watchdogRetryDelay: 10 * time.Second,
		restoreCheckDelay:  250 * time.Millisecond,
		nowFunc:            time.Now,
		runCtx:             ctx,
		cancelRun:          cancel,
		state:              StateIdle,
		playMode:           ModeSequence,
		volume:             defaultVolume,
		recentQueries:      make(map[string]struct{}),
		trackFiles:         make(map[string]trackStreamMeta),
		updatedAt:          time.Now(),
	}
}

func (m *Manager) Close() {
	m.mu.Lock()
	if m.watchdogTimer != nil {
		m.watchdogTimer.Stop()
		m.watchdogTimer = nil
	}
	cancel := m.cancelRun
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *Manager) SetDialogActiveProvider(fn func() bool) {
	m.mu.Lock()
	m.dialogActiveFunc = fn
	m.mu.Unlock()
}

func (m *Manager) SetOnStatusChange(fn func(StatusSnapshot)) {
	m.mu.Lock()
	m.onStatusChange = fn
	m.mu.Unlock()
}

func (m *Manager) notifyStatusChange() {
	m.mu.Lock()
	cb := m.onStatusChange
	if cb == nil {
		m.mu.Unlock()
		return
	}
	snap := m.statusLocked()
	m.mu.Unlock()
	cb(snap)
}

func (m *Manager) Cache() *RollingCache {
	return m.cache
}

func (m *Manager) Signer() *StreamSigner {
	return m.signer
}

func (m *Manager) IsMediaSessionActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state == StatePlaying || m.state == StatePaused || m.state == StateDucked || m.state == StateLoading || m.deferred != nil || m.deferredAction != nil
}

func (m *Manager) Status() StatusSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *Manager) statusLocked() StatusSnapshot {
	now := m.nowFunc()
	var curCopy *Track
	if m.current != nil {
		cp := *m.current
		curCopy = &cp
	}
	elapsedSec := 0
	if curCopy != nil && !m.playStartedAt.IsZero() && m.state != StateIdle && m.state != StateLoading {
		ref := now
		if (m.state == StatePaused || m.state == StateDucked) && !m.pausedAt.IsZero() {
			ref = m.pausedAt
		}
		elapsedSec = m.elapsedPlaySecondsLocked(ref)
		if curCopy.DurationSec > 0 && elapsedSec > curCopy.DurationSec {
			elapsedSec = curCopy.DurationSec
		}
	}

	totalQueue := len(m.userQueue) + len(m.autoQueue)
	queueCap := totalQueue
	if queueCap > maxSnapshotQueueEntries {
		queueCap = maxSnapshotQueueEntries
	}
	queue := make([]QueueEntry, 0, queueCap)
	upcoming := make([]string, 0, 6)
	appendQueue := func(kind string, items []*queueItem) {
		for _, item := range items {
			if len(upcoming) < 6 {
				if item.Track != nil {
					upcoming = append(upcoming, item.Track.DisplayName())
				} else {
					upcoming = append(upcoming, item.Query)
				}
			}
			if len(queue) < maxSnapshotQueueEntries {
				entry := QueueEntry{
					Kind:        kind,
					Query:       item.Query,
					Prefetching: item.Prefetching,
				}
				if item.Track != nil {
					entry.Title = item.Track.Title
					entry.Artist = item.Track.Artist
					entry.Source = item.Track.Source
					entry.DurationSec = item.Track.DurationSec
					entry.Prefetched = true
				}
				queue = append(queue, entry)
			}
		}
	}
	appendQueue("user", m.userQueue)
	appendQueue("auto", m.autoQueue)

	histCount := len(m.history)
	if histCount > maxSnapshotHistoryEntries {
		histCount = maxSnapshotHistoryEntries
	}
	var history []Track
	if histCount > 0 {
		history = make([]Track, 0, histCount)
		for i := len(m.history) - 1; i >= 0 && len(history) < maxSnapshotHistoryEntries; i-- {
			if m.history[i] != nil {
				history = append(history, *m.history[i])
			}
		}
	}

	return StatusSnapshot{
		State:          m.state,
		PlayMode:       m.playMode,
		Current:        curCopy,
		ElapsedSec:     elapsedSec,
		Volume:         m.volume,
		UserQueueCount: len(m.userQueue),
		AutoQueueCount: len(m.autoQueue),
		Upcoming:       upcoming,
		Queue:          queue,
		History:        history,
		DeferredStart:  m.deferred != nil || m.deferredAction != nil,
		LastError:      m.lastErr,
		UpdatedAt:      m.updatedAt,
	}
}

// Play resolves and plays (or enqueues) a song/story query.
// When defer is true or a voice turn is active, download runs in parallel with TTS
// and playback starts cleanly once ConsumeDeferredPlayback() is invoked.
func (m *Manager) Play(ctx context.Context, req PlayRequest) (StatusSnapshot, error) {
	query := strings.TrimSpace(req.Query)
	if query == "" {
		return m.Status(), fmt.Errorf("query is required")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "play_now"
	}

	m.mu.Lock()
	m.actedInVoiceTurn = true
	var staleAuto []*Track
	if mode == "play_now" {
		staleAuto = m.clearAutoQueueLocked()
		if m.state == StateIdle {
			m.recentQueries = make(map[string]struct{})
		}
	}
	if mode != "enqueue" {
		m.appendSeedsLocked(req.SeedTracks)
	}
	dialogActive := m.dialogActiveFunc != nil && m.dialogActiveFunc()
	shouldDefer := req.Defer || (dialogActive && mode == "play_now")
	m.mu.Unlock()

	m.releasePrefetchedTracks(staleAuto)

	switch mode {
	case "enqueue":
		m.mu.Lock()
		isIdle := m.state == StateIdle && m.deferred == nil
		if !isIdle {
			m.appendSeedsLocked(req.SeedTracks)
			m.userQueue = append(m.userQueue, &queueItem{Query: query})
			m.updatedAt = m.nowFunc()
		}
		m.mu.Unlock()
		if isIdle {
			return m.Play(ctx, PlayRequest{Query: query, Mode: "play_now", SeedTracks: req.SeedTracks, Defer: req.Defer})
		}
			m.notifyStatusChange()
		m.schedulePrefetch()
		return m.Status(), nil

	case "play_next":
		m.mu.Lock()
		m.userQueue = append([]*queueItem{{Query: query}}, m.userQueue...)
		m.updatedAt = m.nowFunc()
		m.mu.Unlock()
			m.notifyStatusChange()
		m.schedulePrefetch()
		return m.Status(), nil

	case "play_now":
		if shouldDefer {
			m.startDeferredResolve(query)
			return m.Status(), nil
		}
		m.mu.Lock()
		prevState := m.state
		m.playGen++
		gen := m.playGen
		m.deferred = nil
		m.deferredAction = nil
		m.state = StateLoading
		m.stopWatchdogLocked()
		m.lastPlayKickAt = m.nowFunc()
		m.updatedAt = m.lastPlayKickAt
		m.mu.Unlock()
			m.notifyStatusChange()

		track, err := m.resolveTrack(ctx, query)
		if err != nil {
			m.mu.Lock()
			if m.playGen == gen && m.state == StateLoading {
				if m.current != nil && prevState != StateLoading {
					m.state = prevState
				} else {
					m.state = StateIdle
				}
			}
			m.mu.Unlock()
			m.setLastError(err)
			return m.Status(), err
		}
		if err := m.playResolvedTrackWithGen(ctx, track, gen, false); err != nil {
			m.setLastError(err)
			return m.Status(), err
		}
		return m.Status(), nil

	default:
		return m.Status(), fmt.Errorf("unsupported play mode %q", req.Mode)
	}
}

// PlayList plays the first track and queues the remaining tracks for continuous playback.
func (m *Manager) PlayList(ctx context.Context, req PlayListRequest) (StatusSnapshot, error) {
	cleaned := make([]string, 0, len(req.Tracks))
	for _, raw := range req.Tracks {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	if len(cleaned) == 0 {
		return m.Status(), fmt.Errorf("tracks list is empty")
	}
	return m.Play(ctx, PlayRequest{
		Query:      cleaned[0],
		Mode:       "play_now",
		SeedTracks: cleaned[1:],
		Defer:      req.Defer,
	})
}

func (m *Manager) startDeferredResolve(query string) {
	m.mu.Lock()
	m.playGen++
	gen := m.playGen
	m.stopWatchdogLocked()
	m.state = StateLoading
	m.lastPlayKickAt = m.nowFunc()
	m.lastErr = ""
	m.updatedAt = m.lastPlayKickAt
	job := &deferredJob{
		gen:  gen,
		done: make(chan struct{}),
	}
	m.deferred = job
	m.deferredAction = nil
	parentCtx := m.runCtx
	m.mu.Unlock()
		m.notifyStatusChange()

	go func() {
		defer close(job.done)
		tr, err := m.resolveTrack(parentCtx, query)
		if err == nil && tr != nil && tr.LocalPath != "" {
			m.cache.Protect(tr.LocalPath)
		}
		m.mu.Lock()
		job.tr = tr
		job.err = err
		if err != nil {
			m.lastErr = err.Error()
		}
		m.mu.Unlock()
			m.notifyStatusChange()
		if err != nil {
			log.Printf("⚠️ [Media] 后台准备歌曲失败 (%q): %v", query, err)
		} else {
			log.Printf("🎵 [Media] 已备好待播歌曲: %s (%s)", tr.DisplayName(), tr.Source)
		}
	}()
}

// ConsumeDeferredPlayback starts any deferred track prepared during the voice turn.
// Returns true when media playback is taking over (caller should sleep the mic instead of continuing dialog).
func (m *Manager) ConsumeDeferredPlayback() bool {
	m.mu.Lock()
	job := m.deferred
	m.deferred = nil
	action := m.deferredAction
	m.deferredAction = nil
	parentCtx := m.runCtx
	m.mu.Unlock()

	if action != nil {
		go action(parentCtx)
		return true
	}
	if job == nil {
		return false
	}

	go func() {
		select {
		case <-job.done:
		case <-parentCtx.Done():
			return
		}

		m.mu.Lock()
		stale := m.playGen != job.gen
		tr := job.tr
		err := job.err
		m.mu.Unlock()

		if stale {
			if tr != nil && tr.LocalPath != "" {
				m.cache.Unprotect(tr.LocalPath)
				m.cache.OnTrackFinished(tr)
			}
			return
		}
		if err != nil || tr == nil {
			log.Printf("❌ [Media] 延迟起播失败，尝试切换下一首: %v", err)
			m.advanceNextAsync(job.gen, 0)
			return
		}
		// Release temporary protection from startDeferredResolve after playResolvedTrack takes ownership.
		playErr := m.playResolvedTrackWithGen(parentCtx, tr, job.gen, false)
		if tr.LocalPath != "" {
			m.cache.Unprotect(tr.LocalPath)
		}
		if playErr != nil {
			m.setLastError(playErr)
			log.Printf("❌ [Media] 推送播放失败 (%s): %v", tr.DisplayName(), playErr)
		}
	}()
	return true
}

func (m *Manager) Pause(ctx context.Context) (StatusSnapshot, error) {
	m.mu.Lock()
	m.actedInVoiceTurn = true
	m.deferred = nil
	m.deferredAction = nil
	m.stopWatchdogLocked()
	now := m.nowFunc()
	if m.state == StatePlaying || m.state == StateDucked || m.state == StateLoading {
		if m.pausedAt.IsZero() {
			m.pausedAt = now
		}
		m.state = StatePaused
	}
	m.updatedAt = now
	m.mu.Unlock()
		m.notifyStatusChange()

	if err := m.commander.Pause(ctx); err != nil {
		m.setLastError(err)
		return m.Status(), err
	}
	return m.Status(), nil
}

func (m *Manager) Resume(ctx context.Context) (StatusSnapshot, error) {
	m.mu.Lock()
	m.actedInVoiceTurn = true
	var curCopy *Track
	if m.current != nil {
		cp := *m.current
		curCopy = &cp
	}
	prevState := m.state
	gen := m.playGen
	now := m.nowFunc()
	elapsedSec := 0
	if curCopy != nil && (prevState == StatePaused || prevState == StateDucked) {
		if !m.pausedAt.IsZero() {
			m.pausedAccum += now.Sub(m.pausedAt)
			m.pausedAt = time.Time{}
		}
		elapsedSec = m.elapsedPlaySecondsLocked(now)
		m.state = StatePlaying
		m.lastPlayKickAt = now
		m.armWatchdogRemainingLocked(gen, curCopy.DurationSec)
	}
	m.updatedAt = now
	m.mu.Unlock()
		m.notifyStatusChange()

	if curCopy == nil {
		return m.Status(), fmt.Errorf("no track to resume")
	}
	if err := m.restorePlayback(ctx, gen, curCopy, prevState == StateDucked, elapsedSec); err != nil {
		m.setLastError(err)
		return m.Status(), err
	}
	return m.Status(), nil
}

func (m *Manager) Stop(ctx context.Context) (StatusSnapshot, error) {
	m.mu.Lock()
	m.actedInVoiceTurn = true
	m.playGen++
	m.deferred = nil
	m.deferredAction = nil
	m.stopWatchdogLocked()
	prev := m.current
	m.current = nil
	m.state = StateIdle
	m.pausedAt = time.Time{}
	m.pausedAccum = 0
	staleAuto := m.clearAutoQueueLocked()
	staleUser := m.clearUserQueueLocked()
	m.updatedAt = m.nowFunc()
	m.mu.Unlock()
		m.notifyStatusChange()

	m.releaseTrackFile(prev, true)
	m.releasePrefetchedTracks(staleAuto)
	m.releasePrefetchedTracks(staleUser)
	if err := m.commander.Pause(ctx); err != nil {
		m.setLastError(err)
		return m.Status(), err
	}
	return m.Status(), nil
}

func (m *Manager) Next(ctx context.Context) (StatusSnapshot, error) {
	m.mu.Lock()
	m.actedInVoiceTurn = true
	m.playGen++
	gen := m.playGen
	m.deferred = nil
	m.deferredAction = nil
	m.stopWatchdogLocked()
	m.mu.Unlock()

	if err := m.advanceNext(ctx, gen, 0, true); err != nil {
		m.setLastError(err)
		return m.Status(), err
	}
	return m.Status(), nil
}

func (m *Manager) ReplayCurrent(ctx context.Context) (StatusSnapshot, error) {
	m.mu.Lock()
	m.actedInVoiceTurn = true
	m.deferred = nil
	m.deferredAction = nil
	if m.current == nil {
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("no current track to replay")
	}
	replay := *m.current
	m.playGen++
	gen := m.playGen
	m.state = StateLoading
	m.stopWatchdogLocked()
	m.lastPlayKickAt = m.nowFunc()
	m.mu.Unlock()
		m.notifyStatusChange()

	if err := m.playResolvedTrackWithGen(ctx, &replay, gen, false); err != nil {
		m.setLastError(err)
		return m.Status(), err
	}
	return m.Status(), nil
}

func (m *Manager) Prev(ctx context.Context) (StatusSnapshot, error) {
	m.mu.Lock()
	m.actedInVoiceTurn = true
	m.deferred = nil
	m.deferredAction = nil
	if len(m.history) < 2 {
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("no previous track in history")
	}
	prevTrack := m.history[len(m.history)-2]
	m.history = m.history[:len(m.history)-1]
	m.playGen++
	gen := m.playGen
	m.state = StateLoading
	m.stopWatchdogLocked()
	m.lastPlayKickAt = m.nowFunc()
	m.mu.Unlock()
		m.notifyStatusChange()

	if prevTrack.LocalPath != "" {
		if info, err := os.Stat(prevTrack.LocalPath); err == nil && info.Size() > 0 {
			if err := m.playResolvedTrackWithGen(ctx, prevTrack, gen, false); err != nil {
				return m.Status(), err
			}
			return m.Status(), nil
		}
	}
	resolved, err := m.resolveTrack(ctx, prevTrack.Query)
	if err != nil {
		m.setLastError(err)
		return m.Status(), err
	}
	if err := m.playResolvedTrackWithGen(ctx, resolved, gen, false); err != nil {
		m.setLastError(err)
		return m.Status(), err
	}
	return m.Status(), nil
}

func (m *Manager) SetVolume(ctx context.Context, volume int) (StatusSnapshot, error) {
	if volume < 0 {
		volume = 0
	}
	if volume > 100 {
		volume = 100
	}
	if err := m.commander.SetVolume(ctx, volume); err != nil {
		m.setLastError(err)
		return m.Status(), err
	}
	m.mu.Lock()
	m.volume = volume
	m.updatedAt = m.nowFunc()
	m.mu.Unlock()
		m.notifyStatusChange()
	return m.Status(), nil
}

func (m *Manager) AdjustVolume(ctx context.Context, delta int) (StatusSnapshot, error) {
	syncCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	st, err := m.commander.QuerySpeakerState(syncCtx)
	cancel()

	m.mu.Lock()
	if err == nil && st.HasVolume {
		m.volume = st.Volume
	}
	target := m.volume + delta
	m.mu.Unlock()
	return m.SetVolume(ctx, target)
}

func (m *Manager) SetPlayMode(mode PlayMode) (StatusSnapshot, error) {
	switch mode {
	case ModeSequence, ModeRepeatOne, ModeRepeatAll, ModeShuffle:
	default:
		return m.Status(), fmt.Errorf("unsupported play mode %q", mode)
	}
	m.mu.Lock()
	m.playMode = mode
	m.updatedAt = m.nowFunc()
	m.mu.Unlock()
		m.notifyStatusChange()
	return m.Status(), nil
}

// OnVoiceWakeUp ducks active background music when the user wakes the speaker.
func (m *Manager) OnVoiceWakeUp() {
	if !m.cfg.DuckOnWake {
		return
	}
	m.mu.Lock()
	m.actedInVoiceTurn = false
	shouldDuck := m.state == StatePlaying
	if shouldDuck {
		now := m.nowFunc()
		m.state = StateDucked
		m.pausedAt = now
		m.stopWatchdogLocked()
		m.updatedAt = now
	}
	parentCtx := m.runCtx
	m.mu.Unlock()

	if shouldDuck {
			m.notifyStatusChange()
		go func() {
			ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
			defer cancel()
			if err := m.commander.DuckStart(ctx); err != nil {
				log.Printf("⚠️ [Media] 唤醒压低背景音失败: %v", err)
			}
		}()
	}
}

// OnDialogSleep restores ducked background music when a normal Q&A voice dialog ends.
func (m *Manager) OnDialogSleep() {
	m.mu.Lock()
	shouldRestore := m.state == StateDucked && !m.actedInVoiceTurn && m.deferred == nil && m.deferredAction == nil
	gen := m.playGen
	var curCopy *Track
	elapsedSec := 0
	if shouldRestore {
		now := m.nowFunc()
		if !m.pausedAt.IsZero() {
			m.pausedAccum += now.Sub(m.pausedAt)
			m.pausedAt = time.Time{}
		}
		elapsedSec = m.elapsedPlaySecondsLocked(now)
		m.state = StatePlaying
		m.lastPlayKickAt = now
		m.updatedAt = now
		if m.current != nil {
			cp := *m.current
			curCopy = &cp
			m.armWatchdogRemainingLocked(gen, m.current.DurationSec)
		}
	}
	m.actedInVoiceTurn = false
	parentCtx := m.runCtx
	m.mu.Unlock()

	if shouldRestore && curCopy != nil {
			m.notifyStatusChange()
		go func() {
			if err := m.restorePlayback(parentCtx, gen, curCopy, true, elapsedSec); err != nil {
				log.Printf("⚠️ [Media] 恢复背景音失败: %v", err)
			}
		}()
	}
}

func (m *Manager) elapsedPlaySecondsLocked(now time.Time) int {
	if m.playStartedAt.IsZero() {
		return 0
	}
	elapsed := now.Sub(m.playStartedAt) - m.pausedAccum
	if elapsed < 0 {
		return 0
	}
	return int(elapsed.Seconds())
}

func (m *Manager) isStillPlayingGen(gen uint64, trackID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.playGen == gen && m.state == StatePlaying && m.current != nil && m.current.ID == trackID
}

func (m *Manager) waitRestoreCheckDelay(ctx context.Context) bool {
	m.mu.Lock()
	delay := m.restoreCheckDelay
	m.mu.Unlock()
	if delay <= 0 {
		delay = 250 * time.Millisecond
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *Manager) restorePlayback(ctx context.Context, gen uint64, cur *Track, fromDuck bool, elapsedSec int) error {
	if cur == nil {
		return nil
	}

	var firstErr error
	if fromDuck {
		firstErr = m.duckStopWithRetry(ctx, gen)
	} else {
		resumeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		firstErr = m.commander.Resume(resumeCtx)
		cancel()
	}

	if !m.waitRestoreCheckDelay(ctx) || !m.isStillPlayingGen(gen, cur.ID) {
		return nil
	}

	queryCtx, cancelQ := context.WithTimeout(ctx, 3*time.Second)
	st, qErr := m.commander.QuerySpeakerState(queryCtx)
	cancelQ()
	if qErr == nil && st.Status == "playing" {
		return nil
	}

	if qErr == nil && st.Status == "paused" && fromDuck {
		resumeCtx, cancelR := context.WithTimeout(ctx, 5*time.Second)
		rErr := m.commander.Resume(resumeCtx)
		cancelR()
		if rErr == nil {
			if !m.waitRestoreCheckDelay(ctx) || !m.isStillPlayingGen(gen, cur.ID) {
				return nil
			}
			queryCtx2, cancelQ2 := context.WithTimeout(ctx, 3*time.Second)
			st2, qErr2 := m.commander.QuerySpeakerState(queryCtx2)
			cancelQ2()
			if qErr2 == nil && st2.Status == "playing" {
				log.Printf("▶️ [Media] 已通过 mphelper play 恢复背景音: %s", cur.DisplayName())
				return nil
			}
			st, qErr = st2, qErr2
		}
	}

	if qErr != nil || st.Status != "idle" {
		return firstErr
	}

	if !m.isStillPlayingGen(gen, cur.ID) {
		return nil
	}
	if cur.DurationSec > 0 && elapsedSec >= cur.DurationSec-5 {
		log.Printf("⏭️ [Media] 原曲剩余不足 5 秒，自动切下一首")
		m.advanceNextAsync(gen, 0)
		return nil
	}

	resumeOffset := elapsedSec
	if resumeOffset < 3 {
		resumeOffset = 0
	}
	resumeURL, err := m.StreamURLForTrackAt(cur, resumeOffset)
	if err != nil {
		return err
	}

	m.mu.Lock()
	if m.playGen != gen || m.state != StatePlaying || m.current == nil || m.current.ID != cur.ID {
		m.mu.Unlock()
		return nil
	}
	m.lastPlayKickAt = m.nowFunc()
	m.mu.Unlock()

	playCtx, cancelP := context.WithTimeout(ctx, 8*time.Second)
	err = m.commander.PlayURL(playCtx, resumeURL)
	cancelP()
	if err != nil {
		return err
	}

	m.mu.Lock()
	if m.playGen == gen && m.state == StatePlaying && m.current != nil && m.current.ID == cur.ID {
		now := m.nowFunc()
		m.lastPlayKickAt = now
		m.updatedAt = now
		m.armWatchdogRemainingLocked(gen, cur.DurationSec)
	}
	m.mu.Unlock()
	log.Printf("🔁 [Media] 音箱唤醒中断了原流，已从 %ds 续播: %s", resumeOffset, cur.DisplayName())
	return nil
}

func (m *Manager) duckStopWithRetry(parentCtx context.Context, gen uint64) error {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(600 * time.Millisecond)
			select {
			case <-timer.C:
			case <-parentCtx.Done():
				timer.Stop()
				return parentCtx.Err()
			}
			m.mu.Lock()
			stillPlaying := m.playGen == gen && m.state == StatePlaying
			m.mu.Unlock()
			if !stillPlaying {
				return nil
			}
		}
		ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
		err := m.commander.DuckStop(ctx)
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt == 0 {
			log.Printf("⚠️ [Media] 恢复背景音首次超时/失败，即将重试: %v", err)
		} else {
			log.Printf("⚠️ [Media] 恢复背景音重试仍失败: %v", err)
		}
	}
	return lastErr
}

// OnSpeakerPlayingEvent consumes open-xiaoai "playing" events to detect track completion.
func (m *Manager) OnSpeakerPlayingEvent(rawData []byte) {
	status := parsePlayingEventData(rawData)
	if status != "idle" {
		return
	}

	m.mu.Lock()
	if m.state != StatePlaying || m.current == nil {
		m.mu.Unlock()
		return
	}
	if m.nowFunc().Sub(m.lastPlayKickAt) < m.idleGracePeriod {
		m.mu.Unlock()
		return
	}
	gen := m.playGen
	m.mu.Unlock()

	log.Printf("⏭️ [Media] 检测到曲目播放结束事件，自动切下一首")
	m.advanceNextAsync(gen, 0)
}

func (m *Manager) resolveTrack(ctx context.Context, query string) (*Track, error) {
	if len(m.providers) == 0 {
		return nil, fmt.Errorf("no media providers configured")
	}
	var errs []string
	for _, provider := range m.providers {
		track, err := provider.Resolve(ctx, query)
		if err == nil && track != nil {
			return track, nil
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", provider.Name(), err))
		}
	}
	return nil, fmt.Errorf("resolve %q failed (%s)", query, strings.Join(errs, "; "))
}

func (m *Manager) playResolvedTrack(ctx context.Context, track *Track, bumpGen bool) error {
	return m.playResolvedTrackWithGen(ctx, track, 0, bumpGen)
}

func (m *Manager) playResolvedTrackWithGen(ctx context.Context, track *Track, expectedGen uint64, bumpGen bool) error {
	if track == nil {
		return fmt.Errorf("nil track")
	}
	if !bumpGen && expectedGen > 0 {
		m.mu.Lock()
		stale := m.playGen != expectedGen
		m.mu.Unlock()
		if stale {
			return nil
		}
	}
	mediaURL, err := m.StreamURLForTrack(track)
	if err != nil {
		return err
	}

	if track.LocalPath != "" {
		m.cache.Protect(track.LocalPath)
	}

	if err := m.commander.PlayURL(ctx, mediaURL); err != nil {
		if track.LocalPath != "" {
			m.cache.Unprotect(track.LocalPath)
		}
		return err
	}

	m.mu.Lock()
	if !bumpGen && expectedGen > 0 && m.playGen != expectedGen {
		m.mu.Unlock()
		if track.LocalPath != "" {
			m.cache.Unprotect(track.LocalPath)
		}
		return nil
	}
	if bumpGen {
		m.playGen++
	}
	gen := m.playGen
	prev := m.current
	now := m.nowFunc()
	m.current = track
	m.state = StatePlaying
	m.playStartedAt = now
	m.lastPlayKickAt = now
	m.pausedAt = time.Time{}
	m.pausedAccum = 0
	m.lastErr = ""
	m.updatedAt = now
	m.recordPlayedLocked(track)
	m.armWatchdogLocked(gen, track.DurationSec)
	needReplenish := m.cfg.AutoRadio && (len(m.userQueue)+len(m.autoQueue) <= radioReplenishTrigger)
	m.mu.Unlock()
		m.notifyStatusChange()

	if prev != nil && prev.ID != track.ID {
		m.releaseTrackFile(prev, true)
	} else if prev != nil && prev.LocalPath != "" {
		// Same track replayed (e.g. repeat_one): release old protection ref without deleting file.
		m.cache.Unprotect(prev.LocalPath)
	}

	log.Printf("🎵 [Media] 正在播放: %s (source=%s, duration=%ds)", track.DisplayName(), track.Source, track.DurationSec)
	m.schedulePrefetch()
	if needReplenish {
		m.scheduleRadioReplenish(track)
	}
	return nil
}

func (m *Manager) StreamURLForTrack(track *Track) (string, error) {
	return m.StreamURLForTrackAt(track, 0)
}

func streamSignKey(trackID string, startSec int) string {
	if startSec > 0 {
		return fmt.Sprintf("%s:s=%d", trackID, startSec)
	}
	return trackID
}

func (m *Manager) StreamURLForTrackAt(track *Track, startSec int) (string, error) {
	if track == nil {
		return "", fmt.Errorf("track is nil")
	}
	if track.LocalPath != "" {
		base := strings.TrimRight(strings.TrimSpace(m.cfg.PublicBaseURL), "/")
		if base == "" {
			return "", fmt.Errorf("media.public_base_url is required to stream cached/local audio to speaker")
		}
		m.mu.Lock()
		m.trackFiles[track.ID] = trackStreamMeta{
			Path:        track.LocalPath,
			DurationSec: track.DurationSec,
		}
		m.mu.Unlock()

		ttl := time.Duration(m.cfg.URLTTLSec) * time.Second
		if ttl <= 0 {
			ttl = 2 * time.Hour
		}
		exp := m.nowFunc().Add(ttl).Unix()
		if startSec < 0 {
			startSec = 0
		}
		signKey := streamSignKey(track.ID, startSec)
		sig := m.signer.Sign(signKey, exp)
		if startSec > 0 {
			return fmt.Sprintf("%s/media/stream/%s.mp3?exp=%d&start=%d&sig=%s", base, track.ID, exp, startSec, sig), nil
		}
		return fmt.Sprintf("%s/media/stream/%s.mp3?exp=%d&sig=%s", base, track.ID, exp, sig), nil
	}
	if track.DirectURL != "" {
		if err := ValidateSafeMediaURL(track.DirectURL); err != nil {
			return "", err
		}
		return track.DirectURL, nil
	}
	return "", fmt.Errorf("track %q has neither local path nor direct url", track.DisplayName())
}

func (m *Manager) LookupTrackFile(trackID string) (string, bool) {
	meta, ok := m.lookupTrackMeta(trackID)
	return meta.Path, ok
}

func (m *Manager) lookupTrackMeta(trackID string) (trackStreamMeta, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	meta, ok := m.trackFiles[trackID]
	return meta, ok
}

func (m *Manager) advanceNextAsync(expectedGen uint64, skips int) {
	go func() {
		m.mu.Lock()
		parentCtx := m.runCtx
		m.mu.Unlock()
		if err := m.advanceNext(parentCtx, expectedGen, skips, false); err != nil {
			log.Printf("ℹ️ [Media] 自动切歌结束: %v", err)
		}
	}()
}

func (m *Manager) advanceNext(ctx context.Context, expectedGen uint64, skips int, manualSkip bool) error {
	if skips >= maxConsecutiveSkips {
		return fmt.Errorf("reached max consecutive skip limit (%d)", maxConsecutiveSkips)
	}

	m.mu.Lock()
	if m.playGen != expectedGen {
		m.mu.Unlock()
		return nil
	}
	if !manualSkip && m.playMode == ModeRepeatOne && m.current != nil {
		replay := *m.current
		m.playGen++
		nextGen := m.playGen
		m.state = StateLoading
		m.stopWatchdogLocked()
		m.lastPlayKickAt = m.nowFunc()
		m.updatedAt = m.lastPlayKickAt
		m.mu.Unlock()
			m.notifyStatusChange()
		return m.playResolvedTrackWithGen(ctx, &replay, nextGen, false)
	}

	item := m.popNextItemLocked()
	if item == nil {
		// Try synchronous replenish once if auto_radio is enabled and we have a current seed track.
		if m.cfg.AutoRadio && m.current != nil {
			seed := *m.current
			m.playGen++
			nextGen := m.playGen
			m.state = StateLoading
			m.stopWatchdogLocked()
			m.lastPlayKickAt = m.nowFunc()
			m.updatedAt = m.lastPlayKickAt
			m.mu.Unlock()
				m.notifyStatusChange()

			if added := m.replenishRadioSync(ctx, &seed); added > 0 {
				return m.advanceNext(ctx, nextGen, skips, manualSkip)
			}
			m.mu.Lock()
			if m.playGen == nextGen {
				prev := m.current
				m.current = nil
				m.state = StateIdle
				m.stopWatchdogLocked()
				m.updatedAt = m.nowFunc()
				m.mu.Unlock()
					m.notifyStatusChange()
				m.releaseTrackFile(prev, true)
			} else {
				m.mu.Unlock()
			}
			return errors.New("playlist finished")
		}

		prev := m.current
		m.current = nil
		m.state = StateIdle
		m.stopWatchdogLocked()
		m.updatedAt = m.nowFunc()
		m.mu.Unlock()
			m.notifyStatusChange()
		m.releaseTrackFile(prev, true)
		return errors.New("playlist finished")
	}
	m.playGen++
	nextGen := m.playGen
	m.state = StateLoading
	m.stopWatchdogLocked()
	m.lastPlayKickAt = m.nowFunc()
	m.updatedAt = m.lastPlayKickAt
	m.mu.Unlock()
		m.notifyStatusChange()

	var track *Track
	var err error
	if item.Track != nil {
		track = item.Track
	} else {
		track, err = m.resolveTrack(ctx, item.Query)
	}
	if err != nil {
		log.Printf("⚠️ [Media] 跳过无法解析的曲目 %q: %v", item.Query, err)
		return m.advanceNext(ctx, nextGen, skips+1, manualSkip)
	}

	m.mu.Lock()
	stale := m.playGen != nextGen
	m.mu.Unlock()
	if stale {
		if item.Track != nil && track.LocalPath != "" {
			m.cache.Unprotect(track.LocalPath)
		}
		if track.LocalPath != "" {
			m.cache.OnTrackFinished(track)
		}
		return nil
	}

	playErr := m.playResolvedTrackWithGen(ctx, track, nextGen, false)
	if item.Track != nil && track.LocalPath != "" {
		// Release prefetch protection now that playResolvedTrack owns protection.
		m.cache.Unprotect(track.LocalPath)
	}
	if playErr != nil {
		log.Printf("⚠️ [Media] 播放失败，尝试下一首 (%s): %v", track.DisplayName(), playErr)
		return m.advanceNext(ctx, nextGen, skips+1, manualSkip)
	}
	return nil
}

func (m *Manager) popNextItemLocked() *queueItem {
	if len(m.userQueue) > 0 {
		item := m.userQueue[0]
		m.userQueue = m.userQueue[1:]
		if m.playMode == ModeRepeatAll {
			m.userQueue = append(m.userQueue, &queueItem{Query: item.Query})
		}
		return item
	}
	if len(m.autoQueue) > 0 {
		idx := 0
		if m.playMode == ModeShuffle && len(m.autoQueue) > 1 {
			idx = rand.Intn(len(m.autoQueue))
		}
		item := m.autoQueue[idx]
		m.autoQueue = append(m.autoQueue[:idx], m.autoQueue[idx+1:]...)
		if m.playMode == ModeRepeatAll {
			m.autoQueue = append(m.autoQueue, &queueItem{Query: item.Query})
		}
		return item
	}
	return nil
}

func (m *Manager) schedulePrefetch() {
	m.mu.Lock()
	var target *queueItem
	if len(m.userQueue) > 0 {
		target = m.userQueue[0]
	} else if len(m.autoQueue) > 0 {
		target = m.autoQueue[0]
	}
	if target == nil || target.Track != nil || target.Prefetching {
		m.mu.Unlock()
		return
	}
	target.Prefetching = true
	query := target.Query
	parentCtx := m.runCtx
	m.mu.Unlock()
		m.notifyStatusChange()

	go func() {
		tr, err := m.resolveTrack(parentCtx, query)
		var orphaned *Track
		m.mu.Lock()
		target.Prefetching = false
		if err == nil && tr != nil {
			if m.isQueueItemActiveLocked(target) {
				if tr.LocalPath != "" {
					m.cache.Protect(tr.LocalPath)
				}
				target.Track = tr
				log.Printf("📦 [Media] 已预缓下一首: %s", tr.DisplayName())
			} else {
				orphaned = tr
			}
		}
		m.mu.Unlock()
			m.notifyStatusChange()
		if orphaned != nil {
			m.cache.OnTrackFinished(orphaned)
		}
	}()
}

func (m *Manager) isQueueItemActiveLocked(target *queueItem) bool {
	for _, item := range m.userQueue {
		if item == target {
			return true
		}
	}
	for _, item := range m.autoQueue {
		if item == target {
			return true
		}
	}
	return false
}

func (m *Manager) clearAutoQueueLocked() []*Track {
	var tracks []*Track
	for _, item := range m.autoQueue {
		if item.Track != nil {
			tracks = append(tracks, item.Track)
		}
	}
	m.autoQueue = nil
	return tracks
}

func (m *Manager) clearUserQueueLocked() []*Track {
	var tracks []*Track
	for _, item := range m.userQueue {
		if item.Track != nil {
			tracks = append(tracks, item.Track)
		}
	}
	m.userQueue = nil
	return tracks
}

func (m *Manager) releasePrefetchedTracks(tracks []*Track) {
	for _, tr := range tracks {
		if tr != nil && tr.LocalPath != "" {
			m.cache.Unprotect(tr.LocalPath)
			m.cache.OnTrackFinished(tr)
		}
	}
}

func (m *Manager) scheduleRadioReplenish(seed *Track) {
	m.mu.Lock()
	if m.replenishing {
		m.mu.Unlock()
		return
	}
	m.replenishing = true
	parentCtx := m.runCtx
	m.mu.Unlock()

	go func() {
		defer func() {
			m.mu.Lock()
			m.replenishing = false
			m.mu.Unlock()
		}()
		_ = m.replenishRadioSync(parentCtx, seed)
	}()
}

func (m *Manager) replenishRadioSync(ctx context.Context, seed *Track) int {
	if seed == nil {
		return 0
	}
	var candidates []string
	for _, provider := range m.providers {
		rel, err := provider.Related(ctx, seed, 6)
		if err == nil && len(rel) > 0 {
			candidates = append(candidates, rel...)
			break
		}
	}
	if len(candidates) == 0 {
		return 0
	}
	m.mu.Lock()
	added := m.appendSeedsLocked(candidates)
	m.mu.Unlock()
	if added > 0 {
		log.Printf("📻 [Media] 自动续播队列已补充 %d 首推荐曲目", added)
			m.notifyStatusChange()
		m.schedulePrefetch()
	}
	return added
}

func (m *Manager) appendSeedsLocked(queries []string) int {
	if len(queries) == 0 {
		return 0
	}
	existing := make(map[string]struct{}, len(m.userQueue)+len(m.autoQueue)+len(m.recentQueries))
	for k := range m.recentQueries {
		existing[k] = struct{}{}
	}
	for _, item := range m.userQueue {
		existing[strings.ToLower(strings.TrimSpace(item.Query))] = struct{}{}
	}
	for _, item := range m.autoQueue {
		existing[strings.ToLower(strings.TrimSpace(item.Query))] = struct{}{}
	}

	added := 0
	for _, raw := range queries {
		q := strings.TrimSpace(raw)
		key := strings.ToLower(q)
		if q == "" {
			continue
		}
		if _, dup := existing[key]; dup {
			continue
		}
		existing[key] = struct{}{}
		m.autoQueue = append(m.autoQueue, &queueItem{Query: q})
		added++
	}
	return added
}

func (m *Manager) recordPlayedLocked(track *Track) {
	if track == nil {
		return
	}
	if q := strings.ToLower(strings.TrimSpace(track.Query)); q != "" {
		m.recentQueries[q] = struct{}{}
	}
	if track.SourceID != "" {
		m.recentQueries[strings.ToLower(track.SourceID)] = struct{}{}
	}
	cp := *track
	m.history = append(m.history, &cp)
	if len(m.history) > maxHistoryEntries {
		m.history = m.history[len(m.history)-maxHistoryEntries:]
	}
}

func (m *Manager) releaseTrackFile(track *Track, removeMapping bool) {
	if track == nil {
		return
	}
	if removeMapping {
		m.mu.Lock()
		delete(m.trackFiles, track.ID)
		m.mu.Unlock()
	}
	if track.LocalPath != "" {
		m.cache.Unprotect(track.LocalPath)
		m.cache.OnTrackFinished(track)
	}
}

func (m *Manager) armWatchdogLocked(gen uint64, durationSec int) {
	m.stopWatchdogLocked()
	if durationSec <= 0 {
		return
	}
	wait := time.Duration(durationSec)*time.Second + m.watchdogExtra
	m.watchdogTimer = time.AfterFunc(wait, func() {
		m.handleWatchdogTick(gen, 0, 0)
	})
}

func (m *Manager) armWatchdogRemainingLocked(gen uint64, durationSec int) {
	m.stopWatchdogLocked()
	if durationSec <= 0 {
		return
	}
	elapsed := m.nowFunc().Sub(m.playStartedAt) - m.pausedAccum
	if elapsed < 0 {
		elapsed = 0
	}
	remaining := time.Duration(durationSec)*time.Second - elapsed + m.watchdogExtra
	minWait := m.watchdogExtra
	if minWait < 5*time.Second {
		minWait = 5 * time.Second
	}
	if remaining < minWait {
		remaining = minWait
	}
	m.watchdogTimer = time.AfterFunc(remaining, func() {
		m.handleWatchdogTick(gen, 0, 0)
	})
}

func (m *Manager) stopWatchdogLocked() {
	if m.watchdogTimer != nil {
		m.watchdogTimer.Stop()
		m.watchdogTimer = nil
	}
}

func (m *Manager) handleWatchdogTick(gen uint64, playingRetry int, errRetry int) {
	m.mu.Lock()
	if m.playGen != gen || m.state != StatePlaying {
		m.mu.Unlock()
		return
	}
	parentCtx := m.runCtx
	retryDelay := m.watchdogRetryDelay
	if retryDelay <= 0 {
		retryDelay = 10 * time.Second
	}
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(parentCtx, 4*time.Second)
	status, err := m.commander.QueryPlayStatus(ctx)
	cancel()

	if err != nil || status == "unknown" {
		if errRetry < maxWatchdogErrRetries {
			m.mu.Lock()
			if m.playGen == gen && m.state == StatePlaying {
				m.watchdogTimer = time.AfterFunc(retryDelay, func() {
					m.handleWatchdogTick(gen, playingRetry, errRetry+1)
				})
			}
			m.mu.Unlock()
		} else {
			log.Printf("⚠️ [Media] 时长兜底查询播放状态连续异常 (status=%s, err=%v)，暂不强制切歌", status, err)
		}
		return
	}

	if status == "playing" || status == "paused" {
		if playingRetry < maxWatchdogPlayingRetries {
			m.mu.Lock()
			if m.playGen == gen && m.state == StatePlaying {
				m.watchdogTimer = time.AfterFunc(retryDelay, func() {
					m.handleWatchdogTick(gen, playingRetry+1, 0)
				})
			}
			m.mu.Unlock()
		}
		return
	}

	m.mu.Lock()
	stillCurrent := m.playGen == gen && m.state == StatePlaying
	m.mu.Unlock()
	if !stillCurrent {
		return
	}
	log.Printf("⏱️ [Media] 时长兜底确认曲目已结束 (status=%s)，自动切下一首", status)
	m.advanceNextAsync(gen, 0)
}

func (m *Manager) setLastError(err error) {
	if err == nil {
		return
	}
	m.mu.Lock()
	m.lastErr = err.Error()
	m.updatedAt = m.nowFunc()
	m.mu.Unlock()
	m.notifyStatusChange()
}

func parsePlayingEventData(raw []byte) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "unknown"
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return normalizePlayingState(s)
	}
	var obj struct {
		State  string `json:"state"`
		Status any    `json:"status"`
		Action string `json:"action"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		if obj.State != "" {
			return normalizePlayingState(obj.State)
		}
		if obj.Action != "" {
			return normalizePlayingState(obj.Action)
		}
		switch v := obj.Status.(type) {
		case string:
			return normalizePlayingState(v)
		case float64:
			return statusIntToString(int(v))
		}
	}
	return normalizePlayingState(trimmed)
}

func normalizePlayingState(val string) string {
	lower := strings.ToLower(strings.TrimSpace(val))
	switch lower {
	case "idle", "stopped", "stop", "finished", "ended", "0":
		return "idle"
	case "playing", "play", "1":
		return "playing"
	case "paused", "pause", "2":
		return "paused"
	default:
		return "unknown"
	}
}
