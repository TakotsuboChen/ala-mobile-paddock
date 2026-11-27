package service

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"
)

func TestSignOSSV4FormatAndBucketCanonicalURI(t *testing.T) {
	ts := time.Date(2026, 11, 14, 8, 30, 0, 0, time.UTC)
	urlStr, hdrs := SignOSSV4(
		"PUT",
		"ala-mobile-paddock",
		"avatars/user-1/100.jpg",
		"ala-mobile-paddock.oss-cn-hangzhou.aliyuncs.com",
		"cn-hangzhou",
		"LTAI5tTestKey",
		"testSecretKey",
		"image/jpeg",
		ts,
		"",
	)
	if urlStr != "https://ala-mobile-paddock.oss-cn-hangzhou.aliyuncs.com/avatars/user-1/100.jpg" {
		t.Fatalf("unexpected virtual hosted URL: %s", urlStr)
	}
	auth := hdrs.Get("Authorization")
	if !strings.HasPrefix(auth, "OSS4-HMAC-SHA256 Credential=LTAI5tTestKey/20261114/cn-hangzhou/oss/aliyun_v4_request,AdditionalHeaders=host,Signature=") {
		t.Fatalf("unexpected OSS4 Authorization header: %s", auth)
	}
	if hdrs.Get("x-oss-content-sha256") != "UNSIGNED-PAYLOAD" {
		t.Fatalf("missing x-oss-content-sha256 header")
	}
	if hdrs.Get("x-oss-date") != "20261114T083000Z" {
		t.Fatalf("unexpected x-oss-date: %s", hdrs.Get("x-oss-date"))
	}
}

func TestTranscodeAvatarToJPEG(t *testing.T) {
	// Generate 512x256 PNG and assert downscaling to 256x128 valid JPEG.
	img := image.NewNRGBA(image.Rect(0, 0, 512, 256))
	for y := 0; y < 256; y++ {
		for x := 0; x < 512; x++ {
			img.Set(x, y, color.NRGBA{R: 255, G: 128, B: 0, A: 200})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	jpg, err := TranscodeAvatarToJPEG(pngBuf.Bytes())
	if err != nil {
		t.Fatalf("TranscodeAvatarToJPEG failed: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(jpg))
	if err != nil || format != "jpeg" {
		t.Fatalf("expected jpeg output, format=%s err=%v", format, err)
	}
	if cfg.Width != 256 || cfg.Height != 128 {
		t.Fatalf("expected 256x128 resized avatar, got %dx%d", cfg.Width, cfg.Height)
	}
}
