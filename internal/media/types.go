package media

import (
	"context"
	"time"

	"github.com/javaGe/xiaoai-voice-hub/internal/gateway"
)

type PlayMode string

const (
	ModeSequence  PlayMode = "sequence"
	ModeRepeatOne PlayMode = "repeat_one"
	ModeRepeatAll PlayMode = "repeat_all"
	ModeShuffle   PlayMode = "shuffle"
)

type PlaybackState string

const (
	StateIdle    PlaybackState = "idle"
	StateLoading PlaybackState = "loading"
	StatePlaying PlaybackState = "playing"
	StatePaused  PlaybackState = "paused"
	StateDucked  PlaybackState = "ducked"
)

type Track struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Artist      string `json:"artist,omitempty"`
	Query       string `json:"query"`
	Source      string `json:"source"`
	SourceID    string `json:"source_id,omitempty"`
	LocalPath   string `json:"-"`
	DirectURL   string `json:"-"`
	DurationSec int    `json:"duration_sec,omitempty"`
	FileSize    int64  `json:"file_size,omitempty"`
	TempFile    bool   `json:"-"`
}

func (t *Track) DisplayName() string {
	if t == nil {
		return ""
	}
	if t.Artist != "" && t.Title != "" {
		return t.Artist + " - " + t.Title
	}
	if t.Title != "" {
		return t.Title
	}
	return t.Query
}

type PlayRequest struct {
	Query      string   `json:"query"`
	Mode       string   `json:"mode,omitempty"`
	SeedTracks []string `json:"seed_tracks,omitempty"`
	Defer      bool     `json:"defer,omitempty"`
}

type PlayListRequest struct {
	Tracks []string `json:"tracks"`
	Defer  bool     `json:"defer,omitempty"`
}

type QueueEntry struct {
	Kind        string `json:"kind"` // "user" | "auto"
	Query       string `json:"query"`
	Title       string `json:"title,omitempty"`
	Artist      string `json:"artist,omitempty"`
	Source      string `json:"source,omitempty"`
	DurationSec int    `json:"duration_sec,omitempty"`
	Prefetched  bool   `json:"prefetched,omitempty"`
	Prefetching bool   `json:"prefetching,omitempty"`
}

type StatusSnapshot struct {
	State          PlaybackState `json:"state"`
	PlayMode       PlayMode      `json:"play_mode"`
	Current        *Track        `json:"current,omitempty"`
	ElapsedSec     int           `json:"elapsed_sec,omitempty"`
	Volume         int           `json:"volume"`
	UserQueueCount int           `json:"user_queue_count"`
	AutoQueueCount int           `json:"auto_queue_count"`
	Upcoming       []string      `json:"upcoming,omitempty"`
	Queue          []QueueEntry  `json:"queue,omitempty"`
	History        []Track       `json:"history,omitempty"`
	DeferredStart  bool          `json:"deferred_start"`
	LastError      string        `json:"last_error,omitempty"`
	UpdatedAt      time.Time     `json:"updated_at"`
}

type SpeakerBridge interface {
	RunShell(ctx context.Context, shellCmd string) (gateway.Response, error)
	IsConnected() bool
}

type Provider interface {
	Name() string
	Resolve(ctx context.Context, query string) (*Track, error)
	Related(ctx context.Context, track *Track, limit int) ([]string, error)
}
