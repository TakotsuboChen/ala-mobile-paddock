package main

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/controller"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/router"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
)

func main() {
	if os.Getenv("GIN_MODE") == "" {
		gin.SetMode(gin.ReleaseMode)
	}

	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		common.SysError("boot", "DATABASE_URL is required")
		os.Exit(1)
	}
	bindAddr := strings.TrimSpace(os.Getenv("BIND_ADDR"))
	if bindAddr == "" {
		bindAddr = "0.0.0.0:8080"
	}

	subMigrations, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		common.SysError("boot", "load embedded migrations failed: %v", err)
		os.Exit(1)
	}
	model.SetMigrationsFS(subMigrations)

	bootCtx, cancelBoot := context.WithTimeout(context.Background(), 30*time.Second)
	pool, err := model.InitDB(bootCtx, databaseURL)
	cancelBoot()
	if err != nil {
		common.SysError("boot", "database initialization failed: %v", err)
		os.Exit(1)
	}
	defer pool.Close()

	// Seed admin account ONLY when admins table is completely empty.
	adminUser := strings.TrimSpace(os.Getenv("PADDOCK_ADMIN_USER"))
	adminPass := strings.TrimSpace(os.Getenv("PADDOCK_ADMIN_PASS"))
	if err := model.EnsureBootstrapAdmin(context.Background(), pool, adminUser, adminPass); err != nil {
		common.SysError("boot", "ensure admin bootstrap failed: %v", err)
		os.Exit(1)
	}

	jwtSecret, err := model.GetOrCreateJWTSecret(context.Background(), pool, strings.TrimSpace(os.Getenv("JWT_SECRET")))
	if err != nil {
		common.SysError("boot", "load JWT secret failed: %v", err)
		os.Exit(1)
	}
	service.SetJWTSecret(jwtSecret)

	// Purge expired app_logs (>90 days) at startup without failing boot.
	if deleted, err := model.PurgeExpiredAppLogs(context.Background(), pool); err == nil && deleted > 0 {
		common.SysInfo("applog", "purged %d expired app_logs rows (>%d days)", deleted, constant.AppLogRetentionDays)
	}

	garage := service.LoadGarageFromEnv()
	if garage == nil {
		common.SysWarn("storage", "GARAGE_KEY_ID / GARAGE_SECRET not set; Garage fallback disabled unless OSS migrated")
	} else {
		common.SysInfo("storage", "Garage configured: endpoint=%s bucket=%s", garage.Endpoint, garage.Bucket)
	}

	if slices.Contains(os.Args[1:], "--resize-previews-256") {
		resizeCtx, cancelResize := context.WithTimeout(context.Background(), 5*time.Minute)
		err := service.ResizeExistingPreviewsTo256(resizeCtx, pool, garage)
		cancelResize()
		if err != nil {
			common.SysError("livery-resize", "resize previews failed: %v", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	service.StartQQSender(pool)
	service.StartTelegramSender(pool)

	bgCtx, cancelBg := context.WithCancel(context.Background())
	defer cancelBg()
	controller.ReleaseExpiredLiveryClaims(bgCtx, pool)
	go service.StartLiveryPreviewKeepWarmLoop(bgCtx, pool)
	go service.StartGarageHotMirrorPruneLoop(bgCtx, pool, garage)
	go service.StartLiveryAuditReminderLoop(bgCtx, pool)
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-bgCtx.Done():
				return
			case <-ticker.C:
				controller.ReleaseExpiredLiveryClaims(bgCtx, pool)
			}
		}
	}()

	r := router.SetupRouter(pool, garage, embeddedWebDist, "web/dist")
	srv := &http.Server{
		Addr:              bindAddr,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
	}

	common.SysInfo("boot", "Paddock %s (Go %s + React SPA) listening on %s", constant.Version, "1.26", bindAddr)

	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			common.SysError("boot", "HTTP server failed: %v", err)
			os.Exit(1)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	common.SysInfo("boot", "shutting down server cleanly...")
	cancelBg()
	shutCtx, cancelShut := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShut()
	if err := srv.Shutdown(shutCtx); err != nil {
		common.SysWarn("boot", "graceful shutdown timeout: %v", err)
	}
}
