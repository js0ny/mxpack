package validate

import (
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/js0ny/mxpack/internal/config"
	"github.com/js0ny/mxpack/internal/imageinfo"
	"github.com/js0ny/mxpack/internal/pack"
)

// Severity classifies a validation finding.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Issue describes a single validation finding with its file and field location.
type Issue struct {
	Severity Severity `json:"severity"`
	Path     string   `json:"path"`
	Field    string   `json:"field,omitempty"`
	Message  string   `json:"message"`
}

// RoomPacks associates a resolved room with its loaded packs.
type RoomPacks struct {
	Room  config.ResolvedRoom
	Packs []*pack.LoadedPack
}

// Result contains the full outcome of validating a repository.
type Result struct {
	Issues []Issue     `json:"issues"`
	Rooms  []RoomPacks `json:"-"`
}

// HasErrors reports whether any error-severity issue was found.
func (r *Result) HasErrors() bool {
	for _, iss := range r.Issues {
		if iss.Severity == SeverityError {
			return true
		}
	}
	return false
}

// ErrorCount returns the number of error-severity issues.
func (r *Result) ErrorCount() int {
	n := 0
	for _, iss := range r.Issues {
		if iss.Severity == SeverityError {
			n++
		}
	}
	return n
}

// WarningCount returns the number of warning-severity issues.
func (r *Result) WarningCount() int {
	n := 0
	for _, iss := range r.Issues {
		if iss.Severity == SeverityWarning {
			n++
		}
	}
	return n
}

// Repository validates the repository config and all referenced rooms and packs,
// collecting all independently detectable errors in a single pass.
func Repository(cfg *config.RepoConfig) *Result {
	res := &Result{}
	addErr := func(path, field, format string, args ...any) {
		res.Issues = append(res.Issues, Issue{
			Severity: SeverityError,
			Path:     path,
			Field:    field,
			Message:  fmt.Sprintf(format, args...),
		})
	}
	addWarn := func(path, field, format string, args ...any) {
		res.Issues = append(res.Issues, Issue{
			Severity: SeverityWarning,
			Path:     path,
			Field:    field,
			Message:  fmt.Sprintf(format, args...),
		})
	}

	cfgPath := cfg.ConfigPath

	// Check unknown TOML keys in mxpack.toml (including accidental plaintext access_token).
	for _, key := range cfg.Undecoded {
		if key == "matrix.access_token" || strings.HasSuffix(key, ".access_token") || key == "access_token" {
			addErr(cfgPath, key, "plaintext access tokens are not allowed in config files; use access_token_file or MXPACK_ACCESS_TOKEN")
		} else {
			addErr(cfgPath, key, "unknown configuration key")
		}
	}

	if cfg.Version != 1 {
		addErr(cfgPath, "version", "must be 1 (got %d)", cfg.Version)
	}

	if hs := strings.TrimSpace(cfg.Matrix.Homeserver); hs != "" {
		if err := ValidateHomeserverURL(hs); err != nil {
			addErr(cfgPath, "matrix.homeserver", "%v", err)
		}
	}

	if s := strings.TrimSpace(cfg.Defaults.Schema); s != "" {
		if _, err := pack.TargetEventTypes(s); err != nil {
			addErr(cfgPath, "defaults.schema", "%v", err)
		}
	}

	validateUsageSlice(cfg.Defaults.Usage, cfgPath, "defaults.usage", addErr)

	if len(cfg.Rooms) == 0 {
		addErr(cfgPath, "rooms", "at least one room must be configured")
	}

	seenRoomIDs := make(map[string]int)
	seenRoomNames := make(map[string]int)
	resolvedRooms := cfg.ResolveRooms()

	for i, room := range resolvedRooms {
		roomField := fmt.Sprintf("rooms[%d]", i)
		roomValid := true

		if room.ID == "" {
			addErr(cfgPath, roomField+".id", "room id is required")
			roomValid = false
		} else if !isValidRoomID(room.ID) {
			addErr(cfgPath, roomField+".id", "invalid Matrix room ID %q (must start with '!' and contain no whitespace)", room.ID)
		} else if prev, dup := seenRoomIDs[room.ID]; dup {
			addErr(cfgPath, roomField+".id", "duplicate room id %q (already defined at rooms[%d])", room.ID, prev)
		} else {
			seenRoomIDs[room.ID] = i
		}

		if prev, dup := seenRoomNames[room.Name]; dup {
			addErr(cfgPath, roomField+".name", "duplicate room name %q (already defined at rooms[%d])", room.Name, prev)
		} else {
			seenRoomNames[room.Name] = i
		}

		if _, err := pack.TargetEventTypes(room.Schema); err != nil {
			addErr(cfgPath, roomField+".schema", "%v", err)
		}

		// Verify packs_dir exists and is a directory.
		st, err := os.Stat(room.PacksDir)
		if err != nil {
			addErr(cfgPath, roomField+".packs_dir", "cannot access %q: %v", room.PacksDir, err)
			continue
		}
		if !st.IsDir() {
			addErr(cfgPath, roomField+".packs_dir", "%q is not a directory", room.PacksDir)
			continue
		}

		// Validate whitelist pack slugs against path traversal.
		validWhitelist := make([]string, 0, len(room.Packs))
		for j, slug := range room.Packs {
			if slug == "" || slug == "." || slug == ".." || strings.ContainsAny(slug, `/\`) {
				addErr(cfgPath, fmt.Sprintf("%s.packs[%d]", roomField, j), "invalid pack slug %q (must be a direct subdirectory name)", slug)
				continue
			}
			validWhitelist = append(validWhitelist, slug)
		}
		if len(room.Packs) > 0 && len(validWhitelist) == 0 {
			continue
		}

		loadedPacks, err := pack.DiscoverPacks(room.PacksDir, validWhitelist, cfg.EffectiveUsage())
		if err != nil {
			addErr(cfgPath, roomField+".packs_dir", "%v", err)
			continue
		}

		if len(loadedPacks) == 0 {
			addWarn(cfgPath, roomField+".packs_dir", "no packs found in %q", room.PacksDir)
		}

		seenStateKeys := make(map[string]string) // state_key -> pack dir
		for _, lp := range loadedPacks {
			validatePack(lp, addErr, addWarn)
			if lp.ManifestErr == nil {
				if prevDir, dup := seenStateKeys[lp.StateKey]; dup {
					addErr(lp.ManifestPath, "state_key", "duplicate state_key %q in room %q (conflicts with %s)", lp.StateKey, room.Name, prevDir)
				} else {
					seenStateKeys[lp.StateKey] = lp.Dir
				}
			}
		}

		if roomValid {
			res.Rooms = append(res.Rooms, RoomPacks{
				Room:  room,
				Packs: loadedPacks,
			})
		}
	}

	// Deterministic ordering of issues.
	sort.SliceStable(res.Issues, func(i, j int) bool {
		if res.Issues[i].Path != res.Issues[j].Path {
			return res.Issues[i].Path < res.Issues[j].Path
		}
		if res.Issues[i].Field != res.Issues[j].Field {
			return res.Issues[i].Field < res.Issues[j].Field
		}
		return res.Issues[i].Message < res.Issues[j].Message
	})

	return res
}

// isValidRoomID accepts both legacy room IDs (!opaque:server) and
// Matrix room v12+ hash room IDs (!hash without a server suffix).
func isValidRoomID(id string) bool {
	if len(id) < 2 || !strings.HasPrefix(id, "!") {
		return false
	}
	return !strings.ContainsAny(id, " \t\r\n/")
}

// ValidateHomeserverURL checks that a homeserver URL uses http or https and has a host.
func ValidateHomeserverURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("homeserver URL %q must use http or https scheme", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("homeserver URL %q is missing host", raw)
	}
	return nil
}

// ValidateShortcode checks the Matrix v1.19 shortcode grammar.
func ValidateShortcode(sc string) error {
	if sc == "" {
		return fmt.Errorf("shortcode cannot be empty")
	}
	if len(sc) > 100 {
		return fmt.Errorf("shortcode %q exceeds 100-byte limit (%d bytes)", sc, len(sc))
	}
	if !pack.ShortcodeRegexp.MatchString(sc) {
		return fmt.Errorf("shortcode %q must match ^[a-zA-Z0-9_-]+$", sc)
	}
	return nil
}

func validateUsageSlice(u []string, path, field string, addErr func(string, string, string, ...any)) {
	for i, val := range u {
		if _, ok := pack.ValidUsageValues[val]; !ok {
			addErr(path, fmt.Sprintf("%s[%d]", field, i), "invalid usage %q (allowed: \"sticker\", \"emoticon\")", val)
		}
	}
}

func validatePack(
	lp *pack.LoadedPack,
	addErr func(string, string, string, ...any),
	addWarn func(string, string, string, ...any),
) {
	if lp.ManifestErr != nil {
		addErr(lp.ManifestPath, "", "%v", lp.ManifestErr)
		return
	}

	for _, key := range lp.Undecoded {
		addErr(lp.ManifestPath, key, "unknown field in pack.toml")
	}

	validateUsageSlice(lp.Usage, lp.ManifestPath, "usage", addErr)

	for _, se := range lp.ScanErrors {
		addErr(lp.ManifestPath, se.Field, "%s", se.Message)
	}

	if len(lp.Assets) == 0 {
		addWarn(lp.ManifestPath, "images", "pack %q contains no images", lp.Slug)
	}

	for _, asset := range lp.Assets {
		field := fmt.Sprintf("images.%s", asset.Shortcode)
		if err := ValidateShortcode(asset.Shortcode); err != nil {
			addErr(lp.ManifestPath, field, "%v", err)
		}
		validateUsageSlice(asset.Usage, lp.ManifestPath, field+".usage", addErr)

		if asset.InfoErr != nil {
			addErr(asset.AbsPath, field, "%v", asset.InfoErr)
		} else if !imageinfo.ExtensionMatchesMIME(asset.AbsPath, asset.Info.MIMEType) {
			addErr(asset.AbsPath, field, "file extension does not match detected image type %q", asset.Info.MIMEType)
		}
	}

	if lp.Avatar != nil && lp.Avatar.Shortcode == "" {
		if lp.Avatar.InfoErr != nil {
			addErr(lp.Avatar.AbsPath, "avatar", "%v", lp.Avatar.InfoErr)
		} else if !imageinfo.ExtensionMatchesMIME(lp.Avatar.AbsPath, lp.Avatar.Info.MIMEType) {
			addErr(lp.Avatar.AbsPath, "avatar", "avatar extension does not match detected image type %q", lp.Avatar.Info.MIMEType)
		}
	}

	// Estimate serialized event size against Matrix 64KB PDU budget.
	estimated := lp.BuildEventContent(func(string) string { return pack.PlaceholderMXC })
	size, err := pack.EstimateEventSize(estimated)
	if err != nil {
		addErr(lp.ManifestPath, "", "estimate event size: %v", err)
		return
	}
	if size > pack.PDUErrorBytes {
		addErr(lp.ManifestPath, "images", "estimated state event size (%d bytes) exceeds safe PDU budget (%d bytes); split into multiple packs", size, pack.PDUErrorBytes)
	} else if size > pack.PDUWarnBytes {
		addWarn(lp.ManifestPath, "images", "estimated state event size (%d bytes) is approaching Matrix 64KB PDU limit (warn threshold %d bytes)", size, pack.PDUWarnBytes)
	}
}
