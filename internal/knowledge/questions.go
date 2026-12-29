package knowledge

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Where a question of the ledger was found.
const (
	QuestionFromConcept = "concept_question"
	QuestionFromLabGap  = "lab_gap"
	QuestionFromTurn    = "abstained_turn"
)

const (
	QuestionOpen      = "open"
	QuestionResolved  = "resolved"
	QuestionDismissed = "dismissed"
)

const (
	ResolveAccept  = "resolve"
	ResolvePropose = "propose"
	ResolveDismiss = "dismiss"
)

const (
	// Latest turns read for the questions they left unanswered.
	recentAsks = 500
	// As long as internal/questions keeps them.
	maxQuestionKeyRunes = 500
)

// LabGap is a question a lab could not answer from its own pages.
type LabGap struct {
	LabID     string
	Question  string
	Reason    string
	AskedAt   time.Time
	Dismissed bool
}

// AskedTurn is a question asked in a thread and how its answer came out.
type AskedTurn struct {
	TurnID    string
	ThreadID  string
	Question  string
	Weak      bool
	Abstained bool
	// The topic its thread was saved as.
	SavedAs string
	// What it was answered from: topics, tags, and how they combine.
	TopicIDs    []string
	IncludeTags []string
	ExcludeTags []string
	MatchMode   string
	// An outside agent handed the answer in.
	WriteBack bool
	AskedAt   time.Time
}

// QuestionResolution is the last word of a question's owner on it: closed, or
// open again. EdgeID and ConceptID are the accepted answer, if there is one.
type QuestionResolution struct {
	OwnerID   string
	Key       string
	Question  string
	Status    string
	EdgeID    string
	ConceptID string
	TurnID    string
	// Labs whose gap it dismissed.
	HiddenIn   []string
	ResolvedAt time.Time
}

// GapSource is implemented by *questions.Store.
type GapSource interface {
	OwnerGaps(ctx context.Context, ownerID string) ([]LabGap, error)
	Dismiss(ctx context.Context, ownerID, labID, question string) error
	Restore(ctx context.Context, ownerID, labID, question string) error
}

type QuestionStore interface {
	// RecentAsks lists the latest questions asked in threads, newest first.
	RecentAsks(ctx context.Context, ownerID string, limit int) ([]AskedTurn, error)
	ListResolutions(ctx context.Context, ownerID string) ([]QuestionResolution, error)
	// SaveResolution stamps the time itself, by the clock that stamps askings,
	// unless r has one.
	SaveResolution(ctx context.Context, r QuestionResolution) error
	DeleteResolutions(ctx context.Context, ownerID string, keys []string) error
}

type LedgerFilter struct {
	TopicID string
	// Open questions alone by default.
	Status          string
	IncludeResolved bool
	Limit           int
}

// QuestionOrigin is one place a question was found.
type QuestionOrigin struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Status string `json:"status"`
	// As it was put here.
	Question     string `json:"question"`
	Reason       string `json:"reason,omitempty"`
	ConceptID    string `json:"concept_id,omitempty"`
	ConceptTitle string `json:"concept_title,omitempty"`
	LabID        string `json:"lab_id,omitempty"`
	ThreadID     string `json:"thread_id,omitempty"`
	TurnID       string `json:"turn_id,omitempty"`
	// The scope a turn was asked in.
	ScopeTopicIDs []string  `json:"scope_topic_ids,omitempty"`
	IncludeTags   []string  `json:"include_tags,omitempty"`
	ExcludeTags   []string  `json:"exclude_tags,omitempty"`
	MatchMode     string    `json:"match_mode,omitempty"`
	AskedAt       time.Time `json:"asked_at"`

	topicIDs []string
	tags     []string
	rank     int
	// Earlier askings of the same question, by origin ID.
	earlier []string
}

// QuestionAnswer is a concept linked to a question as its answer: proposed
// until the owner accepts it.
type QuestionAnswer struct {
	EdgeID     string `json:"edge_id,omitempty"`
	ConceptID  string `json:"concept_id"`
	Title      string `json:"title"`
	Authorship string `json:"authorship"`
	Accepted   bool   `json:"accepted"`
}

// LedgerQuestion is one question, however many places it was found in.
type LedgerQuestion struct {
	ID       string           `json:"id"`
	Question string           `json:"question"`
	Source   string           `json:"source"`
	Status   string           `json:"status"`
	Topics   []TopicRef       `json:"topics"`
	Origins  []QuestionOrigin `json:"origins"`
	Answers  []QuestionAnswer `json:"answers"`
	AskedAt  time.Time        `json:"asked_at"`

	key      string
	topicIDs []string
	tags     []string
	// Tags it was asked under, apart from those of concepts.
	askedTags []string
}

type QuestionLedger struct {
	Questions []LedgerQuestion `json:"questions"`
	// Before the limit.
	Total    int            `json:"total"`
	BySource map[string]int `json:"by_source"`
}

type ResolveRequest struct {
	// resolve (default), propose, or dismiss.
	Action string `json:"action,omitempty"`
	// The answer, at most one of: an answer proposed before, a concept, or a
	// grounded research turn, which is crystallized into a concept first.
	EdgeID    string `json:"edge_id,omitempty"`
	ConceptID string `json:"concept_id,omitempty"`
	ThreadID  string `json:"thread_id,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
	Rationale string `json:"rationale,omitempty"`
}

// QuestionKey is what two askings of one question share: case, spacing and
// surrounding punctuation set aside.
func QuestionKey(question string) string {
	key := strings.Join(strings.Fields(question), " ")
	if r := []rune(key); len(r) > maxQuestionKeyRunes {
		key = string(r[:maxQuestionKeyRunes])
	}
	return strings.Trim(strings.ToLower(key), " ?!.,;:…¿¡\"'«»“”„")
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// ledgerInput is what the ledger is drawn from.
type ledgerInput struct {
	concepts    []Concept
	edges       []Edge
	gaps        []LabGap
	asks        []AskedTurn
	resolutions []QuestionResolution
	topics      map[string]TopicRef
}

func (s *Service) readLedger(ctx context.Context, ownerID string, concepts []Concept, edges []Edge, topics map[string]TopicRef) (ledgerInput, error) {
	in := ledgerInput{concepts: concepts, edges: edges, topics: topics}

	var err error
	if s.gaps != nil {
		if in.gaps, err = s.gaps.OwnerGaps(ctx, ownerID); err != nil {
			return in, fmt.Errorf("reading lab gaps: %w", err)
		}
	}
	if s.questions != nil {
		if in.asks, err = s.questions.RecentAsks(ctx, ownerID, recentAsks); err != nil {
			return in, fmt.Errorf("reading research turns: %w", err)
		}
		if in.resolutions, err = s.questions.ListResolutions(ctx, ownerID); err != nil {
			return in, fmt.Errorf("reading resolved questions: %w", err)
		}
	}
	return in, nil
}

// closed looks up what the owner closed, by question text and by accepted edge.
type closed struct {
	byKey  map[string]QuestionResolution
	byEdge map[string]QuestionResolution
}

func newClosed(resolutions []QuestionResolution) closed {
	c := closed{byKey: make(map[string]QuestionResolution), byEdge: make(map[string]QuestionResolution)}
	for _, r := range resolutions {
		c.byKey[r.Key] = r
		if r.EdgeID != "" {
			c.byEdge[r.EdgeID] = r
		}
	}
	return c
}

func (c closed) status(key string) string {
	if r, ok := c.byKey[key]; ok {
		return r.Status
	}
	return QuestionOpen
}

// statusSince leaves a question open when it was asked, and failed, after it
// was closed.
func (c closed) statusSince(key string, askedAt time.Time) string {
	if r, ok := c.byKey[key]; ok && !askedAt.After(r.ResolvedAt) {
		return r.Status
	}
	return QuestionOpen
}

func buildLedger(in ledgerInput) []LedgerQuestion {
	done := newClosed(in.resolutions)
	byID := make(map[string]Concept, len(in.concepts))
	for _, c := range in.concepts {
		byID[c.ID] = c
	}

	answers := make(map[string][]QuestionAnswer)
	for _, e := range in.edges {
		from, ok := byID[e.FromConceptID]
		if !ok || !isAnswer(e, from, byID[e.ToConceptID]) {
			continue
		}
		_, accepted := done.byEdge[e.ID]
		answers[e.ToConceptID] = append(answers[e.ToConceptID], QuestionAnswer{
			EdgeID: e.ID, ConceptID: from.ID, Title: from.Title, Authorship: e.Authorship, Accepted: accepted,
		})
	}

	groups := make(map[string]*LedgerQuestion)
	add := func(key string, o QuestionOrigin) {
		if key == "" {
			return
		}
		g := groups[key]
		if g == nil {
			g = &LedgerQuestion{key: key, Answers: []QuestionAnswer{}}
			groups[key] = g
		}
		g.Origins = append(g.Origins, o)
	}

	for _, c := range in.concepts {
		origin := QuestionOrigin{
			ID: "concept:" + c.ID, Source: QuestionFromConcept, ConceptID: c.ID, ConceptTitle: c.Title,
			AskedAt: c.CreatedAt, topicIDs: c.TopicIDs, tags: c.Tags,
		}

		own := ""
		if c.Kind == KindQuestion {
			own = QuestionKey(c.Title)
			origin.Question, origin.Status = c.Title, done.statusSince(own, c.CreatedAt)
			if slices.ContainsFunc(answers[c.ID], func(a QuestionAnswer) bool { return a.Accepted }) {
				origin.Status = QuestionResolved
			}
			add(own, origin)
			if g := groups[own]; g != nil {
				g.Answers = append(g.Answers, answers[c.ID]...)
			}
		}

		// What a concept leaves open is asked in passing: it lists last.
		origin.rank = 2
		for _, q := range c.OpenQuestions {
			key := QuestionKey(q)
			if key == own {
				continue
			}
			origin.ID = "concept:" + c.ID + ":" + shortHash(key)
			origin.Question, origin.Status = q, done.status(key)
			add(key, origin)
		}
	}

	for _, gap := range in.gaps {
		key := QuestionKey(gap.Question)
		status := done.statusSince(key, gap.AskedAt)
		if status == QuestionOpen && gap.Dismissed {
			status = QuestionDismissed
		}
		add(key, QuestionOrigin{
			ID: "gap:" + gap.LabID + ":" + shortHash(gap.Question), Source: QuestionFromLabGap, Status: status, Reason: gap.Reason,
			LabID: gap.LabID, AskedAt: gap.AskedAt, Question: gap.Question, topicIDs: []string{gap.LabID}, rank: 1,
		})
	}

	// The last asking decides: a question answered since is resolved. An answer
	// an agent handed in decides nothing: it is the owner's to accept.
	answered := make(map[string]time.Time, len(in.asks))
	failed := make(map[string]*QuestionOrigin)
	var failedKeys []string
	for _, t := range in.asks {
		if t.WriteBack {
			continue
		}
		key, id := QuestionKey(t.Question), "turn:"+t.TurnID
		if !t.Weak && !t.Abstained {
			if _, seen := answered[key]; !seen && failed[key] == nil {
				answered[key] = t.AskedAt
			}
			continue
		}
		if last := failed[key]; last != nil {
			last.earlier = append(last.earlier, id)
			continue
		}

		o := &QuestionOrigin{
			ID: id, Source: QuestionFromTurn, Status: done.statusSince(key, t.AskedAt), Reason: "weak",
			ThreadID: t.ThreadID, TurnID: t.TurnID, AskedAt: t.AskedAt, Question: t.Question, topicIDs: normalizeStrings(append([]string{t.SavedAs}, t.TopicIDs...)), rank: 1, ScopeTopicIDs: t.TopicIDs,
			IncludeTags: normalizeTags(t.IncludeTags), ExcludeTags: normalizeTags(t.ExcludeTags), MatchMode: t.MatchMode,
		}
		if t.Abstained {
			o.Reason = "abstained"
		}
		failed[key] = o
		failedKeys = append(failedKeys, key)
	}
	for _, key := range failedKeys {
		o := failed[key]
		if at, ok := answered[key]; ok && o.Status == QuestionOpen && at.After(done.byKey[key].ResolvedAt) {
			o.Status, o.Reason = QuestionResolved, "answered"
		}
		add(key, *o)
	}

	out := make([]LedgerQuestion, 0, len(groups))
	for key, g := range groups {
		g.settle(in.topics)
		if r, ok := done.byKey[key]; ok && r.ConceptID != "" && !slices.ContainsFunc(g.Answers, func(a QuestionAnswer) bool { return a.ConceptID == r.ConceptID }) {
			if c, ok := byID[r.ConceptID]; ok {
				g.Answers = append(g.Answers, QuestionAnswer{ConceptID: c.ID, Title: c.Title, Authorship: c.Authorship, Accepted: true})
			}
		}
		out = append(out, *g)
	}

	slices.SortFunc(out, func(a, b LedgerQuestion) int {
		return cmp.Or(cmp.Compare(a.Origins[0].rank, b.Origins[0].rank), b.AskedAt.Compare(a.AskedAt), cmp.Compare(a.key, b.key))
	})
	return out
}

// settle draws a question's own fields from its origins, an open one first.
func (g *LedgerQuestion) settle(topics map[string]TopicRef) {
	slices.SortStableFunc(g.Origins, func(a, b QuestionOrigin) int {
		return cmp.Or(
			cmp.Compare(boolRank(a.Status == QuestionOpen), boolRank(b.Status == QuestionOpen)),
			cmp.Compare(a.rank, b.rank),
			b.AskedAt.Compare(a.AskedAt),
			cmp.Compare(a.ID, b.ID),
		)
	})

	first := g.Origins[0]
	g.ID, g.Question, g.Source, g.Status, g.AskedAt = first.ID, first.Question, first.Source, first.Status, first.AskedAt
	for _, o := range g.Origins {
		if g.Status == QuestionDismissed && o.Status == QuestionResolved {
			g.Status = QuestionResolved
		}
		if o.AskedAt.After(g.AskedAt) {
			g.AskedAt = o.AskedAt
		}
		g.topicIDs = append(g.topicIDs, o.topicIDs...)
		g.tags = append(append(g.tags, o.tags...), o.IncludeTags...)
		g.askedTags = append(g.askedTags, o.IncludeTags...)
	}

	g.topicIDs = normalizeStrings(g.topicIDs)
	g.Topics = []TopicRef{}
	for _, id := range g.topicIDs {
		if t, ok := topics[id]; ok {
			g.Topics = append(g.Topics, t)
		}
	}
}

func (s *Service) ledger(ctx context.Context, ownerID string) ([]LedgerQuestion, []ThemeRecord, error) {
	concepts, err := s.store.ListConcepts(ctx, ownerID, ListFilter{})
	if err != nil {
		return nil, nil, err
	}
	edges, err := s.store.ListEdges(ctx, ownerID)
	if err != nil {
		return nil, nil, err
	}
	themes, err := s.themeLabels(ctx, ownerID)
	if err != nil {
		return nil, nil, err
	}

	in, err := s.readLedger(ctx, ownerID, concepts, edges, topicRefs(themes))
	if err != nil {
		return nil, nil, err
	}
	return buildLedger(in), themes, nil
}

// QuestionLedger lists what the owner's knowledge leaves unanswered: question
// concepts, gaps labs recorded, and turns that found too little, each question
// once.
func (s *Service) QuestionLedger(ctx context.Context, ownerID string, filter LedgerFilter) (QuestionLedger, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return QuestionLedger{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	status := strings.ToLower(strings.TrimSpace(filter.Status))
	switch status {
	case "":
		if !filter.IncludeResolved {
			status = QuestionOpen
		}
	case "all":
		status = ""
	case QuestionOpen, QuestionResolved, QuestionDismissed:
	default:
		return QuestionLedger{}, fmt.Errorf("%w: status must be open, resolved, dismissed, or all", ErrInvalid)
	}

	questions, themes, err := s.ledger(ctx, ownerID)
	if err != nil {
		return QuestionLedger{}, err
	}

	inTopic := func(LedgerQuestion) bool { return true }
	if topicID := strings.ToLower(strings.TrimSpace(filter.TopicID)); topicID != "" {
		if !slices.ContainsFunc(themes, func(t ThemeRecord) bool { return t.ID == topicID }) {
			return QuestionLedger{}, fmt.Errorf("%w: topic %q", ErrNotFound, topicID)
		}
		within, err := s.withNested(ctx, ownerID, []string{topicID})
		if err != nil {
			return QuestionLedger{}, err
		}
		// Asked under a tag, a question was asked of every topic that has it.
		tags := make(map[string]struct{})
		for _, t := range themes {
			if _, ok := within[t.ID]; ok {
				for _, tag := range t.Tags {
					tags[normalizeTag(tag)] = struct{}{}
				}
			}
		}
		inTopic = func(q LedgerQuestion) bool { return holdsAny(within, q.topicIDs) || holdsAny(tags, q.askedTags) }
	}

	out := QuestionLedger{Questions: []LedgerQuestion{}, BySource: map[string]int{QuestionFromConcept: 0, QuestionFromLabGap: 0, QuestionFromTurn: 0}}
	for _, q := range questions {
		if status != "" && q.Status != status || !inTopic(q) {
			continue
		}
		out.Total++
		out.BySource[q.Source]++
		if filter.Limit <= 0 || len(out.Questions) < filter.Limit {
			out.Questions = append(out.Questions, q)
		}
	}
	return out, nil
}

// ResolveQuestion closes a question on its owner's word, with or without an
// answer, or records an answer as proposed and leaves the question open.
func (s *Service) ResolveQuestion(ctx context.Context, ownerID, questionID string, req ResolveRequest) (LedgerQuestion, error) {
	if s.questions == nil {
		return LedgerQuestion{}, fmt.Errorf("%w: questions are not kept on this server", ErrUnavailable)
	}

	action := cmp.Or(strings.ToLower(strings.TrimSpace(req.Action)), ResolveAccept)
	edgeID, conceptID, turnID := strings.TrimSpace(req.EdgeID), strings.TrimSpace(req.ConceptID), strings.TrimSpace(req.TurnID)
	given := len(normalizeStrings([]string{edgeID, conceptID, turnID}))
	switch {
	case action != ResolveAccept && action != ResolvePropose && action != ResolveDismiss:
		return LedgerQuestion{}, fmt.Errorf("%w: action must be resolve, propose, or dismiss", ErrInvalid)
	case given > 1:
		return LedgerQuestion{}, fmt.Errorf("%w: give one answer: edge_id, concept_id, or thread_id with turn_id", ErrInvalid)
	case action == ResolveDismiss && given > 0:
		return LedgerQuestion{}, fmt.Errorf("%w: a dismissed question takes no answer", ErrInvalid)
	case action == ResolvePropose && conceptID == "" && turnID == "":
		return LedgerQuestion{}, fmt.Errorf("%w: proposing takes a concept_id, or thread_id with turn_id", ErrInvalid)
	}

	question, err := s.findQuestion(ctx, ownerID, questionID)
	if err != nil {
		return LedgerQuestion{}, err
	}
	asked := question.concept()
	if action == ResolvePropose && asked == "" {
		return LedgerQuestion{}, fmt.Errorf("%w: only a question concept can hold a proposed answer; resolve this one instead", ErrInvalid)
	}

	resolution := QuestionResolution{OwnerID: strings.TrimSpace(ownerID), Key: question.key, Question: question.Question, Status: QuestionResolved}
	switch {
	case edgeID != "":
		i := slices.IndexFunc(question.Answers, func(a QuestionAnswer) bool { return a.EdgeID == edgeID })
		if i < 0 {
			return LedgerQuestion{}, fmt.Errorf("%w: no such answer to this question", ErrNotFound)
		}
		resolution.EdgeID, resolution.ConceptID = edgeID, question.Answers[i].ConceptID
	case conceptID != "":
		answer, err := s.GetConcept(ctx, ownerID, conceptID)
		if err != nil {
			return LedgerQuestion{}, err
		}
		if answer.Kind == KindQuestion {
			return LedgerQuestion{}, fmt.Errorf("%w: a question cannot answer another", ErrInvalid)
		}
		resolution.ConceptID = answer.ID
	case turnID != "":
		answer, err := s.CrystallizeTurn(ctx, ownerID, req.ThreadID, turnID)
		if err != nil {
			return LedgerQuestion{}, err
		}
		resolution.ConceptID, resolution.TurnID = answer.ID, turnID
	}

	if asked != "" && resolution.ConceptID != "" && resolution.EdgeID == "" {
		edge, err := s.linkAnswer(ctx, ownerID, resolution.ConceptID, asked, req.Rationale)
		if err != nil {
			return LedgerQuestion{}, err
		}
		resolution.EdgeID = edge.ID
	}

	if action != ResolvePropose {
		if action == ResolveDismiss {
			resolution.Status = QuestionDismissed
		}
		resolutions, err := s.questions.ListResolutions(ctx, ownerID)
		if err != nil {
			return LedgerQuestion{}, err
		}
		resolution.HiddenIn = newClosed(resolutions).byKey[question.key].HiddenIn
		for _, o := range question.Origins {
			if o.Source == QuestionFromLabGap && o.Status == QuestionOpen {
				resolution.HiddenIn = append(resolution.HiddenIn, o.LabID)
			}
		}
		if err := s.questions.SaveResolution(ctx, resolution); err != nil {
			return LedgerQuestion{}, err
		}
		for _, o := range question.Origins {
			if o.Source == QuestionFromLabGap && o.Status == QuestionOpen {
				if err := s.gaps.Dismiss(ctx, ownerID, o.LabID, o.Question); err != nil {
					return LedgerQuestion{}, fmt.Errorf("closing the lab's gap: %w", err)
				}
			}
		}
	}

	return s.findQuestion(ctx, ownerID, question.ID)
}

// ReopenQuestion puts a question back among the open ones, even one a later
// turn answered. An answer accepted before stays linked, as proposed.
func (s *Service) ReopenQuestion(ctx context.Context, ownerID, questionID string) (LedgerQuestion, error) {
	if s.questions == nil {
		return LedgerQuestion{}, fmt.Errorf("%w: questions are not kept on this server", ErrUnavailable)
	}

	question, err := s.findQuestion(ctx, ownerID, questionID)
	if err != nil {
		return LedgerQuestion{}, err
	}

	// Renamed since, a question concept is closed by its accepted edge alone.
	resolutions, err := s.questions.ListResolutions(ctx, ownerID)
	if err != nil {
		return LedgerQuestion{}, err
	}
	var keys []string
	for _, r := range resolutions {
		if r.EdgeID != "" && slices.ContainsFunc(question.Answers, func(a QuestionAnswer) bool { return a.EdgeID == r.EdgeID }) {
			keys = append(keys, r.Key)
		}
	}
	if err := s.takingAnswers(ctx, ownerID, func() error { return s.questions.DeleteResolutions(ctx, ownerID, keys) }); err != nil {
		return LedgerQuestion{}, err
	}
	if err := s.questions.SaveResolution(ctx, QuestionResolution{
		OwnerID: strings.TrimSpace(ownerID), Key: question.key, Question: question.Question, Status: QuestionOpen,
	}); err != nil {
		return LedgerQuestion{}, err
	}

	for _, o := range question.Origins {
		if o.Source == QuestionFromLabGap && o.Status != QuestionOpen {
			if err := s.gaps.Restore(ctx, ownerID, o.LabID, o.Question); err != nil {
				return LedgerQuestion{}, fmt.Errorf("reopening the lab's gap: %w", err)
			}
		}
	}

	return s.findQuestion(ctx, ownerID, question.ID)
}

// AcceptAnswer closes the question an `answers` edge points to, for an owner
// who drew the edge themselves. Any other edge it leaves alone.
func (s *Service) AcceptAnswer(ctx context.Context, ownerID string, edge Edge) error {
	if s.questions == nil || edge.Relation != RelAnswers {
		return nil
	}
	answer, err := s.store.GetConcept(ctx, ownerID, edge.FromConceptID)
	if err != nil {
		return err
	}
	question, err := s.store.GetConcept(ctx, ownerID, edge.ToConceptID)
	if err != nil || !isAnswer(edge, answer, question) {
		return err
	}
	_, err = s.ResolveQuestion(ctx, ownerID, "concept:"+question.ID, ResolveRequest{EdgeID: edge.ID})
	return err
}

// takingAnswers runs remove, which may take accepted answers along. Their
// questions open again by themselves, but for the labs' gaps, hidden when the
// answer was accepted.
func (s *Service) takingAnswers(ctx context.Context, ownerID string, remove func() error) error {
	if s.questions == nil || s.gaps == nil {
		return remove()
	}

	before, err := s.questions.ListResolutions(ctx, ownerID)
	if err != nil {
		return err
	}
	if err := remove(); err != nil {
		return err
	}
	after, err := s.questions.ListResolutions(ctx, ownerID)
	if err != nil {
		return err
	}
	kept, lost := newClosed(after).byKey, make(map[string]QuestionResolution)
	for _, r := range before {
		if _, ok := kept[r.Key]; !ok && len(r.HiddenIn) > 0 {
			lost[r.Key] = r
		}
	}
	if len(lost) == 0 {
		return nil
	}

	gaps, err := s.gaps.OwnerGaps(ctx, ownerID)
	if err != nil {
		return err
	}
	for _, gap := range gaps {
		if gap.Dismissed && slices.Contains(lost[QuestionKey(gap.Question)].HiddenIn, gap.LabID) {
			if err := s.gaps.Restore(ctx, ownerID, gap.LabID, gap.Question); err != nil {
				return fmt.Errorf("reopening the lab's gap: %w", err)
			}
		}
	}
	return nil
}

// detachQuestion lets an accepted answer outlive the question concept: a lab or
// a thread may have asked the same.
func (s *Service) detachQuestion(ctx context.Context, ownerID, conceptID string) error {
	if s.questions == nil {
		return nil
	}
	resolutions, err := s.questions.ListResolutions(ctx, ownerID)
	if err != nil {
		return err
	}
	edges, err := s.store.ListConceptEdges(ctx, ownerID, conceptID)
	if err != nil {
		return err
	}
	byEdge := newClosed(resolutions).byEdge
	for _, e := range edges {
		if r, ok := byEdge[e.ID]; ok && e.ToConceptID == conceptID {
			r.EdgeID = ""
			if err := s.questions.SaveResolution(ctx, r); err != nil {
				return err
			}
		}
	}
	return nil
}

// acceptedAnswers are the concepts the owner accepted as answers.
func (s *Service) acceptedAnswers(ctx context.Context, ownerID string) (map[string]bool, error) {
	accepted := make(map[string]bool)
	if s.questions == nil {
		return accepted, nil
	}
	resolutions, err := s.questions.ListResolutions(ctx, ownerID)
	for _, r := range resolutions {
		if r.ConceptID != "" {
			accepted[r.ConceptID] = true
		}
	}
	return accepted, err
}

// settled says whether the owner accepted c as an answer, or an answer to c.
// Its text is then what they agreed to, and no longer an agent's to change.
func (s *Service) settled(ctx context.Context, ownerID string, c Concept) (bool, error) {
	if s.questions == nil {
		return false, nil
	}
	accepted, err := s.acceptedAnswers(ctx, ownerID)
	if err != nil || accepted[c.ID] || c.Kind != KindQuestion {
		return accepted[c.ID], err
	}

	edges, err := s.store.ListConceptEdges(ctx, ownerID, c.ID)
	if err != nil {
		return false, err
	}
	resolutions, err := s.questions.ListResolutions(ctx, ownerID)
	if err != nil {
		return false, err
	}
	byEdge := newClosed(resolutions).byEdge
	return slices.ContainsFunc(edges, func(e Edge) bool {
		_, ok := byEdge[e.ID]
		return ok && e.ToConceptID == c.ID
	}), nil
}

// enforceNotClosed refuses a question that is resolved or dismissed: asked again
// as a concept, it would be open again.
func (s *Service) enforceNotClosed(ctx context.Context, ownerID, question string) error {
	if s.questions == nil {
		return nil
	}
	resolutions, err := s.questions.ListResolutions(ctx, ownerID)
	if err != nil {
		return err
	}
	key := QuestionKey(question)
	status := newClosed(resolutions).status(key)
	if status == QuestionOpen {
		// Dismissed in its lab, or answered since, it has no resolution.
		questions, _, err := s.ledger(ctx, ownerID)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(questions, func(q LedgerQuestion) bool { return q.key == key }); i >= 0 {
			status = questions[i].Status
		}
	}
	if status != QuestionOpen {
		return fmt.Errorf("%w: the question %q is %s, and the user's to reopen", ErrConflict, question, status)
	}
	return nil
}

// agreedEdge says whether the server verified e, or the owner accepted it as an
// answer: no longer an agent's to rewrite.
func (s *Service) agreedEdge(ctx context.Context, ownerID string, e Edge) (bool, error) {
	if e.Authorship == AuthorshipVerified || s.questions == nil {
		return e.Authorship == AuthorshipVerified, nil
	}
	resolutions, err := s.questions.ListResolutions(ctx, ownerID)
	_, accepted := newClosed(resolutions).byEdge[e.ID]
	return accepted, err
}

// questionConcept turns the ledger's ID of a question concept into the
// concept's own, and leaves other IDs alone.
func questionConcept(id string) (string, error) {
	id = strings.TrimSpace(id)
	kind, rest, prefixed := strings.Cut(id, ":")
	switch {
	case !prefixed:
		return id, nil
	case kind == "concept" && !strings.Contains(rest, ":"):
		return rest, nil
	}
	return "", fmt.Errorf("%w: %q is no concept yet; submit the question as a concept of kind question first, then relate to that", ErrInvalid, id)
}

// findQuestion looks a question up by the ID of any of its origins, or of the
// question concept itself.
func (s *Service) findQuestion(ctx context.Context, ownerID, questionID string) (LedgerQuestion, error) {
	ownerID, questionID = strings.TrimSpace(ownerID), strings.TrimSpace(questionID)
	if ownerID == "" || questionID == "" {
		return LedgerQuestion{}, fmt.Errorf("%w: owner_id and question_id are required", ErrInvalid)
	}

	questions, _, err := s.ledger(ctx, ownerID)
	if err != nil {
		return LedgerQuestion{}, err
	}
	for _, q := range questions {
		if slices.ContainsFunc(q.Origins, func(o QuestionOrigin) bool {
			return o.ID == questionID || o.ID == "concept:"+questionID || slices.Contains(o.earlier, questionID)
		}) {
			return q, nil
		}
	}
	return LedgerQuestion{}, fmt.Errorf("%w: question %q", ErrNotFound, questionID)
}

func isAnswer(e Edge, from, to Concept) bool {
	return e.Relation == RelAnswers && to.Kind == KindQuestion && from.Kind != KindQuestion
}

// concept is the question concept behind q, if there is one.
func (g LedgerQuestion) concept() string {
	for _, o := range g.Origins {
		if o.Source == QuestionFromConcept && o.rank == 0 {
			return o.ConceptID
		}
	}
	return ""
}

func (s *Service) linkAnswer(ctx context.Context, ownerID, answerID, questionID, rationale string) (Edge, error) {
	edge, err := s.existingEdge(ctx, ownerID, answerID, questionID, RelAnswers)
	if !errors.Is(err, ErrNotFound) {
		return edge, err
	}
	return s.CreateEdge(ctx, ownerID, EdgeInput{FromConceptID: answerID, ToConceptID: questionID, Relation: RelAnswers, Rationale: rationale})
}

func (s *Service) existingEdge(ctx context.Context, ownerID, fromID, toID, relation string) (Edge, error) {
	edges, err := s.store.ListConceptEdges(ctx, ownerID, fromID)
	if err != nil {
		return Edge{}, err
	}
	for _, e := range edges {
		if e.FromConceptID == fromID && e.ToConceptID == toID && e.Relation == relation {
			return e, nil
		}
	}
	return Edge{}, ErrNotFound
}

func (s *Service) themeLabels(ctx context.Context, ownerID string) ([]ThemeRecord, error) {
	if s.labels != nil {
		return s.labels.ThemeLabels(ctx, ownerID)
	}
	return s.store.ListThemes(ctx, ownerID)
}

func topicRefs(themes []ThemeRecord) map[string]TopicRef {
	out := make(map[string]TopicRef, len(themes))
	for _, t := range themes {
		out[t.ID] = TopicRef{ID: t.ID, Name: t.Name, Slug: t.Slug}
	}
	return out
}

// withNested adds to topics every theme they contain.
func (s *Service) withNested(ctx context.Context, ownerID string, topicIDs []string) (map[string]struct{}, error) {
	relations, err := s.store.ListThemeRelations(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	children := make(map[string][]string)
	for _, r := range relations {
		if r.Relation == "" || r.Relation == "contains" {
			children[r.ParentID] = append(children[r.ParentID], r.ChildID)
		}
	}

	out := make(map[string]struct{}, len(topicIDs))
	for queue := slices.Clone(topicIDs); len(queue) > 0; {
		id := queue[0]
		queue = queue[1:]
		if _, seen := out[id]; !seen {
			out[id] = struct{}{}
			queue = append(queue, children[id]...)
		}
	}
	return out, nil
}

func holdsAny(set map[string]struct{}, items []string) bool {
	return slices.ContainsFunc(items, func(item string) bool {
		_, ok := set[item]
		return ok
	})
}

// inlineTags reads the #tag and -#tag a question names its scope by, as
// threads.ParseInlineTags does.
func inlineTags(question string) (include, exclude []string) {
	for _, word := range strings.Fields(question) {
		tag, excluded := strings.CutPrefix(word, "-")
		tag, ok := strings.CutPrefix(strings.TrimRight(tag, ",.;:!?"), "#")
		if first, _ := utf8.DecodeRuneInString(tag); !ok || !unicode.IsLetter(first) && !unicode.IsDigit(first) {
			continue
		}
		if excluded {
			exclude = append(exclude, tag)
		} else {
			include = append(include, tag)
		}
	}
	return include, exclude
}
