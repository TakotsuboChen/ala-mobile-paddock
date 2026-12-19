package constant

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"sync"
)

//go:embed f1_history_zh.json
var f1HistoryJSONBytes []byte

// HistoryOption represents a localized constructor or driver entry.
type HistoryOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type f1HistoryBundle struct {
	Source       string                         `json:"source"`
	Constructors map[string]string              `json:"constructors"`
	Drivers      map[string]string              `json:"drivers"`
	Seasons      map[string]map[string][]string `json:"seasons"`
}

var (
	f1HistOnce sync.Once
	f1HistData f1HistoryBundle
)

func loadF1History() *f1HistoryBundle {
	f1HistOnce.Do(func() {
		_ = json.Unmarshal(f1HistoryJSONBytes, &f1HistData)
	})
	return &f1HistData
}

// ModelTeamToHistoryConstructorID maps game model teamId (0..20) to f1db constructorId for 2023 & 2026.
var ModelTeamToHistoryConstructorID = map[int16]string{
	// 2023 Ground Effect (era 0)
	0: "mercedes",
	1: "ferrari",
	2: "red-bull",
	3: "aston-martin",
	4: "williams",
	5: "mclaren",
	6: "alpine",
	7: "alphatauri",
	8: "haas",
	9: "alfa-romeo",
	// 2026 Active Aero (era 1)
	10: "mercedes",
	11: "ferrari",
	12: "red-bull",
	13: "aston-martin",
	14: "williams",
	15: "mclaren",
	16: "alpine",
	17: "racing-bulls",
	18: "audi",
	19: "haas",
	20: "cadillac",
}

// NeedsDisplayTeamSplit reports whether a real-livery submission separates model team vs display (livery) team.
func NeedsDisplayTeamSplit(category string, seasonYear *int16) bool {
	if (category != "real_regular" && category != "real_special") || seasonYear == nil {
		return false
	}
	y := *seasonYear
	return y != 2023 && y != 2026
}

// LookupHistoryConstructorName returns the Chinese/fallback display name for a constructor ID.
func LookupHistoryConstructorName(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	name, ok := loadF1History().Constructors[id]
	return name, ok
}

// LookupHistoryDriverName returns the Chinese/fallback display name for a driver ID.
func LookupHistoryDriverName(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	name, ok := loadF1History().Drivers[id]
	return name, ok
}

// HistoryConstructorsForYear lists constructors participating in the given season sorted by ID/name.
func HistoryConstructorsForYear(year int16) []HistoryOption {
	h := loadF1History()
	teamsMap := h.Seasons[strconv.Itoa(int(year))]
	if len(teamsMap) == 0 {
		return nil
	}
	out := make([]HistoryOption, 0, len(teamsMap))
	for cid := range teamsMap {
		name := h.Constructors[cid]
		if name == "" {
			name = cid
		}
		out = append(out, HistoryOption{ID: cid, Name: name})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// HistoryDriversForYearAndConstructor lists drivers competing for a constructor in a season.
func HistoryDriversForYearAndConstructor(year int16, constructorID string) []HistoryOption {
	h := loadF1History()
	teamsMap := h.Seasons[strconv.Itoa(int(year))]
	if len(teamsMap) == 0 {
		return nil
	}
	dids := teamsMap[constructorID]
	if len(dids) == 0 {
		return nil
	}
	out := make([]HistoryOption, 0, len(dids))
	for _, did := range dids {
		name := h.Drivers[did]
		if name == "" {
			name = did
		}
		out = append(out, HistoryOption{ID: did, Name: name})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

// ValidateDriverForSlot checks whether driverID competed for constructorID in year.
func ValidateDriverForSlot(year int16, constructorID, driverID string) (string, bool) {
	if constructorID == "" || driverID == "" {
		return "", false
	}
	h := loadF1History()
	dids := h.Seasons[strconv.Itoa(int(year))][constructorID]
	for _, d := range dids {
		if d == driverID {
			if name, ok := h.Drivers[d]; ok && name != "" {
				return name, true
			}
			return driverID, true
		}
	}
	return "", false
}

// ValidateConstructorForYear checks whether constructorID competed in year.
func ValidateConstructorForYear(year int16, constructorID string) (string, bool) {
	if constructorID == "" {
		return "", false
	}
	h := loadF1History()
	teamsMap := h.Seasons[strconv.Itoa(int(year))]
	if _, ok := teamsMap[constructorID]; !ok {
		return "", false
	}
	if name := h.Constructors[constructorID]; name != "" {
		return name, true
	}
	return constructorID, true
}

// TeamDisplayHeader formats preview headers as "涂装车队（模型：模型车队）" when separated.
func TeamDisplayHeader(displayTeamName, modelTeamName string) string {
	if displayTeamName != "" && displayTeamName != modelTeamName {
		return fmt.Sprintf("%s（模型：%s）", displayTeamName, modelTeamName)
	}
	return modelTeamName
}

// SlotDisplayLabel shows "{driverName}头盔" for helmets with a selected driver.
func SlotDisplayLabel(slotType, driverName string) string {
	if (slotType == "helmet_1" || slotType == "helmet_2") && driverName != "" {
		return driverName + "头盔"
	}
	return SlotLabel(slotType)
}
