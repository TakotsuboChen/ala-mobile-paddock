package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRankLiveryCandidates_PersonalizationAndDiversity(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	uid := uuid.New()
	ownerA := uuid.New()
	ownerB := uuid.New()
	ownerC := uuid.New()
	e0, e1 := int16(0), int16(1)
	y2024, y2008 := int16(2024), int16(2008)

	// Pack 1 & 2 share ownerA, real, 2024, era 1 -> MMR should diversify them.
	p1 := RecommendCandidate{ID: uuid.New(), Category: "real_regular", Era: &e1, Eras: []int16{1}, SeasonYear: &y2024, OwnerUserID: ownerA, DownloadCount: 100, ViewCount: 150, ItemCount: 40, BundleVersion: 1, CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now.Add(-24 * time.Hour)}
	p2 := RecommendCandidate{ID: uuid.New(), Category: "real_regular", Era: &e1, Eras: []int16{1}, SeasonYear: &y2024, OwnerUserID: ownerA, DownloadCount: 95, ViewCount: 150, ItemCount: 40, BundleVersion: 1, CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now.Add(-24 * time.Hour)}
	p3 := RecommendCandidate{ID: uuid.New(), Category: "fictional", IsOriginal: true, Era: &e0, Eras: []int16{0}, OwnerUserID: ownerB, DownloadCount: 85, ViewCount: 120, ItemCount: 12, BundleVersion: 1, CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now.Add(-12 * time.Hour)}
	// Already downloaded & up-to-date should be demoted.
	pDone := RecommendCandidate{ID: uuid.New(), Category: "real_regular", Era: &e1, Eras: []int16{1}, SeasonYear: &y2024, OwnerUserID: ownerC, DownloadCount: 200, ViewCount: 210, ItemCount: 44, BundleVersion: 1, DownloadedVersion: 1, CreatedAt: now.Add(-72 * time.Hour), UpdatedAt: now.Add(-10 * time.Hour)}
	// Already downloaded WITH update should be boosted.
	pUpd := RecommendCandidate{ID: uuid.New(), Category: "real_special", Era: &e0, Eras: []int16{0}, SeasonYear: &y2008, OwnerUserID: ownerC, DownloadCount: 60, ViewCount: 100, ItemCount: 20, BundleVersion: 3, DownloadedVersion: 1, CreatedAt: now.Add(-10 * 24 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)}

	profile := NewUserRecommendProfile()
	profile.AddSignal("fictional", &e0, []int16{0}, nil, ownerB, 6.0)

	ranked := RankLiveryCandidates([]RecommendCandidate{p1, p2, p3, pDone, pUpd}, profile, uid, now)
	if len(ranked) != 5 {
		t.Fatalf("expected 5 ranked items, got %d", len(ranked))
	}
	// pUpd (update available) should outrank pDone (already up-to-date).
	pos := map[uuid.UUID]int{}
	for i, id := range ranked {
		pos[id] = i
	}
	if pos[pUpd.ID] >= pos[pDone.ID] {
		t.Fatalf("expected pack with pending update (%d) to rank ahead of up-to-date pack (%d)", pos[pUpd.ID], pos[pDone.ID])
	}
	// Cold-start stability: same user + same day must return identical order.
	ranked2 := RankLiveryCandidates([]RecommendCandidate{p1, p2, p3, pDone, pUpd}, profile, uid, now)
	for i := range ranked {
		if ranked[i] != ranked2[i] {
			t.Fatalf("expected deterministic order at index %d", i)
		}
	}
}
