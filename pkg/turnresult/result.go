// Package turnresult defines the read-only results attached to one session turn.
package turnresult

import (
	"bytes"
	"compress/lzw"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/AllenXu93/oneAgent/pkg/turnreview"
	"golang.org/x/image/bmp"
	"golang.org/x/image/vp8"
	"golang.org/x/image/vp8l"
	"golang.org/x/image/webp"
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
	Revision  int64            `json:"revision,omitempty"`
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
	Name    string `json:"name"`
	MIME    string `json:"mime"`
	Version string `json:"version,omitempty"`
	Data    []byte `json:"data"`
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

const (
	maxDecodePixels = 24_000_000
	// ImageValidationVersion is stored in local result_blobs.validated and
	// incremented whenever ImageType tightens its validation rules so previously
	// stamped blobs are re-checked once after upgrading.
	ImageValidationVersion = 2
)

// ImageType checks the actual bytes, not the client's MIME hint, and rejects
// truncated or structurally incomplete image files so half-written files are
// not permanently cached as ready.
func ImageType(data []byte) (string, error) {
	if len(data) == 0 || len(data) > MaxImage {
		return "", ErrUpload
	}
	mime := http.DetectContentType(data)
	switch mime {
	case "image/png":
		if validatePNG(data) {
			return mime, nil
		}
	case "image/jpeg":
		if validateJPEG(data) {
			return mime, nil
		}
	case "image/gif":
		if validateGIF(data) {
			return mime, nil
		}
	case "image/webp":
		if validateWebP(data) {
			return mime, nil
		}
	case "image/bmp":
		if validateBMP(data) {
			return mime, nil
		}
	}
	return "", ErrUpload
}

func validatePNG(data []byte) bool {
	const pngSig = "\x89PNG\r\n\x1a\n"
	if len(data) < 8+25 || string(data[:8]) != pngSig {
		return false
	}
	pos := int64(8)
	sawIHDR, sawIDAT, sawIEND := false, false, false
	var idatBytes int64
	for pos+12 <= int64(len(data)) {
		n := int64(binary.BigEndian.Uint32(data[pos : pos+4]))
		if pos+12+n > int64(len(data)) {
			return false
		}
		typ := string(data[pos+4 : pos+8])
		wantCRC := binary.BigEndian.Uint32(data[pos+8+n : pos+12+n])
		if crc32.ChecksumIEEE(data[pos+4:pos+8+n]) != wantCRC {
			return false
		}
		if pos == 8 {
			if typ != "IHDR" || n != 13 {
				return false
			}
			sawIHDR = true
		} else if typ == "IDAT" {
			sawIDAT = true
			idatBytes += n
		} else if typ == "IEND" {
			if n != 0 {
				return false
			}
			sawIEND = true
			break
		}
		pos += 12 + n
	}
	if !sawIHDR || !sawIDAT || idatBytes < 6 || !sawIEND {
		return false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 {
		return false
	}
	if int64(cfg.Width)*int64(cfg.Height) <= maxDecodePixels {
		if _, err := png.Decode(bytes.NewReader(data)); err != nil {
			return false
		}
	}
	return true
}

func validateJPEG(data []byte) bool {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return false
	}
	ok, width, height, skipStdlibDecode := validateJPEGBitstream(data)
	if !ok || width < 1 || height < 1 {
		return false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	var unsupported jpeg.UnsupportedError
	if errors.As(err, &unsupported) {
		// Valid JPEG feature unimplemented by Go's stdlib (such as 3x1 chroma
		// subsampling, SOF3 lossless, or 12-bit precision); validateJPEGBitstream
		// already verified SOF, Huffman tables, exact MCU counts, and EOI.
		return true
	}
	if err != nil || cfg.Width < 1 || cfg.Height < 1 {
		return false
	}
	// Go's stdlib image/jpeg decoder has a known bug rejecting valid
	// non-interleaved / progressive scans that use restart markers. For all
	// other JPEGs within the pixel budget, decode the full stream too.
	if !skipStdlibDecode && int64(cfg.Width)*int64(cfg.Height) <= maxDecodePixels {
		if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
			if errors.As(err, &unsupported) {
				return true
			}
			return false
		}
	}
	return true
}

func validateGIF(data []byte) bool {
	cfg, err := gif.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 {
		return false
	}
	ok, totalPixels := gifComplete(data, false)
	if !ok {
		return false
	}
	if totalPixels <= maxDecodePixels {
		if _, err := gif.DecodeAll(bytes.NewReader(data)); err != nil {
			return false
		}
		return true
	}
	// Very large multi-frame animations stream-validate every frame's LZW data
	// without allocating all decoded frames simultaneously.
	ok, _ = gifComplete(data, true)
	return ok
}

func gifComplete(data []byte, decodeLZW bool) (bool, int64) {
	if len(data) < 14 {
		return false, 0
	}
	if string(data[:6]) != "GIF87a" && string(data[:6]) != "GIF89a" {
		return false, 0
	}
	screenW := int64(binary.LittleEndian.Uint16(data[6:8]))
	screenH := int64(binary.LittleEndian.Uint16(data[8:10]))
	if screenW < 1 || screenH < 1 {
		return false, 0
	}
	pos := 13
	gctSize := 0
	if data[10]&0x80 != 0 {
		gctSize = 1 << ((data[10] & 0x07) + 1)
		pos += 3 * gctSize
		if pos > len(data) {
			return false, 0
		}
	}
	skipSubBlocks := func(collect *bytes.Buffer) bool {
		for {
			if pos >= len(data) {
				return false
			}
			n := int(data[pos])
			pos++
			if n == 0 {
				return true
			}
			if pos+n > len(data) {
				return false
			}
			if collect != nil {
				collect.Write(data[pos : pos+n])
			}
			pos += n
		}
	}
	hasImage := false
	var totalPixels int64
	var scratch [4096]byte
	for pos < len(data) {
		switch data[pos] {
		case 0x3b:
			return hasImage, totalPixels
		case 0x21:
			pos += 2
			if !skipSubBlocks(nil) {
				return false, 0
			}
		case 0x2c:
			if pos+10 > len(data) {
				return false, 0
			}
			fx := int64(binary.LittleEndian.Uint16(data[pos+1 : pos+3]))
			fy := int64(binary.LittleEndian.Uint16(data[pos+3 : pos+5]))
			fw := int64(binary.LittleEndian.Uint16(data[pos+5 : pos+7]))
			fh := int64(binary.LittleEndian.Uint16(data[pos+7 : pos+9]))
			if fw < 1 || fh < 1 || fx+fw > screenW || fy+fh > screenH {
				return false, 0
			}
			totalPixels += fw * fh
			flags := data[pos+9]
			pos += 10
			colorTableSize := gctSize
			if flags&0x80 != 0 {
				colorTableSize = 1 << ((flags & 0x07) + 1)
				pos += 3 * colorTableSize
				if pos > len(data) {
					return false, 0
				}
			}
			if colorTableSize == 0 || pos >= len(data) {
				return false, 0
			}
			minCodeSize := int(data[pos])
			if minCodeSize < 2 || minCodeSize > 8 {
				return false, 0
			}
			pos++
			if decodeLZW {
				var buf bytes.Buffer
				if !skipSubBlocks(&buf) {
					return false, 0
				}
				r := lzw.NewReader(bytes.NewReader(buf.Bytes()), lzw.LSB, minCodeSize)
				var decoded int64
				want := fw * fh
				for {
					n, err := r.Read(scratch[:])
					if n > 0 {
						decoded += int64(n)
						if decoded > want {
							_ = r.Close()
							return false, 0
						}
						if colorTableSize < 256 {
							for _, idx := range scratch[:n] {
								if int(idx) >= colorTableSize {
									_ = r.Close()
									return false, 0
								}
							}
						}
					}
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						_ = r.Close()
						return false, 0
					}
				}
				if err := r.Close(); err != nil || decoded != want {
					return false, 0
				}
			} else if !skipSubBlocks(nil) {
				return false, 0
			}
			hasImage = true
		default:
			return false, 0
		}
	}
	return false, 0
}

func validateWebP(data []byte) bool {
	if len(data) < 20 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return false
	}
	riffSize := int64(binary.LittleEndian.Uint32(data[4:8]))
	riffEnd := int64(8) + riffSize
	if riffSize < 12 || riffEnd > int64(len(data)) {
		return false
	}
	pos := int64(12)
	sawVP8X := false
	vp8xAnim := false
	vp8xAlpha := false
	sawANIM := false
	canvasW, canvasH := 0, 0
	var anmfPayloads [][]byte
	var staticALPH, staticVP8, staticVP8L []byte
	sawStaticALPH, sawStaticVP8, sawStaticVP8L := false, false, false
	for pos < riffEnd {
		if pos+8 > riffEnd {
			return false
		}
		tag := string(data[pos : pos+4])
		chunkSize := int64(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		payloadStart := pos + 8
		payloadEnd := payloadStart + chunkSize
		if payloadEnd > riffEnd {
			return false
		}
		payload := data[payloadStart:payloadEnd]
		switch tag {
		case "VP8X":
			if pos != 12 || chunkSize != 10 {
				return false
			}
			sawVP8X = true
			vp8xAnim = payload[0]&(1<<1) != 0
			vp8xAlpha = payload[0]&(1<<4) != 0
			canvasW = int(uint32(payload[4])|uint32(payload[5])<<8|uint32(payload[6])<<16) + 1
			canvasH = int(uint32(payload[7])|uint32(payload[8])<<8|uint32(payload[9])<<16) + 1
			if canvasW < 1 || canvasH < 1 {
				return false
			}
		case "ANIM":
			if !sawVP8X || sawANIM || len(anmfPayloads) > 0 || chunkSize != 6 {
				return false
			}
			sawANIM = true
		case "ANMF":
			if !sawANIM {
				return false
			}
			anmfPayloads = append(anmfPayloads, payload)
		case "ALPH":
			if !sawVP8X || !vp8xAlpha || sawStaticALPH || sawStaticVP8 || sawStaticVP8L || len(payload) < 1 || payload[0]>>6 != 0 {
				return false
			}
			sawStaticALPH = true
			staticALPH = payload
		case "VP8 ":
			if sawStaticVP8 || sawStaticVP8L {
				return false
			}
			sawStaticVP8 = true
			staticVP8 = payload
		case "VP8L":
			if sawStaticVP8 || sawStaticVP8L || sawStaticALPH {
				return false
			}
			sawStaticVP8L = true
			staticVP8L = payload
		}
		padded := payloadEnd + (chunkSize & 1)
		if padded > riffEnd {
			if payloadEnd == riffEnd {
				padded = riffEnd
			} else {
				return false
			}
		}
		pos = padded
	}
	if pos != riffEnd {
		return false
	}
	isAnimated := vp8xAnim || sawANIM || len(anmfPayloads) > 0
	if !isAnimated {
		if !sawStaticVP8 && !sawStaticVP8L {
			return false
		}
		if sawStaticVP8 {
			d := vp8.NewDecoder()
			d.Init(bytes.NewReader(staticVP8), len(staticVP8))
			fhdr, err := d.DecodeFrameHeader()
			if err != nil || fhdr.Width < 1 || fhdr.Height < 1 {
				return false
			}
			if sawVP8X && (fhdr.Width != canvasW || fhdr.Height != canvasH) {
				return false
			}
		}
		if sawStaticVP8L {
			cfg, err := vp8l.DecodeConfig(bytes.NewReader(staticVP8L))
			if err != nil || cfg.Width < 1 || cfg.Height < 1 {
				return false
			}
			if sawVP8X && (cfg.Width != canvasW || cfg.Height != canvasH) {
				return false
			}
		}
		if sawStaticALPH && !validateWebPAlphaChunk(staticALPH, canvasW, canvasH, false) {
			return false
		}
		cfg, err := webp.DecodeConfig(bytes.NewReader(data[:riffEnd]))
		if err != nil || cfg.Width < 1 || cfg.Height < 1 {
			return false
		}
		if int64(cfg.Width)*int64(cfg.Height) <= maxDecodePixels {
			if _, err := webp.Decode(bytes.NewReader(data[:riffEnd])); err != nil {
				return false
			}
		}
		return true
	}
	if !sawVP8X || !vp8xAnim || !sawANIM || len(anmfPayloads) == 0 || sawStaticALPH || sawStaticVP8 || sawStaticVP8L {
		return false
	}
	for _, payload := range anmfPayloads {
		if !validateWebPAnimationFrame(payload, canvasW, canvasH, vp8xAlpha) {
			return false
		}
	}
	return true
}

func validateWebPAlphaChunk(sub []byte, fw, fh int, decodeFull bool) bool {
	if len(sub) < 1 || sub[0]>>6 != 0 {
		return false
	}
	switch sub[0] & 0x03 {
	case 0:
		return int64(len(sub)-1) == int64(fw)*int64(fh)
	case 1:
		wMinusOne, hMinusOne := uint32(fw-1), uint32(fh-1)
		if wMinusOne > 0x3fff || hMinusOne > 0x3fff {
			return false
		}
		hdr := []byte{
			0x2f,
			uint8(wMinusOne),
			uint8(wMinusOne>>8) | uint8(hMinusOne<<6),
			uint8(hMinusOne >> 2),
			uint8(hMinusOne >> 10),
		}
		r := io.MultiReader(bytes.NewReader(hdr), bytes.NewReader(sub[1:]))
		if decodeFull && int64(fw)*int64(fh) <= maxDecodePixels {
			_, err := vp8l.Decode(r)
			return err == nil
		}
		_, err := vp8l.DecodeConfig(r)
		return err == nil
	default:
		return false
	}
}

func validateWebPAnimationFrame(payload []byte, canvasW, canvasH int, allowAlpha bool) bool {
	if len(payload) <= 16 {
		return false
	}
	fx := 2 * int(uint32(payload[0])|uint32(payload[1])<<8|uint32(payload[2])<<16)
	fy := 2 * int(uint32(payload[3])|uint32(payload[4])<<8|uint32(payload[5])<<16)
	fw := int(uint32(payload[6])|uint32(payload[7])<<8|uint32(payload[8])<<16) + 1
	fh := int(uint32(payload[9])|uint32(payload[10])<<8|uint32(payload[11])<<16) + 1
	if fw < 1 || fh < 1 || fx+fw > canvasW || fy+fh > canvasH {
		return false
	}
	pos := int64(16)
	end := int64(len(payload))
	sawALPH := false
	hasBitstream := false
	for pos < end {
		if pos+8 > end {
			return false
		}
		tag := string(payload[pos : pos+4])
		chunkSize := int64(binary.LittleEndian.Uint32(payload[pos+4 : pos+8]))
		subStart := pos + 8
		subEnd := subStart + chunkSize
		if subEnd > end {
			return false
		}
		sub := payload[subStart:subEnd]
		switch tag {
		case "ALPH":
			if !allowAlpha || sawALPH || hasBitstream || !validateWebPAlphaChunk(sub, fw, fh, true) {
				return false
			}
			sawALPH = true
		case "VP8 ":
			if hasBitstream {
				return false
			}
			d := vp8.NewDecoder()
			d.Init(bytes.NewReader(sub), len(sub))
			fhdr, err := d.DecodeFrameHeader()
			if err != nil || fhdr.Width != fw || fhdr.Height != fh {
				return false
			}
			if int64(fw)*int64(fh) <= maxDecodePixels {
				if _, err := d.DecodeFrame(); err != nil {
					return false
				}
			}
			hasBitstream = true
		case "VP8L":
			if hasBitstream || sawALPH {
				return false
			}
			cfg, err := vp8l.DecodeConfig(bytes.NewReader(sub))
			if err != nil || cfg.Width != fw || cfg.Height != fh {
				return false
			}
			if int64(fw)*int64(fh) <= maxDecodePixels {
				if _, err := vp8l.Decode(bytes.NewReader(sub)); err != nil {
					return false
				}
			}
			hasBitstream = true
		}
		padded := subEnd + (chunkSize & 1)
		if padded > end {
			if subEnd == end {
				padded = end
			} else {
				return false
			}
		}
		pos = padded
	}
	return hasBitstream && pos == end
}

func validateBMP(data []byte) bool {
	if len(data) < 26 || data[0] != 'B' || data[1] != 'M' {
		return false
	}
	fileSize := int64(binary.LittleEndian.Uint32(data[2:6]))
	pixelOffset := int64(binary.LittleEndian.Uint32(data[10:14]))
	dibSize := int64(binary.LittleEndian.Uint32(data[14:18]))
	if 14+dibSize > int64(len(data)) || pixelOffset < 14+dibSize || fileSize <= pixelOffset || int64(len(data)) < fileSize {
		return false
	}
	switch dibSize {
	case 12:
		w := int64(binary.LittleEndian.Uint16(data[18:20]))
		h := int64(binary.LittleEndian.Uint16(data[20:22]))
		planes := binary.LittleEndian.Uint16(data[22:24])
		bpp := binary.LittleEndian.Uint16(data[24:26])
		if w < 1 || h < 1 || planes != 1 {
			return false
		}
		switch bpp {
		case 1, 4, 8, 24:
		default:
			return false
		}
		rowBytes := ((w*int64(bpp) + 31) / 32) * 4
		if rowBytes <= 0 || h > (int64(len(data))-pixelOffset)/rowBytes {
			return false
		}
	case 40, 52, 56, 64, 108, 124:
		w := int64(int32(binary.LittleEndian.Uint32(data[18:22])))
		rawH := int64(int32(binary.LittleEndian.Uint32(data[22:26])))
		topDown := rawH < 0
		h := rawH
		if h < 0 {
			h = -h
		}
		planes := binary.LittleEndian.Uint16(data[26:28])
		bpp := binary.LittleEndian.Uint16(data[28:30])
		compression := binary.LittleEndian.Uint32(data[30:34])
		if w < 1 || h < 1 || planes != 1 {
			return false
		}
		switch compression {
		case 0: // BI_RGB
			switch bpp {
			case 1, 2, 4, 8, 16, 24, 32:
			default:
				return false
			}
			rowBytes := ((w*int64(bpp) + 31) / 32) * 4
			if rowBytes <= 0 || h > (int64(len(data))-pixelOffset)/rowBytes {
				return false
			}
		case 1: // BI_RLE8 (top-down RLE is invalid per BMP spec)
			paletteCount, ok := bmpPaletteCount(data, dibSize, pixelOffset, 8)
			if topDown || bpp != 8 || !ok || !validateBMPRLE(data[pixelOffset:fileSize], w, h, true, paletteCount) {
				return false
			}
		case 2: // BI_RLE4 (top-down RLE is invalid per BMP spec)
			paletteCount, ok := bmpPaletteCount(data, dibSize, pixelOffset, 4)
			if topDown || bpp != 4 || !ok || !validateBMPRLE(data[pixelOffset:fileSize], w, h, false, paletteCount) {
				return false
			}
		case 3, 6: // BI_BITFIELDS / BI_ALPHABITFIELDS
			if bpp != 16 && bpp != 32 {
				return false
			}
			if dibSize == 40 && ((compression == 3 && pixelOffset < 14+40+12) || (compression == 6 && pixelOffset < 14+40+16)) {
				return false
			}
			rowBytes := ((w*int64(bpp) + 31) / 32) * 4
			if rowBytes <= 0 || h > (int64(len(data))-pixelOffset)/rowBytes {
				return false
			}
		default:
			return false
		}
	default:
		return false
	}
	cfg, err := bmp.DecodeConfig(bytes.NewReader(data))
	if errors.Is(err, bmp.ErrUnsupported) {
		return true
	}
	if err != nil || cfg.Width < 1 || cfg.Height < 1 {
		return false
	}
	if int64(cfg.Width)*int64(cfg.Height) <= maxDecodePixels {
		if _, err := bmp.Decode(bytes.NewReader(data)); err != nil {
			return false
		}
	}
	return true
}

func bmpPaletteCount(data []byte, dibSize, pixelOffset int64, bpp uint16) (int64, bool) {
	maxColors := int64(1) << bpp
	avail := (pixelOffset - (14 + dibSize)) / 4
	if avail < 1 {
		return 0, false
	}
	clrUsed := int64(binary.LittleEndian.Uint32(data[46:50]))
	if clrUsed > maxColors || clrUsed > avail {
		return 0, false
	}
	if clrUsed > 0 {
		return clrUsed, true
	}
	if avail < maxColors {
		return avail, true
	}
	return maxColors, true
}

func validateBMPRLE(stream []byte, width, height int64, rle8 bool, paletteCount int64) bool {
	var x, y int64
	p := 0
	for p+2 <= len(stream) {
		count := int64(stream[p])
		val := int64(stream[p+1])
		p += 2
		if count > 0 {
			x += count
			if x > width || y >= height {
				return false
			}
			if rle8 {
				if val >= paletteCount {
					return false
				}
			} else {
				if (val>>4) >= paletteCount || (count >= 2 && (val&0x0f) >= paletteCount) {
					return false
				}
			}
			continue
		}
		switch val {
		case 0: // End of line
			x = 0
			y++
			if y > height {
				return false
			}
		case 1: // End of bitmap
			return true
		case 2: // Delta
			if p+2 > len(stream) {
				return false
			}
			x += int64(stream[p])
			y += int64(stream[p+1])
			p += 2
			if x > width || y >= height {
				return false
			}
		default: // Absolute mode (val >= 3 pixels)
			rawBytes := int(val)
			if !rle8 {
				rawBytes = (int(val) + 1) / 2
			}
			padded := (rawBytes + 1) &^ 1
			if p+padded > len(stream) {
				return false
			}
			if rle8 {
				for _, idx := range stream[p : p+int(val)] {
					if int64(idx) >= paletteCount {
						return false
					}
				}
			} else {
				for idx := 0; idx < int(val); idx++ {
					b := stream[p+idx/2]
					var nibble int64
					if idx%2 == 0 {
						nibble = int64(b >> 4)
					} else {
						nibble = int64(b & 0x0f)
					}
					if nibble >= paletteCount {
						return false
					}
				}
			}
			x += val
			if x > width || y >= height {
				return false
			}
			p += padded
		}
	}
	return false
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
