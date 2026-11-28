package model

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// AssistConfig represents raw normalized 5-dimensional assist settings attached to a lap.
type AssistConfig struct {
	PedalMode   *string `json:"pedal_mode,omitempty"`
	TCMode      *string `json:"tc_mode,omitempty"`
	TCStrength  *string `json:"tc_strength,omitempty"`
	ABSMode     *string `json:"abs_mode,omitempty"`
	ABSStrength *string `json:"abs_strength,omitempty"`
}

// Normalize sanitizes unknown tokens to nil while keeping "invalid" intact (per 0009 / PADDOCK_PLAN).
func (a *AssistConfig) Normalize() {
	a.PedalMode = normalizeToken(a.PedalMode, constant.ValidPedalModes)
	a.TCMode = normalizeToken(a.TCMode, constant.ValidAssistModes)
	a.TCStrength = normalizeToken(a.TCStrength, constant.ValidStrengths)
	a.ABSMode = normalizeToken(a.ABSMode, constant.ValidAssistModes)
	a.ABSStrength = normalizeToken(a.ABSStrength, constant.ValidStrengths)
}

func normalizeToken(v *string, allowed map[string]struct{}) *string {
	if v == nil {
		return nil
	}
	s := strings.TrimSpace(*v)
	if _, ok := allowed[s]; !ok {
		return nil
	}
	return &s
}

// DerivedBooleans computes the four best_laps flags and zero_assist status.
func (a AssistConfig) DerivedBooleans() (pedalLinear, tcOff, absOff, absLow, zeroAssist bool) {
	if a.PedalMode != nil && (*a.PedalMode == "single" || *a.PedalMode == "dual") {
		pedalLinear = true
	}
	if a.TCMode != nil && *a.TCMode == "custom" && a.TCStrength != nil && *a.TCStrength == "off" {
		tcOff = true
	}
	if a.ABSMode != nil && *a.ABSMode == "custom" && a.ABSStrength != nil {
		switch *a.ABSStrength {
		case "off":
			absOff = true
		case "weak":
			absLow = true
		}
	}
	zeroAssist = pedalLinear && tcOff && absOff
	return
}

// FormatPedalLabel translates raw pedal_mode into Chinese display label.
func FormatPedalLabel(v *string) string {
	if v == nil {
		return "缺失"
	}
	switch *v {
	case "off":
		return "原生按键"
	case "single":
		return "单踏板"
	case "dual":
		return "双踏板"
	case "invalid":
		return "无效"
	default:
		return "缺失"
	}
}

// FormatAssistDimLabel translates raw tc/abs mode+strength into exact Chinese display label.
// Empirically verified against live server JSON: default/stock -> "最高", weak -> "低", strong -> "高".
func FormatAssistDimLabel(mode, strength *string) string {
	if mode == nil {
		return "缺失"
	}
	switch *mode {
	case "invalid":
		return "无效"
	case "default":
		return "最高"
	case "custom":
		if strength == nil {
			return "缺失"
		}
		switch *strength {
		case "invalid":
			return "无效"
		case "off":
			return "关"
		case "weak":
			return "低"
		case "medium":
			return "中"
		case "strong":
			return "高"
		case "stock":
			return "最高"
		default:
			return "缺失"
		}
	default:
		return "缺失"
	}
}

// CarSetup holds the 13 continuous UI setup values for /v1/driver response ("setup": {...} without setup_ prefix).
type CarSetup struct {
	FrontWingAero   float32 `json:"front_wing_aero"`
	RearWingAero    float32 `json:"rear_wing_aero"`
	FrontRideHeight float32 `json:"front_ride_height"`
	RearRideHeight  float32 `json:"rear_ride_height"`
	BrakeBias       float32 `json:"brake_bias"`
	FrontStiffness  float32 `json:"front_stiffness"`
	RearStiffness   float32 `json:"rear_stiffness"`
	FrontRollbar    float32 `json:"front_rollbar"`
	RearRollbar     float32 `json:"rear_rollbar"`
	FrontCamber     float32 `json:"front_camber"`
	RearCamber      float32 `json:"rear_camber"`
	FrontToe        float32 `json:"front_toe"`
	RearToe         float32 `json:"rear_toe"`
}

// RawLapSetup holds optional setup_* fields uploaded via POST /v1/laps.
type RawLapSetup struct {
	SetupFrontWingAero   *float32 `json:"setup_front_wing_aero"`
	SetupRearWingAero    *float32 `json:"setup_rear_wing_aero"`
	SetupFrontRideHeight *float32 `json:"setup_front_ride_height"`
	SetupRearRideHeight  *float32 `json:"setup_rear_ride_height"`
	SetupBrakeBias       *float32 `json:"setup_brake_bias"`
	SetupFrontStiffness  *float32 `json:"setup_front_stiffness"`
	SetupRearStiffness   *float32 `json:"setup_rear_stiffness"`
	SetupFrontRollbar    *float32 `json:"setup_front_rollbar"`
	SetupRearRollbar     *float32 `json:"setup_rear_rollbar"`
	SetupFrontCamber     *float32 `json:"setup_front_camber"`
	SetupRearCamber      *float32 `json:"setup_rear_camber"`
	SetupFrontToe        *float32 `json:"setup_front_toe"`
	SetupRearToe         *float32 `json:"setup_rear_toe"`
}

// ExtractCompleteSetup returns nil if all missing, or a validated CarSetup if all 13 are finite numbers.
func (r RawLapSetup) ExtractCompleteSetup() (*CarSetup, error) {
	ptrs := []*float32{
		r.SetupFrontWingAero, r.SetupRearWingAero,
		r.SetupFrontRideHeight, r.SetupRearRideHeight,
		r.SetupBrakeBias,
		r.SetupFrontStiffness, r.SetupRearStiffness,
		r.SetupFrontRollbar, r.SetupRearRollbar,
		r.SetupFrontCamber, r.SetupRearCamber,
		r.SetupFrontToe, r.SetupRearToe,
	}
	present := 0
	for _, p := range ptrs {
		if p != nil {
			if math.IsNaN(float64(*p)) || math.IsInf(float64(*p), 0) {
				return nil, fmt.Errorf("车辆调教数值非法")
			}
			present++
		}
	}
	if present == 0 {
		return nil, nil
	}
	if present != len(ptrs) {
		return nil, fmt.Errorf("车辆调教字段不完整")
	}
	return &CarSetup{
		FrontWingAero:   *r.SetupFrontWingAero,
		RearWingAero:    *r.SetupRearWingAero,
		FrontRideHeight: *r.SetupFrontRideHeight,
		RearRideHeight:  *r.SetupRearRideHeight,
		BrakeBias:       *r.SetupBrakeBias,
		FrontStiffness:  *r.SetupFrontStiffness,
		RearStiffness:   *r.SetupRearStiffness,
		FrontRollbar:    *r.SetupFrontRollbar,
		RearRollbar:     *r.SetupRearRollbar,
		FrontCamber:     *r.SetupFrontCamber,
		RearCamber:      *r.SetupRearCamber,
		FrontToe:        *r.SetupFrontToe,
		RearToe:         *r.SetupRearToe,
	}, nil
}

// ValidateCarPair checks car_id (0..41) and car_era (0..1) paired semantics.
func ValidateCarPair(carID, carEra *int16) (*int16, *int16, error) {
	if carID == nil && carEra == nil {
		return nil, nil, nil
	}
	if carID == nil || carEra == nil {
		return nil, nil, fmt.Errorf("车型字段 car_id 与 car_era 必须成对出现")
	}
	if *carID < 0 || *carID > constant.MaxCarID || *carEra < 0 || *carEra > constant.MaxCarEra {
		return nil, nil, fmt.Errorf("车型参数超出合法范围")
	}
	return carID, carEra, nil
}

// Shared SQL predicates and scoring CTE matching PADDOCK_PLAN / PaddockGuide / score.rs:
// - base = ROUND(((cnt + 1 - rk) * 100.0) / cnt) (N=1 -> 100)
// - bonus_pct = pedal_linear(+10) + tc_off(+10) + (abs_off(+30) else abs_low(+10))  [max +50%]
// - bonus = CASE WHEN base > 0 AND bonus_pct > 0 THEN GREATEST(1, ROUND(base * bonus_pct / 100.0)) ELSE 0 END
// - pts = base + bonus
const (
	AssistMissingSQLExpr = `(pedal_mode IS NULL OR tc_mode IS NULL OR abs_mode IS NULL OR (tc_mode = 'custom' AND tc_strength IS NULL) OR (abs_mode = 'custom' AND abs_strength IS NULL))`

	AutoHiddenSQLExpr = `COALESCE((EXISTS (SELECT 1 FROM hidden_missing_laps h WHERE h.lap_id = l.id) OR (u.hidden_missing_at IS NOT NULL AND (l.pedal_mode IS NULL OR l.tc_mode IS NULL OR l.abs_mode IS NULL OR (l.tc_mode = 'custom' AND l.tc_strength IS NULL) OR (l.abs_mode = 'custom' AND l.abs_strength IS NULL)))), FALSE)`

	ScoredBestLapsCTE = `
		WITH ranked AS (
			SELECT
				user_id,
				gp_index,
				version_code,
				lap_ms,
				pedal_linear,
				tc_off,
				abs_off,
				abs_low,
				RANK() OVER (PARTITION BY gp_index, version_code ORDER BY lap_ms ASC) AS rk,
				COUNT(*) OVER (PARTITION BY gp_index, version_code) AS cnt
			FROM best_laps
			WHERE ($1::int IS NULL OR version_code = $1::int)
		),
		with_base AS (
			SELECT
				user_id,
				gp_index,
				version_code,
				ROUND(((cnt + 1 - rk)::numeric * 100.0) / GREATEST(cnt, 1)::numeric)::bigint AS base_pts,
				(
					CASE WHEN pedal_linear THEN 10 ELSE 0 END +
					CASE WHEN tc_off THEN 10 ELSE 0 END +
					CASE WHEN abs_off THEN 30 WHEN abs_low THEN 10 ELSE 0 END
				)::bigint AS bonus_pct,
				(pedal_linear AND tc_off AND abs_off) AS is_zero_assist
			FROM ranked
		),
		scored AS (
			SELECT
				user_id,
				gp_index,
				version_code,
				(
					base_pts +
					CASE WHEN base_pts > 0 AND bonus_pct > 0
						THEN GREATEST(1, ROUND((base_pts::numeric * bonus_pct::numeric) / 100.0)::bigint)
						ELSE 0
					END
				)::bigint AS pts,
				is_zero_assist
			FROM with_base
		)
	`
)

// Dim identifies one (gp_index, version_code) cell to recalculate best_laps and records for.
type Dim struct {
	GPIndex     int16
	VersionCode int32
}

// RecalcDimsTx recomputes best_laps and records for every impacted (gp_index, version_code) dimension.
func RecalcDimsTx(ctx context.Context, tx pgx.Tx, dims []Dim) error {
	seen := make(map[Dim]struct{}, len(dims))
	tracks := make(map[int16]struct{}, len(dims))
	for _, d := range dims {
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		tracks[d.GPIndex] = struct{}{}

		if _, err := tx.Exec(ctx, `
			DELETE FROM best_laps WHERE gp_index = $1 AND version_code = $2
		`, d.GPIndex, d.VersionCode); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO best_laps (user_id, gp_index, version_code, lap_ms, updated_at, pedal_linear, tc_off, abs_off, abs_low)
			SELECT DISTINCT ON (l.user_id)
				l.user_id,
				l.gp_index,
				l.version_code,
				l.lap_ms,
				l.created_at,
				COALESCE(l.pedal_mode IN ('single', 'dual'), FALSE),
				COALESCE(l.tc_mode = 'custom' AND l.tc_strength = 'off', FALSE),
				COALESCE(l.abs_mode = 'custom' AND l.abs_strength = 'off', FALSE),
				COALESCE(l.abs_mode = 'custom' AND l.abs_strength = 'weak', FALSE)
			FROM laps l
			JOIN users u ON u.id = l.user_id
			WHERE l.gp_index = $1
			  AND l.version_code = $2
			  AND NOT %s
			ORDER BY l.user_id, l.lap_ms ASC, l.created_at ASC, l.id ASC
		`, AutoHiddenSQLExpr), d.GPIndex, d.VersionCode); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `
			DELETE FROM records WHERE gp_index = $1 AND kind = 'version' AND version_code = $2
		`, d.GPIndex, d.VersionCode); err != nil {
			return err
		}

		var vUserID uuid.UUID
		var vLapMs int32
		err := tx.QueryRow(ctx, `
			SELECT user_id, lap_ms
			FROM best_laps
			WHERE gp_index = $1 AND version_code = $2
			ORDER BY lap_ms ASC, updated_at ASC
			LIMIT 1
		`, d.GPIndex, d.VersionCode).Scan(&vUserID, &vLapMs)
		if err == nil {
			if _, err := tx.Exec(ctx, `
				INSERT INTO records (gp_index, kind, version_code, lap_ms, user_id, updated_at)
				VALUES ($1, 'version', $2, $3, $4, now())
			`, d.GPIndex, d.VersionCode, vLapMs, vUserID); err != nil {
				return err
			}
		} else if err != pgx.ErrNoRows {
			return err
		}
	}

	for gp := range tracks {
		if _, err := tx.Exec(ctx, `
			DELETE FROM records WHERE gp_index = $1 AND kind = 'alltime' AND version_code = 0
		`, gp); err != nil {
			return err
		}
		var aUserID uuid.UUID
		var aLapMs int32
		err := tx.QueryRow(ctx, `
			SELECT user_id, lap_ms
			FROM best_laps
			WHERE gp_index = $1
			ORDER BY lap_ms ASC, updated_at ASC
			LIMIT 1
		`, gp).Scan(&aUserID, &aLapMs)
		if err == nil {
			if _, err := tx.Exec(ctx, `
				INSERT INTO records (gp_index, kind, version_code, lap_ms, user_id, updated_at)
				VALUES ($1, 'alltime', 0, $2, $3, now())
			`, gp, aLapMs, aUserID); err != nil {
				return err
			}
		} else if err != pgx.ErrNoRows {
			return err
		}
	}
	return nil
}

// AvatarURL builds avatar URL using direct OSS public base when present or /v1/avatar proxy otherwise.
func AvatarURL(userID uuid.UUID, avatarKey *string, avatarVersion int64, ossPublicBase string) string {
	if avatarKey == nil || *avatarKey == "" {
		return ""
	}
	if ossPublicBase != "" {
		return fmt.Sprintf("%s/avatars/%s/%d.jpg", strings.TrimRight(ossPublicBase, "/"), userID.String(), avatarVersion)
	}
	return fmt.Sprintf("/v1/avatar/%s?v=%d", userID.String(), avatarVersion)
}

// ComputeTrackPoints computes exact Paddock track points matching ScoredBestLapsCTE.
func ComputeTrackPoints(rank, totalPlayers int64, pedalLinear, tcOff, absOff, absLow bool) int64 {
	var base int64
	if totalPlayers <= 1 {
		base = 100
	} else {
		base = int64(math.Round(float64(totalPlayers+1-rank) * 100.0 / float64(totalPlayers)))
	}
	var bonusPct int64
	if pedalLinear {
		bonusPct += 10
	}
	if tcOff {
		bonusPct += 10
	}
	if absOff {
		bonusPct += 30
	} else if absLow {
		bonusPct += 10
	}
	var bonus int64
	if base > 0 && bonusPct > 0 {
		bonus = max(1, int64(math.Round(float64(base)*float64(bonusPct)/100.0)))
	}
	return base + bonus
}
