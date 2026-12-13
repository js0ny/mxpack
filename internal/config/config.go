package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

const (
	DefaultConfigFilename = "mxpack.toml"
	DefaultLockFilename   = "mxpack.lock.json"
	DefaultSchema         = "stable"
)

// DefaultUsage is used when neither defaults.usage nor pack.usage is specified.
var DefaultUsage = []string{"sticker", "emoticon"}

// RepoConfig represents mxpack.toml in the working directory (or selected via --config).
type RepoConfig struct {
	Version  int            `toml:"version"`
	Matrix   MatrixConfig   `toml:"matrix"`
	Defaults DefaultsConfig `toml:"defaults"`
	Rooms    []RoomConfig   `toml:"rooms"`

	// Runtime metadata (not serialized).
	ConfigPath string   `toml:"-"`
	RepoDir    string   `toml:"-"`
	Undecoded  []string `toml:"-"`
}

// MatrixConfig holds connection configuration for a Matrix homeserver.
type MatrixConfig struct {
	Homeserver      string `toml:"homeserver"`
	AccessTokenFile string `toml:"access_token_file"`
}

// DefaultsConfig holds repository-wide default behaviour.
type DefaultsConfig struct {
	Schema   string   `toml:"schema"`
	Usage    []string `toml:"usage"`
	Prune    *bool    `toml:"prune"`
	Lockfile string   `toml:"lockfile"`
}

// RoomConfig maps a Matrix room to local pack directories.
type RoomConfig struct {
	ID       string   `toml:"id"`
	Name     string   `toml:"name"`
	PacksDir string   `toml:"packs_dir"`
	Schema   string   `toml:"schema"`
	Prune    *bool    `toml:"prune"`
	Packs    []string `toml:"packs"`
}

// Overrides carries CLI flags, OS environment, and optional .env overrides.
type Overrides struct {
	Homeserver      string
	AccessTokenFile string
	EnvLookup       func(string) (string, bool)
	Dotenv          *Dotenv
}

// ResolvedRoom holds effective room settings after applying defaults.
type ResolvedRoom struct {
	ID       string
	Name     string
	PacksDir string // Absolute path
	Schema   string
	Prune    bool
	Packs    []string
}

// NormalizeHomeserver strips trailing slashes from a homeserver URL.
func NormalizeHomeserver(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// LoadRepo reads and decodes mxpack.toml from path (or ./mxpack.toml when empty).
func LoadRepo(path string) (*RepoConfig, error) {
	if path == "" {
		path = DefaultConfigFilename
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve config path %s: %w", path, err)
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}

	var cfg RepoConfig
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	cfg.ConfigPath = absPath
	cfg.RepoDir = filepath.Dir(absPath)
	for _, k := range md.Undecoded() {
		cfg.Undecoded = append(cfg.Undecoded, k.String())
	}

	return &cfg, nil
}

// LockfilePath returns the resolved absolute path to mxpack.lock.json.
func (c *RepoConfig) LockfilePath() string {
	name := strings.TrimSpace(c.Defaults.Lockfile)
	if name == "" {
		name = DefaultLockFilename
	}
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(c.RepoDir, name)
}

// EffectiveSchema returns the repository default schema.
func (c *RepoConfig) EffectiveSchema() string {
	if s := strings.TrimSpace(c.Defaults.Schema); s != "" {
		return s
	}
	return DefaultSchema
}

// EffectiveUsage returns the repository default usage slice.
func (c *RepoConfig) EffectiveUsage() []string {
	if len(c.Defaults.Usage) > 0 {
		out := make([]string, len(c.Defaults.Usage))
		copy(out, c.Defaults.Usage)
		return out
	}
	out := make([]string, len(DefaultUsage))
	copy(out, DefaultUsage)
	return out
}

// EffectivePrune returns the repository default prune setting.
func (c *RepoConfig) EffectivePrune() bool {
	if c.Defaults.Prune != nil {
		return *c.Defaults.Prune
	}
	return false
}

// ResolveRooms expands room definitions with repository defaults and absolute paths.
func (c *RepoConfig) ResolveRooms() []ResolvedRoom {
	rooms := make([]ResolvedRoom, 0, len(c.Rooms))
	for _, r := range c.Rooms {
		schema := strings.TrimSpace(r.Schema)
		if schema == "" {
			schema = c.EffectiveSchema()
		}
		prune := c.EffectivePrune()
		if r.Prune != nil {
			prune = *r.Prune
		}
		packsDir := strings.TrimSpace(r.PacksDir)
		if packsDir == "" {
			packsDir = "packs"
		}
		if !filepath.IsAbs(packsDir) {
			packsDir = filepath.Join(c.RepoDir, packsDir)
		}
		name := strings.TrimSpace(r.Name)
		if name == "" {
			name = r.ID
		}
		rooms = append(rooms, ResolvedRoom{
			ID:       strings.TrimSpace(r.ID),
			Name:     name,
			PacksDir: packsDir,
			Schema:   schema,
			Prune:    prune,
			Packs:    append([]string(nil), r.Packs...),
		})
	}
	return rooms
}

// ResolveHomeserver resolves the effective Matrix homeserver URL following:
// CLI > OS env (MXPACK_HOMESERVER) > .env (MXPACK_HOMESERVER) > mxpack.toml.
func ResolveHomeserver(repo *RepoConfig, ov Overrides) string {
	lookup := ov.EnvLookup
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if v := NormalizeHomeserver(ov.Homeserver); v != "" {
		return v
	}
	if v, ok := lookup("MXPACK_HOMESERVER"); ok {
		if norm := NormalizeHomeserver(v); norm != "" {
			return norm
		}
	}
	if v, ok := ov.Dotenv.Lookup("MXPACK_HOMESERVER"); ok {
		if norm := NormalizeHomeserver(v); norm != "" {
			return norm
		}
	}
	if repo != nil {
		if v := NormalizeHomeserver(repo.Matrix.Homeserver); v != "" {
			return v
		}
	}
	return ""
}

// ReadSecretFile reads a secret from disk, trims surrounding whitespace,
// and fails explicitly if the file is missing, unreadable, or empty.
func ReadSecretFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read secret file %s: %w", path, err)
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" {
		return "", fmt.Errorf("secret file %s is empty", path)
	}
	return secret, nil
}

// ResolveAccessToken resolves the Matrix access token following:
// CLI --access-token-file > OS env MXPACK_ACCESS_TOKEN > OS env MXPACK_ACCESS_TOKEN_FILE >
// .env MXPACK_ACCESS_TOKEN > .env MXPACK_ACCESS_TOKEN_FILE > mxpack.toml matrix.access_token_file.
func ResolveAccessToken(repo *RepoConfig, ov Overrides) (string, error) {
	lookup := ov.EnvLookup
	if lookup == nil {
		lookup = os.LookupEnv
	}

	// 1. CLI --access-token-file
	if p := strings.TrimSpace(ov.AccessTokenFile); p != "" {
		return ReadSecretFile(p)
	}

	// 2. OS env MXPACK_ACCESS_TOKEN
	if v, ok := lookup("MXPACK_ACCESS_TOKEN"); ok {
		tok := strings.TrimSpace(v)
		if tok == "" {
			return "", errors.New("MXPACK_ACCESS_TOKEN is set but empty")
		}
		return tok, nil
	}

	// 3. OS env MXPACK_ACCESS_TOKEN_FILE
	if p, ok := lookup("MXPACK_ACCESS_TOKEN_FILE"); ok {
		p = strings.TrimSpace(p)
		if p == "" {
			return "", errors.New("MXPACK_ACCESS_TOKEN_FILE is set but empty")
		}
		return ReadSecretFile(p)
	}

	// 4. .env MXPACK_ACCESS_TOKEN
	if v, ok := ov.Dotenv.Lookup("MXPACK_ACCESS_TOKEN"); ok {
		if tok := strings.TrimSpace(v); tok != "" {
			return tok, nil
		}
	}

	// 5. .env MXPACK_ACCESS_TOKEN_FILE
	if p, ok := ov.Dotenv.Lookup("MXPACK_ACCESS_TOKEN_FILE"); ok {
		if p = strings.TrimSpace(p); p != "" {
			if !filepath.IsAbs(p) && ov.Dotenv != nil && ov.Dotenv.Dir != "" {
				p = filepath.Join(ov.Dotenv.Dir, p)
			}
			return ReadSecretFile(p)
		}
	}

	// 6. Repo mxpack.toml matrix.access_token_file
	if repo != nil {
		if p := strings.TrimSpace(repo.Matrix.AccessTokenFile); p != "" {
			if !filepath.IsAbs(p) && repo.RepoDir != "" {
				p = filepath.Join(repo.RepoDir, p)
			}
			return ReadSecretFile(p)
		}
	}

	return "", errors.New("no Matrix access token configured (set --access-token-file, MXPACK_ACCESS_TOKEN, MXPACK_ACCESS_TOKEN_FILE, .env, or matrix.access_token_file in mxpack.toml)")
}

// DefaultTemplate returns a starter mxpack.toml for `mxpack init` and `mxpack pull`.
func DefaultTemplate(homeserver, roomID, roomName, schema, packsDir string) string {
	if homeserver == "" {
		homeserver = "https://matrix.example.com"
	}
	if roomID == "" {
		roomID = "!replaceMe:example.com"
	}
	if roomName == "" {
		roomName = "stickers"
	}
	if schema == "" {
		schema = DefaultSchema
	}
	if packsDir == "" {
		packsDir = "packs"
	}
	return fmt.Sprintf(`version = 1

[matrix]
homeserver = %q
# Supply credentials via MXPACK_ACCESS_TOKEN, MXPACK_ACCESS_TOKEN_FILE,
# --access-token-file, or uncomment access_token_file below:
# access_token_file = "/run/secrets/mxpack_token"

[defaults]
schema = %q
usage = ["sticker", "emoticon"]
prune = false
lockfile = %q

[[rooms]]
id = %q
name = %q
packs_dir = %q
`, homeserver, schema, DefaultLockFilename, roomID, roomName, packsDir)
}
