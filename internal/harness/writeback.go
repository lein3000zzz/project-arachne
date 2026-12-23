package harness

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"web-crawler/internal/cite"
	"web-crawler/internal/facts"
	"web-crawler/internal/knowledge"
)

const (
	SynthesisKindThreadTurn   = "thread_turn"
	SynthesisKindEncyclopedia = "encyclopedia"

	defaultExternalModel = "external-agent"
	minClaimQuoteSupport = 0.5
)

// ClaimInput is a candidate fact proposed by an external agent for deterministic
// verification against an indexed page.
type ClaimInput struct {
	URL       string `json:"url"`
	Claim     string `json:"claim"`
	About     string `json:"about,omitempty"`
	Quote     string `json:"quote"`
	AgentName string `json:"agent_name,omitempty"`
	Model     string `json:"model,omitempty"`
}

// ClaimSubmission batches candidate claims from an external agent.
type ClaimSubmission struct {
	Claims    []ClaimInput `json:"claims"`
	AgentName string       `json:"agent_name,omitempty"`
	Model     string       `json:"model,omitempty"`
}

// ClaimDecision records the deterministic gate verdict for one submitted claim.
type ClaimDecision struct {
	Index         int    `json:"index"`
	URL           string `json:"url"`
	Claim         string `json:"claim"`
	Accepted      bool   `json:"accepted"`
	VerifiedQuote string `json:"verified_quote,omitempty"`
	FactID        string `json:"fact_id,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// ClaimGateResult summarizes all claim verification decisions in a submission.
type ClaimGateResult struct {
	Accepted  int             `json:"accepted"`
	Rejected  int             `json:"rejected"`
	Decisions []ClaimDecision `json:"decisions"`
}

// SynthesisSubmission writes a grounded answer turn or encyclopedia entry back
// into Arachne after deterministic citation and ownership validation.
type SynthesisSubmission struct {
	Kind      string   `json:"kind"`      // "thread_turn" or "encyclopedia"
	TargetID  string   `json:"target_id"` // thread ID or lab/topic ID
	Question  string   `json:"question,omitempty"`
	Body      string   `json:"body"`
	CitedURLs []string `json:"cited_urls,omitempty"`
	AgentName string   `json:"agent_name,omitempty"`
	Model     string   `json:"model,omitempty"`
}

// EpistemicStamp records provenance and verification metadata for a write-back.
type EpistemicStamp struct {
	DriverName       string    `json:"driver_name"`
	Model            string    `json:"model"`
	CitedSources     int       `json:"cited_sources"`
	GroundedRate     float64   `json:"grounded_rate"`
	IndependentTexts int       `json:"independent_texts"`
	ConflictsFlagged int       `json:"conflicts_flagged"`
	VerifiedAt       time.Time `json:"verified_at"`
}

// SynthesisGateResult reports the gate outcome and persisted target details.
type SynthesisGateResult struct {
	Accepted      bool           `json:"accepted"`
	Kind          string         `json:"kind"`
	TargetID      string         `json:"target_id"`
	TurnID        string         `json:"turn_id,omitempty"`
	GroundedURLs  []string       `json:"grounded_urls"`
	InvalidURLs   []string       `json:"invalid_urls"`
	CitationCount int            `json:"citation_count"`
	GroundedRate  float64        `json:"grounded_rate"`
	Stamp         EpistemicStamp `json:"stamp"`
	Reason        string         `json:"reason,omitempty"`
}

// IndexedChunk is a single indexed text segment of a source page.
type IndexedChunk struct {
	Ordinal   int
	IndexHash string
	Text      string
}

// ChunkReader loads indexed text chunks for a URL accessible to userID.
type ChunkReader interface {
	ReadChunks(ctx context.Context, userID, pageURL string) ([]IndexedChunk, error)
}

// VerifiedClaim is a claim whose quote matched an indexed chunk verbatim.
type VerifiedClaim struct {
	URL       string
	IndexHash string
	Ordinal   int
	Claim     string
	About     string
	Quote     string
	Model     string
}

// ClaimWriter persists a verified claim into the fact ledger.
type ClaimWriter interface {
	WriteClaim(ctx context.Context, userID string, claim VerifiedClaim) (factID string, err error)
}

// PageChecker verifies which URLs exist in indexed pages accessible to userID.
type PageChecker interface {
	CheckPages(ctx context.Context, userID string, urls []string) (map[string]bool, error)
}

// IndependenceCounter counts the distinct texts behind a set of pages. A
// PageChecker that implements it keeps mirrors from passing for corroboration.
type IndependenceCounter interface {
	IndependentTexts(ctx context.Context, urls []string) (int, error)
}

// VerifiedSynthesis is a synthesis that passed citation and ownership checks.
type VerifiedSynthesis struct {
	Kind         string
	TargetID     string
	Question     string
	Body         string
	GroundedURLs []string
	DriverName   string
	Model        string
	UpdatedBy    string
	Stamp        EpistemicStamp
}

// SynthesisWriter persists verified synthesis into research_turns or topic_entries.
// Implementations must return ErrNotFound when TargetID does not exist or is not
// owned by userID.
type SynthesisWriter interface {
	WriteSynthesis(ctx context.Context, userID string, syn VerifiedSynthesis) (turnID string, err error)
}

// GateOption configures optional settings on Gate.
type GateOption func(*Gate)

func WithGateClock(now func() time.Time) GateOption {
	return func(g *Gate) {
		if now != nil {
			g.now = now
		}
	}
}

// Gate enforces deterministic quote verification and citation grounding before
// writing external agent outputs into Arachne's persistent stores.
type Gate struct {
	chunks    ChunkReader
	claims    ClaimWriter
	pages     PageChecker
	synthesis SynthesisWriter
	now       func() time.Time
}

func NewGate(chunks ChunkReader, claims ClaimWriter, pages PageChecker, synthesis SynthesisWriter, opts ...GateOption) *Gate {
	g := &Gate{
		chunks:    chunks,
		claims:    claims,
		pages:     pages,
		synthesis: synthesis,
		now:       time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(g)
		}
	}
	return g
}

// SubmitClaims verifies every submitted claim deterministically via facts.Locate
// across the source URL's indexed chunks and stores only verbatim matches.
func (g *Gate) SubmitClaims(ctx context.Context, userID string, sub ClaimSubmission) (ClaimGateResult, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return ClaimGateResult{}, fmt.Errorf("%w: user_id is required", ErrInvalid)
	}
	if g.chunks == nil || g.claims == nil {
		return ClaimGateResult{}, fmt.Errorf("%w: claim write-back store is not configured", ErrUnavailable)
	}

	res := ClaimGateResult{
		Decisions: make([]ClaimDecision, 0, len(sub.Claims)),
	}

	chunkCache := make(map[string][]IndexedChunk)

	for i, c := range sub.Claims {
		pageURL := strings.TrimSpace(c.URL)
		claimText := strings.TrimSpace(c.Claim)
		about := strings.TrimSpace(c.About)
		quote := strings.TrimSpace(c.Quote)

		dec := ClaimDecision{
			Index: i,
			URL:   pageURL,
			Claim: claimText,
		}

		if pageURL == "" || claimText == "" || quote == "" {
			dec.Reason = "missing required fields"
			res.Rejected++
			res.Decisions = append(res.Decisions, dec)
			continue
		}

		chunks, cached := chunkCache[pageURL]
		if !cached {
			var err error
			chunks, err = g.chunks.ReadChunks(ctx, userID, pageURL)
			if err != nil {
				return ClaimGateResult{}, err
			}
			chunkCache[pageURL] = chunks
		}

		if len(chunks) == 0 {
			dec.Reason = "source not indexed"
			res.Rejected++
			res.Decisions = append(res.Decisions, dec)
			continue
		}

		var (
			matchedQuote string
			matchedChunk IndexedChunk
			found        bool
		)
		for _, ch := range chunks {
			if located, ok := facts.Locate(quote, ch.Text); ok {
				matchedQuote = located
				matchedChunk = ch
				found = true
				break
			}
		}

		if !found {
			dec.Reason = "quote not found verbatim in source"
			res.Rejected++
			res.Decisions = append(res.Decisions, dec)
			continue
		}

		why := claimUnsupported(claimText, matchedQuote)
		if why == "" && (otherPolarity(claimText, matchedQuote) || otherPolarity(claimText, inContext(matchedChunk.Text, matchedQuote))) {
			why = "claim and quote differ in polarity: one is negated, the other is not"
		}
		if why != "" {
			dec.Reason = why
			res.Rejected++
			res.Decisions = append(res.Decisions, dec)
			continue
		}

		agentName := knowledge.ExternalAgentName(firstNonEmpty(c.AgentName, sub.AgentName))
		modelName := knowledge.ExternalAgentName(firstNonEmpty(c.Model, sub.Model))

		factID, err := g.claims.WriteClaim(ctx, userID, VerifiedClaim{
			URL:       pageURL,
			IndexHash: matchedChunk.IndexHash,
			Ordinal:   matchedChunk.Ordinal,
			Claim:     claimText,
			About:     about,
			Quote:     matchedQuote,
			Model:     formatModelTag(agentName, modelName),
		})
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				dec.Reason = "source not accessible to user"
				res.Rejected++
				res.Decisions = append(res.Decisions, dec)
				continue
			}
			return ClaimGateResult{}, err
		}

		dec.Accepted = true
		dec.VerifiedQuote = matchedQuote
		dec.FactID = factID
		res.Accepted++
		res.Decisions = append(res.Decisions, dec)
	}

	return res, nil
}

// SubmitSynthesis validates inline [n] citations and cited URLs against
// accessible indexed pages, enforces target ownership, and persists verified
// synthesis into research_turns or topic_entries.
func (g *Gate) SubmitSynthesis(ctx context.Context, userID string, sub SynthesisSubmission) (SynthesisGateResult, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return SynthesisGateResult{}, fmt.Errorf("%w: user_id is required", ErrInvalid)
	}
	if g.pages == nil || g.synthesis == nil {
		return SynthesisGateResult{}, fmt.Errorf("%w: synthesis write-back store is not configured", ErrUnavailable)
	}

	kind := strings.ToLower(strings.TrimSpace(sub.Kind))
	targetID := strings.TrimSpace(sub.TargetID)
	question := strings.TrimSpace(sub.Question)
	// The list of sources is rebuilt from cited_urls: a caller's own would keep
	// its numbers when the citations are renumbered, and its [n] are no claims.
	body := stripSourceLists(strings.TrimSpace(sub.Body))

	agentName := knowledge.ExternalAgentName(sub.AgentName)
	stampModel := knowledge.ExternalAgentName(sub.Model)
	modelTag := formatModelTag(agentName, stampModel)
	driverName := agentName
	if driverName == "" {
		driverName = defaultExternalModel
	}
	if stampModel == "" {
		stampModel = modelTag
	}

	baseRes := SynthesisGateResult{
		Kind:         kind,
		TargetID:     targetID,
		GroundedURLs: []string{},
		InvalidURLs:  []string{},
		Stamp: EpistemicStamp{
			DriverName: driverName,
			Model:      stampModel,
			VerifiedAt: g.now().UTC(),
		},
	}

	if kind != SynthesisKindThreadTurn && kind != SynthesisKindEncyclopedia {
		baseRes.Reason = "kind must be thread_turn or encyclopedia"
		return baseRes, nil
	}
	if targetID == "" {
		baseRes.Reason = "target_id is required"
		return baseRes, nil
	}
	if body == "" {
		baseRes.Reason = "body is required"
		return baseRes, nil
	}

	// Preserve positional indices in sub.CitedURLs for [1]..[N] lookup while
	// checking each distinct URL once.
	positionalURLs := make([]string, len(sub.CitedURLs))
	uniqueURLs := make([]string, 0, len(sub.CitedURLs))
	seenURL := make(map[string]struct{}, len(sub.CitedURLs))
	for i, raw := range sub.CitedURLs {
		u := strings.TrimSpace(raw)
		positionalURLs[i] = u
		if u == "" {
			continue
		}
		if _, dup := seenURL[u]; !dup {
			seenURL[u] = struct{}{}
			uniqueURLs = append(uniqueURLs, u)
		}
	}

	accessible := map[string]bool{}
	if len(uniqueURLs) > 0 {
		var err error
		accessible, err = g.pages.CheckPages(ctx, userID, uniqueURLs)
		if err != nil {
			return SynthesisGateResult{}, err
		}
	}

	grounded := make([]string, 0, len(uniqueURLs))
	invalid := make([]string, 0)
	for _, u := range uniqueURLs {
		if accessible[u] {
			grounded = append(grounded, u)
		} else {
			invalid = append(invalid, u)
		}
	}

	inlineRefs := cite.In(body)

	baseRes.GroundedURLs = grounded
	baseRes.InvalidURLs = invalid
	baseRes.Stamp.CitedSources = len(grounded)
	baseRes.Stamp.IndependentTexts = len(grounded)

	if len(inlineRefs) == 0 {
		baseRes.CitationCount = 0
		baseRes.GroundedRate = 0
		baseRes.Stamp.GroundedRate = 0
		baseRes.Reason = "synthesis must include at least one valid [n] citation"
		return baseRes, nil
	}

	groundedRefs := 0
	for _, n := range inlineRefs {
		if n >= 1 && n <= len(positionalURLs) {
			u := positionalURLs[n-1]
			if u != "" && accessible[u] {
				groundedRefs++
			}
		}
	}

	citationCount := len(inlineRefs)
	groundedRate := roundRate(float64(groundedRefs) / float64(len(inlineRefs)))

	baseRes.CitationCount = citationCount
	baseRes.GroundedRate = groundedRate
	baseRes.Stamp.GroundedRate = groundedRate

	if groundedRefs == 0 {
		baseRes.Reason = "all cited URLs are invalid or unindexed"
		return baseRes, nil
	}
	if groundedRefs < len(inlineRefs) {
		baseRes.Reason = "all inline [n] citations must resolve to accessible indexed sources"
		return baseRes, nil
	}
	if len(invalid) > 0 {
		baseRes.Reason = "cited_urls contains invalid or unindexed sources"
		return baseRes, nil
	}

	// Keep inline [n] numbers consistent with the deduplicated source list.
	canonicalIndex := make(map[string]int, len(grounded))
	for i, u := range grounded {
		canonicalIndex[u] = i + 1
	}
	indexMap := make(map[int]int, len(positionalURLs))
	for i, u := range positionalURLs {
		if n, ok := canonicalIndex[u]; ok {
			indexMap[i+1] = n
		}
	}
	needsRewrite := false
	for _, n := range inlineRefs {
		if indexMap[n] != n {
			needsRewrite = true
			break
		}
	}
	if needsRewrite {
		body = renumberLists(rewriteCitations(body, indexMap), positionalURLs, indexMap)
	}

	if counter, ok := g.pages.(IndependenceCounter); ok {
		// A URL listed and never cited supports nothing.
		var cited []string
		for _, n := range inlineRefs {
			cited = append(cited, positionalURLs[n-1])
		}
		distinct, err := counter.IndependentTexts(ctx, cited)
		if err != nil {
			return SynthesisGateResult{}, err
		}
		baseRes.Stamp.IndependentTexts = distinct
	}

	turnID, err := g.synthesis.WriteSynthesis(ctx, userID, VerifiedSynthesis{
		Kind:         kind,
		TargetID:     targetID,
		Question:     question,
		Body:         body,
		GroundedURLs: grounded,
		DriverName:   driverName,
		Model:        modelTag,
		UpdatedBy:    modelTag,
		Stamp:        baseRes.Stamp,
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			baseRes.Reason = "target not found or not owned by user"
			return baseRes, nil
		}
		return SynthesisGateResult{}, err
	}

	baseRes.Accepted = true
	baseRes.TurnID = turnID
	return baseRes, nil
}

// Service bundles evidence briefing and deterministic write-back gates behind a
// single facade suitable for HTTP and MCP handlers.
type Service struct {
	brief *BriefService
	gate  *Gate
}

func NewService(brief *BriefService, gate *Gate) *Service {
	return &Service{brief: brief, gate: gate}
}

func (s *Service) BuildBrief(ctx context.Context, userID string, req BriefRequest) (Brief, error) {
	if s == nil || s.brief == nil {
		return Brief{}, ErrUnavailable
	}
	return s.brief.BuildBrief(ctx, userID, req)
}

func (s *Service) SubmitClaims(ctx context.Context, userID string, sub ClaimSubmission) (ClaimGateResult, error) {
	if s == nil || s.gate == nil {
		return ClaimGateResult{}, ErrUnavailable
	}
	return s.gate.SubmitClaims(ctx, userID, sub)
}

func (s *Service) SubmitSynthesis(ctx context.Context, userID string, sub SynthesisSubmission) (SynthesisGateResult, error) {
	if s == nil || s.gate == nil {
		return SynthesisGateResult{}, ErrUnavailable
	}
	return s.gate.SubmitSynthesis(ctx, userID, sub)
}

func formatModelTag(agentName, model string) string {
	agentName = strings.TrimSpace(agentName)
	model = strings.TrimSpace(model)
	switch {
	case agentName != "" && model != "":
		return agentName + "/" + model
	case agentName != "":
		return agentName
	case model != "":
		return model
	default:
		return defaultExternalModel
	}
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func roundRate(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func rewriteCitations(body string, indexMap map[int]int) string {
	return cite.Replace(body, func(nums []int) string {
		mapped := make([]string, 0, len(nums))
		seen := make(map[int]struct{}, len(nums))
		for _, old := range nums {
			n, ok := indexMap[old]
			if !ok {
				n = old
			}
			if _, dup := seen[n]; dup {
				continue
			}
			seen[n] = struct{}{}
			mapped = append(mapped, strconv.Itoa(n))
		}
		if len(mapped) == 0 {
			return ""
		}
		return "[" + strings.Join(mapped, ", ") + "]"
	})
}

func claimUnsupported(claim, quote string) string {
	have := make(map[string]bool)
	for _, w := range tokenizeWords(quote) {
		have[w] = true
		have[stemWord(w)] = true
	}

	var content, held int
	for _, w := range tokenizeWords(claim) {
		runes := []rune(w)
		number := len(runes) > 0 && unicode.IsDigit(runes[0])

		switch {
		case number && !have[w]:
			return "claim contains a number not present in quote: " + w
		case number || len(runes) >= 4:
			content++
			if have[stemWord(w)] {
				held++
			}
		}
	}

	if content == 0 || float64(held)/float64(content) < minClaimQuoteSupport {
		return fmt.Sprintf("claim not supported by quote (%d of %d content words matched)", held, content)
	}

	return ""
}

func tokenizeWords(s string) []string {
	var out []string
	start := -1
	for i, r := range s {
		in := unicode.IsLetter(r) || unicode.IsDigit(r)
		switch {
		case in && start < 0:
			start = i
		case !in && start >= 0:
			out = append(out, strings.ToLower(s[start:i]))
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, strings.ToLower(s[start:]))
	}
	return out
}

func stemWord(w string) string {
	if r := []rune(w); len(r) > 5 {
		return string(r[:5])
	}
	return w
}
