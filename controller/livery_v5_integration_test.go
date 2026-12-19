package controller_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func makeTestJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatalf("encode test jpeg: %v", err)
	}
	return buf.Bytes()
}

func claimAndApprovePackID(t *testing.T, pool *pgxpool.Pool, r http.Handler, subID, modTok string) string {
	t.Helper()
	if rec := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+subID+"/claim", modTok, nil); rec.Code != 200 {
		t.Fatalf("claim submission %s failed: %d %s", subID, rec.Code, rec.Body.String())
	}
	return approveAndWaitPackID(t, pool, r, subID, modTok)
}

func TestLiveryV5LocksJpegWithdrawModFeedbackAndUpdateNotesPostgres(t *testing.T) {
	pool, r, cleanup := setupTestEnv(t)
	defer cleanup()
	ctx := context.Background()

	userAID, userATok := insertDriverUserWithSession(t, ctx, pool, "v5_driver_a")
	userBID, userBTok := insertDriverUserWithSession(t, ctx, pool, "v5_driver_b")
	_, userCTok := insertDriverUserWithSession(t, ctx, pool, "v5_driver_c")
	modID, modTok := insertDriverUserWithSession(t, ctx, pool, "v5_mod")
	grantModerator(t, ctx, pool, modID)
	_ = userAID
	_ = userBID

	sessA1 := uuid.NewString()
	sessB1 := uuid.NewString()
	sessC1 := uuid.NewString()

	// 1. Real livery mutual-exclusion lock: User A locks new real_regular 2026 era=1.
	acqA := doJSON(t, r, "POST", "/v1/liveries/locks/acquire", userATok, map[string]any{
		"session_id":     sessA1,
		"category":       "real_regular",
		"season_year":    2026,
		"era":            1,
		"for_new_upload": true,
	})
	if acqA.Code != 200 {
		t.Fatalf("User A acquire lock failed: %d %s", acqA.Code, acqA.Body.String())
	}

	// match-real reports is_locked=true for other callers.
	mrOther := doJSON(t, r, "GET", "/v1/liveries/match-real?category=real_regular&year=2026&era=1", userBTok, nil)
	if mrOther.Code != 200 || !stringsContains(mrOther.Body.String(), `"is_locked":true`) {
		t.Fatalf("match-real should report is_locked=true for other user: %d %s", mrOther.Code, mrOther.Body.String())
	}

	// User B cannot acquire lock or create draft for same classification while User A holds lock.
	if acqB := doJSON(t, r, "POST", "/v1/liveries/locks/acquire", userBTok, map[string]any{
		"session_id":     sessB1,
		"category":       "real_regular",
		"season_year":    2026,
		"era":            1,
		"for_new_upload": true,
	}); acqB.Code != 409 {
		t.Fatalf("User B acquire lock must conflict 409, got %d %s", acqB.Code, acqB.Body.String())
	}
	if draftBBlocked := doJSON(t, r, "POST", "/v1/liveries/submissions", userBTok, map[string]any{
		"session_id":  sessB1,
		"action_type": "create_pack",
		"category":    "real_regular",
		"season_year": 2026,
		"era":         1,
	}); draftBBlocked.Code != 409 {
		t.Fatalf("User B draft while A holds lock must return 409, got %d %s", draftBBlocked.Code, draftBBlocked.Body.String())
	}

	// User A exits without submitting -> releases lock immediately -> User B can enter and submit with JPEG!
	if relA := doJSON(t, r, "POST", "/v1/liveries/locks/release", userATok, map[string]any{
		"session_id": sessA1,
	}); relA.Code != 200 {
		t.Fatalf("User A release lock failed: %d %s", relA.Code, relA.Body.String())
	}
	mrReleased := doJSON(t, r, "GET", "/v1/liveries/match-real?category=real_regular&year=2026&era=1", userBTok, nil)
	if mrReleased.Code != 200 || !stringsContains(mrReleased.Body.String(), `"is_locked":false`) {
		t.Fatalf("match-real should report is_locked=false after release: %d %s", mrReleased.Code, mrReleased.Body.String())
	}

	// User B creates draft, uploads a 1:1 JPEG slot (#5), and submits.
	draftB := doJSON(t, r, "POST", "/v1/liveries/submissions", userBTok, map[string]any{
		"session_id":  sessB1,
		"action_type": "create_pack",
		"category":    "real_regular",
		"season_year": 2026,
		"era":         1,
		"description": "2026 首版现实涂装",
		"review_note": "首版备注",
	})
	if draftB.Code != 200 {
		t.Fatalf("User B create draft failed: %d %s", draftB.Code, draftB.Body.String())
	}
	var draftBOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(draftB.Body.Bytes(), &draftBOut)

	jpg1024 := makeTestJPEG(t, 1024, 1024, color.RGBA{R: 35, G: 110, B: 230, A: 255})
	upJPG := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+draftBOut.SubmissionID+"/files", userBTok, map[string]string{
		"era":            "1",
		"team_id":        "10",
		"slot_type":      "livery",
		"paint_metallic": "1",
		"finish_matte":   "0",
	}, "car_livery.jpg", jpg1024)
	if upJPG.Code != 200 {
		t.Fatalf("JPEG livery slot upload failed: %d %s", upJPG.Code, upJPG.Body.String())
	}

	subB := doJSON(t, r, "POST", "/v1/liveries/submissions/"+draftBOut.SubmissionID+"/submit", userBTok, map[string]any{
		"session_id": sessB1,
	})
	if subB.Code != 200 {
		t.Fatalf("User B submit failed: %d %s", subB.Code, subB.Body.String())
	}

	// While User B's new submission is pending, User C cannot acquire lock for same classification.
	if acqC := doJSON(t, r, "POST", "/v1/liveries/locks/acquire", userCTok, map[string]any{
		"session_id":     sessC1,
		"category":       "real_regular",
		"season_year":    2026,
		"era":            1,
		"for_new_upload": true,
	}); acqC.Code != 409 {
		t.Fatalf("User C lock acquire while pending submission exists must return 409, got %d %s", acqC.Code, acqC.Body.String())
	}

	// Moderator approves User B's real pack.
	realPackID := claimAndApprovePackID(t, pool, r, draftBOut.SubmissionID, modTok)

	// 2. Single other contributor on non-original pack: mod direct feedback-author works + appears in sent_items without duplication (#1 & #3)!
	modFb := doJSON(t, r, "POST", "/v1/liveries/mod/packs/"+realPackID+"/feedback-author", modTok, map[string]any{
		"content": "头盔细节建议下次补充",
	})
	if modFb.Code != 200 {
		t.Fatalf("mod direct feedback on sole-contributor non-original pack failed: %d %s", modFb.Code, modFb.Body.String())
	}
	var modFbOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(modFb.Body.Bytes(), &modFbOut)

	// Check moderator's "提交的反馈" before author replies: handle_note must be empty, source must be moderator.
	modMine1 := doJSON(t, r, "GET", "/v1/liveries/my/feedbacks", modTok, nil)
	if modMine1.Code != 200 {
		t.Fatalf("GET feedbacks/mine failed: %d %s", modMine1.Code, modMine1.Body.String())
	}
	var mineResp1 struct {
		SentItems []struct {
			ID          string `json:"id"`
			Source      string `json:"source"`
			Content     string `json:"content"`
			HandleNote  string `json:"handle_note"`
			AuthorReply string `json:"author_reply"`
		} `json:"sent_items"`
	}
	_ = json.Unmarshal(modMine1.Body.Bytes(), &mineResp1)
	foundModSent := false
	for _, it := range mineResp1.SentItems {
		if it.ID == modFbOut.ID {
			foundModSent = true
			if it.Source != "moderator" || it.HandleNote != "" || it.Content != "头盔细节建议下次补充" {
				t.Fatalf("unexpected moderator sent item before reply: %+v", it)
			}
		}
	}
	if !foundModSent {
		t.Fatalf("moderator direct feedback missing from sent_items: %s", modMine1.Body.String())
	}

	// Author B replies -> Moderator sees author_reply in sent_items!
	if authReply := doJSON(t, r, "POST", "/v1/liveries/author/feedbacks/"+modFbOut.ID+"/handle", userBTok, map[string]any{
		"status":       "author_resolved",
		"author_reply": "收到，我下个版本把头盔加上",
	}); authReply.Code != 200 {
		t.Fatalf("author reply failed: %d %s", authReply.Code, authReply.Body.String())
	}
	modMine2 := doJSON(t, r, "GET", "/v1/liveries/my/feedbacks", modTok, nil)
	if !stringsContains(modMine2.Body.String(), "收到，我下个版本把头盔加上") {
		t.Fatalf("moderator sent_items missing author_reply: %s", modMine2.Body.String())
	}

	// 3. Download count (#4) + Update request saving last_update_note (#12) + CheckUpdates update_note.
	dlBefore1 := doJSON(t, r, "POST", "/v1/liveries/packs/"+realPackID+"/download", userATok, nil)
	dlBefore2 := doJSON(t, r, "POST", "/v1/liveries/packs/"+realPackID+"/download", userATok, nil)
	if dlBefore1.Code != 200 || dlBefore2.Code != 200 {
		t.Fatalf("initial downloads failed: %d / %d", dlBefore1.Code, dlBefore2.Code)
	}
	if !stringsContains(dlBefore2.Body.String(), `"download_count":2`) {
		t.Fatalf("repeat download should increment download_count to 2: %s", dlBefore2.Body.String())
	}

	// User C edits existing realPackID (lock holds pack:<id>) -> User A blocked until User C submits & mod approves.
	sessC2 := uuid.NewString()
	sessA2 := uuid.NewString()
	updC := doJSON(t, r, "POST", "/v1/liveries/submissions", userCTok, map[string]any{
		"session_id":     sessC2,
		"action_type":    "merge_pack",
		"target_pack_id": realPackID,
		"category":       "real_regular",
		"season_year":    2026,
		"era":            1,
		"review_note":    "补全1号车手头盔贴图",
	})
	if updC.Code != 200 {
		t.Fatalf("User C update draft failed: %d %s", updC.Code, updC.Body.String())
	}
	var updCOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(updC.Body.Bytes(), &updCOut)

	if acqAWhileC := doJSON(t, r, "POST", "/v1/liveries/locks/acquire", userATok, map[string]any{
		"session_id":     sessA2,
		"target_pack_id": realPackID,
		"category":       "real_regular",
		"season_year":    2026,
		"era":            1,
	}); acqAWhileC.Code != 409 {
		t.Fatalf("User A must get 409 while User C edits existing pack, got %d %s", acqAWhileC.Code, acqAWhileC.Body.String())
	}

	upHelmet := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+updCOut.SubmissionID+"/files", userCTok, map[string]string{
		"era":       "1",
		"team_id":   "10",
		"slot_type": "helmet_1",
		"driver_id": "george-russell",
	}, "helmet.jpg", jpg1024)
	if upHelmet.Code != 200 {
		t.Fatalf("upload helmet.jpg failed: %d %s", upHelmet.Code, upHelmet.Body.String())
	}
	if subC := doJSON(t, r, "POST", "/v1/liveries/submissions/"+updCOut.SubmissionID+"/submit", userCTok, map[string]any{
		"session_id": sessC2,
	}); subC.Code != 200 {
		t.Fatalf("User C submit update failed: %d %s", subC.Code, subC.Body.String())
	}
	claimAndApprovePackID(t, pool, r, updCOut.SubmissionID, modTok)

	// Detail and check-updates both carry last_update_note / update_note!
	detailAfter := doJSON(t, r, "GET", "/v1/liveries/packs/"+realPackID, userATok, nil)
	if detailAfter.Code != 200 || !stringsContains(detailAfter.Body.String(), "补全1号车手头盔贴图") {
		t.Fatalf("pack detail missing last_update_note: %d %s", detailAfter.Code, detailAfter.Body.String())
	}
	chkUpd := doJSON(t, r, "POST", "/v1/liveries/downloads/check-updates", userATok, map[string]any{
		"pack_ids": []string{realPackID},
	})
	if chkUpd.Code != 200 || !stringsContains(chkUpd.Body.String(), `"update_note":"补全1号车手头盔贴图"`) {
		t.Fatalf("check-updates missing update_note: %d %s", chkUpd.Code, chkUpd.Body.String())
	}

	// Updating download counts as download_count = 3.
	dlUpdate := doJSON(t, r, "POST", "/v1/liveries/packs/"+realPackID+"/download", userATok, nil)
	if dlUpdate.Code != 200 || !stringsContains(dlUpdate.Body.String(), `"download_count":3`) {
		t.Fatalf("update sync should increment download_count to 3: %d %s", dlUpdate.Code, dlUpdate.Body.String())
	}

	// 4. Fictional title mutual-exclusion lock (#2) + Original withdraw-only ruling (#3)!
	sessA3 := uuid.NewString()
	sessB3 := uuid.NewString()
	origDraftA := doJSON(t, r, "POST", "/v1/liveries/submissions", userATok, map[string]any{
		"session_id":  sessA3,
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"era":         1,
		"title":       "  Apex   Blue  ",
		"is_original": true,
		"review_note": "原创测试",
	})
	if origDraftA.Code != 200 {
		t.Fatalf("original draft failed: %d %s", origDraftA.Code, origDraftA.Body.String())
	}
	var origDraftAOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(origDraftA.Body.Bytes(), &origDraftAOut)

	// Normalized duplicate fictional title while editing must conflict 409!
	if acqDupTitle := doJSON(t, r, "POST", "/v1/liveries/locks/acquire", userBTok, map[string]any{
		"session_id":     sessB3,
		"category":       "fictional",
		"title":          "apex blue",
		"for_new_upload": true,
	}); acqDupTitle.Code != 409 {
		t.Fatalf("normalized duplicate fictional title lock should conflict 409, got %d %s", acqDupTitle.Code, acqDupTitle.Body.String())
	}

	// Upload livery + proof and approve User A's original pack.
	png1024 := makeTestPNG(t, 1024, 1024, color.RGBA{R: 10, G: 80, B: 200, A: 255})
	if upL := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+origDraftAOut.SubmissionID+"/files", userATok, map[string]string{
		"era": "1", "team_id": "11", "slot_type": "livery",
	}, "apex.png", png1024); upL.Code != 200 {
		t.Fatalf("upload apex.png failed: %d %s", upL.Code, upL.Body.String())
	}
	if upProof := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+origDraftAOut.SubmissionID+"/proofs", userATok, nil, "proof.png", png1024); upProof.Code != 200 {
		t.Fatalf("upload proof failed: %d %s", upProof.Code, upProof.Body.String())
	}
	if subOrig := doJSON(t, r, "POST", "/v1/liveries/submissions/"+origDraftAOut.SubmissionID+"/submit", userATok, map[string]any{
		"session_id": sessA3,
	}); subOrig.Code != 200 {
		t.Fatalf("submit original failed: %d %s", subOrig.Code, subOrig.Body.String())
	}
	origPackID := claimAndApprovePackID(t, pool, r, origDraftAOut.SubmissionID, modTok)

	// Ruling with empty reason must fail 400!
	if badRuling := doJSON(t, r, "POST", "/v1/liveries/mod/packs/"+origPackID+"/ruling", modTok, map[string]any{
		"action": "withdraw",
		"reason": "   ",
	}); badRuling.Code != 400 {
		t.Fatalf("ruling withdraw with empty reason must return 400, got %d %s", badRuling.Code, badRuling.Body.String())
	}

	// Withdraw-only ruling on original pack: removes pack cleanly and makes it editable mod_removed in User A's submissions!
	if withdrawOrig := doJSON(t, r, "POST", "/v1/liveries/mod/packs/"+origPackID+"/ruling", modTok, map[string]any{
		"action": "withdraw",
		"reason": "贴图尺寸需调整后重交",
	}); withdrawOrig.Code != 200 {
		t.Fatalf("original withdraw ruling failed: %d %s", withdrawOrig.Code, withdrawOrig.Body.String())
	}
	if chkRemoved := doJSON(t, r, "GET", "/v1/liveries/packs/"+origPackID, userATok, nil); chkRemoved.Code != 404 {
		t.Fatalf("withdrawn original pack should return 404 on market detail, got %d", chkRemoved.Code)
	}

	mySubs := doJSON(t, r, "GET", "/v1/liveries/my/submissions", userATok, nil)
	if mySubs.Code != 200 ||
		!stringsContains(mySubs.Body.String(), `"status":"mod_removed"`) ||
		!stringsContains(mySubs.Body.String(), `"skip_proof_requirement":true`) ||
		!stringsContains(mySubs.Body.String(), `"review_reason":"贴图尺寸需调整后重交"`) {
		t.Fatalf("expected editable mod_removed submission with reason and skip_proof_requirement=true, got %d %s", mySubs.Code, mySubs.Body.String())
	}

	// Author resubmits the mod_removed original pack directly without re-uploading proof screenshots!
	sessA4 := uuid.NewString()
	if updRe := doJSON(t, r, "POST", "/v1/liveries/submissions", userATok, map[string]any{
		"session_id":  sessA4,
		"submission_id": origDraftAOut.SubmissionID,
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"era":         1,
		"title":       "Apex Blue",
		"is_original": true,
		"review_note": "已按审核建议重提交",
	}); updRe.Code != 200 {
		t.Fatalf("re-edit mod_removed submission failed: %d %s", updRe.Code, updRe.Body.String())
	}
	if subRe := doJSON(t, r, "POST", "/v1/liveries/submissions/"+origDraftAOut.SubmissionID+"/submit", userATok, map[string]any{
		"session_id": sessA4,
	}); subRe.Code != 200 {
		t.Fatalf("resubmit mod_removed original without proofs failed: %d %s", subRe.Code, subRe.Body.String())
	}
	reapprovedPackID := claimAndApprovePackID(t, pool, r, origDraftAOut.SubmissionID, modTok)
	if reapprovedPackID == "" {
		t.Fatal("reapproved original pack ID is empty")
	}

	// 5. Real livery dual-era title suffix sync:
	// First publish 2025 Ground Effect (era=0) -> title is "2025 常规涂装" (no suffix).
	sessGE := uuid.NewString()
	draftGE := doJSON(t, r, "POST", "/v1/liveries/submissions", userATok, map[string]any{
		"session_id":  sessGE,
		"action_type": "create_pack",
		"category":    "real_regular",
		"season_year": 2025,
		"era":         0,
		"review_note": "2025 地效首版",
	})
	if draftGE.Code != 200 {
		t.Fatalf("create 2025 GE draft failed: %d %s", draftGE.Code, draftGE.Body.String())
	}
	var draftGEOut struct {
		SubmissionID string `json:"submission_id"`
		Meta         struct {
			Title string `json:"title"`
		} `json:"meta"`
	}
	_ = json.Unmarshal(draftGE.Body.Bytes(), &draftGEOut)
	if draftGEOut.Meta.Title != "2025 常规涂装" {
		t.Fatalf("single-era 2025 GE expected plain title, got %q", draftGEOut.Meta.Title)
	}
	if upGE := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+draftGEOut.SubmissionID+"/files", userATok, map[string]string{
		"era": "0", "team_id": "1", "slot_type": "livery", "display_team_id": "ferrari",
	}, "ge.png", png1024); upGE.Code != 200 {
		t.Fatalf("upload 2025 GE slot failed: %d %s", upGE.Code, upGE.Body.String())
	}
	if subGE := doJSON(t, r, "POST", "/v1/liveries/submissions/"+draftGEOut.SubmissionID+"/submit", userATok, map[string]any{
		"session_id": sessGE,
	}); subGE.Code != 200 {
		t.Fatalf("submit 2025 GE failed: %d %s", subGE.Code, subGE.Body.String())
	}
	packGEID := claimAndApprovePackID(t, pool, r, draftGEOut.SubmissionID, modTok)

	// Query match-real for 2025 Active Aero (era=1) -> opposite_era_exists=true, expected_title="2025 常规涂装（空力）".
	mrAA := doJSON(t, r, "GET", "/v1/liveries/match-real?category=real_regular&year=2025&era=1", userBTok, nil)
	if mrAA.Code != 200 ||
		!stringsContains(mrAA.Body.String(), `"opposite_era_exists":true`) ||
		!stringsContains(mrAA.Body.String(), `"expected_title":"2025 常规涂装（空力）"`) {
		t.Fatalf("match-real for opposite AA should show suffix preview: %d %s", mrAA.Code, mrAA.Body.String())
	}

	// Publish 2025 Active Aero (era=1) -> BOTH market packs automatically have （地效） / （空力） suffixes!
	sessAA := uuid.NewString()
	draftAA := doJSON(t, r, "POST", "/v1/liveries/submissions", userBTok, map[string]any{
		"session_id":  sessAA,
		"action_type": "create_pack",
		"category":    "real_regular",
		"season_year": 2025,
		"era":         1,
		"review_note": "2025 空力补充",
	})
	if draftAA.Code != 200 || !stringsContains(draftAA.Body.String(), "2025 常规涂装（空力）") {
		t.Fatalf("draft for 2025 AA should include （空力） suffix: %d %s", draftAA.Code, draftAA.Body.String())
	}
	var draftAAOut struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(draftAA.Body.Bytes(), &draftAAOut)
	if upAA := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+draftAAOut.SubmissionID+"/files", userBTok, map[string]string{
		"era": "1", "team_id": "10", "slot_type": "livery", "display_team_id": "mercedes",
	}, "aa.png", png1024); upAA.Code != 200 {
		t.Fatalf("upload 2025 AA slot failed: %d %s", upAA.Code, upAA.Body.String())
	}
	if subAA := doJSON(t, r, "POST", "/v1/liveries/submissions/"+draftAAOut.SubmissionID+"/submit", userBTok, map[string]any{
		"session_id": sessAA,
	}); subAA.Code != 200 {
		t.Fatalf("submit 2025 AA failed: %d %s", subAA.Code, subAA.Body.String())
	}
	packAAID := claimAndApprovePackID(t, pool, r, draftAAOut.SubmissionID, modTok)

	detailGE := doJSON(t, r, "GET", "/v1/liveries/packs/"+packGEID, userATok, nil)
	if detailGE.Code != 200 || !stringsContains(detailGE.Body.String(), `"title":"2025 常规涂装（地效）"`) {
		t.Fatalf("existing GE pack title must auto-sync to （地效）: %d %s", detailGE.Code, detailGE.Body.String())
	}
	detailAA := doJSON(t, r, "GET", "/v1/liveries/packs/"+packAAID, userBTok, nil)
	if detailAA.Code != 200 || !stringsContains(detailAA.Body.String(), `"title":"2025 常规涂装（空力）"`) {
		t.Fatalf("new AA pack title must have （空力）: %d %s", detailAA.Code, detailAA.Body.String())
	}

	// Withdraw AA pack -> GE pack returns cleanly to plain "2025 常规涂装" without suffix.
	if wdAA := doJSON(t, r, "POST", "/v1/liveries/mod/packs/"+packAAID+"/ruling", modTok, map[string]any{
		"action": "withdraw",
		"reason": "撤回空力测试后缀回退",
	}); wdAA.Code != 200 {
		t.Fatalf("withdraw AA pack failed: %d %s", wdAA.Code, wdAA.Body.String())
	}
	detailGEAfter := doJSON(t, r, "GET", "/v1/liveries/packs/"+packGEID, userATok, nil)
	if detailGEAfter.Code != 200 || !stringsContains(detailGEAfter.Body.String(), `"title":"2025 常规涂装"`) {
		t.Fatalf("existing GE pack title should strip suffix when opposite era removed: %d %s", detailGEAfter.Code, detailGEAfter.Body.String())
	}
}
