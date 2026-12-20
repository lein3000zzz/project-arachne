package diagnostics

import (
	"context"
	"errors"
	"slices"
	"testing"
	"web-crawler/internal/hypotheses"
	"web-crawler/internal/labs"
)

type ownerFakeStore struct {
	// owner -> labID -> LabSnapshot
	labs        map[string]map[string]LabSnapshot
	findCalls   int
	snapCalls   int
	deletedLabs map[string]bool
	findErr     error
}

func (f *ownerFakeStore) LabSnapshot(_ context.Context, ownerID, labID string) (LabSnapshot, error) {
	f.snapCalls++
	if f.deletedLabs[labID] {
		return LabSnapshot{}, labs.ErrNotFound
	}
	byLab, ok := f.labs[ownerID]
	if !ok {
		return LabSnapshot{}, labs.ErrNotFound
	}
	snap, ok := byLab[labID]
	if !ok {
		return LabSnapshot{}, labs.ErrNotFound
	}
	return snap, nil
}

func (f *ownerFakeStore) FindOwnerLabs(_ context.Context, ownerID string, q ProvenanceQuery) ([]string, error) {
	f.findCalls++
	if f.findErr != nil {
		return nil, f.findErr
	}
	byLab, ok := f.labs[ownerID]
	if !ok {
		return nil, nil
	}

	targetURL := q.URL
	if q.FactID != "" {
		foundURL := ""
		for _, snap := range byLab {
			for _, fact := range snap.Facts {
				if fact.ID == q.FactID {
					foundURL = fact.URL
					break
				}
			}
			if foundURL != "" {
				break
			}
		}
		if foundURL == "" {
			return nil, ErrNotFound
		}
		targetURL = foundURL
	}

	var matched []string
	for labID, snap := range byLab {
		for _, p := range snap.Pages {
			if p.URL == targetURL {
				matched = append(matched, labID)
				break
			}
		}
	}
	slices.Sort(matched)
	return matched, nil
}

func TestOwnerProvenanceLookupAndCrossLabMerge(t *testing.T) {
	t.Parallel()

	store := &ownerFakeStore{
		labs: map[string]map[string]LabSnapshot{
			"owner-1": {
				"lab-consensus": {
					Pages: []PageRecord{
						{URL: "https://raft.dev/paper", Host: "raft.dev", Title: "Raft Paper", PublishedAt: dateUTC(2014, 6, 1), ReviewDecision: "index"},
						{URL: "https://mit.edu/raft", Host: "mit.edu", Title: "MIT Raft Guide", PublishedAt: dateUTC(2020, 3, 1), ReviewDecision: "index"},
					},
					Facts: []FactRecord{
						{ID: "f-raft-1", URL: "https://raft.dev/paper", Claim: "Raft guarantees safety during network partitions.", About: "Raft safety", Quote: "Raft guarantees safety during network partitions via leader completeness."},
						{ID: "f-raft-2", URL: "https://mit.edu/raft", Claim: "Raft preserves safety under partitions.", About: "Raft safety", Quote: "Even when networks split, Raft preserves safety."},
					},
					FactLinks: []FactLinkRecord{
						{A: "f-raft-1", B: "f-raft-2", Relation: relationSame},
					},
					Hypotheses: []HypothesisRecord{
						{
							ID:        "h-1",
							Statement: "Raft is safe under arbitrary network partitions",
							Status:    "supported",
							Dossier: &hypotheses.Dossier{
								Supports: []hypotheses.EvidenceItem{{FactID: "f-raft-1", URL: "https://raft.dev/paper"}},
							},
						},
					},
				},
				"lab-databases": {
					Pages: []PageRecord{
						{URL: "https://raft.dev/paper", Host: "raft.dev", Title: "Raft Paper", PublishedAt: dateUTC(2014, 6, 1), ReviewDecision: "index"},
						{URL: "https://jepsen.io/raft", Host: "jepsen.io", Title: "Jepsen Analysis", PublishedAt: dateUTC(2023, 5, 1), ReviewDecision: "index"},
						{URL: "https://undigested.dev/note", Host: "undigested.dev", Title: "Field Note", PublishedAt: dateUTC(2025, 1, 10), ReviewDecision: "index"},
					},
					Facts: []FactRecord{
						{ID: "f-raft-1", URL: "https://raft.dev/paper", Claim: "Raft guarantees safety during network partitions.", About: "Raft safety", Quote: "Raft guarantees safety during network partitions via leader completeness."},
						{ID: "f-jepsen-1", URL: "https://jepsen.io/raft", Claim: "Some Raft implementations lose data during asymmetric partitions.", About: "Raft safety", Quote: "Jepsen observed stale reads in real Raft deployments under asymmetric partitions."},
					},
					FactLinks: []FactLinkRecord{
						{A: "f-raft-1", B: "f-jepsen-1", Relation: relationContradict},
					},
					Artifacts: []ArtifactVersionRecord{
						{
							ArtifactID: "art-1",
							Title:      "Consensus Report",
							Kind:       "brief",
							Version:    1,
							Status:     "ready",
							Sources:    []ArtifactSourceRef{{N: 1, URL: "https://raft.dev/paper", Title: "Raft Paper"}},
							Sections:   []ArtifactSectionRef{{Heading: "Safety", Claims: []ArtifactClaimRef{{Text: "Raft safety", Sources: []int{1}}}}},
						},
					},
				},
			},
			"owner-2": {
				"lab-other": {
					Pages: []PageRecord{
						{URL: "https://other.org/doc", Host: "other.org", Title: "Other Doc", ReviewDecision: "index"},
					},
					Facts: []FactRecord{
						{ID: "f-other", URL: "https://other.org/doc", Claim: "Other claim.", Quote: "Other quote text."},
					},
				},
			},
		},
	}

	svc := NewService(store)

	t.Run("merges provenance across multiple owned labs by fact_id", func(t *testing.T) {
		chain, err := svc.OwnerProvenance(context.Background(), "owner-1", ProvenanceQuery{FactID: "f-raft-1"})
		if err != nil {
			t.Fatalf("OwnerProvenance by fact_id: %v", err)
		}
		if chain.Claim.FactID != "f-raft-1" {
			t.Errorf("FactID = %q, want f-raft-1", chain.Claim.FactID)
		}
		if chain.Claim.IndependentTexts != 2 {
			t.Errorf("IndependentTexts = %d, want 2 (from lab-consensus merge)", chain.Claim.IndependentTexts)
		}
		if len(chain.Contradictions) != 1 || chain.Contradictions[0].FactID != "f-jepsen-1" {
			t.Errorf("expected contradiction from lab-databases; got %+v", chain.Contradictions)
		}
		if len(chain.DownstreamImpact.Hypotheses) != 1 || chain.DownstreamImpact.Hypotheses[0].ID != "h-1" {
			t.Errorf("expected hypothesis impact from lab-consensus; got %+v", chain.DownstreamImpact.Hypotheses)
		}
		if len(chain.DownstreamImpact.Artifacts) != 1 || chain.DownstreamImpact.Artifacts[0].ArtifactID != "art-1" {
			t.Errorf("expected artifact impact from lab-databases; got %+v", chain.DownstreamImpact.Artifacts)
		}
		if chain.EpistemicStatus.Status != EpistemicContested {
			t.Errorf("EpistemicStatus = %q, want contested", chain.EpistemicStatus.Status)
		}
	})

	t.Run("resolves by url and quote without lab_id", func(t *testing.T) {
		chain, err := svc.OwnerProvenance(context.Background(), "owner-1", ProvenanceQuery{
			URL:   "https://raft.dev/paper",
			Quote: "leader completeness",
		})
		if err != nil {
			t.Fatalf("OwnerProvenance by url+quote: %v", err)
		}
		if chain.Claim.FactID != "f-raft-1" || len(chain.SupportCluster) != 2 {
			t.Errorf("unexpected url+quote chain: %+v", chain)
		}
	})

	t.Run("synthesizes chain for undigested owned page with quote", func(t *testing.T) {
		chain, err := svc.OwnerProvenance(context.Background(), "owner-1", ProvenanceQuery{
			URL:   "https://undigested.dev/note",
			Quote: "Direct field quote from an undigested topic page.",
		})
		if err != nil {
			t.Fatalf("OwnerProvenance undigested: %v", err)
		}
		if chain.EpistemicStatus.Status != EpistemicSingleSource || len(chain.SupportCluster) != 1 || chain.SupportCluster[0].URL != "https://undigested.dev/note" {
			t.Errorf("unexpected undigested chain: %+v", chain)
		}
	})

	t.Run("enforces owner isolation", func(t *testing.T) {
		if _, err := svc.OwnerProvenance(context.Background(), "owner-2", ProvenanceQuery{FactID: "f-raft-1"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("cross-owner fact lookup err = %v, want ErrNotFound", err)
		}
		if _, err := svc.OwnerProvenance(context.Background(), "owner-2", ProvenanceQuery{URL: "https://raft.dev/paper"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("cross-owner url lookup err = %v, want ErrNotFound", err)
		}
		if _, err := svc.OwnerProvenance(context.Background(), "owner-1", ProvenanceQuery{URL: "https://not-owned.dev/page"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("missing url err = %v, want ErrNotFound", err)
		}
	})

	t.Run("validates empty owner and empty query before store access", func(t *testing.T) {
		before := store.findCalls
		if _, err := svc.OwnerProvenance(context.Background(), "", ProvenanceQuery{FactID: "f-raft-1"}); !errors.Is(err, ErrInvalid) {
			t.Errorf("empty owner err = %v, want ErrInvalid", err)
		}
		if _, err := svc.OwnerProvenance(context.Background(), "owner-1", ProvenanceQuery{}); !errors.Is(err, ErrInvalid) {
			t.Errorf("empty query err = %v, want ErrInvalid", err)
		}
		if store.findCalls != before {
			t.Errorf("validation should fail before FindOwnerLabs; calls jumped from %d to %d", before, store.findCalls)
		}
	})
}

func TestOwnerProvenanceDeletedLabAndMinimalStoreFallback(t *testing.T) {
	t.Parallel()

	t.Run("skips concurrently deleted lab", func(t *testing.T) {
		store := &ownerFakeStore{
			labs: map[string]map[string]LabSnapshot{
				"owner-1": {
					"lab-gone": {
						Pages: []PageRecord{{URL: "https://a.dev/1", Host: "a.dev", Title: "A"}},
					},
					"lab-live": {
						Pages: []PageRecord{{URL: "https://a.dev/1", Host: "a.dev", Title: "A", ReviewDecision: "index"}},
						Facts: []FactRecord{{ID: "f1", URL: "https://a.dev/1", Claim: "Live claim.", Quote: "Live quote text."}},
					},
				},
			},
			deletedLabs: map[string]bool{"lab-gone": true},
		}
		svc := NewService(store)

		chain, err := svc.OwnerProvenance(context.Background(), "owner-1", ProvenanceQuery{URL: "https://a.dev/1"})
		if err != nil {
			t.Fatalf("expected fallback to remaining live lab; got %v", err)
		}
		if chain.Claim.FactID != "f1" {
			t.Errorf("FactID = %q, want f1", chain.Claim.FactID)
		}

		// When all matched labs are deleted, returns ErrNotFound.
		store.deletedLabs["lab-live"] = true
		if _, err := svc.OwnerProvenance(context.Background(), "owner-1", ProvenanceQuery{URL: "https://a.dev/1"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("all deleted labs err = %v, want ErrNotFound", err)
		}
	})

	t.Run("store without OwnerLabFinder returns ErrNotFound", func(t *testing.T) {
		svc := NewService(&stubStore{})
		if _, err := svc.OwnerProvenance(context.Background(), "owner-1", ProvenanceQuery{URL: "https://a.dev/1"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("minimal store err = %v, want ErrNotFound", err)
		}
	})
}
