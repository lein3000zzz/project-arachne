package facts

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const percent = "%"

// measure is what a unit measures, and how many of the kind's base unit it is.
type measure struct {
	kind  string
	scale float64
}

const (
	daySeconds  = 86400
	yearSeconds = 365.25 * daySeconds
)

// Units as written: mW is not MW. Longer ones are looked for in lower case too.
var units = lookup(map[measure]string{
	{"length", 1e-9}: "nm нм nanometre nanometer", {"length", 1e-6}: "µm μm мкм micron micrometre micrometer",
	{"length", 1e-3}: "mm мм millimetre millimeter", {"length", 1e-2}: "cm см centimetre centimeter",
	{"length", 1}: "m м metre meter", {"length", 1e3}: "km км kilometre kilometer",
	{"length", 0.0254}: "inch inche", {"length", 0.3048}: "ft foot feet", {"length", 0.9144}: "yard", {"length", 1609.344}: "mi mile",
	{"area", 1e4}: "ha га hectare", {"area", 4046.8564224}: "acre",
	{"volume", 1e-6}: "ml мл millilitre milliliter", {"volume", 1e-3}: "l L л litre liter",
	{"mass", 1e-3}: "mg мг milligram", {"mass", 1}: "g г gram", {"mass", 1e3}: "kg кг kilo kilogram", {"mass", 1e6}: "t т ton tonne",
	{"mass", 1e-6}: "mcg µg μg мкг microgram", {"mass", 453.59237}: "lb pound", {"mass", 28.349523125}: "oz ounce",
	{"mass", 1e9}: "kt кт kiloton", {"mass", 1e12}: "Mt Мт megaton", {"mass", 1e15}: "Gt Гт gigaton",
	{"time", 1e-9}: "ns нс nanosecond", {"time", 1e-6}: "µs μs мкс microsecond", {"time", 1e-3}: "ms мс millisecond",
	{"time", 1}: "s sec сек second", {"time", 60}: "min мин minute", {"time", 3600}: "h hr ч hour",
	{"time", daySeconds}: "day день дня дней дни сутки суток сут", {"time", 7 * daySeconds}: "week wk", {"time", yearSeconds / 12}: "month mo мес", {"time", yearSeconds}: "year yr",
	{"length/time", 1609.344 / 3600}: "mph", {"length/time", 1 / 3.6}: "kph kmh",
	{"bytes", 1}: "B byte", {"bytes", 1e3}: "kb кб kilobyte", {"bytes", 1e6}: "mb мб megabyte", {"bytes", 1e9}: "gb гб gigabyte",
	{"bytes", 1e12}: "tb тб terabyte", {"bytes", 1e15}: "pb пб petabyte", {"bytes", 1e18}: "eb эб exabyte",
	{"bytes", 1 << 10}: "kib", {"bytes", 1 << 20}: "mib", {"bytes", 1 << 30}: "gib", {"bytes", 1 << 40}: "tib",
	{"bits", 1}: "bit бит", {"bits", 1e3}: "kbit кбит", {"bits", 1e6}: "mbit мбит", {"bits", 1e9}: "gbit гбит", {"bits", 1e12}: "tbit тбит",
	{"bits/time", 1}: "bps", {"bits/time", 1e3}: "kbps", {"bits/time", 1e6}: "mbps", {"bits/time", 1e9}: "gbps", {"bits/time", 1e12}: "tbps",
	{"frequency", 1}: "Hz Гц hertz", {"frequency", 1e3}: "kHz кГц kilohertz", {"frequency", 1e6}: "MHz МГц megahertz",
	{"frequency", 1e9}: "GHz ГГц gigahertz", {"frequency", 1e12}: "THz ТГц",
	{"power", 1e-3}: "mW мВт", {"power", 1}: "W Вт watt", {"power", 1e3}: "kW кВт kilowatt", {"power", 1e6}: "MW МВт megawatt",
	{"power", 1e9}: "GW ГВт gigawatt", {"power", 1e12}: "TW ТВт terawatt",
	{"energy", 1}: "Wh Втч", {"energy", 1e3}: "kWh кВтч", {"energy", 1e6}: "MWh МВтч", {"energy", 1e9}: "GWh ГВтч", {"energy", 1e12}: "TWh ТВтч",
	{"voltage", 1e-3}: "mV мВ millivolt", {"voltage", 1}: "V В volt", {"voltage", 1e3}: "kV кВ kilovolt", {"voltage", 1e6}: "MV МВ megavolt",
	{"current", 1e-3}: "mA мА milliamp", {"current", 1}: "amp ampere",
	{"pressure", 1}: "Pa Па pascal", {"pressure", 1e3}: "kPa кПа kilopascal", {"pressure", 1e6}: "MPa МПа megapascal", {"pressure", 1e9}: "GPa ГПа", {"pressure", 1e5}: "bar бар",
	{"electronvolts", 1}: "eV эВ", {"electronvolts", 1e3}: "keV кэВ", {"electronvolts", 1e6}: "MeV МэВ", {"electronvolts", 1e9}: "GeV ГэВ", {"electronvolts", 1e12}: "TeV ТэВ",
	{"heat", 1}: "J Дж joule", {"heat", 1e3}: "kJ кДж kilojoule", {"heat", 1e6}: "MJ МДж megajoule", {"heat", 1e9}: "GJ ГДж", {"heat", 1e12}: "TJ ТДж",
	{"dose", 1}: "Sv Зв", {"dose", 1e-3}: "mSv мЗв", {"dose", 1e-6}: "µSv μSv мкЗв", {"share", 1e-3}: "‰", {"share", 1e-6}: "ppm", {"share", 1e-9}: "ppb", {"heat", 4.184}: "cal кал", {"heat", 4184}: "kcal ккал",
	{"power", 745.7}: "hp horsepower лс", {"length/time", 1852. / 3600}: "knot",
	{"time", 10 * yearSeconds}: "decade", {"time", 100 * yearSeconds}: "century centurie",
	{"celsius", 1}: "°c celsius", {"fahrenheit", 1}: "°f fahrenheit",
	{percent, 1}: "% percent pct", {"times", 1}: "x х × times раз раза",
	{"usd", 1}: "$ usd dollar долл", {"eur", 1}: "€ eur euro евро", {"rub", 1}: "₽ rub ruble rouble руб", {"gbp", 1}: "£ gbp", {"yen", 1}: "¥ jpy yen",
	{"inr", 1}: "₹ inr rupee", {"uah", 1}: "₴ uah грн", {"aud", 1}: "aud", {"cad", 1}: "cad", {"chf", 1}: "chf", {"cny", 1}: "cny yuan",
})

var unitsRu = lookup(map[measure]string{
	{"length", 1e-9}: "нанометр", {"length", 1e-6}: "микрометр микрон", {"length", 1e-3}: "миллиметр", {"length", 1e-2}: "сантиметр",
	{"length", 1}: "метр", {"length", 1e3}: "километр", {"length", 0.0254}: "дюйм", {"length", 0.3048}: "фут", {"length", 1609.344}: "мил",
	{"area", 1e4}: "гектар", {"volume", 1e-6}: "миллилитр", {"volume", 1e-3}: "литр",
	{"mass", 1e-3}: "миллиграмм", {"mass", 1}: "грамм", {"mass", 1e3}: "килограмм", {"mass", 1e6}: "тонн",
	{"time", 1e-9}: "наносекунд", {"time", 1e-6}: "микросекунд", {"time", 1e-3}: "миллисекунд", {"time", 1}: "секунд",
	{"time", 60}: "минут", {"time", 3600}: "час", {"time", 7 * daySeconds}: "недел", {"time", yearSeconds / 12}: "месяц", {"time", yearSeconds}: "год лет",
	{"bytes", 1}: "байт", {"bytes", 1e3}: "килобайт", {"bytes", 1e6}: "мегабайт", {"bytes", 1e9}: "гигабайт", {"bytes", 1e12}: "терабайт",
	{"frequency", 1}: "герц", {"frequency", 1e3}: "килогерц", {"frequency", 1e6}: "мегагерц", {"frequency", 1e9}: "гигагерц",
	{"power", 1}: "ватт", {"power", 1e3}: "киловатт", {"power", 1e6}: "мегаватт", {"power", 1e9}: "гигаватт",
	{"mass", 1e-6}: "микрограмм", {"mass", 1e9}: "килотонн", {"mass", 1e12}: "мегатонн", {"voltage", 1}: "вольт", {"voltage", 1e3}: "киловольт",
	{"time", 100 * yearSeconds}: "век столети", {"time", 10 * yearSeconds}: "десятилети", {percent, 1}: "процент", {"usd", 1}: "доллар", {"rub", 1}: "рубл",
})

var magnitudes = lookup(map[measure]string{
	{"", 1e3}: "thousand тыс", {"", 1e6}: "million mn mln млн", {"", 1e9}: "billion bn bln млрд", {"", 1e12}: "trillion tn trn трлн",
})

var magnitudesRu = lookup(map[measure]string{
	{"", 1e3}: "тысяч", {"", 1e6}: "миллион", {"", 1e9}: "миллиард", {"", 1e12}: "триллион",
})

func lookup(table map[measure]string) map[string]measure {
	out := map[string]measure{}

	for m, names := range table {
		for _, name := range strings.Fields(names) {
			out[name] = m
		}
	}

	return out
}

var caseEndings = strings.Fields("а у ы и е ю я ь ом ов ев ей ам ах ами ям ях")

// inflected finds a Russian word by its stem: "метров" by "метр", and not "метро".
func inflected(table map[string]measure, w string) (measure, bool) {
	if m, ok := table[w]; ok {
		return m, true
	}

	for _, ending := range caseEndings {
		if stem, ok := strings.CutSuffix(w, ending); ok {
			if m, ok := table[stem]; ok {
				return m, true
			}
		}
	}

	return measure{}, false
}

func unitOf(w string) (measure, bool) {
	if m, ok := units[w]; ok {
		return m, true
	}

	if utf8.RuneCountInString(w) < 2 {
		return measure{}, false
	}

	low := strings.ToLower(w)
	if m, ok := units[low]; ok {
		return m, true
	}

	if singular := strings.TrimSuffix(low, "s"); len(singular) > 1 && singular != low {
		if m, ok := units[singular]; ok {
			return m, true
		}
	}

	return inflected(unitsRu, low)
}

// magnitudeOf is what a word multiplies the number before it by, 0 when it does
// not.
func magnitudeOf(w, gap string, money bool) float64 {
	switch {
	// "a 5-million grant", and not "a 10-K filing".
	case gap == "-" && utf8.RuneCountInString(w) < 3:
		return 0
	case w == "M" || (w == "m" && money):
		return 1e6
	case gap != "":
	case w == "k" || w == "K" || w == "к" || w == "К":
		return 1e3
	case w == "b" || w == "B":
		return 1e9
	case w == "T":
		return 1e12
	}

	low := strings.ToLower(w)
	if m, ok := magnitudes[strings.TrimSuffix(low, "s")]; ok {
		return m.scale
	}

	// "5-миллионный".
	for stem, m := range magnitudesRu {
		if strings.HasPrefix(low, stem+"н") {
			return m.scale
		}
	}

	m, _ := inflected(magnitudesRu, low)

	return m.scale
}

var (
	currencySigns = strings.Fields("$ € ₽ £ ¥ ₹ ₴")
	currencyCodes = set("usd eur rub gbp jpy chf cny")
)

// currencyBefore reads the "$" of "$5" and the "USD" of "USD 5".
func currencyBefore(text, word string) (measure, bool) {
	text = strings.TrimRight(text, " \u00a0\u202f")

	for _, sign := range currencySigns {
		if of, ok := strings.CutSuffix(text, sign); ok {
			// "A$5" is not "$5", "US$5" is.
			country := of[len(strings.TrimRightFunc(of, func(r rune) bool { return 'A' <= r && r <= 'Z' })):]
			if country != "" && country != "US" {
				return measure{country + sign, 1}, true
			}

			return units[sign], true
		}
	}

	if !currencyCodes[word] {
		return measure{}, false
	}

	if m, ok := units[word]; ok {
		return m, true
	}

	return measure{word, 1}, true
}

// measureAt reads the unit that follows a number: "km", "km²", "sq km", "km/h",
// "per cent", "GB per second".
func measureAt(text string, at int) (m measure, end int, ok bool) {
	w, gap, end := wordAfter(text, at)
	low := strings.ToLower(w)

	power := 1

	switch {
	case low == "per":
		if cent, _, after := wordAfter(text, end); strings.EqualFold(cent, "cent") {
			return measure{percent, 1}, after, true
		}

		return measure{}, at, false
	case low == "percentage", strings.HasPrefix(low, "процентн"):
		point, _, after := wordAfter(text, end)
		if point = strings.ToLower(point); strings.HasPrefix(point, "point") || strings.HasPrefix(point, "пункт") {
			return measure{"points", 1}, after, true
		}

		return measure{}, at, false
	case low == "п" && percentagePoints.MatchString(text[end:]):
		return measure{"points", 1}, end + len(percentagePoints.FindString(text[end:])), true
	case low == "degree", low == "degrees", low == "°", strings.HasPrefix(low, "градус"):
		return degreesAt(text, end)
	case low == "nautical", strings.HasPrefix(low, "морск"):
		if mile, _, after := wordAfter(text, end); strings.HasPrefix(mile, "mile") || strings.HasPrefix(mile, "мил") {
			return measure{"length", 1852}, after, true
		}
	case low == "light", strings.HasPrefix(low, "светов"):
		if u, after, ok := measureAt(text, end); ok && u.kind == "time" {
			return measure{"length", 299792458 * u.scale}, after, true
		}
	case w == "US", strings.HasPrefix(low, "американск"):
		if of, _, after := wordAfter(text, end); strings.HasPrefix(strings.ToLower(of), "dollar") || strings.HasPrefix(strings.ToLower(of), "доллар") {
			return units["usd"], after, true
		}

		return measure{}, at, false
	// "Australian dollars".
	case w != low && !strings.HasPrefix(low, "dollar"):
		if of, _, after := wordAfter(text, end); strings.HasPrefix(strings.ToLower(of), "dollar") {
			return measure{low + " dollar", 1}, after, true
		}
	}

	switch {
	case low == "sq", low == "square", low == "кв", strings.HasPrefix(low, "квадратн"):
		power = 2
	case low == "cubic", low == "куб", strings.HasPrefix(low, "кубическ"):
		power = 3
	}

	if power > 1 {
		w, _, end = wordAfter(text, skipDot(text, end))
	}

	// "5 с" is five seconds when nothing follows for "с" to mean "with".
	if w == "с" && (end == len(text) || strings.ContainsRune(".,;:)", rune(text[end]))) {
		w = "s"
	}

	// "5 x" may be anything, "5x" is a ratio.
	if m, ok = unitOf(w); !ok || (gap == " " && (w == "x" || w == "х")) {
		return measure{}, at, false
	}

	if m.kind == "length" && power == 1 {
		power, end = powerAt(text, end)
	}

	switch power {
	case 2:
		m = measure{"area", m.scale * m.scale}
	case 3:
		m = measure{"volume", m.scale * m.scale * m.scale}
	}

	if per, after, ok := rateAt(text, skipDot(text, end)); ok {
		// Megabits come by the second, "Mb/s", megabytes as "MB/s".
		if m.kind == "bytes" && len(w) == 2 && w[1] == 'b' {
			m.kind = "bits"
		}

		m, end = measure{m.kind + "/" + per.kind, m.scale / per.scale}, after
	}

	return m, end, true
}

var (
	percentagePoints = regexp.MustCompile(`^\.\s?п\.`)
	degreeScale      = regexp.MustCompile(`(?i)^\s?(?:по\s)?(?:(fahrenheit|фаренгейт\p{L}*)|(celsius|цельси\p{L}*))`)
	degreeSide       = regexp.MustCompile(`^\s?(?:([NSEW])\b|([сюзв])\.\s?[шд]\.)`)
)

// degreesAt reads what degrees are of. With nothing said they are taken for
// whatever the other claim has.
func degreesAt(text string, at int) (measure, int, bool) {
	if m := degreeScale.FindStringSubmatch(text[at:]); m != nil {
		if m[1] != "" {
			return units["fahrenheit"], at + len(m[0]), true
		}

		return units["celsius"], at + len(m[0]), true
	}

	if m := degreeSide.FindStringSubmatch(text[at:]); m != nil {
		return measure{"° " + strings.NewReplacer("с", "N", "ю", "S", "в", "E", "з", "W").Replace(m[1]+m[2]), 1}, at + len(m[0]), true
	}

	return measure{"", 1}, at, true
}

func powerAt(text string, at int) (int, int) {
	for sign, power := range map[string]int{"²": 2, "^2": 2, "2": 2, "³": 3, "^3": 3, "3": 3} {
		if strings.HasPrefix(text[at:], sign) && !digitAt(text, at+len(sign)) {
			return power, at + len(sign)
		}
	}

	return 1, at
}

var (
	slash  = regexp.MustCompile(`^\s?\.?\s?/\s?`)
	timely = map[string]string{
		"hourly": "hour", "daily": "day", "weekly": "week", "monthly": "month", "yearly": "year", "annually": "year",
		"ежедневно": "day", "еженедельно": "week", "ежемесячно": "month", "ежегодно": "year",
	}
)

// rateAt reads what a unit or a count is for: "/h", "per hour", "в час",
// "monthly", "per user per month", "per million".
func rateAt(text string, at int) (measure, int, bool) {
	for range 2 {
		var (
			by, w string
			end   int
		)

		if s := slash.FindString(text[at:]); s != "" {
			by = "/"
			w, end = lettersAt(text, at+len(s))

			if w == "с" {
				w = "s"
			}
		} else {
			var gap string

			by, gap, end = wordAfter(text, at)
			by = strings.ToLower(by)

			if u := timely[by]; u != "" {
				return units[u], end, true
			}

			if gap != " " || (by != "per" && by != "a" && by != "an" && by != "в" && by != "на") {
				break
			}

			w, _, end = wordAfter(text, end)
		}

		m, ok := unitOf(w)

		switch {
		case ok && (by == "/" || by != "на" && m.kind == "time"):
			return m, end, true
		case (by == "per" || by == "на") && magnitudeOf(w, " ", false) > 0:
			return measure{"count", magnitudeOf(w, " ", false)}, end, true
		case by != "per" && by != "/" || w == "":
			return measure{}, at, false
		}

		at = end
	}

	return measure{}, at, false
}
