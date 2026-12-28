package answer

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/facts"
	"web-crawler/internal/retrieval"
)

type fakeLedger struct {
	facts    []facts.LabFact
	owners   []string
	among    []string
	wanted   []string
	digested map[string]bool
}

func (f *fakeLedger) DigestedTexts(context.Context, []string) (map[string]bool, error) {
	return f.digested, nil
}

// digest marks a source's snippet as a chunk the ledger digested.
func (f *fakeLedger) digest(r retrieval.Result) {
	if f.digested == nil {
		f.digested = map[string]bool{}
	}

	f.digested[facts.DigestedKey(r.URL, facts.TextHash(r.Title+"\n\n"+r.Snippet))] = true
}

func (f *fakeLedger) PageFacts(_ context.Context, ownerID string, urls, among []string) ([]facts.LabFact, error) {
	f.owners = append(f.owners, ownerID)
	f.among = among

	var out []facts.LabFact
	for _, x := range f.facts {
		for _, u := range urls {
			if x.URL == u {
				out = append(out, x)
			}
		}
	}

	return out, nil
}

func (f *fakeLedger) WantPassages(url string, _ []string) { f.wanted = append(f.wanted, url) }

func TestAnAnswerReadsFactsWhereTheLedgerHasThem(t *testing.T) {
	search := &fakeSearch{results: []retrieval.Result{
		{URL: "https://a.dev/", Title: "A", Snippet: "Chiefs compete with the state.  Some filler about the weather here. Henn measures capacity by distance."},
		{URL: "https://b.dev/", Title: "B", Snippet: "Henn measures capacity by roads. Other text of b."},
		{URL: "https://c.dev/", Title: "C", Snippet: "A page not digested yet, read as it is."},
	}}
	ledger := &fakeLedger{facts: []facts.LabFact{
		{ID: "a2", URL: "https://a.dev/", Quote: "Henn measures capacity by distance.", About: "capacity", Agree: 1, Contested: []string{"b1"}},
		{ID: "a1", URL: "https://a.dev/", Quote: "Chiefs compete with the state.", Agree: 3, Same: []string{"x"}},
		{ID: "b1", URL: "https://b.dev/", Quote: "Henn measures capacity by roads.", Agree: 1, Contested: []string{"a2"}},
		{ID: "z", URL: "https://a.dev/", Quote: "A sentence of another passage.", Agree: 1},
	}}
	chat := &fakeChat{reply: "Chiefs compete with the state [1]."}
	ledger.digest(search.results[0])
	ledger.digest(search.results[1])

	s, _ := New(search, chat, Config{Sources: 3, MaxTokens: 100})
	s.ReadsFacts(ledger)

	labs := []string{"https://a.dev/", "https://b.dev/", "https://c.dev/", "https://x.dev/"}

	res, err := s.Answer(context.Background(), Request{Query: "how do chiefs and the state relate", OwnerID: "lein", LabURLs: labs, LabOnly: true}, Events{})
	if err != nil {
		t.Fatal(err)
	}

	if got := res.shown[0]; got != "Chiefs compete with the state.\nHenn measures capacity by distance." {
		t.Errorf("source 1 read as %q: its facts' sentences, in the page's order, the filler left out", got)
	}

	if !strings.Contains(res.shown[2], "not digested yet") || len(ledger.wanted) != 1 || ledger.wanted[0] != "https://c.dev/" {
		t.Errorf("a passage without facts is read as an excerpt and asked for: %q, %v", res.shown[2], ledger.wanted)
	}

	if !slices.Equal(ledger.owners, []string{"lein"}) {
		t.Errorf("the ledger was read as %q, want who asked", ledger.owners)
	}

	if res.Read == nil || res.Read.Facts != 3 || res.Read.Excerpts != 1 || len(ledger.among) != 4 {
		t.Errorf("read %+v, among %v", res.Read, ledger.among)
	}

	asked := chat.got.Messages[0].Content
	if !strings.Contains(asked, "Chiefs compete with the state. (stated by 3 independent texts of the labs)") ||
		!strings.Contains(asked, `Henn measures capacity by distance. (contradicted by [2]: "Henn measures capacity by roads.")`) ||
		!strings.Contains(asked, `Henn measures capacity by roads. (contradicted by [1]: "Henn measures capacity by distance.")`) {
		t.Errorf("the model was not told what the ledger knows:\n%s", asked)
	}

	block := "Sources the ledger found contradicting each other:\n" +
		`- [1] (1 text): "Henn measures capacity by distance." / [2] (1 text): "Henn measures capacity by roads."` + "\n" + disagreeRule + "\n\nQuestion:"
	if !strings.Contains(asked, block) || strings.Index(asked, block) < strings.LastIndex(asked, "(contradicted by") {
		t.Errorf("the disagreements were not listed last before the question:\n%s", asked)
	}

	if strings.Contains(strings.Join(res.shown, "\n"), "stated by") {
		t.Error("the notes went into the text claims are checked against")
	}

	c := &checker{replies: map[string]string{"Chiefs compete with the state.": `{"verdict": "supported", "quote": "Chiefs compete with the state."}`}}
	s.Verifies(c, VerifyConfig{MaxClaims: 5, MaxTokens: 100, Timeout: time.Minute})

	v, err := s.Verify(context.Background(), res, VerifyEvents{})
	if err != nil {
		t.Fatal(err)
	}

	if len(v.Claims) != 1 || v.Claims[0].Verdict != Supported || v.Claims[0].Agree != 3 {
		t.Errorf("claims %+v: a supported claim carries how many pages state it", v.Claims)
	}

	if len(v.Conflicts) != 1 || v.Conflicts[0].A != 1 || v.Conflicts[0].B != 2 || v.Conflicts[0].QuoteB != "Henn measures capacity by roads." {
		t.Errorf("conflicts %+v: one the ledger knows is shown without asking", v.Conflicts)
	}
}

func TestWithoutTheLedgerAnswersReadExcerptsAsBefore(t *testing.T) {
	search := &fakeSearch{results: []retrieval.Result{{URL: "https://a.dev/", Title: "A", Snippet: "Chiefs compete with the state. Filler."}}}
	chat := &fakeChat{reply: "Yes [1]."}
	s, _ := New(search, chat, Config{Sources: 2, MaxTokens: 100})

	res, err := s.Answer(context.Background(), Request{Query: "chiefs"}, Events{})
	if err != nil || res.Read != nil || res.prompted != nil || !strings.Contains(res.shown[0], "Filler") {
		t.Errorf("%+v, %v", res, err)
	}
}

func TestTheCallersNoteGoesBeforeTheQuestion(t *testing.T) {
	search := &fakeSearch{results: []retrieval.Result{{URL: "https://a.dev/", Title: "A", Snippet: "Chiefs compete with the state."}}}
	chat := &fakeChat{reply: "Yes [1]."}
	s, _ := New(search, chat, Config{Sources: 2, MaxTokens: 100})

	_, _ = s.Answer(context.Background(), Request{Query: "chiefs?", Note: "The labs hold little on \"Training\"."}, Events{})

	if asked := chat.got.Messages[0].Content; !strings.HasSuffix(asked, "Note: The labs hold little on \"Training\".\n\nQuestion: chiefs?") {
		t.Errorf("asked:\n%s", asked)
	}
}

func TestAPassageIsReadAsFactsOnlyWhenItsOwnChunkWasDigested(t *testing.T) {
	search := &fakeSearch{results: []retrieval.Result{
		{URL: "https://a.dev/", Title: "A", Snippet: "Chiefs compete with the state. The next chunk goes on from here."},
		{URL: "https://shared.dev/", Title: "S", Snippet: "A page of the shared base alone."},
	}}
	// A fact of the chunk before quotes the sentence the two chunks share.
	ledger := &fakeLedger{facts: []facts.LabFact{{ID: "a1", URL: "https://a.dev/", Quote: "Chiefs compete with the state.", Agree: 1}}}
	chat := &fakeChat{reply: "Yes [1]."}
	s, _ := New(search, chat, Config{Sources: 2, MaxTokens: 100})
	s.ReadsFacts(ledger)

	res, err := s.Answer(context.Background(), Request{Query: "chiefs", LabURLs: []string{"https://a.dev/"}}, Events{})
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(res.shown[0], "The next chunk goes on") || res.Read.Facts != 0 {
		t.Errorf("an undigested chunk read as a neighbour's fact: %q, %+v", res.shown[0], res.Read)
	}

	if len(ledger.wanted) != 1 || ledger.wanted[0] != "https://a.dev/" {
		t.Errorf("wanted %v: the lab page's chunk is asked for, the shared page never", ledger.wanted)
	}
}

func TestAClaimsAgreementComesFromTheFactItsQuoteMatches(t *testing.T) {
	read := []readFact{
		{n: 1, LabFact: facts.LabFact{Quote: "Мост открыли в 2016 году после долгой стройки.", Agree: 4}},
		{n: 1, LabFact: facts.LabFact{Quote: "Население выросло на 5% в 2016 году.", Agree: 1}},
	}
	claim := func(quote string) Claim { return Claim{Cites: []int{1}, Verdict: Supported, Quote: quote} }

	if got := agreement(claim("в 2016 году"), read); got != 0 {
		t.Errorf("a quote too short to tell facts apart took a count: %d", got)
	}

	if got := agreement(claim("Население выросло на 5% в 2016 году"), read); got != 1 {
		t.Errorf("agreement %d, want the matching fact's 1", got)
	}

	if got := agreement(claim("Мост открыли в 2016 году после долгой стройки."), read); got != 4 {
		t.Errorf("agreement %d, want 4", got)
	}
}

func TestAQuestionCanReadPassagesWhereTheLedgerHasFacts(t *testing.T) {
	search := &fakeSearch{results: []retrieval.Result{{URL: "https://a.dev/", Title: "A", Snippet: "Chiefs compete with the state. Filler that facts leave out."}}}
	ledger := &fakeLedger{facts: []facts.LabFact{{ID: "a1", URL: "https://a.dev/", Quote: "Chiefs compete with the state.", Agree: 1}}}
	ledger.digest(search.results[0])
	chat := &fakeChat{reply: "Yes [1]."}
	s, _ := New(search, chat, Config{Sources: 2, MaxTokens: 100})
	s.ReadsFacts(ledger)

	zero := 0.0
	res, _ := s.Answer(context.Background(), Request{Query: "chiefs", LabURLs: []string{"https://a.dev/"}, Passages: true, SourceRunes: 20, Temperature: &zero}, Events{})

	if res.Read != nil || !strings.HasPrefix(res.shown[0], "Chiefs compete") || len([]rune(res.shown[0])) > 40 {
		t.Errorf("passages asked for: read %+v, shown %q", res.Read, res.shown[0])
	}

	if chat.got.Temperature == nil || *chat.got.Temperature != 0 {
		t.Errorf("temperature %v", chat.got.Temperature)
	}
}

type fakeDates map[string]time.Time

func (f fakeDates) Published(context.Context, []string) (map[string]time.Time, error) { return f, nil }

func TestTheModelIsToldWhenEachSourceWasPublished(t *testing.T) {
	search := &fakeSearch{results: []retrieval.Result{
		{URL: "https://old.dev/", Title: "Old", Snippet: "Zig has no package manager."},
		{URL: "https://new.dev/", Title: "New", Snippet: "Zig ships a package manager."},
	}}
	chat := &fakeChat{reply: "It does now [2]."}
	s, _ := New(search, chat, Config{Sources: 2, MaxTokens: 100})
	s.ShowsDates(fakeDates{"https://old.dev/": time.Date(2021, 3, 1, 0, 0, 0, 0, time.UTC)})

	res, err := s.Answer(context.Background(), Request{Query: "does zig have a package manager"}, Events{})
	if err != nil {
		t.Fatal(err)
	}

	asked := chat.got.Messages[0].Content
	if !strings.Contains(asked, "https://old.dev/\nPublished: 2021-03-01\n") || strings.Count(asked, "Published:") != 1 {
		t.Errorf("asked:\n%s", asked)
	}

	if res.Sources[0].Published == nil || res.Sources[1].Published != nil {
		t.Errorf("sources %+v", res.Sources)
	}

	_, _ = s.Answer(context.Background(), Request{Query: "does zig have a package manager", NoDates: true}, Events{})
	if strings.Contains(chat.got.Messages[0].Content, "Published:") {
		t.Error("dates shown when a question asks for none")
	}
}

func TestASourceRepeatingAnotherWordForWordIsNotASecondVoice(t *testing.T) {
	quote := "The town was founded in 1702 by the voivode Ivan Melentiev at the salt springs."
	read := []readFact{
		{n: 1, LabFact: facts.LabFact{ID: "a", Quote: quote, Agree: 1, Same: []string{"b", "c"}}},
		{n: 2, LabFact: facts.LabFact{ID: "b", Quote: quote, Agree: 1, Same: []string{"a"}}},
		{n: 3, LabFact: facts.LabFact{ID: "c", Quote: "Melentiev founded it, as the guide says.", Agree: 1, Same: []string{"a"}}},
	}

	got := annotate(quote, 1, read)
	if !strings.Contains(got, "also stated in [3]") || !strings.Contains(got, "the same words as [2]: one text, not two sources") || strings.Contains(got, "also stated in [2]") {
		t.Errorf("annotated %q", got)
	}
}

func TestADetailNoFactHoldsIsReadBesideTheFacts(t *testing.T) {
	passage := "Brackwater is a durable job queue written in Go. Workers pull jobs over a small protocol. " +
		"Failed jobs are retried with exponential backoff, up to 25 attempts by default. The admin interface lists queues."
	search := &fakeSearch{results: []retrieval.Result{{URL: "https://a.dev/", Title: "A", Snippet: passage}}}
	ledger := &fakeLedger{facts: []facts.LabFact{
		{ID: "a1", URL: "https://a.dev/", Quote: "Brackwater is a durable job queue written in Go.", Agree: 1},
		{ID: "a2", URL: "https://a.dev/", Quote: "The admin interface lists queues.", Agree: 1},
	}}
	ledger.digest(search.results[0])
	chat := &fakeChat{reply: "Up to 25 [1]."}
	s, _ := New(search, chat, Config{Sources: 2, MaxTokens: 100})
	s.ReadsFacts(ledger)

	ask := func(factsOnly bool) Result {
		res, err := s.Answer(context.Background(), Request{Query: "How many times does Brackwater retry a failed job by default?",
			LabURLs: []string{"https://a.dev/"}, FactsOnly: factsOnly}, Events{})
		if err != nil {
			t.Fatal(err)
		}

		return res
	}

	res := ask(false)
	want := "Brackwater is a durable job queue written in Go.\nFailed jobs are retried with exponential backoff, up to 25 attempts by default.\nThe admin interface lists queues."
	if res.shown[0] != want || res.Read.Facts != 2 || res.Read.Selected != 1 {
		t.Errorf("shown %q, read %+v", res.shown[0], res.Read)
	}

	if strings.Contains(chat.got.Messages[0].Content, "attempts by default. (") {
		t.Error("a selected sentence was annotated as if the ledger knew it")
	}

	if res := ask(true); strings.Contains(res.shown[0], "25 attempts") || res.Read.Selected != 0 {
		t.Errorf("facts only: %q, %+v", res.shown[0], res.Read)
	}
}

func TestOnlySentencesHoldingEnoughOfTheQuestionAreSelected(t *testing.T) {
	passage := "Chiefs compete with the state. The weather was fine that year. The state taxes the chiefs' villages heavily. Chiefs dislike roads."
	asked := terms("how do chiefs and the state relate")

	got := selected(passage, []string{"Chiefs compete with the state."}, asked)
	if len(got) != 1 || got[0] != "The state taxes the chiefs' villages heavily." {
		t.Errorf("selected %q", got)
	}

	if got := selected(passage, nil, nil); got != nil {
		t.Errorf("nothing asked, %q selected", got)
	}
}

func TestAQuestionInAnotherScriptStillReadsWhatTheFactsLeaveOut(t *testing.T) {
	english := "Brackwater is a durable job queue written in Go. Workers pull jobs over a small protocol. " +
		"Failed jobs are retried with exponential backoff, up to 25 attempts by default. The admin interface lists queues."
	russian := "Brackwater — надёжная очередь задач, написанная на Go. Обработчики забирают задачи по простому протоколу. " +
		"Неудачные задачи повторяются с растущей паузой, до 25 попыток по умолчанию. Панель управления показывает очереди."

	for _, c := range []struct{ name, passage, fact, query, answer, other string }{
		{"a Russian question on an English page", english, "Brackwater is a durable job queue written in Go.",
			"Сколько раз повторяется неудачная задача?", "up to 25 attempts", "Workers pull jobs"},
		{"an English question on a Russian page", russian, "Brackwater — надёжная очередь задач, написанная на Go.",
			"How many times is a failed job retried?", "до 25 попыток", "Обработчики забирают"},
		// The name is in a sentence that says nothing of retries.
		{"a question naming what the page names", english, "The admin interface lists queues.",
			"Сколько попыток делает Brackwater?", "up to 25 attempts", "written in Go"},
		{"a Russian question whose terms are all Latin", english, "The admin interface lists queues.",
			"Какой backoff у Brackwater?", "up to 25 attempts", "written in Go"},
	} {
		search := &fakeSearch{results: []retrieval.Result{{URL: "https://a.dev/", Title: "A", Snippet: c.passage}}}
		ledger := &fakeLedger{facts: []facts.LabFact{{ID: "a1", URL: "https://a.dev/", Quote: c.fact, Agree: 1}}}
		ledger.digest(search.results[0])
		s, _ := New(search, &fakeChat{reply: "25 [1]."}, Config{Sources: 1, MaxTokens: 100})
		s.ReadsFacts(ledger)

		res, err := s.Answer(context.Background(), Request{Query: c.query, LabURLs: []string{"https://a.dev/"}}, Events{})
		if err != nil {
			t.Fatal(err)
		}

		if shown := res.shown[0]; !strings.Contains(shown, c.answer) || !strings.Contains(shown, c.other) || !strings.Contains(shown, c.fact) || res.Read.Facts != 1 {
			t.Errorf("%s: read %q, %+v", c.name, shown, res.Read)
		}
	}
}

func TestSentencesAcrossScriptsAreBoundedAndLedByNames(t *testing.T) {
	var passage []string
	for i := range 3 * selectedAcrossScripts {
		passage = append(passage, "Filler sentence number "+strings.Repeat("x", i+1)+" about the weather.")
	}
	passage = append(passage, "Raft elects a leader by majority vote.")

	got := selectedAcross(strings.Join(passage, " "), nil, terms("Как Raft выбирает лидера"))
	if len(got) != selectedAcrossScripts || got[0] != "Raft elects a leader by majority vote." {
		t.Errorf("selected %d, first %q", len(got), got[0])
	}
}

func TestARussianQuestionNamingLatinTermsReadsARussianPageByItsWords(t *testing.T) {
	passage := "Raft выбирает лидера большинством голосов. Погода была хорошей весь год. Подпишитесь на рассылку. Все права защищены."
	search := &fakeSearch{results: []retrieval.Result{{URL: "https://a.dev/", Title: "A", Snippet: passage}}}
	ledger := &fakeLedger{facts: []facts.LabFact{{ID: "a1", URL: "https://a.dev/", Quote: "Погода была хорошей весь год.", Agree: 1}}}
	ledger.digest(search.results[0])
	s, _ := New(search, &fakeChat{reply: "Лидера [1]."}, Config{Sources: 1, MaxTokens: 100})
	s.ReadsFacts(ledger)

	res, err := s.Answer(context.Background(), Request{Query: "Зачем Raft?", LabURLs: []string{"https://a.dev/"}}, Events{})
	if err != nil {
		t.Fatal(err)
	}

	if res.Read.Selected != 1 || !strings.Contains(res.shown[0], "Raft выбирает лидера") || strings.Contains(res.shown[0], "рассылку") {
		t.Errorf("read %q, %+v", res.shown[0], res.Read)
	}
}
