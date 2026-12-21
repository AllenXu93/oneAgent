package turnresult

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"

	"golang.org/x/image/bmp"
)

// Real test vectors produced and independently decoded by libjpeg (cjpeg/djpeg)
// and libwebp (cwebp/dwebp).
const (
	// 16x16 progressive JPEG with DRI/RST restart markers (cjpeg -progressive -restart 1).
	progressiveRestartJPEGHex = "" +
		"ffd8ffe000104a46494600010100000100010000ffdb004300080606070605080707070909080a0c140d0c0b0b0c1912130f141d1a1f1e1d1a1c1c20242e2720222c231c1c2837292c30313434341f27393d38323c2e333432" +
		"ffdb0043010909090c0b0c180d0d1832211c213232323232323232323232323232323232323232323232323232323232323232323232323232323232323232323232323232" +
		"ffc20011080010001003012200021101031101ffc4001500010100000000000000000000000000000002ffc40014010100000000000000000000000000000005ffdd00040001ffda000c0301000210031000000190631fffc40014100100000000000000000000000000000010ffdd00040002ffda00080101000105023fffd03fffc40014110100000000000000000000000000000000ffdd00040001ffda0008010301013f017fffc40014110100000000000000000000000000000000ffda0008010201013f017fffc40014100100000000000000000000000000000010ffdd00040002ffda0008010100063f023fffd03fffc40014100100000000000000000000000000000010ffda0008010100013f213fffd03fffdd00040001ffda000c030100020003000000100bffc40014110100000000000000000000000000000000ffda0008010301013f107fffc40014110100000000000000000000000000000000ffda0008010201013f107fffc40014100100000000000000000000000000000010ffdd00040002ffda0008010100013f103fffd03fffd9"
	// 24x16 progressive JPEG with DRI/RST and 3x1,1x1,1x1 subsampling (cjpeg -progressive -restart 1 -sample 3x1,1x1,1x1).
	progressiveRestartH3JPEGHex = "" +
		"ffd8ffe000104a46494600010100000100010000ffdb004300080606070605080707070909080a0c140d0c0b0b0c1912130f141d1a1f1e1d1a1c1c20242e2720222c231c1c2837292c30313434341f27393d38323c2e333432" +
		"ffdb0043010909090c0b0c180d0d1832211c213232323232323232323232323232323232323232323232323232323232323232323232323232323232323232323232323232" +
		"ffc20011080010001803013100021101031101ffc4001500010100000000000000000000000000000002ffc40014010100000000000000000000000000000005ffdd00040001ffda000c0301000210031000000190c63fffd090c63f" +
		"ffc40014100100000000000000000000000000000010ffdd00040003ffda00080101000105027fffd07fffc40014110100000000000000000000000000000000ffdd00040001ffda0008010301013f017fffd07fffc40014110100000000000000000000000000000000ffda0008010201013f017fffd07f" +
		"ffc40014100100000000000000000000000000000010ffdd00040003ffda0008010100063f027fffd07fffc40014100100000000000000000000000000000010ffda0008010100013f217fffd07fffdd00040001ffda000c0301000200030000001017ffd017" +
		"ffc40014110100000000000000000000000000000000ffda0008010301013f107fffd07fffc40014110100000000000000000000000000000000ffda0008010201013f107fffd07fffc40014100100000000000000000000000000000010ffdd00040003ffda0008010100013f107fffd07fffd9"
	// 16x16 multi-scan sequential JPEG with DRI/RST restart markers (cjpeg -scans ... -restart 1).
	multiscanSeqRestartJPEGHex = "" +
		"ffd8ffe000104a46494600010100000100010000ffdb004300080606070605080707070909080a0c140d0c0b0b0c1912130f141d1a1f1e1d1a1c1c20242e2720222c231c1c2837292c30313434341f27393d38323c2e333432" +
		"ffdb0043010909090c0b0c180d0d1832211c213232323232323232323232323232323232323232323232323232323232323232323232323232323232323232323232323232" +
		"ffc00011080010001003012200021101031101ffc4001f0000010501010101010100000000000000000102030405060708090a0bffc400b5100002010303020403050504040000017d01020300041105122131410613516107227114328191a1082342b1c11552d1f02433627282090a161718191a25262728292a3435363738393a434445464748494a535455565758595a636465666768696a737475767778797a838485868788898a92939495969798999aa2a3a4a5a6a7a8a9aab2b3b4b5b6b7b8b9bac2c3c4c5c6c7c8c9cad2d3d4d5d6d7d8d9dae1e2e3e4e5e6e7e8e9eaf1f2f3f4f5f6f7f8f9fa" +
		"ffdd00040002ffda0008010100003f004e9ed8fc31fcbd3dba76c7c874f6c7e18fe5e9edd3b63e4fffd04e9ed8fc31fcbd3dba76c7c874f6c7e18fe5e9edd3b63e4f" +
		"ffc4001f0100030101010101010101010000000000000102030405060708090a0bffc400b51100020102040403040705040400010277000102031104052131061241510761711322328108144291a1b1c109233352f0156272d10a162434e125f11718191a262728292a35363738393a434445464748494a535455565758595a636465666768696a737475767778797a82838485868788898a92939495969798999aa2a3a4a5a6a7a8a9aab2b3b4b5b6b7b8b9bac2c3c4c5c6c7c8c9cad2d3d4d5d6d7d8d9dae2e3e4e5e6e7e8e9eaf2f3f4f5f6f7f8f9fa" +
		"ffdd00040001ffda0008010211003f000fffda0008010311003f000fffd9"
	// 8x8 8-bit RGB SOF3 lossless JPEG with predictor 4 (cjpeg -lossless 4 -rgb).
	losslessSOF3JPEGHex = "" +
		"ffd8ffee000e41646f626500640000000000ffc30011080008000803521100471100421100ffc400160001010100000000000000000000000000090807ffda000c03520047004200040000" +
		"dfe7fdfe00bfe00bfe00bfe00bfe00bfe00bfe00bfe00bfe00bfe00bfe00802ff801fe005fe005fe005fe005fe005fe005fe005fe005fe005fe005febfe00bfc017f8017f8017f8017f8017f8017f8017f8017f8017f8017f801802ff801fe005fe005fe005fe005fe005fe005fe005fe005fe005fe005febfe00bfc017f8017f8017f8017f8017f8017f8017f8017f8017f8017f801802ff801fe005fe005fe005fe005fe005fe005fe005fe005fe005fe005febfe00bfc017f8017f8017f8017f8017f8017f8017f8017f8017f8017f801802ff801fe005fe005fe005fe005fe005fe005fe005fe005fe005fe005feffd9"
	// 1x1 mid-gray arithmetic-coded JPEG with zero scan bytes before EOI (cjpeg -arithmetic).
	arithmeticZeroScanJPEGHex = "" +
		"ffd8ffe000104a46494600010100000100010000ffdb004300080606070605080707070909080a0c140d0c0b0b0c1912130f141d1a1f1e1d1a1c1c20242e2720222c231c1c2837292c30313434341f27393d38323c2e333432" +
		"ffc9000b080001000101011100ffcc000600101005ffda0008010100003f00ffd9"
	// 2x2 lossless WebP (cwebp -lossless).
	webpLosslessHex = "524946462c000000574542505650384c1f0000002f014000001f201048da1f7a8df9171014f93fdafc075f24e0070811fd0f0100"
	// 2x2 lossy WebP (cwebp -q 80).
	webpLossyHex = "524946464600000057454250565038203a000000d001009d012a0200020001402625980274010ef8a90b0000feebc7f2d19f13fc62fffab437987636400b34326143ff8b43fb79ff06b6d26d0000"
)

func mustDecodeHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestImageTypeRejectsHalfWrittenAndAcceptsCompleteImages(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	img.Set(1, 1, color.RGBA{R: 0, G: 255, B: 0, A: 255})

	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	pngBytes := pngBuf.Bytes()
	if mime, err := ImageType(pngBytes); err != nil || mime != "image/png" {
		t.Fatalf("valid png failed: mime=%q err=%v", mime, err)
	}
	// Header + IHDR only (33 bytes), mid-IDAT, and missing IEND must all fail.
	for _, cut := range []int{8, 33, len(pngBytes) - 12, len(pngBytes) - 1} {
		if mime, err := ImageType(pngBytes[:cut]); err == nil {
			t.Fatalf("truncated png[:%d] accepted as %q", cut, mime)
		}
	}

	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	jpgBytes := jpgBuf.Bytes()
	if mime, err := ImageType(jpgBytes); err != nil || mime != "image/jpeg" {
		t.Fatalf("valid jpeg failed: mime=%q err=%v", mime, err)
	}
	for _, cut := range []int{4, len(jpgBytes) / 2, len(jpgBytes) - 2, len(jpgBytes) - 1} {
		if mime, err := ImageType(jpgBytes[:cut]); err == nil {
			t.Fatalf("truncated jpeg[:%d] accepted as %q", cut, mime)
		}
	}

	// Valid progressive, multi-scan sequential with DRI/RST, and SOF3 lossless
	// JPEGs must be accepted, while truncated or prematurely ended streams must
	// still be rejected.
	for name, raw := range map[string][]byte{
		"progressive-restart":    mustDecodeHex(t, progressiveRestartJPEGHex),
		"progressive-restart-3x": mustDecodeHex(t, progressiveRestartH3JPEGHex),
		"multiscan-seq-restart":  mustDecodeHex(t, multiscanSeqRestartJPEGHex),
		"lossless-sof3":          mustDecodeHex(t, losslessSOF3JPEGHex),
	} {
		if mime, err := ImageType(raw); err != nil || mime != "image/jpeg" {
			t.Fatalf("valid %s jpeg rejected: mime=%q err=%v", name, mime, err)
		}
		for _, cut := range []int{4, len(raw) / 2, len(raw) - 2, len(raw) - 1} {
			if mime, err := ImageType(raw[:cut]); err == nil {
				t.Fatalf("truncated %s jpeg[:%d] accepted as %q", name, cut, mime)
			}
		}
		// Prematurely ended scan with EOI (FF D9) appended right after the
		// first scan byte must be rejected by bitstream decoding.
		firstSOS := bytes.Index(raw, []byte{0xff, 0xda})
		if firstSOS < 0 {
			t.Fatalf("%s missing SOS", name)
		}
		sosLen := int(binary.BigEndian.Uint16(raw[firstSOS+2 : firstSOS+4]))
		premature := append(append([]byte(nil), raw[:firstSOS+2+sosLen+1]...), 0xff, 0xd9)
		if mime, err := ImageType(premature); err == nil {
			t.Fatalf("prematurely ended %s jpeg scan accepted as %q", name, mime)
		}
	}
	// Progressive JPEG above maxDecodePixels (5000x5000 = 25M > 24M) must still
	// record sawDC and pass validation, while missing EOI must still fail.
	largeProg := append([]byte(nil), mustDecodeHex(t, progressiveRestartJPEGHex)...)
	sof2 := bytes.Index(largeProg, []byte{0xff, 0xc2})
	if sof2 < 0 {
		t.Fatal("missing SOF2 in progressive fixture")
	}
	binary.BigEndian.PutUint16(largeProg[sof2+5:sof2+7], 5000)
	binary.BigEndian.PutUint16(largeProg[sof2+7:sof2+9], 5000)
	if mime, err := ImageType(largeProg); err != nil || mime != "image/jpeg" {
		t.Fatalf("valid 5000x5000 progressive jpeg rejected: mime=%q err=%v", mime, err)
	}
	if mime, err := ImageType(largeProg[:len(largeProg)-2]); err == nil {
		t.Fatalf("truncated 5000x5000 progressive jpeg accepted as %q", mime)
	}
	// Arithmetic-coded JPEG with zero bytes between SOS and EOI (valid for
	// all-zero coefficients in ITU-T T.81 arithmetic coding) must be accepted,
	// while missing EOI must still be rejected.
	arithZeroScan := mustDecodeHex(t, arithmeticZeroScanJPEGHex)
	if mime, err := ImageType(arithZeroScan); err != nil || mime != "image/jpeg" {
		t.Fatalf("valid 1x1 arithmetic jpeg rejected: mime=%q err=%v", mime, err)
	}
	if mime, err := ImageType(arithZeroScan[:len(arithZeroScan)-2]); err == nil {
		t.Fatalf("truncated arithmetic jpeg missing EOI accepted as %q", mime)
	}

	var gifBuf bytes.Buffer
	if err := gif.Encode(&gifBuf, img, nil); err != nil {
		t.Fatal(err)
	}
	gifBytes := gifBuf.Bytes()
	if mime, err := ImageType(gifBytes); err != nil || mime != "image/gif" {
		t.Fatalf("valid gif failed: mime=%q err=%v", mime, err)
	}
	for _, cut := range []int{13, len(gifBytes) / 2, len(gifBytes) - 1} {
		if mime, err := ImageType(gifBytes[:cut]); err == nil {
			t.Fatalf("truncated gif[:%d] accepted as %q", cut, mime)
		}
	}
	// Multi-frame GIF with corrupt LZW data in frame 2 must be rejected.
	pal := color.Palette{color.RGBA{R: 255, A: 255}, color.RGBA{G: 255, A: 255}}
	f1 := image.NewPaletted(image.Rect(0, 0, 2, 2), pal)
	f2 := image.NewPaletted(image.Rect(0, 0, 2, 2), pal)
	f2.SetColorIndex(0, 0, 1)
	var animGIF bytes.Buffer
	if err := gif.EncodeAll(&animGIF, &gif.GIF{
		Image: []*image.Paletted{f1, f2},
		Delay: []int{10, 10},
	}); err != nil {
		t.Fatal(err)
	}
	if mime, err := ImageType(animGIF.Bytes()); err != nil || mime != "image/gif" {
		t.Fatalf("valid 2-frame gif rejected: mime=%q err=%v", mime, err)
	}
	corruptFrame2GIF := append([]byte(nil), animGIF.Bytes()...)
	// Locate the second image descriptor (0x2c) and corrupt its LZW sub-block.
	secondDesc := bytes.LastIndexByte(corruptFrame2GIF[:len(corruptFrame2GIF)-1], 0x2c)
	if secondDesc < 0 {
		t.Fatal("failed to locate second GIF image descriptor")
	}
	lzwStart := secondDesc + 10 + 1 // descriptor(10) + minCodeSize(1)
	// Replace frame 2 sub-block with invalid LZW code bytes while keeping 0x00 + 0x3b.
	corruptFrame2GIF = append(corruptFrame2GIF[:lzwStart], 0x02, 0xff, 0xff, 0x00, 0x3b)
	if mime, err := ImageType(corruptFrame2GIF); err == nil {
		t.Fatalf("2-frame gif with corrupt frame 2 accepted as %q", mime)
	}
	// Large GIF whose frame extends beyond the logical screen canvas must be rejected
	// even when total pixels exceed maxDecodePixels (24M).
	outOfBoundsGIF := append([]byte(nil), gifBytes...)
	// Logical screen 5000x5000 (25M pixels > maxDecodePixels), frame at (1,0) size 5000x5000 (fx+fw > screenW).
	binary.LittleEndian.PutUint16(outOfBoundsGIF[6:8], 5000)
	binary.LittleEndian.PutUint16(outOfBoundsGIF[8:10], 5000)
	descIdx := bytes.IndexByte(outOfBoundsGIF[13:], 0x2c)
	if descIdx < 0 {
		t.Fatal("failed to locate GIF image descriptor")
	}
	desc := 13 + descIdx
	binary.LittleEndian.PutUint16(outOfBoundsGIF[desc+1:desc+3], 1)    // left = 1
	binary.LittleEndian.PutUint16(outOfBoundsGIF[desc+5:desc+7], 5000) // width = 5000 (1+5000 > 5000)
	binary.LittleEndian.PutUint16(outOfBoundsGIF[desc+7:desc+9], 5000) // height = 5000
	if mime, err := ImageType(outOfBoundsGIF); err == nil {
		t.Fatalf("large gif with out-of-canvas frame accepted as %q", mime)
	}

	losslessWebP := mustDecodeHex(t, webpLosslessHex)
	for name, raw := range map[string][]byte{
		"lossless": losslessWebP,
		"lossy":    mustDecodeHex(t, webpLossyHex),
	} {
		if mime, err := ImageType(raw); err != nil || mime != "image/webp" {
			t.Fatalf("valid %s webp rejected: mime=%q err=%v", name, mime, err)
		}
		for _, cut := range []int{12, 20, len(raw) - 1} {
			if mime, err := ImageType(raw[:cut]); err == nil {
				t.Fatalf("truncated %s webp[:%d] accepted as %q", name, cut, mime)
			}
		}
	}
	// Animated WebP must require ANIM before ANMF.
	buildAnimWebP := func(includeANIM, anmfBeforeANIM bool) []byte {
		vp8lChunk := losslessWebP[12:] // valid 2x2 VP8L chunk (already padded)
		anmfPayload := make([]byte, 16+len(vp8lChunk))
		// Frame X=0, Y=0, W-1=1 (2px), H-1=1 (2px), duration=10ms, flags=0.
		anmfPayload[6] = 1
		anmfPayload[9] = 1
		anmfPayload[12] = 10
		copy(anmfPayload[16:], vp8lChunk)

		writeANIM := func(w *bytes.Buffer) {
			w.WriteString("ANIM")
			_ = binary.Write(w, binary.LittleEndian, uint32(6))
			w.Write([]byte{0, 0, 0, 0, 0, 0})
		}
		writeANMF := func(w *bytes.Buffer) {
			w.WriteString("ANMF")
			_ = binary.Write(w, binary.LittleEndian, uint32(len(anmfPayload)))
			w.Write(anmfPayload)
			if len(anmfPayload)&1 == 1 {
				w.WriteByte(0)
			}
		}

		var body bytes.Buffer
		body.WriteString("WEBP")
		// VP8X (10 bytes): animation bit (1<<1), canvas 2x2 (w-1=1, h-1=1).
		body.WriteString("VP8X")
		_ = binary.Write(&body, binary.LittleEndian, uint32(10))
		vp8x := [10]byte{1 << 1, 0, 0, 0, 1, 0, 0, 1, 0, 0}
		body.Write(vp8x[:])
		if anmfBeforeANIM {
			writeANMF(&body)
			if includeANIM {
				writeANIM(&body)
			}
		} else {
			if includeANIM {
				writeANIM(&body)
			}
			writeANMF(&body)
		}
		var out bytes.Buffer
		out.WriteString("RIFF")
		_ = binary.Write(&out, binary.LittleEndian, uint32(body.Len()))
		out.Write(body.Bytes())
		return out.Bytes()
	}
	if mime, err := ImageType(buildAnimWebP(true, false)); err != nil || mime != "image/webp" {
		t.Fatalf("valid animated webp rejected: mime=%q err=%v", mime, err)
	}
	if mime, err := ImageType(buildAnimWebP(false, false)); err == nil {
		t.Fatalf("animated webp missing ANIM chunk accepted as %q", mime)
	}
	if mime, err := ImageType(buildAnimWebP(true, true)); err == nil {
		t.Fatalf("animated webp with ANMF before ANIM accepted as %q", mime)
	}
	// Animated WebP with ALPH must require VP8X alpha bit, place ALPH strictly
	// before VP8 (never after), and disallow ALPH paired with VP8L.
	lossyWebP := mustDecodeHex(t, webpLossyHex)
	buildAnimAlphaWebP := func(vp8xAlpha, alphAfter, useVP8L bool) []byte {
		var alphChunk bytes.Buffer
		alphChunk.WriteString("ALPH")
		_ = binary.Write(&alphChunk, binary.LittleEndian, uint32(5))
		alphChunk.Write([]byte{0x00, 255, 128, 64, 0, 0}) // 5-byte payload + 1-byte RIFF pad
		bitstream := lossyWebP[12:]
		if useVP8L {
			bitstream = losslessWebP[12:]
		}
		var frameSub bytes.Buffer
		if alphAfter {
			frameSub.Write(bitstream)
			frameSub.Write(alphChunk.Bytes())
		} else {
			frameSub.Write(alphChunk.Bytes())
			frameSub.Write(bitstream)
		}
		anmfPayload := make([]byte, 16+frameSub.Len())
		anmfPayload[6] = 1
		anmfPayload[9] = 1
		anmfPayload[12] = 10
		copy(anmfPayload[16:], frameSub.Bytes())

		var body bytes.Buffer
		body.WriteString("WEBP")
		body.WriteString("VP8X")
		_ = binary.Write(&body, binary.LittleEndian, uint32(10))
		flags := byte(1 << 1)
		if vp8xAlpha {
			flags |= 1 << 4
		}
		vp8x := [10]byte{flags, 0, 0, 0, 1, 0, 0, 1, 0, 0}
		body.Write(vp8x[:])
		body.WriteString("ANIM")
		_ = binary.Write(&body, binary.LittleEndian, uint32(6))
		body.Write([]byte{0, 0, 0, 0, 0, 0})
		body.WriteString("ANMF")
		_ = binary.Write(&body, binary.LittleEndian, uint32(len(anmfPayload)))
		body.Write(anmfPayload)
		if len(anmfPayload)&1 == 1 {
			body.WriteByte(0)
		}
		var out bytes.Buffer
		out.WriteString("RIFF")
		_ = binary.Write(&out, binary.LittleEndian, uint32(body.Len()))
		out.Write(body.Bytes())
		return out.Bytes()
	}
	if mime, err := ImageType(buildAnimAlphaWebP(true, false, false)); err != nil || mime != "image/webp" {
		t.Fatalf("valid animated webp with ALPH+VP8 rejected: mime=%q err=%v", mime, err)
	}
	if mime, err := ImageType(buildAnimAlphaWebP(true, true, false)); err == nil {
		t.Fatalf("animated webp with ALPH after VP8 accepted as %q", mime)
	}
	if mime, err := ImageType(buildAnimAlphaWebP(false, false, false)); err == nil {
		t.Fatalf("animated webp with ALPH but unset VP8X alpha bit accepted as %q", mime)
	}
	if mime, err := ImageType(buildAnimAlphaWebP(true, false, true)); err == nil {
		t.Fatalf("animated webp pairing ALPH with VP8L accepted as %q", mime)
	}
	// Extended static WebP above maxDecodePixels (5000x5000) containing only a
	// VP8X header and no VP8/VP8L bitstream chunk must be rejected.
	vp8xOnly5000 := make([]byte, 30)
	copy(vp8xOnly5000[0:4], "RIFF")
	binary.LittleEndian.PutUint32(vp8xOnly5000[4:8], 22)
	copy(vp8xOnly5000[8:12], "WEBP")
	copy(vp8xOnly5000[12:16], "VP8X")
	binary.LittleEndian.PutUint32(vp8xOnly5000[16:20], 10)
	wMinus1, hMinus1 := uint32(5000-1), uint32(5000-1)
	vp8xOnly5000[24], vp8xOnly5000[25], vp8xOnly5000[26] = byte(wMinus1), byte(wMinus1>>8), byte(wMinus1>>16)
	vp8xOnly5000[27], vp8xOnly5000[28], vp8xOnly5000[29] = byte(hMinus1), byte(hMinus1>>8), byte(hMinus1>>16)
	if mime, err := ImageType(vp8xOnly5000); err == nil {
		t.Fatalf("5000x5000 VP8X-only static webp without bitstream accepted as %q", mime)
	}
	// Undecodable fake VP8L payload must be rejected.
	corruptWebP := make([]byte, 26)
	copy(corruptWebP[0:4], "RIFF")
	binary.LittleEndian.PutUint32(corruptWebP[4:8], uint32(len(corruptWebP)-8))
	copy(corruptWebP[8:12], "WEBP")
	copy(corruptWebP[12:16], "VP8L")
	binary.LittleEndian.PutUint32(corruptWebP[16:20], 6)
	corruptWebP[20] = 0x2f
	if mime, err := ImageType(corruptWebP); err == nil {
		t.Fatalf("corrupt undecodable webp accepted as %q", mime)
	}

	var bmpBuf bytes.Buffer
	if err := bmp.Encode(&bmpBuf, img); err != nil {
		t.Fatal(err)
	}
	bmpBytes := bmpBuf.Bytes()
	if mime, err := ImageType(bmpBytes); err != nil || mime != "image/bmp" {
		t.Fatalf("valid bmp rejected: mime=%q err=%v", mime, err)
	}
	for _, cut := range []int{14, 54, len(bmpBytes) - 1} {
		if mime, err := ImageType(bmpBytes[:cut]); err == nil {
			t.Fatalf("truncated bmp[:%d] accepted as %q", cut, mime)
		}
	}
	// RLE8 BMP must require an End-of-Bitmap (00 01) terminator and valid palette indices.
	buildRLE8BMP := func(includeEOB bool, pixelIdx byte) []byte {
		// 14-byte header + 40-byte DIB + 2-entry palette (8B) = 62B offset.
		stream := []byte{0x02, 0x00, 0x00, 0x00, 0x02, pixelIdx} // 2x2 encoded runs
		if includeEOB {
			stream = append(stream, 0x00, 0x01)
		}
		total := 62 + len(stream)
		b := make([]byte, total)
		copy(b[0:2], "BM")
		binary.LittleEndian.PutUint32(b[2:6], uint32(total))
		binary.LittleEndian.PutUint32(b[10:14], 62)
		binary.LittleEndian.PutUint32(b[14:18], 40)
		binary.LittleEndian.PutUint32(b[18:22], 2) // width
		binary.LittleEndian.PutUint32(b[22:26], 2) // height
		binary.LittleEndian.PutUint16(b[26:28], 1) // planes
		binary.LittleEndian.PutUint16(b[28:30], 8) // bpp
		binary.LittleEndian.PutUint32(b[30:34], 1) // BI_RLE8
		binary.LittleEndian.PutUint32(b[34:38], uint32(len(stream)))
		binary.LittleEndian.PutUint32(b[46:50], 2) // colors used
		copy(b[62:], stream)
		return b
	}
	if mime, err := ImageType(buildRLE8BMP(true, 1)); err != nil || mime != "image/bmp" {
		t.Fatalf("valid RLE8 bmp rejected: mime=%q err=%v", mime, err)
	}
	if mime, err := ImageType(buildRLE8BMP(false, 1)); err == nil {
		t.Fatalf("RLE8 bmp missing EOB marker accepted as %q", mime)
	}
	if mime, err := ImageType(buildRLE8BMP(true, 5)); err == nil {
		t.Fatalf("RLE8 bmp referencing out-of-range palette index 5 accepted as %q", mime)
	}
	// Top-down (negative height) RLE8 BMP is invalid per BMP specification.
	topDownRLE8 := buildRLE8BMP(true, 1)
	negHeight := int32(-2)
	binary.LittleEndian.PutUint32(topDownRLE8[22:26], uint32(negHeight))
	if mime, err := ImageType(topDownRLE8); err == nil {
		t.Fatalf("top-down negative-height RLE8 bmp accepted as %q", mime)
	}
	// Undecodable BMP with invalid planes=0 / bpp=0 must be rejected.
	corruptBMP := make([]byte, 58)
	copy(corruptBMP[0:2], "BM")
	binary.LittleEndian.PutUint32(corruptBMP[2:6], uint32(len(corruptBMP)))
	binary.LittleEndian.PutUint32(corruptBMP[10:14], 54)
	binary.LittleEndian.PutUint32(corruptBMP[14:18], 40)
	binary.LittleEndian.PutUint32(corruptBMP[18:22], 1)
	binary.LittleEndian.PutUint32(corruptBMP[22:26], 1)
	if mime, err := ImageType(corruptBMP); err == nil {
		t.Fatalf("corrupt BMP with planes=0 accepted as %q", mime)
	}
}
