package media

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type RollingCache struct {
	dir             string
	maxBytes        int64
	deleteAfterPlay bool

	mu        sync.Mutex
	protected map[string]int
}

func NewRollingCache(dir string, maxMB int, deleteAfterPlay bool) *RollingCache {
	if strings.TrimSpace(dir) == "" {
		dir = "./data/media_cache"
	}
	var maxBytes int64
	if maxMB > 0 {
		maxBytes = int64(maxMB) * 1024 * 1024
	}
	return &RollingCache{
		dir:             dir,
		maxBytes:        maxBytes,
		deleteAfterPlay: deleteAfterPlay,
		protected:       make(map[string]int),
	}
}

func (c *RollingCache) Dir() string {
	return c.dir
}

func (c *RollingCache) EnsureDir() error {
	return os.MkdirAll(c.dir, 0o755)
}

// CleanupOnStartup removes orphaned temp files from interrupted downloads and,
// when delete_after_play is enabled, removes stale cached files left by prior runs.
func (c *RollingCache) CleanupOnStartup() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		fullPath := filepath.Clean(filepath.Join(c.dir, name))
		if strings.HasPrefix(name, ".tmp-") || c.deleteAfterPlay {
			c.mu.Lock()
			protected := c.isProtectedLocked(fullPath)
			c.mu.Unlock()
			if !protected {
				_ = os.Remove(fullPath)
			}
		}
	}
	c.EnforceLimit()
}

func (c *RollingCache) PathForKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(c.dir, hex.EncodeToString(sum[:16])+".mp3")
}

func (c *RollingCache) Protect(path string) {
	clean := filepath.Clean(path)
	if clean == "." || clean == "" {
		return
	}
	c.mu.Lock()
	c.protected[clean]++
	c.mu.Unlock()
}

func (c *RollingCache) Unprotect(path string) {
	clean := filepath.Clean(path)
	if clean == "." || clean == "" {
		return
	}
	c.mu.Lock()
	if cnt := c.protected[clean]; cnt <= 1 {
		delete(c.protected, clean)
	} else {
		c.protected[clean] = cnt - 1
	}
	c.mu.Unlock()
}

func (c *RollingCache) isProtectedLocked(cleanPath string) bool {
	return c.protected[cleanPath] > 0
}

func (c *RollingCache) isInsideCacheDir(path string) bool {
	absDir, err1 := filepath.Abs(c.dir)
	absPath, err2 := filepath.Abs(path)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absDir, absPath)
	if err != nil {
		return false
	}
	return rel != "." && !strings.HasPrefix(rel, "..")
}

func (c *RollingCache) Touch(path string) {
	now := time.Now()
	_ = os.Chtimes(path, now, now)
}

func (c *RollingCache) OnTrackFinished(track *Track) {
	if track == nil || track.LocalPath == "" {
		return
	}
	if !track.TempFile || !c.isInsideCacheDir(track.LocalPath) {
		return
	}
	clean := filepath.Clean(track.LocalPath)
	c.mu.Lock()
	protected := c.isProtectedLocked(clean)
	c.mu.Unlock()

	if c.deleteAfterPlay && !protected {
		_ = os.Remove(clean)
	}
	c.EnforceLimit()
}

func (c *RollingCache) EnforceLimit() {
	if c.maxBytes <= 0 {
		return
	}
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}

	type fileMeta struct {
		path    string
		size    int64
		modTime time.Time
	}
	var files []fileMeta
	var total int64

	c.mu.Lock()
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		fullPath := filepath.Clean(filepath.Join(c.dir, entry.Name()))
		total += info.Size()
		if !c.isProtectedLocked(fullPath) {
			files = append(files, fileMeta{
				path:    fullPath,
				size:    info.Size(),
				modTime: info.ModTime(),
			})
		}
	}
	c.mu.Unlock()

	if total <= c.maxBytes {
		return
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.Before(files[j].modTime)
	})

	for _, item := range files {
		if total <= c.maxBytes {
			break
		}
		if err := os.Remove(item.path); err == nil {
			total -= item.size
		}
	}
}
