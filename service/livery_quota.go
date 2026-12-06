package service

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	DefaultLiveryMonthlyBaseQuotaMB    int64 = 200
	DefaultLiveryContribBonusMB        int64 = 20
	DefaultLiverySponsorBonusMBPerYuan int64 = 20
	bytesPerMiB                        int64 = 1024 * 1024
)

type quotaQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// LiveryQuotaConfig stores admin-adjustable monthly bandwidth rules (MiB).
type LiveryQuotaConfig struct {
	BaseQuotaMB           int64
	ContribBonusMB        int64
	SponsorBonusMBPerYuan int64
}

// UserLiveryQuota summarizes a user's monthly livery download allowance and usage.
type UserLiveryQuota struct {
	YearMonth             string `json:"year_month"`
	Unlimited             bool   `json:"unlimited"`
	BaseQuotaMB           int64  `json:"base_quota_mb"`
	ContribBonusMB        int64  `json:"contrib_bonus_mb"`
	SponsorBonusMBPerYuan int64  `json:"sponsor_bonus_mb_per_yuan"`
	BaseBytes             int64  `json:"base_bytes"`
	ContribCount          int64  `json:"contrib_count"`
	ContribBonusBytes     int64  `json:"contrib_bonus_bytes"`
	SponsorTotalCents     int64  `json:"sponsor_total_cents"`
	SponsorBonusBytes     int64  `json:"sponsor_bonus_bytes"`
	LimitBytes            int64  `json:"limit_bytes"`
	UsedBytes             int64  `json:"used_bytes"`
	RemainingBytes        int64  `json:"remaining_bytes"`
}

// CurrentLiveryQuotaMonth returns YYYY-MM in Beijing time (resets on the 1st 00:00 CST).
func CurrentLiveryQuotaMonth(now time.Time) string {
	return now.In(common.BeijingTZ).Format("2006-01")
}

// LoadLiveryQuotaConfig reads configurable monthly quota & bonus rates from configs.
func LoadLiveryQuotaConfig(ctx context.Context, q quotaQuerier) LiveryQuotaConfig {
	cfg := LiveryQuotaConfig{
		BaseQuotaMB:           DefaultLiveryMonthlyBaseQuotaMB,
		ContribBonusMB:        DefaultLiveryContribBonusMB,
		SponsorBonusMBPerYuan: DefaultLiverySponsorBonusMBPerYuan,
	}
	if q == nil {
		return cfg
	}
	rows, err := q.Query(ctx, `
		SELECT key, value FROM configs
		WHERE key = ANY($1)
	`, []string{
		"livery_monthly_base_quota_mb",
		"livery_contrib_bonus_mb",
		"livery_sponsor_bonus_mb_per_yuan",
	})
	if err != nil {
		return cfg
	}
	defer rows.Close()
	vals := make(map[string]string, 3)
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			vals[k] = v
		}
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(vals["livery_monthly_base_quota_mb"]), 10, 64); err == nil && v >= 1 {
		cfg.BaseQuotaMB = v
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(vals["livery_contrib_bonus_mb"]), 10, 64); err == nil && v >= 0 {
		cfg.ContribBonusMB = v
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(vals["livery_sponsor_bonus_mb_per_yuan"]), 10, 64); err == nil && v >= 0 {
		cfg.SponsorBonusMBPerYuan = v
	}
	return cfg
}

// CalcSponsorBonusBytes converts sponsorship amount in CNY cents (2 decimal places) to permanent monthly bonus bytes.
func CalcSponsorBonusBytes(amountCents int, bonusMBPerYuan int64) int64 {
	if amountCents <= 0 || bonusMBPerYuan <= 0 {
		return 0
	}
	return (int64(amountCents)*bonusMBPerYuan*bytesPerMiB + 50) / 100
}

// ComputeUserLiveryQuota calculates a user's current month allowance, contributions, sponsorship grants, and usage.
func ComputeUserLiveryQuota(ctx context.Context, q quotaQuerier, userID uuid.UUID, isModerator bool, now time.Time) (*UserLiveryQuota, error) {
	cfg := LoadLiveryQuotaConfig(ctx, q)
	ym := CurrentLiveryQuotaMonth(now)

	var contribCount int64
	_ = q.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM livery_submissions
		WHERE submitter_id = $1
		  AND status = 'approved'
		  AND jsonb_array_length(items_json) > 0
	`, userID).Scan(&contribCount)

	var sponsorTotalCents, sponsorBonusBytes int64
	_ = q.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount_cents), 0)::bigint,
		       COALESCE(SUM(bonus_bytes), 0)::bigint
		FROM user_livery_sponsor_grants
		WHERE user_id = $1
	`, userID).Scan(&sponsorTotalCents, &sponsorBonusBytes)

	var usedBytes int64
	_ = q.QueryRow(ctx, `
		SELECT COALESCE(used_bytes, 0)::bigint
		FROM user_livery_quota_usage
		WHERE user_id = $1 AND year_month = $2
	`, userID, ym).Scan(&usedBytes)

	baseBytes := cfg.BaseQuotaMB * bytesPerMiB
	contribBonusBytes := contribCount * cfg.ContribBonusMB * bytesPerMiB
	limitBytes := baseBytes + contribBonusBytes + sponsorBonusBytes
	rem := max(int64(0), limitBytes-usedBytes)
	if isModerator {
		rem = limitBytes
	}

	return &UserLiveryQuota{
		YearMonth:             ym,
		Unlimited:             isModerator,
		BaseQuotaMB:           cfg.BaseQuotaMB,
		ContribBonusMB:        cfg.ContribBonusMB,
		SponsorBonusMBPerYuan: cfg.SponsorBonusMBPerYuan,
		BaseBytes:             baseBytes,
		ContribCount:          contribCount,
		ContribBonusBytes:     contribBonusBytes,
		SponsorTotalCents:     sponsorTotalCents,
		SponsorBonusBytes:     sponsorBonusBytes,
		LimitBytes:            limitBytes,
		UsedBytes:             usedBytes,
		RemainingBytes:        rem,
	}, nil
}
