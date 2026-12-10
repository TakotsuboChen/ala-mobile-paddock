package service

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"sort"

	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	xdraw "golang.org/x/image/draw"
)

func isPNGMagic(raw []byte) bool {
	return len(raw) >= 8 &&
		raw[0] == 0x89 && raw[1] == 0x50 && raw[2] == 0x4E && raw[3] == 0x47 &&
		raw[4] == 0x0D && raw[5] == 0x0A && raw[6] == 0x1A && raw[7] == 0x0A
}

func isJPEGMagic(raw []byte) bool {
	return len(raw) >= 3 && raw[0] == 0xFF && raw[1] == 0xD8 && raw[2] == 0xFF
}

// NormalizeAndCompressLiveryPNG strictly validates PNG or JPEG magic, 1:1 aspect ratio and pixel bounds,
// normalizes dimensions to 1024x1024 (<=1024) or 2048x2048 (>1024), and guarantees <= 2MB canonical output
// preserving original encoding (PNG -> PNG, JPEG -> JPEG).
func NormalizeAndCompressLiveryPNG(raw []byte) (finalBytes []byte, decoded image.Image, width int, height int, err error) {
	if len(raw) < 24 {
		return nil, nil, 0, 0, errors.New("图片文件过小或损坏")
	}
	if len(raw) > constant.MaxLiveryPNGBytes {
		return nil, nil, 0, 0, fmt.Errorf("图片体积超过 %dMB 上限", constant.MaxLiveryPNGBytes/(1024*1024))
	}
	isPNG := isPNGMagic(raw)
	isJPG := isJPEGMagic(raw)
	if !isPNG && !isJPG {
		return nil, nil, 0, 0, errors.New("格式必须为 PNG 或 JPG 图片（禁止 WebP / TGA 等其他格式）")
	}

	var cfg image.Config
	if isPNG {
		cfg, err = png.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			return nil, nil, 0, 0, fmt.Errorf("无法解析 PNG 文件头: %w", err)
		}
	} else {
		cfg, err = jpeg.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			return nil, nil, 0, 0, fmt.Errorf("无法解析 JPG 文件头: %w", err)
		}
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, nil, 0, 0, errors.New("图片尺寸无效")
	}
	if cfg.Width != cfg.Height {
		return nil, nil, 0, 0, fmt.Errorf("图片比例必须严格为 1:1 正方形（当前为 %dx%d）", cfg.Width, cfg.Height)
	}
	if cfg.Width < constant.MinLiveryPNGEdge {
		return nil, nil, 0, 0, fmt.Errorf("图片分辨率过低（当前 %dx%d，边长至少需 256px）", cfg.Width, cfg.Height)
	}
	if cfg.Width > constant.MaxLiveryInputEdge {
		return nil, nil, 0, 0, fmt.Errorf("图片分辨率过大（最大支持 %dx%d）", constant.MaxLiveryInputEdge, constant.MaxLiveryInputEdge)
	}

	var src image.Image
	if isPNG {
		src, err = png.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, nil, 0, 0, fmt.Errorf("PNG 像素解码失败，文件可能已损坏: %w", err)
		}
	} else {
		src, err = jpeg.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, nil, 0, 0, fmt.Errorf("JPG 像素解码失败，文件可能已损坏: %w", err)
		}
	}

	targetEdge := 1024
	if cfg.Width > 1024 {
		targetEdge = 2048
	}

	// Fast lossless pass-through when already canonical size and within 2MB budget.
	if cfg.Width == targetEdge && cfg.Height == targetEdge && len(raw) <= constant.MaxLiveryFinalPNGBytes {
		return raw, src, cfg.Width, cfg.Height, nil
	}

	workImg := scaleSquareNRGBA(src, targetEdge)
	if isJPG {
		compressed, cErr := compressToMaxBytesJPEG(workImg, constant.MaxLiveryFinalPNGBytes)
		if cErr == nil && len(compressed) <= constant.MaxLiveryFinalPNGBytes {
			return compressed, workImg, targetEdge, targetEdge, nil
		}
		if targetEdge > 1024 {
			work1024 := scaleSquareNRGBA(src, 1024)
			compressed1024, cErr2 := compressToMaxBytesJPEG(work1024, constant.MaxLiveryFinalPNGBytes)
			if cErr2 == nil && len(compressed1024) <= constant.MaxLiveryFinalPNGBytes {
				return compressed1024, work1024, 1024, 1024, nil
			}
			if cErr2 != nil {
				cErr = cErr2
			}
		}
		if cErr != nil {
			return nil, nil, 0, 0, cErr
		}
		return nil, nil, 0, 0, errors.New("JPG 图片细节过于复杂，无法压缩至 2MB 以内")
	}

	compressed, finalImg, cErr := compressToMaxBytesPNG(workImg, constant.MaxLiveryFinalPNGBytes)
	if cErr == nil && len(compressed) <= constant.MaxLiveryFinalPNGBytes {
		return compressed, finalImg, targetEdge, targetEdge, nil
	}

	// Stage 4 fallback: only if a 2048x2048 image still exceeds 2MB even after PNG-8 indexing (e.g. heavy film grain),
	// downscale to 1024x1024 and run the same pipeline.
	if targetEdge > 1024 {
		work1024 := scaleSquareNRGBA(src, 1024)
		compressed1024, final1024, cErr2 := compressToMaxBytesPNG(work1024, constant.MaxLiveryFinalPNGBytes)
		if cErr2 == nil && len(compressed1024) <= constant.MaxLiveryFinalPNGBytes {
			return compressed1024, final1024, 1024, 1024, nil
		}
		if cErr2 != nil {
			cErr = cErr2
		}
	}
	if cErr != nil {
		return nil, nil, 0, 0, cErr
	}
	return nil, nil, 0, 0, errors.New("图片细节过于复杂，无法压缩至 2MB 以内")
}

func compressToMaxBytesJPEG(work image.Image, maxBytes int) ([]byte, error) {
	qualities := []int{95, 92, 88, 84, 78, 72, 65, 55}
	var lastErr error
	for _, q := range qualities {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, work, &jpeg.Options{Quality: q}); err != nil {
			lastErr = err
			continue
		}
		if buf.Len() <= maxBytes {
			return buf.Bytes(), nil
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("JPG 压缩后仍超过 %dB", maxBytes)
}

func scaleSquareNRGBA(src image.Image, edge int) *image.NRGBA {
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, edge, edge))
	if b.Dx() == edge && b.Dy() == edge {
		xdraw.Copy(dst, dst.Bounds().Min, src, b, xdraw.Src, nil)
		return dst
	}
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Src, nil)
	return dst
}

func encodeBestPNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := &png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func quantizeNRGBABits(src *image.NRGBA, rgbMask byte) *image.NRGBA {
	w := src.Bounds().Dx()
	h := src.Bounds().Dy()
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	halfStep := (^rgbMask) >> 1
	for y := 0; y < h; y++ {
		sRow := src.Pix[y*src.Stride:]
		dRow := out.Pix[y*out.Stride:]
		for x := 0; x < w; x++ {
			off := x * 4
			a := sRow[off+3]
			if a >= 252 {
				a = 255
			} else if a <= 3 {
				a = 0
			}
			if a == 0 {
				dRow[off] = 0
				dRow[off+1] = 0
				dRow[off+2] = 0
				dRow[off+3] = 0
				continue
			}
			for c := 0; c < 3; c++ {
				v := int(sRow[off+c]) + int(halfStep)
				if v > 255 {
					v = 255
				}
				dRow[off+c] = byte(v) & rgbMask
			}
			dRow[off+3] = a
		}
	}
	return out
}

func compressToMaxBytesPNG(work *image.NRGBA, maxBytes int) ([]byte, image.Image, error) {
	// Stage 1: lossless BestCompression re-encode (strips metadata & redundant alpha automatically via NRGBA.Opaque()).
	if data, err := encodeBestPNG(work); err == nil && len(data) <= maxBytes {
		return data, work, nil
	}

	// Stage 2a: visually near-lossless 6-bit RGB alignment.
	q6 := quantizeNRGBABits(work, 0xFC)
	if data, err := encodeBestPNG(q6); err == nil && len(data) <= maxBytes {
		return data, q6, nil
	}

	// Stage 2b: gentle 5-bit RGB alignment.
	q5 := quantizeNRGBABits(work, 0xF8)
	if data, err := encodeBestPNG(q5); err == nil && len(data) <= maxBytes {
		return data, q5, nil
	}

	// Stage 3: TinyPNG-style 256-color indexed PNG-8 (Median-Cut palette + 4x4 Bayer dithering).
	palImg := quantizeMedianCutPNG8(work)
	data, err := encodeBestPNG(palImg)
	if err != nil {
		return nil, nil, err
	}
	if len(data) <= maxBytes {
		return data, palImg, nil
	}
	return data, palImg, fmt.Errorf("压缩后仍超过 %dB (%dB)", maxBytes, len(data))
}

var bayer4x4 = [4][4]int{
	{-8, 0, -6, 2},
	{4, -4, 6, -2},
	{-5, 3, -7, 1},
	{7, -1, 5, -3},
}

type colorSample struct {
	r, g, b, a uint8
}

type colorBox struct {
	samples []colorSample
}

func (b *colorBox) longestSpanChannel() (ch int, span int) {
	if len(b.samples) == 0 {
		return 0, 0
	}
	minR, maxR := uint8(255), uint8(0)
	minG, maxG := uint8(255), uint8(0)
	minB, maxB := uint8(255), uint8(0)
	minA, maxA := uint8(255), uint8(0)
	for _, s := range b.samples {
		if s.r < minR {
			minR = s.r
		}
		if s.r > maxR {
			maxR = s.r
		}
		if s.g < minG {
			minG = s.g
		}
		if s.g > maxG {
			maxG = s.g
		}
		if s.b < minB {
			minB = s.b
		}
		if s.b > maxB {
			maxB = s.b
		}
		if s.a < minA {
			minA = s.a
		}
		if s.a > maxA {
			maxA = s.a
		}
	}
	dR := int(maxR - minR)
	dG := int(maxG - minG)
	dB := int(maxB - minB)
	dA := int(maxA - minA)
	ch, span = 0, dR
	if dG > span {
		ch, span = 1, dG
	}
	if dB > span {
		ch, span = 2, dB
	}
	if dA > span {
		ch, span = 3, dA
	}
	return ch, span
}

func clampByte(v int) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func quantizeMedianCutPNG8(src *image.NRGBA) *image.Paletted {
	w := src.Bounds().Dx()
	h := src.Bounds().Dy()

	// Sample up to ~262k pixels deterministically for fast Median-Cut.
	step := 1
	if w*h > 1024*1024 {
		step = 4
	} else if w*h > 512*512 {
		step = 2
	}

	hasTransparent := false
	samples := make([]colorSample, 0, (w/step)*(h/step))
	for y := 0; y < h; y++ {
		row := src.Pix[y*src.Stride:]
		for x := 0; x < w; x++ {
			a := row[x*4+3]
			if a < 250 {
				hasTransparent = true
			}
			if y%step == 0 && x%step == 0 {
				if a >= 16 {
					samples = append(samples, colorSample{
						r: row[x*4],
						g: row[x*4+1],
						b: row[x*4+2],
						a: a,
					})
				}
			}
		}
	}

	maxColors := 256
	palette := make(color.Palette, 0, 256)
	opaqueStart := 0
	if hasTransparent {
		palette = append(palette, color.NRGBA{R: 0, G: 0, B: 0, A: 0})
		maxColors = 255
		opaqueStart = 1
	}

	if len(samples) == 0 {
		for len(palette) < 256 {
			palette = append(palette, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
		}
		return image.NewPaletted(image.Rect(0, 0, w, h), palette)
	}

	boxes := []*colorBox{{samples: samples}}
	for len(boxes) < maxColors {
		bestIdx := -1
		bestScore := -1
		bestCh := 0
		for i, b := range boxes {
			if len(b.samples) < 2 {
				continue
			}
			ch, span := b.longestSpanChannel()
			if span <= 0 {
				continue
			}
			score := span * len(b.samples)
			if score > bestScore {
				bestScore = score
				bestIdx = i
				bestCh = ch
			}
		}
		if bestIdx < 0 {
			break
		}
		target := boxes[bestIdx]
		sort.Slice(target.samples, func(i, j int) bool {
			a, b := target.samples[i], target.samples[j]
			switch bestCh {
			case 0:
				return a.r < b.r
			case 1:
				return a.g < b.g
			case 2:
				return a.b < b.b
			default:
				return a.a < b.a
			}
		})
		mid := len(target.samples) / 2
		left := &colorBox{samples: target.samples[:mid]}
		right := &colorBox{samples: target.samples[mid:]}
		boxes[bestIdx] = left
		boxes = append(boxes, right)
	}

	type palEntry struct {
		r, g, b, a int
	}
	palVals := make([]palEntry, 0, len(boxes))
	for _, b := range boxes {
		if len(b.samples) == 0 {
			continue
		}
		var sumR, sumG, sumB, sumA int64
		for _, s := range b.samples {
			sumR += int64(s.r)
			sumG += int64(s.g)
			sumB += int64(s.b)
			sumA += int64(s.a)
		}
		n := int64(len(b.samples))
		avgR := uint8(sumR / n)
		avgG := uint8(sumG / n)
		avgB := uint8(sumB / n)
		avgA := uint8(sumA / n)
		if !hasTransparent {
			avgA = 255
		} else if avgA >= 250 {
			avgA = 255
		}
		palette = append(palette, color.NRGBA{R: avgR, G: avgG, B: avgB, A: avgA})
		palVals = append(palVals, palEntry{r: int(avgR), g: int(avgG), b: int(avgB), a: int(avgA)})
	}

	// Build 5-bit RGB LUT for opaque fast nearest-color matching (32*32*32 = 32KB).
	var lut [32 * 32 * 32]uint8
	for r5 := 0; r5 < 32; r5++ {
		rq := r5*8 + 4
		for g5 := 0; g5 < 32; g5++ {
			gq := g5*8 + 4
			for b5 := 0; b5 < 32; b5++ {
				bq := b5*8 + 4
				bestI := 0
				bestDist := int(^uint(0) >> 1)
				for idx, pe := range palVals {
					dr := rq - pe.r
					dg := gq - pe.g
					db := bq - pe.b
					da := 255 - pe.a
					d := dr*dr*2 + dg*dg*4 + db*db + da*da*2
					if d < bestDist {
						bestDist = d
						bestI = idx
					}
				}
				lut[(r5<<10)|(g5<<5)|b5] = uint8(opaqueStart + bestI)
			}
		}
	}

	out := image.NewPaletted(image.Rect(0, 0, w, h), palette)
	for y := 0; y < h; y++ {
		sRow := src.Pix[y*src.Stride:]
		dRow := out.Pix[y*out.Stride:]
		bRow := bayer4x4[y&3]
		for x := 0; x < w; x++ {
			off := x * 4
			a := int(sRow[off+3])
			if hasTransparent && a < 16 {
				dRow[x] = 0
				continue
			}
			dither := bRow[x&3]
			r := int(clampByte(int(sRow[off]) + dither))
			g := int(clampByte(int(sRow[off+1]) + dither))
			b := int(clampByte(int(sRow[off+2]) + dither))
			if a >= 250 {
				dRow[x] = lut[((r>>3)<<10)|((g>>3)<<5)|(b>>3)]
				continue
			}
			bestI := 0
			bestDist := int(^uint(0) >> 1)
			for idx, pe := range palVals {
				dr := r - pe.r
				dg := g - pe.g
				db := b - pe.b
				da := a - pe.a
				d := dr*dr*2 + dg*dg*4 + db*db + da*da*3
				if d < bestDist {
					bestDist = d
					bestI = idx
				}
			}
			dRow[x] = uint8(opaqueStart + bestI)
		}
	}
	return out
}
