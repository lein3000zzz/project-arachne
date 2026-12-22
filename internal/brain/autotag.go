package brain

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"unicode"
)

const (
	defaultAutoTagMax  = 5
	maxPageTextRunes   = 32000
	topicNameWeight    = 10.0
	topicDescWeight    = 4.5
	topicSubWeight     = 3.5
	topicSubjectWeight = 3.0
	topicTitleWeight   = 2.0
	pageTitleWeight    = 8.0
	pageBodyWeight     = 1.5
)

// AutoTagInput carries the topic's own evidence signals and the user's
// canonical/rejected tag vocabularies for deterministic auto-tagging.
type AutoTagInput struct {
	Name              string
	Description       string
	Subtopics         []string
	Subjects          []string
	SourceTitles      []string
	ExistingCanonical []string
	Rejected          []string
	MaxTags           int
}

type weightedField struct {
	texts  []string
	weight float64
}

type candidateStats struct {
	key            string // stem or multi-word canonical key
	bestForm       string
	bestFormWeight float64
	formWeights    map[string]float64
	canonical      string
	score          float64
	firstOrder     int
	isCompound     bool
	parts          []string
	softNoise      bool
	fieldCounts    map[int]int
}

// ComputeTopicTags deterministically derives 1–MaxTags canonical tags strictly
// from the topic's own content and evidence. ExistingCanonical tags are reused
// only when they genuinely match terms present in the topic's text.
func ComputeTopicTags(input AutoTagInput) []string {
	maxTags := input.MaxTags
	if maxTags <= 0 {
		maxTags = defaultAutoTagMax
	}
	if maxTags > maxTagsPerItem {
		maxTags = maxTagsPerItem
	}

	fields := []weightedField{
		{texts: []string{input.Name}, weight: topicNameWeight},
		{texts: []string{input.Description}, weight: topicDescWeight},
		{texts: input.Subtopics, weight: topicSubWeight},
		{texts: input.Subjects, weight: topicSubjectWeight},
		{texts: input.SourceTitles, weight: topicTitleWeight},
	}

	return scoreTagCandidates(fields, input.ExistingCanonical, input.Rejected, maxTags)
}

// ComputePageTags deterministically extracts canonical tags for a fetched page
// from its title and body text, reusing existingCanonical tags only when those
// terms appear in the page's content.
func ComputePageTags(title, text string, existingCanonical []string) []string {
	body := truncateRunes(text, maxPageTextRunes)
	fields := []weightedField{
		{texts: []string{title}, weight: pageTitleWeight},
		{texts: []string{body}, weight: pageBodyWeight},
	}

	return scoreTagCandidates(fields, existingCanonical, nil, defaultAutoTagMax)
}

func scoreTagCandidates(fields []weightedField, existingCanonical, rejected []string, maxTags int) []string {
	rejectedSet := make(map[string]struct{}, len(rejected))
	for _, r := range rejected {
		if norm := NormalizeTag(r); norm != "" {
			rejectedSet[norm] = struct{}{}
		}
	}

	// Build deterministic canonical lookup tables excluding rejected tags.
	canonNorm := NormalizeTags(existingCanonical)
	canonExact := make(map[string]string, len(canonNorm))
	canonByStem := make(map[string]string, len(canonNorm))
	canonMultiExact := make(map[string]string)
	canonMultiStem := make(map[string]string)

	for _, tag := range canonNorm {
		if _, isRej := rejectedSet[tag]; isRej || isHardStopword(tag) {
			continue
		}
		canonExact[tag] = tag

		if strings.Contains(tag, "-") {
			parts := strings.Split(tag, "-")
			if len(parts) >= 2 && len(parts) <= 3 {
				canonMultiExact[tag] = tag
				stemmed := stemJoined(parts)
				if prev, ok := canonMultiStem[stemmed]; !ok || preferCanonical(tag, prev) {
					canonMultiStem[stemmed] = tag
				}
			}
			continue
		}

		stem := normalizeStem(tag)
		if stem != "" {
			if prev, ok := canonByStem[stem]; !ok || preferCanonical(tag, prev) {
				canonByStem[stem] = tag
			}
		}
	}

	candidates := make(map[string]*candidateStats)
	orderSeq := 0

	record := func(
		key, form, canonical string,
		fieldIdx int,
		fieldWeight float64,
		isCompound bool,
		parts []string,
		softNoise bool,
	) {
		if form == "" {
			return
		}
		if _, isRej := rejectedSet[form]; isRej {
			return
		}
		if canonical != "" {
			if _, isRej := rejectedSet[canonical]; isRej {
				return
			}
		}

		st := candidates[key]
		if st == nil {
			orderSeq++
			st = &candidateStats{
				key:         key,
				formWeights: make(map[string]float64),
				firstOrder:  orderSeq,
				isCompound:  isCompound,
				parts:       parts,
				softNoise:   softNoise,
				fieldCounts: make(map[int]int),
			}
			candidates[key] = st
		}

		// If any occurrence matched as non-noise (e.g. via compound), keep non-noise.
		if !softNoise {
			st.softNoise = false
		}
		if canonical != "" && (st.canonical == "" || preferCanonical(canonical, st.canonical)) {
			st.canonical = canonical
		}
		if isCompound {
			st.isCompound = true
			if len(parts) > 0 {
				st.parts = parts
			}
		}

		st.fieldCounts[fieldIdx]++
		st.formWeights[form] += fieldWeight
		if st.formWeights[form] > st.bestFormWeight ||
			(st.formWeights[form] == st.bestFormWeight && preferSurfaceForm(form, st.bestForm)) {
			st.bestForm = form
			st.bestFormWeight = st.formWeights[form]
		}
	}

	for fieldIdx, field := range fields {
		if field.weight <= 0 {
			continue
		}
		for _, text := range field.texts {
			if strings.TrimSpace(text) == "" {
				continue
			}

			for _, seg := range splitSegments(text) {
				rawTokens := extractSegmentTokens(seg)
				if len(rawTokens) == 0 {
					continue
				}

				// Expand hyphenated tokens into sub-tokens while also tracking explicit compounds.
				flat := make([]string, 0, len(rawTokens))
				for _, rt := range rawTokens {
					if strings.Contains(rt, "-") {
						sub := splitNonEmpty(rt, "-")
						if len(sub) >= 2 && len(sub) <= 3 && isValidExplicitCompound(sub) {
							comp := NormalizeTag(strings.Join(sub, "-"))
							if comp != "" {
								canon := matchMultiCanonical(comp, sub, canonMultiExact, canonMultiStem)
								key := "m:" + comp
								if canon != "" {
									key = "m:" + canon
								}
								record(key, comp, canon, fieldIdx, field.weight, true, sub, false)
							}
						}
						flat = append(flat, sub...)
					} else {
						flat = append(flat, rt)
					}
				}

				// Match adjacent bigrams & trigrams against ExistingCanonical.
				if len(canonMultiExact) > 0 || len(canonMultiStem) > 0 {
					for n := 2; n <= 3; n++ {
						if len(flat) < n {
							continue
						}
						for i := 0; i <= len(flat)-n; i++ {
							window := flat[i : i+n]
							if isHardStopword(window[0]) || isHardStopword(window[n-1]) {
								continue
							}
							joined := NormalizeTag(strings.Join(window, "-"))
							if joined == "" {
								continue
							}
							if canon := matchMultiCanonical(joined, window, canonMultiExact, canonMultiStem); canon != "" {
								record("m:"+canon, canon, canon, fieldIdx, field.weight, true, window, false)
							}
						}
					}
				}

				// Score unigrams strictly from the text's own tokens.
				for _, tok := range flat {
					norm := NormalizeTag(tok)
					if !isAcceptableUnigram(norm) {
						continue
					}
					if isHardStopword(norm) {
						continue
					}

					softNoise := isSoftNoiseWord(norm)
					stem := normalizeStem(norm)
					if stem == "" {
						stem = norm
					}

					canon := ""
					if c, ok := canonExact[norm]; ok {
						canon = c
					} else if c, ok := canonByStem[stem]; ok {
						canon = c
					}

					// If a soft-noise word is NOT an exact canonical match, keep it marked softNoise
					// so it only acts as a fallback when no stronger candidates exist.
					if canon != "" && canon == norm && !softNoise {
						softNoise = false
					}

					key := "u:" + stem
					if canon != "" {
						// Check if the resolved canonical tag itself is rejected.
						if _, isRej := rejectedSet[canon]; isRej {
							continue
						}
					}
					record(key, norm, canon, fieldIdx, field.weight, false, nil, softNoise)
				}
			}
		}
	}

	if len(candidates) == 0 {
		return []string{}
	}

	// Compute final sublinear-TF weighted scores.
	strong := make([]*candidateStats, 0, len(candidates))
	fallback := make([]*candidateStats, 0)

	for _, st := range candidates {
		tag := st.bestForm
		if st.canonical != "" {
			tag = st.canonical
		}
		tag = NormalizeTag(tag)
		if tag == "" {
			continue
		}
		if _, isRej := rejectedSet[tag]; isRej || isHardStopword(tag) {
			continue
		}

		var total float64
		for fieldIdx, count := range st.fieldCounts {
			if count <= 0 {
				continue
			}
			total += fields[fieldIdx].weight * (1.0 + math.Log(float64(count)))
		}

		if st.isCompound {
			if st.canonical != "" {
				total *= 1.35
			} else {
				total *= 1.15
			}
		} else if st.canonical != "" {
			total *= 1.2
		}

		st.score = total
		st.bestForm = tag

		if st.softNoise {
			fallback = append(fallback, st)
		} else {
			strong = append(strong, st)
		}
	}

	sortCandidates := func(list []*candidateStats) {
		slices.SortFunc(list, func(a, b *candidateStats) int {
			return cmp.Or(
				cmp.Compare(b.score, a.score),
				cmp.Compare(a.firstOrder, b.firstOrder),
				cmp.Compare(a.bestForm, b.bestForm),
			)
		})
	}

	pool := strong
	if len(pool) == 0 {
		pool = fallback
	}
	if len(pool) == 0 {
		return []string{}
	}

	sortCandidates(pool)

	out := make([]string, 0, maxTags)
	seen := make(map[string]struct{}, maxTags)
	coveredPartStems := make(map[string]struct{})

	for _, st := range pool {
		if len(out) >= maxTags {
			break
		}
		tag := st.bestForm
		if _, dup := seen[tag]; dup {
			continue
		}
		// Skip standalone unigrams already covered by a selected multi-word tag.
		if !st.isCompound {
			if _, covered := coveredPartStems[normalizeStem(tag)]; covered {
				continue
			}
		}

		seen[tag] = struct{}{}
		out = append(out, tag)

		if st.isCompound {
			for _, p := range st.parts {
				if ps := normalizeStem(NormalizeTag(p)); ps != "" {
					coveredPartStems[ps] = struct{}{}
				}
			}
			for _, p := range strings.Split(tag, "-") {
				if ps := normalizeStem(p); ps != "" {
					coveredPartStems[ps] = struct{}{}
				}
			}
		}
	}

	return out
}

func matchMultiCanonical(joined string, parts []string, exact, byStem map[string]string) string {
	if c, ok := exact[joined]; ok {
		return c
	}
	if c, ok := byStem[stemJoined(parts)]; ok {
		return c
	}
	return ""
}

func stemJoined(parts []string) string {
	stemmed := make([]string, len(parts))
	for i, p := range parts {
		norm := NormalizeTag(p)
		s := normalizeStem(norm)
		if s == "" {
			s = norm
		}
		stemmed[i] = s
	}
	return strings.Join(stemmed, "-")
}

func preferCanonical(a, b string) bool {
	ra, rb := len([]rune(a)), len([]rune(b))
	if ra != rb {
		return ra < rb
	}
	return a < b
}

func preferSurfaceForm(a, b string) bool {
	if b == "" {
		return true
	}
	ra, rb := len([]rune(a)), len([]rune(b))
	if ra != rb {
		return ra < rb
	}
	return a < b
}

func isValidExplicitCompound(parts []string) bool {
	nonStop := 0
	for _, p := range parts {
		norm := NormalizeTag(p)
		if len([]rune(norm)) < 2 || isAllDigits(norm) {
			return false
		}
		if !isHardStopword(norm) {
			nonStop++
		}
	}
	return nonStop >= 2
}

func isAcceptableUnigram(norm string) bool {
	if norm == "" {
		return false
	}
	runes := []rune(norm)
	if len(runes) < 2 {
		return false
	}
	if isAllDigits(norm) {
		return false
	}
	return true
}

func isAllDigits(s string) bool {
	hasDigit := false
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
		hasDigit = true
	}
	return hasDigit
}

func truncateRunes(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	count := 0
	for idx := range s {
		if count == limit {
			return s[:idx]
		}
		count++
	}
	return s
}

// splitSegments breaks text at clause/sentence punctuation so bigrams never
// bridge unrelated sentences or list items.
func splitSegments(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case '.', ',', ';', ':', '!', '?', '(', ')', '[', ']', '{', '}', '"', '\n', '\r', '\t', '|', '—', '–', '/':
			return true
		default:
			return false
		}
	})
}

// extractSegmentTokens extracts lowercase alphanumeric tokens, preserving
// single internal hyphens (e.g. "solid-state") for explicit compound detection.
func extractSegmentTokens(seg string) []string {
	var tokens []string
	var cur []rune

	flush := func() {
		if len(cur) == 0 {
			return
		}
		tok := strings.Trim(string(cur), "-")
		if tok != "" {
			tokens = append(tokens, tok)
		}
		cur = cur[:0]
	}

	for _, r := range strings.ToLower(seg) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			cur = append(cur, r)
		case r == '-':
			if len(cur) > 0 && cur[len(cur)-1] != '-' {
				cur = append(cur, '-')
			}
		default:
			flush()
		}
	}
	flush()

	return tokens
}

func splitNonEmpty(s, sep string) []string {
	raw := strings.Split(s, sep)
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// normalizeStem applies light, conservative stemming for English and Russian
// inflections so singular/plural and grammatical case variants reuse existing
// canonical tags without causing false collisions on short terms.
func normalizeStem(token string) string {
	if token == "" {
		return ""
	}
	runes := []rune(token)
	n := len(runes)
	if n <= 3 {
		return token
	}

	if hasCyrillic(runes) {
		return stemRussian(token, runes)
	}

	return stemEnglish(token, runes)
}

func hasCyrillic(runes []rune) bool {
	for _, r := range runes {
		if unicode.In(r, unicode.Cyrillic) {
			return true
		}
	}
	return false
}

func stemEnglish(token string, runes []rune) string {
	n := len(runes)
	if n >= 5 && strings.HasSuffix(token, "ies") {
		return string(runes[:n-3]) + "y"
	}
	if n >= 5 && strings.HasSuffix(token, "ied") {
		return string(runes[:n-3]) + "y"
	}
	for _, suf := range []string{"sses", "shes", "ches", "xes", "zes"} {
		if n >= len(suf)+2 && strings.HasSuffix(token, suf) {
			return string(runes[:n-2])
		}
	}
	if n >= 4 && strings.HasSuffix(token, "s") &&
		!strings.HasSuffix(token, "ss") &&
		!strings.HasSuffix(token, "us") &&
		!strings.HasSuffix(token, "is") {
		return string(runes[:n-1])
	}
	return token
}

var russianSuffixes = []string{
	"иями", "ями", "ами",
	"ого", "его", "ому", "ему", "ыми", "ими",
	"ией", "ием", "иях", "иям",
	"ать", "ять", "ить", "еть",
	"ость", "ний", "ния", "ние",
	"ов", "ев", "ей", "ам", "ям", "ах", "ях", "ом", "ем", "ых", "их",
	"ой", "ий", "ый", "ая", "яя", "ое", "ее", "ые", "ие",
	"ую", "юю", "ию", "ия", "ии", "ея", "еи",
	"а", "я", "о", "е", "у", "ю", "ы", "и", "ь",
}

func stemRussian(token string, runes []rune) string {
	n := len(runes)
	for _, suf := range russianSuffixes {
		sufLen := len([]rune(suf))
		minStem := 4
		if sufLen == 1 {
			minStem = 3
		}
		if n-sufLen >= minStem && strings.HasSuffix(token, suf) {
			return string(runes[:n-sufLen])
		}
	}
	return token
}

func isHardStopword(w string) bool {
	if _, ok := enStopwords[w]; ok {
		return true
	}
	_, ok := ruStopwords[w]
	return ok
}

func isSoftNoiseWord(w string) bool {
	if _, ok := enNoiseWords[w]; ok {
		return true
	}
	_, ok := ruNoiseWords[w]
	return ok
}

var enStopwords = map[string]struct{}{
	"a": {}, "an": {}, "the": {}, "and": {}, "or": {}, "but": {}, "nor": {},
	"in": {}, "on": {}, "at": {}, "to": {}, "for": {}, "of": {}, "with": {},
	"by": {}, "from": {}, "as": {}, "into": {}, "through": {}, "during": {},
	"before": {}, "after": {}, "above": {}, "below": {}, "between": {}, "under": {},
	"over": {}, "out": {}, "up": {}, "down": {}, "off": {}, "against": {}, "about": {},
	"is": {}, "are": {}, "was": {}, "were": {}, "be": {}, "been": {}, "being": {},
	"have": {}, "has": {}, "had": {}, "having": {}, "do": {}, "does": {}, "did": {},
	"will": {}, "would": {}, "shall": {}, "should": {}, "can": {}, "could": {},
	"may": {}, "might": {}, "must": {},
	"not": {}, "no": {}, "so": {}, "yet": {}, "if": {}, "then": {}, "else": {},
	"than": {}, "too": {}, "very": {}, "just": {}, "also": {}, "only": {}, "own": {},
	"same": {}, "such": {}, "more": {}, "most": {}, "other": {}, "some": {}, "any": {},
	"all": {}, "both": {}, "each": {}, "few": {}, "many": {}, "much": {}, "every": {},
	"when": {}, "where": {}, "why": {}, "how": {}, "what": {}, "which": {}, "who": {},
	"whom": {}, "whose": {}, "that": {}, "this": {}, "these": {}, "those": {},
	"it": {}, "its": {}, "they": {}, "them": {}, "their": {}, "theirs": {},
	"we": {}, "us": {}, "our": {}, "ours": {}, "you": {}, "your": {}, "yours": {},
	"he": {}, "him": {}, "his": {}, "she": {}, "her": {}, "hers": {}, "me": {}, "my": {},
	"here": {}, "there": {}, "now": {}, "again": {}, "further": {}, "once": {},
	"while": {}, "until": {}, "because": {}, "although": {}, "though": {}, "since": {},
	"whether": {}, "without": {}, "within": {}, "across": {}, "along": {}, "around": {},
	"among": {}, "toward": {}, "towards": {}, "upon": {}, "per": {}, "via": {}, "vs": {},
	"versus": {}, "etc": {}, "eg": {}, "ie": {},
	"one": {}, "two": {}, "three": {}, "four": {}, "five": {},
	"don": {}, "doesn": {}, "didn": {}, "won": {}, "isn": {}, "aren": {}, "wasn": {},
	"weren": {}, "hasn": {}, "haven": {}, "hadn": {}, "shouldn": {}, "wouldn": {},
	"couldn": {}, "ll": {}, "ve": {}, "re": {},
	"http": {}, "https": {}, "www": {}, "com": {}, "org": {}, "net": {}, "html": {}, "pdf": {},
	"null": {}, "undefined": {}, "nil": {}, "nan": {}, "true": {}, "false": {}, "none": {}, "void": {},
}

var ruStopwords = map[string]struct{}{
	"и": {}, "в": {}, "во": {}, "не": {}, "что": {}, "он": {}, "на": {}, "я": {},
	"с": {}, "со": {}, "как": {}, "а": {}, "то": {}, "все": {}, "всё": {}, "она": {},
	"так": {}, "его": {}, "но": {}, "да": {}, "ты": {}, "к": {}, "у": {}, "же": {},
	"вы": {}, "за": {}, "бы": {}, "по": {}, "только": {}, "ее": {}, "её": {}, "мне": {},
	"было": {}, "вот": {}, "от": {}, "меня": {}, "еще": {}, "ещё": {}, "нет": {},
	"о": {}, "об": {}, "из": {}, "ему": {}, "теперь": {}, "когда": {}, "даже": {},
	"ну": {}, "вдруг": {}, "ли": {}, "если": {}, "уже": {}, "или": {}, "ни": {},
	"быть": {}, "был": {}, "была": {}, "были": {}, "него": {}, "до": {}, "вас": {},
	"нибудь": {}, "опять": {}, "уж": {}, "вам": {}, "ведь": {}, "там": {}, "потом": {},
	"себя": {}, "ничего": {}, "ей": {}, "может": {}, "они": {}, "тут": {}, "где": {},
	"есть": {}, "надо": {}, "ней": {}, "для": {}, "мы": {}, "тебя": {}, "их": {},
	"чем": {}, "сам": {}, "чтоб": {}, "чтобы": {}, "без": {}, "будто": {}, "чего": {},
	"раз": {}, "тоже": {}, "себе": {}, "под": {}, "будет": {}, "ж": {}, "тогда": {},
	"кто": {}, "этот": {}, "эта": {}, "это": {}, "эти": {}, "того": {}, "потому": {},
	"этого": {}, "какой": {}, "какая": {}, "какие": {}, "совсем": {}, "ним": {},
	"здесь": {}, "этом": {}, "один": {}, "почти": {}, "мой": {}, "тем": {}, "нее": {},
	"неё": {}, "сейчас": {}, "куда": {}, "зачем": {}, "всех": {}, "никогда": {},
	"можно": {}, "при": {}, "наконец": {}, "два": {}, "три": {}, "другой": {},
	"хоть": {}, "после": {}, "над": {}, "больше": {}, "тот": {}, "через": {}, "нас": {},
	"про": {}, "всего": {}, "них": {}, "много": {}, "разве": {}, "эту": {}, "моя": {},
	"впрочем": {}, "хорошо": {}, "свою": {}, "этой": {}, "перед": {}, "иногда": {},
	"лучше": {}, "чуть": {}, "том": {}, "нельзя": {}, "такой": {}, "им": {}, "более": {},
	"всегда": {}, "конечно": {}, "всю": {}, "между": {}, "также": {}, "либо": {},
	"именно": {}, "очень": {}, "которые": {}, "который": {}, "которая": {}, "которое": {},
	"свой": {}, "свои": {}, "своих": {}, "наш": {}, "наши": {}, "ваш": {}, "ваши": {},
	"поэтому": {}, "однако": {}, "просто": {}, "причем": {}, "причём": {}, "человек": {},
}

var enNoiseWords = map[string]struct{}{
	"performance": {}, "study": {}, "studies": {}, "overview": {},
	"introduction": {}, "intro": {}, "guide": {}, "guides": {},
	"analysis": {}, "analyses": {}, "comparison": {}, "compare": {}, "comparing": {},
	"using": {}, "used": {}, "use": {}, "based": {}, "approach": {}, "approaches": {},
	"system": {}, "systems": {}, "method": {}, "methods": {}, "methodology": {},
	"review": {}, "reviews": {}, "survey": {}, "surveys": {},
	"paper": {}, "papers": {}, "article": {}, "articles": {},
	"research": {}, "report": {}, "reports": {}, "note": {}, "notes": {},
	"summary": {}, "basics": {}, "fundamentals": {}, "tutorial": {}, "tutorials": {},
	"handbook": {}, "manual": {}, "reference": {}, "documentation": {}, "docs": {},
	"example": {}, "examples": {}, "practice": {}, "practices": {},
	"best": {}, "modern": {}, "advanced": {}, "general": {}, "comprehensive": {},
	"complete": {}, "practical": {}, "deep": {}, "dive": {}, "understanding": {},
	"exploring": {}, "getting": {}, "started": {}, "part": {}, "chapter": {}, "section": {},
	"issue": {}, "issues": {}, "problem": {}, "problems": {}, "solution": {}, "solutions": {},
	"design": {}, "model": {}, "models": {}, "framework": {}, "frameworks": {},
	"tool": {}, "tools": {}, "technique": {}, "techniques": {},
	"evaluation": {}, "benchmark": {}, "benchmarks": {}, "experiment": {}, "experiments": {},
	"result": {}, "results": {}, "discussion": {}, "conclusion": {},
	"data": {}, "information": {}, "work": {}, "works": {}, "project": {}, "projects": {},
	"topic": {}, "topics": {}, "question": {}, "questions": {}, "answer": {}, "answers": {},
	"new": {}, "make": {}, "making": {}, "build": {}, "building": {}, "working": {},
	"first": {}, "second": {}, "third": {}, "high": {}, "low": {}, "large": {}, "small": {},
	"fast": {}, "good": {}, "better": {}, "great": {}, "key": {}, "main": {}, "core": {},
	"real": {}, "world": {}, "case": {}, "cases": {}, "state": {}, "art": {},
	"way": {}, "ways": {}, "time": {}, "year": {}, "years": {}, "day": {}, "days": {},
	"people": {}, "user": {}, "users": {}, "thing": {}, "things": {},
}

var ruNoiseWords = map[string]struct{}{
	"обзор": {}, "введение": {}, "исследование": {}, "исследования": {},
	"анализ": {}, "сравнение": {}, "руководство": {}, "подход": {}, "подходы": {},
	"метод": {}, "методы": {}, "методология": {}, "основы": {},
	"использование": {}, "применение": {}, "статья": {}, "статьи": {},
	"работа": {}, "работы": {}, "материалы": {}, "результат": {}, "результаты": {},
	"изучение": {}, "вопрос": {}, "вопросы": {}, "проблема": {}, "проблемы": {},
	"система": {}, "системы": {}, "систем": {}, "производительность": {},
	"пример": {}, "примеры": {}, "практика": {}, "теория": {}, "общий": {},
	"новый": {}, "новые": {}, "современный": {}, "современные": {},
	"данные": {}, "информация": {}, "проект": {}, "тема": {}, "темы": {},
}
