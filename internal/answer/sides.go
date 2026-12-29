package answer

import (
	"slices"
	"strings"
	"web-crawler/internal/copies"
	"web-crawler/internal/facts"
)

// Words alone cannot tell the opening of a bridge from that of its second deck:
// it takes two more texts, not one, for them to outweigh a source.
const minWordedTexts = 3

// side is one side of a conflict: the sources read that take it, and how many
// independent texts state it.
type side struct {
	sources []int
	texts   int
}

func (c Conflict) flipped() Conflict {
	return Conflict{A: c.B, B: c.A, About: c.About, QuoteA: c.QuoteB, QuoteB: c.QuoteA}
}

// weigh counts what stands behind each side of a conflict. Where the ledger
// does not settle it - it may not have linked the facts, and of a conflict the
// model found it knows nothing - the other sources' own words count too.
func weigh(c Conflict, res Result) (a, b side, known bool) {
	na, nb := conflictSides(c, res.facts)
	a, b = side{c.linked(res.facts), na}, side{c.flipped().linked(res.facts), nb}

	if conflictResolved(na, nb) {
		return a, b, true
	}

	return c.worded(a, res), c.flipped().worded(b, res), false
}

// linked is source A and those the ledger knows to say the same.
func (c Conflict) linked(read []readFact) []int {
	out := []int{c.A}

	for _, f := range read {
		if f.n != c.A || !sameQuote(f.Quote, c.QuoteA) {
			continue
		}

		for _, g := range read {
			if g.n != c.B && slices.Contains(f.Same, g.ID) && !slices.Contains(out, g.n) {
				out = append(out, g.n)
			}
		}
	}

	return out
}

// worded adds to side A the other sources whose own words say the same.
func (c Conflict) worded(s side, res Result) side {
	d, ok := tellApart(c.QuoteA, c.QuoteB)

	// "It opened in 1911" may be of the bridge or of the museum: a source backs
	// the quote only when it, or its title, speaks of what the conflict does of
	// the question, which has to be most of it.
	asked := terms(res.question)
	about := held(strings.Join([]string{c.QuoteA, c.QuoteB, res.title(c.A), res.title(c.B)}, "\n"), asked)

	if !ok || doubted(c.QuoteA) || doubted(c.QuoteB) || 2*len(about) <= len(asked) {
		return s
	}

	said := []string{c.QuoteA}

	for i, text := range res.shown {
		if slices.Contains(s.sources, i+1) {
			said = append(said, d.statedIn(text))
		}
	}

	for i, text := range res.shown {
		if i+1 == c.B || slices.Contains(s.sources, i+1) {
			continue
		}

		sentence := d.statedIn(text)
		if sentence == "" || hits(sentence+"\n"+res.title(i+1), about) < len(about) {
			continue
		}

		s.sources = append(s.sources, i+1)

		if !slices.ContainsFunc(said, func(t string) bool {
			return copies.SameWords(t, sentence) || slices.Equal(words(t), words(sentence))
		}) {
			said = append(said, sentence)
			s.texts++
		}
	}

	return s
}

// difference is what tells one quote of a conflict from the other.
type difference struct {
	// The terms both hold - what they speak of - and those only one does: the
	// years alone, or the numbers, where both give some.
	common, own, foreign []string
}

// tellApart is false when words do not tell the quotes apart: "Zig is faster
// than Rust" and "Rust is faster than Zig", or a yes and a no.
func tellApart(quote, other string) (difference, bool) {
	a, b := terms(quote), terms(other)
	d := difference{common: held(other, a), own: lacking(other, a), foreign: lacking(quote, b)}

	for _, kind := range []func(string) bool{isYear, isNumber} {
		own, foreign := only(d.own, kind), only(d.foreign, kind)
		if len(own) > 0 && len(foreign) > 0 {
			d.own, d.foreign = own, foreign
			break
		}
	}

	return d, len(d.common) > 0 && len(d.own) > 0 && len(d.foreign) > 0
}

// statedIn is the sentence of text that says what the quote does; "" when none
// does, when it or the next one puts it in doubt, or when the text gives what
// the other quote does anywhere.
func (d difference) statedIn(text string) string {
	if hits(text, d.foreign) > 0 {
		return ""
	}

	stated, sentences := "", facts.Sentences(text)

	for i, s := range sentences {
		if hits(s, d.common) < len(d.common) || hits(s, d.own) < len(d.own) {
			continue
		}

		if doubted(strings.Join(sentences[i:min(i+2, len(sentences))], " ")) {
			return ""
		}

		if stated == "" {
			stated = s
		}
	}

	return stated
}

// firstIn says whether the answer gives the quote's side before the other:
// "It opened in 1911 [2][3]; [1] says 1927".
func (d difference) firstIn(claims []Claim) bool {
	need := len(d.own)
	if len(only(d.own, isNumber)) == need {
		need = 1
	}

	for _, c := range claims {
		switch own, foreign := hits(c.Text, d.own) >= need, hits(c.Text, d.foreign) > 0; {
		case own && foreign:
			said := words(unyo(c.Text))
			at := slices.IndexFunc(said, func(w string) bool { return isAny(w, d.own) || isAny(w, d.foreign) })

			return c.Verdict != Unsupported && isAny(said[at], d.own)
		case own, foreign:
			return c.Verdict != Unsupported && own
		}
	}

	return false
}

// takenIn says whether the answer surely rests on the quote's side: it gives it
// first, in a claim the side's sources bear out, and the other at most once, as
// what the other's sources say. "Two sources give 1911 [2][3]. Therefore, by the
// latest one, it opened in 1927 [1]" gives 1911 first too: whatever may be more
// than an attribution leaves the conflict open.
func (d difference) takenIn(v Verification, most, least side) bool {
	cites := func(c Claim, s side) bool {
		return slices.ContainsFunc(c.Cites, func(n int) bool { return slices.Contains(s.sources, n) })
	}

	borne, others := false, 0

	for _, c := range v.Claims {
		own, foreign := hits(c.Text, d.own) > 0, hits(c.Text, d.foreign) > 0
		if (own || foreign) && turned(c.Text) {
			return false
		}

		if foreign {
			others++

			if others > 1 || !cites(c, least) || !holdsAny(c.Text, attributing) {
				return false
			}
		}

		borne = borne || own && c.Verdict == Supported && cites(c, most)
	}

	uncited := slices.ContainsFunc(v.Parts, func(p Part) bool { return p.Claim < 0 && hits(p.Text, d.foreign) > 0 })

	return borne && !uncited && d.firstIn(v.Claims)
}

func isAny(word string, terms []string) bool {
	return slices.ContainsFunc(terms, func(t string) bool { return alike(t, word) })
}

func lacking(text string, terms []string) []string {
	have := held(text, terms)
	return only(terms, func(t string) bool { return !slices.Contains(have, t) })
}

func only(terms []string, is func(string) bool) []string {
	return slices.DeleteFunc(slices.Clone(terms), func(t string) bool { return !is(t) })
}

func isNumber(term string) bool { return digits(term) != "" }

func isYear(term string) bool { return len(term) == 4 && len(digits(term)) == 4 }

// Words, in whole, that may deny a sentence, replace what it says or prefer it;
// those that keep its writer's distance from it; and those that say whose it is.
var (
	turns = strings.Fields(`not no never without cannot t lacks mistake mistaken mistakenly wrong wrongly false falsely incorrect incorrectly
		myth actually really fact now currently instead correct corrected correctly outdated obsolete old older earlier formerly previously
		updated newer newest latest recent later replaced superseded therefore thus hence so conclusion conclude reliable accurate official
		authoritative trustworthy likely
		не нет ни без никогда нельзя отсутствует ошибка ошибочно ошибочное ошибочный ошибочная ошибочны неверно неверное неверны ложь ложно ложное миф
		деле действительности теперь сейчас ныне раньше ранее прежде старые старый старая устарел устарела устарело устарели устаревшие
		устаревший устаревшая устаревшее исправлено обновлено верно верный верная правильно правильный правильная итак значит следовательно
		поэтому образом вывод поздний поздние поздним поздних свежий свежие свежим свежих последним последние
		надежный надежные надежным надежных достоверный достоверные достоверным официальный официальные официальным точный точные точным`)
	hearsay     = strings.Fields(`claims claimed claim supposedly allegedly rumour rumor якобы будто`)
	attributing = strings.Fields(`source sources says say states state claims gives give reports report mentions mention puts lists contradicts
		источник источника источнике источники источников утверждает утверждают указывает указывают называет называют сообщает сообщают
		пишет пишут говорит говорят говорится приводит противоречит`)
)

func turned(text string) bool { return holdsAny(text, turns) }

func doubted(text string) bool { return turned(text) || holdsAny(text, hearsay) }

func holdsAny(text string, list []string) bool {
	return slices.ContainsFunc(words(unyo(text)), func(w string) bool { return slices.Contains(list, w) })
}

// title is source n's, which the model reads above its text.
func (r Result) title(n int) string {
	if n < 1 || n > len(r.Sources) {
		return ""
	}

	return r.Sources[n-1].Title
}
