package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/labs"
	"web-crawler/internal/weblookup"
)

type fakeCounter struct {
	user  string
	got   weblookup.CounterRequest
	res   weblookup.CounterResult
	err   error
	calls int
}

func (f *fakeCounter) FindCounter(_ context.Context, userID string, req weblookup.CounterRequest) (weblookup.CounterResult, error) {
	f.calls++
	f.user = userID
	f.got = req
	if f.err != nil {
		return weblookup.CounterResult{}, f.err
	}

	return f.res, nil
}

type counterLabs struct {
	LabService
	owner   string
	labID   string
	sources []labs.SourceRequest
	calls   int
	err     error
}

func (c *counterLabs) AddSources(_ context.Context, ownerID, labID string, sources []labs.SourceRequest) (labs.Detail, error) {
	c.calls++
	c.owner, c.labID, c.sources = ownerID, labID, sources
	if c.err != nil {
		return labs.Detail{}, c.err
	}

	return labs.Detail{Lab: labs.Lab{ID: labID}}, nil
}

func serveCounter(services Services, body string) *httptest.ResponseRecorder {
	services.Searcher = &fakeSearcher{}
	cfg := testConfig()
	cfg.WebLookupTimeout = time.Second
	handler := newTestHandler(services, cfg)

	return do(handler, signedIn(httptest.NewRequest(http.MethodPost, "/api/counter-evidence", strings.NewReader(body))))
}

func TestCounterEvidenceRequiresAuthAndService(t *testing.T) {
	fc := &fakeCounter{}
	handler := newTestHandler(Services{Searcher: &fakeSearcher{}, CounterEvidence: fc}, testConfig())

	unauth := do(handler, httptest.NewRequest(http.MethodPost, "/api/counter-evidence", strings.NewReader(`{"claim":"x"}`)))
	if unauth.Code != http.StatusUnauthorized || fc.calls != 0 {
		t.Fatalf("unauthenticated: %d, calls=%d", unauth.Code, fc.calls)
	}

	if rec := serveCounter(Services{}, `{"claim":"x"}`); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil service: %d, want 503", rec.Code)
	}
}

func TestCounterEvidenceHappyPathAndTurns(t *testing.T) {
	turns := &fakeTurns{}
	fc := &fakeCounter{
		res: weblookup.CounterResult{
			Claim:   "Coffee dehydrates you",
			Queries: []string{"coffee dehydration debunked"},
			Findings: []weblookup.CounterFinding{
				{
					URL:     "https://example.com/refuted",
					Title:   "No dehydration from coffee",
					Snippet: "Controlled trial showed no net fluid loss.",
					Engine:  "bing",
					Query:   "coffee dehydration debunked",
					Stance:  weblookup.StanceChallenges,
					Reason:  "Directly refutes the dehydration claim.",
				},
			},
			Failed: map[string]string{"duckduckgo": "CAPTCHA"},
		},
	}

	rec := serveCounter(Services{CounterEvidence: fc, Turns: turns}, `{
		"claim": "  Coffee dehydrates you  ",
		"context": "  Hydration article ",
		"exclude_url": " https://example.com/original "
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}

	if fc.user != testUser.ID || fc.got.Claim != "Coffee dehydrates you" ||
		fc.got.Context != "Hydration article" || fc.got.ExcludeURL != "https://example.com/original" {
		t.Errorf("service received user=%q req=%+v", fc.user, fc.got)
	}

	held, released := turns.counts()
	if held != 1 || released != 1 {
		t.Errorf("turns held=%d released=%d, want 1/1", held, released)
	}

	var got counterEvidenceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}

	if got.Claim != "Coffee dehydrates you" || len(got.Findings) != 1 || got.Findings[0].Stance != weblookup.StanceChallenges ||
		got.Failed["duckduckgo"] != "CAPTCHA" || len(got.Added) != 0 || got.IngestError != "" {
		t.Errorf("response = %+v", got)
	}
}

func TestCounterEvidenceValidation(t *testing.T) {
	fc := &fakeCounter{res: weblookup.CounterResult{Claim: "ok", Queries: []string{}, Findings: []weblookup.CounterFinding{}}}

	badBodies := []string{
		`not-json`,
		`{"claim":"x","extra":true}`,
		`{}`,
		`{"claim":"   "}`,
		`{"claim":"` + strings.Repeat("а", maxCounterClaimRunes+1) + `"}`,
		`{"claim":"valid","lab_id":"not-a-uuid"}`,
	}

	for _, body := range badBodies {
		if rec := serveCounter(Services{CounterEvidence: fc}, body); rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: status %d, want 400 (body=%s)", body, rec.Code, rec.Body)
		}
	}

	if fc.calls != 0 {
		t.Errorf("bad requests should not call service, got %d calls", fc.calls)
	}

	// Exact rune limit (multi-byte Cyrillic) is accepted.
	okBody := `{"claim":"` + strings.Repeat("а", maxCounterClaimRunes) + `"}`
	if rec := serveCounter(Services{CounterEvidence: fc}, okBody); rec.Code != http.StatusOK {
		t.Errorf("exact 600-rune claim: status %d (%s)", rec.Code, rec.Body)
	}
}

func TestCounterEvidenceErrorMapping(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{weblookup.ErrEmptyClaim, http.StatusBadRequest},
		{weblookup.ErrUnavailable, http.StatusServiceUnavailable},
		{weblookup.ErrNoEngines, http.StatusServiceUnavailable},
		{weblookup.ErrBusy, http.StatusTooManyRequests},
		{context.DeadlineExceeded, http.StatusGatewayTimeout},
		{errors.New("secret upstream 502"), http.StatusInternalServerError},
	}

	for _, tc := range cases {
		rec := serveCounter(Services{CounterEvidence: &fakeCounter{err: tc.err}}, `{"claim":"test"}`)
		if rec.Code != tc.want {
			t.Errorf("err %v: status %d, want %d (%s)", tc.err, rec.Code, tc.want, rec.Body)
		}

		if tc.want == http.StatusInternalServerError && strings.Contains(rec.Body.String(), "secret upstream") {
			t.Errorf("internal error leaked: %s", rec.Body)
		}
	}
}

func TestCounterEvidenceIngestsChallengingSourcesIntoLab(t *testing.T) {
	findings := []weblookup.CounterFinding{
		{URL: "https://example.com/c1", Stance: weblookup.StanceChallenges},
		{URL: "https://example.com/c2", Stance: weblookup.StanceChallenges},
		{URL: "https://example.com/c3", Stance: weblookup.StanceChallenges},
		{URL: "https://example.com/c4", Stance: weblookup.StanceChallenges},
		{URL: "https://example.com/n1", Stance: weblookup.StanceNuances},
		{URL: "https://example.com/s1", Stance: weblookup.StanceSupports},
	}

	t.Run("ingests up to 3 challenges", func(t *testing.T) {
		fc := &fakeCounter{res: weblookup.CounterResult{Claim: "x", Queries: []string{"q"}, Findings: findings}}
		fl := &counterLabs{}

		rec := serveCounter(Services{CounterEvidence: fc, Labs: fl}, `{"claim":"x","lab_id":"`+tid(5)+`","ingest_challenges":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}

		if fl.calls != 1 || fl.owner != testUser.ID || fl.labID != tid(5) {
			t.Fatalf("AddSources calls=%d owner=%q lab=%q", fl.calls, fl.owner, fl.labID)
		}

		wantURLs := []string{"https://example.com/c1", "https://example.com/c2", "https://example.com/c3"}
		if len(fl.sources) != len(wantURLs) {
			t.Fatalf("sources = %+v, want %v", fl.sources, wantURLs)
		}

		for i, u := range wantURLs {
			if fl.sources[i].URL != u || fl.sources[i].Scope != labs.ScopePage {
				t.Errorf("source[%d] = %+v, want url=%s scope=%s", i, fl.sources[i], u, labs.ScopePage)
			}
		}

		var got counterEvidenceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}

		if !slices.Equal(got.Added, wantURLs) || got.IngestError != "" {
			t.Errorf("added=%v ingest_error=%q", got.Added, got.IngestError)
		}
	})

	t.Run("ingest disabled does not call AddSources", func(t *testing.T) {
		fc := &fakeCounter{res: weblookup.CounterResult{Claim: "x", Queries: []string{"q"}, Findings: findings}}
		fl := &counterLabs{}

		rec := serveCounter(Services{CounterEvidence: fc, Labs: fl}, `{"claim":"x","lab_id":"`+tid(5)+`","ingest_challenges":false}`)
		if rec.Code != http.StatusOK || fl.calls != 0 {
			t.Errorf("status=%d calls=%d", rec.Code, fl.calls)
		}
	})

	t.Run("no challenges does not call AddSources", func(t *testing.T) {
		fc := &fakeCounter{res: weblookup.CounterResult{
			Claim:    "x",
			Queries:  []string{"q"},
			Findings: []weblookup.CounterFinding{{URL: "https://example.com/n1", Stance: weblookup.StanceNuances}},
		}}
		fl := &counterLabs{}

		rec := serveCounter(Services{CounterEvidence: fc, Labs: fl}, `{"claim":"x","lab_id":"`+tid(5)+`","ingest_challenges":true}`)
		if rec.Code != http.StatusOK || fl.calls != 0 {
			t.Errorf("status=%d calls=%d", rec.Code, fl.calls)
		}
	})

	t.Run("ingest failure keeps findings and returns ingest_error", func(t *testing.T) {
		fc := &fakeCounter{res: weblookup.CounterResult{Claim: "x", Queries: []string{"q"}, Findings: findings[:1]}}
		fl := &counterLabs{err: labs.ErrSourceExists}

		rec := serveCounter(Services{CounterEvidence: fc, Labs: fl}, `{"claim":"x","lab_id":"`+tid(5)+`","ingest_challenges":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}

		var got counterEvidenceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}

		if len(got.Findings) != 1 || len(got.Added) != 0 || got.IngestError != labs.ErrSourceExists.Error() {
			t.Errorf("response = %+v", got)
		}
	})

	t.Run("unknown ingest failure is sanitized", func(t *testing.T) {
		fc := &fakeCounter{res: weblookup.CounterResult{Claim: "x", Queries: []string{"q"}, Findings: findings[:1]}}
		fl := &counterLabs{err: errors.New("pq: connection refused")}

		rec := serveCounter(Services{CounterEvidence: fc, Labs: fl}, `{"claim":"x","lab_id":"`+tid(5)+`","ingest_challenges":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}

		var got counterEvidenceResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}

		if len(got.Findings) != 1 || got.IngestError != "failed to add sources to lab" || strings.Contains(rec.Body.String(), "pq:") {
			t.Errorf("response = %+v (body=%s)", got, rec.Body)
		}
	})

	t.Run("nil labs service still returns findings", func(t *testing.T) {
		fc := &fakeCounter{res: weblookup.CounterResult{Claim: "x", Queries: []string{"q"}, Findings: findings[:1]}}

		rec := serveCounter(Services{CounterEvidence: fc}, `{"claim":"x","lab_id":"`+tid(5)+`","ingest_challenges":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
	})
}
