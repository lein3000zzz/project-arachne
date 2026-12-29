package knowledge

import (
	"cmp"
	"context"
	"errors"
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
// With a topicID only concepts resting on that topic's facts are written, but
// from the facts of every topic: one topic's share of a concept would drop the
// sources, and the contradictions, it owes to the others.
//
// Claims the owner's agents submitted are clustered apart, into agent_verified
// concepts: the gate checks their quotes, not what an agent says they are about.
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

	// What agents' claims were compiled into is not theirs to change by further
	// claims once the owner accepted it as an answer.
	accepted, err := s.acceptedAnswers(ctx, ownerID)
	if err != nil {
		return BootstrapResult{}, err
	}

	inScope := make(map[string]struct{}, len(records))
	for _, rec := range records {
		inScope[rec.ID] = struct{}{}
	}
	if topicID != "" {
		if records, _, err = s.facts.ListActiveFacts(ctx, ownerID, ""); err != nil {
			return BootstrapResult{}, err
		}
	}

	type keptFact struct {
		rec        FactRecord
		subjectKey string
		bucket     string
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
				bucket:     fmt.Sprintf("%s|%v", key, rec.Submitted),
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
		_, kept := keptByID[id]
		if _, scoped := inScope[id]; scoped && !kept {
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
		submitted  bool
		scoped     bool
		rawAbouts  map[string]int
		factsByID  map[string]FactRecord
		topicIDs   map[string]struct{}
		topicNames map[string]struct{}
		sourceURLs map[string]struct{}
		vecSum     []float64
		vecCount   int
		centroid   []float64
	}

	newCluster := func(key string, submitted bool) *subjectCluster {
		return &subjectCluster{
			key:        key,
			submitted:  submitted,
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
		if _, scoped := inScope[kf.rec.ID]; scoped {
			cl.scoped = true
		}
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
		cl := bucketsByKey[kf.bucket]
		if cl == nil {
			cl = newCluster(kf.subjectKey, kf.rec.Submitted)
			bucketsByKey[kf.bucket] = cl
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
		ia := keyToIdx[kf.bucket]
		for _, peerID := range kf.rec.SameFactIDs {
			if peer, ok := keptByID[peerID]; ok && peer.rec.Submitted == kf.rec.Submitted {
				ib := keyToIdx[peer.bucket]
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
				if cl.submitted != b.submitted || len(cl.centroid) != len(b.centroid) {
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

	// Outside the topic only concepts it contradicts matter, as ends of an edge.
	opposesScope := func(cl *subjectCluster) bool {
		return slices.ContainsFunc(contradictions, func(c FactContradiction) bool {
			_, holdsA := cl.factsByID[c.FactA]
			_, holdsB := cl.factsByID[c.FactB]
			_, scopedA := inScope[c.FactA]
			_, scopedB := inScope[c.FactB]
			return holdsA && scopedB || holdsB && scopedA
		})
	}
	finalClusters = slices.DeleteFunc(finalClusters, func(cl *subjectCluster) bool { return !cl.scoped && !opposesScope(cl) })
	// Drawn facts first, so that a submitted claim never takes their slug.
	slices.SortFunc(finalClusters, func(a, b *subjectCluster) int {
		return cmp.Or(cmp.Compare(boolRank(!a.submitted), boolRank(!b.submitted)), cmp.Compare(a.key, b.key))
	})

	now := s.now()
	factToConcept := make(map[string]string, len(allFactIDs))
	conceptCentroid := make(map[string][]float64, len(finalClusters))
	conceptURLs := make(map[string][]string, len(finalClusters))
	verified := make(map[string]bool, len(finalClusters))
	compiled := make([]Concept, 0, len(finalClusters))

	standFor := func(c Concept, cl *subjectCluster) {
		if cl.scoped {
			compiled = append(compiled, c)
		}
		verified[c.ID] = c.Authorship == AuthorshipVerified
		conceptCentroid[c.ID] = cl.centroid
		conceptURLs[c.ID] = mapKeysSorted(cl.sourceURLs)
		for fid := range cl.factsByID {
			factToConcept[fid] = c.ID
		}
	}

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

		// Bootstrap rebuilds what it compiled itself, from facts of the same kind.
		// An agent's concept resting on the same evidence stands for these facts
		// as it is; anything else at the slug is stepped around.
		slug, existing, err := s.slugFor(ctx, ownerID, slug, "-concept", func(c Concept) bool {
			switch {
			case c.Authorship == AuthorshipVerified:
				return !cl.submitted && len(c.FactIDs) > 0
			case c.Authorship == AuthorshipUserNote:
				return false
			case c.DriverName == compiledMark:
				return cl.submitted
			default:
				return slices.ContainsFunc(c.FactIDs, func(id string) bool { _, ok := cl.factsByID[id]; return ok }) ||
					slices.ContainsFunc(c.SourceURLs, func(u string) bool { _, ok := cl.sourceURLs[u]; return ok })
			}
		})
		if err != nil {
			return BootstrapResult{}, err
		}
		agents := existing != nil && existing.Authorship == AuthorshipAgentVerified && (existing.DriverName != compiledMark || accepted[existing.ID])
		if existing != nil && (agents || !cl.scoped) {
			standFor(*existing, cl)
			continue
		}
		if !cl.scoped {
			continue
		}
		if existing != nil && topicID != "" {
			for _, tid := range existing.TopicIDs {
				if tid != "" {
					cl.topicIDs[tid] = struct{}{}
				}
			}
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
		if cl.submitted {
			concept.Authorship = AuthorshipAgentVerified
			concept.DriverName = compiledMark
			concept.Model = ExternalAgentName(clusterFacts[0].Model)
		}
		if existing != nil {
			keepAdded(&concept, *existing)
		}

		saved, created, err := s.store.UpsertConceptBySlug(ctx, concept)
		if errors.Is(err, ErrConflict) {
			// Edited this moment: theirs now, and the next run steps aside for it.
			continue
		}
		if err != nil {
			return BootstrapResult{}, err
		}
		if created {
			result.CreatedConcepts++
		} else {
			result.UpdatedConcepts++
		}

		standFor(saved, cl)
	}

	edges, err := s.store.ListEdges(ctx, ownerID)
	if err != nil {
		return BootstrapResult{}, err
	}
	taken := make(map[[3]string]bool)
	for _, e := range edges {
		if e.Authorship != AuthorshipVerified {
			taken[[3]string{e.FromConceptID, e.ToConceptID, e.Relation}] = true
		}
	}
	// link writes an edge, unless someone has drawn it in words of their own.
	link := func(pair [2]string, relation, rationale string, confidence float32) error {
		if taken[[3]string{pair[0], pair[1], relation}] {
			return nil
		}
		authorship := AuthorshipAgentVerified
		if verified[pair[0]] && verified[pair[1]] {
			authorship = AuthorshipVerified
		}
		_, created, err := s.store.UpsertEdge(ctx, Edge{
			OwnerID: ownerID, FromConceptID: pair[0], ToConceptID: pair[1], Relation: relation,
			Rationale: rationale, Authorship: authorship, Confidence: confidence, CreatedAt: now,
		})
		if created {
			result.CreatedEdges++
		}
		return err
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

		if err := link(pair, RelRefutes, "Underlying facts directly contradict each other across indexed sources.", 0.85); err != nil {
			return BootstrapResult{}, err
		}
	}

	// Build capped relates_to edges between distinct concepts sharing >=1 source URL,
	// preferring multi-page co-occurrence and higher embedding similarity over dense cliques.
	urlToConcepts := make(map[string][]string)
	for _, c := range compiled {
		for _, u := range conceptURLs[c.ID] {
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
		if err := link(cand.pair, RelRelatesTo, rationale, conf); err != nil {
			return BootstrapResult{}, err
		}
	}

	return result, nil
}

// keepAdded carries over what a user may add to a concept without making it
// theirs: tags, and questions other than the generated ones.
func keepAdded(rebuilt *Concept, existing Concept) {
	rebuilt.Tags = normalizeTags(append(slices.Clone(rebuilt.Tags), existing.Tags...))
	generated := autoOpenQuestions(existing.Title, true, 1)
	rebuilt.OpenQuestions = normalizeStrings(append(slices.Clone(rebuilt.OpenQuestions), without(existing.OpenQuestions, generated)...))
}

// slugFor finds the slug to write to, suffixing base until it is free or holds
// a concept that is ours to replace, and that concept if any.
func (s *Service) slugFor(ctx context.Context, ownerID, base, suffix string, ours func(Concept) bool) (string, *Concept, error) {
	slug := base
	for n := 1; ; n++ {
		existing, err := s.store.GetConceptBySlug(ctx, ownerID, slug)
		switch {
		case errors.Is(err, ErrNotFound):
			return slug, nil, nil
		case err != nil:
			return "", nil, err
		case ours(existing):
			return slug, &existing, nil
		}

		slug = base + suffix
		if n > 1 {
			slug = fmt.Sprintf("%s-%d", slug, n)
		}
	}
}

// CrystallizeTurn promotes a verified research thread turn into a durable
// Knowledge Concept linked to the turn's sources and topic. Only turns the
// server's own model wrote become verified; the rest are agent_verified.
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
	switch {
	case len(sourceURLs) == 0:
		return Concept{}, ErrUngrounded
	case turn.Weak || turn.Abstained:
		return Concept{}, fmt.Errorf("%w: the turn's sources did not clearly answer its question", ErrUngrounded)
	case !turn.Verified:
		return Concept{}, fmt.Errorf("%w: none of the turn's claims were verified", ErrUngrounded)
	}

	title := cleanTurnTitle(turn.Question, turn.ThreadTitle)
	slug := Slugify(title)
	if slug == "" {
		slug = "turn-" + Slugify(turn.ID)
	}
	independentTexts, err := s.independentTexts(ctx, sourceURLs)
	if err != nil {
		return Concept{}, err
	}
	status := deriveEpistemicStatus(KindConcept, turn.HasConflicts, independentTexts)
	openQuestions := autoOpenQuestions(title, turn.HasConflicts, independentTexts)

	topicIDs := normalizeStrings(append([]string{turn.TopicID}, turn.ScopeTopicIDs...))

	driverName, authorship := strings.TrimSpace(turn.DriverName), AuthorshipVerified
	if !turn.ByServer {
		driverName, authorship = ExternalAgentName(driverName), AuthorshipAgentVerified
	}

	// The same question crystallized before may be brought up to date: by the same
	// driver and from a source they share, as a short title alone may name two
	// questions. What facts were compiled into, or someone wrote or edited, is not
	// this turn's to replace. Nor is an answer the owner accepted, unless to say the
	// same again.
	accepted, err := s.acceptedAnswers(ctx, ownerID)
	if err != nil {
		return Concept{}, err
	}
	slug, existing, err := s.slugFor(ctx, ownerID, slug, "-verified", func(c Concept) bool {
		return (!accepted[c.ID] || c.BodyMarkdown == answerText) && c.Kind == KindConcept && c.Authorship == authorship && c.Title == title &&
			c.DriverName == driverName && slices.ContainsFunc(c.SourceURLs, func(u string) bool { return slices.Contains(sourceURLs, u) }) &&
			len(c.FactIDs) == 0 && c.Summary == summarizeText(c.BodyMarkdown, 300)
	})
	if err != nil {
		return Concept{}, err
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
	if existing != nil {
		keepAdded(&concept, *existing)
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
