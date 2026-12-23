// Package threads implements persistent multi-turn research threads with
// deterministic evidence aggregation, follow-up contextualization, auto-routing,
// and user-initiated web lookup, counter-evidence, comparison, and topic promotion.
package threads

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"web-crawler/internal/answer"
	"web-crawler/internal/brain"
	"web-crawler/internal/cite"
	"web-crawler/internal/harness"
	"web-crawler/internal/weblookup"

	"github.com/google/uuid"
)

var (
	ErrNotFound      = errors.New("research thread not found")
	ErrTurnNotFound  = errors.New("research turn not found")
	ErrTopicNotFound = errors.New("a topic in the scope was not found")
	ErrInvalid       = errors.New("invalid research thread request")
	ErrUnavailable   = errors.New("service unavailable")
)

const (
	KindAnswer   = "answer"
	KindWebFetch = "web_fetch"
	KindCounter  = "counter"
	KindSearch   = "search"

	ModeAnswer    = "answer"
	ModeDecompose = "decompose"
	ModeSearch    = "search"
)

// Thread represents a multi-turn research conversation scoped by user tags and
// optionally linked to a Topic (Lab).
type Thread struct {
	ID          uuid.UUID `json:"id"`
	OwnerID     string    `json:"owner_id"`
	Title       string    `json:"title"`
	IncludeTags []string  `json:"include_tags"`
	ExcludeTags []string  `json:"exclude_tags"`
	MatchMode   string    `json:"match_mode"`
	// Topics its questions are answered from, beside the tags. TopicID is the
	// topic the thread was saved as.
	IncludeTopicIDs []uuid.UUID `json:"include_topic_ids"`
	// Those of them deleted since.
	MissingTopicIDs []uuid.UUID  `json:"missing_topic_ids,omitempty"`
	TopicID         *uuid.UUID   `json:"topic_id,omitempty"`
	TurnCount       int          `json:"turn_count"`
	SourceCount     int          `json:"source_count"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
	Turns           []Turn       `json:"turns,omitempty"`
	Evidence        EvidenceRail `json:"evidence"`
}

// TurnEpistemicStamp records provenance, grounding metrics, and cross-agent
// second opinions attached to a research turn.
type TurnEpistemicStamp struct {
	DriverID         string                  `json:"driver_id,omitempty"`
	DriverName       string                  `json:"driver_name,omitempty"`
	Model            string                  `json:"model,omitempty"`
	CitedSources     int                     `json:"cited_sources"`
	GroundedRate     float64                 `json:"grounded_rate"`
	IndependentTexts int                     `json:"independent_texts"`
	ConflictsFlagged int                     `json:"conflicts_flagged"`
	VerifiedAt       time.Time               `json:"verified_at,omitempty"`
	SecondOpinions   []harness.SecondOpinion `json:"second_opinions,omitempty"`
}

// Turn is a single exchange or explicit user action recorded in a Thread.
type Turn struct {
	ID             uuid.UUID                  `json:"id"`
	ThreadID       uuid.UUID                  `json:"thread_id"`
	Seq            int                        `json:"seq"`
	Kind           string                     `json:"kind"`
	Question       string                     `json:"question"`
	ResolvedQuery  string                     `json:"resolved_query"`
	RoutedMode     string                     `json:"routed_mode"`
	AnswerText     string                     `json:"answer_text"`
	Weak           bool                       `json:"weak"`
	Abstained      bool                       `json:"abstained"`
	NeedsWebLookup bool                       `json:"needs_web_lookup"`
	SuggestedTags  []string                   `json:"suggested_tags"`
	Sources        []answer.Source            `json:"sources"`
	Verification   *answer.Verification       `json:"verification,omitempty"`
	Conflicts      []answer.Conflict          `json:"conflicts"`
	Hops           []answer.SubHop            `json:"hops"`
	Counter        []weblookup.CounterFinding `json:"counter"`
	Compare        *answer.CompareResult      `json:"compare,omitempty"`
	ScopeSummary   string                     `json:"scope_summary"`
	Model          string                     `json:"model"`
	DurationMs     int64                      `json:"duration_ms"`
	CreatedAt      time.Time                  `json:"created_at"`
	DriverID       string                     `json:"driver_id,omitempty"`
	DriverName     string                     `json:"driver_name,omitempty"`
	EpistemicStamp *TurnEpistemicStamp        `json:"epistemic_stamp,omitempty"`
	// An outside agent handed it in through the harness gate.
	WriteBack bool `json:"write_back,omitempty"`
}

// EvidenceRail aggregates deduplicated sources, conflicts, counter-evidence,
// and verification totals deterministically across non-weak turns of a thread.
type EvidenceRail struct {
	Sources          []RailSource   `json:"sources"`
	Conflicts        []RailConflict `json:"conflicts"`
	Counters         []RailCounter  `json:"counters"`
	TotalVerified    int            `json:"total_verified"`
	TotalSupported   int            `json:"total_supported"`
	TotalUnsupported int            `json:"total_unsupported"`
}

// RailSource is a deduplicated source cited across one or more turns.
type RailSource struct {
	URL           string     `json:"url"`
	Title         string     `json:"title"`
	Domain        string     `json:"domain"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
	CitedInTurns  []int      `json:"cited_in_turns"`
	VerifiedCount int        `json:"verified_count"`
}

// RailConflict is a source disagreement surfaced during a turn.
type RailConflict struct {
	TurnSeq int    `json:"turn_seq"`
	A       int    `json:"a"`
	B       int    `json:"b"`
	URLA    string `json:"url_a,omitempty"`
	URLB    string `json:"url_b,omitempty"`
	About   string `json:"about"`
	QuoteA  string `json:"quote_a"`
	QuoteB  string `json:"quote_b"`
}

// RailCounter is a counter-evidence finding surfaced in the thread.
type RailCounter struct {
	TurnSeq int              `json:"turn_seq"`
	URL     string           `json:"url"`
	Title   string           `json:"title"`
	Snippet string           `json:"snippet"`
	Stance  weblookup.Stance `json:"stance"`
	Reason  string           `json:"reason,omitempty"`
}

type CreateRequest struct {
	Title           string      `json:"title,omitempty"`
	IncludeTags     []string    `json:"include_tags,omitempty"`
	ExcludeTags     []string    `json:"exclude_tags,omitempty"`
	MatchMode       string      `json:"match_mode,omitempty"`
	IncludeTopicIDs []uuid.UUID `json:"include_topic_ids,omitempty"`
	TopicID         *uuid.UUID  `json:"topic_id,omitempty"`
}

// ScopeUpdate replaces a thread's scope. Nil IncludeTopicIDs leave its topics
// as they are.
type ScopeUpdate struct {
	IncludeTags     []string     `json:"include_tags,omitempty"`
	ExcludeTags     []string     `json:"exclude_tags,omitempty"`
	MatchMode       string       `json:"match_mode,omitempty"`
	IncludeTopicIDs *[]uuid.UUID `json:"include_topic_ids,omitempty"`
}

type AskRequest struct {
	Question   string `json:"question"`
	SearchOnly bool   `json:"search_only,omitempty"`
	DriverID   string `json:"driver_id,omitempty"`
}

type FetchRequest struct {
	Question string     `json:"question,omitempty"`
	TurnID   *uuid.UUID `json:"turn_id,omitempty"`
	Tags     []string   `json:"tags,omitempty"`
}

type FetchResult struct {
	Turn        Turn     `json:"turn"`
	FetchedURLs []string `json:"fetched_urls"`
	Tags        []string `json:"tags"`
}

type ChallengeRequest struct {
	Claim  string     `json:"claim,omitempty"`
	TurnID *uuid.UUID `json:"turn_id,omitempty"`
}

type PromoteRequest struct {
	Name         string   `json:"name"`
	Description  string   `json:"description,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	IntentPreset string   `json:"intent_preset,omitempty"`
	CustomIntent string   `json:"custom_intent,omitempty"`
}

type PromoteResult struct {
	TopicID       uuid.UUID `json:"topic_id"`
	Name          string    `json:"name"`
	Tags          []string  `json:"tags"`
	SourcesLinked int       `json:"sources_linked"`
}

func emptyEvidenceRail() EvidenceRail {
	return EvidenceRail{
		Sources:   []RailSource{},
		Conflicts: []RailConflict{},
		Counters:  []RailCounter{},
	}
}

// BuildEvidenceRail deterministically aggregates sources, conflicts, counters,
// and verification totals across a thread's turns without any LLM calls.
func BuildEvidenceRail(turns []Turn) EvidenceRail {
	rail := emptyEvidenceRail()
	if len(turns) == 0 {
		return rail
	}

	type srcAccum struct {
		src   RailSource
		order int
	}

	sourcesByURL := make(map[string]*srcAccum)
	countersByURL := make(map[string]int)
	nextOrder := 0

	for _, turn := range turns {
		for _, cf := range turn.Counter {
			u := strings.TrimSpace(cf.URL)
			if u == "" {
				continue
			}

			rc := RailCounter{
				TurnSeq: turn.Seq,
				URL:     u,
				Title:   cf.Title,
				Snippet: cf.Snippet,
				Stance:  cf.Stance,
				Reason:  cf.Reason,
			}

			if idx, ok := countersByURL[u]; ok {
				if counterStanceRank(rc.Stance) < counterStanceRank(rail.Counters[idx].Stance) {
					rail.Counters[idx] = rc
				}
				continue
			}

			countersByURL[u] = len(rail.Counters)
			rail.Counters = append(rail.Counters, rc)
		}

		if turn.Weak {
			continue
		}

		numToURL := make(map[int]string, len(turn.Sources))
		for _, src := range turn.Sources {
			u := strings.TrimSpace(src.URL)
			if u == "" {
				continue
			}
			numToURL[src.N] = u

			acc, ok := sourcesByURL[u]
			if !ok {
				acc = &srcAccum{
					src: RailSource{
						URL:          u,
						Title:        strings.TrimSpace(src.Title),
						Domain:       sourceDomain(src.Host, u),
						PublishedAt:  src.Published,
						CitedInTurns: []int{turn.Seq},
					},
					order: nextOrder,
				}
				nextOrder++
				sourcesByURL[u] = acc
				continue
			}

			if acc.src.Title == "" && strings.TrimSpace(src.Title) != "" {
				acc.src.Title = strings.TrimSpace(src.Title)
			}
			if acc.src.PublishedAt == nil && src.Published != nil {
				acc.src.PublishedAt = src.Published
			}
			if !slices.Contains(acc.src.CitedInTurns, turn.Seq) {
				acc.src.CitedInTurns = append(acc.src.CitedInTurns, turn.Seq)
			}
		}

		if turn.Verification != nil && len(turn.Verification.Claims) > 0 {
			for _, claim := range turn.Verification.Claims {
				switch claim.Verdict {
				case answer.Supported:
					rail.TotalVerified++
					rail.TotalSupported++
					for _, n := range claim.Cites {
						if u, ok := numToURL[n]; ok {
							if acc, ok := sourcesByURL[u]; ok {
								acc.src.VerifiedCount++
							}
						}
					}
				case answer.Partly:
					rail.TotalVerified++
				case answer.Unsupported:
					rail.TotalVerified++
					rail.TotalUnsupported++
				}
			}
		} else if len(turn.Hops) > 0 {
			for _, hop := range turn.Hops {
				rail.TotalVerified += hop.VerifiedCount
				rail.TotalSupported += hop.SupportedCount
			}
		}

		conflicts := turn.Conflicts
		if len(conflicts) == 0 && turn.Verification != nil && len(turn.Verification.Conflicts) > 0 {
			conflicts = turn.Verification.Conflicts
		}
		for _, c := range conflicts {
			rail.Conflicts = append(rail.Conflicts, RailConflict{
				TurnSeq: turn.Seq,
				A:       c.A,
				B:       c.B,
				URLA:    numToURL[c.A],
				URLB:    numToURL[c.B],
				About:   c.About,
				QuoteA:  c.QuoteA,
				QuoteB:  c.QuoteB,
			})
		}
	}

	ordered := make([]*srcAccum, 0, len(sourcesByURL))
	for _, acc := range sourcesByURL {
		slices.Sort(acc.src.CitedInTurns)
		ordered = append(ordered, acc)
	}

	slices.SortFunc(ordered, func(a, b *srcAccum) int {
		return cmp.Or(
			cmp.Compare(len(b.src.CitedInTurns), len(a.src.CitedInTurns)),
			cmp.Compare(b.src.VerifiedCount, a.src.VerifiedCount),
			cmp.Compare(a.order, b.order),
		)
	})

	rail.Sources = make([]RailSource, len(ordered))
	for i, acc := range ordered {
		rail.Sources[i] = acc.src
	}

	return rail
}

// ParseInlineTags extracts inline #tag and -#tag scope overrides from a
// question and returns the cleaned question text alongside normalized tags.
func ParseInlineTags(raw string) (clean string, include []string, exclude []string) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return "", nil, nil
	}

	kept := make([]string, 0, len(fields))
	var incRaw, excRaw []string

	for _, tok := range fields {
		trimmed := strings.TrimRight(tok, ",.;:!?")
		switch {
		case strings.HasPrefix(trimmed, "-#") && isInlineTagBody(trimmed[2:]):
			if tag := brain.NormalizeTag(trimmed[2:]); tag != "" {
				excRaw = append(excRaw, tag)
				continue
			}
		case strings.HasPrefix(trimmed, "#") && isInlineTagBody(trimmed[1:]):
			if tag := brain.NormalizeTag(trimmed[1:]); tag != "" {
				incRaw = append(incRaw, tag)
				continue
			}
		}

		kept = append(kept, tok)
	}

	return strings.TrimSpace(strings.Join(kept, " ")), brain.NormalizeTags(incRaw), brain.NormalizeTags(excRaw)
}

func isInlineTagBody(body string) bool {
	if body == "" {
		return false
	}
	for _, r := range body {
		return unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	return false
}

func sourceDomain(host, rawURL string) string {
	if h := strings.TrimSpace(host); h != "" {
		return strings.ToLower(h)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

func counterStanceRank(s weblookup.Stance) int {
	switch s {
	case weblookup.StanceChallenges:
		return 0
	case weblookup.StanceNuances:
		return 1
	case weblookup.StanceUnclear:
		return 2
	case weblookup.StanceSupports:
		return 3
	default:
		return 2
	}
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilTopics(ids []uuid.UUID) []uuid.UUID {
	if ids == nil {
		return []uuid.UUID{}
	}
	return ids
}

func nonNilSources(s []answer.Source) []answer.Source {
	if s == nil {
		return []answer.Source{}
	}
	return s
}

func nonNilConflicts(c []answer.Conflict) []answer.Conflict {
	if c == nil {
		return []answer.Conflict{}
	}
	return c
}

func nonNilHops(h []answer.SubHop) []answer.SubHop {
	if h == nil {
		return []answer.SubHop{}
	}
	return h
}

func nonNilCounters(c []weblookup.CounterFinding) []weblookup.CounterFinding {
	if c == nil {
		return []weblookup.CounterFinding{}
	}
	return c
}

func computeTurnEpistemicStamp(turn Turn, fallbackModel string, now time.Time) *TurnEpistemicStamp {
	sourceByNum := make(map[int]answer.Source, len(turn.Sources))
	for i, src := range turn.Sources {
		n := src.N
		if n <= 0 {
			n = i + 1
		}
		sourceByNum[n] = src
	}

	refs := cite.In(turn.AnswerText)
	citedValid := 0
	independent := make(map[string]struct{}, len(refs))
	for _, n := range refs {
		src, ok := sourceByNum[n]
		if !ok {
			continue
		}
		citedValid++
		key := strings.TrimSpace(src.URL)
		if key == "" {
			key = fmt.Sprintf("#%d", n)
		}
		independent[key] = struct{}{}
	}

	groundedRate := 0.0
	verified, supported := 0, 0
	if turn.Verification != nil && len(turn.Verification.Claims) > 0 {
		for _, c := range turn.Verification.Claims {
			switch c.Verdict {
			case answer.Supported:
				supported++
				verified++
			case answer.Partly, answer.Unsupported:
				verified++
			}
		}
	}
	switch {
	case verified > 0:
		groundedRate = roundRate(float64(supported) / float64(verified))
	case len(refs) > 0:
		groundedRate = roundRate(float64(citedValid) / float64(len(refs)))
	}

	conflictsCount := len(turn.Conflicts)
	if conflictsCount == 0 && turn.Verification != nil {
		conflictsCount = len(turn.Verification.Conflicts)
	}

	model := strings.TrimSpace(turn.Model)
	if model == "" {
		model = strings.TrimSpace(fallbackModel)
	}

	return &TurnEpistemicStamp{
		DriverID:         strings.TrimSpace(turn.DriverID),
		DriverName:       strings.TrimSpace(turn.DriverName),
		Model:            model,
		CitedSources:     citedValid,
		GroundedRate:     groundedRate,
		IndependentTexts: len(independent),
		ConflictsFlagged: conflictsCount,
		VerifiedAt:       now.UTC(),
	}
}

func roundRate(v float64) float64 {
	return math.Round(v*10000) / 10000
}
