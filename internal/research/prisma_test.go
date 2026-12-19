package research

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"

	"go.uber.org/zap"
)

func TestBuildPRISMAEmptyManualLab(t *testing.T) {
	flow := BuildPRISMA(nil, 3, 14, nil)

	if flow.IdentifiedTotal != 0 || flow.UniqueWorks != 0 || flow.DuplicatesRemoved != 0 {
		t.Fatalf("unexpected identification counts: %+v", flow)
	}

	for _, ch := range []string{ChannelSearch, ChannelReference, ChannelCiting, ChannelSeed} {
		if got, ok := flow.IdentifiedByChannel[ch]; !ok || got != 0 {
			t.Errorf("channel %q = (%d, %v), want (0, true)", ch, got, ok)
		}
	}

	if flow.DigestedPages != 3 || flow.DigestedClaims != 14 {
		t.Errorf("digested = (%d, %d), want (3, 14)", flow.DigestedPages, flow.DigestedClaims)
	}

	if flow.ExcludedReasons == nil || len(flow.ExcludedReasons) != 0 {
		t.Errorf("ExcludedReasons = %#v, want empty non-nil slice", flow.ExcludedReasons)
	}

	if !hasNoteContaining(flow.StageNotes, "manual sources") {
		t.Errorf("expected manual sources note, got %v", flow.StageNotes)
	}
}

func TestBuildPRISMAFullFunnelAndExclusionCap(t *testing.T) {
	works := []Work{
		// Found via both search and reference -> 1 duplicate removed.
		{
			ID: "w1", Verdict: VerdictKeep, SourceID: "s1", Read: ReadIn,
			Finds: []Find{{Channel: ChannelSearch}, {Channel: ChannelReference}},
		},
		// Found via search and citing -> 1 duplicate removed; included.
		{
			ID: "w2", Verdict: VerdictKeep, SourceID: "s2", Read: ReadIn,
			Finds: []Find{{Channel: ChannelSearch}, {Channel: ChannelCiting}},
		},
		// Kept, sought, blocked.
		{
			ID: "w3", Verdict: VerdictKeep, SourceID: "s3", Read: ReadBlocked,
			Finds: []Find{{Channel: ChannelSeed}},
		},
		// Kept, sought, empty.
		{
			ID: "w4", Verdict: VerdictKeep, SourceID: "s4", Read: ReadEmpty,
			Finds: []Find{{Channel: ChannelSearch}},
		},
		// Kept, sought, failed.
		{
			ID: "w5", Verdict: VerdictKeep, SourceID: "s5", Read: ReadFailed,
			Finds: []Find{{Channel: ChannelSearch}},
		},
		// Kept, sought, set aside on page review.
		{
			ID: "w6", Verdict: VerdictKeep, SourceID: "s6", Read: ReadSetAside,
			Finds: []Find{{Channel: ChannelReference}},
		},
		// Kept, sought, copy of an already indexed page.
		{
			ID: "w7", Verdict: VerdictKeep, SourceID: "s7", Read: ReadCopy,
			Finds: []Find{{Channel: ChannelCiting}},
		},
		// Kept, sought, still reading.
		{
			ID: "w8", Verdict: VerdictKeep, SourceID: "s8", Read: ReadReading,
			Finds: []Find{{Channel: ChannelSearch}},
		},
		// Kept, not yet sought for retrieval.
		{
			ID: "w9", Verdict: VerdictKeep,
			Finds: []Find{{Channel: ChannelSearch}},
		},
		// Maybe.
		{
			ID: "w10", Verdict: VerdictMaybe,
			Finds: []Find{{Channel: ChannelSearch}},
		},
		// Pending.
		{
			ID: "w11", Verdict: VerdictPending,
			Finds: []Find{{Channel: ChannelSearch}},
		},
		// Dropped with duplicate reasons (different casing/punctuation).
		{
			ID: "w12", Verdict: VerdictDrop, Reason: "Off topic.",
			Finds: []Find{{Channel: ChannelSearch}},
		},
		{
			ID: "w13", Verdict: VerdictDrop, Reason: "  off   topic  ",
			Finds: []Find{{Channel: ChannelSearch}},
		},
		{
			ID: "w14", Verdict: VerdictDrop, Reason: "",
			Finds: []Find{{Channel: ChannelSearch}},
		},
	}

	// Add 14 distinct drop reasons so we verify capping to top 12.
	for i := 1; i <= 14; i++ {
		works = append(works, Work{
			ID:      fmt.Sprintf("drop-%02d", i),
			Verdict: VerdictDrop,
			Reason:  fmt.Sprintf("criterion-%02d", i),
			Finds:   []Find{{Channel: ChannelSearch}},
		})
	}

	flow := BuildPRISMA(works, 5, 42, map[string]int{"navigation_only": 2, "too_thin": 1})

	if flow.UniqueWorks != len(works) {
		t.Fatalf("UniqueWorks = %d, want %d", flow.UniqueWorks, len(works))
	}

	// 28 works, 2 works have 2 finds each => 30 total finds, 2 duplicates removed.
	if flow.IdentifiedTotal != 30 || flow.DuplicatesRemoved != 2 {
		t.Fatalf("identified=%d duplicates=%d, want 30/2", flow.IdentifiedTotal, flow.DuplicatesRemoved)
	}

	if flow.IdentifiedByChannel[ChannelSearch] != 25 ||
		flow.IdentifiedByChannel[ChannelReference] != 2 ||
		flow.IdentifiedByChannel[ChannelCiting] != 2 ||
		flow.IdentifiedByChannel[ChannelSeed] != 1 {
		t.Errorf("IdentifiedByChannel = %+v", flow.IdentifiedByChannel)
	}

	if flow.PendingScreening != 1 || flow.Kept != 9 || flow.Maybe != 1 || flow.ExcludedScreening != 17 || flow.Screened != 27 {
		t.Errorf("screening counts = pending:%d screened:%d kept:%d maybe:%d drop:%d",
			flow.PendingScreening, flow.Screened, flow.Kept, flow.Maybe, flow.ExcludedScreening)
	}

	if flow.SoughtForRetrieval != 8 || flow.Included != 2 || flow.NotRetrieved != 4 || flow.Reading != 1 || flow.CopiesRemoved != 1 {
		t.Errorf("retrieval counts = sought:%d in:%d not_retrieved:%d reading:%d copies:%d",
			flow.SoughtForRetrieval, flow.Included, flow.NotRetrieved, flow.Reading, flow.CopiesRemoved)
	}

	for _, st := range []string{ReadBlocked, ReadEmpty, ReadFailed, ReadSetAside} {
		if flow.NotRetrievedByState[st] != 1 {
			t.Errorf("NotRetrievedByState[%s] = %d, want 1", st, flow.NotRetrievedByState[st])
		}
	}

	if len(flow.ExcludedReasons) != maxPRISMAExclusionReasons {
		t.Fatalf("len(ExcludedReasons) = %d, want %d", len(flow.ExcludedReasons), maxPRISMAExclusionReasons)
	}

	if flow.ExcludedReasons[0].Count != 2 || !strings.EqualFold(flow.ExcludedReasons[0].Reason, "Off topic") {
		t.Errorf("top excluded reason = %+v, want Off topic x2", flow.ExcludedReasons[0])
	}

	if flow.ReviewRejects["navigation_only"] != 2 || flow.ReviewRejects["too_thin"] != 1 {
		t.Errorf("ReviewRejects = %+v", flow.ReviewRejects)
	}

	if flow.DigestedPages != 5 || flow.DigestedClaims != 42 {
		t.Errorf("digested = %d/%d", flow.DigestedPages, flow.DigestedClaims)
	}
}

type prismaMemStore struct {
	*memStore
	digestedPages  int
	digestedClaims int
	reviewRejects  map[string]int
}

func (p *prismaMemStore) PRISMACounts(context.Context, string) (int, int, map[string]int, error) {
	return p.digestedPages, p.digestedClaims, p.reviewRejects, nil
}

type staticLabs struct {
	owner string
	lab   labs.Detail
}

func (s *staticLabs) Get(_ context.Context, ownerID, labID string) (labs.Detail, error) {
	if ownerID != s.owner || labID != s.lab.ID {
		return labs.Detail{}, labs.ErrNotFound
	}

	return s.lab, nil
}

func (s *staticLabs) AddResearched(context.Context, string, string, labs.Researched) (labs.Source, error) {
	return labs.Source{}, nil
}

func TestServicePRISMAChecksOwnershipAndUsesPRISMAStore(t *testing.T) {
	base := newMemStore()
	base.works = []*Work{
		{ID: "w1", URL: "https://example.org/w1", Verdict: VerdictKeep, SourceID: "s1", Read: ReadIn, Finds: []Find{{Channel: ChannelSearch}}},
	}

	store := &prismaMemStore{
		memStore:       base,
		digestedPages:  2,
		digestedClaims: 9,
		reviewRejects:  map[string]int{"spam": 1},
	}

	svc := NewService(zap.NewNop().Sugar(), store, &staticLabs{owner: "u1", lab: labs.Detail{Lab: labs.Lab{ID: "lab-1"}}}, nil, nil, nil, Config{})

	flow, err := svc.PRISMA(context.Background(), "u1", "lab-1")
	if err != nil {
		t.Fatalf("PRISMA: %v", err)
	}

	if flow.Included != 1 || flow.DigestedPages != 2 || flow.DigestedClaims != 9 || flow.ReviewRejects["spam"] != 1 {
		t.Fatalf("flow = %+v", flow)
	}

	if _, err := svc.PRISMA(context.Background(), "other", "lab-1"); !errors.Is(err, labs.ErrNotFound) {
		t.Fatalf("wrong owner PRISMA = %v, want ErrNotFound", err)
	}
}

type captureLLM struct {
	lastReq llm.Request
	reply   string
}

func (c *captureLLM) Model() string { return "test-model" }

func (c *captureLLM) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	c.lastReq = req
	return llm.Response{Text: c.reply}, nil
}

func TestJudgePromptProtocolCriteria(t *testing.T) {
	subs := []Subtopic{{ID: "sub-1", Name: "Solid Electrolytes", Focus: "Ion conductivity and interfaces"}}
	batch := []Work{{ID: "w1", Kind: KindPaper, Year: 2022, Site: "Nature", Title: "Sulfide electrolytes", Snippet: "Measured ionic conductivity."}}

	baseLab := labs.Detail{Lab: labs.Lab{ID: "lab-1", Name: "Batteries", Topic: "solid-state batteries"}}

	wantUnchanged := "TOPIC: Batteries: solid-state batteries\n\n" +
		"SUBTOPICS:\n1. Solid Electrolytes: Ion conductivity and interfaces\n\n" +
		"WORKS:\n1. [paper, 2022, Nature] Sulfide electrolytes\n   Measured ionic conductivity.\n"

	gotEmpty := buildJudgePrompt(baseLab, subs, batch)
	if gotEmpty != wantUnchanged {
		t.Fatalf("empty protocol altered judge prompt:\ngot:\n%q\nwant:\n%q", gotEmpty, wantUnchanged)
	}

	withProtocol := baseLab
	withProtocol.Protocol = labs.Protocol{
		ResearchQuestion:  "Which solid electrolytes exceed 10 mS/cm?",
		InclusionCriteria: []string{"experimental impedance data", "room temperature measurements"},
		ExclusionCriteria: []string{"purely theoretical DFT studies"},
		MinYear:           2020,
		MaxYear:           2026,
		Languages:         []string{"en", "de"},
		SourceTypes:       []string{"paper", "preprint"},
	}

	chat := &captureLLM{reply: `{"works":[{"n":1,"verdict":"keep","subtopic":1,"reason":"Matches inclusion: experimental impedance data (2022)"}]}`}
	svc := NewService(zap.NewNop().Sugar(), newMemStore(), &staticLabs{owner: "u1", lab: withProtocol}, nil, nil, chat, Config{MaxTokens: 512})

	verdicts, err := svc.judge(context.Background(), withProtocol, subs, batch)
	if err != nil {
		t.Fatalf("judge: %v", err)
	}

	if len(verdicts) != 1 || verdicts[0].verdict != VerdictKeep {
		t.Fatalf("verdicts = %+v", verdicts)
	}

	if len(chat.lastReq.Messages) != 1 {
		t.Fatalf("expected 1 user message, got %d", len(chat.lastReq.Messages))
	}

	prompt := chat.lastReq.Messages[0].Content
	if !strings.HasPrefix(prompt, wantUnchanged) {
		t.Errorf("protocol prompt should append after base prompt, got:\n%s", prompt)
	}

	for _, want := range []string{
		"Protocol criteria:",
		"Research question: Which solid electrolytes exceed 10 mS/cm?",
		"Inclusion: experimental impedance data; room temperature measurements",
		"Exclusion: purely theoretical DFT studies",
		"Year range: 2020-2026",
		"Languages: en, de",
		"Source types: paper, preprint",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("judge prompt missing %q:\n%s", want, prompt)
		}
	}
}

func hasNoteContaining(notes []string, sub string) bool {
	for _, n := range notes {
		if strings.Contains(strings.ToLower(n), strings.ToLower(sub)) {
			return true
		}
	}

	return false
}
