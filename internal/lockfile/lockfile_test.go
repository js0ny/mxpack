package lockfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLockfileSaveLoadAndPrune(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mxpack.lock.json")

	// Missing file loads as empty.
	lf, err := Load(path)
	if err != nil {
		t.Fatalf("Load missing: %v", err)
	}
	if lf.Version != CurrentVersion || len(lf.Media) != 0 {
		t.Fatalf("unexpected initial lockfile: %+v", lf)
	}

	lf.Set("https://a.example.com/", "sha256:111", MediaEntry{
		MXCURL:     "mxc://a.example.com/one",
		MIMEType:   "image/webp",
		Width:      512,
		Height:     512,
		Size:       1024,
		UploadedAt: "2026-12-12T00:00:00Z",
	})
	lf.Set("https://a.example.com", "sha256:222", MediaEntry{
		MXCURL:     "mxc://a.example.com/two",
		MIMEType:   "image/png",
		Width:      128,
		Height:     128,
		Size:       512,
		UploadedAt: "2026-12-12T00:00:00Z",
	})
	lf.Set("https://b.example.com", "sha256:333", MediaEntry{
		MXCURL:     "mxc://b.example.com/three",
		MIMEType:   "image/png",
		Width:      64,
		Height:     64,
		Size:       256,
		UploadedAt: "2026-12-12T00:00:00Z",
	})

	if err := lf.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatalf("expected trailing newline in lockfile")
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	entry, ok := loaded.Lookup("https://a.example.com", "sha256:111")
	if !ok || entry.MXCURL != "mxc://a.example.com/one" {
		t.Fatalf("Lookup failed: (%+v, %v)", entry, ok)
	}

	// Prune only homeserver A keeping sha256:111; homeserver B remains intact.
	pruned := loaded.Prune("https://a.example.com", map[string]struct{}{"sha256:111": {}})
	if len(pruned) != 1 || pruned[0].SHA256 != "sha256:222" {
		t.Fatalf("unexpected pruned entries: %+v", pruned)
	}
	if _, ok := loaded.Lookup("https://b.example.com", "sha256:333"); !ok {
		t.Fatalf("expected homeserver B entry to remain intact")
	}
}
