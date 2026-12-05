package service

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	warmupMaxWorkers        = 6
	warmupRequestBodyLimit  = 16 * 1024 * 1024
	warmupVIPCacheTTL       = 10 * time.Minute
	warmupKeepAliveInterval = 2 * time.Hour
	warmupBlobKeepWarmMax   = 240
	warmupBootDelay         = 8 * time.Second
)

var (
	warmupPacingInterval  = 95 * time.Millisecond
	warmupRetry429Delay   = 2 * time.Second
	ecsResolveURLOverride func(ctx context.Context, host string) ([]string, error)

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

type cachedHostVIPs struct {
	vips      []string
	expiresAt time.Time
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
)

// ResetCDNVIPCacheForTest clears cached DNS ECS VIP discovery results (intended for tests).
func ResetCDNVIPCacheForTest() {
	cdnVIPCacheMu.Lock()
	cdnVIPCache = make(map[string]cachedHostVIPs)
	cdnVIPCacheMu.Unlock()
}

// SetCDNWarmupTestOverrides swaps ECS VIP lookup and pacing intervals in tests, returning a restore closure.
func SetCDNWarmupTestOverrides(
	lookup func(ctx context.Context, host string) ([]string, error),
	paceInterval, retryDelay time.Duration,
) func() {
	prevLookup := ecsResolveURLOverride
	prevPace := warmupPacingInterval
	prevRetry := warmupRetry429Delay
	ecsResolveURLOverride = lookup
	if paceInterval > 0 {
		warmupPacingInterval = paceInterval
	}
	if retryDelay > 0 {
		warmupRetry429Delay = retryDelay
	}
	ResetCDNVIPCacheForTest()
	return func() {
		ecsResolveURLOverride = prevLookup
		warmupPacingInterval = prevPace
		warmupRetry429Delay = prevRetry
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
	hostOnly := strings.TrimSpace(cdnHost)
	if h, _, err := net.SplitHostPort(hostOnly); err == nil {
		hostOnly = h
	}
	if hostOnly == "" {
		return nil, errors.New("CDN 主机名为空")
	}
	if net.ParseIP(hostOnly) != nil {
		return []string{cdnHost}, nil
	}

	cdnVIPCacheMu.Lock()
	if ent, ok := cdnVIPCache[hostOnly]; ok && time.Now().Before(ent.expiresAt) && len(ent.vips) > 0 {
		out := append([]string(nil), ent.vips...)
		cdnVIPCacheMu.Unlock()
		return out, nil
	}
	cdnVIPCacheMu.Unlock()

	var vips []string
	var err error
	if ecsResolveURLOverride != nil {
		vips, err = ecsResolveURLOverride(ctx, hostOnly)
	} else {
		vips, err = queryAliDNSECSVIPs(ctx, hostOnly)
	}
	if err != nil || len(vips) == 0 {
		addrs, lErr := net.DefaultResolver.LookupIPAddr(ctx, hostOnly)
		if lErr == nil {
			for _, a := range addrs {
				if v4 := a.IP.To4(); v4 != nil {
					vips = appendUniqueVIP(vips, v4.String())
				}
			}
		} else if err == nil {
			err = lErr
		}
	}
	if len(vips) == 0 {
		return nil, fmt.Errorf("未发现 %s 的任何边缘节点 IP: %w", hostOnly, err)
	}

	cdnVIPCacheMu.Lock()
	cdnVIPCache[hostOnly] = cachedHostVIPs{
		vips:      append([]string(nil), vips...),
		expiresAt: time.Now().Add(warmupVIPCacheTTL),
	}
	cdnVIPCacheMu.Unlock()
	return vips, nil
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
	var mu sync.Mutex
	seen := make(map[string]struct{})
	vips := make([]string, 0, len(chinaECSSubnets))

	var wg sync.WaitGroup
	sem := make(chan struct{}, 12)
	for _, ecs := range chinaECSSubnets {
		for _, tmpl := range ecsDohTemplates {
			wg.Add(1)
			go func(subnet, resolverTmpl string) {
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
				}
				mu.Unlock()
			}(ecs, tmpl)
		}
	}
	wg.Wait()
	slices.Sort(vips)
	if len(vips) == 0 {
		return nil, errors.New("AliDNS/DNSPod ECS 未返回 A 记录")
	}
	return vips, nil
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
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}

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
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &vipHTTPClientEntry{
		vip: vip,
		client: &http.Client{
			Timeout:   60 * time.Second,
			Transport: tr,
		},
		transport: tr,
	}, nil
}

type warmupProbeTarget struct {
	key  string
	base string
	vip  string
	url  string
}

type warmupBatchSummary struct {
	VIPCount int
	Total    int
	HITCount int
	Warmed   int
	Failed   int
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
	if ecsResolveURLOverride != nil {
		vips, err := ecsResolveURLOverride(ctx, hostOnly)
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
	cfg      *LiveryStorageConfig
	clients  map[string]*vipHTTPClientEntry
	vipsBy   map[string][]string
	jobs     chan warmupProbeTarget
	paceStop chan struct{}
	paceDone chan struct{}
	wg       sync.WaitGroup
	closed   atomic.Bool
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

	paceInterval := warmupPacingInterval
	if paceInterval <= 0 {
		paceInterval = time.Millisecond
	}
	paceCh := make(chan struct{})
	paceStop := make(chan struct{})
	paceDone := make(chan struct{})
	go func() {
		defer close(paceDone)
		ticker := time.NewTicker(paceInterval)
		defer ticker.Stop()
		select {
		case paceCh <- struct{}{}:
		case <-paceStop:
			return
		case <-ctx.Done():
			return
		}
		for {
			select {
			case <-paceStop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				select {
				case paceCh <- struct{}{}:
				case <-paceStop:
					return
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	s := &CoreShieldWarmSession{
		cfg:      cfg,
		clients:  clients,
		vipsBy:   vipsBy,
		jobs:     make(chan warmupProbeTarget, max(16, buffer)),
		paceStop: paceStop,
		paceDone: paceDone,
	}
	workers := 6
	for i := 0; i < workers; i++ {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			for tgt := range s.jobs {
				select {
				case <-ctx.Done():
					return
				case <-paceCh:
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
	close(s.paceStop)
	<-s.paceDone
	for _, c := range s.clients {
		c.transport.CloseIdleConnections()
	}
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
	now := time.Now()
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
		if signed {
			rawURL = SignCDNDownloadURL(rawURL, cfg.CDNAuth, now)
		}
		for _, vip := range vips {
			targets = append(targets, warmupProbeTarget{
				key:  k,
				base: base,
				vip:  vip,
				url:  rawURL,
			})
		}
	}

	summary.VIPCount = len(uniqueVIPs)
	summary.Total = len(targets)
	if len(targets) == 0 {
		return summary, nil
	}

	// Global request-start pacing ticker stays well under EdgeOne's per-IP 150req/10s rule.
	paceInterval := warmupPacingInterval
	if paceInterval <= 0 {
		paceInterval = time.Millisecond
	}
	paceCh := make(chan struct{})
	paceStop := make(chan struct{})
	paceDone := make(chan struct{})
	go func() {
		defer close(paceDone)
		ticker := time.NewTicker(paceInterval)
		defer ticker.Stop()
		// Emit first token immediately without waiting one interval.
		select {
		case paceCh <- struct{}{}:
		case <-paceStop:
			return
		case <-ctx.Done():
			return
		}
		for {
			select {
			case <-paceStop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				select {
				case paceCh <- struct{}{}:
				case <-paceStop:
					return
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	defer func() {
		close(paceStop)
		<-paceDone
	}()

	jobs := make(chan warmupProbeTarget, len(targets))
	for _, t := range targets {
		jobs <- t
	}
	close(jobs)

	var mu sync.Mutex
	var wg sync.WaitGroup
	workers := min(warmupMaxWorkers, len(targets))
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range jobs {
				select {
				case <-ctx.Done():
					return
				case <-paceCh:
				}
				entry := clients[t.base+"|"+t.vip]
				alreadyHIT, pErr := warmSingleVIPURL(ctx, entry, t.url)
				mu.Lock()
				if pErr != nil {
					summary.Failed++
				} else if alreadyHIT {
					summary.HITCount++
				} else {
					summary.Warmed++
				}
				mu.Unlock()
				if onStep != nil {
					onStep(t, alreadyHIT, pErr)
				}
			}
		}()
	}
	wg.Wait()
	return summary, nil
}

func warmSingleVIPURL(ctx context.Context, entry *vipHTTPClientEntry, rawURL string) (bool, error) {
	if entry == nil {
		return false, errors.New("VIP 客户端未就绪")
	}
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(warmupRetry429Delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false, ctx.Err()
			case <-timer.C:
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return false, err
		}
		req.Header.Set("User-Agent", "Paddock-CDN-Warmer/1.0")
		resp, err := entry.client.Do(req)
		if err != nil {
			return false, err
		}
		_, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, warmupRequestBodyLimit))
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusTooManyRequests && attempt == 0 {
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return false, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if readErr != nil {
			return false, readErr
		}
		eoStatus := strings.ToUpper(strings.TrimSpace(resp.Header.Get("EO-Cache-Status")))
		xCache := strings.ToUpper(strings.TrimSpace(resp.Header.Get("X-Cache")))
		return eoStatus == "HIT" || strings.HasPrefix(xCache, "HIT"), nil
	}
	return false, errors.New("HTTP 429 预热受限")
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

	go func() {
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

// RunKeepWarmCycle executes one non-blocking EdgeOne keep-warm sweep across regional VIPs.
// Skipped when manual warmup is running or auto-warm is disabled.
func RunKeepWarmCycle(ctx context.Context, pool *pgxpool.Pool, includeBlobs bool, maxBlobs int) (warmupBatchSummary, bool, error) {
	var zero warmupBatchSummary
	if pool == nil || LiveryCDNWarmup.Status().Running {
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

// StartLiveryPreviewKeepWarmLoop periodically refreshes thumbnails (every 2h) and top/recent .aliv blobs
// (at boot + every 4h) across mainland AliDNS/DNSPod EdgeOne VIPs so edge caches never drop back to cold cross-Pacific origin pulls.
func StartLiveryPreviewKeepWarmLoop(ctx context.Context, pool *pgxpool.Pool) {
	if pool == nil {
		return
	}
	bootTimer := time.NewTimer(warmupBootDelay)
	defer bootTimer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-bootTimer.C:
		bootCtx, cancelBoot := context.WithTimeout(ctx, 8*time.Minute)
		summary, ran, err := RunKeepWarmCycle(bootCtx, pool, true, warmupBlobKeepWarmMax)
		cancelBoot()
		if err != nil {
			common.SysWarn("cdn-keepwarm", "boot warmup failed: %v", err)
		} else if ran {
			common.SysInfo("cdn-keepwarm", "boot warmup done: vips=%d total=%d warmed=%d hit=%d failed=%d",
				summary.VIPCount, summary.Total, summary.Warmed, summary.HITCount, summary.Failed)
		}
	}

	ticker := time.NewTicker(warmupKeepAliveInterval)
	defer ticker.Stop()

	tickNum := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tickNum++
			includeBlobs := tickNum%2 == 0 // Every 4h also keep up to 240 .aliv blobs warm across all edge VIPs
			stepTimeout := 4 * time.Minute
			if includeBlobs {
				stepTimeout = 8 * time.Minute
			}
			stepCtx, cancel := context.WithTimeout(ctx, stepTimeout)
			summary, ran, err := RunKeepWarmCycle(stepCtx, pool, includeBlobs, warmupBlobKeepWarmMax)
			cancel()
			if err != nil {
				common.SysWarn("cdn-keepwarm", "keepwarm tick failed (blobs=%v): %v", includeBlobs, err)
			} else if ran {
				common.SysInfo("cdn-keepwarm", "keepwarm done (blobs=%v): vips=%d total=%d warmed=%d hit=%d failed=%d",
					includeBlobs, summary.VIPCount, summary.Total, summary.Warmed, summary.HITCount, summary.Failed)
			}
		}
	}
}
