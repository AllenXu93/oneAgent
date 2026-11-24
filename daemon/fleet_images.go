//go:build darwin || linux

package daemon

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

var errCommandImagesTooLarge = fmt.Errorf("远端会话单条消息的图片总大小上限为 %d MiB", store.MaxCommandImageBytes>>20)

func imagePrompt(text string, images []string) string {
	if len(images) > 0 && strings.TrimSpace(text) == "" {
		return engine.ImageOnlyPrompt
	}
	return text
}

func packCommandImages(paths []string) ([]string, error) {
	var images []string
	remaining := store.MaxCommandImageBytes
	for _, path := range paths {
		data, err := readCommandImage(path, remaining)
		if err != nil {
			return nil, fmt.Errorf("读取图片 %s: %w", filepath.Base(path), err)
		}
		mime := http.DetectContentType(data)
		switch mime {
		case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp":
		default:
			switch strings.ToLower(filepath.Ext(path)) {
			case ".tif", ".tiff":
				mime = "image/tiff"
			case ".heic":
				mime = "image/heic"
			default:
				return nil, fmt.Errorf("无法识别图片格式: %s", filepath.Base(path))
			}
		}
		remaining -= len(data)
		images = append(images, "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data))
	}
	return images, nil
}

func readCommandImage(path string, remaining int) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, errors.New("需要非空图片文件")
	}
	if info.Size() > int64(remaining) {
		return nil, errCommandImagesTooLarge
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(remaining)+1))
	if len(data) > remaining {
		return nil, errCommandImagesTooLarge
	}
	return data, err
}

func unpackCommandImages(images []string) error {
	remaining := store.MaxCommandImageBytes
	for i, img := range images {
		if !strings.HasPrefix(img, store.CommandImagePrefix) {
			continue
		}
		_, encoded, _ := strings.Cut(img, ",")
		remaining -= len(strings.TrimRight(encoded, "=")) * 6 / 8
		if remaining < 0 {
			return errCommandImagesTooLarge
		}
		path, err := engine.SaveImageDataURI(img)
		if err != nil {
			return fmt.Errorf("保存第 %d 张接收图片: %w", i+1, err)
		}
		images[i] = path
	}
	return nil
}
