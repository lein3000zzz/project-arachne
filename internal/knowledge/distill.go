package knowledge

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"web-crawler/internal/copies"
)

const (
	clusterEmbeddingThreshold = 0.78
	maxClusterFacts           = 24
	maxSamePageNeighbors      = 3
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

	type keptFact struct {
		rec        FactRecord
		subjectKey string
		topicIDs   map[string]struct{}
		topicNames map[string]struct{}
		sameIDs    map[string]struct{}
	}

	keptByID := make(map[string]*keptFact)
	skippedIDs := make(map[string]struct{})

	for _, rec := range records {
		urlStr := strings.TrimSpace(rec.URL)
		if rec.ID == "" || urlStr == "" {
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

		rec.URL = urlStr
		kf := keptByID[rec.ID]
		if kf == nil {
			kf = &keptFact{
				rec:        rec,
				subjectKey: key,
				topicIDs:   make(map[string]struct{}),
				topicNames: make(map[string]struct{}),
				sameIDs:    make(map[string]struct{}),
			}
			keptByID[rec.ID] = kf
		} else {
			if len(kf.rec.Embedding) == 0 && len(rec.Embedding) > 0 {
				kf.rec.Embedding = rec.Embedding
			}
			if len(kf.rec.Sketch) == 0 && len(rec.Sketch) > 0 {
				kf.rec.Sketch = rec.Sketch
			}
		}

		if tid := strings.TrimSpace(rec.TopicID); tid != "" {
			kf.topicIDs[tid] = struct{}{}
		}
		if tname := strings.TrimSpace(rec.TopicName); tname != "" {
			kf.topicNames[tname] = struct{}{}
		}
		for _, peer := range rec.SameFactIDs {
			if peer = strings.TrimSpace(peer); peer != "" && peer != rec.ID {
				kf.sameIDs[peer] = struct{}{}
			}
		}
	}

	// Count only facts that were never assigned to any valid cluster.
	for id := range skippedIDs {
		if _, kept := keptByID[id]; !kept {
			result.SkippedFacts++
		}
	}

	if len(keptByID) == 0 {
		return result, nil
	}

	allFactIDs := make([]string, 0, len(keptByID))
	for id, kf := range keptByID {
		kf.rec.SameFactIDs = mapKeysSorted(kf.sameIDs)
		allFactIDs = append(allFactIDs, id)
	}
	slices.Sort(allFactIDs)

	type subjectCluster struct {
		key        string
		rawAbouts  map[string]int
		factsByID  map[string]FactRecord
		topicIDs   map[string]struct{}
		topicNames map[string]struct{}
		sourceURLs map[string]struct{}
		vecSum     []float64
		vecCount   int
		centroid   []float64
	}

	newCluster := func(key string) *subjectCluster {
		return &subjectCluster{
			key:        key,
			rawAbouts:  make(map[string]int),
			factsByID:  make(map[string]FactRecord),
			topicIDs:   make(map[string]struct{}),
			topicNames: make(map[string]struct{}),
			sourceURLs: make(map[string]struct{}),
		}
	}

	addFactToCluster := func(cl *subjectCluster, kf *keptFact) {
		if _, exists := cl.factsByID[kf.rec.ID]; exists {
			return
		}
		cl.factsByID[kf.rec.ID] = kf.rec
		if about := strings.TrimSpace(kf.rec.About); about != "" {
			cl.rawAbouts[about]++
		}
		for tid := range kf.topicIDs {
			cl.topicIDs[tid] = struct{}{}
		}
		for tname := range kf.topicNames {
			cl.topicNames[tname] = struct{}{}
		}
		cl.sourceURLs[kf.rec.URL] = struct{}{}

		if unit := normalizeVector(kf.rec.Embedding); len(unit) > 0 {
			if len(cl.vecSum) == 0 {
				cl.vecSum = make([]float64, len(unit))
			}
			if len(cl.vecSum) == len(unit) {
				for i, v := range unit {
					cl.vecSum[i] += v
				}
				cl.vecCount++
				cl.centroid = normalizeFloat64(cl.vecSum)
			}
		}
	}

	mergeClusterInto := func(dst, src *subjectCluster) {
		for _, f := range src.factsByID {
			kf := keptByID[f.ID]
			if kf != nil {
				addFactToCluster(dst, kf)
			}
		}
	}

	// Stage 1: exact normalized-about buckets, then union buckets connected by same-fact links.
	bucketsByKey := make(map[string]*subjectCluster)
	for _, id := range allFactIDs {
		kf := keptByID[id]
		cl := bucketsByKey[kf.subjectKey]
		if cl == nil {
			cl = newCluster(kf.subjectKey)
			bucketsByKey[kf.subjectKey] = cl
		}
		addFactToCluster(cl, kf)
	}

	bucketKeys := make([]string, 0, len(bucketsByKey))
	for k := range bucketsByKey {
		bucketKeys = append(bucketKeys, k)
	}
	slices.Sort(bucketKeys)

	keyToIdx := make(map[string]int, len(bucketKeys))
	for i, k := range bucketKeys {
		keyToIdx[k] = i
	}
	sameBucketUF := newDistillUF(len(bucketKeys))
	for _, id := range allFactIDs {
		kf := keptByID[id]
		ia := keyToIdx[kf.subjectKey]
		for _, peerID := range kf.rec.SameFactIDs {
			if peer, ok := keptByID[peerID]; ok {
				ib := keyToIdx[peer.subjectKey]
				if ia != ib {
					sameBucketUF.union(ia, ib)
				}
			}
		}
	}

	groupedBuckets := make(map[int]*subjectCluster, len(bucketKeys))
	for i, k := range bucketKeys {
		root := sameBucketUF.find(i)
		b := bucketsByKey[k]
		if groupedBuckets[root] == nil {
			groupedBuckets[root] = b
		} else {
			if b.key < groupedBuckets[root].key {
				groupedBuckets[root].key = b.key
			}
			mergeClusterInto(groupedBuckets[root], b)
		}
	}

	initialBuckets := make([]*subjectCluster, 0, len(groupedBuckets))
	for _, b := range groupedBuckets {
		initialBuckets = append(initialBuckets, b)
	}
	slices.SortFunc(initialBuckets, func(a, b *subjectCluster) int {
		return cmp.Or(cmp.Compare(len(b.factsByID), len(a.factsByID)), cmp.Compare(a.key, b.key))
	})

	// Stage 2: greedy centroid clustering merges semantically close buckets while keeping clusters cohesive.
	finalClusters := make([]*subjectCluster, 0, len(initialBuckets))
	for _, b := range initialBuckets {
		var (
			best    *subjectCluster
			bestSim float64
		)
		if len(b.centroid) > 0 {
			for _, cl := range finalClusters {
				if len(cl.centroid) != len(b.centroid) {
					continue
				}
				if len(cl.factsByID)+len(b.factsByID) > maxClusterFacts {
					continue
				}
				sim := cosineSimilarity(b.centroid, cl.centroid)
				if sim < clusterEmbeddingThreshold {
					continue
				}
				if best == nil || sim > bestSim || (sim == bestSim && cl.key < best.key) {
					best = cl
					bestSim = sim
				}
			}
		}
		if best != nil {
			mergeClusterInto(best, b)
		} else {
			finalClusters = append(finalClusters, b)
		}
	}

	slices.SortFunc(finalClusters, func(a, b *subjectCluster) int {
		return cmp.Compare(a.key, b.key)
	})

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

	now := s.now()
	factToConcept := make(map[string]string, len(allFactIDs))
	conceptCentroid := make(map[string][]float64, len(finalClusters))
	compiled := make([]Concept, 0, len(finalClusters))

	for _, cl := range finalClusters {
		title := chooseClusterTitle(cl.rawAbouts, cl.key)
		slug := Slugify(title)
		if slug == "" {
			slug = Slugify(cl.key)
		}
		if slug == "" {
			continue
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

		// Preserve personal user notes and agent-verified concepts on re-bootstrap,
		// and retain cross-topic memberships when bootstrapping a single topic.
		preservedAgent := false
		if existing, err := s.store.GetConceptBySlug(ctx, ownerID, slug); err == nil {
			switch existing.Authorship {
			case AuthorshipAgentVerified:
				compiled = append(compiled, existing)
				conceptCentroid[existing.ID] = cl.centroid
				for _, fid := range factIDs {
					factToConcept[fid] = existing.ID
				}
				preservedAgent = true
			case AuthorshipUserNote:
				slug = slug + "-concept"
				if existing2, err2 := s.store.GetConceptBySlug(ctx, ownerID, slug); err2 == nil {
					if existing2.Authorship == AuthorshipAgentVerified {
						compiled = append(compiled, existing2)
						conceptCentroid[existing2.ID] = cl.centroid
						for _, fid := range factIDs {
							factToConcept[fid] = existing2.ID
						}
						preservedAgent = true
					} else if topicID != "" {
						for _, tid := range existing2.TopicIDs {
							if tid != "" {
								cl.topicIDs[tid] = struct{}{}
							}
						}
					}
				}
			default:
				if topicID != "" {
					for _, tid := range existing.TopicIDs {
						if tid != "" {
							cl.topicIDs[tid] = struct{}{}
						}
					}
				}
			}
		}
		if preservedAgent {
			continue
		}

		sourceURLs := mapKeysSorted(cl.sourceURLs)
		topicIDs := mapKeysSorted(cl.topicIDs)
		independentTexts := corroboratedIndependentTexts(clusterFacts)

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
		conceptCentroid[saved.ID] = cl.centroid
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

	// Build capped relates_to edges between distinct concepts sharing >=1 source URL,
	// preferring multi-page co-occurrence and higher embedding similarity over dense cliques.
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
		slices.Sort(ids)
		ids = slices.Compact(ids)
		if len(ids) < 2 {
			continue
		}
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

	type relateCandidate struct {
		pair [2]string
		urls []string
		sim  float64
	}
	candidates := make([]relateCandidate, 0, len(pairSharedURLs))
	for p, urls := range pairSharedURLs {
		sim := cosineSimilarity(conceptCentroid[p[0]], conceptCentroid[p[1]])
		if sim < 0 {
			sim = 0
		}
		candidates = append(candidates, relateCandidate{pair: p, urls: urls, sim: sim})
	}
	slices.SortFunc(candidates, func(a, b relateCandidate) int {
		return cmp.Or(
			cmp.Compare(len(b.urls), len(a.urls)),
			cmp.Compare(b.sim, a.sim),
			cmp.Compare(a.pair[0], b.pair[0]),
			cmp.Compare(a.pair[1], b.pair[1]),
		)
	})

	samePageDeg := make(map[string]int, len(compiled))
	for _, cand := range candidates {
		if samePageDeg[cand.pair[0]] >= maxSamePageNeighbors || samePageDeg[cand.pair[1]] >= maxSamePageNeighbors {
			continue
		}
		samePageDeg[cand.pair[0]]++
		samePageDeg[cand.pair[1]]++

		conf := float32(0.55 + 0.1*float64(min(len(cand.urls)-1, 3)))
		rationale := fmt.Sprintf("Co-supported by %d shared indexed source(s), including %s.", len(cand.urls), cand.urls[0])
		_, created, err := s.store.UpsertEdge(ctx, Edge{
			OwnerID:       ownerID,
			FromConceptID: cand.pair[0],
			ToConceptID:   cand.pair[1],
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

	driverName := strings.TrimSpace(turn.DriverName)
	authorship := AuthorshipVerified
	if isExternalDriver(driverName) {
		authorship = AuthorshipAgentVerified
	}

	now := s.now()
	concept := Concept{
		OwnerID:          ownerID,
		Slug:             slug,
		Title:            title,
		Kind:             KindConcept,
		Summary:          summarizeText(answerText, 300),
		BodyMarkdown:     answerText,
		Authorship:       authorship,
		EpistemicStatus:  status,
		OpenQuestions:    openQuestions,
		Tags:             normalizeTags(turn.Tags),
		SourceURLs:       sourceURLs,
		FactIDs:          []string{},
		TopicIDs:         topicIDs,
		IndependentTexts: independentTexts,
		Contested:        turn.HasConflicts,
		DriverName:       driverName,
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
	keyCounts := make(map[string]int, len(rawAbouts))
	for text, count := range rawAbouts {
		k := normalizeSubjectKey(text)
		if k == "" {
			k = strings.ToLower(strings.TrimSpace(text))
		}
		keyCounts[k] += count
	}

	type cand struct {
		text     string
		keyCount int
		rawCount int
		runes    int
	}
	cands := make([]cand, 0, len(rawAbouts))
	for text, count := range rawAbouts {
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			continue
		}
		k := normalizeSubjectKey(trimmed)
		if k == "" {
			k = strings.ToLower(trimmed)
		}
		cands = append(cands, cand{
			text:     trimmed,
			keyCount: keyCounts[k],
			rawCount: count,
			runes:    len([]rune(trimmed)),
		})
	}
	if len(cands) == 0 {
		return titleCase(fallbackKey)
	}

	slices.SortFunc(cands, func(a, b cand) int {
		return cmp.Or(
			cmp.Compare(b.keyCount, a.keyCount),
			cmp.Compare(a.runes, b.runes),
			cmp.Compare(b.rawCount, a.rawCount),
			cmp.Compare(boolRank(hasUppercase(a.text)), boolRank(hasUppercase(b.text))),
			cmp.Compare(a.text, b.text),
		)
	})

	chosen := cands[0].text
	if !hasUppercase(chosen) {
		return titleCase(chosen)
	}
	return chosen
}

func isExternalDriver(driverName string) bool {
	d := strings.TrimSpace(driverName)
	return d != "" && !strings.EqualFold(d, "Server Default") && !strings.EqualFold(d, "server_default")
}

// corroboratedIndependentTexts returns the largest number of sketch/quote-independent
// texts corroborating any single claim within the cluster via explicit `same` links.
func corroboratedIndependentTexts(facts []FactRecord) int {
	if len(facts) == 0 {
		return 0
	}

	idxByID := make(map[string]int, len(facts))
	for i, f := range facts {
		idxByID[f.ID] = i
	}

	uf := newDistillUF(len(facts))
	for i, f := range facts {
		for _, peer := range f.SameFactIDs {
			if j, ok := idxByID[peer]; ok && i != j {
				uf.union(i, j)
			}
		}
	}

	components := make(map[int][]FactRecord, len(facts))
	for i, f := range facts {
		root := uf.find(i)
		components[root] = append(components[root], f)
	}

	best := 1
	for _, members := range components {
		if n := countIndependentFactTexts(members); n > best {
			best = n
		}
	}
	return best
}

func countIndependentFactTexts(facts []FactRecord) int {
	if len(facts) == 0 {
		return 0
	}

	uf := newDistillUF(len(facts))
	for i := range facts {
		for j := i + 1; j < len(facts); j++ {
			a, b := facts[i], facts[j]
			sameText := a.URL != "" && a.URL == b.URL
			if !sameText && len(a.Sketch) > 0 && len(b.Sketch) > 0 && copies.Same(a.Sketch, b.Sketch) {
				sameText = true
			}
			if sameText || (a.Quote != "" && b.Quote != "" && copies.SameWords(a.Quote, b.Quote)) {
				uf.union(i, j)
			}
		}
	}
	return uf.count()
}

func normalizeVector(v []float32) []float64 {
	if len(v) == 0 {
		return nil
	}
	var sumSq float64
	out := make([]float64, len(v))
	for i, x := range v {
		fx := float64(x)
		out[i] = fx
		sumSq += fx * fx
	}
	if sumSq == 0 || math.IsNaN(sumSq) || math.IsInf(sumSq, 0) {
		return nil
	}
	inv := 1.0 / math.Sqrt(sumSq)
	for i := range out {
		out[i] *= inv
	}
	return out
}

func normalizeFloat64(v []float64) []float64 {
	if len(v) == 0 {
		return nil
	}
	var sumSq float64
	for _, x := range v {
		sumSq += x * x
	}
	if sumSq == 0 || math.IsNaN(sumSq) || math.IsInf(sumSq, 0) {
		return nil
	}
	inv := 1.0 / math.Sqrt(sumSq)
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}

func cosineSimilarity(a, b []float64) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot float64
	for i := range a {
		dot += a[i] * b[i]
	}
	return dot
}

type distillUF []int

func newDistillUF(n int) distillUF {
	u := make(distillUF, n)
	for i := range u {
		u[i] = i
	}
	return u
}

func (u distillUF) find(i int) int {
	for u[i] != i {
		u[i] = u[u[i]]
		i = u[i]
	}
	return i
}

func (u distillUF) union(i, j int) {
	u[u.find(i)] = u.find(j)
}

func (u distillUF) count() int {
	n := 0
	for i := range u {
		if u.find(i) == i {
			n++
		}
	}
	return n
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
