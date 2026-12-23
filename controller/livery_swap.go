package controller

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/middleware"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func isSwappableHelmetPair(slotA, slotB string) bool {
	return (slotA == "helmet_1" && slotB == "helmet_2") ||
		(slotA == "helmet_2" && slotB == "helmet_1")
}

func alivBlobDimensions(blob []byte) (int, int) {
	if len(blob) >= 14 && string(blob[0:5]) == service.AlivMagic {
		w := int(binary.LittleEndian.Uint32(blob[6:10]))
		h := int(binary.LittleEndian.Uint32(blob[10:14]))
		if w > 0 && h > 0 {
			return w, h
		}
	}
	return 1024, 1024
}

func resolveLiveSlotMeta(li livePackItemSnapshot, fo *model.SlotFlagOverride) (paintM, finishM int16, dispTeamID, dispTeamName, driverID, driverName string) {
	paintM = li.PaintMetallic
	finishM = li.FinishMatte
	dispTeamID = li.DisplayTeamID
	dispTeamName = li.DisplayTeamName
	driverID = li.DriverID
	driverName = li.DriverName
	if fo == nil {
		return
	}
	paintM = fo.PaintMetallic
	finishM = fo.FinishMatte
	if fo.DisplayTeamID != "" {
		dispTeamID = fo.DisplayTeamID
		dispTeamName = fo.DisplayTeamName
		if dispTeamName == "" {
			dispTeamName, _ = constant.LookupHistoryConstructorName(dispTeamID)
		}
		if fo.DisplayTeamID != li.DisplayTeamID && fo.DriverID == "" {
			driverID = ""
			driverName = ""
		}
	}
	if fo.DriverID != "" {
		driverID = fo.DriverID
		driverName = fo.DriverName
		if driverName == "" {
			driverName, _ = constant.LookupHistoryDriverName(driverID)
		}
	}
	return
}

func formatSubmissionSlotPreviewJSON(subID uuid.UUID, s model.StagedSubmissionItem) gin.H {
	teamName := ""
	if t, ok := constant.LookupLiveryTeam(s.TeamID); ok {
		teamName = t.TeamName
	}
	prevURL := ""
	if s.PreviewKey != "" {
		prevURL = buildSubmissionPreviewURL(subID, s.SlotKey, s.BlobSHA256, s.PreviewKey)
	}
	return gin.H{
		"slot_key":          s.SlotKey,
		"era":               s.Era,
		"team_id":           s.TeamID,
		"team_name":         teamName,
		"display_team_id":   s.DisplayTeamID,
		"display_team_name": s.DisplayTeamName,
		"driver_id":         s.DriverID,
		"driver_name":       s.DriverName,
		"slot_type":         s.SlotType,
		"slot_label":        constant.SlotDisplayLabel(s.SlotType, s.DriverName),
		"paint_metallic":    s.PaintMetallic,
		"finish_matte":      s.FinishMatte,
		"width":             s.Width,
		"height":            s.Height,
		"preview_url":       prevURL,
	}
}

// MobileLiverySwapSlotFiles handles POST /v1/liveries/submissions/:id/files/swap.
// Atomically swaps helmet_1 and helmet_2 (both image objects and driver/team metadata),
// supporting staged, inherited (cloned into new staging objects outside tx), and empty slots.
func MobileLiverySwapSlotFiles(pool *pgxpool.Pool, garage *service.GarageConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		uid := middleware.MustMobileUID(c)
		st, err := loadLiveryAccountState(ctx, pool, uid)
		if err != nil {
			common.MobileError(c, http.StatusUnauthorized, "用户不存在")
			return
		}
		if !ensureCanUploadOrModerate(c, st, false) {
			return
		}

		subID, err := uuid.Parse(c.Param("id"))
		if err != nil {
			common.MobileError(c, http.StatusBadRequest, "无效的提交单 ID")
			return
		}

		var req struct {
			Era    int16  `json:"era"`
			TeamID int16  `json:"team_id"`
			SlotA  string `json:"slot_a"`
			SlotB  string `json:"slot_b"`
		}
		if err := common.DecodeJSON(c.Request.Body, &req); err != nil {
			common.MobileError(c, http.StatusBadRequest, "参数错误")
			return
		}
		req.SlotA = strings.TrimSpace(req.SlotA)
		req.SlotB = strings.TrimSpace(req.SlotB)
		if !isSwappableHelmetPair(req.SlotA, req.SlotB) {
			common.MobileError(c, http.StatusBadRequest, "仅支持一号车手头盔与二号车手头盔互换")
			return
		}
		carOrDrvA, errA := constant.ValidateSlot(req.Era, req.TeamID, req.SlotA)
		if errA != "" {
			common.MobileError(c, http.StatusBadRequest, errA)
			return
		}
		carOrDrvB, errB := constant.ValidateSlot(req.Era, req.TeamID, req.SlotB)
		if errB != "" {
			common.MobileError(c, http.StatusBadRequest, errB)
			return
		}

		if expired, exErr := checkAndExpireSingleDraft(ctx, pool, garage, subID, uid); exErr != nil {
			if errors.Is(exErr, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "提交单不存在")
				return
			}
		} else if expired {
			common.MobileError(c, http.StatusConflict, "该涂装在市场已发生变更，草稿已自动失效")
			return
		}

		keyA := constant.SlotCompositeKey(req.Era, req.TeamID, req.SlotA)
		keyB := constant.SlotCompositeKey(req.Era, req.TeamID, req.SlotB)

		// Phase 1: Read-only pre-check + clone any inherited live slots into fresh staging objects
		// strictly outside the DB write transaction (prevents pgxpool nested-query deadlock & long row locks).
		var preStatus, prePenaltyKind string
		var preTargetPackID *uuid.UUID
		var preMetaRaw, preItemsRaw []byte
		if err := pool.QueryRow(ctx, `
			SELECT status, penalty_kind, target_pack_id, meta_json, items_json
			FROM livery_submissions WHERE id = $1 AND submitter_id = $2
		`, subID, uid).Scan(&preStatus, &prePenaltyKind, &preTargetPackID, &preMetaRaw, &preItemsRaw); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				common.MobileError(c, http.StatusNotFound, "提交单不存在")
				return
			}
			common.MobileError(c, http.StatusInternalServerError, "读取草稿失败")
			return
		}
		if !isSubmissionEditableState(preStatus, prePenaltyKind, preMetaRaw, preItemsRaw) {
			common.MobileError(c, http.StatusConflict, "当前状态不允许修改文件")
			return
		}

		var preMeta model.SubmissionMeta
		_ = json.Unmarshal(preMetaRaw, &preMeta)
		if (preMeta.Category == "real_regular" || preMeta.Category == "real_special") && preMeta.Era != nil && *preMeta.Era != req.Era {
			common.MobileError(c, http.StatusBadRequest, "现实涂装禁止跨车型时代操作")
			return
		}
		preItems, _ := model.ParseStagedItemsJSON(preItemsRaw)
		preStagedByKey := make(map[string]model.StagedSubmissionItem, len(preItems))
		for _, it := range preItems {
			preStagedByKey[it.SlotKey] = it
		}
		preDelSet := make(map[string]struct{}, len(preMeta.DeletedSlotKeys))
		for _, k := range preMeta.DeletedSlotKeys {
			preDelSet[k] = struct{}{}
		}

		type clonedStagingSlot struct {
			srcLiveBlobSHA string
			previewKey     string
			blobKey        string
			storageBackend string
			blobSHA256     string
			blobSize       int
			width          int
			height         int
			used           bool
		}
		clonedByDstKey := make(map[string]*clonedStagingSlot, 2)
		cleanupUnusedClones := func() {
			for _, cl := range clonedByDstKey {
				if cl == nil || cl.used {
					continue
				}
				if cl.previewKey != "" {
					service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, cl.previewKey, cl.storageBackend)
				}
				if cl.blobKey != "" {
					service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, cl.blobKey, cl.storageBackend)
				}
			}
		}

		needCloneAFromLive := false
		needCloneBFromLive := false
		if preTargetPackID != nil {
			if _, ok := preStagedByKey[keyA]; !ok {
				if _, del := preDelSet[keyA]; !del {
					needCloneAFromLive = true
				}
			}
			if _, ok := preStagedByKey[keyB]; !ok {
				if _, del := preDelSet[keyB]; !del {
					needCloneBFromLive = true
				}
			}
		}

		if preTargetPackID != nil && (needCloneAFromLive || needCloneBFromLive) {
			liveItems, lErr := loadLivePackItems(ctx, pool, *preTargetPackID)
			if lErr != nil {
				common.MobileError(c, http.StatusInternalServerError, "读取已有涂装槽位失败")
				return
			}
			liveByKey := make(map[string]livePackItemSnapshot, len(liveItems))
			for _, li := range liveItems {
				liveByKey[li.SlotKey] = li
			}

			var cloneMu sync.Mutex
			cloneLiveToDst := func(srcKey, dstSlotType, dstKey string) error {
				srcLive, ok := liveByKey[srcKey]
				if !ok {
					return nil
				}
				var prevBytes, blobBytes []byte
				var pErr, bErr error
				var rWg sync.WaitGroup
				rWg.Add(2)
				go func() {
					defer rWg.Done()
					prevBytes, _, pErr = service.GetLiveryObjectBytes(ctx, pool, garage, srcLive.PreviewKey, srcLive.StorageBackend)
				}()
				go func() {
					defer rWg.Done()
					blobBytes, _, bErr = service.GetLiveryObjectBytes(ctx, pool, garage, srcLive.BlobKey, srcLive.StorageBackend)
				}()
				rWg.Wait()
				if pErr != nil {
					return fmt.Errorf("读取已有头盔预览图失败: %w", pErr)
				}
				if bErr != nil {
					return fmt.Errorf("读取已有头盔密文失败: %w", bErr)
				}

				nonceID, _ := uuid.NewV7()
				slug := fmt.Sprintf("%d_%d_%s_%s", req.Era, req.TeamID, dstSlotType, nonceID.String())
				stPrevKey := fmt.Sprintf("liveries/staging/%s/%s.jpg", subID.String(), slug)
				stBlobKey := fmt.Sprintf("liveries/staging/%s/%s.aliv", subID.String(), slug)

				var pBack, bBack string
				var puErr, buErr error
				var wWg sync.WaitGroup
				wWg.Add(2)
				go func() {
					defer wWg.Done()
					pBack, puErr = service.PutLiveryStagingObject(ctx, pool, garage, stPrevKey, prevBytes, "image/jpeg")
				}()
				go func() {
					defer wWg.Done()
					bBack, buErr = service.PutLiveryStagingObject(ctx, pool, garage, stBlobKey, blobBytes, "application/octet-stream")
				}()
				wWg.Wait()
				if puErr != nil || buErr != nil {
					if puErr == nil {
						service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, stPrevKey, pBack)
					}
					if buErr == nil {
						service.DeleteLiveryObjectByBackend(context.Background(), pool, garage, stBlobKey, bBack)
					}
					if puErr != nil {
						return puErr
					}
					return buErr
				}
				w, h := alivBlobDimensions(blobBytes)
				cloneMu.Lock()
				clonedByDstKey[dstKey] = &clonedStagingSlot{
					srcLiveBlobSHA: srcLive.BlobSHA256,
					previewKey:     stPrevKey,
					blobKey:        stBlobKey,
					storageBackend: pBack,
					blobSHA256:     srcLive.BlobSHA256,
					blobSize:       srcLive.BlobSize,
					width:          w,
					height:         h,
				}
				cloneMu.Unlock()
				return nil
			}

			// Source A moves to dst B; source B moves to dst A (run concurrently to halve latency).
			var cWg sync.WaitGroup
			var errCloneA, errCloneB error
			if needCloneAFromLive {
				cWg.Add(1)
				go func() {
					defer cWg.Done()
					errCloneA = cloneLiveToDst(keyA, req.SlotB, keyB)
				}()
			}
			if needCloneBFromLive {
				cWg.Add(1)
				go func() {
					defer cWg.Done()
					errCloneB = cloneLiveToDst(keyB, req.SlotA, keyA)
				}()
			}
			cWg.Wait()
			if errCloneA != nil || errCloneB != nil {
				cleanupUnusedClones()
				errToShow := errCloneA
				if errToShow == nil {
					errToShow = errCloneB
				}
				common.MobileError(c, http.StatusBadGateway, errToShow.Error())
				return
			}
		}

		// Phase 2: Short DB transaction (FOR UPDATE) to atomically swap items_json & meta_json.
		tx, err := pool.Begin(ctx)
		if err != nil {
			cleanupUnusedClones()
			common.MobileError(c, http.StatusInternalServerError, "开启互换事务失败")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var lockedStatus, lockedPenaltyKind string
		var lockedTargetPackID *uuid.UUID
		var lockedMetaRaw, itemsRaw []byte
		if err := tx.QueryRow(ctx, `
			SELECT status, penalty_kind, target_pack_id, meta_json, items_json
			FROM livery_submissions
			WHERE id = $1 AND submitter_id = $2
			FOR UPDATE
		`, subID, uid).Scan(&lockedStatus, &lockedPenaltyKind, &lockedTargetPackID, &lockedMetaRaw, &itemsRaw); err != nil {
			_ = tx.Rollback(ctx)
			cleanupUnusedClones()
			common.MobileError(c, http.StatusNotFound, "提交单不存在")
			return
		}
		if !isSubmissionEditableState(lockedStatus, lockedPenaltyKind, lockedMetaRaw, itemsRaw) {
			_ = tx.Rollback(ctx)
			cleanupUnusedClones()
			common.MobileError(c, http.StatusConflict, "当前状态不允许修改文件")
			return
		}

		var meta model.SubmissionMeta
		_ = json.Unmarshal(lockedMetaRaw, &meta)
		items, _ := model.ParseStagedItemsJSON(itemsRaw)
		stagedByKey := make(map[string]model.StagedSubmissionItem, len(items))
		for _, it := range items {
			stagedByKey[it.SlotKey] = it
		}
		delSet := make(map[string]struct{}, len(meta.DeletedSlotKeys))
		for _, k := range meta.DeletedSlotKeys {
			delSet[k] = struct{}{}
		}
		flagMap := make(map[string]model.SlotFlagOverride, len(meta.FlagOverrides))
		for _, fo := range meta.FlagOverrides {
			flagMap[fo.SlotKey] = fo
		}

		liveByKey := make(map[string]livePackItemSnapshot)
		if lockedTargetPackID != nil {
			liveItems, lErr := loadLivePackItems(ctx, tx, *lockedTargetPackID)
			if lErr != nil {
				_ = tx.Rollback(ctx)
				cleanupUnusedClones()
				common.MobileError(c, http.StatusInternalServerError, "读取已有涂装槽位失败")
				return
			}
			for _, li := range liveItems {
				liveByKey[li.SlotKey] = li
			}
		}

		var yearVal int16
		if meta.SeasonYear != nil {
			yearVal = *meta.SeasonYear
		}

		buildSwappedItem := func(srcKey, dstSlotType, dstKey string, dstCarOrDrvID int16) (*model.StagedSubmissionItem, bool) {
			canonName := constant.BuildCanonicalName(req.Era, req.TeamID, dstSlotType, yearVal, meta.GPSlug)
			if stItem, ok := stagedByKey[srcKey]; ok {
				moved := stItem
				moved.SlotKey = dstKey
				moved.Era = req.Era
				moved.TeamID = req.TeamID
				moved.SlotType = dstSlotType
				moved.CarOrDriverID = dstCarOrDrvID
				moved.CanonicalName = canonName
				return &moved, true
			}
			if _, deleted := delSet[srcKey]; !deleted {
				if srcLive, ok := liveByKey[srcKey]; ok {
					cl := clonedByDstKey[dstKey]
					if cl == nil || cl.srcLiveBlobSHA != srcLive.BlobSHA256 {
						return nil, false
					}
					var foPtr *model.SlotFlagOverride
					if fo, hasFo := flagMap[srcKey]; hasFo {
						foCopy := fo
						foPtr = &foCopy
					}
					paintM, finishM, dispTeamID, dispTeamName, driverID, driverName := resolveLiveSlotMeta(srcLive, foPtr)
					cl.used = true
					return &model.StagedSubmissionItem{
						SlotKey:         dstKey,
						Era:             req.Era,
						TeamID:          req.TeamID,
						SlotType:        dstSlotType,
						CarOrDriverID:   dstCarOrDrvID,
						PaintMetallic:   paintM,
						FinishMatte:     finishM,
						Width:           cl.width,
						Height:          cl.height,
						CanonicalName:   canonName,
						PreviewKey:      cl.previewKey,
						BlobKey:         cl.blobKey,
						StorageBackend:  cl.storageBackend,
						BlobSHA256:      cl.blobSHA256,
						BlobSize:        cl.blobSize,
						DisplayTeamID:   dispTeamID,
						DisplayTeamName: dispTeamName,
						DriverID:        driverID,
						DriverName:      driverName,
					}, true
				}
			}
			return nil, true
		}

		newA, okA := buildSwappedItem(keyB, req.SlotA, keyA, carOrDrvA)
		newB, okB := buildSwappedItem(keyA, req.SlotB, keyB, carOrDrvB)
		if !okA || !okB {
			_ = tx.Rollback(ctx)
			cleanupUnusedClones()
			common.MobileError(c, http.StatusConflict, "槽位状态已变化，请重试")
			return
		}

		if newA == nil && newB == nil {
			_ = tx.Rollback(ctx)
			cleanupUnusedClones()
			c.JSON(http.StatusOK, gin.H{
				"slot_a":            nil,
				"slot_b":            nil,
				"deleted_slot_keys": meta.DeletedSlotKeys,
				"flag_overrides":    meta.FlagOverrides,
			})
			return
		}

		// Rebuild items_json replacing keyA and keyB.
		kept := make([]model.StagedSubmissionItem, 0, len(items)+2)
		for _, it := range items {
			if it.SlotKey == keyA || it.SlotKey == keyB {
				continue
			}
			kept = append(kept, it)
		}
		if newA != nil {
			kept = append(kept, *newA)
		}
		if newB != nil {
			kept = append(kept, *newB)
		}
		model.SortStagedItems(kept)

		// Reconcile deleted_slot_keys and flag_overrides for keyA and keyB.
		if newA != nil {
			delete(delSet, keyA)
		} else if _, hasLiveA := liveByKey[keyA]; hasLiveA {
			delSet[keyA] = struct{}{}
		} else {
			delete(delSet, keyA)
		}
		if newB != nil {
			delete(delSet, keyB)
		} else if _, hasLiveB := liveByKey[keyB]; hasLiveB {
			delSet[keyB] = struct{}{}
		} else {
			delete(delSet, keyB)
		}

		newDelKeys := make([]string, 0, len(delSet))
		for k := range delSet {
			newDelKeys = append(newDelKeys, k)
		}
		newFlags := make([]model.SlotFlagOverride, 0, len(meta.FlagOverrides))
		for _, fo := range meta.FlagOverrides {
			if fo.SlotKey == keyA || fo.SlotKey == keyB {
				continue
			}
			newFlags = append(newFlags, fo)
		}
		meta.DeletedSlotKeys, meta.FlagOverrides = sanitizeSubmissionEdits(newDelKeys, newFlags)

		updatedMetaRaw, _ := json.Marshal(meta)
		updatedItemsRaw, _ := json.Marshal(kept)
		if _, err := tx.Exec(ctx, `
			UPDATE livery_submissions SET meta_json = $2, items_json = $3, updated_at = now() WHERE id = $1
		`, subID, updatedMetaRaw, updatedItemsRaw); err != nil {
			_ = tx.Rollback(ctx)
			cleanupUnusedClones()
			common.MobileError(c, http.StatusInternalServerError, "保存互换结果失败")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			_ = tx.Rollback(ctx)
			cleanupUnusedClones()
			common.MobileError(c, http.StatusInternalServerError, "提交互换事务失败")
			return
		}
		cleanupUnusedClones()

		var respA any = nil
		if newA != nil {
			respA = formatSubmissionSlotPreviewJSON(subID, *newA)
		}
		var respB any = nil
		if newB != nil {
			respB = formatSubmissionSlotPreviewJSON(subID, *newB)
		}
		respDel := meta.DeletedSlotKeys
		if respDel == nil {
			respDel = []string{}
		}
		respFlags := meta.FlagOverrides
		if respFlags == nil {
			respFlags = []model.SlotFlagOverride{}
		}

		c.JSON(http.StatusOK, gin.H{
			"slot_a":            respA,
			"slot_b":            respB,
			"deleted_slot_keys": respDel,
			"flag_overrides":    respFlags,
		})
	}
}
