package knowledge

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

func leadTitles(leads Leads) []string {
	var out []string
	for _, c := range leads.Concepts {
		out = append(out, c.Title)
	}
	slices.Sort(out)
	return out
}

func TestLeadsKeepNotesApartFromEvidence(t *testing.T) {
	f := newLedgerFixture(t)
	f.store.verifyEnabled = true
	f.store.facts = []FactRecord{{ID: "f1", URL: "https://a.example/"}, {ID: "f2", URL: "https://a.example/"}}
	f.store.validURLs["https://a.example/"], f.store.validURLs["https://b.example/"] = true, true
	f.store.validFacts["f1"], f.store.validFacts["f2"] = true, true

	f.concept(ConceptInput{Title: "Laser drift", SourceURLs: []string{"https://a.example/", "https://b.example/"}, FactIDs: []string{"f1", "f2"}, TopicIDs: []string{"optics"}})
	f.concept(ConceptInput{Title: "Laser stability", SourceURLs: []string{"https://b.example/"}})
	f.concept(ConceptInput{Title: "My laser hunch", Kind: KindUserNote, SourceURLs: []string{"https://a.example/"}, FactIDs: []string{"f1"}})
	f.concept(ConceptInput{Title: "Sleep spindles", Kind: KindUserNote})
	delete(f.store.validURLs, "https://b.example/")
	delete(f.store.validFacts, "f2")

	leads, err := f.svc.Leads(context.Background(), "o", LeadsRequest{Query: "why do lasers drift"})
	if err != nil {
		t.Fatal(err)
	}
	if leads.Citable || leads.Notice != LeadsNotice || len(leads.Concepts) != 3 {
		t.Fatalf("leads = %+v", leads)
	}
	byTitle := map[string]LeadConcept{}
	for _, c := range leads.Concepts {
		byTitle[c.Title] = c
	}
	if c := byTitle["Laser drift"]; leads.Concepts[0].Title != "Laser drift" || c.Authorship != AuthorshipAgentVerified || c.Caveat != "" ||
		!slices.Equal(c.FactIDs, []string{"f1"}) || !slices.Equal(c.SourceURLs, []string{"https://a.example/"}) {
		t.Errorf("grounded = %+v", c)
	}
	if c := byTitle["Laser stability"]; c.Caveat != caveatStale || len(c.SourceURLs) != 0 {
		t.Errorf("stale = %+v", c)
	}
	if c := byTitle["My laser hunch"]; c.Authorship != AuthorshipUserNote || c.Caveat != caveatNote || len(c.FactIDs)+len(c.SourceURLs) != 0 {
		t.Errorf("note = %+v", c)
	}
}

func TestLeadsFollowTheScope(t *testing.T) {
	f := newLedgerFixture(t)
	f.store.themes[2].Tags = []string{"biology"}
	f.concept(ConceptInput{Title: "Laser drift", Kind: KindUserNote, TopicIDs: []string{"lasers"}})
	f.concept(ConceptInput{Title: "Lens coating", Kind: KindUserNote, TopicIDs: []string{"optics"}})
	f.concept(ConceptInput{Title: "Laser sleep therapy", Kind: KindUserNote, TopicIDs: []string{"sleep"}})
	f.concept(ConceptInput{Title: "Laser history", SourceURLs: []string{"https://h.example/"}, Tags: []string{"history"}})

	for name, tc := range map[string]struct {
		req  LeadsRequest
		want []string
	}{
		"everywhere, by words":         {LeadsRequest{}, []string{"Laser drift", "Laser history", "Laser sleep therapy"}},
		"a topic and what it contains": {LeadsRequest{TopicIDs: []string{"optics"}}, []string{"Laser drift", "Lens coating"}},
		"a topic, by words":            {LeadsRequest{TopicIDs: []string{"optics"}, MatchedOnly: true}, []string{"Laser drift"}},
		"two topics":                   {LeadsRequest{TopicIDs: []string{"lasers", "sleep"}}, []string{"Laser drift", "Laser sleep therapy"}},
		"both of two topics":           {LeadsRequest{TopicIDs: []string{"lasers", "sleep"}, MatchAll: true}, nil},
		"a tag of the topic":           {LeadsRequest{IncludeTags: []string{"#Biology"}}, []string{"Laser sleep therapy"}},
		"without a tag":                {LeadsRequest{ExcludeTags: []string{"biology"}}, []string{"Laser drift", "Laser history"}},
		"without a page":               {LeadsRequest{ExcludedURLs: []string{"https://h.example/"}}, []string{"Laser drift", "Laser sleep therapy"}},
		"a topic, without a page":      {LeadsRequest{TopicIDs: []string{"sleep"}, PageURLs: []string{"https://h.example/"}, ExcludedURLs: []string{"https://h.example/"}}, []string{"Laser sleep therapy"}},
		"the pages in scope":           {LeadsRequest{TopicIDs: []string{"sleep"}, PageURLs: []string{"https://h.example/"}}, []string{"Laser history", "Laser sleep therapy"}},
	} {
		tc.req.Query = "how are lasers used"
		leads, err := f.svc.Leads(context.Background(), "o", tc.req)
		if err != nil || !slices.Equal(leadTitles(leads), tc.want) {
			t.Errorf("%s: %q, %v; want %q", name, leadTitles(leads), err, tc.want)
		}
	}

	if leads, _ := f.svc.Leads(context.Background(), "o", LeadsRequest{Query: "the and of"}); !leads.Empty() {
		t.Errorf("nothing to go by: %+v", leads)
	}
}

func TestAConceptIsExcludedByThePagesOfItsFacts(t *testing.T) {
	f := newLedgerFixture(t)
	f.store.verifyEnabled = true
	f.store.facts = []FactRecord{{ID: "f1", URL: "https://a.example/"}, {ID: "f2", URL: "https://draft.example/"}}
	f.store.validURLs["https://a.example/"], f.store.validFacts["f1"], f.store.validFacts["f2"] = true, true, true
	f.concept(ConceptInput{Title: "Laser drift", FactIDs: []string{"f1"}})
	f.concept(ConceptInput{Title: "Laser hum", FactIDs: []string{"f2"}})
	f.concept(ConceptInput{Title: "Laser glow", SourceURLs: []string{"https://a.example/"}, FactIDs: []string{"f2"}})

	leads, err := f.svc.Leads(context.Background(), "o", LeadsRequest{Query: "how are lasers used", ExcludedURLs: []string{"https://draft.example/"}})
	if err != nil || !slices.Equal(leadTitles(leads), []string{"Laser drift"}) {
		t.Errorf("leads %q, %v", leadTitles(leads), err)
	}
}

func TestWhatAnExcludedConceptAsksIsNoLead(t *testing.T) {
	f := newLedgerFixture(t)
	f.concept(ConceptInput{Title: "Laser history", SourceURLs: []string{"https://h.example/"}, OpenQuestions: []string{"Who built the first laser?"}})
	f.concept(ConceptInput{Title: "Laser drift", SourceURLs: []string{"https://d.example/"}, OpenQuestions: []string{"Does a laser drift when cold?"}})

	leads, err := f.svc.Leads(context.Background(), "o", LeadsRequest{Query: "how are lasers used", ExcludedURLs: []string{"https://h.example/"}})
	if err != nil || len(leads.OpenQuestions) != 1 || leads.OpenQuestions[0].Question != "Does a laser drift when cold?" {
		t.Errorf("questions = %+v, %v", leads.OpenQuestions, err)
	}
}

func TestLeadsBridgeAndAsk(t *testing.T) {
	f := newLedgerFixture(t)
	a := f.concept(ConceptInput{Title: "Laser drift", SourceURLs: []string{"https://a.example/"}, TopicIDs: []string{"lasers"}})
	b := f.concept(ConceptInput{Title: "Circadian rhythm", SourceURLs: []string{"https://a.example/"}, TopicIDs: []string{"sleep"}})
	c := f.concept(ConceptInput{Title: "Glass coating", SourceURLs: []string{"https://c.example/"}, TopicIDs: []string{"optics"}})
	f.concept(ConceptInput{Title: "Nap length", SourceURLs: []string{"https://c.example/"}, TopicIDs: []string{"sleep"}})
	f.concept(ConceptInput{Title: "Why do lasers drift?", Kind: KindQuestion, TopicIDs: []string{"lasers"}})
	f.concept(ConceptInput{Title: "Do lasers heat up?", Kind: KindQuestion, TopicIDs: []string{"lasers"}})
	closed := f.concept(ConceptInput{Title: "Are lasers loud?", Kind: KindQuestion, TopicIDs: []string{"lasers"}})
	f.resolve(closed.ID, ResolveRequest{})

	leads, err := f.svc.Leads(context.Background(), "o", LeadsRequest{Query: "Why do lasers drift", TopicIDs: []string{"lasers"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(leads.HiddenBridges) != 1 || leads.HiddenBridges[0].Via != "https://a.example/" ||
		!slices.Contains([]string{a.ID, b.ID}, leads.HiddenBridges[0].ConceptA.ID) || leads.HiddenBridges[0].ConceptA.Authorship != AuthorshipAgentVerified {
		t.Errorf("bridges = %+v; %s is not in scope", leads.HiddenBridges, c.ID)
	}
	if len(leads.OpenQuestions) != 1 || leads.OpenQuestions[0].Question != "Do lasers heat up?" {
		t.Errorf("questions = %+v: neither what is being asked nor what is resolved is a lead", leads.OpenQuestions)
	}
	if slices.Contains(leadTitles(leads), "Do lasers heat up?") {
		t.Error("a question is listed as a concept")
	}
}

func TestBridgesSayWhoseTheMiddleIs(t *testing.T) {
	ctx := context.Background()
	f := newLedgerFixture(t)
	a := f.concept(ConceptInput{Title: "Laser drift", Kind: KindUserNote, TopicIDs: []string{"lasers"}})
	b := f.concept(ConceptInput{Title: "Napping", Kind: KindUserNote, TopicIDs: []string{"sleep"}})
	mid := f.concept(ConceptInput{Title: "Heat", Kind: KindUserNote})
	for _, end := range []Concept{a, b} {
		if _, err := f.svc.CreateEdge(ctx, "o", EdgeInput{FromConceptID: mid.ID, ToConceptID: end.ID, Relation: RelRelatesTo}); err != nil {
			t.Fatal(err)
		}
	}
	leads, err := f.svc.Leads(ctx, "o", LeadsRequest{Query: "laser drift"})
	if err != nil || len(leads.HiddenBridges) != 1 || leads.HiddenBridges[0].Via != "Heat" || leads.HiddenBridges[0].ViaAuthorship != AuthorshipUserNote {
		t.Errorf("bridges = %+v, %v", leads.HiddenBridges, err)
	}
}

func TestLeadTermsMeetEndings(t *testing.T) {
	concepts := []Concept{{Title: "Выравнивание моделей"}, {Title: "RAG latency"}}
	for query, title := range map[string]string{"что дало выравнивания": "Выравнивание моделей", "is rag slow": "RAG latency"} {
		if newMatcher(query, concepts).score(title, "", "") == 0 {
			t.Errorf("%q does not meet %q", query, title)
		}
	}
	m := newMatcher("laser cooling", concepts)
	if m.score("Atoms", "", "a laser holds them") != 0 || m.score("Atoms", "", "laser cooling holds them") == 0 {
		t.Error("one word in a summary is no match, two are")
	}
}

// Leads are read before every answer: the pairs looked at must grow with the
// concepts near the question, not with the square of all of them.
func TestBridgesAreSoughtFromTheNearestConcepts(t *testing.T) {
	ids := make([]string, 1000)
	for i := range ids {
		ids[i] = fmt.Sprintf("c%03d", i)
	}
	near := map[string]bool{"c000": true, "c500": true}
	seen := make(map[[2]string]bool)
	eachPair(ids, func(id string) bool { return near[id] }, func(pair [2]string) {
		if seen[pair] || !near[pair[0]] && !near[pair[1]] {
			t.Errorf("pair %v is seen twice or touches nothing near", pair)
		}
		seen[pair] = true
	})
	if len(seen) != 2*999-1 {
		t.Errorf("%d pairs, want %d", len(seen), 2*999-1)
	}
}
