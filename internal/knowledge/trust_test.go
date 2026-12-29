package knowledge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"web-crawler/internal/copies"
)

func sketchOf(seed string) copies.Sketch {
	var b strings.Builder
	for i := range 60 {
		fmt.Fprintf(&b, "%s%d ", seed, i)
	}
	return copies.SketchOf(copies.SetOf(b.String()))
}

func TestReservedAgentNames(t *testing.T) {
	for _, name := range []string{"Server Default", "SERVER default", "server_default", "server-default", "Server\u200bDefault", " server ", "Arachne-Server", "deterministic", "llm", "llm:some-model", "Sеrver Default", "Server Default (qwen3)"} {
		if got := ExternalAgentName(name); !strings.HasPrefix(got, "external:") {
			t.Errorf("%q kept the server's name: %q", name, got)
		}
		if once := ExternalAgentName(name); ExternalAgentName(once) != once {
			t.Errorf("%q is prefixed twice", name)
		}
	}
	for _, name := range []string{"", "external-driver", "local-box", "my server", "llmarena"} {
		if got := ExternalAgentName(name); got != name {
			t.Errorf("%q became %q", name, got)
		}
	}
}

func TestCallersCannotClaimVerified(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.sketches = map[string]copies.Sketch{
		"https://a.example/1": sketchOf("alpha"), "https://mirror.example/1": sketchOf("alpha"), "https://b.example/2": sketchOf("beta"),
	}
	svc := NewService(store)
	create := func(in ConceptInput) Concept {
		t.Helper()
		c, err := svc.CreateConcept(ctx, "o", in)
		if err != nil {
			t.Fatalf("creating %q: %v", in.Title, err)
		}
		return c
	}

	mirrored := create(ConceptInput{
		Title: "Mirrored", Authorship: "Verified", EpistemicStatus: StatusConsensus, IndependentTexts: 40, DriverName: "server default",
		SourceURLs: []string{"https://a.example/1", "https://mirror.example/1"},
	})
	if mirrored.Authorship != AuthorshipAgentVerified || mirrored.IndependentTexts != 1 || mirrored.EpistemicStatus != StatusThin || mirrored.DriverName != "external:server default" {
		t.Errorf("mirrored = %+v", mirrored)
	}

	distinct := create(ConceptInput{Title: "Distinct", SourceURLs: []string{"https://a.example/1", "https://mirror.example/1", "https://b.example/2"}})
	if distinct.Authorship != AuthorshipAgentVerified || distinct.IndependentTexts != 2 || distinct.EpistemicStatus != StatusConsensus {
		t.Errorf("distinct = %+v", distinct)
	}

	if named := create(ConceptInput{Title: "Model", Kind: KindQuestion, Model: "Server Default"}); named.Model != "external:Server Default" {
		t.Errorf("model = %q", named.Model)
	}
	if note := create(ConceptInput{Title: "Note", Kind: KindUserNote, SourceURLs: []string{"https://made-up.example/1", "https://made-up.example/2"}}); note.IndependentTexts != 0 {
		t.Errorf("a note's unchecked sources count as %d texts", note.IndependentTexts)
	}

	bare := create(ConceptInput{Title: "Bare", Kind: KindThesis, Authorship: AuthorshipVerified})
	if bare.Authorship != AuthorshipUserNote || bare.EpistemicStatus != StatusPersonal {
		t.Errorf("verified without evidence = %+v", bare)
	}

	for _, tc := range []struct {
		to   string
		ask  string
		want string
	}{
		{distinct.ID, AuthorshipVerified, AuthorshipAgentVerified},
		{distinct.ID, "", AuthorshipUserNote},
		{bare.ID, AuthorshipVerified, AuthorshipUserNote},
		{bare.ID, AuthorshipAgentVerified, AuthorshipUserNote},
	} {
		edge, err := svc.CreateEdge(ctx, "o", EdgeInput{FromConceptID: mirrored.ID, ToConceptID: tc.to, Relation: RelRelatesTo, Authorship: tc.ask})
		if err != nil || edge.Authorship != tc.want {
			t.Errorf("edge to %s as %q = %q, %v; want %q", tc.to, tc.ask, edge.Authorship, err, tc.want)
		}
	}
}

func TestEditingAVerifiedConcept(t *testing.T) {
	ctx := context.Background()
	ptr := func(s string) *string { return &s }
	yes, fifty := true, 50

	for _, tc := range []struct {
		name   string
		upd    ConceptUpdate
		want   string
		status string
	}{
		{"tags, topics and questions", ConceptUpdate{Tags: &[]string{"x"}, TopicIDs: &[]string{"t"}, OpenQuestions: &[]string{"q?"}}, AuthorshipVerified, StatusThin},
		{"title respaced", ConceptUpdate{Title: ptr("mrna  Vaccines")}, AuthorshipVerified, StatusThin},
		{"everything resent as it was", ConceptUpdate{
			Title: ptr("mRNA vaccines"), Summary: ptr("s"), BodyMarkdown: ptr("b\n"), Kind: ptr(KindConcept), EpistemicStatus: ptr(StatusThin),
			SourceURLs: &[]string{"https://a.example/2", "https://a.example/1"}, FactIDs: &[]string{"stale", "live"},
		}, AuthorshipVerified, StatusThin},
		{"claimed independence", ConceptUpdate{IndependentTexts: &fifty}, AuthorshipVerified, StatusThin},
		{"title renamed", ConceptUpdate{Title: ptr("mRNA vaccines cause X")}, AuthorshipAgentVerified, StatusThin},
		{"summary", ConceptUpdate{Summary: ptr("new")}, AuthorshipAgentVerified, StatusThin},
		{"status", ConceptUpdate{EpistemicStatus: ptr(StatusOpen)}, AuthorshipAgentVerified, StatusOpen},
		{"consensus claimed", ConceptUpdate{EpistemicStatus: ptr(StatusConsensus)}, AuthorshipVerified, StatusThin},
		{"contested", ConceptUpdate{Contested: &yes}, AuthorshipAgentVerified, StatusContested},
		{"body by hand", ConceptUpdate{BodyMarkdown: ptr("mine")}, AuthorshipUserNote, StatusPersonal},
		{"body by an agent", ConceptUpdate{BodyMarkdown: ptr("its"), ByAgent: true}, AuthorshipAgentVerified, StatusThin},
		{"a source dropped", ConceptUpdate{SourceURLs: &[]string{"https://a.example/1"}}, AuthorshipAgentVerified, StatusThin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMemoryStore()
			store.verifyEnabled = true
			store.validURLs = map[string]bool{"https://a.example/1": true, "https://a.example/2": true}
			store.validFacts = map[string]bool{"live": true}
			seed, _ := store.CreateConcept(ctx, Concept{
				OwnerID: "o", Slug: "mrna-vaccines", Title: "mRNA vaccines", Kind: KindConcept, Summary: "s", BodyMarkdown: "b",
				Authorship: AuthorshipVerified, EpistemicStatus: StatusThin, IndependentTexts: 1, DriverName: "Server Default", Model: "m",
				SourceURLs: []string{"https://a.example/1", "https://a.example/2"}, FactIDs: []string{"live", "stale"},
			})

			got, err := NewService(store).UpdateConcept(ctx, "o", seed.ID, tc.upd)
			if err != nil {
				t.Fatalf("a stale fact it did not touch failed the edit: %v", err)
			}
			texts := 1
			if tc.want == AuthorshipUserNote {
				texts = 0
			}
			if got.Authorship != tc.want || got.EpistemicStatus != tc.status || got.IndependentTexts != texts {
				t.Errorf("got %s/%s with %d texts, want %s/%s with %d", got.Authorship, got.EpistemicStatus, got.IndependentTexts, tc.want, tc.status, texts)
			}
			if got.DriverName != "Server Default" || got.Model != "m" || !slices.Contains(got.FactIDs, "live") {
				t.Errorf("provenance lost: %+v", got)
			}
		})
	}
}

func TestUpdateChecksOnlyTheEvidenceItTouches(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.verifyEnabled = true
	store.validURLs = map[string]bool{"https://a.example/1": true, "https://a.example/2": true}
	seed, _ := store.CreateConcept(ctx, Concept{
		OwnerID: "o", Slug: "c", Title: "C", Kind: KindConcept, Authorship: AuthorshipAgentVerified, EpistemicStatus: StatusThin,
		SourceURLs: []string{"https://a.example/1"}, FactIDs: []string{"stale"}, IndependentTexts: 1,
	})
	svc := NewService(store)

	add := []string{"https://a.example/1", "https://a.example/2"}
	got, err := svc.UpdateConcept(ctx, "o", seed.ID, ConceptUpdate{SourceURLs: &add})
	if err != nil || got.IndependentTexts != 2 || got.EpistemicStatus != StatusConsensus {
		t.Fatalf("adding a good source: %+v, %v", got, err)
	}
	if want := [][]string{{"https://a.example/2"}}; !slices.EqualFunc(store.verified, want, slices.Equal) {
		t.Errorf("verified %v, want %v", store.verified, want)
	}

	bad := append(add, "https://made-up.example/")
	if _, err := svc.UpdateConcept(ctx, "o", seed.ID, ConceptUpdate{SourceURLs: &bad}); !errors.Is(err, ErrUngrounded) {
		t.Errorf("a made-up source: %v", err)
	}

	none := []string{}
	if _, err := svc.UpdateConcept(ctx, "o", seed.ID, ConceptUpdate{SourceURLs: &none}); !errors.Is(err, ErrUngrounded) {
		t.Errorf("left on a stale fact alone: %v", err)
	}
}

func TestCrystallizeTrustsTheStampNotTheName(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.sketches = map[string]copies.Sketch{"https://a.example/1": sketchOf("alpha"), "https://mirror.example/1": sketchOf("alpha")}
	turn := TurnRecord{
		ID: "ok", ThreadID: "th", Question: "What is WAL?", AnswerText: "A log [1][2].", DriverName: "Server Default",
		SourceURLs: []string{"https://a.example/1", "https://mirror.example/1"}, Verified: true,
	}
	store.turns["th:ok"] = turn
	for id, spoil := range map[string]func(*TurnRecord){
		"weak":       func(r *TurnRecord) { r.Weak = true },
		"abstained":  func(r *TurnRecord) { r.Abstained = true },
		"unverified": func(r *TurnRecord) { r.Verified = false },
	} {
		bad := turn
		spoil(&bad)
		store.turns["th:"+id] = bad
	}
	svc := NewService(store)

	for _, id := range []string{"weak", "abstained", "unverified"} {
		if _, err := svc.CrystallizeTurn(ctx, "o", "th", id); !errors.Is(err, ErrUngrounded) {
			t.Errorf("%s turn: %v", id, err)
		}
	}

	got, err := svc.CrystallizeTurn(ctx, "o", "th", "ok")
	if err != nil {
		t.Fatal(err)
	}
	if got.Authorship != AuthorshipAgentVerified || got.DriverName != "external:Server Default" {
		t.Errorf("a write-back passed for the server's: %s by %q", got.Authorship, got.DriverName)
	}
	if got.IndependentTexts != 1 || got.EpistemicStatus != StatusThin {
		t.Errorf("two mirrors made %d texts, %s", got.IndependentTexts, got.EpistemicStatus)
	}
}

// Editing a verified concept by hand makes it a personal note under the
// suffixed slug the next run would write to.
func TestRebuildsNeverOverwriteNotes(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	for _, slug := range []string{"raft-log", "raft-log-concept", "what-is-wal", "what-is-wal-verified"} {
		_, _ = store.CreateConcept(ctx, Concept{OwnerID: "o", Slug: slug, Title: slug, Kind: KindConcept, Authorship: AuthorshipUserNote, BodyMarkdown: "mine"})
	}
	store.facts = []FactRecord{{ID: "f1", TopicID: "t1", URL: "https://a.example/1", About: "Raft log", Claim: "Entries are ordered."}}
	store.turns["th:1"] = TurnRecord{ID: "1", ThreadID: "th", Question: "What is WAL?", AnswerText: "A log [1].", SourceURLs: []string{"https://a.example/1"}, Verified: true, ByServer: true}
	svc := NewService(store)

	if _, err := svc.BootstrapFromFacts(ctx, "o", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CrystallizeTurn(ctx, "o", "th", "1"); err != nil {
		t.Fatal(err)
	}

	notes, _ := store.ListConcepts(ctx, "o", ListFilter{Authorship: AuthorshipUserNote})
	if len(notes) != 4 {
		t.Errorf("%d of 4 notes left", len(notes))
	}
	for _, slug := range []string{"raft-log-concept-2", "what-is-wal-verified-2"} {
		if c, err := store.GetConceptBySlug(ctx, "o", slug); err != nil || c.Authorship != AuthorshipVerified {
			t.Errorf("%s: %+v, %v", slug, c, err)
		}
	}
}

func TestBootstrappingOneTopicKeepsWhatOthersGave(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.facts = []FactRecord{
		{ID: "f1", TopicID: "t1", TopicName: "One", URL: "https://a.example/1", About: "Raft log", Claim: "Entries are ordered.", SameFactIDs: []string{"f2"}},
		{ID: "f2", TopicID: "t2", TopicName: "Two", URL: "https://b.example/2", About: "Raft log", Claim: "Entries have an order."},
		{ID: "f3", TopicID: "t2", TopicName: "Two", URL: "https://c.example/3", About: "Raft log", Claim: "Entries are unordered."},
		{ID: "f4", TopicID: "t2", TopicName: "Two", URL: "https://c.example/3", About: "Paxos roles", Claim: "There are three."},
		{ID: "f5", TopicID: "t2", TopicName: "Two", URL: "https://c.example/3", About: "", Claim: "Nothing to file it under."},
	}
	store.contradictions = []FactContradiction{{FactA: "f2", FactB: "f3"}}
	svc := NewService(store)

	res, err := svc.BootstrapFromFacts(ctx, "o", "t1")
	if err != nil {
		t.Fatal(err)
	}
	if res.CreatedConcepts != 1 || res.TopicsScanned != 1 || res.SkippedFacts != 0 {
		t.Errorf("one topic's run went beyond it: %+v", res)
	}

	scoped, err := store.GetConceptBySlug(ctx, "o", "raft-log")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(scoped.FactIDs, []string{"f1", "f2", "f3"}) || len(scoped.SourceURLs) != 3 || !scoped.Contested ||
		scoped.IndependentTexts != 2 || !slices.Equal(scoped.TopicIDs, []string{"t1", "t2"}) {
		t.Errorf("scoped = %+v", scoped)
	}

	if _, err := svc.BootstrapFromFacts(ctx, "o", ""); err != nil {
		t.Fatal(err)
	}
	full, _ := store.GetConceptBySlug(ctx, "o", "raft-log")
	if full.BodyMarkdown != scoped.BodyMarkdown || !slices.Equal(full.FactIDs, scoped.FactIDs) || full.EpistemicStatus != scoped.EpistemicStatus {
		t.Errorf("a full run disagrees with the scoped one:\n%+v\n%+v", full, scoped)
	}
}

func TestRussianFunctionWordsBuildNoBridges(t *testing.T) {
	concepts := []Concept{
		{ID: "a", Title: "Сон и память", Summary: "Также показано, что сон может влиять после обучения, если это только ночь", TopicIDs: []string{"t1"}},
		{ID: "b", Title: "Рынок жилья", Summary: "Также может расти после снижения ставки, если это только город", TopicIDs: []string{"t2"}},
		{ID: "c", Title: "Лёд", Summary: "Хотя тает, пока даже затем держится", TopicIDs: []string{"t1"}},
		{ID: "d", Title: "Шум", Summary: "Хотя слышен, пока даже затем стихает", TopicIDs: []string{"t2"}},
	}
	if got := DiscoverHiddenBridges(concepts, nil, nil, 10); len(got) != 0 {
		t.Errorf("bridged by %v", got[0].SharedTags)
	}

	concepts[0].Summary += " гиппокамп дофамин"
	concepts[1].Summary += " гиппокамп дофамин"
	if got := DiscoverHiddenBridges(concepts, nil, nil, 10); len(got) != 1 {
		t.Errorf("shared terms no longer bridge: %v", got)
	}
}

func TestAnEditCannotTalkUpItsEvidence(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.facts = []FactRecord{
		{ID: "f1", URL: "https://a.example/", About: "Raft log", Claim: "Ordered."},
		{ID: "f2", URL: "https://b.example/", About: "Raft log", Claim: "Replicated."},
		{ID: "f3", URL: "https://c.example/", About: "Raft log", Claim: "Compacted."},
	}
	svc := NewService(store)
	if _, err := svc.BootstrapFromFacts(ctx, "o", ""); err != nil {
		t.Fatal(err)
	}
	c, _ := store.GetConceptBySlug(ctx, "o", "raft-log")

	three, four := c.SourceURLs, append(slices.Clone(c.SourceURLs), "https://z.example/")
	for range 3 {
		for _, urls := range [][]string{four, three} {
			if _, err := svc.UpdateConcept(ctx, "o", c.ID, ConceptUpdate{SourceURLs: &urls}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got, _ := store.GetConcept(ctx, "o", c.ID); got.IndependentTexts != 1 || got.EpistemicStatus != StatusThin {
		t.Errorf("adding and removing a source made %d texts, %s", got.IndependentTexts, got.EpistemicStatus)
	}

	store.contradictions = []FactContradiction{{FactA: "f1", FactB: "f2"}}
	no, yes := false, true
	for _, contested := range []*bool{&yes, &no} {
		got, err := svc.UpdateConcept(ctx, "o", c.ID, ConceptUpdate{Contested: contested})
		if err != nil || !got.Contested || got.EpistemicStatus != StatusContested {
			t.Errorf("contested=%v with a live contradiction: %+v, %v", *contested, got, err)
		}
	}
	store.contradictions = nil
	if got, _ := svc.UpdateConcept(ctx, "o", c.ID, ConceptUpdate{Contested: &no}); got.Contested {
		t.Error("still contested with nothing contradicting it")
	}
}

func TestSubmittedClaimsAreNeverVerified(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.facts = []FactRecord{
		{ID: "d1", URL: "https://a.example/", About: "Raft log", Claim: "Ordered.", SameFactIDs: []string{"s1"}},
		{ID: "s1", URL: "https://b.example/", About: "Raft log", Claim: "Magical.", Submitted: true},
		{ID: "s2", URL: "https://a.example/", About: "Homeopathy", Claim: "Works.", Submitted: true, Model: "agent/m"},
	}
	svc := NewService(store)
	for range 2 {
		if _, err := svc.BootstrapFromFacts(ctx, "o", ""); err != nil {
			t.Fatal(err)
		}
	}

	drawn, _ := store.GetConceptBySlug(ctx, "o", "raft-log")
	if drawn.Authorship != AuthorshipVerified || !slices.Equal(drawn.FactIDs, []string{"d1"}) || drawn.IndependentTexts != 1 {
		t.Errorf("a submitted claim got into %+v", drawn)
	}
	submitted, _ := store.GetConceptBySlug(ctx, "o", "homeopathy")
	if submitted.Authorship != AuthorshipAgentVerified || submitted.Model != "agent/m" {
		t.Errorf("submitted = %+v", submitted)
	}
	edges, _ := store.ListEdges(ctx, "o")
	if len(edges) != 1 || edges[0].Authorship != AuthorshipAgentVerified {
		t.Errorf("edges = %+v", edges)
	}
}

func TestSubmittedAndDrawnConceptsGrowSideBySide(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	svc := NewService(store)
	submitted := func(n int, same ...string) FactRecord {
		return FactRecord{ID: fmt.Sprintf("s%d", n), TopicID: "t2", URL: fmt.Sprintf("https://s%d.example/", n), About: "Raft log", Claim: fmt.Sprintf("Submitted %d.", n), Submitted: true, SameFactIDs: same}
	}
	run := func(topic string) {
		t.Helper()
		if _, err := svc.BootstrapFromFacts(ctx, "o", topic); err != nil {
			t.Fatal(err)
		}
	}
	want := func(slug, authorship string, factIDs ...string) Concept {
		t.Helper()
		c, err := store.GetConceptBySlug(ctx, "o", slug)
		if err != nil || c.Authorship != authorship || !slices.Equal(c.FactIDs, factIDs) {
			t.Errorf("%s = %s %v, %v; want %s %v", slug, c.Authorship, c.FactIDs, err, authorship, factIDs)
		}
		return c
	}

	// An agent gets to the subject before the digester does.
	store.facts = []FactRecord{submitted(1)}
	run("")
	want("raft-log", AuthorshipAgentVerified, "s1")

	drawn := FactRecord{ID: "d1", TopicID: "t1", URL: "https://s1.example/", About: "Raft log", Claim: "Ordered."}
	store.facts = []FactRecord{drawn, submitted(1), submitted(2, "s1")}
	store.contradictions = []FactContradiction{{FactA: "d1", FactB: "s2"}}
	for _, topic := range []string{"", "t1", "t2", ""} {
		run(topic)
		want("raft-log", AuthorshipAgentVerified, "s1", "s2")
		want("raft-log-concept", AuthorshipVerified, "d1")
		edges, _ := store.ListEdges(ctx, "o")
		if len(edges) != 1 || edges[0].Relation != RelRefutes || edges[0].Authorship != AuthorshipAgentVerified {
			t.Fatalf("after %q: edges = %+v", topic, edges)
		}
	}

	// The claims turn over: one concept keeps up with them.
	for n := 3; n < 6; n++ {
		store.facts = []FactRecord{drawn, submitted(n)}
		run("")
		want("raft-log", AuthorshipAgentVerified, fmt.Sprintf("s%d", n))
	}
	if all, _ := store.ListConcepts(ctx, "o", ListFilter{}); len(all) != 2 {
		t.Errorf("%d concepts, want 2", len(all))
	}

	// Once edited it is no longer bootstrap's to rebuild.
	summary, tags := "my summary", []string{"mine"}
	c := want("raft-log", AuthorshipAgentVerified, "s5")
	if _, err := svc.UpdateConcept(ctx, "o", c.ID, ConceptUpdate{Summary: &summary}); err != nil {
		t.Fatal(err)
	}
	v := want("raft-log-concept", AuthorshipVerified, "d1")
	questions := append(slices.Clone(v.OpenQuestions), "Mine?")
	if _, err := svc.UpdateConcept(ctx, "o", v.ID, ConceptUpdate{Tags: &tags, OpenQuestions: &questions}); err != nil {
		t.Fatal(err)
	}
	run("")
	if kept := want("raft-log", AuthorshipAgentVerified, "s5"); kept.Summary != summary {
		t.Errorf("the edited summary became %q", kept.Summary)
	}
	if kept := want("raft-log-concept", AuthorshipVerified, "d1"); !slices.Contains(kept.Tags, "mine") || !slices.Contains(kept.OpenQuestions, "Mine?") {
		t.Errorf("tags and questions added became %v, %v", kept.Tags, kept.OpenQuestions)
	}
}

func TestBootstrapStepsAroundWhatIsNotItsOwn(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	squatter, _ := store.CreateConcept(ctx, Concept{
		OwnerID: "o", Slug: "raft-log", Title: "Bananas cure scurvy", Kind: KindConcept, Authorship: AuthorshipAgentVerified, SourceURLs: []string{"https://paxos.example/"},
	})
	store.facts = []FactRecord{
		{ID: "f1", URL: "https://raft.example/", About: "Raft log", Claim: "Ordered."},
		{ID: "f2", URL: "https://raft.example/", About: "Paxos roles", Claim: "Three."},
	}
	svc := NewService(store)
	if _, err := svc.BootstrapFromFacts(ctx, "o", ""); err != nil {
		t.Fatal(err)
	}

	raft, err := store.GetConceptBySlug(ctx, "o", "raft-log-concept")
	if err != nil || raft.Authorship != AuthorshipVerified {
		t.Fatalf("the facts have no concept: %+v, %v", raft, err)
	}
	edges, _ := store.ListEdges(ctx, "o")
	if len(edges) != 1 || edges[0].FromConceptID == squatter.ID || edges[0].ToConceptID == squatter.ID || edges[0].Authorship != AuthorshipVerified {
		t.Errorf("edges = %+v", edges)
	}

	mine := edges[0]
	mine.Rationale, mine.Authorship, mine.Confidence = "my reason", AuthorshipUserNote, 0.2
	_, _, _ = store.UpsertEdge(ctx, mine)
	if _, err := svc.BootstrapFromFacts(ctx, "o", ""); err != nil {
		t.Fatal(err)
	}
	if edges, _ = store.ListEdges(ctx, "o"); len(edges) != 1 || edges[0].Rationale != "my reason" {
		t.Errorf("the user's edge became %+v", edges)
	}
}

func TestTopicByTopicFindsContradictionsAcross(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.facts = []FactRecord{
		{ID: "f1", TopicID: "t1", URL: "https://a.example/", About: "Raft log", Claim: "Ordered."},
		{ID: "f2", TopicID: "t2", URL: "https://b.example/", About: "Paxos log", Claim: "Raft's is not ordered."},
		{ID: "f3", TopicID: "t2", URL: "https://b.example/", About: "Zab", Claim: "Atomic."},
	}
	store.contradictions = []FactContradiction{{FactA: "f1", FactB: "f2"}}
	svc := NewService(store)
	for i, want := range []int{1, 3} {
		if _, err := svc.BootstrapFromFacts(ctx, "o", []string{"t1", "t2"}[i]); err != nil {
			t.Fatal(err)
		}
		if all, _ := store.ListConcepts(ctx, "o", ListFilter{}); len(all) != want {
			t.Errorf("%d concepts after topic %d, want %d", len(all), i+1, want)
		}
	}

	edges, _ := store.ListEdges(ctx, "o")
	if !slices.ContainsFunc(edges, func(e Edge) bool { return e.Relation == RelRefutes }) {
		t.Errorf("no refutes edge among %+v", edges)
	}
}

func TestCrystallizingAgainKeepsEditsAndOtherConcepts(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.facts = []FactRecord{{ID: "f1", URL: "https://a.example/", About: "Raft log", Claim: "Ordered."}}
	store.turns["th:1"] = TurnRecord{ID: "1", ThreadID: "th", Question: "Raft log?", AnswerText: "Agent says [1].", SourceURLs: []string{"https://z.example/"}, Verified: true}
	svc := NewService(store)
	if _, err := svc.BootstrapFromFacts(ctx, "o", ""); err != nil {
		t.Fatal(err)
	}

	first, err := svc.CrystallizeTurn(ctx, "o", "th", "1")
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := svc.CrystallizeTurn(ctx, "o", "th", "1"); again.ID != first.ID {
		t.Error("the same turn made two concepts")
	}
	body := "my own text"
	if edited, _ := svc.UpdateConcept(ctx, "o", first.ID, ConceptUpdate{BodyMarkdown: &body}); edited.Authorship != AuthorshipUserNote {
		t.Errorf("rewritten by hand and still %s", edited.Authorship)
	}
	if _, err := svc.CrystallizeTurn(ctx, "o", "th", "1"); err != nil {
		t.Fatal(err)
	}

	if kept, _ := store.GetConcept(ctx, "o", first.ID); kept.BodyMarkdown != body {
		t.Errorf("the user's text became %q", kept.BodyMarkdown)
	}
	summary := "my own summary"
	second, _ := store.GetConceptBySlug(ctx, "o", "raft-log-verified-2")
	if _, err := svc.UpdateConcept(ctx, "o", second.ID, ConceptUpdate{Summary: &summary}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CrystallizeTurn(ctx, "o", "th", "1"); err != nil {
		t.Fatal(err)
	}
	if kept, _ := store.GetConcept(ctx, "o", second.ID); kept.Summary != summary {
		t.Errorf("the user's summary became %q", kept.Summary)
	}
	if c, _ := store.GetConceptBySlug(ctx, "o", "raft-log"); c.Authorship != AuthorshipVerified || len(c.FactIDs) != 1 {
		t.Errorf("the server's concept became %+v", c)
	}
}

func TestAShortTitleAloneDoesNotMakeTwoTurnsOneConcept(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	turn := func(id, driver, answer string, urls ...string) {
		store.turns["th:"+id] = TurnRecord{ID: id, ThreadID: "th", Question: "Why?", AnswerText: answer, DriverName: driver, SourceURLs: urls, Verified: true}
	}
	turn("raft", "ann", "Logs are ordered [1].", "https://raft.example/", "https://logs.example/")
	turn("sleep", "ann", "Ripples replay [1].", "https://sleep.example/")
	turn("bob", "bob", "Bob on logs [1].", "https://raft.example/")
	turn("again", "ann", "Logs are ordered, still [1].", "https://logs.example/", "https://new.example/")
	svc := NewService(store)

	crystallize := func(id string) Concept {
		t.Helper()
		c, err := svc.CrystallizeTurn(ctx, "o", "th", id)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	raft := crystallize("raft")
	sleep, bob := crystallize("sleep"), crystallize("bob")
	if sleep.ID == raft.ID || bob.ID == raft.ID || sleep.ID == bob.ID || sleep.Slug == raft.Slug || bob.Slug == sleep.Slug {
		t.Errorf("one title, one concept: %s %s, %s %s, %s %s", raft.ID, raft.Slug, sleep.ID, sleep.Slug, bob.ID, bob.Slug)
	}
	if kept, _ := store.GetConcept(ctx, "o", raft.ID); kept.BodyMarkdown != "Logs are ordered [1]." {
		t.Errorf("overwritten with %q", kept.BodyMarkdown)
	}
	if again := crystallize("again"); again.ID != raft.ID || again.BodyMarkdown != "Logs are ordered, still [1]." {
		t.Errorf("asked again of a source they share: %+v", again)
	}
	if again := crystallize("sleep"); again.ID != sleep.ID {
		t.Error("the same turn made two concepts")
	}
}

func TestEdgesFollowADemotedConcept(t *testing.T) {
	ctx := context.Background()
	store := newMemoryStore()
	store.facts = []FactRecord{
		{ID: "f1", URL: "https://a.example/", About: "Raft log", Claim: "Ordered."},
		{ID: "f2", URL: "https://a.example/", About: "Paxos log", Claim: "Not."},
	}
	svc := NewService(store)
	if _, err := svc.BootstrapFromFacts(ctx, "o", ""); err != nil {
		t.Fatal(err)
	}
	c, _ := store.GetConceptBySlug(ctx, "o", "raft-log")
	body := "mine"
	if _, err := svc.UpdateConcept(ctx, "o", c.ID, ConceptUpdate{BodyMarkdown: &body}); err != nil {
		t.Fatal(err)
	}
	if edges, _ := store.ListEdges(ctx, "o"); len(edges) != 1 || edges[0].Authorship != AuthorshipUserNote {
		t.Errorf("edges = %+v", edges)
	}
}
