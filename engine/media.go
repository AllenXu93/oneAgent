package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// ImageOnlyPrompt is the default text for a message containing only pictures.
const ImageOnlyPrompt = "请查看附带的图片。"

// inlineImages builds the image content blocks accepted by ACP and Pi.
func inlineImages(engineID string, paths []string) ([]map[string]string, error) {
	types := map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp"}
	if engineID == "agy" {
		types[".bmp"] = "image/bmp"
	}
	var images []map[string]string
	for _, path := range paths {
		mime := types[strings.ToLower(filepath.Ext(path))]
		if mime == "" {
			return nil, fmt.Errorf("%w: %s does not support image type %s", ErrUnsupported, engineID, path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		images = append(images, map[string]string{"type": "image", "data": base64.StdEncoding.EncodeToString(data), "mimeType": mime})
	}
	return images, nil
}

// MessageWithImages keeps the image inputs in the transcript as file references.
// The prompt sent to the model is unchanged; clients can render this same note
// that Claude writes for its Read tool without storing base64 in the database.
func MessageWithImages(text string, paths []string) string {
	if len(paths) == 0 {
		return text
	}
	return text + "\n\nLocal image files, to read with the Read tool:\n- " + strings.Join(paths, "\n- ")
}

func imageMarkdown(source string) string {
	if strings.HasPrefix(source, "data:") {
		path, err := SaveImageDataURI(source)
		if err != nil {
			return "[图片无法读取]"
		}
		source = path
	}
	if source == "" {
		return "[图片未提供可读取的地址]"
	}
	if filepath.IsAbs(source) {
		source = strings.ReplaceAll((&url.URL{Path: source}).EscapedPath(), "%20", " ")
	}
	// Angle brackets preserve filenames containing spaces in CommonMark.
	return "![图片](<" + strings.ReplaceAll(source, ">", "%3E") + ">)"
}

// SaveImageDataURI stores embedded images by content, outside the trimmed transcript.
// Repeated collection reuses the same file. MIME types determine only a safe,
// fixed extension; no path from the input is used as a destination.
func SaveImageDataURI(source string) (string, error) {
	header, encoded, ok := strings.Cut(source, ",")
	if !ok || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") {
		return "", os.ErrInvalid
	}
	if len(encoded) > 64<<20 {
		return "", os.ErrInvalid
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", os.ErrInvalid
	}
	mime := strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64")
	return SaveImage(data, mime)
}

// SaveImage keeps an embedded or pasted picture as a private, content-addressed
// attachment, so a clipboard image remains available after temporary cleanup.
func SaveImage(data []byte, mime string) (string, error) {
	ext := map[string]string{
		"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif",
		"image/webp": ".webp", "image/bmp": ".bmp", "image/tiff": ".tiff", "image/heic": ".heic",
	}[mime]
	if ext == "" || len(data) == 0 || len(data) > 48<<20 {
		return "", os.ErrInvalid
	}
	dir, err := CachedImageDir()
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	path := filepath.Join(dir, hex.EncodeToString(sum[:])+ext)
	// Restore the authoritative bytes when an old cache entry was modified.
	// A matching name and size alone do not guarantee the same picture.
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() == int64(len(data)) {
		if f, err := os.Open(path); err == nil {
			hash := sha256.New()
			n, err := io.Copy(hash, io.LimitReader(f, int64(len(data))+1))
			_ = f.Close()
			if err == nil && n == int64(len(data)) && bytes.Equal(hash.Sum(nil), sum[:]) {
				return path, nil
			}
		}
	}
	// Rename a complete private file so concurrent readers never see half an image.
	f, err := os.CreateTemp(dir, ".image-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	return path, err
}

// mediaBlock reads the structured image/file blocks used by native transcripts
// and MCP tool results. Text remains Markdown so existing stores need no new
// columns and remote clients can at least list the referenced files.
func mediaBlock(raw json.RawMessage) (string, bool) {
	var b struct {
		Type          string          `json:"type"`
		ImageURL      json.RawMessage `json:"image_url"`
		CamelImageURL string          `json:"imageUrl"`
		URL           string          `json:"url"`
		Path          string          `json:"path"`
		Data          string          `json:"data"`
		MimeType      string          `json:"mimeType"`
		URI           string          `json:"uri"`
		Name          string          `json:"name"`
		Source        struct {
			Type      string `json:"type"`
			Data      string `json:"data"`
			MediaType string `json:"media_type"`
			URL       string `json:"url"`
		} `json:"source"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return "", false
	}
	if b.Type == "" && (len(b.ImageURL) > 0 || b.CamelImageURL != "") {
		b.Type = "image"
	}
	switch b.Type {
	case "image", "input_image", "output_image", "localImage", "local_image", "inputImage":
		value := firstNonEmpty(b.Path, b.URL, b.Source.URL, b.CamelImageURL)
		var url string
		if json.Unmarshal(b.ImageURL, &url) == nil {
			value = url
		} else {
			var object struct {
				URL string `json:"url"`
			}
			if json.Unmarshal(b.ImageURL, &object) == nil && object.URL != "" {
				value = object.URL
			}
		}
		mime := firstNonEmpty(b.Source.MediaType, b.MimeType, "image/png")
		if data := firstNonEmpty(b.Source.Data, b.Data); data != "" {
			value = "data:" + mime + ";base64," + data
		}
		return "\n\n" + imageMarkdown(value) + "\n\n", true
	case "resource_link":
		return "\n\n[" + strings.NewReplacer("[", "", "]", "").Replace(firstNonEmpty(b.Name, "文件")) + "](<" + b.URI + ">)\n\n", true
	}
	return "", false
}
