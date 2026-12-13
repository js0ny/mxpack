package pack

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/js0ny/mxpack/internal/imageinfo"
)

const (
	EventTypeStable = "m.room.image_pack"
	EventTypeLegacy = "im.ponies.room_emotes"

	ManifestFilename = "pack.toml"

	// Matrix PDU hard limit is 65536 bytes including envelope fields.
	PDUWarnBytes  = 52 * 1024
	PDUErrorBytes = 60 * 1024

	// PlaceholderMXC is used when estimating event size before media upload.
	PlaceholderMXC = "mxc://homeserver.example.com/0123456789abcdef0123456789abcdef"
)

// ShortcodeRegexp matches the Matrix v1.19 shortcode grammar: [a-zA-Z0-9-_]+
var ShortcodeRegexp = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// ValidUsageValues enumerates permitted Matrix image pack usage values.
var ValidUsageValues = map[string]struct{}{
	"sticker":  {},
	"emoticon": {},
}

// TargetEventTypes returns the Matrix state event types written for a schema mode.
func TargetEventTypes(schema string) ([]string, error) {
	switch schema {
	case "legacy":
		return []string{EventTypeLegacy}, nil
	case "stable":
		return []string{EventTypeStable}, nil
	case "both":
		return []string{EventTypeStable, EventTypeLegacy}, nil
	default:
		return nil, fmt.Errorf("invalid schema %q (must be \"legacy\", \"stable\", or \"both\")", schema)
	}
}

// RetiredEventTypes returns the state event types that should be pruned when
// migrating away from the other schema mode.
func RetiredEventTypes(schema string) []string {
	switch schema {
	case "legacy":
		return []string{EventTypeStable}
	case "stable":
		return []string{EventTypeLegacy}
	default:
		return nil
	}
}

// EventContent matches Matrix v1.19 m.room.image_pack and MSC2545 im.ponies.room_emotes.
type EventContent struct {
	Pack   *PackMeta             `json:"pack,omitempty"`
	Images map[string]ImageEntry `json:"images"`
}

// PackMeta describes pack-level metadata.
type PackMeta struct {
	DisplayName string   `json:"display_name,omitempty"`
	AvatarURL   string   `json:"avatar_url,omitempty"`
	Usage       []string `json:"usage,omitempty"`
	Attribution string   `json:"attribution,omitempty"`
}

// ImageEntry describes a single image inside an image pack.
type ImageEntry struct {
	URL   string     `json:"url"`
	Body  string     `json:"body,omitempty"`
	Info  *ImageInfo `json:"info,omitempty"`
	Usage []string   `json:"usage,omitempty"`
}

// ImageInfo contains image metadata inside a Matrix image pack entry.
type ImageInfo struct {
	MIMEType string `json:"mimetype,omitempty"`
	Width    int    `json:"w,omitempty"`
	Height   int    `json:"h,omitempty"`
	Size     int64  `json:"size,omitempty"`
}

// IsEmptyContent reports whether raw JSON represents an empty/deleted Matrix state event.
func IsEmptyContent(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return true
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return false
	}
	return len(obj) == 0
}

// NormalizeUsage deduplicates and sorts usage values for canonical comparison.
func NormalizeUsage(u []string) []string {
	if len(u) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(u))
	out := make([]string, 0, len(u))
	for _, v := range u {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// CanonicalizeEventContent returns a normalized copy suitable for semantic diffing.
func CanonicalizeEventContent(c EventContent) EventContent {
	var meta *PackMeta
	if c.Pack != nil {
		m := PackMeta{
			DisplayName: c.Pack.DisplayName,
			AvatarURL:   c.Pack.AvatarURL,
			Usage:       NormalizeUsage(c.Pack.Usage),
			Attribution: c.Pack.Attribution,
		}
		if m.DisplayName != "" || m.AvatarURL != "" || len(m.Usage) > 0 || m.Attribution != "" {
			meta = &m
		}
	}

	images := make(map[string]ImageEntry, len(c.Images))
	for sc, img := range c.Images {
		var info *ImageInfo
		if img.Info != nil && (img.Info.MIMEType != "" || img.Info.Width != 0 || img.Info.Height != 0 || img.Info.Size != 0) {
			cp := *img.Info
			info = &cp
		}
		images[sc] = ImageEntry{
			URL:   img.URL,
			Body:  img.Body,
			Info:  info,
			Usage: NormalizeUsage(img.Usage),
		}
	}

	return EventContent{
		Pack:   meta,
		Images: images,
	}
}

// EqualEventContent compares two Matrix image pack event payloads semantically.
func EqualEventContent(a, b EventContent) bool {
	return reflect.DeepEqual(CanonicalizeEventContent(a), CanonicalizeEventContent(b))
}

// EstimateEventSize serializes an EventContent and returns its UTF-8 JSON byte length.
func EstimateEventSize(c EventContent) (int, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return 0, err
	}
	return len(data), nil
}

// Manifest represents a pack.toml file.
type Manifest struct {
	StateKey    *string                      `toml:"state_key"`
	DisplayName string                       `toml:"display_name"`
	Attribution string                       `toml:"attribution"`
	Usage       []string                     `toml:"usage"`
	Avatar      string                       `toml:"avatar"`
	Exclude     []string                     `toml:"exclude"`
	Images      map[string]ManifestImageSpec `toml:"images"`
}

// ManifestImageSpec overrides properties for a single image in pack.toml.
type ManifestImageSpec struct {
	File  string   `toml:"file"`
	Body  string   `toml:"body"`
	Usage []string `toml:"usage"`
}

// Asset represents a local image file belonging to a pack.
type Asset struct {
	Shortcode string
	RelPath   string // Relative to pack directory
	AbsPath   string
	Body      string
	Usage     []string
	Explicit  bool // Declared under [images.*]
	Info      imageinfo.Info
	InfoErr   error
}

// AvatarAsset represents a resolved pack avatar (either referencing a shortcode or an image file).
type AvatarAsset struct {
	Ref       string // Original value from pack.toml
	Shortcode string // Non-empty when referencing a pack image shortcode
	RelPath   string // Non-empty when referencing a standalone file
	AbsPath   string
	Info      imageinfo.Info
	InfoErr   error
}

// LoadedPack holds the parsed and scanned state of a pack directory.
type LoadedPack struct {
	Slug         string // Directory name
	Dir          string // Absolute directory path
	ManifestPath string
	StateKey     string
	DisplayName  string
	Attribution  string
	Usage        []string
	Avatar       *AvatarAsset
	Assets       []Asset // Sorted by Shortcode
	Undecoded    []string
	ManifestErr  error
	ScanErrors   []PackError
}

// PackError records a non-fatal per-pack discovery or structure error for aggregation.
type PackError struct {
	Field   string
	Message string
}

// LoadPack reads pack.toml and discovers all image assets inside dir.
func LoadPack(dir string, defaultUsage []string) *LoadedPack {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = dir
	}
	slug := filepath.Base(absDir)
	manifestPath := filepath.Join(absDir, ManifestFilename)

	lp := &LoadedPack{
		Slug:         slug,
		Dir:          absDir,
		ManifestPath: manifestPath,
		StateKey:     slug,
	}

	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		lp.ManifestErr = fmt.Errorf("read %s: %w", manifestPath, err)
		return lp
	}

	var m Manifest
	md, err := toml.Decode(string(raw), &m)
	if err != nil {
		lp.ManifestErr = fmt.Errorf("parse %s: %w", manifestPath, err)
		return lp
	}
	for _, k := range md.Undecoded() {
		lp.Undecoded = append(lp.Undecoded, k.String())
	}

	if m.StateKey != nil {
		lp.StateKey = *m.StateKey
	}
	lp.DisplayName = strings.TrimSpace(m.DisplayName)
	lp.Attribution = strings.TrimSpace(m.Attribution)
	if md.IsDefined("usage") {
		lp.Usage = append([]string(nil), m.Usage...)
	} else {
		lp.Usage = append([]string(nil), defaultUsage...)
	}

	// Track explicitly declared images first.
	explicitFiles := make(map[string]string) // normalized relpath -> shortcode
	byShortcode := make(map[string]Asset)

	explicitKeys := make([]string, 0, len(m.Images))
	for sc := range m.Images {
		explicitKeys = append(explicitKeys, sc)
	}
	sort.Strings(explicitKeys)

	for _, sc := range explicitKeys {
		spec := m.Images[sc]
		rel := strings.TrimSpace(spec.File)
		if rel == "" {
			lp.ScanErrors = append(lp.ScanErrors, PackError{
				Field:   fmt.Sprintf("images.%s.file", sc),
				Message: "file path is required",
			})
			continue
		}
		absPath, cleanRel, ok := safeJoin(absDir, rel)
		if !ok {
			lp.ScanErrors = append(lp.ScanErrors, PackError{
				Field:   fmt.Sprintf("images.%s.file", sc),
				Message: fmt.Sprintf("file path %q escapes pack directory", rel),
			})
			continue
		}
		explicitFiles[cleanRel] = sc
		info, infoErr := imageinfo.InspectFile(absPath)
		byShortcode[sc] = Asset{
			Shortcode: sc,
			RelPath:   cleanRel,
			AbsPath:   absPath,
			Body:      spec.Body,
			Usage:     append([]string(nil), spec.Usage...),
			Explicit:  true,
			Info:      info,
			InfoErr:   infoErr,
		}
	}

	// Auto-discover direct child image files in the pack directory.
	entries, err := os.ReadDir(absDir)
	if err != nil {
		lp.ScanErrors = append(lp.ScanErrors, PackError{
			Field:   "",
			Message: fmt.Sprintf("read pack directory: %v", err),
		})
	} else {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if name == ManifestFilename || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				continue
			}
			if !imageinfo.IsSupportedExt(filepath.Ext(name)) {
				continue
			}
			if matchesAnyExclude(name, m.Exclude) {
				continue
			}
			cleanRel := filepath.ToSlash(filepath.Clean(name))
			if _, mapped := explicitFiles[cleanRel]; mapped {
				continue
			}
			sc := strings.TrimSuffix(name, filepath.Ext(name))
			if existing, dup := byShortcode[sc]; dup {
				lp.ScanErrors = append(lp.ScanErrors, PackError{
					Field:   fmt.Sprintf("images.%s", sc),
					Message: fmt.Sprintf("duplicate shortcode %q from %q and %q", sc, existing.RelPath, cleanRel),
				})
				continue
			}
			absPath := filepath.Join(absDir, name)
			info, infoErr := imageinfo.InspectFile(absPath)
			byShortcode[sc] = Asset{
				Shortcode: sc,
				RelPath:   cleanRel,
				AbsPath:   absPath,
				Explicit:  false,
				Info:      info,
				InfoErr:   infoErr,
			}
		}
	}

	// Sort assets deterministically by shortcode.
	shortcodes := make([]string, 0, len(byShortcode))
	for sc := range byShortcode {
		shortcodes = append(shortcodes, sc)
	}
	sort.Strings(shortcodes)
	for _, sc := range shortcodes {
		lp.Assets = append(lp.Assets, byShortcode[sc])
	}

	// Resolve optional avatar.
	if avatarRef := strings.TrimSpace(m.Avatar); avatarRef != "" {
		if _, ok := byShortcode[avatarRef]; ok {
			lp.Avatar = &AvatarAsset{
				Ref:       avatarRef,
				Shortcode: avatarRef,
			}
		} else {
			absPath, cleanRel, ok := safeJoin(absDir, avatarRef)
			if !ok {
				lp.ScanErrors = append(lp.ScanErrors, PackError{
					Field:   "avatar",
					Message: fmt.Sprintf("avatar path %q escapes pack directory", avatarRef),
				})
			} else {
				info, infoErr := imageinfo.InspectFile(absPath)
				lp.Avatar = &AvatarAsset{
					Ref:     avatarRef,
					RelPath: cleanRel,
					AbsPath: absPath,
					Info:    info,
					InfoErr: infoErr,
				}
			}
		}
	}

	return lp
}

// DiscoverPacks loads packs from packsDir, optionally filtered by whitelist slugs.
func DiscoverPacks(packsDir string, whitelist []string, defaultUsage []string) ([]*LoadedPack, error) {
	if len(whitelist) > 0 {
		packs := make([]*LoadedPack, 0, len(whitelist))
		for _, slug := range whitelist {
			pDir := filepath.Join(packsDir, slug)
			packs = append(packs, LoadPack(pDir, defaultUsage))
		}
		return packs, nil
	}

	entries, err := os.ReadDir(packsDir)
	if err != nil {
		return nil, fmt.Errorf("read packs directory %s: %w", packsDir, err)
	}

	var dirs []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		// Only treat subdirectories containing pack.toml as packs.
		if _, err := os.Stat(filepath.Join(packsDir, name, ManifestFilename)); err == nil {
			dirs = append(dirs, name)
		}
	}
	sort.Strings(dirs)

	packs := make([]*LoadedPack, 0, len(dirs))
	for _, name := range dirs {
		packs = append(packs, LoadPack(filepath.Join(packsDir, name), defaultUsage))
	}
	return packs, nil
}

// BuildEventContent builds the Matrix Image Pack EventContent for a LoadedPack.
// resolveMXC maps an image SHA256 to its mxc:// URI (or a placeholder when estimating).
func (lp *LoadedPack) BuildEventContent(resolveMXC func(sha256 string) string) EventContent {
	images := make(map[string]ImageEntry, len(lp.Assets))
	urlByShortcode := make(map[string]string, len(lp.Assets))

	for _, asset := range lp.Assets {
		mxc := resolveMXC(asset.Info.SHA256)
		urlByShortcode[asset.Shortcode] = mxc
		entry := ImageEntry{
			URL:   mxc,
			Body:  asset.Body,
			Usage: NormalizeUsage(asset.Usage),
		}
		if asset.Info.MIMEType != "" || asset.Info.Width > 0 || asset.Info.Height > 0 || asset.Info.Size > 0 {
			entry.Info = &ImageInfo{
				MIMEType: asset.Info.MIMEType,
				Width:    asset.Info.Width,
				Height:   asset.Info.Height,
				Size:     asset.Info.Size,
			}
		}
		images[asset.Shortcode] = entry
	}

	meta := PackMeta{
		DisplayName: lp.DisplayName,
		Attribution: lp.Attribution,
		Usage:       NormalizeUsage(lp.Usage),
	}
	if lp.Avatar != nil {
		if lp.Avatar.Shortcode != "" {
			meta.AvatarURL = urlByShortcode[lp.Avatar.Shortcode]
		} else {
			meta.AvatarURL = resolveMXC(lp.Avatar.Info.SHA256)
		}
	}

	var metaPtr *PackMeta
	if meta.DisplayName != "" || meta.AvatarURL != "" || len(meta.Usage) > 0 || meta.Attribution != "" {
		metaPtr = &meta
	}

	return EventContent{
		Pack:   metaPtr,
		Images: images,
	}
}

func safeJoin(baseDir, rel string) (string, string, bool) {
	if filepath.IsAbs(rel) {
		return "", "", false
	}
	cleaned := filepath.Clean(rel)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", "", false
	}
	abs := filepath.Join(baseDir, cleaned)
	relCheck, err := filepath.Rel(baseDir, abs)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", "", false
	}
	return abs, filepath.ToSlash(relCheck), true
}

func matchesAnyExclude(name string, patterns []string) bool {
	for _, pat := range patterns {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		if ok, err := filepath.Match(pat, name); err == nil && ok {
			return true
		}
		// Support simple prefix/** matching for top-level entries.
		if strings.HasSuffix(pat, "/**") {
			prefix := strings.TrimSuffix(pat, "/**")
			if name == prefix || strings.HasPrefix(name, prefix+"/") {
				return true
			}
		}
	}
	return false
}
