package media

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
)

type ExternalHTTPProvider struct {
	cfg        config.MediaExternalHTTPConfig
	httpClient *http.Client
}

func NewExternalHTTPProvider(cfg config.MediaExternalHTTPConfig) *ExternalHTTPProvider {
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &ExternalHTTPProvider{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

func (p *ExternalHTTPProvider) Name() string { return "external_http" }

func (p *ExternalHTTPProvider) Resolve(ctx context.Context, query string) (*Track, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, fmt.Errorf("empty query")
	}
	base := strings.TrimRight(strings.TrimSpace(p.cfg.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("external_http base_url is empty")
	}

	sources := splitCSV(p.cfg.Sources)
	if len(sources) == 0 {
		sources = []string{"wy", "kw"}
	}
	qualities := splitCSV(p.cfg.Quality)
	if len(qualities) == 0 {
		qualities = []string{"128k"}
	}

	var lastErr error
	for _, src := range sources {
		song, err := p.search(ctx, base, src, trimmed)
		if err != nil {
			lastErr = err
			continue
		}
		for _, quality := range qualities {
			directURL, err := p.resolveURL(ctx, base, src, song.ID, quality)
			if err != nil {
				lastErr = err
				continue
			}
			if err := ValidateSafeMediaURL(directURL); err != nil {
				lastErr = err
				continue
			}
			return &Track{
				ID:          trackIDFromKey("ext:" + src + ":" + song.ID),
				Title:       song.Name,
				Artist:      song.Singer,
				Query:       trimmed,
				Source:      "external_http:" + src,
				SourceID:    song.ID,
				DirectURL:   directURL,
				DurationSec: song.IntervalSec,
				TempFile:    false,
			}, nil
		}
	}
	if lastErr == nil {
		return nil, fmt.Errorf("external_http returned no playable track for %q", trimmed)
	}
	return nil, lastErr
}

func (p *ExternalHTTPProvider) Related(_ context.Context, _ *Track, _ int) ([]string, error) {
	return nil, nil
}

type externalSongItem struct {
	ID          string
	Name        string
	Singer      string
	IntervalSec int
}

func (p *ExternalHTTPProvider) search(ctx context.Context, base, source, keyword string) (*externalSongItem, error) {
	endpoint := fmt.Sprintf("%s/api/music/search?keyword=%s&source=%s&page=1&limit=5",
		base, url.QueryEscape(keyword), url.QueryEscape(source))
	body, err := p.doGET(ctx, endpoint)
	if err != nil {
		return nil, err
	}

	var resp struct {
		Data struct {
			List []struct {
				ID       any    `json:"id"`
				SongMid  string `json:"songmid"`
				Name     string `json:"name"`
				Singer   string `json:"singer"`
				Interval int    `json:"interval"`
			} `json:"list"`
		} `json:"data"`
		List []struct {
			ID       any    `json:"id"`
			SongMid  string `json:"songmid"`
			Name     string `json:"name"`
			Singer   string `json:"singer"`
			Interval int    `json:"interval"`
		} `json:"list"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parse external search json: %w", err)
	}
	items := resp.Data.List
	if len(items) == 0 {
		items = resp.List
	}
	for _, item := range items {
		id := item.SongMid
		if id == "" && item.ID != nil {
			id = fmt.Sprintf("%v", item.ID)
		}
		if strings.TrimSpace(id) == "" {
			continue
		}
		return &externalSongItem{
			ID:          strings.TrimSpace(id),
			Name:        strings.TrimSpace(item.Name),
			Singer:      strings.TrimSpace(item.Singer),
			IntervalSec: item.Interval,
		}, nil
	}
	return nil, fmt.Errorf("external search %s returned empty list", source)
}

func (p *ExternalHTTPProvider) resolveURL(ctx context.Context, base, source, songID, quality string) (string, error) {
	endpoint := fmt.Sprintf("%s/api/music/url?source=%s&songId=%s&quality=%s",
		base, url.QueryEscape(source), url.QueryEscape(songID), url.QueryEscape(quality))
	body, err := p.doGET(ctx, endpoint)
	if err != nil {
		return "", err
	}
	var resp struct {
		URL  string `json:"url"`
		Data any    `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", fmt.Errorf("parse external url json: %w", err)
	}
	if strings.HasPrefix(resp.URL, "http") {
		return strings.TrimSpace(resp.URL), nil
	}
	switch v := resp.Data.(type) {
	case string:
		if strings.HasPrefix(v, "http") {
			return strings.TrimSpace(v), nil
		}
	case map[string]any:
		if raw, ok := v["url"].(string); ok && strings.HasPrefix(raw, "http") {
			return strings.TrimSpace(raw), nil
		}
	}
	return "", fmt.Errorf("external url missing playable link")
}

func (p *ExternalHTTPProvider) doGET(ctx context.Context, endpoint string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if token := strings.TrimSpace(p.cfg.Token); token != "" {
		req.Header.Set("x-user-token", token)
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("external_http status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 2<<20))
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
