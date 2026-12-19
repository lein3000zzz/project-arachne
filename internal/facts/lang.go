package facts

import (
	"strings"
	"unicode"
)

const minLangLetters = 4

func detectLang(text string) string {
	var letters, cyrillic, latin, cjk int

	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}

		letters++

		switch {
		case unicode.In(r, unicode.Cyrillic):
			cyrillic++
		case unicode.In(r, unicode.Latin):
			latin++
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul):
			cjk++
		}
	}

	if letters < minLangLetters {
		return ""
	}

	// Technical Russian or CJK prose often mixes in many Latin identifiers.
	if cyrillic*10 >= letters*3 && cyrillic >= cjk {
		return "ru"
	}

	if cjk*10 >= letters*3 {
		return "cjk"
	}

	if latin*2 >= letters {
		return "en"
	}

	return ""
}

func factLang(f LabFact) string {
	if s := strings.TrimSpace(f.Quote); s != "" {
		return detectLang(s)
	}

	return detectLang(f.Claim)
}
