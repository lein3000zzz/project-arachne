package answer

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// excerpt cuts text to at most limit runes, at the last sentence or line end in
// its final third if there is one, else at a word boundary.
func excerpt(text string, limit int) string {
	text = strings.TrimSpace(text)

	runes := []rune(text)
	if limit <= 0 || len(runes) <= limit {
		return text
	}

	cut := string(runes[:limit])
	floor := len(string(runes[:limit*2/3]))

	if i := max(strings.LastIndex(cut, ". "), strings.LastIndex(cut, "\n")); i >= floor {
		return strings.TrimSpace(cut[:i+1]) + " …"
	}

	if i := strings.LastIndexAny(cut, " \t"); i > 0 {
		return strings.TrimSpace(cut[:i]) + " …"
	}

	return cut + "…"
}

// focus cuts text like excerpt, but from the sentence where the excerpt holds
// the most of the question's words. A chunk is about twice an excerpt, and what
// the search matched is as often in its second half as in its first.
//
// In a text of another script only names and numbers can match, and a number
// alone - a year, a footnote - says nothing of where the answer is: when no
// name of the question is there, the excerpt is the text's beginning.
func focus(text string, limit int, terms []string) string {
	text = strings.TrimSpace(text)
	if CrossScript(strings.Join(terms, " "), text) {
		names := slices.DeleteFunc(slices.Clone(terms), func(t string) bool { return !strings.ContainsFunc(t, unicode.IsLetter) })
		if hits(text, names) == 0 {
			terms = nil
		}
	}

	if limit <= 0 || utf8.RuneCountInString(text) <= limit || len(terms) == 0 {
		return excerpt(text, limit)
	}

	best := excerpt(text, limit)
	most := hits(best, terms)

	for _, start := range sentences(text) {
		cut := excerpt(text[start:], limit)
		if n := hits(cut, terms); n > most {
			best, most = "… "+cut, n
		}
	}

	return best
}

// CrossScript reports whether the two texts are in different scripts, as a
// Russian question and an English page are: their words cannot match as
// written. A text without letters is in no script.
func CrossScript(a, b string) bool {
	sa, sb := scriptOf(a), scriptOf(b)
	return sa != "" && sb != "" && sa != sb
}

type script struct {
	name   string
	tables []*unicode.RangeTable
}

var scripts = []script{
	{"cyrillic", []*unicode.RangeTable{unicode.Cyrillic}},
	{"cjk", []*unicode.RangeTable{unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul}},
	{"arabic", []*unicode.RangeTable{unicode.Arabic}},
	{"greek", []*unicode.RangeTable{unicode.Greek}},
	{"hebrew", []*unicode.RangeTable{unicode.Hebrew}},
	{"devanagari", []*unicode.RangeTable{unicode.Devanagari}},
	{"thai", []*unicode.RangeTable{unicode.Thai}},
	{"latin", []*unicode.RangeTable{unicode.Latin}},
}

// scriptOf is the script a text is written in. Technical prose in any other
// script is full of Latin names and code, hardly the reverse: a sixth of the
// letters is enough for it not to be Latin.
func scriptOf(text string) string {
	letters, latin := 0, len(scripts)-1
	counts := make([]int, len(scripts))

	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}

		letters++
		if i := slices.IndexFunc(scripts, func(s script) bool { return unicode.In(r, s.tables...) }); i >= 0 {
			counts[i]++
		}
	}

	best := 0
	for i := range counts[:latin] {
		if counts[i] > counts[best] {
			best = i
		}
	}

	switch {
	case counts[best] > 0 && counts[best]*6 >= letters:
		return scripts[best].name
	case counts[latin] > 0:
		return scripts[latin].name
	default:
		return ""
	}
}

// sentences lists where each sentence or line after the first begins.
func sentences(text string) []int {
	var out []int

	for i := 0; i < len(text)-1; i++ {
		if text[i] != '\n' && (!strings.ContainsRune(".!?", rune(text[i])) || text[i+1] != ' ') {
			continue
		}

		j := i + 1
		for j < len(text) && strings.ContainsRune(" \t\n", rune(text[j])) {
			j++
		}

		if j < len(text) {
			out = append(out, j)
		}

		i = j - 1
	}

	return out
}

// terms are the question's words that can tell one part of a text from
// another.
func terms(query string) []string {
	var out []string

	for _, w := range words(unyo(query)) {
		if !stopWords[w] && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}

	return out
}

func words(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// Russian is printed with ё and without: "Пётр" and "Петр" are one word.
var unyo = strings.NewReplacer("ё", "е", "Ё", "Е").Replace

// hits counts the terms text holds, each once.
func hits(text string, terms []string) int {
	return len(held(text, terms))
}

// held is the terms text holds.
func held(text string, terms []string) []string {
	in := words(unyo(text))

	var out []string

	for _, t := range terms {
		if slices.ContainsFunc(in, func(w string) bool { return alike(t, w) }) {
			out = append(out, t)
		}
	}

	return out
}

// alike: words sharing the first two thirds of the shorter one - "enemy" and
// "enemies", "враг" and "врагу" - roughly what a stemmer finds, without one,
// or the same stem where an ending is most of the word: "дня" and "дней".
// Words of one or two letters are too short to share anything but themselves,
// and what starts with a number is the same or not: 2016 is not 2019, nor 5G 5,
// though 1812 is 1812г.
func alike(a, b string) bool {
	if digits(a) != "" || digits(b) != "" {
		bare := a == digits(a) || b == digits(b)
		return a == b || digits(a) == digits(b) && (counted(a) && counted(b) || bare && len(digits(a)) >= 3)
	}

	ra, rb := []rune(a), []rune(b)

	shorter := min(len(ra), len(rb))
	if shorter < 3 {
		return a == b
	}

	need := max(3, (2*shorter+2)/3)

	common := 0
	for common < shorter && ra[common] == rb[common] {
		common++
	}

	return common >= need || common > 0 && !stopWords[a] && !stopWords[b] && sameStem(stem(a), stem(b))
}

// digits is the number a word starts with: 1990 of "1990s".
func digits(word string) string {
	return word[:len(word)-len(strings.TrimLeft(word, "0123456789"))]
}

// counted: the word is a number alone, a decade or an ordinal.
func counted(word string) bool {
	return slices.Contains([]string{"", "s", "st", "nd", "rd", "th", "е", "й", "я", "х", "го"}, word[len(digits(word)):])
}

// Longest first: the first that fits is cut.
var (
	russianEndings = strings.Fields("ями ами ого его ому ему ыми ими ев ов ей ой ий ый ая яя ое ее ые ие ую юю ам ям ах ях ом ем ью ия ии ию а я о е и ы у ю й ь")
	englishEndings = strings.Fields("ies ied ing es ed s e y")
)

// stem cuts a word's ending, leaving two letters at least, and in Russian the
// soft sign or й before the last consonant, which come and go with it.
func stem(word string) string {
	first, _ := utf8.DecodeRuneInString(word)
	russian := unicode.Is(unicode.Cyrillic, first)

	endings := englishEndings
	if russian {
		endings = russianEndings
	}

	for _, end := range endings {
		cut, ok := strings.CutSuffix(word, end)
		if ok && utf8.RuneCountInString(cut) >= 2 && (end != "y" || !strings.ContainsRune("aeiou", rune(cut[len(cut)-1]))) {
			word = cut
			break
		}
	}

	if r := []rune(word); russian && len(r) >= 3 && strings.ContainsRune("ьй", r[len(r)-2]) {
		return string(append(r[:len(r)-2], r[len(r)-1]))
	}

	return word
}

// sameStem: the same, or but for the vowel Russian drops before an ending:
// "рынок" and "рынка", "отец" and "отца".
func sameStem(a, b string) bool {
	return a == b || dropVowel(a) == b || a == dropVowel(b)
}

func dropVowel(stem string) string {
	r := []rune(stem)
	if n := len(r); n >= 4 && strings.ContainsRune("ео", r[n-2]) && strings.ContainsRune("вгклмнрц", r[n-1]) {
		return string(append(r[:n-2], r[n-1]))
	}

	return stem
}

var stopWords = func() map[string]bool {
	m := map[string]bool{}

	for _, w := range strings.Fields(`
		a an the and or but nor of to in on at by for with from about into onto over under
		as is are was were be been being am do does did have has had
		what which who whom whose why how when where whether that this these those
		it its there their they them i me my we our us you your he him his she her
		not no if than then so such can could should would will shall may might must
		also just very more most some any all each other please tell explain describe
		и а но или да не ни что чем чём чего как так также такой какой какая какое какие каков
		кто кого где куда когда почему зачем ли же бы в во на с со по к ко о об обо от до из за
		для у при про через между над под это этот эта эти то тот та те он она оно они его её ее
		их мы вы я ты мне нас вас нам вам есть был была было были быть будет можно нужно ещё еще
		уже очень расскажи объясни опиши`) {
		m[w] = true
	}

	return m
}()
