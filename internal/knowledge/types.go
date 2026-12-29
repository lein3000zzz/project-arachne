package knowledge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"web-crawler/internal/copies"
)

var (
	ErrNotFound   = errors.New("knowledge record not found")
	ErrInvalid    = errors.New("invalid knowledge request")
	ErrUngrounded = errors.New("verified concept requires grounded sources or facts")
	ErrConflict   = errors.New("knowledge record conflict")

	ErrUnavailable = errors.New("not available on this server")
)

const (
	KindConcept   = "concept"
	KindMechanism = "mechanism"
	KindQuestion  = "question"
	KindThesis    = "thesis"
	KindUserNote  = "user_note"
)

const (
	AuthorshipVerified      = "verified"
	AuthorshipAgentVerified = "agent_verified"
	AuthorshipUserNote      = "user_note"
)

const (
	StatusConsensus = "consensus"
	StatusContested = "contested"
	StatusThin      = "thin"
	StatusOpen      = "open"
	StatusPersonal  = "personal"
)

const (
	RelPartOf        = "part_of"
	RelCauses        = "causes"
	RelEnables       = "enables"
	RelContrastsWith = "contrasts_with"
	RelRefutes       = "refutes"
	RelDependsOn     = "depends_on"
	RelEvolvesFrom   = "evolves_from"
	RelAnswers       = "answers"
	RelRelatesTo     = "relates_to"
	RelSupports      = "supports"
)

const (
	BridgeViaConcept   = "concept"
	BridgeViaSource    = "source"
	BridgeViaSharedTag = "shared_tag"
)

const (
	IdeaNodeTheme         = "theme"
	IdeaEdgeContainsTheme = "contains_theme"
	IdeaEdgeInTheme       = "in_theme"
	IdeaEdgeHiddenBridge  = "hidden_bridge"
)

func ValidKind(kind string) bool {
	switch kind {
	case KindConcept, KindMechanism, KindQuestion, KindThesis, KindUserNote:
		return true
	default:
		return false
	}
}

func ValidAuthorship(authorship string) bool {
	switch authorship {
	case AuthorshipVerified, AuthorshipAgentVerified, AuthorshipUserNote:
		return true
	default:
		return false
	}
}

func ValidStatus(status string) bool {
	switch status {
	case StatusConsensus, StatusContested, StatusThin, StatusOpen, StatusPersonal:
		return true
	default:
		return false
	}
}

func ValidRelation(rel string) bool {
	switch rel {
	case RelPartOf, RelCauses, RelEnables, RelContrastsWith, RelRefutes,
		RelDependsOn, RelEvolvesFrom, RelAnswers, RelRelatesTo, RelSupports:
		return true
	default:
		return false
	}
}

type Concept struct {
	ID               string    `json:"id"`
	OwnerID          string    `json:"owner_id"`
	Slug             string    `json:"slug"`
	Title            string    `json:"title"`
	Kind             string    `json:"kind"`
	Summary          string    `json:"summary"`
	BodyMarkdown     string    `json:"body_markdown"`
	Authorship       string    `json:"authorship"`
	EpistemicStatus  string    `json:"epistemic_status"`
	OpenQuestions    []string  `json:"open_questions"`
	Tags             []string  `json:"tags"`
	SourceURLs       []string  `json:"source_urls"`
	FactIDs          []string  `json:"fact_ids"`
	TopicIDs         []string  `json:"topic_ids"`
	IndependentTexts int       `json:"independent_texts"`
	Contested        bool      `json:"contested"`
	DriverName       string    `json:"driver_name,omitempty"`
	Model            string    `json:"model,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type ConceptInput struct {
	Slug            string   `json:"slug,omitempty"`
	Title           string   `json:"title"`
	Kind            string   `json:"kind,omitempty"`
	Summary         string   `json:"summary,omitempty"`
	BodyMarkdown    string   `json:"body_markdown,omitempty"`
	Authorship      string   `json:"authorship,omitempty"`
	EpistemicStatus string   `json:"epistemic_status,omitempty"`
	OpenQuestions   []string `json:"open_questions,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	SourceURLs      []string `json:"source_urls,omitempty"`
	FactIDs         []string `json:"fact_ids,omitempty"`
	TopicIDs        []string `json:"topic_ids,omitempty"`
	// Ignored: the server counts independent texts itself.
	IndependentTexts int    `json:"independent_texts,omitempty"`
	Contested        bool   `json:"contested,omitempty"`
	DriverName       string `json:"driver_name,omitempty"`
	Model            string `json:"model,omitempty"`
	// An agent wrote it rather than the user. Set by the transport.
	ByAgent bool `json:"-"`
}

type ConceptUpdate struct {
	Title           *string   `json:"title,omitempty"`
	Kind            *string   `json:"kind,omitempty"`
	Summary         *string   `json:"summary,omitempty"`
	BodyMarkdown    *string   `json:"body_markdown,omitempty"`
	EpistemicStatus *string   `json:"epistemic_status,omitempty"`
	OpenQuestions   *[]string `json:"open_questions,omitempty"`
	Tags            *[]string `json:"tags,omitempty"`
	SourceURLs      *[]string `json:"source_urls,omitempty"`
	FactIDs         *[]string `json:"fact_ids,omitempty"`
	TopicIDs        *[]string `json:"topic_ids,omitempty"`
	// Ignored: the server counts independent texts itself.
	IndependentTexts *int  `json:"independent_texts,omitempty"`
	Contested        *bool `json:"contested,omitempty"`
	// The edit came from an agent rather than the user. Set by the transport.
	ByAgent bool `json:"-"`
}

type Edge struct {
	ID            string    `json:"id"`
	OwnerID       string    `json:"owner_id"`
	FromConceptID string    `json:"from_concept_id"`
	ToConceptID   string    `json:"to_concept_id"`
	Relation      string    `json:"relation"`
	Rationale     string    `json:"rationale,omitempty"`
	Authorship    string    `json:"authorship"`
	Confidence    float32   `json:"confidence"`
	CreatedAt     time.Time `json:"created_at"`
}

type EdgeInput struct {
	FromConceptID string  `json:"from_concept_id"`
	ToConceptID   string  `json:"to_concept_id"`
	Relation      string  `json:"relation"`
	Rationale     string  `json:"rationale,omitempty"`
	Authorship    string  `json:"authorship,omitempty"`
	Confidence    float32 `json:"confidence,omitempty"`
	// An agent draws it rather than the user. Set by the transport.
	ByAgent bool `json:"-"`
}

type ConceptSummary struct {
	ID               string   `json:"id"`
	Slug             string   `json:"slug"`
	Title            string   `json:"title"`
	Kind             string   `json:"kind"`
	Summary          string   `json:"summary,omitempty"`
	Authorship       string   `json:"authorship"`
	EpistemicStatus  string   `json:"epistemic_status"`
	IndependentTexts int      `json:"independent_texts"`
	Contested        bool     `json:"contested"`
	SourceCount      int      `json:"source_count"`
	TopicIDs         []string `json:"topic_ids"`
	Tags             []string `json:"tags"`
	Degree           int      `json:"degree"`
	Score            float64  `json:"score,omitempty"`
}

type EdgeWithPeer struct {
	Edge Edge           `json:"edge"`
	Peer ConceptSummary `json:"peer"`
}

type TopicRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug,omitempty"`
}

type FactEvidence struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
	Claim string `json:"claim"`
	About string `json:"about,omitempty"`
	Quote string `json:"quote,omitempty"`
	Model string `json:"model,omitempty"`
}

type ConceptDetail struct {
	Concept         Concept        `json:"concept"`
	Incoming        []EdgeWithPeer `json:"incoming"`
	Outgoing        []EdgeWithPeer `json:"outgoing"`
	Topics          []TopicRef     `json:"topics"`
	SupportingFacts []FactEvidence `json:"supporting_facts"`
}

type HiddenBridge struct {
	ConceptA   ConceptSummary  `json:"concept_a"`
	ConceptB   ConceptSummary  `json:"concept_b"`
	ViaConcept *ConceptSummary `json:"via_concept,omitempty"`
	ViaSource  string          `json:"via_source,omitempty"`
	SharedTags []string        `json:"shared_tags,omitempty"`
	ViaKind    string          `json:"via_kind"`
	ThemeA     string          `json:"theme_a"`
	ThemeB     string          `json:"theme_b"`
	Score      float64         `json:"score"`
	Rationale  string          `json:"rationale"`
}

type PathResult struct {
	FromID string           `json:"from_id"`
	ToID   string           `json:"to_id"`
	Found  bool             `json:"found"`
	Hops   int              `json:"hops"`
	Nodes  []ConceptSummary `json:"nodes"`
	Edges  []Edge           `json:"edges"`
}

type OverviewStats struct {
	Topics            int `json:"topics"`
	Sources           int `json:"sources"`
	IndexedPages      int `json:"indexed_pages"`
	FrontierWorks     int `json:"frontier_works"`
	Claims            int `json:"claims"`
	Concepts          int `json:"concepts"`
	UserNotes         int `json:"user_notes"`
	Relations         int `json:"relations"`
	HiddenBridges     int `json:"hidden_bridges"`
	ContestedConcepts int `json:"contested_concepts"`
	OpenQuestions     int `json:"open_questions"`
}

type ThemeSummary struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Slug           string   `json:"slug,omitempty"`
	Description    string   `json:"description,omitempty"`
	ParentIDs      []string `json:"parent_ids"`
	ChildIDs       []string `json:"child_ids"`
	ConceptCount   int      `json:"concept_count"`
	SourceCount    int      `json:"source_count"`
	ClaimCount     int      `json:"claim_count"`
	ContestedCount int      `json:"contested_count"`
	Tags           []string `json:"tags"`
}

type ThemeRelation struct {
	ParentID string `json:"parent_id"`
	ChildID  string `json:"child_id"`
	Relation string `json:"relation"`
}

type OpenQuestionItem struct {
	Question     string `json:"question"`
	ConceptID    string `json:"concept_id"`
	ConceptTitle string `json:"concept_title"`
	ThemeName    string `json:"theme_name,omitempty"`
}

type ThemeSuggestionSummary struct {
	ThemeAID       string   `json:"theme_a_id"`
	ThemeAName     string   `json:"theme_a_name"`
	ThemeBID       string   `json:"theme_b_id"`
	ThemeBName     string   `json:"theme_b_name"`
	SharedSources  int      `json:"shared_sources,omitempty"`
	SharedTags     []string `json:"shared_tags,omitempty"`
	SharedConcepts int      `json:"shared_concepts,omitempty"`
	Score          float64  `json:"score"`
	Reason         string   `json:"reason"`
}

type Overview struct {
	Stats             OverviewStats            `json:"stats"`
	Themes            []ThemeSummary           `json:"themes"`
	KeystoneConcepts  []ConceptSummary         `json:"keystone_concepts"`
	HiddenBridges     []HiddenBridge           `json:"hidden_bridges"`
	ContestedConcepts []ConceptSummary         `json:"contested_concepts"`
	OpenQuestions     []OpenQuestionItem       `json:"open_questions"`
	ThemeSuggestions  []ThemeSuggestionSummary `json:"theme_suggestions"`
}

type IdeaNode struct {
	ID               string   `json:"id"`
	Slug             string   `json:"slug,omitempty"`
	Label            string   `json:"label"`
	Summary          string   `json:"summary,omitempty"`
	Kind             string   `json:"kind"`
	Authorship       string   `json:"authorship,omitempty"`
	EpistemicStatus  string   `json:"epistemic_status,omitempty"`
	IndependentTexts int      `json:"independent_texts"`
	Contested        bool     `json:"contested"`
	SourceCount      int      `json:"source_count"`
	TopicIDs         []string `json:"topic_ids"`
	Tags             []string `json:"tags"`
	Degree           int      `json:"degree"`
}

type IdeaEdge struct {
	ID         string  `json:"id"`
	From       string  `json:"from"`
	To         string  `json:"to"`
	Kind       string  `json:"kind"`
	Rationale  string  `json:"rationale,omitempty"`
	Authorship string  `json:"authorship,omitempty"`
	Confidence float32 `json:"confidence,omitempty"`
}

type IdeasGraphStats struct {
	Themes        int `json:"themes"`
	Concepts      int `json:"concepts"`
	UserNotes     int `json:"user_notes"`
	Relations     int `json:"relations"`
	HiddenBridges int `json:"hidden_bridges"`
	Contested     int `json:"contested"`
}

type IdeasGraph struct {
	Nodes []IdeaNode      `json:"nodes"`
	Edges []IdeaEdge      `json:"edges"`
	Stats IdeasGraphStats `json:"stats"`
}

type BootstrapResult struct {
	CreatedConcepts int `json:"created_concepts"`
	UpdatedConcepts int `json:"updated_concepts"`
	CreatedEdges    int `json:"created_edges"`
	TopicsScanned   int `json:"topics_scanned"`
	SkippedFacts    int `json:"skipped_facts"`
}

type ListFilter struct {
	TopicID    string `json:"topic_id,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Authorship string `json:"authorship,omitempty"`
	Status     string `json:"status,omitempty"`
	Query      string `json:"query,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

type ThemeRecord struct {
	ID             string
	Name           string
	Slug           string
	Description    string
	Tags           []string
	SourceCount    int
	ClaimCount     int
	ContestedCount int
	SourceURLs     []string
}

type CorpusStats struct {
	Topics        int
	Sources       int
	IndexedPages  int
	FrontierWorks int
	Claims        int
}

type FactRecord struct {
	ID          string
	TopicID     string
	TopicName   string
	URL         string
	PageTitle   string
	Claim       string
	About       string
	Quote       string
	Model       string
	Embedding   []float32
	Sketch      copies.Sketch
	SameFactIDs []string
	// The owner's agent handed it in; the digester did not draw it.
	Submitted bool
	CreatedAt time.Time
}

type FactContradiction struct {
	FactA string
	FactB string
}

type TurnRecord struct {
	ID          string
	ThreadID    string
	ThreadTitle string
	TopicID     string
	// The topics its thread is scoped to.
	ScopeTopicIDs []string
	Question      string
	AnswerText    string
	DriverName    string
	Model         string
	SourceURLs    []string
	HasConflicts  bool
	Weak          bool
	Abstained     bool
	// At least one claim was confirmed against the sources, or every citation
	// was when an outside agent handed the turn in.
	Verified bool
	// The server's own model wrote it, by the stamp only the server sets.
	ByServer  bool
	Tags      []string
	CreatedAt time.Time
}

// KnowledgeStore abstracts concept, edge, and theme persistence so Postgres or
// a dedicated graph store can back the engine interchangeably.
type KnowledgeStore interface {
	CreateConcept(ctx context.Context, c Concept) (Concept, error)
	// UpsertConceptBySlug replaces only a concept of the same authorship:
	// ErrConflict tells that someone made it their own meanwhile.
	UpsertConceptBySlug(ctx context.Context, c Concept) (Concept, bool, error)
	GetConcept(ctx context.Context, ownerID, conceptID string) (Concept, error)
	GetConceptBySlug(ctx context.Context, ownerID, slug string) (Concept, error)
	ListConcepts(ctx context.Context, ownerID string, filter ListFilter) ([]Concept, error)
	// UpdateConcept saves c if the concept is still as it was at readAt, else
	// ErrConflict. A concept no longer verified takes its verified edges along.
	UpdateConcept(ctx context.Context, c Concept, readAt time.Time) (Concept, error)
	DeleteConcept(ctx context.Context, ownerID, conceptID string) error
	UpsertEdge(ctx context.Context, e Edge) (Edge, bool, error)
	ListEdges(ctx context.Context, ownerID string) ([]Edge, error)
	ListConceptEdges(ctx context.Context, ownerID, conceptID string) ([]Edge, error)
	DeleteEdge(ctx context.Context, ownerID, edgeID string) error
	ListThemes(ctx context.Context, ownerID string) ([]ThemeRecord, error)
	ListThemeRelations(ctx context.Context, ownerID string) ([]ThemeRelation, error)
	CorpusStats(ctx context.Context, ownerID string) (CorpusStats, error)
	FactsByIDs(ctx context.Context, ownerID string, factIDs []string) ([]FactEvidence, error)
}

type FactSource interface {
	ListActiveFacts(ctx context.Context, ownerID, topicID string) ([]FactRecord, int, error)
	ListContradictions(ctx context.Context, factIDs []string) ([]FactContradiction, error)
}

type TurnSource interface {
	GetTurn(ctx context.Context, ownerID, threadID, turnID string) (TurnRecord, error)
}

type PageVerifier interface {
	VerifySources(ctx context.Context, ownerID string, sourceURLs, factIDs []string) (validURLs, validFacts int, err error)
}

// LiveFact is a fact its owner may rest a concept on, and their topics that
// hold its page.
type LiveFact struct {
	ID       string
	URL      string
	TopicIDs []string
}

// EvidenceSource tells which pages and facts are still indexed, current and the
// owner's to use.
type EvidenceSource interface {
	// IndexedPages lists the urls still indexed, whoever's they are: an answer
	// may rest on pages of the shared base.
	IndexedPages(ctx context.Context, urls []string) ([]string, error)
	LiveEvidence(ctx context.Context, ownerID string, sourceURLs, factIDs []string) (urls []string, facts []LiveFact, err error)
}

// ThemeLabeler is ListThemes without the counts, for callers in a hurry.
type ThemeLabeler interface {
	ThemeLabels(ctx context.Context, ownerID string) ([]ThemeRecord, error)
}

// SketchSource gives the stored sketch of each page that has one.
type SketchSource interface {
	Sketches(ctx context.Context, urls []string) (map[string]copies.Sketch, error)
}

func Slugify(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	b.Grow(len(s))

	lastDash := false
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}

	out := strings.Trim(b.String(), "-")
	runes := []rune(out)
	if len(runes) > 80 {
		out = strings.Trim(string(runes[:80]), "-")
	}
	return out
}

func normalizeTag(raw string) string {
	s := strings.ToLower(strings.TrimLeft(strings.TrimSpace(raw), "#"))
	var b strings.Builder
	b.Grow(len(s))

	lastDash := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r) || r == '-':
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '/':
			b.WriteRune(r)
			lastDash = false
		}
	}

	out := strings.Trim(b.String(), "-/")
	runes := []rune(out)
	if len(runes) > 40 {
		out = strings.Trim(string(runes[:40]), "-/")
	}
	return out
}

func normalizeTags(raw []string) []string {
	if len(raw) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		tag := normalizeTag(item)
		if tag == "" {
			continue
		}
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}
	slices.Sort(out)
	if len(out) > 30 {
		out = out[:30]
	}
	return out
}

func normalizeStrings(raw []string) []string {
	if len(raw) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		v := strings.TrimSpace(item)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func conceptSummary(c Concept, degree int, score float64) ConceptSummary {
	return ConceptSummary{
		ID:               c.ID,
		Slug:             c.Slug,
		Title:            c.Title,
		Kind:             c.Kind,
		Summary:          c.Summary,
		Authorship:       c.Authorship,
		EpistemicStatus:  c.EpistemicStatus,
		IndependentTexts: c.IndependentTexts,
		Contested:        c.Contested,
		SourceCount:      len(c.SourceURLs),
		TopicIDs:         nonNilStrings(slices.Clone(c.TopicIDs)),
		Tags:             nonNilStrings(slices.Clone(c.Tags)),
		Degree:           degree,
		Score:            score,
	}
}
