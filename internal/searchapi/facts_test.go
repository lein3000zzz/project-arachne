package searchapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/facts"
	"web-crawler/internal/labs"
)

type fakeFacts struct {
	owner, lab string
	err        error
	query      facts.FactQuery
	found      facts.Found
}

func (f *fakeFacts) Changes(_ context.Context, owner, lab string, since time.Time) (facts.Changes, error) {
	f.owner, f.lab = owner, lab
	return facts.Changes{Since: since, Facts: 38, Contested: 2}, f.err
}

func (f *fakeFacts) Find(_ context.Context, owner, lab string, q facts.FactQuery) (facts.Found, error) {
	f.owner, f.lab, f.query = owner, lab, q
	return f.found, f.err
}

func (f *fakeFacts) Ledger(_ context.Context, owner, lab string) (facts.Ledger, error) {
	f.owner, f.lab = owner, lab
	return facts.Ledger{Facts: []facts.LabFact{{Claim: "Henn measures state capacity.", Quote: "I use distance."}}, Pages: 3}, f.err
}

func (f *fakeFacts) EvidenceGraph(_ context.Context, owner, lab string) (facts.EvidenceGraph, error) {
	f.owner, f.lab = owner, lab
	return facts.EvidenceGraph{
		Claims:  []facts.GraphClaim{{ID: "c1", Claim: "Henn measures state capacity.", Agree: 1, Pages: 1, SingleSource: true}},
		Sources: []facts.GraphSource{{URL: "https://a.dev/", Title: "A", Host: "a.dev", Cluster: 0, ClusterSize: 1, FactCount: 1}},
		Edges:   []facts.GraphEdge{{From: "https://a.dev/", To: "c1", Kind: facts.EdgeSupports}},
		Stats:   facts.GraphStats{Claims: 1, Sources: 1, SupportEdges: 1, SingleSource: 1},
		Pages:   3,
	}, f.err
}

func TestALabsLedgerIsItsOwners(t *testing.T) {
	get := func(services Services, path string) *httptest.ResponseRecorder {
		services.Labs = &fakeLabs{}
		return do(newTestHandler(services, testConfig()), signedIn(httptest.NewRequest(http.MethodGet, path, nil)))
	}

	f := &fakeFacts{}
	rec := get(Services{Facts: f}, "/api/labs/"+tid(7)+"/facts")
	if rec.Code != http.StatusOK || f.owner != testUser.ID || f.lab != tid(7) || !strings.Contains(rec.Body.String(), `"claim":"Henn measures state capacity."`) {
		t.Errorf("%d %s %+v", rec.Code, rec.Body, f)
	}

	f.err = labs.ErrNotFound
	if rec := get(Services{Facts: f}, "/api/labs/"+tid(7)+"/facts"); rec.Code != http.StatusNotFound {
		t.Errorf("not the user's: %d", rec.Code)
	}

	if rec := get(Services{}, "/api/labs/"+tid(7)+"/facts"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no ledger here: %d", rec.Code)
	}
}

func TestAnAgentReadsALabsFactsWithWhatAgreesAndWhatContradicts(t *testing.T) {
	published := time.Date(2021, 6, 1, 0, 0, 0, 0, time.UTC)
	f := &fakeFacts{found: facts.Found{
		Ledger:    facts.Ledger{Pages: 3, Digested: 2, Waiting: 1},
		Matched:   4,
		ByMeaning: true,
		Groups: []facts.Group{
			{Agree: 2, Facts: []facts.LabFact{
				{Claim: "Camus coined the term in 2011.", Quote: "Камю ввёл термин в 2011 году.", URL: "https://a.dev/", Title: "A", Published: &published},
				{Claim: "The term dates from 2011.", Quote: "The term dates from 2011.", URL: "https://b.dev/"},
				{Claim: "Camus coined it in 2011.", Quote: "Камю ввёл термин в 2011 году.", URL: "https://mirror.dev/"},
			}, Against: []facts.LabFact{{Claim: "The term is from 2010.", Quote: "Coined in 2010.", URL: "https://c.dev/", Title: "C"}}},
			{Agree: 1, Facts: []facts.LabFact{{Claim: "One page says so.", Quote: "It says so.", URL: "https://a.dev/", Title: "A"}}},
		},
	}}

	session, _, err := connect(t, mcpServer(t, Services{Facts: f}), testToken)
	if err != nil {
		t.Fatal(err)
	}

	res, text := call(t, session, "find_facts", map[string]any{"lab": tid(4), "query": "who coined the term", "only": "agreed", "limit": 2}, false)
	if res.IsError {
		t.Fatal(text)
	}

	if f.owner != testUser.ID || f.lab != tid(4) || f.query != (facts.FactQuery{Text: "who coined the term", Only: "agreed", Limit: 2}) {
		t.Errorf("asked %+v as %s", f.query, f.owner)
	}

	for _, want := range []string{
		"2 of the lab's 3 pages digested into facts, 1 waiting. The 2 closest in meaning of 4:",
		"1. Camus coined the term in 2011. (2 texts agree, on 3 pages)",
		`   - "Камю ввёл термин в 2011 году." - [A](<https://a.dev/>), published 2021-06-01`,
		`   - "The term dates from 2011." - [https://b.dev/](<https://b.dev/>)`,
		"   Contradicted by:\n   - The term is from 2010.\n     \"Coined in 2010.\" - [C](<https://c.dev/>)",
		"2. One page says so.\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("lacks %q:\n%s", want, text)
		}
	}

	if res, text := call(t, session, "find_facts", map[string]any{"lab": tid(4), "only": "everything"}, false); !res.IsError {
		t.Errorf("an unknown filter taken: %s", text)
	}

	f.err = labs.ErrNotFound
	if res, _ := call(t, session, "find_facts", map[string]any{"lab": tid(4)}, false); !res.IsError {
		t.Error("another user's lab read")
	}
}

func TestALabSaysWhatChangedSinceItWasLastLookedAt(t *testing.T) {
	f := &fakeFacts{}
	get := func(path string) *httptest.ResponseRecorder {
		return do(newTestHandler(Services{Facts: f, Labs: &fakeLabs{}}, testConfig()), signedIn(httptest.NewRequest(http.MethodGet, path, nil)))
	}

	rec := get("/api/labs/" + tid(7) + "/facts/changes?since=2026-12-01T10:00:00Z")
	if rec.Code != http.StatusOK || f.lab != tid(7) || !strings.Contains(rec.Body.String(), `"since":"2026-12-01T10:00:00Z","pages":0,"facts":38,"gone":0,"contested":2`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}

	if rec := get("/api/labs/" + tid(7) + "/facts/changes?since=yesterday"); rec.Code != http.StatusBadRequest {
		t.Errorf("a since that is no time: %d", rec.Code)
	}
}

func TestALabsEvidenceGraphIsItsOwners(t *testing.T) {
	get := func(services Services, path string) *httptest.ResponseRecorder {
		services.Labs = &fakeLabs{}
		return do(newTestHandler(services, testConfig()), signedIn(httptest.NewRequest(http.MethodGet, path, nil)))
	}

	f := &fakeFacts{}
	rec := get(Services{Facts: f}, "/api/labs/"+tid(7)+"/evidence-graph")
	if rec.Code != http.StatusOK || f.owner != testUser.ID || f.lab != tid(7) ||
		!strings.Contains(rec.Body.String(), `"claim":"Henn measures state capacity."`) ||
		!strings.Contains(rec.Body.String(), `"support_edges":1`) {
		t.Errorf("%d %s %+v", rec.Code, rec.Body, f)
	}

	f.err = labs.ErrNotFound
	if rec := get(Services{Facts: f}, "/api/labs/"+tid(7)+"/evidence-graph"); rec.Code != http.StatusNotFound {
		t.Errorf("not the user's: %d", rec.Code)
	}

	if rec := get(Services{}, "/api/labs/"+tid(7)+"/evidence-graph"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no facts service: %d", rec.Code)
	}
}
