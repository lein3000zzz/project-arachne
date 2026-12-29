package harness

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"web-crawler/internal/brain"
	"web-crawler/internal/knowledge"

	"github.com/google/uuid"
)

// memConcepts turns away what the trust policy would: here, facts and concepts
// it does not know.
type memConcepts struct {
	facts    []string
	concepts map[string]knowledge.ConceptInput
	edges    []knowledge.EdgeInput
	err      error
}

func (m *memConcepts) SubmitConcept(_ context.Context, _ string, in knowledge.ConceptInput) (knowledge.Concept, bool, error) {
	if m.err != nil {
		return knowledge.Concept{}, false, m.err
	}
	if len(in.FactIDs) == 0 {
		return knowledge.Concept{}, false, knowledge.ErrUngrounded
	}
	for _, id := range in.FactIDs {
		if !slices.Contains(m.facts, id) {
			return knowledge.Concept{}, false, &knowledge.UnknownFactsError{FactIDs: []string{id}}
		}
	}
	id := fmt.Sprintf("c%d", len(m.concepts)+1)
	m.concepts[id] = in
	return knowledge.Concept{ID: id, Authorship: knowledge.AuthorshipAgentVerified, IndependentTexts: 1}, true, nil
}

func (m *memConcepts) SubmitEdge(_ context.Context, _ string, in knowledge.EdgeInput) (knowledge.Edge, error) {
	if _, ok := m.concepts[in.ToConceptID]; !ok {
		return knowledge.Edge{}, knowledge.ErrNotFound
	}
	m.edges = append(m.edges, in)
	return knowledge.Edge{ID: "e", FromConceptID: in.FromConceptID, ToConceptID: in.ToConceptID, Authorship: knowledge.AuthorshipAgentVerified}, nil
}

func TestSubmitConceptsDecidesOnEachItem(t *testing.T) {
	ctx := context.Background()
	store := &memConcepts{facts: []string{"f1"}, concepts: map[string]knowledge.ConceptInput{"old": {}}}
	gate := NewGate(nil, nil, nil, nil, WithConcepts(store))

	res, err := gate.SubmitConcepts(ctx, "u", ConceptSubmission{
		AgentName: "ann", Model: "m",
		Concepts: []ConceptInput{
			{Ref: "drift", Title: "Laser drift", FactIDs: []string{"f1"}},
			{Ref: "bare", Title: "No facts"},
			{Title: "Borrowed", FactIDs: []string{"f1", "f9"}},
			{Title: "Heat", FactIDs: []string{"f1"}},
		},
		Relations: []RelationInput{
			{From: "heat", To: " Drift ", Relation: "Causes", Rationale: "why"},
			{From: "drift", To: "old", Relation: "answers"},
			{From: "drift", To: "bare", Relation: "supports"},
			{From: "drift", To: "nowhere", Relation: "supports"},
			{From: "drift", Relation: "supports"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Accepted != 4 || res.Rejected != 5 || len(res.Concepts) != 4 || len(res.Relations) != 5 {
		t.Fatalf("result = %+v", res)
	}

	if c := res.Concepts[0]; !c.Accepted || c.ConceptID != "c2" || c.Authorship != knowledge.AuthorshipAgentVerified || c.Reason != "" {
		t.Errorf("grounded = %+v", c)
	}
	if c := res.Concepts[1]; c.Accepted || c.Reason == "" || c.ConceptID != "" {
		t.Errorf("without facts = %+v", c)
	}
	if c := res.Concepts[2]; c.Accepted || !slices.Equal(c.InvalidFactIDs, []string{"f9"}) || !strings.Contains(c.Reason, "f9") {
		t.Errorf("with a fact not in the ledger = %+v", c)
	}
	if in := store.concepts["c2"]; in.DriverName != "ann" || in.Model != "m" || in.Authorship != "" || len(in.SourceURLs) != 0 {
		t.Errorf("handed on = %+v", in)
	}

	if len(store.edges) != 2 || store.edges[0].FromConceptID != "c3" || store.edges[0].ToConceptID != "c2" || store.edges[1].ToConceptID != "old" {
		t.Errorf("edges = %+v", store.edges)
	}
	for i, reason := range map[int]string{2: "was not accepted", 3: "not found", 4: "required"} {
		if r := res.Relations[i]; r.Accepted || !strings.Contains(r.Reason, reason) {
			t.Errorf("relation %d = %+v, want %q", i, r, reason)
		}
	}
}

func TestSubmitConceptsRefusals(t *testing.T) {
	ctx := context.Background()
	one := ConceptSubmission{Concepts: []ConceptInput{{Title: "A", FactIDs: []string{"f1"}}}}
	down := errors.New("the database is down")

	for name, tc := range map[string]struct {
		gate *Gate
		user string
		sub  ConceptSubmission
		want error
	}{
		"no knowledge graph": {NewGate(nil, nil, nil, nil), "u", one, ErrUnavailable},
		"no user":            {NewGate(nil, nil, nil, nil, WithConcepts(&memConcepts{})), " ", one, ErrInvalid},
		"nothing submitted":  {NewGate(nil, nil, nil, nil, WithConcepts(&memConcepts{})), "u", ConceptSubmission{}, ErrInvalid},
		"too much at once":   {NewGate(nil, nil, nil, nil, WithConcepts(&memConcepts{})), "u", ConceptSubmission{Concepts: make([]ConceptInput, maxSubmittedConcepts+1)}, ErrInvalid},
		"a failing store":    {NewGate(nil, nil, nil, nil, WithConcepts(&memConcepts{err: down})), "u", one, down},
	} {
		if _, err := tc.gate.SubmitConcepts(ctx, tc.user, tc.sub); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

type fakeLeads struct {
	leads knowledge.Leads
	err   error
	got   knowledge.LeadsRequest
	owner string
}

func (f *fakeLeads) Leads(_ context.Context, ownerID string, req knowledge.LeadsRequest) (knowledge.Leads, error) {
	f.owner, f.got = ownerID, req
	return f.leads, f.err
}

func TestBriefKeepsLeadsApart(t *testing.T) {
	ctx := context.Background()
	lab := uuid.New()
	leads := &fakeLeads{leads: knowledge.Leads{Notice: knowledge.LeadsNotice, Concepts: []knowledge.LeadConcept{{ID: "c1", Title: "Laser drift", SourceURLs: []string{"https://lead.example/"}}}}}
	scope := &fakeBrainResolver{res: brain.ScopeResolution{Scoped: true, PageURLs: []string{"https://a.example/"}, ExcludedURLs: []string{"https://old.example/"}, MatchingPages: 1}}
	search := &fakeSearcher{}
	svc := NewBriefService(search, WithBrain(scope), WithLeads(leads))

	req := BriefRequest{Query: "why drift", LabID: strings.ToUpper(lab.String()), IncludeTags: []string{"optics"}, ExcludeTags: []string{"old"}, MatchMode: "all"}
	brief, err := svc.BuildBrief(ctx, "u", req)
	if err != nil || brief.Leads == nil || brief.Leads.Citable || len(brief.Leads.Concepts) != 1 || len(brief.Snippets) != 0 {
		t.Fatalf("brief = %+v, %v", brief, err)
	}
	if g := leads.got; leads.owner != "u" || g.Query != "why drift" || !slices.Equal(g.TopicIDs, []string{lab.String()}) || !g.MatchAll ||
		!slices.Equal(g.IncludeTags, req.IncludeTags) || !slices.Equal(g.ExcludeTags, req.ExcludeTags) || !slices.Equal(g.PageURLs, scope.res.PageURLs) || !slices.Equal(g.ExcludedURLs, scope.res.ExcludedURLs) {
		t.Errorf("leads asked for %+v", g)
	}

	// A gap in the evidence is where a lead helps most.
	scope.res.PageURLs, scope.res.MatchingPages = nil, 0
	if brief, err := svc.BuildBrief(ctx, "u", req); err != nil || !brief.WeakMatch || brief.Leads == nil {
		t.Errorf("an empty scope: %+v, %v", brief, err)
	}

	leads.err = errors.New("down")
	if brief, err := svc.BuildBrief(ctx, "u", req); err != nil || brief.Leads != nil {
		t.Errorf("without leads the brief stands: %+v, %v", brief.Leads, err)
	}
	if brief, err := NewBriefService(search).BuildBrief(ctx, "u", BriefRequest{Query: "q"}); err != nil || brief.Leads != nil {
		t.Errorf("no knowledge graph: %+v, %v", brief.Leads, err)
	}
}
