package validate

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/js0ny/mxpack/internal/config"
	"github.com/js0ny/mxpack/internal/pack"
)

func pngBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestValidateCollectsMultipleErrors(t *testing.T) {
	dir := t.TempDir()
	packsDir := filepath.Join(dir, "packs")
	p1 := filepath.Join(packsDir, "p1")
	p2 := filepath.Join(packsDir, "p2")
	_ = os.MkdirAll(p1, 0o755)
	_ = os.MkdirAll(p2, 0o755)

	// Invalid shortcode ("bad space"), mismatched extension (.webp containing PNG), missing avatar
	_ = os.WriteFile(filepath.Join(p1, "bad space.png"), pngBytes(t), 0o644)
	_ = os.WriteFile(filepath.Join(p1, "fake.webp"), pngBytes(t), 0o644)
	_ = os.WriteFile(filepath.Join(p1, pack.ManifestFilename), []byte(`
state_key = "dup"
avatar = "missing.png"
usage = ["bogus"]
`), 0o644)

	// Duplicate state_key in p2
	_ = os.WriteFile(filepath.Join(p2, "ok.png"), pngBytes(t), 0o644)
	_ = os.WriteFile(filepath.Join(p2, pack.ManifestFilename), []byte(`
state_key = "dup"
`), 0o644)

	cfgPath := filepath.Join(dir, "mxpack.toml")
	_ = os.WriteFile(cfgPath, []byte(`
version = 1
[matrix]
homeserver = "ftp://bad.example.com"
access_token = "should-not-be-here"

[[rooms]]
id = "not-a-room-id"
name = "r1"
packs_dir = "packs"
`), 0o644)

	cfg, err := config.LoadRepo(cfgPath)
	if err != nil {
		t.Fatalf("LoadRepo: %v", err)
	}
	res := Repository(cfg)
	if !res.HasErrors() {
		t.Fatal("expected validation errors")
	}

	joined := ""
	for _, iss := range res.Issues {
		joined += fmt.Sprintf("[%s] %s (%s): %s\n", iss.Severity, iss.Path, iss.Field, iss.Message)
	}

	checks := []string{
		"plaintext access tokens are not allowed",
		"must use http or https",
		"invalid Matrix room ID",
		"must match ^[a-zA-Z0-9_-]+$",
		"does not match detected image type",
		"invalid usage",
		"duplicate state_key",
		"avatar",
	}
	for _, want := range checks {
		if !strings.Contains(joined, want) {
			t.Errorf("expected validation output to contain %q, got:\n%s", want, joined)
		}
	}
}

func TestValidatePDUBudget(t *testing.T) {
	dir := t.TempDir()
	packDir := filepath.Join(dir, "packs", "huge")
	_ = os.MkdirAll(packDir, 0o755)

	data := pngBytes(t)
	_ = os.WriteFile(filepath.Join(packDir, "base.png"), data, 0o644)

	var sb strings.Builder
	sb.WriteString("display_name = \"Huge Pack\"\n")
	// ~350 entries with long bodies will easily exceed 60KB.
	longBody := strings.Repeat("a", 150)
	for i := range 350 {
		fmt.Fprintf(&sb, "[images.sticker_%03d]\nfile = \"base.png\"\nbody = %q\n", i, longBody)
	}
	_ = os.WriteFile(filepath.Join(packDir, pack.ManifestFilename), []byte(sb.String()), 0o644)

	cfgPath := filepath.Join(dir, "mxpack.toml")
	_ = os.WriteFile(cfgPath, []byte(`
version = 1
[matrix]
homeserver = "https://matrix.example.com"

[[rooms]]
id = "!huge:example.com"
name = "stickers"
packs_dir = "packs"
`), 0o644)

	cfg, err := config.LoadRepo(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	res := Repository(cfg)
	if !res.HasErrors() {
		t.Fatal("expected PDU size budget error")
	}
	found := false
	for _, iss := range res.Issues {
		if strings.Contains(iss.Message, "exceeds safe PDU budget") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected PDU budget error, got issues: %+v", res.Issues)
	}
}

func TestValidateAcceptsRoomV12IDWithoutServerSuffix(t *testing.T) {
	dir := t.TempDir()
	packDir := filepath.Join(dir, "packs", "cat")
	_ = os.MkdirAll(packDir, 0o755)
	_ = os.WriteFile(filepath.Join(packDir, "hi.png"), pngBytes(t), 0o644)
	_ = os.WriteFile(filepath.Join(packDir, pack.ManifestFilename), []byte("display_name = \"Cat\"\n"), 0o644)

	cfgPath := filepath.Join(dir, "mxpack.toml")
	_ = os.WriteFile(cfgPath, []byte(`
version = 1
[matrix]
homeserver = "https://matrix.example.com"

[[rooms]]
id = "!EEPRkUZdoTSkhBFjUwcBTgSTzUUsR-MJNWWZT_rDWeY"
name = "stickers"
packs_dir = "packs"
`), 0o644)

	cfg, err := config.LoadRepo(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	res := Repository(cfg)
	if res.HasErrors() {
		t.Fatalf("expected Matrix room v12 ID without :server to pass validation, got issues: %+v", res.Issues)
	}
}
