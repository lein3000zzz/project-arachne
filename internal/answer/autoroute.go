package answer

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
	"web-crawler/internal/llm"
)

const (
	scopeThreadRewrite  = "thread_rewrite"
	maxPriorTurns       = 3
	maxPriorAnswerRunes = 280
	maxPriorQuestRunes  = 200
	rewriteMaxTokens    = 80
	maxRewrittenRunes   = 300
	maxSuggestedTags    = 3
	maxSuggestedTagLen  = 40
)

// PriorTurn carries one earlier question-answer exchange in a research thread
// for follow-up coreference resolution.
type PriorTurn struct {
	Question string
	Answer   string
}

const threadRewriteSystemPrompt = `You rewrite a follow-up research question into one concise, standalone search query using the conversation history.

- Resolve pronouns, ellipses, and implicit references to the concrete entities and topics from prior turns.
- Preserve the original intent and language of the follow-up question.
- Reply with ONLY the single standalone query text. No quotes, no labels, no explanation.`

var compareAspectWords = map[string]bool{
	"performance": true, "speed": true, "memory": true, "cost": true, "pricing": true,
	"pros": true, "cons": true, "tradeoff": true, "tradeoffs": true, "safety": true,
	"scalability": true, "latency": true, "throughput": true, "reliability": true,
	"accuracy": true, "efficiency": true, "security": true, "benchmark": true,
	"benchmarks": true, "feature": true, "features": true, "architecture": true,
	"syntax": true, "ergonomics": true, "difference": true, "differences": true,
	"advantage": true, "advantages": true, "disadvantage": true, "disadvantages": true,
	"benefit": true, "benefits": true, "drawback": true, "drawbacks": true,
	"limitation": true, "limitations": true, "ecosystem": true, "concurrency": true,
	"quality": true, "design": true, "use": true, "cases": true,
	"производительность": true, "скорость": true, "память": true, "стоимость": true,
	"плюсы": true, "минусы": true, "отличия": true, "разница": true,
	"преимущества": true, "недостатки": true, "архитектура": true,
	"бенчмарки": true, "безопасность": true, "масштабируемость": true,
	"экосистема": true, "качество": true, "эффективность": true,
}

var clauseConnectorWords = map[string]bool{
	"and": true, "also": true, "plus": true, "while": true, "whereas": true,
	"furthermore": true, "moreover": true, "however": true, "both": true,
	"vs": true, "versus": true, "but": true,
	"и": true, "а": true, "но": true, "плюс": true, "однако": true,
	"также": true, "против": true, "или": true,
}

var clauseConnectorPhrases = []string{
	"as well as", "in addition", "on the other hand",
	"а также", "при этом", "тогда как", "кроме того",
}

// Words that may stand for something named elsewhere.
var anaphoraWords = wordSet(`
	it its they them their theirs this that those these he him his she her hers both same above previous earlier
	он она оно они его её ее их ему ей им ими него неё нее нём нем ней ним них ними
	это этого этому этом этой эту эти этих этим этими этот эта то того тому том тот той та те тех теми оба обе обоих обеих`)

var (
	demonstratives = wordSet(`this that these those это этого этому этом этой эту эти этих этим этими этот эта`)
	distal         = wordSet(`то того тому том тот той та те тех теми`)
	possessives    = wordSet(`its their theirs his hers`)
	comparatives   = wordSet(`same above previous earlier`)
	// "This year" points at the calendar.
	timeWords = wordSet(`
		year years month months week weeks day days decade decades century morning night weekend season
		summer winter spring autumn quarter moment
		год года году месяц месяца месяце неделя неделе неделю день дня дни век веке раз момент момента квартал квартале`)
	// "Those who", "то, что": what they stand for comes next.
	openers = wordSet(`who whose which that with что чтобы кто как где когда который которая которое которые есть`)
	// What a clause with "that" hangs on: "guarantee that", "true that".
	clauseTakers = wordSet(`
		guarantee guarantees know knows say says said show shows shown prove proves proven mean means ensure ensures
		claim claims suggest suggests think thinks believe believes find found argue argues assume assumes imply implies
		indicate indicates report reports confirm confirms fact evidence idea hypothesis theory proof true possible
		likely clear sure certain it so such`)
	// "Is it safe to take X", "why is it so hard to cure X": it stands for the
	// rest of the sentence.
	expletives = wordSet(`
		possible impossible true safe legal illegal necessary important likely hard easy difficult dangerous common
		normal good bad better best ok okay required recommended healthy ethical feasible
		take takes cost costs make makes matter mean hurt that`)
	weatherWords = wordSet(`dark cold colder hot hotter warm warmer rain raining snow snowing windy`)
	degreeWords  = wordSet(`so too very more less much really still`)

	prepositions = wordSet(`
		in on at for with under over without during by from to of as via through per about than against up out off down
		в во на для при с со без под над через из от до по у к ко о об про`)
	questionWords = wordSet(`what which whom whose чём чем чего кого ком какой какая какое какие каком какую каких`)
	clauseWords   = wordSet(`
		and but or if when while because since although though after before whereas then
		и а но или если когда пока потому поскольку хотя затем`)
	persons = wordSet(`i you we my our я ты вы мы мне нам мой моя моё мое мои наш наша наше наши`)
	// "Compared to Kafka", "согласно Google": named beside the subject, not as it.
	asides = wordSet(`compared unlike besides except apart according кроме помимо согласно судя`)
	// "Safe to take daily", "take to see results": no object of the verb.
	notObjects = wordSet(`every each daily long again raw effect results while`)
	// "Why is the second one better", "why use X then": of a list, or a choice, before.
	listed     = wordSet(`second third второй вторая второе вторые третий третья третье последний последняя первый первая первое тогда`)
	bareDegree = wordSet(`faster slower better worse cheaper быстрее медленнее лучше хуже дешевле`)
	whyWords   = wordSet(`why почему зачем`)
	stubs      = wordSet(`isn doesn didn wasn weren aren don won hasn haven hadn couldn shouldn wouldn many much`)
	// Said about the last answer, before the question.
	ackWords = wordSet(`
		ok okay thanks thank great cool nice interesting right understood sure hmm
		ок хорошо спасибо понятно понял поняла ясно ладно интересно отлично`)
)

var followUpPhrases = []string{
	"what about", "how about", "more details", "tell me more", "expand on", "elaborate", "dig deeper", "go deeper",
	"explain more", "explain further", "what else", "the former", "the latter",
	"как насчёт", "как насчет", "что насчёт", "что насчет", "что ещё", "что еще", "подробнее",
}

// Ask about what was listed before, unless the question says of what.
var pickPhrases = []string{"which one", "any caveats", "any downsides"}

var leadingFollowUpWords = map[string]bool{
	"and": true, "or": true, "but": true, "so": true, "also": true, "plus": true,
	"и": true, "а": true, "но": true, "или": true, "плюс": true, "также": true,
}

var tagSkipWords = map[string]bool{
	"compare": true, "comparison": true, "versus": true, "vs": true,
	"difference": true, "differences": true, "differ": true, "differs": true,
	"pros": true, "cons": true, "advantages": true, "disadvantages": true,
	"elaborate": true, "details": true, "detail": true, "summary": true,
	"сравни": true, "сравнить": true, "сравнение": true,
	"отличается": true, "отличаются": true, "отличия": true, "разница": true,
	"плюсы": true, "минусы": true, "подробнее": true, "пример": true, "примеры": true,
}

// ShouldDecompose deterministically decides whether a question is multi-part,
// comparative, or multi-question enough to warrant multi-hop decomposition.
// Simple single-fact queries return false so they take zero extra LLM calls.
func ShouldDecompose(question string) bool {
	q := strings.TrimSpace(question)
	if q == "" {
		return false
	}

	if strings.Count(q, "?") >= 2 {
		return true
	}

	lower := strings.ToLower(q)
	toks := words(lower)
	if len(toks) < 3 {
		return false
	}

	if hasComparisonStructure(lower, toks) {
		return true
	}

	if len(toks) >= 12 && countDistinctConnectors(lower, toks) >= 2 {
		return true
	}

	return false
}

func hasComparisonStructure(lower string, toks []string) bool {
	hasWord := func(w string) bool { return slices.Contains(toks, w) }

	if hasWord("compare") && (hasWord("and") || hasWord("with") || hasWord("to") || hasWord("vs") || hasWord("versus")) {
		return true
	}

	if hasWord("vs") || hasWord("versus") {
		if hasWord("compare") || hasWord("contrast") {
			return true
		}
		for _, t := range toks {
			if compareAspectWords[t] {
				return true
			}
		}
	}

	if (strings.Contains(lower, "differ from") ||
		strings.Contains(lower, "difference between") ||
		strings.Contains(lower, "differences between") ||
		strings.Contains(lower, "distinguish between")) ||
		(hasWord("how") && hasWord("differ") && hasWord("and")) {
		return true
	}

	if strings.Contains(lower, "pros and cons") {
		rest := lower[strings.Index(lower, "pros and cons")+len("pros and cons"):]
		restToks := words(rest)
		if slices.Contains(restToks, "and") || slices.Contains(restToks, "vs") || slices.Contains(restToks, "versus") {
			return true
		}
	}

	// Russian comparative patterns.
	if (hasWord("сравни") || hasWord("сравнить") || hasWord("сравнение")) &&
		(hasWord("и") || hasWord("с") || hasWord("со") || hasWord("vs") || hasWord("против")) {
		return true
	}

	if (strings.Contains(lower, "чем отличается") || strings.Contains(lower, "чем отличаются")) && hasWord("от") {
		return true
	}

	if (strings.Contains(lower, "разница между") || strings.Contains(lower, "отличия между")) && hasWord("и") {
		return true
	}

	if strings.Contains(lower, "плюсы и минусы") {
		rest := lower[strings.Index(lower, "плюсы и минусы")+len("плюсы и минусы"):]
		restToks := words(rest)
		if slices.Contains(restToks, "и") || slices.Contains(restToks, "vs") || slices.Contains(restToks, "против") {
			return true
		}
	}

	return false
}

func countDistinctConnectors(lower string, toks []string) int {
	seen := make(map[string]bool)

	if strings.Contains(lower, ";") {
		seen[";"] = true
	}

	for _, phrase := range clauseConnectorPhrases {
		if containsPhrase(lower, phrase) {
			seen[phrase] = true
		}
	}

	for _, t := range toks {
		if clauseConnectorWords[t] {
			seen[t] = true
		}
	}

	return len(seen)
}

// NeedsContextualization reports whether a follow-up question appears to depend
// on prior turns rather than standing on its own: it opens as a continuation, is
// too short to say what it is about, or has a word standing for something it
// does not name. "Why" and "this" alone prove nothing. A needless rewrite costs
// a call and a missed one costs the subject, so doubt counts as dependence.
func NeedsContextualization(question string) bool {
	clauses := askedClauses(stripTagTokens(question))
	if len(clauses) == 0 {
		return false
	}

	var all []askedWord
	for _, c := range clauses {
		all = append(all, c.words...)
	}

	lower := strings.ToLower(question)
	inPhrase := func(p string) bool { return containsPhrase(lower, p) }

	switch {
	// "Benchmarks?", "Memory usage?" go on about the thread's subject.
	case len(all) <= 2, leadingFollowUpWords[all[0].text], slices.ContainsFunc(followUpPhrases, inPhrase):
		return true
	case whyWords[all[0].text] && asksWhyOfBefore(all):
		return true
	}

	explained := func(i int) bool { return clauses[i].colon && i+1 < len(clauses) && saysWhat(clauses[i+1].words, 1) }

	if slices.ContainsFunc(pickPhrases, inPhrase) {
		downsidesOf := !inPhrase("which one") && slices.ContainsFunc(all, func(w askedWord) bool { return w.name })
		if !downsidesOf && !explained(0) {
			return true
		}
	}

	for i, clause := range clauses {
		if i > 0 && clauses[i-1].namesSubject() {
			return false
		}

		var following string
		if i+1 < len(clauses) {
			following = clauses[i+1].words[0].text
		}

		for j := range clause.words {
			if !explained(i) && refersBack(clause.words, j, i > 0, following) {
				return true
			}
		}
	}

	return false
}

// asksWhyOfBefore: "why so slow", "why is the second option better", "why is
// Redis faster", "why not use Redis instead".
func asksWhyOfBefore(all []askedWord) bool {
	if len(all) <= 3 && !saysWhat(all, 2) || bareDegree[all[len(all)-1].text] {
		return true
	}

	for i, w := range all {
		if listed[w.text] && !w.name || w.text == "instead" && (i+1 == len(all) || all[i+1].text != "of") {
			return true
		}
	}

	return false
}

// askedWord is a word of a question. A name is a proper one, an acronym or a
// version; code is quoted as written, and stands for nothing but itself.
type askedWord struct {
	text       string
	name, code bool
}

type askedClause struct {
	words []askedWord
	// A colon or a dash follows: the next clause says what this one is about.
	colon bool
}

// askedClauses cuts a question into clauses, what was said about the last
// answer left out.
func askedClauses(question string) []askedClause {
	var (
		out     []askedClause
		current askedClause
		first   = true
		// A sentence opens with a capital, name or not.
		opening = true
		russian = scriptOf(question) == "cyrillic"
		shouted = strings.ToUpper(question) == question
	)

	cut := func(colon bool) {
		if len(current.words) > 0 {
			current.colon = colon
			out = append(out, current)
			current = askedClause{}
		}
	}

	for _, field := range strings.Fields(question) {
		core := strings.TrimFunc(field, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '`' })
		code := strings.ContainsAny(core, "`._(") || inQuotes(field)
		runes := []rune(core)
		name := code || strings.ContainsFunc(core, unicode.IsDigit) ||
			!shouted && len(runes) > 1 && slices.ContainsFunc(runes[1:], unicode.IsUpper) ||
			!shouted && !opening && len(runes) > 0 && unicode.IsUpper(runes[0]) ||
			russian && strings.ContainsFunc(core, func(r rune) bool { return unicode.Is(unicode.Latin, r) })

		parts := strings.FieldsFunc(core, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		// "Что-то", "как-то": a particle, not "то".
		if n := len(parts); n > 1 && strings.EqualFold(parts[n-1], "то") {
			parts = parts[:n-1]
		}

		for i, part := range parts {
			w := strings.ToLower(part)
			if first && ackWords[w] {
				continue
			}
			first = false

			if i == 0 && clauseWords[w] {
				cut(false)
			}
			// "IT" and "US" are names, "it" and "us" are not.
			acronym := !shouted && len([]rune(part)) > 1 && strings.ToUpper(part) == part
			current.words = append(current.words, askedWord{text: w, name: name && (!stopWords[w] || acronym), code: code})

			// "Because of it", "after that": no clause of its own.
			if n := len(current.words); n == 2 && len(out) > 0 && (w == "of" || demonstratives[w]) &&
				slices.Contains([]string{"because", "after", "before", "since"}, current.words[0].text) {
				current.words = append(out[len(out)-1].words, current.words...)
				out = out[:len(out)-1]
			}
		}

		last, _ := utf8.DecodeLastRuneInString(field)
		opening = opening && len(parts) == 0 || strings.ContainsRune(".!?", last)

		switch {
		case last == ':' || core == "" && strings.ContainsRune("—–-", last):
			cut(true)
		case strings.ContainsRune(",;.!?", last):
			cut(false)
		}
	}
	cut(false)

	return out
}

// inQuotes says whether the word stands in quotation marks of its own.
func inQuotes(field string) bool {
	runes := []rune(strings.TrimRight(field, ",;:.!?"))
	return len(runes) > 2 && strings.ContainsRune("'\"“‘«", runes[0]) && strings.ContainsRune("'\"”’»", runes[len(runes)-1])
}

// namesSubject says whether a pronoun in the next clause may stand for
// something in this one: a name, a thing introduced ("if a replica dies",
// "what is consensus"), or enough of them. Not "what happens if", nor a
// circumstance ("for large files"), nor what the asker does ("if I use X").
func (c askedClause) namesSubject() bool {
	w := c.words
	if prepositions[w[0].text] && (len(w) < 2 || !questionWords[w[1].text]) || asides[w[0].text] ||
		len(w) <= 3 && (w[0].text == "after" || w[0].text == "before") {
		return false
	}

	defines := len(w) > 2 && !slices.ContainsFunc(w, func(a askedWord) bool { return a.text == "the" }) &&
		(slices.Contains([]string{"what", "who"}, w[0].text) && slices.Contains([]string{"is", "are", "was", "were"}, w[1].text) ||
			slices.Contains([]string{"что", "кто"}, w[0].text) && strings.HasPrefix(w[1].text, "так"))

	for i, a := range w {
		switch {
		case persons[a.text]:
			return false
		case a.name, (a.text == "a" || a.text == "an") && i+1 < len(w):
			return true
		}
	}

	return defines && saysWhat(w[2:], 1) || saysWhat(w, 3)
}

// saysWhat says whether the words name what they are about: a name, or enough
// words of substance. "How fast" is a measure of something, not a subject.
func saysWhat(list []askedWord, enough int) bool {
	n := 0

	for i, w := range list {
		if w.name {
			return true
		}

		measure := stubs[w.text] || i > 0 && (list[i-1].text == "how" || list[i-1].text == "насколько")
		if !measure && !stopWords[w.text] && !anaphoraWords[w.text] && !clauseWords[w.text] && utf8.RuneCountInString(w.text) >= 3 {
			n++
		}
	}

	return n >= enough
}

// refersBack says whether word i of a clause stands for something from an
// earlier turn, the clause before having named no subject. In one clause a
// pronoun and what it stands for hardly ever meet.
func refersBack(clause []askedWord, i int, later bool, following string) bool {
	w := clause[i].text
	if !anaphoraWords[w] || clause[i].code || clause[i].name {
		return false
	}

	var prev, next askedWord
	if i > 0 {
		prev = clause[i-1]
	}
	if i+1 < len(clause) {
		next = clause[i+1]
	}
	before, after := clause[:i], clause[i+1:]

	switch {
	// "This year" is on the calendar, "that year" in the last answer.
	case demonstratives[w] && timeWords[next.text]:
		return w == "that" || w == "those" || w == "этот"
	case w == "this" && (next.text == "keyword" || next.text == "pointer" || next.text == "binding"):
		return false
	case w == "both":
		return !next.name || following != "and"
	case w == "it":
		return !expletive(after)
	case w == "that":
		plural := !clauseTakers[prev.text] && len(prev.text) > 4 && strings.HasSuffix(prev.text, "s") && !stopWords[prev.text]
		return !(clauseTakers[prev.text] || plural) || !saysWhat(after, 2) || prepositions[next.text]
	case (w == "those" || w == "these") && openers[next.text]:
		return false
	// "То же самое", but "то же, что и".
	case distal[w] && next.text == "же":
		return following != "что" && following != "как" && (len(after) < 2 || after[1].text != "что" && after[1].text != "как")
	case distal[w]:
		return !openers[next.text] && next.text != "" && (i > 0 || !later)
	case comparatives[w]:
		as := slices.ContainsFunc(after, func(a askedWord) bool { return a.text == "as" })
		return !(w == "same" && as && following != "before" || w == "earlier" && next.text == "than")
	case possessives[w]:
		if slices.ContainsFunc(before, func(a askedWord) bool { return a.name }) {
			return false
		}
		owners := slices.ContainsFunc(before, func(a askedWord) bool {
			return len(a.text) > 3 && strings.HasSuffix(a.text, "s") && saysWhat([]askedWord{a}, 1)
		})
		return w != "their" || !owners || prepositions[prev.text]
	default:
		return true
	}
}

// expletive says whether an "it" followed by these words stands for them:
// "safe to take ibuprofen", but not "safe to use in production", which leaves
// open what is used.
func expletive(after []askedWord) bool {
	for len(after) > 0 && degreeWords[after[0].text] {
		after = after[1:]
	}
	if len(after) == 0 {
		return false
	}

	w, rest := after[0].text, after[1:]
	switch {
	case weatherWords[w]:
		return saysWhat(rest, 1)
	case w == "called":
		return slices.ContainsFunc(rest, func(a askedWord) bool { return a.name })
	case w == "worth":
		return len(rest) > 1 && strings.HasSuffix(rest[0].text, "ing") && !prepositions[rest[1].text] && saysWhat(rest[1:], 1)
	case w == "that":
		return saysWhat(rest, 2)
	case !expletives[w] && !strings.HasSuffix(w, "er"):
		return false
	}

	for i, a := range rest {
		switch a.text {
		case "that", "whether", "if", "when":
			return saysWhat(rest[i+1:], 2)
		case "to":
			verb := i + 1
			if verb < len(rest) && strings.HasSuffix(rest[verb].text, "ly") {
				verb++
			}
			if verb+1 >= len(rest) {
				return false
			}
			object := rest[verb+1:]
			o := object[0].text
			if prepositions[o] || notObjects[o] || strings.HasSuffix(o, "ly") || strings.HasSuffix(o, "ing") {
				return false
			}
			return saysWhat(object, 1) && object[len(object)-1].text != "one"
		}
	}

	return false
}

func wordSet(list string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(list) {
		set[w] = true
	}

	return set
}

// ContextualizeQuery rewrites a follow-up question into a standalone search
// query using up to the last 3 prior turns. Returns (original, false) when
// rewriting is unnecessary, unavailable, or fails.
func ContextualizeQuery(ctx context.Context, chat llm.Client, question string, prior []PriorTurn) (string, bool) {
	orig := strings.TrimSpace(question)
	if orig == "" || len(prior) == 0 || chat == nil || !NeedsContextualization(orig) {
		return orig, false
	}

	if len(prior) > maxPriorTurns {
		prior = prior[len(prior)-maxPriorTurns:]
	}

	var b strings.Builder
	b.WriteString("Conversation history:\n")
	for i, turn := range prior {
		fmt.Fprintf(&b, "Turn %d Q: %s\n", i+1, compactRunes(turn.Question, maxPriorQuestRunes))
		if ans := compactRunes(turn.Answer, maxPriorAnswerRunes); ans != "" {
			fmt.Fprintf(&b, "Turn %d A: %s\n", i+1, ans)
		}
	}
	fmt.Fprintf(&b, "\nFollow-up question: %s\nStandalone query:", orig)

	rewriteCtx := llm.WithUsageScope(ctx, scopeThreadRewrite, "")
	resp, err := chat.Stream(rewriteCtx, llm.Request{
		System:      threadRewriteSystemPrompt,
		Messages:    []llm.Message{{Role: llm.RoleUser, Content: b.String()}},
		MaxTokens:   rewriteMaxTokens,
		Temperature: new(float64),
	}, nil)
	if err != nil {
		return orig, false
	}

	rewritten := cleanRewrittenQuery(resp.Text)
	if rewritten == "" || utf8.RuneCountInString(rewritten) > maxRewrittenRunes {
		return orig, false
	}

	if strings.EqualFold(rewritten, orig) {
		return orig, false
	}

	return rewritten, true
}

// SuggestTagsForQuery deterministically extracts 1–3 normalized tag candidates
// from query (dropping EN/RU stopwords) for one-click tagging on weak/empty turns.
func SuggestTagsForQuery(query string) []string {
	q := strings.TrimSpace(query)
	if q == "" {
		return []string{}
	}

	out := make([]string, 0, maxSuggestedTags)
	seen := make(map[string]bool, maxSuggestedTags)

	addTag := func(raw string) {
		if len(out) >= maxSuggestedTags {
			return
		}
		tag := normalizeSuggestedTag(raw)
		if tag == "" || seen[tag] || stopWords[tag] || tagSkipWords[tag] {
			return
		}
		if utf8.RuneCountInString(tag) < 2 || isAllDigits(tag) {
			return
		}
		seen[tag] = true
		out = append(out, tag)
	}

	for _, field := range strings.Fields(q) {
		if strings.HasPrefix(field, "-#") {
			continue
		}
		if strings.HasPrefix(field, "#") {
			addTag(strings.TrimLeft(field, "#"))
			continue
		}
		for _, w := range words(field) {
			addTag(w)
		}
	}

	return out
}

func cleanRewrittenQuery(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		lower := strings.ToLower(line)
		for _, prefix := range []string{"standalone query:", "rewritten query:", "query:"} {
			if strings.HasPrefix(lower, prefix) {
				line = strings.TrimSpace(line[len(prefix):])
				break
			}
		}

		line = strings.Trim(line, "\"'`“”«»")
		line = strings.Join(strings.Fields(line), " ")
		if line != "" {
			return line
		}
	}

	return ""
}

func compactRunes(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if limit > 0 && len(runes) > limit {
		return strings.TrimSpace(string(runes[:limit])) + "…"
	}
	return s
}

func stripTagTokens(q string) string {
	fields := strings.Fields(q)
	kept := make([]string, 0, len(fields))
	for _, f := range fields {
		if strings.HasPrefix(f, "#") || strings.HasPrefix(f, "-#") {
			continue
		}
		kept = append(kept, f)
	}
	return strings.Join(kept, " ")
}

func containsPhrase(lower, phrase string) bool {
	idx := 0
	for {
		pos := strings.Index(lower[idx:], phrase)
		if pos < 0 {
			return false
		}
		start := idx + pos
		end := start + len(phrase)

		leftOK := start == 0
		if !leftOK {
			r, _ := utf8.DecodeLastRuneInString(lower[:start])
			leftOK = !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}

		rightOK := end == len(lower)
		if !rightOK {
			r, _ := utf8.DecodeRuneInString(lower[end:])
			rightOK = !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}

		if leftOK && rightOK {
			return true
		}

		idx = start + 1
	}
}

func normalizeSuggestedTag(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	b.Grow(len(s))

	lastDash := false
	for _, r := range s {
		switch {
		case r == '-' || unicode.IsSpace(r):
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			b.WriteRune(r)
			lastDash = false
		}
	}

	out := strings.Trim(b.String(), "-_")
	if runes := []rune(out); len(runes) > maxSuggestedTagLen {
		out = strings.Trim(string(runes[:maxSuggestedTagLen]), "-_")
	}

	return out
}

func isAllDigits(s string) bool {
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return s != ""
}
