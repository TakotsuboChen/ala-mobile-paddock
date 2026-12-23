package controller_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image/color"
	"testing"

	"github.com/google/uuid"
)

func TestLiverySwapHelmetsStagedInheritedAndSinglePostgres(t *testing.T) {
	pool, r, cleanup := setupTestEnv(t)
	defer cleanup()
	ctx := context.Background()

	_, userTok := insertDriverUserWithSession(t, ctx, pool, "swap_driver")
	modID, modTok := insertDriverUserWithSession(t, ctx, pool, "swap_mod")
	grantModerator(t, ctx, pool, modID)

	sess1 := uuid.NewString()
	draft1 := doJSON(t, r, "POST", "/v1/liveries/submissions", userTok, map[string]any{
		"session_id":  sess1,
		"action_type": "create_pack",
		"category":    "real_regular",
		"season_year": 2026,
		"era":         1,
		"description": "测试头盔互换",
		"review_note": "初版",
	})
	if draft1.Code != 200 {
		t.Fatalf("create draft1 failed: %d %s", draft1.Code, draft1.Body.String())
	}
	var draft1Out struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(draft1.Body.Bytes(), &draft1Out)
	sub1 := draft1Out.SubmissionID

	// Reject non-helmet swap (livery <-> suit).
	badSwap := doJSON(t, r, "POST", "/v1/liveries/submissions/"+sub1+"/files/swap", userTok, map[string]any{
		"era":     1,
		"team_id": 10,
		"slot_a":  "livery",
		"slot_b":  "suit",
	})
	if badSwap.Code != 400 {
		t.Fatalf("expected 400 for non-helmet swap, got %d %s", badSwap.Code, badSwap.Body.String())
	}

	// Upload helmet_1 (red) with driver_a, leave helmet_2 empty.
	redH := makeTestJPEG(t, 1024, 1024, color.RGBA{R: 220, G: 30, B: 30, A: 255})
	blueH := makeTestJPEG(t, 1024, 1024, color.RGBA{R: 30, G: 80, B: 230, A: 255})

	up1 := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+sub1+"/files", userTok, map[string]string{
		"era":       "1",
		"team_id":   "10",
		"slot_type": "helmet_1",
		"driver_id": "george-russell",
	}, "h1.jpg", redH)
	if up1.Code != 200 {
		t.Fatalf("upload helmet_1 failed: %d %s", up1.Code, up1.Body.String())
	}
	var up1Out struct {
		PreviewURL string `json:"preview_url"`
	}
	_ = json.Unmarshal(up1.Body.Bytes(), &up1Out)
	prevRedOrig := doJSON(t, r, "GET", up1Out.PreviewURL, userTok, nil)
	if prevRedOrig.Code != 200 || len(prevRedOrig.Body.Bytes()) == 0 {
		t.Fatalf("fetch original helmet_1 preview failed: %d", prevRedOrig.Code)
	}

	// 1. Single-sided swap: helmet_1 -> helmet_2, helmet_1 becomes empty.
	swapSingle := doJSON(t, r, "POST", "/v1/liveries/submissions/"+sub1+"/files/swap", userTok, map[string]any{
		"era":     1,
		"team_id": 10,
		"slot_a":  "helmet_1",
		"slot_b":  "helmet_2",
	})
	if swapSingle.Code != 200 {
		t.Fatalf("single-sided swap failed: %d %s", swapSingle.Code, swapSingle.Body.String())
	}
	var swapSingleOut struct {
		SlotA *struct {
			SlotKey    string `json:"slot_key"`
			SlotType   string `json:"slot_type"`
			DriverID   string `json:"driver_id"`
			PreviewURL string `json:"preview_url"`
		} `json:"slot_a"`
		SlotB *struct {
			SlotKey    string `json:"slot_key"`
			SlotType   string `json:"slot_type"`
			DriverID   string `json:"driver_id"`
			PreviewURL string `json:"preview_url"`
		} `json:"slot_b"`
	}
	_ = json.Unmarshal(swapSingle.Body.Bytes(), &swapSingleOut)
	if swapSingleOut.SlotA != nil {
		t.Fatalf("expected slot_a to be nil after single-sided swap, got %+v", swapSingleOut.SlotA)
	}
	if swapSingleOut.SlotB == nil || swapSingleOut.SlotB.SlotType != "helmet_2" || swapSingleOut.SlotB.DriverID != "george-russell" {
		t.Fatalf("unexpected slot_b after single-sided swap: %+v", swapSingleOut.SlotB)
	}
	prevMoved := doJSON(t, r, "GET", swapSingleOut.SlotB.PreviewURL, userTok, nil)
	if prevMoved.Code != 200 || !bytes.Equal(prevMoved.Body.Bytes(), prevRedOrig.Body.Bytes()) {
		t.Fatalf("moved preview mismatch: code=%d len=%d vs %d", prevMoved.Code, prevMoved.Body.Len(), prevRedOrig.Body.Len())
	}

	// 2. Upload blue helmet into helmet_1, then swap both staged slots.
	up2 := doMultipartLiveryFile(t, r, "/v1/liveries/submissions/"+sub1+"/files", userTok, map[string]string{
		"era":       "1",
		"team_id":   "10",
		"slot_type": "helmet_1",
		"driver_id": "kimi-antonelli",
	}, "h1_blue.jpg", blueH)
	if up2.Code != 200 {
		t.Fatalf("upload blue helmet_1 failed: %d %s", up2.Code, up2.Body.String())
	}
	var up2Out struct {
		PreviewURL string `json:"preview_url"`
	}
	_ = json.Unmarshal(up2.Body.Bytes(), &up2Out)
	prevBlueOrig := doJSON(t, r, "GET", up2Out.PreviewURL, userTok, nil)
	if prevBlueOrig.Code != 200 || bytes.Equal(prevBlueOrig.Body.Bytes(), prevRedOrig.Body.Bytes()) {
		t.Fatalf("blue preview invalid or equal to red: code=%d", prevBlueOrig.Code)
	}

	swapBoth := doJSON(t, r, "POST", "/v1/liveries/submissions/"+sub1+"/files/swap", userTok, map[string]any{
		"era":     1,
		"team_id": 10,
		"slot_a":  "helmet_1",
		"slot_b":  "helmet_2",
	})
	if swapBoth.Code != 200 {
		t.Fatalf("both-staged swap failed: %d %s", swapBoth.Code, swapBoth.Body.String())
	}
	var swapBothOut struct {
		SlotA *struct {
			SlotKey    string `json:"slot_key"`
			DriverID   string `json:"driver_id"`
			PreviewURL string `json:"preview_url"`
		} `json:"slot_a"`
		SlotB *struct {
			SlotKey    string `json:"slot_key"`
			DriverID   string `json:"driver_id"`
			PreviewURL string `json:"preview_url"`
		} `json:"slot_b"`
	}
	_ = json.Unmarshal(swapBoth.Body.Bytes(), &swapBothOut)
	if swapBothOut.SlotA == nil || swapBothOut.SlotB == nil ||
		swapBothOut.SlotA.DriverID != "george-russell" || swapBothOut.SlotB.DriverID != "kimi-antonelli" {
		t.Fatalf("unexpected drivers after both-staged swap: A=%+v B=%+v", swapBothOut.SlotA, swapBothOut.SlotB)
	}
	// Verify preview bytes actually swapped too.
	pA := doJSON(t, r, "GET", swapBothOut.SlotA.PreviewURL, userTok, nil)
	pB := doJSON(t, r, "GET", swapBothOut.SlotB.PreviewURL, userTok, nil)
	if !bytes.Equal(pA.Body.Bytes(), prevRedOrig.Body.Bytes()) || !bytes.Equal(pB.Body.Bytes(), prevBlueOrig.Body.Bytes()) {
		t.Fatalf("swapped staged previews do not match expected images")
	}

	// Submit and approve pack so both helmets become live inherited items.
	if rec := doJSON(t, r, "POST", "/v1/liveries/submissions/"+sub1+"/submit", userTok, map[string]any{"session_id": sess1}); rec.Code != 200 {
		t.Fatalf("submit draft1 failed: %d %s", rec.Code, rec.Body.String())
	}
	packID := claimAndApprovePackID(t, pool, r, sub1, modTok)

	// 3. Edit existing pack -> swap both inherited helmets without uploading new files!
	sess2 := uuid.NewString()
	draft2 := doJSON(t, r, "POST", "/v1/liveries/submissions", userTok, map[string]any{
		"session_id":          sess2,
		"action_type":         "merge_pack",
		"target_pack_id":      packID,
		"category":            "real_regular",
		"season_year":         2026,
		"era":                 1,
		"description":         "测试头盔互换",
		"review_note":         "互换一二号头盔",
		"require_update_note": true,
	})
	if draft2.Code != 200 {
		t.Fatalf("create merge draft2 failed: %d %s", draft2.Code, draft2.Body.String())
	}
	var draft2Out struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(draft2.Body.Bytes(), &draft2Out)
	sub2 := draft2Out.SubmissionID

	swapInh := doJSON(t, r, "POST", "/v1/liveries/submissions/"+sub2+"/files/swap", userTok, map[string]any{
		"era":     1,
		"team_id": 10,
		"slot_a":  "helmet_1",
		"slot_b":  "helmet_2",
	})
	if swapInh.Code != 200 {
		t.Fatalf("inherited swap failed: %d %s", swapInh.Code, swapInh.Body.String())
	}
	var swapInhOut struct {
		SlotA *struct {
			DriverID   string `json:"driver_id"`
			PreviewURL string `json:"preview_url"`
		} `json:"slot_a"`
		SlotB *struct {
			DriverID   string `json:"driver_id"`
			PreviewURL string `json:"preview_url"`
		} `json:"slot_b"`
		DeletedSlotKeys []string `json:"deleted_slot_keys"`
	}
	_ = json.Unmarshal(swapInh.Body.Bytes(), &swapInhOut)
	if swapInhOut.SlotA == nil || swapInhOut.SlotB == nil ||
		swapInhOut.SlotA.DriverID != "kimi-antonelli" || swapInhOut.SlotB.DriverID != "george-russell" {
		t.Fatalf("unexpected inherited swap result: A=%+v B=%+v", swapInhOut.SlotA, swapInhOut.SlotB)
	}
	pInhA := doJSON(t, r, "GET", swapInhOut.SlotA.PreviewURL, userTok, nil)
	pInhB := doJSON(t, r, "GET", swapInhOut.SlotB.PreviewURL, userTok, nil)
	if !bytes.Equal(pInhA.Body.Bytes(), prevBlueOrig.Body.Bytes()) || !bytes.Equal(pInhB.Body.Bytes(), prevRedOrig.Body.Bytes()) {
		t.Fatalf("inherited swap previews do not match swapped live images")
	}

	// Submit and approve merge -> verify live livery_items swapped cleanly.
	if rec := doJSON(t, r, "POST", "/v1/liveries/submissions/"+sub2+"/submit", userTok, map[string]any{"session_id": sess2}); rec.Code != 200 {
		t.Fatalf("submit draft2 failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = claimAndApprovePackID(t, pool, r, sub2, modTok)

	var d1, d2 string
	if err := pool.QueryRow(ctx, `SELECT driver_id FROM livery_items WHERE pack_id=$1 AND era=1 AND team_id=10 AND slot_type='helmet_1'`, packID).Scan(&d1); err != nil {
		t.Fatalf("query live helmet_1: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT driver_id FROM livery_items WHERE pack_id=$1 AND era=1 AND team_id=10 AND slot_type='helmet_2'`, packID).Scan(&d2); err != nil {
		t.Fatalf("query live helmet_2: %v", err)
	}
	if d1 != "kimi-antonelli" || d2 != "george-russell" {
		t.Fatalf("live pack items did not persist swapped drivers: h1=%s h2=%s", d1, d2)
	}

	// 4. Edit existing pack -> delete helmet_2, then swap helmet_1 (inherited) with empty helmet_2 -> helmet_1 must enter deleted_slot_keys.
	sess3 := uuid.NewString()
	draft3 := doJSON(t, r, "POST", "/v1/liveries/submissions", userTok, map[string]any{
		"session_id":          sess3,
		"action_type":         "merge_pack",
		"target_pack_id":      packID,
		"category":            "real_regular",
		"season_year":         2026,
		"era":                 1,
		"description":         "测试头盔互换",
		"review_note":         "单边继承搬迁",
		"require_update_note": true,
		"deleted_slot_keys":   []string{"1:10:helmet_2"},
	})
	if draft3.Code != 200 {
		t.Fatalf("create merge draft3 failed: %d %s", draft3.Code, draft3.Body.String())
	}
	var draft3Out struct {
		SubmissionID string `json:"submission_id"`
	}
	_ = json.Unmarshal(draft3.Body.Bytes(), &draft3Out)
	sub3 := draft3Out.SubmissionID

	swapInhSingle := doJSON(t, r, "POST", "/v1/liveries/submissions/"+sub3+"/files/swap", userTok, map[string]any{
		"era":     1,
		"team_id": 10,
		"slot_a":  "helmet_1",
		"slot_b":  "helmet_2",
	})
	if swapInhSingle.Code != 200 {
		t.Fatalf("inherited single-sided swap failed: %d %s", swapInhSingle.Code, swapInhSingle.Body.String())
	}
	var swapInhSingleOut struct {
		SlotA *struct {
			DriverID string `json:"driver_id"`
		} `json:"slot_a"`
		SlotB *struct {
			SlotType string `json:"slot_type"`
			DriverID string `json:"driver_id"`
		} `json:"slot_b"`
		DeletedSlotKeys []string `json:"deleted_slot_keys"`
	}
	_ = json.Unmarshal(swapInhSingle.Body.Bytes(), &swapInhSingleOut)
	if swapInhSingleOut.SlotA != nil || swapInhSingleOut.SlotB == nil || swapInhSingleOut.SlotB.DriverID != "kimi-antonelli" {
		t.Fatalf("unexpected single inherited swap: A=%+v B=%+v", swapInhSingleOut.SlotA, swapInhSingleOut.SlotB)
	}
	if len(swapInhSingleOut.DeletedSlotKeys) != 1 || swapInhSingleOut.DeletedSlotKeys[0] != "1:10:helmet_1" {
		t.Fatalf("expected deleted_slot_keys=[1:10:helmet_1], got %v", swapInhSingleOut.DeletedSlotKeys)
	}
}
