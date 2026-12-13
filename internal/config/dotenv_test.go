package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseDotenv(t *testing.T) {
	input := `
# Comment line
MXPACK_HOMESERVER=https://matrix.example.com # inline comment
export MXPACK_ACCESS_TOKEN="syt_abc#notcomment_val"
SINGLE='literal \n #keep'
EMPTY=
URL_WITH_HASH=https://example.com/#frag
EXPANDED="${MXPACK_HOMESERVER}/_matrix"
`
	vals, err := ParseDotenv(input)
	if err != nil {
		t.Fatalf("ParseDotenv: %v", err)
	}

	checks := map[string]string{
		"MXPACK_HOMESERVER":   "https://matrix.example.com",
		"MXPACK_ACCESS_TOKEN": "syt_abc#notcomment_val",
		"SINGLE":              `literal \n #keep`,
		"EMPTY":               "",
		"URL_WITH_HASH":       "https://example.com/#frag",
		"EXPANDED":            "https://matrix.example.com/_matrix",
	}
	for k, want := range checks {
		if got, ok := vals[k]; !ok || got != want {
			t.Errorf("key %s = (%q, %v), want %q", k, got, ok, want)
		}
	}
}

func TestLoadDotenvMissingAndPresent(t *testing.T) {
	dir := t.TempDir()
	d, err := LoadDotenv(dir)
	if err != nil {
		t.Fatalf("LoadDotenv missing: %v", err)
	}
	if d != nil {
		t.Fatalf("expected nil dotenv when .env is absent, got %+v", d)
	}

	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("MXPACK_ACCESS_TOKEN=tok123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err = LoadDotenv(dir)
	if err != nil {
		t.Fatalf("LoadDotenv present: %v", err)
	}
	if v, ok := d.Lookup("MXPACK_ACCESS_TOKEN"); !ok || v != "tok123" {
		t.Fatalf("Lookup got (%q, %v), want tok123", v, ok)
	}
	// Must not mutate process environment.
	if _, leaked := os.LookupEnv("MXPACK_ACCESS_TOKEN"); leaked {
		t.Fatal("LoadDotenv must not mutate process environment")
	}
}
