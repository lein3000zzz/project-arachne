package searchapi

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/diagnostics"
	"web-crawler/internal/facts"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/research"
	"web-crawler/internal/retrieval"
)

type fakeHarnessFacts struct {
	FactService
	graph facts.EvidenceGraph
}

func (f *fakeHarnessFacts) EvidenceGraph(_ context.Context, _, _ string) (facts.EvidenceGraph, error) {
	return f.graph, nil
}

func TestNewHandlerWiresAllHarnessRoutes(t *testing.T) {
	labID := tid(77)
	factID := tid(88)
	pub := time.Date(2025, 3, 15, 0, 0, 0, 0, time.UTC)

	protoLabs := &fakeProtocolLabs{
		owner: testUser.ID,
		lab:   labs.Detail{Lab: labs.Lab{ID: labID, Name: "Harness Lab", Topic: "Testing"}},
		protocol: labs.Protocol{
			ResearchQuestion:  "How do harnesses improve grounded answers?",
			InclusionCriteria: []string{"peer-reviewed"},
			MinYear:           2020,
		},
		pages: []labs.Page{{URL: "https://example.org/p1", Title: "Paper 1"}},
	}
	protoResearch := &fakeProtocolResearch{
		owner: testUser.ID,
		labID: labID,
		flow: research.PRISMAFlow{
			IdentifiedByChannel: map[string]int{research.ChannelSearch: 10},
			IdentifiedTotal:     10,
			UniqueWorks:         8,
			Screened:            8,
			Kept:                5,
			ExcludedScreening:   3,
			Included:            4,
			DigestedPages:       4,
			DigestedClaims:      12,
		},
	}
	diagSvc := &fakeDiagnostics{
		rep: diagnostics.HealthReport{
			Health: diagnostics.CorpusHealth{
				TotalPages:         4,
				IndependentTexts:   3,
				CopyInflationRatio: 1.33,
				DomainDiversity:    diagnostics.DomainDiversity{UniqueDomains: 3, TopDomains: []diagnostics.BucketCount{}},
				LanguageDiversity:  diagnostics.LanguageDiversity{Breakdown: []diagnostics.BucketCount{}},
				Temporal:           diagnostics.TemporalHealth{YearHistogram: []diagnostics.YearCount{}},
				ReviewAudit:        diagnostics.ReviewAudit{Kept: 4, RejectedByReason: []diagnostics.BucketCount{}},
				Warnings:           []diagnostics.HealthWarning{},
			},
			Fragility: diagnostics.FragilityReport{Sources: []diagnostics.SourceFragility{}},
		},
		chain: diagnostics.ProvenanceChain{
			Claim: diagnostics.ProvenanceClaim{
				FactID:           factID,
				Claim:            "Channels synchronize goroutines",
				IndependentTexts: 2,
				RawPages:         2,
			},
			SupportCluster: []diagnostics.SupportClusterItem{
				{URL: "https://go.dev/doc/effective_go", Title: "Effective Go", PublishedAt: &pub, Quote: "Share memory by communicating."},
			},
			Contradictions:   []diagnostics.ContradictionItem{},
			DownstreamImpact: diagnostics.DownstreamImpact{Hypotheses: []diagnostics.HypothesisImpact{}, Artifacts: []diagnostics.ArtifactImpact{}},
			EpistemicStatus:  diagnostics.EpistemicVerdict{Status: diagnostics.EpistemicCorroborated, Explanation: "Backed by 2 independent texts"},
		},
	}
	harnessSvc := &fakeHarnessAnswerer{
		compareRes: answer.CompareResult{
			Question: "How do goroutines communicate?",
			Baseline: answer.CompareArm{Mode: answer.CompareModeBaseline, Answer: "Raw answer [1]."},
			Harness:  answer.CompareArm{Mode: answer.CompareModeHarness, Answer: "Verified answer [1]."},
			Diff:     answer.CompareDiff{Summary: "Harness verified 1/1 claims"},
		},
		decomposeRes: answer.DecomposeResult{
			Question:   "Compare A and B",
			Decomposed: true,
			Answer:     "Synthesized [1].",
			Hops:       []answer.SubHop{{Index: 1, Question: "What is A?", Status: answer.HopSupported, Answer: "A [1]."}},
		},
	}

	h := newTestHandler(Services{
		Labs:           &fakeLabs{},
		LabProtocol:    protoLabs,
		ResearchPRISMA: protoResearch,
		Diagnostics:    diagSvc,
		HarnessAnswer:  harnessSvc,
	}, testConfig())

	cases := []struct {
		method string
		path   string
		body   string
		wantCT string
		wantIn string
	}{
		{http.MethodGet, "/api/labs/" + labID + "/protocol", "", "application/json", `"research_question":"How do harnesses improve grounded answers?"`},
		{http.MethodPut, "/api/labs/" + labID + "/protocol", `{"research_question":"Updated RQ","min_year":2021}`, "application/json", `"research_question":"Updated RQ"`},
		{http.MethodGet, "/api/labs/" + labID + "/prisma", "", "application/json", `"identified_total":10`},
		{http.MethodGet, "/api/labs/" + labID + "/audit-bundle", "", "application/zip", ""},
		{http.MethodGet, "/api/labs/" + labID + "/health", "", "application/json", `"independent_texts":3`},
		{http.MethodGet, "/api/labs/" + labID + "/provenance?fact_id=" + factID, "", "application/json", `"epistemic_status"`},
		{http.MethodPost, "/api/labs/" + labID + "/compare", `{"question":"How do goroutines communicate?"}`, "application/json", `"arachne_harness"`},
		{http.MethodPost, "/api/labs/" + labID + "/decompose", `{"question":"Compare A and B"}`, "application/json", `"decomposed":true`},
	}

	for _, tc := range cases {
		// Unauthenticated must be rejected on every route.
		unauth := do(h, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if unauth.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s %s: status %d, want 401", tc.method, tc.path, unauth.Code)
		}

		req := signedIn(httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := do(h, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: status %d: %s", tc.method, tc.path, rec.Code, rec.Body)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, tc.wantCT) {
			t.Errorf("%s %s: content-type %q, want %q", tc.method, tc.path, ct, tc.wantCT)
		}
		if tc.wantIn != "" && !strings.Contains(rec.Body.String(), tc.wantIn) {
			t.Errorf("%s %s: body missing %q:\n%s", tc.method, tc.path, tc.wantIn, rec.Body)
		}
		if tc.wantCT == "application/zip" {
			zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
			if err != nil || len(zr.File) == 0 {
				t.Errorf("audit-bundle returned invalid zip: err=%v files=%d", err, len(zr.File))
			}
		}
	}
}

func TestMCPLabProtocolReadUpdateAndOwnership(t *testing.T) {
	labID := tid(11)
	protoLabs := &fakeProtocolLabs{
		owner: testUser.ID,
		lab:   labs.Detail{Lab: labs.Lab{ID: labID, Name: "RAG Eval Lab"}},
		protocol: labs.Protocol{
			ResearchQuestion:  "What improves faithfulness?",
			InclusionCriteria: []string{"empirical study", "English or Russian"},
			ExclusionCriteria: []string{"marketing blog"},
			MinYear:           2021,
			MaxYear:           2026,
			Languages:         []string{"en", "ru"},
			SourceTypes:       []string{"paper", "docs"},
			Notes:             "Initial scoping",
		},
	}
	protoResearch := &fakeProtocolResearch{
		owner: testUser.ID,
		labID: labID,
		flow: research.PRISMAFlow{
			IdentifiedByChannel: map[string]int{research.ChannelSearch: 20, research.ChannelReference: 5},
			IdentifiedTotal:     25,
			DuplicatesRemoved:   3,
			UniqueWorks:         22,
			PendingScreening:    2,
			Screened:            20,
			Kept:                12,
			Maybe:               3,
			ExcludedScreening:   5,
			ExcludedReasons:     []research.ReasonCount{{Reason: "off-topic", Count: 4}, {Reason: "pre-2021", Count: 1}},
			SoughtForRetrieval:  12,
			Included:            9,
			NotRetrieved:        2,
			NotRetrievedByState: map[string]int{research.ReadBlocked: 2},
			CopiesRemoved:       1,
			ReviewRejects:       map[string]int{"thin": 2},
			DigestedPages:       8,
			DigestedClaims:      34,
			StageNotes:          []string{"2 works awaiting screening"},
		},
	}

	session, _, err := connect(t, mcpServer(t, Services{
		Labs:           &fakeLabs{},
		LabProtocol:    protoLabs,
		ResearchPRISMA: protoResearch,
	}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// Read-only call returns current protocol and PRISMA funnel.
	res, text := call(t, session, "lab_protocol", map[string]any{"lab": labID}, false)
	if res.IsError {
		t.Fatalf("lab_protocol read error: %s", text)
	}
	for _, want := range []string{
		"# Lab Protocol: RAG Eval Lab (" + labID + ")",
		"What improves faithfulness?",
		"2021–2026",
		"empirical study",
		"marketing blog",
		"Identified: 25 total",
		"Duplicates removed: 3",
		"Screened: 20 (kept=12, maybe=3, excluded=5)",
		"off-topic (4)",
		"included=9, not retrieved=2",
		"8 digested pages, 34 digested claims",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("lab_protocol output missing %q:\n%s", want, text)
		}
	}

	// Partial update changes only specified fields and preserves untouched fields.
	res, text = call(t, session, "lab_protocol", map[string]any{
		"lab":               labID,
		"research_question": "Updated RQ",
		"min_year":          2023,
		"exclusion_criteria": []string{
			"press release",
		},
	}, false)
	if res.IsError {
		t.Fatalf("lab_protocol update error: %s", text)
	}
	if !strings.Contains(text, "Protocol updated.") || !strings.Contains(text, "Updated RQ") || !strings.Contains(text, "2023–2026") {
		t.Errorf("lab_protocol update output unexpected:\n%s", text)
	}
	if protoLabs.protocol.ResearchQuestion != "Updated RQ" || protoLabs.protocol.MinYear != 2023 || protoLabs.protocol.MaxYear != 2026 {
		t.Errorf("protocol not partially updated as expected: %+v", protoLabs.protocol)
	}
	if !slices.Equal(protoLabs.protocol.InclusionCriteria, []string{"empirical study", "English or Russian"}) {
		t.Errorf("untouched inclusion_criteria changed: %+v", protoLabs.protocol.InclusionCriteria)
	}
	if !slices.Equal(protoLabs.protocol.ExclusionCriteria, []string{"press release"}) {
		t.Errorf("exclusion_criteria not replaced: %+v", protoLabs.protocol.ExclusionCriteria)
	}

	// Validation error (min_year > max_year).
	res, text = call(t, session, "lab_protocol", map[string]any{"lab": labID, "min_year": 2027}, false)
	if !res.IsError || !strings.Contains(text, "min_year") {
		t.Errorf("expected invalid year range error, got isError=%v text=%q", res.IsError, text)
	}

	// Unowned / different lab ID returns not found.
	res, text = call(t, session, "lab_protocol", map[string]any{"lab": tid(99)}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Errorf("unowned lab_protocol: isError=%v text=%q", res.IsError, text)
	}

	// Malformed lab ID returns not found.
	res, text = call(t, session, "lab_protocol", map[string]any{"lab": "not-a-uuid"}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Errorf("malformed lab_protocol: isError=%v text=%q", res.IsError, text)
	}

	// Fallback PRISMA via facts when research is nil.
	factSvc := &fakeHarnessFacts{
		graph: facts.EvidenceGraph{
			Digested: 3,
			Stats:    facts.GraphStats{Claims: 7},
		},
	}
	sessionNoRes, _, err := connect(t, mcpServer(t, Services{
		LabProtocol: protoLabs,
		Facts:       factSvc,
	}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	res, text = call(t, sessionNoRes, "lab_protocol", map[string]any{"lab": labID}, false)
	if res.IsError || !strings.Contains(text, "3 digested pages, 7 digested claims") {
		t.Errorf("fallback PRISMA failed: isError=%v text=%s", res.IsError, text)
	}

	// Nil labs service.
	sessionNil, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	res, text = call(t, sessionNil, "lab_protocol", map[string]any{"lab": labID}, false)
	if !res.IsError || !strings.Contains(text, "labs are not available") {
		t.Errorf("nil labs: isError=%v text=%q", res.IsError, text)
	}
}

func TestMCPLabHealthScorecardAndOwnership(t *testing.T) {
	labID := tid(21)
	labSvc := &fakeLabs{}
	diagSvc := &fakeDiagnostics{
		rep: diagnostics.HealthReport{
			Health: diagnostics.CorpusHealth{
				TotalPages:          12,
				IndependentTexts:    8,
				CopyInflationRatio:  1.50,
				TotalClaims:         24,
				SingleSourceClaims:  10,
				ContestedClaims:     2,
				CrossLanguageClaims: 4,
				DomainDiversity: diagnostics.DomainDiversity{
					UniqueDomains:    5,
					ShannonEntropy:   2.10,
					Evenness:         0.90,
					EffectiveDomains: 4.29,
					Gini:             0.22,
					Top1Share:        0.33,
					Top3Share:        0.75,
					TopDomains:       []diagnostics.BucketCount{{Key: "arxiv.org", Count: 4, Share: 0.33}},
				},
				LanguageDiversity: diagnostics.LanguageDiversity{
					UniqueLanguages: 2,
					ShannonEntropy:  0.81,
					Evenness:        0.81,
					Breakdown:       []diagnostics.BucketCount{{Key: "en", Count: 9, Share: 0.75}, {Key: "ru", Count: 3, Share: 0.25}},
				},
				Temporal: diagnostics.TemporalHealth{
					DatedPages:   10,
					UndatedPages: 2,
					UndatedShare: 0.17,
					OldestYear:   2019,
					NewestYear:   2025,
					MedianYear:   2023,
				},
				ReviewAudit: diagnostics.ReviewAudit{
					Kept:             12,
					Rejected:         3,
					Unreviewed:       1,
					RejectedByReason: []diagnostics.BucketCount{{Key: "boilerplate", Count: 3}},
				},
				Warnings: []diagnostics.HealthWarning{
					{Code: "high_single_source", Severity: "medium", Message: "42% of claims rest on one source", Action: "research_more"},
				},
			},
			Fragility: diagnostics.FragilityReport{
				SinglePointOfFailureCount: 2,
				TotalSourcesEvaluated:     12,
				Sources: []diagnostics.SourceFragility{
					{
						URL:            "https://arxiv.org/abs/2501.00001",
						Title:          "Key Benchmark Study",
						Domain:         "arxiv.org",
						ClusterSize:    2,
						SoleClaims:     5,
						TotalClaims:    8,
						SoleHypotheses: 1,
						ArtifactRefs:   2,
						FragilityScore: 21,
						RiskLevel:      "high",
						ImpactSummary:  "Removing this source leaves 5 claims and 1 hypothesis unsupported.",
					},
				},
			},
		},
	}

	session, _, err := connect(t, mcpServer(t, Services{Labs: labSvc, Diagnostics: diagSvc}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	res, text := call(t, session, "lab_health", map[string]any{"lab": labID}, false)
	if res.IsError {
		t.Fatalf("lab_health error: %s", text)
	}
	for _, want := range []string{
		"# Corpus Health:",
		"Pages: 12 | Independent texts: 8 | Copy-inflation ratio: 1.50x",
		"Effective domains (2^H): 4.29",
		"Shannon entropy H: 2.10 bits | Evenness J: 0.90 | Gini concentration: 0.22",
		"arxiv.org (4, 33%)",
		"en (9, 75%), ru (3, 25%)",
		"2019–2025 (median 2023)",
		"boilerplate (3)",
		"[MEDIUM] high_single_source",
		"Single points of failure: 2 of 12 evaluated sources.",
		"[Key Benchmark Study](<https://arxiv.org/abs/2501.00001>) [high, score=21]",
		"sole claims=5/8, sole hypotheses=1, artifact refs=2",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("lab_health missing %q:\n%s", want, text)
		}
	}
	if labSvc.owner != testUser.ID || diagSvc.owner != testUser.ID || diagSvc.lab != labID {
		t.Errorf("ownership/params mismatch: labOwner=%q diagOwner=%q diagLab=%q", labSvc.owner, diagSvc.owner, diagSvc.lab)
	}

	// Unowned lab fails ownership check before hitting diagnostics.
	labSvc.err = labs.ErrNotFound
	res, text = call(t, session, "lab_health", map[string]any{"lab": labID}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Errorf("unowned lab_health: isError=%v text=%q", res.IsError, text)
	}
	labSvc.err = nil

	// Internal diagnostics error is sanitized.
	diagSvc.err = errors.New("pq: deadlock detected")
	res, text = call(t, session, "lab_health", map[string]any{"lab": labID}, false)
	if !res.IsError || strings.Contains(text, "pq") {
		t.Errorf("internal diagnostics error leaked: isError=%v text=%q", res.IsError, text)
	}

	// Nil diagnostics service.
	sessionNil, _, err := connect(t, mcpServer(t, Services{Labs: labSvc}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	res, text = call(t, sessionNil, "lab_health", map[string]any{"lab": labID}, false)
	if !res.IsError || !strings.Contains(text, "diagnostics are not available") {
		t.Errorf("nil diagnostics: isError=%v text=%q", res.IsError, text)
	}
}

func TestMCPClaimProvenanceAndValidation(t *testing.T) {
	labID := tid(31)
	factID := tid(32)
	pub := time.Date(2024, 6, 10, 0, 0, 0, 0, time.UTC)
	newer := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)

	labSvc := &fakeLabs{}
	diagSvc := &fakeDiagnostics{
		chain: diagnostics.ProvenanceChain{
			Claim: diagnostics.ProvenanceClaim{
				FactID:           factID,
				Claim:            "Model X achieves 92% on Benchmark Y",
				About:            "Benchmark Y accuracy",
				Languages:        []string{"en", "ru"},
				IndependentTexts: 2,
				RawPages:         3,
				CrossLanguage:    true,
			},
			SupportCluster: []diagnostics.SupportClusterItem{
				{
					URL:           "https://paper.org/x",
					Title:         "Model X Paper",
					Domain:        "paper.org",
					PublishedAt:   &pub,
					ReviewVerdict: "index",
					Language:      "en",
					Quote:         "Model X reaches 92% accuracy on Benchmark Y.",
					DuplicateURLs: []string{"https://mirror.org/x"},
				},
			},
			Contradictions: []diagnostics.ContradictionItem{
				{
					FactID:           tid(33),
					Claim:            "Independent replication found 81% on Benchmark Y",
					IndependentTexts: 1,
					LatestDate:       &newer,
					Sources: []diagnostics.ContradictionSource{
						{URL: "https://audit.org/y", Title: "Replication Audit", PublishedAt: &newer, Quote: "Our clean run scored 81%."},
					},
				},
			},
			ZombieAlert: &diagnostics.ZombieAlert{
				EchoURL:       "https://blog.org/repost",
				EchoTitle:     "Blog Repost",
				EchoDate:      &newer,
				OriginDate:    &pub,
				ContestedBy:   "Independent replication found 81% on Benchmark Y",
				ContestedDate: &newer,
				Message:       "Older 92% claim echoed after 2025 replication audit.",
			},
			DownstreamImpact: diagnostics.DownstreamImpact{
				Hypotheses: []diagnostics.HypothesisImpact{
					{ID: tid(34), Statement: "Model X leads Benchmark Y", Status: "contested", Stance: "supports"},
				},
				Artifacts: []diagnostics.ArtifactImpact{
					{ArtifactID: tid(35), Title: "Eval Survey", Kind: "report", Version: 2, Sections: []string{"Results"}},
				},
			},
			EpistemicStatus: diagnostics.EpistemicVerdict{
				Status:      diagnostics.EpistemicContested,
				Explanation: "Supported by 2 texts but contradicted by a newer replication.",
			},
		},
	}

	session, _, err := connect(t, mcpServer(t, Services{Labs: labSvc, Diagnostics: diagSvc}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// Query by fact_id.
	res, text := call(t, session, "claim_provenance", map[string]any{"lab": labID, "fact_id": factID}, false)
	if res.IsError {
		t.Fatalf("claim_provenance error: %s", text)
	}
	for _, want := range []string{
		"# Claim Provenance",
		"Model X achieves 92% on Benchmark Y",
		"**contested**",
		"2 independent texts across 3 pages",
		"cross-language",
		"## Zombie Alert",
		"https://mirror.org/x",
		"## Contradictions (1)",
		"Replication Audit",
		"## Downstream Impact",
		"Model X leads Benchmark Y",
		"Eval Survey",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("claim_provenance missing %q:\n%s", want, text)
		}
	}
	if diagSvc.query.FactID != factID {
		t.Errorf("query.FactID = %q, want %q", diagSvc.query.FactID, factID)
	}

	// Query by URL + quote.
	res, text = call(t, session, "claim_provenance", map[string]any{
		"lab":   labID,
		"url":   "https://paper.org/x",
		"quote": "Model X reaches 92%",
	}, false)
	if res.IsError || diagSvc.query.URL != "https://paper.org/x" || diagSvc.query.Quote != "Model X reaches 92%" {
		t.Errorf("url/quote query failed: isError=%v query=%+v text=%s", res.IsError, diagSvc.query, text)
	}

	// Missing both fact_id and url.
	res, text = call(t, session, "claim_provenance", map[string]any{"lab": labID}, false)
	if !res.IsError || !strings.Contains(text, "fact_id or url is required") {
		t.Errorf("missing query params: isError=%v text=%q", res.IsError, text)
	}

	// Malformed fact_id.
	res, text = call(t, session, "claim_provenance", map[string]any{"lab": labID, "fact_id": "bad-id"}, false)
	if !res.IsError || text != diagnostics.ErrNotFound.Error() {
		t.Errorf("malformed fact_id: isError=%v text=%q", res.IsError, text)
	}

	// Unowned lab.
	labSvc.err = labs.ErrNotFound
	res, text = call(t, session, "claim_provenance", map[string]any{"lab": labID, "fact_id": factID}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() {
		t.Errorf("unowned lab: isError=%v text=%q", res.IsError, text)
	}
}

func TestMCPCompareAnswerAndDecomposeQuestion(t *testing.T) {
	labID := tid(41)
	share := 0.25
	labSvc := &fakeLabs{}
	turns := &fakeHarnessTurns{}
	resSvc := &fakeHarnessResearch{
		fits: []research.Fit{{
			Researched: true,
			Subtopics:  []research.SubtopicFit{{Name: "Schedulers", Thin: true, Share: &share, In: 2}},
		}},
	}
	harnessSvc := &fakeHarnessAnswerer{
		compareRes: answer.CompareResult{
			Question: "How do channels work in Go?",
			Baseline: answer.CompareArm{
				Mode:         answer.CompareModeBaseline,
				Answer:       "Raw baseline answer [1].",
				Sources:      []answer.Source{{N: 1, InLab: true, Result: retrieval.Result{URL: "https://go.dev/doc/", Title: "Go Docs"}}},
				Model:        "qwen3",
				DurationMs:   120,
				InputTokens:  300,
				OutputTokens: 60,
			},
			Harness: answer.CompareArm{
				Mode:         answer.CompareModeHarness,
				Answer:       "Harness verified answer [1].",
				Sources:      []answer.Source{{N: 1, InLab: true, Result: retrieval.Result{URL: "https://go.dev/doc/", Title: "Go Docs"}}},
				Model:        "qwen3",
				DurationMs:   240,
				InputTokens:  450,
				OutputTokens: 90,
				Claims: []answer.Claim{
					{Text: "Channels pass values safely", Cites: []int{1}, Verdict: answer.Supported},
				},
				VerifiedClaims:  1,
				SupportedClaims: 1,
				Conflicts: []answer.Conflict{
					{About: "buffering", A: 1, QuoteA: "unbuffered blocks", B: 2, QuoteB: "buffered queues"},
				},
				Abstention: &answer.AbstentionAssessment{Recommend: false},
			},
			Diff: answer.CompareDiff{
				HarnessAbstained:    false,
				VerifiedSupportRate: 1.0,
				ConflictCount:       1,
				BaselineSourceCount: 1,
				HarnessSourceCount:  1,
				LatencyDeltaMs:      120,
				TokenDelta:          180,
				Summary:             "Harness verified 1/1 claims supported (100%), 1 conflict, latency +120ms",
			},
		},
		decomposeRes: answer.DecomposeResult{
			Question:          "Compare Go channels and Rust mpsc",
			Decomposed:        true,
			Answer:            "Go channels support MPMC [1], while Rust mpsc is multi-producer single-consumer [2].",
			PartialAbstention: true,
			Model:             "qwen3",
			Usage:             llm.Usage{InputTokens: 600, OutputTokens: 140},
			DurationMs:        420,
			Hops: []answer.SubHop{
				{Index: 1, Question: "How do Go channels work?", Status: answer.HopSupported, Answer: "Go channels are MPMC [1].", VerifiedCount: 1, SupportedCount: 1, DurationMs: 140},
				{Index: 2, Question: "How does Rust mpsc work?", Status: answer.HopContested, Answer: "Rust mpsc is MPSC [2].", VerifiedCount: 2, SupportedCount: 1, ConflictCount: 1, DurationMs: 150},
				{Index: 3, Question: "Which is faster in 2026 benchmarks?", Status: answer.HopInsufficient, Answer: "Insufficient evidence.", Abstention: &answer.AbstentionAssessment{Recommend: true, Reasons: []string{"weak_relevance"}}, DurationMs: 130},
			},
			Sources: []answer.Source{
				{N: 1, InLab: true, Result: retrieval.Result{URL: "https://go.dev/doc/", Title: "Go Docs"}},
				{N: 2, InLab: false, Result: retrieval.Result{URL: "https://doc.rust-lang.org/std/sync/mpsc/", Title: "Rust mpsc"}},
			},
		},
	}

	session, _, err := connect(t, mcpServer(t, Services{
		Labs:          labSvc,
		Research:      resSvc,
		HarnessAnswer: harnessSvc,
		Turns:         turns,
	}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	// compare_answer: default lab_only=true.
	res, text := call(t, session, "compare_answer", map[string]any{
		"lab":      labID,
		"question": "How do channels work in Go?",
	}, false)
	if res.IsError {
		t.Fatalf("compare_answer error: %s", text)
	}
	for _, want := range []string{
		"# Raw RAG vs Arachne Harness",
		"Verified support rate: 100%",
		"Latency delta: +120ms | Token delta: +180",
		"## Baseline (Raw RAG)",
		"Raw baseline answer [1].",
		"## Arachne Harness",
		"Harness verified answer [1].",
		"Checked 1 claim against what they cite: 1 supported.",
		"Sources that disagree:",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("compare_answer missing %q:\n%s", want, text)
		}
	}
	if !harnessSvc.gotReq.LabOnly || harnessSvc.gotLabID != labID || harnessSvc.gotUser.ID != testUser.ID || harnessSvc.gotReq.OwnerID != testUser.ID {
		t.Errorf("compare context mismatch: labOnly=%v labID=%q user=%q owner=%q", harnessSvc.gotReq.LabOnly, harnessSvc.gotLabID, harnessSvc.gotUser.ID, harnessSvc.gotReq.OwnerID)
	}
	if harnessSvc.gotReq.Note == "" {
		t.Errorf("expected thin coverage note to be propagated")
	}
	if turns.held != 1 || turns.released != 1 {
		t.Errorf("turns not balanced: held=%d released=%d", turns.held, turns.released)
	}

	// compare_answer: explicit lab_only=false.
	res, text = call(t, session, "compare_answer", map[string]any{
		"lab":      labID,
		"question": "How do channels work in Go?",
		"lab_only": false,
	}, false)
	if res.IsError || harnessSvc.gotReq.LabOnly {
		t.Errorf("explicit lab_only=false failed: isError=%v labOnly=%v text=%s", res.IsError, harnessSvc.gotReq.LabOnly, text)
	}

	// decompose_question: multi-hop output + partial abstention + statuses.
	res, text = call(t, session, "decompose_question", map[string]any{
		"lab":      labID,
		"question": "Compare Go channels and Rust mpsc",
	}, false)
	if res.IsError {
		t.Fatalf("decompose_question error: %s", text)
	}
	for _, want := range []string{
		"# Multi-Hop Decomposition",
		"decomposed into 3 hops",
		"Partial abstention",
		"## Synthesized Answer",
		"### Hop 1 [supported]: How do Go channels work?",
		"### Hop 2 [contested]: How does Rust mpsc work?",
		"### Hop 3 [insufficient]: Which is faster in 2026 benchmarks?",
		"Abstain recommended: weak_relevance",
		"## Merged Sources",
		"[2] Rust mpsc <https://doc.rust-lang.org/std/sync/mpsc/> (shared index)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("decompose_question missing %q:\n%s", want, text)
		}
	}
	if !harnessSvc.gotReq.LabOnly || harnessSvc.gotLabID != labID {
		t.Errorf("decompose context mismatch: labOnly=%v labID=%q", harnessSvc.gotReq.LabOnly, harnessSvc.gotLabID)
	}
	if turns.held != 3 || turns.released != 3 {
		t.Errorf("turns not balanced after 3 calls: held=%d released=%d", turns.held, turns.released)
	}

	// Empty question validation fails without holding the model gate.
	res, text = call(t, session, "compare_answer", map[string]any{"lab": labID, "question": "   "}, false)
	if !res.IsError || !strings.Contains(text, "question is required") || turns.held != 3 {
		t.Errorf("empty question: isError=%v text=%q held=%d", res.IsError, text, turns.held)
	}

	// Unowned lab fails cleanly and releases turn hold.
	labSvc.err = labs.ErrNotFound
	res, text = call(t, session, "decompose_question", map[string]any{"lab": labID, "question": "A vs B"}, false)
	if !res.IsError || text != labs.ErrNotFound.Error() || turns.held != 4 || turns.released != 4 {
		t.Errorf("unowned lab decompose: isError=%v text=%q held=%d released=%d", res.IsError, text, turns.held, turns.released)
	}
	labSvc.err = nil

	// Nil harness service returns 503-equivalent error.
	sessionNil, _, err := connect(t, mcpServer(t, Services{Labs: labSvc}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	res, text = call(t, sessionNil, "compare_answer", map[string]any{"lab": labID, "question": "Q"}, false)
	if !res.IsError || !strings.Contains(text, "answering is not configured") {
		t.Errorf("nil harness: isError=%v text=%q", res.IsError, text)
	}
}
