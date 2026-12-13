package lockfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const CurrentVersion = 1

// Lockfile maps (homeserver, sha256) to uploaded Matrix media metadata.
type Lockfile struct {
	Version int                               `json:"version"`
	Media   map[string]map[string]MediaEntry  `json:"media"`
}

// MediaEntry stores metadata for an uploaded Matrix media blob.
type MediaEntry struct {
	MXCURL     string `json:"mxc_url"`
	MIMEType   string `json:"mimetype"`
	Width      int    `json:"w"`
	Height     int    `json:"h"`
	Size       int64  `json:"size"`
	UploadedAt string `json:"uploaded_at"`
}

// PrunedEntry identifies a lockfile record removed during pruning.
type PrunedEntry struct {
	Homeserver string `json:"homeserver"`
	SHA256     string `json:"sha256"`
	MXCURL     string `json:"mxc_url"`
}

// New returns an empty initialized Lockfile.
func New() *Lockfile {
	return &Lockfile{
		Version: CurrentVersion,
		Media:   make(map[string]map[string]MediaEntry),
	}
}

// Load reads a lockfile from disk. If the file does not exist, an empty lockfile is returned.
func Load(path string) (*Lockfile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return New(), nil
		}
		return nil, fmt.Errorf("read lockfile %s: %w", path, err)
	}

	var lf Lockfile
	if err := json.Unmarshal(data, &lf); err != nil {
		return nil, fmt.Errorf("parse lockfile %s: %w", path, err)
	}
	if lf.Version == 0 {
		lf.Version = CurrentVersion
	}
	if lf.Version != CurrentVersion {
		return nil, fmt.Errorf("unsupported lockfile version %d (expected %d)", lf.Version, CurrentVersion)
	}
	if lf.Media == nil {
		lf.Media = make(map[string]map[string]MediaEntry)
	}
	// Normalize homeserver keys.
	normalized := make(map[string]map[string]MediaEntry, len(lf.Media))
	for hs, entries := range lf.Media {
		key := normalizeHS(hs)
		if normalized[key] == nil {
			normalized[key] = make(map[string]MediaEntry, len(entries))
		}
		for sha, entry := range entries {
			normalized[key][sha] = entry
		}
	}
	lf.Media = normalized
	return &lf, nil
}

// Save writes the lockfile deterministically and atomically via temp file + rename.
func (l *Lockfile) Save(path string) error {
	if l.Version == 0 {
		l.Version = CurrentVersion
	}
	if l.Media == nil {
		l.Media = make(map[string]map[string]MediaEntry)
	}

	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal lockfile: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create lockfile directory %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".mxpack.lock-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp lockfile: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp lockfile: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp lockfile: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp lockfile: %w", err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("chmod temp lockfile: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace lockfile %s: %w", path, err)
	}
	cleanup = false
	return nil
}

// Lookup returns a cached media entry for (homeserver, sha256).
func (l *Lockfile) Lookup(homeserver, sha256 string) (MediaEntry, bool) {
	if l == nil || l.Media == nil {
		return MediaEntry{}, false
	}
	hsMap, ok := l.Media[normalizeHS(homeserver)]
	if !ok {
		return MediaEntry{}, false
	}
	entry, ok := hsMap[sha256]
	return entry, ok
}

// Set stores a media entry for (homeserver, sha256).
func (l *Lockfile) Set(homeserver, sha256 string, entry MediaEntry) {
	if l.Media == nil {
		l.Media = make(map[string]map[string]MediaEntry)
	}
	key := normalizeHS(homeserver)
	if l.Media[key] == nil {
		l.Media[key] = make(map[string]MediaEntry)
	}
	if entry.UploadedAt == "" {
		entry.UploadedAt = time.Now().UTC().Format(time.RFC3339)
	}
	l.Media[key][sha256] = entry
}

// Prune removes entries for the given homeserver whose sha256 is not present in usedHashes.
// If homeserver is empty, prunes across all homeservers using usedHashes.
func (l *Lockfile) Prune(homeserver string, usedHashes map[string]struct{}) []PrunedEntry {
	if l == nil || l.Media == nil {
		return nil
	}
	targetHS := normalizeHS(homeserver)
	var pruned []PrunedEntry

	for hs, entries := range l.Media {
		if targetHS != "" && hs != targetHS {
			continue
		}
		for sha, entry := range entries {
			if _, ok := usedHashes[sha]; !ok {
				pruned = append(pruned, PrunedEntry{
					Homeserver: hs,
					SHA256:     sha,
					MXCURL:     entry.MXCURL,
				})
				delete(entries, sha)
			}
		}
		if len(entries) == 0 {
			delete(l.Media, hs)
		}
	}

	sort.Slice(pruned, func(i, j int) bool {
		if pruned[i].Homeserver != pruned[j].Homeserver {
			return pruned[i].Homeserver < pruned[j].Homeserver
		}
		return pruned[i].SHA256 < pruned[j].SHA256
	})
	return pruned
}

func normalizeHS(hs string) string {
	return strings.TrimRight(strings.TrimSpace(hs), "/")
}
