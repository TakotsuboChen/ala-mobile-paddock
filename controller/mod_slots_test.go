package controller

import (
	"testing"

	"github.com/TakotsuboChen/ala-mobile-paddock/constant"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/google/uuid"
)

func TestBuildModMergedSlotsApprovedHistory(t *testing.T) {
	resolver := &service.LiveryURLResolver{}
	subID := uuid.New()
	oldPM, oldFM := int16(1), int16(0)
	oldAlonso := "费尔南多·阿隆索"
	oldTeam := "阿斯顿·马丁"

	t.Run("legacy approved merge infers replaced from item_version>1 and clears fake old_preview_url", func(t *testing.T) {
		staged := []model.StagedSubmissionItem{
			{
				SlotKey:    "1:13:helmet_1",
				Era:        1,
				TeamID:     13,
				SlotType:   "helmet_1",
				BlobSHA256: "sha-new",
				PreviewKey: "liveries/staging/a.jpg",
			},
		}
		live := []livePackItemSnapshot{
			{
				SlotKey:        "1:13:helmet_1",
				Era:            1,
				TeamID:         13,
				SlotType:       "helmet_1",
				BlobSHA256:     "sha-new",
				PreviewKey:     "liveries/previews/a_3.jpg",
				StorageBackend: "garage",
				ItemVersion:    3,
			},
		}
		slots, _ := buildModMergedSlots(resolver, subID, "tester", model.SubmissionMeta{}, staged, live, true, true, false)
		if len(slots) != 1 {
			t.Fatalf("expected 1 slot, got %d", len(slots))
		}
		if got := slots[0]["change_status"]; got != "replaced" {
			t.Fatalf("expected change_status=replaced, got %v", got)
		}
		if got := slots[0]["old_preview_url"]; got != "" {
			t.Fatalf("expected empty old_preview_url without snapshot, got %v", got)
		}
	})

	t.Run("legacy approved US GP with flag_overrides keeps added item as added and emits deleted slots with snapshot preview", func(t *testing.T) {
		staged := []model.StagedSubmissionItem{
			{
				SlotKey:    "1:15:helmet_2",
				Era:        1,
				TeamID:     15,
				SlotType:   "helmet_2",
				BlobSHA256: "sha-added",
				PreviewKey: "liveries/staging/b.jpg",
			},
		}
		live := []livePackItemSnapshot{
			{
				SlotKey:        "1:15:helmet_2",
				Era:            1,
				TeamID:         15,
				SlotType:       "helmet_2",
				BlobSHA256:     "sha-added",
				PreviewKey:     "liveries/previews/b_1.jpg",
				StorageBackend: "garage",
				ItemVersion:    1,
			},
			{
				SlotKey:        "1:10:helmet_1",
				Era:            1,
				TeamID:         10,
				SlotType:       "helmet_1",
				BlobSHA256:     "sha-flag",
				PreviewKey:     "liveries/previews/c_1.jpg",
				StorageBackend: "garage",
				ItemVersion:    2,
			},
		}
		meta := model.SubmissionMeta{
			DeletedSlotKeys: []string{"1:15:helmet_1"},
			DeletedSlotSnapshots: []model.DeletedSlotSnapshot{
				{
					SlotKey:        "1:15:helmet_1",
					Era:            1,
					TeamID:         15,
					SlotType:       "helmet_1",
					PreviewKey:     "liveries/previews/del_1.jpg",
					StorageBackend: "garage",
				},
			},
			FlagOverrides: []model.SlotFlagOverride{
				{SlotKey: "1:10:helmet_1", DriverID: "george-russell", DriverName: "乔治·拉塞尔"},
			},
		}
		slots, deleted := buildModMergedSlots(resolver, subID, "tester", meta, staged, live, true, true, false)
		if len(slots) != 2 {
			t.Fatalf("expected 2 slots, got %d", len(slots))
		}
		if got := slots[0]["change_status"]; got != "added" {
			t.Fatalf("expected staged helmet_2 change_status=added, got %v", got)
		}
		if got := slots[0]["old_preview_url"]; got != "" {
			t.Fatalf("expected empty old_preview_url, got %v", got)
		}
		if len(deleted) != 1 || deleted[0]["slot_key"] != "1:15:helmet_1" || deleted[0]["preview_url"] == "" {
			t.Fatalf("expected deleted slot with snapshot preview_url, got: %#v", deleted)
		}
	})

	t.Run("approved create_pack stays added even if later updates bump item_version", func(t *testing.T) {
		staged := []model.StagedSubmissionItem{
			{SlotKey: "1:13:helmet_1", Era: 1, TeamID: 13, SlotType: "helmet_1", BlobSHA256: "sha1"},
		}
		live := []livePackItemSnapshot{
			{SlotKey: "1:13:helmet_1", Era: 1, TeamID: 13, SlotType: "helmet_1", BlobSHA256: "sha1", ItemVersion: 4},
		}
		slots, _ := buildModMergedSlots(resolver, subID, "tester", model.SubmissionMeta{}, staged, live, true, true, true)
		if got := slots[0]["change_status"]; got != "added" {
			t.Fatalf("expected create_pack slot to stay added, got %v", got)
		}
	})

	t.Run("snapshotted approved history preserves replaced compare preview and driver/team diffs", func(t *testing.T) {
		staged := []model.StagedSubmissionItem{
			{
				SlotKey:                "1:13:helmet_1",
				Era:                    1,
				TeamID:                 13,
				SlotType:               "helmet_1",
				DisplayTeamName:        "阿斯顿·马丁F1",
				DriverName:             "兰斯·斯特罗尔",
				BlobSHA256:             "sha-v2",
				ChangeStatus:           "replaced",
				ApprovedPreviewKey:     "liveries/previews/new_3.jpg",
				ApprovedStorageBackend: "garage",
				OldPreviewKey:          "liveries/previews/old_1.jpg",
				OldStorageBackend:      "garage",
				OldPaintMetallic:       &oldPM,
				OldFinishMatte:         &oldFM,
				OldDisplayTeamName:     &oldTeam,
				OldDriverName:          &oldAlonso,
			},
		}
		live := []livePackItemSnapshot{
			{SlotKey: "1:13:helmet_1", Era: 1, TeamID: 13, SlotType: "helmet_1", BlobSHA256: "sha-v3", ItemVersion: 5},
		}
		slots, _ := buildModMergedSlots(resolver, subID, "tester", model.SubmissionMeta{}, staged, live, true, true, false)
		s := slots[0]
		if s["change_status"] != "replaced" {
			t.Fatalf("expected replaced, got %v", s["change_status"])
		}
		if s["old_paint_metallic"] != int16(1) {
			t.Fatalf("expected old_paint_metallic=1, got %v", s["old_paint_metallic"])
		}
		if s["old_preview_url"] == "" || s["preview_url"] == "" || s["old_preview_url"] == s["preview_url"] {
			t.Fatalf("expected distinct approved preview and old preview URLs, got new=%v old=%v", s["preview_url"], s["old_preview_url"])
		}
		if s["driver_changed"] != true || s["old_driver_name"] != oldAlonso || s["driver_name"] != "兰斯·斯特罗尔" {
			t.Fatalf("expected driver diff, got changed=%v old=%v new=%v", s["driver_changed"], s["old_driver_name"], s["driver_name"])
		}
		if s["display_team_changed"] != true || s["old_display_team_name"] != oldTeam {
			t.Fatalf("expected display team diff, got changed=%v old=%v", s["display_team_changed"], s["old_display_team_name"])
		}
	})

	t.Run("pending merge returns real old_preview_url and driver diff for swapped helmets", func(t *testing.T) {
		staged := []model.StagedSubmissionItem{
			{SlotKey: "1:13:helmet_1", Era: 1, TeamID: 13, SlotType: "helmet_1", DriverName: "兰斯·斯特罗尔", BlobSHA256: "sha-new"},
		}
		live := []livePackItemSnapshot{
			{
				SlotKey:        "1:13:helmet_1",
				Era:            1,
				TeamID:         13,
				SlotType:       "helmet_1",
				DriverName:     oldAlonso,
				BlobSHA256:     "sha-old",
				PreviewKey:     "liveries/previews/old.jpg",
				StorageBackend: "garage",
				ItemVersion:    2,
			},
		}
		slots, _ := buildModMergedSlots(resolver, subID, "tester", model.SubmissionMeta{}, staged, live, false, false, false)
		s := slots[0]
		if s["change_status"] != "replaced" {
			t.Fatalf("expected pending change_status=replaced, got %v", s["change_status"])
		}
		if got, _ := s["old_preview_url"].(string); got == "" {
			t.Fatalf("expected non-empty old_preview_url for pending compare")
		}
		if s["driver_changed"] != true || s["old_driver_name"] != oldAlonso {
			t.Fatalf("expected driver diff on pending merge, got changed=%v old=%v", s["driver_changed"], s["old_driver_name"])
		}
	})

	t.Run("approved deleted slot keeps snapshot driver and generic slot_label even if later re-uploaded", func(t *testing.T) {
		staged := []model.StagedSubmissionItem{
			{
				SlotKey:      "1:15:helmet_1",
				Era:          1,
				TeamID:       15,
				SlotType:     "helmet_1",
				DriverName:   "奥斯卡·皮亚斯特里",
				ChangeStatus: "added",
				BlobSHA256:   "sha-h1",
			},
		}
		live := []livePackItemSnapshot{
			{
				SlotKey:        "1:15:helmet_1",
				Era:            1,
				TeamID:         15,
				SlotType:       "helmet_1",
				DriverName:     "奥斯卡·皮亚斯特里",
				BlobSHA256:     "sha-h1",
				PreviewKey:     "liveries/previews/h1_1.jpg",
				StorageBackend: "r2",
				ItemVersion:    1,
			},
			{
				// Re-uploaded later with a different driver after this submission deleted it
				SlotKey:        "1:15:helmet_2",
				Era:            1,
				TeamID:         15,
				SlotType:       "helmet_2",
				DriverName:     "兰多·诺里斯",
				BlobSHA256:     "sha-h2-later",
				PreviewKey:     "liveries/previews/h2_later.jpg",
				StorageBackend: "r2",
				ItemVersion:    2,
			},
		}
		meta := model.SubmissionMeta{
			DeletedSlotKeys: []string{"1:15:helmet_2"},
			DeletedSlotSnapshots: []model.DeletedSlotSnapshot{
				{
					SlotKey:        "1:15:helmet_2",
					Era:            1,
					TeamID:         15,
					SlotType:       "helmet_2",
					DriverID:       "oscar-piastri",
					DriverName:     "奥斯卡·皮亚斯特里",
					PreviewKey:     "liveries/previews/h2_old.jpg",
					StorageBackend: "r2",
				},
			},
		}
		slots, deleted := buildModMergedSlots(resolver, subID, "tester", meta, staged, live, true, true, false)
		if len(slots) != 1 || slots[0]["slot_label"] != "皮亚斯特里头盔" {
			t.Fatalf("expected short-name slot_label for helmet_1, got %#v", slots)
		}
		if len(deleted) != 1 {
			t.Fatalf("expected 1 deleted slot, got %d", len(deleted))
		}
		if deleted[0]["slot_label"] != "二号车手头盔" {
			t.Fatalf("expected generic slot_label for deleted helmet_2, got %v", deleted[0]["slot_label"])
		}
		if deleted[0]["driver_name"] != "奥斯卡·皮亚斯特里" {
			t.Fatalf("expected snapshotted driver_name, got %v", deleted[0]["driver_name"])
		}
	})
}

func TestDriverShortNameAndSlotDisplayLabel(t *testing.T) {
	cases := map[string]string{
		"马克斯·维斯塔潘":               "维斯塔潘",
		"夏尔·勒克莱尔":                "勒克莱尔",
		"奥斯卡·皮亚斯特里":              "皮亚斯特里",
		"佩德罗·德·拉·罗萨":             "德·拉·罗萨",
		"保罗·迪·雷斯塔":               "迪·雷斯塔",
		"胡安·帕布罗·蒙托亚":             "蒙托亚",
		"周冠宇":                    "周冠宇",
		"角田裕毅":                   "角田裕毅",
		"小林可梦伟":                  "小林可梦伟",
		"熊龙":                     "熊龙",
		"Jean-Pierre Beltoise":   "Beltoise",
		"Jacques Villeneuve, Sr.": "Villeneuve",
	}
	for in, want := range cases {
		if got := constant.DriverShortName(in); got != want {
			t.Fatalf("DriverShortName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := constant.SlotDisplayLabel("helmet_1", "马克斯·维斯塔潘"); got != "维斯塔潘头盔" {
		t.Fatalf("SlotDisplayLabel helmet_1 = %q", got)
	}
	if got := constant.SlotDisplayLabel("helmet_2", "周冠宇"); got != "周冠宇头盔" {
		t.Fatalf("SlotDisplayLabel helmet_2 zhou = %q", got)
	}
	if got := constant.SlotDisplayLabel("helmet_2", ""); got != "二号车手头盔" {
		t.Fatalf("SlotDisplayLabel helmet_2 empty = %q", got)
	}
}
