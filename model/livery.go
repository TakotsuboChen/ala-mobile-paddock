package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SlotFlagOverride represents a paint/finish or display team/driver change on an inherited pack item.
type SlotFlagOverride struct {
	SlotKey            string  `json:"slot_key"`
	PaintMetallic      int16   `json:"paint_metallic"`
	FinishMatte        int16   `json:"finish_matte"`
	OldPaintMetallic   *int16  `json:"old_paint_metallic,omitempty"`
	OldFinishMatte     *int16  `json:"old_finish_matte,omitempty"`
	DisplayTeamID      string  `json:"display_team_id,omitempty"`
	DisplayTeamName    string  `json:"display_team_name,omitempty"`
	OldDisplayTeamName *string `json:"old_display_team_name,omitempty"`
	DriverID           string  `json:"driver_id,omitempty"`
	DriverName         string  `json:"driver_name,omitempty"`
	OldDriverName      *string `json:"old_driver_name,omitempty"`
}

// DeletedSlotSnapshot records metadata and preview key of a slot removed during merge approval for accurate history display.
type DeletedSlotSnapshot struct {
	SlotKey         string `json:"slot_key"`
	Era             int16  `json:"era"`
	TeamID          int16  `json:"team_id"`
	SlotType        string `json:"slot_type"`
	PaintMetallic   int16  `json:"paint_metallic"`
	FinishMatte     int16  `json:"finish_matte"`
	DisplayTeamID   string `json:"display_team_id,omitempty"`
	DisplayTeamName string `json:"display_team_name,omitempty"`
	DriverID        string `json:"driver_id,omitempty"`
	DriverName      string `json:"driver_name,omitempty"`
	PreviewKey      string `json:"preview_key,omitempty"`
	StorageBackend  string `json:"storage_backend,omitempty"`
}

// SubmissionMeta holds canonical/custom classification of a livery submission.
type SubmissionMeta struct {
	Category             string                `json:"category"`              // real_regular | real_special | fictional
	PackKind             string                `json:"pack_kind"`             // pack | single
	Era                  *int16                `json:"era,omitempty"`         // 0=GE 1=AA; nil only when cross-era fictional pack
	SeasonYear           *int16                `json:"season_year,omitempty"` // 1950..2099 for real_*
	GPID                 *int                  `json:"gp_id,omitempty"`       // real_special required
	GPName               string                `json:"gp_name,omitempty"`
	GPSlug               string                `json:"gp_slug,omitempty"`
	Title                string                `json:"title"`
	OldTitle             *string               `json:"old_title,omitempty"`
	Description          string                `json:"description,omitempty"`
	OldDescription       *string               `json:"old_description,omitempty"`
	DescriptionProvided  bool                  `json:"description_provided,omitempty"`
	ReviewNote           string                `json:"review_note,omitempty"`
	RequireUpdateNote    bool                  `json:"require_update_note,omitempty"`
	IsOriginal           bool                  `json:"is_original,omitempty"`
	SkipProofRequirement bool                  `json:"skip_proof_requirement,omitempty"`
	DeletedSlotKeys      []string              `json:"deleted_slot_keys,omitempty"`
	DeletedSlotSnapshots []DeletedSlotSnapshot `json:"deleted_slot_snapshots,omitempty"`
	FlagOverrides        []SlotFlagOverride    `json:"slot_flag_overrides,omitempty"`
	DisplayTeams         map[string]string     `json:"display_teams,omitempty"` // modelTeamId str -> displayConstructorId
}

// ProofImageItem represents one author-uploaded project screenshot stored on a livery submission.
type ProofImageItem struct {
	ID             string `json:"id"`
	FullKey        string `json:"full_key"`
	ThumbKey       string `json:"thumb_key"`
	StorageBackend string `json:"storage_backend"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
}

// ParseProofImagesJSON unmarshals livery_submissions.proof_images_json.
func ParseProofImagesJSON(raw []byte) ([]ProofImageItem, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out []ProofImageItem
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// StagedSubmissionItem represents one uploaded PNG slot inside livery_submissions.items_json.
type StagedSubmissionItem struct {
	SlotKey        string `json:"slot_key"`
	Era            int16  `json:"era"`
	TeamID         int16  `json:"team_id"`
	SlotType       string `json:"slot_type"`
	CarOrDriverID  int16  `json:"car_or_driver_id"`
	PaintMetallic  int16  `json:"paint_metallic"`
	FinishMatte    int16  `json:"finish_matte"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
	CanonicalName  string `json:"canonical_name"`
	PreviewKey     string `json:"preview_key"`
	BlobKey        string `json:"blob_key"`
	StorageBackend string `json:"storage_backend"`
	BlobSHA256     string `json:"blob_sha256"`
	BlobSize       int    `json:"blob_size"`
	SortOrder       int    `json:"sort_order"`
	DisplayTeamID          string  `json:"display_team_id,omitempty"`
	DisplayTeamName        string  `json:"display_team_name,omitempty"`
	DriverID               string  `json:"driver_id,omitempty"`
	DriverName             string  `json:"driver_name,omitempty"`
	ChangeStatus           string  `json:"change_status,omitempty"`             // Snapshotted on approval: added | replaced
	ApprovedPreviewKey     string  `json:"approved_preview_key,omitempty"`      // Published preview key pinned for history view
	ApprovedStorageBackend string  `json:"approved_storage_backend,omitempty"`  // Backend for ApprovedPreviewKey
	OldPreviewKey          string  `json:"old_preview_key,omitempty"`           // Previous live preview key preserved for history compare
	OldStorageBackend      string  `json:"old_storage_backend,omitempty"`       // Backend for OldPreviewKey
	OldPaintMetallic       *int16  `json:"old_paint_metallic,omitempty"`        // Snapshotted on approval when replaced
	OldFinishMatte         *int16  `json:"old_finish_matte,omitempty"`          // Snapshotted on approval when replaced
	OldDisplayTeamName     *string `json:"old_display_team_name,omitempty"`     // Snapshotted on approval when replaced
	OldDriverName          *string `json:"old_driver_name,omitempty"`           // Snapshotted on approval when replaced
}

// SanitizeLiveryTitle trims whitespace, strips control characters and normalizes internal spacing.
func SanitizeLiveryTitle(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r < 0x20 || r == 0x7F {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// NormalizeFictionalTitleKey normalizes fictional livery titles into a case-insensitive single-space key for mutual exclusion.
func NormalizeFictionalTitleKey(raw string) string {
	clean := SanitizeLiveryTitle(raw)
	if clean == "" {
		return ""
	}
	return strings.ToLower(strings.Join(strings.Fields(clean), " "))
}

// ValidateSubmissionTitle enforces safe title length for fictional liveries.
func ValidateSubmissionTitle(raw string) (string, string) {
	clean := SanitizeLiveryTitle(raw)
	n := utf8.RuneCountInString(clean)
	if n < 2 || n > 48 {
		return "", "标题长度需为 2–48 个字符"
	}
	return clean, ""
}

// LookupGPCatalogEntry fetches one row from livery_gp_catalog.
func LookupGPCatalogEntry(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, gpID int) (seasonYear int16, roundOrder int16, gpSlug string, gpName string, err error) {
	err = q.QueryRow(ctx, `
		SELECT season_year, round_order, gp_slug, gp_name
		FROM livery_gp_catalog
		WHERE id = $1
	`, gpID).Scan(&seasonYear, &roundOrder, &gpSlug, &gpName)
	return
}

// FindCanonicalRealPack locates an existing canonical pack for (real_regular, year, era) or (real_special, year, gp_id, era).
func FindCanonicalRealPack(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, category string, seasonYear int16, era int16, gpID *int) (packID uuid.UUID, title string, bundleVer int64, found bool, err error) {
	switch category {
	case "real_regular":
		err = q.QueryRow(ctx, `
			SELECT id, title, bundle_version
			FROM livery_packs
			WHERE category = 'real_regular' AND season_year = $1 AND era = $2
		`, seasonYear, era).Scan(&packID, &title, &bundleVer)
	case "real_special":
		if gpID == nil {
			return uuid.Nil, "", 0, false, errors.New("缺少大奖赛 ID")
		}
		err = q.QueryRow(ctx, `
			SELECT id, title, bundle_version
			FROM livery_packs
			WHERE category = 'real_special' AND season_year = $1 AND gp_id = $2 AND era = $3
		`, seasonYear, *gpID, era).Scan(&packID, &title, &bundleVer)
	default:
		return uuid.Nil, "", 0, false, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", 0, false, nil
	}
	if err != nil {
		return uuid.Nil, "", 0, false, err
	}
	return packID, title, bundleVer, true, nil
}

// HasOppositeRealEraPack reports whether the opposite era pack already exists in market
// for the same canonical real classification (year, and gp_id when real_special).
func HasOppositeRealEraPack(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, category string, seasonYear int16, era int16, gpID *int) (bool, error) {
	var otherEra int16
	switch era {
	case constant.EraGroundEffect:
		otherEra = constant.EraActiveAero
	case constant.EraActiveAero:
		otherEra = constant.EraGroundEffect
	default:
		return false, nil
	}
	var exists bool
	switch category {
	case "real_regular":
		err := q.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM livery_packs
				WHERE category = 'real_regular' AND season_year = $1 AND era = $2
			)
		`, seasonYear, otherEra).Scan(&exists)
		return exists, err
	case "real_special":
		if gpID == nil || *gpID <= 0 {
			return false, nil
		}
		err := q.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM livery_packs
				WHERE category = 'real_special' AND season_year = $1 AND gp_id = $2 AND era = $3
			)
		`, seasonYear, *gpID, otherEra).Scan(&exists)
		return exists, err
	default:
		return false, nil
	}
}

// SyncCanonicalRealEraTitlesTx reconciles canonical real pack titles (and live submissions / search_text)
// inside a transaction whenever a real pack is published or removed:
// when both Ground Effect (era=0) and Active Aero (era=1) packs exist for the same year(/GP),
// both get "（地效）"/"（空力）" suffixes; when only one exists, neither has a suffix.
func SyncCanonicalRealEraTitlesTx(
	ctx context.Context,
	tx pgx.Tx,
	category string,
	seasonYear *int16,
	gpName string,
	gpID *int,
) error {
	if (category != "real_regular" && category != "real_special") || seasonYear == nil {
		return nil
	}
	if category == "real_special" && (gpID == nil || *gpID <= 0) {
		return nil
	}
	effGPName := strings.TrimSpace(gpName)
	if category == "real_special" && effGPName == "" {
		_, _, _, effGPName, _ = LookupGPCatalogEntry(ctx, tx, *gpID)
	}

	type packRow struct {
		id    uuid.UUID
		era   int16
		title string
	}
	var rows pgx.Rows
	var err error
	if category == "real_regular" {
		rows, err = tx.Query(ctx, `
			SELECT id, COALESCE(era, -1)::smallint, title
			FROM livery_packs
			WHERE category = 'real_regular' AND season_year = $1 AND era IN (0, 1)
			FOR UPDATE
		`, *seasonYear)
	} else {
		rows, err = tx.Query(ctx, `
			SELECT id, COALESCE(era, -1)::smallint, title
			FROM livery_packs
			WHERE category = 'real_special' AND season_year = $1 AND gp_id = $2 AND era IN (0, 1)
			FOR UPDATE
		`, *seasonYear, *gpID)
	}
	if err != nil {
		return err
	}
	var list []packRow
	hasGE := false
	hasAA := false
	for rows.Next() {
		var r packRow
		if sErr := rows.Scan(&r.id, &r.era, &r.title); sErr == nil && (r.era == 0 || r.era == 1) {
			list = append(list, r)
			if r.era == constant.EraGroundEffect {
				hasGE = true
			} else if r.era == constant.EraActiveAero {
				hasAA = true
			}
		}
	}
	rows.Close()
	if rErr := rows.Err(); rErr != nil {
		return rErr
	}

	bothExist := hasGE && hasAA
	for _, r := range list {
		targetTitle := constant.StandardRealTitleWithEraSuffix(category, *seasonYear, effGPName, r.era, bothExist)
		if targetTitle == "" {
			continue
		}
		if r.title != targetTitle {
			if _, uErr := tx.Exec(ctx, `
				UPDATE livery_packs
				SET title = $2, updated_at = now()
				WHERE id = $1
			`, r.id, targetTitle); uErr != nil {
				return uErr
			}
			if sbErr := RebuildPackSearchTextTx(ctx, tx, r.id); sbErr != nil {
				return sbErr
			}
		}
		_, _ = tx.Exec(ctx, `
			UPDATE livery_submissions
			SET meta_json = jsonb_set(meta_json, '{title}', to_jsonb($2::text), true)
			WHERE target_pack_id = $1
			  AND status IN ('draft', 'pending', 'claimed', 'publishing', 'rejected_editable', 'approved')
			  AND COALESCE(meta_json->>'title', '') <> $2
		`, r.id, targetTitle)
	}

	// Keep any unapproved new-upload submissions for each era aligned with live market state.
	for _, eVal := range []int16{constant.EraGroundEffect, constant.EraActiveAero} {
		oppExist := (eVal == constant.EraGroundEffect && hasAA) || (eVal == constant.EraActiveAero && hasGE)
		draftTitle := constant.StandardRealTitleWithEraSuffix(category, *seasonYear, effGPName, eVal, oppExist)
		if draftTitle == "" {
			continue
		}
		if category == "real_regular" {
			_, _ = tx.Exec(ctx, `
				UPDATE livery_submissions
				SET meta_json = jsonb_set(meta_json, '{title}', to_jsonb($4::text), true)
				WHERE target_pack_id IS NULL
				  AND status IN ('draft', 'pending', 'claimed', 'rejected_editable')
				  AND meta_json->>'category' = 'real_regular'
				  AND (meta_json->>'season_year')::int = $1
				  AND (meta_json->>'era')::int = $2
				  AND COALESCE(meta_json->>'title', '') <> $4
				  AND $3 = $3
			`, *seasonYear, eVal, oppExist, draftTitle)
		} else {
			_, _ = tx.Exec(ctx, `
				UPDATE livery_submissions
				SET meta_json = jsonb_set(meta_json, '{title}', to_jsonb($4::text), true)
				WHERE target_pack_id IS NULL
				  AND status IN ('draft', 'pending', 'claimed', 'rejected_editable')
				  AND meta_json->>'category' = 'real_special'
				  AND (meta_json->>'season_year')::int = $1
				  AND (meta_json->>'gp_id')::int = $2
				  AND (meta_json->>'era')::int = $3
				  AND COALESCE(meta_json->>'title', '') <> $4
			`, *seasonYear, *gpID, eVal, draftTitle)
		}
	}
	return nil
}

// ValidateReadyForSubmit verifies all category/completeness rules before transitioning draft -> pending.
func ValidateReadyForSubmit(actionType string, targetPackID *uuid.UUID, meta SubmissionMeta, items []StagedSubmissionItem) (SubmissionMeta, string) {
	hasEdits := len(items) > 0 || len(meta.DeletedSlotKeys) > 0 || len(meta.FlagOverrides) > 0 || meta.DescriptionProvided || (meta.Category == "fictional" && meta.Title != "")
	if len(items) == 0 && (targetPackID == nil || !hasEdits) {
		return meta, "请至少上传 1 个涂装文件"
	}
	if meta.RequireUpdateNote && strings.TrimSpace(meta.ReviewNote) == "" {
		return meta, "请填写更新说明"
	}

	switch meta.Category {
	case "real_regular":
		if meta.SeasonYear == nil || *meta.SeasonYear < 1950 || *meta.SeasonYear > 2099 {
			return meta, "请选择有效的年份（1950–2099）"
		}
		if meta.Era == nil || (*meta.Era != 0 && *meta.Era != 1) {
			return meta, "现实常规涂装必须选定单一车型时代（地面效应或主动空力）"
		}
		for _, it := range items {
			if it.Era != *meta.Era {
				return meta, "现实涂装禁止跨时代混传"
			}
		}
		meta.PackKind = "pack"
		meta.Title = constant.StandardRealTitle("real_regular", *meta.SeasonYear, "", *meta.Era)

	case "real_special":
		if meta.SeasonYear == nil || *meta.SeasonYear < 1950 || *meta.SeasonYear > 2099 {
			return meta, "请选择有效的年份（1950–2099）"
		}
		if meta.Era == nil || (*meta.Era != 0 && *meta.Era != 1) {
			return meta, "现实特殊涂装必须选定单一车型时代（地面效应或主动空力）"
		}
		if meta.GPID == nil || *meta.GPID <= 0 || strings.TrimSpace(meta.GPName) == "" {
			return meta, "现实特殊涂装必须选定所属官方大奖赛"
		}
		for _, it := range items {
			if it.Era != *meta.Era {
				return meta, "现实涂装禁止跨时代混传"
			}
		}
		meta.PackKind = "pack"
		meta.Title = constant.StandardRealTitle("real_special", *meta.SeasonYear, meta.GPName, *meta.Era)

	case "fictional":
		if meta.PackKind != "pack" && meta.PackKind != "single" {
			if len(items) == 1 {
				meta.PackKind = "single"
			} else {
				meta.PackKind = "pack"
			}
		}
		if meta.PackKind == "single" {
			if len(items) > 1 || (len(items) == 0 && targetPackID == nil) {
				return meta, "虚构单张涂装必须仅包含 1 个槽位文件"
			}
			if len(items) == 1 {
				eraVal := items[0].Era
				meta.Era = &eraVal
			}
		} else if len(items) > 0 && targetPackID == nil {
			// Check whether all uploaded items belong to one era or span both.
			hasGE, hasAA := false, false
			for _, it := range items {
				if it.Era == 0 {
					hasGE = true
				} else if it.Era == 1 {
					hasAA = true
				}
			}
			if hasGE && !hasAA {
				v := int16(0)
				meta.Era = &v
			} else if hasAA && !hasGE {
				v := int16(1)
				meta.Era = &v
			} else {
				meta.Era = nil
			}
		}
		if actionType != "merge_pack" && (targetPackID == nil || meta.Title != "") {
			clean, errMsg := ValidateSubmissionTitle(meta.Title)
			if errMsg != "" {
				return meta, errMsg
			}
			meta.Title = clean
		}

	default:
		return meta, "无效的涂装分类"
	}

	// Real livery team-split & helmet driver validation for newly uploaded/modified items.
	if (meta.Category == "real_regular" || meta.Category == "real_special") && meta.SeasonYear != nil && len(items) > 0 {
		yr := *meta.SeasonYear
		needsSplit := constant.NeedsDisplayTeamSplit(meta.Category, meta.SeasonYear)
		modelToDisp := map[int16]string{}
		dispToModel := map[string]int16{}
		for _, it := range items {
			effectiveCtor := ""
			if needsSplit {
				dispID := strings.TrimSpace(it.DisplayTeamID)
				if dispID == "" {
					return meta, fmt.Sprintf("请选择 %d 赛季对应的涂装车队（模型车队 ID %d）", yr, it.TeamID)
				}
				if _, ok := constant.ValidateConstructorForYear(yr, dispID); !ok {
					return meta, fmt.Sprintf("所选涂装车队不属于 %d 赛季", yr)
				}
				if prev, exists := modelToDisp[it.TeamID]; exists && prev != dispID {
					return meta, "同一模型车队的槽位必须对应同一涂装车队"
				}
				if prevModel, exists := dispToModel[dispID]; exists && prevModel != it.TeamID {
					return meta, "同一涂装包内不同的模型车队不能配对同一涂装车队"
				}
				modelToDisp[it.TeamID] = dispID
				dispToModel[dispID] = it.TeamID
				effectiveCtor = dispID
			} else {
				effectiveCtor = constant.ModelTeamToHistoryConstructorID[it.TeamID]
			}

			if it.SlotType == "helmet_1" || it.SlotType == "helmet_2" {
				if strings.TrimSpace(it.DriverID) == "" {
					return meta, fmt.Sprintf("请为头盔槽位（%s）选择对应的车手", constant.SlotLabel(it.SlotType))
				}
				if _, ok := constant.ValidateDriverForSlot(yr, effectiveCtor, strings.TrimSpace(it.DriverID)); !ok {
					return meta, fmt.Sprintf("所选车手与 %d 赛季该车队不匹配", yr)
				}
			}
		}
	}

	return meta, ""
}

// RebuildPackSearchTextTx recomputes livery_packs.search_text inside an active transaction.
func RebuildPackSearchTextTx(ctx context.Context, tx pgx.Tx, packID uuid.UUID) error {
	var title string
	var year *int16
	var gpName, gpSlug *string
	var ownerName string
	err := tx.QueryRow(ctx, `
		SELECT p.title, p.season_year, g.gp_name, g.gp_slug, COALESCE(u.username, '')
		FROM livery_packs p
		LEFT JOIN livery_gp_catalog g ON g.id = p.gp_id
		LEFT JOIN users u ON u.id = p.owner_user_id
		WHERE p.id = $1
	`, packID).Scan(&title, &year, &gpName, &gpSlug, &ownerName)
	if err != nil {
		return err
	}

	tokens := make([]string, 0, 64)
	seen := make(map[string]struct{}, 64)
	addToken := func(s string) {
		for _, part := range strings.Fields(strings.TrimSpace(s)) {
			low := strings.ToLower(part)
			if low == "" {
				continue
			}
			if _, ok := seen[low]; !ok {
				seen[low] = struct{}{}
				tokens = append(tokens, part)
			}
		}
	}

	addToken(title)
	if year != nil {
		addToken(fmt.Sprintf("%d", *year))
	}
	if gpName != nil {
		addToken(*gpName)
	}
	if gpSlug != nil {
		addToken(*gpSlug)
	}
	addToken(ownerName)

	rows, err := tx.Query(ctx, `
		SELECT i.team_id, i.slot_type, i.canonical_name, i.display_team_name, i.display_team_id, i.driver_name, i.driver_id, COALESCE(u.username, '')
		FROM livery_items i
		LEFT JOIN users u ON u.id = i.author_user_id
		WHERE i.pack_id = $1
	`, packID)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var teamID int16
		var slotType, canon, dispTeamName, dispTeamID, drvName, drvID, author string
		if err := rows.Scan(&teamID, &slotType, &canon, &dispTeamName, &dispTeamID, &drvName, &drvID, &author); err != nil {
			return err
		}
		addToken(author)
		addToken(constant.BuildTeamSearchText(teamID, slotType, canon))
		if dispTeamName != "" {
			addToken(dispTeamName)
		}
		if dispTeamID != "" {
			addToken(dispTeamID)
		}
		if drvName != "" {
			addToken(drvName)
		}
		if drvID != "" {
			addToken(drvID)
		}
	}

	_, err = tx.Exec(ctx, `
		UPDATE livery_packs
		SET search_text = $2
		WHERE id = $1
	`, packID, strings.Join(tokens, " "))
	return err
}

// ComputePackEraFromItemsTx recalculates livery_packs.era after items merge/update (especially for fictional packs).
func ComputePackEraFromItemsTx(ctx context.Context, tx pgx.Tx, packID uuid.UUID) (*int16, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT era FROM livery_items WHERE pack_id = $1 ORDER BY era ASC`, packID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var eras []int16
	for rows.Next() {
		var e int16
		if err := rows.Scan(&e); err == nil {
			eras = append(eras, e)
		}
	}
	if len(eras) == 1 {
		v := eras[0]
		return &v, nil
	}
	return nil, nil
}

// FormatCooldownSummary renders user-friendly ban/cooldown state text.
func FormatCooldownSummary(paddockBanned, liveryBanned bool, banUntil *time.Time, reason string, now time.Time) (status string, remainingSec int64, message string) {
	if paddockBanned {
		if reason != "" {
			return "paddock_banned", -1, "账号已被全站封禁：" + reason
		}
		return "paddock_banned", -1, "账号已被全站封禁"
	}
	if liveryBanned {
		if reason != "" {
			return "livery_banned", -1, "涂装上传/审核权限已被永久封禁：" + reason
		}
		return "livery_banned", -1, "涂装上传/审核权限已被永久封禁"
	}
	if banUntil != nil && banUntil.After(now) {
		rem := int64(banUntil.Sub(now).Seconds())
		days := rem / 86400
		hours := (rem % 86400) / 3600
		var durStr string
		if days > 0 {
			durStr = fmt.Sprintf("%d 天 %d 小时", days, hours)
		} else {
			mins := max(int64(1), (rem%3600)/60)
			durStr = fmt.Sprintf("%d 小时 %d 分钟", hours, mins)
		}
		if reason != "" {
			return "cooldown", rem, fmt.Sprintf("涂装权限冷却中（剩余 %s）：%s", durStr, reason)
		}
		return "cooldown", rem, fmt.Sprintf("涂装权限冷却中（剩余 %s）", durStr)
	}
	return "active", 0, ""
}

// FormatFeedbackBanSummary renders user-friendly text-feedback ban/cooldown state text.
func FormatFeedbackBanSummary(paddockBanned, feedbackBanned bool, banUntil *time.Time, reason string, now time.Time) (status string, remainingSec int64, message string) {
	if paddockBanned {
		if reason != "" {
			return "paddock_banned", -1, "账号已被全站封禁：" + reason
		}
		return "paddock_banned", -1, "账号已被全站封禁"
	}
	if feedbackBanned {
		if reason != "" {
			return "feedback_banned", -1, "问题反馈功能已被永久封禁：" + reason
		}
		return "feedback_banned", -1, "问题反馈功能已被永久封禁"
	}
	if banUntil != nil && banUntil.After(now) {
		rem := int64(banUntil.Sub(now).Seconds())
		days := rem / 86400
		hours := (rem % 86400) / 3600
		var durStr string
		if days > 0 {
			durStr = fmt.Sprintf("%d 天 %d 小时", days, hours)
		} else {
			mins := max(int64(1), (rem%3600)/60)
			durStr = fmt.Sprintf("%d 小时 %d 分钟", hours, mins)
		}
		if reason != "" {
			return "feedback_cooldown", rem, fmt.Sprintf("问题反馈冷却中（剩余 %s）：%s", durStr, reason)
		}
		return "feedback_cooldown", rem, fmt.Sprintf("问题反馈冷却中（剩余 %s）", durStr)
	}
	return "active", 0, ""
}

// ParseStagedItemsJSON unmarshals livery_submissions.items_json.
func ParseStagedItemsJSON(raw []byte) ([]StagedSubmissionItem, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out []StagedSubmissionItem
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// SortStagedItems orders staged items deterministically by era, team_id, slot priority.
func SortStagedItems(items []StagedSubmissionItem) {
	slotRank := func(s string) int {
		switch s {
		case "livery":
			return 0
		case "suit":
			return 1
		case "helmet_1":
			return 2
		case "helmet_2":
			return 3
		default:
			return 9
		}
	}
	slices.SortFunc(items, func(a, b StagedSubmissionItem) int {
		if a.Era != b.Era {
			return int(a.Era - b.Era)
		}
		if a.TeamID != b.TeamID {
			return int(a.TeamID - b.TeamID)
		}
		return slotRank(a.SlotType) - slotRank(b.SlotType)
	})
	for i := range items {
		items[i].SortOrder = i
	}
}
