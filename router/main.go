package router

import (
	"embed"
	"io"
	"io/fs"
	"net/http"
	"strings"

	"github.com/TakotsuboChen/ala-mobile-paddock/controller"
	"github.com/TakotsuboChen/ala-mobile-paddock/middleware"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-contrib/gzip"
	"github.com/gin-contrib/static"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

type embedFileSystem struct {
	http.FileSystem
}

func (e embedFileSystem) Exists(_ string, path string) bool {
	if path == "" || path == "/" {
		return false
	}
	clean := strings.TrimPrefix(path, "/")
	f, err := e.Open(clean)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return !info.IsDir()
}

func isBinaryStreamingAPIPath(p string) bool {
	if strings.HasPrefix(p, "/v1/avatar/") || p == "/v1/me/avatar" ||
		strings.HasPrefix(p, "/v1/liveries/blobs/") ||
		strings.HasPrefix(p, "/api/public/docs/assets/") ||
		strings.HasPrefix(p, "/api/public/liveries/previews/") ||
		p == "/api/public/logo" {
		return true
	}
	if strings.HasPrefix(p, "/v1/liveries/submissions/") ||
		strings.HasPrefix(p, "/v1/liveries/mod/submissions/") ||
		strings.HasPrefix(p, "/api/paddock/liveries/submissions/") {
		return strings.Contains(p, "/preview/") || strings.Contains(p, "/proofs/") || strings.Contains(p, "/trial-blob/")
	}
	return false
}

// SetupRouter initializes Gin with Paddock mobile routes, bot webhooks, admin APIs, and NewAPI SPA static server.
func SetupRouter(pool *pgxpool.Pool, garage *service.GarageConfig, buildFS embed.FS, webDistSubdir string) *gin.Engine {
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(middleware.RequestLogger())

	apiCompress := gzip.Gzip(gzip.DefaultCompression)
	r.Use(func(c *gin.Context) {
		p := c.Request.URL.Path
		if (strings.HasPrefix(p, "/v1/") || strings.HasPrefix(p, "/api/")) && !isBinaryStreamingAPIPath(p) {
			apiCompress(c)
			return
		}
		c.Next()
	})

	// Mobile APIs (/v1/*)
	v1 := r.Group("/v1")
	{
		v1.GET("/health", controller.MobileHealth())
		v1.POST("/auth/register-request", controller.MobileRegisterRequest(pool))
		v1.POST("/auth/login", controller.MobileLogin(pool))
		v1.POST("/auth/reset-by-code", controller.MobileResetByCode(pool))

		v1.GET("/avatar/:user_id", controller.MobileAvatarGet(pool, garage))
		v1.GET("/leaderboard/points", controller.MobilePointsLeaderboard(pool))
		v1.GET("/leaderboard/track/:gp_index", controller.MobileTrackLeaderboard(pool))
		v1.GET("/driver/:user_id", controller.MobileDriverDetail(pool))

		authed := v1.Group("", middleware.MobileBearerAuth(pool))
		{
			authed.GET("/me", controller.MobileMe(pool))
			authed.GET("/me/avatar", controller.MobileMeAvatarGet(pool))
			authed.POST("/me/avatar", controller.MobileMeAvatarUpload(pool, garage))
			authed.GET("/me/account", controller.MobileAccountGet(pool))
			authed.PUT("/me/username", controller.MobileUsernameUpdate(pool))
			authed.POST("/me/hide-missing", controller.MobileHideMissing(pool))
			authed.POST("/laps", controller.MobileLapsPost(pool))

			// 涂装系统移动端接口
			authed.GET("/liveries/catalog", controller.MobileLiveryCatalog(pool))
			authed.GET("/liveries/quota", controller.MobileLiveryQuotaGet(pool))
			authed.GET("/liveries/market", controller.MobileLiveryMarket(pool))
			authed.GET("/liveries/packs/:id", controller.MobileLiveryPackDetail(pool))
			authed.POST("/liveries/packs/:id/download", controller.MobileLiveryPackDownload(pool))
			authed.POST("/liveries/packs/:id/withdraw", controller.MobileLiveryAuthorWithdrawPack(pool, garage))
			authed.POST("/liveries/packs/:id/feedback", controller.MobileLiveryPackFeedbackPost(pool))
			authed.GET("/liveries/my/feedbacks", controller.MobileLiveryMyFeedbacks(pool))
			authed.POST("/liveries/sponsor-proofs", controller.MobileLiverySponsorProofSubmit(pool, garage))
			authed.GET("/liveries/feedbacks/:id/proofs/:proof_id", controller.MobileLiveryFeedbackProofGet(pool, garage))
			authed.GET("/liveries/match-real", controller.MobileLiveryMatchReal(pool))
			authed.POST("/liveries/downloads/check-updates", controller.MobileLiveryCheckUpdates(pool))
			authed.GET("/liveries/blobs/:item_id/:version", controller.MobileLiveryBlobGet(pool, garage))

			authed.POST("/liveries/locks/acquire", controller.MobileLiveryLockAcquire(pool))
			authed.POST("/liveries/locks/release", controller.MobileLiveryLockRelease(pool))
			authed.POST("/liveries/submissions", controller.MobileLiveryCreateOrUpdateDraft(pool, garage))
			authed.POST("/liveries/submissions/:id/begin-edit", controller.MobileLiveryBeginDraftEdit(pool, garage))
			authed.POST("/liveries/submissions/:id/commit-edit", controller.MobileLiveryCommitDraftEdit(pool, garage))
			authed.POST("/liveries/submissions/:id/revert-edit", controller.MobileLiveryRevertDraftEdit(pool, garage))
			authed.POST("/liveries/submissions/:id/files", controller.MobileLiveryUploadSlotFile(pool, garage))
			authed.POST("/liveries/submissions/:id/files/swap", controller.MobileLiverySwapSlotFiles(pool, garage))
			authed.PATCH("/liveries/submissions/:id/files/:slot_key", controller.MobileLiveryUpdateSlotFlags(pool, garage))
			authed.DELETE("/liveries/submissions/:id/files/:slot_key", controller.MobileLiveryDeleteSlotFile(pool, garage))
			authed.POST("/liveries/submissions/:id/submit", controller.MobileLiverySubmitDraft(pool, garage))
			authed.POST("/liveries/submissions/:id/reopen", controller.MobileLiveryReopenSubmission(pool))
			authed.POST("/liveries/submissions/:id/proofs", controller.MobileLiveryUploadProofImage(pool, garage))
			authed.DELETE("/liveries/submissions/:id/proofs/:proof_id", controller.MobileLiveryDeleteProofImage(pool, garage))
			authed.GET("/liveries/submissions/:id/proofs/:proof_id", controller.MobileLiverySubmissionProofGet(pool, garage))
			authed.GET("/liveries/my/submissions", controller.MobileLiveryMySubmissions(pool, garage))
			authed.DELETE("/liveries/submissions/:id", controller.MobileLiveryDeleteSubmission(pool, garage))
			authed.GET("/liveries/submissions/:id/preview/:slot_key", controller.MobileLiverySubmissionPreviewGet(pool, garage))
			authed.POST("/liveries/author/feedbacks/:id/handle", controller.MobileLiveryAuthorFeedbackHandle(pool))

			authed.GET("/liveries/mod/submissions", controller.MobileLiveryModQueue(pool))
			authed.GET("/liveries/mod/submissions/:id", controller.MobileLiveryModSubmissionDetail(pool))
			authed.POST("/liveries/mod/submissions/:id/claim", controller.MobileLiveryModClaim(pool))
			authed.POST("/liveries/mod/submissions/:id/unclaim", controller.MobileLiveryModUnclaim(pool))
			authed.GET("/liveries/mod/submissions/:id/trial-manifest", controller.MobileLiveryModTrialManifest(pool))
			authed.GET("/liveries/mod/submissions/:id/trial-blob/:slot_key", controller.MobileLiveryModTrialBlob(pool, garage))
			authed.POST("/liveries/mod/submissions/:id/decide", controller.MobileLiveryModDecide(pool, garage))
			authed.POST("/liveries/mod/packs/:id/feedback-author", controller.MobileLiveryModPackFeedbackAuthor(pool))
			authed.POST("/liveries/mod/packs/:id/ruling", controller.MobileLiveryModPackRuling(pool, garage))
			authed.GET("/liveries/mod/feedbacks", controller.MobileLiveryModFeedbacks(pool))
			authed.POST("/liveries/mod/feedbacks/:id/claim", controller.MobileLiveryModFeedbackClaim(pool))
			authed.POST("/liveries/mod/feedbacks/:id/unclaim", controller.MobileLiveryModFeedbackUnclaim(pool))
			authed.POST("/liveries/mod/feedbacks/:id/handle", controller.MobileLiveryModFeedbackHandle(pool, garage))
		}
	}

	// Bot Webhooks (/qq/*, /tg/*)
	r.GET("/qq/", controller.BotPing())
	r.GET("/qq", controller.BotPing())
	r.POST("/qq/webhook", controller.QQWebhook(pool))
	r.GET("/tg/", controller.BotPing())
	r.GET("/tg", controller.BotPing())
	r.POST("/tg/webhook", controller.TelegramWebhook(pool))

	// NewAPI-style Console APIs (/api/*)
	api := r.Group("/api")
	{
		api.GET("/status", controller.ApiStatus(pool))
		api.GET("/public/logo", controller.ApiPublicLogo(pool))
		api.GET("/public/overview", controller.ApiPublicOverview(pool))
		api.GET("/public/docs", controller.ApiPublicDocsList(pool))
		api.GET("/public/docs/assets/*filepath", controller.ApiPublicDocAssetGet(pool, garage))
		api.GET("/public/docs/page/*path", controller.ApiPublicDocGet(pool))
		api.GET("/public/liveries/previews/*filepath", controller.ApiPublicLiveryPreviewGet(pool, garage))

		api.POST("/user/login", controller.ApiAdminLogin(pool))
		api.POST("/user/auth/refresh", controller.ApiAdminRefresh(pool))
		api.POST("/user/auth/logout", controller.ApiAdminLogout(pool))

		admin := api.Group("", middleware.AdminAuth(pool))
		{
			admin.GET("/user/self", controller.ApiAdminSelfGet())
			admin.PUT("/user/self", controller.ApiAdminSelfUpdate(pool))
			admin.GET("/user/sessions", controller.ApiAdminSessionsList(pool))
			admin.DELETE("/user/sessions/:sid", controller.ApiAdminSessionRevoke(pool))
			admin.POST("/user/sessions/revoke-others", controller.ApiAdminSessionsRevokeOthers(pool))

			admin.GET("/dashboard/overview", controller.ApiDashboardOverview(pool))
			admin.GET("/system/info", controller.ApiSystemInfo(pool, garage))

			paddock := admin.Group("/paddock")
			{
				paddock.GET("/users", controller.ApiAdminUsersList(pool))
				paddock.PUT("/users/:id/username", controller.ApiAdminUserRename(pool))
				paddock.PUT("/users/:id/livery-role", controller.ApiAdminUserSetLiveryModerator(pool))
				paddock.PUT("/users/:id/moderation", controller.ApiAdminUserModeration(pool))
				paddock.POST("/users/:id/reset-password", controller.ApiAdminUserResetPassword(pool))
				paddock.POST("/users/:id/reset-code", controller.ApiAdminUserGenerateResetCode(pool))
				paddock.DELETE("/users/:id", controller.ApiAdminUserDelete(pool))

				paddock.GET("/laps", controller.ApiAdminLapsList(pool))
				paddock.POST("/laps", controller.ApiAdminLapCreate(pool))
				paddock.PUT("/laps/:id", controller.ApiAdminLapUpdate(pool))
				paddock.DELETE("/laps/:id", controller.ApiAdminLapDelete(pool))

				paddock.GET("/logs", controller.ApiAdminLogsList(pool))
				paddock.GET("/logs/runtime", controller.ApiAdminRuntimeLogs())

				paddock.GET("/settings/site", controller.ApiAdminSettingsSiteGet(pool))
				paddock.PUT("/settings/site", controller.ApiAdminSettingsSiteUpdate(pool))

				paddock.GET("/settings/qq", controller.ApiAdminSettingsQQGet(pool))
				paddock.PUT("/settings/qq", controller.ApiAdminSettingsQQUpdate(pool))
				paddock.POST("/settings/qq/refresh-groups", controller.ApiAdminSettingsQQRefreshGroups(pool))

				paddock.GET("/settings/telegram", controller.ApiAdminSettingsTGGet(pool))
				paddock.PUT("/settings/telegram", controller.ApiAdminSettingsTGUpdate(pool))
				paddock.POST("/settings/telegram/refresh-chats", controller.ApiAdminSettingsTGRefreshChats(pool))
				paddock.POST("/settings/telegram/check", controller.ApiAdminSettingsTGCheck(pool))
				paddock.POST("/settings/telegram/set-webhook", controller.ApiAdminSettingsTGSetWebhook(pool))
				paddock.POST("/settings/telegram/backfill", controller.ApiAdminSettingsTGBackfill(pool))

				paddock.GET("/settings/rules", controller.ApiAdminSettingsRulesGet(pool))
				paddock.PUT("/settings/rules", controller.ApiAdminSettingsRulesUpdate(pool))

				paddock.GET("/settings/oss", controller.ApiAdminSettingsOSSGet(pool))
				paddock.PUT("/settings/oss", controller.ApiAdminSettingsOSSUpdate(pool))
				paddock.POST("/oss/test", controller.ApiAdminOSSTest(pool))
				paddock.POST("/oss/migrate", controller.ApiAdminOSSMigrateStart(pool, garage))
				paddock.GET("/oss/migrate/status", controller.ApiAdminOSSMigrateStatus(pool))

				paddock.GET("/settings/livery-storage", controller.ApiAdminSettingsLiveryStorageGet(pool))
				paddock.PUT("/settings/livery-storage", controller.ApiAdminSettingsLiveryStorageUpdate(pool))
				paddock.POST("/livery-storage/test", controller.ApiAdminLiveryStorageTest(pool))
				paddock.POST("/livery-storage/migrate", controller.ApiAdminLiveryR2MigrateStart(pool, garage))
				paddock.GET("/livery-storage/migrate/status", controller.ApiAdminLiveryR2MigrateStatus())
				paddock.POST("/livery-storage/cleanup-garage", controller.ApiAdminLiveryGarageCleanupStart(pool, garage))
				paddock.GET("/livery-storage/cleanup-garage/status", controller.ApiAdminLiveryGarageCleanupStatus())
				paddock.POST("/livery-storage/warmup", controller.ApiAdminLiveryCDNWarmupStart(pool))
				paddock.GET("/livery-storage/warmup/status", controller.ApiAdminLiveryCDNWarmupStatus())

				paddock.GET("/docs", controller.ApiAdminDocsList(pool))
				paddock.POST("/docs", controller.ApiAdminDocCreate(pool))
				paddock.POST("/docs/reorder", controller.ApiAdminDocsReorder(pool))
				paddock.GET("/docs/assets", controller.ApiAdminDocAssetsList(pool))
				paddock.POST("/docs/assets", controller.ApiAdminDocAssetUpload(pool, garage))
				paddock.DELETE("/docs/assets/:id", controller.ApiAdminDocAssetDelete(pool, garage))
				paddock.GET("/docs/:id", controller.ApiAdminDocGet(pool))
				paddock.PUT("/docs/:id", controller.ApiAdminDocUpdate(pool))
				paddock.DELETE("/docs/:id", controller.ApiAdminDocDelete(pool))

				paddock.GET("/liveries/packs", controller.ApiAdminLiveriesPacksList(pool))
				paddock.GET("/liveries/packs/:id", controller.ApiAdminLiveryPackDetail(pool))
				paddock.DELETE("/liveries/packs/:id", controller.ApiAdminLiveryPackDelete(pool, garage))
				paddock.DELETE("/liveries/packs/:id/items/:item_id", controller.ApiAdminLiveryPackItemDelete(pool, garage))
				paddock.GET("/liveries/submissions", controller.ApiAdminLiveriesSubmissionsList(pool))
				paddock.GET("/liveries/submissions/:id/preview/:slot_key", controller.ApiAdminLiverySubmissionPreview(pool, garage))
				paddock.GET("/liveries/submissions/:id/proofs/:proof_id", controller.ApiAdminLiverySubmissionProof(pool, garage))
				paddock.POST("/liveries/submissions/:id/decide", controller.ApiAdminLiverySubmissionDecide(pool, garage))
				paddock.GET("/liveries/feedbacks", controller.ApiAdminLiveryFeedbacksList(pool))
				paddock.GET("/liveries/feedbacks/:id/proofs/:proof_id", controller.ApiAdminLiveryFeedbackProofGet(pool, garage))
				paddock.POST("/liveries/feedbacks/:id/handle", controller.ApiAdminLiveryFeedbackHandle(pool, garage))
				paddock.GET("/liveries/catalog", controller.ApiAdminLiveryCatalogList(pool))
				paddock.POST("/liveries/catalog", controller.ApiAdminLiveryCatalogCreate(pool))
				paddock.DELETE("/liveries/catalog/:id", controller.ApiAdminLiveryCatalogDelete(pool))
			}
		}
	}

	// Embedded React SPA serving + static assets + JSON 404 boundaries (NewAPI pattern).
	subFS, err := fs.Sub(buildFS, webDistSubdir)
	if err == nil {
		indexBytes, readErr := fs.ReadFile(subFS, "index.html")
		serveFS := embedFileSystem{FileSystem: http.FS(subFS)}
		compress := gzip.Gzip(gzip.DefaultCompression)
		var _ static.ServeFileSystem = serveFS

		r.NoRoute(
			func(c *gin.Context) {
				// ServeFrontendFiles sends embedded build files already pre-compressed.
				if !serveFS.Exists("/", c.Request.URL.Path) {
					compress(c)
				}
			},
			middleware.ServeFrontendFiles(serveFS),
			func(c *gin.Context) {
				p := c.Request.URL.Path
				if strings.HasPrefix(p, "/v1") || strings.HasPrefix(p, "/api") || strings.HasPrefix(p, "/assets") || strings.HasPrefix(p, "/static") {
					c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
					return
				}
				if readErr != nil || len(indexBytes) == 0 {
					c.String(http.StatusNotFound, "frontend not built")
					return
				}
				c.Header("Cache-Control", "no-cache")
				c.Data(http.StatusOK, "text/html; charset=utf-8", indexBytes)
			},
		)
	} else {
		io.Discard.Write(nil)
	}

	return r
}
