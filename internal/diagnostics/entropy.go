package diagnostics

import (
	"cmp"
	"math"
	"slices"
)

// BucketCount is a single category's count and share of the total.
type BucketCount struct {
	Key   string  `json:"key"`
	Count int     `json:"count"`
	Share float64 `json:"share"`
}

// ShannonEntropy returns H = -sum(p_i * log2(p_i)) over buckets with positive counts.
// Empty distributions and single-bucket distributions return 0.
func ShannonEntropy(counts map[string]int) float64 {
	total, k := positiveTotals(counts)
	if total == 0 || k <= 1 {
		return 0
	}

	var h float64
	inv := 1.0 / float64(total)
	for _, c := range counts {
		if c <= 0 {
			continue
		}
		p := float64(c) * inv
		h -= p * math.Log2(p)
	}

	if h < 0 {
		return 0
	}

	return h
}

// NormalizedEvenness returns Pielou's evenness J = H / log2(k) in [0, 1].
// It returns 0 when empty and 1 when a single bucket holds all mass.
func NormalizedEvenness(counts map[string]int) float64 {
	total, k := positiveTotals(counts)
	if total == 0 {
		return 0
	}
	if k == 1 {
		return 1
	}

	j := ShannonEntropy(counts) / math.Log2(float64(k))
	return clampUnit(j)
}

// EffectiveCount returns the order-1 Hill number N_eff = 2^H, or 0 if empty.
func EffectiveCount(counts map[string]int) float64 {
	total, _ := positiveTotals(counts)
	if total == 0 {
		return 0
	}

	return math.Pow(2, ShannonEntropy(counts))
}

// GiniCoefficient returns the Gini concentration in [0, 1] across positive buckets
// (0 = uniform across buckets, approaching 1 = monopolized by one bucket).
func GiniCoefficient(counts map[string]int) float64 {
	var (
		vals  []int
		total int
	)
	for _, c := range counts {
		if c <= 0 {
			continue
		}
		vals = append(vals, c)
		total += c
	}

	n := len(vals)
	if n <= 1 || total == 0 {
		return 0
	}

	slices.Sort(vals)

	var weighted float64
	for i, v := range vals {
		// Standard 1-indexed formula: sum((2*rank - n - 1) * x_rank) / (n * sum(x)).
		rank := i + 1
		weighted += float64(2*rank-n-1) * float64(v)
	}

	g := weighted / (float64(n) * float64(total))
	return clampUnit(g)
}

// TopShare returns the fraction of total mass held by the top n buckets.
func TopShare(counts map[string]int, n int) float64 {
	if n <= 0 {
		return 0
	}

	var (
		vals  []int
		total int
	)
	for _, c := range counts {
		if c <= 0 {
			continue
		}
		vals = append(vals, c)
		total += c
	}

	if total == 0 {
		return 0
	}

	slices.SortFunc(vals, func(a, b int) int { return cmp.Compare(b, a) })

	limit := min(n, len(vals))
	top := 0
	for i := range limit {
		top += vals[i]
	}

	return clampUnit(float64(top) / float64(total))
}

func positiveTotals(counts map[string]int) (total, k int) {
	for _, c := range counts {
		if c > 0 {
			total += c
			k++
		}
	}

	return total, k
}

func clampUnit(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}

	return v
}

func topBuckets(counts map[string]int, limit int) []BucketCount {
	total, k := positiveTotals(counts)
	if total == 0 || k == 0 {
		return []BucketCount{}
	}

	out := make([]BucketCount, 0, k)
	for key, c := range counts {
		if c <= 0 {
			continue
		}
		out = append(out, BucketCount{
			Key:   key,
			Count: c,
			Share: float64(c) / float64(total),
		})
	}

	slices.SortFunc(out, func(a, b BucketCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Key, b.Key))
	})

	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}

	return out
}
