package cli

import (
	"bytes"
	"encoding/json"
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

	"github.com/js0ny/mxpack/internal/lockfile"
	"github.com/js0ny/mxpack/internal/matrix"
	"github.com/js0ny/mxpack/internal/pack"
)

func pngData(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	img.Set(0, 0, color.RGBA{R: 120, G: 80, B: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCLIInitValidateVerbosityAndCompletion(t *testing.T) {
	dir := t.TempDir()

	// init in quiet default mode -> exit 0, empty stdout/stderr
	var stdout, stderr bytes.Buffer
	code := Execute([]string{
		"init",
		"--dir", dir,
		"--homeserver", "https://matrix.example.com",
		"--room-id", "!test:example.com",
		"--room-name", "stickers",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("init exit=%d stderr=%s", code, stderr.String())
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("expected quiet init output, got stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	// second init without --force fails
	stdout.Reset()
	stderr.Reset()
	if code := Execute([]string{"init", "--dir", dir}, &stdout, &stderr); code == 0 {
		t.Fatal("expected init without --force to fail")
	}

	// Add one valid pack and validate with --json
	pDir := filepath.Join(dir, "packs", "blob")
	_ = os.MkdirAll(pDir, 0o755)
	_ = os.WriteFile(filepath.Join(pDir, "hi.png"), pngData(t), 0o644)
	_ = os.WriteFile(filepath.Join(pDir, pack.ManifestFilename), []byte("display_name = \"Blob\"\n"), 0o644)

	cfgPath := filepath.Join(dir, "mxpack.toml")
	stdout.Reset()
	stderr.Reset()
	code = Execute([]string{"validate", "--config", cfgPath, "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("validate exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected clean stderr on --json, got %q", stderr.String())
	}
	var valOut struct {
		Valid  bool `json:"valid"`
		Errors int  `json:"errors"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &valOut); err != nil {
		t.Fatalf("invalid JSON from validate: %v\n%s", err, stdout.String())
	}
	if !valOut.Valid || valOut.Errors != 0 {
		t.Fatalf("unexpected validate result: %+v", valOut)
	}

	// -qq suppresses even version stdout
	stdout.Reset()
	stderr.Reset()
	if code := Execute([]string{"version", "-qq"}, &stdout, &stderr); code != 0 {
		t.Fatalf("version -qq exit=%d", code)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("expected empty output on -qq, got stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	// -v and -q conflict -> exit 1 with diagnostic
	stdout.Reset()
	stderr.Reset()
	if code := Execute([]string{"version", "-v", "-q"}, &stdout, &stderr); code == 0 {
		t.Fatal("expected non-zero exit on -v -q conflict")
	}
	if !strings.Contains(stderr.String(), "cannot be used together") {
		t.Fatalf("expected conflict error on stderr, got %q", stderr.String())
	}

	// -v and -qq conflict -> exit 1 with completely suppressed output
	stdout.Reset()
	stderr.Reset()
	if code := Execute([]string{"version", "-v", "-qq"}, &stdout, &stderr); code == 0 {
		t.Fatal("expected non-zero exit on -v -qq conflict")
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("expected suppressed output on -v -qq conflict, got stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	// completion bash works
	stdout.Reset()
	stderr.Reset()
	if code := Execute([]string{"completion", "bash"}, &stdout, &stderr); code != 0 {
		t.Fatalf("completion bash exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "mxpack") {
		t.Fatal("expected bash completion output to reference mxpack")
	}
}

func TestCLIPlanApplyDetailedExitCodeAndLockPrune(t *testing.T) {
	var (
		mu    sync.Mutex
		rooms = make(map[string]map[string]json.RawMessage)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/_matrix/media/v3/upload" {
			_, _ = io.ReadAll(r.Body)
			_ = json.NewEncoder(w).Encode(map[string]string{"content_uri": "mxc://example.com/m1"})
			return
		}
		escaped := strings.TrimPrefix(r.URL.EscapedPath(), "/_matrix/client/v3/rooms/")
		parts := strings.Split(escaped, "/")
		roomID, _ := url.PathUnescape(parts[0])
		if r.Method == http.MethodGet && len(parts) == 2 && parts[1] == "state" {
			mu.Lock()
			var evs []matrix.StateEvent
			for k, raw := range rooms[roomID] {
				tp, sk, _ := strings.Cut(k, "\x00")
				evs = append(evs, matrix.StateEvent{Type: tp, StateKey: sk, Content: raw})
			}
			mu.Unlock()
			if evs == nil {
				evs = []matrix.StateEvent{}
			}
			_ = json.NewEncoder(w).Encode(evs)
			return
		}
		if r.Method == http.MethodPut && len(parts) >= 3 && parts[1] == "state" {
			tp, _ := url.PathUnescape(parts[2])
			sk := ""
			if len(parts) >= 4 {
				sk, _ = url.PathUnescape(strings.Join(parts[3:], "/"))
			}
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			if rooms[roomID] == nil {
				rooms[roomID] = make(map[string]json.RawMessage)
			}
			rooms[roomID][tp+"\x00"+sk] = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"event_id": "$e1"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "secret.token")
	_ = os.WriteFile(tokenFile, []byte("tok\n"), 0o600)

	pDir := filepath.Join(dir, "packs", "cat")
	_ = os.MkdirAll(pDir, 0o755)
	_ = os.WriteFile(filepath.Join(pDir, "smile.png"), pngData(t), 0o644)
	_ = os.WriteFile(filepath.Join(pDir, pack.ManifestFilename), []byte("display_name = \"Cat\"\n"), 0o644)

	cfgPath := filepath.Join(dir, "mxpack.toml")
	_ = os.WriteFile(cfgPath, []byte(`
version = 1
[matrix]
homeserver = "`+srv.URL+`"
[[rooms]]
id = "!room:example.com"
name = "main"
packs_dir = "packs"
`), 0o644)

	// plan using .env in repo directory (no --access-token-file flag needed)
	dotenvPath := filepath.Join(dir, ".env")
	_ = os.WriteFile(dotenvPath, []byte("MXPACK_ACCESS_TOKEN=tok\n"), 0o600)
	t.Setenv("MXPACK_ACCESS_TOKEN", "")
	_ = os.Unsetenv("MXPACK_ACCESS_TOKEN")

	var stdout, stderr bytes.Buffer
	code := Execute([]string{
		"plan", "--config", cfgPath, "--detailed-exitcode", "--json",
	}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("expected exit 2 for pending changes via .env, got %d (stderr=%s)", code, stderr.String())
	}

	// OS env overrides .env (wrong OS token must override valid .env token and fail with 401)
	t.Setenv("MXPACK_ACCESS_TOKEN", "wrong-os-token")
	stdout.Reset()
	stderr.Reset()
	if code := Execute([]string{"plan", "--config", cfgPath}, &stdout, &stderr); code == 0 {
		t.Fatal("expected OS env MXPACK_ACCESS_TOKEN to override .env and fail auth")
	}
	_ = os.Unsetenv("MXPACK_ACCESS_TOKEN")

	// apply -> exit 0
	stdout.Reset()
	stderr.Reset()
	code = Execute([]string{
		"apply", "--config", cfgPath, "--access-token-file", tokenFile, "--json",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("apply exit=%d stderr=%s", code, stderr.String())
	}

	// plan --detailed-exitcode again -> exit 0 (no changes)
	stdout.Reset()
	stderr.Reset()
	code = Execute([]string{
		"plan", "--config", cfgPath, "--access-token-file", tokenFile, "--detailed-exitcode",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit 0 after apply, got %d (stdout=%s stderr=%s)", code, stdout.String(), stderr.String())
	}

	// Add an unused lock entry and run `lock prune --json`
	lfPath := filepath.Join(dir, "mxpack.lock.json")
	lf, err := lockfile.Load(lfPath)
	if err != nil {
		t.Fatal(err)
	}
	lf.Set(srv.URL, "sha256:stale", lockfile.MediaEntry{MXCURL: "mxc://example.com/stale"})
	if err := lf.Save(lfPath); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	code = Execute([]string{"lock", "prune", "--config", cfgPath, "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("lock prune exit=%d stderr=%s", code, stderr.String())
	}
	var pruneOut struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &pruneOut); err != nil {
		t.Fatalf("invalid lock prune JSON: %v\n%s", err, stdout.String())
	}
	if pruneOut.Count != 1 {
		t.Fatalf("expected 1 pruned lock entry, got %d", pruneOut.Count)
	}
}
