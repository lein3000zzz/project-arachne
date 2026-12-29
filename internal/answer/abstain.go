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
// verdicts, and conflicts. VerifiedShare is 0 when no claims were checked, and
// counts every claim, those low_verification leaves out too; TermCoverage is 0
// when the question has no non-stopword terms.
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
		read := slices.Clone(res.shown)
		// "He was born in Ajaccio" is about Napoleon by the page's title alone.
		for _, src := range res.Sources {
			if answeredFrom(src, v.Claims, asked) {
				read = append(read, src.Title)
			}
		}

		termCoverage = float64(hits(strings.Join(read, "\n"), asked)) / float64(len(asked))
	}

	unresolved, lost := settle(res, v)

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

		if termCoverage < minTermCoverage && maxAgree < 2 && !vouched(res, v.Claims, asked) {
			reasons = append(reasons, "low_term_coverage")
		}
	}

	if poorlyBorneOut(v.Claims, lost) {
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

// answeredFrom: a claim the source bears out speaks of what was asked. A title
// promises more than an excerpt holds, and "the guide was written by a mechanic"
// or "no price is given" is borne out by a page that answers nothing.
func answeredFrom(src Source, claims []Claim, asked []string) bool {
	return slices.ContainsFunc(claims, func(c Claim) bool {
		return c.Verdict == Supported && slices.Contains(c.Cites, src.N) && !turned(c.Text) &&
			float64(hits(c.Text, asked)) >= weakTermCoverage*float64(len(asked))
	})
}

// vouched: the question is answered from a source the reranker found relevant.
// It reads meaning where term coverage reads words, and a paraphrase shares few.
func vouched(res Result, claims []Claim, asked []string) bool {
	return !res.Weak && slices.ContainsFunc(res.Sources, func(src Source) bool {
		return src.Rerank != nil && answeredFrom(src, claims, asked)
	})
}

// poorlyBorneOut: less than half of what was checked is borne out, what is
// partly so, in words of the source, counting half. The answer's weighing of an
// outvoted source - "[1] gives no evidence for its date" - is left out while
// anything else holds: no excerpt can bear it out.
func poorlyBorneOut(claims []Claim, lost []outvoted) bool {
	tally := func(lost []outvoted) (checked int, borne float64) {
		for _, c := range claims {
			if slices.ContainsFunc(lost, func(o outvoted) bool { return o.weighedIn(c) }) {
				continue
			}

			switch c.Verdict {
			case Supported:
				checked, borne = checked+1, borne+1
			case Partly:
				checked++
				if c.Quote != "" {
					borne += 0.5
				}
			case Unsupported:
				checked++
			}
		}

		return checked, borne
	}

	checked, borne := tally(lost)
	if borne == 0 {
		checked, borne = tally(nil)
	}

	return checked >= minCheckedClaims && borne < minVerifiedShare*float64(checked)
}

// outvoted is the side of a settled conflict the answer turned down: its
// sources, and what they alone say.
type outvoted struct {
	sources []int
	says    []string
}

// Whole words: "independence" and "указ" weigh nothing.
var weighing = strings.Fields(`source sources evidence contradict contradicts contradicted contradicting
	источник источника источнике источником источники источников источниках источниками доказательства доказательств
	противоречит противоречат противоречие утверждает утверждают утверждение указывает указывают`)

var openSource = strings.NewReplacer("open source", "", "open-source", "", "source code", "")

func (o outvoted) weighedIn(c Claim) bool {
	return c.Verdict != Supported && slices.ContainsFunc(c.Cites, func(n int) bool { return slices.Contains(o.sources, n) }) &&
		(hits(c.Text, o.says) > 0 ||
			holdsAny(openSource.Replace(strings.ToLower(c.Text)), weighing))
}

// settle says whether any conflict is left open, and which sides lost those that
// are not. What the ledger settles is settled; what only the sources' words do,
// for an answer that surely rests on the side they take.
func settle(res Result, v Verification) (unresolved bool, lost []outvoted) {
	for _, c := range v.Conflicts {
		most, least, known := weigh(c, res)
		if least.texts > most.texts {
			c, most, least = c.flipped(), least, most
		}

		d, ok := tellApart(c.QuoteA, c.QuoteB)

		if !known && !(ok && most.texts >= minWordedTexts && conflictResolved(most.texts, least.texts) && d.takenIn(v, most, least)) {
			unresolved = true
			continue
		}

		if ok && d.firstIn(v.Claims) {
			lost = append(lost, outvoted{least.sources, d.foreign})
		}
	}

	return unresolved, lost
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
	na, nb := facts.Normalize(unyo(a)), facts.Normalize(unyo(b))
	return na != "" && nb != "" && (na == nb || strings.Contains(na, nb) || strings.Contains(nb, na))
}

func quoteAgree(sourceN int, quote string, read []readFact) int {
	q := facts.Normalize(unyo(quote))
	if q == "" {
		return 0
	}

	agree, best := 0, 0.0

	for _, f := range read {
		if f.n != sourceN || f.Quote == "" {
			continue
		}

		fq := facts.Normalize(unyo(f.Quote))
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
