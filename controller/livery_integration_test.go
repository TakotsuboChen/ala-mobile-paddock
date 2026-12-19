package controller_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/controller"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	// Fast uniform fill directly on Pix buffer so 2048x2048 creation takes <10ms.
	for y := 0; y < h; y++ {
		rowStart := y * img.Stride
		for x := 0; x < w; x++ {
			off := rowStart + x*4
			img.Pix[off] = c.R
			img.Pix[off+1] = c.G
			img.Pix[off+2] = c.B
			img.Pix[off+3] = c.A
		}
	}
	var buf bytes.Buffer
	enc := &png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func doMultipartLiveryFile(t *testing.T, r http.Handler, path, bearer string, fields map[string]string, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func approveAndWaitPackID(t *testing.T, pool *pgxpool.Pool, r http.Handler, subID, modTok string) string {
	t.Helper()
	rec := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+subID+"/decide", modTok, map[string]any{
		"decision": "approve",
	})
	if rec.Code != 200 {
		t.Fatalf("approve failed: %d %s", rec.Code, rec.Body.String())
	}
	controller.WaitAsyncLiveryPublishesForTest()
	var packID string
	var status string
	if err := pool.QueryRow(context.Background(), `
		SELECT COALESCE(target_pack_id::text, ''), status FROM livery_submissions WHERE id = $1
	`, subID).Scan(&packID, &status); err != nil {
		t.Fatalf("query submission %s after approve: %v", subID, err)
	}
	if status != "approved" || packID == "" {
		t.Fatalf("submission %s expected approved with pack_id after async publish, got status=%q packID=%q", subID, status, packID)
	}
	return packID
}

func insertDriverUserWithSession(t *testing.T, ctx context.Context, pool *pgxpool.Pool, username string) (uuid.UUID, string) {
	t.Helper()
	uid, _ := uuid.NewV7()
	passHash, _ := common.HashPassword("driverpass123")
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, pass_hash, reg_seq) VALUES ($1, $2, $3, nextval('user_reg_seq'))
	`, uid, username, passHash); err != nil {
		t.Fatalf("insert user %s: %v", username, err)
	}
	tok, _ := common.GenerateToken(32)
	tokHash := common.SHA256HexString(tok)
	if _, err := pool.Exec(ctx, `
		INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3)
	`, tokHash, uid, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatalf("insert session %s: %v", username, err)
	}
	return uid, tok
}

func loginTestAdmin(t *testing.T, r http.Handler) string {
	t.Helper()
	rec := doJSON(t, r, "POST", "/api/user/login", "", map[string]string{
		"username": "Takotsubo",
		"password": "admin-secret-pw",
	})
	if rec.Code != 200 {
		t.Fatalf("admin login failed: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Data.AccessToken == "" {
		t.Fatalf("empty admin access_token: %s", rec.Body.String())
	}
	return out.Data.AccessToken
}

func TestLiveryCryptoAndPNGValidation(t *testing.T) {
	png2048 := makeTestPNG(t, 2048, 2048, color.RGBA{R: 220, G: 0, B: 0, A: 255})
	proc, err := service.ProcessAndEncryptLiveryPNG("livery", png2048)
	if err != nil {
		t.Fatalf("valid 2048x2048 livery PNG failed: %v", err)
	}
	cfgPrev, err := jpeg.DecodeConfig(bytes.NewReader(proc.PreviewJPEG))
	if err != nil || cfgPrev.Width != 256 || cfgPrev.Height != 256 {
		t.Fatalf("preview JPEG expected 256x256, got %dx%d err=%v", cfgPrev.Width, cfgPrev.Height, err)
	}
	plain, w, h, err := service.DecryptAlivContainer(proc.EncryptedBox)
	if err != nil || w != 2048 || h != 2048 || !bytes.Equal(plain, png2048) {
		t.Fatalf("ALIV1 roundtrip mismatch w=%d h=%d err=%v", w, h, err)
	}

	// Tamper ciphertext byte -> must fail AEAD authentication.
	tampered := append([]byte(nil), proc.EncryptedBox...)
	tampered[len(tampered)-3] ^= 0xFF
	if _, _, _, err := service.DecryptAlivContainer(tampered); err == nil {
		t.Fatal("tampered ALIV1 container must fail decryption")
	}

	// 1:1 1024x1024 is allowed on all slot types (normalizes to 1024x1024), while non-square or <256 must fail.
	png1024 := makeTestPNG(t, 1024, 1024, color.RGBA{R: 20, G: 20, B: 200, A: 255})
	if p1024, err := service.ProcessAndEncryptLiveryPNG("livery", png1024); err != nil {
		t.Fatalf("1024x1024 livery should succeed under new 1:1 rule: %v", err)
	} else {
		plain1024, w1024, h1024, dErr := service.DecryptAlivContainer(p1024.EncryptedBox)
		if dErr != nil || w1024 != 1024 || h1024 != 1024 || len(plain1024) == 0 {
			t.Fatalf("1024x1024 livery roundtrip mismatch w=%d h=%d err=%v", w1024, h1024, dErr)
		}
	}
	nonSquare := makeTestPNG(t, 1024, 512, color.RGBA{R: 20, G: 200, B: 20, A: 255})
	if _, err := service.ProcessAndEncryptLiveryPNG("livery", nonSquare); err == nil {
		t.Fatal("non-1:1 PNG must be rejected")
	}
	tooSmall := makeTestPNG(t, 128, 128, color.RGBA{R: 200, G: 20, B: 20, A: 255})
	if _, err := service.ProcessAndEncryptLiveryPNG("helmet_1", tooSmall); err == nil {
		t.Fatal("<256 PNG must be rejected")
	}
	if _, err := service.ProcessAndEncryptLiveryPNG("helmet_1", png1024); err != nil {
		t.Fatalf("1024x1024 helmet should succeed: %v", err)
	}
	if _, err := service.ProcessAndEncryptLiveryPNG("suit", png1024); err != nil {
		t.Fatalf("1024x1024 suit should succeed: %v", err)
	}
	if _, err := service.ProcessAndEncryptLiveryPNG("suit", png2048); err != nil {
		t.Fatalf("2048x2048 suit should succeed: %v", err)
	}
	webpDisguised := []byte("RIFF\x00\x00\x00\x00WEBPfake_payload_data")
	if _, err := service.ProcessAndEncryptLiveryPNG("helmet_1", webpDisguised); err == nil {
		t.Fatal("non-PNG/JPG bytes must be rejected")
	}
}

func TestLiveryMarketWorkflowAndModerationPostgres(t *testing.T) {
	pool, r, cleanup := setupTestEnv(t)
	defer cleanup()
	ctx := context.Background()

	adminTok := loginTestAdmin(t, r)
	user1ID, user1Tok := insertDriverUserWithSession(t, ctx, pool, "CreatorOne")
	user2ID, user2Tok := insertDriverUserWithSession(t, ctx, pool, "ModReviewer")
	user3ID, user3Tok := insertDriverUserWithSession(t, ctx, pool, "BadActor")

	if constant.StandardRealTitle("real_special", 1952, "印第安纳波利斯 500", 0) != "1952 印第安纳波利斯 500 特殊涂装" {
		t.Fatalf("unexpected indy title spacing: %q", constant.StandardRealTitle("real_special", 1952, "印第安纳波利斯 500", 0))
	}
	if constant.StandardRealTitle("real_special", 2020, "70 周年大奖赛", 0) != "2020 70 周年大奖赛特殊涂装" {
		t.Fatalf("unexpected 70th title spacing: %q", constant.StandardRealTitle("real_special", 2020, "70 周年大奖赛", 0))
	}

	// 1. Verify pre-seeded 1950-2026 official GP catalog (77 seasons) and 2026 + 1950 exact names.
	catRec := doJSON(t, r, "GET", "/v1/liveries/catalog", user1Tok, nil)
	if catRec.Code != 200 {
		t.Fatalf("catalog failed: %d %s", catRec.Code, catRec.Body.String())
	}
	var catBody struct {
		Seasons []struct {
			Year int16 `json:"year"`
			GPs  []struct {
				ID     int    `json:"id"`
				GPSlug string `json:"gp_slug"`
				GPName string `json:"gp_name"`
			} `json:"gps"`
		} `json:"seasons"`
		Permissions struct {
			IsModerator     bool `json:"is_moderator"`
			ModPendingCount int  `json:"mod_pending_count"`
		} `json:"permissions"`
	}
	_ = json.Unmarshal(catRec.Body.Bytes(), &catBody)
	if len(catBody.Seasons) < 77 || catBody.Permissions.IsModerator || catBody.Permissions.ModPendingCount != 0 {
		t.Fatalf("unexpected catalog seasons=%d isMod=%v pending=%d", len(catBody.Seasons), catBody.Permissions.IsModerator, catBody.Permissions.ModPendingCount)
	}

	var vegas2026ID, malaysiaBahrain2026ID int
	has1950Indy := false
	has202070th := false
	for _, s := range catBody.Seasons {
		if s.Year == 2026 {
			for _, g := range s.GPs {
				if g.GPSlug == "las_vegas" {
					vegas2026ID = g.ID
				}
				if g.GPSlug == "bahrain_malaysia" && g.GPName == "马来西亚巴林大奖赛" {
					malaysiaBahrain2026ID = g.ID
				}
			}
		} else if s.Year == 2020 {
			for _, g := range s.GPs {
				if g.GPSlug == "70th_anniversary" && g.GPName == "70 周年大奖赛" {
					has202070th = true
				}
			}
		} else if s.Year == 1950 {
			for _, g := range s.GPs {
				if g.GPSlug == "indianapolis_500" && g.GPName == "印第安纳波利斯 500" {
					has1950Indy = true
				}
			}
		}
	}
	if vegas2026ID == 0 || malaysiaBahrain2026ID == 0 || !has1950Indy || !has202070th {
		t.Fatalf("missing catalog GPs: vegas=%d bahrain_malaysia=%d has1950Indy=%v has202070th=%v", vegas2026ID, malaysiaBahrain2026ID, has1950Indy, has202070th)
	}

	// Non-moderator cannot access moderator queue.
	if rec := doJSON(t, r, "GET", "/v1/liveries/mod/submissions", user1Tok, nil); rec.Code != 403 {
		t.Fatalf("non-mod queue access want 403 got %d", rec.Code)
	}

	// Admin appoints Creator2 (ModReviewer) as livery moderator.
	modGrant := doJSON(t, r, "PUT", "/api/paddock/users/"+user2ID.String()+"/livery-role", adminTok, map[string]any{
		"is_livery_moderator": true,
	})
	if modGrant.Code != 200 {
		t.Fatalf("grant moderator failed: %d %s", modGrant.Code, modGrant.Body.String())
	}

	// 2. CreatorOne creates real_special submission for 2026 Las Vegas GP (Active Aero era=1, Ferrari teamId=11 livery).
	draftRec := doJSON(t, r, "POST", "/v1/liveries/submissions", user1Tok, map[string]any{
		"action_type": "create_pack",
		"category":    "real_special",
		"era":         1,
		"season_year": 2026,
		"gp_id":       vegas2026ID,
		"description": "维加斯夜赛特别版涂装描述",
		"review_note": "仅审核员可见的内部说明",
	})
	if draftRec.Code != 200 {
		t.Fatalf("create draft failed: %d %s", draftRec.Code, draftRec.Body.String())
	}
	var draftBody struct {
		SubmissionID string `json:"submission_id"`
		Meta         struct {
			Title string `json:"title"`
		} `json:"meta"`
	}
	_ = json.Unmarshal(draftRec.Body.Bytes(), &draftBody)
	if draftBody.Meta.Title != "2026 拉斯维加斯大奖赛特殊涂装" {
		t.Fatalf("unexpected canonical title: %q", draftBody.Meta.Title)
	}

	png2048 := makeTestPNG(t, 2048, 2048, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	png1024 := makeTestPNG(t, 1024, 1024, color.RGBA{R: 255, G: 255, B: 0, A: 255})
	nonSquare := makeTestPNG(t, 1024, 512, color.RGBA{R: 255, G: 255, B: 0, A: 255})

	// Reject non-1:1 PNG on upload.
	badUpload := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+draftBody.SubmissionID+"/files", user1Tok, map[string]string{
		"era": "1", "team_id": "11", "slot_type": "livery", "paint_metallic": "1", "finish_matte": "0",
	}, "bad.png", nonSquare)
	if badUpload.Code != 400 {
		t.Fatalf("non-1:1 PNG want 400 got %d: %s", badUpload.Code, badUpload.Body.String())
	}

	// Upload valid 2048x2048 Ferrari livery + submit.
	okUpload := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+draftBody.SubmissionID+"/files", user1Tok, map[string]string{
		"era": "1", "team_id": "11", "slot_type": "livery", "paint_metallic": "1", "finish_matte": "0",
	}, "ferrari.png", png2048)
	if okUpload.Code != 200 {
		t.Fatalf("valid upload failed: %d %s", okUpload.Code, okUpload.Body.String())
	}
	subRec := doJSON(t, r, "POST", "/v1/liveries/submissions/"+draftBody.SubmissionID+"/submit", user1Tok, map[string]any{})
	if subRec.Code != 200 {
		t.Fatalf("submit draft failed: %d %s", subRec.Code, subRec.Body.String())
	}

	// Staging preview must NOT leak via /api/public/liveries/previews/...
	if pubLeak := doJSON(t, r, "GET", "/api/public/liveries/previews/liveries/staging/hack.jpg", "", nil); pubLeak.Code != 404 {
		t.Fatalf("staging leak want 404 got %d", pubLeak.Code)
	}

	// 3. Moderator checks catalog mod_pending_count == 1, claims, downloads trial blob, verifies review_note visibility, and approves.
	modCatRec := doJSON(t, r, "GET", "/v1/liveries/catalog", user2Tok, nil)
	var modCatBody struct {
		Permissions struct {
			IsModerator     bool `json:"is_moderator"`
			ModPendingCount int  `json:"mod_pending_count"`
		} `json:"permissions"`
	}
	_ = json.Unmarshal(modCatRec.Body.Bytes(), &modCatBody)
	if modCatRec.Code != 200 || !modCatBody.Permissions.IsModerator || modCatBody.Permissions.ModPendingCount != 1 {
		t.Fatalf("expected moderator catalog pending count 1, got code=%d %+v", modCatRec.Code, modCatBody.Permissions)
	}

	qRec := doJSON(t, r, "GET", "/v1/liveries/mod/submissions", user2Tok, nil)
	if qRec.Code != 200 || !stringsContains(qRec.Body.String(), draftBody.SubmissionID) || !stringsContains(qRec.Body.String(), "仅审核员可见的内部说明") {
		t.Fatalf("moderator queue missing submission or review_note: %d %s", qRec.Code, qRec.Body.String())
	}
	claimRec := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+draftBody.SubmissionID+"/claim", user2Tok, nil)
	if claimRec.Code != 200 {
		t.Fatalf("claim failed: %d %s", claimRec.Code, claimRec.Body.String())
	}
	manifestRec := doJSON(t, r, "GET", "/v1/liveries/mod/submissions/"+draftBody.SubmissionID+"/trial-manifest", user2Tok, nil)
	if manifestRec.Code != 200 {
		t.Fatalf("trial-manifest failed: %d %s", manifestRec.Code, manifestRec.Body.String())
	}
	var manBody struct {
		Items []struct {
			TrialBlobURL string `json:"trial_blob_url"`
		} `json:"items"`
	}
	_ = json.Unmarshal(manifestRec.Body.Bytes(), &manBody)
	if len(manBody.Items) != 1 {
		t.Fatalf("expected 1 trial item, got %d", len(manBody.Items))
	}
	blobRec := doJSON(t, r, "GET", manBody.Items[0].TrialBlobURL, user2Tok, nil)
	if blobRec.Code != 200 {
		t.Fatalf("trial blob failed: %d", blobRec.Code)
	}
	decBytes, dw, dh, dErr := service.DecryptAlivContainer(blobRec.Body.Bytes())
	if dErr != nil || dw != 2048 || dh != 2048 || !bytes.Equal(decBytes, png2048) {
		t.Fatalf("trial blob decrypt mismatch: err=%v %dx%d", dErr, dw, dh)
	}

	appPackID := approveAndWaitPackID(t, pool, r, draftBody.SubmissionID, user2Tok)
	appOut := struct{ PackID string }{PackID: appPackID}

	// After approval & staging cleanup, creator's /my/submissions still serves live /api/public/liveries/previews/... URL.
	mySubsRec := doJSON(t, r, "GET", "/v1/liveries/my/submissions", user1Tok, nil)
	if mySubsRec.Code != 200 {
		t.Fatalf("my submissions failed: %d %s", mySubsRec.Code, mySubsRec.Body.String())
	}
	var mySubsBody struct {
		Items []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Slots  []struct {
				PreviewURL string `json:"preview_url"`
			} `json:"slots"`
		} `json:"items"`
	}
	_ = json.Unmarshal(mySubsRec.Body.Bytes(), &mySubsBody)
	var approvedPrevURL string
	for _, it := range mySubsBody.Items {
		if it.ID == draftBody.SubmissionID && it.Status == "approved" && len(it.Slots) == 1 {
			approvedPrevURL = it.Slots[0].PreviewURL
		}
	}
	if approvedPrevURL == "" || !stringsContains(approvedPrevURL, "/api/public/liveries/previews/") {
		t.Fatalf("expected approved submission public preview URL, got %q", approvedPrevURL)
	}
	if prevFetch := doJSON(t, r, "GET", approvedPrevURL, "", nil); prevFetch.Code != 200 {
		t.Fatalf("approved submission preview fetch want 200 got %d", prevFetch.Code)
	}

	// Public pack detail shows description but never leaks review_note.
	pubDetail := doJSON(t, r, "GET", "/v1/liveries/packs/"+appOut.PackID, user1Tok, nil)
	if pubDetail.Code != 200 || !stringsContains(pubDetail.Body.String(), "维加斯夜赛特别版涂装描述") || stringsContains(pubDetail.Body.String(), "仅审核员可见的内部说明") {
		t.Fatalf("pack detail visibility check failed: %d %s", pubDetail.Code, pubDetail.Body.String())
	}

	// Incomplete historical real_regular (e.g. 1988, single slot only) is allowed without full-set check.
	regDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", user1Tok, map[string]any{
		"action_type": "create_pack",
		"category":    "real_regular",
		"era":         0,
		"season_year": 1988,
	})
	if regDraft.Code != 200 || !stringsContains(regDraft.Body.String(), "1988 常规涂装") {
		t.Fatalf("1988 real_regular draft failed: %d %s", regDraft.Code, regDraft.Body.String())
	}
	var regBody struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(regDraft.Body.Bytes(), &regBody)
	if upReg := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+regBody.SubmissionID+"/files", user1Tok, map[string]string{
		"era": "0", "team_id": "5", "slot_type": "livery", "display_team_id": "mclaren",
	}, "mp4_4.png", png2048); upReg.Code != 200 {
		t.Fatalf("1988 single-slot upload failed: %d %s", upReg.Code, upReg.Body.String())
	}
	if subReg := doJSON(t, r, "POST", "/v1/liveries/submissions/"+regBody.SubmissionID+"/submit", user1Tok, map[string]any{}); subReg.Code != 200 {
		t.Fatalf("incomplete 1988 real_regular submit should succeed, got %d %s", subReg.Code, subReg.Body.String())
	}

	// 4. Match-real now reports existing canonical pack & second contributor merges a helmet slot!
	matchRec := doJSON(t, r, "GET", "/v1/liveries/match-real?category=real_special&year=2026&era=1&gp_id="+itoa(vegas2026ID), user2Tok, nil)
	if matchRec.Code != 200 || !stringsContains(matchRec.Body.String(), `"exists":true`) {
		t.Fatalf("match-real expected exists=true: %d %s", matchRec.Code, matchRec.Body.String())
	}
	mergeDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", user2Tok, map[string]any{
		"action_type": "create_pack", // server auto-relates to merge_pack on canonical match!
		"category":    "real_special",
		"era":         1,
		"season_year": 2026,
		"gp_id":       vegas2026ID,
	})
	var mergeBody struct {
		SubmissionID string `json:"submission_id"`
		ActionType   string `json:"action_type"`
	}
	_ = json.Unmarshal(mergeDraft.Body.Bytes(), &mergeBody)
	if mergeBody.ActionType != "merge_pack" {
		t.Fatalf("expected auto-reclassified action_type=merge_pack, got %q", mergeBody.ActionType)
	}
	upHelm := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+mergeBody.SubmissionID+"/files", user2Tok, map[string]string{
		"era": "1", "team_id": "11", "slot_type": "helmet_1", "driver_id": "charles-leclerc",
	}, "helmet.png", png1024)
	if upHelm.Code != 200 {
		t.Fatalf("upload helmet failed: %d %s", upHelm.Code, upHelm.Body.String())
	}
	_ = doJSON(t, r, "POST", "/v1/liveries/submissions/"+mergeBody.SubmissionID+"/submit", user2Tok, map[string]any{})
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+mergeBody.SubmissionID+"/claim", user2Tok, nil)
	_ = approveAndWaitPackID(t, pool, r, mergeBody.SubmissionID, user2Tok)

	// 5. Market fuzzy search ("法利" / "拉斯特涂") and inclusive type filter ("helmet").
	mktRec := doJSON(t, r, "GET", "/v1/liveries/market?q=法利&type=helmet&sort=relevance", user1Tok, nil)
	if mktRec.Code != 200 || !stringsContains(mktRec.Body.String(), appOut.PackID) {
		t.Fatalf("fuzzy search + inclusive helmet filter missing pack: %d %s", mktRec.Code, mktRec.Body.String())
	}
	suitRec := doJSON(t, r, "GET", "/v1/liveries/market?type=suit", user1Tok, nil)
	if suitRec.Code != 200 || stringsContains(suitRec.Body.String(), appOut.PackID) {
		t.Fatalf("type=suit should not match pack without suit yet: %s", suitRec.Body.String())
	}

	// Download twice by same user -> download_count increments on every download (2), check-updates reflects bundle_version=2 & update_note.
	dl1 := doJSON(t, r, "POST", "/v1/liveries/packs/"+appOut.PackID+"/download", user1Tok, nil)
	dl2 := doJSON(t, r, "POST", "/v1/liveries/packs/"+appOut.PackID+"/download", user1Tok, nil)
	if dl1.Code != 200 || dl2.Code != 200 {
		t.Fatalf("download failed: %d / %d", dl1.Code, dl2.Code)
	}
	var dlBody struct {
		BundleVersion int64 `json:"bundle_version"`
		DownloadCount int64 `json:"download_count"`
		Items         []struct {
			BlobURL string `json:"blob_url"`
		} `json:"items"`
	}
	_ = json.Unmarshal(dl2.Body.Bytes(), &dlBody)
	if dlBody.DownloadCount != 2 || dlBody.BundleVersion != 2 || len(dlBody.Items) != 2 {
		t.Fatalf("unexpected download state: count=%d ver=%d items=%d", dlBody.DownloadCount, dlBody.BundleVersion, len(dlBody.Items))
	}
	// Encrypted production blob fetch succeeds only with auth.
	if noAuth := doJSON(t, r, "GET", dlBody.Items[0].BlobURL, "", nil); noAuth.Code != 401 {
		t.Fatalf("unauthenticated blob fetch want 401 got %d", noAuth.Code)
	}
	if authBlob := doJSON(t, r, "GET", dlBody.Items[0].BlobURL, user1Tok, nil); authBlob.Code != 200 {
		t.Fatalf("authenticated blob fetch want 200 got %d", authBlob.Code)
	}

	// 6. Violation deletion + cooldown blocks further upload (403) until admin clears it.
	badDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", user3Tok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"title":       "测试违规涂装",
	})
	var badBody struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(badDraft.Body.Bytes(), &badBody)
	_ = doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+badBody.SubmissionID+"/files", user3Tok, map[string]string{
		"era": "1", "team_id": "10", "slot_type": "helmet_1", "driver_id": "george-russell",
	}, "bad.png", png1024)
	_ = doJSON(t, r, "POST", "/v1/liveries/submissions/"+badBody.SubmissionID+"/submit", user3Tok, map[string]any{})
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+badBody.SubmissionID+"/claim", user2Tok, nil)
	violRec := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+badBody.SubmissionID+"/decide", user2Tok, map[string]any{
		"decision":     "delete_violation",
		"reason":       "违禁内容测试",
		"penalty_kind": "cooldown",
		"penalty_days": 7,
	})
	if violRec.Code != 200 {
		t.Fatalf("violation delete failed: %d %s", violRec.Code, violRec.Body.String())
	}
	if blockedDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", user3Tok, map[string]any{
		"action_type": "create_pack", "category": "fictional", "pack_kind": "single", "title": "冷却测试",
	}); blockedDraft.Code != 403 {
		t.Fatalf("cooldown user create draft want 403 got %d", blockedDraft.Code)
	}

	// Admin checks user list -> sees moderator flag & cooldown; clears livery ban -> user3 unblocked; paddock_ban kicks session.
	usersList := doJSON(t, r, "GET", "/api/paddock/users", adminTok, nil)
	if usersList.Code != 200 || !stringsContains(usersList.Body.String(), `"is_livery_moderator":true`) || !stringsContains(usersList.Body.String(), `"livery_ban_status":"cooldown"`) {
		t.Fatalf("admin user list missing livery role/ban state: %d %s", usersList.Code, usersList.Body.String())
	}
	clearRec := doJSON(t, r, "PUT", "/api/paddock/users/"+user3ID.String()+"/moderation", adminTok, map[string]any{
		"action": "clear_livery_ban",
		"reason": "申诉已解除",
	})
	if clearRec.Code != 200 {
		t.Fatalf("clear_livery_ban failed: %d %s", clearRec.Code, clearRec.Body.String())
	}
	unblockedDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", user3Tok, map[string]any{
		"action_type": "create_pack", "category": "fictional", "pack_kind": "single", "title": "解封后测试涂装",
	})
	if unblockedDraft.Code != 200 {
		t.Fatalf("unblocked user draft want 200 got %d: %s", unblockedDraft.Code, unblockedDraft.Body.String())
	}
	banAll := doJSON(t, r, "PUT", "/api/paddock/users/"+user3ID.String()+"/moderation", adminTok, map[string]any{
		"action": "paddock_ban",
		"reason": "严重红线封号",
	})
	if banAll.Code != 200 {
		t.Fatalf("paddock_ban failed: %d", banAll.Code)
	}
	if kicked := doJSON(t, r, "GET", "/v1/me", user3Tok, nil); kicked.Code != 401 && kicked.Code != 403 {
		t.Fatalf("paddock_banned session want 401/403 got %d", kicked.Code)
	}

	// 7. Feedback flow: user1 submits feedback -> catalog mod_pending_feedbacks=1 -> user2 resolves; user1 submits invalid feedback -> punished.
	fbPost := doJSON(t, r, "POST", "/v1/liveries/packs/"+appOut.PackID+"/feedback", user1Tok, map[string]any{
		"content": "一号车手头盔缺少赞助商贴纸",
	})
	if fbPost.Code != 200 {
		t.Fatalf("feedback post failed: %d %s", fbPost.Code, fbPost.Body.String())
	}
	var fbBody struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(fbPost.Body.Bytes(), &fbBody)
	catAfterFb := doJSON(t, r, "GET", "/v1/liveries/catalog", user2Tok, nil)
	if !stringsContains(catAfterFb.Body.String(), `"mod_pending_feedbacks":1`) {
		t.Fatalf("expected mod_pending_feedbacks=1 in catalog: %s", catAfterFb.Body.String())
	}
	modFbs := doJSON(t, r, "GET", "/v1/liveries/mod/feedbacks", user2Tok, nil)
	if modFbs.Code != 200 || !stringsContains(modFbs.Body.String(), fbBody.ID) {
		t.Fatalf("mod feedbacks missing new feedback: %d %s", modFbs.Code, modFbs.Body.String())
	}
	if clmFb := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fbBody.ID+"/claim", user2Tok, nil); clmFb.Code != 200 {
		t.Fatalf("claim feedback failed: %d %s", clmFb.Code, clmFb.Body.String())
	}
	fbResolve := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fbBody.ID+"/handle", user2Tok, map[string]any{
		"status":      "resolved",
		"handle_note": "已核实，欢迎直接补充投稿",
	})
	if fbResolve.Code != 200 {
		t.Fatalf("feedback resolve failed: %d %s", fbResolve.Code, fbResolve.Body.String())
	}
	myFbs := doJSON(t, r, "GET", "/v1/liveries/my/feedbacks", user1Tok, nil)
	if myFbs.Code != 200 || !stringsContains(myFbs.Body.String(), `"status":"resolved"`) {
		t.Fatalf("my feedbacks missing resolved entry: %d %s", myFbs.Code, myFbs.Body.String())
	}

	// 8. Incremental pack edit with slot deletion + flag override + description edit + author preservation.
	incEditDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", user1Tok, map[string]any{
		"action_type":          "merge_pack",
		"target_pack_id":       appOut.PackID,
		"category":             "real_special",
		"pack_kind":            "pack",
		"era":                  1,
		"season_year":          2026,
		"gp_id":                vegas2026ID,
		"description":          "更新后的维加斯介绍",
		"description_provided": true,
		"review_note":          "改为哑光并移除旧头盔，同步新增二号头盔",
		"require_update_note":  true,
		"deleted_slot_keys":    []string{"1:11:helmet_1"},
		"slot_flag_overrides": []map[string]any{
			{"slot_key": "1:11:livery", "paint_metallic": 0, "finish_matte": 1},
		},
	})
	if incEditDraft.Code != 200 {
		t.Fatalf("incremental edit draft failed: %d %s", incEditDraft.Code, incEditDraft.Body.String())
	}
	var incBody struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(incEditDraft.Body.Bytes(), &incBody)
	if upH2 := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+incBody.SubmissionID+"/files", user1Tok, map[string]string{
		"era": "1", "team_id": "11", "slot_type": "helmet_2", "driver_id": "lewis-hamilton",
	}, "h2.png", png1024); upH2.Code != 200 {
		t.Fatalf("upload h2 failed: %d %s", upH2.Code, upH2.Body.String())
	}
	if subInc := doJSON(t, r, "POST", "/v1/liveries/submissions/"+incBody.SubmissionID+"/submit", user1Tok, map[string]any{}); subInc.Code != 200 {
		t.Fatalf("incremental submit failed: %d %s", subInc.Code, subInc.Body.String())
	}
	modQ := doJSON(t, r, "GET", "/v1/liveries/mod/submissions", user2Tok, nil)
	if modQ.Code != 200 || !stringsContains(modQ.Body.String(), `"change_status":"updated_flags"`) || !stringsContains(modQ.Body.String(), `"deleted_slots":[{`) {
		t.Fatalf("mod queue missing incremental diff metadata: %d %s", modQ.Code, modQ.Body.String())
	}
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+incBody.SubmissionID+"/claim", user2Tok, nil)
	_ = approveAndWaitPackID(t, pool, r, incBody.SubmissionID, user2Tok)
	pubAfterInc := doJSON(t, r, "GET", "/v1/liveries/packs/"+appOut.PackID, user1Tok, nil)
	if pubAfterInc.Code != 200 || !stringsContains(pubAfterInc.Body.String(), "更新后的维加斯介绍") || stringsContains(pubAfterInc.Body.String(), `"slot_type":"helmet_1"`) {
		t.Fatalf("pack detail after incremental update unexpected: %d %s", pubAfterInc.Code, pubAfterInc.Body.String())
	}
	// 9. Reopen from pending -> disappears from mod queue -> resubmit; withdraw soft-deletes as withdrawn;
	// original fictional pack requires proof screenshots & blocks collaborator edits, while non-original allows edits;
	// feedback rejected requires reason & invalid_punished isolates feedback cooldown/ban from livery upload.
	reopenDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", user1Tok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"is_original": true,
		"title":       "原创虚构测试涂装",
		"description": "原创简介",
	})
	if reopenDraft.Code != 200 {
		t.Fatalf("original draft create failed: %d %s", reopenDraft.Code, reopenDraft.Body.String())
	}
	var origBody struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(reopenDraft.Body.Bytes(), &origBody)
	if upOrig := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+origBody.SubmissionID+"/files", user1Tok, map[string]string{
		"era": "1", "team_id": "10", "slot_type": "helmet_1",
	}, "orig.png", png1024); upOrig.Code != 200 {
		t.Fatalf("original slot upload failed: %d %s", upOrig.Code, upOrig.Body.String())
	}
	// Missing proof screenshot must be rejected with 400.
	if noProofSub := doJSON(t, r, "POST", "/v1/liveries/submissions/"+origBody.SubmissionID+"/submit", user1Tok, map[string]any{}); noProofSub.Code != 400 {
		t.Fatalf("original fictional submit without proofs want 400 got %d: %s", noProofSub.Code, noProofSub.Body.String())
	}
	proofRec := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+origBody.SubmissionID+"/proofs", user1Tok, map[string]string{}, "proof.png", makeTestPNG(t, 640, 360, color.RGBA{R: 40, G: 120, B: 220, A: 255}))
	if proofRec.Code != 200 {
		t.Fatalf("upload proof failed: %d %s", proofRec.Code, proofRec.Body.String())
	}
	if okOrigSub := doJSON(t, r, "POST", "/v1/liveries/submissions/"+origBody.SubmissionID+"/submit", user1Tok, map[string]any{}); okOrigSub.Code != 200 {
		t.Fatalf("original submit with proof failed: %d %s", okOrigSub.Code, okOrigSub.Body.String())
	}

	// /v1/me for moderator returns pending submissions & feedbacks counts (now 1988 reg + original fictional pending submissions = 2).
	meMod := doJSON(t, r, "GET", "/v1/me", user2Tok, nil)
	if meMod.Code != 200 || !stringsContains(meMod.Body.String(), `"mod_pending_submissions":2`) {
		t.Fatalf("expected /v1/me mod_pending_submissions=2: %d %s", meMod.Code, meMod.Body.String())
	}

	// Reopen pending -> transitions back to draft & leaves moderator queue.
	reopenRec := doJSON(t, r, "POST", "/v1/liveries/submissions/"+origBody.SubmissionID+"/reopen", user1Tok, nil)
	if reopenRec.Code != 200 || !stringsContains(reopenRec.Body.String(), `"status":"draft"`) {
		t.Fatalf("reopen failed: %d %s", reopenRec.Code, reopenRec.Body.String())
	}
	modQAfterReopen := doJSON(t, r, "GET", "/v1/liveries/mod/submissions", user2Tok, nil)
	if stringsContains(modQAfterReopen.Body.String(), origBody.SubmissionID) {
		t.Fatalf("reopened submission should disappear from mod queue: %s", modQAfterReopen.Body.String())
	}
	if reSub := doJSON(t, r, "POST", "/v1/liveries/submissions/"+origBody.SubmissionID+"/submit", user1Tok, map[string]any{}); reSub.Code != 200 {
		t.Fatalf("resubmit after reopen failed: %d %s", reSub.Code, reSub.Body.String())
	}

	modQWithProof := doJSON(t, r, "GET", "/v1/liveries/mod/submissions", user2Tok, nil)
	if !stringsContains(modQWithProof.Body.String(), `"is_original":true`) || !stringsContains(modQWithProof.Body.String(), `/proofs/`) {
		t.Fatalf("mod queue missing is_original or proofs: %s", modQWithProof.Body.String())
	}
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+origBody.SubmissionID+"/claim", user2Tok, nil)
	origPackID := approveAndWaitPackID(t, pool, r, origBody.SubmissionID, user2Tok)
	origAppOut := struct{ PackID string }{PackID: origPackID}

	// Non-author trying to edit original fictional pack must fail 403.
	if nonOwnerEdit := doJSON(t, r, "POST", "/v1/liveries/submissions", user2Tok, map[string]any{
		"action_type":    "update_item",
		"target_pack_id": origAppOut.PackID,
		"category":       "fictional",
		"pack_kind":      "single",
		"review_note":    "越权修改测试",
	}); nonOwnerEdit.Code != 403 {
		t.Fatalf("non-owner edit on original fictional want 403 got %d", nonOwnerEdit.Code)
	}

	// Non-original fictional pack allows collaborator update!
	nonOrigDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", user1Tok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"is_original": false,
		"title":       "转载虚构涂装",
	})
	var nonOrigBody struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(nonOrigDraft.Body.Bytes(), &nonOrigBody)
	_ = doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+nonOrigBody.SubmissionID+"/files", user1Tok, map[string]string{
		"era": "1", "team_id": "10", "slot_type": "suit",
	}, "suit.png", png1024)
	_ = doJSON(t, r, "POST", "/v1/liveries/submissions/"+nonOrigBody.SubmissionID+"/submit", user1Tok, map[string]any{})
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+nonOrigBody.SubmissionID+"/claim", user2Tok, nil)
	nonOrigPackID := approveAndWaitPackID(t, pool, r, nonOrigBody.SubmissionID, user2Tok)
	nonOrigAppOut := struct{ PackID string }{PackID: nonOrigPackID}
	if collabDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", user2Tok, map[string]any{
		"action_type":         "update_item",
		"target_pack_id":      nonOrigAppOut.PackID,
		"category":            "fictional",
		"pack_kind":           "single",
		"description":         "协作者补充简介",
		"description_provided": true,
		"review_note":         "协作者更新",
		"require_update_note": true,
	}); collabDraft.Code != 200 {
		t.Fatalf("collaborator draft on non-original fictional want 200 got %d: %s", collabDraft.Code, collabDraft.Body.String())
	} else {
		var tmpCollab struct {
			SubmissionID string `json:"submission_id"`
		}
		_ = json.Unmarshal(collabDraft.Body.Bytes(), &tmpCollab)
		// Soft withdraw keeps record with status=withdrawn in my/submissions.
		if delW := doJSON(t, r, "DELETE", "/v1/liveries/submissions/"+tmpCollab.SubmissionID, user2Tok, nil); delW.Code != 204 {
			t.Fatalf("withdraw want 204 got %d", delW.Code)
		}
		myUser2 := doJSON(t, r, "GET", "/v1/liveries/my/submissions", user2Tok, nil)
		if !stringsContains(myUser2.Body.String(), `"status":"withdrawn"`) {
			t.Fatalf("withdrawn submission record should stay visible: %s", myUser2.Body.String())
		}
	}

	// After second approved update on appOut.PackID, older approved submission has is_latest_version=false and newer has true.
	myUser1After := doJSON(t, r, "GET", "/v1/liveries/my/submissions", user1Tok, nil)
	var latestCheck struct {
		Items []struct {
			ID              string `json:"id"`
			Status          string `json:"status"`
			IsLatestVersion bool   `json:"is_latest_version"`
		} `json:"items"`
	}
	_ = json.Unmarshal(myUser1After.Body.Bytes(), &latestCheck)
	var oldLatest, newLatest *bool
	for i := range latestCheck.Items {
		it := &latestCheck.Items[i]
		if it.ID == draftBody.SubmissionID {
			oldLatest = &it.IsLatestVersion
		} else if it.ID == incBody.SubmissionID {
			newLatest = &it.IsLatestVersion
		}
	}
	if oldLatest == nil || *oldLatest || newLatest == nil || !*newLatest {
		t.Fatalf("expected old is_latest_version=false & new=true, got old=%v new=%v", oldLatest, newLatest)
	}

	// Feedback rejected & isolated feedback_ban (blocks feedback POST, does NOT block upload draft).
	fb2 := doJSON(t, r, "POST", "/v1/liveries/packs/"+appOut.PackID+"/feedback", user1Tok, map[string]any{"content": "无意义反馈测试一"})
	var fb2Body struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(fb2.Body.Bytes(), &fb2Body)
	if clm2 := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fb2Body.ID+"/claim", user2Tok, nil); clm2.Code != 200 {
		t.Fatalf("claim fb2 failed: %d", clm2.Code)
	}
	if rejNoReason := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fb2Body.ID+"/handle", user2Tok, map[string]any{
		"status": "rejected",
	}); rejNoReason.Code != 400 {
		t.Fatalf("rejected feedback without reason want 400 got %d", rejNoReason.Code)
	}
	if rejOk := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fb2Body.ID+"/handle", user2Tok, map[string]any{
		"status":      "rejected",
		"handle_note": "该涂装本身与真实一致，不予受理",
	}); rejOk.Code != 200 {
		t.Fatalf("rejected feedback failed: %d %s", rejOk.Code, rejOk.Body.String())
	}

	fb3 := doJSON(t, r, "POST", "/v1/liveries/packs/"+appOut.PackID+"/feedback", user1Tok, map[string]any{"content": "恶意刷屏反馈测试"})
	var fb3Body struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(fb3.Body.Bytes(), &fb3Body)
	if clm3 := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fb3Body.ID+"/claim", user2Tok, nil); clm3.Code != 200 {
		t.Fatalf("claim fb3 failed: %d", clm3.Code)
	}
	if punFb := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fb3Body.ID+"/handle", user2Tok, map[string]any{
		"status":       "invalid_punished",
		"handle_note":  "恶意虚假反馈",
		"penalty_kind": "feedback_ban",
	}); punFb.Code != 200 {
		t.Fatalf("invalid_punished feedback_ban failed: %d %s", punFb.Code, punFb.Body.String())
	}
	if blockedFb := doJSON(t, r, "POST", "/v1/liveries/packs/"+appOut.PackID+"/feedback", user1Tok, map[string]any{"content": "再次反馈"}); blockedFb.Code != 403 {
		t.Fatalf("feedback_banned user post feedback want 403 got %d", blockedFb.Code)
	}
	if uploadStillAllowed := doJSON(t, r, "POST", "/v1/liveries/submissions", user1Tok, map[string]any{
		"action_type": "create_pack", "category": "fictional", "pack_kind": "single", "title": "反馈封禁不影响上传",
	}); uploadStillAllowed.Code != 200 {
		t.Fatalf("feedback_ban must not block livery upload, got %d: %s", uploadStillAllowed.Code, uploadStillAllowed.Body.String())
	}
	_ = user1ID
}

func doJSONWithHeaders(t *testing.T, r http.Handler, method, path, bearer string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestLiveryV3FeaturesPostgres(t *testing.T) {
	pool, r, cleanup := setupTestEnv(t)
	defer cleanup()
	ctx := context.Background()

	adminTok := loginTestAdmin(t, r)
	authorID, authorTok := insertDriverUserWithSession(t, ctx, pool, "OrigAuthor")
	editor2ID, editor2Tok := insertDriverUserWithSession(t, ctx, pool, "EditorTwo")
	modID, modTok := insertDriverUserWithSession(t, ctx, pool, "ModAlpha")
	reporterID, reporterTok := insertDriverUserWithSession(t, ctx, pool, "ReporterU")
	_ = editor2ID
	_ = reporterID

	// Promote ModAlpha to livery moderator.
	if res := doJSON(t, r, "PUT", "/api/paddock/users/"+modID.String()+"/livery-role", adminTok, map[string]any{
		"is_livery_moderator": true,
	}); res.Code != 200 {
		t.Fatalf("promote mod failed: %d %s", res.Code, res.Body.String())
	}

	png1024 := makeTestPNG(t, 1024, 1024, color.RGBA{R: 12, G: 120, B: 230, A: 255})
	png512 := makeTestPNG(t, 512, 512, color.RGBA{R: 230, G: 120, B: 12, A: 255})

	// 1. Catalog exposes seasons_etag and default cooldown=3 rules.
	catRes := doJSON(t, r, "GET", "/v1/liveries/catalog", authorTok, nil)
	if catRes.Code != 200 {
		t.Fatalf("catalog failed: %d", catRes.Code)
	}
	var catBody struct {
		SeasonsETag string `json:"seasons_etag"`
		Rules       struct {
			MaxPngBytes      int   `json:"max_png_bytes"`
			MaxFinalPngBytes int   `json:"max_final_png_bytes"`
			CooldownDays     []int `json:"cooldown_days"`
		} `json:"rules"`
	}
	_ = json.Unmarshal(catRes.Body.Bytes(), &catBody)
	if catBody.SeasonsETag == "" || catBody.Rules.MaxPngBytes != 32*1024*1024 || catBody.Rules.MaxFinalPngBytes != 2*1024*1024 || len(catBody.Rules.CooldownDays) == 0 || catBody.Rules.CooldownDays[0] != 3 {
		t.Fatalf("unexpected catalog seasons_etag=%q rules=%+v", catBody.SeasonsETag, catBody.Rules)
	}
	catIfNone := doJSONWithHeaders(t, r, "GET", "/v1/liveries/catalog?seasons_etag="+catBody.SeasonsETag, authorTok, nil, nil)
	if catIfNone.Code != 200 || stringsContains(catIfNone.Body.String(), `"gp_name"`) {
		t.Fatalf("catalog matching seasons_etag should omit seasons payload, code=%d body=%s", catIfNone.Code, catIfNone.Body.String())
	}

	// 2. Author creates original fictional pack (only new uploads need proof), uploads slot + proof, submits.
	dOrig := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"is_original": true,
		"title":       "原创涂装V3",
	})
	if dOrig.Code != 200 {
		t.Fatalf("create original draft failed: %d %s", dOrig.Code, dOrig.Body.String())
	}
	var dOrigOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(dOrig.Body.Bytes(), &dOrigOut)

	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+dOrigOut.SubmissionID+"/files", authorTok, map[string]string{
		"era": "1", "team_id": "11", "slot_type": "livery", "paint_metallic": "1", "finish_matte": "0",
	}, "car.png", png1024); up.Code != 200 {
		t.Fatalf("slot upload failed: %d %s", up.Code, up.Body.String())
	}
	if proofUp := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+dOrigOut.SubmissionID+"/proofs", authorTok, nil, "proof.png", png512); proofUp.Code != 200 {
		t.Fatalf("new original proof upload failed: %d %s", proofUp.Code, proofUp.Body.String())
	}
	if sub := doJSON(t, r, "POST", "/v1/liveries/submissions/"+dOrigOut.SubmissionID+"/submit", authorTok, map[string]any{}); sub.Code != 200 {
		t.Fatalf("submit original failed: %d %s", sub.Code, sub.Body.String())
	}

	// 3. Mod claims, tests 1-claim-per-mod (409 on 2nd claim), tests 1h TTL auto-release, tests ETag on mod queue.
	queue1 := doJSON(t, r, "GET", "/v1/liveries/mod/submissions?status=active", modTok, nil)
	if queue1.Code != 200 {
		t.Fatalf("mod queue failed: %d %s", queue1.Code, queue1.Body.String())
	}
	qETag := queue1.Header().Get("ETag")
	if qETag == "" {
		t.Fatalf("mod queue missing ETag")
	}
	if q304 := doJSONWithHeaders(t, r, "GET", "/v1/liveries/mod/submissions?status=active", modTok, nil, map[string]string{
		"If-None-Match": qETag,
	}); q304.Code != 304 {
		t.Fatalf("mod queue ETag revalidation want 304 got %d", q304.Code)
	}

	// Second pending submission by editor2 for testing 1-claim-per-mod.
	d2 := doJSON(t, r, "POST", "/v1/liveries/submissions", editor2Tok, map[string]any{
		"action_type": "create_pack",
		"category":    "real_regular",
		"pack_kind":   "pack",
		"era":         1,
		"season_year": 2026,
		"title":       "2026 常规涂装",
	})
	var d2Out struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(d2.Body.Bytes(), &d2Out)
	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+d2Out.SubmissionID+"/files", editor2Tok, map[string]string{
		"era": "1", "team_id": "12", "slot_type": "livery", "paint_metallic": "0", "finish_matte": "0",
	}, "car2.png", png1024); up.Code != 200 {
		t.Fatalf("upload 2 failed: %d %s", up.Code, up.Body.String())
	}
	if sub := doJSON(t, r, "POST", "/v1/liveries/submissions/"+d2Out.SubmissionID+"/submit", editor2Tok, map[string]any{}); sub.Code != 200 {
		t.Fatalf("submit 2 failed: %d %s", sub.Code, sub.Body.String())
	}

	if c1 := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+dOrigOut.SubmissionID+"/claim", modTok, nil); c1.Code != 200 {
		t.Fatalf("claim 1 failed: %d %s", c1.Code, c1.Body.String())
	}
	if c2 := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d2Out.SubmissionID+"/claim", modTok, nil); c2.Code != 409 {
		t.Fatalf("second simultaneous claim want 409 got %d: %s", c2.Code, c2.Body.String())
	}

	// /v1/me reports active_claimed_submission_id.
	meRes := doJSON(t, r, "GET", "/v1/me", modTok, nil)
	if meRes.Code != 200 || !stringsContains(meRes.Body.String(), dOrigOut.SubmissionID) {
		t.Fatalf("/v1/me missing active_claimed_submission_id: %d %s", meRes.Code, meRes.Body.String())
	}

	// Backdate claim expiration >1h and invoke ReleaseExpiredLiveryClaims.
	if _, err := pool.Exec(ctx, `UPDATE livery_submissions SET claim_expires_at = now() - interval '5 minutes' WHERE id = $1`, dOrigOut.SubmissionID); err != nil {
		t.Fatal(err)
	}
	controller.ReleaseExpiredLiveryClaims(ctx, pool)
	meAfterExp := doJSON(t, r, "GET", "/v1/me", modTok, nil)
	if stringsContains(meAfterExp.Body.String(), dOrigOut.SubmissionID) {
		t.Fatalf("expired claim should have been cleared from /v1/me: %s", meAfterExp.Body.String())
	}

	// Re-claim and approve both submissions.
	if c1 := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+dOrigOut.SubmissionID+"/claim", modTok, nil); c1.Code != 200 {
		t.Fatalf("re-claim 1 failed: %d %s", c1.Code, c1.Body.String())
	}
	app1PackID := approveAndWaitPackID(t, pool, r, dOrigOut.SubmissionID, modTok)
	app1Out := struct{ PackID string }{PackID: app1PackID}

	if c2 := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d2Out.SubmissionID+"/claim", modTok, nil); c2.Code != 200 {
		t.Fatalf("claim 2 failed: %d %s", c2.Code, c2.Body.String())
	}
	app2PackID := approveAndWaitPackID(t, pool, r, d2Out.SubmissionID, modTok)
	app2Out := struct{ PackID string }{PackID: app2PackID}

	// 4. PackDetail supports ETag / 304 and hides original proof upload on updates.
	detRes := doJSON(t, r, "GET", "/v1/liveries/packs/"+app1Out.PackID, authorTok, nil)
	if detRes.Code != 200 {
		t.Fatalf("detail failed: %d", detRes.Code)
	}
	detETag := detRes.Header().Get("ETag")
	if detETag == "" {
		t.Fatalf("pack detail missing ETag")
	}
	if det304 := doJSONWithHeaders(t, r, "GET", "/v1/liveries/packs/"+app1Out.PackID, authorTok, nil, map[string]string{
		"If-None-Match": detETag,
	}); det304.Code != 304 {
		t.Fatalf("pack detail ETag revalidation want 304 got %d", det304.Code)
	}

	// Updating existing original pack: uploading proof MUST be rejected with 400 (#15).
	origUpDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type":    "merge_pack",
		"target_pack_id": app1Out.PackID,
		"category":       "fictional",
		"pack_kind":      "single",
		"is_original":    true,
		"title":          "原创涂装V3",
		"review_note":    "微调",
	})
	if origUpDraft.Code != 200 {
		t.Fatalf("create update draft failed: %d %s", origUpDraft.Code, origUpDraft.Body.String())
	}
	var origUpOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(origUpDraft.Body.Bytes(), &origUpOut)
	if proofReject := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+origUpOut.SubmissionID+"/proofs", authorTok, nil, "proof.png", png512); proofReject.Code != 400 {
		t.Fatalf("proof upload on update want 400 got %d: %s", proofReject.Code, proofReject.Body.String())
	}

	// 5. Draft lifecycle: begin-edit, mutate slot + description, revert-edit restores snapshot; discard deletes.
	if beg := doJSON(t, r, "POST", "/v1/liveries/submissions/"+origUpOut.SubmissionID+"/begin-edit", authorTok, nil); beg.Code != 204 {
		t.Fatalf("begin-edit failed: %d %s", beg.Code, beg.Body.String())
	}
	if mutMeta := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"submission_id":  origUpOut.SubmissionID,
		"action_type":    "merge_pack",
		"target_pack_id": app1Out.PackID,
		"category":       "fictional",
		"pack_kind":      "single",
		"is_original":    true,
		"title":          "改坏的标题",
		"description":    "未保存修改",
		"review_note":    "微调",
	}); mutMeta.Code != 200 {
		t.Fatalf("mutate meta failed: %d %s", mutMeta.Code, mutMeta.Body.String())
	}
	if mutSlot := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+origUpOut.SubmissionID+"/files", authorTok, map[string]string{
		"era": "1", "team_id": "11", "slot_type": "helmet_1", "paint_metallic": "0", "finish_matte": "0",
	}, "h.png", png1024); mutSlot.Code != 200 {
		t.Fatalf("mutate slot failed: %d %s", mutSlot.Code, mutSlot.Body.String())
	}
	if rev := doJSON(t, r, "POST", "/v1/liveries/submissions/"+origUpOut.SubmissionID+"/revert-edit", authorTok, nil); rev.Code != 204 {
		t.Fatalf("revert-edit failed: %d %s", rev.Code, rev.Body.String())
	}
	// After revert, title is restored and staged helmet_1 is gone.
	myAfterRev := doJSON(t, r, "GET", "/v1/liveries/my/submissions", authorTok, nil)
	if !stringsContains(myAfterRev.Body.String(), "原创涂装V3") || stringsContains(myAfterRev.Body.String(), "改坏的标题") || stringsContains(myAfterRev.Body.String(), "helmet_1") {
		t.Fatalf("revert-edit did not restore backup cleanly: %s", myAfterRev.Body.String())
	}
	if disc := doJSON(t, r, "DELETE", "/v1/liveries/submissions/"+origUpOut.SubmissionID+"?discard=1", authorTok, nil); disc.Code != 204 {
		t.Fatalf("discard draft failed: %d %s", disc.Code, disc.Body.String())
	}

	// 6. Single active update per target pack (409 for second submitter) + auto-expire drafts when pack updates (#8 & #14).
	updA := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type":    "merge_pack",
		"target_pack_id": app2Out.PackID,
		"category":       "real_regular",
		"pack_kind":      "pack",
		"era":            1,
		"season_year":    2026,
		"title":          "2026 常规涂装",
		"review_note":    "更新A",
	})
	if updA.Code != 200 {
		t.Fatalf("create updA failed: %d %s", updA.Code, updA.Body.String())
	}
	var updAOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(updA.Body.Bytes(), &updAOut)
	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+updAOut.SubmissionID+"/files", authorTok, map[string]string{
		"era": "1", "team_id": "12", "slot_type": "livery", "paint_metallic": "0", "finish_matte": "0",
	}, "car_a.png", png1024); up.Code != 200 {
		t.Fatalf("upload updA failed: %d", up.Code)
	}
	if subA := doJSON(t, r, "POST", "/v1/liveries/submissions/"+updAOut.SubmissionID+"/submit", authorTok, map[string]any{}); subA.Code != 200 {
		t.Fatalf("submit updA failed: %d %s", subA.Code, subA.Body.String())
	}

	updB := doJSON(t, r, "POST", "/v1/liveries/submissions", editor2Tok, map[string]any{
		"action_type":    "merge_pack",
		"target_pack_id": app2Out.PackID,
		"category":       "real_regular",
		"pack_kind":      "pack",
		"era":            1,
		"season_year":    2026,
		"title":          "2026 常规涂装",
		"review_note":    "更新B",
	})
	if updB.Code != 200 {
		t.Fatalf("create updB failed: %d %s", updB.Code, updB.Body.String())
	}
	var updBOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(updB.Body.Bytes(), &updBOut)
	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+updBOut.SubmissionID+"/files", editor2Tok, map[string]string{
		"era": "1", "team_id": "12", "slot_type": "livery", "paint_metallic": "0", "finish_matte": "0",
	}, "car_b.png", png1024); up.Code != 200 {
		t.Fatalf("upload updB failed: %d", up.Code)
	}
	if subB := doJSON(t, r, "POST", "/v1/liveries/submissions/"+updBOut.SubmissionID+"/submit", editor2Tok, map[string]any{}); subB.Code != 409 {
		t.Fatalf("second simultaneous update submit want 409 got %d: %s", subB.Code, subB.Body.String())
	}

	// Approve updA -> updB draft automatically transitions to draft_expired!
	if cA := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+updAOut.SubmissionID+"/claim", modTok, nil); cA.Code != 200 {
		t.Fatalf("claim updA failed: %d", cA.Code)
	}
	_ = approveAndWaitPackID(t, pool, r, updAOut.SubmissionID, modTok)
	myEd2 := doJSON(t, r, "GET", "/v1/liveries/my/submissions", editor2Tok, nil)
	if !stringsContains(myEd2.Body.String(), `"draft_expired"`) {
		t.Fatalf("expected updB to become draft_expired after pack update: %s", myEd2.Body.String())
	}

	// 7. Original pack feedback bidirectional flow + default 3-day penalty + violation records (#10, #11, A3).
	fbOrig := doJSON(t, r, "POST", "/v1/liveries/packs/"+app1Out.PackID+"/feedback", reporterTok, map[string]any{
		"content": "前翼编号疑似错位",
	})
	if fbOrig.Code != 200 {
		t.Fatalf("reporter feedback failed: %d %s", fbOrig.Code, fbOrig.Body.String())
	}
	var fbOrigOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(fbOrig.Body.Bytes(), &fbOrigOut)

	// Moderator forwards feedback to original author (requires claim + handle_note).
	if clmOrigFb := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fbOrigOut.ID+"/claim", modTok, nil); clmOrigFb.Code != 200 {
		t.Fatalf("claim fbOrig failed: %d", clmOrigFb.Code)
	}
	if fwdNoNote := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fbOrigOut.ID+"/handle", modTok, map[string]any{
		"status": "forwarded_to_author",
	}); fwdNoNote.Code != 400 {
		t.Fatalf("forwarded_to_author without note want 400 got %d", fwdNoNote.Code)
	}
	if fwdOk := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fbOrigOut.ID+"/handle", modTok, map[string]any{
		"status":      "forwarded_to_author",
		"handle_note": "请原作者核对前翼编号",
	}); fwdOk.Code != 200 {
		t.Fatalf("forwarded_to_author failed: %d %s", fwdOk.Code, fwdOk.Body.String())
	}

	// Author sees it in received_items and resolves it.
	authorFbList := doJSON(t, r, "GET", "/v1/liveries/my/feedbacks", authorTok, nil)
	if authorFbList.Code != 200 || !stringsContains(authorFbList.Body.String(), `"received_items"`) || !stringsContains(authorFbList.Body.String(), fbOrigOut.ID) {
		t.Fatalf("author received_items missing forwarded feedback: %d %s", authorFbList.Code, authorFbList.Body.String())
	}
	if authorHandle := doJSON(t, r, "POST", "/v1/liveries/author/feedbacks/"+fbOrigOut.ID+"/handle", authorTok, map[string]any{
		"status":       "author_resolved",
		"author_reply": "已修正并准备提交更新",
	}); authorHandle.Code != 200 {
		t.Fatalf("author handle failed: %d %s", authorHandle.Code, authorHandle.Body.String())
	}

	// Moderator directly sends feedback to author via mod/packs/:id/feedback-author.
	if modDirectFb := doJSON(t, r, "POST", "/v1/liveries/mod/packs/"+app1Out.PackID+"/feedback-author", modTok, map[string]any{
		"content": "头盔预览暗角建议微调",
	}); modDirectFb.Code != 200 {
		t.Fatalf("mod direct feedback-author failed: %d %s", modDirectFb.Code, modDirectFb.Body.String())
	}

	// Reporter submits spam feedback; mod punishes reporter without specifying days -> defaults to 3 days and writes violation record!
	fbSpam := doJSON(t, r, "POST", "/v1/liveries/packs/"+app1Out.PackID+"/feedback", reporterTok, map[string]any{
		"content": "无中生有水帖测试",
	})
	var fbSpamOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(fbSpam.Body.Bytes(), &fbSpamOut)
	if clmSpam := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fbSpamOut.ID+"/claim", modTok, nil); clmSpam.Code != 200 {
		t.Fatalf("claim fbSpam failed: %d", clmSpam.Code)
	}
	if punSpam := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fbSpamOut.ID+"/handle", modTok, map[string]any{
		"status":       "invalid_punished",
		"handle_note":  "恶意捏造问题",
		"penalty_kind": "feedback_cooldown",
	}); punSpam.Code != 200 {
		t.Fatalf("punish reporter default days failed: %d %s", punSpam.Code, punSpam.Body.String())
	} else if !stringsContains(punSpam.Body.String(), `"penalty_days":3`) {
		t.Fatalf("expected default cooldown penalty_days=3, got: %s", punSpam.Body.String())
	}

	// Moderator feedback queue shows reporter_violations formatted with 违规记录 text.
	modFbList := doJSON(t, r, "GET", "/v1/liveries/mod/feedbacks?status=all", modTok, nil)
	if modFbList.Code != 200 || !stringsContains(modFbList.Body.String(), "恶意捏造问题") || !stringsContains(modFbList.Body.String(), "3 天") {
		t.Fatalf("expected reporter_violations with 3天 record in mod/feedbacks: %d %s", modFbList.Code, modFbList.Body.String())
	}

	// Moderator direct ruling on original pack takes pack down and records violation for author.
	if ruling := doJSON(t, r, "POST", "/v1/liveries/mod/packs/"+app1Out.PackID+"/ruling", modTok, map[string]any{
		"reason":       "盗用他人原创贴图",
		"penalty_kind": "cooldown",
	}); ruling.Code != 200 {
		t.Fatalf("mod pack ruling failed: %d %s", ruling.Code, ruling.Body.String())
	}
	if checkDeleted := doJSON(t, r, "GET", "/v1/liveries/packs/"+app1Out.PackID, authorTok, nil); checkDeleted.Code != 404 {
		t.Fatalf("ruled-deleted pack should return 404, got %d", checkDeleted.Code)
	}
	_ = authorID
}

func stringsContains(s, sub string) bool {
	return bytes.Contains([]byte(s), []byte(sub))
}

func itoa(n int) string {
	return string([]byte{
		// simple positive integer formatter without extra import
	}) + func(v int) string {
		if v == 0 {
			return "0"
		}
		var b [12]byte
		i := len(b)
		for v > 0 {
			i--
			b[i] = byte('0' + v%10)
			v /= 10
		}
		return string(b[i:])
	}(n)
}
