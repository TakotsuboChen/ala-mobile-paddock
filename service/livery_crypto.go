package service

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"os"
	"runtime"
	"strings"

	_ "golang.org/x/image/webp"
	xdraw "golang.org/x/image/draw"
)

const (
	LiveryPreviewEdge     = 256
	MaxLiveryProofBytes   = 10 * 1024 * 1024
	liveryProofMaxEdge    = 1600
	liveryPreviewQuality  = 86
	liveryProofThumbQual  = 84
	AlivMagic            = "ALIV1"
	AlivVersion          = byte(1)
	alivHeaderLen        = 14 // 5 magic + 1 ver + 4 width + 4 height
	alivNonceLen         = 12
)

// Obfuscated key material matching native/src/livery_hook.c (must stay byte-identical with C side).
var (
	alivMaskA = [32]byte{
		0x73, 0x19, 0xA4, 0x5C, 0xE2, 0x8B, 0x3D, 0xF0,
		0x41, 0x97, 0x0E, 0xC6, 0x58, 0x2A, 0xD1, 0x6F,
		0x84, 0x33, 0xB9, 0x72, 0x15, 0xEC, 0x49, 0x0A,
		0xDE, 0x61, 0x95, 0x2F, 0x7B, 0xC3, 0x50, 0x88,
	}
	alivMaskB = [32]byte{
		0x21, 0x4E, 0xF1, 0x09, 0xB7, 0x62, 0x8C, 0x1A,
		0x93, 0x55, 0x7D, 0x34, 0xE8, 0x11, 0x6B, 0x44,
		0xCF, 0x90, 0x26, 0xAD, 0x3B, 0x7E, 0x05, 0x5D,
		0x14, 0x82, 0x47, 0xEB, 0x69, 0x0C, 0x9F, 0x31,
	}
)

// DeriveLiveryAESKey computes the shared 32-byte AES-256-GCM key matching native libala-core.so.
func DeriveLiveryAESKey() []byte {
	if envHex := strings.TrimSpace(os.Getenv("LIVERY_AES_KEY_HEX")); len(envHex) == 64 {
		if raw, err := hex.DecodeString(envHex); err == nil && len(raw) == 32 {
			return raw
		}
	}
	var seed [32]byte
	for i := 0; i < 32; i++ {
		mix := byte((i*0x5A + 0xA5) & 0xFF)
		seed[i] = alivMaskA[i] ^ alivMaskB[i] ^ mix
	}
	sum := sha256.Sum256(seed[:])
	return sum[:]
}

// LiveryProcessedImage holds validated PNG dimensions, preview JPEG, and AES-GCM encrypted .aliv bytes.
type LiveryProcessedImage struct {
	Width        int
	Height       int
	PreviewJPEG  []byte
	EncryptedBox []byte
	BlobSHA256   string
	BlobSize     int
}

// AllowedLiveryDimensions reports whether (width, height) matches the required resolution for slotType.
func AllowedLiveryDimensions(slotType string, width, height int) bool {
	switch slotType {
	case "livery":
		return width == 2048 && height == 2048
	case "helmet_1", "helmet_2":
		return width == 1024 && height == 1024
	case "suit":
		return (width == 1024 && height == 1024) || (width == 2048 && height == 2048)
	default:
		return false
	}
}

// Bound heavy concurrent PNG/proof pixel decoding & re-compression so burst uploads cannot OOM small VPS nodes.
var liveryImageSem = make(chan struct{}, clampImageProcWorkers(runtime.GOMAXPROCS(0)))

func clampImageProcWorkers(procs int) int {
	if procs <= 2 {
		return 2
	}
	if procs > 4 {
		return 4
	}
	return procs
}

// ProcessAndEncryptLiveryPNG strictly validates PNG magic & 1:1 aspect ratio,
// normalizes dimensions to 1024x1024 / 2048x2048 within 2MB, creates a clean 256x256 JPEG preview,
// and seals the canonical PNG into an ALIV1 AES-256-GCM container.
func ProcessAndEncryptLiveryPNG(slotType string, raw []byte) (*LiveryProcessedImage, error) {
	liveryImageSem <- struct{}{}
	defer func() { <-liveryImageSem }()
	if strings.TrimSpace(slotType) != "" {
		switch slotType {
		case "livery", "suit", "helmet_1", "helmet_2":
		default:
			return nil, errors.New("无效的涂装槽位类型")
		}
	}

	finalPNG, src, finalW, finalH, err := NormalizeAndCompressLiveryPNG(raw)
	if err != nil {
		return nil, err
	}

	preview, err := RenderPreview256(src)
	if err != nil {
		return nil, err
	}

	blob, err := EncryptAlivContainer(finalPNG, uint32(finalW), uint32(finalH))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(blob)

	return &LiveryProcessedImage{
		Width:        finalW,
		Height:       finalH,
		PreviewJPEG:  preview,
		EncryptedBox: blob,
		BlobSHA256:   hex.EncodeToString(sum[:]),
		BlobSize:     len(blob),
	}, nil
}

// RenderPreview256 renders a square 256x256 JPEG preview against a dark slate backdrop in a single scale pass.
func RenderPreview256(src image.Image) ([]byte, error) {
	dst := image.NewRGBA(image.Rect(0, 0, LiveryPreviewEdge, LiveryPreviewEdge))
	// Dark slate backdrop highlights white helmets, bright sponsor decals and metallics cleanly.
	bg := color.RGBA{R: 28, G: 30, B: 38, A: 255}
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: bg}, image.Point{}, draw.Src)
	xdraw.BiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Over, nil)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: liveryPreviewQuality}); err != nil {
		return nil, fmt.Errorf("生成 256x256 预览图失败: %w", err)
	}
	return out.Bytes(), nil
}

// ProcessProofImage decodes an author project screenshot (PNG/JPEG/WebP), caps max edge at 1600px,
// and generates a center-cropped 256x256 square thumbnail JPEG.
func ProcessProofImage(raw []byte) (fullJPEG []byte, thumbJPEG []byte, width int, height int, err error) {
	liveryImageSem <- struct{}{}
	defer func() { <-liveryImageSem }()
	if len(raw) < 24 {
		return nil, nil, 0, 0, errors.New("截图文件过小或损坏")
	}
	if len(raw) > MaxLiveryProofBytes {
		return nil, nil, 0, 0, errors.New("工程文件截图超过 10MB 上限")
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, 0, 0, fmt.Errorf("无法解码截图文件（支持 PNG/JPEG/WebP）: %w", err)
	}
	bounds := src.Bounds()
	origW := bounds.Dx()
	origH := bounds.Dy()
	if origW <= 0 || origH <= 0 {
		return nil, nil, 0, 0, errors.New("截图尺寸无效")
	}

	targetW, targetH := origW, origH
	if maxEdge := max(origW, origH); maxEdge > liveryProofMaxEdge {
		if origW >= origH {
			targetW = liveryProofMaxEdge
			targetH = max(1, origH*liveryProofMaxEdge/origW)
		} else {
			targetH = liveryProofMaxEdge
			targetW = max(1, origW*liveryProofMaxEdge/origH)
		}
	}

	fullCanvas := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	draw.Draw(fullCanvas, fullCanvas.Bounds(), &image.Uniform{C: color.RGBA{R: 28, G: 30, B: 38, A: 255}}, image.Point{}, draw.Src)
	xdraw.BiLinear.Scale(fullCanvas, fullCanvas.Bounds(), src, bounds, xdraw.Over, nil)

	var fullBuf bytes.Buffer
	if err := jpeg.Encode(&fullBuf, fullCanvas, &jpeg.Options{Quality: liveryPreviewQuality}); err != nil {
		return nil, nil, 0, 0, fmt.Errorf("编码证明大图失败: %w", err)
	}

	// Center-crop square from original bounds before scaling to 256x256.
	side := min(origW, origH)
	cropX := bounds.Min.X + (origW-side)/2
	cropY := bounds.Min.Y + (origH-side)/2
	cropRect := image.Rect(cropX, cropY, cropX+side, cropY+side)

	thumbCanvas := image.NewRGBA(image.Rect(0, 0, LiveryPreviewEdge, LiveryPreviewEdge))
	draw.Draw(thumbCanvas, thumbCanvas.Bounds(), &image.Uniform{C: color.RGBA{R: 28, G: 30, B: 38, A: 255}}, image.Point{}, draw.Src)
	xdraw.BiLinear.Scale(thumbCanvas, thumbCanvas.Bounds(), src, cropRect, xdraw.Over, nil)

	var thumbBuf bytes.Buffer
	if err := jpeg.Encode(&thumbBuf, thumbCanvas, &jpeg.Options{Quality: liveryProofThumbQual}); err != nil {
		return nil, nil, 0, 0, fmt.Errorf("编码证明缩略图失败: %w", err)
	}

	return fullBuf.Bytes(), thumbBuf.Bytes(), targetW, targetH, nil
}

// EncryptAlivContainer wraps raw PNG bytes into ALIV1 container:
// [5B "ALIV1"][1B ver=1][4B width LE][4B height LE][12B nonce][AES-256-GCM ciphertext + 16B tag].
func EncryptAlivContainer(rawPNG []byte, width, height uint32) ([]byte, error) {
	key := DeriveLiveryAESKey()
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	nonce := make([]byte, alivNonceLen)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}

	header := make([]byte, alivHeaderLen)
	copy(header[0:5], AlivMagic)
	header[5] = AlivVersion
	binary.LittleEndian.PutUint32(header[6:10], width)
	binary.LittleEndian.PutUint32(header[10:14], height)

	cipherAndTag := aead.Seal(nil, nonce, rawPNG, header)

	out := make([]byte, 0, alivHeaderLen+alivNonceLen+len(cipherAndTag))
	out = append(out, header...)
	out = append(out, nonce...)
	out = append(out, cipherAndTag...)
	return out, nil
}

// DecryptAlivContainer decrypts and authenticates an ALIV1 container back to PNG bytes (for tests/admin verify).
func DecryptAlivContainer(blob []byte) (pngBytes []byte, width uint32, height uint32, err error) {
	minLen := alivHeaderLen + alivNonceLen + 16
	if len(blob) < minLen {
		return nil, 0, 0, errors.New("ALIV 容器长度不足")
	}
	if string(blob[0:5]) != AlivMagic || blob[5] != AlivVersion {
		return nil, 0, 0, errors.New("无效的 ALIV 容器头")
	}
	width = binary.LittleEndian.Uint32(blob[6:10])
	height = binary.LittleEndian.Uint32(blob[10:14])
	header := blob[0:alivHeaderLen]
	nonce := blob[alivHeaderLen : alivHeaderLen+alivNonceLen]
	cipherAndTag := blob[alivHeaderLen+alivNonceLen:]

	block, err := aes.NewCipher(DeriveLiveryAESKey())
	if err != nil {
		return nil, 0, 0, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, 0, 0, err
	}
	plain, err := aead.Open(nil, nonce, cipherAndTag, header)
	if err != nil {
		return nil, 0, 0, err
	}
	return plain, width, height, nil
}
