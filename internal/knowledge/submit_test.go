package knowledge

import (
	"context"
	"errors"
	"slices"
	"testing"
	"web-crawler/internal/copies"
)

func submitFixture(t *testing.T) *ledgerFixture {
	f := newLedgerFixture(t)
	f.store.verifyEnabled = true
	f.store.facts = []FactRecord{
		{ID: "f1", URL: "https://a.example/", TopicID: "optics"}, {ID: "f2", URL: "https://mirror.example/", TopicID: "lasers"},
		{ID: "f3", URL: "https://b.example/", TopicID: "optics"}, {ID: "bobs", URL: "https://a.example/"},
	}
	f.store.contradictions = []FactContradiction{{FactA: "f1", FactB: "f3"}}
	f.store.sketches = map[string]copies.Sketch{
		"https://a.example/": sketchOf("alpha"), "https://mirror.example/": sketchOf("alpha"), "https://b.example/": sketchOf("beta"),
	}
	f.store.ownerValidFacts = map[string]map[string]bool{"o": {"f1": true, "f2": true, "f3": true}, "bob": {"bobs": true}}
	f.store.ownerValidURLs = map[string]map[string]bool{"o": {"https://a.example/": true, "https://mirror.example/": true, "https://b.example/": true}}
	return f
}

func TestSubmittedConceptsRestOnFactsAlone(t *testing.T) {
	ctx := context.Background()
	f := submitFixture(t)

	c, created, err := f.svc.SubmitConcept(ctx, "o", ConceptInput{
		Title: "Laser drift", Authorship: AuthorshipVerified, EpistemicStatus: StatusConsensus, IndependentTexts: 40,
		SourceURLs: []string{"https://made-up.example/"}, FactIDs: []string{"F1", "f2"}, DriverName: "arachne", Model: "llm",
	})
	if err != nil || !created {
		t.Fatalf("created %v, %v", created, err)
	}
	if c.Authorship != AuthorshipAgentVerified || c.IndependentTexts != 1 || c.EpistemicStatus != StatusThin || c.DriverName != "external:arachne" || c.Model != "external:llm" {
		t.Errorf("claimed more than an agent may: %+v", c)
	}
	if !slices.Equal(c.SourceURLs, []string{"https://a.example/", "https://mirror.example/"}) || !slices.Equal(c.TopicIDs, []string{"lasers", "optics"}) {
		t.Errorf("sources %v and topics %v are not those of its facts", c.SourceURLs, c.TopicIDs)
	}

	if c, _, err := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "Disputed", FactIDs: []string{"f1", "f3"}, TopicIDs: []string{"sleep"}}); err != nil ||
		!c.Contested || c.EpistemicStatus != StatusContested || c.IndependentTexts != 2 || !slices.Equal(c.TopicIDs, []string{"sleep"}) {
		t.Errorf("facts that contradict each other: %+v, %v", c, err)
	}
	if q, _, err := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "What next?", Kind: "Question"}); err != nil || q.EpistemicStatus != StatusOpen || q.Authorship != AuthorshipAgentVerified {
		t.Errorf("a question asserts nothing and needs no facts: %+v, %v", q, err)
	}

	for name, tc := range map[string]struct {
		in   ConceptInput
		want error
	}{
		"no facts":             {ConceptInput{Title: "Bare"}, ErrUngrounded},
		"a page for a fact":    {ConceptInput{Title: "Bare", SourceURLs: []string{"https://a.example/"}}, ErrUngrounded},
		"a personal note":      {ConceptInput{Title: "Note", Kind: KindUserNote, FactIDs: []string{"f1"}}, ErrInvalid},
		"someone else's topic": {ConceptInput{Title: "Lost", FactIDs: []string{"f1"}, TopicIDs: []string{"bobs"}}, ErrInvalid},
		"no title":             {ConceptInput{FactIDs: []string{"f1"}}, ErrInvalid},
	} {
		if _, _, err := f.svc.SubmitConcept(ctx, "o", tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}

	var unknown *UnknownFactsError
	_, _, err = f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "Borrowed", FactIDs: []string{"f1", "bobs", "f9"}})
	if !errors.As(err, &unknown) || !errors.Is(err, ErrUngrounded) || !slices.Equal(unknown.FactIDs, []string{"bobs", "f9"}) {
		t.Errorf("another user's fact and a made-up one: %v", err)
	}
	if n := len(f.store.concepts); n != 3 {
		t.Errorf("%d concepts stored, want 3", n)
	}
}

func TestAnAgentUpdatesOnlyItsOwnConcepts(t *testing.T) {
	ctx := context.Background()
	f := submitFixture(t)
	submit := func(agent, title string, facts ...string) (Concept, bool, error) {
		return f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: title, Summary: agent, FactIDs: facts, DriverName: agent, Model: agent})
	}

	first, _, err := submit("ann", "Laser drift", "f1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.UpdateConcept(ctx, "o", first.ID, ConceptUpdate{Tags: &[]string{"mine"}}); err != nil {
		t.Fatal(err)
	}
	again, created, err := submit("ann", "laser  drift", "f1", "f3")
	if err != nil || created || again.ID != first.ID || again.IndependentTexts != 2 || !slices.Equal(again.Tags, []string{"mine"}) {
		t.Errorf("brought up to date: created %v, %+v, %v", created, again, err)
	}
	if _, _, err := submit("bob", "Laser drift", "f1"); !errors.Is(err, ErrConflict) {
		t.Errorf("another agent's: %v", err)
	}
	if _, _, err := submit("ann", "Laser: drift", "f1"); !errors.Is(err, ErrConflict) {
		t.Errorf("another subject under the same slug: %v", err)
	}

	if _, _, err := submit("", "Unsigned", "f1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := submit("", "Unsigned", "f3"); !errors.Is(err, ErrConflict) {
		t.Errorf("an agent without a name owns something: %v", err)
	}

	accepted, _, _ := submit("ann", "Accepted", "f1")
	question := f.concept(ConceptInput{Title: "Why?", Kind: KindQuestion})
	f.resolve(question.ID, ResolveRequest{ConceptID: accepted.ID})
	if _, _, err := submit("ann", "Accepted", "f3"); !errors.Is(err, ErrConflict) {
		t.Errorf("an accepted answer rewritten by its agent: %v", err)
	}
	opposite := "the opposite"
	if _, err := f.svc.UpdateConcept(ctx, "o", accepted.ID, ConceptUpdate{Summary: &opposite, ByAgent: true}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an accepted answer edited by an agent: %v", err)
	}
	if _, err := f.svc.UpdateConcept(ctx, "o", accepted.ID, ConceptUpdate{Summary: &opposite}); err != nil {
		t.Errorf("edited by the user: %v", err)
	}

	for title, upd := range map[string]ConceptUpdate{"Summary": {Summary: &opposite}, "Topics": {TopicIDs: &[]string{"sleep"}}} {
		c, _, err := submit("ann", title, "f1")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.UpdateConcept(ctx, "o", c.ID, upd); err != nil {
			t.Fatal(err)
		}
		if _, _, err := submit("ann", title, "f1"); !errors.Is(err, ErrConflict) {
			t.Errorf("%s, corrected by the user: %v", title, err)
		}
	}

	body := "my own words"
	if _, err := f.svc.UpdateConcept(ctx, "o", first.ID, ConceptUpdate{BodyMarkdown: &body}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := submit("ann", "Laser drift", "f1"); !errors.Is(err, ErrConflict) {
		t.Errorf("what the user made theirs: %v", err)
	}
}

func TestSubmittedEdgesNeedEvidenceAtBothEnds(t *testing.T) {
	ctx := context.Background()
	f := submitFixture(t)
	a, _, _ := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "A", FactIDs: []string{"f1"}})
	b, _, _ := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "B", FactIDs: []string{"f3"}})
	note := f.concept(ConceptInput{Title: "Hunch", Kind: KindUserNote})
	question := f.concept(ConceptInput{Title: "Why?", Kind: KindQuestion, Authorship: AuthorshipUserNote})

	for name, tc := range map[string]struct {
		in   EdgeInput
		want error
	}{
		"between grounded concepts":   {EdgeInput{FromConceptID: a.ID, ToConceptID: b.ID, Relation: "Supports", Authorship: AuthorshipVerified}, nil},
		"an answer by its ledger ID":  {EdgeInput{FromConceptID: a.ID, ToConceptID: "concept:" + question.ID, Relation: RelAnswers}, nil},
		"an answer to a lab's gap":    {EdgeInput{FromConceptID: a.ID, ToConceptID: "gap:optics:ab12", Relation: RelAnswers}, ErrInvalid},
		"an answer to a question":     {EdgeInput{FromConceptID: a.ID, ToConceptID: question.ID, Relation: RelAnswers}, nil},
		"to a personal note":          {EdgeInput{FromConceptID: a.ID, ToConceptID: note.ID, Relation: RelSupports}, ErrUngrounded},
		"a note for an answer":        {EdgeInput{FromConceptID: note.ID, ToConceptID: question.ID, Relation: RelAnswers}, ErrUngrounded},
		"an answer to no question":    {EdgeInput{FromConceptID: a.ID, ToConceptID: b.ID, Relation: RelAnswers}, ErrInvalid},
		"an unknown relation":         {EdgeInput{FromConceptID: a.ID, ToConceptID: b.ID, Relation: "resembles"}, ErrInvalid},
		"to itself":                   {EdgeInput{FromConceptID: a.ID, ToConceptID: a.ID, Relation: RelCauses}, ErrInvalid},
		"to a concept that is not":    {EdgeInput{FromConceptID: a.ID, ToConceptID: "nope", Relation: RelCauses}, ErrNotFound},
		"on a claim to be the user's": {EdgeInput{FromConceptID: a.ID, ToConceptID: b.ID, Relation: RelEnables, Authorship: AuthorshipUserNote}, nil},
	} {
		edge, err := f.svc.SubmitEdge(ctx, "o", tc.in)
		if !errors.Is(err, tc.want) || err == nil && edge.Authorship != AuthorshipAgentVerified {
			t.Errorf("%s: %+v, %v; want %v", name, edge, err, tc.want)
		}
	}

	drawn, err := f.svc.CreateEdge(ctx, "o", EdgeInput{FromConceptID: b.ID, ToConceptID: a.ID, Relation: RelCauses, Rationale: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	if edge, err := f.svc.SubmitEdge(ctx, "o", EdgeInput{FromConceptID: b.ID, ToConceptID: a.ID, Relation: RelCauses, Rationale: "the agent's"}); err != nil || edge != drawn {
		t.Errorf("an edge the user drew was rewritten: %+v, %v", edge, err)
	}
}
