package facts

import (
	"slices"
	"testing"
	"time"
	"web-crawler/internal/copies"
)

func datePtr(year int, month time.Month, day int) *time.Time {
	t := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	return &t
}

func TestBuildEvidenceGraphEmptyLedger(t *testing.T) {
	g := BuildEvidenceGraph(Ledger{Pages: 4, Digested: 1, Waiting: 2}, texts{})

	if g.Claims == nil || len(g.Claims) != 0 {
		t.Fatalf("claims = %#v, want empty non-nil slice", g.Claims)
	}
	if g.Sources == nil || len(g.Sources) != 0 {
		t.Fatalf("sources = %#v, want empty non-nil slice", g.Sources)
	}
	if g.Edges == nil || len(g.Edges) != 0 {
		t.Fatalf("edges = %#v, want empty non-nil slice", g.Edges)
	}
	if len(g.Zombies) != 0 {
		t.Fatalf("zombies = %#v, want none", g.Zombies)
	}
	if g.Pages != 4 || g.Digested != 1 || g.Waiting != 2 || g.Stats != (GraphStats{}) {
		t.Fatalf("unexpected metadata/stats: %+v", g)
	}
}

func TestBuildEvidenceGraphClaimsSourcesCopyClustersAndContradictions(t *testing.T) {
	skA, skB := make(copies.Sketch, 64), make(copies.Sketch, 64)
	for i := range skA {
		skA[i] = uint32(i + 1)
		skB[i] = uint32(i + 1000)
	}

	pages := texts{
		sketches: map[string]copies.Sketch{
			"https://www.origin.dev/report": skA,
			"https://mirror.dev/repost":     skA,
			"https://indep.dev/review":      skB,
		},
		reprints: map[[2]string]bool{
			key("https://mirror.dev/repost", "https://syndicated.dev/copy"): true,
		},
	}

	l := Ledger{
		Pages:    5,
		Digested: 5,
		Facts: []LabFact{
			{ID: "f1", Claim: "Efficiency reached 42%.", About: "efficiency", Quote: "Efficiency reached 42 percent in lab trials.", URL: "https://www.origin.dev/report", Title: "Origin Report", Published: datePtr(2022, 3, 1)},
			{ID: "f2", Claim: "Efficiency hit 42%.", About: "efficiency", Quote: "Efficiency reached 42 percent in lab trials.", URL: "https://mirror.dev/repost", Title: "Mirror Repost", Published: datePtr(2022, 3, 5)},
			{ID: "f3", Claim: "Lab efficiency was 42%.", About: "efficiency", Quote: "Efficiency reached 42 percent in lab trials.", URL: "https://syndicated.dev/copy", Title: "Syndicated Copy", Published: datePtr(2022, 3, 9)},
			{ID: "f4", Claim: "Independent tests measured 31% efficiency.", About: "efficiency", Quote: "Independent lab tests measured only 31 percent efficiency.", URL: "https://indep.dev/review", Title: "Independent Review", Published: datePtr(2023, 5, 10)},
			{ID: "f5", Claim: "Old superseded figure.", About: "history", Quote: "Previously reported figure was 10 percent.", URL: "https://www.origin.dev/report", Title: "Origin Report", Stale: true},
		},
	}

	applyLedgerLinks(&l, []factLink{
		{a: "f1", b: "f2", relation: Same},
		{a: "f2", b: "f3", relation: Same},
		{a: "f1", b: "f4", relation: Contradict},
	}, pages)

	g := BuildEvidenceGraph(l, pages)

	if g.Stats.Claims != 3 || g.Stats.Sources != 4 {
		t.Fatalf("stats claims/sources = %+v", g.Stats)
	}
	if g.Stats.CopyClusters != 1 {
		t.Fatalf("copy clusters = %d, want 1", g.Stats.CopyClusters)
	}
	if g.Stats.EchoChambers != 1 {
		t.Fatalf("echo chambers = %d, want 1", g.Stats.EchoChambers)
	}
	if g.Stats.SingleSource != 2 {
		t.Fatalf("single source = %d, want 2 (echo claim has Agree=1 and indep claim has Agree=1; stale excluded)", g.Stats.SingleSource)
	}
	if g.Stats.SupportEdges != 5 || g.Stats.ContradictEdges != 1 {
		t.Fatalf("edge stats = %+v", g.Stats)
	}

	// Verify copy cluster grouping & copy edges.
	srcByURL := map[string]GraphSource{}
	for _, s := range g.Sources {
		srcByURL[s.URL] = s
	}

	origin := srcByURL["https://www.origin.dev/report"]
	mirror := srcByURL["https://mirror.dev/repost"]
	synd := srcByURL["https://syndicated.dev/copy"]
	indep := srcByURL["https://indep.dev/review"]

	if origin.Host != "origin.dev" || origin.FactCount != 2 {
		t.Errorf("origin source = %+v", origin)
	}
	if origin.Cluster != mirror.Cluster || origin.Cluster != synd.Cluster || origin.ClusterSize != 3 {
		t.Errorf("copy cluster mismatch: origin=%+v mirror=%+v synd=%+v", origin, mirror, synd)
	}
	if indep.Cluster == origin.Cluster || indep.ClusterSize != 1 {
		t.Errorf("indep should be its own cluster: %+v", indep)
	}

	copyEdges := 0
	contraEdges := 0
	for _, e := range g.Edges {
		switch e.Kind {
		case EdgeCopy:
			copyEdges++
		case EdgeContradicts:
			contraEdges++
		}
	}
	if copyEdges != 2 || contraEdges != 1 {
		t.Errorf("copyEdges=%d contraEdges=%d, want 2 and 1", copyEdges, contraEdges)
	}

	// Verify echo claim and stale claim flags.
	var echoClaim, indepClaim, staleClaim GraphClaim
	for _, c := range g.Claims {
		switch c.ID {
		case "f1", "f2", "f3":
			echoClaim = c
		case "f4":
			indepClaim = c
		case "f5":
			staleClaim = c
		}
	}

	if !echoClaim.EchoChamber || echoClaim.Pages != 3 || echoClaim.Agree != 1 || !echoClaim.Contested {
		t.Errorf("echoClaim = %+v", echoClaim)
	}
	if !indepClaim.Contested || !indepClaim.SingleSource || indepClaim.EchoChamber {
		t.Errorf("indepClaim = %+v", indepClaim)
	}
	if !staleClaim.Stale || staleClaim.SingleSource || staleClaim.Contested {
		t.Errorf("staleClaim = %+v", staleClaim)
	}

	// Echo chamber claim originated in 2022 and is contradicted by 2023 source -> ZombieClaim (Case 2).
	if len(g.Zombies) != 1 || g.Stats.ZombieClaims != 1 {
		t.Fatalf("zombies = %+v, want 1", g.Zombies)
	}
	z := g.Zombies[0]
	if z.ClaimID != echoClaim.ID || z.ContestedBy != indepClaim.Claim || z.OriginDate == nil || z.ContestedDate == nil {
		t.Errorf("unexpected zombie: %+v", z)
	}
}

func TestBuildEvidenceGraphCrossLanguageBridge(t *testing.T) {
	l := Ledger{
		Facts: []LabFact{
			{ID: "en1", Claim: "Bridge opened in 2016.", Quote: "The southern bridge opened in 2016.", URL: "https://en.dev/1", Title: "EN News"},
			{ID: "ru1", Claim: "Мост открылся в 2016 году.", Quote: "Южный мост открылся в 2016 году.", URL: "https://ru.dev/1", Title: "RU News"},
		},
	}

	applyLedgerLinks(&l, []factLink{{a: "en1", b: "ru1", relation: Same}}, texts{})

	g := BuildEvidenceGraph(l, texts{})
	if len(g.Claims) != 1 || g.Stats.CrossLanguage != 1 {
		t.Fatalf("claims=%d stats=%+v", len(g.Claims), g.Stats)
	}

	c := g.Claims[0]
	if !c.CrossLanguage || !slices.Equal(c.Languages, []string{"en", "ru"}) || c.Agree != 2 || c.Pages != 2 || c.SingleSource || c.EchoChamber {
		t.Errorf("cross-language claim = %+v", c)
	}
}

func TestBuildEvidenceGraphZombieClaimPostDebunkEcho(t *testing.T) {
	l := Ledger{
		Facts: []LabFact{
			{ID: "old1", Claim: "Compound X cures fatigue.", Quote: "Early trial suggests compound X cures fatigue.", URL: "https://early.dev/2019", Title: "Early 2019 Trial", Published: datePtr(2019, 1, 15)},
			{ID: "echo1", Claim: "Compound X cures fatigue.", Quote: "Blog claims compound X cures fatigue.", URL: "https://blog.dev/2025", Title: "2025 Blog Echo", Published: datePtr(2025, 4, 20)},
			{ID: "debunk1", Claim: "Compound X has no effect on fatigue.", Quote: "Phase 3 double-blind trial found no effect of compound X on fatigue.", URL: "https://journal.dev/2023", Title: "2023 Phase 3 Trial", Published: datePtr(2023, 8, 10)},
			// Contested claim with NO newer debunk / no echo: should NOT be flagged as zombie.
			{ID: "a1", Claim: "Latency is 12ms.", Quote: "Measured p50 latency is 12ms.", URL: "https://bench-a.dev/1", Title: "Bench A", Published: datePtr(2024, 6, 1)},
			{ID: "b1", Claim: "Latency is 18ms.", Quote: "Measured p50 latency is 18ms.", URL: "https://bench-b.dev/1", Title: "Bench B", Published: datePtr(2024, 6, 1)},
		},
	}

	applyLedgerLinks(&l, []factLink{
		{a: "old1", b: "echo1", relation: Same},
		{a: "old1", b: "debunk1", relation: Contradict},
		{a: "a1", b: "b1", relation: Contradict},
	}, texts{})

	g := BuildEvidenceGraph(l, texts{})

	if len(g.Zombies) != 1 || g.Stats.ZombieClaims != 1 {
		t.Fatalf("got %d zombies (%+v), want 1", len(g.Zombies), g.Zombies)
	}

	z := g.Zombies[0]
	if z.EchoURL != "https://blog.dev/2025" || z.EchoTitle != "2025 Blog Echo" {
		t.Errorf("wrong echo source: %+v", z)
	}
	if z.OriginDate == nil || !z.OriginDate.Equal(*datePtr(2019, 1, 15)) {
		t.Errorf("origin date = %v, want 2019-01-15", z.OriginDate)
	}
	if z.ContestedDate == nil || !z.ContestedDate.Equal(*datePtr(2023, 8, 10)) {
		t.Errorf("contested date = %v, want 2023-08-10", z.ContestedDate)
	}
	if z.EchoDate == nil || !z.EchoDate.Equal(*datePtr(2025, 4, 20)) {
		t.Errorf("echo date = %v, want 2025-04-20", z.EchoDate)
	}
	if z.ContestedBy != "Compound X has no effect on fatigue." {
		t.Errorf("contested_by = %q", z.ContestedBy)
	}
}
