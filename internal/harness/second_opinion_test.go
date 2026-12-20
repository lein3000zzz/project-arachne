package harness

import (
	"context"
	"errors"
	"strings"
	"testing"
	"web-crawler/internal/llm"
)

type fakeSecondOpinionClient struct {
	model        string
	driverID     string
	driverName   string
	resolvedMod  string
	reply        string
	err          error
	byDriver     map[string]fakeAgentSpec
	lastCtx      context.Context
	lastReq      llm.Request
	lastDriverID string
	calls        int
}

type fakeAgentSpec struct {
	driverName string
	model      string
	reply      string
}

func (f *fakeSecondOpinionClient) Stream(ctx context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	f.calls++
	f.lastCtx = ctx
	f.lastReq = req
	f.lastDriverID = DriverIDFrom(ctx)
	if f.err != nil {
		return llm.Response{}, f.err
	}
	if spec, ok := f.byDriver[f.lastDriverID]; ok {
		return llm.Response{Text: spec.reply}, nil
	}
	return llm.Response{Text: f.reply}, nil
}

func (f *fakeSecondOpinionClient) Model() string {
	return f.model
}

func (f *fakeSecondOpinionClient) ResolveDriverInfo(ctx context.Context) (driverID, driverName, model string) {
	id := DriverIDFrom(ctx)
	if spec, ok := f.byDriver[id]; ok {
		return id, spec.driverName, spec.model
	}
	if f.driverID != "" || f.driverName != "" || f.resolvedMod != "" {
		return f.driverID, f.driverName, f.resolvedMod
	}
	return id, "", f.model
}

func TestRunSecondOpinionFrozenPromptAndContextPropagation(t *testing.T) {
	t.Parallel()

	client := &fakeSecondOpinionClient{
		model:       "fallback-model",
		driverID:    "driver-alpha",
		driverName:  "Alpha Reviewer",
		resolvedMod: "model-alpha-1",
		reply:       "Raft elects a single leader per term [1], while Paxos allows multi-proposer phases [2].",
	}

	req := SecondOpinionRequest{
		Question:      "How do they differ?",
		ResolvedQuery: "How do Raft and Paxos differ in leader election?",
		DriverID:      "driver-alpha",
		Sources: []FrozenSource{
			{
				Index:       1,
				URL:         "https://raft.github.io/raft.pdf",
				Title:       "In Search of an Understandable Consensus Algorithm",
				Domain:      "raft.github.io",
				Snippet:     "Raft decomposes consensus into leader election, log replication, and safety.",
				PublishedAt: "2014-05-20",
			},
			{
				Index:   2,
				URL:     "https://lamport.azurewebsites.net/pubs/paxos-simple.pdf",
				Title:   "Paxos Made Simple",
				Domain:  "lamport.azurewebsites.net",
				Snippet: "Paxos achieves consensus through prepare and accept phases across acceptors.",
			},
		},
		Conflicts: []FrozenConflict{
			{
				ClaimA: "Source [1]: Raft is easier to implement",
				QuoteA: "Raft is designed to be more understandable than Paxos.",
				ClaimB: "Source [2]: Paxos is simple",
				QuoteB: "The Paxos algorithm, when presented in plain English, is very simple.",
			},
		},
	}

	op, err := RunSecondOpinion(context.Background(), client, req)
	if err != nil {
		t.Fatalf("RunSecondOpinion error = %v", err)
	}

	if client.lastDriverID != "driver-alpha" {
		t.Errorf("propagated driver_id = %q, want %q", client.lastDriverID, "driver-alpha")
	}
	if !strings.Contains(client.lastReq.System, "ONLY the numbered frozen evidence pack") {
		t.Errorf("system prompt missing strict frozen evidence constraint: %q", client.lastReq.System)
	}
	if len(client.lastReq.Messages) != 1 {
		t.Fatalf("expected 1 user message, got %d", len(client.lastReq.Messages))
	}
	prompt := client.lastReq.Messages[0].Content
	for _, want := range []string{
		"Question: How do Raft and Paxos differ in leader election?",
		"Original question: How do they differ?",
		"[1] In Search of an Understandable Consensus Algorithm (raft.github.io) [published 2014-05-20]",
		"[2] Paxos Made Simple (lamport.azurewebsites.net)",
		"Flagged Conflicts in Evidence Pack:",
		"Raft is designed to be more understandable than Paxos.",
		"The Paxos algorithm, when presented in plain English, is very simple.",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("user prompt missing %q\nprompt:\n%s", want, prompt)
		}
	}

	if op.ID == "" {
		t.Error("expected non-empty second opinion ID")
	}
	if op.DriverID != "driver-alpha" || op.DriverName != "Alpha Reviewer" || op.Model != "model-alpha-1" {
		t.Errorf("provenance = (%q, %q, %q), want (driver-alpha, Alpha Reviewer, model-alpha-1)", op.DriverID, op.DriverName, op.Model)
	}
	if op.CitedSources != 2 || op.GroundedRate != 1.0 || op.IndependentTexts != 2 {
		t.Errorf("citation metrics = (cited=%d, rate=%v, independent=%d), want (2, 1.0, 2)", op.CitedSources, op.GroundedRate, op.IndependentTexts)
	}
	if op.ConflictsFlagged != 1 {
		t.Errorf("ConflictsFlagged = %d, want 1", op.ConflictsFlagged)
	}
	if op.CreatedAt.IsZero() {
		t.Error("expected non-zero CreatedAt")
	}
}

func TestRunSecondOpinionCitationGroundingCases(t *testing.T) {
	t.Parallel()

	sources := []FrozenSource{
		{URL: "https://a.example/doc", Title: "Doc A", Snippet: "Fact A"},
		{URL: "https://b.example/doc", Title: "Doc B", Snippet: "Fact B"},
		{URL: "https://a.example/doc", Title: "Doc A chunk 2", Snippet: "Fact A2"},
	}

	cases := []struct {
		name            string
		reply           string
		wantCited       int
		wantRate        float64
		wantIndependent int
	}{
		{
			name:            "all_valid_distinct",
			reply:           "Claim one [1] and claim two [2].",
			wantCited:       2,
			wantRate:        1.0,
			wantIndependent: 2,
		},
		{
			name:            "mixed_valid_and_out_of_range",
			reply:           "Supported [1] and hallucinated [9].",
			wantCited:       1,
			wantRate:        0.5,
			wantIndependent: 1,
		},
		{
			name:            "all_invalid_citations",
			reply:           "Unsupported [7][8].",
			wantCited:       0,
			wantRate:        0.0,
			wantIndependent: 0,
		},
		{
			name:            "no_citations",
			reply:           "An uncited summary.",
			wantCited:       0,
			wantRate:        0.0,
			wantIndependent: 0,
		},
		{
			name:            "same_url_deduplicates_independent_texts",
			reply:           "Both chunks from A [1][3] plus B [2].",
			wantCited:       3,
			wantRate:        1.0,
			wantIndependent: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &fakeSecondOpinionClient{model: "test-model", reply: tc.reply}
			op, err := RunSecondOpinion(context.Background(), client, SecondOpinionRequest{
				Question: "What do the sources state?",
				Sources:  sources,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if op.CitedSources != tc.wantCited || op.GroundedRate != tc.wantRate || op.IndependentTexts != tc.wantIndependent {
				t.Errorf("got (cited=%d, rate=%v, independent=%d), want (%d, %v, %d)",
					op.CitedSources, op.GroundedRate, op.IndependentTexts,
					tc.wantCited, tc.wantRate, tc.wantIndependent)
			}
		})
	}
}

func TestRunSecondOpinionValidationAndErrors(t *testing.T) {
	t.Parallel()

	validSources := []FrozenSource{{Index: 1, URL: "https://example.com", Snippet: "text"}}

	t.Run("nil_client", func(t *testing.T) {
		t.Parallel()
		_, err := RunSecondOpinion(context.Background(), nil, SecondOpinionRequest{
			Question: "q",
			Sources:  validSources,
		})
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
	})

	t.Run("empty_sources_rejected", func(t *testing.T) {
		t.Parallel()
		client := &fakeSecondOpinionClient{model: "m", reply: "ok"}
		_, err := RunSecondOpinion(context.Background(), client, SecondOpinionRequest{
			Question: "What happened?",
			Sources:  nil,
		})
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("err = %v, want ErrInvalid", err)
		}
		if client.calls != 0 {
			t.Errorf("expected zero LLM calls on empty sources, got %d", client.calls)
		}
	})

	t.Run("empty_question_rejected", func(t *testing.T) {
		t.Parallel()
		client := &fakeSecondOpinionClient{model: "m", reply: "ok"}
		_, err := RunSecondOpinion(context.Background(), client, SecondOpinionRequest{
			Sources: validSources,
		})
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("err = %v, want ErrInvalid", err)
		}
	})

	t.Run("upstream_error_propagates", func(t *testing.T) {
		t.Parallel()
		client := &fakeSecondOpinionClient{model: "m", err: ErrWorkerOffline}
		_, err := RunSecondOpinion(context.Background(), client, SecondOpinionRequest{
			Question: "What happened?",
			Sources:  validSources,
		})
		if !errors.Is(err, ErrWorkerOffline) {
			t.Fatalf("err = %v, want ErrWorkerOffline", err)
		}
	})
}

func TestRunSecondOpinionMultiAgentVerdictCapture(t *testing.T) {
	t.Parallel()

	router := &fakeSecondOpinionClient{
		byDriver: map[string]fakeAgentSpec{
			"drv-1": {
				driverName: "Agent One",
				model:      "model-one",
				reply:      "Evidence supports hypothesis A [1][2].",
			},
			"drv-2": {
				driverName: "Agent Two",
				model:      "model-two",
				reply:      "Evidence is mixed: [1] supports A while [2] qualifies it; [5] is not present.",
			},
		},
	}

	pack := []FrozenSource{
		{Index: 1, URL: "https://one.example", Title: "Paper 1", Snippet: "Supports A."},
		{Index: 2, URL: "https://two.example", Title: "Paper 2", Snippet: "Qualifies A under high load."},
	}

	op1, err := RunSecondOpinion(context.Background(), router, SecondOpinionRequest{
		Question: "Is hypothesis A supported?",
		Sources:  pack,
		DriverID: "drv-1",
	})
	if err != nil {
		t.Fatalf("op1 err = %v", err)
	}

	op2, err := RunSecondOpinion(context.Background(), router, SecondOpinionRequest{
		Question: "Is hypothesis A supported?",
		Sources:  pack,
		DriverID: "drv-2",
	})
	if err != nil {
		t.Fatalf("op2 err = %v", err)
	}

	if op1.ID == op2.ID {
		t.Errorf("expected distinct second opinion IDs, both %q", op1.ID)
	}
	if op1.DriverName != "Agent One" || op1.Model != "model-one" || op1.GroundedRate != 1.0 {
		t.Errorf("unexpected op1 = %+v", op1)
	}
	if op2.DriverName != "Agent Two" || op2.Model != "model-two" || op2.CitedSources != 2 || op2.GroundedRate != 0.6667 {
		t.Errorf("unexpected op2 = %+v", op2)
	}
}
