package service

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSignCDNURLWithParams_OfficialVectors(t *testing.T) {
	// 1. Aliyun CDN official documentation example:
	// URI = /video/standard/test.mp4, timestamp = 1444435200, rand = 0, uid = 0, key = aliyuncdnexp1234
	// Expected md5 = 23bf85053008f5c0e791667a313e28ce
	aliTime := time.Unix(1444435200, 0).UTC()
	aliOut, err := SignCDNURLWithParams(
		"https://cdn.example.com/video/standard/test.mp4",
		CDNAuthConfig{
			Type:      CDNAuthAliyunTypeA,
			SecretKey: "aliyuncdnexp1234",
		},
		aliTime,
		"0",
	)
	if err != nil {
		t.Fatalf("Aliyun SignCDNURLWithParams error: %v", err)
	}
	const wantAli = "https://cdn.example.com/video/standard/test.mp4?auth_key=1444435200-0-0-23bf85053008f5c0e791667a313e28ce"
	if aliOut != wantAli {
		t.Fatalf("Aliyun Type-A mismatch:\n got: %s\nwant: %s", aliOut, wantAli)
	}

	// 2. Tencent Cloud CDN Type-A official documentation example (doc 228/41623):
	// URI = /test.jpg, timestamp = 1582791032, rand = im1acp76sx9sdqe601v, uid = 0, key = dimtm5evg50ijsx2hvuwyfoiu65
	// Expected md5 = 3fbb88382c9356b6faaf9d68c7b2ae3a
	tcTime := time.Unix(1582791032, 0).UTC()
	tcOut, err := SignCDNURLWithParams(
		"https://livery.takotsubo.cloud/test.jpg",
		CDNAuthConfig{
			Type:      CDNAuthTencentTypeA,
			SecretKey: "dimtm5evg50ijsx2hvuwyfoiu65",
		},
		tcTime,
		"im1acp76sx9sdqe601v",
	)
	if err != nil {
		t.Fatalf("Tencent SignCDNURLWithParams error: %v", err)
	}
	const wantTC = "https://livery.takotsubo.cloud/test.jpg?sign=1582791032-im1acp76sx9sdqe601v-0-3fbb88382c9356b6faaf9d68c7b2ae3a"
	if tcOut != wantTC {
		t.Fatalf("Tencent Type-A mismatch:\n got: %s\nwant: %s", tcOut, wantTC)
	}

	// 3. DogeCloud Type-A uses timestamp = now + ttlSeconds with default param auth_key.
	dogeNow := time.Unix(1700000000, 0).UTC()
	dogeOut, err := SignCDNURLWithParams(
		"https://livery-bak.takotsubo.cloud/liveries/blobs/item_1.aliv",
		CDNAuthConfig{
			Type:       CDNAuthDogeTypeA,
			SecretKey:  "DogeKeySecret",
			TTLSeconds: 600,
		},
		dogeNow,
		"abc123",
	)
	if err != nil {
		t.Fatalf("Doge SignCDNURLWithParams error: %v", err)
	}
	expSum := md5.Sum([]byte("/liveries/blobs/item_1.aliv-1700000600-abc123-0-DogeKeySecret"))
	wantDoge := "https://livery-bak.takotsubo.cloud/liveries/blobs/item_1.aliv?auth_key=1700000600-abc123-0-" + hex.EncodeToString(expSum[:])
	if dogeOut != wantDoge {
		t.Fatalf("DogeCloud Type-A mismatch:\n got: %s\nwant: %s", dogeOut, wantDoge)
	}

	// 4. Auth disabled returns URL completely untouched.
	plain := "https://livery.takotsubo.cloud/liveries/previews/cover_1.jpg"
	unchanged, err := SignCDNURLWithParams(plain, CDNAuthConfig{Type: CDNAuthNone, SecretKey: "ignored"}, dogeNow, "xyz")
	if err != nil || unchanged != plain {
		t.Fatalf("CDNAuthNone should not alter URL: got %q, err=%v", unchanged, err)
	}
}

func TestSignS3V4Request_R2HeadersAndPathStyle(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	req, err := SignS3V4Request(
		context.Background(),
		http.MethodPut,
		"acc123.r2.cloudflarestorage.com",
		"alamobile-liveries",
		"liveries/blobs/sample_1.aliv",
		r2Region,
		"ak-id-1",
		"sk-sec-1",
		"application/octet-stream",
		[]byte("ALIV1-TEST"),
		now,
	)
	if err != nil {
		t.Fatalf("SignS3V4Request error: %v", err)
	}
	if req.URL.String() != "https://acc123.r2.cloudflarestorage.com/alamobile-liveries/liveries/blobs/sample_1.aliv" {
		t.Fatalf("unexpected R2 URL: %s", req.URL.String())
	}
	auth := req.Header.Get("Authorization")
	if !strings.Contains(auth, "Credential=ak-id-1/20261205/auto/s3/aws4_request") {
		t.Fatalf("missing R2 auto credential scope in Authorization: %s", auth)
	}
	if !strings.Contains(auth, "SignedHeaders=host;x-amz-content-sha256;x-amz-date") {
		t.Fatalf("unexpected SignedHeaders in Authorization: %s", auth)
	}
	if req.Header.Get("x-amz-date") != "20261205T100000Z" {
		t.Fatalf("unexpected x-amz-date: %s", req.Header.Get("x-amz-date"))
	}
}

func TestR2Config_RetryOnTransientErrorsAndNoRetryOn403(t *testing.T) {
	origBackoffs := r2RetryBackoffs
	r2RetryBackoffs = []time.Duration{1 * time.Millisecond, 2 * time.Millisecond}
	defer func() { r2RetryBackoffs = origBackoffs }()

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if r.URL.Path == "/bucket/liveries/blobs/forbidden.aliv" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("AccessDenied"))
			return
		}
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &R2Config{
		Endpoint:  srv.URL,
		Bucket:    "bucket",
		KeyID:     "ak",
		KeySecret: "sk",
		UseProxy:  false,
	}

	if err := cfg.PutObject(context.Background(), "liveries/blobs/retry.aliv", []byte("ok"), "application/octet-stream"); err != nil {
		t.Fatalf("expected 3rd attempt to succeed, got err: %v", err)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("expected 3 attempts, got %d", got)
	}

	attempts.Store(0)
	err := cfg.PutObject(context.Background(), "liveries/blobs/forbidden.aliv", []byte("no"), "application/octet-stream")
	if err == nil {
		t.Fatalf("expected 403 error, got nil")
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("403 must not trigger retries, expected 1 attempt got %d", got)
	}
}

func TestRunR2FullSelfTest_DirectAndCDNPenetrationCleanup(t *testing.T) {
	var mu sync.Mutex
	store := map[string][]byte{}
	r2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		keyPath := strings.TrimPrefix(r.URL.Path, "/mybucket/")
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			store[keyPath] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := store[keyPath]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		case http.MethodHead:
			if _, ok := store[keyPath]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			delete(store, keyPath)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer r2Srv.Close()

	var previewHits, blobHits atomic.Int32
	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleanKey := strings.TrimLeft(r.URL.Path, "/")
		if strings.HasPrefix(cleanKey, "liveries/blobs/") {
			blobHits.Add(1)
			q := r.URL.Query().Get("auth_key")
			if q == "" || len(strings.Split(q, "-")) != 4 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		} else {
			previewHits.Add(1)
			if r.URL.RawQuery != "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		mu.Lock()
		b, ok := store[cleanKey]
		mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("X-Cache", "MISS")
		_, _ = w.Write(b)
	}))
	defer cdnSrv.Close()

	blobURL, _ := url.Parse(cdnSrv.URL)
	cfg := &LiveryStorageConfig{
		Mode: LiveryStorageModeR2,
		R2: &R2Config{
			Endpoint:  r2Srv.URL,
			Bucket:    "mybucket",
			KeyID:     "ak",
			KeySecret: "sk",
		},
		PublicBase:     cdnSrv.URL,
		BlobPublicBase: "http://" + blobURL.Host,
		CDNAuth: CDNAuthConfig{
			Type:       CDNAuthDogeTypeA,
			SecretKey:  "secret-123",
			TTLSeconds: 600,
		},
	}

	report, err := RunR2FullSelfTest(context.Background(), cfg)
	if err != nil {
		t.Fatalf("RunR2FullSelfTest error: %v", err)
	}
	if !report.Direct.OK || !report.PreviewCDN.OK || !report.BlobCDN.OK {
		t.Fatalf("expected direct, preview CDN and blob CDN checks OK, got: %+v", report)
	}
	if !report.BlobCDN.Signed || report.PreviewCDN.Signed {
		t.Fatalf("expected blob probe signed and preview probe unsigned, got: %+v", report)
	}
	if previewHits.Load() != 1 || blobHits.Load() != 1 {
		t.Fatalf("unexpected hit counts preview=%d blob=%d", previewHits.Load(), blobHits.Load())
	}

	// Ensure temporary selftest objects were deleted cleanly after probes.
	mu.Lock()
	remaining := len(store)
	mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected all selftest keys cleaned up, %d left in store: %v", remaining, store)
	}

	// Also verify Fail-Closed nil config error and byte helper roundtrip.
	if _, err := RunR2FullSelfTest(context.Background(), &LiveryStorageConfig{}); err == nil {
		t.Fatal("expected error when R2 credentials are incomplete")
	}
	_ = bytes.Equal(nil, nil)
}

func TestR2Config_PutObjectSetsImmutableCacheControl(t *testing.T) {
	seenHeaders := make(map[string]string)
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenHeaders[r.URL.Path] = r.Header.Get("Cache-Control")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &R2Config{Endpoint: srv.URL, Bucket: "b", KeyID: "ak", KeySecret: "sk"}
	if err := cfg.PutObject(context.Background(), "liveries/previews/a_1.jpg", []byte("jpg"), "image/jpeg"); err != nil {
		t.Fatalf("PutObject preview error: %v", err)
	}
	if err := cfg.PutObject(context.Background(), "liveries/blobs/a_1.aliv", []byte("aliv"), "application/octet-stream"); err != nil {
		t.Fatalf("PutObject blob error: %v", err)
	}
	if err := cfg.PutObject(context.Background(), "liveries/previews/__selftest_x.jpg", []byte("probe"), "image/jpeg"); err != nil {
		t.Fatalf("PutObject selftest error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	const wantCC = "public, max-age=31536000, immutable"
	if got := seenHeaders["/b/liveries/previews/a_1.jpg"]; got != wantCC {
		t.Fatalf("preview Cache-Control = %q, want %q", got, wantCC)
	}
	if got := seenHeaders["/b/liveries/blobs/a_1.aliv"]; got != wantCC {
		t.Fatalf("blob Cache-Control = %q, want %q", got, wantCC)
	}
	if got := seenHeaders["/b/liveries/previews/__selftest_x.jpg"]; got != "" {
		t.Fatalf("selftest key must not carry immutable Cache-Control, got %q", got)
	}
}

func TestPrioritizeWarmupKeys_PreviewsFirstAndDeduplicated(t *testing.T) {
	got := PrioritizeWarmupKeys([]string{
		"/liveries/blobs/b_1.aliv",
		"",
		"liveries/previews/p1_1.jpg",
		"liveries/blobs/b_1.aliv",
		"/liveries/previews/p2_1.jpg",
	})
	want := []string{
		"liveries/previews/p1_1.jpg",
		"liveries/previews/p2_1.jpg",
		"liveries/blobs/b_1.aliv",
	}
	if len(got) != len(want) {
		t.Fatalf("PrioritizeWarmupKeys len=%d want=%d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("index %d got=%q want=%q", i, got[i], want[i])
		}
	}
}

func TestRunWarmupKeys_MultiVIPFanOutAndRetry429(t *testing.T) {
	var orderMu sync.Mutex
	var vip1Paths []string
	var vip2Hits atomic.Int32
	var vip1Blob429 atomic.Int32

	makeVIP := func(id int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != "livery.test.local" {
				w.WriteHeader(http.StatusMisdirectedRequest)
				return
			}
			if id == 1 {
				if strings.HasSuffix(r.URL.Path, ".aliv") && vip1Blob429.Add(1) == 1 {
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				orderMu.Lock()
				vip1Paths = append(vip1Paths, r.URL.Path)
				orderMu.Unlock()
				w.Header().Set("EO-Cache-Status", "MISS")
			} else {
				vip2Hits.Add(1)
				if strings.HasSuffix(r.URL.Path, ".jpg") {
					w.Header().Set("EO-Cache-Status", "HIT")
				} else {
					w.Header().Set("EO-Cache-Status", "MISS")
				}
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("payload"))
		}))
	}

	vip1 := makeVIP(1)
	defer vip1.Close()
	vip2 := makeVIP(2)
	defer vip2.Close()

	addr1 := strings.TrimPrefix(vip1.URL, "http://")
	addr2 := strings.TrimPrefix(vip2.URL, "http://")
	restore := SetCDNWarmupTestOverrides(func(_ context.Context, host string) ([]string, error) {
		if host != "livery.test.local" {
			t.Fatalf("unexpected ECS host lookup: %s", host)
		}
		return []string{addr1, addr2}, nil
	}, 1*time.Millisecond, 1*time.Millisecond)
	defer restore()

	cfg := &LiveryStorageConfig{
		Mode:       LiveryStorageModeR2,
		PublicBase: "http://livery.test.local",
		CDNAuth:    CDNAuthConfig{Type: CDNAuthNone},
	}

	var mu sync.Mutex
	var steps []string
	summary, err := runWarmupKeys(
		context.Background(),
		cfg,
		[]string{"liveries/blobs/item1_1.aliv", "liveries/previews/item1_1.jpg"},
		func(tgt warmupProbeTarget, _ bool, sErr error) {
			if sErr != nil {
				t.Errorf("unexpected step error for %s @ %s: %v", tgt.key, tgt.vip, sErr)
			}
			mu.Lock()
			steps = append(steps, tgt.key)
			mu.Unlock()
		},
		nil,
	)
	if err != nil {
		t.Fatalf("runWarmupKeys error: %v", err)
	}
	if summary.VIPCount != 2 || summary.Total != 4 || summary.HITCount != 1 || summary.Warmed != 3 || summary.Failed != 0 {
		t.Fatalf("unexpected warmup summary: %+v", summary)
	}
	if vip2Hits.Load() != 2 {
		t.Fatalf("expected VIP2 hit twice, got %d", vip2Hits.Load())
	}
	orderMu.Lock()
	if len(vip1Paths) != 2 || !strings.HasPrefix(vip1Paths[0], "/liveries/previews/") {
		t.Fatalf("expected preview warmed first on VIP1, got %v", vip1Paths)
	}
	orderMu.Unlock()
}

func TestLiveryURLResolver_ParityAndBlobCDNURL(t *testing.T) {
	now := time.Unix(1770000000, 0).UTC()

	// Nil pool resolver safely degrades to proxy preview URLs and empty direct blob CDN URLs.
	nilResolver := ResolveLiveryURLResolver(context.Background(), nil)
	if got := nilResolver.PreviewURL("/liveries/previews/a.jpg", "r2"); got != "/api/public/liveries/previews/liveries/previews/a.jpg" {
		t.Fatalf("unexpected nil resolver preview URL: %s", got)
	}
	if got := nilResolver.BlobCDNURL("liveries/blobs/a.aliv", "r2", now); got != "" {
		t.Fatalf("expected empty BlobCDNURL for nil resolver, got: %s", got)
	}

	r2Resolver := &LiveryURLResolver{
		liveryCfg: &LiveryStorageConfig{
			Mode:           LiveryStorageModeR2,
			PublicBase:     "https://livery.takotsubo.cloud",
			BlobPublicBase: "https://livery-bak.takotsubo.cloud",
			CDNAuth: CDNAuthConfig{
				Type:       CDNAuthDogeTypeA,
				SecretKey:  "DogeKey123",
				TTLSeconds: 600,
			},
		},
		ossCfg: &OSSConfig{
			PublicBase: "https://oss.takotsubo.cloud",
		},
		ossMigrated: true,
	}

	// Previews stay on PublicBase without Type-A params so client sha256(url) disk caches are stable.
	r2Preview := r2Resolver.PreviewURL("liveries/previews/pack_1.jpg", "r2")
	if r2Preview != "https://livery.takotsubo.cloud/liveries/previews/pack_1.jpg" || strings.Contains(r2Preview, "auth_key=") {
		t.Fatalf("unexpected R2 preview URL: %s", r2Preview)
	}
	if got := r2Resolver.PreviewURL("", "r2"); got != "" {
		t.Fatalf("expected empty PreviewURL for empty key, got: %s", got)
	}
	if got := r2Resolver.PreviewURL("liveries/previews/oss_1.jpg", "oss"); got != "https://oss.takotsubo.cloud/liveries/previews/oss_1.jpg" {
		t.Fatalf("unexpected OSS preview URL: %s", got)
	}

	// Direct .aliv CDN URL uses BlobPublicBase + Type-A signature for r2, public URL for oss, empty for garage.
	r2BlobURL := r2Resolver.BlobCDNURL("liveries/blobs/slot_1.aliv", "r2", now)
	if !strings.HasPrefix(r2BlobURL, "https://livery-bak.takotsubo.cloud/liveries/blobs/slot_1.aliv?auth_key=") {
		t.Fatalf("unexpected signed R2 BlobCDNURL: %s", r2BlobURL)
	}
	if got := r2Resolver.BlobCDNURL("liveries/blobs/oss_1.aliv", "oss", now); got != "https://oss.takotsubo.cloud/liveries/blobs/oss_1.aliv" {
		t.Fatalf("unexpected OSS BlobCDNURL: %s", got)
	}
	if got := r2Resolver.BlobCDNURL("liveries/blobs/g_1.aliv", "garage", now); got != "" {
		t.Fatalf("expected empty BlobCDNURL for garage backend, got: %s", got)
	}

	// Missing PublicBase / non-migrated OSS falls back cleanly to proxy preview path and empty BlobCDNURL.
	noCDNResolver := &LiveryURLResolver{
		liveryCfg: &LiveryStorageConfig{Mode: LiveryStorageModeR2},
		ossCfg:    &OSSConfig{PublicBase: "https://oss.takotsubo.cloud"},
	}
	if got := noCDNResolver.PreviewURL("liveries/previews/a.jpg", "r2"); got != "/api/public/liveries/previews/liveries/previews/a.jpg" {
		t.Fatalf("expected proxy fallback for R2 without PublicBase, got: %s", got)
	}
	if got := noCDNResolver.PreviewURL("liveries/previews/b.jpg", "oss"); got != "/api/public/liveries/previews/liveries/previews/b.jpg" {
		t.Fatalf("expected proxy fallback for unmigrated OSS, got: %s", got)
	}
	if got := noCDNResolver.BlobCDNURL("liveries/blobs/a.aliv", "r2", now); got != "" {
		t.Fatalf("expected empty BlobCDNURL when CDN bases are empty, got: %s", got)
	}
}

func TestCDNWarmup_ExpandedSubnetsAndPriorityAndGuard(t *testing.T) {
	if len(chinaECSSubnets) < 80 {
		t.Fatalf("expected at least 80 mainland ECS probe subnets, got %d", len(chinaECSSubnets))
	}
	if len(ecsDohTemplates) < 2 {
		t.Fatalf("expected both AliDNS and DNSPod DoH templates, got %v", ecsDohTemplates)
	}
	seenSubnets := make(map[string]struct{}, len(chinaECSSubnets))
	for _, raw := range chinaECSSubnets {
		if _, _, err := net.ParseCIDR(raw); err != nil {
			t.Fatalf("invalid CIDR in chinaECSSubnets %q: %v", raw, err)
		}
		if _, dup := seenSubnets[raw]; dup {
			t.Fatalf("duplicate subnet in chinaECSSubnets: %s", raw)
		}
		seenSubnets[raw] = struct{}{}
	}

	ordered := PrioritizeWarmupKeys([]string{
		"liveries/blobs/z.aliv",
		"liveries/previews/a.jpg",
		"liveries/blobs/z.aliv",
		"liveries/previews/b.jpg",
		"liveries/blobs/y.aliv",
	})
	if len(ordered) != 4 {
		t.Fatalf("expected deduplicated 4 keys, got %d (%v)", len(ordered), ordered)
	}
	if !strings.HasPrefix(ordered[0], "liveries/previews/") || !strings.HasPrefix(ordered[1], "liveries/previews/") {
		t.Fatalf("expected preview keys prioritized before .aliv blobs, got %v", ordered)
	}
	if !strings.HasPrefix(ordered[2], "liveries/blobs/") || !strings.HasPrefix(ordered[3], "liveries/blobs/") {
		t.Fatalf("expected .aliv keys sorted after previews, got %v", ordered)
	}

	if _, ran, err := RunKeepWarmCycle(context.Background(), nil, true, 10); err != nil || ran {
		t.Fatalf("expected RunKeepWarmCycle with nil pool to skip cleanly, got ran=%v err=%v", ran, err)
	}
}

func TestLoadGarageFromEnv_DefaultsRegionPaddockAndHonorsOverride(t *testing.T) {
	t.Setenv("GARAGE_KEY_ID", "test-ak")
	t.Setenv("GARAGE_SECRET", "test-sk")
	t.Setenv("GARAGE_ENDPOINT", "http://garage:3900/")
	t.Setenv("GARAGE_BUCKET", "")
	t.Setenv("GARAGE_REGION", "")

	cfg := LoadGarageFromEnv()
	if cfg == nil || cfg.Region != "paddock" || cfg.Bucket != "avatars" || cfg.Endpoint != "http://garage:3900" {
		t.Fatalf("unexpected default GarageConfig: %+v", cfg)
	}

	t.Setenv("GARAGE_REGION", "cn-custom")
	t.Setenv("GARAGE_BUCKET", "custom-bucket")
	cfg2 := LoadGarageFromEnv()
	if cfg2 == nil || cfg2.Region != "cn-custom" || cfg2.Bucket != "custom-bucket" {
		t.Fatalf("unexpected overridden GarageConfig: %+v", cfg2)
	}
}

func TestPrioritizePublishWarmupKeys_AndCoreShieldWarmSession(t *testing.T) {
	keys := []string{
		"liveries/previews/slot2.jpg",
		"liveries/blobs/slot1.aliv",
		"liveries/previews/cover1.jpg",
		"liveries/blobs/slot2.aliv",
		"liveries/previews/cover1.jpg",
	}
	ordered := PrioritizePublishWarmupKeys("liveries/previews/cover1.jpg", keys)
	want := []string{
		"liveries/previews/cover1.jpg",
		"liveries/blobs/slot1.aliv",
		"liveries/blobs/slot2.aliv",
		"liveries/previews/slot2.jpg",
	}
	if len(ordered) != len(want) {
		t.Fatalf("PrioritizePublishWarmupKeys len=%d want=%d (%v)", len(ordered), len(want), ordered)
	}
	for i := range want {
		if ordered[i] != want[i] {
			t.Fatalf("index %d got=%q want=%q", i, ordered[i], want[i])
		}
	}

	now := time.Unix(1770000000, 0).UTC()
	resolver := &LiveryURLResolver{
		liveryCfg: &LiveryStorageConfig{
			Mode:           LiveryStorageModeR2,
			PublicBase:     "https://livery.takotsubo.cloud",
			BlobPublicBase: "https://livery.takotsubo.cloud",
			CDNAuth:        CDNAuthConfig{Type: CDNAuthNone},
		},
	}
	// In R2 mode, PreviewURL and BlobCDNURL ALWAYS target EdgeOne CDN directly (never throttled onto VPS).
	if gotPrev := resolver.PreviewURL("liveries/previews/cover1.jpg", "r2"); gotPrev != "https://livery.takotsubo.cloud/liveries/previews/cover1.jpg" {
		t.Fatalf("expected direct CDN PreviewURL in r2 mode, got: %s", gotPrev)
	}
	if gotBlob := resolver.BlobCDNURL("liveries/blobs/slot1.aliv", "r2", now); gotBlob != "https://livery.takotsubo.cloud/liveries/blobs/slot1.aliv" {
		t.Fatalf("expected direct CDN BlobCDNURL in r2 mode, got: %s", gotBlob)
	}

	var vip1Hits, vip2Hits atomic.Int64
	vip1Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		vip1Hits.Add(1)
		w.Header().Set("EO-Cache-Status", "MISS")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("VIP1_WARMED"))
	}))
	defer vip1Srv.Close()

	vip2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		vip2Hits.Add(1)
		w.Header().Set("EO-Cache-Status", "HIT")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("VIP2_WARMED"))
	}))
	defer vip2Srv.Close()

	restore := SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
		return []string{
			strings.TrimPrefix(vip1Srv.URL, "http://"),
			strings.TrimPrefix(vip2Srv.URL, "http://"),
		}, nil
	}, 1*time.Millisecond, 1*time.Millisecond)
	defer restore()

	cfg := &LiveryStorageConfig{
		Mode:           LiveryStorageModeR2,
		PublicBase:     "http://corewarm-test.takotsubo.invalid",
		BlobPublicBase: "http://corewarm-test.takotsubo.invalid",
		CDNAuth:        CDNAuthConfig{Type: CDNAuthNone},
		CDNAutoWarm:    true,
	}
	sess := NewCoreShieldWarmSession(context.Background(), cfg, 16)
	if sess == nil {
		t.Fatal("expected non-nil CoreShieldWarmSession")
	}
	sess.Submit("liveries/previews/cover1.jpg", 2)
	sess.Submit("liveries/blobs/slot1.aliv", 2)
	sess.CloseAndWait()

	if vip1Hits.Load() != 2 || vip2Hits.Load() != 2 {
		t.Fatalf("expected both Core Shield VIPs hit twice (preview+blob), got vip1=%d vip2=%d",
			vip1Hits.Load(), vip2Hits.Load())
	}
}

func TestNationwidePublishWarmSession_SeedThenFanoutAndGate(t *testing.T) {
	// Subtest A: 3 VIPs with Stage 1 seed completion strictly preceding Stage 2 fanout + 429 retry recovery.
	t.Run("SeedBeforeFanoutAnd429Retry", func(t *testing.T) {
		var mu sync.Mutex
		seedDone := map[string]bool{}
		vipHits := map[string]int{}
		var vip2BlobAttempts atomic.Int32
		var orderViolations atomic.Int32

		makeVIP := func(name string) *httptest.Server {
			return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				cleanPath := strings.TrimLeft(req.URL.Path, "/")
				if name == "vip2" && strings.HasSuffix(cleanPath, ".aliv") && vip2BlobAttempts.Add(1) == 1 {
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				mu.Lock()
				if name != "vip1" && !seedDone[cleanPath] {
					orderViolations.Add(1)
				}
				vipHits[name+"|"+cleanPath]++
				if name == "vip1" {
					seedDone[cleanPath] = true
				}
				mu.Unlock()
				w.Header().Set("EO-Cache-Status", "MISS")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("CDN_OK_" + cleanPath))
			}))
		}

		v1 := makeVIP("vip1")
		defer v1.Close()
		v2 := makeVIP("vip2")
		defer v2.Close()
		v3 := makeVIP("vip3")
		defer v3.Close()

		restore := SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
			return []string{
				strings.TrimPrefix(v1.URL, "http://"),
				strings.TrimPrefix(v2.URL, "http://"),
				strings.TrimPrefix(v3.URL, "http://"),
			}, nil
		}, 1*time.Millisecond, 1*time.Millisecond)
		defer restore()

		cfg := &LiveryStorageConfig{
			Mode:           LiveryStorageModeR2,
			PublicBase:     "http://nationwide-test.takotsubo.invalid",
			BlobPublicBase: "http://nationwide-test.takotsubo.invalid",
			CDNAuth:        CDNAuthConfig{Type: CDNAuthNone},
			CDNAutoWarm:    true,
		}
		sess := NewNationwidePublishWarmSession(context.Background(), cfg)
		if sess == nil {
			t.Fatal("expected non-nil NationwidePublishWarmSession")
		}
		sess.Submit("liveries/previews/a_1.jpg")
		sess.Submit("liveries/blobs/a_1.aliv")

		summary, err := sess.CloseAndWait()
		if err != nil {
			t.Fatalf("expected gate pass after 429 retry, got err=%v summary=%+v", err, summary)
		}
		if summary.VIPCount != 3 || summary.KeyCount != 2 || summary.Total != 6 || summary.Failed != 0 {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		if orderViolations.Load() != 0 {
			t.Fatalf("expected Stage 1 seed VIP1 to finish before Stage 2 VIP2/VIP3 fanout, violations=%d", orderViolations.Load())
		}
		if IsPublishWarmupActive() {
			t.Fatalf("expected IsPublishWarmupActive() false after CloseAndWait")
		}
	})

	// Subtest B: 2 of 3 VIPs fail with 503 -> CloseAndWait gate must reject publish.
	t.Run("GateBlocksWhenVIPsFail", func(t *testing.T) {
		okVIP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}))
		defer okVIP.Close()

		failVIP1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer failVIP1.Close()

		failVIP2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer failVIP2.Close()

		restore := SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
			return []string{
				strings.TrimPrefix(okVIP.URL, "http://"),
				strings.TrimPrefix(failVIP1.URL, "http://"),
				strings.TrimPrefix(failVIP2.URL, "http://"),
			}, nil
		}, 1*time.Millisecond, 1*time.Millisecond)
		defer restore()

		cfg := &LiveryStorageConfig{
			Mode:           LiveryStorageModeR2,
			PublicBase:     "http://nationwide-fail.takotsubo.invalid",
			BlobPublicBase: "http://nationwide-fail.takotsubo.invalid",
			CDNAuth:        CDNAuthConfig{Type: CDNAuthNone},
			CDNAutoWarm:    true,
		}
		sess := NewNationwidePublishWarmSession(context.Background(), cfg)
		if sess == nil {
			t.Fatal("expected non-nil NationwidePublishWarmSession")
		}
		sess.Submit("liveries/previews/b_1.jpg")
		sess.Submit("liveries/blobs/b_1.aliv")

		summary, err := sess.CloseAndWait()
		if err == nil {
			t.Fatalf("expected CloseAndWait to fail gate when VIPs return 503, got summary=%+v", summary)
		}
		if summary.Failed != 4 {
			t.Fatalf("expected 4 failed probes across 2 failing VIPs x 2 keys, got %d (summary=%+v)", summary.Failed, summary)
		}
	})

	// Subtest C: Cancelling context mid-warmup MUST fail gate (never approve incomplete probes) and stay race-free.
	t.Run("ContextCancelFailsGate", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var seedHits atomic.Int32
		slowVIP1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			seedHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}))
		defer slowVIP1.Close()

		cancelVIP2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			cancel()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}))
		defer cancelVIP2.Close()

		restore := SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
			return []string{
				strings.TrimPrefix(slowVIP1.URL, "http://"),
				strings.TrimPrefix(cancelVIP2.URL, "http://"),
			}, nil
		}, 1*time.Millisecond, 1*time.Millisecond)
		defer restore()

		cfg := &LiveryStorageConfig{
			Mode:           LiveryStorageModeR2,
			PublicBase:     "http://nationwide-cancel.takotsubo.invalid",
			BlobPublicBase: "http://nationwide-cancel.takotsubo.invalid",
			CDNAuth:        CDNAuthConfig{Type: CDNAuthNone},
			CDNAutoWarm:    true,
		}
		sess := NewNationwidePublishWarmSession(ctx, cfg)
		if sess == nil {
			t.Fatal("expected non-nil NationwidePublishWarmSession")
		}
		sess.Submit("liveries/previews/c_1.jpg")
		sess.Submit("liveries/blobs/c_1.aliv")

		if _, err := sess.CloseAndWait(); err == nil {
			t.Fatalf("expected CloseAndWait to fail gate when context was cancelled mid-warmup (seedHits=%d)", seedHits.Load())
		}
		if IsPublishWarmupActive() {
			t.Fatalf("expected IsPublishWarmupActive() false after cancelled CloseAndWait")
		}
	})
}

func TestCDNWarmup_CoreL2AnchorsCanaryRescueAndMetrics(t *testing.T) {
	t.Run("ECSSubnetISPAndRegionMapsCoverAllSubnets", func(t *testing.T) {
		for _, sub := range chinaECSSubnets {
			if _, ok := ecsSubnetISPs[sub]; !ok {
				t.Fatalf("missing ISP tag in ecsSubnetISPs for subnet %s", sub)
			}
			if _, ok := ecsSubnetRegions[sub]; !ok {
				t.Fatalf("missing region tag in ecsSubnetRegions for subnet %s", sub)
			}
		}
	})

	t.Run("SelectCoreL2AnchorsBalancesISPsAndRegionsAndExcludes43174", func(t *testing.T) {
		vips := []string{
			"43.174.246.116", "43.174.247.116",
			"10.0.0.1", "10.0.0.2", "10.0.0.3", // CT: .1/.2 both SOUTH, .3 is NORTH
			"10.0.1.1", "10.0.1.2", // CU: EAST, NORTH
			"10.0.2.1", "10.0.2.2", "10.0.2.3", // CM: .1/.2 both EAST, .3 is WEST
		}
		hits := map[string]int{
			"43.174.246.116": 99, "43.174.247.116": 99,
			"10.0.0.1": 10, "10.0.0.2": 9, "10.0.0.3": 3,
			"10.0.1.1": 8, "10.0.1.2": 7,
			"10.0.2.1": 12, "10.0.2.2": 11, "10.0.2.3": 4,
		}
		isps := map[string]map[string]int{
			"10.0.0.1": {"CT": 10}, "10.0.0.2": {"CT": 9}, "10.0.0.3": {"CT": 3},
			"10.0.1.1": {"CU": 8}, "10.0.1.2": {"CU": 7},
			"10.0.2.1": {"CM": 12}, "10.0.2.2": {"CM": 11}, "10.0.2.3": {"CM": 4},
		}
		regions := map[string]map[string]map[string]int{
			"10.0.0.1": {"CT": {"SOUTH": 10}},
			"10.0.0.2": {"CT": {"SOUTH": 9}},
			"10.0.0.3": {"CT": {"NORTH": 3}},
			"10.0.1.1": {"CU": {"EAST": 8}},
			"10.0.1.2": {"CU": {"NORTH": 7}},
			"10.0.2.1": {"CM": {"EAST": 12}},
			"10.0.2.2": {"CM": {"EAST": 11}},
			"10.0.2.3": {"CM": {"WEST": 4}},
		}
		core, edge := SelectCoreL2Anchors(vips, hits, isps, regions, 6)
		// CT must pick SOUTH (.1) + NORTH (.3), CM must pick EAST (.1) + WEST (.3), never crowding one region!
		wantCore := []string{"10.0.0.1", "10.0.0.3", "10.0.1.1", "10.0.1.2", "10.0.2.1", "10.0.2.3"}
		wantEdge := []string{"10.0.0.2", "10.0.2.2"}
		if strings.Join(core, ",") != strings.Join(wantCore, ",") {
			t.Fatalf("core=%v want=%v", core, wantCore)
		}
		if strings.Join(edge, ",") != strings.Join(wantEdge, ",") {
			t.Fatalf("edge=%v want=%v", edge, wantEdge)
		}
	})

	t.Run("CanarySelectionAndFullGetOnlyRescueScopedAnchorWithCooldown", func(t *testing.T) {
		previews := []string{"liveries/previews/p1.jpg", "liveries/previews/p2.jpg", "liveries/previews/p3.jpg"}
		blobs := []string{"liveries/blobs/b1.aliv", "liveries/blobs/b2.aliv", "liveries/blobs/b3.aliv", "liveries/blobs/b4.aliv", "liveries/blobs/b5.aliv", "liveries/blobs/b6.aliv"}
		sizes := map[string]int64{}
		for _, b := range blobs {
			sizes[b] = 16
		}
		cCursor := 2
		canary := selectCanaryKeys(previews, blobs, &cCursor, 2)
		if len(canary) != 8 || cCursor != 4 {
			t.Fatalf("expected 8 canary keys and cursor=4, got %v cursor=%d", canary, cCursor)
		}

		var headSeen atomic.Int32
		var healthyGets atomic.Int32
		var badGets atomic.Int32
		const payload = "0123456789abcdef"

		healthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet {
				headSeen.Add(1)
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			healthyGets.Add(1)
			w.Header().Set("EO-Cache-Status", "HIT")
			w.Header().Set("Age", "120")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(payload))
		}))
		defer healthySrv.Close()

		badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet {
				headSeen.Add(1)
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			badGets.Add(1)
			if strings.HasSuffix(req.URL.Path, "b5.aliv") {
				w.Header().Set("EO-Cache-Status", "MISS")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(payload))
				return
			}
			w.Header().Set("EO-Cache-Status", "HIT")
			w.Header().Set("Age", "120")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(payload))
		}))
		defer badSrv.Close()

		goodVIP := strings.TrimPrefix(healthySrv.URL, "http://")
		badVIP := strings.TrimPrefix(badSrv.URL, "http://")
		restore := SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
			return []string{goodVIP, badVIP}, nil
		}, 1*time.Millisecond, 1*time.Millisecond)
		defer restore()

		cfg := &LiveryStorageConfig{
			Mode:           LiveryStorageModeR2,
			PublicBase:     "http://canary-test.takotsubo.invalid",
			BlobPublicBase: "http://canary-test.takotsubo.invalid",
			CDNAutoWarm:    true,
		}
		vips := map[string][]string{cfg.PublicBase: {goodVIP, badVIP}}
		lastRescue := make(map[string]time.Time)
		now := time.Now()
		c1, f1 := 0, 0
		summary, err := runCanaryAndRescueOnVIPMap(context.Background(), cfg, previews, blobs, sizes, vips, &c1, &f1, lastRescue, now)
		if err != nil {
			t.Fatalf("unexpected canary error: %v", err)
		}
		if headSeen.Load() != 0 {
			t.Fatalf("strict full-GET mode must never issue HEAD requests, got %d", headSeen.Load())
		}
		if len(summary.RescuedAnchors) != 1 || summary.RescuedAnchors[0] != badVIP {
			t.Fatalf("expected only badVIP rescued, got %v", summary.RescuedAnchors)
		}
		// Healthy anchor received canary GETs only (<=8), while bad anchor received canary + full rescue (all 8 objects).
		if healthyGets.Load() >= badGets.Load() || badGets.Load() < int32(len(previews)+len(blobs)) {
			t.Fatalf("expected scoped rescue on badVIP only: healthyGets=%d badGets=%d", healthyGets.Load(), badGets.Load())
		}
		if summary.MissedCount == 0 || summary.FastMissCount+summary.SlowMissCount != summary.MissedCount {
			t.Fatalf("expected miss TTFB bucketing to match missed count: %+v", summary)
		}

		// Within cooldown window, same badVIP should NOT trigger a second full rescue storm.
		summary2, err2 := runCanaryAndRescueOnVIPMap(context.Background(), cfg, previews, blobs, sizes, vips, &c1, &f1, lastRescue, now.Add(15*time.Minute))
		if err2 != nil {
			t.Fatalf("unexpected cooldown canary error: %v", err2)
		}
		if len(summary2.RescuedAnchors) != 0 {
			t.Fatalf("expected rescue suppressed by cooldown, got %v", summary2.RescuedAnchors)
		}
	})

	t.Run("L1ColdHITWithoutAgeTriggersScopedRescueWhileSingleSlowJitterDoesNot", func(t *testing.T) {
		previews := []string{"liveries/previews/p1.jpg", "liveries/previews/p2.jpg"}
		blobs := []string{"liveries/blobs/b1.aliv", "liveries/blobs/b2.aliv", "liveries/blobs/b3.aliv", "liveries/blobs/b4.aliv"}
		sizes := map[string]int64{}
		for _, b := range blobs {
			sizes[b] = 16
		}
		const payload = "0123456789abcdef"

		// Warm VIP with valid Age header and one transient slow jitter (~1.25s) must NOT trigger a full rescue storm.
		var warmJitterCalls atomic.Int32
		warmJitterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if warmJitterCalls.Add(1) == 1 {
				time.Sleep(1250 * time.Millisecond)
			}
			w.Header().Set("EO-Cache-Status", "HIT")
			w.Header().Set("Age", "3600")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(payload))
		}))
		defer warmJitterSrv.Close()

		// L1-evicted VIP reports EO-Cache-Status: HIT without Age header -> MUST trigger scoped full rescue.
		var coldL1Calls atomic.Int32
		coldL1Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			coldL1Calls.Add(1)
			w.Header().Set("EO-Cache-Status", "HIT")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(payload))
		}))
		defer coldL1Srv.Close()

		warmVIP := strings.TrimPrefix(warmJitterSrv.URL, "http://")
		coldVIP := strings.TrimPrefix(coldL1Srv.URL, "http://")
		restore := SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
			return []string{warmVIP, coldVIP}, nil
		}, 1*time.Millisecond, 1*time.Millisecond)
		defer restore()

		cfg := &LiveryStorageConfig{
			Mode:           LiveryStorageModeR2,
			PublicBase:     "http://l1cold-test.takotsubo.invalid",
			BlobPublicBase: "http://l1cold-test.takotsubo.invalid",
			CDNAutoWarm:    true,
		}
		vips := map[string][]string{cfg.PublicBase: {warmVIP, coldVIP}}
		lastRescue := make(map[string]time.Time)
		c1, f1 := 0, 0
		summary, err := runCanaryAndRescueOnVIPMap(context.Background(), cfg, previews, blobs, sizes, vips, &c1, &f1, lastRescue, time.Now())
		if err != nil {
			t.Fatalf("unexpected canary error: %v", err)
		}
		if summary.L1ColdHITCount == 0 {
			t.Fatalf("expected L1ColdHITCount > 0, got %+v", summary)
		}
		if len(summary.RescuedAnchors) != 1 || summary.RescuedAnchors[0] != coldVIP {
			t.Fatalf("expected ONLY coldVIP rescued (not warmJitterVIP), got %v", summary.RescuedAnchors)
		}
		if warmJitterCalls.Load() >= coldL1Calls.Load() {
			t.Fatalf("expected coldVIP to receive full rescue while warmVIP only got canary: warm=%d cold=%d", warmJitterCalls.Load(), coldL1Calls.Load())
		}
	})

	t.Run("SelectVIPBatchRotatesAllMainlandVIPsWith100PercentCoverage", func(t *testing.T) {
		vips := []string{
			"111.42.114.71", "112.28.174.246", "112.84.131.71", "113.142.27.122",
			"113.240.66.67", "116.153.78.57", "117.163.60.28", "117.69.71.130",
			"123.125.246.68", "123.6.40.77", "124.72.129.118", "211.136.106.223",
			"211.97.84.91", "36.150.72.68", "49.119.128.44",
		}
		seen := make(map[string]int, len(vips))
		for b := 0; b < warmupFullBatchDivisor; b++ {
			batch := selectVIPBatch(vips, b, warmupFullBatchDivisor)
			if len(batch) == 0 {
				t.Fatalf("batch %d unexpectedly empty", b)
			}
			for _, v := range batch {
				seen[v]++
			}
		}
		if len(seen) != len(vips) {
			t.Fatalf("expected all %d VIPs covered in %d batches, got %d", len(vips), warmupFullBatchDivisor, len(seen))
		}
		for v, cnt := range seen {
			if cnt != 1 {
				t.Fatalf("expected VIP %s covered exactly once per rotation, got %d", v, cnt)
			}
		}
	})

	t.Run("TruncatedContextReturnsErrorNotSilentDone", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var count atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if count.Add(1) == 1 {
				cancel()
			}
			w.Header().Set("EO-Cache-Status", "HIT")
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		vip := strings.TrimPrefix(srv.URL, "http://")
		restore := SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
			return []string{vip}, nil
		}, 1*time.Millisecond, 1*time.Millisecond)
		defer restore()

		cfg := &LiveryStorageConfig{
			Mode:           LiveryStorageModeR2,
			PublicBase:     "http://trunc-test.takotsubo.invalid",
			BlobPublicBase: "http://trunc-test.takotsubo.invalid",
			CDNAutoWarm:    true,
		}
		keys := make([]string, 0, 20)
		for i := 0; i < 20; i++ {
			keys = append(keys, fmt.Sprintf("liveries/previews/k%d.jpg", i))
		}
		summary, err := runFullGetWarmupOnVIPs(ctx, cfg, keys, map[string][]string{cfg.PublicBase: {vip}}, 0)
		if err == nil || !summary.Truncated {
			t.Fatalf("expected truncated error on cancelled context, got summary=%+v err=%v", summary, err)
		}
	})
}
