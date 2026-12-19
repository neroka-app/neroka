package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Permissions of the image store and the name limits of a saved file.
const (
	dirMode      = 0o700
	fileMode     = 0o600
	maxSlugRunes = 32
	timeLayout   = "20060102-150405"
	maxCopies    = 100
)

// Saved names the two files of a kept image.
type Saved struct {
	Image   string
	Sidecar string
}

// Store keeps generated images and the sidecars that explain them, next to
// each other, under <data dir>/images/<tool>/. The directory is private to
// the service user: nothing in it is meant to be served.
type Store struct {
	dir string
}

// NewStore builds a store under dir.
func NewStore(dir string) *Store { return &Store{dir: dir} }

// Save writes an image and, next to it, the JSON sidecar that explains it.
// A file of the same name is never overwritten.
func (s *Store) Save(tool, slug string, image []byte, sidecar any) (Saved, error) {
	dir := filepath.Join(s.dir, tool)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return Saved{}, fmt.Errorf("create image dir %s: %w", dir, err)
	}
	if err := os.Chmod(dir, dirMode); err != nil {
		return Saved{}, fmt.Errorf("close image dir %s: %w", dir, err)
	}
	body, err := json.MarshalIndent(sidecar, "", "  ")
	if err != nil {
		return Saved{}, fmt.Errorf("encode sidecar: %w", err)
	}
	base := fmt.Sprintf("%s-%s-%s", tool, time.Now().UTC().Format(timeLayout), slug)
	for n := 1; n <= maxCopies; n++ {
		name := base
		if n > 1 {
			name = fmt.Sprintf("%s-%d", base, n)
		}
		created, createErr := create(filepath.Join(dir, name+Extension(image)), image)
		if errors.Is(createErr, os.ErrExist) {
			continue
		}
		if createErr != nil {
			return Saved{}, createErr
		}
		written, writeErr := create(filepath.Join(dir, name+".json"), append(body, '\n'))
		if errors.Is(writeErr, os.ErrExist) {
			os.Remove(created)
			continue
		}
		return Saved{Image: created, Sidecar: written}, writeErr
	}
	return Saved{}, fmt.Errorf("image dir %s: no free file name for %s", dir, base)
}

// InboundDir holds the pictures she was sent, by attachment id.
const InboundDir = "inbox"

// KeepInbound stores a picture she was sent under its id, where the tools
// find it again by that id. The id is a Discord attachment id: digits only.
func (s *Store) KeepInbound(id, filename string, data []byte) error {
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return fmt.Errorf("not an attachment id: %q", id)
	}
	dir := filepath.Join(s.dir, InboundDir)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif":
	default:
		ext = Extension(data)
	}
	_, err := create(filepath.Join(dir, id+ext), data)
	return err
}

// Inbound returns the path of a kept picture, or an error naming the id.
func (s *Store) Inbound(id string) (string, error) {
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return "", fmt.Errorf("not an attachment id: %q", id)
	}
	matches, err := filepath.Glob(filepath.Join(s.dir, InboundDir, id+".*"))
	if err != nil || len(matches) == 0 {
		return "", fmt.Errorf("no picture with id %s was kept; ask for it again", id)
	}
	return matches[0], nil
}

// create writes a new private file and returns its path.
func create(path string, data []byte) (string, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		os.Remove(path)
		return "", fmt.Errorf("write %s: %w", path, writeErr)
	}
	return path, nil
}

// Extension names an image file by its first bytes: .jpg, .png or .webp.
func Extension(image []byte) string {
	head := string(image)
	switch {
	case strings.HasPrefix(head, "\x89PNG\r\n\x1a\n"):
		return ".png"
	case strings.HasPrefix(head, "RIFF") && len(head) >= 12 && head[8:12] == "WEBP":
		return ".webp"
	default:
		return ".jpg"
	}
}

var (
	nonAlnum  = regexp.MustCompile(`[^a-zA-Z0-9]+`)
	dashes    = regexp.MustCompile(`-{2,}`)
	asciiWord = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
)

// Slug makes a file name from a text: its ASCII letters and digits,
// lower-case, in dashes, at most 32 characters; "shot" when nothing is left.
func Slug(text string) string {
	slug := dashes.ReplaceAllString(nonAlnum.ReplaceAllString(text, "-"), "-")
	runes := []rune(strings.ToLower(strings.Trim(slug, "-")))
	if len(runes) > maxSlugRunes {
		runes = []rune(strings.Trim(string(runes[:maxSlugRunes]), "-"))
	}
	if name := string(runes); asciiWord.MatchString(name) {
		return name
	}
	return "shot"
}
