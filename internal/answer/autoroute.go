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

var anaphoraWords = map[string]bool{
	"it": true, "its": true, "they": true, "them": true, "their": true, "theirs": true,
	"this": true, "that": true, "those": true, "these": true,
	"he": true, "him": true, "his": true, "she": true, "her": true, "hers": true,
	"both": true, "former": true, "latter": true, "why": true, "elaborate": true,
	"same": true, "above": true, "previous": true, "earlier": true,
	"он": true, "она": true, "оно": true, "они": true,
	"его": true, "её": true, "ее": true, "их": true,
	"ему": true, "ей": true, "им": true, "нём": true, "нем": true, "ней": true, "них": true,
	"это": true, "этого": true, "этому": true, "этом": true, "этой": true, "эту": true,
	"эти": true, "этих": true, "этот": true, "эта": true,
	"то": true, "того": true, "том": true, "та": true, "те": true, "тех": true,
	"оба": true, "обе": true, "обоих": true,
	"подробнее": true, "почему": true, "зачем": true,
}

var followUpPhrases = []string{
	"it's", "what about", "how about", "and what", "and how", "and why",
	"and when", "and where", "but what", "so what", "more details",
	"tell me more", "expand on", "dig deeper", "go deeper", "explain more",
	"explain further", "what else", "any caveats", "any downsides", "which one",
	"а что", "а как", "а почему", "а зачем", "а где", "а когда",
	"и что", "что ещё", "что еще", "как насчёт", "как насчет",
	"расскажи подробнее", "ещё подробнее", "еще подробнее",
}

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
// on prior turns (via pronouns, ellipses, or conversational cues) rather than
// standing on its own.
func NeedsContextualization(question string) bool {
	q := strings.TrimSpace(question)
	if q == "" {
		return false
	}

	stripped := stripTagTokens(q)
	if stripped == "" {
		return false
	}

	lower := strings.ToLower(stripped)
	toks := words(lower)
	if len(toks) == 0 {
		return false
	}

	for _, phrase := range followUpPhrases {
		if containsPhrase(lower, phrase) {
			return true
		}
	}

	if leadingFollowUpWords[toks[0]] {
		return true
	}

	for _, t := range toks {
		if anaphoraWords[t] {
			return true
		}
	}

	// Short fragments (1–2 words like "Benchmarks?" or "Cost?") are typically
	// elliptical follow-ups against the active thread subject.
	return len(toks) <= 2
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
