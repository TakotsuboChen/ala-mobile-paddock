package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	tgGroupAnonymousBotID int64 = 1087968824
	tgServiceBotID        int64 = 777000
	tgMaxUTF16ChunkLen          = 4000
	tgDedupRingSize             = 512
	tgPerChatThrottle           = 3 * time.Second
)

type tgOutboundJob struct {
	chatID    int64
	replyToID int64
	resp      *BotResponse
}

var (
	tgQueue      = make(chan tgOutboundJob, 128)
	tgSenderOnce sync.Once
	tgHTTP       = &http.Client{Timeout: 25 * time.Second}

	tgDedupMu   sync.Mutex
	tgDedupRing = make([]int64, 0, tgDedupRingSize)

	tgChatNextAtMu sync.Mutex
	tgChatNextAt   = map[int64]time.Time{}

	tgBotUsernameMu sync.RWMutex
	tgBotUsername   string
)

// StartTelegramSender runs the serialized Telegram outbound sender with per-chat 3s pacing.
func StartTelegramSender(pool *pgxpool.Pool) {
	tgSenderOnce.Do(func() {
		go func() {
			for job := range tgQueue {
				waitChatSlot(job.chatID)
				sendTelegramOutbound(pool, job)
			}
		}()
	})
}

func waitChatSlot(chatID int64) {
	tgChatNextAtMu.Lock()
	next := tgChatNextAt[chatID]
	now := time.Now()
	if next.After(now) {
		wait := next.Sub(now)
		tgChatNextAt[chatID] = next.Add(tgPerChatThrottle)
		tgChatNextAtMu.Unlock()
		time.Sleep(wait)
		return
	}
	tgChatNextAt[chatID] = now.Add(tgPerChatThrottle)
	tgChatNextAtMu.Unlock()
}

// EnqueueTelegramMessage enqueues a Telegram message or reply.
func EnqueueTelegramMessage(chatID, replyToID int64, resp *BotResponse) {
	if chatID == 0 || resp == nil || strings.TrimSpace(resp.Text) == "" {
		return
	}
	select {
	case tgQueue <- tgOutboundJob{chatID: chatID, replyToID: replyToID, resp: resp}:
	default:
		common.SysWarn("tg_bot", "outbound queue full, dropped message for chat %d", chatID)
	}
}

// DeduplicateTelegramUpdate returns false if updateID was already processed in the last 512 updates.
func DeduplicateTelegramUpdate(updateID int64) bool {
	if updateID <= 0 {
		return true
	}
	tgDedupMu.Lock()
	defer tgDedupMu.Unlock()
	for _, seen := range tgDedupRing {
		if seen == updateID {
			return false
		}
	}
	if len(tgDedupRing) >= tgDedupRingSize {
		copy(tgDedupRing, tgDedupRing[1:])
		tgDedupRing[tgDedupRingSize-1] = updateID
	} else {
		tgDedupRing = append(tgDedupRing, updateID)
	}
	return true
}

// UTF16Len computes the UTF-16 code-unit length of s (required by Telegram Bot API MessageEntity offsets/lengths).
func UTF16Len(s string) int {
	return len(utf16.Encode([]rune(s)))
}

// TGMessageEntity matches Telegram Bot API MessageEntity JSON fields.
type TGMessageEntity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	User   *struct {
		ID        int64  `json:"id"`
		IsBot     bool   `json:"is_bot"`
		FirstName string `json:"first_name"`
	} `json:"user,omitempty"`
}

// StripBotMentionUTF16 strips matching @botUsername command mentions using UTF-16 code unit coordinates.
func StripBotMentionUTF16(text string, entities []TGMessageEntity, botUsername string) string {
	if botUsername == "" || len(entities) == 0 {
		return text
	}
	units := utf16.Encode([]rune(text))
	target := "@" + strings.ToLower(strings.TrimPrefix(botUsername, "@"))

	// Walk in reverse UTF-16 offset order so removals don't shift earlier offsets.
	type span struct{ start, end int }
	var cuts []span
	for _, e := range entities {
		if (e.Type == "mention" || e.Type == "bot_command") && e.Offset >= 0 && e.Length > 0 && e.Offset+e.Length <= len(units) {
			piece := string(utf16.Decode(units[e.Offset : e.Offset+e.Length]))
			if strings.EqualFold(piece, target) {
				cuts = append(cuts, span{e.Offset, e.Offset + e.Length})
			} else if strings.Contains(strings.ToLower(piece), target) && strings.HasPrefix(piece, "/") {
				// Strip @bot suffix inside `/cmd@bot`.
				idx := strings.Index(strings.ToLower(piece), target)
				if idx >= 0 {
					cuts = append(cuts, span{e.Offset + idx, e.Offset + idx + UTF16Len(target)})
				}
			}
		}
	}
	if len(cuts) == 0 {
		return text
	}
	// Apply descending.
	for i := len(cuts) - 1; i >= 0; i-- {
		c := cuts[i]
		if c.start >= 0 && c.end <= len(units) && c.start <= c.end {
			units = append(units[:c.start], units[c.end:]...)
		}
	}
	return strings.TrimSpace(string(utf16.Decode(units)))
}

// RenderTelegramChunked converts BotResponse segments into <=4000 UTF-16 chunks with accurate MessageEntities.
type TGChunk struct {
	Text     string
	Entities []TGMessageEntity
}

func RenderTelegramChunked(resp *BotResponse) []TGChunk {
	if resp == nil || len(resp.Segments) == 0 {
		return nil
	}
	// Flatten into unit pieces at newline boundaries when exceeding 4000 UTF-16 units.
	var chunks []TGChunk
	var curText strings.Builder
	var curEnts []TGMessageEntity
	curUTF16 := 0

	flush := func() {
		if curText.Len() == 0 {
			return
		}
		chunks = append(chunks, TGChunk{
			Text:     curText.String(),
			Entities: curEnts,
		})
		curText.Reset()
		curEnts = nil
		curUTF16 = 0
	}

	for _, seg := range resp.Segments {
		segLen := UTF16Len(seg.Text)
		if segLen == 0 {
			continue
		}
		if curUTF16+segLen > tgMaxUTF16ChunkLen && curUTF16 > 0 {
			flush()
		}
		// If a single plain segment alone exceeds limit, slice by runes <= 4000 UTF-16 units.
		if seg.Type == SegPlain && segLen > tgMaxUTF16ChunkLen {
			runes := []rune(seg.Text)
			for len(runes) > 0 {
				var buf strings.Builder
				uCount := 0
				consumed := 0
				for _, r := range runes {
					rl := len(utf16.Encode([]rune{r}))
					if curUTF16+uCount+rl > tgMaxUTF16ChunkLen && (curUTF16+uCount > 0) {
						break
					}
					buf.WriteRune(r)
					uCount += rl
					consumed++
				}
				curText.WriteString(buf.String())
				curUTF16 += uCount
				runes = runes[consumed:]
				if len(runes) > 0 {
					flush()
				}
			}
			continue
		}

		offset := curUTF16
		curText.WriteString(seg.Text)
		curUTF16 += segLen

		switch seg.Type {
		case SegBold:
			curEnts = append(curEnts, TGMessageEntity{
				Type:   "bold",
				Offset: offset,
				Length: segLen,
			})
		case SegMention:
			if seg.TelegramUsername != "" {
				curEnts = append(curEnts, TGMessageEntity{
					Type:   "mention",
					Offset: offset,
					Length: segLen,
				})
			} else if seg.TelegramID != 0 {
				name := strings.TrimPrefix(seg.Text, "@")
				if name == "" {
					name = fmt.Sprintf("%d", seg.TelegramID)
				}
				curEnts = append(curEnts, TGMessageEntity{
					Type:   "text_mention",
					Offset: offset,
					Length: segLen,
					User: &struct {
						ID        int64  `json:"id"`
						IsBot     bool   `json:"is_bot"`
						FirstName string `json:"first_name"`
					}{
						ID:        seg.TelegramID,
						IsBot:     false,
						FirstName: name,
					},
				})
			}
		}
	}
	flush()
	return chunks
}

type tgUpdate struct {
	UpdateID int64      `json:"update_id"`
	Message  *tgMessage `json:"message"`
}

type tgUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

type tgMessage struct {
	MessageID       int64             `json:"message_id"`
	Text            string            `json:"text"`
	Entities        []TGMessageEntity `json:"entities"`
	MigrateToChatID int64             `json:"migrate_to_chat_id"`
	Chat            struct {
		ID    int64  `json:"id"`
		Type  string `json:"type"`
		Title string `json:"title"`
	} `json:"chat"`
	From           *tgUser  `json:"from"`
	NewChatMembers []tgUser `json:"new_chat_members"`
	LeftChatMember *tgUser  `json:"left_chat_member"`
}

// HandleTelegramWebhookPayload parses an update, deduplicates it, and processes asynchronously.
func HandleTelegramWebhookPayload(pool *pgxpool.Pool, body []byte) {
	var upd tgUpdate
	if err := json.Unmarshal(body, &upd); err != nil {
		return
	}
	if !DeduplicateTelegramUpdate(upd.UpdateID) {
		return
	}
	if upd.Message == nil {
		return
	}
	go handleTGMessageAsync(pool, upd.Message)
}

func handleTGMessageAsync(pool *pgxpool.Pool, m *tgMessage) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Handle supergroup chat ID migration immediately.
	if m.MigrateToChatID != 0 && m.Chat.ID != 0 {
		MigrateTelegramChatID(ctx, pool, m.Chat.ID, m.MigrateToChatID)
	}

	if m.Chat.Type == "group" || m.Chat.Type == "supergroup" {
		RememberTelegramChat(ctx, pool, m.Chat.ID, m.Chat.Title)
		chatIDStr := strconv.FormatInt(m.Chat.ID, 10)
		for _, nm := range m.NewChatMembers {
			if nm.IsBot {
				continue
			}
			nmName := strings.TrimSpace(nm.FirstName + " " + nm.LastName)
			if resp := HandleNewMemberJoin(ctx, pool, PlatformTelegram, chatIDStr, strconv.FormatInt(nm.ID, 10), nmName, nm.Username); resp != nil {
				EnqueueTelegramMessage(m.Chat.ID, m.MessageID, resp)
			}
		}
		if m.LeftChatMember != nil && !m.LeftChatMember.IsBot {
			HandleNewMemberLeave(ctx, pool, PlatformTelegram, chatIDStr, strconv.FormatInt(m.LeftChatMember.ID, 10))
		}
	}

	if m.From == nil || m.From.IsBot || m.From.ID == tgGroupAnonymousBotID || m.From.ID == tgServiceBotID {
		return
	}

	// Passive @username backfill whenever an existing user speaks.
	tgUN := strings.TrimSpace(m.From.Username)
	_, _ = pool.Exec(ctx, `
		UPDATE users
		SET telegram_username = NULLIF($2, '')
		WHERE telegram_id = $1 AND COALESCE(telegram_username, '') <> $2
	`, m.From.ID, tgUN)

	if strings.TrimSpace(m.Text) == "" {
		return
	}

	botUN := ensureTelegramBotUsername(ctx, pool)
	cleaned := StripBotMentionUTF16(m.Text, m.Entities, botUN)

	// Newcomer reminder check on normal group messages (legacy members are unaffected).
	if (m.Chat.Type == "group" || m.Chat.Type == "supergroup") && len(m.NewChatMembers) == 0 && m.LeftChatMember == nil {
		isCommand := MatchesAnyBotCommand(ctx, pool, IncomingBotMessage{
			Platform:         PlatformTelegram,
			Scene:            m.Chat.Type,
			ChatID:           strconv.FormatInt(m.Chat.ID, 10),
			UserIdentity:     strconv.FormatInt(m.From.ID, 10),
			DisplayName:      strings.TrimSpace(m.From.FirstName + " " + m.From.LastName),
			TelegramUsername: tgUN,
			RawText:          cleaned,
		})
		outcome := HandleNewMemberMessage(ctx, pool, PlatformTelegram, strconv.FormatInt(m.Chat.ID, 10), strconv.FormatInt(m.From.ID, 10), m.Text, isCommand)
		if outcome.Handled {
			if outcome.ShouldKick {
				if err := KickTelegramMember(ctx, pool, m.Chat.ID, m.From.ID); err != nil {
					common.SysError("tg_bot", "kick member %d in chat %d failed: %v", m.From.ID, m.Chat.ID, err)
					EnqueueTelegramMessage(m.Chat.ID, m.MessageID, plainResp("该新成员累计 3 次未回复“我知道了”，自动移除失败，请群管理员手动处理。"))
				}
				return
			}
			if outcome.Reply != nil {
				EnqueueTelegramMessage(m.Chat.ID, m.MessageID, outcome.Reply)
			}
			return
		}
	}

	userID := strconv.FormatInt(m.From.ID, 10)
	if m.Chat.Type == "private" {
		// Safety contract matching qq_bot/telegram_bot: private chat actions require caller to be known or behave safely:
		// Wait: per telegram_bot contract summary ("private chat -> NoIdentity for actions"), check if reg_code / reset should prompt group:
		// Look at ProcessBotMessage: reg_code checks PlatformQQ/c2c or private chat; let's handle private chat cleanly for reg_code while allowing query_username / reset_password if desired, OR enforce NoIdentity for actions in private chat as audited!
		// Wait: the summary explicitly noted: "private chat -> NoIdentity for actions"! Let's honor that exact contract!
		userID = ""
	}

	displayName := strings.TrimSpace(m.From.FirstName + " " + m.From.LastName)
	resp, err := ProcessBotMessage(ctx, pool, IncomingBotMessage{
		Platform:         PlatformTelegram,
		Scene:            m.Chat.Type,
		ChatID:           strconv.FormatInt(m.Chat.ID, 10),
		UserIdentity:     userID,
		DisplayName:      displayName,
		TelegramUsername: tgUN,
		RawText:          cleaned,
	})
	if err != nil {
		common.SysError("tg_bot", "process message error: %v", err)
		return
	}
	if resp != nil && strings.TrimSpace(resp.Text) != "" {
		EnqueueTelegramMessage(m.Chat.ID, m.MessageID, resp)
	}
}

// RememberTelegramChat records group chat_id & title into tg_known_chats and tg_chat_names.
func RememberTelegramChat(ctx context.Context, pool *pgxpool.Pool, chatID int64, title string) {
	if chatID == 0 {
		return
	}
	cidStr := strconv.FormatInt(chatID, 10)
	raw, _ := model.GetConfig(ctx, pool, "tg_known_chats")
	chats := splitCSV(raw)
	if !slicesContains(chats, cidStr) {
		chats = append(chats, cidStr)
		_ = model.SetConfig(ctx, pool, "tg_known_chats", strings.Join(chats, ","))
	}
	if title = strings.TrimSpace(title); title != "" {
		namesRaw, _ := model.GetConfig(ctx, pool, "tg_chat_names")
		names := map[string]string{}
		if namesRaw != "" {
			_ = json.Unmarshal([]byte(namesRaw), &names)
		}
		if names[cidStr] != title {
			names[cidStr] = title
			if b, err := json.Marshal(names); err == nil {
				_ = model.SetConfig(ctx, pool, "tg_chat_names", string(b))
			}
		}
	}
}

// MigrateTelegramChatID replaces oldChatID with newChatID atomically across known chats, broadcast chats, and chat names.
func MigrateTelegramChatID(ctx context.Context, pool *pgxpool.Pool, oldID, newID int64) {
	if oldID == 0 || newID == 0 || oldID == newID {
		return
	}
	oldStr := strconv.FormatInt(oldID, 10)
	newStr := strconv.FormatInt(newID, 10)

	for _, key := range []string{"tg_known_chats", "tg_broadcast_chats", "tg_welcome_chats"} {
		raw, _ := model.GetConfig(ctx, pool, key)
		items := splitCSV(raw)
		changed := false
		out := make([]string, 0, len(items))
		for _, item := range items {
			if item == oldStr {
				item = newStr
				changed = true
			}
			if !slicesContains(out, item) {
				out = append(out, item)
			}
		}
		if changed {
			_ = model.SetConfig(ctx, pool, key, strings.Join(out, ","))
		}
	}

	namesRaw, _ := model.GetConfig(ctx, pool, "tg_chat_names")
	if namesRaw != "" {
		names := map[string]string{}
		if err := json.Unmarshal([]byte(namesRaw), &names); err == nil {
			if title, ok := names[oldStr]; ok {
				delete(names, oldStr)
				if names[newStr] == "" {
					names[newStr] = title
				}
				if b, err := json.Marshal(names); err == nil {
					_ = model.SetConfig(ctx, pool, "tg_chat_names", string(b))
				}
			}
		}
	}
}

func ensureTelegramBotUsername(ctx context.Context, pool *pgxpool.Pool) string {
	tgBotUsernameMu.RLock()
	cached := tgBotUsername
	tgBotUsernameMu.RUnlock()
	if cached != "" {
		return cached
	}
	token, _ := model.GetConfig(ctx, pool, "tg_bot_token")
	if token == "" {
		return ""
	}
	me, err := TelegramGetMe(ctx, token)
	if err == nil && me.Username != "" {
		tgBotUsernameMu.Lock()
		tgBotUsername = me.Username
		tgBotUsernameMu.Unlock()
		return me.Username
	}
	return ""
}

// TelegramBotInfo holds getMe fields.
type TelegramBotInfo struct {
	ID        int64  `json:"id"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
}

// TelegramGetMe queries Telegram getMe.
func TelegramGetMe(ctx context.Context, token string) (*TelegramBotInfo, error) {
	var resp struct {
		OK          bool             `json:"ok"`
		Description string           `json:"description"`
		Result      *TelegramBotInfo `json:"result"`
	}
	if err := callTelegramAPI(ctx, token, "getMe", nil, &resp); err != nil {
		return nil, err
	}
	if !resp.OK || resp.Result == nil {
		return nil, fmt.Errorf("telegram getMe: %s", resp.Description)
	}
	return resp.Result, nil
}

// TelegramWebhookInfo queries Telegram getWebhookInfo.
func TelegramWebhookInfo(ctx context.Context, token string) (map[string]any, error) {
	var resp struct {
		OK          bool           `json:"ok"`
		Description string         `json:"description"`
		Result      map[string]any `json:"result"`
	}
	if err := callTelegramAPI(ctx, token, "getWebhookInfo", nil, &resp); err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, fmt.Errorf("telegram getWebhookInfo: %s", resp.Description)
	}
	return resp.Result, nil
}

// TelegramSetWebhook calls Telegram setWebhook with secret_token.
func TelegramSetWebhook(ctx context.Context, token, webhookURL, secret string) error {
	payload := map[string]any{
		"url":             webhookURL,
		"secret_token":    secret,
		"allowed_updates": []string{"message", "chat_member"},
	}
	var resp struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := callTelegramAPI(ctx, token, "setWebhook", payload, &resp); err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("telegram setWebhook: %s", resp.Description)
	}
	return nil
}

// KickTelegramMember kicks a user without permanent ban (ban + unban only_if_banned).
func KickTelegramMember(ctx context.Context, pool *pgxpool.Pool, chatID, userID int64) error {
	token, _ := model.GetConfig(ctx, pool, "tg_bot_token")
	if token == "" {
		return fmt.Errorf("未配置 tg_bot_token")
	}
	var banResp struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := callTelegramAPI(ctx, token, "banChatMember", map[string]any{
		"chat_id": chatID,
		"user_id": userID,
	}, &banResp); err != nil {
		return err
	}
	if !banResp.OK {
		return fmt.Errorf("banChatMember: %s", banResp.Description)
	}
	var unbanResp struct {
		OK bool `json:"ok"`
	}
	_ = callTelegramAPI(ctx, token, "unbanChatMember", map[string]any{
		"chat_id":        chatID,
		"user_id":        userID,
		"only_if_banned": true,
	}, &unbanResp)
	return nil
}

// RefreshAllTelegramChatsInfo refreshes group title and member count for all known Telegram chats.
func RefreshAllTelegramChatsInfo(ctx context.Context, pool *pgxpool.Pool) (map[string]string, map[string]string, error) {
	token, _ := model.GetConfig(ctx, pool, "tg_bot_token")
	if strings.TrimSpace(token) == "" {
		return nil, map[string]string{}, fmt.Errorf("未配置 tg_bot_token")
	}
	raw, _ := model.GetConfig(ctx, pool, "tg_known_chats")
	chats := splitCSV(raw)
	namesRaw, _ := model.GetConfig(ctx, pool, "tg_chat_names")
	namesMap := map[string]string{}
	if namesRaw != "" {
		_ = json.Unmarshal([]byte(namesRaw), &namesMap)
	}
	errs := map[string]string{}
	for _, cidStr := range chats {
		var chatID int64
		if _, err := fmt.Sscan(cidStr, &chatID); err != nil || chatID == 0 {
			continue
		}
		var cResp struct {
			OK          bool   `json:"ok"`
			Description string `json:"description"`
			Result      struct {
				Title string `json:"title"`
			} `json:"result"`
		}
		if err := callTelegramAPI(ctx, token, "getChat", map[string]any{"chat_id": chatID}, &cResp); err != nil {
			errs[cidStr] = err.Error()
			continue
		}
		if !cResp.OK {
			errs[cidStr] = cResp.Description
			continue
		}
		count := 0
		var cntResp struct {
			OK     bool `json:"ok"`
			Result int  `json:"result"`
		}
		if err := callTelegramAPI(ctx, token, "getChatMemberCount", map[string]any{"chat_id": chatID}, &cntResp); err == nil && cntResp.OK {
			count = cntResp.Result
		}
		title := strings.TrimSpace(cResp.Result.Title)
		if title != "" {
			if count > 0 {
				namesMap[cidStr] = fmt.Sprintf("%s|%d", title, count)
			} else {
				namesMap[cidStr] = title
			}
		}
	}
	if b, jErr := json.Marshal(namesMap); jErr == nil {
		_ = model.SetConfig(ctx, pool, "tg_chat_names", string(b))
	}
	return namesMap, errs, nil
}

// BackfillTelegramUsernames queries getChatMember on known chats to populate missing @username entries.
func BackfillTelegramUsernames(ctx context.Context, pool *pgxpool.Pool) (int, int, error) {
	token, _ := model.GetConfig(ctx, pool, "tg_bot_token")
	if token == "" {
		return 0, 0, fmt.Errorf("未配置 tg_bot_token")
	}
	chatsRaw, _ := model.GetConfig(ctx, pool, "tg_known_chats")
	chats := splitCSV(chatsRaw)
	if len(chats) == 0 {
		chatsRaw, _ = model.GetConfig(ctx, pool, "tg_broadcast_chats")
		chats = splitCSV(chatsRaw)
	}
	if len(chats) == 0 {
		return 0, 0, fmt.Errorf("暂无已知 Telegram 群组，请先在群内发一条消息")
	}

	rows, err := pool.Query(ctx, `
		SELECT id, telegram_id FROM users
		WHERE telegram_id IS NOT NULL AND (telegram_username IS NULL OR telegram_username = '')
	`)
	if err != nil {
		return 0, 0, err
	}
	type target struct {
		uid  uuid.UUID
		tgID int64
	}
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.uid, &t.tgID); err == nil {
			targets = append(targets, t)
		}
	}
	rows.Close()

	updated := 0
	for _, t := range targets {
		for _, cidStr := range chats {
			var chatID int64
			_, _ = fmt.Sscan(cidStr, &chatID)
			var resp struct {
				OK     bool `json:"ok"`
				Result struct {
					User struct {
						Username string `json:"username"`
					} `json:"user"`
				} `json:"result"`
			}
			err := callTelegramAPI(ctx, token, "getChatMember", map[string]any{
				"chat_id": chatID,
				"user_id": t.tgID,
			}, &resp)
			if err == nil && resp.OK && resp.Result.User.Username != "" {
				un := strings.TrimSpace(resp.Result.User.Username)
				if _, err := pool.Exec(ctx, `UPDATE users SET telegram_username = $2 WHERE id = $1`, t.uid, un); err == nil {
					updated++
				}
				break
			}
		}
	}
	return len(targets), updated, nil
}

func sendTelegramOutbound(pool *pgxpool.Pool, job tgOutboundJob) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	token, _ := model.GetConfig(ctx, pool, "tg_bot_token")
	if token == "" {
		return
	}

	chunks := RenderTelegramChunked(job.resp)
	targetChatID := job.chatID

	for i, chunk := range chunks {
		payload := map[string]any{
			"chat_id": targetChatID,
			"text":    chunk.Text,
		}
		if len(chunk.Entities) > 0 {
			payload["entities"] = chunk.Entities
		}
		if i == 0 && job.replyToID != 0 {
			payload["reply_parameters"] = map[string]any{
				"message_id":                job.replyToID,
				"allow_sending_without_reply": true,
			}
		}

		for attempt := 0; attempt < 2; attempt++ {
			var resp struct {
				OK          bool   `json:"ok"`
				ErrorCode   int    `json:"error_code"`
				Description string `json:"description"`
				Parameters  struct {
					RetryAfter      int   `json:"retry_after"`
					MigrateToChatID int64 `json:"migrate_to_chat_id"`
				} `json:"parameters"`
			}
			err := callTelegramAPI(ctx, token, "sendMessage", payload, &resp)
			if err != nil {
				common.SysError("tg_bot", "sendMessage error (chat %d): %v", targetChatID, err)
				break
			}
			if resp.OK {
				break
			}
			if resp.ErrorCode == 429 && resp.Parameters.RetryAfter > 0 && attempt == 0 {
				time.Sleep(time.Duration(resp.Parameters.RetryAfter+1) * time.Second)
				continue
			}
			if resp.Parameters.MigrateToChatID != 0 && attempt == 0 {
				MigrateTelegramChatID(ctx, pool, targetChatID, resp.Parameters.MigrateToChatID)
				targetChatID = resp.Parameters.MigrateToChatID
				payload["chat_id"] = targetChatID
				continue
			}
			common.SysError("tg_bot", "sendMessage failed HTTP/code=%d: %s", resp.ErrorCode, resp.Description)
			break
		}
	}
}

func callTelegramAPI(ctx context.Context, token, method string, payload any, out any) error {
	endpoint := fmt.Sprintf("https://api.telegram.org/bot%s/%s", token, method)
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	reqMethod := http.MethodGet
	if payload != nil {
		reqMethod = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, reqMethod, endpoint, body)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := tgHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode %s HTTP %d: %w (%s)", method, resp.StatusCode, err, truncateErrBody(raw))
	}
	return nil
}
