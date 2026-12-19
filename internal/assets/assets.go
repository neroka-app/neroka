// Package assets loads the tool assets from one directory in the data
// directory: the identity reference images, the prompt fragments and the
// modifier files. A lock file pins the SHA-256 of every file, so a changed
// reference is noticed before it reaches the provider.
package assets

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Names inside the asset directory.
const (
	// LockFile pins every file of the tree. Lock writes it.
	LockFile = "lock.json"
	// RefsDir holds manifest.json and the reference images.
	RefsDir = "refs"

	manifestFile = "manifest.json"
	systemDir    = "system"
	userDir      = "user"
	modifiersDir = "modifiers"
	promptsDir   = "prompts"
)

// Reason codes of an unusable tree.
const (
	// CodeInvalid: the tree is incomplete or wrong.
	CodeInvalid = "assets_invalid"
	// CodeChanged: the tree differs from its lock.
	CodeChanged = "assets_changed"
)

// maxNamedDiff keeps the message of a changed tree readable.
const maxNamedDiff = 3

// Error says why a tree cannot be used. Code is CodeInvalid or CodeChanged.
type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string { return e.Code + ": " + e.Err.Error() }

// Unwrap exposes the detail to errors.Is and errors.As.
func (e *Error) Unwrap() error { return e.Err }

func invalidf(format string, args ...any) error {
	return &Error{Code: CodeInvalid, Err: fmt.Errorf(format, args...)}
}

// Tree is a loaded asset directory.
type Tree struct {
	Dir        string
	Refs       *Refs
	Loupe      Prompts
	Photobooth Prompts
	Modifiers  Modifiers
	Mimic      Prompts
	Files      int // files pinned by the lock
}

// Load checks the tree in dir against its lock, then reads and validates it.
// A file that changed, appeared or went missing since Lock stops the tools
// before anything is read into a prompt.
func Load(dir string) (*Tree, error) {
	files, err := hashTree(dir)
	if err != nil {
		return nil, err
	}
	lock, err := readLock(dir)
	if err != nil {
		return nil, err
	}
	if diff := lock.diff(files); diff != "" {
		return nil, &Error{Code: CodeChanged, Err: errors.New(diff)}
	}
	tree, err := build(dir)
	if err != nil {
		return nil, err
	}
	tree.Files = len(files)
	return tree, nil
}

// Lock reads and validates the tree in dir and writes its lock, replacing an
// older one. Run it after importing assets and after changing one on purpose:
// Load refuses a tree that differs from its lock.
func Lock(dir string) (*Tree, error) {
	files, err := hashTree(dir)
	if err != nil {
		return nil, err
	}
	tree, err := build(dir)
	if err != nil {
		return nil, err
	}
	tree.Files = len(files)
	body, err := json.MarshalIndent(lock{Version: 1, Files: files}, "", "  ")
	if err != nil {
		return nil, invalidf("encode %s: %w", LockFile, err)
	}
	path := filepath.Join(dir, LockFile)
	if writeErr := os.WriteFile(path, append(body, '\n'), 0o600); writeErr != nil {
		return nil, invalidf("write %s: %w", path, writeErr)
	}
	return tree, nil
}

// build reads and validates every part of the tree.
func build(dir string) (*Tree, error) {
	refs, err := LoadRefs(filepath.Join(dir, RefsDir))
	if err != nil {
		return nil, err
	}
	tree := &Tree{Dir: dir, Refs: refs}
	if tree.Loupe, err = LoadPrompts(filepath.Join(dir, "loupe", promptsDir)); err != nil {
		return nil, err
	}
	if tree.Photobooth, err = LoadPrompts(filepath.Join(dir, "photobooth", promptsDir)); err != nil {
		return nil, err
	}
	if tree.Modifiers, err = LoadModifiers(filepath.Join(dir, "photobooth", modifiersDir)); err != nil {
		return nil, err
	}
	if tree.Mimic, err = LoadPrompts(filepath.Join(dir, "mimic", promptsDir)); err != nil {
		return nil, err
	}
	return tree, nil
}

// hashTree returns the SHA-256 of every file under dir, by slash-separated
// relative path. Dot files and the lock itself are left out.
func hashTree(dir string) (map[string]string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, invalidf("read %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, invalidf("%s is not a directory", dir)
	}
	files := map[string]string{}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return invalidf("read %s: %w", path, err)
		case d.IsDir() || strings.HasPrefix(d.Name(), "."):
			return nil
		case path == filepath.Join(dir, LockFile):
			return nil
		}
		sum, err := fileSHA256(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return invalidf("read %s: %w", path, err)
		}
		files[filepath.ToSlash(rel)] = sum
		return nil
	})
	return files, err
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", invalidf("read %s: %w", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, copyErr := io.Copy(h, f); copyErr != nil {
		return "", invalidf("read %s: %w", path, copyErr)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type lock struct {
	Version int               `json:"version"`
	Files   map[string]string `json:"files"`
}

func readLock(dir string) (lock, error) {
	path := filepath.Join(dir, LockFile)
	body, err := os.ReadFile(path)
	if err != nil {
		return lock{}, invalidf("%s (run: nerokatools refs lock): %w", path, err)
	}
	var l lock
	if parseErr := json.Unmarshal(body, &l); parseErr != nil {
		return lock{}, invalidf("parse %s: %w", path, parseErr)
	}
	if l.Version != 1 || len(l.Files) == 0 {
		return lock{}, invalidf("%s is not a lock written by nerokatools refs lock", path)
	}
	return l, nil
}

// diff describes how the files differ from the lock, or returns "".
func (l lock) diff(files map[string]string) string {
	var names []string
	for name, pinned := range l.Files {
		if sum, ok := files[name]; !ok {
			names = append(names, name+" (missing)")
		} else if sum != pinned {
			names = append(names, name+" (changed)")
		}
	}
	for name := range files {
		if _, ok := l.Files[name]; !ok {
			names = append(names, name+" (not in the lock)")
		}
	}
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	shown := names
	if len(names) > maxNamedDiff {
		shown = names[:maxNamedDiff]
	}
	return fmt.Sprintf("%d files differ from %s: %s", len(names), LockFile, strings.Join(shown, ", "))
}

// Ref is one identity reference image of the manifest.
type Ref struct {
	ID          string   `json:"id"`
	File        string   `json:"file"`
	Description string   `json:"description"`
	Default     bool     `json:"default"`
	Tags        []string `json:"tags,omitempty"`

	MIME   string `json:"-"` // read from the file content
	SHA256 string `json:"-"`
	Size   int    `json:"-"`

	data []byte
}

// Data returns the image bytes.
func (r *Ref) Data() []byte { return r.data }

// DataURL returns the image as the base64 data URL the provider takes.
func (r *Ref) DataURL() string {
	return "data:" + r.MIME + ";base64," + base64.StdEncoding.EncodeToString(r.data)
}

// Refs is the validated reference set.
type Refs struct {
	refs []*Ref
}

// All returns every reference, in manifest order. The slice belongs to Refs.
func (r *Refs) All() []*Ref { return r.refs }

// Default returns the references the manifest marks as default.
func (r *Refs) Default() []*Ref {
	var out []*Ref
	for _, ref := range r.refs {
		if ref.Default {
			out = append(out, ref)
		}
	}
	return out
}

// Get returns the reference with the id.
func (r *Refs) Get(id string) (*Ref, bool) {
	for _, ref := range r.refs {
		if ref.ID == id {
			return ref, true
		}
	}
	return nil, false
}

// Describe lists every reference for the plan model, which may add ids
// from the list in the "refs" field of its plan.
func (r *Refs) Describe() string {
	lines := make([]string, 0, len(r.refs))
	for _, ref := range r.refs {
		line := "- id=" + ref.ID
		if ref.Default {
			line += " [default]"
		}
		lines = append(lines, line+": "+ref.Description)
	}
	return strings.Join(lines, "\n")
}

// IDs lists the reference ids, in manifest order.
func (r *Refs) IDs() []string {
	ids := make([]string, 0, len(r.refs))
	for _, ref := range r.refs {
		ids = append(ids, ref.ID)
	}
	return ids
}

type manifest struct {
	Refs []*Ref `json:"refs"`
}

// LoadRefs reads manifest.json and the images of a reference directory and
// validates them together. One reference must be the default: it is the face
// reference that is attached to every image.
func LoadRefs(dir string) (*Refs, error) {
	path := filepath.Join(dir, manifestFile)
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, invalidf("%s: %w", path, err)
	}
	var m manifest
	if parseErr := json.Unmarshal(body, &m); parseErr != nil {
		return nil, invalidf("parse %s: %w", path, parseErr)
	}
	if len(m.Refs) == 0 {
		return nil, invalidf("%s lists no reference", path)
	}
	var problems []error
	seen := map[string]bool{}
	hasDefault := false
	for _, ref := range m.Refs {
		ref.ID = strings.TrimSpace(ref.ID)
		switch {
		case ref.ID == "":
			problems = append(problems, errors.New("a reference has an empty id"))
			continue
		case seen[ref.ID]:
			problems = append(problems, fmt.Errorf("reference %q is listed twice", ref.ID))
			continue
		default:
			seen[ref.ID] = true
		}
		problems = append(problems, readRef(dir, ref)...)
		hasDefault = hasDefault || ref.Default
	}
	if !hasDefault {
		problems = append(problems, errors.New("no reference is marked default; the face reference is attached to every image"))
	}
	if joinErr := errors.Join(problems...); joinErr != nil {
		return nil, invalidf("%s: %w", path, joinErr)
	}
	return &Refs{refs: m.Refs}, nil
}

// readRef loads one reference image and returns what is wrong with it.
func readRef(dir string, ref *Ref) []error {
	if ref.File == "" || filepath.Base(ref.File) != ref.File || ref.File == "." {
		return []error{fmt.Errorf("reference %q: file %q is not a bare file name", ref.ID, ref.File)}
	}
	want, ok := mimeOfExt(ref.File)
	if !ok {
		return []error{fmt.Errorf("reference %q: file %q is not a jpeg, png or webp", ref.ID, ref.File)}
	}
	data, err := os.ReadFile(filepath.Join(dir, ref.File))
	if err != nil {
		return []error{fmt.Errorf("reference %q: %w", ref.ID, err)}
	}
	have, ok := SniffMIME(data)
	if !ok {
		return []error{fmt.Errorf("reference %q: file %q is not a jpeg, png or webp image", ref.ID, ref.File)}
	}
	if have != want {
		return []error{fmt.Errorf("reference %q: file %q is named %s but holds %s", ref.ID, ref.File, want, have)}
	}
	sum := sha256.Sum256(data)
	ref.MIME, ref.data, ref.Size = have, data, len(data)
	ref.SHA256 = hex.EncodeToString(sum[:])
	return nil
}

// mimeOfExt maps a supported file extension to its MIME type.
func mimeOfExt(file string) (string, bool) {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".png":
		return "image/png", true
	case ".webp":
		return "image/webp", true
	default:
		return "", false
	}
}

// SniffMIME names an image by its first bytes: jpeg, png, webp or gif.
func SniffMIME(data []byte) (string, bool) {
	head := string(data)
	switch {
	case strings.HasPrefix(head, "\xff\xd8\xff"):
		return "image/jpeg", true
	case strings.HasPrefix(head, "\x89PNG\r\n\x1a\n"):
		return "image/png", true
	case strings.HasPrefix(head, "RIFF") && len(head) >= 12 && head[8:12] == "WEBP":
		return "image/webp", true
	case strings.HasPrefix(head, "GIF87a") || strings.HasPrefix(head, "GIF89a"):
		return "image/gif", true
	default:
		return "", false
	}
}

// Prompts is a set of numbered prompt fragments.
type Prompts struct {
	System []string // in file order
	User   []string // in file order
}

// LoadPrompts reads the system and user fragments of a prompts directory.
func LoadPrompts(dir string) (Prompts, error) {
	system, err := loadFragments(filepath.Join(dir, systemDir))
	if err != nil {
		return Prompts{}, err
	}
	user, err := loadFragments(filepath.Join(dir, userDir))
	if err != nil {
		return Prompts{}, err
	}
	if len(system) == 0 || len(user) == 0 {
		return Prompts{}, invalidf("%s has no %s or %s fragment", dir, systemDir, userDir)
	}
	return Prompts{System: system, User: user}, nil
}

func loadFragments(dir string) ([]string, error) {
	names, err := fragmentNames(dir)
	if err != nil {
		return nil, err
	}
	parts := make([]string, 0, len(names))
	for _, name := range names {
		body, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil {
			return nil, invalidf("read %s: %w", filepath.Join(dir, name), readErr)
		}
		if text := strings.TrimSpace(string(body)); text != "" {
			parts = append(parts, text)
		}
	}
	return parts, nil
}

// fragmentNames lists the .md files of a directory, by name.
func fragmentNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, invalidf("read %s: %w", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") {
			names = append(names, entry.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

// Render joins the fragments with a blank line between them, replacing each
// placeholder in vars. A fragment that holds one of the drop placeholders
// with a blank value is left out, as if it was never written.
func Render(fragments []string, vars map[string]string, drop ...string) string {
	parts := make([]string, 0, len(fragments))
	for _, fragment := range fragments {
		if skips(fragment, vars, drop) {
			continue
		}
		text := fragment
		for name, value := range vars {
			text = strings.ReplaceAll(text, name, value)
		}
		if text = strings.TrimSpace(text); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n") + "\n"
}

func skips(fragment string, vars map[string]string, drop []string) bool {
	for _, name := range drop {
		if strings.Contains(fragment, name) && strings.TrimSpace(vars[name]) == "" {
			return true
		}
	}
	return false
}

// Modifier is one file of a modifier category.
type Modifier struct {
	Category string
	ID       string // the file name without .md
	Body     string
}

// Modifiers is the modifier pool, by category.
type Modifiers struct {
	Categories []string // sorted
	items      map[string][]Modifier
}

// In lists the modifiers of a category, in file order.
func (m Modifiers) In(category string) []Modifier { return m.items[category] }

// LoadModifiers reads <dir>/<category>/*.md. A category without a fragment
// is left out; at least one must remain.
func LoadModifiers(dir string) (Modifiers, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Modifiers{}, invalidf("read %s: %w", dir, err)
	}
	categories := make([]string, 0, len(entries))
	items := map[string][]Modifier{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		list, loadErr := loadModifiers(filepath.Join(dir, entry.Name()), entry.Name())
		if loadErr != nil {
			return Modifiers{}, loadErr
		}
		if len(list) > 0 {
			categories = append(categories, entry.Name())
			items[entry.Name()] = list
		}
	}
	if len(categories) == 0 {
		return Modifiers{}, invalidf("%s holds no modifier", dir)
	}
	slices.Sort(categories)
	return Modifiers{Categories: categories, items: items}, nil
}

func loadModifiers(dir, category string) ([]Modifier, error) {
	names, err := fragmentNames(dir)
	if err != nil {
		return nil, err
	}
	list := make([]Modifier, 0, len(names))
	for _, name := range names {
		body, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil {
			return nil, invalidf("read %s: %w", filepath.Join(dir, name), readErr)
		}
		if text := strings.TrimSpace(string(body)); text != "" {
			list = append(list, Modifier{Category: category, ID: strings.TrimSuffix(name, ".md"), Body: text})
		}
	}
	return list, nil
}
