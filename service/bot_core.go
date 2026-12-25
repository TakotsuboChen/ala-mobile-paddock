package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RuleCondition defines one condition predicate evaluated by bot_core.
type RuleCondition struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

// BotRule matches the production JSON schema in configs.bot_message_rules verbatim.
type BotRule struct {
	ID                  string          `json:"id"`
	Kind                string          `json:"kind"` // "reply" | "broadcast"
	Keyword             string          `json:"keyword"`
	MatchMode           string          `json:"match_mode,omitempty"` // "" | "exact" | "contains" | "startswith" | "prefix"
	Action              string          `json:"action"`               // "" | "reg_code" | "reset_password" | "query_username"
	Conditions          []RuleCondition `json:"conditions"`
	MatchAll            bool            `json:"match_all"`
	Template            string          `json:"template"`
	GoldTemplate        string          `json:"gold_template"`
	FailTemplate        string          `json:"fail_template"`
	InvalidCodeTemplate string          `json:"invalid_code_template"`
	DupOpenIDTemplate   string          `json:"dup_openid_template"`
	NoIdentityTemplate  string          `json:"no_identity_template"`
	NoUserTemplate      string          `json:"no_user_template"`
	Enabled             bool            `json:"enabled"`
}

// FailFieldMeta describes an action-specific failure message field.
type FailFieldMeta struct {
	Key          string `json:"key"`
	Label        string `json:"label"`
	Placeholder  string `json:"placeholder"`
	DefaultValue string `json:"default_value"`
}

// ActionMeta is the single source of truth describing built-in rule actions, injected into admin rules UI.
type ActionMeta struct {
	Action       string          `json:"action"`
	Label        string          `json:"label"`
	Description  string          `json:"description"`
	MatchMode    string          `json:"match_mode"`
	KeywordHint  string          `json:"keyword_hint"`
	Placeholders []string        `json:"placeholders"`
	FailFields   []FailFieldMeta `json:"fail_fields"`
	ChainSummary []string        `json:"chain_summary"`
}

// ActionMetas returns the single authoritative metadata slice for frontend & runtime parity.
func ActionMetas() []ActionMeta {
	return []ActionMeta{
		{
			Action:       "",
			Label:        "普通回复",
			Description:  "按触发词与条件匹配后直接渲染回复模板，不改数据库状态。",
			MatchMode:    "contains",
			KeywordHint:  "包含即命中，可留空仅靠下方条件判断",
			Placeholders: []string{"{{paddock_name}}", "{{paddock_id}}", "{{at_me}}", "{{qq_name}}"},
			FailFields: []FailFieldMeta{
				{Key: "no_identity_template", Label: "无身份兜底文案", Placeholder: "当模板需要车手身份但平台未提供身份时", DefaultValue: "无法识别你的群身份，请确认群聊权限或改在群内发送。"},
				{Key: "no_user_template", Label: "未绑定账号兜底文案", Placeholder: "当模板需要车手资料但尚未绑定账号时", DefaultValue: "找不到对应的车手账号，请先到模块 App 围场页申请通行证。"},
			},
			ChainSummary: []string{"① 匹配关键词与条件组", "② 若模板含 {{paddock_name}}/{{paddock_id}}/{{at_me}}，反查绑定账号", "③ 成功渲染正文；身份/账号缺失走对应兜底文案"},
		},
		{
			Action:       "reg_code",
			Label:        "注册校验",
			Description:  "群内发送「触发词#8位校验码」完成车手通行证建号与身份绑定。",
			MatchMode:    "prefix",
			KeywordHint:  "需匹配「触发词#校验码」（全角 ＃ 自动转半角 #；裸关键词无 # 时静默）",
			Placeholders: []string{"{{paddock_name}}", "{{paddock_id}}", "{{code}}", "{{at_me}}"},
			FailFields: []FailFieldMeta{
				{Key: "invalid_code_template", Label: "校验码无效 / 过期", Placeholder: "可用 {{code}} / {{reason}}", DefaultValue: "校验码 {{code}} 无效或已过期，请在围场页重新申请。"},
				{Key: "dup_openid_template", Label: "重复绑定 / 在途申请", Placeholder: "可用 {{reason}}", DefaultValue: "该身份有其他注册校验在途或已绑定车手通行证，请勿重复申请。"},
				{Key: "no_identity_template", Label: "无法识别群身份", Placeholder: "可用 {{reason}}", DefaultValue: "无法识别你的群身份，请确认已在群设置中允许机器人获取群信息。"},
				{Key: "fail_template", Label: "通用失败兜底", Placeholder: "可用 {{reason}}", DefaultValue: "{{reason}}"},
			},
			ChainSummary: []string{"① 提取触发词#后的校验码（无 # 则静默）", "② 校验群身份与待核验会话是否匹配、是否已绑定", "③ 事务内分配最小空缺 reg_seq 并建号"},
		},
		{
			Action:       "reset_password",
			Label:        "重置密码",
			Description:  "按群内或私聊身份查找已绑定车手并生成 30 分钟一次性重置码。",
			MatchMode:    "exact",
			KeywordHint:  "严格整句匹配（避免日常聊天提及「重置密码」误触发）",
			Placeholders: []string{"{{paddock_name}}", "{{paddock_id}}", "{{code}}", "{{at_me}}"},
			FailFields: []FailFieldMeta{
				{Key: "no_user_template", Label: "未找到车手账号", Placeholder: "未绑定时提示", DefaultValue: "找不到该身份对应的车手账号，您尚未申请通行证，请到模块 App 围场页进行注册。"},
				{Key: "no_identity_template", Label: "无法识别身份", Placeholder: "平台未给出身份时提示", DefaultValue: "无法识别你的账号身份。"},
				{Key: "fail_template", Label: "通用失败兜底", Placeholder: "可用 {{reason}}", DefaultValue: "{{reason}}"},
			},
			ChainSummary: []string{"① 严格匹配关键词（去首尾空白）", "② 按发送者 QQ openid 或 Telegram ID 反查账号", "③ 清理旧重置码并生成 8 位新码（30 分钟有效）"},
		},
		{
			Action:       "query_username",
			Label:        "查询用户名",
			Description:  "按发送者身份反查绑定的围场车手用户名。",
			MatchMode:    "exact",
			KeywordHint:  "严格整句匹配（推荐「查询用户名」）",
			Placeholders: []string{"{{paddock_name}}", "{{paddock_id}}", "{{at_me}}"},
			FailFields: []FailFieldMeta{
				{Key: "no_user_template", Label: "未找到车手账号", Placeholder: "未绑定时提示", DefaultValue: "找不到该身份对应的车手账号，您尚未申请通行证，请到模块 App 围场页进行注册。"},
				{Key: "no_identity_template", Label: "无法识别身份", Placeholder: "平台未给出身份时提示", DefaultValue: "无法识别你的账号身份。"},
				{Key: "fail_template", Label: "通用失败兜底", Placeholder: "可用 {{reason}}", DefaultValue: "{{reason}}"},
			},
			ChainSummary: []string{"① 严格匹配关键词", "② 按 QQ openid 或 Telegram ID 查找车手账号", "③ 回复当前用户名"},
		},
	}
}

// PresetRules returns the baseline rules used ONLY when bot_message_rules key has never been initialized.
func PresetRules() []BotRule {
	return []BotRule{
		{
			ID:                  "preset-reg",
			Kind:                "reply",
			Keyword:             "申请围场通行证",
			Action:              "reg_code",
			Conditions:          []RuleCondition{},
			MatchAll:            true,
			Template:            "校验成功，欢迎「{{paddock_name}}」加入 CAMDA，您是 {{paddock_id}} 号车手！请返回模块直接点击登录。",
			InvalidCodeTemplate: "校验码 {{code}} 无效或已过期，请在围场页重新申请。",
			DupOpenIDTemplate:   "该 QQ 身份有其他注册校验在途或已绑定车手通行证，请勿重复申请。",
			NoIdentityTemplate:  "无法识别你的群身份，请确认已在 QQ 群设置中允许机器人获取群信息。",
			Enabled:             true,
		},
		{
			ID:             "preset-reset",
			Kind:           "reply",
			Keyword:        "我需要重置密码",
			Action:         "reset_password",
			Conditions:     []RuleCondition{},
			MatchAll:       true,
			Template:       "车手「{{paddock_name}}」，您的重置码已生成：\n\n{{code}}\n\n30 分钟内有效，请在围场页用「忘记密码」功能提交新密码。",
			NoUserTemplate: "找不到该 QQ 身份对应的车手账号，您尚未申请通行证，请到模块 App 围场页进行注册。",
			Enabled:        true,
		},
		{
			ID:             "preset-query-name",
			Kind:           "reply",
			Keyword:        "查询用户名",
			Action:         "query_username",
			Conditions:     []RuleCondition{},
			MatchAll:       true,
			Template:       "您的用户名是：\n\n{{paddock_name}}",
			NoUserTemplate: "找不到该 QQ 身份对应的车手账号，您尚未申请通行证，请到模块 App 围场页进行注册。",
			Enabled:        true,
		},
		{
			ID:           "preset-bc-alltime",
			Kind:         "broadcast",
			Conditions:   []RuleCondition{{Field: "event", Op: "equals", Value: "record_alltime"}},
			MatchAll:     true,
			Template:     "# 纪录快讯\n{{at_me}}\n{{paddock_id}} 号车手\n***{{paddock_name}}***\n{{track}}\n{{lap}}\n刷新了全服历史最快圈速！",
			GoldTemplate: "# 纪录快讯\n{{at_me}}\n{{paddock_id}} 号车手\n***{{paddock_name}}***\n{{track}}\n{{lap}}\n刷新了全服历史最快圈速！\n本圈辅助全关，获得金标认证！",
			Enabled:      true,
		},
		{
			ID:           "preset-bc-version",
			Kind:         "broadcast",
			Conditions:   []RuleCondition{{Field: "event", Op: "equals", Value: "record_version"}},
			MatchAll:     true,
			Template:     "# 纪录快讯\n{{at_me}}\n{{paddock_id}} 号车手\n***{{paddock_name}}***\n{{track}}\n{{lap}}\n刷新了 {{version}} 版本的全服最快圈速！",
			GoldTemplate: "# 纪录快讯\n{{at_me}}\n{{paddock_id}} 号车手\n***{{paddock_name}}***\n{{track}}\n{{lap}}\n刷新了 {{version}} 版本的全服最快圈速！\n本圈辅助全关，获得金标认证！",
			Enabled:      true,
		},
	}
}

// LoadRules loads configs["bot_message_rules"].
// Critical contract: if the key exists in DB (even as "[]" or invalid JSON), NEVER fall back to PresetRules().
func LoadRules(ctx context.Context, pool *pgxpool.Pool) ([]BotRule, bool, error) {
	raw, exists, err := model.GetConfigOpt(ctx, pool, "bot_message_rules")
	if err != nil {
		return nil, false, err
	}
	if !exists {
		return PresetRules(), false, nil
	}
	var rules []BotRule
	if err := json.Unmarshal([]byte(raw), &rules); err != nil {
		// Key exists -> preserve empty rather than silently overwriting with presets.
		common.SysWarn("bot", "invalid bot_message_rules JSON in DB (never falling back to presets): %v", err)
		return []BotRule{}, true, err
	}
	for i := range rules {
		if rules[i].Kind == "broadcast" {
			// Guard against legacy admin UI bug storing action='reply' on broadcast rules.
			rules[i].Action = ""
		}
		if rules[i].Conditions == nil {
			rules[i].Conditions = []RuleCondition{}
		}
	}
	return rules, true, nil
}

// SaveRules persists rules safely with before/after diff audit logging.
func SaveRules(ctx context.Context, pool *pgxpool.Pool, actor string, rules []BotRule) error {
	before, _, _ := LoadRules(ctx, pool)
	for i := range rules {
		if rules[i].Kind == "broadcast" {
			rules[i].Action = ""
		}
		if rules[i].Conditions == nil {
			rules[i].Conditions = []RuleCondition{}
		}
	}
	raw, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	if err := model.SetConfig(ctx, pool, "bot_message_rules", string(raw)); err != nil {
		return err
	}
	model.WriteAppLog(pool, "info", "admin", "save_bot_rules", actor,
		fmt.Sprintf("保存消息规则（%d → %d 条）", len(before), len(rules)),
		map[string]any{
			"before_count": len(before),
			"after_count":  len(rules),
			"before":       before,
			"after":        rules,
		})
	return nil
}

// Platform distinguishes QQ and Telegram execution contexts cleanly.
type BotPlatform string

const (
	PlatformQQ       BotPlatform = "qq"
	PlatformTelegram BotPlatform = "tg"
)

// IncomingBotMessage normalizes an inbound group/private message from either platform.
type IncomingBotMessage struct {
	Platform         BotPlatform
	Scene            string // "group" | "c2c" (QQ) or "group" | "supergroup" | "private" (TG)
	ChatID           string // group_openid (QQ) or strconv.FormatInt(chatID, 10) (TG)
	UserIdentity     string // member_openid / user_openid (QQ) or strconv.FormatInt(tgID, 10) (TG)
	DisplayName      string // QQ author username / TG first+last name
	TelegramUsername string // TG @username without @
	RawText          string
}

// DriverIdentityResult holds resolved paddock account info for template interpolation.
type DriverIdentityResult struct {
	UserID           uuid.UUID
	Username         string
	RegSeq           int64
	MemberOpenID     *string
	TelegramID       *int64
	TelegramUsername *string
}

// ReplySegmentType marks rich-text formatting segments for platform-native rendering (e.g. TG UTF-16 entities).
type ReplySegmentType int

const (
	SegPlain ReplySegmentType = iota
	SegBold
	SegMention // "@username" or text_mention by telegram_id
)

// BotReplySegment enables cross-platform styled messages without Telegram parse_mode fragility.
type BotReplySegment struct {
	Type             ReplySegmentType
	Text             string
	TelegramID       int64
	TelegramUsername string
	QQOpenID         string
}

// BotResponse carries the rendered message segments and convenience plain text.
type BotResponse struct {
	Text     string
	Segments []BotReplySegment
}

// MatchesAnyBotCommand reports whether msg matches at least one enabled reply rule
// without executing any side effects (no DB writes, no code consumption).
func MatchesAnyBotCommand(ctx context.Context, pool *pgxpool.Pool, msg IncomingBotMessage) bool {
	rules, _, err := LoadRules(ctx, pool)
	if err != nil && len(rules) == 0 {
		return false
	}
	return matchesAnyBotCommandInRules(rules, msg)
}

func matchesAnyBotCommandInRules(rules []BotRule, msg IncomingBotMessage) bool {
	normalized := strings.ReplaceAll(msg.RawText, "＃", "#")
	trimmed := strings.TrimSpace(normalized)
	if trimmed == "" {
		return false
	}
	for _, rule := range rules {
		if !rule.Enabled || rule.Kind != "reply" {
			continue
		}
		if matched, _ := matchRule(rule, normalized, trimmed, msg); matched {
			return true
		}
	}
	return false
}

// ProcessBotMessage evaluates BotRules against an inbound message across QQ or Telegram.
func ProcessBotMessage(ctx context.Context, pool *pgxpool.Pool, msg IncomingBotMessage) (*BotResponse, error) {
	rules, _, err := LoadRules(ctx, pool)
	if err != nil && len(rules) == 0 {
		return nil, err
	}

	normalized := strings.ReplaceAll(msg.RawText, "＃", "#")
	trimmed := strings.TrimSpace(normalized)
	if trimmed == "" {
		return nil, nil
	}

	for _, rule := range rules {
		if !rule.Enabled || rule.Kind != "reply" {
			continue
		}
		matched, after := matchRule(rule, normalized, trimmed, msg)
		if !matched {
			continue
		}
		switch rule.Action {
		case "reg_code":
			return handleRegCodeAction(ctx, pool, rule, msg, after)
		case "reset_password":
			return handleResetPasswordAction(ctx, pool, rule, msg)
		case "query_username":
			return handleQueryUsernameAction(ctx, pool, rule, msg)
		default:
			return handlePlainReplyAction(ctx, pool, rule, msg)
		}
	}
	return nil, nil
}

func matchRule(rule BotRule, rawNormalized, trimmed string, msg IncomingBotMessage) (bool, string) {
	// Evaluate conditions first.
	if !evalConditions(rule.Conditions, rule.MatchAll, map[string]string{
		"content": trimmed,
		"scene":   msg.Scene,
		"chat_id": msg.ChatID,
		"event":   "",
	}) {
		return false, ""
	}

	kw := strings.TrimSpace(rule.Keyword)
	switch rule.Action {
	case "reg_code":
		if kw == "" {
			return false, ""
		}
		idx := strings.Index(rawNormalized, kw)
		if idx < 0 {
			return false, ""
		}
		rest := strings.TrimSpace(rawNormalized[idx+len(kw):])
		// Must explicitly contain '#' to prevent casual chatter mentioning "申请围场通行证" from triggering errors.
		if !strings.HasPrefix(rest, "#") {
			return false, ""
		}
		code := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(rest, "#")))
		// Stop at whitespace if user trailed more text.
		if sp := strings.IndexAny(code, " \t\r\n"); sp >= 0 {
			code = code[:sp]
		}
		return true, code

	case "reset_password", "query_username":
		if kw == "" {
			return false, ""
		}
		// Strict exact match per BOT_RULES_ANALYSIS / CHANGELOG anti-mistrigger rule.
		if trimmed == kw {
			return true, ""
		}
		return false, ""

	default:
		if kw == "" {
			// Empty keyword allowed when conditions exist.
			return len(rule.Conditions) > 0, ""
		}
		mode := rule.MatchMode
		if mode == "" {
			mode = "contains"
		}
		switch mode {
		case "exact":
			return trimmed == kw, ""
		case "startswith", "prefix":
			return strings.HasPrefix(trimmed, kw), strings.TrimSpace(strings.TrimPrefix(trimmed, kw))
		default:
			return strings.Contains(trimmed, kw), ""
		}
	}
}

func evalConditions(conds []RuleCondition, matchAll bool, fields map[string]string) bool {
	if len(conds) == 0 {
		return true
	}
	for _, c := range conds {
		val := fields[c.Field]
		var ok bool
		switch c.Op {
		case "equals", "eq":
			ok = val == c.Value
		case "not_equals", "ne":
			ok = val != c.Value
		case "contains":
			ok = strings.Contains(val, c.Value)
		case "not_contains":
			ok = !strings.Contains(val, c.Value)
		case "startswith":
			ok = strings.HasPrefix(val, c.Value)
		case "endswith":
			ok = strings.HasSuffix(val, c.Value)
		default:
			ok = false
		}
		if matchAll && !ok {
			return false
		}
		if !matchAll && ok {
			return true
		}
	}
	return matchAll
}

func handleRegCodeAction(ctx context.Context, pool *pgxpool.Pool, rule BotRule, msg IncomingBotMessage, code string) (*BotResponse, error) {
	if msg.UserIdentity == "" {
		tpl := firstNonEmpty(rule.NoIdentityTemplate, "无法识别你的身份，请确认在群内发言且群已授权机器人获取成员信息。")
		return renderBotTemplate(tpl, msg, nil, code, "缺少身份凭据"), nil
	}
	if msg.Platform == PlatformQQ && msg.Scene == "c2c" {
		return plainResp("注册校验需要在群内完成：请在群里发送「" + rule.Keyword + "#校验码」"), nil
	}

	// Check pending registration by code.
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var username, passHash string
	var expiresAt time.Time
	err = tx.QueryRow(ctx, `
		DELETE FROM pending_regs
		WHERE reg_code = $1 AND status = 'pending' AND expires_at > now()
		RETURNING username, pass_hash, expires_at
	`, code).Scan(&username, &passHash, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		reason := fmt.Sprintf("校验码 %s 无效或已过期", code)
		tpl := firstNonEmpty(rule.InvalidCodeTemplate, rule.FailTemplate, "校验码 {{code}} 无效或已过期，请在围场页重新申请。")
		return renderBotTemplate(tpl, msg, nil, code, reason), nil
	}
	if err != nil {
		return nil, err
	}
	_ = expiresAt

	// Ensure identity is not already registered on users.
	var existingName string
	var dupErr error
	if msg.Platform == PlatformQQ {
		dupErr = tx.QueryRow(ctx, `SELECT username FROM users WHERE member_openid = $1`, msg.UserIdentity).Scan(&existingName)
	} else {
		var tgID int64
		_, _ = fmt.Sscan(msg.UserIdentity, &tgID)
		dupErr = tx.QueryRow(ctx, `SELECT username FROM users WHERE telegram_id = $1`, tgID).Scan(&existingName)
	}
	if dupErr == nil {
		// Identity already bound -> abort TX so pending_reg stays valid if needed? Or return conflict message!
		reason := fmt.Sprintf("该身份已绑定车手「%s」", existingName)
		tpl := firstNonEmpty(rule.DupOpenIDTemplate, rule.FailTemplate, "该身份有其他注册校验在途或已绑定车手通行证，请勿重复申请。")
		return renderBotTemplate(tpl, msg, nil, code, reason), nil
	} else if !errors.Is(dupErr, pgx.ErrNoRows) {
		return nil, dupErr
	}

	// Allocate smallest unused positive reg_seq (falling back to sequence if contiguous) cleanly in transaction.
	var regSeq int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(
			(SELECT gs.n FROM generate_series(1, COALESCE((SELECT MAX(reg_seq) FROM users), 0) + 1) AS gs(n)
			 WHERE NOT EXISTS (SELECT 1 FROM users WHERE reg_seq = gs.n)
			 ORDER BY gs.n LIMIT 1),
			nextval('user_reg_seq')
		)
	`).Scan(&regSeq); err != nil {
		return nil, err
	}
	// Sync sequence past allocated regSeq so future sequences never collide.
	_, _ = tx.Exec(ctx, `SELECT setval('user_reg_seq', GREATEST((SELECT last_value FROM user_reg_seq), $1))`, regSeq)

	uid, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}

	if msg.Platform == PlatformQQ {
		_, err = tx.Exec(ctx, `
			INSERT INTO users (id, username, pass_hash, member_openid, reg_seq)
			VALUES ($1, $2, $3, $4, $5)
		`, uid, username, passHash, msg.UserIdentity, regSeq)
	} else {
		var tgID int64
		_, _ = fmt.Sscan(msg.UserIdentity, &tgID)
		var tgUN *string
		if u := strings.TrimPrefix(strings.TrimSpace(msg.TelegramUsername), "@"); u != "" {
			tgUN = &u
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO users (id, username, pass_hash, telegram_id, telegram_username, reg_seq)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, uid, username, passHash, tgID, tgUN, regSeq)
	}
	if err != nil {
		reason := "该身份或用户名已被占用"
		tpl := firstNonEmpty(rule.DupOpenIDTemplate, rule.FailTemplate, reason)
		return renderBotTemplate(tpl, msg, nil, code, reason), nil
	}

	_ = model.WriteAppLogTx(ctx, tx, "info", "bot", "user_register", username,
		fmt.Sprintf("车手「%s」通过 %s 完成通行证注册 (#%d)", username, strings.ToUpper(string(msg.Platform)), regSeq),
		map[string]any{"user_id": uid.String(), "reg_seq": regSeq, "platform": msg.Platform})

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	driver := &DriverIdentityResult{
		UserID:   uid,
		Username: username,
		RegSeq:   regSeq,
	}
	if msg.Platform == PlatformQQ {
		oid := msg.UserIdentity
		driver.MemberOpenID = &oid
	} else {
		var tgID int64
		_, _ = fmt.Sscan(msg.UserIdentity, &tgID)
		driver.TelegramID = &tgID
		if msg.TelegramUsername != "" {
			un := msg.TelegramUsername
			driver.TelegramUsername = &un
		}
	}
	return renderBotTemplate(rule.Template, msg, driver, code, ""), nil
}

func handleResetPasswordAction(ctx context.Context, pool *pgxpool.Pool, rule BotRule, msg IncomingBotMessage) (*BotResponse, error) {
	if msg.UserIdentity == "" {
		tpl := firstNonEmpty(rule.NoIdentityTemplate, rule.FailTemplate, "无法识别你的账号身份。")
		return renderBotTemplate(tpl, msg, nil, "", "身份未知"), nil
	}
	driver, err := lookupDriverByPlatform(ctx, pool, msg.Platform, msg.UserIdentity)
	if errors.Is(err, pgx.ErrNoRows) {
		tpl := firstNonEmpty(rule.NoUserTemplate, rule.FailTemplate, "找不到该身份对应的车手账号，您尚未申请通行证，请到模块 App 围场页进行注册。")
		return renderBotTemplate(tpl, msg, nil, "", "用户不存在"), nil
	}
	if err != nil {
		return nil, err
	}

	resetCode, err := common.GenerateCode(8)
	if err != nil {
		return nil, err
	}
	exp := time.Now().Add(constant.ResetCodeDuration)

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM reset_codes WHERE user_id = $1`, driver.UserID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO reset_codes (code, user_id, expires_at) VALUES ($1, $2, $3)`, resetCode, driver.UserID, exp); err != nil {
		return nil, err
	}
	_ = model.WriteAppLogTx(ctx, tx, "info", "bot", "reset_code_issued", driver.Username,
		fmt.Sprintf("通过 %s 生成密码重置码", strings.ToUpper(string(msg.Platform))),
		map[string]any{"user_id": driver.UserID.String(), "platform": msg.Platform})
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return renderBotTemplate(rule.Template, msg, driver, resetCode, ""), nil
}

func handleQueryUsernameAction(ctx context.Context, pool *pgxpool.Pool, rule BotRule, msg IncomingBotMessage) (*BotResponse, error) {
	if msg.UserIdentity == "" {
		tpl := firstNonEmpty(rule.NoIdentityTemplate, rule.FailTemplate, "无法识别你的账号身份。")
		return renderBotTemplate(tpl, msg, nil, "", "身份未知"), nil
	}
	driver, err := lookupDriverByPlatform(ctx, pool, msg.Platform, msg.UserIdentity)
	if errors.Is(err, pgx.ErrNoRows) {
		tpl := firstNonEmpty(rule.NoUserTemplate, rule.FailTemplate, "找不到该身份对应的车手账号，您尚未申请通行证，请到模块 App 围场页进行注册。")
		return renderBotTemplate(tpl, msg, nil, "", "用户不存在"), nil
	}
	if err != nil {
		return nil, err
	}
	return renderBotTemplate(rule.Template, msg, driver, "", ""), nil
}

func handlePlainReplyAction(ctx context.Context, pool *pgxpool.Pool, rule BotRule, msg IncomingBotMessage) (*BotResponse, error) {
	needsAccount := strings.Contains(rule.Template, "{{paddock_name}}") ||
		strings.Contains(rule.Template, "{{paddock_id}}") ||
		strings.Contains(rule.Template, "{{at_me}}")

	var driver *DriverIdentityResult
	if msg.UserIdentity != "" {
		d, err := lookupDriverByPlatform(ctx, pool, msg.Platform, msg.UserIdentity)
		if err == nil {
			driver = d
		}
	}
	if needsAccount && msg.UserIdentity == "" {
		tpl := firstNonEmpty(rule.NoIdentityTemplate, rule.FailTemplate, "无法识别你的群身份。")
		return renderBotTemplate(tpl, msg, nil, "", "缺少身份"), nil
	}
	if needsAccount && driver == nil {
		tpl := firstNonEmpty(rule.NoUserTemplate, rule.FailTemplate, "找不到对应的车手账号，您尚未申请通行证。")
		return renderBotTemplate(tpl, msg, nil, "", "未绑定账号"), nil
	}
	return renderBotTemplate(rule.Template, msg, driver, "", ""), nil
}

func lookupDriverByPlatform(ctx context.Context, pool *pgxpool.Pool, platform BotPlatform, identity string) (*DriverIdentityResult, error) {
	var res DriverIdentityResult
	var err error
	if platform == PlatformQQ {
		err = pool.QueryRow(ctx, `
			SELECT id, username, reg_seq, member_openid, telegram_id, telegram_username
			FROM users WHERE member_openid = $1
		`, identity).Scan(&res.UserID, &res.Username, &res.RegSeq, &res.MemberOpenID, &res.TelegramID, &res.TelegramUsername)
	} else {
		var tgID int64
		if _, scanErr := fmt.Sscan(identity, &tgID); scanErr != nil {
			return nil, pgx.ErrNoRows
		}
		err = pool.QueryRow(ctx, `
			SELECT id, username, reg_seq, member_openid, telegram_id, telegram_username
			FROM users WHERE telegram_id = $1
		`, tgID).Scan(&res.UserID, &res.Username, &res.RegSeq, &res.MemberOpenID, &res.TelegramID, &res.TelegramUsername)
	}
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// RecordBroadcastEvent carries new record context for QQ & Telegram broadcast fan-out.
type RecordBroadcastEvent struct {
	EventKind        string // "record_alltime" | "record_version"
	GPIndex          int
	TrackName        string
	LapMs            int32
	LapDisplay       string
	VersionCode      int32
	VersionName      string
	ZeroAssist       bool
	UserID           uuid.UUID
	Username         string
	RegSeq           int64
	MemberOpenID     *string
	TelegramID       *int64
	TelegramUsername *string
}

var broadcastWG sync.WaitGroup

// WaitBroadcasts blocks until all in-flight asynchronous broadcast goroutines finish.
func WaitBroadcasts() {
	broadcastWG.Wait()
}

// DrainBroadcastQueues drains and returns all pending QQ texts and Telegram responses currently in outbound queues.
func DrainBroadcastQueues() (qqTexts []string, tgResps []*BotResponse) {
	for {
		select {
		case job := <-qqQueue:
			qqTexts = append(qqTexts, job.content)
		default:
			goto drainTG
		}
	}
drainTG:
	for {
		select {
		case job := <-tgQueue:
			tgResps = append(tgResps, job.resp)
		default:
			return qqTexts, tgResps
		}
	}
}

// RecordSnapshot captures the current lap time and holder user ID from a records row.
type RecordSnapshot struct {
	LapMs  int32
	UserID uuid.UUID
}

// DimRecords holds both tiers of records for a (gp_index, version_code) dimension.
type DimRecords struct {
	Alltime *RecordSnapshot
	Version *RecordSnapshot
}

type dimQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func queryDimRecords(ctx context.Context, q dimQuerier, gpIndex int16, versionCode int32) DimRecords {
	var out DimRecords
	rows, err := q.Query(ctx, `
		SELECT kind, lap_ms, user_id
		FROM records
		WHERE gp_index = $1
		  AND ((kind = 'alltime' AND version_code = 0) OR (kind = 'version' AND version_code = $2))
	`, gpIndex, versionCode)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var lapMs int32
		var uid uuid.UUID
		if err := rows.Scan(&kind, &lapMs, &uid); err == nil {
			snap := &RecordSnapshot{LapMs: lapMs, UserID: uid}
			switch kind {
			case "alltime":
				out.Alltime = snap
			case "version":
				out.Version = snap
			}
		}
	}
	return out
}

// SnapshotDimRecordsTx reads the current alltime and version records within tx prior to recalculation.
func SnapshotDimRecordsTx(ctx context.Context, tx pgx.Tx, gpIndex int16, versionCode int32) DimRecords {
	return queryDimRecords(ctx, tx, gpIndex, versionCode)
}

func sameRecordSnapshot(a, b *RecordSnapshot) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.LapMs == b.LapMs && a.UserID == b.UserID
}

func recordMatchesLap(snap *RecordSnapshot, targetLapMs int32, targetUserID uuid.UUID) bool {
	if snap == nil {
		return false
	}
	if targetLapMs > 0 && snap.LapMs != targetLapMs {
		return false
	}
	if targetUserID != uuid.Nil && snap.UserID != targetUserID {
		return false
	}
	return true
}

func resolveWinningRecord(alltimeMatch, versionMatch bool, cur DimRecords) (evKind string, winner *RecordSnapshot) {
	// Alltime takes strict precedence over version (matching mobile upload toast & pre-2.0.0 Rust broadcast).
	if alltimeMatch && cur.Alltime != nil {
		return "record_alltime", cur.Alltime
	}
	if versionMatch && cur.Version != nil {
		return "record_version", cur.Version
	}
	return "", nil
}

func buildRecordBroadcastEvent(ctx context.Context, pool *pgxpool.Pool, gpIndex int16, versionCode int32, evKind string, winner *RecordSnapshot) (RecordBroadcastEvent, bool) {
	if winner == nil {
		return RecordBroadcastEvent{}, false
	}
	var username string
	var regSeq int64
	var memberOpenID, tgUsername *string
	var tgID *int64
	if err := pool.QueryRow(ctx, `
		SELECT username, reg_seq, member_openid, telegram_id, telegram_username
		FROM users WHERE id = $1
	`, winner.UserID).Scan(&username, &regSeq, &memberOpenID, &tgID, &tgUsername); err != nil {
		return RecordBroadcastEvent{}, false
	}

	// Alltime rows in records store version_code=0, so resolve gold status across all non-hidden versions for alltime.
	var verFilter *int32
	if evKind != "record_alltime" {
		vc := versionCode
		verFilter = &vc
	}
	actualVer := versionCode
	var zeroAssist bool
	var pedalMode, tcMode, tcStrength, absMode, absStrength *string
	var winningVer int32
	if err := pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT l.pedal_mode, l.tc_mode, l.tc_strength, l.abs_mode, l.abs_strength, l.version_code
		FROM laps l
		JOIN users u ON u.id = l.user_id
		WHERE l.gp_index = $1
		  AND ($2::int IS NULL OR l.version_code = $2::int)
		  AND l.user_id = $3
		  AND l.lap_ms = $4
		  AND NOT %s
		ORDER BY l.created_at ASC, l.id ASC
		LIMIT 1
	`, model.AutoHiddenSQLExpr), gpIndex, verFilter, winner.UserID, winner.LapMs).Scan(
		&pedalMode, &tcMode, &tcStrength, &absMode, &absStrength, &winningVer,
	); err == nil {
		_, _, _, _, zeroAssist = (model.AssistConfig{
			PedalMode:   pedalMode,
			TCMode:      tcMode,
			TCStrength:  tcStrength,
			ABSMode:     absMode,
			ABSStrength: absStrength,
		}).DerivedBooleans()
		if winningVer > 0 {
			actualVer = winningVer
		}
	}

	verName := constant.VersionDisplay(actualVer)
	if verName == "" {
		verName = strconv.Itoa(int(actualVer))
	}

	return RecordBroadcastEvent{
		EventKind:        evKind,
		GPIndex:          int(gpIndex),
		TrackName:        constant.TrackName(int(gpIndex)),
		LapMs:            winner.LapMs,
		LapDisplay:       common.FormatLapMs(winner.LapMs),
		VersionCode:      actualVer,
		VersionName:      verName,
		ZeroAssist:       zeroAssist,
		UserID:           winner.UserID,
		Username:         username,
		RegSeq:           regSeq,
		MemberOpenID:     memberOpenID,
		TelegramID:       tgID,
		TelegramUsername: tgUsername,
	}, true
}

// BroadcastLapChange inspects committed records after an admin add/edit and triggers BroadcastRecordAsync
// when targetLapMs (held by targetUserID when provided) holds the current alltime or version record.
func BroadcastLapChange(pool *pgxpool.Pool, gpIndex int16, versionCode, targetLapMs int32, targetUserID uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cur := queryDimRecords(ctx, pool, gpIndex, versionCode)
	allHit := recordMatchesLap(cur.Alltime, targetLapMs, targetUserID)
	verHit := recordMatchesLap(cur.Version, targetLapMs, targetUserID)
	evKind, winner := resolveWinningRecord(allHit, verHit, cur)
	if ev, ok := buildRecordBroadcastEvent(ctx, pool, gpIndex, versionCode, evKind, winner); ok {
		BroadcastRecordAsync(pool, ev)
	}
}

// BroadcastLapChangeIfChanged compares pre-recalc and post-commit records after an admin delete and triggers
// BroadcastRecordAsync only when a record changed and a replacement record remains.
func BroadcastLapChangeIfChanged(pool *pgxpool.Pool, gpIndex int16, versionCode int32, before DimRecords) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cur := queryDimRecords(ctx, pool, gpIndex, versionCode)
	allChanged := !sameRecordSnapshot(before.Alltime, cur.Alltime)
	verChanged := !sameRecordSnapshot(before.Version, cur.Version)
	if !allChanged && !verChanged {
		return
	}
	evKind, winner := resolveWinningRecord(allChanged, verChanged, cur)
	if ev, ok := buildRecordBroadcastEvent(ctx, pool, gpIndex, versionCode, evKind, winner); ok {
		BroadcastRecordAsync(pool, ev)
	}
}

// BroadcastRecordAsync sends enabled broadcast rules across QQ broadcast groups and Telegram broadcast chats.
func BroadcastRecordAsync(pool *pgxpool.Pool, ev RecordBroadcastEvent) {
	broadcastWG.Add(1)
	go func() {
		defer broadcastWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		rules, _, err := LoadRules(ctx, pool)
		if err != nil {
			return
		}

		for _, rule := range rules {
			if !rule.Enabled || rule.Kind != "broadcast" {
				continue
			}
			if !evalConditions(rule.Conditions, rule.MatchAll, map[string]string{
				"event":   ev.EventKind,
				"track":   ev.TrackName,
				"version": ev.VersionName,
			}) {
				continue
			}
			tpl := rule.Template
			if ev.ZeroAssist && strings.TrimSpace(rule.GoldTemplate) != "" {
				tpl = rule.GoldTemplate
			}
			if strings.TrimSpace(tpl) == "" {
				continue
			}

			// 1. QQ Broadcast Groups
			qqGroupsRaw, _ := model.GetConfig(ctx, pool, "bot_broadcast_groups")
			for _, gid := range splitCSV(qqGroupsRaw) {
				resp := renderBroadcastTemplate(tpl, PlatformQQ, ev)
				if resp.Text != "" {
					EnqueueQQDirect(gid, resp.Text)
				}
			}

			// 2. Telegram Broadcast Chats
			tgChatsRaw, _ := model.GetConfig(ctx, pool, "tg_broadcast_chats")
			for _, cidStr := range splitCSV(tgChatsRaw) {
				var chatID int64
				if _, err := fmt.Sscan(cidStr, &chatID); err == nil && chatID != 0 {
					resp := renderBroadcastTemplate(tpl, PlatformTelegram, ev)
					if resp.Text != "" {
						EnqueueTelegramMessage(chatID, 0, resp)
					}
				}
			}
		}
	}()
}

// RenderBroadcastForPlatform builds platform-specific segments & text for a broadcast rule (exported for tests!).
func RenderBroadcastForPlatform(tpl string, platform BotPlatform, ev RecordBroadcastEvent) *BotResponse {
	return renderBroadcastTemplate(tpl, platform, ev)
}

func renderBroadcastTemplate(tpl string, platform BotPlatform, ev RecordBroadcastEvent) *BotResponse {
	// Resolve platform-appropriate @mention token (no identity -> empty string, never degrades).
	hasAt := false
	switch platform {
	case PlatformQQ:
		hasAt = ev.MemberOpenID != nil && *ev.MemberOpenID != ""
	case PlatformTelegram:
		hasAt = (ev.TelegramUsername != nil && *ev.TelegramUsername != "") || ev.TelegramID != nil
	}

	replacements := map[string]string{
		"{{paddock_name}}": ev.Username,
		"{{paddock_id}}":   fmt.Sprintf("%d", ev.RegSeq),
		"{{track}}":        ev.TrackName,
		"{{lap}}":          ev.LapDisplay,
		"{{lap_ms}}":       ev.LapDisplay,
		"{{version}}":      ev.VersionName,
		"{{version_name}}": ev.VersionName,
		"{{qq_name}}":      ev.Username,
		"{{code}}":         "",
		"{{reason}}":       "",
	}

	raw := tpl
	for k, v := range replacements {
		raw = strings.ReplaceAll(raw, k, v)
	}
	if !hasAt {
		// Remove line-only {{at_me}}\n gracefully to prevent blank dangling line.
		raw = strings.ReplaceAll(raw, "{{at_me}}\n", "")
		raw = strings.ReplaceAll(raw, "{{at_me}}", "")
	}

	if platform == PlatformQQ {
		if hasAt {
			atStr := fmt.Sprintf("<qqbot-at-user id=\"%s\" />", *ev.MemberOpenID)
			raw = strings.ReplaceAll(raw, "{{at_me}}", atStr)
		}
		return plainResp(raw)
	}

	// Telegram rich segments (parses # Heading, ***Bold***, and {{at_me}} into styled MessageEntity spans).
	return parseMarkdownLikeToTelegramSegments(raw, ev.TelegramID, ev.TelegramUsername, ev.Username)
}

func renderBotTemplate(tpl string, msg IncomingBotMessage, driver *DriverIdentityResult, code, reason string) *BotResponse {
	var pname, pid string
	if driver != nil {
		pname = driver.Username
		pid = fmt.Sprintf("%d", driver.RegSeq)
	}
	raw := tpl
	raw = strings.ReplaceAll(raw, "{{paddock_name}}", pname)
	raw = strings.ReplaceAll(raw, "{{paddock_id}}", pid)
	raw = strings.ReplaceAll(raw, "{{code}}", code)
	raw = strings.ReplaceAll(raw, "{{reason}}", reason)
	raw = strings.ReplaceAll(raw, "{{qq_name}}", msg.DisplayName)

	var tgID *int64
	var tgUN *string
	var qqOID string
	if msg.Platform == PlatformQQ && msg.UserIdentity != "" {
		qqOID = msg.UserIdentity
	} else if msg.Platform == PlatformTelegram && msg.UserIdentity != "" {
		var id int64
		_, _ = fmt.Sscan(msg.UserIdentity, &id)
		if id != 0 {
			tgID = &id
		}
		if msg.TelegramUsername != "" {
			u := msg.TelegramUsername
			tgUN = &u
		} else if driver != nil && driver.TelegramUsername != nil {
			tgUN = driver.TelegramUsername
		}
	}

	if msg.Platform == PlatformQQ {
		if qqOID != "" && msg.Scene == "group" {
			raw = strings.ReplaceAll(raw, "{{at_me}}", fmt.Sprintf("<qqbot-at-user id=\"%s\" />", qqOID))
		} else {
			raw = strings.ReplaceAll(raw, "{{at_me}}\n", "")
			raw = strings.ReplaceAll(raw, "{{at_me}}", "")
		}
		return plainResp(raw)
	}

	if tgID == nil && tgUN == nil {
		raw = strings.ReplaceAll(raw, "{{at_me}}\n", "")
		raw = strings.ReplaceAll(raw, "{{at_me}}", "")
	}
	fallbackDisplay := pname
	if fallbackDisplay == "" {
		fallbackDisplay = msg.DisplayName
	}
	return parseMarkdownLikeToTelegramSegments(raw, tgID, tgUN, fallbackDisplay)
}

func parseMarkdownLikeToTelegramSegments(raw string, tgID *int64, tgUN *string, fallbackDisplay string) *BotResponse {
	var segs []BotReplySegment
	lines := strings.Split(raw, "\n")
	for li, line := range lines {
		if li > 0 {
			segs = append(segs, BotReplySegment{Type: SegPlain, Text: "\n"})
		}
		if strings.HasPrefix(line, "# ") {
			segs = append(segs, parseInlineTokens(strings.TrimPrefix(line, "# "), true, tgID, tgUN, fallbackDisplay)...)
			continue
		}
		segs = append(segs, parseInlineTokens(line, false, tgID, tgUN, fallbackDisplay)...)
	}

	var plain strings.Builder
	for _, s := range segs {
		plain.WriteString(s.Text)
	}
	return &BotResponse{
		Text:     plain.String(),
		Segments: segs,
	}
}

func parseInlineTokens(line string, forceBold bool, tgID *int64, tgUN *string, fallbackDisplay string) []BotReplySegment {
	var out []BotReplySegment
	rest := line
	for len(rest) > 0 {
		idxAt := strings.Index(rest, "{{at_me}}")
		idxBold := strings.Index(rest, "***")

		nextPos := -1
		tokenType := ""
		if idxAt >= 0 && (nextPos < 0 || idxAt < nextPos) {
			nextPos = idxAt
			tokenType = "at"
		}
		if idxBold >= 0 && (nextPos < 0 || idxBold < nextPos) {
			nextPos = idxBold
			tokenType = "bold"
		}

		if nextPos < 0 {
			st := SegPlain
			if forceBold {
				st = SegBold
			}
			out = append(out, BotReplySegment{Type: st, Text: rest})
			break
		}

		if nextPos > 0 {
			st := SegPlain
			if forceBold {
				st = SegBold
			}
			out = append(out, BotReplySegment{Type: st, Text: rest[:nextPos]})
		}

		if tokenType == "at" {
			var seg BotReplySegment
			seg.Type = SegMention
			if tgUN != nil && *tgUN != "" {
				un := strings.TrimPrefix(*tgUN, "@")
				seg.Text = "@" + un
				seg.TelegramUsername = un
			} else if tgID != nil && *tgID != 0 {
				label := fallbackDisplay
				if label == "" {
					label = fmt.Sprintf("%d", *tgID)
				}
				seg.Text = "@" + label
				seg.TelegramID = *tgID
			}
			if seg.Text != "" {
				out = append(out, seg)
			}
			rest = rest[nextPos+len("{{at_me}}"):]
			continue
		}

		// Bold ***...***
		afterOpen := rest[nextPos+3:]
		closeIdx := strings.Index(afterOpen, "***")
		if closeIdx < 0 {
			st := SegPlain
			if forceBold {
				st = SegBold
			}
			out = append(out, BotReplySegment{Type: st, Text: rest[nextPos:]})
			break
		}
		out = append(out, BotReplySegment{Type: SegBold, Text: afterOpen[:closeIdx]})
		rest = afterOpen[closeIdx+3:]
	}
	return out
}

func plainResp(text string) *BotResponse {
	return &BotResponse{
		Text:     text,
		Segments: []BotReplySegment{{Type: SegPlain, Text: text}},
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}
