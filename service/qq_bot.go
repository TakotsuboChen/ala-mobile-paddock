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

func handleQQGroupAsync(pool *pgxpool.Pool, groupOpenID, memberOpenID, authorName, msgID, refID, content string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	RememberQQGroup(ctx, pool, groupOpenID)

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

// RememberQQGroup discovers new group_openid entries and asynchronously fetches group info from QQ Open Platform.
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

	// Opportunistically fetch group name if not cached yet.
	namesRaw, _ := model.GetConfig(ctx, pool, "bot_group_names")
	namesMap := map[string]string{}
	if namesRaw != "" {
		_ = json.Unmarshal([]byte(namesRaw), &namesMap)
	}
	if _, exists := namesMap[groupOpenID]; !exists {
		if label := fetchQQGroupInfo(ctx, pool, groupOpenID); label != "" {
			namesMap[groupOpenID] = label
			if b, err := json.Marshal(namesMap); err == nil {
				_ = model.SetConfig(ctx, pool, "bot_group_names", string(b))
			}
		}
	}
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

func fetchQQGroupInfo(ctx context.Context, pool *pgxpool.Pool, groupOpenID string) string {
	cfgs, err := model.GetConfigs(ctx, pool, []string{"bot_app_id", "bot_app_secret"})
	if err != nil || cfgs["bot_app_id"] == "" || cfgs["bot_app_secret"] == "" {
		return ""
	}
	tok, err := getQQAccessToken(ctx, cfgs["bot_app_id"], cfgs["bot_app_secret"])
	if err != nil {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.sgroup.qq.com/v2/groups/"+groupOpenID+"/info", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "QQBot "+tok)
	req.Header.Set("X-Union-Appid", cfgs["bot_app_id"])
	resp, err := qqHTTP.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		return ""
	}
	defer resp.Body.Close()
	var info struct {
		GroupName   string `json:"group_name"`
		MemberCount int    `json:"member_count"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil || info.GroupName == "" {
		return ""
	}
	return fmt.Sprintf("%s|%d", info.GroupName, info.MemberCount)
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

	endpoint := fmt.Sprintf("https://api.sgroup.qq.com/v2/groups/%s/messages", job.targetID)
	if job.targetType == "c2c" {
		endpoint = fmt.Sprintf("https://api.sgroup.qq.com/v2/users/%s/messages", job.targetID)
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
