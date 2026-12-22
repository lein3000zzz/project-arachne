package knowledge

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

type Option func(*Service)

func WithFactSource(src FactSource) Option {
	return func(s *Service) { s.facts = src }
}

func WithTurnSource(src TurnSource) Option {
	return func(s *Service) { s.turns = src }
}

func WithPageVerifier(v PageVerifier) Option {
	return func(s *Service) { s.verifier = v }
}

func WithClock(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.now = fn
		}
	}
}

type Service struct {
	store    KnowledgeStore
	facts    FactSource
	turns    TurnSource
	verifier PageVerifier
	now      func() time.Time
}

func NewService(store KnowledgeStore, opts ...Option) *Service {
	s := &Service{
		store: store,
		now:   func() time.Time { return time.Now().UTC() },
	}
	if fs, ok := store.(FactSource); ok {
		s.facts = fs
	}
	if ts, ok := store.(TurnSource); ok {
		s.turns = ts
	}
	if pv, ok := store.(PageVerifier); ok {
		s.verifier = pv
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func (s *Service) CreateConcept(ctx context.Context, ownerID string, in ConceptInput) (Concept, error) {
	ownerID = strings.TrimSpace(ownerID)
	title := strings.TrimSpace(in.Title)
	if ownerID == "" {
		return Concept{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if title == "" {
		return Concept{}, fmt.Errorf("%w: title is required", ErrInvalid)
	}

	kind := strings.TrimSpace(in.Kind)
	authorship := strings.TrimSpace(in.Authorship)

	if kind == "" {
		if authorship == AuthorshipUserNote {
			kind = KindUserNote
		} else {
			kind = KindConcept
		}
	}
	if !ValidKind(kind) {
		return Concept{}, fmt.Errorf("%w: unknown kind %q", ErrInvalid, kind)
	}

	if authorship == "" {
		if kind == KindUserNote {
			authorship = AuthorshipUserNote
		} else {
			authorship = AuthorshipVerified
		}
	}
	if !ValidAuthorship(authorship) {
		return Concept{}, fmt.Errorf("%w: unknown authorship %q", ErrInvalid, authorship)
	}

	// User notes can never claim verified authorship, and verified entries cannot be kind user_note.
	if kind == KindUserNote || authorship == AuthorshipUserNote {
		authorship = AuthorshipUserNote
	}

	sourceURLs := normalizeStrings(in.SourceURLs)
	factIDs := normalizeStrings(in.FactIDs)
	topicIDs := normalizeStrings(in.TopicIDs)
	tags := normalizeTags(in.Tags)
	openQuestions := normalizeStrings(in.OpenQuestions)

	independentTexts := in.IndependentTexts
	if independentTexts <= 0 {
		independentTexts = len(sourceURLs)
	}

	status := strings.TrimSpace(in.EpistemicStatus)
	if authorship == AuthorshipUserNote {
		status = StatusPersonal
	} else {
		if err := s.enforceGrounded(ctx, ownerID, kind, sourceURLs, factIDs); err != nil {
			return Concept{}, err
		}
		if status == "" {
			status = deriveEpistemicStatus(kind, in.Contested, independentTexts)
		}
		if !ValidStatus(status) || status == StatusPersonal {
			return Concept{}, fmt.Errorf("%w: invalid epistemic_status %q for %s concept", ErrInvalid, status, authorship)
		}
	}

	slug := Slugify(in.Slug)
	if slug == "" {
		slug = Slugify(title)
	}
	if slug == "" {
		return Concept{}, fmt.Errorf("%w: title must contain alphanumeric characters", ErrInvalid)
	}

	now := s.now()
	c := Concept{
		OwnerID:          ownerID,
		Slug:             slug,
		Title:            title,
		Kind:             kind,
		Summary:          strings.TrimSpace(in.Summary),
		BodyMarkdown:     strings.TrimSpace(in.BodyMarkdown),
		Authorship:       authorship,
		EpistemicStatus:  status,
		OpenQuestions:    openQuestions,
		Tags:             tags,
		SourceURLs:       sourceURLs,
		FactIDs:          factIDs,
		TopicIDs:         topicIDs,
		IndependentTexts: independentTexts,
		Contested:        in.Contested,
		DriverName:       strings.TrimSpace(in.DriverName),
		Model:            strings.TrimSpace(in.Model),
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	return s.store.CreateConcept(ctx, c)
}

func (s *Service) UpdateConcept(ctx context.Context, ownerID, conceptID string, upd ConceptUpdate) (Concept, error) {
	ownerID = strings.TrimSpace(ownerID)
	conceptID = strings.TrimSpace(conceptID)
	if ownerID == "" || conceptID == "" {
		return Concept{}, fmt.Errorf("%w: owner_id and concept_id are required", ErrInvalid)
	}

	existing, err := s.store.GetConcept(ctx, ownerID, conceptID)
	if err != nil {
		return Concept{}, err
	}

	sourcesChanged := false

	if upd.Title != nil {
		title := strings.TrimSpace(*upd.Title)
		if title == "" {
			return Concept{}, fmt.Errorf("%w: title cannot be empty", ErrInvalid)
		}
		existing.Title = title
	}
	if upd.Kind != nil {
		kind := strings.TrimSpace(*upd.Kind)
		if !ValidKind(kind) {
			return Concept{}, fmt.Errorf("%w: unknown kind %q", ErrInvalid, kind)
		}
		if existing.Authorship != AuthorshipUserNote && kind == KindUserNote {
			existing.Authorship = AuthorshipUserNote
		}
		existing.Kind = kind
	}
	if upd.Summary != nil {
		existing.Summary = strings.TrimSpace(*upd.Summary)
	}
	if upd.BodyMarkdown != nil {
		existing.BodyMarkdown = strings.TrimSpace(*upd.BodyMarkdown)
	}
	if upd.OpenQuestions != nil {
		existing.OpenQuestions = normalizeStrings(*upd.OpenQuestions)
	}
	if upd.Tags != nil {
		existing.Tags = normalizeTags(*upd.Tags)
	}
	if upd.SourceURLs != nil {
		existing.SourceURLs = normalizeStrings(*upd.SourceURLs)
		sourcesChanged = true
	}
	if upd.FactIDs != nil {
		existing.FactIDs = normalizeStrings(*upd.FactIDs)
		sourcesChanged = true
	}
	if upd.TopicIDs != nil {
		existing.TopicIDs = normalizeStrings(*upd.TopicIDs)
	}
	if upd.Contested != nil {
		existing.Contested = *upd.Contested
	}
	if upd.IndependentTexts != nil {
		existing.IndependentTexts = max(0, *upd.IndependentTexts)
	} else if sourcesChanged {
		existing.IndependentTexts = len(existing.SourceURLs)
	}

	if existing.Authorship == AuthorshipUserNote {
		existing.EpistemicStatus = StatusPersonal
	} else {
		if err := s.enforceGrounded(ctx, ownerID, existing.Kind, existing.SourceURLs, existing.FactIDs); err != nil {
			return Concept{}, err
		}
		if upd.EpistemicStatus != nil {
			status := strings.TrimSpace(*upd.EpistemicStatus)
			if !ValidStatus(status) || status == StatusPersonal {
				return Concept{}, fmt.Errorf("%w: invalid epistemic_status %q", ErrInvalid, status)
			}
			existing.EpistemicStatus = status
		} else if upd.Contested != nil || sourcesChanged {
			existing.EpistemicStatus = deriveEpistemicStatus(existing.Kind, existing.Contested, existing.IndependentTexts)
		}
	}

	existing.UpdatedAt = s.now()
	return s.store.UpdateConcept(ctx, existing)
}

func (s *Service) enforceGrounded(ctx context.Context, ownerID, kind string, sourceURLs, factIDs []string) error {
	if kind == KindQuestion && len(sourceURLs) == 0 && len(factIDs) == 0 {
		return nil
	}
	if len(sourceURLs) == 0 && len(factIDs) == 0 {
		return ErrUngrounded
	}
	if s.verifier != nil {
		validURLs, validFacts, err := s.verifier.VerifySources(ctx, ownerID, sourceURLs, factIDs)
		if err != nil {
			return err
		}
		if validURLs != len(sourceURLs) || validFacts != len(factIDs) {
			return ErrUngrounded
		}
	}
	return nil
}

func (s *Service) GetConcept(ctx context.Context, ownerID, conceptID string) (Concept, error) {
	ownerID = strings.TrimSpace(ownerID)
	conceptID = strings.TrimSpace(conceptID)
	if ownerID == "" || conceptID == "" {
		return Concept{}, fmt.Errorf("%w: owner_id and concept_id are required", ErrInvalid)
	}
	return s.store.GetConcept(ctx, ownerID, conceptID)
}

func (s *Service) GetConceptDetail(ctx context.Context, ownerID, conceptID string) (ConceptDetail, error) {
	concept, err := s.GetConcept(ctx, ownerID, conceptID)
	if err != nil {
		return ConceptDetail{}, err
	}

	edges, err := s.store.ListConceptEdges(ctx, ownerID, concept.ID)
	if err != nil {
		return ConceptDetail{}, err
	}

	allConcepts, err := s.store.ListConcepts(ctx, ownerID, ListFilter{})
	if err != nil {
		return ConceptDetail{}, err
	}
	byID := make(map[string]Concept, len(allConcepts))
	for _, c := range allConcepts {
		byID[c.ID] = c
	}

	allEdges, err := s.store.ListEdges(ctx, ownerID)
	if err != nil {
		return ConceptDetail{}, err
	}
	degree := make(map[string]int, len(byID))
	for _, e := range allEdges {
		degree[e.FromConceptID]++
		degree[e.ToConceptID]++
	}

	incoming := []EdgeWithPeer{}
	outgoing := []EdgeWithPeer{}
	for _, e := range edges {
		if e.FromConceptID == concept.ID {
			if peer, ok := byID[e.ToConceptID]; ok {
				outgoing = append(outgoing, EdgeWithPeer{
					Edge: e,
					Peer: conceptSummary(peer, degree[peer.ID], 0),
				})
			}
		} else if e.ToConceptID == concept.ID {
			if peer, ok := byID[e.FromConceptID]; ok {
				incoming = append(incoming, EdgeWithPeer{
					Edge: e,
					Peer: conceptSummary(peer, degree[peer.ID], 0),
				})
			}
		}
	}

	themes, err := s.store.ListThemes(ctx, ownerID)
	if err != nil {
		return ConceptDetail{}, err
	}
	themeByID := make(map[string]ThemeRecord, len(themes))
	for _, t := range themes {
		themeByID[t.ID] = t
	}

	topics := make([]TopicRef, 0, len(concept.TopicIDs))
	for _, tid := range concept.TopicIDs {
		if t, ok := themeByID[tid]; ok {
			topics = append(topics, TopicRef{ID: t.ID, Name: t.Name, Slug: t.Slug})
		}
	}

	supportingFacts := []FactEvidence{}
	if len(concept.FactIDs) > 0 {
		facts, err := s.store.FactsByIDs(ctx, ownerID, concept.FactIDs)
		if err != nil {
			return ConceptDetail{}, err
		}
		if facts != nil {
			supportingFacts = facts
		}
	}

	return ConceptDetail{
		Concept:         concept,
		Incoming:        incoming,
		Outgoing:        outgoing,
		Topics:          topics,
		SupportingFacts: supportingFacts,
	}, nil
}

func (s *Service) ListConcepts(ctx context.Context, ownerID string, filter ListFilter) ([]Concept, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if filter.Kind != "" && !ValidKind(filter.Kind) {
		return nil, fmt.Errorf("%w: unknown kind %q", ErrInvalid, filter.Kind)
	}
	if filter.Authorship != "" && !ValidAuthorship(filter.Authorship) {
		return nil, fmt.Errorf("%w: unknown authorship %q", ErrInvalid, filter.Authorship)
	}
	if filter.Status != "" && !ValidStatus(filter.Status) {
		return nil, fmt.Errorf("%w: unknown status %q", ErrInvalid, filter.Status)
	}

	items, err := s.store.ListConcepts(ctx, ownerID, filter)
	if err != nil {
		return nil, err
	}
	if items == nil {
		return []Concept{}, nil
	}
	return items, nil
}

func (s *Service) DeleteConcept(ctx context.Context, ownerID, conceptID string) error {
	ownerID = strings.TrimSpace(ownerID)
	conceptID = strings.TrimSpace(conceptID)
	if ownerID == "" || conceptID == "" {
		return fmt.Errorf("%w: owner_id and concept_id are required", ErrInvalid)
	}
	return s.store.DeleteConcept(ctx, ownerID, conceptID)
}

func (s *Service) CreateEdge(ctx context.Context, ownerID string, in EdgeInput) (Edge, error) {
	ownerID = strings.TrimSpace(ownerID)
	fromID := strings.TrimSpace(in.FromConceptID)
	toID := strings.TrimSpace(in.ToConceptID)
	rel := strings.TrimSpace(in.Relation)

	if ownerID == "" || fromID == "" || toID == "" {
		return Edge{}, fmt.Errorf("%w: owner_id, from_concept_id, and to_concept_id are required", ErrInvalid)
	}
	if fromID == toID {
		return Edge{}, fmt.Errorf("%w: self-referential edge is not allowed", ErrInvalid)
	}
	if !ValidRelation(rel) {
		return Edge{}, fmt.Errorf("%w: unknown relation %q", ErrInvalid, rel)
	}

	authorship := strings.TrimSpace(in.Authorship)
	if authorship == "" {
		authorship = AuthorshipUserNote
	}
	if !ValidAuthorship(authorship) {
		return Edge{}, fmt.Errorf("%w: unknown authorship %q", ErrInvalid, authorship)
	}

	conf := in.Confidence
	if conf <= 0 {
		conf = 1.0
	} else if conf > 1 {
		conf = 1.0
	}

	if _, err := s.store.GetConcept(ctx, ownerID, fromID); err != nil {
		return Edge{}, err
	}
	if _, err := s.store.GetConcept(ctx, ownerID, toID); err != nil {
		return Edge{}, err
	}

	edge, _, err := s.store.UpsertEdge(ctx, Edge{
		OwnerID:       ownerID,
		FromConceptID: fromID,
		ToConceptID:   toID,
		Relation:      rel,
		Rationale:     strings.TrimSpace(in.Rationale),
		Authorship:    authorship,
		Confidence:    conf,
		CreatedAt:     s.now(),
	})
	return edge, err
}

func (s *Service) ListEdges(ctx context.Context, ownerID string) ([]Edge, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	edges, err := s.store.ListEdges(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	if edges == nil {
		return []Edge{}, nil
	}
	return edges, nil
}

func (s *Service) DeleteEdge(ctx context.Context, ownerID, edgeID string) error {
	ownerID = strings.TrimSpace(ownerID)
	edgeID = strings.TrimSpace(edgeID)
	if ownerID == "" || edgeID == "" {
		return fmt.Errorf("%w: owner_id and edge_id are required", ErrInvalid)
	}
	return s.store.DeleteEdge(ctx, ownerID, edgeID)
}

func (s *Service) HiddenBridges(ctx context.Context, ownerID string, maxResults int) ([]HiddenBridge, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	concepts, err := s.store.ListConcepts(ctx, ownerID, ListFilter{})
	if err != nil {
		return nil, err
	}
	edges, err := s.store.ListEdges(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	themes, err := s.store.ListThemes(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	topicNames := make(map[string]string, len(themes))
	for _, t := range themes {
		topicNames[t.ID] = t.Name
	}

	return DiscoverHiddenBridges(concepts, edges, topicNames, maxResults), nil
}

func (s *Service) FindPath(ctx context.Context, ownerID, fromID, toID string) (PathResult, error) {
	ownerID = strings.TrimSpace(ownerID)
	fromID = strings.TrimSpace(fromID)
	toID = strings.TrimSpace(toID)
	if ownerID == "" || fromID == "" || toID == "" {
		return PathResult{}, fmt.Errorf("%w: owner_id, from_id, and to_id are required", ErrInvalid)
	}

	concepts, err := s.store.ListConcepts(ctx, ownerID, ListFilter{})
	if err != nil {
		return PathResult{}, err
	}
	edges, err := s.store.ListEdges(ctx, ownerID)
	if err != nil {
		return PathResult{}, err
	}

	return FindShortestPath(concepts, edges, fromID, toID), nil
}

// BuildOverview compiles a lightweight Atlas overview combining themes,
// hierarchy relations, keystones, hidden bridges, contested ideas, and open questions.
func (s *Service) BuildOverview(ctx context.Context, ownerID string) (Overview, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return Overview{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	themes, err := s.store.ListThemes(ctx, ownerID)
	if err != nil {
		return Overview{}, err
	}
	themeRels, err := s.store.ListThemeRelations(ctx, ownerID)
	if err != nil {
		return Overview{}, err
	}
	concepts, err := s.store.ListConcepts(ctx, ownerID, ListFilter{})
	if err != nil {
		return Overview{}, err
	}
	edges, err := s.store.ListEdges(ctx, ownerID)
	if err != nil {
		return Overview{}, err
	}
	corpus, err := s.store.CorpusStats(ctx, ownerID)
	if err != nil {
		return Overview{}, err
	}

	topicNames := make(map[string]string, len(themes))
	for _, t := range themes {
		topicNames[t.ID] = t.Name
	}

	parentsByTheme := make(map[string][]string, len(themes))
	childrenByTheme := make(map[string][]string, len(themes))
	linkedThemePairs := make(map[[2]string]struct{}, len(themeRels))
	for _, rel := range themeRels {
		if rel.ParentID == "" || rel.ChildID == "" || rel.ParentID == rel.ChildID {
			continue
		}
		if !slices.Contains(childrenByTheme[rel.ParentID], rel.ChildID) {
			childrenByTheme[rel.ParentID] = append(childrenByTheme[rel.ParentID], rel.ChildID)
		}
		if !slices.Contains(parentsByTheme[rel.ChildID], rel.ParentID) {
			parentsByTheme[rel.ChildID] = append(parentsByTheme[rel.ChildID], rel.ParentID)
		}
		linkedThemePairs[canonicalPair(rel.ParentID, rel.ChildID)] = struct{}{}
	}

	degree := make(map[string]int, len(concepts))
	for _, e := range edges {
		degree[e.FromConceptID]++
		degree[e.ToConceptID]++
	}

	conceptCountByTheme := make(map[string]int, len(themes))
	contestedCountByTheme := make(map[string]int, len(themes))
	themeConceptSets := make(map[string]map[string]struct{}, len(themes))

	var (
		verifiedCount int
		userNoteCount int
		contestedList = []ConceptSummary{}
		openQuestions = []OpenQuestionItem{}
		seenQuestions = make(map[string]struct{})
	)

	for _, c := range concepts {
		if c.Authorship == AuthorshipUserNote || c.Kind == KindUserNote {
			userNoteCount++
		} else {
			verifiedCount++
		}

		isContested := c.Contested || c.EpistemicStatus == StatusContested
		if isContested {
			contestedList = append(contestedList, conceptSummary(c, degree[c.ID], 0))
		}

		for _, tid := range c.TopicIDs {
			conceptCountByTheme[tid]++
			if isContested {
				contestedCountByTheme[tid]++
			}
			if themeConceptSets[tid] == nil {
				themeConceptSets[tid] = make(map[string]struct{})
			}
			themeConceptSets[tid][c.ID] = struct{}{}
		}

		themeName := primaryThemeName(c.TopicIDs, topicNames)
		addQuestion := func(q string) {
			q = strings.TrimSpace(q)
			if q == "" {
				return
			}
			dedup := c.ID + "|" + strings.ToLower(q)
			if _, seen := seenQuestions[dedup]; seen {
				return
			}
			seenQuestions[dedup] = struct{}{}
			openQuestions = append(openQuestions, OpenQuestionItem{
				Question:     q,
				ConceptID:    c.ID,
				ConceptTitle: c.Title,
				ThemeName:    themeName,
			})
		}

		for _, q := range c.OpenQuestions {
			addQuestion(q)
		}
		if c.Kind == KindQuestion && len(c.OpenQuestions) == 0 {
			addQuestion(c.Title)
		}
	}

	slices.SortFunc(contestedList, func(a, b ConceptSummary) int {
		return cmp.Or(cmp.Compare(b.Degree, a.Degree), cmp.Compare(a.Title, b.Title), cmp.Compare(a.ID, b.ID))
	})

	slices.SortFunc(openQuestions, func(a, b OpenQuestionItem) int {
		return cmp.Or(cmp.Compare(a.ThemeName, b.ThemeName), cmp.Compare(a.ConceptTitle, b.ConceptTitle), cmp.Compare(a.Question, b.Question))
	})

	themeSummaries := make([]ThemeSummary, 0, len(themes))
	for _, t := range themes {
		pids := parentsByTheme[t.ID]
		slices.Sort(pids)
		cids := childrenByTheme[t.ID]
		slices.Sort(cids)

		themeSummaries = append(themeSummaries, ThemeSummary{
			ID:             t.ID,
			Name:           t.Name,
			Slug:           t.Slug,
			Description:    t.Description,
			ParentIDs:      nonNilStrings(pids),
			ChildIDs:       nonNilStrings(cids),
			ConceptCount:   conceptCountByTheme[t.ID],
			SourceCount:    t.SourceCount,
			ClaimCount:     t.ClaimCount,
			ContestedCount: max(t.ContestedCount, contestedCountByTheme[t.ID]),
			Tags:           normalizeTags(t.Tags),
		})
	}

	slices.SortFunc(themeSummaries, func(a, b ThemeSummary) int {
		return cmp.Or(cmp.Compare(b.ConceptCount, a.ConceptCount), cmp.Compare(b.SourceCount, a.SourceCount), cmp.Compare(a.Name, b.Name))
	})

	keystones := RankKeystones(concepts, edges, 8)
	bridges := DiscoverHiddenBridges(concepts, edges, topicNames, 10)
	suggestions := buildThemeSuggestions(themes, themeConceptSets, linkedThemePairs, 5)

	indexedPages := corpus.IndexedPages
	if indexedPages == 0 && corpus.Sources > 0 {
		indexedPages = corpus.Sources
	}

	return Overview{
		Stats: OverviewStats{
			Topics:            max(corpus.Topics, len(themes)),
			Sources:           indexedPages,
			IndexedPages:      indexedPages,
			FrontierWorks:     corpus.FrontierWorks,
			Claims:            corpus.Claims,
			Concepts:          verifiedCount,
			UserNotes:         userNoteCount,
			Relations:         len(edges),
			HiddenBridges:     len(bridges),
			ContestedConcepts: len(contestedList),
			OpenQuestions:     len(openQuestions),
		},
		Themes:            themeSummaries,
		KeystoneConcepts:  keystones,
		HiddenBridges:     bridges,
		ContestedConcepts: contestedList,
		OpenQuestions:     openQuestions,
		ThemeSuggestions:  suggestions,
	}, nil
}

// BuildIdeasGraph constructs the conceptual graph (themes, concepts, user notes,
// hierarchy edges, typed relations, and hidden bridges), distinct from the sources graph.
func (s *Service) BuildIdeasGraph(ctx context.Context, ownerID string) (IdeasGraph, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return IdeasGraph{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	themes, err := s.store.ListThemes(ctx, ownerID)
	if err != nil {
		return IdeasGraph{}, err
	}
	themeRels, err := s.store.ListThemeRelations(ctx, ownerID)
	if err != nil {
		return IdeasGraph{}, err
	}
	concepts, err := s.store.ListConcepts(ctx, ownerID, ListFilter{})
	if err != nil {
		return IdeasGraph{}, err
	}
	edges, err := s.store.ListEdges(ctx, ownerID)
	if err != nil {
		return IdeasGraph{}, err
	}

	themeByID := make(map[string]ThemeRecord, len(themes))
	topicNames := make(map[string]string, len(themes))
	for _, t := range themes {
		themeByID[t.ID] = t
		topicNames[t.ID] = t.Name
	}

	conceptByID := make(map[string]Concept, len(concepts))
	for _, c := range concepts {
		conceptByID[c.ID] = c
	}

	nodes := make([]IdeaNode, 0, len(themes)+len(concepts))
	nodeIdx := make(map[string]int, len(themes)+len(concepts))
	graphEdges := make([]IdeaEdge, 0, len(themeRels)+len(edges)+len(concepts))
	stats := IdeasGraphStats{Themes: len(themes)}

	for _, t := range themes {
		nodeIdx[t.ID] = len(nodes)
		nodes = append(nodes, IdeaNode{
			ID:          t.ID,
			Slug:        t.Slug,
			Label:       t.Name,
			Summary:     t.Description,
			Kind:        IdeaNodeTheme,
			SourceCount: t.SourceCount,
			TopicIDs:    []string{t.ID},
			Tags:        normalizeTags(t.Tags),
		})
	}

	for _, c := range concepts {
		if c.Authorship == AuthorshipUserNote || c.Kind == KindUserNote {
			stats.UserNotes++
		} else {
			stats.Concepts++
		}
		if c.Contested || c.EpistemicStatus == StatusContested {
			stats.Contested++
		}

		nodeIdx[c.ID] = len(nodes)
		nodes = append(nodes, IdeaNode{
			ID:               c.ID,
			Slug:             c.Slug,
			Label:            c.Title,
			Summary:          c.Summary,
			Kind:             c.Kind,
			Authorship:       c.Authorship,
			EpistemicStatus:  c.EpistemicStatus,
			IndependentTexts: c.IndependentTexts,
			Contested:        c.Contested || c.EpistemicStatus == StatusContested,
			SourceCount:      len(c.SourceURLs),
			TopicIDs:         nonNilStrings(slices.Clone(c.TopicIDs)),
			Tags:             nonNilStrings(slices.Clone(c.Tags)),
		})

		for _, tid := range c.TopicIDs {
			if _, ok := themeByID[tid]; !ok {
				continue
			}
			graphEdges = append(graphEdges, IdeaEdge{
				ID:   fmt.Sprintf("in_theme:%s:%s", c.ID, tid),
				From: c.ID,
				To:   tid,
				Kind: IdeaEdgeInTheme,
			})
		}
	}

	for _, rel := range themeRels {
		if _, okP := themeByID[rel.ParentID]; !okP {
			continue
		}
		if _, okC := themeByID[rel.ChildID]; !okC {
			continue
		}
		graphEdges = append(graphEdges, IdeaEdge{
			ID:   fmt.Sprintf("theme_rel:%s:%s", rel.ParentID, rel.ChildID),
			From: rel.ParentID,
			To:   rel.ChildID,
			Kind: IdeaEdgeContainsTheme,
		})
	}

	for _, e := range edges {
		if _, okF := conceptByID[e.FromConceptID]; !okF {
			continue
		}
		if _, okT := conceptByID[e.ToConceptID]; !okT {
			continue
		}
		stats.Relations++
		graphEdges = append(graphEdges, IdeaEdge{
			ID:         e.ID,
			From:       e.FromConceptID,
			To:         e.ToConceptID,
			Kind:       e.Relation,
			Rationale:  e.Rationale,
			Authorship: e.Authorship,
			Confidence: e.Confidence,
		})
	}

	bridges := DiscoverHiddenBridges(concepts, edges, topicNames, 10)
	for _, b := range bridges {
		stats.HiddenBridges++
		graphEdges = append(graphEdges, IdeaEdge{
			ID:        fmt.Sprintf("bridge:%s:%s", b.ConceptA.ID, b.ConceptB.ID),
			From:      b.ConceptA.ID,
			To:        b.ConceptB.ID,
			Kind:      IdeaEdgeHiddenBridge,
			Rationale: b.Rationale,
		})
	}

	for _, ge := range graphEdges {
		if idx, ok := nodeIdx[ge.From]; ok {
			nodes[idx].Degree++
		}
		if idx, ok := nodeIdx[ge.To]; ok {
			nodes[idx].Degree++
		}
	}

	return IdeasGraph{
		Nodes: nodes,
		Edges: graphEdges,
		Stats: stats,
	}, nil
}

func buildThemeSuggestions(
	themes []ThemeRecord,
	themeConcepts map[string]map[string]struct{},
	linked map[[2]string]struct{},
	limit int,
) []ThemeSuggestionSummary {
	if len(themes) < 2 {
		return []ThemeSuggestionSummary{}
	}

	out := []ThemeSuggestionSummary{}
	for i := 0; i < len(themes); i++ {
		for j := i + 1; j < len(themes); j++ {
			a, b := themes[i], themes[j]
			if _, ok := linked[canonicalPair(a.ID, b.ID)]; ok {
				continue
			}

			sharedTags := intersectStrings(normalizeTags(a.Tags), normalizeTags(b.Tags))
			sharedSources := countStringOverlap(a.SourceURLs, b.SourceURLs)
			sharedConcepts := countMapOverlap(themeConcepts[a.ID], themeConcepts[b.ID])

			score := float64(sharedSources)*1.5 + float64(sharedConcepts)*1.2 + float64(len(sharedTags))*0.9
			if sharedSources < 2 && sharedConcepts < 2 && len(sharedTags) < 2 && score < 2.0 {
				continue
			}

			var reasons []string
			if sharedSources > 0 {
				reasons = append(reasons, fmt.Sprintf("%d shared source(s)", sharedSources))
			}
			if sharedConcepts > 0 {
				reasons = append(reasons, fmt.Sprintf("%d shared concept(s)", sharedConcepts))
			}
			if len(sharedTags) > 0 {
				reasons = append(reasons, fmt.Sprintf("shared tags (%s)", strings.Join(sharedTags, ", ")))
			}

			out = append(out, ThemeSuggestionSummary{
				ThemeAID:       a.ID,
				ThemeAName:     a.Name,
				ThemeBID:       b.ID,
				ThemeBName:     b.Name,
				SharedSources:  sharedSources,
				SharedTags:     sharedTags,
				SharedConcepts: sharedConcepts,
				Score:          round2(score),
				Reason:         strings.Join(reasons, "; "),
			})
		}
	}

	slices.SortFunc(out, func(a, b ThemeSuggestionSummary) int {
		return cmp.Or(
			cmp.Compare(b.Score, a.Score),
			cmp.Compare(a.ThemeAName, b.ThemeAName),
			cmp.Compare(a.ThemeBName, b.ThemeBName),
		)
	})

	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}

	return out
}

func intersectStrings(a, b []string) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	setB := make(map[string]struct{}, len(b))
	for _, s := range b {
		setB[s] = struct{}{}
	}
	var out []string
	for _, s := range a {
		if _, ok := setB[s]; ok {
			out = append(out, s)
		}
	}
	return out
}

func countStringOverlap(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	setB := make(map[string]struct{}, len(b))
	for _, s := range b {
		setB[s] = struct{}{}
	}
	n := 0
	seen := make(map[string]struct{})
	for _, s := range a {
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		if _, ok := setB[s]; ok {
			n++
		}
	}
	return n
}

func countMapOverlap(a, b map[string]struct{}) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	n := 0
	for k := range a {
		if _, ok := b[k]; ok {
			n++
		}
	}
	return n
}
