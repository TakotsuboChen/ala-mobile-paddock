package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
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
	if !strings.HasPrefix(auth, "OSS4-HMAC-SHA256 Credential=LTAI5tTestKey/20261114/cn-hangzhou/oss/aliyun_v4_request,Signature=") {
		t.Fatalf("unexpected OSS4 Authorization header: %s", auth)
	}
	if strings.Contains(auth, "AdditionalHeaders=") {
		t.Fatalf("unexpected AdditionalHeaders in default OSS4 Authorization: %s", auth)
	}
	if hdrs.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("expected Content-Type=image/jpeg, got %q", hdrs.Get("Content-Type"))
	}
	if hdrs.Get("x-oss-content-sha256") != "UNSIGNED-PAYLOAD" {
		t.Fatalf("missing x-oss-content-sha256 header")
	}
	if hdrs.Get("x-oss-date") != "20261114T083000Z" {
		t.Fatalf("unexpected x-oss-date: %s", hdrs.Get("x-oss-date"))
	}
}

func TestOSSV4OfficialSpecVector(t *testing.T) {
	canonicalHeaders := "content-disposition:attachment\n" +
		"content-length:3\n" +
		"content-md5:ICy5YqxZB1uWSwcVLSNLcA==\n" +
		"content-type:text/plain\n" +
		"x-oss-content-sha256:UNSIGNED-PAYLOAD\n" +
		"x-oss-date:20250411T064124Z\n"
	creq := BuildOSSV4CanonicalRequest(
		"PUT",
		"/examplebucket/exampleobject",
		"",
		canonicalHeaders,
		"content-disposition;content-length",
	)
	creqHash := sha256HexBytes([]byte(creq))
	if creqHash != "c46d96390bdbc2d739ac9363293ae9d710b14e48081fcb22cd8ad54b63136eca" {
		t.Fatalf("CanonicalRequest hash mismatch: got %s\ncreq=%q", creqHash, creq)
	}

	docKey, err := hex.DecodeString("3543b7686e65eda71e5e5ca19d548d78423c37e8ddba4dc9d83f90228b457c76")
	if err != nil {
		t.Fatalf("decode docKey: %v", err)
	}
	sts := "OSS4-HMAC-SHA256\n20250411T064124Z\n20250411/cn-hangzhou/oss/aliyun_v4_request\n" + creqHash
	mac := hmac.New(sha256.New, docKey)
	mac.Write([]byte(sts))
	sig := hex.EncodeToString(mac.Sum(nil))
	if sig != "053edbf550ebd239b32a9cdfd93b0b2b3f2d223083aa61f75e9ac16856d61f23" {
		t.Fatalf("Signature mismatch: got %s", sig)
	}
}

func TestOSSV4ProductionPutCanonicalVectorAndWireHeaders(t *testing.T) {
	// 2026-11-14 阿里云 OSS 杭州实机回显 CanonicalRequest SHA256 回归测试向量
	ts := time.Date(2026, 11, 14, 10, 46, 59, 0, time.UTC)
	creq := BuildOSSV4CanonicalRequest(
		"PUT",
		"/ala-mobile-paddock/.selfcheck/e9a33ed1-a90c-48d4-a6aa-2c845af71762",
		"",
		"content-type:text/plain\nx-oss-content-sha256:UNSIGNED-PAYLOAD\nx-oss-date:20261114T104659Z\n",
		"",
	)
	if got := sha256HexBytes([]byte(creq)); got != "df03d0007f6da0bbbf74d472f2aada4434bc1afad205f4e4d9d54838f20762b4" {
		t.Fatalf("production CanonicalRequest SHA256 mismatch: got %s", got)
	}

	// 验证 SignOSSV4(PUT, contentType="text/plain") 产出的签名与上述向量完全一致
	expectedSig := ComputeOSSV4Signature("testSecret", "20261114", "cn-hangzhou", "20261114T104659Z", creq)
	_, putHdrs := SignOSSV4(
		"PUT",
		"ala-mobile-paddock",
		".selfcheck/e9a33ed1-a90c-48d4-a6aa-2c845af71762",
		"ala-mobile-paddock.oss-cn-hangzhou.aliyuncs.com",
		"cn-hangzhou",
		"akTest",
		"testSecret",
		"text/plain",
		ts,
		"",
	)
	expectedAuth := "OSS4-HMAC-SHA256 Credential=akTest/20261114/cn-hangzhou/oss/aliyun_v4_request,Signature=" + expectedSig
	if putHdrs.Get("Authorization") != expectedAuth {
		t.Fatalf("SignOSSV4 PUT signature mismatch:\ngot:  %s\nwant: %s", putHdrs.Get("Authorization"), expectedAuth)
	}

	// GET/HEAD 不带 Content-Type 时，不发送 Content-Type 头且仅签两个 x-oss-* 头
	_, getHdrs := SignOSSV4(
		"GET",
		"ala-mobile-paddock",
		"avatars/u1/1.jpg",
		"ala-mobile-paddock.oss-cn-hangzhou.aliyuncs.com",
		"cn-hangzhou",
		"akTest",
		"testSecret",
		"",
		ts,
		"",
	)
	if getHdrs.Get("Content-Type") != "" {
		t.Fatalf("GET should not include Content-Type, got %q", getHdrs.Get("Content-Type"))
	}
	getCreq := BuildOSSV4CanonicalRequest(
		"GET",
		"/ala-mobile-paddock/avatars/u1/1.jpg",
		"",
		"x-oss-content-sha256:UNSIGNED-PAYLOAD\nx-oss-date:20261114T104659Z\n",
		"",
	)
	expectedGetAuth := "OSS4-HMAC-SHA256 Credential=akTest/20261114/cn-hangzhou/oss/aliyun_v4_request,Signature=" +
		ComputeOSSV4Signature("testSecret", "20261114", "cn-hangzhou", "20261114T104659Z", getCreq)
	if getHdrs.Get("Authorization") != expectedGetAuth {
		t.Fatalf("SignOSSV4 GET signature mismatch:\ngot:  %s\nwant: %s", getHdrs.Get("Authorization"), expectedGetAuth)
	}

	// 本地 httptest 实际 HTTP 发出请求，确认线上的头与签名头一致
	var gotMethod, gotPath, gotCT, gotDate, gotSHA, gotAuth string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotCT = r.Header.Get("Content-Type")
		gotDate = r.Header.Get("x-oss-date")
		gotSHA = r.Header.Get("x-oss-content-sha256")
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	reqURL, hdrs := SignOSSV4("PUT", "ala-mobile-paddock", "avatars/u1/1.jpg", "ala-mobile-paddock.oss-cn-hangzhou.aliyuncs.com", "cn-hangzhou", "akTest", "testSecret", "image/jpeg", ts, srv.URL)
	payload := []byte("fake-jpeg")
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, reqURL, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header = hdrs
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	resp.Body.Close()
	if gotMethod != http.MethodPut || gotPath != "/avatars/u1/1.jpg" || gotCT != "image/jpeg" || gotDate != "20261114T104659Z" || gotSHA != "UNSIGNED-PAYLOAD" || !strings.HasPrefix(gotAuth, "OSS4-HMAC-SHA256 ") || !bytes.Equal(gotBody, payload) {
		t.Fatalf("wire request mismatch: method=%s path=%s ct=%s date=%s sha=%s auth=%s body=%q", gotMethod, gotPath, gotCT, gotDate, gotSHA, gotAuth, gotBody)
	}
}

func TestOSSURIEncodingRules(t *testing.T) {
	if got := uriEncode("avatars/a b/c.jpg", false); got != "avatars/a%20b/c.jpg" {
		t.Fatalf("space encoding mismatch: %s", got)
	}
	if got := uriEncode("a/b", true); got != "a%2Fb" {
		t.Fatalf("slash encoding mismatch: %s", got)
	}
	if got := uriEncode("a+b:c@d", false); got != "a%2Bb%3Ac%40d" {
		t.Fatalf("sub-delim encoding mismatch: %s", got)
	}
	if got := uriEncode("~-._", false); got != "~-._" {
		t.Fatalf("unreserved mismatch: %s", got)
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
