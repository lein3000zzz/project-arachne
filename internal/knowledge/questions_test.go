package knowledge

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

type memoryGaps struct {
	gaps []LabGap
}

func (m *memoryGaps) OwnerGaps(context.Context, string) ([]LabGap, error) {
	return slices.Clone(m.gaps), nil
}

func (m *memoryGaps) Dismiss(_ context.Context, _, labID, question string) error {
	return m.set(labID, question, true)
}

func (m *memoryGaps) Restore(_ context.Context, _, labID, question string) error {
	return m.set(labID, question, false)
}

func (m *memoryGaps) set(labID, question string, dismissed bool) error {
	for i, g := range m.gaps {
		if g.LabID == labID && g.Question == question {
			m.gaps[i].Dismissed = dismissed
			return nil
		}
	}
	return ErrNotFound
}

type ledgerFixture struct {
	*testing.T
	store *memoryStore
	gaps  *memoryGaps
	svc   *Service
	now   time.Time
}

func newLedgerFixture(t *testing.T) *ledgerFixture {
	f := &ledgerFixture{T: t, store: newMemoryStore(), gaps: &memoryGaps{}, now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	f.store.themes = []ThemeRecord{{ID: "optics", Name: "Optics"}, {ID: "lasers", Name: "Lasers"}, {ID: "sleep", Name: "Sleep"}}
	f.store.themeRelations = []ThemeRelation{{ParentID: "optics", ChildID: "lasers", Relation: "contains"}}
	f.store.clock = func() time.Time { return f.now }
	f.svc = NewService(f.store, WithGapSource(f.gaps), WithClock(func() time.Time { return f.now }))
	return f
}

func (f *ledgerFixture) at(minutes int) time.Time {
	return f.now.Add(time.Duration(minutes) * time.Minute)
}

func (f *ledgerFixture) concept(in ConceptInput) Concept {
	f.Helper()
	c, err := f.svc.CreateConcept(context.Background(), "o", in)
	if err != nil {
		f.Fatalf("creating %q: %v", in.Title, err)
	}
	return c
}

func (f *ledgerFixture) ledger(filter LedgerFilter) QuestionLedger {
	f.Helper()
	l, err := f.svc.QuestionLedger(context.Background(), "o", filter)
	if err != nil {
		f.Fatal(err)
	}
	return l
}

func (f *ledgerFixture) open() []string {
	f.Helper()
	var ids []string
	for _, q := range f.ledger(LedgerFilter{}).Questions {
		ids = append(ids, q.ID)
	}
	slices.Sort(ids)
	return ids
}

func (f *ledgerFixture) resolve(id string, req ResolveRequest) LedgerQuestion {
	f.Helper()
	q, err := f.svc.ResolveQuestion(context.Background(), "o", id, req)
	if err != nil {
		f.Fatalf("resolving %s: %v", id, err)
	}
	return q
}

func TestTheLedgerListsEachQuestionOnce(t *testing.T) {
	f := newLedgerFixture(t)
	asked := f.concept(ConceptInput{Title: "Why do lasers drift?", Kind: KindQuestion, TopicIDs: []string{"lasers"}})
	f.concept(ConceptInput{Title: "Cavity length", Kind: KindUserNote, TopicIDs: []string{"optics"}, OpenQuestions: []string{"Does heat matter?", "why do lasers  drift"}})
	f.gaps.gaps = []LabGap{
		{LabID: "optics", Question: "why do lasers drift", Reason: "nothing", AskedAt: f.at(-5)},
		{LabID: "sleep", Question: "What is REM?", Reason: "weak", AskedAt: f.at(-9)},
		{LabID: "sleep", Question: "Who cares?", Reason: "weak", AskedAt: f.at(-9), Dismissed: true},
	}
	f.store.asks = []AskedTurn{
		{TurnID: "t1", ThreadID: "th", Question: "WHY do lasers drift??", Abstained: true, AskedAt: f.at(-3)},
		{TurnID: "t2", ThreadID: "th", Question: "How long is a nap?", Weak: true, TopicIDs: []string{"sleep"}, AskedAt: f.at(-2)},
		{TurnID: "t3", ThreadID: "th", Question: "What is coffee?", Weak: true, AskedAt: f.at(-8)},
		{TurnID: "t4", ThreadID: "th", Question: "what is coffee", AskedAt: f.at(-1)},
	}

	l := f.ledger(LedgerFilter{})
	if l.Total != 4 || l.BySource[QuestionFromConcept] != 2 || l.BySource[QuestionFromLabGap] != 1 || l.BySource[QuestionFromTurn] != 1 {
		t.Fatalf("total %d by source %v: %+v", l.Total, l.BySource, l.Questions)
	}
	first := l.Questions[0]
	if first.ID != "concept:"+asked.ID || first.Source != QuestionFromConcept || len(first.Origins) != 4 || len(first.Topics) != 2 || !first.AskedAt.Equal(f.now) {
		t.Errorf("first = %+v", first)
	}

	for topic, want := range map[string]int{"optics": 2, "lasers": 1, "sleep": 2} {
		if got := f.ledger(LedgerFilter{TopicID: topic}); got.Total != want {
			t.Errorf("%s: %d questions, want %d: %+v", topic, got.Total, want, got.Questions)
		}
	}
	if all := f.ledger(LedgerFilter{IncludeResolved: true}); all.Total != 6 {
		t.Errorf("with the closed ones: %d, want 6", all.Total)
	}
	if dismissed := f.ledger(LedgerFilter{Status: "Dismissed"}); dismissed.Total != 1 || dismissed.Questions[0].Question != "Who cares?" {
		t.Errorf("dismissed: %+v", dismissed.Questions)
	}
	if limited := f.ledger(LedgerFilter{Limit: 1}); len(limited.Questions) != 1 || limited.Total != 4 {
		t.Errorf("limited to one: %d of %d", len(limited.Questions), limited.Total)
	}

	for _, bad := range []struct {
		filter LedgerFilter
		want   error
	}{{LedgerFilter{Status: "ajar"}, ErrInvalid}, {LedgerFilter{TopicID: "someone-elses"}, ErrNotFound}} {
		if _, err := f.svc.QuestionLedger(context.Background(), "o", bad.filter); !errors.Is(err, bad.want) {
			t.Errorf("%+v: %v, want %v", bad.filter, err, bad.want)
		}
	}
}

func TestAnAnswerClosesAQuestionOnlyOnceAccepted(t *testing.T) {
	ctx := context.Background()
	f := newLedgerFixture(t)
	question := f.concept(ConceptInput{Title: "Why do lasers drift?", Kind: KindQuestion, Authorship: AuthorshipUserNote})
	answer := f.concept(ConceptInput{Title: "Thermal drift", SourceURLs: []string{"https://a.example/"}})
	id := "concept:" + question.ID

	edge, err := f.svc.SubmitEdge(ctx, "o", EdgeInput{FromConceptID: answer.ID, ToConceptID: question.ID, Relation: RelAnswers})
	if err != nil || edge.Authorship != AuthorshipAgentVerified {
		t.Fatalf("an agent's answer to the user's question: %+v, %v", edge, err)
	}
	l := f.ledger(LedgerFilter{})
	if l.Total != 1 || len(l.Questions[0].Answers) != 1 || l.Questions[0].Answers[0].Accepted {
		t.Fatalf("proposed: %+v", l.Questions)
	}

	got := f.resolve(id, ResolveRequest{EdgeID: edge.ID})
	if got.Status != QuestionResolved || !got.Answers[0].Accepted || len(f.open()) != 0 {
		t.Errorf("accepted: %+v", got)
	}
	if ov, _ := f.svc.BuildOverview(ctx, "o"); slices.ContainsFunc(ov.OpenQuestions, func(q OpenQuestionItem) bool { return q.ConceptID == question.ID }) {
		t.Errorf("the overview still asks %+v", ov.OpenQuestions)
	}

	// Renamed, the question keeps its answer.
	title := "Why does a laser wander?"
	if _, err := f.svc.UpdateConcept(ctx, "o", question.ID, ConceptUpdate{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if len(f.open()) != 0 {
		t.Errorf("renamed, it is open again: %v", f.open())
	}
	if reopened, err := f.svc.ReopenQuestion(ctx, "o", id); err != nil || reopened.Status != QuestionOpen || reopened.Answers[0].Accepted {
		t.Errorf("reopened: %+v, %v", reopened, err)
	}

	f.resolve(id, ResolveRequest{ConceptID: answer.ID})
	if edges, _ := f.store.ListEdges(ctx, "o"); len(edges) != 1 || edges[0].Authorship != AuthorshipAgentVerified {
		t.Errorf("accepting the same concept rewrote its edge: %+v", edges)
	}
	if err := f.svc.DeleteEdge(ctx, "o", edge.ID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.open(), []string{id}) {
		t.Errorf("unlinked, the question stays closed")
	}

	if got := f.resolve(id, ResolveRequest{Action: ResolvePropose, ConceptID: answer.ID}); got.Status != QuestionOpen || len(got.Answers) != 1 || got.Answers[0].Accepted {
		t.Errorf("proposed over the API: %+v", got)
	}

	// Drawn by the user, an answer is accepted at once.
	drawn, err := f.svc.CreateEdge(ctx, "o", EdgeInput{FromConceptID: answer.ID, ToConceptID: question.ID, Relation: RelAnswers})
	if err == nil {
		err = f.svc.AcceptAnswer(ctx, "o", drawn)
	}
	if err != nil || len(f.open()) != 0 {
		t.Errorf("drawn by the user: open %v, %v", f.open(), err)
	}
	other, _ := f.svc.CreateEdge(ctx, "o", EdgeInput{FromConceptID: answer.ID, ToConceptID: question.ID, Relation: RelRelatesTo})
	if err := f.svc.AcceptAnswer(ctx, "o", other); err != nil {
		t.Errorf("an edge that answers nothing: %v", err)
	}
}

func TestResolvingGapsAndTurns(t *testing.T) {
	ctx := context.Background()
	f := newLedgerFixture(t)
	f.gaps.gaps = []LabGap{
		{LabID: "optics", Question: "What is a laser?", Reason: "nothing", AskedAt: f.at(-9)},
		{LabID: "sleep", Question: "what is a laser", Reason: "weak", AskedAt: f.at(-8)},
	}
	f.store.asks = []AskedTurn{
		{TurnID: "t1", ThreadID: "th", Question: "How long is a nap?", Abstained: true, AskedAt: f.at(-7)},
		{TurnID: "t2", ThreadID: "th", Question: "How long is a nap?", Weak: true, AskedAt: f.at(-6)},
	}
	f.store.turns["th:t3"] = TurnRecord{ID: "t3", ThreadID: "th", Question: "How long is a nap?", AnswerText: "Twenty minutes [1].", SourceURLs: []string{"https://a.example/"}, Verified: true, ByServer: true, ScopeTopicIDs: []string{"sleep", "optics"}}

	gap := f.ledger(LedgerFilter{TopicID: "sleep"}).Questions[0]
	if got := f.resolve(gap.ID, ResolveRequest{Action: ResolveDismiss}); got.Status != QuestionDismissed {
		t.Errorf("dismissed: %+v", got)
	}
	if !f.gaps.gaps[0].Dismissed || !f.gaps.gaps[1].Dismissed {
		t.Errorf("the labs still list it: %+v", f.gaps.gaps)
	}
	f.now = f.at(1)
	if reopened, err := f.svc.ReopenQuestion(ctx, "o", gap.ID); err != nil || reopened.Status != QuestionOpen || f.gaps.gaps[0].Dismissed {
		t.Errorf("reopened: %+v, %v", reopened, err)
	}

	// Answered in a thread since, a question can still take that answer.
	f.store.asks = append(f.store.asks, AskedTurn{TurnID: "t3", ThreadID: "th", Question: "how long is a nap", AskedAt: f.at(-1)})
	if slices.Contains(f.open(), "turn:t2") {
		t.Error("answered when asked again, it is still open")
	}
	got := f.resolve("turn:t1", ResolveRequest{ThreadID: "th", TurnID: "t3"})
	if got.Status != QuestionResolved || len(got.Answers) != 1 || !got.Answers[0].Accepted {
		t.Fatalf("resolved by a turn: %+v", got)
	}
	if c, err := f.store.GetConcept(ctx, "o", got.Answers[0].ConceptID); err != nil || c.Authorship != AuthorshipVerified || !slices.Equal(c.TopicIDs, []string{"optics", "sleep"}) {
		t.Errorf("crystallized: %+v, %v", c, err)
	}

	// Reopened, it is open although a later turn answered it.
	if reopened, err := f.svc.ReopenQuestion(ctx, "o", "turn:t2"); err != nil || reopened.Status != QuestionOpen || !slices.Contains(f.open(), "turn:t2") {
		t.Errorf("reopened: %+v, %v", reopened, err)
	}

	// Asked again and failed since: open again.
	f.resolve("turn:t2", ResolveRequest{})
	f.store.asks = append(f.store.asks, AskedTurn{TurnID: "t4", ThreadID: "th", Question: "How long is a nap?", Weak: true, AskedAt: f.at(5)})
	if !slices.Contains(f.open(), "turn:t4") {
		t.Errorf("open: %v", f.open())
	}
}

func TestResolveRefusals(t *testing.T) {
	f := newLedgerFixture(t)
	question := f.concept(ConceptInput{Title: "Why?", Kind: KindQuestion})
	other := f.concept(ConceptInput{Title: "How?", Kind: KindQuestion})
	f.gaps.gaps = []LabGap{{LabID: "optics", Question: "What?", Reason: "weak", AskedAt: f.now}}
	f.store.turns["th:weak"] = TurnRecord{ID: "weak", ThreadID: "th", Question: "Why?", AnswerText: "Hm [1].", SourceURLs: []string{"https://a.example/"}, Weak: true}
	gap := f.ledger(LedgerFilter{TopicID: "optics"}).Questions[0].ID

	for name, tc := range map[string]struct {
		id   string
		req  ResolveRequest
		want error
	}{
		"an unknown question":         {"concept:nope", ResolveRequest{}, ErrNotFound},
		"an unknown action":           {question.ID, ResolveRequest{Action: "shrug"}, ErrInvalid},
		"two answers":                 {question.ID, ResolveRequest{ConceptID: "a", EdgeID: "b"}, ErrInvalid},
		"a dismissal with an answer":  {question.ID, ResolveRequest{Action: ResolveDismiss, ConceptID: "a"}, ErrInvalid},
		"a proposal without one":      {question.ID, ResolveRequest{Action: ResolvePropose}, ErrInvalid},
		"a proposal on a gap":         {gap, ResolveRequest{Action: ResolvePropose, ConceptID: other.ID}, ErrInvalid},
		"a question for an answer":    {question.ID, ResolveRequest{ConceptID: other.ID}, ErrInvalid},
		"an answer to something else": {question.ID, ResolveRequest{EdgeID: "e-9"}, ErrNotFound},
		"a weak turn":                 {question.ID, ResolveRequest{ThreadID: "th", TurnID: "weak"}, ErrUngrounded},
	} {
		if _, err := f.svc.ResolveQuestion(context.Background(), "o", tc.id, tc.req); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if len(f.open()) != 3 {
		t.Errorf("a refusal closed something: %v", f.open())
	}
	if _, err := f.svc.QuestionLedger(context.Background(), "someone else", LedgerFilter{}); err != nil {
		t.Error(err)
	}
}

func TestAnAgentsAnswerDecidesNothing(t *testing.T) {
	f := newLedgerFixture(t)
	f.store.themes[1].Tags = []string{"beams"}
	f.store.asks = []AskedTurn{
		{TurnID: "t1", ThreadID: "th", Question: "Why do lasers drift?", Abstained: true, SavedAs: "sleep", TopicIDs: []string{"optics"}, IncludeTags: []string{"beams"}, ExcludeTags: []string{"old"}, MatchMode: "all", AskedAt: f.at(-5)},
		{TurnID: "t2", ThreadID: "other", Question: "Why do lasers drift?", WriteBack: true, AskedAt: f.at(-1)},
	}
	l := f.ledger(LedgerFilter{TopicID: "optics"})
	if l.Total != 1 {
		t.Fatalf("asked under a tag of a topic, and answered by an agent alone: %+v", l.Questions)
	}
	if o := l.Questions[0].Origins[0]; !slices.Equal(o.ScopeTopicIDs, []string{"optics"}) || !slices.Equal(o.IncludeTags, []string{"beams"}) || !slices.Equal(o.ExcludeTags, []string{"old"}) || o.MatchMode != "all" || o.Question != "Why do lasers drift?" {
		t.Errorf("origin = %+v", o)
	}
	if f.ledger(LedgerFilter{TopicID: "lasers"}).Total != 1 || f.ledger(LedgerFilter{TopicID: "sleep"}).Total != 1 {
		t.Error("neither the topic with its tag nor the one its thread was saved as lists it")
	}
	leads, err := f.svc.Leads(context.Background(), "o", LeadsRequest{Query: "laser heat", IncludeTags: []string{"beams"}})
	if err != nil || len(leads.OpenQuestions) != 1 {
		t.Errorf("leads under the tag: %+v, %v", leads.OpenQuestions, err)
	}
}

func TestAGapFollowsItsAnswer(t *testing.T) {
	ctx := context.Background()
	setup := func() (f *ledgerFixture, question, answer Concept) {
		f = newLedgerFixture(t)
		f.gaps.gaps = []LabGap{
			{LabID: "optics", Question: "What is a laser?", Reason: "weak", AskedAt: f.at(-9)},
			{LabID: "sleep", Question: "What is a laser?", Reason: "weak", AskedAt: f.at(-9), Dismissed: true},
		}
		question = f.concept(ConceptInput{Title: "What is a laser?", Kind: KindQuestion})
		answer = f.concept(ConceptInput{Title: "Lasing", SourceURLs: []string{"https://a.example/"}})
		f.resolve(question.ID, ResolveRequest{ConceptID: answer.ID})
		f.resolve(question.ID, ResolveRequest{ConceptID: answer.ID})
		if len(f.open()) != 0 || !f.gaps.gaps[0].Dismissed {
			t.Fatalf("open %v, gaps %+v", f.open(), f.gaps.gaps)
		}
		return f, question, answer
	}

	f, _, answer := setup()
	if err := f.svc.DeleteConcept(ctx, "o", answer.ID); err != nil {
		t.Fatal(err)
	}
	if len(f.open()) != 1 || f.gaps.gaps[0].Dismissed || !f.gaps.gaps[1].Dismissed {
		t.Errorf("the answer deleted: open %v, gaps %+v; one was dismissed by hand", f.open(), f.gaps.gaps)
	}

	f, question, answer := setup()
	if err := f.svc.DeleteConcept(ctx, "o", question.ID); err != nil {
		t.Fatal(err)
	}
	if len(f.open()) != 0 || !f.gaps.gaps[0].Dismissed {
		t.Errorf("the question concept deleted, its answer kept: open %v, gaps %+v", f.open(), f.gaps.gaps)
	}
	if err := f.svc.DeleteConcept(ctx, "o", answer.ID); err != nil || f.gaps.gaps[0].Dismissed {
		t.Errorf("then the answer: gaps %+v, %v", f.gaps.gaps, err)
	}

	f, question, _ = setup()
	title := "What is a maser?"
	if _, err := f.svc.UpdateConcept(ctx, "o", question.ID, ConceptUpdate{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ReopenQuestion(ctx, "o", question.ID); err != nil || len(f.open()) != 2 || f.gaps.gaps[0].Dismissed || !f.gaps.gaps[1].Dismissed {
		t.Errorf("reopened under another name: open %v, gaps %+v, %v", f.open(), f.gaps.gaps, err)
	}
}

func TestWhatTheOwnerAcceptedIsNoLongerAnAgentsToChange(t *testing.T) {
	ctx := context.Background()
	f := newLedgerFixture(t)
	question := f.concept(ConceptInput{Title: "Cause of drift", Kind: KindQuestion})
	turn := TurnRecord{ID: "t1", ThreadID: "th", Question: "Why do lasers drift?", AnswerText: "Heat [1].", SourceURLs: []string{"https://a.example/"}, Verified: true, DriverName: "ann"}
	f.store.turns["th:t1"] = turn
	got := f.resolve(question.ID, ResolveRequest{ThreadID: "th", TurnID: "t1"})
	answer := got.Answers[0].ConceptID

	turn.ID, turn.AnswerText = "t2", "Not heat [1]."
	f.store.turns["th:t2"] = turn
	if c, err := f.svc.CrystallizeTurn(ctx, "o", "th", "t2"); err != nil || c.ID == answer {
		t.Errorf("another answer of the agent's: %+v, %v", c, err)
	}
	if c, err := f.svc.CrystallizeTurn(ctx, "o", "th", "t1"); err != nil || c.ID != answer {
		t.Errorf("the same answer again: %+v, %v", c, err)
	}
	title := "Are lasers safe?"
	if _, err := f.svc.UpdateConcept(ctx, "o", question.ID, ConceptUpdate{Title: &title, ByAgent: true}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an agent renamed a settled question: %v", err)
	}

	f.store.facts = []FactRecord{{ID: "f1", URL: "https://a.example/", About: "Mirror heat", Claim: "Heat drives drift.", Submitted: true, Model: "ann"}}
	if _, err := f.svc.BootstrapFromFacts(ctx, "o", ""); err != nil {
		t.Fatal(err)
	}
	compiled, err := f.store.GetConceptBySlug(ctx, "o", "mirror-heat")
	if err != nil {
		t.Fatal(err)
	}
	if c, err := f.svc.UpdateConcept(ctx, "o", compiled.ID, ConceptUpdate{TopicIDs: &[]string{"optics"}}); err != nil || c.DriverName != compiledMark {
		t.Errorf("filed under a topic, it is not bootstrap's any more: %+v, %v", c, err)
	}
	other := f.concept(ConceptInput{Title: "What heats mirrors?", Kind: KindQuestion})
	f.resolve(other.ID, ResolveRequest{ConceptID: compiled.ID})
	f.store.facts = append(f.store.facts, FactRecord{ID: "f2", URL: "https://a.example/", About: "Mirror heat", Claim: "Heat never matters.", Submitted: true, Model: "ann"})
	if _, err := f.svc.BootstrapFromFacts(ctx, "o", ""); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.store.GetConcept(ctx, "o", compiled.ID); c.Summary != compiled.Summary || len(c.FactIDs) != 1 {
		t.Errorf("further claims rewrote an accepted answer: %+v", c)
	}
}

func TestInlineTags(t *testing.T) {
	include, exclude := inlineTags("#sleep, how long is a nap in C# -#draft #лазеры? #-x #")
	if !slices.Equal(include, []string{"sleep", "лазеры"}) || !slices.Equal(exclude, []string{"draft"}) {
		t.Errorf("include %q, exclude %q", include, exclude)
	}
}

func TestAnAnswerNeverTakesTheQuestionsPlace(t *testing.T) {
	ctx := context.Background()
	f := newLedgerFixture(t)
	question, _, err := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "Cause of laser drift", Kind: KindQuestion, DriverName: "ann"})
	if err != nil {
		t.Fatal(err)
	}
	f.store.turns["th:t1"] = TurnRecord{ID: "t1", ThreadID: "th", Question: "Cause of laser drift", AnswerText: "Heat [1].", SourceURLs: []string{"https://a.example/"}, Verified: true, DriverName: "ann"}
	got := f.resolve(question.ID, ResolveRequest{ThreadID: "th", TurnID: "t1"})
	if got.Status != QuestionResolved || got.Answers[0].ConceptID == question.ID {
		t.Errorf("resolved: %+v", got)
	}
	if kept, _ := f.store.GetConcept(ctx, "o", question.ID); kept.Kind != KindQuestion {
		t.Errorf("the question became %+v", kept)
	}
	f.store.facts = []FactRecord{{ID: "f1", URL: "https://a.example/"}}
	if _, _, err := f.svc.SubmitConcept(ctx, "o", ConceptInput{Title: "Cause of laser drift", FactIDs: []string{"f1"}, DriverName: "ann"}); !errors.Is(err, ErrConflict) {
		t.Errorf("a concept in place of the agent's own question: %v", err)
	}
}
