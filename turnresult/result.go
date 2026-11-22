// Package turnresult defines the read-only results attached to one session turn.
package turnresult

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"regexp"
	"strings"

	_ "image/gif"
	_ "image/jpeg"

	"github.com/AllenXu93/oneAgent/turnreview"
)

const (
	MaxImage     = 8 << 20
	MaxImages    = 8
	MaxArtifact  = 4 << 20
	MaxImageJSON = 12 << 20
	MaxAssets    = 128
)

var (
	ErrNotFound = errors.New("会话结果不存在或已撤销")
	ErrInvalid  = errors.New("会话结果参数无效")
	ErrUpload   = errors.New("图片无效、已过期或超过上限")
	identifier  = regexp.MustCompile("^[A-Za-z0-9_-]{16,80}$")
)

func ValidID(s string) bool { return identifier.MatchString(s) }

type Request struct {
	Key       string           `json:"key,omitempty"`
	TurnID    string           `json:"turn_id,omitempty"`
	Review    turnreview.Query `json:"review,omitzero"`
	AssetID   string           `json:"asset_id,omitempty"`
	Thumbnail bool             `json:"thumbnail,omitempty"`
}

type Reply struct {
	Review    turnreview.Reply `json:"review"`
	Images    []Asset          `json:"images,omitempty"`
	Artifacts []Asset          `json:"artifacts,omitempty"`
	Content   *Content         `json:"content,omitempty"`
}

// Digest identifies immutable bytes. Asset IDs, by contrast, belong to a
// particular occurrence and may be checked under a session and turn.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type Asset struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	MIME    string `json:"mime,omitempty"`
	Version string `json:"version,omitempty"`
	Status  string `json:"status"`
	Size    int64  `json:"size,omitempty"`
}

type Content struct {
	Name string `json:"name"`
	MIME string `json:"mime"`
	Data []byte `json:"data"`
}

type PublishRequest struct {
	Key    string `json:"key"`
	TurnID string `json:"turn_id"`
	Path   string `json:"path"`
}

type Upload struct {
	Machine string `json:"machine"`
	MIME    string `json:"mime"`
	Data    []byte `json:"data"`
}

// ImageType checks the actual bytes, not the client's MIME hint.
func ImageType(data []byte) (string, error) {
	if len(data) == 0 || len(data) > MaxImage {
		return "", ErrUpload
	}
	mime := http.DetectContentType(data)
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp":
		return mime, nil
	}
	return "", ErrUpload
}

func Thumbnail(c Content) Content {
	if !strings.HasPrefix(c.MIME, "image/") {
		return c
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(c.Data))
	const edge = 320
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || int64(cfg.Width)*int64(cfg.Height) > 24_000_000 ||
		max(cfg.Width, cfg.Height) <= edge {
		return c
	}
	source, _, err := image.Decode(bytes.NewReader(c.Data))
	if err != nil {
		return c
	}
	b := source.Bounds()
	scale := float64(edge) / float64(max(b.Dx(), b.Dy()))
	w, h := max(1, int(float64(b.Dx())*scale)), max(1, int(float64(b.Dy())*scale))
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dst.Set(x, y, source.At(b.Min.X+x*b.Dx()/w, b.Min.Y+y*b.Dy()/h))
		}
	}
	var out bytes.Buffer
	if png.Encode(&out, dst) == nil && out.Len() < len(c.Data) {
		c.Data, c.MIME = out.Bytes(), "image/png"
	}
	return c
}

func ReadBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = ErrInvalid
	}
	return data, err
}

type Update struct {
	TurnID string `json:"turn_id"`
	Result Reply  `json:"result"`
}
