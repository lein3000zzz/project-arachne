package facts

import (
	"slices"
	"testing"
)

func TestFactsAreFoundAsTheLedgerGroupsThem(t *testing.T) {
	ledger := []LabFact{
		{ID: "a", Group: "a", Agree: 2, URL: "https://a.dev/", Claim: "Bridges were built in 2016.", Contested: []string{"c"}},
		{ID: "b", Group: "a", Agree: 2, URL: "https://b.dev/", Claim: "The bridge opened in 2016."},
		{ID: "c", Group: "c", Agree: 1, URL: "https://c.dev/", Claim: "The bridge opened in 2018.", Contested: []string{"a"}},
		{ID: "d", Group: "d", Agree: 1, URL: "https://d.dev/", Claim: "Population grew."},
		{ID: "e", Group: "d", Agree: 1, URL: "https://reprint.dev/", Claim: "Population grew."},
		{ID: "old", Group: "old", Agree: 1, URL: "https://a.dev/", Claim: "Gone since.", Stale: true},
	}

	groups := groupsOf(ledger)
	if len(groups) != 3 || len(groups[0].Facts) != 2 || len(groups[0].Against) != 1 || groups[0].Against[0].ID != "c" || groups[1].Against[0].ID != "a" {
		t.Fatalf("groups %+v", groups)
	}

	count := func(only string) int {
		n := 0
		for _, g := range groups {
			if keeps(g, only) {
				n++
			}
		}

		return n
	}

	if count(OnlyAgreed) != 1 || count(OnlyContested) != 2 || count(OnlyCopied) != 1 || count(OnlyCrossLang) != 0 || count("") != 3 {
		t.Errorf("agreed %d, contested %d, copied %d, cross %d", count(OnlyAgreed), count(OnlyContested), count(OnlyCopied), count(OnlyCrossLang))
	}

	for i := range groups {
		scoreWords("when did the bridge open", &groups[i])
	}

	if groups[0].Facts[0].ID != "b" || groups[1].Score <= groups[2].Score || groups[2].Score != 0 {
		t.Errorf("by words: %+v", groups)
	}
}

func TestFindOnlyCrossLanguage(t *testing.T) {
	l := Ledger{
		Facts: []LabFact{
			{ID: "en1", URL: "https://en.dev/1", Claim: "The bridge opened in 2016.", Quote: "The southern bridge opened in 2016."},
			{ID: "ru1", URL: "https://ru.dev/1", Claim: "Мост открылся в 2016 году.", Quote: "Южный мост открылся в 2016 году."},
			{ID: "en2", URL: "https://en.dev/2", Claim: "Rainfall averages 950 mm.", Quote: "Annual rainfall averages 950 mm."},
			{ID: "en3", URL: "https://en.dev/3", Claim: "Coastal rainfall averages 950 mm.", Quote: "Precipitation averages 950 mm along the coast."},
		},
	}

	applyLedgerLinks(&l, []factLink{
		{a: "en1", b: "ru1", relation: Same},
		{a: "en2", b: "en3", relation: Same},
	}, texts{})

	groups := groupsOf(l.Facts)
	if len(groups) != 2 {
		t.Fatalf("got %d groups, want 2", len(groups))
	}

	var kept []Group
	for _, g := range groups {
		if keeps(g, OnlyCrossLang) {
			kept = append(kept, g)
		}
	}

	if len(kept) != 1 || !kept[0].CrossLanguage || !slices.Equal(kept[0].Languages, []string{"en", "ru"}) {
		t.Fatalf("cross_language groups = %+v, want 1 group with [en ru]", kept)
	}
}
