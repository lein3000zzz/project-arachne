package diagnostics

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"web-crawler/internal/labs"
)

const maxOwnerProvenanceLabs = 20

// OwnerLabFinder locates labs owned by a user that contain a given fact or page URL.
type OwnerLabFinder interface {
	FindOwnerLabs(ctx context.Context, ownerID string, q ProvenanceQuery) ([]string, error)
}

// OwnerProvenanceStore directly resolves provenance across all labs owned by a user.
type OwnerProvenanceStore interface {
	OwnerProvenance(ctx context.Context, ownerID string, q ProvenanceQuery) (ProvenanceChain, error)
}

var (
	_ OwnerLabFinder       = (*PostgresStore)(nil)
	_ OwnerProvenanceStore = (*PostgresStore)(nil)
)

// OwnerProvenance resolves a claim's provenance across every lab owned by ownerID
// without requiring a single lab_id. Returns ErrNotFound when none of the owner's
// labs contain the target fact or source URL.
func (s *Service) OwnerProvenance(ctx context.Context, ownerID string, q ProvenanceQuery) (ProvenanceChain, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return ProvenanceChain{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if strings.TrimSpace(q.FactID) == "" && strings.TrimSpace(q.URL) == "" {
		return ProvenanceChain{}, fmt.Errorf("%w: fact_id or url is required", ErrInvalid)
	}

	ctx, cancel := context.WithTimeout(ctx, diagnosticsTimeout)
	defer cancel()

	if finder, ok := s.store.(OwnerLabFinder); ok {
		return ownerProvenanceWith(ctx, s.store, finder, ownerID, q)
	}
	if ownerStore, ok := s.store.(OwnerProvenanceStore); ok {
		return ownerStore.OwnerProvenance(ctx, ownerID, q)
	}

	return ProvenanceChain{}, ErrNotFound
}

func ownerProvenanceWith(ctx context.Context, snapshots Store, finder OwnerLabFinder, ownerID string, q ProvenanceQuery) (ProvenanceChain, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return ProvenanceChain{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if strings.TrimSpace(q.FactID) == "" && strings.TrimSpace(q.URL) == "" {
		return ProvenanceChain{}, fmt.Errorf("%w: fact_id or url is required", ErrInvalid)
	}

	labIDs, err := finder.FindOwnerLabs(ctx, ownerID, q)
	if err != nil {
		return ProvenanceChain{}, err
	}
	if len(labIDs) == 0 {
		return ProvenanceChain{}, ErrNotFound
	}

	snaps := make([]LabSnapshot, 0, len(labIDs))
	seenLab := make(map[string]bool, len(labIDs))
	for _, labID := range labIDs {
		labID = strings.TrimSpace(labID)
		if labID == "" || seenLab[labID] {
			continue
		}
		seenLab[labID] = true

		snap, err := snapshots.LabSnapshot(ctx, ownerID, labID)
		if errors.Is(err, labs.ErrNotFound) {
			continue
		}
		if err != nil {
			return ProvenanceChain{}, err
		}
		snaps = append(snaps, snap)
	}

	if len(snaps) == 0 {
		return ProvenanceChain{}, ErrNotFound
	}

	merged := mergeSnapshots(snaps)
	return buildProvenanceFrom(analyzeLab(merged), q)
}

func mergeSnapshots(snaps []LabSnapshot) LabSnapshot {
	if len(snaps) == 0 {
		return LabSnapshot{}
	}
	if len(snaps) == 1 {
		return snaps[0]
	}

	type linkKey struct {
		a, b, rel string
	}
	type artKey struct {
		id  string
		ver int
	}

	seenPages := make(map[string]bool)
	seenFacts := make(map[string]bool)
	seenLinks := make(map[linkKey]bool)
	seenHyps := make(map[string]bool)
	seenArts := make(map[artKey]bool)

	var merged LabSnapshot
	for _, snap := range snaps {
		for _, p := range snap.Pages {
			if seenPages[p.URL] {
				continue
			}
			seenPages[p.URL] = true
			merged.Pages = append(merged.Pages, p)
		}
		for _, f := range snap.Facts {
			if seenFacts[f.ID] {
				continue
			}
			seenFacts[f.ID] = true
			merged.Facts = append(merged.Facts, f)
		}
		for _, lk := range snap.FactLinks {
			a, b := lk.A, lk.B
			if a > b {
				a, b = b, a
			}
			key := linkKey{a: a, b: b, rel: lk.Relation}
			if seenLinks[key] {
				continue
			}
			seenLinks[key] = true
			merged.FactLinks = append(merged.FactLinks, lk)
		}
		for _, h := range snap.Hypotheses {
			if seenHyps[h.ID] {
				continue
			}
			seenHyps[h.ID] = true
			merged.Hypotheses = append(merged.Hypotheses, h)
		}
		for _, av := range snap.Artifacts {
			key := artKey{id: av.ArtifactID, ver: av.Version}
			if seenArts[key] {
				continue
			}
			seenArts[key] = true
			merged.Artifacts = append(merged.Artifacts, av)
		}
	}

	slices.SortFunc(merged.Pages, func(a, b PageRecord) int {
		return cmp.Compare(a.URL, b.URL)
	})
	slices.SortFunc(merged.Facts, func(a, b FactRecord) int {
		if a.Stale != b.Stale {
			if !a.Stale {
				return -1
			}
			return 1
		}
		return cmp.Or(
			cmp.Compare(a.URL, b.URL),
			cmp.Compare(a.Ordinal, b.Ordinal),
			cmp.Compare(a.ID, b.ID),
		)
	})

	return merged
}
