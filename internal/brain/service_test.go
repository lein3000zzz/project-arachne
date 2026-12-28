package brain

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeTopic struct {
	ownerID string
	summary TopicSummary
	// Pages from sources JOIN source_pages.
	sourcePages []string
	// Pages explicitly tagged in topic_pages.
	taggedPages map[string]string // url -> assignedBy
	// Content evidence for deterministic auto-tagging.
	subtopics    []string
	subjects     []string
	sourceTitles []string
	rejectedTags []string
}

type fakeStore struct {
	topics      map[uuid.UUID]*fakeTopic
	pageTags    map[string]map[string][]string // ownerID -> pageURL -> tags
	claimCounts map[string]int
	err         error

	// Recorded calls for assertions.
	lastTopicPageIDs []uuid.UUID
	claimCountCalls  int
	claimCountOwner  string
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		topics:      make(map[uuid.UUID]*fakeTopic),
		pageTags:    make(map[string]map[string][]string),
		claimCounts: make(map[string]int),
	}
}

func (f *fakeStore) addTopic(ownerID string, summary TopicSummary, sourcePages ...string) {
	f.topics[summary.ID] = &fakeTopic{
		ownerID:     ownerID,
		summary:     summary,
		sourcePages: sourcePages,
		taggedPages: make(map[string]string),
	}
}

func (f *fakeStore) topicURLs(ft *fakeTopic) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, u := range ft.sourcePages {
		if _, ok := seen[u]; !ok {
			seen[u] = struct{}{}
			out = append(out, u)
		}
	}
	for u := range ft.taggedPages {
		if _, ok := seen[u]; !ok {
			seen[u] = struct{}{}
			out = append(out, u)
		}
	}
	slices.Sort(out)
	return out
}

func (f *fakeStore) ListTopics(_ context.Context, ownerID string) ([]TopicSummary, error) {
	if f.err != nil {
		return nil, f.err
	}

	var out []TopicSummary
	for _, ft := range f.topics {
		if ft.ownerID != ownerID {
			continue
		}
		sum := ft.summary
		urls := f.topicURLs(ft)
		sum.PageCount = len(urls)
		claims := 0
		for _, u := range urls {
			claims += f.claimCounts[u]
		}
		sum.ClaimCount = claims
		out = append(out, sum)
	}

	return out, nil
}

func (f *fakeStore) UserTopicIDs(_ context.Context, ownerID string) ([]uuid.UUID, error) {
	if f.err != nil {
		return nil, f.err
	}

	var ids []uuid.UUID
	for id, ft := range f.topics {
		if ft.ownerID == ownerID {
			ids = append(ids, id)
		}
	}

	return ids, nil
}

func (f *fakeStore) TopicPageURLs(_ context.Context, topicIDs []uuid.UUID) (map[uuid.UUID][]string, error) {
	if f.err != nil {
		return nil, f.err
	}

	f.lastTopicPageIDs = slices.Clone(topicIDs)
	out := make(map[uuid.UUID][]string, len(topicIDs))
	for _, id := range topicIDs {
		if ft, ok := f.topics[id]; ok {
			out[id] = f.topicURLs(ft)
		}
	}

	return out, nil
}

func (f *fakeStore) PageClaimCounts(_ context.Context, ownerID string, pageURLs []string) (map[string]int, error) {
	if f.err != nil {
		return nil, f.err
	}

	f.claimCountCalls++
	f.claimCountOwner = ownerID
	out := make(map[string]int, len(pageURLs))
	for _, u := range pageURLs {
		if n, ok := f.claimCounts[u]; ok {
			out[u] = n
		}
	}

	return out, nil
}

func (f *fakeStore) TagPage(_ context.Context, ownerID string, topicID uuid.UUID, pageURL, assignedBy string) error {
	if f.err != nil {
		return f.err
	}

	ft, ok := f.topics[topicID]
	if !ok || ft.ownerID != ownerID {
		return ErrNotFound
	}

	ft.taggedPages[pageURL] = assignedBy
	return nil
}

func (f *fakeStore) UntagPage(_ context.Context, ownerID string, topicID uuid.UUID, pageURL string) error {
	if f.err != nil {
		return f.err
	}

	ft, ok := f.topics[topicID]
	if !ok || ft.ownerID != ownerID {
		return ErrNotFound
	}

	delete(ft.taggedPages, pageURL)
	return nil
}

func (f *fakeStore) TopicsForPage(_ context.Context, ownerID string, pageURL string) ([]TopicSummary, error) {
	if f.err != nil {
		return nil, f.err
	}

	var out []TopicSummary
	for _, ft := range f.topics {
		if ft.ownerID != ownerID {
			continue
		}
		if slices.Contains(f.topicURLs(ft), pageURL) {
			out = append(out, ft.summary)
		}
	}

	return out, nil
}

func (f *fakeStore) TopicTags(_ context.Context, ownerID string) (map[uuid.UUID][]string, error) {
	if f.err != nil {
		return nil, f.err
	}

	out := make(map[uuid.UUID][]string)
	for id, ft := range f.topics {
		if ft.ownerID != ownerID {
			continue
		}
		if norm := NormalizeTags(ft.summary.Tags); len(norm) > 0 {
			out[id] = norm
		}
	}

	return out, nil
}

func (f *fakeStore) PageTags(_ context.Context, ownerID string) (map[string][]string, error) {
	if f.err != nil {
		return nil, f.err
	}

	out := make(map[string][]string)
	for u, tags := range f.pageTags[ownerID] {
		if norm := NormalizeTags(tags); len(norm) > 0 {
			out[u] = norm
		}
	}

	return out, nil
}

func (f *fakeStore) SetTopicTags(_ context.Context, ownerID string, topicID uuid.UUID, tags []string) error {
	if f.err != nil {
		return f.err
	}

	ft, ok := f.topics[topicID]
	if !ok || ft.ownerID != ownerID {
		return ErrNotFound
	}

	ft.summary.Tags = NormalizeTags(tags)
	return nil
}

func (f *fakeStore) SetPageTags(_ context.Context, ownerID string, pageURL string, tags []string) error {
	if f.err != nil {
		return f.err
	}

	if f.pageTags[ownerID] == nil {
		f.pageTags[ownerID] = make(map[string][]string)
	}
	norm := NormalizeTags(tags)
	if len(norm) == 0 {
		delete(f.pageTags[ownerID], pageURL)
	} else {
		f.pageTags[ownerID][pageURL] = norm
	}

	return nil
}

func (f *fakeStore) TopicTagEvidence(_ context.Context, ownerID string, topicID uuid.UUID) (TopicTagEvidence, error) {
	if f.err != nil {
		return TopicTagEvidence{}, f.err
	}

	ft, ok := f.topics[topicID]
	if !ok || ft.ownerID != ownerID {
		return TopicTagEvidence{}, ErrNotFound
	}

	return TopicTagEvidence{
		Name:         ft.summary.Name,
		Description:  ft.summary.Description,
		Subtopics:    slices.Clone(ft.subtopics),
		Subjects:     slices.Clone(ft.subjects),
		SourceTitles: slices.Clone(ft.sourceTitles),
		RejectedTags: NormalizeTags(ft.rejectedTags),
	}, nil
}

func (f *fakeStore) RejectTopicTag(_ context.Context, ownerID string, topicID uuid.UUID, tag string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}

	ft, ok := f.topics[topicID]
	if !ok || ft.ownerID != ownerID {
		return nil, ErrNotFound
	}

	norm := NormalizeTag(tag)
	if norm == "" {
		return nil, ErrInvalid
	}

	var kept []string
	for _, existing := range NormalizeTags(ft.summary.Tags) {
		if existing != norm {
			kept = append(kept, existing)
		}
	}
	ft.summary.Tags = kept

	if !slices.Contains(ft.rejectedTags, norm) {
		ft.rejectedTags = append(ft.rejectedTags, norm)
	}

	if kept == nil {
		return []string{}, nil
	}

	return kept, nil
}

func TestServiceListTopicsAndOwnershipIsolation(t *testing.T) {
	store := newFakeStore()
	now := time.Now().UTC()
	t1, t2, tOther := testUUID(1), testUUID(2), testUUID(99)

	store.addTopic("alice", TopicSummary{ID: t1, Name: "Batteries", Slug: "batteries", IntentPreset: "research", NewestYear: 2025, UpdatedAt: now},
		"https://p1.example", "https://p2.example")
	store.addTopic("alice", TopicSummary{ID: t2, Name: "Solar", Slug: "solar", IntentPreset: "default", UpdatedAt: now},
		"https://p2.example")
	store.addTopic("bob", TopicSummary{ID: tOther, Name: "Secret", Slug: "secret", IntentPreset: "default", UpdatedAt: now},
		"https://secret.example")
	store.claimCounts["https://p1.example"] = 10
	store.claimCounts["https://p2.example"] = 5

	svc := NewService(store)

	aliceTopics, err := svc.ListTopics(context.Background(), "alice")
	if err != nil {
		t.Fatalf("ListTopics: %v", err)
	}
	if len(aliceTopics) != 2 {
		t.Fatalf("got %d topics, want 2", len(aliceTopics))
	}

	emptyTopics, err := svc.ListTopics(context.Background(), "charlie")
	if err != nil {
		t.Fatalf("ListTopics charlie: %v", err)
	}
	if emptyTopics == nil || len(emptyTopics) != 0 {
		t.Fatalf("got %#v, want empty non-nil slice", emptyTopics)
	}

	if _, err := svc.ListTopics(context.Background(), "   "); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty owner error = %v, want ErrInvalid", err)
	}
}

func TestServiceResolveOwnershipEnforcement(t *testing.T) {
	store := newFakeStore()
	tAlice1, tAlice2, tBob, tUnknown := testUUID(1), testUUID(2), testUUID(3), testUUID(4)

	store.addTopic("alice", TopicSummary{ID: tAlice1, Name: "A1"}, "https://a1.example", "https://shared.example")
	store.addTopic("alice", TopicSummary{ID: tAlice2, Name: "A2"}, "https://a2.example", "https://shared.example")
	store.addTopic("bob", TopicSummary{ID: tBob, Name: "Bob"}, "https://bob.example")
	store.claimCounts["https://a1.example"] = 3
	store.claimCounts["https://a2.example"] = 4
	store.claimCounts["https://shared.example"] = 10

	svc := NewService(store)
	ctx := context.Background()

	// Unowned topic in Include -> ErrNotFound.
	if _, err := svc.Resolve(ctx, "alice", ScopeFilter{Include: []uuid.UUID{tAlice1, tBob}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("include bob's topic: err = %v, want ErrNotFound", err)
	}

	// Unowned topic in Exclude -> ErrNotFound.
	if _, err := svc.Resolve(ctx, "alice", ScopeFilter{Exclude: []uuid.UUID{tBob}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("exclude bob's topic: err = %v, want ErrNotFound", err)
	}

	// Unknown topic -> ErrNotFound.
	if _, err := svc.Resolve(ctx, "alice", ScopeFilter{Include: []uuid.UUID{tUnknown}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown topic: err = %v, want ErrNotFound", err)
	}

	// Invalid match -> ErrInvalid.
	if _, err := svc.Resolve(ctx, "alice", ScopeFilter{Match: "xor"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid match: err = %v, want ErrInvalid", err)
	}

	// Nil UUID in Include or Exclude -> ErrInvalid.
	if _, err := svc.Resolve(ctx, "alice", ScopeFilter{Include: []uuid.UUID{uuid.Nil}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil include id: err = %v, want ErrInvalid", err)
	}
	if _, err := svc.Resolve(ctx, "alice", ScopeFilter{Exclude: []uuid.UUID{uuid.Nil}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil exclude id: err = %v, want ErrInvalid", err)
	}

	// Valid include + exclude: exclude wins on shared.example.
	res, err := svc.Resolve(ctx, "alice", ScopeFilter{
		Include: []uuid.UUID{tAlice1},
		Exclude: []uuid.UUID{tAlice2},
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !res.Scoped || !slices.Equal(res.PageURLs, []string{"https://a1.example"}) {
		t.Fatalf("unexpected resolution: %+v", res)
	}
	if res.ExcludedOverlapPages != 1 || res.MatchingClaims != 3 || store.claimCountOwner != "alice" {
		t.Fatalf("overlap=%d claims=%d counted for %q, want 1 and 3 for alice", res.ExcludedOverlapPages, res.MatchingClaims, store.claimCountOwner)
	}

	// User with no topics and empty filter succeeds with 0 pages and does not query claim counts.
	store.claimCountCalls = 0
	emptyRes, err := svc.Resolve(ctx, "charlie", ScopeFilter{})
	if err != nil {
		t.Fatalf("Resolve charlie: %v", err)
	}
	if emptyRes.Scoped || len(emptyRes.PageURLs) != 0 || store.claimCountCalls != 0 {
		t.Fatalf("unexpected charlie res=%+v claimCountCalls=%d", emptyRes, store.claimCountCalls)
	}
}

func TestServiceTagUntagAndTopicsForPage(t *testing.T) {
	store := newFakeStore()
	t1, t2, tBob := testUUID(1), testUUID(2), testUUID(3)

	store.addTopic("alice", TopicSummary{ID: t1, Name: "T1"}, "https://source.example")
	store.addTopic("alice", TopicSummary{ID: t2, Name: "T2"})
	store.addTopic("bob", TopicSummary{ID: tBob, Name: "Bob"})

	svc := NewService(store)
	ctx := context.Background()

	// Tag page into T2 with default assignedBy.
	if err := svc.TagPage(ctx, "alice", t2, "  https://source.example  ", ""); err != nil {
		t.Fatalf("TagPage: %v", err)
	}
	if got := store.topics[t2].taggedPages["https://source.example"]; got != "user" {
		t.Fatalf("assignedBy = %q, want %q", got, "user")
	}

	// Page now belongs to both T1 (via source_pages) and T2 (via topic_pages).
	topics, err := svc.TopicsForPage(ctx, "alice", "https://source.example")
	if err != nil {
		t.Fatalf("TopicsForPage: %v", err)
	}
	if len(topics) != 2 {
		t.Fatalf("TopicsForPage len = %d, want 2", len(topics))
	}

	// Intersection scope across T1 & T2 now contains https://source.example.
	res, err := svc.Resolve(ctx, "alice", ScopeFilter{
		Include: []uuid.UUID{t1, t2},
		Match:   MatchAll,
	})
	if err != nil {
		t.Fatalf("Resolve intersection: %v", err)
	}
	if !slices.Equal(res.PageURLs, []string{"https://source.example"}) {
		t.Fatalf("PageURLs = %v, want [https://source.example]", res.PageURLs)
	}

	// Untagging removes membership from T2.
	if err := svc.UntagPage(ctx, "alice", t2, "https://source.example"); err != nil {
		t.Fatalf("UntagPage: %v", err)
	}
	topics, err = svc.TopicsForPage(ctx, "alice", "https://source.example")
	if err != nil {
		t.Fatalf("TopicsForPage after untag: %v", err)
	}
	if len(topics) != 1 || topics[0].ID != t1 {
		t.Fatalf("TopicsForPage after untag = %+v, want only T1", topics)
	}

	// Ownership enforcement on TagPage / UntagPage.
	if err := svc.TagPage(ctx, "alice", tBob, "https://source.example", "agent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TagPage bob's topic: err = %v, want ErrNotFound", err)
	}
	if err := svc.UntagPage(ctx, "alice", tBob, "https://source.example"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UntagPage bob's topic: err = %v, want ErrNotFound", err)
	}

	// Input validation.
	if err := svc.TagPage(ctx, "alice", uuid.Nil, "https://x.example", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("TagPage nil topic: err = %v, want ErrInvalid", err)
	}
	if err := svc.TagPage(ctx, "alice", t1, "  ", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("TagPage empty url: err = %v, want ErrInvalid", err)
	}
	if err := svc.UntagPage(ctx, "alice", t1, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("UntagPage empty url: err = %v, want ErrInvalid", err)
	}
	if _, err := svc.TopicsForPage(ctx, "alice", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("TopicsForPage empty url: err = %v, want ErrInvalid", err)
	}
}

func TestServiceTagsCRUDListAndScopedResolve(t *testing.T) {
	store := newFakeStore()
	tRust, tZig, tBob := testUUID(10), testUUID(11), testUUID(12)

	store.addTopic("alice", TopicSummary{ID: tRust, Name: "Rust Systems"},
		"https://rust.example/1", "https://shared.example/1")
	store.addTopic("alice", TopicSummary{ID: tZig, Name: "Zig Compilers"},
		"https://shared.example/1", "https://zig.example/1")
	store.addTopic("bob", TopicSummary{ID: tBob, Name: "Bob Secret"},
		"https://bob.example/1")

	store.claimCounts["https://rust.example/1"] = 4
	store.claimCounts["https://shared.example/1"] = 6
	store.claimCounts["https://zig.example/1"] = 2

	svc := NewService(store)
	ctx := context.Background()

	// SetTopicTags normalizes, deduplicates, and checks ownership.
	saved, err := svc.SetTopicTags(ctx, "alice", tRust, []string{"#Rust", "Systems Prog", "#rust", "###"})
	if err != nil {
		t.Fatalf("SetTopicTags tRust: %v", err)
	}
	if !slices.Equal(saved, []string{"rust", "systems-prog"}) {
		t.Fatalf("SetTopicTags saved = %v, want [rust systems-prog]", saved)
	}
	if _, err := svc.SetTopicTags(ctx, "alice", tZig, []string{"zig", "systems-prog"}); err != nil {
		t.Fatalf("SetTopicTags tZig: %v", err)
	}
	if _, err := svc.SetTopicTags(ctx, "alice", tBob, []string{"leak"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetTopicTags bob's topic: err = %v, want ErrNotFound", err)
	}
	if _, err := svc.SetTopicTags(ctx, "bob", tBob, []string{"bob-only"}); err != nil {
		t.Fatalf("SetTopicTags bob: %v", err)
	}

	// SetPageTags adds direct page tags and replaces them on subsequent calls.
	pTags, err := svc.SetPageTags(ctx, "alice", "https://zig.example/1", []string{"#Rust", "favorite"})
	if err != nil {
		t.Fatalf("SetPageTags: %v", err)
	}
	if !slices.Equal(pTags, []string{"favorite", "rust"}) {
		t.Fatalf("SetPageTags saved = %v, want [favorite rust]", pTags)
	}

	// ListTags returns owner-isolated union of topic + page tags with inherited page counts.
	tags, err := svc.ListTags(ctx, "alice")
	if err != nil {
		t.Fatalf("ListTags: %v", err)
	}
	tagMap := make(map[string]TagSummary, len(tags))
	for _, ts := range tags {
		tagMap[ts.Tag] = ts
	}
	if _, leaked := tagMap["bob-only"]; leaked {
		t.Fatalf("alice ListTags leaked bob's tag: %+v", tags)
	}
	// systems-prog: 2 topics (tRust, tZig), 3 unique pages (rust, shared, zig).
	if got := tagMap["systems-prog"]; got.TopicCount != 2 || got.PageCount != 3 {
		t.Fatalf("systems-prog summary = %+v, want topic=2 page=3", got)
	}
	// rust: 1 topic (tRust -> rust, shared) + direct page tag on zig -> 3 unique pages.
	if got := tagMap["rust"]; got.TopicCount != 1 || got.PageCount != 3 {
		t.Fatalf("rust summary = %+v, want topic=1 page=3", got)
	}
	// favorite: 0 topics, 1 page (zig).
	if got := tagMap["favorite"]; got.TopicCount != 0 || got.PageCount != 1 {
		t.Fatalf("favorite summary = %+v, want topic=0 page=1", got)
	}

	// Resolve with topic Include + ExcludeTags: tRust includes rust.example/1 + shared.example/1;
	// shared.example/1 inherits #zig from tZig so ExcludeTags:["zig"] MUST remove it even though tZig is not in Include/Exclude!
	res, err := svc.Resolve(ctx, "alice", ScopeFilter{
		Include:     []uuid.UUID{tRust},
		ExcludeTags: []string{"#Zig"},
	})
	if err != nil {
		t.Fatalf("Resolve topic + exclude tag: %v", err)
	}
	if !slices.Equal(res.PageURLs, []string{"https://rust.example/1"}) {
		t.Fatalf("PageURLs = %v, want [https://rust.example/1]", res.PageURLs)
	}
	if res.ExcludedOverlapPages != 1 || res.MatchingClaims != 4 {
		t.Fatalf("overlap=%d claims=%d, want 1 and 4", res.ExcludedOverlapPages, res.MatchingClaims)
	}

	// Clearing tags via SetPageTags returns empty non-nil slice and removes tag from ListTags.
	cleared, err := svc.SetPageTags(ctx, "alice", "https://zig.example/1", nil)
	if err != nil || cleared == nil || len(cleared) != 0 {
		t.Fatalf("clear page tags = %#v err=%v", cleared, err)
	}
	tagsAfter, err := svc.ListTags(ctx, "alice")
	if err != nil {
		t.Fatalf("ListTags after clear: %v", err)
	}
	for _, ts := range tagsAfter {
		if ts.Tag == "favorite" {
			t.Fatalf("expected favorite tag to be gone after clear, got %+v", tagsAfter)
		}
	}

	// Validation checks.
	if _, err := svc.ListTags(ctx, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ListTags empty owner err = %v", err)
	}
	if _, err := svc.SetTopicTags(ctx, "alice", uuid.Nil, []string{"a"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("SetTopicTags nil id err = %v", err)
	}
	if _, err := svc.SetPageTags(ctx, "alice", "  ", []string{"a"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("SetPageTags empty url err = %v", err)
	}
}

func TestServiceRecomputeAndRejectTopicTags(t *testing.T) {
	store := newFakeStore()
	tRust, tNapoleon, tBob := testUUID(20), testUUID(21), testUUID(22)

	store.addTopic("alice", TopicSummary{
		ID:   tRust,
		Name: "Rust Systems",
		Tags: []string{"rust", "go"},
	})
	store.addTopic("alice", TopicSummary{
		ID:          tNapoleon,
		Name:        "Napoleon History",
		Description: "Military campaigns of Napoleon in Europe",
		Tags:        []string{"rust"}, // stale wrong tag that should be replaced
	})
	store.topics[tNapoleon].subtopics = []string{"Waterloo", "French Empire"}
	store.topics[tNapoleon].subjects = []string{"Napoleon", "Europe"}
	store.topics[tNapoleon].sourceTitles = []string{"History of Napoleonic Campaigns"}

	store.addTopic("bob", TopicSummary{
		ID:   tBob,
		Name: "Bob Private Topic",
		Tags: []string{"secret"},
	})

	svc := NewService(store)
	ctx := context.Background()

	// Recompute replaces stale "rust" tag with Napoleon's actual evidence tags,
	// without cross-contamination from Alice's Rust/Go topic.
	tags, err := svc.RecomputeTopicTags(ctx, "alice", tNapoleon)
	if err != nil {
		t.Fatalf("RecomputeTopicTags: %v", err)
	}
	if !slices.Contains(tags, "napoleon") || !slices.Contains(tags, "history") {
		t.Fatalf("expected napoleon and history in recomputed tags, got %v", tags)
	}
	if slices.Contains(tags, "rust") || slices.Contains(tags, "go") {
		t.Fatalf("recomputed tags contaminated with unrelated canonical tags: %v", tags)
	}

	// Rejecting "history" removes it and records it in rejected_tags.
	remaining, err := svc.RejectTopicTag(ctx, "alice", tNapoleon, "#History")
	if err != nil {
		t.Fatalf("RejectTopicTag: %v", err)
	}
	if slices.Contains(remaining, "history") {
		t.Fatalf("expected history removed after reject, got %v", remaining)
	}
	if !slices.Contains(store.topics[tNapoleon].rejectedTags, "history") {
		t.Fatalf("expected history in rejected_tags, got %v", store.topics[tNapoleon].rejectedTags)
	}

	// Rejecting the same tag twice does not duplicate rejected_tags.
	if _, err := svc.RejectTopicTag(ctx, "alice", tNapoleon, "history"); err != nil {
		t.Fatalf("second RejectTopicTag: %v", err)
	}
	if count := len(store.topics[tNapoleon].rejectedTags); count != 1 {
		t.Fatalf("rejected_tags not deduplicated: %v", store.topics[tNapoleon].rejectedTags)
	}

	// Subsequent RecomputeTopicTags never puts rejected "history" back.
	recomputed, err := svc.RecomputeTopicTags(ctx, "alice", tNapoleon)
	if err != nil {
		t.Fatalf("RecomputeTopicTags after reject: %v", err)
	}
	if slices.Contains(recomputed, "history") {
		t.Fatalf("recompute restored rejected tag 'history': %v", recomputed)
	}
	if !slices.Contains(recomputed, "napoleon") {
		t.Fatalf("expected napoleon preserved after recompute, got %v", recomputed)
	}

	// Ownership and validation checks.
	if _, err := svc.RecomputeTopicTags(ctx, "alice", tBob); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RecomputeTopicTags bob's topic err = %v, want ErrNotFound", err)
	}
	if _, err := svc.RejectTopicTag(ctx, "alice", tBob, "secret"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RejectTopicTag bob's topic err = %v, want ErrNotFound", err)
	}
	if _, err := svc.RecomputeTopicTags(ctx, "", tNapoleon); !errors.Is(err, ErrInvalid) {
		t.Fatalf("RecomputeTopicTags empty owner err = %v, want ErrInvalid", err)
	}
	if _, err := svc.RecomputeTopicTags(ctx, "alice", uuid.Nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("RecomputeTopicTags nil topic err = %v, want ErrInvalid", err)
	}
	if _, err := svc.RejectTopicTag(ctx, "alice", tNapoleon, "###"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("RejectTopicTag empty tag err = %v, want ErrInvalid", err)
	}
}
