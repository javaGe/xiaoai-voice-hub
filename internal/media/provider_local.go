package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var supportedLocalExts = map[string]bool{
	".mp3":  true,
	".m4a":  true,
	".aac":  true,
	".flac": true,
	".wav":  true,
	".ogg":  true,
}

type LocalProvider struct {
	dirs []string
}

func NewLocalProvider(dirs []string) *LocalProvider {
	clean := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	return &LocalProvider{dirs: clean}
}

func (p *LocalProvider) Name() string { return "local" }

func (p *LocalProvider) Resolve(ctx context.Context, query string) (*Track, error) {
	if len(p.dirs) == 0 {
		return nil, fmt.Errorf("no local music directories configured")
	}
	tokens := tokenizeQuery(query)
	if len(tokens) == 0 {
		return nil, fmt.Errorf("empty query")
	}

	type candidate struct {
		path  string
		title string
		score int
		size  int64
	}
	var best *candidate

	for _, root := range p.dirs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || ctx.Err() != nil || entry.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(entry.Name()))
			if !supportedLocalExts[ext] {
				return nil
			}
			base := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
			haystack := strings.ToLower(path)
			score := 0
			for _, tok := range tokens {
				if strings.Contains(strings.ToLower(base), tok) {
					score += 3
				} else if strings.Contains(haystack, tok) {
					score += 1
				} else {
					return nil
				}
			}
			info, err := entry.Info()
			if err != nil {
				return nil
			}
			if best == nil || score > best.score {
				best = &candidate{
					path:  path,
					title: base,
					score: score,
					size:  info.Size(),
				}
			}
			return nil
		})
	}

	if best == nil {
		return nil, fmt.Errorf("no local track matched %q", query)
	}

	sum := sha256.Sum256([]byte("local:" + best.path))
	return &Track{
		ID:        hex.EncodeToString(sum[:12]),
		Title:     best.title,
		Query:     query,
		Source:    "local",
		SourceID:  best.path,
		LocalPath: best.path,
		FileSize:  best.size,
		TempFile:  false,
	}, nil
}

func (p *LocalProvider) Related(ctx context.Context, track *Track, limit int) ([]string, error) {
	if len(p.dirs) == 0 || limit <= 0 {
		return nil, nil
	}
	searchRoots := p.dirs
	if track != nil && track.Source == "local" && track.LocalPath != "" {
		parentDir := filepath.Dir(track.LocalPath)
		searchRoots = append([]string{parentDir}, p.dirs...)
	}

	seen := make(map[string]bool)
	if track != nil && track.LocalPath != "" {
		seen[filepath.Clean(track.LocalPath)] = true
	}

	var results []string
	for _, root := range searchRoots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(entry.Name()))
			if supportedLocalExts[ext] {
				names = append(names, entry.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			if ctx.Err() != nil {
				return results, ctx.Err()
			}
			full := filepath.Clean(filepath.Join(root, name))
			if seen[full] {
				continue
			}
			seen[full] = true
			results = append(results, strings.TrimSuffix(name, filepath.Ext(name)))
			if len(results) >= limit {
				return results, nil
			}
		}
	}
	return results, nil
}

func tokenizeQuery(query string) []string {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		trimmed := strings.Trim(f, `"'.,!?，。！？《》【】()（）`)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
