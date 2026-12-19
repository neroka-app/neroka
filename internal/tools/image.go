package tools

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/neroka-app/neroka/internal/assets"
)

// MaxImageBytes is the provider's limit for one input image.
const MaxImageBytes = 10 << 20

// Image is an input image, read from disk or held in memory.
type Image struct {
	Name string // a label for the prompt and the records
	MIME string
	Data []byte
}

// DataURL returns the image as the base64 data URL the provider takes.
func (i Image) DataURL() string {
	return "data:" + i.MIME + ";base64," + base64.StdEncoding.EncodeToString(i.Data)
}

// ReadImage reads an image file the caller named: jpeg, png, webp or gif, of
// at most MaxImageBytes. The base name becomes the label.
func ReadImage(path string) (Image, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Image{}, fmt.Errorf("read image %s: %w", path, err)
	}
	if info.IsDir() {
		return Image{}, fmt.Errorf("read image %s: it is a directory", path)
	}
	if info.Size() > MaxImageBytes {
		return Image{}, fmt.Errorf("image %s is %d bytes; the limit is %d", path, info.Size(), MaxImageBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Image{}, fmt.Errorf("read image %s: %w", path, err)
	}
	mime, ok := assets.SniffMIME(data)
	if !ok {
		return Image{}, fmt.Errorf("image %s: not a jpeg, png, webp or gif file", path)
	}
	return Image{Name: filepath.Base(path), MIME: mime, Data: data}, nil
}

// Sniff reports the MIME type of image bytes, or an error naming what was
// wanted.
func Sniff(data []byte, wanted string) (string, error) {
	mime, ok := assets.SniffMIME(data)
	if !ok {
		return "", errors.New("the data is not a " + wanted + " image")
	}
	return mime, nil
}
