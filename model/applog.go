package model

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AppLogEntry matches app_logs table rows returned to admin logs UI.
type AppLogEntry struct {
	ID        int64           `json:"id"`
	CreatedAt string          `json:"created_at"`
	Level     string          `json:"level"`
	Category  string          `json:"category"`
	Event     string          `json:"event"`
	Actor     string          `json:"actor"`
	Message   string          `json:"message"`
	Detail    json.RawMessage `json:"detail"`
}

// WriteAppLog inserts one business audit log entry asynchronously/best-effort.
func WriteAppLog(pool *pgxpool.Pool, level, category, event, actor, message string, detail any) {
	if pool == nil {
		return
	}
	raw, err := json.Marshal(detail)
	if err != nil || string(raw) == "null" {
		raw = []byte("{}")
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, `
			INSERT INTO app_logs (level, category, event, actor, message, detail)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb)
		`, level, category, event, actor, message, string(raw)); err != nil {
			common.SysWarn("applog", "insert app_log failed (%s/%s): %v", category, event, err)
		}
	}()
}

// WriteAppLogSync writes synchronously inside a request context.
func WriteAppLogSync(ctx context.Context, pool *pgxpool.Pool, level, category, event, actor, message string, detail any) error {
	raw, err := json.Marshal(detail)
	if err != nil || string(raw) == "null" {
		raw = []byte("{}")
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO app_logs (level, category, event, actor, message, detail)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb)
	`, level, category, event, actor, message, string(raw))
	return err
}

// WriteAppLogTx writes atomically inside an open transaction.
func WriteAppLogTx(ctx context.Context, tx pgx.Tx, level, category, event, actor, message string, detail any) error {
	raw, err := json.Marshal(detail)
	if err != nil || string(raw) == "null" {
		raw = []byte("{}")
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO app_logs (level, category, event, actor, message, detail)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb)
	`, level, category, event, actor, message, string(raw))
	return err
}

// PurgeExpiredAppLogs deletes business audit entries older than AppLogRetentionDays (90 days).
func PurgeExpiredAppLogs(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	tag, err := pool.Exec(ctx, `
		DELETE FROM app_logs
		WHERE created_at < now() - ($1 * interval '1 day')
	`, constant.AppLogRetentionDays)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// AppLogFilter captures admin log list filtering.
type AppLogFilter struct {
	Level    string
	Category string
	Keyword  string
	Limit    int
	Offset   int
}

// QueryAppLogs fetches filtered paginated app_logs and total count.
func QueryAppLogs(ctx context.Context, pool *pgxpool.Pool, f AppLogFilter) ([]AppLogEntry, int64, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	if f.Offset < 0 {
		f.Offset = 0
	}

	var conds []string
	var args []any
	argPos := 1

	if v := strings.TrimSpace(f.Level); v != "" {
		conds = append(conds, fmt.Sprintf("level = $%d", argPos))
		args = append(args, v)
		argPos++
	}
	if v := strings.TrimSpace(f.Category); v != "" {
		conds = append(conds, fmt.Sprintf("category = $%d", argPos))
		args = append(args, v)
		argPos++
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		like := "%" + kw + "%"
		conds = append(conds, fmt.Sprintf("(message ILIKE $%d OR event ILIKE $%d OR actor ILIKE $%d OR detail::text ILIKE $%d)", argPos, argPos, argPos, argPos))
		args = append(args, like)
		argPos++
	}

	whereSQL := ""
	if len(conds) > 0 {
		whereSQL = "WHERE " + strings.Join(conds, " AND ")
	}

	var total int64
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM app_logs "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	queryArgs := append(args, f.Limit, f.Offset)
	rows, err := pool.Query(ctx, fmt.Sprintf(`
		SELECT id, created_at, level, category, event, actor, message, detail::text
		FROM app_logs
		%s
		ORDER BY created_at DESC, id DESC
		LIMIT $%d OFFSET $%d
	`, whereSQL, argPos, argPos+1), queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	entries := make([]AppLogEntry, 0, f.Limit)
	for rows.Next() {
		var (
			id        int64
			createdAt time.Time
			level     string
			category  string
			event     string
			actor     string
			message   string
			detailStr string
		)
		if err := rows.Scan(&id, &createdAt, &level, &category, &event, &actor, &message, &detailStr); err != nil {
			return nil, 0, err
		}
		entries = append(entries, AppLogEntry{
			ID:        id,
			CreatedAt: common.FormatBeijingFull(createdAt),
			Level:     level,
			Category:  category,
			Event:     event,
			Actor:     actor,
			Message:   message,
			Detail:    json.RawMessage(detailStr),
		})
	}
	return entries, total, rows.Err()
}
