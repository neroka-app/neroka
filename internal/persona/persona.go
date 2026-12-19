// Package persona holds
// in the data directory can override at runtime.
package persona

import (
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

//go:embed seed.md
var seed string

// OverrideFile is the path, relative to the data directory, of a file that
// replaces the embedded seed.
const OverrideFile = "persona/system.md"

// Prompt is the active system prompt.
type Prompt struct {
	Text   string
	Source string // "embedded" or the path of the override file
}

// Load returns the override from <data dir>/persona/system.md when that file
// exists and is not blank, and the embedded seed otherwise.
func Load(dataDir string) (Prompt, error) {
	path := filepath.Join(dataDir, OverrideFile)
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return Prompt{Text: strings.TrimSpace(seed), Source: "embedded"}, nil
	case err != nil:
		return Prompt{}, fmt.Errorf("read persona override: %w", err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return Prompt{}, fmt.Errorf("persona override %s is blank", path)
	}
	return Prompt{Text: strings.TrimSpace(string(raw)), Source: path}, nil
}

// LogActive records which prompt is in use.
func LogActive(log *slog.Logger, p Prompt) {
	log.Info("persona loaded", slog.String("source", p.Source), slog.Int("chars", len(p.Text)))
}
