package facts

import (
	"cmp"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// figure is a number a claim gives - an amount, a date - or a name with digits
// in it, read so that one number written two ways is one.
type figure struct {
	// With its magnitude, without its unit: 2000000 in "2 million km".
	value, times float64
	// What it measures, "" when no unit known here follows, and how many of the
	// kind's base unit one is.
	kind  string
	scale float64

	// A date falls in the years value to until: one, a decade, a century. The
	// value is 0 when only the day and the month are told.
	date       bool
	until      float64
	month, day int
	// Four digits that would do for a year.
	yearly bool

	version bool
	// Set for a number written as versions are: 3.10 is not 3.1.
	written string
	// "GPT-4", "4.0.1": the same only when written the same.
	name string
	// "5m" is five metres or five million.
	millions bool
	// It counts what the next word names, so it is not short of a unit.
	counts bool
}

// amount says whether the figure counts or measures something.
func (f figure) amount() bool { return !f.date && !f.version && f.name == "" }

// same says whether two figures may be one. A figure that says nothing of what
// it measures, or a date without a month, may be the fuller one.
func (f figure) same(g figure) bool {
	switch {
	case f.name != "" || g.name != "":
		return f.name == g.name
	case f.date && g.date:
		either := func(x, y int) bool { return x == y || x == 0 || y == 0 }

		return (f.value == 0 || g.value == 0 || f.within(g) || g.within(f)) && either(f.month, g.month) && either(f.day, g.day)
	case f.date:
		return g.kind == "" && f.value <= g.value && g.value <= f.until
	case g.date:
		return g.same(f)
	case f.kind == g.kind:
		return near(f.value*f.scale, g.value*g.scale) && f.written == g.written
	case g.kind == "":
		return near(f.value, g.value) && (!g.counts || f.kind == "times") || (f.millions && near(f.value*1e6, g.value)) ||
			(f.kind == percent && g.value > 0 && g.value < 1 && near(f.value, g.value*100))
	case f.kind == "":
		return g.same(f)
	}

	return false
}

func (f figure) within(g figure) bool { return g.value <= f.value && f.until <= g.until }

func near(x, y float64) bool { return math.Abs(x-y) <= 1e-9*max(math.Abs(x), math.Abs(y)) }

// otherFigures says whether both claims give numbers, and not the same ones.
func otherFigures(a, b []figure) bool {
	lacks := func(have, want []figure) bool {
		return slices.ContainsFunc(want, func(f figure) bool { return !slices.ContainsFunc(have, f.same) })
	}

	return len(a) > 0 && len(b) > 0 && (lacks(a, b) || lacks(b, a))
}

// piece is a word of a claim, a figure in it, or a pause between its clauses.
type piece struct {
	// Lower case, with ё as е.
	word    string
	capital bool
	figure  *figure
	pause   bool
}

// The dash between the two figures of a range.
const joiner = "-"

func piecesOf(text string) []piece {
	text = respell.Replace(text)
	text = bareFraction.ReplaceAllString(text, "${1}0.$2")
	text = vulgar.ReplaceAllStringFunc(text, func(s string) string {
		r, size := utf8.DecodeLastRuneInString(s)
		return cmp.Or(strings.TrimSpace(s[:len(s)-size]), "0") + vulgarValues[r]
	})
	text = raised.ReplaceAllStringFunc(text, func(s string) string { return "10^" + lowered.Replace(s[2:]) })

	var (
		out      []piece
		last     piece
		negative bool
	)

	add := func(p piece) { out, last = append(out, p), p }

	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		next := i + size

		switch {
		case digitAt(text, i):
			f, end := readFigure(text, i, last.word)
			if negative || last.word == "minus" || last.word == "минус" {
				f.value = -f.value
			}

			add(piece{figure: &f})

			negative, next = false, end
		case unicode.IsLetter(r):
			w, end := lettersAt(text, i)
			low := strings.ToLower(w)
			named := digitAt(text, end) && !versionWords[low] && !currencyCodes[low] ||
				strings.HasPrefix(text[end:], "-") && digitAt(text, end+1) && !yearMarks[low]

			if named {
				end = nameEnd(text, end)
				add(piece{figure: &figure{name: strings.ToLower(text[i:end])}})
			} else if f, after, ok := romanCentury(text, w, end); ok {
				end = after
				add(piece{figure: &f})
			} else {
				add(piece{word: low, capital: unicode.IsUpper(r)})
			}

			next = end
		case strings.ContainsRune("-–—−", r):
			before, _ := utf8.DecodeLastRuneInString(text[:i])
			opens := i == 0 || unicode.IsSpace(before) || strings.ContainsRune("(<=>~`'\"“«[…:", before)
			spaced := opens && strings.HasPrefix(text[next:], " ")

			switch {
			case last.figure != nil && r != '—' && (digitAt(text, next) || spaced && digitAt(text, next+1)):
				add(piece{word: joiner})
			case opens && r != '—' && (digitAt(text, next) || slices.ContainsFunc(currencySigns, func(sign string) bool {
				return strings.HasPrefix(text[next:], sign) && digitAt(text, next+len(sign))
			})):
				negative = true
			case r == '—' || spaced:
				add(piece{pause: true})
			}
		case strings.ContainsRune(",;:()[]…", r):
			add(piece{pause: true})
		case r == '.' && strings.HasPrefix(text[next:], " "):
			if after, _ := utf8.DecodeRuneInString(text[next+1:]); unicode.IsUpper(after) {
				add(piece{pause: true})
			}
		}

		i = next
	}

	return shareUnits(markYears(joinDates(out)))
}

var (
	// "p < .001".
	bareFraction = regexp.MustCompile(`(^|[\s(<=>~])\.(\d)`)
	// "5.97×10²⁴", and once lowered "5.97×10^24".
	raised  = regexp.MustCompile(`10[⁻⁺]?[⁰¹²³⁴⁵⁶⁷⁸⁹]+`)
	lowered = strings.NewReplacer("⁻", "-", "⁺", "", "⁰", "0", "¹", "1", "²", "2", "³", "3", "⁴", "4", "⁵", "5", "⁶", "6", "⁷", "7", "⁸", "8", "⁹", "9")
	scaled  = regexp.MustCompile(`^\s?[×xх·⋅*]\s?10\^([-−]?\d{1,2})`)
	power   = regexp.MustCompile(`^\^([-−]?\d{1,2})`)
	// "2½ years".
	vulgar       = regexp.MustCompile(`(?:\d\s?)?[½¼¾⅓⅔]`)
	vulgarValues = map[rune]string{'½': ".5", '¼': ".25", '¾': ".75", '⅓': ".333", '⅔': ".667"}
)

// A unit of work is one word: "кВт·ч" as "кВтч".
var respell = strings.NewReplacer("ё", "е", "Ё", "Е", "·ч", "ч", "⋅ч", "ч", "·h", "h", "⋅h", "h", "л.с.", "лс", "л. с.", "лс")

func digitAt(text string, i int) bool { return i < len(text) && text[i] >= '0' && text[i] <= '9' }

func digitsEnd(text string, i int) int {
	for digitAt(text, i) {
		i++
	}

	return i
}

func lettersAt(text string, i int) (string, int) {
	end := i
	for end < len(text) {
		r, size := utf8.DecodeRuneInString(text[end:])
		if !unicode.IsLetter(r) {
			break
		}

		end += size
	}

	return text[i:end], end
}

// nameEnd is where a name with digits in it ends: "qwen3-embedding:0.6b".
func nameEnd(text string, i int) int {
	inName := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

	for i < len(text) {
		r, size := utf8.DecodeRuneInString(text[i:])
		after, _ := utf8.DecodeRuneInString(text[i+size:])

		if !inName(r) && (!strings.ContainsRune("-._:", r) || !inName(after)) {
			break
		}

		i += size
	}

	return i
}

var (
	yearFirst = regexp.MustCompile(`^(\d{4})[-./](\d{1,2})[-./](\d{1,2})(?:\D|$)`)
	yearLast  = regexp.MustCompile(`^(\d{1,2})([./])(\d{1,2})[./](\d{4})(?:\D|$)`)
)

// numericDate reads 2024-09-10 and 10.09.2024. With slashes the day comes first
// or second by country: one that cannot be told is a name.
func numericDate(text string) (figure, int, bool) {
	number := func(at []int, group int) int {
		n, _ := strconv.Atoi(text[at[2*group]:at[2*group+1]])
		return n
	}

	var year, month, day, end int

	if at := yearFirst.FindStringSubmatchIndex(text); at != nil {
		year, month, day, end = number(at, 1), number(at, 2), number(at, 3), at[7]
	} else if at := yearLast.FindStringSubmatchIndex(text); at != nil {
		day, month, year, end = number(at, 1), number(at, 3), number(at, 4), at[9]

		if slash := text[at[4]:at[5]] == "/"; slash && month > 12 {
			day, month = month, day
		} else if slash && day <= 12 && day != month {
			return figure{name: text[:end]}, end, true
		}
	}

	if month < 1 || month > 12 || day < 1 || day > 31 {
		return figure{}, 0, false
	}

	return figure{date: true, value: float64(year), until: float64(year), month: month, day: day}, end, true
}

var groupSeparators = []string{" ", "\u00a0", "\u202f", "\u2009", ",", ".", "'", "’", "_"}

// digitsAt reads a number's digits, its thousands joined and its decimal mark a
// point: "1 500 000", "1,500,000" and "1.500.000" are "1500000", "3,5" is "3.5".
// A comma before three digits marks thousands in Russian too: taken wrongly, it
// costs one question to the model.
func digitsAt(text string, i int) (digits string, grouped bool, end int) {
	end = digitsEnd(text, i)
	digits = text[i:end]

	if len(digits) <= 3 && digits[0] != '0' {
		joined, at, groups, separator := digits, end, 0, ""

		for {
			k := slices.IndexFunc(groupSeparators, func(s string) bool { return strings.HasPrefix(text[at:], s) })
			if k < 0 || (groups > 0 && groupSeparators[k] != separator) {
				break
			}

			from := at + len(groupSeparators[k])
			to := digitsEnd(text, from)

			if to-from != 3 {
				break
			}

			joined, at, separator = joined+text[from:to], to, groupSeparators[k]
			groups++
		}

		// "1.500" is one and a half.
		if groups > 1 || (groups == 1 && separator != ".") {
			digits, grouped, end = joined, true, at
		}
	}

	for end < len(text) && (text[end] == '.' || text[end] == ',') && digitAt(text, end+1) {
		comma := text[end] == ','
		if comma && strings.Contains(digits, ".") {
			break
		}

		to := digitsEnd(text, end+1)
		digits, end = digits+"."+text[end+1:to], to

		if comma || grouped {
			break
		}
	}

	return digits, grouped, end
}

// readFigure reads the figure at i and what says of what: a magnitude, a unit,
// a year's or an ordinal's ending. before is the word it follows.
func readFigure(text string, i int, before string) (figure, int) {
	if f, end, ok := numericDate(text[i:]); ok {
		return f, i + end
	}

	digits, grouped, end := digitsAt(text, i)
	f := figure{times: 1, scale: 1, version: versionWords[before]}

	if f.version || strings.Count(digits, ".") > 1 {
		for strings.HasSuffix(digits, ".0") {
			digits = strings.TrimSuffix(digits, ".0")
		}

		if strings.Count(digits, ".") > 1 {
			to := nameEnd(text, end)
			return figure{name: digits + strings.ToLower(text[end:to]), version: true}, to
		}

		f.version = true
	}

	f.value, _ = strconv.ParseFloat(digits, 64)

	if _, fraction, ok := strings.Cut(digits, "."); ok && !grouped && strings.Contains(text[i:end], ".") &&
		strings.HasSuffix(fraction, "0") && strings.Trim(fraction, "0") != "" {
		f.written = digits
	}

	if f.version {
		return f, end
	}

	if at := scaled.FindStringSubmatchIndex(text[end:]); at != nil {
		f.times = exponent(text[end+at[2] : end+at[3]])
		f.value, f.written, end = f.value*f.times, "", end+at[1]
	} else if at := power.FindStringSubmatchIndex(text[end:]); at != nil && digits == "10" {
		f.value, end = exponent(text[end+at[2]:end+at[3]]), end+at[1]
	}

	f.yearly = !grouped && len(digits) == 4 && !strings.Contains(digits, ".") && f.value >= 1000 && f.value <= 2100

	return f.follow(text, i, end, before)
}

func exponent(digits string) float64 {
	n, _ := strconv.Atoi(strings.Replace(digits, "−", "-", 1))

	return math.Pow10(n)
}

// follow reads on from the digits, which end at end.
func (f figure) follow(text string, i, end int, before string) (figure, int) {
	w, gap, next := wordAfter(text, end)
	low := strings.ToLower(w)
	ordinal := false

	switch {
	case gap == "" && low == "s" && f.decade(before == "the" || before == "early" || before == "late" || before == "mid"),
		gap == "-" && decadeEndings[low] && f.decade(yearsNext.MatchString(text[next:])):
		return f, next
	case gap == "" && (low == "st" || low == "nd" || low == "rd" || low == "th"), gap == "-" && ordinalEndings[low]:
		ordinal, end = true, next
		w, gap, next = wordAfter(text, end)
		low = strings.ToLower(w)
	}

	if c, ok := centuryOf(f.value, low, ordinal); ok {
		return c.inEra(text, next)
	}

	// "2–3 века" is how long, "16–17 вв." is when.
	if (ordinal || f.value > 4) && centuryRange.MatchString(text[end:]) {
		if c, ok := centuryOf(f.value, "веке", true); ok {
			return c, end
		}
	}

	// "1500 г" is a weight as well.
	dotted := strings.HasPrefix(text[next:], ".")
	inYears := yearWords[low] && (low != "г" || !weighed.MatchString(text[:i]) &&
		(dotted || beforeYear[before] || months[before] != 0 || milestoneWords[before] != 0))
	numbered := f.value >= 100 && f.value <= 2100 && (low == "году" || low == "г" && dotted && before == "в")

	if low == "г" && dotted && eraOf(text, next+1) != 0 {
		f.date, f.until = true, f.value
		return f.inEra(text, next+1)
	}

	if (f.yearly && inYears || numbered) && gap != "-" {
		f.date, f.until = true, f.value
		return f.inEra(text, skipDot(text, next))
	}

	if f.value > 0 && f.times == 1 && !f.yearly && eraOf(text, end) != 0 || f.yearly && eraOf(text, end) < 0 {
		f.date, f.until = true, f.value
		return f.inEra(text, end)
	}

	money, paid := currencyBefore(text[:i], before)

	for {
		m := magnitudeOf(w, gap, paid)
		if m == 0 {
			break
		}

		f.value, f.times, f.yearly, f.written = f.value*m, f.times*m, false, ""
		end = skipDot(text, next)
		w, gap, next = wordAfter(text, end)
	}

	if paid {
		f.kind, f.scale, f.yearly, f.written = money.kind, money.scale, false, ""
	}

	if at := clock.FindStringSubmatchIndex(text[end:]); at != nil && f.times == 1 {
		half := max(at[2], at[4])
		f.kind, f.yearly = "clock "+strings.ToLower(text[end+half:end+max(at[3], at[5])]), false
		return f, end + at[1]
	}

	m, after, ok := measureAt(text, end)
	if ok && f.times > 1 && strings.HasPrefix(strings.ToLower(w), "pound") {
		m = units["gbp"]
	}

	switch {
	case ok && !paid:
		f.kind, f.scale, f.yearly, f.written = m.kind, m.scale, false, ""
		f.millions = w == "m" && gap == "" && f.times == 1
		end = skipDot(text, after)
	case paid:
		if per, after, ok := rateAt(text, end); ok {
			f.kind, f.scale, end = f.kind+"/"+per.kind, f.scale/per.scale, after
		}
	case gap == " " && (f.named(w) || w == low && counted(w)):
		f.counts = true

		// "100 requests per minute".
		if per, after, ok := rateAt(text, next); ok {
			f.kind, f.scale, f.yearly, end = "/"+per.kind, 1/per.scale, false, after
		}
	case gap == "" && w != "" && !ordinal && f.times == 1 && !paid:
		// "5G", "1080p".
		end = nameEnd(text, end)
		return figure{name: strings.ToLower(text[i:end])}, end
	}

	return f, end
}

// counted says whether a word after a number is what it counts, as far as that
// can be told: a short one is likely no noun.
func counted(w string) bool {
	low := strings.ToLower(w)

	return utf8.RuneCountInString(w) > 3 && !functionWords[low] && milestoneWords[low] == 0 && months[low] == 0
}

// named says whether what a number counts, or its unit, is written as a name:
// "40 Russians", "300 K". A year has whoever did something in it next.
func (f figure) named(w string) bool { return !f.yearly && w != strings.ToLower(w) }

// eraOf is -1 before "BC" and "до н. э.", 1 before "AD" and "н. э.", or 0.
func eraOf(text string, at int) int {
	m := era.FindStringSubmatch(text[at:])

	switch {
	case m == nil:
		return 0
	case m[1] != "":
		return -1
	}

	return 1
}

// inEra dates a year or a century before our era, if at says so.
func (f figure) inEra(text string, at int) (figure, int) {
	switch eraOf(text, at) {
	case 0:
		return f, at
	case -1:
		f.value, f.until = -f.until, -f.value
	}

	return f, at + len(era.FindString(text[at:]))
}

// wordAfter is the word or the sign that follows, and whether after a space or
// a hyphen.
func wordAfter(text string, at int) (w, gap string, end int) {
	for _, space := range []string{" ", "\u00a0", "\u202f", "\u2009", "-"} {
		if strings.HasPrefix(text[at:], space) {
			gap, at = " ", at+len(space)
			if space == "-" {
				gap = "-"
			}

			break
		}
	}

	r, size := utf8.DecodeRuneInString(text[at:])

	switch {
	case r == '°':
		// The letter may be Cyrillic.
		scale, after := lettersAt(text, at+size)
		if scale == "C" || scale == "С" {
			return "°c", gap, after
		} else if scale == "F" {
			return "°f", gap, after
		}

		return "°", gap, at + size
	case strings.ContainsRune("%‰$€₽£¥₹₴×", r):
		return string(r), gap, at + size
	}

	w, end = lettersAt(text, at)

	return w, gap, end
}

// skipDot steps over the full stop of "млн." and "г.", not over a sentence's.
func skipDot(text string, at int) int {
	if strings.HasPrefix(text[at:], ". ") {
		if after, _ := utf8.DecodeRuneInString(text[at+2:]); !unicode.IsUpper(after) {
			return at + 1
		}
	}

	return at
}

// decade makes the figure the years of its decade, "1990s" or "90-е"; told says
// that two digits are years too, not seconds.
func (f *figure) decade(told bool) bool {
	from := f.value
	if told && from >= 20 && from <= 90 {
		from += 1900
	}

	if from < 1000 || from > 2100 || math.Mod(from, 10) != 0 {
		return false
	}

	// "The 1700s" are a century, "the 2000s" ten years.
	span := 9.0
	if math.Mod(from, 100) == 0 && from < 1900 {
		span = 99
	}

	*f = figure{date: true, value: from, until: from + span}

	return true
}

// centuryOf tells the 18th century from 18 centuries.
func centuryOf(n float64, w string, ordinal bool) (figure, bool) {
	if n < 1 || n > 21 || n != math.Trunc(n) {
		return figure{}, false
	}

	switch w {
	case "веке", "веку", "веком", "столетии", "вв":
	case "век", "века":
		if !ordinal && n < 5 {
			return figure{}, false
		}
	case "century", "centuries", "веков", "веках", "веками", "столетия", "столетий", "столетиях":
		if !ordinal {
			return figure{}, false
		}
	default:
		return figure{}, false
	}

	return figure{date: true, value: (n - 1) * 100, until: n * 100}, true
}

// romanCentury reads "XVIII век", its letters Latin or the Cyrillic ones that
// look like them.
func romanCentury(text, w string, end int) (figure, int, bool) {
	values := map[rune]float64{'I': 1, 'І': 1, 'V': 5, 'X': 10, 'Х': 10}

	var n, before float64

	for _, r := range w {
		v := values[r]
		if v == 0 {
			return figure{}, 0, false
		}

		if n += v; v > before {
			n -= 2 * before
		}

		before = v
	}

	// "XVI–XVII вв.": the first is a century as the second is.
	if m := romanRange.FindStringSubmatch(text[end:]); m != nil {
		if _, _, ok := romanCentury(text, m[2], end+len(m[0])); ok {
			f, _ := centuryOf(n, "веке", true)
			return f, end, true
		}
	}

	century, _, next := wordAfter(text, end)
	if century = strings.ToLower(century); (century == "в" || century == "вв") && strings.HasPrefix(text[next:], ".") {
		century, next = "веке", next+1
	}

	f, ok := centuryOf(n, century, true)
	if ok {
		f, next = f.inEra(text, next)
	}

	return f, next, ok
}

var (
	versionWords   = set("v ver version versions версия версии версию версией")
	yearWords      = set("г гг год года году годом годы годов годах")
	decadeEndings  = set("е х ые ых ми")
	ordinalEndings = set("й я е го му м х ый ой ая ое ую ом ти ми")
	// What a year follows, when it counts nothing: "by 1500" and "from 1500" are
	// as likely to be amounts.
	yearMarks = set("in since until till during circa ca early late mid pre post year spring summer autumn fall winter в")
	// These follow only where the number ends its clause.
	yearMarksRu = set("с к до после")
	beforeYear  = set("в с к по после - весной летом осенью зимой")
	weighed     = regexp.MustCompile(`(?i)(?:вес|масс|порци|нетто|брутто)\p{L}*(?:\s+\p{L}+){0,3}\s*$`)
	yearsNext   = regexp.MustCompile(`^\s?(?:год|гг)`)
	clock       = regexp.MustCompile(`(?i)^\s?(?:([ap])\.?\s?m\b\.?|час\p{L}*\s(утра|вечера|ночи|дня))`)

	functionWords = set(`about above after again also around because been before being between both during each from have into just more most
		only over since such than that their them then there these they this those through till toward towards under until upon were what when where
		which while will with within without would
		более больше было была были быть ведь вместе вокруг всего если затем или когда который которая которые лишь между менее меньше около
		перед после потом почти при против себя среди также того тогда только тоже через этого этой этом чтобы`)

	era          = regexp.MustCompile(`^,?[ \x{00a0}](?:(BCE?\b|B\.\s?C\.(?:\s?E\.)?|до\s(?:н\.\s?э\.|нашей\sэры))|(?:AD\b|A\.\s?D\.|CE\b|н\.\s?э\.|нашей\sэры))`)
	centuryRange = regexp.MustCompile(`^\s?[–—-]\s?\d{1,2}(?:st|nd|rd|th|-(?:й|го|м|х))?\s(?:centur|век|столет|вв\.)`)
	romanRange   = regexp.MustCompile(`^\s?([–—-]|и)\s?([IVXХІ]+)`)
)

func set(list string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(list) {
		out[w] = true
	}

	return out
}

var months = func() map[string]int {
	out := map[string]int{}

	for i, forms := range []string{
		"january jan январь января январе янв", "february feb февраль февраля феврале фев февр",
		"march mar март марта марте", "april apr апрель апреля апреле апр", "may май мая мае",
		"june jun июнь июня июне", "july jul июль июля июле", "august aug август августа августе авг",
		"september sept sep сентябрь сентября сентябре сент", "october oct октябрь октября октябре окт",
		"november nov ноябрь ноября ноябре нояб", "december dec декабрь декабря декабре дек",
	} {
		for _, w := range strings.Fields(forms) {
			out[w] = i + 1
		}
	}

	return out
}()

// joinDates makes one figure of a day, a month and a year.
func joinDates(in []piece) []piece {
	day := func(p piece) bool {
		return p.figure != nil && p.figure.amount() && p.figure.kind == "" && p.figure.times == 1 &&
			p.figure.value >= 1 && p.figure.value <= 31 && p.figure.value == math.Trunc(p.figure.value)
	}

	var out []piece

	for i := 0; i < len(in); i++ {
		month := months[in[i].word]
		// "may" and "march" are verbs too.
		if month == 0 || (in[i].word[0] < utf8.RuneSelf && !in[i].capital) {
			out = append(out, in[i])
			continue
		}

		f, next := figure{date: true, month: month}, i+1

		if n := len(out); n > 0 && day(out[n-1]) {
			f.day, out = int(out[n-1].figure.value), out[:n-1]
		} else if n > 1 && out[n-1].word == "of" && day(out[n-2]) {
			f.day, out = int(out[n-2].figure.value), out[:n-2]
		} else if next < len(in) && day(in[next]) {
			f.day = int(in[next].figure.value)
			next++
		}

		year := next
		if year < len(in) && (in[year].pause || in[year].word == "of") {
			year++
		}

		if year < len(in) && in[year].figure != nil && in[year].figure.yearly && !in[year].figure.counts {
			f.value, f.until, next = in[year].figure.value, in[year].figure.value, year+1
		}

		// In "in March 2018 researchers found" the year may be a count: the
		// month is told all the same.
		if f.day == 0 && f.value == 0 && (next >= len(in) || in[next].figure == nil || !in[next].figure.yearly) {
			out = append(out, in[i])
			continue
		}

		out = append(out, piece{figure: &f})
		i = next - 1
	}

	return out
}

// markYears tells the years from other four-digit numbers by what stands beside
// them.
func markYears(in []piece) []piece {
	mark := func(p piece) { p.figure.date, p.figure.until = true, p.figure.value }
	unknown := func(i int) bool {
		return in[i].figure != nil && in[i].figure.yearly && in[i].figure.amount() && in[i].figure.kind == ""
	}
	joined := func(i int) bool {
		return in[i].word == joiner || in[i].word == "to" || in[i].word == "по" || in[i].word == "до"
	}
	year := func(i int) bool { return in[i].figure != nil && in[i].figure.date && in[i].figure.value > 0 }

	for i := 1; i < len(in); i++ {
		if !unknown(i) {
			continue
		}

		ends := i+1 == len(in) || in[i+1].pause

		if yearMarks[in[i-1].word] && !in[i].figure.counts || yearMarksRu[in[i-1].word] && ends {
			mark(in[i])
		}
	}

	for i := range in {
		if unknown(i) && (i > 1 && joined(i-1) && year(i-2) || i+2 < len(in) && joined(i+1) && year(i+2)) {
			mark(in[i])
		}
	}

	return in
}

// shareUnits gives a range's first figure what only its second is written with:
// "5-7 million km".
func shareUnits(in []piece) []piece {
	for i := 0; i+2 < len(in); i++ {
		a, b := in[i].figure, in[i+2].figure
		if a == nil || b == nil || !a.amount() || !b.amount() || (in[i+1].word != joiner && in[i+1].word != "to" && in[i+1].word != "до") {
			continue
		}

		// "from 900 to 1 million" is not from 900 million.
		if a.times == 1 && b.times > 1 && a.value < 100*b.value/b.times {
			a.value, a.times, a.written = a.value*b.times, b.times, ""
		}

		if a.kind == "" && b.kind != "" {
			a.kind, a.scale, a.written = b.kind, b.scale, ""
		} else if b.kind == "" && a.kind != "" {
			b.kind, b.scale, b.written = a.kind, a.scale, ""
		}
	}

	return in
}
