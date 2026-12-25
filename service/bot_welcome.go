package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const welcomeDocsURL = "https://paddock.takotsubo.cloud/docs"

const welcomeUnackedPrefix = "您尚未对新人提醒作出回应，无法使用任何指令。"

func formatWelcomeMessage(withAt bool, remaining int) string {
	body := fmt.Sprintf(
		"欢迎加入 CAMDA 交流群，请查看我们的官方文档中心，获取最新安装、使用教程，先认真阅读文档再进行操作，复制链接到浏览器打开：\n%s\n\n如已知晓请直接发送“我知道了”4 个字消除新人提醒（无需 @ 机器人或回复此消息），累计 3 次未发送将会被踢出群聊，当前剩余次数：%d",
		welcomeDocsURL, remaining,
	)
	if withAt {
		return "\n" + body
	}
	return body
}

func formatWelcomeBlockedMessage(remaining int) string {
	return welcomeUnackedPrefix + "\n\n" + formatWelcomeMessage(false, remaining)
}

func isWelcomeTargetGroup(ctx context.Context, pool *pgxpool.Pool, platform BotPlatform, chatID string) bool {
	key := "bot_welcome_groups"
	if platform == PlatformTelegram {
		key = "tg_welcome_chats"
	}
	raw, _ := model.GetConfig(ctx, pool, key)
	return slicesContains(splitCSV(raw), chatID)
}

func buildWelcomeResponse(platform BotPlatform, memberID, displayName, tgUsername string, withAt bool, remaining int) *BotResponse {
	if !withAt {
		return plainResp(formatWelcomeMessage(false, remaining))
	}
	if platform == PlatformQQ {
		text := fmt.Sprintf("<qqbot-at-user id=\"%s\" />%s", memberID, formatWelcomeMessage(true, remaining))
		return plainResp(text)
	}
	body := formatWelcomeMessage(true, remaining)
	var mentionSeg BotReplySegment
	mentionSeg.Type = SegMention
	if un := strings.TrimPrefix(strings.TrimSpace(tgUsername), "@"); un != "" {
		mentionSeg.Text = "@" + un
		mentionSeg.TelegramUsername = un
	} else {
		var tgID int64
		_, _ = fmt.Sscan(memberID, &tgID)
		label := strings.TrimSpace(displayName)
		if label == "" {
			label = memberID
		}
		mentionSeg.Text = "@" + label
		mentionSeg.TelegramID = tgID
	}
	segs := []BotReplySegment{mentionSeg, {Type: SegPlain, Text: body}}
	return &BotResponse{
		Text:     mentionSeg.Text + body,
		Segments: segs,
	}
}

// HandleNewMemberJoin records a newly joined member (only triggered by join events, never legacy members)
// and sends the initial @ welcome reminder with remaining=2 when chatID is enabled for welcome reminders.
func HandleNewMemberJoin(ctx context.Context, pool *pgxpool.Pool, platform BotPlatform, chatID, memberID, displayName, tgUsername string) *BotResponse {
	if chatID == "" || memberID == "" {
		return nil
	}
	if !isWelcomeTargetGroup(ctx, pool, platform, chatID) {
		return nil
	}
	_, err := pool.Exec(ctx, `
		INSERT INTO bot_new_members (platform, chat_id, member_id, display_name, tg_username, remaining, acked, joined_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, 2, FALSE, now(), now())
		ON CONFLICT (platform, chat_id, member_id) DO UPDATE
		SET display_name = EXCLUDED.display_name,
		    tg_username = EXCLUDED.tg_username,
		    remaining = 2,
		    acked = FALSE,
		    joined_at = now(),
		    updated_at = now()
	`, string(platform), chatID, memberID, strings.TrimSpace(displayName), strings.TrimPrefix(strings.TrimSpace(tgUsername), "@"))
	if err != nil {
		common.SysError("bot_welcome", "record new member failed: %v", err)
		return nil
	}
	return buildWelcomeResponse(platform, memberID, displayName, tgUsername, true, 2)
}

// HandleNewMemberLeave clears pending welcome state when a member leaves the group.
func HandleNewMemberLeave(ctx context.Context, pool *pgxpool.Pool, platform BotPlatform, chatID, memberID string) {
	if chatID == "" || memberID == "" {
		return
	}
	_, _ = pool.Exec(ctx, `
		DELETE FROM bot_new_members
		WHERE platform = $1 AND chat_id = $2 AND member_id = $3
	`, string(platform), chatID, memberID)
}

// NewMemberMessageOutcome describes the action taken on an inbound message from a tracked new member.
type NewMemberMessageOutcome struct {
	Handled    bool
	Acked      bool
	Reply      *BotResponse
	ShouldKick bool
}

// HandleNewMemberMessage evaluates whether a speaking member is an unacknowledged newcomer.
// Existing (non-tracked) members are ignored completely.
// When isCommand is true, the reminder prefixes welcomeUnackedPrefix to explain why the command was blocked;
// ordinary chatter receives the standard welcome reminder without the command-blocked prefix.
func HandleNewMemberMessage(ctx context.Context, pool *pgxpool.Pool, platform BotPlatform, chatID, memberID, rawText string, isCommand bool) NewMemberMessageOutcome {
	if chatID == "" || memberID == "" {
		return NewMemberMessageOutcome{}
	}
	var remaining int16
	var acked bool
	err := pool.QueryRow(ctx, `
		SELECT remaining, acked FROM bot_new_members
		WHERE platform = $1 AND chat_id = $2 AND member_id = $3
	`, string(platform), chatID, memberID).Scan(&remaining, &acked)
	if errors.Is(err, pgx.ErrNoRows) || err != nil || acked {
		return NewMemberMessageOutcome{}
	}

	if strings.TrimSpace(rawText) == "我知道了" {
		_, _ = pool.Exec(ctx, `
			UPDATE bot_new_members
			SET acked = TRUE, updated_at = now()
			WHERE platform = $1 AND chat_id = $2 AND member_id = $3
		`, string(platform), chatID, memberID)
		return NewMemberMessageOutcome{
			Handled: true,
			Acked:   true,
			Reply:   plainResp("新人提醒已消除。"),
		}
	}

	if remaining <= 0 {
		// Third failure -> remove record and trigger kick.
		_, _ = pool.Exec(ctx, `
			DELETE FROM bot_new_members
			WHERE platform = $1 AND chat_id = $2 AND member_id = $3
		`, string(platform), chatID, memberID)
		return NewMemberMessageOutcome{
			Handled:    true,
			ShouldKick: true,
		}
	}

	next := int(remaining) - 1
	_, _ = pool.Exec(ctx, `
		UPDATE bot_new_members
		SET remaining = $4, updated_at = now()
		WHERE platform = $1 AND chat_id = $2 AND member_id = $3
	`, string(platform), chatID, memberID, next)
	return NewMemberMessageOutcome{
		Handled: true,
		Reply:   buildNewMemberFollowUpReply(platform, memberID, next, isCommand),
	}
}

func buildNewMemberFollowUpReply(platform BotPlatform, memberID string, remaining int, isCommand bool) *BotResponse {
	if isCommand {
		return plainResp(formatWelcomeBlockedMessage(remaining))
	}
	return buildWelcomeResponse(platform, memberID, "", "", false, remaining)
}
