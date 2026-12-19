package service

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"sort"
	"time"

	"github.com/google/uuid"
)

// RecommendCandidate holds the minimal feature vector for hybrid livery ranking + MMR diversity reranking.
type RecommendCandidate struct {
	ID                uuid.UUID
	Category          string // real_regular | real_special | fictional
	IsOriginal        bool
	Era               *int16
	Eras              []int16
	SeasonYear        *int16
	OwnerUserID       uuid.UUID
	DownloadCount     int64
	ViewCount         int64
	ItemCount         int
	BundleVersion     int64
	CreatedAt         time.Time
	UpdatedAt         time.Time
	DownloadedVersion int64 // >0 when current user has downloaded this pack
}

// UserRecommendProfile stores decayed affinity weights derived from a user's downloads and views.
type UserRecommendProfile struct {
	TotalWeight     float64
	CategoryWeights map[string]float64 // "real" | "fictional"
	EraWeights      map[int16]float64  // 0 | 1
	YearWeights     map[int16]float64  // season year
	OwnerWeights    map[uuid.UUID]float64
}

// NewUserRecommendProfile creates an initialized empty profile.
func NewUserRecommendProfile() *UserRecommendProfile {
	return &UserRecommendProfile{
		CategoryWeights: map[string]float64{},
		EraWeights:      map[int16]float64{},
		YearWeights:     map[int16]float64{},
		OwnerWeights:    map[uuid.UUID]float64{},
	}
}

func normCategoryGroup(cat string) string {
	if cat == "real_regular" || cat == "real_special" {
		return "real"
	}
	return "fictional"
}

// AddSignal accumulates one user interaction (download or view) into the affinity profile.
func (p *UserRecommendProfile) AddSignal(cat string, era *int16, eras []int16, seasonYear *int16, owner uuid.UUID, weight float64) {
	if p == nil || weight <= 0 {
		return
	}
	p.TotalWeight += weight
	p.CategoryWeights[normCategoryGroup(cat)] += weight
	if len(eras) > 0 {
		share := weight / float64(len(eras))
		for _, e := range eras {
			p.EraWeights[e] += share
		}
	} else if era != nil {
		p.EraWeights[*era] += weight
	}
	if seasonYear != nil && *seasonYear > 0 {
		p.YearWeights[*seasonYear] += weight
	}
	if owner != uuid.Nil {
		p.OwnerWeights[owner] += weight
	}
}

func (p *UserRecommendProfile) affinity(c RecommendCandidate) float64 {
	if p == nil || p.TotalWeight <= 0 {
		return 0
	}
	catScore := p.CategoryWeights[normCategoryGroup(c.Category)] / p.TotalWeight

	eraScore := 0.0
	eraTotal := p.EraWeights[0] + p.EraWeights[1]
	if eraTotal > 0 {
		if len(c.Eras) > 0 {
			for _, e := range c.Eras {
				eraScore += p.EraWeights[e] / eraTotal
			}
			eraScore /= float64(len(c.Eras))
		} else if c.Era != nil {
			eraScore = p.EraWeights[*c.Era] / eraTotal
		}
	}

	yearScore := 0.0
	if c.SeasonYear != nil && *c.SeasonYear > 0 && len(p.YearWeights) > 0 {
		var yTot, yHit float64
		for y, w := range p.YearWeights {
			yTot += w
			diff := math.Abs(float64(y - *c.SeasonYear))
			yHit += w * math.Exp(-diff/4.0)
		}
		if yTot > 0 {
			yearScore = yHit / yTot
		}
	}

	ownerScore := 0.0
	if c.OwnerUserID != uuid.Nil {
		ownerScore = math.Min(1.0, p.OwnerWeights[c.OwnerUserID]/math.Max(2.0, p.TotalWeight*0.35))
	}

	if c.SeasonYear != nil && *c.SeasonYear > 0 && len(p.YearWeights) > 0 {
		return 0.35*catScore + 0.25*eraScore + 0.25*yearScore + 0.15*ownerScore
	}
	return 0.45*catScore + 0.30*eraScore + 0.25*ownerScore
}

func deterministicJitter(userID, packID uuid.UUID, dayBucket string) float64 {
	h := sha256.New()
	h.Write(userID[:])
	h.Write(packID[:])
	h.Write([]byte(dayBucket))
	sum := h.Sum(nil)
	v := binary.LittleEndian.Uint32(sum[:4])
	// Symmetric [-0.03, +0.03] jitter for stable same-day pagination + daily exploration rotation.
	unit := float64(v) / float64(math.MaxUint32)
	return (unit - 0.5) * 0.06
}

func primaryEraOf(c RecommendCandidate) int16 {
	if c.Era != nil {
		return *c.Era
	}
	if len(c.Eras) > 0 {
		return c.Eras[0]
	}
	return -1
}

func candidateSimilarity(a, b RecommendCandidate) float64 {
	sim := 0.0
	if a.OwnerUserID != uuid.Nil && a.OwnerUserID == b.OwnerUserID {
		sim += 0.45
	}
	catA := normCategoryGroup(a.Category)
	catB := normCategoryGroup(b.Category)
	if catA == catB {
		sim += 0.20
	}
	if catA == "real" && catB == "real" && a.SeasonYear != nil && b.SeasonYear != nil && *a.SeasonYear == *b.SeasonYear {
		sim += 0.25
	}
	ea, eb := primaryEraOf(a), primaryEraOf(b)
	if ea >= 0 && ea == eb {
		sim += 0.10
	}
	return sim
}

// RankLiveryCandidates scores candidates using Bayesian-smoothed CTR, log popularity,
// exponential freshness decay, new-item exploration boost, personalized affinity,
// already-downloaded suppression / update boost, and MMR diversity reranking.
func RankLiveryCandidates(
	candidates []RecommendCandidate,
	profile *UserRecommendProfile,
	userID uuid.UUID,
	now time.Time,
) []uuid.UUID {
	n := len(candidates)
	if n == 0 {
		return nil
	}

	var maxDL int64
	var totalDL, totalViews int64
	for _, c := range candidates {
		if c.DownloadCount > maxDL {
			maxDL = c.DownloadCount
		}
		totalDL += c.DownloadCount
		totalViews += c.ViewCount
	}
	logDenom := math.Log1p(float64(maxDL + 5))
	globalRate := 0.35
	if totalViews > 0 {
		globalRate = float64(totalDL) / float64(totalViews)
		if globalRate > 1.0 {
			globalRate = 1.0
		}
		if globalRate < 0.05 {
			globalRate = 0.05
		}
	}

	const priorStrength = 8.0
	alpha := 0.0
	if profile != nil && profile.TotalWeight > 0 {
		alpha = profile.TotalWeight / (profile.TotalWeight + 6.0)
		if alpha > 0.72 {
			alpha = 0.72
		}
	}
	dayBucket := now.UTC().Format("2006-01-02")

	type scored struct {
		cand  RecommendCandidate
		score float64
	}
	pool := make([]scored, n)
	for i, c := range candidates {
		popScore := math.Log1p(float64(maxInt64(0, c.DownloadCount))) / logDenom
		ctrScore := globalRate
		if c.ViewCount > 0 {
			ctrScore = (float64(maxInt64(0, c.DownloadCount)) + priorStrength*globalRate) / (float64(c.ViewCount) + priorStrength)
			if ctrScore > 1.0 {
				ctrScore = 1.0
			}
		}

		daysSinceUpd := now.Sub(c.UpdatedAt).Hours() / 24.0
		if daysSinceUpd < 0 {
			daysSinceUpd = 0
		}
		freshScore := math.Exp(-daysSinceUpd / 21.0)

		daysSinceCreate := now.Sub(c.CreatedAt).Hours() / 24.0
		if daysSinceCreate < 0 {
			daysSinceCreate = 0
		}
		exploreBonus := 0.0
		if c.ViewCount < 30 {
			exploreBonus = 0.18 * math.Exp(-daysSinceCreate/7.0)
		}

		completeness := math.Min(1.0, math.Log1p(float64(max(0, c.ItemCount)))/math.Log1p(44.0))
		origBonus := 0.0
		if c.IsOriginal {
			origBonus = 0.06
		}

		base := 0.28*popScore + 0.24*ctrScore + 0.22*freshScore + 0.10*completeness + origBonus
		aff := 0.0
		if profile != nil {
			aff = profile.affinity(c)
		}
		score := (1.0-alpha)*base + alpha*(0.62*base+0.38*aff) + exploreBonus

		if c.DownloadedVersion > 0 {
			if c.BundleVersion > c.DownloadedVersion {
				// Strong boost for packs with pending updates for this user.
				score += 0.35
			} else {
				// Mildly demote already up-to-date packs to encourage new downloads.
				score *= 0.55
			}
		}

		score += deterministicJitter(userID, c.ID, dayBucket)
		pool[i] = scored{cand: c, score: score}
	}

	sort.SliceStable(pool, func(i, j int) bool {
		if pool[i].score != pool[j].score {
			return pool[i].score > pool[j].score
		}
		if pool[i].cand.DownloadCount != pool[j].cand.DownloadCount {
			return pool[i].cand.DownloadCount > pool[j].cand.DownloadCount
		}
		return pool[i].cand.ID.String() < pool[j].cand.ID.String()
	})

	// Apply MMR diversity reranking over the whole candidate window (λ = 0.78 balances relevance & variety).
	const lambda = 0.78
	// Cap MMR pass at first 120 items to guarantee sub-millisecond latency even on huge catalogs.
	mmrCount := n
	if mmrCount > 120 {
		mmrCount = 120
	}
	used := make([]bool, mmrCount)
	selected := make([]RecommendCandidate, 0, mmrCount)
	out := make([]uuid.UUID, 0, n)

	for step := 0; step < mmrCount; step++ {
		bestIdx := -1
		bestVal := math.Inf(-1)
		for i := 0; i < mmrCount; i++ {
			if used[i] {
				continue
			}
			maxSim := 0.0
			for _, prev := range selected {
				if s := candidateSimilarity(pool[i].cand, prev); s > maxSim {
					maxSim = s
				}
			}
			mmrVal := lambda*pool[i].score - (1.0-lambda)*maxSim*0.45
			if mmrVal > bestVal {
				bestVal = mmrVal
				bestIdx = i
			}
		}
		if bestIdx < 0 {
			break
		}
		used[bestIdx] = true
		selected = append(selected, pool[bestIdx].cand)
		out = append(out, pool[bestIdx].cand.ID)
	}
	for i := mmrCount; i < n; i++ {
		out = append(out, pool[i].cand.ID)
	}
	return out
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
