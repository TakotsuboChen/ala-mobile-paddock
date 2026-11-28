package model

import "testing"

func TestComputeTrackPoints(t *testing.T) {
	// N=1 -> 100 base
	if pts := ComputeTrackPoints(1, 1, false, false, false, false); pts != 100 {
		t.Fatalf("N=1 base mismatch: got %d, want 100", pts)
	}
	// N=2 -> rank 1=100, rank 2=50 (PADDOCK_PLAN v40 parity!)
	if pts := ComputeTrackPoints(1, 2, false, false, false, false); pts != 100 {
		t.Fatalf("N=2 rank 1 mismatch: got %d, want 100", pts)
	}
	if pts := ComputeTrackPoints(2, 2, false, false, false, false); pts != 50 {
		t.Fatalf("N=2 rank 2 mismatch: got %d, want 50", pts)
	}
	// Max bonus +50% (pedal +10, tc_off +10, abs_off +30): 100 -> 150
	if pts := ComputeTrackPoints(1, 1, true, true, true, false); pts != 150 {
		t.Fatalf("max bonus mismatch: got %d, want 150", pts)
	}
	// ABS low (+10%) + pedal (+10%) + tc_off (+10%) = +30%: 50 -> 65
	if pts := ComputeTrackPoints(2, 2, true, true, false, true); pts != 65 {
		t.Fatalf("30pct bonus mismatch: got %d, want 65", pts)
	}
	// Small non-zero bonus rounds up to at least +1: base=4, +10% -> 4 + max(1, 0) = 5
	if pts := ComputeTrackPoints(25, 25, true, false, false, false); pts != 5 {
		t.Fatalf("min bonus 1 mismatch: got %d, want 5", pts)
	}
}

func TestAssistLabelsAndDerived(t *testing.T) {
	strPtr := func(s string) *string { return &s }

	a := AssistConfig{
		PedalMode:   strPtr("unknown_value"),
		TCMode:      strPtr("custom"),
		TCStrength:  strPtr("off"),
		ABSMode:     strPtr("invalid"),
		ABSStrength: strPtr("weak"),
	}
	a.Normalize()
	if a.PedalMode != nil {
		t.Fatalf("expected unknown pedal mode to normalize to nil")
	}
	if a.ABSMode == nil || *a.ABSMode != "invalid" {
		t.Fatalf("expected 'invalid' to be preserved")
	}

	if lbl := FormatPedalLabel(strPtr("single")); lbl != "单踏板" {
		t.Fatalf("unexpected single pedal label %q", lbl)
	}
	if lbl := FormatPedalLabel(strPtr("dual")); lbl != "双踏板" {
		t.Fatalf("unexpected pedal label %q", lbl)
	}
	if _, _, _, _, zero := (AssistConfig{
		PedalMode:   strPtr("off"),
		TCMode:      strPtr("custom"),
		TCStrength:  strPtr("off"),
		ABSMode:     strPtr("custom"),
		ABSStrength: strPtr("off"),
	}).DerivedBooleans(); zero {
		t.Fatalf("zeroAssist must require linear pedal (single/dual), got true for 'off'")
	}
	if _, _, _, _, zero := (AssistConfig{
		PedalMode:   strPtr("single"),
		TCMode:      strPtr("custom"),
		TCStrength:  strPtr("off"),
		ABSMode:     strPtr("custom"),
		ABSStrength: strPtr("off"),
	}).DerivedBooleans(); !zero {
		t.Fatalf("expected zeroAssist=true for single pedal + TC off + ABS off")
	}
	if lbl := FormatAssistDimLabel(strPtr("default"), strPtr("off")); lbl != "最高" {
		t.Fatalf("default mode must ignore cached off strength and show '最高', got %q", lbl)
	}
	if lbl := FormatAssistDimLabel(strPtr("custom"), strPtr("weak")); lbl != "低" {
		t.Fatalf("expected weak -> '低', got %q", lbl)
	}
	if lbl := FormatAssistDimLabel(strPtr("custom"), strPtr("strong")); lbl != "高" {
		t.Fatalf("expected strong -> '高', got %q", lbl)
	}
	if lbl := FormatAssistDimLabel(strPtr("invalid"), strPtr("off")); lbl != "无效" {
		t.Fatalf("expected invalid -> '无效', got %q", lbl)
	}
}
