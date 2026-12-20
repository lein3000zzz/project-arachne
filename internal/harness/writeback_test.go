package harness

import (
	"context"
	"fmt"
	"testing"
	"time"
)

type memWritebackStore struct {
	chunks      map[string][]IndexedChunk
	readCalls   map[string]int
	written     []VerifiedClaim
	accessible  map[string]map[string]bool // userID -> url -> bool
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

func (m *memWritebackStore) WriteClaim(_ context.Context, _ string, claim VerifiedClaim) (string, error) {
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
		if store.syntheses[0].UpdatedBy != "driver-alpha/reasoner-1" {
			t.Fatalf("expected UpdatedBy driver-alpha/reasoner-1, got %q", store.syntheses[0].UpdatedBy)
		}
	})

	t.Run("encyclopedia with partial invalid citation records grounded rate", func(t *testing.T) {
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
		if !res.Accepted {
			t.Fatalf("expected partial grounding to be accepted, got %+v", res)
		}
		if res.GroundedRate != 0.5 || len(res.GroundedURLs) != 1 || len(res.InvalidURLs) != 1 {
			t.Fatalf("expected 0.5 grounded rate with 1 valid and 1 invalid URL, got %+v", res)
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
