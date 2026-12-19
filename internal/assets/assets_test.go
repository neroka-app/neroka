package assets_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/neroka-app/neroka/internal/assets"
	"github.com/neroka-app/neroka/internal/tools/tooltest"
)

func TestLockAndLoad(t *testing.T) {
	dir := t.TempDir()
	tooltest.Write(t, dir)
	tree, err := assets.Lock(dir)
	if err != nil {
		t.Fatalf("lock: %v", err)
	}
	if tree.Files != 13 {
		t.Errorf("%d files pinned, want 13", tree.Files)
	}
	refs := tree.Refs
	if got := refs.IDs(); !slices.Equal(got, []string{"face", "body"}) {
		t.Errorf("ids %v", got)
	}
	face := refs.Default()
	if len(face) != 1 || face[0].ID != "face" || len(face[0].SHA256) != 64 {
		t.Errorf("default refs %+v", face)
	}
	if !strings.HasPrefix(face[0].DataURL(), "data:image/jpeg;base64,") || face[0].MIME != "image/jpeg" {
		t.Error("face ref is not a jpeg data URL")
	}
	if body, ok := refs.Get("body"); !ok || body.Default || body.Size != len(tooltest.JPEG(6, 8)) {
		t.Errorf("body ref %+v found %v", body, ok)
	}
	if _, ok := refs.Get("ghost"); ok {
		t.Error("an unknown id was found")
	}
	if describe := refs.Describe(); !strings.Contains(describe, "- id=face [default]: Face reference") ||
		!strings.Contains(describe, "- id=body: Body reference") {
		t.Errorf("describe %q", describe)
	}
	if got := tree.Loupe.System; !slices.Equal(got, []string{"You are the describer."}) {
		t.Errorf("loupe system %v", got)
	}
	if got := tree.Photobooth.User; len(got) != 3 || got[1] != "Expression: {{EXPRESSION}}" {
		t.Errorf("photobooth user %v", got)
	}
	if got := tree.Modifiers.Categories; !slices.Equal(got, []string{"camera", "lighting"}) {
		t.Errorf("modifier categories %v", got)
	}
	if list := tree.Modifiers.In("camera"); len(list) != 1 || list[0].ID != "001" || list[0].Body != "Candid snapshot." {
		t.Errorf("camera modifiers %+v", list)
	}
	info, err := os.Stat(filepath.Join(dir, assets.LockFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("lock mode %v, err %v; want 0600", info, err)
	}
	again, err := assets.Load(dir)
	if err != nil || again.Files != tree.Files {
		t.Fatalf("load after lock: %v", err)
	}
}

func TestLoadNoticesChanges(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, dir string)
		want   string
	}{
		{name: "changed reference", change: func(t *testing.T, dir string) {
			t.Helper()
			replace(t, dir+"/refs/face.jpg", tooltest.JPEG(5, 5))
		}, want: "refs/face.jpg (changed)"},
		{name: "changed prompt", change: func(t *testing.T, dir string) {
			t.Helper()
			replace(t, dir+"/loupe/prompts/system/001.md", []byte("Changed."))
		}, want: "loupe/prompts/system/001.md (changed)"},
		{name: "missing file", change: func(t *testing.T, dir string) {
			t.Helper()
			if err := os.Remove(dir + "/mimic/prompts/user/001.md"); err != nil {
				t.Fatal(err)
			}
		}, want: "mimic/prompts/user/001.md (missing)"},
		{name: "added file", change: func(t *testing.T, dir string) {
			t.Helper()
			replace(t, dir+"/refs/extra.md", []byte("extra"))
		}, want: "refs/extra.md (not in the lock)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tooltest.Write(t, dir)
			if _, err := assets.Lock(dir); err != nil {
				t.Fatalf("lock: %v", err)
			}
			tt.change(t, dir)
			_, err := assets.Load(dir)
			var broken *assets.Error
			if !errors.As(err, &broken) || broken.Code != assets.CodeChanged || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("load after a change: %v, want %s with %q", err, assets.CodeChanged, tt.want)
			}
		})
	}
}

func TestLoadIgnoresDotFiles(t *testing.T) {
	dir := t.TempDir()
	tooltest.Write(t, dir)
	if _, err := assets.Lock(dir); err != nil {
		t.Fatalf("lock: %v", err)
	}
	replace(t, dir+"/.DS_Store", []byte("stray"))
	if _, err := assets.Load(dir); err != nil {
		t.Fatalf("a dot file must not matter: %v", err)
	}
}

func TestLoadNeedsALock(t *testing.T) {
	dir := t.TempDir()
	tooltest.Write(t, dir)
	_, err := assets.Load(dir)
	var broken *assets.Error
	if !errors.As(err, &broken) || broken.Code != assets.CodeInvalid || !strings.Contains(err.Error(), "nerokatools refs lock") {
		t.Fatalf("load without a lock: %v, want assets_invalid naming the fix", err)
	}
	_, err = assets.Load(filepath.Join(dir, "missing"))
	if !errors.As(err, &broken) || broken.Code != assets.CodeInvalid {
		t.Fatalf("load of a missing directory: %v, want assets_invalid", err)
	}
}

func TestManifestValidation(t *testing.T) {
	tests := []struct {
		name     string
		manifest string
		want     string
		setup    func(t *testing.T, dir string)
	}{
		{name: "empty id", manifest: `{"refs":[{"id":" ","file":"face.jpg","description":"x","default":true}]}`, want: "empty id"},
		{name: "duplicate id", manifest: `{"refs":[{"id":"face","file":"face.jpg","default":true},{"id":"face","file":"body.jpg"}]}`, want: "listed twice"},
		{name: "path in the file name", manifest: `{"refs":[{"id":"face","file":"../face.jpg","default":true}]}`, want: "bare file name"},
		{name: "directory in the file name", manifest: `{"refs":[{"id":"face","file":"refs/face.jpg","default":true}]}`, want: "bare file name"},
		{name: "unsupported type", manifest: `{"refs":[{"id":"face","file":"face.bmp","default":true}]}`, want: "not a jpeg, png or webp"},
		{name: "content differs from the name", manifest: `{"refs":[{"id":"face","file":"face.png","default":true}]}`, want: "named image/png but holds image/jpeg",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				replace(t, dir+"/refs/face.png", tooltest.JPEG(4, 4))
			}},
		{name: "not an image", manifest: `{"refs":[{"id":"face","file":"face.txt","default":true}]}`, want: "not a jpeg"},
		{name: "missing file", manifest: `{"refs":[{"id":"face","file":"gone.jpg","default":true}]}`, want: "gone.jpg"},
		{name: "no default", manifest: `{"refs":[{"id":"face","file":"face.jpg"}]}`, want: "no reference is marked default"},
		{name: "no refs", manifest: `{"refs":[]}`, want: "lists no reference"},
		{name: "broken json", manifest: `{`, want: "parse"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tooltest.Write(t, dir)
			replace(t, dir+"/refs/manifest.json", []byte(tt.manifest))
			if tt.setup != nil {
				tt.setup(t, dir)
			}
			_, err := assets.Lock(dir)
			var broken *assets.Error
			if !errors.As(err, &broken) || broken.Code != assets.CodeInvalid || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("lock of a broken tree: %v, want assets_invalid with %q", err, tt.want)
			}
		})
	}
}

func TestTreeNeedsEveryPart(t *testing.T) {
	tests := []struct {
		name   string
		remove string
	}{
		{name: "loupe prompts", remove: "/loupe/prompts/system/001.md"},
		{name: "photobooth system prompt", remove: "/photobooth/prompts/system/001.md"},
		{name: "photobooth user prompts", remove: "/photobooth/prompts/user"},
		{name: "mimic prompts", remove: "/mimic/prompts/system/001.md"},
		{name: "modifiers entirely", remove: "/photobooth/modifiers"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tooltest.Write(t, dir)
			if err := os.RemoveAll(dir + tt.remove); err != nil {
				t.Fatal(err)
			}
			if _, err := assets.Lock(dir); err == nil {
				t.Fatalf("lock without %s succeeded, want an error", tt.remove)
			}
		})
	}
}

func TestSniffMIME(t *testing.T) {
	tests := []struct {
		name string
		data []byte
		want string
	}{
		{name: "jpeg", data: tooltest.JPEG(2, 2), want: "image/jpeg"},
		{name: "png", data: tooltest.PNG(2, 2), want: "image/png"},
		{name: "webp", data: []byte("RIFF\x00\x00\x00\x00WEBPVP8 "), want: "image/webp"},
		{name: "gif", data: []byte("GIF89a\x00\x00"), want: "image/gif"},
		{name: "text", data: []byte("not an image"), want: ""},
		{name: "riff but not webp", data: []byte("RIFF\x00\x00\x00\x00WAVEfmt "), want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, ok := assets.SniffMIME(tt.data); got != tt.want || ok != (tt.want != "") {
				t.Errorf("sniff %q %v, want %q", got, ok, tt.want)
			}
		})
	}
}

func TestRender(t *testing.T) {
	fragments := []string{"First {{A}}.", "", "Expression: {{B}}", "{{C}}", "Last {{A}} and {{C}}."}
	vars := map[string]string{"{{A}}": "one", "{{B}}": "", "{{C}}": "third"}
	got := assets.Render(fragments, vars, "{{B}}")
	if want := "First one.\n\nthird\n\nLast one and third.\n"; got != want {
		t.Errorf("render %q, want %q", got, want)
	}
	if plain := assets.Render([]string{"Only."}, nil); plain != "Only.\n" {
		t.Errorf("render without vars %q", plain)
	}
	if empty := assets.Render(nil, nil); empty != "\n" {
		t.Errorf("render of nothing %q", empty)
	}
}

func replace(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
