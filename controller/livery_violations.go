package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func recordLiveryViolationTx(
	ctx context.Context,
	tx pgx.Tx,
	userID uuid.UUID,
	sourceType string,
	sourceID *uuid.UUID,
	reason string,
	penaltyKind string,
	penaltyDays int,
	actorName string,
) {
	pKind := strings.TrimSpace(penaltyKind)
	if pKind == "" || pKind == "none" {
		return
	}
	recID, _ := uuid.NewV7()
	_, _ = tx.Exec(ctx, `
		INSERT INTO livery_violation_records (
			id, user_id, source_type, source_id, reason, penalty_kind, penalty_days, actor_name
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`, recID, userID, sourceType, sourceID, strings.TrimSpace(reason), pKind, penaltyDays, strings.TrimSpace(actorName))
}

func formatViolationLine(createdAt time.Time, reason string, penaltyKind string, penaltyDays int) string {
	dateStr := createdAt.In(common.BeijingTZ).Format("2006-01-02")
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		cleanReason = "违反社区规范"
	}
	switch penaltyKind {
	case "cooldown":
		if penaltyDays <= 0 {
			penaltyDays = 3
		}
		return fmt.Sprintf("%s 因“%s”被判冷却涂装上传权限 %d 天", dateStr, cleanReason, penaltyDays)
	case "livery_ban":
		return fmt.Sprintf("%s 因“%s”被判永久封禁涂装上传权限", dateStr, cleanReason)
	case "paddock_ban":
		return fmt.Sprintf("%s 因“%s”被判全站封号", dateStr, cleanReason)
	case "feedback_cooldown":
		if penaltyDays <= 0 {
			penaltyDays = 3
		}
		return fmt.Sprintf("%s 因“%s”被判冷却问题反馈权限 %d 天", dateStr, cleanReason, penaltyDays)
	case "feedback_ban":
		return fmt.Sprintf("%s 因“%s”被判永久封禁问题反馈权限", dateStr, cleanReason)
	default:
		return fmt.Sprintf("%s 因“%s”收到违规处罚", dateStr, cleanReason)
	}
}

func loadUsersViolationSummaries(ctx context.Context, pool *pgxpool.Pool, userIDs []uuid.UUID) map[uuid.UUID][]string {
	out := make(map[uuid.UUID][]string, len(userIDs))
	if len(userIDs) == 0 {
		return out
	}
	uniq := make([]uuid.UUID, 0, len(userIDs))
	seen := make(map[uuid.UUID]struct{}, len(userIDs))
	for _, id := range userIDs {
		if id == uuid.Nil {
			continue
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return out
	}

	rows, err := pool.Query(ctx, `
		SELECT user_id, reason, penalty_kind, penalty_days, created_at
		FROM livery_violation_records
		WHERE user_id = ANY($1)
		  AND penalty_kind <> 'none'
		ORDER BY created_at DESC, id DESC
	`, uniq)
	if err != nil {
		return out
	}
	defer rows.Close()

	for rows.Next() {
		var uid uuid.UUID
		var reason, pKind string
		var pDays int
		var createdAt time.Time
		if err := rows.Scan(&uid, &reason, &pKind, &pDays, &createdAt); err != nil {
			continue
		}
		out[uid] = append(out[uid], formatViolationLine(createdAt, reason, pKind, pDays))
	}
	return out
}
