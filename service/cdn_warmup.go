package service

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	warmupMaxWorkers            = 6
	warmupBgMaxWorkers          = 3
	warmupPublishWorkers        = 10
	warmupPublishSeedSem        = 8
	warmupRequestBodyLimit      = 16 * 1024 * 1024
	warmupVIPCacheTTL           = 45 * time.Minute
	warmupKeepAliveInterval     = 2 * time.Hour
	warmupCanaryInterval        = 15 * time.Minute
	warmupScheduleInterval      = 20 * time.Minute
	warmupScheduleJitterMax     = 90 * time.Second
	warmupCoreFullInterval      = 6 * time.Hour
	warmupFullBatchInterval     = 1 * time.Hour
	warmupFullBatchDivisor      = 4
	warmupHotRefreshInterval    = 8 * time.Hour
	warmupTailRefreshInterval   = 16 * time.Hour
	warmupHotPackTopN           = 15
	warmupHotRecentWindow       = 72 * time.Hour
	warmupQuietStartHourCST     = 3
	warmupQuietEndHourCST       = 7
	warmupCoreVIPCount          = 6
	warmupCanaryPerKind         = 2
	warmupCanaryAllVIPPerKind   = 1
	warmupCanarySlowTTFB        = 1200 * time.Millisecond
	warmupCanarySlowMinHits     = 2
	warmupFastMissThreshold     = 450 * time.Millisecond
	warmupRescueCooldown        = 60 * time.Minute
	warmupMaxRescueVIPsPerTick  = 3
	warmupDeadVIPCooldown       = 6 * time.Hour
	warmupRescueStrikeThreshold = 5
	warmup429StrikeThreshold    = 8
	warmupCoreFullMaxBytes      = int64(2) * 1024 * 1024 * 1024
	warmupAllFullMaxBytes       = int64(8) * 1024 * 1024 * 1024
	warmupBlobKeepWarmMax       = 0 // 0 = no hard cap; large libraries rotate cleanly via byte-budget cursor
	warmupBootDelay             = 8 * time.Second
)

var (
	warmupPaceCfgMu        sync.Mutex
	warmupPacingInterval   = 80 * time.Millisecond
	warmupBgPacingInterval = 380 * time.Millisecond
	warmupRetry429Delay    = 2 * time.Second
	ecsResolveURLOverride  func(ctx context.Context, host string) ([]string, error)

	globalWarmPaceMu     sync.Mutex
	globalWarmNextSlot   time.Time
	bgWarmPaceMu         sync.Mutex
	bgWarmNextSlot       time.Time
	activePublishWarmups atomic.Int64

	deadBgVIPMu       sync.Mutex
	deadBgVIPCooldown = make(map[string]time.Time)

	ecsDiscoveryHTTPClient = &http.Client{
		Timeout: 4 * time.Second,
		Transport: &http.Transport{
			Proxy:               nil,
			MaxIdleConns:        32,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     30 * time.Second,
		},
	}

	cdnVIPCacheMu sync.Mutex
	cdnVIPCache   = make(map[string]cachedHostVIPs)
)

// IsPublishWarmupActive reports whether an approval publish warmup gate is currently running.
func IsPublishWarmupActive() bool {
	return activePublishWarmups.Load() > 0
}

// ActivePublishWarmupCount returns the number of concurrent approval publish warmup gates currently active.
func ActivePublishWarmupCount() int64 {
	return activePublishWarmups.Load()
}

func getWarmupPacingInterval() time.Duration {
	warmupPaceCfgMu.Lock()
	d := warmupPacingInterval
	warmupPaceCfgMu.Unlock()
	if d <= 0 {
		return time.Millisecond
	}
	return d
}

func getBgWarmupPacingInterval() time.Duration {
	warmupPaceCfgMu.Lock()
	d := warmupBgPacingInterval
	warmupPaceCfgMu.Unlock()
	if d <= 0 {
		return time.Millisecond
	}
	return d
}

func getWarmupRetryDelay() time.Duration {
	warmupPaceCfgMu.Lock()
	d := warmupRetry429Delay
	warmupPaceCfgMu.Unlock()
	if d <= 0 {
		return time.Millisecond
	}
	return d
}

func resetGlobalWarmupPace() {
	globalWarmPaceMu.Lock()
	globalWarmNextSlot = time.Time{}
	globalWarmPaceMu.Unlock()
	bgWarmPaceMu.Lock()
	bgWarmNextSlot = time.Time{}
	bgWarmPaceMu.Unlock()
}

// waitGlobalWarmupPace paces foreground publish/manual EdgeOne warmup requests (~12.5 req/s = 125 req/10s)
// so concurrent publish gates and retries stay safely below EdgeOne's 150req/10s limit.
func waitGlobalWarmupPace(ctx context.Context) error {
	return waitPacedSlot(ctx, &globalWarmPaceMu, &globalWarmNextSlot, getWarmupPacingInterval())
}

// waitBgWarmupPace smoothly paces background keep-warm sweeps (~2.6 req/s, ~6-10 Mbps) so routine
// L1 maintenance never produces sharp hourly bandwidth spikes or trips EdgeOne adaptive CC limits.
func waitBgWarmupPace(ctx context.Context) error {
	return waitPacedSlot(ctx, &bgWarmPaceMu, &bgWarmNextSlot, getBgWarmupPacingInterval())
}

func waitPacedSlot(ctx context.Context, mu *sync.Mutex, nextSlot *time.Time, interval time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	mu.Lock()
	now := time.Now()
	slot := *nextSlot
	if slot.Before(now) {
		slot = now
	}
	*nextSlot = slot.Add(interval)
	mu.Unlock()

	wait := time.Until(slot)
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func markBgVIPDead(vip string, now time.Time) {
	clean := strings.TrimSpace(vip)
	if clean == "" {
		return
	}
	deadBgVIPMu.Lock()
	deadBgVIPCooldown[clean] = now.Add(warmupDeadVIPCooldown)
	deadBgVIPMu.Unlock()
}

func isBgVIPCoolingDead(vip string, now time.Time) bool {
	clean := strings.TrimSpace(vip)
	if clean == "" {
		return false
	}
	deadBgVIPMu.Lock()
	until, ok := deadBgVIPCooldown[clean]
	if ok && !now.Before(until) {
		delete(deadBgVIPCooldown, clean)
		ok = false
	}
	deadBgVIPMu.Unlock()
	return ok
}

func filterCoolingDeadVIPs(vipsByBase map[string][]string, now time.Time) (map[string][]string, []string) {
	out := make(map[string][]string, len(vipsByBase))
	skippedSet := make(map[string]struct{})
	for base, list := range vipsByBase {
		kept := make([]string, 0, len(list))
		for _, v := range list {
			if isBgVIPCoolingDead(v, now) {
				skippedSet[v] = struct{}{}
				continue
			}
			kept = append(kept, v)
		}
		// Never starve a base if every discovered VIP happens to be cooling down.
		if len(kept) == 0 && len(list) > 0 {
			kept = append(kept, list...)
		}
		if len(kept) > 0 {
			out[base] = kept
		}
	}
	skipped := make([]string, 0, len(skippedSet))
	for v := range skippedSet {
		skipped = append(skipped, v)
	}
	slices.Sort(skipped)
	return out, skipped
}

type cachedHostVIPs struct {
	vips         []string
	hitCounts    map[string]int
	ispCounts    map[string]map[string]int
	regionCounts map[string]map[string]map[string]int // vip -> isp -> region -> count
	expiresAt    time.Time
}

var ecsSubnetRegions = map[string]string{
	"106.38.1.1/24": "NORTH", "123.125.114.1/24": "NORTH", "221.130.33.1/24": "NORTH", "111.13.1.1/24": "NORTH", "166.111.4.1/24": "NORTH",
	"117.121.1.1/24": "NORTH", "125.39.1.1/24": "NORTH", "211.137.160.1/24": "NORTH",
	"121.28.1.1/24": "NORTH", "110.249.1.1/24": "NORTH", "211.138.1.1/24": "NORTH",
	"183.184.1.1/24": "NORTH", "221.204.1.1/24": "NORTH", "211.138.106.1/24": "NORTH",
	"1.180.1.1/24": "NORTH", "110.16.1.1/24": "NORTH", "211.138.90.1/24": "NORTH",
	"119.112.1.1/24": "NORTH", "113.224.1.1/24": "NORTH", "211.137.32.1/24": "NORTH",
	"59.72.1.1/24": "NORTH", "122.138.1.1/24": "NORTH", "211.137.192.1/24": "NORTH",
	"219.147.1.1/24": "NORTH", "112.100.1.1/24": "NORTH", "211.137.240.1/24": "NORTH",
	"101.80.1.1/24": "EAST", "112.64.1.1/24": "EAST", "117.131.1.1/24": "EAST",
	"58.213.1.1/24": "EAST", "153.3.1.1/24": "EAST", "221.178.1.1/24": "EAST",
	"60.191.1.1/24": "EAST", "101.68.1.1/24": "EAST", "211.138.120.1/24": "EAST",
	"61.190.1.1/24": "EAST", "112.26.1.1/24": "EAST", "211.138.180.1/24": "EAST",
	"110.84.1.1/24": "EAST", "112.111.1.1/24": "EAST", "211.143.140.1/24": "EAST",
	"59.52.1.1/24": "EAST", "58.17.1.1/24": "EAST", "211.141.90.1/24": "EAST",
	"119.167.1.1/24": "EAST", "123.129.1.1/24": "EAST", "112.53.1.1/24": "EAST",
	"61.163.1.1/24": "SOUTH", "123.52.1.1/24": "SOUTH", "211.138.24.1/24": "SOUTH",
	"59.175.1.1/24": "SOUTH", "113.57.1.1/24": "SOUTH", "211.137.58.1/24": "SOUTH",
	"113.240.66.1/24": "SOUTH", "58.20.1.1/24": "SOUTH", "111.8.1.1/24": "SOUTH",
	"14.18.1.1/24": "SOUTH", "112.90.1.1/24": "SOUTH", "120.196.165.1/24": "SOUTH",
	"113.116.1.1/24": "SOUTH", "210.21.196.1/24": "SOUTH",
	"116.10.1.1/24": "SOUTH", "113.15.1.1/24": "SOUTH", "211.138.245.1/24": "SOUTH",
	"124.225.1.1/24": "SOUTH", "221.176.120.1/24": "SOUTH",
	"113.250.1.1/24": "WEST", "113.204.1.1/24": "WEST", "211.139.20.1/24": "WEST",
	"182.148.1.1/24": "WEST", "119.6.1.1/24": "WEST", "218.200.1.1/24": "WEST",
	"58.16.1.1/24": "WEST", "211.139.0.1/24": "WEST",
	"116.52.1.1/24": "WEST", "211.139.29.1/24": "WEST",
	"113.140.1.1/24": "WEST", "124.115.1.1/24": "WEST", "211.137.130.1/24": "WEST",
	"61.178.1.1/24": "WEST", "125.74.1.1/24": "WEST",
	"124.117.200.1/24": "WEST", "218.202.152.1/24": "WEST",
	"222.164.1.1/24": "WEST", "125.72.1.1/24": "WEST", "219.243.200.1/24": "WEST",
	"114.114.114.114/24": "OTHER", "120.236.1.1/24": "SOUTH",
	"183.60.1.1/24": "SOUTH", "180.168.1.1/24": "EAST", "114.242.1.1/24": "NORTH",
	"180.101.1.1/24": "EAST", "223.95.1.1/24": "EAST",
}

var ecsSubnetISPs = map[string]string{
	"106.38.1.1/24": "CT", "123.125.114.1/24": "CU", "221.130.33.1/24": "CM", "111.13.1.1/24": "CM", "166.111.4.1/24": "OTHER",
	"117.121.1.1/24": "CT", "125.39.1.1/24": "CU", "211.137.160.1/24": "CM",
	"121.28.1.1/24": "CT", "110.249.1.1/24": "CU", "211.138.1.1/24": "CM",
	"183.184.1.1/24": "CT", "221.204.1.1/24": "CU", "211.138.106.1/24": "CM",
	"1.180.1.1/24": "CT", "110.16.1.1/24": "CU", "211.138.90.1/24": "CM",
	"119.112.1.1/24": "CT", "113.224.1.1/24": "CU", "211.137.32.1/24": "CM",
	"59.72.1.1/24": "OTHER", "122.138.1.1/24": "CU", "211.137.192.1/24": "CM",
	"219.147.1.1/24": "CT", "112.100.1.1/24": "CU", "211.137.240.1/24": "CM",
	"101.80.1.1/24": "CT", "112.64.1.1/24": "CU", "117.131.1.1/24": "CM",
	"58.213.1.1/24": "CT", "153.3.1.1/24": "CU", "221.178.1.1/24": "CM",
	"60.191.1.1/24": "CT", "101.68.1.1/24": "CU", "211.138.120.1/24": "CM",
	"61.190.1.1/24": "CT", "112.26.1.1/24": "CU", "211.138.180.1/24": "CM",
	"110.84.1.1/24": "CT", "112.111.1.1/24": "CU", "211.143.140.1/24": "CM",
	"59.52.1.1/24": "CT", "58.17.1.1/24": "CU", "211.141.90.1/24": "CM",
	"119.167.1.1/24": "CT", "123.129.1.1/24": "CU", "112.53.1.1/24": "CM",
	"61.163.1.1/24": "CT", "123.52.1.1/24": "CU", "211.138.24.1/24": "CM",
	"59.175.1.1/24": "CT", "113.57.1.1/24": "CU", "211.137.58.1/24": "CM",
	"113.240.66.1/24": "CT", "58.20.1.1/24": "CU", "111.8.1.1/24": "CM",
	"14.18.1.1/24": "CT", "112.90.1.1/24": "CU", "120.196.165.1/24": "CM",
	"113.116.1.1/24": "CT", "210.21.196.1/24": "CU",
	"116.10.1.1/24": "CT", "113.15.1.1/24": "CU", "211.138.245.1/24": "CM",
	"124.225.1.1/24": "CT", "221.176.120.1/24": "CM",
	"113.250.1.1/24": "CT", "113.204.1.1/24": "CU", "211.139.20.1/24": "CM",
	"182.148.1.1/24": "CT", "119.6.1.1/24": "CU", "218.200.1.1/24": "CM",
	"58.16.1.1/24": "CT", "211.139.0.1/24": "CM",
	"116.52.1.1/24": "CT", "211.139.29.1/24": "CM",
	"113.140.1.1/24": "CT", "124.115.1.1/24": "CU", "211.137.130.1/24": "CM",
	"61.178.1.1/24": "CT", "125.74.1.1/24": "CU",
	"124.117.200.1/24": "CT", "218.202.152.1/24": "CM",
	"222.164.1.1/24": "CT", "125.72.1.1/24": "CT", "219.243.200.1/24": "CT",
	"114.114.114.114/24": "OTHER", "120.236.1.1/24": "CM",
	"183.60.1.1/24": "CT", "180.168.1.1/24": "CT", "114.242.1.1/24": "CT",
	"180.101.1.1/24": "CT", "223.95.1.1/24": "CM",
}

// Representative China mainland telecom/unicom/mobile/EDU/CBN /24 subnets for AliDNS + DNSPod ECS edge VIP discovery.
var chinaECSSubnets = []string{
	"106.38.1.1/24",    // BJ-CT
	"123.125.114.1/24", // BJ-CU
	"221.130.33.1/24",  // BJ-CM
	"111.13.1.1/24",    // BJ-CM2
	"166.111.4.1/24",   // BJ-EDU
	"117.121.1.1/24",   // TJ-CT
	"125.39.1.1/24",    // TJ-CU
	"211.137.160.1/24", // TJ-CM
	"121.28.1.1/24",    // HE-CT
	"110.249.1.1/24",   // HE-CU
	"211.138.1.1/24",   // HE-CM
	"183.184.1.1/24",   // SX-CT
	"221.204.1.1/24",   // SX-CU
	"211.138.106.1/24", // SX-CM
	"1.180.1.1/24",     // NM-CT
	"110.16.1.1/24",    // NM-CU
	"211.138.90.1/24",  // NM-CM
	"119.112.1.1/24",   // LN-CT
	"113.224.1.1/24",   // LN-CU
	"211.137.32.1/24",  // LN-CM
	"59.72.1.1/24",     // JL-EDU
	"122.138.1.1/24",   // JL-CU
	"211.137.192.1/24", // JL-CM
	"219.147.1.1/24",   // HL-CT
	"112.100.1.1/24",   // HL-CU
	"211.137.240.1/24", // HL-CM
	"101.80.1.1/24",    // SH-CT
	"112.64.1.1/24",    // SH-CU
	"117.131.1.1/24",   // SH-CM
	"58.213.1.1/24",    // JS-CT
	"153.3.1.1/24",     // JS-CU
	"221.178.1.1/24",   // JS-CM
	"60.191.1.1/24",    // ZJ-CT
	"101.68.1.1/24",    // ZJ-CU
	"211.138.120.1/24", // ZJ-CM
	"61.190.1.1/24",    // AH-CT
	"112.26.1.1/24",    // AH-CU
	"211.138.180.1/24", // AH-CM
	"110.84.1.1/24",    // FJ-CT
	"112.111.1.1/24",   // FJ-CU
	"211.143.140.1/24", // FJ-CM
	"59.52.1.1/24",     // JX-CT
	"58.17.1.1/24",     // JX-CU
	"211.141.90.1/24",  // JX-CM
	"119.167.1.1/24",   // SD-CT
	"123.129.1.1/24",   // SD-CU
	"112.53.1.1/24",    // SD-CM
	"61.163.1.1/24",    // HA-CT
	"123.52.1.1/24",    // HA-CU
	"211.138.24.1/24",  // HA-CM
	"59.175.1.1/24",    // HB-CT
	"113.57.1.1/24",    // HB-CU
	"211.137.58.1/24",  // HB-CM
	"113.240.66.1/24",  // HN-CT
	"58.20.1.1/24",     // HN-CU
	"111.8.1.1/24",     // HN-CM
	"14.18.1.1/24",     // GD-CT
	"112.90.1.1/24",    // GD-CU
	"120.196.165.1/24", // GD-CM
	"113.116.1.1/24",   // SZ-CT
	"210.21.196.1/24",  // SZ-CU
	"116.10.1.1/24",    // GX-CT
	"113.15.1.1/24",    // GX-CU
	"211.138.245.1/24", // GX-CM
	"124.225.1.1/24",   // HI-CT
	"221.176.120.1/24", // HI-CM
	"113.250.1.1/24",   // CQ-CT
	"113.204.1.1/24",   // CQ-CU
	"211.139.20.1/24",  // CQ-CM
	"182.148.1.1/24",   // SC-CT
	"119.6.1.1/24",     // SC-CU
	"218.200.1.1/24",   // SC-CM
	"58.16.1.1/24",     // GZ-CT
	"211.139.0.1/24",   // GZ-CM
	"116.52.1.1/24",    // YN-CT
	"211.139.29.1/24",  // YN-CM
	"113.140.1.1/24",   // SN-CT
	"124.115.1.1/24",   // SN-CU
	"211.137.130.1/24", // SN-CM
	"61.178.1.1/24",    // GS-CT
	"125.74.1.1/24",    // GS-CU
	"124.117.200.1/24", // XJ-CT
	"218.202.152.1/24", // XJ-CM
	"222.164.1.1/24",   // NX-CT
	"125.72.1.1/24",    // QH-CT
	"219.243.200.1/24", // XZ-CT
	"114.114.114.114/24", // Public-114
	"120.236.1.1/24",     // SZ-CM
	"183.60.1.1/24",      // GD-CT2
	"180.168.1.1/24",     // SH-CT2
	"114.242.1.1/24",     // BJ-CT2
	"180.101.1.1/24",     // JS-CT2
	"223.95.1.1/24",      // ZJ-CM2
}

// LiveryCDNWarmupTask tracks manual full-library multi-VIP edge pre-warming from the admin console.
type LiveryCDNWarmupTask struct {
	mu     sync.Mutex
	status LiveryTaskStatus
}

// LiveryCDNWarmup exposes progress and logs for the admin console warmup endpoint.
var LiveryCDNWarmup = &LiveryCDNWarmupTask{status: LiveryTaskStatus{Phase: "idle", Logs: []string{}}}

var (
	cdnPublishWarmMu      sync.Mutex
	cdnPublishWarmPending int32
	cdnPublishExecMu      sync.Mutex
	cdnPublishBgWg        sync.WaitGroup
)

// WaitBackgroundPublishWarmupsForTest waits for all background publish warmup goroutines to exit cleanly.
func WaitBackgroundPublishWarmupsForTest() {
	cdnPublishBgWg.Wait()
}

// ResetCDNVIPCacheForTest clears cached DNS ECS VIP discovery results and resets global pacing (intended for tests).
func ResetCDNVIPCacheForTest() {
	cdnVIPCacheMu.Lock()
	cdnVIPCache = make(map[string]cachedHostVIPs)
	cdnVIPCacheMu.Unlock()
	deadBgVIPMu.Lock()
	deadBgVIPCooldown = make(map[string]time.Time)
	deadBgVIPMu.Unlock()
	resetGlobalWarmupPace()
}

// SetCDNWarmupTestOverrides swaps ECS VIP lookup and pacing intervals in tests, returning a restore closure.
func SetCDNWarmupTestOverrides(
	lookup func(ctx context.Context, host string) ([]string, error),
	paceInterval, retryDelay time.Duration,
) func() {
	warmupPaceCfgMu.Lock()
	prevLookup := ecsResolveURLOverride
	prevPace := warmupPacingInterval
	prevBgPace := warmupBgPacingInterval
	prevRetry := warmupRetry429Delay
	ecsResolveURLOverride = lookup
	if paceInterval > 0 {
		warmupPacingInterval = paceInterval
		warmupBgPacingInterval = paceInterval
	}
	if retryDelay > 0 {
		warmupRetry429Delay = retryDelay
	}
	warmupPaceCfgMu.Unlock()
	ResetCDNVIPCacheForTest()
	return func() {
		warmupPaceCfgMu.Lock()
		ecsResolveURLOverride = prevLookup
		warmupPacingInterval = prevPace
		warmupBgPacingInterval = prevBgPace
		warmupRetry429Delay = prevRetry
		warmupPaceCfgMu.Unlock()
		ResetCDNVIPCacheForTest()
	}
}

// Status returns a thread-safe snapshot of the current CDN warmup task status.
func (w *LiveryCDNWarmupTask) Status() LiveryTaskStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	cp := w.status
	cp.Logs = append([]string(nil), w.status.Logs...)
	return cp
}

func (w *LiveryCDNWarmupTask) appendLog(msg string) {
	line := common.NowBeijing().Format("15:04:05") + " " + msg
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.status.Logs) >= 200 {
		w.status.Logs = append(w.status.Logs[1:], line)
	} else {
		w.status.Logs = append(w.status.Logs, line)
	}
}

func (w *LiveryCDNWarmupTask) recordResult(alreadyHIT, failed bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status.Done++
	if alreadyHIT {
		w.status.Skipped++
	}
	if failed {
		w.status.Failed++
	}
}

func (w *LiveryCDNWarmupTask) finish(phase string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status.Running = false
	w.status.Phase = phase
	w.status.EndedAt = common.FormatBeijingFull(time.Now())
}

// PrioritizeWarmupKeys deduplicates livery keys and puts thumbnails (liveries/previews/) before .aliv blobs.
func PrioritizeWarmupKeys(keys []string) []string {
	seen := make(map[string]struct{}, len(keys))
	previews := make([]string, 0, len(keys))
	blobs := make([]string, 0, len(keys))
	others := make([]string, 0)
	for _, k := range keys {
		clean := strings.TrimLeft(strings.TrimSpace(k), "/")
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		switch {
		case strings.HasPrefix(clean, "liveries/previews/"):
			previews = append(previews, clean)
		case strings.HasPrefix(clean, "liveries/blobs/"):
			blobs = append(blobs, clean)
		default:
			others = append(others, clean)
		}
	}
	out := make([]string, 0, len(seen))
	out = append(out, previews...)
	out = append(out, blobs...)
	out = append(out, others...)
	return out
}

// PrioritizePublishWarmupKeys prioritizes pack cover -> .aliv blobs -> remaining slot previews so
// newly published heavy blobs warm and offload VPS egress onto EdgeOne as fast as possible while
// small slot previews continue serving cleanly from the local Garage hot mirror.
func PrioritizePublishWarmupKeys(coverKey string, keys []string) []string {
	cleanCover := strings.TrimLeft(strings.TrimSpace(coverKey), "/")
	seen := make(map[string]struct{}, len(keys)+1)
	covers := make([]string, 0, 1)
	blobs := make([]string, 0, len(keys))
	previews := make([]string, 0, len(keys))
	others := make([]string, 0)
	addKey := func(raw string) {
		clean := strings.TrimLeft(strings.TrimSpace(raw), "/")
		if clean == "" {
			return
		}
		if _, dup := seen[clean]; dup {
			return
		}
		seen[clean] = struct{}{}
		switch {
		case cleanCover != "" && clean == cleanCover:
			covers = append(covers, clean)
		case strings.HasPrefix(clean, "liveries/blobs/"):
			blobs = append(blobs, clean)
		case strings.HasPrefix(clean, "liveries/previews/"):
			previews = append(previews, clean)
		default:
			others = append(others, clean)
		}
	}
	if cleanCover != "" {
		addKey(cleanCover)
	}
	for _, k := range keys {
		addKey(k)
	}
	out := make([]string, 0, len(seen))
	out = append(out, covers...)
	out = append(out, blobs...)
	out = append(out, previews...)
	out = append(out, others...)
	return out
}

// DiscoverCDNVIPs discovers regional China CDN edge VIPs via AliDNS DoH EDNS-Client-Subnet, with DNS fallback.
func DiscoverCDNVIPs(ctx context.Context, cdnHost string) ([]string, error) {
	ent, err := discoverCDNVIPDetails(ctx, cdnHost)
	if err != nil {
		return nil, err
	}
	return append([]string(nil), ent.vips...), nil
}

func discoverCDNVIPDetails(ctx context.Context, cdnHost string) (cachedHostVIPs, error) {
	hostOnly := strings.TrimSpace(cdnHost)
	if h, _, err := net.SplitHostPort(hostOnly); err == nil {
		hostOnly = h
	}
	if hostOnly == "" {
		return cachedHostVIPs{}, errors.New("CDN 主机名为空")
	}
	if net.ParseIP(hostOnly) != nil {
		return cachedHostVIPs{vips: []string{cdnHost}}, nil
	}

	cdnVIPCacheMu.Lock()
	if ent, ok := cdnVIPCache[hostOnly]; ok && time.Now().Before(ent.expiresAt) && len(ent.vips) > 0 {
		out := cloneCachedHostVIPs(ent)
		cdnVIPCacheMu.Unlock()
		return out, nil
	}
	cdnVIPCacheMu.Unlock()

	var vips []string
	var hitCounts map[string]int
	var ispCounts map[string]map[string]int
	var regionCounts map[string]map[string]map[string]int
	var err error
	warmupPaceCfgMu.Lock()
	override := ecsResolveURLOverride
	warmupPaceCfgMu.Unlock()
	if override != nil {
		vips, err = override(ctx, hostOnly)
	} else {
		vips, hitCounts, ispCounts, regionCounts, err = queryAliDNSECSVIPsWithStats(ctx, hostOnly)
		// Always merge local resolver IPs so the VPS host's own nearby edge VIP is guaranteed included.
		localCtx, localCancel := context.WithTimeout(ctx, 1*time.Second)
		addrs, lErr := net.DefaultResolver.LookupIPAddr(localCtx, hostOnly)
		localCancel()
		if lErr == nil {
			for _, a := range addrs {
				if v4 := a.IP.To4(); v4 != nil && !v4.IsLoopback() && !v4.IsUnspecified() {
					ipStr := v4.String()
					vips = appendUniqueVIP(vips, ipStr)
					if hitCounts == nil {
						hitCounts = make(map[string]int)
					}
					hitCounts[ipStr]++
				}
			}
		} else if err == nil && len(vips) == 0 {
			err = lErr
		}
		if len(vips) > 0 {
			slices.Sort(vips)
		}
	}
	if len(vips) == 0 {
		return cachedHostVIPs{}, fmt.Errorf("未发现 %s 的任何边缘节点 IP: %w", hostOnly, err)
	}

	ent := cachedHostVIPs{
		vips:         append([]string(nil), vips...),
		hitCounts:    hitCounts,
		ispCounts:    ispCounts,
		regionCounts: regionCounts,
		expiresAt:    time.Now().Add(warmupVIPCacheTTL),
	}
	cdnVIPCacheMu.Lock()
	cdnVIPCache[hostOnly] = cloneCachedHostVIPs(ent)
	cdnVIPCacheMu.Unlock()
	return ent, nil
}

func cloneCachedHostVIPs(src cachedHostVIPs) cachedHostVIPs {
	out := cachedHostVIPs{
		vips:      append([]string(nil), src.vips...),
		expiresAt: src.expiresAt,
	}
	if len(src.hitCounts) > 0 {
		out.hitCounts = make(map[string]int, len(src.hitCounts))
		for k, v := range src.hitCounts {
			out.hitCounts[k] = v
		}
	}
	if len(src.ispCounts) > 0 {
		out.ispCounts = make(map[string]map[string]int, len(src.ispCounts))
		for k, inner := range src.ispCounts {
			cp := make(map[string]int, len(inner))
			for isp, cnt := range inner {
				cp[isp] = cnt
			}
			out.ispCounts[k] = cp
		}
	}
	if len(src.regionCounts) > 0 {
		out.regionCounts = make(map[string]map[string]map[string]int, len(src.regionCounts))
		for vip, byISP := range src.regionCounts {
			cpISP := make(map[string]map[string]int, len(byISP))
			for isp, byReg := range byISP {
				cpReg := make(map[string]int, len(byReg))
				for reg, cnt := range byReg {
					cpReg[reg] = cnt
				}
				cpISP[isp] = cpReg
			}
			out.regionCounts[vip] = cpISP
		}
	}
	return out
}

func isDeprioritizedAnycastVIP(vip string) bool {
	hostOnly := strings.TrimSpace(vip)
	if h, _, err := net.SplitHostPort(hostOnly); err == nil {
		hostOnly = h
	}
	return strings.HasPrefix(hostOnly, "43.174.")
}

func dominantRegionForVIPISP(vip, isp string, regionCounts map[string]map[string]map[string]int) string {
	if regionCounts == nil {
		return ""
	}
	byReg := regionCounts[vip][isp]
	bestReg := ""
	bestCnt := 0
	for reg, cnt := range byReg {
		if reg == "" || reg == "OTHER" {
			continue
		}
		if cnt > bestCnt || (cnt == bestCnt && (bestReg == "" || reg < bestReg)) {
			bestReg = reg
			bestCnt = cnt
		}
	}
	return bestReg
}

// SelectCoreL2Anchors excludes 43.174.* overseas/public Anycast VIPs and picks up to maxCore
// orthogonal mainland unicast anchors covering CT, CU, and CM across distinct macro-regions first.
func SelectCoreL2Anchors(
	vips []string,
	hitCounts map[string]int,
	ispCounts map[string]map[string]int,
	regionCounts map[string]map[string]map[string]int,
	maxCore int,
) (core []string, edge []string) {
	if maxCore <= 0 {
		maxCore = warmupCoreVIPCount
	}
	candidates := make([]string, 0, len(vips))
	seen := make(map[string]struct{}, len(vips))
	for _, v := range vips {
		clean := strings.TrimSpace(v)
		if clean == "" || isDeprioritizedAnycastVIP(clean) {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		candidates = append(candidates, clean)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	if len(candidates) <= maxCore {
		slices.Sort(candidates)
		return candidates, nil
	}

	chosen := make(map[string]struct{}, maxCore)
	perISP := max(1, maxCore/3)
	for _, isp := range []string{"CT", "CU", "CM"} {
		ranked := make([]string, 0, len(candidates))
		for _, v := range candidates {
			if _, ok := chosen[v]; ok {
				continue
			}
			if ispCounts != nil && ispCounts[v][isp] > 0 {
				ranked = append(ranked, v)
			}
		}
		slices.SortFunc(ranked, func(a, b string) int {
			ai := ispCounts[a][isp]
			bi := ispCounts[b][isp]
			if ai != bi {
				return bi - ai
			}
			ah := hitCounts[a]
			bh := hitCounts[b]
			if ah != bh {
				return bh - ah
			}
			return strings.Compare(a, b)
		})

		pickedForISP := 0
		usedRegionsForISP := make(map[string]bool)
		// Pass 1: maximize macro-region diversity within each carrier so anchors don't cluster in one L2 pool.
		for _, v := range ranked {
			if pickedForISP >= perISP || len(core) >= maxCore {
				break
			}
			reg := dominantRegionForVIPISP(v, isp, regionCounts)
			if reg != "" && usedRegionsForISP[reg] {
				continue
			}
			core = append(core, v)
			chosen[v] = struct{}{}
			pickedForISP++
			if reg != "" {
				usedRegionsForISP[reg] = true
			}
		}
		// Pass 2: if fewer distinct regions exist for this carrier, fill its remaining quota by weight.
		for _, v := range ranked {
			if pickedForISP >= perISP || len(core) >= maxCore {
				break
			}
			if _, ok := chosen[v]; ok {
				continue
			}
			core = append(core, v)
			chosen[v] = struct{}{}
			pickedForISP++
		}
	}

	remaining := make([]string, 0, len(candidates)-len(chosen))
	for _, v := range candidates {
		if _, ok := chosen[v]; !ok {
			remaining = append(remaining, v)
		}
	}
	if len(hitCounts) > 0 {
		slices.SortFunc(remaining, func(a, b string) int {
			ah := hitCounts[a]
			bh := hitCounts[b]
			if ah != bh {
				return bh - ah
			}
			return strings.Compare(a, b)
		})
	}
	for _, v := range remaining {
		if len(core) < maxCore {
			core = append(core, v)
		} else {
			edge = append(edge, v)
		}
	}
	slices.Sort(core)
	slices.Sort(edge)
	return core, edge
}

// SelectCoreAndEdgeVIPs preserves backwards-compatible signature while delegating to region-aware L2 anchor selection.
func SelectCoreAndEdgeVIPs(vips []string, hitCounts map[string]int, ispCounts map[string]map[string]int, maxCore int) (core []string, edge []string) {
	return SelectCoreL2Anchors(vips, hitCounts, ispCounts, nil, maxCore)
}

// DiscoverCoreAndEdgeVIPs resolves mainland unicast VIPs split into ISP+region-orthogonal core L2 anchors and remaining edge VIPs.
func DiscoverCoreAndEdgeVIPs(ctx context.Context, cdnHost string, maxCore int) (core []string, edge []string, err error) {
	ent, err := discoverCDNVIPDetails(ctx, cdnHost)
	if err != nil {
		return nil, nil, err
	}
	core, edge = SelectCoreL2Anchors(ent.vips, ent.hitCounts, ent.ispCounts, ent.regionCounts, maxCore)
	if len(core) == 0 && len(ent.vips) > 0 {
		clean := append([]string(nil), ent.vips...)
		if maxCore > 0 && len(clean) > maxCore {
			return clean[:maxCore], clean[maxCore:], nil
		}
		return clean, nil, nil
	}
	return core, edge, nil
}

// DiscoverAllMainlandVIPs returns every discovered mainland unicast VIP (excluding 43.174.* overseas Anycast),
// ordered with the orthogonal core L2 anchors first followed by all remaining edge VIPs.
func DiscoverAllMainlandVIPs(ctx context.Context, cdnHost string) ([]string, error) {
	core, edge, err := DiscoverCoreAndEdgeVIPs(ctx, cdnHost, warmupCoreVIPCount)
	if err != nil {
		return nil, err
	}
	all := make([]string, 0, len(core)+len(edge))
	seen := make(map[string]struct{}, len(core)+len(edge))
	for _, v := range core {
		if _, dup := seen[v]; !dup {
			seen[v] = struct{}{}
			all = append(all, v)
		}
	}
	for _, v := range edge {
		if _, dup := seen[v]; !dup {
			seen[v] = struct{}{}
			all = append(all, v)
		}
	}
	return all, nil
}

// selectVIPBatch deterministically partitions a sorted mainland VIP slice into totalBatches contiguous
// non-empty slices so every mainland edge VIP receives a full-library L1 refresh over totalBatches cycles.
func selectVIPBatch(vips []string, batchIdx, totalBatches int) []string {
	if len(vips) == 0 {
		return nil
	}
	sorted := append([]string(nil), vips...)
	slices.Sort(sorted)
	if totalBatches <= 1 || len(sorted) <= 1 {
		return sorted
	}
	if totalBatches > len(sorted) {
		totalBatches = len(sorted)
	}
	slot := batchIdx % totalBatches
	if slot < 0 {
		slot += totalBatches
	}
	start := slot * len(sorted) / totalBatches
	end := (slot + 1) * len(sorted) / totalBatches
	if end <= start {
		end = min(len(sorted), start+1)
	}
	return append([]string(nil), sorted[start:end]...)
}

func appendUniqueVIP(dst []string, vip string) []string {
	clean := strings.TrimSpace(vip)
	if clean == "" || slices.Contains(dst, clean) {
		return dst
	}
	return append(dst, clean)
}

var ecsDohTemplates = []string{
	"https://dns.alidns.com/resolve?name=%s&type=1&edns_client_subnet=%s",
	"https://doh.pub/resolve?name=%s&type=1&edns_client_subnet=%s",
}

func queryAliDNSECSVIPs(ctx context.Context, host string) ([]string, error) {
	vips, _, _, _, err := queryAliDNSECSVIPsWithStats(ctx, host)
	return vips, err
}

func queryAliDNSECSVIPsWithStats(ctx context.Context, host string) ([]string, map[string]int, map[string]map[string]int, map[string]map[string]map[string]int, error) {
	var mu sync.Mutex
	seen := make(map[string]struct{})
	hitCounts := make(map[string]int)
	ispCounts := make(map[string]map[string]int)
	regionCounts := make(map[string]map[string]map[string]int)
	vips := make([]string, 0, len(chinaECSSubnets))

	var wg sync.WaitGroup
	sem := make(chan struct{}, 12)
	for _, ecs := range chinaECSSubnets {
		isp := ecsSubnetISPs[ecs]
		if isp == "" {
			isp = "OTHER"
		}
		reg := ecsSubnetRegions[ecs]
		if reg == "" {
			reg = "OTHER"
		}
		for _, tmpl := range ecsDohTemplates {
			wg.Add(1)
			go func(subnet, carrier, region, resolverTmpl string) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}

				ips := fetchDoHECSOne(ctx, resolverTmpl, host, subnet)
				if len(ips) == 0 {
					return
				}
				mu.Lock()
				for _, ipStr := range ips {
					if _, ok := seen[ipStr]; !ok {
						seen[ipStr] = struct{}{}
						vips = append(vips, ipStr)
					}
					hitCounts[ipStr]++
					if ispCounts[ipStr] == nil {
						ispCounts[ipStr] = make(map[string]int)
					}
					ispCounts[ipStr][carrier]++
					if regionCounts[ipStr] == nil {
						regionCounts[ipStr] = make(map[string]map[string]int)
					}
					if regionCounts[ipStr][carrier] == nil {
						regionCounts[ipStr][carrier] = make(map[string]int)
					}
					regionCounts[ipStr][carrier][region]++
				}
				mu.Unlock()
			}(ecs, isp, reg, tmpl)
		}
	}
	wg.Wait()
	slices.Sort(vips)
	if len(vips) == 0 {
		return nil, nil, nil, nil, errors.New("AliDNS/DNSPod ECS 未返回 A 记录")
	}
	return vips, hitCounts, ispCounts, regionCounts, nil
}

func fetchDoHECSOne(ctx context.Context, resolverTmpl, host, subnet string) []string {
	u := fmt.Sprintf(resolverTmpl, url.QueryEscape(host), url.QueryEscape(subnet))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil
	}
	resp, err := ecsDiscoveryHTTPClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return nil
	}
	var payload struct {
		Answer []struct {
			Type int    `json:"type"`
			Data string `json:"data"`
		} `json:"Answer"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	var ips []string
	for _, ans := range payload.Answer {
		if ans.Type != 1 {
			continue
		}
		ip := net.ParseIP(strings.TrimSpace(ans.Data))
		if v4 := ip.To4(); v4 != nil && !v4.IsLoopback() && !v4.IsUnspecified() {
			ips = append(ips, v4.String())
		}
	}
	return ips
}

type vipHTTPClientEntry struct {
	vip       string
	client    *http.Client
	transport *http.Transport
}

// newPinnedVIPClient creates an isolated direct HTTP client pinned to one CDN VIP while preserving SNI and Host.
func newPinnedVIPClient(baseURL, vip string) (*vipHTTPClientEntry, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	port := u.Port()
	if port == "" {
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	}
	targetAddr := vip
	if _, _, splitErr := net.SplitHostPort(vip); splitErr != nil {
		targetAddr = net.JoinHostPort(vip, port)
	}
	sniHost := u.Hostname()
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}

	tr := &http.Transport{
		Proxy: nil, // Never send EdgeOne mainland VIP warming traffic through container HTTPS_PROXY.
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, targetAddr)
		},
		TLSClientConfig: &tls.Config{
			ServerName: sniHost,
		},
		MaxIdleConns:          4,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       20 * time.Second,
		TLSHandshakeTimeout:   6 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &vipHTTPClientEntry{
		vip: vip,
		client: &http.Client{
			Timeout:   45 * time.Second,
			Transport: tr,
		},
		transport: tr,
	}, nil
}

type warmupProbeTarget struct {
	key    string
	base   string
	vip    string
	url    string
	signed bool
}

type warmupBatchSummary struct {
	VIPCount       int
	VIPs           []string
	KeyCount       int
	Total          int
	Done           int
	HITCount       int
	L1ColdHITCount int // EO-Cache-Status: HIT without Age header (L1 evicted -> slow L1->L2 pull)
	MissedCount    int
	FastMissCount  int // MISS with TTFB < 450ms (likely absorbed by domestic L2 shield)
	SlowMissCount  int // MISS with TTFB >= 450ms (likely crossed Pacific to R2)
	MissTTFBTotal  time.Duration
	SlowHITVIPs    []string // VIPs with repeated slow HITs (>=1200ms) during canary checks
	L1ColdVIPs     []string // VIPs returning EdgeOne HIT without Age header (L1 disk evicted)
	MissedVIPs     []string
	Warmed         int
	Deferred       int
	Failed         int
	SkippedDead    int // skipped after VIP circuit-breaking (not counted as real HTTP failures)
	BytesFetched   int64
	Truncated      bool
	RescuedAnchors []string
}

// coreShieldSubnets picks 3 distinct ISP/region VIPs to rapidly pre-heat EdgeOne's shared L2 origin shield.
var coreShieldSubnets = []string{
	"14.215.1.1/24",   // GD-CT
	"101.80.1.1/24",   // SH-CT
	"123.125.114.1/24", // BJ-CU
}

// DiscoverCoreShieldVIPs quickly discovers 1-3 representative EdgeOne shield VIPs for sub-second pre-warming
// overlapped directly inside R2 publish.
func DiscoverCoreShieldVIPs(ctx context.Context, cdnHost string) ([]string, error) {
	hostOnly := strings.TrimSpace(cdnHost)
	if hostOnly == "" {
		return nil, errors.New("CDN 域名为空")
	}
	warmupPaceCfgMu.Lock()
	override := ecsResolveURLOverride
	warmupPaceCfgMu.Unlock()
	if override != nil {
		vips, err := override(ctx, hostOnly)
		if err != nil {
			return nil, err
		}
		if len(vips) > 2 {
			return vips[:2], nil
		}
		return vips, nil
	}
	cdnVIPCacheMu.Lock()
	cached, ok := cdnVIPCache[hostOnly]
	cdnVIPCacheMu.Unlock()
	if ok && time.Now().Before(cached.expiresAt) && len(cached.vips) > 0 {
		if len(cached.vips) > 2 {
			return append([]string(nil), cached.vips[:2]...), nil
		}
		return append([]string(nil), cached.vips...), nil
	}

	var mu sync.Mutex
	var vips []string
	var wg sync.WaitGroup
	qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for _, subnet := range coreShieldSubnets {
		for _, tmpl := range ecsDohTemplates {
			wg.Add(1)
			go func(sub, tpl string) {
				defer wg.Done()
				ips := fetchDoHECSOne(qCtx, tpl, hostOnly, sub)
				if len(ips) == 0 {
					return
				}
				mu.Lock()
				for _, ip := range ips {
					vips = appendUniqueVIP(vips, ip)
				}
				mu.Unlock()
			}(subnet, tmpl)
		}
	}
	wg.Wait()
	if len(vips) == 0 {
		return DiscoverCDNVIPs(ctx, hostOnly)
	}
	if len(vips) > 2 {
		return vips[:2], nil
	}
	return vips, nil
}

// CoreShieldWarmSession overlaps EdgeOne shared-shield warming concurrently with R2 uploads so
// newly approved packs return EO-Cache-Status=HIT across China CT/CU/CM from t=0 without touching VPS egress.
type CoreShieldWarmSession struct {
	cfg     *LiveryStorageConfig
	clients map[string]*vipHTTPClientEntry
	vipsBy  map[string][]string
	jobs    chan warmupProbeTarget
	wg      sync.WaitGroup
	closed  atomic.Bool
}

// NewCoreShieldWarmSession starts a paced worker pool pinned to 1-2 core EdgeOne shield VIPs.
// Returns nil cleanly when CDN auto-warm is disabled or no CDN domain is configured.
func NewCoreShieldWarmSession(ctx context.Context, cfg *LiveryStorageConfig, buffer int) *CoreShieldWarmSession {
	if cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
		return nil
	}
	previewBase := cfg.EffectivePreviewBase()
	blobBase := cfg.EffectiveBlobBase()
	if previewBase == "" && blobBase == "" {
		return nil
	}

	vipsBy := make(map[string][]string)
	clients := make(map[string]*vipHTTPClientEntry)
	loadVIPs := func(base string) {
		if base == "" {
			return
		}
		if _, exists := vipsBy[base]; exists {
			return
		}
		u, err := url.Parse(base)
		if err != nil {
			return
		}
		vips, err := DiscoverCoreShieldVIPs(ctx, u.Host)
		if err != nil || len(vips) == 0 {
			return
		}
		vipsBy[base] = vips
		for _, v := range vips {
			if entry, cErr := newPinnedVIPClient(base, v); cErr == nil {
				clients[base+"|"+v] = entry
			}
		}
	}
	loadVIPs(previewBase)
	loadVIPs(blobBase)
	if len(clients) == 0 {
		return nil
	}

	s := &CoreShieldWarmSession{
		cfg:     cfg,
		clients: clients,
		vipsBy:  vipsBy,
		jobs:    make(chan warmupProbeTarget, max(16, buffer)),
	}
	workers := 6
	for i := 0; i < workers; i++ {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			for tgt := range s.jobs {
				if waitGlobalWarmupPace(ctx) != nil {
					return
				}
				entry := s.clients[tgt.base+"|"+tgt.vip]
				_, _ = warmSingleVIPURL(ctx, entry, tgt.url)
			}
		}()
	}
	return s
}

// Submit enqueues key to up to maxVIPs Core Shield VIPs immediately after its R2 PUT finishes.
func (s *CoreShieldWarmSession) Submit(key string, maxVIPs int) {
	if s == nil || s.closed.Load() {
		return
	}
	clean := strings.TrimLeft(strings.TrimSpace(key), "/")
	if clean == "" {
		return
	}
	base := s.cfg.EffectivePreviewBase()
	signed := false
	if isLiveryBlobKey(clean) {
		base = s.cfg.EffectiveBlobBase()
		signed = s.cfg.CDNAuth.Type != CDNAuthNone && s.cfg.CDNAuth.SecretKey != ""
	}
	vips := s.vipsBy[base]
	if len(vips) == 0 {
		return
	}
	limit := min(maxVIPs, len(vips))
	rawURL := base + "/" + encodeObjectPath(clean)
	if signed {
		rawURL = SignCDNDownloadURL(rawURL, s.cfg.CDNAuth, time.Now())
	}
	for i := 0; i < limit; i++ {
		tgt := warmupProbeTarget{key: clean, base: base, vip: vips[i], url: rawURL}
		select {
		case s.jobs <- tgt:
		default:
		}
	}
}

// CloseAndWait signals no more keys will arrive, waits for in-flight shield warms to finish, and closes idle sockets.
func (s *CoreShieldWarmSession) CloseAndWait() {
	if s == nil {
		return
	}
	if s.closed.CompareAndSwap(false, true) {
		close(s.jobs)
	}
	s.wg.Wait()
	for _, c := range s.clients {
		c.transport.CloseIdleConnections()
	}
}

// WarmupRetryTarget identifies one specific recoverable (key, vip) edge probe for targeted background recovery.
type WarmupRetryTarget struct {
	Key string
	VIP string
}

// WarmupGateSummary captures nationwide CDN publish gate execution stats and any remaining failed keys/VIPs.
type WarmupGateSummary struct {
	VIPCount           int
	KeyCount           int
	Total              int
	HITCount           int
	Warmed             int
	Failed             int
	FailedKeys         []string
	FailedVIPs         []string
	RecoverableTargets []WarmupRetryTarget
}

type nationwideProbeTask struct {
	key    string
	base   string
	vip    string
	signed bool
}

// NationwidePublishWarmSession executes two-stage streaming EdgeOne warming overlapped with R2 PUTs:
// Stage 1 warms one seed VIP per key to populate EdgeOne's shared L2 shield cleanly, then Stage 2
// fans out to every discovered regional mainland VIP before CloseAndWait unlocks marketplace visibility.
type NationwidePublishWarmSession struct {
	cfg           *LiveryStorageConfig
	sessionCtx    context.Context
	cancelSession context.CancelFunc

	discoverDone chan struct{}
	discoverErr  error
	vipsByBase   map[string][]string
	uniqueVIPs   int
	clients      map[string]*vipHTTPClientEntry

	submitMu     sync.Mutex
	submitClosed bool
	seenKeys     map[string]struct{}
	orderedKeys  []string
	pendingKeys  []string
	notifyCh     chan struct{}

	fanoutMu     sync.Mutex
	fanoutHigh   []nationwideProbeTask
	fanoutLow    []nationwideProbeTask
	fanoutClosed bool
	fanoutCond   *sync.Cond

	deadMu        sync.Mutex
	vipFailStreak map[string]int
	deadVIPs      map[string]bool
	seedStartIdx  map[string]int
	seedConfirmed map[string]bool
	bootstrapMu   sync.Mutex

	resultsMu   sync.Mutex
	totalProbes int
	hitCount    int
	warmedCount int
	failedMap   map[string]nationwideProbeTask

	coordDone chan struct{}
	fanoutWg  sync.WaitGroup
	closeOnce sync.Once
	ctxErr    error
	activeDec atomic.Bool
}

// NewNationwidePublishWarmSession initializes nationwide VIP discovery in parallel with R2 uploads
// and starts paced Stage 1/Stage 2 EdgeOne cache-warming workers. Returns nil when CDN auto-warm is off.
func NewNationwidePublishWarmSession(ctx context.Context, cfg *LiveryStorageConfig) *NationwidePublishWarmSession {
	if cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
		return nil
	}
	previewBase := cfg.EffectivePreviewBase()
	blobBase := cfg.EffectiveBlobBase()
	if previewBase == "" && blobBase == "" {
		return nil
	}

	activePublishWarmups.Add(1)
	sCtx, cancel := context.WithCancel(ctx)
	s := &NationwidePublishWarmSession{
		cfg:           cfg,
		sessionCtx:    sCtx,
		cancelSession: cancel,
		discoverDone:  make(chan struct{}),
		vipsByBase:    make(map[string][]string),
		clients:       make(map[string]*vipHTTPClientEntry),
		seenKeys:      make(map[string]struct{}),
		notifyCh:      make(chan struct{}, 1),
		vipFailStreak: make(map[string]int),
		deadVIPs:      make(map[string]bool),
		seedStartIdx:  make(map[string]int),
		seedConfirmed: make(map[string]bool),
		failedMap:     make(map[string]nationwideProbeTask),
		coordDone:     make(chan struct{}),
	}
	s.fanoutCond = sync.NewCond(&s.fanoutMu)

	go s.discoverAllVIPs()
	for i := 0; i < warmupPublishWorkers; i++ {
		s.fanoutWg.Add(1)
		go s.runFanoutWorker()
	}
	go s.runCoordinator()
	return s
}

func (s *NationwidePublishWarmSession) discoverAllVIPs() {
	defer close(s.discoverDone)
	previewBase := s.cfg.EffectivePreviewBase()
	blobBase := s.cfg.EffectiveBlobBase()
	uniqueSet := make(map[string]struct{})

	loadBase := func(base string) error {
		if base == "" {
			return nil
		}
		if _, exists := s.vipsByBase[base]; exists {
			return nil
		}
		u, err := url.Parse(base)
		if err != nil {
			return fmt.Errorf("解析 CDN 域名 %s 失败: %w", base, err)
		}
		vips, err := DiscoverCDNVIPs(s.sessionCtx, u.Host)
		if err != nil {
			return err
		}
		if len(vips) == 0 {
			return fmt.Errorf("未发现 %s 的任何边缘节点 VIP", u.Host)
		}
		cleanVIPs := make([]string, 0, len(vips))
		for _, v := range vips {
			if entry, cErr := newPinnedVIPClient(base, v); cErr == nil {
				s.clients[base+"|"+v] = entry
				cleanVIPs = append(cleanVIPs, v)
				uniqueSet[v] = struct{}{}
			}
		}
		if len(cleanVIPs) == 0 {
			return fmt.Errorf("构建 %s 节点客户端失败", u.Host)
		}
		// In live mode (no test override), put VPS's own local EdgeOne edge VIP(s) first as reliable Stage 1 Seed candidates,
		// keeping non-mainland/43.174.* ranges at the tail so seed warming hits the fastest nearby PoP first.
		warmupPaceCfgMu.Lock()
		hasOverride := ecsResolveURLOverride != nil
		warmupPaceCfgMu.Unlock()
		if !hasOverride && len(cleanVIPs) > 1 {
			localSet := make(map[string]struct{})
			lCtx, lCancel := context.WithTimeout(s.sessionCtx, 800*time.Millisecond)
			if addrs, lErr := net.DefaultResolver.LookupIPAddr(lCtx, u.Host); lErr == nil {
				for _, a := range addrs {
					if v4 := a.IP.To4(); v4 != nil {
						localSet[v4.String()] = struct{}{}
					}
				}
			}
			lCancel()
			preferred := make([]string, 0, len(cleanVIPs))
			normal := make([]string, 0, len(cleanVIPs))
			deprioritized := make([]string, 0)
			for _, v := range cleanVIPs {
				if _, isLocal := localSet[v]; isLocal {
					preferred = append(preferred, v)
				} else if strings.HasPrefix(v, "43.174.") {
					deprioritized = append(deprioritized, v)
				} else {
					normal = append(normal, v)
				}
			}
			cleanVIPs = append(append(preferred, normal...), deprioritized...)
		}
		s.vipsByBase[base] = cleanVIPs
		return nil
	}

	if err := loadBase(previewBase); err != nil {
		s.discoverErr = err
		return
	}
	if err := loadBase(blobBase); err != nil {
		s.discoverErr = err
		return
	}
	if len(s.clients) == 0 {
		s.discoverErr = errors.New("未初始化任何 CDN 边缘节点客户端")
		return
	}
	s.uniqueVIPs = len(uniqueSet)
}

func (s *NationwidePublishWarmSession) buildURL(base, cleanKey string, signed bool) string {
	raw := base + "/" + encodeObjectPath(cleanKey)
	if signed {
		raw = SignCDNDownloadURL(raw, s.cfg.CDNAuth, time.Now())
	}
	return raw
}

func (s *NationwidePublishWarmSession) resolveKeyTarget(cleanKey string) (base string, signed bool, vips []string) {
	if isLiveryBlobKey(cleanKey) {
		base = s.cfg.EffectiveBlobBase()
		signed = s.cfg.CDNAuth.Type != CDNAuthNone && s.cfg.CDNAuth.SecretKey != ""
	} else {
		base = s.cfg.EffectivePreviewBase()
	}
	if base == "" {
		return "", false, nil
	}
	return base, signed, s.vipsByBase[base]
}

// Submit safely enqueues a newly published R2 object key without blocking or dropping,
// even before VIP discovery completes.
func (s *NationwidePublishWarmSession) Submit(key string) {
	if s == nil {
		return
	}
	clean := strings.TrimLeft(strings.TrimSpace(key), "/")
	if clean == "" {
		return
	}
	s.submitMu.Lock()
	if s.submitClosed {
		s.submitMu.Unlock()
		return
	}
	if _, dup := s.seenKeys[clean]; dup {
		s.submitMu.Unlock()
		return
	}
	s.seenKeys[clean] = struct{}{}
	s.orderedKeys = append(s.orderedKeys, clean)
	s.pendingKeys = append(s.pendingKeys, clean)
	s.submitMu.Unlock()

	select {
	case s.notifyCh <- struct{}{}:
	default:
	}
}

func (s *NationwidePublishWarmSession) popPendingKey() (key string, done bool) {
	s.submitMu.Lock()
	defer s.submitMu.Unlock()
	if len(s.pendingKeys) > 0 {
		key = s.pendingKeys[0]
		s.pendingKeys = s.pendingKeys[1:]
		return key, false
	}
	return "", s.submitClosed
}

const deadVIPStrikeThreshold = 3

var errDeadVIPCircuitBroken = errors.New("节点连续不可达，会话级熔断跳过")

func (s *NationwidePublishWarmSession) vipPoolKey(base, vip string) string {
	return base + "|" + vip
}

func (s *NationwidePublishWarmSession) isVIPDead(base, vip string) bool {
	s.deadMu.Lock()
	dead := s.deadVIPs[s.vipPoolKey(base, vip)]
	s.deadMu.Unlock()
	return dead
}

func (s *NationwidePublishWarmSession) noteVIPOutcome(base, vip string, totalVIPs int, err error) {
	k := s.vipPoolKey(base, vip)
	s.deadMu.Lock()
	defer s.deadMu.Unlock()
	if err == nil {
		delete(s.vipFailStreak, k)
		return
	}
	if errors.Is(err, errDeadVIPCircuitBroken) || totalVIPs < 6 {
		return
	}
	// Rate-limiting (429) indicates load, not an unreachable network dead node.
	if strings.Contains(err.Error(), "429") {
		return
	}
	s.vipFailStreak[k]++
	if s.vipFailStreak[k] >= deadVIPStrikeThreshold {
		s.deadVIPs[k] = true
	}
}

func (s *NationwidePublishWarmSession) preferredSeedOrder(base string, allVIPs []string) []string {
	s.deadMu.Lock()
	start := s.seedStartIdx[base]
	deadSnapshot := make(map[string]bool, len(allVIPs))
	for _, v := range allVIPs {
		if s.deadVIPs[s.vipPoolKey(base, v)] {
			deadSnapshot[v] = true
		}
	}
	s.deadMu.Unlock()

	if start < 0 || start >= len(allVIPs) {
		start = 0
	}
	alive := make([]string, 0, len(allVIPs))
	dead := make([]string, 0)
	for offset := 0; offset < len(allVIPs); offset++ {
		v := allVIPs[(start+offset)%len(allVIPs)]
		if deadSnapshot[v] {
			dead = append(dead, v)
		} else {
			alive = append(alive, v)
		}
	}
	return append(alive, dead...)
}

func (s *NationwidePublishWarmSession) isSeedConfirmed(base string) bool {
	s.deadMu.Lock()
	ok := s.seedConfirmed[base]
	s.deadMu.Unlock()
	return ok
}

func (s *NationwidePublishWarmSession) confirmHealthySeed(base, vip string, allVIPs []string) {
	s.deadMu.Lock()
	defer s.deadMu.Unlock()
	s.seedConfirmed[base] = true
	for i, v := range allVIPs {
		if v == vip {
			s.seedStartIdx[base] = i
			return
		}
	}
}

func (s *NationwidePublishWarmSession) compareAndAdvanceSeed(base, failedVIP string, allVIPs []string) {
	if len(allVIPs) <= 1 {
		return
	}
	s.deadMu.Lock()
	defer s.deadMu.Unlock()
	cur := s.seedStartIdx[base]
	if cur >= 0 && cur < len(allVIPs) && allVIPs[cur] == failedVIP {
		s.seedStartIdx[base] = (cur + 1) % len(allVIPs)
	}
}

func (s *NationwidePublishWarmSession) enqueueFanout(tasks []nationwideProbeTask) {
	if len(tasks) == 0 {
		return
	}
	s.fanoutMu.Lock()
	if !s.fanoutClosed {
		for _, t := range tasks {
			if isLiveryBlobKey(t.key) {
				s.fanoutLow = append(s.fanoutLow, t)
			} else {
				s.fanoutHigh = append(s.fanoutHigh, t)
			}
		}
		s.fanoutCond.Broadcast()
	}
	s.fanoutMu.Unlock()
}

func (s *NationwidePublishWarmSession) closeFanout() {
	s.fanoutMu.Lock()
	s.fanoutClosed = true
	s.fanoutCond.Broadcast()
	s.fanoutMu.Unlock()
}

func (s *NationwidePublishWarmSession) runCoordinator() {
	defer close(s.coordDone)
	defer s.closeFanout()

	select {
	case <-s.discoverDone:
	case <-s.sessionCtx.Done():
		return
	}
	if s.discoverErr != nil || len(s.clients) == 0 {
		return
	}

	var seedWg sync.WaitGroup
	seedSem := make(chan struct{}, warmupPublishSeedSem)

	for {
		key, done := s.popPendingKey()
		if key != "" {
			base, signed, vips := s.resolveKeyTarget(key)
			if len(vips) > 0 {
				seedWg.Add(1)
				go func(k, b string, sg bool, allVIPs []string) {
					defer seedWg.Done()
					select {
					case seedSem <- struct{}{}:
						defer func() { <-seedSem }()
					case <-s.sessionCtx.Done():
						return
					}
					// Serialize only until Stage 1 discovers its first healthy Seed VIP for this base so
					// concurrent keys don't stampede a dead VIP #0 or scatter across random edge PoPs unseeded.
					var bootstrapLocked bool
					if !s.isSeedConfirmed(b) {
						s.bootstrapMu.Lock()
						if !s.isSeedConfirmed(b) {
							bootstrapLocked = true
						} else {
							s.bootstrapMu.Unlock()
						}
					}

					seedCandidates := s.preferredSeedOrder(b, allVIPs)
					triedInSeed := make(map[string]struct{}, len(allVIPs))
					seedSucceeded := false
					for cIdx, candidateVIP := range seedCandidates {
						if s.sessionCtx.Err() != nil {
							break
						}
						seedTask := nationwideProbeTask{key: k, base: b, vip: candidateVIP, signed: sg}
						triedInSeed[candidateVIP] = struct{}{}
						if s.isVIPDead(b, candidateVIP) {
							s.recordProbe(seedTask, false, errDeadVIPCircuitBroken)
							continue
						}
						if err := waitGlobalWarmupPace(s.sessionCtx); err != nil {
							s.recordProbe(seedTask, false, err)
							break
						}
						entry := s.clients[b+"|"+candidateVIP]
						// When fallback candidates exist, keep Stage 1 Seed failover brisk (1 probe per failing candidate
						// before moving to the next healthy VIP so dead VIP #0 never blocks Stage 2 behind 3x timeouts).
						maxAttempts := 3
						if len(allVIPs) >= 6 && cIdx < len(seedCandidates)-1 {
							maxAttempts = 1
						}
						alreadyHIT, sErr := warmSingleVIPURLWithAttempts(s.sessionCtx, entry, s.buildURL(b, k, sg), maxAttempts)
						s.recordProbe(seedTask, alreadyHIT, sErr)
						s.noteVIPOutcome(b, candidateVIP, len(allVIPs), sErr)
						if sErr == nil {
							seedSucceeded = true
							s.confirmHealthySeed(b, candidateVIP, allVIPs)
							break
						}
						s.compareAndAdvanceSeed(b, candidateVIP, allVIPs)
					}
					if bootstrapLocked {
						s.bootstrapMu.Unlock()
					}
					if !seedSucceeded || s.sessionCtx.Err() != nil || len(allVIPs) <= len(triedInSeed) {
						return
					}
					fanoutTasks := make([]nationwideProbeTask, 0, len(allVIPs)-len(triedInSeed))
					for _, vip := range allVIPs {
						if _, doneInSeed := triedInSeed[vip]; doneInSeed {
							continue
						}
						fanoutTasks = append(fanoutTasks, nationwideProbeTask{
							key:    k,
							base:   b,
							vip:    vip,
							signed: sg,
						})
					}
					s.enqueueFanout(fanoutTasks)
				}(key, base, signed, vips)
			}
			continue
		}
		if done {
			break
		}
		select {
		case <-s.notifyCh:
		case <-s.sessionCtx.Done():
			seedWg.Wait()
			return
		}
	}

	seedWg.Wait()
}

func (s *NationwidePublishWarmSession) runFanoutWorker() {
	defer s.fanoutWg.Done()
	for {
		s.fanoutMu.Lock()
		for len(s.fanoutHigh) == 0 && len(s.fanoutLow) == 0 && !s.fanoutClosed {
			s.fanoutCond.Wait()
		}
		if len(s.fanoutHigh) == 0 && len(s.fanoutLow) == 0 && s.fanoutClosed {
			s.fanoutMu.Unlock()
			return
		}
		var task nationwideProbeTask
		if len(s.fanoutHigh) > 0 {
			task = s.fanoutHigh[0]
			s.fanoutHigh = s.fanoutHigh[1:]
		} else {
			task = s.fanoutLow[0]
			s.fanoutLow = s.fanoutLow[1:]
		}
		s.fanoutMu.Unlock()

		if s.sessionCtx.Err() != nil {
			continue
		}
		if s.isVIPDead(task.base, task.vip) {
			s.recordProbe(task, false, errDeadVIPCircuitBroken)
			continue
		}
		if err := waitGlobalWarmupPace(s.sessionCtx); err != nil {
			s.recordProbe(task, false, err)
			continue
		}
		if s.isVIPDead(task.base, task.vip) {
			s.recordProbe(task, false, errDeadVIPCircuitBroken)
			continue
		}
		entry := s.clients[task.base+"|"+task.vip]
		vipCount := len(s.vipsByBase[task.base])
		maxAttempts := 3
		if vipCount >= 6 {
			// In large nationwide pools, use 2 fast attempts in Stage 2 (retrying transient 429/glitch once),
			// leaving stubborn failures to RetryPass while keeping dead VIP probes fast.
			maxAttempts = 2
		}
		alreadyHIT, pErr := warmSingleVIPURLWithAttempts(s.sessionCtx, entry, s.buildURL(task.base, task.key, task.signed), maxAttempts)
		s.recordProbe(task, alreadyHIT, pErr)
		s.noteVIPOutcome(task.base, task.vip, vipCount, pErr)
	}
}

func (s *NationwidePublishWarmSession) recordProbe(task nationwideProbeTask, alreadyHIT bool, err error) {
	id := task.base + "|" + task.key + "|" + task.vip
	s.resultsMu.Lock()
	defer s.resultsMu.Unlock()
	s.totalProbes++
	if err == nil {
		delete(s.failedMap, id)
		if alreadyHIT {
			s.hitCount++
		} else {
			s.warmedCount++
		}
		return
	}
	s.failedMap[id] = task
}

func (s *NationwidePublishWarmSession) recordRetrySuccess(task nationwideProbeTask, alreadyHIT bool) {
	id := task.base + "|" + task.key + "|" + task.vip
	s.resultsMu.Lock()
	defer s.resultsMu.Unlock()
	if _, existed := s.failedMap[id]; existed {
		delete(s.failedMap, id)
		if alreadyHIT {
			s.hitCount++
		} else {
			s.warmedCount++
		}
	}
}

func (s *NationwidePublishWarmSession) runFailedRetryPass() {
	if s.sessionCtx.Err() != nil || s.discoverErr != nil {
		return
	}
	s.resultsMu.Lock()
	retries := make([]nationwideProbeTask, 0, len(s.failedMap))
	for _, t := range s.failedMap {
		if s.isVIPDead(t.base, t.vip) {
			continue
		}
		retries = append(retries, t)
	}
	s.resultsMu.Unlock()
	if len(retries) == 0 {
		return
	}

	// Prioritize previews ahead of blobs during retry recovery too, and check deadVIP circuit breaker before probing.
	slices.SortFunc(retries, func(a, b nationwideProbeTask) int {
		aBlob := isLiveryBlobKey(a.key)
		bBlob := isLiveryBlobKey(b.key)
		if aBlob != bBlob {
			if !aBlob {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.key, b.key); c != 0 {
			return c
		}
		return strings.Compare(a.vip, b.vip)
	})

	backoff := min(getWarmupRetryDelay(), 2*time.Second)
	timer := time.NewTimer(backoff)
	select {
	case <-s.sessionCtx.Done():
		timer.Stop()
		return
	case <-timer.C:
	}

	jobs := make(chan nationwideProbeTask, len(retries))
	for _, t := range retries {
		jobs <- t
	}
	close(jobs)

	var wg sync.WaitGroup
	workers := min(6, len(retries))
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range jobs {
				if s.isVIPDead(t.base, t.vip) {
					continue
				}
				if waitGlobalWarmupPace(s.sessionCtx) != nil {
					return
				}
				if s.isVIPDead(t.base, t.vip) {
					continue
				}
				entry := s.clients[t.base+"|"+t.vip]
				vipCount := len(s.vipsByBase[t.base])
				alreadyHIT, pErr := warmSingleVIPURLWithAttempts(s.sessionCtx, entry, s.buildURL(t.base, t.key, t.signed), 2)
				s.noteVIPOutcome(t.base, t.vip, vipCount, pErr)
				if pErr == nil {
					s.recordRetrySuccess(t, alreadyHIT)
				}
			}
		}()
	}
	wg.Wait()
}

func (s *NationwidePublishWarmSession) buildSummaryLocked(orderedKeys []string) (WarmupGateSummary, map[string]int, map[string]string) {
	perKeyFailed := make(map[string]int)
	failedVIPSet := make(map[string]struct{})
	keyBase := make(map[string]string)
	for _, k := range orderedKeys {
		b, _, vips := s.resolveKeyTarget(k)
		if b != "" && len(vips) > 0 {
			keyBase[k] = b
		}
	}
	for _, t := range s.failedMap {
		perKeyFailed[t.key]++
		failedVIPSet[t.vip] = struct{}{}
	}
	failedKeys := make([]string, 0, len(perKeyFailed))
	for _, k := range orderedKeys {
		if perKeyFailed[k] > 0 {
			failedKeys = append(failedKeys, k)
		}
	}
	recoverable := make([]WarmupRetryTarget, 0, len(s.failedMap))
	for _, t := range s.failedMap {
		if !s.isVIPDead(t.base, t.vip) {
			recoverable = append(recoverable, WarmupRetryTarget{Key: t.key, VIP: t.vip})
		}
	}
	failedVIPs := make([]string, 0, len(failedVIPSet))
	for v := range failedVIPSet {
		failedVIPs = append(failedVIPs, v)
	}
	slices.Sort(failedVIPs)
	return WarmupGateSummary{
		VIPCount:           s.uniqueVIPs,
		KeyCount:           len(keyBase),
		Total:              s.totalProbes,
		HITCount:           s.hitCount,
		Warmed:             s.warmedCount,
		Failed:             len(s.failedMap),
		FailedKeys:         failedKeys,
		FailedVIPs:         failedVIPs,
		RecoverableTargets: recoverable,
	}, perKeyFailed, keyBase
}

// Cancel stops in-flight warmup work immediately (for example on upstream R2 failure rollback).
func (s *NationwidePublishWarmSession) Cancel() {
	if s == nil {
		return
	}
	s.cancelSession()
}

// CloseAndWait completes Stage 1/Stage 2 warmup, executes a targeted retry pass for any failed VIPs,
// verifies nationwide coverage thresholds (>=95% pass rate and <=1 failed VIP per key when VIPs>=10,
// or 0 failed VIPs when VIPs<10), and closes all pinned HTTP transports.
func (s *NationwidePublishWarmSession) CloseAndWait() (WarmupGateSummary, error) {
	var summary WarmupGateSummary
	if s == nil {
		return summary, nil
	}

	s.closeOnce.Do(func() {
		s.submitMu.Lock()
		s.submitClosed = true
		s.submitMu.Unlock()
		select {
		case s.notifyCh <- struct{}{}:
		default:
		}
		<-s.coordDone
		s.fanoutWg.Wait()
		s.runFailedRetryPass()
		s.ctxErr = s.sessionCtx.Err()
		s.cancelSession()
		<-s.discoverDone
		for _, c := range s.clients {
			c.transport.CloseIdleConnections()
		}
		if s.activeDec.CompareAndSwap(false, true) {
			activePublishWarmups.Add(-1)
		}
	})

	if s.ctxErr != nil {
		return summary, fmt.Errorf("全网 CDN 预热已中断: %w", s.ctxErr)
	}
	if s.discoverErr != nil {
		return summary, fmt.Errorf("CDN 边缘节点探测失败: %w", s.discoverErr)
	}
	if len(s.clients) == 0 {
		return summary, errors.New("未初始化任何 CDN 边缘节点")
	}

	s.submitMu.Lock()
	ordered := append([]string(nil), s.orderedKeys...)
	s.submitMu.Unlock()

	s.resultsMu.Lock()
	var perKeyFailed map[string]int
	var keyBase map[string]string
	summary, perKeyFailed, keyBase = s.buildSummaryLocked(ordered)
	s.resultsMu.Unlock()

	if summary.KeyCount == 0 {
		return summary, nil
	}
	if summary.Total == 0 {
		return summary, errors.New("全网 CDN 预热未能完成任何节点探测")
	}

	expectedProbes := 0
	var gateBadKeys []string
	for _, k := range ordered {
		base, ok := keyBase[k]
		if !ok {
			continue
		}
		vipCnt := len(s.vipsByBase[base])
		expectedProbes += vipCnt
		maxFailPerKey := 0
		if vipCnt >= 10 {
			maxFailPerKey = 1
		}
		if perKeyFailed[k] > maxFailPerKey {
			gateBadKeys = append(gateBadKeys, fmt.Sprintf("%s(%d/%d)", k, perKeyFailed[k], vipCnt))
		}
	}

	if summary.Total < expectedProbes {
		return summary, fmt.Errorf("全网 CDN 预热未完成：仅完成 %d/%d 次节点探测", summary.Total, expectedProbes)
	}

	exceededRatio := summary.Failed*20 > summary.Total // > 5% failure rate
	if len(gateBadKeys) > 0 || exceededRatio {
		if len(gateBadKeys) > 0 {
			return summary, fmt.Errorf("全网 CDN 节点预热未达标：总探测 %d 次失败 %d 次，未通过对象：%s",
				summary.Total, summary.Failed, strings.Join(gateBadKeys, ", "))
		}
		return summary, fmt.Errorf("全网 CDN 节点预热失败率过高：总探测 %d 次失败 %d 次",
			summary.Total, summary.Failed)
	}
	return summary, nil
}

// runWarmupKeys sweeps all regional EdgeOne VIPs asynchronously after publish or during keep-warm cycles.
func runWarmupKeys(
	ctx context.Context,
	cfg *LiveryStorageConfig,
	keys []string,
	onStep func(t warmupProbeTarget, alreadyHIT bool, err error),
	onDiscover func(base string, vips []string),
) (warmupBatchSummary, error) {
	return runWarmupOrderedKeys(ctx, cfg, PrioritizeWarmupKeys(keys), onStep, onDiscover)
}

func runWarmupOrderedKeys(
	ctx context.Context,
	cfg *LiveryStorageConfig,
	ordered []string,
	onStep func(t warmupProbeTarget, alreadyHIT bool, err error),
	onDiscover func(base string, vips []string),
) (warmupBatchSummary, error) {
	var summary warmupBatchSummary
	if cfg == nil || cfg.Mode != LiveryStorageModeR2 {
		return summary, errors.New("未启用涂装 R2 存储模式")
	}
	if len(ordered) == 0 {
		return summary, nil
	}

	previewBase := cfg.EffectivePreviewBase()
	blobBase := cfg.EffectiveBlobBase()
	if previewBase == "" && blobBase == "" {
		return summary, errors.New("未配置涂装 CDN 分发域名（livery_public_base）")
	}

	baseVIPs := make(map[string][]string)
	uniqueVIPs := make(map[string]struct{})
	clients := make(map[string]*vipHTTPClientEntry)
	defer func() {
		for _, c := range clients {
			c.transport.CloseIdleConnections()
		}
	}()

	ensureBaseVIPs := func(base string) ([]string, error) {
		if base == "" {
			return nil, nil
		}
		if existing, ok := baseVIPs[base]; ok {
			return existing, nil
		}
		u, err := url.Parse(base)
		if err != nil {
			return nil, err
		}
		vips, err := DiscoverCDNVIPs(ctx, u.Host)
		if err != nil {
			return nil, err
		}
		for _, v := range vips {
			uniqueVIPs[v] = struct{}{}
			ck := base + "|" + v
			if _, ok := clients[ck]; !ok {
				entry, cErr := newPinnedVIPClient(base, v)
				if cErr == nil {
					clients[ck] = entry
				}
			}
		}
		baseVIPs[base] = vips
		if onDiscover != nil {
			onDiscover(base, vips)
		}
		return vips, nil
	}

	var targets []warmupProbeTarget
	for _, k := range ordered {
		base := previewBase
		signed := false
		if isLiveryBlobKey(k) {
			if blobBase == "" {
				continue
			}
			base = blobBase
			signed = cfg.CDNAuth.Type != CDNAuthNone && cfg.CDNAuth.SecretKey != ""
		} else if previewBase == "" {
			continue
		}
		vips, err := ensureBaseVIPs(base)
		if err != nil {
			return summary, err
		}
		rawURL := base + "/" + encodeObjectPath(k)
		for _, vip := range vips {
			targets = append(targets, warmupProbeTarget{
				key:    k,
				base:   base,
				vip:    vip,
				url:    rawURL,
				signed: signed,
			})
		}
	}

	summary.VIPCount = len(uniqueVIPs)
	summary.KeyCount = len(ordered)
	summary.Total = len(targets)
	if len(targets) == 0 {
		return summary, nil
	}

	jobs := make(chan warmupProbeTarget, len(targets))
	for _, t := range targets {
		jobs <- t
	}
	close(jobs)

	var mu sync.Mutex
	deadVIPs := make(map[string]bool)
	vipFailStreak := make(map[string]int)
	var wg sync.WaitGroup
	workers := min(warmupMaxWorkers, len(targets))
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range jobs {
				vk := t.base + "|" + t.vip
				mu.Lock()
				alreadyDead := deadVIPs[vk]
				mu.Unlock()
				if alreadyDead {
					mu.Lock()
					summary.Done++
					summary.Failed++
					mu.Unlock()
					if onStep != nil {
						onStep(t, false, errDeadVIPCircuitBroken)
					}
					continue
				}
				if waitGlobalWarmupPace(ctx) != nil {
					return
				}
				mu.Lock()
				alreadyDead = deadVIPs[vk]
				mu.Unlock()
				if alreadyDead {
					mu.Lock()
					summary.Done++
					summary.Failed++
					mu.Unlock()
					if onStep != nil {
						onStep(t, false, errDeadVIPCircuitBroken)
					}
					continue
				}
				entry := clients[vk]
				reqURL := t.url
				if t.signed {
					reqURL = SignCDNDownloadURL(reqURL, cfg.CDNAuth, time.Now())
				}
				alreadyHIT, fetched, pErr := warmSingleVIPURLWithBytes(ctx, entry, reqURL, 3)
				if errors.Is(pErr, context.Canceled) || errors.Is(pErr, context.DeadlineExceeded) {
					return
				}
				mu.Lock()
				summary.Done++
				summary.BytesFetched += fetched
				if pErr != nil {
					summary.Failed++
					if summary.VIPCount >= 6 && !strings.Contains(pErr.Error(), "429") {
						vipFailStreak[vk]++
						if vipFailStreak[vk] >= deadVIPStrikeThreshold {
							deadVIPs[vk] = true
						}
					}
				} else {
					delete(vipFailStreak, vk)
					if alreadyHIT {
						summary.HITCount++
					} else {
						summary.MissedCount++
						summary.Warmed++
					}
				}
				mu.Unlock()
				if onStep != nil {
					onStep(t, alreadyHIT, pErr)
				}
			}
		}()
	}
	wg.Wait()
	if summary.Done < summary.Total || ctx.Err() != nil {
		summary.Truncated = true
		if err := ctx.Err(); err != nil {
			return summary, fmt.Errorf("CDN 预热未完成 (%d/%d): %w", summary.Done, summary.Total, err)
		}
	}
	return summary, nil
}

func warmSingleVIPURL(ctx context.Context, entry *vipHTTPClientEntry, rawURL string) (bool, error) {
	hit, _, _, err := warmSingleVIPURLWithMetrics(ctx, entry, rawURL, 3)
	return hit, err
}

func warmSingleVIPURLWithAttempts(ctx context.Context, entry *vipHTTPClientEntry, rawURL string, maxAttempts int) (bool, error) {
	hit, _, _, err := warmSingleVIPURLWithMetrics(ctx, entry, rawURL, maxAttempts)
	return hit, err
}

func warmSingleVIPURLWithBytes(ctx context.Context, entry *vipHTTPClientEntry, rawURL string, maxAttempts int) (bool, int64, error) {
	hit, fetched, _, err := warmSingleVIPURLWithMetrics(ctx, entry, rawURL, maxAttempts)
	return hit, fetched, err
}

type warmProbeResult struct {
	IsHIT     bool
	L1ColdHIT bool // EdgeOne EO-Cache-Status: HIT without a valid Age header (L1 evicted, served via L2)
	Bytes     int64
	TTFB      time.Duration
}

func hasValidCacheAgeHeader(h http.Header) bool {
	raw := strings.TrimSpace(h.Get("Age"))
	if raw == "" {
		return false
	}
	v, err := strconv.Atoi(raw)
	return err == nil && v >= 0
}

// warmSingleVIPURLWithMetrics performs a full GET read to EOF (verifying Content-Length) and measures
// server TTFB excluding DNS/TCP/TLS setup via httptrace so fast domestic L2 MISSes can be distinguished
// from slow cross-Pacific R2 origin pulls.
func warmSingleVIPURLWithMetrics(ctx context.Context, entry *vipHTTPClientEntry, rawURL string, maxAttempts int) (bool, int64, time.Duration, error) {
	res, err := warmSingleVIPURLDetailed(ctx, entry, rawURL, maxAttempts)
	return res.IsHIT, res.Bytes, res.TTFB, err
}

func warmSingleVIPURLDetailed(ctx context.Context, entry *vipHTTPClientEntry, rawURL string, maxAttempts int) (warmProbeResult, error) {
	return warmSingleVIPURLMethod(ctx, entry, http.MethodGet, rawURL, maxAttempts, waitGlobalWarmupPace)
}

func warmSingleVIPURLMethod(
	ctx context.Context,
	entry *vipHTTPClientEntry,
	method, rawURL string,
	maxAttempts int,
	paceFn func(context.Context) error,
) (warmProbeResult, error) {
	var res warmProbeResult
	if entry == nil {
		return res, errors.New("VIP 客户端未就绪")
	}
	if method == "" {
		method = http.MethodGet
	}
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	if paceFn == nil {
		paceFn = waitGlobalWarmupPace
	}
	var lastErr error
	var lastStatus int
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			baseDelay := getWarmupRetryDelay()
			backoff := min(baseDelay, 1*time.Second)
			if lastStatus == http.StatusTooManyRequests {
				backoff = baseDelay * time.Duration(attempt)
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return res, ctx.Err()
			case <-timer.C:
			}
			if err := paceFn(ctx); err != nil {
				return res, err
			}
		}
		lastStatus = 0
		var wroteAt, firstByteAt time.Time
		trace := &httptrace.ClientTrace{
			WroteRequest: func(httptrace.WroteRequestInfo) {
				wroteAt = time.Now()
			},
			GotFirstResponseByte: func() {
				firstByteAt = time.Now()
			},
		}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), method, rawURL, nil)
		if err != nil {
			return res, err
		}
		req.Header.Set("User-Agent", "Paddock-CDN-Warmer/1.0")
		reqStart := time.Now()
		resp, err := entry.client.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			continue
		}
		if !firstByteAt.IsZero() && !wroteAt.IsZero() && !firstByteAt.Before(wroteAt) {
			res.TTFB = firstByteAt.Sub(wroteAt)
		} else {
			res.TTFB = time.Since(reqStart)
		}
		n, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, warmupRequestBodyLimit))
		res.Bytes += n
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusTooManyRequests {
			lastStatus = http.StatusTooManyRequests
			lastErr = errors.New("HTTP 429 预热受限")
			continue
		}
		if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
			lastStatus = resp.StatusCode
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return res, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if method != http.MethodHead && resp.ContentLength > 0 && n != resp.ContentLength {
			lastErr = fmt.Errorf("CDN 响应体不完整 (%d/%d B)", n, resp.ContentLength)
			continue
		}
		eoStatus := strings.ToUpper(strings.TrimSpace(resp.Header.Get("EO-Cache-Status")))
		xCache := strings.ToUpper(strings.TrimSpace(resp.Header.Get("X-Cache")))
		res.IsHIT = eoStatus == "HIT" || strings.HasPrefix(xCache, "HIT")
		// Empirically verified on EdgeOne across all 25 mainland VIPs: both GET and 0-byte HEAD return
		// EO-Cache-Status: HIT + valid Age for warm L1 disk entries, whereas L1-evicted L2-only HIT omits Age.
		res.L1ColdHIT = eoStatus == "HIT" && !hasValidCacheAgeHeader(resp.Header)
		return res, nil
	}
	if lastErr != nil {
		return res, lastErr
	}
	return res, errors.New("CDN 预热重试耗尽")
}

// QueryPublishedR2Keys lists all published R2 cover, slot preview, and optionally .aliv blob keys from Postgres.
func QueryPublishedR2Keys(ctx context.Context, pool *pgxpool.Pool, previewsOnly bool) ([]string, error) {
	return QueryWarmupKeepAliveR2Keys(ctx, pool, !previewsOnly, 0)
}

// QueryWarmupKeepAliveR2Keys returns published R2 covers/previews first and optionally up to maxBlobs
// popularity-ordered .aliv blobs (maxBlobs <= 0 returns all published blobs).
func QueryWarmupKeepAliveR2Keys(ctx context.Context, pool *pgxpool.Pool, includeBlobs bool, maxBlobs int) ([]string, error) {
	if pool == nil {
		return nil, errors.New("数据库未初始化")
	}
	var keys []string
	pRows, err := pool.Query(ctx, `
		SELECT cover_key FROM livery_packs
		WHERE cover_backend = 'r2' AND cover_key <> ''
		ORDER BY download_count DESC, updated_at DESC
	`)
	if err != nil {
		return nil, err
	}
	for pRows.Next() {
		var k string
		if pRows.Scan(&k) == nil {
			keys = append(keys, k)
		}
	}
	pRows.Close()

	iRows, err := pool.Query(ctx, `
		SELECT i.preview_key, i.blob_key
		FROM livery_items i
		LEFT JOIN livery_packs p ON p.id = i.pack_id
		WHERE i.storage_backend = 'r2'
		ORDER BY COALESCE(p.download_count, 0) DESC, i.updated_at DESC
	`)
	if err != nil {
		return nil, err
	}
	blobAdded := 0
	for iRows.Next() {
		var pk, bk string
		if iRows.Scan(&pk, &bk) == nil {
			if pk != "" {
				keys = append(keys, pk)
			}
			if includeBlobs && bk != "" && (maxBlobs <= 0 || blobAdded < maxBlobs) {
				keys = append(keys, bk)
				blobAdded++
			}
		}
	}
	iRows.Close()
	return PrioritizeWarmupKeys(keys), nil
}

// Start launches the admin full-library multi-VIP edge pre-warming task in the background.
func (w *LiveryCDNWarmupTask) Start(pool *pgxpool.Pool) error {
	ctx := context.Background()
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil {
		return err
	}
	if cfg == nil || cfg.Mode != LiveryStorageModeR2 {
		return errors.New("请先启用涂装 R2 存储模式后再预热")
	}
	if cfg.EffectivePreviewBase() == "" && cfg.EffectiveBlobBase() == "" {
		return errors.New("请先填写主力 CDN 分发域名（livery_public_base）并保存")
	}

	keys, err := QueryPublishedR2Keys(ctx, pool, false)
	if err != nil {
		return fmt.Errorf("查询已发布 R2 对象失败: %w", err)
	}
	if len(keys) == 0 {
		return errors.New("当前没有已迁移/已发布到 R2 的涂装对象可供预热")
	}

	w.mu.Lock()
	if w.status.Running {
		w.mu.Unlock()
		return errors.New("全网 CDN 多节点预热任务正在进行中")
	}
	w.status = LiveryTaskStatus{
		Running:   true,
		Phase:     "discovering",
		StartedAt: common.FormatBeijingFull(time.Now()),
		Logs:      []string{},
	}
	w.mu.Unlock()

	go w.run(cfg, keys)
	return nil
}

func (w *LiveryCDNWarmupTask) run(cfg *LiveryStorageConfig, keys []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	w.appendLog(fmt.Sprintf("开始探测国内 EdgeOne 多省市边缘 VIP，准备优先预热 %d 个 R2 对象（封面/预览优先）...", len(keys)))

	// Discover VIPs up front so total progress count is accurate immediately.
	base := cfg.EffectivePreviewBase()
	if base == "" {
		base = cfg.EffectiveBlobBase()
	}
	u, _ := url.Parse(base)
	vips, err := DiscoverCDNVIPs(ctx, u.Host)
	if err != nil {
		w.appendLog("边缘 VIP 探测失败: " + err.Error())
		w.mu.Lock()
		w.status.Failed = 1
		w.mu.Unlock()
		w.finish("error")
		return
	}

	w.mu.Lock()
	w.status.Total = len(keys) * len(vips)
	w.status.Phase = "warming"
	w.mu.Unlock()
	w.appendLog(fmt.Sprintf("已发现 %d 个国内边缘 VIP（%s），合计需校验/暖热 %d 个节点请求", len(vips), strings.Join(vips[:min(4, len(vips))], ", ")+"...", len(keys)*len(vips)))

	loggedKeys := make(map[string]struct{})
	var lkMu sync.Mutex

	summary, runErr := runWarmupKeys(
		ctx,
		cfg,
		keys,
		func(t warmupProbeTarget, alreadyHIT bool, stepErr error) {
			w.recordResult(alreadyHIT, stepErr != nil)
			lkMu.Lock()
			_, seen := loggedKeys[t.key]
			if !seen && (!alreadyHIT || stepErr != nil) {
				loggedKeys[t.key] = struct{}{}
			}
			lkMu.Unlock()
			if stepErr != nil {
				w.appendLog(fmt.Sprintf("[FAIL] %s @ %s: %v", t.key, t.vip, stepErr))
			} else if !seen && !alreadyHIT {
				w.appendLog(fmt.Sprintf("[WARMED] %s @ %s (MISS -> 已暖热缓存)", t.key, t.vip))
			}
		},
		func(_ string, discovered []string) {
			w.mu.Lock()
			if w.status.Total < len(keys)*len(discovered) {
				w.status.Total = len(keys) * len(discovered)
			}
			w.mu.Unlock()
		},
	)
	if runErr != nil {
		w.appendLog("预热执行中止: " + runErr.Error())
		w.finish("error")
		return
	}
	w.mu.Lock()
	if summary.Total > 0 {
		w.status.Total = summary.Total
	}
	w.mu.Unlock()
	w.appendLog(fmt.Sprintf("全网多节点预热完成：新触发回源暖热 %d 次 · 已命中 HIT %d 次 · 失败 %d 次", summary.Warmed, summary.HITCount, summary.Failed))
	if summary.Failed > 0 {
		w.finish("partial_error")
	} else {
		w.finish("done")
	}
}

// EnqueueLiveryPublishWarmup asynchronously warms newly published/migrated R2 keys across regional CDN VIPs.
func EnqueueLiveryPublishWarmup(pool *pgxpool.Pool, keys []string) {
	EnqueueLiveryPublishWarmupWithCover(pool, "", keys)
}

// EnqueueLiveryPublishWarmupTargets asynchronously retries ONLY specific tolerated non-dead (key, vip) pairs
// without re-sweeping already-HIT VIPs or hammering circuit-broken unreachable VIPs.
func EnqueueLiveryPublishWarmupTargets(pool *pgxpool.Pool, targets []WarmupRetryTarget) {
	if pool == nil || len(targets) == 0 {
		return
	}
	cloned := append([]WarmupRetryTarget(nil), targets...)
	cdnPublishBgWg.Add(1)
	go func() {
		defer cdnPublishBgWg.Done()
		cdnPublishWarmMu.Lock()
		if cdnPublishWarmPending >= 8 {
			cdnPublishWarmMu.Unlock()
			return
		}
		cdnPublishWarmPending++
		cdnPublishWarmMu.Unlock()
		defer func() {
			cdnPublishWarmMu.Lock()
			if cdnPublishWarmPending > 0 {
				cdnPublishWarmPending--
			}
			cdnPublishWarmMu.Unlock()
		}()

		cdnPublishExecMu.Lock()
		defer cdnPublishExecMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cfg, err := LoadLiveryStorageConfig(ctx, pool)
		if err != nil || cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
			return
		}
		clients := make(map[string]*vipHTTPClientEntry)
		defer func() {
			for _, c := range clients {
				c.transport.CloseIdleConnections()
			}
		}()
		warmed, alreadyHITCount, failed := 0, 0, 0
		now := time.Now()
		for _, tgt := range cloned {
			clean := strings.TrimLeft(strings.TrimSpace(tgt.Key), "/")
			vip := strings.TrimSpace(tgt.VIP)
			if clean == "" || vip == "" {
				continue
			}
			base := cfg.EffectivePreviewBase()
			signed := false
			if isLiveryBlobKey(clean) {
				base = cfg.EffectiveBlobBase()
				signed = cfg.CDNAuth.Type != CDNAuthNone && cfg.CDNAuth.SecretKey != ""
			}
			if base == "" {
				continue
			}
			ck := base + "|" + vip
			entry, ok := clients[ck]
			if !ok {
				entry, err = newPinnedVIPClient(base, vip)
				if err != nil {
					failed++
					continue
				}
				clients[ck] = entry
			}
			if waitGlobalWarmupPace(ctx) != nil {
				return
			}
			rawURL := base + "/" + encodeObjectPath(clean)
			if signed {
				rawURL = SignCDNDownloadURL(rawURL, cfg.CDNAuth, now)
			}
			hit, pErr := warmSingleVIPURL(ctx, entry, rawURL)
			if pErr != nil {
				failed++
			} else if hit {
				alreadyHITCount++
			} else {
				warmed++
			}
		}
		common.SysInfo("cdn-warmup", "targeted post-publish recovery done: targets=%d warmed=%d hit=%d failed=%d",
			len(cloned), warmed, alreadyHITCount, failed)
	}()
}

// EnqueueLiveryPublishWarmupWithCover asynchronously fans out any remaining EdgeOne VIPs
// and thumbnails in Cover -> .aliv -> Preview order without stalling downloads.
func EnqueueLiveryPublishWarmupWithCover(pool *pgxpool.Pool, coverKey string, keys []string) {
	if pool == nil || len(keys) == 0 {
		return
	}
	ordered := PrioritizePublishWarmupKeys(coverKey, keys)
	if len(ordered) == 0 {
		return
	}

	cdnPublishBgWg.Add(1)
	go func() {
		defer cdnPublishBgWg.Done()
		cdnPublishWarmMu.Lock()
		if cdnPublishWarmPending >= 8 {
			cdnPublishWarmMu.Unlock()
			return
		}
		cdnPublishWarmPending++
		cdnPublishWarmMu.Unlock()
		defer func() {
			cdnPublishWarmMu.Lock()
			if cdnPublishWarmPending > 0 {
				cdnPublishWarmPending--
			}
			cdnPublishWarmMu.Unlock()
		}()

		cdnPublishExecMu.Lock()
		defer cdnPublishExecMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		cfg, err := LoadLiveryStorageConfig(ctx, pool)
		if err != nil || cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
			return
		}
		if cfg.EffectivePreviewBase() == "" && cfg.EffectiveBlobBase() == "" {
			return
		}
		summary, err := runWarmupOrderedKeys(ctx, cfg, ordered, nil, nil)
		if err != nil {
			common.SysWarn("cdn-warmup", "publish auto-warmup failed: %v", err)
			return
		}
		common.SysInfo("cdn-warmup", "publish auto-warmup done: keys=%d vips=%d warmed=%d hit=%d failed=%d",
			len(ordered), summary.VIPCount, summary.Warmed, summary.HITCount, summary.Failed)
	}()
}

// waitWhilePublishOrManualActive yields keep-warm requests immediately whenever an approval
// publishing gate or manual full-library warmup is active so EdgeOne rate quota is never contested.
func waitWhilePublishOrManualActive(ctx context.Context) error {
	for IsPublishWarmupActive() || LiveryCDNWarmup.Status().Running {
		timer := time.NewTimer(1 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

type warmupRunOptions struct {
	method            string
	slowTTFBThreshold time.Duration
	paceFn            func(context.Context) error
	maxWorkers        int
	recordDeadVIPs    bool
}

// runFullGetWarmupOnVIPs executes strictly full GET reads to EOF (never HEAD or Range) against
// explicit per-base VIP lists, tracking fast_miss (<450ms, domestic L2 absorbed) vs slow_miss (>=450ms,
// likely cross-Pacific R2 origin pull) and slow HIT outliers to detect partial/evicted caches.
func runFullGetWarmupOnVIPs(
	ctx context.Context,
	cfg *LiveryStorageConfig,
	ordered []string,
	vipsByBase map[string][]string,
	slowTTFBThreshold time.Duration,
) (warmupBatchSummary, error) {
	return runWarmupOnVIPs(ctx, cfg, ordered, vipsByBase, warmupRunOptions{
		method:            http.MethodGet,
		slowTTFBThreshold: slowTTFBThreshold,
		paceFn:            waitGlobalWarmupPace,
		maxWorkers:        warmupMaxWorkers,
		recordDeadVIPs:    false,
	})
}

func runBgFullGetWarmupOnVIPs(
	ctx context.Context,
	cfg *LiveryStorageConfig,
	ordered []string,
	vipsByBase map[string][]string,
) (warmupBatchSummary, error) {
	return runWarmupOnVIPs(ctx, cfg, ordered, vipsByBase, warmupRunOptions{
		method:            http.MethodGet,
		slowTTFBThreshold: 0,
		paceFn:            waitBgWarmupPace,
		maxWorkers:        warmupBgMaxWorkers,
		recordDeadVIPs:    true,
	})
}

func runHeadCanaryOnVIPs(
	ctx context.Context,
	cfg *LiveryStorageConfig,
	ordered []string,
	vipsByBase map[string][]string,
) (warmupBatchSummary, error) {
	return runWarmupOnVIPs(ctx, cfg, ordered, vipsByBase, warmupRunOptions{
		method:            http.MethodHead,
		slowTTFBThreshold: 0,
		paceFn:            waitBgWarmupPace,
		maxWorkers:        warmupBgMaxWorkers,
		recordDeadVIPs:    true,
	})
}

func runWarmupOnVIPs(
	ctx context.Context,
	cfg *LiveryStorageConfig,
	ordered []string,
	vipsByBase map[string][]string,
	opts warmupRunOptions,
) (warmupBatchSummary, error) {
	var summary warmupBatchSummary
	if cfg == nil || cfg.Mode != LiveryStorageModeR2 {
		return summary, errors.New("未启用涂装 R2 存储模式")
	}
	if len(ordered) == 0 {
		return summary, nil
	}
	if opts.method == "" {
		opts.method = http.MethodGet
	}
	if opts.paceFn == nil {
		opts.paceFn = waitGlobalWarmupPace
	}
	if opts.maxWorkers <= 0 {
		opts.maxWorkers = warmupMaxWorkers
	}

	previewBase := cfg.EffectivePreviewBase()
	blobBase := cfg.EffectiveBlobBase()
	clients := make(map[string]*vipHTTPClientEntry)
	uniqueVIPs := make([]string, 0)
	uniqueSet := make(map[string]struct{})
	defer func() {
		for _, c := range clients {
			c.transport.CloseIdleConnections()
		}
	}()

	var targets []warmupProbeTarget
	for _, k := range ordered {
		base := previewBase
		signed := false
		if isLiveryBlobKey(k) {
			if blobBase == "" {
				continue
			}
			base = blobBase
			signed = cfg.CDNAuth.Type != CDNAuthNone && cfg.CDNAuth.SecretKey != ""
		} else if previewBase == "" {
			continue
		}
		vips := vipsByBase[base]
		if len(vips) == 0 {
			continue
		}
		rawURL := base + "/" + encodeObjectPath(k)
		for _, vip := range vips {
			if _, ok := uniqueSet[vip]; !ok {
				uniqueSet[vip] = struct{}{}
				uniqueVIPs = append(uniqueVIPs, vip)
			}
			ck := base + "|" + vip
			if _, ok := clients[ck]; !ok {
				if entry, cErr := newPinnedVIPClient(base, vip); cErr == nil {
					clients[ck] = entry
				}
			}
			if _, ok := clients[ck]; ok {
				targets = append(targets, warmupProbeTarget{
					key:    k,
					base:   base,
					vip:    vip,
					url:    rawURL,
					signed: signed,
				})
			}
		}
	}

	slices.Sort(uniqueVIPs)
	summary.VIPCount = len(uniqueVIPs)
	summary.VIPs = uniqueVIPs
	summary.KeyCount = len(ordered)
	summary.Total = len(targets)
	if len(targets) == 0 {
		return summary, nil
	}

	jobs := make(chan warmupProbeTarget, len(targets))
	for _, t := range targets {
		jobs <- t
	}
	close(jobs)

	var mu sync.Mutex
	deadVIPs := make(map[string]bool)
	vipFailStreak := make(map[string]int)
	vip429Streak := make(map[string]int)
	missedVIPSet := make(map[string]struct{})
	l1ColdVIPSet := make(map[string]struct{})
	slowVIPCounts := make(map[string]int)
	slowVIPSet := make(map[string]struct{})
	strikeLimit := deadVIPStrikeThreshold
	if summary.VIPCount < 6 {
		strikeLimit = warmupRescueStrikeThreshold
	}
	var wg sync.WaitGroup
	workers := min(opts.maxWorkers, len(targets))
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range jobs {
				vk := t.base + "|" + t.vip
				mu.Lock()
				alreadyDead := deadVIPs[vk]
				mu.Unlock()
				if alreadyDead {
					mu.Lock()
					summary.Done++
					summary.SkippedDead++
					mu.Unlock()
					continue
				}
				if waitWhilePublishOrManualActive(ctx) != nil || opts.paceFn(ctx) != nil {
					return
				}
				mu.Lock()
				alreadyDead = deadVIPs[vk]
				mu.Unlock()
				if alreadyDead {
					mu.Lock()
					summary.Done++
					summary.SkippedDead++
					mu.Unlock()
					continue
				}
				entry := clients[vk]
				reqURL := t.url
				if t.signed {
					reqURL = SignCDNDownloadURL(reqURL, cfg.CDNAuth, time.Now())
				}
				probe, pErr := warmSingleVIPURLMethod(ctx, entry, opts.method, reqURL, 2, opts.paceFn)
				if errors.Is(pErr, context.Canceled) || errors.Is(pErr, context.DeadlineExceeded) {
					return
				}

				mu.Lock()
				summary.Done++
				summary.BytesFetched += probe.Bytes
				if pErr != nil {
					summary.Failed++
					if strings.Contains(pErr.Error(), "429") {
						vip429Streak[vk]++
						if vip429Streak[vk] >= warmup429StrikeThreshold {
							deadVIPs[vk] = true
						}
					} else {
						vipFailStreak[vk]++
						if vipFailStreak[vk] >= strikeLimit {
							deadVIPs[vk] = true
							if opts.recordDeadVIPs {
								markBgVIPDead(t.vip, time.Now())
							}
						}
					}
				} else {
					delete(vipFailStreak, vk)
					delete(vip429Streak, vk)
					if probe.IsHIT {
						summary.HITCount++
						if probe.L1ColdHIT {
							summary.L1ColdHITCount++
							l1ColdVIPSet[t.vip] = struct{}{}
						} else if opts.slowTTFBThreshold > 0 && probe.TTFB >= opts.slowTTFBThreshold {
							slowVIPCounts[t.vip]++
							if slowVIPCounts[t.vip] >= warmupCanarySlowMinHits || probe.TTFB >= opts.slowTTFBThreshold*2 {
								slowVIPSet[t.vip] = struct{}{}
							}
						}
					} else {
						summary.MissedCount++
						if opts.method != http.MethodHead {
							summary.Warmed++
						}
						summary.MissTTFBTotal += probe.TTFB
						missedVIPSet[t.vip] = struct{}{}
						if probe.TTFB >= warmupFastMissThreshold {
							summary.SlowMissCount++
						} else {
							summary.FastMissCount++
						}
					}
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	for v := range missedVIPSet {
		summary.MissedVIPs = append(summary.MissedVIPs, v)
	}
	for v := range l1ColdVIPSet {
		summary.L1ColdVIPs = append(summary.L1ColdVIPs, v)
	}
	for v := range slowVIPSet {
		summary.SlowHITVIPs = append(summary.SlowHITVIPs, v)
	}
	slices.Sort(summary.MissedVIPs)
	slices.Sort(summary.L1ColdVIPs)
	slices.Sort(summary.SlowHITVIPs)
	if summary.Done < summary.Total || ctx.Err() != nil {
		summary.Truncated = true
		if err := ctx.Err(); err != nil {
			return summary, fmt.Errorf("CDN 保活未完成 (%d/%d): %w", summary.Done, summary.Total, err)
		}
	}
	return summary, nil
}

// selectCanaryKeys chooses up to 8 real objects covering oldest cold previews, oldest cold .aliv blobs,
// hot/recent .aliv blobs, and rotating .aliv cursor entries to detect L2 eviction early via full GET.
func selectCanaryKeys(previews, blobs []string, cursor *int, perKind int) []string {
	if perKind <= 0 {
		perKind = warmupCanaryPerKind
	}
	seen := make(map[string]struct{})
	out := make([]string, 0, perKind*4)
	add := func(k string) {
		clean := strings.TrimLeft(strings.TrimSpace(k), "/")
		if clean == "" {
			return
		}
		if _, dup := seen[clean]; dup {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	// Oldest cold previews (tail of popularity-desc list)
	for i := len(previews) - 1; i >= 0 && i >= len(previews)-perKind; i-- {
		add(previews[i])
	}
	// Oldest cold .aliv blobs (most likely to hit LRU eviction first)
	for i := len(blobs) - 1; i >= 0 && i >= len(blobs)-perKind; i-- {
		add(blobs[i])
	}
	// Hottest/newest .aliv blobs (detect wide node resets or carrier drops)
	for i := 0; i < len(blobs) && i < perKind; i++ {
		add(blobs[i])
	}
	// Rotating cursor .aliv blobs (eventually exercises every blob as a canary)
	if len(blobs) > 0 {
		start := 0
		if cursor != nil {
			start = (*cursor) % len(blobs)
			if start < 0 {
				start = 0
			}
		}
		for i := 0; i < perKind && i < len(blobs); i++ {
			add(blobs[(start+i)%len(blobs)])
		}
		if cursor != nil {
			*cursor = (start + perKind) % len(blobs)
		}
	}
	return out
}

func queryKeepWarmPreviewsAndBlobs(ctx context.Context, pool *pgxpool.Pool) (previews []string, blobs []string, blobSizes map[string]int64, err error) {
	if pool == nil {
		return nil, nil, nil, errors.New("数据库未初始化")
	}
	blobSizes = make(map[string]int64)
	pRows, qErr := pool.Query(ctx, `
		SELECT cover_key FROM livery_packs
		WHERE cover_backend = 'r2' AND cover_key <> ''
		ORDER BY download_count DESC, updated_at DESC
	`)
	if qErr != nil {
		return nil, nil, nil, qErr
	}
	for pRows.Next() {
		var k string
		if pRows.Scan(&k) == nil {
			previews = append(previews, k)
		}
	}
	pRows.Close()

	iRows, qErr := pool.Query(ctx, `
		SELECT i.preview_key, i.blob_key, COALESCE(i.blob_size, 0)
		FROM livery_items i
		LEFT JOIN livery_packs p ON p.id = i.pack_id
		WHERE i.storage_backend = 'r2'
		ORDER BY COALESCE(p.download_count, 0) DESC, i.updated_at DESC
	`)
	if qErr != nil {
		return nil, nil, nil, qErr
	}
	seenBlob := make(map[string]struct{})
	for iRows.Next() {
		var pk, bk string
		var sz int64
		if iRows.Scan(&pk, &bk, &sz) == nil {
			if pk != "" {
				previews = append(previews, pk)
			}
			cleanBk := strings.TrimLeft(strings.TrimSpace(bk), "/")
			if cleanBk != "" {
				if _, dup := seenBlob[cleanBk]; !dup {
					seenBlob[cleanBk] = struct{}{}
					blobs = append(blobs, cleanBk)
					blobSizes[cleanBk] = max(0, sz)
				}
			}
		}
	}
	iRows.Close()
	previews = PrioritizeWarmupKeys(previews)
	return previews, blobs, blobSizes, nil
}

func buildRotatingKeysFromCatalog(previews, blobs []string, blobSizes map[string]int64, vipCount int, maxTotalBytes int64, cursor *int) []string {
	ordered := make([]string, 0, len(previews)+len(blobs))
	ordered = append(ordered, previews...)
	if len(blobs) == 0 {
		return ordered
	}
	if maxTotalBytes <= 0 || vipCount <= 0 {
		return append(ordered, blobs...)
	}
	perVIPBudget := max(int64(1), maxTotalBytes/int64(vipCount))
	start := 0
	if cursor != nil {
		start = (*cursor) % len(blobs)
		if start < 0 {
			start = 0
		}
	}
	var used int64
	added := 0
	for added < len(blobs) {
		bk := blobs[(start+added)%len(blobs)]
		sz := blobSizes[bk]
		if added > 0 && used+sz > perVIPBudget {
			break
		}
		ordered = append(ordered, bk)
		used += sz
		added++
	}
	if cursor != nil {
		if added >= len(blobs) {
			*cursor = 0
		} else {
			*cursor = (start + added) % len(blobs)
		}
	}
	return ordered
}

// buildRotatingKeepWarmKeys returns all covers/previews plus a contiguous slice of .aliv blobs
// that fits inside maxTotalBytes across vipCount VIPs, advancing *cursor so even multi-GB libraries
// rotate cleanly through every single blob without hard-dropping cold items.
func buildRotatingKeepWarmKeys(ctx context.Context, pool *pgxpool.Pool, vipCount int, maxTotalBytes int64, cursor *int) ([]string, error) {
	previews, blobs, blobSizes, err := queryKeepWarmPreviewsAndBlobs(ctx, pool)
	if err != nil {
		return nil, err
	}
	return buildRotatingKeysFromCatalog(previews, blobs, blobSizes, vipCount, maxTotalBytes, cursor), nil
}

func resolveAllMainlandKeepWarmVIPMap(ctx context.Context, cfg *LiveryStorageConfig) (map[string][]string, int, error) {
	vipsByBase := make(map[string][]string)
	uniqueSet := make(map[string]struct{})
	load := func(base string) error {
		if base == "" {
			return nil
		}
		if _, exists := vipsByBase[base]; exists {
			return nil
		}
		u, err := url.Parse(base)
		if err != nil {
			return err
		}
		all, err := DiscoverAllMainlandVIPs(ctx, u.Host)
		if err != nil {
			return err
		}
		if len(all) == 0 {
			return nil
		}
		vipsByBase[base] = all
		for _, v := range all {
			uniqueSet[v] = struct{}{}
		}
		return nil
	}
	if err := load(cfg.EffectivePreviewBase()); err != nil {
		return nil, 0, err
	}
	if err := load(cfg.EffectiveBlobBase()); err != nil {
		return nil, 0, err
	}
	return vipsByBase, len(uniqueSet), nil
}

func resolveKeepWarmVIPMap(ctx context.Context, cfg *LiveryStorageConfig, useCore bool, maxCore int) (map[string][]string, int, error) {
	vipsByBase := make(map[string][]string)
	uniqueSet := make(map[string]struct{})
	load := func(base string) error {
		if base == "" {
			return nil
		}
		if _, exists := vipsByBase[base]; exists {
			return nil
		}
		u, err := url.Parse(base)
		if err != nil {
			return err
		}
		core, edge, err := DiscoverCoreAndEdgeVIPs(ctx, u.Host, maxCore)
		if err != nil {
			return err
		}
		chosen := core
		if !useCore {
			chosen = edge
		}
		if len(chosen) == 0 {
			return nil
		}
		vipsByBase[base] = chosen
		for _, v := range chosen {
			uniqueSet[v] = struct{}{}
		}
		return nil
	}
	if err := load(cfg.EffectivePreviewBase()); err != nil {
		return nil, 0, err
	}
	if err := load(cfg.EffectiveBlobBase()); err != nil {
		return nil, 0, err
	}
	return vipsByBase, len(uniqueSet), nil
}

type tieredBlobRow struct {
	PackID        string
	BlobKey       string
	Size          int64
	DownloadCount int64
	PackUpdatedAt time.Time
	ItemUpdatedAt time.Time
}

type tieredKeepWarmCatalog struct {
	Previews  []string
	HotBlobs  []string
	TailBlobs []string
	AllBlobs  []string
	BlobSizes map[string]int64
}

// classifyTieredBlobs splits published .aliv blobs into Hot (top N packs by popularity OR updated within recentWindow)
// and Tail (remaining long-tail packs) while deduplicating blob keys and preserving popularity-descending order.
func classifyTieredBlobs(rows []tieredBlobRow, now time.Time, hotPackTopN int, recentWindow time.Duration) (hotBlobs, tailBlobs, allBlobs []string, blobSizes map[string]int64) {
	blobSizes = make(map[string]int64, len(rows))
	if hotPackTopN <= 0 {
		hotPackTopN = warmupHotPackTopN
	}
	cutoff := now.Add(-recentWindow)

	type packRank struct {
		packID    string
		downloads int64
		updatedAt time.Time
	}
	packMap := make(map[string]packRank)
	for _, r := range rows {
		pid := strings.TrimSpace(r.PackID)
		if pid == "" {
			continue
		}
		cur, ok := packMap[pid]
		if !ok || r.DownloadCount > cur.downloads || (r.DownloadCount == cur.downloads && r.PackUpdatedAt.After(cur.updatedAt)) {
			packMap[pid] = packRank{packID: pid, downloads: r.DownloadCount, updatedAt: r.PackUpdatedAt}
		}
	}
	ranked := make([]packRank, 0, len(packMap))
	for _, pr := range packMap {
		ranked = append(ranked, pr)
	}
	slices.SortFunc(ranked, func(a, b packRank) int {
		if a.downloads != b.downloads {
			if a.downloads > b.downloads {
				return -1
			}
			return 1
		}
		if !a.updatedAt.Equal(b.updatedAt) {
			if a.updatedAt.After(b.updatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.packID, b.packID)
	})

	hotPacks := make(map[string]bool, min(hotPackTopN, len(ranked)))
	for i := 0; i < len(ranked) && i < hotPackTopN; i++ {
		hotPacks[ranked[i].packID] = true
	}

	seen := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		clean := strings.TrimLeft(strings.TrimSpace(r.BlobKey), "/")
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		blobSizes[clean] = max(0, r.Size)
		allBlobs = append(allBlobs, clean)

		isRecent := recentWindow > 0 && ((!r.PackUpdatedAt.IsZero() && !r.PackUpdatedAt.Before(cutoff)) ||
			(!r.ItemUpdatedAt.IsZero() && !r.ItemUpdatedAt.Before(cutoff)))
		if hotPacks[strings.TrimSpace(r.PackID)] || isRecent {
			hotBlobs = append(hotBlobs, clean)
		} else {
			tailBlobs = append(tailBlobs, clean)
		}
	}
	return hotBlobs, tailBlobs, allBlobs, blobSizes
}

func queryKeepWarmTieredCatalog(ctx context.Context, pool *pgxpool.Pool, now time.Time) (tieredKeepWarmCatalog, error) {
	var cat tieredKeepWarmCatalog
	if pool == nil {
		return cat, errors.New("数据库未初始化")
	}
	var previews []string
	pRows, qErr := pool.Query(ctx, `
		SELECT cover_key FROM livery_packs
		WHERE cover_backend = 'r2' AND cover_key <> ''
		ORDER BY download_count DESC, updated_at DESC
	`)
	if qErr != nil {
		return cat, qErr
	}
	for pRows.Next() {
		var k string
		if pRows.Scan(&k) == nil {
			previews = append(previews, k)
		}
	}
	pRows.Close()

	iRows, qErr := pool.Query(ctx, `
		SELECT COALESCE(i.pack_id::text, ''), i.preview_key, i.blob_key, COALESCE(i.blob_size, 0),
		       COALESCE(p.download_count, 0), COALESCE(p.updated_at, i.updated_at), i.updated_at
		FROM livery_items i
		LEFT JOIN livery_packs p ON p.id = i.pack_id
		WHERE i.storage_backend = 'r2'
		ORDER BY COALESCE(p.download_count, 0) DESC, COALESCE(p.updated_at, i.updated_at) DESC, i.updated_at DESC
	`)
	if qErr != nil {
		return cat, qErr
	}
	var blobRows []tieredBlobRow
	for iRows.Next() {
		var packID, pk, bk string
		var sz, dl int64
		var packUpd, itemUpd time.Time
		if iRows.Scan(&packID, &pk, &bk, &sz, &dl, &packUpd, &itemUpd) == nil {
			if pk != "" {
				previews = append(previews, pk)
			}
			if bk != "" {
				blobRows = append(blobRows, tieredBlobRow{
					PackID:        packID,
					BlobKey:       bk,
					Size:          sz,
					DownloadCount: dl,
					PackUpdatedAt: packUpd,
					ItemUpdatedAt: itemUpd,
				})
			}
		}
	}
	iRows.Close()

	cat.Previews = PrioritizeWarmupKeys(previews)
	cat.HotBlobs, cat.TailBlobs, cat.AllBlobs, cat.BlobSizes = classifyTieredBlobs(blobRows, now, warmupHotPackTopN, warmupHotRecentWindow)
	return cat, nil
}

// isKeepWarmQuietHoursBeijing reports whether t falls inside the empirical 03:00-06:59 CST dead-zone
// (only 2.2% of downloads / 0.27% of market views; 00:00-02:59 remains active).
func isKeepWarmQuietHoursBeijing(t time.Time) bool {
	h := t.In(common.BeijingTZ).Hour()
	return h >= warmupQuietStartHourCST && h < warmupQuietEndHourCST
}

// pickDueVIPsLRU selects up to maxPick VIPs whose last refresh is missing or older than maxAge,
// ordered stalest-first with deterministic IP tie-breaking (immune to dynamic VIP list resizing).
func pickDueVIPsLRU(allVIPs []string, lastWarm map[string]time.Time, now time.Time, maxAge time.Duration, maxPick int, preferExclude map[string]bool) []string {
	if len(allVIPs) == 0 || maxPick <= 0 {
		return nil
	}
	unique := make([]string, 0, len(allVIPs))
	seen := make(map[string]struct{}, len(allVIPs))
	for _, v := range allVIPs {
		clean := strings.TrimSpace(v)
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		unique = append(unique, clean)
	}
	type cand struct {
		vip      string
		never    bool
		last     time.Time
		excluded bool
	}
	var due []cand
	for _, v := range unique {
		last, ok := lastWarm[v]
		if !ok || last.IsZero() || now.Sub(last) >= maxAge {
			due = append(due, cand{
				vip:      v,
				never:    !ok || last.IsZero(),
				last:     last,
				excluded: preferExclude != nil && preferExclude[v],
			})
		}
	}
	if len(due) == 0 {
		return nil
	}
	slices.SortFunc(due, func(a, b cand) int {
		if a.excluded != b.excluded {
			if !a.excluded {
				return -1
			}
			return 1
		}
		if a.never != b.never {
			if a.never {
				return -1
			}
			return 1
		}
		if !a.last.Equal(b.last) {
			if a.last.Before(b.last) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.vip, b.vip)
	})
	limit := min(maxPick, len(due))
	out := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		out = append(out, due[i].vip)
	}
	return out
}

// seedInitialStaggeredWarmTimes spreads already-healthy VIPs evenly across past [0, refreshAge) slots
// after a cold restart so steady-state rotation smoothly refreshes ~1 VIP per tick with zero boot spike.
func seedInitialStaggeredWarmTimes(
	allVIPs []string,
	unhealthy map[string]bool,
	now time.Time,
	hotAge, tailAge time.Duration,
	lastHot, lastTail map[string]time.Time,
) {
	sorted := make([]string, 0, len(allVIPs))
	seen := make(map[string]struct{}, len(allVIPs))
	for _, v := range allVIPs {
		clean := strings.TrimSpace(v)
		if clean == "" || (unhealthy != nil && unhealthy[clean]) {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		sorted = append(sorted, clean)
	}
	slices.Sort(sorted)
	n := len(sorted)
	if n == 0 {
		return
	}
	for i, v := range sorted {
		// Spread strictly inside (0, refreshAge) so every healthy VIP becomes due smoothly within the first cycle.
		frac := float64(n-i) / float64(n+1)
		if lastHot != nil {
			if _, exists := lastHot[v]; !exists {
				lastHot[v] = now.Add(-time.Duration(frac * float64(hotAge)))
			}
		}
		if lastTail != nil {
			if _, exists := lastTail[v]; !exists {
				lastTail[v] = now.Add(-time.Duration(frac * float64(tailAge)))
			}
		}
	}
}

func uniqueSortedVIPsFromMap(vipsByBase map[string][]string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, list := range vipsByBase {
		for _, v := range list {
			if _, dup := seen[v]; !dup {
				seen[v] = struct{}{}
				out = append(out, v)
			}
		}
	}
	slices.Sort(out)
	return out
}

func dynamicKeepWarmTimeout(keyCount, vipCount int, minDur time.Duration) time.Duration {
	return dynamicKeepWarmTimeoutWithPace(keyCount, vipCount, getWarmupPacingInterval(), minDur)
}

func dynamicKeepWarmTimeoutWithPace(keyCount, vipCount int, pace, minDur time.Duration) time.Duration {
	if keyCount <= 0 || vipCount <= 0 {
		return minDur
	}
	if pace <= 0 {
		pace = time.Millisecond
	}
	estimated := time.Duration(keyCount*vipCount)*pace*2 + 10*time.Minute
	if estimated < minDur {
		return minDur
	}
	return estimated
}

func filterVIPMap(vipsByBase map[string][]string, allow map[string]bool) map[string][]string {
	out := make(map[string][]string, len(vipsByBase))
	for base, list := range vipsByBase {
		var kept []string
		for _, v := range list {
			if allow[v] {
				kept = append(kept, v)
			}
		}
		if len(kept) > 0 {
			out[base] = kept
		}
	}
	return out
}

func countUniqueVIPsInMap(vipsByBase map[string][]string) int {
	seen := make(map[string]struct{})
	for _, list := range vipsByBase {
		for _, v := range list {
			seen[v] = struct{}{}
		}
	}
	return len(seen)
}

func runCanaryAndRescueOnVIPMap(
	ctx context.Context,
	cfg *LiveryStorageConfig,
	previews, blobs []string,
	blobSizes map[string]int64,
	vipsByBase map[string][]string,
	canaryCursor, fullCursor *int,
	lastRescue map[string]time.Time,
	now time.Time,
) (warmupBatchSummary, error) {
	perKind := warmupCanaryPerKind
	if countUniqueVIPsInMap(vipsByBase) > warmupCoreVIPCount {
		perKind = warmupCanaryAllVIPPerKind
	}
	canaryKeys := selectCanaryKeys(previews, blobs, canaryCursor, perKind)
	canarySummary, err := runFullGetWarmupOnVIPs(ctx, cfg, canaryKeys, vipsByBase, warmupCanarySlowTTFB)
	if err != nil {
		return canarySummary, err
	}

	needRescue := make(map[string]bool)
	for _, v := range canarySummary.MissedVIPs {
		needRescue[v] = true
	}
	for _, v := range canarySummary.L1ColdVIPs {
		needRescue[v] = true
	}
	for _, v := range canarySummary.SlowHITVIPs {
		needRescue[v] = true
	}
	var rescueList []string
	for v := range needRescue {
		if lastRescue != nil {
			if prev, ok := lastRescue[v]; ok && now.Sub(prev) < warmupRescueCooldown {
				continue
			}
			lastRescue[v] = now
		}
		rescueList = append(rescueList, v)
	}
	slices.Sort(rescueList)
	if len(rescueList) == 0 {
		return canarySummary, nil
	}

	rescueAllow := make(map[string]bool, len(rescueList))
	for _, v := range rescueList {
		rescueAllow[v] = true
	}
	rescueMap := filterVIPMap(vipsByBase, rescueAllow)
	rescueBudget := max(warmupCoreFullMaxBytes, int64(len(rescueList))*int64(512*1024*1024))
	if rescueBudget > warmupAllFullMaxBytes {
		rescueBudget = warmupAllFullMaxBytes
	}
	rescueKeys := buildRotatingKeysFromCatalog(previews, blobs, blobSizes, len(rescueList), rescueBudget, fullCursor)
	rescueSummary, rErr := runFullGetWarmupOnVIPs(ctx, cfg, rescueKeys, rescueMap, 0)

	// Merge canary + rescue metrics for unified observability logging.
	canarySummary.KeyCount += rescueSummary.KeyCount
	canarySummary.Total += rescueSummary.Total
	canarySummary.Done += rescueSummary.Done
	canarySummary.HITCount += rescueSummary.HITCount
	canarySummary.L1ColdHITCount += rescueSummary.L1ColdHITCount
	canarySummary.MissedCount += rescueSummary.MissedCount
	canarySummary.FastMissCount += rescueSummary.FastMissCount
	canarySummary.SlowMissCount += rescueSummary.SlowMissCount
	canarySummary.MissTTFBTotal += rescueSummary.MissTTFBTotal
	canarySummary.Warmed += rescueSummary.Warmed
	canarySummary.Failed += rescueSummary.Failed
	canarySummary.SkippedDead += rescueSummary.SkippedDead
	canarySummary.BytesFetched += rescueSummary.BytesFetched
	canarySummary.Truncated = canarySummary.Truncated || rescueSummary.Truncated
	canarySummary.RescuedAnchors = rescueList
	return canarySummary, rErr
}

// runHeadCanaryAndHotRescueOnVIPMap performs zero-body HEAD probes across all mainland VIPs to inspect
// EdgeOne EO-Cache-Status + Age headers, and triggers scoped full-GET rescue (all previews + Hot .aliv)
// ONLY for VIPs that actually returned MISS or L1ColdHIT (never on transient SlowHIT jitter).
func runHeadCanaryAndHotRescueOnVIPMap(
	ctx context.Context,
	cfg *LiveryStorageConfig,
	cat tieredKeepWarmCatalog,
	vipsByBase map[string][]string,
	canaryCursor *int,
	lastRescue map[string]time.Time,
	lastHotWarm map[string]time.Time,
	now time.Time,
) (warmupBatchSummary, error) {
	perKind := warmupCanaryPerKind
	if countUniqueVIPsInMap(vipsByBase) > warmupCoreVIPCount {
		perKind = warmupCanaryAllVIPPerKind
	}
	probeBlobs := cat.HotBlobs
	if len(probeBlobs) == 0 {
		probeBlobs = cat.AllBlobs
	}
	canaryKeys := selectCanaryKeys(cat.Previews, probeBlobs, canaryCursor, perKind)
	canarySummary, err := runHeadCanaryOnVIPs(ctx, cfg, canaryKeys, vipsByBase)
	if err != nil {
		return canarySummary, err
	}

	needRescue := make(map[string]bool)
	for _, v := range canarySummary.MissedVIPs {
		needRescue[v] = true
	}
	for _, v := range canarySummary.L1ColdVIPs {
		needRescue[v] = true
	}
	var candidates []string
	for v := range needRescue {
		if lastRescue != nil {
			if prev, ok := lastRescue[v]; ok && now.Sub(prev) < warmupRescueCooldown {
				continue
			}
		}
		candidates = append(candidates, v)
	}
	slices.Sort(candidates)
	if len(candidates) == 0 {
		return canarySummary, nil
	}
	if len(candidates) > warmupMaxRescueVIPsPerTick {
		candidates = candidates[:warmupMaxRescueVIPsPerTick]
	}
	if lastRescue != nil {
		for _, v := range candidates {
			lastRescue[v] = now
		}
	}

	rescueAllow := make(map[string]bool, len(candidates))
	for _, v := range candidates {
		rescueAllow[v] = true
	}
	rescueMap := filterVIPMap(vipsByBase, rescueAllow)
	rescueKeys := make([]string, 0, len(cat.Previews)+len(probeBlobs))
	rescueKeys = append(rescueKeys, cat.Previews...)
	rescueKeys = append(rescueKeys, probeBlobs...)
	rescueSummary, rErr := runBgFullGetWarmupOnVIPs(ctx, cfg, rescueKeys, rescueMap)

	// Mark rescued VIPs as freshly Hot-warmed so the scheduled LRU rotation does not immediately re-warm them.
	if rErr == nil && !rescueSummary.Truncated && lastHotWarm != nil {
		for _, v := range candidates {
			if !isBgVIPCoolingDead(v, now) {
				lastHotWarm[v] = now
			}
		}
	}

	canarySummary.KeyCount += rescueSummary.KeyCount
	canarySummary.Total += rescueSummary.Total
	canarySummary.Done += rescueSummary.Done
	canarySummary.HITCount += rescueSummary.HITCount
	canarySummary.L1ColdHITCount += rescueSummary.L1ColdHITCount
	canarySummary.MissedCount += rescueSummary.MissedCount
	canarySummary.FastMissCount += rescueSummary.FastMissCount
	canarySummary.SlowMissCount += rescueSummary.SlowMissCount
	canarySummary.MissTTFBTotal += rescueSummary.MissTTFBTotal
	canarySummary.Warmed += rescueSummary.Warmed
	canarySummary.Failed += rescueSummary.Failed
	canarySummary.SkippedDead += rescueSummary.SkippedDead
	canarySummary.BytesFetched += rescueSummary.BytesFetched
	canarySummary.Truncated = canarySummary.Truncated || rescueSummary.Truncated
	canarySummary.RescuedAnchors = candidates
	return canarySummary, rErr
}

// RunKeepWarmHeadCanaryCycle runs a zero-body HEAD sweep over all healthy mainland VIPs and
// rescues any truly MISS / L1-cold VIP with Hot objects (previews + Hot .aliv) via full GET.
func RunKeepWarmHeadCanaryCycle(
	ctx context.Context,
	pool *pgxpool.Pool,
	canaryCursor *int,
	lastRescue, lastHotWarm map[string]time.Time,
	now time.Time,
) (warmupBatchSummary, bool, error) {
	var zero warmupBatchSummary
	if pool == nil || LiveryCDNWarmup.Status().Running || IsPublishWarmupActive() {
		return zero, false, nil
	}
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil || cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
		return zero, false, err
	}
	if cfg.EffectivePreviewBase() == "" && cfg.EffectiveBlobBase() == "" {
		return zero, false, nil
	}
	vipsByBase, vipCount, vErr := resolveAllMainlandKeepWarmVIPMap(ctx, cfg)
	if vErr != nil || vipCount == 0 {
		return zero, false, vErr
	}
	vipsByBase, _ = filterCoolingDeadVIPs(vipsByBase, now)
	vipCount = countUniqueVIPsInMap(vipsByBase)
	if vipCount == 0 {
		return zero, false, nil
	}
	cat, qErr := queryKeepWarmTieredCatalog(ctx, pool, now)
	if qErr != nil || (len(cat.Previews) == 0 && len(cat.AllBlobs) == 0) {
		return zero, false, qErr
	}
	maxKeys := len(cat.Previews) + len(cat.HotBlobs) + 4
	runTimeout := dynamicKeepWarmTimeoutWithPace(maxKeys, max(vipCount, warmupMaxRescueVIPsPerTick), getBgWarmupPacingInterval(), 15*time.Minute)
	runCtx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	summary, wErr := runHeadCanaryAndHotRescueOnVIPMap(runCtx, cfg, cat, vipsByBase, canaryCursor, lastRescue, lastHotWarm, now)
	return summary, true, wErr
}

// RunBootHeadProbeAndSeed replaces the heavy 6.9 GB unconditional boot full-sweep: it runs a 0-byte HEAD
// probe across all mainland VIPs, staggers already-warm VIPs evenly across the LRU schedule, and only
// executes full-GET Hot rescue on VIPs that actually report MISS or missing Age.
func RunBootHeadProbeAndSeed(
	ctx context.Context,
	pool *pgxpool.Pool,
	canaryCursor *int,
	lastRescue, lastHotWarm, lastTailWarm map[string]time.Time,
	now time.Time,
) (warmupBatchSummary, bool, error) {
	var zero warmupBatchSummary
	if pool == nil || LiveryCDNWarmup.Status().Running || IsPublishWarmupActive() {
		return zero, false, nil
	}
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil || cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
		return zero, false, err
	}
	if cfg.EffectivePreviewBase() == "" && cfg.EffectiveBlobBase() == "" {
		return zero, false, nil
	}
	vipsByBase, vipCount, vErr := resolveAllMainlandKeepWarmVIPMap(ctx, cfg)
	if vErr != nil || vipCount == 0 {
		return zero, false, vErr
	}
	cat, qErr := queryKeepWarmTieredCatalog(ctx, pool, now)
	if qErr != nil || (len(cat.Previews) == 0 && len(cat.AllBlobs) == 0) {
		return zero, false, qErr
	}
	maxKeys := len(cat.Previews) + len(cat.HotBlobs) + 4
	runTimeout := dynamicKeepWarmTimeoutWithPace(maxKeys, max(vipCount, warmupMaxRescueVIPsPerTick), getBgWarmupPacingInterval(), 15*time.Minute)
	runCtx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()

	summary, wErr := runHeadCanaryAndHotRescueOnVIPMap(runCtx, cfg, cat, vipsByBase, canaryCursor, lastRescue, lastHotWarm, now)
	unhealthy := make(map[string]bool)
	for _, v := range summary.MissedVIPs {
		unhealthy[v] = true
	}
	for _, v := range summary.L1ColdVIPs {
		unhealthy[v] = true
	}
	allVIPs := uniqueSortedVIPsFromMap(vipsByBase)
	seedInitialStaggeredWarmTimes(allVIPs, unhealthy, now, warmupHotRefreshInterval, warmupTailRefreshInterval, lastHotWarm, lastTailWarm)
	return summary, true, wErr
}

// RunKeepWarmTieredVIPCycle smoothly refreshes due VIPs via full GET using stable per-IP LRU tracking:
//   - tier="hot": all previews + Hot .aliv (top popularity + recent 72h), 8h cycle, 1 VIP per tick (up to 2 if backlogged)
//   - tier="tail": long-tail .aliv only, 16h cycle, 1 VIP per tick (preferring a different VIP from hot)
func RunKeepWarmTieredVIPCycle(
	ctx context.Context,
	pool *pgxpool.Pool,
	tier string,
	lastWarm map[string]time.Time,
	preferExclude map[string]bool,
	now time.Time,
) (warmupBatchSummary, bool, error) {
	var zero warmupBatchSummary
	if pool == nil || LiveryCDNWarmup.Status().Running || IsPublishWarmupActive() {
		return zero, false, nil
	}
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil || cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
		return zero, false, err
	}
	if cfg.EffectivePreviewBase() == "" && cfg.EffectiveBlobBase() == "" {
		return zero, false, nil
	}
	vipsByBase, vipCount, vErr := resolveAllMainlandKeepWarmVIPMap(ctx, cfg)
	if vErr != nil || vipCount == 0 {
		return zero, false, vErr
	}
	vipsByBase, _ = filterCoolingDeadVIPs(vipsByBase, now)
	allVIPs := uniqueSortedVIPsFromMap(vipsByBase)
	if len(allVIPs) == 0 {
		return zero, false, nil
	}

	cat, qErr := queryKeepWarmTieredCatalog(ctx, pool, now)
	if qErr != nil {
		return zero, false, qErr
	}

	var keys []string
	var maxAge time.Duration
	maxPick := 1
	switch tier {
	case "hot":
		maxAge = warmupHotRefreshInterval
		keys = make([]string, 0, len(cat.Previews)+len(cat.HotBlobs))
		keys = append(keys, cat.Previews...)
		keys = append(keys, cat.HotBlobs...)
		if len(allVIPs) > 24 {
			maxPick = 2
		}
	case "tail":
		maxAge = warmupTailRefreshInterval
		keys = append([]string(nil), cat.TailBlobs...)
	default:
		return zero, false, fmt.Errorf("未知分层保活类型: %s", tier)
	}
	if len(keys) == 0 {
		return zero, false, nil
	}

	picked := pickDueVIPsLRU(allVIPs, lastWarm, now, maxAge, maxPick, preferExclude)
	if len(picked) == 0 {
		return zero, false, nil
	}

	allow := make(map[string]bool, len(picked))
	for _, v := range picked {
		allow[v] = true
	}
	targetMap := filterVIPMap(vipsByBase, allow)
	runTimeout := dynamicKeepWarmTimeoutWithPace(len(keys), len(picked), getBgWarmupPacingInterval(), 15*time.Minute)
	runCtx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()

	summary, wErr := runBgFullGetWarmupOnVIPs(runCtx, cfg, keys, targetMap)
	if wErr == nil && !summary.Truncated && lastWarm != nil {
		for _, v := range picked {
			lastWarm[v] = now
		}
	}
	return summary, true, wErr
}

// RunKeepWarmCanaryCycle executes full-GET canary checks across ALL discovered mainland unicast VIPs.
// Any VIP returning non-HIT, L1-evicted HIT (missing Age header), or repeated slow TTFB (>=1200ms)
// immediately triggers a scoped full-GET rescue sweep on that VIP (subject to a 30m per-VIP cooldown).
func RunKeepWarmCanaryCycle(ctx context.Context, pool *pgxpool.Pool, canaryCursor, fullCursor *int, lastRescue map[string]time.Time) (warmupBatchSummary, bool, error) {
	var zero warmupBatchSummary
	if pool == nil || LiveryCDNWarmup.Status().Running || IsPublishWarmupActive() {
		return zero, false, nil
	}
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil || cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
		return zero, false, err
	}
	if cfg.EffectivePreviewBase() == "" && cfg.EffectiveBlobBase() == "" {
		return zero, false, nil
	}
	vipsByBase, vipCount, vErr := resolveAllMainlandKeepWarmVIPMap(ctx, cfg)
	if vErr != nil || vipCount == 0 {
		return zero, false, vErr
	}
	previews, blobs, blobSizes, qErr := queryKeepWarmPreviewsAndBlobs(ctx, pool)
	if qErr != nil || (len(previews) == 0 && len(blobs) == 0) {
		return zero, false, qErr
	}
	runTimeout := dynamicKeepWarmTimeout(len(previews)+len(blobs), vipCount, 12*time.Minute)
	runCtx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	summary, wErr := runCanaryAndRescueOnVIPMap(runCtx, cfg, previews, blobs, blobSizes, vipsByBase, canaryCursor, fullCursor, lastRescue, time.Now())
	return summary, true, wErr
}

// RunKeepWarmAllFullCycle executes a full GET L1 refresh over ALL discovered mainland unicast VIPs
// (core L2 anchors ordered first, followed by every edge VIP), rotating via cursor if > maxTotalBytes.
func RunKeepWarmAllFullCycle(ctx context.Context, pool *pgxpool.Pool, maxTotalBytes int64, cursor *int) (warmupBatchSummary, bool, error) {
	var zero warmupBatchSummary
	if pool == nil || LiveryCDNWarmup.Status().Running || IsPublishWarmupActive() {
		return zero, false, nil
	}
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil || cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
		return zero, false, err
	}
	if cfg.EffectivePreviewBase() == "" && cfg.EffectiveBlobBase() == "" {
		return zero, false, nil
	}
	vipsByBase, vipCount, vErr := resolveAllMainlandKeepWarmVIPMap(ctx, cfg)
	if vErr != nil || vipCount == 0 {
		return zero, false, vErr
	}
	keys, kErr := buildRotatingKeepWarmKeys(ctx, pool, vipCount, maxTotalBytes, cursor)
	if kErr != nil || len(keys) == 0 {
		return zero, false, kErr
	}
	runTimeout := dynamicKeepWarmTimeout(len(keys), vipCount, 20*time.Minute)
	runCtx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	summary, wErr := runFullGetWarmupOnVIPs(runCtx, cfg, keys, vipsByBase, 0)
	return summary, true, wErr
}

// RunKeepWarmBatchFullCycle refreshes one 1/totalBatches slice of all discovered mainland unicast VIPs
// so every regional edge L1 disk receives a smooth full-library GET refresh without traffic spikes.
func RunKeepWarmBatchFullCycle(ctx context.Context, pool *pgxpool.Pool, maxTotalBytes int64, vipBatchIdx *int, blobCursor *int) (warmupBatchSummary, bool, error) {
	var zero warmupBatchSummary
	if pool == nil || LiveryCDNWarmup.Status().Running || IsPublishWarmupActive() {
		return zero, false, nil
	}
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil || cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
		return zero, false, err
	}
	if cfg.EffectivePreviewBase() == "" && cfg.EffectiveBlobBase() == "" {
		return zero, false, nil
	}
	allByBase, allCount, vErr := resolveAllMainlandKeepWarmVIPMap(ctx, cfg)
	if vErr != nil || allCount == 0 {
		return zero, false, vErr
	}
	idx := 0
	if vipBatchIdx != nil {
		idx = *vipBatchIdx
		*vipBatchIdx = (idx + 1) % warmupFullBatchDivisor
	}
	batchByBase := make(map[string][]string, len(allByBase))
	uniqueSet := make(map[string]struct{})
	for base, list := range allByBase {
		slice := selectVIPBatch(list, idx, warmupFullBatchDivisor)
		if len(slice) == 0 {
			continue
		}
		batchByBase[base] = slice
		for _, v := range slice {
			uniqueSet[v] = struct{}{}
		}
	}
	vipCount := len(uniqueSet)
	if vipCount == 0 {
		return zero, false, nil
	}
	keys, kErr := buildRotatingKeepWarmKeys(ctx, pool, vipCount, maxTotalBytes, blobCursor)
	if kErr != nil || len(keys) == 0 {
		return zero, false, kErr
	}
	runTimeout := dynamicKeepWarmTimeout(len(keys), vipCount, 15*time.Minute)
	runCtx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	summary, wErr := runFullGetWarmupOnVIPs(runCtx, cfg, keys, batchByBase, 0)
	return summary, true, wErr
}

// RunKeepWarmCoreFullCycle executes a full GET refresh over the orthogonal core mainland L2 anchors so every
// published preview and .aliv blob stays completely materialized on disk (rotating via cursor if > maxTotalBytes).
func RunKeepWarmCoreFullCycle(ctx context.Context, pool *pgxpool.Pool, maxTotalBytes int64, cursor *int) (warmupBatchSummary, bool, error) {
	var zero warmupBatchSummary
	if pool == nil || LiveryCDNWarmup.Status().Running || IsPublishWarmupActive() {
		return zero, false, nil
	}
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil || cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
		return zero, false, err
	}
	if cfg.EffectivePreviewBase() == "" && cfg.EffectiveBlobBase() == "" {
		return zero, false, nil
	}
	vipsByBase, vipCount, vErr := resolveKeepWarmVIPMap(ctx, cfg, true, warmupCoreVIPCount)
	if vErr != nil || vipCount == 0 {
		return zero, false, vErr
	}
	keys, kErr := buildRotatingKeepWarmKeys(ctx, pool, vipCount, maxTotalBytes, cursor)
	if kErr != nil || len(keys) == 0 {
		return zero, false, kErr
	}
	runTimeout := dynamicKeepWarmTimeout(len(keys), vipCount, 15*time.Minute)
	runCtx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	summary, wErr := runFullGetWarmupOnVIPs(runCtx, cfg, keys, vipsByBase, 0)
	return summary, true, wErr
}

// RunKeepWarmCycle executes one non-blocking EdgeOne keep-warm sweep across regional VIPs.
// Skipped when manual warmup or an active publish warmup gate is running, or auto-warm is disabled.
func RunKeepWarmCycle(ctx context.Context, pool *pgxpool.Pool, includeBlobs bool, maxBlobs int) (warmupBatchSummary, bool, error) {
	var zero warmupBatchSummary
	if pool == nil || LiveryCDNWarmup.Status().Running || IsPublishWarmupActive() {
		return zero, false, nil
	}
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil || cfg == nil || cfg.Mode != LiveryStorageModeR2 || !cfg.CDNAutoWarm {
		return zero, false, err
	}
	if cfg.EffectivePreviewBase() == "" && (!includeBlobs || cfg.EffectiveBlobBase() == "") {
		return zero, false, nil
	}
	keys, kErr := QueryWarmupKeepAliveR2Keys(ctx, pool, includeBlobs, maxBlobs)
	if kErr != nil || len(keys) == 0 {
		return zero, false, kErr
	}
	summary, wErr := runWarmupKeys(ctx, cfg, keys, nil, nil)
	return summary, true, wErr
}

func logKeepWarmSummary(mode string, summary warmupBatchSummary, ran bool, err error, elapsed time.Duration) {
	if !ran {
		if err != nil {
			common.SysWarn("cdn-keepwarm", "%s skipped with error: %v", mode, err)
		}
		return
	}
	mb := float64(summary.BytesFetched) / (1024 * 1024)
	avgMissMs := int64(0)
	if summary.MissedCount > 0 {
		avgMissMs = (summary.MissTTFBTotal / time.Duration(summary.MissedCount)).Milliseconds()
	}
	rescued := "-"
	if len(summary.RescuedAnchors) > 0 {
		rescued = strings.Join(summary.RescuedAnchors, ",")
	}
	if err != nil || summary.Truncated {
		common.SysWarn("cdn-keepwarm", "%s incomplete: vips=%d(%s) keys=%d done=%d/%d hit=%d(l1_cold=%d) miss=%d(fast=%d,slow=%d,avg_ttfb=%dms) warmed=%d rescued=%s failed=%d skipped_dead=%d bytes=%.1fMiB truncated=%v elapsed=%s err=%v",
			mode, summary.VIPCount, strings.Join(summary.VIPs, ","), summary.KeyCount, summary.Done, summary.Total,
			summary.HITCount, summary.L1ColdHITCount, summary.MissedCount, summary.FastMissCount, summary.SlowMissCount, avgMissMs,
			summary.Warmed, rescued, summary.Failed, summary.SkippedDead, mb, summary.Truncated, elapsed.Round(time.Second), err)
		return
	}
	common.SysInfo("cdn-keepwarm", "%s done: vips=%d(%s) keys=%d done=%d/%d hit=%d(l1_cold=%d) miss=%d(fast=%d,slow=%d,avg_ttfb=%dms) warmed=%d rescued=%s failed=%d skipped_dead=%d bytes=%.1fMiB elapsed=%s",
		mode, summary.VIPCount, strings.Join(summary.VIPs, ","), summary.KeyCount, summary.Done, summary.Total,
		summary.HITCount, summary.L1ColdHITCount, summary.MissedCount, summary.FastMissCount, summary.SlowMissCount, avgMissMs,
		summary.Warmed, rescued, summary.Failed, summary.SkippedDead, mb, elapsed.Round(time.Second))
}

// StartLiveryPreviewKeepWarmLoop runs smooth, tiered, 100% mainland VIP L1 maintenance:
//  1) Boot: 0-byte HEAD probe across all mainland VIPs; staggers healthy VIPs evenly into the LRU queue
//     and only full-GET rescues VIPs that actually return MISS or missing Age (avoids 6.9 GB restart spikes).
//  2) Every 20m (+0-90s random jitter, smooth 380ms background pace ~6-10 Mbps):
//     - Always runs a 0-byte HEAD canary over all mainland VIPs, rescuing only genuine MISS / L1-cold VIPs
//       (no SlowHIT false-positive storms; 60m cooldown; max 3 VIPs/tick).
//     - Outside quiet hours (03:00-06:59 CST dead-zone): smoothly refreshes 1 due Hot VIP (all previews +
//       top-15/recent-72h .aliv, 8h cycle) and 1 due Tail VIP (long-tail .aliv, 16h cycle) via full GET.
func StartLiveryPreviewKeepWarmLoop(ctx context.Context, pool *pgxpool.Pool) {
	if pool == nil {
		return
	}
	canaryCursor := 0
	lastRescue := make(map[string]time.Time)
	lastHotWarm := make(map[string]time.Time)
	lastTailWarm := make(map[string]time.Time)

	bootTimer := time.NewTimer(warmupBootDelay)
	defer bootTimer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-bootTimer.C:
		t0 := time.Now()
		summary, ran, err := RunBootHeadProbeAndSeed(ctx, pool, &canaryCursor, lastRescue, lastHotWarm, lastTailWarm, t0)
		logKeepWarmSummary("boot-head-check", summary, ran, err, time.Since(t0))
	}

	ticker := time.NewTicker(warmupScheduleInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if warmupScheduleJitterMax > 0 {
				jitter := time.Duration(rand.Int64N(int64(warmupScheduleJitterMax)))
				if jitter > 0 {
					jt := time.NewTimer(jitter)
					select {
					case <-ctx.Done():
						jt.Stop()
						return
					case <-jt.C:
					}
				}
			}

			now := time.Now()
			tCanary := time.Now()
			canarySummary, ranCanary, canaryErr := RunKeepWarmHeadCanaryCycle(ctx, pool, &canaryCursor, lastRescue, lastHotWarm, now)
			logKeepWarmSummary("all-canary-head", canarySummary, ranCanary, canaryErr, time.Since(tCanary))

			if isKeepWarmQuietHoursBeijing(now) {
				continue
			}

			tHot := time.Now()
			hotSummary, ranHot, hotErr := RunKeepWarmTieredVIPCycle(ctx, pool, "hot", lastHotWarm, nil, now)
			logKeepWarmSummary("vip-hot-get", hotSummary, ranHot, hotErr, time.Since(tHot))

			excludeTail := make(map[string]bool, len(hotSummary.VIPs))
			for _, v := range hotSummary.VIPs {
				excludeTail[v] = true
			}
			tTail := time.Now()
			tailSummary, ranTail, tailErr := RunKeepWarmTieredVIPCycle(ctx, pool, "tail", lastTailWarm, excludeTail, now)
			logKeepWarmSummary("vip-tail-get", tailSummary, ranTail, tailErr, time.Since(tTail))
		}
	}
}
