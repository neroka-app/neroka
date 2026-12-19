// Package persona holds
// in the data directory can override at runtime.
package persona

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

//go:embed *.md
var prompts embed.FS

// OverrideFile is the path, relative to the data directory, of a file that
// replaces the embedded seed.
const OverrideFile = "persona/system.md"

// Prompt is the active system prompt.
type Prompt struct {
	Text   string
	Source string // "embedded" or the path of the override file
}

// Load returns the override from <data dir>/persona/system.md when that file
// exists and is not blank, and otherwise the embedded prompt <name>.md. A
// wrong name is an error that lists the available ones.
func Load(dataDir, name string) (Prompt, error) {
	path := filepath.Join(dataDir, OverrideFile)
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		data, readErr := prompts.ReadFile(name + ".md")
		if readErr != nil {
			return Prompt{}, fmt.Errorf("no embedded prompt %q (set %s to one of: %s): %w", name, "NEROKA_PERSONA", strings.Join(Names(), ", "), readErr)
		}
		return Prompt{Text: strings.TrimSpace(string(data)), Source: "embedded:" + name + ".md"}, nil
	case err != nil:
		return Prompt{}, fmt.Errorf("read persona override: %w", err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return Prompt{}, fmt.Errorf("persona override %s is blank", path)
	}
	return Prompt{Text: strings.TrimSpace(string(raw)), Source: path}, nil
}

// Names lists the embedded prompts, without the .md suffix.
func Names() []string {
	entries, err := fs.ReadDir(prompts, ".")
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, strings.TrimSuffix(e.Name(), ".md"))
	}
	return names
}

// LogActive records which prompt is in use.
func LogActive(log *slog.Logger, p Prompt) {
	log.Info("persona loaded", slog.String("source", p.Source), slog.Int("chars", len(p.Text)))
}
