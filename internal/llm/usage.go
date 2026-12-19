package llm

import (
	"context"
	"errors"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	// ErrBackgroundPaused is returned without calling the model when background
	// loops are paused via the usage tracker.
	ErrBackgroundPaused = errors.New("background LLM calls are paused")
	// ErrBudgetExceeded is returned when an active hourly call cap or daily
	// token cap would be exceeded.
	ErrBudgetExceeded = errors.New("LLM usage budget exceeded")
)

const (
	ScopeAnswer     = "answer"
	ScopeVerify     = "verify"
	ScopeDigest     = "digest"
	ScopeRelate     = "relate"
	ScopeResearch   = "research"
	ScopeArtifact   = "artifact"
	ScopeHypothesis = "hypothesis"
	ScopeMatrix     = "matrix"
	ScopeOther      = "other"
)

const recentCallLimit = 50

type usageScopeKey struct{}
type backgroundKey struct{}

type usageScope struct {
	scope string
	labID string
}

// WithUsageScope tags ctx with the logical caller scope and optional lab ID.
// Empty fields preserve any value already present on ctx so inner calls can
// refine the scope without dropping an enclosing lab ID.
func WithUsageScope(ctx context.Context, scope, labID string) context.Context {
	prev, _ := ctx.Value(usageScopeKey{}).(usageScope)

	if scope == "" {
		scope = prev.scope
	}

	if labID == "" {
		labID = prev.labID
	}

	return context.WithValue(ctx, usageScopeKey{}, usageScope{scope: scope, labID: labID})
}

// UsageScopeFrom returns the normalized scope and lab ID stored on ctx.
func UsageScopeFrom(ctx context.Context) (scope, labID string) {
	v, ok := ctx.Value(usageScopeKey{}).(usageScope)
	if !ok {
		return ScopeOther, ""
	}

	return normalizeScope(v.scope), v.labID
}

// WithBackground marks ctx as originating from a background loop (such as
// digest or relate) that can be paused independently of interactive requests.
func WithBackground(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

// IsBackground reports whether ctx was tagged with WithBackground.
func IsBackground(ctx context.Context) bool {
	v, _ := ctx.Value(backgroundKey{}).(bool)
	return v
}

func normalizeScope(scope string) string {
	switch scope {
	case ScopeAnswer, ScopeVerify, ScopeDigest, ScopeRelate,
		ScopeResearch, ScopeArtifact, ScopeHypothesis, ScopeMatrix:
		return scope
	default:
		return ScopeOther
	}
}

// UsageConfig sets optional guardrails and initial pause state for a tracker.
// Zero values for limits mean unlimited.
type UsageConfig struct {
	MaxCallsPerHour int  `json:"max_calls_per_hour"`
	MaxTokensPerDay int  `json:"max_tokens_per_day"`
	PauseBackground bool `json:"pause_background"`
}

// UsageStats aggregates call, token, and timing metrics.
type UsageStats struct {
	Calls            int64      `json:"calls"`
	Errors           int64      `json:"errors"`
	PromptTokens     int64      `json:"prompt_tokens"`
	CompletionTokens int64      `json:"completion_tokens"`
	CachedTokens     int64      `json:"cached_tokens"`
	EstimatedTokens  int64      `json:"estimated_tokens"`
	TotalDurationMs  int64      `json:"total_duration_ms"`
	LastCallAt       *time.Time `json:"last_call_at,omitempty"`
}

// CallRecord captures a single LLM call for debugging and recent-call views.
type CallRecord struct {
	At               time.Time `json:"at"`
	Scope            string    `json:"scope"`
	LabID            string    `json:"lab_id,omitempty"`
	Model            string    `json:"model"`
	Background       bool      `json:"background,omitempty"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	CachedTokens     int       `json:"cached_tokens,omitempty"`
	EstimatedTokens  int       `json:"estimated_tokens,omitempty"`
	DurationMs       int64     `json:"duration_ms"`
	Error            string    `json:"error,omitempty"`
}

// UsageLimits reports active budget caps alongside current rolling-window usage.
type UsageLimits struct {
	MaxCallsPerHour int   `json:"max_calls_per_hour"`
	MaxTokensPerDay int   `json:"max_tokens_per_day"`
	CallsLastHour   int   `json:"calls_last_hour"`
	TokensLastDay   int64 `json:"tokens_last_day"`
}

// UsageSnapshot is a point-in-time view of global tracker metrics.
type UsageSnapshot struct {
	Totals           UsageStats            `json:"totals"`
	ByScope          map[string]UsageStats `json:"by_scope"`
	Recent           []CallRecord          `json:"recent"`
	BackgroundPaused bool                  `json:"background_paused"`
	Limits           UsageLimits           `json:"limits"`
}

// LabUsageSnapshot is a point-in-time view of metrics scoped to a single lab.
type LabUsageSnapshot struct {
	LabID   string                `json:"lab_id"`
	Totals  UsageStats            `json:"totals"`
	ByScope map[string]UsageStats `json:"by_scope"`
	Recent  []CallRecord          `json:"recent"`
}

type tokenEvent struct {
	at     time.Time
	tokens int64
}

type usageState struct {
	mu               sync.Mutex
	cfg              UsageConfig
	backgroundPaused bool
	now              func() time.Time

	totals     UsageStats
	byScope    map[string]UsageStats
	byLab      map[string]UsageStats
	byLabScope map[string]map[string]UsageStats

	hourCalls   []time.Time
	dayTokens   []tokenEvent
	dayTokenSum int64

	recent      [recentCallLimit]CallRecord
	recentNext  int
	recentCount int
}

// UsageTracker wraps a Client to record token usage, enforce optional rolling
// budgets, and allow pausing background calls live.
type UsageTracker struct {
	inner Client
	state *usageState
}

// NewUsageTracker creates a tracker wrapping client with the given config.
func NewUsageTracker(client Client, cfg UsageConfig) *UsageTracker {
	return &UsageTracker{
		inner: client,
		state: &usageState{
			cfg:              cfg,
			backgroundPaused: cfg.PauseBackground,
			now:              time.Now,
			byScope:          map[string]UsageStats{},
			byLab:            map[string]UsageStats{},
			byLabScope:       map[string]map[string]UsageStats{},
		},
	}
}

// Wrap returns another tracked client sharing the same counters, budgets, and
// pause state — useful when verification runs on a second model client.
func (t *UsageTracker) Wrap(client Client) Client {
	if client == nil {
		return nil
	}

	return &UsageTracker{inner: client, state: t.state}
}

// Model delegates to the wrapped client.
func (t *UsageTracker) Model() string {
	if t.inner == nil {
		return ""
	}

	return t.inner.Model()
}

// ModelFor implements ContextModel by delegating to the wrapped client.
func (t *UsageTracker) ModelFor(ctx context.Context) string {
	if t.inner == nil {
		return ""
	}

	return ModelOf(ctx, t.inner)
}

// WaitTurn delegates turn-taking when wrapping a gated background client.
func (t *UsageTracker) WaitTurn(ctx context.Context) error {
	if t.inner == nil {
		return nil
	}

	return WaitTurn(ctx, t.inner)
}

// SetBackgroundPaused pauses or resumes calls tagged with WithBackground.
func (t *UsageTracker) SetBackgroundPaused(paused bool) {
	t.state.mu.Lock()
	t.state.backgroundPaused = paused
	t.state.mu.Unlock()
}

// BackgroundPaused reports whether background calls are currently paused.
func (t *UsageTracker) BackgroundPaused() bool {
	t.state.mu.Lock()
	paused := t.state.backgroundPaused
	t.state.mu.Unlock()

	return paused
}

// Stream enforces pause and budget guardrails before delegating to the wrapped
// client, then records usage, timing, and error stats.
func (t *UsageTracker) Stream(ctx context.Context, req Request, onDelta func(string) error) (Response, error) {
	if t.inner == nil {
		return Response{}, ErrNoModel
	}

	bg := IsBackground(ctx)
	started, err := t.state.admit(bg)
	if err != nil {
		return Response{}, err
	}

	resp, err := t.inner.Stream(ctx, req, onDelta)

	finished := t.state.now()
	durationMs := max(finished.Sub(started).Milliseconds(), 0)
	scope, labID := UsageScopeFrom(ctx)
	model := ModelOf(ctx, t.inner)

	prompt := resp.Usage.InputTokens
	completion := resp.Usage.OutputTokens
	cached := resp.Usage.CachedTokens

	estimated := 0
	if err == nil || resp.Text != "" || len(resp.ToolCalls) > 0 {
		if prompt == 0 {
			estimated += estimateRequestTokens(req)
		}

		if completion == 0 {
			estimated += estimateResponseTokens(resp)
		}
	}

	rec := CallRecord{
		At:               finished,
		Scope:            scope,
		LabID:            labID,
		Model:            model,
		Background:       bg,
		PromptTokens:     prompt,
		CompletionTokens: completion,
		CachedTokens:     cached,
		EstimatedTokens:  estimated,
		DurationMs:       durationMs,
	}
	if err != nil {
		rec.Error = err.Error()
	}

	t.state.record(rec, err != nil)

	return resp, err
}

// Snapshot returns a thread-safe copy of global usage metrics, recent calls,
// background pause state, and rolling budget consumption.
func (t *UsageTracker) Snapshot() UsageSnapshot {
	s := t.state
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	s.pruneLocked(now)

	byScope := make(map[string]UsageStats, len(s.byScope))
	for k, v := range s.byScope {
		byScope[k] = copyStats(v)
	}

	return UsageSnapshot{
		Totals:           copyStats(s.totals),
		ByScope:          byScope,
		Recent:           s.recentLocked(""),
		BackgroundPaused: s.backgroundPaused,
		Limits: UsageLimits{
			MaxCallsPerHour: s.cfg.MaxCallsPerHour,
			MaxTokensPerDay: s.cfg.MaxTokensPerDay,
			CallsLastHour:   len(s.hourCalls),
			TokensLastDay:   s.dayTokenSum,
		},
	}
}

// LabSnapshot returns a thread-safe copy of metrics recorded for labID.
func (t *UsageTracker) LabSnapshot(labID string) LabUsageSnapshot {
	s := t.state
	s.mu.Lock()
	defer s.mu.Unlock()

	byScope := map[string]UsageStats{}
	if scopes, ok := s.byLabScope[labID]; ok {
		byScope = make(map[string]UsageStats, len(scopes))
		for k, v := range scopes {
			byScope[k] = copyStats(v)
		}
	}

	return LabUsageSnapshot{
		LabID:   labID,
		Totals:  copyStats(s.byLab[labID]),
		ByScope: byScope,
		Recent:  s.recentLocked(labID),
	}
}

func (s *usageState) admit(background bool) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if background && s.backgroundPaused {
		return time.Time{}, ErrBackgroundPaused
	}

	now := s.now()
	s.pruneLocked(now)

	if s.cfg.MaxCallsPerHour > 0 && len(s.hourCalls) >= s.cfg.MaxCallsPerHour {
		return time.Time{}, ErrBudgetExceeded
	}

	if s.cfg.MaxTokensPerDay > 0 && s.dayTokenSum >= int64(s.cfg.MaxTokensPerDay) {
		return time.Time{}, ErrBudgetExceeded
	}

	s.hourCalls = append(s.hourCalls, now)

	return now, nil
}

func (s *usageState) record(rec CallRecord, failed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	apply := func(st *UsageStats) {
		st.Calls++
		if failed {
			st.Errors++
		}

		st.PromptTokens += int64(rec.PromptTokens)
		st.CompletionTokens += int64(rec.CompletionTokens)
		st.CachedTokens += int64(rec.CachedTokens)
		st.EstimatedTokens += int64(rec.EstimatedTokens)
		st.TotalDurationMs += rec.DurationMs

		ts := rec.At
		st.LastCallAt = &ts
	}

	apply(&s.totals)

	sc := s.byScope[rec.Scope]
	apply(&sc)
	s.byScope[rec.Scope] = sc

	if rec.LabID != "" {
		lb := s.byLab[rec.LabID]
		apply(&lb)
		s.byLab[rec.LabID] = lb

		scopes := s.byLabScope[rec.LabID]
		if scopes == nil {
			scopes = map[string]UsageStats{}
			s.byLabScope[rec.LabID] = scopes
		}

		lsc := scopes[rec.Scope]
		apply(&lsc)
		scopes[rec.Scope] = lsc
	}

	if tokens := int64(rec.PromptTokens + rec.CompletionTokens + rec.EstimatedTokens); tokens > 0 {
		s.dayTokens = append(s.dayTokens, tokenEvent{at: rec.At, tokens: tokens})
		s.dayTokenSum += tokens
	}

	s.recent[s.recentNext] = rec
	s.recentNext = (s.recentNext + 1) % recentCallLimit
	if s.recentCount < recentCallLimit {
		s.recentCount++
	}
}

func (s *usageState) pruneLocked(now time.Time) {
	hourCutoff := now.Add(-time.Hour)
	keepCalls := 0
	for keepCalls < len(s.hourCalls) && !s.hourCalls[keepCalls].After(hourCutoff) {
		keepCalls++
	}

	if keepCalls > 0 {
		s.hourCalls = append(s.hourCalls[:0], s.hourCalls[keepCalls:]...)
	}

	dayCutoff := now.Add(-24 * time.Hour)
	keepTokens := 0
	for keepTokens < len(s.dayTokens) && !s.dayTokens[keepTokens].at.After(dayCutoff) {
		s.dayTokenSum -= s.dayTokens[keepTokens].tokens
		keepTokens++
	}

	if keepTokens > 0 {
		s.dayTokens = append(s.dayTokens[:0], s.dayTokens[keepTokens:]...)
	}

	if s.dayTokenSum < 0 {
		s.dayTokenSum = 0
	}
}

// recentLocked returns recorded calls newest-first, optionally filtered by labID.
func (s *usageState) recentLocked(labID string) []CallRecord {
	out := make([]CallRecord, 0, s.recentCount)

	for i := 0; i < s.recentCount; i++ {
		idx := (s.recentNext - 1 - i + recentCallLimit) % recentCallLimit
		rec := s.recent[idx]
		if labID != "" && rec.LabID != labID {
			continue
		}

		out = append(out, rec)
	}

	return out
}

func copyStats(st UsageStats) UsageStats {
	if st.LastCallAt != nil {
		ts := *st.LastCallAt
		st.LastCallAt = &ts
	}

	return st
}

func estimateTextTokens(s string) int {
	n := utf8.RuneCountInString(s)
	if n == 0 {
		return 0
	}

	return (n + 3) / 4
}

func estimateRequestTokens(req Request) int {
	total := estimateTextTokens(req.System)
	for _, m := range req.Messages {
		total += estimateTextTokens(m.Content)
		for _, tc := range m.ToolCalls {
			total += estimateTextTokens(tc.Name) + estimateTextTokens(string(tc.Arguments))
		}
	}

	for _, t := range req.Tools {
		total += estimateTextTokens(t.Name) + estimateTextTokens(t.Description) + estimateTextTokens(string(t.Parameters))
	}

	return total
}

func estimateResponseTokens(resp Response) int {
	total := estimateTextTokens(resp.Text)
	for _, tc := range resp.ToolCalls {
		total += estimateTextTokens(tc.Name) + estimateTextTokens(string(tc.Arguments))
	}

	return total
}
