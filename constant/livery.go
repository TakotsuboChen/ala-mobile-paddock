package constant

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	EraGroundEffect       = int16(0)
	EraActiveAero         = int16(1)
	MaxLiveryPNGBytes     = 32 * 1024 * 1024 // 32 MiB 原始上传缓冲上限
	MaxLiveryFinalPNGBytes = 2 * 1024 * 1024  // 2 MiB 最终规范 PNG 体积上限
	MinLiveryPNGEdge      = 256
	MaxLiveryInputEdge    = 8192
)

// LiveryTeamInfo mirrors tools.alamobile.mod.util.CarCatalog exactly.
type LiveryTeamInfo struct {
	TeamID    int16    `json:"team_id"`
	Era       int16    `json:"era"`
	AssetName string   `json:"asset_name"`
	TeamName  string   `json:"team_name"`
	Aliases   []string `json:"aliases"`
	CarIDs    [2]int16 `json:"car_ids"`
}

var LiveryTeams = []LiveryTeamInfo{
	// 地面效应车型 (era = 0, teamId 0..9)
	{TeamID: 0, Era: EraGroundEffect, AssetName: "mercedes", TeamName: "梅赛德斯-AMG", Aliases: []string{"Mercedes", "Mercedes-AMG", "W14", "汉密尔顿", "拉塞尔"}, CarIDs: [2]int16{0, 1}},
	{TeamID: 1, Era: EraGroundEffect, AssetName: "ferrari", TeamName: "法拉利", Aliases: []string{"Ferrari", "SF-23", "勒克莱尔", "赛恩斯"}, CarIDs: [2]int16{2, 3}},
	{TeamID: 2, Era: EraGroundEffect, AssetName: "redbull", TeamName: "红牛", Aliases: []string{"Red Bull", "RedBull", "RB19", "维斯塔潘", "佩雷兹"}, CarIDs: [2]int16{4, 5}},
	{TeamID: 3, Era: EraGroundEffect, AssetName: "astonmartin", TeamName: "阿斯顿·马丁", Aliases: []string{"Aston Martin", "AMR23", "阿隆索", "斯特罗尔"}, CarIDs: [2]int16{6, 7}},
	{TeamID: 4, Era: EraGroundEffect, AssetName: "williams", TeamName: "威廉姆斯", Aliases: []string{"Williams", "FW45", "阿尔本", "萨金特"}, CarIDs: [2]int16{8, 9}},
	{TeamID: 5, Era: EraGroundEffect, AssetName: "mclaren", TeamName: "迈凯伦", Aliases: []string{"McLaren", "MCL60", "诺里斯", "皮亚斯特里"}, CarIDs: [2]int16{10, 11}},
	{TeamID: 6, Era: EraGroundEffect, AssetName: "alpine", TeamName: "阿尔派", Aliases: []string{"Alpine", "A523", "加斯利", "奥康"}, CarIDs: [2]int16{12, 13}},
	{TeamID: 7, Era: EraGroundEffect, AssetName: "alphatauri", TeamName: "红牛二队", Aliases: []string{"AlphaTauri", "阿尔法托利", "红牛二队", "小红牛", "AT04", "角田"}, CarIDs: [2]int16{14, 15}},
	{TeamID: 8, Era: EraGroundEffect, AssetName: "haas", TeamName: "哈斯", Aliases: []string{"Haas", "VF-23", "霍肯伯格", "马格努森"}, CarIDs: [2]int16{16, 17}},
	{TeamID: 9, Era: EraGroundEffect, AssetName: "alfaromeo", TeamName: "阿尔法·罗密欧", Aliases: []string{"Alfa Romeo", "Sauber", "索伯", "C43", "周冠宇", "博塔斯"}, CarIDs: [2]int16{18, 19}},
	// 主动空力车型 (era = 1, teamId 10..20)
	{TeamID: 10, Era: EraActiveAero, AssetName: "mercedes", TeamName: "梅赛德斯-AMG", Aliases: []string{"Mercedes", "Mercedes-AMG", "W17", "拉塞尔", "安东内利"}, CarIDs: [2]int16{20, 21}},
	{TeamID: 11, Era: EraActiveAero, AssetName: "ferrari", TeamName: "法拉利", Aliases: []string{"Ferrari", "SF-26", "勒克莱尔", "汉密尔顿"}, CarIDs: [2]int16{22, 23}},
	{TeamID: 12, Era: EraActiveAero, AssetName: "redbull", TeamName: "红牛", Aliases: []string{"Red Bull", "RedBull", "RB22", "维斯塔潘", "哈贾尔"}, CarIDs: [2]int16{24, 25}},
	{TeamID: 13, Era: EraActiveAero, AssetName: "astonmartin", TeamName: "阿斯顿·马丁", Aliases: []string{"Aston Martin", "AMR26", "阿隆索", "斯特罗尔"}, CarIDs: [2]int16{26, 27}},
	{TeamID: 14, Era: EraActiveAero, AssetName: "williams", TeamName: "威廉姆斯", Aliases: []string{"Williams", "FW48", "阿尔本", "赛恩斯"}, CarIDs: [2]int16{28, 29}},
	{TeamID: 15, Era: EraActiveAero, AssetName: "mclaren", TeamName: "迈凯伦", Aliases: []string{"McLaren", "MCL40", "诺里斯", "皮亚斯特里"}, CarIDs: [2]int16{30, 31}},
	{TeamID: 16, Era: EraActiveAero, AssetName: "alpine", TeamName: "阿尔派", Aliases: []string{"Alpine", "A526", "加斯利"}, CarIDs: [2]int16{32, 33}},
	{TeamID: 17, Era: EraActiveAero, AssetName: "vcarb", TeamName: "红牛二队", Aliases: []string{"VCARB", "Racing Bulls", "赛牛", "红牛二队", "小红牛", "VCARB 03", "劳森", "林德布拉德"}, CarIDs: [2]int16{34, 35}},
	{TeamID: 18, Era: EraActiveAero, AssetName: "audi", TeamName: "奥迪", Aliases: []string{"Audi", "R26", "霍肯伯格", "博托莱托"}, CarIDs: [2]int16{36, 37}},
	{TeamID: 19, Era: EraActiveAero, AssetName: "haas", TeamName: "哈斯", Aliases: []string{"Haas", "VF-26", "奥康", "贝尔曼"}, CarIDs: [2]int16{38, 39}},
	{TeamID: 20, Era: EraActiveAero, AssetName: "cadillac", TeamName: "凯迪拉克", Aliases: []string{"Cadillac", "MAC-26", "佩雷兹", "博塔斯"}, CarIDs: [2]int16{40, 41}},
}

var teamByID map[int16]LiveryTeamInfo

func init() {
	teamByID = make(map[int16]LiveryTeamInfo, len(LiveryTeams))
	for _, t := range LiveryTeams {
		teamByID[t.TeamID] = t
	}
}

func LookupLiveryTeam(teamID int16) (LiveryTeamInfo, bool) {
	t, ok := teamByID[teamID]
	return t, ok
}

func EraShortName(era int16) string {
	switch era {
	case EraGroundEffect:
		return "地面效应"
	case EraActiveAero:
		return "主动空力"
	default:
		return "未知车型"
	}
}

func EraSlug(era int16) string {
	if era == EraActiveAero {
		return "aa"
	}
	return "ge"
}

func SlotLabel(slotType string) string {
	switch slotType {
	case "livery":
		return "车贴"
	case "suit":
		return "赛车服"
	case "helmet_1":
		return "一号车手头盔"
	case "helmet_2":
		return "二号车手头盔"
	default:
		return slotType
	}
}

func SlotRequirementLabel(slotType string) string {
	switch slotType {
	case "livery":
		return "车贴（1:1 PNG / JPG，自动规范为 1024×1024 / 2048×2048，≤2MB）"
	case "helmet_1", "helmet_2":
		return "头盔（1:1 PNG / JPG，自动规范为 1024×1024 / 2048×2048，≤2MB）"
	case "suit":
		return "赛车服（1:1 PNG / JPG，自动规范为 1024×1024 / 2048×2048，≤2MB）"
	default:
		return slotType
	}
}

func ValidateSlot(era int16, teamID int16, slotType string) (int16, string) {
	t, ok := LookupLiveryTeam(teamID)
	if !ok {
		return -1, "无效的车队 ID"
	}
	if t.Era != era {
		return -1, fmt.Sprintf("车队「%s」属于%s，与所选时代不符", t.TeamName, EraShortName(t.Era))
	}
	switch slotType {
	case "livery", "suit":
		return teamID, ""
	case "helmet_1":
		return teamID * 2, ""
	case "helmet_2":
		return teamID*2 + 1, ""
	default:
		return -1, "无效的涂装槽位类型"
	}
}

func SlotCompositeKey(era int16, teamID int16, slotType string) string {
	return fmt.Sprintf("%d:%d:%s", era, teamID, slotType)
}

func ParseSlotCompositeKey(slotKey string) (int16, int16, string, bool) {
	parts := strings.Split(strings.TrimSpace(slotKey), ":")
	if len(parts) != 3 {
		return 0, 0, "", false
	}
	eVal, err := strconv.Atoi(parts[0])
	if err != nil || (eVal != int(EraGroundEffect) && eVal != int(EraActiveAero)) {
		return 0, 0, "", false
	}
	tVal, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, "", false
	}
	if _, msg := ValidateSlot(int16(eVal), int16(tVal), parts[2]); msg != "" {
		return 0, 0, "", false
	}
	return int16(eVal), int16(tVal), parts[2], true
}

func BuildCanonicalName(era int16, teamID int16, slotType string, year int16, gpSlug string) string {
	t, ok := LookupLiveryTeam(teamID)
	asset := fmt.Sprintf("team_%d", teamID)
	if ok {
		asset = t.AssetName
	}
	slotPart := slotType
	switch slotType {
	case "helmet_1":
		slotPart = "helmet_d1"
	case "helmet_2":
		slotPart = "helmet_d2"
	}
	var suffix string
	if year > 0 && gpSlug != "" {
		suffix = fmt.Sprintf("_%d_%s", year, gpSlug)
	} else if year > 0 {
		suffix = fmt.Sprintf("_%d", year)
	}
	return fmt.Sprintf("%s/%s_%s%s.png", EraSlug(era), asset, slotPart, suffix)
}

func endsWithASCIIAlnum(s string) bool {
	if s == "" {
		return false
	}
	b := s[len(s)-1]
	return (b >= '0' && b <= '9') || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func StandardRealTitle(category string, year int16, gpName string, _ int16) string {
	switch category {
	case "real_regular":
		return fmt.Sprintf("%d 常规涂装", year)
	case "real_special":
		trimmed := strings.TrimSpace(gpName)
		if trimmed == "季前涂装" || trimmed == "季前测试 / 季前发布" {
			return fmt.Sprintf("%d 季前涂装", year)
		}
		if endsWithASCIIAlnum(trimmed) {
			return fmt.Sprintf("%d %s 特殊涂装", year, trimmed)
		}
		return fmt.Sprintf("%d %s特殊涂装", year, trimmed)
	default:
		return ""
	}
}

func RealEraTitleSuffix(era int16) string {
	switch era {
	case EraGroundEffect:
		return "（地效）"
	case EraActiveAero:
		return "（空力）"
	default:
		return ""
	}
}

func StandardRealTitleWithEraSuffix(category string, year int16, gpName string, era int16, includeSuffix bool) string {
	base := StandardRealTitle(category, year, gpName, era)
	if !includeSuffix || base == "" {
		return base
	}
	return base + RealEraTitleSuffix(era)
}

func TeamsForEra(era int16) []LiveryTeamInfo {
	out := make([]LiveryTeamInfo, 0, 11)
	for _, t := range LiveryTeams {
		if t.Era == era {
			out = append(out, t)
		}
	}
	return out
}

func BuildTeamSearchText(teamID int16, slotType string, canonicalName string) string {
	t, ok := LookupLiveryTeam(teamID)
	if !ok {
		return canonicalName
	}
	parts := []string{
		t.TeamName,
		t.AssetName,
		EraShortName(t.Era),
		SlotLabel(slotType),
		canonicalName,
	}
	parts = append(parts, t.Aliases...)
	return strings.Join(parts, " ")
}

func BuildFuzzySubseqPattern(q string) string {
	runes := make([]rune, 0, 16)
	for _, r := range strings.TrimSpace(q) {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			continue
		}
		runes = append(runes, r)
		if len(runes) >= 16 {
			break
		}
	}
	if len(runes) < 2 {
		return ""
	}
	parts := make([]string, len(runes))
	for i, r := range runes {
		parts[i] = escapeRegexRune(r)
	}
	return strings.Join(parts, ".*")
}

func escapeRegexRune(r rune) string {
	switch r {
	case '\\', '.', '+', '*', '?', '^', '$', '(', ')', '[', ']', '{', '}', '|':
		return `\` + string(r)
	default:
		return string(r)
	}
}
