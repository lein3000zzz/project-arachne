package knowledge

import (
	"cmp"
	"context"
	"errors"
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

func WithSketchSource(src SketchSource) Option {
	return func(s *Service) { s.sketches = src }
}

func WithGapSource(src GapSource) Option {
	return func(s *Service) { s.gaps = src }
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
	sketches SketchSource
	evidence EvidenceSource
	labels   ThemeLabeler
	// The question ledger reads concepts alone without these.
	gaps      GapSource
	questions QuestionStore
	now       func() time.Time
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
	if sk, ok := store.(SketchSource); ok {
		s.sketches = sk
	}
	if ev, ok := store.(EvidenceSource); ok {
		s.evidence = ev
	}
	if tl, ok := store.(ThemeLabeler); ok {
		s.labels = tl
	}
	if qs, ok := store.(QuestionStore); ok {
		s.questions = qs
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// CreateConcept stores a concept someone outside the server wrote; see
// SanitizeConceptInput for what they may not claim.
func (s *Service) CreateConcept(ctx context.Context, ownerID string, in ConceptInput) (Concept, error) {
	c, err := s.newConcept(ctx, ownerID, in)
	if err != nil {
		return Concept{}, err
	}
	return s.store.CreateConcept(ctx, c)
}

func (s *Service) newConcept(ctx context.Context, ownerID string, in ConceptInput) (Concept, error) {
	in = SanitizeConceptInput(in)
	ownerID = strings.TrimSpace(ownerID)
	title := strings.TrimSpace(in.Title)
	if ownerID == "" {
		return Concept{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if title == "" {
		return Concept{}, fmt.Errorf("%w: title is required", ErrInvalid)
	}

	kind := strings.TrimSpace(in.Kind)
	authorship := in.Authorship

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

	if !ValidAuthorship(authorship) {
		return Concept{}, fmt.Errorf("%w: unknown authorship %q", ErrInvalid, authorship)
	}

	sourceURLs := normalizeStrings(in.SourceURLs)
	factIDs := normalizeStrings(in.FactIDs)
	topicIDs := normalizeStrings(in.TopicIDs)
	tags := normalizeTags(in.Tags)
	openQuestions := normalizeStrings(in.OpenQuestions)

	// A note's sources are not checked, so they count for nothing.
	independentTexts := 0
	if authorship != AuthorshipUserNote {
		var err error
		if independentTexts, err = s.independentTexts(ctx, sourceURLs); err != nil {
			return Concept{}, err
		}
	}

	status := strings.TrimSpace(in.EpistemicStatus)
	if authorship == AuthorshipUserNote {
		status = StatusPersonal
	} else {
		if err := s.enforceGrounded(ctx, ownerID, kind, sourceURLs, factIDs); err != nil {
			return Concept{}, err
		}
		derived := deriveEpistemicStatus(kind, in.Contested, independentTexts)
		status = claimedStatus(cmp.Or(status, derived), derived)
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

	if in.ByAgent && kind == KindQuestion {
		if err := s.enforceNotClosed(ctx, ownerID, title); err != nil {
			return Concept{}, err
		}
	}

	now := s.now()
	return Concept{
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
	}, nil
}

// UpdateConcept applies an outside edit. Editing what the server vouched for
// costs a verified concept its authorship; its sources, driver and model stay.
func (s *Service) UpdateConcept(ctx context.Context, ownerID, conceptID string, upd ConceptUpdate) (Concept, error) {
	ownerID = strings.TrimSpace(ownerID)
	conceptID = strings.TrimSpace(conceptID)
	if ownerID == "" || conceptID == "" {
		return Concept{}, fmt.Errorf("%w: owner_id and concept_id are required", ErrInvalid)
	}

	for attempt := 1; ; attempt++ {
		saved, err := s.applyUpdate(ctx, ownerID, conceptID, upd)
		if attempt == 3 || !errors.Is(err, ErrConflict) {
			return saved, err
		}
	}
}

func (s *Service) applyUpdate(ctx context.Context, ownerID, conceptID string, upd ConceptUpdate) (Concept, error) {
	before, err := s.store.GetConcept(ctx, ownerID, conceptID)
	if err != nil {
		return Concept{}, err
	}
	after := before

	if upd.Title != nil {
		title := strings.TrimSpace(*upd.Title)
		if title == "" {
			return Concept{}, fmt.Errorf("%w: title cannot be empty", ErrInvalid)
		}
		after.Title = title
	}
	if upd.Kind != nil {
		kind := strings.TrimSpace(*upd.Kind)
		if !ValidKind(kind) {
			return Concept{}, fmt.Errorf("%w: unknown kind %q", ErrInvalid, kind)
		}
		if kind == KindUserNote {
			after.Authorship = AuthorshipUserNote
		}
		after.Kind = kind
	}
	if upd.Summary != nil {
		after.Summary = strings.TrimSpace(*upd.Summary)
	}
	if upd.BodyMarkdown != nil {
		after.BodyMarkdown = strings.TrimSpace(*upd.BodyMarkdown)
	}
	if upd.OpenQuestions != nil {
		after.OpenQuestions = normalizeStrings(*upd.OpenQuestions)
	}
	if upd.Tags != nil {
		after.Tags = normalizeTags(*upd.Tags)
	}
	if upd.SourceURLs != nil {
		after.SourceURLs = normalizeStrings(*upd.SourceURLs)
	}
	if upd.FactIDs != nil {
		after.FactIDs = normalizeStrings(*upd.FactIDs)
	}
	if upd.TopicIDs != nil {
		after.TopicIDs = normalizeStrings(*upd.TopicIDs)
	}
	if upd.Contested != nil {
		after.Contested = *upd.Contested
	}
	if before.Contested && !after.Contested {
		if after.Contested, err = s.contradicted(ctx, ownerID, after.FactIDs); err != nil {
			return Concept{}, err
		}
	}

	if upd.ByAgent && after.Kind == KindQuestion && (before.Kind != KindQuestion || QuestionKey(before.Title) != QuestionKey(after.Title)) {
		if err := s.enforceNotClosed(ctx, ownerID, after.Title); err != nil {
			return Concept{}, err
		}
	}

	evidenceChanged := before.Contested != after.Contested
	if !sameStrings(before.SourceURLs, after.SourceURLs) {
		evidenceChanged = true
		distinct, err := s.independentTexts(ctx, after.SourceURLs)
		if err != nil {
			return Concept{}, err
		}
		// Bootstrap counts texts agreeing on one claim, fewer than the sources it
		// lists. An edit moves that count by the sources it brings and takes.
		added := len(without(after.SourceURLs, before.SourceURLs))
		removed := len(without(before.SourceURLs, after.SourceURLs))
		after.IndependentTexts = min(distinct, max(before.IndependentTexts+added-removed, 1))
	}

	if after.Authorship != AuthorshipUserNote {
		derived := deriveEpistemicStatus(after.Kind, after.Contested, after.IndependentTexts)
		if evidenceChanged {
			after.EpistemicStatus = derived
		}
		if upd.EpistemicStatus != nil {
			status := strings.TrimSpace(*upd.EpistemicStatus)
			if !ValidStatus(status) || status == StatusPersonal {
				return Concept{}, fmt.Errorf("%w: invalid epistemic_status %q", ErrInvalid, status)
			}
			if status != before.EpistemicStatus {
				after.EpistemicStatus = claimedStatus(status, derived)
			}
		}
	}

	after.Authorship = editedAuthorship(before, after, upd.ByAgent)
	edited := contentEdited(before, after)
	if edited && upd.ByAgent {
		settled, err := s.settled(ctx, ownerID, before)
		if err != nil {
			return Concept{}, err
		}
		if settled {
			return Concept{}, fmt.Errorf("%w: the user accepted this concept, or an answer to it; create another instead", ErrInvalid)
		}
	}
	// By its driver, bootstrap or an agent knows a concept for its own to bring
	// up to date: no longer, once someone else had a hand in it.
	switch {
	case after.DriverName == compiledMark:
		if edited {
			after.DriverName = ""
		}
	case before.Authorship == AuthorshipAgentVerified && !upd.ByAgent && (edited || !sameStrings(before.TopicIDs, after.TopicIDs)):
		after.DriverName = ""
	}
	if after.Authorship == AuthorshipUserNote {
		after.EpistemicStatus = StatusPersonal
		after.IndependentTexts = 0
	} else if err := s.enforceStillGrounded(ctx, ownerID, before, after); err != nil {
		return Concept{}, err
	}

	after.UpdatedAt = s.now()
	return s.store.UpdateConcept(ctx, after, before.UpdatedAt)
}

// contradicted says whether the ledger holds a live contradiction among facts.
func (s *Service) contradicted(ctx context.Context, ownerID string, factIDs []string) (bool, error) {
	if s.facts == nil || len(factIDs) < 2 {
		return false, nil
	}
	live, err := s.store.FactsByIDs(ctx, ownerID, factIDs)
	if err != nil {
		return false, err
	}
	ids := make([]string, len(live))
	for i, f := range live {
		ids[i] = f.ID
	}
	found, err := s.facts.ListContradictions(ctx, ids)
	return len(found) > 0, err
}

// enforceStillGrounded checks only the evidence an edit touched: a fact that
// went stale since must not block renaming the concept it once supported.
func (s *Service) enforceStillGrounded(ctx context.Context, ownerID string, before, after Concept) error {
	total := len(after.SourceURLs) + len(after.FactIDs)
	if total == 0 {
		if after.Kind == KindQuestion {
			return nil
		}
		return ErrUngrounded
	}

	addedURLs := without(after.SourceURLs, before.SourceURLs)
	addedFacts := without(after.FactIDs, before.FactIDs)
	if len(addedURLs)+len(addedFacts) > 0 {
		return s.enforceGrounded(ctx, ownerID, after.Kind, addedURLs, addedFacts)
	}

	removed := len(before.SourceURLs)+len(before.FactIDs) > total
	if !removed || s.verifier == nil {
		return nil
	}

	// Removing evidence may not leave a concept resting on dead ends alone.
	validURLs, validFacts, err := s.verifier.VerifySources(ctx, ownerID, after.SourceURLs, after.FactIDs)
	if err != nil {
		return err
	}
	if validURLs+validFacts == 0 {
		return ErrUngrounded
	}
	return nil
}

// independentTexts counts the distinct texts behind urls. Failing to read the
// sketches is an error: guessing would let mirrors pass for corroboration.
func (s *Service) independentTexts(ctx context.Context, urls []string) (int, error) {
	if len(urls) < 2 || s.sketches == nil {
		return len(urls), nil
	}
	sketches, err := s.sketches.Sketches(ctx, urls)
	if err != nil {
		return 0, fmt.Errorf("reading page sketches: %w", err)
	}
	return CountIndependentTexts(urls, sketches), nil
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
	if err := s.detachQuestion(ctx, ownerID, conceptID); err != nil {
		return err
	}
	return s.takingAnswers(ctx, ownerID, func() error { return s.store.DeleteConcept(ctx, ownerID, conceptID) })
}

// CreateEdge links two concepts on an outside caller's word: agent_verified at
// most, and only between concepts that rest on evidence themselves.
func (s *Service) CreateEdge(ctx context.Context, ownerID string, in EdgeInput) (Edge, error) {
	in = SanitizeEdgeInput(in)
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

	authorship := in.Authorship
	if !ValidAuthorship(authorship) {
		return Edge{}, fmt.Errorf("%w: unknown authorship %q", ErrInvalid, authorship)
	}

	conf := in.Confidence
	if conf <= 0 {
		conf = 1.0
	} else if conf > 1 {
		conf = 1.0
	}

	from, err := s.store.GetConcept(ctx, ownerID, fromID)
	if err != nil {
		return Edge{}, err
	}
	to, err := s.store.GetConcept(ctx, ownerID, toID)
	if err != nil {
		return Edge{}, err
	}
	// As stored: a UUID may be written several ways.
	fromID, toID = from.ID, to.ID
	if !edgeHolds(from, to, rel) {
		authorship = AuthorshipUserNote
	}
	if in.ByAgent {
		existing, err := s.existingEdge(ctx, ownerID, fromID, toID, rel)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return Edge{}, err
		}
		if err == nil {
			if agreed, err := s.agreedEdge(ctx, ownerID, existing); err != nil || agreed {
				return existing, err
			}
		}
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
	return s.takingAnswers(ctx, ownerID, func() error { return s.store.DeleteEdge(ctx, ownerID, edgeID) })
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

	var done closed
	if s.questions != nil {
		resolutions, err := s.questions.ListResolutions(ctx, ownerID)
		if err != nil {
			return Overview{}, err
		}
		done = newClosed(resolutions)
	}
	answered := make(map[string]bool)
	for _, e := range edges {
		if _, accepted := done.byEdge[e.ID]; accepted {
			answered[e.ToConceptID] = true
		}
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
			if done.status(QuestionKey(q)) == QuestionOpen {
				addQuestion(q)
			}
		}
		if c.Kind == KindQuestion && len(c.OpenQuestions) == 0 && !answered[c.ID] &&
			done.statusSince(QuestionKey(c.Title), c.CreatedAt) == QuestionOpen {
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
