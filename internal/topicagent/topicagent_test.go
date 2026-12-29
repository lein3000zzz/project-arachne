package topicagent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/weblookup"
)

type memStore struct {
	mu        sync.Mutex
	snapshots map[string]TopicSnapshot // labID -> snapshot
	entries   map[string]TopicEntry    // labID -> stored entry
	missions  map[string][]Mission     // labID -> missions
	briefings []Briefing
	dedupe    map[string]struct{} // ownerID|dedupeKey
}

func newMemStore() *memStore {
	return &memStore{
		snapshots: make(map[string]TopicSnapshot),
		entries:   make(map[string]TopicEntry),
		missions:  make(map[string][]Mission),
		dedupe:    make(map[string]struct{}),
	}
}

func (m *memStore) putSnapshot(s TopicSnapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snapshots[s.LabID] = s
}

func (m *memStore) TopicSnapshot(_ context.Context, ownerID, labID string) (TopicSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[labID]
	if !ok || s.OwnerID != ownerID {
		return TopicSnapshot{}, labs.ErrNotFound
	}
	if e, has := m.entries[labID]; has {
		cp := e
		s.Entry = &cp
	}
	return s, nil
}

func (m *memStore) ListTopicSnapshots(_ context.Context, ownerID string) ([]TopicSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []TopicSnapshot
	for _, s := range m.snapshots {
		if s.OwnerID != ownerID {
			continue
		}
		if e, has := m.entries[s.LabID]; has {
			cp := e
			s.Entry = &cp
		}
		out = append(out, s)
	}
	return out, nil
}

func (m *memStore) GetEntry(_ context.Context, ownerID, labID string) (TopicEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[labID]
	if !ok || s.OwnerID != ownerID {
		return TopicEntry{}, labs.ErrNotFound
	}
	e, ok := m.entries[labID]
	if !ok {
		return TopicEntry{}, ErrNotFound
	}
	return e, nil
}

// UpsertEntry writes whatever is there, as an agent handing an entry in does.
func (m *memStore) UpsertEntry(_ context.Context, ownerID string, entry TopicEntry) (TopicEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[entry.LabID]
	if !ok || s.OwnerID != ownerID {
		return TopicEntry{}, labs.ErrNotFound
	}
	if prev, exists := m.entries[entry.LabID]; exists {
		entry.Version = prev.Version + 1
	} else if entry.Version < 1 {
		entry.Version = 1
	}
	entry.UpdatedAt = time.Now().UTC()
	m.entries[entry.LabID] = entry
	return entry, nil
}

func (m *memStore) RefreshEntry(ctx context.Context, ownerID string, entry TopicEntry, version int) (TopicEntry, error) {
	m.mu.Lock()
	current, ok := m.entries[entry.LabID]
	m.mu.Unlock()
	if !ok && version > 0 {
		return TopicEntry{}, ErrNotFound
	}
	if current.Version != version || isDeterministic(entry) && !isServers(current) {
		return current, nil
	}
	saved, err := m.UpsertEntry(ctx, ownerID, entry)
	if err == nil && ok && !contentDiffers(current, entry) {
		saved.Version = version
		m.mu.Lock()
		m.entries[entry.LabID] = saved
		m.mu.Unlock()
	}
	return saved, err
}

func (m *memStore) SetIntent(_ context.Context, ownerID, labID string, intent Intent) (Intent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[labID]
	if !ok || s.OwnerID != ownerID {
		return Intent{}, labs.ErrNotFound
	}
	s.Intent = intent
	m.snapshots[labID] = s
	return intent, nil
}

func (m *memStore) CreateMission(_ context.Context, mission Mission) (Mission, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[mission.LabID]
	if !ok || s.OwnerID != mission.OwnerID {
		return Mission{}, labs.ErrNotFound
	}
	cp := mission.clone()
	m.missions[mission.LabID] = append([]Mission{cp}, m.missions[mission.LabID]...)
	return cp.clone(), nil
}

func (m *memStore) UpdateMission(_ context.Context, mission Mission) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.missions[mission.LabID]
	for i := range list {
		if list[i].ID == mission.ID {
			list[i] = mission.clone()
			return nil
		}
	}
	return ErrNotFound
}

func (m *memStore) ListMissions(_ context.Context, ownerID, labID string, limit int) ([]Mission, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[labID]
	if !ok || s.OwnerID != ownerID {
		return nil, labs.ErrNotFound
	}
	list := m.missions[labID]
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	out := make([]Mission, len(list))
	for i, item := range list {
		out[i] = item.clone()
	}
	return out, nil
}

func (m *memStore) SaveBriefings(_ context.Context, briefings []Briefing) ([]Briefing, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var saved []Briefing
	for _, b := range briefings {
		for i, old := range m.briefings {
			if supersedes(b.Kind) && old.OwnerID == b.OwnerID && old.LabID == b.LabID && old.Kind == b.Kind && old.Status == BriefingUnread && old.DedupeKey != b.DedupeKey {
				delete(m.dedupe, old.OwnerID+"|"+old.DedupeKey)
				m.briefings[i].Status, m.briefings[i].DedupeKey = BriefingDismissed, ""
			}
		}
		if b.DedupeKey != "" {
			key := b.OwnerID + "|" + b.DedupeKey
			if _, exists := m.dedupe[key]; exists {
				continue
			}
			m.dedupe[key] = struct{}{}
		}
		if b.ID == "" {
			b.ID = newUUID()
		}
		m.briefings = append(m.briefings, b)
		saved = append(saved, b)
	}
	return saved, nil
}

func (m *memStore) ListBriefings(_ context.Context, ownerID string, filter BriefingFilter) ([]Briefing, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Briefing
	for _, b := range m.briefings {
		if b.OwnerID != ownerID {
			continue
		}
		if filter.Status != "" && b.Status != filter.Status {
			continue
		}
		if filter.LabID != "" && b.LabID != filter.LabID {
			continue
		}
		if filter.Kind != "" && b.Kind != filter.Kind {
			continue
		}
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b Briefing) int {
		aUnread := a.Status == BriefingUnread
		bUnread := b.Status == BriefingUnread
		if aUnread != bUnread {
			if aUnread {
				return -1
			}
			return 1
		}
		if b.CreatedAt.After(a.CreatedAt) {
			return 1
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		return 0
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func (m *memStore) SetBriefingStatus(_ context.Context, ownerID, briefingID, status string) (Briefing, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.briefings {
		if m.briefings[i].ID == briefingID && m.briefings[i].OwnerID == ownerID {
			m.briefings[i].Status = status
			return m.briefings[i], nil
		}
	}
	return Briefing{}, ErrNotFound
}

type fakeChat struct {
	mu     sync.Mutex
	reply  string
	err    error
	model  string
	gotLab string
	gotScp string
	gotReq llm.Request
	called int
}

func (f *fakeChat) Stream(ctx context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.called++
	f.gotReq = req
	f.gotScp, f.gotLab = llm.UsageScopeFrom(ctx)
	if f.err != nil {
		return llm.Response{}, f.err
	}
	return llm.Response{Text: f.reply}, nil
}

func (f *fakeChat) Model() string {
	if f.model == "" {
		return "fake-small-model"
	}
	return f.model
}

type blockingResearch struct {
	started chan string
	release chan struct{}
	err     error
}

func (b *blockingResearch) StartResearch(ctx context.Context, _, labID, _ string, _ Intent) (string, error) {
	if b.started != nil {
		b.started <- labID
	}
	if b.release != nil {
		select {
		case <-b.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if b.err != nil {
		return "", b.err
	}
	return "queued research sweep for " + labID, nil
}

type fakeCounter struct {
	mu       sync.Mutex
	asked    []weblookup.CounterRequest
	err      error
	findings []weblookup.CounterFinding
	// Holds the search until the mission's time is up.
	slow bool
}

func (f *fakeCounter) FindCounter(ctx context.Context, _ string, req weblookup.CounterRequest) (weblookup.CounterResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, req)
	if f.slow {
		<-ctx.Done()
	}
	return weblookup.CounterResult{Claim: req.Claim, Findings: f.findings}, f.err
}

func TestIntentsCatalogNormalizeAndDirective(t *testing.T) {
	catalog := IntentCatalog()
	if len(catalog) != 6 {
		t.Fatalf("catalog len = %d, want 6", len(catalog))
	}

	wantPresets := []IntentPreset{IntentDefault, IntentFrontier, IntentSurvey, IntentContrarian, IntentPractical, IntentCustom}
	for i, want := range wantPresets {
		if catalog[i].ID != want {
			t.Errorf("catalog[%d].ID = %q, want %q", i, catalog[i].ID, want)
		}
		if catalog[i].Label == "" || catalog[i].Description == "" || catalog[i].Directive == "" {
			t.Errorf("catalog[%d] missing metadata: %+v", i, catalog[i])
		}
	}

	// Empty preset defaults to balanced.
	got, err := NormalizeIntent("", "")
	if err != nil || got.Preset != IntentDefault {
		t.Fatalf("NormalizeIntent empty = (%+v, %v), want default", got, err)
	}

	// Custom text with empty preset upgrades to custom.
	got, err = NormalizeIntent("", "Focus on memory safety proofs")
	if err != nil || got.Preset != IntentCustom || got.Custom != "Focus on memory safety proofs" {
		t.Fatalf("NormalizeIntent implicit custom = (%+v, %v)", got, err)
	}
	if dir := PromptDirective(got); !strings.Contains(dir, "memory safety proofs") {
		t.Errorf("PromptDirective(custom) = %q", dir)
	}

	// Explicit custom without text fails.
	if _, err := NormalizeIntent("custom", "   "); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty custom err = %v, want ErrInvalid", err)
	}

	// Unknown preset fails.
	if _, err := NormalizeIntent("reckless", ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown preset err = %v, want ErrInvalid", err)
	}

	// Excessively long custom text fails.
	if _, err := NormalizeIntent("custom", strings.Repeat("a", maxCustomIntentRunes+1)); !errors.Is(err, ErrInvalid) {
		t.Errorf("too long custom err = %v, want ErrInvalid", err)
	}

	// Known preset directive is crisp and non-empty.
	got, err = NormalizeIntent("FRONTIER", "2026 benchmarks")
	if err != nil || got.Preset != IntentFrontier {
		t.Fatalf("NormalizeIntent frontier = (%+v, %v)", got, err)
	}
	if dir := PromptDirective(got); !strings.Contains(strings.ToLower(dir), "recent") || !strings.Contains(dir, "2026 benchmarks") {
		t.Errorf("PromptDirective(frontier+custom) = %q", dir)
	}
}

func TestBuildSuggestionsAlwaysContextualAndBounded(t *testing.T) {
	// Empty topic still gets 4-6 suggestions.
	empty := BuildSuggestions(TopicState{Title: "Quantum Error Correction"})
	if len(empty) < 4 || len(empty) > 6 {
		t.Fatalf("empty topic suggestions = %d, want 4..6", len(empty))
	}

	// Rich topic prioritizes conflict, fragile claim, unread frontier, stale entry, and bridge.
	rich := BuildSuggestions(TopicState{
		Title:             "KV Cache Quantization",
		Intent:            Intent{Preset: IntentFrontier},
		TotalClaims:       10,
		ContestedCount:    2,
		TopContestedClaim: "INT4 KV cache loses less than 0.2 perplexity on long contexts.",
		SingleSourceCount: 7,
		SingleSourceClaim: "FP8 KV cache cuts HBM bandwidth by 48%.",
		SingleSourceRatio: 0.7,
		UnreadFrontier:    3,
		TopFrontierTitle:  "Sub-4-bit KV Compression in 2026",
		TopFrontierYear:   2026,
		EntryStale:        true,
		RelatedTopics:     []string{"Speculative Decoding"},
		PagesCount:        6,
	})
	if len(rich) < 4 || len(rich) > 6 {
		t.Fatalf("rich topic suggestions = %d, want 4..6", len(rich))
	}

	kinds := make(map[string]bool)
	for _, s := range rich {
		if s.ID == "" || s.Label == "" || s.Prompt == "" || s.Reason == "" {
			t.Errorf("incomplete suggestion: %+v", s)
		}
		kinds[s.Kind] = true
	}
	for _, wantKind := range []string{"conflict", "corroborate", "frontier", "encyclopedia"} {
		if !kinds[wantKind] {
			t.Errorf("expected suggestion kind %q in %+v", wantKind, rich)
		}
	}
}

func TestCompileDeterministicEncyclopedia(t *testing.T) {
	snap := TopicSnapshot{
		LabID:   "lab-1",
		OwnerID: "owner-1",
		Name:    "FlashAttention",
		Topic:   "IO-aware exact attention algorithms",
		PageURLs: []string{
			"https://arxiv.org/abs/2205.14135",
			"https://arxiv.org/abs/2307.08691",
		},
		Facts: []FactSnapshot{
			{
				ID:    "f-single",
				Claim: "FlashAttention-1 reduces HBM reads by tiling Q, K, V in SRAM.",
				About: "Memory IO",
				Quote: "tiling prevents materializing the large N by N attention matrix in HBM",
				URL:   "https://arxiv.org/abs/2205.14135",
				Title: "FlashAttention Paper",
				Agree: 1,
			},
			{
				ID:            "f-corroborated",
				Claim:         "FlashAttention-2 reaches roughly 2x speedup over FlashAttention-1 via better warp partitioning.",
				About:         "Memory IO",
				Quote:         "achieves roughly 2x speedup over FlashAttention through improved work partitioning",
				URL:           "https://arxiv.org/abs/2307.08691",
				Title:         "FlashAttention-2 Paper",
				Agree:         3,
				CrossLanguage: true,
				Languages:     []string{"en", "zh"},
			},
			{
				ID:        "f-conflict-a",
				Claim:     "FP8 attention maintains zero accuracy drop across all sequence lengths.",
				About:     "Precision",
				Quote:     "maintains zero accuracy drop across all sequence lengths",
				URL:       "https://arxiv.org/abs/2407.08608",
				Title:     "FlashAttention-3",
				Agree:     1,
				Contested: []string{"f-conflict-b"},
			},
			{
				ID:        "f-conflict-b",
				Claim:     "FP8 attention degrades perplexity beyond 64k tokens without blockwise scaling.",
				About:     "Precision",
				Quote:     "degrades perplexity beyond 64k tokens without blockwise scaling",
				URL:       "https://blog.example/fp8-audit",
				Title:     "FP8 Audit",
				Agree:     2,
				Contested: []string{"f-conflict-a"},
			},
			{
				ID:    "f-stale",
				Claim: "Stale claim must be omitted.",
				About: "Memory IO",
				URL:   "https://stale.example/old",
				Stale: true,
			},
		},
		Works: []WorkSnapshot{
			{ID: "w-old", URL: "https://arxiv.org/abs/2205.14135", Title: "FlashAttention-1", Year: 2022, CitedBy: 3000, Verdict: "keep", Read: true},
			{ID: "w-new", URL: "https://arxiv.org/abs/2601.00001", Title: "FlashAttention-4 Preview", Year: 2026, CitedBy: 45, Verdict: "keep", Read: false, Site: "arxiv.org"},
			{ID: "w-drop", URL: "https://spam.example/drop", Title: "Dropped Work", Year: 2026, Verdict: "drop", Read: false},
		},
		Siblings: []SiblingTopic{
			{LabID: "lab-2", Name: "KV Cache Quantization", SharedURLs: []string{"https://arxiv.org/abs/2307.08691"}},
			{LabID: "lab-3", Name: "Unrelated Topic"},
		},
	}

	entry := CompileDeterministic(snap)

	if entry.UpdatedBy != "deterministic" {
		t.Errorf("UpdatedBy = %q, want deterministic", entry.UpdatedBy)
	}
	if !strings.Contains(entry.Summary, "FlashAttention synthesizes 4 claims") {
		t.Errorf("unexpected summary: %q", entry.Summary)
	}
	if !strings.HasPrefix(entry.BodyMarkdown, "## Verified Claims & Key Findings") {
		t.Errorf("expected body to start with structured claims section, got:\n%s", entry.BodyMarkdown)
	}
	if strings.Contains(entry.BodyMarkdown, entry.Summary) {
		t.Errorf("body_markdown should not duplicate entry.Summary:\n%s", entry.BodyMarkdown)
	}
	if strings.Contains(entry.BodyMarkdown, "> IO-aware exact attention algorithms") {
		t.Errorf("body_markdown should not duplicate topic description blockquote:\n%s", entry.BodyMarkdown)
	}
	if strings.Contains(entry.BodyMarkdown, "Stale claim must be omitted") {
		t.Error("stale fact leaked into markdown")
	}
	if strings.Contains(entry.BodyMarkdown, "Dropped Work") {
		t.Error("dropped work leaked into markdown")
	}

	// Quote-anchored #:~:text= link must be present.
	if !strings.Contains(entry.BodyMarkdown, "#:~:text=") {
		t.Errorf("expected quote-anchored #:~:text= link in body:\n%s", entry.BodyMarkdown)
	}

	// Cross-language corroborated claim must sort before single-source claim in the same subject.
	idxCorrob := strings.Index(entry.BodyMarkdown, "FlashAttention-2 reaches roughly 2x speedup")
	idxSingle := strings.Index(entry.BodyMarkdown, "FlashAttention-1 reduces HBM reads")
	if idxCorrob < 0 || idxSingle < 0 || idxCorrob > idxSingle {
		t.Errorf("expected cross-language corroborated claim before single-source claim: corrob=%d single=%d", idxCorrob, idxSingle)
	}

	// Frontier sorted by year desc, dropped excluded.
	if len(entry.Frontier) != 2 || entry.Frontier[0].Title != "FlashAttention-4 Preview" {
		t.Errorf("unexpected frontier ordering: %+v", entry.Frontier)
	}

	// Conflict pair deduplicated to 1 entry.
	if len(entry.Conflicts) != 1 {
		t.Fatalf("conflicts len = %d, want 1: %+v", len(entry.Conflicts), entry.Conflicts)
	}
	if !strings.Contains(entry.BodyMarkdown, "## Where Sources Disagree") {
		t.Error("missing conflicts section in markdown")
	}

	// Cross-topic wikilink present for sibling with overlap, omitted for unrelated.
	if !slices.Equal(entry.Wikilinks, []string{"KV Cache Quantization"}) {
		t.Errorf("wikilinks = %v, want [KV Cache Quantization]", entry.Wikilinks)
	}
	if !strings.Contains(entry.BodyMarkdown, "[[KV Cache Quantization]]") {
		t.Error("missing Obsidian wikilink in markdown")
	}
}

func TestSynthesizeEntryWithLLM(t *testing.T) {
	snap := TopicSnapshot{
		LabID: "lab-llm",
		Name:  "Speculative Decoding",
		Facts: []FactSnapshot{
			{
				ID:    "f1",
				Claim: "Draft-and-verify decoding preserves exact target distribution.",
				About: "Correctness",
				Quote: "rejection sampling preserves the exact target model distribution",
				URL:   "https://arxiv.org/abs/2211.17192",
				Title: "Fast Inference from Transformers",
				Agree: 2,
			},
		},
		Siblings: []SiblingTopic{
			{LabID: "lab-other", Name: "KV Cache Quantization", SharedSubjects: []string{"inference"}},
		},
	}

	// 1. Successful LLM polish preserves citations, tags usage scope, strips redundant intro, and appends wikilinks/sources.
	chat := &fakeChat{
		model: "qwen2.5-7b",
		reply: `{"summary":"Speculative decoding accelerates autoregressive inference while preserving exact output distributions [1].","body_markdown":"# Speculative Decoding\n\nSpeculative decoding accelerates autoregressive inference while preserving exact output distributions [1].\n\n## Overview\n\nSpeculative decoding pairs a small draft model with target verification [1]."}`,
	}
	entry, err := SynthesizeEntry(context.Background(), chat, snap, Intent{Preset: IntentPractical})
	if err != nil {
		t.Fatalf("SynthesizeEntry error: %v", err)
	}
	if chat.called != 1 {
		t.Fatalf("chat called %d times, want 1", chat.called)
	}
	if chat.gotLab != "lab-llm" {
		t.Errorf("usage scope labID = %q, want lab-llm", chat.gotLab)
	}
	if !strings.HasPrefix(entry.UpdatedBy, "llm:") {
		t.Errorf("UpdatedBy = %q, want llm:*", entry.UpdatedBy)
	}
	if strings.HasPrefix(entry.BodyMarkdown, "# Speculative Decoding") {
		t.Errorf("synthesized markdown should not include redundant leading H1:\n%s", entry.BodyMarkdown)
	}
	if strings.Contains(entry.BodyMarkdown, entry.Summary) {
		t.Errorf("synthesized markdown should not duplicate entry.Summary:\n%s", entry.BodyMarkdown)
	}
	if !strings.HasPrefix(entry.BodyMarkdown, "## Overview") {
		t.Errorf("expected synthesized markdown to start with ## Overview, got:\n%s", entry.BodyMarkdown)
	}
	if !strings.Contains(entry.BodyMarkdown, "[1]") || !strings.Contains(entry.BodyMarkdown, "[[KV Cache Quantization]]") {
		t.Errorf("synthesized markdown missing citation or wikilink:\n%s", entry.BodyMarkdown)
	}

	// 2. A model that fails, or writes no article, is told of.
	down := errors.New("provider 503")
	if _, err := SynthesizeEntry(context.Background(), &fakeChat{err: down}, snap, Intent{Preset: IntentDefault}); !errors.Is(err, down) {
		t.Errorf("a model that is down: %v", err)
	}
	if _, err := SynthesizeEntry(context.Background(), &fakeChat{reply: "{}"}, snap, Intent{Preset: IntentDefault}); err == nil {
		t.Error("a reply without an article passed for one")
	}

	// 3. Nothing to polish is no failure.
	silent := &fakeChat{err: down}
	if entry, err := SynthesizeEntry(context.Background(), silent, TopicSnapshot{LabID: "empty"}, Intent{Preset: IntentDefault}); err != nil || !isDeterministic(entry) || silent.called != 0 {
		t.Errorf("an empty topic: %+v, %v, %d calls", entry, err, silent.called)
	}
}

// agentWrites has an agent hand its entry in while the model polishes one.
type agentWrites struct {
	fakeChat
	write func()
}

func (a *agentWrites) Stream(ctx context.Context, req llm.Request, emit func(string) error) (llm.Response, error) {
	a.write()
	return a.fakeChat.Stream(ctx, req, emit)
}

func TestAnAuthoredEntryIsReplacedOnlyByAPolishAskedFor(t *testing.T) {
	const article = `{"summary":"S [1].","body_markdown":"## Overview\n\nPolished anew [1]."}`
	ctx := context.Background()

	for name, tc := range map[string]struct {
		by     string
		action string
		useLLM bool
		chat   *fakeChat
		// Who signs the entry in the end, and how the mission did.
		wantBy     string
		wantStatus string
	}{
		"research":                              {"driver/m", ActionResearch, false, nil, "driver/m", MissionDone},
		"research to be polished":               {"driver/m", ActionResearch, true, &fakeChat{reply: article}, "driver/m", MissionDone},
		"briefings":                             {"driver/m", ActionScanBriefings, false, nil, "driver/m", MissionDone},
		"curating without a model":              {"driver/m", ActionCurate, false, nil, "driver/m", MissionDone},
		"curating, the model down":              {"driver/m", ActionCurate, true, &fakeChat{err: errors.New("provider 503")}, "driver/m", MissionFailed},
		"curating":                              {"driver/m", ActionCurate, true, &fakeChat{reply: article}, "llm:fake-small-model", MissionDone},
		"research over a polished one":          {"llm:old", ActionResearch, false, nil, "llm:old", MissionDone},
		"polished research over a polished one": {"llm:old", ActionResearch, true, &fakeChat{reply: article}, "llm:fake-small-model", MissionDone},
		"research, the model down":              {"llm:old", ActionResearch, true, &fakeChat{err: errors.New("provider 503")}, "llm:old", MissionDone},
		"curating a polished one, model down":   {"llm:old", ActionCurate, true, &fakeChat{err: errors.New("provider 503")}, "llm:old", MissionFailed},
		"the model down over a compiled one":    {updatedByCompiler, ActionCurate, true, &fakeChat{err: errors.New("provider 503")}, updatedByCompiler, MissionDone},
	} {
		t.Run(name, func(t *testing.T) {
			store := newMemStore()
			store.putSnapshot(TopicSnapshot{LabID: "lab", OwnerID: "o", Name: "Raft",
				Facts: []FactSnapshot{{ID: "f1", Claim: "Entries are ordered.", URL: "https://a.example/", Agree: 1}}})
			if _, err := store.UpsertEntry(ctx, "o", TopicEntry{LabID: "lab", BodyMarkdown: "as it was", UpdatedBy: tc.by}); err != nil {
				t.Fatal(err)
			}

			opts := []Option{WithResearch(&blockingResearch{})}
			if tc.chat != nil {
				opts = append(opts, WithChat(tc.chat))
			}
			svc := NewService(store, opts...)
			if _, err := svc.Dispatch(ctx, "o", "lab", DispatchRequest{Action: tc.action, UseLLM: tc.useLLM}); err != nil {
				t.Fatal(err)
			}
			svc.Wait()

			entry, mission := store.entries["lab"], store.missions["lab"][0]
			kept := tc.wantBy == tc.by && tc.by != updatedByCompiler
			if entry.UpdatedBy != tc.wantBy || (entry.BodyMarkdown == "as it was") != kept || (entry.Version == 1) != kept {
				t.Errorf("entry v%d by %q: %q", entry.Version, entry.UpdatedBy, entry.BodyMarkdown)
			}
			if mission.Status != tc.wantStatus {
				t.Errorf("mission %q: %+v", mission.Status, mission.Steps)
			}

			told := slices.ContainsFunc(store.briefings, func(b Briefing) bool { return b.Kind == BriefingEntryUpdated })
			if told == kept {
				t.Errorf("told of an update: %v, though the entry was kept: %v", told, kept)
			}
			failed := slices.ContainsFunc(mission.Steps, func(s MissionStep) bool { return s.Name == "polish" && s.Status == StepFailed })
			if want := tc.chat != nil && tc.chat.err != nil; failed != want {
				t.Errorf("steps %+v: polish failed %v, want %v", mission.Steps, failed, want)
			}
		})
	}
}

func TestAPolishThatFailedIsToldOfWhenTheEntryIsAuthored(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	store.putSnapshot(TopicSnapshot{LabID: "lab", OwnerID: "o", Name: "Raft",
		Facts: []FactSnapshot{{ID: "f1", Claim: "Entries are ordered.", URL: "https://a.example/", Agree: 1}}})
	down := errors.New("provider 503")
	svc := NewService(store, WithChat(&fakeChat{err: down}))

	if entry, err := svc.RefreshEntry(ctx, "o", "lab", true); err != nil || entry.Version != 1 || !isDeterministic(entry) {
		t.Errorf("with nothing written yet: %+v, %v", entry, err)
	}

	_, _ = store.UpsertEntry(ctx, "o", TopicEntry{LabID: "lab", BodyMarkdown: "agent's", UpdatedBy: "driver/m"})
	if _, err := svc.RefreshEntry(ctx, "o", "lab", true); !errors.Is(err, down) || !errors.Is(err, ErrPolish) || strings.Contains(err.Error(), "503") {
		t.Errorf("the failure is not told of, or tells what the provider said: %v", err)
	}
	if entry, err := svc.RefreshEntry(ctx, "o", "lab", false); err != nil || entry.BodyMarkdown != "agent's" || entry.Version != 2 {
		t.Errorf("an agent's, rebuilt: %+v, %v", entry, err)
	}

	_, _ = store.UpsertEntry(ctx, "o", TopicEntry{LabID: "lab", BodyMarkdown: "polished", UpdatedBy: "llm:m"})
	if _, err := svc.RefreshEntry(ctx, "o", "lab", true); !errors.Is(err, down) || store.entries["lab"].BodyMarkdown != "polished" {
		t.Errorf("the server's own polish gave way to a failed one: %+v, %v", store.entries["lab"], err)
	}
	if entry, err := svc.RefreshEntry(ctx, "o", "lab", false); err != nil || !isDeterministic(entry) || entry.Version != 4 {
		t.Errorf("the server's own polish, rebuilt: %+v, %v", entry, err)
	}
}

// lostSnapshot reads a topic when its mission starts, and fails after.
type lostSnapshot struct {
	*memStore
	reads int
}

func (s *lostSnapshot) TopicSnapshot(ctx context.Context, ownerID, labID string) (TopicSnapshot, error) {
	if s.reads++; s.reads > 1 {
		return TopicSnapshot{}, errors.New("connection reset")
	}
	return s.memStore.TopicSnapshot(ctx, ownerID, labID)
}

func TestAMissionThatKeptTheEntryDoesNotFailForItsEvidence(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	store.putSnapshot(TopicSnapshot{LabID: "lab", OwnerID: "o", Name: "Raft"})
	_, _ = store.UpsertEntry(ctx, "o", TopicEntry{LabID: "lab", BodyMarkdown: "agent's", UpdatedBy: "driver/m"})

	svc := NewService(&lostSnapshot{memStore: store}, WithResearch(&blockingResearch{}))
	if _, err := svc.Dispatch(ctx, "o", "lab", DispatchRequest{Action: ActionResearch}); err != nil {
		t.Fatal(err)
	}
	svc.Wait()
	if m := store.missions["lab"][0]; m.Status != MissionDone || store.entries["lab"].BodyMarkdown != "agent's" {
		t.Errorf("mission %q: %s", m.Status, m.Error)
	}
}

func TestAMissionTellsOnlyOfItsOwnUpdate(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	store.putSnapshot(TopicSnapshot{LabID: "lab", OwnerID: "o", Name: "Raft",
		Facts: []FactSnapshot{{ID: "f1", Claim: "Entries are ordered.", URL: "https://a.example/", Agree: 1}}})
	chat := &agentWrites{fakeChat: fakeChat{reply: `{"summary":"S","body_markdown":"## Overview\n\nThe mission's [1]."}`}, write: func() {
		_, _ = store.UpsertEntry(ctx, "o", TopicEntry{LabID: "lab", BodyMarkdown: "polished on the page", UpdatedBy: "llm:fake-small-model"})
	}}
	svc := NewService(store, WithChat(chat))
	if _, err := svc.Dispatch(ctx, "o", "lab", DispatchRequest{Action: ActionCurate, UseLLM: true}); err != nil {
		t.Fatal(err)
	}
	svc.Wait()
	if m := store.missions["lab"][0]; m.Status != MissionDone || !strings.Contains(m.Summary, "kept") || len(store.briefings) != 0 {
		t.Errorf("mission %q: %q, %d briefings", m.Status, m.Summary, len(store.briefings))
	}
}

func TestAnEntryWrittenDuringAPolishStays(t *testing.T) {
	ctx := context.Background()
	for _, stored := range []bool{false, true} {
		store := newMemStore()
		store.putSnapshot(TopicSnapshot{LabID: "lab", OwnerID: "o", Name: "Raft",
			Facts: []FactSnapshot{{ID: "f1", Claim: "Entries are ordered.", URL: "https://a.example/", Agree: 1}}})
		if stored {
			_, _ = store.UpsertEntry(ctx, "o", TopicEntry{LabID: "lab", BodyMarkdown: "old"})
		}

		chat := &agentWrites{fakeChat: fakeChat{reply: `{"summary":"S","body_markdown":"## Overview\n\nPolished [1]."}`}, write: func() {
			_, _ = store.UpsertEntry(ctx, "o", TopicEntry{LabID: "lab", BodyMarkdown: "agent's", UpdatedBy: "driver/m"})
		}}
		entry, err := NewService(store, WithChat(chat)).RefreshEntry(ctx, "o", "lab", true)
		if err != nil || entry.BodyMarkdown != "agent's" || store.entries["lab"].BodyMarkdown != "agent's" {
			t.Errorf("an entry there before: %v: returned %q, stored %q, %v", stored, entry.BodyMarkdown, store.entries["lab"].BodyMarkdown, err)
		}
	}
}

func TestScanBriefingsAndDeduplication(t *testing.T) {
	owner := "owner-1"
	nowYear := time.Now().UTC().Year()

	topics := []TopicSnapshot{
		{
			LabID:    "lab-a",
			OwnerID:  owner,
			Name:     "Topic A",
			PageURLs: []string{"https://shared.example/paper"},
			Facts: []FactSnapshot{
				{ID: "a1", Claim: "Claim 1", About: "Latency", URL: "https://a.example/1", Agree: 1, Contested: []string{"a2"}},
				{ID: "a2", Claim: "Claim 2 opposes Claim 1", About: "Latency", URL: "https://a.example/2", Agree: 1, Contested: []string{"a1"}},
				{ID: "a3", Claim: "Claim 3", About: "Throughput", URL: "https://a.example/3", Agree: 1},
				{ID: "a4", Claim: "Claim 4", About: "Memory", URL: "https://a.example/4", Agree: 1},
			},
			Works: []WorkSnapshot{
				{ID: "w1", Title: "Fresh 2026 Result", URL: "https://arxiv.org/abs/2601.12345", Year: nowYear, Verdict: "keep", Read: false},
			},
		},
		{
			LabID:    "lab-b",
			OwnerID:  owner,
			Name:     "Topic B",
			PageURLs: []string{"https://shared.example/paper"},
			Facts: []FactSnapshot{
				{ID: "b1", Claim: "Corroborated B", About: "Latency", URL: "https://b.example/1", Agree: 3},
			},
		},
	}

	briefings := ScanBriefings(owner, topics)
	byKind := make(map[string]Briefing)
	for _, b := range briefings {
		byKind[b.Kind] = b
	}

	if b, ok := byKind[BriefingConflictFound]; !ok || b.Severity != SeverityHigh || b.ActionPrompt == "" {
		t.Errorf("expected high-severity conflict_found briefing, got %+v", byKind[BriefingConflictFound])
	}
	if b, ok := byKind[BriefingFragileClaim]; !ok || b.Severity != SeverityMedium {
		t.Errorf("expected medium-severity fragile_claim briefing, got %+v", byKind[BriefingFragileClaim])
	}
	if b, ok := byKind[BriefingFrontierUpdate]; !ok || b.Severity != SeverityInfo {
		t.Errorf("expected info frontier_update briefing, got %+v", byKind[BriefingFrontierUpdate])
	}
	if b, ok := byKind[BriefingCrossTopicBridge]; !ok || !strings.Contains(b.Title, "[[Topic A]] ↔ [[Topic B]]") {
		t.Errorf("expected cross_topic_bridge briefing with [[Topic A]] ↔ [[Topic B]], got %+v", byKind[BriefingCrossTopicBridge])
	}

	// Deduplication via store: running ScanAndSaveBriefings twice inserts 0 duplicates on the second run.
	store := newMemStore()
	store.putSnapshot(topics[0])
	store.putSnapshot(topics[1])
	svc := NewService(store)

	first, err := svc.ScanAndSaveBriefings(context.Background(), owner)
	if err != nil {
		t.Fatalf("first scan error: %v", err)
	}
	if len(first) != 4 {
		t.Fatalf("first scan saved %d briefings, want 4", len(first))
	}

	second, err := svc.ScanAndSaveBriefings(context.Background(), owner)
	if err != nil {
		t.Fatalf("second scan error: %v", err)
	}
	if len(second) != 0 {
		t.Fatalf("second scan saved %d duplicates, want 0", len(second))
	}

	// Mark one read and ensure unread briefings still list first.
	updated, err := svc.SetBriefingStatus(context.Background(), owner, first[0].ID, BriefingRead)
	if err != nil || updated.Status != BriefingRead {
		t.Fatalf("SetBriefingStatus = (%+v, %v)", updated, err)
	}
	listed, err := svc.ListBriefings(context.Background(), owner, BriefingFilter{})
	if err != nil || len(listed) != 4 {
		t.Fatalf("ListBriefings = (%d, %v)", len(listed), err)
	}
	if listed[0].Status != BriefingUnread || listed[len(listed)-1].Status != BriefingRead {
		t.Errorf("expected unread briefings sorted before read briefings: first=%q last=%q", listed[0].Status, listed[len(listed)-1].Status)
	}
}

func TestARefreshedBriefingTakesThePlaceOfTheUnreadOne(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	svc := NewService(store)
	facts := []FactSnapshot{
		{ID: "1", Claim: "Up.", URL: "https://a.dev/", Agree: 1, Contested: []string{"2"}}, {ID: "2", Claim: "Down.", URL: "https://b.dev/", Agree: 1, Contested: []string{"1"}},
		{ID: "3", Claim: "Left.", URL: "https://c.dev/", Agree: 1, Contested: []string{"4"}}, {ID: "4", Claim: "Right.", URL: "https://d.dev/", Agree: 1, Contested: []string{"3"}},
	}
	scan := func(lab string, n int) string {
		t.Helper()
		store.putSnapshot(TopicSnapshot{LabID: lab, OwnerID: "o", Name: lab, Facts: facts[:n], Works: []WorkSnapshot{
			{ID: fmt.Sprint("w", n), Title: "New", URL: "https://w.dev/", Year: time.Now().Year(), Verdict: "keep"}}})
		saved, err := svc.ScanAndSaveBriefings(ctx, "o")
		if err != nil {
			t.Fatal(err)
		}
		return saved[0].ID
	}
	unread := func() []string {
		t.Helper()
		list, err := svc.ListBriefings(ctx, "o", BriefingFilter{Status: BriefingUnread})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, b := range list {
			if b.Kind != BriefingFragileClaim {
				out = append(out, b.LabID+" "+b.Kind+" "+b.Title)
			}
		}
		slices.Sort(out)
		return out
	}

	first := scan("one", 2)
	if _, err := svc.SetBriefingStatus(ctx, "o", first, BriefingRead); err != nil {
		t.Fatal(err)
	}
	scan("one", 4)
	scan("one", 0)
	want := []string{"one conflict_found Contested claims in one (2)", "one frontier_update Unread frontier works in one (1)"}
	if got := unread(); !slices.Equal(got, want) {
		t.Errorf("unread %q, want the last of each kind", got)
	}
	if i := slices.IndexFunc(store.briefings, func(b Briefing) bool { return b.ID == first }); store.briefings[i].Status != BriefingRead {
		t.Error("a briefing read before was dismissed")
	}
}

func TestATopicIsNoBridgeToWhatIsNestedInIt(t *testing.T) {
	topic := func(id string, nested, siblings []string) TopicSnapshot {
		s := TopicSnapshot{LabID: id, OwnerID: "o", Name: id, Nested: nested, PageURLs: []string{"https://shared.example/"}}
		for _, sib := range siblings {
			s.Siblings = append(s.Siblings, SiblingTopic{LabID: sib, Name: sib, SharedURLs: s.PageURLs})
		}
		return s
	}

	var got []string
	for _, b := range ScanBriefings("o", []TopicSnapshot{
		topic("child", []string{"leaf"}, []string{"root", "other"}),
		topic("leaf", nil, []string{"root", "child"}),
		topic("other", nil, nil),
		topic("root", []string{"child", "leaf"}, []string{"child"}),
	}) {
		got = append(got, strings.TrimPrefix(b.DedupeKey, BriefingCrossTopicBridge+":"))
	}
	slices.Sort(got)
	if want := []string{"child:other", "leaf:other", "other:root"}; !slices.Equal(got, want) {
		t.Errorf("bridges %q, want %q", got, want)
	}
}

func TestParallelMissionsAndPerTopicLock(t *testing.T) {
	store := newMemStore()
	owner := "owner-1"
	store.putSnapshot(TopicSnapshot{
		LabID:   "lab-1",
		OwnerID: owner,
		Name:    "Topic One",
		Facts:   []FactSnapshot{{ID: "f1", Claim: "Fact 1", URL: "https://one.dev/1", Agree: 1}},
	})
	store.putSnapshot(TopicSnapshot{
		LabID:   "lab-2",
		OwnerID: owner,
		Name:    "Topic Two",
		Facts:   []FactSnapshot{{ID: "f2", Claim: "Fact 2", URL: "https://two.dev/1", Agree: 2}},
	})

	research := &blockingResearch{
		started: make(chan string, 4),
		release: make(chan struct{}),
	}
	svc := NewService(store, WithResearch(research), WithMissionTimeout(5*time.Second))

	// Dispatch two different topics concurrently.
	m1, err := svc.Dispatch(context.Background(), owner, "lab-1", DispatchRequest{
		Action:      ActionResearch,
		Instruction: "Find newest papers on Topic One",
	})
	if err != nil || m1.Status != MissionRunning {
		t.Fatalf("dispatch lab-1 = (%+v, %v)", m1, err)
	}

	m2, err := svc.Dispatch(context.Background(), owner, "lab-2", DispatchRequest{
		Action:      ActionResearch,
		Instruction: "Find newest papers on Topic Two",
	})
	if err != nil || m2.Status != MissionRunning {
		t.Fatalf("dispatch lab-2 = (%+v, %v)", m2, err)
	}

	// Prove both missions are running simultaneously (both reach research.StartResearch before release).
	gotStarted := map[string]bool{}
	for range 2 {
		select {
		case labID := <-research.started:
			gotStarted[labID] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for parallel missions to start; started=%v", gotStarted)
		}
	}
	if !gotStarted["lab-1"] || !gotStarted["lab-2"] {
		t.Fatalf("expected both topics running concurrently, got %v", gotStarted)
	}

	// Duplicate mission on the SAME topic must be rejected with ErrMissionRunning.
	if _, err := svc.Dispatch(context.Background(), owner, "lab-1", DispatchRequest{Action: ActionCurate}); !errors.Is(err, ErrMissionRunning) {
		t.Fatalf("duplicate dispatch on lab-1 err = %v, want ErrMissionRunning", err)
	}

	// Release both and wait for clean completion.
	close(research.release)
	svc.Wait()

	// Both missions should be done, have refreshed Living Encyclopedia entries, and emitted entry_updated briefings.
	for _, labID := range []string{"lab-1", "lab-2"} {
		missions, err := svc.ListMissions(context.Background(), owner, labID, 10)
		if err != nil || len(missions) != 1 {
			t.Fatalf("missions for %s = (%+v, %v)", labID, missions, err)
		}
		if missions[0].Status != MissionDone || missions[0].FinishedAt == nil {
			t.Errorf("mission %s status=%q finished=%v err=%q", labID, missions[0].Status, missions[0].FinishedAt, missions[0].Error)
		}
		if len(missions[0].Steps) < 4 {
			t.Errorf("mission %s steps=%+v, want >= 4 steps", labID, missions[0].Steps)
		}

		entry, err := svc.GetEntry(context.Background(), owner, labID)
		if err != nil || entry.Version != 1 {
			t.Errorf("persisted entry for %s = (%+v, %v)", labID, entry, err)
		}
	}

	briefings, err := svc.ListBriefings(context.Background(), owner, BriefingFilter{})
	if err != nil {
		t.Fatal(err)
	}
	updatedCount := 0
	for _, b := range briefings {
		if b.Kind == BriefingEntryUpdated {
			updatedCount++
		}
	}
	if updatedCount != 2 {
		t.Errorf("entry_updated briefings = %d, want 2", updatedCount)
	}

	// After completion, a new mission on lab-1 with new evidence bumps the
	// encyclopedia version to v2.
	store.putSnapshot(TopicSnapshot{
		LabID:   "lab-1",
		OwnerID: owner,
		Name:    "Topic One",
		Facts:   []FactSnapshot{{ID: "f1", Claim: "Fact 1, corrected", URL: "https://one.dev/1", Agree: 1}},
	})
	m3, err := svc.Dispatch(context.Background(), owner, "lab-1", DispatchRequest{Action: ActionCurate})
	if err != nil {
		t.Fatalf("follow-up dispatch lab-1 err = %v", err)
	}
	svc.Wait()
	if m3.ID == "" {
		t.Error("expected non-empty mission ID")
	}
	entry, err := svc.GetEntry(context.Background(), owner, "lab-1")
	if err != nil || entry.Version != 2 {
		t.Errorf("entry version after second mission = (%d, %v), want 2", entry.Version, err)
	}
}

func TestGetEntryOnTheFlyAndCounterAction(t *testing.T) {
	store := newMemStore()
	owner := "owner-1"
	store.putSnapshot(TopicSnapshot{
		LabID:   "lab-x",
		OwnerID: owner,
		Name:    "Zero-Copy Parsing",
		Facts: []FactSnapshot{
			{ID: "fx1", Claim: "SIMD JSON parsing exceeds 3 GB/s.", Quote: "exceeds 3 GB/s on modern CPUs", URL: "https://simd.dev/1", Agree: 1},
		},
	})

	counter := &fakeCounter{}
	svc := NewService(store, WithCounter(counter))

	// GetEntry before any mission or refresh compiles deterministically on the fly (0 LLM calls).
	entry, err := svc.GetEntry(context.Background(), owner, "lab-x")
	if err != nil {
		t.Fatalf("GetEntry on the fly error: %v", err)
	}
	if entry.UpdatedBy != "deterministic" || !strings.Contains(entry.BodyMarkdown, "SIMD JSON parsing") {
		t.Errorf("unexpected on-the-fly entry: %+v", entry)
	}

	// Natural-language instruction classifies to counter_evidence automatically.
	_, err = svc.Dispatch(context.Background(), owner, "lab-x", DispatchRequest{
		Instruction: "Run an adversarial counter-evidence check on our parser speed claims",
	})
	if err != nil {
		t.Fatalf("dispatch auto counter err: %v", err)
	}
	svc.Wait()

	if len(counter.asked) != 1 || counter.asked[0].Claim != "SIMD JSON parsing exceeds 3 GB/s." {
		t.Errorf("counter-evidence was asked for %+v", counter.asked)
	}
}

func TestGetEntryAutoRefreshesStaleAndPlaceholderDeterministicEntries(t *testing.T) {
	store := newMemStore()
	owner := "owner-1"
	labID := "lab-refresh"

	// 1. Persist an empty v1 placeholder before async crawl/digestion finishes.
	store.putSnapshot(TopicSnapshot{
		LabID:   labID,
		OwnerID: owner,
		Name:    "Sparse Attention",
		Topic:   "Sub-quadratic attention mechanisms",
	})
	svc := NewService(store)

	v1, err := svc.RefreshEntry(context.Background(), owner, labID, false)
	if err != nil {
		t.Fatalf("RefreshEntry v1 failed: %v", err)
	}
	if v1.Version != 1 || !strings.Contains(v1.BodyMarkdown, emptyClaimsNotice) {
		t.Fatalf("expected empty v1 placeholder, got v%d:\n%s", v1.Version, v1.BodyMarkdown)
	}

	// Still empty -> GetEntry does not spuriously bump version.
	stillV1, err := svc.GetEntry(context.Background(), owner, labID)
	if err != nil || stillV1.Version != 1 {
		t.Fatalf("expected v1 unchanged when still empty, got v%d err=%v", stillV1.Version, err)
	}

	// 2. Async crawl/digestion populates facts -> GetEntry auto-refreshes and persists v2.
	past := time.Now().UTC().Add(-10 * time.Second)
	store.mu.Lock()
	e1 := store.entries[labID]
	e1.UpdatedAt = past
	store.entries[labID] = e1
	store.mu.Unlock()

	t1 := past.Add(2 * time.Second)
	store.putSnapshot(TopicSnapshot{
		LabID:   labID,
		OwnerID: owner,
		Name:    "Sparse Attention",
		Topic:   "Sub-quadratic attention mechanisms",
		Facts: []FactSnapshot{{
			ID:        "f1",
			Claim:     "Block-sparse attention cuts FLOPs by 4x at 128k context.",
			About:     "Efficiency",
			Quote:     "block-sparse attention cuts FLOPs by 4x at 128k context",
			URL:       "https://arxiv.org/abs/2602.00001",
			Title:     "Block-Sparse Paper",
			Agree:     2,
			CreatedAt: t1,
		}},
		LatestData: t1,
	})

	v2, err := svc.GetEntry(context.Background(), owner, labID)
	if err != nil {
		t.Fatalf("GetEntry after facts failed: %v", err)
	}
	if v2.Version != 2 || strings.Contains(v2.BodyMarkdown, emptyClaimsNotice) || !strings.Contains(v2.BodyMarkdown, "Block-sparse attention cuts FLOPs by 4x") {
		t.Fatalf("expected auto-refreshed v2 entry with facts, got v%d:\n%s", v2.Version, v2.BodyMarkdown)
	}

	// 3. Even newer data arrives -> GetEntry auto-refreshes again to v3.
	store.mu.Lock()
	e2 := store.entries[labID]
	e2.UpdatedAt = past.Add(4 * time.Second)
	store.entries[labID] = e2
	store.mu.Unlock()

	t2 := past.Add(6 * time.Second)
	store.putSnapshot(TopicSnapshot{
		LabID:   labID,
		OwnerID: owner,
		Name:    "Sparse Attention",
		Topic:   "Sub-quadratic attention mechanisms",
		Facts: []FactSnapshot{
			{
				ID:        "f1",
				Claim:     "Block-sparse attention cuts FLOPs by 4x at 128k context.",
				About:     "Efficiency",
				Quote:     "block-sparse attention cuts FLOPs by 4x at 128k context",
				URL:       "https://arxiv.org/abs/2602.00001",
				Title:     "Block-Sparse Paper",
				Agree:     2,
				CreatedAt: t1,
			},
			{
				ID:        "f2",
				Claim:     "Ring attention scales linearly across 64 GPUs.",
				About:     "Scaling",
				Quote:     "ring attention scales linearly across 64 GPUs",
				URL:       "https://arxiv.org/abs/2602.00002",
				Title:     "Ring Attention",
				Agree:     1,
				CreatedAt: t2,
			},
		},
		LatestData: t2,
	})

	v3, err := svc.GetEntry(context.Background(), owner, labID)
	if err != nil {
		t.Fatalf("GetEntry after newer fact failed: %v", err)
	}
	if v3.Version != 3 || !strings.Contains(v3.BodyMarkdown, "Ring attention scales linearly") {
		t.Fatalf("expected auto-refreshed v3 entry, got v%d:\n%s", v3.Version, v3.BodyMarkdown)
	}

	// Calling GetEntry again without newer data keeps v3.
	v3Again, err := svc.GetEntry(context.Background(), owner, labID)
	if err != nil || v3Again.Version != 3 {
		t.Fatalf("expected stable v3, got v%d err=%v", v3Again.Version, err)
	}

	// 4. LLM or external agent synthesized entry is NOT overwritten by deterministic auto-refresh.
	agentEntry, err := store.UpsertEntry(context.Background(), owner, TopicEntry{
		LabID:        labID,
		Title:        "Sparse Attention",
		Summary:      "Agent synthesis summary.",
		BodyMarkdown: "## Synthesis\n\nAgent-authored synthesis [1].\n",
		UpdatedBy:    "driver-alpha/reasoner-1",
	})
	if err != nil {
		t.Fatalf("UpsertEntry agent failed: %v", err)
	}
	t3 := agentEntry.UpdatedAt.Add(10 * time.Second)
	snap := store.snapshots[labID]
	snap.LatestData = t3
	store.putSnapshot(snap)

	preserved, err := svc.GetEntry(context.Background(), owner, labID)
	if err != nil {
		t.Fatalf("GetEntry preserved failed: %v", err)
	}
	if preserved.Version != agentEntry.Version || preserved.UpdatedBy != "driver-alpha/reasoner-1" {
		t.Fatalf("expected agent-authored entry to be preserved, got v%d updatedBy=%q", preserved.Version, preserved.UpdatedBy)
	}
}

// racingStore has someone write an entry while the evidence is being read.
type racingStore struct {
	*memStore
	during func()
}

func (r *racingStore) TopicSnapshot(ctx context.Context, ownerID, labID string) (TopicSnapshot, error) {
	snap, err := r.memStore.TopicSnapshot(ctx, ownerID, labID)
	if r.during != nil {
		r.during()
	}
	return snap, err
}

func TestGetEntryNeverReplacesAnAgentsEntry(t *testing.T) {
	ctx := context.Background()
	mem := newMemStore()
	mem.putSnapshot(TopicSnapshot{LabID: "lab", OwnerID: "o", Name: "Raft"})
	store := &racingStore{memStore: mem}
	svc := NewService(store)
	if _, err := svc.RefreshEntry(ctx, "o", "lab", false); err != nil {
		t.Fatal(err)
	}

	mem.putSnapshot(TopicSnapshot{
		LabID: "lab", OwnerID: "o", Name: "Raft", LatestData: time.Now().Add(time.Hour),
		Facts: []FactSnapshot{{ID: "f1", Claim: "Entries are ordered.", URL: "https://a.example/", Agree: 1}},
	})
	store.during = func() {
		_, _ = mem.UpsertEntry(ctx, "o", TopicEntry{LabID: "lab", BodyMarkdown: "agent's", UpdatedBy: "driver/m"})
		store.during = nil
	}

	got, err := svc.GetEntry(ctx, "o", "lab")
	if err != nil || got.UpdatedBy != "driver/m" || got.Version != 2 {
		t.Errorf("returned %+v, %v", got, err)
	}
	if kept := mem.entries["lab"]; kept.BodyMarkdown != "agent's" || kept.Version != 2 {
		t.Errorf("the agent's entry became %+v", kept)
	}
}

func TestGetEntryDropsEvidenceThatLeft(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	snap := TopicSnapshot{
		LabID: "lab", OwnerID: "o", Name: "Raft",
		Facts: []FactSnapshot{{ID: "f1", Claim: "Entries are ordered.", URL: "https://a.example/", Agree: 1}},
	}
	store.putSnapshot(snap)
	svc := NewService(store)
	if _, err := svc.RefreshEntry(ctx, "o", "lab", false); err != nil {
		t.Fatal(err)
	}

	snap.Facts = nil
	store.putSnapshot(snap)
	for range 2 {
		got, err := svc.GetEntry(ctx, "o", "lab")
		if err != nil || got.Version != 2 || strings.Contains(got.BodyMarkdown, "ordered") {
			t.Fatalf("v%d, %v:\n%s", got.Version, err, got.BodyMarkdown)
		}
	}
}

func TestClassifyActionInRussian(t *testing.T) {
	for _, tc := range []struct{ instruction, want string }{
		{"Найди контраргументы к главному выводу", ActionCounterEvidence},
		{"Проверка ключевых утверждений", ActionCounterEvidence},
		{"Попробуй опровергнуть этот тезис", ActionCounterEvidence},
		{"Какие источники противоречат друг другу?", ActionCounterEvidence},
		{"Сделай синтез по теме", ActionCurate},
		{"Сводка по найденным источникам и исследованиям", ActionCurate},
		{"Обнови статью энциклопедии", ActionCurate},
		{"Исследовать тему глубже и дать сводку", ActionResearch},
		{"Найти источники о квантовой коррекции", ActionResearch},
		{"Фотосинтез у кактусов: найди свежие публикации", ActionResearch},
		{"Покажи брифинг за неделю", ActionScanBriefings},
		{"Непроверенные бесконфликтные данные", ActionCurate},

		{"Найди аргументы против этого тезиса", ActionCounterEvidence},
		{"Найди возражения против главного вывода", ActionCounterEvidence},
		{"Найди контр-аргументы", ActionCounterEvidence},
		{"Найди разногласия между источниками", ActionCounterEvidence},
		{"Какие утверждения оспариваются?", ActionCounterEvidence},
		{"Поставь под сомнение главный вывод", ActionCounterEvidence},
		{"Проверим главный вывод", ActionCounterEvidence},
		{"Проверяй утверждения", ActionCounterEvidence},
		{"Критически оцени выводы", ActionCounterEvidence},
		{"Найди исследования о критической температуре сверхпроводников", ActionResearch},
		{"Research papers: критическая температура сверхпроводников", ActionResearch},
		{"Найди литературу о проверке гипотез", ActionResearch},
		{"Новые источники по теме", ActionResearch},
		{"Найди источники и сделай summary", ActionResearch},
		{"Исследовать тему и дать summary", ActionResearch},
		{"Сделай сводку критически важных выводов", ActionCurate},
		{"Подведи итоги найденных исследований", ActionCurate},
		{"Подытожь собранные источники", ActionCurate},
		{"Кратко изложи найденные публикации", ActionCurate},
		{"Собери воедино выводы исследований", ActionCurate},
		{"Сводка по research papers", ActionCurate},
		{"Summary по источникам", ActionCurate},

		{"Проверь, есть ли новые публикации", ActionResearch},
		{"Проверь новые статьи на arXiv", ActionResearch},
		{"Напиши статью по собранным источникам", ActionCurate},
		{"Перескажи источники простыми словами", ActionCurate},
		{"Убери устаревшие источники", ActionCurate},
		{"Research Критика чистого разума", ActionResearch},
		{"Research the Карабахский конфликт", ActionResearch},
		{"Compile an entry on Критика чистого разума", ActionCurate},
		{"Refresh the entry по новым источникам", ActionCurate},
		{"Найди counter-evidence по теме", ActionCounterEvidence},
		{"Find papers on conflict resolution", ActionCounterEvidence},
		{"Summary of research papers", ActionResearch},
		{"Refresh the entry", ActionCurate},
		{"Scan for alerts", ActionScanBriefings},
	} {
		if got, err := classifyAction("", tc.instruction, Intent{Preset: IntentDefault}); err != nil || got != tc.want {
			t.Errorf("%q → %q, %v; want %q", tc.instruction, got, err, tc.want)
		}
	}

	if got, _ := classifyAction("", "Просто текст", Intent{Preset: IntentContrarian}); got != ActionCounterEvidence {
		t.Errorf("the intent no longer decides without keywords: %q", got)
	}
}
