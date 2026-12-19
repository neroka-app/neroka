package persona_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neroka-app/neroka/internal/persona"
)

func TestLoadEmbedded(t *testing.T) {
	p, err := persona.Load(t.TempDir())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if p.Source != "embedded" {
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

	p, err := persona.Load(dir)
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

	if _, err := persona.Load(dir); err == nil {
		t.Fatal("expected an error for a blank override")
	}
}
