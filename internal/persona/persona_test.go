package persona_test

import (
	"os"
	"path/filepath"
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
	if names := persona.Names(); len(names) < 1 || names[0] != "seed" {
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
