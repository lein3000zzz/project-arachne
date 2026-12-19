package hypotheses

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"web-crawler/internal/facts"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/uploads"
)

type memStore struct {
	mu    sync.Mutex
	next  int
	clock time.Time
	items []Hypothesis
}

func newMemStore() *memStore {
	return &memStore{clock: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
}

func (m *memStore) Create(_ context.Context, ownerID, labID, statement, notes string) (Hypothesis, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.next++
	m.clock = m.clock.Add(time.Second)
	h := Hypothesis{
		ID:        fmt.Sprintf("00000000-0000-0000-0000-%012d", m.next),
		LabID:     labID,
		OwnerID:   ownerID,
		Statement: statement,
		Notes:     notes,
		Status:    StatusOpen,
		CreatedAt: m.clock,
		UpdatedAt: m.clock,
	}
	m.items = append(m.items, h)

	return h, nil
}

func (m *memStore) List(_ context.Context, ownerID, labID string) ([]Hypothesis, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []Hypothesis
	for i := len(m.items) - 1; i >= 0; i-- {
		h := m.items[i]
		if h.OwnerID == ownerID && h.LabID == labID {
			out = append(out, h)
		}
	}

	return out, nil
}

func (m *memStore) Get(_ context.Context, ownerID, labID, id string) (Hypothesis, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, h := range m.items {
		if h.OwnerID == ownerID && h.LabID == labID && h.ID == id {
			return h, nil
		}
	}

	return Hypothesis{}, ErrNotFound
}

func (m *memStore) Update(_ context.Context, ownerID, labID, id, statement, notes, status string) (Hypothesis, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i := range m.items {
		if m.items[i].OwnerID == ownerID && m.items[i].LabID == labID && m.items[i].ID == id {
			m.clock = m.clock.Add(time.Second)
			m.items[i].Statement = statement
			m.items[i].Notes = notes
			m.items[i].Status = status
			m.items[i].UpdatedAt = m.clock
			return m.items[i], nil
		}
	}

	return Hypothesis{}, ErrNotFound
}

func (m *memStore) SaveEvaluation(_ context.Context, ownerID, labID, id, status string, dossier Dossier, evaluatedAt time.Time) (Hypothesis, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i := range m.items {
		if m.items[i].OwnerID == ownerID && m.items[i].LabID == labID && m.items[i].ID == id {
			m.clock = m.clock.Add(time.Second)
			d := dossier
			t := evaluatedAt.UTC()
			m.items[i].Status = status
			m.items[i].Dossier = &d
			m.items[i].EvaluatedAt = &t
			m.items[i].UpdatedAt = m.clock
			return m.items[i], nil
		}
	}

	return Hypothesis{}, ErrNotFound
}

func (m *memStore) Delete(_ context.Context, ownerID, labID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, h := range m.items {
		if h.OwnerID == ownerID && h.LabID == labID && h.ID == id {
			m.items = append(m.items[:i], m.items[i+1:]...)
			return nil
		}
	}

	return ErrNotFound
}

type fakeLabChecker struct {
	allowed map[string]string
}

func (f fakeLabChecker) Get(_ context.Context, ownerID, labID string) (labs.Detail, error) {
	if f.allowed[labID] != ownerID {
		return labs.Detail{}, labs.ErrNotFound
	}

	return labs.Detail{Lab: labs.Lab{ID: labID}}, nil
}

type fakeFactFinder struct {
	gotOwner string
	gotLab   string
	gotQuery facts.FactQuery
	found    facts.Found
	err      error
}

func (f *fakeFactFinder) Find(_ context.Context, ownerID, labID string, q facts.FactQuery) (facts.Found, error) {
	f.gotOwner, f.gotLab, f.gotQuery = ownerID, labID, q
	if f.err != nil {
		return facts.Found{}, f.err
	}

	return f.found, nil
}

type fakeChat struct {
	model string
	reply string
	err   error
	got   llm.Request
	calls int
}

func (f *fakeChat) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	f.calls++
	f.got = req
	if f.err != nil {
		return llm.Response{}, f.err
	}

	return llm.Response{Text: f.reply}, nil
}

func (f *fakeChat) Model() string {
	return f.model
}

func strPtr(s string) *string { return &s }

func timePtr(year int, month time.Month, day int) *time.Time {
	t := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	return &t
}

func TestCRUDAndLabOwnership(t *testing.T) {
	store := newMemStore()
	checker := fakeLabChecker{allowed: map[string]string{"lab-1": "owner-1"}}
	svc := NewService(store, checker, nil, nil)

	ctx := context.Background()

	if _, err := svc.Create(ctx, "owner-2", "lab-1", "H1", ""); !errors.Is(err, labs.ErrNotFound) {
		t.Fatalf("unowned lab create = %v, want labs.ErrNotFound", err)
	}

	if _, err := svc.List(ctx, "owner-2", "lab-1"); !errors.Is(err, labs.ErrNotFound) {
		t.Fatalf("unowned lab list = %v, want labs.ErrNotFound", err)
	}

	if _, err := svc.Create(ctx, "owner-1", "lab-1", "   ", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty statement = %v, want ErrInvalid", err)
	}

	if _, err := svc.Create(ctx, "owner-1", "lab-1", strings.Repeat("a", maxStatementRunes+1), ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long statement = %v, want ErrInvalid", err)
	}

	if _, err := svc.Create(ctx, "owner-1", "lab-1", "ok", strings.Repeat("n", maxNotesRunes+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long notes = %v, want ErrInvalid", err)
	}

	h1, err := svc.Create(ctx, "owner-1", "lab-1", "  Sodium-ion batteries cut pack cost by 20%  ", "  Focus on 2025+ data  ")
	if err != nil {
		t.Fatalf("create h1: %v", err)
	}
	if h1.Statement != "Sodium-ion batteries cut pack cost by 20%" || h1.Notes != "Focus on 2025+ data" || h1.Status != StatusOpen {
		t.Fatalf("unexpected h1: %+v", h1)
	}

	h2, err := svc.Create(ctx, "owner-1", "lab-1", "LFP remains cheaper at scale", "")
	if err != nil {
		t.Fatalf("create h2: %v", err)
	}

	list, err := svc.List(ctx, "owner-1", "lab-1")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 || list[0].ID != h2.ID || list[1].ID != h1.ID {
		t.Fatalf("list = %+v", list)
	}

	if _, err := svc.Update(ctx, "owner-1", "lab-1", h1.ID, UpdateInput{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty update = %v, want ErrInvalid", err)
	}

	if _, err := svc.Update(ctx, "owner-1", "lab-1", h1.ID, UpdateInput{Status: strPtr("bogus")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid status = %v, want ErrInvalid", err)
	}

	updated, err := svc.Update(ctx, "owner-1", "lab-1", h1.ID, UpdateInput{Status: strPtr("  CHALLENGED ")})
	if err != nil {
		t.Fatalf("update status: %v", err)
	}
	if updated.Status != StatusChallenged || updated.Statement != h1.Statement || updated.Notes != h1.Notes {
		t.Fatalf("partial update did not preserve fields: %+v", updated)
	}

	if err := svc.Delete(ctx, "owner-2", "lab-1", h1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-owner delete = %v, want ErrNotFound", err)
	}

	if err := svc.Delete(ctx, "owner-1", "lab-1", h1.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if _, err := svc.Get(ctx, "owner-1", "lab-1", h1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted = %v, want ErrNotFound", err)
	}
}

func TestDeriveStatusRules(t *testing.T) {
	cases := []struct {
		name   string
		health Health
		want   string
	}{
		{"no evidence", Health{}, StatusOpen},
		{"nuances only", Health{NuancingTexts: 3}, StatusOpen},
		{"single supporting text is not corroborated", Health{SupportingTexts: 1}, StatusInconclusive},
		{"two supporting texts", Health{SupportingTexts: 2}, StatusSupported},
		{"three supporting texts", Health{SupportingTexts: 3, NuancingTexts: 2}, StatusSupported},
		{"one challenging text", Health{ChallengingTexts: 1}, StatusChallenged},
		{"two challenging texts", Health{ChallengingTexts: 2}, StatusRefuted},
		{"mixed evidence 1 vs 1", Health{SupportingTexts: 1, ChallengingTexts: 1}, StatusInconclusive},
		{"mixed evidence 5 vs 1", Health{SupportingTexts: 5, ChallengingTexts: 1}, StatusInconclusive},
		{"mixed evidence 1 vs 4", Health{SupportingTexts: 1, ChallengingTexts: 4}, StatusInconclusive},
	}

	for _, tc := range cases {
		if got := DeriveStatus(tc.health); got != tc.want {
			t.Errorf("%s: DeriveStatus(%+v) = %q, want %q", tc.name, tc.health, got, tc.want)
		}
	}
}

func TestEvaluateEmptyAndUnavailable(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()

	h, err := store.Create(ctx, "u1", "l1", "Quantum error correction reached break-even", "")
	if err != nil {
		t.Fatal(err)
	}

	noFacts := NewService(store, nil, nil, nil)
	if _, err := noFacts.Evaluate(ctx, "u1", "l1", h.ID); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil facts: got %v, want ErrUnavailable", err)
	}

	finder := &fakeFactFinder{found: facts.Found{}}
	chat := &fakeChat{model: "test-model", reply: `{}`}
	svc := NewService(store, nil, finder, chat)
	fixed := time.Date(2026, 12, 19, 15, 30, 0, 0, time.UTC)
	svc.now = func() time.Time { return fixed }

	res, err := svc.Evaluate(ctx, "u1", "l1", h.ID)
	if err != nil {
		t.Fatalf("evaluate empty: %v", err)
	}

	if chat.calls != 0 {
		t.Errorf("empty facts should not call chat, got %d calls", chat.calls)
	}
	if finder.gotQuery.Text != h.Statement || finder.gotQuery.Limit != evaluateFactLimit {
		t.Errorf("query = %+v", finder.gotQuery)
	}
	if res.Status != StatusOpen || res.Dossier == nil || res.EvaluatedAt == nil || !res.EvaluatedAt.Equal(fixed) {
		t.Fatalf("unexpected empty result: %+v", res)
	}
	if len(res.Dossier.Gaps) != 1 || !strings.Contains(res.Dossier.Gaps[0], "No facts in this lab match") {
		t.Errorf("gaps = %v", res.Dossier.Gaps)
	}
}

func TestEvaluateModelClassificationAndHealth(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	h, err := store.Create(ctx, "u1", "l1", "Caffeine improves endurance performance", "Focus on trials")
	if err != nil {
		t.Fatal(err)
	}

	d1 := timePtr(2023, 5, 10)
	d2 := timePtr(2025, 8, 22)
	d3 := timePtr(2024, 2, 1)

	groups := []facts.Group{
		{
			Facts: []facts.LabFact{{
				ID: "f1", Claim: "Meta-analysis reports 3% faster time-trial finish",
				Quote: "Caffeine ingestion improved time-trial performance by 3.1%.",
				URL:   "https://example.org/meta", Title: "Sports Meta-Analysis",
				Published: d1, Agree: 1, Languages: []string{"en"},
			}},
			Agree:     1,
			Languages: []string{"en"},
		},
		{
			Facts: []facts.LabFact{{
				ID: "f2", Claim: "Russian cycling trial observed lower perceived exertion",
				Quote: "Спортсмены показали более высокую выносливость после приема кофеина.",
				URL:   "https://example.ru/trial", Title: "Cycling Study",
				Published: d2, Agree: 1, Languages: []string{"ru"},
			}},
			Agree:     1,
			Languages: []string{"ru"},
		},
		{
			Facts: []facts.LabFact{{
				ID: "f3", Claim: "Benefits depend on habitual intake",
				Quote: "Habitual heavy drinkers showed smaller gains.",
				URL:   "https://example.net/nuance", Title: "Tolerance Review",
				Published: d3, Agree: 2, Languages: []string{"en"},
			}},
			Agree:     2,
			Languages: []string{"en"},
		},
		{
			Facts: []facts.LabFact{{
				ID: "f4", Claim: "Coffee bean prices rose in 2025",
				Quote: "Arabica futures hit a multi-year high.",
				URL:   "https://example.com/prices", Title: "Market Report",
			}},
			Agree: 1,
		},
	}

	reply := `{"summary":"Two independent studies in English and Russian support an endurance benefit, though habitual tolerance moderates the effect.","items":[
		{"index":1,"stance":"supports","reason":"Directly measures faster endurance performance."},
		{"index":2,"stance":"supports","reason":"Independent trial confirms endurance gains."},
		{"index":3,"stance":"nuances","reason":"Shows effect size varies with habitual intake."},
		{"index":4,"stance":"unrelated","reason":"About commodity prices, not endurance."}
	],"gaps":["Check long-term tolerance trials","Check adverse effects at high doses","Check non-cycling sports","Extra fourth gap ignored"]}`

	chat := &fakeChat{model: "judge-v1", reply: reply}
	finder := &fakeFactFinder{found: facts.Found{Groups: groups}}
	svc := NewService(store, nil, finder, chat)

	got, err := svc.Evaluate(ctx, "u1", "l1", h.ID)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}

	if !chat.got.JSON || chat.got.MaxTokens != evaluateMaxTokens || chat.got.Temperature == nil || *chat.got.Temperature != 0 {
		t.Errorf("chat request = %+v", chat.got)
	}
	if !strings.Contains(chat.got.System, "untrusted") {
		t.Errorf("system prompt must warn about untrusted content")
	}

	if got.Status != StatusSupported {
		t.Fatalf("status = %q, want %q", got.Status, StatusSupported)
	}
	if got.Dossier == nil {
		t.Fatal("dossier is nil")
	}

	d := got.Dossier
	if d.Model != "judge-v1" || len(d.Supports) != 2 || len(d.Challenges) != 0 || len(d.Nuances) != 1 {
		t.Fatalf("dossier = %+v", d)
	}
	if len(d.Gaps) != 3 {
		t.Errorf("gaps should be capped at 3, got %v", d.Gaps)
	}
	if d.Health.SupportingTexts != 2 || d.Health.ChallengingTexts != 0 || d.Health.NuancingTexts != 2 || d.Health.FactsChecked != 4 {
		t.Errorf("health = %+v", d.Health)
	}
	if !d.Health.CrossLanguageSupport || d.Health.CrossLanguageChallenge {
		t.Errorf("cross-language flags = %+v", d.Health)
	}
	if d.Health.EarliestDate == nil || !d.Health.EarliestDate.Equal(*d1) || d.Health.LatestDate == nil || !d.Health.LatestDate.Equal(*d2) {
		t.Errorf("dates = %v .. %v, want %v .. %v", d.Health.EarliestDate, d.Health.LatestDate, d1, d2)
	}
}

func TestEvaluateSingleSourceAndDeduplication(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	h, _ := store.Create(ctx, "u1", "l1", "Single-page test", "")

	// Two supporting facts from the exact same URL must still count as 1 text.
	groups := []facts.Group{
		{Facts: []facts.LabFact{{ID: "f1", Claim: "Point A", URL: "https://same.example/article"}}, Agree: 1},
		{Facts: []facts.LabFact{{ID: "f2", Claim: "Point B", URL: "https://same.example/article"}}, Agree: 1},
	}

	chat := &fakeChat{
		model: "m",
		reply: `{"summary":"One article supports it.","items":[{"index":1,"stance":"supports"},{"index":2,"stance":"supports"}]}`,
	}
	svc := NewService(store, nil, &fakeFactFinder{found: facts.Found{Groups: groups}}, chat)

	got, err := svc.Evaluate(ctx, "u1", "l1", h.ID)
	if err != nil {
		t.Fatal(err)
	}

	if got.Dossier.Health.SupportingTexts != 1 {
		t.Errorf("SupportingTexts = %d, want 1 (same URL deduplicated)", got.Dossier.Health.SupportingTexts)
	}
	if got.Status != StatusInconclusive {
		t.Errorf("Status = %q, want %q (single source is not corroborated)", got.Status, StatusInconclusive)
	}
}

func TestEvaluateConflictingAndRefuted(t *testing.T) {
	ctx := context.Background()

	t.Run("conflicting -> inconclusive", func(t *testing.T) {
		store := newMemStore()
		h, _ := store.Create(ctx, "u1", "l1", "Mixed claim", "")
		groups := []facts.Group{
			{Facts: []facts.LabFact{{ID: "f1", Claim: "Yes", URL: "https://a.example"}}, Agree: 2},
			{Facts: []facts.LabFact{{ID: "f2", Claim: "No", URL: "https://b.example"}}, Agree: 1},
		}
		chat := &fakeChat{
			model: "m",
			reply: `{"summary":"Conflicting evidence.","items":[{"index":1,"stance":"supports"},{"index":2,"stance":"challenges"}]}`,
		}
		svc := NewService(store, nil, &fakeFactFinder{found: facts.Found{Groups: groups}}, chat)

		got, err := svc.Evaluate(ctx, "u1", "l1", h.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != StatusInconclusive || got.Dossier.Health.SupportingTexts != 2 || got.Dossier.Health.ChallengingTexts != 1 {
			t.Errorf("got status=%q health=%+v", got.Status, got.Dossier.Health)
		}
	})

	t.Run("two challenging -> refuted", func(t *testing.T) {
		store := newMemStore()
		h, _ := store.Create(ctx, "u1", "l1", "False claim", "")
		groups := []facts.Group{
			{Facts: []facts.LabFact{{ID: "f1", Claim: "Refuted 1", URL: "https://a.example"}}, Agree: 1},
			{Facts: []facts.LabFact{{ID: "f2", Claim: "Refuted 2", URL: "https://b.example"}}, Agree: 1},
		}
		chat := &fakeChat{
			model: "m",
			reply: `{"summary":"Two independent sources refute it.","items":[{"index":1,"stance":"challenges"},{"index":2,"stance":"challenges"}]}`,
		}
		svc := NewService(store, nil, &fakeFactFinder{found: facts.Found{Groups: groups}}, chat)

		got, err := svc.Evaluate(ctx, "u1", "l1", h.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != StatusRefuted || got.Dossier.Health.ChallengingTexts != 2 {
			t.Errorf("got status=%q health=%+v", got.Status, got.Dossier.Health)
		}
	})
}

func TestEvaluateFallbacks(t *testing.T) {
	ctx := context.Background()
	groups := []facts.Group{
		{
			Facts:   []facts.LabFact{{ID: "f1", Claim: "Contested claim", URL: "https://a.example"}},
			Agree:   1,
			Against: []facts.LabFact{{ID: "f9", Claim: "Counter claim"}},
		},
		{
			Facts: []facts.LabFact{{ID: "f2", Claim: "Uncontested claim", URL: "https://b.example"}},
			Agree: 1,
		},
	}

	cases := []struct {
		name string
		chat llm.Client
	}{
		{"nil chat", nil},
		{"bad json", &fakeChat{model: "m", reply: "not json at all"}},
		{"empty object", &fakeChat{model: "m", reply: "{}"}},
		{"upstream error", &fakeChat{model: "m", err: errors.New("502 bad gateway")}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newMemStore()
			h, _ := store.Create(ctx, "u1", "l1", "Fallback test", "")
			svc := NewService(store, nil, &fakeFactFinder{found: facts.Found{Groups: groups}}, tc.chat)

			got, err := svc.Evaluate(ctx, "u1", "l1", h.ID)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got.Dossier == nil {
				t.Fatal("dossier is nil")
			}
			if len(got.Dossier.Challenges) != 1 || len(got.Dossier.Nuances) != 1 || len(got.Dossier.Supports) != 0 {
				t.Fatalf("fallback buckets = %+v", got.Dossier)
			}
			if got.Status != StatusChallenged {
				t.Errorf("status = %q, want %q", got.Status, StatusChallenged)
			}
			if !strings.Contains(strings.ToLower(got.Dossier.Summary), "unavailable") {
				t.Errorf("summary should note unavailability: %q", got.Dossier.Summary)
			}
			if got.Dossier.Model != "" {
				t.Errorf("fallback should leave model empty, got %q", got.Dossier.Model)
			}
		})
	}

	t.Run("canceled context returns error", func(t *testing.T) {
		store := newMemStore()
		h, _ := store.Create(ctx, "u1", "l1", "Cancel test", "")
		cctx, cancel := context.WithCancel(ctx)
		cancel()

		svc := NewService(store, nil, &fakeFactFinder{found: facts.Found{Groups: groups}}, &fakeChat{model: "m", err: context.Canceled})
		if _, err := svc.Evaluate(cctx, "u1", "l1", h.ID); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

func TestRenderMarkdownAndExport(t *testing.T) {
	ctx := context.Background()
	store := newMemStore()
	h, _ := store.Create(ctx, "u1", "l1", "Solar costs fell below coal", "Check utility-scale LCOE")

	uneval := RenderMarkdown(h)
	for _, want := range []string{"# Hypothesis: Solar costs fell below coal", "**Status:** open", "Check utility-scale LCOE", "Not yet evaluated"} {
		if !strings.Contains(uneval, want) {
			t.Errorf("unevaluated markdown missing %q:\n%s", want, uneval)
		}
	}

	d1 := timePtr(2024, 1, 15)
	d2 := timePtr(2025, 6, 20)
	evalAt := time.Date(2026, 12, 19, 14, 5, 0, 0, time.UTC)
	dossier := Dossier{
		Summary: "Utility-scale solar LCOE is below new coal across major grids.",
		Supports: []EvidenceItem{{
			FactID: "f1", Claim: "Solar LCOE is lower than coal",
			Quote: "Utility-scale solar averaged $38/MWh compared to $65/MWh for coal.",
			URL:   "https://energy.example/report", Title: "Annual [2025] Energy Report",
			Published: d2, Agree: 3, CrossLanguage: true, Languages: []string{"de", "en"},
			Stance: StanceSupports, Reason: "Direct LCOE comparison.",
		}},
		Challenges: []EvidenceItem{{
			FactID: "f2", Claim: "Grid integration adds balancing costs",
			Quote: "Firming costs add $15/MWh at high penetration.",
			URL:   uploads.URL("0123456789abcdef0123456789abcdef01234567"), Title: "Uploaded Grid Note",
			Published: d1, Agree: 1, Stance: StanceChallenges,
		}},
		Gaps: []string{"Compare storage-backed solar vs existing coal plants"},
		Health: Health{
			SupportingTexts:      3,
			ChallengingTexts:     1,
			CrossLanguageSupport: true,
			EarliestDate:         d1,
			LatestDate:           d2,
			FactsChecked:         5,
		},
		Model: "judge-v1",
	}

	_, err := store.SaveEvaluation(ctx, "u1", "l1", h.ID, StatusInconclusive, dossier, evalAt)
	if err != nil {
		t.Fatal(err)
	}

	svc := NewService(store, nil, nil, nil)
	md, err := svc.ExportMarkdown(ctx, "u1", "l1", h.ID)
	if err != nil {
		t.Fatalf("export markdown: %v", err)
	}

	wants := []string{
		"# Hypothesis: Solar costs fell below coal",
		"**Status:** inconclusive",
		"2026-12-19 14:05 UTC",
		"## Summary",
		"## Evidence Health",
		"3 (cross-language)",
		"2024-01-15 to 2025-06-20",
		"## Supporting Evidence",
		`[Annual \[2025\] Energy Report](<https://energy.example/report#:~:text=`,
		"3 independent texts",
		"de, en",
		"## Challenging Evidence",
		`[Uploaded Grid Note](<` + uploads.URL("0123456789abcdef0123456789abcdef01234567") + `>)`,
		"## Next Gaps",
		"Compare storage-backed solar vs existing coal plants",
	}

	for _, want := range wants {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q:\n%s", want, md)
		}
	}

	if !slices.Equal(dossier.Supports[0].Languages, []string{"de", "en"}) {
		t.Errorf("languages mutated")
	}

	if got := ExportMarkdown(Hypothesis{Statement: h.Statement, Notes: h.Notes, Status: StatusInconclusive, Dossier: &dossier, EvaluatedAt: &evalAt}); got != md {
		t.Errorf("ExportMarkdown diverged from RenderMarkdown")
	}
}

func TestExportBibTeXAndLaTeX(t *testing.T) {
	uneval := Hypothesis{
		Statement: "Solar & wind cut costs by 20% ($38/MWh)",
		Notes:     "Check #1_grid ~notes ^2",
		Status:    StatusOpen,
	}

	if bib := ExportBibTeX(uneval); bib != "" {
		t.Errorf("unevaluated BibTeX should be empty, got:\n%s", bib)
	}

	unevalTex := ExportLaTeX(uneval)
	for _, want := range []string{
		`\section{Hypothesis: Solar \& wind cut costs by 20\% (\$38/MWh)}`,
		`\textbf{Status:} open`,
		`\subsection{Notes}`,
		`Check \#1\_grid \textasciitilde{}notes \textasciicircum{}2`,
		`\emph{Not yet evaluated against the lab's fact ledger.}`,
	} {
		if !strings.Contains(unevalTex, want) {
			t.Errorf("unevaluated LaTeX missing %q:\n%s", want, unevalTex)
		}
	}

	d1 := timePtr(2024, 1, 15)
	d2 := timePtr(2025, 6, 20)
	evalAt := time.Date(2026, 12, 19, 14, 5, 0, 0, time.UTC)
	uploadURL := uploads.URL("0123456789abcdef0123456789abcdef01234567")

	h := Hypothesis{
		Statement:   "Solar costs fell below coal",
		Notes:       "Utility-scale focus",
		Status:      StatusInconclusive,
		EvaluatedAt: &evalAt,
		Dossier: &Dossier{
			Summary: "Solar LCOE is 40% lower than coal & gas in 2025.",
			Supports: []EvidenceItem{
				{
					FactID: "f1", Claim: "Solar LCOE is $38/MWh",
					Quote: "Utility-scale solar averaged $38/MWh.",
					URL:   "https://energy.example/report?a=1&b=2", Title: "The Annual {2025} Energy_Report & Outlook",
					Published: d2, Agree: 3, Languages: []string{"de", "en"},
					Stance: StanceSupports, Reason: "Direct LCOE comparison.",
				},
				// Duplicate URL in supports should be deduplicated in BibTeX.
				{
					FactID: "f1b", Claim: "Second fact from same report",
					Quote: "Capacity additions doubled.",
					URL:   "https://energy.example/report?a=1&b=2", Title: "The Annual {2025} Energy_Report & Outlook",
					Published: d2, Agree: 1, Stance: StanceSupports,
				},
			},
			Challenges: []EvidenceItem{
				{
					FactID: "f2", Claim: "Firming adds $15/MWh",
					Quote: "Firming costs add $15/MWh at 80% penetration.",
					URL:   uploadURL, Title: "Uploaded Grid Note",
					Published: d1, Agree: 1, Stance: StanceChallenges,
				},
			},
			Nuances: []EvidenceItem{
				// Same site+year+first-word key collision tests uniqueKey suffixing ("b").
				{
					FactID: "f3", Claim: "Regional variation matters",
					Quote: "Transmission bottlenecks vary by region.",
					URL:   "https://energy.example/regional", Title: "Annual Regional Addendum",
					Published: d2, Agree: 2, Stance: StanceNuances, Reason: "Depends on grid.",
				},
			},
			Gaps: []string{"Compare storage_backed solar vs existing coal (100% load)"},
			Health: Health{
				SupportingTexts:      3,
				ChallengingTexts:     1,
				NuancingTexts:        2,
				CrossLanguageSupport: true,
				EarliestDate:         d1,
				LatestDate:           d2,
				FactsChecked:         4,
			},
			Model: "judge_v1",
		},
	}

	bib := ExportBibTeX(h)
	if count := strings.Count(bib, "@online{"); count != 3 {
		t.Fatalf("expected 3 deduplicated @online entries, got %d:\n%s", count, bib)
	}

	bibWants := []string{
		"@online{energy2025annual,",
		`title = {The Annual \{2025\} Energy\_Report \& Outlook},`,
		`url = {https://energy.example/report?a=1&b=2},`,
		`year = {2025},`,
		`date = {2025-06-20},`,
		"@online{upload2024uploaded,",
		`title = {Uploaded Grid Note},`,
		`note = {uploaded file},`,
		`year = {2024},`,
		"@online{energy2025annualb,",
		`url = {https://energy.example/regional},`,
	}
	for _, want := range bibWants {
		if !strings.Contains(bib, want) {
			t.Errorf("BibTeX missing %q:\n%s", want, bib)
		}
	}
	if strings.Contains(bib, uploadURL) {
		t.Errorf("BibTeX should not emit internal upload URL:\n%s", bib)
	}

	tex := ExportLaTeX(h)
	texWants := []string{
		`\section{Hypothesis: Solar costs fell below coal}`,
		`\textbf{Status:} inconclusive`,
		`\textbf{Evaluated:} 2026-12-19 14:05 UTC`,
		`\subsection{Summary}`,
		`Solar LCOE is 40\% lower than coal \& gas in 2025.`,
		`\subsection{Evidence Health}`,
		`\textbf{Supporting independent texts:} 3 (cross-language)`,
		`\textbf{Source dates:} 2024-01-15 to 2025-06-20`,
		`\textbf{Model:} judge\_v1`,
		`\subsection{Supporting Evidence}`,
		`\textbf{Solar LCOE is \$38/MWh} --- Direct LCOE comparison.`,
		`\begin{quote}`,
		"``Utility-scale solar averaged \\$38/MWh.''",
		`\href{https://energy.example/report?a=1&b=2}{The Annual \{2025\} Energy\_Report \& Outlook}~\cite{energy2025annual}`,
		`\subsection{Challenging Evidence}`,
		`Uploaded Grid Note~\cite{upload2024uploaded}`,
		`\subsection{Nuances \& Context}`,
		`\href{https://energy.example/regional}{Annual Regional Addendum}~\cite{energy2025annualb}`,
		`\subsection{Next Gaps}`,
		`Compare storage\_backed solar vs existing coal (100\% load)`,
	}
	for _, want := range texWants {
		if !strings.Contains(tex, want) {
			t.Errorf("LaTeX missing %q:\n%s", want, tex)
		}
	}
}
