package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
)

var validYouTubeIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,16}$`)

type YtDlpProvider struct {
	cfg         config.MediaYtDlpConfig
	bitrateKbps int
	maxFileMB   int
	cache       *RollingCache
	dlSem       chan struct{}
}

func NewYtDlpProvider(cfg config.MediaConfig, cache *RollingCache) *YtDlpProvider {
	return &YtDlpProvider{
		cfg:         cfg.YtDlp,
		bitrateKbps: cfg.BitrateKbps,
		maxFileMB:   cfg.MaxFileMB,
		cache:       cache,
		dlSem:       make(chan struct{}, 1),
	}
}

func (p *YtDlpProvider) Name() string { return "ytdlp" }

type ytdlpMetadata struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Artist     string  `json:"artist"`
	Track      string  `json:"track"`
	Uploader   string  `json:"uploader"`
	Channel    string  `json:"channel"`
	Duration   float64 `json:"duration"`
	WebpageURL string  `json:"webpage_url"`
	Entries    []struct {
		ID         string  `json:"id"`
		Title      string  `json:"title"`
		Artist     string  `json:"artist"`
		Track      string  `json:"track"`
		Uploader   string  `json:"uploader"`
		Channel    string  `json:"channel"`
		Duration   float64 `json:"duration"`
		WebpageURL string  `json:"webpage_url"`
		URL        string  `json:"url"`
	} `json:"entries"`
}

func (p *YtDlpProvider) Resolve(ctx context.Context, query string) (*Track, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, fmt.Errorf("empty media query")
	}
	if err := p.cache.EnsureDir(); err != nil {
		return nil, fmt.Errorf("ensure media cache dir: %w", err)
	}

	timeout := time.Duration(p.cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 45 * time.Second
	}

	if isAllowedDirectVideoURL(trimmed) {
		sourceName := "youtube"
		lowerURL := strings.ToLower(trimmed)
		switch {
		case strings.Contains(lowerURL, "bilibili.com"):
			sourceName = "bilibili"
		case strings.Contains(lowerURL, "soundcloud.com"):
			sourceName = "soundcloud"
		}
		return p.resolveWithSpec(ctx, timeout, sourceName, trimmed, trimmed)
	}

	sources := p.cfg.SearchSources
	if len(sources) == 0 {
		sources = []string{"youtube", "bilibili"}
	}

	var lastErr error
	for _, src := range sources {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		prefix, srcName := searchPrefixForSource(src)
		if prefix == "" {
			continue
		}
		track, err := p.resolveWithSpec(ctx, timeout, srcName, prefix+trimmed, trimmed)
		if err == nil {
			return track, nil
		}
		lastErr = fmt.Errorf("%s: %w", srcName, err)
	}
	if lastErr == nil {
		return nil, fmt.Errorf("no valid search sources configured for ytdlp")
	}
	return nil, lastErr
}

func (p *YtDlpProvider) resolveWithSpec(
	ctx context.Context,
	timeout time.Duration,
	sourceName string,
	spec string,
	originalQuery string,
) (*Track, error) {
	metaCtx, cancelMeta := context.WithTimeout(ctx, timeout)
	defer cancelMeta()

	metaArgs := p.baseArgs()
	metaArgs = append(metaArgs,
		"--dump-single-json",
		"--no-playlist",
		"--skip-download",
		"--no-warnings",
		"--",
		spec,
	)
	out, err := p.runCommand(metaCtx, metaArgs)
	if err != nil {
		return nil, fmt.Errorf("probe metadata: %w", err)
	}

	var meta ytdlpMetadata
	if err := json.Unmarshal(out, &meta); err != nil {
		return nil, fmt.Errorf("parse ytdlp metadata: %w", err)
	}

	entryID := meta.ID
	title := meta.Track
	if title == "" {
		title = meta.Title
	}
	artist := meta.Artist
	if artist == "" {
		artist = meta.Uploader
	}
	if artist == "" {
		artist = meta.Channel
	}
	durationSec := int(meta.Duration + 0.5)
	targetURL := meta.WebpageURL

	if len(meta.Entries) > 0 {
		first := meta.Entries[0]
		if first.ID != "" {
			entryID = first.ID
		}
		if first.Track != "" {
			title = first.Track
		} else if first.Title != "" {
			title = first.Title
		}
		if first.Artist != "" {
			artist = first.Artist
		} else if first.Uploader != "" {
			artist = first.Uploader
		} else if first.Channel != "" {
			artist = first.Channel
		}
		if first.Duration > 0 {
			durationSec = int(first.Duration + 0.5)
		}
		if first.WebpageURL != "" {
			targetURL = first.WebpageURL
		} else if first.URL != "" && strings.HasPrefix(first.URL, "http") {
			targetURL = first.URL
		}
	}

	if entryID == "" {
		sum := sha256.Sum256([]byte(sourceName + ":" + originalQuery))
		entryID = hex.EncodeToString(sum[:10])
	}
	if targetURL == "" {
		targetURL = spec
	}
	if title == "" {
		title = originalQuery
	}

	cacheKey := sourceName + ":" + entryID
	finalPath := p.cache.PathForKey(cacheKey)
	trackID := trackIDFromKey(cacheKey)

	if info, err := os.Stat(finalPath); err == nil && info.Size() > 0 {
		p.cache.Touch(finalPath)
		return &Track{
			ID:          trackID,
			Title:       strings.TrimSpace(title),
			Artist:      strings.TrimSpace(artist),
			Query:       originalQuery,
			Source:      sourceName,
			SourceID:    entryID,
			LocalPath:   finalPath,
			DurationSec: durationSec,
			FileSize:    info.Size(),
			TempFile:    true,
		}, nil
	}

	select {
	case p.dlSem <- struct{}{}:
		defer func() { <-p.dlSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	if info, err := os.Stat(finalPath); err == nil && info.Size() > 0 {
		p.cache.Touch(finalPath)
		return &Track{
			ID:          trackID,
			Title:       strings.TrimSpace(title),
			Artist:      strings.TrimSpace(artist),
			Query:       originalQuery,
			Source:      sourceName,
			SourceID:    entryID,
			LocalPath:   finalPath,
			DurationSec: durationSec,
			FileSize:    info.Size(),
			TempFile:    true,
		}, nil
	}

	dlCtx, cancelDL := context.WithTimeout(ctx, timeout)
	defer cancelDL()

	tmpBase := filepath.Join(p.cache.Dir(), fmt.Sprintf(".tmp-%s-%d", trackID, time.Now().UnixNano()))
	tmpTemplate := tmpBase + ".%(ext)s"
	tmpMP3 := tmpBase + ".mp3"
	defer cleanupTempPrefix(tmpBase)

	bitrate := p.bitrateKbps
	if bitrate <= 0 {
		bitrate = 128
	}
	maxMB := p.maxFileMB
	if maxMB <= 0 {
		maxMB = 30
	}

	dlArgs := p.baseArgs()
	dlArgs = append(dlArgs,
		"-f", "bestaudio/best",
		"--extract-audio",
		"--audio-format", "mp3",
		"--audio-quality", fmt.Sprintf("%dK", bitrate),
		"--max-filesize", fmt.Sprintf("%dM", maxMB),
		"--no-playlist",
		"--no-part",
		"--no-warnings",
		"-o", tmpTemplate,
		"--",
		targetURL,
	)
	if _, err := p.runCommand(dlCtx, dlArgs); err != nil {
		return nil, fmt.Errorf("download audio: %w", err)
	}

	info, err := os.Stat(tmpMP3)
	if err != nil || info.Size() == 0 {
		return nil, fmt.Errorf("yt-dlp did not produce mp3 output")
	}
	if err := os.Rename(tmpMP3, finalPath); err != nil {
		return nil, fmt.Errorf("commit cached mp3: %w", err)
	}
	p.cache.EnforceLimit()

	return &Track{
		ID:          trackID,
		Title:       strings.TrimSpace(title),
		Artist:      strings.TrimSpace(artist),
		Query:       originalQuery,
		Source:      sourceName,
		SourceID:    entryID,
		LocalPath:   finalPath,
		DurationSec: durationSec,
		FileSize:    info.Size(),
		TempFile:    true,
	}, nil
}

func (p *YtDlpProvider) Related(ctx context.Context, track *Track, limit int) ([]string, error) {
	if track == nil || track.Source != "youtube" || !validYouTubeIDRe.MatchString(track.SourceID) || limit <= 0 {
		return nil, nil
	}
	timeout := time.Duration(p.cfg.TimeoutSec) * time.Second
	if timeout <= 0 || timeout > 20*time.Second {
		timeout = 20 * time.Second
	}
	relCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	mixURL := fmt.Sprintf("https://www.youtube.com/watch?v=%s&list=RD%s", track.SourceID, track.SourceID)
	args := p.baseArgs()
	args = append(args,
		"--flat-playlist",
		"--dump-single-json",
		"--no-warnings",
		"--playlist-end", strconv.Itoa(limit+4),
		"--",
		mixURL,
	)
	out, err := p.runCommand(relCtx, args)
	if err != nil {
		return nil, err
	}
	var meta ytdlpMetadata
	if err := json.Unmarshal(out, &meta); err != nil {
		return nil, err
	}
	results := make([]string, 0, limit)
	for _, entry := range meta.Entries {
		if entry.ID == "" || entry.ID == track.SourceID {
			continue
		}
		if validYouTubeIDRe.MatchString(entry.ID) {
			results = append(results, "https://www.youtube.com/watch?v="+entry.ID)
		} else if strings.TrimSpace(entry.Title) != "" {
			results = append(results, strings.TrimSpace(entry.Title))
		}
		if len(results) >= limit {
			break
		}
	}
	return results, nil
}

func (p *YtDlpProvider) baseArgs() []string {
	var args []string
	if ff := strings.TrimSpace(p.cfg.FFmpegBinary); ff != "" && ff != "ffmpeg" {
		args = append(args, "--ffmpeg-location", ff)
	}
	if cookies := strings.TrimSpace(p.cfg.CookiesFile); cookies != "" {
		args = append(args, "--cookies", cookies)
	}
	if proxy := strings.TrimSpace(p.cfg.Proxy); proxy != "" {
		args = append(args, "--proxy", proxy)
	}
	return args
}

func (p *YtDlpProvider) runCommand(ctx context.Context, args []string) ([]byte, error) {
	bin := strings.TrimSpace(p.cfg.Binary)
	if bin == "" {
		bin = "yt-dlp"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if len(errMsg) > 300 {
			errMsg = errMsg[len(errMsg)-300:]
		}
		if errMsg != "" {
			return nil, fmt.Errorf("%w (%s)", err, errMsg)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

func searchPrefixForSource(source string) (string, string) {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "youtube", "yt":
		return "ytsearch1:", "youtube"
	case "soundcloud", "sc":
		return "scsearch1:", "soundcloud"
	case "bilibili", "bili":
		return "bilisearch1:", "bilibili"
	default:
		return "", ""
	}
}

func isAllowedDirectVideoURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "youtube.com" ||
		host == "www.youtube.com" ||
		host == "music.youtube.com" ||
		host == "youtu.be" ||
		host == "soundcloud.com" ||
		host == "www.soundcloud.com" ||
		host == "m.soundcloud.com" ||
		host == "bilibili.com" ||
		host == "www.bilibili.com"
}

func trackIDFromKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:12])
}

func cleanupTempPrefix(prefix string) {
	matches, err := filepath.Glob(prefix + ".*")
	if err != nil {
		return
	}
	for _, match := range matches {
		_ = os.Remove(match)
	}
}
