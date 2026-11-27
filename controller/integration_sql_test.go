package controller_test

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/router"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

var emptyEmbedFS embed.FS

func setupTestEnv(t *testing.T) (*pgxpool.Pool, *gin.Engine, func()) {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping real Postgres integration test")
	}
	if !strings.Contains(dbURL, "127.0.0.1") && !strings.Contains(dbURL, "localhost") && !strings.Contains(dbURL, "@postgres:") {
		t.Fatalf("refusing to run destructive test suite against non-local database host")
	}

	migrationsDir := filepath.Join("..", "migrations")
	model.SetMigrationsFS(os.DirFS(migrationsDir))

	ctx := context.Background()
	pool, err := model.InitDB(ctx, dbURL)
	if err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}

	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE admin_auth_sessions, admins, hidden_missing_laps, app_logs,
		               reset_codes, best_laps, records, laps, pending_regs, sessions, users, configs
		CASCADE
	`)
	if err != nil {
		pool.Close()
		t.Fatalf("wipe tables: %v", err)
	}
	_, _ = pool.Exec(ctx, `SELECT setval('user_reg_seq', 1, false)`)

	passHash, err := common.HashPassword("admin-secret-pw")
	if err != nil {
		t.Fatal(err)
	}
	adminID, _ := uuid.NewV7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO admins (id, username, pass_hash, display_name, auth_version)
		VALUES ($1, 'Takotsubo', $2, 'Takotsubo', 1)
	`, adminID, passHash); err != nil {
		t.Fatal(err)
	}

	secret, _ := model.GetOrCreateJWTSecret(ctx, pool, "")
	service.SetJWTSecret(secret)

	// Start in-process mock Garage S3 server for zero-mock end-to-end avatar testing.
	var mu sync.Mutex
	s3Store := map[string][]byte{}
	mockGarage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			s3Store[r.URL.Path] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := s3Store[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(b)
		case http.MethodDelete:
			delete(s3Store, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))

	garageCfg := &service.GarageConfig{
		Endpoint:  mockGarage.URL,
		Bucket:    "paddock-avatars",
		KeyID:     "mock-key",
		KeySecret: "mock-secret",
		Region:    "garage",
	}

	gin.SetMode(gin.TestMode)
	r := router.SetupRouter(pool, garageCfg, emptyEmbedFS, ".")
	return pool, r, func() {
		mockGarage.Close()
		pool.Close()
	}
}

func doJSON(t *testing.T, r http.Handler, method, path, bearer string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestFullMobileBotAdminPostgresE2E(t *testing.T) {
	pool, r, cleanup := setupTestEnv(t)
	defer cleanup()
	ctx := context.Background()

	// 1. Register request + idempotent repeat + password mismatch 409
	rec1 := doJSON(t, r, "POST", "/v1/auth/register-request", "", map[string]string{
		"username": "DriverOne",
		"password": "password123",
	})
	if rec1.Code != 200 {
		t.Fatalf("register-request want 200 got %d: %s", rec1.Code, rec1.Body.String())
	}
	var regResp map[string]string
	_ = json.Unmarshal(rec1.Body.Bytes(), &regResp)
	code := regResp["reg_code"]
	if len(code) != 8 {
		t.Fatalf("expected 8 char reg_code, got %q", code)
	}
	recSame := doJSON(t, r, "POST", "/v1/auth/register-request", "", map[string]string{
		"username": "DriverOne",
		"password": "password123",
	})
	if recSame.Code != 200 || !strings.Contains(recSame.Body.String(), code) {
		t.Fatalf("idempotent register failed: %d %s", recSame.Code, recSame.Body.String())
	}
	recMismatch := doJSON(t, r, "POST", "/v1/auth/register-request", "", map[string]string{
		"username": "DriverOne",
		"password": "wrongpassword",
	})
	if recMismatch.Code != 409 {
		t.Fatalf("expected 409 mismatch, got %d", recMismatch.Code)
	}

	// 2. Bot core reg_code action (bare keyword without # is ignored; fullwidth ＃ supported)
	bareResp, err := service.ProcessBotMessage(ctx, pool, service.IncomingBotMessage{
		Platform:     service.PlatformQQ,
		Scene:        "group",
		ChatID:       "grp1",
		UserIdentity: "qq-openid-1",
		RawText:      "请问怎么申请围场通行证",
	})
	if err != nil || bareResp != nil {
		t.Fatalf("expected bare keyword without # to stay silent, got %v err=%v", bareResp, err)
	}

	regBotResp, err := service.ProcessBotMessage(ctx, pool, service.IncomingBotMessage{
		Platform:     service.PlatformQQ,
		Scene:        "group",
		ChatID:       "grp1",
		UserIdentity: "qq-openid-1",
		RawText:      "申请围场通行证＃" + code,
	})
	if err != nil || regBotResp == nil || !strings.Contains(regBotResp.Text, "DriverOne") || !strings.Contains(regBotResp.Text, "1 号车手") {
		t.Fatalf("bot reg_code failed: %+v err=%v", regBotResp, err)
	}

	// 3. Login + upload laps + avatar upload (PNG->JPEG via mock Garage)
	loginRec := doJSON(t, r, "POST", "/v1/auth/login", "", map[string]string{
		"username": "DriverOne",
		"password": "password123",
	})
	if loginRec.Code != 200 {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginData map[string]any
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginData)
	token := loginData["token"].(string)
	uid := loginData["user_id"].(string)

	// Upload PNG avatar -> transcoded to JPEG in Garage -> served at /v1/avatar/{uid} -> cooldown blocks second upload
	img := image.NewNRGBA(image.Rect(0, 0, 300, 300))
	for y := 0; y < 300; y++ {
		for x := 0; x < 300; x++ {
			img.Set(x, y, color.NRGBA{R: 255, G: 100, B: 0, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	avReq := httptest.NewRequest(http.MethodPost, "/v1/me/avatar", &pngBuf)
	avReq.Header.Set("Authorization", "Bearer "+token)
	avReq.Header.Set("Content-Type", "image/png")
	avRec := httptest.NewRecorder()
	r.ServeHTTP(avRec, avReq)
	if avRec.Code != 200 || !strings.Contains(avRec.Body.String(), `"uploaded":true`) {
		t.Fatalf("avatar upload failed: %d %s", avRec.Code, avRec.Body.String())
	}
	getAv := doJSON(t, r, "GET", "/v1/avatar/"+uid, "", nil)
	if getAv.Code != 200 || getAv.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("expected 200 jpeg from Garage proxy, got %d %s", getAv.Code, getAv.Header().Get("Content-Type"))
	}
	// Second upload hits 30d cooldown BEFORE storage
	avReq2 := httptest.NewRequest(http.MethodPost, "/v1/me/avatar", bytes.NewReader([]byte{1, 2, 3}))
	avReq2.Header.Set("Authorization", "Bearer "+token)
	avReq2.Header.Set("Content-Type", "image/png")
	avRec2 := httptest.NewRecorder()
	r.ServeHTTP(avRec2, avReq2)
	if avRec2.Code != 429 {
		t.Fatalf("expected 429 avatar cooldown, got %d %s", avRec2.Code, avRec2.Body.String())
	}

	// Upload laps
	lap1 := doJSON(t, r, "POST", "/v1/laps", token, map[string]any{
		"gp_index":     5,
		"version_code": 200150,
		"lap_ms":       61000,
	})
	if lap1.Code != 200 {
		t.Fatalf("lap1 upload failed: %d %s", lap1.Code, lap1.Body.String())
	}

	lap2 := doJSON(t, r, "POST", "/v1/laps", token, map[string]any{
		"gp_index":                5,
		"version_code":            200150,
		"lap_ms":                  62000,
		"pedal_mode":              "dual",
		"tc_mode":                 "custom",
		"tc_strength":             "off",
		"abs_mode":                "custom",
		"abs_strength":            "off",
		"car_id":                  0,
		"car_era":                 0,
		"setup_front_wing_aero":   65.5,
		"setup_rear_wing_aero":    60.0,
		"setup_front_ride_height": 35.0,
		"setup_rear_ride_height":  40.0,
		"setup_brake_bias":        58.5,
		"setup_front_stiffness":   50.0,
		"setup_rear_stiffness":    45.0,
		"setup_front_rollbar":     20.0,
		"setup_rear_rollbar":      80.0,
		"setup_front_camber":      -3.25,
		"setup_rear_camber":       -1.5,
		"setup_front_toe":         -0.05,
		"setup_rear_toe":          0.2,
	})
	if lap2.Code != 200 {
		t.Fatalf("lap2 upload failed: %d %s", lap2.Code, lap2.Body.String())
	}

	lap3 := doJSON(t, r, "POST", "/v1/laps", token, map[string]any{
		"gp_index":     1,
		"version_code": 200150,
		"lap_ms":       85000,
		"pedal_mode":   "invalid",
		"tc_mode":      "invalid",
		"tc_strength":  "invalid",
		"abs_mode":     "invalid",
		"abs_strength": "invalid",
	})
	if lap3.Code != 200 {
		t.Fatalf("lap3 upload failed: %d %s", lap3.Code, lap3.Body.String())
	}

	meRec := doJSON(t, r, "GET", "/v1/me", token, nil)
	if !strings.Contains(meRec.Body.String(), `"total_points":200`) {
		t.Fatalf("expected total_points=200 before hide-missing, got %s", meRec.Body.String())
	}

	// 4. POST /v1/me/hide-missing -> hides ONLY lap1, promotes lap2 (+50% = 150) => total 250 pts!
	hideRec := doJSON(t, r, "POST", "/v1/me/hide-missing", token, map[string]any{})
	if hideRec.Code != 200 || !strings.Contains(hideRec.Body.String(), `"hidden":1`) {
		t.Fatalf("expected hidden=1, got %d %s", hideRec.Code, hideRec.Body.String())
	}
	meAfterHide := doJSON(t, r, "GET", "/v1/me", token, nil)
	if !strings.Contains(meAfterHide.Body.String(), `"total_points":250`) {
		t.Fatalf("expected promoted lap2 +50%% bonus => 250 total_points, got %s", meAfterHide.Body.String())
	}

	// Verify /v1/driver: car_id=0 present, nested setup, label formatting ("双踏板"/"关"/"无效")
	drvRec := doJSON(t, r, "GET", "/v1/driver/"+uid, "", nil)
	if drvRec.Code != 200 {
		t.Fatalf("driver endpoint failed: %d", drvRec.Code)
	}
	bodyStr := drvRec.Body.String()
	if !strings.Contains(bodyStr, `"car_id":0`) || !strings.Contains(bodyStr, `"front_wing_aero":65.5`) || !strings.Contains(bodyStr, `"pedal":"无效"`) {
		t.Fatalf("unexpected driver payload: %s", bodyStr)
	}

	// Auto-hide persistence for new missing lap uploaded after hidden_missing_at
	lap4 := doJSON(t, r, "POST", "/v1/laps", token, map[string]any{
		"gp_index":     5,
		"version_code": 200150,
		"lap_ms":       55000,
	})
	if lap4.Code != 200 || strings.Contains(lap4.Body.String(), `"personal_best":true`) {
		t.Fatalf("expected auto-hidden lap4 NOT to become personal_best: %d %s", lap4.Code, lap4.Body.String())
	}

	// 5. Admin auth (Takotsubo login -> JWT -> refresh -> edit lap4 assist -> auto-unhide promotes lap4!)
	adminLogin := doJSON(t, r, "POST", "/api/user/login", "", map[string]string{
		"username": "Takotsubo",
		"password": "admin-secret-pw",
	})
	if adminLogin.Code != 200 {
		t.Fatalf("admin login failed: %d %s", adminLogin.Code, adminLogin.Body.String())
	}
	var adminBundle struct {
		Success bool `json:"success"`
		Data    struct {
			AccessToken string `json:"access_token"`
			User        struct {
				Username string `json:"username"`
			} `json:"user"`
		} `json:"data"`
	}
	_ = json.Unmarshal(adminLogin.Body.Bytes(), &adminBundle)
	if !adminBundle.Success || adminBundle.Data.User.Username != "Takotsubo" {
		t.Fatalf("unexpected admin bundle: %+v", adminBundle)
	}
	adminTok := adminBundle.Data.AccessToken

	// Admin refresh rotation
	refreshReq := httptest.NewRequest("POST", "/api/user/auth/refresh", strings.NewReader("{}"))
	refreshReq.Header.Set("Content-Type", "application/json")
	for _, ck := range adminLogin.Result().Cookies() {
		refreshReq.AddCookie(ck)
	}
	refreshRec := httptest.NewRecorder()
	r.ServeHTTP(refreshRec, refreshReq)
	if refreshRec.Code != 200 {
		t.Fatalf("refresh failed: %d %s", refreshRec.Code, refreshRec.Body.String())
	}

	// Old access token must now fail after session refresh rotation (session_version bumped 1 -> 2).
	oldTokRec := doJSON(t, r, "GET", "/api/paddock/laps?q=DriverOne&gp_index=5", adminTok, nil)
	if oldTokRec.Code != 401 {
		t.Fatalf("expected pre-rotation token to be rejected 401, got %d", oldTokRec.Code)
	}
	var refreshedBundle struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(refreshRec.Body.Bytes(), &refreshedBundle)
	adminTok = refreshedBundle.Data.AccessToken

	// Admin updates lap4 (the 55000ms auto-hidden lap) to complete assist -> AutoHiddenSQLExpr becomes false & promotes lap4!
	lapsList := doJSON(t, r, "GET", "/api/paddock/laps?q=DriverOne&gp_index=5", adminTok, nil)
	if lapsList.Code != 200 {
		t.Fatalf("admin laps list failed: %d", lapsList.Code)
	}
	var lapsResp struct {
		Data struct {
			Items []struct {
				ID    string `json:"id"`
				LapMs int32  `json:"lap_ms"`
			} `json:"items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(lapsList.Body.Bytes(), &lapsResp)
	var lap4ID string
	for _, it := range lapsResp.Data.Items {
		if it.LapMs == 55000 {
			lap4ID = it.ID
		}
	}
	if lap4ID == "" {
		t.Fatalf("expected to find lap4 (55000ms) in admin list")
	}
	updLap := doJSON(t, r, "PUT", "/api/paddock/laps/"+lap4ID, adminTok, map[string]any{
		"lap_ms":       55000,
		"pedal_mode":   "dual",
		"tc_mode":      "custom",
		"tc_strength":  "off",
		"abs_mode":     "custom",
		"abs_strength": "off",
	})
	if updLap.Code != 200 {
		t.Fatalf("admin lap update failed: %d %s", updLap.Code, updLap.Body.String())
	}
	// Verify lap4 promoted cleanly into best_laps!
	var bestMs int32
	_ = pool.QueryRow(ctx, `SELECT lap_ms FROM best_laps WHERE user_id = $1::uuid AND gp_index = 5`, uid).Scan(&bestMs)
	if bestMs != 55000 {
		t.Fatalf("expected completing assist on auto-hidden lap4 to unhide & promote 55000ms, got best_laps.lap_ms=%d", bestMs)
	}

	// Admin changes OWN username from Takotsubo -> Takotsubo2 using ID (never hardcoded 'admin'!)
	selfUpd := doJSON(t, r, "PUT", "/api/user/self", adminTok, map[string]any{
		"username": "Takotsubo2",
	})
	if selfUpd.Code != 200 || !strings.Contains(selfUpd.Body.String(), `"Takotsubo2"`) {
		t.Fatalf("admin self rename failed: %d %s", selfUpd.Code, selfUpd.Body.String())
	}

	// OSS migrated 302 redirect test
	_ = model.SetConfigsTx(ctx, pool, map[string]string{
		"oss_endpoint":   "oss-cn-hangzhou.aliyuncs.com",
		"oss_bucket":     "ala-mobile-paddock",
		"oss_region":     "cn-hangzhou",
		"oss_key_id":     "ak",
		"oss_key_secret": "sk",
		"oss_migrated":   "1",
	})
	ossAvRec := doJSON(t, r, "GET", "/v1/avatar/"+uid, "", nil)
	if ossAvRec.Code != http.StatusFound || !strings.HasPrefix(ossAvRec.Header().Get("Location"), "https://ala-mobile-paddock.oss-cn-hangzhou.aliyuncs.com/avatars/"+uid+"/") {
		t.Fatalf("expected 302 OSS redirect, got %d loc=%q", ossAvRec.Code, ossAvRec.Header().Get("Location"))
	}

	// LoadRules never falls back to presets when key exists in DB
	_ = model.SetConfig(ctx, pool, "bot_message_rules", "[]")
	rules, existed, err := service.LoadRules(ctx, pool)
	if err != nil || !existed || len(rules) != 0 {
		t.Fatalf("CRITICAL: expected empty rules when key='[]' exists, got len=%d existed=%v err=%v", len(rules), existed, err)
	}
}

func TestLegacySqlxUpgradeAndWebhooks(t *testing.T) {
	pool, r, cleanup := setupTestEnv(t)
	defer cleanup()
	ctx := context.Background()

	// Simulate existing production Postgres upgraded from Rust 1.0.1 (_sqlx_migrations 1..13 already applied,
	// paddock_go_migrations dropped as if Go 2.0.0 runs on production VPS for the first time!).
	_, err := pool.Exec(ctx, `DROP TABLE IF EXISTS paddock_go_migrations`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS _sqlx_migrations (
			version BIGINT PRIMARY KEY,
			description TEXT NOT NULL DEFAULT '',
			installed_on TIMESTAMPTZ NOT NULL DEFAULT now(),
			success BOOLEAN NOT NULL DEFAULT TRUE,
			checksum BYTEA NOT NULL DEFAULT '\x00',
			execution_time BIGINT NOT NULL DEFAULT 1
		)
	`)
	if err != nil {
		t.Fatal(err)
	}
	for v := 1; v <= 13; v++ {
		_, _ = pool.Exec(ctx, `INSERT INTO _sqlx_migrations (version, description, success) VALUES ($1, 'legacy', TRUE) ON CONFLICT DO NOTHING`, v)
	}

	// Re-run Go migrations against existing schema + data: MUST succeed idempotently without touching admins/users/configs!
	if err := model.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("upgrade migration from sqlx v13 failed: %v", err)
	}
	// EnsureBootstrapAdmin with env PADDOCK_ADMIN_USER=admin MUST leave existing 'Takotsubo' alone!
	if err := model.EnsureBootstrapAdmin(ctx, pool, "admin", "some-other-pass"); err != nil {
		t.Fatal(err)
	}
	var adminCount int
	var adminName string
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM admins`).Scan(&adminCount)
	_ = pool.QueryRow(ctx, `SELECT username FROM admins LIMIT 1`).Scan(&adminName)
	if adminCount != 1 || adminName != "Takotsubo" {
		t.Fatalf("expected existing single admin Takotsubo preserved, got count=%d name=%q", adminCount, adminName)
	}

	// Test QQ op=13 webhook validation with Ed25519 signature verification
	_ = model.SetConfigsTx(ctx, pool, map[string]string{
		"bot_app_secret":    "my-qq-app-secret",
		"tg_webhook_secret": "tg-secret-xyz",
	})
	challengeBody := []byte(`{"op":13,"d":{"plain_token":"tok_abc","event_ts":"1700000100"}}`)
	ts := "1700000100"
	// Compute outer webhook request signature
	sigHex := service.SignQQCallbackValidation("my-qq-app-secret", ts, string(challengeBody))
	qqReq := httptest.NewRequest(http.MethodPost, "/qq/webhook", bytes.NewReader(challengeBody))
	qqReq.Header.Set("X-Signature-Timestamp", ts)
	qqReq.Header.Set("X-Signature-Ed25519", sigHex)
	qqRec := httptest.NewRecorder()
	r.ServeHTTP(qqRec, qqReq)
	if qqRec.Code != 200 || !strings.Contains(qqRec.Body.String(), `"plain_token":"tok_abc"`) {
		t.Fatalf("QQ op=13 challenge failed: %d %s", qqRec.Code, qqRec.Body.String())
	}

	// Bad QQ signature -> 401
	qqBad := httptest.NewRequest(http.MethodPost, "/qq/webhook", bytes.NewReader(challengeBody))
	qqBad.Header.Set("X-Signature-Timestamp", ts)
	qqBad.Header.Set("X-Signature-Ed25519", strings.Repeat("00", 64))
	qqBadRec := httptest.NewRecorder()
	r.ServeHTTP(qqBadRec, qqBad)
	if qqBadRec.Code != 401 {
		t.Fatalf("expected 401 on invalid QQ signature, got %d", qqBadRec.Code)
	}

	// Telegram secret check
	tgBad := httptest.NewRequest(http.MethodPost, "/tg/webhook", strings.NewReader(`{"update_id":1}`))
	tgBad.Header.Set("X-Telegram-Bot-Api-Secret-Token", "wrong")
	tgBadRec := httptest.NewRecorder()
	r.ServeHTTP(tgBadRec, tgBad)
	if tgBadRec.Code != 401 {
		t.Fatalf("expected 401 on wrong TG webhook secret, got %d", tgBadRec.Code)
	}
	tgOK := httptest.NewRequest(http.MethodPost, "/tg/webhook", strings.NewReader(`{"update_id":2}`))
	tgOK.Header.Set("X-Telegram-Bot-Api-Secret-Token", "tg-secret-xyz")
	tgOKRec := httptest.NewRecorder()
	r.ServeHTTP(tgOKRec, tgOK)
	if tgOKRec.Code != 200 {
		t.Fatalf("expected 200 on valid TG webhook secret, got %d", tgOKRec.Code)
	}

	// Public status + dashboard overview
	stRec := doJSON(t, r, "GET", "/api/status", "", nil)
	if stRec.Code != 200 || !strings.Contains(stRec.Body.String(), `"version":"2.0.0"`) {
		t.Fatalf("unexpected /api/status: %d %s", stRec.Code, stRec.Body.String())
	}
}
