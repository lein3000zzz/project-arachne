package research

import "math"

// Coverage is how much of what exists on the topic looks found.
type Coverage struct {
	Works    int `json:"works"`
	Pending  int `json:"pending"`
	Kept     int `json:"kept"`
	Maybe    int `json:"maybe"`
	Dropped  int `json:"dropped"`
	Read     int `json:"read"`
	In       int `json:"in"`
	SetAside int `json:"set_aside"`
	// Read, but kept out by their sites: blocked, empty or not fetched.
	KeptOut int `json:"kept_out"`
	// Read, and the same text as a page the lab held already.
	Copies int `json:"copies"`
	// Absent while search or citations have found too few kept works.
	Estimate   *Estimate          `json:"estimate,omitempty"`
	Chao1Total int                `json:"chao1_total,omitempty"`
	Chao1Share float64            `json:"chao1_share,omitempty"`
	Subtopics  []SubtopicCoverage `json:"subtopics"`
}

type SubtopicCoverage struct {
	ID         string    `json:"id"`
	Kept       int       `json:"kept"`
	In         int       `json:"in"`
	Estimate   *Estimate `json:"estimate,omitempty"`
	Chao1Total int       `json:"chao1_total,omitempty"`
	Chao1Share float64   `json:"chao1_share,omitempty"`
}

// Estimate compares the kept works search found with those citations found:
// the fewer found by both, the more neither has found yet. Works famous
// enough to be found both ways make it optimistic.
type Estimate struct {
	BySearch    int `json:"by_search"`
	ByCitations int `json:"by_citations"`
	ByBoth      int `json:"by_both"`
	// Found either way, and the estimated number that exist.
	Found int     `json:"found"`
	Total int     `json:"total"`
	Share float64 `json:"share"`
	// The share's 95% range. Two searches that tend to find the same works
	// make the Chapman estimate too low and the share too high (Webster and
	// Kemp, 1205.1150), so Share is best read as "at most".
	ShareLow  float64 `json:"share_low"`
	ShareHigh float64 `json:"share_high"`
}

// Below this many kept works found each way, the overlap says nothing.
const minCaptures = 5

// Works found both by search and by citations, below which no estimate.
const minRecaptures = 3

func coverageOf(subtopics []Subtopic, works []Work) Coverage {
	c := Coverage{Works: len(works), Subtopics: make([]SubtopicCoverage, len(subtopics))}

	var kept []Work

	for _, w := range works {
		switch w.Verdict {
		case VerdictPending:
			c.Pending++
		case VerdictKeep:
			c.Kept++
			kept = append(kept, w)
		case VerdictMaybe:
			c.Maybe++
		case VerdictDrop:
			c.Dropped++
		}

		if w.SourceID != "" {
			c.Read++
		}

		switch w.Read {
		case ReadIn:
			c.In++
		case ReadSetAside:
			c.SetAside++
		case ReadCopy:
			c.Copies++
		}

		if unread(w.Read) {
			c.KeptOut++
		}
	}

	c.Estimate = estimate(kept)
	c.Chao1Total, c.Chao1Share = chao1(kept)

	for i, sub := range subtopics {
		var mine []Work

		sc := SubtopicCoverage{ID: sub.ID}

		for _, w := range kept {
			if w.SubtopicID != sub.ID {
				continue
			}

			mine = append(mine, w)
			sc.Kept++

			if w.Read == ReadIn {
				sc.In++
			}
		}

		sc.Estimate = estimate(mine)
		sc.Chao1Total, sc.Chao1Share = chao1(mine)
		c.Subtopics[i] = sc
	}

	return c
}

// estimate is Chapman's form of the Lincoln-Petersen estimator, which stays
// finite when the two ways share nothing.
func estimate(kept []Work) *Estimate {
	e := Estimate{}

	for _, w := range kept {
		bySearch, byCitations := false, false

		for _, f := range w.Finds {
			switch f.Channel {
			case ChannelSearch:
				bySearch = true
			case ChannelReference, ChannelCiting:
				byCitations = true
			}
		}

		if bySearch {
			e.BySearch++
		}

		if byCitations {
			e.ByCitations++
		}

		if bySearch && byCitations {
			e.ByBoth++
		}
	}

	// With too few works found both ways the estimate is a guess, however
	// many each way found alone.
	if e.BySearch < minCaptures || e.ByCitations < minCaptures || e.ByBoth < minRecaptures {
		return nil
	}

	n1, n2, m := float64(e.BySearch), float64(e.ByCitations), float64(e.ByBoth)

	e.Found = e.BySearch + e.ByCitations - e.ByBoth
	e.Total = max(e.Found, int((n1+1)*(n2+1)/(m+1)+0.5)-1)
	e.Share = float64(e.Found) / float64(e.Total)

	// Seber's variance of the Chapman estimate; the total is never below
	// what was found.
	sd := math.Sqrt((n1 + 1) * (n2 + 1) * (n1 - m) * (n2 - m) / ((m + 1) * (m + 1) * (m + 2)))
	low, high := max(float64(e.Found), float64(e.Total)-1.96*sd), float64(e.Total)+1.96*sd
	e.ShareLow, e.ShareHigh = float64(e.Found)/high, min(1, float64(e.Found)/low)

	return &e
}

// chao1 is the bias-corrected Chao1 richness estimate based on singleton (f1)
// and doubleton (f2) find frequencies among kept works.
func chao1(kept []Work) (int, float64) {
	sObs := len(kept)
	if sObs < minCaptures {
		return 0, 0
	}

	var f1, f2 int
	for _, w := range kept {
		switch len(w.Finds) {
		case 1:
			f1++
		case 2:
			f2++
		}
	}

	if f1 == 0 {
		return 0, 0
	}

	est := float64(sObs) + float64(f1*(f1-1))/(2*float64(f2+1))
	total := max(sObs, int(math.Round(est)))

	return total, float64(sObs) / float64(total)
}
