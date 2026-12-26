package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
)

func TestClassifyTieredBlobs_TopPopularityAndRecentWindow(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, common.BeijingTZ)
	oldTime := now.Add(-10 * 24 * time.Hour)
	recentTime := now.Add(-12 * time.Hour)

	rows := []tieredBlobRow{
		{PackID: "p1", BlobKey: "liveries/blobs/p1_a.aliv", Size: 100, DownloadCount: 150, PackUpdatedAt: oldTime, ItemUpdatedAt: oldTime},
		{PackID: "p1", BlobKey: "liveries/blobs/p1_b.aliv", Size: 200, DownloadCount: 150, PackUpdatedAt: oldTime, ItemUpdatedAt: oldTime},
		{PackID: "p2", BlobKey: "liveries/blobs/p2_a.aliv", Size: 300, DownloadCount: 50, PackUpdatedAt: oldTime, ItemUpdatedAt: oldTime},
		// p3 is outside top 2 by downloads, but updated 12h ago -> MUST stay in Hot!
		{PackID: "p3", BlobKey: "liveries/blobs/p3_new.aliv", Size: 400, DownloadCount: 1, PackUpdatedAt: recentTime, ItemUpdatedAt: recentTime},
		// p4 is old & low downloads -> Tail
		{PackID: "p4", BlobKey: "liveries/blobs/p4_old.aliv", Size: 500, DownloadCount: 2, PackUpdatedAt: oldTime, ItemUpdatedAt: oldTime},
		// Duplicate blob key should be deduplicated
		{PackID: "p4", BlobKey: "liveries/blobs/p4_old.aliv", Size: 500, DownloadCount: 2, PackUpdatedAt: oldTime, ItemUpdatedAt: oldTime},
	}

	hot, tail, all, sizes := classifyTieredBlobs(rows, now, 2, 72*time.Hour)
	if len(all) != 5 || len(sizes) != 5 {
		t.Fatalf("expected 5 deduplicated blobs, got all=%v sizes=%v", all, sizes)
	}
	wantHot := []string{
		"liveries/blobs/p1_a.aliv",
		"liveries/blobs/p1_b.aliv",
		"liveries/blobs/p2_a.aliv",
		"liveries/blobs/p3_new.aliv",
	}
	wantTail := []string{"liveries/blobs/p4_old.aliv"}
	if strings.Join(hot, ",") != strings.Join(wantHot, ",") {
		t.Fatalf("hot=%v want=%v", hot, wantHot)
	}
	if strings.Join(tail, ",") != strings.Join(wantTail, ",") {
		t.Fatalf("tail=%v want=%v", tail, wantTail)
	}
}

func TestIsKeepWarmQuietHoursBeijing(t *testing.T) {
	cases := []struct {
		hour int
		want bool
	}{
		{0, false},  // 00:xx active (11-15% downloads)
		{1, false},  // 01:xx active
		{2, false},  // 02:xx active
		{3, true},   // 03:xx dead-zone
		{4, true},   // 04:xx dead-zone
		{6, true},   // 06:xx dead-zone
		{7, false},  // 07:xx wake-up
		{22, false}, // 22:xx peak
	}
	for _, tc := range cases {
		ts := time.Date(2026, 12, 26, tc.hour, 15, 0, 0, common.BeijingTZ)
		if got := isKeepWarmQuietHoursBeijing(ts); got != tc.want {
			t.Fatalf("hour=%02d CST: got=%v want=%v", tc.hour, got, tc.want)
		}
	}
}

func TestPickDueVIPsLRU_DynamicVIPResizingAndStaggeredSeed(t *testing.T) {
	baseVIPs := []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4", "10.0.0.5", "10.0.0.6"}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, common.BeijingTZ)
	lastHot := make(map[string]time.Time)
	lastTail := make(map[string]time.Time)

	// Mark 10.0.0.4 unhealthy at boot so it stays immediately due, while the other 5 stagger smoothly.
	seedInitialStaggeredWarmTimes(baseVIPs, map[string]bool{"10.0.0.4": true}, now, 8*time.Hour, 16*time.Hour, lastHot, lastTail)
	if _, exists := lastHot["10.0.0.4"]; exists {
		t.Fatalf("unhealthy VIP should not receive staggered healthy timestamp")
	}
	if len(lastHot) != 5 || len(lastTail) != 5 {
		t.Fatalf("expected 5 staggered healthy VIPs, got hot=%d tail=%d", len(lastHot), len(lastTail))
	}

	// Unhealthy VIP must be picked first immediately.
	picked0 := pickDueVIPsLRU(baseVIPs, lastHot, now, 8*time.Hour, 1, nil)
	if len(picked0) != 1 || picked0[0] != "10.0.0.4" {
		t.Fatalf("expected unhealthy 10.0.0.4 picked first, got %v", picked0)
	}
	lastHot["10.0.0.4"] = now

	// Simulate dynamic VIP insertion ("10.0.0.0") & removal across 8h: every stable VIP must be refreshed once
	// with zero accidental double-refresh within 8h.
	warmCounts := make(map[string]int)
	for step := 1; step <= 24; step++ {
		ts := now.Add(time.Duration(step) * 20 * time.Minute)
		curVIPs := append([]string(nil), baseVIPs...)
		if step%3 == 0 {
			curVIPs = append([]string{"10.0.0.0"}, curVIPs...) // front insertion used to shift slice batches
		}
		if step%5 == 0 {
			curVIPs = curVIPs[:len(curVIPs)-1] // transient dropout
		}
		due := pickDueVIPsLRU(curVIPs, lastHot, ts, 8*time.Hour, 1, nil)
		for _, v := range due {
			if prev, ok := lastHot[v]; ok && ts.Sub(prev) < 8*time.Hour {
				t.Fatalf("VIP %s refreshed too early: delta=%v", v, ts.Sub(prev))
			}
			lastHot[v] = ts
			warmCounts[v]++
		}
	}
	for _, v := range baseVIPs {
		if v == "10.0.0.4" {
			continue // refreshed at t=0, next due at t=8h
		}
		if warmCounts[v] != 1 {
			t.Fatalf("expected stable VIP %s refreshed exactly once over 8h despite list churn, got %d (counts=%v)", v, warmCounts[v], warmCounts)
		}
	}

	// Verify preferExclude avoids picking the same VIP when another due VIP exists.
	exMap := map[string]time.Time{}
	dueTail := pickDueVIPsLRU([]string{"10.0.0.1", "10.0.0.2"}, exMap, now, 16*time.Hour, 1, map[string]bool{"10.0.0.1": true})
	if len(dueTail) != 1 || dueTail[0] != "10.0.0.2" {
		t.Fatalf("expected preferExclude to steer tail refresh to 10.0.0.2, got %v", dueTail)
	}
}

func TestHeadCanaryZeroBytesAndScopedHotRescue(t *testing.T) {
	cat := tieredKeepWarmCatalog{
		Previews:  []string{"liveries/previews/p1.jpg", "liveries/previews/p2.jpg"},
		HotBlobs:  []string{"liveries/blobs/hot1.aliv", "liveries/blobs/hot2.aliv"},
		TailBlobs: []string{"liveries/blobs/tail1.aliv", "liveries/blobs/tail2.aliv"},
		AllBlobs:  []string{"liveries/blobs/hot1.aliv", "liveries/blobs/hot2.aliv", "liveries/blobs/tail1.aliv", "liveries/blobs/tail2.aliv"},
		BlobSizes: map[string]int64{"liveries/blobs/hot1.aliv": 16, "liveries/blobs/hot2.aliv": 16, "liveries/blobs/tail1.aliv": 16, "liveries/blobs/tail2.aliv": 16},
	}

	// Warm VIP with valid Age + slow response jitter: must receive ONLY HEAD requests (0 GET, 0 bytes, NO rescue).
	var warmHeadCnt, warmGetCnt atomic.Int32
	warmSlowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodHead {
			warmHeadCnt.Add(1)
			time.Sleep(15 * time.Millisecond)
			w.Header().Set("EO-Cache-Status", "HIT")
			w.Header().Set("Age", "7200")
			w.Header().Set("Content-Length", "1048576")
			w.WriteHeader(http.StatusOK)
			return
		}
		warmGetCnt.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("unexpected_get"))
	}))
	defer warmSlowSrv.Close()

	// L1-cold VIP: HEAD returns HIT WITHOUT Age -> must trigger GET rescue ONLY for previews + HotBlobs (never TailBlobs).
	var coldHeadCnt, coldGetCnt, coldTailGetCnt atomic.Int32
	coldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodHead {
			coldHeadCnt.Add(1)
			w.Header().Set("EO-Cache-Status", "HIT") // missing Age -> L1ColdHIT
			w.Header().Set("Content-Length", "1048576")
			w.WriteHeader(http.StatusOK)
			return
		}
		coldGetCnt.Add(1)
		if strings.Contains(req.URL.Path, "tail") {
			coldTailGetCnt.Add(1)
		}
		w.Header().Set("EO-Cache-Status", "HIT")
		w.Header().Set("Age", "10")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("0123456789abcdef"))
	}))
	defer coldSrv.Close()

	warmVIP := strings.TrimPrefix(warmSlowSrv.URL, "http://")
	coldVIP := strings.TrimPrefix(coldSrv.URL, "http://")
	restore := SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
		return []string{warmVIP, coldVIP}, nil
	}, 1*time.Millisecond, 1*time.Millisecond)
	defer restore()

	cfg := &LiveryStorageConfig{
		Mode:           LiveryStorageModeR2,
		PublicBase:     "http://head-canary-test.takotsubo.invalid",
		BlobPublicBase: "http://head-canary-test.takotsubo.invalid",
		CDNAutoWarm:    true,
	}
	vips := map[string][]string{cfg.PublicBase: {warmVIP, coldVIP}}
	lastRescue := make(map[string]time.Time)
	lastHotWarm := make(map[string]time.Time)
	cursor := 0
	now := time.Now()

	summary, err := runHeadCanaryAndHotRescueOnVIPMap(context.Background(), cfg, cat, vips, &cursor, lastRescue, lastHotWarm, now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if warmHeadCnt.Load() == 0 || warmGetCnt.Load() != 0 {
		t.Fatalf("warm VIP should only receive 0-byte HEAD probes: head=%d get=%d", warmHeadCnt.Load(), warmGetCnt.Load())
	}
	if coldHeadCnt.Load() == 0 || coldGetCnt.Load() != int32(len(cat.Previews)+len(cat.HotBlobs)) {
		t.Fatalf("cold VIP should receive HEAD then scoped Hot GET rescue (%d keys): head=%d get=%d",
			len(cat.Previews)+len(cat.HotBlobs), coldHeadCnt.Load(), coldGetCnt.Load())
	}
	if coldTailGetCnt.Load() != 0 {
		t.Fatalf("Hot rescue must never pull TailBlobs, got %d", coldTailGetCnt.Load())
	}
	if len(summary.RescuedAnchors) != 1 || summary.RescuedAnchors[0] != coldVIP {
		t.Fatalf("expected only coldVIP rescued, got %v", summary.RescuedAnchors)
	}
	if _, updated := lastHotWarm[coldVIP]; !updated {
		t.Fatalf("rescued VIP should update lastHotWarm so scheduled LRU rotation does not re-warm it immediately")
	}

	// Within 60m cooldown, a second HEAD canary must NOT rescue coldVIP again.
	summary2, err2 := runHeadCanaryAndHotRescueOnVIPMap(context.Background(), cfg, cat, vips, &cursor, lastRescue, lastHotWarm, now.Add(45*time.Minute))
	if err2 != nil {
		t.Fatalf("unexpected cooldown error: %v", err2)
	}
	if len(summary2.RescuedAnchors) != 0 {
		t.Fatalf("expected 60m cooldown to suppress rescue at +45m, got %v", summary2.RescuedAnchors)
	}
}

func TestBgCircuitBreakSkippedDeadAnd429BackoffAndCooldown(t *testing.T) {
	// VIP A: always returns 503 -> should circuit-break after 5 strikes, mark dead in 6h cooldown,
	// and count remaining keys in SkippedDead (NOT Failed).
	var deadHits atomic.Int32
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		deadHits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer deadSrv.Close()

	// VIP B: always returns 429 -> should back off after 8 strikes in this run, count remaining in SkippedDead,
	// and NOT enter the 6h dead-VIP blacklist.
	var rlHits atomic.Int32
	rlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		rlHits.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer rlSrv.Close()

	deadVIP := strings.TrimPrefix(deadSrv.URL, "http://")
	rlVIP := strings.TrimPrefix(rlSrv.URL, "http://")
	restore := SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
		return []string{deadVIP, rlVIP}, nil
	}, 1*time.Millisecond, 1*time.Millisecond)
	defer restore()

	cfg := &LiveryStorageConfig{
		Mode:           LiveryStorageModeR2,
		PublicBase:     "http://cb-test.takotsubo.invalid",
		BlobPublicBase: "http://cb-test.takotsubo.invalid",
		CDNAutoWarm:    true,
	}
	keys := make([]string, 0, 25)
	for i := 0; i < 25; i++ {
		keys = append(keys, fmt.Sprintf("liveries/previews/k%02d.jpg", i))
	}

	summary, err := runBgFullGetWarmupOnVIPs(context.Background(), cfg, keys, map[string][]string{cfg.PublicBase: {deadVIP, rlVIP}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if summary.SkippedDead == 0 {
		t.Fatalf("expected circuit-broken remainder tracked in SkippedDead, got %+v", summary)
	}
	if summary.Failed >= summary.Total {
		t.Fatalf("expected Failed < Total after circuit breaking, got failed=%d skipped=%d total=%d",
			summary.Failed, summary.SkippedDead, summary.Total)
	}
	if !isBgVIPCoolingDead(deadVIP, time.Now()) {
		t.Fatalf("expected 503 deadVIP to enter 6h cooldown")
	}
	if isBgVIPCoolingDead(rlVIP, time.Now()) {
		t.Fatalf("429 rate-limited VIP must NOT be put into 6h dead blacklist")
	}

	filtered, skipped := filterCoolingDeadVIPs(map[string][]string{cfg.PublicBase: {deadVIP, rlVIP}}, time.Now())
	if len(skipped) != 1 || skipped[0] != deadVIP {
		t.Fatalf("expected deadVIP filtered out, got skipped=%v filtered=%v", skipped, filtered)
	}
	if len(filtered[cfg.PublicBase]) != 1 || filtered[cfg.PublicBase][0] != rlVIP {
		t.Fatalf("expected rlVIP retained after filtering, got %v", filtered)
	}
}
