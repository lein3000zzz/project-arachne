package harness

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// The markers facts.Relater tells polarity by, which it keeps to itself, and
// "cannot", which it misses.
var negations = wordSet(`
	not no never none nor neither without cannot
	не нет ни никогда без нельзя`)

// Found on either side of anything, so they carry no claim. Every other word
// does, however short: "UDP" may be all that tells two sentences apart.
var functionWords = wordSet(`
	a an the and or but if as at by for from in into of off on out over per so than that then this these those to up via against
	with it its he she we you they them his her our your their there here what which who when where while how also
	is am are was were be been being do does did done has have had can could may might must shall should will would
	doesn didn isn aren wasn weren hasn haven hadn don won couldn shouldn wouldn
	true false correct case evidence yes
	и а но или да же ли бы то та те тот это этот эта эти этого этой в во на с со к ко о об у от до из за по под над при для
	про через он она оно они его её ее их мы вы я ты как так что чтобы если когда где который которая которые также был была
	было были быть есть верно правда`)

func wordSet(list string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(list) {
		set[w] = true
	}
	return set
}

// neutral phrases hold a marker and deny nothing. Bounds do so only while the
// other side does not go past them: "no more than 100" against "more than 100".
type neutral struct {
	phrase *regexp.Regexp
	bare   string
}

var neutrals = func() []neutral {
	var out []neutral
	add := func(phrase, bare string) {
		out = append(out, neutral{regexp.MustCompile(`(^|[^\p{L}\p{N}])` + phrase + `($|[^\p{L}\p{N}])`), bare})
	}
	for _, p := range []string{
		"тем не менее", "не только", "не просто", "без сомнени[ей]", "нет сомнени[ей]",
		"not only", "not just", "not merely", "no doubt", "without (?:a )?doubt", "whether or not",
	} {
		add(p, "")
	}
	add("(?:not|cannot|never) (?:be )?exceed(?:ed|s)?", "exceed")
	add("(?:not|cannot) be (?:more|longer|larger|greater|higher) than", "than")
	add(`не (?:долж\p{L}+ |мо\p{L}+ )?превыша\p{L}+`, "превыша")
	for _, bare := range []string{"more than", "less than", "fewer than", "later than", "earlier than", "longer than"} {
		add("(?:no|not) "+bare, bare)
	}
	for _, bare := range []string{"более", "менее", "больше", "меньше", "позднее", "позже", "раньше", "ранее"} {
		add("не "+bare, bare)
	}
	return out
}()

func neutralized(text, other string) string {
	for _, n := range neutrals {
		if n.bare == "" || !strings.Contains(n.phrase.ReplaceAllString(other, "$1 $2"), n.bare) {
			text = n.phrase.ReplaceAllString(text, "$1 $2")
		}
	}
	return text
}

// Denials in so many words, said with a marker instead.
var denials = []struct {
	phrase *regexp.Regexp
	marker string
}{
	{regexp.MustCompile(`\bfail(?:s|ed)? to\b`), "not"},
	{regexp.MustCompile(`\brefuse[sd]? to\b`), "not"},
	{regexp.MustCompile(`\bden(?:y|ies|ied) that\b`), "not that"},
	{regexp.MustCompile(`\blittle evidence\b`), "no evidence"},
	{regexp.MustCompile(`опроверг\p{L}*,? что`), "не что"},
	{regexp.MustCompile(`отказал\p{L}* (\p{L}+т[ьи](?:ся)?)`), "не $1"},
}

// wrapped is a line break in the middle of a sentence: a margin, not an end.
var wrapped = regexp.MustCompile(`\n(\p{Ll})`)

func unwrapped(text string) string { return wrapped.ReplaceAllString(text, " $1") }

func plainlyDenied(lower string) string {
	for _, d := range denials {
		lower = d.phrase.ReplaceAllString(lower, d.marker)
	}
	return lower
}

func negationIn(text string) bool { return markerAt(text) >= 0 }

// markerAt is the index of the first negation among the text's words, or -1.
func markerAt(text string) int { return slices.IndexFunc(wordsWithMarks(text), isNegation) }

func isNegation(w string) bool {
	return negations[w] || strings.HasSuffix(w, "n't") || strings.HasSuffix(w, "n\u2019t")
}

// wordsWithMarks keeps apostrophes and hyphens inside words, dashes not.
func wordsWithMarks(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\'' && r != '\u2019' && r != '-'
	})
}

func contentStems(text string) []string {
	var out []string
	for _, w := range tokenizeWords(text) {
		if s := stemWord(w); !functionWords[w] && !negations[w] && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// statement is a piece of a sentence that is asserted, or denied, as a whole.
type statement struct {
	stems   []string
	negated bool
	// Of a denial: the words before its marker, which name what it is about, and
	// the first one after it, which is what is denied.
	subject []string
	denied  string
}

var (
	clauseBreak    = regexp.MustCompile(`[.!?;…]+(?:\s+|$)|\n+|,?\s+(?:but|however|whereas|although|though|но|однако|хотя)\s+`)
	phraseBreak    = regexp.MustCompile(`[,:]\s+|\s*[()—–]\s*|\s+(?:and|и)\s+`)
	exclusion      = regexp.MustCompile(`\s(without|без)\s`)
	complementizer = wordSet(`that whether что чтобы будто`)
)

// statements cuts text where its polarity may change.
func statements(text string) []statement {
	var out []statement

	for _, clause := range clauseBreak.Split(text, -1) {
		var parts []string
		for _, p := range phraseBreak.Split(exclusion.ReplaceAllString(clause, ", $1 "), -1) {
			words := wordsWithMarks(p)
			if len(words) == 0 {
				continue
			}

			// An item of a list goes with what is said of the list, and what is
			// said with the words that say it is so: "не доказано, что X", "что X,
			// не подтвердилось".
			joined := len(parts) > 0 && (complementizer[words[0]] || len(contentStems(p)) < 2 && !negationIn(p) ||
				words[0] == "не" && slices.ContainsFunc(wordsWithMarks(parts[len(parts)-1]), func(w string) bool { return complementizer[w] }))
			if joined {
				parts[len(parts)-1] += " " + p
			} else {
				parts = append(parts, p)
			}
		}

		for _, p := range parts {
			st := statement{stems: contentStems(p), negated: negationIn(p)}
			if len(st.stems) == 0 {
				// "No.", "This is not true.": said of what came before.
				if st.negated && len(out) > 0 {
					out[len(out)-1].negated = !out[len(out)-1].negated
				}
				continue
			}
			if st.negated {
				words, at := wordsWithMarks(p), markerAt(p)
				st.subject = contentStems(strings.Join(words[:at], " "))
				st.denied = append(contentStems(strings.Join(words[at+1:], " ")), st.stems...)[0]
			}
			out = append(out, st)
		}
	}

	return out
}

func (s statement) shares(other statement) int {
	n := 0
	for _, stem := range s.stems {
		if slices.Contains(other.stems, stem) {
			n++
		}
	}
	return n
}

// otherPolarity says whether the claim asserts what the quote denies, or denies
// what it asserts, statement by statement: a "not" about something else in the
// quote neither spoils a claim nor covers for one.
func otherPolarity(claim, quote string) bool {
	claim, quote = plainlyDenied(strings.ToLower(unwrapped(claim))), plainlyDenied(strings.ToLower(unwrapped(quote)))
	claim, quote = neutralized(claim, quote), neutralized(quote, claim)
	quoted := statements(quote)

	for _, c := range statements(claim) {
		if c.negated && deniesMoreThan(c, quoted) || !c.negated && assertsMoreThan(c, quoted) {
			return true
		}
	}

	return false
}

// heldBy says whether a statement of the kind asked for has the word.
func heldBy(quoted []statement, negated bool, stem string) bool {
	return slices.ContainsFunc(quoted, func(q statement) bool { return q.negated == negated && slices.Contains(q.stems, stem) })
}

func mostShared(c statement, quoted []statement, count func(statement) bool) int {
	most := 0
	for _, q := range quoted {
		if count(q) {
			most = max(most, c.shares(q))
		}
	}
	return most
}

// assertsMoreThan: some word of the claim stands in the quote only where
// something is denied. When that is but the subject - "Redis is not a relational
// database. It stores data in memory" - it is the closer statement that counts.
func assertsMoreThan(c statement, quoted []statement) bool {
	denies := func(q statement) bool { return q.negated }
	asserts := func(q statement) bool { return !q.negated }

	subjectOnly := false
	for _, stem := range c.stems {
		if !heldBy(quoted, true, stem) || heldBy(quoted, false, stem) {
			continue
		}
		if slices.ContainsFunc(quoted, func(q statement) bool {
			return q.negated && slices.Contains(q.stems, stem) && !slices.Contains(q.subject, stem)
		}) {
			return true
		}
		subjectOnly = true
	}

	denied, asserted := mostShared(c, quoted, denies), mostShared(c, quoted, asserts)
	if denied == 0 && asserted == 0 {
		return slices.ContainsFunc(quoted, denies)
	}
	return subjectOnly && denied > asserted && len(c.stems) > 1
}

// deniesMoreThan: what the claim denies, the quote asserts, and in more of the
// claim's words than it denies it in. A denial may leave out what was said just
// before - "effective against bacteria but not against viruses" - and is told by
// the word it alone has.
func deniesMoreThan(c statement, quoted []statement) bool {
	for _, q := range quoted {
		if q.negated && slices.ContainsFunc(c.stems, func(stem string) bool {
			return slices.Contains(q.stems, stem) && !slices.Contains(q.subject, stem) && !heldBy(quoted, false, stem)
		}) {
			return false
		}
	}

	named := slices.ContainsFunc(quoted, func(q statement) bool { return slices.Contains(q.stems, c.denied) })
	denied := mostShared(c, quoted, func(q statement) bool { return q.negated })
	asserted := mostShared(c, quoted, func(q statement) bool {
		return !q.negated && (!named || slices.Contains(q.stems, c.denied))
	})
	return denied < asserted || denied == 0
}

// How many words before a quote a negation still governs it.
const leadWords = 4

// inContext widens a quote to the words of its sentence that turn it round.
// "Reduces mortality" out of "does not reduce mortality", or out of "it is not
// proven that X reduces mortality", quotes the page word for word and says the
// opposite.
func inContext(passage, quote string) string {
	passage, quote = unwrapped(passage), unwrapped(quote)
	at := strings.Index(passage, quote)
	if at < 0 {
		return quote
	}

	const ends = ".!?;…\n"
	end := at + len(quote)
	start := strings.LastIndexAny(passage[:at], ends) + 1
	for start < at && passage[start]&0xC0 == 0x80 {
		start++
	}

	lead := wordsWithMarks(passage[start:at])
	if len(lead) > 0 && complementizer[lead[len(lead)-1]] {
		if !strings.ContainsAny(quote[len(quote)-1:], ends) {
			if i := strings.IndexAny(passage[end:], ends); i >= 0 {
				end += i
			} else {
				end = len(passage)
			}
		}
		return passage[start:end]
	}

	near := passage[start:at]
	if i := strings.LastIndexAny(near, ",:()"); i >= 0 {
		near = near[i+1:]
	}
	near = plainlyDenied(strings.ToLower(near))
	fields := strings.Fields(near)
	fields = fields[max(0, len(fields)-leadWords):]
	if i := slices.IndexFunc(fields, negationIn); i >= 0 {
		// "Not only reduces": the phrase tells, so all of it goes along.
		return strings.Join(fields[i:], " ") + " " + quote
	}
	return quote
}
