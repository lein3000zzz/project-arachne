package facts

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"web-crawler/internal/copies"
	"web-crawler/internal/llm"
)

func TestAQuoteIsFoundAsThePageHasIt(t *testing.T) {
	passage := "Where chiefs are not in the constitution,\n they compete with the state. Миграция  населения — «процесс перемещения людей». В 2016 году."

	for _, c := range []struct{ quote, want string }{
		{"they compete with the state.", "they compete with the state."},
		{"Where chiefs are NOT in the constitution, they compete", "Where chiefs are not in the constitution,\n they compete"},
		{"миграция населения процесс перемещения людей", "Миграция  населения — «процесс перемещения людей"},
		{"«процесс перемещения людей»", "«процесс перемещения людей»"},
	} {
		if got, ok := Locate(c.quote, passage); !ok || got != c.want {
			t.Errorf("%q: %q, %v; want %q", c.quote, got, ok, c.want)
		}
	}

	for _, quote := range []string{
		"chiefs compete with the state",       // a paraphrase
		"Where chiefs are ... with the state", // shortened in the middle
		"В 2016",                              // too short to tell
		"the people move from place to place",
		"",
	} {
		if got, ok := Locate(quote, passage); ok {
			t.Errorf("%q found as %q", quote, got)
		}
	}
}

type model struct {
	reply string
	asked *string
	req   *llm.Request
}

func (m model) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	if m.asked != nil {
		*m.asked = req.Messages[0].Content
	}

	if m.req != nil {
		*m.req = req
	}

	return llm.Response{Text: m.reply}, nil
}

func (model) Model() string { return "small" }

func TestAPassageSplitsIntoSentencesAFactCanRestOn(t *testing.T) {
	got := Sentences("По данным, приводимым Т.Н. Юдиной, в 1846–1915 гг. прибыло 42 млн. человек. В 1882 г. доля выходцев из Китая составила половину!  Henn uses distance; chiefs compete. " +
		"Short. Then a much longer closing sentence follows here.")
	want := []string{
		"По данным, приводимым Т.Н. Юдиной, в 1846–1915 гг. прибыло 42 млн. человек.",
		"В 1882 г. доля выходцев из Китая составила половину!",
		"Henn uses distance; chiefs compete.",
		"Short. Then a much longer closing sentence follows here.",
	}

	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("\n got %q\nwant %q", got, want)
	}

	if got := Sentences("Среди мореплавателей, сыгравших ключевую роль в географи- ческих открытиях, место принадлежит Колумбу. Москва - столица."); got[0] != "Среди мореплавателей, сыгравших ключевую роль в географических открытиях, место принадлежит Колумбу." || !strings.Contains(strings.Join(got, " "), "Москва - столица") {
		t.Errorf("line-break hyphens: %q", got)
	}

	if got := Sentences("Что такое «Великое замещение»\n\n«Великое замещение» — это теория заговора. Её придумал Рено Камю."); len(got) != 3 || got[0] != "Что такое «Великое замещение»" {
		t.Errorf("a heading ran into the next sentence: %q", got)
	}

	if got := Sentences("DOI: 10.25136/2409-8744.2025.6.74206 EDN: VIOXIG Дата направления статьи в редакцию: 23-04-2025 Аннотация: Это исследование посвящено деколонизации истории. Ключевые слова: история, память"); len(got) != 3 ||
		got[1] != "Аннотация: Это исследование посвящено деколонизации истории." || got[2] != "Ключевые слова: история, память" {
		t.Errorf("a paper's header opened its abstract: %q", got)
	}

	long := strings.Repeat("word ", 60) + "and, " + strings.Repeat("more ", 60) + "end."
	for _, s := range Sentences(long) {
		if len([]rune(s)) > maxSentenceRunes {
			t.Errorf("a sentence of %d runes", len([]rune(s)))
		}
	}
}

func TestOnlyFactsTheirSentencesBearOutAreKept(t *testing.T) {
	passage := "Henn uses distance to the capital as a measure of state capacity. Where chiefs are not in the constitution, they compete with the state. " +
		"In 1882 half of the immigrants came from China."
	reply := "Here you go:\n```json\n" + `{"facts":[
		{"claim":"Henn measures state capacity by the distance to the capital.","about":"state capacity","sentences":[1]},
		{"claim":"  Chiefs outside the constitution\n compete with the state. ","about":"chiefs","sentences":[2, 2, 9]},
		{"claim":"In 1885 half of the immigrants came from China.","about":"immigration","sentences":[3]},
		{"claim":"In 1882 half of the immigrants came from China.","about":"immigration","sentences":[3]},
		{"claim":"Bananas are yellow and grow in tropical countries.","about":"bananas","sentences":[1]},
		{"claim":"Something.","about":"x","sentences":[7]},
		{"claim":"Henn measures state capacity by the distance to the capital.","about":"again","sentences":[1]}]}` + "\n```"

	res, err := NewExtractor(model{reply: reply}).Extract(context.Background(), "Henn", passage)
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Facts) != 3 || len(res.Rejected) != 3 || res.Model != "small" {
		t.Fatalf("%+v", res)
	}

	f := res.Facts[1]
	if f.Claim != "Chiefs outside the constitution compete with the state." || f.Quote != "Where chiefs are not in the constitution, they compete with the state." ||
		len(f.Sentences) != 1 {
		t.Errorf("%+v", f)
	}

	if !strings.Contains(res.Rejected[0].Why, "1885") {
		t.Errorf("a number its sentences lack: %+v", res.Rejected[0])
	}
}

func TestARussianPassageIsAskedForInRussian(t *testing.T) {
	var asked string
	passage := "В конце XIX века в Северную Америку устремились выходцы из Германии, Скандинавии и Польши."
	reply := `{"facts":[{"claim":"In the late 19th century people from Germany went to North America.","about":"immigration","sentences":[1]},
		{"claim":"В конце XIX века в Северную Америку устремились выходцы из Германии и Польши.","about":"иммиграция","sentences":[1]}]}`

	res, err := NewExtractor(model{reply: reply, asked: &asked}).Extract(context.Background(), "Миграции", "Миграции\n\n"+passage)
	if err != nil || !strings.Contains(asked, "in Russian") || !strings.Contains(asked, "[1] В конце") || strings.Contains(asked, "[1] Миграции") {
		t.Fatalf("%v; asked %q", err, asked)
	}

	if len(res.Facts) != 1 || !strings.HasPrefix(res.Facts[0].Claim, "В конце") || len(res.Rejected) != 1 {
		t.Errorf("an English claim for a Russian passage is not borne out by it: %+v", res)
	}
}

func TestAReplyCutShortKeepsTheFactsItFinished(t *testing.T) {
	passage := "One two three four five six seven. Eight nine ten eleven twelve thirteen."
	reply := `{"facts":[{"claim":"One two three four five.","about":"a","sentences":[1]},{"claim":"Eleven twelve thirteen.","about":"b","sentences":[2]},{"claim":"C.","sen`

	res, err := NewExtractor(model{reply: reply}).Extract(context.Background(), "", passage)
	if err != nil || len(res.Facts) != 2 {
		t.Fatalf("%+v, %v", res, err)
	}

	if _, err := NewExtractor(model{reply: "I cannot help with that."}).Extract(context.Background(), "", passage); err == nil {
		t.Error("prose taken for facts")
	}
}

func TestCopiesOfOneTextCountOnce(t *testing.T) {
	one, other := make(copies.Sketch, 64), make(copies.Sketch, 64)
	for i := range other {
		other[i] = uint32(i + 1)
	}

	pages := texts{sketches: map[string]copies.Sketch{"a": one, "mirror-of-a": one, "b": other}}
	stated := func(urls ...string) []statement {
		var out []statement
		for i, u := range urls {
			// Each page in words of its own.
			out = append(out, statement{u, strings.Repeat(fmt.Sprintf("w%d ", i), 10)})
		}

		return out
	}

	if n := pages.independent(stated("a", "mirror-of-a", "b", "no-sketch")); n != 3 {
		t.Errorf("%d independent texts, want 3: a and its mirror are one", n)
	}

	if n := pages.independent(stated("a")); n != 1 {
		t.Errorf("one page: %d", n)
	}

	quoted := "Постколониальные подходы проникли в теорию международных отношений позже, чем в другие дисциплины."
	if n := pages.independent([]statement{{"a", quoted}, {"b", "2021. 14(3). С. 23-38 " + quoted}, {"c", "Иные слова о том же самом, сказанные своим голосом и по-своему."}}); n != 2 {
		t.Errorf("%d independent texts, want 2: a sentence quoted on two pages is one voice", n)
	}

	pages.reprints = map[[2]string]bool{key("b", "c"): true}
	if n := pages.independent(stated("a", "b", "c")); n != 2 {
		t.Errorf("%d independent texts, want 2: b and its reprint c are one", n)
	}
}

func TestOneSentenceCutSeveralWaysIsOneSentence(t *testing.T) {
	q := "Постколониальные подходы проникли в теорию международных отношений позже, чем в другие дисциплины."
	p := "Это заметили ещё исследователи прошлого века, писавшие о периферии мировой науки."
	r := "Их приход сопровождался долгими спорами о том, что считать знанием и кто его производит."

	if n := sentencesAmong([]string{p + " " + q, q, q + " " + r}); n != 1 {
		t.Errorf("%d sentences, want 1: one sentence quoted alone and with each neighbour", n)
	}

	if n := sentencesAmong([]string{p, q, r}); n != 3 {
		t.Errorf("%d sentences, want 3", n)
	}
}

func TestExtractorKeepsUpToEightFactsAndHandlesCorrectionClaims(t *testing.T) {
	passage := strings.Join([]string{
		"The old summit figure is out of date, please cite 420 meters as the summit height instead.",
		"The river basin spans 180 kilometers across the valley.",
		"Annual rainfall averages 950 millimeters along the coast.",
		"The southern bridge opened in 1984 after five years of work.",
		"Local ferries carry 300 passengers on each crossing.",
		"The northern rail line reached the harbor in 1991.",
		"Winter ice closes the upper channel every January.",
		"Granite quarries supply building stone to the province.",
		"The ninth sentence describes timber exports from the foothills.",
	}, " ")

	reply := `{"facts":[
		{"claim":"The summit height is 420 meters.","about":"summit height","sentences":[1]},
		{"claim":"The river basin spans 180 kilometers across the valley.","about":"river basin","sentences":[2]},
		{"claim":"Annual rainfall averages 950 millimeters along the coast.","about":"rainfall","sentences":[3]},
		{"claim":"The southern bridge opened in 1984.","about":"southern bridge","sentences":[4]},
		{"claim":"Local ferries carry 300 passengers per crossing.","about":"ferries","sentences":[5]},
		{"claim":"The northern rail line reached the harbor in 1991.","about":"rail line","sentences":[6]},
		{"claim":"Winter ice closes the upper channel every January.","about":"winter ice","sentences":[7]},
		{"claim":"Granite quarries supply building stone to the province.","about":"quarries","sentences":[8]},
		{"claim":"Timber exports come from the foothills.","about":"timber","sentences":[9]}
	]}`

	var gotReq llm.Request
	res, err := NewExtractor(model{reply: reply, req: &gotReq}).Extract(context.Background(), "Valley Survey", passage)
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Facts) != 8 || len(res.Rejected) != 0 {
		t.Fatalf("got %d facts, %d rejected; want 8 facts, 0 rejected: %+v", len(res.Facts), len(res.Rejected), res)
	}

	if res.Facts[0].Claim != "The summit height is 420 meters." || !strings.Contains(res.Facts[0].Quote, "please cite 420 meters") {
		t.Errorf("correction-style claim not kept cleanly: %+v", res.Facts[0])
	}

	if gotReq.MaxTokens != 900 {
		t.Errorf("MaxTokens = %d, want 900", gotReq.MaxTokens)
	}

	for _, want := range []string{
		"At most 8 facts",
		"corrections",
		"requests",
		"copyright notices",
		"originality declarations",
		"acknowledgments",
		"tables of contents",
		"bibliographies",
	} {
		if !strings.Contains(strings.ToLower(gotReq.System), strings.ToLower(want)) {
			t.Errorf("extractPrompt missing %q", want)
		}
	}
}

func TestApplyLedgerLinksCrossLanguageCorroboration(t *testing.T) {
	mirror, other := make(copies.Sketch, 64), make(copies.Sketch, 64)
	for i := range other {
		other[i] = uint32(i + 1)
	}

	pages := texts{
		sketches: map[string]copies.Sketch{
			"https://mirror-en.dev/": mirror,
			"https://mirror-ru.dev/": mirror,
			"https://en1.dev/":       other,
		},
	}

	l := Ledger{
		Facts: []LabFact{
			{ID: "en1", URL: "https://en1.dev/", Claim: "The bridge opened in 2016.", Quote: "The southern bridge opened to traffic in 2016."},
			{ID: "ru1", URL: "https://ru1.dev/", Claim: "Мост открылся в 2016 году.", Quote: "Южный мост был открыт для движения в 2016 году."},
			{ID: "en2", URL: "https://en2.dev/", Claim: "Rainfall averages 950 mm.", Quote: "Annual rainfall averages 950 millimeters along the coast."},
			{ID: "en3", URL: "https://en3.dev/", Claim: "Coastal rainfall averages 950 mm.", Quote: "Along the coast, precipitation averages 950 mm each year."},
			{ID: "copy1", URL: "https://mirror-en.dev/", Claim: "Same sketch English.", Quote: "Identical source translated with matching document sketch."},
			{ID: "copy2", URL: "https://mirror-ru.dev/", Claim: "Тот же текст.", Quote: "Тот же источник с совпадающим отпечатком документа."},
			{ID: "num", URL: "https://num.dev/", Claim: "2016", Quote: "2016"},
		},
	}

	links := []factLink{
		{a: "en1", b: "ru1", relation: Same},
		{a: "en2", b: "en3", relation: Same},
		{a: "copy1", b: "copy2", relation: Same},
	}

	applyLedgerLinks(&l, links, pages)

	if l.Agreed != 2 || l.CrossLanguage != 1 {
		t.Fatalf("ledger Agreed=%d CrossLanguage=%d, want 2 and 1", l.Agreed, l.CrossLanguage)
	}

	byID := map[string]LabFact{}
	for _, f := range l.Facts {
		byID[f.ID] = f
	}

	for _, id := range []string{"en1", "ru1"} {
		f := byID[id]
		if !f.CrossLanguage || f.Agree != 2 || !slices.Equal(f.Languages, []string{"en", "ru"}) {
			t.Errorf("%s: CrossLanguage=%v Agree=%d Languages=%v, want true 2 [en ru]", id, f.CrossLanguage, f.Agree, f.Languages)
		}
	}

	for _, id := range []string{"en2", "en3"} {
		f := byID[id]
		if f.CrossLanguage || f.Agree != 2 || !slices.Equal(f.Languages, []string{"en"}) {
			t.Errorf("%s: CrossLanguage=%v Agree=%d Languages=%v, want false 2 [en]", id, f.CrossLanguage, f.Agree, f.Languages)
		}
	}

	for _, id := range []string{"copy1", "copy2"} {
		f := byID[id]
		if f.CrossLanguage || f.Agree != 1 || !slices.Equal(f.Languages, []string{"en", "ru"}) {
			t.Errorf("%s: CrossLanguage=%v Agree=%d Languages=%v, want false 1 [en ru]", id, f.CrossLanguage, f.Agree, f.Languages)
		}
	}

	if len(byID["num"].Languages) != 0 || byID["num"].CrossLanguage {
		t.Errorf("num: Languages=%v CrossLanguage=%v, want empty and false", byID["num"].Languages, byID["num"].CrossLanguage)
	}
}
