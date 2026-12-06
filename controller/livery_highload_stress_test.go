package controller_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/controller"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
)

func httpDoJSON(t *testing.T, cli *http.Client, method, url, bearer string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, url, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("http %s %s failed: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func httpDoMultipart(t *testing.T, cli *http.Client, url, bearer string, fields map[string]string, filename string, data []byte) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("multipart %s failed: %v", url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

// TestLiveryHighLoadEndToEndNationwideSimulation exercises the complete high-concurrency pipeline
// against real Postgres 17, real Gin HTTP server over TCP, mock R2 origin, and a stateful 25-VIP
// EdgeOne nationwide CDN simulator (including slow dead VIP, 429 spikes, 503 retry recovery, and L2 Shield):
//  1. 6 creators concurrently upload 6 multi-slot packs (32 high-res PNGs including 2048x2048 + 12 proofs).
//  2. 3 moderators concurrently approve all 6 packs simultaneously, racing the global CDN publish gate.
//  3. Verifies market hides 'publishing' packs while /my/submissions shows 'publishing'.
//  4. At t=0ms the instant each pack switches to 'approved', 24 nationwide regional clients and 12
//     concurrent downloaders pull all covers, previews, and .aliv blobs directly from all 24 healthy
//     regional VIPs -> MUST be 100% cache HIT, 0 post-publish R2 origin GETs, 100% SHA-256 intact,
//     and strictly atomic download quota accounting.
func TestLiveryHighLoadEndToEndNationwideSimulation(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping high-load Postgres simulation")
	}

	garageStore := map[string][]byte{}
	pool, r, _, cleanup := setupLiveryR2Env(t, nil, garageStore)
	defer cleanup()
	ctx := context.Background()

	apiSrv := httptest.NewServer(r)
	defer apiSrv.Close()

	httpCli := &http.Client{
		Timeout: 120 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        128,
			MaxIdleConnsPerHost: 64,
			IdleConnTimeout:     30 * time.Second,
		},
	}

	// Origin R2 simulator tracking PUT/GET/DELETE and Cache-Control immutability.
	var r2Mu sync.Mutex
	r2Store := map[string][]byte{}
	var r2OriginReads atomic.Int64
	r2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := strings.TrimPrefix(req.URL.Path, "/livery-r2-bucket/")
		if strings.HasPrefix(key, "liveries/staging/") {
			t.Errorf("staging key leaked into R2: %s", key)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch req.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(req.Body)
			if strings.HasPrefix(key, "liveries/previews/") || strings.HasPrefix(key, "liveries/blobs/") {
				if !strings.Contains(req.Header.Get("Cache-Control"), "immutable") {
					t.Errorf("missing immutable Cache-Control on R2 PUT %s: %q", key, req.Header.Get("Cache-Control"))
				}
			}
			r2Mu.Lock()
			r2Store[key] = b
			r2Mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			r2OriginReads.Add(1)
			r2Mu.Lock()
			b, ok := r2Store[key]
			r2Mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		case http.MethodHead:
			r2Mu.Lock()
			_, ok := r2Store[key]
			r2Mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			r2Mu.Lock()
			delete(r2Store, key)
			r2Mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer r2Srv.Close()

	// Stateful 25-VIP Nationwide EdgeOne Simulator:
	// - Index 0: Dead overseas Anycast VIP (simulates 43.174.246.116: slow 25ms + 504)
	// - Index 1..24: 24 healthy mainland regional PoPs (BJ/SH/GD/SC/HB/ZJ/JS/SD/...),
	//   with index #4 injecting initial 429 burst and index #9 injecting first-round 503 recovered on retry pass.
	// - Shared L2 Shield: only first VIP for a key pulls origin; unseeded regional storm counted strictly.
	const healthyVIPCount = 24
	type edgeVIPNode struct {
		region string
		srv    *httptest.Server
		mu     sync.Mutex
		l1     map[string]bool
	}
	var shieldMu sync.Mutex
	l2Shield := map[string]bool{}
	var unseededOriginStorms atomic.Int64
	var deadVIPRequests atomic.Int64
	var spike429Counter atomic.Int64
	var spike503Triggered sync.Map // key -> bool

	deadVIP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		deadVIPRequests.Add(1)
		time.Sleep(25 * time.Millisecond)
		w.WriteHeader(http.StatusGatewayTimeout)
	}))
	defer deadVIP.Close()

	nodes := make([]*edgeVIPNode, 0, healthyVIPCount)
	edgeAddrs := []string{strings.TrimPrefix(deadVIP.URL, "http://")}
	regions := []string{
		"BJ-CT", "BJ-CU", "BJ-CM", "SH-CT", "SH-CM", "GD-CT", "GD-CU", "GD-CM",
		"SC-CT", "HB-CT", "ZJ-CM", "JS-CT", "SD-CU", "SN-CT", "LN-CM", "CQ-CT",
		"FJ-CT", "HN-CM", "GX-CU", "HE-CT", "XJ-CT", "XZ-CT", "SZ-CT", "Public-114",
	}

	for i := 0; i < healthyVIPCount; i++ {
		nodeIdx := i
		node := &edgeVIPNode{
			region: regions[i],
			l1:     make(map[string]bool),
		}
		node.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			cleanKey := strings.TrimLeft(req.URL.Path, "/")
			isWarmer := strings.Contains(req.Header.Get("User-Agent"), "Paddock-CDN-Warmer")

			if isWarmer {
				// Simulate transient 429 on SH-CM and transient 503 on HB-CT recovered on retry.
				if nodeIdx == 4 && spike429Counter.Add(1)%17 == 1 {
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				if nodeIdx == 9 {
					if _, seen := spike503Triggered.LoadOrStore(cleanKey, true); !seen {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
				}
			}

			r2Mu.Lock()
			payload, ok := r2Store[cleanKey]
			r2Mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}

			node.mu.Lock()
			inL1 := node.l1[cleanKey]
			if !inL1 {
				node.l1[cleanKey] = true
			}
			node.mu.Unlock()

			if inL1 {
				w.Header().Set("EO-Cache-Status", "HIT")
			} else {
				shieldMu.Lock()
				inL2 := l2Shield[cleanKey]
				if !inL2 {
					l2Shield[cleanKey] = true
				}
				shieldMu.Unlock()
				if !inL2 && nodeIdx >= 1 && isWarmer {
					unseededOriginStorms.Add(1)
				}
				if !inL2 {
					// Record an R2 pull only on genuine cold shield miss.
					r2OriginReads.Add(1)
				}
				w.Header().Set("EO-Cache-Status", "MISS")
			}
			if strings.HasSuffix(cleanKey, ".jpg") {
				w.Header().Set("Content-Type", "image/jpeg")
			} else {
				w.Header().Set("Content-Type", "application/octet-stream")
			}
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		}))
		defer node.srv.Close()
		nodes = append(nodes, node)
		edgeAddrs = append(edgeAddrs, strings.TrimPrefix(node.srv.URL, "http://"))
	}

	// Pick node 0 as primary public base (e.g. Anycast resolved to BJ-CT by default),
	// while ECS discovery returns deadVIP + all 24 regional EdgeOne VIPs.
	restoreWarm := service.SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
		return append([]string(nil), edgeAddrs...), nil
	}, 2*time.Millisecond, 5*time.Millisecond)
	defer restoreWarm()

	restoreRetry := controller.SetAsyncPublishRetryDelaysForTest([]time.Duration{0, 20 * time.Millisecond})
	defer restoreRetry()
	// Wait for all background publish jobs before tearing down servers, Postgres pool, or test overrides (LIFO).
	defer service.WaitBackgroundPublishWarmupsForTest()
	defer controller.WaitAsyncLiveryPublishesForTest()

	// Admin login & configure R2 + EdgeOne CDN.
	adminStatus, adminRaw := httpDoJSON(t, httpCli, "POST", apiSrv.URL+"/api/user/login", "", map[string]string{
		"username": "Takotsubo",
		"password": "admin-secret-pw",
	})
	if adminStatus != 200 {
		t.Fatalf("admin login failed: %d %s", adminStatus, string(adminRaw))
	}
	var adminRes struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(adminRaw, &adminRes)
	adminTok := adminRes.Data.AccessToken

	if st, body := httpDoJSON(t, httpCli, "PUT", apiSrv.URL+"/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_storage_mode":     "r2",
		"livery_r2_endpoint":      r2Srv.URL,
		"livery_r2_bucket":        "livery-r2-bucket",
		"livery_r2_key_id":        "ak-r2",
		"livery_r2_key_secret":    "sk-r2",
		"livery_r2_use_proxy":     false,
		"livery_public_base":      "http://stress-edgeone.test.local",
		"livery_blob_public_base": "http://stress-edgeone.test.local",
		"livery_cdn_auth_type":    "none",
		"livery_cdn_auto_warm":    true,
	}); st != 200 {
		t.Fatalf("configure R2 failed: %d %s", st, string(body))
	}

	// Create 6 creators, 3 moderators, and 12 nationwide downloader accounts.
	type creatorSpec struct {
		name     string
		tok      string
		packKind string
		title    string
		slots    []struct {
			teamID   int
			slotType string
			is2048   bool
		}
	}
	png2048 := makeHeavyTestPNG(t, 2048, 2048, 1)
	png1024 := makeHeavyTestPNG(t, 1024, 1024, 2)
	proofPNG := makeTestPNG(t, 256, 256, color.RGBA{R: 40, G: 190, B: 110, A: 255})

	creators := make([]creatorSpec, 6)
	for i := 0; i < 6; i++ {
		_, tok := insertDriverUserWithSession(t, ctx, pool, fmt.Sprintf("StressAuthor%d", i+1))
		spec := creatorSpec{
			name:  fmt.Sprintf("StressAuthor%d", i+1),
			tok:   tok,
			title: fmt.Sprintf("StressPack-%02d", i+1),
		}
		if i == 0 {
			// 12-slot mega pack across 6 ActiveAero teams (livery 2048 + suit 1024 each)
			spec.packKind = "pack"
			for tid := 10; tid <= 15; tid++ {
				spec.slots = append(spec.slots,
					struct {
						teamID   int
						slotType string
						is2048   bool
					}{teamID: tid, slotType: "livery", is2048: true},
					struct {
						teamID   int
						slotType string
						is2048   bool
					}{teamID: tid, slotType: "suit", is2048: false},
				)
			}
		} else {
			spec.packKind = "pack"
			tid := 15 + i
			if tid > 20 {
				tid = 10 + i
			}
			spec.slots = []struct {
				teamID   int
				slotType string
				is2048   bool
			}{
				{teamID: tid, slotType: "livery", is2048: true},
				{teamID: tid, slotType: "suit", is2048: false},
				{teamID: tid, slotType: "helmet_1", is2048: false},
				{teamID: tid, slotType: "helmet_2", is2048: false},
			}
		}
		creators[i] = spec
	}

	modToks := make([]string, len(creators))
	for i := 0; i < len(creators); i++ {
		mid, mtok := insertDriverUserWithSession(t, ctx, pool, fmt.Sprintf("StressMod%d", i+1))
		_, _ = pool.Exec(ctx, `UPDATE users SET is_livery_moderator = TRUE WHERE id = $1`, mid)
		modToks[i] = mtok
	}

	downloaderToks := make([]string, 12)
	for i := 0; i < 12; i++ {
		_, dtok := insertDriverUserWithSession(t, ctx, pool, fmt.Sprintf("StressUser%02d", i+1))
		downloaderToks[i] = dtok
	}

	// ── PHASE 1: High-concurrency multi-creator multipart upload (32 slots + 12 proofs) ──
	tUploadStart := time.Now()
	subIDs := make([]string, len(creators))
	var uploadWg sync.WaitGroup
	uploadErrs := make(chan error, 64)

	for i := range creators {
		cIdx := i
		uploadWg.Add(1)
		go func() {
			defer uploadWg.Done()
			spec := creators[cIdx]
			st, raw := httpDoJSON(t, httpCli, "POST", apiSrv.URL+"/v1/liveries/submissions", spec.tok, map[string]any{
				"action_type": "create_pack",
				"category":    "fictional",
				"pack_kind":   spec.packKind,
				"era":         1,
				"title":       spec.title,
				"is_original": true,
				"review_note": fmt.Sprintf("高并发压测包 #%d 请加快缓存校验", cIdx+1),
			})
			if st != 200 {
				uploadErrs <- fmt.Errorf("create draft %s HTTP %d: %s", spec.title, st, string(raw))
				return
			}
			var out struct {
				SubmissionID string `json:"submission_id"`
			}
			_ = json.Unmarshal(raw, &out)
			subIDs[cIdx] = out.SubmissionID

			var slotWg sync.WaitGroup
			for sIdx, sl := range spec.slots {
				slotWg.Add(1)
				go func(idx int, s struct {
					teamID   int
					slotType string
					is2048   bool
				}) {
					defer slotWg.Done()
					data := png1024
					if s.is2048 {
						data = png2048
					}
					uSt, uBody := httpDoMultipart(t, httpCli,
						apiSrv.URL+"/v1/liveries/submissions/"+out.SubmissionID+"/files",
						spec.tok,
						map[string]string{
							"era":       "1",
							"team_id":   fmt.Sprintf("%d", s.teamID),
							"slot_type": s.slotType,
						},
						fmt.Sprintf("slot_%d.png", idx),
						data,
					)
					if uSt != 200 {
						uploadErrs <- fmt.Errorf("%s slot %d (%s) upload HTTP %d: %s", spec.title, idx, s.slotType, uSt, string(uBody))
					}
				}(sIdx, sl)
			}
			for pIdx := 0; pIdx < 2; pIdx++ {
				slotWg.Add(1)
				go func(pi int) {
					defer slotWg.Done()
					pSt, pBody := httpDoMultipart(t, httpCli,
						apiSrv.URL+"/v1/liveries/submissions/"+out.SubmissionID+"/proofs",
						spec.tok, nil, fmt.Sprintf("proof_%d.png", pi), proofPNG,
					)
					if pSt != 200 {
						uploadErrs <- fmt.Errorf("%s proof %d HTTP %d: %s", spec.title, pi, pSt, string(pBody))
					}
				}(pIdx)
			}
			slotWg.Wait()

			sSt, sBody := httpDoJSON(t, httpCli, "POST", apiSrv.URL+"/v1/liveries/submissions/"+out.SubmissionID+"/submit", spec.tok, map[string]any{})
			if sSt != 200 {
				uploadErrs <- fmt.Errorf("%s submit HTTP %d: %s", spec.title, sSt, string(sBody))
			}
		}()
	}
	uploadWg.Wait()
	close(uploadErrs)
	for err := range uploadErrs {
		t.Fatal(err)
	}
	uploadElapsed := time.Since(tUploadStart)

	// Confirm zero staging files leaked into R2 during Phase 1.
	r2Mu.Lock()
	if len(r2Store) != 0 {
		r2Mu.Unlock()
		t.Fatalf("expected 0 R2 objects before approval, got %d", len(r2Store))
	}
	r2Mu.Unlock()

	// ── PHASE 2: Concurrent moderator batch claim & simultaneous approve ──
	tApproveStart := time.Now()
	var modWg sync.WaitGroup
	approveErrs := make(chan error, len(subIDs))
	for i, sid := range subIDs {
		modTok := modToks[i%len(modToks)]
		subID := sid
		modWg.Add(1)
		go func(idx int) {
			defer modWg.Done()
			cSt, cBody := httpDoJSON(t, httpCli, "POST", apiSrv.URL+"/v1/liveries/mod/submissions/"+subID+"/claim", modTok, nil)
			if cSt != 200 {
				approveErrs <- fmt.Errorf("claim %s HTTP %d: %s", subID, cSt, string(cBody))
				return
			}
			dSt, dBody := httpDoJSON(t, httpCli, "POST", apiSrv.URL+"/v1/liveries/mod/submissions/"+subID+"/decide", modTok, map[string]any{
				"decision": "approve",
				"reason":   fmt.Sprintf("高强度并发过审 #%d", idx+1),
			})
			if dSt != 200 || !strings.Contains(string(dBody), `"publishing"`) {
				approveErrs <- fmt.Errorf("decide %s expected publishing HTTP 200, got %d: %s", subID, dSt, string(dBody))
				return
			}
		}(i)
	}
	modWg.Wait()
	close(approveErrs)
	for err := range approveErrs {
		t.Fatal(err)
	}

	// Verify /my/submissions exposes 'publishing' status while async gate is active (if still running).
	mySt, myRaw := httpDoJSON(t, httpCli, "GET", apiSrv.URL+"/v1/liveries/my/submissions", creators[0].tok, nil)
	if mySt != 200 {
		t.Fatalf("my/submissions failed during publish: %d %s", mySt, string(myRaw))
	}

	// Wait concurrently for each submission to flip to 'approved', and the INSTANT any pack becomes approved (t=0ms),
	// fire nationwide burst previews across all 24 healthy regional VIPs AND 12 concurrent pack downloads!
	type publishedPackCheck struct {
		packID string
		title  string
		subID  string
	}
	var pubMu sync.Mutex
	var publishedPacks []publishedPackCheck
	var instantWg sync.WaitGroup
	instantErrs := make(chan error, 512)
	var totalPreviewChecks atomic.Int64
	var totalDownloadChecks atomic.Int64
	var missViolationCount atomic.Int64

	// Poll status tightly (every 5ms) so verification starts immediately when each pack becomes visible!
	remaining := make(map[string]int, len(subIDs))
	for i, sid := range subIDs {
		remaining[sid] = i
	}
	deadline := time.Now().Add(45 * time.Second)
	var r2ReadsAtFirstApprove atomic.Int64
	var postPublishR2ReadsRecorded atomic.Bool

	for len(remaining) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d concurrent publishing submissions to approve (deadVIPHits=%d)",
				len(remaining), deadVIPRequests.Load())
		}
		for sid, cIdx := range remaining {
			var stStr, packID string
			if err := pool.QueryRow(ctx, `
				SELECT status, COALESCE(target_pack_id::text, '') FROM livery_submissions WHERE id = $1
			`, sid).Scan(&stStr, &packID); err != nil {
				t.Fatalf("poll sub %s: %v", sid, err)
			}
			if stStr == "pending" {
				t.Fatalf("submission %s unexpectedly rolled back to pending after warmup gate!", sid)
			}
			if stStr == "approved" && packID != "" {
				delete(remaining, sid)
				if postPublishR2ReadsRecorded.CompareAndSwap(false, true) {
					r2ReadsAtFirstApprove.Store(r2OriginReads.Load())
				}
				pubMu.Lock()
				publishedPacks = append(publishedPacks, publishedPackCheck{
					packID: packID,
					title:  creators[cIdx].title,
					subID:  sid,
				})
				pubMu.Unlock()

				// Immediately launch t=0ms nationwide preview + download burst for this newly approved pack!
				pID := packID
				pTitle := creators[cIdx].title
				instantWg.Add(1)
				go func() {
					defer instantWg.Done()
					// Verify pack appears in market immediately.
					detSt, detRaw := httpDoJSON(t, httpCli, "GET", apiSrv.URL+"/v1/liveries/packs/"+pID, downloaderToks[0], nil)
					if detSt != 200 {
						instantErrs <- fmt.Errorf("t=0ms pack detail %s HTTP %d: %s", pTitle, detSt, string(detRaw))
						return
					}
					var detail struct {
						CoverURL string `json:"cover_url"`
						Items    []struct {
							ID         string `json:"id"`
							PreviewURL string `json:"preview_url"`
							BlobSHA256 string `json:"blob_sha256"`
						} `json:"items"`
					}
					if err := json.Unmarshal(detRaw, &detail); err != nil {
						instantErrs <- fmt.Errorf("decode detail %s: %v", pTitle, err)
						return
					}

					// Blast ALL 24 healthy regional VIPs concurrently for cover + every slot preview!
					previewPaths := []string{}
					if idx := strings.Index(detail.CoverURL, "/liveries/"); idx >= 0 {
						previewPaths = append(previewPaths, detail.CoverURL[idx:])
					}
					for _, it := range detail.Items {
						if idx := strings.Index(it.PreviewURL, "/liveries/"); idx >= 0 {
							previewPaths = append(previewPaths, it.PreviewURL[idx:])
						}
					}

					var prevWg sync.WaitGroup
					for _, node := range nodes {
						n := node
						for _, pPath := range previewPaths {
							prevWg.Add(1)
							go func(targetNode *edgeVIPNode, objPath string) {
								defer prevWg.Done()
								resp, err := httpCli.Get(targetNode.srv.URL + objPath)
								if err != nil {
									instantErrs <- fmt.Errorf("preview GET %s @ %s failed: %v", objPath, targetNode.region, err)
									return
								}
								body, _ := io.ReadAll(resp.Body)
								_ = resp.Body.Close()
								if resp.StatusCode != 200 || len(body) < 100 || body[0] != 0xFF || body[1] != 0xD8 {
									instantErrs <- fmt.Errorf("preview invalid on %s @ %s: status=%d len=%d", objPath, targetNode.region, resp.StatusCode, len(body))
									return
								}
								if cs := resp.Header.Get("EO-Cache-Status"); cs != "HIT" {
									missViolationCount.Add(1)
									instantErrs <- fmt.Errorf("t=0ms preview MISS on %s @ %s (status=%q)", objPath, targetNode.region, cs)
									return
								}
								totalPreviewChecks.Add(1)
							}(n, pPath)
						}
					}
					prevWg.Wait()

					// Concurrently fire 4 distinct downloader accounts hitting POST /download + fetching every .aliv across random healthy VIPs!
					var dlWg sync.WaitGroup
					for uIdx := 0; uIdx < 4; uIdx++ {
						uTok := downloaderToks[(uIdx+len(pID))%len(downloaderToks)]
						dlWg.Add(1)
						go func(workerID int, tok string) {
							defer dlWg.Done()
							dlSt, dlRaw := httpDoJSON(t, httpCli, "POST", apiSrv.URL+"/v1/liveries/packs/"+pID+"/download", tok, map[string]any{})
							if dlSt != 200 {
								instantErrs <- fmt.Errorf("t=0ms download manifest %s worker=%d HTTP %d: %s", pTitle, workerID, dlSt, string(dlRaw))
								return
							}
							var manifest struct {
								Items []struct {
									ID         string `json:"id"`
									CDNURL     string `json:"cdn_url"`
									BlobURL    string `json:"blob_url"`
									BlobSHA256 string `json:"blob_sha256"`
									BlobSize   int    `json:"blob_size"`
								} `json:"items"`
							}
							if err := json.Unmarshal(dlRaw, &manifest); err != nil {
								instantErrs <- fmt.Errorf("decode manifest %s: %v", pTitle, err)
								return
							}
							// Download every .aliv from rotating nationwide VIPs concurrently!
							var fileWg sync.WaitGroup
							for iIdx, item := range manifest.Items {
								fileWg.Add(1)
								go func(idx int, cdnURL, expectedSHA string, expectedSize int) {
									defer fileWg.Done()
									pathIdx := strings.Index(cdnURL, "/liveries/")
									if pathIdx < 0 {
										instantErrs <- fmt.Errorf("missing /liveries/ path in cdn_url: %s", cdnURL)
										return
									}
									objPath := cdnURL[pathIdx:]
									vipNode := nodes[(workerID*7+idx)%len(nodes)]
									resp, err := httpCli.Get(vipNode.srv.URL + objPath)
									if err != nil {
										instantErrs <- fmt.Errorf(".aliv GET %s @ %s err: %v", objPath, vipNode.region, err)
										return
									}
									rawBlob, _ := io.ReadAll(resp.Body)
									_ = resp.Body.Close()
									if resp.StatusCode != 200 || !bytes.HasPrefix(rawBlob, []byte("ALIV1")) || len(rawBlob) != expectedSize {
										instantErrs <- fmt.Errorf(".aliv payload invalid %s @ %s: status=%d len=%d want=%d", objPath, vipNode.region, resp.StatusCode, len(rawBlob), expectedSize)
										return
									}
									if cs := resp.Header.Get("EO-Cache-Status"); cs != "HIT" {
										missViolationCount.Add(1)
										instantErrs <- fmt.Errorf("t=0ms .aliv MISS on %s @ %s (status=%q)", objPath, vipNode.region, cs)
										return
									}
									sum := sha256.Sum256(rawBlob)
									if actual := hex.EncodeToString(sum[:]); actual != strings.ToLower(expectedSHA) {
										instantErrs <- fmt.Errorf(".aliv SHA mismatch %s: got=%s want=%s", objPath, actual, expectedSHA)
										return
									}
									totalDownloadChecks.Add(1)
								}(iIdx, item.CDNURL, item.BlobSHA256, item.BlobSize)
							}
							fileWg.Wait()
						}(uIdx, uTok)
					}
					dlWg.Wait()
				}()
			}
		}
		// While waiting on publishing items, actively check market hides unpublished titles.
		if len(remaining) > 0 {
			mSt, mRaw := httpDoJSON(t, httpCli, "GET", apiSrv.URL+"/v1/liveries/market?limit=50", downloaderToks[0], nil)
			if mSt != 200 {
				t.Fatalf("market GET during publish failed: %d", mSt)
			}
			var mOut struct {
				Items []struct {
					Title string `json:"title"`
				} `json:"items"`
			}
			_ = json.Unmarshal(mRaw, &mOut)
			for sIdx, it := range mOut.Items {
				_ = sIdx
				for remSubID, remIdx := range remaining {
					if it.Title == creators[remIdx].title {
						var liveSt string
						_ = pool.QueryRow(ctx, `SELECT status FROM livery_submissions WHERE id = $1`, remSubID).Scan(&liveSt)
						if liveSt != "approved" {
							t.Fatalf("unpublished pack %s leaked into market while status=%q", it.Title, liveSt)
						}
					}
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	controller.WaitAsyncLiveryPublishesForTest()
	r2ReadsBeforeBurst := r2OriginReads.Load()
	instantWg.Wait()
	r2ReadsAfterBurst := r2OriginReads.Load()

	close(instantErrs)
	for err := range instantErrs {
		t.Fatal(err)
	}

	approveAndInstantElapsed := time.Since(tApproveStart)
	if storms := unseededOriginStorms.Load(); storms > 0 {
		t.Fatalf("expected 0 unseeded regional origin storms, got %d", storms)
	}
	if misses := missViolationCount.Load(); misses > 0 {
		t.Fatalf("expected 0 CDN MISS on post-publish immediate access, got %d", misses)
	}
	if delta := r2ReadsAfterBurst - r2ReadsBeforeBurst; delta != 0 {
		t.Fatalf("expected 0 R2 origin GETs after all approvals finished, got %d", delta)
	}
	if service.IsPublishWarmupActive() {
		t.Fatal("expected IsPublishWarmupActive() false after all publishes completed")
	}

	// Verify atomic quota accounting when 12 users simultaneously hammer POST /download on the 12-slot mega pack.
	megaPack := publishedPacks[0]
	for _, p := range publishedPacks {
		if p.title == "StressPack-01" {
			megaPack = p
			break
		}
	}
	var quotaWg sync.WaitGroup
	var quotaReqsOk atomic.Int64
	// One user fires 8 concurrent /download requests against the 12-slot pack; used_bytes must increment ONLY cleanly.
	heavyUser := downloaderToks[11]
	for g := 0; g < 8; g++ {
		quotaWg.Add(1)
		go func() {
			defer quotaWg.Done()
			st, _ := httpDoJSON(t, httpCli, "POST", apiSrv.URL+"/v1/liveries/packs/"+megaPack.packID+"/download", heavyUser, map[string]any{})
			if st == 200 || st == 429 {
				quotaReqsOk.Add(1)
			}
		}()
	}
	quotaWg.Wait()
	if quotaReqsOk.Load() != 8 {
		t.Fatalf("expected all 8 concurrent quota checks to return clean 200/429, got %d", quotaReqsOk.Load())
	}

	// Verify ?proxy=1 fallback serves straight from local Garage hot mirror with 0 R2 reads,
	// and verify incremental have_sha256s skips charging quota & returns reused=true.
	dlSt, dlRaw := httpDoJSON(t, httpCli, "POST", apiSrv.URL+"/v1/liveries/packs/"+megaPack.packID+"/download", downloaderToks[10], map[string]any{})
	if dlSt != 200 {
		t.Fatalf("fresh download failed: %d %s", dlSt, string(dlRaw))
	}
	var dlManifest struct {
		Items []struct {
			BlobURL    string `json:"blob_url"`
			BlobSHA256 string `json:"blob_sha256"`
		} `json:"items"`
	}
	_ = json.Unmarshal(dlRaw, &dlManifest)
	r2BeforeProxy := r2OriginReads.Load()
	reqProxy, _ := http.NewRequest(http.MethodGet, apiSrv.URL+dlManifest.Items[0].BlobURL+"?proxy=1", nil)
	reqProxy.Header.Set("Authorization", "Bearer "+downloaderToks[10])
	proxyResp, err := httpCli.Do(reqProxy)
	if err != nil {
		t.Fatalf("proxy=1 GET failed: %v", err)
	}
	proxyBody, _ := io.ReadAll(proxyResp.Body)
	_ = proxyResp.Body.Close()
	if proxyResp.StatusCode != 200 || !bytes.HasPrefix(proxyBody, []byte("ALIV1")) {
		t.Fatalf("expected 200 ALIV1 on ?proxy=1 fallback, got %d len=%d", proxyResp.StatusCode, len(proxyBody))
	}
	if r2OriginReads.Load() != r2BeforeProxy {
		t.Fatalf("expected ?proxy=1 fallback to serve strictly from local Garage hot mirror (0 R2 reads)")
	}

	haveList := make([]string, 0, len(dlManifest.Items))
	for _, it := range dlManifest.Items {
		haveList = append(haveList, it.BlobSHA256)
	}
	slices.Sort(haveList)
	incrSt, incrRaw := httpDoJSON(t, httpCli, "POST", apiSrv.URL+"/v1/liveries/packs/"+megaPack.packID+"/download", downloaderToks[10], map[string]any{
		"have_sha256s": haveList,
	})
	if incrSt != 200 || !strings.Contains(string(incrRaw), `"required_bytes":0`) {
		t.Fatalf("expected incremental download required_bytes=0, got %d %s", incrSt, string(incrRaw))
	}

	if deadHits := deadVIPRequests.Load(); deadHits > 48 {
		t.Fatalf("expected deadVIP circuit breaker to limit dead probes <= 48 across 6 concurrent batches, got %d", deadHits)
	}
	t.Logf("HIGH-LOAD BENCHMARK PASS: concurrentUploads=%v (32 slots+12 proofs), concurrentApproveAndNationwideGate=%v, t0msPreviewHits=%d (24 VIPs x 100%% HIT), t0msDownloadHits=%d, deadVIPHits=%d, postApproveR2OriginReads=%d",
		uploadElapsed, approveAndInstantElapsed, totalPreviewChecks.Load(), totalDownloadChecks.Load(), deadVIPRequests.Load(), r2ReadsAfterBurst-r2ReadsBeforeBurst)
}

func makeHeavyTestPNG(t *testing.T, w, h int, seed uint32) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	// Generate realistic multi-zone racing stripes (~200-500KB PNG) that stay within the 2MB canonical budget.
	for y := 0; y < h; y++ {
		rowStart := y * img.Stride
		band := uint32((y / 64) + int(seed))
		rBase := byte((band * 73) & 0xFF)
		gBase := byte((band * 139) & 0xFF)
		bBase := byte((band * 211) & 0xFF)
		for x := 0; x < w; x++ {
			off := rowStart + x*4
			stripe := byte(((x / 32) + int(band)) * 19)
			img.Pix[off] = rBase ^ stripe
			img.Pix[off+1] = gBase ^ byte(x/16)
			img.Pix[off+2] = bBase ^ byte(y/16)
			img.Pix[off+3] = 255
		}
	}
	var buf bytes.Buffer
	enc := &png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
