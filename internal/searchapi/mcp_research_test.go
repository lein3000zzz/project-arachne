package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/facts"
	"web-crawler/internal/hypotheses"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/matrices"
)

type tokenMapAuth struct {
	fakeAuth
	tokens map[string]auth.User
}

func (m *tokenMapAuth) AuthenticateToken(_ context.Context, token string) (auth.User, error) {
	if u, ok := m.tokens[token]; ok {
		return u, nil
	}

	return auth.User{}, auth.ErrUnauthenticated
}

type fakeGraphFacts struct {
	owner  string
	lab    string
	calls  int
	graph  facts.EvidenceGraph
	owners map[string]string // labID -> ownerID for isolation checks
	err    error
}

func (f *fakeGraphFacts) Ledger(_ context.Context, _, _ string) (facts.Ledger, error) {
	return facts.Ledger{}, f.err
}

func (f *fakeGraphFacts) Find(_ context.Context, _, _ string, _ facts.FactQuery) (facts.Found, error) {
	return facts.Found{}, f.err
}

func (f *fakeGraphFacts) Changes(_ context.Context, _, _ string, _ time.Time) (facts.Changes, error) {
	return facts.Changes{}, f.err
}

func (f *fakeGraphFacts) EvidenceGraph(_ context.Context, ownerID, labID string) (facts.EvidenceGraph, error) {
	f.calls++
	f.owner, f.lab = ownerID, labID

	if f.err != nil {
		return facts.EvidenceGraph{}, f.err
	}

	if wantOwner, ok := f.owners[labID]; ok && wantOwner != ownerID {
		return facts.EvidenceGraph{}, labs.ErrNotFound
	}

	return f.graph, nil
}

type fakeMCPMatrices struct {
	owner        string
	lab          string
	title        string
	prompt       string
	columns      []matrices.Column
	suggestCalls int
	buildCalls   int
	listCalls    int
	getCalls     int
	suggested    []matrices.Column
	list         []matrices.Matrix
	byID         map[string]matrices.Matrix
	labOwners    map[string]string
	suggestErr   error
	err          error
}

func (f *fakeMCPMatrices) SuggestColumns(_ context.Context, ownerID, labID, prompt string) ([]matrices.Column, error) {
	f.suggestCalls++
	f.owner, f.lab, f.prompt = ownerID, labID, prompt

	if f.suggestErr != nil {
		return nil, f.suggestErr
	}

	if f.err != nil {
		return nil, f.err
	}

	if wantOwner, ok := f.labOwners[labID]; ok && wantOwner != ownerID {
		return nil, labs.ErrNotFound
	}

	return f.suggested, nil
}

func (f *fakeMCPMatrices) Build(_ context.Context, ownerID, labID, title, prompt string, columns []matrices.Column) (matrices.Matrix, error) {
	f.buildCalls++
	f.owner, f.lab, f.title, f.prompt, f.columns = ownerID, labID, title, prompt, columns

	if f.err != nil {
		return matrices.Matrix{}, f.err
	}

	if wantOwner, ok := f.labOwners[labID]; ok && wantOwner != ownerID {
		return matrices.Matrix{}, labs.ErrNotFound
	}

	resolvedTitle := title
	if resolvedTitle == "" {
		resolvedTitle = "Evidence Matrix"
	}

	return matrices.Matrix{
		ID:      tid(91),
		LabID:   labID,
		OwnerID: ownerID,
		Title:   resolvedTitle,
		Prompt:  prompt,
		Columns: columns,
		Rows:    []matrices.Row{},
		Status:  matrices.StatusRunning,
	}, nil
}

func (f *fakeMCPMatrices) List(_ context.Context, ownerID, labID string) ([]matrices.Matrix, error) {
	f.listCalls++
	f.owner, f.lab = ownerID, labID

	if f.err != nil {
		return nil, f.err
	}

	if wantOwner, ok := f.labOwners[labID]; ok && wantOwner != ownerID {
		return nil, labs.ErrNotFound
	}

	return f.list, nil
}

func (f *fakeMCPMatrices) Get(_ context.Context, ownerID, id string) (matrices.Matrix, error) {
	f.getCalls++
	f.owner = ownerID

	if f.err != nil {
		return matrices.Matrix{}, f.err
	}

	m, ok := f.byID[id]
	if !ok || (m.OwnerID != "" && m.OwnerID != ownerID) {
		return matrices.Matrix{}, matrices.ErrNotFound
	}

	return m, nil
}

func (f *fakeMCPMatrices) Delete(_ context.Context, _, _ string) error {
	return f.err
}

func sampleEvidenceGraph() facts.EvidenceGraph {
	d2022 := time.Date(2022, 3, 10, 0, 0, 0, 0, time.UTC)
	d2024 := time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC)
	d2025 := time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC)

	return facts.EvidenceGraph{
		Pages:    6,
		Digested: 5,
		Waiting:  1,
		Claims: []facts.GraphClaim{
			{
				ID:          "c-contested",
				Claim:       "Model X scores 82% on MMLU.",
				Agree:       1,
				Pages:       2,
				Contested:   true,
				EchoChamber: true,
				Statements: []facts.LabFact{
					{Claim: "Model X scores 82% on MMLU.", Quote: "Model X reached 82% on MMLU.", URL: "https://blog.example/orig", Title: "Original Post", Published: &d2022},
					{Claim: "Model X scores 82% on MMLU.", Quote: "Model X reached 82% on MMLU.", URL: "https://mirror.example/copy", Title: "Mirror Post", Published: &d2025},
				},
			},
			{
				ID:           "c-rebuttal",
				Claim:        "Model X scores 71% after decontamination.",
				Agree:        1,
				Pages:        1,
				Contested:    true,
				SingleSource: true,
				Statements: []facts.LabFact{
					{Claim: "Model X scores 71% after decontamination.", Quote: "After removing leaked items, accuracy fell to 71%.", URL: "https://audit.example/paper", Title: "Audit Paper", Published: &d2024},
				},
			},
			{
				ID:            "c-crosslang",
				Claim:         "Battery packs dropped below $100/kWh.",
				Agree:         2,
				Pages:         2,
				CrossLanguage: true,
				Languages:     []string{"en", "ru"},
				Statements: []facts.LabFact{
					{Claim: "Battery packs dropped below $100/kWh.", Quote: "Average pack prices fell to $97/kWh.", URL: "https://energy.example/en", Title: "Energy Report", Published: &d2024},
					{Claim: "Цены на батареи упали ниже $100/кВтч.", Quote: "Средняя цена батарей опустилась до $97/кВтч.", URL: "https://energy.example/ru", Title: "Отчет по батареям", Published: &d2024},
				},
			},
		},
		Sources: []facts.GraphSource{
			{URL: "https://blog.example/orig", Title: "Original Post", Host: "blog.example", Published: &d2022, Cluster: 0, ClusterSize: 2, FactCount: 1},
			{URL: "https://mirror.example/copy", Title: "Mirror Post", Host: "mirror.example", Published: &d2025, Cluster: 0, ClusterSize: 2, FactCount: 1},
			{URL: "https://audit.example/paper", Title: "Audit Paper", Host: "audit.example", Published: &d2024, Cluster: 1, ClusterSize: 1, FactCount: 1},
			{URL: "https://energy.example/en", Title: "Energy Report", Host: "energy.example", Published: &d2024, Cluster: 2, ClusterSize: 1, FactCount: 1},
			{URL: "https://energy.example/ru", Title: "Отчет по батареям", Host: "energy.example", Published: &d2024, Cluster: 3, ClusterSize: 1, FactCount: 1},
		},
		Edges: []facts.GraphEdge{
			{From: "https://blog.example/orig", To: "c-contested", Kind: facts.EdgeSupports},
			{From: "https://mirror.example/copy", To: "c-contested", Kind: facts.EdgeSupports},
			{From: "https://audit.example/paper", To: "c-rebuttal", Kind: facts.EdgeSupports},
			{From: "c-contested", To: "c-rebuttal", Kind: facts.EdgeContradicts},
			{From: "https://blog.example/orig", To: "https://mirror.example/copy", Kind: facts.EdgeCopy},
		},
		Zombies: []facts.ZombieClaim{
			{
				ClaimID:       "c-contested",
				Claim:         "Model X scores 82% on MMLU.",
				EchoURL:       "https://mirror.example/copy",
				EchoTitle:     "Mirror Post",
				EchoDate:      &d2025,
				OriginDate:    &d2022,
				ContestedBy:   "Model X scores 71% after decontamination.",
				ContestedDate: &d2024,
			},
		},
		Stats: facts.GraphStats{
			Claims:          3,
			Sources:         5,
			SupportEdges:    5,
			ContradictEdges: 1,
			CopyClusters:    1,
			EchoChambers:    1,
			SingleSource:    1,
			CrossLanguage:   1,
			ZombieClaims:    1,
		},
	}
}

func TestMCPEvidenceGraph(t *testing.T) {
	labID := tid(41)
	otherUser := auth.User{ID: tid(2), Username: "bob"}
	otherToken := "arachne_bob-token"

	fg := &fakeGraphFacts{
		graph:  sampleEvidenceGraph(),
		owners: map[string]string{labID: testUser.ID},
	}
	authSvc := &tokenMapAuth{tokens: map[string]auth.User{
		testToken:  testUser,
		otherToken: otherUser,
	}}

	srv := mcpServer(t, Services{Auth: authSvc, Facts: fg})
	alice, _, err := connect(t, srv, testToken)
	if err != nil {
		t.Fatal(err)
	}
	bob, _, err := connect(t, srv, otherToken)
	if err != nil {
		t.Fatal(err)
	}

	// Default focus ("all") includes stats header, claims, copy clusters, and zombies.
	res, text := call(t, alice, "evidence_graph", map[string]any{"lab": labID}, false)
	if res.IsError {
		t.Fatalf("evidence_graph all: %s", text)
	}
	if fg.owner != testUser.ID || fg.lab != labID {
		t.Errorf("got owner=%q lab=%q", fg.owner, fg.lab)
	}

	for _, want := range []string{
		"Digested: 5 of 6 pages (1 waiting)",
		"Claims: 3 | Sources: 5 | Contradictions: 1 | Copy clusters: 1 | Echo chambers: 1 | Single-source: 1 | Cross-language: 1 | Zombie claims: 1",
		"## Claims (3)",
		`Model X scores 82% on MMLU.`,
		`"Model X reached 82% on MMLU." — [Original Post](<https://blog.example/orig>) (2022-03-10)`,
		"Contradicts: Model X scores 71% after decontamination.",
		"## Copy clusters (1)",
		"Cluster 1 (2 pages): [Original Post](<https://blog.example/orig>) (2022-03-10), [Mirror Post](<https://mirror.example/copy>) (2025-01-15)",
		"## Zombie claims (1)",
		"Echoed by [Mirror Post](<https://mirror.example/copy>) (2025-01-15), originated 2022-03-10",
		"Contested by: Model X scores 71% after decontamination. (2024-05-01)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("all focus missing %q:\n%s", want, text)
		}
	}

	// Focus modes filter to the requested subset.
	focusCases := []struct {
		focus      string
		want       []string
		wantAbsent []string
	}{
		{
			focus:      "contested",
			want:       []string{"## Contested claims (2)", "Model X scores 82% on MMLU.", "Model X scores 71% after decontamination."},
			wantAbsent: []string{"Battery packs dropped below $100/kWh.", "## Copy clusters", "## Zombie claims"},
		},
		{
			focus:      "echo_chambers",
			want:       []string{"## Echo-chamber claims (1)", "Model X scores 82% on MMLU.", "## Copy clusters (1)"},
			wantAbsent: []string{"Battery packs dropped below $100/kWh.", "## Zombie claims"},
		},
		{
			focus:      "single_source",
			want:       []string{"## Single-source claims (1)", "Model X scores 71% after decontamination."},
			wantAbsent: []string{"Battery packs dropped below $100/kWh.", "Original Post", "## Copy clusters"},
		},
		{
			focus:      "cross_language",
			want:       []string{"## Cross-language claims (1)", "Battery packs dropped below $100/kWh.", "cross-language: en+ru"},
			wantAbsent: []string{"Model X scores 82% on MMLU.", "## Copy clusters"},
		},
		{
			focus:      "zombies",
			want:       []string{"## Zombie claims (1)", "Model X scores 82% on MMLU.", "Echoed by [Mirror Post](<https://mirror.example/copy>)"},
			wantAbsent: []string{"## Claims", "## Copy clusters", "Battery packs dropped below $100/kWh."},
		},
	}

	for _, tc := range focusCases {
		res, text := call(t, alice, "evidence_graph", map[string]any{"lab": labID, "focus": tc.focus}, false)
		if res.IsError {
			t.Fatalf("focus=%s error: %s", tc.focus, text)
		}
		for _, w := range tc.want {
			if !strings.Contains(text, w) {
				t.Errorf("focus=%s missing %q:\n%s", tc.focus, w, text)
			}
		}
		for _, a := range tc.wantAbsent {
			if strings.Contains(text, a) {
				t.Errorf("focus=%s unexpectedly contains %q:\n%s", tc.focus, a, text)
			}
		}
	}

	// Owner isolation: bob cannot inspect alice's lab graph.
	if res, text := call(t, bob, "evidence_graph", map[string]any{"lab": labID}, false); !res.IsError ||
		!strings.Contains(text, labs.ErrNotFound.Error()) {
		t.Errorf("bob reading alice's graph: isErr=%v text=%s", res.IsError, text)
	}

	// Validation errors do not hit service.
	callsBefore := fg.calls
	if res, text := call(t, alice, "evidence_graph", map[string]any{"lab": labID, "focus": "bogus"}, false); !res.IsError ||
		!strings.Contains(text, "focus must be") {
		t.Errorf("invalid focus: isErr=%v text=%s", res.IsError, text)
	}
	if res, text := call(t, alice, "evidence_graph", map[string]any{"lab": "not-a-uuid"}, false); !res.IsError ||
		!strings.Contains(text, labs.ErrNotFound.Error()) {
		t.Errorf("malformed lab id: isErr=%v text=%s", res.IsError, text)
	}
	if fg.calls != callsBefore {
		t.Errorf("invalid calls invoked service %d extra times", fg.calls-callsBefore)
	}

	// Empty graph messages across focuses.
	fg.graph = facts.EvidenceGraph{}
	for _, tc := range []struct {
		focus string
		want  string
	}{
		{"all", "No digested claims in this lab yet."},
		{"contested", "No contested claims found."},
		{"echo_chambers", "No echo-chamber claims or copy clusters found."},
		{"single_source", "No single-source claims found."},
		{"cross_language", "No cross-language claims found."},
		{"zombies", "No zombie claims found."},
	} {
		res, text := call(t, alice, "evidence_graph", map[string]any{"lab": labID, "focus": tc.focus}, false)
		if res.IsError || !strings.Contains(text, tc.want) {
			t.Errorf("empty focus=%s: isErr=%v text=%s", tc.focus, res.IsError, text)
		}
	}

	// Internal error sanitized.
	fg.err = errors.New("pq: connection refused")
	if res, text := call(t, alice, "evidence_graph", map[string]any{"lab": labID}, false); !res.IsError ||
		strings.Contains(text, "pq:") {
		t.Errorf("internal error leaked: isErr=%v text=%s", res.IsError, text)
	}

	// Unavailable facts service.
	noSvc, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	if res, text := call(t, noSvc, "evidence_graph", map[string]any{"lab": labID}, false); !res.IsError ||
		!strings.Contains(text, "facts are not kept") {
		t.Errorf("nil facts: isErr=%v text=%s", res.IsError, text)
	}
}

func TestMCPHypothesesTools(t *testing.T) {
	labID, hypID := tid(51), tid(52)
	evalAt := time.Date(2026, 12, 19, 17, 0, 0, 0, time.UTC)
	pub := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	otherUser := auth.User{ID: tid(2), Username: "bob"}
	otherToken := "arachne_bob-token"

	evaluated := hypotheses.Hypothesis{
		ID:          hypID,
		LabID:       labID,
		OwnerID:     testUser.ID,
		Statement:   "Battery packs fell below $100/kWh",
		Notes:       "Check 2025 reports",
		Status:      hypotheses.StatusSupported,
		EvaluatedAt: &evalAt,
		Dossier: &hypotheses.Dossier{
			Summary: "Two independent reports confirm pack prices fell below $100/kWh.",
			Supports: []hypotheses.EvidenceItem{
				{
					FactID:        "f1",
					Claim:         "Pack prices hit $97/kWh",
					Quote:         "Average battery pack prices dropped to $97/kWh in 2025.",
					URL:           "https://energy.example/2025",
					Title:         "Energy Survey 2025",
					Published:     &pub,
					Agree:         2,
					CrossLanguage: true,
					Languages:     []string{"en", "ru"},
					Stance:        hypotheses.StanceSupports,
					Reason:        "Directly confirms sub-$100 pricing.",
				},
			},
			Gaps: []string{"No LFP vs NMC breakdown"},
			Health: hypotheses.Health{
				SupportingTexts:      2,
				ChallengingTexts:     0,
				NuancingTexts:        1,
				CrossLanguageSupport: true,
				FactsChecked:         4,
			},
			Model: "qwen3:4b-instruct",
		},
	}

	openHyp := hypotheses.Hypothesis{
		ID:        tid(53),
		LabID:     labID,
		OwnerID:   testUser.ID,
		Statement: "Solid-state reaches mass production by 2027",
		Notes:     "",
		Status:    hypotheses.StatusOpen,
	}

	fh := &fakeHypotheses{
		list: []hypotheses.Hypothesis{evaluated, openHyp},
		item: evaluated,
	}
	turns := &fakeTurns{}
	authSvc := &tokenMapAuth{tokens: map[string]auth.User{
		testToken:  testUser,
		otherToken: otherUser,
	}}

	srv := mcpServer(t, Services{Auth: authSvc, Hypotheses: fh, Turns: turns})
	alice, _, err := connect(t, srv, testToken)
	if err != nil {
		t.Fatal(err)
	}
	bob, _, err := connect(t, srv, otherToken)
	if err != nil {
		t.Fatal(err)
	}

	// list_hypotheses returns both evaluated (with health) and unevaluated (without health).
	res, text := call(t, alice, "list_hypotheses", map[string]any{"lab": labID}, false)
	if res.IsError {
		t.Fatalf("list_hypotheses error: %s", text)
	}
	if fh.owner != testUser.ID || fh.labID != labID {
		t.Errorf("list got owner=%q lab=%q", fh.owner, fh.labID)
	}

	var listed listHypothesesOutput
	if err := json.Unmarshal([]byte(text), &listed); err != nil {
		t.Fatalf("decode list_hypotheses: %v (%s)", err, text)
	}
	if len(listed.Hypotheses) != 2 {
		t.Fatalf("len(hypotheses) = %d, want 2", len(listed.Hypotheses))
	}
	if listed.Hypotheses[0].ID != hypID || listed.Hypotheses[0].Status != hypotheses.StatusSupported ||
		listed.Hypotheses[0].EvaluatedAt == nil || listed.Hypotheses[0].Health == nil ||
		listed.Hypotheses[0].Health.SupportingTexts != 2 || listed.Hypotheses[0].Health.NuancingTexts != 1 ||
		listed.Hypotheses[0].Health.FactsChecked != 4 || !listed.Hypotheses[0].Health.CrossLanguageSupport {
		t.Errorf("evaluated item = %+v", listed.Hypotheses[0])
	}
	if listed.Hypotheses[1].ID != openHyp.ID || listed.Hypotheses[1].EvaluatedAt != nil || listed.Hypotheses[1].Health != nil {
		t.Errorf("open item = %+v", listed.Hypotheses[1])
	}

	// create_hypothesis trims input and returns id, statement, status.
	fh.item = hypotheses.Hypothesis{}
	res, text = call(t, alice, "create_hypothesis", map[string]any{
		"lab":       labID,
		"statement": "  Fusion nets power by 2035  ",
		"notes":     "  Q > 1  ",
	}, false)
	if res.IsError {
		t.Fatalf("create_hypothesis error: %s", text)
	}
	if fh.owner != testUser.ID || fh.labID != labID || fh.statement != "Fusion nets power by 2035" || fh.notes != "Q > 1" {
		t.Errorf("create got owner=%q lab=%q statement=%q notes=%q", fh.owner, fh.labID, fh.statement, fh.notes)
	}

	var created createHypothesisOutput
	if err := json.Unmarshal([]byte(text), &created); err != nil {
		t.Fatalf("decode create_hypothesis: %v (%s)", err, text)
	}
	if created.ID != tid(81) || created.Statement != "Fusion nets power by 2035" || created.Status != hypotheses.StatusOpen {
		t.Errorf("created = %+v", created)
	}

	// evaluate_hypothesis holds turns and returns rendered Markdown dossier.
	fh.item = evaluated
	res, text = call(t, alice, "evaluate_hypothesis", map[string]any{"lab": labID, "hypothesis": hypID}, false)
	if res.IsError {
		t.Fatalf("evaluate_hypothesis error: %s", text)
	}
	if fh.owner != testUser.ID || fh.labID != labID || fh.id != hypID {
		t.Errorf("evaluate got owner=%q lab=%q id=%q", fh.owner, fh.labID, fh.id)
	}
	if held, released := turns.counts(); held != 1 || released != 1 {
		t.Errorf("turns held=%d released=%d, want 1/1", held, released)
	}
	for _, want := range []string{
		"# Hypothesis: Battery packs fell below $100/kWh",
		"- **Status:** supported",
		"## Evidence Health",
		"- **Supporting independent texts:** 2 (cross-language)",
		"Pack prices hit $97/kWh",
		`"Average battery pack prices dropped to $97/kWh in 2025."`,
		"Energy Survey 2025",
		"## Next Gaps",
		"No LFP vs NMC breakdown",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("evaluate dossier missing %q:\n%s", want, text)
		}
	}

	// Validation errors do not invoke service.
	callsBefore := fh.calls
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"list_hypotheses", map[string]any{"lab": "bad-id"}},
		{"create_hypothesis", map[string]any{"lab": "bad-id", "statement": "x"}},
		{"create_hypothesis", map[string]any{"lab": labID, "statement": "   "}},
		{"evaluate_hypothesis", map[string]any{"lab": "bad-id", "hypothesis": hypID}},
		{"evaluate_hypothesis", map[string]any{"lab": labID, "hypothesis": "bad-id"}},
	} {
		if res, text := call(t, alice, tc.tool, tc.args, false); !res.IsError {
			t.Errorf("%s %v: expected error, got %s", tc.tool, tc.args, text)
		}
	}
	if fh.calls != callsBefore {
		t.Errorf("invalid inputs called service %d extra times", fh.calls-callsBefore)
	}

	// Owner isolation / not-found and error mapping.
	fh.err = labs.ErrNotFound
	if res, text := call(t, bob, "list_hypotheses", map[string]any{"lab": labID}, false); !res.IsError ||
		fh.owner != otherUser.ID || !strings.Contains(text, labs.ErrNotFound.Error()) {
		t.Errorf("bob list: isErr=%v owner=%q text=%s", res.IsError, fh.owner, text)
	}

	for _, tc := range []struct {
		err      error
		wantText string
	}{
		{hypotheses.ErrNotFound, hypotheses.ErrNotFound.Error()},
		{hypotheses.ErrInvalid, hypotheses.ErrInvalid.Error()},
		{hypotheses.ErrUnavailable, hypotheses.ErrUnavailable.Error()},
		{llm.ErrNoModel, llm.ErrNoModel.Error()},
		{context.DeadlineExceeded, "timed out"},
	} {
		fh.err = tc.err
		if res, text := call(t, alice, "evaluate_hypothesis", map[string]any{"lab": labID, "hypothesis": hypID}, false); !res.IsError ||
			!strings.Contains(text, tc.wantText) {
			t.Errorf("err %v: isErr=%v text=%s", tc.err, res.IsError, text)
		}
	}

	fh.err = errors.New("pq: secret db failure")
	if res, text := call(t, alice, "evaluate_hypothesis", map[string]any{"lab": labID, "hypothesis": hypID}, false); !res.IsError ||
		strings.Contains(text, "pq:") || !strings.Contains(text, "hypothesis request failed") {
		t.Errorf("internal error leaked: isErr=%v text=%s", res.IsError, text)
	}

	// Unavailable hypotheses service.
	noSvc, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"list_hypotheses", map[string]any{"lab": labID}},
		{"create_hypothesis", map[string]any{"lab": labID, "statement": "x"}},
		{"evaluate_hypothesis", map[string]any{"lab": labID, "hypothesis": hypID}},
	} {
		if res, text := call(t, noSvc, tc.tool, tc.args, false); !res.IsError || !strings.Contains(text, "not available") {
			t.Errorf("nil service %s: isErr=%v text=%s", tc.tool, res.IsError, text)
		}
	}
}

func TestMCPMatrixTools(t *testing.T) {
	labID := tid(61)
	doneID, runID, failID := tid(62), tid(63), tid(64)
	createdAt := time.Date(2026, 12, 19, 15, 30, 0, 0, time.UTC)
	otherUser := auth.User{ID: tid(2), Username: "bob"}
	otherToken := "arachne_bob-token"

	doneMat := sampleMatrix(doneID, labID, testUser.ID)
	doneMat.CreatedAt = createdAt

	runMat := matrices.Matrix{
		ID:        runID,
		LabID:     labID,
		OwnerID:   testUser.ID,
		Title:     "Benchmarks",
		Columns:   []matrices.Column{{Key: "latency", Name: "Latency"}, {Key: "memory", Name: "Memory"}},
		Rows:      []matrices.Row{{URL: "https://a.example/"}},
		Status:    matrices.StatusRunning,
		CreatedAt: createdAt,
	}

	failMat := matrices.Matrix{
		ID:        failID,
		LabID:     labID,
		OwnerID:   testUser.ID,
		Title:     "Broken Matrix",
		Status:    matrices.StatusFailed,
		Error:     "model returned invalid JSON",
		CreatedAt: createdAt,
	}

	fm := &fakeMCPMatrices{
		suggested: []matrices.Column{
			{Key: "method", Name: "Method", Description: "Core technique"},
			{Key: "score", Name: "Score", Description: "Benchmark result"},
		},
		list: []matrices.Matrix{doneMat, runMat},
		byID: map[string]matrices.Matrix{
			doneID: doneMat,
			runID:  runMat,
			failID: failMat,
		},
		labOwners: map[string]string{labID: testUser.ID},
	}
	authSvc := &tokenMapAuth{tokens: map[string]auth.User{
		testToken:  testUser,
		otherToken: otherUser,
	}}

	srv := mcpServer(t, Services{Auth: authSvc, Matrices: fm})
	alice, _, err := connect(t, srv, testToken)
	if err != nil {
		t.Fatal(err)
	}
	bob, _, err := connect(t, srv, otherToken)
	if err != nil {
		t.Fatal(err)
	}

	// list_matrices returns summaries with counts.
	res, text := call(t, alice, "list_matrices", map[string]any{"lab": labID}, false)
	if res.IsError {
		t.Fatalf("list_matrices error: %s", text)
	}
	var listed listMatricesOutput
	if err := json.Unmarshal([]byte(text), &listed); err != nil {
		t.Fatalf("decode list_matrices: %v (%s)", err, text)
	}
	if len(listed.Matrices) != 2 || listed.Matrices[0].ID != doneID || listed.Matrices[0].Title != "Runtime Comparison" ||
		listed.Matrices[0].Status != matrices.StatusDone || listed.Matrices[0].ColumnsCount != 1 || listed.Matrices[0].RowsCount != 1 ||
		!listed.Matrices[0].CreatedAt.Equal(createdAt) {
		t.Errorf("listed = %+v", listed.Matrices)
	}
	if listed.Matrices[1].ID != runID || listed.Matrices[1].Status != matrices.StatusRunning || listed.Matrices[1].ColumnsCount != 2 {
		t.Errorf("second matrix = %+v", listed.Matrices[1])
	}

	// build_matrix with explicit columns (including omitted key) does not call SuggestColumns.
	res, text = call(t, alice, "build_matrix", map[string]any{
		"lab":    labID,
		"title":  "Runtime Stacks",
		"prompt": "Compare initial stack sizes",
		"columns": []map[string]any{
			{"name": "Stack Size", "description": "Initial goroutine or thread stack"},
		},
	}, false)
	if res.IsError {
		t.Fatalf("build_matrix explicit error: %s", text)
	}
	if fm.suggestCalls != 0 || fm.buildCalls != 1 || fm.title != "Runtime Stacks" || len(fm.columns) != 1 || fm.columns[0].Name != "Stack Size" {
		t.Errorf("explicit build: suggest=%d build=%d title=%q cols=%+v", fm.suggestCalls, fm.buildCalls, fm.title, fm.columns)
	}

	var built buildMatrixOutput
	if err := json.Unmarshal([]byte(text), &built); err != nil {
		t.Fatalf("decode build_matrix: %v (%s)", err, text)
	}
	if built.ID != tid(91) || built.Title != "Runtime Stacks" || built.Status != matrices.StatusRunning || len(built.Columns) != 1 {
		t.Errorf("built = %+v", built)
	}

	// build_matrix with columns omitted calls SuggestColumns first, then Build.
	res, text = call(t, alice, "build_matrix", map[string]any{
		"lab":    labID,
		"prompt": "Compare paper methods and scores",
	}, false)
	if res.IsError {
		t.Fatalf("build_matrix auto-suggest error: %s", text)
	}
	if fm.suggestCalls != 1 || fm.buildCalls != 2 || len(fm.columns) != 2 || fm.columns[0].Key != "method" || fm.columns[1].Key != "score" {
		t.Errorf("auto-suggest build: suggest=%d build=%d cols=%+v", fm.suggestCalls, fm.buildCalls, fm.columns)
	}
	if err := json.Unmarshal([]byte(text), &built); err != nil || len(built.Columns) != 2 {
		t.Errorf("decoded auto-suggest = %+v, err=%v", built, err)
	}

	// SuggestColumns failure aborts before Build.
	fm.suggestErr = llm.ErrNoModel
	if res, text := call(t, alice, "build_matrix", map[string]any{"lab": labID, "prompt": "p"}, false); !res.IsError ||
		!strings.Contains(text, llm.ErrNoModel.Error()) {
		t.Errorf("suggest error: isErr=%v text=%s", res.IsError, text)
	}
	if fm.buildCalls != 2 {
		t.Errorf("Build called despite SuggestColumns failure: %d", fm.buildCalls)
	}
	fm.suggestErr = nil

	// read_matrix: running, failed, and done (md default, md explicit, csv, tex).
	res, text = call(t, alice, "read_matrix", map[string]any{"matrix": runID}, false)
	if res.IsError || !strings.Contains(text, `Matrix "Benchmarks"`) || !strings.Contains(text, "still being built") ||
		!strings.Contains(text, "2 columns, 1 row") {
		t.Errorf("running matrix: isErr=%v text=%s", res.IsError, text)
	}

	res, text = call(t, alice, "read_matrix", map[string]any{"matrix": failID}, false)
	if res.IsError || !strings.Contains(text, `Matrix "Broken Matrix"`) || !strings.Contains(text, "failed: model returned invalid JSON") {
		t.Errorf("failed matrix: isErr=%v text=%s", res.IsError, text)
	}

	for _, tc := range []struct {
		args map[string]any
		want []string
	}{
		{map[string]any{"matrix": doneID}, []string{"# Runtime Comparison", "| Source | Stack Size |", "2 KB", "#:~:text=", "## Quotes"}},
		{map[string]any{"matrix": doneID, "format": "md"}, []string{"# Runtime Comparison", "Goroutines start with a small 2 KB stack."}},
		{map[string]any{"matrix": doneID, "format": "csv"}, []string{"Source,URL,Date,Stack Size,Stack Size (Quote)", "Go FAQ,https://go.dev/doc/faq,2025-02-01,2 KB"}},
		{map[string]any{"matrix": doneID, "format": "tex"}, []string{`\begin{tabular}{ll}`, `\textbf{Stack Size}`, `2 KB`}},
	} {
		res, text := call(t, alice, "read_matrix", tc.args, false)
		if res.IsError {
			t.Fatalf("read_matrix %v error: %s", tc.args, text)
		}
		for _, w := range tc.want {
			if !strings.Contains(text, w) {
				t.Errorf("read_matrix %v missing %q:\n%s", tc.args, w, text)
			}
		}
	}

	// Owner isolation: bob cannot list, build in, or read alice's matrices.
	if res, text := call(t, bob, "list_matrices", map[string]any{"lab": labID}, false); !res.IsError ||
		!strings.Contains(text, labs.ErrNotFound.Error()) {
		t.Errorf("bob list_matrices: isErr=%v text=%s", res.IsError, text)
	}
	if res, text := call(t, bob, "build_matrix", map[string]any{"lab": labID, "columns": []map[string]any{{"name": "A"}}}, false); !res.IsError ||
		!strings.Contains(text, labs.ErrNotFound.Error()) {
		t.Errorf("bob build_matrix: isErr=%v text=%s", res.IsError, text)
	}
	if res, text := call(t, bob, "read_matrix", map[string]any{"matrix": doneID}, false); !res.IsError ||
		!strings.Contains(text, matrices.ErrNotFound.Error()) {
		t.Errorf("bob read_matrix: isErr=%v text=%s", res.IsError, text)
	}

	// Validation errors do not invoke service.
	listBefore, buildBefore, getBefore := fm.listCalls, fm.buildCalls, fm.getCalls
	if res, text := call(t, alice, "list_matrices", map[string]any{"lab": "bad-id"}, false); !res.IsError ||
		!strings.Contains(text, labs.ErrNotFound.Error()) {
		t.Errorf("bad lab list: isErr=%v text=%s", res.IsError, text)
	}
	if res, text := call(t, alice, "build_matrix", map[string]any{"lab": "bad-id"}, false); !res.IsError ||
		!strings.Contains(text, labs.ErrNotFound.Error()) {
		t.Errorf("bad lab build: isErr=%v text=%s", res.IsError, text)
	}
	if res, text := call(t, alice, "read_matrix", map[string]any{"matrix": "bad-id"}, false); !res.IsError ||
		!strings.Contains(text, matrices.ErrNotFound.Error()) {
		t.Errorf("bad matrix id: isErr=%v text=%s", res.IsError, text)
	}
	if res, text := call(t, alice, "read_matrix", map[string]any{"matrix": doneID, "format": "xlsx"}, false); !res.IsError ||
		!strings.Contains(text, "format must be md, csv, or tex") {
		t.Errorf("bad format: isErr=%v text=%s", res.IsError, text)
	}
	if fm.listCalls != listBefore || fm.buildCalls != buildBefore || fm.getCalls != getBefore {
		t.Errorf("validation errors invoked service: list=%d build=%d get=%d", fm.listCalls-listBefore, fm.buildCalls-buildBefore, fm.getCalls-getBefore)
	}

	// Internal error sanitized.
	fm.err = errors.New("pq: disk full")
	if res, text := call(t, alice, "read_matrix", map[string]any{"matrix": doneID}, false); !res.IsError ||
		strings.Contains(text, "pq:") {
		t.Errorf("internal error leaked: isErr=%v text=%s", res.IsError, text)
	}

	// Unavailable matrices service.
	noSvc, _, err := connect(t, mcpServer(t, Services{}), testToken)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"list_matrices", map[string]any{"lab": labID}},
		{"build_matrix", map[string]any{"lab": labID}},
		{"read_matrix", map[string]any{"matrix": doneID}},
	} {
		if res, text := call(t, noSvc, tc.tool, tc.args, false); !res.IsError || !strings.Contains(text, "not available") {
			t.Errorf("nil service %s: isErr=%v text=%s", tc.tool, res.IsError, text)
		}
	}
}
