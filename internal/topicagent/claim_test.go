package topicagent

import "testing"

func TestTheClaimTheUserNamesIsTheOneTested(t *testing.T) {
	const same = "\x00the instruction itself"
	long := "Coffee drinkers live longer than those who never touch it, according to a cohort followed for thirty years across ten countries."
	contested := "Coffee dehydrates."
	snap := TopicSnapshot{Name: "Coffee", Facts: []FactSnapshot{
		{ID: "1", Claim: "Coffee improves alertness.", About: "alertness", URL: "https://a.dev/", Agree: 3},
		{ID: "2", Claim: long, About: "longevity", URL: "https://b.dev/", Agree: 1},
		{ID: "3", Claim: contested, URL: "https://c.dev/", Agree: 2, Contested: []string{"4"}},
		{ID: "5", Claim: "Coffee is good for the heart.", URL: "https://d.dev/", Agree: 2},
		{ID: "6", Claim: "Coffee causes mild insomnia.", URL: "https://e.dev/", Agree: 2},
	}}

	for _, tc := range []struct{ instruction, want string }{
		// A claim is tested as it stands, whatever the topic holds.
		{"Coffee cures migraines", same},
		{"Studies show that coffee stunts growth", same},
		{"Is \"attention\" really improved by coffee?", same},
		{"Check the claims about coffee and cancer", same},
		{"Challenge our coffee cancer claims", same},
		{"Check our milk claims", same},
		{"Оспорь выводы о скорости обжарки", same},
		{"Find evidence that coffee is harmful", same},
		{"Check the claims about heartburn", same},
		{"Coffee is healthier than our findings suggest", same},
		{"Challenge the main claim of the Copenhagen school", same},
		{"Coffee: does it raise blood pressure?", same},
		{"Coffee is strong", same},
		{`Check "coffee is safe" and "coffee is addictive"`, same},

		// Without the asking around it.
		{"Challenge the claim that coffee cures cancer", "coffee cures cancer"},
		{"Challenge the claim that coffee is bad for the heart, contrary to our findings", "coffee is bad for the heart, contrary to our findings"},
		{"Challenge the statement that coffee is not good for the heart in light of our conclusions", "coffee is not good for the heart in light of our conclusions"},
		{"Challenge the claim that AI detectors give reliable conclusions", "AI detectors give reliable conclusions"},
		{"Find counter-evidence to the idea that espresso is stronger", "espresso is stronger"},
		{"Check whether coffee is bad for the heart", "coffee is bad for the heart"},
		{"Stress-test this: coffee stunts growth", "coffee stunts growth"},
		{"Опровергни, что кофе лечит мигрень", "кофе лечит мигрень"},
		{"Оспорь тезис о том, что кофе вымывает кальций", "кофе вымывает кальций"},
		{"Проверь, правда ли, что кофе вымывает кальций", "кофе вымывает кальций"},

		// Quoted, when the quote is what is to be tested.
		{`Disprove "coffee cures all migraines" with recent trials`, "coffee cures all migraines"},
		{`Challenge the claim that "coffee cures migraines"`, "coffee cures migraines"},
		{"Найди возражения против «кофе лечит любую мигрень»", "кофе лечит любую мигрень"},
		{`Challenge the claim "coffee is safe" for pregnant women`, "coffee is safe for pregnant women"},
		{"Опровергни «кофе безопасен» для беременных", "кофе безопасен для беременных"},
		{`Challenge the result in "Coffee and Health Outcomes" that decaf works too`, same},
		{`Challenge the claims in "Coffee and Health Outcomes"`, same},
		{`Challenge the claim that the "Seven Countries Study" proved fat is harmful`, `the "Seven Countries Study" proved fat is harmful`},
		{`Challenge the claim that coffee cures cancer, see "Coffee and Health Outcomes"`, `coffee cures cancer, see "Coffee and Health Outcomes"`},
		{`Challenge the claim that 27" monitors beat 32" ones for coding`, `27" monitors beat 32" ones for coding`},
		{"Опровергни, что программа «Цифровая экономика России» дала рост ВВП", "программа «Цифровая экономика России» дала рост ВВП"},

		// The topic's own prompts, with the claim cut short.
		{counterEvidenceSuggestion("Coffee", long).Prompt, long},

		// No claim stated: the topic's own that most needs it.
		{"", contested},
		{"Run a counter-evidence check", contested},
		{"Run an adversarial counter-evidence search on Coffee to surface contradicting studies, edge cases, and failure modes.", contested},
		{"Challenge the weakest claim", contested},
		{"challenge claim #2", contested},
		{"Check our coffee claims", contested},
		{"Find evidence that contradicts our main claim", contested},
		{"Find sources that disagree with us", contested},
		{"Найди контраргументы к главному выводу", contested},
		{"Оспорь самый слабый вывод", contested},
		{"Найди источники, которые противоречат нашим выводам", contested},
		{"Найди, что противоречит нашим выводам", contested},

		{"find newest 2026 articles and challenge claim #2", contested},
		{"Find recent studies that contradict our findings", contested},
		{"Test the most contested claim", contested},
		{"Challenge the first claim", contested},
		{"Challenge one of our claims", contested},
		{"Can you challenge our main claim?", contested},
		{"What are the strongest arguments against our conclusions?", contested},
		{"Find papers that contradict our claims", contested},
		{"Give me counterarguments", contested},
		{"Challenge our claims: use only peer-reviewed sources", contested},
		{"Stress-test the topic: look for meta-analyses first", contested},
		{"Check whether our claims hold up", contested},
		{"Check whether the main claim is true", contested},
		{"Verify that our claims are correct", contested},
		{"Check if there is evidence against our findings", contested},
		{"Check if anyone disputes our findings", contested},
		{"Check whether our main claim holds; look for counter-evidence", contested},
		{"Найди слабые места в наших выводах", contested},
		{"Найди статьи, которые противоречат нашим выводам", contested},
		{"Попробуй опровергнуть главный вывод", contested},
		{"Какие есть контраргументы?", contested},
		{"Проверь, что наши выводы верны", contested},
		{"Проверь, что не так с нашими выводами", contested},
		{"Проверь утверждения темы: используй только свежие исследования", contested},
		{"Coffee", contested},

		// Pointed at by its subject.
		{"Challenge our insomnia claim", "Coffee causes mild insomnia."},
		{"Check our longevity claims", long},
		{"Verify the claims about alertness", "Coffee improves alertness."},
	} {
		want := tc.want
		if want == same {
			want = tc.instruction
		}
		if got := pickCounterClaim(tc.instruction, snap); got != want {
			t.Errorf("%q\n tests %q\n want  %q", tc.instruction, got, want)
		}
	}

	if got := pickCounterClaim("find counter-evidence", TopicSnapshot{}); got != "find counter-evidence" {
		t.Errorf("with no facts to choose from, %q", got)
	}
}

// A topic may be named as the very claim or question being argued.
func TestATopicNamedAsAClaimDoesNotSwallowTheClaim(t *testing.T) {
	for _, tc := range []struct{ title, fact, instruction, want string }{
		{"Will AI replace programmers", "AI writes insecure code.", "Challenge the claim that AI will replace programmers", "AI will replace programmers"},
		{"Is remote work more productive than office work?", "Managers trust remote staff less.", "Challenge the claim that office work is more productive than remote work", "office work is more productive than remote work"},
		{"Is remote work more productive than office work?", "Managers trust remote staff less.", "Office work is more productive than remote work", "Office work is more productive than remote work"},
		{"Is remote work more productive than office work?", "Managers trust remote staff less.", "Check whether remote work is more productive", "remote work is more productive"},
		{"Python быстрее Go", "NumPy обгоняет чистый Python.", "Опровергни, что Python быстрее Go", "Python быстрее Go"},
		{"Python быстрее Go", "NumPy обгоняет чистый Python.", "Проверь, что Go быстрее Python", "Go быстрее Python"},
		{"Python быстрее Go", "NumPy обгоняет чистый Python.", "Найди контраргументы по Python быстрее Go", "NumPy обгоняет чистый Python."},
	} {
		if got := pickCounterClaim(tc.instruction, TopicSnapshot{Name: tc.title, Facts: []FactSnapshot{{ID: "1", Claim: tc.fact, Agree: 1}}}); got != tc.want {
			t.Errorf("in %q, %q tests %q, want %q", tc.title, tc.instruction, got, tc.want)
		}
	}
}

func TestEveryPromptTheTopicOffersTestsOneOfItsClaims(t *testing.T) {
	for name, facts := range map[string][]FactSnapshot{
		"contested":     {{ID: "1", Claim: "Zero-copy parsing is \"free\" on modern CPUs.", Agree: 1, Contested: []string{"2"}}},
		"single source": {{ID: "1", Claim: "SIMD parsing exceeds 3 GB/s.", Agree: 1}},
		"corroborated":  {{ID: "1", Claim: "SIMD parsing exceeds 3 GB/s.", Agree: 4}},
	} {
		snap := TopicSnapshot{LabID: "l", Name: "Zero-Copy Parsing", Facts: facts}

		prompts := []string{}
		for _, s := range BuildSuggestions(StateFromSnapshot(snap)) {
			if s.Kind == "counter_evidence" || s.Kind == "conflict" || s.Kind == "corroborate" {
				prompts = append(prompts, s.Prompt)
			}
		}
		for _, b := range ScanBriefings("o", []TopicSnapshot{snap}) {
			if b.Kind == BriefingConflictFound || b.Kind == BriefingFragileClaim {
				prompts = append(prompts, b.ActionPrompt)
			}
		}
		prompts = append(prompts, counterBriefing(Mission{}, snap, facts[0].Claim, nil).ActionPrompt)

		if len(prompts) < 2 {
			t.Errorf("%s: only %q offered", name, prompts)
		}
		for _, p := range prompts {
			if got := pickCounterClaim(p, snap); got != facts[0].Claim {
				t.Errorf("%s: %q tests %q", name, p, got)
			}
		}
	}
}
