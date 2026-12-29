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

func TestAnAgentDoesNotReopenAQuestionByAskingIt(t *testing.T) {
	ctx := context.Background()
	f := submitFixture(t)
	f.gaps.gaps = []LabGap{{LabID: "optics", Question: "Why do lasers drift?", AskedAt: f.at(-9)}, {LabID: "optics", Question: "Are lasers loud?", AskedAt: f.at(-9)}}
	ids := f.open()
	f.resolve(ids[0], ResolveRequest{})
	f.resolve(ids[1], ResolveRequest{Action: ResolveDismiss})
	f.now = f.at(1)

	for _, title := range []string{"why do lasers  drift", "Are lasers loud?"} {
		if _, _, err := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: title, Kind: KindQuestion, DriverName: "ann"}); !errors.Is(err, ErrConflict) {
			t.Errorf("%q submitted: %v", title, err)
		}
		if _, err := f.svc.CreateConcept(ctx, "o", ConceptInput{Title: title, Kind: KindQuestion, ByAgent: true}); !errors.Is(err, ErrConflict) {
			t.Errorf("%q created by an agent: %v", title, err)
		}
	}
	if open := f.open(); len(open) != 0 {
		t.Errorf("open again: %v", open)
	}

	// Nor by another name first, nor as another kind.
	noise, _, err := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "Noise", Kind: KindQuestion})
	if err != nil {
		t.Fatal(err)
	}
	closed := "Are lasers loud?"
	if _, err := f.svc.UpdateConcept(ctx, "o", noise.ID, ConceptUpdate{Title: &closed, ByAgent: true}); !errors.Is(err, ErrConflict) {
		t.Errorf("renamed: %v", err)
	}
	loud, _, err := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: closed, FactIDs: []string{"f1"}})
	if err != nil {
		t.Fatal(err)
	}
	asked := KindQuestion
	if _, err := f.svc.UpdateConcept(ctx, "o", loud.ID, ConceptUpdate{Kind: &asked, ByAgent: true}); !errors.Is(err, ErrConflict) {
		t.Errorf("made a question: %v", err)
	}
	for _, c := range []Concept{noise, loud} {
		if err := f.svc.DeleteConcept(ctx, "o", c.ID); err != nil {
			t.Fatal(err)
		}
	}

	// Dismissed in its lab, a question is closed too.
	f.gaps.gaps = append(f.gaps.gaps, LabGap{LabID: "sleep", Question: "Who naps?", AskedAt: f.at(-9), Dismissed: true})
	if _, _, err := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "Who naps?", Kind: KindQuestion}); !errors.Is(err, ErrConflict) {
		t.Errorf("dismissed in its lab: %v", err)
	}

	// What is not closed may be asked, and the user may ask anything.
	if _, _, err := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "Do lasers age?", Kind: KindQuestion}); err != nil {
		t.Error(err)
	}
	f.concept(ConceptInput{Title: "Why do lasers drift?", Kind: KindQuestion})
	if open := f.open(); len(open) != 2 {
		t.Errorf("open: %v, want the agent's new question and the user's", open)
	}

	// Reopened by the user, it is an agent's to ask too.
	if _, err := f.svc.ReopenQuestion(ctx, "o", ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "Are lasers loud?", Kind: KindQuestion}); err != nil {
		t.Errorf("reopened: %v", err)
	}
}

func TestAnAgentDoesNotRedrawAnAgreedEdge(t *testing.T) {
	ctx := context.Background()
	f := submitFixture(t)
	a, _, _ := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "A", FactIDs: []string{"f1"}})
	b, _, _ := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "B", FactIDs: []string{"f3"}})
	question := f.concept(ConceptInput{Title: "Why?", Kind: KindQuestion})
	accepted := f.resolve(question.ID, ResolveRequest{ConceptID: a.ID, Rationale: "agreed"}).Answers[0]
	verified, _, err := f.store.UpsertEdge(ctx, Edge{OwnerID: "o", FromConceptID: a.ID, ToConceptID: b.ID, Relation: RelRefutes, Rationale: "from facts", Authorship: AuthorshipVerified, Confidence: 0.8})
	if err != nil {
		t.Fatal(err)
	}
	proposed, err := f.svc.CreateEdge(ctx, "o", EdgeInput{FromConceptID: b.ID, ToConceptID: question.ID, Relation: RelAnswers, Rationale: "first", ByAgent: true})
	if err != nil {
		t.Fatal(err)
	}

	link := func(from, to, relation string, byAgent bool) Edge {
		t.Helper()
		e, err := f.svc.CreateEdge(ctx, "o", EdgeInput{FromConceptID: from, ToConceptID: to, Relation: relation, Rationale: "rewritten", Authorship: AuthorshipUserNote, Confidence: 0.1, ByAgent: byAgent})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	if e := link(a.ID, b.ID, RelRefutes, true); e != verified {
		t.Errorf("a verified edge became %+v", e)
	}
	if e := link(a.ID, question.ID, RelAnswers, true); e.ID != accepted.EdgeID || e.Rationale != "agreed" || e.Authorship == AuthorshipUserNote && accepted.Authorship != AuthorshipUserNote {
		t.Errorf("an accepted answer became %+v", e)
	}
	if e := link(b.ID, question.ID, RelAnswers, true); e.ID != proposed.ID || e.Rationale != "rewritten" {
		t.Errorf("a proposal is still an agent's to rewrite: %+v", e)
	}
	if e := link(a.ID, b.ID, RelRefutes, false); e.Rationale != "rewritten" {
		t.Errorf("the user's own word did not count: %+v", e)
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
