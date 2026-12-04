package facts

import "testing"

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

	if count(OnlyAgreed) != 1 || count(OnlyContested) != 2 || count(OnlyCopied) != 1 || count("") != 3 {
		t.Errorf("agreed %d, contested %d, copied %d", count(OnlyAgreed), count(OnlyContested), count(OnlyCopied))
	}

	for i := range groups {
		scoreWords("when did the bridge open", &groups[i])
	}

	if groups[0].Facts[0].ID != "b" || groups[1].Score <= groups[2].Score || groups[2].Score != 0 {
		t.Errorf("by words: %+v", groups)
	}
}
