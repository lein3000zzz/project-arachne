package harness

import (
	"context"
	"strings"
	"testing"
	"web-crawler/internal/retrieval"
)

func TestClaimsMustAgreeWithTheirQuoteInPolarity(t *testing.T) {
	const page = "https://p.example/"
	for _, tc := range []struct {
		name, text, quote, claim string
		ok                       bool
	}{
		{"same", "Aspirin reduces cardiac mortality.", "", "Aspirin reduces cardiac mortality.", true},
		{"claim negated", "Aspirin reduces cardiac mortality.", "", "Aspirin does not reduce cardiac mortality.", false},
		{"quote negated", "Aspirin does not reduce cardiac mortality.", "", "Aspirin reduces cardiac mortality.", false},
		{"both negated", "Aspirin does not reduce cardiac mortality.", "", "Aspirin doesn’t reduce cardiac mortality.", true},
		{"no evidence", "There is no evidence that aspirin reduces cardiac mortality.", "", "Aspirin reduces cardiac mortality.", false},
		{"never", "Aspirin never reduces cardiac mortality.", "", "Aspirin reduces cardiac mortality.", false},
		{"cannot", "Aspirin cannot reduce cardiac mortality.", "", "Aspirin can reduce cardiac mortality.", false},
		{"without", "Quantization cut latency without accuracy loss.", "", "Quantization cut latency with accuracy loss.", false},
		{"ru claim negated", "Аспирин снижает сердечную смертность.", "", "Аспирин не снижает сердечную смертность.", false},
		{"ru quote negated", "Аспирин никогда не снижает сердечную смертность.", "", "Аспирин снижает сердечную смертность.", false},
		{"ru without", "Модель обучается без размеченных данных.", "", "Модель обучается на размеченных данных.", false},
		{"ru same", "Аспирин не снижает сердечную смертность.", "", "Аспирин не снижает сердечную смертность.", true},

		{"a not about something else", "Aspirin reduces cardiac mortality. It does not affect stroke incidence.", "", "Aspirin reduces cardiac mortality.", true},
		{"hidden behind a not elsewhere", "Aspirin reduces cardiac mortality. It does not affect stroke incidence.", "", "Aspirin does not reduce cardiac mortality.", false},
		{"both clauses", "Aspirin reduces cardiac mortality but does not affect stroke incidence.", "", "Aspirin reduces cardiac mortality and does not affect stroke incidence.", true},
		{"clauses swapped", "Aspirin reduces cardiac mortality but does not affect stroke incidence.", "", "Aspirin does not reduce cardiac mortality but affects stroke incidence.", false},

		{"negation cut from the quote", "In adults aspirin does not reduce cardiac mortality at all.", "reduce cardiac mortality at all", "Aspirin does reduce cardiac mortality at all.", false},
		{"negated claim on such a quote", "In adults aspirin does not reduce cardiac mortality at all.", "reduce cardiac mortality at all", "Does not reduce cardiac mortality at all.", false},
		{"short names, denied of the other", "TCP guarantees packet ordering. UDP does not guarantee packet ordering.", "", "UDP guarantees packet ordering.", false},
		{"short names, asserted of the other", "TCP guarantees packet ordering. UDP does not guarantee packet ordering.", "", "TCP does not guarantee packet ordering.", false},
		{"short names, as it is", "TCP guarantees packet ordering. UDP does not guarantee packet ordering.", "", "UDP does not guarantee packet ordering.", true},
		{"ru short names", "ГОСТ допускает замену. ТУ не допускает замену материала.", "", "ТУ допускает замену.", false},
		{"question answered no", "Does aspirin reduce cardiac mortality? No.", "", "Aspirin reduces cardiac mortality.", false},
		{"denied right after", "Aspirin reduces cardiac mortality. This is not true.", "", "Aspirin reduces cardiac mortality.", false},
		{"across and", "Aspirin reduces cardiac mortality and does not affect stroke incidence.", "", "Aspirin does not reduce cardiac mortality and affects stroke incidence.", false},
		{"half across and", "Aspirin reduces cardiac mortality and does not affect stroke incidence.", "", "Aspirin does not reduce cardiac mortality.", false},
		{"true half across and", "Aspirin reduces cardiac mortality and does not affect stroke incidence.", "", "Aspirin reduces cardiac mortality.", true},
		{"other true half", "Aspirin reduces cardiac mortality and does not affect stroke incidence.", "", "Aspirin does not affect stroke incidence.", true},
		{"dashes", "Aspirin reduces pain—not cardiac mortality—in adults.", "", "Aspirin reduces cardiac mortality in adults.", false},
		{"list under a denial", "Aspirin does not reduce salt, sugar, and total serum cholesterol levels.", "", "Aspirin does not reduce total serum cholesterol levels.", true},
		{"list under a denial, asserted", "Aspirin does not reduce salt, sugar, and total serum cholesterol levels.", "", "Aspirin reduces sugar.", false},
		{"without, cut off", "Quantization cut latency without accuracy loss.", "", "Quantization cut latency.", true},

		{"ru not proven", "Не доказано, что аспирин снижает сердечную смертность.", "", "Аспирин снижает сердечную смертность.", false},
		{"ru not proven, cut", "Не доказано, что аспирин снижает сердечную смертность.", "аспирин снижает сердечную смертность", "Аспирин снижает сердечную смертность.", false},
		{"ru no evidence, cut", "Нет доказательств, что аспирин снижает сердечную смертность.", "аспирин снижает сердечную смертность", "Аспирин снижает сердечную смертность.", false},
		{"no trial, cut", "No randomized trial has ever shown that aspirin reduces cardiac mortality.", "aspirin reduces cardiac mortality", "Aspirin reduces cardiac mortality.", false},
		{"no evidence, cut", "There is no convincing evidence from trials that aspirin reduces cardiac mortality.", "aspirin reduces cardiac mortality", "Aspirin reduces cardiac mortality.", false},
		{"denied after, cut", "The claim that aspirin reduces cardiac mortality is not supported by any trial.", "aspirin reduces cardiac mortality", "Aspirin reduces cardiac mortality.", false},
		{"ru denied after", "Утверждение, что аспирин снижает сердечную смертность, не подтвердилось.", "", "Аспирин снижает сердечную смертность.", false},
		{"ru denied after, cut", "Утверждение, что аспирин снижает сердечную смертность, не подтвердилось.", "аспирин снижает сердечную смертность", "Аспирин снижает сердечную смертность.", false},
		{"shown, and not something else", "Trials show that aspirin reduces cardiac mortality, not stroke incidence.", "aspirin reduces cardiac mortality", "Aspirin reduces cardiac mortality.", true},

		{"ru nevertheless", "Тем не менее аспирин снижает сердечную смертность.", "", "Аспирин снижает сердечную смертность.", true},
		{"ru nevertheless, cut", "Тем не менее аспирин снижает сердечную смертность.", "аспирин снижает сердечную смертность", "Аспирин снижает сердечную смертность.", true},
		{"ru nevertheless, claim negated", "Тем не менее аспирин снижает сердечную смертность.", "", "Аспирин не снижает сердечную смертность.", false},
		{"not only", "Aspirin not only reduces cardiac mortality but also lowers stroke risk.", "", "Aspirin reduces cardiac mortality and lowers stroke risk.", true},
		{"not only, claim negated", "Aspirin not only reduces cardiac mortality but also lowers stroke risk.", "", "Aspirin does not reduce cardiac mortality.", false},
		{"ru not only", "Аспирин не только снижает сердечную смертность, но и уменьшает риск инсульта.", "", "Аспирин снижает сердечную смертность.", true},
		{"in a side clause", "Raft, which does not require special hardware, elects a leader by majority vote.", "", "Raft elects a leader by majority vote.", true},
		{"an upper bound", "Each request may contain no more than 100 documents.", "", "Each request may contain at most 100 documents.", true},
		{"beyond the bound", "Each request may contain no more than 100 documents.", "", "Each request may contain more than 100 documents.", false},
		{"ru an upper bound", "Каждый запрос содержит не более 100 документов.", "", "Каждый запрос содержит максимум 100 документов.", true},
		{"ru beyond the bound", "Каждый запрос содержит не более 100 документов.", "", "Каждый запрос содержит более 100 документов.", false},
		{"no doubt, cut", "There is no doubt that aspirin reduces cardiac mortality.", "aspirin reduces cardiac mortality", "Aspirin reduces cardiac mortality.", true},
		{"subject named in the denial", "Redis is not a relational database. It stores data in memory as key-value pairs.", "", "Redis stores data in memory as key-value pairs.", true},
		{"subject of the denial, denied", "Redis is not a relational database. It stores data in memory as key-value pairs.", "", "Redis is a relational database.", false},
		{"although not", "Although the vaccine did not prevent infection, it reduced hospitalization by 90 percent.", "", "The vaccine reduced hospitalization by 90 percent.", true},
		{"ru not this but that", "Компания не раскрыла сумму сделки, но сообщила, что выручка выросла на 12 процентов.", "", "Компания сообщила, что выручка выросла на 12 процентов.", true},
		{"no this and that", "The library has no external dependencies and supports Linux, macOS and Windows.", "", "The library supports Linux, macOS and Windows.", true},
		{"but not that", "Penicillin is effective against bacteria but not against viruses.", "", "Penicillin is not effective against viruses.", true},
		{"but not that, asserted", "Penicillin is effective against bacteria but not against viruses.", "", "Penicillin is effective against viruses.", false},
		{"but not that, the other denied", "Penicillin is effective against bacteria but not against viruses.", "", "Penicillin is not effective against bacteria.", false},
		{"ru but not that", "Функция доступна в Chrome, но не в Safari.", "", "Функция не доступна в Safari.", true},
		{"wrapped", "In this trial aspirin did not\nreduce cardiac mortality in older adults.", "", "Aspirin did not reduce cardiac mortality in older adults.", true},
		{"wrapped, cut", "In this trial aspirin did not\nreduce cardiac mortality in older adults.", "reduce cardiac mortality in older adults", "Aspirin does reduce cardiac mortality in older adults.", false},
		{"ru wrapped, cut", "В этом опыте препарат не\nснижал сердечную смертность у пожилых.", "снижал сердечную смертность у пожилых", "Препарат снижал сердечную смертность у пожилых.", false},
		{"must not exceed", "The payload must not exceed 256 KB.", "", "The payload must be at most 256 KB.", true},
		{"exceeds all the same", "The payload must not exceed 256 KB.", "", "The payload may exceed 256 KB.", false},
		{"cannot be longer", "A name cannot be longer than 63 characters.", "", "A name can be at most 63 characters.", true},
		{"ru does not exceed", "Срок рассмотрения заявки не превышает 30 дней.", "", "Срок рассмотрения заявки составляет не более 30 дней.", true},
		{"failed to", "The drug failed to reduce mortality in the trial.", "", "The drug reduced mortality in the trial.", false},
		{"failed to, as did not", "The drug failed to reduce mortality in the trial.", "", "The drug did not reduce mortality in the trial.", true},
		{"failed to, cut", "The drug failed to reduce mortality in the trial.", "reduce mortality in the trial", "The drug did reduce mortality in the trial.", false},
		{"little evidence", "The authors found little evidence that the drug reduces mortality.", "", "The drug reduces mortality.", false},
		{"denied that", "The senator denied that he accepted bribes from the company.", "", "The senator accepted bribes from the company.", false},
		{"ru refuted", "Министр опроверг, что компания получила субсидию.", "", "Компания получила субсидию.", false},
		{"ru refused", "Правительство отказалось повышать налоги.", "", "Правительство решило повышать налоги.", false},
		{"negation in another sentence before", "It was not cheap. Aspirin reduces cardiac mortality.", "Aspirin reduces cardiac mortality", "Aspirin reduces cardiac mortality.", true},
	} {
		store := newMemWritebackStore()
		store.chunks[page] = []IndexedChunk{{Text: tc.text}}
		quote := tc.quote
		if quote == "" {
			quote = tc.text
		}
		res, err := NewGate(store, store, store, store).SubmitClaims(context.Background(), "u", ClaimSubmission{Claims: []ClaimInput{{URL: page, Claim: tc.claim, Quote: quote}}})
		if err != nil || res.Decisions[0].Accepted != tc.ok || !tc.ok && !strings.Contains(res.Decisions[0].Reason, "polarity") {
			t.Errorf("%s: %+v, %v; want accepted %v", tc.name, res.Decisions[0], err, tc.ok)
		}
	}
}

type countingStore struct {
	*memWritebackStore
	texts int
}

func (c countingStore) IndependentTexts(context.Context, []string) (int, error) { return c.texts, nil }

func TestWriteBacksCannotSignAsTheServer(t *testing.T) {
	mem := newMemWritebackStore()
	mem.accessible["u"] = map[string]bool{"https://a.example/": true, "https://m.example/": true}
	mem.ownedTarget["th"] = "u"
	mem.chunks["https://a.example/"] = []IndexedChunk{{Text: "Entries are strictly ordered."}}
	store := countingStore{mem, 1}
	gate := NewGate(store, store, store, store)

	for _, name := range []string{"Server Default", "SERVER", "arachne-server", "deterministic"} {
		res, err := gate.SubmitSynthesis(context.Background(), "u", SynthesisSubmission{
			Kind: SynthesisKindThreadTurn, TargetID: "th", Body: "Ordered [1][2].", AgentName: name, Model: name,
			CitedURLs: []string{"https://a.example/", "https://m.example/"},
		})
		if err != nil || !res.Accepted || res.Stamp.IndependentTexts != 1 {
			t.Fatalf("%s: %+v, %v", name, res, err)
		}
		got := mem.syntheses[len(mem.syntheses)-1]
		if want := "external:" + name; got.DriverName != want || res.Stamp.DriverName != want || !strings.HasPrefix(got.UpdatedBy, want) {
			t.Errorf("%s signed as driver %q, stamp %q, by %q", name, got.DriverName, res.Stamp.DriverName, got.UpdatedBy)
		}

		if _, err := gate.SubmitClaims(context.Background(), "u", ClaimSubmission{Model: name, Claims: []ClaimInput{{URL: "https://a.example/", Claim: "Entries are strictly ordered.", Quote: "Entries are strictly ordered"}}}); err != nil {
			t.Fatal(err)
		}
		if got := mem.written[len(mem.written)-1].Model; got != "external:"+name {
			t.Errorf("claim signed %q", got)
		}
	}
}

func TestSourceListsAreLeftToTheStore(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"numbered", "A [1].\n\n## Sources\n\n1. [X](https://x.example/)\n2. https://y.example/\n", "A [1]."},
		{"bracketed, wrapped", "A [1].\n\n**References**\n[1] Smith, A very\nlong title\n\n[2] https://y.example/", "A [1]."},
		{"bare title", "A [1].\n\nSources:\n- https://x.example/", "A [1]."},
		{"russian", "А [1].\n\n### Источники\n1. https://x.example/", "А [1]."},
		{"grouped", "A [1].\n\n## References\n### Papers\n1. X\n\n### Web\n2. Y\n\n## Next\n\nB [2].", "A [1].\n\n\n\n## Next\n\nB [2]."},
		{"text after the list", "A [1].\n\n## Sources\n1. X\n\nTo do:\n- check", "A [1].\n\n\nTo do:\n- check"},
		{"prose under the title", "## Sources\n\nTwo archives were used [1].", "## Sources\n\nTwo archives were used [1]."},
		{"the word in prose", "Sources\nvary [1].\n\n- one\n- two", "Sources\nvary [1].\n\n- one\n- two"},
		{"a table", "A [1].\n\n## Sources\n\n| # | Source |\n|---|---|\n| 1 | Smith |", "A [1]."},
		{"a section inside", "# Sources\n\n1. https://a/\n\n## Discussion\n\nProse [1].", "## Discussion\n\nProse [1]."},
		{"in code", "A [1].\n\n```\n## Sources\n1. X\n```", "A [1].\n\n```\n## Sources\n1. X\n```"},
	} {
		if got := stripSourceLists(tc.body); got != tc.want {
			t.Errorf("%s:\n%q\nwant\n%q", tc.name, got, tc.want)
		}
	}

	for name, body := range map[string]string{
		"cited statements":     "Methane has two sides [1].\n\nSources:\n- Livestock emits 32% [1].\n- Landfills emit 11% [2].\n\nSinks:\n- Soil uptake removes 5% [3].",
		"a section of culture": "А [1].\n\n## Литература\n\n- Пушкин заложил основы современного языка [1].\n- Толстой написал «Войну и мир» [2].",
		"references in C++":    "## References\n\n1. A reference must be initialised [1].",
		"some items cited":     "Methane [1].\n\n## Sources\n\n1. Livestock emits 32 percent.\n2. Landfills emit 11 percent [1].\n3. Rice paddies emit 8 percent [2].",
		"how to link":          "Intro [1].\n\n## Links\n\nWrite a link as https://a.example/ or with a label.\nLabels must be unique [1].",
		"a table of shares":    "Methane [1].\n\n## Sources\n\n| Source | Share |\n|---|---|\n| Livestock | 32% |",
		"code under the title": "Intro [1].\n\n## Links\n\n```\n<a href=x>\n```",
		"prose, then cited":    "## Sources\n\nTwo archives were used [1].\n\n- The first covers 1990 to 2000 [1].",
	} {
		if got := stripSourceLists(body); got != body {
			t.Errorf("%s became\n%s", name, got)
		}
	}

	a, b := "https://a.example/", "https://b.example/"
	steps := "1. Open " + a + " and log in\n2. Go to " + a + " settings\n3. Import from " + b + "\n"
	if got, want := renumberLists(steps, []string{a, a, b}, map[int]int{1: 1, 2: 1, 3: 2}), "1. Open "+a+" and log in\n1. Go to "+a+" settings\n2. Import from "+b+"\n"; got != want {
		t.Errorf("steps became\n%s", got)
	}

	store := newMemWritebackStore()
	store.accessible["u"] = map[string]bool{"https://a.example/": true, "https://b.example/": true}
	store.ownedTarget["th"] = "u"
	for _, title := range []string{
		"## Sources", "## Citations", "Sources\n-------", "__Sources__", "## 5. References", "## Sources used", "## Sources and references",
		"## Источники и литература", "## Использованные источники", "> **Sources**", "## What I read",
	} {
		_, err := NewGate(store, store, store, store).SubmitSynthesis(context.Background(), "u", SynthesisSubmission{
			Kind: SynthesisKindThreadTurn, TargetID: "th", CitedURLs: []string{"https://a.example/", "https://a.example/", "https://b.example/"},
			Body: "One [1], again [2], two [3].\n\n" + title + "\n\n1. https://a.example/\n\n   The original.\n\n2. https://a.example/\n3. https://b.example/",
		})
		if err != nil {
			t.Fatal(err)
		}
		got := store.syntheses[len(store.syntheses)-1].Body
		if !strings.HasPrefix(got, "One [1], again [1], two [2].") || strings.Contains(got, "3. ") || strings.Contains(got, "2. https://a.example/") {
			t.Errorf("under %q the list drifted:\n%s", title, got)
		}
	}

	res, err := NewGate(store, store, store, store).SubmitSynthesis(context.Background(), "u", SynthesisSubmission{
		Kind: SynthesisKindThreadTurn, TargetID: "th", Body: "Nothing cited.\n\n## Sources\n[1] https://a.example/", CitedURLs: []string{"https://a.example/"},
	})
	if err != nil || res.Accepted {
		t.Errorf("a list of sources passed for citations: %+v, %v", res, err)
	}
}

func TestWeakMatchOnBothScales(t *testing.T) {
	fused := func(ranks ...int) float64 {
		var s float64
		for _, r := range ranks {
			s += 1 / float64(60+r)
		}
		return s
	}
	hit := func(score float64, rerank ...float64) retrieval.Result {
		r := retrieval.Result{URL: "https://a.example/", Title: "Ordering", Snippet: "Entries are ordered by the leader.", Score: score, Dense: &retrieval.Signal{Rank: 1}}
		if len(rerank) > 0 {
			r.Rerank = &retrieval.Signal{Score: rerank[0]}
		}
		return r
	}

	for _, tc := range []struct {
		name, query string
		results     []retrieval.Result
		weak        bool
	}{
		{"first in one list only", "log order", []retrieval.Result{hit(fused(1))}, true},
		{"first in both with another k", "log order", []retrieval.Result{{URL: "https://a.example/", Score: 2.0 / 101, Dense: &retrieval.Signal{Rank: 1}, BM25: &retrieval.Signal{Rank: 1}}}, false},
		{"another script, not the nearest", "log order", []retrieval.Result{hit(fused(1)), {URL: "https://b.example/", Title: "Рафт", Snippet: "Лидер добавляет записи.", Dense: &retrieval.Signal{Rank: 10}}}, true},
		{"probability, unrelated", "log order", []retrieval.Result{hit(fused(1, 1), 0.14)}, true},
		{"probability, relevant", "log order", []retrieval.Result{hit(fused(1), 0.6), hit(fused(2), 0.01)}, false},
		{"deep in both", "log order", []retrieval.Result{hit(fused(40, 45))}, true},
		{"high in both", "log order", []retrieval.Result{hit(fused(3, 9))}, false},
		{"another script, found by meaning alone", "порядок записей журнала", []retrieval.Result{hit(fused(1))}, false},
		{"reranked relevant", "log order", []retrieval.Result{hit(fused(1), 1.8)}, false},
		{"reranked unrelated", "log order", []retrieval.Result{hit(fused(1, 1), -4.2)}, true},
		{"unrelated, with an unreranked tail", "log order", []retrieval.Result{hit(fused(1, 1), -4.2), hit(fused(11, 12))}, true},
		{"unrelated in another script", "порядок записей журнала", []retrieval.Result{hit(fused(1), -4.2)}, true},
	} {
		brief, err := NewBriefService(&fakeSearcher{results: tc.results}).BuildBrief(context.Background(), "u", BriefRequest{Query: tc.query})
		if err != nil || brief.WeakMatch != tc.weak || brief.NeedsWebLookup != tc.weak {
			t.Errorf("%s: weak %v, want %v (%v)", tc.name, brief.WeakMatch, tc.weak, err)
		}
	}
}

func TestGateSurvivesOddText(t *testing.T) {
	odd := []string{"", " ", "\n", ".", "—", "!?;…", "не", "not", "No.", "'", "\xff\xfe", "не\xff", "том, что", "|", "# ", "## Sources", "Sources\n---", "1.", "[1]", "что", ", и ,", "🙂 not 🙂"}
	for _, a := range odd {
		stripSourceLists(a)
		renumberLists(a, []string{""}, map[int]int{1: 1})
		for _, b := range odd {
			otherPolarity(a, b)
			inContext(a+b, b)
		}
	}
}
