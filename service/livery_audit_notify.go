package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	auditSnapshotConfigKey = "bot_last_audit_snapshot"
	auditLastSentConfigKey = "bot_last_audit_sent_at"
	auditRepeatInterval    = 30 * time.Minute
)

var (
	auditNotifyMu    sync.Mutex
	auditNotifyTimer *time.Timer
)

// ScheduleLiveryAuditNotify debounces audit-queue change notifications (3s) so bursts emit a single digest.
// Only QQ audit target groups (bot_audit_groups) receive this notification; Telegram is intentionally excluded.
func ScheduleLiveryAuditNotify(pool *pgxpool.Pool) {
	if pool == nil {
		return
	}
	auditNotifyMu.Lock()
	defer auditNotifyMu.Unlock()
	if auditNotifyTimer != nil {
		auditNotifyTimer.Stop()
	}
	auditNotifyTimer = time.AfterFunc(3*time.Second, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		dispatchLiveryAuditDigest(ctx, pool, false)
	})
}

// StartLiveryAuditReminderLoop periodically checks whether the pending audit queue has stayed
// non-empty and unchanged for 30 minutes, and re-sends the digest when due. Any change resets the timer.
func StartLiveryAuditReminderLoop(ctx context.Context, pool *pgxpool.Pool) {
	if pool == nil {
		return
	}
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tickCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			dispatchLiveryAuditDigest(tickCtx, pool, true)
			cancel()
		}
	}
}

func truncateRunesWithEllipsis(s string, maxRunes int) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxRunes <= 0 || utf8.RuneCountInString(cleaned) <= maxRunes {
		return cleaned
	}
	runes := []rune(cleaned)
	return string(runes[:maxRunes]) + "……"
}

// FormatLiveryAuditDigest formats pending livery submissions and feedbacks per user-specified contract.
func FormatLiveryAuditDigest(subTitles []string, issueSummaries []string) string {
	if len(subTitles) == 0 && len(issueSummaries) == 0 {
		return "涂装审核与问题反馈均已处理完毕，当前待审列表为空。"
	}
	var sections []string
	if len(subTitles) > 0 {
		lines := make([]string, 0, len(subTitles)+1)
		lines = append(lines, "当前待审涂装：")
		for i, t := range subTitles {
			title := strings.TrimSpace(t)
			if title == "" {
				title = "未命名提交"
			}
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, title))
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	if len(issueSummaries) > 0 {
		lines := make([]string, 0, len(issueSummaries)+1)
		lines = append(lines, "当前待处理问题：")
		for i, raw := range issueSummaries {
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, truncateRunesWithEllipsis(raw, 20)))
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	return strings.Join(sections, "\n\n")
}

func dispatchLiveryAuditDigest(ctx context.Context, pool *pgxpool.Pool, allowRepeat bool) {
	groupsRaw, _ := model.GetConfig(ctx, pool, "bot_audit_groups")
	groups := splitCSV(groupsRaw)
	if len(groups) == 0 {
		return
	}

	var subIDs []string
	var subTitles []string
	if rows, err := pool.Query(ctx, `
		SELECT id::text, COALESCE(meta_json->>'title', '')
		FROM livery_submissions
		WHERE status IN ('pending', 'claimed')
		ORDER BY created_at ASC, id ASC
	`); err == nil {
		for rows.Next() {
			var id, title string
			if rows.Scan(&id, &title) == nil {
				subIDs = append(subIDs, id)
				subTitles = append(subTitles, title)
			}
		}
		rows.Close()
	}

	var fbIDs []string
	var fbSummaries []string
	if rows, err := pool.Query(ctx, `
		SELECT id::text, feedback_type, content, pack_title
		FROM livery_feedbacks
		WHERE source = 'user' AND status IN ('pending', 'claimed')
		ORDER BY created_at ASC, id ASC
	`); err == nil {
		for rows.Next() {
			var id, fbType, content, packTitle string
			if rows.Scan(&id, &fbType, &content, &packTitle) == nil {
				fbIDs = append(fbIDs, id)
				if fbType == "sponsor_proof" {
					if strings.TrimSpace(content) != "" {
						fbSummaries = append(fbSummaries, "赞助提额："+content)
					} else {
						fbSummaries = append(fbSummaries, "赞助提额审核")
					}
				} else if strings.TrimSpace(content) != "" {
					fbSummaries = append(fbSummaries, content)
				} else {
					fbSummaries = append(fbSummaries, packTitle)
				}
			}
		}
		rows.Close()
	}

	h := sha256.New()
	h.Write([]byte("subs:"))
	h.Write([]byte(strings.Join(subIDs, ",")))
	h.Write([]byte("|fbs:"))
	h.Write([]byte(strings.Join(fbIDs, ",")))
	sig := hex.EncodeToString(h.Sum(nil))

	prevSig, _ := model.GetConfig(ctx, pool, auditSnapshotConfigKey)
	isEmpty := len(subIDs) == 0 && len(fbIDs) == 0
	now := time.Now()
	nowSec := strconv.FormatInt(now.Unix(), 10)

	if prevSig == sig {
		if !allowRepeat || isEmpty {
			return
		}
		lastSentRaw, _ := model.GetConfig(ctx, pool, auditLastSentConfigKey)
		lastSentUnix, parseErr := strconv.ParseInt(strings.TrimSpace(lastSentRaw), 10, 64)
		if parseErr != nil || lastSentUnix <= 0 {
			// Seed timer baseline so the first repeat fires 30 minutes from now.
			_ = model.SetConfig(ctx, pool, auditLastSentConfigKey, nowSec)
			return
		}
		if now.Sub(time.Unix(lastSentUnix, 0)) < auditRepeatInterval {
			return
		}
		_ = model.SetConfig(ctx, pool, auditLastSentConfigKey, nowSec)
		msg := FormatLiveryAuditDigest(subTitles, fbSummaries)
		common.SysInfo("audit_notify", "repeating audit digest after 30m idle to %d QQ groups (subs=%d, fbs=%d)", len(groups), len(subTitles), len(fbSummaries))
		for _, gid := range groups {
			EnqueueQQDirect(gid, msg)
		}
		return
	}

	if prevSig == "" && isEmpty {
		// Avoid emitting an "empty" message on brand-new initialization with nothing pending.
		_ = model.SetConfig(ctx, pool, auditSnapshotConfigKey, sig)
		_ = model.SetConfig(ctx, pool, auditLastSentConfigKey, nowSec)
		return
	}

	_ = model.SetConfig(ctx, pool, auditSnapshotConfigKey, sig)
	_ = model.SetConfig(ctx, pool, auditLastSentConfigKey, nowSec)
	msg := FormatLiveryAuditDigest(subTitles, fbSummaries)
	common.SysInfo("audit_notify", "dispatching audit digest to %d QQ groups (subs=%d, fbs=%d)", len(groups), len(subTitles), len(fbSummaries))
	for _, gid := range groups {
		EnqueueQQDirect(gid, msg)
	}
}
