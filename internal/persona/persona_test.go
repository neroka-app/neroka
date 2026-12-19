package persona_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/neroka-app/neroka/internal/persona"
)

func TestLoadEmbedded(t *testing.T) {
	p, err := persona.Load(t.TempDir(), "seed")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if p.Source != "embedded:seed.md" {
		t.Errorf("source: %q", p.Source)
	}
	for _, want := range []string{"Neroka", "lowercase", "minors", "school settings", "English"} {
		if !strings.Contains(p.Text, want) {
			t.Errorf("seed lacks %q", want)
		}
	}
	if lines := strings.Count(p.Text, "\n") + 1; lines > 20 {
		t.Errorf("seed has %d lines, want about 15", lines)
	}
}

// The full prompt (docs/persona.md) is embedded beside the seed: 600 to 900
// words, and it carries the one closed line and the plain yes.
func TestLoadNeroka(t *testing.T) {
	p, err := persona.Load(t.TempDir(), "neroka")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if p.Source != "embedded:neroka.md" {
		t.Errorf("source: %q", p.Source)
	}
	for _, want := range []string{"neroka", "oppa", "lowercase", "minors", "school settings", "whether you are an ai"} {
		if !strings.Contains(p.Text, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if words := len(strings.Fields(p.Text)); words < 600 || words > 900 {
		t.Errorf("prompt has %d words, want 600 to 900", words)
	}
}

func TestLoadOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, persona.OverrideFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("  be terse\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	p, err := persona.Load(dir, "seed")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if p.Text != "be terse" || p.Source != path {
		t.Errorf("override not used: %+v", p)
	}
}

func TestLoadBlankOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, persona.OverrideFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	if _, err := persona.Load(dir, "seed"); err == nil {
		t.Fatal("expected an error for a blank override")
	}
}

// NEROKA_PERSONA picks any .md file embedded under persona/ by name; a
// wrong name names the available ones.
func TestLoadSelectsEmbeddedPromptByName(t *testing.T) {
	if _, err := persona.Load(t.TempDir(), "no-such-persona"); err == nil || !strings.Contains(err.Error(), "available") && !strings.Contains(err.Error(), "one of") {
		t.Fatalf("want an error that lists the available prompts, got %v", err)
	} else if !strings.Contains(err.Error(), "seed") {
		t.Errorf("error does not name the seed: %v", err)
	}
	if names := persona.Names(); !slices.Contains(names, "seed") || !slices.Contains(names, "neroka") {
		t.Errorf("Names: %v", names)
	}
}

// The file override wins over the selected name.
func TestOverrideBeatsSelectedName(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, persona.OverrideFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("be terse\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	p, err := persona.Load(dir, "does-not-matter")
	if err != nil || p.Text != "be terse" || p.Source != path {
		t.Errorf("override not used: %+v %v", p, err)
	}
}
