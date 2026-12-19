package labs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

type memoryProtocolStore struct {
	Store

	mu        sync.Mutex
	labs      map[string]Lab
	owners    map[string]string
	protocols map[string]Protocol
}

func newMemoryProtocolStore() *memoryProtocolStore {
	return &memoryProtocolStore{
		labs:      map[string]Lab{},
		owners:    map[string]string{},
		protocols: map[string]Protocol{},
	}
}

func (m *memoryProtocolStore) seed(ownerID, labID, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.labs[labID] = Lab{ID: labID, Name: name}
	m.owners[labID] = ownerID
}

func (m *memoryProtocolStore) GetProtocol(_ context.Context, ownerID, labID string) (Protocol, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.labs[labID]; !ok || m.owners[labID] != ownerID {
		return Protocol{}, ErrNotFound
	}

	return m.protocols[labID], nil
}

func (m *memoryProtocolStore) SetProtocol(_ context.Context, ownerID, labID string, protocol Protocol) (Protocol, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	lab, ok := m.labs[labID]
	if !ok || m.owners[labID] != ownerID {
		return Protocol{}, ErrNotFound
	}

	m.protocols[labID] = protocol
	lab.Protocol = protocol
	m.labs[labID] = lab

	return protocol, nil
}

func TestProtocolIsEmptyAndJSONOmitZero(t *testing.T) {
	emptyCases := []Protocol{
		{},
		{ResearchQuestion: "   ", Notes: "\t\n"},
		{InclusionCriteria: []string{"", "  "}, Languages: []string{" "}},
	}

	for i, p := range emptyCases {
		if !p.IsEmpty() || !p.IsZero() {
			t.Errorf("case %d: expected empty protocol, got %+v", i, p)
		}
	}

	lab := Lab{ID: "lab-1", Name: "Test"}
	raw, err := json.Marshal(lab)
	if err != nil {
		t.Fatalf("marshal lab: %v", err)
	}

	if strings.Contains(string(raw), `"protocol"`) {
		t.Fatalf("empty protocol should be omitted from Lab JSON: %s", raw)
	}

	lab.Protocol = Protocol{MinYear: 2020}
	if lab.Protocol.IsEmpty() {
		t.Fatal("protocol with MinYear should not be empty")
	}

	raw, err = json.Marshal(lab)
	if err != nil {
		t.Fatalf("marshal lab with protocol: %v", err)
	}

	if !strings.Contains(string(raw), `"protocol":{"min_year":2020}`) {
		t.Fatalf("expected protocol in Lab JSON, got: %s", raw)
	}
}

func TestProtocolNormalizeAndValidate(t *testing.T) {
	in := Protocol{
		ResearchQuestion:  "  How effective are solid-state electrolytes?  ",
		InclusionCriteria: []string{"  peer-reviewed experiments ", "", "PEER-REVIEWED EXPERIMENTS", "benchmark metrics"},
		ExclusionCriteria: []string{"  ", "marketing press releases", "opinion pieces"},
		MinYear:           2020,
		MaxYear:           2026,
		Languages:         []string{" en ", "de", "EN", ""},
		SourceTypes:       []string{"paper", "preprint", "PAPER"},
		Notes:             "  Focus on cycle-life measurements.\nInclude multi-lab replications.  ",
	}

	got, err := in.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}

	if got.ResearchQuestion != "How effective are solid-state electrolytes?" {
		t.Errorf("ResearchQuestion = %q", got.ResearchQuestion)
	}
	if !slices.Equal(got.InclusionCriteria, []string{"peer-reviewed experiments", "benchmark metrics"}) {
		t.Errorf("InclusionCriteria = %v", got.InclusionCriteria)
	}
	if !slices.Equal(got.ExclusionCriteria, []string{"marketing press releases", "opinion pieces"}) {
		t.Errorf("ExclusionCriteria = %v", got.ExclusionCriteria)
	}
	if got.MinYear != 2020 || got.MaxYear != 2026 {
		t.Errorf("years = %d..%d", got.MinYear, got.MaxYear)
	}
	if !slices.Equal(got.Languages, []string{"en", "de"}) {
		t.Errorf("Languages = %v", got.Languages)
	}
	if !slices.Equal(got.SourceTypes, []string{"paper", "preprint"}) {
		t.Errorf("SourceTypes = %v", got.SourceTypes)
	}
	if got.Notes != "Focus on cycle-life measurements.\nInclude multi-lab replications." {
		t.Errorf("Notes = %q", got.Notes)
	}

	// Single-bound years and boundary years are valid.
	for _, p := range []Protocol{
		{MinYear: 1900},
		{MaxYear: 2100},
		{MinYear: 2024, MaxYear: 2024},
	} {
		if _, err := p.Normalize(); err != nil {
			t.Errorf("Normalize(%+v): unexpected error %v", p, err)
		}
	}

	// Invalid cases.
	tooManyCriteria := make([]string, maxProtocolCriteria+1)
	for i := range tooManyCriteria {
		tooManyCriteria[i] = fmt.Sprintf("criterion-%d", i)
	}

	invalid := []struct {
		name string
		p    Protocol
	}{
		{"min year below 1900", Protocol{MinYear: 1899}},
		{"min year above 2100", Protocol{MinYear: 2101}},
		{"max year below 1900", Protocol{MaxYear: 1899}},
		{"max year above 2100", Protocol{MaxYear: 2101}},
		{"min exceeds max", Protocol{MinYear: 2025, MaxYear: 2024}},
		{"question too long", Protocol{ResearchQuestion: strings.Repeat("a", maxProtocolQuestionRunes+1)}},
		{"notes too long", Protocol{Notes: strings.Repeat("b", maxProtocolNotesRunes+1)}},
		{"too many inclusion criteria", Protocol{InclusionCriteria: tooManyCriteria}},
		{"criterion too long", Protocol{ExclusionCriteria: []string{strings.Repeat("c", maxProtocolCriterionRunes+1)}}},
		{"control char in criterion", Protocol{InclusionCriteria: []string{"line1\nline2"}}},
		{"control char in language", Protocol{Languages: []string{"en\x00"}}},
	}

	for _, tc := range invalid {
		if _, err := tc.p.Normalize(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", tc.name, err)
		}
	}
}

func TestServiceProtocolOwnershipAndRoundTrip(t *testing.T) {
	store := newMemoryProtocolStore()
	store.seed("owner-1", "lab-1", "Batteries")
	svc := NewService(store, nil, nil, Limits{MaxSources: 10})

	got, err := svc.GetProtocol(context.Background(), "owner-1", "lab-1")
	if err != nil || !got.IsEmpty() {
		t.Fatalf("initial GetProtocol = (%+v, %v), want empty", got, err)
	}

	saved, err := svc.SetProtocol(context.Background(), "owner-1", "lab-1", Protocol{
		ResearchQuestion:  "  What limits dendrite growth? ",
		InclusionCriteria: []string{" experimental study ", ""},
		MinYear:           2018,
		MaxYear:           2026,
	})
	if err != nil {
		t.Fatalf("SetProtocol: %v", err)
	}

	if saved.ResearchQuestion != "What limits dendrite growth?" || !slices.Equal(saved.InclusionCriteria, []string{"experimental study"}) {
		t.Fatalf("saved protocol = %+v", saved)
	}

	loaded, err := svc.GetProtocol(context.Background(), "owner-1", "lab-1")
	if err != nil || loaded.MinYear != 2018 || loaded.MaxYear != 2026 {
		t.Fatalf("GetProtocol after save = (%+v, %v)", loaded, err)
	}

	// Wrong owner cannot read or write.
	if _, err := svc.GetProtocol(context.Background(), "other-user", "lab-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner GetProtocol = %v, want ErrNotFound", err)
	}
	if _, err := svc.SetProtocol(context.Background(), "other-user", "lab-1", Protocol{MinYear: 2020}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner SetProtocol = %v, want ErrNotFound", err)
	}

	// Invalid protocol fails before hitting store.
	if _, err := svc.SetProtocol(context.Background(), "owner-1", "lab-1", Protocol{MinYear: 2026, MaxYear: 2020}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid SetProtocol = %v, want ErrInvalid", err)
	}

	// Clearing protocol back to empty succeeds.
	cleared, err := svc.SetProtocol(context.Background(), "owner-1", "lab-1", Protocol{})
	if err != nil || !cleared.IsEmpty() {
		t.Fatalf("cleared protocol = (%+v, %v)", cleared, err)
	}
}
