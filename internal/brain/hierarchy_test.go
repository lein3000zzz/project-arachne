package brain

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeHierarchyStore struct {
	*fakeStore
	relations map[string][]ThemeRelation // ownerID -> relations
	threads   map[uuid.UUID]int          // topicID -> thread count
	concepts  map[uuid.UUID][]uuid.UUID  // topicID -> concept IDs
}

func newFakeHierarchyStore() *fakeHierarchyStore {
	return &fakeHierarchyStore{
		fakeStore: newFakeStore(),
		relations: make(map[string][]ThemeRelation),
		threads:   make(map[uuid.UUID]int),
		concepts:  make(map[uuid.UUID][]uuid.UUID),
	}
}

func (f *fakeHierarchyStore) ListThemeRelations(_ context.Context, ownerID string) ([]ThemeRelation, error) {
	if f.err != nil {
		return nil, f.err
	}
	return slices.Clone(f.relations[ownerID]), nil
}

func (f *fakeHierarchyStore) UpsertThemeRelation(_ context.Context, ownerID string, parentID, childID uuid.UUID, relation string) error {
	if f.err != nil {
		return f.err
	}
	rel, err := NormalizeRelation(relation)
	if err != nil {
		return err
	}
	pt, okP := f.topics[parentID]
	ct, okC := f.topics[childID]
	if !okP || !okC || pt.ownerID != ownerID || ct.ownerID != ownerID {
		return ErrNotFound
	}
	if rel == RelationContains && WouldCreateCycle(f.relations[ownerID], parentID, childID) {
		return ErrCycle
	}

	rels := f.relations[ownerID]
	for i := range rels {
		if rels[i].ParentID == parentID && rels[i].ChildID == childID {
			rels[i].Relation = rel
			f.relations[ownerID] = rels
			return nil
		}
	}
	f.relations[ownerID] = append(rels, ThemeRelation{
		ParentID:  parentID,
		ChildID:   childID,
		Relation:  rel,
		CreatedAt: time.Now().UTC(),
	})
	return nil
}

func (f *fakeHierarchyStore) DeleteThemeRelation(_ context.Context, ownerID string, parentID, childID uuid.UUID) error {
	if f.err != nil {
		return f.err
	}
	pt, okP := f.topics[parentID]
	ct, okC := f.topics[childID]
	if (!okP || pt.ownerID != ownerID) && (!okC || ct.ownerID != ownerID) {
		return ErrNotFound
	}

	rels := f.relations[ownerID]
	kept := make([]ThemeRelation, 0, len(rels))
	for _, r := range rels {
		if r.ParentID == parentID && r.ChildID == childID {
			continue
		}
		kept = append(kept, r)
	}
	f.relations[ownerID] = kept
	return nil
}

func (f *fakeHierarchyStore) SharedSourceCounts(_ context.Context, ownerID string, topicID uuid.UUID) (map[uuid.UUID]int, error) {
	if f.err != nil {
		return nil, f.err
	}
	ft, ok := f.topics[topicID]
	if !ok || ft.ownerID != ownerID {
		return nil, ErrNotFound
	}
	targetURLs := make(map[string]struct{})
	for _, u := range f.topicURLs(ft) {
		targetURLs[u] = struct{}{}
	}
	out := make(map[uuid.UUID]int)
	for id, other := range f.topics {
		if id == topicID || other.ownerID != ownerID {
			continue
		}
		n := 0
		for _, u := range f.topicURLs(other) {
			if _, ok := targetURLs[u]; ok {
				n++
			}
		}
		if n > 0 {
			out[id] = n
		}
	}
	return out, nil
}

func (f *fakeHierarchyStore) MergeThemes(_ context.Context, ownerID string, targetID, sourceID uuid.UUID) (MergeResult, error) {
	if f.err != nil {
		return MergeResult{}, f.err
	}
	target, okT := f.topics[targetID]
	source, okS := f.topics[sourceID]
	if !okT || !okS || target.ownerID != ownerID || source.ownerID != ownerID {
		return MergeResult{}, ErrNotFound
	}

	movedSources := 0
	for _, u := range source.sourcePages {
		if !slices.Contains(target.sourcePages, u) {
			target.sourcePages = append(target.sourcePages, u)
			movedSources++
		}
	}

	movedPages := 0
	for u, by := range source.taggedPages {
		if _, exists := target.taggedPages[u]; !exists {
			target.taggedPages[u] = by
			movedPages++
		}
	}

	for _, title := range source.sourceTitles {
		if !slices.Contains(target.sourceTitles, title) {
			target.sourceTitles = append(target.sourceTitles, title)
		}
	}
	for _, sub := range source.subtopics {
		if !slices.Contains(target.subtopics, sub) {
			target.subtopics = append(target.subtopics, sub)
		}
	}
	for _, subj := range source.subjects {
		if !slices.Contains(target.subjects, subj) {
			target.subjects = append(target.subjects, subj)
		}
	}

	movedThreads := f.threads[sourceID]
	f.threads[targetID] += movedThreads
	delete(f.threads, sourceID)

	movedConcepts := 0
	for _, cid := range f.concepts[sourceID] {
		if !slices.Contains(f.concepts[targetID], cid) {
			f.concepts[targetID] = append(f.concepts[targetID], cid)
			movedConcepts++
		}
	}
	delete(f.concepts, sourceID)

	// Reparent relations onto targetID without self-loops, duplicates, or cycles.
	var kept, touching []ThemeRelation
	seenPairs := make(map[[2]uuid.UUID]struct{})
	for _, rel := range f.relations[ownerID] {
		if rel.ParentID == sourceID || rel.ChildID == sourceID {
			touching = append(touching, rel)
			continue
		}
		kept = append(kept, rel)
		seenPairs[[2]uuid.UUID{rel.ParentID, rel.ChildID}] = struct{}{}
	}
	for _, rel := range touching {
		np, nc := rel.ParentID, rel.ChildID
		if np == sourceID {
			np = targetID
		}
		if nc == sourceID {
			nc = targetID
		}
		if np == nc {
			continue
		}
		pair := [2]uuid.UUID{np, nc}
		if _, dup := seenPairs[pair]; dup {
			continue
		}
		if isContainsRelation(rel.Relation) && WouldCreateCycle(kept, np, nc) {
			continue
		}
		seenPairs[pair] = struct{}{}
		kept = append(kept, ThemeRelation{ParentID: np, ChildID: nc, Relation: rel.Relation, CreatedAt: rel.CreatedAt})
	}
	f.relations[ownerID] = kept

	target.summary.Tags = NormalizeTags(append(target.summary.Tags, source.summary.Tags...))
	target.rejectedTags = NormalizeTags(append(target.rejectedTags, source.rejectedTags...))
	delete(f.topics, sourceID)

	return MergeResult{
		TargetID:       targetID,
		MergedSourceID: sourceID,
		TargetName:     target.summary.Name,
		MovedSources:   movedSources,
		MovedPages:     movedPages,
		MovedThreads:   movedThreads,
		MovedConcepts:  movedConcepts,
		Tags:           slices.Clone(target.summary.Tags),
	}, nil
}

func TestWouldCreateCycle(t *testing.T) {
	a, b, c, d := testUUID(1), testUUID(2), testUUID(3), testUUID(4)

	t.Run("self loop is a cycle", func(t *testing.T) {
		if !WouldCreateCycle(nil, a, a) {
			t.Fatalf("expected self-loop to be detected as cycle")
		}
	})

	t.Run("direct and transitive cycles", func(t *testing.T) {
		rels := []ThemeRelation{
			{ParentID: a, ChildID: b, Relation: RelationContains},
			{ParentID: b, ChildID: c, Relation: RelationContains},
		}
		if !WouldCreateCycle(rels, b, a) {
			t.Fatalf("expected direct reverse edge b->a to create cycle")
		}
		if !WouldCreateCycle(rels, c, a) {
			t.Fatalf("expected transitive edge c->a to create cycle")
		}
		if WouldCreateCycle(rels, a, c) {
			t.Fatalf("shortcut a->c in DAG must not be flagged as cycle")
		}
	})

	t.Run("diamond DAG allows multiple parents", func(t *testing.T) {
		rels := []ThemeRelation{
			{ParentID: a, ChildID: b, Relation: RelationContains},
			{ParentID: a, ChildID: c, Relation: RelationContains},
			{ParentID: b, ChildID: d, Relation: RelationContains},
		}
		if WouldCreateCycle(rels, c, d) {
			t.Fatalf("diamond edge c->d must not create cycle")
		}
		rels = append(rels, ThemeRelation{ParentID: c, ChildID: d, Relation: RelationContains})
		if !WouldCreateCycle(rels, d, a) {
			t.Fatalf("closing edge d->a must create cycle")
		}
	})

	t.Run("related edges are non-hierarchical", func(t *testing.T) {
		rels := []ThemeRelation{
			{ParentID: b, ChildID: a, Relation: RelationRelated},
			{ParentID: c, ChildID: b, Relation: RelationRelated},
		}
		if WouldCreateCycle(rels, a, c) {
			t.Fatalf("related edges must not block contains edge a->c")
		}
	})
}

func TestExpandDescendants(t *testing.T) {
	a, b, c, d, e := testUUID(1), testUUID(2), testUUID(3), testUUID(4), testUUID(5)
	rels := []ThemeRelation{
		{ParentID: a, ChildID: b, Relation: RelationContains},
		{ParentID: a, ChildID: c, Relation: RelationContains},
		{ParentID: b, ChildID: d, Relation: RelationContains},
		{ParentID: c, ChildID: d, Relation: RelationContains},
		{ParentID: a, ChildID: e, Relation: RelationRelated},
	}

	got := ExpandDescendants(rels, []uuid.UUID{a})
	want := []uuid.UUID{a, b, c, d}
	if !slices.Equal(got, want) {
		t.Fatalf("ExpandDescendants(a) = %v, want %v", got, want)
	}

	if slices.Contains(got, e) {
		t.Fatalf("ExpandDescendants must not follow 'related' edges")
	}

	// Empty or nil seeds return nil.
	if res := ExpandDescendants(rels, []uuid.UUID{uuid.Nil}); len(res) != 0 {
		t.Fatalf("expected empty expansion for nil seed, got %v", res)
	}

	// Malformed cyclic input still terminates cleanly.
	cyclic := []ThemeRelation{
		{ParentID: a, ChildID: b, Relation: RelationContains},
		{ParentID: b, ChildID: a, Relation: RelationContains},
	}
	gotCyclic := ExpandDescendants(cyclic, []uuid.UUID{a})
	if !slices.Equal(gotCyclic, []uuid.UUID{a, b}) {
		t.Fatalf("cyclic ExpandDescendants = %v, want [a b]", gotCyclic)
	}
}

func TestComputeThemeOverlaps(t *testing.T) {
	tFrance := TopicSummary{
		ID:        testUUID(10),
		Name:      "France History",
		Tags:      []string{"france", "history"},
		PageCount: 15,
	}
	tNapoleonFrance := TopicSummary{
		ID:        testUUID(11),
		Name:      "Napoleon France History",
		Tags:      []string{"france", "history", "napoleon"},
		PageCount: 6,
	}
	tNapoleonDup := TopicSummary{
		ID:        testUUID(12),
		Name:      "History of Napoleon in France",
		Tags:      []string{"france", "history", "napoleon"},
		PageCount: 5,
	}
	tNapoleonShort := TopicSummary{
		ID:          testUUID(13),
		Name:        "Napoleon History",
		Description: "Military campaigns of Napoleon in France",
		Tags:        []string{"history", "napoleon"},
		PageCount:   4,
	}
	tRome := TopicSummary{
		ID:        testUUID(14),
		Name:      "Roman Republic",
		Tags:      []string{"history", "rome"},
		PageCount: 8,
	}
	tRust := TopicSummary{
		ID:        testUUID(15),
		Name:      "Rust Async Runtime",
		Tags:      []string{"rust", "async"},
		PageCount: 12,
	}

	all := []TopicSummary{tFrance, tNapoleonFrance, tNapoleonDup, tNapoleonShort, tRome, tRust}

	t.Run("merge near-identical title and nest under broader parent", func(t *testing.T) {
		overlaps := ComputeThemeOverlaps(tNapoleonFrance, all, nil, map[uuid.UUID]int{
			tNapoleonDup.ID: 4,
			tFrance.ID:      2,
		})

		byID := make(map[uuid.UUID]ThemeOverlap, len(overlaps))
		for _, ov := range overlaps {
			byID[ov.OtherTopicID] = ov
		}

		if ov, ok := byID[tNapoleonDup.ID]; !ok || ov.Action != OverlapMerge {
			t.Fatalf("expected merge for near-identical topic, got %+v (ok=%v)", ov, ok)
		}
		if ov, ok := byID[tFrance.ID]; !ok || ov.Action != OverlapNestUnder {
			t.Fatalf("expected nest_under for broader 'France History', got %+v (ok=%v)", ov, ok)
		}
		if ov, ok := byID[tRome.ID]; !ok || ov.Action != OverlapLink {
			t.Fatalf("expected link for cross-cutting '#history' topic, got %+v (ok=%v)", ov, ok)
		}
		if _, leaked := byID[tRust.ID]; leaked {
			t.Fatalf("unrelated Rust topic should not appear in overlaps: %+v", overlaps)
		}

		// Verify descending score order.
		for i := 1; i < len(overlaps); i++ {
			if overlaps[i].Score > overlaps[i-1].Score {
				t.Fatalf("overlaps not sorted by score desc: %+v", overlaps)
			}
		}
	})

	t.Run("absorb_child when creating broader theme over existing narrower theme", func(t *testing.T) {
		overlaps := ComputeThemeOverlaps(tFrance, []TopicSummary{tFrance, tNapoleonShort, tRust}, nil, nil)
		if len(overlaps) != 1 {
			t.Fatalf("expected 1 overlap, got %+v", overlaps)
		}
		if overlaps[0].OtherTopicID != tNapoleonShort.ID || overlaps[0].Action != OverlapAbsorbChild {
			t.Fatalf("expected absorb_child for Napoleon History under France History, got %+v", overlaps[0])
		}
	})

	t.Run("merge on high source and tag overlap despite different titles", func(t *testing.T) {
		tA := TopicSummary{ID: testUUID(20), Name: "Cell Chemistry", Tags: []string{"battery", "electrolyte"}, PageCount: 10}
		tB := TopicSummary{ID: testUUID(21), Name: "EV Energy Storage", Tags: []string{"battery", "electrolyte"}, PageCount: 10}
		overlaps := ComputeThemeOverlaps(tA, []TopicSummary{tA, tB}, nil, map[uuid.UUID]int{tB.ID: 8})
		if len(overlaps) != 1 || overlaps[0].Action != OverlapMerge {
			t.Fatalf("expected merge from high source+tag overlap, got %+v", overlaps)
		}
	})

	t.Run("skips already connected pairs in either direction", func(t *testing.T) {
		existing := []ThemeRelation{
			{ParentID: tFrance.ID, ChildID: tNapoleonFrance.ID, Relation: RelationContains},
			{ParentID: tNapoleonFrance.ID, ChildID: tRome.ID, Relation: RelationRelated},
		}
		overlaps := ComputeThemeOverlaps(tNapoleonFrance, all, existing, nil)
		for _, ov := range overlaps {
			if ov.OtherTopicID == tFrance.ID || ov.OtherTopicID == tRome.ID {
				t.Fatalf("already-connected topic %s should be skipped, got %+v", ov.OtherName, overlaps)
			}
		}
	})
}

func TestServiceHierarchyResolveAndMerge(t *testing.T) {
	store := newFakeHierarchyStore()
	svc := NewService(store)
	ctx := context.Background()

	tRoot, tChildA, tChildB, tGrand, tRelated, tBob := testUUID(1), testUUID(2), testUUID(3), testUUID(4), testUUID(5), testUUID(99)

	store.addTopic("alice", TopicSummary{ID: tRoot, Name: "France History", Tags: []string{"france", "history"}},
		"https://france.example/root")
	store.addTopic("alice", TopicSummary{ID: tChildA, Name: "Napoleon France History", Tags: []string{"napoleon", "history"}},
		"https://napoleon.example/1", "https://shared.example/1")
	store.addTopic("alice", TopicSummary{ID: tChildB, Name: "French Revolution", Tags: []string{"revolution", "history"}},
		"https://rev.example/1")
	store.addTopic("alice", TopicSummary{ID: tGrand, Name: "Waterloo Campaign", Tags: []string{"waterloo", "napoleon"}},
		"https://waterloo.example/1")
	store.addTopic("alice", TopicSummary{ID: tRelated, Name: "British Navy", Tags: []string{"navy", "history"}},
		"https://navy.example/1")
	store.addTopic("bob", TopicSummary{ID: tBob, Name: "Bob Secret"},
		"https://bob.example/1")

	store.claimCounts["https://france.example/root"] = 2
	store.claimCounts["https://napoleon.example/1"] = 3
	store.claimCounts["https://shared.example/1"] = 4
	store.claimCounts["https://rev.example/1"] = 5
	store.claimCounts["https://waterloo.example/1"] = 6
	store.claimCounts["https://navy.example/1"] = 7

	// Nest DAG: tRoot -> tChildA -> tGrand, tRoot -> tChildB, and tRoot -related-> tRelated.
	if err := svc.NestTheme(ctx, "alice", tRoot, tChildA, ""); err != nil {
		t.Fatalf("NestTheme root->childA: %v", err)
	}
	if err := svc.NestTheme(ctx, "alice", tChildA, tGrand, RelationContains); err != nil {
		t.Fatalf("NestTheme childA->grand: %v", err)
	}
	if err := svc.NestTheme(ctx, "alice", tRoot, tChildB, RelationContains); err != nil {
		t.Fatalf("NestTheme root->childB: %v", err)
	}
	if err := svc.NestTheme(ctx, "alice", tRoot, tRelated, RelationRelated); err != nil {
		t.Fatalf("NestTheme root-related->related: %v", err)
	}

	// Cycle rejection and ownership enforcement.
	if err := svc.NestTheme(ctx, "alice", tGrand, tRoot, RelationContains); !errors.Is(err, ErrCycle) {
		t.Fatalf("expected ErrCycle for grand->root, got %v", err)
	}
	if err := svc.NestTheme(ctx, "alice", tRoot, tRoot, RelationContains); !errors.Is(err, ErrCycle) {
		t.Fatalf("expected ErrCycle for self-loop, got %v", err)
	}
	if err := svc.NestTheme(ctx, "alice", tRoot, tBob, RelationContains); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for bob's topic, got %v", err)
	}
	if err := svc.NestTheme(ctx, "alice", tRoot, tChildA, "invalid"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad relation, got %v", err)
	}

	// GetHierarchy returns roots (tRoot and tRelated; tRelated is not contained) and adjacency maps.
	hier, err := svc.GetHierarchy(ctx, "alice")
	if err != nil {
		t.Fatalf("GetHierarchy: %v", err)
	}
	if !slices.Contains(hier.Roots, tRoot) || !slices.Contains(hier.Roots, tRelated) {
		t.Fatalf("expected tRoot and tRelated in roots, got %v", hier.Roots)
	}
	if slices.Contains(hier.Roots, tChildA) || slices.Contains(hier.Roots, tGrand) {
		t.Fatalf("nested topics must not be roots: %v", hier.Roots)
	}
	if len(hier.ChildrenByParent[tRoot.String()]) != 2 {
		t.Fatalf("expected 2 contains children under tRoot, got %v", hier.ChildrenByParent[tRoot.String()])
	}

	// Resolve(Include: [tRoot]) automatically expands descendants along 'contains', not 'related'.
	resAll, err := svc.Resolve(ctx, "alice", ScopeFilter{Include: []uuid.UUID{tRoot}})
	if err != nil {
		t.Fatalf("Resolve parent: %v", err)
	}
	wantAll := []string{
		"https://france.example/root",
		"https://napoleon.example/1",
		"https://rev.example/1",
		"https://shared.example/1",
		"https://waterloo.example/1",
	}
	if !slices.Equal(resAll.PageURLs, wantAll) {
		t.Fatalf("Resolve(parent) PageURLs = %v, want %v", resAll.PageURLs, wantAll)
	}
	if resAll.MatchingClaims != 20 {
		t.Fatalf("Resolve(parent) MatchingClaims = %d, want 20", resAll.MatchingClaims)
	}

	// Resolve(Include: [tRoot], Exclude: [tChildA]) excludes tChildA AND its descendant tGrand!
	resExcl, err := svc.Resolve(ctx, "alice", ScopeFilter{
		Include: []uuid.UUID{tRoot},
		Exclude: []uuid.UUID{tChildA},
	})
	if err != nil {
		t.Fatalf("Resolve parent minus childA: %v", err)
	}
	wantExcl := []string{
		"https://france.example/root",
		"https://rev.example/1",
	}
	if !slices.Equal(resExcl.PageURLs, wantExcl) {
		t.Fatalf("Resolve(parent - childA) PageURLs = %v, want %v", resExcl.PageURLs, wantExcl)
	}
	if resExcl.ExcludedOverlapPages != 3 {
		t.Fatalf("ExcludedOverlapPages = %d, want 3", resExcl.ExcludedOverlapPages)
	}

	// Resolve with MatchAll across [tRoot] does NOT collapse to empty (intersects subtree, not parent ∩ child).
	resMatchAll, err := svc.Resolve(ctx, "alice", ScopeFilter{
		Include: []uuid.UUID{tRoot},
		Match:   MatchAll,
	})
	if err != nil {
		t.Fatalf("Resolve parent MatchAll: %v", err)
	}
	if !slices.Equal(resMatchAll.PageURLs, wantAll) {
		t.Fatalf("Resolve(parent, MatchAll) PageURLs = %v, want %v", resMatchAll.PageURLs, wantAll)
	}

	// Unnest tChildB and verify SuggestOverlaps sees it again.
	if err := svc.UnnestTheme(ctx, "alice", tRoot, tChildB); err != nil {
		t.Fatalf("UnnestTheme: %v", err)
	}
	overlaps, err := svc.SuggestOverlaps(ctx, "alice", tChildB)
	if err != nil {
		t.Fatalf("SuggestOverlaps: %v", err)
	}
	if len(overlaps) == 0 {
		t.Fatalf("expected overlap suggestions for unnested French Revolution topic")
	}

	// Merge tChildA into tRoot: moves sources, pages, threads, concepts, reparents tGrand under tRoot,
	// deletes tChildA, and recomputes tags on tRoot.
	store.topics[tChildA].taggedPages["https://extra-page.example/1"] = "user"
	store.topics[tChildA].sourceTitles = []string{"Napoleon Bonaparte and the French Empire"}
	store.threads[tChildA] = 2
	store.concepts[tChildA] = []uuid.UUID{testUUID(50), testUUID(51)}

	merged, err := svc.MergeThemes(ctx, "alice", tRoot, tChildA)
	if err != nil {
		t.Fatalf("MergeThemes: %v", err)
	}
	if merged.TargetID != tRoot || merged.MergedSourceID != tChildA || merged.TargetName != "France History" {
		t.Fatalf("unexpected merge identity: %+v", merged)
	}
	if merged.MovedSources != 2 || merged.MovedPages != 1 || merged.MovedThreads != 2 || merged.MovedConcepts != 2 {
		t.Fatalf("unexpected merge counts: %+v", merged)
	}
	if !slices.Contains(merged.Tags, "france") || !slices.Contains(merged.Tags, "history") {
		t.Fatalf("expected recomputed tags on merged target, got %v", merged.Tags)
	}
	if _, stillExists := store.topics[tChildA]; stillExists {
		t.Fatalf("source topic tChildA should have been deleted after merge")
	}

	// Verify tGrand was reparented directly under tRoot without self-loops.
	hierAfter, err := svc.GetHierarchy(ctx, "alice")
	if err != nil {
		t.Fatalf("GetHierarchy after merge: %v", err)
	}
	if !slices.Contains(hierAfter.ChildrenByParent[tRoot.String()], tGrand) {
		t.Fatalf("expected tGrand reparented under tRoot, got children=%v", hierAfter.ChildrenByParent[tRoot.String()])
	}
	for _, rel := range hierAfter.Relations {
		if rel.ParentID == rel.ChildID || rel.ParentID == tChildA || rel.ChildID == tChildA {
			t.Fatalf("invalid leftover relation after merge: %+v", rel)
		}
	}
}

func TestServiceHierarchyWithoutHierarchyStore(t *testing.T) {
	store := newFakeStore()
	t1, t2 := testUUID(1), testUUID(2)
	store.addTopic("alice", TopicSummary{ID: t1, Name: "France History", Tags: []string{"france", "history"}})
	store.addTopic("alice", TopicSummary{ID: t2, Name: "Napoleon France History", Tags: []string{"napoleon", "france", "history"}})

	svc := NewService(store)
	ctx := context.Background()

	// Read methods degrade gracefully without HierarchyStore.
	hier, err := svc.GetHierarchy(ctx, "alice")
	if err != nil {
		t.Fatalf("GetHierarchy fallback: %v", err)
	}
	if len(hier.Topics) != 2 || len(hier.Roots) != 2 || len(hier.Relations) != 0 {
		t.Fatalf("unexpected fallback hierarchy: %+v", hier)
	}

	overlaps, err := svc.SuggestOverlaps(ctx, "alice", t2)
	if err != nil {
		t.Fatalf("SuggestOverlaps fallback: %v", err)
	}
	if len(overlaps) != 1 || overlaps[0].Action != OverlapNestUnder {
		t.Fatalf("unexpected fallback overlaps: %+v", overlaps)
	}

	// Write methods return ErrUnsupported.
	if err := svc.NestTheme(ctx, "alice", t1, t2, RelationContains); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("NestTheme err = %v, want ErrUnsupported", err)
	}
	if err := svc.UnnestTheme(ctx, "alice", t1, t2); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("UnnestTheme err = %v, want ErrUnsupported", err)
	}
	if _, err := svc.MergeThemes(ctx, "alice", t1, t2); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("MergeThemes err = %v, want ErrUnsupported", err)
	}
}

func TestMergeThemesPreservesMergedTags(t *testing.T) {
	store := newFakeHierarchyStore()
	svc := NewService(store)
	ctx := context.Background()

	tTarget, tSource := testUUID(70), testUUID(71)
	store.addTopic("alice", TopicSummary{
		ID:   tTarget,
		Name: "Distributed Storage",
		Tags: []string{"custom-keep", "storage"},
	}, "https://storage.example/1")
	store.addTopic("alice", TopicSummary{
		ID:   tSource,
		Name: "Consensus Logs",
		Tags: []string{"source-curated", "raft"},
	}, "https://raft.example/1")
	store.topics[tSource].sourceTitles = []string{"Replicated State Machines and Consensus"}

	merged, err := svc.MergeThemes(ctx, "alice", tTarget, tSource)
	if err != nil {
		t.Fatalf("MergeThemes: %v", err)
	}

	for _, want := range []string{"custom-keep", "storage", "source-curated", "raft"} {
		if !slices.Contains(merged.Tags, want) {
			t.Fatalf("expected merged tag %q to be preserved, got %v", want, merged.Tags)
		}
		if !slices.Contains(store.topics[tTarget].summary.Tags, want) {
			t.Fatalf("expected persisted tag %q on target, got %v", want, store.topics[tTarget].summary.Tags)
		}
	}

	// Tag cap is respected without dropping existing merged tags.
	existing := make([]string, 0, maxTagsPerItem)
	for i := range maxTagsPerItem {
		existing = append(existing, fmt.Sprintf("tag-%02d", i))
	}
	capped := mergePreservingTags(existing, []string{"extra-one", "extra-two"})
	if len(capped) != maxTagsPerItem {
		t.Fatalf("len(capped) = %d, want %d", len(capped), maxTagsPerItem)
	}
	if slices.Contains(capped, "extra-one") || slices.Contains(capped, "extra-two") {
		t.Fatalf("expected existing tags to fill cap before adding extras, got %v", capped)
	}
}

type recordedExec struct {
	sql  string
	args []any
}

type fakeMergeRows struct {
	pgx.Rows
	rows [][]any
	idx  int
}

func (r *fakeMergeRows) Close()     {}
func (r *fakeMergeRows) Err() error { return nil }
func (r *fakeMergeRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeMergeRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = row[i].(string)
		case *[]string:
			*d = slices.Clone(row[i].([]string))
		default:
			return fmt.Errorf("unsupported scan dest %T", dest[i])
		}
	}
	return nil
}

type fakeMergeTx struct {
	labRows [][]any
	execs   []recordedExec
}

func (tx *fakeMergeTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "FROM labs") {
		return &fakeMergeRows{rows: tx.labRows}, nil
	}
	return &fakeMergeRows{}, nil
}

func (tx *fakeMergeTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.execs = append(tx.execs, recordedExec{sql: sql, args: args})
	if strings.Contains(sql, "DELETE FROM labs") {
		return pgconn.NewCommandTag("DELETE 1"), nil
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func TestMergeThemesTxReparentsAllTablesBeforeDelete(t *testing.T) {
	targetID := testUUID(80)
	sourceID := testUUID(81)
	ownerID := "owner-1"

	tx := &fakeMergeTx{
		labRows: [][]any{
			{targetID.String(), "Target Topic", []string{"alpha"}, []string{"drop-a"}},
			{sourceID.String(), "Source Topic", []string{"beta"}, []string{"drop-b"}},
		},
	}

	res, err := mergeThemesTx(context.Background(), tx, ownerID, targetID, sourceID)
	if err != nil {
		t.Fatalf("mergeThemesTx: %v", err)
	}
	if res.TargetName != "Target Topic" || !slices.Equal(res.Tags, []string{"alpha", "beta"}) {
		t.Fatalf("unexpected merge result: %+v", res)
	}

	if len(tx.execs) == 0 {
		t.Fatal("expected SQL statements to be executed")
	}

	last := tx.execs[len(tx.execs)-1]
	if !strings.Contains(last.sql, "DELETE FROM labs") || len(last.args) < 1 || last.args[0] != sourceID.String() {
		t.Fatalf("last statement must delete source lab, got %q args=%v", last.sql, last.args)
	}

	beforeDelete := tx.execs[:len(tx.execs)-1]
	assertSQL := func(desc string, match func(recordedExec) bool) {
		t.Helper()
		for _, ex := range beforeDelete {
			if match(ex) {
				return
			}
		}
		t.Fatalf("missing SQL before DELETE FROM labs: %s", desc)
	}

	assertSQL("repoint works.subtopic_id on subtopic collision", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE works") && strings.Contains(ex.sql, "subtopic_id") && strings.Contains(ex.sql, "lab_subtopics")
	})
	assertSQL("repoint research_runs.focus_subtopic on subtopic collision", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE research_runs") && strings.Contains(ex.sql, "focus_subtopic")
	})
	assertSQL("reparent non-colliding lab_subtopics", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE lab_subtopics") && strings.Contains(ex.sql, "SET lab_id = $1")
	})
	assertSQL("reparent gatherings", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE gatherings") && strings.Contains(ex.sql, "SET lab_id = $1")
	})
	assertSQL("repoint works.source_id on source collision", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE works") && strings.Contains(ex.sql, "SET source_id = dst.id")
	})
	assertSQL("repoint research_runs.focus_work on work collision", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE research_runs") && strings.Contains(ex.sql, "focus_work = m.dst_id") &&
			strings.Contains(ex.sql, "doi") && strings.Contains(ex.sql, "openalex_id")
	})
	assertSQL("merge work_finds onto target works", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "INSERT INTO work_finds") && strings.Contains(ex.sql, "ON CONFLICT DO NOTHING")
	})
	assertSQL("reparent non-colliding work_links", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE work_links") && strings.Contains(ex.sql, "SET lab_id = $1")
	})
	assertSQL("merge colliding work_links", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "INSERT INTO work_links") && strings.Contains(ex.sql, "ON CONFLICT (from_work, to_work) DO NOTHING")
	})
	assertSQL("move non-colliding works", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE works src") && strings.Contains(ex.sql, "SET lab_id = $1") &&
			strings.Contains(ex.sql, "doi") && strings.Contains(ex.sql, "openalex_id")
	})
	assertSQL("reparent research_runs", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE research_runs") && strings.Contains(ex.sql, "SET lab_id = $1")
	})
	assertSQL("reparent lab_hypotheses", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE lab_hypotheses") && strings.Contains(ex.sql, "SET lab_id = $1")
	})
	assertSQL("reparent lab_matrices", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE lab_matrices") && strings.Contains(ex.sql, "SET lab_id = $1")
	})
	assertSQL("reparent lab_questions with conflict handling", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "INSERT INTO lab_questions") && strings.Contains(ex.sql, "ON CONFLICT (lab_id, question) DO NOTHING")
	})
	assertSQL("reparent thread scopes with conflict handling", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "INSERT INTO research_thread_topics") && strings.Contains(ex.sql, "ON CONFLICT (thread_id, topic_id) DO NOTHING")
	})
	assertSQL("drop the source from thread scopes, which no foreign key does", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "DELETE FROM research_thread_topics") && len(ex.args) == 1 && ex.args[0] == sourceID.String()
	})
	assertSQL("reset target fact_lab_state watermark", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "DELETE FROM fact_lab_state") && len(ex.args) == 1 && ex.args[0] == targetID.String()
	})
	assertSQL("preserve topic_entries when target lacks one", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE topic_entries") && strings.Contains(ex.sql, "NOT EXISTS")
	})
	assertSQL("dedupe agent_briefings before moving", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "DELETE FROM agent_briefings") && strings.Contains(ex.sql, "dedupe_key")
	})
	assertSQL("rewrite agent_briefings title/body from sourceName to targetName", func(ex recordedExec) bool {
		return strings.Contains(ex.sql, "UPDATE agent_briefings") &&
			strings.Contains(ex.sql, "replace(title") &&
			strings.Contains(ex.sql, "replace(body") &&
			len(ex.args) >= 5 && ex.args[3] == "Source Topic" && ex.args[4] == "Target Topic"
	})
}

var (
	paramUse  = regexp.MustCompile(`\$\d+(?:::\w+)?`)
	paramCast = regexp.MustCompile(`^(\$\d+)::(\w+)$`)
)

// Postgres gives a parameter one type per statement. A bare $1 compared with a
// uuid column next to $1::text is refused at run time, which a fake transaction
// cannot notice, so a parameter cast anywhere must be cast alike everywhere.
func TestMergeThemesTxNeverMixesParameterTypes(t *testing.T) {
	targetID, sourceID := testUUID(80), testUUID(81)
	tx := &fakeMergeTx{labRows: [][]any{
		{targetID.String(), "Target Topic", []string{}, []string{}},
		{sourceID.String(), "Source Topic", []string{}, []string{}},
	}}

	if _, err := mergeThemesTx(context.Background(), tx, "owner-1", targetID, sourceID); err != nil {
		t.Fatalf("mergeThemesTx: %v", err)
	}

	for _, ex := range tx.execs {
		casts := map[string]map[string]bool{}
		for _, use := range paramUse.FindAllString(ex.sql, -1) {
			param, cast := use, ""
			if m := paramCast.FindStringSubmatch(use); m != nil {
				param, cast = m[1], m[2]
			}
			if casts[param] == nil {
				casts[param] = map[string]bool{}
			}
			casts[param][cast] = true
		}

		for param, as := range casts {
			if len(as) > 1 {
				t.Errorf("%s is used as %v in one statement:\n%s", param, slices.Sorted(maps.Keys(as)), ex.sql)
			}
		}
		if len(casts) != len(ex.args) {
			t.Errorf("%d parameters used, %d given:\n%s", len(casts), len(ex.args), ex.sql)
		}
	}
}
