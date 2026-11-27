package service

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"sync"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	xdraw "golang.org/x/image/draw"
)

const (
	avatarMaxEdge     = 256
	avatarJPEGQuality = 88
	maxImageDimension = 8192
)

// TranscodeAvatarToJPEG normalizes an uploaded JPEG/PNG avatar into <=256x256 JPEG bytes.
func TranscodeAvatarToJPEG(raw []byte) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("无法解析图片格式: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxImageDimension || cfg.Height > maxImageDimension {
		return nil, fmt.Errorf("图片尺寸无效 (%dx%d)", cfg.Width, cfg.Height)
	}

	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("图片解码失败: %w", err)
	}

	b := src.Bounds()
	dstW, dstH := b.Dx(), b.Dy()
	if dstW > avatarMaxEdge || dstH > avatarMaxEdge {
		if dstW >= dstH {
			dstH = max(1, dstH*avatarMaxEdge/dstW)
			dstW = avatarMaxEdge
		} else {
			dstW = max(1, dstW*avatarMaxEdge/dstH)
			dstH = avatarMaxEdge
		}
	}

	// Flatten alpha over white canvas so transparent PNG converts cleanly to JPEG.
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	scaled := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), src, b, xdraw.Over, nil)
	draw.Draw(dst, dst.Bounds(), scaled, image.Point{}, draw.Over)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: avatarJPEGQuality}); err != nil {
		return nil, fmt.Errorf("JPEG 编码失败: %w", err)
	}
	return out.Bytes(), nil
}

// MigrationStatus reports live progress for Garage -> Aliyun OSS avatar migration.
type MigrationStatus struct {
	Running   bool     `json:"running"`
	Phase     string   `json:"phase"`
	Total     int      `json:"total"`
	Done      int      `json:"done"`
	Skipped   int      `json:"skipped"`
	Failed    int      `json:"failed"`
	Migrated  bool     `json:"migrated"`
	StartedAt string   `json:"started_at,omitempty"`
	EndedAt   string   `json:"ended_at,omitempty"`
	Logs      []string `json:"logs"`
}

type AvatarMigrator struct {
	mu     sync.Mutex
	status MigrationStatus
}

var Migrator = &AvatarMigrator{
	status: MigrationStatus{
		Phase: "idle",
		Logs:  []string{},
	},
}

func (m *AvatarMigrator) Status(ctx context.Context, pool *pgxpool.Pool) MigrationStatus {
	_, migrated, _ := LoadOSSConfig(ctx, pool)
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.status
	cp.Migrated = migrated
	cp.Logs = append([]string(nil), m.status.Logs...)
	return cp
}

func (m *AvatarMigrator) appendLog(msg string) {
	line := common.NowBeijing().Format("15:04:05") + " " + msg
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.status.Logs) >= 200 {
		m.status.Logs = append(m.status.Logs[1:], line)
	} else {
		m.status.Logs = append(m.status.Logs, line)
	}
}

// Start launches an asynchronous Garage -> Aliyun OSS avatar migration task.
func (m *AvatarMigrator) Start(pool *pgxpool.Pool, garage *GarageConfig) error {
	ctx := context.Background()
	ossCfg, _, err := LoadOSSConfig(ctx, pool)
	if err != nil {
		return err
	}
	if ossCfg == nil {
		return fmt.Errorf("OSS 配置不完整，请先填写并保存")
	}
	if garage == nil {
		return fmt.Errorf("Garage 凭据未配置，无法读取存量头像")
	}

	m.mu.Lock()
	if m.status.Running {
		m.mu.Unlock()
		return fmt.Errorf("迁移任务正在进行中")
	}
	m.status = MigrationStatus{
		Running:   true,
		Phase:     "scanning",
		StartedAt: common.FormatBeijingFull(time.Now()),
		Logs:      []string{},
	}
	m.mu.Unlock()

	go m.run(pool, garage, ossCfg)
	return nil
}

func (m *AvatarMigrator) run(pool *pgxpool.Pool, garage *GarageConfig, ossCfg *OSSConfig) {
	ctx := context.Background()
	m.appendLog("开始扫描 Garage 存量头像并连接 OSS...")

	if err := ossCfg.SelfTest(ctx); err != nil {
		m.appendLog("OSS 连通性校验失败: " + err.Error())
		m.mu.Lock()
		m.status.Running = false
		m.status.Phase = "error"
		m.status.Failed = 1
		m.status.EndedAt = common.FormatBeijingFull(time.Now())
		m.mu.Unlock()
		return
	}

	type userRow struct {
		id      uuid.UUID
		name    string
		key     string
		version int64
	}
	rows, err := pool.Query(ctx, `
		SELECT id, username, avatar_key, avatar_version
		FROM users
		WHERE avatar_key IS NOT NULL AND avatar_key <> ''
		ORDER BY reg_seq ASC
	`)
	if err != nil {
		m.appendLog("查询用户头像列表失败: " + err.Error())
		m.mu.Lock()
		m.status.Running = false
		m.status.Phase = "error"
		m.status.Failed = 1
		m.status.EndedAt = common.FormatBeijingFull(time.Now())
		m.mu.Unlock()
		return
	}

	var list []userRow
	for rows.Next() {
		var u userRow
		if err := rows.Scan(&u.id, &u.name, &u.key, &u.version); err == nil {
			list = append(list, u)
		}
	}
	rows.Close()

	m.mu.Lock()
	m.status.Total = len(list)
	m.status.Phase = "migrating"
	m.mu.Unlock()
	m.appendLog(fmt.Sprintf("共发现 %d 个车手头像，开始备份压缩并上传...", len(list)))

	for _, u := range list {
		targetKey := fmt.Sprintf("avatars/%s/%d.jpg", u.id.String(), u.version)
		exists, err := ossCfg.HeadObject(ctx, targetKey)
		if err == nil && exists {
			m.mu.Lock()
			m.status.Skipped++
			m.status.Done++
			m.mu.Unlock()
			continue
		}

		raw, _, err := garage.GetObject(ctx, u.key)
		if err != nil {
			m.appendLog(fmt.Sprintf("[FAIL] %s 读取 Garage(%s) 失败: %v", u.name, u.key, err))
			m.mu.Lock()
			m.status.Failed++
			m.status.Done++
			m.mu.Unlock()
			continue
		}

		// Archive original uncompressed file safely into avatars_orig/ in Garage before compression.
		origKey := "avatars_orig/" + u.key
		_ = garage.PutObject(ctx, origKey, raw, "application/octet-stream")

		jpgBytes, err := TranscodeAvatarToJPEG(raw)
		if err != nil {
			m.appendLog(fmt.Sprintf("[FAIL] %s 图片转码失败: %v", u.name, err))
			m.mu.Lock()
			m.status.Failed++
			m.status.Done++
			m.mu.Unlock()
			continue
		}

		if err := ossCfg.PutObject(ctx, targetKey, jpgBytes, "image/jpeg"); err != nil {
			m.appendLog(fmt.Sprintf("[FAIL] %s 上传 OSS 失败: %v", u.name, err))
			m.mu.Lock()
			m.status.Failed++
			m.status.Done++
			m.mu.Unlock()
			continue
		}

		m.appendLog(fmt.Sprintf("[OK] %s -> %s (%d -> %d bytes)", u.name, targetKey, len(raw), len(jpgBytes)))
		m.mu.Lock()
		m.status.Done++
		m.mu.Unlock()
	}

	m.mu.Lock()
	failedCount := m.status.Failed
	doneCount := m.status.Done
	skippedCount := m.status.Skipped
	m.status.Running = false
	m.status.EndedAt = common.FormatBeijingFull(time.Now())
	if failedCount == 0 {
		m.status.Phase = "completed"
	} else {
		m.status.Phase = "partial_failed"
	}
	m.mu.Unlock()

	if failedCount == 0 {
		if err := model.SetConfig(ctx, pool, "oss_migrated", "1"); err == nil {
			m.appendLog(fmt.Sprintf("迁移全部完成 (%d done, %d skipped)，已开启 OSS 直连 (oss_migrated=1)", doneCount, skippedCount))
		}
	} else {
		m.appendLog(fmt.Sprintf("迁移结束，存在 %d 个失败项，暂不开启 oss_migrated 开关", failedCount))
	}
}
