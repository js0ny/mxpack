package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/joho/godotenv"
)

// DefaultDotenvFilename is the optional dotenv file loaded from the repository/working directory.
const DefaultDotenvFilename = ".env"

// Dotenv holds key-value pairs parsed from a .env file alongside its directory.
type Dotenv struct {
	Path   string
	Dir    string
	Values map[string]string
}

// Lookup looks up a key in the parsed .env file.
func (d *Dotenv) Lookup(key string) (string, bool) {
	if d == nil || d.Values == nil {
		return "", false
	}
	v, ok := d.Values[key]
	return v, ok
}

// LoadDotenv reads and parses a .env file from dir (or "." when dir is empty)
// without mutating process environment variables.
// If no .env file exists in dir, returns nil, nil.
func LoadDotenv(dir string) (*Dotenv, error) {
	if dir == "" {
		dir = "."
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve dotenv directory %s: %w", dir, err)
	}
	path := filepath.Join(absDir, DefaultDotenvFilename)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	vals, err := godotenv.UnmarshalBytes(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &Dotenv{
		Path:   path,
		Dir:    absDir,
		Values: vals,
	}, nil
}

// ParseDotenv parses .env content into a key-value map without mutating process env.
func ParseDotenv(content string) (map[string]string, error) {
	return godotenv.Unmarshal(content)
}
