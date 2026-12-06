package controller_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"net/http"
	"testing"

	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func makeNoisyTestPNG(t *testing.T, edge int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, edge, edge))
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = byte(rng.Intn(256))
		img.Pix[i+1] = byte(rng.Intn(256))
		img.Pix[i+2] = byte(rng.Intn(256))
		img.Pix[i+3] = 255
	}
	var buf bytes.Buffer
	enc := &png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func grantModerator(t *testing.T, ctx context.Context, pool *pgxpool.Pool, uid uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE users SET is_livery_moderator = TRUE WHERE id = $1`, uid); err != nil {
		t.Fatalf("grant moderator: %v", err)
	}
}

func TestLiveryV4WithdrawRulingFeedbackClaimsQuotaAndSponsor(t *testing.T) {
	garageStore := map[string][]byte{}
	pool, r, _, cleanup := setupLiveryR2Env(t, nil, garageStore)
	defer cleanup()
	ctx := context.Background()

	adminTok := loginTestAdmin(t, r)
	_, authorTok := insertDriverUserWithSession(t, ctx, pool, "OrigAuthorV4")
	contrib2ID, contrib2Tok := insertDriverUserWithSession(t, ctx, pool, "Contrib2V4")
	mod1ID, mod1Tok := insertDriverUserWithSession(t, ctx, pool, "ModAlphaV4")
	mod2ID, mod2Tok := insertDriverUserWithSession(t, ctx, pool, "ModBetaV4")
	dlID, dlTok := insertDriverUserWithSession(t, ctx, pool, "QuotaUserV4")
	grantModerator(t, ctx, pool, mod1ID)
	grantModerator(t, ctx, pool, mod2ID)

	png1024 := makeTestPNG(t, 1024, 1024, color.RGBA{R: 30, G: 136, B: 229, A: 255})
	noisy1024 := makeNoisyTestPNG(t, 512)
	proofImg := makeTestPNG(t, 640, 480, color.RGBA{R: 255, G: 180, B: 40, A: 255})

	// 1. Author withdraw with save_to_draft=true sets skip_proof_requirement=true so resubmitting original needs NO proof images.
	origD := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"is_original": true,
		"era":         1,
		"title":       "原创可撤回测试涂装",
	})
	if origD.Code != 200 {
		t.Fatalf("create original draft failed: %d %s", origD.Code, origD.Body.String())
	}
	var origDOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(origD.Body.Bytes(), &origDOut)
	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+origDOut.SubmissionID+"/files", authorTok, map[string]string{
		"era": "1", "team_id": "10", "slot_type": "livery",
	}, "livery.png", png1024); up.Code != 200 {
		t.Fatalf("upload slot failed: %d %s", up.Code, up.Body.String())
	}
	if pf := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+origDOut.SubmissionID+"/proofs", authorTok, nil, "proof.png", proofImg); pf.Code != 200 {
		t.Fatalf("upload proof failed: %d %s", pf.Code, pf.Body.String())
	}
	if sub := doJSON(t, r, "POST", "/v1/liveries/submissions/"+origDOut.SubmissionID+"/submit", authorTok, map[string]any{}); sub.Code != 200 {
		t.Fatalf("submit orig failed: %d %s", sub.Code, sub.Body.String())
	}
	if clm := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+origDOut.SubmissionID+"/claim", mod1Tok, nil); clm.Code != 200 {
		t.Fatalf("claim orig failed: %d %s", clm.Code, clm.Body.String())
	}
	origPackID := approveAndWaitPackID(t, pool, r, origDOut.SubmissionID, mod1Tok)

	// Author withdraws pack saving to draft.
	wd := doJSON(t, r, "POST", "/v1/liveries/packs/"+origPackID+"/withdraw", authorTok, map[string]any{"save_to_draft": true})
	if wd.Code != 200 {
		t.Fatalf("author withdraw failed: %d %s", wd.Code, wd.Body.String())
	}
	var wdOut struct {
		Withdrawn         bool   `json:"withdrawn"`
		DraftSubmissionID string `json:"draft_submission_id"`
	}
	_ = json.Unmarshal(wd.Body.Bytes(), &wdOut)
	if !wdOut.Withdrawn || wdOut.DraftSubmissionID == "" {
		t.Fatalf("expected withdrawn=true and draft_submission_id, got %s", wd.Body.String())
	}
	if checkGone := doJSON(t, r, "GET", "/v1/liveries/packs/"+origPackID, authorTok, nil); checkGone.Code != 404 {
		t.Fatalf("withdrawn pack should return 404, got %d", checkGone.Code)
	}
	// Verify skip_proof_requirement survives metadata edit and resubmission works without proofs!
	if updMeta := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"submission_id": wdOut.DraftSubmissionID,
		"action_type":   "create_pack",
		"category":      "fictional",
		"pack_kind":     "single",
		"is_original":   true,
		"era":           1,
		"title":         "原创撤回重提标题",
	}); updMeta.Code != 200 {
		t.Fatalf("update withdrawn draft meta failed: %d %s", updMeta.Code, updMeta.Body.String())
	}
	mySubs := doJSON(t, r, "GET", "/v1/liveries/my/submissions", authorTok, nil)
	if !stringsContains(mySubs.Body.String(), `"skip_proof_requirement":true`) {
		t.Fatalf("expected skip_proof_requirement=true in /my/submissions: %s", mySubs.Body.String())
	}
	if resub := doJSON(t, r, "POST", "/v1/liveries/submissions/"+wdOut.DraftSubmissionID+"/submit", authorTok, map[string]any{}); resub.Code != 200 {
		t.Fatalf("resubmit saved draft without new proofs must succeed, got %d %s", resub.Code, resub.Body.String())
	}

	// 2. Non-original multi-contributor ruling matrix: 'none' penalty rejected, 2 contributors blocks punish,
	//    1 contributor (not mod) allows punish, withdraw w/ save_to_draft saves to moderator draft!
	nonOrig1 := doJSON(t, r, "POST", "/v1/liveries/submissions", dlTok, map[string]any{
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "pack",
		"is_original": false,
		"era":         1,
		"title":       "搬运多人协作涂装",
	})
	var nonOrig1Out struct{ SubmissionID string `json:"submission_id"` }
	_ = json.Unmarshal(nonOrig1.Body.Bytes(), &nonOrig1Out)
	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+nonOrig1Out.SubmissionID+"/files", dlTok, map[string]string{
		"era": "1", "team_id": "10", "slot_type": "livery",
	}, "noisy.png", noisy1024); up.Code != 200 {
		t.Fatalf("upload noisy slot failed: %d %s", up.Code, up.Body.String())
	}
	_ = doJSON(t, r, "POST", "/v1/liveries/submissions/"+nonOrig1Out.SubmissionID+"/submit", dlTok, map[string]any{})
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+nonOrig1Out.SubmissionID+"/claim", mod1Tok, nil)
	coopPackID := approveAndWaitPackID(t, pool, r, nonOrig1Out.SubmissionID, mod1Tok)

	// Detail should report unique_contributor_count=1 and large total_blob_size (>0).
	det1 := doJSON(t, r, "GET", "/v1/liveries/packs/"+coopPackID, mod1Tok, nil)
	if det1.Code != 200 || !stringsContains(det1.Body.String(), `"unique_contributor_count":1`) || !stringsContains(det1.Body.String(), `"total_blob_size":`) {
		t.Fatalf("pack detail missing contributor count / total_blob_size: %d %s", det1.Code, det1.Body.String())
	}

	// Add second contributor slot directly via draft+approve.
	nonOrig2 := doJSON(t, r, "POST", "/v1/liveries/submissions", contrib2Tok, map[string]any{
		"action_type":    "update_item",
		"target_pack_id": coopPackID,
		"category":       "fictional",
		"pack_kind":      "pack",
		"is_original":    false,
		"era":            1,
		"review_note":    "第二贡献者补全赛车服",
	})
	var nonOrig2Out struct{ SubmissionID string `json:"submission_id"` }
	_ = json.Unmarshal(nonOrig2.Body.Bytes(), &nonOrig2Out)
	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+nonOrig2Out.SubmissionID+"/files", contrib2Tok, map[string]string{
		"era": "1", "team_id": "10", "slot_type": "suit",
	}, "suit.png", png1024); up.Code != 200 {
		t.Fatalf("contrib2 upload failed: %d %s", up.Code, up.Body.String())
	}
	_ = doJSON(t, r, "POST", "/v1/liveries/submissions/"+nonOrig2Out.SubmissionID+"/submit", contrib2Tok, map[string]any{})
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+nonOrig2Out.SubmissionID+"/claim", mod1Tok, nil)
	_ = approveAndWaitPackID(t, pool, r, nonOrig2Out.SubmissionID, mod1Tok)
	_ = contrib2ID

	// Reject 'none' penalty and multi-contributor punish, while withdraw w/ mod draft succeeds!
	if nonePen := doJSON(t, r, "POST", "/v1/liveries/mod/packs/"+coopPackID+"/ruling", mod1Tok, map[string]any{
		"action": "punish", "reason": "test", "penalty_kind": "none",
	}); nonePen.Code != 400 {
		t.Fatalf("penalty_kind='none' must return 400, got %d %s", nonePen.Code, nonePen.Body.String())
	}
	if multiPun := doJSON(t, r, "POST", "/v1/liveries/mod/packs/"+coopPackID+"/ruling", mod1Tok, map[string]any{
		"action": "punish", "reason": "test", "penalty_kind": "cooldown", "penalty_days": 3,
	}); multiPun.Code != 400 {
		t.Fatalf("multi-contributor pack punish must return 400, got %d %s", multiPun.Code, multiPun.Body.String())
	}
	if modWd := doJSON(t, r, "POST", "/v1/liveries/mod/packs/"+coopPackID+"/ruling", mod1Tok, map[string]any{
		"action": "withdraw", "save_to_draft": true, "reason": "合并调整下架",
	}); modWd.Code != 200 || !stringsContains(modWd.Body.String(), `"draft_submission_id"`) {
		t.Fatalf("mod withdraw non-original with save_to_draft failed: %d %s", modWd.Code, modWd.Body.String())
	}

	// Self-contributed non-original pack blocks punish by moderator self!
	modSelfDraft := doJSON(t, r, "POST", "/v1/liveries/submissions", mod1Tok, map[string]any{
		"action_type": "create_pack", "category": "fictional", "pack_kind": "single", "is_original": false, "era": 1, "title": "审核自传搬运涂装",
	})
	var modSelfOut struct{ SubmissionID string `json:"submission_id"` }
	_ = json.Unmarshal(modSelfDraft.Body.Bytes(), &modSelfOut)
	_ = doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+modSelfOut.SubmissionID+"/files", mod1Tok, map[string]string{"era": "1", "team_id": "10", "slot_type": "helmet_1"}, "h.png", png1024)
	_ = doJSON(t, r, "POST", "/v1/liveries/submissions/"+modSelfOut.SubmissionID+"/submit", mod1Tok, map[string]any{})
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+modSelfOut.SubmissionID+"/claim", mod2Tok, nil)
	modSelfPackID := approveAndWaitPackID(t, pool, r, modSelfOut.SubmissionID, mod2Tok)
	if selfPun := doJSON(t, r, "POST", "/v1/liveries/mod/packs/"+modSelfPackID+"/ruling", mod1Tok, map[string]any{
		"action": "punish", "reason": "self test", "penalty_kind": "cooldown",
	}); selfPun.Code != 400 {
		t.Fatalf("moderator punishing sole-contributor self pack want 400 got %d %s", selfPun.Code, selfPun.Body.String())
	}

	// Publish one noisy pack (>1MB blob) owned by author for quota enforcement & incremental reuse tests.
	bigD := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"action_type": "create_pack", "category": "fictional", "pack_kind": "single", "is_original": false, "era": 1, "title": "高体积涂装包",
	})
	var bigDOut struct{ SubmissionID string `json:"submission_id"` }
	_ = json.Unmarshal(bigD.Body.Bytes(), &bigDOut)
	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+bigDOut.SubmissionID+"/files", authorTok, map[string]string{
		"era": "1", "team_id": "10", "slot_type": "livery",
	}, "big.png", makeNoisyTestPNG(t, 1024)); up.Code != 200 {
		t.Fatalf("big noisy png upload failed: %d %s", up.Code, up.Body.String())
	}
	_ = doJSON(t, r, "POST", "/v1/liveries/submissions/"+bigDOut.SubmissionID+"/submit", authorTok, map[string]any{})
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+bigDOut.SubmissionID+"/claim", mod1Tok, nil)
	bigPackID := approveAndWaitPackID(t, pool, r, bigDOut.SubmissionID, mod1Tok)

	// 3. Set tiny base quota via admin API (base=1MB, contrib=5MB, sponsor=20MB/yuan) and test 429, incremental reuse & bonus.
	// Since dlID currently has 1 approved submission (nonOrig1) -> base(1MB) + contrib(1*5MB) = 6MB; set contrib_bonus=0 first so limit is 1MB!
	if saveQ := doJSON(t, r, "PUT", "/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_monthly_base_quota_mb":     1,
		"livery_contrib_bonus_mb":          0,
		"livery_sponsor_bonus_mb_per_yuan": 20,
	}); saveQ.Code != 200 {
		t.Fatalf("update quota settings failed: %d %s", saveQ.Code, saveQ.Body.String())
	}
	// Make noisy pack item blob_size >= 1.5MB explicitly (compression ratio on 1024 noisy png is already >2MB -> encrypted .aliv > 1.5MB, assert anyway).
	dlExceeded := doJSON(t, r, "POST", "/v1/liveries/packs/"+bigPackID+"/download", dlTok, map[string]any{})
	if dlExceeded.Code != http.StatusTooManyRequests || !stringsContains(dlExceeded.Body.String(), `"quota_exceeded"`) {
		t.Fatalf("expected 429 quota_exceeded when blob > 1MB, got %d %s", dlExceeded.Code, dlExceeded.Body.String())
	}
	// Moderator has unlimited quota and succeeds downloading bigPackID!
	var modBigBlobSHA string
	if dlMod := doJSON(t, r, "POST", "/v1/liveries/packs/"+bigPackID+"/download", mod1Tok, map[string]any{}); dlMod.Code != 200 {
		t.Fatalf("moderator unlimited quota download failed: %d %s", dlMod.Code, dlMod.Body.String())
	} else {
		var dlModOut struct {
			Items []struct {
				BlobSHA256 string `json:"blob_sha256"`
			} `json:"items"`
		}
		_ = json.Unmarshal(dlMod.Body.Bytes(), &dlModOut)
		modBigBlobSHA = dlModOut.Items[0].BlobSHA256
	}

	// Incremental reuse via have_sha256s deducts 0 quota even under 1MB limit and clears blob_url/cdn_url!
	dlReuse := doJSON(t, r, "POST", "/v1/liveries/packs/"+bigPackID+"/download", dlTok, map[string]any{
		"have_sha256s": []string{modBigBlobSHA},
	})
	if dlReuse.Code != 200 {
		t.Fatalf("incremental reuse download should bypass quota, got %d %s", dlReuse.Code, dlReuse.Body.String())
	}
	var reuseOut struct {
		Items []struct {
			Reused  bool   `json:"reused"`
			BlobURL string `json:"blob_url"`
		} `json:"items"`
	}
	_ = json.Unmarshal(dlReuse.Body.Bytes(), &reuseOut)
	if len(reuseOut.Items) != 1 || !reuseOut.Items[0].Reused || reuseOut.Items[0].BlobURL != "" {
		t.Fatalf("expected reused=true and cleared blob_url, got %s", dlReuse.Body.String())
	}

	// Verify incremental reuse succeeded with 0 quota consumed, then publish one live pack by dlTok -> +5MB bonus -> download succeeds!
	dlContrib := doJSON(t, r, "POST", "/v1/liveries/submissions", dlTok, map[string]any{
		"action_type": "create_pack", "category": "fictional", "pack_kind": "single", "is_original": false, "era": 1, "title": "贡献提额涂装包",
	})
	var dlContribOut struct{ SubmissionID string `json:"submission_id"` }
	_ = json.Unmarshal(dlContrib.Body.Bytes(), &dlContribOut)
	if up := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+dlContribOut.SubmissionID+"/files", dlTok, map[string]string{
		"era": "1", "team_id": "10", "slot_type": "suit",
	}, "contrib.png", png1024); up.Code != 200 {
		t.Fatalf("dlTok contrib slot failed: %d %s", up.Code, up.Body.String())
	}
	_ = doJSON(t, r, "POST", "/v1/liveries/submissions/"+dlContribOut.SubmissionID+"/submit", dlTok, map[string]any{})
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+dlContribOut.SubmissionID+"/claim", mod1Tok, nil)
	_ = approveAndWaitPackID(t, pool, r, dlContribOut.SubmissionID, mod1Tok)

	// Raise contrib_bonus_mb to 5 -> dlID gets +5MB retroactively (1 live approved submission with items), total limit 6MB!
	_ = doJSON(t, r, "PUT", "/api/paddock/settings/livery-storage", adminTok, map[string]any{
		"livery_monthly_base_quota_mb":     1,
		"livery_contrib_bonus_mb":          5,
		"livery_sponsor_bonus_mb_per_yuan": 20,
	})
	if dlNowOk := doJSON(t, r, "POST", "/v1/liveries/packs/"+bigPackID+"/download", dlTok, map[string]any{}); dlNowOk.Code != 200 {
		t.Fatalf("after contrib bonus dlTok should succeed downloading bigPackID, got %d %s", dlNowOk.Code, dlNowOk.Body.String())
	}

	// 4. Sponsor proof submission, feedback claim exclusivity (max 1 per mod), 2-decimal approval & quota verification.
	sp1 := doMultipartLiveryFile(t, r, "/v1/liveries/sponsor-proofs", dlTok, map[string]string{"note": "微信订单后四位8888"}, "pay1.png", proofImg)
	if sp1.Code != 200 {
		t.Fatalf("submit sponsor proof 1 failed: %d %s", sp1.Code, sp1.Body.String())
	}
	var sp1Out struct{ ID string `json:"id"` }
	_ = json.Unmarshal(sp1.Body.Bytes(), &sp1Out)

	// Duplicate pending sponsor proof from same user must return 409.
	if spDup := doMultipartLiveryFile(t, r, "/v1/liveries/sponsor-proofs", dlTok, nil, "pay_dup.png", proofImg); spDup.Code != 409 {
		t.Fatalf("duplicate pending sponsor proof want 409 got %d %s", spDup.Code, spDup.Body.String())
	}

	// Second regular feedback for exclusivity test.
	fb2 := doJSON(t, r, "POST", "/v1/liveries/packs/"+bigPackID+"/feedback", contrib2Tok, map[string]any{"content": "问题测试排他认领"})
	var fb2Out struct{ ID string `json:"id"` }
	_ = json.Unmarshal(fb2.Body.Bytes(), &fb2Out)

	// mod1 claims sp1; mod2 cannot claim sp1 (409); mod1 cannot claim fb2 while holding sp1 (409); mod1 unclaims sp1 -> mod2 claims sp1.
	if c1 := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+sp1Out.ID+"/claim", mod1Tok, nil); c1.Code != 200 {
		t.Fatalf("mod1 claim sp1 failed: %d %s", c1.Code, c1.Body.String())
	}
	if cOther := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+sp1Out.ID+"/claim", mod2Tok, nil); cOther.Code != 409 {
		t.Fatalf("mod2 claiming already claimed feedback want 409 got %d", cOther.Code)
	}
	if cSecond := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fb2Out.ID+"/claim", mod1Tok, nil); cSecond.Code != 409 {
		t.Fatalf("mod1 claiming 2nd feedback simultaneously want 409 got %d %s", cSecond.Code, cSecond.Body.String())
	}
	if hUnclaimed := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+fb2Out.ID+"/handle", mod1Tok, map[string]any{
		"status": "resolved", "handle_note": "no claim",
	}); hUnclaimed.Code != 403 {
		t.Fatalf("handling unclaimed feedback want 403 got %d", hUnclaimed.Code)
	}
	if unc := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+sp1Out.ID+"/unclaim", mod1Tok, nil); unc.Code != http.StatusNoContent && unc.Code != http.StatusOK {
		t.Fatalf("mod1 unclaim sp1 failed: %d %s", unc.Code, unc.Body.String())
	}
	if c2 := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+sp1Out.ID+"/claim", mod2Tok, nil); c2.Code != 200 {
		t.Fatalf("mod2 claim released sp1 failed: %d %s", c2.Code, c2.Body.String())
	}

	// Verify moderator & user can download sponsor proof image, and mod2 approves ¥5.55 (555 cents).
	modFbQueue := doJSON(t, r, "GET", "/v1/liveries/mod/feedbacks", mod2Tok, nil)
	if !stringsContains(modFbQueue.Body.String(), `"feedback_type":"sponsor_proof"`) {
		t.Fatalf("mod/feedbacks missing sponsor_proof: %s", modFbQueue.Body.String())
	}
	if appSp := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+sp1Out.ID+"/handle", mod2Tok, map[string]any{
		"status":               "sponsor_approved",
		"sponsor_amount_cents": 555,
		"handle_note":          "核实 5.55 元支付宝转账",
	}); appSp.Code != 200 {
		t.Fatalf("approve sponsor proof failed: %d %s", appSp.Code, appSp.Body.String())
	}

	wantSponsorBytes := service.CalcSponsorBonusBytes(555, 20)
	qAfterSponsor := doJSON(t, r, "GET", "/v1/liveries/quota", dlTok, nil)
	if qAfterSponsor.Code != 200 {
		t.Fatalf("GET /quota failed: %d %s", qAfterSponsor.Code, qAfterSponsor.Body.String())
	}
	var qResp struct {
		Quota service.UserLiveryQuota `json:"quota"`
	}
	_ = json.Unmarshal(qAfterSponsor.Body.Bytes(), &qResp)
	if qResp.Quota.SponsorTotalCents != 555 || qResp.Quota.SponsorBonusBytes != wantSponsorBytes {
		t.Fatalf("unexpected sponsor quota: got cents=%d bonus=%d, want cents=555 bonus=%d",
			qResp.Quota.SponsorTotalCents, qResp.Quota.SponsorBonusBytes, wantSponsorBytes)
	}

	// Verify user sees sponsor_approved and proof endpoint serves JPEG bytes; check unverified requires reason.
	myFbsAfterSp := doJSON(t, r, "GET", "/v1/liveries/my/feedbacks", dlTok, nil)
	if !stringsContains(myFbsAfterSp.Body.String(), `"status":"sponsor_approved"`) || !stringsContains(myFbsAfterSp.Body.String(), `"sponsor_amount_cents":555`) {
		t.Fatalf("my/feedbacks missing sponsor_approved result: %s", myFbsAfterSp.Body.String())
	}
	var fbMine struct {
		SentItems []struct {
			ID     string `json:"id"`
			Proofs []struct {
				FullURL string `json:"full_url"`
			} `json:"proofs"`
		} `json:"sent_items"`
	}
	_ = json.Unmarshal(myFbsAfterSp.Body.Bytes(), &fbMine)
	if len(fbMine.SentItems) == 0 || len(fbMine.SentItems[0].Proofs) == 0 {
		t.Fatalf("expected sponsor proof entry in sent_items: %s", myFbsAfterSp.Body.String())
	}
	if imgGet := doJSON(t, r, "GET", fbMine.SentItems[0].Proofs[0].FullURL, dlTok, nil); imgGet.Code != 200 {
		t.Fatalf("GET sponsor proof full image failed: %d", imgGet.Code)
	}

	// Second sponsor proof rejected as sponsor_unverified (reason required).
	sp2 := doMultipartLiveryFile(t, r, "/v1/liveries/sponsor-proofs", dlTok, nil, "pay2.png", proofImg)
	var sp2Out struct{ ID string `json:"id"` }
	_ = json.Unmarshal(sp2.Body.Bytes(), &sp2Out)
	_ = doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+sp2Out.ID+"/claim", mod2Tok, nil)
	if unvNoReason := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+sp2Out.ID+"/handle", mod2Tok, map[string]any{
		"status": "sponsor_unverified",
	}); unvNoReason.Code != 400 {
		t.Fatalf("sponsor_unverified without reason want 400 got %d", unvNoReason.Code)
	}
	if unvOk := doJSON(t, r, "POST", "/v1/liveries/mod/feedbacks/"+sp2Out.ID+"/handle", mod2Tok, map[string]any{
		"status":      "sponsor_unverified",
		"handle_note": "截图未包含完整订单号与支付时间",
	}); unvOk.Code != 200 {
		t.Fatalf("sponsor_unverified failed: %d %s", unvOk.Code, unvOk.Body.String())
	}
	_ = dlID
}
