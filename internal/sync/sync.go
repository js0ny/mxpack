package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/js0ny/mxpack/internal/config"
	"github.com/js0ny/mxpack/internal/imageinfo"
	"github.com/js0ny/mxpack/internal/lockfile"
	"github.com/js0ny/mxpack/internal/logging"
	"github.com/js0ny/mxpack/internal/matrix"
	"github.com/js0ny/mxpack/internal/pack"
	"github.com/js0ny/mxpack/internal/validate"
)

// ActionKind classifies a planned operation on a room state event.
type ActionKind string

const (
	ActionCreate    ActionKind = "create"
	ActionUpdate    ActionKind = "update"
	ActionDelete    ActionKind = "delete"
	ActionUnmanaged ActionKind = "unmanaged"
	ActionNoop      ActionKind = "noop"
)

// PendingUpload describes a local image file that must be uploaded to Matrix.
type PendingUpload struct {
	SHA256   string `json:"sha256"`
	Path     string `json:"path"`
	Filename string `json:"filename"`
	MIMEType string `json:"mimetype"`
	Width    int    `json:"w"`
	Height   int    `json:"h"`
	Size     int64  `json:"size"`
}

// PackChange describes the planned change to one (event_type, state_key) in a room.
type PackChange struct {
	EventType       string     `json:"event_type"`
	StateKey        string     `json:"state_key"`
	PackSlug        string     `json:"pack_slug,omitempty"`
	Action          ActionKind `json:"action"`
	Reason          string     `json:"reason,omitempty"`
	PackMetaChanged bool       `json:"pack_meta_changed,omitempty"`
	AddedImages     []string   `json:"added_images,omitempty"`
	UpdatedImages   []string   `json:"updated_images,omitempty"`
	RemovedImages   []string   `json:"removed_images,omitempty"`

	// Internal reference used during Apply.
	desiredPack *pack.LoadedPack
}

// RoomPlan holds all planned state changes for a single Matrix room.
type RoomPlan struct {
	RoomID   string       `json:"room_id"`
	RoomName string       `json:"room_name"`
	Schema   string       `json:"schema"`
	Prune    bool         `json:"prune"`
	Changes  []PackChange `json:"changes"`
}

// PlanResult is the output of Plan().
type PlanResult struct {
	Homeserver       string          `json:"homeserver"`
	Uploads          []PendingUpload `json:"uploads"`
	TotalUploadBytes int64           `json:"total_upload_bytes"`
	Rooms            []RoomPlan      `json:"rooms"`
}

// HasChanges reports whether applying this plan would upload any media or mutate any room state.
func (p *PlanResult) HasChanges() bool {
	if len(p.Uploads) > 0 {
		return true
	}
	for _, r := range p.Rooms {
		for _, ch := range r.Changes {
			if ch.Action == ActionCreate || ch.Action == ActionUpdate || ch.Action == ActionDelete {
				return true
			}
		}
	}
	return false
}

// PlanOptions configures Plan().
type PlanOptions struct {
	Config          *config.RepoConfig
	Homeserver      string
	Client          *matrix.Client
	Lock            *lockfile.Lockfile
	RoomFilter      string
	Prune           *bool
	ReuploadForeign bool
	Logger          *logging.Logger
}

// ApplyOptions configures Apply().
type ApplyOptions struct {
	PlanOptions
	LockfilePath string
	DryRun       bool
	PruneLock    bool
	Concurrency  int
}

// ApplyResult is the output of Apply().
type ApplyResult struct {
	Plan            *PlanResult            `json:"plan"`
	DryRun          bool                   `json:"dry_run"`
	UploadedMedia   int                    `json:"uploaded_media"`
	AppliedEvents   int                    `json:"applied_events"`
	DeletedEvents   int                    `json:"deleted_events"`
	PrunedLockItems []lockfile.PrunedEntry `json:"pruned_lock_items,omitempty"`
}

// PullOptions configures Pull().
type PullOptions struct {
	Config       *config.RepoConfig // Optional when bootstrapping with RoomID
	Homeserver   string
	Client       *matrix.Client
	Lock         *lockfile.Lockfile
	LockfilePath string
	RoomFilter   string
	RoomID       string // Direct room ID override / bootstrap
	PacksDir     string // Target packs directory when bootstrapping
	PreferSchema string // "stable" (default) or "legacy"
	Concurrency  int
	Logger       *logging.Logger
}

// PulledPackSummary summarizes one pack exported during Pull().
type PulledPackSummary struct {
	RoomID          string   `json:"room_id"`
	StateKey        string   `json:"state_key"`
	EventType       string   `json:"event_type"`
	Dir             string   `json:"dir"`
	Images          int      `json:"images"`
	DownloadedMedia int      `json:"downloaded_media"`
	Warnings        []string `json:"warnings,omitempty"`
}

// PullResult is the output of Pull().
type PullResult struct {
	Homeserver      string              `json:"homeserver"`
	Packs           []PulledPackSummary `json:"packs"`
	DownloadedMedia int                 `json:"downloaded_media"`
	CreatedConfig   string              `json:"created_config,omitempty"`
}

// Plan validates the repository, inspects remote room state, and computes the diff.
func Plan(ctx context.Context, opts PlanOptions) (*PlanResult, error) {
	if opts.Config == nil {
		return nil, errors.New("repository config is required")
	}
	if opts.Client == nil {
		return nil, errors.New("matrix client is required")
	}
	if opts.Lock == nil {
		opts.Lock = lockfile.New()
	}

	valRes := validate.Repository(opts.Config)
	if valRes.HasErrors() {
		return nil, fmt.Errorf("repository validation failed with %d error(s); run `mxpack validate` for details", valRes.ErrorCount())
	}

	selectedRooms, err := filterRooms(valRes.Rooms, opts.RoomFilter)
	if err != nil {
		return nil, err
	}

	hs := config.NormalizeHomeserver(opts.Homeserver)
	var localServerName string
	if opts.ReuploadForeign {
		userID, err := opts.Client.WhoAmI(ctx)
		if err != nil {
			return nil, fmt.Errorf("resolve homeserver name via whoami for --reupload-foreign: %w", err)
		}
		if _, server, ok := strings.Cut(userID, ":"); ok && server != "" {
			localServerName = server
		}
	}

	// Collect unique media assets across selected rooms and identify pending uploads.
	pendingBySHA := make(map[string]PendingUpload)
	considerAsset := func(absPath string, info imageinfo.Info) {
		if info.SHA256 == "" {
			return
		}
		if entry, ok := opts.Lock.Lookup(hs, info.SHA256); ok && entry.MXCURL != "" {
			if !opts.ReuploadForeign || localServerName == "" {
				return
			}
			if srv, _, err := matrix.ParseMXC(entry.MXCURL); err == nil && srv == localServerName {
				return
			}
		}
		if _, exists := pendingBySHA[info.SHA256]; !exists {
			pendingBySHA[info.SHA256] = PendingUpload{
				SHA256:   info.SHA256,
				Path:     absPath,
				Filename: filepath.Base(absPath),
				MIMEType: info.MIMEType,
				Width:    info.Width,
				Height:   info.Height,
				Size:     info.Size,
			}
		}
	}

	for _, rp := range selectedRooms {
		for _, lp := range rp.Packs {
			for _, a := range lp.Assets {
				considerAsset(a.AbsPath, a.Info)
			}
			if lp.Avatar != nil && lp.Avatar.Shortcode == "" {
				considerAsset(lp.Avatar.AbsPath, lp.Avatar.Info)
			}
		}
	}

	uploads := make([]PendingUpload, 0, len(pendingBySHA))
	var totalBytes int64
	for _, u := range pendingBySHA {
		uploads = append(uploads, u)
		totalBytes += u.Size
	}
	sort.Slice(uploads, func(i, j int) bool {
		if uploads[i].Path != uploads[j].Path {
			return uploads[i].Path < uploads[j].Path
		}
		return uploads[i].SHA256 < uploads[j].SHA256
	})

	resolveForPlan := func(sha string) string {
		if _, pending := pendingBySHA[sha]; pending {
			return "mxc://pending/" + sha
		}
		if entry, ok := opts.Lock.Lookup(hs, sha); ok && entry.MXCURL != "" {
			return entry.MXCURL
		}
		return "mxc://pending/" + sha
	}

	plan := &PlanResult{
		Homeserver:       hs,
		Uploads:          uploads,
		TotalUploadBytes: totalBytes,
	}

	for _, rp := range selectedRooms {
		prune := rp.Room.Prune
		if opts.Prune != nil {
			prune = *opts.Prune
		}

		if opts.Logger != nil {
			opts.Logger.Info("sync.plan", "fetching state for room %s (%s)", rp.Room.Name, rp.Room.ID)
		}
		events, err := opts.Client.GetRoomState(ctx, rp.Room.ID)
		if err != nil {
			return nil, fmt.Errorf("fetch room state for %s (%s): %w", rp.Room.Name, rp.Room.ID, err)
		}

		remotePacks := indexRemoteImagePacks(events)
		targetTypes, err := pack.TargetEventTypes(rp.Room.Schema)
		if err != nil {
			return nil, err
		}
		retiredTypes := pack.RetiredEventTypes(rp.Room.Schema)
		targetTypeSet := toSet(targetTypes)
		retiredTypeSet := toSet(retiredTypes)

		desiredByStateKey := make(map[string]*pack.LoadedPack, len(rp.Packs))
		var changes []PackChange

		for _, lp := range rp.Packs {
			desiredByStateKey[lp.StateKey] = lp
			desiredContent := lp.BuildEventContent(resolveForPlan)

			for _, evType := range targetTypes {
				key := remoteKey{eventType: evType, stateKey: lp.StateKey}
				remoteContent, exists := remotePacks[key]
				if !exists {
					added := sortedImageKeys(desiredContent.Images)
					changes = append(changes, PackChange{
						EventType:   evType,
						StateKey:    lp.StateKey,
						PackSlug:    lp.Slug,
						Action:      ActionCreate,
						AddedImages: added,
						desiredPack: lp,
					})
					continue
				}
				if pack.EqualEventContent(desiredContent, remoteContent) {
					changes = append(changes, PackChange{
						EventType:   evType,
						StateKey:    lp.StateKey,
						PackSlug:    lp.Slug,
						Action:      ActionNoop,
						desiredPack: lp,
					})
					continue
				}
				metaChanged, added, updated, removed := diffEventContent(remoteContent, desiredContent)
				changes = append(changes, PackChange{
					EventType:       evType,
					StateKey:        lp.StateKey,
					PackSlug:        lp.Slug,
					Action:          ActionUpdate,
					PackMetaChanged: metaChanged,
					AddedImages:     added,
					UpdatedImages:   updated,
					RemovedImages:   removed,
					desiredPack:     lp,
				})
			}
		}

		// Inspect remote packs that are either unmanaged or belong to retired schemas.
		var remoteKeys []remoteKey
		for k := range remotePacks {
			remoteKeys = append(remoteKeys, k)
		}
		sort.Slice(remoteKeys, func(i, j int) bool {
			if remoteKeys[i].stateKey != remoteKeys[j].stateKey {
				return remoteKeys[i].stateKey < remoteKeys[j].stateKey
			}
			return remoteKeys[i].eventType < remoteKeys[j].eventType
		})

		for _, rk := range remoteKeys {
			_, inDesired := desiredByStateKey[rk.stateKey]
			if inDesired && targetTypeSet[rk.eventType] {
				continue // Already handled above.
			}
			if inDesired && retiredTypeSet[rk.eventType] {
				if prune {
					changes = append(changes, PackChange{
						EventType: rk.eventType,
						StateKey:  rk.stateKey,
						Action:    ActionDelete,
						Reason:    "retired schema event type",
					})
				} else {
					changes = append(changes, PackChange{
						EventType: rk.eventType,
						StateKey:  rk.stateKey,
						Action:    ActionUnmanaged,
						Reason:    "retired schema event type (use --prune to remove)",
					})
				}
				continue
			}
			if !inDesired {
				if prune {
					changes = append(changes, PackChange{
						EventType:     rk.eventType,
						StateKey:      rk.stateKey,
						Action:        ActionDelete,
						Reason:        "pack removed from repository",
						RemovedImages: sortedImageKeys(remotePacks[rk].Images),
					})
				} else {
					changes = append(changes, PackChange{
						EventType: rk.eventType,
						StateKey:  rk.stateKey,
						Action:    ActionUnmanaged,
						Reason:    "not managed by repository (use --prune to remove)",
					})
				}
			}
		}

		sort.SliceStable(changes, func(i, j int) bool {
			if changes[i].StateKey != changes[j].StateKey {
				return changes[i].StateKey < changes[j].StateKey
			}
			return changes[i].EventType < changes[j].EventType
		})

		plan.Rooms = append(plan.Rooms, RoomPlan{
			RoomID:   rp.Room.ID,
			RoomName: rp.Room.Name,
			Schema:   rp.Room.Schema,
			Prune:    prune,
			Changes:  changes,
		})
	}

	return plan, nil
}

// Apply executes a Plan: uploads new media, writes updated room state events, and updates lockfile.
func Apply(ctx context.Context, opts ApplyOptions) (*ApplyResult, error) {
	if opts.Concurrency <= 0 {
		opts.Concurrency = 4
	}
	if opts.Lock == nil {
		opts.Lock = lockfile.New()
	}

	plan, err := Plan(ctx, opts.PlanOptions)
	if err != nil {
		return nil, err
	}

	res := &ApplyResult{
		Plan:   plan,
		DryRun: opts.DryRun,
	}

	if opts.DryRun {
		return res, nil
	}

	// Upload pending media concurrently.
	if len(plan.Uploads) > 0 {
		uploaded, uploadErr := uploadMediaBatch(ctx, opts.Client, opts.Lock, plan.Homeserver, plan.Uploads, opts.Concurrency, opts.Logger)
		res.UploadedMedia = uploaded
		if uploaded > 0 && opts.LockfilePath != "" {
			if saveErr := opts.Lock.Save(opts.LockfilePath); saveErr != nil {
				if uploadErr != nil {
					return res, fmt.Errorf("upload failed (%v) and lockfile save failed: %w", uploadErr, saveErr)
				}
				return res, saveErr
			}
		}
		if uploadErr != nil {
			return res, uploadErr
		}
	}

	// Apply state event changes.
	resolveFinal := func(sha string) string {
		if entry, ok := opts.Lock.Lookup(plan.Homeserver, sha); ok {
			return entry.MXCURL
		}
		return ""
	}

	for _, rPlan := range plan.Rooms {
		for _, ch := range rPlan.Changes {
			switch ch.Action {
			case ActionCreate, ActionUpdate:
				if ch.desiredPack == nil {
					return res, fmt.Errorf("internal error: missing pack definition for %s/%s", ch.EventType, ch.StateKey)
				}
				content := ch.desiredPack.BuildEventContent(resolveFinal)
				size, err := pack.EstimateEventSize(content)
				if err != nil {
					return res, fmt.Errorf("serialize pack %q: %w", ch.StateKey, err)
				}
				if size > pack.PDUErrorBytes {
					return res, fmt.Errorf("pack %q serialized size (%d bytes) exceeds safe Matrix PDU budget (%d bytes)", ch.StateKey, size, pack.PDUErrorBytes)
				}
				if opts.Logger != nil {
					opts.Logger.Info("sync.apply", "%s %s state_key=%q in %s (%d bytes)", ch.Action, ch.EventType, ch.StateKey, rPlan.RoomName, size)
				}
				if _, err := opts.Client.PutRoomState(ctx, rPlan.RoomID, ch.EventType, ch.StateKey, content); err != nil {
					return res, fmt.Errorf("put state %s/%q in %s: %w", ch.EventType, ch.StateKey, rPlan.RoomID, err)
				}
				res.AppliedEvents++

			case ActionDelete:
				if opts.Logger != nil {
					opts.Logger.Info("sync.apply", "delete %s state_key=%q in %s", ch.EventType, ch.StateKey, rPlan.RoomName)
				}
				if _, err := opts.Client.PutRoomState(ctx, rPlan.RoomID, ch.EventType, ch.StateKey, map[string]any{}); err != nil {
					return res, fmt.Errorf("delete state %s/%q in %s: %w", ch.EventType, ch.StateKey, rPlan.RoomID, err)
				}
				res.DeletedEvents++
			}
		}
	}

	// Optionally prune unused lockfile entries across ALL repository rooms.
	if opts.PruneLock && opts.LockfilePath != "" {
		used := CollectAllRepoHashes(opts.Config)
		pruned := opts.Lock.Prune(plan.Homeserver, used)
		if len(pruned) > 0 {
			res.PrunedLockItems = pruned
			if err := opts.Lock.Save(opts.LockfilePath); err != nil {
				return res, err
			}
		}
	}

	return res, nil
}

// CollectAllRepoHashes returns all image SHA256 digests referenced by every room in cfg.
func CollectAllRepoHashes(cfg *config.RepoConfig) map[string]struct{} {
	used := make(map[string]struct{})
	if cfg == nil {
		return used
	}
	for _, room := range cfg.ResolveRooms() {
		packs, err := pack.DiscoverPacks(room.PacksDir, room.Packs, cfg.EffectiveUsage())
		if err != nil {
			continue
		}
		for _, lp := range packs {
			for _, a := range lp.Assets {
				if a.Info.SHA256 != "" {
					used[a.Info.SHA256] = struct{}{}
				}
			}
			if lp.Avatar != nil && lp.Avatar.Shortcode == "" && lp.Avatar.Info.SHA256 != "" {
				used[lp.Avatar.Info.SHA256] = struct{}{}
			}
		}
	}
	return used
}

// Pull exports existing Matrix room image packs into a GitOps repository layout + lockfile.
func Pull(ctx context.Context, opts PullOptions) (*PullResult, error) {
	if opts.Client == nil {
		return nil, errors.New("matrix client is required")
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = 4
	}
	if opts.Lock == nil {
		opts.Lock = lockfile.New()
	}
	prefer := strings.TrimSpace(opts.PreferSchema)
	if prefer == "" {
		prefer = "stable"
	}
	if prefer != "stable" && prefer != "legacy" {
		return nil, fmt.Errorf("invalid --prefer-schema %q (must be \"stable\" or \"legacy\")", prefer)
	}

	hs := config.NormalizeHomeserver(opts.Homeserver)
	result := &PullResult{Homeserver: hs}

	type pullTarget struct {
		roomID       string
		roomName     string
		packsDir     string
		defaultUsage []string
	}
	var targets []pullTarget

	if opts.RoomID != "" {
		packsDir := opts.PacksDir
		if packsDir == "" {
			packsDir = "packs"
		}
		absPacksDir, err := filepath.Abs(packsDir)
		if err != nil {
			return nil, err
		}
		defaultUsage := config.DefaultUsage
		if opts.Config != nil {
			defaultUsage = opts.Config.EffectiveUsage()
		}
		targets = append(targets, pullTarget{
			roomID:       opts.RoomID,
			roomName:     "stickers",
			packsDir:     absPacksDir,
			defaultUsage: defaultUsage,
		})
	} else if opts.Config != nil {
		for _, r := range opts.Config.ResolveRooms() {
			if opts.RoomFilter != "" && r.Name != opts.RoomFilter && r.ID != opts.RoomFilter {
				continue
			}
			targets = append(targets, pullTarget{
				roomID:       r.ID,
				roomName:     r.Name,
				packsDir:     r.PacksDir,
				defaultUsage: opts.Config.EffectiveUsage(),
			})
		}
		if len(targets) == 0 {
			return nil, fmt.Errorf("no matching rooms found (filter=%q)", opts.RoomFilter)
		}
	} else {
		return nil, errors.New("either mxpack.toml or --room-id is required for pull")
	}

	type downloadedMedia struct {
		data []byte
		info imageinfo.Info
		mime string
	}
	mediaCache := make(map[string]downloadedMedia)

	for _, target := range targets {
		if opts.Logger != nil {
			opts.Logger.Info("sync.pull", "fetching state for room %s", target.roomID)
		}
		events, err := opts.Client.GetRoomState(ctx, target.roomID)
		if err != nil {
			return nil, fmt.Errorf("fetch room state for %s: %w", target.roomID, err)
		}

		remotePacks := indexRemoteImagePacks(events)
		selectedByStateKey := selectPreferredPacks(remotePacks, prefer)
		if len(selectedByStateKey) == 0 {
			continue
		}

		// Collect all unique MXC URLs needed for this room.
		neededMXC := make(map[string]struct{})
		for _, sp := range selectedByStateKey {
			if sp.content.Pack != nil && sp.content.Pack.AvatarURL != "" {
				if _, ok := mediaCache[sp.content.Pack.AvatarURL]; !ok {
					neededMXC[sp.content.Pack.AvatarURL] = struct{}{}
				}
			}
			for _, img := range sp.content.Images {
				if img.URL != "" {
					if _, ok := mediaCache[img.URL]; !ok {
						neededMXC[img.URL] = struct{}{}
					}
				}
			}
		}

		if len(neededMXC) > 0 {
			urls := make([]string, 0, len(neededMXC))
			for u := range neededMXC {
				urls = append(urls, u)
			}
			sort.Strings(urls)

			downloaded, err := downloadMediaBatch(ctx, opts.Client, urls, opts.Concurrency, opts.Logger)
			if err != nil {
				return nil, err
			}
			for u, d := range downloaded {
				info, ierr := imageinfo.InspectBytes(d.data)
				mime := d.contentType
				if ierr == nil {
					mime = info.MIMEType
					opts.Lock.Set(hs, info.SHA256, lockfile.MediaEntry{
						MXCURL:     u,
						MIMEType:   info.MIMEType,
						Width:      info.Width,
						Height:     info.Height,
						Size:       info.Size,
						UploadedAt: time.Now().UTC().Format(time.RFC3339),
					})
				}
				mediaCache[u] = downloadedMedia{
					data: d.data,
					info: info,
					mime: mime,
				}
				result.DownloadedMedia++
			}
		}

		if err := os.MkdirAll(target.packsDir, 0o755); err != nil {
			return nil, fmt.Errorf("create packs directory %s: %w", target.packsDir, err)
		}

		stateKeys := make([]string, 0, len(selectedByStateKey))
		for sk := range selectedByStateKey {
			stateKeys = append(stateKeys, sk)
		}
		sort.Strings(stateKeys)

		usedSlugs := make(map[string]struct{})
		for _, sk := range stateKeys {
			sp := selectedByStateKey[sk]
			slug := chooseUniqueSlug(sk, usedSlugs)
			usedSlugs[slug] = struct{}{}

			packDir := filepath.Join(target.packsDir, slug)
			if err := os.MkdirAll(packDir, 0o755); err != nil {
				return nil, fmt.Errorf("create pack directory %s: %w", packDir, err)
			}

			summary, err := writePulledPack(packDir, slug, sk, sp, target.defaultUsage, func(mxc string) ([]byte, string, bool) {
				d, ok := mediaCache[mxc]
				if !ok {
					return nil, "", false
				}
				return d.data, d.mime, true
			})
			if err != nil {
				return nil, err
			}
			summary.RoomID = target.roomID
			result.Packs = append(result.Packs, summary)
		}
	}

	if opts.LockfilePath != "" {
		if err := opts.Lock.Save(opts.LockfilePath); err != nil {
			return nil, err
		}
	}

	// Bootstrap mxpack.toml if we pulled directly by --room-id and no config exists yet.
	if opts.Config == nil && opts.RoomID != "" && len(targets) > 0 {
		cfgPath := filepath.Join(filepath.Dir(targets[0].packsDir), config.DefaultConfigFilename)
		if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
			detectedSchema := prefer
			if len(result.Packs) > 0 && result.Packs[0].EventType == pack.EventTypeLegacy {
				detectedSchema = "legacy"
			} else if len(result.Packs) > 0 && result.Packs[0].EventType == pack.EventTypeStable {
				detectedSchema = "stable"
			}
			relPacksDir, rerr := filepath.Rel(filepath.Dir(cfgPath), targets[0].packsDir)
			if rerr != nil || relPacksDir == "" {
				relPacksDir = "packs"
			}
			tpl := config.DefaultTemplate(hs, opts.RoomID, "stickers", detectedSchema, filepath.ToSlash(relPacksDir))
			if err := os.WriteFile(cfgPath, []byte(tpl), 0o644); err != nil {
				return nil, fmt.Errorf("write %s: %w", cfgPath, err)
			}
			result.CreatedConfig = cfgPath
		}
	}

	return result, nil
}

type remoteKey struct {
	eventType string
	stateKey  string
}

type selectedPack struct {
	eventType string
	content   pack.EventContent
}

func indexRemoteImagePacks(events []matrix.StateEvent) map[remoteKey]pack.EventContent {
	out := make(map[remoteKey]pack.EventContent)
	for _, ev := range events {
		if ev.Type != pack.EventTypeStable && ev.Type != pack.EventTypeLegacy {
			continue
		}
		if pack.IsEmptyContent(ev.Content) {
			continue
		}
		var content pack.EventContent
		if err := json.Unmarshal(ev.Content, &content); err != nil {
			continue
		}
		if content.Images == nil {
			content.Images = map[string]pack.ImageEntry{}
		}
		out[remoteKey{eventType: ev.Type, stateKey: ev.StateKey}] = content
	}
	return out
}

func selectPreferredPacks(remote map[remoteKey]pack.EventContent, prefer string) map[string]selectedPack {
	preferredType := pack.EventTypeStable
	fallbackType := pack.EventTypeLegacy
	if prefer == "legacy" {
		preferredType = pack.EventTypeLegacy
		fallbackType = pack.EventTypeStable
	}

	allKeys := make(map[string]struct{})
	for k := range remote {
		allKeys[k.stateKey] = struct{}{}
	}

	selected := make(map[string]selectedPack, len(allKeys))
	for sk := range allKeys {
		if c, ok := remote[remoteKey{eventType: preferredType, stateKey: sk}]; ok {
			selected[sk] = selectedPack{eventType: preferredType, content: c}
		} else if c, ok := remote[remoteKey{eventType: fallbackType, stateKey: sk}]; ok {
			selected[sk] = selectedPack{eventType: fallbackType, content: c}
		}
	}
	return selected
}

func diffEventContent(remote, desired pack.EventContent) (metaChanged bool, added, updated, removed []string) {
	rc := pack.CanonicalizeEventContent(remote)
	dc := pack.CanonicalizeEventContent(desired)

	metaChanged = !reflect.DeepEqual(rc.Pack, dc.Pack)

	for sc, dImg := range dc.Images {
		rImg, ok := rc.Images[sc]
		if !ok {
			added = append(added, sc)
		} else if !reflect.DeepEqual(rImg, dImg) {
			updated = append(updated, sc)
		}
	}
	for sc := range rc.Images {
		if _, ok := dc.Images[sc]; !ok {
			removed = append(removed, sc)
		}
	}
	sort.Strings(added)
	sort.Strings(updated)
	sort.Strings(removed)
	return metaChanged, added, updated, removed
}

func filterRooms(rooms []validate.RoomPacks, filter string) ([]validate.RoomPacks, error) {
	if filter == "" {
		return rooms, nil
	}
	var out []validate.RoomPacks
	for _, r := range rooms {
		if r.Room.Name == filter || r.Room.ID == filter {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("room %q not found in mxpack.toml", filter)
	}
	return out, nil
}

func uploadMediaBatch(
	ctx context.Context,
	client *matrix.Client,
	lf *lockfile.Lockfile,
	homeserver string,
	uploads []PendingUpload,
	concurrency int,
	logger *logging.Logger,
) (int, error) {
	if concurrency > len(uploads) {
		concurrency = len(uploads)
	}
	if concurrency < 1 {
		concurrency = 1
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan PendingUpload, len(uploads))
	for _, u := range uploads {
		jobs <- u
	}
	close(jobs)

	var (
		mu       sync.Mutex
		uploaded int
		firstErr error
		wg       sync.WaitGroup
	)

	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				data, err := os.ReadFile(job.Path)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("read media %s: %w", job.Path, err)
						cancel()
					}
					mu.Unlock()
					return
				}
				if logger != nil {
					logger.Info("sync.upload", "uploading %s (%d bytes)", job.Filename, job.Size)
				}
				mxc, err := client.UploadMedia(ctx, job.Filename, job.MIMEType, data)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("upload %s: %w", job.Path, err)
						cancel()
					}
					mu.Unlock()
					return
				}
				mu.Lock()
				lf.Set(homeserver, job.SHA256, lockfile.MediaEntry{
					MXCURL:     mxc,
					MIMEType:   job.MIMEType,
					Width:      job.Width,
					Height:     job.Height,
					Size:       job.Size,
					UploadedAt: time.Now().UTC().Format(time.RFC3339),
				})
				uploaded++
				mu.Unlock()
			}
		}()
	}

	wg.Wait()
	return uploaded, firstErr
}

type rawDownload struct {
	data        []byte
	contentType string
}

func downloadMediaBatch(
	ctx context.Context,
	client *matrix.Client,
	urls []string,
	concurrency int,
	logger *logging.Logger,
) (map[string]rawDownload, error) {
	if concurrency > len(urls) {
		concurrency = len(urls)
	}
	if concurrency < 1 {
		concurrency = 1
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan string, len(urls))
	for _, u := range urls {
		jobs <- u
	}
	close(jobs)

	var (
		mu       sync.Mutex
		results  = make(map[string]rawDownload, len(urls))
		firstErr error
		wg       sync.WaitGroup
	)

	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for mxc := range jobs {
				if ctx.Err() != nil {
					return
				}
				if logger != nil {
					logger.Info("sync.pull", "downloading %s", mxc)
				}
				data, ct, err := client.DownloadMedia(ctx, mxc)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("download %s: %w", mxc, err)
						cancel()
					}
					mu.Unlock()
					return
				}
				mu.Lock()
				results[mxc] = rawDownload{data: data, contentType: ct}
				mu.Unlock()
			}
		}()
	}

	wg.Wait()
	return results, firstErr
}

var nonSafeSlugRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func chooseUniqueSlug(stateKey string, used map[string]struct{}) string {
	base := stateKey
	if base == "" {
		base = "default"
	} else {
		base = nonSafeSlugRe.ReplaceAllString(base, "_")
		base = strings.Trim(base, "_-")
		if base == "" {
			base = "pack"
		}
	}
	candidate := base
	for i := 2; ; i++ {
		if _, exists := used[candidate]; !exists {
			return candidate
		}
		candidate = fmt.Sprintf("%s_%d", base, i)
	}
}

func writePulledPack(
	packDir, slug, stateKey string,
	sp selectedPack,
	defaultUsage []string,
	getMedia func(mxc string) ([]byte, string, bool),
) (PulledPackSummary, error) {
	summary := PulledPackSummary{
		StateKey:  stateKey,
		EventType: sp.eventType,
		Dir:       packDir,
	}

	shortcodes := sortedImageKeys(sp.content.Images)
	usedFiles := make(map[string]struct{})
	overrides := make(map[string]pack.ManifestImageSpec)
	shortcodeByURL := make(map[string]string)

	for _, sc := range shortcodes {
		img := sp.content.Images[sc]
		data, mime, ok := getMedia(img.URL)
		if !ok {
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("image %q missing media %s", sc, img.URL))
			continue
		}
		if img.Info != nil && img.Info.MIMEType != "" && mime == "" {
			mime = img.Info.MIMEType
		}
		ext := imageinfo.ExtensionForMIME(mime)
		if ext == ".bin" && img.Info != nil && img.Info.MIMEType != "" {
			ext = imageinfo.ExtensionForMIME(img.Info.MIMEType)
		}

		safeBase := sanitizeFilenameBase(sc)
		filename := chooseUniqueFilename(safeBase, ext, usedFiles)
		usedFiles[filename] = struct{}{}

		if err := os.WriteFile(filepath.Join(packDir, filename), data, 0o644); err != nil {
			return summary, fmt.Errorf("write image %s: %w", filename, err)
		}
		summary.Images++
		summary.DownloadedMedia++

		if _, exists := shortcodeByURL[img.URL]; !exists {
			shortcodeByURL[img.URL] = sc
		}

		if err := validate.ValidateShortcode(sc); err != nil {
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("remote shortcode %q is non-standard: %v", sc, err))
		}

		// Record explicit manifest entry when filename differs from shortcode, starts with '_' or '.', or has custom body/usage.
		baseNoExt := strings.TrimSuffix(filename, filepath.Ext(filename))
		needsExplicit := baseNoExt != sc ||
			strings.HasPrefix(filename, "_") ||
			strings.HasPrefix(filename, ".") ||
			img.Body != "" ||
			len(img.Usage) > 0
		if needsExplicit {
			overrides[sc] = pack.ManifestImageSpec{
				File:  filename,
				Body:  img.Body,
				Usage: pack.NormalizeUsage(img.Usage),
			}
		}
	}

	// Build pack.toml
	var manifest pack.Manifest
	if stateKey != slug {
		skCopy := stateKey
		manifest.StateKey = &skCopy
	}
	if sp.content.Pack != nil {
		manifest.DisplayName = sp.content.Pack.DisplayName
		manifest.Attribution = sp.content.Pack.Attribution

		remoteUsage := pack.NormalizeUsage(sp.content.Pack.Usage)
		defUsage := pack.NormalizeUsage(defaultUsage)
		if !reflect.DeepEqual(remoteUsage, defUsage) {
			if remoteUsage == nil {
				manifest.Usage = []string{}
			} else {
				manifest.Usage = remoteUsage
			}
		}

		if sp.content.Pack.AvatarURL != "" {
			if sc, ok := shortcodeByURL[sp.content.Pack.AvatarURL]; ok {
				manifest.Avatar = sc
			} else if data, mime, ok := getMedia(sp.content.Pack.AvatarURL); ok {
				ext := imageinfo.ExtensionForMIME(mime)
				avatarFile := "_avatar" + ext
				if err := os.WriteFile(filepath.Join(packDir, avatarFile), data, 0o644); err != nil {
					return summary, fmt.Errorf("write avatar %s: %w", avatarFile, err)
				}
				manifest.Avatar = avatarFile
				summary.DownloadedMedia++
			}
		}
	} else if len(defaultUsage) > 0 {
		// Remote pack had no pack metadata at all; explicitly clear usage so round-trip plan matches.
		manifest.Usage = []string{}
	}

	if len(overrides) > 0 {
		manifest.Images = overrides
	}

	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	if err := enc.Encode(manifest); err != nil {
		return summary, fmt.Errorf("encode pack.toml for %s: %w", slug, err)
	}
	if err := os.WriteFile(filepath.Join(packDir, pack.ManifestFilename), buf.Bytes(), 0o644); err != nil {
		return summary, fmt.Errorf("write pack.toml for %s: %w", slug, err)
	}

	return summary, nil
}

func sanitizeFilenameBase(sc string) string {
	base := nonSafeSlugRe.ReplaceAllString(sc, "_")
	base = strings.TrimLeft(base, "._")
	if base == "" {
		return "image"
	}
	return base
}

func chooseUniqueFilename(base, ext string, used map[string]struct{}) string {
	candidate := base + ext
	for i := 2; ; i++ {
		if _, exists := used[candidate]; !exists {
			return candidate
		}
		candidate = fmt.Sprintf("%s_%d%s", base, i, ext)
	}
}

func sortedImageKeys(m map[string]pack.ImageEntry) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func toSet(items []string) map[string]bool {
	s := make(map[string]bool, len(items))
	for _, it := range items {
		s[it] = true
	}
	return s
}
