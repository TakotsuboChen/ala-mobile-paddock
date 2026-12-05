package service

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// HeadObject checks whether key exists in local Garage S3 (kept in this file to leave service/oss.go untouched).
func (g *GarageConfig) HeadObject(ctx context.Context, key string) (bool, error) {
	status, raw, _, err := g.do(ctx, http.MethodHead, key, "", nil)
	if err != nil {
		return false, err
	}
	if status == http.StatusNotFound {
		return false, nil
	}
	if status >= 200 && status < 300 {
		return true, nil
	}
	return false, fmt.Errorf("Garage HEAD %s -> HTTP %d: %s", key, status, truncateErrBody(raw))
}

// LiveryR2Stats summarizes database-tracked backend distribution and approximate R2 storage consumption.
type LiveryR2Stats struct {
	PacksTotal        int64 `json:"packs_total"`
	PacksR2           int64 `json:"packs_r2"`
	PacksPending      int64 `json:"packs_pending"`
	ItemsTotal        int64 `json:"items_total"`
	ItemsR2           int64 `json:"items_r2"`
	ItemsPending      int64 `json:"items_pending"`
	R2BlobBytes       int64 `json:"r2_blob_bytes"`
	AllBlobBytes      int64 `json:"all_blob_bytes"`
	EstimatedR2Bytes  int64 `json:"estimated_r2_bytes"`
	FreeTierLimitByte int64 `json:"free_tier_limit_bytes"`
}

const r2FreeStorageBytes = int64(10) * 1000 * 1000 * 1000 // Cloudflare R2 10 GB-month decimal free tier

// QueryLiveryR2Stats reads storage distribution counters from Postgres without making paid R2 ListObjects calls.
func QueryLiveryR2Stats(ctx context.Context, pool *pgxpool.Pool) (LiveryR2Stats, error) {
	var out LiveryR2Stats
	out.FreeTierLimitByte = r2FreeStorageBytes
	if err := pool.QueryRow(ctx, `
		SELECT
			COUNT(*)::bigint,
			COUNT(*) FILTER (WHERE cover_backend = 'r2')::bigint,
			COUNT(*) FILTER (WHERE cover_backend <> 'r2')::bigint
		FROM livery_packs
	`).Scan(&out.PacksTotal, &out.PacksR2, &out.PacksPending); err != nil {
		return out, err
	}
	if err := pool.QueryRow(ctx, `
		SELECT
			COUNT(*)::bigint,
			COUNT(*) FILTER (WHERE storage_backend = 'r2')::bigint,
			COUNT(*) FILTER (WHERE storage_backend <> 'r2')::bigint,
			COALESCE(SUM(blob_size) FILTER (WHERE storage_backend = 'r2'), 0)::bigint,
			COALESCE(SUM(blob_size), 0)::bigint
		FROM livery_items
	`).Scan(&out.ItemsTotal, &out.ItemsR2, &out.ItemsPending, &out.R2BlobBytes, &out.AllBlobBytes); err != nil {
		return out, err
	}
	// Estimate ~25 KB per 256px JPEG preview/cover on top of exact .aliv container bytes.
	const approxPreviewBytes = 25 * 1024
	out.EstimatedR2Bytes = out.R2BlobBytes + (out.PacksR2+out.ItemsR2)*approxPreviewBytes
	return out, nil
}

// LiveryTaskStatus tracks either OSS/Garage->R2 migration or verified Garage replica cleanup.
type LiveryTaskStatus struct {
	Running   bool     `json:"running"`
	Phase     string   `json:"phase"`
	Total     int      `json:"total"`
	Done      int      `json:"done"`
	Skipped   int      `json:"skipped"`
	Failed    int      `json:"failed"`
	Deleted   int      `json:"deleted,omitempty"`
	StartedAt string   `json:"started_at,omitempty"`
	EndedAt   string   `json:"ended_at,omitempty"`
	Logs      []string `json:"logs"`
}

type LiveryR2MigratorType struct {
	mu     sync.Mutex
	status LiveryTaskStatus
}

type LiveryGarageCleanerType struct {
	mu     sync.Mutex
	status LiveryTaskStatus
}

var (
	LiveryR2Migrator    = &LiveryR2MigratorType{status: LiveryTaskStatus{Phase: "idle", Logs: []string{}}}
	LiveryGarageCleaner = &LiveryGarageCleanerType{status: LiveryTaskStatus{Phase: "idle", Logs: []string{}}}
)

func (m *LiveryR2MigratorType) Status() LiveryTaskStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.status
	cp.Logs = append([]string(nil), m.status.Logs...)
	return cp
}

func (m *LiveryR2MigratorType) appendLog(msg string) {
	line := common.NowBeijing().Format("15:04:05") + " " + msg
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.status.Logs) >= 200 {
		m.status.Logs = append(m.status.Logs[1:], line)
	} else {
		m.status.Logs = append(m.status.Logs, line)
	}
}

func (c *LiveryGarageCleanerType) Status() LiveryTaskStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := c.status
	cp.Logs = append([]string(nil), c.status.Logs...)
	return cp
}

func (c *LiveryGarageCleanerType) appendLog(msg string) {
	line := common.NowBeijing().Format("15:04:05") + " " + msg
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.status.Logs) >= 200 {
		c.status.Logs = append(c.status.Logs[1:], line)
	} else {
		c.status.Logs = append(c.status.Logs, line)
	}
}

// Start launches the Phase-1 non-destructive OSS/Garage -> Cloudflare R2 migration.
// Every record is updated to 'r2' ONLY after HeadObject verifies all target keys exist on R2.
// Existing OSS & Garage files are intentionally preserved.
func (m *LiveryR2MigratorType) Start(pool *pgxpool.Pool, garage *GarageConfig) error {
	ctx := context.Background()
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil {
		return err
	}
	if cfg == nil || cfg.R2 == nil {
		return fmt.Errorf("R2 凭据未配置完整，请先填写并保存")
	}
	if LiveryGarageCleaner.Status().Running {
		return fmt.Errorf("Garage 旧副本清理任务正在运行，请等待完成后再迁移")
	}

	m.mu.Lock()
	if m.status.Running {
		m.mu.Unlock()
		return fmt.Errorf("涂装 R2 迁移任务正在进行中")
	}
	m.status = LiveryTaskStatus{
		Running:   true,
		Phase:     "scanning",
		StartedAt: common.FormatBeijingFull(time.Now()),
		Logs:      []string{},
	}
	m.mu.Unlock()

	go m.run(pool, garage, cfg.R2)
	return nil
}

func (m *LiveryR2MigratorType) run(pool *pgxpool.Pool, garage *GarageConfig, r2 *R2Config) {
	ctx := context.Background()
	m.appendLog("开始扫描未迁入 R2 的已发布涂装封面与槽位（严格只写入并校验，不删除源对象）...")

	probeKey := "liveries/previews/__migrate_probe_" + uuid.NewString() + ".jpg"
	if err := r2.PutObject(ctx, probeKey, []byte("probe"), "image/jpeg"); err != nil {
		m.appendLog("R2 写入连通性探测失败: " + err.Error())
		m.finish("error", 1)
		return
	}
	_ = r2.DeleteObject(ctx, probeKey)

	type packRow struct {
		id      uuid.UUID
		title   string
		key     string
		backend string
	}
	type itemRow struct {
		id      uuid.UUID
		name    string
		prevKey string
		blobKey string
		backend string
	}

	var packs []packRow
	pRows, err := pool.Query(ctx, `
		SELECT id, title, cover_key, cover_backend
		FROM livery_packs
		WHERE cover_backend <> 'r2' AND cover_key <> ''
		ORDER BY created_at ASC
	`)
	if err != nil {
		m.appendLog("查询待迁移封面失败: " + err.Error())
		m.finish("error", 1)
		return
	}
	for pRows.Next() {
		var p packRow
		if pRows.Scan(&p.id, &p.title, &p.key, &p.backend) == nil {
			packs = append(packs, p)
		}
	}
	pRows.Close()

	var items []itemRow
	iRows, err := pool.Query(ctx, `
		SELECT id, canonical_name, preview_key, blob_key, storage_backend
		FROM livery_items
		WHERE storage_backend <> 'r2'
		ORDER BY created_at ASC
	`)
	if err != nil {
		m.appendLog("查询待迁移槽位失败: " + err.Error())
		m.finish("error", 1)
		return
	}
	for iRows.Next() {
		var it itemRow
		if iRows.Scan(&it.id, &it.name, &it.prevKey, &it.blobKey, &it.backend) == nil {
			items = append(items, it)
		}
	}
	iRows.Close()

	total := len(packs) + len(items)
	m.mu.Lock()
	m.status.Total = total
	m.status.Phase = "migrating"
	m.mu.Unlock()
	m.appendLog(fmt.Sprintf("待迁移合计 %d 项（封面 %d + 槽位 %d）", total, len(packs), len(items)))

	var migratedMu sync.Mutex
	var migratedKeys []string

	if len(packs) > 0 {
		packCh := make(chan packRow, len(packs))
		for _, p := range packs {
			packCh <- p
		}
		close(packCh)
		var packWg sync.WaitGroup
		workers := min(4, len(packs))
		for i := 0; i < workers; i++ {
			packWg.Add(1)
			go func() {
				defer packWg.Done()
				for p := range packCh {
					skipped, err := ensureObjectOnR2(ctx, pool, garage, r2, p.key, p.backend, "image/jpeg")
					if err != nil {
						m.appendLog(fmt.Sprintf("[FAIL] 封面 %s (%s): %v", p.title, p.key, err))
						m.step(false, true)
						continue
					}
					if _, err := pool.Exec(ctx, `UPDATE livery_packs SET cover_backend = 'r2' WHERE id = $1`, p.id); err != nil {
						m.appendLog(fmt.Sprintf("[FAIL] 封面 %s 更新数据库失败: %v", p.title, err))
						m.step(false, true)
						continue
					}
					migratedMu.Lock()
					migratedKeys = append(migratedKeys, p.key)
					migratedMu.Unlock()
					if skipped {
						m.appendLog(fmt.Sprintf("[SKIP] 封面 %s 已在 R2 校验存在，已更新标记", p.title))
					} else {
						m.appendLog(fmt.Sprintf("[OK] 封面 %s -> R2 (%s)", p.title, p.key))
					}
					m.step(skipped, false)
				}
			}()
		}
		packWg.Wait()
	}

	if len(items) > 0 {
		itemCh := make(chan itemRow, len(items))
		for _, it := range items {
			itemCh <- it
		}
		close(itemCh)
		var itemWg sync.WaitGroup
		workers := min(4, len(items))
		for i := 0; i < workers; i++ {
			itemWg.Add(1)
			go func() {
				defer itemWg.Done()
				for it := range itemCh {
					var prevSkipped, blobSkipped bool
					var pErr, bErr error
					var subWg sync.WaitGroup
					subWg.Add(2)
					go func() {
						defer subWg.Done()
						prevSkipped, pErr = ensureObjectOnR2(ctx, pool, garage, r2, it.prevKey, it.backend, "image/jpeg")
					}()
					go func() {
						defer subWg.Done()
						blobSkipped, bErr = ensureObjectOnR2(ctx, pool, garage, r2, it.blobKey, it.backend, "application/octet-stream")
					}()
					subWg.Wait()

					if pErr != nil {
						m.appendLog(fmt.Sprintf("[FAIL] 槽位预览 %s (%s): %v", it.name, it.prevKey, pErr))
						m.step(false, true)
						continue
					}
					if bErr != nil {
						m.appendLog(fmt.Sprintf("[FAIL] 槽位密文 %s (%s): %v", it.name, it.blobKey, bErr))
						m.step(false, true)
						continue
					}
					if _, err := pool.Exec(ctx, `UPDATE livery_items SET storage_backend = 'r2' WHERE id = $1`, it.id); err != nil {
						m.appendLog(fmt.Sprintf("[FAIL] 槽位 %s 更新数据库失败: %v", it.name, err))
						m.step(false, true)
						continue
					}
					migratedMu.Lock()
					migratedKeys = append(migratedKeys, it.prevKey, it.blobKey)
					migratedMu.Unlock()
					skipped := prevSkipped && blobSkipped
					if skipped {
						m.appendLog(fmt.Sprintf("[SKIP] 槽位 %s 预览与密文均在 R2，已更新标记", it.name))
					} else {
						m.appendLog(fmt.Sprintf("[OK] 槽位 %s -> R2", it.name))
					}
					m.step(skipped, false)
				}
			}()
		}
		itemWg.Wait()
	}

	EnqueueLiveryPublishWarmup(pool, migratedKeys)

	m.mu.Lock()
	failedCount := m.status.Failed
	m.mu.Unlock()
	if failedCount == 0 {
		m.appendLog("全部待迁移对象已写入 R2 并通过 HeadObject 校验（OSS 与 Garage 旧文件均完好保留）")
		m.finish("done", 0)
	} else {
		m.appendLog(fmt.Sprintf("迁移结束，但有 %d 项失败，可修正网络/配置后再次点击断点续传", failedCount))
		m.finish("partial_error", 0)
	}
}

func (m *LiveryR2MigratorType) step(skipped, failed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.Done++
	if skipped {
		m.status.Skipped++
	}
	if failed {
		m.status.Failed++
	}
}

func (m *LiveryR2MigratorType) finish(phase string, extraFailed int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.Running = false
	m.status.Phase = phase
	m.status.Failed += extraFailed
	m.status.EndedAt = common.FormatBeijingFull(time.Now())
}

func ensureObjectOnR2(ctx context.Context, pool *pgxpool.Pool, garage *GarageConfig, r2 *R2Config, key, sourceBackend, contentType string) (alreadyExisted bool, err error) {
	exists, err := r2.HeadObject(ctx, key)
	if err != nil {
		return false, fmt.Errorf("R2 HeadObject 失败: %w", err)
	}
	if exists {
		return true, nil
	}
	raw, _, err := GetLiveryObjectBytes(ctx, pool, garage, key, sourceBackend)
	if err != nil {
		return false, fmt.Errorf("读取源对象失败: %w", err)
	}
	if err := r2.PutObject(ctx, key, raw, contentType); err != nil {
		return false, fmt.Errorf("写入 R2 失败: %w", err)
	}
	verified, vErr := r2.HeadObject(ctx, key)
	if vErr != nil || !verified {
		return false, fmt.Errorf("写入后 R2 HeadObject 二次校验未通过 (exists=%v, err=%v)", verified, vErr)
	}
	return false, nil
}

// Start launches Phase-2 cleanup removing local Garage copies ONLY for published keys whose backend
// is already 'r2' in Postgres AND confirmed present via live R2 HeadObject.
// Staging keys (liveries/staging/*) and Aliyun OSS objects are never touched.
func (c *LiveryGarageCleanerType) Start(pool *pgxpool.Pool, garage *GarageConfig) error {
	ctx := context.Background()
	if garage == nil {
		return fmt.Errorf("本地 Garage 未配置")
	}
	cfg, err := LoadLiveryStorageConfig(ctx, pool)
	if err != nil {
		return err
	}
	if cfg == nil || cfg.R2 == nil {
		return fmt.Errorf("R2 凭据未配置完整，拒绝在未校验 R2 存在性前清理本地副本")
	}
	if LiveryR2Migrator.Status().Running {
		return fmt.Errorf("涂装 R2 迁移任务正在运行，请等待完成后再清理")
	}

	c.mu.Lock()
	if c.status.Running {
		c.mu.Unlock()
		return fmt.Errorf("Garage 副本清理任务正在进行中")
	}
	c.status = LiveryTaskStatus{
		Running:   true,
		Phase:     "scanning",
		StartedAt: common.FormatBeijingFull(time.Now()),
		Logs:      []string{},
	}
	c.mu.Unlock()

	go c.run(pool, garage, cfg.R2)
	return nil
}

func (c *LiveryGarageCleanerType) run(pool *pgxpool.Pool, garage *GarageConfig, r2 *R2Config) {
	ctx := context.Background()
	c.appendLog("扫描已标记为 R2 的正式发布 Key（逐件核实 R2 存在后才清理本地 Garage，绝不触碰草稿与 OSS）...")

	keySet := make(map[string]struct{})
	addIfPublished := func(k string) {
		if k != "" && !isLiveryStagingKey(k) {
			keySet[k] = struct{}{}
		}
	}

	pRows, err := pool.Query(ctx, `SELECT cover_key FROM livery_packs WHERE cover_backend = 'r2'`)
	if err != nil {
		c.appendLog("查询已迁封面失败: " + err.Error())
		c.finish("error", 1)
		return
	}
	for pRows.Next() {
		var k string
		if pRows.Scan(&k) == nil {
			addIfPublished(k)
		}
	}
	pRows.Close()

	iRows, err := pool.Query(ctx, `SELECT preview_key, blob_key FROM livery_items WHERE storage_backend = 'r2'`)
	if err != nil {
		c.appendLog("查询已迁槽位失败: " + err.Error())
		c.finish("error", 1)
		return
	}
	for iRows.Next() {
		var pk, bk string
		if iRows.Scan(&pk, &bk) == nil {
			addIfPublished(pk)
			addIfPublished(bk)
		}
	}
	iRows.Close()

	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}

	c.mu.Lock()
	c.status.Total = len(keys)
	c.status.Phase = "cleaning"
	c.mu.Unlock()
	c.appendLog(fmt.Sprintf("共检索到 %d 个已标记 R2 的唯一正式对象 Key，开始核验与释放本地 Garage...", len(keys)))

	if len(keys) > 0 {
		keyCh := make(chan string, len(keys))
		for _, k := range keys {
			keyCh <- k
		}
		close(keyCh)
		var cleanWg sync.WaitGroup
		workers := min(4, len(keys))
		for i := 0; i < workers; i++ {
			cleanWg.Add(1)
			go func() {
				defer cleanWg.Done()
				for key := range keyCh {
					inGarage, gErr := garage.HeadObject(ctx, key)
					if gErr != nil {
						c.appendLog(fmt.Sprintf("[FAIL] 检测 Garage(%s) 失败: %v", key, gErr))
						c.step(false, false, true)
						continue
					}
					if !inGarage {
						c.step(true, false, false)
						continue
					}

					inR2, rErr := r2.HeadObject(ctx, key)
					if rErr != nil || !inR2 {
						c.appendLog(fmt.Sprintf("[ABORT-KEY] R2 校验未通过，保留本地 Garage(%s) 不删 (exists=%v, err=%v)", key, inR2, rErr))
						c.step(false, false, true)
						continue
					}

					if err := garage.DeleteObject(ctx, key); err != nil {
						c.appendLog(fmt.Sprintf("[FAIL] 删除 Garage(%s) 失败: %v", key, err))
						c.step(false, false, true)
						continue
					}
					c.appendLog(fmt.Sprintf("[DEL] 已释放本地 Garage 副本: %s", key))
					c.step(false, true, false)
				}
			}()
		}
		cleanWg.Wait()
	}

	c.mu.Lock()
	failedCount := c.status.Failed
	deletedCount := c.status.Deleted
	skippedCount := c.status.Skipped
	c.mu.Unlock()

	c.appendLog(fmt.Sprintf("释放完成：已删除 Garage 副本 %d 件，本地本无 %d 件，未通过校验/失败 %d 件",
		deletedCount, skippedCount, failedCount))
	if failedCount == 0 {
		c.finish("done", 0)
	} else {
		c.finish("partial_error", 0)
	}
}

func (c *LiveryGarageCleanerType) step(skipped, deleted, failed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status.Done++
	if skipped {
		c.status.Skipped++
	}
	if deleted {
		c.status.Deleted++
	}
	if failed {
		c.status.Failed++
	}
}

func (c *LiveryGarageCleanerType) finish(phase string, extraFailed int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status.Running = false
	c.status.Phase = phase
	c.status.Failed += extraFailed
	c.status.EndedAt = common.FormatBeijingFull(time.Now())
}
