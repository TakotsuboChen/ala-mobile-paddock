package service

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"testing"

	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
)

func encodeRawPNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := &png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeSquareNoisePNG(t *testing.T, edge int) []byte {
	t.Helper()
	rng := rand.New(rand.NewSource(42))
	img := image.NewNRGBA(image.Rect(0, 0, edge, edge))
	// High-entropy textured blocks that create a >2MB uncompressed/low-compressed PNG when rendered cleanly.
	for y := 0; y < edge; y++ {
		row := img.Pix[y*img.Stride:]
		for x := 0; x < edge; x++ {
			off := x * 4
			// Deterministic fine noise + gradient so PNG-24 easily exceeds 2MB.
			row[off] = uint8((x*3 + rng.Intn(96)) & 0xFF)
			row[off+1] = uint8((y*5 + rng.Intn(96)) & 0xFF)
			row[off+2] = uint8(((x^y)*7 + rng.Intn(96)) & 0xFF)
			row[off+3] = 255
		}
	}
	return encodeRawPNG(t, img)
}

func TestNormalizeAndCompressLiveryPNG(t *testing.T) {
	// Reject non-PNG (JPEG).
	var jpgBuf bytes.Buffer
	_ = jpeg.Encode(&jpgBuf, image.NewNRGBA(image.Rect(0, 0, 1024, 1024)), nil)
	if _, _, _, _, err := NormalizeAndCompressLiveryPNG(jpgBuf.Bytes()); err == nil {
		t.Fatal("non-PNG input must be rejected")
	}

	// Reject non-1:1 aspect ratio.
	nonSquare := encodeRawPNG(t, image.NewNRGBA(image.Rect(0, 0, 1024, 512)))
	if _, _, _, _, err := NormalizeAndCompressLiveryPNG(nonSquare); err == nil {
		t.Fatal("non-square PNG must be rejected")
	}

	// Reject < 256px.
	tooSmall := encodeRawPNG(t, image.NewNRGBA(image.Rect(0, 0, 128, 128)))
	if _, _, _, _, err := NormalizeAndCompressLiveryPNG(tooSmall); err == nil {
		t.Fatal("<256px PNG must be rejected")
	}

	// 512x512 -> normalized to 1024x1024.
	p512 := encodeRawPNG(t, image.NewNRGBA(image.Rect(0, 0, 512, 512)))
	out512, _, w, h, err := NormalizeAndCompressLiveryPNG(p512)
	if err != nil || w != 1024 || h != 1024 || len(out512) > constant.MaxLiveryFinalPNGBytes {
		t.Fatalf("512->1024 failed: w=%d h=%d len=%d err=%v", w, h, len(out512), err)
	}
	if _, err := png.Decode(bytes.NewReader(out512)); err != nil {
		t.Fatalf("512->1024 decode check failed: %v", err)
	}

	// 1500x1500 -> normalized to 2048x2048.
	p1500 := encodeRawPNG(t, image.NewNRGBA(image.Rect(0, 0, 1500, 1500)))
	out1500, _, w, h, err := NormalizeAndCompressLiveryPNG(p1500)
	if err != nil || w != 2048 || h != 2048 || len(out1500) > constant.MaxLiveryFinalPNGBytes {
		t.Fatalf("1500->2048 failed: w=%d h=%d len=%d err=%v", w, h, len(out1500), err)
	}

	// 3072x3072 -> normalized to 2048x2048.
	p3072 := encodeRawPNG(t, image.NewNRGBA(image.Rect(0, 0, 3072, 3072)))
	out3072, _, w, h, err := NormalizeAndCompressLiveryPNG(p3072)
	if err != nil || w != 2048 || h != 2048 || len(out3072) > constant.MaxLiveryFinalPNGBytes {
		t.Fatalf("3072->2048 failed: w=%d h=%d len=%d err=%v", w, h, len(out3072), err)
	}

	// Oversized (>2MB) noisy 2048x2048 -> must compress to <= 2MB and round-trip through ALIV1.
	noisy2048 := makeSquareNoisePNG(t, 2048)
	if len(noisy2048) <= constant.MaxLiveryFinalPNGBytes {
		t.Fatalf("expected noisy 2048 fixture > 2MB, got %d", len(noisy2048))
	}
	proc, err := ProcessAndEncryptLiveryPNG("livery", noisy2048)
	if err != nil {
		t.Fatalf("noisy 2048 ProcessAndEncryptLiveryPNG failed: %v", err)
	}
	plain, dw, dh, err := DecryptAlivContainer(proc.EncryptedBox)
	if err != nil {
		t.Fatalf("decrypt failed: %v", err)
	}
	if len(plain) > constant.MaxLiveryFinalPNGBytes {
		t.Fatalf("compressed PNG still > 2MB: %d", len(plain))
	}
	if (dw != 2048 && dw != 1024) || dw != dh {
		t.Fatalf("unexpected final dimensions: %dx%d", dw, dh)
	}
	decImg, err := png.Decode(bytes.NewReader(plain))
	if err != nil {
		t.Fatalf("final compressed PNG decode failed: %v", err)
	}
	if decImg.Bounds().Dx() != int(dw) || decImg.Bounds().Dy() != int(dh) {
		t.Fatalf("decoded bounds mismatch: %v vs %dx%d", decImg.Bounds(), dw, dh)
	}

	// Keep transparent pixels working through PNG-8 when present.
	transImg := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			if x < 256 {
				transImg.SetNRGBA(x, y, color.NRGBA{R: 255, G: 0, B: 0, A: 255})
			} else {
				transImg.SetNRGBA(x, y, color.NRGBA{R: 0, G: 0, B: 0, A: 0})
			}
		}
	}
	pal := quantizeMedianCutPNG8(transImg)
	if pal.Palette[0] != (color.NRGBA{R: 0, G: 0, B: 0, A: 0}) {
		t.Fatalf("expected transparent slot 0 in palette, got %v", pal.Palette[0])
	}
}
