package harness

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/facts"
	"web-crawler/internal/retrieval"
)

type memWritebackStore struct {
	chunks      map[string][]IndexedChunk
	readCalls   map[string]int
	written     []VerifiedClaim
	accessible  map[string]map[string]bool // userID -> url -> bool
	claimOwners map[string]map[string]bool // optional userID -> url -> bool enforced in WriteClaim
	ownedTarget map[string]string          // targetID -> ownerID
	syntheses   []VerifiedSynthesis
}

func newMemWritebackStore() *memWritebackStore {
	return &memWritebackStore{
		chunks:      map[string][]IndexedChunk{},
		readCalls:   map[string]int{},
		accessible:  map[string]map[string]bool{},
		ownedTarget: map[string]string{},
	}
}

func (m *memWritebackStore) ReadChunks(_ context.Context, _ string, pageURL string) ([]IndexedChunk, error) {
	m.readCalls[pageURL]++
	return m.chunks[pageURL], nil
}

func (m *memWritebackStore) WriteClaim(_ context.Context, userID string, claim VerifiedClaim) (string, error) {
	if m.claimOwners != nil {
		if !m.claimOwners[userID][claim.URL] {
			return "", ErrNotFound
		}
	}
	m.written = append(m.written, claim)
	return fmt.Sprintf("fact-%d", len(m.written)), nil
}

func (m *memWritebackStore) CheckPages(_ context.Context, userID string, urls []string) (map[string]bool, error) {
	out := make(map[string]bool, len(urls))
	allowed := m.accessible[userID]
	for _, u := range urls {
		if allowed[u] {
			out[u] = true
		}
	}
	return out, nil
}

func (m *memWritebackStore) WriteSynthesis(_ context.Context, userID string, syn VerifiedSynthesis) (string, error) {
	owner, ok := m.ownedTarget[syn.TargetID]
	if !ok || owner != userID {
		return "", ErrNotFound
	}
	m.syntheses = append(m.syntheses, syn)
	if syn.Kind == SynthesisKindThreadTurn {
		return fmt.Sprintf("turn-%d", len(m.syntheses)), nil
	}
	return "", nil
}

func TestSubmitClaimsDeterministicLocateGate(t *testing.T) {
	store := newMemWritebackStore()
	store.chunks["https://paper.example/1"] = []IndexedChunk{
		{
			Ordinal:   0,
			IndexHash: "hash-v1",
			Text:      "Introduction. The benchmark achieved 92.4% accuracy on the held-out validation set.",
		},
		{
			Ordinal:   1,
			IndexHash: "hash-v1",
			Text:      "Latency dropped from 120ms to 34ms after index quantization.",
		},
	}

	gate := NewGate(store, store, store, store)

	res, err := gate.SubmitClaims(context.Background(), "user-a", ClaimSubmission{
		AgentName: "research-driver",
		Model:     "model-x",
		Claims: []ClaimInput{
			{
				// Verbatim quote with minor case/punctuation differences — Locate returns page's own words.
				URL:   "https://paper.example/1",
				Claim: "Quantization reduced latency from 120ms to 34ms.",
				About: "quantization",
				Quote: "latency dropped from 120ms to 34ms after index quantization",
			},
			{
				// Fabricated quote not present verbatim in source.
				URL:   "https://paper.example/1",
				Claim: "Accuracy reached 99%.",
				Quote: "The benchmark achieved 99 percent accuracy overall.",
			},
			{
				// Too short (< 3 words) fails Locate deterministically.
				URL:   "https://paper.example/1",
				Claim: "Short quote",
				Quote: "34ms latency",
			},
			{
				// Unindexed URL.
				URL:   "https://unindexed.example/missing",
				Claim: "Some claim",
				Quote: "Some quote from missing page",
			},
			{
				// Missing required fields.
				URL:   "https://paper.example/1",
				Claim: "Missing quote claim",
				Quote: "   ",
			},
			{
				// Valid claim with per-claim model override.
				URL:       "https://paper.example/1",
				Claim:     "Accuracy was 92.4% on held-out validation.",
				Quote:     "achieved 92.4% accuracy on the held-out validation set.",
				AgentName: "custom-driver",
				Model:     "v2",
			},
		},
	})
	if err != nil {
		t.Fatalf("SubmitClaims failed: %v", err)
	}

	if res.Accepted != 2 || res.Rejected != 4 {
		t.Fatalf("expected 2 accepted, 4 rejected, got accepted=%d rejected=%d", res.Accepted, res.Rejected)
	}
	if len(res.Decisions) != 6 {
		t.Fatalf("expected 6 decisions, got %d", len(res.Decisions))
	}

	// Decision 0: accepted from ordinal 1 with verbatim text from chunk.
	if !res.Decisions[0].Accepted || res.Decisions[0].FactID != "fact-1" {
		t.Fatalf("expected decision 0 accepted, got %+v", res.Decisions[0])
	}
	if res.Decisions[0].VerifiedQuote != "Latency dropped from 120ms to 34ms after index quantization" {
		t.Fatalf("unexpected verified quote: %q", res.Decisions[0].VerifiedQuote)
	}
	if store.written[0].Model != "research-driver/model-x" || store.written[0].Ordinal != 1 {
		t.Fatalf("unexpected written claim[0]: %+v", store.written[0])
	}

	// Decision 1 & 2: quote mismatch.
	if res.Decisions[1].Accepted || res.Decisions[1].Reason != "quote not found verbatim in source" {
		t.Fatalf("expected quote mismatch for decision 1, got %+v", res.Decisions[1])
	}
	if res.Decisions[2].Accepted || res.Decisions[2].Reason != "quote not found verbatim in source" {
		t.Fatalf("expected quote mismatch for short quote decision 2, got %+v", res.Decisions[2])
	}

	// Decision 3: unindexed source.
	if res.Decisions[3].Accepted || res.Decisions[3].Reason != "source not indexed" {
		t.Fatalf("expected source not indexed for decision 3, got %+v", res.Decisions[3])
	}

	// Decision 4: missing required fields.
	if res.Decisions[4].Accepted || res.Decisions[4].Reason != "missing required fields" {
		t.Fatalf("expected missing required fields for decision 4, got %+v", res.Decisions[4])
	}

	// Decision 5: per-claim model override.
	if !res.Decisions[5].Accepted || store.written[1].Model != "custom-driver/v2" {
		t.Fatalf("expected per-claim model override, got dec=%+v written=%+v", res.Decisions[5], store.written[1])
	}

	// Chunk cache avoids redundant reads for the same URL.
	if store.readCalls["https://paper.example/1"] != 1 {
		t.Fatalf("expected 1 ReadChunks call for cached URL, got %d", store.readCalls["https://paper.example/1"])
	}
}

func TestSubmitClaimsDefaultExternalModelTag(t *testing.T) {
	store := newMemWritebackStore()
	store.chunks["https://paper.example/1"] = []IndexedChunk{
		{Ordinal: 0, IndexHash: "h1", Text: "Deterministic grounding prevents fabricated citations in synthesis."},
	}
	gate := NewGate(store, store, store, store)

	res, err := gate.SubmitClaims(context.Background(), "user-a", ClaimSubmission{
		Claims: []ClaimInput{{
			URL:   "https://paper.example/1",
			Claim: "Grounding stops fabricated citations.",
			Quote: "Deterministic grounding prevents fabricated citations",
		}},
	})
	if err != nil {
		t.Fatalf("SubmitClaims failed: %v", err)
	}
	if res.Accepted != 1 || store.written[0].Model != "external-agent" {
		t.Fatalf("expected default model tag external-agent, got res=%+v written=%+v", res, store.written)
	}
}

func TestSubmitSynthesisThreadEncyclopediaCitationsAndOwnership(t *testing.T) {
	now := time.Date(2026, 6, 2, 15, 30, 0, 0, time.UTC)
	store := newMemWritebackStore()
	store.accessible["user-a"] = map[string]bool{
		"https://src.example/1": true,
		"https://src.example/2": true,
	}
	store.accessible["user-b"] = map[string]bool{
		"https://src.example/1": true,
	}
	store.ownedTarget["thread-1"] = "user-a"
	store.ownedTarget["lab-1"] = "user-a"

	gate := NewGate(store, store, store, store, WithGateClock(func() time.Time { return now }))

	t.Run("thread turn with valid citations persists and stamps provenance", func(t *testing.T) {
		res, err := gate.SubmitSynthesis(context.Background(), "user-a", SynthesisSubmission{
			Kind:      SynthesisKindThreadTurn,
			TargetID:  "thread-1",
			Question:  "How do both studies compare?",
			Body:      "Study one finds speedup [1] while study two confirms stability [2]. Code `a[99]` is ignored.",
			CitedURLs: []string{"https://src.example/1", "https://src.example/2"},
			AgentName: "driver-alpha",
			Model:     "reasoner-1",
		})
		if err != nil {
			t.Fatalf("SubmitSynthesis failed: %v", err)
		}
		if !res.Accepted || res.TurnID != "turn-1" {
			t.Fatalf("expected accepted thread turn, got %+v", res)
		}
		if res.CitationCount != 2 || res.GroundedRate != 1.0 {
			t.Fatalf("expected 2 citations and 1.0 grounded rate, got %+v", res)
		}
		if len(res.GroundedURLs) != 2 || len(res.InvalidURLs) != 0 {
			t.Fatalf("unexpected url lists: %+v", res)
		}
		if res.Stamp.DriverName != "driver-alpha" || res.Stamp.Model != "reasoner-1" || !res.Stamp.VerifiedAt.Equal(now) {
			t.Fatalf("unexpected epistemic stamp: %+v", res.Stamp)
		}
		if store.syntheses[0].UpdatedBy != "driver-alpha/reasoner-1" || store.syntheses[0].DriverName != "driver-alpha" {
			t.Fatalf("expected UpdatedBy driver-alpha/reasoner-1 and DriverName driver-alpha, got %+v", store.syntheses[0])
		}
	})

	t.Run("partial invalid citation is rejected without persisting", func(t *testing.T) {
		before := len(store.syntheses)
		res, err := gate.SubmitSynthesis(context.Background(), "user-a", SynthesisSubmission{
			Kind:      SynthesisKindEncyclopedia,
			TargetID:  "lab-1",
			Question:  "Topic Summary",
			Body:      "Supported finding [1] and an unindexed reference [2].",
			CitedURLs: []string{"https://src.example/1", "https://hallucinated.example/404"},
			AgentName: "driver-alpha",
			Model:     "reasoner-1",
		})
		if err != nil {
			t.Fatalf("SubmitSynthesis failed: %v", err)
		}
		if res.Accepted {
			t.Fatalf("expected partial grounding to be rejected, got %+v", res)
		}
		if res.GroundedRate != 0.5 || len(res.GroundedURLs) != 1 || len(res.InvalidURLs) != 1 {
			t.Fatalf("expected 0.5 grounded rate with 1 valid and 1 invalid URL, got %+v", res)
		}
		if len(store.syntheses) != before {
			t.Fatalf("expected partially invalid synthesis not to be persisted")
		}
	})

	t.Run("uncited synthesis rejected without overwriting encyclopedia", func(t *testing.T) {
		before := len(store.syntheses)
		for _, tc := range []struct {
			name string
			urls []string
		}{
			{"no urls and no inline refs", nil},
			{"valid url but no inline refs", []string{"https://src.example/1"}},
		} {
			res, err := gate.SubmitSynthesis(context.Background(), "user-a", SynthesisSubmission{
				Kind:      SynthesisKindEncyclopedia,
				TargetID:  "lab-1",
				Body:      "Prose with zero inline citations.",
				CitedURLs: tc.urls,
			})
			if err != nil {
				t.Fatalf("%s: SubmitSynthesis failed: %v", tc.name, err)
			}
			if res.Accepted || res.GroundedRate != 0 || res.Reason == "" {
				t.Fatalf("%s: expected uncited rejection, got %+v", tc.name, res)
			}
		}
		if len(store.syntheses) != before {
			t.Fatalf("expected uncited synthesis not to be persisted")
		}
	})

	t.Run("out-of-bounds inline citation rejected", func(t *testing.T) {
		before := len(store.syntheses)
		res, err := gate.SubmitSynthesis(context.Background(), "user-a", SynthesisSubmission{
			Kind:      SynthesisKindThreadTurn,
			TargetID:  "thread-1",
			Body:      "Valid [1] and dangling [2].",
			CitedURLs: []string{"https://src.example/1"},
		})
		if err != nil {
			t.Fatalf("SubmitSynthesis failed: %v", err)
		}
		if res.Accepted || res.GroundedRate != 0.5 {
			t.Fatalf("expected dangling citation rejection, got %+v", res)
		}
		if len(store.syntheses) != before {
			t.Fatalf("expected dangling citation synthesis not to persist")
		}
	})

	t.Run("unreferenced invalid URL in cited_urls rejected to preserve index mapping", func(t *testing.T) {
		before := len(store.syntheses)
		res, err := gate.SubmitSynthesis(context.Background(), "user-a", SynthesisSubmission{
			Kind:      SynthesisKindThreadTurn,
			TargetID:  "thread-1",
			Body:      "Claim referencing second slot [2].",
			CitedURLs: []string{"https://hallucinated.example/404", "https://src.example/1"},
		})
		if err != nil {
			t.Fatalf("SubmitSynthesis failed: %v", err)
		}
		if res.Accepted || len(res.InvalidURLs) != 1 {
			t.Fatalf("expected rejection for invalid source URL, got %+v", res)
		}
		if len(store.syntheses) != before {
			t.Fatalf("expected synthesis with invalid source URL not to persist")
		}
	})

	t.Run("duplicate cited URLs deduplicated and inline citations rewritten consistently", func(t *testing.T) {
		res, err := gate.SubmitSynthesis(context.Background(), "user-a", SynthesisSubmission{
			Kind:      SynthesisKindEncyclopedia,
			TargetID:  "lab-1",
			Question:  "Deduped Entry",
			Body:      "First [1], duplicate [2], second [3], pair [1, 2], combo [2, 3]. Code `a[3]` stays.",
			CitedURLs: []string{"https://src.example/1", "https://src.example/1", "https://src.example/2"},
			AgentName: "driver-beta",
			Model:     "m2",
		})
		if err != nil {
			t.Fatalf("SubmitSynthesis failed: %v", err)
		}
		if !res.Accepted || len(res.GroundedURLs) != 2 {
			t.Fatalf("expected accepted deduped synthesis, got %+v", res)
		}
		got := store.syntheses[len(store.syntheses)-1]
		wantBody := "First [1], duplicate [1], second [2], pair [1], combo [1, 2]. Code `a[3]` stays."
		if got.Body != wantBody {
			t.Fatalf("rewritten body mismatch:\n got: %q\nwant: %q", got.Body, wantBody)
		}
	})

	t.Run("all invalid cited URLs rejected before persistence", func(t *testing.T) {
		before := len(store.syntheses)
		res, err := gate.SubmitSynthesis(context.Background(), "user-a", SynthesisSubmission{
			Kind:      SynthesisKindThreadTurn,
			TargetID:  "thread-1",
			Body:      "Claim backed by unknown source [1].",
			CitedURLs: []string{"https://unknown.example/fake"},
		})
		if err != nil {
			t.Fatalf("SubmitSynthesis failed: %v", err)
		}
		if res.Accepted || res.Reason != "all cited URLs are invalid or unindexed" {
			t.Fatalf("expected rejection for all invalid URLs, got %+v", res)
		}
		if len(store.syntheses) != before {
			t.Fatalf("expected rejected synthesis not to be persisted")
		}
	})

	t.Run("empty body rejected", func(t *testing.T) {
		res, err := gate.SubmitSynthesis(context.Background(), "user-a", SynthesisSubmission{
			Kind:      SynthesisKindThreadTurn,
			TargetID:  "thread-1",
			Body:      "   ",
			CitedURLs: []string{"https://src.example/1"},
		})
		if err != nil {
			t.Fatalf("SubmitSynthesis failed: %v", err)
		}
		if res.Accepted || res.Reason != "body is required" {
			t.Fatalf("expected empty body rejection, got %+v", res)
		}
	})

	t.Run("multi-user ownership check rejects another user's target", func(t *testing.T) {
		before := len(store.syntheses)
		res, err := gate.SubmitSynthesis(context.Background(), "user-b", SynthesisSubmission{
			Kind:      SynthesisKindEncyclopedia,
			TargetID:  "lab-1", // owned by user-a
			Body:      "Attempted cross-user overwrite [1].",
			CitedURLs: []string{"https://src.example/1"},
		})
		if err != nil {
			t.Fatalf("SubmitSynthesis failed: %v", err)
		}
		if res.Accepted || res.Reason != "target not found or not owned by user" {
			t.Fatalf("expected ownership rejection for user-b, got %+v", res)
		}
		if len(store.syntheses) != before {
			t.Fatalf("expected cross-user write not to persist")
		}
	})
}

func TestSubmitClaimsRejectsUnsupportedAndUnauthorizedClaims(t *testing.T) {
	store := newMemWritebackStore()
	store.chunks["https://paper.example/1"] = []IndexedChunk{
		{
			Ordinal:   0,
			IndexHash: "hash-v1",
			Text:      "Latency dropped from 120ms to 34ms after index quantization on modern GPUs.",
		},
	}
	store.claimOwners = map[string]map[string]bool{
		"user-a": {"https://paper.example/1": true},
		"user-b": {},
	}

	gate := NewGate(store, store, store, store)

	// 1. Fabricated claim and altered number attached to a real verbatim quote must be rejected.
	res, err := gate.SubmitClaims(context.Background(), "user-a", ClaimSubmission{
		Claims: []ClaimInput{
			{
				URL:   "https://paper.example/1",
				Claim: "Quantum computers break RSA encryption completely.",
				Quote: "Latency dropped from 120ms to 34ms after index quantization",
			},
			{
				URL:   "https://paper.example/1",
				Claim: "Quantization dropped latency from 120ms to 10ms.",
				Quote: "Latency dropped from 120ms to 34ms after index quantization",
			},
			{
				URL:   "https://paper.example/1",
				Claim: "Index quantization dropped latency from 120ms to 34ms.",
				Quote: "Latency dropped from 120ms to 34ms after index quantization",
			},
		},
	})
	if err != nil {
		t.Fatalf("SubmitClaims failed: %v", err)
	}
	if res.Accepted != 1 || res.Rejected != 2 {
		t.Fatalf("expected 1 accepted, 2 rejected, got %+v", res)
	}
	if res.Decisions[0].Accepted || !strings.Contains(res.Decisions[0].Reason, "claim not supported by quote") {
		t.Fatalf("expected unsupported claim rejection, got %+v", res.Decisions[0])
	}
	if res.Decisions[1].Accepted || !strings.Contains(res.Decisions[1].Reason, "number not present in quote") {
		t.Fatalf("expected mismatched number rejection, got %+v", res.Decisions[1])
	}
	if !res.Decisions[2].Accepted {
		t.Fatalf("expected supported claim to pass, got %+v", res.Decisions[2])
	}

	// 2. Unauthorized user cannot write claims to a page they do not own.
	resB, err := gate.SubmitClaims(context.Background(), "user-b", ClaimSubmission{
		Claims: []ClaimInput{
			{
				URL:   "https://paper.example/1",
				Claim: "Index quantization dropped latency from 120ms to 34ms.",
				Quote: "Latency dropped from 120ms to 34ms after index quantization",
			},
		},
	})
	if err != nil {
		t.Fatalf("SubmitClaims user-b failed: %v", err)
	}
	if resB.Accepted != 0 || resB.Rejected != 1 || resB.Decisions[0].Reason != "source not accessible to user" {
		t.Fatalf("expected ownership rejection for user-b, got %+v", resB)
	}
}

func TestSubmittedClaimsAreKeptAsExtractedOnesAre(t *testing.T) {
	store := newMemWritebackStore()
	text := "Latency dropped from 120ms\nto 34ms after index quanti-\nzation. " + strings.Repeat("Latency dropped again. ", 40)
	store.chunks["https://paper.example/1"] = []IndexedChunk{{IndexHash: "h", Text: text}}

	res, err := NewGate(store, store, store, store).SubmitClaims(context.Background(), "u", ClaimSubmission{Claims: []ClaimInput{
		{URL: "https://paper.example/1", Claim: "Latency dropped from 120ms\n to 34ms.", Quote: "latency dropped from 120ms to 34ms after index"},
		{URL: "https://paper.example/1", Claim: strings.Repeat("latency dropped again ", 40), Quote: "Latency dropped again."},
	}})
	if err != nil || res.Accepted != 2 {
		t.Fatalf("%+v, %v", res, err)
	}

	broken, long := store.written[0], store.written[1]
	if broken.Quote != "Latency dropped from 120ms to 34ms after index" || !strings.Contains(facts.Normalize(text), broken.Quote) || broken.Claim != "Latency dropped from 120ms to 34ms." {
		t.Errorf("a quote over a line break: %+v", broken)
	}
	if q := res.Decisions[0].VerifiedQuote; q != "Latency dropped from 120ms\nto 34ms after index" {
		t.Errorf("told of the quote %q, not in the page's words", q)
	}
	if n := len([]rune(long.Claim)); n != 400 || res.Decisions[1].Claim != long.Claim {
		t.Errorf("a claim of %d runes was kept, and told of as %d", n, len([]rune(res.Decisions[1].Claim)))
	}
}

func TestFormatEncyclopediaBodyPersistsSources(t *testing.T) {
	sources := []answer.Source{
		{N: 1, Result: retrieval.Result{URL: "https://src.example/1", Title: "Paper [One]"}},
		{N: 2, Result: retrieval.Result{URL: "https://src.example/2"}},
	}

	got := formatEncyclopediaBody("Finding A [1] and finding B [2].", sources)
	if !strings.Contains(got, "## Sources") ||
		!strings.Contains(got, "1. [Paper (One)](<https://src.example/1>)") ||
		!strings.Contains(got, "2. [https://src.example/2](<https://src.example/2>)") {
		t.Fatalf("expected persisted sources section, got:\n%s", got)
	}

	// Already persisted sources section should not be duplicated.
	again := formatEncyclopediaBody(got, sources)
	if strings.Count(again, "## Sources") != 1 {
		t.Fatalf("expected single ## Sources section, got:\n%s", again)
	}
}
