package knowledge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type memoryStore struct {
	mu             sync.Mutex
	nextID         int
	concepts       map[string]Concept
	edges          map[string]Edge
	themes         []ThemeRecord
	themeRelations []ThemeRelation
	corpus         CorpusStats
	facts          []FactRecord
	contradictions []FactContradiction
	turns          map[string]TurnRecord
	validURLs      map[string]bool
	validFacts     map[string]bool
	verifyEnabled  bool
}

func newMemoryStore() *memoryStore {
	return &memoryStore{
		concepts:   make(map[string]Concept),
		edges:      make(map[string]Edge),
		turns:      make(map[string]TurnRecord),
		validURLs:  make(map[string]bool),
		validFacts: make(map[string]bool),
	}
}

func (m *memoryStore) genID(prefix string) string {
	m.nextID++
	return fmt.Sprintf("%s-%d", prefix, m.nextID)
}

func (m *memoryStore) CreateConcept(_ context.Context, c Concept) (Concept, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, existing := range m.concepts {
		if existing.OwnerID == c.OwnerID && existing.Slug == c.Slug {
			return Concept{}, ErrConflict
		}
	}
	if c.ID == "" {
		c.ID = m.genID("c")
	}
	m.concepts[c.ID] = cloneConcept(c)
	return cloneConcept(c), nil
}

func (m *memoryStore) UpsertConceptBySlug(_ context.Context, c Concept) (Concept, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for id, existing := range m.concepts {
		if existing.OwnerID == c.OwnerID && existing.Slug == c.Slug {
			c.ID = id
			c.CreatedAt = existing.CreatedAt
			m.concepts[id] = cloneConcept(c)
			return cloneConcept(c), false, nil
		}
	}
	if c.ID == "" {
		c.ID = m.genID("c")
	}
	m.concepts[c.ID] = cloneConcept(c)
	return cloneConcept(c), true, nil
}

func (m *memoryStore) GetConcept(_ context.Context, ownerID, conceptID string) (Concept, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	c, ok := m.concepts[conceptID]
	if !ok || c.OwnerID != ownerID {
		return Concept{}, ErrNotFound
	}
	return cloneConcept(c), nil
}

func (m *memoryStore) GetConceptBySlug(_ context.Context, ownerID, slug string) (Concept, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, c := range m.concepts {
		if c.OwnerID == ownerID && c.Slug == slug {
			return cloneConcept(c), nil
		}
	}
	return Concept{}, ErrNotFound
}

func (m *memoryStore) ListConcepts(_ context.Context, ownerID string, filter ListFilter) ([]Concept, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	q := strings.ToLower(strings.TrimSpace(filter.Query))
	var out []Concept
	for _, c := range m.concepts {
		if c.OwnerID != ownerID {
			continue
		}
		if filter.TopicID != "" && !slices.Contains(c.TopicIDs, filter.TopicID) {
			continue
		}
		if filter.Kind != "" && c.Kind != filter.Kind {
			continue
		}
		if filter.Authorship != "" && c.Authorship != filter.Authorship {
			continue
		}
		if filter.Status != "" && c.EpistemicStatus != filter.Status {
			continue
		}
		if q != "" {
			hay := strings.ToLower(c.Title + " " + c.Summary + " " + c.BodyMarkdown + " " + c.Slug)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, cloneConcept(c))
	}
	slices.SortFunc(out, func(a, b Concept) int {
		return strings.Compare(a.ID, b.ID)
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func (m *memoryStore) UpdateConcept(_ context.Context, c Concept) (Concept, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	existing, ok := m.concepts[c.ID]
	if !ok || existing.OwnerID != c.OwnerID {
		return Concept{}, ErrNotFound
	}
	m.concepts[c.ID] = cloneConcept(c)
	return cloneConcept(c), nil
}

func (m *memoryStore) DeleteConcept(_ context.Context, ownerID, conceptID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	c, ok := m.concepts[conceptID]
	if !ok || c.OwnerID != ownerID {
		return ErrNotFound
	}
	delete(m.concepts, conceptID)
	for eid, e := range m.edges {
		if e.FromConceptID == conceptID || e.ToConceptID == conceptID {
			delete(m.edges, eid)
		}
	}
	return nil
}

func (m *memoryStore) UpsertEdge(_ context.Context, e Edge) (Edge, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for id, existing := range m.edges {
		if existing.OwnerID == e.OwnerID &&
			existing.FromConceptID == e.FromConceptID &&
			existing.ToConceptID == e.ToConceptID &&
			existing.Relation == e.Relation {
			e.ID = id
			e.CreatedAt = existing.CreatedAt
			m.edges[id] = e
			return e, false, nil
		}
	}
	if e.ID == "" {
		e.ID = m.genID("e")
	}
	m.edges[e.ID] = e
	return e, true, nil
}

func (m *memoryStore) ListEdges(_ context.Context, ownerID string) ([]Edge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []Edge
	for _, e := range m.edges {
		if e.OwnerID == ownerID {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b Edge) int {
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (m *memoryStore) ListConceptEdges(_ context.Context, ownerID, conceptID string) ([]Edge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []Edge
	for _, e := range m.edges {
		if e.OwnerID == ownerID && (e.FromConceptID == conceptID || e.ToConceptID == conceptID) {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b Edge) int {
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (m *memoryStore) DeleteEdge(_ context.Context, ownerID, edgeID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	e, ok := m.edges[edgeID]
	if !ok || e.OwnerID != ownerID {
		return ErrNotFound
	}
	delete(m.edges, edgeID)
	return nil
}

func (m *memoryStore) ListThemes(_ context.Context, _ string) ([]ThemeRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.themes), nil
}

func (m *memoryStore) ListThemeRelations(_ context.Context, _ string) ([]ThemeRelation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.themeRelations), nil
}

func (m *memoryStore) CorpusStats(_ context.Context, _ string) (CorpusStats, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.corpus, nil
}

func (m *memoryStore) FactsByIDs(_ context.Context, _ string, factIDs []string) ([]FactEvidence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	wanted := make(map[string]struct{}, len(factIDs))
	for _, id := range factIDs {
		wanted[id] = struct{}{}
	}
	var out []FactEvidence
	seen := make(map[string]struct{})
	for _, f := range m.facts {
		if _, ok := wanted[f.ID]; !ok {
			continue
		}
		if _, dup := seen[f.ID]; dup {
			continue
		}
		seen[f.ID] = struct{}{}
		out = append(out, FactEvidence{
			ID:    f.ID,
			URL:   f.URL,
			Title: f.PageTitle,
			Claim: f.Claim,
			About: f.About,
			Quote: f.Quote,
			Model: f.Model,
		})
	}
	return out, nil
}

func (m *memoryStore) ListActiveFacts(_ context.Context, _, topicID string) ([]FactRecord, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	topics := make(map[string]struct{})
	var out []FactRecord
	for _, f := range m.facts {
		if topicID != "" && f.TopicID != topicID {
			continue
		}
		out = append(out, f)
		if f.TopicID != "" {
			topics[f.TopicID] = struct{}{}
		}
	}
	scanned := len(topics)
	if scanned == 0 && topicID == "" {
		scanned = len(m.themes)
	}
	return out, scanned, nil
}

func (m *memoryStore) ListContradictions(_ context.Context, factIDs []string) ([]FactContradiction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	inSet := make(map[string]struct{}, len(factIDs))
	for _, id := range factIDs {
		inSet[id] = struct{}{}
	}
	var out []FactContradiction
	for _, c := range m.contradictions {
		if _, okA := inSet[c.FactA]; okA {
			if _, okB := inSet[c.FactB]; okB {
				out = append(out, c)
			}
		}
	}
	return out, nil
}

func (m *memoryStore) GetTurn(_ context.Context, _, threadID, turnID string) (TurnRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.turns[threadID+":"+turnID]
	if !ok {
		return TurnRecord{}, ErrNotFound
	}
	return t, nil
}

func (m *memoryStore) VerifySources(_ context.Context, _ string, sourceURLs, factIDs []string) (int, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.verifyEnabled {
		return len(sourceURLs), len(factIDs), nil
	}
	uCount := 0
	for _, u := range sourceURLs {
		if m.validURLs[u] {
			uCount++
		}
	}
	fCount := 0
	for _, id := range factIDs {
		if m.validFacts[id] {
			fCount++
		}
	}
	return uCount, fCount, nil
}

func cloneConcept(c Concept) Concept {
	c.OpenQuestions = nonNilStrings(slices.Clone(c.OpenQuestions))
	c.Tags = nonNilStrings(slices.Clone(c.Tags))
	c.SourceURLs = nonNilStrings(slices.Clone(c.SourceURLs))
	c.FactIDs = nonNilStrings(slices.Clone(c.FactIDs))
	c.TopicIDs = nonNilStrings(slices.Clone(c.TopicIDs))
	return c
}

func TestConceptAuthorshipRules(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.verifyEnabled = true
	store.validURLs["https://example.org/paper-1"] = true
	store.validURLs["https://example.org/paper-2"] = true
	store.validFacts["fact-1"] = true

	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc := NewService(store, WithClock(func() time.Time { return fixedNow }))

	// 1. User notes can be created and edited freely with zero sources and personal status.
	note, err := svc.CreateConcept(ctx, "owner-1", ConceptInput{
		Title:        "My reading hunch",
		Kind:         KindUserNote,
		BodyMarkdown: "Investigate whether sleep spindles correlate with consolidation.",
		Tags:         []string{"#Sleep", "Working Memory"},
	})
	if err != nil {
		t.Fatalf("create user_note: %v", err)
	}
	if note.Authorship != AuthorshipUserNote {
		t.Fatalf("expected authorship %q, got %q", AuthorshipUserNote, note.Authorship)
	}
	if note.EpistemicStatus != StatusPersonal {
		t.Fatalf("expected status %q, got %q", StatusPersonal, note.EpistemicStatus)
	}

	newBody := "Updated personal note after reading chapter 4."
	updatedNote, err := svc.UpdateConcept(ctx, "owner-1", note.ID, ConceptUpdate{
		BodyMarkdown: &newBody,
	})
	if err != nil {
		t.Fatalf("update user_note: %v", err)
	}
	if updatedNote.BodyMarkdown != newBody || updatedNote.EpistemicStatus != StatusPersonal {
		t.Fatalf("unexpected updated note: %+v", updatedNote)
	}

	// 2. Verified concepts with zero sources/facts are rejected.
	_, err = svc.CreateConcept(ctx, "owner-1", ConceptInput{
		Title:      "Ungrounded Verified Claim",
		Kind:       KindConcept,
		Authorship: AuthorshipVerified,
	})
	if !errors.Is(err, ErrUngrounded) {
		t.Fatalf("expected ErrUngrounded for sourceless verified concept, got %v", err)
	}

	// 3. Agent-verified concept whose URL fails PageVerifier is rejected.
	_, err = svc.CreateConcept(ctx, "owner-1", ConceptInput{
		Title:      "Hallucinated URL Concept",
		Kind:       KindMechanism,
		Authorship: AuthorshipAgentVerified,
		SourceURLs: []string{"https://example.org/does-not-exist"},
	})
	if !errors.Is(err, ErrUngrounded) {
		t.Fatalf("expected ErrUngrounded for unverified source URL, got %v", err)
	}

	// 4. Question kind is permitted without sources and defaults to status "open".
	qConcept, err := svc.CreateConcept(ctx, "owner-1", ConceptInput{
		Title:      "Does spindle density predict recall in older adults?",
		Kind:       KindQuestion,
		Authorship: AuthorshipVerified,
	})
	if err != nil {
		t.Fatalf("create verified question: %v", err)
	}
	if qConcept.EpistemicStatus != StatusOpen {
		t.Fatalf("expected question status %q, got %q", StatusOpen, qConcept.EpistemicStatus)
	}

	// 5. Verified concept with valid sources succeeds and computes consensus status.
	verified, err := svc.CreateConcept(ctx, "owner-1", ConceptInput{
		Title:      "Sleep Spindle Consolidation",
		Kind:       KindMechanism,
		Authorship: AuthorshipVerified,
		SourceURLs: []string{"https://example.org/paper-1", "https://example.org/paper-2"},
		FactIDs:    []string{"fact-1"},
	})
	if err != nil {
		t.Fatalf("create verified concept: %v", err)
	}
	if verified.EpistemicStatus != StatusConsensus || verified.IndependentTexts != 2 {
		t.Fatalf("expected consensus with 2 texts, got status=%q texts=%d", verified.EpistemicStatus, verified.IndependentTexts)
	}

	// 6. Stripping all grounding from a verified concept on update is rejected.
	empty := []string{}
	_, err = svc.UpdateConcept(ctx, "owner-1", verified.ID, ConceptUpdate{
		SourceURLs: &empty,
		FactIDs:    &empty,
	})
	if !errors.Is(err, ErrUngrounded) {
		t.Fatalf("expected ErrUngrounded when stripping sources from verified concept, got %v", err)
	}
}

func TestBootstrapFromFacts(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.themes = []ThemeRecord{
		{ID: "t-bio", Name: "Biology"},
		{ID: "t-clinic", Name: "Clinical Trials"},
	}

	// Pre-create a user note to verify bootstrap does not clobber it if slug matches.
	_, err := store.CreateConcept(ctx, Concept{
		ID:              "note-1",
		OwnerID:         "owner-1",
		Slug:            "mrna-vaccine",
		Title:           "mRNA Vaccine",
		Kind:            KindUserNote,
		Authorship:      AuthorshipUserNote,
		EpistemicStatus: StatusPersonal,
		BodyMarkdown:    "Personal note",
	})
	if err != nil {
		t.Fatalf("seed user note: %v", err)
	}

	store.facts = []FactRecord{
		// Near-identical normalized subject across two topics ("mRNA vaccines" + "mRNA-vaccine")
		{
			ID: "f1", TopicID: "t-bio", TopicName: "Biology",
			URL: "https://journal.example/a", PageTitle: "Journal A",
			About: "mRNA vaccines", Claim: "Lipid nanoparticles deliver mRNA into host cells",
			Quote: "LNP formulations protect and deliver mRNA payloads into target cells.",
		},
		{
			ID: "f2", TopicID: "t-clinic", TopicName: "Clinical Trials",
			URL: "https://journal.example/b", PageTitle: "Journal B",
			About: "mRNA-vaccine", Claim: "Phase 3 trials showed >90% short-term efficacy",
			Quote: "Short-term efficacy exceeded ninety percent in randomized cohorts.",
		},
		// Second concept sharing source https://journal.example/b -> should link via relates_to
		{
			ID: "f3", TopicID: "t-clinic", TopicName: "Clinical Trials",
			URL: "https://journal.example/b", PageTitle: "Journal B",
			About: "Cold Chain Logistics", Claim: "Ultra-cold storage is required for stability",
			Quote: "Storage below -60C prevented degradation prior to lyophilized updates.",
		},
		// Third concept contradicting Cold Chain Logistics -> should link via refutes + contested
		{
			ID: "f4", TopicID: "t-bio", TopicName: "Biology",
			URL: "https://journal.example/c", PageTitle: "Journal C",
			About: "Lyophilized Formulations", Claim: "Freeze-dried formulations remain stable at refrigerator temperatures",
			Quote: "Lyophilized batches retained potency at 4C for twelve weeks.",
		},
		// Generic / empty subjects that must be skipped
		{
			ID: "f-skip-1", TopicID: "t-bio", TopicName: "Biology",
			URL: "https://journal.example/a", About: "", Claim: "Empty subject",
		},
		{
			ID: "f-skip-2", TopicID: "t-bio", TopicName: "Biology",
			URL: "https://journal.example/a", About: "General", Claim: "Generic subject",
		},
	}
	store.contradictions = []FactContradiction{
		{FactA: "f3", FactB: "f4"},
	}

	svc := NewService(store)

	res, err := svc.BootstrapFromFacts(ctx, "owner-1", "")
	if err != nil {
		t.Fatalf("BootstrapFromFacts: %v", err)
	}

	if res.TopicsScanned != 2 {
		t.Fatalf("expected 2 topics scanned, got %d", res.TopicsScanned)
	}
	if res.SkippedFacts != 2 {
		t.Fatalf("expected 2 skipped facts, got %d", res.SkippedFacts)
	}
	if res.CreatedConcepts != 3 || res.UpdatedConcepts != 0 {
		t.Fatalf("expected 3 created / 0 updated concepts, got %+v", res)
	}
	// Expected edges:
	// 1) Cold Chain Logistics <-> Lyophilized Formulations (refutes)
	// 2) mRNA Vaccine <-> Cold Chain Logistics (relates_to via shared journal.example/b)
	if res.CreatedEdges != 2 {
		t.Fatalf("expected 2 created edges, got %d", res.CreatedEdges)
	}

	// Verify personal user note was preserved untouched.
	note, err := store.GetConcept(ctx, "owner-1", "note-1")
	if err != nil || note.Authorship != AuthorshipUserNote || note.BodyMarkdown != "Personal note" {
		t.Fatalf("user note was clobbered: %+v err=%v", note, err)
	}

	concepts, err := svc.ListConcepts(ctx, "owner-1", ListFilter{Authorship: AuthorshipVerified})
	if err != nil {
		t.Fatalf("ListConcepts: %v", err)
	}
	if len(concepts) != 3 {
		t.Fatalf("expected 3 verified concepts, got %d", len(concepts))
	}

	byTitle := map[string]Concept{}
	for _, c := range concepts {
		byTitle[strings.ToLower(c.Title)] = c
	}

	mrna, ok := byTitle["mrna-vaccine"]
	if !ok {
		mrna, ok = byTitle["mrna vaccines"]
	}
	if !ok {
		t.Fatalf("missing clustered mRNA concept in %+v", concepts)
	}
	if len(mrna.TopicIDs) != 2 {
		t.Fatalf("expected mRNA concept linked to both topics, got %v", mrna.TopicIDs)
	}
	if mrna.EpistemicStatus != StatusConsensus || mrna.IndependentTexts != 2 || len(mrna.OpenQuestions) != 0 {
		t.Fatalf("expected consensus mRNA concept with 0 open questions, got status=%q texts=%d oq=%v",
			mrna.EpistemicStatus, mrna.IndependentTexts, mrna.OpenQuestions)
	}
	if !strings.Contains(mrna.BodyMarkdown, "Journal A") || !strings.Contains(mrna.BodyMarkdown, "https://journal.example/a") {
		t.Fatalf("expected quote-anchored markdown with source link, got:\n%s", mrna.BodyMarkdown)
	}

	cold := byTitle["cold chain logistics"]
	if !cold.Contested || cold.EpistemicStatus != StatusContested || len(cold.OpenQuestions) < 2 {
		t.Fatalf("expected contested + single-source open questions for cold chain, got %+v", cold)
	}

	edges, err := svc.ListEdges(ctx, "owner-1")
	if err != nil {
		t.Fatalf("ListEdges: %v", err)
	}
	rels := map[string]int{}
	for _, e := range edges {
		rels[e.Relation]++
	}
	if rels[RelRefutes] != 1 || rels[RelRelatesTo] != 1 {
		t.Fatalf("expected 1 refutes and 1 relates_to edge, got %+v", rels)
	}

	// Idempotency check: re-running creates 0 new concepts and 0 new edges.
	res2, err := svc.BootstrapFromFacts(ctx, "owner-1", "")
	if err != nil {
		t.Fatalf("second BootstrapFromFacts: %v", err)
	}
	if res2.CreatedConcepts != 0 || res2.UpdatedConcepts != 3 || res2.CreatedEdges != 0 {
		t.Fatalf("expected idempotent re-run (0 created, 3 updated, 0 edges), got %+v", res2)
	}
}

func TestCrystallizeTurn(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.turns["th-1:turn-1"] = TurnRecord{
		ID:           "turn-1",
		ThreadID:     "th-1",
		ThreadTitle:  "Memory Consolidation",
		TopicID:      "t-neuro",
		Question:     "How do slow oscillations gate hippocampal replay?",
		AnswerText:   "Slow oscillations coordinate thalamocortical spindles with hippocampal sharp-wave ripples [1][2].",
		DriverName:   "local-ollama",
		Model:        "qwen3:32b",
		SourceURLs:   []string{"https://neuro.example/1", "https://neuro.example/2"},
		HasConflicts: true,
		Tags:         []string{"neuroscience", "sleep"},
	}
	store.turns["th-1:turn-ungrounded"] = TurnRecord{
		ID:         "turn-ungrounded",
		ThreadID:   "th-1",
		Question:   "Speculative question?",
		AnswerText: "No indexed sources backed this turn.",
		SourceURLs: nil,
	}

	svc := NewService(store)

	concept, err := svc.CrystallizeTurn(ctx, "owner-1", "th-1", "turn-1")
	if err != nil {
		t.Fatalf("CrystallizeTurn: %v", err)
	}
	if concept.Authorship != AuthorshipVerified {
		t.Fatalf("expected authorship verified, got %q", concept.Authorship)
	}
	if concept.DriverName != "local-ollama" || concept.Model != "qwen3:32b" {
		t.Fatalf("expected driver/model preserved, got %q / %q", concept.DriverName, concept.Model)
	}
	if !concept.Contested || concept.EpistemicStatus != StatusContested {
		t.Fatalf("expected contested status from turn conflicts, got contested=%v status=%q", concept.Contested, concept.EpistemicStatus)
	}
	if len(concept.SourceURLs) != 2 || !slices.Equal(concept.TopicIDs, []string{"t-neuro"}) {
		t.Fatalf("unexpected sources/topics: urls=%v topics=%v", concept.SourceURLs, concept.TopicIDs)
	}
	if !strings.Contains(concept.BodyMarkdown, "sharp-wave ripples") {
		t.Fatalf("unexpected body_markdown: %q", concept.BodyMarkdown)
	}

	_, err = svc.CrystallizeTurn(ctx, "owner-1", "th-1", "turn-ungrounded")
	if !errors.Is(err, ErrUngrounded) {
		t.Fatalf("expected ErrUngrounded for sourceless turn, got %v", err)
	}
}

func TestDiscoverHiddenBridges(t *testing.T) {
	topicNames := map[string]string{
		"t-neuro": "Neuroscience",
		"t-ml":    "Machine Learning",
		"t-econ":  "Economics",
	}

	concepts := []Concept{
		// Bridge 1 (concept bridge): c-neuro-1 — c-mid — c-ml-1
		{ID: "c-neuro-1", Title: "Synaptic Consolidation", TopicIDs: []string{"t-neuro"}, IndependentTexts: 3},
		{ID: "c-mid", Title: "Spaced Replay", TopicIDs: []string{"t-neuro", "t-ml"}, IndependentTexts: 2},
		{ID: "c-ml-1", Title: "Catastrophic Forgetting", TopicIDs: []string{"t-ml"}, IndependentTexts: 4},
		// Already directly linked to c-neuro-1: must NOT appear as hidden bridge
		{ID: "c-ml-linked", Title: "Elastic Weight Consolidation", TopicIDs: []string{"t-ml"}, IndependentTexts: 2},
		// Same theme as c-neuro-1: must NOT appear as cross-theme bridge
		{ID: "c-neuro-2", Title: "Dendritic Spines", TopicIDs: []string{"t-neuro"}, IndependentTexts: 2},
		// Bridge 2 (source bridge): shares URL across t-neuro and t-econ
		{ID: "c-neuro-src", Title: "Dopamine Prediction Error", TopicIDs: []string{"t-neuro"}, SourceURLs: []string{"https://shared.example/rl-paper"}, IndependentTexts: 2},
		{ID: "c-econ-src", Title: "Temporal Discounting", TopicIDs: []string{"t-econ"}, SourceURLs: []string{"https://shared.example/rl-paper"}, IndependentTexts: 2},
		// Bridge 3 (shared_tag / lexical bridge): >=2 shared non-generic bridge terms across t-ml and t-econ
		{ID: "c-ml-tag", Title: "Mechanism Auction Learning", TopicIDs: []string{"t-ml"}, Tags: []string{"incentives", "equilibrium"}, IndependentTexts: 1},
		{ID: "c-econ-tag", Title: "Vickrey Auctions", TopicIDs: []string{"t-econ"}, Tags: []string{"incentives", "equilibrium"}, IndependentTexts: 2},
	}

	edges := []Edge{
		{ID: "e1", FromConceptID: "c-neuro-1", ToConceptID: "c-mid", Relation: RelEnables, Confidence: 0.9},
		{ID: "e2", FromConceptID: "c-mid", ToConceptID: "c-ml-1", Relation: RelRelatesTo, Confidence: 0.85},
		{ID: "e3", FromConceptID: "c-neuro-1", ToConceptID: "c-ml-linked", Relation: RelRelatesTo, Confidence: 0.9},
		{ID: "e4", FromConceptID: "c-mid", ToConceptID: "c-ml-linked", Relation: RelRelatesTo, Confidence: 0.9},
		{ID: "e5", FromConceptID: "c-mid", ToConceptID: "c-neuro-2", Relation: RelPartOf, Confidence: 0.8},
	}

	bridges := DiscoverHiddenBridges(concepts, edges, topicNames, 10)
	if len(bridges) < 3 {
		t.Fatalf("expected at least 3 hidden bridges, got %d: %+v", len(bridges), bridges)
	}

	var foundConcept, foundSource, foundTag bool
	for _, b := range bridges {
		// Never bridge two concepts in the same theme.
		if b.ThemeA == b.ThemeB {
			t.Fatalf("unexpected same-theme bridge: %+v", b)
		}
		// Never bridge already directly linked pair (c-neuro-1, c-ml-linked).
		p := canonicalPair(b.ConceptA.ID, b.ConceptB.ID)
		if p == canonicalPair("c-neuro-1", "c-ml-linked") {
			t.Fatalf("already-linked pair returned as hidden bridge: %+v", b)
		}
		if p == canonicalPair("c-neuro-1", "c-ml-1") && b.ViaKind == BridgeViaConcept && b.ViaConcept != nil && b.ViaConcept.ID == "c-mid" {
			foundConcept = true
		}
		if p == canonicalPair("c-neuro-src", "c-econ-src") && b.ViaKind == BridgeViaSource && b.ViaSource == "https://shared.example/rl-paper" {
			foundSource = true
		}
		if p == canonicalPair("c-ml-tag", "c-econ-tag") && b.ViaKind == BridgeViaSharedTag && len(b.SharedTags) >= 2 {
			foundTag = true
		}
	}

	if !foundConcept {
		t.Errorf("missing expected concept bridge between c-neuro-1 and c-ml-1; bridges=%+v", bridges)
	}
	if !foundSource {
		t.Errorf("missing expected source bridge between c-neuro-src and c-econ-src; bridges=%+v", bridges)
	}
	if !foundTag {
		t.Errorf("missing expected shared_tag bridge between c-ml-tag and c-econ-tag; bridges=%+v", bridges)
	}
	if bridges[0].ViaKind != BridgeViaConcept {
		t.Errorf("expected concept bridge to rank highest, got %+v", bridges[0])
	}
}

func TestFindShortestPathAndKeystones(t *testing.T) {
	concepts := []Concept{
		{ID: "a", Title: "Alpha", TopicIDs: []string{"t1"}, IndependentTexts: 1},
		{ID: "b", Title: "Beta", TopicIDs: []string{"t1"}, IndependentTexts: 2},
		{ID: "c", Title: "Gamma", TopicIDs: []string{"t2"}, IndependentTexts: 3},
		{ID: "d", Title: "Delta", TopicIDs: []string{"t3"}, IndependentTexts: 1},
		{ID: "z", Title: "Isolated", TopicIDs: []string{"t3"}, IndependentTexts: 1},
	}
	edges := []Edge{
		{ID: "e1", FromConceptID: "a", ToConceptID: "b", Relation: RelEnables},
		{ID: "e2", FromConceptID: "b", ToConceptID: "c", Relation: RelCauses},
		{ID: "e3", FromConceptID: "c", ToConceptID: "d", Relation: RelRelatesTo},
		{ID: "e4", FromConceptID: "a", ToConceptID: "c", Relation: RelRelatesTo}, // shortcut
	}

	// Direct path: a -> c (1 hop)
	direct := FindShortestPath(concepts, edges, "a", "c")
	if !direct.Found || direct.Hops != 1 || len(direct.Nodes) != 2 || len(direct.Edges) != 1 {
		t.Fatalf("unexpected direct path: %+v", direct)
	}

	// Multi-hop shortest path: a -> c -> d (2 hops, avoiding longer a -> b -> c -> d)
	multi := FindShortestPath(concepts, edges, "a", "d")
	if !multi.Found || multi.Hops != 2 {
		t.Fatalf("expected 2-hop path, got %+v", multi)
	}
	if multi.Nodes[0].ID != "a" || multi.Nodes[1].ID != "c" || multi.Nodes[2].ID != "d" {
		t.Fatalf("unexpected multi-hop nodes: %+v", multi.Nodes)
	}

	// Disconnected node
	none := FindShortestPath(concepts, edges, "a", "z")
	if none.Found || none.Hops != 0 || len(none.Nodes) != 0 {
		t.Fatalf("expected disconnected result, got %+v", none)
	}

	// Self path
	self := FindShortestPath(concepts, edges, "a", "a")
	if !self.Found || self.Hops != 0 || len(self.Nodes) != 1 {
		t.Fatalf("expected 0-hop self path, got %+v", self)
	}

	// Keystones: "c" has degree 3, all 3 cross-theme (t2<->t1, t2<->t1, t2<->t3), texts 3 -> score 3 + 6 + 3 = 12.
	keystones := RankKeystones(concepts, edges, 3)
	if len(keystones) != 3 || keystones[0].ID != "c" || keystones[0].Score != 12 {
		t.Fatalf("unexpected keystone ranking: %+v", keystones)
	}
}

func TestBuildOverviewIdeasGraphAndDetail(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.themes = []ThemeRecord{
		{
			ID: "t-root", Name: "Cognitive Science", Slug: "cognitive-science",
			Tags: []string{"cognition", "memory"}, SourceCount: 5, ClaimCount: 12,
			SourceURLs: []string{"https://ex.org/1", "https://ex.org/2"},
		},
		{
			ID: "t-neuro", Name: "Neurobiology", Slug: "neurobiology",
			Tags: []string{"memory", "synapse"}, SourceCount: 4, ClaimCount: 10, ContestedCount: 1,
			SourceURLs: []string{"https://ex.org/1", "https://ex.org/3"},
		},
		{
			ID: "t-ml", Name: "Neural Networks", Slug: "neural-networks",
			Tags: []string{"cognition", "memory"}, SourceCount: 6, ClaimCount: 15,
			SourceURLs: []string{"https://ex.org/1", "https://ex.org/2"},
		},
	}
	store.themeRelations = []ThemeRelation{
		{ParentID: "t-root", ChildID: "t-neuro", Relation: "parent_of"},
	}
	store.corpus = CorpusStats{Topics: 3, Sources: 10, Claims: 37}
	store.facts = []FactRecord{
		{ID: "f-100", TopicID: "t-neuro", URL: "https://ex.org/1", PageTitle: "Ex 1", Claim: "Replay strengthens synapses"},
	}

	svc := NewService(store)

	c1, err := svc.CreateConcept(ctx, "owner-1", ConceptInput{
		Title:         "Hippocampal Replay",
		Kind:          KindMechanism,
		Authorship:    AuthorshipVerified,
		SourceURLs:    []string{"https://ex.org/1", "https://ex.org/3"},
		FactIDs:       []string{"f-100"},
		TopicIDs:      []string{"t-neuro"},
		Tags:          []string{"replay", "consolidation"},
		Contested:     true,
		OpenQuestions: []string{"Does replay occur during quiet wakefulness in humans?"},
	})
	if err != nil {
		t.Fatalf("create c1: %v", err)
	}
	c2, err := svc.CreateConcept(ctx, "owner-1", ConceptInput{
		Title:      "Experience Replay Buffer",
		Kind:       KindConcept,
		Authorship: AuthorshipVerified,
		SourceURLs: []string{"https://ex.org/1", "https://ex.org/2"},
		TopicIDs:   []string{"t-ml"},
		Tags:       []string{"replay", "consolidation"},
	})
	if err != nil {
		t.Fatalf("create c2: %v", err)
	}
	note, err := svc.CreateConcept(ctx, "owner-1", ConceptInput{
		Title:        "Bridge Hypothesis Note",
		Kind:         KindUserNote,
		BodyMarkdown: "Both biological and RL replay mitigate forgetting.",
		TopicIDs:     []string{"t-root"},
	})
	if err != nil {
		t.Fatalf("create note: %v", err)
	}
	qNode, err := svc.CreateConcept(ctx, "owner-1", ConceptInput{
		Title:      "How should buffer prioritization mirror sharp-wave ripples?",
		Kind:       KindQuestion,
		Authorship: AuthorshipVerified,
		TopicIDs:   []string{"t-ml"},
	})
	if err != nil {
		t.Fatalf("create question concept: %v", err)
	}

	// Link note -> c1 and note -> c2, leaving c1 <-> c2 unlinked so Swanson ABC detects a hidden bridge!
	if _, err := svc.CreateEdge(ctx, "owner-1", EdgeInput{
		FromConceptID: note.ID,
		ToConceptID:   c1.ID,
		Relation:      RelRelatesTo,
		Rationale:     "Note examines biological replay.",
	}); err != nil {
		t.Fatalf("create edge 1: %v", err)
	}
	if _, err := svc.CreateEdge(ctx, "owner-1", EdgeInput{
		FromConceptID: note.ID,
		ToConceptID:   c2.ID,
		Relation:      RelEnables,
		Rationale:     "Note draws analogy to RL replay.",
	}); err != nil {
		t.Fatalf("create edge 2: %v", err)
	}

	// Verify GetConceptDetail
	detail, err := svc.GetConceptDetail(ctx, "owner-1", c1.ID)
	if err != nil {
		t.Fatalf("GetConceptDetail: %v", err)
	}
	if len(detail.Incoming) != 1 || detail.Incoming[0].Peer.ID != note.ID {
		t.Fatalf("expected 1 incoming edge from note, got %+v", detail.Incoming)
	}
	if len(detail.Topics) != 1 || detail.Topics[0].Name != "Neurobiology" {
		t.Fatalf("expected Neurobiology topic ref, got %+v", detail.Topics)
	}
	if len(detail.SupportingFacts) != 1 || detail.SupportingFacts[0].ID != "f-100" {
		t.Fatalf("expected 1 supporting fact, got %+v", detail.SupportingFacts)
	}

	// Verify BuildOverview
	ov, err := svc.BuildOverview(ctx, "owner-1")
	if err != nil {
		t.Fatalf("BuildOverview: %v", err)
	}
	if ov.Stats.Topics != 3 || ov.Stats.Sources != 10 || ov.Stats.Claims != 37 {
		t.Fatalf("unexpected corpus stats: %+v", ov.Stats)
	}
	if ov.Stats.Concepts != 3 || ov.Stats.UserNotes != 1 || ov.Stats.Relations != 2 {
		t.Fatalf("unexpected concept/note/relation stats: %+v", ov.Stats)
	}
	if ov.Stats.ContestedConcepts != 1 || ov.Stats.HiddenBridges == 0 || ov.Stats.OpenQuestions != 2 {
		t.Fatalf("unexpected epistemic overview stats: %+v", ov.Stats)
	}
	if len(ov.ThemeSuggestions) == 0 {
		t.Fatalf("expected theme overlap suggestion between Cognitive Science and Neural Networks")
	}

	var rootTheme, neuroTheme ThemeSummary
	for _, th := range ov.Themes {
		if th.ID == "t-root" {
			rootTheme = th
		}
		if th.ID == "t-neuro" {
			neuroTheme = th
		}
	}
	if !slices.Equal(rootTheme.ChildIDs, []string{"t-neuro"}) || !slices.Equal(neuroTheme.ParentIDs, []string{"t-root"}) {
		t.Fatalf("unexpected theme hierarchy: root=%+v neuro=%+v", rootTheme, neuroTheme)
	}

	// Verify BuildIdeasGraph
	graph, err := svc.BuildIdeasGraph(ctx, "owner-1")
	if err != nil {
		t.Fatalf("BuildIdeasGraph: %v", err)
	}
	if graph.Stats.Themes != 3 || graph.Stats.Concepts != 3 || graph.Stats.UserNotes != 1 || graph.Stats.Relations != 2 || graph.Stats.HiddenBridges == 0 || graph.Stats.Contested != 1 {
		t.Fatalf("unexpected IdeasGraph stats: %+v", graph.Stats)
	}
	if len(graph.Nodes) != 7 {
		t.Fatalf("expected 7 nodes (3 themes + 4 concepts/notes), got %d", len(graph.Nodes))
	}

	edgeKinds := map[string]int{}
	for _, e := range graph.Edges {
		edgeKinds[e.Kind]++
	}
	if edgeKinds[IdeaEdgeContainsTheme] != 1 || edgeKinds[IdeaEdgeInTheme] != 4 || edgeKinds[IdeaEdgeHiddenBridge] == 0 {
		t.Fatalf("missing expected edge kinds in IdeasGraph: %+v", edgeKinds)
	}
	if edgeKinds[RelRelatesTo] != 1 || edgeKinds[RelEnables] != 1 {
		t.Fatalf("missing typed concept relations in IdeasGraph: %+v", edgeKinds)
	}

	// Verify question concept is represented with kind "question"
	var sawQuestionNode bool
	for _, n := range graph.Nodes {
		if n.ID == qNode.ID && n.Kind == KindQuestion {
			sawQuestionNode = true
		}
	}
	if !sawQuestionNode {
		t.Fatalf("expected question node %q in IdeasGraph", qNode.ID)
	}

	// Verify Service.HiddenBridges and Service.FindPath end-to-end
	svcBridges, err := svc.HiddenBridges(ctx, "owner-1", 5)
	if err != nil || len(svcBridges) == 0 {
		t.Fatalf("Service.HiddenBridges: len=%d err=%v", len(svcBridges), err)
	}
	path, err := svc.FindPath(ctx, "owner-1", c1.ID, c2.ID)
	if err != nil || !path.Found || path.Hops != 2 {
		t.Fatalf("Service.FindPath: path=%+v err=%v", path, err)
	}
}

func TestEdgeValidationAndDeletion(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	svc := NewService(store)

	a, err := svc.CreateConcept(ctx, "owner-1", ConceptInput{Title: "Note A", Kind: KindUserNote})
	if err != nil {
		t.Fatalf("create a: %v", err)
	}
	b, err := svc.CreateConcept(ctx, "owner-1", ConceptInput{Title: "Note B", Kind: KindUserNote})
	if err != nil {
		t.Fatalf("create b: %v", err)
	}

	if _, err := svc.CreateEdge(ctx, "owner-1", EdgeInput{
		FromConceptID: a.ID, ToConceptID: a.ID, Relation: RelRelatesTo,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for self-edge, got %v", err)
	}

	if _, err := svc.CreateEdge(ctx, "owner-1", EdgeInput{
		FromConceptID: a.ID, ToConceptID: b.ID, Relation: "invented_rel",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for unknown relation, got %v", err)
	}

	edge, err := svc.CreateEdge(ctx, "owner-1", EdgeInput{
		FromConceptID: a.ID, ToConceptID: b.ID, Relation: RelDependsOn, Rationale: "B requires A",
	})
	if err != nil {
		t.Fatalf("create valid edge: %v", err)
	}

	if err := svc.DeleteEdge(ctx, "owner-1", edge.ID); err != nil {
		t.Fatalf("delete edge: %v", err)
	}
	if err := svc.DeleteEdge(ctx, "owner-1", edge.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting missing edge, got %v", err)
	}

	if err := svc.DeleteConcept(ctx, "owner-1", a.ID); err != nil {
		t.Fatalf("delete concept: %v", err)
	}
	if _, err := svc.GetConcept(ctx, "owner-1", a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}
