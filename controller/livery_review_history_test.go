package controller_test

import (
	"context"
	"encoding/json"
	"image/color"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestLiveryReviewHistorySurvivesWithdrawAndResubmitPostgres(t *testing.T) {
	pool, r, cleanup := setupTestEnv(t)
	defer cleanup()
	ctx := context.Background()

	_, authorTok := insertDriverUserWithSession(t, ctx, pool, "hist_author")
	modID, modTok := insertDriverUserWithSession(t, ctx, pool, "hist_mod")
	grantModerator(t, ctx, pool, modID)

	pngV1 := makeTestPNG(t, 256, 256, color.RGBA{R: 220, G: 40, B: 40, A: 255})
	pngV2 := makeTestPNG(t, 256, 256, color.RGBA{R: 40, G: 180, B: 60, A: 255})
	pngV3 := makeTestPNG(t, 256, 256, color.RGBA{R: 40, G: 90, B: 230, A: 255})

	type histSlot struct {
		SlotKey    string `json:"slot_key"`
		PreviewURL string `json:"preview_url"`
	}
	type histItem struct {
		ID               string     `json:"id"`
		Status           string     `json:"status"`
		ReviewedUsername string     `json:"reviewed_username"`
		ReviewReason     string     `json:"review_reason"`
		IsHistory        bool       `json:"is_history"`
		Slots            []histSlot `json:"slots"`
	}
	type histResp struct {
		Total int64      `json:"total"`
		Items []histItem `json:"items"`
	}

	fetchHistory := func() histResp {
		t.Helper()
		rec := doJSON(t, r, "GET", "/v1/liveries/mod/submissions?scope=history&limit=50&offset=0", modTok, nil)
		if rec.Code != 200 {
			t.Fatalf("fetch mod history failed: %d %s", rec.Code, rec.Body.String())
		}
		var out histResp
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode mod history failed: %v", err)
		}
		return out
	}

	// ── Case 1: Reject -> author withdraws (status=withdrawn) ──
	// Rejected record MUST remain in moderator history with working detail & preview image.
	sess1 := uuid.NewString()
	draft1 := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"session_id":  sess1,
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"era":         1,
		"title":       "待撤回打回测试涂装",
		"is_original": false,
	})
	if draft1.Code != 200 {
		t.Fatalf("create draft1 failed: %d %s", draft1.Code, draft1.Body.String())
	}
	var d1 struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(draft1.Body.Bytes(), &d1)

	if up1 := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+d1.SubmissionID+"/files", authorTok, map[string]string{
		"era":       "1",
		"team_id":   "11",
		"slot_type": "livery",
	}, "car.png", pngV1); up1.Code != 200 {
		t.Fatalf("upload draft1 file failed: %d %s", up1.Code, up1.Body.String())
	}
	if sub1 := doJSON(t, r, "POST", "/v1/liveries/submissions/"+d1.SubmissionID+"/submit", authorTok, map[string]any{
		"session_id": sess1,
	}); sub1.Code != 200 {
		t.Fatalf("submit draft1 failed: %d %s", sub1.Code, sub1.Body.String())
	}
	if cl1 := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d1.SubmissionID+"/claim", modTok, nil); cl1.Code != 200 {
		t.Fatalf("claim draft1 failed: %d %s", cl1.Code, cl1.Body.String())
	}
	if rej1 := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d1.SubmissionID+"/decide", modTok, map[string]any{
		"decision": "reject_editable",
		"reason":   "端板贴图错误，请修正",
	}); rej1.Code != 200 {
		t.Fatalf("reject draft1 failed: %d %s", rej1.Code, rej1.Body.String())
	}

	hAfterRej1 := fetchHistory()
	if hAfterRej1.Total != 1 || len(hAfterRej1.Items) != 1 {
		t.Fatalf("expected exactly 1 history item after reject (no duplicate), got total=%d len=%d", hAfterRej1.Total, len(hAfterRej1.Items))
	}
	if hAfterRej1.Items[0].Status != "rejected_editable" || hAfterRej1.Items[0].ReviewReason != "端板贴图错误，请修正" {
		t.Fatalf("unexpected history item after reject: %+v", hAfterRej1.Items[0])
	}
	if len(hAfterRej1.Items[0].Slots) != 1 || hAfterRej1.Items[0].Slots[0].PreviewURL == "" {
		t.Fatalf("expected 1 slot preview URL on rejected event, got %+v", hAfterRej1.Items[0].Slots)
	}
	rej1EventID := hAfterRej1.Items[0].ID
	rej1PrevURL := hAfterRej1.Items[0].Slots[0].PreviewURL

	// Author withdraws the rejected submission -> status becomes 'withdrawn' & staging cleared.
	if wd1 := doJSON(t, r, "DELETE", "/v1/liveries/submissions/"+d1.SubmissionID, authorTok, nil); wd1.Code != 204 {
		t.Fatalf("withdraw draft1 failed: %d %s", wd1.Code, wd1.Body.String())
	}

	// History MUST still contain the rejected record, detail 200, preview 200!
	hAfterWithdraw := fetchHistory()
	if hAfterWithdraw.Total != 1 || len(hAfterWithdraw.Items) != 1 {
		t.Fatalf("rejected record disappeared after author withdraw! total=%d len=%d", hAfterWithdraw.Total, len(hAfterWithdraw.Items))
	}
	if hAfterWithdraw.Items[0].ID != rej1EventID || hAfterWithdraw.Items[0].Status != "rejected_editable" {
		t.Fatalf("unexpected item after withdraw: %+v", hAfterWithdraw.Items[0])
	}
	det1 := doJSON(t, r, "GET", "/v1/liveries/mod/submissions/"+rej1EventID, modTok, nil)
	if det1.Code != 200 || !stringsContains(det1.Body.String(), `"review_reason":"端板贴图错误，请修正"`) || !stringsContains(det1.Body.String(), `"is_history":true`) {
		t.Fatalf("rejected event detail after withdraw failed: %d %s", det1.Code, det1.Body.String())
	}
	reqPrev1 := httptest.NewRequest(http.MethodGet, rej1PrevURL, nil)
	reqPrev1.Header.Set("Authorization", "Bearer "+modTok)
	recPrev1 := httptest.NewRecorder()
	r.ServeHTTP(recPrev1, reqPrev1)
	if recPrev1.Code != 200 || recPrev1.Body.Len() == 0 {
		t.Fatalf("rejected event preview after withdraw should stay 200, got %d len=%d", recPrev1.Code, recPrev1.Body.Len())
	}

	// ── Case 2: Reject #1 -> edit & resubmit -> Reject #2 -> edit & resubmit -> Approve ──
	// All 3 moderation decisions (2 rejected + 1 approved) MUST stay in history with distinct IDs.
	sess2 := uuid.NewString()
	draft2 := doJSON(t, r, "POST", "/v1/liveries/submissions", authorTok, map[string]any{
		"session_id":  sess2,
		"action_type": "create_pack",
		"category":    "fictional",
		"pack_kind":   "single",
		"era":         1,
		"title":       "反复打回最终通过测试涂装",
		"is_original": false,
	})
	if draft2.Code != 200 {
		t.Fatalf("create draft2 failed: %d %s", draft2.Code, draft2.Body.String())
	}
	var d2 struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(draft2.Body.Bytes(), &d2)

	if up2a := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+d2.SubmissionID+"/files", authorTok, map[string]string{
		"era":       "1",
		"team_id":   "12",
		"slot_type": "livery",
	}, "car_v1.png", pngV1); up2a.Code != 200 {
		t.Fatalf("upload draft2 v1 failed: %d %s", up2a.Code, up2a.Body.String())
	}
	if sub2a := doJSON(t, r, "POST", "/v1/liveries/submissions/"+d2.SubmissionID+"/submit", authorTok, map[string]any{
		"session_id": sess2,
	}); sub2a.Code != 200 {
		t.Fatalf("submit draft2 v1 failed: %d %s", sub2a.Code, sub2a.Body.String())
	}
	if cl2a := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d2.SubmissionID+"/claim", modTok, nil); cl2a.Code != 200 {
		t.Fatalf("claim draft2 v1 failed: %d %s", cl2a.Code, cl2a.Body.String())
	}
	if rej2a := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d2.SubmissionID+"/decide", modTok, map[string]any{
		"decision": "reject_editable",
		"reason":   "第一次打回：颜色不对",
	}); rej2a.Code != 200 {
		t.Fatalf("reject draft2 v1 failed: %d %s", rej2a.Code, rej2a.Body.String())
	}

	// Author replaces file and resubmits -> rejected a 2nd time!
	if up2b := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+d2.SubmissionID+"/files", authorTok, map[string]string{
		"era":       "1",
		"team_id":   "12",
		"slot_type": "livery",
	}, "car_v2.png", pngV2); up2b.Code != 200 {
		t.Fatalf("upload draft2 v2 failed: %d %s", up2b.Code, up2b.Body.String())
	}
	if sub2b := doJSON(t, r, "POST", "/v1/liveries/submissions/"+d2.SubmissionID+"/submit", authorTok, map[string]any{
		"session_id": uuid.NewString(),
	}); sub2b.Code != 200 {
		t.Fatalf("submit draft2 v2 failed: %d %s", sub2b.Code, sub2b.Body.String())
	}
	if cl2b := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d2.SubmissionID+"/claim", modTok, nil); cl2b.Code != 200 {
		t.Fatalf("claim draft2 v2 failed: %d %s", cl2b.Code, cl2b.Body.String())
	}
	if rej2b := doJSON(t, r, "POST", "/v1/liveries/mod/submissions/"+d2.SubmissionID+"/decide", modTok, map[string]any{
		"decision": "reject_editable",
		"reason":   "第二次打回：赞助商贴歪了",
	}); rej2b.Code != 200 {
		t.Fatalf("reject draft2 v2 failed: %d %s", rej2b.Code, rej2b.Body.String())
	}

	// Author replaces file a 3rd time, resubmits, and moderator approves!
	if up2c := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+d2.SubmissionID+"/files", authorTok, map[string]string{
		"era":       "1",
		"team_id":   "12",
		"slot_type": "livery",
	}, "car_v3.png", pngV3); up2c.Code != 200 {
		t.Fatalf("upload draft2 v3 failed: %d %s", up2c.Code, up2c.Body.String())
	}
	if sub2c := doJSON(t, r, "POST", "/v1/liveries/submissions/"+d2.SubmissionID+"/submit", authorTok, map[string]any{
		"session_id": uuid.NewString(),
	}); sub2c.Code != 200 {
		t.Fatalf("submit draft2 v3 failed: %d %s", sub2c.Code, sub2c.Body.String())
	}
	packID := claimAndApprovePackID(t, pool, r, d2.SubmissionID, modTok)
	if packID == "" {
		t.Fatal("expected non-empty approved pack ID")
	}

	hFinal := fetchHistory()
	// Expected total = 4: 1 withdrawn-rejected (Case 1) + 2 rejected + 1 approved (Case 2)
	if hFinal.Total != 4 || len(hFinal.Items) != 4 {
		t.Fatalf("expected 4 history entries (3 rejected + 1 approved), got total=%d len=%d items=%+v", hFinal.Total, len(hFinal.Items), hFinal.Items)
	}
	seenIDs := map[string]bool{}
	seenReasons := map[string]bool{}
	approvedCnt := 0
	rejectedCnt := 0
	for _, it := range hFinal.Items {
		if seenIDs[it.ID] {
			t.Fatalf("duplicate history ID %s", it.ID)
		}
		seenIDs[it.ID] = true
		if it.Status == "approved" {
			approvedCnt++
		}
		if it.Status == "rejected_editable" {
			rejectedCnt++
			seenReasons[it.ReviewReason] = true
			// Verify each rejected event detail & preview stays accessible after resubmits & approval.
			det := doJSON(t, r, "GET", "/v1/liveries/mod/submissions/"+it.ID, modTok, nil)
			if det.Code != 200 {
				t.Fatalf("detail for rejected event %s (%s) failed: %d %s", it.ID, it.ReviewReason, det.Code, det.Body.String())
			}
			if len(it.Slots) > 0 && it.Slots[0].PreviewURL != "" {
				reqP := httptest.NewRequest(http.MethodGet, it.Slots[0].PreviewURL, nil)
				reqP.Header.Set("Authorization", "Bearer "+modTok)
				recP := httptest.NewRecorder()
				r.ServeHTTP(recP, reqP)
				if recP.Code != 200 || recP.Body.Len() == 0 {
					t.Fatalf("preview for rejected event %s (%s) failed: %d", it.ID, it.ReviewReason, recP.Code)
				}
			}
		}
	}
	if approvedCnt != 1 || rejectedCnt != 3 {
		t.Fatalf("expected 1 approved and 3 rejected_editable, got approved=%d rejected=%d", approvedCnt, rejectedCnt)
	}
	for _, want := range []string{"端板贴图错误，请修正", "第一次打回：颜色不对", "第二次打回：赞助商贴歪了"} {
		if !seenReasons[want] {
			t.Fatalf("missing expected rejection reason %q in history: %+v", want, seenReasons)
		}
	}
}
