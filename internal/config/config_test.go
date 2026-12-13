package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadRepoAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "repo.token")
	if err := os.WriteFile(tokenFile, []byte("  repo-secret \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cliTokenFile := filepath.Join(dir, "cli.token")
	if err := os.WriteFile(cliTokenFile, []byte("cli-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envTokenFile := filepath.Join(dir, "env.token")
	if err := os.WriteFile(envTokenFile, []byte("env-file-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(dir, "mxpack.toml")
	content := `
version = 1
[matrix]
homeserver = "https://repo.example.com/"
access_token_file = "repo.token"

[[rooms]]
id = "!room:example.com"
name = "main"
packs_dir = "packs"
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	repo, err := LoadRepo(cfgPath)
	if err != nil {
		t.Fatalf("LoadRepo: %v", err)
	}
	if len(repo.Undecoded) != 0 {
		t.Fatalf("unexpected undecoded keys: %v", repo.Undecoded)
	}
	if got := repo.EffectiveSchema(); got != "stable" {
		t.Fatalf("default EffectiveSchema = %q, want stable", got)
	}

	emptyEnv := func(string) (string, bool) { return "", false }

	// Homeserver precedence: CLI > env > repo
	if got := ResolveHomeserver(repo, Overrides{Homeserver: "https://cli.example.com/", EnvLookup: emptyEnv}); got != "https://cli.example.com" {
		t.Fatalf("CLI homeserver = %q", got)
	}
	if got := ResolveHomeserver(repo, Overrides{EnvLookup: func(k string) (string, bool) {
		if k == "MXPACK_HOMESERVER" {
			return "https://env.example.com/", true
		}
		return "", false
	}}); got != "https://env.example.com" {
		t.Fatalf("env homeserver = %q", got)
	}
	if got := ResolveHomeserver(repo, Overrides{EnvLookup: emptyEnv}); got != "https://repo.example.com" {
		t.Fatalf("repo homeserver = %q", got)
	}

	// Token precedence: CLI file > OS env token > OS env file > .env token > .env file > repo file
	dotenvTokenFile := filepath.Join(dir, "dotenv.token")
	if err := os.WriteFile(dotenvTokenFile, []byte("dotenv-file-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dotenvWithToken := &Dotenv{
		Dir: dir,
		Values: map[string]string{
			"MXPACK_HOMESERVER":        "https://dotenv.example.com/",
			"MXPACK_ACCESS_TOKEN":      "dotenv-secret",
			"MXPACK_ACCESS_TOKEN_FILE": "dotenv.token",
		},
	}
	dotenvWithFileOnly := &Dotenv{
		Dir: dir,
		Values: map[string]string{
			"MXPACK_ACCESS_TOKEN":      "",
			"MXPACK_ACCESS_TOKEN_FILE": "dotenv.token",
		},
	}

	// Homeserver: OS env beats .env; .env beats repo.
	if got := ResolveHomeserver(repo, Overrides{Dotenv: dotenvWithToken, EnvLookup: emptyEnv}); got != "https://dotenv.example.com" {
		t.Fatalf(".env homeserver = %q", got)
	}
	if got := ResolveHomeserver(repo, Overrides{
		Dotenv: dotenvWithToken,
		EnvLookup: func(k string) (string, bool) {
			return "https://env.example.com/", k == "MXPACK_HOMESERVER"
		},
	}); got != "https://env.example.com" {
		t.Fatalf("OS env should beat .env for homeserver, got %q", got)
	}

	tok, err := ResolveAccessToken(repo, Overrides{
		AccessTokenFile: cliTokenFile,
		Dotenv:          dotenvWithToken,
		EnvLookup:       func(k string) (string, bool) { return "env-secret", k == "MXPACK_ACCESS_TOKEN" },
	})
	if err != nil || tok != "cli-secret" {
		t.Fatalf("CLI token got (%q, %v), want cli-secret", tok, err)
	}

	tok, err = ResolveAccessToken(repo, Overrides{
		Dotenv:    dotenvWithToken,
		EnvLookup: func(k string) (string, bool) { return " env-secret ", k == "MXPACK_ACCESS_TOKEN" },
	})
	if err != nil || tok != "env-secret" {
		t.Fatalf("OS env token should beat .env, got (%q, %v)", tok, err)
	}

	tok, err = ResolveAccessToken(repo, Overrides{
		Dotenv:    dotenvWithToken,
		EnvLookup: func(k string) (string, bool) { return envTokenFile, k == "MXPACK_ACCESS_TOKEN_FILE" },
	})
	if err != nil || tok != "env-file-secret" {
		t.Fatalf("OS env file token should beat .env, got (%q, %v)", tok, err)
	}

	tok, err = ResolveAccessToken(repo, Overrides{Dotenv: dotenvWithToken, EnvLookup: emptyEnv})
	if err != nil || tok != "dotenv-secret" {
		t.Fatalf(".env token got (%q, %v), want dotenv-secret", tok, err)
	}

	tok, err = ResolveAccessToken(repo, Overrides{Dotenv: dotenvWithFileOnly, EnvLookup: emptyEnv})
	if err != nil || tok != "dotenv-file-secret" {
		t.Fatalf(".env file token got (%q, %v), want dotenv-file-secret", tok, err)
	}

	tok, err = ResolveAccessToken(repo, Overrides{EnvLookup: emptyEnv})
	if err != nil || tok != "repo-secret" {
		t.Fatalf("repo token got (%q, %v), want repo-secret", tok, err)
	}

	// Fails explicitly when no token is configured anywhere in working-dir scope.
	repo.Matrix.AccessTokenFile = ""
	if _, err := ResolveAccessToken(repo, Overrides{EnvLookup: emptyEnv}); err == nil {
		t.Fatal("expected error when no token is configured")
	}
}

func TestReadSecretFileFailures(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.token")
	if err := os.WriteFile(empty, []byte("   \n\t "), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSecretFile(empty); err == nil {
		t.Fatal("expected error for empty secret file")
	}
	if _, err := ReadSecretFile(filepath.Join(dir, "missing.token")); err == nil {
		t.Fatal("expected error for missing secret file")
	}
}
