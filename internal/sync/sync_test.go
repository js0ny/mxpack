package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/js0ny/mxpack/internal/config"
	"github.com/js0ny/mxpack/internal/lockfile"
	"github.com/js0ny/mxpack/internal/matrix"
	"github.com/js0ny/mxpack/internal/pack"
)

type mockHomeserver struct {
	mu           sync.Mutex
	serverName   string
	token        string
	mediaCounter int
	media        map[string]mockMedia
	rooms        map[string]map[string]json.RawMessage // roomID -> "type\x00stateKey" -> raw JSON
	putCalls     int
	uploadCalls  int
	failOnUpload int // 1-based upload call number to fail with 500
	srv          *httptest.Server
}

type mockMedia struct {
	data        []byte
	contentType string
}

func newMockHomeserver(t *testing.T) *mockHomeserver {
	t.Helper()
	m := &mockHomeserver{
		serverName: "example.com",
		token:      "secret-token",
		media:      make(map[string]mockMedia),
		rooms:      make(map[string]map[string]json.RawMessage),
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockHomeserver) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+m.token {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errcode":"M_UNKNOWN_TOKEN","error":"unauthorized"}`))
		return
	}

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/_matrix/client/v3/account/whoami":
		_ = json.NewEncoder(w).Encode(map[string]string{"user_id": "@bot:" + m.serverName})

	case r.Method == http.MethodPost && r.URL.Path == "/_matrix/media/v3/upload":
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.uploadCalls++
		if m.failOnUpload > 0 && m.uploadCalls == m.failOnUpload {
			m.mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"errcode":"M_UNKNOWN","error":"injected failure"}`))
			return
		}
		m.mediaCounter++
		mediaID := fmt.Sprintf("media%d", m.mediaCounter)
		mxc := fmt.Sprintf("mxc://%s/%s", m.serverName, mediaID)
		m.media[mxc] = mockMedia{data: body, contentType: r.Header.Get("Content-Type")}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"content_uri": mxc})

	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/_matrix/client/v1/media/download/"):
		rest := strings.TrimPrefix(r.URL.Path, "/_matrix/client/v1/media/download/")
		mxc := "mxc://" + rest
		m.mu.Lock()
		blob, ok := m.media[mxc]
		m.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errcode":"M_NOT_FOUND","error":"not found"}`))
			return
		}
		w.Header().Set("Content-Type", blob.contentType)
		_, _ = w.Write(blob.data)

	case strings.HasPrefix(r.URL.Path, "/_matrix/client/v3/rooms/"):
		// Use EscapedPath to preserve percent-encoded room IDs and state keys.
		escaped := strings.TrimPrefix(r.URL.EscapedPath(), "/_matrix/client/v3/rooms/")
		parts := strings.Split(escaped, "/")
		roomID, _ := url.PathUnescape(parts[0])

		if r.Method == http.MethodGet && len(parts) == 2 && parts[1] == "state" {
			m.mu.Lock()
			rm := m.rooms[roomID]
			var events []matrix.StateEvent
			for k, raw := range rm {
				evType, stateKey, _ := strings.Cut(k, "\x00")
				events = append(events, matrix.StateEvent{
					Type:     evType,
					StateKey: stateKey,
					Content:  raw,
				})
			}
			m.mu.Unlock()
			if events == nil {
				events = []matrix.StateEvent{}
			}
			_ = json.NewEncoder(w).Encode(events)
			return
		}

		if r.Method == http.MethodPut && len(parts) >= 3 && parts[1] == "state" {
			evType, _ := url.PathUnescape(parts[2])
			stateKey := ""
			if len(parts) >= 4 {
				stateKey, _ = url.PathUnescape(strings.Join(parts[3:], "/"))
			}
			body, _ := io.ReadAll(r.Body)
			m.mu.Lock()
			if m.rooms[roomID] == nil {
				m.rooms[roomID] = make(map[string]json.RawMessage)
			}
			m.rooms[roomID][evType+"\x00"+stateKey] = body
			m.putCalls++
			evtNum := m.putCalls
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"event_id": fmt.Sprintf("$evt%d", evtNum)})
			return
		}
		w.WriteHeader(http.StatusNotFound)

	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, c)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestEndToEndApplySchemaSwitchPruneAndPullRoundTrip(t *testing.T) {
	mock := newMockHomeserver(t)
	ctx := context.Background()
	client := matrix.NewClient(mock.srv.URL, mock.token, nil)
	client.MaxRetries = 0

	repoDir := t.TempDir()
	blobDir := filepath.Join(repoDir, "packs", "blobcat")
	defDir := filepath.Join(repoDir, "packs", "default")
	_ = os.MkdirAll(blobDir, 0o755)
	_ = os.MkdirAll(defDir, 0o755)

	happy := makeTestPNG(t, 128, 128, color.RGBA{R: 255, A: 255})
	cry := makeTestPNG(t, 256, 256, color.RGBA{G: 255, A: 255})
	// Duplicate identical image bytes in default pack to test cross-pack deduplication.
	_ = os.WriteFile(filepath.Join(blobDir, "happy.png"), happy, 0o644)
	_ = os.WriteFile(filepath.Join(blobDir, "cry.png"), cry, 0o644)
	_ = os.WriteFile(filepath.Join(blobDir, pack.ManifestFilename), []byte(`
display_name = "Blob Cats"
avatar = "happy"
usage = ["sticker", "emoticon"]

[images.cry]
file = "cry.png"
body = "Sad blob"
usage = ["sticker"]
`), 0o644)

	_ = os.WriteFile(filepath.Join(defDir, "wave.png"), happy, 0o644)
	_ = os.WriteFile(filepath.Join(defDir, pack.ManifestFilename), []byte(`
state_key = ""
display_name = "Default Room Emotes"
usage = ["emoticon"]
`), 0o644)

	cfgPath := filepath.Join(repoDir, "mxpack.toml")
	writeCfg := func(schema string) *config.RepoConfig {
		content := fmt.Sprintf(`
version = 1
[matrix]
homeserver = %q

[defaults]
schema = %q

[[rooms]]
id = "!stickers:example.com"
name = "main"
packs_dir = "packs"
`, mock.srv.URL, schema)
		if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadRepo(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	// 1. Apply in "both" schema mode: 2 unique images uploaded (not 3!), 4 state events written.
	cfg := writeCfg("both")
	lf, _ := lockfile.Load(cfg.LockfilePath())
	applyRes, err := Apply(ctx, ApplyOptions{
		PlanOptions: PlanOptions{
			Config:     cfg,
			Homeserver: mock.srv.URL,
			Client:     client,
			Lock:       lf,
		},
		LockfilePath: cfg.LockfilePath(),
	})
	if err != nil {
		t.Fatalf("Apply(both): %v", err)
	}
	if applyRes.UploadedMedia != 2 {
		t.Fatalf("expected 2 deduplicated uploads, got %d", applyRes.UploadedMedia)
	}
	if applyRes.AppliedEvents != 4 {
		t.Fatalf("expected 4 applied state events (2 packs x 2 schemas), got %d", applyRes.AppliedEvents)
	}

	// 2. Re-plan must be completely idempotent (0 changes).
	lf, err = lockfile.Load(cfg.LockfilePath())
	if err != nil {
		t.Fatal(err)
	}
	plan2, err := Plan(ctx, PlanOptions{
		Config:     cfg,
		Homeserver: mock.srv.URL,
		Client:     client,
		Lock:       lf,
	})
	if err != nil {
		t.Fatalf("Plan after apply: %v", err)
	}
	if plan2.HasChanges() {
		t.Fatalf("expected 0 changes on re-plan, got %+v", plan2)
	}

	// 3. Switch schema from "both" -> "stable" with --prune: should delete 2 legacy events and upload 0 media.
	cfg = writeCfg("stable")
	pruneTrue := true
	applyStable, err := Apply(ctx, ApplyOptions{
		PlanOptions: PlanOptions{
			Config:     cfg,
			Homeserver: mock.srv.URL,
			Client:     client,
			Lock:       lf,
			Prune:      &pruneTrue,
		},
		LockfilePath: cfg.LockfilePath(),
	})
	if err != nil {
		t.Fatalf("Apply(stable, prune): %v", err)
	}
	if applyStable.UploadedMedia != 0 || applyStable.AppliedEvents != 0 || applyStable.DeletedEvents != 2 {
		t.Fatalf("unexpected schema migration apply result: %+v", applyStable)
	}

	// 4. Pull into a fresh directory and verify Pull -> Plan reports 0 changes!
	pullDir := t.TempDir()
	pullLockPath := filepath.Join(pullDir, config.DefaultLockFilename)
	pullLock := lockfile.New()
	pullRes, err := Pull(ctx, PullOptions{
		Homeserver:   mock.srv.URL,
		Client:       client,
		Lock:         pullLock,
		LockfilePath: pullLockPath,
		RoomID:       "!stickers:example.com",
		PacksDir:     filepath.Join(pullDir, "packs"),
		PreferSchema: "stable",
	})
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if len(pullRes.Packs) != 2 {
		t.Fatalf("expected 2 pulled packs, got %d", len(pullRes.Packs))
	}
	if pullRes.CreatedConfig == "" {
		t.Fatal("expected Pull to bootstrap mxpack.toml")
	}

	pulledCfg, err := config.LoadRepo(pullRes.CreatedConfig)
	if err != nil {
		t.Fatalf("LoadRepo(pulled): %v", err)
	}
	pulledLock, err := lockfile.Load(pulledCfg.LockfilePath())
	if err != nil {
		t.Fatalf("Load(pulled lock): %v", err)
	}
	roundTripPlan, err := Plan(ctx, PlanOptions{
		Config:     pulledCfg,
		Homeserver: mock.srv.URL,
		Client:     client,
		Lock:       pulledLock,
	})
	if err != nil {
		t.Fatalf("Plan after pull: %v", err)
	}
	if roundTripPlan.HasChanges() {
		raw, _ := json.MarshalIndent(roundTripPlan, "", "  ")
		t.Fatalf("expected 0 changes after pull round-trip, got:\n%s", string(raw))
	}
}

func TestPartialUploadFailurePersistsSuccessfulLockEntries(t *testing.T) {
	mock := newMockHomeserver(t)
	mock.failOnUpload = 2 // 1st succeeds, 2nd fails

	client := matrix.NewClient(mock.srv.URL, mock.token, nil)
	client.MaxRetries = 0

	repoDir := t.TempDir()
	pDir := filepath.Join(repoDir, "packs", "cats")
	_ = os.MkdirAll(pDir, 0o755)
	_ = os.WriteFile(filepath.Join(pDir, "a.png"), makeTestPNG(t, 16, 16, color.RGBA{R: 1, A: 255}), 0o644)
	_ = os.WriteFile(filepath.Join(pDir, "b.png"), makeTestPNG(t, 16, 16, color.RGBA{G: 2, A: 255}), 0o644)
	_ = os.WriteFile(filepath.Join(pDir, pack.ManifestFilename), []byte("display_name = \"Cats\"\n"), 0o644)

	cfgPath := filepath.Join(repoDir, "mxpack.toml")
	_ = os.WriteFile(cfgPath, []byte(fmt.Sprintf(`
version = 1
[matrix]
homeserver = %q
[[rooms]]
id = "!cats:example.com"
name = "cats"
packs_dir = "packs"
`, mock.srv.URL)), 0o644)

	cfg, err := config.LoadRepo(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	lf := lockfile.New()
	_, err = Apply(context.Background(), ApplyOptions{
		PlanOptions: PlanOptions{
			Config:     cfg,
			Homeserver: mock.srv.URL,
			Client:     client,
			Lock:       lf,
		},
		LockfilePath: cfg.LockfilePath(),
		Concurrency:  1, // deterministic upload order
	})
	if err == nil {
		t.Fatal("expected error from injected 2nd upload failure")
	}

	// Lockfile on disk must still contain the 1st successfully uploaded image!
	reloaded, err := lockfile.Load(cfg.LockfilePath())
	if err != nil {
		t.Fatalf("Load lockfile after partial failure: %v", err)
	}
	hsEntries := reloaded.Media[mock.srv.URL]
	if len(hsEntries) != 1 {
		t.Fatalf("expected 1 persisted lock entry after partial failure, got %d", len(hsEntries))
	}
}
