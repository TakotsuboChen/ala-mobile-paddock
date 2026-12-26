package controller_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/controller"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/router"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func setupLiveryR2Env(t *testing.T, handler http.Handler, garageKeys map[string][]byte) (*pgxpool.Pool, *gin.Engine, map[string][]byte, func()) {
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
		               reset_codes, best_laps, records, laps, pending_regs, sessions, users, configs,
		               paddock_docs, paddock_doc_assets,
		               livery_violation_records, livery_feedbacks, livery_pack_downloads, livery_submission_review_events, livery_submissions, livery_items, livery_packs
		CASCADE
	`)
	if err != nil {
		pool.Close()
		t.Fatalf("wipe tables: %v", err)
	}
	_, _ = pool.Exec(ctx, `SELECT setval('user_reg_seq', 1, false)`)

	passHash, _ := common.HashPassword("admin-secret-pw")
	adminID, _ := uuid.NewV7()
	_, _ = pool.Exec(ctx, `
		INSERT INTO admins (id, username, pass_hash, display_name, auth_version)
		VALUES ($1, 'Takotsubo', $2, 'Takotsubo', 1)
	`, adminID, passHash)

	secret, _ := model.GetOrCreateJWTSecret(ctx, pool, "")
	service.SetJWTSecret(secret)

	var gMu sync.Mutex
	mockGarage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.Contains(auth, "/paddock/s3/aws4_request") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`<Error><Code>AuthorizationHeaderMalformed</Code><Region>paddock</Region></Error>`))
			return
		}
		gMu.Lock()
		defer gMu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			garageKeys[r.URL.Path] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := garageKeys[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(b)
		case http.MethodHead:
			if _, ok := garageKeys[r.URL.Path]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			delete(garageKeys, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			if handler != nil {
				handler.ServeHTTP(w, r)
				return
			}
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))

	garageCfg := &service.GarageConfig{
		Endpoint:  mockGarage.URL,
		Bucket:    "avatars",
		KeyID:     "mock-key",
		KeySecret: "mock-secret",
		Region:    "paddock",
	}

	gin.SetMode(gin.TestMode)
	r := router.SetupRouter(pool, garageCfg, emptyEmbedFS, ".")
	return pool, r, garageKeys, func() {
		mockGarage.Close()
		pool.Close()
	}
}

func TestLiveryR2StagingSeparationFailClosedSplitDomainsAndTwoStageMigration(t *testing.T) {
	garageStore := map[string][]byte{}
	pool, r, _, cleanup := setupLiveryR2Env(t, nil, garageStore)
	defer cleanup()
	ctx := context.Background()

	// Start controllable mock R2 S3 server.
	var r2Mu sync.Mutex
	r2Store := map[string][]byte{}
	var r2ForceBlobFail atomic.Bool
	r2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/livery-r2-bucket/")
		if strings.HasPrefix(key, "liveries/staging/") {
			t.Errorf("R2 received unexpected staging request: %s %s", r.Method, key)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodPut && r2ForceBlobFail.Load() && strings.HasPrefix(key, "liveries/blobs/") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		r2Mu.Lock()
		defer r2Mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			r2Store[key] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := r2Store[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		case http.MethodHead:
			if _, ok := r2Store[key]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			delete(r2Store, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer r2Srv.Close()

	// Mock CDN for end-to-end admin probe.
	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleanKey := strings.TrimLeft(r.URL.Path, "/")
		r2Mu.Lock()
		b, ok := r2Store[cleanKey]
		r2Mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("X-Cache", "HIT")
		_, _ = w.Write(b)
	}))
	defer cdnSrv.Close()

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

	// 1. Validate fail-closed admin validation: turning on r2 without credentials must fail 400.
	badSave := doJSON(t, r, "PUT", "/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_storage_mode": "r2",
	})
	if badSave.Code != 400 {
		t.Fatalf("expected 400 when enabling R2 without credentials, got %d: %s", badSave.Code, badSave.Body.String())
	}

	// Also Type-A without key must fail 400.
	badAuthSave := doJSON(t, r, "PUT", "/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_storage_mode":  "garage_oss",
		"livery_cdn_auth_type": "doge_type_a",
	})
	if badAuthSave.Code != 400 {
		t.Fatalf("expected 400 when enabling Type-A without secret key, got %d", badAuthSave.Code)
	}

	// 2. Seed one legacy published livery under legacy garage mode BEFORE switching to R2.
	authorID, authorTok := insertDriverUserWithSession(t, ctx, pool, "LegacyCreator")
	modID, modTok := insertDriverUserWithSession(t, ctx, pool, "R2Moderator")
	_, _ = pool.Exec(ctx, `UPDATE users SET is_livery_moderator = TRUE WHERE id = $1`, modID)
	_ = authorID

	pngData := makeTestPNG(t, 2048, 2048, color.RGBA{R: 255, G: 80, B: 0, A: 255})
	legDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"era":         1,
		"title":       "Legacy Garage Pack",
		"is_original": false,
	})
	if legDraft.Code != 200 {
		t.Fatalf("legacy create draft failed: %d %s", legDraft.Code, legDraft.Body.String())
	}
	var legDraftOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(legDraft.Body.Bytes(), &legDraftOut)
	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+legDraftOut.SubmissionID+"/files", authorTok, map[string]string{
		"era": "1", "team_id": "11", "slot_type": "livery", "car_or_driver_id": "22",
	}, "car.png", pngData); up.Code != 200 {
		t.Fatalf("legacy upload failed: %d %s", up.Code, up.Body.String())
	}
	if sub := doJSON(t, r, "POST", "/v1/liveries/submissions/"+legDraftOut.SubmissionID+"/submit", authorTok, map[string]any{}); sub.Code != 200 {
		t.Fatalf("legacy submit failed: %d %s", sub.Code, sub.Body.String())
	}
	if clm := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+legDraftOut.SubmissionID+"/claim", modTok, nil); clm.Code != 200 {
		t.Fatalf("legacy claim failed: %d %s", clm.Code, clm.Body.String())
	}
	legPackID := approveAndWaitPackID(t, pool, r, legDraftOut.SubmissionID, modTok)
	legApproveOut := struct{ PackID string }{PackID: legPackID}

	// 3. Configure R2 + split preview/blob CDN + DogeCloud Type-A via admin API & run full self-test.
	saveOK := doJSON(t, r, "PUT", "/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_storage_mode":     "r2",
		"livery_r2_endpoint":      r2Srv.URL,
		"livery_r2_bucket":        "livery-r2-bucket",
		"livery_r2_key_id":        "ak-r2",
		"livery_r2_key_secret":    "sk-r2",
		"livery_r2_use_proxy":     false,
		"livery_public_base":      cdnSrv.URL,
		"livery_blob_public_base": "https://livery-bak.takotsubo.cloud",
		"livery_cdn_auth_type":    "doge_type_a",
		"livery_cdn_auth_key":     "DogeTestKey123",
		"livery_cdn_auth_ttl":     600,
		"livery_cdn_auto_warm":    false,
	})
	if saveOK.Code != 200 {
		t.Fatalf("save livery storage failed: %d %s", saveOK.Code, saveOK.Body.String())
	}

	// SelfTest with public preview CDN pointed at cdnSrv & unreachable external blob domain will report preview OK.
	testSave := doJSON(t, r, "PUT", "/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_storage_mode":     "r2",
		"livery_r2_endpoint":      r2Srv.URL,
		"livery_r2_bucket":        "livery-r2-bucket",
		"livery_r2_key_id":        "ak-r2",
		"livery_r2_use_proxy":     false,
		"livery_public_base":      cdnSrv.URL,
		"livery_blob_public_base": cdnSrv.URL,
		"livery_cdn_auth_type":    "doge_type_a",
		"livery_cdn_auth_ttl":     600,
	})
	if testSave.Code != 200 {
		t.Fatalf("update for CDN selftest failed: %d %s", testSave.Code, testSave.Body.String())
	}
	probeRec := doJSON(t, r, "POST", "/api/paddock/livery-storage/test", adminTok, nil)
	if probeRec.Code != 200 {
		t.Fatalf("selftest API failed: %d %s", probeRec.Code, probeRec.Body.String())
	}
	var probeOut struct {
		Data service.R2SelfTestReport `json:"data"`
	}
	_ = json.Unmarshal(probeRec.Body.Bytes(), &probeOut)
	if !probeOut.Data.Direct.OK || !probeOut.Data.PreviewCDN.OK || !probeOut.Data.BlobCDN.OK {
		t.Fatalf("expected direct & CDN probes OK, got: %+v", probeOut.Data)
	}

	// Restore split domain configuration (preview = cdnSrv, blob = https://livery-bak.takotsubo.cloud).
	_ = doJSON(t, r, "PUT", "/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_storage_mode":     "r2",
		"livery_r2_endpoint":      r2Srv.URL,
		"livery_r2_bucket":        "livery-r2-bucket",
		"livery_r2_key_id":        "ak-r2",
		"livery_r2_use_proxy":     false,
		"livery_public_base":      cdnSrv.URL,
		"livery_blob_public_base": "https://livery-bak.takotsubo.cloud",
		"livery_cdn_auth_type":    "doge_type_a",
		"livery_cdn_auth_ttl":     600,
	})

	// 4. New submission under R2 mode: staging + proof image must stay in Garage ONLY; test Fail-Closed approval rollback when R2 blob fails; then retry approval succeeds!
	r2Draft := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"era":         1,
		"title":       "New R2 Pack",
		"is_original": true,
	})
	if r2Draft.Code != 200 {
		t.Fatalf("r2 create draft failed: %d %s", r2Draft.Code, r2Draft.Body.String())
	}
	var r2DraftOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(r2Draft.Body.Bytes(), &r2DraftOut)
	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+r2DraftOut.SubmissionID+"/files", authorTok, map[string]string{
		"era": "1", "team_id": "12", "slot_type": "livery", "car_or_driver_id": "24",
	}, "car2.png", pngData); up.Code != 200 {
		t.Fatalf("r2 staging upload failed: %d %s", up.Code, up.Body.String())
	}
	proofPNG := makeTestPNG(t, 256, 256, color.RGBA{R: 0, G: 180, B: 255, A: 255})
	if prUp := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+r2DraftOut.SubmissionID+"/proofs", authorTok, nil, "proof.png", proofPNG); prUp.Code != 200 {
		t.Fatalf("r2 proof upload failed: %d %s", prUp.Code, prUp.Body.String())
	}

	// Verify staging & proof stayed in Garage with zero objects written to R2 yet.
	r2Mu.Lock()
	r2CountBeforeApprove := len(r2Store)
	r2Mu.Unlock()
	if r2CountBeforeApprove != 0 {
		t.Fatalf("expected 0 objects in R2 before approval, got %d", r2CountBeforeApprove)
	}

	if sub := doJSON(t, r, "POST", "/v1/liveries/submissions/"+r2DraftOut.SubmissionID+"/submit", authorTok, map[string]any{}); sub.Code != 200 {
		t.Fatalf("r2 submit failed: %d %s", sub.Code, sub.Body.String())
	}
	if clm := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+r2DraftOut.SubmissionID+"/claim", modTok, nil); clm.Code != 200 {
		t.Fatalf("r2 claim failed: %d %s", clm.Code, clm.Body.String())
	}

	restoreRetry := controller.SetAsyncPublishRetryDelaysForTest([]time.Duration{0, 10 * time.Millisecond})
	defer restoreRetry()

	// Force R2 blob PUT failure -> /decide returns 200 {status: "publishing"} immediately, then background
	// async publish exhausts fast retries, rolls back to 'pending', leaves 0 orphaned objects in R2 or Garage,
	// and retrying after R2 recovery publishes cleanly to R2 + Garage Hot Mirror + Core Shield!
	garageProdBeforeFail := make(map[string]struct{})
	for k := range garageStore {
		if strings.HasPrefix(k, "/avatars/liveries/previews/") || strings.HasPrefix(k, "/avatars/liveries/blobs/") {
			garageProdBeforeFail[k] = struct{}{}
		}
	}
	r2ForceBlobFail.Store(true)
	failDecide := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+r2DraftOut.SubmissionID+"/decide", modTok, map[string]any{
		"decision": "approve",
	})
	if failDecide.Code != 200 || !stringsContains(failDecide.Body.String(), `"publishing"`) {
		t.Fatalf("expected 200 {status: publishing} immediately from async decide, got %d %s", failDecide.Code, failDecide.Body.String())
	}
	controller.WaitAsyncLiveryPublishesForTest()
	var rbStatus string
	_ = pool.QueryRow(ctx, `SELECT status FROM livery_submissions WHERE id = $1`, r2DraftOut.SubmissionID).Scan(&rbStatus)
	if rbStatus != "pending" {
		t.Fatalf("expected failed async publish to roll submission back to 'pending', got %q", rbStatus)
	}
	r2Mu.Lock()
	r2AfterFail := len(r2Store)
	r2Mu.Unlock()
	if r2AfterFail != 0 {
		t.Fatalf("expected 0 leaked objects in R2 after Fail-Closed rollback, got %d", r2AfterFail)
	}
	for k := range garageStore {
		if strings.HasPrefix(k, "/avatars/liveries/previews/") || strings.HasPrefix(k, "/avatars/liveries/blobs/") {
			if _, preexisted := garageProdBeforeFail[k]; !preexisted {
				t.Fatalf("expected 0 newly leaked prod keys in Garage after R2 Fail-Closed rollback, found: %s", k)
			}
		}
	}

	// Recover R2, reclaim, and retry approval -> async R2 promotion succeeds and retains Garage Hot Mirror!
	r2ForceBlobFail.Store(false)
	if clm2 := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+r2DraftOut.SubmissionID+"/claim", modTok, nil); clm2.Code != 200 {
		t.Fatalf("r2 re-claim failed: %d %s", clm2.Code, clm2.Body.String())
	}
	r2ApprovePackID := approveAndWaitPackID(t, pool, r, r2DraftOut.SubmissionID, modTok)
	r2ApproveOut := struct{ PackID string }{PackID: r2ApprovePackID}

	var newItemID, newPreviewKey, newBlobKey, newItemBackend string
	if err := pool.QueryRow(ctx, `
		SELECT id::text, preview_key, blob_key, storage_backend FROM livery_items WHERE pack_id = $1 LIMIT 1
	`, r2ApproveOut.PackID).Scan(&newItemID, &newPreviewKey, &newBlobKey, &newItemBackend); err != nil || newItemBackend != "r2" {
		t.Fatalf("expected item published directly to storage_backend='r2', got %q err=%v", newItemBackend, err)
	}
	// Staging keys (including proof images) for approved submission must be cleaned from Garage immediately.
	for k := range garageStore {
		if strings.Contains(k, "liveries/staging/"+r2DraftOut.SubmissionID+"/") {
			t.Fatalf("expected approved submission staging key cleaned from Garage, still found: %s", k)
		}
	}
	r2Mu.Lock()
	_, previewInR2 := r2Store[newPreviewKey]
	_, blobInR2 := r2Store[newBlobKey]
	r2Mu.Unlock()
	if !previewInR2 || !blobInR2 {
		t.Fatalf("expected published preview & blob in R2: preview=%v blob=%v", previewInR2, blobInR2)
	}
	// Hot Mirror check: Garage retains published blob copy so emergency ?proxy=1 avoids R2 roundtrips.
	if _, existsInGarage := garageStore["/avatars/"+newBlobKey]; !existsInGarage {
		t.Fatalf("expected Garage hot mirror retained for instant ?proxy=1 fallback: %s", newBlobKey)
	}

	// 5. Verify split domain URLs: preview stays on PublicBase (NO Type-A), .aliv 302 targets BlobPublicBase WITH Type-A auth_key!
	detailRec := doJSON(t, r, "GET", "/v1/liveries/packs/"+r2ApproveOut.PackID, authorTok, nil)
	if detailRec.Code != 200 {
		t.Fatalf("pack detail failed: %d %s", detailRec.Code, detailRec.Body.String())
	}
	var detailOut struct {
		Pack struct {
			CoverURL string `json:"cover_url"`
		} `json:"pack"`
		Items []struct {
			PreviewURL string `json:"preview_url"`
		} `json:"items"`
	}
	_ = json.Unmarshal(detailRec.Body.Bytes(), &detailOut)
	if !strings.HasPrefix(detailOut.Pack.CoverURL, cdnSrv.URL+"/liveries/previews/") || strings.Contains(detailOut.Pack.CoverURL, "auth_key=") {
		t.Fatalf("expected cover_url on PublicBase without Type-A params, got: %s", detailOut.Pack.CoverURL)
	}
	if len(detailOut.Items) != 1 || !strings.HasPrefix(detailOut.Items[0].PreviewURL, cdnSrv.URL+"/liveries/previews/") || strings.Contains(detailOut.Items[0].PreviewURL, "auth_key=") {
		t.Fatalf("expected preview_url on PublicBase without Type-A params, got: %+v", detailOut.Items)
	}

	blobReq := httptest.NewRequest(http.MethodGet, "/v1/liveries/blobs/"+newItemID+"/1", nil)
	blobReq.Header.Set("Authorization", "Bearer "+authorTok)
	blobRec := httptest.NewRecorder()
	r.ServeHTTP(blobRec, blobReq)
	if blobRec.Code != http.StatusFound {
		t.Fatalf("expected 302 Found for .aliv blob download, got %d: %s", blobRec.Code, blobRec.Body.String())
	}
	loc := blobRec.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://livery-bak.takotsubo.cloud/"+newBlobKey+"?auth_key=") {
		t.Fatalf("expected 302 location on BlobPublicBase with DogeCloud Type-A auth_key, got: %s", loc)
	}

	// Verify empty PublicBase + empty BlobPublicBase safely falls back to backend proxy streaming WITHOUT leaking private R2 endpoint.
	_ = doJSON(t, r, "PUT", "/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_storage_mode":     "r2",
		"livery_r2_endpoint":      r2Srv.URL,
		"livery_r2_bucket":        "livery-r2-bucket",
		"livery_r2_key_id":        "ak-r2",
		"livery_public_base":      "",
		"livery_blob_public_base": "",
		"livery_cdn_auth_type":    "none",
	})
	proxyBlobReq := httptest.NewRequest(http.MethodGet, "/v1/liveries/blobs/"+newItemID+"/1", nil)
	proxyBlobReq.Header.Set("Authorization", "Bearer "+authorTok)
	proxyBlobRec := httptest.NewRecorder()
	r.ServeHTTP(proxyBlobRec, proxyBlobReq)
	if proxyBlobRec.Code != http.StatusOK || !bytes.HasPrefix(proxyBlobRec.Body.Bytes(), []byte("ALIV1")) {
		t.Fatalf("expected direct backend ALIV1 stream fallback when CDN domains empty, got %d len=%d", proxyBlobRec.Code, proxyBlobRec.Body.Len())
	}

	// 6. Phase 1 migration: migrate legacy Garage pack -> R2 (must verify HeadObject and NEVER delete Garage copies yet).
	var legPrevKey, legBlobKey string
	_ = pool.QueryRow(ctx, `SELECT preview_key, blob_key FROM livery_items WHERE pack_id = $1`, legApproveOut.PackID).Scan(&legPrevKey, &legBlobKey)
	if _, ok := garageStore["/avatars/"+legBlobKey]; !ok {
		t.Fatalf("precondition failed: legacy blob missing in Garage")
	}

	migStart := doJSON(t, r, "POST", "/api/paddock/livery-storage/migrate", adminTok, nil)
	if migStart.Code != 200 {
		t.Fatalf("start migration failed: %d %s", migStart.Code, migStart.Body.String())
	}
	dlDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(dlDeadline) {
		st := service.LiveryR2Migrator.Status()
		if !st.Running && st.Phase == "done" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	migSt := service.LiveryR2Migrator.Status()
	if migSt.Running || migSt.Phase != "done" || migSt.Failed != 0 {
		t.Fatalf("expected migration done with 0 failures, got: %+v", migSt)
	}

	// Legacy pack DB backend must now be 'r2', R2 holds legBlobKey, AND Garage STILL retains legBlobKey!
	var migratedBackend string
	_ = pool.QueryRow(ctx, `SELECT storage_backend FROM livery_items WHERE pack_id = $1`, legApproveOut.PackID).Scan(&migratedBackend)
	if migratedBackend != "r2" {
		t.Fatalf("expected migrated backend 'r2', got %q", migratedBackend)
	}
	r2Mu.Lock()
	_, legInR2 := r2Store[legBlobKey]
	r2Mu.Unlock()
	if !legInR2 {
		t.Fatalf("migrated blob missing in R2 store")
	}
	if _, stillInGarage := garageStore["/avatars/"+legBlobKey]; !stillInGarage {
		t.Fatalf("Phase 1 migration must NOT delete Garage source copy yet")
	}

	// 7. Create another draft in Garage (not approved yet) to verify Phase 2 Garage cleanup NEVER touches staging!
	keepDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"era":         1,
		"title":       "Unpublished Staging Guard",
		"is_original": false,
	})
	if keepDraft.Code != 200 {
		t.Fatalf("keepDraft create failed: %d %s", keepDraft.Code, keepDraft.Body.String())
	}
	var keepDraftOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(keepDraft.Body.Bytes(), &keepDraftOut)
	if keepUp := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+keepDraftOut.SubmissionID+"/files", authorTok, map[string]string{
		"era": "1", "team_id": "13", "slot_type": "livery", "car_or_driver_id": "26",
	}, "car3.png", pngData); keepUp.Code != 200 {
		t.Fatalf("keepDraft staging upload failed: %d %s", keepUp.Code, keepUp.Body.String())
	}

	// 8. Phase 2 Garage cleanup: must verify R2 HeadObject, delete legacy published copies in Garage, and preserve staging!
	cleanStart := doJSON(t, r, "POST", "/api/paddock/livery-storage/cleanup-garage", adminTok, nil)
	if cleanStart.Code != 200 {
		t.Fatalf("start Garage cleanup failed: %d %s", cleanStart.Code, cleanStart.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := service.LiveryGarageCleaner.Status()
		if !st.Running && st.Phase == "done" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	cleanSt := service.LiveryGarageCleaner.Status()
	if cleanSt.Running || cleanSt.Phase != "done" || cleanSt.Failed != 0 || cleanSt.Deleted == 0 {
		t.Fatalf("expected Garage cleanup done with deleted > 0 and 0 failed, got: %+v", cleanSt)
	}
	if _, leakedLegacyBlob := garageStore["/avatars/"+legBlobKey]; leakedLegacyBlob {
		t.Fatalf("expected legacy published blob deleted from Garage after R2 HeadObject check")
	}
	if _, leakedLegacyPrev := garageStore["/avatars/"+legPrevKey]; leakedLegacyPrev {
		t.Fatalf("expected legacy published preview deleted from Garage after R2 HeadObject check")
	}

	// Staging object for keepDraftOut MUST remain untouched in Garage!
	stagingPresent := false
	for k := range garageStore {
		if strings.Contains(k, "liveries/staging/"+keepDraftOut.SubmissionID+"/") {
			stagingPresent = true
			break
		}
	}
	if !stagingPresent {
		t.Fatalf("Phase 2 cleanup must NEVER delete unpublished staging files in Garage")
	}

	// Verify settings default & R2 distribution counters cleanly.
	cfgGet := doJSON(t, r, "GET", "/api/paddock/settings/livery-storage", adminTok, nil)
	if cfgGet.Code != 200 {
		t.Fatalf("settings GET failed: %d %s", cfgGet.Code, cfgGet.Body.String())
	}
	var cfgPayload struct {
		Data struct {
			CDNAutoWarm bool                  `json:"livery_cdn_auto_warm"`
			Stats       service.LiveryR2Stats `json:"stats"`
		} `json:"data"`
	}
	_ = json.Unmarshal(cfgGet.Body.Bytes(), &cfgPayload)
	if cfgPayload.Data.Stats.PacksR2 != 2 || cfgPayload.Data.Stats.ItemsR2 != 2 || cfgPayload.Data.Stats.ItemsPending != 0 {
		t.Fatalf("unexpected R2 stats counters: %+v", cfgPayload.Data.Stats)
	}

	// 9. Multi-VIP EdgeOne pre-warming admin endpoint should warm all R2 previews & blobs across regional VIPs.
	var edgeMu sync.Mutex
	edgeRequests := make(map[string][]string)
	makeEdgeVIP := func(tag string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Host != "livery.test.local" {
				w.WriteHeader(http.StatusMisdirectedRequest)
				return
			}
			edgeMu.Lock()
			edgeRequests[tag] = append(edgeRequests[tag], req.URL.Path)
			edgeMu.Unlock()
			w.Header().Set("EO-Cache-Status", "MISS")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}))
	}
	edge1 := makeEdgeVIP("vip1")
	defer edge1.Close()
	edge2 := makeEdgeVIP("vip2")
	defer edge2.Close()

	restoreWarm := service.SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
		return []string{
			strings.TrimPrefix(edge1.URL, "http://"),
			strings.TrimPrefix(edge2.URL, "http://"),
		}, nil
	}, 1*time.Millisecond, 1*time.Millisecond)
	defer restoreWarm()

	warmCfgSave := doJSON(t, r, "PUT", "/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_storage_mode":     "r2",
		"livery_r2_endpoint":      r2Srv.URL,
		"livery_r2_bucket":        "livery-r2-bucket",
		"livery_r2_key_id":        "ak-r2",
		"livery_r2_use_proxy":     false,
		"livery_public_base":      "http://livery.test.local",
		"livery_blob_public_base": "",
		"livery_cdn_auth_type":    "none",
		"clear_cdn_auth_key":      true,
		"livery_cdn_auto_warm":    true,
	})
	if warmCfgSave.Code != 200 {
		t.Fatalf("save warmup domain config failed: %d %s", warmCfgSave.Code, warmCfgSave.Body.String())
	}

	warmResp := doJSON(t, r, "POST", "/api/paddock/livery-storage/warmup", adminTok, nil)
	if warmResp.Code != 200 {
		t.Fatalf("start CDN warmup failed: %d %s", warmResp.Code, warmResp.Body.String())
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := service.LiveryCDNWarmup.Status()
		if !st.Running && st.Phase == "done" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	warmStatus := doJSON(t, r, "GET", "/api/paddock/livery-storage/warmup/status", adminTok, nil)
	if warmStatus.Code != 200 {
		t.Fatalf("GET warmup status failed: %d", warmStatus.Code)
	}
	warmSt := service.LiveryCDNWarmup.Status()
	// 2 packs (cover keys match item preview keys -> deduplicated to 2 previews + 2 blobs = 4 unique R2 keys x 2 VIPs = 8)
	if warmSt.Running || warmSt.Phase != "done" || warmSt.Failed != 0 || warmSt.Done != 8 {
		t.Fatalf("unexpected CDN warmup status: %+v", warmSt)
	}
	edgeMu.Lock()
	if len(edgeRequests["vip1"]) != 4 || len(edgeRequests["vip2"]) != 4 {
		t.Fatalf("expected both VIPs warmed with 4 keys, got: %+v", edgeRequests)
	}
	edgeMu.Unlock()
}

func TestLiveryFullChainPerfAndConcurrency(t *testing.T) {
	garageStore := map[string][]byte{}
	pool, r, _, cleanup := setupLiveryR2Env(t, nil, garageStore)
	defer cleanup()
	ctx := context.Background()

	var r2Mu sync.Mutex
	r2Store := map[string][]byte{}
	var r2ArmSingleBlobFail atomic.Bool
	var r2GetHits atomic.Int32
	r2SeenBlobKeys := map[string]struct{}{}
	r2PinnedFailBlobKey := ""
	r2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := strings.TrimPrefix(req.URL.Path, "/livery-r2-bucket/")
		r2Mu.Lock()
		defer r2Mu.Unlock()
		if req.Method == http.MethodPut && r2ArmSingleBlobFail.Load() && strings.HasPrefix(key, "liveries/blobs/") {
			r2SeenBlobKeys[key] = struct{}{}
			if r2PinnedFailBlobKey == "" && len(r2SeenBlobKeys) == 3 {
				r2PinnedFailBlobKey = key
			}
			if r2PinnedFailBlobKey == key {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		switch req.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(req.Body)
			r2Store[key] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			r2GetHits.Add(1)
			b, ok := r2Store[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		case http.MethodHead:
			if _, ok := r2Store[key]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			delete(r2Store, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer r2Srv.Close()

	var cdnWarmHits atomic.Int64
	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		cleanKey := strings.TrimLeft(req.URL.Path, "/")
		r2Mu.Lock()
		b, ok := r2Store[cleanKey]
		r2Mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.HasSuffix(cleanKey, ".aliv") && !strings.Contains(req.URL.RawQuery, "auth_key=") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		cdnWarmHits.Add(1)
		w.Header().Set("EO-Cache-Status", "HIT")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b)
	}))
	defer cdnSrv.Close()

	restorePerfWarm := service.SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
		return []string{strings.TrimPrefix(cdnSrv.URL, "http://")}, nil
	}, 1*time.Millisecond, 1*time.Millisecond)
	defer restorePerfWarm()

	adminLogin := doJSON(t, r, "POST", "/api/user/login", "", map[string]string{
		"username": "Takotsubo",
		"password": "admin-secret-pw",
	})
	if adminLogin.Code != 200 {
		t.Fatalf("admin login failed: %d", adminLogin.Code)
	}
	var adminBundle struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(adminLogin.Body.Bytes(), &adminBundle)
	adminTok := adminBundle.Data.AccessToken

	if save := doJSON(t, r, "PUT", "/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_storage_mode":     "r2",
		"livery_r2_endpoint":      r2Srv.URL,
		"livery_r2_bucket":        "livery-r2-bucket",
		"livery_r2_key_id":        "ak-r2",
		"livery_r2_key_secret":    "sk-r2",
		"livery_r2_use_proxy":     false,
		"livery_public_base":      cdnSrv.URL,
		"livery_blob_public_base": cdnSrv.URL,
		"livery_cdn_auth_type":    "doge_type_a",
		"livery_cdn_auth_key":     "PerfTestKey456",
		"livery_cdn_auth_ttl":     600,
		"livery_cdn_auto_warm":    true,
	}); save.Code != 200 {
		t.Fatalf("configure R2 failed: %d %s", save.Code, save.Body.String())
	}

	_, authorTok := insertDriverUserWithSession(t, ctx, pool, "PerfCreator")
	modID, modTok := insertDriverUserWithSession(t, ctx, pool, "PerfModerator")
	_, _ = pool.Exec(ctx, `UPDATE users SET is_livery_moderator = TRUE WHERE id = $1`, modID)

	// 1. Seed a draft & concurrently upload 4 slots + 2 proofs via goroutines.
	draftResp := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "pack",
		"era":         1,
		"title":       "4-Slot Concurrent Pack",
		"is_original": true,
	})
	if draftResp.Code != 200 {
		t.Fatalf("create draft failed: %d %s", draftResp.Code, draftResp.Body.String())
	}
	var draftOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(draftResp.Body.Bytes(), &draftOut)

	png2048 := makeTestPNG(t, 2048, 2048, color.RGBA{R: 220, G: 40, B: 40, A: 255})
	png1024 := makeTestPNG(t, 1024, 1024, color.RGBA{R: 30, G: 120, B: 240, A: 255})
	proofPNG := makeTestPNG(t, 256, 256, color.RGBA{R: 10, G: 200, B: 120, A: 255})

	type uploadJob struct {
		slotType string
		png      []byte
		isProof  bool
		name     string
	}
	jobs := []uploadJob{
		{slotType: "livery", png: png2048, name: "livery.png"},
		{slotType: "suit", png: png1024, name: "suit.png"},
		{slotType: "helmet_1", png: png1024, name: "h1.png"},
		{slotType: "helmet_2", png: png1024, name: "h2.png"},
		{isProof: true, png: proofPNG, name: "proof1.png"},
		{isProof: true, png: proofPNG, name: "proof2.png"},
	}

	errCh := make(chan error, len(jobs))
	var wg sync.WaitGroup
	for _, jb := range jobs {
		wg.Add(1)
		go func(job uploadJob) {
			defer wg.Done()
			if job.isProof {
				rec := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+draftOut.SubmissionID+"/proofs", authorTok, nil, job.name, job.png)
				if rec.Code != 200 {
					errCh <- fmt.Errorf("proof upload %s HTTP %d: %s", job.name, rec.Code, rec.Body.String())
				}
				return
			}
			rec := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+draftOut.SubmissionID+"/files", authorTok, map[string]string{
				"era": "1", "team_id": "11", "slot_type": job.slotType,
			}, job.name, job.png)
			if rec.Code != 200 {
				errCh <- fmt.Errorf("slot upload %s HTTP %d: %s", job.slotType, rec.Code, rec.Body.String())
			}
		}(jb)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// Submit & claim for review.
	if sub := doJSON(t, r, "POST", "/v1/liveries/submissions/"+draftOut.SubmissionID+"/submit", authorTok, map[string]any{}); sub.Code != 200 {
		t.Fatalf("submit 4-slot draft failed: %d %s", sub.Code, sub.Body.String())
	}
	if clm := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+draftOut.SubmissionID+"/claim", modTok, nil); clm.Code != 200 {
		t.Fatalf("claim failed: %d %s", clm.Code, clm.Body.String())
	}

	restorePerfRetry := controller.SetAsyncPublishRetryDelaysForTest([]time.Duration{0})
	defer restorePerfRetry()

	// Verify strict Fail-Closed rollback under injected partial R2 failure, then reclaim & retry publishes to R2 + Core Shield pre-warm!
	r2ArmSingleBlobFail.Store(true)
	failApprove := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+draftOut.SubmissionID+"/decide", modTok, map[string]any{
		"decision": "approve",
	})
	if failApprove.Code != 200 || !stringsContains(failApprove.Body.String(), `"publishing"`) {
		t.Fatalf("expected 200 {status: publishing} on async approve, got %d %s", failApprove.Code, failApprove.Body.String())
	}
	controller.WaitAsyncLiveryPublishesForTest()
	var perfRbStatus string
	_ = pool.QueryRow(ctx, `SELECT status FROM livery_submissions WHERE id = $1`, draftOut.SubmissionID).Scan(&perfRbStatus)
	if perfRbStatus != "pending" {
		t.Fatalf("expected failed async publish to roll back to 'pending', got %q", perfRbStatus)
	}
	r2Mu.Lock()
	leakedR2Count := len(r2Store)
	r2Mu.Unlock()
	if leakedR2Count != 0 {
		t.Fatalf("expected 0 orphaned objects in R2 after partial failure rollback, got %d", leakedR2Count)
	}
	for k := range garageStore {
		if strings.HasPrefix(k, "/avatars/liveries/previews/") || strings.HasPrefix(k, "/avatars/liveries/blobs/") {
			t.Fatalf("expected 0 orphaned prod keys in Garage after rollback, found: %s", k)
		}
	}

	// Clear failure injection, reclaim & retry approve -> all 4 slots published to R2, Core Shield warmed before 'approved'!
	r2ArmSingleBlobFail.Store(false)
	r2Mu.Lock()
	r2PinnedFailBlobKey = ""
	r2SeenBlobKeys = map[string]struct{}{}
	r2Mu.Unlock()
	cdnWarmHitsBeforeApprove := cdnWarmHits.Load()

	if clmPerf2 := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+draftOut.SubmissionID+"/claim", modTok, nil); clmPerf2.Code != 200 {
		t.Fatalf("re-claim after rollback failed: %d %s", clmPerf2.Code, clmPerf2.Body.String())
	}
	appOutPackID := approveAndWaitPackID(t, pool, r, draftOut.SubmissionID, modTok)
	appOut := struct{ PackID string }{PackID: appOutPackID}

	var r2PromotedCount int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM livery_items WHERE pack_id = $1 AND storage_backend = 'r2'`, appOut.PackID).Scan(&r2PromotedCount)
	if r2PromotedCount != 4 {
		t.Fatalf("expected all 4 items published directly with storage_backend='r2', got %d", r2PromotedCount)
	}
	// Core Shield pre-warming overlapped with R2 PUT MUST have warmed all 4 previews + 4 blobs BEFORE Approve returned 200 OK!
	if warmedDuringApprove := cdnWarmHits.Load() - cdnWarmHitsBeforeApprove; warmedDuringApprove < 8 {
		t.Fatalf("expected >=8 Core Shield pre-warm hits before Approve returned 200 OK, got %d", warmedDuringApprove)
	}

	for k := range garageStore {
		if strings.Contains(k, "liveries/staging/"+draftOut.SubmissionID+"/") {
			t.Fatalf("staging file still present after approve: %s", k)
		}
	}
	r2Mu.Lock()
	r2Keys := len(r2Store)
	r2Mu.Unlock()
	// 4 previews + 4 blobs = 8 (cover reuses livery preview key, or 8+ unique R2 objects).
	if r2Keys < 8 {
		t.Fatalf("expected >=8 R2 objects for 4-slot pack, got %d", r2Keys)
	}

	// Also insert one empty published pack (0 items) to verify CTE market query LEFT JOIN empty-array edge case.
	emptyPackID, _ := uuid.NewV7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO livery_packs (id, category, pack_kind, is_original, era, title, description, cover_key, cover_backend, owner_user_id)
		VALUES ($1, 'fictional', 'single', TRUE, 1, 'Empty Test Pack', '', '', 'garage', (SELECT id FROM users WHERE username = 'PerfCreator'))
	`, emptyPackID); err != nil {
		t.Fatalf("insert empty pack: %v", err)
	}

	// 4. Verify selective API Gzip middleware: JSON market compressed, binary blob/preview endpoints NOT compressed.
	mktReq := httptest.NewRequest(http.MethodGet, "/v1/liveries/market?limit=20&offset=0", nil)
	mktReq.Header.Set("Authorization", "Bearer "+authorTok)
	mktReq.Header.Set("Accept-Encoding", "gzip")
	mktRec := httptest.NewRecorder()
	r.ServeHTTP(mktRec, mktReq)
	if mktRec.Code != 200 {
		t.Fatalf("market GET failed: %d", mktRec.Code)
	}
	if ce := mktRec.Header().Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("expected Content-Encoding: gzip on /v1/liveries/market JSON, got %q", ce)
	}
	gzReader, gzErr := gzip.NewReader(bytes.NewReader(mktRec.Body.Bytes()))
	if gzErr != nil {
		t.Fatalf("gzip.NewReader failed on market response: %v", gzErr)
	}
	unzippedMkt, err := io.ReadAll(gzReader)
	_ = gzReader.Close()
	if err != nil {
		t.Fatalf("read gunzipped market JSON failed: %v", err)
	}
	var mktPayload struct {
		Items []struct {
			ID        string `json:"id"`
			ItemCount int    `json:"item_count"`
			Eras      []int  `json:"eras"`
		} `json:"items"`
	}
	if uErr := json.Unmarshal(unzippedMkt, &mktPayload); uErr != nil {
		t.Fatalf("unmarshal gunzipped market JSON failed: %v", uErr)
	}
	found4Slot := false
	foundEmpty := false
	for _, p := range mktPayload.Items {
		if p.ID == appOut.PackID {
			found4Slot = true
			if p.ItemCount != 4 || len(p.Eras) != 1 || p.Eras[0] != 1 {
				t.Fatalf("unexpected 4-slot pack CTE stats: %+v", p)
			}
		}
		if p.ID == emptyPackID.String() {
			foundEmpty = true
			if p.ItemCount != 0 || p.Eras == nil {
				t.Fatalf("expected 0 items and non-nil empty eras array for empty pack, got: %+v", p)
			}
		}
	}
	if !found4Slot || !foundEmpty {
		t.Fatalf("market CTE missing expected packs: found4Slot=%v foundEmpty=%v", found4Slot, foundEmpty)
	}

	// 5. Verify R2 mode NEVER suppresses CDN URLs onto VPS (no warmup pending gate):
	// both POST /download cdn_url AND GET /v1/liveries/blobs/... 302 go straight to signed EdgeOne CDN at t=0s!
	r2GetHitsBeforeProxy := r2GetHits.Load()

	// Verify POST /v1/liveries/packs/:id/download returns BOTH blob_url AND signed cdn_url, and cdn_url serves raw ALIV1 directly!
	dlRec := doJSON(t, r, "POST", "/v1/liveries/packs/"+appOut.PackID+"/download", authorTok, map[string]any{})
	if dlRec.Code != 200 {
		t.Fatalf("pack download endpoint failed: %d %s", dlRec.Code, dlRec.Body.String())
	}
	var dlOut struct {
		Items []struct {
			ID         string `json:"id"`
			BlobURL    string `json:"blob_url"`
			CDNURL     string `json:"cdn_url"`
			BlobSHA256 string `json:"blob_sha256"`
		} `json:"items"`
	}
	if uErr := json.Unmarshal(dlRec.Body.Bytes(), &dlOut); uErr != nil || len(dlOut.Items) != 4 {
		t.Fatalf("expected 4 downloadable items, got err=%v items=%d body=%s", uErr, len(dlOut.Items), dlRec.Body.String())
	}
	for _, item := range dlOut.Items {
		if !strings.HasPrefix(item.BlobURL, "/v1/liveries/blobs/"+item.ID+"/") {
			t.Fatalf("unexpected blob_url: %s", item.BlobURL)
		}
		if item.BlobSHA256 == "" {
			t.Fatalf("expected non-empty blob_sha256 on item %s", item.ID)
		}
		if !strings.HasPrefix(item.CDNURL, cdnSrv.URL+"/liveries/blobs/") || !strings.Contains(item.CDNURL, "auth_key=") {
			t.Fatalf("expected signed direct cdn_url, got: %s", item.CDNURL)
		}
		resp, gErr := http.Get(item.CDNURL)
		if gErr != nil || resp.StatusCode != 200 {
			t.Fatalf("direct CDN fetch failed for %s: status=%v err=%v", item.CDNURL, resp, gErr)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if !bytes.HasPrefix(body, []byte("ALIV1")) {
			t.Fatalf("expected ALIV1 payload from direct CDN URL, got len=%d", len(body))
		}
	}

	// Binary proxy path (/v1/liveries/blobs/...) returns 302 redirect by default AND streams direct ALIV1 with ?proxy=1; neither sets Content-Encoding.
	blobReq := httptest.NewRequest(http.MethodGet, dlOut.Items[0].BlobURL, nil)
	blobReq.Header.Set("Authorization", "Bearer "+authorTok)
	blobReq.Header.Set("Accept-Encoding", "gzip")
	blobRec := httptest.NewRecorder()
	r.ServeHTTP(blobRec, blobReq)
	if blobRec.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect on %s, got %d", dlOut.Items[0].BlobURL, blobRec.Code)
	}
	if ce := blobRec.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("binary blob endpoint must NOT set Content-Encoding: %q", ce)
	}

	proxyBypassReq := httptest.NewRequest(http.MethodGet, dlOut.Items[0].BlobURL+"?proxy=1", nil)
	proxyBypassReq.Header.Set("Authorization", "Bearer "+authorTok)
	proxyBypassReq.Header.Set("Accept-Encoding", "gzip")
	proxyBypassRec := httptest.NewRecorder()
	r.ServeHTTP(proxyBypassRec, proxyBypassReq)
	if proxyBypassRec.Code != http.StatusOK || !bytes.HasPrefix(proxyBypassRec.Body.Bytes(), []byte("ALIV1")) {
		t.Fatalf("expected 200 direct ALIV1 stream on ?proxy=1 fallback, got %d len=%d", proxyBypassRec.Code, proxyBypassRec.Body.Len())
	}
	if ce := proxyBypassRec.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("binary ?proxy=1 stream must NOT set Content-Encoding: %q", ce)
	}
	if r2GetHits.Load() != r2GetHitsBeforeProxy {
		t.Fatalf("expected ?proxy=1 to stream strictly from local Garage hot mirror (0 new R2 GETs), got %d -> %d",
			r2GetHitsBeforeProxy, r2GetHits.Load())
	}

	// Public preview endpoint MUST NOT be wrapped by Gzip middleware (check against seeded non-R2 preview or R2 preview).
	prevReq := httptest.NewRequest(http.MethodGet, "/api/public/liveries/previews/nonexistent.jpg", nil)
	prevReq.Header.Set("Accept-Encoding", "gzip")
	prevRec := httptest.NewRecorder()
	r.ServeHTTP(prevRec, prevReq)
	if ce := prevRec.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("binary preview endpoint must NOT set Content-Encoding: %q", ce)
	}

	// 6. Verify QueryWarmupKeepAliveR2Keys + RunKeepWarmCycle (boot preview+blobs vs preview-only).
	previewOnlyKeys, qErr1 := service.QueryWarmupKeepAliveR2Keys(ctx, pool, false, 10)
	if qErr1 != nil || len(previewOnlyKeys) != 4 {
		t.Fatalf("expected 4 preview-only keepwarm keys, got %d err=%v (%v)", len(previewOnlyKeys), qErr1, previewOnlyKeys)
	}
	for _, k := range previewOnlyKeys {
		if strings.HasSuffix(k, ".aliv") {
			t.Fatalf("preview-only keepwarm query leaked .aliv key: %s", k)
		}
	}
	withBlobKeys, qErr2 := service.QueryWarmupKeepAliveR2Keys(ctx, pool, true, 2)
	if qErr2 != nil || len(withBlobKeys) != 6 {
		t.Fatalf("expected 4 previews + 2 blobs = 6 keepwarm keys, got %d err=%v (%v)", len(withBlobKeys), qErr2, withBlobKeys)
	}

	restoreKeepWarm := service.SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
		return []string{strings.TrimPrefix(cdnSrv.URL, "http://")}, nil
	}, 1*time.Millisecond, 1*time.Millisecond)
	defer restoreKeepWarm()

	kwSummary, ran, kwErr := service.RunKeepWarmCycle(ctx, pool, true, 2)
	if kwErr != nil || !ran || kwSummary.Failed != 0 || kwSummary.Total != 6 || kwSummary.HITCount != 6 {
		t.Fatalf("unexpected RunKeepWarmCycle summary: ran=%v err=%v summary=%+v", ran, kwErr, kwSummary)
	}

	// 7. Regression: historical pre-R2 pending submission with storage_backend="oss" staging previews (absent from Garage)
	// MUST stream 200 OK from OSS on /v1/liveries/submissions/:id/preview/:slot_key while R2 mode is active!
	ossStageKey := "liveries/staging/" + draftOut.SubmissionID + "/historical_oss_slot.jpg"
	ossPreviewBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	restoreOSSRT := service.SetStorageHTTPTransportForTest(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.Host, "oss-cn-hangzhou.aliyuncs.com") && strings.Contains(req.URL.Path, ossStageKey) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"image/jpeg"}},
				Body:       io.NopCloser(bytes.NewReader(ossPreviewBytes)),
				Request:    req,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Body:       io.NopCloser(strings.NewReader("not found")),
			Request:    req,
		}, nil
	}))
	defer restoreOSSRT()

	for _, kv := range [][2]string{
		{"oss_endpoint", "oss-cn-hangzhou.aliyuncs.com"},
		{"oss_bucket", "ala-mobile-paddock"},
		{"oss_region", "cn-hangzhou"},
		{"oss_key_id", "test-ak"},
		{"oss_key_secret", "test-sk"},
		{"oss_migrated", "1"},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO configs (key, value) VALUES ($1, $2)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value
		`, kv[0], kv[1]); err != nil {
			t.Fatalf("seed oss config %s: %v", kv[0], err)
		}
	}

	histSubID, _ := uuid.NewV7()
	histItemsJSON := fmt.Sprintf(`[{"slot_key":"0:5:livery","era":0,"team_id":5,"slot_type":"livery","car_or_driver_id":5,"width":2048,"height":2048,"preview_key":%q,"blob_key":%q,"storage_backend":"oss","blob_sha256":"deadbeef","blob_size":123}]`,
		ossStageKey, strings.ReplaceAll(ossStageKey, ".jpg", ".aliv"))
	if _, err := pool.Exec(ctx, `
		INSERT INTO livery_submissions (id, submitter_id, action_type, status, items_json, meta_json)
		VALUES ($1, (SELECT id FROM users WHERE username = 'PerfCreator'), 'create_pack', 'pending', $2::jsonb, '{"title":"Historical OSS Staging","category":"fictional","pack_kind":"single","era":0}')
	`, histSubID, histItemsJSON); err != nil {
		t.Fatalf("insert historical oss submission: %v", err)
	}

	histPrevReq := httptest.NewRequest(http.MethodGet, "/v1/liveries/submissions/"+histSubID.String()+"/preview/0:5:livery", nil)
	histPrevReq.Header.Set("Authorization", "Bearer "+authorTok)
	histPrevRec := httptest.NewRecorder()
	r.ServeHTTP(histPrevRec, histPrevReq)
	if histPrevRec.Code != http.StatusOK || !bytes.Equal(histPrevRec.Body.Bytes(), ossPreviewBytes) {
		t.Fatalf("expected 200 historical OSS staging preview, got %d len=%d", histPrevRec.Code, histPrevRec.Body.Len())
	}
}

func TestLiveryR2NationwidePublishGateAndModeratorNote(t *testing.T) {
	garageStore := map[string][]byte{}
	pool, r, _, cleanup := setupLiveryR2Env(t, nil, garageStore)
	defer cleanup()
	ctx := context.Background()

	var r2Mu sync.Mutex
	r2Store := map[string][]byte{}
	r2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := strings.TrimPrefix(req.URL.Path, "/livery-r2-bucket/")
		r2Mu.Lock()
		defer r2Mu.Unlock()
		switch req.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(req.Body)
			r2Store[key] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := r2Store[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		case http.MethodHead:
			if _, ok := r2Store[key]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			delete(r2Store, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer r2Srv.Close()

	var edgeMu sync.Mutex
	var failOuterVIPs atomic.Bool
	edgeHitsByVIP := map[string]map[string]int{
		"vip1": {},
		"vip2": {},
		"vip3": {},
	}
	makeVIP := func(tag string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if tag != "vip1" && failOuterVIPs.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			cleanKey := strings.TrimLeft(req.URL.Path, "/")
			r2Mu.Lock()
			b, ok := r2Store[cleanKey]
			r2Mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			edgeMu.Lock()
			edgeHitsByVIP[tag][cleanKey]++
			edgeMu.Unlock()
			w.Header().Set("EO-Cache-Status", "HIT")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(b)
		}))
	}
	vip1 := makeVIP("vip1")
	defer vip1.Close()
	vip2 := makeVIP("vip2")
	defer vip2.Close()
	vip3 := makeVIP("vip3")
	defer vip3.Close()

	restoreWarm := service.SetCDNWarmupTestOverrides(func(_ context.Context, _ string) ([]string, error) {
		return []string{
			strings.TrimPrefix(vip1.URL, "http://"),
			strings.TrimPrefix(vip2.URL, "http://"),
			strings.TrimPrefix(vip3.URL, "http://"),
		}, nil
	}, 1*time.Millisecond, 1*time.Millisecond)
	defer restoreWarm()

	restoreRetry := controller.SetAsyncPublishRetryDelaysForTest([]time.Duration{0})
	defer restoreRetry()

	adminLogin := doJSON(t, r, "POST", "/api/user/login", "", map[string]string{
		"username": "Takotsubo",
		"password": "admin-secret-pw",
	})
	var adminBundle struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(adminLogin.Body.Bytes(), &adminBundle)
	adminTok := adminBundle.Data.AccessToken

	if save := doJSON(t, r, "PUT", "/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_storage_mode":     "r2",
		"livery_r2_endpoint":      r2Srv.URL,
		"livery_r2_bucket":        "livery-r2-bucket",
		"livery_r2_key_id":        "ak-r2",
		"livery_r2_key_secret":    "sk-r2",
		"livery_r2_use_proxy":     false,
		"livery_public_base":      "http://livery-gate.test.local",
		"livery_blob_public_base": "http://livery-gate.test.local",
		"livery_cdn_auth_type":    "none",
		"livery_cdn_auto_warm":    true,
	}); save.Code != 200 {
		t.Fatalf("save settings failed: %d %s", save.Code, save.Body.String())
	}

	_, authorTok := insertDriverUserWithSession(t, ctx, pool, "GateAuthor")
	modID, modTok := insertDriverUserWithSession(t, ctx, pool, "GateMod")
	_, reporterTok := insertDriverUserWithSession(t, ctx, pool, "GateReporter")
	_, _ = pool.Exec(ctx, `UPDATE users SET is_livery_moderator = TRUE WHERE id = $1`, modID)

	pngData := makeTestPNG(t, 1024, 1024, color.RGBA{R: 50, G: 160, B: 230, A: 255})

	// 1. Create submission with author review_note; while vip2/vip3 fail warmup gate, approval must NOT publish.
	d1 := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"era":         1,
		"title":       "Gate Rollback Pack",
		"is_original": false,
		"review_note": "作者请审核说明",
	})
	var d1Out struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(d1.Body.Bytes(), &d1Out)
	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+d1Out.SubmissionID+"/files", authorTok, map[string]string{
		"era": "1", "team_id": "11", "slot_type": "livery",
	}, "car.png", pngData); up.Code != 200 {
		t.Fatalf("upload failed: %d %s", up.Code, up.Body.String())
	}
	if sub := doJSON(t, r, "POST", "/v1/liveries/submissions/"+d1Out.SubmissionID+"/submit", authorTok, map[string]any{}); sub.Code != 200 {
		t.Fatalf("submit failed: %d %s", sub.Code, sub.Body.String())
	}
	if clm := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d1Out.SubmissionID+"/claim", modTok, nil); clm.Code != 200 {
		t.Fatalf("claim failed: %d %s", clm.Code, clm.Body.String())
	}

	failOuterVIPs.Store(true)
	failDecide := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d1Out.SubmissionID+"/decide", modTok, map[string]any{
		"decision": "approve",
		"reason":   "备注测试将被回滚",
	})
	if failDecide.Code != 200 || !stringsContains(failDecide.Body.String(), `"publishing"`) {
		t.Fatalf("expected 200 publishing, got %d %s", failDecide.Code, failDecide.Body.String())
	}
	// While publishing or failed gate, market must NOT list unpublished pack.
	controller.WaitAsyncLiveryPublishesForTest()
	var d1Status string
	_ = pool.QueryRow(ctx, `SELECT status FROM livery_submissions WHERE id = $1`, d1Out.SubmissionID).Scan(&d1Status)
	if d1Status != "pending" {
		t.Fatalf("expected failed warmup gate to roll back to pending, got %q", d1Status)
	}
	mktEmpty := doJSON(t, r, "GET", "/v1/liveries/market", authorTok, nil)
	if stringsContains(mktEmpty.Body.String(), "Gate Rollback Pack") {
		t.Fatalf("failed warmup gate leaked pack into market: %s", mktEmpty.Body.String())
	}
	r2Mu.Lock()
	r2Leaked := len(r2Store)
	r2Mu.Unlock()
	if r2Leaked != 0 {
		t.Fatalf("expected 0 R2 objects after warmup gate rollback, got %d", r2Leaked)
	}

	// 2. Recover all VIPs, reclaim, approve with moderator note -> all 3 VIPs must warm BEFORE approved,
	// and /my/submissions must preserve both moderator review_reason AND author meta.review_note.
	failOuterVIPs.Store(false)
	if clm2 := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d1Out.SubmissionID+"/claim", modTok, nil); clm2.Code != 200 {
		t.Fatalf("reclaim failed: %d %s", clm2.Code, clm2.Body.String())
	}
	okDecide := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d1Out.SubmissionID+"/decide", modTok, map[string]any{
		"decision": "approve",
		"reason":   "同意上架，已预热全国节点",
	})
	if okDecide.Code != 200 {
		t.Fatalf("approve failed: %d %s", okDecide.Code, okDecide.Body.String())
	}
	controller.WaitAsyncLiveryPublishesForTest()

	var pack1ID, st1 string
	_ = pool.QueryRow(ctx, `SELECT COALESCE(target_pack_id::text, ''), status FROM livery_submissions WHERE id = $1`, d1Out.SubmissionID).Scan(&pack1ID, &st1)
	if st1 != "approved" || pack1ID == "" {
		t.Fatalf("expected approved with packID, got status=%q pack=%q", st1, pack1ID)
	}
	var prevKey1, blobKey1 string
	_ = pool.QueryRow(ctx, `SELECT preview_key, blob_key FROM livery_items WHERE pack_id = $1`, pack1ID).Scan(&prevKey1, &blobKey1)
	edgeMu.Lock()
	for _, vipName := range []string{"vip1", "vip2", "vip3"} {
		if edgeHitsByVIP[vipName][prevKey1] == 0 || edgeHitsByVIP[vipName][blobKey1] == 0 {
			edgeMu.Unlock()
			t.Fatalf("expected %s to warm both %s and %s before publish completed, hits=%+v", vipName, prevKey1, blobKey1, edgeHitsByVIP)
		}
	}
	edgeMu.Unlock()

	mySubs := doJSON(t, r, "GET", "/v1/liveries/my/submissions", authorTok, nil)
	var mySubsBody struct {
		Items []struct {
			ID           string `json:"id"`
			Status       string `json:"status"`
			ReviewReason string `json:"review_reason"`
			Meta         struct {
				ReviewNote string `json:"review_note"`
			} `json:"meta"`
		} `json:"items"`
	}
	_ = json.Unmarshal(mySubs.Body.Bytes(), &mySubsBody)
	foundNote := false
	for _, it := range mySubsBody.Items {
		if it.ID == d1Out.SubmissionID {
			foundNote = true
			if it.ReviewReason != "同意上架，已预热全国节点" || it.Meta.ReviewNote != "作者请审核说明" {
				t.Fatalf("expected preserved review_reason and review_note, got %+v", it)
			}
		}
	}
	if !foundNote {
		t.Fatalf("submission %s missing from /my/submissions", d1Out.SubmissionID)
	}

	// 3. Approve without moderator note -> review_reason MUST remain empty string (no synthetic default).
	d2 := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"era":         1,
		"title":       "No Reason Pack",
		"is_original": true,
	})
	var d2Out struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(d2.Body.Bytes(), &d2Out)
	_ = doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+d2Out.SubmissionID+"/files", authorTok, map[string]string{
		"era": "1", "team_id": "12", "slot_type": "livery",
	}, "car2.png", pngData)
	_ = doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+d2Out.SubmissionID+"/proofs", authorTok, nil, "proof.png", pngData)
	_ = doJSON(t, r, "POST", "/v1/liveries/submissions/"+d2Out.SubmissionID+"/submit", authorTok, map[string]any{})
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d2Out.SubmissionID+"/claim", modTok, nil)
	pack2ID := approveAndWaitPackID(t, pool, r, d2Out.SubmissionID, modTok)

	mySubs2 := doJSON(t, r, "GET", "/v1/liveries/my/submissions", authorTok, nil)
	_ = json.Unmarshal(mySubs2.Body.Bytes(), &mySubsBody)
	for _, it := range mySubsBody.Items {
		if it.ID == d2Out.SubmissionID && it.ReviewReason != "" {
			t.Fatalf("expected empty review_reason when moderator left note blank, got %q", it.ReviewReason)
		}
	}

	// 4. Sponsor approval with empty note leaves feedback.handle_note empty; author_punished without delete_pack stays visible in received_items.
	sp := doMultipartLiveryFile(t, r, "/v1/liveries/sponsor-proofs", reporterTok, nil, "pay.png", pngData)
	var spOut struct{ ID string `json:"id"` }
	_ = json.Unmarshal(sp.Body.Bytes(), &spOut)
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+spOut.ID+"/claim", modTok, nil)
	if hSp := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+spOut.ID+"/handle", modTok, map[string]any{
		"status":               "sponsor_approved",
		"sponsor_amount_cents": 100,
		"handle_note":          "",
	}); hSp.Code != 200 {
		t.Fatalf("sponsor approve failed: %d %s", hSp.Code, hSp.Body.String())
	}
	repFbs := doJSON(t, r, "GET", "/v1/liveries/my/feedbacks", reporterTok, nil)
	var repPayload struct {
		SentItems []struct {
			ID         string `json:"id"`
			HandleNote string `json:"handle_note"`
		} `json:"sent_items"`
	}
	_ = json.Unmarshal(repFbs.Body.Bytes(), &repPayload)
	for _, sItem := range repPayload.SentItems {
		if sItem.ID == spOut.ID && sItem.HandleNote != "" {
			t.Fatalf("expected empty handle_note on sponsor approval without note, got %q", sItem.HandleNote)
		}
	}

	fbPunish := doJSON(t, r, "POST", "/v1/liveries/packs/"+pack2ID+"/feedback", reporterTok, map[string]any{
		"content": "车徽违规保留涂装测试",
	})
	var fbPOut struct{ ID string `json:"id"` }
	_ = json.Unmarshal(fbPunish.Body.Bytes(), &fbPOut)
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fbPOut.ID+"/claim", modTok, nil)
	delFalse := false
	if hp := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fbPOut.ID+"/handle", modTok, map[string]any{
		"status":       "author_punished",
		"penalty_kind": "cooldown",
		"penalty_days": 7,
		"handle_note":  "警告冷却处理",
		"delete_pack":  delFalse,
	}); hp.Code != 200 {
		t.Fatalf("author_punished without delete failed: %d %s", hp.Code, hp.Body.String())
	}
	authorFbs := doJSON(t, r, "GET", "/v1/liveries/my/feedbacks", authorTok, nil)
	var authorFbPayload struct {
		ReceivedItems []struct {
			ID         string `json:"id"`
			Status     string `json:"status"`
			HandleNote string `json:"handle_note"`
		} `json:"received_items"`
	}
	_ = json.Unmarshal(authorFbs.Body.Bytes(), &authorFbPayload)
	sawPunish := false
	for _, ri := range authorFbPayload.ReceivedItems {
		if ri.ID == fbPOut.ID && ri.Status == "author_punished" && ri.HandleNote == "警告冷却处理" {
			sawPunish = true
		}
	}
	if !sawPunish {
		t.Fatalf("expected author_punished feedback note visible in received_items, got %+v", authorFbPayload.ReceivedItems)
	}
}

func TestLiveryModTrial_InheritedSlotUsesCDNAndProxyFallback(t *testing.T) {
	garageStore := map[string][]byte{}
	pool, r, _, cleanup := setupLiveryR2Env(t, nil, garageStore)
	defer cleanup()
	ctx := context.Background()

	var r2Mu sync.Mutex
	r2Store := map[string][]byte{}
	r2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/trial-r2-bucket/")
		r2Mu.Lock()
		defer r2Mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			r2Store[key] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := r2Store[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		case http.MethodHead:
			if _, ok := r2Store[key]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer r2Srv.Close()

	// Enable R2 + split blob CDN domain in configs.
	r2Configs := map[string]string{
		"livery_storage_mode":     "r2",
		"livery_r2_endpoint":      r2Srv.URL,
		"livery_r2_bucket":        "trial-r2-bucket",
		"livery_r2_access_key_id": "test-ak",
		"livery_r2_secret_key":    "test-sk",
		"livery_public_base":      "https://cdn-trial.example.com",
		"livery_blob_public_base": "https://cdn-blob-trial.example.com",
		"livery_cdn_auto_warm":    "false",
	}
	for k, v := range r2Configs {
		if _, err := pool.Exec(ctx, `
			INSERT INTO configs (key, value) VALUES ($1, $2)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value
		`, k, v); err != nil {
			t.Fatalf("seed config %s: %v", k, err)
		}
	}

	authorID, authorTok := insertDriverUserWithSession(t, ctx, pool, "TrialCDNAuthor")
	modID, modTok := insertDriverUserWithSession(t, ctx, pool, "TrialCDNMod")
	_, _ = pool.Exec(ctx, `UPDATE users SET is_livery_moderator = TRUE WHERE id = $1`, modID)

	// Seed a published R2 pack with 2 slots: 1:10:livery and 1:10:suit.
	packID, _ := uuid.NewV7()
	if _, err := pool.Exec(ctx, `
		INSERT INTO livery_packs (
			id, owner_user_id, category, pack_kind, era, title,
			is_original, description, cover_key, cover_backend, bundle_version
		) VALUES (
			$1, $2, 'fictional', 'pack', 1, 'Trial CDN Pack',
			false, 'desc', 'liveries/previews/cover_1.jpg', 'r2', 1
		)
	`, packID, authorID); err != nil {
		t.Fatalf("seed pack: %v", err)
	}

	suitBlobKey := "liveries/blobs/inherited_suit_1.aliv"
	suitBlobBytes := []byte("ALIV1_INHERITED_SUIT_BYTES")
	r2Store[suitBlobKey] = suitBlobBytes
	garageStore["/avatars/"+suitBlobKey] = suitBlobBytes

	liveryBlobKey := "liveries/blobs/inherited_livery_1.aliv"
	liveryBlobBytes := []byte("ALIV1_OLD_LIVERY_BYTES")
	r2Store[liveryBlobKey] = liveryBlobBytes

	item1ID, _ := uuid.NewV7()
	item2ID, _ := uuid.NewV7()
	for _, row := range []struct {
		id      uuid.UUID
		slot    string
		carDrv  int
		blobKey string
		size    int
		sha     string
	}{
		{item1ID, "livery", 10, liveryBlobKey, len(liveryBlobBytes), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{item2ID, "suit", 10, suitBlobKey, len(suitBlobBytes), "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO livery_items (
				id, pack_id, era, team_id, slot_type, car_or_driver_id,
				paint_metallic, finish_matte, canonical_name,
				preview_key, blob_key, storage_backend, blob_sha256, blob_size,
				item_version, author_user_id, sort_order
			) VALUES (
				$1, $2, 1, 10, $3, $4,
				0, 0, 'slot',
				'liveries/previews/p.jpg', $5, 'r2', $6, $7,
				1, $8, 1
			)
		`, row.id, packID, row.slot, row.carDrv, row.blobKey, row.sha, row.size, authorID); err != nil {
			t.Fatalf("seed item %s: %v", row.slot, err)
		}
	}

	// Create update submission modifying only 1:10:livery (staged in Garage); 1:10:suit stays inherited (R2).
	subRes := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type":    "update_item",
		"target_pack_id": packID.String(),
		"category":       "fictional",
		"pack_kind":      "pack",
		"era":            1,
		"title":          "Trial CDN Pack",
		"is_original":    false,
		"description":    "updated",
	})
	if subRes.Code != 200 {
		t.Fatalf("create update draft failed: %d %s", subRes.Code, subRes.Body.String())
	}
	var subOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(subRes.Body.Bytes(), &subOut)

	png2048 := makeTestPNG(t, 2048, 2048, color.RGBA{R: 12, G: 180, B: 220, A: 255})
	upSlot := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+subOut.SubmissionID+"/files", authorTok, map[string]string{
		"era":       "1",
		"team_id":   "10",
		"slot_type": "livery",
	}, "car.png", png2048)
	if upSlot.Code != 200 {
		t.Fatalf("upload staged slot failed: %d %s", upSlot.Code, upSlot.Body.String())
	}
	if subCommit := doJSON(t, r, "POST", "/v1/liveries/submissions/"+subOut.SubmissionID+"/submit", authorTok, map[string]any{
		"update_note": "swap livery only",
	}); subCommit.Code != 200 {
		t.Fatalf("submit failed: %d %s", subCommit.Code, subCommit.Body.String())
	}
	if claimRec := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+subOut.SubmissionID+"/claim", modTok, nil); claimRec.Code != 200 {
		t.Fatalf("claim failed: %d %s", claimRec.Code, claimRec.Body.String())
	}

	// 1. trial-manifest: staged slot has empty cdn_url; inherited R2 slot carries cdn_url.
	manRec := doJSON(t, r, "GET", "/v1/liveries/mod/submissions/"+subOut.SubmissionID+"/trial-manifest", modTok, nil)
	if manRec.Code != 200 {
		t.Fatalf("trial-manifest failed: %d %s", manRec.Code, manRec.Body.String())
	}
	var manPayload struct {
		Items []struct {
			SlotKey      string `json:"slot_key"`
			TrialBlobURL string `json:"trial_blob_url"`
			CDNURL       string `json:"cdn_url"`
		} `json:"items"`
	}
	_ = json.Unmarshal(manRec.Body.Bytes(), &manPayload)
	if len(manPayload.Items) != 2 {
		t.Fatalf("expected 2 trial items, got %d (%s)", len(manPayload.Items), manRec.Body.String())
	}
	byKey := map[string]struct{ trialURL, cdnURL string }{}
	for _, it := range manPayload.Items {
		byKey[it.SlotKey] = struct{ trialURL, cdnURL string }{it.TrialBlobURL, it.CDNURL}
	}
	if byKey["1:10:livery"].cdnURL != "" {
		t.Fatalf("staged slot must not advertise cdn_url, got %q", byKey["1:10:livery"].cdnURL)
	}
	wantCDN := "https://cdn-blob-trial.example.com/" + suitBlobKey
	if byKey["1:10:suit"].cdnURL != wantCDN {
		t.Fatalf("inherited R2 slot cdn_url mismatch: got %q want %q", byKey["1:10:suit"].cdnURL, wantCDN)
	}

	// 2. trial-blob on staged slot: always 200 direct stream (never 302).
	stagedBlobRec := doJSON(t, r, "GET", byKey["1:10:livery"].trialURL, modTok, nil)
	if stagedBlobRec.Code != 200 || stagedBlobRec.Body.Len() == 0 {
		t.Fatalf("staged trial-blob expected 200, got %d len=%d", stagedBlobRec.Code, stagedBlobRec.Body.Len())
	}

	// 3. trial-blob on inherited R2 slot: default 302 redirect to CDN with Cache-Control: no-store.
	inhRedirRec := doJSON(t, r, "GET", byKey["1:10:suit"].trialURL, modTok, nil)
	if inhRedirRec.Code != http.StatusFound {
		t.Fatalf("inherited R2 trial-blob expected 302, got %d", inhRedirRec.Code)
	}
	if loc := inhRedirRec.Header().Get("Location"); loc != wantCDN {
		t.Fatalf("inherited R2 trial-blob redirect Location mismatch: got %q want %q", loc, wantCDN)
	}
	if cc := inhRedirRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("inherited R2 trial-blob Cache-Control expected no-store, got %q", cc)
	}

	// 4. trial-blob on inherited R2 slot with ?proxy=1: 200 direct stream from VPS fallback.
	inhProxyRec := doJSON(t, r, "GET", byKey["1:10:suit"].trialURL+"?proxy=1", modTok, nil)
	if inhProxyRec.Code != http.StatusOK || !bytes.Equal(inhProxyRec.Body.Bytes(), suitBlobBytes) {
		t.Fatalf("inherited R2 trial-blob ?proxy=1 expected 200 with exact bytes, got code=%d len=%d", inhProxyRec.Code, inhProxyRec.Body.Len())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
