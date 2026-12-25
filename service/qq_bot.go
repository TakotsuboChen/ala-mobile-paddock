package service

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/jackc/pgx/v5/pgxpool"
)

type qqOutboundJob struct {
	targetType string // "group" | "c2c"
	targetID   string
	msgID      string
	refID      string
	content    string
}

var (
	qqQueue     = make(chan qqOutboundJob, 128)
	qqSenderOnce sync.Once
	qqHTTP      = &http.Client{Timeout: 15 * time.Second}
)

// StartQQSender starts the serialized QQ outbound sender worker (2s minimum interval).
func StartQQSender(pool *pgxpool.Pool) {
	qqSenderOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			for job := range qqQueue {
				sendQQOutbound(pool, job)
				<-ticker.C
			}
		}()
	})
}

// EnqueueQQDirect enqueues a proactive QQ group broadcast message.
func EnqueueQQDirect(groupOpenID, content string) {
	if groupOpenID == "" || strings.TrimSpace(content) == "" {
		return
	}
	select {
	case qqQueue <- qqOutboundJob{targetType: "group", targetID: groupOpenID, content: content}:
	default:
		common.SysWarn("qq_bot", "outbound queue full, dropped direct message for %s", groupOpenID)
	}
}

func EnqueueQQReply(targetType, targetID, msgID, refID, content string) {
	if targetID == "" || strings.TrimSpace(content) == "" {
		return
	}
	select {
	case qqQueue <- qqOutboundJob{targetType: targetType, targetID: targetID, msgID: msgID, refID: refID, content: content}:
	default:
		common.SysWarn("qq_bot", "outbound queue full, dropped reply for %s", targetID)
	}
}

// ExpandQQEd25519Seed derives the 32-byte Ed25519 seed from QQ's bot_app_secret string
// (repeated until 32 bytes, matching QQ Open Platform official spec).
func ExpandQQEd25519Seed(secret string) []byte {
	s := secret
	for len(s) < ed25519.SeedSize && s != "" {
		s += secret
	}
	if len(s) < ed25519.SeedSize {
		return make([]byte, ed25519.SeedSize)
	}
	return []byte(s[:ed25519.SeedSize])
}

// VerifyQQSignature checks X-Signature-Ed25519 against timestamp + raw body.
func VerifyQQSignature(secret, timestamp, sigHex string, body []byte) bool {
	if secret == "" || timestamp == "" || sigHex == "" {
		return false
	}
	sigBytes, err := hex.DecodeString(strings.TrimSpace(sigHex))
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return false
	}
	priv := ed25519.NewKeyFromSeed(ExpandQQEd25519Seed(secret))
	pub := priv.Public().(ed25519.PublicKey)
	msg := make([]byte, len(timestamp)+len(body))
	copy(msg, timestamp)
	copy(msg[len(timestamp):], body)
	return ed25519.Verify(pub, msg, sigBytes)
}

// SignQQCallbackValidation signs op=13 webhook validation token for QQ Open Platform.
func SignQQCallbackValidation(secret, eventTS, plainToken string) string {
	priv := ed25519.NewKeyFromSeed(ExpandQQEd25519Seed(secret))
	msg := []byte(eventTS + plainToken)
	return hex.EncodeToString(ed25519.Sign(priv, msg))
}

type qqWebhookPayload struct {
	ID string          `json:"id"`
	Op int             `json:"op"`
	T  string          `json:"t"`
	D  json.RawMessage `json:"d"`
}

type qqValidationData struct {
	PlainToken string `json:"plain_token"`
	EventTS    string `json:"event_ts"`
}

type qqGroupMessageData struct {
	ID           string `json:"id"`
	GroupOpenID  string `json:"group_openid"`
	Content      string `json:"content"`
	Author       struct {
		MemberOpenID string `json:"member_openid"`
		UserOpenID   string `json:"user_openid"`
		ID           string `json:"id"`
		Username     string `json:"username"`
	} `json:"author"`
	MessageScene struct {
		Ext []string `json:"ext"`
	} `json:"message_scene"`
}

type qqGroupMemberEventData struct {
	Timestamp   int64  `json:"timestamp"`
	GroupOpenID string `json:"group_openid"`
	MemberOpenID string `json:"member_openid"`
}

const qqAPIBase = "https://api.bot.qq.com"

// HandleQQWebhookPayload validates and dispatches an authenticated QQ Open Platform webhook payload.
func HandleQQWebhookPayload(ctx context.Context, pool *pgxpool.Pool, body []byte) (int, any) {
	var p qqWebhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return http.StatusOK, map[string]string{"status": "ignored"}
	}

	if p.Op == 13 {
		var vd qqValidationData
		if err := json.Unmarshal(p.D, &vd); err != nil || vd.PlainToken == "" {
			return http.StatusBadRequest, map[string]string{"error": "invalid validation payload"}
		}
		secret, _ := model.GetConfig(ctx, pool, "bot_app_secret")
		sig := SignQQCallbackValidation(secret, vd.EventTS, vd.PlainToken)
		return http.StatusOK, map[string]string{
			"plain_token": vd.PlainToken,
			"signature":   sig,
		}
	}

	if p.Op == 0 {
		switch p.T {
		case "GROUP_MESSAGE_CREATE", "GROUP_AT_MESSAGE_CREATE":
			var d qqGroupMessageData
			if err := json.Unmarshal(p.D, &d); err == nil && d.GroupOpenID != "" {
				msgID := d.ID
				if msgID == "" {
					msgID = p.ID
				}
				refID := extractMsgIdx(d.MessageScene.Ext)
				identity := d.Author.MemberOpenID
				if identity == "" {
					identity = d.Author.UserOpenID
				}
				go handleQQGroupAsync(pool, d.GroupOpenID, identity, d.Author.Username, msgID, refID, d.Content)
			}
		case "GROUP_MEMBER_ADD":
			var d qqGroupMemberEventData
			if err := json.Unmarshal(p.D, &d); err == nil && d.GroupOpenID != "" && d.MemberOpenID != "" {
				go handleQQMemberJoinAsync(pool, d.GroupOpenID, d.MemberOpenID)
			}
		case "GROUP_MEMBER_REMOVE":
			var d qqGroupMemberEventData
			if err := json.Unmarshal(p.D, &d); err == nil && d.GroupOpenID != "" && d.MemberOpenID != "" {
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					HandleNewMemberLeave(ctx, pool, PlatformQQ, d.GroupOpenID, d.MemberOpenID)
				}()
			}
		case "C2C_MESSAGE_CREATE":
			var d qqGroupMessageData
			if err := json.Unmarshal(p.D, &d); err == nil {
				uid := d.Author.UserOpenID
				if uid == "" {
					uid = d.Author.ID
				}
				msgID := d.ID
				if msgID == "" {
					msgID = p.ID
				}
				refID := extractMsgIdx(d.MessageScene.Ext)
				if uid != "" {
					go handleQQC2CAsync(pool, uid, d.Author.Username, msgID, refID, d.Content)
				}
			}
		}
	}

	return http.StatusOK, map[string]string{"status": "ok"}
}

func handleQQMemberJoinAsync(pool *pgxpool.Pool, groupOpenID, memberOpenID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	RememberQQGroup(ctx, pool, groupOpenID)
	if resp := HandleNewMemberJoin(ctx, pool, PlatformQQ, groupOpenID, memberOpenID, "", ""); resp != nil && resp.Text != "" {
		EnqueueQQDirect(groupOpenID, resp.Text)
	}
}

func handleQQGroupAsync(pool *pgxpool.Pool, groupOpenID, memberOpenID, authorName, msgID, refID, content string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	RememberQQGroup(ctx, pool, groupOpenID)

	if memberOpenID != "" {
		isCommand := MatchesAnyBotCommand(ctx, pool, IncomingBotMessage{
			Platform:     PlatformQQ,
			Scene:        "group",
			ChatID:       groupOpenID,
			UserIdentity: memberOpenID,
			DisplayName:  authorName,
			RawText:      content,
		})
		outcome := HandleNewMemberMessage(ctx, pool, PlatformQQ, groupOpenID, memberOpenID, content, isCommand)
		if outcome.Handled {
			if outcome.ShouldKick {
				if err := KickQQGroupMember(ctx, pool, groupOpenID, memberOpenID); err != nil {
					common.SysError("qq_bot", "kick member %s in %s failed: %v", memberOpenID, groupOpenID, err)
					EnqueueQQReply("group", groupOpenID, msgID, msgID, "该新成员累计 3 次未回复“我知道了”，自动移除失败，请群管理员手动处理。")
				}
				return
			}
			if outcome.Reply != nil && strings.TrimSpace(outcome.Reply.Text) != "" {
				// Ack replies must directly quote the user's "我知道了" message; reminders quote refID when present.
				replyRef := msgID
				if !outcome.Acked && refID != "" {
					replyRef = refID
				}
				EnqueueQQReply("group", groupOpenID, msgID, replyRef, outcome.Reply.Text)
			}
			return
		}
	}

	resp, err := ProcessBotMessage(ctx, pool, IncomingBotMessage{
		Platform:     PlatformQQ,
		Scene:        "group",
		ChatID:       groupOpenID,
		UserIdentity: memberOpenID,
		DisplayName:  authorName,
		RawText:      content,
	})
	if err != nil {
		common.SysError("qq_bot", "process group message error: %v", err)
		return
	}
	if resp != nil && strings.TrimSpace(resp.Text) != "" {
		EnqueueQQReply("group", groupOpenID, msgID, refID, resp.Text)
	}
}

// KickQQGroupMember removes a member via QQ Open Platform batch_remove_members API.
func KickQQGroupMember(ctx context.Context, pool *pgxpool.Pool, groupOpenID, memberOpenID string) error {
	cfgs, err := model.GetConfigs(ctx, pool, []string{"bot_app_id", "bot_app_secret"})
	if err != nil || cfgs["bot_app_id"] == "" || cfgs["bot_app_secret"] == "" {
		return fmt.Errorf("未配置 bot_app_id / bot_app_secret")
	}
	tok, err := getQQAccessToken(ctx, cfgs["bot_app_id"], cfgs["bot_app_secret"])
	if err != nil {
		return err
	}
	rawBody, _ := json.Marshal(map[string]any{
		"member_openids": []string{memberOpenID},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, qqAPIBase+"/v2/groups/"+groupOpenID+"/batch_remove_members", bytes.NewReader(rawBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "QQBot "+tok)
	req.Header.Set("X-Union-Appid", cfgs["bot_app_id"])
	resp, err := qqHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		errBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("batch_remove_members HTTP %d: %s", resp.StatusCode, string(errBytes))
	}
	return nil
}

func handleQQC2CAsync(pool *pgxpool.Pool, userOpenID, authorName, msgID, refID, content string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	resp, err := ProcessBotMessage(ctx, pool, IncomingBotMessage{
		Platform:     PlatformQQ,
		Scene:        "c2c",
		ChatID:       userOpenID,
		UserIdentity: userOpenID,
		DisplayName:  authorName,
		RawText:      content,
	})
	if err != nil {
		common.SysError("qq_bot", "process c2c message error: %v", err)
		return
	}
	if resp != nil && strings.TrimSpace(resp.Text) != "" {
		EnqueueQQReply("c2c", userOpenID, msgID, refID, resp.Text)
	}
}

var (
	qqGroupInfoRefreshedMu sync.Mutex
	qqGroupInfoRefreshedAt = map[string]time.Time{}
)

// RememberQQGroup discovers new group_openid entries and refreshes missing or stale group info.
func RememberQQGroup(ctx context.Context, pool *pgxpool.Pool, groupOpenID string) {
	if groupOpenID == "" {
		return
	}
	raw, _ := model.GetConfig(ctx, pool, "bot_known_groups")
	groups := splitCSV(raw)
	if !slicesContains(groups, groupOpenID) {
		groups = append(groups, groupOpenID)
		_ = model.SetConfig(ctx, pool, "bot_known_groups", strings.Join(groups, ","))
	}

	namesRaw, _ := model.GetConfig(ctx, pool, "bot_group_names")
	namesMap := map[string]string{}
	if namesRaw != "" {
		_ = json.Unmarshal([]byte(namesRaw), &namesMap)
	}

	qqGroupInfoRefreshedMu.Lock()
	lastRef := qqGroupInfoRefreshedAt[groupOpenID]
	qqGroupInfoRefreshedMu.Unlock()
	needRefresh := strings.TrimSpace(namesMap[groupOpenID]) == "" || time.Since(lastRef) > 6*time.Hour
	if needRefresh {
		if label, err := fetchQQGroupInfo(ctx, pool, groupOpenID); err == nil && label != "" {
			namesMap[groupOpenID] = label
			if b, jErr := json.Marshal(namesMap); jErr == nil {
				_ = model.SetConfig(ctx, pool, "bot_group_names", string(b))
			}
			qqGroupInfoRefreshedMu.Lock()
			qqGroupInfoRefreshedAt[groupOpenID] = time.Now()
			qqGroupInfoRefreshedMu.Unlock()
		}
	}
}

// RefreshAllQQGroupsInfo fetches fresh group name and member count for every known QQ group.
func RefreshAllQQGroupsInfo(ctx context.Context, pool *pgxpool.Pool) (map[string]string, map[string]string, error) {
	raw, _ := model.GetConfig(ctx, pool, "bot_known_groups")
	groups := splitCSV(raw)
	namesRaw, _ := model.GetConfig(ctx, pool, "bot_group_names")
	namesMap := map[string]string{}
	if namesRaw != "" {
		_ = json.Unmarshal([]byte(namesRaw), &namesMap)
	}
	cfgs, err := model.GetConfigs(ctx, pool, []string{"bot_app_id", "bot_app_secret"})
	if err != nil || cfgs["bot_app_id"] == "" || cfgs["bot_app_secret"] == "" {
		return namesMap, map[string]string{}, fmt.Errorf("未配置 bot_app_id 或 bot_app_secret")
	}
	tok, err := getQQAccessToken(ctx, cfgs["bot_app_id"], cfgs["bot_app_secret"])
	if err != nil {
		return namesMap, map[string]string{}, err
	}

	errs := map[string]string{}
	now := time.Now()
	for _, gid := range groups {
		label, fErr := fetchQQGroupInfoWithToken(ctx, cfgs["bot_app_id"], tok, gid)
		if fErr != nil {
			errs[gid] = fErr.Error()
			common.SysWarn("qq_bot", "refresh group info failed for %s: %v", gid, fErr)
			continue
		}
		if label != "" {
			namesMap[gid] = label
			qqGroupInfoRefreshedMu.Lock()
			qqGroupInfoRefreshedAt[gid] = now
			qqGroupInfoRefreshedMu.Unlock()
		}
	}
	if b, jErr := json.Marshal(namesMap); jErr == nil {
		_ = model.SetConfig(ctx, pool, "bot_group_names", string(b))
	}
	return namesMap, errs, nil
}

func slicesContains(s []string, target string) bool {
	for _, x := range s {
		if x == target {
			return true
		}
	}
	return false
}

func extractMsgIdx(ext []string) string {
	for _, item := range ext {
		if v, ok := strings.CutPrefix(item, "msg_idx="); ok {
			return v
		}
	}
	return ""
}

func getQQAccessToken(ctx context.Context, appID, appSecret string) (string, error) {
	body, _ := json.Marshal(map[string]string{
		"appId":        appID,
		"clientSecret": appSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://bots.qq.com/app/getAppAccessToken", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := qqHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	var res struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(raw, &res); err != nil || res.AccessToken == "" {
		return "", fmt.Errorf("qq getAppAccessToken HTTP %d: %s", resp.StatusCode, string(raw))
	}
	return res.AccessToken, nil
}

func fetchQQGroupInfo(ctx context.Context, pool *pgxpool.Pool, groupOpenID string) (string, error) {
	cfgs, err := model.GetConfigs(ctx, pool, []string{"bot_app_id", "bot_app_secret"})
	if err != nil || cfgs["bot_app_id"] == "" || cfgs["bot_app_secret"] == "" {
		return "", fmt.Errorf("未配置 bot_app_id/bot_app_secret")
	}
	tok, err := getQQAccessToken(ctx, cfgs["bot_app_id"], cfgs["bot_app_secret"])
	if err != nil {
		return "", err
	}
	return fetchQQGroupInfoWithToken(ctx, cfgs["bot_app_id"], tok, groupOpenID)
}

func fetchQQGroupInfoWithToken(ctx context.Context, appID, tok, groupOpenID string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, qqAPIBase+"/v2/groups/"+groupOpenID+"/info", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "QQBot "+tok)
	req.Header.Set("X-Union-Appid", appID)
	resp, err := qqHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(raw))
	}
	var info struct {
		GroupName      string `json:"group_name"`
		GroupMemberNum int    `json:"group_member_num"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return "", err
	}
	if strings.TrimSpace(info.GroupName) == "" {
		return "", fmt.Errorf("返回群名为空")
	}
	return fmt.Sprintf("%s|%d", strings.TrimSpace(info.GroupName), info.GroupMemberNum), nil
}

func usesQQMarkdown(content string) bool {
	if strings.Contains(content, "<qqbot-at-user") || strings.Contains(content, "***") {
		return true
	}
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "# ") {
			return true
		}
	}
	return false
}

func sendQQOutbound(pool *pgxpool.Pool, job qqOutboundJob) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cfgs, err := model.GetConfigs(ctx, pool, []string{"bot_app_id", "bot_app_secret"})
	if err != nil || cfgs["bot_app_id"] == "" || cfgs["bot_app_secret"] == "" {
		common.SysWarn("qq_bot", "app_id/app_secret not configured, skipped send")
		return
	}
	tok, err := getQQAccessToken(ctx, cfgs["bot_app_id"], cfgs["bot_app_secret"])
	if err != nil {
		common.SysError("qq_bot", "token fetch failed: %v", err)
		return
	}

	endpoint := fmt.Sprintf("%s/v2/groups/%s/messages", qqAPIBase, job.targetID)
	if job.targetType == "c2c" {
		endpoint = fmt.Sprintf("%s/v2/users/%s/messages", qqAPIBase, job.targetID)
	}

	payload := map[string]any{
		"msg_seq": 1,
	}
	if usesQQMarkdown(job.content) {
		payload["msg_type"] = 2
		payload["markdown"] = map[string]string{"content": job.content}
	} else {
		payload["msg_type"] = 0
		payload["content"] = job.content
	}
	if job.msgID != "" {
		payload["msg_id"] = job.msgID
	}
	if job.refID != "" {
		payload["message_reference"] = map[string]string{"message_id": job.refID}
	}

	rawBody, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "QQBot "+tok)
	req.Header.Set("X-Union-Appid", cfgs["bot_app_id"])

	resp, err := qqHTTP.Do(req)
	if err != nil {
		common.SysError("qq_bot", "send error: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		errBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		common.SysError("qq_bot", "send HTTP %d to %s/%s: %s", resp.StatusCode, job.targetType, job.targetID, string(errBytes))
	}
}
