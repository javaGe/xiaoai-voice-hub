package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math"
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

var (
	validYouTubeIDRe    = regexp.MustCompile(`^[A-Za-z0-9_-]{8,16}$`)
	ebur128IntegratedRe = regexp.MustCompile(`I:\s*(-?\d+(?:\.\d+)?)\s*LUFS`)
)

const (
	defaultTargetLUFS = -14.0
	minLoudnessGainDB = -12.0
	maxLoudnessGainDB = 14.0

	longAudioThresholdSec = 900
	speechBitrateKbps     = 64
	longAudioTimeout      = 240 * time.Second
)

type YtDlpProvider struct {
	cfg               config.MediaYtDlpConfig
	bitrateKbps       int
	maxFileMB         int
	normalizeLoudness bool
	targetLUFS        float64
	cache             *RollingCache
	dlSem             chan struct{}
}

func NewYtDlpProvider(cfg config.MediaConfig, cache *RollingCache) *YtDlpProvider {
	targetLUFS := cfg.TargetLUFS
	if targetLUFS == 0 {
		targetLUFS = defaultTargetLUFS
	}
	return &YtDlpProvider{
		cfg:               cfg.YtDlp,
		bitrateKbps:       cfg.BitrateKbps,
		maxFileMB:         cfg.MaxFileMB,
		normalizeLoudness: cfg.NormalizeLoudness,
		targetLUFS:        targetLUFS,
		cache:             cache,
		dlSem:             make(chan struct{}, 1),
	}
}

func (p *YtDlpProvider) Name() string { return "ytdlp" }

type ytdlpEntry struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Artist     string  `json:"artist"`
	Track      string  `json:"track"`
	Uploader   string  `json:"uploader"`
	Channel    string  `json:"channel"`
	Duration   float64 `json:"duration"`
	WebpageURL string  `json:"webpage_url"`
	URL        string  `json:"url"`
}

type ytdlpMetadata struct {
	ID         string       `json:"id"`
	Title      string       `json:"title"`
	Artist     string       `json:"artist"`
	Track      string       `json:"track"`
	Uploader   string       `json:"uploader"`
	Channel    string       `json:"channel"`
	Duration   float64      `json:"duration"`
	WebpageURL string       `json:"webpage_url"`
	Entries    []ytdlpEntry `json:"entries"`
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
		timeout = 60 * time.Second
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
		return p.resolveDirectURL(ctx, timeout, sourceName, trimmed)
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
		track, err := p.resolveSearchSpec(ctx, timeout, srcName, prefix+trimmed, trimmed)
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

func (p *YtDlpProvider) cacheKeyFor(sourceName, entryID string) string {
	if p.normalizeLoudness {
		return fmt.Sprintf("%s:%s:lufs%.1f", sourceName, entryID, p.effectiveTargetLUFS())
	}
	return sourceName + ":" + entryID
}

func (p *YtDlpProvider) effectiveTargetLUFS() float64 {
	if p.targetLUFS == 0 {
		return defaultTargetLUFS
	}
	return p.targetLUFS
}

func (p *YtDlpProvider) resolveDirectURL(
	ctx context.Context,
	timeout time.Duration,
	sourceName string,
	directURL string,
) (*Track, error) {
	if ytID := extractYouTubeVideoID(directURL); ytID != "" {
		cacheKey := p.cacheKeyFor(sourceName, ytID)
		finalPath := p.cache.PathForKey(cacheKey)
		if info, err := os.Stat(finalPath); err == nil && info.Size() > 0 {
			p.cache.Touch(finalPath)
			title, artist, durationSec := ytID, "", 0
			if meta, err := p.probeMetadata(ctx, timeout, directURL, false); err == nil {
				_, title, artist, durationSec, _ = extractMetadataFields(meta, sourceName, directURL, directURL)
			}
			return &Track{
				ID:          trackIDFromKey(cacheKey),
				Title:       strings.TrimSpace(title),
				Artist:      strings.TrimSpace(artist),
				Query:       directURL,
				Source:      sourceName,
				SourceID:    ytID,
				LocalPath:   finalPath,
				DurationSec: durationSec,
				FileSize:    info.Size(),
				TempFile:    true,
			}, nil
		}
	}

	return p.downloadAndTranscode(ctx, timeout, sourceName, directURL, directURL, "", "", "", 0)
}

func (p *YtDlpProvider) resolveSearchSpec(
	ctx context.Context,
	timeout time.Duration,
	sourceName string,
	spec string,
	originalQuery string,
) (*Track, error) {
	flat := sourceName == "youtube"
	meta, err := p.probeMetadata(ctx, timeout, spec, flat)
	if err != nil {
		return nil, fmt.Errorf("probe metadata: %w", err)
	}

	entryID, title, artist, durationSec, targetURL := extractMetadataFields(meta, sourceName, spec, originalQuery)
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

	cacheKey := p.cacheKeyFor(sourceName, entryID)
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

	return p.downloadAndTranscode(ctx, timeout, sourceName, targetURL, originalQuery, entryID, title, artist, durationSec)
}

func (p *YtDlpProvider) probeMetadata(ctx context.Context, timeout time.Duration, spec string, flat bool) (*ytdlpMetadata, error) {
	metaCtx, cancelMeta := context.WithTimeout(ctx, timeout)
	defer cancelMeta()

	metaArgs := p.baseArgs()
	if flat {
		metaArgs = append(metaArgs, "--flat-playlist")
	} else {
		metaArgs = append(metaArgs, "--no-playlist")
	}
	metaArgs = append(metaArgs,
		"--dump-single-json",
		"--skip-download",
		"--no-warnings",
		"--",
		spec,
	)
	out, err := p.runCommand(metaCtx, metaArgs)
	if err != nil {
		return nil, err
	}

	var meta ytdlpMetadata
	if err := json.Unmarshal(out, &meta); err != nil {
		return nil, fmt.Errorf("parse ytdlp metadata: %w", err)
	}
	return &meta, nil
}

func (p *YtDlpProvider) downloadAndTranscode(
	ctx context.Context,
	timeout time.Duration,
	sourceName string,
	targetURL string,
	originalQuery string,
	entryID string,
	title string,
	artist string,
	durationSec int,
) (*Track, error) {
	select {
	case p.dlSem <- struct{}{}:
		defer func() { <-p.dlSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	if entryID != "" {
		cacheKey := p.cacheKeyFor(sourceName, entryID)
		finalPath := p.cache.PathForKey(cacheKey)
		if info, err := os.Stat(finalPath); err == nil && info.Size() > 0 {
			p.cache.Touch(finalPath)
			return &Track{
				ID:          trackIDFromKey(cacheKey),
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
	}

	dlTimeout := timeout
	if (durationSec > longAudioThresholdSec || wantsLongQuery(strings.ToLower(originalQuery)) || isAllowedDirectVideoURL(originalQuery)) && dlTimeout < longAudioTimeout {
		dlTimeout = longAudioTimeout
	}
	dlCtx, cancelDL := context.WithTimeout(ctx, dlTimeout)
	defer cancelDL()

	tempKey := entryID
	if tempKey == "" {
		tempKey = trackIDFromKey(sourceName + ":" + targetURL)
	}
	tmpBase := filepath.Join(p.cache.Dir(), fmt.Sprintf(".tmp-%s-%d", tempKey, time.Now().UnixNano()))
	tmpTemplate := tmpBase + ".%(ext)s"
	tmpOutMP3 := tmpBase + "-out.mp3"
	defer cleanupTempPrefix(tmpBase)

	maxMB := p.maxFileMB
	if maxMB <= 0 {
		maxMB = 150
	}

	dlArgs := p.baseArgs()
	dlArgs = append(dlArgs,
		"-f", "bestaudio/best",
		"--max-filesize", fmt.Sprintf("%dM", maxMB),
		"--no-playlist",
		"--no-part",
		"--no-progress",
		"--no-warnings",
		"--print-json",
		"-o", tmpTemplate,
		"--",
		targetURL,
	)
	out, err := p.runCommand(dlCtx, dlArgs)
	if err != nil {
		return nil, fmt.Errorf("download audio: %w", err)
	}

	if meta, err := parseLastJSONMetadata(out); err == nil && meta != nil {
		mID, mTitle, mArtist, mDur, _ := extractMetadataFields(meta, sourceName, targetURL, originalQuery)
		if entryID == "" && mID != "" {
			entryID = mID
		}
		if mTitle != "" {
			title = mTitle
		}
		if mArtist != "" {
			artist = mArtist
		}
		if mDur > 0 {
			durationSec = mDur
		}
	}

	if entryID == "" {
		sum := sha256.Sum256([]byte(sourceName + ":" + originalQuery))
		entryID = hex.EncodeToString(sum[:10])
	}
	if title == "" {
		title = originalQuery
	}

	rawFile, err := findDownloadedAudioFile(tmpBase, tmpOutMP3)
	if err != nil {
		return nil, err
	}

	if err := p.transcodeToMP3(dlCtx, rawFile, tmpOutMP3, durationSec); err != nil {
		return nil, err
	}

	info, err := os.Stat(tmpOutMP3)
	if err != nil || info.Size() == 0 {
		return nil, fmt.Errorf("ffmpeg did not produce mp3 output")
	}

	cacheKey := p.cacheKeyFor(sourceName, entryID)
	finalPath := p.cache.PathForKey(cacheKey)
	trackID := trackIDFromKey(cacheKey)

	if err := os.Rename(tmpOutMP3, finalPath); err != nil {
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

func encodeProfileForDuration(baseBitrateKbps, durationSec int) (channels int, bitrateKbps int, isLongSpeech bool) {
	if baseBitrateKbps <= 0 {
		baseBitrateKbps = 128
	}
	if durationSec > longAudioThresholdSec {
		bitrate := baseBitrateKbps
		if bitrate > speechBitrateKbps {
			bitrate = speechBitrateKbps
		}
		return 1, bitrate, true
	}
	return 2, baseBitrateKbps, false
}

func (p *YtDlpProvider) transcodeToMP3(ctx context.Context, inputPath, outputPath string, durationSec int) error {
	ffmpegBin := strings.TrimSpace(p.cfg.FFmpegBinary)
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	channels, bitrate, isLongSpeech := encodeProfileForDuration(p.bitrateKbps, durationSec)
	if isLongSpeech {
		log.Printf("🎙️ [Media] 长音频语音优化转码 (duration=%ds → %dch %dkbps)", durationSec, channels, bitrate)
	}

	var filterExpr string
	if p.normalizeLoudness {
		target := p.effectiveTargetLUFS()
		measured, err := measureIntegratedLUFS(ctx, ffmpegBin, inputPath, isLongSpeech)
		if err == nil {
			gainDB := computeLoudnessGainDB(measured, target)
			filterExpr = fmt.Sprintf("volume=%.2fdB,alimiter=limit=0.95:attack=5:release=50", gainDB)
			log.Printf("🎚️ [Media] 响度均衡: %.1f LUFS → %.1f LUFS (gain=%+.2fdB)", measured, target, gainDB)
		} else {
			log.Printf("⚠️ [Media] 响度测量失败，降级为普通转码: %v", err)
		}
	}

	args := []string{
		"-y",
		"-hide_banner",
		"-loglevel", "error",
		"-i", inputPath,
		"-vn",
	}
	if filterExpr != "" {
		args = append(args, "-af", filterExpr)
	}
	args = append(args,
		"-ar", "44100",
		"-ac", strconv.Itoa(channels),
		"-b:a", fmt.Sprintf("%dk", bitrate),
		outputPath,
	)

	cmd := exec.CommandContext(ctx, ffmpegBin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 250 {
			msg = msg[len(msg)-250:]
		}
		if msg != "" {
			return fmt.Errorf("ffmpeg transcode: %w (%s)", err, msg)
		}
		return fmt.Errorf("ffmpeg transcode: %w", err)
	}
	return nil
}

func measureIntegratedLUFS(ctx context.Context, ffmpegBin, inputPath string, sampleWindow bool) (float64, error) {
	args := []string{
		"-hide_banner",
		"-nostats",
	}
	if sampleWindow {
		args = append(args, "-ss", "60", "-t", "180")
	}
	args = append(args,
		"-i", inputPath,
		"-af", "ebur128=framelog=quiet",
		"-f", "null",
		"-",
	)
	cmd := exec.CommandContext(ctx, ffmpegBin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("ebur128 measure: %w", err)
	}
	return parseIntegratedLUFS(stderr.String())
}

func parseIntegratedLUFS(ffmpegOutput string) (float64, error) {
	matches := ebur128IntegratedRe.FindAllStringSubmatch(ffmpegOutput, -1)
	if len(matches) == 0 {
		return 0, fmt.Errorf("no integrated LUFS summary found in ebur128 output")
	}
	last := matches[len(matches)-1]
	val, err := strconv.ParseFloat(last[1], 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, fmt.Errorf("invalid LUFS value %q", last[1])
	}
	if val <= -60.0 || val >= 0.0 {
		return 0, fmt.Errorf("out-of-range LUFS value %.2f", val)
	}
	return val, nil
}

func computeLoudnessGainDB(measuredLUFS, targetLUFS float64) float64 {
	if math.IsNaN(measuredLUFS) || math.IsInf(measuredLUFS, 0) || math.IsNaN(targetLUFS) || math.IsInf(targetLUFS, 0) {
		return 0
	}
	gain := targetLUFS - measuredLUFS
	if gain < minLoudnessGainDB {
		return minLoudnessGainDB
	}
	if gain > maxLoudnessGainDB {
		return maxLoudnessGainDB
	}
	return gain
}

func extractMetadataFields(meta *ytdlpMetadata, sourceName, spec, originalQuery string) (entryID, title, artist string, durationSec int, targetURL string) {
	if meta == nil {
		return "", originalQuery, "", 0, spec
	}
	entryID = meta.ID
	title = meta.Track
	if title == "" {
		title = meta.Title
	}
	artist = meta.Artist
	if artist == "" {
		artist = meta.Uploader
	}
	if artist == "" {
		artist = meta.Channel
	}
	durationSec = int(meta.Duration + 0.5)
	targetURL = meta.WebpageURL

	if len(meta.Entries) > 0 {
		chosen := selectBestSearchEntry(meta.Entries, originalQuery)
		if chosen.ID != "" {
			entryID = chosen.ID
		}
		if chosen.Track != "" {
			title = chosen.Track
		} else if chosen.Title != "" {
			title = chosen.Title
		}
		if chosen.Artist != "" {
			artist = chosen.Artist
		} else if chosen.Uploader != "" {
			artist = chosen.Uploader
		} else if chosen.Channel != "" {
			artist = chosen.Channel
		}
		if chosen.Duration > 0 {
			durationSec = int(chosen.Duration + 0.5)
		}
		switch {
		case chosen.WebpageURL != "":
			targetURL = chosen.WebpageURL
		case chosen.URL != "" && strings.HasPrefix(chosen.URL, "http"):
			targetURL = chosen.URL
		case sourceName == "youtube" && validYouTubeIDRe.MatchString(chosen.ID):
			targetURL = "https://www.youtube.com/watch?v=" + chosen.ID
		}
	}
	return entryID, title, artist, durationSec, targetURL
}

func selectBestSearchEntry(entries []ytdlpEntry, query string) ytdlpEntry {
	if len(entries) == 1 {
		return entries[0]
	}
	lowerQuery := strings.ToLower(strings.TrimSpace(query))
	wantsLong := wantsLongQuery(lowerQuery)
	podcastMode := isPodcastQuery(lowerQuery)
	tokens := strings.Fields(lowerQuery)

	bestIdx := 0
	bestScore := math.Inf(-1)
	for idx, entry := range entries {
		score := float64(len(entries)-idx) * 2.0
		lowerTitle := strings.ToLower(entry.Title)
		lowerChannel := strings.ToLower(entry.Channel)
		if lowerChannel == "" {
			lowerChannel = strings.ToLower(entry.Uploader)
		}

		if entry.Duration > 0 {
			if entry.Duration < 45 {
				score -= 50
			} else if podcastMode {
				if entry.Duration < 120 {
					score -= 40
				} else if entry.Duration >= 300 {
					score += 12
				}
			} else if !wantsLong {
				if entry.Duration > 1800 {
					score -= 120
				} else if entry.Duration > 720 {
					score -= 60
				} else if entry.Duration >= 90 && entry.Duration <= 480 {
					score += 10
				}
			}
		}

		for _, kw := range []string{
			"cover", "翻唱", "karaoke", "ktv", "伴奏", "纯伴奏", "instrumental", "消音",
			"reaction", "教学", "吉他弹唱", "钢琴版", "piano cover", "8d", "slowed",
			"reverb", "nightcore", "sped up", "dj版", "remix", "串烧", "合集",
			"饭拍", "片段", "shorts", "演唱会", "concert",
		} {
			if strings.Contains(lowerTitle, kw) && !strings.Contains(lowerQuery, kw) {
				score -= 35
			}
		}
		if (strings.Contains(lowerTitle, " live") || strings.Contains(lowerTitle, "live ") || strings.Contains(lowerTitle, "现场")) &&
			!strings.Contains(lowerQuery, "live") && !strings.Contains(lowerQuery, "现场") && !strings.Contains(lowerQuery, "演唱会") {
			score -= 15
		}
		if podcastMode {
			for _, clipKW := range []string{
				"clips", "clip", "highlight", "highlights", "snippet", "preview", "切片",
			} {
				if strings.Contains(lowerTitle, clipKW) && !strings.Contains(lowerQuery, clipKW) {
					score -= 30
				}
			}
			if strings.Contains(lowerTitle, "full episode") || strings.Contains(lowerTitle, "podcast") {
				score += 10
			}
		}

		if strings.HasSuffix(lowerChannel, "- topic") {
			score += 18
		}
		if strings.Contains(lowerTitle, "official audio") {
			score += 16
		} else if strings.Contains(lowerTitle, "official music video") || strings.Contains(lowerTitle, "official mv") || strings.Contains(lowerTitle, "官方") {
			score += 12
		}
		if strings.Contains(lowerChannel, "vevo") || strings.Contains(lowerChannel, "official") {
			score += 8
		}

		for _, tok := range tokens {
			if len([]rune(tok)) >= 2 && (strings.Contains(lowerTitle, tok) || strings.Contains(lowerChannel, tok)) {
				score += 5
			}
		}

		if score > bestScore {
			bestScore = score
			bestIdx = idx
		}
	}
	return entries[bestIdx]
}

func wantsLongQuery(lowerQuery string) bool {
	return containsAnySubstr(lowerQuery, []string{
		"合集", "串烧", "完整专辑", "全集", "故事", "相声", "评书", "播客", "有声书", "小说",
		"小时", "hour", "mix", "medley", "podcast", "audiobook", "full album", "playlist", "白噪音", "助眠",
		"episode", "interview", "lecture", "ted", "bbc", "npr", "english", "英语", "英文", "听力", "精听", "电台", "访谈", "脱口秀", "完整版", "full ",
	})
}

func isPodcastQuery(lowerQuery string) bool {
	return containsAnySubstr(lowerQuery, []string{
		"播客", "podcast", "episode", "interview", "bbc", "npr", "ted", "听力", "精听", "访谈", "有声书", "audiobook",
	})
}

func containsAnySubstr(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func parseLastJSONMetadata(raw []byte) (*ytdlpMetadata, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty metadata output")
	}
	var meta ytdlpMetadata
	if err := json.Unmarshal(trimmed, &meta); err == nil {
		return &meta, nil
	}
	lines := bytes.Split(trimmed, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		if err := json.Unmarshal(line, &meta); err == nil {
			return &meta, nil
		}
	}
	return nil, fmt.Errorf("no valid json object in ytdlp output")
}

func findDownloadedAudioFile(tmpBase, excludePath string) (string, error) {
	matches, err := filepath.Glob(tmpBase + ".*")
	if err != nil {
		return "", fmt.Errorf("locate downloaded audio: %w", err)
	}
	cleanExclude := filepath.Clean(excludePath)
	for _, match := range matches {
		clean := filepath.Clean(match)
		if clean == cleanExclude {
			continue
		}
		lower := strings.ToLower(clean)
		if strings.HasSuffix(lower, ".part") || strings.HasSuffix(lower, ".ytdl") || strings.HasSuffix(lower, ".json") {
			continue
		}
		if info, err := os.Stat(clean); err == nil && !info.IsDir() && info.Size() > 0 {
			return clean, nil
		}
	}
	return "", fmt.Errorf("yt-dlp did not produce audio output")
}

func extractYouTubeVideoID(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	switch host {
	case "youtu.be":
		id := strings.Trim(parsed.Path, "/")
		if validYouTubeIDRe.MatchString(id) {
			return id
		}
	case "youtube.com", "www.youtube.com", "music.youtube.com":
		id := parsed.Query().Get("v")
		if validYouTubeIDRe.MatchString(id) {
			return id
		}
	}
	return ""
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
		return "ytsearch5:", "youtube"
	case "soundcloud", "sc":
		return "scsearch3:", "soundcloud"
	case "bilibili", "bili":
		return "bilisearch3:", "bilibili"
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
	matches, err := filepath.Glob(prefix + "*")
	if err != nil {
		return
	}
	for _, match := range matches {
		_ = os.Remove(match)
	}
}
