package knowledge

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
)

const defaultMaxBridges = 20

var genericBridgeTokens = map[string]struct{}{
	"about": {}, "after": {}, "again": {}, "against": {}, "also": {}, "among": {},
	"analysis": {}, "approach": {}, "article": {}, "based": {}, "because": {},
	"before": {}, "between": {}, "both": {}, "case": {}, "concept": {}, "could": {},
	"data": {}, "different": {}, "does": {}, "during": {}, "each": {}, "effect": {},
	"effects": {}, "evidence": {}, "example": {}, "finding": {}, "findings": {},
	"first": {}, "from": {}, "general": {}, "have": {}, "high": {}, "however": {},
	"impact": {}, "into": {}, "issue": {}, "large": {}, "level": {}, "like": {},
	"many": {}, "method": {}, "methods": {}, "model": {}, "models": {}, "more": {},
	"most": {}, "much": {}, "note": {}, "notes": {}, "other": {}, "over": {},
	"overview": {}, "paper": {}, "part": {}, "process": {}, "question": {},
	"related": {}, "report": {}, "research": {}, "result": {}, "results": {},
	"review": {}, "role": {}, "same": {}, "several": {}, "should": {}, "show": {},
	"shows": {}, "since": {}, "some": {}, "source": {}, "sources": {}, "state": {},
	"studies": {}, "study": {}, "such": {}, "summary": {}, "system": {},
	"systems": {}, "than": {}, "that": {}, "their": {}, "them": {}, "then": {},
	"there": {}, "these": {}, "they": {}, "this": {}, "those": {}, "through": {},
	"time": {}, "topic": {}, "type": {}, "under": {}, "used": {}, "using": {},
	"very": {}, "were": {}, "what": {}, "when": {}, "where": {}, "which": {},
	"while": {}, "will": {}, "with": {}, "within": {}, "without": {}, "work": {},

	"без": {}, "более": {}, "больше": {}, "будет": {}, "будут": {}, "была": {},
	"были": {}, "было": {}, "быть": {}, "вместе": {}, "внутри": {}, "возможно": {},
	"вопрос": {}, "время": {}, "все": {}, "всего": {}, "всех": {}, "данные": {},
	"данных": {}, "для": {}, "должен": {}, "должны": {}, "другие": {}, "других": {},
	"если": {}, "есть": {}, "еще": {}, "ещё": {}, "зачем": {}, "или": {},
	"именно": {}, "иногда": {}, "исследование": {}, "исследования": {},
	"исследований": {}, "источник": {}, "источники": {}, "источников": {},
	"каждый": {}, "как": {}, "какая": {}, "какие": {}, "какой": {}, "когда": {},
	"которая": {}, "которого": {}, "которое": {}, "которой": {}, "которые": {},
	"который": {}, "которых": {}, "кроме": {}, "либо": {}, "между": {},
	"менее": {}, "меньше": {}, "метод": {}, "методы": {}, "много": {}, "могут": {},
	"может": {}, "можно": {}, "модели": {}, "модель": {}, "над": {}, "например": {},
	"несколько": {}, "нужно": {}, "однако": {}, "около": {}, "относительно": {},
	"очень": {}, "перед": {}, "под": {}, "после": {}, "потому": {}, "поэтому": {},
	"почему": {}, "при": {}, "против": {}, "процесс": {}, "работа": {}, "работы": {},
	"раз": {}, "результат": {}, "результаты": {}, "роль": {}, "самый": {}, "своего": {},
	"своей": {}, "свои": {}, "связано": {}, "себя": {}, "система": {}, "системы": {},
	"случае": {}, "случай": {}, "снова": {}, "среди": {}, "статья": {}, "статьи": {},
	"так": {}, "также": {}, "такая": {}, "такие": {}, "таких": {}, "такой": {},
	"тем": {}, "тогда": {}, "только": {}, "тоже": {}, "того": {}, "через": {},
	"часто": {}, "часть": {}, "чего": {}, "чем": {}, "что": {}, "чтобы": {},
	"эта": {}, "эти": {}, "этих": {}, "это": {}, "этого": {}, "этой": {}, "этом": {},
	"этот": {}, "является": {}, "являются": {},

	"благодаря": {}, "вообще": {}, "всегда": {}, "вызывает": {}, "даже": {}, "затем": {}, "здесь": {},
	"имеет": {}, "имеют": {}, "итоге": {}, "каждая": {}, "каждого": {}, "которую": {}, "которым": {},
	"которыми": {}, "кого": {}, "лишь": {}, "многие": {}, "многих": {}, "могла": {},
	"некоторые": {}, "некоторых": {}, "никогда": {}, "ничего": {}, "обычно": {}, "один": {}, "одна": {},
	"одни": {}, "одно": {}, "одного": {}, "одной": {}, "особенно": {}, "пока": {}, "помощью": {},
	"почти": {}, "просто": {}, "самое": {}, "самые": {}, "самых": {}, "свое": {}, "своё": {},
	"своих": {}, "свой": {}, "свою": {}, "сейчас": {}, "сначала": {}, "совсем": {}, "сразу": {},
	"стал": {}, "стала": {}, "стали": {}, "такого": {}, "такое": {}, "теперь": {},
	"тому": {}, "хотя": {}, "хорошо": {}, "целом": {}, "эту": {}, "этим": {}, "этими": {}, "этому": {},
}

// DiscoverHiddenBridges implements Swanson-ABC structural hole discovery.
// It surfaces unlinked concept pairs across distinct themes connected via an
// intermediate concept, a shared source URL, or >=2 non-generic bridge terms.
func DiscoverHiddenBridges(
	concepts []Concept,
	edges []Edge,
	topicNames map[string]string,
	maxResults int,
) []HiddenBridge {
	return discoverBridges(concepts, edges, topicNames, maxResults, nil)
}

// discoverBridges looks only at bridges with an end that touches accepts, if
// it is given: pairing every concept is too slow to do on each question.
func discoverBridges(
	concepts []Concept,
	edges []Edge,
	topicNames map[string]string,
	maxResults int,
	touches func(conceptID string) bool,
) []HiddenBridge {
	if touches == nil {
		touches = func(string) bool { return true }
	}
	if len(concepts) < 2 {
		return []HiddenBridge{}
	}
	if maxResults <= 0 {
		maxResults = defaultMaxBridges
	}

	byID := make(map[string]Concept, len(concepts))
	for _, c := range concepts {
		if c.ID != "" {
			byID[c.ID] = c
		}
	}

	type neighborEdge struct {
		peerID string
		edge   Edge
	}

	adj := make(map[string][]neighborEdge, len(byID))
	direct := make(map[[2]string]struct{}, len(edges))
	degree := make(map[string]int, len(byID))

	for _, e := range edges {
		if e.FromConceptID == "" || e.ToConceptID == "" || e.FromConceptID == e.ToConceptID {
			continue
		}
		if _, ok := byID[e.FromConceptID]; !ok {
			continue
		}
		if _, ok := byID[e.ToConceptID]; !ok {
			continue
		}

		pair := canonicalPair(e.FromConceptID, e.ToConceptID)
		if _, seen := direct[pair]; !seen {
			direct[pair] = struct{}{}
			adj[e.FromConceptID] = append(adj[e.FromConceptID], neighborEdge{peerID: e.ToConceptID, edge: e})
			adj[e.ToConceptID] = append(adj[e.ToConceptID], neighborEdge{peerID: e.FromConceptID, edge: e})
		}
		degree[e.FromConceptID]++
		degree[e.ToConceptID]++
	}

	for id := range adj {
		slices.SortFunc(adj[id], func(a, b neighborEdge) int {
			return cmp.Or(cmp.Compare(a.peerID, b.peerID), cmp.Compare(a.edge.ID, b.edge.ID))
		})
	}

	best := make(map[[2]string]HiddenBridge)
	consider := func(pair [2]string, cand HiddenBridge) {
		cand.Score = round2(cand.Score)
		cur, exists := best[pair]
		if !exists || bridgeBetter(cand, cur) {
			best[pair] = cand
		}
	}

	// 1. Intermediate concept B bridging A — B — C across themes.
	orderedIDs := make([]string, 0, len(byID))
	for id := range byID {
		orderedIDs = append(orderedIDs, id)
	}
	slices.Sort(orderedIDs)

	for _, midID := range orderedIDs {
		neighbors := adj[midID]
		if len(neighbors) < 2 {
			continue
		}
		mid := byID[midID]
		midSummary := conceptSummary(mid, degree[midID], 0)

		for i := 0; i < len(neighbors); i++ {
			for j := i + 1; j < len(neighbors); j++ {
				idA, idC := neighbors[i].peerID, neighbors[j].peerID
				if !touches(idA) && !touches(idC) {
					continue
				}
				pair := canonicalPair(idA, idC)
				if _, linked := direct[pair]; linked {
					continue
				}

				cA, cC := byID[pair[0]], byID[pair[1]]
				if !isCrossTheme(cA, cC) {
					continue
				}

				themeA := primaryThemeName(cA.TopicIDs, topicNames)
				themeB := primaryThemeName(cC.TopicIDs, topicNames)
				confA := effectiveConfidence(neighbors[i].edge.Confidence)
				confC := effectiveConfidence(neighbors[j].edge.Confidence)
				score := 3.0 +
					0.5*float64(confA+confC) +
					0.2*float64(min(degree[midID], 6)) +
					0.15*float64(min(cA.IndependentTexts+cC.IndependentTexts, 6))

				viaCopy := midSummary
				consider(pair, HiddenBridge{
					ConceptA:   conceptSummary(cA, degree[cA.ID], 0),
					ConceptB:   conceptSummary(cC, degree[cC.ID], 0),
					ViaConcept: &viaCopy,
					ViaKind:    BridgeViaConcept,
					ThemeA:     themeA,
					ThemeB:     themeB,
					Score:      score,
					Rationale: fmt.Sprintf(
						"%q (%s) and %q (%s) both connect through %q but have no direct link yet",
						cA.Title, themeA, cC.Title, themeB, mid.Title,
					),
				})
			}
		}
	}

	// 2. Shared indexed source URL across distinct themes.
	urlConcepts := make(map[string][]string)
	for _, id := range orderedIDs {
		c := byID[id]
		for _, u := range normalizeStrings(c.SourceURLs) {
			urlConcepts[u] = append(urlConcepts[u], id)
		}
	}

	pairSharedURLs := make(map[[2]string][]string)
	sortedURLs := make([]string, 0, len(urlConcepts))
	for u := range urlConcepts {
		sortedURLs = append(sortedURLs, u)
	}
	slices.Sort(sortedURLs)

	for _, u := range sortedURLs {
		ids := urlConcepts[u]
		if len(ids) < 2 {
			continue
		}
		eachPair(ids, touches, func(pair [2]string) {
			if _, linked := direct[pair]; linked || !isCrossTheme(byID[pair[0]], byID[pair[1]]) {
				return
			}
			pairSharedURLs[pair] = append(pairSharedURLs[pair], u)
		})
	}

	for pair, sharedURLs := range pairSharedURLs {
		cA, cC := byID[pair[0]], byID[pair[1]]
		themeA := primaryThemeName(cA.TopicIDs, topicNames)
		themeB := primaryThemeName(cC.TopicIDs, topicNames)
		score := 2.4 +
			0.5*float64(min(len(sharedURLs)-1, 4)) +
			0.15*float64(min(cA.IndependentTexts+cC.IndependentTexts, 6))

		var rationale string
		if len(sharedURLs) == 1 {
			rationale = fmt.Sprintf(
				"%q (%s) and %q (%s) both cite %s across separate themes",
				cA.Title, themeA, cC.Title, themeB, sharedURLs[0],
			)
		} else {
			rationale = fmt.Sprintf(
				"%q (%s) and %q (%s) share %d indexed sources including %s across separate themes",
				cA.Title, themeA, cC.Title, themeB, len(sharedURLs), sharedURLs[0],
			)
		}

		consider(pair, HiddenBridge{
			ConceptA:  conceptSummary(cA, degree[cA.ID], 0),
			ConceptB:  conceptSummary(cC, degree[cC.ID], 0),
			ViaSource: sharedURLs[0],
			ViaKind:   BridgeViaSource,
			ThemeA:    themeA,
			ThemeB:    themeB,
			Score:     score,
			Rationale: rationale,
		})
	}

	// 3. Shared tags and non-generic lexical tokens (>=2) across distinct themes.
	explicitByConcept := make(map[string]map[string]struct{}, len(orderedIDs))
	tokenToConcepts := make(map[string][]string)

	for _, id := range orderedIDs {
		c := byID[id]
		if len(c.TopicIDs) == 0 {
			continue
		}

		exp := make(map[string]struct{}, len(c.Tags))
		allTerms := make(map[string]struct{})
		for _, tag := range normalizeTags(c.Tags) {
			if _, generic := genericBridgeTokens[tag]; generic {
				continue
			}
			exp[tag] = struct{}{}
			allTerms[tag] = struct{}{}
		}
		for _, tok := range extractBridgeTokens(c.Title + " " + c.Summary) {
			allTerms[tok] = struct{}{}
		}

		explicitByConcept[id] = exp
		for term := range allTerms {
			tokenToConcepts[term] = append(tokenToConcepts[term], id)
		}
	}

	type sharedTermAccum struct {
		explicit []string
		lexical  []string
	}
	pairSharedTerms := make(map[[2]string]*sharedTermAccum)

	sortedTerms := make([]string, 0, len(tokenToConcepts))
	for term := range tokenToConcepts {
		sortedTerms = append(sortedTerms, term)
	}
	slices.Sort(sortedTerms)

	for _, term := range sortedTerms {
		ids := tokenToConcepts[term]
		if len(ids) < 2 {
			continue
		}
		eachPair(ids, touches, func(pair [2]string) {
			if _, linked := direct[pair]; linked || !isCrossTheme(byID[pair[0]], byID[pair[1]]) {
				return
			}
			acc := pairSharedTerms[pair]
			if acc == nil {
				acc = &sharedTermAccum{}
				pairSharedTerms[pair] = acc
			}
			_, expA := explicitByConcept[pair[0]][term]
			_, expC := explicitByConcept[pair[1]][term]
			if expA && expC {
				acc.explicit = append(acc.explicit, term)
			} else {
				acc.lexical = append(acc.lexical, term)
			}
		})
	}

	for pair, acc := range pairSharedTerms {
		total := len(acc.explicit) + len(acc.lexical)
		if total < 2 {
			continue
		}

		cA, cC := byID[pair[0]], byID[pair[1]]
		themeA := primaryThemeName(cA.TopicIDs, topicNames)
		themeB := primaryThemeName(cC.TopicIDs, topicNames)

		shared := make([]string, 0, min(total, 5))
		shared = append(shared, acc.explicit...)
		shared = append(shared, acc.lexical...)
		if len(shared) > 5 {
			shared = shared[:5]
		}

		score := 1.2 +
			0.45*float64(min(len(acc.explicit), 4)) +
			0.25*float64(min(len(acc.lexical), 4)) +
			0.1*float64(min(cA.IndependentTexts+cC.IndependentTexts, 4))

		consider(pair, HiddenBridge{
			ConceptA:   conceptSummary(cA, degree[cA.ID], 0),
			ConceptB:   conceptSummary(cC, degree[cC.ID], 0),
			SharedTags: shared,
			ViaKind:    BridgeViaSharedTag,
			ThemeA:     themeA,
			ThemeB:     themeB,
			Score:      score,
			Rationale: fmt.Sprintf(
				"%q (%s) and %q (%s) share %d bridge terms (%s) across separate themes",
				cA.Title, themeA, cC.Title, themeB, total, strings.Join(shared, ", "),
			),
		})
	}

	out := make([]HiddenBridge, 0, len(best))
	for _, b := range best {
		out = append(out, b)
	}

	slices.SortFunc(out, func(a, b HiddenBridge) int {
		return cmp.Or(
			cmp.Compare(b.Score, a.Score),
			cmp.Compare(viaKindRank(a.ViaKind), viaKindRank(b.ViaKind)),
			cmp.Compare(a.ConceptA.ID, b.ConceptA.ID),
			cmp.Compare(a.ConceptB.ID, b.ConceptB.ID),
		)
	})

	if len(out) > maxResults {
		out = out[:maxResults]
	}

	return out
}

// FindShortestPath runs an undirected BFS over concepts and edges to find the
// fewest-hop conceptual chain connecting fromID and toID.
func FindShortestPath(concepts []Concept, edges []Edge, fromID, toID string) PathResult {
	res := PathResult{
		FromID: fromID,
		ToID:   toID,
		Nodes:  []ConceptSummary{},
		Edges:  []Edge{},
	}

	byID := make(map[string]Concept, len(concepts))
	for _, c := range concepts {
		if c.ID != "" {
			byID[c.ID] = c
		}
	}

	start, okFrom := byID[fromID]
	if !okFrom {
		return res
	}
	if _, okTo := byID[toID]; !okTo {
		return res
	}

	type step struct {
		peer string
		edge Edge
	}
	adj := make(map[string][]step, len(byID))
	degree := make(map[string]int, len(byID))

	for _, e := range edges {
		if e.FromConceptID == "" || e.ToConceptID == "" || e.FromConceptID == e.ToConceptID {
			continue
		}
		if _, ok := byID[e.FromConceptID]; !ok {
			continue
		}
		if _, ok := byID[e.ToConceptID]; !ok {
			continue
		}
		adj[e.FromConceptID] = append(adj[e.FromConceptID], step{peer: e.ToConceptID, edge: e})
		adj[e.ToConceptID] = append(adj[e.ToConceptID], step{peer: e.FromConceptID, edge: e})
		degree[e.FromConceptID]++
		degree[e.ToConceptID]++
	}

	if fromID == toID {
		res.Found = true
		res.Hops = 0
		res.Nodes = []ConceptSummary{conceptSummary(start, degree[fromID], 0)}
		return res
	}

	for id := range adj {
		slices.SortFunc(adj[id], func(a, b step) int {
			return cmp.Or(cmp.Compare(a.peer, b.peer), cmp.Compare(a.edge.ID, b.edge.ID))
		})
	}

	type parentLink struct {
		prevID string
		edge   Edge
	}
	visited := map[string]bool{fromID: true}
	parents := make(map[string]parentLink)
	queue := []string{fromID}

	found := false
	for len(queue) > 0 && !found {
		cur := queue[0]
		queue = queue[1:]

		for _, s := range adj[cur] {
			if visited[s.peer] {
				continue
			}
			visited[s.peer] = true
			parents[s.peer] = parentLink{prevID: cur, edge: s.edge}
			if s.peer == toID {
				found = true
				break
			}
			queue = append(queue, s.peer)
		}
	}

	if !found {
		return res
	}

	var (
		revNodes []ConceptSummary
		revEdges []Edge
	)
	for cur := toID; ; {
		revNodes = append(revNodes, conceptSummary(byID[cur], degree[cur], 0))
		if cur == fromID {
			break
		}
		link := parents[cur]
		revEdges = append(revEdges, link.edge)
		cur = link.prevID
	}

	slices.Reverse(revNodes)
	slices.Reverse(revEdges)

	res.Found = true
	res.Hops = len(revEdges)
	res.Nodes = revNodes
	res.Edges = revEdges
	return res
}

// RankKeystones scores concepts by degree + 2*crossThemeEdges + independentTexts
// so high-centrality cross-theme hubs rise to the top.
func RankKeystones(concepts []Concept, edges []Edge, limit int) []ConceptSummary {
	if len(concepts) == 0 {
		return []ConceptSummary{}
	}

	byID := make(map[string]Concept, len(concepts))
	for _, c := range concepts {
		if c.ID != "" {
			byID[c.ID] = c
		}
	}

	degree := make(map[string]int, len(byID))
	crossTheme := make(map[string]int, len(byID))

	for _, e := range edges {
		if e.FromConceptID == "" || e.ToConceptID == "" || e.FromConceptID == e.ToConceptID {
			continue
		}
		a, okA := byID[e.FromConceptID]
		b, okB := byID[e.ToConceptID]
		if !okA || !okB {
			continue
		}
		degree[a.ID]++
		degree[b.ID]++
		if isCrossTheme(a, b) {
			crossTheme[a.ID]++
			crossTheme[b.ID]++
		}
	}

	out := make([]ConceptSummary, 0, len(byID))
	for _, c := range concepts {
		if c.ID == "" {
			continue
		}
		score := float64(degree[c.ID] + 2*crossTheme[c.ID] + c.IndependentTexts)
		out = append(out, conceptSummary(c, degree[c.ID], score))
	}

	slices.SortFunc(out, func(a, b ConceptSummary) int {
		return cmp.Or(
			cmp.Compare(b.Score, a.Score),
			cmp.Compare(b.Degree, a.Degree),
			cmp.Compare(b.IndependentTexts, a.IndependentTexts),
			cmp.Compare(a.Title, b.Title),
			cmp.Compare(a.ID, b.ID),
		)
	})

	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}

	return out
}

func isCrossTheme(a, b Concept) bool {
	if len(a.TopicIDs) == 0 || len(b.TopicIDs) == 0 {
		return false
	}
	for _, ta := range a.TopicIDs {
		if ta == "" {
			continue
		}
		if slices.Contains(b.TopicIDs, ta) {
			return false
		}
	}
	return true
}

func primaryThemeName(topicIDs []string, topicNames map[string]string) string {
	for _, tid := range topicIDs {
		if tid == "" {
			continue
		}
		if name := strings.TrimSpace(topicNames[tid]); name != "" {
			return name
		}
		return tid
	}
	return ""
}

// eachPair calls fn once for every pair of ids with an end that touches accepts.
func eachPair(ids []string, touches func(string) bool, fn func(pair [2]string)) {
	touched := make([]bool, len(ids))
	for i, id := range ids {
		touched[i] = touches(id)
	}
	for i, a := range ids {
		if !touched[i] {
			continue
		}
		for j, b := range ids {
			if j == i || j < i && touched[j] {
				continue
			}
			fn(canonicalPair(a, b))
		}
	}
}

func canonicalPair(a, b string) [2]string {
	if a < b {
		return [2]string{a, b}
	}
	return [2]string{b, a}
}

func viaKindRank(kind string) int {
	switch kind {
	case BridgeViaConcept:
		return 0
	case BridgeViaSource:
		return 1
	case BridgeViaSharedTag:
		return 2
	default:
		return 3
	}
}

func bridgeBetter(a, b HiddenBridge) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if ra, rb := viaKindRank(a.ViaKind), viaKindRank(b.ViaKind); ra != rb {
		return ra < rb
	}
	return a.Rationale < b.Rationale
}

func effectiveConfidence(c float32) float32 {
	if c <= 0 {
		return 0.7
	}
	if c > 1 {
		return 1
	}
	return c
}

func extractBridgeTokens(text string) []string {
	lower := strings.ToLower(text)
	var (
		tokens []string
		seen   = make(map[string]struct{})
		buf    strings.Builder
	)

	flush := func() {
		if buf.Len() == 0 {
			return
		}
		tok := strings.Trim(buf.String(), "-_")
		buf.Reset()
		if len([]rune(tok)) < 4 {
			return
		}
		if _, generic := genericBridgeTokens[tok]; generic {
			return
		}
		if _, ok := seen[tok]; ok {
			return
		}
		seen[tok] = struct{}{}
		tokens = append(tokens, tok)
	}

	for _, r := range lower {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' {
			buf.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()

	return tokens
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
