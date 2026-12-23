package answer

import (
	"slices"
	"strings"
	"web-crawler/internal/facts"
)

const (
	weakTermCoverage = 0.4
	minTermCoverage  = 0.25
	minCheckedClaims = 2
	minVerifiedShare = 0.5
)

// Abstain summarizes code-side evidence sufficiency signals for an answer.
// Recommend advises flagging insufficient evidence without dropping the answer.
type Abstain struct {
	Recommend          bool     `json:"recommend"`
	Weak               bool     `json:"weak,omitempty"`
	VerifiedShare      float64  `json:"verified_share"`
	TermCoverage       float64  `json:"term_coverage"`
	MaxAgree           int      `json:"max_agree,omitempty"`
	UnresolvedConflict bool     `json:"unresolved_conflict,omitempty"`
	Reasons            []string `json:"reasons,omitempty"`
	// Sources the answer rests on are in another script than the question, where
	// TermCoverage says nothing.
	CrossScript bool `json:"cross_script,omitempty"`
}

// Assess evaluates evidence sufficiency from retrieval, read excerpts, claim
// verdicts, and conflicts. VerifiedShare is 0 when no claims were checked;
// TermCoverage is 0 when the question has no non-stopword terms.
func Assess(res Result, v Verification) *Abstain {
	var supported, partly, checked int
	maxAgree := 0

	for _, f := range res.facts {
		maxAgree = max(maxAgree, f.Agree)
	}

	for _, c := range v.Claims {
		switch c.Verdict {
		case Supported:
			supported++
			checked++
			maxAgree = max(maxAgree, c.Agree)
		case Partly:
			partly++
			checked++
			maxAgree = max(maxAgree, c.Agree)
		case Unsupported:
			checked++
		}
	}

	verifiedShare := 0.0
	if checked > 0 {
		verifiedShare = float64(supported) / float64(checked)
	}

	asked := terms(res.question)
	termCoverage := 0.0
	if len(asked) > 0 {
		termCoverage = float64(hits(strings.Join(res.shown, "\n"), asked)) / float64(len(asked))
	}

	unresolved := hasUnresolvedConflict(v.Conflicts, res.facts)

	foreign := readAcrossScripts(res)

	var reasons []string
	switch {
	case len(asked) == 0:
	// Where one of the sources can be read and holds what was asked, it will do.
	case foreign && termCoverage < weakTermCoverage:
		// The reranker reads across languages, so its doubt stands unless a claim
		// was borne out; and here even one claim that was not is all there is.
		if res.Weak && supported == 0 {
			reasons = append(reasons, "weak_retrieval")
		}

		if checked > 0 && checked < minCheckedClaims && supported+partly == 0 {
			reasons = append(reasons, "low_verification")
		}
	default:
		if res.Weak && termCoverage < weakTermCoverage {
			reasons = append(reasons, "weak_retrieval")
		}

		if termCoverage < minTermCoverage && maxAgree < 2 {
			reasons = append(reasons, "low_term_coverage")
		}
	}

	if checked >= minCheckedClaims && verifiedShare < minVerifiedShare {
		reasons = append(reasons, "low_verification")
	}

	if len(res.Cited) == 0 && len(res.Sources) > 0 {
		reasons = append(reasons, "no_citations")
	}

	if unresolved {
		reasons = append(reasons, "unresolved_conflict")
	}

	return &Abstain{
		Recommend:          len(reasons) > 0,
		Weak:               res.Weak,
		VerifiedShare:      verifiedShare,
		TermCoverage:       termCoverage,
		CrossScript:        foreign,
		MaxAgree:           maxAgree,
		UnresolvedConflict: unresolved,
		Reasons:            reasons,
	}
}

// readAcrossScripts says whether any source the answer cites - any it read,
// when it cites none - is in another script than the question.
func readAcrossScripts(res Result) bool {
	for i, text := range res.shown {
		cited := len(res.Cited) == 0 || i < len(res.Sources) && slices.Contains(res.Cited, res.Sources[i].N)
		if cited && CrossScript(res.question, text) {
			return true
		}
	}

	return false
}

func hasUnresolvedConflict(conflicts []Conflict, read []readFact) bool {
	for _, c := range conflicts {
		a, b := conflictSides(c, read)
		if !conflictResolved(a, b) {
			return true
		}
	}

	return false
}

// conflictResolved requires at least a 2:1 majority of independent texts.
func conflictResolved(a, b int) bool {
	hi, lo := max(a, b), min(a, b)
	return hi >= 2*lo
}

func conflictSides(c Conflict, read []readFact) (int, int) {
	var pairA, pairB int

	for _, f := range read {
		if f.n != c.A {
			continue
		}

		for _, g := range read {
			if g.n != c.B {
				continue
			}

			if !slices.Contains(f.Contested, g.ID) && !slices.Contains(g.Contested, f.ID) {
				continue
			}

			if sameQuote(f.Quote, c.QuoteA) && sameQuote(g.Quote, c.QuoteB) {
				return max(1, f.Agree), max(1, g.Agree)
			}

			if pairA == 0 {
				pairA, pairB = max(1, f.Agree), max(1, g.Agree)
			}
		}
	}

	a := quoteAgree(c.A, c.QuoteA, read)
	b := quoteAgree(c.B, c.QuoteB, read)

	if a == 0 {
		a = pairA
	}

	if b == 0 {
		b = pairB
	}

	return max(1, a), max(1, b)
}

func sameQuote(a, b string) bool {
	na, nb := facts.Normalize(a), facts.Normalize(b)
	return na != "" && nb != "" && (na == nb || strings.Contains(na, nb) || strings.Contains(nb, na))
}

func quoteAgree(sourceN int, quote string, read []readFact) int {
	q := facts.Normalize(quote)
	if q == "" {
		return 0
	}

	agree, best := 0, 0.0

	for _, f := range read {
		if f.n != sourceN || f.Quote == "" {
			continue
		}

		fq := facts.Normalize(f.Quote)
		if !strings.Contains(fq, q) && !strings.Contains(q, fq) {
			continue
		}

		cover := float64(min(len(q), len(fq))) / float64(max(len(q), len(fq)))
		if cover > best {
			agree, best = max(1, f.Agree), cover
		}
	}

	if best < minAgreeCover {
		return 0
	}

	return agree
}
