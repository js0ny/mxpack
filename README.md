# mxpack

Declarative GitOps CLI for managing Matrix Image Packs ([Matrix v1.19 `m.room.image_pack`](https://spec.matrix.org/latest/client-server-api/#image-packs) and legacy MSC2545 `im.ponies.room_emotes`).

`mxpack` manages room state events only. Uploaded media digests are recorded in a committed `mxpack.lock.json` file so repeated runs are idempotent without re-uploading unchanged images.

## Installation

### Nix

```sh
nix build .#mxpack
nix run . -- version
```

### Go

```sh
CGO_ENABLED=0 go build -o mxpack ./cmd/mxpack
```

## Quick start

Initialize a new repository:

```sh
mxpack init \
  --homeserver https://matrix.example.com \
  --room-id '!stickers:example.com' \
  --room-name stickers
```

Or bootstrap from an existing Matrix sticker room:

```sh
export MXPACK_HOMESERVER=https://matrix.example.com
export MXPACK_ACCESS_TOKEN=...
mxpack pull --room-id '!stickers:example.com'
```

Validate offline, inspect the diff, and apply:

```sh
mxpack validate
mxpack plan
mxpack apply
```

## Repository layout

```text
.
├── mxpack.toml            # Homeserver, defaults, and room definitions
├── mxpack.lock.json       # Committed SHA-256 -> mxc:// media lockfile
├── .env                   # Optional local overrides (gitignored)
└── packs/
    ├── default/           # Example room default pack (state_key = "")
    │   ├── pack.toml
    │   └── wave.webp
    └── blobcat/
        ├── pack.toml      # Defaults to state_key = "blobcat"
        ├── happy.webp     # Auto-discovered as shortcode "happy"
        ├── cry.png
        └── _avatar.png    # Files starting with "_" or "." are not auto-discovered
```

### `mxpack.toml`

See [mxpack.example.toml](mxpack.example.toml) for a starter file.

```toml
version = 1

[matrix]
homeserver = "https://matrix.example.com"
# Optional external secret file (never store plaintext tokens in mxpack.toml)
# access_token_file = "/run/secrets/mxpack_token"

[defaults]
schema = "stable"               # "stable", "legacy", or "both"
usage = ["sticker", "emoticon"]
prune = false
lockfile = "mxpack.lock.json"

[[rooms]]
id = "!stickers:example.com"
name = "stickers"
packs_dir = "packs"
# Optional per-room overrides:
# schema = "both"
# prune = false
# packs = ["blobcat"]
```

### `packs/<slug>/pack.toml`

```toml
# Optional; defaults to the directory name. Set "" for a room's default pack.
state_key = "blobcat"
display_name = "Blob Cats"
attribution = "CC-BY 4.0"
usage = ["sticker", "emoticon"]

# Reference either a shortcode in this pack or a relative image file (e.g. "_avatar.png").
avatar = "happy"

exclude = ["source/**"]

# Optional per-image overrides (body, usage, or custom shortcode mapping).
[images.blob_cry]
file = "cry.png"
body = "Crying blob cat"
usage = ["sticker"]
```

Supported image formats are PNG, WebP (static and animated `VP8X`), GIF, and JPEG. Auto-discovered files take their filename stem as the shortcode.

## Configuration and credentials

`mxpack` operates strictly on the working directory (or the directory of `--config <path>`), with no global user config directory. Values are resolved in this order:

```text
CLI flags > OS environment variables > .env (in config dir) > mxpack.toml > defaults
```

- **Homeserver**: `--homeserver`, `MXPACK_HOMESERVER`, or `matrix.homeserver`.
- **Access token**: `--access-token-file`, `MXPACK_ACCESS_TOKEN`, `MXPACK_ACCESS_TOKEN_FILE`, or `matrix.access_token_file`.
- Plaintext `access_token` keys in TOML files are rejected during validation.
- `.env` is optional, parsed without mutating process environment variables, and never overrides OS environment variables. See [.env.example](.env.example).

### Event schema compatibility

| `schema` | Event types written | Notes |
| --- | --- | --- |
| `stable` (default) | `m.room.image_pack` | Matrix v1.19 specification |
| `legacy` | `im.ponies.room_emotes` | Experimental MSC2545 clients |
| `both` | `m.room.image_pack` + `im.ponies.room_emotes` | Shares the same `mxc://` media URIs; may show duplicate packs on clients that do not deduplicate by `state_key` |

When switching from `both` or `legacy` to `stable`, running `mxpack apply --prune` clears retired event types by sending `{}`.

## Commands

| Command | Description |
| --- | --- |
| `mxpack init` | Create `mxpack.toml`, `packs/`, and a starter `.gitignore` if absent |
| `mxpack validate` | Offline check of TOML schema, shortcodes (`^[a-zA-Z0-9_-]+$`, `<= 100` bytes), image headers, and PDU size budget (warn `> 52 KiB`, error `> 60 KiB`) |
| `mxpack plan` | Diff local packs against remote room state without writing (`--detailed-exitcode` exits `2` when changes are pending) |
| `mxpack apply` | Upload new media concurrently, update changed room state events, and atomically update `mxpack.lock.json` |
| `mxpack pull` | Export remote room image packs and media into local `packs/` and `mxpack.lock.json` |
| `mxpack lock prune` | Remove unreferenced media hashes from `mxpack.lock.json` |
| `mxpack completion` | Generate shell completions for `bash`, `zsh`, `fish`, or `powershell` |
| `mxpack version` | Print build version |

### Global flags

- `--config <path>`: explicit path to `mxpack.toml` (fails if missing or unreadable)
- `--homeserver <url>`: override Matrix homeserver URL
- `--access-token-file <path>`: read access token from file
- `--json`: write machine-readable JSON results to `stdout`
- `--verbose` / `-v`: increase `stderr` logging (`-v` INFO, `-vv` DEBUG; default is WARN)
- `--quiet` / `-q`: reduce output (`-q` ERROR logs only, `-qq` suppress all `stdout` and `stderr` while preserving exit codes)

## License

SPDX: [MIT](https://spdx.org/licenses/MIT.html)
