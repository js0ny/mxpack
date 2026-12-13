package pack

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func makePNGBytes(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, c)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLoadPackAutoDiscoveryOverridesAndEmptyStateKey(t *testing.T) {
	dir := t.TempDir()
	packDir := filepath.Join(dir, "default")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}

	happyBytes := makePNGBytes(t, 128, 128, color.RGBA{R: 10, A: 255})
	cryBytes := makePNGBytes(t, 256, 256, color.RGBA{G: 20, A: 255})
	avatarBytes := makePNGBytes(t, 64, 64, color.RGBA{B: 30, A: 255})
	ignoredBytes := makePNGBytes(t, 32, 32, color.RGBA{R: 40, A: 255})

	_ = os.WriteFile(filepath.Join(packDir, "happy.png"), happyBytes, 0o644)
	_ = os.WriteFile(filepath.Join(packDir, "cry.png"), cryBytes, 0o644)
	_ = os.WriteFile(filepath.Join(packDir, "_avatar.png"), avatarBytes, 0o644)
	_ = os.WriteFile(filepath.Join(packDir, "skip_me.png"), ignoredBytes, 0o644)

	manifest := `
state_key = ""
display_name = "Default Pack"
avatar = "_avatar.png"
exclude = ["skip_*"]

[images.custom_cry]
file = "cry.png"
body = "Crying"
usage = ["sticker"]
`
	if err := os.WriteFile(filepath.Join(packDir, ManifestFilename), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	lp := LoadPack(packDir, []string{"sticker", "emoticon"})
	if lp.ManifestErr != nil {
		t.Fatalf("ManifestErr: %v", lp.ManifestErr)
	}
	if len(lp.ScanErrors) != 0 {
		t.Fatalf("ScanErrors: %+v", lp.ScanErrors)
	}
	if lp.StateKey != "" {
		t.Fatalf("expected empty state_key, got %q", lp.StateKey)
	}
	if len(lp.Assets) != 2 {
		t.Fatalf("expected 2 assets (custom_cry, happy), got %d: %+v", len(lp.Assets), lp.Assets)
	}
	if lp.Assets[0].Shortcode != "custom_cry" || lp.Assets[0].Body != "Crying" {
		t.Fatalf("unexpected asset[0]: %+v", lp.Assets[0])
	}
	if lp.Assets[1].Shortcode != "happy" || lp.Assets[1].Info.Width != 128 {
		t.Fatalf("unexpected asset[1]: %+v", lp.Assets[1])
	}
	if lp.Avatar == nil || lp.Avatar.RelPath != "_avatar.png" || lp.Avatar.Info.Width != 64 {
		t.Fatalf("unexpected avatar: %+v", lp.Avatar)
	}

	content := lp.BuildEventContent(func(sha string) string { return "mxc://example.com/" + sha[7:15] })
	if content.Pack == nil || content.Pack.DisplayName != "Default Pack" || content.Pack.AvatarURL == "" {
		t.Fatalf("unexpected pack meta: %+v", content.Pack)
	}
	if len(content.Images) != 2 {
		t.Fatalf("expected 2 images in event content, got %d", len(content.Images))
	}
}

func TestEqualEventContentUsageOrderInsensitive(t *testing.T) {
	a := EventContent{
		Pack: &PackMeta{
			DisplayName: "Cats",
			Usage:       []string{"sticker", "emoticon"},
		},
		Images: map[string]ImageEntry{
			"cat": {
				URL:   "mxc://example.com/1",
				Usage: []string{"sticker", "emoticon"},
				Info:  &ImageInfo{MIMEType: "image/png", Width: 64, Height: 64, Size: 100},
			},
		},
	}
	b := EventContent{
		Pack: &PackMeta{
			DisplayName: "Cats",
			Usage:       []string{"emoticon", "sticker"},
		},
		Images: map[string]ImageEntry{
			"cat": {
				URL:   "mxc://example.com/1",
				Usage: []string{"emoticon", "sticker"},
				Info:  &ImageInfo{MIMEType: "image/png", Width: 64, Height: 64, Size: 100},
			},
		},
	}
	if !EqualEventContent(a, b) {
		t.Fatal("expected usage ordering difference to be semantically equal")
	}
}
