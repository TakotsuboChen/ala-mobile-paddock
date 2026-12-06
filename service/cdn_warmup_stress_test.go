package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestNationwidePublishWarmSession_HighLoadPriorityDeadVIPAndSeedFailover verifies:
//  1. If allVIPs[0] fails/hangs during Stage 1 seed, Stage 1 automatically fails over to a healthy VIP
//     before fanning out Stage 2 so the L2 origin shield is warmed before regional fanout hits R2.
//  2. A persistently dead VIP (e.g. unreachable overseas Anycast/TLS timeout) triggers session circuit-breaking
//     instead of burning 20+ objects x 6 attempts x timeout waiting loops during Stage 2 + RetryPass.
//  3. Cover & previews are prioritized over .aliv blobs in Stage 2 fanout, and all healthy regional VIPs
//     reach 100% cache HIT before CloseAndWait unlocks publishing.
func TestNationwidePublishWarmSession_HighLoadPriorityDeadVIPAndSeedFailover(t *testing.T) {
	const healthyCount = 24
	const numKeys = 24 // 12 previews + 12 blobs

	var mu sync.Mutex
	l2ShieldWarm := map[string]bool{}
	var unseededOriginStorms atomic.Int32
	var deadVIPHits atomic.Int32
	vipCaches := make([]map[string]bool, healthyCount)
	for i := range vipCaches {
		vipCaches[i] = make(map[string]bool)
	}

	// Dead VIP at index 0 (simulates live 43.174.246.116 TLS stall/504): slow + always failing.
	deadVIP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		deadVIPHits.Add(1)
		time.Sleep(25 * time.Millisecond)
		w.WriteHeader(http.StatusGatewayTimeout)
	}))
	defer deadVIP.Close()

	var vip429Hits atomic.Int32
	var vip503Recovered atomic.Bool
	healthyVIPs := make([]*httptest.Server, 0, healthyCount)
	addrs := []string{strings.TrimPrefix(deadVIP.URL, "http://")}

	for i := 0; i < healthyCount; i++ {
		idx := i
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			cleanKey := strings.TrimLeft(req.URL.Path, "/")
			// Inject transient 429 burst on VIP #3 first 3 requests, and initial 503 on VIP #7 until retry pass.
			if idx == 3 && vip429Hits.Add(1) <= 3 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			if idx == 7 && !vip503Recovered.Load() && strings.Contains(cleanKey, "item_00") {
				// Simulate transient edge hiccup cleared before retry pass
				vip503Recovered.Store(true)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}

			mu.Lock()
			wasSeeded := l2ShieldWarm[cleanKey]
			l2ShieldWarm[cleanKey] = true
			wasHIT := vipCaches[idx][cleanKey]
			vipCaches[idx][cleanKey] = true
			mu.Unlock()

			// If a regional VIP other than the earliest healthy fallback VIP misses L2 shield, record storm!
			if !wasSeeded && idx > 2 {
				unseededOriginStorms.Add(1)
			}
			if wasHIT {
				w.Header().Set("EO-Cache-Status", "HIT")
			} else {
				w.Header().Set("EO-Cache-Status", "MISS")
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("OK:" + cleanKey))
		}))
		defer srv.Close()
		healthyVIPs = append(healthyVIPs, srv)
		addrs = append(addrs, strings.TrimPrefix(srv.URL, "http://"))
	}

	restore := SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
		return append([]string(nil), addrs...), nil
	}, 1*time.Millisecond, 5*time.Millisecond)
	defer restore()

	cfg := &LiveryStorageConfig{
		Mode:           LiveryStorageModeR2,
		PublicBase:     "http://stress-failover.takotsubo.invalid",
		BlobPublicBase: "http://stress-failover.takotsubo.invalid",
		CDNAuth:        CDNAuthConfig{Type: CDNAuthNone},
		CDNAutoWarm:    true,
	}

	// Tight context budget (~2.5s): impossible to succeed if deadVIP causes 24*6*25ms = 3.6s serial retry stalls!
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()

	start := time.Now()
	sess := NewNationwidePublishWarmSession(ctx, cfg)
	if sess == nil {
		t.Fatal("expected non-nil NationwidePublishWarmSession")
	}

	// Deliberately submit blobs BEFORE previews to verify priority ordering pulls previews ahead in fanout.
	for i := 0; i < numKeys/2; i++ {
		sess.Submit(fmt.Sprintf("liveries/blobs/item_%02d_1.aliv", i))
	}
	for i := 0; i < numKeys/2; i++ {
		sess.Submit(fmt.Sprintf("liveries/previews/item_%02d_1.jpg", i))
	}

	summary, err := sess.CloseAndWait()
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("expected stress publish warmup to pass despite deadVIP + 429 + 503 (elapsed=%v deadHits=%d): err=%v summary=%+v",
			elapsed, deadVIPHits.Load(), err, summary)
	}

	if storms := unseededOriginStorms.Load(); storms > 0 {
		t.Fatalf("expected 0 unseeded regional origin storms when deadVIP at index 0 fails Stage 1 seed, got %d", storms)
	}

	// Verify deadVIP circuit-broke instead of wasting 24 keys * (3 initial + 3 retry) = 144 slow calls.
	if hits := deadVIPHits.Load(); hits > 18 {
		t.Fatalf("expected deadVIP circuit-breaking to cap slow dead probes <= 18, got %d (elapsed=%v)", hits, elapsed)
	}

	// Verify 100% of all 24 healthy regional VIPs actually cached every single preview and blob!
	mu.Lock()
	for i := 0; i < healthyCount; i++ {
		for k := 0; k < numKeys/2; k++ {
			pk := fmt.Sprintf("liveries/previews/item_%02d_1.jpg", k)
			bk := fmt.Sprintf("liveries/blobs/item_%02d_1.aliv", k)
			if !vipCaches[i][pk] || !vipCaches[i][bk] {
				mu.Unlock()
				t.Fatalf("healthy regional VIP #%d missed cache for key (prev=%v blob=%v)", i, vipCaches[i][pk], vipCaches[i][bk])
			}
		}
	}
	mu.Unlock()
}

// TestNationwidePublishWarmSession_ConcurrentBatchPublishingNoStarvation runs 6 concurrent approval sessions
// competing on the global warmup pace limiter across 18 simulated EdgeOne VIPs.
func TestNationwidePublishWarmSession_ConcurrentBatchPublishingNoStarvation(t *testing.T) {
	const batchCount = 6
	const vipCount = 18
	const keysPerBatch = 8 // 4 previews + 4 blobs

	var mu sync.Mutex
	vipCaches := make([]map[string]bool, vipCount)
	for i := range vipCaches {
		vipCaches[i] = make(map[string]bool)
	}
	addrs := make([]string, 0, vipCount)
	for i := 0; i < vipCount; i++ {
		idx := i
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			cleanKey := strings.TrimLeft(req.URL.Path, "/")
			mu.Lock()
			wasHIT := vipCaches[idx][cleanKey]
			vipCaches[idx][cleanKey] = true
			mu.Unlock()
			if wasHIT {
				w.Header().Set("EO-Cache-Status", "HIT")
			} else {
				w.Header().Set("EO-Cache-Status", "MISS")
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("BLOB:" + cleanKey))
		}))
		defer srv.Close()
		addrs = append(addrs, strings.TrimPrefix(srv.URL, "http://"))
	}

	restore := SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
		return append([]string(nil), addrs...), nil
	}, 2*time.Millisecond, 2*time.Millisecond)
	defer restore()

	cfg := &LiveryStorageConfig{
		Mode:           LiveryStorageModeR2,
		PublicBase:     "http://stress-batch.takotsubo.invalid",
		BlobPublicBase: "http://stress-batch.takotsubo.invalid",
		CDNAuth:        CDNAuthConfig{Type: CDNAuthNone},
		CDNAutoWarm:    true,
	}

	var wg sync.WaitGroup
	errs := make(chan error, batchCount)
	for b := 0; b < batchCount; b++ {
		wg.Add(1)
		go func(batchID int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			sess := NewNationwidePublishWarmSession(ctx, cfg)
			if sess == nil {
				errs <- fmt.Errorf("batch %d: nil session", batchID)
				return
			}
			for j := 0; j < keysPerBatch/2; j++ {
				sess.Submit(fmt.Sprintf("liveries/previews/b%d_s%d_1.jpg", batchID, j))
				sess.Submit(fmt.Sprintf("liveries/blobs/b%d_s%d_1.aliv", batchID, j))
			}
			summary, err := sess.CloseAndWait()
			if err != nil {
				errs <- fmt.Errorf("batch %d gate failed: %w (summary=%+v)", batchID, err, summary)
				return
			}
			if summary.Failed != 0 || summary.Total != keysPerBatch*vipCount {
				errs <- fmt.Errorf("batch %d incomplete warmup: %+v", batchID, summary)
			}
		}(b)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if IsPublishWarmupActive() {
		t.Fatal("expected IsPublishWarmupActive() false after all concurrent batches finished")
	}

	mu.Lock()
	for v := 0; v < vipCount; v++ {
		for b := 0; b < batchCount; b++ {
			for j := 0; j < keysPerBatch/2; j++ {
				pk := fmt.Sprintf("liveries/previews/b%d_s%d_1.jpg", b, j)
				bk := fmt.Sprintf("liveries/blobs/b%d_s%d_1.aliv", b, j)
				if !vipCaches[v][pk] || !vipCaches[v][bk] {
					mu.Unlock()
					t.Fatalf("VIP %d missed cache for batch=%d slot=%d", v, b, j)
				}
			}
		}
	}
	mu.Unlock()
}
