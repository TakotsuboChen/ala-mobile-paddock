package constant

import "time"

// Version represents the semantic version injected into /v1/health and admin system info.
var Version = "2.0.0"

const (
	MaxUsernameLen       = 24
	MinPasswordLen       = 6
	MaxPasswordLen       = 128
	MaxAvatarBytes       = 2 * 1024 * 1024 // 2 MiB
	MaxSiteLogoBytes     = 256 * 1024      // 256 KiB
	SessionDuration      = 90 * 24 * time.Hour
	RegCodeDuration      = 30 * time.Minute
	ResetCodeDuration    = 30 * time.Minute
	AccountCooldown      = 30 * 24 * time.Hour
	AppLogRetentionDays  = 90
	AdminRoleSuperAdmin  = 100
	SessionStatusActive  = int16(1)
	SessionStatusRevoked = int16(2)

	AdminRefreshCookieName = "paddock_refresh_token"
	AdminSessionHintCookie = "paddock_has_session"
	RefreshTokenTTL        = 30 * 24 * time.Hour
	AccessTokenTTL         = 15 * time.Minute
	RefreshReplayWindowSec = int64(20)
	MaxAdminActiveSessions = 10

	MaxCarID  = int16(41)
	MaxCarEra = int16(1)
)

// TrackCount is the number of official Ala Mobile tracks (gp_index 0..19).
const TrackCount = 20

// TrackNames maps gp_index 0..19 to display names (matching PADDOCK_PLAN & mobile app).
var TrackNames = [TrackCount]string{
	"🇦🇺 阿尔伯特公园赛道（旧）",
	"🇨🇳 上海国际赛车场",
	"🇧🇭 巴林国际赛车场",
	"🇮🇹 伊莫拉赛道",
	"🇪🇸 加泰罗尼亚赛道（旧）",
	"🇲🇨 摩纳哥赛道",
	"🇨🇦 吉尔·维伦纽夫赛道",
	"🇦🇹 红牛环赛道",
	"🇬🇧 银石赛道",
	"🇩🇪 霍根海姆赛道",
	"🇭🇺 亨格罗宁赛道",
	"🇧🇪 斯帕-弗朗科尔尚赛道",
	"🇮🇹 蒙扎国家赛车场",
	"🇯🇵 铃鹿赛道",
	"🇧🇷 英特拉格斯赛道",
	"🇦🇪 迪拜赛车场",
	"🇸🇬 滨海湾市街赛道",
	"🇦🇺 阿尔伯特公园赛道（新）",
	"🇪🇸 加泰罗尼亚赛道（新）",
	"🇺🇸 迈阿密国际赛道",
}

// TrackName returns the localized display name for gp_index, or a fallback string.
func TrackName(gpIndex int) string {
	if gpIndex >= 0 && gpIndex < TrackCount {
		return TrackNames[gpIndex]
	}
	return "未知赛道"
}

// KnownVersions enumerates supported game versions shown in selectors and formatted displays.
type GameVersionInfo struct {
	Code int32  `json:"code"`
	Name string `json:"name"`
}

var KnownVersions = []GameVersionInfo{
	{Code: 200151, Name: "8.1.0"},
	{Code: 200150, Name: "8.0.6"},
	{Code: 200146, Name: "8.0.4"},
}

// VersionDisplay formats a numeric game version code into a user-friendly string.
func VersionDisplay(code int32) string {
	switch code {
	case 200151:
		return "8.1.0"
	case 200150:
		return "8.0.6"
	case 200146:
		return "8.0.4"
	default:
		return ""
	}
}

// Assist allowed tokens matching score.rs / 0009 migration.
var (
	ValidPedalModes  = map[string]struct{}{"off": {}, "single": {}, "dual": {}, "invalid": {}}
	ValidAssistModes = map[string]struct{}{"default": {}, "custom": {}, "invalid": {}}
	ValidStrengths   = map[string]struct{}{"off": {}, "weak": {}, "medium": {}, "strong": {}, "stock": {}, "invalid": {}}
)
