package knowledge

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

var genericSubjectKeys = map[string]struct{}{
	"": {}, "a": {}, "an": {}, "article": {}, "author": {}, "authors": {},
	"claim": {}, "data": {}, "document": {}, "fact": {}, "finding": {},
	"general": {}, "info": {}, "information": {}, "it": {}, "item": {},
	"main": {}, "misc": {}, "model": {}, "n a": {}, "na": {}, "none": {},
	"note": {}, "other": {}, "overview": {}, "page": {}, "paper": {},
	"point": {}, "report": {}, "research": {}, "result": {}, "source": {},
	"study": {}, "summary": {}, "system": {}, "that": {}, "the": {},
	"they": {}, "thing": {}, "this": {}, "topic": {}, "unknown": {},
}

// BootstrapFromFacts deterministically compiles active facts and contradiction
// links into verified Concepts and typed knowledge edges without LLM calls.
func (s *Service) BootstrapFromFacts(ctx context.Context, ownerID, topicID string) (BootstrapResult, error) {
	ownerID = strings.TrimSpace(ownerID)
	topicID = strings.TrimSpace(topicID)
	if ownerID == "" {
		return BootstrapResult{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if s.facts == nil {
		return BootstrapResult{}, fmt.Errorf("%w: fact source is not configured", ErrInvalid)
	}

	records, topicsScanned, err := s.facts.ListActiveFacts(ctx, ownerID, topicID)
	if err != nil {
		return BootstrapResult{}, err
	}

	result := BootstrapResult{TopicsScanned: topicsScanned}
	if len(records) == 0 {
		return result, nil
	}

	type subjectCluster struct {
		key        string
		rawAbouts  map[string]int
		factsByID  map[string]FactRecord
		topicIDs   map[string]struct{}
		topicNames map[string]struct{}
		sourceURLs map[string]struct{}
	}

	clusters := make(map[string]*subjectCluster)
	skippedIDs := make(map[string]struct{})
	keptFactIDs := make(map[string]struct{})

	for _, rec := range records {
		if rec.ID == "" || strings.TrimSpace(rec.URL) == "" {
			if rec.ID != "" {
				skippedIDs[rec.ID] = struct{}{}
			}
			continue
		}

		key := normalizeSubjectKey(rec.About)
		if key == "" {
			skippedIDs[rec.ID] = struct{}{}
			continue
		}

		cl := clusters[key]
		if cl == nil {
			cl = &subjectCluster{
				key:        key,
				rawAbouts:  make(map[string]int),
				factsByID:  make(map[string]FactRecord),
				topicIDs:   make(map[string]struct{}),
				topicNames: make(map[string]struct{}),
				sourceURLs: make(map[string]struct{}),
			}
			clusters[key] = cl
		}

		if about := strings.TrimSpace(rec.About); about != "" {
			cl.rawAbouts[about]++
		}
		if _, exists := cl.factsByID[rec.ID]; !exists {
			cl.factsByID[rec.ID] = rec
		}
		if tid := strings.TrimSpace(rec.TopicID); tid != "" {
			cl.topicIDs[tid] = struct{}{}
		}
		if tname := strings.TrimSpace(rec.TopicName); tname != "" {
			cl.topicNames[tname] = struct{}{}
		}
		cl.sourceURLs[strings.TrimSpace(rec.URL)] = struct{}{}
		keptFactIDs[rec.ID] = struct{}{}
	}

	// Count only facts that were never assigned to any valid cluster.
	for id := range skippedIDs {
		if _, kept := keptFactIDs[id]; !kept {
			result.SkippedFacts++
		}
	}

	if len(clusters) == 0 {
		return result, nil
	}

	allFactIDs := make([]string, 0, len(keptFactIDs))
	for id := range keptFactIDs {
		allFactIDs = append(allFactIDs, id)
	}
	slices.Sort(allFactIDs)

	contradictions, err := s.facts.ListContradictions(ctx, allFactIDs)
	if err != nil {
		return BootstrapResult{}, err
	}

	contestedFacts := make(map[string]struct{}, len(contradictions)*2)
	for _, c := range contradictions {
		if c.FactA != "" && c.FactB != "" && c.FactA != c.FactB {
			contestedFacts[c.FactA] = struct{}{}
			contestedFacts[c.FactB] = struct{}{}
		}
	}

	keys := make([]string, 0, len(clusters))
	for k := range clusters {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	now := s.now()
	factToConcept := make(map[string]string, len(allFactIDs))
	compiled := make([]Concept, 0, len(keys))

	for _, key := range keys {
		cl := clusters[key]
		title := chooseClusterTitle(cl.rawAbouts, key)
		slug := Slugify(title)
		if slug == "" {
			slug = Slugify(key)
		}
		if slug == "" {
			continue
		}

		// Preserve personal user notes on slug collision and retain cross-topic
		// memberships when bootstrapping a single topic.
		if existing, err := s.store.GetConceptBySlug(ctx, ownerID, slug); err == nil {
			if existing.Authorship == AuthorshipUserNote {
				slug = slug + "-concept"
			} else if topicID != "" {
				for _, tid := range existing.TopicIDs {
					if tid != "" {
						cl.topicIDs[tid] = struct{}{}
					}
				}
			}
		}

		clusterFacts := make([]FactRecord, 0, len(cl.factsByID))
		for _, f := range cl.factsByID {
			clusterFacts = append(clusterFacts, f)
		}
		slices.SortFunc(clusterFacts, func(a, b FactRecord) int {
			return cmp.Or(cmp.Compare(a.URL, b.URL), cmp.Compare(a.ID, b.ID))
		})

		factIDs := make([]string, 0, len(clusterFacts))
		contested := false
		for _, f := range clusterFacts {
			factIDs = append(factIDs, f.ID)
			if _, ok := contestedFacts[f.ID]; ok {
				contested = true
			}
		}

		sourceURLs := mapKeysSorted(cl.sourceURLs)
		topicIDs := mapKeysSorted(cl.topicIDs)
		independentTexts := len(sourceURLs)

		status := deriveEpistemicStatus(KindConcept, contested, independentTexts)
		openQuestions := autoOpenQuestions(title, contested, independentTexts)
		summary := buildClusterSummary(clusterFacts)
		body := buildClusterMarkdown(title, clusterFacts, contested)

		var rawTags []string
		for tn := range cl.topicNames {
			rawTags = append(rawTags, tn)
		}
		rawTags = append(rawTags, strings.Split(slug, "-")...)
		tags := filterConceptTags(rawTags)

		concept := Concept{
			OwnerID:          ownerID,
			Slug:             slug,
			Title:            title,
			Kind:             KindConcept,
			Summary:          summary,
			BodyMarkdown:     body,
			Authorship:       AuthorshipVerified,
			EpistemicStatus:  status,
			OpenQuestions:    openQuestions,
			Tags:             tags,
			SourceURLs:       sourceURLs,
			FactIDs:          factIDs,
			TopicIDs:         topicIDs,
			IndependentTexts: independentTexts,
			Contested:        contested,
			CreatedAt:        now,
			UpdatedAt:        now,
		}

		saved, created, err := s.store.UpsertConceptBySlug(ctx, concept)
		if err != nil {
			return BootstrapResult{}, err
		}
		if created {
			result.CreatedConcepts++
		} else {
			result.UpdatedConcepts++
		}

		compiled = append(compiled, saved)
		for _, fid := range factIDs {
			factToConcept[fid] = saved.ID
		}
	}

	// Build contradiction edges between distinct concepts.
	contradictPairs := make(map[[2]string]struct{})
	for _, c := range contradictions {
		idA, okA := factToConcept[c.FactA]
		idB, okB := factToConcept[c.FactB]
		if !okA || !okB || idA == idB {
			continue
		}
		pair := canonicalPair(idA, idB)
		if _, seen := contradictPairs[pair]; seen {
			continue
		}
		contradictPairs[pair] = struct{}{}

		_, created, err := s.store.UpsertEdge(ctx, Edge{
			OwnerID:       ownerID,
			FromConceptID: pair[0],
			ToConceptID:   pair[1],
			Relation:      RelRefutes,
			Rationale:     "Underlying facts directly contradict each other across indexed sources.",
			Authorship:    AuthorshipVerified,
			Confidence:    0.85,
			CreatedAt:     now,
		})
		if err != nil {
			return BootstrapResult{}, err
		}
		if created {
			result.CreatedEdges++
		}
	}

	// Build relates_to edges between distinct concepts sharing >=1 source URL.
	urlToConcepts := make(map[string][]string)
	for _, c := range compiled {
		for _, u := range c.SourceURLs {
			urlToConcepts[u] = append(urlToConcepts[u], c.ID)
		}
	}

	pairSharedURLs := make(map[[2]string][]string)
	sortedURLs := make([]string, 0, len(urlToConcepts))
	for u := range urlToConcepts {
		sortedURLs = append(sortedURLs, u)
	}
	slices.Sort(sortedURLs)

	for _, u := range sortedURLs {
		ids := urlToConcepts[u]
		if len(ids) < 2 {
			continue
		}
		slices.Sort(ids)
		for i := 0; i < len(ids); i++ {
			for j := i + 1; j < len(ids); j++ {
				pair := canonicalPair(ids[i], ids[j])
				if _, contradicted := contradictPairs[pair]; contradicted {
					continue
				}
				pairSharedURLs[pair] = append(pairSharedURLs[pair], u)
			}
		}
	}

	sharedPairs := make([][2]string, 0, len(pairSharedURLs))
	for p := range pairSharedURLs {
		sharedPairs = append(sharedPairs, p)
	}
	slices.SortFunc(sharedPairs, func(a, b [2]string) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	})

	for _, pair := range sharedPairs {
		urls := pairSharedURLs[pair]
		conf := float32(0.55 + 0.1*float64(min(len(urls)-1, 3)))
		rationale := fmt.Sprintf("Co-supported by %d shared indexed source(s), including %s.", len(urls), urls[0])
		_, created, err := s.store.UpsertEdge(ctx, Edge{
			OwnerID:       ownerID,
			FromConceptID: pair[0],
			ToConceptID:   pair[1],
			Relation:      RelRelatesTo,
			Rationale:     rationale,
			Authorship:    AuthorshipVerified,
			Confidence:    conf,
			CreatedAt:     now,
		})
		if err != nil {
			return BootstrapResult{}, err
		}
		if created {
			result.CreatedEdges++
		}
	}

	return result, nil
}

// CrystallizeTurn promotes a verified research thread turn into a durable
// Knowledge Concept linked to the turn's sources and topic.
func (s *Service) CrystallizeTurn(ctx context.Context, ownerID, threadID, turnID string) (Concept, error) {
	ownerID = strings.TrimSpace(ownerID)
	threadID = strings.TrimSpace(threadID)
	turnID = strings.TrimSpace(turnID)
	if ownerID == "" || threadID == "" || turnID == "" {
		return Concept{}, fmt.Errorf("%w: owner_id, thread_id, and turn_id are required", ErrInvalid)
	}
	if s.turns == nil {
		return Concept{}, fmt.Errorf("%w: turn source is not configured", ErrInvalid)
	}

	turn, err := s.turns.GetTurn(ctx, ownerID, threadID, turnID)
	if err != nil {
		return Concept{}, err
	}

	answerText := strings.TrimSpace(turn.AnswerText)
	if answerText == "" {
		return Concept{}, fmt.Errorf("%w: research turn has no answer text", ErrInvalid)
	}

	sourceURLs := normalizeStrings(turn.SourceURLs)
	if len(sourceURLs) == 0 {
		return Concept{}, ErrUngrounded
	}

	title := cleanTurnTitle(turn.Question, turn.ThreadTitle)
	slug := Slugify(title)
	if slug == "" {
		slug = "turn-" + Slugify(turn.ID)
	}

	if existing, err := s.store.GetConceptBySlug(ctx, ownerID, slug); err == nil && existing.Authorship == AuthorshipUserNote {
		slug = slug + "-verified"
	}

	independentTexts := len(sourceURLs)
	status := deriveEpistemicStatus(KindConcept, turn.HasConflicts, independentTexts)
	openQuestions := autoOpenQuestions(title, turn.HasConflicts, independentTexts)

	topicIDs := []string{}
	if tid := strings.TrimSpace(turn.TopicID); tid != "" {
		topicIDs = []string{tid}
	}

	now := s.now()
	concept := Concept{
		OwnerID:          ownerID,
		Slug:             slug,
		Title:            title,
		Kind:             KindConcept,
		Summary:          summarizeText(answerText, 300),
		BodyMarkdown:     answerText,
		Authorship:       AuthorshipVerified,
		EpistemicStatus:  status,
		OpenQuestions:    openQuestions,
		Tags:             normalizeTags(turn.Tags),
		SourceURLs:       sourceURLs,
		FactIDs:          []string{},
		TopicIDs:         topicIDs,
		IndependentTexts: independentTexts,
		Contested:        turn.HasConflicts,
		DriverName:       strings.TrimSpace(turn.DriverName),
		Model:            strings.TrimSpace(turn.Model),
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	saved, _, err := s.store.UpsertConceptBySlug(ctx, concept)
	if err != nil {
		return Concept{}, err
	}

	return saved, nil
}

func normalizeSubjectKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}

	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}

	cleaned := strings.TrimSpace(b.String())
	for _, prefix := range []string{"the ", "a ", "an "} {
		if strings.HasPrefix(cleaned, prefix) {
			cleaned = strings.TrimSpace(strings.TrimPrefix(cleaned, prefix))
			break
		}
	}

	if len([]rune(cleaned)) < 2 {
		return ""
	}

	words := strings.Fields(cleaned)
	for i, w := range words {
		words[i] = singularizeToken(w)
	}
	key := strings.Join(words, " ")

	if _, generic := genericSubjectKeys[key]; generic {
		return ""
	}
	return key
}

func singularizeToken(tok string) string {
	if len(tok) <= 4 || !strings.HasSuffix(tok, "s") {
		return tok
	}
	if strings.HasSuffix(tok, "ss") || strings.HasSuffix(tok, "us") ||
		strings.HasSuffix(tok, "is") || strings.HasSuffix(tok, "ics") {
		return tok
	}
	if strings.HasSuffix(tok, "ies") && len(tok) > 5 {
		return tok[:len(tok)-3] + "y"
	}
	return tok[:len(tok)-1]
}

func chooseClusterTitle(rawAbouts map[string]int, fallbackKey string) string {
	type cand struct {
		text  string
		count int
	}
	cands := make([]cand, 0, len(rawAbouts))
	for text, count := range rawAbouts {
		cands = append(cands, cand{text: strings.TrimSpace(text), count: count})
	}
	if len(cands) == 0 {
		return titleCase(fallbackKey)
	}

	slices.SortFunc(cands, func(a, b cand) int {
		return cmp.Or(
			cmp.Compare(b.count, a.count),
			cmp.Compare(boolRank(hasUppercase(a.text)), boolRank(hasUppercase(b.text))),
			cmp.Compare(len(a.text), len(b.text)),
			cmp.Compare(a.text, b.text),
		)
	})

	chosen := cands[0].text
	if !hasUppercase(chosen) {
		return titleCase(chosen)
	}
	return chosen
}

func boolRank(b bool) int {
	if b {
		return 0
	}
	return 1
}

func hasUppercase(s string) bool {
	for _, r := range s {
		if unicode.IsUpper(r) {
			return true
		}
	}
	return false
}

func titleCase(s string) string {
	words := strings.Fields(s)
	for i, w := range words {
		runes := []rune(w)
		if len(runes) == 0 {
			continue
		}
		runes[0] = unicode.ToUpper(runes[0])
		words[i] = string(runes)
	}
	return strings.Join(words, " ")
}

func buildClusterSummary(facts []FactRecord) string {
	if len(facts) == 0 {
		return ""
	}

	var (
		parts    []string
		seenURLs = make(map[string]struct{})
	)
	for _, f := range facts {
		claim := strings.TrimSpace(f.Claim)
		if claim == "" {
			continue
		}
		if _, dup := seenURLs[f.URL]; dup && len(parts) > 0 {
			continue
		}
		seenURLs[f.URL] = struct{}{}
		if !strings.HasSuffix(claim, ".") && !strings.HasSuffix(claim, "!") && !strings.HasSuffix(claim, "?") {
			claim += "."
		}
		parts = append(parts, claim)
		if len(parts) >= 2 {
			break
		}
	}

	return truncateRunes(strings.Join(parts, " "), 320)
}

func buildClusterMarkdown(title string, facts []FactRecord, contested bool) string {
	var b strings.Builder
	b.WriteString("## Evidence\n\n")

	seen := make(map[string]struct{}, len(facts))
	for _, f := range facts {
		claim := strings.TrimSpace(f.Claim)
		if claim == "" {
			continue
		}
		dedupKey := strings.ToLower(claim) + "|" + f.URL
		if _, ok := seen[dedupKey]; ok {
			continue
		}
		seen[dedupKey] = struct{}{}

		label := strings.TrimSpace(f.PageTitle)
		if label == "" {
			label = hostLabel(f.URL)
		}

		quote := strings.TrimSpace(f.Quote)
		if quote != "" {
			fmt.Fprintf(&b, "- %s — *%q* ([%s](%s))\n", claim, truncateRunes(quote, 220), label, f.URL)
		} else {
			fmt.Fprintf(&b, "- %s ([%s](%s))\n", claim, label, f.URL)
		}
	}

	if contested {
		fmt.Fprintf(&b, "\n## Contested Points\n\nSources contain conflicting claims regarding %s. Review linked contradicting concepts and underlying quotes.\n", title)
	}

	return strings.TrimSpace(b.String())
}

func deriveEpistemicStatus(kind string, contested bool, independentTexts int) string {
	if kind == KindUserNote {
		return StatusPersonal
	}
	if kind == KindQuestion {
		return StatusOpen
	}
	if contested {
		return StatusContested
	}
	if independentTexts <= 1 {
		return StatusThin
	}
	return StatusConsensus
}

func autoOpenQuestions(title string, contested bool, independentTexts int) []string {
	var out []string
	if contested {
		out = append(out, fmt.Sprintf("How can conflicting claims about %s be resolved across independent sources?", title))
	}
	if independentTexts <= 1 {
		out = append(out, fmt.Sprintf("What additional independent sources corroborate or challenge %s?", title))
	}
	if out == nil {
		return []string{}
	}
	return out
}

func filterConceptTags(raw []string) []string {
	norm := normalizeTags(raw)
	out := make([]string, 0, len(norm))
	for _, t := range norm {
		if len([]rune(t)) < 3 {
			continue
		}
		if _, generic := genericBridgeTokens[t]; generic {
			continue
		}
		out = append(out, t)
		if len(out) >= 10 {
			break
		}
	}
	return out
}

func cleanTurnTitle(question, threadTitle string) string {
	title := strings.TrimSpace(question)
	if title == "" {
		title = strings.TrimSpace(threadTitle)
	}
	if title == "" {
		return "Crystallized Research Concept"
	}
	title = strings.TrimRight(title, " \t\r\n?")
	if title == "" {
		return "Crystallized Research Concept"
	}
	return truncateRunes(title, 120)
}

func summarizeText(raw string, maxRunes int) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ""
	}
	if idx := strings.Index(cleaned, "\n\n"); idx > 0 {
		cleaned = strings.TrimSpace(cleaned[:idx])
	}
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	return truncateRunes(cleaned, maxRunes)
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return strings.TrimSpace(string(runes[:maxRunes-3])) + "..."
}

func hostLabel(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return rawURL
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

func mapKeysSorted(m map[string]struct{}) []string {
	if len(m) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
