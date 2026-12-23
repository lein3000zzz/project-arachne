package topicagent

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// pickCounterClaim is the claim to stress-test. One the instruction states is
// tested as stated; one it points at among the topic's own is found there; and
// when it only asks for the check, the topic's own that most needs it stands in.
func pickCounterClaim(instruction string, snap TopicSnapshot) string {
	instruction = strings.TrimSpace(instruction)
	live := filterLiveFacts(snap.Facts)

	in := reading{title: topicTitle(snap)}
	if claim := in.stated(instruction); claim != "" {
		return fullClaim(claim, live)
	}

	if instruction != "" {
		about, own := in.ownClaims(instruction)
		switch {
		case len(live) == 0:
			return instruction
		case own && len(about) > 0:
			if claim := claimAbout(about, instruction, live); claim != "" {
				return claim
			}
			return instruction
		case !own && !in.onlyAsks(instruction):
			return instruction
		}
	}

	for _, f := range live {
		if len(f.Contested) > 0 {
			return f.Claim
		}
	}
	for _, f := range live {
		if f.Agree <= 1 {
			return f.Claim
		}
	}
	if len(live) > 0 {
		return live[0].Claim
	}
	return ""
}

func wordSet(list string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(list) {
		m[w] = true
	}
	return m
}

var (
	// How a request opens; a sentence that opens otherwise states something.
	requestWords = wordSet(`
		please can could would will what which are is give show list run do start perform conduct find search look surface check verify test
		stress resolve investigate research compare challenge contradict disprove refute debunk dispute counter
		пожалуйста можешь можно какие какой есть дай покажи попробуй найди найти поищи проверь проверьте проверить проверим проверяй
		проведи сделай запусти исследуй сравни оспорь оспорить опровергни опровергните опровергнуть поставь`)

	claimNouns = wordSet(`
		claim claims finding findings conclusion conclusions statement statements fact facts
		утверждение утверждения утверждений утверждениям утверждениях вывод вывода выводу выводы выводов выводам выводами выводах
		тезис тезиса тезисы тезисов тезисам факт факты фактов`)

	// Whose claims, or which of them.
	ownWords  = regexp.MustCompile(`^(?:our|ours|my|наш\pL*|мои|моих|моим|мой|моего)$`)
	rankWords = wordSet(`
		main key core central important major top first second third last weakest weak strongest strong contested disputed controversial
		single each every all these
		главный главного главному главные ключевые ключевых ключевой основной основные самый самое самые слабый слабое слабые
		спорный спорное спорные первый первое второй все всех эти этих этот`)

	// The rest of what asks for a check, limits where to look, or only holds a
	// sentence together. None of it tells what the claim is.
	askingWords = wordSet(`
		a an the this that those whether if its any some most one more and or but against on of for to in into about around regarding from
		with by using only use focus also then as at you me we us there here it they anyone someone who be been was were does did has have
		holds hold held up stand stands true correct right valid accurate really actually starting side comparing supporting
		contradicts contradicting contradictory contradiction contradictions challenges challenging disagree disagrees disputes disputing
		refutes refuting argue argues adversarial counterevidence counterargument counterarguments counterexample counterexamples
		corroboration independent source sources conflict conflicts evidence argument arguments objections criticism critics study studies
		paper papers article articles trial trials literature work works meta analysis analyses peer reviewed new newest recent latest best
		good edge case cases failure modes topic idea assertion hypothesis thesis notion belief assumption assumptions view theory
		что ли правда верно верны верен против к по на в во о об и или для с со из у не так как то том ещё еще мне нам этого эту этой
		которые который которая которых проверка проверку контраргумент контраргументы контраргументов контрдоводы контрпримеры контр
		аргументы доводы возражения опровержения опровержение противоречия противоречат противоречит противоречащие опровергают
		оспаривают конфликты критику критика критики стресс тест идею гипотезу мнение миф слабые места слабых сомнение под теме тема
		темы источник источники источников исследования исследований статьи статей работы публикации свежие свежих новые новых последние
		используй только рецензируемые`)

	// What a stated claim comes right after: "the claim that …", "disprove that …".
	introducers = wordSet(`
		claim statement idea assertion hypothesis thesis notion belief assumption view theory argument conclusion finding fact
		challenge disprove refute debunk dispute check verify test
		утверждение утверждения тезис идею гипотезу мнение миф вывод том ли правда верно
		опровергни опровергните опровергнуть оспорь оспорить проверь проверьте проверить`)

	clauseStart = regexp.MustCompile(`(?i)(?:^|[^\pL])(that|whether|if|что),?\s+`)
	// "Проверь, что говорят критики": what, not that.
	askedWhat  = regexp.MustCompile(`(?i)^(?:не так|говор|пиш|дума|счита|извест|ещё|еще|можно|нового)`)
	quotedText = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|“[^”]*”|«[^»]*»`)
	// Before a title of a work, and before what narrows a quoted claim.
	beforeTitle = regexp.MustCompile(`(?i)(?:^|[^\pL])(?:in|from|of|by|в|из)\s*$`)
	narrows     = regexp.MustCompile(`(?i)^\s+(?:for|in|among|during|when|under|для|в|у|при|среди)\s[^"“«]*$`)
	links       = regexp.MustCompile(`https?://\S+`)
	claimNumber = regexp.MustCompile(`(?i)(claim|fact|finding|вывод|факт|тезис|утверждение)\s*(?:#|№|no\.?\s*)?\s*\d+`)
	year        = regexp.MustCompile(`^(?:19|20)\d\d$`)
	clauseEnd   = regexp.MustCompile(`[.;:,!?]`)
)

// A quoted phrase shorter than this is a term, not the claim.
const minQuotedClaimWords = 2

// reading is an instruction read in a topic.
type reading struct{ title string }

// content is the words of a text that tell what it is about. The topic's name
// does not when it only says where to look: "search on Coffee", "in Coffee".
func (r reading) content(text string) []string {
	text = links.ReplaceAllString(text, " ")
	if r.title != "" {
		where := regexp.MustCompile(`(?i)(^|[^\pL])(?:on|about|for|in|of|around|regarding|по|о|об|про|для|в|на)\s+\[*` + regexp.QuoteMeta(r.title) + `\]*([^\pL\pN]|$)`)
		text = where.ReplaceAllString(text, "$1 $2")
	}

	return slices.DeleteFunc(wordsOf(text), func(w string) bool {
		return askingWords[w] || requestWords[w] || rankWords[w] || claimNouns[w] || ownWords.MatchString(w) || year.MatchString(w)
	})
}

// onlyAsks says whether a text asks for the check, or names the topic, and
// states nothing.
func (r reading) onlyAsks(text string) bool {
	about := r.content(text)
	if len(about) == 0 {
		return true
	}

	return len(about) < 3 && slices.Equal(about, r.content(r.title)) && (requests(text) || slices.Equal(wordsOf(text), wordsOf(r.title)))
}

// stated is the claim an instruction puts in words, without the asking around
// it, or "" when nothing sets the two apart.
func (r reading) stated(instruction string) string {
	for _, at := range quotedText.FindAllStringIndex(instruction, -1) {
		before, quote, after := instruction[:at[0]], instruction[at[0]:at[1]], instruction[at[1]:]
		if len(r.content(before)) > 0 || beforeTitle.MatchString(before) {
			continue
		}

		text, err := strconv.Unquote(quote)
		if err != nil {
			text = strings.Trim(quote, `"“”«»`)
		}
		if text = strings.TrimSpace(text); len(strings.Fields(text)) < minQuotedClaimWords {
			continue
		}

		if len(r.content(after)) == 0 {
			return text
		}
		if narrows.MatchString(after) {
			return text + strings.TrimRight(after, " .!?")
		}
	}

	if at := clauseStart.FindStringSubmatchIndex(instruction); at != nil {
		before, clause := instruction[:at[2]], strings.TrimSpace(instruction[at[1]:])
		asked := wordsOf(before)
		if len(asked) > 0 && introducers[asked[len(asked)-1]] && len(r.content(before)) == 0 && len(r.content(clause)) > 0 && !askedWhat.MatchString(clause) {
			return clause
		}
	}

	if before, after, ok := strings.Cut(instruction, ": "); ok && requests(before) && len(r.content(before)) == 0 && len(r.content(after)) > 0 {
		if _, own := r.ownClaims(before); !own {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

func requests(text string) bool {
	words := wordsOf(text)
	return len(words) > 0 && requestWords[words[0]]
}

// ownClaims says whether an instruction points at claims the topic holds - "our
// speed claims", "the main claim", "claim #2", "выводы о скорости" - and what
// they are about, if it says.
func (r reading) ownClaims(instruction string) (about []string, own bool) {
	if !requests(instruction) {
		return nil, false
	}
	if claimNumber.MatchString(instruction) {
		return nil, true
	}

	title := wordsOf(r.title)
	for _, part := range clauseEnd.Split(instruction, -1) {
		words := wordsOf(part)
		for i, w := range words {
			if !claimNouns[w] {
				continue
			}

			rest := words[i+1:]
			if len(rest) > 0 && (rest[0] == "that" || rest[0] == "что") {
				continue
			}

			// Back to whose they are, over what they are about.
			from, whose := i, false
			for from > 0 && i-from < 4 && !requestWords[words[from-1]] && words[from-1] != "against" {
				from--
				if whose = ownWords.MatchString(words[from]); whose || words[from] == "the" {
					break
				}
			}

			named := strings.Join(words[from:i], " ")
			after := r.content(strings.Join(rest, " "))
			subject := slices.DeleteFunc(append(r.content(named), after...), func(w string) bool { return slices.Contains(title, w) })

			switch {
			case whose:
				return slices.DeleteFunc(r.content(named), func(w string) bool { return slices.Contains(title, w) }), true
			case len(after) == 0, len(rest) > 0 && slices.Contains([]string{"about", "on", "regarding", "о", "об", "про", "по"}, rest[0]):
				return subject, true
			}
		}
	}
	return nil, false
}

// claimAbout is the topic's claim on the whole subject, or "". One on a part of
// it is another claim, unless the topic has no other for "our claims" to mean.
func claimAbout(about []string, instruction string, facts []FactSnapshot) string {
	possessive := slices.ContainsFunc(wordsOf(instruction), ownWords.MatchString)

	for _, f := range facts {
		in := wordsOf(f.Claim + " " + f.About)
		n := 0
		for _, w := range about {
			if slices.ContainsFunc(in, func(x string) bool { return sameStem(w, x) }) {
				n++
			}
		}
		if n == len(about) || len(facts) == 1 && 2*n >= len(about) && possessive {
			return f.Claim
		}
	}
	return ""
}

// fullClaim undoes the cut a prompt makes in a long claim.
func fullClaim(quoted string, facts []FactSnapshot) string {
	head, cut := strings.CutSuffix(quoted, "...")
	if !cut {
		return quoted
	}
	for _, f := range facts {
		if strings.HasPrefix(strings.Join(strings.Fields(f.Claim), " "), strings.TrimSpace(head)) {
			return f.Claim
		}
	}
	return quoted
}

func wordsOf(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// sameStem takes words that differ in a short ending for one word: "parser" and
// "parsing", not "heart" and "heartburn". Short words must be the same.
func sameStem(a, b string) bool {
	ra, rb := []rune(a), []rune(b)
	shorter, common := min(len(ra), len(rb)), 0
	for common < shorter && ra[common] == rb[common] {
		common++
	}
	return a == b || shorter > 4 && 3*common >= 2*shorter && max(len(ra), len(rb))-common <= 3
}
