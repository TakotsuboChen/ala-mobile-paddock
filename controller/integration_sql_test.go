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
	defer func() {
		service.WaitBroadcasts()
		_, _ = service.DrainBroadcastQueues()
		cleanup()
	}()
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

	// 8.1.0 (200151) + 4 new DLC tracks (gp_index 16..19) and out-of-range rejection (>=20)
	dlcLap := doJSON(t, r, "POST", "/v1/laps", token, map[string]any{
		"gp_index":     16,
		"version_code": 200151,
		"lap_ms":       91234,
		"pedal_mode":   "dual",
		"tc_mode":      "custom",
		"tc_strength":  "off",
		"abs_mode":     "custom",
		"abs_strength": "off",
	})
	if dlcLap.Code != 200 || !strings.Contains(dlcLap.Body.String(), `"personal_best":true`) {
		t.Fatalf("8.1.0 DLC lap upload failed: %d %s", dlcLap.Code, dlcLap.Body.String())
	}
	dlcBoard := doJSON(t, r, "GET", "/v1/leaderboard/track/16?version=200151", "", nil)
	if dlcBoard.Code != 200 || !strings.Contains(dlcBoard.Body.String(), "滨海湾市街赛道") {
		t.Fatalf("8.1.0 DLC track board failed: %d %s", dlcBoard.Code, dlcBoard.Body.String())
	}
	badGP := doJSON(t, r, "POST", "/v1/laps", token, map[string]any{
		"gp_index":     20,
		"version_code": 200151,
		"lap_ms":       70000,
	})
	if badGP.Code != 400 {
		t.Fatalf("expected 400 for out-of-range gp_index=20, got %d %s", badGP.Code, badGP.Body.String())
	}
	stCheck := doJSON(t, r, "GET", "/api/status", "", nil)
	if stCheck.Code != 200 || !strings.Contains(stCheck.Body.String(), `"🇺🇸 迈阿密国际赛道"`) || !strings.Contains(stCheck.Body.String(), `"code":200151`) {
		t.Fatalf("expected 8.1.0 and 20 tracks in /api/status, got %d %s", stCheck.Code, stCheck.Body.String())
	}
	ovCheck := doJSON(t, r, "GET", "/api/public/overview", "", nil)
	if ovCheck.Code != 200 || !strings.Contains(ovCheck.Body.String(), `"total_tracks":20`) {
		t.Fatalf("expected total_tracks=20 in /api/public/overview, got %d %s", ovCheck.Code, ovCheck.Body.String())
	}

	// Regression checks (2026-11-29):
	// (a) FormatPedalLabel("single") == "单踏板" (not "单线性")
	// (b) zero_assist / gold requires pedal_linear AND tc_off AND abs_off (pedal_mode="off" must NOT get gold)
	// (c) /v1/driver record_count & record_rank aggregate ALL versions, not just latest version
	singleLap := doJSON(t, r, "POST", "/v1/laps", token, map[string]any{
		"gp_index":     17,
		"version_code": 200151,
		"lap_ms":       88000,
		"pedal_mode":   "single",
		"tc_mode":      "custom",
		"tc_strength":  "off",
		"abs_mode":     "custom",
		"abs_strength": "off",
	})
	if singleLap.Code != 200 {
		t.Fatalf("singleLap upload failed: %d %s", singleLap.Code, singleLap.Body.String())
	}
	// DriverTwo holds 2 records ONLY in latest 200151 (gp 18, 19); DriverOne holds 2 in 200150 (gp 1, 5) + 2 in 200151 (gp 16, 17) = 4 total.
	// Also upload gp=18 with pedal_mode="off", tc=off, abs=off to verify zero_assist/gold=false!
	pwHash2, _ := common.HashPassword("password123")
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, pass_hash, reg_seq)
		VALUES ('01940000-0000-7000-8000-000000000002', 'DriverTwo', $1, nextval('user_reg_seq'))
	`, pwHash2); err != nil {
		t.Fatal(err)
	}
	login2 := doJSON(t, r, "POST", "/v1/auth/login", "", map[string]string{
		"username": "DriverTwo",
		"password": "password123",
	})
	if login2.Code != 200 {
		t.Fatalf("login2 failed: %d %s", login2.Code, login2.Body.String())
	}
	var login2Data map[string]any
	_ = json.Unmarshal(login2.Body.Bytes(), &login2Data)
	token2 := login2Data["token"].(string)
	uid2 := login2Data["user_id"].(string)
	// DriverTwo takes records on gp=18 (pedal_mode="off", tc/abs off) and gp=19 in 200151
	for _, gpIdx := range []int{18, 19} {
		rec := doJSON(t, r, "POST", "/v1/laps", token2, map[string]any{
			"gp_index":     gpIdx,
			"version_code": 200151,
			"lap_ms":       87000,
			"pedal_mode":   "off",
			"tc_mode":      "custom",
			"tc_strength":  "off",
			"abs_mode":     "custom",
			"abs_strength": "off",
		})
		if rec.Code != 200 {
			t.Fatalf("driver2 lap gp=%d failed: %d %s", gpIdx, rec.Code, rec.Body.String())
		}
	}
	// If DriverTwo holds 3 in 200151 (gp 18, 19, 0) while DriverOne has 2 in 200150 + 2 in 200151 = 4 across all versions,
	// checking DriverOne (4 total, 2 in latest) vs DriverTwo (3 total, 3 in latest) decisively distinguishes all-versions vs latest-only!
	recD2Gp0 := doJSON(t, r, "POST", "/v1/laps", token2, map[string]any{
		"gp_index":     0,
		"version_code": 200151,
		"lap_ms":       86000,
		"pedal_mode":   "off",
		"tc_mode":      "custom",
		"tc_strength":  "off",
		"abs_mode":     "custom",
		"abs_strength": "off",
	})
	if recD2Gp0.Code != 200 {
		t.Fatalf("driver2 lap gp=0 failed: %d %s", recD2Gp0.Code, recD2Gp0.Body.String())
	}
	// Check single pedal label & zero_assist=true on DriverOne gp=17
	d1Check := doJSON(t, r, "GET", "/v1/driver/"+uid+"?gp_index=17", "", nil)
	if d1Check.Code != 200 || !strings.Contains(d1Check.Body.String(), `"pedal":"单踏板"`) || !strings.Contains(d1Check.Body.String(), `"zero_assist":true`) {
		t.Fatalf("expected 单踏板 + zero_assist=true on gp=17, got %d %s", d1Check.Code, d1Check.Body.String())
	}
	if strings.Contains(d1Check.Body.String(), "单线性") {
		t.Fatalf("unexpected legacy label 单线性 in driver response: %s", d1Check.Body.String())
	}
	// Check DriverOne all-versions record_count=4, record_rank=1 (even though latest 200151 only has 2 vs DriverTwo's 3)
	var d1Parsed struct {
		Profile struct {
			RecordCount int64  `json:"record_count"`
			RecordRank  *int64 `json:"record_rank"`
		} `json:"profile"`
	}
	_ = json.Unmarshal(d1Check.Body.Bytes(), &d1Parsed)
	if d1Parsed.Profile.RecordCount != 4 || d1Parsed.Profile.RecordRank == nil || *d1Parsed.Profile.RecordRank != 1 {
		t.Fatalf("expected DriverOne all-versions record_count=4 record_rank=1, got count=%d rank=%v", d1Parsed.Profile.RecordCount, d1Parsed.Profile.RecordRank)
	}
	// Check DriverTwo: record_count=3, record_rank=2, pedal="原生按键", zero_assist=false, gold=false
	d2Check := doJSON(t, r, "GET", "/v1/driver/"+uid2+"?gp_index=18", "", nil)
	var d2Parsed struct {
		Profile struct {
			Gold        bool   `json:"gold"`
			RecordCount int64  `json:"record_count"`
			RecordRank  *int64 `json:"record_rank"`
		} `json:"profile"`
		Entries []struct {
			Pedal      string `json:"pedal"`
			ZeroAssist bool   `json:"zero_assist"`
		} `json:"entries"`
	}
	_ = json.Unmarshal(d2Check.Body.Bytes(), &d2Parsed)
	if d2Parsed.Profile.RecordCount != 3 || d2Parsed.Profile.RecordRank == nil || *d2Parsed.Profile.RecordRank != 2 || d2Parsed.Profile.Gold {
		t.Fatalf("unexpected DriverTwo profile: %+v", d2Parsed.Profile)
	}
	if len(d2Parsed.Entries) != 1 || d2Parsed.Entries[0].Pedal != "原生按键" || d2Parsed.Entries[0].ZeroAssist {
		t.Fatalf("expected 原生按键 & zero_assist=false for pedal=off, got %+v", d2Parsed.Entries)
	}
	d2ZeroOnly := doJSON(t, r, "GET", "/v1/driver/"+uid2+"?assist=zero", "", nil)
	if !strings.Contains(d2ZeroOnly.Body.String(), `"total":0`) {
		t.Fatalf("expected assist=zero filter to exclude pedal_mode=off laps, got %s", d2ZeroOnly.Body.String())
	}
	tb18 := doJSON(t, r, "GET", "/v1/leaderboard/track/18?version=200151", "", nil)
	if !strings.Contains(tb18.Body.String(), `"gold":false`) {
		t.Fatalf("expected track board gold=false when pedal_mode=off, got %s", tb18.Body.String())
	}
	tb17 := doJSON(t, r, "GET", "/v1/leaderboard/track/17?version=200151", "", nil)
	if !strings.Contains(tb17.Body.String(), `"gold":true`) {
		t.Fatalf("expected track board gold=true when pedal_mode=single + tc/abs off, got %s", tb17.Body.String())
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

func TestAdminLapBroadcastParityPostgres(t *testing.T) {
	pool, r, cleanup := setupTestEnv(t)
	defer func() {
		service.WaitBroadcasts()
		_, _ = service.DrainBroadcastQueues()
		cleanup()
	}()
	service.WaitBroadcasts()
	_, _ = service.DrainBroadcastQueues()
	ctx := context.Background()

	// Configure QQ broadcast group & Telegram broadcast chat (preset rules active when bot_message_rules absent).
	if err := model.SetConfigsTx(ctx, pool, map[string]string{
		"bot_broadcast_groups": "qq-grp-1",
		"tg_broadcast_chats":   "-100123456",
	}); err != nil {
		t.Fatal(err)
	}

	// Create two drivers (one with QQ+TG bound, one with TG username only).
	driver1ID := uuid.Must(uuid.NewV7())
	driver2ID := uuid.Must(uuid.NewV7())
	pwHash, _ := common.HashPassword("driverpass1")
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, pass_hash, reg_seq, member_openid, telegram_id, telegram_username)
		VALUES
			($1, 'AlphaDriver', $3, nextval('user_reg_seq'), 'openid-alpha', 10001, 'alpha_tg'),
			($2, 'BetaDriver', $3, nextval('user_reg_seq'), NULL, 10002, 'beta_tg')
	`, driver1ID, driver2ID, pwHash); err != nil {
		t.Fatal(err)
	}

	// Admin login.
	adminLogin := doJSON(t, r, "POST", "/api/user/login", "", map[string]string{
		"username": "Takotsubo",
		"password": "admin-secret-pw",
	})
	if adminLogin.Code != 200 {
		t.Fatalf("admin login failed: %d %s", adminLogin.Code, adminLogin.Body.String())
	}
	var adminBundle struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(adminLogin.Body.Bytes(), &adminBundle)
	adminTok := adminBundle.Data.AccessToken

	drainBoth := func() ([]string, []*service.BotResponse) {
		service.WaitBroadcasts()
		return service.DrainBroadcastQueues()
	}

	// 1. Admin manual add breaking alltime + version (zero assist -> gold template).
	add1 := doJSON(t, r, "POST", "/api/paddock/laps", adminTok, map[string]any{
		"user_id":      driver1ID.String(),
		"gp_index":     16,
		"version_code": 200151,
		"lap_ms":       90000,
		"pedal_mode":   "dual",
		"tc_mode":      "custom",
		"tc_strength":  "off",
		"abs_mode":     "custom",
		"abs_strength": "off",
	})
	if add1.Code != 200 {
		t.Fatalf("admin add1 failed: %d %s", add1.Code, add1.Body.String())
	}
	var add1Resp struct {
		Data struct {
			LapID string `json:"lap_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(add1.Body.Bytes(), &add1Resp)
	lapAlpha90 := add1Resp.Data.LapID

	qqMsgs, tgMsgs := drainBoth()
	if len(qqMsgs) != 1 || len(tgMsgs) != 1 {
		t.Fatalf("expected 1 QQ + 1 TG broadcast on record_alltime add, got qq=%d tg=%d", len(qqMsgs), len(tgMsgs))
	}
	if !strings.Contains(qqMsgs[0], "刷新了全服历史最快圈速") ||
		!strings.Contains(qqMsgs[0], "金标认证") ||
		!strings.Contains(qqMsgs[0], "AlphaDriver") ||
		!strings.Contains(qqMsgs[0], `<qqbot-at-user id="openid-alpha" />`) ||
		!strings.Contains(qqMsgs[0], "滨海湾市街赛道") {
		t.Fatalf("unexpected QQ add1 payload: %q", qqMsgs[0])
	}
	if !strings.Contains(tgMsgs[0].Text, "刷新了全服历史最快圈速") || !strings.Contains(tgMsgs[0].Text, "@alpha_tg") {
		t.Fatalf("unexpected TG add1 payload: %q", tgMsgs[0].Text)
	}

	// 2. Admin manual add for another version (8.0.6, slower than 8.1.0 alltime) -> breaks ONLY version 8.0.6 record!
	add2 := doJSON(t, r, "POST", "/api/paddock/laps", adminTok, map[string]any{
		"user_id":      driver2ID.String(),
		"gp_index":     16,
		"version_code": 200150,
		"lap_ms":       92000,
	})
	if add2.Code != 200 {
		t.Fatalf("admin add2 failed: %d %s", add2.Code, add2.Body.String())
	}
	var add2Resp struct {
		Data struct {
			LapID string `json:"lap_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(add2.Body.Bytes(), &add2Resp)
	lapBeta92 := add2Resp.Data.LapID

	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 1 || len(tgMsgs) != 1 {
		t.Fatalf("expected 1 QQ + 1 TG broadcast on version record add, got qq=%d tg=%d", len(qqMsgs), len(tgMsgs))
	}
	if !strings.Contains(qqMsgs[0], "刷新了 8.0.6 版本的全服最快圈速") ||
		strings.Contains(qqMsgs[0], "金标认证") ||
		!strings.Contains(qqMsgs[0], "BetaDriver") {
		t.Fatalf("unexpected QQ add2 payload: %q", qqMsgs[0])
	}

	// 2b. Admin manual add tied with existing alltime record (90000ms for Beta, losing created_at tie to Alpha) -> must NOT spuriously re-broadcast Alpha.
	addTie := doJSON(t, r, "POST", "/api/paddock/laps", adminTok, map[string]any{
		"user_id":      driver2ID.String(),
		"gp_index":     16,
		"version_code": 200151,
		"lap_ms":       90000,
	})
	if addTie.Code != 200 {
		t.Fatalf("admin addTie failed: %d %s", addTie.Code, addTie.Body.String())
	}
	var addTieResp struct {
		Data struct {
			LapID string `json:"lap_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(addTie.Body.Bytes(), &addTieResp)
	lapBetaTie90 := addTieResp.Data.LapID
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 0 || len(tgMsgs) != 0 {
		t.Fatalf("expected zero broadcasts on losing tie add, got qq=%v tg=%v", qqMsgs, tgMsgs)
	}

	// 2c. Admin manual add breaking record on gp=17 with pedal_mode="off" + tc/abs off -> must NOT use gold template!
	addOffPedal := doJSON(t, r, "POST", "/api/paddock/laps", adminTok, map[string]any{
		"user_id":      driver2ID.String(),
		"gp_index":     17,
		"version_code": 200151,
		"lap_ms":       85000,
		"pedal_mode":   "off",
		"tc_mode":      "custom",
		"tc_strength":  "off",
		"abs_mode":     "custom",
		"abs_strength": "off",
	})
	if addOffPedal.Code != 200 {
		t.Fatalf("admin addOffPedal failed: %d %s", addOffPedal.Code, addOffPedal.Body.String())
	}
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 1 || len(tgMsgs) != 1 {
		t.Fatalf("expected 1 QQ + 1 TG broadcast on gp=17 record, got qq=%d tg=%d", len(qqMsgs), len(tgMsgs))
	}
	if strings.Contains(qqMsgs[0], "金标认证") || strings.Contains(tgMsgs[0].Text, "金标认证") {
		t.Fatalf("pedal_mode=off record must NOT broadcast gold template: qq=%q tg=%q", qqMsgs[0], tgMsgs[0].Text)
	}

	// 3. Admin manual add slower non-record lap (95000ms on 8.0.6) -> silent.
	addSlow := doJSON(t, r, "POST", "/api/paddock/laps", adminTok, map[string]any{
		"user_id":      driver1ID.String(),
		"gp_index":     16,
		"version_code": 200150,
		"lap_ms":       95000,
	})
	if addSlow.Code != 200 {
		t.Fatalf("admin addSlow failed: %d %s", addSlow.Code, addSlow.Body.String())
	}
	var addSlowResp struct {
		Data struct {
			LapID string `json:"lap_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(addSlow.Body.Bytes(), &addSlowResp)
	lapAlphaSlow95 := addSlowResp.Data.LapID

	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 0 || len(tgMsgs) != 0 {
		t.Fatalf("expected zero broadcasts for slower non-record add, got qq=%v tg=%v", qqMsgs, tgMsgs)
	}

	// 4. Admin edits Beta's 8.0.6 lap from 92000ms -> 89000ms with zero assist -> breaks alltime record!
	updFaster := doJSON(t, r, "PUT", "/api/paddock/laps/"+lapBeta92, adminTok, map[string]any{
		"lap_ms":       89000,
		"pedal_mode":   "dual",
		"tc_mode":      "custom",
		"tc_strength":  "off",
		"abs_mode":     "custom",
		"abs_strength": "off",
	})
	if updFaster.Code != 200 {
		t.Fatalf("admin updFaster failed: %d %s", updFaster.Code, updFaster.Body.String())
	}
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 1 || len(tgMsgs) != 1 {
		t.Fatalf("expected 1 QQ + 1 TG broadcast on edit breaking record, got qq=%d tg=%d", len(qqMsgs), len(tgMsgs))
	}
	if !strings.Contains(qqMsgs[0], "刷新了全服历史最快圈速") ||
		!strings.Contains(qqMsgs[0], "1:29.000") ||
		!strings.Contains(qqMsgs[0], "金标认证") ||
		!strings.Contains(qqMsgs[0], "BetaDriver") {
		t.Fatalf("unexpected QQ edit broadcast: %q", qqMsgs[0])
	}

	// 5. Auto-hidden lap added for a user with hidden_missing_at set does NOT become a record and stays silent;
	//    editing its assist config keeping lap_ms=88000 unhides it and broadcasts gold record_alltime!
	if _, err := pool.Exec(ctx, `UPDATE users SET hidden_missing_at = now() WHERE id = $1`, driver1ID); err != nil {
		t.Fatal(err)
	}
	addHidden := doJSON(t, r, "POST", "/api/paddock/laps", adminTok, map[string]any{
		"user_id":      driver1ID.String(),
		"gp_index":     16,
		"version_code": 200151,
		"lap_ms":       88000,
	})
	if addHidden.Code != 200 {
		t.Fatalf("admin addHidden failed: %d %s", addHidden.Code, addHidden.Body.String())
	}
	var addHiddenResp struct {
		Data struct {
			LapID string `json:"lap_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(addHidden.Body.Bytes(), &addHiddenResp)
	lapHidden88 := addHiddenResp.Data.LapID
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 0 || len(tgMsgs) != 0 {
		t.Fatalf("expected zero broadcasts for auto-hidden backfill lap, got qq=%v tg=%v", qqMsgs, tgMsgs)
	}

	updUnhide := doJSON(t, r, "PUT", "/api/paddock/laps/"+lapHidden88, adminTok, map[string]any{
		"lap_ms":       88000,
		"pedal_mode":   "dual",
		"tc_mode":      "custom",
		"tc_strength":  "off",
		"abs_mode":     "custom",
		"abs_strength": "off",
	})
	if updUnhide.Code != 200 {
		t.Fatalf("admin updUnhide failed: %d %s", updUnhide.Code, updUnhide.Body.String())
	}
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 1 || len(tgMsgs) != 1 {
		t.Fatalf("expected 1 QQ + 1 TG broadcast when editing assist unhides record lap, got qq=%d tg=%d", len(qqMsgs), len(tgMsgs))
	}
	if !strings.Contains(qqMsgs[0], "1:28.000") || !strings.Contains(qqMsgs[0], "金标认证") || !strings.Contains(qqMsgs[0], "AlphaDriver") {
		t.Fatalf("unexpected QQ unhide broadcast: %q", qqMsgs[0])
	}
	// Delete the 88000ms lap so Beta's 89000ms becomes alltime again and triggers delete fallback before step 6.
	if delH := doJSON(t, r, "DELETE", "/api/paddock/laps/"+lapHidden88, adminTok, nil); delH.Code != 200 {
		t.Fatalf("admin delHidden failed: %d %s", delH.Code, delH.Body.String())
	}
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 1 || !strings.Contains(qqMsgs[0], "1:29.000") || !strings.Contains(qqMsgs[0], "BetaDriver") {
		t.Fatalf("expected delete fallback back to Beta 89000ms, got qq=%v tg=%v", qqMsgs, tgMsgs)
	}

	// 6. Admin edits non-record lap (95000ms -> 94000ms) -> silent.
	updSlow := doJSON(t, r, "PUT", "/api/paddock/laps/"+lapAlphaSlow95, adminTok, map[string]any{
		"lap_ms": 94000,
	})
	if updSlow.Code != 200 {
		t.Fatalf("admin updSlow failed: %d %s", updSlow.Code, updSlow.Body.String())
	}
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 0 || len(tgMsgs) != 0 {
		t.Fatalf("expected zero broadcasts on slower edit, got qq=%v tg=%v", qqMsgs, tgMsgs)
	}

	// 6. Admin deletes non-record lap (94000ms) -> silent.
	delSlow := doJSON(t, r, "DELETE", "/api/paddock/laps/"+lapAlphaSlow95, adminTok, nil)
	if delSlow.Code != 200 {
		t.Fatalf("admin delSlow failed: %d %s", delSlow.Code, delSlow.Body.String())
	}
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 0 || len(tgMsgs) != 0 {
		t.Fatalf("expected zero broadcasts on non-record delete, got qq=%v tg=%v", qqMsgs, tgMsgs)
	}

	// 7. Delete version-only record when alltime is held in another version (Beta holds 89000ms in 8.0.6,
	//    while Alpha holds 90000ms in 8.1.0 vs Beta's 90000ms tie, wait: add a 91000ms lap for Alpha in 8.0.6 first
	//    Wait - delete Beta's 90000ms tie lap first (non-record in 8.1.0), then test deleting 8.1.0 alltime-behind-8.0.6 record!):
	//    Right now: 8.0.6 = Beta 89000ms (alltime + v200150), 8.1.0 = Alpha 90000ms (v200151), Beta 90000ms (tie, not record).
	//    Delete Beta's non-record tie lap -> silent.
	delTie := doJSON(t, r, "DELETE", "/api/paddock/laps/"+lapBetaTie90, adminTok, nil)
	if delTie.Code != 200 {
		t.Fatalf("admin delTie failed: %d %s", delTie.Code, delTie.Body.String())
	}
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 0 || len(tgMsgs) != 0 {
		t.Fatalf("expected zero broadcasts on non-record tie delete, got qq=%v tg=%v", qqMsgs, tgMsgs)
	}

	//    Now add an 8.1.0 lap for Beta at 91000ms (slower than Alpha 90000ms), then delete Alpha's 90000ms (8.1.0 version record only, since alltime=89000ms is in 8.0.6) -> broadcasts record_version for Beta 91000ms!
	addBeta91 := doJSON(t, r, "POST", "/api/paddock/laps", adminTok, map[string]any{
		"user_id":      driver2ID.String(),
		"gp_index":     16,
		"version_code": 200151,
		"lap_ms":       91000,
	})
	if addBeta91.Code != 200 {
		t.Fatalf("admin addBeta91 failed: %d %s", addBeta91.Code, addBeta91.Body.String())
	}
	var addBeta91Resp struct {
		Data struct {
			LapID string `json:"lap_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(addBeta91.Body.Bytes(), &addBeta91Resp)
	lapBeta91 := addBeta91Resp.Data.LapID
	_, _ = drainBoth()

	delVerOnly := doJSON(t, r, "DELETE", "/api/paddock/laps/"+lapAlpha90, adminTok, nil)
	if delVerOnly.Code != 200 {
		t.Fatalf("admin delVerOnly failed: %d %s", delVerOnly.Code, delVerOnly.Body.String())
	}
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 1 || len(tgMsgs) != 1 {
		t.Fatalf("expected 1 QQ + 1 TG broadcast on version-only delete fallback, got qq=%d tg=%d", len(qqMsgs), len(tgMsgs))
	}
	if !strings.Contains(qqMsgs[0], "刷新了 8.1.0 版本的全服最快圈速") ||
		!strings.Contains(qqMsgs[0], "BetaDriver") ||
		!strings.Contains(qqMsgs[0], "1:31.000") {
		t.Fatalf("unexpected QQ version-only delete fallback: %q", qqMsgs[0])
	}

	// 8. Admin deletes Beta's 89000ms alltime record (leaving Beta's 91000ms in 8.1.0) -> broadcasts Beta taking record_alltime!
	delAlltime := doJSON(t, r, "DELETE", "/api/paddock/laps/"+lapBeta92, adminTok, nil)
	if delAlltime.Code != 200 {
		t.Fatalf("admin delAlltime failed: %d %s", delAlltime.Code, delAlltime.Body.String())
	}
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 1 || len(tgMsgs) != 1 {
		t.Fatalf("expected 1 QQ + 1 TG broadcast when deleting alltime record leaves fallback, got qq=%d tg=%d", len(qqMsgs), len(tgMsgs))
	}
	if !strings.Contains(qqMsgs[0], "刷新了全服历史最快圈速") ||
		!strings.Contains(qqMsgs[0], "BetaDriver") ||
		!strings.Contains(qqMsgs[0], "1:31.000") {
		t.Fatalf("unexpected QQ delete-fallback broadcast: %q", qqMsgs[0])
	}

	// 9. Admin deletes the sole remaining lap on track -> silent (no replacement record remains).
	delLast := doJSON(t, r, "DELETE", "/api/paddock/laps/"+lapBeta91, adminTok, nil)
	if delLast.Code != 200 {
		t.Fatalf("admin delLast failed: %d %s", delLast.Code, delLast.Body.String())
	}
	qqMsgs, tgMsgs = drainBoth()
	if len(qqMsgs) != 0 || len(tgMsgs) != 0 {
		t.Fatalf("expected zero broadcasts when deleting sole remaining lap, got qq=%v tg=%v", qqMsgs, tgMsgs)
	}
}
